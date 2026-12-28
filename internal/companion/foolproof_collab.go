package companion

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"agentflow/internal/domain"

	"github.com/gin-gonic/gin"
)

const (
	generatedContextFileName  = "context.generated.md"
	userNotesFileName         = "notes.md"
	checkpointHandoffFileName = "checkpoint-handoff.md"
)

// AutoKnowledgeStatus reports the outcome of automatic effective-knowledge syncing
// for a worktree/project.
type AutoKnowledgeStatus struct {
	ProjectID        string `json:"projectId"`
	Revision         string `json:"revision"`
	AppliedCount     int    `json:"appliedCount"`
	MandatoryCount   int    `json:"mandatoryCount"`
	ReferenceCount   int    `json:"referenceCount"`
	Status           string `json:"status"` // applied | offline_cached | warning | needs_diff_confirm | empty
	GeneratedPath    string `json:"generatedPath,omitempty"`
	NotesPath        string `json:"notesPath,omitempty"`
	ContextFilePath  string `json:"contextFilePath,omitempty"`
	MandatoryWarning string `json:"mandatoryWarning,omitempty"`
	NeedsDiffConfirm bool   `json:"needsDiffConfirm,omitempty"`
	OfflineCached    bool   `json:"offlineCached,omitempty"`
	Message          string `json:"message"`
}

// ProjectReadiness reports the 4 honest, verified readiness checks for a project on this device.
type ProjectReadiness struct {
	ProjectID           string   `json:"projectId"`
	Joined              bool     `json:"joined"`
	CodeReady           bool     `json:"codeReady"`
	CodeSourceKind      string   `json:"codeSourceKind"` // local_cached | clone_url | baseline_snapshot | missing
	KnowledgeApplied    bool     `json:"knowledgeApplied"`
	KnowledgeCount      int      `json:"knowledgeCount"`
	MandatoryCount      int      `json:"mandatoryCount"`
	KnowledgeRevision   string   `json:"knowledgeRevision,omitempty"`
	KnowledgeWarning    string   `json:"knowledgeWarning,omitempty"`
	EnvReady            bool     `json:"envReady"`
	AvailableTools      []string `json:"availableTools"`
	ActionCode          string   `json:"actionCode"` // ready | auto_prepare | bind_local_dir | git_auth_needed | use_team_device
	ActionLabel         string   `json:"actionLabel"`
	Summary             string   `json:"summary"`
	HasCloneURL         bool     `json:"hasCloneUrl"`
	HasBaselineSnapshot bool     `json:"hasBaselineSnapshot"`
	LocalRepoPath       string   `json:"localRepoPath,omitempty"`
}

// EnsureProjectReadyRequest triggers zero-config project setup on the current device.
type EnsureProjectReadyRequest struct {
	ProjectID string `json:"projectId"`
	Branch    string `json:"branch,omitempty"`
	TicketID  string `json:"ticketId,omitempty"`
}

// EnsureProjectReadyResult summarizes the prepared project workspace.
type EnsureProjectReadyResult struct {
	ProjectID       string               `json:"projectId"`
	CodeReady       bool                 `json:"codeReady"`
	SourceUsed      string               `json:"sourceUsed"` // local_cache | git_clone | baseline_snapshot | none
	RepoPath        string               `json:"repoPath,omitempty"`
	Worktree        *WorktreeEntry       `json:"worktree,omitempty"`
	KnowledgeStatus *AutoKnowledgeStatus `json:"knowledgeStatus,omitempty"`
	ActionCode      string               `json:"actionCode,omitempty"`
	Message         string               `json:"message"`
}

// CreateCheckpointRequest creates a unified WorkCheckpoint handoff package.
type CreateCheckpointRequest struct {
	WorktreePath   string   `json:"worktreePath,omitempty"`
	WorktreeID     string   `json:"worktreeId,omitempty"`
	ProjectID      string   `json:"projectId,omitempty"`
	WorkItemID     string   `json:"workItemId,omitempty"`
	CollabMode     string   `json:"collabMode,omitempty"` // watch | co_work | handoff
	TargetUserID   int64    `json:"targetUserId,omitempty"`
	TargetUserName string   `json:"targetUserName,omitempty"`
	Goal           string   `json:"goal,omitempty"`
	Completed      []string `json:"completed,omitempty"`
	Decisions      []string `json:"decisions,omitempty"`
	Remaining      []string `json:"remaining,omitempty"`
	Visibility     string   `json:"visibility,omitempty"` // private | project
}

// ContinueCheckpointRequest restores a WorkCheckpoint onto this machine with strict TreeSHA verification.
type ContinueCheckpointRequest struct {
	CheckpointID string `json:"checkpointId"`
	CollabMode   string `json:"collabMode,omitempty"` // handoff | co_work
	Tool         string `json:"tool,omitempty"`
	Wake         bool   `json:"wake,omitempty"`
	RepoPath     string `json:"repoPath,omitempty"`
}

// ContinueCheckpointResult reports verified checkpoint restoration outcome.
type ContinueCheckpointResult struct {
	CheckpointID     string               `json:"checkpointId"`
	ProjectID        string               `json:"projectId"`
	WorkItemID       string               `json:"workItemId,omitempty"`
	Status           string               `json:"status"` // restored | incomplete | discussion_only | error
	CodeRestored     bool                 `json:"codeRestored"`
	DiscussionOnly   bool                 `json:"discussionOnly,omitempty"`
	TreeMatched      bool                 `json:"treeMatched"`
	ExpectedTreeSHA  string               `json:"expectedTreeSha,omitempty"`
	ActualTreeSHA    string               `json:"actualTreeSha,omitempty"`
	TransferUsed     string               `json:"transferUsed,omitempty"` // git_commit | checkpoint_snapshot | none
	SessionMode      string               `json:"sessionMode,omitempty"`  // native_resume | context_injected
	ToolID           string               `json:"toolId,omitempty"`
	HandoffPath      string               `json:"handoffPath,omitempty"`
	Worktree         *WorktreeEntry       `json:"worktree,omitempty"`
	KnowledgeStatus  *AutoKnowledgeStatus `json:"knowledgeStatus,omitempty"`
	ModelCallsMade   int                  `json:"modelCallsMade"`
	RefetchAvailable bool                 `json:"refetchAvailable,omitempty"`
	Message          string               `json:"message"`
}

