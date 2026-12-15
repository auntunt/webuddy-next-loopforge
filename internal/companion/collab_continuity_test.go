package companion

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"agentflow/internal/domain"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func jsonResp(code int, body string) *http.Response {
	w := httptest.NewRecorder()
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	w.WriteString(body)
	return w.Result()
}

func TestOutcomeLoopReceiptLegacyFallback(t *testing.T) {
	l, s, _ := loopFixture(t)
	if err := runGit(t.Context(), s.WorkspacePath, "init"); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var entries []domain.CollabEntry
	l.svc.API().http.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		var body []byte
		if r.Body != nil {
			body, _ = io.ReadAll(r.Body)
		}
		if strings.HasSuffix(r.URL.Path, "/loop-events") {
			return jsonResp(404, `{"error":"not found"}`), nil
		}
		if strings.HasSuffix(r.URL.Path, "/entries") {
			var e domain.CollabEntry
			if err := json.Unmarshal(body, &e); err == nil {
				mu.Lock()
				entries = append(entries, e)
				mu.Unlock()
			}
			return jsonResp(201, `{"id":"ce_1"}`), nil
		}
		return jsonResp(200, `{}`), nil
	})
	l.run = func(_ context.Context, s CollabLoopState) (string, error) {
		return "旧服务端回退", os.WriteFile(filepath.Join(s.WorkspacePath, "report.md"), []byte("ok"), 0600)
	}
	if _, err := l.StartLoop(s); err != nil {
		t.Fatal(err)
	}
	loopIdle(t, l, "done")
	mu.Lock()
	defer mu.Unlock()
	if len(entries) != 1 || entries[0].Kind != "fix_receipt" || entries[0].Summary != "旧服务端回退" {
		t.Fatalf("expected legacy /entries fallback, got %+v", entries)
	}
	if got := l.svc.Outbox.PendingCount("t"); got != 0 {
		t.Fatalf("expected outbox drained after fallback, got %d", got)
	}
}

func TestCollabOutboxPersistsAcrossRestartAndRetries(t *testing.T) {
	home := t.TempDir()
	t.Setenv("WEBUDDY_COMPANION_HOME", home)
	cfg := DefaultConfig()
	svc1, err := NewService(cfg)
	if err != nil {
		t.Fatal(err)
	}
	var mode atomic.Int32 // 0 = network down, 1 = 500, 2 = 200
	var seen []string
	var mu sync.Mutex
	transport := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		body, _ := io.ReadAll(r.Body)
		switch mode.Load() {
		case 0:
			return nil, errors.New("connection refused")
		case 1:
			return jsonResp(500, `{"error":"temp"}`), nil
		}
		mu.Lock()
		seen = append(seen, r.URL.Path+":"+string(body))
		mu.Unlock()
		return jsonResp(200, `{"ok":true}`), nil
	})
	svc1.API().http.Transport = transport
	if err := svc1.Outbox.Enqueue(OutboxEvent{
		ID:       "ev_1",
		TopicID:  "ct_1",
		Endpoint: "/api/collab/topics/ct_1/loop-events",
		Payload:  json.RawMessage(`{"eventId":"ev_1"}`),
	}); err != nil {
		t.Fatal(err)
	}
	// Duplicate ID must be ignored.
	_ = svc1.Outbox.Enqueue(OutboxEvent{
		ID:       "ev_1",
		TopicID:  "ct_1",
		Endpoint: "/api/collab/topics/ct_1/loop-events",
		Payload:  json.RawMessage(`{"eventId":"ev_1"}`),
	})
	if d, rem := svc1.Outbox.Flush(t.Context()); d != 0 || rem != 1 {
		t.Fatalf("offline flush want 0/1, got %d/%d", d, rem)
	}
	mode.Store(1)
	if d, rem := svc1.Outbox.Flush(t.Context()); d != 0 || rem != 1 {
		t.Fatalf("500 flush want 0/1, got %d/%d", d, rem)
	}

	// Simulate Companion restart with a new Service + Outbox sharing WEBUDDY_COMPANION_HOME.
	svc2, err := NewService(cfg)
	if err != nil {
		t.Fatal(err)
	}
	svc2.API().http.Transport = transport
	if got := svc2.Outbox.PendingCount("ct_1"); got != 1 {
		t.Fatalf("after restart want 1 pending, got %d", got)
	}
	// Permanent 400 is dropped without blocking later queued events after recovery.
	_ = svc2.Outbox.Enqueue(OutboxEvent{
		ID:       "ev_2",
		TopicID:  "ct_1",
		Endpoint: "/api/collab/topics/ct_1/loop-events",
		Payload:  json.RawMessage(`{"eventId":"ev_2"}`),
	})
	mode.Store(2)
	if d, rem := svc2.Outbox.Flush(t.Context()); d != 2 || rem != 0 {
		t.Fatalf("recovery flush want 2/0, got %d/%d", d, rem)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(seen) != 2 || !strings.Contains(seen[0], "ev_1") || !strings.Contains(seen[1], "ev_2") {
		t.Fatalf("expected FIFO delivery of ev_1, ev_2, got %v", seen)
	}
}

