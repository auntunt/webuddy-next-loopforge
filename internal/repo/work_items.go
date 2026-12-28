package repo

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"agentflow/internal/domain"

	"gorm.io/gorm"
)

var (
	ErrWorkItemNotFound      = errors.New("work item not found")
	ErrCandidateNotFound     = errors.New("candidate not found")
	ErrEntryNotFound         = errors.New("entry not found")
	ErrChallengeNotFound     = errors.New("confirm challenge not found")
	ErrChallengeReplayed     = errors.New("confirm challenge already consumed")
	ErrChallengeExpired      = errors.New("confirm challenge expired")
	ErrChallengeActorInvalid = errors.New("confirm challenge actor mismatch")
	ErrABAStateChanged       = errors.New("aba state changed before confirmation")
)

type WorkItemsRepo struct {
	*deps
	projects *ProjectsRepo
}

type WorkItemListFilter struct {
	ProjectID      string
	ParentID       *string
	Status         string
	View           string // focus | backlog | all
	AssigneeUserID int64
	Query          string
}

func newWorkItemUUID(prefix string) string {
	var buf [12]byte
	_, _ = rand.Read(buf[:])
	return prefix + hex.EncodeToString(buf[:])
}

func workItemFromRow(row workItemRow) domain.WorkItem {
	var wi domain.WorkItem
	if len(row.Payload) > 0 {
		_ = json.Unmarshal(row.Payload, &wi)
	}
	wi.ID = row.ID
	wi.ProjectID = row.ProjectID
	wi.RepositoryID = row.RepositoryID
	wi.ParentID = row.ParentID
	wi.Key = row.Key
	wi.Status = domain.WorkItemStatus(row.Status)
	wi.DeliveryStage = row.DeliveryStage
	wi.Kind = row.Kind
	wi.Priority = row.Priority
	wi.AssigneeUserID = row.AssigneeUserID
	wi.ReviewerUserID = row.ReviewerUserID
	wi.SignerUserID = row.SignerUserID
	if row.ContextVersion > 0 {
		wi.ContextVersion = row.ContextVersion
	} else if wi.ContextVersion <= 0 {
		wi.ContextVersion = 1
	}
	wi.DecisionRevision = row.DecisionRevision
	if row.ActiveRound > 0 {
		wi.ActiveRound = row.ActiveRound
	} else if wi.ActiveRound <= 0 {
		wi.ActiveRound = 1
	}
	wi.ActiveRunID = row.ActiveRunID
	wi.CurrentCandidateID = row.CurrentCandidateID
	if row.Created != nil {
		wi.CreatedAt = row.Created.UTC()
	}
	if row.Updated != nil {
		wi.UpdatedAt = row.Updated.UTC()
	}
	return wi
}

func workItemToRow(wi domain.WorkItem) workItemRow {
	wi.ViewState = nil // The JSON payload must not persist a derived view.
	if wi.ContextVersion <= 0 {
		wi.ContextVersion = 1
	}
	if wi.ActiveRound <= 0 {
		wi.ActiveRound = 1
	}
	if wi.Status == "" {
		wi.Status = domain.WorkItemStatusOpen
	}
	if wi.DeliveryStage == "" {
		wi.DeliveryStage = domain.DeliveryStageNotStarted
	}
	if wi.Kind == "" {
		wi.Kind = domain.WorkItemKindFeature
	}
	if wi.Priority == "" {
		wi.Priority = domain.WorkItemPriorityMedium
	}
	now := time.Now().UTC()
	if wi.CreatedAt.IsZero() {
		wi.CreatedAt = now
	}
	if wi.UpdatedAt.IsZero() {
		wi.UpdatedAt = wi.CreatedAt
	}
	c := wi.CreatedAt.UTC()
	u := wi.UpdatedAt.UTC()
	return workItemRow{
		ID:                 wi.ID,
		ProjectID:          wi.ProjectID,
		RepositoryID:       wi.RepositoryID,
		ParentID:           wi.ParentID,
		Key:                wi.Key,
		Status:             string(wi.Status),
		DeliveryStage:      wi.DeliveryStage,
		Kind:               wi.Kind,
		Priority:           wi.Priority,
		AssigneeUserID:     wi.AssigneeUserID,
		ReviewerUserID:     wi.ReviewerUserID,
		SignerUserID:       wi.SignerUserID,
		ContextVersion:     wi.ContextVersion,
		DecisionRevision:   wi.DecisionRevision,
		ActiveRound:        wi.ActiveRound,
		ActiveRunID:        wi.ActiveRunID,
		CurrentCandidateID: wi.CurrentCandidateID,
		Payload:            mustJSON(wi),
		Created:            &c,
		Updated:            &u,
	}
}

func candidateFromRow(row workItemCandidateRow) domain.Candidate {
	var c domain.Candidate
	if len(row.Payload) > 0 {
		_ = json.Unmarshal(row.Payload, &c)
	}
	c.ID = row.ID
	c.WorkItemID = row.WorkItemID
	c.VersionLabel = row.VersionLabel
	c.Round = row.Round
	if row.RunID != nil {
		c.RunID = *row.RunID
	}
	c.CommitSHA = row.CommitSHA
	c.TreeSHA = row.TreeSHA
	c.ArtifactsDigest = row.ArtifactsDigest
	c.WriterID = row.WriterID
	c.WriterKind = row.WriterKind
	c.VerificationStatus = row.VerificationStatus
	c.SupersededByID = row.SupersededByID
	if row.Created != nil {
		c.CreatedAt = row.Created.UTC()
	}
	return c
}

func candidateToRow(c domain.Candidate) workItemCandidateRow {
	now := time.Now().UTC()
	if c.CreatedAt.IsZero() {
		c.CreatedAt = now
	}
	cr := c.CreatedAt.UTC()
	var runPtr *string
	if strings.TrimSpace(c.RunID) != "" {
		s := strings.TrimSpace(c.RunID)
		runPtr = &s
	}
	return workItemCandidateRow{
		ID:                 c.ID,
		WorkItemID:         c.WorkItemID,
		VersionLabel:       c.VersionLabel,
		Round:              c.Round,
		RunID:              runPtr,
		CommitSHA:          c.CommitSHA,
		TreeSHA:            c.TreeSHA,
		ArtifactsDigest:    c.ArtifactsDigest,
		WriterID:           c.WriterID,
		WriterKind:         c.WriterKind,
		VerificationStatus: c.VerificationStatus,
		SupersededByID:     c.SupersededByID,
		Payload:            mustJSON(c),
		Created:            &cr,
	}
}

func workItemEntryFromRow(row workItemEntryRow) domain.WorkItemEntry {
	out := domain.WorkItemEntry{
		ID:            row.ID,
		WorkItemID:    row.WorkItemID,
		CandidateID:   row.CandidateID,
		ParentEntryID: row.ParentEntryID,
		Kind:          row.Kind,
		Stance:        row.Stance,
		AuthorUserID:  row.AuthorUserID,
		AuthorName:    row.AuthorName,
		MetaJSON:      row.MetaJSON,
		BodyMarkdown:  row.BodyMarkdown,
	}
	if row.Created != nil {
		out.CreatedAt = row.Created.UTC()
	}
	if row.Updated != nil {
		out.UpdatedAt = row.Updated.UTC()
	}
	return out
}

func workItemReviewFromRow(row workItemReviewRow) domain.WorkItemReview {
	var r domain.WorkItemReview
	if len(row.Payload) > 0 {
		_ = json.Unmarshal(row.Payload, &r)
	}
	r.ID = row.ID
	r.WorkItemID = row.WorkItemID
	r.CandidateID = row.CandidateID
	r.TreeSHA = row.TreeSHA
	r.RequestID = row.RequestID
	r.ReviewKind = row.ReviewKind
	r.Decision = row.Decision
	r.ReviewerUserID = row.ReviewerUserID
	r.ReviewerID = row.ReviewerID
	r.WriterID = row.WriterID
	r.ContextVersion = row.ContextVersion
	r.DecisionRevision = row.DecisionRevision
	r.ArtifactsDigest = row.ArtifactsDigest
	r.ChallengeNonce = row.ChallengeNonce
	r.Valid = row.Valid
	r.InvalidReason = row.InvalidReason
	if row.Created != nil {
		r.CreatedAt = row.Created.UTC()
	}
	return r
}

