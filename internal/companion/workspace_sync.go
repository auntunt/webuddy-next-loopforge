package companion

import (
	"agentflow/internal/domain"
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"
)

// PushWorkspaceSessionsRequest configures an on-demand workspace/session sync push.
type PushWorkspaceSessionsRequest struct {
	WorktreeID string `json:"worktreeId,omitempty"`
	ProjectID  string `json:"projectId,omitempty"`
	Title      string `json:"title,omitempty"`
	Summary    string `json:"summary,omitempty"`
	KeyWork    bool   `json:"keyWork,omitempty"`
	NotifyTeam bool   `json:"notifyTeam,omitempty"`
}

// ResumeWorkspaceSessionRequest restores a remote device's workspace/session on this machine.
type ResumeWorkspaceSessionRequest struct {
	SyncID string `json:"syncId"`
	ToolID string `json:"toolId,omitempty"` // claude | codex | shell | cursor | vscode
	Wake   bool   `json:"wake,omitempty"`
}

// ResumeWorkspaceSessionResult reports the restored local worktree and handoff file.
type ResumeWorkspaceSessionResult struct {
	Sync         domain.WorkspaceSessionSync           `json:"sync"`
	Worktree     *WorktreeEntry                        `json:"worktree"`
	HandoffPath  string                                `json:"handoffPath"`
	Session      *PTYSessionSummary                    `json:"session,omitempty"`
	LaunchedApp  string                                `json:"launchedApp,omitempty"`
	Verification *domain.CandidateTakeoverVerification `json:"verification,omitempty"`
}

// FreezeCandidateRequest configures freezing a candidate's business working tree
// into an immutable commit SHA + tree SHA cleanly separated from handoff markdown.
type FreezeCandidateRequest struct {
	WorktreePath     string
	TopicID          string
	CandidateID      string
	VersionLabel     string
	ProjectID        string
	RepositoryID     string
	TargetBranch     string
	Branch           string
	BaselineCommit   string
	SourceDeviceID   string
	SourceDeviceName string
	HandoffMarkdown  string
	OriginalPrompt   string
	ReviewComments   []string
	AppliedRules     []domain.CollabRuleRef
	PushRefToRemote  bool
	SnapshotDir      string // optional directory to persist snapshot archive & handoff outside repo
	ExpectedTreeSHA  string // optional immutable Git tree SHA pin: reject freeze if computed tree differs (defeats ABA)
	ExpectedHeadSHA  string // optional immutable HEAD commit SHA pin: reject freeze if HEAD differs
}

var (
	errFrozenTreeMismatch     = errors.New("frozen business tree mismatch")
	beforeBusinessTreeAddHook func(wtPath string)
	afterBusinessTreeAddHook  func(wtPath string)
)

// FreezeCandidateResult returns the frozen V1 provenance and controlled transfer payloads.
type FreezeCandidateResult struct {
	Manifest             domain.CandidateFreezeManifest `json:"manifest"`
	SnapshotArchivePath  string                         `json:"snapshotArchivePath,omitempty"`
	SnapshotArchiveBytes []byte                         `json:"-"`
	GitBundleBytes       []byte                         `json:"-"`
	BaselinePatch        string                         `json:"baselinePatch,omitempty"`
	RefPushedToRemote    bool                           `json:"refPushedToRemote"`
	HandoffPath          string                         `json:"handoffPath"`
}

// TakeoverFrozenCandidateRequest configures reconstructing a frozen V1 candidate
// into an independent local worktree and verifying its exact tree SHA & key files
// before unlocking V2 execution.
type TakeoverFrozenCandidateRequest struct {
	Manifest                domain.CandidateFreezeManifest
	RepoPath                string
	TargetWorktreeRoot      string // optional override for independent worktree root
	SnapshotArchivePath     string
	SnapshotArchiveBytes    []byte
	GitBundleBytes          []byte
	BaselinePatch           string
	TaskStatus              string // e.g. active | cancelled — cancelled tasks MUST NOT be revived
	ExistingExecutionActive bool   // true if old execution has not finished or handed off
	ReuseExistingTerminal   bool
	// RunV2Model is invoked ONLY AFTER exact tree SHA + key files are verified.
	// On any missing file or tree mismatch, ModelCallsMade MUST remain 0.
	RunV2Model func(ctx context.Context, wtPath string) error
}

// TakeoverFrozenCandidateResult captures the independent takeover worktree and
// strict verification gate outcome before V2 execution.
type TakeoverFrozenCandidateResult struct {
	Verification domain.CandidateTakeoverVerification `json:"verification"`
	Worktree     *WorktreeEntry                       `json:"worktree,omitempty"`
	Session      *PTYSessionSummary                   `json:"session,omitempty"`
	TransferUsed string                               `json:"transferUsed,omitempty"` // git_ref | git_bundle | baseline_patch | snapshot_archive | none
}

var wsAutoSyncState struct {
	mu       sync.Mutex
	lastAt   time.Time
	lastHash string
}

func (s *Service) buildLocalWorkspaceSyncItems(ctx context.Context, req PushWorkspaceSessionsRequest) []map[string]any {
	cfg := s.Config()
	sessions := s.PTYs.List()
	wts := s.Worktrees.List(ctx, sessions)
	if len(wts) == 0 {
		return nil
	}
	// Best-effort read-only local session harvest (bounded per source for speed).
	harvested := HarvestLocalSessions(&HarvestOptions{LimitPerSource: 8})

	devName := strings.TrimSpace(cfg.DeviceName)
	if devName == "" {
		if hn, err := os.Hostname(); err == nil && strings.TrimSpace(hn) != "" {
			devName = hn
		} else {
			devName = "Webuddy Companion"
		}
	}

	items := make([]map[string]any, 0, len(wts))
	for _, wt := range wts {
		if !wt.Exists {
			continue
		}
		if req.WorktreeID != "" && wt.ID != req.WorktreeID && wt.Path != req.WorktreeID {
			continue
		}
		branch := firstNonEmptyStr(wt.CurrentBranch, wt.Branch)
		headSHA := ""
		if sha, err := gitOutput(ctx, wt.Path, "rev-parse", "HEAD"); err == nil {
			headSHA = strings.TrimSpace(sha)
		}
		repoURL := firstNonEmptyStr(wt.CloneURL, actualRepoOrigin(ctx, wt.Path))
		repoName := filepath.Base(firstNonEmptyStr(wt.RepoPath, wt.Path))
		dirtySummary := "工作区干净"
		if wt.DirtyCount > 0 {
			dirtySummary = fmt.Sprintf("%d 个未提交改动", wt.DirtyCount)
		}

		// Collect matching redacted turns from active PTY sessions or harvested local sessions.
		var turns []domain.WorkspaceSessionTurn
		activeTool := ""
		extSessionID := ""
		for _, ps := range sessions {
			if ps.WorktreeID == wt.ID || ps.WorktreePath == wt.Path {
				if activeTool == "" {
					activeTool = ps.ToolID
				}
				if extSessionID == "" {
					extSessionID = ps.ID
				}
			}
		}
		wtBase := strings.ToLower(filepath.Base(wt.Path))
		repoBase := strings.ToLower(repoName)
		for _, hs := range harvested.Sessions {
			projLower := strings.ToLower(hs.Project)
			pathLower := strings.ToLower(hs.Path)
			matched := (wtBase != "" && (strings.Contains(projLower, wtBase) || strings.Contains(pathLower, wtBase))) ||
				(repoBase != "" && (strings.Contains(projLower, repoBase) || strings.Contains(pathLower, repoBase)))
			if !matched {
				continue
			}
			if activeTool == "" {
				activeTool = hs.Source
			}
			if extSessionID == "" {
				extSessionID = hs.ID
			}
			start := 0
			if len(hs.Messages) > 8 {
				start = len(hs.Messages) - 8
			}
			for _, m := range hs.Messages[start:] {
				txt := strings.TrimSpace(redactSecrets(m.Text))
				if txt == "" {
					continue
				}
				turns = append(turns, domain.WorkspaceSessionTurn{
					Role:      m.Role,
					Text:      txt,
					Timestamp: m.Timestamp,
				})
				if len(turns) >= 12 {
					break
				}
			}
			if len(turns) >= 12 {
				break
			}
		}

		title := firstNonEmptyStr(req.Title, wt.Title, repoName+" · "+branch)
		summary := strings.TrimSpace(req.Summary)
		if summary == "" {
			if wt.LastCommit != "" {
				summary = "最近提交：" + wt.LastCommit
			} else if len(turns) > 0 {
				summary = turns[len(turns)-1].Text
				if len([]rune(summary)) > 140 {
					summary = string([]rune(summary)[:140]) + "…"
				}
			} else {
				summary = dirtySummary
			}
		}
		handoffMD := renderWorkspaceSessionHandoffMD(title, devName, runtime.GOOS, repoName, branch, headSHA, dirtySummary, wt.ChangedFiles, summary, turns)

		status := "active"
		if wt.SessionState == "idle" && wt.DirtyCount == 0 {
			status = "paused"
		}
		projectID := firstNonEmptyStr(req.ProjectID, wt.ProjectID)
		items = append(items, map[string]any{
			"projectId":         projectID,
			"repositoryId":      wt.RepoID,
			"repoName":          repoName,
			"repoUrl":           redactCloneURL(repoURL),
			"topicId":           wt.TicketID,
			"deviceId":          cfg.DeviceID,
			"deviceName":        devName,
			"deviceOs":          runtime.GOOS,
			"worktreeId":        wt.ID,
			"worktreePath":      wt.Path,
			"branch":            branch,
			"headSha":           headSHA,
			"dirty":             wt.DirtyCount > 0,
			"dirtySummary":      dirtySummary,
			"modifiedFiles":     wt.ChangedFiles,
			"toolId":            activeTool,
			"externalSessionId": extSessionID,
			"title":             title,
			"summary":           summary,
			"recentTurns":       turns,
			"handoffMarkdown":   handoffMD,
			"keyWork":           req.KeyWork,
			"visibility":        "private",
			"status":            status,
			"notifyTeam":        req.NotifyTeam,
		})
	}
	return items
}

