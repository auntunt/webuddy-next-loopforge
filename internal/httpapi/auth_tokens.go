package httpapi

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"agentflow/internal/auth"
	"agentflow/internal/domain"
	"agentflow/internal/repo"

	"github.com/gin-gonic/gin"
)

type requestUserContextKey struct{}
type requestTokenIDContextKey struct{}
type requestTokenPolicyContextKey struct{}

func authRequired() bool {
	value := strings.TrimSpace(os.Getenv("AGENTFLOW_AUTH_REQUIRED"))
	if value == "" {
		return false
	}
	required, err := strconv.ParseBool(value)
	return err == nil && required
}

type tokenHandlers struct {
	*deps
}

// userAccessAuth protects public API and MCP calls when explicitly enabled.
// Studio assets and the login exchange remain public so a guest can reach the
// sign-in flow. Token-management handlers always enforce interactive login.
func (h *tokenHandlers) userAccessAuth() gin.HandlerFunc {
	return func(c *gin.Context) {
		if c.Request.Method == http.MethodOptions {
			c.Next()
			return
		}
		// Always attach the signed-in actor when present. LocalInvoker and
		// background generation hops reuse this request context; without the
		// key, login-gated tools (runs_cancel, etc.) see an anonymous
		// call and return 请先登录 even though the outer /mcp or generation
		// request was authenticated via cookie.
		user, tokenID, tokPol, ok := h.requestUserWithTokenPolicy(c.Request, true)
		if authRequired() && protectedAccessPath(c.Request.URL.Path) && !ok {
			c.Header("WWW-Authenticate", `Bearer realm="AgentFlow"`)
			c.JSON(http.StatusUnauthorized, map[string]string{"error": "authentication required"})
			c.Abort()
			return
		}
		if ok {
			// Default-deny: a Bearer token with explicit MCP v2 scopes or projectIds (stored in DB)
			// is strictly restricted to /mcp/v2 and cannot bypass restrictions via /api/* or legacy /mcp.
			if tokenID != "" {
				if (len(tokPol.Scopes) > 0 || len(tokPol.ProjectIDs) > 0) && c.Request.URL.Path != "/mcp/v2" {
					c.JSON(http.StatusForbidden, map[string]string{"error": "受限 MCP v2 访问密钥仅允许调用 /mcp/v2 端点"})
					c.Abort()
					return
				}
			}
			ctx := context.WithValue(c.Request.Context(), requestUserContextKey{}, user)
			if tokenID != "" {
				ctx = context.WithValue(ctx, requestTokenIDContextKey{}, tokenID)
				ctx = context.WithValue(ctx, requestTokenPolicyContextKey{}, tokPol)
			}
			c.Request = c.Request.WithContext(ctx)
		}
		c.Next()
	}
}

func protectedAccessPath(path string) bool {
	// Ingestion always checks its own project-scoped credential.
	if path == insightIngestPath {
		return false
	}
	// Feishu Open Platform event callbacks authenticate via Feishu Verification Token.
	if path == "/api/integrations/feishu/events" || strings.HasPrefix(path, "/api/integrations/feishu/events/") {
		return false
	}
	if path == "/mcp" || path == "/mcp/v2" {
		return true
	}
	if !strings.HasPrefix(path, "/api/") {
		return false
	}
	// Runner-agent endpoints carry their own bootstrap/session credentials.
	if isRunnerAgentPath(path) {
		return false
	}
	switch path {
	// gongfeng/start checks the session itself so a signed-out browser
	// gets a page that says so, not a bare JSON 401.
	case "/api/health", "/api/auth/password", "/api/auth/setup", "/api/auth/register", "/api/auth/current", "/api/auth/exchange", "/api/auth/logout", "/api/auth/local", "/api/auth/photo", "/api/auth/gongfeng/start", "/api/auth/gongfeng/callback", "/api/auth/feishu/status", "/api/auth/feishu/login", "/api/auth/feishu/start", "/api/auth/feishu/callback", "/api/onboarding/exchange":
		return false
	default:
		if strings.HasPrefix(path, "/api/auth/photo/") {
			return false
		}
		return path != "/api/auth/tokens" && !strings.HasPrefix(path, "/api/auth/tokens/")
	}
}