func workItemSignoffFromRow(row workItemSignoffRow) domain.WorkItemSignoff {
	var s domain.WorkItemSignoff
	if len(row.Payload) > 0 {
		_ = json.Unmarshal(row.Payload, &s)
	}
	s.ID = row.ID
	s.WorkItemID = row.WorkItemID
	s.CandidateID = row.CandidateID
	s.TreeSHA = row.TreeSHA
	s.RequestID = row.RequestID
	s.Stage = row.Stage
	s.Env = row.Env
	s.SignerUserID = row.SignerUserID
	s.ChallengeNonce = row.ChallengeNonce
	s.Note = row.Note
	if row.Created != nil {
		s.CreatedAt = row.Created.UTC()
	}
	return s
}

func candidateEvidenceFromRow(row workItemCandidateEvidenceRow) domain.CandidateEvidence {
	var ev domain.CandidateEvidence
	if len(row.Payload) > 0 {
		_ = json.Unmarshal(row.Payload, &ev)
	}
	ev.ID = row.ID
	ev.WorkItemID = row.WorkItemID
	ev.CandidateID = row.CandidateID
	ev.TreeSHA = row.TreeSHA
	ev.Kind = row.Kind
	if row.Created != nil {
		ev.CreatedAt = row.Created.UTC()
	}
	if row.Updated != nil {
		ev.UpdatedAt = row.Updated.UTC()
	}
	return ev
}

func (r *WorkItemsRepo) FindSmartEntryRequest(projectID string, userID int64, requestID string) (string, string, bool, error) {
	reqID := strings.TrimSpace(requestID)
	if reqID == "" {
		return "", "", false, nil
	}
	var row workItemSmartEntryRequestRow
	err := r.DB.Where("project_id = ? AND created_by_user_id = ? AND request_id = ?", strings.TrimSpace(projectID), userID, reqID).Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return "", "", false, nil
	}
	if err != nil {
		return "", "", false, err
	}
	return row.WorkItemID, row.ContentSHA256, true, nil
}

func (r *WorkItemsRepo) PutSmartEntryRequest(projectID string, userID int64, requestID, workItemID, contentSHA string) error {
	reqID := strings.TrimSpace(requestID)
	if reqID == "" {
		return nil
	}
	now := time.Now().UTC()
	row := workItemSmartEntryRequestRow{
		ProjectID:       strings.TrimSpace(projectID),
		CreatedByUserID: userID,
		RequestID:       reqID,
		WorkItemID:      strings.TrimSpace(workItemID),
		ContentSHA256:   strings.TrimSpace(contentSHA),
		Created:         &now,
	}
	return r.DB.Create(&row).Error
}

func nextKeyNumberForProject(existingKeys []string, prefix string) int {
	maxN := 0
	pDash := prefix + "-"
	for _, k := range existingKeys {
		if strings.HasPrefix(k, pDash) {
			if n, err := strconv.Atoi(strings.TrimPrefix(k, pDash)); err == nil && n > maxN {
				maxN = n
			}
		} else if idx := strings.LastIndex(k, "-"); idx >= 0 {
			if n, err := strconv.Atoi(k[idx+1:]); err == nil && n > maxN {
				maxN = n
			}
		}
	}
	return maxN + 1
}

// CreateWorkItem persists a new WorkItem atomically, assigning a monotonic per-project Key.
func (r *WorkItemsRepo) CreateWorkItem(wi domain.WorkItem) (domain.WorkItem, error) {
	var created domain.WorkItem
	err := r.DB.Transaction(func(tx *gorm.DB) error {
		td := &deps{DB: tx}
		if strings.TrimSpace(wi.ID) == "" {
			wi.ID = newWorkItemUUID("wi_")
		}
		wi.ProjectID = strings.TrimSpace(wi.ProjectID)
		if wi.ProjectID == "" {
			return errors.New("projectId is required")
		}
		// Lock parent project row on MySQL (and serialize writer on SQLite) so keys are monotonic.
		var proj projectRow
		_ = td.locking(tx.Where("id = ?", wi.ProjectID)).Take(&proj).Error
		prefix := strings.ToUpper(strings.TrimSpace(proj.ProjectKey))
		if prefix == "" {
			prefix = strings.ToUpper(strings.TrimSpace(wi.ProjectID))
			if len(prefix) > 8 {
				prefix = prefix[:8]
			}
			if prefix == "" {
				prefix = "WI"
			}
		}
		if strings.TrimSpace(wi.Key) == "" {
			var keys []string
			if err := tx.Model(&workItemRow{}).Where("project_id = ?", wi.ProjectID).Pluck("item_key", &keys).Error; err != nil {
				return err
			}
			n := nextKeyNumberForProject(keys, prefix)
			wi.Key = fmt.Sprintf("%s-%d", prefix, n)
		}
		now := time.Now().UTC()
		if wi.CreatedAt.IsZero() {
			wi.CreatedAt = now
		}
		wi.UpdatedAt = wi.CreatedAt
		if wi.ContextVersion <= 0 {
			wi.ContextVersion = 1
		}
		if wi.ActiveRound <= 0 {
			wi.ActiveRound = 1
		}
		if wi.Status == "" {
			wi.Status = domain.WorkItemStatusOpen
		}
		if wi.DeliveryStage == "" {
			wi.DeliveryStage = domain.DeliveryStageNotStarted
		}
		row := workItemToRow(wi)
		if err := tx.Create(&row).Error; err != nil {
			return err
		}
		created = workItemFromRow(row)
		return nil
	})
	return created, err
}

func (r *WorkItemsRepo) GetWorkItem(id string) (domain.WorkItem, bool, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return domain.WorkItem{}, false, nil
	}
	var row workItemRow
	err := r.DB.Where("id = ?", id).Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return domain.WorkItem{}, false, nil
	}
	if err != nil {
		return domain.WorkItem{}, false, err
	}
	return workItemFromRow(row), true, nil
}

func (r *WorkItemsRepo) ListWorkItems(f WorkItemListFilter) ([]domain.WorkItem, error) {
	q := r.DB.Model(&workItemRow{})
	if pid := strings.TrimSpace(f.ProjectID); pid != "" {
		q = q.Where("project_id = ?", pid)
	}
	if f.ParentID != nil {
		q = q.Where("parent_id = ?", strings.TrimSpace(*f.ParentID))
	}
	if st := strings.TrimSpace(f.Status); st != "" {
		q = q.Where("status = ?", st)
	}
	if f.AssigneeUserID > 0 {
		q = q.Where("assignee_user_id = ?", f.AssigneeUserID)
	}
	var rows []workItemRow
	if err := q.Order("updated_at DESC, id ASC").Find(&rows).Error; err != nil {
		return nil, err
	}
	needle := strings.ToLower(strings.TrimSpace(f.Query))
	out := make([]domain.WorkItem, 0, len(rows))
	for _, row := range rows {
		wi := workItemFromRow(row)
		if f.View == "focus" && wi.Status == domain.WorkItemStatusArchived {
			continue
		}
		if needle != "" {
			hay := strings.ToLower(wi.Key + "\n" + wi.Title + "\n" + wi.IntentMarkdown + "\n" + strings.Join(wi.Labels, " "))
			if !strings.Contains(hay, needle) {
				continue
			}
		}
		out = append(out, wi)
	}
	if f.View == "backlog" {
		sort.SliceStable(out, func(i, j int) bool {
			if out[i].BacklogOrder != out[j].BacklogOrder {
				return out[i].BacklogOrder < out[j].BacklogOrder
			}
			return out[i].CreatedAt.After(out[j].CreatedAt)
		})
	}
	return out, nil
}

