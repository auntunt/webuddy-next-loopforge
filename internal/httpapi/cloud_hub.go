package httpapi

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"agentflow/internal/auth"
	"agentflow/internal/domain"
	"agentflow/internal/repo"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

type cloudHubHandlers struct {
	*deps
	onboarding *collabOnboardingHandlers
	workItems  *workItemsHandlers
}

var (
	hubVaultKeyOnce sync.Once
	hubVaultKeyMem  []byte
)

func hubVaultKey() []byte {
	for _, envName := range []string{"WEBUDDY_KEY_VAULT_SECRET", "AGENTFLOW_SESSION_SECRET"} {
		if raw := strings.TrimSpace(os.Getenv(envName)); raw != "" {
			sum := sha256.Sum256([]byte("webuddy-cloud-hub-vault-v1:" + raw))
			return sum[:]
		}
	}
	hubVaultKeyOnce.Do(func() {
		// Ephemeral per-process fallback when no explicit secret is configured (dev/test only).
		buf := make([]byte, 32)
		if _, err := rand.Read(buf); err != nil {
			sum := sha256.Sum256([]byte("webuddy-cloud-hub-vault-dev-fallback"))
			buf = sum[:]
		}
		hubVaultKeyMem = buf
	})
	return hubVaultKeyMem
}

func encryptHubSecret(plaintext string) (ciphertext, fingerprint, masked string, err error) {
	trimmed := strings.TrimSpace(plaintext)
	if trimmed == "" {
		return "", "", "", errors.New("API Key 不能为空")
	}
	key := hubVaultKey()
	block, err := aes.NewCipher(key)
	if err != nil {
		return "", "", "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", "", "", err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return "", "", "", err
	}
	sealed := gcm.Seal(nonce, nonce, []byte(trimmed), nil)
	sum := sha256.Sum256([]byte(trimmed))
	return "v1:" + base64.StdEncoding.EncodeToString(sealed), hex.EncodeToString(sum[:6]), maskAPIKeySecret(trimmed), nil
}

func decryptHubSecret(encoded string) (string, error) {
	raw := strings.TrimPrefix(strings.TrimSpace(encoded), "v1:")
	data, err := base64.StdEncoding.DecodeString(raw)
	if err != nil {
		return "", err
	}
	block, err := aes.NewCipher(hubVaultKey())
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	ns := gcm.NonceSize()
	if len(data) < ns {
		return "", errors.New("invalid ciphertext")
	}
	plain, err := gcm.Open(nil, data[:ns], data[ns:], nil)
	if err != nil {
		return "", err
	}
	return string(plain), nil
}

func maskAPIKeySecret(secret string) string {
	s := strings.TrimSpace(secret)
	if len(s) < 10 {
		return "••••"
	}
	prefixLen := 3
	if strings.HasPrefix(s, "sk-ant-") {
		prefixLen = 7
	} else if strings.HasPrefix(s, "sk-proj-") {
		prefixLen = 8
	} else if strings.HasPrefix(s, "AIza") {
		prefixLen = 4
	} else if idx := strings.IndexAny(s[:min(8, len(s))], "-_"); idx >= 2 {
		prefixLen = idx + 1
	}
	if prefixLen >= len(s)-4 {
		prefixLen = 2
	}
	return s[:prefixLen] + "••••" + s[len(s)-4:]
}

func defaultProviderEnvVar(provider string) string {
	switch strings.ToLower(strings.TrimSpace(provider)) {
	case "anthropic":
		return "ANTHROPIC_API_KEY"
	case "openai":
		return "OPENAI_API_KEY"
	case "google", "gemini":
		return "GEMINI_API_KEY"
	case "codebuddy":
		return "CODEBUDDY_API_KEY"
	case "ark", "volcengine":
		return "ARK_API_KEY"
	default:
		return "CUSTOM_API_KEY"
	}
}

func (h *cloudHubHandlers) requireActor(c *gin.Context) (*auth.User, string, bool) {
	u, ok := h.requestUser(c.Request, true)
	if authRequired() && (!ok || u == nil || u.IsGuest || u.ID <= 0) {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "请先登录", "code": "unauthorized"})
		return nil, "", false
	}
	if u == nil {
		u = &auth.User{ID: 0, LoginName: "guest", ChineseName: "本地访客"}
	}
	tenantID := h.currentActiveTenant(c.Request)
	if tenantID == "" {
		tenantID = DefaultTenantID
	}
	return u, tenantID, true
}

func userLabel(u *auth.User) string {
	if u == nil {
		return ""
	}
	if name := strings.TrimSpace(u.ChineseName); name != "" {
		return name
	}
	return strings.TrimSpace(u.LoginName)
}

func parseUsageRange(raw string) (string, time.Time, int) {
	now := time.Now().UTC()
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "7d":
		return "7d", today.AddDate(0, 0, -6), 7
	case "30d":
		return "30d", today.AddDate(0, 0, -29), 30
	case "all":
		return "all", time.Time{}, 14
	default:
		return "14d", today.AddDate(0, 0, -13), 14
	}
}

func utcDayStart(t time.Time) time.Time {
	u := t.UTC()
	return time.Date(u.Year(), u.Month(), u.Day(), 0, 0, 0, 0, time.UTC)
}

