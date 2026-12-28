package httpapi

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"agentflow/internal/auth"
	"agentflow/internal/domain"

	"github.com/gin-gonic/gin"
)

const (
	onboardingCodeAlphabet     = "ABCDEFGHJKLMNPQRSTUVWXYZ23456789"
	defaultOnboardingInviteTTL = 15 * time.Minute
	defaultOnboardingPairTTL   = 5 * time.Minute
	minOnboardingCodeTTL       = 5 * time.Second
	maxOnboardingCodeTTL       = 24 * time.Hour
	desktopSessionTokenTTL     = 30 * 24 * time.Hour
	onboardingKindInvite       = "invite"
	onboardingKindPair         = "pair"
)

type onboardingInviteRecord struct {
	ID                string     `json:"id"`
	CodeHash          string     `json:"codeHash"`
	CodePrefix        string     `json:"codePrefix"`
	Kind              string     `json:"kind"` // invite | pair
	TenantID          string     `json:"tenantId"`
	ProjectIDs        []string   `json:"projectIds,omitempty"`
	TopicID           string     `json:"topicId,omitempty"`
	Role              string     `json:"role"`
	TargetUserID      int64      `json:"targetUserId,omitempty"`
	TargetLoginName   string     `json:"targetLoginName,omitempty"`
	TargetChineseName string     `json:"targetChineseName,omitempty"`
	Label             string     `json:"label,omitempty"`
	CreatedByUserID   int64      `json:"createdByUserId,omitempty"`
	CreatedByName     string     `json:"createdByName,omitempty"`
	CreatedAt         time.Time  `json:"createdAt"`
	ExpiresAt         time.Time  `json:"expiresAt"`
	UsedAt            *time.Time `json:"usedAt,omitempty"`
	UsedByUserID      int64      `json:"usedByUserId,omitempty"`
	UsedByDeviceID    string     `json:"usedByDeviceId,omitempty"`
	RevokedAt         *time.Time `json:"revokedAt,omitempty"`
}

func (r onboardingInviteRecord) statusAt(now time.Time) string {
	if r.RevokedAt != nil {
		return "revoked"
	}
	if r.UsedAt != nil {
		return "used"
	}
	if !r.ExpiresAt.IsZero() && now.After(r.ExpiresAt) {
		return "expired"
	}
	return "active"
}

type onboardingInviteDTO struct {
	ID                string   `json:"id"`
	CodePrefix        string   `json:"codePrefix"`
	Kind              string   `json:"kind"`
	TenantID          string   `json:"tenantId"`
	TenantName        string   `json:"tenantName,omitempty"`
	ProjectIDs        []string `json:"projectIds,omitempty"`
	TopicID           string   `json:"topicId,omitempty"`
	Role              string   `json:"role"`
	TargetUserID      int64    `json:"targetUserId,omitempty"`
	TargetLoginName   string   `json:"targetLoginName,omitempty"`
	TargetChineseName string   `json:"targetChineseName,omitempty"`
	Label             string   `json:"label,omitempty"`
	Status            string   `json:"status"`
	CreatedByName     string   `json:"createdByName,omitempty"`
	CreatedAt         string   `json:"createdAt"`
	ExpiresAt         string   `json:"expiresAt"`
	UsedAt            string   `json:"usedAt,omitempty"`
	RevokedAt         string   `json:"revokedAt,omitempty"`
}

type onboardingTeamSummary struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Slug        string `json:"slug,omitempty"`
	Role        string `json:"role,omitempty"`
	MemberCount int    `json:"memberCount"`
}

type onboardingProjectSummary struct {
	ID                  string `json:"id"`
	Key                 string `json:"key"`
	Name                string `json:"name"`
	Description         string `json:"description,omitempty"`
	DefaultRepositoryID string `json:"defaultRepositoryId,omitempty"`
	HasRepository       bool   `json:"hasRepository"`
	CodeSourceReady     bool   `json:"codeSourceReady"`
	HasBaselineSnapshot bool   `json:"hasBaselineSnapshot"`
	Runnable            bool   `json:"runnable"`
	RunnableReason      string `json:"runnableReason,omitempty"`
	OnlineRunners       int    `json:"onlineRunners"`
	OnlineCompanions    int    `json:"onlineCompanions"`
}

type onboardingDeviceSummary struct {
	OnlineCount     int `json:"onlineCount"`
	OwnOnlineCount  int `json:"ownOnlineCount"`
	TeamOnlineCount int `json:"teamOnlineCount"`
	DutyOnlineCount int `json:"dutyOnlineCount"`
}

type onboardingStore struct {
	mu      sync.Mutex
	path    string
	nowFn   func() time.Time
	records map[string]*onboardingInviteRecord // by ID
	byHash  map[string]string                  // codeHash -> ID
}

func newOnboardingStore(path string) *onboardingStore {
	s := &onboardingStore{
		path:    strings.TrimSpace(path),
		nowFn:   func() time.Time { return time.Now().UTC() },
		records: make(map[string]*onboardingInviteRecord),
		byHash:  make(map[string]string),
	}
	s.loadFromDisk()
	return s
}

func (s *onboardingStore) now() time.Time {
	if s != nil && s.nowFn != nil {
		return s.nowFn().UTC()
	}
	return time.Now().UTC()
}

func (s *onboardingStore) loadFromDisk() {
	if s.path == "" {
		return
	}
	raw, err := os.ReadFile(s.path)
	if err != nil {
		return
	}
	var list []onboardingInviteRecord
	if err := json.Unmarshal(raw, &list); err != nil {
		return
	}
	for i := range list {
		rec := list[i]
		if rec.ID == "" || rec.CodeHash == "" {
			continue
		}
		cp := rec
		s.records[cp.ID] = &cp
		s.byHash[cp.CodeHash] = cp.ID
	}
}

func (s *onboardingStore) saveLocked() error {
	if s.path == "" {
		return nil
	}
	list := make([]onboardingInviteRecord, 0, len(s.records))
	for _, rec := range s.records {
		list = append(list, *rec)
	}
	sort.Slice(list, func(i, j int) bool {
		return list[i].CreatedAt.After(list[j].CreatedAt)
	})
	if dir := filepath.Dir(s.path); dir != "" && dir != "." {
		_ = os.MkdirAll(dir, 0o700)
	}
	return writeAtomicJSON(s.path, list)
}

