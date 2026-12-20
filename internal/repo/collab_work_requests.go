package repo

import (
	"agentflow/internal/domain"
	"errors"
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// CollabWorkRequestRecord stores the idempotency ledger entry for POST /api/collab/work-requests.
type CollabWorkRequestRecord struct {
	TenantID          string
	CreatedByUserID   int64
	ProjectID         string
	RequestID         string
	IssueID           string
	TopicID           string
	TakeoverRequestID string
	ContentSHA256     string
	CreatedAt         time.Time
}

// WithStoreTransaction runs fn inside a single database transaction backed by a
// transaction-scoped *Store so multi-entity writes (issue + topic + bindings +
// entries) commit or roll back atomically.
func WithStoreTransaction(s *Store, fn func(*Store) error) error {
	return s.DB.Transaction(func(tx *gorm.DB) error {
		return fn(newStore(tx))
	})
}

// FindCollabWorkRequest looks up an existing work-request idempotency record.
func (r *CollabRepo) FindCollabWorkRequest(tenantID string, createdByUserID int64, projectID, requestID string) (CollabWorkRequestRecord, bool, error) {
	reqID := strings.TrimSpace(requestID)
	if reqID == "" {
		return CollabWorkRequestRecord{}, false, nil
	}
	var row collabWorkRequestRow
	err := r.DB.Where(
		"tenant_id = ? AND created_by_user_id = ? AND project_id = ? AND request_id = ?",
		strings.TrimSpace(tenantID), createdByUserID, strings.TrimSpace(projectID), reqID,
	).Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return CollabWorkRequestRecord{}, false, nil
	}
	if err != nil {
		return CollabWorkRequestRecord{}, false, err
	}
	return CollabWorkRequestRecord{
		TenantID:          row.TenantID,
		CreatedByUserID:   row.CreatedByUserID,
		ProjectID:         row.ProjectID,
		RequestID:         row.RequestID,
		IssueID:           row.IssueID,
		TopicID:           row.TopicID,
		TakeoverRequestID: row.TakeoverRequestID,
		ContentSHA256:     row.ContentSHA256,
		CreatedAt:         row.CreatedAt,
	}, true, nil
}

// CreateCollabWorkRequestRecord records an idempotent work-request ledger row.
func (r *CollabRepo) CreateCollabWorkRequestRecord(rec CollabWorkRequestRecord) error {
	now := rec.CreatedAt
	if now.IsZero() {
		now = time.Now().UTC()
	}
	row := collabWorkRequestRow{
		TenantID:          strings.TrimSpace(rec.TenantID),
		CreatedByUserID:   rec.CreatedByUserID,
		ProjectID:         strings.TrimSpace(rec.ProjectID),
		RequestID:         strings.TrimSpace(rec.RequestID),
		IssueID:           strings.TrimSpace(rec.IssueID),
		TopicID:           strings.TrimSpace(rec.TopicID),
		TakeoverRequestID: strings.TrimSpace(rec.TakeoverRequestID),
		ContentSHA256:     strings.TrimSpace(rec.ContentSHA256),
		CreatedAt:         now,
	}
	return r.DB.Create(&row).Error
}

// GetCollabTopicByIssueBinding looks up the authoritative primary topic bound
// to a non-empty (tenantID, projectID, issueID), falling back to a single
// unambiguous legacy linked_issue_id topic only when no explicit binding row exists.
func (r *CollabRepo) GetCollabTopicByIssueBinding(tenantID, projectID, issueID string) (domain.CollabTopic, bool, error) {
	tid := strings.TrimSpace(tenantID)
	pid := strings.TrimSpace(projectID)
	iid := strings.TrimSpace(issueID)
	if pid == "" || iid == "" {
		return domain.CollabTopic{}, false, nil
	}
	var binding collabIssueBindingRow
	err := r.DB.Where("tenant_id = ? AND project_id = ? AND issue_id = ?", tid, pid, iid).Take(&binding).Error
	if err == nil {
		return r.GetCollabTopic(binding.TopicID)
	}
	if !errors.Is(err, gorm.ErrRecordNotFound) {
		return domain.CollabTopic{}, false, err
	}
	var rows []collabTopicRow
	if err := r.DB.Where("project_id = ? AND linked_issue_id = ?", pid, iid).Order("created_at ASC, id ASC").Find(&rows).Error; err != nil {
		return domain.CollabTopic{}, false, err
	}
	if len(rows) == 0 {
		return domain.CollabTopic{}, false, nil
	}
	return collabTopicFromRow(rows[0]), true, nil
}

// BindCollabIssueTopic atomically inserts a unique non-empty
// (tenantID, projectID, issueID) -> topicID mapping. If already bound, returns
// the existing topicID with boundExisting=true.
func (r *CollabRepo) BindCollabIssueTopic(tenantID, projectID, issueID, topicID string) (string, bool, error) {
	tid := strings.TrimSpace(tenantID)
	pid := strings.TrimSpace(projectID)
	iid := strings.TrimSpace(issueID)
	topID := strings.TrimSpace(topicID)
	if pid == "" || iid == "" || topID == "" {
		return "", false, nil
	}
	row := collabIssueBindingRow{
		TenantID:  tid,
		ProjectID: pid,
		IssueID:   iid,
		TopicID:   topID,
		CreatedAt: time.Now().UTC(),
	}
	res := r.DB.Clauses(clause.OnConflict{DoNothing: true}).Create(&row)
	if res.Error != nil {
		return "", false, res.Error
	}
	if res.RowsAffected > 0 {
		return topID, false, nil
	}
	var existing collabIssueBindingRow
	if err := r.DB.Where("tenant_id = ? AND project_id = ? AND issue_id = ?", tid, pid, iid).Take(&existing).Error; err != nil {
		return "", false, err
	}
	return existing.TopicID, true, nil
}

