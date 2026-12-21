package repo

import (
	"agentflow/internal/domain"
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"log"
	"strings"
	"time"
)

func RunAssistantSessionID(runID string) string {
	sum := sha256.Sum256([]byte(runID))
	return fmt.Sprintf("sop-%x", sum[:20])
}
func (r *AssistantRepo) SharedAssistantSession(id string) (domain.AssistantSession, bool) {
	var row assistantSessionRow
	if r.DB.Where("id = ?", id).Take(&row).Error != nil {
		return domain.AssistantSession{}, false
	}
	item := decodeAssistantSession(row)
	return item, validSharedAssistantSession(item)
}

// AssistantSessionByShareToken resolves a read-only shared conversation by its
// opaque share token. Returns false when token is empty or no session matches.
func (r *AssistantRepo) AssistantSessionByShareToken(token string) (domain.AssistantSession, bool) {
	token = strings.TrimSpace(token)
	if token == "" {
		return domain.AssistantSession{}, false
	}
	var row assistantSessionRow
	if err := r.DB.Where(r.sqlJSONText("$.shareToken")+" = ?", "$.shareToken", token).Take(&row).Error; err != nil {
		return domain.AssistantSession{}, false
	}
	item := decodeAssistantSession(row)
	if strings.TrimSpace(item.ShareToken) != token {
		return domain.AssistantSession{}, false
	}
	return item, true
}

// ListIssueGroupSessionIDsByIssues batch-loads bound issue discussion group IDs
// from issue_group_bindings keyed by issueID.
func (r *AssistantRepo) ListIssueGroupSessionIDsByIssues(issueIDs []string) map[string]string {
	out := make(map[string]string)
	clean := make([]string, 0, len(issueIDs))
	seen := make(map[string]bool, len(issueIDs))
	for _, id := range issueIDs {
		id = strings.TrimSpace(id)
		if id != "" && !seen[id] {
			seen[id] = true
			clean = append(clean, id)
		}
	}
	if len(clean) == 0 {
		return out
	}
	var bindings []issueGroupBindingRow
	if err := r.DB.Where("issue_id IN ?", clean).Order("created_at ASC").Find(&bindings).Error; err != nil {
		return out
	}
	for _, b := range bindings {
		if _, exists := out[b.IssueID]; !exists && strings.TrimSpace(b.SessionID) != "" {
			out[b.IssueID] = b.SessionID
		}
	}
	return out
}

// FindIssueGroupSession looks up an existing group conversation bound to issueID.
func (r *AssistantRepo) FindIssueGroupSession(projectID, issueID string) (domain.AssistantSession, bool) {
	projectID = strings.TrimSpace(projectID)
	issueID = strings.TrimSpace(issueID)
	if projectID == "" || issueID == "" {
		return domain.AssistantSession{}, false
	}
	var binding issueGroupBindingRow
	if err := r.DB.Where("project_id = ? AND issue_id = ?", projectID, issueID).Take(&binding).Error; err == nil && strings.TrimSpace(binding.SessionID) != "" {
		var row assistantSessionRow
		if r.DB.Where("id = ?", binding.SessionID).Take(&row).Error == nil {
			item := decodeAssistantSession(row)
			if item.IssueID == issueID && item.GroupMode {
				return item, true
			}
		}
	}
	var rows []assistantSessionRow
	if err := r.DB.Where("project_id = ?", projectID).Order("created_at ASC, id ASC").Find(&rows).Error; err != nil {
		return domain.AssistantSession{}, false
	}
	for _, row := range rows {
		item := decodeAssistantSession(row)
		if item.IssueID == issueID && item.GroupMode {
			return item, true
		}
	}
	return domain.AssistantSession{}, false
}

