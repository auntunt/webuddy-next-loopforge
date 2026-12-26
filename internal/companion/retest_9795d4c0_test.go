package companion

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"agentflow/internal/domain"
)

func TestRetest9795d4c0P0AMultiRepoLoopResolutionAndTaskCardEject(t *testing.T) {
	root := t.TempDir()
	t.Setenv("WEBUDDY_COMPANION_HOME", filepath.Join(root, "home"))
	t.Setenv("WEBUDDY_COMPANION_DISABLE_KEYRING", "1")

	repoPrimary := initMarkedGitRepo(t, filepath.Join(root, "primary", "orders"), "PRIMARY")
	repoBackend := initMarkedGitRepo(t, filepath.Join(root, "backend", "orders"), "BACKEND")
	originPrimary := "file://" + repoPrimary
	originBackend := "file://" + repoBackend
	_ = runGit(t.Context(), repoPrimary, "remote", "add", "origin", originPrimary)
	_ = runGit(t.Context(), repoBackend, "remote", "add", "origin", originBackend)

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/health":
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "ok"})
		case "/api/auth/current":
			_ = json.NewEncoder(w).Encode(map[string]any{"user": map[string]any{"id": 1, "loginName": "alice"}})
		case "/api/projects":
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"id": "proj-p", "key": "P", "name": "P", "defaultRepositoryId": "repo-p"},
			})
		case "/api/repositories":
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"id": "repo-p", "projectId": "proj-p", "name": "orders", "cloneUrl": originPrimary, "defaultBranch": "main"},
				{"id": "repo-backend", "projectId": "proj-p", "name": "orders", "cloneUrl": originBackend, "defaultBranch": "main"},
			})
		case "/api/issues":
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"id": "iss-backend", "projectId": "proj-p", "number": 2, "title": "后端账单处理", "status": "todo", "repositoryId": "repo-backend"},
			})
		case "/api/v1/work-items/ct-backend":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"workItem": domain.WorkItem{
					ID:             "ct-backend",
					ProjectID:      "proj-p",
					RepositoryID:   "repo-backend",
					Title:          "后端账单处理",
					IntentMarkdown: "在后端仓导出订单",
				},
			})
		case "/api/v1/work-items/ct-primary":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"workItem": domain.WorkItem{
					ID:             "ct-primary",
					ProjectID:      "proj-p",
					RepositoryID:   "repo-p",
					Title:          "主仓账单处理",
					IntentMarkdown: "在主仓导出订单",
				},
			})
		case "/api/v1/work-items/ct-missing":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"workItem": domain.WorkItem{
					ID:             "ct-missing",
					ProjectID:      "proj-p",
					RepositoryID:   "repo-unmapped",
					Title:          "未映射仓库任务",
					IntentMarkdown: "在未映射仓执行",
				},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": "not found"})
		}
	}))
	t.Cleanup(ts.Close)

	cfg := DefaultConfig()
	cfg.ServerURL = ts.URL
	cfg.APIToken = "test-token"
	cfg.WorktreeRoot = filepath.Join(root, "worktrees")
	cfg.RepoCacheRoot = filepath.Join(root, "cache")
	cfg.RepoPaths = map[string]string{
		"proj-p": repoPrimary,
		"repo-p": repoPrimary,
	}
	svc, err := NewService(cfg)
	if err != nil {
		t.Fatal(err)
	}

	// Register secondary worktree FIRST, then primary worktree LATER so primary is MRU first!
	wtBackend, err := svc.Worktrees.EnsureWorktree(t.Context(), EnsureWorktreeRequest{
		ProjectID:  "proj-p",
		Title:      "后端仓",
		CloneURL:   originBackend,
		Branch:     "backend-ci",
		BaseBranch: "main",
	})
	if err != nil {
		t.Fatalf("create backend worktree: %v", err)
	}
	time.Sleep(1100 * time.Millisecond)
	wtPrimary, err := svc.Worktrees.EnsureWorktree(t.Context(), EnsureWorktreeRequest{
		ProjectID:  "proj-p",
		Title:      "主仓",
		RepoPath:   repoPrimary,
		Branch:     "monthly-export",
		BaseBranch: "main",
	})
	if err != nil {
		t.Fatalf("create primary worktree: %v", err)
	}

	// 1. Topic explicitly specifies repo-backend -> MUST resolve wtBackend, NOT MRU wtPrimary!
	gotBackend, err := svc.resolveLoop(t.Context(), "ct-backend", loopRequest{RequestID: "req-b"})
	if err != nil {
		t.Fatalf("resolveLoop ct-backend: %v", err)
	}
	if canonicalPath(gotBackend.WorkspacePath) != canonicalPath(wtBackend.Path) {
		t.Fatalf("P0-A regression: expected backend worktree %s, got %s (worktreeId=%s)", wtBackend.Path, gotBackend.WorkspacePath, gotBackend.WorktreeID)
	}

	// 2. Touch wtBackend so it becomes MRU first; topic specifying repo-p MUST STILL resolve wtPrimary!
	time.Sleep(1100 * time.Millisecond)
	if _, err := svc.Worktrees.EnsureWorktree(t.Context(), EnsureWorktreeRequest{
		ProjectID:  "proj-p",
		Title:      "后端仓",
		CloneURL:   originBackend,
		Branch:     "backend-ci",
		BaseBranch: "main",
	}); err != nil {
		t.Fatal(err)
	}
	gotPrimary, err := svc.resolveLoop(t.Context(), "ct-primary", loopRequest{RequestID: "req-p"})
	if err != nil {
		t.Fatalf("resolveLoop ct-primary: %v", err)
	}
	if canonicalPath(gotPrimary.WorkspacePath) != canonicalPath(wtPrimary.Path) {
		t.Fatalf("P0-A reverse regression: expected primary worktree %s, got %s (worktreeId=%s)", wtPrimary.Path, gotPrimary.WorkspacePath, gotPrimary.WorktreeID)
	}

	// 3. Topic specifying unmapped/unknown repo-unmapped MUST fail instead of falling back to repo-p!
	if gotMissing, err := svc.resolveLoop(t.Context(), "ct-missing", loopRequest{RequestID: "req-m"}); err == nil {
		t.Fatalf("P0-A missing-repo regression: expected error for unmapped repo, got workspace %s", gotMissing.WorkspacePath)
	}

	// 4. Remote task card Eject for iss-backend (project P has repo-p first, repo-backend second)
	//    MUST checkout repo-backend, NOT repo-p!
	res, err := svc.EjectAndWake(t.Context(), EjectWakeRequest{
		ProjectID: "proj-p",
		TicketID:  "iss-backend",
		NoWake:    true,
	})
	if err != nil {
		t.Fatalf("EjectAndWake iss-backend: %v", err)
	}
	markerBytes, _ := os.ReadFile(filepath.Join(res.Worktree.Path, "PROJECT.txt"))
	if strings.TrimSpace(string(markerBytes)) != "BACKEND" {
		t.Fatalf("P0-A Eject regression: expected BACKEND marker, got %q at %s", strings.TrimSpace(string(markerBytes)), res.Worktree.Path)
	}
}

