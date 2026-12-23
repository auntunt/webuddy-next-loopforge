package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	wailsruntime "github.com/wailsapp/wails/v2/pkg/runtime"
)

// App bridges the native Wails desktop window with the supervised webuddy-companion daemon.
type App struct {
	mu               sync.Mutex
	bridgeInitMu     sync.Mutex
	ctx              context.Context
	bridgeURL        string
	daemonCmd        *exec.Cmd
	ownsDaemon       bool
	forceStopOnQuit  bool
	pendingDeepLink  string
	frontendReady    bool
	pendingDeepLinks []map[string]any
}

// SetPendingDeepLink records a webuddy:// URL supplied on process launch (e.g. Windows protocol open).
func (a *App) SetPendingDeepLink(rawURL string) {
	a.mu.Lock()
	a.pendingDeepLink = strings.TrimSpace(rawURL)
	a.mu.Unlock()
}

// NewApp creates an unstarted Desktop App bridge.
func NewApp() *App {
	return &App{}
}

func safeLogInfof(ctx context.Context, format string, args ...any) {
	if ctx != nil && ctx.Value("logger") != nil {
		wailsruntime.LogInfof(ctx, format, args...)
	}
}

func safeLogErrorf(ctx context.Context, format string, args ...any) {
	if ctx != nil && ctx.Value("logger") != nil {
		wailsruntime.LogErrorf(ctx, format, args...)
	}
}

func (a *App) startup(ctx context.Context) {
	a.mu.Lock()
	a.ctx = ctx
	pending := a.pendingDeepLink
	a.pendingDeepLink = ""
	a.mu.Unlock()

	if err := a.ensureBridge(); err != nil {
		safeLogErrorf(ctx, "companion bridge init error: %v", err)
		return
	}
	if pending != "" {
		go func() {
			_ = a.HandleDeepLink(pending)
		}()
	}
}

// ConsumePendingDeepLinks marks the desktop UI as ready to handle deep links and drains
// any cold-start webuddy:// events that arrived before frontend listeners mounted.
func (a *App) ConsumePendingDeepLinks() []map[string]any {
	a.mu.Lock()
	a.frontendReady = true
	queued := a.pendingDeepLinks
	a.pendingDeepLinks = nil
	a.mu.Unlock()
	if queued == nil {
		return []map[string]any{}
	}
	return queued
}

func (a *App) deliverDeepLinkEvent(payload map[string]any) {
	if payload == nil {
		return
	}
	sanitized := sanitizeDeepLinkPayload(payload)
	a.mu.Lock()
	ready := a.frontendReady
	ctx := a.ctx
	if !ready || ctx == nil || ctx.Value("frontend") == nil {
		a.pendingDeepLinks = append(a.pendingDeepLinks, sanitized)
		a.mu.Unlock()
		return
	}
	a.mu.Unlock()
	wailsruntime.EventsEmit(ctx, "companion:deeplink", sanitized)
}

func sanitizeDeepLinkPayload(in map[string]any) map[string]any {
	out := make(map[string]any, len(in))
	for k, v := range in {
		switch strings.ToLower(strings.TrimSpace(k)) {
		case "code", "paircode", "invitecode", "token", "apitoken", "sessiontoken", "password", "secret":
			// Never forward raw secrets/codes in UI event payloads.
			if strings.EqualFold(k, "code") {
				// Preserve machine-readable error code values (e.g. invite_expired) while blocking raw WB-/WBP- codes.
				if s, ok := v.(string); ok {
					upper := strings.ToUpper(strings.TrimSpace(s))
					if !strings.HasPrefix(upper, "WB-") && !strings.HasPrefix(upper, "WBP-") {
						out[k] = s
					}
				}
			}
			continue
		default:
			out[k] = v
		}
	}
	return out
}

func parseSafeDeepLinkHint(rawURL string) (action, topicID, projectID, serverURL string) {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || !strings.EqualFold(u.Scheme, "webuddy") {
		return "", "", "", ""
	}
	action = strings.ToLower(strings.TrimSpace(u.Host))
	pathRest := strings.Trim(strings.TrimSpace(u.Path), "/")
	if action == "" && pathRest != "" {
		if head, tail, ok := strings.Cut(pathRest, "/"); ok {
			action = strings.ToLower(strings.TrimSpace(head))
			pathRest = strings.TrimSpace(tail)
		} else {
			action = strings.ToLower(pathRest)
			pathRest = ""
		}
	}
	switch action {
	case "locate":
		action = "topic"
	case "join":
		action = "pair"
	}
	q := u.Query()
	topicID = strings.TrimSpace(q.Get("topicId"))
	if topicID == "" {
		topicID = strings.TrimSpace(q.Get("topic"))
	}
	if action == "topic" && topicID == "" && pathRest != "" && !strings.Contains(pathRest, "/") {
		topicID = pathRest
	}
	projectID = strings.TrimSpace(q.Get("projectId"))
	serverURL = strings.TrimRight(strings.TrimSpace(q.Get("server")), "/")
	if serverURL == "" {
		serverURL = strings.TrimRight(strings.TrimSpace(q.Get("serverUrl")), "/")
	}
	return action, topicID, projectID, serverURL
}