// EnsureIssueGroupSession atomically finds or creates a single group conversation
// bound to (projectID, issueID) using issue_group_bindings so concurrent callers
// always converge to the exact same group session without creating duplicates.
func (r *AssistantRepo) EnsureIssueGroupSession(projectID, issueID string, build func() domain.AssistantSession) (domain.AssistantSession, bool, error) {
	projectID = strings.TrimSpace(projectID)
	issueID = strings.TrimSpace(issueID)
	if projectID == "" || issueID == "" {
		return domain.AssistantSession{}, false, fmt.Errorf("projectId and issueId are required")
	}
	var result domain.AssistantSession
	created := false
	txErr := r.DB.Transaction(func(tx *gorm.DB) error {
		var binding issueGroupBindingRow
		if err := tx.Where("project_id = ? AND issue_id = ?", projectID, issueID).Take(&binding).Error; err == nil && strings.TrimSpace(binding.SessionID) != "" {
			var row assistantSessionRow
			if err2 := tx.Where("id = ?", binding.SessionID).Take(&row).Error; err2 == nil {
				item := decodeAssistantSession(row)
				if item.IssueID == issueID && item.GroupMode {
					result = item
					return nil
				}
			}
			_ = tx.Where("project_id = ? AND issue_id = ?", projectID, issueID).Delete(&issueGroupBindingRow{}).Error
		}
		var rows []assistantSessionRow
		if err := tx.Where("project_id = ?", projectID).Order("created_at ASC, id ASC").Find(&rows).Error; err != nil {
			return err
		}
		for _, row := range rows {
			item := decodeAssistantSession(row)
			if item.IssueID == issueID && item.GroupMode {
				_ = tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&issueGroupBindingRow{
					ProjectID: projectID, IssueID: issueID, SessionID: item.ID, CreatedAt: time.Now().UTC(),
				}).Error
				result = item
				return nil
			}
		}
		sess := build()
		sess.ProjectID = projectID
		sess.IssueID = issueID
		sess.GroupMode = true
		now := time.Now().UTC()
		if sess.CreatedAt.IsZero() {
			sess.CreatedAt = now
		}
		if sess.UpdatedAt.IsZero() {
			sess.UpdatedAt = now
		}
		sRow := assistantSessionRow{
			ID:        sess.ID,
			UserID:    sess.UserID,
			ProjectID: sess.ProjectID,
			Title:     sess.Title,
			Source:    sess.Source,
			TaskID:    sess.TaskID,
			Payload:   mustJSON(sess),
			Created:   &sess.CreatedAt,
			Updated:   &sess.UpdatedAt,
		}
		if err := tx.Create(&sRow).Error; err != nil {
			return err
		}
		if err := tx.Create(&issueGroupBindingRow{
			ProjectID: projectID,
			IssueID:   issueID,
			SessionID: sess.ID,
			CreatedAt: now,
		}).Error; err != nil {
			return err
		}
		result = sess
		created = true
		return nil
	})
	if txErr != nil {
		if existing, ok := r.FindIssueGroupSession(projectID, issueID); ok {
			return existing, false, nil
		}
		return domain.AssistantSession{}, false, txErr
	}
	return result, created, nil
}
func (r *AssistantRepo) EnsureRunAssistantSession(runID, projectID, title string, userID int64, execution ...domain.AssistantExecutionTarget) (domain.AssistantSession, error) {
	id := RunAssistantSessionID(runID)
	if item, ok := r.SharedAssistantSession(id); ok {
		return item, nil
	}
	now := time.Now().UTC()
	item := domain.AssistantSession{ID: id, RunID: runID, ProjectID: projectID, Title: title, UserID: userID, Shared: true, Source: domain.AssistantSourceSOP, CreatedAt: now, UpdatedAt: now}
	// Existing task discussions become the initial shared transcript, preserving authors.
	var rows []assistantSessionRow
	if err := r.DB.Where("project_id = ?", projectID).Where(r.sqlJSONText("$.runId")+" = ?", "$.runId", runID).Order("created_at ASC").Find(&rows).Error; err != nil {
		return item, err
	}
	for _, row := range rows {
		old := decodeAssistantSession(row)
		if old.RunID != runID || old.Shared {
			continue
		}
		for _, message := range old.Messages {
			if message.Role == "user" && message.AuthorID == 0 {
				message.AuthorID = old.UserID
				message.AuthorName = fmt.Sprintf("用户 %d", old.UserID)
				if u, ok := r.users.User(old.UserID); ok {
					message.AuthorName = u.LoginName
				}
			}
			item.Messages = append(item.Messages, message)
		}
	}
	// Legacy transcripts keep the cloud binding. Only a newly opened run
	// conversation inherits the already frozen execution target of its run.
	if len(rows) == 0 && len(execution) > 0 {
		target := execution[0]
		item.ExecutionTarget = &target
	}
	deriveAssistantParticipants(&item, item.Messages)
	row := assistantSessionRow{ID: id, UserID: userID, ProjectID: projectID, Title: title, Source: item.Source, TaskID: item.TaskID, Payload: mustJSON(item), Created: &now, Updated: &now}
	if err := r.DB.Clauses(clause.OnConflict{DoNothing: true}).Create(&row).Error; err != nil {
		return item, err
	}
	saved, ok := r.SharedAssistantSession(id)
	if !ok {
		return item, fmt.Errorf("shared session unavailable")
	}
	return saved, nil
}
func (r *AssistantRepo) ListSharedAssistantSessions() []domain.AssistantSession {
	rows, err := r.findAssistantSessionSummaries("id LIKE ?", "sop-%")
	if err != nil {
		log.Printf("shared assistant session list failed: %v", err)
		return nil
	}
	out := []domain.AssistantSession{}
	for _, row := range rows {
		item := decodeAssistantSession(row)
		if validSharedAssistantSession(item) {
			item.Messages = nil
			out = append(out, item)
		}
	}
	return out
}

