package companion

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

func TestServerOriginGuardConfigRedactionAndPTYWS(t *testing.T) {
	t.Setenv("WEBUDDY_COMPANION_HOME", t.TempDir())
	t.Setenv("WEBUDDY_COMPANION_DISABLE_KEYRING", "1")

	cfg := DefaultConfig()
	cfg.APIToken = "wb_super_secret_token_123456"
	svc, err := NewService(cfg)
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	defer svc.PTYs.CloseAll()

	ts := httptest.NewServer(NewServer(svc))
	defer ts.Close()

	// 1. Non-loopback Origin must be rejected with 403.
	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/state", nil)
	req.Header.Set("Origin", "https://evil.example.com")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for foreign origin, got %d", resp.StatusCode)
	}

	// 1b. Wails origin and OPTIONS preflight must succeed with CORS headers.
	wailsReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/state", nil)
	wailsReq.Header.Set("Origin", "wails://wails")
	wailsResp, err := http.DefaultClient.Do(wailsReq)
	if err != nil {
		t.Fatal(err)
	}
	_ = wailsResp.Body.Close()
	if wailsResp.StatusCode != http.StatusOK || wailsResp.Header.Get("Access-Control-Allow-Origin") != "wails://wails" {
		t.Fatalf("expected 200 and Access-Control-Allow-Origin for wails://wails, got %d (%q)", wailsResp.StatusCode, wailsResp.Header.Get("Access-Control-Allow-Origin"))
	}
	optReq, _ := http.NewRequest(http.MethodOptions, ts.URL+"/api/state", nil)
	optReq.Header.Set("Origin", "wails://wails")
	optResp, err := http.DefaultClient.Do(optReq)
	if err != nil {
		t.Fatal(err)
	}
	_ = optResp.Body.Close()
	if optResp.StatusCode != http.StatusNoContent {
		t.Fatalf("expected 204 for OPTIONS preflight, got %d", optResp.StatusCode)
	}

	// 2. /api/state redacts API token.
	resp, err = http.Get(ts.URL + "/api/state")
	if err != nil {
		t.Fatal(err)
	}
	var stateBody struct {
		Config          Config `json:"config"`
		TokenConfigured bool   `json:"tokenConfigured"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&stateBody); err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if !stateBody.TokenConfigured || strings.Contains(stateBody.Config.APIToken, "secret") {
		t.Fatalf("expected redacted token in /api/state, got %+v", stateBody)
	}

	// 3. Start an embedded shell PTY session and verify WebSocket stream + echo.
	wtDir := t.TempDir()
	startPayload, _ := json.Marshal(map[string]any{
		"path": wtDir,
		"tool": "shell",
		"cols": 80,
		"rows": 24,
	})
	resp, err = http.Post(ts.URL+"/api/pty/sessions", "application/json", bytes.NewReader(startPayload))
	if err != nil {
		t.Fatal(err)
	}
	var startRes struct {
		OK      bool              `json:"ok"`
		Session PTYSessionSummary `json:"session"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&startRes); err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if !startRes.OK || startRes.Session.ID == "" {
		t.Fatalf("unexpected PTY start response: %+v", startRes)
	}

	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") + "/ws/pty/" + startRes.Session.ID
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
	if err != nil {
		t.Fatalf("ws dial failed: %v", err)
	}
	defer conn.Close()

	if err := conn.WriteJSON(map[string]any{"type": "data", "data": "echo COMPANION_PTY_OK\r"}); err != nil {
		t.Fatalf("ws write failed: %v", err)
	}

	deadline := time.Now().Add(5 * time.Second)
	var collected strings.Builder
	found := false
	for time.Now().Before(deadline) {
		_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
		var msg struct {
			Type string `json:"type"`
			Data string `json:"data"`
		}
		if err := conn.ReadJSON(&msg); err != nil {
			break
		}
		if msg.Type == "data" {
			collected.WriteString(msg.Data)
			if strings.Contains(collected.String(), "COMPANION_PTY_OK") {
				found = true
				break
			}
		}
	}
	if !found {
		t.Fatalf("did not receive PTY echo output; got: %q", collected.String())
	}

	_ = svc.PTYs.Kill(startRes.Session.ID)
	// Also smoke-test EjectAndWake no-wake path on a temp git repo.
	repoDir := initTempGitRepo(t)
	res, err := svc.EjectAndWake(context.Background(), EjectWakeRequest{
		RepoPath: repoDir,
		TicketID: "ISS-88",
		Branch:   "feat/smoke",
		NoWake:   true,
	})
	if err != nil || res.Worktree == nil {
		t.Fatalf("EjectAndWake failed: res=%+v err=%v", res, err)
	}

	// 4. Verify vendored xterm assets are served.
	for _, assetPath := range []string{"/vendor/xterm.js", "/vendor/xterm.css"} {
		aResp, err := http.Get(ts.URL + assetPath)
		if err != nil {
			t.Fatalf("GET %s: %v", assetPath, err)
		}
		_ = aResp.Body.Close()
		if aResp.StatusCode != http.StatusOK {
			t.Fatalf("expected 200 for %s, got %d", assetPath, aResp.StatusCode)
		}
	}

	// 5. Verify Taste atom creation -> /api/kb listing -> /api/context/materialize.
	atomPayload, _ := json.Marshal(TasteAtom{
		Dimension:  "coding_taste",
		Title:      "测试品味规则",
		Rule:       "必须保持轻量单二进制，禁止引入重型容器。",
		SourceTool: "manual",
		Status:     "approved",
	})
	resp, err = http.Post(ts.URL+"/api/distill/atoms", "application/json", bytes.NewReader(atomPayload))
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/distill/atoms status=%d", resp.StatusCode)
	}

	kbResp, err := http.Get(ts.URL + "/api/kb")
	if err != nil {
		t.Fatal(err)
	}
	var kbBody struct {
		OK       bool             `json:"ok"`
		Snippets []ContextSnippet `json:"snippets"`
	}
	if err := json.NewDecoder(kbResp.Body).Decode(&kbBody); err != nil {
		t.Fatal(err)
	}
	_ = kbResp.Body.Close()
	if !kbBody.OK || len(kbBody.Snippets) == 0 {
		t.Fatalf("expected approved taste snippet in /api/kb, got %+v", kbBody)
	}

	matPayload, _ := json.Marshal(MaterializeContextRequest{
		WorktreeID: res.Worktree.ID,
		Snippets:   kbBody.Snippets,
	})
	matResp, err := http.Post(ts.URL+"/api/context/materialize", "application/json", bytes.NewReader(matPayload))
	if err != nil {
		t.Fatal(err)
	}
	_ = matResp.Body.Close()
	if matResp.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/context/materialize status=%d", matResp.StatusCode)
	}

	distResp, err := http.Get(ts.URL + "/api/distill/report")
	if err != nil {
		t.Fatal(err)
	}
	_ = distResp.Body.Close()
	if distResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/distill/report status=%d", distResp.StatusCode)
	}
}

