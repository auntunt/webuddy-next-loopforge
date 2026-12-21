package companion

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
)

// ToolKind categorizes local wakeable developer tools.
type ToolKind string

const (
	ToolKindTUI      ToolKind = "tui"
	ToolKindDesktop  ToolKind = "desktop"
	ToolKindTerminal ToolKind = "terminal"
)

// ToolInfo describes an auto-discovered local CLI or desktop application.
type ToolInfo struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Kind        ToolKind `json:"kind"`
	Available   bool     `json:"available"`
	Path        string   `json:"path,omitempty"`
	Hint        string   `json:"hint,omitempty"`
	ActiveModel string   `json:"activeModel,omitempty"`
	Proxied     bool     `json:"proxied,omitempty"`
}

func cleanRoutedModelName(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if i := strings.IndexAny(s, "[@"); i > 0 {
		s = s[:i]
	}
	if i := strings.LastIndex(s, "/"); i >= 0 && i+1 < len(s) {
		s = s[i+1:]
	}
	return strings.TrimSpace(s)
}

func isLocalOrCustomProxyURL(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Hostname() == "" {
		return false
	}
	host := strings.ToLower(u.Hostname())
	return host == "127.0.0.1" || host == "localhost" || host == "::1" || !strings.HasSuffix(host, "anthropic.com")
}

func detectActiveModel(id string) (string, bool) {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return "", false
	}
	switch id {
	case "claude":
		cfgDir := strings.TrimSpace(os.Getenv("CLAUDE_CONFIG_DIR"))
		if cfgDir == "" {
			cfgDir = filepath.Join(home, ".claude")
		}
		raw, err := os.ReadFile(filepath.Join(cfgDir, "settings.json"))
		if err != nil {
			return "", false
		}
		var doc struct {
			Model string            `json:"model"`
			Env   map[string]string `json:"env"`
		}
		if err := json.Unmarshal(raw, &doc); err != nil {
			return "", false
		}
		baseURL := strings.TrimSpace(doc.Env["ANTHROPIC_BASE_URL"])
		if baseURL == "" {
			baseURL = strings.TrimSpace(os.Getenv("ANTHROPIC_BASE_URL"))
		}
		proxied := isLocalOrCustomProxyURL(baseURL)
		for _, candidate := range []string{
			doc.Model,
			doc.Env["ANTHROPIC_MODEL"],
			doc.Env["ANTHROPIC_DEFAULT_OPUS_MODEL"],
			doc.Env["ANTHROPIC_DEFAULT_SONNET_MODEL"],
		} {
			if m := cleanRoutedModelName(candidate); m != "" {
				return m, proxied
			}
		}
		return "", proxied
	case "codex":
		cfgDir := strings.TrimSpace(os.Getenv("CODEX_HOME"))
		if cfgDir == "" {
			cfgDir = filepath.Join(home, ".codex")
		}
		raw, err := os.ReadFile(filepath.Join(cfgDir, "config.toml"))
		if err != nil {
			return "", false
		}
		var model string
		var proxied bool
		for _, line := range strings.Split(string(raw), "\n") {
			trimmed := strings.TrimSpace(line)
			if trimmed == "" || strings.HasPrefix(trimmed, "#") {
				continue
			}
			if strings.HasPrefix(trimmed, "[") {
				break
			}
			k, v, ok := strings.Cut(trimmed, "=")
			if !ok {
				continue
			}
			key := strings.TrimSpace(k)
			val := strings.Trim(strings.TrimSpace(v), `"'`)
			switch key {
			case "model":
				model = cleanRoutedModelName(val)
			case "model_provider":
				if val != "" && !strings.EqualFold(val, "openai") {
					proxied = true
				}
			}
		}
		return model, proxied
	case "kimi":
		for _, rel := range []string{".kimi/config.toml", ".kimi-code/config.toml"} {
			raw, err := os.ReadFile(filepath.Join(home, rel))
			if err != nil {
				continue
			}
			for _, line := range strings.Split(string(raw), "\n") {
				trimmed := strings.TrimSpace(line)
				if trimmed == "" || strings.HasPrefix(trimmed, "#") {
					continue
				}
				if strings.HasPrefix(trimmed, "[") {
					break
				}
				k, v, ok := strings.Cut(trimmed, "=")
				if !ok {
					continue
				}
				key := strings.TrimSpace(k)
				val := strings.Trim(strings.TrimSpace(v), `"'`)
				if key == "default_model" || key == "model" {
					if m := cleanRoutedModelName(val); m != "" {
						return m, false
					}
				}
			}
		}
		return "", false
	}
	return "", false
}

