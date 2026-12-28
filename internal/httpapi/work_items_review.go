package httpapi

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"agentflow/internal/application"
	"agentflow/internal/auth"
	"agentflow/internal/domain"
	"agentflow/internal/repo"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

func (h *workItemsHandlers) isViewerInProjectOrTenant(projectID string, userID int64) bool {
	if userID <= 0 || h.repo == nil {
		return false
	}
	p, ok := h.repo.Project(strings.TrimSpace(projectID))
	if !ok {
		return false
	}
	if p.OwnerID != userID {
		for _, m := range p.Members {
			if m.UserID == userID && strings.EqualFold(strings.TrimSpace(m.Role), "viewer") {
				return true
			}
		}
	}
	tid := defaultTenantStore.projectTenant(p.ID)
	if role, inTenant := defaultTenantStore.userTenantRole(tid, userID); inTenant && strings.EqualFold(strings.TrimSpace(role), "viewer") {
		return true
	}
	return false
}

func (h *workItemsHandlers) checkHumanReviewerEligible(wi domain.WorkItem, cand domain.Candidate, actor *auth.User, actorUID int64) (int, string, string) {
	if (authRequired() || actorUID > 0) && actorUID > 0 && h.isViewerInProjectOrTenant(wi.ProjectID, actorUID) {
		return http.StatusForbidden, "viewer_forbidden", "只读访客角色禁止执行正式复核操作"
	}
	if wi.ReviewerUserID > 0 {
		if authRequired() || actorUID > 0 {
			if actorUID != wi.ReviewerUserID {
				return http.StatusForbidden, "reviewer_mismatch", "仅指定的复核人可以提交正式复核结论"
			}
		}
	}
	if authRequired() || actorUID > 0 {
		solo := h.isProjectSoloMode(wi.ProjectID)
		if !solo {
			if wi.AssigneeUserID > 0 && actorUID == wi.AssigneeUserID {
				return http.StatusUnprocessableEntity, "self_review_forbidden", "执行人不能自审自己的工作项 (Writer != Reviewer)"
			}
			if wi.ReviewerUserID == 0 && wi.CreatedByUserID > 0 && actorUID == wi.CreatedByUserID && cand.WriterKind == "human" && strings.TrimSpace(cand.WriterID) == "" && wi.AssigneeUserID == 0 {
				return http.StatusUnprocessableEntity, "self_review_forbidden", "创建人/作者不能在未指定独立复核人时自审 (Writer != Reviewer)"
			}
			if cand.WriterKind == "human" && actor != nil {
				actorLogin := strings.TrimSpace(actor.LoginName)
				actorName := strings.TrimSpace(actor.ChineseName)
				writerID := strings.TrimSpace(cand.WriterID)
				if writerID != "" && ((actorLogin != "" && strings.EqualFold(writerID, actorLogin)) || (actorName != "" && strings.EqualFold(writerID, actorName)) || writerID == fmt.Sprintf("%d", actorUID)) {
					return http.StatusUnprocessableEntity, "self_review_forbidden", "候选版本作者不能自审自己产出的候选版本 (Writer != Reviewer)"
				}
			}
		}
	}
	return 0, "", ""
}

func (h *workItemsHandlers) checkHumanSignerEligible(wi domain.WorkItem, cand domain.Candidate, actor *auth.User, actorUID int64, stage string) (int, string, string) {
	if (authRequired() || actorUID > 0) && actorUID > 0 && h.isViewerInProjectOrTenant(wi.ProjectID, actorUID) {
		return http.StatusForbidden, "viewer_forbidden", "只读访客角色禁止执行签收操作"
	}
	if wi.SignerUserID > 0 {
		if authRequired() || actorUID > 0 {
			if actorUID != wi.SignerUserID {
				return http.StatusForbidden, "signer_mismatch", "仅指定的业务签收人可以执行签收或退回操作"
			}
		}
	}
	if stage == domain.AcceptanceStageBusinessAccepted && wi.SignerUserID == 0 && (authRequired() || actorUID > 0) {
		solo := h.isProjectSoloMode(wi.ProjectID)
		if !solo {
			if wi.AssigneeUserID > 0 && actorUID == wi.AssigneeUserID {
				return http.StatusUnprocessableEntity, "self_signoff_forbidden", "非单人模式下执行人不能自签收自己的交付"
			}
			if cand.WriterKind == "human" && actor != nil {
				actorLogin := strings.TrimSpace(actor.LoginName)
				actorName := strings.TrimSpace(actor.ChineseName)
				writerID := strings.TrimSpace(cand.WriterID)
				if writerID != "" && ((actorLogin != "" && strings.EqualFold(writerID, actorLogin)) || (actorName != "" && strings.EqualFold(writerID, actorName)) || writerID == fmt.Sprintf("%d", actorUID)) {
					return http.StatusUnprocessableEntity, "self_signoff_forbidden", "非单人模式下作者不能自签收自己的交付"
				}
			}
		}
	}
	return 0, "", ""
}

