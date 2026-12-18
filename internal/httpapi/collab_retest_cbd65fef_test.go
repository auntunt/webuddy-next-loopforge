package httpapi

import (
	"bytes"
	"encoding/json"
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

func TestCollabRetestCbd65fefP1ADeviceOwnershipAndDraftTopic(t *testing.T) {
	t.Setenv("AGENTFLOW_AUTH_REQUIRED", "1")
	t.Setenv("AGENTFLOW_SESSION_SECRET", "retest-cbd65fef-p1a-secret")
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
		t.Fatalf("missing session cookie")
		return domain.User{}, nil
	}

	adminUser, ckAdmin := reg("alice_p1a", "甲")
	bobUser, ckBob := reg("bob_p1a", "乙")
	carolUser, ckCarol := reg("carol_p1a", "丙")

	_ = ckAdmin
	if err := store.PutProject(domain.Project{
		ID:      "proj-p",
		Key:     "EXP",
		Name:    "项目 P",
		OwnerID: adminUser.ID,
		Members: []domain.ProjectMember{
			{UserID: adminUser.ID, Role: "maintainer"},
			{UserID: bobUser.ID, Role: "developer"},
			{UserID: carolUser.ID, Role: "developer"},
		},
	}); err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC()
	for _, dev := range []domain.CollabDevice{
		{ID: "dev_carol", OwnerUserID: carolUser.ID, OwnerName: "丙", Name: "设备 C", OS: "darwin", Arch: "arm64", Tools: []string{"codex"}, Status: "online", LastSeenAt: now},
		{ID: "dev_unknown", OwnerUserID: 0, OwnerName: "", Name: "未归属设备", OS: "linux", Arch: "amd64", Tools: []string{"claude"}, Status: "online", LastSeenAt: now},
	} {
		if _, err := store.UpsertCollabDevice(dev); err != nil {
			t.Fatal(err)
		}
	}

	getDevices := func(ck *http.Cookie) map[string]any {
		req := httptest.NewRequest(http.MethodGet, "http://example.com/api/collab/devices", nil)
		req.AddCookie(ck)
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, req)
		if w.Code != 200 {
			t.Fatalf("GET /api/collab/devices: %d %s", w.Code, w.Body.String())
		}
		var out map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}

	// Bob (non-admin, no personal device): ownedByMe must be false for BOTH dev_carol and dev_unknown.
	bobDevs := getDevices(ckBob)
	if int(bobDevs["ownOnlineCount"].(float64)) != 0 {
		t.Fatalf("expected Bob ownOnlineCount=0, got %v", bobDevs["ownOnlineCount"])
	}
	for _, raw := range bobDevs["devices"].([]any) {
		row := raw.(map[string]any)
		if row["role"] == "companion" && row["ownedByMe"] == true {
			t.Fatalf("expected Bob ownedByMe=false for device %v", row["id"])
		}
	}

	// Carol: ownedByMe must be true ONLY for dev_carol, NEVER for dev_unknown (OwnerUserID==0).
	carolDevs := getDevices(ckCarol)
	if int(carolDevs["ownOnlineCount"].(float64)) != 1 {
		t.Fatalf("expected Carol ownOnlineCount=1, got %v", carolDevs["ownOnlineCount"])
	}
	for _, raw := range carolDevs["devices"].([]any) {
		row := raw.(map[string]any)
		switch row["id"] {
		case "dev_carol":
			if row["ownedByMe"] != true || row["canDispatch"] != true {
				t.Fatalf("expected dev_carol ownedByMe=true & canDispatch=true for Carol, got %+v", row)
			}
		case "dev_unknown":
			if row["ownedByMe"] == true {
				t.Fatalf("unknown-owner device must NOT be marked ownedByMe=true, got %+v", row)
			}
		}
	}

	// POST /api/collab/topics with initial docMarkdown preserves carried home draft on creation.
	body, _ := json.Marshal(map[string]any{
		"title":       "本周订单导出",
		"projectId":   "proj-p",
		"docMarkdown": "请按团队规则导出本周订单，保留表头。",
	})
	req := httptest.NewRequest(http.MethodPost, "http://example.com/api/collab/topics", bytes.NewReader(body))
	req.AddCookie(ckBob)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "http://example.com")
	w := httptest.NewRecorder()
	srv.ServeHTTP(w, req)
	if w.Code != 201 {
		t.Fatalf("POST /api/collab/topics: %d %s", w.Code, w.Body.String())
	}
	var created domain.CollabTopic
	if err := json.Unmarshal(w.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	if created.DocMarkdown != "请按团队规则导出本周订单，保留表头。" {
		t.Fatalf("expected initial docMarkdown preserved, got %q", created.DocMarkdown)
	}
}