func normalizeOnboardingCode(raw string) string {
	trimmed := strings.ToUpper(strings.TrimSpace(raw))
	var b strings.Builder
	b.Grow(len(trimmed))
	for _, r := range trimmed {
		if (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func hashOnboardingCode(normalized string) string {
	sum := sha256.Sum256([]byte("webuddy-onboarding-v1:" + normalized))
	return hex.EncodeToString(sum[:])
}

func generateOnboardingCode(kind string) (formatted, normalized, hash, prefix string, err error) {
	buf := make([]byte, 12)
	if _, err = rand.Read(buf); err != nil {
		return "", "", "", "", err
	}
	tag := "WB"
	if kind == onboardingKindPair {
		tag = "WBP"
	}
	chars := make([]byte, len(buf))
	for i, b := range buf {
		chars[i] = onboardingCodeAlphabet[int(b)%len(onboardingCodeAlphabet)]
	}
	formatted = fmt.Sprintf("%s-%s-%s-%s", tag, string(chars[0:4]), string(chars[4:8]), string(chars[8:12]))
	normalized = normalizeOnboardingCode(formatted)
	hash = hashOnboardingCode(normalized)
	prefix = fmt.Sprintf("%s-%s", tag, string(chars[0:4]))
	return formatted, normalized, hash, prefix, nil
}

type collabOnboardingHandlers struct {
	*deps
	store *onboardingStore
}

func newCollabOnboardingHandlers(d *deps) *collabOnboardingHandlers {
	storePath := strings.TrimSpace(os.Getenv("WEBUDDY_ONBOARDING_STORE"))
	return &collabOnboardingHandlers{
		deps:  d,
		store: newOnboardingStore(storePath),
	}
}

func (h *collabOnboardingHandlers) toDTO(rec onboardingInviteRecord, now time.Time) onboardingInviteDTO {
	tenantName := rec.TenantID
	if t, ok := defaultTenantStore.getTenant(rec.TenantID); ok && strings.TrimSpace(t.Name) != "" {
		tenantName = t.Name
	}
	dto := onboardingInviteDTO{
		ID:                rec.ID,
		CodePrefix:        rec.CodePrefix,
		Kind:              rec.Kind,
		TenantID:          rec.TenantID,
		TenantName:        tenantName,
		ProjectIDs:        append([]string(nil), rec.ProjectIDs...),
		TopicID:           rec.TopicID,
		Role:              rec.Role,
		TargetUserID:      rec.TargetUserID,
		TargetLoginName:   rec.TargetLoginName,
		TargetChineseName: rec.TargetChineseName,
		Label:             rec.Label,
		Status:            rec.statusAt(now),
		CreatedByName:     rec.CreatedByName,
		CreatedAt:         rec.CreatedAt.UTC().Format(time.RFC3339),
		ExpiresAt:         rec.ExpiresAt.UTC().Format(time.RFC3339),
	}
	if rec.UsedAt != nil {
		dto.UsedAt = rec.UsedAt.UTC().Format(time.RFC3339)
	}
	if rec.RevokedAt != nil {
		dto.RevokedAt = rec.RevokedAt.UTC().Format(time.RFC3339)
	}
	return dto
}

func (h *collabOnboardingHandlers) canIssueInvite(c *gin.Context, tenantID string, projectIDs []string) (*auth.User, bool) {
	user, ok := h.requestUser(c.Request, true)
	if !authRequired() {
		return user, true
	}
	if !ok || user == nil || user.IsGuest || user.ID <= 0 {
		c.JSON(http.StatusUnauthorized, gin.H{"ok": false, "code": "unauthorized", "error": "请先登录后再创建邀请码"})
		return nil, false
	}
	isAdmin := h.isPlatformAdmin(c.Request)
	if isAdmin || h.userCanManageTenant(user.ID, isAdmin, tenantID) {
		return user, true
	}
	if len(projectIDs) > 0 {
		allOwned := true
		for _, pid := range projectIDs {
			p, found := h.repo.Project(pid)
			if !found || p.OwnerID != user.ID {
				allOwned = false
				break
			}
		}
		if allOwned {
			return user, true
		}
	}
	c.JSON(http.StatusForbidden, gin.H{"ok": false, "code": "forbidden", "error": "仅平台管理员、团队管理员或项目负责人可创建短期邀请码"})
	return nil, false
}

// POST /api/onboarding/invites
func (h *collabOnboardingHandlers) createInvite(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	var req struct {
		TenantID    string   `json:"tenantId"`
		ProjectID   string   `json:"projectId"`
		ProjectIDs  []string `json:"projectIds"`
		TopicID     string   `json:"topicId"`
		UserID      int64    `json:"userId"`
		LoginName   string   `json:"loginName"`
		ChineseName string   `json:"chineseName"`
		Role        string   `json:"role"`
		Label       string   `json:"label"`
		TTLSeconds  int      `json:"ttlSeconds"`
	}
	if !decode(c, &req) {
		return
	}

	defaultTenantStore.ensureLoaded()
	tenantID := strings.TrimSpace(req.TenantID)
	if tenantID == "" {
		tenantID = h.currentActiveTenant(c.Request)
	}
	if tenantID == "" {
		tenantID = DefaultTenantID
	}
	if _, exists := defaultTenantStore.getTenant(tenantID); !exists {
		c.JSON(http.StatusNotFound, gin.H{"ok": false, "code": "tenant_not_found", "error": "指定的团队空间不存在"})
		return
	}

	rawProjectIDs := make([]string, 0, len(req.ProjectIDs)+1)
	if pid := strings.TrimSpace(req.ProjectID); pid != "" {
		rawProjectIDs = append(rawProjectIDs, pid)
	}
	rawProjectIDs = append(rawProjectIDs, req.ProjectIDs...)
	projectIDs := normalizeStringSlice(rawProjectIDs)

	actor, allowed := h.canIssueInvite(c, tenantID, projectIDs)
	if !allowed {
		return
	}

	for _, pid := range projectIDs {
		if _, found := h.repo.Project(pid); !found {
			c.JSON(http.StatusNotFound, gin.H{"ok": false, "code": "project_not_found", "error": "指定的项目不存在: " + pid})
			return
		}
		if pTid := defaultTenantStore.projectTenant(pid); pTid != "" && pTid != tenantID {
			c.JSON(http.StatusBadRequest, gin.H{"ok": false, "code": "project_tenant_mismatch", "error": "项目不属于指定团队空间: " + pid})
			return
		}
	}

	ttl := defaultOnboardingInviteTTL
	if req.TTLSeconds != 0 {
		cand := time.Duration(req.TTLSeconds) * time.Second
		if cand < minOnboardingCodeTTL || cand > maxOnboardingCodeTTL {
			c.JSON(http.StatusBadRequest, gin.H{"ok": false, "code": "invalid_ttl", "error": "邀请码有效期需在 5 秒至 24 小时之间"})
			return
		}
		ttl = cand
	}

	var targetUser domain.User
	var hasTargetUser bool
	reqChineseName := strings.TrimSpace(req.ChineseName)
	if req.UserID > 0 {
		u, found := h.repo.User(req.UserID)
		if !found {
			c.JSON(http.StatusNotFound, gin.H{"ok": false, "code": "target_user_not_found", "error": "指定的成员账号不存在"})
			return
		}
		if reqChineseName != "" && strings.TrimSpace(u.ChineseName) != reqChineseName {
			u.ChineseName = reqChineseName
			if err := h.repo.PutUser(u); err != nil {
				c.JSON(http.StatusInternalServerError, gin.H{"ok": false, "code": "user_update_failed", "error": "更新受邀成员显示名失败"})
				return
			}
			if refreshed, ok := h.repo.User(u.ID); ok {
				u = refreshed
			}
		}
		targetUser = u
		hasTargetUser = true
	} else if login := strings.TrimSpace(req.LoginName); login != "" {
		if u, found := h.repo.UserByLoginName(login); found {
			if reqChineseName != "" && strings.TrimSpace(u.ChineseName) != reqChineseName {
				u.ChineseName = reqChineseName
				if err := h.repo.PutUser(u); err != nil {
					c.JSON(http.StatusInternalServerError, gin.H{"ok": false, "code": "user_update_failed", "error": "更新受邀成员显示名失败"})
					return
				}
				if refreshed, ok := h.repo.User(u.ID); ok {
					u = refreshed
				}
			}
			targetUser = u
			hasTargetUser = true
		} else {
			display := reqChineseName
			if display == "" {
				display = login
			}
			newUser := domain.User{
				LoginName:   login,
				ChineseName: display,
			}
			if err := h.repo.PutUser(newUser); err != nil {
				c.JSON(http.StatusInternalServerError, gin.H{"ok": false, "code": "user_create_failed", "error": "创建受邀成员失败"})
				return
			}
			if saved, ok := h.repo.UserByLoginName(login); ok {
				targetUser = saved
				hasTargetUser = true
			}
		}
	}

	role := normalizeTenantRole(req.Role)
	if strings.TrimSpace(req.Role) == "" {
		role = "member"
	}

	formatted, _, codeHash, prefix, err := generateOnboardingCode(onboardingKindInvite)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"ok": false, "code": "code_generate_failed", "error": "生成邀请码失败"})
		return
	}

	now := h.store.now()
	rec := &onboardingInviteRecord{
		ID:         "inv_" + randomID(),
		CodeHash:   codeHash,
		CodePrefix: prefix,
		Kind:       onboardingKindInvite,
		TenantID:   tenantID,
		ProjectIDs: projectIDs,
		TopicID:    strings.TrimSpace(req.TopicID),
		Role:       role,
		Label:      strings.TrimSpace(req.Label),
		CreatedAt:  now,
		ExpiresAt:  now.Add(ttl),
	}
	if hasTargetUser {
		rec.TargetUserID = targetUser.ID
		rec.TargetLoginName = targetUser.LoginName
		rec.TargetChineseName = targetUser.ChineseName
	} else if reqChineseName != "" {
		rec.TargetChineseName = reqChineseName
	}
	if actor != nil {
		rec.CreatedByUserID = actor.ID
		rec.CreatedByName = strings.TrimSpace(actor.ChineseName)
		if rec.CreatedByName == "" {
			rec.CreatedByName = actor.LoginName
		}
	}

	h.store.mu.Lock()
	h.store.records[rec.ID] = rec
	h.store.byHash[rec.CodeHash] = rec.ID
	saveErr := h.store.saveLocked()
	h.store.mu.Unlock()
	if saveErr != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"ok": false, "code": "store_error", "error": "保存邀请码失败"})
		return
	}

	startQuery := url.Values{}
	if len(projectIDs) == 1 {
		startQuery.Set("projectId", projectIDs[0])
	}
	if rec.TopicID != "" {
		startQuery.Set("topicId", rec.TopicID)
	}
	startURL := "/start"
	if encoded := startQuery.Encode(); encoded != "" {
		startURL += "?" + encoded
	}

	c.JSON(http.StatusCreated, gin.H{
		"ok":        true,
		"code":      formatted,
		"expiresAt": rec.ExpiresAt.UTC().Format(time.RFC3339),
		"invite":    h.toDTO(*rec, now),
		"startUrl":  startURL,
	})
}

