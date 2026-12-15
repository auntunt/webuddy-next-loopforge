package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"strings"
	"syscall"
	"time"

	"agentflow/internal/companion"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	cmd := "tui"
	rest := args
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		cmd = args[0]
		rest = args[1:]
	}
	if cmd == "help" || cmd == "-h" || cmd == "--help" {
		printUsage()
		return nil
	}
	if cmd == "version" || cmd == "-v" || cmd == "--version" {
		v := companion.BuildVersion
		if v == "" {
			v = "dev"
		}
		if companion.BuildCommit != "" {
			fmt.Printf("webuddy-companion %s (%s)\n", v, companion.BuildCommit)
		} else {
			fmt.Printf("webuddy-companion %s\n", v)
		}
		return nil
	}

	cfg, err := companion.LoadConfig()
	if err != nil {
		return fmt.Errorf("load config: %w", err)
	}
	svc, err := companion.NewService(cfg)
	if err != nil {
		return fmt.Errorf("init service: %w", err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	switch cmd {
	case "tui":
		return companion.RunTUI(ctx, svc)
	case "serve":
		return runServe(ctx, svc, rest, false)
	case "app":
		return runServe(ctx, svc, rest, true)
	case "wake":
		return runWake(ctx, svc, rest)
	case "eject":
		return runEject(ctx, svc, rest)
	case "open-url":
		if len(rest) == 0 {
			return fmt.Errorf("usage: webuddy-companion open-url <webuddy://...>")
		}
		res, err := companion.DispatchDeepLink(ctx, svc, rest[0], true)
		if err != nil {
			return err
		}
		printJSON(res)
		return nil
	case "worktree":
		return runWorktreeCmd(ctx, svc, rest)
	case "config":
		return runConfigCmd(svc, rest)
	case "doctor":
		return runDoctor(ctx, svc)
	case "install-protocol":
		return runInstallProtocol(rest)
	case "distill":
		return runDistillCmd(ctx, svc, rest)
	case "runner":
		return runRunnerCmd(ctx, svc)
	default:
		printUsage()
		return fmt.Errorf("unknown subcommand %q", cmd)
	}
}

func runServe(ctx context.Context, svc *companion.Service, args []string, appWindow bool) error {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	addr := fs.String("addr", svc.Config().ListenAddr, "loopback listen address")
	openBrowser := fs.Bool("open", appWindow, "open Control Deck in browser/app window")
	if err := fs.Parse(args); err != nil {
		return err
	}
	targetURL := "http://" + *addr

	// If app mode is requested and a daemon is already responding, just open the window.
	if appWindow && daemonHealthy(targetURL) {
		openAppWindow(targetURL)
		return nil
	}

	if *openBrowser {
		go func() {
			time.Sleep(350 * time.Millisecond)
			openAppWindow(targetURL)
		}()
	}
	fmt.Printf("Webuddy Companion Control Deck listening at %s\n", targetURL)
	if err := companion.Serve(ctx, svc, *addr); errors.Is(err, companion.ErrUpdateReady) {
		log.Printf("re-executing updated webuddy-companion binary")
		return reexecSelf(svc.Updater.InstalledPath())
	} else {
		return err
	}
}

func runWake(ctx context.Context, svc *companion.Service, args []string) error {
	target := ""
	flagArgs := args
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		target = args[0]
		flagArgs = args[1:]
	}
	fs := flag.NewFlagSet("wake", flag.ContinueOnError)
	tool := fs.String("tool", "", "TUI or Desktop tool (claude|codex|gemini|shell|cursor|antigravity|vscode|terminal)")
	prompt := fs.String("prompt", "", "initial prompt for TUI CLI")
	filePath := fs.String("file", "", "optional file relative to worktree")
	line := fs.Int("line", 0, "optional line number")
	inTerminal := fs.Bool("terminal", false, "pop TUI into a new native terminal window")
	if err := fs.Parse(flagArgs); err != nil {
		return err
	}
	if target == "" && fs.NArg() > 0 {
		target = fs.Arg(0)
	}
	if target == "" {
		var cwdErr error
		target, cwdErr = os.Getwd()
		if cwdErr != nil {
			return cwdErr
		}
	}
	if wt, ok := svc.Worktrees.Get(target); ok {
		target = wt.Path
	}

	chosenTool := strings.TrimSpace(*tool)
	if chosenTool == "" {
		chosenTool = companion.PreferredDefaultTUI(svc.Config(), svc.Tools())
	}

	switch strings.ToLower(chosenTool) {
	case "claude", "codex", "gemini", "opencode", "shell", "zsh", "bash":
		if *inTerminal {
			return companion.WakeTUIInNativeTerminal(ctx, chosenTool, svc.Config().DefaultTerminal, target, *prompt)
		}
		return companion.AttachTUIInteractive(ctx, chosenTool, target, *prompt, nil)
	default:
		return companion.WakeDesktop(ctx, chosenTool, target, *filePath, *line)
	}
}