// UpdateWorkItem mutates a WorkItem inside a locked transaction, incrementing ContextVersion when requested.
func (r *WorkItemsRepo) UpdateWorkItem(id string, mutate func(*domain.WorkItem) (bumpContext bool, err error)) (domain.WorkItem, error) {
	var updated domain.WorkItem
	err := r.DB.Transaction(func(tx *gorm.DB) error {
		td := &deps{DB: tx}
		var row workItemRow
		if err := td.locking(tx.Where("id = ?", strings.TrimSpace(id))).Take(&row).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return ErrWorkItemNotFound
			}
			return err
		}
		wi := workItemFromRow(row)
		bump, err := mutate(&wi)
		if err != nil {
			return err
		}
		if bump {
			wi.ContextVersion++
		}
		wi.UpdatedAt = time.Now().UTC()
		nextRow := workItemToRow(wi)
		nextRow.Created = row.Created
		if err := tx.Save(&nextRow).Error; err != nil {
			return err
		}
		updated = workItemFromRow(nextRow)
		return nil
	})
	return updated, err
}

func (r *WorkItemsRepo) DeleteWorkItem(id string) error {
	id = strings.TrimSpace(id)
	return r.DB.Transaction(func(tx *gorm.DB) error {
		var row workItemRow
		if err := tx.Where("id = ?", id).Take(&row).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return ErrWorkItemNotFound
			}
			return err
		}
		for _, m := range []any{
			&workItemCandidateEvidenceRow{},
			&workItemConfirmChallengeRow{},
			&workItemSignoffRow{},
			&workItemReviewRow{},
			&workItemEntryRow{},
			&workItemCandidateRow{},
		} {
			if err := tx.Where("work_item_id = ?", id).Delete(m).Error; err != nil {
				return err
			}
		}
		// Detach subtasks instead of orphaning silently; clear parent_id
		if err := tx.Model(&workItemRow{}).Where("parent_id = ?", id).Update("parent_id", "").Error; err != nil {
			return err
		}
		return tx.Where("id = ?", id).Delete(&workItemRow{}).Error
	})
}

func (r *WorkItemsRepo) AppendWorkItemEntry(entry domain.WorkItemEntry) (domain.WorkItemEntry, domain.WorkItem, error) {
	var savedEntry domain.WorkItemEntry
	var savedWI domain.WorkItem
	err := r.DB.Transaction(func(tx *gorm.DB) error {
		td := &deps{DB: tx}
		var wiRow workItemRow
		if err := td.locking(tx.Where("id = ?", strings.TrimSpace(entry.WorkItemID))).Take(&wiRow).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return ErrWorkItemNotFound
			}
			return err
		}
		wi := workItemFromRow(wiRow)
		if strings.TrimSpace(entry.ID) == "" {
			entry.ID = newWorkItemUUID("wie_")
		}
		now := time.Now().UTC()
		if entry.CreatedAt.IsZero() {
			entry.CreatedAt = now
		}
		entry.UpdatedAt = entry.CreatedAt
		c := entry.CreatedAt.UTC()
		u := entry.UpdatedAt.UTC()
		eRow := workItemEntryRow{
			ID:            entry.ID,
			WorkItemID:    wi.ID,
			CandidateID:   strings.TrimSpace(entry.CandidateID),
			ParentEntryID: strings.TrimSpace(entry.ParentEntryID),
			Kind:          strings.TrimSpace(entry.Kind),
			Stance:        strings.TrimSpace(entry.Stance),
			AuthorUserID:  entry.AuthorUserID,
			AuthorName:    strings.TrimSpace(entry.AuthorName),
			MetaJSON:      entry.MetaJSON,
			BodyMarkdown:  entry.BodyMarkdown,
			Created:       &c,
			Updated:       &u,
		}
		if err := tx.Create(&eRow).Error; err != nil {
			return err
		}
		if entry.Kind == domain.WorkItemEntryKindDecision {
			wi.DecisionRevision++
		}
		wi.UpdatedAt = now
		nextWIRow := workItemToRow(wi)
		nextWIRow.Created = wiRow.Created
		if err := tx.Save(&nextWIRow).Error; err != nil {
			return err
		}
		savedEntry = workItemEntryFromRow(eRow)
		savedWI = workItemFromRow(nextWIRow)
		return nil
	})
	return savedEntry, savedWI, err
}

func (r *WorkItemsRepo) UpdateWorkItemEntry(workItemID, entryID string, mutate func(*domain.WorkItemEntry) error) (domain.WorkItemEntry, error) {
	var saved domain.WorkItemEntry
	err := r.DB.Transaction(func(tx *gorm.DB) error {
		td := &deps{DB: tx}
		var row workItemEntryRow
		if err := td.locking(tx.Where("work_item_id = ? AND id = ?", strings.TrimSpace(workItemID), strings.TrimSpace(entryID))).Take(&row).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return ErrEntryNotFound
			}
			return err
		}
		ent := workItemEntryFromRow(row)
		if err := mutate(&ent); err != nil {
			return err
		}
		now := time.Now().UTC()
		row.Stance = ent.Stance
		row.MetaJSON = ent.MetaJSON
		row.BodyMarkdown = ent.BodyMarkdown
		row.Updated = &now
		if err := tx.Save(&row).Error; err != nil {
			return err
		}
		saved = workItemEntryFromRow(row)
		return nil
	})
	return saved, err
}

func (r *WorkItemsRepo) ListWorkItemEntries(workItemID string) ([]domain.WorkItemEntry, error) {
	var rows []workItemEntryRow
	if err := r.DB.Where("work_item_id = ?", strings.TrimSpace(workItemID)).Order("created_at ASC, id ASC").Find(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]domain.WorkItemEntry, 0, len(rows))
	for _, row := range rows {
		out = append(out, workItemEntryFromRow(row))
	}
	return out, nil
}

const workItemViewQueryBatchSize = 200

var workItemViewEntryKinds = []string{
	domain.WorkItemEntryKindQuestion,
	domain.WorkItemEntryKindComment,
	domain.WorkItemEntryKindDecision,
	domain.WorkItemEntryKindHandoff,
	domain.WorkItemEntryKindCandidate,
	domain.WorkItemEntryKindReview,
	domain.WorkItemEntryKindSignoff,
}