// GET /api/onboarding/invites
func (h *collabOnboardingHandlers) listInvites(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	tenantID := strings.TrimSpace(c.Query("tenantId"))
	if tenantID == "" {
		tenantID = h.currentActiveTenant(c.Request)
	}
	if tenantID == "" {
		tenantID = DefaultTenantID
	}
	actor, ok := h.requestUser(c.Request, true)
	if authRequired() && (!ok || actor == nil || actor.IsGuest || actor.ID <= 0) {
		c.JSON(http.StatusUnauthorized, gin.H{"ok": false, "code": "unauthorized", "error": "请先登录"})
		return
	}
	isAdmin := h.isPlatformAdmin(c.Request)
	canManageTenant := !authRequired() || (actor != nil && h.userCanManageTenant(actor.ID, isAdmin, tenantID))

	now := h.store.now()
	h.store.mu.Lock()
	items := make([]onboardingInviteDTO, 0, len(h.store.records))
	for _, rec := range h.store.records {
		if rec.Kind != onboardingKindInvite {
			continue
		}
		if tenantID != "" && rec.TenantID != tenantID && !isAdmin {
			continue
		}
		if !canManageTenant && (actor == nil || rec.CreatedByUserID != actor.ID) {
			continue
		}
		items = append(items, h.toDTO(*rec, now))
	}
	h.store.mu.Unlock()
	sort.Slice(items, func(i, j int) bool {
		return items[i].CreatedAt > items[j].CreatedAt
	})
	c.JSON(http.StatusOK, gin.H{"ok": true, "invites": items})
}

// DELETE /api/onboarding/invites/:id
func (h *collabOnboardingHandlers) revokeInvite(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	id := strings.TrimSpace(c.Param("id"))
	if id == "" {
		c.JSON(http.StatusBadRequest, gin.H{"ok": false, "code": "invalid_id", "error": "邀请码 ID 不能为空"})
		return
	}
	actor, ok := h.requestUser(c.Request, true)
	if authRequired() && (!ok || actor == nil || actor.IsGuest || actor.ID <= 0) {
		c.JSON(http.StatusUnauthorized, gin.H{"ok": false, "code": "unauthorized", "error": "请先登录"})
		return
	}
	isAdmin := h.isPlatformAdmin(c.Request)

	h.store.mu.Lock()
	rec, exists := h.store.records[id]
	if !exists {
		h.store.mu.Unlock()
		c.JSON(http.StatusNotFound, gin.H{"ok": false, "code": "invite_not_found", "error": "邀请码不存在"})
		return
	}
	if authRequired() && actor != nil && rec.CreatedByUserID != actor.ID && !h.userCanManageTenant(actor.ID, isAdmin, rec.TenantID) {
		h.store.mu.Unlock()
		c.JSON(http.StatusForbidden, gin.H{"ok": false, "code": "forbidden", "error": "无权撤销该邀请码"})
		return
	}
	if rec.UsedAt != nil {
		h.store.mu.Unlock()
		c.JSON(http.StatusConflict, gin.H{"ok": false, "code": "invite_already_used", "error": "该邀请码已被使用，无法撤销"})
		return
	}
	now := h.store.now()
	rec.RevokedAt = &now
	_ = h.store.saveLocked()
	dto := h.toDTO(*rec, now)
	h.store.mu.Unlock()

	c.JSON(http.StatusOK, gin.H{"ok": true, "invite": dto})
}

// POST /api/onboarding/pair-codes
// Authenticated web user creates a short-lived single-use pairing code to connect
// an already-logged-in session to the desktop app via webuddy://pair or loopback.
func (h *collabOnboardingHandlers) createPairCode(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	user, ok := h.requestUser(c.Request, true)
	if !ok || user == nil || user.IsGuest || user.ID <= 0 {
		c.JSON(http.StatusUnauthorized, gin.H{"ok": false, "code": "unauthorized", "error": "请先登录后再生成桌面配对码"})
		return
	}
	var req struct {
		TopicID    string `json:"topicId"`
		ProjectID  string `json:"projectId"`
		TTLSeconds int    `json:"ttlSeconds"`
	}
	if c.Request.ContentLength > 0 {
		if !decode(c, &req) {
			return
		}
	}

	ttl := defaultOnboardingPairTTL
	if req.TTLSeconds != 0 {
		cand := time.Duration(req.TTLSeconds) * time.Second
		if cand < minOnboardingCodeTTL || cand > 30*time.Minute {
			c.JSON(http.StatusBadRequest, gin.H{"ok": false, "code": "invalid_ttl", "error": "配对码有效期需在 5 秒至 30 分钟之间"})
			return
		}
		ttl = cand
	}

	defaultTenantStore.ensureLoaded()
	tenantID := h.currentActiveTenant(c.Request)
	if tenantID == "" {
		tenantID = DefaultTenantID
	}

	var projectIDs []string
	if pid := strings.TrimSpace(req.ProjectID); pid != "" {
		if authRequired() && !h.isPlatformAdmin(c.Request) && !h.projectMemberReads(pid, user.ID) {
			c.JSON(http.StatusForbidden, gin.H{"ok": false, "code": "forbidden", "error": "无权访问指定项目"})
			return
		}
		projectIDs = []string{pid}
	}

	formatted, _, codeHash, prefix, err := generateOnboardingCode(onboardingKindPair)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"ok": false, "code": "code_generate_failed", "error": "生成配对码失败"})
		return
	}
	now := h.store.now()
	displayName := strings.TrimSpace(user.ChineseName)
	if displayName == "" {
		displayName = user.LoginName
	}
	rec := &onboardingInviteRecord{
		ID:                "pair_" + randomID(),
		CodeHash:          codeHash,
		CodePrefix:        prefix,
		Kind:              onboardingKindPair,
		TenantID:          tenantID,
		ProjectIDs:        projectIDs,
		TopicID:           strings.TrimSpace(req.TopicID),
		Role:              "member",
		TargetUserID:      user.ID,
		TargetLoginName:   user.LoginName,
		TargetChineseName: displayName,
		CreatedByUserID:   user.ID,
		CreatedByName:     displayName,
		CreatedAt:         now,
		ExpiresAt:         now.Add(ttl),
	}

	h.store.mu.Lock()
	h.store.records[rec.ID] = rec
	h.store.byHash[rec.CodeHash] = rec.ID
	saveErr := h.store.saveLocked()
	h.store.mu.Unlock()
	if saveErr != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"ok": false, "code": "store_error", "error": "保存配对码失败"})
		return
	}

	origin := requestOriginURL(c.Request)
	q := url.Values{}
	q.Set("code", formatted)
	if origin != "" {
		q.Set("server", origin)
	}
	if rec.TopicID != "" {
		q.Set("topicId", rec.TopicID)
	}
	if len(projectIDs) == 1 {
		q.Set("projectId", projectIDs[0])
	}

	c.JSON(http.StatusCreated, gin.H{
		"ok":        true,
		"id":        rec.ID,
		"code":      formatted,
		"kind":      rec.Kind,
		"expiresAt": rec.ExpiresAt.UTC().Format(time.RFC3339),
		"deepLink":  "webuddy://pair?" + q.Encode(),
	})
}

