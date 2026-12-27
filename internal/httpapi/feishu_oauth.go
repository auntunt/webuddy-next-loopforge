package httpapi

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"agentflow/internal/auth"
	"agentflow/internal/domain"

	"github.com/gin-gonic/gin"
)

const (
	defaultFeishuBaseURL     = "https://open.feishu.cn"
	defaultFeishuAuthBaseURL = "https://accounts.feishu.cn"
	defaultLarkAuthBaseURL   = "https://accounts.larksuite.com"
	feishuOAuthStateTTL      = 10 * time.Minute
	feishuLoginPath          = "/api/auth/feishu/login"
	feishuCallbackPath       = "/api/auth/feishu/callback"
)

type feishuOAuthConfig struct {
	AppID       string
	AppSecret   string
	BaseURL     string
	AuthBaseURL string
	Scope       string
	RedirectURI string
}

func (c feishuOAuthConfig) Enabled() bool {
	return c.AppID != "" && c.AppSecret != ""
}

func (c feishuOAuthConfig) authorizeURL(state string) string {
	q := url.Values{}
	q.Set("client_id", c.AppID)
	q.Set("redirect_uri", c.RedirectURI)
	q.Set("response_type", "code")
	q.Set("state", state)
	if c.Scope != "" {
		q.Set("scope", c.Scope)
	}
	return c.AuthBaseURL + "/open-apis/authen/v1/authorize?" + q.Encode()
}

type feishuOAuthUserInfo struct {
	OpenID          string
	UnionID         string
	UserID          string
	Name            string
	EnName          string
	Email           string
	EnterpriseEmail string
	AvatarURL       string
}

type feishuOAuthStateEntry struct {
	next      string
	createdAt time.Time
}

type feishuOAuthStateStore struct {
	mu      sync.Mutex
	nowFn   func() time.Time
	ttl     time.Duration
	entries map[string]feishuOAuthStateEntry
}

func newFeishuOAuthStateStore() *feishuOAuthStateStore {
	return &feishuOAuthStateStore{
		nowFn:   func() time.Time { return time.Now().UTC() },
		ttl:     feishuOAuthStateTTL,
		entries: make(map[string]feishuOAuthStateEntry),
	}
}

var defaultFeishuOAuthStates = newFeishuOAuthStateStore()

func (s *feishuOAuthStateStore) now() time.Time {
	if s != nil && s.nowFn != nil {
		return s.nowFn().UTC()
	}
	return time.Now().UTC()
}

func (s *feishuOAuthStateStore) purgeLocked(now time.Time) {
	for k, e := range s.entries {
		if now.Sub(e.createdAt) > s.ttl {
			delete(s.entries, k)
		}
	}
}

func (s *feishuOAuthStateStore) issue(next string) (string, error) {
	raw := make([]byte, 24)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	state := hex.EncodeToString(raw)
	now := s.now()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.entries == nil {
		s.entries = make(map[string]feishuOAuthStateEntry)
	}
	s.purgeLocked(now)
	s.entries[state] = feishuOAuthStateEntry{
		next:      safeFeishuNext(next),
		createdAt: now,
	}
	return state, nil
}

func (s *feishuOAuthStateStore) consume(state string) (feishuOAuthStateEntry, bool) {
	state = strings.TrimSpace(state)
	if state == "" {
		return feishuOAuthStateEntry{}, false
	}
	now := s.now()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.entries == nil {
		return feishuOAuthStateEntry{}, false
	}
	s.purgeLocked(now)
	entry, ok := s.entries[state]
	if !ok {
		return feishuOAuthStateEntry{}, false
	}
	delete(s.entries, state)
	if now.Sub(entry.createdAt) > s.ttl {
		return feishuOAuthStateEntry{}, false
	}
	return entry, true
}

func (d deps) getFeishuOAuthStates() *feishuOAuthStateStore {
	if d.feishuStates != nil {
		return d.feishuStates
	}
	return defaultFeishuOAuthStates
}

func firstFeishuEnv(keys ...string) string {
	for _, k := range keys {
		if v := strings.TrimSpace(os.Getenv(k)); v != "" {
			return v
		}
	}
	return ""
}

func trimTrailingSlashes(s string) string {
	return strings.TrimRight(strings.TrimSpace(s), "/")
}

