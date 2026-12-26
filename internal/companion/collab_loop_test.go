package companion

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// Exercise the real client and Gin routes without opening sockets.
type loopUpstream struct {
	mu    sync.Mutex
	calls []string
}

func (u *loopUpstream) RoundTrip(r *http.Request) (*http.Response, error) {
	var body []byte
	if r.Body != nil {
		body, _ = io.ReadAll(r.Body)
		r.Body.Close()
	}
	u.mu.Lock()
	u.calls = append(u.calls, r.Method+" "+r.URL.Path+" "+string(body))
	u.mu.Unlock()
	w := httptest.NewRecorder()
	if r.Method == "GET" {
		if r.URL.Path == "/api/repositories" {
			w.WriteString(`[]`)
		} else {
			w.WriteString(`{"workItem":{"id":"t","key":"demo","projectId":"project","status":"completed","intentMarkdown":"goal"}}`)
		}
	} else {
		if strings.HasSuffix(r.URL.Path, "/entries") {
			w.WriteHeader(http.StatusCreated)
		}
		w.WriteString("{}")
	}
	return w.Result(), nil
}
func (u *loopUpstream) log() string {
	u.mu.Lock()
	defer u.mu.Unlock()
	return strings.Join(u.calls, "\n")
}

func loopFixture(t *testing.T) (*CollabLoops, CollabLoopState, *loopUpstream) {
	t.Helper()
	t.Setenv("WEBUDDY_COMPANION_HOME", t.TempDir())
	cfg := DefaultConfig()
	dir := t.TempDir()
	cfg.RepoPaths["project"] = dir
	svc, err := NewService(cfg)
	if err != nil {
		t.Fatal(err)
	}
	u := &loopUpstream{}
	svc.API().http.Transport = u
	l := svc.Loops
	l.ctx = t.Context()
	l.run = func(_ context.Context, s CollabLoopState) (string, error) {
		if s.Status != "running" || l.Get("t").Status != "running" {
			t.Error("missing running transition")
		}
		return "executed", nil
	}
	l.verify = func(_ context.Context, s CollabLoopState) (string, error) {
		if s.Status != "verifying" || l.Get("t").Status != "verifying" {
			t.Error("missing verifying transition")
		}
		return "passed", nil
	}
	return l, CollabLoopState{TopicID: "t", WorktreeID: "wt", WorkspacePath: dir, GoalPrompt: "goal", RequestID: "start"}, u
}

