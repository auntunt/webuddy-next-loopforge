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

// UpdateCollabTopicMeta updates continuity/binding fields on a topic without
// advancing UpdatedAt when called inside a delivery/command lock if callers
// want to preserve document optimistic-lock timestamps.
func (r *CollabRepo) SaveCollabTopicMetadata(v domain.CollabTopic) error {
	if v.ContextVersion <= 0 {
		v.ContextVersion = 1
	}
	return r.DB.Model(&collabTopicRow{}).Where("id = ?", v.ID).UpdateColumns(map[string]any{
		"linked_issue_id":      v.LinkedIssueID,
		"executor_device_id":   v.ExecutorDeviceID,
		"executor_device_name": v.ExecutorDeviceName,
		"executor_tool":        v.ExecutorTool,
		"bound_workspace_id":   v.BoundWorkspaceID,
		"active_run_id":        v.ActiveRunID,
		"active_round":         v.ActiveRound,
		"context_version":      v.ContextVersion,
		"acceptance_criteria":  v.AcceptanceCriteria,
		"verify_cmd":           v.VerifyCmd,
		"max_attempts":         v.MaxAttempts,
		"max_duration_sec":     v.MaxDurationSec,
		"status":               v.Status,
	}).Error
}

func (r *CollabRepo) GetCollabTopicByLinkedIssue(issueID string) (domain.CollabTopic, bool, error) {
	if strings.TrimSpace(issueID) == "" {
		return domain.CollabTopic{}, false, nil
	}
	var row collabTopicRow
	err := r.DB.Where("linked_issue_id = ?", issueID).Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return domain.CollabTopic{}, false, nil
	}
	if err != nil {
		return domain.CollabTopic{}, false, err
	}
	return collabTopicFromRow(row), true, nil
}

func (r *CollabRepo) UpdateCollabDispatchRun(v domain.CollabDispatchRun) (domain.CollabDispatchRun, error) {
	v.UpdatedAt = time.Now().UTC()
	if v.Status == "" {
		v.Status = v.Verdict
	}
	if v.RuleRefsJSON == "" && len(v.RuleRefs) > 0 {
		if raw, err := json.Marshal(v.RuleRefs); err == nil {
			v.RuleRefsJSON = string(raw)
		}
	}
	row := dispatchToRow(v)
	err := r.DB.Model(&row).Select("*").Omit("created_at").UpdateColumns(&row).Error
	return dispatchFromRow(row), err
}

func (r *CollabRepo) FindCollabDispatchRunByLeaseOrInstance(topicID, instanceID, leaseID string) (domain.CollabDispatchRun, bool, error) {
	q := r.DB.Model(&collabDispatchRunRow{}).Where("topic_id = ?", topicID)
	switch {
	case leaseID != "":
		q = q.Where("lease_id = ?", leaseID)
	case instanceID != "":
		q = q.Where("instance_id = ?", instanceID)
	default:
		return domain.CollabDispatchRun{}, false, nil
	}
	var row collabDispatchRunRow
	err := q.Order("round DESC, created_at DESC").Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return domain.CollabDispatchRun{}, false, nil
	}
	if err != nil {
		return domain.CollabDispatchRun{}, false, err
	}
	return dispatchFromRow(row), true, nil
}

func (r *CollabRepo) LatestCollabDispatchRun(topicID string) (domain.CollabDispatchRun, bool, error) {
	var row collabDispatchRunRow
	err := r.DB.Model(&collabDispatchRunRow{}).Where("topic_id = ?", topicID).Order("round DESC, updated_at DESC, created_at DESC, id DESC").Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return domain.CollabDispatchRun{}, false, nil
	}
	if err != nil {
		return domain.CollabDispatchRun{}, false, err
	}
	return dispatchFromRow(row), true, nil
}

func collabDeviceFromRow(row collabDeviceRow) domain.CollabDevice {
	d := domain.CollabDevice{
		ID: row.ID, OwnerUserID: row.OwnerUserID, OwnerName: row.OwnerName,
		Name: row.Name, OS: row.OS, Arch: row.Arch, ToolsJSON: row.ToolsJSON,
		Status: row.Status, LastSeenAt: row.LastSeenAt, CreatedAt: row.CreatedAt, UpdatedAt: row.UpdatedAt,
	}
	if strings.TrimSpace(d.ToolsJSON) != "" {
		_ = json.Unmarshal([]byte(d.ToolsJSON), &d.Tools)
	}
	if time.Since(d.LastSeenAt) > 90*time.Second {
		d.Status = "offline"
	} else if d.Status == "" {
		d.Status = "online"
	}
	return d
}

