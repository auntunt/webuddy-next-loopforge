package companion

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func workspaceService(t *testing.T) *Service {
	t.Helper()
	t.Setenv("WEBUDDY_COMPANION_HOME", t.TempDir())
	t.Setenv("WEBUDDY_COMPANION_DISABLE_KEYRING", "1")
	svc, err := NewService(DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		svc.PTYs.CloseAll()
		for _, summary := range svc.PTYs.List() {
			session, _ := svc.PTYs.Get(summary.ID)
			select {
			case <-session.done:
			case <-time.After(5 * time.Second):
				t.Errorf("PTY did not stop: %s", summary.ID)
			}
		}
	})
	return svc
}

func workspaceRequest(t *testing.T, h http.Handler, method, path string, body any, want int, result any) {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(method, path, bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != want {
		t.Fatalf("%s: got %d, want %d: %s", path, w.Code, want, w.Body.String())
	}
	if result != nil {
		if err := json.Unmarshal(w.Body.Bytes(), result); err != nil {
			t.Fatal(err)
		}
	}
}

func TestWorktreeRemoveProtectsDirtyAndSupportsKeepFiles(t *testing.T) {
	svc := workspaceService(t)
	m := svc.Worktrees
	req := EnsureWorktreeRequest{RepoPath: initTempGitRepo(t), Branch: "protect"}
	wt, err := m.EnsureWorktree(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(wt.Path, "未提交 文件.txt")
	if err := os.WriteFile(file, []byte("draft"), 0600); err != nil {
		t.Fatal(err)
	}
	var dirty *ErrWorktreeDirty
	if err := m.Remove(t.Context(), wt.ID, false); !errors.As(err, &dirty) || !slices.Contains(dirty.DirtyFiles, filepath.Base(file)) {
		t.Fatalf("expected dirty error, got %#v", err)
	}
	h := NewServer(svc)
	path := "/api/worktrees/" + wt.ID
	for _, suffix := range []string{"", "?force=true"} {
		var conflict struct {
			OK          bool
			Code, Error string
			DirtyFiles  []string
		}
		workspaceRequest(t, h, "DELETE", path+suffix, nil, 409, &conflict)
		if conflict.OK || conflict.Code != "worktree_dirty" || conflict.Error != dirty.Error() || !slices.Equal(conflict.DirtyFiles, dirty.DirtyFiles) {
			t.Fatalf("%+v", conflict)
		}
	}
	workspaceRequest(t, h, "DELETE", path+"?keepFiles=1&force=1", nil, 200, nil)
	if _, ok := m.Get(wt.ID); ok {
		t.Fatal("still registered")
	}
	if raw, err := os.ReadFile(file); err != nil || string(raw) != "draft" {
		t.Fatalf("lost draft: %q %v", raw, err)
	}
	again, err := m.EnsureWorktree(t.Context(), req)
	if err != nil || again.ID != wt.ID {
		t.Fatalf("reuse: %+v %v", again, err)
	}
	workspaceRequest(t, h, "DELETE", path+"?force=1", nil, 200, nil)
	if _, err := os.Stat(wt.Path); !os.IsNotExist(err) {
		t.Fatalf("directory remains: %v", err)
	}
}

func TestInjectRejectsMismatchedSessionWorktree(t *testing.T) {
	svc := workspaceService(t)
	a, b := t.TempDir(), t.TempDir()
	t.Setenv("SHELL", "/bin/sh")
	svc.Worktrees.entries["a"] = WorktreeEntry{ID: "a", Path: a}
	svc.Worktrees.entries["b"] = WorktreeEntry{ID: "b", Path: b}
	session, err := svc.PTYs.Start("a", a, "shell", "", 80, 24)
	if err != nil {
		t.Fatal(err)
	}
	h := NewServer(svc)
	for _, body := range []map[string]string{
		{"injectSessionId": session.ID, "worktreeId": "b"},
		{"sessionId": session.ID, "worktreePath": b},
		{"sessionId": session.ID, "worktreeId": "b", "worktreePath": a},
		{"sessionId": session.ID, "worktreeId": "a", "worktreePath": b},
	} {
		var conflict struct {
			OK          bool
			Code, Error string
		}
		workspaceRequest(t, h, "POST", "/api/context/materialize", body, 409, &conflict)
		if conflict.OK || conflict.Code != "session_worktree_mismatch" || conflict.Error != ErrSessionWorktreeMismatch.Error() {
			t.Fatalf("%+v", conflict)
		}
		for _, dir := range []string{a, b} {
			if _, err := os.Stat(filepath.Join(dir, ".webuddy")); !os.IsNotExist(err) {
				t.Fatalf("unexpected write in %s", dir)
			}
		}
	}
}

func TestSessionLaunchAutoInjectsHandoffPrompt(t *testing.T) {
	svc := workspaceService(t)
	bin, dir := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "codex"), []byte("#!/bin/sh\nprintf '%s' \"$1\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	if err := os.Mkdir(filepath.Join(dir, ".webuddy"), 0700); err != nil {
		t.Fatal(err)
	}
	h := NewServer(svc)
	for _, name := range []string{"context.md", "task.md", "collab-drop.md", ""} {
		prompt, want := "", ".webuddy/"+name
		if name == "" {
			prompt = "explicit prompt"
			want = prompt
		} else if err := os.WriteFile(filepath.Join(dir, ".webuddy", name), []byte("task"), 0600); err != nil {
			t.Fatal(err)
		}
		var res struct{ Session PTYSessionSummary }
		workspaceRequest(t, h, "POST", "/api/pty/sessions", map[string]string{"tool": "codex", "path": dir, "prompt": prompt}, 200, &res)
		session, ok := svc.PTYs.Get(res.Session.ID)
		if !ok {
			t.Fatal("missing PTY session")
		}
		select {
		case <-session.done:
		case <-time.After(5 * time.Second):
			t.Fatal("CLI did not exit")
		}
		output, _, cancel := session.Subscribe()
		cancel()
		if !strings.Contains(string(output), want) || (prompt != "" && string(output) != prompt) {
			t.Fatalf("CLI received %q, want %q", output, want)
		}
	}
}
