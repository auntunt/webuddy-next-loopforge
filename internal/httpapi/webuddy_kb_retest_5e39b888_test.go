package httpapi

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/engine"
	"agentflow/internal/notification"
	"agentflow/internal/repo"
	"agentflow/internal/runtime"
	"agentflow/internal/tracker"
)

func TestWebuddyKBRetest5e39b888RevokeExpireReplaceAndReauthorize(t *testing.T) {
	t.Setenv("AGENTFLOW_AUTH_REQUIRED", "1")
	t.Setenv("AGENTFLOW_SESSION_SECRET", "retest-5e39b888-kb-secret")
	t.Setenv("WEBUDDY_SIGNUP_ENABLED", "1")
	t.Setenv("WEBUDDY_DATA_DIR", t.TempDir())
	t.Setenv("WEBUDDY_TEAM_KB_DIR", t.TempDir())
	t.Setenv("AGENTFLOW_MCP_V2_STORE", filepath.Join(t.TempDir(), "mcp_v2.json"))
	t.Setenv("WEBUDDY_COMPANION_HOME", t.TempDir())

	origTenant := defaultTenantStore
	defaultTenantStore = &tenantStore{path: filepath.Join(t.TempDir(), "tenants.json")}
	t.Cleanup(func() { defaultTenantStore = origTenant })

	origKB := defaultSharedKBStore
	defaultSharedKBStore = &sharedKBStore{path: filepath.Join(t.TempDir(), "shared_kb.json")}
	t.Cleanup(func() { defaultSharedKBStore = origKB })

	origMCP := defaultMCPv2Store
	defaultMCPv2Store = &sharedContextStore{entries: map[string]sharedContextEntry{}}
	t.Cleanup(func() { defaultMCPv2Store = origMCP })

	store, err := repo.OpenTest()
	if err != nil {
		t.Fatalf("OpenTest: %v", err)
	}
	t.Cleanup(func() { store.Close() })

	srv := NewWithNotifications(store, engine.New(store, runtime.NewManager(filepath.Join(t.TempDir(), "ws"))), tracker.NewService(), "", "", notification.New(store))

	regIdx := 0
	register := func(login, name string) (domain.User, *http.Cookie) {
		regIdx++
		body, _ := json.Marshal(map[string]any{"login": login, "password": "test-password-12345", "name": name})
		req := httptest.NewRequest(http.MethodPost, "http://example.com/api/auth/register", bytes.NewReader(body))
		req.RemoteAddr = fmt.Sprintf("10.99.0.%d:12345", regIdx)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", "http://example.com")
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, req)
		if w.Code != 200 {
			t.Fatalf("register %s: %d %s", login, w.Code, w.Body.String())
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
		return out.User, nil
	}
	call := func(ck *http.Cookie, method, p string, payload any, want int) map[string]any {
		t.Helper()
		var rdr *bytes.Reader
		if payload != nil {
			b, _ := json.Marshal(payload)
			rdr = bytes.NewReader(b)
		} else {
			rdr = bytes.NewReader(nil)
		}
		req := httptest.NewRequest(method, "http://example.com"+p, rdr)
		req.Header.Set("Origin", "http://example.com")
		if payload != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		if ck != nil {
			req.AddCookie(ck)
		}
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, req)
		if w.Code != want {
			t.Fatalf("%s %s: got %d want %d body=%s", method, p, w.Code, want, w.Body.String())
		}
		var out map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		return out
	}

	alice, ckAlice := register("alice-kb", "甲")
	bobReader, ckReader := register("bob-reader", "乙读")
	carolWriter, ckCarol := register("carol-writer", "丙")
	tid := defaultTenantStore.activeTenantForUser(alice.ID, true)
	for _, u := range []domain.User{alice, bobReader, carolWriter} {
		role := "member"
		if u.ID == alice.ID {
			role = "owner"
		}
		_ = defaultTenantStore.upsertMember(tid, u.ID, role)
	}

	checkADEError(t, defaultTenantStore.mutateTenantState(func(state *tenantStateSnapshot) error {
		for _, u := range []domain.User{alice, bobReader, carolWriter} {
			state.UserActiveTenant[u.ID] = tid
		}
		return nil
	}))
	_ = store.PutProject(domain.Project{
		ID: "proj-p", Key: "EXP", Name: "导出项目", OwnerID: alice.ID, DefaultRepositoryID: "repo-p",
		Members: []domain.ProjectMember{
			{UserID: bobReader.ID, Role: "viewer"},
			{UserID: carolWriter.ID, Role: "writer"},
		},
	})

	containsID := func(raw any, target string) bool {
		arr, _ := raw.([]any)
		for _, el := range arr {
			if m, _ := el.(map[string]any); m != nil && m["id"] == target {
				return true
			}
		}
		return false
	}

	// 1. Create active rule + expired rule + replacement rule.
	ruleOld := call(ckAlice, http.MethodPost, "/api/webuddy/kb/shared", map[string]any{
		"title": "旧规范：仅已核验导出", "content": "仅已核验的记录可以导出", "sourceType": "experience", "sourceProjectId": "proj-p",
	}, 200)["item"].(map[string]any)["id"].(string)
	ruleExpired := call(ckAlice, http.MethodPost, "/api/webuddy/kb/shared", map[string]any{
		"title": "已过期规则", "content": "旧窗口限时要求", "sourceType": "experience", "sourceProjectId": "proj-p",
		"expiresAt": time.Now().UTC().Add(-2 * time.Hour).Format(time.RFC3339),
	}, 200)["item"].(map[string]any)["id"].(string)
	ruleReplacement := call(ckAlice, http.MethodPost, "/api/webuddy/kb/shared", map[string]any{
		"title": "新规范：全量含状态列", "content": "导出全部记录并带 verificationStatus 列", "sourceType": "experience", "sourceProjectId": "proj-p",
	}, 200)["item"].(map[string]any)["id"].(string)

	// Revoke old rule.
	call(ckAlice, http.MethodPost, "/api/webuddy/kb/shared/"+ruleOld+"/revoke", map[string]any{"reason": "replaced"}, 200)

	// 2. Default shared & project-knowledge MUST exclude both revoked and expired rules, keeping replacement.
	for _, ep := range []string{"/api/webuddy/kb/shared?projectId=proj-p", "/api/webuddy/kb/project-knowledge?projectId=proj-p"} {
		res := call(ckCarol, http.MethodGet, ep, nil, 200)
		if containsID(res["items"], ruleOld) || containsID(res["items"], ruleExpired) {
			t.Fatalf("%s leaked revoked or expired rule: %+v", ep, res["items"])
		}
		if !containsID(res["items"], ruleReplacement) {
			t.Fatalf("%s missing active replacement rule", ep)
		}
	}

	// 3. History query with includeInactive=1 works for writer/owner, NOT for read-only reader.
	histWriter := call(ckCarol, http.MethodGet, "/api/webuddy/kb/project-knowledge?projectId=proj-p&includeInactive=1", nil, 200)
	if !containsID(histWriter["items"], ruleOld) || !containsID(histWriter["items"], ruleExpired) {
		t.Fatalf("expected includeInactive=1 for writer to return revoked+expired history")
	}
	histReader := call(ckReader, http.MethodGet, "/api/webuddy/kb/project-knowledge?projectId=proj-p&includeInactive=1", nil, 200)
	if containsID(histReader["items"], ruleOld) || containsID(histReader["items"], ruleExpired) {
		t.Fatalf("read-only reader must not bypass includeInactive permission gate")
	}

	// 4. Re-authorize revoked rule via confirm -> becomes effective again in both shared and project-knowledge.
	call(ckAlice, http.MethodPost, "/api/webuddy/kb/shared/"+ruleOld+"/confirm", map[string]any{}, 200)
	for _, ep := range []string{"/api/webuddy/kb/shared?projectId=proj-p", "/api/webuddy/kb/project-knowledge?projectId=proj-p"} {
		res := call(ckCarol, http.MethodGet, ep, nil, 200)
		if !containsID(res["items"], ruleOld) {
			t.Fatalf("%s missing re-authorized rule after confirm", ep)
		}
	}
}
