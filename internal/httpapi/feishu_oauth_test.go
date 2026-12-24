package httpapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"agentflow/internal/auth"
	"agentflow/internal/domain"
	"agentflow/internal/engine"
	"agentflow/internal/repo"
	"agentflow/internal/runtime"
	"agentflow/internal/tracker"

	"github.com/gin-gonic/gin"
)

func clearFeishuOAuthEnv(t *testing.T) {
	t.Helper()
	for _, k := range []string{
		"FEISHU_APP_ID", "WEBUDDY_FEISHU_APP_ID", "AGENTFLOW_FEISHU_APP_ID",
		"FEISHU_APP_SECRET", "WEBUDDY_FEISHU_APP_SECRET", "AGENTFLOW_FEISHU_APP_SECRET",
		"FEISHU_BASE_URL", "WEBUDDY_FEISHU_BASE_URL",
		"FEISHU_AUTH_BASE_URL", "WEBUDDY_FEISHU_AUTH_BASE_URL",
		"FEISHU_LOGIN_SCOPE", "WEBUDDY_FEISHU_LOGIN_SCOPE",
		"FEISHU_REDIRECT_URI", "WEBUDDY_FEISHU_REDIRECT_URI",
		"PUBLIC_BASE_URL", "WEBUDDY_PUBLIC_URL",
	} {
		t.Setenv(k, "")
	}
}

func setupFeishuOAuthTestRouter(t *testing.T) (*gin.Engine, *repo.Store) {
	t.Helper()
	clearFeishuOAuthEnv(t)
	t.Setenv("AGENTFLOW_AUTH_REQUIRED", "true")
	t.Setenv("AGENTFLOW_SCHEDULER_ENABLED", "false")
	t.Setenv("AGENTFLOW_SESSION_SECRET", "feishu-oauth-test-secret-key")
	t.Setenv("WEBUDDY_ONBOARDING_STORE", filepath.Join(t.TempDir(), "onboarding.json"))

	origTenantStore := defaultTenantStore
	defaultTenantStore = &tenantStore{path: filepath.Join(t.TempDir(), "tenants.json")}
	t.Cleanup(func() { defaultTenantStore = origTenantStore })

	s, err := repo.OpenTest()
	if err != nil {
		t.Fatalf("OpenTest: %v", err)
	}
	t.Cleanup(s.Close)

	router := New(s, engine.New(s, runtime.NewManager(filepath.Join(t.TempDir(), "workspaces"))), tracker.NewService(), "", "")
	return router, s
}

