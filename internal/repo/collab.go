package repo

import (
	"agentflow/internal/domain"
	"encoding/json"
	"errors"
	"fmt"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"strings"
	"time"
)

type CollabRepo struct{ *deps }

// SQLite returns MAX(datetime) as text, while MySQL returns time.Time.
type activityTime time.Time

func (a *activityTime) Scan(value any) error {
	switch v := value.(type) {
	case time.Time:
		*a = activityTime(v)
	case []byte:
		return a.Scan(string(v))
	case string:
		for _, layout := range []string{time.RFC3339Nano, "2006-01-02 15:04:05Z07:00", "2006-01-02 15:04:05"} {
			if parsed, err := time.Parse(layout, v); err == nil {
				*a = activityTime(parsed)
				return nil
			}
		}
		return fmt.Errorf("invalid activity time %q", v)
	default:
		return fmt.Errorf("unexpected activity time %T", value)
	}
	return nil
}

func collabTopicFromRow(r collabTopicRow) domain.CollabTopic {
	ctxVer := r.ContextVersion
	if ctxVer <= 0 {
		ctxVer = 1
	}
	v := domain.CollabTopic{
		LastActivityAt: r.UpdatedAt, ID: r.ID, ProjectID: r.ProjectID, RepositoryID: r.RepositoryID,
		LinkedIssueID: r.LinkedIssueID, SourceIssueExplicit: r.SourceIssueExplicit, SourceIssueVersion: r.SourceIssueVersion,
		AssigneeUserID: r.AssigneeUserID, AssigneeName: r.AssigneeName,
		ReviewerUserID: r.ReviewerUserID, ReviewerName: r.ReviewerName,
		SignerUserID: r.SignerUserID, SignerName: r.SignerName,
		SourceRef: r.SourceRef, ExecutorDeviceID: r.ExecutorDeviceID, ExecutorDeviceName: r.ExecutorDeviceName,
		ExecutorTool: r.ExecutorTool, BoundWorkspaceID: r.BoundWorkspaceID, ActiveRunID: r.ActiveRunID,
		ActiveRound: r.ActiveRound, ContextVersion: ctxVer, AcceptanceCriteria: r.AcceptanceCriteria,
		VerifyCmd: r.VerifyCmd, MaxAttempts: r.MaxAttempts, MaxDurationSec: r.MaxDurationSec,
		Slug: r.Slug, Title: r.Title, Status: r.Status, DocMarkdown: r.DocMarkdown, BaseBranch: r.BaseBranch,
		HeadCommitSHA: r.HeadCommitSHA, DocRepoPath: r.DocRepoPath, MetricsJSON: r.MetricsJSON,
		CreatedBy: r.CreatedBy, UpdatedBy: r.UpdatedBy, CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt,
	}
	return v
}
func collabTopicToRow(v domain.CollabTopic) collabTopicRow {
	if v.ContextVersion <= 0 {
		v.ContextVersion = 1
	}
	r := collabTopicRow{
		ID: v.ID, ProjectID: v.ProjectID, RepositoryID: v.RepositoryID,
		LinkedIssueID: v.LinkedIssueID, SourceIssueExplicit: v.SourceIssueExplicit, SourceIssueVersion: v.SourceIssueVersion,
		AssigneeUserID: v.AssigneeUserID, AssigneeName: v.AssigneeName,
		ReviewerUserID: v.ReviewerUserID, ReviewerName: v.ReviewerName,
		SignerUserID: v.SignerUserID, SignerName: v.SignerName,
		SourceRef: v.SourceRef, ExecutorDeviceID: v.ExecutorDeviceID, ExecutorDeviceName: v.ExecutorDeviceName,
		ExecutorTool: v.ExecutorTool, BoundWorkspaceID: v.BoundWorkspaceID, ActiveRunID: v.ActiveRunID,
		ActiveRound: v.ActiveRound, ContextVersion: v.ContextVersion, AcceptanceCriteria: v.AcceptanceCriteria,
		VerifyCmd: v.VerifyCmd, MaxAttempts: v.MaxAttempts, MaxDurationSec: v.MaxDurationSec,
		Slug: v.Slug, Title: v.Title, Status: v.Status, DocMarkdown: v.DocMarkdown, BaseBranch: v.BaseBranch,
		HeadCommitSHA: v.HeadCommitSHA, DocRepoPath: v.DocRepoPath, MetricsJSON: v.MetricsJSON,
		CreatedBy: v.CreatedBy, UpdatedBy: v.UpdatedBy, CreatedAt: v.CreatedAt, UpdatedAt: v.UpdatedAt,
	}
	return r
}
func (r *CollabRepo) ListCollabTopics(projectID string) ([]domain.CollabTopic, error) {
	return r.collabTopics(projectID, false)
}
func (r *CollabRepo) CollabTopicDigests(projectID string) ([]domain.CollabTopic, error) {
	return r.collabTopics(projectID, true)
}
func (r *CollabRepo) collabTopics(projectID string, digest bool) ([]domain.CollabTopic, error) {
	q := r.DB
	if digest {
		q = q.Select("id, project_id, status, updated_at, context_version, active_round")
	}
	if projectID != "" {
		q = q.Where("project_id = ?", projectID)
	}
	var rows []collabTopicRow
	if err := q.Order("created_at ASC, id ASC").Find(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]domain.CollabTopic, 0, len(rows))
	for _, r := range rows {
		v := collabTopicFromRow(r)
		out = append(out, v)
	}
	if len(out) > 0 {
		ids := make([]string, len(out))
		for i := range out {
			ids[i] = out[i].ID
		}
		type counts struct {
			TopicID string
			Total   int64
			Audits  int64
			LastAt  activityTime `gorm:"type:datetime"`
		}
		var sources, entries []counts
		if err := r.DB.Model(&collabSourceRow{}).Select("topic_id, SUM(CASE WHEN caption LIKE 'artifact:%' THEN 0 ELSE 1 END) AS total, MAX(created_at) AS last_at").Where("topic_id IN ?", ids).Group("topic_id").Scan(&sources).Error; err != nil {
			return nil, err
		}
		if err := r.DB.Model(&collabEntryRow{}).Select("topic_id, COUNT(*) AS total, SUM(CASE WHEN kind IN ('ai_audit','ai_review') THEN 1 ELSE 0 END) AS audits, MAX(updated_at) AS last_at").Where("topic_id IN ?", ids).Group("topic_id").Scan(&entries).Error; err != nil {
			return nil, err
		}
		sm, em := map[string]counts{}, map[string]counts{}
		for _, c := range sources {
			sm[c.TopicID] = c
		}
		for _, c := range entries {
			em[c.TopicID] = c
		}
		for i := range out {
			for _, at := range []time.Time{time.Time(sm[out[i].ID].LastAt), time.Time(em[out[i].ID].LastAt)} {
				if at.After(out[i].LastActivityAt) {
					out[i].LastActivityAt = at
				}
			}
			out[i].SourceCount = sm[out[i].ID].Total
			out[i].EntryCount = em[out[i].ID].Total
			out[i].AuditCount = em[out[i].ID].Audits
		}
	}
	return out, nil
}
func (r *CollabRepo) GetCollabTopic(id string) (domain.CollabTopic, bool, error) {
	var row collabTopicRow
	err := r.DB.Where("id = ?", id).Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return domain.CollabTopic{}, false, nil
	}
	if err != nil {
		return domain.CollabTopic{}, false, err
	}
	return collabTopicFromRow(row), true, nil
}
func (r *CollabRepo) CreateCollabTopic(v domain.CollabTopic) (domain.CollabTopic, error) {
	v.CreatedAt = time.Now().UTC()
	v.UpdatedAt = time.Now().UTC().Truncate(time.Millisecond)
	v.LastActivityAt = v.UpdatedAt
	row := collabTopicToRow(v)
	err := r.DB.Create(&row).Error
	return v, err
}
func (r *CollabRepo) UpdateCollabTopic(v domain.CollabTopic) (domain.CollabTopic, error) {
	// Studio compares millisecond revisions. Even adjacent saves must advance.
	next := v.UpdatedAt.Truncate(time.Millisecond).Add(time.Millisecond)
	v.UpdatedAt = time.Now().UTC().Truncate(time.Millisecond)
	if v.UpdatedAt.Before(next) {
		v.UpdatedAt = next
	}
	v.LastActivityAt = v.UpdatedAt
	row := collabTopicToRow(v)
	err := r.DB.Model(&row).Select("*").Omit("created_at").UpdateColumns(&row).Error
	return v, err
}
func collabSourceFromRow(r collabSourceRow) domain.CollabSource {
	status := r.Status
	if status == "" {
		status = "ready"
	}
	v := domain.CollabSource{ID: r.ID, TopicID: r.TopicID, FileName: r.FileName, MimeType: r.MimeType, MediaKind: r.MediaKind, Status: status, DerivedText: r.DerivedText, SHA256: r.SHA256, SizeBytes: r.SizeBytes, StoragePath: r.StoragePath, RepoRelativePath: r.RepoRelativePath, Caption: r.Caption, UploadedBy: r.UploadedBy, CreatedAt: r.CreatedAt}
	return v
}
func collabSourceToRow(v domain.CollabSource) collabSourceRow {
	r := collabSourceRow{ID: v.ID, TopicID: v.TopicID, FileName: v.FileName, MimeType: v.MimeType, MediaKind: v.MediaKind, Status: v.Status, DerivedText: v.DerivedText, SHA256: v.SHA256, SizeBytes: v.SizeBytes, StoragePath: v.StoragePath, RepoRelativePath: v.RepoRelativePath, Caption: v.Caption, UploadedBy: v.UploadedBy, CreatedAt: v.CreatedAt}
	return r
}
func (r *CollabRepo) ListCollabSources(topicID string) ([]domain.CollabSource, error) {
	q := r.DB.Where("topic_id = ?", topicID)
	var rows []collabSourceRow
	if err := q.Order("created_at ASC, id ASC").Find(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]domain.CollabSource, 0, len(rows))
	for _, r := range rows {
		v := collabSourceFromRow(r)
		out = append(out, v)
	}
	return out, nil
}
func (r *CollabRepo) GetCollabSource(topicID, id string) (domain.CollabSource, bool, error) {
	var row collabSourceRow
	err := r.DB.Where("topic_id = ? AND id = ?", topicID, id).Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return domain.CollabSource{}, false, nil
	}
	if err != nil {
		return domain.CollabSource{}, false, err
	}
	return collabSourceFromRow(row), true, nil
}
func (r *CollabRepo) CreateCollabSource(v domain.CollabSource) (domain.CollabSource, error) {
	v.CreatedAt = time.Now().UTC()
	row := collabSourceToRow(v)
	err := r.DB.Create(&row).Error
	return v, err
}
func collabEntryFromRow(r collabEntryRow) (domain.CollabEntry, error) {
	v := domain.CollabEntry{ID: r.ID, TopicID: r.TopicID, ParentEntryID: r.ParentEntryID, MetaJSON: r.MetaJSON, Stance: r.Stance, Kind: r.Kind, AuthorName: r.AuthorName, AuthorKind: r.AuthorKind, AgentName: r.AgentName, CommitSHA: r.CommitSHA, Summary: r.Summary, BodyMarkdown: r.BodyMarkdown, SessionTranscript: r.SessionTranscript, DroppedAt: r.DroppedAt, DroppedBy: r.DroppedBy, CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt}
	if err := json.Unmarshal([]byte(r.ItemsJSON), &v.Items); err != nil {
		return v, err
	}
	if v.Items == nil {
		v.Items = []domain.CollabAuditItem{}
	}
	return v, nil
}
func collabEntryToRow(v domain.CollabEntry) (collabEntryRow, error) {
	r := collabEntryRow{ID: v.ID, TopicID: v.TopicID, ParentEntryID: v.ParentEntryID, MetaJSON: v.MetaJSON, Stance: v.Stance, Kind: v.Kind, AuthorName: v.AuthorName, AuthorKind: v.AuthorKind, AgentName: v.AgentName, CommitSHA: v.CommitSHA, Summary: v.Summary, BodyMarkdown: v.BodyMarkdown, SessionTranscript: v.SessionTranscript, DroppedAt: v.DroppedAt, DroppedBy: v.DroppedBy, CreatedAt: v.CreatedAt, UpdatedAt: v.UpdatedAt}
	if v.Items == nil {
		v.Items = []domain.CollabAuditItem{}
	}
	b, err := json.Marshal(v.Items)
	if err != nil {
		return r, err
	}
	r.ItemsJSON = string(b)
	return r, nil
}
func (r *CollabRepo) ListCollabEntries(topicID string) ([]domain.CollabEntry, error) {
	q := r.DB.Where("topic_id = ?", topicID)
	var rows []collabEntryRow
	if err := q.Order("created_at ASC, id ASC").Find(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]domain.CollabEntry, 0, len(rows))
	for _, r := range rows {
		v, err := collabEntryFromRow(r)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, nil
}
func (r *CollabRepo) GetCollabEntry(topicID, id string) (domain.CollabEntry, bool, error) {
	var row collabEntryRow
	err := r.DB.Where("topic_id = ? AND id = ?", topicID, id).Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return domain.CollabEntry{}, false, nil
	}
	if err != nil {
		return domain.CollabEntry{}, false, err
	}
	v, err := collabEntryFromRow(row)
	return v, err == nil, err
}
func (r *CollabRepo) CreateCollabEntry(v domain.CollabEntry) (domain.CollabEntry, error) {
	v.CreatedAt = time.Now().UTC()
	v.UpdatedAt = time.Now().UTC()
	row, err := collabEntryToRow(v)
	if err != nil {
		return v, err
	}
	err = r.DB.Create(&row).Error
	return v, err
}
func (r *CollabRepo) UpdateCollabEntry(v domain.CollabEntry) (domain.CollabEntry, error) {
	v.UpdatedAt = time.Now().UTC()
	row, err := collabEntryToRow(v)
	if err != nil {
		return v, err
	}
	err = r.DB.Model(&row).Select("*").Omit("created_at").Updates(&row).Error
	return v, err
}
func (r *CollabRepo) DeleteCollabTopic(id string) error {
	return r.DB.Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("topic_id = ?", id).Delete(&collabSourceRow{}).Error; err != nil {
			return err
		}
		if err := tx.Where("topic_id = ?", id).Delete(&collabEntryRow{}).Error; err != nil {
			return err
		}
		if err := tx.Where("topic_id = ?", id).Delete(&collabCommandRow{}).Error; err != nil {
			return err
		}
		if err := tx.Where("topic_id = ?", id).Delete(&collabSourceBindingRow{}).Error; err != nil {
			return err
		}
		if err := tx.Where("topic_id = ?", id).Delete(&collabCreateRequestRow{}).Error; err != nil {
			return err
		}
		if err := tx.Where("topic_id = ?", id).Delete(&collabPrivateNoteRow{}).Error; err != nil {
			return err
		}
		return tx.Where("id = ?", id).Delete(&collabTopicRow{}).Error
	})
}
func (r *CollabRepo) DeleteCollabSource(topicID, sourceID string) error {
	return r.DB.Where("topic_id = ? AND id = ?", topicID, sourceID).Delete(&collabSourceRow{}).Error
}