// POST /api/onboarding/exchange
// Unauthenticated endpoint: desktop client exchanges a short-lived single-use invite or pairing code
// for a verified desktop session token + user + team + accessible projects.
func (h *collabOnboardingHandlers) exchangeCode(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	var req struct {
		Code        string `json:"code"`
		InviteCode  string `json:"inviteCode"`
		DeviceID    string `json:"deviceId"`
		DeviceName  string `json:"deviceName"`
		LoginName   string `json:"loginName"`
		ChineseName string `json:"chineseName"`
	}
	if !decode(c, &req) {
		return
	}
	rawCode := strings.TrimSpace(req.Code)
	if rawCode == "" {
		rawCode = strings.TrimSpace(req.InviteCode)
	}
	normalized := normalizeOnboardingCode(rawCode)
	if normalized == "" {
		c.JSON(http.StatusBadRequest, gin.H{
			"ok":    false,
			"code":  "invite_code_required",
			"error": "请输入短期邀请码后再加入团队",
		})
		return
	}

	codeHash := hashOnboardingCode(normalized)
	now := h.store.now()

	// Step 1: Atomically validate and claim the single-use code under lock.
	h.store.mu.Lock()
	recID, found := h.store.byHash[codeHash]
	if !found {
		h.store.mu.Unlock()
		c.JSON(http.StatusNotFound, gin.H{
			"ok":    false,
			"code":  "invite_invalid",
			"error": "邀请码无效，请核对后重试",
		})
		return
	}
	rec := h.store.records[recID]
	if rec == nil {
		h.store.mu.Unlock()
		c.JSON(http.StatusNotFound, gin.H{
			"ok":    false,
			"code":  "invite_invalid",
			"error": "邀请码无效，请核对后重试",
		})
		return
	}
	if rec.RevokedAt != nil {
		h.store.mu.Unlock()
		c.JSON(http.StatusGone, gin.H{
			"ok":    false,
			"code":  "invite_revoked",
			"error": "该邀请码已被取消，请联系管理员重新获取",
		})
		return
	}
	if rec.UsedAt != nil {
		h.store.mu.Unlock()
		c.JSON(http.StatusConflict, gin.H{
			"ok":    false,
			"code":  "invite_already_used",
			"error": "该邀请码已被使用，每个邀请码仅可使用一次",
		})
		return
	}
	if !rec.ExpiresAt.IsZero() && now.After(rec.ExpiresAt) {
		h.store.mu.Unlock()
		c.JSON(http.StatusGone, gin.H{
			"ok":    false,
			"code":  "invite_expired",
			"error": "该邀请码已过期，请联系管理员重新生成",
		})
		return
	}

	// Resolve target user BEFORE marking consumed so a missing loginName on an open invite doesn't burn the code.
	user, errCode, errMsg, httpStatus := h.resolveExchangeUser(rec, strings.TrimSpace(req.LoginName))
	if errCode != "" {
		h.store.mu.Unlock()
		c.JSON(httpStatus, gin.H{"ok": false, "code": errCode, "error": errMsg})
		return
	}

	// Reserve atomically so concurrent duplicate exchanges cannot both succeed.
	usedAt := now
	rec.UsedAt = &usedAt
	rec.UsedByUserID = user.ID
	rec.UsedByDeviceID = strings.TrimSpace(req.DeviceID)
	recCopy := *rec
	_ = h.store.saveLocked()
	h.store.mu.Unlock()

	rollbackUse := func() {
		h.store.mu.Lock()
		if cur, ok := h.store.records[recCopy.ID]; ok {
			cur.UsedAt = nil
			cur.UsedByUserID = 0
			cur.UsedByDeviceID = ""
			_ = h.store.saveLocked()
		}
		h.store.mu.Unlock()
	}

	// Persist chineseName if supplied on exchange (or carried on the invite when user has only a fallback login display name).
	desiredChineseName := strings.TrimSpace(req.ChineseName)
	if desiredChineseName == "" && (strings.TrimSpace(user.ChineseName) == "" || strings.TrimSpace(user.ChineseName) == user.LoginName) {
		desiredChineseName = strings.TrimSpace(recCopy.TargetChineseName)
	}
	if desiredChineseName != "" && strings.TrimSpace(user.ChineseName) != desiredChineseName && h.repo != nil {
		user.ChineseName = desiredChineseName
		if err := h.repo.PutUser(user); err != nil {
			rollbackUse()
			c.JSON(http.StatusInternalServerError, gin.H{"ok": false, "code": "user_update_failed", "error": "更新成员显示名失败，请重试"})
			return
		}
		if refreshed, ok := h.repo.User(user.ID); ok {
			user = refreshed
		}
	}

	// Step 2: Ensure tenant & project memberships.
	if err := h.applyInviteMemberships(user, recCopy); err != nil {
		rollbackUse()
		c.JSON(http.StatusInternalServerError, gin.H{"ok": false, "code": "membership_update_failed", "error": "加入项目成员失败，请重试"})
		return
	}

	// Step 3: Mint a desktop session API token persisted in repo.
	plainToken, err := newAPIToken()
	if err != nil {
		rollbackUse()
		c.JSON(http.StatusInternalServerError, gin.H{"ok": false, "code": "token_mint_failed", "error": "签发桌面会话失败，请重试"})
		return
	}
	tokenName := "Webuddy Desktop Session"
	if dn := strings.TrimSpace(req.DeviceName); dn != "" {
		tokenName = "Webuddy Desktop (" + dn + ")"
	}
	expiresAt := now.Add(desktopSessionTokenTTL)
	sum := sha256.Sum256([]byte(plainToken))
	tok := domain.APIToken{
		ID:        "tok-" + randomID(),
		UserID:    user.ID,
		Name:      tokenName,
		Prefix:    tokenPrefix(plainToken),
		TokenHash: hex.EncodeToString(sum[:]),
		ExpiresAt: &expiresAt,
		CreatedAt: now,
	}
	if err := h.repo.PutAPIToken(tok); err != nil {
		rollbackUse()
		c.JSON(http.StatusInternalServerError, gin.H{"ok": false, "code": "token_save_failed", "error": "保存桌面会话失败，请重试"})
		return
	}

	// Step 4: Build authoritative verified snapshot for this user, team, and accessible projects.
	authUser := h.annotateUser(domainUserToAuth(user))
	team, projects, devices := h.buildVerifiedSessionSnapshot(authUser, recCopy.TenantID)

	resp := gin.H{
		"ok":           true,
		"sessionToken": plainToken,
		"tokenId":      tok.ID,
		"expiresAt":    expiresAt.UTC().Format(time.RFC3339),
		"kind":         recCopy.Kind,
		"user":         authUser,
		"team":         team,
		"projects":     projects,
		"devices":      devices,
	}
	if recCopy.TopicID != "" {
		resp["topicId"] = recCopy.TopicID
	}
	if len(recCopy.ProjectIDs) == 1 {
		resp["projectId"] = recCopy.ProjectIDs[0]
	}
	c.JSON(http.StatusOK, resp)
}

func (h *collabOnboardingHandlers) resolveExchangeUser(rec *onboardingInviteRecord, fallbackLogin string) (domain.User, string, string, int) {
	var user domain.User
	var found bool
	switch {
	case rec.TargetUserID > 0:
		user, found = h.repo.User(rec.TargetUserID)
		if !found && rec.TargetLoginName != "" {
			user, found = h.repo.UserByLoginName(rec.TargetLoginName)
		}
	case rec.TargetLoginName != "":
		user, found = h.repo.UserByLoginName(rec.TargetLoginName)
	case fallbackLogin != "":
		user, found = h.repo.UserByLoginName(fallbackLogin)
	default:
		return domain.User{}, "login_name_required", "该团队邀请码需要填写您的账号名后再加入", http.StatusBadRequest
	}
	if !found || user.ID <= 0 {
		return domain.User{}, "target_user_not_found", "未找到对应的团队成员账号，请联系管理员核对", http.StatusNotFound
	}
	if h.isUserDisabled(user.ID, user.LoginName) {
		return domain.User{}, "account_disabled", "该账号已被停用，请联系管理员", http.StatusForbidden
	}
	return user, "", "", 0
}

// onboardingProjectMemberMu serializes read-modify-write updates on Project.Members
// during invite redemption so concurrent redemptions to the same project never drop members.
var onboardingProjectMemberMu sync.Mutex

func (h *collabOnboardingHandlers) applyInviteMemberships(user domain.User, rec onboardingInviteRecord) error {
	tid := strings.TrimSpace(rec.TenantID)
	if tid == "" {
		tid = DefaultTenantID
	}
	nowStr := h.store.now().Format(time.RFC3339)

	if err := defaultTenantStore.mutateTenantState(func(state *tenantStateSnapshot) error {
		if t, ok := state.Tenants[tid]; ok {
			if _, already := tenantMemberRole(t, user.ID); !already {
				t.Members = append(t.Members, TenantMember{
					UserID:   user.ID,
					Role:     normalizeTenantRole(rec.Role),
					JoinedAt: nowStr,
				})
				t.UpdatedAt = nowStr
				state.Tenants[tid] = t
			}
			state.UserActiveTenant[user.ID] = tid
			return nil
		}
		return fmt.Errorf("租户 %q 不存在", tid)
	}); err != nil {
		return err
	}

	if len(rec.ProjectIDs) > 0 && h.repo != nil {
		projRole := normalizeTenantRole(rec.Role)
		onboardingProjectMemberMu.Lock()
		defer onboardingProjectMemberMu.Unlock()
		for _, pid := range rec.ProjectIDs {
			proj, found := h.repo.Project(pid)
			if !found {
				continue
			}
			exists := proj.OwnerID == user.ID
			for _, m := range proj.Members {
				if m.UserID == user.ID {
					exists = true
					break
				}
			}
			if !exists {
				proj.Members = append(proj.Members, domain.ProjectMember{
					UserID: user.ID,
					Role:   projRole,
				})
				if err := h.repo.PutProject(proj); err != nil {
					return fmt.Errorf("put project %s members: %w", pid, err)
				}
			}
		}
	}
	return nil
}

