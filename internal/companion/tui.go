package companion

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"strings"
	"time"
	"unicode/utf8"
)

type remoteQueueItem struct {
	Kind      string
	ID        string
	ProjectID string
	Title     string
	Status    string
	Meta      string
	ReviewID  string
	TicketID  string
	Branch    string
	RepoPath  string
}

// RunTUI launches the interactive Orca-style terminal dashboard.
func RunTUI(ctx context.Context, svc *Service) error {
	fd := int(os.Stdin.Fd())
	rawState, err := makeRaw(fd)
	if err != nil {
		return fmt.Errorf("TUI requires an interactive terminal: %w", err)
	}
	fmt.Print("\x1b[?1049h\x1b[?25l") // alternate screen + hide cursor
	defer func() {
		fmt.Print("\x1b[?25h\x1b[?1049l")
		_ = restoreTerm(fd, rawState)
	}()

	tab := 0 // 0 = worktrees, 1 = remote queue
	selWT := 0
	selRemote := 0
	statusMsg := "就绪 · 按 r 同步远端 Webuddy，按 c/x/g/o/a/v 唤醒本地工具"

	var worktrees []WorktreeStatus
	var snap RemoteSnapshot
	var remoteItems []remoteQueueItem
	var lastRisk *RiskCheckResult

	refresh := func() {
		rCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
		defer cancel()
		worktrees = svc.Worktrees.List(rCtx, svc.PTYs.List())
		snap = svc.Client.SyncSnapshot(rCtx, "")
		remoteItems = buildRemoteQueue(snap)
		if selWT >= len(worktrees) && len(worktrees) > 0 {
			selWT = len(worktrees) - 1
		}
		if selRemote >= len(remoteItems) && len(remoteItems) > 0 {
			selRemote = len(remoteItems) - 1
		}
	}
	refresh()

	readKeyCh := make(chan string, 16)
	go func() {
		buf := make([]byte, 32)
		for {
			n, rErr := os.Stdin.Read(buf)
			if rErr != nil || n == 0 {
				close(readKeyCh)
				return
			}
			readKeyCh <- decodeKeySequence(buf[:n])
		}
	}()

	pauseRawForInteractive := func(fn func()) {
		fmt.Print("\x1b[?25h\x1b[?1049l")
		_ = restoreTerm(fd, rawState)
		fn()
		if nextState, rErr := makeRaw(fd); rErr == nil {
			rawState = nextState
		}
		fmt.Print("\x1b[?1049h\x1b[?25l")
	}

	promptLine := func(label string) string {
		var val string
		pauseRawForInteractive(func() {
			fmt.Print(label + ": ")
			scanner := bufio.NewScanner(os.Stdin)
			if scanner.Scan() {
				val = strings.TrimSpace(scanner.Text())
			}
		})
		return val
	}

	wakeSelectedTUI := func(toolID string) {
		if len(worktrees) == 0 {
			statusMsg = "请先选中或创建一个 Worktree（按 n 新建，或 Tab 切换到远端队列按 w Eject）"
			return
		}
		wt := worktrees[selWT]
		if !wt.Exists {
			statusMsg = "Worktree 目录不存在：" + wt.Path
			return
		}
		pauseRawForInteractive(func() {
			prompt := ""
			if wt.HandoffPath != "" {
				if _, sErr := os.Stat(wt.HandoffPath); sErr == nil {
					prompt = "请先阅读 .webuddy-handoff.md 中的交接信息再开始。"
				}
			}
			err := AttachTUIInteractive(ctx, toolID, wt.Path, prompt, nil)
			if err != nil {
				statusMsg = fmt.Sprintf("唤醒 %s 失败: %v", toolID, err)
			} else {
				statusMsg = fmt.Sprintf("已从 %s 返回 (%s)", toolID, wt.Branch)
			}
		})
		refresh()
	}

	wakeSelectedDesktop := func(appID string) {
		if len(worktrees) == 0 {
			statusMsg = "当前无 Worktree，请先按 n 新建或从远端队列 Eject"
			return
		}
		wt := worktrees[selWT]
		if err := WakeDesktop(ctx, appID, wt.Path, "", 0); err != nil {
			statusMsg = fmt.Sprintf("唤醒 %s 失败: %v", appID, err)
		} else {
			statusMsg = fmt.Sprintf("已唤醒 %s 打开 %s", appID, wt.Path)
		}
	}

	for {
		cols, rows := getTermSize(fd)
		renderTUI(cols, rows, svc, tab, selWT, selRemote, worktrees, remoteItems, snap, lastRisk, statusMsg)

		select {
		case <-ctx.Done():
			return nil
		case key, ok := <-readKeyCh:
			if !ok {
				return nil
			}
			switch key {
			case "q", "ctrl+c":
				return nil
			case "tab":
				tab = 1 - tab
			case "j", "down":
				if tab == 0 && selWT+1 < len(worktrees) {
					selWT++
					lastRisk = nil
				} else if tab == 1 && selRemote+1 < len(remoteItems) {
					selRemote++
				}
			case "k", "up":
				if tab == 0 && selWT > 0 {
					selWT--
					lastRisk = nil
				} else if tab == 1 && selRemote > 0 {
					selRemote--
				}
			case "r":
				statusMsg = "正在刷新本地 Worktree 与远端 Webuddy..."
				renderTUI(cols, rows, svc, tab, selWT, selRemote, worktrees, remoteItems, snap, lastRisk, statusMsg)
				refresh()
				statusMsg = fmt.Sprintf("同步完成：%d 个 Worktree · %d 条远端任务", len(worktrees), len(remoteItems))
			case "c":
				wakeSelectedTUI("claude")
			case "x":
				wakeSelectedTUI("codex")
			case "g":
				wakeSelectedTUI("gemini")
			case "s":
				wakeSelectedTUI("shell")
			case "o":
				wakeSelectedDesktop("cursor")
			case "a":
				wakeSelectedDesktop("antigravity")
			case "v":
				wakeSelectedDesktop("vscode")
			case "t":
				if len(worktrees) > 0 {
					tool := PreferredDefaultTUI(svc.Config(), svc.Tools())
					if err := WakeTUIInNativeTerminal(ctx, tool, svc.Config().DefaultTerminal, worktrees[selWT].Path, ""); err != nil {
						statusMsg = "新窗口打开失败: " + err.Error()
					} else {
						statusMsg = fmt.Sprintf("已在系统终端唤醒 %s", tool)
					}
				}
			case "p":
				if len(worktrees) == 0 {
					statusMsg = "当前无 Worktree"
					continue
				}
				statusMsg = "正在运行本地 TMH 0-Token 预检..."
				renderTUI(cols, rows, svc, tab, selWT, selRemote, worktrees, remoteItems, snap, lastRisk, statusMsg)
				res, pErr := RunRiskCheck(ctx, svc.Config(), worktrees[selWT].Path, worktrees[selWT].BaseBranch)
				if pErr != nil {
					statusMsg = "预检失败: " + pErr.Error()
				} else {
					lastRisk = res
					statusMsg = fmt.Sprintf("预检完成 [%s] Tier=%s (%s)", res.Engine, res.Tier, res.Summary)
				}
			case "n":
				repoPath := promptLine("本地 Git 仓库路径 (留空取消)")
				if repoPath == "" {
					statusMsg = "已取消新建 Worktree"
					continue
				}
				branch := promptLine("分支名 (例如 feat/my-task)")
				if branch == "" {
					branch = "webuddy/local-" + time.Now().Format("0102-1504")
				}
				entry, wErr := svc.Worktrees.EnsureWorktree(ctx, EnsureWorktreeRequest{
					RepoPath: repoPath,
					Branch:   branch,
					Title:    branch,
				})
				if wErr != nil {
					statusMsg = "创建 Worktree 失败: " + wErr.Error()
				} else {
					refresh()
					statusMsg = "Worktree 已就绪: " + entry.Path
				}
			case "w":
				if tab == 1 && selRemote < len(remoteItems) {
					item := remoteItems[selRemote]
					res, eErr := svc.EjectAndWake(ctx, EjectWakeRequest{
						ReviewID:  item.ReviewID,
						TicketID:  item.TicketID,
						ProjectID: item.ProjectID,
						Branch:    item.Branch,
						RepoPath:  item.RepoPath,
						NoWake:    true,
					})
					if eErr != nil {
						statusMsg = "Eject 创建 Worktree 失败: " + eErr.Error()
					} else {
						refresh()
						tab = 0
						statusMsg = res.Message
					}
				} else {
					statusMsg = "按 Tab 切换到 [远端 Webuddy 队列] 后按 w 一键 Eject 到本地 Worktree"
				}
			}
		}
	}
}

