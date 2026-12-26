package main

import (
	"context"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestBridgeStartupAndHealth(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEBUDDY_COMPANION_HOME", t.TempDir())
	t.Setenv("WEBUDDY_COMPANION_DISABLE_KEYRING", "1")
	t.Setenv("WEBUDDY_LISTEN_ADDR", "127.0.0.1:0")
	sidecar, err := filepath.Abs("../bin/webuddy-companion")
	if err != nil {
		t.Fatal(err)
	}
	if _, statErr := os.Stat(sidecar); statErr != nil {
		sidecar = filepath.Join(t.TempDir(), "webuddy-companion")
		repoRoot, err := filepath.Abs("..")
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command("go", "build", "-o", sidecar, "./cmd/webuddy-companion")
		cmd.Dir = repoRoot
		if out, buildErr := cmd.CombinedOutput(); buildErr != nil {
			t.Fatalf("fallback build webuddy-companion failed: %v\n%s", buildErr, string(out))
		}
	}
	t.Setenv("WEBUDDY_COMPANION_BIN", sidecar)

	app := NewApp()
	if err := app.ensureBridge(); err != nil {
		t.Fatalf("ensureBridge failed: %v", err)
	}
	defer app.shutdown(context.Background())

	url := app.GetBridgeURL()
	if !strings.HasPrefix(url, "http://127.0.0.1:") {
		t.Fatalf("unexpected bridge URL: %q", url)
	}

	resp, err := http.Get(url + "/api/health")
	if err != nil {
		t.Fatalf("GET /api/health failed: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 OK from bridge health, got %d", resp.StatusCode)
	}
}

func TestCompanionBinaryNamesWindows(t *testing.T) {
	win := companionBinaryNames("windows")
	if len(win) < 1 || win[0] != "webuddy-companion.exe" {
		t.Fatalf("expected webuddy-companion.exe first on windows, got %v", win)
	}
	mac := companionBinaryNames("darwin")
	if len(mac) != 1 || mac[0] != "webuddy-companion" {
		t.Fatalf("unexpected darwin binary names: %v", mac)
	}
}
