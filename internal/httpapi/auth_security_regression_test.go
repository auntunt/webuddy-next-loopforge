package httpapi

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"agentflow/internal/domain"
	"agentflow/internal/engine"
	"agentflow/internal/repo"
	"agentflow/internal/runtime"
	"agentflow/internal/tracker"
)

func setupSecurityRegressionServer(t *testing.T) (*repo.Store, http.Handler) {
	t.Helper()
	t.Setenv("AGENTFLOW_AUTH_REQUIRED", "1")
	t.Setenv("AGENTFLOW_SESSION_SECRET", "security-regression-secret")
	t.Setenv("WEBUDDY_SIGNUP_ENABLED", "1")

	origGov := defaultGovStore
	defaultGovStore = &governanceStore{
		baseDir: t.TempDir(),
		users:   make(map[int64]UserRBACRecord),
		loaded:  true,
		policy: PlatformPolicy{
			AllowLooseProjects: true,
			AllowArchiveUpload: true,
			DefaultUserRole:    "member",
		},
	}
	t.Cleanup(func() { defaultGovStore = origGov })

	origTenant := defaultTenantStore
	defaultTenantStore = &tenantStore{path: filepath.Join(t.TempDir(), "tenants.json")}
	t.Cleanup(func() { defaultTenantStore = origTenant })

	store, err := repo.OpenTest()
	if err != nil {
		t.Fatalf("OpenTest: %v", err)
	}
	t.Cleanup(func() { store.Close() })

	srv := New(store, engine.New(store, runtime.NewManager(t.TempDir())), tracker.NewService(), "", "")
	return store, srv
}

