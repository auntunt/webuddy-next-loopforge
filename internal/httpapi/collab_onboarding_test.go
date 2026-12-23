package httpapi

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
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

type onboardingTestEnv struct {
	t           *testing.T
	router      *gin.Engine
	store       *repo.Store
	authClient  *auth.Client
	adminCookie *http.Cookie
	adminUser   domain.User
	yimo        domain.User
	linxi       domain.User
	suning      domain.User
	outsider    domain.User
	outsiderCk  *http.Cookie
	wexamProj   domain.Project
	otherProj   domain.Project
	teamID      string
}

func setupOnboardingTestEnv(t *testing.T) *onboardingTestEnv {
	t.Helper()
	t.Setenv("AGENTFLOW_AUTH_REQUIRED", "1")
	t.Setenv("AGENTFLOW_SESSION_SECRET", "onboarding-test-secret-key")
	t.Setenv("WEBUDDY_ONBOARDING_STORE", filepath.Join(t.TempDir(), "onboarding-invites.json"))

	origTenantStore := defaultTenantStore
	defaultTenantStore = &tenantStore{path: filepath.Join(t.TempDir(), "tenants.json")}
	t.Cleanup(func() { defaultTenantStore = origTenantStore })

	s, err := repo.OpenTest()
	if err != nil {
		t.Fatalf("OpenTest: %v", err)
	}
	t.Cleanup(func() { s.Close() })

	authClient := auth.NewClientFromEnv()
	router := New(s, engine.New(s, runtime.NewManager(filepath.Join(t.TempDir(), "workspaces"))), tracker.NewService(), "", "")

	mkUser := func(id int64, staffID int, login, name, platformRole string) (domain.User, *http.Cookie) {
		u := domain.User{
			ID:           id,
			StaffID:      staffID,
			LoginName:    login,
			ChineseName:  name,
			PlatformRole: platformRole,
		}
		if err := s.PutUser(u); err != nil {
			t.Fatalf("PutUser %s: %v", login, err)
		}
		saved, ok := s.UserByLoginName(login)
		if !ok {
			t.Fatalf("UserByLoginName %s missing", login)
		}
		tok, err := authClient.SignUser(&auth.User{
			ID:          saved.ID,
			StaffID:     saved.StaffID,
			LoginName:   saved.LoginName,
			ChineseName: saved.ChineseName,
			AuthTime:    time.Now().UTC(),
		})
		if err != nil {
			t.Fatalf("SignUser %s: %v", login, err)
		}
		return saved, &http.Cookie{Name: authCookieName, Value: tok}
	}

	adminUser, adminCookie := mkUser(10, 10, "yibin", "逸斌", domain.PlatformRoleAdmin)
	yimo, _ := mkUser(11, 11, "yimo", "伊默", "")
	linxi, _ := mkUser(12, 12, "linxi", "林溪", "")
	suning, _ := mkUser(13, 13, "suning", "苏宁", "")
	outsider, outsiderCk := mkUser(14, 14, "outsider", "外人", "")

	// Create WExam team tenant and WExam project.
	defaultTenantStore.ensureLoaded()
	defaultTenantStore.mu.Lock()
	teamID := "tenant-wexam"
	defaultTenantStore.state.Tenants[teamID] = Tenant{
		ID:              teamID,
		Name:            "WExam 研发协作组",
		Slug:            "wexam-team",
		OwnerID:         adminUser.ID,
		Members:         []TenantMember{{UserID: adminUser.ID, Role: "owner"}},
		InviteCode:      "LEGACYCODE",
		PresetSOPPolicy: "inherit_all",
	}
	defaultTenantStore.state.UserActiveTenant[adminUser.ID] = teamID
	defaultTenantStore.state.ProjectTenants["proj-wexam"] = teamID
	defaultTenantStore.state.ProjectTenants["proj-other"] = DefaultTenantID
	_ = defaultTenantStore.saveLocked()
	defaultTenantStore.mu.Unlock()

	wexamProj := domain.Project{
		ID:                  "proj-wexam",
		Key:                 "WEXAM",
		Name:                "WExam",
		Description:         "在线考试平台",
		OwnerID:             adminUser.ID,
		DefaultRepositoryID: "repo-wexam",
	}
	if err := s.PutProject(wexamProj); err != nil {
		t.Fatalf("PutProject wexam: %v", err)
	}
	otherProj := domain.Project{
		ID:      "proj-other",
		Key:     "OTHER",
		Name:    "Private Other",
		OwnerID: adminUser.ID,
	}
	if err := s.PutProject(otherProj); err != nil {
		t.Fatalf("PutProject other: %v", err)
	}
	if err := s.PutRepository(domain.Repository{
		ID:            "repo-wexam",
		ProjectID:     "proj-wexam",
		Name:          "wexam",
		DefaultBranch: "vnet",
	}); err != nil {
		t.Fatalf("PutRepository wexam: %v", err)
	}
	now := time.Now().UTC()
	if err := s.PutRunner(domain.Runner{
		ID:         "runner-duty-1",
		Name:       "值班执行机",
		Status:     "online",
		LastSeenAt: &now,
	}); err != nil {
		t.Fatalf("PutRunner: %v", err)
	}

	return &onboardingTestEnv{
		t:           t,
		router:      router,
		store:       s,
		authClient:  authClient,
		adminCookie: adminCookie,
		adminUser:   adminUser,
		yimo:        yimo,
		linxi:       linxi,
		suning:      suning,
		outsider:    outsider,
		outsiderCk:  outsiderCk,
		wexamProj:   wexamProj,
		otherProj:   otherProj,
		teamID:      teamID,
	}
}