func TestRetest9795d4c0P0BAutoLoopBranchIdentityGuardAndSingleRecovery(t *testing.T) {
	root := t.TempDir()
	t.Setenv("WEBUDDY_COMPANION_HOME", filepath.Join(root, "home"))
	t.Setenv("WEBUDDY_COMPANION_DISABLE_KEYRING", "1")

	repoPrimary := initMarkedGitRepo(t, filepath.Join(root, "primary", "orders"), "PRIMARY")
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
	}))
	t.Cleanup(ts.Close)

	cfg := DefaultConfig()
	cfg.ServerURL = ts.URL
	cfg.APIToken = "test-token"
	cfg.WorktreeRoot = filepath.Join(root, "worktrees")
	cfg.RepoCacheRoot = filepath.Join(root, "cache")
	svc, err := NewService(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = svc.Loops.CancelLoopAndWait(context.Background(), "ct-branch-guard", "cleanup", true)
	})

	wt, err := svc.Worktrees.EnsureWorktree(t.Context(), EnsureWorktreeRequest{
		ProjectID:  "proj-p",
		Title:      "月度订单处理",
		RepoPath:   repoPrimary,
		Branch:     "monthly-export",
		BaseBranch: "main",
	})
	if err != nil {
		t.Fatal(err)
	}

	// Simulate user switching worktree to wrong branch "release" BEFORE auto loop executes!
	if err := runGit(t.Context(), wt.Path, "switch", "-q", "-c", "release"); err != nil {
		t.Fatal(err)
	}

	var runCalls atomic.Int32
	var seenBranch string
	var seenPrompt string
	svc.Loops.skipPreflight = true
	svc.Loops.run = func(ctx context.Context, s CollabLoopState) (string, error) {
		runCalls.Add(1)
		br, _ := gitOutput(ctx, s.WorkspacePath, "branch", "--show-current")
		seenBranch = strings.TrimSpace(br)
		seenPrompt = s.GoalPrompt
		if err := os.WriteFile(filepath.Join(s.WorkspacePath, "result.csv"), []byte("id\nA\nC\n"), 0o644); err != nil {
			return "", err
		}
		return "已导出数据。", nil
	}
	svc.Loops.verify = func(ctx context.Context, s CollabLoopState) (string, error) {
		return "passed", nil
	}

	state, err := svc.Loops.StartLoop(CollabLoopState{
		TopicID:         "ct-branch-guard",
		RequestID:       "req-1",
		ProjectID:       "proj-p",
		WorkspacePath:   wt.Path,
		WorktreeID:      wt.ID,
		Tool:            "codex",
		GoalPrompt:      "导出订单 CSV",
		PendingFeedback: []string{"人工答复：保留表头。AFTER-REPLY"},
		MaxAttempts:     3,
		MaxDurationSec:  30,
	})
	if err != nil {
		t.Fatalf("StartLoop: %v", err)
	}

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		cur := svc.Loops.Get("ct-branch-guard")
		if cur != nil && !cur.active() {
			state = *cur
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	if runCalls.Load() != 0 {
		t.Fatalf("P0-B regression: expected 0 CLI executions on wrong branch release, got %d (branch=%q)", runCalls.Load(), seenBranch)
	}
	if state.Status != "waiting_human" || !strings.Contains(state.HumanQuestion, "release") || !strings.Contains(state.HumanQuestion, "monthly-export") {
		t.Fatalf("expected paused waiting_human explaining release -> monthly-export, got status=%q waitReason=%q question=%q", state.Status, state.WaitReason, state.HumanQuestion)
	}
	if _, statErr := os.Stat(filepath.Join(wt.Path, "result.csv")); !os.IsNotExist(statErr) {
		t.Fatalf("expected 0 writes on wrong branch release")
	}

	// Switch back to monthly-export and confirm without repeating AFTER-REPLY -> must run ONCE and preserve AFTER-REPLY!
	if err := runGit(t.Context(), wt.Path, "switch", "-q", "monthly-export"); err != nil {
		t.Fatal(err)
	}
	_, err = svc.Loops.ApplyRemoteCommand(t.Context(), domain.CollabCommand{
		ID:              "cmd-resume",
		TopicID:         "ct-branch-guard",
		RequestID:       "req-resume",
		Kind:            "reply",
		Tool:            "codex",
		PayloadMarkdown: "已切回，请继续",
	}, commandMeta{})
	if err != nil {
		t.Fatalf("ApplyRemoteCommand resume: %v", err)
	}
	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		cur := svc.Loops.Get("ct-branch-guard")
		if cur != nil && cur.Status == "done" {
			state = *cur
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	if state.Status != "done" || runCalls.Load() != 1 || seenBranch != "monthly-export" {
		t.Fatalf("expected single clean execution on monthly-export after restore, got status=%q calls=%d branch=%q", state.Status, runCalls.Load(), seenBranch)
	}
	if !strings.Contains(seenPrompt, "AFTER-REPLY") {
		t.Fatalf("expected preserved earlier reply AFTER-REPLY in resumed prompt, got %q", seenPrompt)
	}
	// Wait for worker goroutine to exit cleanly before TempDir cleanup.
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		svc.Loops.mu.Lock()
		busy := svc.Loops.workers["ct-branch-guard"] != nil
		svc.Loops.mu.Unlock()
		if !busy {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestRetest9795d4c0P0BUnregisteredDirMidRunDriftAndRestartRecovery(t *testing.T) {
	root := t.TempDir()
	t.Setenv("WEBUDDY_COMPANION_HOME", filepath.Join(root, "home"))
	t.Setenv("WEBUDDY_COMPANION_DISABLE_KEYRING", "1")

	repoDir := initMarkedGitRepo(t, filepath.Join(root, "plain", "orders"), "PRIMARY")
	var outcomeEvents atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/loop-events") {
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body["kind"] == "outcome" {
				outcomeEvents.Add(1)
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
	}))
	t.Cleanup(ts.Close)

	cfg := DefaultConfig()
	cfg.ServerURL = ts.URL
	cfg.APIToken = "test-token"
	cfg.WorktreeRoot = filepath.Join(root, "worktrees")
	cfg.RepoCacheRoot = filepath.Join(root, "cache")
	svc, err := NewService(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = svc.Loops.CancelLoopAndWait(context.Background(), "ct-midrun", "cleanup", true)
		_, _ = svc.Loops.CancelLoopAndWait(context.Background(), "ct-recover", "cleanup", true)
	})

	// 1. Unregistered directory (no WorktreeID): switch branch MID-RUN before receipt -> MUST pause and emit 0 outcome events!
	svc.Loops.skipPreflight = true
	svc.Loops.run = func(ctx context.Context, s CollabLoopState) (string, error) {
		if err := runGit(ctx, s.WorkspacePath, "switch", "-q", "-c", "release"); err != nil {
			return "", err
		}
		return "done", nil
	}
	svc.Loops.verify = func(ctx context.Context, s CollabLoopState) (string, error) {
		return "passed", nil
	}
	if _, err := svc.Loops.StartLoop(CollabLoopState{
		TopicID:       "ct-midrun",
		RequestID:     "req-mid",
		ProjectID:     "proj-p",
		WorkspacePath: repoDir,
		Tool:          "codex",
		GoalPrompt:    "导出 CSV",
	}); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	var midState CollabLoopState
	for time.Now().Before(deadline) {
		cur := svc.Loops.Get("ct-midrun")
		if cur != nil && !cur.active() {
			midState = *cur
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if midState.Status != "waiting_human" || midState.WaitReason != "worktree_branch_mismatch" {
		t.Fatalf("expected mid-run branch drift to pause as waiting_human/worktree_branch_mismatch, got status=%q reason=%q q=%q", midState.Status, midState.WaitReason, midState.HumanQuestion)
	}
	if outcomeEvents.Load() != 0 {
		t.Fatalf("expected 0 delivery outcome events after mid-run branch switch, got %d", outcomeEvents.Load())
	}

	// 2. Restart recovery (RecoverLoops) while directory is STILL on wrong branch "release" -> MUST NOT execute CLI!
	svc2, err := NewService(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = svc2.Loops.CancelLoopAndWait(context.Background(), "ct-recover", "cleanup", true)
	})
	var recoverCalls atomic.Int32
	svc2.Loops.skipPreflight = true
	svc2.Loops.run = func(ctx context.Context, s CollabLoopState) (string, error) {
		recoverCalls.Add(1)
		return "should not run", nil
	}
	svc2.Loops.verify = func(ctx context.Context, s CollabLoopState) (string, error) { return "passed", nil }
	// Seed a queued persisted loop expecting branch "main" while disk is on "release".
	svc2.Loops.mu.Lock()
	seed := CollabLoopState{
		ID:                   "loop_recover_1",
		TopicID:              "ct-recover",
		RequestID:            "req-rec",
		ProjectID:            "proj-p",
		WorkspacePath:        repoDir,
		ExpectedBranch:       "main",
		Tool:                 "codex",
		GoalPrompt:           "导出 CSV",
		Status:               "queued",
		MaxAttempts:          3,
		MaxDurationSec:       60,
		StartedAt:            time.Now().UTC(),
		UpdatedAt:            time.Now().UTC(),
	}
	if err := svc2.Loops.save(&seed); err != nil {
		svc2.Loops.mu.Unlock()
		t.Fatal(err)
	}
	svc2.Loops.mu.Unlock()

	if err := svc2.Loops.RecoverLoops(t.Context()); err != nil {
		t.Fatal(err)
	}
	deadline = time.Now().Add(5 * time.Second)
	var recState CollabLoopState
	for time.Now().Before(deadline) {
		cur := svc2.Loops.Get("ct-recover")
		if cur != nil && !cur.active() {
			recState = *cur
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if recoverCalls.Load() != 0 || recState.Status != "waiting_human" || recState.WaitReason != "worktree_branch_mismatch" {
		t.Fatalf("expected restart recovery on drifted branch to pause with 0 CLI calls, got calls=%d status=%q reason=%q", recoverCalls.Load(), recState.Status, recState.WaitReason)
	}
	// Wait for workers to drain cleanly before TempDir removal.
	time.Sleep(80 * time.Millisecond)
}

func TestRetest9795d4c0P1CLocalOnlyNeverInheritsTeamBindingAndPreservesExistingDir(t *testing.T) {
	root := t.TempDir()
	t.Setenv("WEBUDDY_COMPANION_HOME", filepath.Join(root, "home"))
	t.Setenv("WEBUDDY_COMPANION_DISABLE_KEYRING", "1")

	repoQ := initMarkedGitRepo(t, filepath.Join(root, "Q", "orders"), "Q")
	cfg := DefaultConfig()
	cfg.WorktreeRoot = filepath.Join(root, "worktrees")
	cfg.RepoCacheRoot = filepath.Join(root, "cache")
	cfg.RepoPaths = map[string]string{"proj-q": repoQ}
	svc, err := NewService(cfg)
	if err != nil {
		t.Fatal(err)
	}
	r := NewServer(svc)

	// 1. Create team worktree bound to proj-q and write Q rules context.
	wtQ, err := svc.Worktrees.EnsureWorktree(t.Context(), EnsureWorktreeRequest{
		ProjectID:  "proj-q",
		RepoPath:   repoQ,
		Branch:     "monthly-export",
		BaseBranch: "main",
	})
	if err != nil {
		t.Fatal(err)
	}
	ctxPath := filepath.Join(wtQ.Path, ".webuddy", "context.md")
	if err := os.MkdirAll(filepath.Dir(ctxPath), 0o755); err != nil {
		t.Fatal(err)
	}
	priorContent := "# Q Team Rules\nQ-ONLY-733\n"
	if err := os.WriteFile(ctxPath, []byte(priorContent), 0o600); err != nil {
		t.Fatal(err)
	}

	// 2. Request pure-local creation on the SAME repo+branch -> MUST reject (409), NOT inherit proj-q, and preserve context.md!
	body := `{"repoPath":` + jsonQuote(repoQ) + `,"branch":"monthly-export","baseBranch":"main","projectId":"","localOnly":true}`
	req := httptest.NewRequest(http.MethodPost, "/api/worktrees", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusConflict {
		t.Fatalf("P1-C regression: pure-local on existing proj-q worktree must return 409, got %d body=%s", w.Code, w.Body.String())
	}
	afterBytes, _ := os.ReadFile(ctxPath)
	if string(afterBytes) != priorContent {
		t.Fatalf("P1-C regression: original context.md was modified: got %q", string(afterBytes))
	}
	stillQ, ok := svc.Worktrees.Get(wtQ.ID)
	if !ok || stillQ.ProjectID != "proj-q" {
		t.Fatalf("expected original worktree to remain bound to proj-q, got %+v", stillQ)
	}

	// 3. Control: pure-local on a DIFFERENT branch MUST succeed with empty projectId (no team binding)!
	body2 := `{"repoPath":` + jsonQuote(repoQ) + `,"branch":"local-scratch","baseBranch":"main","projectId":"","localOnly":true}`
	req2 := httptest.NewRequest(http.MethodPost, "/api/worktrees", strings.NewReader(body2))
	req2.Header.Set("Content-Type", "application/json")
	w2 := httptest.NewRecorder()
	r.ServeHTTP(w2, req2)
	if w2.Code != http.StatusOK {
		t.Fatalf("control failed: pure-local on new branch should succeed, got %d body=%s", w2.Code, w2.Body.String())
	}
	var out2 struct {
		Worktree WorktreeEntry `json:"worktree"`
	}
	_ = json.Unmarshal(w2.Body.Bytes(), &out2)
	if out2.Worktree.ProjectID != "" {
		t.Fatalf("control failed: pure-local worktree must have empty projectId, got %q", out2.Worktree.ProjectID)
	}
}

func jsonQuote(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}
