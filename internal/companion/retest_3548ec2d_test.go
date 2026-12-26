package companion

import (
	"agentflow/internal/domain"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func runGitFor3548(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_TERMINAL_PROMPT=0")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v in %s: %v\n%s", args, dir, err, string(out))
	}
	return strings.TrimSpace(string(out))
}

func initGitRepoFor3548(t *testing.T, dir, origin, rowsJSON string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	runGitFor3548(t, dir, "init", "-q", "-b", "main")
	runGitFor3548(t, dir, "config", "user.name", "Tester")
	runGitFor3548(t, dir, "config", "user.email", "tester@example.invalid")
	if origin != "" {
		runGitFor3548(t, dir, "remote", "add", "origin", origin)
	}
	if err := os.WriteFile(filepath.Join(dir, "rows.json"), []byte(rowsJSON), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitFor3548(t, dir, "add", "rows.json")
	runGitFor3548(t, dir, "commit", "-qm", "init")
	return runGitFor3548(t, dir, "rev-parse", "HEAD")
}

func TestRetest3548ec2dP02PureLocalExcludedAndMultiWorktreePinned(t *testing.T) {
	home := t.TempDir()
	t.Setenv("WEBUDDY_COMPANION_HOME", home)
	t.Setenv("WEBUDDY_COMPANION_DISABLE_KEYRING", "1")
	ctx := context.Background()

	root := t.TempDir()
	mainRepo := filepath.Join(root, "project-c")
	initGitRepoFor3548(t, mainRepo, "https://example.invalid/acme/export-sample.git", `[{"id":"A","verified":true}]`)

	var topicHeadSHA string
	var topicBaseBranch string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/repositories":
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"id": "repo-p", "projectId": "proj-p", "name": "export-sample", "cloneUrl": "https://example.invalid/acme/export-sample.git"},
			})
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/v1/work-items/"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"workItem": map[string]any{
					"id":            "ct_p02",
					"projectId":     "proj-p",
					"repositoryId":  "repo-p",
					"title":         "月度订单处理",
					"baseBranch":    topicBaseBranch,
					"headCommitSha": topicHeadSHA,
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	cfg := DefaultConfig()
	cfg.ServerURL = srv.URL
	cfg.APIToken = "tok-test"
	cfg.WorktreeRoot = filepath.Join(root, "wt")
	cfg.RepoPaths = map[string]string{"repo-p": mainRepo}
	svc, err := NewService(cfg)
	if err != nil {
		t.Fatal(err)
	}

	// 1. Create team worktree first, then pure-local worktree AFTER it (more recent LastUsedAt!).
	teamWT, err := svc.Worktrees.EnsureWorktree(ctx, EnsureWorktreeRequest{
		RepoPath: mainRepo, ProjectID: "proj-p", Branch: "monthly-export", BaseBranch: "main", Title: "团队工作区",
	})
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(15 * time.Millisecond)
	localWT, err := svc.Worktrees.EnsureWorktree(ctx, EnsureWorktreeRequest{
		RepoPath: mainRepo, Branch: "private-estimate", BaseBranch: "main", Title: "纯本地估算", LocalOnly: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !localWT.LocalOnly {
		t.Fatalf("P0-2 regression: expected persisted LocalOnly=true on pure-local worktree entry")
	}

	// Reload WorktreeManager from disk to ensure LocalOnly survives restart!
	svcReload, err := NewService(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := svcReload.Worktrees.Get(localWT.ID); !ok || !got.LocalOnly {
		t.Fatalf("P0-2 regression: LocalOnly flag did not survive restart: ok=%v entry=%+v", ok, got)
	}
	resolved, err := svcReload.resolveLoop(ctx, "ct_p02", loopRequest{RepositoryID: "repo-p"})
	if err != nil {
		t.Fatalf("resolveLoop with team + pure-local failed: %v", err)
	}
	if resolved.WorktreeID != teamWT.ID || canonicalPath(resolved.WorkspacePath) != canonicalPath(teamWT.Path) {
		t.Fatalf("P0-2 regression: pure-local worktree was selected instead of team worktree! got=%s (%s) want=%s", resolved.WorktreeID, resolved.WorkspacePath, teamWT.ID)
	}

	// 2. Add a SECOND team worktree v2-dev (diverged from monthly-export, created later -> higher LastUsedAt).
	time.Sleep(15 * time.Millisecond)
	devWT, err := svcReload.Worktrees.EnsureWorktree(ctx, EnsureWorktreeRequest{
		RepoPath: mainRepo, ProjectID: "proj-p", Branch: "v2-dev", BaseBranch: "main", Title: "v2-dev",
	})
	if err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(devWT.Path, "rows.json"), []byte(`[{"id":"DEV-01","verified":true}]`), 0o644)
	runGitFor3548(t, devWT.Path, "add", "rows.json")
	runGitFor3548(t, devWT.Path, "commit", "-qm", "v2 dev fork")
	runGitFor3548(t, teamWT.Path, "commit", "--allow-empty", "-qm", "monthly fork")
	pinSHA := runGitFor3548(t, teamWT.Path, "rev-parse", "HEAD")

	// 2a. With NO pin and NO baseBranch, 2 eligible team worktrees MUST fail explicitly (never guess v2-dev by LastUsedAt!).
	topicHeadSHA = ""
	topicBaseBranch = ""
	if ambiguous, err := svcReload.resolveLoop(ctx, "ct_p02", loopRequest{RepositoryID: "repo-p"}); err == nil {
		t.Fatalf("P0-2 regression: expected ambiguity error for 2 worktrees without pin, but picked %s (%s)", ambiguous.WorktreeID, ambiguous.WorkspacePath)
	}

	// 2b. With HeadCommitSHA pinned to monthly-export -> MUST select monthly-export even though v2-dev is newer!
	topicHeadSHA = pinSHA
	topicBaseBranch = "monthly-export"
	pinned, err := svcReload.resolveLoop(ctx, "ct_p02", loopRequest{RepositoryID: "repo-p"})
	if err != nil {
		t.Fatalf("resolveLoop with pinSHA failed: %v", err)
	}
	if pinned.WorktreeID != teamWT.ID {
		t.Fatalf("P0-2 regression: pinned commit should select monthly-export (%s), got %s", teamWT.ID, pinned.WorktreeID)
	}

	// 2c. Derived branch from pinSHA (new commit on top of monthly-export) MUST ALSO resolve via ancestor check!
	runGitFor3548(t, teamWT.Path, "commit", "--allow-empty", "-qm", "derived child commit")
	derived, err := svcReload.resolveLoop(ctx, "ct_p02", loopRequest{RepositoryID: "repo-p"})
	if err != nil {
		t.Fatalf("resolveLoop with derived branch containing pinSHA failed: %v", err)
	}
	if derived.WorktreeID != teamWT.ID {
		t.Fatalf("P0-2 regression: derived branch containing pinSHA should still select %s, got %s", teamWT.ID, derived.WorktreeID)
	}
}

func TestRetest3548ec2dP03CatalogOutageGuardsAndRecovers(t *testing.T) {
	home := t.TempDir()
	t.Setenv("WEBUDDY_COMPANION_HOME", home)
	t.Setenv("WEBUDDY_COMPANION_DISABLE_KEYRING", "1")
	ctx := context.Background()

	root := t.TempDir()
	mainRepo := filepath.Join(root, "project-c")
	backRepo := filepath.Join(root, "project-backend")
	initGitRepoFor3548(t, mainRepo, "https://example.invalid/acme/export-sample.git", `[{"id":"A","verified":true}]`)
	initGitRepoFor3548(t, backRepo, "https://git.example.invalid/team/backend.git", `[{"id":"BACK12","verified":true}]`)

	var catalogDown atomic.Bool
	catalogDown.Store(true)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/repositories":
			if catalogDown.Load() {
				http.Error(w, "catalog 503", http.StatusServiceUnavailable)
				return
			}
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"id": "repo-p", "projectId": "proj-p", "name": "export-sample", "cloneUrl": "https://example.invalid/acme/export-sample.git"},
				{"id": "repo-backend", "projectId": "proj-p", "name": "backend", "cloneUrl": "https://git.example.invalid/team/backend.git"},
			})
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/v1/work-items/"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"workItem": map[string]any{
					"id":           "ct_p03",
					"projectId":    "proj-p",
					"repositoryId": "repo-backend",
					"title":        "后端导出",
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	cfg := DefaultConfig()
	cfg.ServerURL = srv.URL
	cfg.APIToken = "tok-test"
	cfg.WorktreeRoot = filepath.Join(root, "wt")
	cfg.RepoPaths = map[string]string{"repo-p": mainRepo}
	svc, err := NewService(cfg)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := svc.Worktrees.EnsureWorktree(ctx, EnsureWorktreeRequest{
		RepoPath: mainRepo, ProjectID: "proj-p", Branch: "monthly-export", BaseBranch: "main", Title: "主仓",
	}); err != nil {
		t.Fatal(err)
	}
	backWT, err := svc.Worktrees.EnsureWorktree(ctx, EnsureWorktreeRequest{
		RepoPath: backRepo, ProjectID: "proj-p", Branch: "backend-ci", BaseBranch: "main", Title: "后端仓",
		CloneURL: "https://git.example.invalid/team/backend.git",
	})
	if err != nil {
		t.Fatal(err)
	}

	// During 503: repo-backend has NO local repoId binding -> MUST return ErrCatalogUnavailable (NEVER fall back to mainRepo!).
	if got, err := svc.resolveLoop(ctx, "ct_p03", loopRequest{RepositoryID: "repo-backend"}); err == nil {
		t.Fatalf("P0-3 regression: 503 catalog outage fell back to %s (%s) instead of blocking!", got.WorktreeID, got.WorkspacePath)
	} else if !errors.Is(err, errCatalogUnavailable) {
		t.Fatalf("P0-3 regression: expected errCatalogUnavailable on 503, got %v", err)
	}

	// Once catalog recovers (200) -> MUST resolve cleanly to backWT!
	catalogDown.Store(false)
	got, err := svc.resolveLoop(ctx, "ct_p03", loopRequest{RepositoryID: "repo-backend"})
	if err != nil {
		t.Fatalf("after catalog recovery, expected clean resolution to backWT, got error: %v", err)
	}
	if got.WorktreeID != backWT.ID {
		t.Fatalf("expected backWT %s, got %s", backWT.ID, got.WorktreeID)
	}
}