func (h *workItemsHandlers) evaluateWorkItemFormalReview(wi domain.WorkItem, cand *domain.Candidate, persistInvalidation bool) *domain.FormalReviewSummary {
	return h.evaluateWorkItemFormalReviewInRepo(h.repo.WorkItemsRepo, nil, wi, cand, persistInvalidation)
}

func (h *workItemsHandlers) evaluateWorkItemFormalReviewInRepo(wiRepo *repo.WorkItemsRepo, txState *repo.PlatformStateRepo, wi domain.WorkItem, cand *domain.Candidate, persistInvalidation bool) *domain.FormalReviewSummary {
	required := wi.Policy.RequireHumanReview || wi.ReviewerUserID > 0
	summary := &domain.FormalReviewSummary{
		Required:       required,
		Status:         "pending",
		ReviewerUserID: wi.ReviewerUserID,
		ReviewerName:   nonEmptyStr(wi.ReviewerName, wiRepo.UserDisplayName(wi.ReviewerUserID)),
	}
	if cand == nil {
		return summary
	}
	summary.CandidateID = cand.ID
	summary.TreeSHA = cand.TreeSHA

	rev, found, err := wiRepo.LatestWorkItemReviewForCandidate(wi.ID, cand.ID)
	if err != nil || !found {
		return summary
	}
	cp := rev
	summary.Review = &cp
	if rev.ReviewerUserID > 0 {
		summary.ReviewerUserID = rev.ReviewerUserID
		summary.ReviewerName = nonEmptyStr(rev.ReviewerName, summary.ReviewerName)
	}
	if rev.Decision == "returned" {
		summary.Status = "returned"
		summary.Valid = false
		return summary
	}

	invalidate := func(reason string) *domain.FormalReviewSummary {
		summary.Status = "invalidated"
		summary.Valid = false
		summary.InvalidReason = reason
		if persistInvalidation && rev.Valid {
			_ = wiRepo.MarkReviewInvalidated(rev.ID, reason)
		}
		return summary
	}

	if !rev.Valid {
		summary.Status = "invalidated"
		summary.Valid = false
		summary.InvalidReason = nonEmptyStr(rev.InvalidReason, "复核记录已失效")
		return summary
	}
	if cand.SupersededByID != "" || (wi.CurrentCandidateID != "" && wi.CurrentCandidateID != cand.ID) {
		return invalidate("当前交付候选已被新版本替代，旧复核结论已失效")
	}
	if rev.TreeSHA != cand.TreeSHA {
		return invalidate("代码 TreeSHA 已变化，旧复核结论已失效")
	}
	if rev.ContextVersion != wi.ContextVersion {
		return invalidate("需求正文、目标分支或角色上下文版本已更新，旧复核结论已失效")
	}
	if rev.DecisionRevision != wi.DecisionRevision {
		return invalidate("正式决议版本已更新，旧复核结论已失效")
	}
	if rev.ArtifactsDigest != "" && cand.ArtifactsDigest != "" && rev.ArtifactsDigest != cand.ArtifactsDigest {
		return invalidate("交付产物摘要已变化，旧复核结论已失效")
	}
	if rev.AppliedRulesHash != cand.AppliedRulesHash {
		return invalidate("生效规则基线已变化，旧复核结论已失效")
	}
	if wi.ReviewerUserID > 0 && rev.ReviewerUserID != wi.ReviewerUserID {
		return invalidate("指定复核人已变更，旧复核结论已失效")
	}
	if authRequired() && rev.ReviewerUserID > 0 {
		proj, pFound := wiRepo.ProjectByID(wi.ProjectID)
		allowed, stateErr := h.projectMemberReadsChecked(proj, pFound, rev.ReviewerUserID, txState)
		if stateErr != nil {
			summary.Status = "unavailable"
			summary.Valid = false
			summary.InvalidReason = "租户或权限状态暂不可用，无法校验复核人权限"
			return summary
		}
		if !allowed {
			return invalidate("原复核人已无当前项目权限，旧复核结论已失效")
		}
	}

	summary.Status = "approved"
	summary.Valid = true
	return summary
}

