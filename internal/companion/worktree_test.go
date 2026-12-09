package companion

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func initTempGitRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
		}
	}
	run("init", "-b", "main")
	run("config", "user.name", "Test User")
	run("config", "user.email", "test@example.com")
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("add", "README.md")
	run("commit", "-m", "initial commit")
	return dir
}

func TestWorktreeLifecycleAndCleanGitExclude(t *testing.T) {
	t.Setenv("WEBUDDY_COMPANION_HOME", t.TempDir())
	t.Setenv("WEBUDDY_COMPANION_DISABLE_KEYRING", "1")

	repoDir := initTempGitRepo(t)
	cfg := DefaultConfig()
	mgr, err := NewWorktreeManager(&cfg)
	if err != nil {
		t.Fatalf("NewWorktreeManager: %v", err)
	}
	ctx := context.Background()

	entry, err := mgr.EnsureWorktree(ctx, EnsureWorktreeRequest{
		ProjectID:        "proj_1",
		TicketID:         "ISS-7",
		Title:            "Fix Auth Redirect",
		RepoPath:         repoDir,
		Branch:           "feat/auth-redirect",
		BaseBranch:       "main",
		Diagnosis:        "Redirect URI mismatch",
		BlockingFindings: []string{"Missing state check"},
		BlindSpots: []BlindSpotItem{
			{Title: "Session expiry", File: "auth.go", Line: 42, Severity: "high"},
		},
	})
	if err != nil {
		t.Fatalf("EnsureWorktree: %v", err)
	}
	if _, err := os.Stat(entry.Path); err != nil {
		t.Fatalf("expected worktree directory on disk: %v", err)
	}
	if _, err := os.Stat(entry.HandoffPath); err != nil {
		t.Fatalf("expected handoff markdown file: %v", err)
	}

	// .webuddy-handoff.md must be excluded via .git/info/exclude so git status stays clean.
	statusOut, err := gitOutput(ctx, entry.Path, "status", "--porcelain")
	if err != nil {
		t.Fatalf("git status failed: %v", err)
	}
	if strings.TrimSpace(statusOut) != "" {
		t.Fatalf("expected clean git status after handoff injection, got %q", statusOut)
	}

	// Re-calling EnsureWorktree for the already-checked-out branch must reuse the same worktree cleanly.
	entry2, err := mgr.EnsureWorktree(ctx, EnsureWorktreeRequest{
		RepoPath: repoDir,
		Branch:   "feat/auth-redirect",
	})
	if err != nil {
		t.Fatalf("EnsureWorktree reuse failed: %v", err)
	}
	eval1, _ := filepath.EvalSymlinks(entry.Path)
	eval2, _ := filepath.EvalSymlinks(entry2.Path)
	if eval2 != eval1 {
		t.Fatalf("expected reused worktree path %q, got %q", eval1, eval2)
	}

	// Create a real dirty file and verify List() + DiffStat().
	if err := os.WriteFile(filepath.Join(entry.Path, "README.md"), []byte("updated\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	items := mgr.List(ctx, nil)
	if len(items) != 1 || items[0].DirtyCount != 1 || items[0].SessionState != "ready" {
		t.Fatalf("unexpected List status: %+v", items)
	}
	diff, err := mgr.DiffStat(ctx, entry.Path, "main")
	if err != nil || len(diff.ChangedFiles) != 1 {
		t.Fatalf("unexpected DiffStat: %+v, err=%v", diff, err)
	}

	if err := mgr.Remove(ctx, entry.ID, true); err != nil {
		t.Fatalf("Remove worktree: %v", err)
	}
	if _, err := os.Stat(entry.Path); !os.IsNotExist(err) {
		t.Fatalf("expected worktree dir removed, got err=%v", err)
	}
}