func (r *CollabRepo) UpsertCollabDevice(d domain.CollabDevice) (domain.CollabDevice, error) {
	now := time.Now().UTC()
	if d.LastSeenAt.IsZero() {
		d.LastSeenAt = now
	}
	if d.Status == "" {
		d.Status = "online"
	}
	if d.ToolsJSON == "" && len(d.Tools) > 0 {
		if raw, err := json.Marshal(d.Tools); err == nil {
			d.ToolsJSON = string(raw)
		}
	}
	var existing collabDeviceRow
	err := r.DB.Where("id = ?", d.ID).Take(&existing).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		row := collabDeviceRow{
			ID: d.ID, OwnerUserID: d.OwnerUserID, OwnerName: d.OwnerName,
			Name: d.Name, OS: d.OS, Arch: d.Arch, ToolsJSON: d.ToolsJSON,
			Status: d.Status, LastSeenAt: d.LastSeenAt, CreatedAt: now, UpdatedAt: now,
		}
		return collabDeviceFromRow(row), r.DB.Create(&row).Error
	}
	if err != nil {
		return domain.CollabDevice{}, err
	}
	existing.OwnerUserID = d.OwnerUserID
	if d.OwnerName != "" {
		existing.OwnerName = d.OwnerName
	}
	if d.Name != "" {
		existing.Name = d.Name
	}
	existing.OS = d.OS
	existing.Arch = d.Arch
	existing.ToolsJSON = d.ToolsJSON
	existing.Status = d.Status
	existing.LastSeenAt = d.LastSeenAt
	existing.UpdatedAt = now
	return collabDeviceFromRow(existing), r.DB.Model(&existing).Select("*").Omit("created_at").UpdateColumns(&existing).Error
}

func (r *CollabRepo) GetCollabDevice(id string) (domain.CollabDevice, bool, error) {
	if strings.TrimSpace(id) == "" {
		return domain.CollabDevice{}, false, nil
	}
	var row collabDeviceRow
	err := r.DB.Where("id = ?", id).Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return domain.CollabDevice{}, false, nil
	}
	if err != nil {
		return domain.CollabDevice{}, false, err
	}
	return collabDeviceFromRow(row), true, nil
}

func (r *CollabRepo) ListCollabDevices() ([]domain.CollabDevice, error) {
	var rows []collabDeviceRow
	if err := r.DB.Order("last_seen_at DESC, id ASC").Find(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]domain.CollabDevice, 0, len(rows))
	for _, row := range rows {
		out = append(out, collabDeviceFromRow(row))
	}
	return out, nil
}

func collabCommandFromRow(row collabCommandRow) domain.CollabCommand {
	return domain.CollabCommand{
		ID: row.ID, TopicID: row.TopicID, RequestID: row.RequestID, Kind: row.Kind, Status: row.Status,
		TargetDeviceID: row.TargetDeviceID, TargetRunID: row.TargetRunID, TargetRound: row.TargetRound,
		QuestionID: row.QuestionID, CandidateID: row.CandidateID, ParentEntryID: row.ParentEntryID,
		Tool: row.Tool, PayloadMarkdown: row.PayloadMarkdown, MetaJSON: row.MetaJSON,
		CreatedBy: row.CreatedBy, CreatedByUserID: row.CreatedByUserID,
		ClaimedByDeviceID: row.ClaimedByDeviceID, ClaimedAt: row.ClaimedAt,
		AppliedAt: row.AppliedAt, AppliedLeaseID: row.AppliedLeaseID,
		AppliedContextVersion: row.AppliedContextVersion, RejectReason: row.RejectReason,
		CreatedAt: row.CreatedAt, UpdatedAt: row.UpdatedAt,
	}
}

func collabCommandToRow(c domain.CollabCommand) collabCommandRow {
	return collabCommandRow{
		ID: c.ID, TopicID: c.TopicID, RequestID: c.RequestID, Kind: c.Kind, Status: c.Status,
		TargetDeviceID: c.TargetDeviceID, TargetRunID: c.TargetRunID, TargetRound: c.TargetRound,
		QuestionID: c.QuestionID, CandidateID: c.CandidateID, ParentEntryID: c.ParentEntryID,
		Tool: c.Tool, PayloadMarkdown: c.PayloadMarkdown, MetaJSON: c.MetaJSON,
		CreatedBy: c.CreatedBy, CreatedByUserID: c.CreatedByUserID,
		ClaimedByDeviceID: c.ClaimedByDeviceID, ClaimedAt: c.ClaimedAt,
		AppliedAt: c.AppliedAt, AppliedLeaseID: c.AppliedLeaseID,
		AppliedContextVersion: c.AppliedContextVersion, RejectReason: c.RejectReason,
		CreatedAt: c.CreatedAt, UpdatedAt: c.UpdatedAt,
	}
}

func (r *CollabRepo) GetCollabCommand(id string) (domain.CollabCommand, bool, error) {
	var row collabCommandRow
	err := r.DB.Where("id = ?", id).Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return domain.CollabCommand{}, false, nil
	}
	if err != nil {
		return domain.CollabCommand{}, false, err
	}
	return collabCommandFromRow(row), true, nil
}

