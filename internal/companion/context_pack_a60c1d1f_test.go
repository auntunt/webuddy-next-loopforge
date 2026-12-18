package companion

import (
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

func TestRetestA60c1d1fLaunchReturnsFreshContextStaleAfterReapproval(t *testing.T) {
	t.Setenv("WEBUDDY_COMPANION_HOME", t.TempDir())
	t.Setenv("WEBUDDY_COMPANION_DISABLE_KEYRING", "1")

	var mu sync.Mutex
	serverStatus := http.StatusOK
	revoked := false
	items := []SharedKBItem{
		{
			ID:        "skb-a60c",
			Title:     "导出规则",
			Summary:   "导出限制",
			Content:   "只导出已核验记录 A、C",
			Tags:      []string{"csv", "rule"},
			UpdatedAt: time.Now().UTC().Format(time.RFC3339Nano),
			Version:   1,
		},
	}

	central := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		st := serverStatus
		rev := revoked
		cur := make([]SharedKBItem, len(items))
		copy(cur, items)
		for i := range cur {
			cur[i].Revoked = rev
		}
		mu.Unlock()
		if st != http.StatusOK {
			w.WriteHeader(st)
			_, _ = w.Write([]byte(`{"error":"unavailable"}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/webuddy/kb/shared":
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "items": cur})
		case "/api/projects/proj-p/knowledge":
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "items": []SharedKBItem{}})
		case "/api/rules":
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "rules": []RuleItem{}})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer central.Close()

	repoDir := initTempGitRepo(t)
	binDir := t.TempDir()
	argvLog := filepath.Join(t.TempDir(), "argv.jsonl")
	stubScript := "#!/usr/bin/env python3\nimport json, os, sys\nwith open(" + jsonStringLiteral(argvLog) + ", 'a') as f:\n    f.write(json.dumps({'cwd': os.path.realpath(os.getcwd()), 'argv': sys.argv[1:]}) + '\\n')\n"
	for _, toolName := range []string{"codex", "sh-stub"} {
		if err := os.WriteFile(filepath.Join(binDir, toolName), []byte(stubScript), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", binDir+":"+os.Getenv("PATH"))
	t.Setenv("SHELL", filepath.Join(binDir, "sh-stub"))

	cfg := DefaultConfig()
	cfg.DeviceID = "dev-test"
	cfg.ServerURL = central.URL
	cfg.APIToken = "tok-test"
	cfg.RepoPaths = map[string]string{"proj-p": repoDir}
	svc, err := NewService(cfg)
	if err != nil {
		t.Fatal(err)
	}
	wt, err := svc.Worktrees.EnsureWorktree(t.Context(), EnsureWorktreeRequest{
		ProjectID: "proj-p",
		TicketID:  "local-a60c1d1f",
		Title:     "Reapproval Gate",
		RepoPath:  repoDir,
	})
	if err != nil {
		t.Fatal(err)
	}
	h := NewServer(svc)

	_, err = MaterializeContext(t.Context(), svc.Worktrees, svc.PTYs, MaterializeContextRequest{
		WorktreeID:   wt.ID,
		ProjectID:    "proj-p",
		SelectedKeys: []string{"shared_kb:skb-a60c"},
		Snippets: []ContextSnippet{{
			ID:      items[0].ID,
			Source:  "shared_kb",
			Title:   items[0].Title,
			Summary: items[0].Summary,
			Content: items[0].Content,
			Tags:    items[0].Tags,
			Version: items[0].Version,
		}},
		Mode: "replace",
	})
	if err != nil {
		t.Fatalf("MaterializeContext failed: %v", err)
	}

	launch := func() (map[string]any, string) {
		prevRaw, _ := os.ReadFile(argvLog)
		prevN := len(strings.Split(strings.TrimSpace(string(prevRaw)), "\n"))
		if strings.TrimSpace(string(prevRaw)) == "" {
			prevN = 0
		}
		var resp map[string]any
		workspaceRequest(t, h, http.MethodPost, "/api/pty/sessions", map[string]any{
			"worktreeId": wt.ID,
			"tool":       "codex",
		}, http.StatusOK, &resp)
		sessMap := resp["session"].(map[string]any)
		sess, ok := svc.PTYs.Get(sessMap["id"].(string))
		if !ok {
			t.Fatal("missing launched pty session")
		}
		select {
		case <-sess.done:
		case <-time.After(5 * time.Second):
			t.Fatal("CLI stub did not exit")
		}
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			raw, _ := os.ReadFile(argvLog)
			lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
			if strings.TrimSpace(string(raw)) != "" && len(lines) > prevN {
				return resp, lines[len(lines)-1]
			}
			time.Sleep(15 * time.Millisecond)
		}
		return resp, ""
	}

	// 1. Revoked rule -> launch must skip .webuddy/context.md and return stale contextStale.
	mu.Lock()
	revoked = true
	mu.Unlock()
	resp1, argv1 := launch()
	if skipped, _ := resp1["contextSkipped"].(bool); !skipped {
		t.Fatalf("expected contextSkipped=true when revoked, got %+v", resp1)
	}
	st1, ok := resp1["contextStale"].(map[string]any)
	if !ok || st1["status"] != "stale" || st1["safeToAutoReference"] != false {
		t.Fatalf("expected stale contextStale when revoked, got %+v", resp1["contextStale"])
	}
	if strings.Contains(argv1, ".webuddy/context.md") {
		t.Fatalf("revoked rule must not be auto-referenced on launch: %s", argv1)
	}

	// 2. Re-approve identical rule -> launch must auto-reference AND return contextStale.status == "fresh".
	mu.Lock()
	revoked = false
	mu.Unlock()
	resp2, argv2 := launch()
	if skipped, _ := resp2["contextSkipped"].(bool); skipped {
		t.Fatalf("expected contextSkipped false/absent after re-approval, got %+v", resp2)
	}
	st2, ok := resp2["contextStale"].(map[string]any)
	if !ok || st2["status"] != "fresh" || st2["safeToAutoReference"] != true || st2["hasStale"] != false {
		t.Fatalf("expected fresh safeToAutoReference contextStale after re-approval, got %+v", resp2["contextStale"])
	}
	if !strings.Contains(argv2, ".webuddy/context.md") {
		t.Fatalf("re-approved rule should auto-reference .webuddy/context.md on launch: %s", argv2)
	}

	// 3. Upstream 503 offline -> must NOT report fresh; must skip and report unreachable.
	mu.Lock()
	serverStatus = http.StatusServiceUnavailable
	mu.Unlock()
	resp3, argv3 := launch()
	if skipped, _ := resp3["contextSkipped"].(bool); !skipped {
		t.Fatalf("expected contextSkipped=true on 503, got %+v", resp3)
	}
	st3, ok := resp3["contextStale"].(map[string]any)
	if !ok || st3["status"] != "unreachable" || st3["safeToAutoReference"] != false {
		t.Fatalf("expected unreachable contextStale on 503, got %+v", resp3["contextStale"])
	}
	if strings.Contains(argv3, ".webuddy/context.md") {
		t.Fatalf("unreachable context must not be auto-referenced: %s", argv3)
	}
}