func runEject(ctx context.Context, svc *companion.Service, args []string) error {
	fs := flag.NewFlagSet("eject", flag.ContinueOnError)
	reviewID := fs.String("review", "", "remote code review ID")
	spaceID := fs.String("space", "", "remote workbench space ID")
	ticketID := fs.String("ticket", "", "ticket/issue ID")
	projectID := fs.String("project", "", "project ID")
	branch := fs.String("branch", "", "branch name")
	baseBranch := fs.String("base", "", "base branch")
	repoURL := fs.String("repo", "", "repository clone URL")
	repoPath := fs.String("repo-path", "", "local repository path")
	tool := fs.String("tool", "", "tool to wake (cursor|antigravity|vscode|claude|codex|gemini|shell)")
	noWake := fs.Bool("no-wake", false, "only create/prepare worktree without waking app")
	if err := fs.Parse(args); err != nil {
		return err
	}
	res, err := svc.EjectAndWake(ctx, companion.EjectWakeRequest{
		ReviewID:   *reviewID,
		SpaceID:    *spaceID,
		TicketID:   *ticketID,
		ProjectID:  *projectID,
		Branch:     *branch,
		BaseBranch: *baseBranch,
		CloneURL:   *repoURL,
		RepoPath:   *repoPath,
		Tool:       *tool,
		NoWake:     *noWake,
	})
	if err != nil {
		return err
	}
	printJSON(res)
	return nil
}

func runWorktreeCmd(ctx context.Context, svc *companion.Service, args []string) error {
	if len(args) == 0 || args[0] == "list" {
		items := svc.Worktrees.List(ctx, svc.PTYs.List())
		printJSON(items)
		return nil
	}
	sub := args[0]
	rest := args[1:]
	switch sub {
	case "new":
		fs := flag.NewFlagSet("worktree new", flag.ContinueOnError)
		repoPath := fs.String("repo", "", "local git repo path")
		branch := fs.String("branch", "", "branch name")
		base := fs.String("base", "", "base branch")
		ticket := fs.String("ticket", "", "ticket ID")
		if err := fs.Parse(rest); err != nil {
			return err
		}
		entry, err := svc.Worktrees.EnsureWorktree(ctx, companion.EnsureWorktreeRequest{
			RepoPath:   *repoPath,
			Branch:     *branch,
			BaseBranch: *base,
			TicketID:   *ticket,
		})
		if err != nil {
			return err
		}
		printJSON(entry)
		return nil
	case "rm":
		fs := flag.NewFlagSet("worktree rm", flag.ContinueOnError)
		force := fs.Bool("force", false, "force removal")
		if err := fs.Parse(rest); err != nil {
			return err
		}
		if fs.NArg() == 0 {
			return fmt.Errorf("usage: webuddy-companion worktree rm [--force] <id-or-path>")
		}
		return svc.Worktrees.Remove(ctx, fs.Arg(0), *force)
	case "risk-check":
		target := ""
		if len(rest) > 0 {
			target = rest[0]
		} else if cwd, err := os.Getwd(); err == nil {
			target = cwd
		}
		base := ""
		if wt, ok := svc.Worktrees.Get(target); ok {
			target = wt.Path
			base = wt.BaseBranch
		}
		res, err := companion.RunRiskCheck(ctx, svc.Config(), target, base)
		if err != nil {
			return err
		}
		printJSON(res)
		return nil
	default:
		return fmt.Errorf("unknown worktree subcommand %q", sub)
	}
}

