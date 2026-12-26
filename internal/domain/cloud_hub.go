package domain

import "time"

// CompanionDevice represents a Desktop Companion / CLI workstation registered
// with the personal & team Cloud Hub.
type CompanionDevice struct {
	DeviceID        string    `json:"deviceId"`
	OwnerUserID     int64     `json:"ownerUserId"`
	OwnerName       string    `json:"ownerName,omitempty"`
	TenantID        string    `json:"tenantId,omitempty"`
	DeviceName      string    `json:"deviceName"`
	DeviceOS        string    `json:"deviceOs,omitempty"`
	ClientVersion   string    `json:"clientVersion,omitempty"`
	ListenAddr      string    `json:"listenAddr,omitempty"`
	CLITools        []string  `json:"cliTools"`
	ActiveWorktrees int       `json:"activeWorktrees"`
	ActiveSessions  int       `json:"activeSessions"`
	Status          string    `json:"status"` // active | revoked
	Online          bool      `json:"online"`
	LastHeartbeatAt time.Time `json:"lastHeartbeatAt,omitempty"`
	CreatedAt       time.Time `json:"createdAt,omitempty"`
	UpdatedAt       time.Time `json:"updatedAt,omitempty"`
	Synthesized     bool      `json:"synthesized,omitempty"`
}

// TokenUsageEvent stores one immutable token accounting record reported by a
// Companion device, local CLI session, or aggregated from server runs.
type TokenUsageEvent struct {
	ID           string    `json:"id"`
	TenantID     string    `json:"tenantId,omitempty"`
	UserID       int64     `json:"userId"`
	UserName     string    `json:"userName,omitempty"`
	ProjectID    string    `json:"projectId,omitempty"`
	DeviceID     string    `json:"deviceId,omitempty"`
	DeviceName   string    `json:"deviceName,omitempty"`
	SessionID    string    `json:"sessionId,omitempty"`
	WorkItemID   string    `json:"workItemId,omitempty"`
	Title        string    `json:"title,omitempty"`
	ToolID       string    `json:"toolId,omitempty"`
	Provider     string    `json:"provider,omitempty"`
	Model        string    `json:"model,omitempty"`
	KeyID        string    `json:"keyId,omitempty"`
	KeySource    string    `json:"keySource"` // personal | team_shared | platform
	InputTokens  int64     `json:"inputTokens"`
	OutputTokens int64     `json:"outputTokens"`
	CachedTokens int64     `json:"cachedTokens"`
	TotalTokens  int64     `json:"totalTokens"`
	RecordedAt   time.Time `json:"recordedAt"`
}

// TokenUsageBucket summarizes usage along one dimension (model, device, source, date).
type TokenUsageBucket struct {
	Key          string `json:"key"`
	Label        string `json:"label"`
	InputTokens  int64  `json:"inputTokens"`
	OutputTokens int64  `json:"outputTokens"`
	CachedTokens int64  `json:"cachedTokens"`
	TotalTokens  int64  `json:"totalTokens"`
	EventCount   int    `json:"eventCount"`
}

// TokenUsageSummary aggregates token metrics for the Cloud Hub overview & usage pages.
type TokenUsageSummary struct {
	Range        string             `json:"range"`
	Scope        string             `json:"scope"`
	InputTokens  int64              `json:"inputTokens"`
	OutputTokens int64              `json:"outputTokens"`
	CachedTokens int64              `json:"cachedTokens"`
	TotalTokens  int64              `json:"totalTokens"`
	EventCount   int                `json:"eventCount"`
	ByModel      []TokenUsageBucket `json:"byModel"`
	ByDevice     []TokenUsageBucket `json:"byDevice"`
	ByKeySource  []TokenUsageBucket `json:"byKeySource"`
	DailySeries  []TokenUsageBucket `json:"dailySeries"`
}