func (s *Service) fetchProjectWorkspaceSpec(ctx context.Context, projectID string) (*domain.ProjectWorkspaceSpec, error) {
	pid := strings.TrimSpace(projectID)
	if pid == "" {
		return nil, errors.New("projectId is required")
	}
	raw, status, _, err := s.companionServerHTTPRequest(ctx, http.MethodGet, "/api/v1/projects/"+url.PathEscape(pid)+"/workspace-spec", nil, "")
	if err != nil {
		return nil, err
	}
	if status >= 300 {
		return nil, fmt.Errorf("获取项目配置失败 (%d): %s", status, strings.TrimSpace(string(raw)))
	}
	var env struct {
		Spec domain.ProjectWorkspaceSpec `json:"spec"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, err
	}
	return &env.Spec, nil
}

var errEffectiveKnowledgeUnsupported = errors.New("effective_knowledge_unsupported")

func (s *Service) fetchEffectiveKnowledgeBundle(ctx context.Context, projectID string) (*domain.EffectiveKnowledgeBundle, error) {
	pid := strings.TrimSpace(projectID)
	if pid == "" {
		return nil, errors.New("projectId is required")
	}
	raw, status, _, err := s.companionServerHTTPRequest(ctx, http.MethodGet, "/api/v1/projects/"+url.PathEscape(pid)+"/effective-knowledge", nil, "")
	if err != nil {
		return nil, err
	}
	if status == http.StatusNotFound {
		return nil, errEffectiveKnowledgeUnsupported
	}
	if status >= 300 {
		return nil, fmt.Errorf("获取项目生效规范失败 (%d): %s", status, strings.TrimSpace(string(raw)))
	}
	var bundle domain.EffectiveKnowledgeBundle
	if err := json.Unmarshal(raw, &bundle); err != nil {
		return nil, err
	}
	return &bundle, nil
}

func (s *Service) rememberInternalRepoPath(key, repoPath string) {
	k := strings.TrimSpace(key)
	p := canonicalPath(repoPath)
	if s == nil || k == "" || p == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var changed bool
	if strings.HasPrefix(k, projectKeyPrefix) {
		changed = workspaceBindings.SetProjectRepoPath(&s.cfg, k, p)
	} else {
		changed = workspaceBindings.SetExplicitRepoPath(&s.cfg, k, p)
	}
	if changed {
		_ = SaveConfig(s.cfg)
	}
}

func renderEffectiveKnowledgeMarkdown(bundle domain.EffectiveKnowledgeBundle) string {
	var b strings.Builder
	b.WriteString(fmt.Sprintf("# 项目规范与经验（自动生效 · 版本 `%s`）\n\n", bundle.Revision))
	b.WriteString("> 由 Webuddy 自动同步维护，请勿直接编辑此文件；个人手写备注请写在 `.webuddy/notes.md`。\n\n")
	if len(bundle.Items) == 0 {
		b.WriteString("当前项目暂无已发布的团队规范或经验。\n")
		return b.String()
	}
	rules := make([]domain.EffectiveKnowledgeItem, 0)
	refs := make([]domain.EffectiveKnowledgeItem, 0)
	for _, it := range bundle.Items {
		if it.Mandatory {
			rules = append(rules, it)
		} else {
			refs = append(refs, it)
		}
	}
	if len(rules) > 0 {
		b.WriteString("## 必守规范（自动生效）\n\n")
		for i, it := range rules {
			b.WriteString(fmt.Sprintf("### %d. %s\n\n%s\n\n", i+1, it.Title, strings.TrimSpace(it.Content)))
		}
	}
	if len(refs) > 0 {
		b.WriteString("## 参考资料\n\n")
		for i, it := range refs {
			b.WriteString(fmt.Sprintf("### %d. %s\n\n%s\n\n", i+1, it.Title, strings.TrimSpace(it.Content)))
		}
	}
	return b.String()
}

// AutoApplyEffectiveKnowledge fetches the project's active rules & references and
// automatically writes them into .webuddy/context.generated.md (keeping .webuddy/notes.md
// strictly untouched). For backwards compatibility with existing CLI flows, it updates
// the managed block inside .webuddy/context.md ONLY when missing or untampered.
func AutoApplyEffectiveKnowledge(ctx context.Context, svc *Service, wtPath, projectID string) (*AutoKnowledgeStatus, error) {
	wtPath = strings.TrimSpace(wtPath)
	pid := strings.TrimSpace(projectID)
	out := &AutoKnowledgeStatus{ProjectID: pid, Status: "empty"}
	if wtPath == "" {
		out.Message = "未绑定本地工作区"
		return out, nil
	}
	if pid == "" {
		out.Message = "未关联团队项目，跳过云端规范同步"
		return out, nil
	}
	ctxDir := filepath.Join(wtPath, contextDirName)
	if err := os.MkdirAll(ctxDir, 0o755); err != nil {
		return nil, err
	}
	out.GeneratedPath = filepath.Join(ctxDir, generatedContextFileName)
	out.NotesPath = filepath.Join(ctxDir, userNotesFileName)
	out.ContextFilePath = filepath.Join(ctxDir, contextFileName)

	// Fetch authoritative effective knowledge from server.
	bundle, err := svc.fetchEffectiveKnowledgeBundle(ctx, pid)
	if err != nil {
		if errors.Is(err, errEffectiveKnowledgeUnsupported) {
			out.Status = "unsupported"
			out.Message = "当前服务端暂未启用项目规范自动同步"
			return out, nil
		}
		// Check cached metadata honestly: never silently claim mandatory rules are fresh if unreachable.
		prevMeta, found := readContextMetaWithFound(ctxDir)
		if found && prevMeta.MandatoryCount > 0 {
			out.Status = "warning"
			out.OfflineCached = true
			out.MandatoryCount = prevMeta.MandatoryCount
			out.AppliedCount = prevMeta.SnippetCount
			out.MandatoryWarning = fmt.Sprintf("暂时无法核验项目 %d 条必守规范（%v），已保留本地缓存，请恢复连接后重试。", prevMeta.MandatoryCount, err)
			out.Message = out.MandatoryWarning
			return out, nil
		}
		out.Status = "warning"
		out.OfflineCached = true
		out.MandatoryWarning = fmt.Sprintf("暂时无法获取项目最新规范（%v），请检查网络连接。", err)
		out.Message = out.MandatoryWarning
		return out, nil
	}

	out.Revision = bundle.Revision
	out.AppliedCount = len(bundle.Items)
	out.MandatoryCount = bundle.MandatoryCount
	out.ReferenceCount = bundle.ReferenceCount

	generatedMD := renderEffectiveKnowledgeMarkdown(*bundle)
	if wErr := os.WriteFile(out.GeneratedPath, []byte(generatedMD), 0o600); wErr != nil {
		return nil, wErr
	}

	// Read optional user notes (never overwritten by system).
	notesRaw, _ := os.ReadFile(out.NotesPath)
	notesText := strings.TrimSpace(string(notesRaw))

	// Update .webuddy/context.md compatibly without clobbering manual edits.
	existingRaw, readErr := os.ReadFile(out.ContextFilePath)
	writtenKeys := make([]string, 0, len(bundle.Items))
	writtenItems := make([]contextWrittenItem, 0, len(bundle.Items))
	for _, it := range bundle.Items {
		writtenKeys = append(writtenKeys, it.Key)
		writtenItems = append(writtenItems, contextWrittenItem{
			Key:           it.Key,
			Source:        it.SourceType,
			ID:            it.ID,
			Title:         it.Title,
			Summary:       it.Summary,
			Content:       it.Content,
			ContentSHA256: it.ContentSHA,
		})
	}

	managedInner := strings.TrimSpace(generatedMD)
	if notesText != "" {
		managedInner += "\n\n---\n\n## 个人手写备注\n\n" + notesText + "\n"
	}
	managedBlock := wrapManagedContextBlock(managedInner)
	finalContextContent := managedBlock + "\n"

	if os.IsNotExist(readErr) {
		if err := os.WriteFile(out.ContextFilePath, []byte(finalContextContent), 0o600); err != nil {
			return nil, err
		}
	} else if readErr != nil {
		return nil, fmt.Errorf("读取现有 .webuddy/context.md 失败: %w", readErr)
	} else {
		rawStr := string(existingRaw)
		if !strings.Contains(rawStr, contextStartMarker) && !strings.Contains(rawStr, contextEndPrefix) {
			// Pure handwritten legacy context.md: preserve it intact above managed block!
			finalContextContent = strings.TrimRight(rawStr, "\n") + "\n\n" + managedBlock + "\n"
			if err := os.WriteFile(out.ContextFilePath, []byte(finalContextContent), 0o600); err != nil {
				return nil, err
			}
		} else {
			prefix, oldInner, suffix, expectedHash, state := parseManagedContextBlock(rawStr)
			if state == "ok" && shortContextSHA256(oldInner) == expectedHash {
				var rebuilt strings.Builder
				rebuilt.WriteString(prefix)
				rebuilt.WriteString(managedBlock)
				rebuilt.WriteString(suffix)
				if !strings.HasSuffix(rebuilt.String(), "\n") {
					rebuilt.WriteByte('\n')
				}
				finalContextContent = rebuilt.String()
				if err := os.WriteFile(out.ContextFilePath, []byte(finalContextContent), 0o600); err != nil {
					return nil, err
				}
			} else {
				// User manually edited inside legacy managed block: NEVER silently overwrite!
				out.NeedsDiffConfirm = true
				out.Status = "needs_diff_confirm"
				out.MandatoryWarning = "检测到旧 .webuddy/context.md 自动区存在手工改动，已保护原文件并将最新项目规范写入 .webuddy/context.generated.md，请确认后再合并。"
			}
		}
	}

	// Derive InnerSHA256 strictly from the actual written managed block so notes trailing newlines never mismatch.
	actualInner := managedInner
	if _, parsedInner, _, _, st := parseManagedContextBlock(finalContextContent); st == "ok" {
		actualInner = parsedInner
	}
	meta := contextFileMeta{
		MetaVersion:       2,
		ProjectID:         pid,
		AutoManaged:       !out.NeedsDiffConfirm,
		SnippetCount:      len(bundle.Items),
		MandatoryCount:    bundle.MandatoryCount,
		KnowledgeRevision: bundle.Revision,
		WrittenKeys:       writtenKeys,
		WrittenItems:      writtenItems,
		UpdatedAt:         time.Now().UTC().Format(time.RFC3339),
		ContextSHA256:     fullContextSHA256(finalContextContent),
		InnerSHA256:       fullContextSHA256(actualInner),
	}
	metaBytes, err := json.MarshalIndent(meta, "", "  ")
	if err != nil {
		return nil, err
	}
	if err := writeFileAtomic(filepath.Join(ctxDir, contextMetaFileName), metaBytes, 0o600); err != nil {
		return nil, fmt.Errorf("写入项目规范元数据失败: %w", err)
	}

	if commonDir, cErr := canonicalGitCommonDir(ctx, wtPath); cErr == nil && commonDir != "" {
		_ = ensureGitExclude(commonDir, ManagedGitExcludePatterns())
	}

	if !out.NeedsDiffConfirm {
		if len(bundle.Items) == 0 {
			out.Status = "empty"
			out.Message = "当前项目暂无已发布规范"
		} else {
			out.Status = "applied"
			out.Message = fmt.Sprintf("✓ 已自动应用 %d 条项目规范（版本 %s）", len(bundle.Items), bundle.Revision)
		}
	} else {
		out.Message = out.MandatoryWarning
	}
	return out, nil
}

// CheckProjectReadiness performs honest, real-time checks of whether this device
// can open and work on projectID right now.
func (s *Service) CheckProjectReadiness(ctx context.Context, projectID string) (*ProjectReadiness, error) {
	pid := strings.TrimSpace(projectID)
	out := &ProjectReadiness{
		ProjectID:      pid,
		CodeSourceKind: "missing",
		AvailableTools: []string{},
	}
	if pid == "" {
		return out, errors.New("projectId is required")
	}

	// 1. Check installed AI tools on this machine.
	for _, t := range s.Tools() {
		if t.Available && t.Kind == ToolKindTUI {
			out.AvailableTools = append(out.AvailableTools, t.ID)
		}
	}
	sort.Strings(out.AvailableTools)
	out.EnvReady = len(out.AvailableTools) > 0

	// 2. Fetch project workspace spec (proves joined & readable).
	spec, err := s.fetchProjectWorkspaceSpec(ctx, pid)
	if err != nil {
		out.Joined = false
		out.ActionCode = "use_team_device"
		out.ActionLabel = "检查项目权限或登录状态"
		out.Summary = fmt.Sprintf("无法读取项目信息：%v", err)
		return out, nil
	}
	out.Joined = true
	out.HasCloneURL = strings.TrimSpace(spec.RepoCloneURL) != ""
	out.HasBaselineSnapshot = spec.HasBaselineSnapshot
	out.KnowledgeRevision = spec.KnowledgeRevision

	// 3. Check local code availability honestly.
	cfg := s.Config()
	if resolved := cfg.ResolveRepoPath("", spec.RepositoryID, spec.RepoName, spec.RepoCloneURL); resolved != "" {
		if top, gErr := gitOutput(ctx, resolved, "rev-parse", "--show-toplevel"); gErr == nil {
			out.CodeReady = true
			out.CodeSourceKind = "local_cached"
			out.LocalRepoPath = strings.TrimSpace(top)
		}
	}
	if !out.CodeReady {
		if p := expandHome(workspaceBindings.LookupProjectRepoPath(cfg, pid)); p != "" {
			if top, gErr := gitOutput(ctx, p, "rev-parse", "--show-toplevel"); gErr == nil {
				out.CodeReady = true
				out.CodeSourceKind = "local_cached"
				out.LocalRepoPath = strings.TrimSpace(top)
			}
		}
	}
	if !out.CodeReady {
		switch {
		case out.HasCloneURL:
			out.CodeSourceKind = "clone_url"
		case out.HasBaselineSnapshot:
			out.CodeSourceKind = "baseline_snapshot"
		default:
			out.CodeSourceKind = "missing"
		}
	}

	// 4. Check effective knowledge status honestly (only mark applied when local metadata matches server revision).
	if bundle, kErr := s.fetchEffectiveKnowledgeBundle(ctx, pid); kErr == nil {
		out.KnowledgeRevision = bundle.Revision
		out.KnowledgeCount = len(bundle.Items)
		out.MandatoryCount = bundle.MandatoryCount
		if out.LocalRepoPath != "" {
			if meta, ok := readContextMetaWithFound(filepath.Join(out.LocalRepoPath, contextDirName)); ok && meta.KnowledgeRevision == bundle.Revision {
				out.KnowledgeApplied = true
			}
		}
		if !out.KnowledgeApplied && s.Worktrees != nil {
			for _, wt := range s.Worktrees.List(ctx, nil) {
				if wt.ProjectID == pid {
					if meta, ok := readContextMetaWithFound(filepath.Join(wt.Path, contextDirName)); ok && meta.KnowledgeRevision == bundle.Revision {
						out.KnowledgeApplied = true
						break
					}
				}
			}
		}
	} else {
		out.KnowledgeWarning = kErr.Error()
	}

	switch {
	case out.CodeReady && out.EnvReady && out.KnowledgeApplied:
		out.ActionCode = "ready"
		out.ActionLabel = "开始工作"
		out.Summary = "项目代码、团队规范与本机环境已就绪，可以直接开始开发"
	case out.CodeReady && out.EnvReady:
		out.ActionCode = "auto_prepare"
		out.ActionLabel = "同步最新规范"
		out.Summary = "代码已就绪，点击同步最新项目规范后开始工作"
	case out.CodeSourceKind == "clone_url" || out.CodeSourceKind == "baseline_snapshot":
		out.ActionCode = "auto_prepare"
		out.ActionLabel = "一键准备项目"
		if out.CodeSourceKind == "clone_url" {
			out.Summary = "点击后将自动克隆项目代码并应用团队规范"
		} else {
			out.Summary = "点击后将自动下载项目基线快照并应用团队规范"
		}
	default:
		out.ActionCode = "bind_local_dir"
		out.ActionLabel = "绑定本地代码目录并共享"
		out.Summary = "项目尚未配置远程 Git 地址或基线快照，请由负责人绑定一次本地代码目录"
	}
	return out, nil
}

func hasWorktreeDirtyOrUserNotes(ctx context.Context, dir string) bool {
	if dirty, err := isWorktreeDirty(ctx, dir); err != nil || dirty {
		return true
	}
	ctxDir := filepath.Join(dir, contextDirName)
	if _, err := os.Stat(filepath.Join(ctxDir, userNotesFileName)); err == nil {
		return true
	}
	if _, err := os.Stat(filepath.Join(ctxDir, contextFileName)); err == nil {
		meta, ok := readContextMetaWithFound(ctxDir)
		if !ok || !meta.AutoManaged {
			return true
		}
	}
	return false
}

func (s *Service) isValidCachedProjectRepo(ctx context.Context, rawPath string, spec *domain.ProjectWorkspaceSpec) (string, bool) {
	if strings.TrimSpace(rawPath) == "" {
		return "", false
	}
	top, gErr := gitOutput(ctx, rawPath, "rev-parse", "--show-toplevel")
	if gErr != nil {
		return "", false
	}
	cand := canonicalPath(strings.TrimSpace(top))
	if spec != nil && strings.TrimSpace(spec.RepoCloneURL) != "" {
		if err := verifyRepoOriginIfConfigured(ctx, cand, spec.RepoCloneURL, true); err != nil {
			return "", false
		}
	}
	if spec != nil && strings.TrimSpace(spec.RepoCloneURL) == "" && spec.HasBaselineSnapshot {
		wantSHA := strings.TrimSpace(spec.BaselineSnapshotSHA256)
		wantTree := strings.TrimSpace(spec.BaselineTreeSHA)
		if wantSHA == "" || wantTree == "" {
			return "", false
		}
		if hasWorktreeDirtyOrUserNotes(ctx, cand) {
			return "", false
		}
		cachedSHA, err := os.ReadFile(filepath.Join(cand, contextDirName, "baseline.sha256"))
		if err != nil || !strings.EqualFold(strings.TrimSpace(string(cachedSHA)), wantSHA) {
			return "", false
		}
		curTree, tErr := ComputeBusinessTreeSHA(ctx, cand)
		if tErr != nil || !strings.EqualFold(curTree, wantTree) {
			return "", false
		}
	}
	return cand, true
}

func (s *Service) initRepoFromBaselineTarGz(ctx context.Context, projectID, baseBranch, expectedSHA256, expectedTreeSHA string, archiveBytes []byte) (string, error) {
	if len(archiveBytes) == 0 {
		return "", errors.New("代码快照为空")
	}
	wantSHA := strings.TrimSpace(expectedSHA256)
	wantTree := strings.TrimSpace(expectedTreeSHA)
	if wantSHA == "" || wantTree == "" {
		return "", errors.New("基线快照缺少必要的 SHA-256 或 Tree SHA 校验信息")
	}
	actualSHA := sha256HexBytes(archiveBytes)
	if !strings.EqualFold(wantSHA, actualSHA) {
		return "", fmt.Errorf("代码快照校验失败 (SHA-256 mismatch)")
	}
	branch := firstNonEmptyStr(baseBranch, "main")
	target := filepath.Join(s.Config().RepoCacheRoot, "project-"+sanitizeSlug(projectID)+"-snapshot")
	if info, err := os.Stat(filepath.Join(target, ".git")); err == nil && info.IsDir() {
		if !hasWorktreeDirtyOrUserNotes(ctx, target) {
			if curTree, tErr := ComputeBusinessTreeSHA(ctx, target); tErr == nil && strings.EqualFold(curTree, wantTree) {
				cachedSHA, _ := os.ReadFile(filepath.Join(target, contextDirName, "baseline.sha256"))
				if strings.TrimSpace(string(cachedSHA)) == actualSHA {
					return target, nil
				}
			}
		}
		target = fmt.Sprintf("%s-%d", target, time.Now().UnixNano()%1000000)
	}
	if err := os.MkdirAll(target, 0o755); err != nil {
		return "", err
	}
	if err := runGit(ctx, target, "init", "-b", branch); err != nil {
		if err2 := runGit(ctx, target, "init"); err2 != nil {
			return "", err2
		}
		if err3 := runGit(ctx, target, "checkout", "-B", branch); err3 != nil {
			return "", err3
		}
	}
	if err := extractFrozenTarGz(target, archiveBytes); err != nil {
		return "", fmt.Errorf("解压代码快照失败: %w", err)
	}
	if commonDir, cErr := canonicalGitCommonDir(ctx, target); cErr == nil && commonDir != "" {
		_ = ensureGitExclude(commonDir, ManagedGitExcludePatternsWith(".webuddy/baseline.sha256"))
	}
	actualTree, tErr := ComputeBusinessTreeSHA(ctx, target)
	if tErr != nil || !strings.EqualFold(actualTree, wantTree) {
		return "", fmt.Errorf("基线快照文件树校验失败（期望 %s，实际 %s）", shortHash(wantTree), shortHash(actualTree))
	}
	authorEnv := []string{
		"GIT_AUTHOR_NAME=Webuddy Baseline",
		"GIT_AUTHOR_EMAIL=baseline@webuddy.local",
		"GIT_COMMITTER_NAME=Webuddy Baseline",
		"GIT_COMMITTER_EMAIL=baseline@webuddy.local",
	}
	if err := runGit(ctx, target, "add", "-A"); err != nil {
		return "", fmt.Errorf("初始化基线仓库暂存失败: %w", err)
	}
	if _, err := gitOutputWithEnv(ctx, target, authorEnv, "commit", "--allow-empty", "-m", "webuddy: initial project baseline snapshot"); err != nil {
		return "", fmt.Errorf("初始化基线仓库提交失败: %w", err)
	}
	_ = os.MkdirAll(filepath.Join(target, contextDirName), 0o755)
	_ = os.WriteFile(filepath.Join(target, contextDirName, "baseline.sha256"), []byte(actualSHA), 0o600)
	return canonicalPath(target), nil
}

func shortHash(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > 12 {
		return s[:12]
	}
	return s
}

// EnsureProjectReady automatically resolves/clones a repo (or initializes from baseline snapshot),
// caches the internal mapping invisibly, ensures an isolated worktree, and auto-applies effective knowledge.
func (s *Service) EnsureProjectReady(ctx context.Context, req EnsureProjectReadyRequest) (*EnsureProjectReadyResult, error) {
	pid := strings.TrimSpace(req.ProjectID)
	if pid == "" {
		return nil, errors.New("projectId is required")
	}
	out := &EnsureProjectReadyResult{ProjectID: pid, SourceUsed: "none"}

	spec, err := s.fetchProjectWorkspaceSpec(ctx, pid)
	if err != nil {
		return nil, err
	}
	cfg := s.Config()
	baseBranch := firstNonEmptyStr(spec.BaseBranch, "main")
	branch := strings.TrimSpace(req.Branch)
	if branch == "" {
		if tid := strings.TrimSpace(req.TicketID); tid != "" {
			branch = "work/" + sanitizeSlug(pid) + "-" + sanitizeSlug(tid)
		} else {
			branch = "work/" + sanitizeSlug(pid)
		}
	}

	var repoRoot string
	// 1. Existing local cache (strict unified validation for snapshot-backed repos).
	if resolved := cfg.ResolveRepoPath("", spec.RepositoryID, spec.RepoName, spec.RepoCloneURL); resolved != "" {
		if cand, ok := s.isValidCachedProjectRepo(ctx, resolved, spec); ok {
			repoRoot = cand
			out.SourceUsed = "local_cache"
		}
	}
	if repoRoot == "" {
		if p := expandHome(workspaceBindings.LookupProjectRepoPath(cfg, pid)); p != "" {
			if cand, ok := s.isValidCachedProjectRepo(ctx, p, spec); ok {
				repoRoot = cand
				out.SourceUsed = "local_cache"
			}
		}
	}

	// 2. Auto-clone when cloneUrl is available.
	if repoRoot == "" && strings.TrimSpace(spec.RepoCloneURL) != "" {
		cloned, cErr := s.Worktrees.resolveOrCloneRepo(ctx, cfg, EnsureWorktreeRequest{
			ProjectID:  pid,
			RepoID:     spec.RepositoryID,
			RepoName:   spec.RepoName,
			CloneURL:   spec.RepoCloneURL,
			BaseBranch: baseBranch,
		})
		if cErr != nil {
			out.ActionCode = "git_auth_needed"
			out.Message = fmt.Sprintf("自动拉取代码仓库失败，请先确认 Git 访问权限：%v", cErr)
			return out, nil
		}
		repoRoot = canonicalPath(cloned)
		out.SourceUsed = "git_clone"
	}

	// 3. Auto-bootstrap from verified baseline snapshot for no-remote projects (A2).
	if repoRoot == "" && spec.HasBaselineSnapshot {
		rawSnap, status, hdr, sErr := s.companionServerHTTPRequest(ctx, http.MethodGet, "/api/v1/projects/"+url.PathEscape(pid)+"/workspace-spec/snapshot", nil, "")
		if sErr != nil || status >= 300 {
			out.ActionCode = "bind_local_dir"
			out.Message = "无法获取项目基线代码快照，请稍后重试或联系项目负责人"
			return out, nil
		}
		wantSHA := firstNonEmptyStr(hdr.Get("X-Snapshot-Sha256"), spec.BaselineSnapshotSHA256)
		wantTree := firstNonEmptyStr(hdr.Get("X-Tree-Sha"), spec.BaselineTreeSHA)
		bootRoot, bErr := s.initRepoFromBaselineTarGz(ctx, pid, baseBranch, wantSHA, wantTree, rawSnap)
		if bErr != nil {
			return nil, bErr
		}
		repoRoot = bootRoot
		out.SourceUsed = "baseline_snapshot"
	}

	if repoRoot == "" {
		out.ActionCode = "bind_local_dir"
		out.Message = "该项目既没有配置 Git 远程仓库，也尚未上传基线代码快照，无法自动准备本地代码。"
		return out, nil
	}

	// Cache internal device mapping silently so user never touches JSON.
	s.rememberInternalRepoPath(projectKeyPrefix+pid, repoRoot)
	if spec.RepositoryID != "" {
		s.rememberInternalRepoPath(spec.RepositoryID, repoRoot)
	}
	out.RepoPath = repoRoot
	out.CodeReady = true

	// Ensure isolated worktree for this project task.
	wt, wtErr := s.Worktrees.EnsureWorktree(ctx, EnsureWorktreeRequest{
		ProjectID:  pid,
		RepoID:     spec.RepositoryID,
		RepoName:   spec.RepoName,
		RepoPath:   repoRoot,
		CloneURL:   spec.RepoCloneURL,
		Branch:     branch,
		BaseBranch: baseBranch,
		TicketID:   req.TicketID,
	})
	if wtErr != nil {
		return nil, wtErr
	}
	out.Worktree = wt

	// Auto-apply project effective knowledge invisibly and report failures honestly.
	if ks, kErr := AutoApplyEffectiveKnowledge(ctx, s, wt.Path, pid); kErr != nil {
		out.KnowledgeStatus = &AutoKnowledgeStatus{
			ProjectID:        pid,
			Status:           "warning",
			MandatoryWarning: "自动应用项目规范失败：" + kErr.Error(),
			Message:          "自动应用项目规范失败：" + kErr.Error(),
		}
	} else {
		out.KnowledgeStatus = ks
	}

	hasTUI := false
	for _, t := range s.Tools() {
		if t.Available && t.Kind == ToolKindTUI {
			hasTUI = true
			break
		}
	}
	if !hasTUI {
		out.ActionCode = "env_missing"
		out.Message = "代码已准备，但本机未检测到可用 AI CLI 工具"
		return out, nil
	}
	out.ActionCode = "ready"
	if out.KnowledgeStatus != nil && (out.KnowledgeStatus.Status == "warning" || out.KnowledgeStatus.NeedsDiffConfirm) {
		out.ActionCode = "needs_attention"
		out.Message = "代码已准备，但" + out.KnowledgeStatus.MandatoryWarning
	} else {
		out.Message = "✓ 项目代码与团队规范已自动准备就绪"
	}
	return out, nil
}

// BindLocalProjectSource packages a local no-remote Git repo into a verified baseline snapshot
// and uploads it to the project's WorkspaceSpec so teammates can prepare with one click.
func (s *Service) BindLocalProjectSource(ctx context.Context, projectID, localDir string) (*domain.ProjectWorkspaceSpec, error) {
	pid := strings.TrimSpace(projectID)
	dir := canonicalPath(strings.TrimSpace(localDir))
	if pid == "" || dir == "" {
		return nil, errors.New("projectId and localDir are required")
	}
	top, err := gitOutput(ctx, dir, "rev-parse", "--show-toplevel")
	if err != nil {
		return nil, fmt.Errorf("所选目录不是有效的 Git 仓库: %s", dir)
	}
	dir = canonicalPath(strings.TrimSpace(top))
	branch := "main"
	if b, bErr := gitOutput(ctx, dir, "rev-parse", "--abbrev-ref", "HEAD"); bErr == nil && strings.TrimSpace(b) != "" && strings.TrimSpace(b) != "HEAD" {
		branch = strings.TrimSpace(b)
	}
	originURL := redactCloneURL(actualRepoOrigin(ctx, dir))

	payload := map[string]any{
		"baseBranch":      branch,
		"knowledgePolicy": "auto",
	}
	if originURL != "" && supportedCloneURL(originURL) {
		payload["repoCloneUrl"] = originURL
	} else {
		// No remote URL -> clear any stale cloneUrl and freeze clean business tree into controlled baseline snapshot!
		payload["clearRepoCloneUrl"] = true
		frozen, fErr := s.FreezeCandidateSnapshot(ctx, FreezeCandidateRequest{
			WorktreePath: dir,
			TopicID:      "baseline-" + pid,
			CandidateID:  fmt.Sprintf("base_%d", time.Now().UnixNano()),
			VersionLabel: "baseline",
			Branch:       branch,
			TargetBranch: branch,
		})
		if fErr != nil {
			return nil, fmt.Errorf("打包本地基线快照失败: %w", fErr)
		}
		if len(frozen.SnapshotArchiveBytes) > 48<<20 {
			return nil, errors.New("本地项目打包后超过 48MB 上限，请绑定 Git 远程仓库")
		}
		payload["baselineCommitSha"] = frozen.Manifest.FrozenCommitSHA
		payload["baselineTreeSha"] = frozen.Manifest.FrozenTreeSHA
		payload["baselineSnapshotSha256"] = frozen.Manifest.SnapshotArchiveSHA256
		payload["baselineSnapshotBase64"] = base64.StdEncoding.EncodeToString(frozen.SnapshotArchiveBytes)
	}

	raw, _ := json.Marshal(payload)
	respBytes, status, _, err := s.companionServerHTTPRequest(ctx, http.MethodPut, "/api/v1/projects/"+url.PathEscape(pid)+"/workspace-spec", raw, "application/json")
	if err != nil {
		return nil, err
	}
	if status >= 300 {
		return nil, fmt.Errorf("绑定项目代码源失败 (%d): %s", status, strings.TrimSpace(string(respBytes)))
	}
	s.rememberInternalRepoPath(projectKeyPrefix+pid, dir)

	var env struct {
		Spec domain.ProjectWorkspaceSpec `json:"spec"`
	}
	if err := json.Unmarshal(respBytes, &env); err != nil {
		return nil, err
	}
	return &env.Spec, nil
}

// CreateWorkspaceCheckpoint bundles code state (via FreezeCandidateSnapshot when applicable),
// structured handoff summary, and applied knowledge revision into a single WorkCheckpoint.
func (s *Service) CreateWorkspaceCheckpoint(ctx context.Context, req CreateCheckpointRequest) (*domain.WorkCheckpoint, error) {
	canonTop := func(raw string) string {
		if strings.TrimSpace(raw) == "" {
			return ""
		}
		if top, gErr := gitOutput(ctx, raw, "rev-parse", "--show-toplevel"); gErr == nil {
			return canonicalPath(strings.TrimSpace(top))
		}
		return canonicalPath(strings.TrimSpace(raw))
	}

	rawWTPath := strings.TrimSpace(req.WorktreePath)
	wtPath := ""
	if rawWTPath != "" {
		wtPath = canonTop(rawWTPath)
	}
	var wt *WorktreeEntry
	if reqID := strings.TrimSpace(req.WorktreeID); reqID != "" {
		if s.Worktrees == nil {
			return nil, errors.New("未找到指定的工作区记录，已拒绝打包代码快照")
		}
		entry, ok := s.Worktrees.Get(reqID)
		if !ok {
			return nil, errors.New("未找到指定的工作区记录，已拒绝打包代码快照")
		}
		entryTop := canonTop(entry.Path)
		if rawWTPath != "" && wtPath != entryTop && canonicalPath(rawWTPath) != canonicalPath(entry.Path) {
			return nil, errors.New("worktreeId 与 worktreePath 不一致，已拒绝打包代码快照")
		}
		wt = entry
		wtPath = canonicalPath(entry.Path)
	}
	if wtPath != "" && s.Worktrees != nil {
		s.Worktrees.mu.Lock()
		snapshotEntries := make([]WorktreeEntry, 0, len(s.Worktrees.entries))
		for _, item := range s.Worktrees.entries {
			snapshotEntries = append(snapshotEntries, item)
		}
		s.Worktrees.mu.Unlock()
		for _, item := range snapshotEntries {
			itemCopy := item
			if canonTop(itemCopy.Path) == wtPath || canonicalPath(itemCopy.Path) == wtPath {
				if itemCopy.LocalOnly || strings.TrimSpace(itemCopy.ProjectID) == "" {
					return nil, errors.New("纯本地工作区未绑定团队项目，不能打包上传代码交接；请先创建关联项目的团队工作区")
				}
				if wt == nil {
					if strings.TrimSpace(req.ProjectID) == "" || strings.TrimSpace(itemCopy.ProjectID) == strings.TrimSpace(req.ProjectID) {
						wt = &itemCopy
					}
				}
			}
		}
	}

	var pid string
	if wt != nil {
		if wt.LocalOnly || strings.TrimSpace(wt.ProjectID) == "" {
			return nil, errors.New("纯本地工作区未绑定团队项目，不能打包上传代码交接；请先创建关联项目的团队工作区")
		}
		if strings.TrimSpace(req.ProjectID) != "" && strings.TrimSpace(req.ProjectID) != strings.TrimSpace(wt.ProjectID) {
			return nil, errors.New("工作区所属项目与目标交接项目不一致，已拒绝上传代码快照")
		}
		pid = strings.TrimSpace(wt.ProjectID)
	} else {
		pid = strings.TrimSpace(req.ProjectID)
		if pid == "" {
			return nil, errors.New("请先选择所属项目再创建交接")
		}
		if wtPath != "" {
			bound := expandHome(workspaceBindings.LookupProjectRepoPath(s.Config(), pid))
			if bound == "" || canonTop(bound) != wtPath {
				return nil, errors.New("该本地目录未绑定到目标团队项目，已拒绝打包上传代码快照")
			}
		}
	}
	mode := strings.ToLower(strings.TrimSpace(req.CollabMode))
	switch mode {
	case "watch", "co_work", "handoff":
	default:
		mode = "handoff"
	}
	vis := strings.ToLower(strings.TrimSpace(req.Visibility))
	if vis != "private" {
		vis = "project"
	}

	payload := map[string]any{
		"projectId":      pid,
		"workItemId":     firstNonEmptyStr(req.WorkItemID, func() string { if wt != nil { return wt.TicketID }; return "" }()),
		"collabMode":     mode,
		"targetUserId":   req.TargetUserID,
		"targetUserName": strings.TrimSpace(req.TargetUserName),
		"goal":           strings.TrimSpace(req.Goal),
		"completed":      req.Completed,
		"decisions":      req.Decisions,
		"remaining":      req.Remaining,
		"visibility":     vis,
		"sourceToolId":   PreferredDefaultTUI(s.Config(), s.Tools()),
	}

	// Read local effective knowledge revision if present.
	if wtPath != "" {
		if meta, found := readContextMetaWithFound(filepath.Join(wtPath, contextDirName)); found && meta.KnowledgeRevision != "" {
			payload["knowledgeRevision"] = meta.KnowledgeRevision
		}
	}

	// Collect conversation turns strictly scoped to this explicit worktree/topic (no loose substring fallback).
	if wt != nil && wt.TicketID != "" {
		payload["workItemId"] = wt.TicketID
	}

	// Freeze code snapshot for handoff / co_work — MUST fail if no valid Git worktree is provided.
	if mode == "handoff" || mode == "co_work" {
		if wtPath == "" {
			return nil, errors.New("交给同事或一起做需要绑定有效的本地代码工作区")
		}
		if _, err := gitOutput(ctx, wtPath, "rev-parse", "--show-toplevel"); err != nil {
			return nil, fmt.Errorf("所选工作区不是有效的 Git 仓库，无法打包代码快照: %w", err)
		}
		frozen, fErr := s.FreezeCandidateSnapshot(ctx, FreezeCandidateRequest{
			WorktreePath: wtPath,
			ProjectID:    pid,
			RepositoryID: func() string { if wt != nil { return wt.RepoID }; return "" }(),
			TopicID:      firstNonEmptyStr(req.WorkItemID, "cp"),
			CandidateID:  fmt.Sprintf("cp_%d", time.Now().UnixNano()),
			VersionLabel: "checkpoint",
			Branch:       func() string { if wt != nil { return wt.Branch }; return "" }(),
			TargetBranch: func() string { if wt != nil { return wt.BaseBranch }; return "main" }(),
		})
		if fErr != nil {
			return nil, fmt.Errorf("打包工作代码快照失败: %w", fErr)
		}
		if len(frozen.SnapshotArchiveBytes) > 48<<20 {
			return nil, errors.New("工作代码快照超过 48MB 上限，请先推送 Git 分支后再交接")
		}
		payload["repositoryId"] = frozen.Manifest.RepositoryID
		payload["repoCloneUrl"] = frozen.Manifest.RepoOrigin
		payload["baseBranch"] = firstNonEmptyStr(frozen.Manifest.TargetBranch, "main")
		payload["branch"] = frozen.Manifest.Branch
		payload["baseCommitSha"] = frozen.Manifest.BaselineCommit
		payload["commitSha"] = frozen.Manifest.FrozenCommitSHA
		payload["treeSha"] = frozen.Manifest.FrozenTreeSHA
		payload["changedFiles"] = frozen.Manifest.ChangedFiles
		payload["snapshotArchiveSha256"] = frozen.Manifest.SnapshotArchiveSHA256
		payload["snapshotArchiveBase64"] = base64.StdEncoding.EncodeToString(frozen.SnapshotArchiveBytes)
		if strings.TrimSpace(req.Goal) == "" {
			payload["goal"] = fmt.Sprintf("代码检查点（变更 %d 个文件）", len(frozen.Manifest.ChangedFiles))
		}
	}

	raw, _ := json.Marshal(payload)
	respBytes, status, _, err := s.companionServerHTTPRequest(ctx, http.MethodPost, "/api/v1/checkpoints", raw, "application/json")
	if err != nil {
		return nil, err
	}
	if status >= 300 {
		return nil, fmt.Errorf("创建交接检查点失败 (%d): %s", status, strings.TrimSpace(string(respBytes)))
	}
	var env struct {
		Checkpoint domain.WorkCheckpoint `json:"checkpoint"`
	}
	if err := json.Unmarshal(respBytes, &env); err != nil {
		return nil, err
	}
	return &env.Checkpoint, nil
}

func renderCheckpointHandoffCard(cp domain.WorkCheckpoint, knowledgeMsg string, sessionMode string) string {
	var b strings.Builder
	b.WriteString(fmt.Sprintf("# 交接工作现场：%s\n\n", cp.Goal))
	if cp.CreatedByName != "" {
		b.WriteString(fmt.Sprintf("- **交接人**：%s\n", cp.CreatedByName))
	}
	if cp.WorkItemKey != "" {
		b.WriteString(fmt.Sprintf("- **关联任务**：`%s`\n", cp.WorkItemKey))
	}
	if cp.HasCodeSnapshot {
		b.WriteString(fmt.Sprintf("- **代码核验**：已校验文件树 `%s`\n", shortHash(cp.TreeSHA)))
	} else {
		b.WriteString("- **代码状态**：纯讨论检查点（无代码快照）\n")
	}
	if knowledgeMsg != "" {
		b.WriteString(fmt.Sprintf("- **项目规范**：%s\n", knowledgeMsg))
	}
	if sessionMode == "context_injected" {
		b.WriteString("- **会话方式**：已为你准备好完整交接上下文（启动 AI 时自动读取）\n")
	}
	if len(cp.Completed) > 0 {
		b.WriteString("\n## 已完成\n")
		for _, it := range cp.Completed {
			b.WriteString("- " + it + "\n")
		}
	}
	if len(cp.Decisions) > 0 {
		b.WriteString("\n## 关键决定\n")
		for _, it := range cp.Decisions {
			b.WriteString("- " + it + "\n")
		}
	}
	if len(cp.Remaining) > 0 {
		b.WriteString("\n## 下一步待办\n")
		for _, it := range cp.Remaining {
			b.WriteString("- " + it + "\n")
		}
	}
	if len(cp.ChangedFiles) > 0 {
		b.WriteString("\n## 涉及文件\n")
		for _, f := range cp.ChangedFiles {
			b.WriteString("- `" + f + "`\n")
		}
	}
	return b.String()
}

// ContinueFromCheckpoint restores a WorkCheckpoint onto this machine with strict integrity gates.
// If a code checkpoint is missing its archive, fails SHA-256, or mismatches TreeSHA, it stops at
// status="incomplete" with CodeRestored=false and ModelCallsMade=0 (never pretends to have restored!).
func (s *Service) ContinueFromCheckpoint(ctx context.Context, req ContinueCheckpointRequest) (*ContinueCheckpointResult, error) {
	cpID := strings.TrimSpace(req.CheckpointID)
	if cpID == "" {
		return nil, errors.New("checkpointId is required")
	}
	raw, status, _, err := s.companionServerHTTPRequest(ctx, http.MethodGet, "/api/v1/checkpoints/"+url.PathEscape(cpID), nil, "")
	if err != nil {
		return nil, err
	}
	if status >= 300 {
		return nil, fmt.Errorf("无法读取工作检查点 (%d): %s", status, strings.TrimSpace(string(raw)))
	}
	var env struct {
		Checkpoint domain.WorkCheckpoint `json:"checkpoint"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, err
	}
	cp := env.Checkpoint
	mode := firstNonEmptyStr(strings.ToLower(strings.TrimSpace(req.CollabMode)), cp.CollabMode)
	if mode != "co_work" {
		mode = "handoff"
	}

	out := &ContinueCheckpointResult{
		CheckpointID:    cp.ID,
		ProjectID:       cp.ProjectID,
		WorkItemID:      cp.WorkItemID,
		ExpectedTreeSHA: cp.TreeSHA,
		TransferUsed:    "none",
		ModelCallsMade:  0,
	}

	// Discussion-only checkpoint ONLY when neither snapshot nor tree SHA is recorded.
	if !cp.HasCodeSnapshot && strings.TrimSpace(cp.TreeSHA) == "" {
		out.Status = "discussion_only"
		out.DiscussionOnly = true
		out.CodeRestored = false
		out.Message = "该检查点仅包含讨论与决策，不含代码快照。"
		return out, nil
	}

	// 1. Download snapshot archive when available and strictly verify SHA-256 BEFORE touching workspace.
	var snapBytes []byte
	var wantArchSHA string
	if cp.HasCodeSnapshot {
		rawSnap, snapStatus, snapHdr, snapErr := s.companionServerHTTPRequest(ctx, http.MethodGet, "/api/v1/checkpoints/"+url.PathEscape(cp.ID)+"/snapshot", nil, "")
		if snapErr == nil && snapStatus < 300 && len(rawSnap) > 0 {
			wantArchSHA = firstNonEmptyStr(cp.SnapshotArchiveSHA256, snapHdr.Get("X-Snapshot-Sha256"))
			if wantArchSHA == "" {
				out.Status = "incomplete"
				out.RefetchAvailable = true
				out.Message = "代码快照缺少校验和 (SHA-256)，已停止恢复（未启动 AI 会话）。"
				return out, nil
			}
			if !strings.EqualFold(sha256HexBytes(rawSnap), wantArchSHA) {
				out.Status = "incomplete"
				out.RefetchAvailable = true
				out.Message = "代码快照校验和 (SHA-256) 不匹配，已停止恢复（未启动 AI 会话）。"
				return out, nil
			}
			snapBytes = rawSnap
		} else if strings.TrimSpace(cp.CommitSHA) == "" {
			out.Status = "incomplete"
			out.RefetchAvailable = true
			out.Message = "未能取齐该检查点的代码快照，已停止恢复（未启动 AI 会话）。"
			return out, nil
		}
	}

	// 2. Ensure base repo exists locally (prefer local cache -> git clone -> init from snapshot!).
	var repoRoot string
	if strings.TrimSpace(req.RepoPath) != "" {
		repoRoot = canonicalPath(req.RepoPath)
	} else {
		if resolved := s.Config().ResolveRepoPath("", cp.RepositoryID, "", cp.RepoCloneURL); resolved != "" {
			if top, gErr := gitOutput(ctx, resolved, "rev-parse", "--show-toplevel"); gErr == nil {
				cand := canonicalPath(strings.TrimSpace(top))
				if strings.TrimSpace(cp.RepoCloneURL) == "" || verifyRepoOriginIfConfigured(ctx, cand, cp.RepoCloneURL, true) == nil {
					repoRoot = cand
				}
			}
		}
		if repoRoot == "" {
			cfg := s.Config()
			barePID, prefixedPID := NormalizeProjectRepoKey(cp.ProjectID)
			for _, candidate := range []struct {
				key    string
				legacy bool
			}{
				{key: prefixedPID, legacy: false},
				{key: barePID, legacy: true},
			} {
				raw := workspaceBindings.LookupExplicitRepoPath(cfg, candidate.key)
				if raw == "" {
					continue
				}
				top, gErr := gitOutput(ctx, expandHome(raw), "rev-parse", "--show-toplevel")
				if gErr != nil || strings.TrimSpace(top) == "" {
					continue
				}
				cand := canonicalPath(strings.TrimSpace(top))
				if strings.TrimSpace(cp.RepoCloneURL) != "" {
					if verifyRepoOriginIfConfigured(ctx, cand, cp.RepoCloneURL, true) != nil {
						continue
					}
				} else if candidate.legacy {
					// Legacy bare keys share a namespace with repo IDs/names; only trust them
					// for a no-remote checkpoint when the checkpoint commit actually exists here.
					commitSHA := strings.TrimSpace(cp.CommitSHA)
					if commitSHA == "" || runGit(ctx, cand, "cat-file", "-e", commitSHA+"^{commit}") != nil {
						continue
					}
				}
				repoRoot = cand
				break
			}
		}
		if repoRoot == "" && strings.TrimSpace(cp.RepoCloneURL) != "" {
			if cloned, cErr := s.Worktrees.resolveOrCloneRepo(ctx, s.Config(), EnsureWorktreeRequest{
				ProjectID:  cp.ProjectID,
				RepoID:     cp.RepositoryID,
				CloneURL:   cp.RepoCloneURL,
				BaseBranch: firstNonEmptyStr(cp.BaseBranch, "main"),
			}); cErr == nil {
				repoRoot = canonicalPath(cloned)
			}
		}
		if repoRoot == "" && len(snapBytes) > 0 {
			// No remote repo available: bootstrap directly from the verified checkpoint snapshot!
			bootRoot, bErr := s.initRepoFromBaselineTarGz(ctx, cp.ProjectID, firstNonEmptyStr(cp.BaseBranch, "main"), wantArchSHA, cp.TreeSHA, snapBytes)
			if bErr != nil {
				out.Status = "incomplete"
				out.RefetchAvailable = true
				out.Message = fmt.Sprintf("初始化本地代码仓失败：%v", bErr)
				return out, nil
			}
			repoRoot = bootRoot
		}
	}
	if repoRoot == "" {
		out.Status = "incomplete"
		out.RefetchAvailable = true
		out.Message = "未能取齐该检查点的代码快照或 Git 提交，已停止恢复（未启动 AI 会话）。"
		return out, nil
	}
	s.rememberInternalRepoPath(projectKeyPrefix+cp.ProjectID, repoRoot)

	// 3. Allocate a clean, isolated worktree (NEVER overwrite any existing dirty directory!).
	devID, _ := s.DeviceIdentity()
	shortDev := sanitizeSlug(devID)
	if len(shortDev) > 8 {
		shortDev = shortDev[:8]
	}
	var wtBranch, wtSlug string
	if mode == "co_work" {
		wtBranch = fmt.Sprintf("collab/%s-%s", sanitizeSlug(cp.ID), firstNonEmptyStr(shortDev, "dev"))
		wtSlug = fmt.Sprintf("collab-%s-%s", sanitizeSlug(cp.ID), firstNonEmptyStr(shortDev, "dev"))
	} else {
		wtBranch = fmt.Sprintf("continue/%s", sanitizeSlug(cp.ID))
		wtSlug = fmt.Sprintf("continue-%s", sanitizeSlug(cp.ID))
	}
	baseWTPath := filepath.Join(s.Config().WorktreeRoot, sanitizeSlug(filepath.Base(repoRoot)), wtSlug)
	baseWTBranch := wtBranch
	wtPath := baseWTPath
	for attempt := 0; attempt < 100; attempt++ {
		_, statErr := os.Stat(wtPath)
		pathExists := statErr == nil
		branchExists := runGit(ctx, repoRoot, "show-ref", "--verify", "--quiet", "refs/heads/"+wtBranch) == nil
		if !pathExists && !branchExists {
			break
		}
		suf := time.Now().UnixNano()%100000000 + int64(attempt)
		wtPath = fmt.Sprintf("%s-%d", baseWTPath, suf)
		wtBranch = fmt.Sprintf("%s-%d", baseWTBranch, suf)
	}
	if err := os.MkdirAll(filepath.Dir(wtPath), 0o755); err != nil {
		return nil, err
	}
	transferUsed := "none"
	if len(snapBytes) > 0 {
		if err := runGit(ctx, repoRoot, "worktree", "add", "-b", wtBranch, wtPath, "HEAD"); err != nil {
			return nil, fmt.Errorf("创建独立工作区失败: %w", err)
		}
		if err := clearBusinessFilesInFreshWorktree(wtPath); err != nil {
			return nil, err
		}
		if err := extractFrozenTarGz(wtPath, snapBytes); err != nil {
			return nil, fmt.Errorf("恢复检查点代码失败: %w", err)
		}
		transferUsed = "checkpoint_snapshot"
	} else if strings.TrimSpace(cp.CommitSHA) != "" && runGit(ctx, repoRoot, "cat-file", "-e", strings.TrimSpace(cp.CommitSHA)+"^{commit}") == nil {
		if err := runGit(ctx, repoRoot, "worktree", "add", "-b", wtBranch, wtPath, strings.TrimSpace(cp.CommitSHA)); err != nil {
			return nil, fmt.Errorf("从提交恢复独立工作区失败: %w", err)
		}
		transferUsed = "git_commit"
	} else {
		out.Status = "incomplete"
		out.CodeRestored = false
		out.RefetchAvailable = true
		out.Message = "未能获取代码快照，且本地仓库不存在对应提交，已停止恢复（未启动 AI 会话）。"
		return out, nil
	}
	if commonDir, cErr := canonicalGitCommonDir(ctx, wtPath); cErr == nil && commonDir != "" {
		_ = ensureGitExclude(commonDir, ManagedGitExcludePatternsWith(contextDirName+"/"+checkpointHandoffFileName))
	}

	// 4. Verify Business Tree SHA matches 100% before declaring restored (require non-empty TreeSHA!).
	if strings.TrimSpace(cp.TreeSHA) == "" {
		out.Status = "incomplete"
		out.CodeRestored = false
		out.TreeMatched = false
		out.RefetchAvailable = true
		out.Message = "检查点缺少文件树校验标识 (treeSha)，已停止启动 AI 会话。"
		return out, nil
	}
	actualTree, tErr := ComputeBusinessTreeSHA(ctx, wtPath)
	out.ActualTreeSHA = actualTree
	if tErr != nil || !strings.EqualFold(actualTree, strings.TrimSpace(cp.TreeSHA)) {
		out.Status = "incomplete"
		out.CodeRestored = false
		out.TreeMatched = false
		out.RefetchAvailable = true
		out.Message = fmt.Sprintf("代码文件树校验不一致（期望 %s，实际 %s），已停止启动 AI 会话。", shortHash(cp.TreeSHA), shortHash(actualTree))
		return out, nil
	}
	out.TreeMatched = true
	out.CodeRestored = true
	out.TransferUsed = transferUsed

	// 5. Auto-apply latest effective knowledge into the restored worktree (never swallow error).
	if ks, kErr := AutoApplyEffectiveKnowledge(ctx, s, wtPath, cp.ProjectID); kErr != nil {
		out.KnowledgeStatus = &AutoKnowledgeStatus{
			ProjectID:        cp.ProjectID,
			Status:           "warning",
			MandatoryWarning: "自动应用项目规范失败：" + kErr.Error(),
			Message:          "自动应用项目规范失败：" + kErr.Error(),
		}
	} else {
		out.KnowledgeStatus = ks
	}

	// 6. Honestly report context-injected session mode (cross-device native session ID resume is not assumed).
	targetTool := firstNonEmptyStr(strings.TrimSpace(req.Tool), PreferredDefaultTUI(s.Config(), s.Tools()))
	out.ToolID = targetTool
	out.SessionMode = "context_injected"

	kMsg := ""
	if out.KnowledgeStatus != nil {
		kMsg = out.KnowledgeStatus.Message
	}
	handoffPath := filepath.Join(wtPath, contextDirName, checkpointHandoffFileName)
	if err := os.MkdirAll(filepath.Dir(handoffPath), 0o755); err != nil {
		return nil, fmt.Errorf("创建交接目录失败: %w", err)
	}
	if err := os.WriteFile(handoffPath, []byte(renderCheckpointHandoffCard(cp, kMsg, out.SessionMode)), 0o600); err != nil {
		return nil, fmt.Errorf("写入交接卡失败: %w", err)
	}
	out.HandoffPath = handoffPath

	nowStr := time.Now().UTC().Format(time.RFC3339)
	commonDirForEntry, _ := canonicalGitCommonDir(ctx, repoRoot)
	wtEntry := WorktreeEntry{
		ID:           makeEntryID(commonDirForEntry, repoRoot, wtBranch, canonicalPath(wtPath)),
		RepoID:       cp.RepositoryID,
		RepoPath:     repoRoot,
		GitCommonDir: commonDirForEntry,
		ProjectID:    cp.ProjectID,
		TicketID:     cp.WorkItemID,
		Title:        cp.Goal,
		CloneURL:     cp.RepoCloneURL,
		Branch:       wtBranch,
		BaseBranch:   firstNonEmptyStr(cp.BaseBranch, "main"),
		Path:         canonicalPath(wtPath),
		HandoffPath:  handoffPath,
		CreatedAt:    nowStr,
		LastUsedAt:   nowStr,
	}
	if s.Worktrees != nil {
		s.Worktrees.mu.Lock()
		s.Worktrees.entries[wtEntry.ID] = wtEntry
		saveErr := s.Worktrees.saveLocked()
		s.Worktrees.mu.Unlock()
		if saveErr != nil {
			return nil, fmt.Errorf("登记恢复工作区失败: %w", saveErr)
		}
	}
	out.Worktree = &wtEntry
	out.Status = "restored"

	// Notify server when accepting a handoff; surface warning if server ack fails.
	acceptWarn := ""
	if mode == "handoff" {
		if _, st, _, aErr := s.companionServerHTTPRequest(ctx, http.MethodPost, "/api/v1/checkpoints/"+url.PathEscape(cp.ID)+"/accept", []byte("{}"), "application/json"); aErr != nil || st >= 300 {
			acceptWarn = "（提醒：服务端接手状态回执未确认，请检查网络）"
		}
	}

	wakeWarn := ""
	if req.Wake && targetTool != "" && s.PTYs != nil {
		// Only direct the AI to read .webuddy/context.md when effective knowledge applied cleanly.
		prompt := "请先阅读 .webuddy/checkpoint-handoff.md，直接从已完成处继续完成下一步待办。"
		if out.KnowledgeStatus != nil && out.KnowledgeStatus.Status == "applied" && !out.KnowledgeStatus.NeedsDiffConfirm {
			prompt = "请先阅读 .webuddy/checkpoint-handoff.md 与 .webuddy/context.md，直接从已完成处继续完成下一步待办。"
		}
		if _, ptyErr := s.PTYs.StartForTopic(cp.WorkItemID, wtEntry.ID, wtEntry.Path, targetTool, prompt, 120, 36, TUICommandOptions{}); ptyErr == nil {
			out.ModelCallsMade = 1
		} else {
			wakeWarn = fmt.Sprintf("（提醒：AI 终端未能自动拉起：%v）", ptyErr)
		}
	}

	if mode == "co_work" {
		out.Message = fmt.Sprintf("✓ 已拉出独立并行工作区（%s · 校验通过）%s%s", shortHash(actualTree), acceptWarn, wakeWarn)
	} else {
		out.Message = fmt.Sprintf("✓ 代码与交接上下文已完整恢复（%s · 校验通过）%s%s", shortHash(actualTree), acceptWarn, wakeWarn)
	}
	return out, nil
}