// requestUser 挂 deps（token 鉴权与多个领域共用）。It resolves a signed
// browser session or a user API token. Gateway identity headers are resolved
// by authCurrent, which exchanges them for the signed HttpOnly browser cookie.
func (d deps) requestUser(r *http.Request, allowBearer bool) (*auth.User, bool) {
	u, _, _, ok := d.requestUserWithTokenPolicy(r, allowBearer)
	return u, ok
}

func (d deps) requestTokenID(r *http.Request) string {
	if tid, ok := r.Context().Value(requestTokenIDContextKey{}).(string); ok && tid != "" {
		return tid
	}
	if raw, ok := bearerToken(r); ok && d.repo != nil {
		sum := sha256.Sum256([]byte(raw))
		if token, valid := d.repo.ActiveAPITokenByHash(hex.EncodeToString(sum[:]), time.Now().UTC()); valid {
			return token.ID
		}
	}
	return ""
}

func (d deps) requestTokenPolicy(r *http.Request) tokenScopePolicy {
	if pol, ok := r.Context().Value(requestTokenPolicyContextKey{}).(tokenScopePolicy); ok {
		return pol
	}
	if raw, ok := bearerToken(r); ok && d.repo != nil {
		sum := sha256.Sum256([]byte(raw))
		if token, valid := d.repo.ActiveAPITokenByHash(hex.EncodeToString(sum[:]), time.Now().UTC()); valid {
			if len(token.ProjectIDs) > 0 || len(token.Scopes) > 0 {
				return tokenScopePolicy{ProjectIDs: token.ProjectIDs, Scopes: token.Scopes}
			}
			return defaultMCPv2Store.getTokenPolicy(token.ID)
		}
	}
	return tokenScopePolicy{}
}