func dedupNonEmptyIDs(ids []string) []string {
	if len(ids) == 0 {
		return nil
	}
	uniq := make([]string, 0, len(ids))
	seen := make(map[string]struct{}, len(ids))
	for _, raw := range ids {
		id := strings.TrimSpace(raw)
		if id == "" {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		uniq = append(uniq, id)
	}
	return uniq
}

const workItemViewMetaKindsSQL = "kind IN ('handoff', 'audit', 'question')"

func (d *deps) sqlAuditHasLoopStatusMeta() string {
	if d.isMySQL() {
		return "JSON_VALID(meta_json) AND JSON_TYPE(meta_json) = 'OBJECT' AND (" +
			"LOWER(COALESCE(JSON_UNQUOTE(JSON_EXTRACT(meta_json, '$.source')), '')) = 'loop' OR " +
			"LOWER(COALESCE(JSON_UNQUOTE(JSON_EXTRACT(meta_json, '$.status')), '')) IN ('cancelled', 'canceled', 'failed', 'error', 'env_blocked', 'waiting_human', 'blocked', 'stopped', 'exited', 'done', 'completed') OR " +
			"LOWER(COALESCE(JSON_UNQUOTE(JSON_EXTRACT(meta_json, '$.kind')), '')) IN ('cancel', 'cancelled', 'canceled', 'failed', 'error', 'env_blocked', 'blocked', 'done', 'completed'))"
	}
	return "json_valid(meta_json) AND json_type(meta_json) = 'object' AND (" +
		"lower(COALESCE(json_extract(meta_json, '$.source'), '')) = 'loop' OR " +
		"lower(COALESCE(json_extract(meta_json, '$.status'), '')) IN ('cancelled', 'canceled', 'failed', 'error', 'env_blocked', 'waiting_human', 'blocked', 'stopped', 'exited', 'done', 'completed') OR " +
		"lower(COALESCE(json_extract(meta_json, '$.kind'), '')) IN ('cancel', 'cancelled', 'canceled', 'failed', 'error', 'env_blocked', 'blocked', 'done', 'completed'))"
}

func (d *deps) sqlHandoffMetaString(field string) string {
	if d.isMySQL() {
		return "CASE WHEN " + workItemViewMetaKindsSQL + " AND JSON_VALID(meta_json) AND JSON_TYPE(meta_json) = 'OBJECT' AND JSON_TYPE(JSON_EXTRACT(meta_json, '$." + field + "')) = 'STRING' THEN JSON_UNQUOTE(JSON_EXTRACT(meta_json, '$." + field + "')) ELSE '' END"
	}
	return "CASE WHEN " + workItemViewMetaKindsSQL + " AND json_valid(meta_json) AND json_type(meta_json) = 'object' AND json_type(meta_json, '$." + field + "') = 'text' THEN json_extract(meta_json, '$." + field + "') ELSE '' END"
}

func (d *deps) sqlHandoffMetaNumber(field string) string {
	if d.isMySQL() {
		return "CASE WHEN " + workItemViewMetaKindsSQL + " AND JSON_VALID(meta_json) AND JSON_TYPE(meta_json) = 'OBJECT' AND JSON_TYPE(JSON_EXTRACT(meta_json, '$." + field + "')) IN ('INTEGER', 'DOUBLE', 'DECIMAL') THEN CAST(JSON_EXTRACT(meta_json, '$." + field + "') AS DOUBLE) ELSE 0 END"
	}
	return "CASE WHEN " + workItemViewMetaKindsSQL + " AND json_valid(meta_json) AND json_type(meta_json) = 'object' AND json_type(meta_json, '$." + field + "') IN ('integer', 'real') THEN CAST(json_extract(meta_json, '$." + field + "') AS REAL) ELSE 0 END"
}

func (d *deps) sqlHandoffDispatchFlag() string {
	if d.isMySQL() {
		return "CASE WHEN kind = 'handoff' AND JSON_VALID(meta_json) AND JSON_TYPE(meta_json) = 'OBJECT' AND (JSON_EXTRACT(meta_json, '$.dispatch') = CAST('true' AS JSON) OR JSON_TYPE(JSON_EXTRACT(meta_json, '$.dispatch')) = 'OBJECT' OR JSON_EXTRACT(meta_json, '$.dispatched') = CAST('true' AS JSON)) THEN 1 ELSE 0 END"
	}
	return "CASE WHEN kind = 'handoff' AND json_valid(meta_json) AND json_type(meta_json) = 'object' AND (json_type(meta_json, '$.dispatch') IN ('true', 'object') OR json_type(meta_json, '$.dispatched') = 'true') THEN 1 ELSE 0 END"
}

func (d *deps) sqlHandoffPlatformDispatchKey() string {
	if d.isMySQL() {
		return "CASE WHEN kind = 'handoff' AND JSON_VALID(meta_json) AND JSON_TYPE(meta_json) = 'OBJECT' AND JSON_CONTAINS_PATH(meta_json, 'one', '$.runId', '$.targetDeviceId', '$.requestId', '$.appliedRules', '$.appliedRulesHash') = 1 THEN 1 ELSE 0 END"
	}
	return "CASE WHEN kind = 'handoff' AND json_valid(meta_json) AND json_type(meta_json) = 'object' AND (json_type(meta_json, '$.runId') IS NOT NULL OR json_type(meta_json, '$.targetDeviceId') IS NOT NULL OR json_type(meta_json, '$.requestId') IS NOT NULL OR json_type(meta_json, '$.appliedRules') IS NOT NULL OR json_type(meta_json, '$.appliedRulesHash') IS NOT NULL) THEN 1 ELSE 0 END"
}

type workItemViewEntryRow struct {
	ID                     string     `gorm:"column:id"`
	WorkItemID             string     `gorm:"column:work_item_id"`
	ParentEntryID          string     `gorm:"column:parent_entry_id"`
	Kind                   string     `gorm:"column:kind"`
	Stance                 string     `gorm:"column:stance"`
	Created                *time.Time `gorm:"column:created_at"`
	MetaKind               string     `gorm:"column:meta_kind"`
	MetaType               string     `gorm:"column:meta_type"`
	MetaEvent              string     `gorm:"column:meta_event"`
	MetaAction             string     `gorm:"column:meta_action"`
	MetaStatus             string     `gorm:"column:meta_status"`
	MetaSource             string     `gorm:"column:meta_source"`
	MetaCommandID          string     `gorm:"column:meta_command_id"`
	MetaEventID            string     `gorm:"column:meta_event_id"`
	MetaInstanceID         string     `gorm:"column:meta_instance_id"`
	MetaLeaseID            string     `gorm:"column:meta_lease_id"`
	MetaRunID              string     `gorm:"column:meta_run_id"`
	MetaTool               string     `gorm:"column:meta_tool"`
	MetaRound              float64    `gorm:"column:meta_round"`
	MetaHasDispatchFlag    int        `gorm:"column:meta_has_dispatch_flag"`
	MetaHasPlatformDispKey int        `gorm:"column:meta_has_platform_disp_key"`
}

func compactViewHandoffMetaJSON(row workItemViewEntryRow) string {
	switch row.Kind {
	case domain.WorkItemEntryKindHandoff, domain.WorkItemEntryKindAudit, domain.WorkItemEntryKindQuestion:
	default:
		return ""
	}
	meta := make(map[string]any)
	putStr := func(key, val string) {
		if strings.TrimSpace(val) != "" {
			meta[key] = val
		}
	}
	putStr("kind", row.MetaKind)
	putStr("type", row.MetaType)
	putStr("event", row.MetaEvent)
	putStr("action", row.MetaAction)
	putStr("status", row.MetaStatus)
	putStr("source", row.MetaSource)
	putStr("commandId", row.MetaCommandID)
	putStr("eventId", row.MetaEventID)
	putStr("instanceId", row.MetaInstanceID)
	putStr("leaseId", row.MetaLeaseID)
	putStr("runId", row.MetaRunID)
	putStr("tool", row.MetaTool)
	if row.MetaRound > 0 {
		meta["round"] = row.MetaRound
	}
	if row.MetaHasDispatchFlag != 0 {
		meta["dispatch"] = true
	}
	if row.MetaHasPlatformDispKey != 0 {
		if _, ok := meta["runId"]; !ok {
			meta["targetDeviceId"] = ""
		}
	}
	if len(meta) == 0 {
		return ""
	}
	b, err := json.Marshal(meta)
	if err != nil {
		return ""
	}
	return string(b)
}

// ListWorkItemViewEntries batch-loads only the view-relevant entry kinds and compact
// handoff classification metadata needed to derive WorkItemViewState without transferring
// full evidence blobs from meta_json.
func (r *WorkItemsRepo) ListWorkItemViewEntries(workItemIDs []string) (map[string][]domain.WorkItemEntry, error) {
	uniq := dedupNonEmptyIDs(workItemIDs)
	out := make(map[string][]domain.WorkItemEntry, len(uniq))
	if len(uniq) == 0 {
		return out, nil
	}
	selectExpr := strings.Join([]string{
		"id",
		"work_item_id",
		"parent_entry_id",
		"kind",
		"stance",
		"created_at",
		r.sqlHandoffMetaString("kind") + " AS meta_kind",
		r.sqlHandoffMetaString("type") + " AS meta_type",
		r.sqlHandoffMetaString("event") + " AS meta_event",
		r.sqlHandoffMetaString("action") + " AS meta_action",
		r.sqlHandoffMetaString("status") + " AS meta_status",
		r.sqlHandoffMetaString("source") + " AS meta_source",
		r.sqlHandoffMetaString("commandId") + " AS meta_command_id",
		r.sqlHandoffMetaString("eventId") + " AS meta_event_id",
		r.sqlHandoffMetaString("instanceId") + " AS meta_instance_id",
		r.sqlHandoffMetaString("leaseId") + " AS meta_lease_id",
		r.sqlHandoffMetaString("runId") + " AS meta_run_id",
		r.sqlHandoffMetaString("tool") + " AS meta_tool",
		r.sqlHandoffMetaNumber("round") + " AS meta_round",
		r.sqlHandoffDispatchFlag() + " AS meta_has_dispatch_flag",
		r.sqlHandoffPlatformDispatchKey() + " AS meta_has_platform_disp_key",
	}, ", ")
	for start := 0; start < len(uniq); start += workItemViewQueryBatchSize {
		end := min(start+workItemViewQueryBatchSize, len(uniq))
		var rows []workItemViewEntryRow
		if err := r.DB.Model(&workItemEntryRow{}).
			Select(selectExpr).
			Where("work_item_id IN ? AND (kind IN ? OR (kind = ? AND "+r.sqlAuditHasLoopStatusMeta()+"))",
				uniq[start:end], workItemViewEntryKinds, domain.WorkItemEntryKindAudit).
			Order("created_at ASC, id ASC").
			Find(&rows).Error; err != nil {
			return nil, err
		}
		for _, row := range rows {
			ent := domain.WorkItemEntry{
				ID:            row.ID,
				WorkItemID:    row.WorkItemID,
				ParentEntryID: row.ParentEntryID,
				Kind:          row.Kind,
				Stance:        row.Stance,
				MetaJSON:      compactViewHandoffMetaJSON(row),
			}
			if row.Created != nil {
				ent.CreatedAt = row.Created.UTC()
			}
			out[row.WorkItemID] = append(out[row.WorkItemID], ent)
		}
	}
	return out, nil
}

// CreateCandidate creates an immutable Candidate version atomically under WorkItem lock,
// superseding the previous active candidate and deduplicating by RunID when non-empty.
func (r *WorkItemsRepo) CreateCandidate(cand domain.Candidate, setActive bool) (domain.Candidate, domain.WorkItem, bool, error) {
	var savedCand domain.Candidate
	var savedWI domain.WorkItem
	var deduplicated bool
	err := r.DB.Transaction(func(tx *gorm.DB) error {
		td := &deps{DB: tx}
		var wiRow workItemRow
		if err := td.locking(tx.Where("id = ?", strings.TrimSpace(cand.WorkItemID))).Take(&wiRow).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return ErrWorkItemNotFound
			}
			return err
		}
		wi := workItemFromRow(wiRow)

		// Idempotent deduplication by RunID.
		if rid := strings.TrimSpace(cand.RunID); rid != "" {
			var existing workItemCandidateRow
			err := tx.Where("run_id = ?", rid).Take(&existing).Error
			if err == nil {
				savedCand = candidateFromRow(existing)
				savedWI = wi
				deduplicated = true
				return nil
			}
			if !errors.Is(err, gorm.ErrRecordNotFound) {
				return err
			}
		}

		var prevRows []workItemCandidateRow
		if err := tx.Where("work_item_id = ?", wi.ID).Order("round ASC, created_at ASC").Find(&prevRows).Error; err != nil {
			return err
		}
		usedLabels := make(map[string]bool, len(prevRows))
		maxNum := len(prevRows)
		maxRound := 0
		for _, pr := range prevRows {
			if pr.Round > maxRound {
				maxRound = pr.Round
			}
			lbl := strings.ToUpper(strings.TrimSpace(pr.VersionLabel))
			if lbl != "" {
				usedLabels[lbl] = true
				if strings.HasPrefix(lbl, "V") {
					if n, perr := strconv.Atoi(strings.TrimPrefix(lbl, "V")); perr == nil && n > maxNum {
						maxNum = n
					}
				}
			}
		}
		nextNum := maxNum + 1
		for usedLabels[fmt.Sprintf("V%d", nextNum)] {
			nextNum++
		}
		if cand.Round <= 0 {
			cand.Round = max(wi.ActiveRound, max(maxRound+1, nextNum))
		}
		wantLabel := strings.TrimSpace(cand.VersionLabel)
		if wantLabel == "" || usedLabels[strings.ToUpper(wantLabel)] {
			cand.VersionLabel = fmt.Sprintf("V%d", nextNum)
		} else {
			cand.VersionLabel = wantLabel
		}
		if strings.TrimSpace(cand.ID) == "" {
			cand.ID = newWorkItemUUID("cand_")
		}
		if cand.ContextVersion <= 0 {
			cand.ContextVersion = wi.ContextVersion
		}
		if cand.DecisionRevision == 0 {
			cand.DecisionRevision = wi.DecisionRevision
		}
		if cand.TargetEnv == "" {
			cand.TargetEnv = domain.DeliveryEnvLocalSample
		}
		if cand.VerificationStatus == "" {
			cand.VerificationStatus = domain.VerificationUnverified
		}
		if cand.WriterKind == "" {
			cand.WriterKind = "human"
		}
		if wi.CurrentCandidateID != "" {
			cand.SupersedesCandidateID = wi.CurrentCandidateID
		}
		now := time.Now().UTC()
		if cand.CreatedAt.IsZero() {
			cand.CreatedAt = now
		}

		// Supersede all currently un-superseded candidates on this WorkItem so only one active candidate exists.
		for _, pr := range prevRows {
			if pr.SupersededByID == "" {
				prev := candidateFromRow(pr)
				prev.SupersededByID = cand.ID
				prev.InvalidationReason = fmt.Sprintf("已被 %s 替代", cand.VersionLabel)
				if err := tx.Model(&workItemCandidateRow{}).Where("id = ?", prev.ID).Updates(map[string]any{
					"superseded_by_id": cand.ID,
					"payload":          mustJSON(prev),
				}).Error; err != nil {
					return err
				}
			}
		}

		cRow := candidateToRow(cand)
		if err := tx.Create(&cRow).Error; err != nil {
			return err
		}
		savedCand = candidateFromRow(cRow)

		if setActive {
			wi.CurrentCandidateID = savedCand.ID
			wi.ActiveRound = savedCand.Round
			wi.DeliveryStage = domain.DeliveryStageAwaitingReview
			wi.Status = domain.WorkItemStatusAwaitingReview
			if savedCand.CommitSHA != "" {
				wi.HeadCommitSHA = savedCand.CommitSHA
			}
		}
		wi.UpdatedAt = now
		nextWIRow := workItemToRow(wi)
		nextWIRow.Created = wiRow.Created
		if err := tx.Save(&nextWIRow).Error; err != nil {
			return err
		}
		savedWI = workItemFromRow(nextWIRow)

		// Append immutable timeline entry
		entry := workItemEntryRow{
			ID:           newWorkItemUUID("wie_"),
			WorkItemID:   wi.ID,
			CandidateID:  savedCand.ID,
			Kind:         domain.WorkItemEntryKindCandidate,
			AuthorName:   savedCand.WriterID,
			BodyMarkdown: fmt.Sprintf("已产出候选版本 **%s**（TreeSHA `%s`）", savedCand.VersionLabel, shortSHA(savedCand.TreeSHA)),
			MetaJSON:     string(mustJSON(map[string]any{"versionLabel": savedCand.VersionLabel, "treeSha": savedCand.TreeSHA, "commitSha": savedCand.CommitSHA, "runId": savedCand.RunID})),
			Created:      &now,
			Updated:      &now,
		}
		if err := tx.Create(&entry).Error; err != nil {
			return err
		}
		return nil
	})
	return savedCand, savedWI, deduplicated, err
}

