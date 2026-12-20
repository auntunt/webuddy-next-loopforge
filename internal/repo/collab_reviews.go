package repo

import (
	"agentflow/internal/domain"
	"errors"
	"strings"
	"time"

	"gorm.io/gorm"
)

func collabTopicReviewFromRow(r collabTopicReviewRow) domain.CollabTopicReview {
	return domain.CollabTopicReview{
		ID:               r.ID,
		TopicID:          r.TopicID,
		CandidateID:      r.CandidateID,
		RequestID:        r.RequestID,
		Round:            r.Round,
		Decision:         r.Decision,
		ReviewerUserID:   r.ReviewerUserID,
		ReviewerName:     r.ReviewerName,
		ContextVersion:   r.ContextVersion,
		DecisionRevision: r.DecisionRevision,
		FileDigest:       r.FileDigest,
		RepositoryID:     r.RepositoryID,
		BaseBranch:       r.BaseBranch,
		HeadCommitSHA:    r.HeadCommitSHA,
		BoundWorkspaceID: r.BoundWorkspaceID,
		Note:             r.Note,
		CreatedAt:        r.CreatedAt,
	}
}

func collabTopicReviewToRow(v domain.CollabTopicReview) collabTopicReviewRow {
	return collabTopicReviewRow{
		ID:               v.ID,
		TopicID:          v.TopicID,
		CandidateID:      v.CandidateID,
		RequestID:        v.RequestID,
		Round:            v.Round,
		Decision:         v.Decision,
		ReviewerUserID:   v.ReviewerUserID,
		ReviewerName:     v.ReviewerName,
		ContextVersion:   v.ContextVersion,
		DecisionRevision: v.DecisionRevision,
		FileDigest:       v.FileDigest,
		RepositoryID:     v.RepositoryID,
		BaseBranch:       v.BaseBranch,
		HeadCommitSHA:    v.HeadCommitSHA,
		BoundWorkspaceID: v.BoundWorkspaceID,
		Note:             v.Note,
		CreatedAt:        v.CreatedAt,
	}
}

func (r *CollabRepo) CreateCollabTopicReview(v domain.CollabTopicReview) (domain.CollabTopicReview, error) {
	if v.CreatedAt.IsZero() {
		v.CreatedAt = time.Now().UTC()
	}
	row := collabTopicReviewToRow(v)
	if err := r.DB.Create(&row).Error; err != nil {
		return domain.CollabTopicReview{}, err
	}
	return collabTopicReviewFromRow(row), nil
}

func (r *CollabRepo) FindCollabTopicReviewByRequest(topicID, requestID string) (domain.CollabTopicReview, bool, error) {
	reqID := strings.TrimSpace(requestID)
	if reqID == "" {
		return domain.CollabTopicReview{}, false, nil
	}
	var row collabTopicReviewRow
	err := r.DB.Where("topic_id = ? AND request_id = ?", strings.TrimSpace(topicID), reqID).Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return domain.CollabTopicReview{}, false, nil
	}
	if err != nil {
		return domain.CollabTopicReview{}, false, err
	}
	return collabTopicReviewFromRow(row), true, nil
}

func (r *CollabRepo) ListCollabTopicReviews(topicID string) ([]domain.CollabTopicReview, error) {
	var rows []collabTopicReviewRow
	if err := r.DB.Where("topic_id = ?", strings.TrimSpace(topicID)).Order("created_at ASC, id ASC").Find(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]domain.CollabTopicReview, 0, len(rows))
	for _, row := range rows {
		out = append(out, collabTopicReviewFromRow(row))
	}
	return out, nil
}

func (r *CollabRepo) LatestCollabTopicReviewForCandidate(topicID, candidateID string) (domain.CollabTopicReview, bool, error) {
	if strings.TrimSpace(topicID) == "" || strings.TrimSpace(candidateID) == "" {
		return domain.CollabTopicReview{}, false, nil
	}
	var row collabTopicReviewRow
	err := r.DB.Where("topic_id = ? AND candidate_id = ?", strings.TrimSpace(topicID), strings.TrimSpace(candidateID)).
		Order("created_at DESC, id DESC").Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return domain.CollabTopicReview{}, false, nil
	}
	if err != nil {
		return domain.CollabTopicReview{}, false, err
	}
	return collabTopicReviewFromRow(row), true, nil
}
