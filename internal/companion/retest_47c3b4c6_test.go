package companion

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func initMarkedGitRepo(t *testing.T, dir, marker string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := runGit(t.Context(), "", "init", "-q", "-b", "main", dir); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "PROJECT.txt"), []byte(marker+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := runGit(t.Context(), dir, "add", "."); err != nil {
		t.Fatal(err)
	}
	if err := runGit(t.Context(), dir, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "-q", "-m", "init "+marker); err != nil {
		t.Fatal(err)
	}
	return dir
}

func fileCloneURL(dir string) string {
	return (&url.URL{Scheme: "file", Path: filepath.ToSlash(dir)}).String()
}

func TestRetest47c3b4c6CloneCacheIsolationAndOriginGuard(t *testing.T) {
	// Credential-stripping & namespace preservation check.
	pNorm := normalizeCloneURLForIdentity("https://alice:secret@Git.Example.Invalid/P/orders.git/")
	qNorm := normalizeCloneURLForIdentity("https://bob:other@git.example.invalid/Q/orders.git")
	if pNorm == qNorm {
		t.Fatalf("distinct namespaces collapsed: %q vs %q", pNorm, qNorm)
	}
	if strings.Contains(pNorm, "secret") || strings.Contains(redactCloneURL("https://alice:secret@git.example.invalid/P/orders.git"), "secret") {
		t.Fatalf("credentials leaked in normalized/redacted URL: %q", pNorm)
	}

	root := t.TempDir()
	repoP := initMarkedGitRepo(t, filepath.Join(root, "P", "orders"), "P")
	repoQ := initMarkedGitRepo(t, filepath.Join(root, "Q", "orders"), "Q")
	urlP, urlQ := fileCloneURL(repoP), fileCloneURL(repoQ)

	svc := workspaceService(t)
	// Seed a legacy short-name cache directory pointing to P/orders to verify non-destructive migration.
	legacyCache := filepath.Join(svc.Config().RepoCacheRoot, "orders")
	if err := os.MkdirAll(filepath.Dir(legacyCache), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := runGit(t.Context(), "", "clone", "--", urlP, legacyCache); err != nil {
		t.Fatal(err)
	}

	wp, err := svc.Worktrees.EnsureWorktree(t.Context(), EnsureWorktreeRequest{
		ProjectID:  "proj-p",
		Title:      "P 订单",
		CloneURL:   urlP,
		Branch:     "monthly-export",
		BaseBranch: "main",
		Prompt:     "P-notes-118",
	})
	if err != nil {
		t.Fatalf("EnsureWorktree(P) failed: %v", err)
	}
	wq, err := svc.Worktrees.EnsureWorktree(t.Context(), EnsureWorktreeRequest{
		ProjectID:  "proj-q",
		Title:      "Q 订单",
		CloneURL:   urlQ,
		Branch:     "monthly-export",
		BaseBranch: "main",
		Prompt:     "Q-notes-733",
	})
	if err != nil {
		t.Fatalf("EnsureWorktree(Q) failed: %v", err)
	}

	if wp.ID == wq.ID || canonicalPath(wp.Path) == canonicalPath(wq.Path) {
		t.Fatalf("P and Q collided: P=%+v Q=%+v", wp, wq)
	}
	if canonicalPath(wp.RepoPath) == canonicalPath(wq.RepoPath) {
		t.Fatalf("P and Q shared clone cache repo: %s", wp.RepoPath)
	}
	// Legacy P cache must remain untouched.
	if _, err := os.Stat(filepath.Join(legacyCache, ".git")); err != nil {
		t.Fatalf("legacy cache should be preserved, got %v", err)
	}
	pMark, _ := os.ReadFile(filepath.Join(wp.Path, "PROJECT.txt"))
	qMark, _ := os.ReadFile(filepath.Join(wq.Path, "PROJECT.txt"))
	if strings.TrimSpace(string(pMark)) != "P" || strings.TrimSpace(string(qMark)) != "Q" {
		t.Fatalf("unexpected project markers: P=%q Q=%q", string(pMark), string(qMark))
	}
	pHead, _ := gitOutput(t.Context(), repoP, "rev-parse", "HEAD")
	qHead, _ := gitOutput(t.Context(), repoQ, "rev-parse", "HEAD")
	wpHead, _ := gitOutput(t.Context(), wp.Path, "rev-parse", "HEAD")
	wqHead, _ := gitOutput(t.Context(), wq.Path, "rev-parse", "HEAD")
	if strings.TrimSpace(wpHead) != strings.TrimSpace(pHead) || strings.TrimSpace(wqHead) != strings.TrimSpace(qHead) {
		t.Fatalf("HEAD mismatch: P(%s vs %s) Q(%s vs %s)", wpHead, pHead, wqHead, qHead)
	}
	if err := svc.Worktrees.VerifyIdentity(t.Context(), wq); err != nil {
		t.Fatalf("VerifyIdentity(Q) failed: %v", err)
	}
	// Tampering Q's origin to P must be rejected before write/launch.
	if err := runGit(t.Context(), wq.Path, "remote", "set-url", "origin", urlP); err != nil {
		t.Fatal(err)
	}
	if err := svc.Worktrees.VerifyIdentity(t.Context(), wq); err == nil {
		t.Fatalf("expected VerifyIdentity to reject tampered origin")
	}
}

func TestRetest47c3b4c6PhysicalWorktreeExclusivityBranchDriftAndHandoffVerify(t *testing.T) {
	root := t.TempDir()
	repoP := initMarkedGitRepo(t, filepath.Join(root, "P", "orders"), "P")
	svc := workspaceService(t)

	wp, err := svc.Worktrees.EnsureWorktree(t.Context(), EnsureWorktreeRequest{
		ProjectID:  "proj-p",
		Title:      "P 订单",
		RepoPath:   repoP,
		Branch:     "monthly-export",
		BaseBranch: "main",
		Prompt:     "P 独有交接 P-notes-118",
	})
	if err != nil {
		t.Fatal(err)
	}
	origHandoff, _ := os.ReadFile(wp.HandoffPath)

	// 1. Simulate legacy 614e13f5 registration ID & empty GitCommonDir.
	legacyID := "orders--monthly-export--monthly-export"
	legacyEntry := *wp
	legacyEntry.ID = legacyID
	legacyEntry.GitCommonDir = ""
	svc.Worktrees.mu.Lock()
	delete(svc.Worktrees.entries, wp.ID)
	svc.Worktrees.entries[legacyID] = legacyEntry
	svc.Worktrees.mu.Unlock()

	// Q trying to bind the same physical path must be rejected and preserve P's handoff.
	if _, err := svc.Worktrees.EnsureWorktree(t.Context(), EnsureWorktreeRequest{
		ProjectID:  "proj-q",
		Title:      "Q 订单",
		RepoPath:   repoP,
		Branch:     "monthly-export",
		BaseBranch: "main",
		Prompt:     "Q 独有交接 Q-notes-733",
	}); err == nil {
		t.Fatalf("expected cross-project physical worktree rebind after upgrade to be rejected")
	}
	afterRejectHandoff, _ := os.ReadFile(wp.HandoffPath)
	if string(afterRejectHandoff) != string(origHandoff) {
		t.Fatalf("P handoff modified after rejected Q bind")
	}

	// Same-project P re-opening after upgrade must migrate in place, keeping exactly 1 entry.
	migrated, err := svc.Worktrees.EnsureWorktree(t.Context(), EnsureWorktreeRequest{
		ProjectID:  "proj-p",
		Title:      "P 订单",
		RepoPath:   repoP,
		Branch:     "monthly-export",
		BaseBranch: "main",
		Prompt:     "P 独有交接 P-notes-118",
	})
	if err != nil {
		t.Fatalf("same-project upgrade reopen failed: %v", err)
	}
	if len(svc.Worktrees.List(t.Context(), nil)) != 1 {
		t.Fatalf("expected 1 worktree after legacy migration, got %d", len(svc.Worktrees.List(t.Context(), nil)))
	}

	// Control: same repo with a DIFFERENT branch creates an independent physical worktree cleanly.
	wqSplit, err := svc.Worktrees.EnsureWorktree(t.Context(), EnsureWorktreeRequest{
		ProjectID:  "proj-q",
		Title:      "Q 独立分支",
		RepoPath:   repoP,
		Branch:     "weekly-export",
		BaseBranch: "main",
		Prompt:     "Q 独有交接 Q-notes-733",
	})
	if err != nil {
		t.Fatalf("same-repo independent branch worktree failed: %v", err)
	}
	if canonicalPath(wqSplit.Path) == canonicalPath(migrated.Path) {
		t.Fatalf("expected separate physical worktree for different branch")
	}

	// 2. Simulate external IDE branch switch on P (monthly-export -> release).
	if err := runGit(t.Context(), migrated.Path, "switch", "-q", "-c", "release"); err != nil {
		t.Fatal(err)
	}
	// Q requesting branch "release" on the same repo hits P's physical directory and must be rejected.
	if _, err := svc.Worktrees.EnsureWorktree(t.Context(), EnsureWorktreeRequest{
		ProjectID:  "proj-q",
		Title:      "Q 冲突分支",
		RepoPath:   repoP,
		Branch:     "release",
		BaseBranch: "main",
		Prompt:     "Q 独有交接 Q-notes-733",
	}); err == nil {
		t.Fatalf("expected branch-switched physical worktree conflict with Q to be rejected")
	}
	// Launching PTY or materializing context on drifted P must return 409 worktree_branch_mismatch.
	h := NewServer(svc)
	var conflict struct {
		OK    bool   `json:"ok"`
		Code  string `json:"code"`
		Error string `json:"error"`
	}
	workspaceRequest(t, h, "POST", "/api/pty/sessions", map[string]any{
		"worktreeId": migrated.ID,
		"tool":       "codex",
	}, http.StatusConflict, &conflict)
	if conflict.Code != "worktree_branch_mismatch" {
		t.Fatalf("expected worktree_branch_mismatch, got %+v", conflict)
	}

	// 3. Switch P back to monthly-export, then tamper .webuddy-handoff.md with proj-q header;
	//    launching PTY must reject with 409 handoff_identity_mismatch and never start CLI.
	if err := runGit(t.Context(), migrated.Path, "switch", "-q", "monthly-export"); err != nil {
		t.Fatal(err)
	}
	tampered := "# Webuddy Local Handoff Context\n\n- **Project**: `proj-q`\n- **Branch**: `monthly-export`\n\n## Initial Instructions\n\nQ-notes-733\n"
	if err := os.WriteFile(migrated.HandoffPath, []byte(tampered), 0o600); err != nil {
		t.Fatal(err)
	}
	var handoffConflict struct {
		OK    bool   `json:"ok"`
		Code  string `json:"code"`
		Error string `json:"error"`
	}
	workspaceRequest(t, h, "POST", "/api/pty/sessions", map[string]any{
		"worktreeId": migrated.ID,
		"tool":       "claude",
	}, http.StatusConflict, &handoffConflict)
	if handoffConflict.Code != "handoff_identity_mismatch" {
		t.Fatalf("expected handoff_identity_mismatch, got %+v", handoffConflict)
	}
}

func TestRetest47c3b4c6ManualWorktreeAuthorizedProjectInference(t *testing.T) {
	root := t.TempDir()
	repoP := initMarkedGitRepo(t, filepath.Join(root, "P", "orders"), "P")
	repoQ := initMarkedGitRepo(t, filepath.Join(root, "Q", "orders"), "Q")
	repoR := initMarkedGitRepo(t, filepath.Join(root, "R", "orders"), "R")
	repoAmbig := initMarkedGitRepo(t, filepath.Join(root, "S", "shared"), "S")

	// Mock remote server authorizing proj-p and proj-q (and NOT proj-secret).
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/health":
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
		case "/api/auth/current":
			_ = json.NewEncoder(w).Encode(map[string]any{"user": map[string]any{"id": 1, "loginName": "alice", "isGuest": false}})
		case "/api/projects":
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"id": "proj-p", "key": "P", "name": "P"},
				{"id": "proj-q", "key": "Q", "name": "Q"},
			})
		case "/api/repositories":
			_ = json.NewEncoder(w).Encode([]map[string]any{})
		case "/api/issues", "/api/reviews", "/api/runs":
			_ = json.NewEncoder(w).Encode([]any{})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer ts.Close()

	svc := workspaceService(t)
	cfg := svc.Config()
	cfg.ServerURL = ts.URL
	cfg.APIToken = "test-pat-token"
	cfg.RepoPaths = map[string]string{
		"proj-p":      repoP,
		"proj-q":      repoQ,
		"proj-secret": repoR,
		"ambig-1":     repoAmbig,
	}
	if err := svc.UpdateConfig(cfg); err != nil {
		t.Fatal(err)
	}
	h := NewServer(svc)

	// 1. Unique authorized mapping -> auto-associates proj-q (NOT proj-p).
	var resQ struct {
		OK       bool          `json:"ok"`
		Worktree WorktreeEntry `json:"worktree"`
	}
	workspaceRequest(t, h, "POST", "/api/worktrees", map[string]any{
		"repoPath":   repoQ,
		"branch":     "manual-q",
		"baseBranch": "main",
	}, http.StatusOK, &resQ)
	if resQ.Worktree.ProjectID != "proj-q" {
		t.Fatalf("expected manual worktree for Q to bind proj-q, got %q", resQ.Worktree.ProjectID)
	}

	// 2. Explicit localOnly=true preserves pure local mode even when mapping exists.
	var resLocal struct {
		OK       bool          `json:"ok"`
		Worktree WorktreeEntry `json:"worktree"`
	}
	workspaceRequest(t, h, "POST", "/api/worktrees", map[string]any{
		"repoPath":   repoQ,
		"branch":     "manual-q-local",
		"baseBranch": "main",
		"localOnly":  true,
	}, http.StatusOK, &resLocal)
	if resLocal.Worktree.ProjectID != "" {
		t.Fatalf("expected localOnly worktree to stay unbound, got %q", resLocal.Worktree.ProjectID)
	}

	// 3. Unauthorized mapping / same basename "orders" (R/orders) must NOT infer proj-p, proj-q, or proj-secret.
	var resR struct {
		OK       bool          `json:"ok"`
		Worktree WorktreeEntry `json:"worktree"`
	}
	workspaceRequest(t, h, "POST", "/api/worktrees", map[string]any{
		"repoPath":   repoR,
		"branch":     "manual-r",
		"baseBranch": "main",
	}, http.StatusOK, &resR)
	if resR.Worktree.ProjectID != "" {
		t.Fatalf("unauthorized / basename-only repo must stay unbound, got %q", resR.Worktree.ProjectID)
	}

	// 4. Ambiguous mapping (two authorized projects pointing to same repo) must NOT guess.
	cfg = svc.Config()
	cfg.RepoPaths["proj-p"] = repoAmbig
	cfg.RepoPaths["proj-q"] = repoAmbig
	if err := svc.UpdateConfig(cfg); err != nil {
		t.Fatal(err)
	}
	var resAmbig struct {
		OK       bool          `json:"ok"`
		Worktree WorktreeEntry `json:"worktree"`
	}
	workspaceRequest(t, h, "POST", "/api/worktrees", map[string]any{
		"repoPath":   repoAmbig,
		"branch":     "manual-ambig",
		"baseBranch": "main",
	}, http.StatusOK, &resAmbig)
	if resAmbig.Worktree.ProjectID != "" {
		t.Fatalf("ambiguous repo mapping must stay unbound, got %q", resAmbig.Worktree.ProjectID)
	}
}