func (r *CollabRepo) CreateCollabDispatchRun(v domain.CollabDispatchRun) (domain.CollabDispatchRun, error) {
	now := time.Now().UTC()
	if v.CreatedAt.IsZero() {
		v.CreatedAt = now
	}
	v.UpdatedAt = now
	if v.Status == "" {
		v.Status = v.Verdict
	}
	if v.RuleRefsJSON == "" && len(v.RuleRefs) > 0 {
		if raw, err := json.Marshal(v.RuleRefs); err == nil {
			v.RuleRefsJSON = string(raw)
		}
	}
	row := dispatchToRow(v)
	return dispatchFromRow(row), r.DB.Create(&row).Error
}

func (r *CollabRepo) ListCollabDispatchRuns(topicID string, limit int) ([]domain.CollabDispatchRun, error) {
	if topicID == "" {
		return r.listCollabDispatchRuns(nil, limit)
	}
	return r.listCollabDispatchRuns([]string{topicID}, limit)
}
func (r *CollabRepo) ListCollabDispatchRunsForTopics(ids []string, limit int) ([]domain.CollabDispatchRun, error) {
	if len(ids) == 0 {
		return []domain.CollabDispatchRun{}, nil
	}
	return r.listCollabDispatchRuns(ids, limit)
}
func (r *CollabRepo) listCollabDispatchRuns(ids []string, limit int) ([]domain.CollabDispatchRun, error) {
	q := r.DB.Model(&collabDispatchRunRow{}).Order("round DESC, updated_at DESC, created_at DESC, id DESC")
	if len(ids) > 0 {
		q = q.Where("topic_id IN ?", ids)
	}
	if limit > 0 {
		q = q.Limit(limit)
	}
	var rows []collabDispatchRunRow
	if err := q.Find(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]domain.CollabDispatchRun, 0, len(rows))
	for _, r := range rows {
		out = append(out, dispatchFromRow(r))
	}
	return out, nil
}