func loopIdle(t *testing.T, l *CollabLoops, status string) CollabLoopState {
	t.Helper()
	for until := time.Now().Add(4 * time.Second); time.Now().Before(until); {
		l.mu.Lock()
		s := l.find("t", "")
		idle := len(l.workers) == 0
		l.mu.Unlock()
		if idle && s.Status == status {
			return s
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("want %s, got %+v", status, l.Get("t"))
	return CollabLoopState{}
}
func loopPost(t *testing.T, h http.Handler, path, body string) CollabLoopState {
	t.Helper()
	req := httptest.NewRequest("POST", "/api/v1/work-items/t/"+path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	var out struct {
		Loop CollabLoopState
		Woke bool
	}
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &out) != nil || out.Loop.ID == "" || path == "drop" && !out.Woke {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	return out.Loop
}

func TestCollabLoopDone(t *testing.T) {
	l, s, u := loopFixture(t)
	got, err := l.StartLoop(s)
	if err != nil || got.Status != "queued" || got.MaxAttempts != 3 || got.MaxDurationSec != 1800 {
		t.Fatal(got, err)
	}
	end := loopIdle(t, l, "done")
	if end.Attempt != 1 || end.LastEvidence != "passed" || end.LeaseID != "" || !strings.Contains(u.log(), "POST /api/v1/work-items/t/entries") || !strings.Contains(u.log(), "验证通过") {
		t.Fatal(end, u.log())
	}
}

func TestCollabLoopRepair(t *testing.T) {
	l, s, _ := loopFixture(t)
	l.run = func(_ context.Context, s CollabLoopState) (string, error) {
		if s.Attempt == 2 && !strings.Contains(s.GoalPrompt, "missing file") {
			t.Error(s.GoalPrompt)
		}
		return "", nil
	}
	l.verify = func(_ context.Context, s CollabLoopState) (string, error) {
		if s.Attempt == 1 {
			return "missing file", errors.New("failed")
		}
		return "passed", nil
	}
	if _, err := l.StartLoop(s); err != nil {
		t.Fatal(err)
	}
	if end := loopIdle(t, l, "done"); end.Attempt != 2 || end.LastError != "" {
		t.Fatal(end)
	}
}

func TestCollabLoopWait(t *testing.T) {
	for _, tc := range []struct {
		name         string
		max, attempt int
		reason       string
	}{
		{"budget", 1, 1, "预算"}, {"repeat", 11, 2, "相同错误"}, {"accept", 3, 1, "验收"}, {"decision", 3, 1, "人工确认"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l, s, u := loopFixture(t)
			s.MaxAttempts = tc.max
			s.RequireHumanAcceptance = tc.name == "accept"
			if !s.RequireHumanAcceptance {
				l.verify = func(context.Context, CollabLoopState) (string, error) {
					if tc.name == "decision" {
						return "", errLoopDecision
					}
					return "mismatch", errors.New("failed")
				}
			}
			if _, err := l.StartLoop(s); err != nil {
				t.Fatal(err)
			}
			end := loopIdle(t, l, "waiting_human")
			if end.MaxAttempts > 10 || end.Attempt != tc.attempt || !strings.Contains(end.HumanQuestion, tc.reason) || !strings.Contains(u.log(), `"stance":"question"`) {
				t.Fatal(end, u.log())
			}
		})
	}
}

func TestCollabLoopContinue(t *testing.T) {
	for _, active := range []bool{false, true} {
		t.Run(map[bool]string{false: "done", true: "running"}[active], func(t *testing.T) {
			l, s, u := loopFixture(t)
			h := NewServer(l.svc)
			var count atomic.Int32
			started, release := make(chan struct{}), make(chan struct{})
			l.run = func(ctx context.Context, s CollabLoopState) (string, error) {
				if count.Add(1) == 1 {
					close(started)
					select {
					case <-release:
					case <-ctx.Done():
					}
				} else if !strings.Contains(s.GoalPrompt, "change") {
					t.Error(s.GoalPrompt)
				}
				return "", nil
			}
			if _, err := l.StartLoop(s); err != nil {
				t.Fatal(err)
			}
			select {
			case <-started:
			case <-time.After(3 * time.Second):
				t.Fatal("not started")
			}
			if !active {
				close(release)
				loopIdle(t, l, "done")
			}
			body := `{"candidateId":"c","requestId":"edit","feedback":"change"}`
			next := loopPost(t, h, "loop/continue", body)
			if !next.active() || len(next.PendingFeedback) != 1 {
				t.Fatal(next)
			}
			loopPost(t, h, "loop/continue", body)
			if active {
				close(release)
			}
			end := loopIdle(t, l, "done")
			log := u.log()
			if count.Load() != 2 || len(end.PendingFeedback) != 0 || !strings.Contains(log, `"stance":"disagree"`) || !strings.Contains(log, `PATCH /api/v1/work-items/t`) {
				t.Fatal(end, log)
			}
		})
	}
}

func TestCollabLoopIdempotenceAndCancel(t *testing.T) {
	l, s, _ := loopFixture(t)
	var calls atomic.Int32
	started := make(chan struct{})
	l.run = func(ctx context.Context, _ CollabLoopState) (string, error) {
		if calls.Add(1) == 1 {
			close(started)
		}
		<-ctx.Done()
		return "", ctx.Err()
	}
	l.svc.Worktrees.entries["wt"] = WorktreeEntry{ID: "wt", Path: s.WorkspacePath}
	h := NewServer(l.svc)
	first := loopPost(t, h, "loop/start", `{"goalPrompt":"goal","requestId":"start","worktreeId":"wt"}`)
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("not started")
	}
	var wg sync.WaitGroup
	for i := 0; i < 12; i++ {
		wg.Go(func() {
			l.svc.PTYs.OnSessionExit("session", "wt", 0)
			if i%2 == 0 {
				s := s
				s.RequestID = "other"
				if got, err := l.StartLoop(s); err != nil || got.ID != first.ID {
					t.Error(got, err)
				}
				return
			}
			if got, err := l.StartLoop(s); err != nil || got.ID != first.ID {
				t.Error(got, err)
			}
		})
	}
	wg.Wait()
	cur := l.Get("t")
	cancelBody, _ := json.Marshal(CancelLoopGuard{
		ExpectedGuard:        cur.GuardToken,
		ExpectedStateVersion: cur.StateVersion,
		ExpectedLoopID:       cur.ID,
		ExpectedRound:        cur.Round,
	})
	loopPost(t, h, "loop/cancel", string(cancelBody))
	end := loopIdle(t, l, "cancelled")
	if end.LeaseID != "" || calls.Load() != 1 {
		t.Fatal(end, calls.Load())
	}
	if got, err := l.StartLoop(s); err != nil || got.Status != "cancelled" {
		t.Fatal(got, err)
	}
}

func TestCollabLoopRecover(t *testing.T) {
	for _, status := range []string{"queued", "running", "verifying", "done", "failed", "cancelled", "waiting_human", "exhausted"} {
		t.Run(status, func(t *testing.T) {
			l, s, _ := loopFixture(t)
			s.Status = status
			s.ID = "loop_before"
			s.LeaseID = "old"
			if status == "exhausted" {
				s.Status = "running"
				s.Attempt = 3
			}
			if status == "verifying" {
				s.Attempt = 1
				l.run = func(context.Context, CollabLoopState) (string, error) {
					t.Error("re-ran verified task")
					return "", nil
				}
			}
			raw, _ := json.Marshal([]CollabLoopState{s})
			if err := os.WriteFile(l.path, raw, 0600); err != nil {
				t.Fatal(err)
			}
			if err := l.RecoverLoops(t.Context()); err != nil {
				t.Fatal(err)
			}
			want := status
			if s.active() {
				want = "done"
			}
			if status == "exhausted" {
				want = "waiting_human"
			}
			end := loopIdle(t, l, want)
			if s.active() && want == "done" && end.LastEvidence != "passed" {
				t.Fatal(end)
			}
		})
	}
}

func TestCollabLoopDropWake(t *testing.T) {
	l, s, _ := loopFixture(t)
	l.verify = verifyLoop
	h := NewServer(l.svc)
	got := loopPost(t, h, "drop", `{"wake":true,"tool":"claude","promptMarkdown":"do it","verifyCmd":"pwd"}`)
	if got.WorkspacePath != s.WorkspacePath || got.Tool != "claude" || got.GoalPrompt != "do it" {
		t.Fatal(got)
	}
	if _, err := os.Stat(filepath.Join(s.WorkspacePath, ".webuddy/drop-active.md")); err != nil {
		t.Fatal(err)
	}
	end := loopIdle(t, l, "done")
	if real, err := filepath.EvalSymlinks(s.WorkspacePath); err != nil || end.LastEvidence != real {
		t.Fatal(end)
	}
}

func TestCollabLoopCLI(t *testing.T) {
	l, s, _ := loopFixture(t)
	dir := fakeAstra(t)
	s.Tool = "codex"
	s.ThreadID = "existing"
	s.VerifyCmd = "printf passed"
	l.run, l.verify = runLoop, verifyLoop
	if _, err := l.StartLoop(s); err != nil {
		t.Fatal(err)
	}
	loopIdle(t, l, "done")
	args, err := os.ReadFile(filepath.Join(dir, "args"))
	if err != nil || string(args) != "queue\n--thread\nexisting\n--message\ngoal\n--resume\n-C\n"+s.WorkspacePath+"\n" {
		t.Fatal(string(args), err)
	}
}

func TestCollabLoopTimeout(t *testing.T) {
	l, s, u := loopFixture(t)
	s.MaxDurationSec = 1
	s.VerifyCmd = "sleep 30"
	l.verify = verifyLoop
	if _, err := l.StartLoop(s); err != nil {
		t.Fatal(err)
	}
	end := loopIdle(t, l, "waiting_human")
	if !strings.Contains(end.HumanQuestion, "时间上限") || !strings.Contains(u.log(), `"stance":"question"`) {
		t.Fatal(end, u.log())
	}
}

func TestCollabLoopPTYExit(t *testing.T) {
	l, _, _ := loopFixture(t)
	m := l.svc.PTYs
	called := false
	m.OnSessionExit = func(id, wt string, code int) {
		called = true
		if id != "session" || wt != "wt" || code != 7 {
			t.Error(id, wt, code)
		}
		l.onSessionExit(id, wt, code)
	}
	f, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("sh", "-c", "exit 7")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	handle := &testPipePTYHandle{cmd: cmd, f: f}
	s := &PTYSession{id: "session", worktreeID: "wt", pty: handle, done: make(chan struct{})}
	m.pump(s, handle)
	if !called || !s.exited || s.exitCode == nil || *s.exitCode != 7 {
		t.Fatal("missing exit state")
	}
}

type testPipePTYHandle struct {
	cmd *exec.Cmd
	f   *os.File
}

func (h *testPipePTYHandle) Read(p []byte) (int, error)  { return h.f.Read(p) }
func (h *testPipePTYHandle) Write(p []byte) (int, error) { return h.f.Write(p) }
func (h *testPipePTYHandle) Resize(uint16, uint16) error { return nil }
func (h *testPipePTYHandle) Kill() error                 { return h.cmd.Process.Kill() }
func (h *testPipePTYHandle) Close() error                { return h.f.Close() }
func (h *testPipePTYHandle) Wait() (int, error) {
	err := h.cmd.Wait()
	if err == nil {
		return 0, nil
	}
	if ee, ok := err.(*exec.ExitError); ok {
		return ee.ExitCode(), nil
	}
	return 1, err
}

func TestCollabLoopGetAndMissingWorkspace(t *testing.T) {
	l, _, _ := loopFixture(t)
	h := NewServer(l.svc)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/api/v1/work-items/t/loop", nil))
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"loop":null`) {
		t.Fatal(w.Body.String())
	}
	l.svc.cfg.RepoPaths = nil
	w = httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("POST", "/api/v1/work-items/t/drop", strings.NewReader(`{"wake":true}`)))
	if w.Code != 400 || !strings.Contains(w.Body.String(), "缺少本机工作区路径") {
		t.Fatal(w.Code, w.Body.String())
	}
}