func TestCollabOutboxDropsPermanent4xxOnly(t *testing.T) {
	t.Setenv("WEBUDDY_COMPANION_HOME", t.TempDir())
	svc, err := NewService(DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	svc.API().http.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if strings.Contains(r.URL.Path, "bad") {
			return jsonResp(400, `{"error":"invalid"}`), nil
		}
		if strings.Contains(r.URL.Path, "limit") {
			return jsonResp(429, `{"error":"rate limit"}`), nil
		}
		return jsonResp(200, `{}`), nil
	})
	_ = svc.Outbox.Enqueue(OutboxEvent{ID: "e1", TopicID: "t", Endpoint: "/bad", Payload: json.RawMessage(`{}`)})
	_ = svc.Outbox.Enqueue(OutboxEvent{ID: "e2", TopicID: "t", Endpoint: "/limit", Payload: json.RawMessage(`{}`)})
	d, rem := svc.Outbox.Flush(t.Context())
	if d != 0 || rem != 1 {
		t.Fatalf("want 400 dropped and 429 retained (0/1), got %d/%d", d, rem)
	}
}

func TestRecoverLoopsFlushesOutboxForDoneLoop(t *testing.T) {
	home := t.TempDir()
	t.Setenv("WEBUDDY_COMPANION_HOME", home)
	cfg := DefaultConfig()
	dir := t.TempDir()
	svc, err := NewService(cfg)
	if err != nil {
		t.Fatal(err)
	}
	var delivered atomic.Int32
	svc.API().http.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if strings.HasSuffix(r.URL.Path, "/loop-events") {
			delivered.Add(1)
		}
		return jsonResp(200, `{}`), nil
	})
	doneState := CollabLoopState{ID: "loop_done", TopicID: "t", WorkspacePath: dir, Status: "done", Round: 1, Tool: "codex"}
	raw, _ := json.Marshal([]CollabLoopState{doneState})
	if err := os.WriteFile(svc.Loops.path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := svc.Outbox.Enqueue(OutboxEvent{
		ID:       "loop:L1:verified",
		TopicID:  "t",
		Endpoint: "/api/collab/topics/t/loop-events",
		Payload:  json.RawMessage(`{"eventId":"loop:L1:verified","kind":"outcome","status":"review"}`),
	}); err != nil {
		t.Fatal(err)
	}
	if err := svc.Loops.RecoverLoops(t.Context()); err != nil {
		t.Fatal(err)
	}
	for until := time.Now().Add(3 * time.Second); time.Now().Before(until); {
		if delivered.Load() >= 1 && svc.Outbox.PendingCount("t") == 0 {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("expected RecoverLoops to flush pending outbox for done loop, delivered=%d pending=%d", delivered.Load(), svc.Outbox.PendingCount("t"))
}

func TestPollCollabCommandsReplyAndContinueIdempotent(t *testing.T) {
	l, s, _ := loopFixture(t)
	l.svc.cfg.ServerURL = "http://127.0.0.1:9999"
	l.svc.cfg.DeviceID = "dev_a"
	l.svc.cfg.DeviceName = "Device A"
	var runCount atomic.Int32
	var seenPrompts []string
	var mu sync.Mutex
	l.run = func(_ context.Context, st CollabLoopState) (string, error) {
		n := runCount.Add(1)
		mu.Lock()
		seenPrompts = append(seenPrompts, st.GoalPrompt)
		mu.Unlock()
		if n == 1 {
			return "waiting_human: 空结果要保留表头吗？", nil
		}
		return "done", nil
	}
	var queueMu sync.Mutex
	var queued []domain.CollabCommand
	var acks []string
	l.svc.API().http.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		var body []byte
		if r.Body != nil {
			body, _ = io.ReadAll(r.Body)
		}
		if r.URL.Path == "/api/collab/commands/claim" {
			queueMu.Lock()
			out := queued
			queued = nil
			queueMu.Unlock()
			raw, _ := json.Marshal(map[string]any{"ok": true, "commands": out})
			return jsonResp(200, string(raw)), nil
		}
		if strings.HasSuffix(r.URL.Path, "/ack") {
			queueMu.Lock()
			acks = append(acks, r.URL.Path+":"+string(body))
			queueMu.Unlock()
			return jsonResp(200, `{"ok":true}`), nil
		}
		return jsonResp(200, `{"ok":true}`), nil
	})
	if _, err := l.StartLoop(s); err != nil {
		t.Fatal(err)
	}
	paused := loopIdle(t, l, "waiting_human")
	if paused.Round != 1 {
		t.Fatalf("want round 1, got %d", paused.Round)
	}

	// Enqueue reply command twice with same RequestID (simulate duplicate claim).
	replyCmd := domain.CollabCommand{
		ID: "cmd_r1", TopicID: "t", RequestID: "req_reply_1", Kind: "reply",
		TargetDeviceID: "dev_a", TargetRound: 1, QuestionID: "q_1", PayloadMarkdown: "空结果也保留表头",
	}
	queueMu.Lock()
	queued = []domain.CollabCommand{replyCmd, replyCmd}
	queueMu.Unlock()
	l.svc.PollCollabCommands(t.Context())
	afterReply := loopIdle(t, l, "done")
	if afterReply.Round != 1 || runCount.Load() != 2 {
		t.Fatalf("reply should resume round 1 once; round=%d runs=%d", afterReply.Round, runCount.Load())
	}

	// Enqueue continue command (round 2).
	contCmd := domain.CollabCommand{
		ID: "cmd_c1", TopicID: "t", RequestID: "req_cont_1", Kind: "continue",
		TargetDeviceID: "dev_a", TargetRound: 1, PayloadMarkdown: "请补充空表测试",
		MetaJSON: `{"contextVersion":2,"ruleRefs":[{"id":"skb_1","version":1,"title":"仅导出已核验结果"}]}`,
	}
	queueMu.Lock()
	queued = []domain.CollabCommand{contCmd}
	queueMu.Unlock()
	l.svc.PollCollabCommands(t.Context())
	afterCont := loopIdle(t, l, "done")
	if afterCont.Round != 2 || runCount.Load() != 3 {
		t.Fatalf("continue should advance to round 2 once; round=%d runs=%d", afterCont.Round, runCount.Load())
	}
	mu.Lock()
	defer mu.Unlock()
	if !strings.Contains(seenPrompts[1], "空结果也保留表头") {
		t.Fatalf("reply missing from prompt: %s", seenPrompts[1])
	}
	if !strings.Contains(seenPrompts[2], "请补充空表测试") || !strings.Contains(seenPrompts[2], "skb_1@v1") {
		t.Fatalf("continue feedback or rule ref missing: %s", seenPrompts[2])
	}
	queueMu.Lock()
	defer queueMu.Unlock()
	if len(acks) < 2 {
		t.Fatalf("expected acks for reply and continue, got %v", acks)
	}
}

