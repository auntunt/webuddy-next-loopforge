package repo

import (
	"encoding/json"
	"errors"
	"strings"
	"time"

	"agentflow/internal/domain"

	"gorm.io/gorm"
)

// CloudHubRepo stores Companion devices, token usage ledger events, and
// encrypted personal/team-shared API keys.
type CloudHubRepo struct {
	*deps
}

var ErrDeviceRevoked = errors.New("device revoked")

func companionDeviceFromRow(r cloudCompanionDeviceRow) domain.CompanionDevice {
	var tools []string
	if strings.TrimSpace(r.CLIToolsJSON) != "" {
		_ = json.Unmarshal([]byte(r.CLIToolsJSON), &tools)
	}
	if tools == nil {
		tools = []string{}
	}
	d := domain.CompanionDevice{
		DeviceID:        r.DeviceID,
		OwnerUserID:     r.OwnerUserID,
		OwnerName:       r.OwnerName,
		TenantID:        r.TenantID,
		DeviceName:      r.DeviceName,
		DeviceOS:        r.DeviceOS,
		ClientVersion:   r.ClientVersion,
		ListenAddr:      r.ListenAddr,
		CLITools:        tools,
		ActiveWorktrees: r.ActiveWorktrees,
		ActiveSessions:  r.ActiveSessions,
		Status:          r.Status,
	}
	if r.LastHeartbeatAt != nil {
		d.LastHeartbeatAt = r.LastHeartbeatAt.UTC()
		d.Online = d.Status == "active" && time.Since(d.LastHeartbeatAt) < 90*time.Second
	}
	if r.CreatedAt != nil {
		d.CreatedAt = r.CreatedAt.UTC()
	}
	if r.UpdatedAt != nil {
		d.UpdatedAt = r.UpdatedAt.UTC()
	}
	return d
}

func (r *CloudHubRepo) GetCompanionDevice(deviceID string) (domain.CompanionDevice, bool, error) {
	var row cloudCompanionDeviceRow
	err := r.DB.Where("device_id = ?", strings.TrimSpace(deviceID)).Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return domain.CompanionDevice{}, false, nil
	}
	if err != nil {
		return domain.CompanionDevice{}, false, err
	}
	return companionDeviceFromRow(row), true, nil
}