// POST /api/v1/work-items/:id/candidates/:candId/confirm-challenge
func (h *workItemsHandlers) createConfirmChallenge(c *gin.Context) {
	wi, ok := h.loadWorkItemForWrite(c)
	if !ok {
		return
	}
	candID := strings.TrimSpace(c.Param("candId"))
	cand, found, err := h.repo.GetCandidate(wi.ID, candID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	if !found {
		c.JSON(http.StatusNotFound, gin.H{"error": "candidate not found"})
		return
	}
	if cand.SupersededByID != "" || (wi.CurrentCandidateID != "" && wi.CurrentCandidateID != cand.ID) {
		c.JSON(http.StatusConflict, gin.H{"error": "候选版本已被替代，请刷新后重试", "code": "aba_state_changed"})
		return
	}

	var in struct {
		Action string `json:"action"`
	}
	if !decodeLimit(c, &in, 32<<10) {
		return
	}
	action := strings.TrimSpace(in.Action)
	if !domain.IsValidConfirmAction(action) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "action must be review_approve | review_return | signoff_accept | signoff_return"})
		return
	}

	actor, actorUID, _ := h.actorUser(c)
	if authRequired() && actorUID <= 0 {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "authentication required"})
		return
	}

	switch action {
	case domain.ConfirmActionReviewApprove, domain.ConfirmActionReviewReturn:
		if code, errCode, msg := h.checkHumanReviewerEligible(wi, cand, actor, actorUID); code != 0 {
			c.JSON(code, gin.H{"error": msg, "code": errCode})
			return
		}
	case domain.ConfirmActionSignoffAccept:
		if code, errCode, msg := h.checkHumanSignerEligible(wi, cand, actor, actorUID, domain.AcceptanceStageBusinessAccepted); code != 0 {
			c.JSON(code, gin.H{"error": msg, "code": errCode})
			return
		}
	case domain.ConfirmActionSignoffReturn:
		if code, errCode, msg := h.checkHumanSignerEligible(wi, cand, actor, actorUID, domain.AcceptanceStageReturned); code != 0 {
			c.JSON(code, gin.H{"error": msg, "code": errCode})
			return
		}
	}

	now := time.Now().UTC()
	ch, err := h.repo.CreateConfirmChallenge(domain.WorkItemConfirmChallenge{
		WorkItemID:       wi.ID,
		CandidateID:      cand.ID,
		TreeSHA:          cand.TreeSHA,
		ContextVersion:   wi.ContextVersion,
		DecisionRevision: wi.DecisionRevision,
		Round:            wi.ActiveRound,
		Action:           action,
		ActorUserID:      actorUID,
		ExpiresAt:        now.Add(5 * time.Minute),
		CreatedAt:        now,
	})
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusCreated, gin.H{
		"ok":               true,
		"nonce":            ch.Nonce,
		"workItemId":       ch.WorkItemID,
		"candidateId":      ch.CandidateID,
		"treeSha":          ch.TreeSHA,
		"contextVersion":   ch.ContextVersion,
		"decisionRevision": ch.DecisionRevision,
		"round":            ch.Round,
		"action":           ch.Action,
		"actorUserId":      ch.ActorUserID,
		"expiresAt":        ch.ExpiresAt,
	})
}

func mapABAError(c *gin.Context, err error) bool {
	switch {
	case errors.Is(err, repo.ErrWorkItemNotFound):
		c.JSON(http.StatusNotFound, gin.H{"error": "work item not found"})
		return true
	case errors.Is(err, repo.ErrCandidateNotFound):
		c.JSON(http.StatusNotFound, gin.H{"error": "candidate not found"})
		return true
	case errors.Is(err, repo.ErrChallengeNotFound):
		c.JSON(http.StatusConflict, gin.H{"error": "缺少或无效的二次确认挑战令牌 (challengeNonce)", "code": "challenge_not_found"})
		return true
	case errors.Is(err, repo.ErrChallengeReplayed):
		c.JSON(http.StatusConflict, gin.H{"error": "确认挑战令牌已被使用，禁止重放", "code": "challenge_replayed"})
		return true
	case errors.Is(err, repo.ErrChallengeExpired):
		c.JSON(http.StatusConflict, gin.H{"error": "确认挑战令牌已过期，请重新发起确认", "code": "challenge_expired"})
		return true
	case errors.Is(err, repo.ErrChallengeActorInvalid):
		c.JSON(http.StatusForbidden, gin.H{"error": "确认操作人与挑战令牌签发人不一致", "code": "challenge_actor_mismatch"})
		return true
	case errors.Is(err, repo.ErrABAStateChanged):
		c.JSON(http.StatusConflict, gin.H{"error": "在确认期间工作项上下文、决议或候选版本发生变化 (ABA 防护拦截)", "code": "aba_state_changed"})
		return true
	default:
		return false
	}
}