func shortSHA(s string) string {
	if len(s) > 10 {
		return s[:10]
	}
	return s
}

func (r *WorkItemsRepo) GetCandidate(workItemID, candID string) (domain.Candidate, bool, error) {
	var row workItemCandidateRow
	err := r.DB.Where("work_item_id = ? AND id = ?", strings.TrimSpace(workItemID), strings.TrimSpace(candID)).Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return domain.Candidate{}, false, nil
	}
	if err != nil {
		return domain.Candidate{}, false, err
	}
	return candidateFromRow(row), true, nil
}

func (r *WorkItemsRepo) GetCandidateByID(candID string) (domain.Candidate, bool, error) {
	var row workItemCandidateRow
	err := r.DB.Where("id = ?", strings.TrimSpace(candID)).Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return domain.Candidate{}, false, nil
	}
	if err != nil {
		return domain.Candidate{}, false, err
	}
	return candidateFromRow(row), true, nil
}

func (r *WorkItemsRepo) GetCandidateByRunID(runID string) (domain.Candidate, bool, error) {
	rid := strings.TrimSpace(runID)
	if rid == "" {
		return domain.Candidate{}, false, nil
	}
	var row workItemCandidateRow
	err := r.DB.Where("run_id = ?", rid).Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return domain.Candidate{}, false, nil
	}
	if err != nil {
		return domain.Candidate{}, false, err
	}
	return candidateFromRow(row), true, nil
}