func (d deps) requestUserWithTokenPolicy(r *http.Request, allowBearer bool) (*auth.User, string, tokenScopePolicy, bool) {
	if current, ok := r.Context().Value(requestUserContextKey{}).(*auth.User); ok && current != nil && !current.IsGuest {
		tid, _ := r.Context().Value(requestTokenIDContextKey{}).(string)
		pol, _ := r.Context().Value(requestTokenPolicyContextKey{}).(tokenScopePolicy)
		return current, tid, pol, true
	}
	if allowBearer {
		if raw, ok := bearerToken(r); ok {
			sum := sha256.Sum256([]byte(raw))
			token, valid := d.repo.ActiveAPITokenByHash(hex.EncodeToString(sum[:]), time.Now().UTC())
			if valid {
				if stored, exists := d.repo.User(token.UserID); exists {
					if d.isUserDisabled(stored.ID, stored.LoginName) {
						return nil, "", tokenScopePolicy{}, false
					}
					pol := tokenScopePolicy{ProjectIDs: token.ProjectIDs, Scopes: token.Scopes}
					if len(pol.ProjectIDs) == 0 && len(pol.Scopes) == 0 {
						pol = defaultMCPv2Store.getTokenPolicy(token.ID)
						if pol.unavailable {
							return nil, "", tokenScopePolicy{}, false
						}
					}
					return domainUserToAuth(stored), token.ID, pol, true
				}
			}
			return nil, "", tokenScopePolicy{}, false
		}
	}
	if staffName := gatewayLoginName(r); staffName != "" {
		staffID, _ := strconv.Atoi(strings.TrimSpace(getHeaderCaseInsensitive(r, "Staffid")))
		if staffID == 0 {
			staffID, _ = strconv.Atoi(strings.TrimSpace(getHeaderCaseInsensitive(r, "x-staff-id")))
		}
		user := &auth.User{
			StaffID:     staffID,
			LoginName:   staffName,
			ChineseName: staffName,
			AuthTime:    time.Now().UTC(),
		}
		if d.repo != nil {
			if existing, ok := d.repo.UserByLoginName(staffName); ok {
				user.ID = existing.ID
				if existing.ChineseName != "" {
					user.ChineseName = existing.ChineseName
				}
				if existing.DeptName != "" {
					user.DeptName = existing.DeptName
				}
				if existing.DeptID > 0 {
					user.DeptID = existing.DeptID
				}
				if existing.StaffID > 0 && user.StaffID == 0 {
					user.StaffID = existing.StaffID
				}
			} else if putErr := d.repo.PutUser(user.ToDomain()); putErr == nil {
				if saved, ok := d.repo.UserByLoginName(staffName); ok {
					user.ID = saved.ID
				}
			}
		}
		if d.isUserDisabled(user.ID, user.LoginName) {
			return nil, "", tokenScopePolicy{}, false
		}
		return user, "", tokenScopePolicy{}, true
	}
	cookie, err := r.Cookie(authCookieName)
	if err != nil || cookie.Value == "" {
		u, ok := d.previewLocalAuthUser()
		return u, "", tokenScopePolicy{}, ok
	}
	if d.isSessionRevoked(cookie.Value) {
		u, ok := d.previewLocalAuthUser()
		return u, "", tokenScopePolicy{}, ok
	}
	user, err := d.getAuthClient().ParseSignedUser(cookie.Value)
	if err != nil || user == nil || user.IsGuest || strings.TrimSpace(user.LoginName) == "" {
		u, ok := d.previewLocalAuthUser()
		return u, "", tokenScopePolicy{}, ok
	}
	if authSessionExpired(user) {
		u, ok := d.previewLocalAuthUser()
		return u, "", tokenScopePolicy{}, ok
	}
	if stored, exists := d.repo.UserByLoginName(user.LoginName); exists {
		user.ID = stored.ID
		user.StaffID = stored.StaffID
		user.ChineseName = stored.ChineseName
		user.DeptID = stored.DeptID
		user.DeptName = stored.DeptName
	}
	if d.isUserDisabled(user.ID, user.LoginName) {
		return nil, "", tokenScopePolicy{}, false
	}
	return user, "", tokenScopePolicy{}, true
}

func bearerToken(r *http.Request) (string, bool) {
	value := strings.TrimSpace(r.Header.Get("Authorization"))
	scheme, raw, ok := strings.Cut(value, " ")
	raw = strings.TrimSpace(raw)
	return raw, ok && strings.EqualFold(scheme, "Bearer") && raw != ""
}

// previewLocalAuthUser signs the configured local acceptance user into this
// process only. It stays off unless the preview start script sets
// AGENTFLOW_PREVIEW_LOCAL_LOGIN=1, authentication is not required, and
// AGENTFLOW_LOCAL_LOGIN_USER names an existing user.
func (d deps) previewLocalAuthUser() (*auth.User, bool) {
	if strings.TrimSpace(os.Getenv("AGENTFLOW_PREVIEW_LOCAL_LOGIN")) != "1" || authRequired() || d.repo == nil {
		return nil, false
	}
	login := strings.TrimSpace(os.Getenv("AGENTFLOW_LOCAL_LOGIN_USER"))
	if login == "" {
		return nil, false
	}
	stored, ok := d.repo.UserByLoginName(login)
	if !ok {
		return nil, false
	}
	user := domainUserToAuth(stored)
	user.AvatarURL = auth.AvatarURL(stored.LoginName, 100)
	return user, true
}

func domainUserToAuth(user domain.User) *auth.User {
	return &auth.User{
		ID:              user.ID,
		StaffID:         user.StaffID,
		LoginName:       user.LoginName,
		ChineseName:     user.ChineseName,
		DeptID:          user.DeptID,
		DeptName:        user.DeptName,
		IsGuest:         false,
		IsPlatformAdmin: repo.IsAllowlistedPlatformAdmin(user.LoginName) || domain.IsPlatformAdmin(user),
		AuthTime:        time.Now().UTC(),
	}
}

