package httpapi

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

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

	// 1. tools/list exposes exactly 9 orthogonal tools (no approve/gate.pass!)
	listRes := callV2(ckA, "tools/list", nil)
	tools := listRes["result"].(map[string]any)["tools"].([]any)
	if len(tools) != 9 {
		t.Fatalf("expected 9 orthogonal tools, got %d", len(tools))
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
