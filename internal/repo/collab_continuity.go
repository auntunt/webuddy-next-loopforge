package repo

import (
	"agentflow/internal/domain"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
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
		"linked_issue_id":       v.LinkedIssueID,
		"source_issue_explicit": v.SourceIssueExplicit,
		"source_issue_version":  v.SourceIssueVersion,
		"assignee_user_id":      v.AssigneeUserID,
		"assignee_name":         v.AssigneeName,
		"reviewer_user_id":      v.ReviewerUserID,
		"reviewer_name":         v.ReviewerName,
		"signer_user_id":        v.SignerUserID,
		"signer_name":           v.SignerName,
		"executor_device_id":    v.ExecutorDeviceID,
		"executor_device_name":  v.ExecutorDeviceName,
		"executor_tool":         v.ExecutorTool,
		"bound_workspace_id":    v.BoundWorkspaceID,
		"active_run_id":         v.ActiveRunID,
		"active_round":          v.ActiveRound,
		"context_version":       v.ContextVersion,
		"acceptance_criteria":   v.AcceptanceCriteria,
		"verify_cmd":            v.VerifyCmd,
		"max_attempts":          v.MaxAttempts,
		"max_duration_sec":      v.MaxDurationSec,
		"status":                v.Status,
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
		CapabilitiesJSON: row.CapabilitiesJSON,
		Status:           row.Status, LastSeenAt: row.LastSeenAt, CreatedAt: row.CreatedAt, UpdatedAt: row.UpdatedAt,
	}
	if strings.TrimSpace(d.ToolsJSON) != "" {
		_ = json.Unmarshal([]byte(d.ToolsJSON), &d.Tools)
	}
	if strings.TrimSpace(d.CapabilitiesJSON) != "" {
		_ = json.Unmarshal([]byte(d.CapabilitiesJSON), &d.Capabilities)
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
	if d.CapabilitiesJSON == "" && len(d.Capabilities) > 0 {
		if raw, err := json.Marshal(d.Capabilities); err == nil {
			d.CapabilitiesJSON = string(raw)
		}
	}
	var existing collabDeviceRow
	err := r.DB.Where("id = ?", d.ID).Take(&existing).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		row := collabDeviceRow{
			ID: d.ID, OwnerUserID: d.OwnerUserID, OwnerName: d.OwnerName,
			Name: d.Name, OS: d.OS, Arch: d.Arch, ToolsJSON: d.ToolsJSON,
			CapabilitiesJSON: d.CapabilitiesJSON,
			Status:           d.Status, LastSeenAt: d.LastSeenAt, CreatedAt: now, UpdatedAt: now,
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
	existing.CapabilitiesJSON = d.CapabilitiesJSON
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
	if c.CreatedAt.IsZero() {
		c.CreatedAt = now
	}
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
	return r.ListCollabCommandsByFilter(topicID, nil, "", 0, limit)
}

// ListCollabCommandsByFilter returns matching commands in chronological ascending order.
// When limit > 0, it fetches the MOST RECENT limit rows (never truncating active tail rows
// behind older history) and reverses them back into ascending order. When limit <= 0, all
// matching rows are returned without truncation.
func (r *CollabRepo) ListCollabCommandsByFilter(topicID string, statuses []string, kind string, round int, limit int) ([]domain.CollabCommand, error) {
	q := r.DB.Model(&collabCommandRow{}).Where("topic_id = ?", topicID)
	if len(statuses) > 0 {
		q = q.Where("status IN ?", statuses)
	}
	if strings.TrimSpace(kind) != "" {
		q = q.Where("kind = ?", strings.TrimSpace(kind))
	}
	if round > 0 {
		q = q.Where("target_round = ?", round)
	}
	var rows []collabCommandRow
	if limit > 0 {
		if err := q.Order("created_at DESC, id DESC").Limit(limit).Find(&rows).Error; err != nil {
			return nil, err
		}
		slices.Reverse(rows)
	} else {
		if err := q.Order("created_at ASC, id ASC").Find(&rows).Error; err != nil {
			return nil, err
		}
	}
	out := make([]domain.CollabCommand, 0, len(rows))
	for _, row := range rows {
		out = append(out, collabCommandFromRow(row))
	}
	return out, nil
}

func (r *CollabRepo) SupersedeQueuedCollabCommands(topicID, oldDeviceID string) error {
	now := time.Now().UTC()
	q := r.DB.Model(&collabCommandRow{}).Where("topic_id = ? AND status IN ?", topicID, []string{"queued", "claimed", "waiting_rule_fix", "waiting_catalog"})
	if oldDeviceID != "" {
		q = q.Where("target_device_id = ?", oldDeviceID)
	}
	return q.Updates(map[string]any{"status": "superseded", "updated_at": now}).Error
}

// SupersedeOtherDeviceCollabCommands supersedes any queued/claimed/waiting_rule_fix/waiting_catalog
// commands for topicID that are not targeted at keepDeviceID (including unassigned ones).
func (r *CollabRepo) SupersedeOtherDeviceCollabCommands(topicID, keepDeviceID string) error {
	now := time.Now().UTC()
	return r.DB.Model(&collabCommandRow{}).
		Where("topic_id = ? AND status IN ? AND target_device_id <> ?", topicID, []string{"queued", "claimed", "waiting_rule_fix", "waiting_catalog"}, keepDeviceID).
		Updates(map[string]any{"status": "superseded", "updated_at": now}).Error
}

// ClaimDueWaitingCatalogCommands atomically transitions waiting_catalog commands whose backoff
// elapsed back into claimed state so transient /api/repositories outages auto-recover cleanly.
func (r *CollabRepo) ClaimDueWaitingCatalogCommands(deviceID string, dueBefore time.Time, limit int) ([]domain.CollabCommand, error) {
	if strings.TrimSpace(deviceID) == "" {
		return nil, nil
	}
	if limit <= 0 || limit > 20 {
		limit = 10
	}
	var claimed []domain.CollabCommand
	err := r.DB.Transaction(func(tx *gorm.DB) error {
		now := time.Now().UTC()
		var rows []collabCommandRow
		err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("target_device_id = ? AND status = ? AND updated_at <= ?", deviceID, "waiting_catalog", dueBefore).
			Order("updated_at ASC, id ASC").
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

// ListWaitingRuleFixCollabCommandsForDevice lists commands paused due to mandatory rule
// budget overflow so claimCommands can re-check them after rules are shortened or revoked.
func (r *CollabRepo) ListWaitingRuleFixCollabCommandsForDevice(deviceID string, limit int) ([]domain.CollabCommand, error) {
	return r.ListWaitingRuleFixCollabCommandsAfter(deviceID, nil, "", limit)
}

// ListWaitingRuleFixCollabCommandsAfter returns up to limit waiting_rule_fix commands
// strictly after the (afterCreatedAt, afterID) keyset cursor in (created_at ASC, id ASC) order.
func (r *CollabRepo) ListWaitingRuleFixCollabCommandsAfter(deviceID string, afterCreatedAt *time.Time, afterID string, limit int) ([]domain.CollabCommand, error) {
	if strings.TrimSpace(deviceID) == "" {
		return nil, nil
	}
	if limit <= 0 || limit > 20 {
		limit = 10
	}
	q := r.DB.Where("target_device_id = ? AND status = ?", deviceID, "waiting_rule_fix")
	if afterCreatedAt != nil && !afterCreatedAt.IsZero() {
		q = q.Where("(created_at > ? OR (created_at = ? AND id > ?))", *afterCreatedAt, *afterCreatedAt, afterID)
	}
	var rows []collabCommandRow
	err := q.Order("created_at ASC, id ASC").Limit(limit).Find(&rows).Error
	if err != nil {
		return nil, err
	}
	out := make([]domain.CollabCommand, 0, len(rows))
	for _, row := range rows {
		out = append(out, collabCommandFromRow(row))
	}
	return out, nil
}

// ListWaitingRuleFixCollabCommandsForProjects returns up to limit waiting_rule_fix commands
// targeted at deviceID whose topics belong to one of projectIDs, enabling instant event-driven wakeup.
func (r *CollabRepo) ListWaitingRuleFixCollabCommandsForProjects(deviceID string, projectIDs []string, limit int) ([]domain.CollabCommand, error) {
	if strings.TrimSpace(deviceID) == "" || len(projectIDs) == 0 {
		return nil, nil
	}
	if limit <= 0 || limit > 20 {
		limit = 10
	}
	var rows []collabCommandRow
	err := r.DB.Table("collab_commands").
		Select("collab_commands.*").
		Joins("JOIN collab_topics ON collab_topics.id = collab_commands.topic_id").
		Where("collab_commands.target_device_id = ? AND collab_commands.status = ? AND collab_topics.project_id IN ?", deviceID, "waiting_rule_fix", projectIDs).
		Order("collab_commands.created_at ASC, collab_commands.id ASC").
		Limit(limit).
		Find(&rows).Error
	if err != nil {
		return nil, err
	}
	out := make([]domain.CollabCommand, 0, len(rows))
	for _, row := range rows {
		out = append(out, collabCommandFromRow(row))
	}
	return out, nil
}

// PromoteWaitingRuleFixCommandToClaimed atomically transitions a single waiting_rule_fix command
// into claimed state exactly once when rules fit the complete delivery budget again.
func (r *CollabRepo) PromoteWaitingRuleFixCommandToClaimed(cmdID, deviceID string) (domain.CollabCommand, bool, error) {
	if strings.TrimSpace(cmdID) == "" || strings.TrimSpace(deviceID) == "" {
		return domain.CollabCommand{}, false, nil
	}
	var promoted domain.CollabCommand
	var ok bool
	err := r.DB.Transaction(func(tx *gorm.DB) error {
		now := time.Now().UTC()
		var row collabCommandRow
		qErr := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("id = ? AND target_device_id = ? AND status = ?", cmdID, deviceID, "waiting_rule_fix").
			Take(&row).Error
		if errors.Is(qErr, gorm.ErrRecordNotFound) {
			return nil
		}
		if qErr != nil {
			return qErr
		}
		row.Status = "claimed"
		row.ClaimedByDeviceID = deviceID
		row.ClaimedAt = &now
		row.RejectReason = ""
		row.UpdatedAt = now
		res := tx.Model(&collabCommandRow{}).
			Where("id = ? AND target_device_id = ? AND status = ?", cmdID, deviceID, "waiting_rule_fix").
			Updates(map[string]any{
				"status":               "claimed",
				"claimed_by_device_id": deviceID,
				"claimed_at":           &now,
				"reject_reason":        "",
				"updated_at":           now,
			})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return nil
		}
		promoted = collabCommandFromRow(row)
		ok = true
		return nil
	})
	return promoted, ok, err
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

func escapeLikeBang(s string) string {
	s = strings.ReplaceAll(s, "!", "!!")
	s = strings.ReplaceAll(s, "%", "!%")
	s = strings.ReplaceAll(s, "_", "!_")
	return s
}

// CreateOrGetCollabTopicBySourceRef atomically binds (project_id, source_ref) -> topic_id
// inside a database transaction so concurrent submissions never create duplicate topics and
// later doc_markdown rewrites never break the origin link. Legacy topics carrying the backticked
// source_ref in doc_markdown are backfilled; historical duplicates are preserved and counted.
func (r *CollabRepo) CreateOrGetCollabTopicBySourceRef(v domain.CollabTopic) (domain.CollabTopic, bool, int, error) {
	ref := strings.TrimSpace(v.SourceRef)
	if ref == "" {
		created, err := r.CreateCollabTopic(v)
		return created, err == nil, 0, err
	}
	v.SourceRef = ref
	var result domain.CollabTopic
	created := false
	conflictCount := 0
	txErr := r.DB.Transaction(func(tx *gorm.DB) error {
		var binding collabSourceBindingRow
		bErr := tx.Where("project_id = ? AND source_ref = ?", v.ProjectID, ref).Take(&binding).Error
		if bErr == nil {
			var existing collabTopicRow
			tErr := tx.Where("id = ?", binding.TopicID).Take(&existing).Error
			if tErr == nil {
				result = collabTopicFromRow(existing)
				return nil
			}
			if !errors.Is(tErr, gorm.ErrRecordNotFound) {
				return tErr
			}
			_ = tx.Where("project_id = ? AND source_ref = ?", v.ProjectID, ref).Delete(&collabSourceBindingRow{}).Error
		} else if !errors.Is(bErr, gorm.ErrRecordNotFound) {
			return bErr
		}
		marker := "`" + ref + "`"
		var candidates []collabTopicRow
		if err := tx.Where("project_id = ? AND (source_ref = ? OR doc_markdown LIKE ? ESCAPE '!')", v.ProjectID, ref, "%"+escapeLikeBang(marker)+"%").
			Order("created_at ASC, id ASC").Find(&candidates).Error; err != nil {
			return err
		}
		var matches []collabTopicRow
		for _, cand := range candidates {
			if cand.SourceRef == ref || strings.Contains(cand.DocMarkdown, marker) {
				matches = append(matches, cand)
			}
		}
		if len(matches) > 0 {
			winner := matches[0]
			conflictCount = len(matches)
			if winner.SourceRef == "" {
				winner.SourceRef = ref
				_ = tx.Model(&collabTopicRow{}).Where("id = ?", winner.ID).UpdateColumn("source_ref", ref).Error
			}
			_ = tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&collabSourceBindingRow{
				ProjectID: v.ProjectID, SourceRef: ref, TopicID: winner.ID, CreatedAt: time.Now().UTC(),
			}).Error
			result = collabTopicFromRow(winner)
			return nil
		}
		now := time.Now().UTC()
		v.CreatedAt = now
		v.UpdatedAt = now.Truncate(time.Millisecond)
		v.LastActivityAt = v.UpdatedAt
		row := collabTopicToRow(v)
		if err := tx.Create(&row).Error; err != nil {
			return err
		}
		if err := tx.Create(&collabSourceBindingRow{
			ProjectID: v.ProjectID, SourceRef: ref, TopicID: v.ID, CreatedAt: now,
		}).Error; err != nil {
			return err
		}
		result = v
		created = true
		return nil
	})
	if txErr != nil {
		var binding collabSourceBindingRow
		if err := r.DB.Where("project_id = ? AND source_ref = ?", v.ProjectID, ref).Take(&binding).Error; err == nil {
			var existing collabTopicRow
			if err2 := r.DB.Where("id = ?", binding.TopicID).Take(&existing).Error; err2 == nil {
				return collabTopicFromRow(existing), false, 0, nil
			}
		}
		return domain.CollabTopic{}, false, 0, txErr
	}
	return result, created, conflictCount, nil
}

func collabCreateContentSHA256(v domain.CollabTopic) string {
	payload := strings.Join([]string{
		strings.TrimSpace(v.Title),
		strings.TrimSpace(v.DocMarkdown),
		strings.TrimSpace(v.RepositoryID),
		strings.TrimSpace(v.AcceptanceCriteria),
		strings.TrimSpace(v.VerifyCmd),
	}, "\x00")
	sum := sha256.Sum256([]byte(payload))
	return hex.EncodeToString(sum[:])
}

// CreateOrGetCollabTopicByRequestID atomically deduplicates topic creation per
// (tenant_id, created_by, project_id, request_id). Same content returns the existing
// topic (created=false, contentConflict=false); mismatched content returns the existing
// topic with contentConflict=true so the caller can prompt the user before proceeding.
func (r *CollabRepo) CreateOrGetCollabTopicByRequestID(tenantID, requestID string, v domain.CollabTopic) (domain.CollabTopic, bool, bool, error) {
	reqID := strings.TrimSpace(requestID)
	if reqID == "" {
		created, err := r.CreateCollabTopic(v)
		return created, err == nil, false, err
	}
	tid := strings.TrimSpace(tenantID)
	actor := strings.TrimSpace(v.CreatedBy)
	pid := strings.TrimSpace(v.ProjectID)
	contentHash := collabCreateContentSHA256(v)

	var result domain.CollabTopic
	created := false
	contentConflict := false
	txErr := r.DB.Transaction(func(tx *gorm.DB) error {
		var existingReq collabCreateRequestRow
		err := tx.Where("tenant_id = ? AND created_by = ? AND project_id = ? AND request_id = ?", tid, actor, pid, reqID).Take(&existingReq).Error
		if err == nil {
			var existingTopic collabTopicRow
			tErr := tx.Where("id = ?", existingReq.TopicID).Take(&existingTopic).Error
			if tErr == nil {
				result = collabTopicFromRow(existingTopic)
				contentConflict = existingReq.ContentSHA256 != "" && existingReq.ContentSHA256 != contentHash
				return nil
			}
			if !errors.Is(tErr, gorm.ErrRecordNotFound) {
				return tErr
			}
			_ = tx.Where("tenant_id = ? AND created_by = ? AND project_id = ? AND request_id = ?", tid, actor, pid, reqID).Delete(&collabCreateRequestRow{}).Error
		} else if !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}

		now := time.Now().UTC()
		v.CreatedAt = now
		v.UpdatedAt = now.Truncate(time.Millisecond)
		v.LastActivityAt = v.UpdatedAt
		row := collabTopicToRow(v)
		if err := tx.Create(&row).Error; err != nil {
			return err
		}
		if err := tx.Create(&collabCreateRequestRow{
			TenantID:      tid,
			CreatedBy:     actor,
			ProjectID:     pid,
			RequestID:     reqID,
			TopicID:       v.ID,
			ContentSHA256: contentHash,
			CreatedAt:     now,
		}).Error; err != nil {
			return err
		}
		result = v
		created = true
		return nil
	})
	if txErr != nil {
		var existingReq collabCreateRequestRow
		if err := r.DB.Where("tenant_id = ? AND created_by = ? AND project_id = ? AND request_id = ?", tid, actor, pid, reqID).Take(&existingReq).Error; err == nil {
			var existingTopic collabTopicRow
			if err2 := r.DB.Where("id = ?", existingReq.TopicID).Take(&existingTopic).Error; err2 == nil {
				return collabTopicFromRow(existingTopic), false, existingReq.ContentSHA256 != "" && existingReq.ContentSHA256 != contentHash, nil
			}
		}
		return domain.CollabTopic{}, false, false, txErr
	}
	return result, created, contentConflict, nil
}

func (r *CollabRepo) ListCollabSourceBindings(projectID, exactRef, prefix string) ([]domain.CollabSourceBinding, error) {
	q := r.DB.Model(&collabSourceBindingRow{})
	if strings.TrimSpace(projectID) != "" {
		q = q.Where("project_id = ?", strings.TrimSpace(projectID))
	}
	if strings.TrimSpace(exactRef) != "" {
		q = q.Where("source_ref = ?", strings.TrimSpace(exactRef))
	} else if strings.TrimSpace(prefix) != "" {
		q = q.Where("source_ref LIKE ? ESCAPE '!'", escapeLikeBang(strings.TrimSpace(prefix))+"%")
	}
	var rows []collabSourceBindingRow
	if err := q.Order("created_at ASC, topic_id ASC").Find(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]domain.CollabSourceBinding, 0, len(rows))
	for _, row := range rows {
		if strings.TrimSpace(prefix) != "" && !strings.HasPrefix(row.SourceRef, strings.TrimSpace(prefix)) {
			continue
		}
		out = append(out, domain.CollabSourceBinding{
			ProjectID: row.ProjectID, SourceRef: row.SourceRef, TopicID: row.TopicID, CreatedAt: row.CreatedAt,
		})
	}
	return out, nil
}

func (r *CollabRepo) UpsertCollabPrivateNote(n domain.CollabPrivateNote) (domain.CollabPrivateNote, error) {
	now := time.Now().UTC()
	var existing collabPrivateNoteRow
	err := r.DB.Where("request_id = ?", n.RequestID).Take(&existing).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		row := collabPrivateNoteRow{
			ID: n.ID, TopicID: n.TopicID, RequestID: n.RequestID,
			SenderUserID: n.SenderUserID, RecipientUserID: n.RecipientUserID,
			Body: n.Body, CreatedAt: now, UpdatedAt: now,
		}
		if err := r.DB.Create(&row).Error; err != nil {
			return domain.CollabPrivateNote{}, err
		}
		n.CreatedAt, n.UpdatedAt = now, now
		return n, nil
	}
	if err != nil {
		return domain.CollabPrivateNote{}, err
	}
	existing.Body = n.Body
	existing.UpdatedAt = now
	if err := r.DB.Model(&existing).UpdateColumns(map[string]any{"body": n.Body, "updated_at": now}).Error; err != nil {
		return domain.CollabPrivateNote{}, err
	}
	return domain.CollabPrivateNote{
		ID: existing.ID, TopicID: existing.TopicID, RequestID: existing.RequestID,
		SenderUserID: existing.SenderUserID, RecipientUserID: existing.RecipientUserID,
		Body: existing.Body, CreatedAt: existing.CreatedAt, UpdatedAt: existing.UpdatedAt,
	}, nil
}

func (r *CollabRepo) GetCollabPrivateNoteByRequestID(requestID string) (domain.CollabPrivateNote, bool, error) {
	if strings.TrimSpace(requestID) == "" {
		return domain.CollabPrivateNote{}, false, nil
	}
	var row collabPrivateNoteRow
	err := r.DB.Where("request_id = ?", strings.TrimSpace(requestID)).Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return domain.CollabPrivateNote{}, false, nil
	}
	if err != nil {
		return domain.CollabPrivateNote{}, false, err
	}
	return domain.CollabPrivateNote{
		ID: row.ID, TopicID: row.TopicID, RequestID: row.RequestID,
		SenderUserID: row.SenderUserID, RecipientUserID: row.RecipientUserID,
		Body: row.Body, CreatedAt: row.CreatedAt, UpdatedAt: row.UpdatedAt,
	}, true, nil
}
