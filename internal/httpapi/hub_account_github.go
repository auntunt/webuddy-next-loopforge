package httpapi

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/repo"

	"github.com/gin-gonic/gin"
)

var safeGitHubSlugRe = regexp.MustCompile(`[^a-z0-9-]+`)

func (h *cloudHubHandlers) accountOriginAllowed(c *gin.Context) bool {
	// Bearer personal access tokens (Desktop Companion / CLI) are immune to CSRF.
	if strings.HasPrefix(strings.ToLower(strings.TrimSpace(c.GetHeader("Authorization"))), "bearer ") {
		return true
	}
	originRaw := strings.TrimSpace(c.GetHeader("Origin"))
	if originRaw == "" {
		return false
	}
	origin, err := url.Parse(originRaw)
	return err == nil && origin.Host == c.Request.Host && (origin.Scheme == "http" || origin.Scheme == "https")
}

// GET /api/v1/hub/account
func (h *cloudHubHandlers) account(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	user, tenantID, ok := h.requireActor(c)
	if !ok {
		return
	}
	teamName := tenantID
	if t, found := defaultTenantStore.getTenant(tenantID); found && strings.TrimSpace(t.Name) != "" {
		teamName = t.Name
	}
	fullAccess := teamFullAccessEnabled()
	connected, source, cred, ownerID, updatedAt := h.repo.GitHTTPConnectionSummary(user.ID, "github.com")
	ownerName := ""
	if ownerID > 0 {
		if ou, found := h.repo.User(ownerID); found {
			ownerName = strings.TrimSpace(ou.ChineseName)
			if ownerName == "" {
				ownerName = strings.TrimSpace(ou.LoginName)
			}
		}
	}
	deviceFlowEnabled := false
	if clientID, err := h.repo.UsersRepo.GitHubClientID(defaultGitHubClientID); err == nil && strings.TrimSpace(clientID) != "" {
		deviceFlowEnabled = true
	}
	updatedISO := ""
	if updatedAt != nil && !updatedAt.IsZero() {
		updatedISO = updatedAt.UTC().Format(time.RFC3339)
	}
	permissions := []string{
		"project:create",
		"project:write",
		"work_item:create",
		"work_item:claim",
		"candidate:preview",
		"candidate:review",
		"candidate:signoff",
		"github:repo_access",
		"knowledge:publish",
	}
	if !fullAccess && !h.isPlatformAdminUser(user) {
		permissions = []string{"work_item:create", "candidate:preview"}
	}
	c.JSON(http.StatusOK, gin.H{
		"ok":             true,
		"teamFullAccess": fullAccess,
		"user": gin.H{
			"id":          user.ID,
			"loginName":   user.LoginName,
			"displayName": userLabel(user),
			"chineseName": user.ChineseName,
			"avatarUrl":   user.AvatarURL,
			"isAdmin":     h.isPlatformAdminUser(user),
			"tenantId":    tenantID,
			"teamName":    teamName,
		},
		"permissions": permissions,
		"github": gin.H{
			"connected":         connected,
			"source":            source,
			"accountLabel":      cred.Name,
			"ownerName":         ownerName,
			"sharedWithTeam":    connected && (fullAccess || source == "team_shared"),
			"updatedAt":         updatedISO,
			"deviceFlowEnabled": deviceFlowEnabled,
		},
	})
}

