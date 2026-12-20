package companion

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"agentflow/internal/domain"
)

func TestRetestBecbc05f_P002_BoundWorkspaceUnavailableNeverFallsBackToRoot(t *testing.T) {
	home := t.TempDir()
	t.Setenv("WEBUDDY_COMPANION_HOME", home)
	t.Setenv("WEBUDDY_COMPANION_DISABLE_KEYRING", "1")
	repoDir := filepath.Join(t.TempDir(), "project-c")
	initTestBranchRepo(t, repoDir, "https://git.local.test/acme/export-sample.git")

	var topicBoundWT string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/repositories":
			_ = json.NewEncoder(w).Encode([]RepoItem{{
				ID:        "repo-p",
				ProjectID: "proj-p",
				Name:      "export-sample",
				LocalPath: repoDir,
				CloneURL:  "https://git.local.test/acme/export-sample.git",
			}})
		case "/api/collab/topics/ct_bound":
			_ = json.NewEncoder(w).Encode(CollabTopicDetail{
				Topic: domain.CollabTopic{
					ID:               "ct_bound",
					Title:            "绑定测试",
					ProjectID:        "proj-p",
					RepositoryID:     "repo-p",
					BoundWorkspaceID: topicBoundWT,
				},
			})
		default:
			w.WriteHeader(404)
		}
	}))
	defer ts.Close()

	cfg := DefaultConfig()
	cfg.ServerURL = ts.URL
	cfg.APIToken = "tok"
	cfg.WorktreeRoot = filepath.Join(home, "worktrees")
	cfg.RepoPaths = map[string]string{"proj-p": repoDir, "repo-p": repoDir}
	svc, err := NewService(cfg)
	if err != nil {
		t.Fatal(err)
	}

	// Case 1: pure-local worktree ID specified -> zero team candidates -> MUST reject instead of falling back to repo root.
	localWT, err := svc.Worktrees.EnsureWorktree(context.Background(), EnsureWorktreeRequest{
		RepoPath:   repoDir,
		Branch:     "monthly-export",
		BaseBranch: "main",
		LocalOnly:  true,
		Title:      "pure-local",
	})
	if err != nil {
		t.Fatal(err)
	}
	topicBoundWT = localWT.ID
	if _, err := svc.resolveLoop(context.Background(), "ct_bound", loopRequest{
		ProjectID:    "proj-p",
		RepositoryID: "repo-p",
		WorktreeID:   localWT.ID,
		Tool:         "codex",
		GoalPrompt:   "export",
	}); err == nil || !strings.Contains(err.Error(), "纯本地工作区") {
		t.Fatalf("P0-2 localOnly pin: expected pure-local rejection, got %v", err)
	}

	// Case 2: unregistered/expired bound workspace ID -> zero team candidates -> MUST reject instead of repo root.
	topicBoundWT = "project-c--monthly-export-expired"
	if _, err := svc.resolveLoop(context.Background(), "ct_bound", loopRequest{
		ProjectID:    "proj-p",
		RepositoryID: "repo-p",
		WorktreeID:   topicBoundWT,
		Tool:         "codex",
		GoalPrompt:   "export",
	}); err == nil || !strings.Contains(err.Error(), "未找到任务指定的已登记团队工作区") {
		t.Fatalf("P0-2 expired pin: expected missing bound workspace rejection, got %v", err)
	}

	// Control: no boundWorkspaceId -> normal repo root fallback still works.
	topicBoundWT = ""
	resolved, err := svc.resolveLoop(context.Background(), "ct_bound", loopRequest{
		ProjectID:    "proj-p",
		RepositoryID: "repo-p",
		Tool:         "codex",
		GoalPrompt:   "export",
	})
	if err != nil {
		t.Fatalf("P0-2 control without boundWorkspaceId should resolve to root, got %v", err)
	}
	if canonicalPath(resolved.WorkspacePath) != canonicalPath(repoDir) {
		t.Fatalf("expected root path %s, got %s", repoDir, resolved.WorkspacePath)
	}
}

