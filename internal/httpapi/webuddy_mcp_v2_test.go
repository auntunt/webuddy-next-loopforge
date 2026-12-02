package httpapi

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agentflow/internal/codereview"
	"agentflow/internal/domain"
	"agentflow/internal/engine"
	"agentflow/internal/repo"
	"agentflow/internal/runtime"
	"agentflow/internal/tracker"
)

func TestWebuddyMCPv2MultiAgentContextPreflightAndIsolation(t *testing.T) {
	t.Setenv("AGENTFLOW_AUTH_REQUIRED", "1")
	t.Setenv("AGENTFLOW_SESSION_SECRET", "mcp-v2-secret")
	t.Setenv("WEBUDDY_SIGNUP_ENABLED", "1")
	t.Setenv("AGENTFLOW_MCP_V2_STORE", filepath.Join(t.TempDir(), "mcp_v2.json"))

	origTenant := defaultTenantStore
	defaultTenantStore = &tenantStore{path: filepath.Join(t.TempDir(), "tenants.json")}
	t.Cleanup(func() { defaultTenantStore = origTenant })

	origMCP := defaultMCPv2Store
	defaultMCPv2Store = &sharedContextStore{entries: map[string]sharedContextEntry{}}
	t.Cleanup(func() { defaultMCPv2Store = origMCP })

	store, err := repo.OpenTest()
	if err != nil {
		t.Fatalf("OpenTest: %v", err)
	}
	defer store.Close()

	srv := New(store, engine.New(store, runtime.NewManager(filepath.Join(t.TempDir(), "workspaces"))), tracker.NewService(), "", "")

	register := func(login string) (domain.User, *http.Cookie) {
		body, _ := json.Marshal(map[string]any{"login": login, "password": "password123", "name": login})
		req := httptest.NewRequest(http.MethodPost, "http://example.com/api/auth/register", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", "http://example.com")
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("register %s failed: %d %s", login, w.Code, w.Body.String())
		}
		var out struct {
			User domain.User `json:"user"`
		}
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		for _, ck := range w.Result().Cookies() {
			if ck.Name == authCookieName {
				return out.User, ck
			}
		}
		t.Fatalf("missing cookie for %s", login)
		return domain.User{}, nil
	}

	userA, ckA := register("alice-v2")
	userB, ckB := register("bob-v2")

	repoA := t.TempDir()
	_ = os.WriteFile(filepath.Join(repoA, "billing.go"), []byte("package billing\nfunc CalcTotal(a int) int { return a }\n"), 0o644)

	_ = store.PutProject(domain.Project{ID: "proj-v2-a", Name: "Billing", OwnerID: userA.ID})
	_ = store.PutProject(domain.Project{ID: "proj-v2-b", Name: "Other", OwnerID: userB.ID})
	_ = defaultTenantStore.bindProjectTenant("proj-v2-a", defaultTenantStore.activeTenantForUser(userA.ID, false))
	_ = defaultTenantStore.bindProjectTenant("proj-v2-b", defaultTenantStore.activeTenantForUser(userB.ID, false))
	_ = store.PutRepository(domain.Repository{
		ID: "repo-v2-a", ProjectID: "proj-v2-a", Name: "billing",
		LocalPath: repoA, CloneURL: "https://github.com/acme/billing.git",
	})

	callV2 := func(ck *http.Cookie, method string, params any) map[string]any {
		raw, _ := json.Marshal(map[string]any{
			"jsonrpc": "2.0",
			"id":      1,
			"method":  method,
			"params":  params,
		})
		req := httptest.NewRequest(http.MethodPost, "http://example.com/mcp/v2", bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", "http://example.com")
		req.Header.Set("X-MCP-Client", "Cursor/0.50")
		req.AddCookie(ck)
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, req)
		var out map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		return out
	}

	// 1. tools/list exposes exactly 14 tools (project_list + skill_list/get + env_self_heal + issue_get + 9 orthogonal tools; no approve/gate.pass!)
	listRes := callV2(ckA, "tools/list", nil)
	tools := listRes["result"].(map[string]any)["tools"].([]any)
	if len(tools) != 14 {
		t.Fatalf("expected 14 tools (project_list + skill_list/get + env_self_heal + issue_get + 9 orthogonal tools), got %d", len(tools))
	}

	// 1b. project_list (with identity+scopes) & resources/list only expose authorized projects for tenant A (never tenant B)
	plRes := callV2(ckA, "tools/call", map[string]any{"name": "project_list", "arguments": map[string]any{}})
	plText := plRes["result"].(map[string]any)["content"].([]any)[0].(map[string]any)["text"].(string)
	if !strings.Contains(plText, "proj-v2-a") || strings.Contains(plText, "proj-v2-b") || !strings.Contains(plText, `"identity"`) {
		t.Fatalf("project_list tenant isolation or identity failed: %s", plText)
	}
	// 1c. issue_get / review_get / verify_get list modes work without requiring opaque IDs
	igList := callV2(ckA, "tools/call", map[string]any{"name": "issue_get", "arguments": map[string]any{}})
	igText := igList["result"].(map[string]any)["content"].([]any)[0].(map[string]any)["text"].(string)
	if !strings.Contains(igText, `"mode":"list"`) {
		t.Fatalf("issue_get list mode failed: %s", igText)
	}
	rgList := callV2(ckA, "tools/call", map[string]any{"name": "review_get", "arguments": map[string]any{}})
	rgText := rgList["result"].(map[string]any)["content"].([]any)[0].(map[string]any)["text"].(string)
	if !strings.Contains(rgText, `"mode":"list"`) {
		t.Fatalf("review_get list mode failed: %s", rgText)
	}
	vgList := callV2(ckA, "tools/call", map[string]any{"name": "verify_get", "arguments": map[string]any{}})
	vgText := vgList["result"].(map[string]any)["content"].([]any)[0].(map[string]any)["text"].(string)
	if !strings.Contains(vgText, `"mode":"list"`) || !strings.Contains(vgText, `"cases"`) {
		t.Fatalf("verify_get list mode failed: %s", vgText)
	}
	rlRes := callV2(ckA, "resources/list", nil)
	if !strings.Contains(fmt.Sprint(rlRes), "webuddy://projects") {
		t.Fatalf("resources/list missing webuddy://projects: %v", rlRes)
	}
	rrRes := callV2(ckA, "resources/read", map[string]any{"uri": "webuddy://projects"})
	if !strings.Contains(fmt.Sprint(rrRes), "proj-v2-a") || strings.Contains(fmt.Sprint(rrRes), "proj-v2-b") {
		t.Fatalf("resources/read tenant isolation failed: %v", rrRes)
	}

	// 2. Agent A (WorkBuddy) saves context using repoRemote (no projectId needed!)
	saveRes := callV2(ckA, "tools/call", map[string]any{
		"name": "context_save",
		"arguments": map[string]any{
			"repoRemote": "git@github.com:acme/billing.git",
			"key":        "TAPD-1042",
			"content":    "已审批单据禁止直接修改金额，必须走冲红流程。",
			"tags":       []string{"billing", "invariant"},
		},
	})
	saveMap := saveRes["result"].(map[string]any)
	if isErr, _ := saveMap["isError"].(bool); isErr {
		t.Fatalf("context_save failed: %+v", saveRes)
	}

	// 3. Optimistic lock conflict check on expected_revision=99
	conflictRes := callV2(ckA, "tools/call", map[string]any{
		"name": "context_save",
		"arguments": map[string]any{
			"repoRemote":        "https://github.com/acme/billing.git",
			"key":               "TAPD-1042",
			"content":           "stale overwrite",
			"expected_revision": 99,
		},
	})
	if isErr, _ := conflictRes["result"].(map[string]any)["isError"].(bool); !isErr {
		t.Fatalf("expected CONTEXT_CONFLICT when expected_revision mismatches, got: %+v", conflictRes)
	}

	// 4. Agent B (Cursor) reads context via HTTPS repoRemote (zero copy-paste!)
	getRes := callV2(ckA, "tools/call", map[string]any{
		"name": "context_get",
		"arguments": map[string]any{
			"repoRemote": "https://github.com/acme/billing.git",
			"key":        "TAPD-1042",
		},
	})
	getRaw, _ := json.Marshal(getRes)
	if !strings.Contains(string(getRaw), "冲红流程") {
		t.Fatalf("expected saved context content, got: %s", string(getRaw))
	}

	// 5. Cross-tenant isolation: Bob cannot read Alice's context!
	crossRes := callV2(ckB, "tools/call", map[string]any{
		"name": "context_get",
		"arguments": map[string]any{
			"projectId": "proj-v2-a",
			"key":       "TAPD-1042",
		},
	})
	if isErr, _ := crossRes["result"].(map[string]any)["isError"].(bool); !isErr {
		t.Fatalf("expected cross-tenant context_get to be rejected, got: %+v", crossRes)
	}

	// 6. review_run(mode=preflight) detects leaked secret and marks canUnlockDeliver=false!
	preRes := callV2(ckA, "tools/call", map[string]any{
		"name": "review_run",
		"arguments": map[string]any{
			"repoRemote": "https://github.com/acme/billing.git",
			"mode":       "preflight",
			"diff":       "diff --git a/billing.go b/billing.go\n+const k = \"sk-1234567890abcdefghijklmnop\"\n",
		},
	})
	preText := preRes["result"].(map[string]any)["content"].([]any)[0].(map[string]any)["text"].(string)
	if !strings.Contains(preText, "硬编码密钥") || !strings.Contains(preText, `"canUnlockDeliver":false`) {
		t.Fatalf("expected secret detection and canUnlockDeliver=false in preflight, got: %s", preText)
	}

	// 7. review_run(mode=commit) strictly forbids client-supplied diff!
	badCommit := callV2(ckA, "tools/call", map[string]any{
		"name": "review_run",
		"arguments": map[string]any{
			"repoRemote": "https://github.com/acme/billing.git",
			"mode":       "commit",
			"diff":       "fake diff",
		},
	})
	if isErr, _ := badCommit["result"].(map[string]any)["isError"].(bool); !isErr {
		t.Fatalf("expected commit mode with client diff to be rejected, got: %+v", badCommit)
	}

	// 8. P0 Token Project & Tool Scope enforcement + Audit log verification
	tokCreateReq := httptest.NewRequest(http.MethodPost, "/api/auth/tokens", strings.NewReader(`{"name":"ReadOnly Cursor","expiresInDays":30,"projectIds":["proj-v2-a"],"scopes":["kb:read","context:read"]}`))
	tokCreateReq.Header.Set("Content-Type", "application/json")
	tokCreateReq.AddCookie(ckA)
	tokCreateRec := httptest.NewRecorder()
	srv.ServeHTTP(tokCreateRec, tokCreateReq)
	if tokCreateRec.Code != http.StatusCreated {
		t.Fatalf("create scoped token failed: %d %s", tokCreateRec.Code, tokCreateRec.Body.String())
	}
	var tokOut struct {
		Token string `json:"token"`
	}
	_ = json.Unmarshal(tokCreateRec.Body.Bytes(), &tokOut)

	callWithBearer := func(method string, params any) map[string]any {
		body, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 9, "method": method, "params": params})
		req := httptest.NewRequest(http.MethodPost, "/mcp/v2", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+tokOut.Token)
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		var out map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return out
	}
	// Allowed: context_get on proj-v2-a
	okRead := callWithBearer("tools/call", map[string]any{
		"name":      "context_get",
		"arguments": map[string]any{"projectId": "proj-v2-a", "key": "TAPD-1042"},
	})
	if isErr, _ := okRead["result"].(map[string]any)["isError"].(bool); isErr {
		t.Fatalf("expected scoped readonly token to allow context_get, got: %+v", okRead)
	}
	// Denied: context_save requires context:write
	deniedWrite := callWithBearer("tools/call", map[string]any{
		"name":      "context_save",
		"arguments": map[string]any{"projectId": "proj-v2-a", "key": "X", "content": "should fail"},
	})
	if isErr, _ := deniedWrite["result"].(map[string]any)["isError"].(bool); !isErr {
		t.Fatalf("expected scoped readonly token to reject context_save, got: %+v", deniedWrite)
	}
	// Denied: scoped MCP v2 token must NOT bypass restrictions via REST /api/* or legacy /mcp
	restBypass := httptest.NewRequest(http.MethodGet, "/api/capabilities", nil)
	restBypass.Header.Set("Authorization", "Bearer "+tokOut.Token)
	restBypassRec := httptest.NewRecorder()
	srv.ServeHTTP(restBypassRec, restBypass)
	if restBypassRec.Code != http.StatusForbidden {
		t.Fatalf("expected scoped MCP v2 token to get 403 on REST /api/capabilities, got %d: %s", restBypassRec.Code, restBypassRec.Body.String())
	}

	// 9. P2 3-in-1 Delivery Evidence Card API + PR repo ownership check
	revRec := domain.CodeReviewRecord{
		ID:         "rev-ev-1",
		ProjectID:  "proj-v2-a",
		Title:      "订单冲红审查",
		Round:      2,
		BaseCommit: "abc123456789",
		HeadCommit: "def987654321",
		DiffSHA256: "112233445566",
		Writer:     "alice",
		Reviewer:   "codex",
		Verdict:    "pass",
		Complete:   true,
		TotalParts: 1,
		Source:     "ai",
		CreatedBy:  "alice",
		CreatedAt:  time.Now().UTC(),
	}
	if err := store.PutCodeReview(revRec); err != nil {
		t.Fatal(err)
	}
	evReq := httptest.NewRequest(http.MethodGet, "/api/codereview/reviews/rev-ev-1/evidence-card", nil)
	evReq.AddCookie(ckA)
	evRec := httptest.NewRecorder()
	srv.ServeHTTP(evRec, evReq)
	if evRec.Code != http.StatusOK || !strings.Contains(evRec.Body.String(), "三合一交付证据卡") {
		t.Fatalf("expected 200 evidence card with markdown, got %d: %s", evRec.Code, evRec.Body.String())
	}
	// Missing RepoPath -> must match deliveryGateDecision and report gatePassed=false!
	if strings.Contains(evRec.Body.String(), `"gatePassed":true`) {
		t.Fatalf("expected evidence card without RepoPath to have gatePassed=false matching deliver-pr, got: %s", evRec.Body.String())
	}
	// Publishing PR comment to an unrelated GitHub repo must return 403!
	badPR := httptest.NewRequest(http.MethodPost, "/api/codereview/reviews/rev-ev-1/publish-pr-comment", strings.NewReader(`{"prUrl":"https://github.com/evil/other-repo/pull/99"}`))
	badPR.Header.Set("Content-Type", "application/json")
	badPR.AddCookie(ckA)
	badPRRec := httptest.NewRecorder()
	srv.ServeHTTP(badPRRec, badPR)
	if badPRRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for unrelated GitHub repo in publish-pr-comment, got %d: %s", badPRRec.Code, badPRRec.Body.String())
	}
}

