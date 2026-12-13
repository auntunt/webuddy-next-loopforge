package repo

import (
	"agentflow/internal/domain"
	"encoding/json"
	"errors"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"time"
)

func collabTopicFromRow(r collabTopicRow) domain.CollabTopic {
	v := domain.CollabTopic{ID: r.ID, ProjectID: r.ProjectID, RepositoryID: r.RepositoryID, Slug: r.Slug, Title: r.Title, Status: r.Status, DocMarkdown: r.DocMarkdown, BaseBranch: r.BaseBranch, HeadCommitSHA: r.HeadCommitSHA, DocRepoPath: r.DocRepoPath, MetricsJSON: r.MetricsJSON, CreatedBy: r.CreatedBy, UpdatedBy: r.UpdatedBy, CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt}
	return v
}
func collabTopicToRow(v domain.CollabTopic) collabTopicRow {
	r := collabTopicRow{ID: v.ID, ProjectID: v.ProjectID, RepositoryID: v.RepositoryID, Slug: v.Slug, Title: v.Title, Status: v.Status, DocMarkdown: v.DocMarkdown, BaseBranch: v.BaseBranch, HeadCommitSHA: v.HeadCommitSHA, DocRepoPath: v.DocRepoPath, MetricsJSON: v.MetricsJSON, CreatedBy: v.CreatedBy, UpdatedBy: v.UpdatedBy, CreatedAt: v.CreatedAt, UpdatedAt: v.UpdatedAt}
	return r
}
func (s *Store) ListCollabTopics(projectID string) ([]domain.CollabTopic, error) {
	q := s.DB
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
		}
		var sources, entries []counts
		if err := s.DB.Model(&collabSourceRow{}).Select("topic_id, COUNT(*) AS total").Where("topic_id IN ?", ids).Group("topic_id").Scan(&sources).Error; err != nil {
			return nil, err
		}
		if err := s.DB.Model(&collabEntryRow{}).Select("topic_id, COUNT(*) AS total, SUM(CASE WHEN kind = 'ai_audit' THEN 1 ELSE 0 END) AS audits").Where("topic_id IN ?", ids).Group("topic_id").Scan(&entries).Error; err != nil {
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
			out[i].SourceCount = sm[out[i].ID].Total
			out[i].EntryCount = em[out[i].ID].Total
			out[i].AuditCount = em[out[i].ID].Audits
		}
	}
	return out, nil
}
func (s *Store) GetCollabTopic(id string) (domain.CollabTopic, bool, error) {
	var row collabTopicRow
	err := s.DB.Where("id = ?", id).Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return domain.CollabTopic{}, false, nil
	}
	if err != nil {
		return domain.CollabTopic{}, false, err
	}
	return collabTopicFromRow(row), true, nil
}
func (s *Store) CreateCollabTopic(v domain.CollabTopic) (domain.CollabTopic, error) {
	v.CreatedAt = time.Now().UTC()
	v.UpdatedAt = time.Now().UTC()
	r := collabTopicToRow(v)
	err := s.DB.Create(&r).Error
	return v, err
}
func (s *Store) UpdateCollabTopic(v domain.CollabTopic) (domain.CollabTopic, error) {
	v.UpdatedAt = time.Now().UTC()
	r := collabTopicToRow(v)
	err := s.DB.Model(&r).Select("*").Omit("created_at").Updates(&r).Error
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
func (s *Store) ListCollabSources(topicID string) ([]domain.CollabSource, error) {
	q := s.DB.Where("topic_id = ?", topicID)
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
func (s *Store) GetCollabSource(topicID, id string) (domain.CollabSource, bool, error) {
	var row collabSourceRow
	err := s.DB.Where("topic_id = ? AND id = ?", topicID, id).Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return domain.CollabSource{}, false, nil
	}
	if err != nil {
		return domain.CollabSource{}, false, err
	}
	return collabSourceFromRow(row), true, nil
}
func (s *Store) CreateCollabSource(v domain.CollabSource) (domain.CollabSource, error) {
	v.CreatedAt = time.Now().UTC()
	r := collabSourceToRow(v)
	err := s.DB.Create(&r).Error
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
func (s *Store) ListCollabEntries(topicID string) ([]domain.CollabEntry, error) {
	q := s.DB.Where("topic_id = ?", topicID)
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
func (s *Store) GetCollabEntry(topicID, id string) (domain.CollabEntry, bool, error) {
	var row collabEntryRow
	err := s.DB.Where("topic_id = ? AND id = ?", topicID, id).Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return domain.CollabEntry{}, false, nil
	}
	if err != nil {
		return domain.CollabEntry{}, false, err
	}
	v, err := collabEntryFromRow(row)
	return v, err == nil, err
}
func (s *Store) CreateCollabEntry(v domain.CollabEntry) (domain.CollabEntry, error) {
	v.CreatedAt = time.Now().UTC()
	v.UpdatedAt = time.Now().UTC()
	r, err := collabEntryToRow(v)
	if err != nil {
		return v, err
	}
	err = s.DB.Create(&r).Error
	return v, err
}
func (s *Store) UpdateCollabEntry(v domain.CollabEntry) (domain.CollabEntry, error) {
	v.UpdatedAt = time.Now().UTC()
	r, err := collabEntryToRow(v)
	if err != nil {
		return v, err
	}
	err = s.DB.Model(&r).Select("*").Omit("created_at").Updates(&r).Error
	return v, err
}
func (s *Store) DeleteCollabTopic(id string) error {
	return s.DB.Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("topic_id = ?", id).Delete(&collabSourceRow{}).Error; err != nil {
			return err
		}
		if err := tx.Where("topic_id = ?", id).Delete(&collabEntryRow{}).Error; err != nil {
			return err
		}
		return tx.Where("id = ?", id).Delete(&collabTopicRow{}).Error
	})
}
func (s *Store) DeleteCollabSource(topicID, sourceID string) error {
	return s.DB.Where("topic_id = ? AND id = ?", topicID, sourceID).Delete(&collabSourceRow{}).Error
}