// DiscoverTools probes installed TUI CLIs, Desktop IDEs, and Terminal apps.
func DiscoverTools() []ToolInfo {
	shellBin := strings.TrimSpace(os.Getenv("SHELL"))
	if shellBin == "" {
		if runtime.GOOS == "windows" {
			shellBin = "powershell"
		} else {
			shellBin = "/bin/zsh"
		}
	}

	tools := []ToolInfo{
		probeCLI("claude", "Claude Code", ToolKindTUI, "claude"),
		probeCLI("codex", "Codex CLI", ToolKindTUI, "codex"),
		probeCLIAny("kimi", "Kimi Code", ToolKindTUI, "kimi", "kimi-code"),
		probeCLI("gemini", "Gemini CLI", ToolKindTUI, "gemini"),
		probeCLIAny("cursor-agent", "Cursor CLI", ToolKindTUI, "cursor-agent", "agent"),
		probeCLI("opencode", "OpenCode", ToolKindTUI, "opencode"),
		{
			ID:        "shell",
			Name:      "Shell (" + filepath.Base(shellBin) + ")",
			Kind:      ToolKindTUI,
			Available: true,
			Path:      shellBin,
			Hint:      "Interactive local shell inside worktree",
		},
		probeAppOrCLI("cursor", "Cursor", ToolKindDesktop, "cursor", []string{"/Applications/Cursor.app", "~/Applications/Cursor.app"}),
		probeAppOrCLI("antigravity", "Antigravity", ToolKindDesktop, "antigravity", []string{"/Applications/Antigravity.app", "~/Applications/Antigravity.app"}),
		probeAppOrCLI("vscode", "VS Code", ToolKindDesktop, "code", []string{"/Applications/Visual Studio Code.app", "~/Applications/Visual Studio Code.app"}),
		probeAppOrCLI("crommacode", "CrommaCode", ToolKindDesktop, "crommacode", []string{"/Applications/CrommaCode.app", "~/Applications/CrommaCode.app"}),
		probeFinder(),
		probeAppOrCLI("iterm", "iTerm2", ToolKindTerminal, "", []string{"/Applications/iTerm.app", "~/Applications/iTerm.app"}),
		probeAppOrCLI("ghostty", "Ghostty", ToolKindTerminal, "ghostty", []string{"/Applications/Ghostty.app", "~/Applications/Ghostty.app"}),
		probeAppOrCLI("warp", "Warp", ToolKindTerminal, "", []string{"/Applications/Warp.app", "~/Applications/Warp.app"}),
		probeDefaultTerminal(),
	}
	for i := range tools {
		if m, proxied := detectActiveModel(tools[i].ID); m != "" || proxied {
			tools[i].ActiveModel = m
			tools[i].Proxied = proxied
		}
	}
	return tools
}

// PreferredDefaultTUI chooses the first available configured or known TUI CLI.
func PreferredDefaultTUI(cfg Config, tools []ToolInfo) string {
	avail := map[string]bool{}
	for _, t := range tools {
		if t.Available && t.Kind == ToolKindTUI {
			avail[t.ID] = true
		}
	}
	if cfg.DefaultTUI != "" && avail[cfg.DefaultTUI] {
		return cfg.DefaultTUI
	}
	for _, id := range []string{"claude", "codex", "kimi", "gemini", "cursor-agent", "opencode", "shell"} {
		if avail[id] {
			return id
		}
	}
	return "shell"
}