// ListCrossUserAssistantSessions returns, in one query, SOP shared sessions
// and project-shared conversations created by other users. The HTTP layer
// filters both by project membership.
func (r *AssistantRepo) ListCrossUserAssistantSessions(excludeUserID int64) (shared, project []domain.AssistantSession) {
	rows, err := r.findAssistantSessionSummaries("id LIKE ? OR (user_id <> ? AND project_id <> ?)", "sop-%", excludeUserID, "")
	if err != nil {
		log.Printf("cross-user assistant session list failed: %v", err)
		return nil, nil
	}
	shared, project = []domain.AssistantSession{}, []domain.AssistantSession{}
	for _, row := range rows {
		item := decodeAssistantSession(row)
		item.Messages = nil
		if strings.HasPrefix(item.ID, "sop-") {
			if validSharedAssistantSession(item) {
				shared = append(shared, item)
			}
		} else if item.UserID != excludeUserID && ProjectSharedAssistantSession(item) {
			project = append(project, item)
		}
	}
	return shared, project
}

func (r *AssistantRepo) PutSharedAssistantReceipt(userID int64, next domain.AssistantSession, expected domain.AssistantSession) error {
	return r.DB.Transaction(func(tx *gorm.DB) error {
		var row assistantSessionRow
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id = ? AND user_id = ?", next.ID, userID).Take(&row).Error; err != nil {
			return err
		}
		old := decodeAssistantSession(row)
		a, _ := json.Marshal(old.Messages)
		b, _ := json.Marshal(expected.Messages)
		if !(old.Shared || ProjectSharedAssistantSession(old)) || !old.UpdatedAt.Equal(expected.UpdatedAt) || !bytes.Equal(a, b) {
			return fmt.Errorf("共享会话已更新，请重新打开")
		}
		var active int64
		if err := tx.Model(&assistantGenerationRow{}).Where("session_id = ? AND status = ?", next.ID, "running").Count(&active).Error; err != nil {
			return err
		}
		if active > 0 {
			return fmt.Errorf("生成期间不能改写会话")
		}
		scoped := *r
		base := *r.deps
		base.DB = tx
		scoped.deps = &base
		next.UpdatedAt = time.Time{}
		return scoped.putAssistantSession(userID, next)
	})
}

func validSharedAssistantSession(s domain.AssistantSession) bool {
	root := RunAssistantSessionID(s.RunID)
	return s.Shared && s.RunID != "" && (s.ID == root || (s.ParentSessionID != "" && s.RootSessionID == root && strings.HasPrefix(s.ID, "sop-branch-")))
}

// ProjectSharedAssistantSession reports whether an ordinary conversation is
// shared with its project's members. SOP run sessions keep their own rules;
// legacy per-user run discussions stay private. A SOP designer conversation
// stays private to its author too: it edits one person's unsaved canvas and
// is not a project discussion.
func ProjectSharedAssistantSession(s domain.AssistantSession) bool {
	return !s.Shared && s.RunID == "" && strings.TrimSpace(s.ProjectID) != "" && !strings.HasPrefix(s.ID, "sop-") && s.Source != domain.AssistantSourceSOPDesigner
}

const assistantSessionMetadataColumns = "id, user_id, project_id, title, model, source, task_id, created_at, updated_at, JSON_REMOVE(payload, '$.messages') AS payload"

