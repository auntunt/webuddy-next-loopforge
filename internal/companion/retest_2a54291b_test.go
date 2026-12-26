package companion

import (
	"bytes"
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

func initTestBranchRepo(t *testing.T, dir, originURL string) (monthlySHA, devSHA string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	runGitCmd := func(args ...string) string {
		t.Helper()
		out, err := gitOutput(context.Background(), dir, args...)
		if err != nil {
			t.Fatalf("git %v failed: %v (%s)", args, err, out)
		}
		return strings.TrimSpace(out)
	}
	runGitCmd("init", "-b", "main")
	runGitCmd("config", "user.email", "test@example.invalid")
	runGitCmd("config", "user.name", "Test")
	if originURL != "" {
		runGitCmd("remote", "add", "origin", originURL)
	}
	if err := os.WriteFile(filepath.Join(dir, "rows.json"), []byte(`[{"id":"BASE"}]`), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitCmd("add", ".")
	runGitCmd("commit", "-m", "base")

	runGitCmd("checkout", "-b", "monthly-export")
	if err := os.WriteFile(filepath.Join(dir, "rows.json"), []byte(`[{"id":"A"},{"id":"C"}]`), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitCmd("add", ".")
	runGitCmd("commit", "-m", "monthly")
	monthlySHA = runGitCmd("rev-parse", "HEAD")

	runGitCmd("checkout", "main")
	runGitCmd("checkout", "-b", "v2-dev")
	if err := os.WriteFile(filepath.Join(dir, "rows.json"), []byte(`[{"id":"DEV-01"},{"id":"DEV-02"}]`), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitCmd("add", ".")
	runGitCmd("commit", "-m", "dev")
	devSHA = runGitCmd("rev-parse", "HEAD")
	runGitCmd("checkout", "main")
	return monthlySHA, devSHA
}

func TestRetest2a54291b_P002_DefaultEmptyProjectRejectsTeamReuse(t *testing.T) {
	home := t.TempDir()
	t.Setenv("WEBUDDY_COMPANION_HOME", home)
	t.Setenv("WEBUDDY_COMPANION_DISABLE_KEYRING", "1")
	repoDir := filepath.Join(t.TempDir(), "export-sample")
	initTestBranchRepo(t, repoDir, "https://example.invalid/acme/export-sample.git")

	cfg := DefaultConfig()
	cfg.WorktreeRoot = filepath.Join(home, "worktrees")
	cfg.RepoPaths = map[string]string{"proj-p": repoDir, "proj-q": repoDir}
	svc, err := NewService(cfg)
	if err != nil {
		t.Fatal(err)
	}

	// Existing team worktree on monthly-export bound to proj-p.
	teamWT, err := svc.Worktrees.EnsureWorktree(context.Background(), EnsureWorktreeRequest{
		ProjectID:  "proj-p",
		RepoPath:   repoDir,
		Branch:     "monthly-export",
		BaseBranch: "main",
		Title:      "team-monthly",
	})
	if err != nil {
		t.Fatalf("seed team worktree: %v", err)
	}

	router := NewServer(svc)
	// Leaving default dropdown untouched sends projectId="" and localOnly=false -> MUST reject 409 on existing team branch.
	body, _ := json.Marshal(map[string]any{
		"repoPath":   repoDir,
		"branch":     "monthly-export",
		"baseBranch": "main",
		"projectId":  "",
		"localOnly":  false,
	})
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/worktrees", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusConflict {
		t.Fatalf("expected 409 conflict when empty-project request hits existing team worktree %s, got %d: %s", teamWT.ID, rec.Code, rec.Body.String())
	}

	// Brand-new branch on ambiguous path with projectId="" & localOnly=false MUST persist LocalOnly=true.
	bodyNew, _ := json.Marshal(map[string]any{
		"repoPath":   repoDir,
		"branch":     "private-scratch",
		"baseBranch": "main",
		"projectId":  "",
		"localOnly":  false,
	})
	recNew := httptest.NewRecorder()
	reqNew := httptest.NewRequest(http.MethodPost, "/api/worktrees", bytes.NewReader(bodyNew))
	reqNew.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(recNew, reqNew)
	if recNew.Code != http.StatusOK {
		t.Fatalf("expected 200 for new local scratch branch, got %d: %s", recNew.Code, recNew.Body.String())
	}
	var resp struct {
		Worktree WorktreeEntry `json:"worktree"`
	}
	if err := json.Unmarshal(recNew.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if !resp.Worktree.LocalOnly || resp.Worktree.ProjectID != "" {
		t.Fatalf("expected new unmapped/ambiguous branch to persist LocalOnly=true and empty ProjectID, got %+v", resp.Worktree)
	}
}

func TestRetest2a54291b_P003_P004_P005_P107_TargetValidationAndSameRepoSwitch(t *testing.T) {
	home := t.TempDir()
	t.Setenv("WEBUDDY_COMPANION_HOME", home)
	t.Setenv("WEBUDDY_COMPANION_DISABLE_KEYRING", "1")
	repoDir := filepath.Join(t.TempDir(), "export-sample")
	monthlySHA, devSHA := initTestBranchRepo(t, repoDir, "https://example.invalid/acme/export-sample.git")

	var topicBaseBranch, topicHeadSHA string
	serverRepoCloneURL := "https://example.invalid/acme/export-sample.git"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/repositories":
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"id": "repo-p", "projectId": "proj-p", "name": "export-sample", "cloneUrl": serverRepoCloneURL},
			})
		case "/api/v1/work-items/ct_1":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"workItem": map[string]any{
					"id":            "ct_1",
					"projectId":     "proj-p",
					"repositoryId":  "repo-p",
					"title":         "月度导出",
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
	cfg.WorktreeRoot = filepath.Join(home, "worktrees")
	cfg.ServerURL = srv.URL
	cfg.APIToken = "tok_test"
	cfg.RepoPaths = map[string]string{"repo-p": repoDir, "proj-p": repoDir}
	svc, err := NewService(cfg)
	if err != nil {
		t.Fatal(err)
	}

	// Register ONLY v2-dev worktree.
	devWT, err := svc.Worktrees.EnsureWorktree(context.Background(), EnsureWorktreeRequest{
		ProjectID: "proj-p", RepoID: "repo-p", RepoPath: repoDir, Branch: "v2-dev", BaseBranch: "main", Title: "dev",
	})
	if err != nil {
		t.Fatal(err)
	}

	// P0-03: Topic explicitly asks for monthly-export@monthlySHA while only v2-dev is registered -> MUST reject!
	topicBaseBranch = "monthly-export"
	topicHeadSHA = monthlySHA
	if _, err := svc.resolveLoop(context.Background(), "ct_1", loopRequest{RepositoryID: "repo-p", ProjectID: "proj-p"}); err == nil {
		t.Fatalf("P0-03: expected resolveLoop to reject when sole worktree is v2-dev but topic requests monthly-export@%s", monthlySHA)
	}

	// Positive control: Topic asks for v2-dev@devSHA -> resolves v2-dev!
	topicBaseBranch = "v2-dev"
	topicHeadSHA = devSHA
	resolvedDev, err := svc.resolveLoop(context.Background(), "ct_1", loopRequest{RepositoryID: "repo-p", ProjectID: "proj-p"})
	if err != nil {
		t.Fatalf("expected matching v2-dev to resolve, got %v", err)
	}
	if canonicalPath(resolvedDev.WorkspacePath) != canonicalPath(devWT.Path) || resolvedDev.ExpectedBranch != "v2-dev" {
		t.Fatalf("unexpected resolved dev loop: path=%s branch=%s", resolvedDev.WorkspacePath, resolvedDev.ExpectedBranch)
	}

	// Register monthly-export too so we can test P0-04 same-repo branch switch during reply/continue.
	monthlyWT, err := svc.Worktrees.EnsureWorktree(context.Background(), EnsureWorktreeRequest{
		ProjectID: "proj-p", RepoID: "repo-p", RepoPath: repoDir, Branch: "monthly-export", BaseBranch: "main", Title: "monthly",
	})
	if err != nil {
		t.Fatal(err)
	}

	// Seed a waiting_human loop currently bound to monthly-export.
	svc.Loops.run = func(ctx context.Context, st CollabLoopState) (string, error) {
		return "waiting_human: done check", nil
	}
	svc.Loops.mu.Lock()
	seedState := CollabLoopState{
		ID:                   "loop_1",
		TopicID:              "ct_1",
		ProjectID:            "proj-p",
		RepositoryID:         "repo-p",
		WorktreeID:           monthlyWT.ID,
		WorkspacePath:        monthlyWT.Path,
		ExpectedBranch:       "monthly-export",
		ExpectedGitCommonDir: monthlyWT.GitCommonDir,
		ExpectedRepoOrigin:   "https://example.invalid/acme/export-sample.git",
		ThreadID:             "thread_old_monthly",
		Status:               "waiting_human",
		Round:                1,
		ContextVersion:       1,
		HistoryFeedback:      []string{"初始说明"},
	}
	if err := svc.Loops.save(&seedState); err != nil {
		svc.Loops.mu.Unlock()
		t.Fatal(err)
	}
	svc.Loops.mu.Unlock()

	// P0-04: Topic changes same-repo target to v2-dev@devSHA; reply command arrives with new meta -> must switch to devWT and clear old ThreadID!
	topicBaseBranch = "v2-dev"
	topicHeadSHA = devSHA
	switched, err := svc.Loops.ApplyRemoteCommand(context.Background(), domain.CollabCommand{
		ID:              "cmd_reply_1",
		TopicID:         "ct_1",
		RequestID:       "req_reply_1",
		Kind:            "reply",
		QuestionID:      "q1",
		PayloadMarkdown: "AFTER-REPLY",
		TargetRound:     1,
	}, commandMeta{
		ContextVersion:     2,
		RepositoryID:       "repo-p",
		BaseBranch:         "v2-dev",
		HeadCommitSHA:      devSHA,
		BasePromptMarkdown: "新分支 v2-dev 正文",
	})
	if err != nil {
		t.Fatalf("P0-04 ApplyRemoteCommand failed: %v", err)
	}
	if canonicalPath(switched.WorkspacePath) != canonicalPath(devWT.Path) || switched.WorktreeID != devWT.ID || switched.ExpectedBranch != "v2-dev" {
		t.Fatalf("P0-04: expected redirect to devWT (%s / v2-dev), got path=%s wt=%s branch=%s", devWT.Path, switched.WorkspacePath, switched.WorktreeID, switched.ExpectedBranch)
	}
	if switched.ThreadID != "" {
		t.Fatalf("P0-04: expected old ThreadID to be cleared on branch switch, got %q", switched.ThreadID)
	}
	if !strings.Contains(switched.effectivePrompt(), "初始说明") {
		t.Fatalf("P0-04: expected prior HistoryFeedback to be preserved")
	}

	// P1-07: Explicit HTTPS default port :443 matches canonical HTTPS without port.
	if _, err := gitOutput(context.Background(), repoDir, "remote", "set-url", "origin", "https://example.invalid:443/acme/export-sample.git"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.resolveLoop(context.Background(), "ct_1", loopRequest{RepositoryID: "repo-p", ProjectID: "proj-p"}); err != nil {
		t.Fatalf("P1-07: expected https://...:443 origin to match https://... targetRepo, got %v", err)
	}

	// P0-05: Mismatched repo path (acme/other.git) MUST fail inside resolveLoop before any CLI call.
	if _, err := gitOutput(context.Background(), repoDir, "remote", "set-url", "origin", "https://example.invalid/acme/other.git"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.resolveLoop(context.Background(), "ct_1", loopRequest{RepositoryID: "repo-p", ProjectID: "proj-p"}); err == nil {
		t.Fatalf("P0-05: expected resolveLoop to block before execution when local origin points to acme/other.git")
	}

	// P0-05: Non-default SSH port :2222 MUST also fail before any CLI call.
	if _, err := gitOutput(context.Background(), repoDir, "remote", "set-url", "origin", "ssh://git@example.invalid:2222/acme/export-sample.git"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.resolveLoop(context.Background(), "ct_1", loopRequest{RepositoryID: "repo-p", ProjectID: "proj-p"}); err == nil {
		t.Fatalf("P0-05: expected resolveLoop to block before execution when local origin uses non-default port :2222")
	}
}

func TestRetest2a54291b_P106_HeadMonitorIgnoresNoopSameBranchSwitch(t *testing.T) {
	repoDir := filepath.Join(t.TempDir(), "switch-repo")
	initTestBranchRepo(t, repoDir, "")
	if _, err := gitOutput(context.Background(), repoDir, "checkout", "monthly-export"); err != nil {
		t.Fatal(err)
	}
	commonDir, err := canonicalGitCommonDir(context.Background(), repoDir)
	if err != nil {
		t.Fatal(err)
	}

	// Case 1: No-op `git switch -q monthly-export` while already on monthly-export -> MUST NOT trigger pause.
	mon1 := startWorkspaceHeadMonitor(context.Background(), CollabLoopState{
		WorkspacePath:        repoDir,
		ExpectedBranch:       "monthly-export",
		ExpectedGitCommonDir: commonDir,
	})
	defer mon1.Stop()
	if _, err := gitOutput(context.Background(), repoDir, "switch", "-q", "monthly-export"); err != nil {
		t.Fatal(err)
	}
	if mon1.switchedOrLost() {
		t.Fatalf("P1-06: no-op git switch to same branch monthly-export should not trigger switchedOrLost")
	}

	// Case 2: Real round-trip monthly-export -> v2-dev -> monthly-export -> MUST STILL trigger pause.
	mon2 := startWorkspaceHeadMonitor(context.Background(), CollabLoopState{
		WorkspacePath:        repoDir,
		ExpectedBranch:       "monthly-export",
		ExpectedGitCommonDir: commonDir,
	})
	defer mon2.Stop()
	if _, err := gitOutput(context.Background(), repoDir, "switch", "-q", "v2-dev"); err != nil {
		t.Fatal(err)
	}
	if _, err := gitOutput(context.Background(), repoDir, "switch", "-q", "monthly-export"); err != nil {
		t.Fatal(err)
	}
	if !mon2.switchedOrLost() {
		t.Fatalf("P1-06 control: real round-trip branch switch MUST still trigger switchedOrLost")
	}
}
