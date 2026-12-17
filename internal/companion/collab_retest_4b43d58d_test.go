package companion

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"agentflow/internal/domain"
)

func TestRetest4b43d58dHealthWaitingHumanAndNeedsSyncPoll(t *testing.T) {
	t.Setenv("WEBUDDY_COMPANION_HOME", t.TempDir())
	t.Setenv("WEBUDDY_COMPANION_DISABLE_KEYRING", "1")

	l, s, _ := loopFixture(t)
	defer l.svc.PTYs.CloseAll()

	var runCount atomic.Int32
	l.run = func(_ context.Context, st CollabLoopState) (string, error) {
		if runCount.Add(1) == 1 {
			return "waiting_human: 空表时需要保留表头吗？", nil
		}
		return "done", nil
	}
	l.svc.API().http.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		return jsonResp(200, `{"ok":true}`), nil
	})

	ts := httptest.NewServer(NewServer(l.svc))
	defer ts.Close()

	readHealth := func() struct {
		OK               bool   `json:"ok"`
		Service          string `json:"service"`
		ActiveLoops      int    `json:"activeLoops"`
		WaitingLoops     int    `json:"waitingLoops"`
		NeedsSyncPoll    bool   `json:"needsSyncPoll"`
		PendingSyncCount int    `json:"pendingSyncCount"`
	} {
		resp, err := http.Get(ts.URL + "/api/health")
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var body struct {
			OK               bool   `json:"ok"`
			Service          string `json:"service"`
			ActiveLoops      int    `json:"activeLoops"`
			WaitingLoops     int    `json:"waitingLoops"`
			NeedsSyncPoll    bool   `json:"needsSyncPoll"`
			PendingSyncCount int    `json:"pendingSyncCount"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		return body
	}

	if _, err := l.StartLoop(s); err != nil {
		t.Fatal(err)
	}
	st := loopIdle(t, l, "waiting_human")
	if st.HumanQuestion == "" {
		t.Fatalf("expected waiting_human question, got %+v", st)
	}
	// ActiveCount remains strictly queued|running|verifying, while WaitingHumanCount/NeedsSyncPoll reflect waiting_human.
	if got := l.ActiveCount(); got != 0 {
		t.Fatalf("ActiveCount=%d, want 0", got)
	}
	if got := l.WaitingHumanCount(); got != 1 {
		t.Fatalf("WaitingHumanCount=%d, want 1", got)
	}
	if !l.NeedsSyncPoll() {
		t.Fatal("NeedsSyncPoll=false while waiting_human")
	}

	l.svc.Outbox.Flush(t.Context())
	h := readHealth()
	if !h.OK || h.Service != "webuddy-companion" || h.ActiveLoops != 0 || h.WaitingLoops != 1 || !h.NeedsSyncPoll || h.PendingSyncCount != 0 {
		t.Fatalf("unexpected health in waiting_human: %+v", h)
	}

	// Simulate an older historical waiting_human loop + current done loop on the same topic.
	s2 := s
	s2.RequestID = "start-second-loop"
	if _, err := l.StartLoop(s2); err != nil {
		t.Fatal(err)
	}
	done := loopIdle(t, l, "done")
	if done.Status != "done" {
		t.Fatalf("expected done, got %+v", done)
	}
	if got := l.WaitingHumanCount(); got != 0 {
		t.Fatalf("WaitingHumanCount=%d after newer loop done, want 0", got)
	}
	if l.NeedsSyncPoll() {
		t.Fatal("NeedsSyncPoll=true after latest loop done")
	}
	hDone := readHealth()
	if hDone.ActiveLoops != 0 || hDone.WaitingLoops != 0 || hDone.NeedsSyncPoll {
		t.Fatalf("expected idle health after done, got %+v", hDone)
	}
}

func TestRetest4b43d58dWaitingHumanRecoverAuthorityAndDuplicateReply(t *testing.T) {
	t.Setenv("WEBUDDY_COMPANION_HOME", t.TempDir())
	t.Setenv("WEBUDDY_COMPANION_DISABLE_KEYRING", "1")

	l, s, _ := loopFixture(t)
	l.svc.cfg.ServerURL = "http://127.0.0.1:9999"
	l.svc.cfg.DeviceID = "dev_a"
	s.CommandID = "cmd_srv_1"
	s.Round = 1

	var runCount atomic.Int32
	l.run = func(_ context.Context, st CollabLoopState) (string, error) {
		if runCount.Add(1) == 1 {
			return "waiting_human: 空表时需要保留表头吗？", nil
		}
		if err := os.WriteFile(filepath.Join(st.WorkspacePath, "result.csv"), []byte("id\nA\nC\n"), 0o600); err != nil {
			return "", err
		}
		return "done", nil
	}

	var mu sync.Mutex
	topicOwner := "dev_a"
	topicStatus := "active"
	var queued []domain.CollabCommand
	var events []map[string]any

	l.svc.API().http.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		var body []byte
		if r.Body != nil {
			body, _ = io.ReadAll(r.Body)
		}
		if r.URL.Path == "/api/collab/topics/"+s.TopicID {
			mu.Lock()
			resp := map[string]any{
				"ok": true,
				"topic": map[string]any{
					"id":               s.TopicID,
					"status":           topicStatus,
					"executorDeviceId": topicOwner,
					"activeRound":      1,
				},
			}
			mu.Unlock()
			raw, _ := json.Marshal(resp)
			return jsonResp(200, string(raw)), nil
		}
		if r.URL.Path == "/api/collab/commands/claim" {
			mu.Lock()
			out := queued
			queued = nil
			mu.Unlock()
			raw, _ := json.Marshal(map[string]any{"ok": true, "commands": out})
			return jsonResp(200, string(raw)), nil
		}
		if strings.HasSuffix(r.URL.Path, "/loop-events") {
			var ev map[string]any
			if json.Unmarshal(body, &ev) == nil {
				mu.Lock()
				events = append(events, ev)
				mu.Unlock()
			}
		}
		return jsonResp(200, `{"ok":true}`), nil
	})

	if _, err := l.StartLoop(s); err != nil {
		t.Fatal(err)
	}
	w := loopIdle(t, l, "waiting_human")

	// Restart recovery while authority still belongs to dev_a keeps waiting_human intact.
	svc2, err := NewService(l.svc.cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer svc2.PTYs.CloseAll()
	svc2.API().http.Transport = l.svc.API().http.Transport
	svc2.Loops.path = l.path
	if err := svc2.Loops.RecoverLoops(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := svc2.Loops.WaitingHumanCount(); got != 1 || !svc2.Loops.NeedsSyncPoll() {
		t.Fatalf("expected waiting_human preserved after recovery while owned, waiting=%d poll=%v", got, svc2.Loops.NeedsSyncPoll())
	}

	// Duplicate reply command delivery executes exactly once more (total calls == 2).
	cmd := domain.CollabCommand{
		ID:              "cmd_reply_1",
		TopicID:         s.TopicID,
		RequestID:       "req_reply_1",
		Kind:            "reply",
		TargetRound:     1,
		QuestionID:      w.QuestionID,
		PayloadMarkdown: "请保留表头。",
	}
	mu.Lock()
	queued = []domain.CollabCommand{cmd, cmd}
	mu.Unlock()
	applied := l.svc.PollCollabCommands(t.Context())
	if applied != 2 {
		t.Fatalf("expected duplicate reply command with same requestId to ack idempotently (applied=%d)", applied)
	}
	done := loopIdle(t, l, "done")
	if done.Status != "done" {
		t.Fatalf("expected done, got %+v", done)
	}
	if runCount.Load() != 2 {
		t.Fatalf("expected total CLI calls=2 (1 question + 1 reply resume), got %d", runCount.Load())
	}

	// Offline handoff to dev_b while loop is waiting_human retires it cleanly on RecoverLoops.
	s3 := s
	s3.RequestID = "start-handoff-check"
	if _, err := l.StartLoop(s3); err != nil {
		t.Fatal(err)
	}
	// Reset run function to enter waiting_human once more for handoff test.
	l.CancelLoop(s3.TopicID)
	runCount.Store(0)
	s4 := s
	s4.RequestID = "start-handoff-waiting"
	s4.CommandID = "cmd_srv_2"
	if _, err := l.StartLoop(s4); err != nil {
		t.Fatal(err)
	}
	_ = loopIdle(t, l, "waiting_human")

	// Handoff cancel (silent=true) retires waiting_human cleanly without emitting a spurious cancelled event.
	mu.Lock()
	events = nil
	mu.Unlock()
	retired, err := l.CancelLoopAndWait(t.Context(), s.TopicID, "任务已转交", true)
	if err != nil {
		t.Fatalf("CancelLoopAndWait: %v", err)
	}
	if retired.Status != "cancelled" || retired.WaitReason != "superseded_handoff" || l.WaitingHumanCount() != 0 || l.NeedsSyncPoll() {
		t.Fatalf("unexpected state after silent handoff cancel: %+v", retired)
	}
	mu.Lock()
	for _, ev := range events {
		if ev["kind"] == "cancelled" {
			mu.Unlock()
			t.Fatalf("silent handoff cancel should not emit cancelled event: %+v", ev)
		}
	}
	mu.Unlock()

	// Offline handoff detection in RecoverLoops when waiting_human was persisted on disk before handoff.
	runCount.Store(0)
	s5 := s
	s5.RequestID = "start-offline-handoff"
	s5.CommandID = "cmd_srv_3"
	if _, err := l.StartLoop(s5); err != nil {
		t.Fatal(err)
	}
	_ = loopIdle(t, l, "waiting_human")

	mu.Lock()
	topicOwner = "dev_b"
	mu.Unlock()
	svc3, err := NewService(l.svc.cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer svc3.PTYs.CloseAll()
	svc3.API().http.Transport = l.svc.API().http.Transport
	svc3.Loops.path = l.path
	if err := svc3.Loops.RecoverLoops(t.Context()); err != nil {
		t.Fatal(err)
	}
	if svc3.Loops.WaitingHumanCount() != 0 || svc3.Loops.NeedsSyncPoll() {
		t.Fatalf("expected offline handoff to retire waiting_human on recovery, waiting=%d poll=%v", svc3.Loops.WaitingHumanCount(), svc3.Loops.NeedsSyncPoll())
	}
}
