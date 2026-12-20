package httpapi

import (
	"agentflow/internal/domain"
	"strings"
)

// Stub implementation for PR 2; PR 3 replaces this with the full persistent
// POST /api/collab/topics/:id/reviews validation and invalidation engine.
func (h *collabHandlers) evaluateFormalReviewForCandidate(
	t domain.CollabTopic,
	_ []domain.CollabEntry,
	curCand *domain.DeliveryCandidateView,
	_ []CollabArtifactView,
) *CollabFormalReviewSummary {
	if t.ReviewerUserID <= 0 {
		return nil
	}
	reviewerName := nonEmptyStr(strings.TrimSpace(t.ReviewerName), h.lookupUserDisplayName(t.ReviewerUserID))
	summary := &CollabFormalReviewSummary{
		Status:         "pending",
		ReviewerUserID: t.ReviewerUserID,
		ReviewerName:   reviewerName,
		Required:       true,
	}
	if curCand != nil {
		summary.CandidateID = curCand.ID
		summary.VersionLabel = curCand.VersionLabel
		summary.Round = curCand.Round
	}
	return summary
}