func (e *onboardingTestEnv) doJSON(method, path string, body any, ck *http.Cookie, bearer string) *httptest.ResponseRecorder {
	var buf bytes.Buffer
	if body != nil {
		_ = json.NewEncoder(&buf).Encode(body)
	}
	req := httptest.NewRequest(method, path, &buf)
	req.Header.Set("Content-Type", "application/json")
	if ck != nil {
		req.AddCookie(ck)
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	rec := httptest.NewRecorder()
	e.router.ServeHTTP(rec, req)
	return rec
}

func TestOnboardingInviteCreateExchangeAndReadBack(t *testing.T) {
	env := setupOnboardingTestEnv(t)

	// 1. Unauthorized non-member/non-owner cannot mint an invite code.
	forbid := env.doJSON(http.MethodPost, "/api/onboarding/invites", map[string]any{
		"tenantId":  env.teamID,
		"projectId": env.wexamProj.ID,
		"loginName": "yimo",
	}, env.outsiderCk, "")
	if forbid.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for outsider creating invite, got %d body=%s", forbid.Code, forbid.Body.String())
	}

	// 2. Unauthenticated exchange with blank code is rejected (P0-1 server guard).
	blank := env.doJSON(http.MethodPost, "/api/onboarding/exchange", map[string]any{
		"code": "   ",
	}, nil, "")
	if blank.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for blank invite code, got %d body=%s", blank.Code, blank.Body.String())
	}
	var blankResp map[string]any
	_ = json.Unmarshal(blank.Body.Bytes(), &blankResp)
	if blankResp["code"] != "invite_code_required" {
		t.Fatalf("expected invite_code_required, got %+v", blankResp)
	}

	// 3. Admin creates short-lived single-use invite code for Yimo bound to team + WExam.
	createRec := env.doJSON(http.MethodPost, "/api/onboarding/invites", map[string]any{
		"tenantId":   env.teamID,
		"projectIds": []string{env.wexamProj.ID},
		"loginName":  "yimo",
		"label":      "伊默首次入组 WExam",
		"ttlSeconds": 300,
	}, env.adminCookie, "")
	if createRec.Code != http.StatusCreated {
		t.Fatalf("create invite failed: %d %s", createRec.Code, createRec.Body.String())
	}
	var created struct {
		OK       bool   `json:"ok"`
		Code     string `json:"code"`
		StartURL string `json:"startUrl"`
		Invite   struct {
			ID         string `json:"id"`
			CodePrefix string `json:"codePrefix"`
			Status     string `json:"status"`
		} `json:"invite"`
	}
	if err := json.Unmarshal(createRec.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	if !created.OK || !strings.HasPrefix(created.Code, "WB-") {
		t.Fatalf("unexpected invite code response: %+v", created)
	}
	if strings.Contains(created.StartURL, created.Code) {
		t.Fatalf("startUrl must never embed raw invite code: %q", created.StartURL)
	}

	// List invites must NEVER expose raw code.
	listRec := env.doJSON(http.MethodGet, "/api/onboarding/invites?tenantId="+env.teamID, nil, env.adminCookie, "")
	if listRec.Code != http.StatusOK {
		t.Fatalf("list invites failed: %d %s", listRec.Code, listRec.Body.String())
	}
	if strings.Contains(listRec.Body.String(), created.Code) {
		t.Fatalf("invite list leaked plaintext code!")
	}

	// 4. Desktop exchanges invite code (case-insensitive / hyphen-tolerant) WITHOUT prior auth.
	exchRec := env.doJSON(http.MethodPost, "/api/onboarding/exchange", map[string]any{
		"code":       strings.ToLower(strings.ReplaceAll(created.Code, "-", " ")),
		"deviceId":   "dev-yimo-mac",
		"deviceName": "Yimo MacBook",
	}, nil, "")
	if exchRec.Code != http.StatusOK {
		t.Fatalf("exchange failed: %d %s", exchRec.Code, exchRec.Body.String())
	}
	var exchanged struct {
		OK           bool   `json:"ok"`
		SessionToken string `json:"sessionToken"`
		User         struct {
			ID          int64  `json:"id"`
			LoginName   string `json:"loginName"`
			ChineseName string `json:"chineseName"`
			IsGuest     bool   `json:"isGuest"`
		} `json:"user"`
		Team struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"team"`
		Projects []onboardingProjectSummary `json:"projects"`
	}
	if err := json.Unmarshal(exchRec.Body.Bytes(), &exchanged); err != nil {
		t.Fatal(err)
	}
	if !exchanged.OK || !strings.HasPrefix(exchanged.SessionToken, "afp_") {
		t.Fatalf("expected sessionToken, got %+v", exchanged)
	}
	if exchanged.User.LoginName != "yimo" || exchanged.User.ChineseName != "伊默" || exchanged.User.IsGuest {
		t.Fatalf("unexpected exchanged user: %+v", exchanged.User)
	}
	if exchanged.Team.ID != env.teamID || exchanged.Team.Name != "WExam 研发协作组" {
		t.Fatalf("unexpected exchanged team: %+v", exchanged.Team)
	}
	if len(exchanged.Projects) != 1 || exchanged.Projects[0].ID != "proj-wexam" || !exchanged.Projects[0].Runnable {
		t.Fatalf("expected only WExam runnable project, got %+v", exchanged.Projects)
	}

	// 5. Read back session via GET /api/onboarding/session using the issued token.
	sessRec := env.doJSON(http.MethodGet, "/api/onboarding/session", nil, nil, exchanged.SessionToken)
	if sessRec.Code != http.StatusOK {
		t.Fatalf("GET /api/onboarding/session failed: %d %s", sessRec.Code, sessRec.Body.String())
	}
	var sess struct {
		OK       bool                       `json:"ok"`
		Verified bool                       `json:"verified"`
		User     map[string]any             `json:"user"`
		Team     onboardingTeamSummary      `json:"team"`
		Projects []onboardingProjectSummary `json:"projects"`
		Devices  onboardingDeviceSummary    `json:"devices"`
	}
	if err := json.Unmarshal(sessRec.Body.Bytes(), &sess); err != nil {
		t.Fatal(err)
	}
	if !sess.OK || !sess.Verified || sess.Team.Name != "WExam 研发协作组" {
		t.Fatalf("unexpected verified session: %+v", sess)
	}
	if len(sess.Projects) != 1 || sess.Projects[0].Name != "WExam" || !sess.Projects[0].Runnable {
		t.Fatalf("expected WExam accessible & runnable, got %+v", sess.Projects)
	}
	if sess.Devices.DutyOnlineCount != 1 {
		t.Fatalf("expected 1 duty runner online, got %+v", sess.Devices)
	}

	// Unauthenticated GET /api/onboarding/session must return 401.
	unauthSess := env.doJSON(http.MethodGet, "/api/onboarding/session", nil, nil, "")
	if unauthSess.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for unauthenticated session check, got %d", unauthSess.Code)
	}

	// 6. Reusing the exact same invite code MUST fail with 409 invite_already_used.
	reuseRec := env.doJSON(http.MethodPost, "/api/onboarding/exchange", map[string]any{
		"code": created.Code,
	}, nil, "")
	if reuseRec.Code != http.StatusConflict {
		t.Fatalf("expected 409 on reused invite code, got %d %s", reuseRec.Code, reuseRec.Body.String())
	}
	var reuseErr map[string]any
	_ = json.Unmarshal(reuseRec.Body.Bytes(), &reuseErr)
	if reuseErr["code"] != "invite_already_used" {
		t.Fatalf("expected invite_already_used, got %+v", reuseErr)
	}
}

func TestInviteSingleUseConcurrentAndExpiryAndRevoke(t *testing.T) {
	env := setupOnboardingTestEnv(t)

	// A. Concurrent exchange race: only ONE goroutine may succeed, all others get 409.
	createRec := env.doJSON(http.MethodPost, "/api/onboarding/invites", map[string]any{
		"tenantId":   env.teamID,
		"projectIds": []string{env.wexamProj.ID},
		"loginName":  "suning",
		"ttlSeconds": 120,
	}, env.adminCookie, "")
	if createRec.Code != http.StatusCreated {
		t.Fatalf("create invite: %d %s", createRec.Code, createRec.Body.String())
	}
	var created struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(createRec.Body.Bytes(), &created)

	const workers = 6
	codes := make([]int, workers)
	var wg sync.WaitGroup
	wg.Add(workers)
	for i := 0; i < workers; i++ {
		go func(idx int) {
			defer wg.Done()
			r := env.doJSON(http.MethodPost, "/api/onboarding/exchange", map[string]any{
				"code": created.Code,
			}, nil, "")
			codes[idx] = r.Code
		}(i)
	}
	wg.Wait()
	okCount, conflictCount := 0, 0
	for _, sc := range codes {
		switch sc {
		case http.StatusOK:
			okCount++
		case http.StatusConflict:
			conflictCount++
		default:
			t.Fatalf("unexpected concurrent status code: %d (all=%v)", sc, codes)
		}
	}
	if okCount != 1 || conflictCount != workers-1 {
		t.Fatalf("expected exactly 1 success and %d conflicts, got ok=%d conflict=%d (%v)", workers-1, okCount, conflictCount, codes)
	}

	// B. Revoked invite code returns 410 invite_revoked.
	revCreate := env.doJSON(http.MethodPost, "/api/onboarding/invites", map[string]any{
		"tenantId":  env.teamID,
		"loginName": "linxi",
	}, env.adminCookie, "")
	var revPayload struct {
		Code   string `json:"code"`
		Invite struct {
			ID string `json:"id"`
		} `json:"invite"`
	}
	_ = json.Unmarshal(revCreate.Body.Bytes(), &revPayload)
	delRec := env.doJSON(http.MethodDelete, "/api/onboarding/invites/"+revPayload.Invite.ID, nil, env.adminCookie, "")
	if delRec.Code != http.StatusOK {
		t.Fatalf("revoke failed: %d %s", delRec.Code, delRec.Body.String())
	}
	useRevoked := env.doJSON(http.MethodPost, "/api/onboarding/exchange", map[string]any{"code": revPayload.Code}, nil, "")
	if useRevoked.Code != http.StatusGone {
		t.Fatalf("expected 410 for revoked invite, got %d %s", useRevoked.Code, useRevoked.Body.String())
	}
	if !strings.Contains(useRevoked.Body.String(), "invite_revoked") {
		t.Fatalf("expected invite_revoked, got %s", useRevoked.Body.String())
	}

	// C. Expired invite code returns 410 invite_expired (via injectable store clock on standalone handler).
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	d := &deps{repo: env.store, authClient: env.authClient}
	h := newCollabOnboardingHandlers(d)
	h.store.nowFn = func() time.Time { return now }
	r := gin.New()
	r.POST("/api/onboarding/invites", h.createInvite)
	r.POST("/api/onboarding/exchange", h.exchangeCode)

	mkReq := func(path string, body any, ck *http.Cookie) *httptest.ResponseRecorder {
		var buf bytes.Buffer
		_ = json.NewEncoder(&buf).Encode(body)
		req := httptest.NewRequest(http.MethodPost, path, &buf)
		req.Header.Set("Content-Type", "application/json")
		if ck != nil {
			req.AddCookie(ck)
		}
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		return rec
	}
	expCreate := mkReq("/api/onboarding/invites", map[string]any{
		"tenantId":   env.teamID,
		"loginName":  "linxi",
		"ttlSeconds": 60,
	}, env.adminCookie)
	if expCreate.Code != http.StatusCreated {
		t.Fatalf("create expiring invite: %d %s", expCreate.Code, expCreate.Body.String())
	}
	var expBody struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(expCreate.Body.Bytes(), &expBody)

	// Advance clock past expiry.
	now = now.Add(61 * time.Second)
	expUse := mkReq("/api/onboarding/exchange", map[string]any{"code": expBody.Code}, nil)
	if expUse.Code != http.StatusGone || !strings.Contains(expUse.Body.String(), "invite_expired") {
		t.Fatalf("expected 410 invite_expired, got %d %s", expUse.Code, expUse.Body.String())
	}
}

func TestOnboardingPairCodeFlowNeverExposesLongLivedTokenInURL(t *testing.T) {
	env := setupOnboardingTestEnv(t)

	// Authenticated admin mints one-time pair code carrying a topicId.
	pairRec := env.doJSON(http.MethodPost, "/api/onboarding/pair-codes", map[string]any{
		"topicId":   "ct_wexam_1",
		"projectId": env.wexamProj.ID,
	}, env.adminCookie, "")
	if pairRec.Code != http.StatusCreated {
		t.Fatalf("pair-codes failed: %d %s", pairRec.Code, pairRec.Body.String())
	}
	var pairBody struct {
		OK       bool   `json:"ok"`
		Code     string `json:"code"`
		DeepLink string `json:"deepLink"`
	}
	if err := json.Unmarshal(pairRec.Body.Bytes(), &pairBody); err != nil {
		t.Fatal(err)
	}
	if !pairBody.OK || !strings.HasPrefix(pairBody.Code, "WBP-") {
		t.Fatalf("unexpected pair code: %+v", pairBody)
	}
	if strings.Contains(pairBody.DeepLink, "afp_") || strings.Contains(pairBody.DeepLink, "token=") {
		t.Fatalf("deepLink must never contain long-lived token: %q", pairBody.DeepLink)
	}
	parsed, err := url.Parse(pairBody.DeepLink)
	if err != nil || parsed.Scheme != "webuddy" || parsed.Host != "pair" {
		t.Fatalf("expected webuddy://pair deepLink, got %q (%v)", pairBody.DeepLink, err)
	}
	if parsed.Query().Get("topicId") != "ct_wexam_1" || parsed.Query().Get("code") != pairBody.Code {
		t.Fatalf("unexpected pair deepLink query: %q", pairBody.DeepLink)
	}

	// Exchange once succeeds and returns topicId + sessionToken.
	exch := env.doJSON(http.MethodPost, "/api/onboarding/exchange", map[string]any{"code": pairBody.Code}, nil, "")
	if exch.Code != http.StatusOK {
		t.Fatalf("pair code exchange failed: %d %s", exch.Code, exch.Body.String())
	}
	var exchBody map[string]any
	_ = json.Unmarshal(exch.Body.Bytes(), &exchBody)
	if exchBody["topicId"] != "ct_wexam_1" || exchBody["kind"] != "pair" {
		t.Fatalf("unexpected pair exchange result: %+v", exchBody)
	}

	// Second exchange rejected.
	exch2 := env.doJSON(http.MethodPost, "/api/onboarding/exchange", map[string]any{"code": pairBody.Code}, nil, "")
	if exch2.Code != http.StatusConflict {
		t.Fatalf("expected 409 on reused pair code, got %d", exch2.Code)
	}
}

func TestStartPageReusesDeployDesktopAndWebuddyProtocol(t *testing.T) {
	env := setupOnboardingTestEnv(t)

	// Configure a mock desktop release dir.
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "Webuddy-Companion-macOS-arm64.zip"), []byte("PK\x03\x04mac"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "Webuddy-Companion-Windows-amd64.zip"), []byte("PK\x03\x04win"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("WEBUDDY_DESKTOP_DIR", dir)

	// 1. HTML /start with topicId reuses /deploy/desktop links and emits read-only webuddy://topic deep link.
	req := httptest.NewRequest(http.MethodGet, "/start?topicId=ct_demo_1&projectId=proj-wexam", nil)
	req.Host = "127.0.0.1:18080"
	req.Header.Set("Accept", "text/html")
	rec := httptest.NewRecorder()
	env.router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /start failed: %d %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	for _, want := range []string{
		"/deploy/desktop/Webuddy-Companion-macOS-arm64.zip",
		"/deploy/desktop/Webuddy-Companion-Windows-amd64.zip",
		"webuddy://topic?",
		"topicId=ct_demo_1",
		`/start.js`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("GET /start HTML missing %q", want)
		}
	}
	if strings.Contains(body, "afp_") {
		t.Fatalf("GET /start must never include long-lived tokens")
	}

	// 2. /start.js loads cleanly and preserves user input on open failure.
	jsRec := httptest.NewRecorder()
	env.router.ServeHTTP(jsRec, httptest.NewRequest(http.MethodGet, "/start.js", nil))
	if jsRec.Code != http.StatusOK || !strings.Contains(jsRec.Header().Get("Content-Type"), "javascript") {
		t.Fatalf("GET /start.js failed: code=%d ct=%q", jsRec.Code, jsRec.Header().Get("Content-Type"))
	}
	if !strings.Contains(jsRec.Body.String(), "webuddy://pair?") || !strings.Contains(jsRec.Body.String(), "您的输入已保留") {
		t.Fatalf("/start.js missing fallback or webuddy://pair launch logic")
	}

	// 3. JSON format exposes structured desktop releases & read-only deep link.
	jReq := httptest.NewRequest(http.MethodGet, "/start?format=json&topicId=ct_demo_1&projectId=proj-wexam", nil)
	jReq.Host = "127.0.0.1:18080"
	jRec := httptest.NewRecorder()
	env.router.ServeHTTP(jRec, jReq)
	if jRec.Code != http.StatusOK {
		t.Fatalf("GET /start?format=json failed: %d %s", jRec.Code, jRec.Body.String())
	}
	var jResp struct {
		OK               bool                `json:"ok"`
		TopicDeepLink    string              `json:"topicDeepLink"`
		DeployDesktopURL string              `json:"deployDesktopUrl"`
		ReleaseAvailable bool                `json:"releaseAvailable"`
		DesktopReleases  desktopReleaseIndex `json:"desktopReleases"`
	}
	if err := json.Unmarshal(jRec.Body.Bytes(), &jResp); err != nil {
		t.Fatal(err)
	}
	if !jResp.OK || !jResp.ReleaseAvailable || jResp.DeployDesktopURL != "/deploy/desktop" || len(jResp.DesktopReleases.Artifacts) != 2 {
		t.Fatalf("unexpected /start JSON: %+v", jResp)
	}
	if !strings.HasPrefix(jResp.TopicDeepLink, "webuddy://topic?") {
		t.Fatalf("expected read-only topic deep link, got %q", jResp.TopicDeepLink)
	}
}

func TestStartPageBusinessCopyAndPairingCodeFallback(t *testing.T) {
	env := setupOnboardingTestEnv(t)

	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "Webuddy-Companion-macOS-arm64.zip"), []byte("PK\x03\x04mac"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("WEBUDDY_DESKTOP_DIR", dir)

	// Logged-in user visits /start with topicId.
	req := httptest.NewRequest(http.MethodGet, "/start?topicId=ct_demo_2&projectId=proj-wexam", nil)
	req.Host = "127.0.0.1:18080"
	req.Header.Set("Accept", "text/html")
	req.AddCookie(env.adminCookie)
	rec := httptest.NewRecorder()
	env.router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /start (authed) failed: %d %s", rec.Code, rec.Body.String())
	}
	htmlBody := rec.Body.String()

	// Strip <style>, <script>, and HTML tags to audit ONLY visible first-screen prose!
	stripStyleRe := regexp.MustCompile(`(?is)<style\b[^>]*>.*?</style>`)
	stripScriptRe := regexp.MustCompile(`(?is)<script\b[^>]*>.*?</script>`)
	stripTagRe := regexp.MustCompile(`<[^>]+>`)
	visibleText := stripTagRe.ReplaceAllString(stripScriptRe.ReplaceAllString(stripStyleRe.ReplaceAllString(htmlBody, " "), " "), " ")

	// 1. Visible prose MUST show plain business Chinese 3-step copy & pairing-code fallback UI.
	for _, want := range []string{
		"① 下载并安装 Webuddy 桌面端",
		"② 一键打开或输入配对码加入团队",
		"③ 在桌面窗口直接发起与验收需求",
		"一键打开桌面端并加入团队",
		"复制配对码",
		"连接团队",
		"下载安装包",
	} {
		if !strings.Contains(visibleText, want) {
			t.Fatalf("visible /start text missing business copy %q", want)
		}
	}

	// 2. Visible prose MUST NOT expose raw /deploy/desktop, webuddy://, or technical protocol jargon!
	for _, forbidden := range []string{
		"/deploy/desktop",
		"webuddy://",
		"API Token",
		"协议",
		"afp_",
	} {
		if strings.Contains(visibleText, forbidden) {
			t.Fatalf("visible /start prose leaked technical jargon/secret %q", forbidden)
		}
	}

	// 3. Download buttons MUST still link to /deploy/desktop/... under clean button labels,
	//    and pairing fallback container elements must be present in DOM.
	for _, wantDOM := range []string{
		`href="/deploy/desktop/Webuddy-Companion-macOS-arm64.zip"`,
		`href="/deploy/desktop"`,
		`id="wbPairBtn"`,
		`id="wbPairFallback"`,
		`id="wbPairCodeText"`,
		`id="wbCopyPairCodeBtn"`,
		`id="wbShowPairCodeBtn"`,
	} {
		if !strings.Contains(htmlBody, wantDOM) {
			t.Fatalf("/start HTML missing required DOM element/link %q", wantDOM)
		}
	}

	// 4. /start.js must display the short-lived pairing code from POST /api/onboarding/pair-codes
	//    on desktop launch fallback and wire one-click copy + input preservation without protocol jargon.
	jsRec := httptest.NewRecorder()
	env.router.ServeHTTP(jsRec, httptest.NewRequest(http.MethodGet, "/start.js", nil))
	if jsRec.Code != http.StatusOK {
		t.Fatalf("GET /start.js failed: %d", jsRec.Code)
	}
	jsBody := jsRec.Body.String()
	for _, wantJS := range []string{
		"/api/onboarding/pair-codes",
		"res.data.code",
		"showPairCodeFallback",
		"wbCopyPairCodeBtn",
		"wbPairFallback",
		"wbPairCodeText",
		"复制配对码",
		"连接团队",
		"您的输入已保留",
		"navigator.clipboard",
		"execCommand('copy')",
	} {
		if !strings.Contains(jsBody, wantJS) {
			t.Fatalf("/start.js missing pairing-code fallback logic %q", wantJS)
		}
	}
	if strings.Contains(jsBody, "注册 webuddy:// 协议") {
		t.Fatalf("/start.js still contains raw protocol jargon in user-facing fallback message")
	}
}

func TestOnboardingConcurrentInvitesPreserveAllProjectMembers(t *testing.T) {
	env := setupOnboardingTestEnv(t)

	const memberCount = 8
	type inviteCase struct {
		userID int64
		login  string
		code   string
	}
	cases := make([]inviteCase, 0, memberCount)
	for i := 0; i < memberCount; i++ {
		login := fmt.Sprintf("concurrent_u%d", i+1)
		cn := fmt.Sprintf("并发成员%d", i+1)
		createRec := env.doJSON(http.MethodPost, "/api/onboarding/invites", map[string]any{
			"tenantId":    env.teamID,
			"projectIds":  []string{env.wexamProj.ID},
			"loginName":   login,
			"chineseName": cn,
			"role":        "member",
			"ttlSeconds":  300,
		}, env.adminCookie, "")
		if createRec.Code != http.StatusCreated {
			t.Fatalf("create invite %s failed: %d %s", login, createRec.Code, createRec.Body.String())
		}
		var created struct {
			Code   string `json:"code"`
			Invite struct {
				TargetUserID int64 `json:"targetUserId"`
			} `json:"invite"`
		}
		if err := json.Unmarshal(createRec.Body.Bytes(), &created); err != nil {
			t.Fatal(err)
		}
		if created.Code == "" || created.Invite.TargetUserID <= 0 {
			t.Fatalf("unexpected invite payload for %s: %+v", login, created)
		}
		cases = append(cases, inviteCase{
			userID: created.Invite.TargetUserID,
			login:  login,
			code:   created.Code,
		})
	}

	// Redeem all distinct invites simultaneously under -race to verify onboardingProjectMemberMu
	// prevents read-modify-write lost updates on Project.Members.
	startCh := make(chan struct{})
	statuses := make([]int, memberCount)
	bodies := make([]string, memberCount)
	var wg sync.WaitGroup
	wg.Add(memberCount)
	for i, tc := range cases {
		go func(idx int, c inviteCase) {
			defer wg.Done()
			<-startCh
			rec := env.doJSON(http.MethodPost, "/api/onboarding/exchange", map[string]any{
				"code":       c.code,
				"deviceId":   fmt.Sprintf("dev-conc-%d", idx),
				"deviceName": fmt.Sprintf("Device %d", idx),
			}, nil, "")
			statuses[idx] = rec.Code
			bodies[idx] = rec.Body.String()
		}(i, tc)
	}
	close(startCh)
	wg.Wait()

	for i, code := range statuses {
		if code != http.StatusOK {
			t.Fatalf("concurrent invite exchange #%d (%s) failed: status=%d body=%s", i, cases[i].login, code, bodies[i])
		}
	}

	proj, ok := env.store.Project(env.wexamProj.ID)
	if !ok {
		t.Fatalf("project %s disappeared", env.wexamProj.ID)
	}
	memberSet := make(map[int64]bool, len(proj.Members))
	for _, m := range proj.Members {
		memberSet[m.UserID] = true
	}
	for _, tc := range cases {
		if !memberSet[tc.userID] {
			t.Fatalf("member %s (id=%d) was dropped from Project.Members during concurrent invite redemption! members=%+v", tc.login, tc.userID, proj.Members)
		}
	}
}

func TestOnboardingInviteAndExchangePersistChineseName(t *testing.T) {
	env := setupOnboardingTestEnv(t)

	// 1. Existing user with fallback login as ChineseName gets updated when invite supplies chineseName.
	if err := env.store.PutUser(domain.User{LoginName: "chenkai", ChineseName: "chenkai"}); err != nil {
		t.Fatalf("PutUser chenkai: %v", err)
	}
	invExisting := env.doJSON(http.MethodPost, "/api/onboarding/invites", map[string]any{
		"tenantId":    env.teamID,
		"projectIds":  []string{env.wexamProj.ID},
		"loginName":   "chenkai",
		"chineseName": "陈凯",
		"ttlSeconds":  300,
	}, env.adminCookie, "")
	if invExisting.Code != http.StatusCreated {
		t.Fatalf("create invite for existing user failed: %d %s", invExisting.Code, invExisting.Body.String())
	}
	if u, ok := env.store.UserByLoginName("chenkai"); !ok || u.ChineseName != "陈凯" {
		t.Fatalf("expected createInvite to persist chineseName=陈凯 for existing user, got ok=%v user=%+v", ok, u)
	}

	// 2. Open invite redeemed via /api/onboarding/exchange supplying chineseName persists to DB and session read-back.
	if err := env.store.PutUser(domain.User{LoginName: "zhouyue", ChineseName: "zhouyue"}); err != nil {
		t.Fatalf("PutUser zhouyue: %v", err)
	}
	openInv := env.doJSON(http.MethodPost, "/api/onboarding/invites", map[string]any{
		"tenantId":   env.teamID,
		"projectIds": []string{env.wexamProj.ID},
		"ttlSeconds": 300,
	}, env.adminCookie, "")
	if openInv.Code != http.StatusCreated {
		t.Fatalf("create open invite failed: %d %s", openInv.Code, openInv.Body.String())
	}
	var openCreated struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(openInv.Body.Bytes(), &openCreated)

	exchRec := env.doJSON(http.MethodPost, "/api/onboarding/exchange", map[string]any{
		"code":        openCreated.Code,
		"loginName":   "zhouyue",
		"chineseName": "周悦",
		"deviceId":    "dev-zhouyue",
	}, nil, "")
	if exchRec.Code != http.StatusOK {
		t.Fatalf("open invite exchange with chineseName failed: %d %s", exchRec.Code, exchRec.Body.String())
	}
	var exchOut struct {
		SessionToken string `json:"sessionToken"`
		User         struct {
			LoginName   string `json:"loginName"`
			ChineseName string `json:"chineseName"`
		} `json:"user"`
	}
	if err := json.Unmarshal(exchRec.Body.Bytes(), &exchOut); err != nil {
		t.Fatal(err)
	}
	if exchOut.User.LoginName != "zhouyue" || exchOut.User.ChineseName != "周悦" {
		t.Fatalf("expected exchanged user chineseName=周悦, got %+v", exchOut.User)
	}
	if u, ok := env.store.UserByLoginName("zhouyue"); !ok || u.ChineseName != "周悦" {
		t.Fatalf("expected DB chineseName=周悦 after exchange, got ok=%v user=%+v", ok, u)
	}
	sessRec := env.doJSON(http.MethodGet, "/api/onboarding/session", nil, nil, exchOut.SessionToken)
	if sessRec.Code != http.StatusOK || !strings.Contains(sessRec.Body.String(), `"chineseName":"周悦"`) {
		t.Fatalf("expected GET /api/onboarding/session to return chineseName=周悦, got %d %s", sessRec.Code, sessRec.Body.String())
	}
}