func firstNonEmptyTrimmed(values ...string) string {
	for _, v := range values {
		if trimmed := strings.TrimSpace(v); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

// resolveFeishuOAuthConfig resolves Feishu OAuth credentials and endpoints:
// Priority 1: environment variables.
// Priority 2: zero-config fallback to any enabled feishu_app notification bot with stored secret.
func (d deps) resolveFeishuOAuthConfig(r *http.Request) feishuOAuthConfig {
	appID := firstFeishuEnv("FEISHU_APP_ID", "WEBUDDY_FEISHU_APP_ID", "AGENTFLOW_FEISHU_APP_ID")
	appSecret := firstFeishuEnv("FEISHU_APP_SECRET", "WEBUDDY_FEISHU_APP_SECRET", "AGENTFLOW_FEISHU_APP_SECRET")
	if appID == "" || appSecret == "" {
		appID, appSecret = "", ""
		if d.repo != nil {
			var fallbackID, fallbackSecret string
			for _, p := range d.repo.Projects() {
				bots, err := d.repo.NotificationBots(p.ID)
				if err != nil {
					continue
				}
				for _, b := range bots {
					if !b.Enabled || b.NormalizedProvider() != domain.BotProviderFeishuApp {
						continue
					}
					botAppID := strings.TrimSpace(b.BotID)
					if botAppID == "" {
						continue
					}
					secret, err := d.repo.BotCredential(b.ID)
					if err != nil || strings.TrimSpace(secret) == "" {
						continue
					}
					secret = strings.TrimSpace(secret)
					if b.InteractionEnabled {
						appID, appSecret = botAppID, secret
						break
					}
					if fallbackID == "" {
						fallbackID, fallbackSecret = botAppID, secret
					}
				}
				if appID != "" && appSecret != "" {
					break
				}
			}
			if (appID == "" || appSecret == "") && fallbackID != "" && fallbackSecret != "" {
				appID, appSecret = fallbackID, fallbackSecret
			}
		}
	}

	baseURL := trimTrailingSlashes(firstFeishuEnv("FEISHU_BASE_URL", "WEBUDDY_FEISHU_BASE_URL"))
	if baseURL == "" {
		baseURL = defaultFeishuBaseURL
	}
	authBaseURL := trimTrailingSlashes(firstFeishuEnv("FEISHU_AUTH_BASE_URL", "WEBUDDY_FEISHU_AUTH_BASE_URL"))
	if authBaseURL == "" {
		if strings.Contains(strings.ToLower(baseURL), "larksuite") {
			authBaseURL = defaultLarkAuthBaseURL
		} else {
			authBaseURL = defaultFeishuAuthBaseURL
		}
	}
	scope := firstFeishuEnv("FEISHU_LOGIN_SCOPE", "WEBUDDY_FEISHU_LOGIN_SCOPE")

	redirectURI := firstFeishuEnv("FEISHU_REDIRECT_URI", "WEBUDDY_FEISHU_REDIRECT_URI")
	if redirectURI == "" {
		if pub := trimTrailingSlashes(firstFeishuEnv("PUBLIC_BASE_URL", "WEBUDDY_PUBLIC_URL")); pub != "" {
			redirectURI = pub + feishuCallbackPath
		} else if origin := trimTrailingSlashes(requestOriginURL(r)); origin != "" {
			redirectURI = origin + feishuCallbackPath
		} else {
			redirectURI = feishuCallbackPath
		}
	}

	return feishuOAuthConfig{
		AppID:       appID,
		AppSecret:   appSecret,
		BaseURL:     baseURL,
		AuthBaseURL: authBaseURL,
		Scope:       scope,
		RedirectURI: redirectURI,
	}
}

func (d deps) feishuOAuthEnabled() bool {
	return d.resolveFeishuOAuthConfig(nil).Enabled()
}

// safeFeishuNext validates the post-login redirect target.
// Accepts only site-relative paths starting with "/" (excluding "//", "/\", "/api/", "\r\n", and "/login.html").
func safeFeishuNext(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return "/"
	}
	if !strings.HasPrefix(p, "/") || strings.HasPrefix(p, "//") || strings.HasPrefix(p, "/\\") {
		return "/"
	}
	if strings.ContainsAny(p, "\r\n") {
		return "/"
	}
	if p == "/api" || strings.HasPrefix(p, "/api/") {
		return "/"
	}
	if p == "/login.html" || strings.HasPrefix(p, "/login.html?") || strings.HasPrefix(p, "/login.html#") {
		return "/"
	}
	u, err := url.Parse(p)
	if err != nil || u.Scheme != "" || u.Host != "" {
		return "/"
	}
	if u.Path == "/login.html" || u.Path == "/api" || strings.HasPrefix(u.Path, "/api/") {
		return "/"
	}
	return p
}

func feishuFailTarget(next, msg string) string {
	base := "/login.html"
	if next == "/start" || strings.HasPrefix(next, "/start?") {
		base = "/start"
	}
	return base + "?login_error=" + url.QueryEscape(msg)
}

// feishuOAuthTokenResp mirrors Feishu's authen/v2/oauth/token response, tolerating
// both flat OAuth2 error payloads and Feishu {code,msg} envelopes.
type feishuOAuthTokenResp struct {
	Code             int    `json:"code"`
	Msg              string `json:"msg"`
	Error            string `json:"error"`
	ErrorDescription string `json:"error_description"`
	AccessToken      string `json:"access_token"`
}

// feishuUserInfoResp mirrors Feishu's authen/v1/user_info response.
type feishuUserInfoResp struct {
	Code int    `json:"code"`
	Msg  string `json:"msg"`
	Data struct {
		OpenID          string `json:"open_id"`
		UnionID         string `json:"union_id"`
		UserID          string `json:"user_id"`
		Name            string `json:"name"`
		EnName          string `json:"en_name"`
		Email           string `json:"email"`
		EnterpriseEmail string `json:"enterprise_email"`
		AvatarURL       string `json:"avatar_url"`
	} `json:"data"`
}

func feishuDoJSON(ctx context.Context, hc *http.Client, method, fullURL, bearer string, body, out any) (int, error) {
	if hc == nil {
		hc = &http.Client{Timeout: 15 * time.Second}
	}
	var reader io.Reader = http.NoBody
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return 0, err
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, fullURL, reader)
	if err != nil {
		return 0, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json; charset=utf-8")
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	resp, err := hc.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 500 {
		return resp.StatusCode, fmt.Errorf("feishu: http status %d", resp.StatusCode)
	}
	rawResp, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return resp.StatusCode, err
	}
	if err := json.Unmarshal(rawResp, out); err != nil {
		return resp.StatusCode, fmt.Errorf("feishu: decode response (status=%d): %w", resp.StatusCode, err)
	}
	return resp.StatusCode, nil
}