func (r *CollabRepo) CreateCollabIntervention(v domain.CollabIntervention) (domain.CollabIntervention, error) {
	v.CreatedAt = time.Now().UTC()
	row := collabInterventionRow{
		ID: v.ID, TopicID: v.TopicID, EntryID: v.EntryID, Kind: v.Kind, GapTag: v.GapTag,
		Summary: v.Summary, ActorName: v.ActorName, Resolved: v.Resolved, CreatedAt: v.CreatedAt,
	}
	return v, r.DB.Create(&row).Error
}

func (r *CollabRepo) ListCollabInterventions(topicID string, limit int) ([]domain.CollabIntervention, error) {
	if topicID == "" {
		return r.listCollabInterventions(nil, limit)
	}
	return r.listCollabInterventions([]string{topicID}, limit)
}
func (r *CollabRepo) ListCollabInterventionsForTopics(ids []string, limit int) ([]domain.CollabIntervention, error) {
	if len(ids) == 0 {
		return []domain.CollabIntervention{}, nil
	}
	return r.listCollabInterventions(ids, limit)
}
func (r *CollabRepo) listCollabInterventions(ids []string, limit int) ([]domain.CollabIntervention, error) {
	q := r.DB.Model(&collabInterventionRow{}).Order("created_at DESC")
	if len(ids) > 0 {
		q = q.Where("topic_id IN ?", ids)
	}
	if limit > 0 {
		q = q.Limit(limit)
	}
	var rows []collabInterventionRow
	if err := q.Find(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]domain.CollabIntervention, 0, len(rows))
	for _, r := range rows {
		out = append(out, domain.CollabIntervention{
			ID: r.ID, TopicID: r.TopicID, EntryID: r.EntryID, Kind: r.Kind, GapTag: r.GapTag,
			Summary: r.Summary, ActorName: r.ActorName, Resolved: r.Resolved, CreatedAt: r.CreatedAt,
		})
	}
	return out, nil
}

