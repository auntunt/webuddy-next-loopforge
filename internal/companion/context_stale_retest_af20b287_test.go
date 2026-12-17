package companion

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestRetestAf20b287ContextDigestStaleAndLaunchGate(t *testing.T) {
	t.Setenv("WEBUDDY_COMPANION_HOME", t.TempDir())
	t.Setenv("WEBUDDY_COMPANION_DISABLE_KEYRING", "1")

	var mu sync.Mutex
	serverStatus := http.StatusOK
	revoked := false
	expired := false
	kbHits := int64(0)
	var items []SharedKBItem

	resetItems := func(content string, ver int) {
		mu.Lock()
		defer mu.Unlock()
		expStr := ""
		if expired {
			expStr = "2020-01-01T00:00:00Z"
		}
		items = []SharedKBItem{
			{
				ID:        "skb-1",
				Title:     "导出规则",
				Summary:   "导出限制",
				Content:   content,
				Tags:      []string{"csv", "rule"},
				Revoked:   revoked,
				ExpiresAt: expStr,
				UpdatedAt: time.Now().UTC().Format(time.RFC3339Nano),
				Version:   ver,
			},
		}
		for i := 2; i <= 20; i++ {
			items = append(items, SharedKBItem{
				ID:        fmt.Sprintf("skb-%d", i),
				Title:     fmt.Sprintf("扩展规则-%d", i),
				Content:   strings.Repeat("规", 1200),
				UpdatedAt: time.Now().UTC().Format(time.RFC3339Nano),
				Version:   1,
			})
		}
	}
	resetItems("只导出已核验记录 V1", 1)

	central := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt64(&kbHits, 1)
		mu.Lock()
		st := serverStatus
		cur := append([]SharedKBItem(nil), items...)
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
	for _, toolName := range []string{"codex", "claude", "sh-stub"} {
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
		TicketID:  "local-af20b287",
		Title:     "Stale Gate",
		RepoPath:  repoDir,
	})
	if err != nil {
		t.Fatal(err)
	}
	wantCWD, err := filepath.EvalSymlinks(wt.Path)
	if err != nil {
		wantCWD = wt.Path
	}
	h := NewServer(svc)

	readArgv := func() []struct {
		CWD  string   `json:"cwd"`
		Argv []string `json:"argv"`
	} {
		raw, err := os.ReadFile(argvLog)
		if err != nil {
			return nil
		}
		lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
		var out []struct {
			CWD  string   `json:"cwd"`
			Argv []string `json:"argv"`
		}
		for _, ln := range lines {
			if strings.TrimSpace(ln) == "" {
				continue
			}
			var rec struct {
				CWD  string   `json:"cwd"`
				Argv []string `json:"argv"`
			}
			if json.Unmarshal([]byte(ln), &rec) == nil {
				out = append(out, rec)
			}
		}
		return out
	}

	launch := func(tool, prompt string) (map[string]any, []string, string) {
		prevN := len(readArgv())
		body := map[string]any{"worktreeId": wt.ID, "tool": tool}
		if prompt != "" {
			body["prompt"] = prompt
		}
		var resp map[string]any
		workspaceRequest(t, h, http.MethodPost, "/api/pty/sessions", body, http.StatusOK, &resp)
		sessMap := resp["session"].(map[string]any)
		sess, ok := svc.PTYs.Get(sessMap["id"].(string))
		if !ok {
			t.Fatal("missing session")
		}
		select {
		case <-sess.done:
		case <-time.After(5 * time.Second):
			t.Fatal("CLI did not exit")
		}
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			recs := readArgv()
			if len(recs) > prevN {
				return resp, recs[len(recs)-1].Argv, recs[len(recs)-1].CWD
			}
			time.Sleep(15 * time.Millisecond)
		}
		return resp, nil, ""
	}

	// Token-budget omission test: 20 snippets (~840 tok each) exceed 12,000 token cap.
	var selKeys []string
	var snips []ContextSnippet
	for _, it := range items {
		selKeys = append(selKeys, "shared_kb:"+it.ID)
		snips = append(snips, ContextSnippet{
			ID:      it.ID,
			Source:  "shared_kb",
			Title:   it.Title,
			Summary: it.Summary,
			Content: it.Content,
			Tags:    it.Tags,
			Version: it.Version,
		})
	}
	matBudget, err := MaterializeContext(t.Context(), svc.Worktrees, svc.PTYs, MaterializeContextRequest{
		WorktreeID:   wt.ID,
		ProjectID:    "proj-p",
		SelectedKeys: selKeys,
		Snippets:     snips,
		Mode:         "replace",
	})
	if err != nil {
		t.Fatalf("budget materialize failed: %v", err)
	}
	if matBudget.OmittedCount == 0 {
		t.Fatalf("expected OmittedCount > 0 for 20 large snippets, got %+v", matBudget)
	}
	ctxDir := filepath.Join(wt.Path, contextDirName)
	ctxFile := filepath.Join(ctxDir, contextFileName)
	metaBudget := readContextMeta(ctxDir)
	if len(metaBudget.WrittenItems) != matBudget.SnippetCount {
		t.Fatalf("expected writtenItems=%d (mounted only), got %d", matBudget.SnippetCount, len(metaBudget.WrittenItems))
	}
	for _, wi := range metaBudget.WrittenItems {
		if wi.Key == "shared_kb:skb-20" {
			t.Fatalf("omitted snippet shared_kb:skb-20 must NOT be recorded in writtenItems")
		}
	}
	// Dropping omitted skb-20 from active catalog must leave mounted context fresh.
	stOmit := CheckWorktreeContextStale(wt.Path, snips[:len(snips)-1], nil)
	if stOmit.HasStale || !stOmit.SafeToAutoReference || stOmit.Status != "fresh" {
		t.Fatalf("removing budget-omitted snippet falsely marked mounted context stale: %+v", stOmit)
	}

	// Re-materialize single item skb-1 for focused launch gate tests.
	_, err = MaterializeContext(t.Context(), svc.Worktrees, svc.PTYs, MaterializeContextRequest{
		WorktreeID:   wt.ID,
		ProjectID:    "proj-p",
		SelectedKeys: []string{"shared_kb:skb-1"},
		Snippets:     snips[:1],
		Mode:         "replace",
	})
	if err != nil {
		t.Fatalf("single materialize failed: %v", err)
	}
	meta := readContextMeta(ctxDir)
	if meta.MetaVersion != 2 || len(meta.WrittenItems) != 1 || meta.WrittenItems[0].Key != "shared_kb:skb-1" {
		t.Fatalf("expected single skb-1 in MetaVersion=2 writtenItems, got %+v", meta)
	}

	// 1. Add external manual notes + bump UpdatedAt on server -> stays fresh & launch recommends context.md.
	rawCtx, _ := os.ReadFile(ctxFile)
	withManual := string(rawCtx) + "\n人工验收说明 OUTSIDE-NOTE-77\n"
	if err := os.WriteFile(ctxFile, []byte(withManual), 0o600); err != nil {
		t.Fatal(err)
	}
	resetItems("只导出已核验记录 V1", 1)
	resp, argv, cwd := launch("codex", "")
	if cwd != wantCWD {
		t.Fatalf("unexpected cwd %q != %q", cwd, wantCWD)
	}
	if len(argv) == 0 || !strings.Contains(argv[0], ".webuddy/context.md") {
		t.Fatalf("expected healthy launch to reference .webuddy/context.md, got argv=%v resp=%v", argv, resp)
	}
	if skipped, _ := resp["contextSkipped"].(bool); skipped {
		t.Fatalf("healthy file should not be skipped: %v", resp)
	}

	// 2. Same-ID in-place revision (content changed, NO UI reload) -> launch skips context.md!
	resetItems("只导出已核验记录 V2-NEW", 2)
	resp, argv, _ = launch("claude", "")
	if len(argv) > 0 && strings.Contains(strings.Join(argv, " "), ".webuddy/context.md") {
		t.Fatalf("revised rule should NOT be auto-referenced without refresh: argv=%v", argv)
	}
	if skipped, _ := resp["contextSkipped"].(bool); !skipped {
		t.Fatalf("expected contextSkipped=true on revised rule, got %v", resp)
	}
	stMap := resp["contextStale"].(map[string]any)
	if stMap["status"] != "stale" || stMap["hasStale"] != true || stMap["revisedCount"] != float64(1) {
		t.Fatalf("unexpected revised contextStale: %v", stMap)
	}

	// 3. Temporary 503 unreachable -> skipped with "暂时无法核验", file untouched.
	mu.Lock()
	serverStatus = http.StatusServiceUnavailable
	mu.Unlock()
	resp, argv, _ = launch("codex", "")
	if len(argv) > 0 && strings.Contains(strings.Join(argv, " "), ".webuddy/context.md") {
		t.Fatalf("unreachable KB should NOT auto-reference context.md: argv=%v", argv)
	}
	if warn, _ := resp["contextWarning"].(string); !strings.Contains(warn, "暂时无法核验") {
		t.Fatalf("expected 暂时无法核验 warning, got %q", warn)
	}
	after503, _ := os.ReadFile(ctxFile)
	if string(after503) != withManual {
		t.Fatalf("503 unreachable mutated context.md! got %q", string(after503))
	}

	// 4. Re-authorization / revert content to V1 -> becomes fresh & safe again.
	mu.Lock()
	serverStatus = http.StatusOK
	mu.Unlock()
	resetItems("只导出已核验记录 V1", 1)
	resp, argv, _ = launch("codex", "")
	if len(argv) == 0 || !strings.Contains(argv[0], ".webuddy/context.md") {
		t.Fatalf("re-authorized V1 should resume recommending context.md, got argv=%v resp=%v", argv, resp)
	}

	// 5. Expiry -> stale & skipped, no title/body/path leak in /api/kb.
	expired = true
	resetItems("只导出已核验记录 V1", 1)
	resp, argv, _ = launch("codex", "")
	if len(argv) > 0 && strings.Contains(strings.Join(argv, " "), ".webuddy/context.md") {
		t.Fatalf("expired rule should NOT be auto-referenced: argv=%v", argv)
	}
	var kbResp map[string]any
	workspaceRequest(t, h, http.MethodGet, "/api/kb?projectId=proj-p&worktreeId="+wt.ID, nil, http.StatusOK, &kbResp)
	kbBytes, _ := json.Marshal(kbResp["contextStale"])
	if strings.Contains(string(kbBytes), "导出规则") || strings.Contains(string(kbBytes), wt.Path) {
		t.Fatalf("contextStale leaked title or local path: %s", string(kbBytes))
	}
	expired = false

	// 6. Direct revocation -> skipped & falls through to .webuddy-handoff.md, task.md, collab-drop.md, explicit, shell.
	revoked = true
	resetItems("只导出已核验记录 V1", 1)
	handoffPath := filepath.Join(wt.Path, ".webuddy-handoff.md")
	_ = os.WriteFile(handoffPath, []byte("handoff fallback"), 0o600)
	resp, argv, _ = launch("codex", "")
	if len(argv) == 0 || !strings.Contains(argv[0], ".webuddy-handoff.md") {
		t.Fatalf("revoked context.md should fall through to .webuddy-handoff.md, got argv=%v", argv)
	}
	taskPath := filepath.Join(wt.Path, ".webuddy", "task.md")
	_ = os.WriteFile(taskPath, []byte("task override"), 0o600)
	_, argv, _ = launch("claude", "")
	if len(argv) == 0 || !strings.Contains(argv[0], ".webuddy/task.md") {
		t.Fatalf("expected .webuddy/task.md precedence, got argv=%v", argv)
	}
	dropPath := filepath.Join(wt.Path, ".webuddy", "collab-drop.md")
	_ = os.WriteFile(dropPath, []byte("drop override"), 0o600)
	_, argv, _ = launch("codex", "")
	if len(argv) == 0 || !strings.Contains(argv[0], ".webuddy/collab-drop.md") {
		t.Fatalf("expected .webuddy/collab-drop.md precedence, got argv=%v", argv)
	}
	_ = os.Remove(dropPath)
	_ = os.Remove(taskPath)
	_ = os.Remove(handoffPath)

	// Explicit prompt preserved verbatim even when context.md is revoked.
	_, argv, _ = launch("codex", "EXPLICIT-OVERRIDE-PROMPT")
	if len(argv) != 1 || argv[0] != "EXPLICIT-OVERRIDE-PROMPT" {
		t.Fatalf("expected explicit prompt verbatim, got %v", argv)
	}
	// Shell never injects context.
	resp, argv, _ = launch("shell", "")
	if len(argv) > 0 && strings.Contains(strings.Join(argv, " "), ".webuddy") {
		t.Fatalf("expected shell launch with no handoff prompt, got %v", argv)
	}
	if skipped, _ := resp["contextSkipped"].(bool); skipped {
		t.Fatalf("shell launch should not run context gate")
	}
	revoked = false
	resetItems("只导出已核验记录 V1", 1)

	// 7. Legacy metadata (MetaVersion < 2, no digest) -> unverified ("尚未核验"), hasStale=false, skipped.
	_, oldInner, _, _, _ := parseManagedContextBlock(withManual)
	writeContextMeta(ctxDir, []string{"shared_kb:skb-1"}, withManual, oldInner, "2026-12-17T00:00:00Z")
	resp, argv, _ = launch("codex", "")
	if len(argv) > 0 && strings.Contains(strings.Join(argv, " "), ".webuddy/context.md") {
		t.Fatalf("legacy meta must NOT be auto-referenced without verification: argv=%v", argv)
	}
	if warn, _ := resp["contextWarning"].(string); !strings.Contains(warn, "尚未核验") {
		t.Fatalf("expected 尚未核验 warning for legacy meta, got %q", warn)
	}
	legStale := resp["contextStale"].(map[string]any)
	if legStale["hasStale"] != false || legStale["unverifiedLegacy"] != true || legStale["status"] != "unverified" {
		t.Fatalf("legacy meta should report unverified without false hasStale=true: %v", legStale)
	}

	// 8. Missing context.meta.json on managed file -> unverified & skipped.
	_ = os.Remove(filepath.Join(ctxDir, contextMetaFileName))
	resp, argv, _ = launch("codex", "")
	if len(argv) > 0 && strings.Contains(strings.Join(argv, " "), ".webuddy/context.md") {
		t.Fatalf("missing meta managed file should NOT be auto-referenced: argv=%v", argv)
	}

	// 9. Half-corrupted managed marker -> unverified & skipped.
	_ = os.WriteFile(ctxFile, []byte("<!-- webuddy:context:start sha256=deadbeefdeadbeef -->\nunclosed rule"), 0o600)
	resp, argv, _ = launch("codex", "")
	if len(argv) > 0 && strings.Contains(strings.Join(argv, " "), ".webuddy/context.md") {
		t.Fatalf("corrupted marker file should NOT be auto-referenced: argv=%v", argv)
	}

	// 10. Pure handwritten context.md (no markers) -> zero remote calls & recommended.
	_ = os.WriteFile(ctxFile, []byte("# Handwritten Notes\nJust do the task.\n"), 0o600)
	hitsBefore := atomic.LoadInt64(&kbHits)
	resp, argv, _ = launch("codex", "")
	if len(argv) == 0 || !strings.Contains(argv[0], ".webuddy/context.md") {
		t.Fatalf("pure handwritten context.md should still be recommended, got argv=%v", argv)
	}
	if atomic.LoadInt64(&kbHits) != hitsBefore {
		t.Fatalf("pure handwritten context.md should not issue remote KB calls")
	}
}

func jsonStringLiteral(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}
