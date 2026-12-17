package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

func buildTestCompanionBinary(t *testing.T) string {
	t.Helper()
	if env := strings.TrimSpace(os.Getenv("WEBUDDY_COMPANION_BIN")); env != "" {
		if _, err := os.Stat(env); err == nil {
			return env
		}
	}
	if abs, err := filepath.Abs("../bin/webuddy-companion"); err == nil {
		if _, err := os.Stat(abs); err == nil {
			return abs
		}
	}
	out := filepath.Join(t.TempDir(), "webuddy-companion")
	cmd := exec.Command("go", "build", "-mod=readonly", "-o", out, "./cmd/webuddy-companion")
	cmd.Dir = ".."
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
	if raw, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build companion binary: %v\n%s", err, string(raw))
	}
	return out
}

func startSleepChild(t *testing.T) *exec.Cmd {
	t.Helper()
	cmd := exec.Command("sleep", "60")
	if err := cmd.Start(); err != nil {
		t.Fatalf("start sleep child: %v", err)
	}
	t.Cleanup(func() {
		if cmd.Process != nil && cmd.ProcessState == nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	})
	return cmd
}

func childAlive(cmd *exec.Cmd) bool {
	if cmd == nil || cmd.Process == nil {
		return false
	}
	return cmd.Process.Signal(syscall.Signal(0)) == nil
}

func stopCmd(cmd *exec.Cmd) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	_ = cmd.Process.Signal(os.Interrupt)
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case <-done:
	case <-time.After(1500 * time.Millisecond):
		_ = cmd.Process.Kill()
		<-done
	}
}

func TestShouldKeepDaemonOnQuitPolicy(t *testing.T) {
	t.Setenv("WEBUDDY_KEEP_DAEMON_ON_QUIT", "")
	t.Setenv("WEBUDDY_STOP_DAEMON_ON_QUIT", "")

	cases := []struct {
		name     string
		handler  http.HandlerFunc
		envKeep  string
		envStop  string
		force    bool
		owns     bool
		wantKeep bool
	}{
		{
			name:     "active_running_keeps_owned",
			owns:     true,
			wantKeep: true,
			handler: func(w http.ResponseWriter, r *http.Request) {
				fmt.Fprint(w, `{"ok":true,"service":"webuddy-companion","activeLoops":1,"waitingLoops":0,"needsSyncPoll":true,"pendingSyncCount":0}`)
			},
		},
		{
			name:     "waiting_human_keeps_owned",
			owns:     true,
			wantKeep: true,
			handler: func(w http.ResponseWriter, r *http.Request) {
				fmt.Fprint(w, `{"ok":true,"service":"webuddy-companion","activeLoops":0,"waitingLoops":1,"needsSyncPoll":true,"pendingSyncCount":0}`)
			},
		},
		{
			name:     "needs_sync_poll_keeps_owned",
			owns:     true,
			wantKeep: true,
			handler: func(w http.ResponseWriter, r *http.Request) {
				fmt.Fprint(w, `{"ok":true,"service":"webuddy-companion","activeLoops":0,"waitingLoops":0,"needsSyncPoll":true,"pendingSyncCount":0}`)
			},
		},
		{
			name:     "pending_sync_keeps_owned",
			owns:     true,
			wantKeep: true,
			handler: func(w http.ResponseWriter, r *http.Request) {
				fmt.Fprint(w, `{"ok":true,"service":"webuddy-companion","activeLoops":0,"waitingLoops":0,"needsSyncPoll":false,"pendingSyncCount":1}`)
			},
		},
		{
			name:     "truly_idle_stops_owned",
			owns:     true,
			wantKeep: false,
			handler: func(w http.ResponseWriter, r *http.Request) {
				fmt.Fprint(w, `{"ok":true,"service":"webuddy-companion","activeLoops":0,"waitingLoops":0,"needsSyncPoll":false,"pendingSyncCount":0}`)
			},
		},
		{
			name:     "health_500_keeps_owned_conservatively",
			owns:     true,
			wantKeep: true,
			handler: func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusInternalServerError)
				fmt.Fprint(w, `{"error":"busy"}`)
			},
		},
		{
			name:     "health_malformed_json_keeps_owned_conservatively",
			owns:     true,
			wantKeep: true,
			handler: func(w http.ResponseWriter, r *http.Request) {
				fmt.Fprint(w, `{"ok":true,"broken":`)
			},
		},
		{
			name:     "health_timeout_keeps_owned_conservatively",
			owns:     true,
			wantKeep: true,
			handler: func(w http.ResponseWriter, r *http.Request) {
				time.Sleep(1800 * time.Millisecond)
				fmt.Fprint(w, `{"ok":true,"service":"webuddy-companion","activeLoops":0,"waitingLoops":0,"needsSyncPoll":false,"pendingSyncCount":0}`)
			},
		},
		{
			name:     "explicit_env_stop_overrides_waiting_and_keep",
			owns:     true,
			envKeep:  "1",
			envStop:  "1",
			wantKeep: false,
			handler: func(w http.ResponseWriter, r *http.Request) {
				fmt.Fprint(w, `{"ok":true,"service":"webuddy-companion","activeLoops":0,"waitingLoops":1,"needsSyncPoll":true,"pendingSyncCount":0}`)
			},
		},
		{
			name:     "explicit_quit_and_stop_method_overrides_waiting",
			owns:     true,
			force:    true,
			wantKeep: false,
			handler: func(w http.ResponseWriter, r *http.Request) {
				fmt.Fprint(w, `{"ok":true,"service":"webuddy-companion","activeLoops":0,"waitingLoops":1,"needsSyncPoll":true,"pendingSyncCount":0}`)
			},
		},
		{
			name:     "non_owning_window_never_stops_even_on_idle_and_force",
			owns:     false,
			force:    true,
			envStop:  "1",
			wantKeep: true,
			handler: func(w http.ResponseWriter, r *http.Request) {
				fmt.Fprint(w, `{"ok":true,"service":"webuddy-companion","activeLoops":0,"waitingLoops":0,"needsSyncPoll":false,"pendingSyncCount":0}`)
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("WEBUDDY_KEEP_DAEMON_ON_QUIT", tc.envKeep)
			t.Setenv("WEBUDDY_STOP_DAEMON_ON_QUIT", tc.envStop)
			srv := httptest.NewServer(tc.handler)
			defer srv.Close()

			child := startSleepChild(t)
			app := NewApp()
			app.bridgeURL = srv.URL
			app.daemonCmd = child
			app.ownsDaemon = tc.owns
			if tc.force {
				app.QuitAndStopDaemon()
			}

			// Verify shutdown with bare context.Background() (no Wails logger) never panics.
			app.shutdown(context.Background())

			alive := childAlive(child)
			if alive != tc.wantKeep {
				t.Fatalf("%s: childAlive=%v, wantKeep=%v", tc.name, alive, tc.wantKeep)
			}
		})
	}
}