func (r *WorkItemsRepo) ListCandidates(workItemID string) ([]domain.Candidate, error) {
	var rows []workItemCandidateRow
	if err := r.DB.Where("work_item_id = ?", strings.TrimSpace(workItemID)).Order("round ASC, created_at ASC").Find(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]domain.Candidate, 0, len(rows))
	for _, row := range rows {
		out = append(out, candidateFromRow(row))
	}
	return out, nil
}

// CandidateWorkItemIDs returns the subset of workItemIDs that have at least one candidate.
func (r *WorkItemsRepo) CandidateWorkItemIDs(workItemIDs []string) (map[string]bool, error) {
	uniq := dedupNonEmptyIDs(workItemIDs)
	out := make(map[string]bool, len(uniq))
	if len(uniq) == 0 {
		return out, nil
	}
	for start := 0; start < len(uniq); start += workItemViewQueryBatchSize {
		end := min(start+workItemViewQueryBatchSize, len(uniq))
		var ids []string
		if err := r.DB.Model(&workItemCandidateRow{}).
			Distinct("work_item_id").
			Where("work_item_id IN ?", uniq[start:end]).
			Pluck("work_item_id", &ids).Error; err != nil {
			return nil, err
		}
		for _, id := range ids {
			out[id] = true
		}
	}
	return out, nil
}

func (r *WorkItemsRepo) UpdateCandidateVerification(workItemID, candID, verificationStatus, summary string) (domain.Candidate, error) {
	var updated domain.Candidate
	err := r.DB.Transaction(func(tx *gorm.DB) error {
		td := &deps{DB: tx}
		var row workItemCandidateRow
		if err := td.locking(tx.Where("work_item_id = ? AND id = ?", strings.TrimSpace(workItemID), strings.TrimSpace(candID))).Take(&row).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return ErrCandidateNotFound
			}
			return err
		}
		cand := candidateFromRow(row)
		if verificationStatus != "" {
			cand.VerificationStatus = verificationStatus
		}
		if summary != "" {
			cand.EvidenceSummary = summary
		}
		next := candidateToRow(cand)
		next.Created = row.Created
		if err := tx.Save(&next).Error; err != nil {
			return err
		}
		updated = candidateFromRow(next)
		return nil
	})
	return updated, err
}

func (r *WorkItemsRepo) CreateConfirmChallenge(ch domain.WorkItemConfirmChallenge) (domain.WorkItemConfirmChallenge, error) {
	now := time.Now().UTC()
	if ch.Nonce == "" {
		ch.Nonce = newWorkItemUUID("aba_")
	}
	if ch.CreatedAt.IsZero() {
		ch.CreatedAt = now
	}
	if ch.ExpiresAt.IsZero() {
		ch.ExpiresAt = now.Add(5 * time.Minute)
	}
	c := ch.CreatedAt.UTC()
	row := workItemConfirmChallengeRow{
		Nonce:            ch.Nonce,
		WorkItemID:       ch.WorkItemID,
		CandidateID:      ch.CandidateID,
		TreeSHA:          ch.TreeSHA,
		ContextVersion:   ch.ContextVersion,
		DecisionRevision: ch.DecisionRevision,
		Round:            ch.Round,
		Action:           ch.Action,
		ActorUserID:      ch.ActorUserID,
		ExpiresAt:        ch.ExpiresAt.UTC(),
		Created:          &c,
	}
	if err := r.DB.Create(&row).Error; err != nil {
		return domain.WorkItemConfirmChallenge{}, err
	}
	return ch, nil
}

func consumeConfirmChallengeInTx(
	tx *gorm.DB,
	nonce string,
	actorUserID int64,
	authRequired bool,
	expectedAction string,
	wi domain.WorkItem,
	cand domain.Candidate,
	expectedTreeSHA string,
	expectedContextVersion int,
	expectedDecisionRevision int,
	expectedRound int,
) error {
	td := &deps{DB: tx}
	nonce = strings.TrimSpace(nonce)
	if nonce == "" {
		return ErrChallengeNotFound
	}
	var ch workItemConfirmChallengeRow
	if err := td.locking(tx.Where("nonce = ?", nonce)).Take(&ch).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return ErrChallengeNotFound
		}
		return err
	}
	if ch.ConsumedAt != nil {
		return ErrChallengeReplayed
	}
	now := time.Now().UTC()
	if !ch.ExpiresAt.IsZero() && now.After(ch.ExpiresAt.UTC()) {
		return ErrChallengeExpired
	}
	if authRequired {
		if ch.ActorUserID != actorUserID || actorUserID <= 0 {
			return ErrChallengeActorInvalid
		}
	} else if ch.ActorUserID > 0 && actorUserID != ch.ActorUserID {
		return ErrChallengeActorInvalid
	}
	if ch.Action != expectedAction ||
		ch.WorkItemID != wi.ID ||
		ch.CandidateID != cand.ID ||
		ch.TreeSHA != cand.TreeSHA ||
		(strings.TrimSpace(expectedTreeSHA) != "" && strings.TrimSpace(expectedTreeSHA) != cand.TreeSHA) ||
		ch.ContextVersion != wi.ContextVersion ||
		(expectedContextVersion > 0 && expectedContextVersion != wi.ContextVersion) ||
		ch.DecisionRevision != wi.DecisionRevision ||
		(expectedDecisionRevision >= 0 && expectedDecisionRevision != wi.DecisionRevision) ||
		ch.Round != wi.ActiveRound ||
		(expectedRound > 0 && expectedRound != wi.ActiveRound) {
		return ErrABAStateChanged
	}
	res := tx.Model(&workItemConfirmChallengeRow{}).
		Where("nonce = ? AND consumed_at IS NULL", nonce).
		Update("consumed_at", &now)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected != 1 {
		return ErrChallengeReplayed
	}
	return nil
}

type RecordReviewTxParams struct {
	Review                   domain.WorkItemReview
	RequireChallenge         bool
	ChallengeNonce           string
	ActorUserID              int64
	AuthRequired             bool
	ExpectedAction           string
	ExpectedTreeSHA          string
	ExpectedContextVersion   int
	ExpectedDecisionRevision int
	ExpectedRound            int
}