func exchangeFeishuOAuthUser(ctx context.Context, hc *http.Client, cfg feishuOAuthConfig, code string) (feishuOAuthUserInfo, error) {
	var tok feishuOAuthTokenResp
	status, err := feishuDoJSON(ctx, hc, http.MethodPost,
		cfg.BaseURL+"/open-apis/authen/v2/oauth/token", "",
		map[string]string{
			"grant_type":    "authorization_code",
			"client_id":     cfg.AppID,
			"client_secret": cfg.AppSecret,
			"code":          code,
			"redirect_uri":  cfg.RedirectURI,
		}, &tok)
	if err != nil {
		return feishuOAuthUserInfo{}, err
	}
	accessToken := strings.TrimSpace(tok.AccessToken)
	if tok.Error != "" || tok.Code != 0 || accessToken == "" {
		msg := strings.TrimSpace(tok.Msg)
		if tok.Error != "" {
			msg = strings.TrimSpace(tok.Error)
			if desc := strings.TrimSpace(tok.ErrorDescription); desc != "" {
				msg += ": " + desc
			}
		}
		if msg == "" {
			msg = fmt.Sprintf("http status %d (empty access_token)", status)
		}
		return feishuOAuthUserInfo{}, fmt.Errorf("feishu oauth token error (code=%d): %s", tok.Code, msg)
	}

	var infoResp feishuUserInfoResp
	if _, err := feishuDoJSON(ctx, hc, http.MethodGet,
		cfg.BaseURL+"/open-apis/authen/v1/user_info", accessToken, nil, &infoResp); err != nil {
		return feishuOAuthUserInfo{}, err
	}
	if infoResp.Code != 0 {
		return feishuOAuthUserInfo{}, fmt.Errorf("feishu user_info error code=%d msg=%q", infoResp.Code, infoResp.Msg)
	}
	openID := strings.TrimSpace(infoResp.Data.OpenID)
	if openID == "" {
		return feishuOAuthUserInfo{}, errors.New("feishu: user_info returned no open_id")
	}
	return feishuOAuthUserInfo{
		OpenID:          openID,
		UnionID:         strings.TrimSpace(infoResp.Data.UnionID),
		UserID:          strings.TrimSpace(infoResp.Data.UserID),
		Name:            strings.TrimSpace(infoResp.Data.Name),
		EnName:          strings.TrimSpace(infoResp.Data.EnName),
		Email:           strings.TrimSpace(infoResp.Data.Email),
		EnterpriseEmail: strings.TrimSpace(infoResp.Data.EnterpriseEmail),
		AvatarURL:       strings.TrimSpace(infoResp.Data.AvatarURL),
	}, nil
}

