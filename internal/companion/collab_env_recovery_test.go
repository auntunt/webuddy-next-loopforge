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

	"agentflow/internal/domain"
)

type activeLoopUpstream struct {
	mu    sync.Mutex
	calls []string
}

func (u *activeLoopUpstream) RoundTrip(r *http.Request) (*http.Response, error) {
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
			w.WriteString(`{"workItem":{"id":"ct-wexam-1","key":"wexam-1","projectId":"proj-wexam","status":"in_progress","intentMarkdown":"goal","activeRound":1}}`)
		}
	} else {
		w.WriteString("{}")
	}
	return w.Result(), nil
}

func (u *activeLoopUpstream) log() string {
	u.mu.Lock()
	defer u.mu.Unlock()
	return strings.Join(u.calls, "\n")
}

func envLoopFixture(t *testing.T) (*CollabLoops, CollabLoopState, *activeLoopUpstream) {
	t.Helper()
	t.Setenv("WEBUDDY_COMPANION_HOME", t.TempDir())
	cfg := DefaultConfig()
	cfg.ServerURL = "http://collab.test"
	cfg.APIToken = "tok-linxi"
	dir := t.TempDir()
	cfg.RepoPaths["proj-wexam"] = dir
	svc, err := NewService(cfg)
	if err != nil {
		t.Fatal(err)
	}
	u := &activeLoopUpstream{}
	svc.API().http.Transport = u
	l := svc.Loops
	l.ctx = t.Context()
	l.skipPreflight = true
	return l, CollabLoopState{
		TopicID:     "ct-wexam-1",
		ProjectID:   "proj-wexam",
		DeviceID:    "dev-linxi",
		WorkspacePath: dir,
		Tool:        "codex",
		GoalPrompt:  "统一试考提示，明确不计成绩、不影响正式考试",
		RequestID:   "req-init-1",
		Round:       1,
		MaxAttempts: 3,
	}, u
}

