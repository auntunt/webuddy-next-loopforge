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
	mu         sync.Mutex
	ctx        context.Context
	bridgeURL  string
	daemonCmd  *exec.Cmd
	ownsDaemon bool
}

// NewApp creates an unstarted Desktop App bridge.
func NewApp() *App {
	return &App{}
}

func (a *App) startup(ctx context.Context) {
	a.mu.Lock()
	a.ctx = ctx
	a.mu.Unlock()

	if err := a.ensureBridge(); err != nil {
		wailsruntime.LogErrorf(ctx, "companion bridge init error: %v", err)
	}
}

func (a *App) shutdown(ctx context.Context) {
	a.mu.Lock()
	cmd := a.daemonCmd
	owns := a.ownsDaemon
	bridge := a.bridgeURL
	a.daemonCmd = nil
	a.ownsDaemon = false
	a.mu.Unlock()

	if owns && cmd != nil && cmd.Process != nil {
		// Do not silently kill an active background loop or pending outbox sync
		// when the user merely closes the desktop window.
		if bridge != "" && (hasActiveBackgroundWork(bridge) || os.Getenv("WEBUDDY_KEEP_DAEMON_ON_QUIT") == "1") {
			wailsruntime.LogInfof(ctx, "keeping webuddy-companion running for active background loop/sync")
			return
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

func hasActiveBackgroundWork(baseURL string) bool {
	c := &http.Client{Timeout: 600 * time.Millisecond}
	resp, err := c.Get(strings.TrimRight(baseURL, "/") + "/api/health")
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	var body struct {
		ActiveLoops      int `json:"activeLoops"`
		PendingSyncCount int `json:"pendingSyncCount"`
	}
	if json.NewDecoder(resp.Body).Decode(&body) != nil {
		return false
	}
	return body.ActiveLoops > 0 || body.PendingSyncCount > 0
}