func verifyGitHubTokenIdentity(c *gin.Context, token string) (login string, scopes []string, err error) {
	req, err := http.NewRequestWithContext(c.Request.Context(), http.MethodGet, "https://api.github.com/user", nil)
	if err != nil {
		return "", nil, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "Webuddy")
	req.Header.Set("Authorization", "Bearer "+token)
	client := &http.Client{
		Timeout: 15 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", nil, fmt.Errorf("无法连接 GitHub API: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", nil, fmt.Errorf("GitHub 令牌验证失败（HTTP %d）", resp.StatusCode)
	}
	var identity struct {
		Login string `json:"login"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&identity); err != nil {
		return "", nil, fmt.Errorf("无法解析 GitHub 用户响应")
	}
	login = strings.TrimSpace(identity.Login)
	if login == "" {
		return "", nil, fmt.Errorf("GitHub 未返回账号登录名")
	}
	rawScopes := strings.TrimSpace(resp.Header.Get("X-OAuth-Scopes"))
	if rawScopes != "" {
		for _, s := range strings.Split(rawScopes, ",") {
			if st := strings.TrimSpace(s); st != "" {
				scopes = append(scopes, st)
			}
		}
	}
	return login, scopes, nil
}

// POST /api/v1/hub/github/token
// Verifies a GitHub PAT / gh-cli OAuth token and stores it on the authenticated
// user's github.com credential slot without ever logging or echoing the token.
func (h *cloudHubHandlers) saveGitHubToken(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	user, _, ok := h.requireActor(c)
	if !ok {
		return
	}
	if !h.accountOriginAllowed(c) {
		c.JSON(http.StatusForbidden, gin.H{"error": "请求来源不允许"})
		return
	}
	var input struct {
		Token string `json:"token"`
	}
	if err := c.ShouldBindJSON(&input); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请提供 GitHub 访问令牌"})
		return
	}
	token := strings.TrimSpace(input.Token)
	if len(token) < 10 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "GitHub 访问令牌格式不正确"})
		return
	}
	login, scopes, err := verifyGitHubTokenIdentity(c, token)
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"error": err.Error()})
		return
	}
	existingID := ""
	if creds, err := h.repo.GitHTTPCredentials(user.ID); err == nil {
		for _, cred := range creds {
			if cred.Host == "github.com" {
				existingID = cred.ID
				break
			}
		}
	}
	err = h.repo.SaveGitHTTPCredential(user.ID, existingID, domain.GitHTTPCredentialSecret{
		GitHTTPCredential: domain.GitHTTPCredential{
			Name:     "GitHub (@" + login + ")",
			Host:     "github.com",
			Platform: domain.GitPlatformGitHub,
			Username: domain.GitTokenHTTPUser,
		},
		Token: token,
	})
	if err != nil {
		respond(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"ok":             true,
		"connected":      true,
		"login":          login,
		"scopes":         scopes,
		"sharedWithTeam": teamFullAccessEnabled(),
	})
}

// DELETE /api/v1/hub/github/token
func (h *cloudHubHandlers) deleteGitHubToken(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	user, _, ok := h.requireActor(c)
	if !ok {
		return
	}
	if !h.accountOriginAllowed(c) {
		c.JSON(http.StatusForbidden, gin.H{"error": "请求来源不允许"})
		return
	}
	sum := sha256.Sum256([]byte("github.com"))
	credID := hex.EncodeToString(sum[:])
	if err := h.repo.DeleteGitHTTPCredential(user.ID, credID); err != nil {
		respond(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true, "disconnected": true})
}

func slugifyProjectID(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	if idx := strings.LastIndex(s, "/"); idx >= 0 && idx < len(s)-1 {
		s = s[idx+1:]
	}
	s = strings.TrimSuffix(s, ".git")
	s = safeGitHubSlugRe.ReplaceAllString(s, "-")
	s = strings.Trim(s, "-")
	if len(s) > 48 {
		s = strings.Trim(s[:48], "-")
	}
	if s == "" {
		s = "github-project"
	}
	return s
}

func deriveProjectKey(raw string) string {
	var b strings.Builder
	for _, ch := range strings.ToUpper(strings.TrimSpace(raw)) {
		if (ch >= 'A' && ch <= 'Z') || (ch >= '0' && ch <= '9') {
			b.WriteRune(ch)
			if b.Len() >= 6 {
				break
			}
		}
	}
	out := b.String()
	if len(out) < 2 {
		return "PRJ"
	}
	return out
}

// POST /api/v1/hub/github/bind-project
// Creates or updates a Webuddy team project bound to a GitHub repository so
// teammates and Companion can clone/work/preview without manual map-repo JSON.
func (h *cloudHubHandlers) bindGitHubProject(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	user, tenantID, ok := h.requireActor(c)
	if !ok {
		return
	}
	if !h.accountOriginAllowed(c) {
		c.JSON(http.StatusForbidden, gin.H{"error": "请求来源不允许"})
		return
	}
	var input struct {
		FullName      string `json:"fullName"`
		HTMLURL       string `json:"htmlUrl"`
		CloneURL      string `json:"cloneUrl"`
		DefaultBranch string `json:"defaultBranch"`
		ProjectID     string `json:"projectId"`
		ProjectName   string `json:"projectName"`
		ProjectKey    string `json:"projectKey"`
	}
	if err := c.ShouldBindJSON(&input); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请提供有效的仓库参数"})
		return
	}
	fullName := strings.TrimSpace(input.FullName)
	cloneURL := strings.TrimSpace(input.CloneURL)
	if cloneURL == "" && fullName != "" {
		cloneURL = "https://github.com/" + strings.TrimPrefix(fullName, "/") + ".git"
	}
	if cloneURL == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "缺少仓库 cloneUrl 或 fullName"})
		return
	}
	htmlURL := strings.TrimSpace(input.HTMLURL)
	if htmlURL == "" {
		htmlURL = strings.TrimSuffix(cloneURL, ".git")
	}
	defaultBranch := strings.TrimSpace(input.DefaultBranch)
	if defaultBranch == "" {
		defaultBranch = "main"
	}
	projectID := strings.TrimSpace(input.ProjectID)
	if projectID == "" {
		projectID = slugifyProjectID(fullName)
		if projectID == "github-project" {
			projectID = slugifyProjectID(cloneURL)
		}
	}
	repoName := fullName
	if repoName == "" {
		repoName = projectID
	}
	projectName := strings.TrimSpace(input.ProjectName)
	if projectName == "" {
		if idx := strings.LastIndex(repoName, "/"); idx >= 0 && idx < len(repoName)-1 {
			projectName = repoName[idx+1:]
		} else {
			projectName = repoName
		}
	}
	projectKey := strings.ToUpper(strings.TrimSpace(input.ProjectKey))
	if projectKey == "" {
		projectKey = deriveProjectKey(projectName)
	}

	if tenantID == "" {
		tenantID = DefaultTenantID
	}
	if isUnavailableTenantID(tenantID) {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "租户状态暂不可用"})
		return
	}
	now := time.Now().UTC()
	var proj domain.Project
	_, existedBeforeBind := h.repo.Project(projectID)
	if existing, found := h.repo.Project(projectID); found {
		existingTenant := defaultTenantStore.projectTenant(projectID)
		if isUnavailableTenantID(existingTenant) {
			c.JSON(http.StatusServiceUnavailable, gin.H{"error": "租户状态暂不可用"})
			return
		}
		if existingTenant != tenantID {
			c.JSON(http.StatusConflict, gin.H{"error": "项目标识已被其他空间占用，请更换项目标识后重试"})
			return
		}
		if authRequired() && !h.isPlatformAdmin(c.Request) && !h.projectMemberWrites(projectID, user.ID) {
			c.JSON(http.StatusForbidden, gin.H{"error": "无权修改该已有项目"})
			return
		}
		proj = existing
		proj.ArchivedAt = nil
		proj.ArchivedBy = 0
		if strings.TrimSpace(proj.Name) == "" {
			proj.Name = projectName
		}
		if strings.TrimSpace(proj.Key) == "" {
			proj.Key = projectKey
		}
		proj.UpdatedAt = now
	} else {
		proj = domain.Project{
			ID:        projectID,
			Key:       projectKey,
			Name:      projectName,
			OwnerID:   user.ID,
			CreatedAt: now,
			UpdatedAt: now,
		}
		if _, ok := h.repo.Workflow(repo.GenericBackendDeliveryWorkflowID); ok {
			proj.WorkflowID = repo.GenericBackendDeliveryWorkflowID
		} else if _, ok := h.repo.Workflow(repo.PstackVerifiableDeliveryWorkflowID); ok {
			proj.WorkflowID = repo.PstackVerifiableDeliveryWorkflowID
		} else if wfs := h.repo.Workflows(); len(wfs) > 0 {
			proj.WorkflowID = wfs[0].ID
		}
	}

	// Ensure creator is recorded as owner/member when absent.
	if user.ID > 0 {
		hasMember := proj.OwnerID == user.ID
		for _, m := range proj.Members {
			if m.UserID == user.ID {
				hasMember = true
				break
			}
		}
		if !hasMember {
			proj.Members = append(proj.Members, domain.ProjectMember{UserID: user.ID, Role: "owner"})
		}
	}

	repoID := "repo-gh-" + slugifyProjectID(projectID)
	for _, r := range h.repo.Repositories() {
		if r.ProjectID == projectID && (strings.EqualFold(strings.TrimSuffix(r.CloneURL, ".git"), strings.TrimSuffix(cloneURL, ".git")) || r.ID == repoID) {
			repoID = r.ID
			break
		}
	}
	repoRec := domain.Repository{
		ID:            repoID,
		ProjectID:     projectID,
		Provider:      domain.GitPlatformGitHub,
		Name:          repoName,
		WebURL:        htmlURL,
		CloneURL:      cloneURL,
		DefaultBranch: defaultBranch,
		CreatedAt:     now,
		UpdatedAt:     now,
	}
	if prevRepo, ok := h.repo.Repository(repoID); ok && !prevRepo.CreatedAt.IsZero() {
		repoRec.CreatedAt = prevRepo.CreatedAt
		repoRec.LocalPath = prevRepo.LocalPath
	}

	proj.DefaultRepositoryID = repoID
	var rollbackBind func()
	if !existedBeforeBind {
		var err error
		rollbackBind, err = defaultTenantStore.reserveProjectTenant(h.repo, projectID, tenantID)
		if err != nil {
			writeADEMutationError(c, err)
			return
		}
	}
	if err := h.repo.PutProject(proj); err != nil {
		if rollbackBind != nil {
			rollbackBind()
		}
		respond(c, err)
		return
	}
	if err := h.repo.PutRepository(repoRec); err != nil {
		respond(c, err)
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"ok":         true,
		"project":    proj,
		"repository": domain.PublicRepository(repoRec),
	})
}