func renderTUI(
	cols, rows int,
	svc *Service,
	tab, selWT, selRemote int,
	worktrees []WorktreeStatus,
	remoteItems []remoteQueueItem,
	snap RemoteSnapshot,
	lastRisk *RiskCheckResult,
	statusMsg string,
) {
	if cols < 60 {
		cols = 60
	}
	if rows < 18 {
		rows = 18
	}
	cfg := svc.Config()
	tools := svc.Tools()

	var toolBadges []string
	for _, t := range tools {
		if t.Available && (t.Kind == ToolKindTUI || t.Kind == ToolKindDesktop) {
			toolBadges = append(toolBadges, t.ID)
		}
	}

	remoteBadge := "\x1b[31m离线\x1b[0m"
	if snap.Reachable {
		if snap.AuthOK && snap.User != nil {
			remoteBadge = "\x1b[32m在线\x1b[0m (" + firstNonEmptyStr(snap.User.ChineseName, snap.User.LoginName) + ")"
		} else {
			remoteBadge = "\x1b[33m可达(未登录)\x1b[0m"
		}
	}

	var b strings.Builder
	b.WriteString("\x1b[H\x1b[2J")
	// Header
	b.WriteString(fmt.Sprintf("\x1b[1;36m Webuddy Companion \x1b[0m │ 远端: %s (%s) │ 工具: %s\r\n",
		remoteBadge, cfg.ServerURL, strings.Join(toolBadges, ", ")))
	b.WriteString(strings.Repeat("─", cols) + "\r\n")

	// Tabs
	wtTab := " [1] 本地 Worktrees (" + fmt.Sprintf("%d", len(worktrees)) + ") "
	rmTab := " [2] 远端 Webuddy 队列 (" + fmt.Sprintf("%d", len(remoteItems)) + ") "
	if tab == 0 {
		b.WriteString("\x1b[7;1m" + wtTab + "\x1b[0m  " + rmTab + "\r\n")
	} else {
		b.WriteString(wtTab + "  \x1b[7;1m" + rmTab + "\x1b[0m\r\n")
	}
	b.WriteString(strings.Repeat("─", cols) + "\r\n")

	listHeight := rows - 12
	if listHeight < 5 {
		listHeight = 5
	}

	if tab == 0 {
		if len(worktrees) == 0 {
			b.WriteString("  (暂无受管 Worktree；按 \x1b[1mn\x1b[0m 指定本地仓库创建，或按 \x1b[1mTab\x1b[0m 从远端审查/需求 Eject)\r\n")
			for i := 1; i < listHeight; i++ {
				b.WriteString("\r\n")
			}
		} else {
			for i := 0; i < listHeight; i++ {
				if i >= len(worktrees) {
					b.WriteString("\r\n")
					continue
				}
				wt := worktrees[i]
				prefix := "  "
				if i == selWT {
					prefix = "\x1b[1;36m▶ \x1b[0m"
				}
				dot := stateDot(wt.SessionState)
				dirty := "clean"
				if wt.DirtyCount > 0 {
					dirty = fmt.Sprintf("%d changed", wt.DirtyCount)
				}
				line := fmt.Sprintf("%s%s %-26s │ %-24s │ %-11s │ %s",
					prefix, dot, truncateVisual(wt.Title, 26), truncateVisual(wt.Branch, 24), dirty, truncateVisual(wt.Path, cols-75))
				b.WriteString(line + "\r\n")
			}
		}
	} else {
		if len(remoteItems) == 0 {
			b.WriteString("  (暂无远端队列或未配置 API Token；请先执行 `webuddy-companion config set --token ...`)\r\n")
			for i := 1; i < listHeight; i++ {
				b.WriteString("\r\n")
			}
		} else {
			for i := 0; i < listHeight; i++ {
				if i >= len(remoteItems) {
					b.WriteString("\r\n")
					continue
				}
				it := remoteItems[i]
				prefix := "  "
				if i == selRemote {
					prefix = "\x1b[1;36m▶ \x1b[0m"
				}
				line := fmt.Sprintf("%s[%-6s] %-34s │ %-12s │ %s",
					prefix, it.Kind, truncateVisual(it.Title, 34), truncateVisual(it.Status, 12), truncateVisual(it.Meta, cols-65))
				b.WriteString(line + "\r\n")
			}
		}
	}

	b.WriteString(strings.Repeat("─", cols) + "\r\n")
	// Detail inspector (3 lines)
	if tab == 0 && len(worktrees) > 0 && selWT < len(worktrees) {
		wt := worktrees[selWT]
		b.WriteString(fmt.Sprintf(" 详情: %s | 最新提交: %s\r\n", wt.Path, firstNonEmptyStr(wt.LastCommit, "-")))
		if lastRisk != nil {
			b.WriteString(fmt.Sprintf(" TMH预检: [%s] Tier=\x1b[1m%s\x1b[0m | %s\r\n", lastRisk.Engine, lastRisk.Tier, truncateVisual(lastRisk.Summary, cols-32)))
		} else if len(wt.ChangedFiles) > 0 {
			b.WriteString(" 改动文件: " + truncateVisual(strings.Join(wt.ChangedFiles, ", "), cols-14) + "\r\n")
		} else {
			b.WriteString(" 提示: 按 c/x/g/s 直接附着启动 TUI，或按 o(Cursor)/a(Antigravity)/v(VS Code) 唤醒桌面 IDE\r\n")
		}
	} else if tab == 1 && len(remoteItems) > 0 && selRemote < len(remoteItems) {
		it := remoteItems[selRemote]
		b.WriteString(fmt.Sprintf(" 远端项: %s (%s) | 项目: %s\r\n", it.Title, it.ID, firstNonEmptyStr(it.ProjectID, "-")))
		b.WriteString(" 操作: 按 \x1b[1mw\x1b[0m 将该远端任务 Eject 检出到本地隔离 Worktree 并打包交接上下文\r\n")
	} else {
		b.WriteString(" Control Deck WebUI: 运行 `webuddy-companion app` 打开桌面控制台\r\n\r\n")
	}

	b.WriteString(strings.Repeat("─", cols) + "\r\n")
	b.WriteString(" 热键: [↑/↓]选择 [Tab]切换面板 [c]Claude [x]Codex [g]Gemini [s]Shell [o]Cursor [a]Antigravity [v]VSCode [t]新终端 [p]TMH预检 [n]新建 [w]Eject [r]刷新 [q]退出\r\n")
	b.WriteString(" 状态: " + truncateVisual(statusMsg, cols-9))
	fmt.Print(b.String())
}

