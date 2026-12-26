package companion

import (
	"agentflow/internal/domain"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

var errCollabTopicConflict = errors.New("文档已被其他协作者更新，请刷新后再启动")

type CollabDropRequest struct {
	TopicID                string `json:"topicId"`
	EntryID                string `json:"entryId"`
	WorkspacePath          string `json:"workspacePath"`
	SyncDoc                bool   `json:"syncDoc"`
	SyncSources            bool   `json:"syncSources"`
	ExpectedUpdatedAt      string `json:"expectedUpdatedAt,omitempty"`
	ExpectedContextVersion int    `json:"expectedContextVersion,omitempty"`
}
type CollabDropResult struct {
	TopicID          string   `json:"topicId"`
	TopicSlug        string   `json:"topicSlug"`
	EntryID          string   `json:"entryId"`
	WorkspacePath    string   `json:"workspacePath"`
	DropFilePath     string   `json:"dropFilePath"`
	DocFilePath      string   `json:"docFilePath"`
	ImagePaths       []string `json:"imagePaths,omitempty"`
	SyncedSources    []string `json:"syncedSources"`
	PromptText       string   `json:"promptText"`
	WorkspaceHeadSHA string   `json:"workspaceHeadSha,omitempty"`
	HeadMatches      bool     `json:"headMatches"`
}
type CollabFixReceiptRequest struct {
	TopicID       string `json:"topicId"`
	WorkspacePath string `json:"workspacePath"`
	Summary       string `json:"summary"`
	AuthorName    string `json:"authorName"`
}

func collabWorkspace(path string) (string, error) {
	if strings.TrimSpace(path) == "" {
		return "", errors.New("workspacePath is required")
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(abs)
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return "", errors.New("workspacePath must be a directory")
	}
	return abs, nil
}

var collabSlugPattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]*$`)

// Refuse symlinks in destination components, including existing leaf files.
// OpenRoot additionally confines writes even if a component changes during sync.
func prepareCollabWrite(root *os.Root, rel string) error {
	parts := strings.Split(filepath.ToSlash(rel), "/")
	for i := range parts {
		path := filepath.Join(parts[:i+1]...)
		info, err := root.Lstat(path)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if err == nil && info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("symlink destination is not allowed: %s", rel)
		}
	}
	if err := root.MkdirAll(filepath.Dir(rel), 0755); err != nil {
		return err
	}
	return nil
}

func collabWriteStream(root *os.Root, rel string, r io.Reader, max int64) (int64, error) {
	if err := prepareCollabWrite(root, rel); err != nil {
		return 0, err
	}
	tmp := filepath.Join(filepath.Dir(rel), ".tmp-"+rand.Text())
	f, err := root.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0644)
	if err != nil {
		return 0, err
	}
	defer root.Remove(tmp)
	n, err := io.Copy(f, io.LimitReader(r, max+1))
	if err = errors.Join(err, f.Close()); err != nil {
		return n, err
	}
	if n > max {
		return n, fmt.Errorf("source exceeds %d bytes", max)
	}
	return n, root.Rename(tmp, rel)
}

func collabWrite(root *os.Root, rel string, data []byte) error {
	if err := prepareCollabWrite(root, rel); err != nil {
		return err
	}
	f, err := root.OpenFile(rel, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0644)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	return errors.Join(err, f.Close())
}
func buildWorkItemDropMarkdown(wi domain.WorkItem, entries []domain.WorkItemEntry, selectedEntryID string) string {
	var b strings.Builder
	keyLabel := strings.TrimSpace(wi.Key)
	if keyLabel != "" {
		fmt.Fprintf(&b, "# 工作项 [%s] %s\n\n", keyLabel, wi.Title)
	} else {
		fmt.Fprintf(&b, "# 工作项：%s\n\n", wi.Title)
	}
	if strings.TrimSpace(wi.IntentMarkdown) != "" {
		b.WriteString(strings.TrimSpace(wi.IntentMarkdown))
		b.WriteString("\n\n")
	}
	if strings.TrimSpace(wi.AcceptanceCriteria) != "" {
		b.WriteString("## 验收标准\n")
		b.WriteString(strings.TrimSpace(wi.AcceptanceCriteria))
		b.WriteString("\n\n")
	}
	var decisions []domain.WorkItemEntry
	var selected *domain.WorkItemEntry
	for i := range entries {
		e := &entries[i]
		if selectedEntryID != "" && e.ID == selectedEntryID {
			selected = e
		}
		if e.Kind == domain.WorkItemEntryKindDecision {
			decisions = append(decisions, *e)
		}
	}
	if len(decisions) > 0 {
		b.WriteString("## 团队正式决议\n")
		for _, d := range decisions {
			fmt.Fprintf(&b, "- (%s) %s\n", d.AuthorName, strings.TrimSpace(d.BodyMarkdown))
		}
		b.WriteString("\n")
	}
	if selected != nil && strings.TrimSpace(selected.BodyMarkdown) != "" {
		b.WriteString("## 关联指示\n")
		b.WriteString(strings.TrimSpace(selected.BodyMarkdown))
		b.WriteString("\n")
	}
	return b.String()
}

func (s *Service) DropCollabTopic(ctx context.Context, req CollabDropRequest) (CollabDropResult, error) {
	out := CollabDropResult{SyncedSources: []string{}}
	workspace, err := collabWorkspace(req.WorkspacePath)
	if err != nil {
		return out, err
	}
	client := s.API()
	detail, err := client.GetWorkItem(ctx, req.TopicID)
	if err != nil {
		return out, err
	}
	wi := detail.WorkItem
	if raw := strings.TrimSpace(req.ExpectedUpdatedAt); raw != "" {
		if ts, parseErr := time.Parse(time.RFC3339Nano, raw); parseErr == nil && !wi.UpdatedAt.IsZero() && !wi.UpdatedAt.Truncate(time.Millisecond).Equal(ts.Truncate(time.Millisecond)) {
			return out, errCollabTopicConflict
		}
	}
	if req.ExpectedContextVersion > 0 && wi.ContextVersion > 0 && wi.ContextVersion != req.ExpectedContextVersion {
		return out, errCollabTopicConflict
	}
	slug := firstNonEmptyStr(wi.Key, wi.ID)
	if !collabSlugPattern.MatchString(slug) {
		slug = strings.ReplaceAll(wi.ID, "/", "_")
	}
	prefix := ".webuddy/work-items/" + slug + "/"
	out.TopicID = wi.ID
	out.TopicSlug = slug
	out.EntryID = req.EntryID
	out.WorkspacePath = workspace
	root, err := os.OpenRoot(workspace)
	if err != nil {
		return out, err
	}
	defer root.Close()
	if req.SyncDoc {
		rel := prefix + "intent.md"
		if err = collabWrite(root, rel, []byte(wi.IntentMarkdown)); err != nil {
			return out, err
		}
		out.DocFilePath = filepath.Join(workspace, filepath.FromSlash(rel))
	}
	out.PromptText = buildWorkItemDropMarkdown(wi, detail.Entries, req.EntryID)
	out.DropFilePath = filepath.Join(workspace, ".webuddy", "drop-active.md")
	if err = collabWrite(root, ".webuddy/drop-active.md", []byte(out.PromptText)); err != nil {
		return out, err
	}
	if commonDir, gErr := gitCommonDir(ctx, workspace); gErr == nil {
		_ = ensureGitExclude(commonDir, []string{".webuddy/drop-active.md", ".webuddy/context.md", ".webuddy/work-items/"})
		if wsHead, hErr := gitOutput(ctx, workspace, "rev-parse", "--short", "HEAD"); hErr == nil {
			out.WorkspaceHeadSHA = strings.TrimSpace(wsHead)
		}
	}
	out.HeadMatches = wi.HeadCommitSHA == "" || out.WorkspaceHeadSHA == "" ||
		strings.HasPrefix(out.WorkspaceHeadSHA, wi.HeadCommitSHA) ||
		strings.HasPrefix(wi.HeadCommitSHA, out.WorkspaceHeadSHA)
	return out, nil
}
func (s *Service) PostCollabFixReceipt(ctx context.Context, req CollabFixReceiptRequest) (domain.WorkItemEntry, error) {
	var out domain.WorkItemEntry
	workspace, err := collabWorkspace(req.WorkspacePath)
	if err != nil {
		return out, err
	}
	git := func(args ...string) (string, error) {
		out, err := gitOutput(ctx, workspace, args...)
		return strings.TrimSpace(out), err
	}
	commit, err := git("rev-parse", "--short", "HEAD")
	if err != nil {
		return out, err
	}
	status, err := git("status", "-s")
	if err != nil {
		return out, err
	}
	evidence := status
	if status == "" {
		parents, err := git("rev-list", "--parents", "-n", "1", "HEAD")
		if err != nil {
			return out, err
		}
		if len(strings.Fields(parents)) > 1 {
			evidence, err = git("diff", "--stat", "HEAD~1..HEAD")
		} else {
			evidence, err = git("show", "--stat", "--format=", "HEAD")
		}
		if err != nil {
			return out, err
		}
	}
	return s.API().CreateWorkItemEntry(ctx, req.TopicID, map[string]any{
		"kind":         domain.WorkItemEntryKindHandoff,
		"bodyMarkdown": req.Summary + "\n\n```diff\n" + evidence + "\n```",
		"metaJson":     fmt.Sprintf(`{"source":"fix_receipt","authorName":%q,"commitSha":%q}`, req.AuthorName, commit),
	})
}

type CollabPromoteRuleRequest struct {
	TopicID       string   `json:"topicId"`
	Title         string   `json:"title"`
	Category      string   `json:"category"`
	Content       string   `json:"content"`
	Tags          []string `json:"tags"`
	WorkspacePath string   `json:"workspacePath,omitempty"`
	WriteReviewMD bool     `json:"writeReviewMd,omitempty"`
}

type CollabPromoteRuleResult struct {
	KBResult     *GitKBPublishResult `json:"kbResult"`
	ReviewMDPath string              `json:"reviewMdPath,omitempty"`
}

// PromoteCollabRule compounds a decided rule into team-kb (via rebase-retry) and optionally workspace REVIEW.md.
func (s *Service) PromoteCollabRule(ctx context.Context, req CollabPromoteRuleRequest) (CollabPromoteRuleResult, error) {
	var out CollabPromoteRuleResult
	title := strings.TrimSpace(req.Title)
	content := strings.TrimSpace(req.Content)
	if title == "" || content == "" {
		return out, errors.New("title and content are required")
	}
	category := firstNonEmptyStr(strings.TrimSpace(req.Category), "rules")
	tags := append([]string{"collab-rule"}, req.Tags...)
	if req.TopicID != "" {
		tags = append(tags, req.TopicID)
	}
	kbRes, err := (GitKBStore{cfg: s.Config()}).Publish(ctx, GitKBPublishRequest{
		Title:        title,
		Category:     category,
		Content:      content,
		Summary:      "从协作议题固化的团队硬规则",
		Tags:         tags,
		Commit:       true,
		CreateBranch: false,
		Push:         true,
	})
	if err != nil {
		return out, err
	}
	out.KBResult = kbRes
	if req.WriteReviewMD && strings.TrimSpace(req.WorkspacePath) != "" {
		if ws, wErr := collabWorkspace(req.WorkspacePath); wErr == nil {
			reviewPath := filepath.Join(ws, "REVIEW.md")
			existing, _ := os.ReadFile(reviewPath)
			block := fmt.Sprintf("\n## %s\n\n%s\n", title, content)
			if len(existing) == 0 {
				block = "# Repository Review Rules (REVIEW.md)\n" + block
			}
			if !strings.Contains(string(existing), title) {
				if err := os.WriteFile(reviewPath, append(existing, []byte(block)...), 0o644); err != nil {
					return out, err
				}
			}
			out.ReviewMDPath = reviewPath
		}
	}
	return out, nil
}