func waitLoopTerminal(t *testing.T, l *CollabLoops, topicID string, wantStatuses ...string) CollabLoopState {
	t.Helper()
	wantSet := map[string]bool{}
	for _, s := range wantStatuses {
		wantSet[s] = true
	}
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		l.mu.Lock()
		st := l.find(topicID, "")
		idle := l.workers[topicID] == nil
		l.mu.Unlock()
		if idle && wantSet[st.Status] {
			return st
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for status in %v, got %+v", wantStatuses, l.Get(topicID))
	return CollabLoopState{}
}

func TestEnvFailureReadOnlyFSStopsImmediatelyNoBudgetExhausted(t *testing.T) {
	l, s, u := envLoopFixture(t)
	var runCalls atomic.Int32
	l.run = func(_ context.Context, _ CollabLoopState) (string, error) {
		runCalls.Add(1)
		return "Error: failed to initialize in-process app-server client: Read-only file system (os error 30)\ncannot open /home/agent/.codex/state_5.sqlite", errors.New("exit status 1")
	}
	l.verify = func(_ context.Context, _ CollabLoopState) (string, error) {
		t.Error("verify must not run when CLI init failed")
		return "", nil
	}

	if _, err := l.StartLoop(s); err != nil {
		t.Fatalf("StartLoop: %v", err)
	}
	end := waitLoopTerminal(t, l, s.TopicID, "env_blocked")

	if runCalls.Load() != 1 {
		t.Fatalf("deterministic read-only fs error must stop immediately without burning retries; got %d run calls", runCalls.Load())
	}
	if end.WaitReason == "budget_exhausted" || end.WaitReason != "tool_init_failed" {
		t.Fatalf("expected waitReason=tool_init_failed (never budget_exhausted), got %q", end.WaitReason)
	}
	if end.ErrorClass != "state_db_unwritable" && end.ErrorClass != "readonly_filesystem" {
		t.Fatalf("expected structured errorClass for rofs/sqlite, got %q", end.ErrorClass)
	}
	if end.HumanQuestion != "" {
		t.Fatalf("env failure must NOT generate a business humanQuestion for initiator, got %q", end.HumanQuestion)
	}
	if !strings.Contains(end.DiagnosticSnippet, "Read-only file system") {
		t.Fatalf("expected real diagnostic snippet preserved, got %q", end.DiagnosticSnippet)
	}
	if end.ModelInvoked {
		t.Fatalf("tool init failure must not claim modelInvoked=true")
	}

	logged := u.log()
	if strings.Contains(logged, "budget_exhausted") || strings.Contains(logged, "调整目标或验证条件") {
		t.Fatalf("must NEVER report budget_exhausted or ask initiator to adjust goal: %s", logged)
	}
	if strings.Contains(logged, "请查看本机 Loop 的验证记录") {
		t.Fatalf("must NEVER auto-post colleague-voiced repeated verify log comment: %s", logged)
	}
	if !strings.Contains(logged, "env_blocked") {
		t.Fatalf("expected structured env_blocked entry sent upstream, got: %s", logged)
	}
}

func TestEnvFailureDeterministicClassesStopOnFirstAttempt(t *testing.T) {
	cases := []struct {
		name           string
		out            string
		err            error
		wantReason     string
		wantErrorClass string
	}{
		{
			name:           "readonly_fs_only",
			out:            "Error: failed to initialize in-process app-server client: Read-only file system (os error 30)",
			err:            errors.New("exit status 1"),
			wantReason:     "tool_init_failed",
			wantErrorClass: "readonly_filesystem",
		},
		{
			name:           "permission_denied_state",
			out:            "Error: open /home/agent/.codex/config.toml: permission denied (os error 13)",
			err:            errors.New("exit status 1"),
			wantReason:     "env_blocked",
			wantErrorClass: "permission_denied",
		},
		{
			name:           "missing_cli",
			out:            "CLI not found on PATH: codex",
			err:            exec.ErrNotFound,
			wantReason:     "missing_tool",
			wantErrorClass: "cli_missing",
		},
		{
			name:           "unconfigured_cli_auth",
			out:            "Error: OPENAI_API_KEY is not set; please run `codex login`",
			err:            errors.New("exit status 1"),
			wantReason:     "tool_init_failed",
			wantErrorClass: "cli_unconfigured",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			l, s, _ := envLoopFixture(t)
			s.TopicID = "ct-env-" + tc.name
			var calls atomic.Int32
			l.run = func(_ context.Context, _ CollabLoopState) (string, error) {
				calls.Add(1)
				return tc.out, tc.err
			}
			if _, err := l.StartLoop(s); err != nil {
				t.Fatalf("StartLoop: %v", err)
			}
			end := waitLoopTerminal(t, l, s.TopicID, "env_blocked")
			if calls.Load() != 1 {
				t.Fatalf("%s: expected 1 attempt max, got %d", tc.name, calls.Load())
			}
			if end.WaitReason != tc.wantReason || end.ErrorClass != tc.wantErrorClass {
				t.Fatalf("%s: got reason=%q class=%q, want reason=%q class=%q", tc.name, end.WaitReason, end.ErrorClass, tc.wantReason, tc.wantErrorClass)
			}
			if end.HumanQuestion != "" {
				t.Fatalf("%s: env failure must not set HumanQuestion, got %q", tc.name, end.HumanQuestion)
			}
		})
	}
}