// WithCollabTopicLock serializes delivery writes without changing the document revision.
func WithCollabTopicLock(s *Store, topicID string, write func(*Store) error) error {
	return s.DB.Transaction(func(tx *gorm.DB) error {
		var topic collabTopicRow
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Select("id").Where("id = ?", topicID).Take(&topic).Error; err != nil {
			return err
		}
		return write(newStore(tx))
	})
}

func dispatchToRow(v domain.CollabDispatchRun) collabDispatchRunRow {
	return collabDispatchRunRow{
		RequestID: v.RequestID, TargetDevice: v.TargetDevice, TargetDeviceName: v.TargetDeviceName,
		InstanceID: v.InstanceID, LeaseID: v.LeaseID, ThreadID: v.ThreadID, Round: v.Round,
		Status: v.Status, ContextVersion: v.ContextVersion, AdoptedContextVersion: v.AdoptedContextVersion,
		RuleRefsJSON: v.RuleRefsJSON, CandidateID: v.CandidateID, LinkedIssueID: v.LinkedIssueID,
		Summary: v.Summary, LastError: v.LastError, UpdatedAt: v.UpdatedAt,
		ID: v.ID, TopicID: v.TopicID, BuilderModel: v.BuilderModel, BuilderFamily: v.BuilderFamily,
		ReviewerModel: v.ReviewerModel, ReviewerFamily: v.ReviewerFamily, Heterogeneous: v.Heterogeneous,
		Attempt: v.Attempt, Verdict: v.Verdict, GapTag: v.GapTag, CreatedBy: v.CreatedBy, CreatedAt: v.CreatedAt,
	}
}

