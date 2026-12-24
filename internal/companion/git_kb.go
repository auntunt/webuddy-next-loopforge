package companion

import (
	"agentflow/internal/textmatch"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/goccy/go-yaml"
)

// GitKBStore manages a local Markdown knowledge repository.
type GitKBStore struct{ cfg Config }

// Serialize Git operations across the short-lived stores created by HTTP handlers.
var gitKBMu sync.RWMutex

type GitKBSyncResult struct {
	Dirty        bool             `json:"dirty,omitempty"`
	DirtyFiles   []string         `json:"dirtyFiles,omitempty"`
	Warnings     []string         `json:"warnings,omitempty"`
	RepoURL      string           `json:"repoUrl"`
	Branch       string           `json:"branch"`
	LocalPath    string           `json:"localPath"`
	SnippetCount int              `json:"snippetCount"`
	HeadSHA      string           `json:"headSha"`
	SyncedAt     string           `json:"syncedAt"`
	Unchanged    bool             `json:"unchanged,omitempty"`
	Snippets     []ContextSnippet `json:"snippets"`
}
type GitKBPublishRequest struct {
	Title        string   `json:"title"`
	Category     string   `json:"category"`
	Content      string   `json:"content"`
	Summary      string   `json:"summary"`
	Tags         []string `json:"tags"`
	ProjectID    string   `json:"projectId,omitempty"`
	Scope        string   `json:"scope,omitempty"` // "project" | "org"
	Commit       bool     `json:"commit"`
	CreateBranch bool     `json:"createBranch"`
	Push         bool     `json:"push"`
}
type GitKBPublishResult struct {
	Deduplicated   bool   `json:"deduplicated,omitempty"`
	FilePath       string `json:"filePath"`
	RelativePath   string `json:"relativePath"`
	Branch         string `json:"branch"`
	CommitSHA      string `json:"commitSha"`
	Pushed         bool   `json:"pushed"`
	FallbackBranch bool   `json:"fallbackBranch,omitempty"`
	ProjectID      string `json:"projectId,omitempty"`
	Scope          string `json:"scope,omitempty"`
}

type gitKBMetadata struct {
	Title     string `yaml:"title"`
	Category  string `yaml:"category"`
	Summary   string `yaml:"summary"`
	Tags      any    `yaml:"tags"`
	ProjectID string `yaml:"projectId,omitempty"`
	Scope     string `yaml:"scope,omitempty"`
	UpdatedAt string `yaml:"updatedAt,omitempty"`
}

func normalizeGitKBScope(scope, projectID string) string {
	s := strings.ToLower(strings.TrimSpace(scope))
	if s == "project" || s == "org" {
		return s
	}
	if strings.TrimSpace(projectID) != "" {
		return "project"
	}
	return "org"
}

func (s GitKBStore) List(query string) ([]ContextSnippet, error) {
	items, _, err := s.list(query)
	return items, err
}

func (s GitKBStore) list(query string) ([]ContextSnippet, []string, error) {
	gitKBMu.RLock()
	defer gitKBMu.RUnlock()
	return s.listLocked(query)
}

