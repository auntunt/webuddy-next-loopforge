package httpapi

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agentflow/internal/auth"
	"agentflow/internal/domain"
	"agentflow/internal/engine"
	"agentflow/internal/repo"
	"agentflow/internal/runtime"
	"agentflow/internal/tracker"
)

func TestCrossTenantDuplicateProjectIDConflictPreservesOwnerAndDoesNotLeak(t *testing.T) {
	t.Setenv("AGENTFLOW_AUTH_REQUIRED", "1")
	t.Setenv("AGENTFLOW_SESSION_SECRET", "cross-tenant-proj-conflict-secret")
	t.Setenv("AGENTFLOW_PLATFORM_ADMINS", "admin_user")

	tmp := t.TempDir()
	origTenantStore := defaultTenantStore
	defaultTenantStore = &tenantStore{path: filepath.Join(tmp, "tenants.json")}
	t.Cleanup(func() { defaultTenantStore = origTenantStore })

	s, err := repo.OpenTest()
	if err != nil {
		t.Fatalf("open test store: %v", err)
	}
	BindADEPlatformStateRepo(s)
	t.Cleanup(func() { s.Close() })
	if err := s.PutUser(domain.User{LoginName: "admin_user", ChineseName: "平台管理员"}); err != nil {
		t.Fatalf("put admin_user: %v", err)
	}
	if err := s.PutUser(domain.User{LoginName: "feishu_owner", ChineseName: "个人空间成员"}); err != nil {
		t.Fatalf("put feishu_owner: %v", err)
	}
	if err := s.PutUser(domain.User{LoginName: "default_member", ChineseName: "默认空间成员"}); err != nil {
		t.Fatalf("put default_member: %v", err)
	}
	adminUser, _ := s.UserByLoginName("admin_user")
	feishuUser, _ := s.UserByLoginName("feishu_owner")
	memberUser, _ := s.UserByLoginName("default_member")

	// Seed tenants: admin_user & default_member in default; feishu_owner in personal tenant.
	defaultTenantStore.ensureUserInDefaultTenant(adminUser.ID, true)
	defaultTenantStore.ensureUserInDefaultTenant(memberUser.ID, false)
	personalTID := defaultTenantStore.ensurePersonalTenantForUser(feishuUser.ID, feishuUser.LoginName)

	// Seed an existing project inside feishu_owner's personal tenant (active) and another archived one.
	secretName := "机密个人项目名称_DO_NOT_LEAK"
	archivedSecretName := "已归档机密项目_DO_NOT_LEAK"
	if err := s.PutProject(domain.Project{
		ID:      "wexam-sim-20261224",
		Key:     "WEXAM",
		Name:    secretName,
		OwnerID: feishuUser.ID,
		Members: []domain.ProjectMember{{UserID: feishuUser.ID, Role: "member"}},
	}); err != nil {
		t.Fatalf("put personal project: %v", err)
	}
	_ = defaultTenantStore.bindProjectTenant("wexam-sim-20261224", personalTID)

	now := time.Now().UTC()
	if err := s.PutProject(domain.Project{
		ID:         "wexam-archived-secret",
		Key:        "WARCH",
		Name:       archivedSecretName,
		OwnerID:    feishuUser.ID,
		ArchivedAt: &now,
		ArchivedBy: feishuUser.ID,
	}); err != nil {
		t.Fatalf("put archived personal project: %v", err)
	}
	_ = defaultTenantStore.bindProjectTenant("wexam-archived-secret", personalTID)

	// Seed a same-tenant project inside default owned by admin_user.
	if err := s.PutProject(domain.Project{
		ID:      "default-team-proj",
		Key:     "DTP",
		Name:    "默认空间项目",
		OwnerID: adminUser.ID,
	}); err != nil {
		t.Fatalf("put default project: %v", err)
	}
	_ = defaultTenantStore.bindProjectTenant("default-team-proj", DefaultTenantID)

	eng := engine.New(s, runtime.NewManager(filepath.Join(tmp, "ws")))
	srv := New(s, eng, tracker.NewService(), "", "")
	authClient := auth.NewClient(auth.Config{SessionSecret: "cross-tenant-proj-conflict-secret"})
	cookieFor := func(u domain.User) *http.Cookie {
		tok, signErr := authClient.SignUser(&auth.User{
			ID:          u.ID,
			LoginName:   u.LoginName,
			ChineseName: u.ChineseName,
			AuthTime:    time.Now().UTC(),
		})
		if signErr != nil {
			t.Fatalf("sign user %s: %v", u.LoginName, signErr)
		}
		return &http.Cookie{Name: authCookieName, Value: tok}
	}
	adminCk := cookieFor(adminUser)
	feishuCk := cookieFor(feishuUser)
	memberCk := cookieFor(memberUser)

	doReq := func(method, path string, body any, ck *http.Cookie) *httptest.ResponseRecorder {
		var buf bytes.Buffer
		if body != nil {
			_ = json.NewEncoder(&buf).Encode(body)
		}
		req := httptest.NewRequest(method, path, &buf)
		req.Header.Set("Content-Type", "application/json")
		if ck != nil {
			req.AddCookie(ck)
		}
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		return rec
	}

	assertNoCrossTenantLeak := func(t *testing.T, body string) {
		t.Helper()
		for _, forbidden := range []string{personalTID, feishuUser.LoginName, feishuUser.ChineseName, secretName, archivedSecretName, "已删除"} {
			if strings.Contains(body, forbidden) {
				t.Fatalf("response leaked cross-tenant detail %q: %s", forbidden, body)
			}
		}
	}

	// 1. Platform admin in default space attempting POST /api/projects with duplicate ID in personal tenant MUST be rejected with 409,
	//    without leaking personal tenant details and without mutating existing OwnerID/Name/Members/Tenant.
	for _, method := range []string{http.MethodPost, http.MethodPut} {
		rec := doReq(method, "/api/projects", map[string]any{
			"id":      "wexam-sim-20261224",
			"name":    "默认空间新建同名项目",
			"ownerId": adminUser.ID,
		}, adminCk)
		if rec.Code != http.StatusConflict {
			t.Fatalf("admin cross-tenant %s duplicate ID: got %d want 409: %s", method, rec.Code, rec.Body.String())
		}
		assertNoCrossTenantLeak(t, rec.Body.String())
		got, ok := s.Project("wexam-sim-20261224")
		if !ok {
			t.Fatalf("original project disappeared")
		}
		if got.OwnerID != feishuUser.ID || got.Name != secretName || len(got.Members) != 1 || got.Members[0].UserID != feishuUser.ID {
			t.Fatalf("original project mutated on cross-tenant %s: %+v", method, got)
		}
		if tid := defaultTenantStore.projectTenant("wexam-sim-20261224"); tid != personalTID {
			t.Fatalf("original project tenant changed: got %q want %q", tid, personalTID)
		}
	}

	// 2. Regular user in default space hitting active OR archived cross-tenant project ID MUST get 409 with zero leak.
	for _, id := range []string{"wexam-sim-20261224", "wexam-archived-secret"} {
		rec := doReq(http.MethodPost, "/api/projects", map[string]any{
			"id":   id,
			"name": "普通成员同名项目",
		}, memberCk)
		if rec.Code != http.StatusConflict {
			t.Fatalf("member cross-tenant duplicate %s: got %d want 409: %s", id, rec.Code, rec.Body.String())
		}
		assertNoCrossTenantLeak(t, rec.Body.String())
	}

	// 3. Same-tenant existing project behavior preserved:
	//    a) Non-owner regular member in same tenant still receives 403 Forbidden.
	rec := doReq(http.MethodPut, "/api/projects", map[string]any{
		"id":   "default-team-proj",
		"name": "非Owner试图改名",
	}, memberCk)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("same-tenant non-owner PUT: got %d want 403: %s", rec.Code, rec.Body.String())
	}

	//    b) Same-tenant owner/admin can update existing project normally via PUT (and POST).
	rec = doReq(http.MethodPut, "/api/projects", map[string]any{
		"id":   "default-team-proj",
		"name": "默认空间项目-已更新",
	}, adminCk)
	if rec.Code != http.StatusOK {
		t.Fatalf("same-tenant admin PUT: got %d want 200: %s", rec.Code, rec.Body.String())
	}
	if updated, ok := s.Project("default-team-proj"); !ok || updated.Name != "默认空间项目-已更新" || updated.OwnerID != adminUser.ID {
		t.Fatalf("same-tenant update failed: %+v", updated)
	}

	//    c) Owner in personal tenant can still update their own project normally.
	rec = doReq(http.MethodPut, "/api/projects", map[string]any{
		"id":   "wexam-sim-20261224",
		"name": "个人空间项目-自更新",
	}, feishuCk)
	if rec.Code != http.StatusOK {
		t.Fatalf("personal owner PUT own project: got %d want 200: %s", rec.Code, rec.Body.String())
	}
	if updated, ok := s.Project("wexam-sim-20261224"); !ok || updated.Name != "个人空间项目-自更新" || updated.OwnerID != feishuUser.ID {
		t.Fatalf("personal owner update failed: %+v", updated)
	}

	//    d) Brand-new unique ID in default tenant succeeds and binds to default tenant.
	rec = doReq(http.MethodPost, "/api/projects", map[string]any{
		"id":   "wexam-team-20261224",
		"name": "WExam Team Sim",
	}, adminCk)
	if rec.Code != http.StatusOK {
		t.Fatalf("new unique project in default: got %d want 200: %s", rec.Code, rec.Body.String())
	}
	if tid := defaultTenantStore.projectTenant("wexam-team-20261224"); tid != DefaultTenantID {
		t.Fatalf("new project tenant = %q want %q", tid, DefaultTenantID)
	}

	//    e) Platform admin explicitly switching active space to personalTID CAN manage/restore owner there,
	//       and switching back to default restores cross-tenant protection.
	rec = doReq(http.MethodPost, "/api/tenants/switch", map[string]any{"tenantId": personalTID}, adminCk)
	if rec.Code != http.StatusOK {
		t.Fatalf("admin switch to personal tenant: got %d %s", rec.Code, rec.Body.String())
	}
	rec = doReq(http.MethodPut, "/api/projects", map[string]any{
		"id":      "wexam-sim-20261224",
		"name":    "个人空间项目-管理员切空间维护",
		"ownerId": feishuUser.ID,
	}, adminCk)
	if rec.Code != http.StatusOK {
		t.Fatalf("admin PUT after switching to target tenant: got %d want 200: %s", rec.Code, rec.Body.String())
	}
	rec = doReq(http.MethodPost, "/api/tenants/switch", map[string]any{"tenantId": DefaultTenantID}, adminCk)
	if rec.Code != http.StatusOK {
		t.Fatalf("admin switch back to default: got %d %s", rec.Code, rec.Body.String())
	}
	rec = doReq(http.MethodPut, "/api/projects", map[string]any{
		"id":      "wexam-sim-20261224",
		"name":    "切回默认空间后再次越权尝试",
		"ownerId": adminUser.ID,
	}, adminCk)
	if rec.Code != http.StatusConflict {
		t.Fatalf("admin cross-tenant PUT after switch back: got %d want 409: %s", rec.Code, rec.Body.String())
	}
}
