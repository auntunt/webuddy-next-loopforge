package httpapi

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/repo"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

// formalReviewCreationEnabled allows staged rollout of creating new
// reviewer-gated work requests via WEBUDDY_FORMAL_REVIEW_CREATE (defaults to
// enabled). Even when set to "0"/"false", any in-progress topic that ALREADY
// has ReviewerUserID > 0 continues enforcing formal review strictly.
func formalReviewCreationEnabled() bool {
	v := strings.TrimSpace(strings.ToLower(os.Getenv("WEBUDDY_FORMAL_REVIEW_CREATE")))
	return v != "0" && v != "false" && v != "off"
}

type recordTopicReviewInput struct {
	RequestID                string `json:"requestId"`
	CandidateID              string `json:"candidateId"`
	Decision                 string `json:"decision"` // approved
	Note                     string `json:"note"`
	ExpectedContextVersion   int    `json:"expectedContextVersion,omitempty"`
	ExpectedDecisionRevision int    `json:"expectedDecisionRevision,omitempty"`
	ExpectedRound            int    `json:"expectedRound,omitempty"`
}

func (h *collabHandlers) evaluateFormalReviewInStore(
	store *repo.Store,
	t domain.CollabTopic,
	entries []domain.CollabEntry,
	curCand *domain.DeliveryCandidateView,
	artifacts []CollabArtifactView,
) *CollabFormalReviewSummary {
	if t.ReviewerUserID <= 0 {
		return nil
	}
	reviewerName := nonEmptyStr(strings.TrimSpace(t.ReviewerName), lookupUserDisplayNameInStore(store, t.ReviewerUserID))
	summary := &CollabFormalReviewSummary{
		Status:         "pending",
		ReviewerUserID: t.ReviewerUserID,
		ReviewerName:   reviewerName,
		Required:       true,
	}
	if curCand == nil {
		return summary
	}
	summary.CandidateID = curCand.ID
	summary.VersionLabel = curCand.VersionLabel
	summary.Round = curCand.Round

	rev, found, err := store.LatestCollabTopicReviewForCandidate(t.ID, curCand.ID)
	if err != nil || !found {
		return summary
	}
	summary.ID = rev.ID
	summary.ReviewerUserID = rev.ReviewerUserID
	summary.ReviewerName = nonEmptyStr(rev.ReviewerName, reviewerName)
	summary.Note = rev.Note
	summary.FileDigest = rev.FileDigest
	summary.ReviewedAt = rev.CreatedAt

	if rev.Decision != "approved" {
		summary.Status = "returned"
		summary.Valid = false
		return summary
	}

	// Strictly validate that nothing invalidated this approval since it was recorded.
	curDecRev, _ := formalDecisionRevision(entries)
	curDigest := candidateArtifactsDigest(artifacts, curCand.DeliveryCandidate)
	invalidate := func(reason string) *CollabFormalReviewSummary {
		summary.Status = "invalidated"
		summary.Valid = false
		summary.InvalidReason = reason
		return summary
	}

	if curCand.InvalidatedByCandidateID != "" || curCand.LatestStage == domain.AcceptanceStageReturned {
		return invalidate("当前交付候选已被替换或退回，旧复核结论已失效")
	}
	if rev.ReviewerUserID != t.ReviewerUserID {
		return invalidate("复核人已变更，需由新指定复核人重新复核")
	}
	if authRequired() && !userCanAccessProjectMemberInStore(store, t.ProjectID, rev.ReviewerUserID, false) {
		return invalidate("原复核人已无当前项目权限，旧复核结论已失效")
	}
	if rev.ContextVersion != max(1, t.ContextVersion) {
		return invalidate("需求正文或要求版本已更新，旧复核结论已失效")
	}
	if rev.DecisionRevision != curDecRev {
		return invalidate("议题正式决议已变更，旧复核结论已失效")
	}
	if strings.TrimSpace(rev.RepositoryID) != strings.TrimSpace(t.RepositoryID) ||
		strings.TrimSpace(rev.BaseBranch) != strings.TrimSpace(t.BaseBranch) ||
		strings.TrimSpace(rev.HeadCommitSHA) != strings.TrimSpace(t.HeadCommitSHA) ||
		strings.TrimSpace(rev.BoundWorkspaceID) != strings.TrimSpace(t.BoundWorkspaceID) {
		return invalidate("执行仓库、分支、基线提交或工作区绑定已变更，旧复核结论已失效")
	}
	if rev.FileDigest != "" && curDigest != "" && rev.FileDigest != curDigest {
		return invalidate("产物文件内容摘要已变化，旧复核结论已失效")
	}
	if curCand.Stale || curCand.NeedsReverify {
		return invalidate(nonEmptyStr(curCand.ReverifyReason, "当前候选已过期需复验，旧复核结论已失效"))
	}

	summary.Status = "approved"
	summary.Valid = true
	return summary
}