// POST /api/v1/work-items/:id/candidates/:candId/reviews
func (h *workItemsHandlers) recordReview(c *gin.Context) {
	wi, ok := h.loadWorkItemForWrite(c)
	if !ok {
		return
	}
	candID := strings.TrimSpace(c.Param("candId"))
	cand, found, err := h.repo.GetCandidate(wi.ID, candID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	if !found {
		c.JSON(http.StatusNotFound, gin.H{"error": "candidate not found"})
		return
	}

	var in struct {
		RequestID                string `json:"requestId"`
		Decision                 string `json:"decision"` // approved | returned
		Note                     string `json:"note"`
		ChallengeNonce           string `json:"challengeNonce"`
		ExpectedTreeSHA          string `json:"expectedTreeSha"`
		ExpectedContextVersion   int    `json:"expectedContextVersion"`
		ExpectedDecisionRevision int    `json:"expectedDecisionRevision"`
		ExpectedRound            int    `json:"expectedRound"`
	}
	if !decodeLimit(c, &in, 256<<10) {
		return
	}
	decision := strings.ToLower(strings.TrimSpace(in.Decision))
	if decision != "approved" && decision != "returned" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "decision must be approved or returned"})
		return
	}
	if decision == "returned" && strings.TrimSpace(in.Note) == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "退回时请填写修改说明 (note)"})
		return
	}

	actor, actorUID, actorName := h.actorUser(c)
	if authRequired() && actorUID <= 0 {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "authentication required"})
		return
	}
	if code, errCode, msg := h.checkHumanReviewerEligible(wi, cand, actor, actorUID); code != 0 {
		c.JSON(code, gin.H{"error": msg, "code": errCode})
		return
	}

	expectedAction := domain.ConfirmActionReviewApprove
	if decision == "returned" {
		expectedAction = domain.ConfirmActionReviewReturn
	}
	reviewerID := actorName
	if actor != nil && strings.TrimSpace(actor.LoginName) != "" {
		reviewerID = actor.LoginName
	}

	rev, updatedWI, err := h.repo.RecordReview(repo.RecordReviewTxParams{
		Review: domain.WorkItemReview{
			WorkItemID:     wi.ID,
			CandidateID:    cand.ID,
			RequestID:      strings.TrimSpace(in.RequestID),
			ReviewKind:     "formal_human",
			Decision:       decision,
			ReviewerUserID: actorUID,
			ReviewerID:     reviewerID,
			ReviewerName:   actorName,
			WriterID:       cand.WriterID,
			Note:           strings.TrimSpace(in.Note),
		},
		RequireChallenge:         true,
		ChallengeNonce:           strings.TrimSpace(in.ChallengeNonce),
		ActorUserID:              actorUID,
		AuthRequired:             authRequired(),
		ExpectedAction:           expectedAction,
		ExpectedTreeSHA:          strings.TrimSpace(in.ExpectedTreeSHA),
		ExpectedContextVersion:   in.ExpectedContextVersion,
		ExpectedDecisionRevision: in.ExpectedDecisionRevision,
		ExpectedRound:            in.ExpectedRound,
	})
	if err != nil {
		if mapABAError(c, err) {
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	if decision == "returned" && strings.TrimSpace(in.Note) != "" {
		h.autoDistillTasteFromText(updatedWI, cand.ID, in.Note, "review_return")
	}

	defaultEventHub.publish("review_changed", updatedWI.ProjectID, updatedWI.ID)
	c.JSON(http.StatusOK, gin.H{
		"ok":       true,
		"review":   rev,
		"workItem": updatedWI,
	})
}

// POST /api/v1/work-items/:id/candidates/:candId/reviews/run
// Runs automated AI review bound to Candidate.TreeSHA with Writer != Reviewer
// and optional model family heterogeneity (Policy.RequireHeteroAI).
func (h *workItemsHandlers) runAutomatedReview(c *gin.Context) {
	wi, ok := h.loadWorkItemForWrite(c)
	if !ok {
		return
	}
	candID := strings.TrimSpace(c.Param("candId"))
	cand, found, err := h.repo.GetCandidate(wi.ID, candID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	if !found {
		c.JSON(http.StatusNotFound, gin.H{"error": "candidate not found"})
		return
	}

	var in struct {
		ReviewerExecutor string   `json:"reviewerExecutor"`
		ReviewerModel    string   `json:"reviewerModel"`
		ReviewerFamily   string   `json:"reviewerFamily"`
		Source           string   `json:"source"` // ai | manual
		Verdict          string   `json:"verdict"`
		Blocking         []string `json:"blocking"`
		Advisory         []string `json:"advisory"`
		Summary          string   `json:"summary"`
		RequestID        string   `json:"requestId"`
	}
	if !decodeLimit(c, &in, 512<<10) {
		return
	}

	reviewerExec := nonEmptyStr(in.ReviewerExecutor, "reviewer-agent")
	reviewerModel := nonEmptyStr(in.ReviewerModel, "")
	reviewerFamily := nonEmptyStr(in.ReviewerFamily, modelFamilyFromName(reviewerModel))
	source := nonEmptyStr(in.Source, "ai")

	if strings.EqualFold(reviewerExec, strings.TrimSpace(cand.WriterID)) && strings.TrimSpace(cand.WriterID) != "" {
		c.JSON(http.StatusUnprocessableEntity, gin.H{
			"error": "AI 复核执行器不能与产出该候选版本的作者相同 (DifferentExecutor / Writer != Reviewer)",
			"code":  "self_review_forbidden",
		})
		return
	}
	if wi.Policy.RequireHeteroAI && cand.WriterFamily != "" {
		if reviewerFamily == "" || strings.EqualFold(reviewerFamily, cand.WriterFamily) {
			c.JSON(http.StatusUnprocessableEntity, gin.H{
				"error": fmt.Sprintf("已开启异构模型审查要求 (RequireHeteroAI)，复核模型家族 (%s) 不能与作者模型家族 (%s) 相同", reviewerFamily, cand.WriterFamily),
				"code":  "hetero_ai_required",
			})
			return
		}
	}

	verdict := strings.ToLower(strings.TrimSpace(in.Verdict))
	if verdict == "" {
		if len(in.Blocking) > 0 {
			verdict = "fail"
		} else {
			verdict = "pass"
		}
	}
	if strings.EqualFold(source, "manual") && verdict == "pass" {
		c.JSON(http.StatusUnprocessableEntity, gin.H{
			"error": "手工提交的 diff 记录禁止自判 pass，必须由独立 AI 审查或人工复核",
			"code":  "manual_self_pass_forbidden",
		})
		return
	}

	decision := "approved"
	if verdict != "pass" || len(in.Blocking) > 0 {
		decision = "returned"
	}

	crRec := &domain.CodeReviewRecord{
		ID:                "cr_" + cand.ID,
		ProjectID:         wi.ProjectID,
		Title:             wi.Title,
		Round:             cand.Round,
		BaseCommit:        cand.BaselineCommitSHA,
		HeadCommit:        cand.CommitSHA,
		DiffSHA256:        cand.ArtifactsDigest,
		WriterKind:        cand.WriterKind,
		Writer:            cand.WriterID,
		Reviewer:          reviewerExec,
		Model:             reviewerModel,
		DifferentExecutor: !strings.EqualFold(reviewerExec, cand.WriterID),
		Verdict:           verdict,
		Blocking:          in.Blocking,
		Advisory:          in.Advisory,
		Evidence:          nonEmptyStr(in.Summary, fmt.Sprintf("TreeSHA %s 自动化审查结论：%s", adeShortSHA(cand.TreeSHA), verdict)),
		Binding:           cand.TreeSHA,
		Source:            source,
		CreatedAt:         time.Now().UTC(),
	}

	// Preserve any existing blind spots from TMH impact analysis or add blocking blindspots if needed
	var blindSpots []domain.BlindSpotItem
	if existingEv, ok, _ := h.repo.GetCandidateEvidenceByKind(wi.ID, cand.ID, "codereview"); ok {
		blindSpots = existingEv.BlindSpots
	}
	_, _ = h.repo.UpsertCandidateEvidence(domain.CandidateEvidence{
		WorkItemID:  wi.ID,
		CandidateID: cand.ID,
		TreeSHA:     cand.TreeSHA,
		Kind:        "codereview",
		Status:      verdict,
		Summary:     crRec.Evidence,
		CodeReview:  crRec,
		BlindSpots:  blindSpots,
	})

	rev, updatedWI, err := h.repo.RecordReview(repo.RecordReviewTxParams{
		Review: domain.WorkItemReview{
			WorkItemID:     wi.ID,
			CandidateID:    cand.ID,
			RequestID:      strings.TrimSpace(in.RequestID),
			ReviewKind:     "automated_ai",
			Decision:       decision,
			ReviewerID:     reviewerExec,
			ReviewerName:   nonEmptyStr(reviewerModel, reviewerExec),
			ReviewerFamily: reviewerFamily,
			WriterID:       cand.WriterID,
			Note:           crRec.Evidence,
			CodeReviewID:   crRec.ID,
		},
		RequireChallenge: false,
	})
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	defaultEventHub.publish("review_changed", updatedWI.ProjectID, updatedWI.ID)
	c.JSON(http.StatusOK, gin.H{
		"ok":         true,
		"review":     rev,
		"codeReview": crRec,
		"workItem":   updatedWI,
	})
}

// POST /api/v1/work-items/:id/candidates/:candId/blindspots/ack
func (h *workItemsHandlers) ackCandidateBlindSpots(c *gin.Context) {
	wi, ok := h.loadWorkItemForWrite(c)
	if !ok {
		return
	}
	candID := strings.TrimSpace(c.Param("candId"))
	cand, found, err := h.repo.GetCandidate(wi.ID, candID)
	if err != nil || !found {
		c.JSON(http.StatusNotFound, gin.H{"error": "candidate not found"})
		return
	}
	var in struct {
		BlindSpotIDs []string `json:"blindSpotIds"`
		AckAll       bool     `json:"ackAll"`
		Note         string   `json:"note"`
		Action       string   `json:"action"`
	}
	if !decodeLimit(c, &in, 128<<10) {
		return
	}
	_, _, actorName := h.actorUser(c)
	now := time.Now().UTC().Format(time.RFC3339)
	targetIDs := map[string]bool{}
	for _, id := range in.BlindSpotIDs {
		targetIDs[strings.TrimSpace(id)] = true
	}

	updatedCount := 0
	for _, kind := range []string{"codereview", "tmh_impact"} {
		ev, exists, _ := h.repo.GetCandidateEvidenceByKind(wi.ID, cand.ID, kind)
		if !exists || len(ev.BlindSpots) == 0 {
			continue
		}
		changed := false
		for i := range ev.BlindSpots {
			if in.AckAll || targetIDs[ev.BlindSpots[i].ID] {
				ev.BlindSpots[i].Status = "acknowledged"
				ev.BlindSpots[i].AckedBy = actorName
				ev.BlindSpots[i].AckNote = nonEmptyStr(in.Note, "已人工核验确认")
				ev.BlindSpots[i].AckAction = nonEmptyStr(in.Action, "manual_verified")
				ev.BlindSpots[i].AckedAt = now
				changed = true
				updatedCount++
			}
		}
		if changed {
			_, _ = h.repo.UpsertCandidateEvidence(ev)
		}
	}
	defaultEventHub.publish("review_changed", wi.ProjectID, wi.ID)
	c.JSON(http.StatusOK, gin.H{"ok": true, "acknowledged": updatedCount})
}

func (h *workItemsHandlers) unacknowledgedBlindSpots(workItemID, candID string) []domain.BlindSpotItem {
	return h.unacknowledgedBlindSpotsInRepo(h.repo.WorkItemsRepo, workItemID, candID)
}

func (h *workItemsHandlers) unacknowledgedBlindSpotsInRepo(wiRepo *repo.WorkItemsRepo, workItemID, candID string) []domain.BlindSpotItem {
	evs, _ := wiRepo.ListCandidateEvidences(workItemID, candID)
	var out []domain.BlindSpotItem
	seen := map[string]bool{}
	for _, ev := range evs {
		for _, bs := range ev.BlindSpots {
			if seen[bs.ID] {
				continue
			}
			seen[bs.ID] = true
			if bs.Status != "acknowledged" {
				out = append(out, bs)
			}
		}
	}
	return out
}

// POST /api/v1/work-items/:id/candidates/:candId/signoffs
func (h *workItemsHandlers) recordSignoff(c *gin.Context) {
	wi, ok := h.loadWorkItemForWrite(c)
	if !ok {
		return
	}
	candID := strings.TrimSpace(c.Param("candId"))
	cand, found, err := h.repo.GetCandidate(wi.ID, candID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	if !found {
		c.JSON(http.StatusNotFound, gin.H{"error": "candidate not found"})
		return
	}

	var in struct {
		RequestID                string `json:"requestId"`
		Stage                    string `json:"stage"` // tech_ready | business_accepted | returned
		Env                      string `json:"env"`   // local_sample | staging | customer_intranet | production
		Note                     string `json:"note"`
		ChallengeNonce           string `json:"challengeNonce"`
		ExpectedTreeSHA          string `json:"expectedTreeSha"`
		ExpectedContextVersion   int    `json:"expectedContextVersion"`
		ExpectedDecisionRevision int    `json:"expectedDecisionRevision"`
		ExpectedRound            int    `json:"expectedRound"`
	}
	if !decodeLimit(c, &in, 256<<10) {
		return
	}
	stage := strings.TrimSpace(in.Stage)
	if !domain.IsValidAcceptanceStage(stage) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "stage must be tech_ready | business_accepted | returned"})
		return
	}
	env := nonEmptyStr(in.Env, cand.TargetEnv)
	if !domain.IsValidDeliveryEnv(env) {
		env = domain.DeliveryEnvLocalSample
	}
	if stage == domain.AcceptanceStageReturned && strings.TrimSpace(in.Note) == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "退回时请填写修改意见 (note)"})
		return
	}

	actor, actorUID, actorName := h.actorUser(c)
	if authRequired() && actorUID <= 0 {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "authentication required"})
		return
	}
	if code, errCode, msg := h.checkHumanSignerEligible(wi, cand, actor, actorUID, stage); code != 0 {
		c.JSON(code, gin.H{"error": msg, "code": errCode})
		return
	}

	expectedAction := domain.ConfirmActionSignoffAccept
	if stage == domain.AcceptanceStageReturned {
		expectedAction = domain.ConfirmActionSignoffReturn
	}

	// Re-verify review & blind spots inside the signoff transaction as well as upfront.
	var gateErrCode string
	signoff, updatedWI, err := h.repo.RecordSignoff(repo.RecordSignoffTxParams{
		Signoff: domain.WorkItemSignoff{
			WorkItemID:   wi.ID,
			CandidateID:  cand.ID,
			RequestID:    strings.TrimSpace(in.RequestID),
			Stage:        stage,
			Env:          env,
			SignerUserID: actorUID,
			SignerName:   actorName,
			Note:         strings.TrimSpace(in.Note),
		},
		ChallengeNonce:           strings.TrimSpace(in.ChallengeNonce),
		ActorUserID:              actorUID,
		AuthRequired:             authRequired(),
		ExpectedAction:           expectedAction,
		ExpectedTreeSHA:          strings.TrimSpace(in.ExpectedTreeSHA),
		ExpectedContextVersion:   in.ExpectedContextVersion,
		ExpectedDecisionRevision: in.ExpectedDecisionRevision,
		ExpectedRound:            in.ExpectedRound,
		ValidateBeforeCommit: func(tx *gorm.DB, freshWI domain.WorkItem, freshCand domain.Candidate) error {
			if stage != domain.AcceptanceStageBusinessAccepted {
				return nil
			}
			txRepo := h.repo.WorkItemsRepo.WithTx(tx)
			revSummary := h.evaluateWorkItemFormalReviewInRepo(txRepo, h.repo.PlatformState.WithTx(tx), freshWI, &freshCand, true)
			if revSummary.Status == "unavailable" {
				gateErrCode = "permission_state_unavailable"
				return errors.New(nonEmptyStr(revSummary.InvalidReason, "租户或权限状态暂不可用，请稍后重试"))
			}
			if revSummary.Status == "invalidated" {
				gateErrCode = "review_invalidated"
				return errors.New(nonEmptyStr(revSummary.InvalidReason, "复核结论已失效，请重新复核后再签收"))
			}
			if (freshWI.Policy.RequireHumanReview || freshWI.ReviewerUserID > 0) && !revSummary.Valid {
				gateErrCode = "review_required"
				return errors.New("当前候选版本尚未完成有效的独立复核 (FormalReview)，禁止业务签收")
			}
			if unacked := h.unacknowledgedBlindSpotsInRepo(txRepo, freshWI.ID, freshCand.ID); len(unacked) > 0 {
				gateErrCode = "unacknowledged_blind_spots"
				return fmt.Errorf("仍有 %d 项未认领的静态分析/高风险盲区，请先人工确认后再签收", len(unacked))
			}
			return nil
		},
	})
	if err != nil {
		if gateErrCode != "" {
			c.JSON(http.StatusConflict, gin.H{"error": err.Error(), "code": gateErrCode})
			return
		}
		if mapABAError(c, err) {
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	if strings.TrimSpace(in.Note) != "" && (stage == domain.AcceptanceStageReturned || stage == domain.AcceptanceStageBusinessAccepted) {
		src := "signoff_note"
		if stage == domain.AcceptanceStageReturned {
			src = "signoff_return"
		}
		h.autoDistillTasteFromText(updatedWI, cand.ID, in.Note, src)
	}

	defaultEventHub.publish("work_item_changed", updatedWI.ProjectID, updatedWI.ID)
	c.JSON(http.StatusOK, gin.H{
		"ok":       true,
		"signoff":  signoff,
		"workItem": updatedWI,
	})
}

// GET /api/v1/work-items/:id/delivery-sheet
func (h *workItemsHandlers) deliverySheet(c *gin.Context) {
	wi, ok := h.loadWorkItemForRead(c)
	if !ok {
		return
	}
	cands, _ := h.repo.ListCandidates(wi.ID)
	entries, _ := h.repo.ListWorkItemEntries(wi.ID)
	subtasks, _ := h.repo.ListWorkItems(repo.WorkItemListFilter{ParentID: &wi.ID})
	reviews, _ := h.repo.ListWorkItemReviews(wi.ID)
	signoffs, _ := h.repo.ListWorkItemSignoffs(wi.ID)

	var curCand *domain.Candidate
	for i := range cands {
		if cands[i].ID == wi.CurrentCandidateID {
			cp := cands[i]
			curCand = &cp
			break
		}
	}
	if curCand == nil && len(cands) > 0 {
		cp := cands[len(cands)-1]
		curCand = &cp
	}

	formalSummary := h.evaluateWorkItemFormalReview(wi, curCand, true)

	var cr *domain.CodeReviewRecord
	var tmhMap *domain.CodeReviewCodeMap
	var highRiskHits []string
	var blindSpots []domain.BlindSpotItem
	var traceRows []domain.TraceReplayRow
	var autoTests []domain.CandidateEvidence

	if curCand != nil {
		evs, _ := h.repo.ListCandidateEvidences(wi.ID, curCand.ID)
		seenBS := map[string]bool{}
		for _, ev := range evs {
			switch ev.Kind {
			case "codereview":
				if ev.CodeReview != nil {
					cr = ev.CodeReview
				}
			case "tmh_impact":
				if ev.CodeMap != nil {
					tmhMap = ev.CodeMap
				}
				highRiskHits = append(highRiskHits, ev.HighRiskHits...)
			case "trace_replay":
				traceRows = append(traceRows, ev.TraceReplayRows...)
			case "autotest":
				autoTests = append(autoTests, ev)
			}
			for _, bs := range ev.BlindSpots {
				if !seenBS[bs.ID] {
					seenBS[bs.ID] = true
					blindSpots = append(blindSpots, bs)
				}
			}
		}
		if len(traceRows) == 0 {
			traceRows = buildDefaultTraceReplayRows(wi, *curCand, cr)
		}
	}

	roi := h.buildWorkItemROI(wi, cands)

	nextGap := "等待产出首个交付候选版本 (Candidate)"
	var allowedActions []string
	if curCand == nil {
		allowedActions = append(allowedActions, "dispatch", "create_candidate")
	} else {
		switch wi.DeliveryStage {
		case domain.DeliveryStageSignedOff, domain.DeliveryStageMerged, domain.DeliveryStageDeployed:
			nextGap = "已完成业务签收"
			allowedActions = append(allowedActions, "distill_taste", "reopen")
		case domain.DeliveryStageReturned:
			nextGap = "已被退回修改，等待下一轮候选版本"
			allowedActions = append(allowedActions, "dispatch", "create_candidate", "distill_taste")
		default:
			if formalSummary.Required && !formalSummary.Valid {
				if formalSummary.Status == "invalidated" {
					nextGap = nonEmptyStr(formalSummary.InvalidReason, "复核结论已失效，需重新复核")
				} else {
					nextGap = "待独立复核人审查并确认 (Writer != Reviewer)"
				}
				allowedActions = append(allowedActions, "review_approve", "review_return", "run_ai_review", "run_autotest", "launch_preview")
			} else if len(h.unacknowledgedBlindSpots(wi.ID, curCand.ID)) > 0 {
				nextGap = "待研发认领高风险/静态分析盲区"
				allowedActions = append(allowedActions, "ack_blindspots", "run_autotest", "launch_preview")
			} else {
				nextGap = "待业务签收人确认签收"
				allowedActions = append(allowedActions, "signoff_accept", "signoff_return", "launch_preview")
			}
		}
	}

	var previewStatus any
	if curCand != nil {
		defaultCandidatePreviewMgr.mu.Lock()
		inst := defaultCandidatePreviewMgr.instances[curCand.ID]
		if inst != nil {
			previewStatus = gin.H{
				"candidateId": curCand.ID,
				"active":      inst.isAlive(),
				"upstreamUrl": inst.UpstreamURL,
				"quickPaths":  inst.QuickPaths,
			}
		}
		defaultCandidatePreviewMgr.mu.Unlock()
	}

	application.PopulateWorkItemViewState(&wi, cands, entries, h.viewRuns(wi))
	sheet := domain.WorkItemDeliverySheet{
		WorkItem:            wi,
		CurrentCandidate:    curCand,
		Candidates:          cands,
		Entries:             entries,
		Subtasks:            subtasks,
		FormalReview:        formalSummary,
		FormalReviewHistory: reviews,
		CodeReview:          cr,
		TMHImpact:           tmhMap,
		HighRiskHits:        highRiskHits,
		BlindSpots:          blindSpots,
		TraceReplayRows:     traceRows,
		AutoTests:           autoTests,
		PreviewStatus:       previewStatus,
		Signoffs:            signoffs,
		ROI:                 &roi,
		NextGap:             nextGap,
		AllowedActions:      allowedActions,
	}
	c.JSON(http.StatusOK, sheet)
}