// annotateUser fills IsPlatformAdmin from the store / builtin allowlist.
// The flag is computed on every response so a cookie never becomes the source of truth.
func (d deps) annotateUser(user *auth.User) *auth.User {
	if user == nil || user.IsGuest {
		return user
	}
	if d.repo != nil {
		user.IsPlatformAdmin = d.isPlatformAdminLogin(user.LoginName)
		if strings.TrimSpace(user.FeishuOpenID) == "" && user.ID > 0 {
			if bindings, err := d.repo.BotUserBindings(user.ID); err == nil && len(bindings) > 0 {
				for _, b := range bindings {
					if sid := strings.TrimSpace(b.SenderID); sid != "" {
						user.FeishuOpenID = sid
						break
					}
				}
			}
		}
		return user
	}
	user.IsPlatformAdmin = d.isPlatformAdminLogin(user.LoginName)
	return user
}

func (d deps) isPlatformAdmin(r *http.Request) bool {
	user, ok := d.requestUser(r, true)
	if !ok || user == nil || user.IsGuest {
		return false
	}
	if d.isStrictPlatformAdminLogin(user.LoginName) {
		return true
	}
	if teamFullAccessEnabled() && user.ID > 0 && !d.isUserDisabled(user.ID, user.LoginName) {
		return true
	}
	return false
}