func (s GitKBStore) listLocked(query string) ([]ContextSnippet, []string, error) {
	var warnings []string
	normalizeConfig(&s.cfg)
	snippets := []ContextSnippet{}
	root := s.cfg.GitKBLocalPath
	if st, err := os.Stat(root); errors.Is(err, os.ErrNotExist) {
		return snippets, nil, nil
	} else if err != nil {
		return nil, nil, err
	} else if !st.IsDir() {
		return nil, nil, fmt.Errorf("KB path is not a directory: %s", root)
	}
	query = strings.ToLower(strings.TrimSpace(query))
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if path != root && strings.HasPrefix(d.Name(), ".") {
				return filepath.SkipDir
			}
			return nil
		}
		if d.Type()&os.ModeSymlink != 0 || !strings.EqualFold(filepath.Ext(path), ".md") {
			return nil
		}
		if !d.Type().IsRegular() {
			return nil
		}
		f, err := os.Open(path)
		if err != nil {
			return err
		}
		defer f.Close()
		raw, err := io.ReadAll(io.LimitReader(f, (1<<20)+1))
		if len(raw) > 1<<20 {
			warnings = append(warnings, d.Name()+": exceeds 1 MiB")
			return nil
		}
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		content := strings.ReplaceAll(string(raw), "\r\n", "\n")
		if strings.EqualFold(rel, "README.md") && len([]rune(strings.Join(strings.Fields(content), ""))) < 20 {
			return nil
		}
		meta := gitKBMetadata{}
		lines := strings.Split(content, "\n")
		if len(lines) > 0 && strings.TrimSpace(lines[0]) == "---" {
			for i := 1; i < len(lines); i++ {
				if strings.TrimSpace(lines[i]) == "---" {
					if err := yaml.Unmarshal([]byte(strings.Join(lines[1:i], "\n")), &meta); err != nil {
						warnings = append(warnings, rel+": invalid frontmatter")
						meta = gitKBMetadata{}
						break
					}
					content = strings.Join(lines[i+1:], "\n")
					break
				}
			}
		}
		title := meta.Title
		if strings.TrimSpace(title) == "" {
			for _, line := range strings.Split(content, "\n") {
				if strings.HasPrefix(line, "# ") {
					title = strings.TrimSpace(strings.TrimPrefix(line, "# "))
					break
				}
			}
		}
		fallback := strings.NewReplacer("-", " ", "_", " ").Replace(strings.TrimSuffix(d.Name(), filepath.Ext(d.Name())))
		category := "general"
		if parts := strings.Split(rel, "/"); len(parts) > 1 {
			category = parts[0]
		}
		tags := []string{}
		switch v := meta.Tags.(type) {
		case string:
			for _, tag := range strings.Split(v, ",") {
				if tag = strings.TrimSpace(tag); tag != "" {
					tags = append(tags, tag)
				}
			}
		case []any:
			for _, tag := range v {
				if value, ok := tag.(string); ok {
					tags = append(tags, value)
				}
			}
		}
		srcPID := strings.TrimSpace(meta.ProjectID)
		scope := normalizeGitKBScope(meta.Scope, srcPID)
		sn := ContextSnippet{
			ID:              "git_kb:" + rel,
			Source:          "git_kb",
			Title:           firstNonEmptyStr(title, fallback),
			Category:        firstNonEmptyStr(meta.Category, category),
			Summary:         meta.Summary,
			Tags:            tags,
			Content:         strings.TrimSpace(content),
			Scope:           scope,
			SourceProjectID: srcPID,
		}
		if textmatch.Score(query, sn.Title, sn.Summary, sn.Category, strings.Join(sn.Tags, " "), sn.Content) > 0 {
			snippets = append(snippets, sn)
		}
		return nil
	})
	return snippets, warnings, err
}

func (s GitKBStore) Sync(ctx context.Context) (*GitKBSyncResult, error) {
	gitKBMu.Lock()
	defer gitKBMu.Unlock()
	return s.syncLocked(ctx, true)
}