// SharedAPIKey persists a personal or team-shared API key record. SecretCiphertext
// is never exposed over JSON.
type SharedAPIKey struct {
	ID                string    `json:"id"`
	TenantID          string    `json:"tenantId,omitempty"`
	OwnerUserID       int64     `json:"ownerUserId"`
	OwnerName         string    `json:"ownerName,omitempty"`
	Label             string    `json:"label"`
	Provider          string    `json:"provider"` // anthropic | openai | google | codebuddy | ark | custom
	BaseURL           string    `json:"baseUrl,omitempty"`
	EnvVarName        string    `json:"envVarName,omitempty"`
	SecretCiphertext  string    `json:"-"`
	MaskedPreview     string    `json:"maskedPreview"`
	SecretFingerprint string    `json:"secretFingerprint,omitempty"`
	AllowedModels     []string  `json:"allowedModels"`
	ShareScope        string    `json:"shareScope"` // private | team | selected_members
	SharedUserIDs     []int64   `json:"sharedUserIds"`
	AllowDeviceSync   bool      `json:"allowDeviceSync"`
	DailyTokenLimit   int64     `json:"dailyTokenLimit"`
	UsedTokensTotal   int64     `json:"usedTokensTotal"`
	Status            string    `json:"status"` // active | paused | revoked
	LastUsedAt        time.Time `json:"lastUsedAt,omitempty"`
	CreatedAt         time.Time `json:"createdAt,omitempty"`
	UpdatedAt         time.Time `json:"updatedAt,omitempty"`
}

// SharedAPIKeyView is the safe, always-masked DTO returned by Cloud Hub APIs.
type SharedAPIKeyView struct {
	ID                string    `json:"id"`
	TenantID          string    `json:"tenantId,omitempty"`
	OwnerUserID       int64     `json:"ownerUserId"`
	OwnerName         string    `json:"ownerName,omitempty"`
	IsOwner           bool      `json:"isOwner"`
	Label             string    `json:"label"`
	Provider          string    `json:"provider"`
	BaseURL           string    `json:"baseUrl,omitempty"`
	EnvVarName        string    `json:"envVarName,omitempty"`
	MaskedPreview     string    `json:"maskedPreview"`
	SecretFingerprint string    `json:"secretFingerprint,omitempty"`
	AllowedModels     []string  `json:"allowedModels"`
	ShareScope        string    `json:"shareScope"`
	SharedUserIDs     []int64   `json:"sharedUserIds"`
	AllowDeviceSync   bool      `json:"allowDeviceSync"`
	DailyTokenLimit   int64     `json:"dailyTokenLimit"`
	UsedTokensToday   int64     `json:"usedTokensToday"`
	UsedTokensTotal   int64     `json:"usedTokensTotal"`
	Status            string    `json:"status"`
	LastUsedAt        time.Time `json:"lastUsedAt,omitempty"`
	CreatedAt         time.Time `json:"createdAt,omitempty"`
	UpdatedAt         time.Time `json:"updatedAt,omitempty"`
}

// CanUserViewSharedKey checks whether userID can see/use key inside tenantID.
func (k SharedAPIKey) CanUserView(userID int64, tenantID string) bool {
	if userID > 0 && k.OwnerUserID == userID {
		return true
	}
	if k.Status != "active" {
		return false
	}
	if tenantID != "" && k.TenantID != "" && k.TenantID != tenantID {
		return false
	}
	switch k.ShareScope {
	case "team":
		return true
	case "selected_members":
		for _, id := range k.SharedUserIDs {
			if id == userID && userID > 0 {
				return true
			}
		}
		return false
	default:
		return false
	}
}

// ToView converts a stored SharedAPIKey into its strictly masked public DTO.
func (k SharedAPIKey) ToView(viewerUserID int64, usedToday int64) SharedAPIKeyView {
	models := k.AllowedModels
	if models == nil {
		models = []string{}
	}
	shared := k.SharedUserIDs
	if shared == nil {
		shared = []int64{}
	}
	return SharedAPIKeyView{
		ID:                k.ID,
		TenantID:          k.TenantID,
		OwnerUserID:       k.OwnerUserID,
		OwnerName:         k.OwnerName,
		IsOwner:           viewerUserID > 0 && k.OwnerUserID == viewerUserID,
		Label:             k.Label,
		Provider:          k.Provider,
		BaseURL:           k.BaseURL,
		EnvVarName:        k.EnvVarName,
		MaskedPreview:     k.MaskedPreview,
		SecretFingerprint: k.SecretFingerprint,
		AllowedModels:     models,
		ShareScope:        k.ShareScope,
		SharedUserIDs:     shared,
		AllowDeviceSync:   k.AllowDeviceSync,
		DailyTokenLimit:   k.DailyTokenLimit,
		UsedTokensToday:   usedToday,
		UsedTokensTotal:   k.UsedTokensTotal,
		Status:            k.Status,
		LastUsedAt:        k.LastUsedAt,
		CreatedAt:         k.CreatedAt,
		UpdatedAt:         k.UpdatedAt,
	}
}