func (s *Store) CreateCollabDispatchRun(v domain.CollabDispatchRun) (domain.CollabDispatchRun, error) {
	v.CreatedAt = time.Now().UTC()
	r := collabDispatchRunRow{
		ID: v.ID, TopicID: v.TopicID, BuilderModel: v.BuilderModel, BuilderFamily: v.BuilderFamily,
		ReviewerModel: v.ReviewerModel, ReviewerFamily: v.ReviewerFamily, Heterogeneous: v.Heterogeneous,
		Attempt: v.Attempt, Verdict: v.Verdict, GapTag: v.GapTag, CreatedBy: v.CreatedBy, CreatedAt: v.CreatedAt,
	}
	return v, s.DB.Create(&r).Error
}

func (s *Store) ListCollabDispatchRuns(topicID string, limit int) ([]domain.CollabDispatchRun, error) {
	q := s.DB.Model(&collabDispatchRunRow{}).Order("created_at DESC")
	if topicID != "" {
		q = q.Where("topic_id = ?", topicID)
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
		out = append(out, domain.CollabDispatchRun{
			ID: r.ID, TopicID: r.TopicID, BuilderModel: r.BuilderModel, BuilderFamily: r.BuilderFamily,
			ReviewerModel: r.ReviewerModel, ReviewerFamily: r.ReviewerFamily, Heterogeneous: r.Heterogeneous,
			Attempt: r.Attempt, Verdict: r.Verdict, GapTag: r.GapTag, CreatedBy: r.CreatedBy, CreatedAt: r.CreatedAt,
		})
	}
	return out, nil
}

func (s *Store) CreateCollabIntervention(v domain.CollabIntervention) (domain.CollabIntervention, error) {
	v.CreatedAt = time.Now().UTC()
	r := collabInterventionRow{
		ID: v.ID, TopicID: v.TopicID, EntryID: v.EntryID, Kind: v.Kind, GapTag: v.GapTag,
		Summary: v.Summary, ActorName: v.ActorName, Resolved: v.Resolved, CreatedAt: v.CreatedAt,
	}
	return v, s.DB.Create(&r).Error
}

func (s *Store) ListCollabInterventions(topicID string, limit int) ([]domain.CollabIntervention, error) {
	q := s.DB.Model(&collabInterventionRow{}).Order("created_at DESC")
	if topicID != "" {
		q = q.Where("topic_id = ?", topicID)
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