func TestRetestBecbc05f_P003_P1A_P1B_CaseSensitiveBranchAndBranchBeforeExactSHA(t *testing.T) {
	// P0-3 & P1-B: case-sensitive branch matching picks exact Monthly-Export over monthly-export.
	lowerWT := WorktreeStatus{WorktreeEntry: WorktreeEntry{ID: "wt_lower", Path: "/tmp/lower", Branch: "monthly-export"}, CurrentBranch: "monthly-export", Exists: true}
	upperWT := WorktreeStatus{WorktreeEntry: WorktreeEntry{ID: "wt_upper", Path: "/tmp/upper", Branch: "Monthly-Export"}, CurrentBranch: "Monthly-Export", Exists: true}
	chosen, err := selectManagedWorktreeCandidate(context.Background(), domain.CollabTopic{
		ID:         "ct_case",
		BaseBranch: "Monthly-Export",
	}, "repo-p", "", []WorktreeStatus{lowerWT, upperWT})
	if err != nil {
		t.Fatalf("P1-B: expected unique exact case match for Monthly-Export, got err=%v", err)
	}
	if chosen.ID != "wt_upper" {
		t.Fatalf("P1-B: expected wt_upper, got %s", chosen.ID)
	}
	if _, err := selectManagedWorktreeCandidate(context.Background(), domain.CollabTopic{
		ID:         "ct_case_only_lower",
		BaseBranch: "Monthly-Export",
	}, "repo-p", "", []WorktreeStatus{lowerWT}); err == nil {
		t.Fatalf("P0-3: monthly-export must NOT satisfy explicit Monthly-Export")
	}

	// P1-A: monthly-export has merged v2-dev (so v2-dev HEAD is an ancestor of monthly-export).
	// Topic specifies BOTH baseBranch=monthly-export AND headCommitSha=devSHA -> MUST pick monthly-export.
	home := t.TempDir()
	t.Setenv("WEBUDDY_COMPANION_HOME", home)
	t.Setenv("WEBUDDY_COMPANION_DISABLE_KEYRING", "1")
	repoDir := filepath.Join(t.TempDir(), "merged-repo")
	_, devSHA := initTestBranchRepo(t, repoDir, "https://git.local.test/acme/export-sample.git")
	if _, err := gitOutput(context.Background(), repoDir, "checkout", "monthly-export"); err != nil {
		t.Fatal(err)
	}
	if _, err := gitOutput(context.Background(), repoDir, "merge", "--no-ff", "-X", "ours", "v2-dev", "-m", "merge dev into monthly"); err != nil {
		t.Fatal(err)
	}
	if _, err := gitOutput(context.Background(), repoDir, "checkout", "main"); err != nil {
		t.Fatal(err)
	}
	cfg := DefaultConfig()
	cfg.WorktreeRoot = filepath.Join(home, "worktrees")
	svc, err := NewService(cfg)
	if err != nil {
		t.Fatal(err)
	}
	wtMonthly, err := svc.Worktrees.EnsureWorktree(context.Background(), EnsureWorktreeRequest{
		ProjectID: "proj-p", RepoID: "repo-p", RepoPath: repoDir, Branch: "monthly-export", BaseBranch: "main", Title: "monthly",
	})
	if err != nil {
		t.Fatal(err)
	}
	wtDev, err := svc.Worktrees.EnsureWorktree(context.Background(), EnsureWorktreeRequest{
		ProjectID: "proj-p", RepoID: "repo-p", RepoPath: repoDir, Branch: "v2-dev", BaseBranch: "main", Title: "dev",
	})
	if err != nil {
		t.Fatal(err)
	}
	cands := svc.Worktrees.List(context.Background(), nil)
	picked, err := selectManagedWorktreeCandidate(context.Background(), domain.CollabTopic{
		ID:            "ct_p1a",
		BaseBranch:    "monthly-export",
		HeadCommitSHA: devSHA,
	}, "repo-p", "", cands)
	if err != nil {
		t.Fatalf("P1-A: expected monthly-export to satisfy baseBranch+ancestor SHA, got err=%v", err)
	}
	if picked.ID != wtMonthly.ID {
		t.Fatalf("P1-A: expected monthly worktree %s, got %s", wtMonthly.ID, picked.ID)
	}
	// Control: when baseBranch is empty and headCommitSha == devSHA, exact HEAD (v2-dev) still wins.
	pickedExact, err := selectManagedWorktreeCandidate(context.Background(), domain.CollabTopic{
		ID:            "ct_exact",
		HeadCommitSHA: devSHA,
	}, "repo-p", "", cands)
	if err != nil || pickedExact.ID != wtDev.ID {
		t.Fatalf("P1-A control: expected exact HEAD match %s, got %+v err=%v", wtDev.ID, pickedExact, err)
	}
}