// GET /api/auth/feishu/status
func (h *authHandlers) feishuOAuthStatus(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	cfg := h.resolveFeishuOAuthConfig(c.Request)
	c.JSON(http.StatusOK, gin.H{
		"enabled":     cfg.Enabled() || trustGatewayIdentityHeaders(),
		"appId":       cfg.AppID,
		"loginUrl":    feishuLoginPath,
		"redirectUri": cfg.RedirectURI,
	})
}

func (h *authHandlers) hasValidAuthCookie(r *http.Request) bool {
	cookie, err := r.Cookie(authCookieName)
	if err != nil || cookie == nil || cookie.Value == "" {
		return false
	}
	if h.isSessionRevoked(cookie.Value) {
		return false
	}
	user, err := h.getAuthClient().ParseSignedUser(cookie.Value)
	return err == nil && user != nil && !user.IsGuest && !authSessionExpired(user)
}

// GET /api/auth/feishu/login and alias GET /api/auth/feishu/start
func (h *authHandlers) feishuOAuthLogin(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	next := safeFeishuNext(c.Query("next"))
	cfg := h.resolveFeishuOAuthConfig(c.Request)
	if !cfg.Enabled() {
		if trustGatewayIdentityHeaders() {
			if !h.hasValidAuthCookie(c.Request) {
				h.clearAuthCookie(c.Writer, c.Request)
			}
			c.Redirect(http.StatusFound, "/gateway-sso?next="+url.QueryEscape(next))
			return
		}
		c.Redirect(http.StatusFound, feishuFailTarget(next, "飞书登录尚未配置，请联系管理员配置飞书应用。"))
		return
	}
	state, err := h.getFeishuOAuthStates().issue(next)
	if err != nil {
		log.Printf("[feishu-oauth] issue state failed: %v", err)
		c.Redirect(http.StatusFound, feishuFailTarget(next, "无法启动飞书登录，请重试。"))
		return
	}
	c.Redirect(http.StatusFound, cfg.authorizeURL(state))
}

// GET /gateway-sso completes login behind an authenticating reverse proxy
// (e.g. Nginx auth_request -> feishu-sso injecting Staffname + gateway secret).
func (h *authHandlers) gatewaySSOComplete(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	next := safeFeishuNext(c.Query("next"))
	if next == "" {
		next = "/"
	}
	if staffName := gatewayLoginName(c.Request); staffName != "" {
		user := &auth.User{
			LoginName:   staffName,
			ChineseName: staffName,
			AuthTime:    time.Now().UTC(),
		}
		h.syncAuthUserRecord(user, "gateway")
		if h.isUserDisabled(user.ID, user.LoginName) {
			h.clearAuthCookie(c.Writer, c.Request)
			c.Redirect(http.StatusFound, feishuFailTarget(next, "账号已被停用，请联系管理员"))
			return
		}
		if strings.TrimSpace(user.AvatarURL) == "" {
			user.AvatarURL = auth.AvatarURL(user.LoginName, 100)
		}
		if token, signErr := h.getAuthClient().SignUser(user); signErr == nil && token != "" {
			h.setAuthCookie(c.Writer, c.Request, token)
		}
		c.Redirect(http.StatusFound, next)
		return
	}
	if cookie, err := c.Request.Cookie(authCookieName); err == nil && cookie != nil && cookie.Value != "" && !h.isSessionRevoked(cookie.Value) {
		if user, parseErr := h.getAuthClient().ParseSignedUser(cookie.Value); parseErr == nil && user != nil && !user.IsGuest && !authSessionExpired(user) {
			h.syncAuthUserRecord(user, "cookie")
			if !h.isUserDisabled(user.ID, user.LoginName) {
				if token, signErr := h.getAuthClient().SignUser(user); signErr == nil && token != "" {
					h.setAuthCookie(c.Writer, c.Request, token)
				}
				c.Redirect(http.StatusFound, next)
				return
			}
		}
	}
	h.clearAuthCookie(c.Writer, c.Request)
	c.Redirect(http.StatusFound, feishuFailTarget(next, "飞书网关登录未完成，请重新登录。"))
}