func runConfigCmd(svc *companion.Service, args []string) error {
	if len(args) == 0 || args[0] == "show" {
		printJSON(svc.Config().Redacted())
		return nil
	}
	sub := args[0]
	rest := args[1:]
	switch sub {
	case "set":
		fs := flag.NewFlagSet("config set", flag.ContinueOnError)
		serverURL := fs.String("server", "", "Webuddy server URL")
		token := fs.String("token", "", "Webuddy Bearer API token")
		wtRoot := fs.String("worktree-root", "", "worktree storage root")
		defaultTUI := fs.String("default-tui", "", "default TUI tool")
		defaultDesktop := fs.String("default-desktop", "", "default desktop IDE")
		runnerToken := fs.String("runner-token", "", "runner bootstrap token")
		tmhRoot := fs.String("tmh-root", "", "path containing webuddy_core/tmh")
		if err := fs.Parse(rest); err != nil {
			return err
		}
		cfg := svc.Config()
		if *serverURL != "" {
			cfg.ServerURL = *serverURL
		}
		if *token != "" {
			cfg.APIToken = *token
		}
		if *wtRoot != "" {
			cfg.WorktreeRoot = *wtRoot
		}
		if *defaultTUI != "" {
			cfg.DefaultTUI = *defaultTUI
		}
		if *defaultDesktop != "" {
			cfg.DefaultDesktop = *defaultDesktop
		}
		if *runnerToken != "" {
			cfg.Runner.BootstrapToken = *runnerToken
		}
		if *tmhRoot != "" {
			cfg.TMHRoot = *tmhRoot
		}
		if err := svc.UpdateConfig(cfg); err != nil {
			return err
		}
		printJSON(svc.Config().Redacted())
		return nil
	case "map-repo":
		if len(rest) < 2 {
			return fmt.Errorf("usage: webuddy-companion config map-repo <repo-id-or-name> <local-path>")
		}
		cfg := svc.Config()
		if cfg.RepoPaths == nil {
			cfg.RepoPaths = map[string]string{}
		}
		cfg.RepoPaths[rest[0]] = rest[1]
		if err := svc.UpdateConfig(cfg); err != nil {
			return err
		}
		printJSON(svc.Config().Redacted())
		return nil
	default:
		return fmt.Errorf("unknown config subcommand %q", sub)
	}
}

func runDoctor(ctx context.Context, svc *companion.Service) error {
	dCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	rep := svc.Doctor(dCtx)
	printJSON(rep)
	return nil
}