// PreferredDefaultDesktop chooses the first available Desktop IDE.
func PreferredDefaultDesktop(cfg Config, tools []ToolInfo) string {
	avail := map[string]bool{}
	for _, t := range tools {
		if t.Available && (t.Kind == ToolKindDesktop || t.Kind == ToolKindTerminal) {
			avail[t.ID] = true
		}
	}
	if cfg.DefaultDesktop != "" && avail[cfg.DefaultDesktop] {
		return cfg.DefaultDesktop
	}
	for _, id := range []string{"cursor", "antigravity", "vscode", "crommacode", "terminal", "finder"} {
		if avail[id] {
			return id
		}
	}
	return "finder"
}

type TUICommandOptions struct {
	ApproveForMe bool
	Images       []string
}

func isCollabImage(path string) bool {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".png", ".jpg", ".jpeg", ".webp", ".gif":
		return true
	}
	return false
}

func discoverCollabImages(worktree string) []string {
	dir := worktree
	for _, part := range []string{".webuddy", "sources"} {
		dir = filepath.Join(dir, part)
		if info, err := os.Lstat(dir); err != nil || !info.IsDir() {
			return nil
		}
	}
	files, _ := os.ReadDir(dir)
	var images []string
	for _, file := range files {
		if file.Type().IsRegular() && isCollabImage(file.Name()) {
			images = append(images, filepath.Join(".webuddy", "sources", file.Name()))
			if len(images) == 4 {
				break
			}
		}
	}
	return images
}

// BuildTUICommand resolves binary path and argv safely for a TUI CLI.
func BuildTUICommand(toolID, worktreePath, prompt string) (string, []string, error) {
	return BuildTUICommandWithOptions(toolID, worktreePath, prompt, TUICommandOptions{})
}

func BuildTUICommandWithOptions(toolID, worktreePath, prompt string, opts TUICommandOptions) (string, []string, error) {
	id := strings.ToLower(strings.TrimSpace(toolID))
	if id == "" {
		id = "shell"
	}
	prompt = strings.TrimSpace(prompt)
	switch id {
	case "claude":
		bin := findBinary("claude")
		if bin == "" {
			return "", nil, errors.New("claude CLI not found")
		}
		if prompt != "" {
			return bin, []string{prompt}, nil
		}
		return bin, nil, nil
	case "codex":
		bin := findBinary("codex")
		if bin == "" {
			return "", nil, errors.New("codex CLI not found")
		}
		var args []string
		if opts.ApproveForMe {
			args = append(args, "--approve-for-me")
		}
		count := 0
		for _, image := range opts.Images {
			if !isCollabImage(image) {
				continue
			}
			if !filepath.IsAbs(image) {
				image = filepath.Join(worktreePath, image)
			}
			path, err := filepath.Abs(image)
			if err != nil {
				continue
			}
			if info, err := os.Lstat(path); err == nil && info.Mode().IsRegular() {
				args = append(args, "-i", path)
				count++
				if count == 8 {
					break
				}
			}
		}
		if prompt != "" {
			if strings.HasPrefix(prompt, "-") {
				args = append(args, "--")
			}
			args = append(args, prompt)
		}
		return bin, args, nil
	case "gemini":
		bin := findBinary("gemini")
		if bin == "" {
			return "", nil, errors.New("gemini CLI not found")
		}
		if prompt != "" {
			return bin, []string{"-i", prompt}, nil
		}
		return bin, nil, nil
	case "opencode":
		bin := findBinary("opencode")
		if bin == "" {
			return "", nil, errors.New("opencode CLI not found")
		}
		if prompt != "" {
			return bin, []string{"--prompt", prompt}, nil
		}
		return bin, nil, nil
	case "kimi", "kimi-code":
		bin := findBinary("kimi")
		if bin == "" {
			return "", nil, errors.New("kimi CLI not found")
		}
		if prompt != "" {
			return bin, []string{"--prompt", prompt}, nil
		}
		return bin, nil, nil
	case "cursor-agent":
		bin := findBinary("cursor-agent")
		if bin == "" {
			bin = findBinary("agent")
		}
		if bin == "" {
			return "", nil, errors.New("cursor-agent CLI not found")
		}
		if prompt != "" {
			return bin, []string{prompt}, nil
		}
		return bin, nil, nil
	case "shell", "zsh", "bash", "powershell", "pwsh", "cmd":
		bin, args := resolveShellCommand(runtime.GOOS, id)
		return bin, args, nil
	default:
		return "", nil, fmt.Errorf("unknown TUI tool %q", toolID)
	}
}