func TestWindowWaitingHumanReplyAndReopen(t *testing.T) {
	sidecar := buildTestCompanionBinary(t)
	h := t.TempDir()
	work := filepath.Join(h, "workspace")
	stateDir := filepath.Join(h, "state")
	binDir := filepath.Join(h, "bin")
	for _, d := range []string{work, stateDir, binDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}

	var callsOnServer atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		callsOnServer.Add(1)
		fmt.Fprint(w, `{"ok":true,"topic":{"id":"demo-wh","slug":"demo-wh","projectId":"demo","title":"导出订单","docMarkdown":"请生成 result.csv","status":"active"},"commands":[],"items":[],"entries":[],"projects":[]}`)
	}))
	defer server.Close()

	t.Setenv("HOME", h)
	t.Setenv("WEBUDDY_COMPANION_HOME", stateDir)
	t.Setenv("WEBUDDY_COMPANION_BIN", sidecar)
	t.Setenv("WEBUDDY_COMPANION_DISABLE_KEYRING", "1")
	t.Setenv("WEBUDDY_LISTEN_ADDR", "127.0.0.1:0")
	t.Setenv("WEBUDDY_SERVER_URL", server.URL)
	t.Setenv("WEBUDDY_API_TOKEN", "isolated-local-test")
	t.Setenv("WEBUDDY_COMPANION_AUTO_UPDATE", "0")
	t.Setenv("WEBUDDY_KEEP_DAEMON_ON_QUIT", "")
	t.Setenv("WEBUDDY_STOP_DAEMON_ON_QUIT", "")
	t.Setenv("NO_PROXY", "127.0.0.1,localhost")
	t.Setenv("PATH", binDir+":/usr/bin:/bin")
	t.Setenv("TEST_PATH", h)

	if out, err := exec.Command("git", "init", "-q", work).CombinedOutput(); err != nil {
		t.Fatalf("git init: %s %v", string(out), err)
	}
	cli := `#!/bin/sh
if [ "$#" -lt 2 ]; then echo "isolated-cli 1"; exit 0; fi
if [ "$1" = "review" ]; then echo passed; exit 0; fi
echo run >> "$TEST_PATH/calls"
if [ ! -f "$TEST_PATH/answer" ]; then
  echo "waiting_human: 空表时需要保留表头吗？"
else
  printf 'id\nA\nC\n' > result.csv
  echo 'done'
fi
`
	if err := os.WriteFile(filepath.Join(binDir, "codex"), []byte(cli), 0o700); err != nil {
		t.Fatal(err)
	}

	appA := NewApp()
	appA.startup(context.Background())
	if !appA.ownsDaemon || appA.daemonCmd == nil {
		t.Fatal("expected appA to launch and own companion daemon")
	}
	child := appA.daemonCmd
	t.Cleanup(func() { stopCmd(child) })

	bridgeURL := appA.GetBridgeURL()
	reqJSON := func(method, u string, payload any, out any) {
		var bodyBytes []byte
		if payload != nil {
			bodyBytes, _ = json.Marshal(payload)
		}
		req, err := http.NewRequest(method, u, bytes.NewReader(bodyBytes))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := (&http.Client{Timeout: 5 * time.Second}).Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s %s -> HTTP %d", method, u, resp.StatusCode)
		}
		if out != nil {
			if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
				t.Fatal(err)
			}
		}
	}

	type loopStateResp struct {
		Loop struct {
			ID            string `json:"id"`
			Status        string `json:"status"`
			HumanQuestion string `json:"humanQuestion"`
			LastError     string `json:"lastError"`
		} `json:"loop"`
	}
	type healthResp struct {
		ActiveLoops      int  `json:"activeLoops"`
		WaitingLoops     int  `json:"waitingLoops"`
		NeedsSyncPoll    bool `json:"needsSyncPoll"`
		PendingSyncCount int  `json:"pendingSyncCount"`
	}

	var startResp loopStateResp
	reqJSON("POST", bridgeURL+"/api/collab/topics/demo-wh/loop/start", map[string]any{
		"workspacePath": work,
		"requestId":     "start-1",
		"tool":          "codex",
		"goalPrompt":    "请生成 result.csv",
		"verifyCmd":     "test -s result.csv",
		"maxAttempts":   1,
	}, &startResp)

	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		var st loopStateResp
		reqJSON("GET", bridgeURL+"/api/collab/topics/demo-wh/loop", nil, &st)
		var hl healthResp
		reqJSON("GET", bridgeURL+"/api/health", nil, &hl)
		if st.Loop.Status == "waiting_human" && hl.PendingSyncCount == 0 {
			if hl.ActiveLoops != 0 || hl.WaitingLoops != 1 || !hl.NeedsSyncPoll {
				t.Fatalf("unexpected health while waiting_human: %+v", hl)
			}
			break
		}
		time.Sleep(150 * time.Millisecond)
	}

	// Normal close of owning window while waiting_human must keep the companion alive.
	appA.shutdown(context.Background())
	time.Sleep(800 * time.Millisecond)
	if !probeHealth(bridgeURL) {
		t.Fatal("normal quit killed owned companion while task was waiting_human")
	}

	// Reopening desktop attaches to existing live daemon (ownsDaemon=false); closing it leaves daemon alive.
	t.Setenv("WEBUDDY_LISTEN_ADDR", strings.TrimPrefix(bridgeURL, "http://"))
	appB := NewApp()
	appB.startup(context.Background())
	if appB.ownsDaemon || appB.GetBridgeURL() != bridgeURL {
		t.Fatalf("reopened window should reuse live daemon: owns=%v url=%q want=%q", appB.ownsDaemon, appB.GetBridgeURL(), bridgeURL)
	}
	appB.shutdown(context.Background())
	time.Sleep(700 * time.Millisecond)
	if !probeHealth(bridgeURL) {
		t.Fatal("non-owning reopened window stopped shared companion")
	}

	// Deliver answer + duplicate answer with same requestId -> runs exactly once more.
	if err := os.WriteFile(filepath.Join(h, "answer"), []byte("yes"), 0o600); err != nil {
		t.Fatal(err)
	}
	reqJSON("POST", bridgeURL+"/api/collab/topics/demo-wh/loop/continue", map[string]any{
		"requestId": "reply-1",
		"feedback":  "请保留表头。",
	}, nil)
	reqJSON("POST", bridgeURL+"/api/collab/topics/demo-wh/loop/continue", map[string]any{
		"requestId": "reply-1",
		"feedback":  "请保留表头。",
	}, nil)

	deadline = time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		var st loopStateResp
		reqJSON("GET", bridgeURL+"/api/collab/topics/demo-wh/loop", nil, &st)
		if st.Loop.Status == "done" {
			break
		}
		time.Sleep(150 * time.Millisecond)
	}
	var finalSt loopStateResp
	reqJSON("GET", bridgeURL+"/api/collab/topics/demo-wh/loop", nil, &finalSt)
	if finalSt.Loop.Status != "done" {
		t.Fatalf("expected done, got %+v", finalSt.Loop)
	}
	csvRaw, _ := os.ReadFile(filepath.Join(work, "result.csv"))
	callsRaw, _ := os.ReadFile(filepath.Join(h, "calls"))
	if string(csvRaw) != "id\nA\nC\n" || string(callsRaw) != "run\nrun\n" {
		t.Fatalf("unexpected outputs csv=%q calls=%q", string(csvRaw), string(callsRaw))
	}

	// Wait until idle health confirms no active/waiting loops, then owning shutdown stops cleanly.
	var idleHL healthResp
	reqJSON("GET", bridgeURL+"/api/health", nil, &idleHL)
	if idleHL.ActiveLoops != 0 || idleHL.WaitingLoops != 0 || idleHL.NeedsSyncPoll {
		t.Fatalf("expected idle health after completion, got %+v", idleHL)
	}
	appOwner := NewApp()
	appOwner.bridgeURL = bridgeURL
	appOwner.daemonCmd = child
	appOwner.ownsDaemon = true
	appOwner.shutdown(context.Background())
	time.Sleep(400 * time.Millisecond)
	if probeHealth(bridgeURL) {
		t.Fatal("truly idle owned companion should have stopped on owning quit")
	}
	_ = callsOnServer.Load()
}