// GET /api/onboarding/session
// Authoritative read-back endpoint verifying the caller's real authenticated identity,
// active team, accessible projects, and separated device/project runnability status.
func (h *collabOnboardingHandlers) getVerifiedSession(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	user, ok := h.requestUser(c.Request, true)
	if !ok || user == nil || user.IsGuest || (user.ID <= 0 && strings.TrimSpace(user.LoginName) == "") {
		c.JSON(http.StatusUnauthorized, gin.H{
			"ok":    false,
			"code":  "unauthorized",
			"error": "尚未登录或会话已失效，请重新连接团队",
		})
		return
	}
	authUser := h.annotateUser(user)
	activeTID := h.currentActiveTenant(c.Request)
	team, projects, devices := h.buildVerifiedSessionSnapshot(authUser, activeTID)
	c.JSON(http.StatusOK, gin.H{
		"ok":        true,
		"verified":  true,
		"checkedAt": h.store.now().Format(time.RFC3339),
		"user":      authUser,
		"team":      team,
		"projects":  projects,
		"devices":   devices,
	})
}

func (h *collabOnboardingHandlers) buildVerifiedSessionSnapshot(user *auth.User, preferredTenantID string) (onboardingTeamSummary, []onboardingProjectSummary, onboardingDeviceSummary) {
	defaultTenantStore.ensureLoaded()
	isAdmin := user != nil && user.IsPlatformAdmin
	var uid int64
	var loginName string
	if user != nil {
		uid = user.ID
		loginName = user.LoginName
	}

	tid := strings.TrimSpace(preferredTenantID)
	if tid == "" && uid > 0 {
		tid = defaultTenantStore.ensureUserTenantMembership(uid, loginName, isAdmin, h.userHasDefaultTenantProject(uid))
	}
	if tid == "" {
		tid = DefaultTenantID
	}

	team := onboardingTeamSummary{
		ID:   tid,
		Name: "默认团队空间",
		Slug: tid,
	}
	if t, ok := defaultTenantStore.getTenant(tid); ok {
		team.ID = t.ID
		team.Name = strings.TrimSpace(t.Name)
		if team.Name == "" {
			team.Name = t.ID
		}
		team.Slug = t.Slug
		team.MemberCount = len(t.Members)
		if role, in := tenantMemberRole(t, uid); in {
			team.Role = role
		} else if isAdmin {
			team.Role = "platform_admin"
		}
	}

	// Count online execution devices (duty runners & companion devices).
	devSummary := onboardingDeviceSummary{}
	onlineRunners := 0
	if h.repo != nil {
		for _, r := range domain.PublicRunners(h.repo.Runners()) {
			online := strings.EqualFold(strings.TrimSpace(r.Status), "online")
			if online && r.LastSeenAt != nil && time.Since(*r.LastSeenAt) > runnerOfflineThreshold {
				online = false
			}
			if online {
				onlineRunners++
				devSummary.DutyOnlineCount++
				devSummary.OnlineCount++
			}
		}
		seenDeviceIDs := map[string]bool{}
		if compDevices, err := h.repo.ListCollabDevices(); err == nil {
			for _, d := range compDevices {
				if !strings.EqualFold(strings.TrimSpace(d.Status), "online") {
					continue
				}
				did := strings.TrimSpace(d.ID)
				if did != "" {
					seenDeviceIDs[did] = true
				}
				devSummary.OnlineCount++
				if uid > 0 && d.OwnerUserID == uid {
					devSummary.OwnOnlineCount++
				} else {
					devSummary.TeamOnlineCount++
				}
			}
		}
		if hubDevices, err := h.repo.ListCompanionDevices(uid, tid, true); err == nil {
			for _, d := range hubDevices {
				did := strings.TrimSpace(d.DeviceID)
				if did != "" && seenDeviceIDs[did] {
					continue
				}
				if strings.EqualFold(strings.TrimSpace(d.Status), "revoked") {
					continue
				}
				if d.LastHeartbeatAt.IsZero() || time.Since(d.LastHeartbeatAt) > 3*time.Minute {
					continue
				}
				if did != "" {
					seenDeviceIDs[did] = true
				}
				devSummary.OnlineCount++
				if uid > 0 && d.OwnerUserID == uid {
					devSummary.OwnOnlineCount++
				} else {
					devSummary.TeamOnlineCount++
				}
			}
		}
	}

	repoByProject := map[string]int{}
	if h.repo != nil {
		for _, rp := range h.repo.Repositories() {
			if pid := strings.TrimSpace(rp.ProjectID); pid != "" {
				repoByProject[pid]++
			}
		}
	}

	allProjects := []domain.Project{}
	if h.repo != nil {
		allProjects = h.repo.Projects()
	}
	projects := make([]onboardingProjectSummary, 0, len(allProjects))
	tenantSnap, tenantSnapErr := defaultTenantStore.snapshot()
	teamAccess := false
	rbacUnavailable := false
	if authRequired() && !isAdmin && uid > 0 && teamFullAccessEnabled() {
		if rec, _, rbacErr := defaultGovStore.getUserRecordChecked(uid); rbacErr != nil {
			rbacUnavailable = true
		} else if !rec.Disabled {
			teamAccess = true
		}
	}
	if tenantSnapErr == nil && !isUnavailableTenantID(tid) && !rbacUnavailable {
		for _, p := range allProjects {
			if tenantSnap.projectTenant(p.ID) != tid {
				continue
			}
			if authRequired() && !isAdmin && uid > 0 && !teamAccess && !projectMemberReadsInSnapshot(p, tenantSnap, uid) {
				continue
			}
			hasRepo := repoByProject[p.ID] > 0 || strings.TrimSpace(p.DefaultRepositoryID) != ""
			hasCloneURL := false
			if h.repo != nil {
				for _, rp := range h.repo.Repositories() {
					if (strings.TrimSpace(rp.ProjectID) == p.ID || rp.ID == strings.TrimSpace(p.DefaultRepositoryID)) &&
						strings.TrimSpace(rp.CloneURL) != "" {
						hasCloneURL = true
						break
					}
				}
			}
			hasBaselineSnap := false
			if h.repo != nil {
				if spec, found, serr := h.repo.GetProjectWorkspaceSpec(p.ID); serr == nil && found {
					if strings.TrimSpace(spec.RepoCloneURL) != "" {
						hasCloneURL = true
					}
					if strings.TrimSpace(spec.BaselineSnapshotSHA256) != "" && strings.TrimSpace(spec.BaselineSnapshotPath) != "" {
						if _, serr := os.Stat(spec.BaselineSnapshotPath); serr == nil {
							hasBaselineSnap = true
						}
					}
				}
			}
			codeSourceReady := hasCloneURL || hasBaselineSnap
			onlineCompanions := devSummary.OwnOnlineCount + devSummary.TeamOnlineCount
			// Be honest: a project without a clone URL or baseline snapshot cannot be auto-prepared on another machine.
			runnable := codeSourceReady && (onlineRunners > 0 || onlineCompanions > 0)
			reason := ""
			switch {
			case !hasRepo && !codeSourceReady:
				reason = "项目尚未绑定代码仓库或上传基线快照"
			case !codeSourceReady && onlineRunners == 0:
				reason = "项目尚未绑定远程代码仓或上传基线快照（仅支持网页讨论，暂无法在其他设备一键准备代码）"
			case !codeSourceReady:
				reason = "项目尚未上传跨设备代码源（仅值班机可见本地目录）"
			case onlineRunners == 0 && onlineCompanions == 0:
				reason = "暂无在线值班机或成员执行设备"
			case onlineRunners > 0:
				reason = fmt.Sprintf("代码源已就绪 · 值班执行机在线（%d 台）", onlineRunners)
			default:
				reason = fmt.Sprintf("代码源已就绪 · 团队在线设备 %d 台可接单", onlineCompanions)
			}
			projects = append(projects, onboardingProjectSummary{
				ID:                  p.ID,
				Key:                 p.Key,
				Name:                p.Name,
				Description:         p.Description,
				DefaultRepositoryID: p.DefaultRepositoryID,
				HasRepository:       hasRepo,
				CodeSourceReady:     codeSourceReady,
				HasBaselineSnapshot: hasBaselineSnap,
				Runnable:            runnable,
				RunnableReason:      reason,
				OnlineRunners:       onlineRunners,
				OnlineCompanions:    onlineCompanions,
			})
		}
	}
	sort.Slice(projects, func(i, j int) bool {
		return projects[i].Name < projects[j].Name
	})
	return team, projects, devSummary
}