func buildRemoteQueue(snap RemoteSnapshot) []remoteQueueItem {
	var items []remoteQueueItem
	for _, r := range snap.Reviews {
		items = append(items, remoteQueueItem{
			Kind:      "REVIEW",
			ID:        r.ID,
			ProjectID: r.ProjectID,
			Title:     firstNonEmptyStr(r.Title, r.ID),
			Status:    firstNonEmptyStr(r.Verdict, r.Status),
			Meta:      firstNonEmptyStr(r.RiskTier, r.IssueID),
			ReviewID:  r.ID,
			TicketID:  firstNonEmptyStr(r.IssueID, r.ID),
			RepoPath:  r.RepoPath,
		})
	}
	for _, iss := range snap.Issues {
		if iss.Status == "done" || iss.Status == "closed" || iss.Status == "cancelled" {
			continue
		}
		items = append(items, remoteQueueItem{
			Kind:      "ISSUE",
			ID:        iss.ID,
			ProjectID: iss.ProjectID,
			Title:     fmt.Sprintf("#%d %s", iss.Number, iss.Title),
			Status:    iss.Status,
			Meta:      iss.Priority,
			TicketID:  iss.ID,
		})
	}
	for _, run := range snap.Runs {
		if run.Status != "running" && run.Status != "waiting" && run.Status != "paused" && run.Status != "failed" {
			continue
		}
		items = append(items, remoteQueueItem{
			Kind:      "RUN",
			ID:        run.ID,
			ProjectID: run.ProjectID,
			Title:     firstNonEmptyStr(run.Title, run.ID),
			Status:    run.Status,
			Meta:      run.Branch,
			TicketID:  firstNonEmptyStr(run.IssueID, run.ID),
			Branch:    run.Branch,
		})
	}
	return items
}

func stateDot(state string) string {
	switch state {
	case "working":
		return "\x1b[32m●\x1b[0m"
	case "needs_input":
		return "\x1b[33m●\x1b[0m"
	case "ready":
		return "\x1b[36m●\x1b[0m"
	default:
		return "\x1b[90m○\x1b[0m"
	}
}

func decodeKeySequence(b []byte) string {
	if len(b) == 0 {
		return ""
	}
	if b[0] == 3 {
		return "ctrl+c"
	}
	if b[0] == '\t' {
		return "tab"
	}
	if len(b) >= 3 && b[0] == 0x1b && b[1] == '[' {
		switch b[2] {
		case 'A':
			return "up"
		case 'B':
			return "down"
		case 'C':
			return "right"
		case 'D':
			return "left"
		}
	}
	r, _ := utf8.DecodeRune(b)
	return strings.ToLower(string(r))
}

func truncateVisual(s string, max int) string {
	if max <= 3 {
		return s
	}
	runes := []rune(s)
	if len(runes) <= max {
		return s
	}
	return string(runes[:max-1]) + "…"
}