// CreateOrGetCollabTopicByLinkedIssue atomically creates or returns the primary
// topic mapped to a non-empty (tenantID, projectID, linkedIssueID). Empty
// linkedIssueID bypasses the unique mapping so standalone topics coexist freely.
func (r *CollabRepo) CreateOrGetCollabTopicByLinkedIssue(tenantID string, v domain.CollabTopic) (domain.CollabTopic, bool, error) {
	iid := strings.TrimSpace(v.LinkedIssueID)
	pid := strings.TrimSpace(v.ProjectID)
	tid := strings.TrimSpace(tenantID)
	if iid == "" || pid == "" {
		created, err := r.CreateCollabTopic(v)
		return created, err == nil, err
	}
	var result domain.CollabTopic
	created := false
	txErr := r.DB.Transaction(func(tx *gorm.DB) error {
		txRepo := &CollabRepo{deps: &deps{DB: tx}}
		var binding collabIssueBindingRow
		bErr := tx.Where("tenant_id = ? AND project_id = ? AND issue_id = ?", tid, pid, iid).Take(&binding).Error
		if bErr == nil {
			if existing, ok, tErr := txRepo.GetCollabTopic(binding.TopicID); tErr != nil {
				return tErr
			} else if ok {
				result = existing
				return nil
			}
			_ = tx.Where("tenant_id = ? AND project_id = ? AND issue_id = ?", tid, pid, iid).Delete(&collabIssueBindingRow{}).Error
		} else if !errors.Is(bErr, gorm.ErrRecordNotFound) {
			return bErr
		}
		// Check for any existing topic already linked to this exact issue in the same project.
		var existingRows []collabTopicRow
		if err := tx.Where("project_id = ? AND linked_issue_id = ?", pid, iid).Order("created_at ASC, id ASC").Find(&existingRows).Error; err != nil {
			return err
		}
		if len(existingRows) > 0 {
			winner := existingRows[0]
			_ = tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&collabIssueBindingRow{
				TenantID: tid, ProjectID: pid, IssueID: iid, TopicID: winner.ID, CreatedAt: time.Now().UTC(),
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
		if err := tx.Create(&collabIssueBindingRow{
			TenantID: tid, ProjectID: pid, IssueID: iid, TopicID: v.ID, CreatedAt: now,
		}).Error; err != nil {
			return err
		}
		result = v
		created = true
		return nil
	})
	if txErr != nil {
		// Concurrent unique constraint winner fallback: read back the winning primary topic.
		var binding collabIssueBindingRow
		if err := r.DB.Where("tenant_id = ? AND project_id = ? AND issue_id = ?", tid, pid, iid).Take(&binding).Error; err == nil {
			if existing, ok, err2 := r.GetCollabTopic(binding.TopicID); err2 == nil && ok {
				return existing, false, nil
			}
		}
		return domain.CollabTopic{}, false, txErr
	}
	return result, created, nil
}

// ListCollabTopicsByLinkedIssues batch-loads primary topics for the given issue IDs.
// Authoritative collab_issue_bindings win; otherwise only exact linked_issue_id rows
// matching the issue's own project are returned (never guessing by title or prefix).
func (r *CollabRepo) ListCollabTopicsByLinkedIssues(issueIDs []string) (map[string]domain.CollabTopic, error) {
	out := make(map[string]domain.CollabTopic)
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
		return out, nil
	}
	var bindings []collabIssueBindingRow
	if err := r.DB.Where("issue_id IN ?", clean).Order("created_at ASC, topic_id ASC").Find(&bindings).Error; err != nil {
		return nil, err
	}
	topicIDSet := map[string]bool{}
	issueToTopicID := map[string]string{}
	for _, b := range bindings {
		if _, exists := issueToTopicID[b.IssueID]; !exists && strings.TrimSpace(b.TopicID) != "" {
			issueToTopicID[b.IssueID] = b.TopicID
			topicIDSet[b.TopicID] = true
		}
	}
	var rows []collabTopicRow
	q := r.DB.Model(&collabTopicRow{})
	if len(topicIDSet) > 0 {
		tids := make([]string, 0, len(topicIDSet))
		for id := range topicIDSet {
			tids = append(tids, id)
		}
		q = q.Where("linked_issue_id IN ? OR id IN ?", clean, tids)
	} else {
		q = q.Where("linked_issue_id IN ?", clean)
	}
	if err := q.Order("created_at ASC, id ASC").Find(&rows).Error; err != nil {
		return nil, err
	}
	byID := make(map[string]domain.CollabTopic, len(rows))
	for _, row := range rows {
		t := collabTopicFromRow(row)
		byID[t.ID] = t
	}
	for iid, tid := range issueToTopicID {
		if t, ok := byID[tid]; ok {
			out[iid] = t
		}
	}
	// Fallback to exact linked_issue_id only when unambiguous (do not guess across duplicates unless bound).
	byLinked := map[string][]domain.CollabTopic{}
	for _, row := range rows {
		t := byID[row.ID]
		if t.LinkedIssueID != "" {
			byLinked[t.LinkedIssueID] = append(byLinked[t.LinkedIssueID], t)
		}
	}
	for _, iid := range clean {
		if _, already := out[iid]; already {
			continue
		}
		if list := byLinked[iid]; len(list) == 1 {
			out[iid] = list[0]
		}
	}
	return out, nil
}
