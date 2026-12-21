package companion

import (
	"agentflow/internal/domain"
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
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
	Sync        domain.WorkspaceSessionSync `json:"sync"`
	Worktree    *WorktreeEntry              `json:"worktree"`
	HandoffPath string                      `json:"handoffPath"`
	Session     *PTYSessionSummary          `json:"session,omitempty"`
	LaunchedApp string                      `json:"launchedApp,omitempty"`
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
			"keyWork":           req.KeyWork || wt.DirtyCount > 0 || wt.ActiveSessions > 0,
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