func TestWebuddyMCPv2Full9ToolTeamCollaboration(t *testing.T) {
	t.Setenv("AGENTFLOW_AUTH_REQUIRED", "1")
	t.Setenv("AGENTFLOW_SESSION_SECRET", "mcp-v2-collab-secret")
	t.Setenv("WEBUDDY_SIGNUP_ENABLED", "1")
	t.Setenv("AGENTFLOW_MCP_V2_STORE", filepath.Join(t.TempDir(), "mcp_v2_collab.json"))
	t.Setenv("AGENTFLOW_AUTOTEST_DIR", filepath.Join(t.TempDir(), "autotest_collab"))

	origTenant := defaultTenantStore
	defaultTenantStore = &tenantStore{path: filepath.Join(t.TempDir(), "tenants_collab.json")}
	t.Cleanup(func() { defaultTenantStore = origTenant })

	origMCP := defaultMCPv2Store
	defaultMCPv2Store = &sharedContextStore{entries: map[string]sharedContextEntry{}, tokenPolicies: map[string]tokenScopePolicy{}}
	t.Cleanup(func() { defaultMCPv2Store = origMCP })

	origAT := defaultAutoTestStore
	defaultAutoTestStore = &autoTestStore{}
	t.Cleanup(func() { defaultAutoTestStore = origAT })

	store, err := repo.OpenTest()
	if err != nil {
		t.Fatalf("OpenTest: %v", err)
	}
	defer store.Close()

	srv := New(store, engine.New(store, runtime.NewManager(filepath.Join(t.TempDir(), "ws"))), tracker.NewService(), "", "")

	// Mock target web app on allowed local preview port (18xxx) for real AutoTest verify_run execution
	ln, lerr := net.Listen("tcp", "127.0.0.1:18987")
	if lerr != nil {
		ln, lerr = net.Listen("tcp", "127.0.0.1:18988")
	}
	if lerr != nil {
		t.Fatalf("listen preview port: %v", lerr)
	}
	targetApp := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(`<html><body><h1>月度核算台</h1><button id="export-btn">导出汇总</button></body></html>`))
	}))
	targetApp.Listener = ln
	targetApp.Start()
	defer targetApp.Close()

	// Register team member Alice and set up project + TMH repo + review + AutoTest case
	regReq := httptest.NewRequest(http.MethodPost, "http://example.com/api/auth/register", strings.NewReader(`{"login":"alice","password":"Password123!","name":"Alice"}`))
	regReq.Header.Set("Content-Type", "application/json")
	regReq.Header.Set("Origin", "http://example.com")
	regRec := httptest.NewRecorder()
	srv.ServeHTTP(regRec, regReq)
	var ckA *http.Cookie
	for _, c := range regRec.Result().Cookies() {
		if c.Name == authCookieName {
			ckA = c
		}
	}
	if ckA == nil {
		t.Fatalf("failed to register alice: %d %s", regRec.Code, regRec.Body.String())
	}

	repoDir := t.TempDir()
	_ = os.MkdirAll(filepath.Join(repoDir, ".tmh", "knowledge"), 0o755)
	_ = os.WriteFile(filepath.Join(repoDir, ".tmh", "knowledge", "claims.md"), []byte("# 报销审批域\n- 发票号唯一性校验位于 server/claims.js:53\n"), 0o644)

	_ = store.PutProject(domain.Project{ID: "proj-collab", Name: "we-earn", OwnerID: 1})
	_ = store.PutRepository(domain.Repository{
		ID:        "repo-collab",
		ProjectID: "proj-collab",
		Name:      "we-earn",
		LocalPath: repoDir,
		CloneURL:  "https://github.com/acme/we-earn.git",
	})
	// Initialize a real git repo so freshness & verify_run binding reflect real commits
	runGitInit := func(args ...string) string {
		cmd := exec.Command("git", args...)
		cmd.Dir = repoDir
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v failed: %v %s", args, err, string(out))
		}
		return strings.TrimSpace(string(out))
	}
	runGitInit("init")
	runGitInit("config", "user.email", "test@webuddy.local")
	runGitInit("config", "user.name", "Webuddy Test")
	_ = os.WriteFile(filepath.Join(repoDir, "claims.js"), []byte("exports.claim = () => true;\n"), 0o644)
	runGitInit("add", ".")
	runGitInit("commit", "-m", "base")
	collabBase := runGitInit("rev-parse", "HEAD")
	_ = os.WriteFile(filepath.Join(repoDir, "claims.js"), []byte("exports.claim = (id) => Boolean(id);\n"), 0o644)
	runGitInit("add", ".")
	runGitInit("commit", "-m", "feat: invoice uniqueness")
	collabHead := runGitInit("rev-parse", "HEAD")
	collabDiff := runGitInit("diff", "--no-ext-diff", "--no-textconv", collabBase+".."+collabHead)
	collabSum := sha256.Sum256([]byte(collabDiff + "\n"))

	_ = store.PutCodeReview(domain.CodeReviewRecord{
		ID:         "rev-collab-1",
		ProjectID:  "proj-collab",
		Title:      "月度核算台发票唯一性校验",
		Round:      1,
		RepoPath:   repoDir,
		BaseCommit: collabBase,
		HeadCommit: collabHead,
		DiffSHA256: hex.EncodeToString(collabSum[:]),
		Writer:     "alice",
		Reviewer:   "codex",
		Verdict:    "pass",
		Complete:   true,
		TotalParts: 1,
		Source:     "ai",
		CreatedBy:  "alice",
		CreatedAt:  time.Now().UTC(),
	})

	tid := defaultTenantStore.projectTenant("proj-collab")
	_ = defaultAutoTestStore.putCase(AutoTestCase{
		ID:              "case-collab-1",
		TenantID:        tid,
		ProjectID:       "proj-collab",
		Title:           "月度核算台页面验收",
		BaseURL:         targetApp.URL,
		CurrentRevision: 1,
		Steps: []AutoTestStep{
			{ID: "s1", Name: "打开月度核算台", Action: "navigate", TargetURL: targetApp.URL},
			{ID: "s2", Name: "校验标题文本", Action: "assert_text", Expected: "月度核算台"},
		},
		CreatedAt: time.Now().UTC(),
		UpdatedAt: time.Now().UTC(),
	})

	// Mint scoped project token for multi-agent /mcp/v2 collaboration
	tokReq := httptest.NewRequest(http.MethodPost, "/api/auth/tokens", strings.NewReader(`{"name":"TeamCollab-MCP","expiresInDays":7,"projectIds":["proj-collab"],"scopes":[]}`))
	tokReq.Header.Set("Content-Type", "application/json")
	tokReq.AddCookie(ckA)
	tokRec := httptest.NewRecorder()
	srv.ServeHTTP(tokRec, tokReq)
	if tokRec.Code != http.StatusCreated {
		t.Fatalf("create token failed: %d %s", tokRec.Code, tokRec.Body.String())
	}
	var tokResp struct {
		Token string `json:"token"`
	}
	_ = json.Unmarshal(tokRec.Body.Bytes(), &tokResp)

	callMCP := func(clientName, method string, params any) (map[string]any, string, bool) {
		body, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
		req := httptest.NewRequest(http.MethodPost, "/mcp/v2", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+tokResp.Token)
		req.Header.Set("X-MCP-Client", clientName)
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("[%s] %s HTTP %d: %s", clientName, method, rec.Code, rec.Body.String())
		}
		var out map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		res, _ := out["result"].(map[string]any)
		isErr, _ := res["isError"].(bool)
		text := ""
		if content, ok := res["content"].([]any); ok && len(content) > 0 {
			if first, ok := content[0].(map[string]any); ok {
				text, _ = first["text"].(string)
			}
		}
		return out, text, isErr
	}

	// 1. Handshake & tools/list (all 14 tools)
	listOut, _, _ := callMCP("WorkBuddy", "tools/list", map[string]any{})
	tools := listOut["result"].(map[string]any)["tools"].([]any)
	if len(tools) != 14 {
		t.Fatalf("expected 14 tools, got %d", len(tools))
	}

	// 2. Agent A (WorkBuddy) saves shared requirement context
	_, saveTxt, isErr := callMCP("WorkBuddy", "tools/call", map[string]any{
		"name": "context_save",
		"arguments": map[string]any{
			"repoRemote": "https://github.com/acme/we-earn.git",
			"key":        "WEEARN-9",
			"content":    "需求确认：月度核算台增加发票号唯一性校验",
			"tags":       []string{"we-earn", "collab"},
		},
	})
	if isErr || !strings.Contains(saveTxt, `"revision":1`) {
		t.Fatalf("WorkBuddy context_save failed: err=%v text=%s", isErr, saveTxt)
	}

	// 3. Agent B (Cursor) pulls context, tests optimistic lock conflict, updates to rev 2
	_, getTxt, isErr := callMCP("Cursor", "tools/call", map[string]any{
		"name":      "context_get",
		"arguments": map[string]any{"repoRemote": "git@github.com:acme/we-earn.git", "key": "WEEARN-9"},
	})
	if isErr || !strings.Contains(getTxt, "发票号唯一性校验") {
		t.Fatalf("Cursor context_get failed: err=%v text=%s", isErr, getTxt)
	}
	_, conflictTxt, conflictErr := callMCP("Cursor", "tools/call", map[string]any{
		"name": "context_save",
		"arguments": map[string]any{
			"projectId":         "proj-collab",
			"key":               "WEEARN-9",
			"content":           "stale write",
			"expected_revision": 99,
		},
	})
	if !conflictErr || !strings.Contains(conflictTxt, "CONTEXT_CONFLICT") {
		t.Fatalf("expected CONTEXT_CONFLICT, got err=%v text=%s", conflictErr, conflictTxt)
	}
	_, rev2Txt, isErr := callMCP("Cursor", "tools/call", map[string]any{
		"name": "context_save",
		"arguments": map[string]any{
			"projectId":         "proj-collab",
			"key":               "WEEARN-9",
			"content":           "已实现 server/claims.js 唯一索引校验",
			"expected_revision": 1,
		},
	})
	if isErr || !strings.Contains(rev2Txt, `"revision":2`) {
		t.Fatalf("Cursor rev2 update failed: err=%v text=%s", isErr, rev2Txt)
	}

	// 4. Agent C (Codex) runs review_run(preflight), review_get, verify_run(reviewId), verify_get
	_, preTxt, isErr := callMCP("Codex", "tools/call", map[string]any{
		"name": "review_run",
		"arguments": map[string]any{
			"projectId": "proj-collab",
			"mode":      "preflight",
			"diff":      "diff --git a/claims.js b/claims.js\n+const apiKey = \"sk-1234567890abcdefghijklmnop\"\n",
		},
	})
	if isErr || !strings.Contains(preTxt, `"canUnlockDeliver":false`) {
		t.Fatalf("Codex review_run(preflight) failed: err=%v text=%s", isErr, preTxt)
	}
	_, revGetTxt, isErr := callMCP("Codex", "tools/call", map[string]any{
		"name":      "review_get",
		"arguments": map[string]any{"reviewId": "rev-collab-1"},
	})
	if isErr || !strings.Contains(revGetTxt, `"verdict":"pass"`) {
		t.Fatalf("Codex review_get failed: err=%v text=%s", isErr, revGetTxt)
	}
	_, verRunTxt, isErr := callMCP("Codex", "tools/call", map[string]any{
		"name":      "verify_run",
		"arguments": map[string]any{"projectId": "proj-collab", "reviewId": "rev-collab-1"},
	})
	if isErr || !strings.Contains(verRunTxt, `"reviewId":"rev-collab-1"`) {
		t.Fatalf("Codex verify_run failed: err=%v text=%s", isErr, verRunTxt)
	}
	var verRunPayload struct {
		RunID string `json:"runId"`
	}
	_ = json.Unmarshal([]byte(verRunTxt), &verRunPayload)
	_, verGetTxt, isErr := callMCP("Codex", "tools/call", map[string]any{
		"name":      "verify_get",
		"arguments": map[string]any{"runId": verRunPayload.RunID},
	})
	if isErr || !strings.Contains(verGetTxt, verRunPayload.RunID) {
		t.Fatalf("Codex verify_get failed: err=%v text=%s", isErr, verGetTxt)
	}

	// 5. Verify 3-in-1 Evidence Card automatically reflects review_linked AutoTest!
	evReq := httptest.NewRequest(http.MethodGet, "/api/codereview/reviews/rev-collab-1/evidence-card", nil)
	evReq.AddCookie(ckA)
	evRec := httptest.NewRecorder()
	srv.ServeHTTP(evRec, evReq)
	if evRec.Code != http.StatusOK || !strings.Contains(evRec.Body.String(), `"bindingKind":"review_linked"`) || !strings.Contains(evRec.Body.String(), verRunPayload.RunID) {
		t.Fatalf("expected evidence card to show review_linked run %s, got %d: %s", verRunPayload.RunID, evRec.Code, evRec.Body.String())
	}

	// 6. Verify multi-agent audit log recorded WorkBuddy, Cursor, and Codex
	audReq := httptest.NewRequest(http.MethodGet, "/api/mcp/v2/audits?limit=20", nil)
	audReq.AddCookie(ckA)
	audRec := httptest.NewRecorder()
	srv.ServeHTTP(audRec, audReq)
	audBody := audRec.Body.String()
	if audRec.Code != http.StatusOK || !strings.Contains(audBody, "WorkBuddy") || !strings.Contains(audBody, "Cursor") || !strings.Contains(audBody, "Codex") {
		t.Fatalf("expected audit log to record WorkBuddy, Cursor, Codex, got %d: %s", audRec.Code, audBody)
	}

	// 7. H3 Web UI regression: POST /api/webuddy/autotest/cases/:id/run with reviewId binds evidence card
	webRunReq := httptest.NewRequest(http.MethodPost, "/api/webuddy/autotest/cases/case-collab-1/run", strings.NewReader(`{"reviewId":"rev-collab-1"}`))
	webRunReq.Header.Set("Content-Type", "application/json")
	webRunReq.AddCookie(ckA)
	webRunRec := httptest.NewRecorder()
	srv.ServeHTTP(webRunRec, webRunReq)
	if webRunRec.Code != http.StatusOK || !strings.Contains(webRunRec.Body.String(), `"reviewId":"rev-collab-1"`) {
		t.Fatalf("expected web runCaseHandler to bind reviewId, got %d: %s", webRunRec.Code, webRunRec.Body.String())
	}

	// 8. H2 regression: fail verdict with empty Blocking MUST be cleared by qualifying peer signoff
	gitRepo := t.TempDir()
	runGit := func(args ...string) string {
		cmd := exec.Command("git", args...)
		cmd.Dir = gitRepo
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v failed: %v %s", args, err, string(out))
		}
		return strings.TrimSpace(string(out))
	}
	runGit("init")
	runGit("config", "user.email", "test@webuddy.local")
	runGit("config", "user.name", "Test")
	_ = os.WriteFile(filepath.Join(gitRepo, "a.txt"), []byte("v1\n"), 0o644)
	runGit("add", ".")
	runGit("commit", "-m", "c1")
	baseSHA := runGit("rev-parse", "HEAD")
	_ = os.WriteFile(filepath.Join(gitRepo, "a.txt"), []byte("v2\n"), 0o644)
	runGit("add", ".")
	runGit("commit", "-m", "c2")
	headSHA := runGit("rev-parse", "HEAD")
	diffRawCmd := exec.Command("git", "diff", baseSHA, headSHA)
	diffRawCmd.Dir = gitRepo
	diffRawBytes, _ := diffRawCmd.Output()
	diffSum := sha256.Sum256(diffRawBytes)

	failEmptyRev := domain.CodeReviewRecord{
		ID:         "rev-fail-empty",
		ProjectID:  "proj-collab",
		Title:      "空阻断 fail 门禁验证",
		RepoPath:   gitRepo,
		BaseCommit: baseSHA,
		HeadCommit: headSHA,
		DiffSHA256: hex.EncodeToString(diffSum[:]),
		Writer:     "bob",
		Reviewer:   "codex",
		Verdict:    "fail",
		Blocking:   []string{},
		Complete:   true,
		TotalParts: 1,
		Source:     "ai",
		CreatedBy:  "bob",
		CreatedAt:  time.Now().UTC(),
	}
	failEmptyRev.Binding = codereview.ComputeBinding(failEmptyRev)
	_ = store.PutCodeReview(failEmptyRev)
	fbPayload, _ := json.Marshal(map[string]any{
		"requestId": "req-h2-1",
		"binding":   failEmptyRev.Binding,
		"minutes":   2,
		"note":      "同行人工核对无阻断项，确认放行",
		"findings":  []any{},
	})
	fbReq := httptest.NewRequest(http.MethodPost, "/api/codereview/reviews/rev-fail-empty/feedback", bytes.NewReader(fbPayload))
	fbReq.Header.Set("Content-Type", "application/json")
	fbReq.AddCookie(ckA)
	fbRec := httptest.NewRecorder()
	srv.ServeHTTP(fbRec, fbReq)
	if fbRec.Code != http.StatusOK {
		t.Fatalf("peer feedback failed: %d %s", fbRec.Code, fbRec.Body.String())
	}
	evFailReq := httptest.NewRequest(http.MethodGet, "/api/codereview/reviews/rev-fail-empty/evidence-card", nil)
	evFailReq.AddCookie(ckA)
	evFailRec := httptest.NewRecorder()
	srv.ServeHTTP(evFailRec, evFailReq)
	if evFailRec.Code != http.StatusOK || !strings.Contains(evFailRec.Body.String(), `"gatePassed":true`) {
		t.Fatalf("expected fail-with-empty-blocking + peer signoff to pass gate, got %d: %s", evFailRec.Code, evFailRec.Body.String())
	}
}