func (r *CloudHubRepo) UpsertCompanionDevice(d domain.CompanionDevice) (domain.CompanionDevice, error) {
	id := strings.TrimSpace(d.DeviceID)
	if id == "" {
		return domain.CompanionDevice{}, errors.New("deviceId is required")
	}
	var out domain.CompanionDevice
	err := r.DB.Transaction(func(tx *gorm.DB) error {
		now := time.Now().UTC()
		var existing cloudCompanionDeviceRow
		err := tx.Where("device_id = ?", id).Take(&existing).Error
		if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
		if err == nil {
			if existing.Status == "revoked" {
				return ErrDeviceRevoked
			}
			if existing.OwnerUserID > 0 && d.OwnerUserID > 0 && existing.OwnerUserID != d.OwnerUserID {
				return errors.New("device already bound to another user")
			}
			tools := d.CLITools
			if tools == nil {
				tools = []string{}
			}
			toolsJSON, _ := json.Marshal(tools)
			if strings.TrimSpace(d.DeviceName) != "" {
				existing.DeviceName = strings.TrimSpace(d.DeviceName)
			}
			if strings.TrimSpace(d.OwnerName) != "" {
				existing.OwnerName = strings.TrimSpace(d.OwnerName)
			}
			if strings.TrimSpace(d.TenantID) != "" {
				existing.TenantID = strings.TrimSpace(d.TenantID)
			}
			if strings.TrimSpace(d.DeviceOS) != "" {
				existing.DeviceOS = strings.TrimSpace(d.DeviceOS)
			}
			if strings.TrimSpace(d.ClientVersion) != "" {
				existing.ClientVersion = strings.TrimSpace(d.ClientVersion)
			}
			if strings.TrimSpace(d.ListenAddr) != "" {
				existing.ListenAddr = strings.TrimSpace(d.ListenAddr)
			}
			if len(d.CLITools) > 0 || existing.CLIToolsJSON == "" {
				existing.CLIToolsJSON = string(toolsJSON)
			}
			existing.ActiveWorktrees = d.ActiveWorktrees
			existing.ActiveSessions = d.ActiveSessions
			existing.LastHeartbeatAt = &now
			existing.UpdatedAt = &now
			if err := tx.Save(&existing).Error; err != nil {
				return err
			}
			out = companionDeviceFromRow(existing)
			return nil
		}
		tools := d.CLITools
		if tools == nil {
			tools = []string{}
		}
		toolsJSON, _ := json.Marshal(tools)
		status := strings.TrimSpace(d.Status)
		if status == "" {
			status = "active"
		}
		name := strings.TrimSpace(d.DeviceName)
		if name == "" {
			name = id
		}
		row := cloudCompanionDeviceRow{
			DeviceID:        id,
			OwnerUserID:     d.OwnerUserID,
			OwnerName:       strings.TrimSpace(d.OwnerName),
			TenantID:        strings.TrimSpace(d.TenantID),
			DeviceName:      name,
			DeviceOS:        strings.TrimSpace(d.DeviceOS),
			ClientVersion:   strings.TrimSpace(d.ClientVersion),
			ListenAddr:      strings.TrimSpace(d.ListenAddr),
			CLIToolsJSON:    string(toolsJSON),
			ActiveWorktrees: d.ActiveWorktrees,
			ActiveSessions:  d.ActiveSessions,
			Status:          status,
			LastHeartbeatAt: &now,
			CreatedAt:       &now,
			UpdatedAt:       &now,
		}
		if err := tx.Create(&row).Error; err != nil {
			return err
		}
		out = companionDeviceFromRow(row)
		return nil
	})
	return out, err
}

func (r *CloudHubRepo) ListCompanionDevices(ownerUserID int64, tenantID string, includeTeam bool) ([]domain.CompanionDevice, error) {
	q := r.DB.Model(&cloudCompanionDeviceRow{})
	if !includeTeam {
		q = q.Where("owner_user_id = ?", ownerUserID)
	} else if strings.TrimSpace(tenantID) != "" {
		q = q.Where("tenant_id = ? OR owner_user_id = ?", strings.TrimSpace(tenantID), ownerUserID)
	}
	var rows []cloudCompanionDeviceRow
	if err := q.Order("updated_at DESC").Find(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]domain.CompanionDevice, 0, len(rows))
	for _, row := range rows {
		out = append(out, companionDeviceFromRow(row))
	}
	return out, nil
}

func (r *CloudHubRepo) UpdateCompanionDevice(deviceID, name, status string) (domain.CompanionDevice, error) {
	var out domain.CompanionDevice
	err := r.DB.Transaction(func(tx *gorm.DB) error {
		var row cloudCompanionDeviceRow
		if err := tx.Where("device_id = ?", strings.TrimSpace(deviceID)).Take(&row).Error; err != nil {
			return err
		}
		if strings.TrimSpace(name) != "" {
			row.DeviceName = strings.TrimSpace(name)
		}
		if s := strings.TrimSpace(status); s == "active" || s == "revoked" {
			row.Status = s
		}
		now := time.Now().UTC()
		row.UpdatedAt = &now
		if err := tx.Save(&row).Error; err != nil {
			return err
		}
		out = companionDeviceFromRow(row)
		return nil
	})
	return out, err
}