func TestRetest3548ec2dP04MidRunBranchRoundTripAndMidTaskRetarget(t *testing.T) {
	home := t.TempDir()
	t.Setenv("WEBUDDY_COMPANION_HOME", home)
	t.Setenv("WEBUDDY_COMPANION_DISABLE_KEYRING", "1")
	ctx := context.Background()

	root := t.TempDir()
	mainRepo := filepath.Join(root, "project-c")
	backRepo := filepath.Join(root, "project-backend")
	initGitRepoFor3548(t, mainRepo, "https://example.invalid/acme/export-sample.git", `[{"id":"A","verified":true}]`)
	initGitRepoFor3548(t, backRepo, "https://git.example.invalid/team/backend.git", `[{"id":"BACK12","verified":true}]`)

	var topicRepo atomic.Value
	topicRepo.Store("repo-p")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/repositories":
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"id": "repo-p", "projectId": "proj-p", "name": "export-sample", "cloneUrl": "https://example.invalid/acme/export-sample.git"},
				{"id": "repo-backend", "projectId": "proj-p", "name": "backend", "cloneUrl": "https://git.example.invalid/team/backend.git"},
			})
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/v1/work-items/"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"workItem": map[string]any{
					"id":           "ct_p04",
					"projectId":    "proj-p",
					"repositoryId": topicRepo.Load().(string),
					"title":        "长任务",
					"status":       "active",
					"activeRound":  1,
				},
			})
		default:
			w.WriteHeader(200)
			_, _ = w.Write([]byte(`{"ok":true}`))
		}
	}))
	defer srv.Close()

	cfg := DefaultConfig()
	cfg.ServerURL = srv.URL
	cfg.APIToken = "tok-test"
	cfg.WorktreeRoot = filepath.Join(root, "wt")
	cfg.RepoPaths = map[string]string{"repo-p": mainRepo}
	svc, err := NewService(cfg)
	if err != nil {
		t.Fatal(err)
	}

	_, err = svc.Worktrees.EnsureWorktree(ctx, EnsureWorktreeRequest{
		RepoPath: mainRepo, ProjectID: "proj-p", Branch: "monthly-export", BaseBranch: "main", Title: "主仓",
	})
	if err != nil {
		t.Fatal(err)
	}
	backWT, err := svc.Worktrees.EnsureWorktree(ctx, EnsureWorktreeRequest{
		RepoPath: backRepo, ProjectID: "proj-p", Branch: "backend-ci", BaseBranch: "main", Title: "后端仓",
		CloneURL: "https://git.example.invalid/team/backend.git",
	})
	if err != nil {
		t.Fatal(err)
	}

	// 1. Mid-run branch switch AND switch-back BEFORE verify -> MUST be detected & paused!
	resolved, err := svc.resolveLoop(ctx, "ct_p04", loopRequest{RepositoryID: "repo-p", CommandID: "cmd_1"})
	if err != nil {
		t.Fatal(err)
	}
	resolved.defaults()
	resolved.ID = "loop_midreturn"
	resolved.LeaseID = "lease_1"
	resolved.Status = "queued"
	svc.Loops.skipPreflight = true
	svc.Loops.run = func(c context.Context, st CollabLoopState) (string, error) {
		// Simulate switching to the release branch, reading data from the other branch, then switching back before the tool exits.
		runGitFor3548(t, st.WorkspacePath, "switch", "-q", "-c", "release")
		runGitFor3548(t, st.WorkspacePath, "switch", "-q", "monthly-export")
		_ = os.WriteFile(filepath.Join(st.WorkspacePath, "result.csv"), []byte("id\nR11\n"), 0o644)
		return "done", nil
	}
	svc.Loops.verify = func(c context.Context, st CollabLoopState) (string, error) { return "ok", nil }

	svc.Loops.mu.Lock()
	svc.Loops.states = []CollabLoopState{resolved}
	svc.Loops.mu.Unlock()
	if err := svc.Loops.advance(ctx, resolved); err != nil {
		t.Fatalf("advance returned unexpected err: %v", err)
	}
	afterMid := svc.Loops.find("ct_p04", "")
	if afterMid.Status == "done" {
		t.Fatalf("P0-4 regression: mid-run branch switch+return was NOT caught, loop finished done!")
	}
	if afterMid.WaitReason != "worktree_history_changed" {
		t.Fatalf("P0-4 regression: expected WaitReason=worktree_history_changed, got %q (status=%q err=%q)", afterMid.WaitReason, afterMid.Status, afterMid.LastError)
	}

	// 2. Mid-task repo retarget while waiting_human -> ApplyRemoteCommand MUST re-resolve to backWT and preserve feedback!
	topicRepo.Store("repo-backend")
	var ranDir string
	var ranPrompt string
	svc.Loops.run = func(c context.Context, st CollabLoopState) (string, error) {
		ranDir = st.WorkspacePath
		ranPrompt = st.GoalPrompt
		return "waiting_human: done check", nil
	}
	retargeted, err := svc.Loops.ApplyRemoteCommand(ctx, domain.CollabCommand{
		ID:              "cmd_reply_retarget",
		TopicID:         "ct_p04",
		RequestID:       "req_reply_retarget",
		Kind:            "reply",
		TargetRound:     1,
		QuestionID:      "q_1",
		PayloadMarkdown: "保留表头 AFTER-REPLY",
	}, commandMeta{RepositoryID: "repo-backend"})
	if err != nil {
		t.Fatalf("ApplyRemoteCommand with repo retarget failed: %v", err)
	}
	if retargeted.RepositoryID != "repo-backend" || retargeted.WorktreeID != backWT.ID || canonicalPath(retargeted.WorkspacePath) != canonicalPath(backWT.Path) {
		t.Fatalf("P0-4 regression: ApplyRemoteCommand stayed on old repo! got repo=%s wt=%s path=%s want=%s", retargeted.RepositoryID, retargeted.WorktreeID, retargeted.WorkspacePath, backWT.ID)
	}
	if retargeted.ThreadID != "" {
		t.Fatalf("P0-4 regression: old CLI ThreadID must be cleared on repo retarget")
	}
	_ = ranDir
	_ = ranPrompt

	// 3. Cancelled loop MUST NEVER be revived by a retargeted ApplyRemoteCommand!
	_, _ = svc.Loops.CancelLoop("ct_p04")
	if _, err := svc.Loops.ApplyRemoteCommand(ctx, domain.CollabCommand{
		ID:              "cmd_after_cancel",
		TopicID:         "ct_p04",
		RequestID:       "req_after_cancel",
		Kind:            "continue",
		TargetRound:     2,
		PayloadMarkdown: "should not revive",
	}, commandMeta{RepositoryID: "repo-p"}); !errors.Is(err, errLoopCancelled) {
		t.Fatalf("P0-4 regression: cancelled loop must reject retargeted command with errLoopCancelled, got %v", err)
	}
}