func (s GitKBStore) syncLocked(ctx context.Context, withSnippets bool) (*GitKBSyncResult, error) {
	normalizeConfig(&s.cfg)
	root, err := filepath.Abs(s.cfg.GitKBLocalPath)
	if err != nil {
		return nil, err
	}
	s.cfg.GitKBLocalPath = root
	if err := os.MkdirAll(filepath.Dir(root), 0o755); err != nil {
		return nil, err
	}
	branch := s.cfg.GitKBBranch
	unchanged := false
	var dirty []string
	if _, err := os.Stat(filepath.Join(root, ".git")); err == nil {
		status, err := gitOutput(ctx, root, "status", "--porcelain", "-z", "--no-renames", "--untracked-files=all")
		if err != nil {
			return nil, err
		}
		for _, line := range strings.Split(status, "\x00") {
			if len(line) > 3 {
				dirty = append(dirty, line[3:])
			}
		}
	}
	// Keep unpublished edits intact, including untracked files.
	if len(dirty) == 0 && s.cfg.GitKBRepoURL != "" {
		if _, err := gitOutput(ctx, filepath.Dir(root), "check-ref-format", "--branch", branch); err != nil {
			return nil, err
		}
		if _, err := os.Stat(filepath.Join(root, ".git")); errors.Is(err, os.ErrNotExist) {
			if err := runGit(ctx, filepath.Dir(root), "clone", "--branch", branch, "--single-branch", "--", s.cfg.GitKBRepoURL, root); err != nil {
				return nil, err
			}
		} else if err != nil {
			return nil, err
		} else {
			current, err := gitOutput(ctx, root, "branch", "--show-current")
			if err != nil {
				return nil, err
			}
			localHead, _ := gitOutput(ctx, root, "rev-parse", "HEAD")
			// Fast-path: probe remote ref via ls-remote to avoid redundant fetch/pull storms.
			if strings.TrimSpace(current) == branch && strings.TrimSpace(localHead) != "" {
				if lsOut, lsErr := gitOutput(ctx, root, "ls-remote", "origin", "refs/heads/"+branch); lsErr == nil {
					if fields := strings.Fields(lsOut); len(fields) > 0 && fields[0] == strings.TrimSpace(localHead) {
						unchanged = true
					}
				}
			}
			if !unchanged {
				if err := runGit(ctx, root, "fetch", "origin", branch); err != nil {
					return nil, err
				}
				if strings.TrimSpace(current) != branch {
					if _, err := gitOutput(ctx, root, "show-ref", "--verify", "refs/heads/"+branch); err == nil {
						if err := runGit(ctx, root, "checkout", branch); err != nil {
							return nil, err
						}
					} else if err := runGit(ctx, root, "checkout", "-b", branch, "FETCH_HEAD"); err != nil {
						return nil, err
					}
				}
				if err := runGit(ctx, root, "pull", "--rebase", "origin", branch); err != nil {
					_ = runGit(ctx, root, "rebase", "--abort")
					return nil, err
				}
			}
		}
	} else if err := os.MkdirAll(root, 0o755); err != nil {
		return nil, err
	}
	head := ""
	if _, err := os.Stat(filepath.Join(root, ".git")); err == nil {
		head, err = gitOutput(ctx, root, "rev-parse", "HEAD")
		if err != nil {
			return nil, err
		}
	}
	res := &GitKBSyncResult{RepoURL: s.cfg.GitKBRepoURL, Branch: branch, LocalPath: root, HeadSHA: strings.TrimSpace(head), SyncedAt: time.Now().UTC().Format(time.RFC3339), Unchanged: unchanged, Dirty: len(dirty) > 0, DirtyFiles: dirty}
	if withSnippets {
		res.Snippets, res.Warnings, err = s.listLocked("")
		res.SnippetCount = len(res.Snippets)
	}
	return res, err
}

func gitKBSlug(value string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(value) {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || unicode.Is(unicode.Han, r) {
			b.WriteRune(r)
		} else if b.Len() > 0 && !strings.HasSuffix(b.String(), "-") {
			b.WriteByte('-')
		}
	}
	return strings.Trim(b.String(), "-")
}

