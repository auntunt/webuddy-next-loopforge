package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	wailsruntime "github.com/wailsapp/wails/v2/pkg/runtime"
)

// App bridges the native Wails desktop window with the supervised webuddy-companion daemon.
type App struct {
	mu              sync.Mutex
	ctx             context.Context
	bridgeURL       string
	daemonCmd       *exec.Cmd
	ownsDaemon      bool
	forceStopOnQuit bool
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
	a.mu.Unlock()

	if err := a.ensureBridge(); err != nil {
		safeLogErrorf(ctx, "companion bridge init error: %v", err)
	}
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

	if owns && cmd != nil && cmd.Process != nil {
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
		_ = cmd.Process.Signal(os.Interrupt)
		done := make(chan error, 1)
		go func() { done <- cmd.Wait() }()
		select {
		case <-done:
		case <-time.After(600 * time.Millisecond):
			_ = cmd.Process.Kill()
			<-done
		}
	}
}

func (a *App) ensureBridge() error {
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
	if err := a.ensureBridge(); err != nil {
		return err
	}
	a.mu.Lock()
	bridge := a.bridgeURL
	ctx := a.ctx
	a.mu.Unlock()

	payload, _ := json.Marshal(map[string]string{"url": rawURL})
	client := &http.Client{Timeout: 8 * time.Second}
	resp, err := client.Post(bridge+"/api/deeplink", "application/json", bytes.NewReader(payload))
	if err != nil {
		if ctx != nil {
			wailsruntime.EventsEmit(ctx, "companion:toast", map[string]string{
				"kind":    "err",
				"message": fmt.Sprintf("深链处理失败: %v", err),
			})
		}
		return err
	}
	defer resp.Body.Close()

	var body map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&body)
	if resp.StatusCode >= 400 {
		errMsg := fmt.Sprintf("HTTP %d", resp.StatusCode)
		if s, ok := body["error"].(string); ok && s != "" {
			errMsg = s
		}
		if ctx != nil {
			wailsruntime.EventsEmit(ctx, "companion:toast", map[string]string{
				"kind":    "err",
				"message": "深链处理失败: " + errMsg,
			})
		}
		return errors.New(errMsg)
	}
	if ctx != nil {
		wailsruntime.EventsEmit(ctx, "companion:deeplink", body)
	}
	return nil
}

func findCompanionBinary() (string, error) {
	var candidates []string
	if env := strings.TrimSpace(os.Getenv("WEBUDDY_COMPANION_BIN")); env != "" {
		candidates = append(candidates, env)
	}
	if exe, err := os.Executable(); err == nil {
		dir := filepath.Dir(exe)
		candidates = append(candidates,
			filepath.Join(dir, "webuddy-companion"),
			filepath.Join(dir, "..", "Resources", "webuddy-companion"),
		)
	}
	if cwd, err := os.Getwd(); err == nil {
		candidates = append(candidates,
			filepath.Join(cwd, "bin", "webuddy-companion"),
			filepath.Join(cwd, "..", "bin", "webuddy-companion"),
			filepath.Join(cwd, "..", "..", "bin", "webuddy-companion"),
		)
	}
	if pathBin, err := exec.LookPath("webuddy-companion"); err == nil {
		candidates = append(candidates, pathBin)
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

func shouldKeepDaemonOnQuit(baseURL string) (bool, string) {
	if strings.TrimSpace(os.Getenv("WEBUDDY_KEEP_DAEMON_ON_QUIT")) == "1" {
		return true, "WEBUDDY_KEEP_DAEMON_ON_QUIT=1"
	}
	base := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if base == "" {
		return true, "missing bridge URL; preserving owned companion"
	}
	c := &http.Client{Timeout: 1500 * time.Millisecond}
	resp, err := c.Get(base + "/api/health")
	if err != nil {
		return true, fmt.Sprintf("health probe failed (%v); preserving owned companion", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return true, fmt.Sprintf("health probe returned HTTP %d; preserving owned companion", resp.StatusCode)
	}
	var body struct {
		Service          string `json:"service"`
		ActiveLoops      int    `json:"activeLoops"`
		WaitingLoops     int    `json:"waitingLoops"`
		NeedsSyncPoll    bool   `json:"needsSyncPoll"`
		PendingSyncCount int    `json:"pendingSyncCount"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return true, "health probe returned invalid JSON; preserving owned companion"
	}
	if body.Service != "" && body.Service != "webuddy-companion" {
		return true, fmt.Sprintf("unexpected service %q on bridge port", body.Service)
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