// RecordReview atomically validates/consumes the ABA challenge (for human reviews),
// persists the WorkItemReview (idempotent per workItemId+requestId), and advances WorkItem status.
func (r *WorkItemsRepo) RecordReview(p RecordReviewTxParams) (domain.WorkItemReview, domain.WorkItem, error) {
	var savedRev domain.WorkItemReview
	var savedWI domain.WorkItem
	err := r.DB.Transaction(func(tx *gorm.DB) error {
		td := &deps{DB: tx}
		var wiRow workItemRow
		if err := td.locking(tx.Where("id = ?", strings.TrimSpace(p.Review.WorkItemID))).Take(&wiRow).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return ErrWorkItemNotFound
			}
			return err
		}
		wi := workItemFromRow(wiRow)

		var candRow workItemCandidateRow
		if err := td.locking(tx.Where("work_item_id = ? AND id = ?", wi.ID, strings.TrimSpace(p.Review.CandidateID))).Take(&candRow).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return ErrCandidateNotFound
			}
			return err
		}
		cand := candidateFromRow(candRow)
		if cand.SupersededByID != "" || (wi.CurrentCandidateID != "" && wi.CurrentCandidateID != cand.ID) {
			return ErrABAStateChanged
		}

		// Check idempotent requestId before consuming challenge only if already recorded
		if reqID := strings.TrimSpace(p.Review.RequestID); reqID != "" {
			var existing workItemReviewRow
			if err := tx.Where("work_item_id = ? AND request_id = ?", wi.ID, reqID).Take(&existing).Error; err == nil {
				savedRev = workItemReviewFromRow(existing)
				savedWI = wi
				return nil
			}
		}

		if p.RequireChallenge {
			if err := consumeConfirmChallengeInTx(
				tx, p.ChallengeNonce, p.ActorUserID, p.AuthRequired, p.ExpectedAction,
				wi, cand, p.ExpectedTreeSHA, p.ExpectedContextVersion, p.ExpectedDecisionRevision, p.ExpectedRound,
			); err != nil {
				return err
			}
		}

		rev := p.Review
		if strings.TrimSpace(rev.ID) == "" {
			rev.ID = newWorkItemUUID("wir_")
		}
		if strings.TrimSpace(rev.RequestID) == "" {
			rev.RequestID = rev.ID
		}
		rev.WorkItemID = wi.ID
		rev.CandidateID = cand.ID
		rev.TreeSHA = cand.TreeSHA
		rev.ContextVersion = wi.ContextVersion
		rev.DecisionRevision = wi.DecisionRevision
		rev.ArtifactsDigest = cand.ArtifactsDigest
		rev.AppliedRulesHash = cand.AppliedRulesHash
		rev.ChallengeNonce = strings.TrimSpace(p.ChallengeNonce)
		rev.Valid = true
		now := time.Now().UTC()
		if rev.CreatedAt.IsZero() {
			rev.CreatedAt = now
		}
		cr := rev.CreatedAt.UTC()
		row := workItemReviewRow{
			ID:               rev.ID,
			WorkItemID:       rev.WorkItemID,
			CandidateID:      rev.CandidateID,
			TreeSHA:          rev.TreeSHA,
			RequestID:        rev.RequestID,
			ReviewKind:       rev.ReviewKind,
			Decision:         rev.Decision,
			ReviewerUserID:   rev.ReviewerUserID,
			ReviewerID:       rev.ReviewerID,
			WriterID:         rev.WriterID,
			ContextVersion:   rev.ContextVersion,
			DecisionRevision: rev.DecisionRevision,
			ArtifactsDigest:  rev.ArtifactsDigest,
			ChallengeNonce:   rev.ChallengeNonce,
			Valid:            rev.Valid,
			InvalidReason:    rev.InvalidReason,
			Payload:          mustJSON(rev),
			Created:          &cr,
		}
		if err := tx.Create(&row).Error; err != nil {
			return err
		}

		if rev.ReviewKind == "formal_human" {
			if rev.Decision == "approved" {
				wi.DeliveryStage = domain.DeliveryStageAwaitingSignoff
				wi.Status = domain.WorkItemStatusAwaitingSignoff
			} else if rev.Decision == "returned" {
				wi.DeliveryStage = domain.DeliveryStageReturned
				wi.Status = domain.WorkItemStatusReturned
			}
		}
		wi.UpdatedAt = now
		nextWIRow := workItemToRow(wi)
		nextWIRow.Created = wiRow.Created
		if err := tx.Save(&nextWIRow).Error; err != nil {
			return err
		}

		ent := workItemEntryRow{
			ID:           newWorkItemUUID("wie_"),
			WorkItemID:   wi.ID,
			CandidateID:  cand.ID,
			Kind:         domain.WorkItemEntryKindReview,
			AuthorUserID: rev.ReviewerUserID,
			AuthorName:   rev.ReviewerName,
			BodyMarkdown: fmt.Sprintf("复核结论：**%s**（%s · TreeSHA `%s`）\n\n%s", rev.Decision, rev.ReviewKind, shortSHA(rev.TreeSHA), rev.Note),
			MetaJSON:     string(mustJSON(rev)),
			Created:      &now,
			Updated:      &now,
		}
		if err := tx.Create(&ent).Error; err != nil {
			return err
		}
		savedRev = workItemReviewFromRow(row)
		savedWI = workItemFromRow(nextWIRow)
		return nil
	})
	return savedRev, savedWI, err
}

type RecordSignoffTxParams struct {
	Signoff                  domain.WorkItemSignoff
	ChallengeNonce           string
	ActorUserID              int64
	AuthRequired             bool
	ExpectedAction           string
	ExpectedTreeSHA          string
	ExpectedContextVersion   int
	ExpectedDecisionRevision int
	ExpectedRound            int
	ValidateBeforeCommit     func(tx *gorm.DB, wi domain.WorkItem, cand domain.Candidate) error
}

func (r *WorkItemsRepo) RecordSignoff(p RecordSignoffTxParams) (domain.WorkItemSignoff, domain.WorkItem, error) {
	var savedSignoff domain.WorkItemSignoff
	var savedWI domain.WorkItem
	err := r.DB.Transaction(func(tx *gorm.DB) error {
		td := &deps{DB: tx}
		var wiRow workItemRow
		if err := td.locking(tx.Where("id = ?", strings.TrimSpace(p.Signoff.WorkItemID))).Take(&wiRow).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return ErrWorkItemNotFound
			}
			return err
		}
		wi := workItemFromRow(wiRow)

		var candRow workItemCandidateRow
		if err := td.locking(tx.Where("work_item_id = ? AND id = ?", wi.ID, strings.TrimSpace(p.Signoff.CandidateID))).Take(&candRow).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return ErrCandidateNotFound
			}
			return err
		}
		cand := candidateFromRow(candRow)
		if cand.SupersededByID != "" || (wi.CurrentCandidateID != "" && wi.CurrentCandidateID != cand.ID) {
			return ErrABAStateChanged
		}

		if reqID := strings.TrimSpace(p.Signoff.RequestID); reqID != "" {
			var existing workItemSignoffRow
			if err := tx.Where("work_item_id = ? AND request_id = ?", wi.ID, reqID).Take(&existing).Error; err == nil {
				savedSignoff = workItemSignoffFromRow(existing)
				savedWI = wi
				return nil
			}
		}

		if p.ValidateBeforeCommit != nil {
			if err := p.ValidateBeforeCommit(tx, wi, cand); err != nil {
				return err
			}
		}

		if err := consumeConfirmChallengeInTx(
			tx, p.ChallengeNonce, p.ActorUserID, p.AuthRequired, p.ExpectedAction,
			wi, cand, p.ExpectedTreeSHA, p.ExpectedContextVersion, p.ExpectedDecisionRevision, p.ExpectedRound,
		); err != nil {
			return err
		}

		so := p.Signoff
		if strings.TrimSpace(so.ID) == "" {
			so.ID = newWorkItemUUID("wis_")
		}
		if strings.TrimSpace(so.RequestID) == "" {
			so.RequestID = so.ID
		}
		so.WorkItemID = wi.ID
		so.CandidateID = cand.ID
		so.TreeSHA = cand.TreeSHA
		so.ChallengeNonce = strings.TrimSpace(p.ChallengeNonce)
		if so.Env == "" {
			so.Env = domain.DeliveryEnvLocalSample
		}
		now := time.Now().UTC()
		if so.CreatedAt.IsZero() {
			so.CreatedAt = now
		}
		cr := so.CreatedAt.UTC()
		row := workItemSignoffRow{
			ID:             so.ID,
			WorkItemID:     so.WorkItemID,
			CandidateID:    so.CandidateID,
			TreeSHA:        so.TreeSHA,
			RequestID:      so.RequestID,
			Stage:          so.Stage,
			Env:            so.Env,
			SignerUserID:   so.SignerUserID,
			ChallengeNonce: so.ChallengeNonce,
			Note:           so.Note,
			Payload:        mustJSON(so),
			Created:        &cr,
		}
		if err := tx.Create(&row).Error; err != nil {
			return err
		}

		switch so.Stage {
		case domain.AcceptanceStageBusinessAccepted:
			wi.DeliveryStage = domain.DeliveryStageSignedOff
			wi.Status = domain.WorkItemStatusCompleted
		case domain.AcceptanceStageReturned:
			wi.DeliveryStage = domain.DeliveryStageReturned
			wi.Status = domain.WorkItemStatusReturned
		case domain.AcceptanceStageTechReady:
			wi.DeliveryStage = domain.DeliveryStageAwaitingSignoff
			wi.Status = domain.WorkItemStatusAwaitingSignoff
		}
		wi.UpdatedAt = now
		nextWIRow := workItemToRow(wi)
		nextWIRow.Created = wiRow.Created
		if err := tx.Save(&nextWIRow).Error; err != nil {
			return err
		}

		ent := workItemEntryRow{
			ID:           newWorkItemUUID("wie_"),
			WorkItemID:   wi.ID,
			CandidateID:  cand.ID,
			Kind:         domain.WorkItemEntryKindSignoff,
			AuthorUserID: so.SignerUserID,
			AuthorName:   so.SignerName,
			BodyMarkdown: fmt.Sprintf("签收状态：**%s**（环境 `%s` · TreeSHA `%s`）\n\n%s", so.Stage, so.Env, shortSHA(so.TreeSHA), so.Note),
			MetaJSON:     string(mustJSON(so)),
			Created:      &now,
			Updated:      &now,
		}
		if err := tx.Create(&ent).Error; err != nil {
			return err
		}
		savedSignoff = workItemSignoffFromRow(row)
		savedWI = workItemFromRow(nextWIRow)
		return nil
	})
	return savedSignoff, savedWI, err
}

