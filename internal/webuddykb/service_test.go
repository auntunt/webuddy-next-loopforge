package webuddykb

import (
	"os"
	"path/filepath"
	"testing"
)

func TestEmbeddedBridgeResolutionWithoutSourceTree(t *testing.T) {
	t.Setenv("WEBUDDY_CORE_DIR", "")
	tmpWD := t.TempDir()
	origWD, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(tmpWD); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(origWD) })

	bridgePath, err := extractEmbeddedBridge()
	if err != nil {
		t.Fatalf("extractEmbeddedBridge failed: %v", err)
	}
	root := filepath.Dir(bridgePath)
	for _, rel := range []string{"bridge.py", filepath.Join("kb", "crypto-sm.md"), filepath.Join("tmh", "__init__.py")} {
		if _, err := os.Stat(filepath.Join(root, rel)); err != nil {
			t.Fatalf("expected extracted file %s: %v", rel, err)
		}
	}

	svc := NewService()
	ok, reason, source := svc.HealthStatus()
	if !ok {
		t.Fatalf("expected embedded HealthStatus ok=true, got reason=%q source=%q", reason, source)
	}
	if source != "embedded" {
		t.Fatalf("expected source=embedded outside source tree, got %q (path=%q)", source, svc.BridgePath)
	}
}

func TestKBMutationInvalidatesOverview(t *testing.T) {
	t.Setenv("WEBUDDY_KB_NO_WORKER", "1")
	root := t.TempDir()
	script := filepath.Join(root, "python")
	if err := os.WriteFile(script, []byte(`#!/bin/sh
printf x >> "$0.count"
echo '{}'
`), 0700); err != nil {
		t.Fatal(err)
	}
	svc := &Service{PythonBin: script, BridgePath: script}
	overview := func(want string) {
		t.Helper()
		if _, err := svc.Overview(t.Context(), root); err != nil {
			t.Fatal(err)
		}
		if calls, err := os.ReadFile(script + ".count"); err != nil || string(calls) != want {
			t.Fatalf("calls %q, want %q: %v", calls, want, err)
		}
	}
	overview("x")
	overview("x")
	before := RepoFingerprint(root)
	if _, err := svc.KBCommit(t.Context(), root+"/.", "page", "title", "summary", "body", "user"); err != nil {
		t.Fatal(err)
	}
	if RepoFingerprint(root) == before {
		t.Fatal("fingerprint unchanged after commit")
	}
	overview("xxx")
}