func TestRetestBecbc05f_P004_HeadSHAChangeToAncestorExactHEADSwitchesOnReply(t *testing.T) {
	home := t.TempDir()
	t.Setenv("WEBUDDY_COMPANION_HOME", home)
	t.Setenv("WEBUDDY_COMPANION_DISABLE_KEYRING", "1")
	repoDir := filepath.Join(t.TempDir(), "reply-sha-repo")
	_, devSHA := initTestBranchRepo(t, repoDir, "https://git.local.test/acme/export-sample.git")
	if _, err := gitOutput(context.Background(), repoDir, "checkout", "monthly-export"); err != nil {
		t.Fatal(err)
	}
	if _, err := gitOutput(context.Background(), repoDir, "merge", "--no-ff", "-X", "ours", "v2-dev", "-m", "merge dev into monthly"); err != nil {
		t.Fatal(err)
	}
	monthlyHead, err := gitOutput(context.Background(), repoDir, "rev-parse", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	monthlyHead = strings.TrimSpace(monthlyHead)
	if _, err := gitOutput(context.Background(), repoDir, "checkout", "main"); err != nil {
		t.Fatal(err)
	}

	topicHead := devSHA
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/repositories":
			_ = json.NewEncoder(w).Encode([]RepoItem{{
				ID:        "repo-p",
				ProjectID: "proj-p",
				Name:      "export-sample",
				LocalPath: repoDir,
				CloneURL:  "https://git.local.test/acme/export-sample.git",
			}})
		case "/api/collab/topics/ct_sha":
			_ = json.NewEncoder(w).Encode(CollabTopicDetail{
				Topic: domain.CollabTopic{
					ID:            "ct_sha",
					Title:         "SHA 改派",
					ProjectID:     "proj-p",
					RepositoryID:  "repo-p",
					HeadCommitSHA: topicHead,
				},
			})
		default:
			w.WriteHeader(404)
		}
	}))
	defer ts.Close()

	cfg := DefaultConfig()
	cfg.ServerURL = ts.URL
	cfg.APIToken = "tok"
	cfg.WorktreeRoot = filepath.Join(home, "worktrees")
	cfg.RepoPaths = map[string]string{"proj-p": repoDir, "repo-p": repoDir}
	svc, err := NewService(cfg)
	if err != nil {
		t.Fatal(err)
	}
	wtMonthly, err := svc.Worktrees.EnsureWorktree(context.Background(), EnsureWorktreeRequest{
		ProjectID: "proj-p", RepoID: "repo-p", RepoPath: repoDir, Branch: "monthly-export", BaseBranch: "main", Title: "monthly",
	})
	if err != nil {
		t.Fatal(err)
	}
	wtDev, err := svc.Worktrees.EnsureWorktree(context.Background(), EnsureWorktreeRequest{
		ProjectID: "proj-p", RepoID: "repo-p", RepoPath: repoDir, Branch: "v2-dev", BaseBranch: "main", Title: "dev",
	})
	if err != nil {
		t.Fatal(err)
	}

	svc.Loops.run = func(ctx context.Context, st CollabLoopState) (string, error) {
		return "waiting_human: confirm", nil
	}
	svc.Loops.mu.Lock()
	seed := CollabLoopState{
		ID:                   "loop_sha_1",
		TopicID:              "ct_sha",
		ProjectID:            "proj-p",
		RepositoryID:         "repo-p",
		WorktreeID:           wtMonthly.ID,
		WorkspacePath:        wtMonthly.Path,
		ExpectedBranch:       "monthly-export",
		TargetHeadCommitSHA:  monthlyHead,
		ExpectedGitCommonDir: wtMonthly.GitCommonDir,
		ExpectedRepoOrigin:   "https://git.local.test/acme/export-sample.git",
		ThreadID:             "thread_old",
		Status:               "waiting_human",
		Round:                1,
		ContextVersion:       1,
		Tool:                 "codex",
	}
	if err := svc.Loops.save(&seed); err != nil {
		svc.Loops.mu.Unlock()
		t.Fatal(err)
	}
	svc.Loops.mu.Unlock()

	switched, err := svc.Loops.ApplyRemoteCommand(context.Background(), domain.CollabCommand{
		ID:              "cmd_reply_sha",
		TopicID:         "ct_sha",
		RequestID:       "req_reply_sha",
		Kind:            "reply",
		QuestionID:      "q1",
		PayloadMarkdown: "保留表头",
		TargetRound:     1,
	}, commandMeta{
		ContextVersion: 1,
		RepositoryID:   "repo-p",
		HeadCommitSHA:  devSHA,
	})
	if err != nil {
		t.Fatalf("P0-4: ApplyRemoteCommand failed: %v", err)
	}
	if switched.WorktreeID != wtDev.ID || switched.ExpectedBranch != "v2-dev" {
		t.Fatalf("P0-4: expected reply to switch to exact HEAD worktree %s (v2-dev), got %s (%s)", wtDev.ID, switched.WorktreeID, switched.ExpectedBranch)
	}
	if switched.ThreadID != "" {
		t.Fatalf("P0-4: expected old ThreadID cleared on workspace switch, got %q", switched.ThreadID)
	}
}