func TestDropCollabTopicConflict(t *testing.T) {
	l, s, _ := loopFixture(t)
	l.svc.API().http.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		return jsonResp(200, `{"topic":{"id":"t","slug":"demo","projectId":"project","updatedAt":"2026-12-15T01:10:00Z","contextVersion":2,"docMarkdown":"V2"}}`), nil
	})
	_, err := l.svc.DropCollabTopic(t.Context(), CollabDropRequest{
		TopicID:                "t",
		WorkspacePath:          s.WorkspacePath,
		ExpectedUpdatedAt:      "2026-12-15T01:00:00Z",
		ExpectedContextVersion: 1,
	})
	if !errors.Is(err, errCollabTopicConflict) {
		t.Fatalf("expected errCollabTopicConflict, got %v", err)
	}
	// Matching version succeeds.
	if _, err := l.svc.DropCollabTopic(t.Context(), CollabDropRequest{
		TopicID:                "t",
		WorkspacePath:          s.WorkspacePath,
		ExpectedUpdatedAt:      "2026-12-15T01:10:00Z",
		ExpectedContextVersion: 2,
	}); err != nil {
		t.Fatalf("unexpected error on matching version: %v", err)
	}
}

func TestPreflightLoopChecksToolAndVerifyCmd(t *testing.T) {
	dir := t.TempDir()
	origLookup := lookupBinary
	t.Cleanup(func() { lookupBinary = origLookup })
	lookupBinary = func(string) string { return "" }
	if err := PreflightLoop(CollabLoopState{WorkspacePath: dir, Tool: "codex"}); err == nil || !strings.Contains(err.Error(), "codex") {
		t.Fatalf("expected missing codex error, got %v", err)
	}
	if err := PreflightLoop(CollabLoopState{WorkspacePath: dir, Tool: "unknown"}); err == nil || !strings.Contains(err.Error(), "不支持") {
		t.Fatalf("expected unsupported tool error, got %v", err)
	}
	lookupBinary = func(name string) string {
		if name == "codex" {
			return "/usr/local/bin/codex"
		}
		return ""
	}
	if err := PreflightLoop(CollabLoopState{WorkspacePath: dir, Tool: "codex", VerifyCmd: "definitely-missing-verifier --all"}); err == nil || !strings.Contains(err.Error(), "验证命令") {
		t.Fatalf("expected missing verify command error, got %v", err)
	}
	if err := PreflightLoop(CollabLoopState{WorkspacePath: dir, Tool: "codex", VerifyCmd: "./missing-script.sh"}); err == nil || !strings.Contains(err.Error(), "验证命令") {
		t.Fatalf("expected missing relative verify script error, got %v", err)
	}
	if err := PreflightLoop(CollabLoopState{WorkspacePath: dir, Tool: "codex", VerifyCmd: "FOO=1 echo ok"}); err != nil {
		t.Fatalf("expected builtin echo with env var to pass preflight, got %v", err)
	}
}