// BridgeStatus describes the local Companion connection, daemon ownership, and task counts.
type BridgeStatus struct {
	BridgeURL        string `json:"bridgeUrl"`
	Platform         string `json:"platform,omitempty"`
	OwnsDaemon       bool   `json:"ownsDaemon"`
	CanStopDaemon    bool   `json:"canStopDaemon"`
	DaemonMode       string `json:"daemonMode"` // "owned" | "reused" | "disconnected"
	ActiveLoops      int    `json:"activeLoops"`
	WaitingLoops     int    `json:"waitingLoops"`
	NeedsSyncPoll    bool   `json:"needsSyncPoll"`
	PendingSyncCount int    `json:"pendingSyncCount"`
	HealthReachable  bool   `json:"healthReachable"`
	Reason           string `json:"reason,omitempty"`
}

// QuitResult reports whether the requested exit could stop the backend daemon and whether the window will quit.
type QuitResult struct {
	WillQuit      bool   `json:"willQuit"`
	CanStopDaemon bool   `json:"canStopDaemon"`
	DaemonStopped bool   `json:"daemonStopped"`
	Status        string `json:"status"` // "stopped_daemon" | "window_only_reused" | "cannot_stop_reused" | "window_only" | "stop_failed"
	Message       string `json:"message"`
}

type healthSnapshot struct {
	Service          string `json:"service"`
	ActiveLoops      int    `json:"activeLoops"`
	WaitingLoops     int    `json:"waitingLoops"`
	NeedsSyncPoll    bool   `json:"needsSyncPoll"`
	PendingSyncCount int    `json:"pendingSyncCount"`
}

// QuitAndStopDaemon explicitly quits the desktop app and stops an owned companion daemon.
// A window attached to a pre-existing independent daemon will still never stop it.
func (a *App) QuitAndStopDaemon() {
	a.mu.Lock()
	a.forceStopOnQuit = true
	ctx := a.ctx
	a.mu.Unlock()
	if ctx != nil && ctx.Value("frontend") != nil {
		wailsruntime.Quit(ctx)
	}
}

// GetBridgeStatus returns authoritative daemon ownership and health state for the UI.
func (a *App) GetBridgeStatus() BridgeStatus {
	a.mu.Lock()
	bridge := a.bridgeURL
	a.mu.Unlock()
	if bridge == "" {
		_ = a.ensureBridge()
	}

	a.mu.Lock()
	bridge = a.bridgeURL
	owns := a.ownsDaemon
	cmd := a.daemonCmd
	a.mu.Unlock()

	canStop := owns && cmd != nil && cmd.Process != nil && cmd.ProcessState == nil
	mode := "disconnected"
	if canStop {
		mode = "owned"
	} else if bridge != "" {
		mode = "reused"
	}

	st := BridgeStatus{
		BridgeURL:     bridge,
		Platform:      runtime.GOOS,
		OwnsDaemon:    owns,
		CanStopDaemon: canStop,
		DaemonMode:    mode,
	}
	if !canStop && bridge != "" {
		st.Reason = "当前窗口复用已有本地后台，无法直接停止该进程"
	}
	if bridge != "" {
		snap, err := fetchHealthSnapshot(bridge, 800*time.Millisecond)
		if err != nil {
			st.HealthReachable = false
			st.ActiveLoops = 0
			st.WaitingLoops = 0
			st.NeedsSyncPoll = false
			st.PendingSyncCount = 0
			if st.Reason == "" {
				st.Reason = err.Error()
			}
		} else {
			st.HealthReachable = true
			st.ActiveLoops = snap.ActiveLoops
			st.WaitingLoops = snap.WaitingLoops
			st.NeedsSyncPoll = snap.NeedsSyncPoll
			st.PendingSyncCount = snap.PendingSyncCount
		}
	}
	return st
}