func dispatchFromRow(r collabDispatchRunRow) domain.CollabDispatchRun {
	out := domain.CollabDispatchRun{
		RequestID: r.RequestID, TargetDevice: r.TargetDevice, TargetDeviceName: r.TargetDeviceName,
		InstanceID: r.InstanceID, LeaseID: r.LeaseID, ThreadID: r.ThreadID, Round: r.Round,
		Status: r.Status, ContextVersion: r.ContextVersion, AdoptedContextVersion: r.AdoptedContextVersion,
		RuleRefsJSON: r.RuleRefsJSON, CandidateID: r.CandidateID, LinkedIssueID: r.LinkedIssueID,
		Summary: r.Summary, LastError: r.LastError, UpdatedAt: r.UpdatedAt,
		ID: r.ID, TopicID: r.TopicID, BuilderModel: r.BuilderModel, BuilderFamily: r.BuilderFamily,
		ReviewerModel: r.ReviewerModel, ReviewerFamily: r.ReviewerFamily, Heterogeneous: r.Heterogeneous,
		Attempt: r.Attempt, Verdict: r.Verdict, GapTag: r.GapTag, CreatedBy: r.CreatedBy, CreatedAt: r.CreatedAt,
	}
	if out.Status == "" {
		out.Status = out.Verdict
	}
	if out.UpdatedAt.IsZero() {
		out.UpdatedAt = out.CreatedAt
	}
	if strings.TrimSpace(out.RuleRefsJSON) != "" {
		_ = json.Unmarshal([]byte(out.RuleRefsJSON), &out.RuleRefs)
	}
	return out
}

