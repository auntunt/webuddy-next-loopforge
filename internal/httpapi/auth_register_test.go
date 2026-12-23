package httpapi

import (
	"agentflow/internal/domain"
	"agentflow/internal/engine"
	"agentflow/internal/repo"
	"agentflow/internal/runtime"
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

func TestRegisterFirstAccountBecomesAdminAndSignupToggle(t *testing.T) {
	t.Setenv("AGENTFLOW_AUTH_REQUIRED", "true")
	t.Setenv("AGENTFLOW_SCHEDULER_ENABLED", "false")
	origTenantStore := defaultTenantStore
	defaultTenantStore = &tenantStore{path: filepath.Join(t.TempDir(), "tenants.json")}
	t.Cleanup(func() { defaultTenantStore = origTenantStore })
	s, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	h := New(s, engine.New(s, runtime.NewManager(t.TempDir())), nil, "", "")
	call := func(method, path, origin, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "http://localhost"+path, bytes.NewBufferString(body))
		r.Header.Set("Content-Type", "application/json")
		if origin != "" {
			r.Header.Set("Origin", origin)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	setup := func() (needs, signup bool) {
		w := call("GET", "/api/auth/setup", "", "")
		var v struct{ NeedsSetup, SignupEnabled bool }
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &v) != nil {
			t.Fatalf("setup: %d %s", w.Code, w.Body.String())
		}
		return v.NeedsSetup, v.SignupEnabled
	}
	register := func(login string) *httptest.ResponseRecorder {
		return call("POST", "/api/auth/register", "http://localhost", `{"login":"`+login+`","password":"a-long-enough-password"}`)
	}

	if needs, _ := setup(); !needs {
		t.Fatal("empty deployment must ask for setup")
	}
	if w := call("POST", "/api/auth/register", "https://attacker.invalid", `{"login":"owner","password":"a-long-enough-password"}`); w.Code != 403 {
		t.Fatalf("cross origin register: %d", w.Code)
	}
	if w := call("POST", "/api/auth/register", "http://localhost", `{"login":"owner","password":"short"}`); w.Code != 400 {
		t.Fatalf("short password: %d", w.Code)
	}
	w := register("owner")
	if w.Code != 200 || len(w.Result().Cookies()) != 1 || !strings.Contains(w.Body.String(), `"admin":true`) {
		t.Fatalf("first register: %d %s", w.Code, w.Body.String())
	}
	if !s.IsPlatformAdmin("owner") {
		t.Fatal("first account must administer the platform")
	}
	if needs, signup := setup(); needs || !signup {
		t.Fatalf("after setup: needs=%v signup=%v", needs, signup)
	}
	if w := register("owner"); w.Code != 409 {
		t.Fatalf("duplicate login: %d", w.Code)
	}
	if err := s.PutProject(domain.Project{ID: welcomeProjectID, Name: "Welcome"}); err != nil {
		t.Fatal(err)
	}
	w = register("member")
	if w.Code != 200 || s.IsPlatformAdmin("member") {
		t.Fatalf("member register: %d admin=%v", w.Code, s.IsPlatformAdmin("member"))
	}
	var registered struct{ User struct{ ID int64 } }
	_ = json.Unmarshal(w.Body.Bytes(), &registered)
	welcome, _ := s.Project(welcomeProjectID)
	if len(welcome.Members) != 0 || registered.User.ID == 0 {
		t.Fatalf("self-registered member must not auto-join welcome/default project: %+v user=%d", welcome.Members, registered.User.ID)
	}
	activeTID := defaultTenantStore.activeTenantForUser(registered.User.ID, false)
	if activeTID == DefaultTenantID || !strings.HasPrefix(activeTID, "tenant-personal-") {
		t.Fatalf("self-registered member must receive isolated personal tenant, got %q", activeTID)
	}

	t.Setenv("AGENTFLOW_ALLOW_SIGNUP", "false")
	if _, signup := setup(); signup {
		t.Fatal("signup must report disabled")
	}
	if w := register("visitor"); w.Code != 403 {
		t.Fatalf("disabled signup: %d", w.Code)
	}

	photo := call("GET", "/api/auth/photo/100/member.png", "", "")
	if photo.Code != 200 || photo.Header().Get("Content-Type") != "image/svg+xml" || !strings.Contains(photo.Body.String(), ">M</text>") {
		t.Fatalf("local avatar: %d %s", photo.Code, photo.Body.String())
	}
}

func TestRegisterPersistsChineseName(t *testing.T) {
	t.Setenv("AGENTFLOW_AUTH_REQUIRED", "true")
	t.Setenv("AGENTFLOW_SCHEDULER_ENABLED", "false")
	origTenantStore := defaultTenantStore
	defaultTenantStore = &tenantStore{path: filepath.Join(t.TempDir(), "tenants.json")}
	t.Cleanup(func() { defaultTenantStore = origTenantStore })

	s, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	h := New(s, engine.New(s, runtime.NewManager(t.TempDir())), nil, "", "")

	postRegister := func(body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "http://localhost/api/auth/register", bytes.NewBufferString(body))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Origin", "http://localhost")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}

	// First account (becomes platform admin) with chineseName persists both admin role & chineseName.
	w1 := postRegister(`{"login":"yimo","password":"a-long-enough-password","chineseName":"伊默"}`)
	if w1.Code != 200 {
		t.Fatalf("register yimo failed: %d %s", w1.Code, w1.Body.String())
	}
	var out1 struct {
		Admin bool `json:"admin"`
		User  struct {
			ID              int64  `json:"id"`
			LoginName       string `json:"loginName"`
			ChineseName     string `json:"chineseName"`
			IsPlatformAdmin bool   `json:"isPlatformAdmin"`
		} `json:"user"`
	}
	if err := json.Unmarshal(w1.Body.Bytes(), &out1); err != nil {
		t.Fatal(err)
	}
	if !out1.Admin || !out1.User.IsPlatformAdmin || out1.User.ChineseName != "伊默" {
		t.Fatalf("expected admin user with chineseName=伊默, got %+v", out1)
	}
	if dbU, ok := s.UserByLoginName("yimo"); !ok || dbU.ChineseName != "伊默" || !s.IsPlatformAdmin("yimo") {
		t.Fatalf("DB user mismatch for yimo: ok=%v user=%+v admin=%v", ok, dbU, s.IsPlatformAdmin("yimo"))
	}

	// Regular member with trimmed chineseName persists cleanly and is returned by /api/auth/current.
	w2 := postRegister(`{"login":"linxi","password":"a-long-enough-password","chineseName":"  林溪  "}`)
	if w2.Code != 200 {
		t.Fatalf("register linxi failed: %d %s", w2.Code, w2.Body.String())
	}
	var out2 struct {
		User struct {
			LoginName   string `json:"loginName"`
			ChineseName string `json:"chineseName"`
		} `json:"user"`
	}
	_ = json.Unmarshal(w2.Body.Bytes(), &out2)
	if out2.User.ChineseName != "林溪" {
		t.Fatalf("expected trimmed chineseName=林溪, got %+v", out2.User)
	}
	if dbU, ok := s.UserByLoginName("linxi"); !ok || dbU.ChineseName != "林溪" {
		t.Fatalf("DB user mismatch for linxi: ok=%v user=%+v", ok, dbU)
	}
	curReq := httptest.NewRequest("GET", "http://localhost/api/auth/current", nil)
	for _, ck := range w2.Result().Cookies() {
		curReq.AddCookie(ck)
	}
	curRec := httptest.NewRecorder()
	h.ServeHTTP(curRec, curReq)
	if curRec.Code != 200 || !strings.Contains(curRec.Body.String(), `"chineseName":"林溪"`) {
		t.Fatalf("expected /api/auth/current to return chineseName=林溪, got %d %s", curRec.Code, curRec.Body.String())
	}
}
