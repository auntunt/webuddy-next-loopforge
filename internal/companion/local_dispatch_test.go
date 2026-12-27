package companion

import (
	"agentflow/internal/domain"
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestHandleWorkItemDispatchProxy_LaunchesLocalKimiLoop(t *testing.T) {
	ctx := context.Background()
	homeDir := t.TempDir()
	t.Setenv("HOME", homeDir)
	workDir := t.TempDir()
	binDir := t.TempDir()

	// Initialize clean local repo matching repo-gh-wexam.
	if err := runGit(ctx, workDir, "init", "-b", "main"); err != nil {
		t.Fatal(err)
	}
	for _, kv := range [][2]string{{"user.name", "Test"}, {"user.email", "test@example.com"}} {
		if err := runGit(ctx, workDir, "config", "--local", kv[0], kv[1]); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(workDir, "README.md"), []byte("# demo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := runGit(ctx, workDir, "add", "README.md"); err != nil {
		t.Fatal(err)
	}
	if err := runGit(ctx, workDir, "commit", "-m", "init"); err != nil {
		t.Fatal(err)
	}

	// Fake kimi binary records args and creates a deliverable file.
	argsFile := filepath.Join(homeDir, "kimi-args.txt")
	fakeKimi := filepath.Join(binDir, "kimi")
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" > \"" + argsFile + "\"\necho 'guide ok' > GUIDE.md\necho 'done'\n"
	if err := os.WriteFile(fakeKimi, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	origLookup := lookupBinary
	t.Cleanup(func() { lookupBinary = origLookup })
	lookupBinary = func(name string) string {
		if name == "kimi" {
			return fakeKimi
		}
		return ""
	}

	var mu sync.Mutex
	var sawDispatchTool string
	var sawDispatchDevice string
	wi := domain.WorkItem{
		ID:             "wi_kimi_1",
		Key:            "WEX-1",
		ProjectID:      "wexam",
		RepositoryID:   "repo-gh-wexam",
		Title:          "生成新手使用指南",
		IntentMarkdown: "整理项目主要功能并生成 GUIDE.md",
		BaseBranch:     "main",
		ActiveRound:    1,
		Status:         domain.WorkItemStatusActive,
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/work-items/wi_kimi_1/dispatch":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			sawDispatchTool, _ = body["executorTool"].(string)
			sawDispatchDevice, _ = body["deviceId"].(string)
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":           true,
				"workItem":     wi,
				"deviceOnline": true,
				"appliedRules": []domain.CollabRuleRef{},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/work-items/wi_kimi_1":
			_ = json.NewEncoder(w).Encode(map[string]any{"workItem": wi})
		case r.Method == http.MethodGet && r.URL.Path == "/api/repositories":
			_ = json.NewEncoder(w).Encode([]RepoItem{{ID: "repo-gh-wexam", ProjectID: "wexam", Name: "wexam", DefaultBranch: "main"}})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
		}
	}))
	defer srv.Close()

	cfg := Config{
		ServerURL:     srv.URL,
		APIToken:      "tok_test",
		DeviceID:      "dev_local_test",
		WorktreeRoot:  filepath.Join(homeDir, "wt"),
		RepoCacheRoot: filepath.Join(homeDir, "repos"),
		RepoPaths:     map[string]string{"wexam": workDir, "repo-gh-wexam": workDir},
	}
	svc, err := NewService(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = svc.Loops.CancelLoopAndWait(context.Background(), "wi_kimi_1", "test cleanup", true)
	})
	h := NewServer(svc)

	reqBody := `{"requestId":"req_kimi_1","executorTool":"kimi","deviceId":"dev_local_test"}`
	req := httptest.NewRequest(http.MethodPost, "/api/v1/work-items/wi_kimi_1/dispatch", bytes.NewReader([]byte(reqBody)))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"localStarted":true`) {
		t.Fatalf("expected localStarted:true, got %s", rec.Body.String())
	}
	mu.Lock()
	if sawDispatchTool != "kimi" || sawDispatchDevice != "dev_local_test" {
		t.Fatalf("unexpected forwarded dispatch fields: tool=%q dev=%q", sawDispatchTool, sawDispatchDevice)
	}
	mu.Unlock()

	// Wait briefly for fake kimi to execute via runLoop.
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		if raw, rErr := os.ReadFile(argsFile); rErr == nil && strings.Contains(string(raw), "--auto") {
			if !strings.Contains(string(raw), "-p") || !strings.Contains(string(raw), "生成新手使用指南") {
				t.Fatalf("unexpected kimi invocation args: %s", string(raw))
			}
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for fake kimi loop execution")
}

func TestPreflightLoop_AcceptsKimi(t *testing.T) {
	dir := t.TempDir()
	origLookup := lookupBinary
	t.Cleanup(func() { lookupBinary = origLookup })
	lookupBinary = func(name string) string {
		if name == "kimi" {
			return "/Users/test/.kimi-code/bin/kimi"
		}
		return ""
	}
	if err := PreflightLoop(CollabLoopState{WorkspacePath: dir, Tool: "kimi"}); err != nil {
		t.Fatalf("expected kimi to pass PreflightLoop, got %v", err)
	}
	if err := PreflightLoop(CollabLoopState{WorkspacePath: dir, Tool: "kimi-code"}); err != nil {
		t.Fatalf("expected kimi-code alias to pass PreflightLoop, got %v", err)
	}
}