// RequestQuit performs a verified desktop quit, optionally stopping only a daemon owned by this window.
func (a *App) RequestQuit(stopDaemon bool) QuitResult {
	a.mu.Lock()
	cmd := a.daemonCmd
	owns := a.ownsDaemon
	bridge := a.bridgeURL
	ctx := a.ctx
	canStop := owns && cmd != nil && cmd.Process != nil && cmd.ProcessState == nil
	if stopDaemon && !canStop {
		a.mu.Unlock()
		return QuitResult{
			WillQuit:      false,
			CanStopDaemon: false,
			DaemonStopped: false,
			Status:        "cannot_stop_reused",
			Message:       "当前窗口复用已有本地后台，无法直接停止该进程；若只想关闭窗口，请使用「仅退出窗口，后台继续运行」。",
		}
	}
	if stopDaemon && canStop {
		a.daemonCmd = nil
		a.ownsDaemon = false
		a.forceStopOnQuit = false
		a.mu.Unlock()

		if err := stopOwnedProcess(cmd, bridge); err != nil {
			a.mu.Lock()
			if cmd.ProcessState == nil {
				a.daemonCmd = cmd
				a.ownsDaemon = true
			}
			a.mu.Unlock()
			return QuitResult{
				WillQuit:      false,
				CanStopDaemon: canStop && cmd.ProcessState == nil,
				DaemonStopped: false,
				Status:        "stop_failed",
				Message:       fmt.Sprintf("停止本地后台失败（%v），窗口未退出", err),
			}
		}
		if ctx != nil && ctx.Value("frontend") != nil {
			go func() {
				time.Sleep(40 * time.Millisecond)
				wailsruntime.Quit(ctx)
			}()
		}
		return QuitResult{
			WillQuit:      true,
			CanStopDaemon: true,
			DaemonStopped: true,
			Status:        "stopped_daemon",
			Message:       "已停止本地后台，正在退出窗口",
		}
	}
	a.forceStopOnQuit = false
	a.mu.Unlock()

	if ctx != nil && ctx.Value("frontend") != nil {
		go func() {
			time.Sleep(40 * time.Millisecond)
			wailsruntime.Quit(ctx)
		}()
	}
	if !canStop {
		msg := "正在关闭窗口（本地后台未连接）"
		if strings.TrimSpace(bridge) != "" && probeHealth(bridge) {
			msg = "仅退出窗口，后台继续运行"
		}
		return QuitResult{
			WillQuit:      true,
			CanStopDaemon: false,
			DaemonStopped: false,
			Status:        "window_only_reused",
			Message:       msg,
		}
	}
	return QuitResult{
		WillQuit:      true,
		CanStopDaemon: true,
		DaemonStopped: false,
		Status:        "window_only",
		Message:       "正在关闭窗口",
	}
}

func stopOwnedProcess(cmd *exec.Cmd, bridge string) error {
	if cmd == nil || cmd.Process == nil {
		return errors.New("daemon process handle missing")
	}
	if cmd.ProcessState == nil {
		_ = cmd.Process.Signal(os.Interrupt)
		done := make(chan error, 1)
		go func() { done <- cmd.Wait() }()
		select {
		case <-done:
		case <-time.After(600 * time.Millisecond):
			killSidecarTree(cmd)
			select {
			case <-done:
			case <-time.After(2 * time.Second):
				return errors.New("daemon process did not exit after kill")
			}
		}
	}
	if strings.TrimSpace(bridge) != "" {
		deadline := time.Now().Add(350 * time.Millisecond)
		for time.Now().Before(deadline) {
			if !probeHealth(bridge) {
				return nil
			}
			time.Sleep(50 * time.Millisecond)
		}
		if probeHealth(bridge) {
			return fmt.Errorf("bridge %s still responds after process exit", bridge)
		}
	}
	return nil
}

func (a *App) shutdown(ctx context.Context) {
	a.mu.Lock()
	cmd := a.daemonCmd
	owns := a.ownsDaemon
	bridge := a.bridgeURL
	forceStop := a.forceStopOnQuit
	a.daemonCmd = nil
	a.ownsDaemon = false
	a.forceStopOnQuit = false
	a.mu.Unlock()

	if owns && cmd != nil && cmd.Process != nil && cmd.ProcessState == nil {
		explicitStop := forceStop || strings.TrimSpace(os.Getenv("WEBUDDY_STOP_DAEMON_ON_QUIT")) == "1"
		if !explicitStop {
			// Do not kill an owned companion while any task is running, waiting for
			// human reply, needs server command polling, has pending outbox sync,
			// or when the health endpoint cannot confirm an idle state.
			if keep, reason := shouldKeepDaemonOnQuit(bridge); keep {
				safeLogInfof(ctx, "keeping webuddy-companion running on quit: %s", reason)
				return
			}
		}
		_ = stopOwnedProcess(cmd, "")
	}
}