// GET /api/auth/feishu/callback
func (h *authHandlers) feishuOAuthCallback(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	cfg := h.resolveFeishuOAuthConfig(c.Request)
	stateParam := strings.TrimSpace(c.Query("state"))
	entry, ok := h.getFeishuOAuthStates().consume(stateParam)
	if !ok {
		if !cfg.Enabled() {
			c.Redirect(http.StatusFound, feishuFailTarget("", "飞书登录尚未配置，请联系管理员配置飞书应用。"))
			return
		}
		c.Redirect(http.StatusFound, feishuFailTarget("", "登录链接已过期或无效，请重新点击飞书登录。"))
		return
	}
	next := safeFeishuNext(entry.next)
	if !cfg.Enabled() {
		c.Redirect(http.StatusFound, feishuFailTarget(next, "飞书登录尚未配置，请联系管理员配置飞书应用。"))
		return
	}
	if errParam := strings.TrimSpace(c.Query("error")); errParam != "" {
		log.Printf("[feishu-oauth] authorization declined: error=%s", errParam)
		c.Redirect(http.StatusFound, feishuFailTarget(next, "飞书登录已取消，请重试。"))
		return
	}
	code := strings.TrimSpace(c.Query("code"))
	if code == "" {
		c.Redirect(http.StatusFound, feishuFailTarget(next, "飞书没有返回登录信息，请重试。"))
		return
	}

	ctx, cancel := context.WithTimeout(c.Request.Context(), 15*time.Second)
	defer cancel()
	info, err := exchangeFeishuOAuthUser(ctx, nil, cfg, code)
	if err != nil {
		log.Printf("[feishu-oauth] code exchange failed: %v", err)
		c.Redirect(http.StatusFound, feishuFailTarget(next, "飞书登录失败，请重试。"))
		return
	}

	registerMu.Lock()
	u, err := h.resolveOrCreateFeishuUserLocked(cfg.AppID, info)
	registerMu.Unlock()
	if err != nil {
		log.Printf("[feishu-oauth] resolve/create user failed for open_id=%s: %v", info.OpenID, err)
		c.Redirect(http.StatusFound, feishuFailTarget(next, "创建或同步登录账号失败，请重试。"))
		return
	}
	if h.isUserDisabled(u.ID, u.LoginName) {
		c.Redirect(http.StatusFound, feishuFailTarget(next, "账号已被停用，请联系管理员。"))
		return
	}

	authUser := domainUserToAuth(u)
	authUser.FeishuOpenID = info.OpenID
	authUser.FeishuUnionID = info.UnionID
	authUser.FeishuUserID = info.UserID
	authUser.FeishuEmail = firstNonEmptyTrimmed(info.EnterpriseEmail, info.Email)
	if info.AvatarURL != "" {
		authUser.AvatarURL = info.AvatarURL
	} else {
		authUser.AvatarURL = auth.AvatarURL(u.LoginName, 100)
	}
	h.annotateUser(authUser)

	log.Printf("[feishu-oauth] login ok user_id=%d login=%s name=%s open_id=%s union_id=%s feishu_user_id=%s",
		u.ID, u.LoginName, u.ChineseName, info.OpenID, info.UnionID, info.UserID)

	token, err := h.getAuthClient().SignUser(authUser)
	if err != nil {
		log.Printf("[feishu-oauth] sign user failed: %v", err)
		c.Redirect(http.StatusFound, feishuFailTarget(next, "签发登录会话失败，请重试。"))
		return
	}
	h.setAuthCookie(c.Writer, c.Request, token)
	c.Redirect(http.StatusFound, next)
}