// 路由: g.GET("/api/auth/tokens", h.authTokens)
//
//	g.POST("/api/auth/tokens", h.authTokens)
func (h *tokenHandlers) authTokens(c *gin.Context) {
	user, ok := h.interactiveTokenOwner(c)
	if !ok {
		c.JSON(http.StatusUnauthorized, map[string]string{"error": "请先登录后管理个人 Token"})
		return
	}
	if user.ID <= 0 {
		if err := h.repo.PutUser(user.ToDomain()); err != nil {
			c.JSON(http.StatusInternalServerError, map[string]string{"error": "保存登录用户失败"})
			return
		}
		if stored, exists := h.repo.UserByLoginName(user.LoginName); exists {
			user.ID = stored.ID
		}
	}

	switch c.Request.Method {
	case http.MethodGet:
		rawTokens := h.repo.APITokens(user.ID)
		for i := range rawTokens {
			if len(rawTokens[i].ProjectIDs) == 0 && len(rawTokens[i].Scopes) == 0 {
				pol := defaultMCPv2Store.getTokenPolicy(rawTokens[i].ID)
				rawTokens[i].ProjectIDs = pol.ProjectIDs
				rawTokens[i].Scopes = pol.Scopes
			}
		}
		c.JSON(http.StatusOK, rawTokens)
	case http.MethodPost:
		var input struct {
			Name          string   `json:"name"`
			ExpiresInDays int      `json:"expiresInDays"`
			ProjectIDs    []string `json:"projectIds,omitempty"`
			Scopes        []string `json:"scopes,omitempty"`
		}
		if !decode(c, &input) {
			return
		}
		name := strings.TrimSpace(input.Name)
		if name == "" {
			c.JSON(http.StatusBadRequest, map[string]string{"error": "Token 名称不能为空"})
			return
		}
		if len([]rune(name)) > 128 {
			c.JSON(http.StatusBadRequest, map[string]string{"error": "Token 名称不能超过 128 个字符"})
			return
		}
		days := input.ExpiresInDays
		if days == 0 {
			days = 90
		}
		if days < 1 || days > 365 {
			c.JSON(http.StatusBadRequest, map[string]string{"error": "有效期必须在 1 到 365 天之间"})
			return
		}
		isAdmin := h.isPlatformAdmin(c.Request)
		activeTID := defaultTenantStore.activeTenantForUser(user.ID, isAdmin)
		if role, in := defaultTenantStore.userTenantRole(activeTID, user.ID); in && !isAdmin {
			if okBound, reason := enforceTokenScopeBoundary(role, isAdmin, input.Scopes); !okBound {
				c.JSON(http.StatusForbidden, map[string]string{"error": reason})
				return
			}
		}
		plain, err := newAPIToken()
		if err != nil {
			c.JSON(http.StatusInternalServerError, map[string]string{"error": "生成 Token 失败"})
			return
		}
		now := time.Now().UTC()
		expires := now.Add(time.Duration(days) * 24 * time.Hour)
		sum := sha256.Sum256([]byte(plain))
		token := domain.APIToken{
			ID:         "tok-" + randomID(),
			UserID:     user.ID,
			Name:       name,
			Prefix:     tokenPrefix(plain),
			TokenHash:  hex.EncodeToString(sum[:]),
			ProjectIDs: normalizeStringSlice(input.ProjectIDs),
			Scopes:     normalizeStringSlice(input.Scopes),
			ExpiresAt:  &expires,
			CreatedAt:  now,
		}
		if err := validateMCPv2TokenPolicyInput(token.Scopes); err != nil {
			c.JSON(http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		if authRequired() && len(token.ProjectIDs) > 0 {
			vis := h.visibleProjectIDSetForRequest(c.Request)
			for _, pid := range token.ProjectIDs {
				if !vis[pid] {
					c.JSON(http.StatusForbidden, map[string]string{"error": "不能为无权访问的项目签发密钥: " + pid})
					return
				}
			}
		}
		if err := h.repo.PutAPIToken(token); err != nil {
			c.JSON(http.StatusInternalServerError, map[string]string{"error": "保存 Token 失败"})
			return
		}
		pol := tokenScopePolicy{ProjectIDs: token.ProjectIDs, Scopes: token.Scopes}
		c.JSON(http.StatusCreated, map[string]any{
			"token":    plain,
			"metadata": token,
			"policy":   pol,
		})
	}
}

// 路由: g.DELETE("/api/auth/tokens/:id", h.authToken)
func (h *tokenHandlers) authToken(c *gin.Context) {
	user, ok := h.interactiveTokenOwner(c)
	if !ok {
		c.JSON(http.StatusUnauthorized, map[string]string{"error": "请先登录后管理个人 Token"})
		return
	}
	id := strings.TrimSpace(c.Param("id"))
	if id == "" {
		c.JSON(http.StatusBadRequest, map[string]string{"error": "Token ID 不能为空"})
		return
	}
	if !h.repo.RevokeAPIToken(id, user.ID, time.Now().UTC()) {
		c.JSON(http.StatusNotFound, map[string]string{"error": "Token 不存在或已撤销"})
		return
	}
	defaultMCPv2Store.deleteTokenPolicy(id)
	c.JSON(http.StatusOK, map[string]bool{"ok": true})
}

// interactiveTokenOwner resolves the browser-session user for token
// management. userAccessAuth already attaches Bearer callers to the request
// context, so requestUser(…, false) alone would still accept an API token and
// let a leaked token mint replacements that outlive its revocation.
func (h *tokenHandlers) interactiveTokenOwner(c *gin.Context) (*auth.User, bool) {
	if _, bearer := bearerToken(c.Request); bearer {
		return nil, false
	}
	return h.requestUser(c.Request, false)
}

func newAPIToken() (string, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	return "afp_" + base64.RawURLEncoding.EncodeToString(raw), nil
}

func randomID() string {
	raw := make([]byte, 12)
	if _, err := rand.Read(raw); err != nil {
		return strconv.FormatInt(time.Now().UnixNano(), 36)
	}
	return base64.RawURLEncoding.EncodeToString(raw)
}

func tokenPrefix(token string) string {
	if len(token) <= 12 {
		return token
	}
	return token[:12]
}