func TestBridgeStatusAndRequestQuitSemantics(t *testing.T) {
	t.Setenv("WEBUDDY_KEEP_DAEMON_ON_QUIT", "")
	t.Setenv("WEBUDDY_STOP_DAEMON_ON_QUIT", "")

	// 1. Owned waiting_human daemon -> CanStopDaemon=true; RequestQuit(true) stops it.
	srvOwned := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"ok":true,"service":"webuddy-companion","activeLoops":0,"waitingLoops":1,"needsSyncPoll":true,"pendingSyncCount":0}`)
	}))
	child1 := startSleepChild(t)
	app1 := NewApp()
	app1.bridgeURL = srvOwned.URL
	app1.daemonCmd = child1
	app1.ownsDaemon = true

	st1 := app1.GetBridgeStatus()
	if !st1.CanStopDaemon || st1.DaemonMode != "owned" || !st1.OwnsDaemon || st1.WaitingLoops != 1 || !st1.NeedsSyncPoll {
		t.Fatalf("unexpected owned status: %+v", st1)
	}
	// Close the mock health server so !probeHealth succeeds after stopping child1.
	srvOwned.Close()
	res1 := app1.RequestQuit(true)
	if !res1.WillQuit || !res1.DaemonStopped || res1.Status != "stopped_daemon" || childAlive(child1) {
		t.Fatalf("expected owned RequestQuit(true) to stop child: %+v alive=%v", res1, childAlive(child1))
	}
	// Subsequent shutdown is a safe no-op.
	app1.shutdown(context.Background())

	// 2. If bridge port still responds after child exit (e.g. lingering listener), RequestQuit(true) reports stop_failed and does not quit.
	srvLingering := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"ok":true,"service":"webuddy-companion","activeLoops":0,"waitingLoops":0,"needsSyncPoll":false,"pendingSyncCount":0}`)
	}))
	defer srvLingering.Close()
	childFail := startSleepChild(t)
	appFail := NewApp()
	appFail.bridgeURL = srvLingering.URL
	appFail.daemonCmd = childFail
	appFail.ownsDaemon = true
	resFail := appFail.RequestQuit(true)
	if resFail.WillQuit || resFail.DaemonStopped || resFail.Status != "stop_failed" {
		t.Fatalf("expected stop_failed when bridge still responds: %+v", resFail)
	}

	// 3. Reused daemon -> CanStopDaemon=false; RequestQuit(true) refuses cleanly, RequestQuit(false) keeps daemon alive.
	srvReused := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"ok":true,"service":"webuddy-companion","activeLoops":0,"waitingLoops":1,"needsSyncPoll":true,"pendingSyncCount":0}`)
	}))
	defer srvReused.Close()
	childShared := startSleepChild(t)
	appReused := NewApp()
	appReused.bridgeURL = srvReused.URL
	appReused.daemonCmd = childShared
	appReused.ownsDaemon = false

	st2 := appReused.GetBridgeStatus()
	if st2.CanStopDaemon || st2.OwnsDaemon || st2.DaemonMode != "reused" || st2.WaitingLoops != 1 {
		t.Fatalf("unexpected reused status: %+v", st2)
	}
	resRefuse := appReused.RequestQuit(true)
	if resRefuse.WillQuit || resRefuse.DaemonStopped || resRefuse.CanStopDaemon || resRefuse.Status != "cannot_stop_reused" || !childAlive(childShared) {
		t.Fatalf("expected RequestQuit(true) refused on reused daemon: %+v alive=%v", resRefuse, childAlive(childShared))
	}
	resWinOnly := appReused.RequestQuit(false)
	if !resWinOnly.WillQuit || resWinOnly.DaemonStopped || resWinOnly.CanStopDaemon || resWinOnly.Status != "window_only_reused" || !childAlive(childShared) {
		t.Fatalf("expected window_only_reused leaving shared alive: %+v alive=%v", resWinOnly, childAlive(childShared))
	}
}

func TestReopenStopFullFlow(t *testing.T) {
	sidecar := buildTestCompanionBinary(t)
	h := t.TempDir()
	work := filepath.Join(h, "workspace")
	stateDir := filepath.Join(h, "state")
	binDir := filepath.Join(h, "bin")
	for _, d := range []string{work, stateDir, binDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"ok":true,"topic":{"id":"reopen-stop","slug":"reopen-stop","projectId":"demo","title":"导出订单","docMarkdown":"请生成 result.csv","status":"active"},"commands":[],"items":[],"entries":[],"projects":[]}`)
	}))
	defer server.Close()

	t.Setenv("HOME", h)
	t.Setenv("WEBUDDY_COMPANION_HOME", stateDir)
	t.Setenv("WEBUDDY_COMPANION_BIN", sidecar)
	t.Setenv("WEBUDDY_COMPANION_DISABLE_KEYRING", "1")
	t.Setenv("WEBUDDY_LISTEN_ADDR", "127.0.0.1:0")
	t.Setenv("WEBUDDY_SERVER_URL", server.URL)
	t.Setenv("WEBUDDY_API_TOKEN", "isolated-local-test")
	t.Setenv("WEBUDDY_COMPANION_AUTO_UPDATE", "0")
	t.Setenv("WEBUDDY_KEEP_DAEMON_ON_QUIT", "")
	t.Setenv("WEBUDDY_STOP_DAEMON_ON_QUIT", "")
	t.Setenv("NO_PROXY", "127.0.0.1,localhost")
	t.Setenv("PATH", binDir+":/usr/bin:/bin")
	t.Setenv("TEST_PATH", h)

	if out, err := exec.Command("git", "init", "-q", work).CombinedOutput(); err != nil {
		t.Fatalf("git init: %s %v", string(out), err)
	}
	cli := `#!/bin/sh
if [ "$#" -lt 2 ]; then echo "isolated-cli 1"; exit 0; fi
if [ "$1" = "review" ]; then echo passed; exit 0; fi
echo run >> "$TEST_PATH/calls"
if [ ! -f "$TEST_PATH/answer" ]; then
  echo "waiting_human: 空表时需要保留表头吗？"
else
  printf 'id\nA\nC\n' > result.csv
  echo 'done'
fi
`
	if err := os.WriteFile(filepath.Join(binDir, "codex"), []byte(cli), 0o700); err != nil {
		t.Fatal(err)
	}

	reqJSON := func(method, u string, payload any) {
		var body []byte
		if payload != nil {
			body, _ = json.Marshal(payload)
		}
		req, _ := http.NewRequest(method, u, bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		resp, err := (&http.Client{Timeout: 5 * time.Second}).Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != 200 {
			t.Fatalf("%s %s -> %d", method, u, resp.StatusCode)
		}
	}

	// 1. Owned launch + start waiting_human -> explicit RequestQuit(true) stops daemon.
	app1 := NewApp()
	app1.startup(context.Background())
	if !app1.ownsDaemon {
		t.Fatal("app1 should own daemon")
	}
	url := app1.GetBridgeURL()
	reqJSON("POST", url+"/api/collab/topics/reopen-stop/loop/start", map[string]any{
		"workspacePath": work, "requestId": "go-1", "tool": "codex", "goalPrompt": "请生成 result.csv", "verifyCmd": "test -s result.csv", "maxAttempts": 1,
	})
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if st := app1.GetBridgeStatus(); st.WaitingLoops == 1 && st.PendingSyncCount == 0 {
			break
		}
		time.Sleep(150 * time.Millisecond)
	}
	q1 := app1.RequestQuit(true)
	if !q1.DaemonStopped || q1.Status != "stopped_daemon" || probeHealth(url) {
		t.Fatalf("expected owned daemon stopped: %+v", q1)
	}

	// 2. Restart -> recovers waiting_human without extra CLI call -> normal close preserves it.
	app2 := NewApp()
	app2.startup(context.Background())
	t.Cleanup(func() { stopCmd(app2.daemonCmd) })
	url2 := app2.GetBridgeURL()
	if st := app2.GetBridgeStatus(); !st.CanStopDaemon || st.WaitingLoops != 1 {
		t.Fatalf("expected restarted window to own & recover waiting_human: %+v", st)
	}
	app2.shutdown(context.Background())
	time.Sleep(700 * time.Millisecond)
	if !probeHealth(url2) {
		t.Fatal("normal quit killed waiting_human daemon")
	}

	// 3. Reopen window attaching to preserved daemon -> CanStopDaemon=false, RequestQuit(true) refused, RequestQuit(false) keeps daemon.
	t.Setenv("WEBUDDY_LISTEN_ADDR", strings.TrimPrefix(url2, "http://"))
	app3 := NewApp()
	app3.startup(context.Background())
	st3 := app3.GetBridgeStatus()
	if st3.CanStopDaemon || st3.DaemonMode != "reused" || st3.WaitingLoops != 1 {
		t.Fatalf("reopened window must show reused & cannot stop: %+v", st3)
	}
	if r3 := app3.RequestQuit(true); r3.WillQuit || r3.DaemonStopped || r3.Status != "cannot_stop_reused" {
		t.Fatalf("expected refused stop on reused daemon: %+v", r3)
	}
	if r3w := app3.RequestQuit(false); !r3w.WillQuit || r3w.DaemonStopped || r3w.Status != "window_only_reused" {
		t.Fatalf("expected window_only_reused: %+v", r3w)
	}
	app3.shutdown(context.Background())
	if !probeHealth(url2) {
		t.Fatal("reused window stop left companion unreachable")
	}

	// 4. Reply runs once more (total calls=2) and idle reopen still refuses force-stop.
	if err := os.WriteFile(filepath.Join(h, "answer"), []byte("yes"), 0o600); err != nil {
		t.Fatal(err)
	}
	reqJSON("POST", url2+"/api/collab/topics/reopen-stop/loop/continue", map[string]any{"requestId": "ans-1", "feedback": "保留表头"})
	deadline = time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		st := app3.GetBridgeStatus()
		if !st.NeedsSyncPoll && st.WaitingLoops == 0 && st.ActiveLoops == 0 {
			break
		}
		time.Sleep(150 * time.Millisecond)
	}
	csvRaw, _ := os.ReadFile(filepath.Join(work, "result.csv"))
	callsRaw, _ := os.ReadFile(filepath.Join(h, "calls"))
	if string(csvRaw) != "id\nA\nC\n" || string(callsRaw) != "run\nrun\n" {
		t.Fatalf("unexpected outputs csv=%q calls=%q", string(csvRaw), string(callsRaw))
	}
	app4 := NewApp()
	app4.startup(context.Background())
	if st4 := app4.GetBridgeStatus(); st4.CanStopDaemon || st4.DaemonMode != "reused" {
		t.Fatalf("idle reused window status mismatch: %+v", st4)
	}
	if r4 := app4.RequestQuit(false); !r4.WillQuit || r4.DaemonStopped || !probeHealth(url2) {
		t.Fatalf("idle reused window quit unexpectedly stopped external companion: %+v", r4)
	}
}