func (h *cloudHubHandlers) aggregateUsage(userID int64, tenantID string, includeTeam bool, rangeKey string) (domain.TokenUsageSummary, []domain.TokenUsageEvent, error) {
	normRange, since, chartDays := parseUsageRange(rangeKey)
	events, err := h.repo.ListTokenUsageEvents(userID, tenantID, includeTeam, since, 1000)
	if err != nil {
		return domain.TokenUsageSummary{}, nil, err
	}
	scope := "mine"
	if includeTeam {
		scope = "team"
	}
	summary := domain.TokenUsageSummary{
		Range:       normRange,
		Scope:       scope,
		ByModel:     []domain.TokenUsageBucket{},
		ByDevice:    []domain.TokenUsageBucket{},
		ByKeySource: []domain.TokenUsageBucket{},
		DailySeries: []domain.TokenUsageBucket{},
	}

	byModel := map[string]*domain.TokenUsageBucket{}
	byDevice := map[string]*domain.TokenUsageBucket{}
	bySource := map[string]*domain.TokenUsageBucket{}
	byDay := map[string]*domain.TokenUsageBucket{}

	today := utcDayStart(time.Now().UTC())
	for i := chartDays - 1; i >= 0; i-- {
		day := today.AddDate(0, 0, -i).Format("2006-01-02")
		byDay[day] = &domain.TokenUsageBucket{Key: day, Label: day[5:]}
	}

	add := func(m map[string]*domain.TokenUsageBucket, key, label string, ev domain.TokenUsageEvent) {
		if strings.TrimSpace(key) == "" {
			key = "unknown"
		}
		if strings.TrimSpace(label) == "" {
			label = key
		}
		b, ok := m[key]
		if !ok {
			b = &domain.TokenUsageBucket{Key: key, Label: label}
			m[key] = b
		}
		b.InputTokens += ev.InputTokens
		b.OutputTokens += ev.OutputTokens
		b.CachedTokens += ev.CachedTokens
		b.TotalTokens += ev.TotalTokens
		b.EventCount++
	}

	sourceLabel := func(s string) string {
		switch s {
		case "team_shared":
			return "团队共享 Key"
		case "platform":
			return "平台托管 Key"
		default:
			return "个人自有 Key"
		}
	}

	for _, ev := range events {
		summary.InputTokens += ev.InputTokens
		summary.OutputTokens += ev.OutputTokens
		summary.CachedTokens += ev.CachedTokens
		summary.TotalTokens += ev.TotalTokens
		summary.EventCount++

		modelKey := nonEmptyStr(ev.Model, nonEmptyStr(ev.ToolID, "unknown"))
		add(byModel, modelKey, modelKey, ev)

		devKey := nonEmptyStr(ev.DeviceID, "cloud")
		devLabel := nonEmptyStr(ev.DeviceName, devKey)
		add(byDevice, devKey, devLabel, ev)

		src := nonEmptyStr(ev.KeySource, "personal")
		add(bySource, src, sourceLabel(src), ev)

		if !ev.RecordedAt.IsZero() {
			day := ev.RecordedAt.UTC().Format("2006-01-02")
			if b, ok := byDay[day]; ok {
				b.InputTokens += ev.InputTokens
				b.OutputTokens += ev.OutputTokens
				b.CachedTokens += ev.CachedTokens
				b.TotalTokens += ev.TotalTokens
				b.EventCount++
			}
		}
	}

	sortBuckets := func(m map[string]*domain.TokenUsageBucket) []domain.TokenUsageBucket {
		out := make([]domain.TokenUsageBucket, 0, len(m))
		for _, b := range m {
			out = append(out, *b)
		}
		sort.Slice(out, func(i, j int) bool {
			if out[i].TotalTokens != out[j].TotalTokens {
				return out[i].TotalTokens > out[j].TotalTokens
			}
			return out[i].Key < out[j].Key
		})
		return out
	}

	daily := make([]domain.TokenUsageBucket, 0, len(byDay))
	for _, b := range byDay {
		daily = append(daily, *b)
	}
	sort.Slice(daily, func(i, j int) bool { return daily[i].Key < daily[j].Key })

	summary.ByModel = sortBuckets(byModel)
	summary.ByDevice = sortBuckets(byDevice)
	summary.ByKeySource = sortBuckets(bySource)
	summary.DailySeries = daily
	return summary, events, nil
}

func (h *cloudHubHandlers) mergedDevices(user *auth.User, tenantID string, includeTeam bool) ([]domain.CompanionDevice, error) {
	devices, err := h.repo.ListCompanionDevices(user.ID, tenantID, includeTeam)
	if err != nil {
		return nil, err
	}
	seen := map[string]int{}
	for i := range devices {
		seen[devices[i].DeviceID] = i
	}
	// Enrich/synthesize devices seen via cross-device workspace session syncs.
	syncs, err := h.listScopedWorkspaceSessions(user, "", "", includeTeam, 100)
	if err == nil {
		for _, ss := range syncs {
			did := strings.TrimSpace(ss.DeviceID)
			if did == "" {
				continue
			}
			if idx, ok := seen[did]; ok {
				if devices[idx].DeviceName == "" || devices[idx].DeviceName == did {
					if ss.DeviceName != "" {
						devices[idx].DeviceName = ss.DeviceName
					}
				}
				if devices[idx].DeviceOS == "" {
					devices[idx].DeviceOS = ss.DeviceOS
				}
				continue
			}
			tools := []string{}
			if ss.ToolID != "" {
				tools = []string{ss.ToolID}
			}
			seen[did] = len(devices)
			devices = append(devices, domain.CompanionDevice{
				DeviceID:        did,
				OwnerUserID:     ss.OwnerUserID,
				OwnerName:       ss.OwnerName,
				TenantID:        ss.TenantID,
				DeviceName:      nonEmptyStr(ss.DeviceName, did),
				DeviceOS:        ss.DeviceOS,
				CLITools:        tools,
				ActiveWorktrees: 1,
				ActiveSessions:  1,
				Status:          "active",
				Online:          time.Since(ss.SyncedAt) < 90*time.Second,
				LastHeartbeatAt: ss.SyncedAt,
				CreatedAt:       ss.CreatedAt,
				UpdatedAt:       ss.UpdatedAt,
				Synthesized:     true,
			})
		}
	}
	sort.Slice(devices, func(i, j int) bool {
		if devices[i].Online != devices[j].Online {
			return devices[i].Online
		}
		if devices[i].Status != devices[j].Status {
			return devices[i].Status == "active"
		}
		return devices[i].LastHeartbeatAt.After(devices[j].LastHeartbeatAt)
	})
	return devices, nil
}

func (h *cloudHubHandlers) listPendingPairCodes(userID int64) []onboardingInviteDTO {
	if h.onboarding == nil || h.onboarding.store == nil {
		return []onboardingInviteDTO{}
	}
	now := h.onboarding.store.now()
	h.onboarding.store.mu.Lock()
	defer h.onboarding.store.mu.Unlock()
	out := []onboardingInviteDTO{}
	for _, rec := range h.onboarding.store.records {
		if rec.Kind != onboardingKindPair || rec.TargetUserID != userID {
			continue
		}
		st := rec.statusAt(now)
		if st != "active" {
			continue
		}
		dto := onboardingInviteDTO{
			ID:                rec.ID,
			CodePrefix:        rec.CodePrefix,
			Kind:              rec.Kind,
			TenantID:          rec.TenantID,
			ProjectIDs:        rec.ProjectIDs,
			Role:              rec.Role,
			TargetUserID:      rec.TargetUserID,
			TargetLoginName:   rec.TargetLoginName,
			TargetChineseName: rec.TargetChineseName,
			Status:            st,
			CreatedByName:     rec.CreatedByName,
			CreatedAt:         rec.CreatedAt.Format(time.RFC3339),
			ExpiresAt:         rec.ExpiresAt.Format(time.RFC3339),
		}
		out = append(out, dto)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt > out[j].CreatedAt })
	return out
}

func (h *cloudHubHandlers) accessibleProjects(user *auth.User) []gin.H {
	all := h.repo.Projects()
	out := make([]gin.H, 0, len(all))
	for _, p := range all {
		if authRequired() && user.ID > 0 && !h.isPlatformAdminUser(user) && !h.projectMemberReads(p.ID, user.ID) {
			continue
		}
		out = append(out, gin.H{
			"id":   p.ID,
			"key":  p.Key,
			"name": p.Name,
		})
	}
	return out
}

func (h *cloudHubHandlers) listScopedWorkspaceSessions(user *auth.User, projectID, deviceID string, includeTeam bool, limit int) ([]domain.WorkspaceSessionSync, error) {
	f := repo.WorkspaceSessionSyncFilter{
		ProjectID: strings.TrimSpace(projectID),
		DeviceID:  strings.TrimSpace(deviceID),
		Limit:     limit,
	}
	if includeTeam {
		for _, p := range h.accessibleProjects(user) {
			if id, ok := p["id"].(string); ok && id != "" {
				f.ProjectIDs = append(f.ProjectIDs, id)
			}
		}
		// Enforce identical privacy boundary as /api/v1/workspace-sessions?scope=team:
		// private cross-device syncs MUST NEVER leak into team lists.
		f.SharedOnly = true
		if len(f.ProjectIDs) == 0 && authRequired() {
			return []domain.WorkspaceSessionSync{}, nil
		}
	} else if user != nil && user.ID > 0 {
		f.OwnerUserID = user.ID
	}
	return h.repo.ListWorkspaceSessionSyncs(f)
}