func (r *WorkItemsRepo) ListWorkItemReviews(workItemID string) ([]domain.WorkItemReview, error) {
	var rows []workItemReviewRow
	if err := r.DB.Where("work_item_id = ?", strings.TrimSpace(workItemID)).Order("created_at DESC, id DESC").Find(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]domain.WorkItemReview, 0, len(rows))
	for _, row := range rows {
		out = append(out, workItemReviewFromRow(row))
	}
	return out, nil
}

func (r *WorkItemsRepo) LatestWorkItemReviewForCandidate(workItemID, candID string) (domain.WorkItemReview, bool, error) {
	var row workItemReviewRow
	err := r.DB.Where("work_item_id = ? AND candidate_id = ? AND review_kind = ?", strings.TrimSpace(workItemID), strings.TrimSpace(candID), "formal_human").
		Order("created_at DESC, id DESC").Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return domain.WorkItemReview{}, false, nil
	}
	if err != nil {
		return domain.WorkItemReview{}, false, err
	}
	return workItemReviewFromRow(row), true, nil
}

func (r *WorkItemsRepo) MarkReviewInvalidated(reviewID, reason string) error {
	var row workItemReviewRow
	if err := r.DB.Where("id = ?", strings.TrimSpace(reviewID)).Take(&row).Error; err != nil {
		return err
	}
	rev := workItemReviewFromRow(row)
	rev.Valid = false
	rev.InvalidReason = reason
	return r.DB.Model(&workItemReviewRow{}).Where("id = ?", rev.ID).Updates(map[string]any{
		"valid":          false,
		"invalid_reason": reason,
		"payload":        mustJSON(rev),
	}).Error
}

func (r *WorkItemsRepo) ListWorkItemSignoffs(workItemID string) ([]domain.WorkItemSignoff, error) {
	var rows []workItemSignoffRow
	if err := r.DB.Where("work_item_id = ?", strings.TrimSpace(workItemID)).Order("created_at DESC, id DESC").Find(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]domain.WorkItemSignoff, 0, len(rows))
	for _, row := range rows {
		out = append(out, workItemSignoffFromRow(row))
	}
	return out, nil
}

func (r *WorkItemsRepo) UpsertCandidateEvidence(ev domain.CandidateEvidence) (domain.CandidateEvidence, error) {
	var saved domain.CandidateEvidence
	err := r.DB.Transaction(func(tx *gorm.DB) error {
		now := time.Now().UTC()
		if ev.ID == "" {
			var existing workItemCandidateEvidenceRow
			err := tx.Where("work_item_id = ? AND candidate_id = ? AND kind = ?", strings.TrimSpace(ev.WorkItemID), strings.TrimSpace(ev.CandidateID), strings.TrimSpace(ev.Kind)).Take(&existing).Error
			if err == nil {
				ev.ID = existing.ID
				if existing.Created != nil {
					ev.CreatedAt = existing.Created.UTC()
				}
			} else {
				ev.ID = newWorkItemUUID("wiev_")
			}
		}
		if ev.CreatedAt.IsZero() {
			ev.CreatedAt = now
		}
		ev.UpdatedAt = now
		cr := ev.CreatedAt.UTC()
		up := ev.UpdatedAt.UTC()
		row := workItemCandidateEvidenceRow{
			ID:          ev.ID,
			WorkItemID:  strings.TrimSpace(ev.WorkItemID),
			CandidateID: strings.TrimSpace(ev.CandidateID),
			TreeSHA:     strings.TrimSpace(ev.TreeSHA),
			Kind:        strings.TrimSpace(ev.Kind),
			Payload:     mustJSON(ev),
			Created:     &cr,
			Updated:     &up,
		}
		if err := tx.Save(&row).Error; err != nil {
			return err
		}
		saved = candidateEvidenceFromRow(row)
		return nil
	})
	return saved, err
}

func (r *WorkItemsRepo) ListCandidateEvidences(workItemID, candID string) ([]domain.CandidateEvidence, error) {
	q := r.DB.Where("work_item_id = ?", strings.TrimSpace(workItemID))
	if strings.TrimSpace(candID) != "" {
		q = q.Where("candidate_id = ?", strings.TrimSpace(candID))
	}
	var rows []workItemCandidateEvidenceRow
	if err := q.Order("updated_at DESC, id DESC").Find(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]domain.CandidateEvidence, 0, len(rows))
	for _, row := range rows {
		out = append(out, candidateEvidenceFromRow(row))
	}
	return out, nil
}

func (r *WorkItemsRepo) GetCandidateEvidenceByKind(workItemID, candID, kind string) (domain.CandidateEvidence, bool, error) {
	var row workItemCandidateEvidenceRow
	err := r.DB.Where("work_item_id = ? AND candidate_id = ? AND kind = ?", strings.TrimSpace(workItemID), strings.TrimSpace(candID), strings.TrimSpace(kind)).
		Order("updated_at DESC").Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return domain.CandidateEvidence{}, false, nil
	}
	if err != nil {
		return domain.CandidateEvidence{}, false, err
	}
	return candidateEvidenceFromRow(row), true, nil
}

// WithTx returns a transaction-scoped WorkItemsRepo so callbacks executed inside
// gorm.DB.Transaction can read/write safely without acquiring a second pool connection.
func (r *WorkItemsRepo) WithTx(tx *gorm.DB) *WorkItemsRepo {
	if tx == nil {
		return r
	}
	td := &deps{DB: tx}
	return &WorkItemsRepo{deps: td, projects: &ProjectsRepo{deps: td}}
}

func (r *WorkItemsRepo) ProjectByID(id string) (domain.Project, bool) {
	if r.projects != nil {
		return r.projects.Project(id)
	}
	return (&ProjectsRepo{deps: r.deps}).Project(id)
}

func (r *WorkItemsRepo) UserDisplayName(userID int64) string {
	if userID <= 0 {
		return ""
	}
	u, ok := (&UsersRepo{deps: r.deps}).User(userID)
	if !ok {
		return ""
	}
	if strings.TrimSpace(u.ChineseName) != "" {
		return strings.TrimSpace(u.ChineseName)
	}
	return strings.TrimSpace(u.LoginName)
}