func resolveShellCommand(goos, toolID string) (string, []string) {
	id := strings.ToLower(strings.TrimSpace(toolID))
	if goos == "windows" {
		comspec := strings.TrimSpace(os.Getenv("COMSPEC"))
		if comspec == "" {
			comspec = `C:\Windows\System32\cmd.exe`
		}
		switch id {
		case "cmd":
			return comspec, nil
		case "bash":
			if b := findBinary("bash"); b != "" {
				return b, []string{"-l"}
			}
		case "pwsh":
			if b := findBinary("pwsh"); b != "" {
				return b, []string{"-NoLogo"}
			}
		}
		if b := findBinary("pwsh"); b != "" {
			return b, []string{"-NoLogo"}
		}
		if b := findBinary("powershell"); b != "" {
			return b, []string{"-NoLogo"}
		}
		if p, err := exec.LookPath("powershell.exe"); err == nil && p != "" {
			return p, []string{"-NoLogo"}
		}
		return comspec, nil
	}
	sh := strings.TrimSpace(os.Getenv("SHELL"))
	if sh == "" {
		sh = "/bin/zsh"
	}
	return sh, []string{"-l"}
}

// WakeDesktop opens a local Desktop IDE or Terminal directly onto worktreePath (and optional file:line).
func WakeDesktop(ctx context.Context, appID, worktreePath, filePath string, line int) error {
	worktreePath = strings.TrimSpace(worktreePath)
	if worktreePath == "" {
		return errors.New("worktree path is required")
	}
	id := strings.ToLower(strings.TrimSpace(appID))
	if id == "" {
		id = "cursor"
	}

	targetFile := resolveTargetFile(worktreePath, filePath)
	switch id {
	case "cursor", "vscode", "code":
		cliName := "cursor"
		appName := "Cursor"
		if id == "vscode" || id == "code" {
			cliName = "code"
			appName = "Visual Studio Code"
		}
		if bin := findBinary(cliName); bin != "" {
			args := []string{worktreePath}
			if targetFile != "" {
				gotoArg := targetFile
				if line > 0 {
					gotoArg += ":" + strconv.Itoa(line)
				}
				args = append(args, "--goto", gotoArg)
			}
			cmd := exec.CommandContext(ctx, bin, args...)
			cmd.Dir = worktreePath
			if err := cmd.Start(); err == nil {
				go func() { _ = cmd.Wait() }()
				return nil
			}
		}
		if runtime.GOOS == "darwin" {
			return runOpenApp(ctx, appName, worktreePath)
		}
		return fmt.Errorf("%s CLI not found", cliName)
	case "antigravity", "crommacode":
		appName := "Antigravity"
		cliName := "antigravity"
		if id == "crommacode" {
			appName = "CrommaCode"
			cliName = "crommacode"
		}
		if bin := findBinary(cliName); bin != "" {
			cmd := exec.CommandContext(ctx, bin, worktreePath)
			cmd.Dir = worktreePath
			if err := cmd.Start(); err == nil {
				go func() { _ = cmd.Wait() }()
				return nil
			}
		}
		if runtime.GOOS == "darwin" {
			return runOpenApp(ctx, appName, worktreePath)
		}
		return fmt.Errorf("%s not found", appName)
	case "finder":
		if runtime.GOOS == "darwin" {
			return exec.CommandContext(ctx, "open", worktreePath).Run()
		}
		if runtime.GOOS == "windows" {
			return startDetached("explorer.exe", filepath.FromSlash(worktreePath))
		}
		if runtime.GOOS == "linux" {
			return exec.CommandContext(ctx, "xdg-open", worktreePath).Run()
		}
		return errors.New("file manager is only supported on macOS/Windows/Linux")
	case "terminal", "iterm", "ghostty", "warp", "wt", "powershell":
		return WakeTUIInNativeTerminal(ctx, "shell", id, worktreePath, "")
	default:
		return fmt.Errorf("unsupported desktop app %q", appID)
	}
}