func (h *cloudHubHandlers) isPlatformAdminUser(u *auth.User) bool {
	if u == nil || u.IsGuest {
		return false
	}
	if h.isStrictPlatformAdminLogin(u.LoginName) {
		return true
	}
	if teamFullAccessEnabled() && u.ID > 0 && !h.isUserDisabled(u.ID, u.LoginName) {
		return true
	}
	if rec, ok := defaultGovStore.getUserRecord(u.ID); ok && rec.Role == "admin" && !rec.Disabled {
		return true
	}
	return false
}

// GET /api/v1/hub/overview?scope=mine|team&range=14d
func (h *cloudHubHandlers) overview(c *gin.Context) {
	user, tenantID, ok := h.requireActor(c)
	if !ok {
		return
	}
	includeTeam := strings.EqualFold(c.Query("scope"), "team")
	rangeKey := c.DefaultQuery("range", "14d")

	devices, _ := h.mergedDevices(user, tenantID, includeTeam)
	onlineDevices := 0
	activeDevices := 0
	for _, d := range devices {
		if d.Status == "active" {
			activeDevices++
		}
		if d.Online {
			onlineDevices++
		}
	}

	usage, recentUsage, err := h.aggregateUsage(user.ID, tenantID, includeTeam, rangeKey)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	if len(recentUsage) > 12 {
		recentUsage = recentUsage[:12]
	}

	sessions, _ := h.listScopedWorkspaceSessions(user, "", "", includeTeam, 20)
	topSessions := sessions
	if len(topSessions) > 5 {
		topSessions = topSessions[:5]
	}

	atoms, _ := h.repo.ListTasteAtoms(repo.TasteAtomFilter{TenantID: tenantID})
	publishedRules, candidateRules := 0, 0
	for _, a := range atoms {
		if a.Status == "published" {
			publishedRules++
		} else if a.Status == "candidate" || a.Status == "approved" {
			candidateRules++
		}
	}
	kbDocs := defaultSharedKBStore.list(tenantID, "", "")

	keys, _ := h.repo.ListSharedAPIKeysByTenant(tenantID, user.ID)
	myKeys, sharedKeys := 0, 0
	for _, k := range keys {
		if k.OwnerUserID == user.ID {
			myKeys++
		} else if k.CanUserView(user.ID, tenantID) {
			sharedKeys++
		}
	}
	cliTokens := len(h.repo.APITokens(user.ID))

	c.JSON(http.StatusOK, gin.H{
		"user": gin.H{
			"id":          user.ID,
			"loginName":   user.LoginName,
			"chineseName": user.ChineseName,
			"displayName": userLabel(user),
			"isAdmin":     h.isPlatformAdmin(c.Request),
			"tenantId":    tenantID,
		},
		"projects": h.accessibleProjects(user),
		"scope":    usage.Scope,
		"stats": gin.H{
			"onlineDevices":  onlineDevices,
			"activeDevices":  activeDevices,
			"totalDevices":   len(devices),
			"syncedSessions": len(sessions),
			"publishedRules": publishedRules,
			"candidateRules": candidateRules,
			"sharedDocs":     len(kbDocs),
			"myKeys":         myKeys,
			"sharedWithMe":   sharedKeys,
			"cliTokens":      cliTokens,
		},
		"usage":          usage,
		"recentUsage":    recentUsage,
		"recentSessions": topSessions,
		"devices":        devices,
	})
}

// GET /api/v1/hub/devices?scope=mine|team
func (h *cloudHubHandlers) listDevices(c *gin.Context) {
	user, tenantID, ok := h.requireActor(c)
	if !ok {
		return
	}
	includeTeam := strings.EqualFold(c.Query("scope"), "team")
	devices, err := h.mergedDevices(user, tenantID, includeTeam)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"items":            devices,
		"pendingPairCodes": h.listPendingPairCodes(user.ID),
		"scope":            map[bool]string{true: "team", false: "mine"}[includeTeam],
	})
}

type hubUsageEventInput struct {
	ID           string `json:"id"`
	ProjectID    string `json:"projectId"`
	SessionID    string `json:"sessionId"`
	WorkItemID   string `json:"workItemId"`
	Title        string `json:"title"`
	ToolID       string `json:"toolId"`
	Provider     string `json:"provider"`
	Model        string `json:"model"`
	KeyID        string `json:"keyId"`
	KeySource    string `json:"keySource"`
	InputTokens  int64  `json:"inputTokens"`
	OutputTokens int64  `json:"outputTokens"`
	CachedTokens int64  `json:"cachedTokens"`
	TotalTokens  int64  `json:"totalTokens"`
	RecordedAt   string `json:"recordedAt"`
}

func (h *cloudHubHandlers) ingestUsageEvents(user *auth.User, tenantID, deviceID, deviceName string, inputs []hubUsageEventInput) (recorded int, skipped int, errMsg string, status int) {
	if len(inputs) > 100 {
		inputs = inputs[:100]
	}
	for _, in := range inputs {
		total := in.TotalTokens
		if total <= 0 {
			total = in.InputTokens + in.OutputTokens
		}
		if total <= 0 {
			skipped++
			continue
		}
		evID := strings.TrimSpace(in.ID)
		if evID == "" {
			evID = "tok_" + randomID()
		}
		keySource := strings.ToLower(strings.TrimSpace(in.KeySource))
		if keySource != "team_shared" && keySource != "platform" {
			keySource = "personal"
		}
		keyID := strings.TrimSpace(in.KeyID)
		if keyID != "" {
			k, found, kerr := h.repo.GetSharedAPIKey(keyID)
			if kerr != nil || !found || !k.CanUserView(user.ID, tenantID) || k.Status != "active" {
				return recorded, skipped, "引用的共享 Key 无效、已暂停或无权使用", http.StatusForbidden
			}
			if k.DailyTokenLimit > 0 {
				usedToday, _ := h.repo.SharedKeyTokensUsedSince(k.ID, utcDayStart(time.Now().UTC()))
				if usedToday+total > k.DailyTokenLimit {
					return recorded, skipped, "已超过该共享 Key 的每日 Token 额度上限", http.StatusTooManyRequests
				}
			}
			if k.OwnerUserID != user.ID {
				keySource = "team_shared"
			}
		}
		recAt := time.Now().UTC()
		if raw := strings.TrimSpace(in.RecordedAt); raw != "" {
			if parsed, perr := time.Parse(time.RFC3339, raw); perr == nil {
				recAt = parsed.UTC()
			}
		}
		ev := domain.TokenUsageEvent{
			ID:           evID,
			TenantID:     tenantID,
			UserID:       user.ID,
			UserName:     userLabel(user),
			ProjectID:    strings.TrimSpace(in.ProjectID),
			DeviceID:     strings.TrimSpace(deviceID),
			DeviceName:   strings.TrimSpace(deviceName),
			SessionID:    strings.TrimSpace(in.SessionID),
			WorkItemID:   strings.TrimSpace(in.WorkItemID),
			Title:        redactWorkspaceSyncText(strings.TrimSpace(in.Title)),
			ToolID:       strings.TrimSpace(in.ToolID),
			Provider:     strings.ToLower(strings.TrimSpace(in.Provider)),
			Model:        strings.TrimSpace(in.Model),
			KeyID:        keyID,
			KeySource:    keySource,
			InputTokens:  max(int64(0), in.InputTokens),
			OutputTokens: max(int64(0), in.OutputTokens),
			CachedTokens: max(int64(0), in.CachedTokens),
			TotalTokens:  total,
			RecordedAt:   recAt,
		}
		inserted, ierr := h.repo.RecordTokenUsageEvent(ev)
		if ierr != nil {
			return recorded, skipped, ierr.Error(), http.StatusInternalServerError
		}
		if inserted {
			recorded++
			if keyID != "" {
				_ = h.repo.IncrementSharedKeyUsage(keyID, total)
			}
		} else {
			skipped++
		}
	}
	return recorded, skipped, "", http.StatusOK
}

