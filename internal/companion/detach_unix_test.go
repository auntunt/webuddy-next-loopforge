//go:build unix

package companion

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestStartDetachedSurvivesCtxCancel(t *testing.T) {
	sleep, err := exec.LookPath("sleep")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	pidFile := filepath.Join(dir, "pid")
	t.Setenv("PID_FILE", pidFile)
	t.Setenv("SLEEP_BIN", sleep)
	if err := os.WriteFile(filepath.Join(dir, "sleep"), []byte("#!/bin/sh\necho $$ > \"$PID_FILE\"\nexec \"$SLEEP_BIN\" \"$@\"\n"), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	if err := startDetached("sleep", "2"); err != nil {
		t.Fatal(err)
	}
	cancel()
	<-ctx.Done()
	time.Sleep(200 * time.Millisecond)
	raw, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil || pid <= 0 || syscall.Kill(pid, 0) != nil {
		t.Fatalf("detached sleep not running: %d %v", pid, err)
	}
}