func TestEnvRecheckAndResumePreservesPromptAndAnswersWithoutBurningBudget(t *testing.T) {
	l, s, _ := envLoopFixture(t)
	s.BaseGoalPrompt = "统一试考提示，明确不计成绩、不影响正式考试"
	s.HistoryFeedback = []string{"人工答复（q_biz_1）：正式考试提示保持原样，仅修改试考页面。"}

	envHealthy := false
	var envMu sync.Mutex
	var runCalls atomic.Int32
	var seenPrompt string

	l.checkEnv = func(_ context.Context, st CollabLoopState) *EnvBlockFailure {
		envMu.Lock()
		ok := envHealthy
		envMu.Unlock()
		if ok {
			return nil
		}
		return &EnvBlockFailure{
			Reason:     "tool_init_failed",
			ErrorClass: "state_db_unwritable",
			Summary:    "执行工具 codex 初始化失败：状态库不可写",
			Diagnostic: "Read-only file system (os error 30): /home/agent/.codex/state_5.sqlite",
		}
	}
	l.run = func(_ context.Context, st CollabLoopState) (string, error) {
		runCalls.Add(1)
		seenPrompt = st.GoalPrompt
		return "updated trial exam prompt", nil
	}
	l.verify = func(_ context.Context, _ CollabLoopState) (string, error) {
		return "passed", nil
	}

	// 1. Initial start hits pre-run env check -> env_blocked with 0 model/CLI invocations and 0 attempts burned!
	if _, err := l.StartLoop(s); err != nil {
		t.Fatalf("StartLoop: %v", err)
	}
	blocked := waitLoopTerminal(t, l, s.TopicID, "env_blocked")
	if runCalls.Load() != 0 {
		t.Fatalf("expected 0 CLI runs when pre-run env check failed, got %d", runCalls.Load())
	}
	if blocked.Attempt != 0 || blocked.Round != 1 {
		t.Fatalf("env check failure must not consume attempt or bump round; got round=%d attempt=%d", blocked.Round, blocked.Attempt)
	}

	// 2. Recheck while environment is STILL unhealthy -> stays env_blocked, 0 CLI calls, 0 budget round consumed!
	stillBlocked, err := l.RecheckAndResume(t.Context(), s.TopicID, "recheck-1")
	if err == nil {
		t.Fatalf("expected error while environment is still unhealthy")
	}
	if stillBlocked.Status != "env_blocked" || stillBlocked.Attempt != 0 || stillBlocked.Round != 1 {
		t.Fatalf("unrecovered recheck must stay env_blocked with round=1 attempt=0, got %+v", stillBlocked)
	}
	if runCalls.Load() != 0 {
		t.Fatalf("unrecovered recheck must invoke model 0 times, got %d", runCalls.Load())
	}

	// 3. Fix environment -> RecheckAndResume resumes original task ONCE, preserving original prompt & answers!
	envMu.Lock()
	envHealthy = true
	envMu.Unlock()

	resumed, err := l.RecheckAndResume(t.Context(), s.TopicID, "recheck-2")
	if err != nil {
		t.Fatalf("RecheckAndResume after fix failed: %v", err)
	}
	if !resumed.active() {
		t.Fatalf("expected resumed loop active, got %+v", resumed)
	}
	done := waitLoopTerminal(t, l, s.TopicID, "done")
	if runCalls.Load() != 1 {
		t.Fatalf("expected exactly 1 execution after recovery, got %d", runCalls.Load())
	}
	if done.Round != 1 {
		t.Fatalf("recovery must resume same delivery round 1 (not consume new round), got %d", done.Round)
	}
	if !strings.Contains(seenPrompt, "统一试考提示") || !strings.Contains(seenPrompt, "正式考试提示保持原样") {
		t.Fatalf("recovered run must preserve original prompt & prior answers, got: %q", seenPrompt)
	}

	// 4. Replaying same recheck requestId must be idempotent (still 1 run total).
	if _, err := l.RecheckAndResume(t.Context(), s.TopicID, "recheck-2"); err != nil {
		t.Fatalf("idempotent recheck replay failed: %v", err)
	}
	if runCalls.Load() != 1 {
		t.Fatalf("idempotent recheck replay must not re-run task; calls=%d", runCalls.Load())
	}
}

func TestEnvPreflightDetectsUnwritableCodexStateSQLite(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root bypasses file chmod 0444 checks")
	}
	codexHome := t.TempDir()
	dbPath := filepath.Join(codexHome, "state_5.sqlite")
	if err := os.WriteFile(dbPath, []byte("sqlite"), 0o444); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dbPath, 0o600) })
	t.Setenv("CODEX_HOME", codexHome)

	// Put a dummy codex binary on PATH so PreflightLoop passes binary lookup and hits state_5.sqlite check.
	binDir := t.TempDir()
	fakeCodex := filepath.Join(binDir, "codex")
	if err := os.WriteFile(fakeCodex, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	ws := t.TempDir()
	envFail := defaultCheckLoopEnv(t.Context(), nil, CollabLoopState{
		WorkspacePath: ws,
		Tool:          "codex",
	})
	if envFail == nil {
		t.Fatalf("expected unwritable state_5.sqlite to be caught by defaultCheckLoopEnv")
	}
	if envFail.Reason != "tool_init_failed" || envFail.ErrorClass != "state_db_unwritable" {
		t.Fatalf("unexpected envFail classification: %+v", envFail)
	}
	if !strings.Contains(envFail.Diagnostic, "state_5.sqlite") {
		t.Fatalf("expected state_5.sqlite in diagnostic, got %q", envFail.Diagnostic)
	}
}