// POST /api/v1/hub/devices/heartbeat
func (h *cloudHubHandlers) deviceHeartbeat(c *gin.Context) {
	user, tenantID, ok := h.requireActor(c)
	if !ok {
		return
	}
	var body struct {
		DeviceID        string               `json:"deviceId"`
		DeviceName      string               `json:"deviceName"`
		DeviceOS        string               `json:"deviceOs"`
		ClientVersion   string               `json:"clientVersion"`
		ListenAddr      string               `json:"listenAddr"`
		CLITools        []string             `json:"cliTools"`
		ActiveWorktrees int                  `json:"activeWorktrees"`
		ActiveSessions  int                  `json:"activeSessions"`
		UsageEvents     []hubUsageEventInput `json:"usageEvents"`
	}
	if !decode(c, &body) {
		return
	}
	deviceID := strings.TrimSpace(body.DeviceID)
	if deviceID == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "deviceId is required"})
		return
	}
	saved, err := h.repo.UpsertCompanionDevice(domain.CompanionDevice{
		DeviceID:        deviceID,
		OwnerUserID:     user.ID,
		OwnerName:       userLabel(user),
		TenantID:        tenantID,
		DeviceName:      nonEmptyStr(strings.TrimSpace(body.DeviceName), deviceID),
		DeviceOS:        strings.TrimSpace(body.DeviceOS),
		ClientVersion:   strings.TrimSpace(body.ClientVersion),
		ListenAddr:      strings.TrimSpace(body.ListenAddr),
		CLITools:        body.CLITools,
		ActiveWorktrees: max(0, body.ActiveWorktrees),
		ActiveSessions:  max(0, body.ActiveSessions),
	})
	if errors.Is(err, repo.ErrDeviceRevoked) {
		c.JSON(http.StatusForbidden, gin.H{"error": "该设备已被解绑或吊销，请重新配对", "code": "device_revoked"})
		return
	}
	if err != nil {
		c.JSON(http.StatusForbidden, gin.H{"error": err.Error()})
		return
	}
	recorded := 0
	if len(body.UsageEvents) > 0 {
		var errMsg string
		var status int
		recorded, _, errMsg, status = h.ingestUsageEvents(user, tenantID, saved.DeviceID, saved.DeviceName, body.UsageEvents)
		if errMsg != "" {
			c.JSON(status, gin.H{"error": errMsg, "device": saved})
			return
		}
	}
	defaultADEUserEventHub.publish("device_changed", "", saved.DeviceID, user.ID)
	c.JSON(http.StatusOK, gin.H{"ok": true, "device": saved, "usageRecorded": recorded})
}

// POST /api/v1/hub/devices/pair-code
func (h *cloudHubHandlers) createDevicePairCode(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	user, tenantID, ok := h.requireActor(c)
	if !ok {
		return
	}
	if user.ID <= 0 {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "请先登录后再生成设备配对码"})
		return
	}
	var req struct {
		ProjectID  string `json:"projectId"`
		Label      string `json:"label"`
		TTLSeconds int    `json:"ttlSeconds"`
	}
	if c.Request.ContentLength > 0 {
		if !decode(c, &req) {
			return
		}
	}
	ttl := 10 * time.Minute
	if req.TTLSeconds >= 30 && req.TTLSeconds <= 1800 {
		ttl = time.Duration(req.TTLSeconds) * time.Second
	}
	formatted, _, codeHash, prefix, err := generateOnboardingCode(onboardingKindPair)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "生成配对码失败"})
		return
	}
	now := h.onboarding.store.now()
	var projectIDs []string
	if pid := strings.TrimSpace(req.ProjectID); pid != "" {
		projectIDs = []string{pid}
	}
	rec := &onboardingInviteRecord{
		ID:                "pair_" + randomID(),
		CodeHash:          codeHash,
		CodePrefix:        prefix,
		Kind:              onboardingKindPair,
		TenantID:          tenantID,
		ProjectIDs:        projectIDs,
		Role:              "member",
		TargetUserID:      user.ID,
		TargetLoginName:   user.LoginName,
		TargetChineseName: userLabel(user),
		Label:             strings.TrimSpace(req.Label),
		CreatedByUserID:   user.ID,
		CreatedByName:     userLabel(user),
		CreatedAt:         now,
		ExpiresAt:         now.Add(ttl),
	}
	h.onboarding.store.mu.Lock()
	h.onboarding.store.records[rec.ID] = rec
	h.onboarding.store.byHash[codeHash] = rec.ID
	saveErr := h.onboarding.store.saveLocked()
	h.onboarding.store.mu.Unlock()
	if saveErr != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "保存配对码失败"})
		return
	}
	scheme := "http"
	if c.Request.TLS != nil || strings.EqualFold(c.GetHeader("X-Forwarded-Proto"), "https") {
		scheme = "https"
	}
	serverURL := fmt.Sprintf("%s://%s", scheme, c.Request.Host)
	deepLink := fmt.Sprintf("webuddy://onboarding?code=%s&server=%s", formatted, serverURL)
	cliCmd := fmt.Sprintf("webuddy-companion config pair --server %s --code %s", serverURL, formatted)
	c.JSON(http.StatusCreated, gin.H{
		"ok":         true,
		"id":         rec.ID,
		"code":       formatted,
		"codePrefix": prefix,
		"expiresAt":  rec.ExpiresAt.Format(time.RFC3339),
		"deepLink":   deepLink,
		"cliCommand": cliCmd,
		"serverUrl":  serverURL,
	})
}