func (r *CollabRepo) FindCollabCommandByRequest(topicID, requestID string) (domain.CollabCommand, bool, error) {
	if strings.TrimSpace(requestID) == "" {
		return domain.CollabCommand{}, false, nil
	}
	var row collabCommandRow
	err := r.DB.Where("topic_id = ? AND request_id = ?", topicID, requestID).Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return domain.CollabCommand{}, false, nil
	}
	if err != nil {
		return domain.CollabCommand{}, false, err
	}
	return collabCommandFromRow(row), true, nil
}

func (r *CollabRepo) CreateCollabCommand(c domain.CollabCommand) (domain.CollabCommand, error) {
	now := time.Now().UTC()
	c.CreatedAt = now
	c.UpdatedAt = now
	if c.Status == "" {
		c.Status = "queued"
	}
	row := collabCommandToRow(c)
	return collabCommandFromRow(row), r.DB.Create(&row).Error
}

func (r *CollabRepo) UpdateCollabCommand(c domain.CollabCommand) (domain.CollabCommand, error) {
	c.UpdatedAt = time.Now().UTC()
	row := collabCommandToRow(c)
	err := r.DB.Model(&row).Select("*").Omit("created_at").UpdateColumns(&row).Error
	return collabCommandFromRow(row), err
}

func (r *CollabRepo) ListCollabCommands(topicID string, limit int) ([]domain.CollabCommand, error) {
	q := r.DB.Model(&collabCommandRow{}).Where("topic_id = ?", topicID).Order("created_at ASC, id ASC")
	if limit > 0 {
		q = q.Limit(limit)
	}
	var rows []collabCommandRow
	if err := q.Find(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]domain.CollabCommand, 0, len(rows))
	for _, row := range rows {
		out = append(out, collabCommandFromRow(row))
	}
	return out, nil
}

func (r *CollabRepo) SupersedeQueuedCollabCommands(topicID, oldDeviceID string) error {
	now := time.Now().UTC()
	q := r.DB.Model(&collabCommandRow{}).Where("topic_id = ? AND status IN ?", topicID, []string{"queued", "claimed"})
	if oldDeviceID != "" {
		q = q.Where("target_device_id = ?", oldDeviceID)
	}
	return q.Updates(map[string]any{"status": "superseded", "updated_at": now}).Error
}

// SupersedeOtherDeviceCollabCommands supersedes any queued/claimed commands for
// topicID that are not targeted at keepDeviceID (including unassigned ones).
func (r *CollabRepo) SupersedeOtherDeviceCollabCommands(topicID, keepDeviceID string) error {
	now := time.Now().UTC()
	return r.DB.Model(&collabCommandRow{}).
		Where("topic_id = ? AND status IN ? AND target_device_id <> ?", topicID, []string{"queued", "claimed"}, keepDeviceID).
		Updates(map[string]any{"status": "superseded", "updated_at": now}).Error
}

// ClaimCollabCommands atomically transitions up to limit queued commands
// targeted at deviceID (or stale claimed commands older than 5 minutes for the
// same device) into claimed state.
func (r *CollabRepo) ClaimCollabCommands(deviceID string, limit int) ([]domain.CollabCommand, error) {
	if strings.TrimSpace(deviceID) == "" {
		return nil, nil
	}
	if limit <= 0 || limit > 20 {
		limit = 10
	}
	var claimed []domain.CollabCommand
	err := r.DB.Transaction(func(tx *gorm.DB) error {
		now := time.Now().UTC()
		staleBefore := now.Add(-5 * time.Minute)
		var rows []collabCommandRow
		err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("target_device_id = ? AND (status = ? OR (status = ? AND claimed_at < ?))", deviceID, "queued", "claimed", staleBefore).
			Order("created_at ASC, id ASC").
			Limit(limit).
			Find(&rows).Error
		if err != nil {
			return err
		}
		for _, row := range rows {
			row.Status = "claimed"
			row.ClaimedByDeviceID = deviceID
			row.ClaimedAt = &now
			row.UpdatedAt = now
			if err := tx.Model(&row).Updates(map[string]any{
				"status":               "claimed",
				"claimed_by_device_id": deviceID,
				"claimed_at":           &now,
				"updated_at":           now,
			}).Error; err != nil {
				return err
			}
			claimed = append(claimed, collabCommandFromRow(row))
		}
		return nil
	})
	return claimed, err
}

func (r *CollabRepo) ListPendingCollabCommandsForTopics(topicIDs []string) ([]domain.CollabCommand, error) {
	if len(topicIDs) == 0 {
		return nil, nil
	}
	var rows []collabCommandRow
	err := r.DB.Where("topic_id IN ? AND status IN ?", topicIDs, []string{"queued", "claimed"}).
		Order("created_at ASC, id ASC").Find(&rows).Error
	if err != nil {
		return nil, err
	}
	out := make([]domain.CollabCommand, 0, len(rows))
	for _, row := range rows {
		out = append(out, collabCommandFromRow(row))
	}
	return out, nil
}