// WakeTUIInNativeTerminal opens a new native terminal window running the chosen TUI CLI in worktreePath.
func WakeTUIInNativeTerminal(ctx context.Context, toolID, terminalApp, worktreePath, prompt string) error {
	bin, args, err := BuildTUICommand(toolID, worktreePath, prompt)
	if err != nil {
		return err
	}
	if runtime.GOOS == "windows" {
		return wakeTUIInWindowsTerminal(toolID, terminalApp, worktreePath, bin, args, prompt)
	}
	if runtime.GOOS != "darwin" {
		return fmt.Errorf("native terminal pop-out is currently implemented for macOS and Windows (CLI ready: %s %v)", bin, args)
	}

	term := strings.ToLower(strings.TrimSpace(terminalApp))
	if term == "" {
		if appExists("/Applications/iTerm.app") {
			term = "iterm"
		} else {
			term = "terminal"
		}
	}

	// Build shell line with single-quoted arguments.
	parts := []string{"cd " + shellQuote(worktreePath)}
	if strings.TrimSpace(toolID) != "shell" || prompt != "" {
		cmdParts := make([]string, 0, 1+len(args))
		cmdParts = append(cmdParts, shellQuote(bin))
		for _, a := range args {
			cmdParts = append(cmdParts, shellQuote(a))
		}
		parts = append(parts, strings.Join(cmdParts, " "))
	}
	fullCmd := strings.Join(parts, " && ")

	switch term {
	case "iterm":
		script := fmt.Sprintf(`tell application "iTerm"
	activate
	if (count of windows) = 0 then
		create window with default profile
	else
		tell current window to create tab with default profile
	end if
	tell current session of current window
		write text %s
	end tell
end tell`, appleScriptString(fullCmd))
		return exec.CommandContext(ctx, "osascript", "-e", script).Run()
	case "ghostty":
		if binGhostty := findBinary("ghostty"); binGhostty != "" {
			return startDetached(binGhostty, "--working-directory="+worktreePath, "-e", bin)
		}
		return runOpenApp(ctx, "Ghostty", worktreePath)
	case "warp":
		return runOpenApp(ctx, "Warp", worktreePath)
	default:
		script := fmt.Sprintf(`tell application "Terminal"
	activate
	do script %s
end tell`, appleScriptString(fullCmd))
		return exec.CommandContext(ctx, "osascript", "-e", script).Run()
	}
}

// AttachTUIInteractive runs a TUI CLI attached to the current process stdio until exit.
func AttachTUIInteractive(ctx context.Context, toolID, worktreePath, prompt string, extraEnv []string) error {
	bin, args, err := BuildTUICommand(toolID, worktreePath, prompt)
	if err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Dir = worktreePath
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if len(extraEnv) > 0 {
		cmd.Env = append(os.Environ(), extraEnv...)
	}
	return cmd.Run()
}

func runOpenApp(ctx context.Context, appName, path string) error {
	out, err := exec.CommandContext(ctx, "open", "-a", appName, path).CombinedOutput()
	if err != nil {
		return fmt.Errorf("open -a %s: %v (%s)", appName, err, strings.TrimSpace(string(out)))
	}
	return nil
}

func probeCLI(id, name string, kind ToolKind, binName string) ToolInfo {
	return probeCLIAny(id, name, kind, binName)
}

func probeCLIAny(id, name string, kind ToolKind, binNames ...string) ToolInfo {
	for _, binName := range binNames {
		if p := findBinary(binName); p != "" {
			return ToolInfo{
				ID:        id,
				Name:      name,
				Kind:      kind,
				Available: true,
				Path:      p,
			}
		}
	}
	return ToolInfo{
		ID:        id,
		Name:      name,
		Kind:      kind,
		Available: false,
	}
}