func tokenUsageEventFromRow(r cloudTokenUsageEventRow) domain.TokenUsageEvent {
	ev := domain.TokenUsageEvent{
		ID:           r.ID,
		TenantID:     r.TenantID,
		UserID:       r.UserID,
		UserName:     r.UserName,
		ProjectID:    r.ProjectID,
		DeviceID:     r.DeviceID,
		DeviceName:   r.DeviceName,
		SessionID:    r.SessionID,
		WorkItemID:   r.WorkItemID,
		Title:        r.Title,
		ToolID:       r.ToolID,
		Provider:     r.Provider,
		Model:        r.Model,
		KeyID:        r.KeyID,
		KeySource:    r.KeySource,
		InputTokens:  r.InputTokens,
		OutputTokens: r.OutputTokens,
		CachedTokens: r.CachedTokens,
		TotalTokens:  r.TotalTokens,
	}
	if r.RecordedAt != nil {
		ev.RecordedAt = r.RecordedAt.UTC()
	}
	return ev
}

// RecordTokenUsageEvent inserts an immutable usage record idempotently.
// Returns (inserted=true, nil) when newly inserted, (false, nil) if already recorded.
func (r *CloudHubRepo) RecordTokenUsageEvent(ev domain.TokenUsageEvent) (bool, error) {
	id := strings.TrimSpace(ev.ID)
	if id == "" {
		return false, errors.New("usage event id is required")
	}
	total := ev.TotalTokens
	if total <= 0 {
		total = ev.InputTokens + ev.OutputTokens
	}
	recAt := ev.RecordedAt.UTC()
	if recAt.IsZero() {
		recAt = time.Now().UTC()
	}
	src := strings.TrimSpace(ev.KeySource)
	if src == "" {
		src = "personal"
	}
	var inserted bool
	err := r.DB.Transaction(func(tx *gorm.DB) error {
		var existing cloudTokenUsageEventRow
		err := tx.Where("id = ?", id).Take(&existing).Error
		if err == nil {
			inserted = false
			return nil
		}
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
		row := cloudTokenUsageEventRow{
			ID:           id,
			TenantID:     strings.TrimSpace(ev.TenantID),
			UserID:       ev.UserID,
			UserName:     strings.TrimSpace(ev.UserName),
			ProjectID:    strings.TrimSpace(ev.ProjectID),
			DeviceID:     strings.TrimSpace(ev.DeviceID),
			DeviceName:   strings.TrimSpace(ev.DeviceName),
			SessionID:    strings.TrimSpace(ev.SessionID),
			WorkItemID:   strings.TrimSpace(ev.WorkItemID),
			Title:        strings.TrimSpace(ev.Title),
			ToolID:       strings.TrimSpace(ev.ToolID),
			Provider:     strings.TrimSpace(ev.Provider),
			Model:        strings.TrimSpace(ev.Model),
			KeyID:        strings.TrimSpace(ev.KeyID),
			KeySource:    src,
			InputTokens:  maxInt64(0, ev.InputTokens),
			OutputTokens: maxInt64(0, ev.OutputTokens),
			CachedTokens: maxInt64(0, ev.CachedTokens),
			TotalTokens:  maxInt64(0, total),
			RecordedAt:   &recAt,
		}
		if err := tx.Create(&row).Error; err != nil {
			return err
		}
		inserted = true
		return nil
	})
	return inserted, err
}

func maxInt64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}

func (r *CloudHubRepo) ListTokenUsageEvents(userID int64, tenantID string, includeTeam bool, since time.Time, limit int) ([]domain.TokenUsageEvent, error) {
	if limit <= 0 || limit > 2000 {
		limit = 500
	}
	q := r.DB.Model(&cloudTokenUsageEventRow{})
	if !includeTeam {
		q = q.Where("user_id = ?", userID)
	} else if strings.TrimSpace(tenantID) != "" {
		q = q.Where("tenant_id = ? OR user_id = ?", strings.TrimSpace(tenantID), userID)
	}
	if !since.IsZero() {
		q = q.Where("recorded_at >= ?", since.UTC())
	}
	var rows []cloudTokenUsageEventRow
	if err := q.Order("recorded_at DESC").Limit(limit).Find(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]domain.TokenUsageEvent, 0, len(rows))
	for _, row := range rows {
		out = append(out, tokenUsageEventFromRow(row))
	}
	return out, nil
}

