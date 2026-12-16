package companion

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"agentflow/internal/domain"
)

func TestRetest75ec8cdCancelAndDeliverableContract(t *testing.T) {
	dir := t.TempDir()
	ws := filepath.Join(dir, "ws")
	if err := os.MkdirAll(ws, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		"plain1.csv":     "id\n2\n",
		"plainboth.json": `[{"id":1}]`,
		"plainboth.csv":  "id\n2\n",
		"output.json":    `[{"id":1}]`,
		"export.py":      "print(1)\n",
		"test_export.py": "assert True\n",
		"package.json":   `{"name":"x"}`,
		"销售 报表.csv":      "id\n1\n",
	} {
		if err := os.WriteFile(filepath.Join(ws, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	// 1. Pure-format JSON-only contract blocks CSV-only update and returns violatingFiles + issues.
	sPure := CollabLoopState{
		WorkspacePath:    ws,
		HasExpectedFiles: true,
		ExpectedFiles:    nil,
		OnlyExts:         []string{"json"},
		ForbiddenExts:    []string{"csv"},
	}
	_, _, viol, issues, _, err := checkLoopDeliverablesWithContract(sPure, []OutcomeFile{{Path: "plain1.csv", Change: "modified"}}, false, true)
	if err == nil || !slices.Equal(viol, []string{"plain1.csv"}) || len(issues) < 2 {
		t.Fatalf("expected csv violation + missing json, err=%v viol=%v issues=%v", err, viol, issues)
	}

	// 2. JSON + source/test/config + deleted CSV passes.
	_, miss, viol, issues, _, err := checkLoopDeliverablesWithContract(sPure, []OutcomeFile{
		{Path: "output.json", Change: "added"},
		{Path: "export.py", Change: "added"},
		{Path: "test_export.py", Change: "added"},
		{Path: "package.json", Change: "modified"},
		{Path: "plain1.csv", Change: "deleted"},
	}, false, true)
	if err != nil || len(miss) != 0 || len(viol) != 0 || len(issues) != 0 {
		t.Fatalf("expected pass with exempt source/test files, err=%v miss=%v viol=%v issues=%v", err, miss, viol, issues)
	}

	// 3. Named replacement + extra updated forbidden CSV is blocked.
	sBoth := CollabLoopState{
		WorkspacePath:    ws,
		HasExpectedFiles: true,
		ExpectedFiles:    []string{"plainboth.json"},
		OnlyExts:         []string{"json"},
		ForbiddenExts:    []string{"csv"},
	}
	_, _, viol, _, _, err = checkLoopDeliverablesWithContract(sBoth, []OutcomeFile{
		{Path: "plainboth.json", Change: "added"},
		{Path: "plainboth.csv", Change: "modified"},
	}, false, true)
	if err == nil || !slices.Equal(viol, []string{"plainboth.csv"}) {
		t.Fatalf("expected plainboth.csv blocked, err=%v viol=%v", err, viol)
	}

	// 4. Quoted filename with space matches cleanly.
	sSpace := CollabLoopState{
		WorkspacePath:    ws,
		HasExpectedFiles: true,
		ExpectedFiles:    []string{"销售 报表.csv"},
	}
	if _, miss, _, _, _, err := checkLoopDeliverablesWithContract(sSpace, []OutcomeFile{{Path: "销售 报表.csv", Change: "added"}}, false, true); err != nil || len(miss) != 0 {
		t.Fatalf("expected spaced filename to pass, err=%v miss=%v", err, miss)
	}

	// 5. CancelLoopAndWait cancels active worker, waits for exit, and emits zero cancelled loop-events when silent.
	t.Setenv("WEBUDDY_COMPANION_HOME", filepath.Join(dir, "home"))
	cfg := DefaultConfig()
	cfg.ServerURL = "http://mock.local"
	cfg.APIToken = "tok"
	cfg.DeviceID = "dev_a"
	cfg.DeviceName = "设备 A"
	svc, err := NewService(cfg)
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	var loopEventsPosted atomic.Int32
	svc.API().http.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/api/collab/topics/t_cancel/loop-events" {
			loopEventsPosted.Add(1)
		}
		return jsonResp(200, `{"ok":true}`), nil
	})
	started := make(chan struct{})
	var exited atomic.Bool
	svc.Loops.skipPreflight = true
	svc.Loops.run = func(ctx context.Context, _ CollabLoopState) (string, error) {
		close(started)
		<-ctx.Done()
		time.Sleep(40 * time.Millisecond)
		exited.Store(true)
		return "", ctx.Err()
	}
	svc.Loops.verify = func(_ context.Context, _ CollabLoopState) (string, error) {
		return "PASS", nil
	}
	if _, err := svc.Loops.StartLoop(CollabLoopState{
		TopicID: "t_cancel", RequestID: "req_1", WorkspacePath: ws, Tool: "codex", GoalPrompt: "run",
	}); err != nil {
		t.Fatalf("StartLoop: %v", err)
	}
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("worker did not start")
	}
	beforeEvents := loopEventsPosted.Load()
	st, err := svc.Loops.CancelLoopAndWait(t.Context(), "t_cancel", "任务已转交", true)
	if err != nil {
		t.Fatalf("CancelLoopAndWait: %v", err)
	}
	if !exited.Load() {
		t.Fatal("expected worker goroutine to exit before CancelLoopAndWait returned")
	}
	if st.Status != "cancelled" || st.WaitReason != "superseded_handoff" {
		t.Fatalf("expected superseded_handoff retired state, got %+v", st)
	}
	if loopEventsPosted.Load() != beforeEvents {
		t.Fatalf("silent cancel must not post extra loop-events, got %d -> %d", beforeEvents, loopEventsPosted.Load())
	}

	// 6. Silent CancelLoopAndWait on unknown topic succeeds (so handoff cancel ack is never rejected).
	if _, err := svc.Loops.CancelLoopAndWait(t.Context(), "t_missing", "任务已转交", true); err != nil {
		t.Fatalf("expected nil for missing loop on silent cancel, got %v", err)
	}
	_ = domain.CollabCommand{}
}