func runInstallProtocol(args []string) error {
	fs := flag.NewFlagSet("install-protocol", flag.ContinueOnError)
	binPath := fs.String("binary", "", "path to webuddy-companion binary (defaults to current executable)")
	appDir := fs.String("app-dir", "", "macOS target app directory (defaults to ~/Applications)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	installed, err := companion.InstallProtocolHandler(*binPath, *appDir)
	if err != nil {
		return err
	}
	fmt.Printf("Registered webuddy:// protocol handler at: %s\n", installed)
	return nil
}

func runRunnerCmd(ctx context.Context, svc *companion.Service) error {
	cfg := svc.Config()
	if err := svc.Runner.Start(cfg.Runner, cfg.ServerURL); err != nil {
		return err
	}
	fmt.Printf("Embedded agentflow-runner connected to %s (concurrency=%d)\n", cfg.ServerURL, cfg.Runner.Concurrency)
	<-ctx.Done()
	svc.Runner.Stop()
	return nil
}

func runDistillCmd(ctx context.Context, svc *companion.Service, args []string) error {
	fs := flag.NewFlagSet("distill", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "output full JSON distillation report")
	if err := fs.Parse(args); err != nil {
		return err
	}
	summary := companion.HarvestLocalSessions(nil)
	saved, _ := companion.LoadTasteStore()
	var remoteKB []companion.SharedKBItem
	rCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	if items, err := svc.API().ListSharedKB(rCtx, "", ""); err == nil {
		remoteKB = items
	}
	rep := companion.AnalyzeDistillation(summary, remoteKB, saved)
	if *asJSON {
		printJSON(rep)
		return nil
	}
	fmt.Printf("Webuddy 自我蒸馏体检报告 | 完整度得分: %d%%\n", rep.OverallScore)
	fmt.Printf("扫描桌面/TUI会话: Claude=%d Codex=%d Cursor=%d WorkBuddy=%d Companion=%d (共 %d 条消息)\n\n",
		rep.SessionCounts["claude"], rep.SessionCounts["codex"], rep.SessionCounts["cursor"],
		rep.SessionCounts["workbuddy"], rep.SessionCounts["companion"], rep.TotalMessages)
	for _, d := range rep.Dimensions {
		fmt.Printf("- %-18s [%3d%% | %-9s] 已蒸馏=%d 候选=%d 云端KB=%d\n",
			d.Label, d.Saturation, d.Status, d.DistilledCount, d.CandidateCount, d.RemoteKBCount)
	}
	if len(rep.BlindSpotAdvice) > 0 {
		fmt.Println("\n盲区建议:")
		for _, adv := range rep.BlindSpotAdvice {
			fmt.Println("  *", adv)
		}
	}
	return nil
}

func daemonHealthy(baseURL string) bool {
	c := &http.Client{Timeout: 800 * time.Millisecond}
	resp, err := c.Get(baseURL + "/api/health")
	if err != nil {
		return false
	}
	_ = resp.Body.Close()
	return resp.StatusCode == http.StatusOK
}

func openAppWindow(url string) {
	if runtime.GOOS == "darwin" {
		chrome := "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome"
		if _, err := os.Stat(chrome); err == nil {
			_ = exec.Command(chrome, "--app="+url).Start()
			return
		}
		_ = exec.Command("open", url).Start()
		return
	}
	if runtime.GOOS == "linux" {
		_ = exec.Command("xdg-open", url).Start()
	}
}

func printJSON(v any) {
	raw, _ := json.MarshalIndent(v, "", "  ")
	fmt.Println(string(raw))
}

func printUsage() {
	fmt.Print(`Webuddy Companion — 轻量级本地多 Worktree & TUI/Desktop 唤醒客户端

用法:
  webuddy-companion [tui]               启动 Orca 风格交互式终端工作台 (默认)
  webuddy-companion app                 启动本地 Control Deck 并以应用窗口打开
  webuddy-companion serve [--addr]      仅启动本地控制台服务端 (默认 127.0.0.1:17390)
  webuddy-companion wake <path> --tool  直接唤醒本地 TUI (claude/codex/gemini/shell) 或桌面端 (cursor/antigravity/vscode)
  webuddy-companion eject [flags]       拉取远端审查/需求上下文 -> 检出隔离 Worktree -> 自动唤醒工具
  webuddy-companion open-url <url>      解析并执行 webuddy:// 深链协议
  webuddy-companion worktree <subcmd>   管理 Worktree (list | new | rm | risk-check)
  webuddy-companion config <subcmd>     查看或配置远端地址、Token 与仓库映射 (show | set | map-repo)
  webuddy-companion doctor              诊断远端连通性、本地 TUI/IDE 工具、TMH 与协议注册状态
  webuddy-companion distill [--json]    扫描 Claude/Codex/Cursor/WorkBuddy 会话并生成自我蒸馏覆盖图谱
  webuddy-companion install-protocol    注册系统 webuddy:// 协议处理器 (macOS .app / Linux .desktop)
  webuddy-companion runner              以后台模式启动内嵌 agentflow-runner
  webuddy-companion version             查看当前版本与构建提交
`)
}