func (s *Service) registerFoolproofCollabRoutes(r *gin.Engine) {
	r.GET("/api/projects/:id/readiness", func(c *gin.Context) {
		res, err := s.CheckProjectReadiness(c.Request.Context(), c.Param("id"))
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"ok": false, "error": err.Error()})
			return
		}
		c.JSON(http.StatusOK, gin.H{"ok": true, "readiness": res})
	})
	r.POST("/api/projects/:id/prepare", func(c *gin.Context) {
		var req EnsureProjectReadyRequest
		_ = c.ShouldBindJSON(&req)
		req.ProjectID = c.Param("id")
		res, err := s.EnsureProjectReady(c.Request.Context(), req)
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"ok": false, "error": err.Error()})
			return
		}
		c.JSON(http.StatusOK, gin.H{"ok": true, "result": res})
	})
	r.POST("/api/projects/:id/bind-local-source", func(c *gin.Context) {
		var body struct {
			LocalDir string `json:"localDir"`
		}
		if err := c.ShouldBindJSON(&body); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"ok": false, "error": err.Error()})
			return
		}
		spec, err := s.BindLocalProjectSource(c.Request.Context(), c.Param("id"), body.LocalDir)
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"ok": false, "error": err.Error()})
			return
		}
		c.JSON(http.StatusOK, gin.H{"ok": true, "spec": spec})
	})
	r.POST("/api/projects/:id/auto-apply-knowledge", func(c *gin.Context) {
		var body struct {
			WorktreePath string `json:"worktreePath"`
		}
		_ = c.ShouldBindJSON(&body)
		res, err := AutoApplyEffectiveKnowledge(c.Request.Context(), s, body.WorktreePath, c.Param("id"))
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"ok": false, "error": err.Error()})
			return
		}
		c.JSON(http.StatusOK, gin.H{"ok": true, "status": res})
	})
	r.GET("/api/projects/:id/knowledge-status", func(c *gin.Context) {
		wtPath := strings.TrimSpace(c.Query("worktreePath"))
		if wtPath == "" {
			var ptys []PTYSessionSummary
			if s.PTYs != nil {
				ptys = s.PTYs.List()
			}
			for _, wt := range s.Worktrees.List(c.Request.Context(), ptys) {
				if wt.ProjectID == c.Param("id") {
					wtPath = wt.Path
					break
				}
			}
		}
		res, err := AutoApplyEffectiveKnowledge(c.Request.Context(), s, wtPath, c.Param("id"))
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"ok": false, "error": err.Error()})
			return
		}
		c.JSON(http.StatusOK, gin.H{"ok": true, "status": res})
	})
	r.POST("/api/checkpoints/create", func(c *gin.Context) {
		var req CreateCheckpointRequest
		if err := c.ShouldBindJSON(&req); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"ok": false, "error": err.Error()})
			return
		}
		cp, err := s.CreateWorkspaceCheckpoint(c.Request.Context(), req)
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"ok": false, "error": err.Error()})
			return
		}
		c.JSON(http.StatusCreated, gin.H{"ok": true, "checkpoint": cp, "deepLink": cp.DeepLink})
	})
	r.POST("/api/checkpoints/:id/continue", func(c *gin.Context) {
		var req ContinueCheckpointRequest
		_ = c.ShouldBindJSON(&req)
		req.CheckpointID = c.Param("id")
		res, err := s.ContinueFromCheckpoint(c.Request.Context(), req)
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"ok": false, "error": err.Error()})
			return
		}
		c.JSON(http.StatusOK, gin.H{"ok": true, "result": res})
	})
	r.POST("/api/worktrees/notes", func(c *gin.Context) {
		var body struct {
			WorktreePath string `json:"worktreePath"`
			Content      string `json:"content"`
		}
		if err := c.ShouldBindJSON(&body); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"ok": false, "error": err.Error()})
			return
		}
		wtPath := strings.TrimSpace(body.WorktreePath)
		if wtPath == "" {
			c.JSON(http.StatusBadRequest, gin.H{"ok": false, "error": "worktreePath is required"})
			return
		}
		notesPath := filepath.Join(wtPath, contextDirName, userNotesFileName)
		if err := os.MkdirAll(filepath.Dir(notesPath), 0o755); err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"ok": false, "error": err.Error()})
			return
		}
		if err := os.WriteFile(notesPath, []byte(body.Content), 0o600); err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"ok": false, "error": err.Error()})
			return
		}
		c.JSON(http.StatusOK, gin.H{"ok": true, "notesPath": notesPath, "deviceOs": runtime.GOOS})
	})
	r.GET("/api/worktrees/notes", func(c *gin.Context) {
		wtPath := strings.TrimSpace(c.Query("worktreePath"))
		if wtPath == "" {
			c.JSON(http.StatusOK, gin.H{"ok": true, "content": ""})
			return
		}
		raw, err := os.ReadFile(filepath.Join(wtPath, contextDirName, userNotesFileName))
		if err != nil {
			c.JSON(http.StatusOK, gin.H{"ok": true, "content": ""})
			return
		}
		c.JSON(http.StatusOK, gin.H{"ok": true, "content": string(raw)})
	})
}

var _ = bytes.NewReader