func (a *App) ensureBridge() error {
	a.bridgeInitMu.Lock()
	defer a.bridgeInitMu.Unlock()

	a.mu.Lock()
	if a.bridgeURL != "" && probeHealth(a.bridgeURL) {
		a.mu.Unlock()
		return nil
	}
	a.mu.Unlock()

	preferred := strings.TrimSpace(os.Getenv("WEBUDDY_LISTEN_ADDR"))
	if preferred == "" {
		preferred = "127.0.0.1:17390"
	}
	if preferred != "127.0.0.1:0" {
		if probeHealth("http://" + preferred) {
			a.mu.Lock()
			a.bridgeURL = "http://" + preferred
			a.ownsDaemon = false
			a.mu.Unlock()
			return nil
		}
	}

	chosenAddr, err := reserveLoopbackAddr(preferred)
	if err != nil {
		return err
	}
	binPath, err := findCompanionBinary()
	if err != nil {
		return err
	}

	cmd := exec.Command(binPath, "serve", "--addr", chosenAddr)
	prepareSidecarCmd(cmd)
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start webuddy-companion sidecar (%s): %w", binPath, err)
	}

	targetURL := "http://" + chosenAddr
	deadline := time.Now().Add(6 * time.Second)
	healthy := false
	for time.Now().Before(deadline) {
		if probeHealth(targetURL) {
			healthy = true
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if !healthy {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return fmt.Errorf("webuddy-companion sidecar failed to become healthy on %s", targetURL)
	}

	a.mu.Lock()
	a.bridgeURL = targetURL
	a.daemonCmd = cmd
	a.ownsDaemon = true
	a.mu.Unlock()
	return nil
}

// GetBridgeURL returns the local loopback HTTP/WS bridge base URL for the frontend.
func (a *App) GetBridgeURL() string {
	_ = a.ensureBridge()
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.bridgeURL
}

// PickRepoFolder opens the native macOS directory picker dialog.
func (a *App) PickRepoFolder() (string, error) {
	a.mu.Lock()
	ctx := a.ctx
	a.mu.Unlock()
	if ctx == nil {
		return "", errors.New("desktop window not ready")
	}
	return wailsruntime.OpenDirectoryDialog(ctx, wailsruntime.OpenDialogOptions{
		Title: "选择本地 Git 仓库目录",
	})
}

// OpenExternalURL opens a link in the default system browser.
func (a *App) OpenExternalURL(raw string) {
	a.mu.Lock()
	ctx := a.ctx
	a.mu.Unlock()
	if ctx != nil && raw != "" {
		wailsruntime.BrowserOpenURL(ctx, raw)
	}
}

// HandleDeepLink processes an incoming webuddy:// URL delivered to the native desktop app.
func (a *App) HandleDeepLink(rawURL string) error {
	actionHint, topicHint, projectHint, serverHint := parseSafeDeepLinkHint(rawURL)
	if err := a.ensureBridge(); err != nil {
		a.deliverDeepLinkEvent(map[string]any{
			"ok":        false,
			"action":    actionHint,
			"topicId":   topicHint,
			"projectId": projectHint,
			"serverUrl": serverHint,
			"code":      "bridge_unavailable",
			"error":     fmt.Sprintf("本地后台未就绪: %v", err),
		})
		return err
	}
	a.mu.Lock()
	bridge := a.bridgeURL
	a.mu.Unlock()

	payload, _ := json.Marshal(map[string]string{"url": rawURL})
	client := &http.Client{Timeout: 8 * time.Second}
	resp, err := client.Post(bridge+"/api/deeplink", "application/json", bytes.NewReader(payload))
	if err != nil {
		errPayload := map[string]any{
			"ok":        false,
			"action":    actionHint,
			"topicId":   topicHint,
			"projectId": projectHint,
			"serverUrl": serverHint,
			"code":      "bridge_unreachable",
			"error":     fmt.Sprintf("深链处理失败: %v", err),
		}
		a.deliverDeepLinkEvent(errPayload)
		return err
	}
	defer resp.Body.Close()

	var body map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&body)
	if body == nil {
		body = map[string]any{}
	}
	if resp.StatusCode >= 400 {
		errMsg := fmt.Sprintf("HTTP %d", resp.StatusCode)
		if s, ok := body["error"].(string); ok && s != "" {
			errMsg = s
		}
		errCode, _ := body["code"].(string)
		errPayload := map[string]any{
			"ok":        false,
			"action":    actionHint,
			"topicId":   topicHint,
			"projectId": projectHint,
			"serverUrl": serverHint,
			"code":      errCode,
			"error":     errMsg,
		}
		a.deliverDeepLinkEvent(errPayload)
		return errors.New(errMsg)
	}
	if _, hasOK := body["ok"]; !hasOK {
		body["ok"] = true
	}
	a.deliverDeepLinkEvent(body)
	return nil
}