func requestOriginURL(r *http.Request) string {
	if r == nil || strings.TrimSpace(r.Host) == "" {
		return ""
	}
	scheme := "http"
	if r.TLS != nil || strings.EqualFold(strings.TrimSpace(r.Header.Get("X-Forwarded-Proto")), "https") {
		scheme = "https"
	}
	return scheme + "://" + strings.TrimSpace(r.Host)
}

// GET /start
// Shareable onboarding entry reusing /deploy/desktop and webuddy:// without embedding long-lived secrets in URLs.
func (h *collabOnboardingHandlers) serveStartPage(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	c.Header("X-Content-Type-Options", "nosniff")

	origin := requestOriginURL(c.Request)
	topicID := strings.TrimSpace(c.Query("topicId"))
	projectID := strings.TrimSpace(c.Query("projectId"))
	autoPair := strings.TrimSpace(c.Query("auto_pair"))
	loginError := strings.TrimSpace(c.Query("login_error"))
	feishuEnabled := h.feishuOAuthEnabled()

	var releaseIdx desktopReleaseIndex
	releaseAvailable := false
	if dir := resolveDesktopReleaseDir(); dir != "" {
		if idx, err := loadDesktopReleaseIndex(dir, "/deploy/desktop"); err == nil {
			releaseIdx = idx
			releaseAvailable = len(idx.Artifacts) > 0
		}
	}

	user, loggedIn := h.requestUser(c.Request, true)
	if !loggedIn || user == nil || user.IsGuest {
		user = nil
		loggedIn = false
	} else {
		user = h.annotateUser(user)
	}

	nextQuery := url.Values{}
	if topicID != "" {
		nextQuery.Set("topicId", topicID)
	}
	if projectID != "" {
		nextQuery.Set("projectId", projectID)
	}
	if autoPair != "" {
		nextQuery.Set("auto_pair", autoPair)
	}
	startNext := "/start"
	if encoded := nextQuery.Encode(); encoded != "" {
		startNext += "?" + encoded
	}
	feishuLoginHref := feishuLoginPath + "?next=" + url.QueryEscape(startNext)

	topicDeepLink := ""
	if topicID != "" {
		q := url.Values{}
		q.Set("topicId", topicID)
		if projectID != "" {
			q.Set("projectId", projectID)
		}
		if origin != "" {
			q.Set("server", origin)
		}
		topicDeepLink = "webuddy://topic?" + q.Encode()
	}

	wantJSON := strings.EqualFold(c.Query("format"), "json") || (c.GetHeader("Accept") != "" && !strings.Contains(c.GetHeader("Accept"), "text/html") && strings.Contains(c.GetHeader("Accept"), "application/json"))
	if wantJSON {
		c.JSON(http.StatusOK, gin.H{
			"ok":                 true,
			"serverUrl":          origin,
			"topicId":            topicID,
			"projectId":          projectID,
			"topicDeepLink":      topicDeepLink,
			"loggedIn":           loggedIn,
			"feishuLoginEnabled": feishuEnabled,
			"feishuLoginUrl":     feishuLoginHref,
			"desktopReleases":    releaseIdx,
			"releaseAvailable":   releaseAvailable,
			"deployDesktopUrl":   "/deploy/desktop",
		})
		return
	}

	var dlRows strings.Builder
	for _, a := range releaseIdx.Artifacts {
		if strings.EqualFold(a.Filename, "SHA256SUMS.txt") {
			continue
		}
		dlRows.WriteString(fmt.Sprintf(
			`<div class="dl-row" data-platform="%s" data-arch="%s"><div><div class="dl-title">%s</div><div class="dl-meta">%s</div></div><a class="btn btn-secondary" href="%s">下载安装包</a></div>`,
			html.EscapeString(a.Platform),
			html.EscapeString(a.Arch),
			html.EscapeString(a.Label),
			html.EscapeString(formatByteSize(a.Size)),
			html.EscapeString(a.Download),
		))
	}
	if dlRows.Len() == 0 {
		dlRows.WriteString(`<div class="empty">当前环境暂未上传桌面安装包，若已安装可直接进入第 2 步打开桌面端，或<a href="/deploy/desktop">查看安装说明与全部下载项</a>。</div>`)
	}

	signedInBanner := `<p class="hint">安装并打开 Webuddy 桌面端后，点击「连接团队」，填入下方团队地址和管理员发放的<strong>一次性邀请码</strong>即可直接加入团队。</p>`
	pairButtonHTML := ""
	feishuLoginButtonHTML := ""
	if loggedIn && user != nil {
		display := strings.TrimSpace(user.ChineseName)
		if display == "" {
			display = user.LoginName
		}
		feishuIDParts := make([]string, 0, 3)
		if oid := strings.TrimSpace(user.FeishuOpenID); oid != "" {
			feishuIDParts = append(feishuIDParts, "open_id: "+oid)
		}
		if uid := strings.TrimSpace(user.FeishuUnionID); uid != "" {
			feishuIDParts = append(feishuIDParts, "union_id: "+uid)
		}
		if fid := strings.TrimSpace(user.FeishuUserID); fid != "" {
			feishuIDParts = append(feishuIDParts, "user_id: "+fid)
		}
		feishuIDHTML := ""
		if len(feishuIDParts) > 0 {
			feishuIDHTML = fmt.Sprintf(`（飞书 ID：<code>%s</code>）`, html.EscapeString(strings.Join(feishuIDParts, " / ")))
		}
		signedInBanner = fmt.Sprintf(
			`<p class="hint">当前已登录为 <strong>%s</strong>%s。点击下方按钮一键打开桌面端并自动加入团队；如果桌面端未自动弹出，页面会直接展示短期配对码，复制后粘贴到桌面「连接团队」窗口即可。</p>`,
			html.EscapeString(display),
			feishuIDHTML,
		)
		pairButtonHTML = `<button type="button" id="wbPairBtn" class="btn btn-primary">一键打开桌面端并加入团队</button>`
	} else if feishuEnabled {
		signedInBanner = `<p class="hint">点击下方「使用飞书登录」完成身份验证，即可一键打开桌面端并自动加入团队；也可以直接使用管理员发放的<strong>一次性邀请码</strong>加入。</p>`
		feishuLoginButtonHTML = fmt.Sprintf(
			`<a id="wbFeishuLoginBtn" class="btn btn-primary" href="%s">使用飞书登录</a>`,
			html.EscapeString(feishuLoginHref),
		)
	}

	statusClass := "status"
	statusText := ""
	if loginError != "" {
		statusClass = "status show err"
		statusText = html.EscapeString(loginError)
	}

	topicActionHTML := ""
	if topicDeepLink != "" {
		topicActionHTML = fmt.Sprintf(
			`<button type="button" id="wbOpenTopicBtn" class="btn %s" data-deeplink="%s">在桌面端打开此议题</button>`,
			func() string {
				if pairButtonHTML == "" && feishuLoginButtonHTML == "" {
					return "btn-primary"
				}
				return "btn-secondary"
			}(),
			html.EscapeString(topicDeepLink),
		)
	}

	page := fmt.Sprintf(`<!doctype html>
<html lang="zh-CN">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1">
<title>开始使用 Webuddy 桌面端</title>
<style>
  body { font-family: -apple-system, BlinkMacSystemFont, "Segoe UI", Roboto, "PingFang SC", "Microsoft YaHei", sans-serif; background: #f6f7f9; color: #111827; margin: 0; padding: 32px 16px; }
  .wrap { max-width: 760px; margin: 0 auto; }
  h1 { font-size: 26px; margin: 0 0 8px; }
  .sub { color: #4b5563; font-size: 14px; line-height: 1.6; margin-bottom: 20px; }
  .steps { list-style: none; padding: 0; margin: 0 0 18px; display: grid; grid-template-columns: repeat(3, minmax(0, 1fr)); gap: 12px; }
  @media (max-width: 640px) { .steps { grid-template-columns: 1fr; } }
  .step { background: #fff; border: 1px solid #e5e7eb; border-radius: 12px; padding: 14px 16px; }
  .step-num { display: inline-flex; align-items: center; justify-content: center; width: 22px; height: 22px; border-radius: 999px; background: #eff6ff; color: #1d4ed8; font-size: 12px; font-weight: 700; margin-bottom: 8px; }
  .step-title { font-size: 14px; font-weight: 600; color: #111827; margin: 0 0 4px; }
  .step-desc { font-size: 12.5px; color: #4b5563; line-height: 1.5; margin: 0; }
  .card { background: #fff; border: 1px solid #e5e7eb; border-radius: 14px; padding: 20px; margin-bottom: 16px; }
  .card h2 { font-size: 16px; margin: 0 0 10px; }
  .hint { color: #374151; font-size: 14px; line-height: 1.6; margin: 0 0 14px; }
  .field { margin-bottom: 12px; }
  .field label { display: block; font-size: 12px; color: #6b7280; margin-bottom: 4px; }
  .field input { width: 100%%; box-sizing: border-box; height: 38px; border: 1px solid #d1d5db; border-radius: 8px; padding: 0 12px; font-size: 14px; }
  .actions { display: flex; flex-wrap: wrap; gap: 10px; margin-top: 12px; }
  .btn { display: inline-flex; align-items: center; justify-content: center; border-radius: 8px; padding: 9px 16px; font-size: 14px; font-weight: 500; text-decoration: none; cursor: pointer; border: 1px solid transparent; }
  .btn-primary { background: #2563eb; color: #fff; }
  .btn-primary:hover { background: #1d4ed8; }
  .btn-secondary { background: #fff; color: #111827; border-color: #d1d5db; }
  .btn-secondary:hover { background: #f9fafb; }
  .dl-row { display: flex; justify-content: space-between; align-items: center; gap: 12px; padding: 12px 0; border-bottom: 1px solid #f3f4f6; }
  .dl-row:last-child { border-bottom: none; padding-bottom: 0; }
  .dl-title { font-weight: 600; font-size: 14px; }
  .dl-meta { font-size: 12px; color: #6b7280; }
  .status { margin-top: 12px; padding: 10px 12px; border-radius: 8px; font-size: 13px; line-height: 1.5; display: none; }
  .status.show { display: block; }
  .status.err { background: #fef2f2; border: 1px solid #fecaca; color: #991b1b; }
  .status.info { background: #eff6ff; border: 1px solid #bfdbfe; color: #1e40af; }
  .status.ok { background: #ecfdf5; border: 1px solid #a7f3d0; color: #065f46; }
  .pair-fallback { margin-top: 14px; padding: 14px 16px; border-radius: 10px; background: #f8fafc; border: 1px solid #cbd5e1; display: none; }
  .pair-fallback.show { display: block; }
  .pair-fallback-title { font-size: 13.5px; font-weight: 600; color: #0f172a; margin: 0 0 6px; }
  .pair-fallback-desc { font-size: 12.5px; color: #475569; line-height: 1.55; margin: 0 0 10px; }
  .pair-code-row { display: flex; flex-wrap: wrap; align-items: center; gap: 10px; }
  .pair-code-value { font-family: ui-monospace, SFMono-Regular, Menlo, Monaco, Consolas, monospace; font-size: 17px; font-weight: 700; letter-spacing: 0.06em; padding: 8px 12px; border-radius: 8px; background: #fff; border: 1px solid #cbd5e1; color: #0f172a; user-select: all; }
  .pair-code-meta { font-size: 12px; color: #64748b; margin-top: 8px; }
  .guide-list { margin: 0; padding-left: 18px; color: #374151; font-size: 13.5px; line-height: 1.7; }
  .empty { color: #6b7280; font-size: 13px; padding: 8px 0; }
  .hidden { display: none !important; }
</style>
</head>
<body data-server-url="%s" data-topic-id="%s" data-project-id="%s">
<div class="wrap">
  <h1>开始使用 Webuddy 桌面端</h1>
  <div class="sub">只需三步即可加入团队工作台，在桌面窗口直接发起需求、在线体验效果并完成验收。</div>

  <ol class="steps" aria-label="上手三步骤">
    <li class="step">
      <span class="step-num">1</span>
      <div class="step-title">① 下载并安装 Webuddy 桌面端</div>
      <p class="step-desc">选择当前电脑对应的安装包完成安装；若已安装可直接进入下一步。</p>
    </li>
    <li class="step">
      <span class="step-num">2</span>
      <div class="step-title">② 一键打开或输入配对码加入团队</div>
      <p class="step-desc">点击一键打开桌面端；若未自动弹出，复制短期配对码粘贴到桌面「连接团队」窗口。</p>
    </li>
    <li class="step">
      <span class="step-num">3</span>
      <div class="step-title">③ 在桌面窗口直接发起与验收需求</div>
      <p class="step-desc">在一个桌面窗口内查看待办、在线试用最新效果并一键确认签收。</p>
    </li>
  </ol>

  <div class="card">
    <h2>① 下载并安装 Webuddy 桌面端</h2>
    %s
    <div class="actions">
      <a class="btn btn-secondary" href="/deploy/desktop">查看全部系统安装包</a>
    </div>
  </div>

  <div class="card">
    <h2>② 一键打开或输入配对码加入团队</h2>
    %s
    <div class="field">
      <label for="wbServerInput">团队地址</label>
      <input id="wbServerInput" type="url" value="%s" placeholder="https://your-team-address">
    </div>
    <div class="field">
      <label for="wbCodeInput">一次性邀请码或配对码（选填）</label>
      <input id="wbCodeInput" type="text" autocomplete="off" spellcheck="false" placeholder="例如 WB-XXXX-XXXX-XXXX">
    </div>
    <div class="actions">
      %s
      %s
      %s
      <button type="button" id="wbLaunchInviteBtn" class="btn btn-secondary">用邀请码打开桌面端</button>
      <button type="button" id="wbShowPairCodeBtn" class="btn btn-secondary hidden">桌面端未弹出？查看配对码</button>
    </div>
    <div id="wbStartStatus" class="%s" role="status" aria-live="polite">%s</div>
    <div id="wbPairFallback" class="pair-fallback" aria-live="polite">
      <div class="pair-fallback-title">桌面端未自动打开？请使用下方短期配对码手动加入</div>
      <p class="pair-fallback-desc">打开已安装的 Webuddy 桌面端，进入「连接团队」窗口，粘贴下方短期配对码并确认团队地址即可加入团队。</p>
      <div class="pair-code-row">
        <code id="wbPairCodeText" class="pair-code-value"></code>
        <button type="button" id="wbCopyPairCodeBtn" class="btn btn-primary">复制配对码</button>
        <button type="button" id="wbCopyServerBtn" class="btn btn-secondary">复制团队地址</button>
      </div>
      <div id="wbPairCodeMeta" class="pair-code-meta">该配对码仅短期有效且仅可使用一次，请勿转发给他人。</div>
    </div>
  </div>

  <div class="card">
    <h2>③ 在桌面窗口直接发起与验收需求</h2>
    <ul class="guide-list">
      <li>加入团队后，桌面首页会自动同步你的待处理事项与团队最新进展。</li>
      <li>收到新交付版本时，可直接点击「立即体验」在线试用，提出修改意见或一键签收。</li>
      <li>所有沟通记录、版本进展与验收结果都在桌面端实时同步，无需反复切换网页。</li>
    </ul>
  </div>
</div>
<script src="/start.js"></script>
</body>
</html>`,
		html.EscapeString(origin),
		html.EscapeString(topicID),
		html.EscapeString(projectID),
		dlRows.String(),
		signedInBanner,
		html.EscapeString(origin),
		feishuLoginButtonHTML,
		pairButtonHTML,
		topicActionHTML,
		statusClass,
		statusText,
	)
	c.Data(http.StatusOK, "text/html; charset=utf-8", []byte(page))
}

