package repo

import (
	"agentflow/internal/domain"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

func workspaceSessionSyncFromRow(r workspaceSessionSyncRow) domain.WorkspaceSessionSync {
	var files []string
	if strings.TrimSpace(r.ModifiedFilesJSON) != "" {
		_ = json.Unmarshal([]byte(r.ModifiedFilesJSON), &files)
	}
	var turns []domain.WorkspaceSessionTurn
	if strings.TrimSpace(r.RecentTurnsJSON) != "" {
		_ = json.Unmarshal([]byte(r.RecentTurnsJSON), &turns)
	}
	return domain.WorkspaceSessionSync{
		ID:                r.ID,
		TenantID:          r.TenantID,
		OwnerUserID:       r.OwnerUserID,
		OwnerName:         r.OwnerName,
		ProjectID:         r.ProjectID,
		ProjectName:       r.ProjectName,
		RepositoryID:      r.RepositoryID,
		RepoName:          r.RepoName,
		RepoURL:           r.RepoURL,
		TopicID:           r.TopicID,
		IssueID:           r.IssueID,
		IssueKey:          r.IssueKey,
		DeviceID:          r.DeviceID,
		DeviceName:        r.DeviceName,
		DeviceOS:          r.DeviceOS,
		WorktreeID:        r.WorktreeID,
		WorktreePath:      r.WorktreePath,
		Branch:            r.Branch,
		HeadSHA:           r.HeadSHA,
		Dirty:             r.Dirty,
		DirtySummary:      r.DirtySummary,
		ModifiedFiles:     files,
		ToolID:            r.ToolID,
		ExternalSessionID: r.ExternalSessionID,
		Title:             r.Title,
		Summary:           r.Summary,
		RecentTurns:       turns,
		HandoffMarkdown:   r.HandoffMarkdown,
		KeyWork:           r.KeyWork,
		Visibility:        firstNonEmptyStr(r.Visibility, "private"),
		CheckpointID:      r.CheckpointID,
		Status:            r.Status,
		SyncedAt:          r.SyncedAt,
		CreatedAt:         r.CreatedAt,
		UpdatedAt:         r.UpdatedAt,
	}
}

func workspaceSessionSyncToRow(v domain.WorkspaceSessionSync) workspaceSessionSyncRow {
	filesJSON := "[]"
	if len(v.ModifiedFiles) > 0 {
		if b, err := json.Marshal(v.ModifiedFiles); err == nil {
			filesJSON = string(b)
		}
	}
	turnsJSON := "[]"
	if len(v.RecentTurns) > 0 {
		if b, err := json.Marshal(v.RecentTurns); err == nil {
			turnsJSON = string(b)
		}
	}
	return workspaceSessionSyncRow{
		ID:                v.ID,
		TenantID:          v.TenantID,
		OwnerUserID:       v.OwnerUserID,
		OwnerName:         v.OwnerName,
		ProjectID:         v.ProjectID,
		ProjectName:       v.ProjectName,
		RepositoryID:      v.RepositoryID,
		RepoName:          v.RepoName,
		RepoURL:           v.RepoURL,
		TopicID:           v.TopicID,
		IssueID:           v.IssueID,
		IssueKey:          v.IssueKey,
		DeviceID:          v.DeviceID,
		DeviceName:        v.DeviceName,
		DeviceOS:          v.DeviceOS,
		WorktreeID:        v.WorktreeID,
		WorktreePath:      v.WorktreePath,
		Branch:            v.Branch,
		HeadSHA:           v.HeadSHA,
		Dirty:             v.Dirty,
		DirtySummary:      v.DirtySummary,
		ModifiedFilesJSON: filesJSON,
		ToolID:            v.ToolID,
		ExternalSessionID: v.ExternalSessionID,
		Title:             v.Title,
		Summary:           v.Summary,
		RecentTurnsJSON:   turnsJSON,
		HandoffMarkdown:   v.HandoffMarkdown,
		KeyWork:           v.KeyWork,
		Visibility:        firstNonEmptyStr(v.Visibility, "private"),
		CheckpointID:      v.CheckpointID,
		Status:            v.Status,
		SyncedAt:          v.SyncedAt,
		CreatedAt:         v.CreatedAt,
		UpdatedAt:         v.UpdatedAt,
	}
}

// UpsertWorkspaceSessionSync creates or updates a cross-device workspace/session checkpoint.
func (r *CollabRepo) UpsertWorkspaceSessionSync(v domain.WorkspaceSessionSync) (domain.WorkspaceSessionSync, error) {
	now := time.Now().UTC()
	if v.SyncedAt.IsZero() {
		v.SyncedAt = now
	}
	if v.UpdatedAt.IsZero() {
		v.UpdatedAt = now
	}
	if strings.TrimSpace(v.Status) == "" {
		v.Status = "active"
	}
	switch strings.ToLower(strings.TrimSpace(v.Visibility)) {
	case "project", "team":
		v.Visibility = strings.ToLower(strings.TrimSpace(v.Visibility))
	default:
		v.Visibility = "private"
	}
	err := r.DB.Transaction(func(tx *gorm.DB) error {
		var existing workspaceSessionSyncRow
		findErr := tx.Where("id = ?", v.ID).First(&existing).Error
		if findErr == nil {
			if existing.OwnerUserID > 0 && v.OwnerUserID > 0 && existing.OwnerUserID != v.OwnerUserID {
				return errors.New("workspace sync record belongs to another user")
			}
			v.CreatedAt = existing.CreatedAt
		} else if !errors.Is(findErr, gorm.ErrRecordNotFound) {
			return findErr
		}
		if v.CreatedAt.IsZero() {
			v.CreatedAt = now
		}
		row := workspaceSessionSyncToRow(v)
		return tx.Clauses(clause.OnConflict{UpdateAll: true}).Create(&row).Error
	})
	if err != nil {
		return domain.WorkspaceSessionSync{}, err
	}
	return v, nil
}

// GetWorkspaceSessionSync fetches a single synced workspace session by ID.
func (r *CollabRepo) GetWorkspaceSessionSync(id string) (domain.WorkspaceSessionSync, bool, error) {
	var row workspaceSessionSyncRow
	err := r.DB.Where("id = ?", strings.TrimSpace(id)).First(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return domain.WorkspaceSessionSync{}, false, nil
	}
	if err != nil {
		return domain.WorkspaceSessionSync{}, false, err
	}
	return workspaceSessionSyncFromRow(row), true, nil
}

// WorkspaceSessionSyncFilter controls list queries.
type WorkspaceSessionSyncFilter struct {
	OwnerUserID  int64
	ProjectIDs   []string
	ProjectID    string
	DeviceID     string
	KeyOnly      bool
	SharedOnly   bool // If true, restricts strictly to visibility IN ('project','team')
	Limit        int
}

// ListWorkspaceSessionSyncs returns synced workspace/session checkpoints newest first.
func (r *CollabRepo) ListWorkspaceSessionSyncs(f WorkspaceSessionSyncFilter) ([]domain.WorkspaceSessionSync, error) {
	q := r.DB.Model(&workspaceSessionSyncRow{})
	if f.OwnerUserID > 0 {
		q = q.Where("owner_user_id = ?", f.OwnerUserID)
	} else if len(f.ProjectIDs) > 0 {
		q = q.Where("project_id IN ?", f.ProjectIDs)
	}
	if pid := strings.TrimSpace(f.ProjectID); pid != "" {
		q = q.Where("project_id = ?", pid)
	}
	if did := strings.TrimSpace(f.DeviceID); did != "" {
		q = q.Where("device_id = ?", did)
	}
	if f.KeyOnly {
		q = q.Where("key_work = ?", true)
	}
	if f.SharedOnly {
		q = q.Where("visibility IN ?", []string{"project", "team"})
	}
	limit := f.Limit
	if limit <= 0 || limit > 100 {
		limit = 50
	}
	var rows []workspaceSessionSyncRow
	if err := q.Order("key_work desc, updated_at desc").Limit(limit).Find(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]domain.WorkspaceSessionSync, 0, len(rows))
	for _, row := range rows {
		out = append(out, workspaceSessionSyncFromRow(row))
	}
	return out, nil
}

// DeleteWorkspaceSessionSync deletes a synced workspace checkpoint owned by ownerUserID.
func (r *CollabRepo) DeleteWorkspaceSessionSync(id string, ownerUserID int64, isAdmin bool) error {
	q := r.DB.Where("id = ?", strings.TrimSpace(id))
	if !isAdmin && ownerUserID > 0 {
		q = q.Where("owner_user_id = ?", ownerUserID)
	}
	res := q.Delete(&workspaceSessionSyncRow{})
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return gorm.ErrRecordNotFound
	}
	return nil
}
