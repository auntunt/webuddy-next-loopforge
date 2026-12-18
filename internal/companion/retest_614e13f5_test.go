package companion

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func initNamedGitRepo(t *testing.T, dir, marker string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
		}
	}
	run("init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(dir, "PROJECT.txt"), []byte(marker+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("add", ".")
	run("-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "-q", "-m", "init "+marker)
	return dir
}

// Regression + control test for P0-B: same-named repos & branches must never collide.
func TestRetest614e13f5SameNamedReposIsolatedWorktrees(t *testing.T) {
	t.Setenv("WEBUDDY_COMPANION_HOME", t.TempDir())
	t.Setenv("WEBUDDY_COMPANION_DISABLE_KEYRING", "1")

	root := t.TempDir()
	repoP := initNamedGitRepo(t, filepath.Join(root, "P", "orders"), "P")
	repoQ := initNamedGitRepo(t, filepath.Join(root, "Q", "orders"), "Q")

	cfg := DefaultConfig()
	cfg.DeviceID = "dev-p0b"
	svc, err := NewService(cfg)
	if err != nil {
		t.Fatal(err)
	}

	wp, err := svc.Worktrees.EnsureWorktree(t.Context(), EnsureWorktreeRequest{
		ProjectID:  "proj-p",
		Title:      "P 项目订单",
		RepoPath:   repoP,
		Branch:     "monthly-export",
		BaseBranch: "main",
		Prompt:     "P-notes-118",
	})
	if err != nil {
		t.Fatalf("EnsureWorktree P: %v", err)
	}
	pCtxPath := filepath.Join(wp.Path, ".webuddy", "context.md")
	if err := os.MkdirAll(filepath.Dir(pCtxPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(pCtxPath, []byte("P-NOTE-LOCK\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	wq, err := svc.Worktrees.EnsureWorktree(t.Context(), EnsureWorktreeRequest{
		ProjectID:  "proj-q",
		Title:      "Q 项目订单",
		RepoPath:   repoQ,
		Branch:     "monthly-export",
		BaseBranch: "main",
		Prompt:     "Q-notes-733",
	})
	if err != nil {
		t.Fatalf("EnsureWorktree Q: %v", err)
	}

	if wp.ID == wq.ID {
		t.Fatalf("expected distinct worktree IDs, both got %q", wp.ID)
	}
	if wp.Path == wq.Path {
		t.Fatalf("expected distinct worktree paths, both got %q", wp.Path)
	}
	if wp.GitCommonDir == "" || wq.GitCommonDir == "" || wp.GitCommonDir == wq.GitCommonDir {
		t.Fatalf("expected distinct git common dirs, P=%q Q=%q", wp.GitCommonDir, wq.GitCommonDir)
	}
	pMarker, _ := os.ReadFile(filepath.Join(wp.Path, "PROJECT.txt"))
	qMarker, _ := os.ReadFile(filepath.Join(wq.Path, "PROJECT.txt"))
	if strings.TrimSpace(string(pMarker)) != "P" || strings.TrimSpace(string(qMarker)) != "Q" {
		t.Fatalf("markers mismatch: P=%q Q=%q", string(pMarker), string(qMarker))
	}
	pHandoff, _ := os.ReadFile(wp.HandoffPath)
	qHandoff, _ := os.ReadFile(wq.HandoffPath)
	if !strings.Contains(string(pHandoff), "P-notes-118") || strings.Contains(string(pHandoff), "Q-notes-733") {
		t.Fatalf("P handoff overwritten: %s", string(pHandoff))
	}
	if !strings.Contains(string(qHandoff), "Q-notes-733") {
		t.Fatalf("Q handoff missing: %s", string(qHandoff))
	}
	if _, err := os.Stat(filepath.Join(wq.Path, ".webuddy", "context.md")); !os.IsNotExist(err) {
		t.Fatalf("Q worktree should not inherit P's context.md")
	}
	if _, ok := svc.Worktrees.Get("monthly-export"); ok {
		t.Fatalf("ambiguous branch lookup across two repos must not return an arbitrary entry")
	}
	if err := VerifyWorktreeIdentity(t.Context(), wp); err != nil {
		t.Fatalf("VerifyWorktreeIdentity(P) failed: %v", err)
	}
	tampered := *wq
	tampered.GitCommonDir = wp.GitCommonDir
	if err := VerifyWorktreeIdentity(t.Context(), &tampered); err == nil {
		t.Fatalf("VerifyWorktreeIdentity should reject mismatched GitCommonDir")
	}
}

// Regression + control test for P0-C & P1-B: scope filtering, draft exclusion, scope shrink, and RevisedItems.
func TestRetest614e13f5RuleScopeDraftAndRevisedItems(t *testing.T) {
	t.Setenv("WEBUDDY_COMPANION_HOME", t.TempDir())
	t.Setenv("WEBUDDY_COMPANION_DISABLE_KEYRING", "1")

	var mu sync.Mutex
	qScope := "org"
	pContent := strings.Repeat("针对所有计划任务检查时区与字段。", 10) + "只导出 A、C 两条已核验记录。"
	pVer := 1

	central := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		curQScope := qScope
		curPContent := pContent
		curPVer := pVer
		mu.Unlock()
		now := time.Now().UTC().Format(time.RFC3339Nano)
		itemP := SharedKBItem{
			ID:              "skb-p",
			Title:           "导出范围",
			Content:         curPContent,
			SourceType:      "collab_rule",
			SourceProjectID: "proj-p",
			Scope:           "project",
			ApprovalStatus:  "approved",
			VerifiedByHuman: true,
			Version:         curPVer,
			UpdatedAt:       now,
		}
		itemPDraft := SharedKBItem{
			ID:              "skb-p-draft",
			Title:           "税号范围",
			Content:         "待审批扩围 P-PENDING-774",
			SourceType:      "collab_rule",
			SourceProjectID: "proj-p",
			Scope:           "project",
			ApprovalStatus:  "draft",
			Version:         1,
			UpdatedAt:       now,
		}
		itemQ := SharedKBItem{
			ID:              "skb-q",
			Title:           "Q 规则",
			Content:         "Q 周报只导出本周记录 Q-ONLY-733",
			SourceType:      "collab_rule",
			SourceProjectID: "proj-q",
			Scope:           curQScope,
			ApprovalStatus:  "approved",
			VerifiedByHuman: true,
			Version:         1,
			UpdatedAt:       now,
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/webuddy/kb/shared":
			reqPID := r.URL.Query().Get("projectId")
			out := []SharedKBItem{itemP, itemPDraft}
			if curQScope == "org" || reqPID == "" || reqPID == "proj-q" {
				out = append(out, itemQ)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "items": out})
		case "/api/projects/proj-p/knowledge":
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "items": []SharedKBItem{itemP, itemPDraft}})
		case "/api/rules":
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "rules": []RuleItem{}})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer central.Close()

	repoP := initNamedGitRepo(t, filepath.Join(t.TempDir(), "P", "orders"), "P")
	cfg := DefaultConfig()
	cfg.DeviceID = "dev-p0c"
	cfg.ServerURL = central.URL
	cfg.APIToken = "tok-test"
	svc, err := NewService(cfg)
	if err != nil {
		t.Fatal(err)
	}
	wp, err := svc.Worktrees.EnsureWorktree(t.Context(), EnsureWorktreeRequest{
		ProjectID: "proj-p",
		Title:     "P WT",
		RepoPath:  repoP,
		Branch:    "rule-check",
	})
	if err != nil {
		t.Fatal(err)
	}
	h := NewServer(svc)

	// 1. Control: with Q as org, P catalog includes P (executable), Q (executable), and draft (non-executable).
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/api/kb?projectId=proj-p&worktreeId="+wp.ID, nil))
	if rec.Code != 200 {
		t.Fatalf("GET /api/kb status=%d", rec.Code)
	}
	var kbResp struct {
		Snippets []ContextSnippet `json:"snippets"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &kbResp); err != nil {
		t.Fatal(err)
	}
	var execSnips []ContextSnippet
	foundDraftNonExec := false
	foundQ := false
	for _, sn := range kbResp.Snippets {
		if sn.ID == "skb-p-draft" {
			if sn.IsExecutable() {
				t.Fatalf("draft rule skb-p-draft must NOT be executable")
			}
			foundDraftNonExec = true
			continue
		}
		if sn.ID == "skb-q" {
			foundQ = true
		}
		if sn.IsExecutable() {
			execSnips = append(execSnips, sn)
		}
	}
	if !foundDraftNonExec || !foundQ {
		t.Fatalf("expected draft(non-exec) and org Q in catalog, foundDraft=%v foundQ=%v", foundDraftNonExec, foundQ)
	}

	// 2. Attempting to materialize the draft rule must be rejected with 409.
	draftBody, _ := json.Marshal(map[string]any{
		"worktreeId":    wp.ID,
		"projectId":     "proj-p",
		"selectedKeys":  []string{"project_kb:skb-p-draft"},
		"verifyCatalog": true,
		"snippets":      []ContextSnippet{{ID: "skb-p-draft", Source: "project_kb", Title: "税号范围", Content: "待审批扩围 P-PENDING-774"}},
	})
	recDraft := httptest.NewRecorder()
	h.ServeHTTP(recDraft, httptest.NewRequest("POST", "/api/context/materialize", bytes.NewReader(draftBody)))
	if recDraft.Code != http.StatusConflict {
		t.Fatalf("expected 409 when materializing draft rule, got %d: %s", recDraft.Code, recDraft.Body.String())
	}

	// 3. Materialize approved P + org Q (control).
	matBody, _ := json.Marshal(map[string]any{
		"worktreeId":    wp.ID,
		"projectId":     "proj-p",
		"verifyCatalog": true,
		"snippets":      execSnips,
	})
	recMat := httptest.NewRecorder()
	h.ServeHTTP(recMat, httptest.NewRequest("POST", "/api/context/materialize", bytes.NewReader(matBody)))
	if recMat.Code != 200 {
		t.Fatalf("expected 200 materializing approved P+org Q, got %d: %s", recMat.Code, recMat.Body.String())
	}

	// 4. Shrink Q from org -> project (same ID, same v1, same content): launch check must mark stale!
	mu.Lock()
	qScope = "project"
	mu.Unlock()
	stAfterShrink, _ := EvaluateWorktreeContextForLaunch(t.Context(), svc, wp.Path, "proj-p")
	if stAfterShrink == nil || stAfterShrink.SafeToAutoReference || stAfterShrink.Status != "stale" || stAfterShrink.MissingCount != 1 {
		t.Fatalf("expected stale/missing=1 after org->project shrink, got %+v", stAfterShrink)
	}

	// 5. Update long P rule tail sentence -> GET /api/kb must return RevisedItems with previousContent intact (P1-B).
	mu.Lock()
	qScope = "org"
	pContent = strings.Repeat("针对所有计划任务检查时区与字段。", 10) + "改为导出 A、B、C 全部记录。"
	pVer = 2
	mu.Unlock()
	recRev := httptest.NewRecorder()
	h.ServeHTTP(recRev, httptest.NewRequest("GET", "/api/kb?projectId=proj-p&worktreeId="+wp.ID, nil))
	var revResp struct {
		ContextStale *ContextStaleStatus `json:"contextStale"`
	}
	if err := json.Unmarshal(recRev.Body.Bytes(), &revResp); err != nil {
		t.Fatal(err)
	}
	if revResp.ContextStale == nil || revResp.ContextStale.RevisedCount != 1 || len(revResp.ContextStale.RevisedItems) != 1 {
		t.Fatalf("expected 1 RevisedItem after long rule update, got %+v", revResp.ContextStale)
	}
	ri := revResp.ContextStale.RevisedItems[0]
	if !strings.Contains(ri.PreviousContent, "只导出 A、C 两条已核验记录。") || ri.PreviousVersion != 1 || ri.CurrentVersion != 2 {
		t.Fatalf("expected full previous tail sentence & versions 1->2, got %+v", ri)
	}
}