func TestCollabLoopNoRepeatedVerifyCommentsAndPositiveBusinessDecision(t *testing.T) {
	l, s, u := envLoopFixture(t)
	var calls atomic.Int32
	l.run = func(_ context.Context, st CollabLoopState) (string, error) {
		n := calls.Add(1)
		if n == 1 {
			return "waiting_human: 试考入口是否仅对未通过正式考的员工显示？", nil
		}
		if !strings.Contains(st.GoalPrompt, "所有员工都能进入试考") {
			t.Errorf("expected business reply preserved in resumed prompt, got %q", st.GoalPrompt)
		}
		return "done", nil
	}
	l.verify = func(_ context.Context, st CollabLoopState) (string, error) {
		if st.Attempt == 1 {
			return "minor assertion mismatch", errors.New("verify failed once")
		}
		return "passed", nil
	}

	if _, err := l.StartLoop(s); err != nil {
		t.Fatalf("StartLoop: %v", err)
	}
	paused := waitLoopTerminal(t, l, s.TopicID, "waiting_human")
	if paused.WaitReason != "decision_required" || !strings.Contains(paused.HumanQuestion, "未通过正式考") {
		t.Fatalf("expected positive control business question, got %+v", paused)
	}

	// Reply resumes ONCE; attempt 1 verify fails then attempt 2 succeeds without spamming colleague comments!
	_, err := l.ApplyRemoteCommand(t.Context(), domain.CollabCommand{
		ID:              "cmd-reply-1",
		TopicID:         s.TopicID,
		RequestID:       "req-reply-1",
		Kind:            "reply",
		QuestionID:      paused.QuestionID,
		TargetRound:     1,
		Tool:            "codex",
		PayloadMarkdown: "所有员工都能进入试考，但明确不计成绩。",
	}, commandMeta{})
	if err != nil {
		t.Fatalf("ApplyRemoteCommand: %v", err)
	}
	done := waitLoopTerminal(t, l, s.TopicID, "done")
	if done.Attempt != 2 {
		t.Fatalf("expected 2 attempts on retry-then-pass, got %d", done.Attempt)
	}
	logged := u.log()
	if strings.Contains(logged, "请查看本机 Loop 的验证记录") {
		t.Fatalf("intermediate retry must NEVER post repeated colleague comment: %s", logged)
	}
	// Verify WorkItem entry metaJson distinguishes round (delivery version) from attempt (retry count).
	var gotOutcome bool
	for _, line := range strings.Split(logged, "\n") {
		if body, ok := strings.CutPrefix(line, "POST /api/v1/work-items/"+s.TopicID+"/entries "); ok {
			var entry struct {
				MetaJSON string `json:"metaJson"`
			}
			var m map[string]any
			if json.Unmarshal([]byte(body), &entry) == nil && entry.MetaJSON != "" && json.Unmarshal([]byte(entry.MetaJSON), &m) == nil && m["kind"] == "outcome" {
				gotOutcome = true
				if int(m["round"].(float64)) != 1 || int(m["attempt"].(float64)) != 2 {
					t.Fatalf("expected round=1 distinct from attempt=2 in outcome event, got %+v", m)
				}
			}
		}
	}
	if !gotOutcome {
		t.Fatalf("expected outcome loop-event, got log: %s", logged)
	}
}

// Keep unused imports guard happy if httptest/http needed for future transport tests.
var _ = (*http.Request)(nil)
var _ = (*httptest.ResponseRecorder)(nil)