func (h *authHandlers) resolveOrCreateFeishuUserLocked(appID string, info feishuOAuthUserInfo) (domain.User, error) {
	if h.repo == nil {
		return domain.User{}, errors.New("repository unavailable")
	}
	var u domain.User
	var found bool
	var created bool

	// 1. Existing BotUserBinding for (appID, open_id).
	if binding, err := h.repo.BotUserBinding(appID, info.OpenID); err == nil && binding.UserID > 0 {
		if existing, ok := h.repo.User(binding.UserID); ok && existing.ID > 0 {
			u = existing
			found = true
		}
	}

	// 2. Link to existing Webuddy user matching email local-part if not already bound to another open_id under appID.
	emailLocal := feishuEmailLocalPart(info.EnterpriseEmail, info.Email)
	if !found && emailLocal != "" {
		if existing, ok := h.repo.UserByLoginName(emailLocal); ok && existing.ID > 0 {
			bindings, err := h.repo.BotUserBindings(existing.ID)
			if err != nil {
				return domain.User{}, err
			}
			boundToOther := false
			for _, b := range bindings {
				if b.BotID == appID && strings.TrimSpace(b.SenderID) != "" && b.SenderID != info.OpenID {
					boundToOther = true
					break
				}
			}
			if !boundToOther {
				u = existing
				found = true
			}
		}
	}

	// 3. Create new Webuddy user cleanly with zero extra permission/employee-table gates.
	if !found {
		isFirst := len(h.repo.Users()) == 0
		login := h.chooseFeishuLoginNameLocked(info.OpenID, emailLocal)
		chineseName := firstNonEmptyTrimmed(info.Name, info.EnName, login)
		if err := h.repo.PutUser(domain.User{
			LoginName:   login,
			ChineseName: chineseName,
		}); err != nil {
			return domain.User{}, err
		}
		saved, ok := h.repo.UserByLoginName(login)
		if !ok || saved.ID <= 0 {
			return domain.User{}, errors.New("could not read created feishu user")
		}
		u = saved
		created = true
		isAdmin := h.isPlatformAdminLogin(u.LoginName)
		if isAdmin || isFirst {
			defaultTenantStore.ensureUserInDefaultTenant(u.ID, isAdmin)
		} else {
			defaultTenantStore.ensurePersonalTenantForUser(u.ID, u.LoginName)
		}
		h.joinWelcomeProject(u.ID)
	}

	// 4. Refresh blank or fallback ChineseName on existing user when Feishu supplies a real display name.
	if !created && info.Name != "" && (strings.TrimSpace(u.ChineseName) == "" || strings.TrimSpace(u.ChineseName) == u.LoginName) {
		u.ChineseName = info.Name
		if putErr := h.repo.PutUser(u); putErr != nil {
			log.Printf("[feishu-oauth] update chineseName for user %s failed: %v", u.LoginName, putErr)
		} else if refreshed, ok := h.repo.User(u.ID); ok {
			u = refreshed
		}
	}

	// 5. Idempotently bind (appID, open_id) -> u.ID.
	if _, err := h.repo.UpsertBotUserBinding(appID, info.OpenID, u.ID, time.Now().UTC()); err != nil {
		return domain.User{}, err
	}
	return u, nil
}

func sanitizeFeishuLoginChars(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range strings.TrimSpace(s) {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '.' || r == '-' {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func feishuEmailLocalPart(enterpriseEmail, email string) string {
	for _, raw := range []string{enterpriseEmail, email} {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		local, domainPart, ok := strings.Cut(raw, "@")
		if !ok || strings.TrimSpace(local) == "" || strings.TrimSpace(domainPart) == "" {
			continue
		}
		cleaned := strings.ToLower(sanitizeFeishuLoginChars(local))
		cleaned = strings.TrimLeft(cleaned, "_.-")
		if len(cleaned) > 64 {
			cleaned = cleaned[:64]
		}
		if loginPattern.MatchString(cleaned) {
			return cleaned
		}
	}
	return ""
}

func feishuFallbackLoginBase(openID string) string {
	cleaned := strings.ToLower(sanitizeFeishuLoginChars(openID))
	if len(cleaned) > 12 {
		cleaned = cleaned[len(cleaned)-12:]
	}
	if cleaned == "" {
		cleaned = "user"
	}
	return "feishu_" + cleaned
}

func (h *authHandlers) chooseFeishuLoginNameLocked(openID, emailLocal string) string {
	if emailLocal != "" && loginPattern.MatchString(emailLocal) {
		if _, taken := h.repo.UserByLoginName(emailLocal); !taken {
			return emailLocal
		}
	}
	base := feishuFallbackLoginBase(openID)
	if _, taken := h.repo.UserByLoginName(base); !taken {
		return base
	}
	for i := 2; i < 10000; i++ {
		cand := fmt.Sprintf("%s_%d", base, i)
		if _, taken := h.repo.UserByLoginName(cand); !taken {
			return cand
		}
	}
	return fmt.Sprintf("%s_%d", base, time.Now().UnixNano())
}