// PATCH /api/v1/hub/devices/:deviceId
func (h *cloudHubHandlers) updateDevice(c *gin.Context) {
	user, _, ok := h.requireActor(c)
	if !ok {
		return
	}
	deviceID := strings.TrimSpace(c.Param("deviceId"))
	dev, found, err := h.repo.GetCompanionDevice(deviceID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	if !found {
		c.JSON(http.StatusNotFound, gin.H{"error": "设备不存在"})
		return
	}
	if user.ID > 0 && dev.OwnerUserID != user.ID && !h.isPlatformAdmin(c.Request) {
		c.JSON(http.StatusForbidden, gin.H{"error": "仅设备归属人或平台管理员可管理该设备"})
		return
	}
	var body struct {
		DeviceName string `json:"deviceName"`
		Status     string `json:"status"`
	}
	if !decode(c, &body) {
		return
	}
	updated, err := h.repo.UpdateCompanionDevice(deviceID, body.DeviceName, body.Status)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	defaultADEUserEventHub.publish("device_changed", "", updated.DeviceID, updated.OwnerUserID)
	c.JSON(http.StatusOK, gin.H{"ok": true, "device": updated})
}

// DELETE /api/v1/hub/devices/:deviceId
func (h *cloudHubHandlers) revokeDevice(c *gin.Context) {
	user, _, ok := h.requireActor(c)
	if !ok {
		return
	}
	deviceID := strings.TrimSpace(c.Param("deviceId"))
	dev, found, err := h.repo.GetCompanionDevice(deviceID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	if !found {
		c.JSON(http.StatusNotFound, gin.H{"error": "设备不存在"})
		return
	}
	if user.ID > 0 && dev.OwnerUserID != user.ID && !h.isPlatformAdmin(c.Request) {
		c.JSON(http.StatusForbidden, gin.H{"error": "仅设备归属人或平台管理员可吊销该设备"})
		return
	}
	updated, err := h.repo.UpdateCompanionDevice(deviceID, "", "revoked")
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	defaultADEUserEventHub.publish("device_changed", "", updated.DeviceID, updated.OwnerUserID)
	c.JSON(http.StatusOK, gin.H{"ok": true, "device": updated})
}

// GET /api/v1/hub/usage?scope=mine|team&range=7d|14d|30d|all
func (h *cloudHubHandlers) usage(c *gin.Context) {
	user, tenantID, ok := h.requireActor(c)
	if !ok {
		return
	}
	includeTeam := strings.EqualFold(c.Query("scope"), "team")
	summary, events, err := h.aggregateUsage(user.ID, tenantID, includeTeam, c.DefaultQuery("range", "14d"))
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	if len(events) > 50 {
		events = events[:50]
	}
	c.JSON(http.StatusOK, gin.H{
		"summary":      summary,
		"recentEvents": events,
	})
}

// POST /api/v1/hub/usage/report
func (h *cloudHubHandlers) reportUsage(c *gin.Context) {
	user, tenantID, ok := h.requireActor(c)
	if !ok {
		return
	}
	var body struct {
		DeviceID   string               `json:"deviceId"`
		DeviceName string               `json:"deviceName"`
		Events     []hubUsageEventInput `json:"events"`
	}
	if !decode(c, &body) {
		return
	}
	if len(body.Events) == 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "events is required"})
		return
	}
	if did := strings.TrimSpace(body.DeviceID); did != "" {
		if dev, found, _ := h.repo.GetCompanionDevice(did); found && dev.Status == "revoked" {
			c.JSON(http.StatusForbidden, gin.H{"error": "设备已吊销，禁止上报用量", "code": "device_revoked"})
			return
		}
	}
	recorded, skipped, errMsg, status := h.ingestUsageEvents(user, tenantID, body.DeviceID, body.DeviceName, body.Events)
	if errMsg != "" {
		c.JSON(status, gin.H{"error": errMsg})
		return
	}
	defaultADEUserEventHub.publish("usage_updated", "", body.DeviceID, user.ID)
	c.JSON(http.StatusOK, gin.H{"ok": true, "recorded": recorded, "skipped": skipped})
}

type hubSessionView struct {
	domain.WorkspaceSessionSync
	WorkItemID        string `json:"workItemId,omitempty"`
	WorkItemKey       string `json:"workItemKey,omitempty"`
	DeliveryStage     string `json:"deliveryStage,omitempty"`
	CandidateID       string `json:"candidateId,omitempty"`
	CandidateVersion  string `json:"candidateVersion,omitempty"`
	CandidateTreeSHA  string `json:"candidateTreeSha,omitempty"`
	PreviewAvailable  bool   `json:"previewAvailable"`
	Kind              string `json:"kind"` // synced_session | work_item
}

// GET /api/v1/hub/sessions?scope=mine|team&projectId=...&deviceId=...&q=...
func (h *cloudHubHandlers) listSessions(c *gin.Context) {
	user, tenantID, ok := h.requireActor(c)
	if !ok {
		return
	}
	includeTeam := strings.EqualFold(c.Query("scope"), "team")
	projectID := strings.TrimSpace(c.Query("projectId"))
	deviceID := strings.TrimSpace(c.Query("deviceId"))
	q := strings.ToLower(strings.TrimSpace(c.Query("q")))

	syncs, err := h.listScopedWorkspaceSessions(user, projectID, deviceID, includeTeam, 80)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	// Build WorkItem lookup by ID/TopicID so synced sessions show live candidate badges.
	wiByID := map[string]domain.WorkItem{}
	var workItems []domain.WorkItem
	if wis, werr := h.repo.ListWorkItems(repo.WorkItemListFilter{ProjectID: projectID}); werr == nil {
		workItems = wis
		for _, wi := range wis {
			wiByID[wi.ID] = wi
		}
	}

	linkedWI := map[string]bool{}
	out := make([]hubSessionView, 0, len(syncs)+len(workItems))
	for _, s := range syncs {
		v := hubSessionView{
			WorkspaceSessionSync: s,
			Kind:                 "synced_session",
		}
		if wi, exists := wiByID[s.TopicID]; exists {
			linkedWI[wi.ID] = true
			v.WorkItemID = wi.ID
			v.WorkItemKey = wi.Key
			v.DeliveryStage = wi.DeliveryStage
			if wi.CurrentCandidateID != "" {
				if cands, cerr := h.repo.ListCandidates(wi.ID); cerr == nil {
					for _, cand := range cands {
						if cand.ID == wi.CurrentCandidateID {
							v.CandidateID = cand.ID
							v.CandidateVersion = cand.VersionLabel
							v.CandidateTreeSHA = cand.TreeSHA
							v.PreviewAvailable = cand.TreeSHA != ""
							break
						}
					}
				}
			}
		}
		if q != "" {
			hay := strings.ToLower(v.Title + " " + v.Summary + " " + v.RepoName + " " + v.Branch + " " + v.DeviceName + " " + v.WorkItemKey)
			if !strings.Contains(hay, q) {
				continue
			}
		}
		out = append(out, v)
	}

	// Append unlinked WorkItems with candidates or active ownership so users see cloud deliveries too.
	for _, wi := range workItems {
		if linkedWI[wi.ID] {
			continue
		}
		if deviceID != "" {
			continue
		}
		if !includeTeam && user.ID > 0 && wi.AssigneeUserID != user.ID && wi.ReviewerUserID != user.ID && wi.SignerUserID != user.ID && wi.CreatedByUserID != user.ID {
			continue
		}
		projName := wi.ProjectID
		if p, ok := h.repo.Project(wi.ProjectID); ok && p.Name != "" {
			projName = p.Name
		}
		v := hubSessionView{
			WorkspaceSessionSync: domain.WorkspaceSessionSync{
				ID:          "wi:" + wi.ID,
				TenantID:    tenantID,
				OwnerUserID: wi.AssigneeUserID,
				OwnerName:   wi.AssigneeName,
				ProjectID:   wi.ProjectID,
				ProjectName: projName,
				TopicID:     wi.ID,
				IssueKey:    wi.Key,
				DeviceID:    "cloud",
				DeviceName:  "云端协同",
				Title:       wi.Title,
				Summary:     wi.AcceptanceCriteria,
				Status:      string(wi.Status),
				SyncedAt:    wi.UpdatedAt,
				CreatedAt:   wi.CreatedAt,
				UpdatedAt:   wi.UpdatedAt,
			},
			WorkItemID:    wi.ID,
			WorkItemKey:   wi.Key,
			DeliveryStage: wi.DeliveryStage,
			Kind:          "work_item",
		}
		if wi.CurrentCandidateID != "" {
			if cands, cerr := h.repo.ListCandidates(wi.ID); cerr == nil {
				for _, cand := range cands {
					if cand.ID == wi.CurrentCandidateID {
						v.CandidateID = cand.ID
						v.CandidateVersion = cand.VersionLabel
						v.CandidateTreeSHA = cand.TreeSHA
						v.PreviewAvailable = cand.TreeSHA != ""
						break
					}
				}
			}
		}
		if q != "" {
			hay := strings.ToLower(v.Title + " " + v.Summary + " " + v.ProjectName + " " + v.WorkItemKey)
			if !strings.Contains(hay, q) {
				continue
			}
		}
		out = append(out, v)
	}

	sort.Slice(out, func(i, j int) bool { return out[i].SyncedAt.After(out[j].SyncedAt) })
	c.JSON(http.StatusOK, gin.H{"items": out})
}