func (s GitKBStore) Publish(ctx context.Context, req GitKBPublishRequest) (*GitKBPublishResult, error) {
	gitKBMu.Lock()
	defer gitKBMu.Unlock()
	if strings.TrimSpace(req.Title) == "" || strings.TrimSpace(req.Content) == "" {
		return nil, errors.New("title and content are required")
	}
	projectID := strings.TrimSpace(req.ProjectID)
	rawScope := strings.ToLower(strings.TrimSpace(req.Scope))
	if rawScope != "" && rawScope != "project" && rawScope != "org" {
		return nil, errors.New("scope must be project or org")
	}
	scope := normalizeGitKBScope(rawScope, projectID)
	if scope == "project" && projectID == "" {
		return nil, errors.New("projectId is required when scope is project")
	}
	normalizeConfig(&s.cfg)
	root, err := filepath.Abs(s.cfg.GitKBLocalPath)
	if err != nil {
		return nil, err
	}
	title, summary, content := redactSecrets(strings.TrimSpace(req.Title)), redactSecrets(req.Summary), redactSecrets(req.Content)
	slug := gitKBSlug(title)
	if slug == "" {
		slug = fmt.Sprintf("note-%d", time.Now().Unix())
	}
	parts := []string{}
	for _, part := range strings.FieldsFunc(strings.ReplaceAll(req.Category, "..", ""), func(r rune) bool { return r == '/' || r == '\\' }) {
		if safe := gitKBSlug(part); safe != "" {
			parts = append(parts, safe)
		}
	}
	category := firstNonEmptyStr(strings.Join(parts, "/"), "experiences")
	rel := category + "/" + slug + ".md"
	path := filepath.Join(root, filepath.FromSlash(rel))
	// Reject symlinks in the destination path so a category cannot escape the KB.
	cursor := root
	for _, part := range append([]string{""}, strings.Split(rel, "/")...) {
		cursor = filepath.Join(cursor, part)
		if st, err := os.Lstat(cursor); err == nil && st.Mode()&os.ModeSymlink != 0 {
			return nil, fmt.Errorf("KB destination must not be a symlink: %s", cursor)
		} else if err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
	}
	skipWrite, skipCommit := false, false
	if raw, err := os.ReadFile(path); err == nil {
		rawStr := strings.ReplaceAll(string(raw), "\r\n", "\n")
		existingMeta := gitKBMetadata{}
		body := rawStr
		lines := strings.Split(rawStr, "\n")
		if len(lines) > 0 && strings.TrimSpace(lines[0]) == "---" {
			for i := 1; i < len(lines); i++ {
				if strings.TrimSpace(lines[i]) == "---" {
					_ = yaml.Unmarshal([]byte(strings.Join(lines[1:i], "\n")), &existingMeta)
					body = strings.Join(lines[i+1:], "\n")
					break
				}
			}
		}
		existingScope := normalizeGitKBScope(existingMeta.Scope, existingMeta.ProjectID)
		sameScope := existingScope == scope && strings.EqualFold(strings.TrimSpace(existingMeta.ProjectID), projectID)
		if sameScope && strings.TrimSpace(body) == strings.TrimSpace("# "+title+"\n\n"+content) {
			res := &GitKBPublishResult{FilePath: path, RelativePath: rel, Deduplicated: true, ProjectID: projectID, Scope: scope}
			if _, err := os.Stat(filepath.Join(root, ".git")); err != nil {
				return res, nil
			}
			pending, _ := gitOutput(ctx, root, "status", "--porcelain", "--", rel)
			ahead, aheadErr := gitOutput(ctx, root, "rev-list", "--count", "@{u}..HEAD")
			nothingLeft := strings.TrimSpace(pending) == "" && (!req.Push || (aheadErr == nil && strings.TrimSpace(ahead) == "0"))
			if !req.Commit || nothingLeft {
				branch, _ := gitOutput(ctx, root, "branch", "--show-current")
				sha, _ := gitOutput(ctx, root, "log", "-1", "--format=%H", "--", rel)
				res.Branch, res.CommitSHA = strings.TrimSpace(branch), strings.TrimSpace(sha)
				return res, nil
			}
			skipWrite = true
			skipCommit = strings.TrimSpace(pending) == ""
		} else {
			rel = fmt.Sprintf("%s/%s-%x.md", category, slug, time.Now().UnixNano())
			path = filepath.Join(root, filepath.FromSlash(rel))
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if !skipWrite {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return nil, err
		}
		tags := make([]string, len(req.Tags))
		for i, tag := range req.Tags {
			tags[i] = redactSecrets(tag)
		}
		front, err := yaml.Marshal(gitKBMetadata{Title: title, Category: category, Summary: summary, Tags: tags, ProjectID: projectID, Scope: scope, UpdatedAt: time.Now().UTC().Format(time.RFC3339Nano)})
		if err != nil {
			return nil, err
		}
		if err := writeFileAtomic(path, []byte("---\n"+string(front)+"---\n\n# "+title+"\n\n"+content+"\n"), 0o644); err != nil {
			return nil, err
		}
	}
	res := &GitKBPublishResult{FilePath: path, RelativePath: rel, Deduplicated: skipWrite, ProjectID: projectID, Scope: scope}
	if _, err := os.Stat(filepath.Join(root, ".git")); err == nil {
		if req.Commit {
			if !skipCommit {
				for _, identity := range [][2]string{{"user.name", "Webuddy Companion"}, {"user.email", "webuddy-companion@localhost"}} {
					if value, err := gitOutput(ctx, root, "config", identity[0]); err != nil || strings.TrimSpace(value) == "" {
						if err := runGit(ctx, root, "config", "--local", identity[0], identity[1]); err != nil {
							return nil, err
						}
					}
				}
				if req.CreateBranch {
					if err := runGit(ctx, root, "checkout", "-b", fmt.Sprintf("kb/%s-%d", slug, time.Now().UnixNano()), "HEAD"); err != nil {
						return nil, err
					}
				}
				if err := runGit(ctx, root, "add", "--", rel); err != nil {
					return nil, err
				}
				if err := runGit(ctx, root, "commit", "--only", "-m", "kb: "+title, "--", rel); err != nil {
					return nil, err
				}
			}
			sha, err := gitOutput(ctx, root, "rev-parse", "HEAD")
			if err != nil {
				return nil, err
			}
			res.CommitSHA = strings.TrimSpace(sha)
		}
		branch, err := gitOutput(ctx, root, "branch", "--show-current")
		if err != nil {
			return nil, err
		}
		res.Branch = strings.TrimSpace(branch)
		if req.Commit && req.Push {
			if res.Branch == "" {
				return nil, errors.New("cannot push KB from detached HEAD; publish with createBranch")
			}
			if req.CreateBranch {
				if err := runGit(ctx, root, "push", "-u", "origin", res.Branch); err != nil {
					return nil, err
				}
				res.Pushed = true
			} else {
				var pushErr error
				for attempt := 0; attempt < 3; attempt++ {
					if pushErr = runGit(ctx, root, "push", "-u", "origin", res.Branch); pushErr == nil {
						res.Pushed = true
						break
					}
					if fetchErr := runGit(ctx, root, "fetch", "origin", res.Branch); fetchErr != nil {
						break
					}
					if rebaseErr := runGit(ctx, root, "rebase", "origin/"+res.Branch); rebaseErr != nil {
						_ = runGit(ctx, root, "rebase", "--abort")
						fallback := fmt.Sprintf("kb/%s-%d", slug, time.Now().UnixNano())
						if err := runGit(ctx, root, "checkout", "-b", fallback); err != nil {
							return nil, fmt.Errorf("kb push conflict and fallback branch failed: %w", err)
						}
						if err := runGit(ctx, root, "push", "-u", "origin", fallback); err != nil {
							_ = runGit(ctx, root, "checkout", res.Branch)
							return nil, fmt.Errorf("kb push fallback failed: %w", err)
						}
						res.Branch = fallback
						res.FallbackBranch = true
						res.Pushed = true
						if err := runGit(ctx, root, "checkout", s.cfg.GitKBBranch); err != nil {
							return nil, err
						}
						if err := runGit(ctx, root, "reset", "--keep", "origin/"+s.cfg.GitKBBranch); err != nil {
							return nil, err
						}
						break
					}
					if sha, sErr := gitOutput(ctx, root, "rev-parse", "HEAD"); sErr == nil {
						res.CommitSHA = strings.TrimSpace(sha)
					}
				}
				if !res.Pushed {
					return nil, pushErr
				}
			}
		}
	}
	return res, nil
}
