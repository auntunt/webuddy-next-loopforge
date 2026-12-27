package httpapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"agentflow/internal/auth"
	"agentflow/internal/repo"

	"github.com/gin-gonic/gin"
)

// gatewayCurrent asks /api/auth/current as a caller behind a loopback proxy.
func gatewayCurrent(t *testing.T, handler http.Handler, headers map[string]string) (auth.User, string) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/auth/current", nil)
	req.RemoteAddr = "127.0.0.1:40000"
	for key, value := range headers {
		req.Header.Set(key, value)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("auth/current status %d: %s", rec.Code, rec.Body.String())
	}
	var body struct {
		User auth.User `json:"user"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	return body.User, rec.Header().Get("Set-Cookie")
}

func TestGatewayIdentityIgnoresForwardedClientHeaders(t *testing.T) {
	t.Setenv("AGENTFLOW_TRUST_IDENTITY_HEADERS", "true")
	t.Setenv("AGENTFLOW_IDENTITY_HEADER_SECRET", "")
	handler, st := newTestAuthServer(t, auth.NewClient(auth.Config{SessionSecret: "test-secret-123"}))
	for name, forwarded := range map[string]map[string]string{
		"x-forwarded-for": {"X-Forwarded-For": "198.51.100.10"},
		"forwarded":       {"Forwarded": "for=198.51.100.10"},
		"x-real-ip":       {"X-Real-IP": "198.51.100.10"},
	} {
		t.Run(name, func(t *testing.T) {
			headers := map[string]string{"Staffname": "real-admin", "x-staff-name": "real-admin"}
			for key, value := range forwarded {
				headers[key] = value
			}
			user, cookie := gatewayCurrent(t, handler, headers)
			if !user.IsGuest || user.LoginName == "real-admin" || strings.Contains(cookie, authCookieName+"=") {
				t.Fatalf("forwarded client minted a gateway session: user=%+v cookie=%q", user, cookie)
			}
		})
	}
	if _, ok := st.UserByLoginName("real-admin"); ok {
		t.Fatal("forged gateway identity was provisioned")
	}
	// A gateway that connects directly without forwarding headers still works.
	if user, cookie := gatewayCurrent(t, handler, map[string]string{"Staffname": "direct-gateway"}); user.IsGuest || user.LoginName != "direct-gateway" || !strings.Contains(cookie, authCookieName+"=") {
		t.Fatalf("direct loopback gateway rejected: user=%+v", user)
	}
}

func TestGatewayIdentityRequiresConfiguredSecret(t *testing.T) {
	t.Setenv("AGENTFLOW_TRUST_IDENTITY_HEADERS", "true")
	t.Setenv("AGENTFLOW_IDENTITY_HEADER_SECRET", "gateway-shared-secret")
	handler, _ := newTestAuthServer(t, auth.NewClient(auth.Config{SessionSecret: "test-secret-123"}))
	for name, secret := range map[string]string{"missing": "", "wrong": "gateway-shared-secreT", "prefix": "gateway-shared"} {
		t.Run(name, func(t *testing.T) {
			headers := map[string]string{"Staffname": "real-admin"}
			if secret != "" {
				headers[gatewayIdentitySecretHeader] = secret
			}
			if user, cookie := gatewayCurrent(t, handler, headers); !user.IsGuest || strings.Contains(cookie, authCookieName+"=") {
				t.Fatalf("gateway identity accepted without the secret: %+v", user)
			}
		})
	}
	// The authenticating gateway sits behind other proxies and forwards the
	// client address; the secret, not the absence of forwarding, proves it.
	user, cookie := gatewayCurrent(t, handler, map[string]string{
		"Staffname": "real-admin", gatewayIdentitySecretHeader: "gateway-shared-secret", "X-Forwarded-For": "198.51.100.10",
	})
	if user.IsGuest || user.LoginName != "real-admin" || !strings.Contains(cookie, authCookieName+"=") {
		t.Fatalf("gateway with the secret rejected: %+v", user)
	}
}

func TestGatewayFeishuBridgeAndRequestUser(t *testing.T) {
	t.Setenv("AGENTFLOW_TRUST_IDENTITY_HEADERS", "true")
	t.Setenv("AGENTFLOW_IDENTITY_HEADER_SECRET", "gateway-shared-secret")
	t.Setenv("AGENTFLOW_AUTH_REQUIRED", "true")
	t.Setenv("FEISHU_APP_ID", "")
	t.Setenv("FEISHU_APP_SECRET", "")
	t.Setenv("WEBUDDY_FEISHU_APP_ID", "")
	t.Setenv("WEBUDDY_FEISHU_APP_SECRET", "")
	t.Setenv("AGENTFLOW_FEISHU_APP_ID", "")
	t.Setenv("AGENTFLOW_FEISHU_APP_SECRET", "")

	s, err := repo.OpenTest()
	if err != nil {
		t.Fatalf("open repo: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	srv := &Server{
		deps: &deps{repo: s, authClient: auth.NewClient(auth.Config{SessionSecret: "test-secret-123"})},
	}
	srv.auth = &authHandlers{deps: srv.deps}

	g := gin.New()
	g.GET("/api/auth/current", srv.auth.authCurrent)
	g.GET("/api/auth/feishu/status", srv.auth.feishuOAuthStatus)
	g.GET("/api/auth/feishu/login", srv.auth.feishuOAuthLogin)
	g.GET("/gateway-sso", srv.auth.gatewaySSOComplete)
	g.GET("/api/protected-check", func(c *gin.Context) {
		u, ok := srv.requestUser(c.Request, true)
		if !ok || u == nil {
			c.JSON(http.StatusUnauthorized, gin.H{"error": "unauthorized"})
			return
		}
		c.JSON(http.StatusOK, gin.H{"loginName": u.LoginName, "id": u.ID})
	})

	// 1. /api/auth/feishu/status reports enabled: true under gateway SSO mode.
	stReq := httptest.NewRequest(http.MethodGet, "/api/auth/feishu/status", nil)
	stRec := httptest.NewRecorder()
	g.ServeHTTP(stRec, stReq)
	if stRec.Code != http.StatusOK || !strings.Contains(stRec.Body.String(), `"enabled":true`) {
		t.Fatalf("feishu status unexpected: %d %s", stRec.Code, stRec.Body.String())
	}

	// 2. /api/auth/feishu/login clears invalid cookie and redirects to /gateway-sso.
	loginReq := httptest.NewRequest(http.MethodGet, "/api/auth/feishu/login?next=%2Fstart%3Fauto_pair%3D1", nil)
	loginReq.AddCookie(&http.Cookie{Name: authCookieName, Value: "stale-old-cookie"})
	loginRec := httptest.NewRecorder()
	g.ServeHTTP(loginRec, loginReq)
	if loginRec.Code != http.StatusFound || loginRec.Header().Get("Location") != "/gateway-sso?next=%2Fstart%3Fauto_pair%3D1" {
		t.Fatalf("feishu login redirect unexpected: %d loc=%q", loginRec.Code, loginRec.Header().Get("Location"))
	}
	if sc := loginRec.Header().Get("Set-Cookie"); !strings.Contains(sc, "Max-Age=0") {
		t.Fatalf("expected stale cookie to be cleared, got Set-Cookie=%q", sc)
	}

	// 3. /api/auth/current also clears invalid cookie.
	curReq := httptest.NewRequest(http.MethodGet, "/api/auth/current", nil)
	curReq.AddCookie(&http.Cookie{Name: authCookieName, Value: "stale-old-cookie"})
	curRec := httptest.NewRecorder()
	g.ServeHTTP(curRec, curReq)
	if sc := curRec.Header().Get("Set-Cookie"); !strings.Contains(sc, "Max-Age=0") {
		t.Fatalf("expected auth/current to clear stale cookie, got Set-Cookie=%q", sc)
	}

	// 4. /gateway-sso with valid gateway headers mints session cookie and redirects to next.
	ssoReq := httptest.NewRequest(http.MethodGet, "/gateway-sso?next=%2Fstart%3Fauto_pair%3D1", nil)
	ssoReq.RemoteAddr = "127.0.0.1:41000"
	ssoReq.Header.Set("Staffname", "liyibin")
	ssoReq.Header.Set(gatewayIdentitySecretHeader, "gateway-shared-secret")
	ssoRec := httptest.NewRecorder()
	g.ServeHTTP(ssoRec, ssoReq)
	if ssoRec.Code != http.StatusFound || ssoRec.Header().Get("Location") != "/start?auto_pair=1" {
		t.Fatalf("gateway-sso redirect unexpected: %d loc=%q", ssoRec.Code, ssoRec.Header().Get("Location"))
	}
	if sc := ssoRec.Header().Get("Set-Cookie"); !strings.Contains(sc, authCookieName+"=") || strings.Contains(sc, "Max-Age=0") {
		t.Fatalf("expected valid session cookie from gateway-sso, got Set-Cookie=%q", sc)
	}

	// 5. Protected routes using requestUser accept loopback gateway headers directly.
	protReq := httptest.NewRequest(http.MethodGet, "/api/protected-check", nil)
	protReq.RemoteAddr = "127.0.0.1:41001"
	protReq.Header.Set("Staffname", "liyibin")
	protReq.Header.Set(gatewayIdentitySecretHeader, "gateway-shared-secret")
	protRec := httptest.NewRecorder()
	g.ServeHTTP(protRec, protReq)
	if protRec.Code != http.StatusOK || !strings.Contains(protRec.Body.String(), `"loginName":"liyibin"`) {
		t.Fatalf("protected route rejected gateway headers: %d %s", protRec.Code, protRec.Body.String())
	}
}