// POST /api/v1/hub/sessions/quick-dispatch
func (h *cloudHubHandlers) quickDispatch(c *gin.Context) {
	user, tenantID, ok := h.requireActor(c)
	if !ok {
		return
	}
	var body struct {
		ProjectID string `json:"projectId"`
		Prompt    string `json:"prompt"`
		Title     string `json:"title"`
		DeviceID  string `json:"deviceId"`
	}
	if !decode(c, &body) {
		return
	}
	prompt := strings.TrimSpace(body.Prompt)
	if prompt == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请输入任务说明"})
		return
	}
	projectID := strings.TrimSpace(body.ProjectID)
	if projectID == "" {
		projs := h.repo.Projects()
		if len(projs) == 0 {
			c.JSON(http.StatusBadRequest, gin.H{"error": "暂无可用项目，请先创建或接入项目"})
			return
		}
		projectID = projs[0].ID
	}
	if authRequired() && user.ID > 0 && !h.isPlatformAdmin(c.Request) && !h.projectMemberReads(projectID, user.ID) {
		c.JSON(http.StatusForbidden, gin.H{"error": "无权向该项目投递任务"})
		return
	}
	title := strings.TrimSpace(body.Title)
	if title == "" {
		r := []rune(prompt)
		if len(r) > 48 {
			title = string(r[:48]) + "…"
		} else {
			title = prompt
		}
	}
	wi, err := h.repo.CreateWorkItem(domain.WorkItem{
		ProjectID:       projectID,
		Title:           title,
		IntentMarkdown:  prompt,
		Status:          domain.WorkItemStatusOpen,
		DeliveryStage:   "not_started",
		Kind:            "feature",
		Priority:        "medium",
		CreatedByUserID: user.ID,
		CreatedBy:       userLabel(user),
		AssigneeUserID:  user.ID,
		AssigneeName:    userLabel(user),
	})
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	defaultEventHub.publish("work_item_changed", projectID, wi.ID)
	defaultADEUserEventHub.publish("session_dispatched", projectID, wi.ID, user.ID)
	c.JSON(http.StatusCreated, gin.H{
		"ok":       true,
		"workItem": wi,
		"tenantId": tenantID,
		"deviceId": strings.TrimSpace(body.DeviceID),
	})
}

// GET /api/v1/hub/knowledge?projectId=...&q=...
func (h *cloudHubHandlers) listKnowledge(c *gin.Context) {
	_, tenantID, ok := h.requireActor(c)
	if !ok {
		return
	}
	projectID := strings.TrimSpace(c.Query("projectId"))
	q := strings.TrimSpace(c.Query("q"))
	ql := strings.ToLower(q)

	atoms, err := h.repo.ListTasteAtoms(repo.TasteAtomFilter{
		TenantID:  tenantID,
		ProjectID: projectID,
	})
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	filteredAtoms := make([]domain.TasteAtom, 0, len(atoms))
	dimCounts := map[string]int{}
	for _, a := range atoms {
		if ql != "" {
			hay := strings.ToLower(a.Title + " " + a.Rule + " " + a.Rationale + " " + a.Dimension)
			if !strings.Contains(hay, ql) {
				continue
			}
		}
		filteredAtoms = append(filteredAtoms, a)
		if a.Status != "archived" {
			dimCounts[a.Dimension]++
		}
	}

	dims := make([]gin.H, 0, len(domain.TasteDimensionSpecs))
	for _, spec := range domain.TasteDimensionSpecs {
		dims = append(dims, gin.H{
			"id":    spec.ID,
			"label": spec.Label,
			"count": dimCounts[spec.ID],
		})
	}

	kbDocs := defaultSharedKBStore.list(tenantID, q, "")
	if projectID != "" {
		scoped := make([]SharedKnowledgeItem, 0, len(kbDocs))
		for _, doc := range kbDocs {
			if doc.SourceProjectID == "" || doc.SourceProjectID == projectID || effectiveSharedKBScope(doc) == "org" {
				scoped = append(scoped, doc)
			}
		}
		kbDocs = scoped
	}

	c.JSON(http.StatusOK, gin.H{
		"dimensions": dims,
		"tasteAtoms": filteredAtoms,
		"kbDocs":     kbDocs,
	})
}