func probeAppOrCLI(id, name string, kind ToolKind, binName string, appPaths []string) ToolInfo {
	if binName != "" {
		if p := findBinary(binName); p != "" {
			return ToolInfo{ID: id, Name: name, Kind: kind, Available: true, Path: p}
		}
	}
	if runtime.GOOS == "darwin" {
		for _, p := range appPaths {
			ep := expandHome(p)
			if appExists(ep) {
				return ToolInfo{ID: id, Name: name, Kind: kind, Available: true, Path: ep}
			}
		}
	}
	return ToolInfo{ID: id, Name: name, Kind: kind, Available: false}
}

func probeDefaultTerminal() ToolInfo {
	if runtime.GOOS == "windows" {
		if wt := findBinary("wt"); wt != "" {
			return ToolInfo{ID: "terminal", Name: "Windows Terminal", Kind: ToolKindTerminal, Available: true, Path: wt}
		}
		if pwsh := findBinary("pwsh"); pwsh != "" {
			return ToolInfo{ID: "terminal", Name: "PowerShell 7", Kind: ToolKindTerminal, Available: true, Path: pwsh}
		}
		ps := findBinary("powershell")
		return ToolInfo{ID: "terminal", Name: "Windows PowerShell", Kind: ToolKindTerminal, Available: ps != "", Path: ps}
	}
	return probeAppOrCLI("terminal", "macOS Terminal", ToolKindTerminal, "", []string{"/System/Applications/Utilities/Terminal.app", "/Applications/Utilities/Terminal.app"})
}

func probeFinder() ToolInfo {
	if runtime.GOOS == "darwin" {
		return ToolInfo{ID: "finder", Name: "Finder", Kind: ToolKindDesktop, Available: true, Path: "/usr/bin/open"}
	}
	if runtime.GOOS == "windows" {
		p := findBinary("explorer")
		if p == "" {
			p = `C:\Windows\explorer.exe`
		}
		return ToolInfo{ID: "finder", Name: "File Explorer", Kind: ToolKindDesktop, Available: true, Path: p}
	}
	p := findBinary("xdg-open")
	return ToolInfo{ID: "finder", Name: "File Manager", Kind: ToolKindDesktop, Available: p != "", Path: p}
}

func psQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "''") + "'"
}

// buildWindowsTerminalLaunch builds the executable + argument vector to open
// a native Windows Terminal (wt.exe) or PowerShell window inside worktreePath.
func buildWindowsTerminalLaunch(wtBin, shellBin, toolID, worktreePath, bin string, args []string, prompt string) (string, []string) {
	if shellBin == "" {
		shellBin = "powershell.exe"
	}
	psParts := []string{"Set-Location -LiteralPath " + psQuote(worktreePath)}
	if strings.TrimSpace(toolID) != "shell" || strings.TrimSpace(prompt) != "" {
		inv := "& " + psQuote(bin)
		for _, a := range args {
			inv += " " + psQuote(a)
		}
		psParts = append(psParts, inv)
	}
	psCmd := strings.Join(psParts, "; ")
	if strings.TrimSpace(wtBin) != "" {
		return wtBin, []string{"-d", worktreePath, shellBin, "-NoExit", "-Command", psCmd}
	}
	return shellBin, []string{"-NoExit", "-Command", psCmd}
}

func wakeTUIInWindowsTerminal(toolID, terminalApp, worktreePath, bin string, args []string, prompt string) error {
	term := strings.ToLower(strings.TrimSpace(terminalApp))
	wtBin := ""
	if term == "" || term == "terminal" || term == "wt" {
		wtBin = findBinary("wt")
	}
	shellBin := findBinary("pwsh")
	if shellBin == "" {
		shellBin = findBinary("powershell")
	}
	exe, launchArgs := buildWindowsTerminalLaunch(wtBin, shellBin, toolID, worktreePath, bin, args, prompt)
	cmd := exec.Command(exe, launchArgs...)
	cmd.Dir = worktreePath
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("launch Windows terminal (%s): %w", exe, err)
	}
	go cmd.Wait()
	return nil
}

