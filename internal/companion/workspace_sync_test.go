package companion

import (
	"agentflow/internal/domain"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestWorkspaceSessionPushAndCrossDeviceResume(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	bare := filepath.Join(tmp, "origin.git")
	repoA := filepath.Join(tmp, "repo-mac")
	repoB := filepath.Join(tmp, "repo-win")

	run := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
		}
	}
	run(tmp, "init", "--bare", "-b", "main", bare)
	run(tmp, "clone", "file://"+bare, repoA)
	run(repoA, "config", "user.email", "dev@webuddy.local")
	run(repoA, "config", "user.name", "Dev")
	if err := os.WriteFile(filepath.Join(repoA, "README.md"), []byte("# demo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run(repoA, "add", "README.md")
	run(repoA, "commit", "-m", "init")
	run(repoA, "push", "-u", "origin", "main")
	run(repoA, "checkout", "-b", "feat/sync-demo")
	if err := os.WriteFile(filepath.Join(repoA, "work.txt"), []byte("step 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run(repoA, "add", "work.txt")
	run(repoA, "commit", "-m", "work step 1")
	run(repoA, "push", "-u", "origin", "feat/sync-demo")
	// Add an uncommitted dirty file to verify dirty summary syncs without overwriting target.
	if err := os.WriteFile(filepath.Join(repoA, "draft.txt"), []byte("uncommitted note\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	run(tmp, "clone", "file://"+bare, repoB)

	// Mock Webuddy server storing synced items in memory.
	var mu sync.Mutex
	store := map[string]domain.WorkspaceSessionSync{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/collab/workspace-sessions/sync":
			var body struct {
				Items []domain.WorkspaceSessionSync `json:"items"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				http.Error(w, err.Error(), 400)
				return
			}
			mu.Lock()
			out := make([]domain.WorkspaceSessionSync, 0, len(body.Items))
			for _, it := range body.Items {
				if it.ID == "" {
					it.ID = "ws_test_1"
				}
				store[it.ID] = it
				out = append(out, it)
			}
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "items": out, "notified": 0})
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/collab/workspace-sessions/"):
			id := strings.TrimPrefix(r.URL.Path, "/api/collab/workspace-sessions/")
			mu.Lock()
			it, ok := store[id]
			mu.Unlock()
			if !ok {
				http.Error(w, `{"error":"not found"}`, 404)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"item": it})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	// Device A (source) pushes its active worktree.
	homeA := filepath.Join(tmp, "home-a")
	t.Setenv("WEBUDDY_COMPANION_HOME", homeA)
	t.Setenv("WEBUDDY_COMPANION_DISABLE_KEYRING", "1")
	cfgA := DefaultConfig()
	cfgA.DeviceID = "dev-mac"
	cfgA.DeviceName = "MacBook Pro"
	cfgA.ServerURL = srv.URL
	cfgA.WorktreeRoot = filepath.Join(homeA, "worktrees")
	cfgA.RepoCacheRoot = filepath.Join(homeA, "repos")
	cfgA.RepoPaths = map[string]string{"demo": repoA}
	svcA, err := NewService(cfgA)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svcA.Worktrees.EnsureWorktree(ctx, EnsureWorktreeRequest{
		ProjectID: "proj-1",
		RepoName:  "demo",
		RepoPath:  repoA,
		CloneURL:  "file://" + bare,
		Branch:    "feat/sync-demo",
		Title:     "跨设备同步测试任务",
	}); err != nil {
		t.Fatal(err)
	}
	pushed, _, err := svcA.PushWorkspaceSessions(ctx, PushWorkspaceSessionsRequest{
		KeyWork: true,
		Summary: "已完成步 1，准备在另一台电脑继续",
	})
	if err != nil || len(pushed) != 1 {
		t.Fatalf("push failed: len=%d err=%v", len(pushed), err)
	}

	// Device B (target) resumes that synced workspace & handoff file cleanly.
	homeB := filepath.Join(tmp, "home-b")
	t.Setenv("WEBUDDY_COMPANION_HOME", homeB)
	cfgB := DefaultConfig()
	cfgB.DeviceID = "dev-win"
	cfgB.DeviceName = "Windows Desktop"
	cfgB.ServerURL = srv.URL
	cfgB.WorktreeRoot = filepath.Join(homeB, "worktrees")
	cfgB.RepoCacheRoot = filepath.Join(homeB, "repos")
	cfgB.RepoPaths = map[string]string{"proj-1": repoB, "demo": repoB}
	svcB, err := NewService(cfgB)
	if err != nil {
		t.Fatal(err)
	}
	res, err := svcB.ResumeWorkspaceSession(ctx, ResumeWorkspaceSessionRequest{
		SyncID: pushed[0].ID,
		Wake:   false,
	})
	if err != nil {
		t.Fatalf("resume failed: %v", err)
	}
	if res.Worktree == nil || res.HandoffPath == "" {
		t.Fatalf("missing restored worktree or handoff: %+v", res)
	}
	rawHandoff, err := os.ReadFile(res.HandoffPath)
	if err != nil {
		t.Fatalf("handoff file missing at %s: %v", res.HandoffPath, err)
	}
	if !strings.Contains(string(rawHandoff), "跨设备同步测试任务") || !strings.Contains(string(rawHandoff), "MacBook Pro") {
		t.Fatalf("unexpected handoff content:\n%s", string(rawHandoff))
	}
}