func renderWorkspaceSessionHandoffMD(title, devName, devOS, repoName, branch, headSHA, dirtySummary string, changedFiles []string, summary string, turns []domain.WorkspaceSessionTurn) string {
	var b strings.Builder
	b.WriteString("# Webuddy 跨设备会话与工作区同步交接\n\n")
	b.WriteString("- **任务/工作区**：" + title + "\n")
	b.WriteString(fmt.Sprintf("- **来源设备**：%s (%s)\n", devName, devOS))
	b.WriteString(fmt.Sprintf("- **仓库与分支**：`%s` · `%s`", repoName, branch))
	if headSHA != "" {
		short := headSHA
		if len(short) > 10 {
			short = short[:10]
		}
		b.WriteString(fmt.Sprintf(" · HEAD `%s`", short))
	}
	b.WriteString("\n")
	b.WriteString("- **工作区状态**：" + dirtySummary + "\n")
	if summary != "" {
		b.WriteString("- **当前进展摘要**：" + summary + "\n")
	}
	if len(changedFiles) > 0 {
		b.WriteString("\n## 来源设备的未提交改动文件\n")
		for _, f := range changedFiles {
			b.WriteString("- `" + f + "`\n")
		}
		b.WriteString("\n> 注意：未提交本地改动不会自动覆盖本机仓库；请先确认来源设备已 push 分支或按下方会话上下文继续推进。\n")
	}
	if len(turns) > 0 {
		b.WriteString("\n## 最近关键会话上下文（已脱敏）\n")
		for _, t := range turns {
			roleLabel := "用户"
			if t.Role == "assistant" {
				roleLabel = "AI"
			} else if t.Role == "system" {
				roleLabel = "系统"
			}
			b.WriteString(fmt.Sprintf("- **[%s]** %s\n", roleLabel, strings.ReplaceAll(t.Text, "\n", " ")))
		}
	}
	return b.String()
}

// PushWorkspaceSessions immediately syncs local worktrees and session context to the server.
func (s *Service) PushWorkspaceSessions(ctx context.Context, req PushWorkspaceSessionsRequest) ([]domain.WorkspaceSessionSync, int, error) {
	client := s.API()
	if client == nil {
		return nil, 0, errors.New("未配置服务端地址，无法同步工作区")
	}
	items := s.buildLocalWorkspaceSyncItems(ctx, req)
	if len(items) == 0 {
		return []domain.WorkspaceSessionSync{}, 0, nil
	}
	return client.SyncWorkspaceSessions(ctx, map[string]any{"items": items})
}

// PushWorkspaceSessionsIfChanged runs quietly in the background sync loop,
// pushing only when managed workspace/session state changes (at most once per 60s).
func (s *Service) PushWorkspaceSessionsIfChanged(ctx context.Context) {
	if !s.canContactCollabServer() {
		return
	}
	wsAutoSyncState.mu.Lock()
	if time.Since(wsAutoSyncState.lastAt) < 60*time.Second {
		wsAutoSyncState.mu.Unlock()
		return
	}
	wsAutoSyncState.mu.Unlock()

	items := s.buildLocalWorkspaceSyncItems(ctx, PushWorkspaceSessionsRequest{})
	if len(items) == 0 {
		return
	}
	raw, _ := json.Marshal(items)
	sum := sha1.Sum(raw)
	digest := hex.EncodeToString(sum[:])

	wsAutoSyncState.mu.Lock()
	if digest == wsAutoSyncState.lastHash {
		wsAutoSyncState.lastAt = time.Now()
		wsAutoSyncState.mu.Unlock()
		return
	}
	wsAutoSyncState.mu.Unlock()

	if _, _, err := s.API().SyncWorkspaceSessions(ctx, map[string]any{"items": items}); err == nil {
		wsAutoSyncState.mu.Lock()
		wsAutoSyncState.lastAt = time.Now()
		wsAutoSyncState.lastHash = digest
		wsAutoSyncState.mu.Unlock()
	}
}

// ResumeWorkspaceSession restores a synced workspace/session from another device onto this machine.
func (s *Service) ResumeWorkspaceSession(ctx context.Context, req ResumeWorkspaceSessionRequest) (ResumeWorkspaceSessionResult, error) {
	var out ResumeWorkspaceSessionResult
	syncID := strings.TrimSpace(req.SyncID)
	if syncID == "" {
		return out, errors.New("syncId is required")
	}
	client := s.API()
	if client == nil {
		return out, errors.New("未配置服务端地址")
	}
	item, err := client.GetWorkspaceSession(ctx, syncID)
	if err != nil {
		return out, err
	}
	out.Sync = item

	wt, err := s.Worktrees.EnsureWorktree(ctx, EnsureWorktreeRequest{
		ProjectID:  item.ProjectID,
		RepoID:     item.RepositoryID,
		RepoName:   item.RepoName,
		CloneURL:   item.RepoURL,
		Branch:     item.Branch,
		BaseBranch: item.Branch,
		Title:      item.Title,
		TicketID:   item.TopicID,
	})
	if err != nil {
		return out, fmt.Errorf("准备本机工作区失败（请先在本机绑定该仓库或检查克隆权限）: %w", err)
	}
	out.Worktree = wt

	handoffRel := filepath.ToSlash(filepath.Join(".webuddy", "session-handoff", sanitizeSlug(item.ID)+".md"))
	handoffContent := item.HandoffMarkdown
	if strings.TrimSpace(handoffContent) == "" {
		handoffContent = renderWorkspaceSessionHandoffMD(
			item.Title, item.DeviceName, item.DeviceOS, item.RepoName, item.Branch,
			item.HeadSHA, item.DirtySummary, item.ModifiedFiles, item.Summary, item.RecentTurns,
		)
	}
	root, err := os.OpenRoot(wt.Path)
	if err != nil {
		return out, err
	}
	writeErr := collabWrite(root, handoffRel, []byte(handoffContent))
	_ = root.Close()
	if writeErr != nil {
		return out, fmt.Errorf("写入会话交接文件失败: %w", writeErr)
	}
	out.HandoffPath = filepath.Join(wt.Path, filepath.FromSlash(handoffRel))

	if req.Wake {
		if item.Dirty && len(item.ModifiedFiles) > 0 {
			out.Verification = &domain.CandidateTakeoverVerification{
				Status:           domain.TakeoverStatusIncomplete,
				DisplayLabel:     domain.TakeoverDisplayIncomplete,
				CanStartV2:       false,
				TreeMatched:      false,
				MissingFiles:     append([]string(nil), item.ModifiedFiles...),
				RefetchAvailable: true,
				RefetchReason:    "来源工作区包含未冻结的本地改动，仅靠分支与交接说明不足以恢复完整 V1 文件树；请先冻结 V1 快照或重新获取后再启动 V2",
				Message:          fmt.Sprintf("%s：来源设备存在 %d 个未推送/未冻结文件，已中止自动启动模型", domain.TakeoverDisplayIncomplete, len(item.ModifiedFiles)),
				WorktreePath:     wt.Path,
				HandoffPath:      out.HandoffPath,
				ModelCallsMade:   0,
			}
			return out, nil
		}
		toolID := strings.TrimSpace(req.ToolID)
		if toolID == "" {
			toolID = firstNonEmptyStr(item.ToolID, s.Config().DefaultTUI)
		}
		if toolID == "cursor" || toolID == "vscode" || toolID == "antigravity" || toolID == "finder" {
			if err := WakeDesktop(ctx, toolID, wt.Path, handoffRel, 1); err != nil {
				return out, err
			}
			out.LaunchedApp = toolID
		} else {
			// Guard against spawning duplicate terminals for the same topic/worktree.
			if existing := s.findActivePTYForTopicOrWorktree(item.TopicID, wt.ID, wt.Path); existing != nil {
				out.Session = existing
				return out, nil
			}
			if toolID == "" || toolID == "companion" || toolID == "workbuddy" {
				toolID = PreferredDefaultTUI(s.Config(), DiscoverTools())
			}
			prompt := fmt.Sprintf("请先阅读本机工作区里的跨设备同步交接文件 %s，了解来自 %s 的进度与会话上下文后，继续推进：%s", handoffRel, firstNonEmptyStr(item.DeviceName, "其他设备"), firstNonEmptyStr(item.Summary, item.Title))
			sess, err := s.PTYs.StartForTopic(item.TopicID, wt.ID, wt.Path, toolID, prompt, 110, 32, TUICommandOptions{})
			if err != nil {
				return out, err
			}
			out.Session = &sess
		}
	}
	return out, nil
}