func TestCompanionProxiesContinuityRoutesAndDetailFields(t *testing.T) {
	l, _, _ := loopFixture(t)
	var seen []string
	var mu sync.Mutex
	l.svc.API().http.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		mu.Lock()
		seen = append(seen, r.Method+" "+r.URL.RequestURI())
		mu.Unlock()
		switch {
		case r.Method == "GET" && r.URL.Path == "/api/collab/topics/ct_1":
			return jsonResp(200, `{"topic":{"id":"ct_1","title":"demo","contextVersion":2},"sources":[],"entries":[],"questions":[{"questionId":"q1","status":"open","prompt":"保留表头？"}],"commands":[{"id":"cmd_1","kind":"continue","status":"queued"}],"rules":[{"id":"skb_1","version":1,"title":"仅导出已核验"}],"linkedIssue":{"id":"iss_ct_1","key":"EXP-1","status":"in_progress"},"latestRun":{"id":"cdr_1","round":1,"status":"waiting_human"},"notificationConfigured":false}`), nil
		case r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/dispatch"):
			return jsonResp(409, `{"code":"topic_conflict","error":"文档已更新"}`), nil
		default:
			return jsonResp(200, `{"ok":true,"deliveryState":"queued_for_offline_device"}`), nil
		}
	})
	h := NewServer(l.svc)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/api/collab/topics/ct_1", nil))
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"questionId":"q1"`) || !strings.Contains(w.Body.String(), `"linkedIssue"`) || !strings.Contains(w.Body.String(), `"notificationConfigured":false`) {
		t.Fatalf("detail proxy stripped fields: %d %s", w.Code, w.Body.String())
	}
	w = httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("POST", "/api/collab/topics/ct_1/dispatch", strings.NewReader(`{"tool":"codex"}`)))
	if w.Code != 409 || !strings.Contains(w.Body.String(), `"topic_conflict"`) {
		t.Fatalf("dispatch proxy lost 409 conflict: %d %s", w.Code, w.Body.String())
	}
	for _, tc := range [][2]string{
		{"POST", "/api/collab/topics/ct_1/follow-up"},
		{"POST", "/api/collab/topics/ct_1/questions/q1/reply"},
		{"POST", "/api/collab/topics/ct_1/rules/promote"},
		{"POST", "/api/collab/topics/ct_1/handoff"},
		{"GET", "/api/collab/topics/ct_1/rules?q=export"},
		{"GET", "/api/collab/inbox?projectId=p1"},
	} {
		var body io.Reader
		if tc[0] == "POST" {
			body = strings.NewReader(`{"feedback":"x","reply":"y"}`)
		}
		req := httptest.NewRequest(tc[0], tc[1], body)
		rw := httptest.NewRecorder()
		h.ServeHTTP(rw, req)
		if rw.Code != 200 {
			t.Fatalf("%s %s -> %d %s", tc[0], tc[1], rw.Code, rw.Body.String())
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if len(seen) != 8 {
		t.Fatalf("expected 8 proxied calls, got %d: %v", len(seen), seen)
	}
}