func (r *CollabRepo) CollabDispatchByRequest(topicID, requestID string) (domain.CollabDispatchRun, bool, error) {
	var row collabDispatchRunRow
	err := r.DB.Where("topic_id = ? AND request_id = ?", topicID, requestID).Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return domain.CollabDispatchRun{}, false, nil
	}
	return dispatchFromRow(row), err == nil, err
}
func (r *CollabRepo) MaxCollabDispatchAttempt(topicID string) (int, error) {
	var n int
	err := r.DB.Model(&collabDispatchRunRow{}).Select("COALESCE(MAX(attempt),0)").Where("topic_id = ?", topicID).Scan(&n).Error
	return n, err
}
func (r *CollabRepo) CountCollabSourcesByStoragePath(path string) (int64, error) {
	var n int64
	err := r.DB.Model(&collabSourceRow{}).Where("storage_path = ?", path).Count(&n).Error
	return n, err
}

// Search needs entry-only matches and consensus order, but no transcripts or metadata.
func (r *CollabRepo) CollabSearchEntries(ids []string) (map[string][]domain.CollabEntry, error) {
	out := make(map[string][]domain.CollabEntry)
	if len(ids) == 0 {
		return out, nil
	}
	var rows []collabEntryRow
	err := r.DB.Select("topic_id, stance, summary, body_markdown").Where("topic_id IN ? AND kind <> ?", ids, "takeover_request").Order("created_at ASC, id ASC").Find(&rows).Error
	for _, row := range rows {
		out[row.TopicID] = append(out[row.TopicID], domain.CollabEntry{Stance: row.Stance, Summary: row.Summary, BodyMarkdown: row.BodyMarkdown})
	}
	return out, err
}

// CollabMatchingEntryTopics prefilters discussion-only hits without fetching
// entry bodies for every topic. The caller applies the full textmatch score.
func (r *CollabRepo) CollabMatchingEntryTopics(ids, tokens []string, limit int) ([]string, error) {
	if len(ids) == 0 || len(tokens) == 0 || limit <= 0 {
		return nil, nil
	}
	predicates := make([]string, 0, len(tokens))
	args := make([]any, 0, len(tokens)*2)
	for _, token := range tokens {
		predicates = append(predicates, "INSTR(LOWER(summary), ?) > 0 OR INSTR(LOWER(body_markdown), ?) > 0")
		args = append(args, token, token)
	}
	var hits []string
	err := r.DB.Model(&collabEntryRow{}).Where("topic_id IN ? AND kind <> ?", ids, "takeover_request").Where(strings.Join(predicates, " OR "), args...).Group("topic_id").Order("MAX(updated_at) DESC, topic_id").Limit(limit).Pluck("topic_id", &hits).Error
	return hits, err
}
