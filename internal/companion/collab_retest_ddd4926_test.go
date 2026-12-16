package companion

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"agentflow/internal/domain"
)

func TestRetestDdd4926AuthorityFencingAndStrictPaths(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("WEBUDDY_COMPANION_HOME", filepath.Join(dir, "home"))
	ws := filepath.Join(dir, "ws")
	if err := os.MkdirAll(filepath.Join(ws, "scratch"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, "scratch", "export.csv"), []byte("wrong\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, "月报2026.csv"), []byte("ok\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Strict path check: scratch/export.csv must NOT satisfy reports/export.csv.
	sPath := CollabLoopState{
		WorkspacePath:    ws,
		ExpectedFiles:    []string{"reports/export.csv"},
		HasExpectedFiles: true,
	}
	_, missing, _, err := checkLoopDeliverables(sPath, []OutcomeFile{{Path: "scratch/export.csv", Change: "added"}}, false, true)
	if err == nil || len(missing) != 1 || missing[0] != "reports/export.csv" {
		t.Fatalf("expected missing reports/export.csv, got err=%v missing=%v", err, missing)
	}

	// Chinese mixed filename must match exactly (never demand 2026.csv).
	sCN := CollabLoopState{
		WorkspacePath:    ws,
		ExpectedFiles:    []string{"月报2026.csv"},
		HasExpectedFiles: true,
	}
	if _, missing, _, err := checkLoopDeliverables(sCN, []OutcomeFile{{Path: "月报2026.csv", Change: "added"}}, false, true); err != nil || len(missing) != 0 {
		t.Fatalf("expected 月报2026.csv to pass, got err=%v missing=%v", err, missing)
	}

	// Helper to build a service backed by a controllable server authority response.
	newSvc := func(homeName string, rt func(*http.Request) (*http.Response, error)) (*Service, *atomic.Int32) {
		t.Setenv("WEBUDDY_COMPANION_HOME", filepath.Join(dir, homeName))
		cfg := DefaultConfig()
		cfg.ServerURL = "http://mock.local"
		cfg.APIToken = "tok"
		cfg.DeviceID = "dev_a"
		cfg.DeviceName = "设备 A"
		svc, err := NewService(cfg)
		if err != nil {
			t.Fatalf("NewService: %v", err)
		}
		svc.API().http.Transport = roundTripFunc(rt)
		var runs atomic.Int32
		svc.Loops.skipPreflight = true
		svc.Loops.run = func(_ context.Context, _ CollabLoopState) (string, error) {
			runs.Add(1)
			return "ok", nil
		}
		svc.Loops.verify = func(_ context.Context, _ CollabLoopState) (string, error) {
			return "PASS", nil
		}
		return svc, &runs
	}

	// 1. Handed off to dev_c -> RecoverLoops retires loop without calling run.
	svc1, runs1 := newSvc("h-revoked", func(r *http.Request) (*http.Response, error) {
		if r.Method == http.MethodGet && r.URL.Path == "/api/collab/topics/t_ho" {
			raw, _ := json.Marshal(CollabTopicDetail{
				Topic: domain.CollabTopic{ID: "t_ho", Status: "active", ExecutorDeviceID: "dev_c", ActiveRound: 2},
			})
			return jsonResp(200, string(raw)), nil
		}
		return jsonResp(200, `{"ok":true}`), nil
	})
	seed := CollabLoopState{
		ID: "loop_1", TopicID: "t_ho", DeviceID: "dev_a", CommandID: "cmd_1", Round: 1,
		WorkspacePath: ws, Tool: "codex", GoalPrompt: "test", Status: "running", Attempt: 1, MaxAttempts: 3, MaxDurationSec: 600,
	}
	if err := svc1.Loops.save(&seed); err != nil {
		t.Fatal(err)
	}
	if err := svc1.Loops.RecoverLoops(t.Context()); err != nil {
		t.Fatal(err)
	}
	got := svc1.Loops.Get("t_ho")
	if got == nil || got.Status != "cancelled" || got.WaitReason != "superseded_handoff" {
		t.Fatalf("expected retired loop, got %+v", got)
	}
	if runs1.Load() != 0 {
		t.Fatalf("expected 0 CLI runs after handoff, got %d", runs1.Load())
	}

	// 2. Transient network failure -> pauses queued without running, then resumes via ResumePending once server allows.
	var online atomic.Bool
	svc2, runs2 := newSvc("h-offline", func(r *http.Request) (*http.Response, error) {
		if r.Method == http.MethodGet && r.URL.Path == "/api/collab/topics/t_off" {
			if !online.Load() {
				return nil, errors.New("connection refused")
			}
			raw, _ := json.Marshal(CollabTopicDetail{
				Topic: domain.CollabTopic{ID: "t_off", Status: "active", ExecutorDeviceID: "dev_a", ActiveRound: 1},
			})
			return jsonResp(200, string(raw)), nil
		}
		return jsonResp(200, `{"ok":true}`), nil
	})
	seed2 := CollabLoopState{
		ID: "loop_2", TopicID: "t_off", DeviceID: "dev_a", CommandID: "cmd_2", Round: 1,
		WorkspacePath: ws, Tool: "codex", GoalPrompt: "test", Status: "running", Attempt: 1, MaxAttempts: 3, MaxDurationSec: 600,
	}
	if err := svc2.Loops.save(&seed2); err != nil {
		t.Fatal(err)
	}
	if err := svc2.Loops.RecoverLoops(t.Context()); err != nil {
		t.Fatal(err)
	}
	g2 := svc2.Loops.Get("t_off")
	if g2 == nil || g2.Status != "queued" || runs2.Load() != 0 {
		t.Fatalf("expected queued with 0 runs while offline, got status=%v runs=%d", g2, runs2.Load())
	}
	online.Store(true)
	svc2.Loops.ResumePending(t.Context())
	deadline := time.Now().Add(5 * time.Second)
	var done2 *CollabLoopState
	for time.Now().Before(deadline) {
		if cur := svc2.Loops.Get("t_off"); cur != nil && cur.Status == "done" {
			done2 = cur
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if done2 == nil || runs2.Load() != 1 {
		t.Fatalf("expected resume after reconnect, got status=%+v runs=%d", svc2.Loops.Get("t_off"), runs2.Load())
	}
	if !strings.Contains(got.LastError, "转交") {
		t.Fatalf("expected friendly handoff retirement reason, got %q", got.LastError)
	}
}