// GET /start.js
// External script for /start (complies with strict script-src 'self' CSP).
// Preserves user inputs if desktop app launch fails or is not yet installed,
// and displays a one-click copyable short-lived pairing code fallback.
func (h *collabOnboardingHandlers) serveStartScript(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	c.Header("X-Content-Type-Options", "nosniff")
	const js = `(function () {
  var statusEl = document.getElementById('wbStartStatus');
  var serverInput = document.getElementById('wbServerInput');
  var codeInput = document.getElementById('wbCodeInput');
  var feishuLoginBtn = document.getElementById('wbFeishuLoginBtn');
  var pairBtn = document.getElementById('wbPairBtn');
  var topicBtn = document.getElementById('wbOpenTopicBtn');
  var inviteBtn = document.getElementById('wbLaunchInviteBtn');
  var showPairBtn = document.getElementById('wbShowPairCodeBtn');
  var pairFallbackEl = document.getElementById('wbPairFallback');
  var pairCodeTextEl = document.getElementById('wbPairCodeText');
  var pairCodeMetaEl = document.getElementById('wbPairCodeMeta');
  var copyPairBtn = document.getElementById('wbCopyPairCodeBtn');
  var copyServerBtn = document.getElementById('wbCopyServerBtn');
  var body = document.body || {};
  var topicId = (body.dataset && body.dataset.topicId) || '';
  var projectId = (body.dataset && body.dataset.projectId) || '';
  var currentPairCode = '';
  var currentPairExpiresAt = '';
  var searchParams = null;
  try {
    searchParams = new URLSearchParams(window.location.search || '');
  } catch (e) {}
  var loginErrorParam = searchParams ? (searchParams.get('login_error') || '').trim() : '';

  function showStatus(msg, kind) {
    if (!statusEl) return;
    statusEl.textContent = msg;
    var cls = 'info';
    if (kind === 'err') cls = 'err';
    else if (kind === 'ok') cls = 'ok';
    statusEl.className = 'status show ' + cls;
  }

  function showPairCodeFallback(code, expiresAt, customStatus) {
    if (!code) return;
    currentPairCode = code;
    currentPairExpiresAt = expiresAt || '';
    if (pairCodeTextEl) pairCodeTextEl.textContent = code;
    if (pairCodeMetaEl) {
      var hint = '该短期配对码仅可使用一次，请打开桌面端「连接团队」窗口粘贴使用。';
      if (currentPairExpiresAt) {
        try {
          var d = new Date(currentPairExpiresAt);
          if (!isNaN(d.getTime())) {
            hint = '有效至 ' + d.toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' }) + '，仅可使用一次。请打开桌面端「连接团队」窗口粘贴使用。';
          }
        } catch (e) {}
      }
      pairCodeMetaEl.textContent = hint;
    }
    if (pairFallbackEl) pairFallbackEl.className = 'pair-fallback show';
    if (copyPairBtn) copyPairBtn.textContent = '复制配对码';
    if (customStatus) showStatus(customStatus, 'info');
  }

  function copyPlainText(text, onDone) {
    if (!text) return;
    if (navigator.clipboard && typeof navigator.clipboard.writeText === 'function') {
      navigator.clipboard.writeText(text).then(function () {
        onDone(true);
      }).catch(function () {
        onDone(legacyCopy(text));
      });
      return;
    }
    onDone(legacyCopy(text));
  }

  function legacyCopy(text) {
    try {
      var ta = document.createElement('textarea');
      ta.value = text;
      ta.setAttribute('readonly', '');
      ta.style.position = 'fixed';
      ta.style.opacity = '0';
      document.body.appendChild(ta);
      ta.select();
      var ok = document.execCommand('copy');
      document.body.removeChild(ta);
      return Boolean(ok);
    } catch (e) {
      return false;
    }
  }

  function launchDeepLink(url, fallbackMsg, onFallback) {
    var blurred = false;
    var onBlur = function () { blurred = true; };
    var onVis = function () { if (document.hidden) blurred = true; };
    window.addEventListener('blur', onBlur, { once: true });
    document.addEventListener('visibilitychange', onVis, { once: true });
    showStatus('正在尝试打开 Webuddy 桌面端…', 'info');
    try {
      window.location.href = url;
    } catch (e) {
      blurred = false;
    }
    window.setTimeout(function () {
      window.removeEventListener('blur', onBlur);
      document.removeEventListener('visibilitychange', onVis);
      if (!blurred) {
        if (typeof onFallback === 'function') onFallback();
        showStatus(
          fallbackMsg || '未能自动打开桌面客户端。您的输入已保留，请先下载安装桌面端，或在桌面端「连接团队」窗口粘贴配对码加入。',
          'err'
        );
      }
    }, 1800);
  }

  if (copyPairBtn) {
    copyPairBtn.addEventListener('click', function () {
      if (!currentPairCode) return;
      copyPlainText(currentPairCode, function (ok) {
        if (ok) {
          copyPairBtn.textContent = '已复制 ✓';
          showStatus('已复制短期配对码，请打开 Webuddy 桌面端，在「连接团队」窗口中粘贴并确认加入。', 'ok');
          window.setTimeout(function () {
            if (copyPairBtn) copyPairBtn.textContent = '复制配对码';
          }, 2400);
        } else {
          showStatus('请手动选中并复制上方配对码，再粘贴到桌面端「连接团队」窗口。', 'info');
        }
      });
    });
  }

  if (copyServerBtn) {
    copyServerBtn.addEventListener('click', function () {
      var server = (serverInput && serverInput.value ? serverInput.value.trim() : '');
      if (!server) return;
      copyPlainText(server, function (ok) {
        if (ok) {
          copyServerBtn.textContent = '已复制地址 ✓';
          showStatus('已复制团队地址，可在桌面端「连接团队」窗口中直接粘贴。', 'ok');
          window.setTimeout(function () {
            if (copyServerBtn) copyServerBtn.textContent = '复制团队地址';
          }, 2400);
        }
      });
    });
  }

  if (showPairBtn) {
    showPairBtn.addEventListener('click', function () {
      if (!currentPairCode) return;
      showPairCodeFallback(
        currentPairCode,
        currentPairExpiresAt,
        '已为您展示短期配对码。您的输入已保留，请点击「复制配对码」后粘贴到桌面端「连接团队」窗口。'
      );
    });
  }

  if (pairBtn) {
    pairBtn.addEventListener('click', function () {
      pairBtn.disabled = true;
      showStatus('正在为您准备一次性短期配对码…', 'info');
      fetch('/api/onboarding/pair-codes', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        credentials: 'same-origin',
        body: JSON.stringify({ topicId: topicId, projectId: projectId })
      })
        .then(function (res) {
          return res.json().then(function (data) { return { ok: res.ok, data: data }; });
        })
        .then(function (res) {
          if (!res.ok || !res.data || !res.data.deepLink) {
            throw new Error((res.data && res.data.error) || '生成配对码失败，请重试');
          }
          currentPairCode = res.data.code || '';
          currentPairExpiresAt = res.data.expiresAt || '';
          if (currentPairCode && showPairBtn) {
            showPairBtn.classList.remove('hidden');
          }
          launchDeepLink(
            res.data.deepLink,
            '未能自动打开桌面端。您的输入已保留，请点击下方「复制配对码」，手动打开 Webuddy 桌面端并在「连接团队」窗口中粘贴加入。',
            function () {
              showPairCodeFallback(currentPairCode, currentPairExpiresAt);
            }
          );
        })
        .catch(function (err) {
          showStatus((err && err.message) || '生成配对码失败，请重试', 'err');
        })
        .finally(function () {
          pairBtn.disabled = false;
        });
    });
  }

  if (topicBtn) {
    topicBtn.addEventListener('click', function () {
      var link = topicBtn.getAttribute('data-deeplink') || '';
      if (!link) return;
      launchDeepLink(
        link,
        '未能自动打开桌面端。您的输入已保留，请确认已安装并启动 Webuddy 桌面端后重试。'
      );
    });
  }

  if (inviteBtn) {
    inviteBtn.addEventListener('click', function () {
      var code = (codeInput && codeInput.value ? codeInput.value.trim() : '');
      var server = (serverInput && serverInput.value ? serverInput.value.trim() : '');
      if (!code) {
        showStatus('请先输入管理员提供的一次性邀请码，或在桌面端「连接团队」窗口中输入。', 'err');
        if (codeInput) codeInput.focus();
        return;
      }
      var params = new URLSearchParams();
      params.set('code', code);
      if (server) params.set('server', server);
      if (topicId) params.set('topicId', topicId);
      if (projectId) params.set('projectId', projectId);
      launchDeepLink(
        'webuddy://pair?' + params.toString(),
        '未能自动打开桌面端。您的输入已保留，请手动打开 Webuddy 桌面端，在「连接团队」窗口粘贴该邀请码即可加入。',
        function () {
          showPairCodeFallback(code, '');
        }
      );
    });
  }

  if (loginErrorParam) {
    showStatus(loginErrorParam, 'err');
  }
  if (/Lark|Feishu/i.test((navigator && navigator.userAgent) || '') && !pairBtn && feishuLoginBtn && feishuLoginBtn.href && !loginErrorParam) {
    window.location.replace(feishuLoginBtn.href);
    return;
  }
  var autoPairDone = false;
  if (!autoPairDone && pairBtn && searchParams && searchParams.get('auto_pair') === '1') {
    autoPairDone = true;
    pairBtn.click();
  }
})();
`
	c.Data(http.StatusOK, "application/javascript; charset=utf-8", []byte(js))
}

var errOnboardingStoreUnavailable = errors.New("onboarding store unavailable")