func (r *CloudHubRepo) SharedKeyTokensUsedSince(keyID string, since time.Time) (int64, error) {
	var total int64
	err := r.DB.Model(&cloudTokenUsageEventRow{}).
		Select("COALESCE(SUM(total_tokens), 0)").
		Where("key_id = ? AND recorded_at >= ?", strings.TrimSpace(keyID), since.UTC()).
		Scan(&total).Error
	return total, err
}

func sharedKeyFromRow(r cloudSharedKeyRow) domain.SharedAPIKey {
	var models []string
	if strings.TrimSpace(r.AllowedModelsJSON) != "" {
		_ = json.Unmarshal([]byte(r.AllowedModelsJSON), &models)
	}
	if models == nil {
		models = []string{}
	}
	var shared []int64
	if strings.TrimSpace(r.SharedUserIDsJSON) != "" {
		_ = json.Unmarshal([]byte(r.SharedUserIDsJSON), &shared)
	}
	if shared == nil {
		shared = []int64{}
	}
	k := domain.SharedAPIKey{
		ID:                r.ID,
		TenantID:          r.TenantID,
		OwnerUserID:       r.OwnerUserID,
		OwnerName:         r.OwnerName,
		Label:             r.Label,
		Provider:          r.Provider,
		BaseURL:           r.BaseURL,
		EnvVarName:        r.EnvVarName,
		SecretCiphertext:  r.SecretCiphertext,
		MaskedPreview:     r.MaskedPreview,
		SecretFingerprint: r.SecretFingerprint,
		AllowedModels:     models,
		ShareScope:        r.ShareScope,
		SharedUserIDs:     shared,
		AllowDeviceSync:   r.AllowDeviceSync,
		DailyTokenLimit:   r.DailyTokenLimit,
		UsedTokensTotal:   r.UsedTokensTotal,
		Status:            r.Status,
	}
	if r.LastUsedAt != nil {
		k.LastUsedAt = r.LastUsedAt.UTC()
	}
	if r.CreatedAt != nil {
		k.CreatedAt = r.CreatedAt.UTC()
	}
	if r.UpdatedAt != nil {
		k.UpdatedAt = r.UpdatedAt.UTC()
	}
	return k
}

func (r *CloudHubRepo) CreateSharedAPIKey(k domain.SharedAPIKey) (domain.SharedAPIKey, error) {
	now := time.Now().UTC()
	models := k.AllowedModels
	if models == nil {
		models = []string{}
	}
	shared := k.SharedUserIDs
	if shared == nil {
		shared = []int64{}
	}
	modelsJSON, _ := json.Marshal(models)
	sharedJSON, _ := json.Marshal(shared)
	scope := strings.TrimSpace(k.ShareScope)
	if scope != "team" && scope != "selected_members" {
		scope = "private"
	}
	status := strings.TrimSpace(k.Status)
	if status != "paused" && status != "revoked" {
		status = "active"
	}
	row := cloudSharedKeyRow{
		ID:                strings.TrimSpace(k.ID),
		TenantID:          strings.TrimSpace(k.TenantID),
		OwnerUserID:       k.OwnerUserID,
		OwnerName:         strings.TrimSpace(k.OwnerName),
		Label:             strings.TrimSpace(k.Label),
		Provider:          strings.ToLower(strings.TrimSpace(k.Provider)),
		BaseURL:           strings.TrimSpace(k.BaseURL),
		EnvVarName:        strings.TrimSpace(k.EnvVarName),
		SecretCiphertext:  k.SecretCiphertext,
		MaskedPreview:     k.MaskedPreview,
		SecretFingerprint: k.SecretFingerprint,
		AllowedModelsJSON: string(modelsJSON),
		ShareScope:        scope,
		SharedUserIDsJSON: string(sharedJSON),
		AllowDeviceSync:   k.AllowDeviceSync,
		DailyTokenLimit:   maxInt64(0, k.DailyTokenLimit),
		UsedTokensTotal:   maxInt64(0, k.UsedTokensTotal),
		Status:            status,
		CreatedAt:         &now,
		UpdatedAt:         &now,
	}
	if err := r.DB.Create(&row).Error; err != nil {
		return domain.SharedAPIKey{}, err
	}
	return sharedKeyFromRow(row), nil
}

