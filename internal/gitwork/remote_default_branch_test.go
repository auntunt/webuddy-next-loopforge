package gitwork

import (
	"context"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestDetectRemoteDefaultBranchFindsMaster(t *testing.T) {
	bare := filepath.Join(t.TempDir(), "remote.git")
	work := filepath.Join(t.TempDir(), "work")
	run := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
		}
	}
	run("", "init", "--bare", "-b", "master", bare)
	run("", "clone", bare, work)
	run(work, "config", "user.name", "Test")
	run(work, "config", "user.email", "test@example.com")
	run(work, "checkout", "-b", "master")
	run(work, "commit", "--allow-empty", "-m", "init")
	run(work, "push", "-u", "origin", "master")

	got := DetectRemoteDefaultBranch(context.Background(), bare)
	if got != "master" {
		t.Fatalf("DetectRemoteDefaultBranch() = %q, want %q", got, "master")
	}
}
