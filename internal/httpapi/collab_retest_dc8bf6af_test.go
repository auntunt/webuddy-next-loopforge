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
	"agentflow/internal/repo"
	"agentflow/internal/runtime"
	"agentflow/internal/tracker"
)

func TestCollabRetestDc8bf6afRegressions(t *testing.T) {
	t.Setenv("AGENTFLOW_AUTH_REQUIRED", "1")
	t.Setenv("AGENTFLOW_SESSION_SECRET", "retest-dc8bf6af-unit-secret")
	t.Setenv("WEBUDDY_SIGNUP_ENABLED", "1")
	t.Setenv("WEBUDDY_DATA_DIR", t.TempDir())
	t.Setenv("WEBUDDY_TEAM_KB_DIR", t.TempDir())
	t.Setenv("AGENTFLOW_MCP_V2_STORE", filepath.Join(t.TempDir(), "mcp_v2.json"))
	t.Setenv("WEBUDDY_COMPANION_HOME", t.TempDir())

	origTenant := defaultTenantStore
	defaultTenantStore = &tenantStore{path: filepath.Join(t.TempDir(), "tenants.json")}
	t.Cleanup(func() { defaultTenantStore = origTenant })

	store, err := repo.OpenTest()
	if err != nil {
		t.Fatalf("OpenTest: %v", err)
	}
	t.Cleanup(func() { store.Close() })

	srv := New(store, engine.New(store, runtime.NewManager(filepath.Join(t.TempDir(), "ws"))), tracker.NewService(), "", "")

	regBody, _ := json.Marshal(map[string]any{"login": "alice-dc8", "password": "test-password-12345", "name": "甲"})
	regReq := httptest.NewRequest(http.MethodPost, "http://example.com/api/auth/register", bytes.NewReader(regBody))
	regReq.RemoteAddr = "10.99.0.1:12345"
	regReq.Header.Set("Content-Type", "application/json")
	regReq.Header.Set("Origin", "http://example.com")
	regW := httptest.NewRecorder()
	srv.ServeHTTP(regW, regReq)
	if regW.Code != 200 {
		t.Fatalf("register: %d %s", regW.Code, regW.Body.String())
	}
	var regOut struct {
		User domain.User `json:"user"`
	}
	_ = json.Unmarshal(regW.Body.Bytes(), &regOut)
	var ck *http.Cookie
	for _, c := range regW.Result().Cookies() {
		if c.Name == authCookieName {
			ck = c
		}
	}
	if ck == nil {
		t.Fatal("missing auth cookie")
	}
	tid := defaultTenantStore.activeTenantForUser(regOut.User.ID, true)
	_ = defaultTenantStore.upsertMember(tid, regOut.User.ID, "owner")
	defaultTenantStore.mu.Lock()
	defaultTenantStore.state.UserActiveTenant[regOut.User.ID] = tid
	defaultTenantStore.mu.Unlock()
	if err := store.PutProject(domain.Project{ID: "proj-p", Key: "EXP", Name: "导出", OwnerID: regOut.User.ID}); err != nil {
		t.Fatalf("PutProject: %v", err)
	}

	callRaw := func(method, p string, payload any) (int, []byte) {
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
		return w.Code, w.Body.Bytes()
	}

	assertExplicitEmpty := func(label string, obj map[string]any) {
		t.Helper()
		for _, k := range []string{"acceptanceCriteria", "verifyCmd", "metricsJson"} {
			v, exists := obj[k]
			if !exists {
				t.Fatalf("%s: expected explicit key %q in full snapshot, got keys=%v", label, k, obj)
			}
			if s, ok := v.(string); !ok || s != "" {
				t.Fatalf("%s: expected %q==\"\", got %#v", label, k, v)
			}
		}
	}

	t.Run("P0_ClearedEditableFieldsExplicitlySerializedAndPartialPatchPreserved", func(t *testing.T) {
		code, raw := callRaw(http.MethodPost, "/api/collab/topics", map[string]any{
			"title":              "订单月表",
			"projectId":          "proj-p",
			"docMarkdown":        "请导出 result.csv。",
			"acceptanceCriteria": "仅已核验",
			"verifyCmd":          "test -s result.csv",
			"metricsJson":        `{"rows":3}`,
		})
		if code != 201 {
			t.Fatalf("create: %d %s", code, raw)
		}
		var created map[string]any
		_ = json.Unmarshal(raw, &created)
		id := created["id"].(string)

		// Partial PUT omitting clearable fields must keep their existing values.
		code, raw = callRaw(http.MethodPut, "/api/collab/topics/"+id, map[string]any{
			"docMarkdown":            "请导出 result.csv。保留表头。",
			"expectedContextVersion": 1,
		})
		if code != 200 {
			t.Fatalf("partial put: %d %s", code, raw)
		}
		var kept map[string]any
		_ = json.Unmarshal(raw, &kept)
		if kept["acceptanceCriteria"] != "仅已核验" || kept["verifyCmd"] != "test -s result.csv" || kept["metricsJson"] != `{"rows":3}` {
			t.Fatalf("partial put clobbered omitted fields: %v", kept)
		}

		// Explicit empty strings clear the fields AND responses include explicit "" keys.
		code, raw = callRaw(http.MethodPut, "/api/collab/topics/"+id, map[string]any{
			"acceptanceCriteria":     "",
			"verifyCmd":              "",
			"metricsJson":            "",
			"expectedContextVersion": 2,
		})
		if code != 200 {
			t.Fatalf("clear put: %d %s", code, raw)
		}
		var cleared map[string]any
		_ = json.Unmarshal(raw, &cleared)
		assertExplicitEmpty("PUT response", cleared)

		// GET detail returns explicit "" keys.
		code, raw = callRaw(http.MethodGet, "/api/collab/topics/"+id, nil)
		if code != 200 {
			t.Fatalf("get detail: %d %s", code, raw)
		}
		var det map[string]any
		_ = json.Unmarshal(raw, &det)
		assertExplicitEmpty("GET detail.topic", det["topic"].(map[string]any))

		// GET list returns explicit "" keys.
		code, raw = callRaw(http.MethodGet, "/api/collab/topics?projectId=proj-p", nil)
		if code != 200 {
			t.Fatalf("get list: %d %s", code, raw)
		}
		var list []map[string]any
		_ = json.Unmarshal(raw, &list)
		if len(list) == 0 {
			t.Fatal("expected non-empty topic list")
		}
		assertExplicitEmpty("GET list[0]", list[0])

		// 409 conflict current snapshot returns explicit "" keys.
		code, raw = callRaw(http.MethodPut, "/api/collab/topics/"+id, map[string]any{
			"docMarkdown":            "过期提交",
			"expectedContextVersion": 1,
		})
		if code != 409 {
			t.Fatalf("expected 409, got %d %s", code, raw)
		}
		var conf map[string]any
		_ = json.Unmarshal(raw, &conf)
		assertExplicitEmpty("409 current", conf["current"].(map[string]any))
	})
}