func TestServerGitKBAndWorkspaceEndpoints(t *testing.T) {
	t.Setenv("WEBUDDY_COMPANION_HOME", t.TempDir())
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Error(w, "offline", http.StatusServiceUnavailable) }))
	defer remote.Close()
	cfg := DefaultConfig()
	cfg.ServerURL = remote.URL
	svc, err := NewService(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer svc.PTYs.CloseAll()
	handler := NewServer(svc)
	call := func(method, path string, body any, status int) []byte {
		t.Helper()
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(method, path, bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != status {
			t.Fatalf("%s %s: %d %s", method, path, rec.Code, rec.Body.String())
		}
		return rec.Body.Bytes()
	}
	kbPath := filepath.Join(t.TempDir(), "kb")
	call("PUT", "/api/config", map[string]string{"gitKbRepoUrl": "", "gitKbBranch": "docs", "gitKbLocalPath": kbPath}, 200)
	loaded, err := LoadConfig()
	if err != nil || loaded.GitKBBranch != "docs" || loaded.GitKBLocalPath != kbPath || loaded.GitKBRepoURL != "" {
		t.Fatalf("persisted config: %+v %v", loaded, err)
	}
	call("POST", "/api/kb/git/publish", GitKBPublishRequest{Title: "API Note", Content: "Useful knowledge for workspace", Tags: []string{"api"}}, 200)
	call("POST", "/api/kb/git/publish", GitKBPublishRequest{Title: "missing content"}, 400)
	var syncBody struct {
		OK     bool            `json:"ok"`
		Result GitKBSyncResult `json:"result"`
	}
	if err := json.Unmarshal(call("POST", "/api/kb/git/sync", nil, 200), &syncBody); err != nil {
		t.Fatal(err)
	}
	if !syncBody.OK || syncBody.Result.SnippetCount != 1 {
		t.Fatalf("sync: %+v", syncBody)
	}
	var kb struct {
		Snippets []ContextSnippet `json:"snippets"`
		Warnings []string         `json:"warnings"`
	}
	if err := json.Unmarshal(call("GET", "/api/kb?q=API", nil, 200), &kb); err != nil {
		t.Fatal(err)
	}
	if len(kb.Snippets) != 1 || kb.Snippets[0].Source != "git_kb" {
		t.Fatalf("kb: %+v", kb)
	}
	workspace := initTempGitRepo(t)
	var materialized struct {
		Result MaterializeContextResult `json:"result"`
	}
	if err := json.Unmarshal(call("POST", "/api/context/materialize", MaterializeContextRequest{WorktreePath: workspace, Snippets: kb.Snippets}, 200), &materialized); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(materialized.Result.ContextFilePath)
	if err != nil || !strings.Contains(string(raw), "Useful knowledge for workspace") {
		t.Fatalf("context: %s %v", raw, err)
	}
	var risk RiskCheckResult
	if err := json.Unmarshal(call("POST", "/api/risk-check", map[string]string{"workspacePath": workspace}, 200), &risk); err != nil || risk.Engine == "" {
		t.Fatalf("risk: %+v %v", risk, err)
	}
	call("POST", "/api/risk-check", map[string]string{}, 400)
	call("POST", "/api/risk-check", map[string]string{"workspacePath": filepath.Join(workspace, "missing")}, 400)
	call("POST", "/api/risk-check", map[string]string{"workspacePath": filepath.Join(workspace, "README.md")}, 400)
	call("POST", "/api/risk-check", map[string]string{"worktreeId": "missing", "workspacePath": workspace}, 404)
	entry, err := svc.Worktrees.EnsureWorktree(context.Background(), EnsureWorktreeRequest{RepoPath: workspace, Branch: "test/kb", BaseBranch: "main"})
	if err != nil {
		t.Fatal(err)
	}
	call("POST", "/api/risk-check", map[string]string{"worktreeId": entry.ID}, 200)
	call("POST", "/api/worktrees/"+entry.ID+"/risk-check", nil, 200)
	// A listing failure is a warning; other KB sources still remain available.
	call("PUT", "/api/config", map[string]string{"gitKbRepoUrl": "file:///nonexistent/kb.git", "gitKbLocalPath": filepath.Join(workspace, "README.md")}, 200)
	loaded, err = LoadConfig()
	if err != nil || loaded.GitKBRepoURL != "file:///nonexistent/kb.git" {
		t.Fatalf("repo URL persistence: %+v %v", loaded, err)
	}
	if err := json.Unmarshal(call("GET", "/api/kb", nil, 200), &kb); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(kb.Warnings, " "), "git_kb:") {
		t.Fatalf("missing warning: %+v", kb)
	}
	call("POST", "/api/kb/git/sync", nil, 502)
}