func TestFeishuOAuthConfigResolutionStatusAndPublicPaths(t *testing.T) {
	router, s := setupFeishuOAuthTestRouter(t)

	// Public whitelist allows all 4 Feishu OAuth endpoints even when auth is required.
	for _, path := range []string{
		"/api/auth/feishu/status",
		"/api/auth/feishu/login",
		"/api/auth/feishu/start",
		"/api/auth/feishu/callback",
	} {
		if protectedAccessPath(path) {
			t.Fatalf("expected %s to be public in protectedAccessPath", path)
		}
	}

	// 1. Disabled by default (no env, no feishu_app bot).
	req := httptest.NewRequest(http.MethodGet, "https://wb.example.com/api/auth/feishu/status", nil)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status disabled: code=%d body=%s", rec.Code, rec.Body.String())
	}
	var st struct {
		Enabled     bool   `json:"enabled"`
		AppID       string `json:"appId"`
		LoginURL    string `json:"loginUrl"`
		RedirectURI string `json:"redirectUri"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &st); err != nil {
		t.Fatal(err)
	}
	if st.Enabled || st.AppID != "" || st.LoginURL != "/api/auth/feishu/login" || st.RedirectURI != "https://wb.example.com/api/auth/feishu/callback" {
		t.Fatalf("unexpected disabled status: %+v", st)
	}

	// Setup endpoint reflects feishuLoginEnabled=false.
	setupRec := httptest.NewRecorder()
	router.ServeHTTP(setupRec, httptest.NewRequest(http.MethodGet, "https://wb.example.com/api/auth/setup", nil))
	if setupRec.Code != http.StatusOK {
		t.Fatalf("setup failed: %d", setupRec.Code)
	}
	var setupBody struct {
		FeishuLoginEnabled bool   `json:"feishuLoginEnabled"`
		FeishuLoginURL     string `json:"feishuLoginUrl"`
	}
	if err := json.Unmarshal(setupRec.Body.Bytes(), &setupBody); err != nil {
		t.Fatal(err)
	}
	if setupBody.FeishuLoginEnabled || setupBody.FeishuLoginURL != "/api/auth/feishu/login" {
		t.Fatalf("unexpected setup response when disabled: %+v", setupBody)
	}

	// Disabled login redirects to /login.html?login_error=... (or /start?login_error=... when next=/start...).
	loginDisabled := httptest.NewRecorder()
	router.ServeHTTP(loginDisabled, httptest.NewRequest(http.MethodGet, "https://wb.example.com/api/auth/feishu/login", nil))
	if loginDisabled.Code != http.StatusFound || !strings.HasPrefix(loginDisabled.Header().Get("Location"), "/login.html?login_error=") {
		t.Fatalf("expected /login.html?login_error= redirect when disabled, got %d loc=%q", loginDisabled.Code, loginDisabled.Header().Get("Location"))
	}
	startDisabled := httptest.NewRecorder()
	router.ServeHTTP(startDisabled, httptest.NewRequest(http.MethodGet, "https://wb.example.com/api/auth/feishu/start?next=/start%3FtopicId%3Dt1", nil))
	if startDisabled.Code != http.StatusFound || !strings.HasPrefix(startDisabled.Header().Get("Location"), "/start?login_error=") {
		t.Fatalf("expected /start?login_error= redirect when disabled with next=/start, got %d loc=%q", startDisabled.Code, startDisabled.Header().Get("Location"))
	}

	// 2. Zero-config fallback: enabled feishu_app notification bot with stored secret.
	botSecret := "super-secret-bot-cred"
	if err := s.SaveNotificationBot(domain.NotificationBot{
		ID:        "bot-feishu-1",
		ProjectID: "platform",
		OwnerID:   1,
		Provider:  domain.BotProviderFeishuApp,
		Name:      "Feishu Workspace Bot",
		BotID:     "cli_bot_fallback_001",
		Enabled:   true,
	}, botSecret); err != nil {
		t.Fatalf("SaveNotificationBot: %v", err)
	}

	rec2 := httptest.NewRecorder()
	router.ServeHTTP(rec2, httptest.NewRequest(http.MethodGet, "https://wb.example.com/api/auth/feishu/status", nil))
	if rec2.Code != http.StatusOK {
		t.Fatalf("status bot fallback: %d %s", rec2.Code, rec2.Body.String())
	}
	if strings.Contains(rec2.Body.String(), botSecret) {
		t.Fatalf("status endpoint leaked bot secret!")
	}
	if err := json.Unmarshal(rec2.Body.Bytes(), &st); err != nil {
		t.Fatal(err)
	}
	if !st.Enabled || st.AppID != "cli_bot_fallback_001" {
		t.Fatalf("expected bot fallback credentials, got %+v", st)
	}

	// Setup endpoint now reflects feishuLoginEnabled=true.
	setupRec2 := httptest.NewRecorder()
	router.ServeHTTP(setupRec2, httptest.NewRequest(http.MethodGet, "https://wb.example.com/api/auth/setup", nil))
	if err := json.Unmarshal(setupRec2.Body.Bytes(), &setupBody); err != nil {
		t.Fatal(err)
	}
	if !setupBody.FeishuLoginEnabled || setupBody.FeishuLoginURL != "/api/auth/feishu/login" {
		t.Fatalf("expected setup feishuLoginEnabled=true, got %+v", setupBody)
	}

	// 3. Env vars override bot fallback, and PUBLIC_BASE_URL / FEISHU_REDIRECT_URI precedence works.
	envSecret := "super-secret-env-cred"
	t.Setenv("WEBUDDY_FEISHU_APP_ID", "cli_env_override_002")
	t.Setenv("WEBUDDY_FEISHU_APP_SECRET", envSecret)
	t.Setenv("WEBUDDY_PUBLIC_URL", "https://public.webuddy.test/")

	rec3 := httptest.NewRecorder()
	router.ServeHTTP(rec3, httptest.NewRequest(http.MethodGet, "http://internal:8080/api/auth/feishu/status", nil))
	if strings.Contains(rec3.Body.String(), envSecret) {
		t.Fatalf("status endpoint leaked env secret!")
	}
	if err := json.Unmarshal(rec3.Body.Bytes(), &st); err != nil {
		t.Fatal(err)
	}
	if !st.Enabled || st.AppID != "cli_env_override_002" || st.RedirectURI != "https://public.webuddy.test/api/auth/feishu/callback" {
		t.Fatalf("unexpected env override status: %+v", st)
	}

	t.Setenv("FEISHU_REDIRECT_URI", "https://custom.callback.test/api/auth/feishu/callback")
	rec4 := httptest.NewRecorder()
	router.ServeHTTP(rec4, httptest.NewRequest(http.MethodGet, "http://internal:8080/api/auth/feishu/status", nil))
	if err := json.Unmarshal(rec4.Body.Bytes(), &st); err != nil {
		t.Fatal(err)
	}
	if st.RedirectURI != "https://custom.callback.test/api/auth/feishu/callback" {
		t.Fatalf("expected FEISHU_REDIRECT_URI override, got %q", st.RedirectURI)
	}
}

func TestFeishuOAuthAuthorizeURLFeishuLarkAndSafeNext(t *testing.T) {
	router, _ := setupFeishuOAuthTestRouter(t)
	t.Setenv("FEISHU_APP_ID", "cli_auth_url_test")
	t.Setenv("FEISHU_APP_SECRET", "sec_auth_url_test")

	// Default Feishu accounts host, no scope parameter by default.
	req := httptest.NewRequest(http.MethodGet, "https://wb.example.com/api/auth/feishu/login?next=/start%3Fauto_pair%3D1", nil)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusFound {
		t.Fatalf("expected 302, got %d", rec.Code)
	}
	loc, err := url.Parse(rec.Header().Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	if loc.Scheme != "https" || loc.Host != "accounts.feishu.cn" || loc.Path != "/open-apis/authen/v1/authorize" {
		t.Fatalf("unexpected Feishu authorize URL: %s", loc.String())
	}
	q := loc.Query()
	if q.Get("client_id") != "cli_auth_url_test" ||
		q.Get("response_type") != "code" ||
		q.Get("redirect_uri") != "https://wb.example.com/api/auth/feishu/callback" ||
		len(q.Get("state")) != 48 ||
		q.Has("scope") {
		t.Fatalf("unexpected Feishu authorize query: %v", q)
	}

	// Lark base URL automatically switches authBase to accounts.larksuite.com; alias /start & scope supported.
	t.Setenv("FEISHU_BASE_URL", "https://open.larksuite.com")
	t.Setenv("FEISHU_LOGIN_SCOPE", "contact:user.email:readonly")
	recLark := httptest.NewRecorder()
	router.ServeHTTP(recLark, httptest.NewRequest(http.MethodGet, "https://wb.example.com/api/auth/feishu/start", nil))
	if recLark.Code != http.StatusFound {
		t.Fatalf("expected 302 for Lark /start, got %d", recLark.Code)
	}
	larkLoc, err := url.Parse(recLark.Header().Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	if larkLoc.Host != "accounts.larksuite.com" || larkLoc.Query().Get("scope") != "contact:user.email:readonly" {
		t.Fatalf("unexpected Lark authorize URL: %s", larkLoc.String())
	}

	// safeFeishuNext validation matrix.
	for in, want := range map[string]string{
		"":                        "/",
		"/":                       "/",
		"/start?auto_pair=1":      "/start?auto_pair=1",
		"/start?topicId=ct_1&a=2": "/start?topicId=ct_1&a=2",
		"/#/topics/t1":            "/#/topics/t1",
		"//evil.com/phish":        "/",
		"/\\evil.com/phish":       "/",
		"https://evil.com/phish":  "/",
		"/api/projects":           "/",
		"/api/":                   "/",
		"/api":                    "/",
		"/login.html":             "/",
		"/login.html?next=/":      "/",
		"/start\r\nSet-Cookie: a": "/",
	} {
		if got := safeFeishuNext(in); got != want {
			t.Errorf("safeFeishuNext(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestFeishuOAuthCallbackNewUserCookieCurrentAndBinding(t *testing.T) {
	router, s := setupFeishuOAuthTestRouter(t)
	if err := s.PutProject(domain.Project{ID: welcomeProjectID, Name: "Welcome"}); err != nil {
		t.Fatalf("PutProject welcome: %v", err)
	}

	var (
		mu             sync.Mutex
		gotTokenBody   map[string]string
		gotUserInfoHdr string
	)
	mockFeishu := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/open-apis/authen/v2/oauth/token":
			var body map[string]string
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			gotTokenBody = body
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token": "u-mock-access-token-1",
				"expires_in":   7200,
			})
		case "/open-apis/authen/v1/user_info":
			mu.Lock()
			gotUserInfoHdr = r.Header.Get("Authorization")
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0,
				"msg":  "ok",
				"data": map[string]any{
					"open_id":          "ou_abc1234567890fedcba",
					"union_id":         "on_union_998877",
					"user_id":          "feishu_uid_42",
					"name":             "张飞书",
					"en_name":          "Feishu Zhang",
					"email":            "personal@example.com",
					"enterprise_email": "Zhang.Feishu@corp.example.com",
					"avatar_url":       "https://s1-imfile.feishucdn.com/static-resource/avatar.png",
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer mockFeishu.Close()

	t.Setenv("FEISHU_APP_ID", "cli_new_user_app")
	t.Setenv("FEISHU_APP_SECRET", "sec_new_user_app")
	t.Setenv("FEISHU_BASE_URL", mockFeishu.URL)

	// 1. Start login with next=/start?auto_pair=1&topicId=ct_9
	startRec := httptest.NewRecorder()
	router.ServeHTTP(startRec, httptest.NewRequest(http.MethodGet, "https://wb.example.com/api/auth/feishu/login?next="+url.QueryEscape("/start?auto_pair=1&topicId=ct_9"), nil))
	if startRec.Code != http.StatusFound {
		t.Fatalf("login start failed: %d", startRec.Code)
	}
	loc, _ := url.Parse(startRec.Header().Get("Location"))
	state := loc.Query().Get("state")
	if state == "" {
		t.Fatal("missing state in authorize redirect")
	}

	// 2. Callback exchanges code, creates user, sets cookie, redirects to preserved next.
	cbReq := httptest.NewRequest(http.MethodGet, "https://wb.example.com/api/auth/feishu/callback?code=code_ok_1&state="+url.QueryEscape(state), nil)
	cbRec := httptest.NewRecorder()
	router.ServeHTTP(cbRec, cbReq)
	if cbRec.Code != http.StatusFound {
		t.Fatalf("callback failed: %d body=%s", cbRec.Code, cbRec.Body.String())
	}
	if gotLoc := cbRec.Header().Get("Location"); gotLoc != "/start?auto_pair=1&topicId=ct_9" {
		t.Fatalf("callback redirect = %q, want /start?auto_pair=1&topicId=ct_9", gotLoc)
	}

	mu.Lock()
	if gotTokenBody["grant_type"] != "authorization_code" ||
		gotTokenBody["client_id"] != "cli_new_user_app" ||
		gotTokenBody["client_secret"] != "sec_new_user_app" ||
		gotTokenBody["code"] != "code_ok_1" ||
		gotTokenBody["redirect_uri"] != "https://wb.example.com/api/auth/feishu/callback" {
		t.Fatalf("unexpected token exchange body: %+v", gotTokenBody)
	}
	if gotUserInfoHdr != "Bearer u-mock-access-token-1" {
		t.Fatalf("unexpected user_info Authorization header: %q", gotUserInfoHdr)
	}
	mu.Unlock()

	var authCookie *http.Cookie
	for _, ck := range cbRec.Result().Cookies() {
		if ck.Name == authCookieName {
			authCookie = ck
		}
	}
	if authCookie == nil || authCookie.Value == "" {
		t.Fatalf("expected %s cookie to be set", authCookieName)
	}

	// Verify DB user, BotUserBinding, welcome project membership, and personal tenant.
	dbUser, ok := s.UserByLoginName("zhang.feishu")
	if !ok || dbUser.ID <= 0 || dbUser.ChineseName != "张飞书" {
		t.Fatalf("unexpected created DB user: ok=%v user=%+v", ok, dbUser)
	}
	binding, err := s.BotUserBinding("cli_new_user_app", "ou_abc1234567890fedcba")
	if err != nil || binding.UserID != dbUser.ID {
		t.Fatalf("expected BotUserBinding -> user %d, got %+v err=%v", dbUser.ID, binding, err)
	}
	welcomeProj, _ := s.Project(welcomeProjectID)
	joinedWelcome := false
	for _, m := range welcomeProj.Members {
		if m.UserID == dbUser.ID {
			joinedWelcome = true
		}
	}
	if !joinedWelcome {
		t.Fatalf("expected new Feishu user to join welcome project, members=%+v", welcomeProj.Members)
	}
	activeTID := defaultTenantStore.activeTenantForUser(dbUser.ID, false)
	if !strings.HasPrefix(activeTID, "tenant-personal-") {
		t.Fatalf("expected personal tenant for non-admin Feishu user, got %q", activeTID)
	}

	// 3. /api/auth/current preserves Feishu IDs and Feishu avatar URL!
	curReq := httptest.NewRequest(http.MethodGet, "https://wb.example.com/api/auth/current", nil)
	curReq.AddCookie(authCookie)
	curRec := httptest.NewRecorder()
	router.ServeHTTP(curRec, curReq)
	if curRec.Code != http.StatusOK {
		t.Fatalf("/api/auth/current failed: %d %s", curRec.Code, curRec.Body.String())
	}
	var curBody struct {
		User auth.User `json:"user"`
	}
	if err := json.Unmarshal(curRec.Body.Bytes(), &curBody); err != nil {
		t.Fatal(err)
	}
	if curBody.User.LoginName != "zhang.feishu" ||
		curBody.User.ChineseName != "张飞书" ||
		curBody.User.FeishuOpenID != "ou_abc1234567890fedcba" ||
		curBody.User.FeishuUnionID != "on_union_998877" ||
		curBody.User.FeishuUserID != "feishu_uid_42" ||
		curBody.User.FeishuEmail != "Zhang.Feishu@corp.example.com" ||
		curBody.User.AvatarURL != "https://s1-imfile.feishucdn.com/static-resource/avatar.png" {
		t.Fatalf("unexpected /api/auth/current user: %+v", curBody.User)
	}

	// 4. /api/onboarding/session exposes feishuOpenId, feishuUnionId, feishuUserId.
	sessReq := httptest.NewRequest(http.MethodGet, "https://wb.example.com/api/onboarding/session", nil)
	sessReq.AddCookie(authCookie)
	sessRec := httptest.NewRecorder()
	router.ServeHTTP(sessRec, sessReq)
	if sessRec.Code != http.StatusOK {
		t.Fatalf("/api/onboarding/session failed: %d %s", sessRec.Code, sessRec.Body.String())
	}
	var sessBody struct {
		OK   bool      `json:"ok"`
		User auth.User `json:"user"`
	}
	if err := json.Unmarshal(sessRec.Body.Bytes(), &sessBody); err != nil {
		t.Fatal(err)
	}
	if !sessBody.OK ||
		sessBody.User.FeishuOpenID != "ou_abc1234567890fedcba" ||
		sessBody.User.FeishuUnionID != "on_union_998877" ||
		sessBody.User.FeishuUserID != "feishu_uid_42" {
		t.Fatalf("unexpected /api/onboarding/session user: %+v", sessBody.User)
	}

	// 5. Replayed state MUST be rejected!
	replayRec := httptest.NewRecorder()
	router.ServeHTTP(replayRec, httptest.NewRequest(http.MethodGet, "https://wb.example.com/api/auth/feishu/callback?code=code_ok_1&state="+url.QueryEscape(state), nil))
	if replayRec.Code != http.StatusFound || !strings.HasPrefix(replayRec.Header().Get("Location"), "/login.html?login_error=") {
		t.Fatalf("expected replayed state to redirect with login_error, got %d loc=%q", replayRec.Code, replayRec.Header().Get("Location"))
	}
}

func TestFeishuOAuthCallbackLinksExistingByEmailAndPreventsHijack(t *testing.T) {
	router, s := setupFeishuOAuthTestRouter(t)

	// Pre-create existing Webuddy user "alice" with fallback ChineseName == LoginName.
	if err := s.PutUser(domain.User{LoginName: "alice", ChineseName: "alice"}); err != nil {
		t.Fatalf("PutUser alice: %v", err)
	}
	alice, _ := s.UserByLoginName("alice")

	var (
		mu       sync.Mutex
		nextUser map[string]any
	)
	mockFeishu := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/open-apis/authen/v2/oauth/token":
			_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "tok_link_test"})
		case "/open-apis/authen/v1/user_info":
			mu.Lock()
			payload := nextUser
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": payload})
		default:
			http.NotFound(w, r)
		}
	}))
	defer mockFeishu.Close()

	t.Setenv("FEISHU_APP_ID", "cli_link_app")
	t.Setenv("FEISHU_APP_SECRET", "sec_link_app")
	t.Setenv("FEISHU_BASE_URL", mockFeishu.URL)

	doLogin := func(userData map[string]any) *httptest.ResponseRecorder {
		mu.Lock()
		nextUser = userData
		mu.Unlock()
		r1 := httptest.NewRecorder()
		router.ServeHTTP(r1, httptest.NewRequest(http.MethodGet, "https://wb.example.com/api/auth/feishu/login", nil))
		loc, _ := url.Parse(r1.Header().Get("Location"))
		st := loc.Query().Get("state")
		r2 := httptest.NewRecorder()
		router.ServeHTTP(r2, httptest.NewRequest(http.MethodGet, "https://wb.example.com/api/auth/feishu/callback?code=c1&state="+url.QueryEscape(st), nil))
		return r2
	}

	// 1. Alice logs in via Feishu with alice@corp.com -> links to existing user alice & updates ChineseName!
	r1 := doLogin(map[string]any{
		"open_id": "ou_alice_real_000111222333",
		"name":    "爱丽丝",
		"email":   "Alice@corp.example.com",
	})
	if r1.Code != http.StatusFound || r1.Header().Get("Location") != "/" {
		t.Fatalf("alice login failed: %d loc=%q", r1.Code, r1.Header().Get("Location"))
	}
	aliceAfter, _ := s.User(alice.ID)
	if aliceAfter.ChineseName != "爱丽丝" {
		t.Fatalf("expected alice ChineseName updated to 爱丽丝, got %q", aliceAfter.ChineseName)
	}
	b1, err := s.BotUserBinding("cli_link_app", "ou_alice_real_000111222333")
	if err != nil || b1.UserID != alice.ID {
		t.Fatalf("expected alice binding -> %d, got %+v err=%v", alice.ID, b1, err)
	}

	// 2. Different Feishu open_id claiming same email local-part "alice@other.com" MUST NOT hijack alice!
	r2 := doLogin(map[string]any{
		"open_id": "ou_other_person_998877665544",
		"name":    "另一个爱丽丝",
		"email":   "alice@other.example.com",
	})
	if r2.Code != http.StatusFound || r2.Header().Get("Location") != "/" {
		t.Fatalf("second alice login failed: %d loc=%q", r2.Code, r2.Header().Get("Location"))
	}
	b2, err := s.BotUserBinding("cli_link_app", "ou_other_person_998877665544")
	if err != nil || b2.UserID == alice.ID || b2.UserID <= 0 {
		t.Fatalf("hijack check failed: second open_id bound to %+v (alice=%d) err=%v", b2, alice.ID, err)
	}
	otherUser, ok := s.User(b2.UserID)
	if !ok || otherUser.LoginName != "feishu_998877665544" || otherUser.ChineseName != "另一个爱丽丝" {
		t.Fatalf("unexpected fallback user: ok=%v user=%+v", ok, otherUser)
	}
	// Original alice binding remains untouched.
	b1Check, err := s.BotUserBinding("cli_link_app", "ou_alice_real_000111222333")
	if err != nil || b1Check.UserID != alice.ID {
		t.Fatalf("alice original binding altered: %+v err=%v", b1Check, err)
	}

	// 3. Collision on fallback login name appends _2 cleanly.
	r3 := doLogin(map[string]any{
		"open_id": "ou_different_prefix_998877665544",
		"en_name": "Collision User",
	})
	if r3.Code != http.StatusFound || r3.Header().Get("Location") != "/" {
		t.Fatalf("collision login failed: %d loc=%q", r3.Code, r3.Header().Get("Location"))
	}
	b3, err := s.BotUserBinding("cli_link_app", "ou_different_prefix_998877665544")
	if err != nil || b3.UserID <= 0 || b3.UserID == b2.UserID {
		t.Fatalf("expected distinct user on fallback collision, got %+v err=%v", b3, err)
	}
	collUser, _ := s.User(b3.UserID)
	if collUser.LoginName != "feishu_998877665544_2" || collUser.ChineseName != "Collision User" {
		t.Fatalf("unexpected collision user: %+v", collUser)
	}

	// 4. Subsequent login of bound open_id resolves directly via BotUserBinding even without email.
	r4 := doLogin(map[string]any{
		"open_id": "ou_alice_real_000111222333",
		"name":    "爱丽丝",
	})
	if r4.Code != http.StatusFound {
		t.Fatalf("repeat login failed: %d", r4.Code)
	}
	var ck *http.Cookie
	for _, c := range r4.Result().Cookies() {
		if c.Name == authCookieName {
			ck = c
		}
	}
	curReq := httptest.NewRequest(http.MethodGet, "https://wb.example.com/api/auth/current", nil)
	curReq.AddCookie(ck)
	curRec := httptest.NewRecorder()
	router.ServeHTTP(curRec, curReq)
	var curBody struct {
		User auth.User `json:"user"`
	}
	_ = json.Unmarshal(curRec.Body.Bytes(), &curBody)
	if curBody.User.ID != alice.ID || curBody.User.LoginName != "alice" {
		t.Fatalf("repeat login did not resolve bound user alice: %+v", curBody.User)
	}
}

func TestFeishuOAuthErrorPathsAndStateExpiry(t *testing.T) {
	// Test state store expiry & single-use directly.
	stStore := newFeishuOAuthStateStore()
	now := time.Date(2026, 12, 24, 2, 0, 0, 0, time.UTC)
	stStore.nowFn = func() time.Time { return now }

	s1, err := stStore.issue("/start?auto_pair=1")
	if err != nil || len(s1) != 48 {
		t.Fatalf("issue state failed: %q err=%v", s1, err)
	}
	now = now.Add(11 * time.Minute)
	if _, ok := stStore.consume(s1); ok {
		t.Fatal("expired state must be rejected")
	}

	// Test callback error handling with mock Feishu returning OAuth2 error and Feishu envelope error.
	router, _ := setupFeishuOAuthTestRouter(t)
	mode := "oauth2_err"
	mockFeishu := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/open-apis/authen/v2/oauth/token":
			switch mode {
			case "oauth2_err":
				w.WriteHeader(http.StatusBadRequest)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"error":             "invalid_grant",
					"error_description": "code expired",
				})
			case "envelope_err":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"code": 20003,
					"msg":  "invalid code",
				})
			default:
				_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "tok_err_test"})
			}
		case "/open-apis/authen/v1/user_info":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0,
				"data": map[string]any{"name": "No OpenID"},
			})
		}
	}))
	defer mockFeishu.Close()

	t.Setenv("FEISHU_APP_ID", "cli_err_app")
	t.Setenv("FEISHU_APP_SECRET", "sec_err_app")
	t.Setenv("FEISHU_BASE_URL", mockFeishu.URL)

	issueState := func(next string) string {
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "https://wb.example.com/api/auth/feishu/login?next="+url.QueryEscape(next), nil))
		loc, _ := url.Parse(rec.Header().Get("Location"))
		return loc.Query().Get("state")
	}

	// Missing/invalid state -> /login.html?login_error=...
	recBadState := httptest.NewRecorder()
	router.ServeHTTP(recBadState, httptest.NewRequest(http.MethodGet, "https://wb.example.com/api/auth/feishu/callback?code=x&state=bogus", nil))
	if recBadState.Code != http.StatusFound || !strings.HasPrefix(recBadState.Header().Get("Location"), "/login.html?login_error=") {
		t.Fatalf("bad state redirect = %d %q", recBadState.Code, recBadState.Header().Get("Location"))
	}

	// OAuth2 error -> preserves /start fail target when next=/start...
	mode = "oauth2_err"
	st := issueState("/start?topicId=t1")
	recErr1 := httptest.NewRecorder()
	router.ServeHTTP(recErr1, httptest.NewRequest(http.MethodGet, "https://wb.example.com/api/auth/feishu/callback?code=bad&state="+st, nil))
	if recErr1.Code != http.StatusFound || !strings.HasPrefix(recErr1.Header().Get("Location"), "/start?login_error=") {
		t.Fatalf("oauth2 error redirect = %d %q", recErr1.Code, recErr1.Header().Get("Location"))
	}

	// Feishu envelope error -> /login.html?login_error=...
	mode = "envelope_err"
	st = issueState("/")
	recErr2 := httptest.NewRecorder()
	router.ServeHTTP(recErr2, httptest.NewRequest(http.MethodGet, "https://wb.example.com/api/auth/feishu/callback?code=bad&state="+st, nil))
	if recErr2.Code != http.StatusFound || !strings.HasPrefix(recErr2.Header().Get("Location"), "/login.html?login_error=") {
		t.Fatalf("envelope error redirect = %d %q", recErr2.Code, recErr2.Header().Get("Location"))
	}

	// Missing open_id in user_info -> /login.html?login_error=...
	mode = "missing_openid"
	st = issueState("/")
	recErr3 := httptest.NewRecorder()
	router.ServeHTTP(recErr3, httptest.NewRequest(http.MethodGet, "https://wb.example.com/api/auth/feishu/callback?code=ok&state="+st, nil))
	if recErr3.Code != http.StatusFound || !strings.HasPrefix(recErr3.Header().Get("Location"), "/login.html?login_error=") {
		t.Fatalf("missing open_id redirect = %d %q", recErr3.Code, recErr3.Header().Get("Location"))
	}

	// User declined authorization (?error=access_denied) -> /start?login_error=...
	st = issueState("/start")
	recDeclined := httptest.NewRecorder()
	router.ServeHTTP(recDeclined, httptest.NewRequest(http.MethodGet, "https://wb.example.com/api/auth/feishu/callback?error=access_denied&state="+st, nil))
	if recDeclined.Code != http.StatusFound || !strings.HasPrefix(recDeclined.Header().Get("Location"), "/start?login_error=") {
		t.Fatalf("declined redirect = %d %q", recDeclined.Code, recDeclined.Header().Get("Location"))
	}
}

func TestFeishuOAuthStartPageButtonErrorBannerAndFeishuIDDisplay(t *testing.T) {
	router, s := setupFeishuOAuthTestRouter(t)
	t.Setenv("FEISHU_APP_ID", "cli_start_page_app")
	t.Setenv("FEISHU_APP_SECRET", "sec_start_page_app")

	// 1. Logged-out /start with query params shows primary 「使用飞书登录」 button preserving topicId/projectId/auto_pair, and displays login_error cleanly.
	req := httptest.NewRequest(http.MethodGet, "https://wb.example.com/start?topicId=ct_55&projectId=proj-1&auto_pair=1&login_error="+url.QueryEscape("登录链接已过期，请重试"), nil)
	req.Header.Set("Accept", "text/html")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /start failed: %d", rec.Code)
	}
	body := rec.Body.String()
	wantHref := `/api/auth/feishu/login?next=%2Fstart%3Fauto_pair%3D1%26projectId%3Dproj-1%26topicId%3Dct_55`
	for _, want := range []string{
		`id="wbFeishuLoginBtn"`,
		`使用飞书登录`,
		wantHref,
		`class="status show err"`,
		`登录链接已过期，请重试`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("/start logged-out HTML missing %q", want)
		}
	}

	// 2. Logged-in user with Feishu IDs (from cookie or BotUserBinding via annotateUser) shows Feishu ID in signed-in banner.
	if err := s.PutUser(domain.User{LoginName: "lihua", ChineseName: "李华"}); err != nil {
		t.Fatal(err)
	}
	lihua, _ := s.UserByLoginName("lihua")
	if _, err := s.UpsertBotUserBinding("cli_start_page_app", "ou_lihua_from_binding", lihua.ID, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	authClient := auth.NewClientFromEnv()
	// Cookie intentionally omits FeishuOpenID to verify annotateUser fills it from BotUserBindings!
	tok, err := authClient.SignUser(&auth.User{
		ID:            lihua.ID,
		LoginName:     lihua.LoginName,
		ChineseName:   lihua.ChineseName,
		FeishuUnionID: "on_lihua_union",
		FeishuUserID:  "u_lihua_77",
		AuthTime:      time.Now().UTC(),
	})
	if err != nil {
		t.Fatal(err)
	}
	authReq := httptest.NewRequest(http.MethodGet, "https://wb.example.com/start?auto_pair=1", nil)
	authReq.Header.Set("Accept", "text/html")
	authReq.AddCookie(&http.Cookie{Name: authCookieName, Value: tok})
	authRec := httptest.NewRecorder()
	router.ServeHTTP(authRec, authReq)
	if authRec.Code != http.StatusOK {
		t.Fatalf("GET /start authed failed: %d", authRec.Code)
	}
	authBody := authRec.Body.String()
	for _, want := range []string{
		`李华`,
		`ou_lihua_from_binding`,
		`on_lihua_union`,
		`u_lihua_77`,
		`id="wbPairBtn"`,
	} {
		if !strings.Contains(authBody, want) {
			t.Fatalf("/start authed HTML missing %q", want)
		}
	}
	if strings.Contains(authBody, `id="wbFeishuLoginBtn"`) {
		t.Fatalf("/start authed HTML should not render login button when already logged in")
	}

	// 3. /start.js includes auto_pair=1 click trigger and Feishu client UA auto-redirect guard.
	jsRec := httptest.NewRecorder()
	router.ServeHTTP(jsRec, httptest.NewRequest(http.MethodGet, "https://wb.example.com/start.js", nil))
	if jsRec.Code != http.StatusOK {
		t.Fatalf("GET /start.js failed: %d", jsRec.Code)
	}
	js := jsRec.Body.String()
	for _, want := range []string{
		`/Lark|Feishu/i`,
		`wbFeishuLoginBtn`,
		`auto_pair`,
		`pairBtn.click()`,
		`login_error`,
	} {
		if !strings.Contains(js, want) {
			t.Fatalf("/start.js missing %q", want)
		}
	}
}