func (r *CloudHubRepo) GetSharedAPIKey(id string) (domain.SharedAPIKey, bool, error) {
	var row cloudSharedKeyRow
	err := r.DB.Where("id = ?", strings.TrimSpace(id)).Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return domain.SharedAPIKey{}, false, nil
	}
	if err != nil {
		return domain.SharedAPIKey{}, false, err
	}
	return sharedKeyFromRow(row), true, nil
}

func (r *CloudHubRepo) ListSharedAPIKeysByTenant(tenantID string, ownerUserID int64) ([]domain.SharedAPIKey, error) {
	q := r.DB.Model(&cloudSharedKeyRow{}).Where("status <> ?", "revoked")
	if strings.TrimSpace(tenantID) != "" {
		q = q.Where("tenant_id = ? OR owner_user_id = ?", strings.TrimSpace(tenantID), ownerUserID)
	} else {
		q = q.Where("owner_user_id = ? OR share_scope = ?", ownerUserID, "team")
	}
	var rows []cloudSharedKeyRow
	if err := q.Order("updated_at DESC").Find(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]domain.SharedAPIKey, 0, len(rows))
	for _, row := range rows {
		out = append(out, sharedKeyFromRow(row))
	}
	return out, nil
}

func (r *CloudHubRepo) UpdateSharedAPIKey(k domain.SharedAPIKey) (domain.SharedAPIKey, error) {
	now := time.Now().UTC()
	models := k.AllowedModels
	if models == nil {
		models = []string{}
	}
	shared := k.SharedUserIDs
	if shared == nil {
		shared = []int64{}
	}
	modelsJSON, _ := json.Marshal(models)
	sharedJSON, _ := json.Marshal(shared)
	var out domain.SharedAPIKey
	err := r.DB.Transaction(func(tx *gorm.DB) error {
		var row cloudSharedKeyRow
		if err := tx.Where("id = ?", strings.TrimSpace(k.ID)).Take(&row).Error; err != nil {
			return err
		}
		row.Label = strings.TrimSpace(k.Label)
		row.Provider = strings.ToLower(strings.TrimSpace(k.Provider))
		row.BaseURL = strings.TrimSpace(k.BaseURL)
		row.EnvVarName = strings.TrimSpace(k.EnvVarName)
		if k.SecretCiphertext != "" {
			row.SecretCiphertext = k.SecretCiphertext
			row.MaskedPreview = k.MaskedPreview
			row.SecretFingerprint = k.SecretFingerprint
		}
		row.AllowedModelsJSON = string(modelsJSON)
		row.ShareScope = k.ShareScope
		row.SharedUserIDsJSON = string(sharedJSON)
		row.AllowDeviceSync = k.AllowDeviceSync
		row.DailyTokenLimit = maxInt64(0, k.DailyTokenLimit)
		row.Status = k.Status
		row.UpdatedAt = &now
		if err := tx.Save(&row).Error; err != nil {
			return err
		}
		out = sharedKeyFromRow(row)
		return nil
	})
	return out, err
}

func (r *CloudHubRepo) RevokeSharedAPIKey(id string) error {
	now := time.Now().UTC()
	return r.DB.Model(&cloudSharedKeyRow{}).
		Where("id = ?", strings.TrimSpace(id)).
		Updates(map[string]any{"status": "revoked", "updated_at": &now}).Error
}

func (r *CloudHubRepo) IncrementSharedKeyUsage(id string, delta int64) error {
	if delta <= 0 {
		return nil
	}
	now := time.Now().UTC()
	return r.DB.Model(&cloudSharedKeyRow{}).
		Where("id = ?", strings.TrimSpace(id)).
		Updates(map[string]any{
			"used_tokens_total": gorm.Expr("used_tokens_total + ?", delta),
			"last_used_at":      &now,
			"updated_at":        &now,
		}).Error
}