// ProjectAssistantSession returns the metadata of a project-shared
// conversation regardless of who created it. Callers must authorize the
// project before exposing or writing the conversation.
func (r *AssistantRepo) ProjectAssistantSession(id string) (domain.AssistantSession, bool) {
	id = assistantRecordID(id)
	if id == "" || strings.HasPrefix(id, "sop-") {
		return domain.AssistantSession{}, false
	}
	var row assistantSessionRow
	if r.DB.Table("assistant_sessions").Select(assistantSessionMetadataColumns).Where("id = ?", id).Take(&row).Error != nil {
		return domain.AssistantSession{}, false
	}
	item := decodeAssistantSession(row)
	return item, ProjectSharedAssistantSession(item)
}

// Freeze the source under its generation lock; a branch never overwrites it.
func (r *AssistantRepo) CreateAssistantSessionBranch(source domain.AssistantSession, branch domain.AssistantSession) error {
	return r.DB.Transaction(func(tx *gorm.DB) error {
		var row assistantSessionRow
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id = ? AND user_id = ?", source.ID, source.UserID).Take(&row).Error; err != nil {
			return err
		}
		old := decodeAssistantSession(row)
		if !old.UpdatedAt.Equal(source.UpdatedAt) {
			return fmt.Errorf("原会话已更新，请重新打开后编辑")
		}
		var active int64
		if err := tx.Model(&assistantGenerationRow{}).Where("session_id = ? AND status = ?", source.ID, "running").Count(&active).Error; err != nil {
			return err
		}
		if active > 0 {
			return fmt.Errorf("请先停止原会话的生成，再创建分支")
		}
		scoped := *r
		base := *r.deps
		base.DB = tx
		scoped.deps = &base
		target := old.Execution()
		branch.ExecutionTarget = &target
		return scoped.putAssistantSession(branch.UserID, branch)
	})
}

// ReplaceAssistantTurn edits a turn under the same lock as generation startup.
// Shared conversations keep their ID and owner; author attribution is per turn.
func (r *AssistantRepo) ReplaceAssistantTurn(source domain.AssistantSession, index int, edited domain.AssistantMessage, target ...domain.AssistantSession) error {
	return r.DB.Transaction(func(tx *gorm.DB) error {
		var row assistantSessionRow
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id = ? AND user_id = ?", source.ID, source.UserID).Take(&row).Error; err != nil {
			return err
		}
		old := decodeAssistantSession(row)
		if !old.UpdatedAt.Equal(source.UpdatedAt) {
			return fmt.Errorf("会话已更新，请重新打开后编辑")
		}
		if index < 0 || index >= len(old.Messages) || old.Messages[index].Role != "user" {
			return fmt.Errorf("请选择用户消息")
		}
		var active int64
		if err := tx.Model(&assistantGenerationRow{}).Where("session_id = ? AND status = ?", source.ID, "running").Count(&active).Error; err != nil {
			return err
		}
		if active > 0 {
			return fmt.Errorf("请先停止生成再编辑消息")
		}
		if old.ParentSessionID != "" && old.Executor == "" {
			old.Executor = source.Executor
		}
		prefix := append([]domain.AssistantMessage(nil), old.Messages[:index]...)
		if len(target) > 0 {
			if !source.Shared || source.RunID != target[0].RunID || source.RootSessionID != target[0].ID {
				return fmt.Errorf("无权覆盖主会话")
			}
			var main assistantSessionRow
			if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id = ? AND user_id = ?", target[0].ID, target[0].UserID).Take(&main).Error; err != nil {
				return err
			}
			old = decodeAssistantSession(main)
			if !old.UpdatedAt.Equal(target[0].UpdatedAt) {
				return fmt.Errorf("主会话已更新，请重新打开")
			}
			if err := tx.Model(&assistantGenerationRow{}).Where("session_id = ? AND status = ?", old.ID, "running").Count(&active).Error; err != nil {
				return err
			}
			if active > 0 {
				return fmt.Errorf("请先停止主会话生成")
			}
		}
		old.Messages = append(prefix, edited)
		old.UpdatedAt = time.Time{}
		scoped := *r
		base := *r.deps
		base.DB = tx
		scoped.deps = &base
		if err := scoped.putAssistantSession(old.UserID, old); err != nil {
			return err
		}
		saved, ok := scoped.AssistantSession(old.UserID, old.ID)
		if !ok {
			return fmt.Errorf("无法读取更新后的会话")
		}
		saved.HistoryRevision++
		return tx.Model(&assistantSessionRow{}).Where("id = ? AND user_id = ?", saved.ID, saved.UserID).Update("payload", mustJSON(saved)).Error
	})
}
