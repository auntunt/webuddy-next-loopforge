package companion

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestMaterializeRejectsStaleCatalogSelectionBeforeWriteOrPTY(t *testing.T) {
	t.Setenv("WEBUDDY_COMPANION_HOME", t.TempDir())
	t.Setenv("WEBUDDY_COMPANION_DISABLE_KEYRING", "1")

	repoDir := initTempGitRepo(t)
	wtRoot := t.TempDir()

	version := 2
	content := "只导出 A、C 两列"
	apiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/webuddy/kb/shared":
			_ = json.NewEncoder(w).Encode(map[string]any{"items": []any{}})
		case "/api/webuddy/kb/project-knowledge":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"items": []map[string]any{
					{
						"id":             "kb-1",
						"title":          "导出范围",
						"content":        content,
						"version":        version,
						"sourceType":     "collab_rule",
						"approvalStatus": "approved",
					},
				},
			})
		case "/api/rules":
			_ = json.NewEncoder(w).Encode([]any{})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer apiSrv.Close()

	cfg := DefaultConfig()
	cfg.ServerURL = apiSrv.URL
	cfg.APIToken = "tok"
	cfg.WorktreeRoot = wtRoot
	cfg.ListenAddr = "127.0.0.1:0"
	svc, err := NewService(cfg)
	if err != nil {
		t.Fatal(err)
	}
	wt, err := svc.Worktrees.EnsureWorktree(context.Background(), EnsureWorktreeRequest{
		RepoPath:   repoDir,
		Branch:     "wt-p1ce",
		BaseBranch: "main",
		ProjectID:  "proj-1",
		Title:      "P1-C Test",
	})
	if err != nil {
		t.Fatal(err)
	}
	wtPath := wt.Path

	r := NewServer(svc)

	// 1. Load KB at v2
	reqKB := httptest.NewRequest(http.MethodGet, "/api/kb?projectId=proj-1&worktreeId="+wt.ID, nil)
	recKB := httptest.NewRecorder()
	r.ServeHTTP(recKB, reqKB)
	if recKB.Code != http.StatusOK {
		t.Fatalf("GET /api/kb status=%d body=%s", recKB.Code, recKB.Body.String())
	}
	var kbResp struct {
		Snippets []ContextSnippet `json:"snippets"`
	}
	if err := json.Unmarshal(recKB.Body.Bytes(), &kbResp); err != nil {
		t.Fatal(err)
	}
	if len(kbResp.Snippets) != 1 || kbResp.Snippets[0].ContentSHA256 == "" {
		t.Fatalf("expected 1 snippet with contentSha256, got %+v", kbResp.Snippets)
	}
	v2Snippet := kbResp.Snippets[0]

	// 2. Write v2 once so file exists on disk
	firstBody, _ := json.Marshal(map[string]any{
		"worktreeId":    wt.ID,
		"projectId":     "proj-1",
		"snippets":      []ContextSnippet{v2Snippet},
		"selectedKeys":  []string{"project_kb:kb-1"},
		"verifyCatalog": true,
		"expectedSnippets": []ExpectedSnippetRef{
			{Key: "project_kb:kb-1", Version: v2Snippet.Version, ContentSHA256: v2Snippet.ContentSHA256},
		},
	})
	recFirst := httptest.NewRecorder()
	reqFirst := httptest.NewRequest(http.MethodPost, "/api/context/materialize", bytes.NewReader(firstBody))
	reqFirst.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(recFirst, reqFirst)
	if recFirst.Code != http.StatusOK {
		t.Fatalf("first write status=%d body=%s", recFirst.Code, recFirst.Body.String())
	}
	ctxFile := filepath.Join(wtPath, ".webuddy", "context.md")
	beforeBytes, _ := os.ReadFile(ctxFile)

	// 3. Server bumps to v3 behind the UI's back; UI submits stale v2 preview/selection
	version = 3
	content = "取消筛选，改为导出全部 A、B、C 列"
	staleBody, _ := json.Marshal(map[string]any{
		"worktreeId":    wt.ID,
		"projectId":     "proj-1",
		"snippets":      []ContextSnippet{v2Snippet},
		"selectedKeys":  []string{"project_kb:kb-1"},
		"verifyCatalog": true,
		"expectedSnippets": []ExpectedSnippetRef{
			{Key: "project_kb:kb-1", Version: v2Snippet.Version, ContentSHA256: v2Snippet.ContentSHA256},
		},
	})
	recStale := httptest.NewRecorder()
	reqStale := httptest.NewRequest(http.MethodPost, "/api/context/materialize", bytes.NewReader(staleBody))
	reqStale.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(recStale, reqStale)
	if recStale.Code != http.StatusConflict {
		t.Fatalf("expected 409 for stale v2 submission, got %d: %s", recStale.Code, recStale.Body.String())
	}
	var errResp map[string]any
	_ = json.Unmarshal(recStale.Body.Bytes(), &errResp)
	if errResp["code"] != "context_selection_changed_since_preview" {
		t.Fatalf("expected code context_selection_changed_since_preview, got %+v", errResp)
	}
	afterBytes, _ := os.ReadFile(ctxFile)
	if !bytes.Equal(beforeBytes, afterBytes) {
		t.Fatalf("context file was mutated on stale 409!")
	}

	// 4. Verify ExpectedExistingExists guard rejects deleted/created/spaces/modified
	sum := sha256.Sum256(beforeBytes)
	beforeSHA := hex.EncodeToString(sum[:])
	_ = os.Remove(ctxFile)
	exTrue := true
	_, err = MaterializeContext(context.Background(), nil, nil, MaterializeContextRequest{
		WorktreePath:           wtPath,
		Snippets:               []ContextSnippet{v2Snippet},
		Mode:                   "preserve_and_replace",
		ExpectedExistingSHA256: beforeSHA,
		ExpectedExistingExists: &exTrue,
	})
	if err == nil {
		t.Fatalf("expected conflict when file was deleted since preview")
	}
}
