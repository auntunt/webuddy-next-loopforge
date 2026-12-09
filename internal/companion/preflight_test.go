package companion

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestRunRiskCheckTempRepo(t *testing.T) {
	t.Setenv("WEBUDDY_COMPANION_HOME", t.TempDir())
	t.Setenv("WEBUDDY_COMPANION_DISABLE_KEYRING", "1")

	repoDir := initTempGitRepo(t)
	if err := os.WriteFile(filepath.Join(repoDir, "README.md"), []byte("changed\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	cfg := DefaultConfig()
	res, err := RunRiskCheck(context.Background(), cfg, repoDir, "")
	if err != nil {
		t.Fatalf("RunRiskCheck failed: %v", err)
	}
	if res.Tier == "" || res.Engine == "" {
		t.Fatalf("expected non-empty tier and engine, got %+v", res)
	}
}