func windowsBinaryCandidates(name, appData, localAppData, userProfile, programFiles string) []string {
	exts := []string{""}
	lower := strings.ToLower(name)
	if !strings.HasSuffix(lower, ".exe") && !strings.HasSuffix(lower, ".cmd") && !strings.HasSuffix(lower, ".bat") {
		exts = []string{".exe", ".cmd", ".bat", ""}
	}
	var dirs []string
	addDir := func(parts ...string) {
		if len(parts) == 0 || strings.TrimSpace(parts[0]) == "" {
			return
		}
		dirs = append(dirs, filepath.Join(parts...))
	}
	addDir(appData, "npm")
	addDir(localAppData, "Programs", "cursor", "resources", "app", "bin")
	addDir(localAppData, "Programs", "Microsoft VS Code", "bin")
	addDir(localAppData, "Microsoft", "WindowsApps")
	addDir(userProfile, ".local", "bin")
	addDir(userProfile, ".bun", "bin")
	addDir(userProfile, ".cargo", "bin")
	addDir(userProfile, ".kimi-code", "bin")
	addDir(userProfile, "scoop", "shims")
	addDir(programFiles, "nodejs")
	addDir(programFiles, "Git", "cmd")
	out := make([]string, 0, len(dirs)*len(exts))
	for _, d := range dirs {
		for _, ext := range exts {
			out = append(out, filepath.Join(d, name+ext))
		}
	}
	return out
}

func findBinary(name string) string {
	if p, err := exec.LookPath(name); err == nil {
		return p
	}
	if runtime.GOOS == "windows" {
		for _, ext := range []string{".exe", ".cmd", ".bat"} {
			if !strings.HasSuffix(strings.ToLower(name), ext) {
				if p, err := exec.LookPath(name + ext); err == nil {
					return p
				}
			}
		}
		candidates := windowsBinaryCandidates(
			name,
			os.Getenv("APPDATA"),
			os.Getenv("LOCALAPPDATA"),
			os.Getenv("USERPROFILE"),
			os.Getenv("ProgramFiles"),
		)
		for _, c := range candidates {
			if info, err := os.Stat(c); err == nil && !info.IsDir() {
				return c
			}
		}
		return ""
	}
	candidates := []string{
		filepath.Join("/opt/homebrew/bin", name),
		filepath.Join("/usr/local/bin", name),
		expandHome(filepath.Join("~/.local/bin", name)),
		expandHome(filepath.Join("~/.kimi-code/bin", name)),
		expandHome(filepath.Join("~/.bun/bin", name)),
		expandHome(filepath.Join("~/.npm-global/bin", name)),
	}
	if nvmMatches, err := filepath.Glob(expandHome("~/.nvm/versions/node/*/bin/" + name)); err == nil && len(nvmMatches) > 0 {
		sort.Strings(nvmMatches)
		// Prefer newest version lexicographically.
		candidates = append(candidates, nvmMatches[len(nvmMatches)-1])
	}
	for _, c := range candidates {
		if info, err := os.Stat(c); err == nil && !info.IsDir() {
			return c
		}
	}
	return ""
}

func appExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func resolveTargetFile(worktreePath, filePath string) string {
	filePath = strings.TrimSpace(filePath)
	if filePath == "" {
		return ""
	}
	if filepath.IsAbs(filePath) {
		return filePath
	}
	return filepath.Join(worktreePath, filePath)
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'"'"'`) + "'"
}

func appleScriptString(s string) string {
	replacer := strings.NewReplacer(`\`, `\\`, `"`, `\"`)
	return `"` + replacer.Replace(s) + `"`
}

func startDetached(name string, args ...string) error {
	cmd := exec.Command(name, args...)
	detachProcess(cmd)
	if err := cmd.Start(); err != nil {
		return err
	}
	go cmd.Wait()
	return nil
}