func companionBinaryNames(goos string) []string {
	if goos == "windows" {
		return []string{"webuddy-companion.exe", "webuddy-companion"}
	}
	return []string{"webuddy-companion"}
}

func findCompanionBinary() (string, error) {
	names := companionBinaryNames(runtime.GOOS)
	var candidates []string
	if env := strings.TrimSpace(os.Getenv("WEBUDDY_COMPANION_BIN")); env != "" {
		candidates = append(candidates, env)
	}
	if exe, err := os.Executable(); err == nil {
		dir := filepath.Dir(exe)
		for _, name := range names {
			candidates = append(candidates,
				filepath.Join(dir, name),
				filepath.Join(dir, "..", "Resources", name),
			)
		}
	}
	if cwd, err := os.Getwd(); err == nil {
		for _, name := range names {
			candidates = append(candidates,
				filepath.Join(cwd, "bin", name),
				filepath.Join(cwd, "..", "bin", name),
				filepath.Join(cwd, "..", "..", "bin", name),
			)
		}
	}
	for _, name := range names {
		if pathBin, err := exec.LookPath(name); err == nil {
			candidates = append(candidates, pathBin)
		}
	}

	for _, c := range candidates {
		abs, err := filepath.Abs(c)
		if err != nil {
			abs = c
		}
		if info, err := os.Stat(abs); err == nil && !info.IsDir() {
			return abs, nil
		}
	}
	return "", errors.New("could not locate webuddy-companion sidecar binary (build ../bin/webuddy-companion first)")
}

func reserveLoopbackAddr(preferred string) (string, error) {
	ln, err := net.Listen("tcp", preferred)
	if err != nil {
		ln, err = net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			return "", fmt.Errorf("reserve loopback port: %w", err)
		}
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	return addr, nil
}

func probeHealth(baseURL string) bool {
	c := &http.Client{Timeout: 600 * time.Millisecond}
	resp, err := c.Get(strings.TrimRight(baseURL, "/") + "/api/health")
	if err != nil {
		return false
	}
	_ = resp.Body.Close()
	return resp.StatusCode == http.StatusOK
}

func fetchHealthSnapshot(baseURL string, timeout time.Duration) (healthSnapshot, error) {
	base := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if base == "" {
		return healthSnapshot{}, errors.New("missing bridge URL")
	}
	c := &http.Client{Timeout: timeout}
	resp, err := c.Get(base + "/api/health")
	if err != nil {
		return healthSnapshot{}, fmt.Errorf("health probe failed (%w)", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return healthSnapshot{}, fmt.Errorf("health probe returned HTTP %d", resp.StatusCode)
	}
	var body healthSnapshot
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return healthSnapshot{}, errors.New("health probe returned invalid JSON")
	}
	if body.Service != "" && body.Service != "webuddy-companion" {
		return healthSnapshot{}, fmt.Errorf("unexpected service %q on bridge port", body.Service)
	}
	return body, nil
}

func shouldKeepDaemonOnQuit(baseURL string) (bool, string) {
	if strings.TrimSpace(os.Getenv("WEBUDDY_KEEP_DAEMON_ON_QUIT")) == "1" {
		return true, "WEBUDDY_KEEP_DAEMON_ON_QUIT=1"
	}
	if strings.TrimSpace(baseURL) == "" {
		return true, "missing bridge URL; preserving owned companion"
	}
	body, err := fetchHealthSnapshot(baseURL, 1500*time.Millisecond)
	if err != nil {
		return true, fmt.Sprintf("%v; preserving owned companion", err)
	}
	if body.ActiveLoops > 0 {
		return true, fmt.Sprintf("activeLoops=%d", body.ActiveLoops)
	}
	if body.WaitingLoops > 0 || body.NeedsSyncPoll {
		return true, fmt.Sprintf("waitingLoops=%d needsSyncPoll=%v", body.WaitingLoops, body.NeedsSyncPoll)
	}
	if body.PendingSyncCount > 0 {
		return true, fmt.Sprintf("pendingSyncCount=%d", body.PendingSyncCount)
	}
	return false, "idle"
}

func hasActiveBackgroundWork(baseURL string) bool {
	keep, _ := shouldKeepDaemonOnQuit(baseURL)
	return keep
}