// POST /api/v1/hub/knowledge/rules
func (h *cloudHubHandlers) mutateKnowledgeRule(c *gin.Context) {
	user, tenantID, ok := h.requireActor(c)
	if !ok {
		return
	}
	var body struct {
		Action        string `json:"action"` // create | publish | archive
		ID            string `json:"id"`
		ProjectID     string `json:"projectId"`
		Dimension     string `json:"dimension"`
		Title         string `json:"title"`
		Rule          string `json:"rule"`
		Rationale     string `json:"rationale"`
		Mandatory     *bool  `json:"mandatory"`
		Scope         string `json:"scope"` // project | org
		PromoteAsRule bool   `json:"promoteAsRule"`
	}
	if !decode(c, &body) {
		return
	}
	action := strings.ToLower(strings.TrimSpace(body.Action))
	if action == "" {
		action = "create"
	}
	author := nonEmptyStr(user.ChineseName, user.LoginName)
	if author == "" {
		author = "Webuddy"
	}
	switch action {
	case "publish", "archive":
		existing, found, err := h.repo.GetTasteAtom(strings.TrimSpace(body.ID))
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
			return
		}
		if !found {
			c.JSON(http.StatusNotFound, gin.H{"error": "经验规则不存在"})
			return
		}
		if existing.ProjectID != "" && authRequired() && !h.isPlatformAdminUser(user) && !h.projectMemberWrites(existing.ProjectID, user.ID) {
			c.JSON(http.StatusForbidden, gin.H{"error": "无权修改该项目的经验规则"})
			return
		}
		if action == "publish" {
			pid := nonEmptyStr(body.ProjectID, existing.ProjectID)
			tid := tenantID
			if pid != "" {
				tid = defaultTenantStore.projectTenant(pid)
			}
			mandatory := true
			if body.Mandatory != nil {
				mandatory = *body.Mandatory
			}
			scope := nonEmptyStr(body.Scope, "project")
			saved, kbItem, ruleID, perr := h.publishTasteKnowledgeAtom(existing, pid, tid, scope, author, mandatory, body.PromoteAsRule)
			if perr != nil {
				status := http.StatusInternalServerError
				if strings.Contains(perr.Error(), "taste_scope_conflict:") {
					status = http.StatusBadRequest
				}
				c.JSON(status, gin.H{"error": "发布项目经验失败：" + perr.Error()})
				return
			}
			c.JSON(http.StatusOK, gin.H{"ok": true, "atom": saved, "knowledgeItem": kbItem, "ruleId": ruleID})
			return
		}
		saved, rerr := h.revokeTasteKnowledgeAtom(existing, author, "archived_from_hub")
		if rerr != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "停用项目经验失败：" + rerr.Error()})
			return
		}
		c.JSON(http.StatusOK, gin.H{"ok": true, "atom": saved})
	default:
		ruleText := strings.TrimSpace(body.Rule)
		if ruleText == "" {
			c.JSON(http.StatusBadRequest, gin.H{"error": "规则内容不能为空"})
			return
		}
		dim := strings.TrimSpace(body.Dimension)
		if !isValidTasteDimension(dim) {
			dim = classifyTasteDimension(body.Title + " " + ruleText)
		}
		title := strings.TrimSpace(body.Title)
		if title == "" {
			r := []rune(ruleText)
			if len(r) > 32 {
				title = string(r[:32]) + "…"
			} else {
				title = ruleText
			}
		}
		atom, err := h.repo.UpsertTasteAtom(domain.TasteAtom{
			TenantID:   tenantID,
			UserID:     user.ID,
			ProjectID:  strings.TrimSpace(body.ProjectID),
			Dimension:  dim,
			Title:      title,
			Rule:       ruleText,
			Rationale:  strings.TrimSpace(body.Rationale),
			SourceTool: "cloud_hub",
			Frequency:  1,
			Confidence: 0.9,
			Status:     "candidate",
		})
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
			return
		}
		defaultEventHub.publish("taste_changed", atom.ProjectID, atom.ID)
		c.JSON(http.StatusCreated, gin.H{"ok": true, "atom": atom})
	}
}

// GET /api/v1/hub/keys
func (h *cloudHubHandlers) listKeys(c *gin.Context) {
	user, tenantID, ok := h.requireActor(c)
	if !ok {
		return
	}
	today := utcDayStart(time.Now().UTC())
	allKeys, err := h.repo.ListSharedAPIKeysByTenant(tenantID, user.ID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	myKeys := []domain.SharedAPIKeyView{}
	sharedWithMe := []domain.SharedAPIKeyView{}
	for _, k := range allKeys {
		usedToday, _ := h.repo.SharedKeyTokensUsedSince(k.ID, today)
		if k.OwnerUserID == user.ID {
			myKeys = append(myKeys, k.ToView(user.ID, usedToday))
		} else if k.CanUserView(user.ID, tenantID) {
			sharedWithMe = append(sharedWithMe, k.ToView(user.ID, usedToday))
		}
	}

	rawTokens := h.repo.APITokens(user.ID)
	accessTokens := make([]gin.H, 0, len(rawTokens))
	for _, t := range rawTokens {
		accessTokens = append(accessTokens, gin.H{
			"id":        t.ID,
			"name":      t.Name,
			"prefix":    t.Prefix,
			"createdAt": t.CreatedAt,
			"expiresAt": t.ExpiresAt,
			"revokedAt": t.RevokedAt,
		})
	}

	allUsers := h.repo.Users()
	members := make([]gin.H, 0, len(allUsers))
	for _, u := range allUsers {
		if u.ID == user.ID {
			continue
		}
		name := strings.TrimSpace(u.ChineseName)
		if name == "" {
			name = u.LoginName
		}
		members = append(members, gin.H{
			"id":        u.ID,
			"name":      name,
			"loginName": u.LoginName,
		})
	}

	c.JSON(http.StatusOK, gin.H{
		"myKeys":       myKeys,
		"sharedWithMe": sharedWithMe,
		"accessTokens": accessTokens,
		"teamMembers":  members,
	})
}

// POST /api/v1/hub/keys
func (h *cloudHubHandlers) createKey(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	user, tenantID, ok := h.requireActor(c)
	if !ok {
		return
	}
	var body struct {
		Label           string   `json:"label"`
		Provider        string   `json:"provider"`
		BaseURL         string   `json:"baseUrl"`
		EnvVarName      string   `json:"envVarName"`
		Secret          string   `json:"secret"`
		AllowedModels   []string `json:"allowedModels"`
		ShareScope      string   `json:"shareScope"` // private | team | selected_members
		SharedUserIDs   []int64  `json:"sharedUserIds"`
		AllowDeviceSync *bool    `json:"allowDeviceSync"`
		DailyTokenLimit int64    `json:"dailyTokenLimit"`
	}
	if !decode(c, &body) {
		return
	}
	label := strings.TrimSpace(body.Label)
	provider := strings.ToLower(strings.TrimSpace(body.Provider))
	if provider == "" {
		provider = "anthropic"
	}
	if label == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请填写 Key 名称"})
		return
	}
	cipherText, fp, masked, err := encryptHubSecret(body.Secret)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	scope := strings.TrimSpace(body.ShareScope)
	if scope != "team" && scope != "selected_members" {
		scope = "private"
	}
	allowSync := true
	if body.AllowDeviceSync != nil {
		allowSync = *body.AllowDeviceSync
	}
	envName := strings.TrimSpace(body.EnvVarName)
	if envName == "" {
		envName = defaultProviderEnvVar(provider)
	}
	models := make([]string, 0, len(body.AllowedModels))
	for _, m := range body.AllowedModels {
		if t := strings.TrimSpace(m); t != "" {
			models = append(models, t)
		}
	}
	saved, err := h.repo.CreateSharedAPIKey(domain.SharedAPIKey{
		ID:                "key_" + randomID(),
		TenantID:          tenantID,
		OwnerUserID:       user.ID,
		OwnerName:         userLabel(user),
		Label:             label,
		Provider:          provider,
		BaseURL:           strings.TrimSpace(body.BaseURL),
		EnvVarName:        envName,
		SecretCiphertext:  cipherText,
		MaskedPreview:     masked,
		SecretFingerprint: fp,
		AllowedModels:     models,
		ShareScope:        scope,
		SharedUserIDs:     body.SharedUserIDs,
		AllowDeviceSync:   allowSync,
		DailyTokenLimit:   max(int64(0), body.DailyTokenLimit),
		Status:            "active",
	})
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	defaultADEUserEventHub.publish("keys_changed", "", saved.ID, user.ID)
	c.JSON(http.StatusCreated, gin.H{"ok": true, "key": saved.ToView(user.ID, 0)})
}