// TestWebuddyReviewRejectReworkAndMultiRoundClosure verifies the complete tri-audit
// "Reject -> MCP Rework Handoff -> Authoritative Round N+1 Re-Review -> Approve" loop:
//  1. AI Round 1 passes, but peer reviewer finds a missed bug -> trying to approve with missed fails (400).
//  2. Peer submits decision=request_changes -> gate blocks immediately, evidence-card shows changes_requested,
//     deliver-pr returns 409, Issue timeline gets comment, MCP review_get returns rework brief,
//     and MCP context_get("rework:<id>") is auto-populated.
//  3. Comment-only feedback never unlocks the gate; reviewer can still inspect rework-brief API.
//  4. Unrelated review in the same repo does NOT contaminate Round 2 parent linking.
//  5. Author fixes bug in a new commit and runs Round 2 with parentReviewId -> Round 2 preserves R1's BaseCommit
//     (full diff), carries over human missed bug, marks R1 SupersededBy=R2 (R1 delivery blocked), and R2 approve passes!
func TestWebuddyReviewRejectReworkAndMultiRoundClosure(t *testing.T) {
	t.Setenv("AGENTFLOW_AUTH_REQUIRED", "1")
	t.Setenv("AGENTFLOW_SESSION_SECRET", "rework-closure-secret")
	t.Setenv("WEBUDDY_SIGNUP_ENABLED", "1")
	t.Setenv("AGENTFLOW_MCP_V2_STORE", filepath.Join(t.TempDir(), "mcp_v2_rework.json"))

	origTenant := defaultTenantStore
	defaultTenantStore = &tenantStore{path: filepath.Join(t.TempDir(), "tenants_rework.json")}
	t.Cleanup(func() { defaultTenantStore = origTenant })

	origMCP := defaultMCPv2Store
	defaultMCPv2Store = &sharedContextStore{entries: map[string]sharedContextEntry{}, tokenPolicies: map[string]tokenScopePolicy{}}
	t.Cleanup(func() { defaultMCPv2Store = origMCP })

	store, err := repo.OpenTest()
	if err != nil {
		t.Fatalf("OpenTest: %v", err)
	}
	defer store.Close()
	srv := New(store, engine.New(store, runtime.NewManager(filepath.Join(t.TempDir(), "ws"))), tracker.NewService(), "", "")

	regUser := func(login, name string) *http.Cookie {
		req := httptest.NewRequest(http.MethodPost, "http://example.com/api/auth/register", strings.NewReader(`{"login":"`+login+`","password":"Password123!","name":"`+name+`"}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", "http://example.com")
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		for _, c := range rec.Result().Cookies() {
			if c.Name == authCookieName {
				return c
			}
		}
		t.Fatalf("failed to register %s: %d %s", login, rec.Code, rec.Body.String())
		return nil
	}
	ckAuthor := regUser("dev-author", "Dev Author")
	ckPeer := regUser("peer-reviewer", "Peer Reviewer")

	repoDir := t.TempDir()
	runGit := func(args ...string) string {
		cmd := exec.Command("git", args...)
		cmd.Dir = repoDir
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v failed: %v %s", args, err, string(out))
		}
		return strings.TrimSpace(string(out))
	}
	runGit("init")
	runGit("config", "user.email", "dev@webuddy.local")
	runGit("config", "user.name", "Dev Author")
	_ = os.WriteFile(filepath.Join(repoDir, "billing.js"), []byte("exports.charge = (n) => n;\n"), 0o644)
	runGit("add", ".")
	runGit("commit", "-m", "init billing")
	baseSHA := runGit("rev-parse", "HEAD")

	_ = os.WriteFile(filepath.Join(repoDir, "billing.js"), []byte("exports.charge = (n) => n * 100;\n"), 0o644)
	runGit("add", ".")
	runGit("commit", "-m", "feat: charge in cents")
	head1SHA := runGit("rev-parse", "HEAD")
	diff1Raw, _ := exec.Command("git", "-C", repoDir, "diff", "--no-ext-diff", "--no-textconv", baseSHA+".."+head1SHA).Output()
	sum1 := sha256.Sum256(diff1Raw)

	members := []domain.ProjectMember{}
	for _, u := range store.Users() {
		members = append(members, domain.ProjectMember{UserID: u.ID, Role: "maintainer"})
	}
	_ = store.PutProject(domain.Project{ID: "proj-rework", Key: "RW", Name: "Rework Proj", OwnerID: 1, Members: members})
	_ = store.PutRepository(domain.Repository{ID: "repo-rework", ProjectID: "proj-rework", Name: "billing", LocalPath: repoDir})
	_ = store.PutIssue(domain.Issue{ID: "iss-rework-1", ProjectID: "proj-rework", Title: "计费金额单位改为分", Status: "review"})

	r1 := domain.CodeReviewRecord{
		ID:         "rev-rw-1",
		ProjectID:  "proj-rework",
		IssueID:    "iss-rework-1",
		Title:      "RW-1 计费金额单位改为分",
		Round:      1,
		RepoPath:   repoDir,
		BaseCommit: baseSHA,
		HeadCommit: head1SHA,
		DiffSHA256: hex.EncodeToString(sum1[:]),
		Writer:     "dev-author",
		Reviewer:   "codex",
		Verdict:    "pass",
		Complete:   true,
		TotalParts: 1,
		Source:     "ai",
		CreatedBy:  "dev-author",
		CreatedAt:  time.Now().UTC(),
	}
	r1.Binding = codereview.ComputeBinding(r1)
	_ = store.PutCodeReview(r1)

	// 1. Peer tries to approve while reporting a missed bug -> must be rejected (400)
	badApproveBody, _ := json.Marshal(map[string]any{
		"requestId": "req-bad-approve",
		"binding":   r1.Binding,
		"decision":  "approve",
		"minutes":   3,
		"missed":    []string{"billing.js 未校验负数金额"},
		"note":      "发现负数金额漏洞",
		"findings":  []any{},
	})
	badReq := httptest.NewRequest(http.MethodPost, "/api/codereview/reviews/rev-rw-1/feedback", bytes.NewReader(badApproveBody))
	badReq.Header.Set("Content-Type", "application/json")
	badReq.AddCookie(ckPeer)
	badRec := httptest.NewRecorder()
	srv.ServeHTTP(badRec, badReq)
	if badRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 when approving with missed bug, got %d: %s", badRec.Code, badRec.Body.String())
	}

	// 2. Peer explicitly rejects (decision=request_changes)
	rejBody, _ := json.Marshal(map[string]any{
		"requestId": "req-reject-1",
		"binding":   r1.Binding,
		"decision":  "request_changes",
		"minutes":   4,
		"missed":    []string{"billing.js 未校验负数金额"},
		"note":      "请补充负数金额校验并增加单元测试",
		"findings":  []any{},
	})
	rejReq := httptest.NewRequest(http.MethodPost, "/api/codereview/reviews/rev-rw-1/feedback", bytes.NewReader(rejBody))
	rejReq.Header.Set("Content-Type", "application/json")
	rejReq.AddCookie(ckPeer)
	rejRec := httptest.NewRecorder()
	srv.ServeHTTP(rejRec, rejReq)
	if rejRec.Code != http.StatusOK {
		t.Fatalf("request_changes failed: %d %s", rejRec.Code, rejRec.Body.String())
	}

	// Verify Evidence Card & Delivery Gate immediately block with changes_requested
	evReq := httptest.NewRequest(http.MethodGet, "/api/codereview/reviews/rev-rw-1/evidence-card", nil)
	evReq.AddCookie(ckPeer)
	evRec := httptest.NewRecorder()
	srv.ServeHTTP(evRec, evReq)
	evBody := evRec.Body.String()
	if !strings.Contains(evBody, `"gatePassed":false`) || !strings.Contains(evBody, `"reviewState":"changes_requested"`) || !strings.Contains(evBody, `"hasQualifyingPeerSignoff":false`) {
		t.Fatalf("expected evidence card blocked with changes_requested, got %s", evBody)
	}

	// Verify Issue comment was automatically written AND Issue status reopened to in_progress
	comments := store.Comments("iss-rework-1")
	if len(comments) == 0 || !strings.Contains(comments[0].Body, "billing.js 未校验负数金额") {
		t.Fatalf("expected reject comment on issue iss-rework-1, got %+v", comments)
	}
	if issAfterReject, ok := store.Issue("iss-rework-1"); !ok || issAfterReject.Status != "in_progress" {
		t.Fatalf("expected issue iss-rework-1 status reopened to in_progress after reject, got %+v", issAfterReject)
	}

	// Follow-up comment-only feedback from the same peer must NEVER overwrite prior request_changes!
	cmtBody, _ := json.Marshal(map[string]any{
		"requestId": "req-comment-after-reject",
		"binding":   r1.Binding,
		"decision":  "comment",
		"minutes":   1,
		"note":      "顺便提醒：单测覆盖 0 和 -1 两个边界值",
		"findings":  []any{},
	})
	cmtReq := httptest.NewRequest(http.MethodPost, "/api/codereview/reviews/rev-rw-1/feedback", bytes.NewReader(cmtBody))
	cmtReq.Header.Set("Content-Type", "application/json")
	cmtReq.AddCookie(ckPeer)
	cmtRec := httptest.NewRecorder()
	srv.ServeHTTP(cmtRec, cmtReq)
	if cmtRec.Code != http.StatusOK {
		t.Fatalf("comment feedback failed: %d %s", cmtRec.Code, cmtRec.Body.String())
	}
	evAfterCmtReq := httptest.NewRequest(http.MethodGet, "/api/codereview/reviews/rev-rw-1/evidence-card", nil)
	evAfterCmtReq.AddCookie(ckPeer)
	evAfterCmtRec := httptest.NewRecorder()
	srv.ServeHTTP(evAfterCmtRec, evAfterCmtReq)
	if !strings.Contains(evAfterCmtRec.Body.String(), `"gatePassed":false`) || !strings.Contains(evAfterCmtRec.Body.String(), `"reviewState":"changes_requested"`) {
		t.Fatalf("comment-only feedback must NOT unlock gate after request_changes, got %s", evAfterCmtRec.Body.String())
	}

	// Verify rework-brief HTTP API
	rbReq := httptest.NewRequest(http.MethodGet, "/api/codereview/reviews/rev-rw-1/rework-brief", nil)
	rbReq.AddCookie(ckAuthor)
	rbRec := httptest.NewRecorder()
	srv.ServeHTTP(rbRec, rbReq)
	if rbRec.Code != http.StatusOK || !strings.Contains(rbRec.Body.String(), "billing.js 未校验负数金额") || !strings.Contains(rbRec.Body.String(), "parentReviewId") {
		t.Fatalf("expected rework-brief to include missed bug and parentReviewId, got %d: %s", rbRec.Code, rbRec.Body.String())
	}

	// Verify MCP v2 review_get and context_get("rework:rev-rw-1") expose the human rejection!
	tokReq := httptest.NewRequest(http.MethodPost, "/api/auth/tokens", strings.NewReader(`{"name":"Rework-MCP","expiresInDays":7,"projectIds":["proj-rework"],"scopes":[]}`))
	tokReq.Header.Set("Content-Type", "application/json")
	tokReq.AddCookie(ckAuthor)
	tokRec := httptest.NewRecorder()
	srv.ServeHTTP(tokRec, tokReq)
	var tokResp struct{ Token string `json:"token"` }
	_ = json.Unmarshal(tokRec.Body.Bytes(), &tokResp)

	callMCP := func(name string, args map[string]any) (string, bool) {
		body, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{"name": name, "arguments": args}})
		req := httptest.NewRequest(http.MethodPost, "/mcp/v2", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+tokResp.Token)
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		var out map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		res, _ := out["result"].(map[string]any)
		isErr, _ := res["isError"].(bool)
		text := ""
		if content, ok := res["content"].([]any); ok && len(content) > 0 {
			if first, ok := content[0].(map[string]any); ok {
				text, _ = first["text"].(string)
			}
		}
		return text, isErr
	}

	rgTxt, rgErr := callMCP("review_get", map[string]any{"issueId": "iss-rework-1"})
	if rgErr || !strings.Contains(rgTxt, `"state":"changes_requested"`) || !strings.Contains(rgTxt, "billing.js 未校验负数金额") {
		t.Fatalf("expected MCP review_get(issueId) to return changes_requested & human missed bug, got err=%v text=%s", rgErr, rgTxt)
	}
	cgTxt, cgErr := callMCP("context_get", map[string]any{"projectId": "proj-rework", "key": "rework:rev-rw-1"})
	if cgErr || !strings.Contains(cgTxt, "billing.js 未校验负数金额") {
		t.Fatalf("expected MCP context_get(rework:rev-rw-1) to contain rework brief, got err=%v text=%s", cgErr, cgTxt)
	}

	// 3. Insert an unrelated review in the same repo, then author fixes the bug and triggers Round 2 via parentReviewId
	_ = store.PutCodeReview(domain.CodeReviewRecord{
		ID:         "rev-unrelated",
		ProjectID:  "proj-rework",
		Title:      "无关需求 B",
		Round:      1,
		RepoPath:   repoDir,
		BaseCommit: "deadbeef",
		HeadCommit: "cafebabe",
		Verdict:    "fail",
		Blocking:   []string{"unrelated.js:1 无关阻断"},
		Source:     "ai",
		CreatedAt:  time.Now().UTC().Add(time.Second),
	})

	_ = os.WriteFile(filepath.Join(repoDir, "billing.js"), []byte("exports.charge = (n) => { if (n < 0) throw new Error('neg'); return n * 100; };\n"), 0o644)
	runGit("add", ".")
	runGit("commit", "-m", "fix: reject negative amount")

	// Inject a capturing diagnoser to verify Round 2 preserves BaseCommit, Carry, RequirementContext & anti-evasion rule
	crSvc := codereview.NewService(store, func() string { return "rev-rw-2" })
	var capturedPrompt string
	r2, err := crSvc.RunAutomatedReview(context.Background(), codereview.RunAutomatedReviewInput{
		ProjectID:          "proj-rework",
		ParentReviewID:     "rev-rw-1",
		RequirementContext: "关联需求 [iss-rework-1] 计费金额单位改为分",
		HeadRef:            "HEAD",
		Writer:             "dev-author",
		Reviewer:           "codex",
	}, "dev-author", capturingPassDiagnoser{onPrompt: func(p string) { capturedPrompt = p }})
	if err != nil {
		t.Fatalf("Round 2 RunAutomatedReview failed: %v", err)
	}
	if !strings.Contains(capturedPrompt, "原需求目标与防回避红线") || !strings.Contains(capturedPrompt, "计费金额单位改为分") {
		t.Fatalf("expected Round 2 prompt to include RequirementContext & anti-evasion rule, got: %s", capturedPrompt)
	}
	if r2.Round != 2 || r2.ParentReviewID != "rev-rw-1" {
		t.Fatalf("expected Round 2 linked to rev-rw-1, got round=%d parent=%s", r2.Round, r2.ParentReviewID)
	}
	if r2.BaseCommit != baseSHA {
		t.Fatalf("expected Round 2 to preserve R1 BaseCommit %s (full branch diff), got %s", baseSHA, r2.BaseCommit)
	}
	foundCarry := false
	for _, c := range r2.Carry {
		if strings.Contains(c.Detail, "billing.js 未校验负数金额") {
			foundCarry = true
		}
	}
	if !foundCarry {
		t.Fatalf("expected Round 2 Carry to inherit human missed bug, got %+v", r2.Carry)
	}
	// Verify R1 is now superseded and cannot be delivered
	r1After, _ := store.CodeReview("rev-rw-1")
	if r1After.SupersededBy != "rev-rw-2" {
		t.Fatalf("expected R1 SupersededBy=rev-rw-2, got %q", r1After.SupersededBy)
	}
	evOldReq := httptest.NewRequest(http.MethodGet, "/api/codereview/reviews/rev-rw-1/evidence-card", nil)
	evOldReq.AddCookie(ckPeer)
	evOldRec := httptest.NewRecorder()
	srv.ServeHTTP(evOldRec, evOldReq)
	if !strings.Contains(evOldRec.Body.String(), `"reviewState":"superseded"`) || !strings.Contains(evOldRec.Body.String(), `"gatePassed":false`) {
		t.Fatalf("expected superseded R1 evidence card to block, got %s", evOldRec.Body.String())
	}

	// 4. Peer approves R2 -> gate passes!
	app2Body, _ := json.Marshal(map[string]any{
		"requestId": "req-approve-r2",
		"binding":   r2.Binding,
		"decision":  "approve",
		"minutes":   2,
		"note":      "已核实负数金额校验已补齐，第 2 轮通过签收",
		"findings":  []any{},
	})
	app2Req := httptest.NewRequest(http.MethodPost, "/api/codereview/reviews/rev-rw-2/feedback", bytes.NewReader(app2Body))
	app2Req.Header.Set("Content-Type", "application/json")
	app2Req.AddCookie(ckPeer)
	app2Rec := httptest.NewRecorder()
	srv.ServeHTTP(app2Rec, app2Req)
	if app2Rec.Code != http.StatusOK {
		t.Fatalf("R2 approve failed: %d %s", app2Rec.Code, app2Rec.Body.String())
	}
	ev2Req := httptest.NewRequest(http.MethodGet, "/api/codereview/reviews/rev-rw-2/evidence-card", nil)
	ev2Req.AddCookie(ckPeer)
	ev2Rec := httptest.NewRecorder()
	srv.ServeHTTP(ev2Rec, ev2Req)
	if !strings.Contains(ev2Rec.Body.String(), `"gatePassed":true`) || !strings.Contains(ev2Rec.Body.String(), `"reviewState":"approved"`) {
		t.Fatalf("expected R2 evidence card approved & gatePassed=true, got %s", ev2Rec.Body.String())
	}

	// 5. External Agent Bearer token MUST NOT be allowed to call merge-pr (403 human-only guard)
	mergeAgentReq := httptest.NewRequest(http.MethodPost, "/api/codereview/reviews/rev-rw-2/merge-pr", strings.NewReader(`{}`))
	mergeAgentReq.Header.Set("Content-Type", "application/json")
	mergeAgentReq.Header.Set("Authorization", "Bearer "+tokResp.Token)
	mergeAgentRec := httptest.NewRecorder()
	srv.ServeHTTP(mergeAgentRec, mergeAgentReq)
	if mergeAgentRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 when external Agent token calls merge-pr, got %d: %s", mergeAgentRec.Code, mergeAgentRec.Body.String())
	}
}

type capturingPassDiagnoser struct {
	onPrompt func(string)
}

func (c capturingPassDiagnoser) DiagnoseBatch(_ context.Context, req codereview.BatchRequest) (codereview.BatchDiagnosis, error) {
	if c.onPrompt != nil {
		c.onPrompt(req.Prompt)
	}
	return codereview.BatchDiagnosis{Verdict: "pass", Evidence: "stub pass"}, nil
}