func regSecurityUser(t *testing.T, srv http.Handler, store *repo.Store, login, name string) (*http.Cookie, int64) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "http://example.com/api/auth/register",
		strings.NewReader(`{"login":"`+login+`","password":"Password123!","name":"`+name+`"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "http://example.com")
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK && rec.Code != http.StatusCreated {
		t.Fatalf("register %s failed: %d %s", login, rec.Code, rec.Body.String())
	}
	var ck *http.Cookie
	for _, c := range rec.Result().Cookies() {
		if c.Name == authCookieName && c.Value != "" {
			ck = c
		}
	}
	if ck == nil {
		t.Fatalf("register %s returned no auth cookie", login)
	}
	u, ok := store.UserByLoginName(login)
	if !ok {
		t.Fatalf("registered user %s not found in store", login)
	}
	return ck, u.ID
}

func TestLogoutRevokesSessionCookieReplay(t *testing.T) {
	store, srv := setupSecurityRegressionServer(t)
	ck, _ := regSecurityUser(t, srv, store, "eve", "Eve")

	// Before logout: authenticated requests succeed.
	reqBefore := httptest.NewRequest(http.MethodGet, "http://example.com/api/projects", nil)
	reqBefore.AddCookie(ck)
	recBefore := httptest.NewRecorder()
	srv.ServeHTTP(recBefore, reqBefore)
	if recBefore.Code != http.StatusOK {
		t.Fatalf("expected 200 before logout, got %d", recBefore.Code)
	}

	// Logout revokes the cookie server-side.
	reqOut := httptest.NewRequest(http.MethodPost, "http://example.com/api/auth/logout", nil)
	reqOut.Header.Set("Origin", "http://example.com")
	reqOut.AddCookie(ck)
	recOut := httptest.NewRecorder()
	srv.ServeHTTP(recOut, reqOut)
	if recOut.Code != http.StatusOK {
		t.Fatalf("expected 200 on logout, got %d", recOut.Code)
	}

	// Replaying the pre-logout cookie against protected APIs must return 401.
	reqReplay := httptest.NewRequest(http.MethodGet, "http://example.com/api/projects", nil)
	reqReplay.AddCookie(ck)
	recReplay := httptest.NewRecorder()
	srv.ServeHTTP(recReplay, reqReplay)
	if recReplay.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 when replaying logged-out cookie, got %d %s", recReplay.Code, recReplay.Body.String())
	}

	// Replaying against /api/auth/current must fall back to guest and must not re-sign a valid session.
	reqCur := httptest.NewRequest(http.MethodGet, "http://example.com/api/auth/current", nil)
	reqCur.AddCookie(ck)
	recCur := httptest.NewRecorder()
	srv.ServeHTTP(recCur, reqCur)
	var curBody struct {
		User struct {
			IsGuest   bool   `json:"isGuest"`
			LoginName string `json:"loginName"`
		} `json:"user"`
	}
	_ = json.Unmarshal(recCur.Body.Bytes(), &curBody)
	if !curBody.User.IsGuest {
		t.Fatalf("expected guest fallback on /api/auth/current with revoked cookie, got %+v", curBody.User)
	}

	// Logging in again issues a fresh non-revoked cookie that works.
	reqLogin := httptest.NewRequest(http.MethodPost, "http://example.com/api/auth/password",
		strings.NewReader(`{"login":"eve","password":"Password123!"}`))
	reqLogin.Header.Set("Content-Type", "application/json")
	reqLogin.Header.Set("Origin", "http://example.com")
	recLogin := httptest.NewRecorder()
	srv.ServeHTTP(recLogin, reqLogin)
	if recLogin.Code != http.StatusOK {
		t.Fatalf("expected re-login to succeed, got %d %s", recLogin.Code, recLogin.Body.String())
	}
	var newCk *http.Cookie
	for _, c := range recLogin.Result().Cookies() {
		if c.Name == authCookieName && c.Value != "" {
			newCk = c
		}
	}
	if newCk == nil {
		t.Fatalf("expected new auth cookie on re-login")
	}
	reqAfter := httptest.NewRequest(http.MethodGet, "http://example.com/api/projects", nil)
	reqAfter.AddCookie(newCk)
	recAfter := httptest.NewRecorder()
	srv.ServeHTTP(recAfter, reqAfter)
	if recAfter.Code != http.StatusOK {
		t.Fatalf("expected 200 with fresh re-login cookie, got %d", recAfter.Code)
	}
}

func TestDisabledUserImmediatelyInvalidatesCookieTokenAndLogin(t *testing.T) {
	store, srv := setupSecurityRegressionServer(t)
	ckAdmin, _ := regSecurityUser(t, srv, store, "admin", "Admin")
	ckFrank, frankID := regSecurityUser(t, srv, store, "frank", "Frank")

	// Issue a personal API token for frank before disabling.
	reqTok := httptest.NewRequest(http.MethodPost, "http://example.com/api/auth/tokens",
		strings.NewReader(`{"name":"frank-cli"}`))
	reqTok.Header.Set("Content-Type", "application/json")
	reqTok.Header.Set("Origin", "http://example.com")
	reqTok.AddCookie(ckFrank)
	recTok := httptest.NewRecorder()
	srv.ServeHTTP(recTok, reqTok)
	if recTok.Code != http.StatusOK && recTok.Code != http.StatusCreated {
		t.Fatalf("create token failed: %d %s", recTok.Code, recTok.Body.String())
	}
	var tokResp struct {
		Token string `json:"token"`
	}
	_ = json.Unmarshal(recTok.Body.Bytes(), &tokResp)
	if tokResp.Token == "" {
		t.Fatalf("expected non-empty api token")
	}

	// Admin disables frank via platform RBAC endpoint.
	reqDisable := httptest.NewRequest(http.MethodPut, "http://example.com/api/platform/rbac/users/"+strconv.FormatInt(frankID, 10),
		strings.NewReader(`{"disabled":true}`))
	reqDisable.Header.Set("Content-Type", "application/json")
	reqDisable.Header.Set("Origin", "http://example.com")
	reqDisable.AddCookie(ckAdmin)
	recDisable := httptest.NewRecorder()
	srv.ServeHTTP(recDisable, reqDisable)
	if recDisable.Code != http.StatusOK {
		t.Fatalf("disable frank failed: %d %s", recDisable.Code, recDisable.Body.String())
	}

	// 1. Existing Cookie must immediately fail with 401.
	reqCookie := httptest.NewRequest(http.MethodGet, "http://example.com/api/projects", nil)
	reqCookie.AddCookie(ckFrank)
	recCookie := httptest.NewRecorder()
	srv.ServeHTTP(recCookie, reqCookie)
	if recCookie.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for disabled user cookie on GET /api/projects, got %d", recCookie.Code)
	}

	// 2. Existing Bearer API token must immediately fail with 401.
	reqBearer := httptest.NewRequest(http.MethodGet, "http://example.com/api/projects", nil)
	reqBearer.Header.Set("Authorization", "Bearer "+tokResp.Token)
	recBearer := httptest.NewRecorder()
	srv.ServeHTTP(recBearer, reqBearer)
	if recBearer.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for disabled user bearer token on GET /api/projects, got %d", recBearer.Code)
	}

	// 3. /api/auth/current must return guest and clear cookie.
	reqCur := httptest.NewRequest(http.MethodGet, "http://example.com/api/auth/current", nil)
	reqCur.AddCookie(ckFrank)
	recCur := httptest.NewRecorder()
	srv.ServeHTTP(recCur, reqCur)
	var curBody struct {
		User struct {
			IsGuest bool `json:"isGuest"`
		} `json:"user"`
	}
	_ = json.Unmarshal(recCur.Body.Bytes(), &curBody)
	if !curBody.User.IsGuest {
		t.Fatalf("expected guest on /api/auth/current for disabled user, got %s", recCur.Body.String())
	}

	// 4. Password login must be rejected with 403.
	reqLogin := httptest.NewRequest(http.MethodPost, "http://example.com/api/auth/password",
		strings.NewReader(`{"login":"frank","password":"Password123!"}`))
	reqLogin.Header.Set("Content-Type", "application/json")
	reqLogin.Header.Set("Origin", "http://example.com")
	recLogin := httptest.NewRecorder()
	srv.ServeHTTP(recLogin, reqLogin)
	if recLogin.Code != http.StatusForbidden {
		t.Fatalf("expected 403 when disabled user attempts password login, got %d %s", recLogin.Code, recLogin.Body.String())
	}

	// 5. Re-enabling frank restores password login.
	reqEnable := httptest.NewRequest(http.MethodPut, "http://example.com/api/platform/rbac/users/"+strconv.FormatInt(frankID, 10),
		strings.NewReader(`{"disabled":false}`))
	reqEnable.Header.Set("Content-Type", "application/json")
	reqEnable.Header.Set("Origin", "http://example.com")
	reqEnable.AddCookie(ckAdmin)
	recEnable := httptest.NewRecorder()
	srv.ServeHTTP(recEnable, reqEnable)
	if recEnable.Code != http.StatusOK {
		t.Fatalf("re-enable frank failed: %d", recEnable.Code)
	}
	reqLogin2 := httptest.NewRequest(http.MethodPost, "http://example.com/api/auth/password",
		strings.NewReader(`{"login":"frank","password":"Password123!"}`))
	reqLogin2.Header.Set("Content-Type", "application/json")
	reqLogin2.Header.Set("Origin", "http://example.com")
	recLogin2 := httptest.NewRecorder()
	srv.ServeHTTP(recLogin2, reqLogin2)
	if recLogin2.Code != http.StatusOK {
		t.Fatalf("expected 200 after re-enabling frank, got %d %s", recLogin2.Code, recLogin2.Body.String())
	}
}

func TestIssueStatusRejectsInvalidValues(t *testing.T) {
	store, srv := setupSecurityRegressionServer(t)
	ckAdmin, adminID := regSecurityUser(t, srv, store, "admin", "Admin")
	if err := store.PutProject(domain.Project{ID: "proj-status-check", Key: "STC", Name: "Status Check", OwnerID: adminID}); err != nil {
		t.Fatalf("PutProject: %v", err)
	}

	call := func(method string, payload map[string]any) *httptest.ResponseRecorder {
		raw, _ := json.Marshal(payload)
		req := httptest.NewRequest(method, "http://example.com/api/issues", bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", "http://example.com")
		req.AddCookie(ckAdmin)
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		return rec
	}

	// Creating with invalid status "open" must fail with 400.
	if rec := call(http.MethodPost, map[string]any{"projectId": "proj-status-check", "title": "Bad status", "status": "open"}); rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on POST /api/issues with status=open, got %d %s", rec.Code, rec.Body.String())
	}

	// Creating with valid status succeeds.
	recCreate := call(http.MethodPost, map[string]any{"projectId": "proj-status-check", "title": "Valid issue", "status": "todo"})
	if recCreate.Code != http.StatusOK {
		t.Fatalf("expected 200 on POST /api/issues with status=todo, got %d %s", recCreate.Code, recCreate.Body.String())
	}
	var created domain.Issue
	_ = json.Unmarshal(recCreate.Body.Bytes(), &created)

	// Updating to invalid status "open" must fail with 400 and leave DB unchanged.
	if rec := call(http.MethodPut, map[string]any{"id": created.ID, "projectId": "proj-status-check", "title": "Valid issue", "status": "open"}); rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on PUT /api/issues with status=open, got %d %s", rec.Code, rec.Body.String())
	}
	stored, ok := store.Issue(created.ID)
	if !ok || stored.Status != "todo" {
		t.Fatalf("expected stored status to remain todo, got %q (ok=%v)", stored.Status, ok)
	}

	// Updating to valid status "in_progress" succeeds.
	if rec := call(http.MethodPut, map[string]any{"id": created.ID, "projectId": "proj-status-check", "title": "Valid issue", "status": "in_progress"}); rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on PUT /api/issues with status=in_progress, got %d %s", rec.Code, rec.Body.String())
	}
}