func (s *Service) findActivePTYForTopicOrWorktree(topicID, wtID, wtPath string) *PTYSessionSummary {
	if s == nil || s.PTYs == nil {
		return nil
	}
	tid := strings.TrimSpace(topicID)
	wid := strings.TrimSpace(wtID)
	wp := canonicalPath(wtPath)
	for _, sess := range s.PTYs.List() {
		if sess.State == "exited" {
			continue
		}
		if tid != "" && strings.TrimSpace(sess.TopicID) == tid {
			cp := sess
			return &cp
		}
		if wid != "" && sess.WorktreeID == wid {
			cp := sess
			return &cp
		}
		if wp != "" && canonicalPath(sess.WorktreePath) == wp {
			cp := sess
			return &cp
		}
	}
	return nil
}

func isWebuddyMetaRelPath(rel string) bool {
	clean := filepath.ToSlash(strings.TrimSpace(rel))
	clean = strings.TrimPrefix(clean, "./")
	if clean == "" {
		return false
	}
	if clean == ".webuddy/ade.yaml" {
		return false
	}
	if clean == ".webuddy" || strings.HasPrefix(clean, ".webuddy/") {
		return true
	}
	if clean == ".webuddy-handoff.md" || clean == ".webuddy-tmh-mcp.json" {
		return true
	}
	return false
}

func gitOutputWithEnv(ctx context.Context, dir string, extraEnv []string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), extraEnv...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return "", fmt.Errorf("git %s: %s", strings.Join(args, " "), msg)
	}
	return stdout.String(), nil
}

func gitBytesWithEnv(ctx context.Context, dir string, extraEnv []string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), extraEnv...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return nil, fmt.Errorf("git %s: %s", strings.Join(args, " "), msg)
	}
	return stdout.Bytes(), nil
}

// ComputeBusinessTreeSHA computes the deterministic Git tree SHA of all business
// files in wtPath using an isolated temporary index, strictly excluding handoff
// markdown and .webuddy metadata without modifying the real index or working tree.
func ComputeBusinessTreeSHA(ctx context.Context, wtPath string) (string, error) {
	tmpDir, err := os.MkdirTemp("", "wb-tree-idx-*")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmpDir)
	idxEnv := []string{"GIT_INDEX_FILE=" + filepath.Join(tmpDir, "index")}

	// Seed from HEAD if it exists so tracked-but-ignored files stay consistent.
	_, _ = gitOutputWithEnv(ctx, wtPath, idxEnv, "read-tree", "HEAD")
	if beforeBusinessTreeAddHook != nil {
		beforeBusinessTreeAddHook(wtPath)
	}
	if _, err := gitOutputWithEnv(ctx, wtPath, idxEnv, "add", "-A", "--", "."); err != nil {
		return "", err
	}
	if afterBusinessTreeAddHook != nil {
		afterBusinessTreeAddHook(wtPath)
	}
	_, _ = gitOutputWithEnv(ctx, wtPath, idxEnv, "rm", "-r", "--cached", "--ignore-unmatch", "-q", "--",
		".webuddy", ".webuddy-handoff.md", ".webuddy-tmh-mcp.json", "node_modules")
	treeOut, err := gitOutputWithEnv(ctx, wtPath, idxEnv, "write-tree")
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(treeOut), nil
}

func normalizeCandidateTakeoverRef(topicID, candidateID string) string {
	tSlug := sanitizeSlug(firstNonEmptyStr(topicID, "topic"))
	cSlug := sanitizeSlug(firstNonEmptyStr(candidateID, "v1"))
	return fmt.Sprintf("refs/webuddy/candidates/%s/%s", tSlug, cSlug)
}