// PATCH /api/v1/hub/keys/:id
func (h *cloudHubHandlers) updateKey(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	user, _, ok := h.requireActor(c)
	if !ok {
		return
	}
	id := strings.TrimSpace(c.Param("id"))
	existing, found, err := h.repo.GetSharedAPIKey(id)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	if !found {
		c.JSON(http.StatusNotFound, gin.H{"error": "Key 不存在"})
		return
	}
	if existing.OwnerUserID != user.ID && !h.isPlatformAdmin(c.Request) {
		c.JSON(http.StatusForbidden, gin.H{"error": "仅 Key 归属人可修改共享设置或轮换密钥"})
		return
	}
	var body struct {
		Label           *string  `json:"label"`
		BaseURL         *string  `json:"baseUrl"`
		EnvVarName      *string  `json:"envVarName"`
		Secret          string   `json:"secret"`
		AllowedModels   []string `json:"allowedModels"`
		ShareScope      *string  `json:"shareScope"`
		SharedUserIDs   []int64  `json:"sharedUserIds"`
		AllowDeviceSync *bool    `json:"allowDeviceSync"`
		DailyTokenLimit *int64   `json:"dailyTokenLimit"`
		Status          *string  `json:"status"`
	}
	if !decode(c, &body) {
		return
	}
	if body.Label != nil && strings.TrimSpace(*body.Label) != "" {
		existing.Label = strings.TrimSpace(*body.Label)
	}
	if body.BaseURL != nil {
		existing.BaseURL = strings.TrimSpace(*body.BaseURL)
	}
	if body.EnvVarName != nil && strings.TrimSpace(*body.EnvVarName) != "" {
		existing.EnvVarName = strings.TrimSpace(*body.EnvVarName)
	}
	if strings.TrimSpace(body.Secret) != "" {
		ct, fp, masked, eerr := encryptHubSecret(body.Secret)
		if eerr != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": eerr.Error()})
			return
		}
		existing.SecretCiphertext = ct
		existing.SecretFingerprint = fp
		existing.MaskedPreview = masked
	}
	if body.AllowedModels != nil {
		existing.AllowedModels = body.AllowedModels
	}
	if body.ShareScope != nil {
		s := strings.TrimSpace(*body.ShareScope)
		if s == "private" || s == "team" || s == "selected_members" {
			existing.ShareScope = s
		}
	}
	if body.SharedUserIDs != nil {
		existing.SharedUserIDs = body.SharedUserIDs
	}
	if body.AllowDeviceSync != nil {
		existing.AllowDeviceSync = *body.AllowDeviceSync
	}
	if body.DailyTokenLimit != nil {
		existing.DailyTokenLimit = max(int64(0), *body.DailyTokenLimit)
	}
	if body.Status != nil {
		st := strings.TrimSpace(*body.Status)
		if st == "active" || st == "paused" || st == "revoked" {
			existing.Status = st
		}
	}
	updated, err := h.repo.UpdateSharedAPIKey(existing)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		c.JSON(http.StatusNotFound, gin.H{"error": "Key 不存在"})
		return
	}
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	usedToday, _ := h.repo.SharedKeyTokensUsedSince(updated.ID, utcDayStart(time.Now().UTC()))
	defaultADEUserEventHub.publish("keys_changed", "", updated.ID, user.ID)
	c.JSON(http.StatusOK, gin.H{"ok": true, "key": updated.ToView(user.ID, usedToday)})
}

// DELETE /api/v1/hub/keys/:id
func (h *cloudHubHandlers) deleteKey(c *gin.Context) {
	user, _, ok := h.requireActor(c)
	if !ok {
		return
	}
	id := strings.TrimSpace(c.Param("id"))
	existing, found, err := h.repo.GetSharedAPIKey(id)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	if !found {
		c.JSON(http.StatusNotFound, gin.H{"error": "Key 不存在"})
		return
	}
	if existing.OwnerUserID != user.ID && !h.isPlatformAdmin(c.Request) {
		c.JSON(http.StatusForbidden, gin.H{"error": "仅 Key 归属人可吊销删除"})
		return
	}
	if err := h.repo.RevokeSharedAPIKey(id); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	defaultADEUserEventHub.publish("keys_changed", "", id, user.ID)
	c.JSON(http.StatusOK, gin.H{"ok": true, "id": id, "status": "revoked"})
}

// GET /api/v1/hub/devices/runtime-keys
// Bound Desktop Companions pull their owner's runtime env keys plus safe managed
// metadata for team-shared keys (never exposing another member's raw secret).
func (h *cloudHubHandlers) deviceRuntimeKeys(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	user, tenantID, ok := h.requireActor(c)
	if !ok {
		return
	}
	deviceID := strings.TrimSpace(c.GetHeader("X-Webuddy-Device-ID"))
	if deviceID == "" {
		deviceID = strings.TrimSpace(c.Query("deviceId"))
	}
	if deviceID != "" {
		if dev, found, _ := h.repo.GetCompanionDevice(deviceID); found {
			if dev.Status == "revoked" {
				c.JSON(http.StatusForbidden, gin.H{"error": "设备已吊销，禁止同步 Key", "code": "device_revoked"})
				return
			}
			if dev.OwnerUserID > 0 && user.ID > 0 && dev.OwnerUserID != user.ID {
				c.JSON(http.StatusForbidden, gin.H{"error": "设备与当前用户不匹配"})
				return
			}
		}
	}
	today := utcDayStart(time.Now().UTC())
	keys, err := h.repo.ListSharedAPIKeysByTenant(tenantID, user.ID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	personal := []gin.H{}
	managedShared := []gin.H{}
	for _, k := range keys {
		if k.Status != "active" || !k.AllowDeviceSync {
			continue
		}
		usedToday, _ := h.repo.SharedKeyTokensUsedSince(k.ID, today)
		if k.DailyTokenLimit > 0 && usedToday >= k.DailyTokenLimit {
			continue
		}
		if k.OwnerUserID == user.ID {
			plain, derr := decryptHubSecret(k.SecretCiphertext)
			if derr != nil {
				continue
			}
			personal = append(personal, gin.H{
				"keyId":         k.ID,
				"label":         k.Label,
				"provider":      k.Provider,
				"envVarName":    k.EnvVarName,
				"baseUrl":       k.BaseURL,
				"apiKey":        plain,
				"maskedPreview": k.MaskedPreview,
				"allowedModels": k.AllowedModels,
				"borrowMode":    "direct_owner",
			})
		} else if k.CanUserView(user.ID, tenantID) {
			managedShared = append(managedShared, gin.H{
				"keyId":           k.ID,
				"label":           k.Label,
				"ownerName":       k.OwnerName,
				"provider":        k.Provider,
				"baseUrl":         k.BaseURL,
				"maskedPreview":   k.MaskedPreview,
				"allowedModels":   k.AllowedModels,
				"dailyTokenLimit": k.DailyTokenLimit,
				"usedTokensToday": usedToday,
				"borrowMode":      "managed",
			})
		}
	}
	c.JSON(http.StatusOK, gin.H{
		"ok":            true,
		"deviceId":      deviceID,
		"personalKeys":  personal,
		"sharedKeys":    managedShared,
		"syncedAt":      time.Now().UTC().Format(time.RFC3339),
	})
}