func (h *collabHandlers) evaluateFormalReviewForCandidate(
	t domain.CollabTopic,
	entries []domain.CollabEntry,
	curCand *domain.DeliveryCandidateView,
	artifacts []CollabArtifactView,
) *CollabFormalReviewSummary {
	return h.evaluateFormalReviewInStore(h.repo, t, entries, curCand, artifacts)
}

// POST /api/collab/topics/:id/reviews
// Records a formal, auditable review conclusion by the designated reviewer for
// a specific candidate version. Passing review NEVER auto-triggers signoff.
func (h *collabHandlers) recordReview(c *gin.Context) {
	id := strings.TrimSpace(c.Param("id"))
	t, ok, err := h.repo.GetCollabTopic(id)
	if err != nil {
		collabError(c, 500, err)
		return
	}
	if !ok {
		collabError(c, 404, errors.New("topic not found"))
		return
	}
	// Reviewer only needs current project membership (not necessarily admin/owner)
	// plus explicit designation as topic.ReviewerUserID.
	if t.ProjectID != "" && !h.requireProjectReader(c, t.ProjectID) {
		return
	}
	var in recordTopicReviewInput
	if err := c.ShouldBindJSON(&in); err != nil {
		collabError(c, 400, err)
		return
	}
	if !validCollabInput(c, in.Note) {
		return
	}
	candID := strings.TrimSpace(in.CandidateID)
	decision := strings.ToLower(strings.TrimSpace(in.Decision))
	if decision == "" {
		decision = "approved"
	}
	if candID == "" || decision != "approved" {
		collabErrorCode(c, 400, "invalid_input", errors.New("candidateId and decision=approved are required (use follow-up to return rework)"))
		return
	}
	reqID := strings.TrimSpace(in.RequestID)
	if reqID == "" {
		reqID = "rev_" + uuid.NewString()
	}
	actor := nonEmptyStr(h.actor(c), "复核人")
	actorUID := h.actorUserID(c)

	var saved domain.CollabTopicReview
	replay := false
	var verLabel string

	err = withCollabWrite(h.repo, t, func(tx *repo.Store, fresh domain.CollabTopic) error {
		if fresh.ReviewerUserID <= 0 {
			return &deliveryError{status: 400, code: "reviewer_not_configured", message: "当前议题未指定正式复核人"}
		}
		if authRequired() {
			if actorUID <= 0 || actorUID != fresh.ReviewerUserID {
				return &deliveryError{
					status:  403,
					code:    "forbidden",
					message: fmt.Sprintf("只有指定复核人（%s）可以提交复核结论，其他人不能代为复核", nonEmptyStr(fresh.ReviewerName, "指定复核人")),
				}
			}
			if !userCanAccessProjectMemberInStore(tx, fresh.ProjectID, actorUID, false) {
				return &deliveryError{status: 403, code: "forbidden", message: "你当前已无该项目的访问权限，不能提交复核结论"}
			}
		}
		if old, found, err := tx.FindCollabTopicReviewByRequest(t.ID, reqID); err != nil {
			return err
		} else if found {
			if old.CandidateID != candID || old.Decision != decision {
				return &deliveryError{status: 409, code: "review_request_conflict", message: "该复核请求编号已用于其他版本或结论"}
			}
			saved = old
			replay = true
			return nil
		}
		if fresh.Status == "resolved" {
			return &deliveryError{status: 409, code: "topic_already_resolved", message: "该议题已签收完成，无需再提交复核", current: &fresh}
		}
		entries, err := tx.ListCollabEntries(t.ID)
		if err != nil {
			return err
		}
		e, found, err := tx.GetCollabEntry(t.ID, candID)
		if err != nil {
			return err
		}
		if !found || e.Kind != domain.CollabEntryKindDeliveryCandidate {
			return &deliveryError{status: 404, code: "candidate_not_found", message: "未找到对应的交付候选"}
		}
		var cand domain.DeliveryCandidate
		if err := json.Unmarshal([]byte(e.MetaJSON), &cand); err != nil {
			return err
		}
		verLabel = cand.VersionLabel
		if cand.InvalidatedByCandidateID != "" {
			return &deliveryError{status: 409, code: "candidate_superseded", message: "该交付版本已被新版本替换，请核对最新版本后再复核", current: &fresh}
		}
		curCand, hasCur, curStage, _ := currentDeliveryCandidateState(entries)
		if hasCur && curCand.ID != cand.ID {
			return &deliveryError{status: 409, code: "candidate_not_current", message: "只能复核当前最新交付版本", current: &fresh}
		}
		if curStage == domain.AcceptanceStageReturned {
			return &deliveryError{status: 409, code: "candidate_returned", message: "该版本已退回重做，请等待新版本交付后再复核", current: &fresh}
		}
		if cand.VerificationStatus == domain.VerificationFailed {
			return &deliveryError{status: 422, code: "candidate_failed", message: "验证失败的版本不能复核通过"}
		}
		if cand.SourceKind == "loop_verified" && !cand.EvidenceComplete {
			return &deliveryError{status: 422, code: "evidence_incomplete", message: "本轮交付证据尚未齐全，暂不能复核通过"}
		}
		if cand.SourceKind == "loop_verified" {
			if !cand.ArtifactsComplete && (cand.ArtifactsOmittedCount > 0 || len(cand.RemoteDependencies) > 0 || len(cand.UnretrievableArtifacts) > 0) {
				omittedCnt := max(cand.ArtifactsOmittedCount, len(cand.UnretrievableArtifacts))
				if cand.PatchDownloadURL != "" && len(cand.UnretrievableArtifacts) > 0 {
					omittedCnt = len(cand.UnretrievableArtifacts)
				}
				return &deliveryError{
					status:  422,
					code:    "artifacts_incomplete",
					message: formatIncompleteArtifactsMessage(cand, "复核通过"),
					extra: map[string]any{
						"missingArtifacts":           cand.UnretrievableArtifacts,
						"artifactsOmittedCount":      max(1, omittedCnt),
						"artifactCompletenessReason": nonEmptyStr(cand.ArtifactCompletenessReason, "unpushed_commit"),
					},
				}
			}
			if missingDeps, withdrawn := verifyCandidateRemoteDependencies(tx, fresh, cand); withdrawn {
				candCopy := cand
				candCopy.ArtifactsComplete = false
				candCopy.ArtifactCompletenessReason = "unpushed_commit"
				if len(missingDeps) > 0 {
					candCopy.UnretrievableArtifacts = append([]string(nil), missingDeps...)
				}
				if len(candCopy.UnretrievableArtifacts) == 0 {
					candCopy.UnretrievableArtifacts = candidateRemoteDependentPaths(cand)
				}
				if candCopy.PatchDownloadURL != "" && len(candCopy.UnretrievableArtifacts) > 0 {
					candCopy.ArtifactsOmittedCount = len(candCopy.UnretrievableArtifacts)
				} else {
					candCopy.ArtifactsOmittedCount = max(candCopy.ArtifactsOmittedCount, len(candCopy.UnretrievableArtifacts))
				}
				return &deliveryError{
					status:  422,
					code:    "artifacts_incomplete",
					message: formatIncompleteArtifactsMessage(candCopy, "复核通过"),
					extra: map[string]any{
						"missingArtifacts":           candCopy.UnretrievableArtifacts,
						"artifactsOmittedCount":      max(1, candCopy.ArtifactsOmittedCount),
						"artifactCompletenessReason": "unpushed_commit",
					},
				}
			}
		}
		if in.ExpectedRound > 0 && fresh.ActiveRound > 0 && in.ExpectedRound != fresh.ActiveRound {
			return &deliveryError{status: 409, code: "round_conflict", message: fmt.Sprintf("当前轮次已更新至第 %d 轮，请刷新后核对最新版本", fresh.ActiveRound), current: &fresh}
		}
		if cand.Round > 0 && fresh.ActiveRound > 0 && cand.Round < fresh.ActiveRound {
			return &deliveryError{status: 409, code: "candidate_round_superseded", message: "已开启新一轮执行，不能复核旧轮次版本", current: &fresh}
		}
		if latestRun, hasLatest, rErr := tx.LatestCollabDispatchRun(t.ID); rErr == nil && hasLatest {
			if cand.Round > 0 && latestRun.Round > cand.Round {
				return &deliveryError{status: 409, code: "candidate_round_superseded", message: "已开启新一轮执行，不能复核旧轮次版本", current: &fresh}
			}
			if isActiveCollabRun(latestRun.Status) && (latestRun.Round > cand.Round || (latestRun.CandidateID != "" && latestRun.CandidateID != cand.ID)) {
				return &deliveryError{status: 409, code: "run_in_progress", message: "新一轮正在执行中，请等待新结果交付后再复核", current: &fresh}
			}
		}
		if in.ExpectedContextVersion > 0 && fresh.ContextVersion > 0 && in.ExpectedContextVersion != fresh.ContextVersion {
			return &deliveryError{status: 409, code: "candidate_stale", message: "需求正文已更新，请刷新按最新要求复核"}
		}
		curDecRev, _ := formalDecisionRevision(entries)
		if in.ExpectedDecisionRevision > 0 && curDecRev > in.ExpectedDecisionRevision {
			return &deliveryError{status: 409, code: "candidate_stale", message: "议题决议已更新，请刷新按最新决议复核"}
		}
		if reason := requirementDriftReason(fresh, entries, cand); reason != "" {
			return &deliveryError{status: 409, code: "candidate_stale", message: reason}
		}
		if reason := h.deliveryProvenanceMismatchReason(tx, fresh, cand); reason != "" {
			return &deliveryError{status: 409, code: "candidate_stale", message: reason}
		}
		if reason := h.ruleDriftReason(fresh, cand); reason != "" {
			return &deliveryError{status: 409, code: "candidate_stale", message: reason}
		}

		allSources, _ := tx.ListCollabSources(t.ID)
		sourceByID := make(map[string]domain.CollabSource, len(allSources))
		for _, src := range allSources {
			sourceByID[src.ID] = src
		}
		arts := h.buildCandidateArtifacts(t.ID, cand, sourceByID)
		digest := candidateArtifactsDigest(arts, cand)

		rec := domain.CollabTopicReview{
			ID:               "crev_" + uuid.NewString(),
			TopicID:          t.ID,
			CandidateID:      cand.ID,
			RequestID:        reqID,
			Round:            max(cand.Round, fresh.ActiveRound),
			Decision:         decision,
			ReviewerUserID:   actorUID,
			ReviewerName:     actor,
			ContextVersion:   max(1, fresh.ContextVersion),
			DecisionRevision: curDecRev,
			FileDigest:       digest,
			RepositoryID:     strings.TrimSpace(fresh.RepositoryID),
			BaseBranch:       strings.TrimSpace(fresh.BaseBranch),
			HeadCommitSHA:    strings.TrimSpace(fresh.HeadCommitSHA),
			BoundWorkspaceID: strings.TrimSpace(fresh.BoundWorkspaceID),
			Note:             strings.TrimSpace(in.Note),
			CreatedAt:        time.Now().UTC(),
		}
		created, err := tx.CreateCollabTopicReview(rec)
		if err != nil {
			return err
		}
		summaryText := fmt.Sprintf("复核通过 · %s", nonEmptyStr(cand.VersionLabel, cand.ID))
		bodyText := fmt.Sprintf("### %s\n\n复核人：%s", summaryText, actor)
		if rec.Note != "" {
			bodyText += "\n\n备注：" + rec.Note
		}
		if err := appendDeliveryEntry(tx, domain.CollabEntry{
			ID:            created.ID,
			TopicID:       t.ID,
			ParentEntryID: cand.ID,
			Kind:          domain.CollabEntryKindFormalReview,
			AuthorName:    actor,
			CommitSHA:     cand.CommitOrRef,
			Summary:       summaryText,
			BodyMarkdown:  bodyText,
		}, created); err != nil {
			return err
		}
		saved = created
		return nil
	})
	if err != nil {
		writeDeliveryResult(c, nil, err)
		return
	}
	if !replay {
		defaultEventHub.publish("collab_changed", t.ProjectID, t.ID)
		if t.LinkedIssueID != "" {
			defaultEventHub.publish("issue_changed", t.ProjectID, t.LinkedIssueID)
		}
		msg := fmt.Sprintf("【已复核】%s — %s 已复核通过 %s，待签收。", t.Title, saved.ReviewerName, nonEmptyStr(verLabel, "当前版本"))
		_, _ = h.enqueueCollabNotification(t, "review:"+saved.ID, "ready_for_acceptance", msg)
	}
	status := http.StatusCreated
	if replay {
		status = http.StatusOK
	}
	c.JSON(status, gin.H{
		"ok":       true,
		"replayed": replay,
		"review":   saved,
	})
}
