package httpapi

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"agentflow/internal/domain"
	"agentflow/internal/engine"
	"agentflow/internal/notification"
	"agentflow/internal/repo"
	"agentflow/internal/runtime"
	"agentflow/internal/tracker"
)

func TestCollabRetestAf20b287RestartDispatchClearsCancelledLinkedIssue(t *testing.T) {
	t.Setenv("AGENTFLOW_AUTH_REQUIRED", "1")
	t.Setenv("AGENTFLOW_SESSION_SECRET", "retest-af20b287-p2-secret")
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

	reg := func(login, name string) (domain.User, *http.Cookie) {
		b, _ := json.Marshal(map[string]any{"login": login, "password": "test-password-12345", "name": name})
		req := httptest.NewRequest(http.MethodPost, "http://example.com/api/auth/register", bytes.NewReader(b))
		req.RemoteAddr = "10.99.0.1:12345"
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", "http://example.com")
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, req)
		if w.Code != 200 {
			t.Fatalf("register: %d %s", w.Code, w.Body.String())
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
		t.Fatal("missing cookie")
		return out.User, nil
	}

	call := func(ck *http.Cookie, method, p string, payload any, want int) map[string]any {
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
		req.AddCookie(ck)
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, req)
		if w.Code != want {
			t.Fatalf("%s %s: got %d want %d body=%s", method, p, w.Code, want, w.Body.String())
		}
		var out map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		return out
	}

	alice, ckAlice := reg("alice-af20", "甲")
	tid := defaultTenantStore.activeTenantForUser(alice.ID, true)
	_ = defaultTenantStore.upsertMember(tid, alice.ID, "owner")
	defaultTenantStore.mu.Lock()
	defaultTenantStore.state.UserActiveTenant[alice.ID] = tid
	defaultTenantStore.mu.Unlock()
	_ = store.PutProject(domain.Project{ID: "proj-p", Key: "EXP", Name: "导出项目", OwnerID: alice.ID, DefaultRepositoryID: "repo-p"})
	call(ckAlice, http.MethodPost, "/api/collab/devices/heartbeat", map[string]any{"deviceId": "dev_a", "name": "设备 A", "tools": []string{"codex"}}, 200)

	top := call(ckAlice, http.MethodPost, "/api/collab/topics", map[string]any{
		"title": "P2 重启清理 cancelled 状态", "projectId": "proj-p", "docMarkdown": "导出 result.csv",
	}, 201)
	id := top["id"].(string)

	call(ckAlice, http.MethodPost, "/api/collab/topics/"+id+"/dispatch", map[string]any{
		"requestId": "req-1", "tool": "codex", "deviceId": "dev_a",
	}, 201)
	call(ckAlice, http.MethodPost, "/api/collab/topics/"+id+"/loop-events", map[string]any{
		"eventId": "ev-c1", "kind": "status", "deviceId": "dev_a", "runId": "run-1", "round": 1, "tool": "codex", "status": "cancelled", "reason": "user_cancelled",
	}, 200)

	detCancelled := call(ckAlice, http.MethodGet, "/api/collab/topics/"+id, nil, 200)
	if li := detCancelled["linkedIssue"].(map[string]any); li["status"] != "cancelled" {
		t.Fatalf("expected linkedIssue cancelled before restart, got %+v", li)
	}

	restarted := call(ckAlice, http.MethodPost, "/api/collab/topics/"+id+"/dispatch", map[string]any{
		"requestId": "req-2", "tool": "codex", "deviceId": "dev_a", "expectedRound": 1,
	}, 201)
	li2, ok := restarted["linkedIssue"].(map[string]any)
	if !ok || li2["status"] != "in_progress" {
		t.Fatalf("expected dispatch 201 linkedIssue.status=in_progress immediately after restart, got %+v", restarted["linkedIssue"])
	}
}