func sha256HexBytes(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func renderFrozenTakeoverHandoffMD(m domain.CandidateFreezeManifest) string {
	var b strings.Builder
	b.WriteString("# Webuddy 冻结候选交接说明（独立于业务代码树）\n\n")
	b.WriteString(fmt.Sprintf("- **议题 ID**：`%s`\n", m.TopicID))
	b.WriteString(fmt.Sprintf("- **候选版本**：`%s` (%s)\n", m.CandidateID, firstNonEmptyStr(m.VersionLabel, "V1")))
	if m.ProjectID != "" {
		b.WriteString(fmt.Sprintf("- **项目 ID**：`%s`\n", m.ProjectID))
	}
	if m.TargetBranch != "" {
		b.WriteString(fmt.Sprintf("- **目标分支**：`%s`\n", m.TargetBranch))
	}
	if m.BaselineCommit != "" {
		b.WriteString(fmt.Sprintf("- **基线提交**：`%s`\n", m.BaselineCommit))
	}
	b.WriteString(fmt.Sprintf("- **冻结提交 (frozenCommitSHA)**：`%s`\n", m.FrozenCommitSHA))
	b.WriteString(fmt.Sprintf("- **冻结文件树 (frozenTreeSHA)**：`%s`\n", m.FrozenTreeSHA))
	if m.TakeoverRef != "" {
		b.WriteString(fmt.Sprintf("- **受控候选引用**：`%s`\n", m.TakeoverRef))
	}
	if m.SourceDeviceName != "" {
		b.WriteString(fmt.Sprintf("- **来源执行端**：%s\n", m.SourceDeviceName))
	}
	if strings.TrimSpace(m.OriginalPrompt) != "" {
		b.WriteString("\n## 原始业务需求\n\n")
		b.WriteString(strings.TrimSpace(m.OriginalPrompt) + "\n")
	}
	if len(m.ReviewComments) > 0 {
		b.WriteString("\n## 已收修改意见\n\n")
		for idx, c := range m.ReviewComments {
			c = strings.TrimSpace(c)
			if c != "" {
				b.WriteString(fmt.Sprintf("%d. %s\n", idx+1, c))
			}
		}
	}
	if len(m.AppliedRules) > 0 {
		b.WriteString("\n## 已应用团队规则\n\n")
		for _, r := range m.AppliedRules {
			b.WriteString(fmt.Sprintf("- `%s@v%d` %s\n", r.ID, maxInt(1, r.Version), r.Title))
		}
	}
	if len(m.ChangedFiles) > 0 {
		b.WriteString("\n## 关键改动文件清单\n\n")
		for _, f := range m.ChangedFiles {
			b.WriteString("- `" + f + "`\n")
		}
	}
	if strings.TrimSpace(m.HandoffMarkdown) != "" {
		b.WriteString("\n## 附加交接备注\n\n")
		b.WriteString(strings.TrimSpace(m.HandoffMarkdown) + "\n")
	}
	return b.String()
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func (s *Service) takeoverStorageRoot(override string) string {
	if strings.TrimSpace(override) != "" {
		return strings.TrimSpace(override)
	}
	if s != nil {
		cfg := s.Config()
		if strings.TrimSpace(cfg.WorktreeRoot) != "" {
			return filepath.Join(filepath.Dir(cfg.WorktreeRoot), "takeover-handoffs")
		}
	}
	return filepath.Join(HomeDir(), "takeover-handoffs")
}

// FreezeCandidateSnapshot freezes the duty machine's delivered V1 business tree
// into an immutable Git commit + tree SHA (strictly excluding handoff markdown),
// updates a controlled candidate ref, builds snapshot archive + git bundle +
// baseline patch, and writes handoff markdown outside the business code tree.
func (s *Service) FreezeCandidateSnapshot(ctx context.Context, req FreezeCandidateRequest) (FreezeCandidateResult, error) {
	var out FreezeCandidateResult
	wtPath := strings.TrimSpace(req.WorktreePath)
	if wtPath == "" {
		return out, errors.New("worktreePath is required")
	}
	if info, err := os.Stat(wtPath); err != nil || !info.IsDir() {
		return out, fmt.Errorf("worktree directory not found: %s", wtPath)
	}
	commonDir, err := canonicalGitCommonDir(ctx, wtPath)
	if err != nil || commonDir == "" {
		return out, fmt.Errorf("worktree is not a valid git repository: %w", err)
	}
	_ = ensureGitExclude(commonDir, []string{".webuddy/context*", ".webuddy/notes.md", ".webuddy/*.json", ".webuddy-handoff.md", ".webuddy-tmh-mcp.json"})

	candID := strings.TrimSpace(req.CandidateID)
	if candID == "" {
		candID = fmt.Sprintf("cand_%d", time.Now().UnixNano())
	}
	topicID := firstNonEmptyStr(strings.TrimSpace(req.TopicID), "topic")
	versionLabel := firstNonEmptyStr(strings.TrimSpace(req.VersionLabel), "V1")

	headSHA := ""
	if hOut, hErr := gitOutput(ctx, wtPath, "rev-parse", "HEAD"); hErr == nil {
		headSHA = strings.TrimSpace(hOut)
	}
	headTree := ""
	if headSHA != "" {
		if tOut, tErr := gitOutput(ctx, wtPath, "rev-parse", headSHA+"^{tree}"); tErr == nil {
			headTree = strings.TrimSpace(tOut)
		}
	}
	branch := strings.TrimSpace(req.Branch)
	if branch == "" {
		if bOut, bErr := gitOutput(ctx, wtPath, "rev-parse", "--abbrev-ref", "HEAD"); bErr == nil {
			branch = strings.TrimSpace(bOut)
		}
	}

	treeSHA, err := ComputeBusinessTreeSHA(ctx, wtPath)
	if err != nil {
		return out, fmt.Errorf("compute frozen business tree SHA: %w", err)
	}
	if wantHead := strings.TrimSpace(req.ExpectedHeadSHA); wantHead != "" {
		postHead := ""
		if hOut, hErr := gitOutput(ctx, wtPath, "rev-parse", "HEAD"); hErr == nil {
			postHead = strings.TrimSpace(hOut)
		}
		if headSHA != wantHead || postHead != wantHead {
			return out, fmt.Errorf("%w: head %q/%q != expected %q", errFrozenTreeMismatch, headSHA, postHead, wantHead)
		}
	}
	if wantTree := strings.TrimSpace(req.ExpectedTreeSHA); wantTree != "" && treeSHA != wantTree {
		return out, fmt.Errorf("%w: frozen tree %s != expected %s", errFrozenTreeMismatch, treeSHA, wantTree)
	}

	// Verify zero handoff/webuddy metadata leaked into the frozen business tree.
	lsOut, err := gitOutput(ctx, wtPath, "-c", "core.quotepath=false", "ls-tree", "-r", "--name-only", treeSHA)
	if err != nil {
		return out, fmt.Errorf("inspect frozen tree: %w", err)
	}
	for _, line := range strings.Split(lsOut, "\n") {
		p := strings.TrimSpace(line)
		if isWebuddyMetaRelPath(p) {
			return out, fmt.Errorf("handoff metadata leaked into business tree: %s", p)
		}
	}

	frozenCommitSHA := headSHA
	if frozenCommitSHA == "" || headTree != treeSHA {
		commitArgs := []string{"commit-tree", treeSHA}
		if headSHA != "" {
			commitArgs = append(commitArgs, "-p", headSHA)
		}
		commitArgs = append(commitArgs, "-m", fmt.Sprintf("webuddy: freeze %s (%s)", versionLabel, candID))
		authorEnv := []string{
			"GIT_AUTHOR_NAME=Webuddy Freeze",
			"GIT_AUTHOR_EMAIL=freeze@webuddy.local",
			"GIT_COMMITTER_NAME=Webuddy Freeze",
			"GIT_COMMITTER_EMAIL=freeze@webuddy.local",
		}
		cOut, cErr := gitOutputWithEnv(ctx, wtPath, authorEnv, commitArgs...)
		if cErr != nil {
			return out, fmt.Errorf("create frozen candidate commit: %w", cErr)
		}
		frozenCommitSHA = strings.TrimSpace(cOut)
	}

	takeoverRef := normalizeCandidateTakeoverRef(topicID, candID)
	if err := runGit(ctx, wtPath, "update-ref", takeoverRef, frozenCommitSHA); err != nil {
		return out, fmt.Errorf("update controlled candidate ref %s: %w", takeoverRef, err)
	}

	baseline := strings.TrimSpace(req.BaselineCommit)
	if baseline == "" && strings.TrimSpace(req.TargetBranch) != "" {
		for _, refCand := range []string{"origin/" + strings.TrimSpace(req.TargetBranch), strings.TrimSpace(req.TargetBranch)} {
			if bOut, bErr := gitOutput(ctx, wtPath, "rev-parse", "--verify", refCand+"^{commit}"); bErr == nil {
				baseline = strings.TrimSpace(bOut)
				break
			}
		}
	}
	if baseline == "" {
		if pOut, pErr := gitOutput(ctx, wtPath, "rev-parse", "--verify", frozenCommitSHA+"^"); pErr == nil {
			baseline = strings.TrimSpace(pOut)
		}
	}

	changedSet := map[string]string{} // path -> status (A/M/D/...)
	if baseline != "" && baseline != frozenCommitSHA {
		if diffNames, dErr := gitOutput(ctx, wtPath, "-c", "core.quotepath=false", "diff", "--name-status", "--no-renames", baseline, frozenCommitSHA); dErr == nil {
			for _, line := range strings.Split(diffNames, "\n") {
				line = strings.TrimSpace(line)
				if line == "" {
					continue
				}
				parts := strings.SplitN(line, "\t", 2)
				if len(parts) != 2 {
					continue
				}
				st := strings.TrimSpace(parts[0])
				rel := filepath.ToSlash(strings.TrimSpace(parts[1]))
				if rel == "" || isWebuddyMetaRelPath(rel) {
					continue
				}
				changedSet[rel] = st
			}
		}
		if patchBytes, pErr := gitBytesWithEnv(ctx, wtPath, nil, "-c", "core.quotepath=false", "diff", "--binary", baseline, frozenCommitSHA); pErr == nil {
			out.BaselinePatch = string(patchBytes)
		}
	} else {
		// No distinct baseline: digest all business files in the frozen tree.
		for _, line := range strings.Split(lsOut, "\n") {
			rel := filepath.ToSlash(strings.TrimSpace(line))
			if rel != "" && !isWebuddyMetaRelPath(rel) {
				changedSet[rel] = "A"
			}
		}
	}

	changedFiles := make([]string, 0, len(changedSet))
	for f := range changedSet {
		changedFiles = append(changedFiles, f)
	}
	sort.Strings(changedFiles)

	keyDigests := make(map[string]string, len(changedFiles))
	for _, rel := range changedFiles {
		if strings.HasPrefix(changedSet[rel], "D") {
			keyDigests[rel] = domain.KeyFileDeletedDigest
			continue
		}
		blob, bErr := gitBytesWithEnv(ctx, wtPath, nil, "show", frozenCommitSHA+":"+rel)
		if bErr != nil {
			return out, fmt.Errorf("read frozen blob %s: %w", rel, bErr)
		}
		keyDigests[rel] = sha256HexBytes(blob)
	}

	// Build controlled tar.gz snapshot archive directly from frozenCommitSHA (pure business tree).
	archiveBytes, err := gitBytesWithEnv(ctx, wtPath, nil, "archive", "--format=tar.gz", frozenCommitSHA)
	if err != nil {
		return out, fmt.Errorf("create frozen snapshot archive: %w", err)
	}
	archiveSHA := sha256HexBytes(archiveBytes)
	out.SnapshotArchiveBytes = archiveBytes

	// Build self-contained git bundle of the candidate ref for lossless cross-device Git object transfer.
	tmpBundleDir, bTmpErr := os.MkdirTemp("", "wb-bundle-*")
	if bTmpErr == nil {
		defer os.RemoveAll(tmpBundleDir)
		bundlePath := filepath.Join(tmpBundleDir, "candidate.bundle")
		if err := runGit(ctx, wtPath, "bundle", "create", bundlePath, takeoverRef); err == nil {
			if raw, rErr := os.ReadFile(bundlePath); rErr == nil {
				out.GitBundleBytes = raw
			}
		}
	}

	transferMethod := "snapshot_archive"
	if req.PushRefToRemote {
		if err := runGit(ctx, wtPath, "push", "origin", fmt.Sprintf("+%s:%s", frozenCommitSHA, takeoverRef)); err == nil {
			out.RefPushedToRemote = true
			transferMethod = "git_ref"
		}
	}

	devID := strings.TrimSpace(req.SourceDeviceID)
	devName := strings.TrimSpace(req.SourceDeviceName)
	if s != nil {
		cfg := s.Config()
		if devID == "" {
			devID = cfg.DeviceID
		}
		if devName == "" {
			devName = cfg.DeviceName
		}
	}

	now := time.Now().UTC()
	manifest := domain.CandidateFreezeManifest{
		CandidateID:           candID,
		TopicID:               topicID,
		VersionLabel:          versionLabel,
		ProjectID:             strings.TrimSpace(req.ProjectID),
		RepositoryID:          strings.TrimSpace(req.RepositoryID),
		RepoOrigin:            redactCloneURL(actualRepoOrigin(ctx, wtPath)),
		TargetBranch:          strings.TrimSpace(req.TargetBranch),
		Branch:                branch,
		BaselineCommit:        baseline,
		FrozenCommitSHA:       frozenCommitSHA,
		FrozenTreeSHA:         treeSHA,
		TakeoverRef:           takeoverRef,
		TransferMethod:        transferMethod,
		ChangedFiles:          changedFiles,
		KeyFileDigests:        keyDigests,
		SnapshotArchiveSHA256: archiveSHA,
		PatchBaseCommit:       baseline,
		SourceDeviceID:        devID,
		SourceDeviceName:      devName,
		HandoffMarkdown:       strings.TrimSpace(req.HandoffMarkdown),
		OriginalPrompt:        strings.TrimSpace(req.OriginalPrompt),
		ReviewComments:        append([]string(nil), req.ReviewComments...),
		AppliedRules:          append([]domain.CollabRuleRef(nil), req.AppliedRules...),
		FrozenAt:              now,
	}

	// Write handoff markdown strictly OUTSIDE the business git repository so it never pollutes FrozenTreeSHA.
	storageRoot := s.takeoverStorageRoot(req.SnapshotDir)
	handoffDir := filepath.Join(storageRoot, sanitizeSlug(topicID))
	if err := os.MkdirAll(handoffDir, 0o755); err != nil {
		return out, fmt.Errorf("create handoff dir: %w", err)
	}
	handoffPath := filepath.Join(handoffDir, sanitizeSlug(candID)+".handoff.md")
	renderedHandoff := renderFrozenTakeoverHandoffMD(manifest)
	if err := os.WriteFile(handoffPath, []byte(renderedHandoff), 0o600); err != nil {
		return out, fmt.Errorf("write external handoff markdown: %w", err)
	}
	manifest.HandoffPath = handoffPath
	out.HandoffPath = handoffPath

	if strings.TrimSpace(req.SnapshotDir) != "" {
		archPath := filepath.Join(handoffDir, sanitizeSlug(candID)+".tar.gz")
		if err := os.WriteFile(archPath, archiveBytes, 0o600); err != nil {
			return out, fmt.Errorf("write snapshot archive: %w", err)
		}
		out.SnapshotArchivePath = archPath
	}

	out.Manifest = manifest
	return out, nil
}

func isWorktreeDirty(ctx context.Context, dir string) (bool, error) {
	statusOut, err := gitOutput(ctx, dir, "-c", "core.quotepath=false", "status", "--porcelain")
	if err != nil {
		return false, err
	}
	for _, line := range strings.Split(statusOut, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		// Ignore untracked .webuddy helper paths when judging business dirtiness.
		if len(line) > 3 && isWebuddyMetaRelPath(strings.TrimSpace(line[2:])) {
			continue
		}
		return true, nil
	}
	return false, nil
}

func extractFrozenTarGz(destDir string, archiveBytes []byte) error {
	gzr, err := gzip.NewReader(bytes.NewReader(archiveBytes))
	if err != nil {
		return fmt.Errorf("open gzip snapshot: %w", err)
	}
	defer gzr.Close()
	tr := tar.NewReader(gzr)
	absDest, err := filepath.Abs(destDir)
	if err != nil {
		return err
	}
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("read tar entry: %w", err)
		}
		if hdr.Typeflag == tar.TypeXGlobalHeader || hdr.Typeflag == tar.TypeXHeader {
			continue
		}
		rel := filepath.ToSlash(filepath.Clean(hdr.Name))
		rel = strings.TrimPrefix(rel, "./")
		if rel == "" || rel == "." {
			continue
		}
		if strings.HasPrefix(rel, "/") || strings.HasPrefix(rel, "../") || strings.Contains(rel, "/../") || rel == ".." {
			return fmt.Errorf("unsafe path in snapshot archive: %s", hdr.Name)
		}
		if rel == ".git" || strings.HasPrefix(rel, ".git/") || isWebuddyMetaRelPath(rel) {
			// Strictly exclude .git and handoff metadata from business tree extraction.
			continue
		}
		target := filepath.Join(absDest, filepath.FromSlash(rel))
		if target != absDest && !strings.HasPrefix(target, absDest+string(filepath.Separator)) {
			return fmt.Errorf("snapshot entry escapes worktree: %s", hdr.Name)
		}
		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, 0o755); err != nil {
				return err
			}
		case tar.TypeReg, tar.TypeRegA:
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			mode := os.FileMode(hdr.Mode & 0o777)
			if mode == 0 {
				mode = 0o644
			}
			const maxSingleFileBytes = 64 << 20
			f, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
			if err != nil {
				return err
			}
			written, err := io.Copy(f, io.LimitReader(tr, maxSingleFileBytes+1))
			if err != nil {
				_ = f.Close()
				return err
			}
			if written > maxSingleFileBytes {
				_ = f.Close()
				_ = os.Remove(target)
				return fmt.Errorf("snapshot file exceeds 64MB limit: %s", hdr.Name)
			}
			if err := f.Close(); err != nil {
				return err
			}
		case tar.TypeSymlink:
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			linkDest := filepath.Clean(filepath.Join(filepath.Dir(target), hdr.Linkname))
			if linkDest != absDest && !strings.HasPrefix(linkDest, absDest+string(filepath.Separator)) {
				return fmt.Errorf("unsafe symlink in snapshot archive: %s -> %s", hdr.Name, hdr.Linkname)
			}
			_ = os.Remove(target)
			if err := os.Symlink(hdr.Linkname, target); err != nil {
				return err
			}
		}
	}
	return nil
}

