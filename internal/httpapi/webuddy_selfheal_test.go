package httpapi

import (
	"context"
	"os/exec"
	"path/filepath"
	"testing"

	"agentflow/internal/domain"
	"agentflow/internal/repo"
)

func TestSelfHealScanFixesBranchMismatchAndRecordsReviewableIncident(t *testing.T) {
	store, err := repo.OpenTest()
	if err != nil {
		t.Fatalf("open test store: %v", err)
	}
	t.Cleanup(store.Close)

	// Isolate self-heal store to a temp file
	origPath := defaultSelfHealStore.path
	origItems := defaultSelfHealStore.items
	origReady := defaultSelfHealStore.ready
	defaultSelfHealStore.path = filepath.Join(t.TempDir(), "selfheal.json")
	defaultSelfHealStore.items = nil
	defaultSelfHealStore.ready = false
	t.Cleanup(func() {
		defaultSelfHealStore.path = origPath
		defaultSelfHealStore.items = origItems
		defaultSelfHealStore.ready = origReady
	})

	// Create a real bare repo whose HEAD is master
	bare := filepath.Join(t.TempDir(), "gitee-like.git")
	work := filepath.Join(t.TempDir(), "work")
	run := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, string(out))
		}
	}
	run("", "init", "--bare", "-b", "master", bare)
	run("", "clone", bare, work)
	run(work, "config", "user.name", "Test")
	run(work, "config", "user.email", "test@example.com")
	run(work, "checkout", "-b", "master")
	run(work, "commit", "--allow-empty", "-m", "init")
	run(work, "push", "-u", "origin", "master")

	_ = store.PutProject(domain.Project{ID: "p-heal", Name: "自愈测试项目"})
	_ = store.PutRepository(domain.Repository{
		ID:            "repo-heal",
		ProjectID:     "p-heal",
		Name:          "gitee-like",
		CloneURL:      bare,
		DefaultBranch: "main", // mismatched!
	})

	fixed, checked := runSelfHealScan(context.Background(), store, map[string]bool{"p-heal": true}, "agent-mcp")
	if checked != 1 {
		t.Fatalf("expected checked=1, got %d", checked)
	}
	if len(fixed) == 0 {
		t.Fatalf("expected at least 1 self-heal fix")
	}
	updatedRepo, ok := store.Repository("repo-heal")
	if !ok || updatedRepo.DefaultBranch != "master" {
		t.Fatalf("expected repo defaultBranch healed to master, got %q", updatedRepo.DefaultBranch)
	}

	// Mark reviewed
	var branchIncID string
	for _, inc := range defaultSelfHealStore.List() {
		if inc.Category == "repo_branch_mismatch" {
			branchIncID = inc.ID
			break
		}
	}
	if branchIncID == "" {
		t.Fatalf("expected repo_branch_mismatch incident in ledger")
	}
	rev, ok := defaultSelfHealStore.MarkReviewed(branchIncID, "auntlee", "已在添加仓库和克隆兜底两层固化")
	if !ok || rev.Status != "reviewed" || rev.ReviewNote == "" {
		t.Fatalf("expected reviewed incident, got %+v", rev)
	}
}