func TestRetestBecbc05f_P006_GitSchemeAndCrossRegisteredLocalMirrorBlocked(t *testing.T) {
	// P0-6 Part A: git:// different path rejected, git:// same path accepted.
	want := normalizeCloneURLForIdentity("https://git.local.test/acme/export-sample.git")
	if !isNetworkGitOrigin("git://git.local.test/acme/other.git") {
		t.Fatalf("P0-6: git:// URL must be recognized as a network origin")
	}
	if sameGitOriginIdentity(want, normalizeCloneURLForIdentity("git://git.local.test/acme/other.git")) {
		t.Fatalf("P0-6: git:// with different path must not match")
	}
	if !sameGitOriginIdentity(want, normalizeCloneURLForIdentity("git://git.local.test/acme/export-sample.git")) {
		t.Fatalf("P0-6 control: git:// with identical host and path must match")
	}
	if !sameGitOriginIdentity(want, normalizeCloneURLForIdentity("git://git.local.test:9418/acme/export-sample.git")) {
		t.Fatalf("P0-6 control: git:// explicit default port 9418 must match")
	}
	if sameGitOriginIdentity(want, normalizeCloneURLForIdentity("git://git.local.test:9419/acme/export-sample.git")) {
		t.Fatalf("P0-6: git:// non-default port 9419 must not match")
	}

	// P0-6 Part B: local origin pointing to another registered repo (orders-q) blocked; own bare mirror allowed.
	tmp := t.TempDir()
	repoP := filepath.Join(tmp, "project-c")
	repoQ := filepath.Join(tmp, "orders-q")
	mirrorP := filepath.Join(tmp, "mirror-p.git")
	initTestBranchRepo(t, repoP, "https://git.local.test/acme/export-sample.git")
	initTestBranchRepo(t, repoQ, "https://git.local.test/acme/orders-q.git")
	if err := os.MkdirAll(mirrorP, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := gitOutput(context.Background(), mirrorP, "init", "--bare"); err != nil {
		t.Fatal(err)
	}
	repos := []RepoItem{
		{ID: "repo-p", ProjectID: "proj-p", Name: "export-sample", LocalPath: repoP, CloneURL: "https://git.local.test/acme/export-sample.git"},
		{ID: "repo-q", ProjectID: "proj-q", Name: "orders-q", LocalPath: repoQ, CloneURL: "https://git.local.test/acme/orders-q.git"},
	}
	cfg := DefaultConfig()
	cfg.RepoPaths = map[string]string{"repo-p": repoP, "proj-p": repoP, "repo-q": repoQ, "proj-q": repoQ}
	commonP, err := canonicalGitCommonDir(context.Background(), repoP)
	if err != nil {
		t.Fatal(err)
	}
	if conflict, _ := localOriginConflictsWithOtherRepo(context.Background(), repoQ, "repo-p", "proj-p", commonP, &repos[0], repos, cfg); !conflict {
		t.Fatalf("P0-6: local origin pointing to registered repo orders-q must be flagged as conflict")
	}
	if conflict, reason := localOriginConflictsWithOtherRepo(context.Background(), mirrorP, "repo-p", "proj-p", commonP, &repos[0], repos, cfg); conflict {
		t.Fatalf("P0-6 control: unregistered local bare mirror of P must be allowed, got conflict=%s", reason)
	}
}