func clearBusinessFilesInFreshWorktree(dir string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		name := e.Name()
		if name == ".git" || isWebuddyMetaRelPath(name) {
			continue
		}
		if err := os.RemoveAll(filepath.Join(dir, name)); err != nil {
			return err
		}
	}
	return nil
}

func verifyReconstructedWorktree(ctx context.Context, wtPath string, m domain.CandidateFreezeManifest, handoffPath string) domain.CandidateTakeoverVerification {
	v := domain.CandidateTakeoverVerification{
		ExpectedCommitSHA: strings.TrimSpace(m.FrozenCommitSHA),
		ExpectedTreeSHA:   strings.TrimSpace(m.FrozenTreeSHA),
		WorktreePath:      wtPath,
		HandoffPath:       handoffPath,
		ModelCallsMade:    0,
	}
	if headOut, err := gitOutput(ctx, wtPath, "rev-parse", "HEAD"); err == nil {
		v.ActualCommitSHA = strings.TrimSpace(headOut)
	}
	actualTree, err := ComputeBusinessTreeSHA(ctx, wtPath)
	if err != nil {
		v.Status = domain.TakeoverStatusIncomplete
		v.DisplayLabel = domain.TakeoverDisplayIncomplete
		v.CanStartV2 = false
		v.RefetchAvailable = true
		v.RefetchReason = fmt.Sprintf("无法计算本机工作区文件树标识: %v", err)
		v.Message = fmt.Sprintf("%s：%s", domain.TakeoverDisplayIncomplete, v.RefetchReason)
		return v
	}
	v.ActualTreeSHA = actualTree

	// Verify key file digests & required changed files.
	checked := map[string]bool{}
	keys := make([]string, 0, len(m.KeyFileDigests))
	for k := range m.KeyFileDigests {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, rel := range keys {
		if isWebuddyMetaRelPath(rel) {
			continue
		}
		checked[rel] = true
		wantDigest := strings.TrimSpace(m.KeyFileDigests[rel])
		full := filepath.Join(wtPath, filepath.FromSlash(rel))
		raw, rErr := os.ReadFile(full)
		if wantDigest == domain.KeyFileDeletedDigest {
			if rErr == nil {
				v.MismatchedFiles = append(v.MismatchedFiles, rel)
			}
			continue
		}
		if rErr != nil {
			v.MissingFiles = append(v.MissingFiles, rel)
			continue
		}
		if wantDigest != "" && sha256HexBytes(raw) != wantDigest {
			v.MismatchedFiles = append(v.MismatchedFiles, rel)
		}
	}
	for _, rel := range m.ChangedFiles {
		rel = filepath.ToSlash(strings.TrimSpace(rel))
		if rel == "" || checked[rel] || isWebuddyMetaRelPath(rel) {
			continue
		}
		full := filepath.Join(wtPath, filepath.FromSlash(rel))
		if _, rErr := os.Stat(full); rErr != nil {
			v.MissingFiles = append(v.MissingFiles, rel)
		}
	}

	v.TreeMatched = v.ExpectedTreeSHA != "" && v.ActualTreeSHA == v.ExpectedTreeSHA
	if v.TreeMatched && len(v.MissingFiles) == 0 && len(v.MismatchedFiles) == 0 {
		v.Status = domain.TakeoverStatusVerified
		v.DisplayLabel = domain.TakeoverDisplayVerified
		v.CanStartV2 = true
		v.RefetchAvailable = false
		v.Message = fmt.Sprintf("%s（tree %s）", domain.TakeoverDisplayVerified, takeoverShortSHA(v.ActualTreeSHA))
		return v
	}

	v.Status = domain.TakeoverStatusIncomplete
	v.DisplayLabel = domain.TakeoverDisplayIncomplete
	v.CanStartV2 = false
	v.RefetchAvailable = true
	var reasons []string
	if v.ExpectedTreeSHA == "" {
		reasons = append(reasons, "缺少 V1 冻结 tree SHA")
	} else if !v.TreeMatched {
		reasons = append(reasons, fmt.Sprintf("文件树标识不符（期望 %s，实际 %s）", takeoverShortSHA(v.ExpectedTreeSHA), takeoverShortSHA(v.ActualTreeSHA)))
	}
	if len(v.MissingFiles) > 0 {
		reasons = append(reasons, fmt.Sprintf("缺少文件：%s", strings.Join(v.MissingFiles, "、")))
	}
	if len(v.MismatchedFiles) > 0 {
		reasons = append(reasons, fmt.Sprintf("文件内容不一致：%s", strings.Join(v.MismatchedFiles, "、")))
	}
	v.RefetchReason = strings.Join(reasons, "；")
	v.Message = fmt.Sprintf("%s：%s。请点击「重新获取 V1」补齐文件后再继续 V2。", domain.TakeoverDisplayIncomplete, v.RefetchReason)
	return v
}

func takeoverShortSHA(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > 10 {
		return s[:10]
	}
	if s == "" {
		return "(空)"
	}
	return s
}

// TakeoverFrozenCandidate reconstructs an exact frozen V1 candidate tree in a
// clean independent local worktree and verifies FrozenTreeSHA + key files BEFORE
// allowing V2 execution.
//
// Invariants:
//   - Never overwrites dirty local files (always uses an independent clean worktree).
//   - Never revives cancelled tasks or overrides an active/unfinished execution.
//   - Never spawns duplicate terminals for the same topic/worktree.
//   - On missing files, branch-and-handoff-only payload, or tree SHA mismatch:
//     stops at 「尚未取齐 V1」 with RefetchAvailable=true and ModelCallsMade=0.
func (s *Service) TakeoverFrozenCandidate(ctx context.Context, req TakeoverFrozenCandidateRequest) (TakeoverFrozenCandidateResult, error) {
	var out TakeoverFrozenCandidateResult

	// 1. Guard against reviving cancelled tasks.
	st := strings.ToLower(strings.TrimSpace(req.TaskStatus))
	if st == "cancelled" || st == "canceled" {
		out.Verification = domain.CandidateTakeoverVerification{
			Status:           domain.TakeoverStatusIncomplete,
			DisplayLabel:     domain.TakeoverDisplayIncomplete,
			CanStartV2:       false,
			RefetchAvailable: false,
			RefetchReason:    "任务已取消，禁止接管并复活已取消任务",
			Message:          "任务已取消，无法接管继续执行",
			ModelCallsMade:   0,
		}
		return out, errors.New("任务已取消，禁止通过接管复活已取消任务")
	}

	// 2. Guard against unfinished previous execution.
	if req.ExistingExecutionActive {
		out.Verification = domain.CandidateTakeoverVerification{
			Status:           domain.TakeoverStatusIncomplete,
			DisplayLabel:     domain.TakeoverDisplayIncomplete,
			CanStartV2:       false,
			RefetchAvailable: false,
			RefetchReason:    "旧执行尚未结束或未完成移交，暂不允许本地接管",
			Message:          "原执行尚未结束或未完成移交，请等待结束后再接管",
			ModelCallsMade:   0,
		}
		return out, errors.New("原执行尚未结束或未完成移交，暂不允许接管")
	}

	// 3. Guard against duplicate terminals for the same topic.
	if existing := s.findActivePTYForTopicOrWorktree(req.Manifest.TopicID, "", ""); existing != nil && !req.ReuseExistingTerminal {
		out.Session = existing
		out.Verification = domain.CandidateTakeoverVerification{
			Status:           domain.TakeoverStatusIncomplete,
			DisplayLabel:     domain.TakeoverDisplayIncomplete,
			CanStartV2:       false,
			RefetchAvailable: false,
			RefetchReason:    "该任务已存在活跃终端，避免重复启动终端",
			Message:          fmt.Sprintf("已存在活跃终端 (%s)，已复用原终端，未重复拉起", existing.ID),
			ModelCallsMade:   0,
		}
		return out, errors.New("该任务已存在活跃终端，禁止重复启动终端")
	}

	m := req.Manifest
	// Write handoff markdown strictly outside the business git tree (preserving prompt, comments, rules).
	handoffDir := filepath.Join(s.takeoverStorageRoot(""), sanitizeSlug(firstNonEmptyStr(m.TopicID, "topic")))
	_ = os.MkdirAll(handoffDir, 0o755)
	handoffPath := filepath.Join(handoffDir, sanitizeSlug(firstNonEmptyStr(m.CandidateID, "v1"))+".takeover-handoff.md")
	_ = os.WriteFile(handoffPath, []byte(renderFrozenTakeoverHandoffMD(m)), 0o600)

	// 4. Negative control: branch + handoff markdown only (missing FrozenTreeSHA / FrozenCommitSHA).
	if strings.TrimSpace(m.FrozenTreeSHA) == "" || strings.TrimSpace(m.FrozenCommitSHA) == "" {
		out.Verification = domain.CandidateTakeoverVerification{
			Status:            domain.TakeoverStatusIncomplete,
			DisplayLabel:      domain.TakeoverDisplayIncomplete,
			CanStartV2:        false,
			TreeMatched:       false,
			ExpectedCommitSHA: strings.TrimSpace(m.FrozenCommitSHA),
			ExpectedTreeSHA:   strings.TrimSpace(m.FrozenTreeSHA),
			MissingFiles:      append([]string(nil), m.ChangedFiles...),
			RefetchAvailable:  true,
			RefetchReason:     "仅提供分支和交接说明，缺少冻结提交（frozenCommitSHA）或文件树标识（frozenTreeSHA），无法确认 V1 代码已到齐",
			Message:           fmt.Sprintf("%s：仅提供分支和交接说明不足以接管，请重新获取完整 V1 快照", domain.TakeoverDisplayIncomplete),
			HandoffPath:       handoffPath,
			ModelCallsMade:    0,
		}
		out.TransferUsed = "none"
		return out, nil
	}

	// 5. Resolve target repository on this machine (never overwriting dirty local files).
	repoRoot := strings.TrimSpace(req.RepoPath)
	if repoRoot == "" && s != nil && s.Worktrees != nil {
		cfg := s.Config()
		resolved, err := s.Worktrees.resolveOrCloneRepo(ctx, cfg, EnsureWorktreeRequest{
			ProjectID: m.ProjectID,
			RepoID:    m.RepositoryID,
			CloneURL:  m.RepoOrigin,
		})
		if err != nil {
			return out, fmt.Errorf("未找到本地对应仓库: %w", err)
		}
		repoRoot = resolved
	}
	if repoRoot == "" {
		return out, errors.New("repoPath is required for local takeover")
	}
	repoRoot = canonicalPath(repoRoot)
	commonDir, err := canonicalGitCommonDir(ctx, repoRoot)
	if err != nil || commonDir == "" {
		return out, fmt.Errorf("local repository %s is not a valid git repo: %w", repoRoot, err)
	}
	if strings.TrimSpace(m.RepoOrigin) != "" {
		localOrigin := redactCloneURL(actualRepoOrigin(ctx, repoRoot))
		if localOrigin != "" && !sameOriginNormalized(localOrigin, m.RepoOrigin) {
			return out, fmt.Errorf("仓库来源不匹配：本机 %s，V1 来自 %s，已中止接管", localOrigin, m.RepoOrigin)
		}
	}

	defer lockRepo(commonDir)()
	_ = ensureGitExclude(commonDir, []string{".webuddy/context*", ".webuddy/notes.md", ".webuddy/*.json", ".webuddy-handoff.md", ".webuddy-tmh-mcp.json"})

	// Determine a clean independent worktree directory (NEVER touching or overwriting dirty local repos/worktrees).
	wtBaseRoot := strings.TrimSpace(req.TargetWorktreeRoot)
	if wtBaseRoot == "" {
		if s != nil && strings.TrimSpace(s.Config().WorktreeRoot) != "" {
			wtBaseRoot = s.Config().WorktreeRoot
		} else {
			wtBaseRoot = filepath.Join(HomeDir(), "worktrees")
		}
	}
	repoSlug := sanitizeSlug(filepath.Base(repoRoot)) + "-" + repoIdentityHash(commonDir)
	takeoverSlug := fmt.Sprintf("takeover-%s-%s", sanitizeSlug(firstNonEmptyStr(m.TopicID, "topic")), sanitizeSlug(firstNonEmptyStr(m.CandidateID, "v1")))
	baseTakeoverPath := filepath.Join(wtBaseRoot, repoSlug, takeoverSlug)
	wtPath := baseTakeoverPath
	for attempt := 0; attempt < 100; attempt++ {
		if _, statErr := os.Stat(wtPath); statErr != nil {
			break
		}
		wtPath = fmt.Sprintf("%s-%d", baseTakeoverPath, time.Now().UnixNano()%100000000+int64(attempt))
	}
	if err := os.MkdirAll(filepath.Dir(wtPath), 0o755); err != nil {
		return out, err
	}

	// 6. Attempt controlled transfer in strict priority order:
	//    (A) controlled Git ref / commit, (B) git bundle, (C) verified baseline patch, (D) snapshot tar.gz archive.
	archiveBytes := req.SnapshotArchiveBytes
	if len(archiveBytes) == 0 && strings.TrimSpace(req.SnapshotArchivePath) != "" {
		if raw, rErr := os.ReadFile(strings.TrimSpace(req.SnapshotArchivePath)); rErr == nil {
			archiveBytes = raw
		}
	}

	commitPresent := func(sha string) bool {
		if strings.TrimSpace(sha) == "" {
			return false
		}
		return runGit(ctx, repoRoot, "cat-file", "-e", sha+"^{commit}") == nil
	}

	if !commitPresent(m.FrozenCommitSHA) && strings.TrimSpace(m.TakeoverRef) != "" {
		_ = runGit(ctx, repoRoot, "fetch", "origin", fmt.Sprintf("+%s:%s", m.TakeoverRef, m.TakeoverRef))
	}
	if !commitPresent(m.FrozenCommitSHA) && len(req.GitBundleBytes) > 0 {
		tmpB, bErr := os.MkdirTemp("", "wb-takeover-bundle-*")
		if bErr == nil {
			defer os.RemoveAll(tmpB)
			bp := filepath.Join(tmpB, "v1.bundle")
			if wErr := os.WriteFile(bp, req.GitBundleBytes, 0o600); wErr == nil {
				if strings.TrimSpace(m.TakeoverRef) != "" {
					_ = runGit(ctx, repoRoot, "fetch", bp, fmt.Sprintf("+%s:%s", m.TakeoverRef, m.TakeoverRef))
				} else {
					_ = runGit(ctx, repoRoot, "fetch", bp, "HEAD")
				}
				if commitPresent(m.FrozenCommitSHA) {
					out.TransferUsed = "git_bundle"
				}
			}
		}
	}

	takeoverBranch := fmt.Sprintf("webuddy/takeover-%s-%d", sanitizeSlug(firstNonEmptyStr(m.CandidateID, "v1")), time.Now().UnixNano())

	switch {
	case commitPresent(m.FrozenCommitSHA):
		if out.TransferUsed == "" {
			out.TransferUsed = "git_ref"
		}
		if err := runGit(ctx, repoRoot, "worktree", "add", "-b", takeoverBranch, wtPath, m.FrozenCommitSHA); err != nil {
			return out, fmt.Errorf("create takeover worktree from frozen commit: %w", err)
		}

	case strings.TrimSpace(req.BaselinePatch) != "" && commitPresent(firstNonEmptyStr(m.PatchBaseCommit, m.BaselineCommit)):
		baseSHA := firstNonEmptyStr(m.PatchBaseCommit, m.BaselineCommit)
		if err := runGit(ctx, repoRoot, "worktree", "add", "-b", takeoverBranch, wtPath, baseSHA); err != nil {
			return out, fmt.Errorf("create takeover worktree from baseline: %w", err)
		}
		tmpP, pErr := os.MkdirTemp("", "wb-takeover-patch-*")
		if pErr != nil {
			return out, pErr
		}
		defer os.RemoveAll(tmpP)
		patchFile := filepath.Join(tmpP, "v1.patch")
		if err := os.WriteFile(patchFile, []byte(req.BaselinePatch), 0o600); err != nil {
			return out, err
		}
		if err := runGit(ctx, wtPath, "apply", "--whitespace=nowarn", patchFile); err != nil {
			// Patch failed to apply -> fall through to verification which will cleanly report incomplete V1.
			out.TransferUsed = "baseline_patch_failed"
		} else {
			out.TransferUsed = "baseline_patch"
		}

	case len(archiveBytes) > 0:
		if strings.TrimSpace(m.SnapshotArchiveSHA256) != "" && sha256HexBytes(archiveBytes) != strings.TrimSpace(m.SnapshotArchiveSHA256) {
			out.Verification = domain.CandidateTakeoverVerification{
				Status:            domain.TakeoverStatusIncomplete,
				DisplayLabel:      domain.TakeoverDisplayIncomplete,
				CanStartV2:        false,
				TreeMatched:       false,
				ExpectedCommitSHA: m.FrozenCommitSHA,
				ExpectedTreeSHA:   m.FrozenTreeSHA,
				RefetchAvailable:  true,
				RefetchReason:     "V1 快照归档校验和 (SHA-256) 不匹配，文件可能已损坏",
				Message:           fmt.Sprintf("%s：快照归档校验失败，请重新获取 V1", domain.TakeoverDisplayIncomplete),
				HandoffPath:       handoffPath,
				ModelCallsMade:    0,
			}
			out.TransferUsed = "snapshot_archive_corrupt"
			return out, nil
		}
		baseRef := firstNonEmptyStr(m.BaselineCommit, m.TargetBranch, "HEAD")
		if !commitPresent(baseRef) {
			baseRef = "HEAD"
		}
		if err := runGit(ctx, repoRoot, "worktree", "add", "-B", takeoverBranch, wtPath, baseRef); err != nil {
			return out, fmt.Errorf("create takeover worktree for archive: %w", err)
		}
		if err := clearBusinessFilesInFreshWorktree(wtPath); err != nil {
			return out, fmt.Errorf("prepare fresh takeover worktree: %w", err)
		}
		if err := extractFrozenTarGz(wtPath, archiveBytes); err != nil {
			return out, fmt.Errorf("extract V1 snapshot archive: %w", err)
		}
		out.TransferUsed = "snapshot_archive"

	default:
		// No transfer payload could reach the local machine (e.g. only branch + handoff markdown).
		// Check out target/branch into an independent read-only inspection worktree so verification
		// reports exact missing files & tree SHA mismatch without touching the user's repo.
		inspectRef := firstNonEmptyStr(m.Branch, m.TargetBranch, "HEAD")
		if runGit(ctx, repoRoot, "rev-parse", "--verify", inspectRef+"^{commit}") != nil {
			inspectRef = "HEAD"
		}
		if err := runGit(ctx, repoRoot, "worktree", "add", "--detach", wtPath, inspectRef); err != nil {
			return out, fmt.Errorf("create inspection worktree: %w", err)
		}
		out.TransferUsed = "none"
	}

	wtPath = canonicalPath(wtPath)

	// 7. Strict verification gate BEFORE allowing V2 model execution!
	verification := verifyReconstructedWorktree(ctx, wtPath, m, handoffPath)
	out.Verification = verification

	if !verification.CanStartV2 {
		// Guaranteed 0 model calls! Clean up unverified inspection worktree? Keep path info for diagnostics,
		// do NOT unlock V2, do NOT invoke req.RunV2Model.
		return out, nil
	}

	// Register verified independent worktree entry cleanly.
	nowStr := time.Now().UTC().Format(time.RFC3339)
	entry := &WorktreeEntry{
		ID:           makeEntryID(commonDir, repoRoot, takeoverBranch, wtPath),
		ProjectID:    m.ProjectID,
		RepoID:       m.RepositoryID,
		TicketID:     m.TopicID,
		Title:        firstNonEmptyStr(m.VersionLabel, m.CandidateID, takeoverBranch),
		RepoPath:     repoRoot,
		GitCommonDir: commonDir,
		CloneURL:     m.RepoOrigin,
		Path:         wtPath,
		Branch:       takeoverBranch,
		BaseBranch:   firstNonEmptyStr(m.TargetBranch, m.Branch),
		HandoffPath:  handoffPath,
		CreatedAt:    nowStr,
		LastUsedAt:   nowStr,
	}
	if s != nil && s.Worktrees != nil {
		s.Worktrees.mu.Lock()
		s.Worktrees.entries[entry.ID] = *entry
		_ = s.Worktrees.saveLocked()
		s.Worktrees.mu.Unlock()
	}
	out.Worktree = entry

	// 8. Only after exact tree SHA + key files match, unlock V2 model execution!
	if req.RunV2Model != nil {
		if err := req.RunV2Model(ctx, wtPath); err != nil {
			out.Verification.ModelCallsMade = 1
			return out, err
		}
		out.Verification.ModelCallsMade = 1
	}
	return out, nil
}

func sameOriginNormalized(a, b string) bool {
	norm := func(s string) string {
		s = strings.TrimSpace(strings.ToLower(s))
		s = strings.TrimSuffix(s, "/")
		s = strings.TrimSuffix(s, ".git")
		return s
	}
	if norm(a) == norm(b) {
		return true
	}
	return false
}

// autoFreezeDeliveredLoopCandidate freezes the delivered workspace business tree
// right after a loop outcome flushes to the server and uploads its frozen commit/tree
// manifest + snapshot archive to POST /api/v1/work-items/:id/candidates.
// When pin is non-nil (human-confirmed ambiguous review delivery), FreezeCandidateSnapshot
// directly verifies the produced immutable Git tree SHA (and HEAD SHA) against the pause-time
// pin BEFORE creating commit/ref/archive/bundle and BEFORE upload — defeating A->B->A TOCTOU
// even if the working tree is restored to A after git add captures B.
// Best-effort: never blocks or fails the already-recorded delivery receipt.
func (s *Service) autoFreezeDeliveredLoopCandidate(ctx context.Context, loopState CollabLoopState, eventID, summary, commitRef string) {
	s.autoFreezeDeliveredLoopCandidateWithPin(ctx, loopState, eventID, summary, commitRef, nil)
}

func (s *Service) autoFreezeDeliveredLoopCandidateWithPin(ctx context.Context, loopState CollabLoopState, eventID, summary, commitRef string, pin *confirmedWorkspacePin) {
	if s == nil || s.API() == nil || strings.TrimSpace(loopState.TopicID) == "" || strings.TrimSpace(loopState.WorkspacePath) == "" {
		return
	}
	freezeCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()

	expectedTreeSHA := ""
	expectedHeadSHA := ""
	if pin != nil {
		expectedTreeSHA = strings.TrimSpace(pin.BusinessTreeSHA)
		expectedHeadSHA = strings.TrimSpace(pin.HeadSHA)
		if expectedTreeSHA == "" {
			log.Printf("auto-freeze candidate %s aborted: missing immutable businessTreeSHA pin", loopState.TopicID)
			return
		}
		if snap, dErr := captureWorkspaceSnapshot(freezeCtx, loopState.WorkspacePath); dErr != nil || !pin.matchesSnapshot(snap) {
			log.Printf("auto-freeze candidate %s aborted before freeze: workspace drifted from pin (err=%v)", loopState.TopicID, dErr)
			return
		}
	}

	sheet, err := s.API().GetWorkItemDeliverySheet(freezeCtx, loopState.TopicID)
	if err != nil {
		log.Printf("auto-freeze candidate %s (fetch delivery-sheet): %v", loopState.TopicID, err)
		return
	}
	cand := sheet.CurrentCandidate
	if cand == nil && len(sheet.Candidates) > 0 {
		cand = &sheet.Candidates[len(sheet.Candidates)-1]
	}
	candID := ""
	versionLabel := fmt.Sprintf("V%d", max(1, len(sheet.Candidates)+1))
	baseline := ""
	targetBranch := strings.TrimSpace(sheet.WorkItem.BaseBranch)
	repoID := strings.TrimSpace(sheet.WorkItem.RepositoryID)
	if cand != nil && strings.TrimSpace(cand.ID) != "" && strings.TrimSpace(cand.RunID) == strings.TrimSpace(loopState.ID) {
		candID = cand.ID
		versionLabel = firstNonEmptyStr(cand.VersionLabel, versionLabel)
		baseline = strings.TrimSpace(cand.BaselineCommitSHA)
		targetBranch = firstNonEmptyStr(strings.TrimSpace(cand.BaseBranch), targetBranch)
		repoID = firstNonEmptyStr(strings.TrimSpace(cand.RepositoryID), repoID)
	}
	if baseline == "" && loopState.baseline != nil {
		baseline = strings.TrimSpace(loopState.baseline.Head)
	}
	targetBranch = firstNonEmptyStr(targetBranch, strings.TrimSpace(loopState.ExpectedBranch))
	devID, devName := s.DeviceIdentity()

	frozen, err := s.FreezeCandidateSnapshot(freezeCtx, FreezeCandidateRequest{
		WorktreePath:     loopState.WorkspacePath,
		TopicID:          loopState.TopicID,
		CandidateID:      candID,
		VersionLabel:     versionLabel,
		ProjectID:        firstNonEmptyStr(loopState.ProjectID, sheet.WorkItem.ProjectID),
		RepositoryID:     firstNonEmptyStr(loopState.RepositoryID, repoID),
		TargetBranch:     targetBranch,
		BaselineCommit:   baseline,
		SourceDeviceID:   devID,
		SourceDeviceName: devName,
		HandoffMarkdown:  strings.TrimSpace(summary),
		OriginalPrompt:   firstNonEmptyStr(strings.TrimSpace(loopState.BaseGoalPrompt), strings.TrimSpace(loopState.GoalPrompt)),
		AppliedRules:     append([]domain.CollabRuleRef(nil), loopState.RuleRefs...),
		PushRefToRemote:  false,
		ExpectedTreeSHA:  expectedTreeSHA,
		ExpectedHeadSHA:  expectedHeadSHA,
	})
	if err != nil {
		log.Printf("auto-freeze candidate %s/%s: %v", loopState.TopicID, candID, err)
		return
	}
	if expectedTreeSHA != "" && strings.TrimSpace(frozen.Manifest.FrozenTreeSHA) != expectedTreeSHA {
		log.Printf("auto-freeze candidate %s/%s aborted before upload: immutable FrozenTreeSHA %s != expected %s", loopState.TopicID, candID, frozen.Manifest.FrozenTreeSHA, expectedTreeSHA)
		return
	}
	if err := s.uploadFrozenCandidateSnapshot(freezeCtx, loopState.TopicID, candID, frozen); err != nil {
		log.Printf("auto-freeze candidate %s/%s (upload): %v", loopState.TopicID, candID, err)
	}
}
