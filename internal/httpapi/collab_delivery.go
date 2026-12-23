package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"agentflow/internal/codereview"
	"agentflow/internal/domain"
	"agentflow/internal/repo"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

type createDeliveryCandidateInput struct {
	RequestID          string   `json:"requestId,omitempty"`
	VersionLabel       string   `json:"versionLabel"`       // optional; auto-generated "V{n+1}" if empty
	CommitOrRef        string   `json:"commitOrRef"`        // required (trimmed)
	ReviewID           string   `json:"reviewId"`           // optional
	TargetEnv          string   `json:"targetEnv"`          // required: local_sample|staging|customer_intranet|production
	RequiredTargetEnv  string   `json:"requiredTargetEnv"`  // optional; if set must be valid DeliveryEnv
	VerificationStatus string   `json:"verificationStatus"` // optional; defaults to "unverified"
	EvidenceSummary    string   `json:"evidenceSummary"`    // optional
	OwnerName          string   `json:"ownerName"`          // optional
	AffectedItems      []string `json:"affectedItems"`      // optional: explicit items needing re-verification
	AutoTestRunIDs     []string `json:"autoTestRunIds"`     // optional: explicit AutoTestRun IDs
	InvalidationReason string   `json:"invalidationReason"` // optional: reason applied to superseded prior candidate(s)
	CreatedBy          string   `json:"createdBy"`          // optional; falls back to h.actor(c)
	SupersedePrevious  *bool    `json:"supersedePrevious"`  // optional; defaults to true
}

type recordAcceptanceInput struct {
	RequestID   string `json:"requestId,omitempty"`
	CandidateID string `json:"candidateId"` // required
	Stage       string `json:"stage"`       // required: tech_ready | business_accepted | returned
	ActorName   string `json:"actorName"`   // optional; falls back to h.actor(c)
	Env         string `json:"env"`         // optional; defaults to candidate.TargetEnv
	Note                     string `json:"note"`        // required when stage=="returned"
	NextOwner                string `json:"nextOwner"`   // optional handoff owner
	ExpectedContextVersion    int    `json:"expectedContextVersion,omitempty"`
	ExpectedDecisionRevision  int    `json:"expectedDecisionRevision,omitempty"`
	ExpectedRound             int    `json:"expectedRound,omitempty"`
	IgnorePendingLateFeedback bool   `json:"ignorePendingLateFeedback,omitempty"`
}

type deliveryError struct {
	code    string
	current *domain.CollabTopic
	status  int
	message string
	unacked int
	extra   map[string]any
}

func (e *deliveryError) Error() string { return e.message }

func writeDeliveryResult(c *gin.Context, result any, err error) {
	if err == nil {
		c.JSON(201, result)
		return
	}
	var problem *deliveryError
	if !errors.As(err, &problem) {
		collabError(c, 500, err)
		return
	}
	body := gin.H{"error": problem.message}
	if problem.code != "" {
		body["code"] = problem.code
	}
	if problem.current != nil {
		body["current"] = problem.current
	}
	if problem.unacked > 0 {
		body["unacknowledgedBlindSpots"] = problem.unacked
	}
	for k, v := range problem.extra {
		body[k] = v
	}
	c.JSON(problem.status, body)
}

func appendDeliveryEntry(tx *repo.Store, e domain.CollabEntry, data any) error {
	raw, err := json.Marshal(data)
	if err != nil {
		return err
	}
	e.MetaJSON = string(raw)
	e.AuthorKind = "human"
	e.Items = []domain.CollabAuditItem{}
	_, err = tx.CreateCollabEntry(e)
	return err
}

func (h *collabHandlers) createCandidate(c *gin.Context) {
	t, ok := h.topic(c)
	if !ok {
		return
	}
	var in createDeliveryCandidateInput
	if err := c.ShouldBindJSON(&in); err != nil {
		collabError(c, 400, err)
		return
	}
	v := domain.DeliveryCandidate{
		RequestID: strings.TrimSpace(in.RequestID), RecordedBy: h.actor(c),

		ID:                 "dc_" + uuid.NewString(),
		VersionLabel:       strings.TrimSpace(in.VersionLabel),
		CommitOrRef:        strings.TrimSpace(in.CommitOrRef),
		ReviewID:           strings.TrimSpace(in.ReviewID),
		TargetEnv:          in.TargetEnv,
		RequiredTargetEnv:  in.RequiredTargetEnv,
		VerificationStatus: nonEmptyStr(in.VerificationStatus, domain.VerificationUnverified),
		EvidenceSummary:    in.EvidenceSummary,
		OwnerName:          in.OwnerName,
		AffectedItems:      in.AffectedItems,
		AutoTestRunIDs:     in.AutoTestRunIDs,
		CreatedBy:          nonEmptyStr(in.CreatedBy, h.actor(c)),
	}
	switch {
	case v.CommitOrRef == "":
		collabError(c, 400, errors.New("commitOrRef is required"))
		return
	case !domain.IsValidDeliveryEnv(v.TargetEnv):
		collabError(c, 400, errors.New("invalid targetEnv"))
		return
	case v.RequiredTargetEnv != "" && !domain.IsValidDeliveryEnv(v.RequiredTargetEnv):
		collabError(c, 400, errors.New("invalid requiredTargetEnv"))
		return
	case !domain.IsValidVerificationStatus(v.VerificationStatus):
		collabError(c, 400, errors.New("invalid verificationStatus"))
		return
	}
	replay := false
	err := withCollabWrite(h.repo, t, func(tx *repo.Store, _ domain.CollabTopic) error {
		entries, err := tx.ListCollabEntries(t.ID)
		if err != nil {
			return err
		}
		existing := make(map[string]domain.DeliveryCandidate)
		for _, e := range entries {
			if e.Kind != domain.CollabEntryKindDeliveryCandidate {
				continue
			}
			var old domain.DeliveryCandidate
			if err := json.Unmarshal([]byte(e.MetaJSON), &old); err != nil {
				return err
			}
			if v.RequestID != "" && old.RequestID == v.RequestID {
				v = old
				replay = true
				return nil
			}
			existing[e.ID] = old
			if old.InvalidatedByCandidateID == "" {
				v.SupersedesCandidateID = old.ID
			}
		}
		if v.VersionLabel == "" {
			v.VersionLabel = fmt.Sprintf("V%d", len(existing)+1)
		}
		for _, old := range existing {
			if strings.EqualFold(old.VersionLabel, v.VersionLabel) {
				return &deliveryError{status: 409, message: "duplicate versionLabel"}
			}
		}
		v.CreatedAt = time.Now().UTC()
		summary := fmt.Sprintf("%s · %s · %s", v.VersionLabel, v.TargetEnv, v.VerificationStatus)
		err = appendDeliveryEntry(tx, domain.CollabEntry{

			ID:            v.ID,
			TopicID:       t.ID,
			ParentEntryID: v.SupersedesCandidateID,
			Kind:          domain.CollabEntryKindDeliveryCandidate,
			AuthorName:    v.CreatedBy,
			CommitSHA:     v.CommitOrRef,
			Summary:       summary,
			BodyMarkdown:  fmt.Sprintf("### %s\n\n版本：%s\n\n%s", summary, v.CommitOrRef, v.EvidenceSummary),
		}, v)
		if err != nil || in.SupersedePrevious != nil && !*in.SupersedePrevious {
			return err
		}
		for _, e := range entries {
			old, ok := existing[e.ID]
			if !ok || old.InvalidatedByCandidateID != "" {
				continue
			}
			old.InvalidatedByCandidateID = v.ID
			old.InvalidationReason = nonEmptyStr(in.InvalidationReason, fmt.Sprintf("已被 %s 替换", v.VersionLabel))
			raw, err := json.Marshal(old)
			if err != nil {
				return err
			}
			e.MetaJSON = string(raw)
			if _, err = tx.UpdateCollabEntry(e); err != nil {
				return err
			}
		}
		return nil
	})
	if replay && err == nil {
		c.JSON(200, v)
		return
	}
	writeDeliveryResult(c, v, err)
}

func (h *collabHandlers) recordAcceptance(c *gin.Context) {
	t, ok := h.topic(c)
	if !ok {
		return
	}
	var in recordAcceptanceInput
	if err := c.ShouldBindJSON(&in); err != nil {
		collabError(c, 400, err)
		return
	}
	r := domain.AcceptanceReceipt{
		RequestID: strings.TrimSpace(in.RequestID), RecordedBy: h.actor(c),
		ID:          "ar_" + uuid.NewString(),
		CandidateID: strings.TrimSpace(in.CandidateID),
		Stage:       in.Stage,
		ActorName:   nonEmptyStr(in.ActorName, h.actor(c)),
		Env:         in.Env,
		Note:        in.Note,
		NextOwner:   in.NextOwner,
	}
	if r.CandidateID == "" || !domain.IsValidAcceptanceStage(r.Stage) {
		collabError(c, 400, errors.New("candidateId and a valid stage are required"))
		return
	}
	if r.Stage == domain.AcceptanceStageReturned && strings.TrimSpace(r.Note) == "" {
		collabError(c, 400, errors.New("note is required when returning a candidate"))
		return
	}
	replay := false
	actorUID := h.actorUserID(c)
	var acceptedCandidate domain.DeliveryCandidate
	var updatedLinkedStatus string
	err := withCollabWrite(h.repo, t, func(tx *repo.Store, fresh domain.CollabTopic) error {
		entries, err := tx.ListCollabEntries(t.ID)
		if err != nil {
			return err
		}
		if r.RequestID != "" {
			for _, entry := range entries {
				if entry.Kind != domain.CollabEntryKindAcceptanceReceipt {
					continue
				}
				var old domain.AcceptanceReceipt
				if err := json.Unmarshal([]byte(entry.MetaJSON), &old); err != nil {
					return err
				}
				if old.RequestID == r.RequestID {
					r = old
					replay = true
					return nil
				}
			}
		}
		e, ok, err := tx.GetCollabEntry(t.ID, r.CandidateID)
		if err != nil {
			return err
		}
		if !ok || e.Kind != domain.CollabEntryKindDeliveryCandidate {
			return &deliveryError{status: 404, message: "candidate not found"}
		}
		var v domain.DeliveryCandidate
		if err = json.Unmarshal([]byte(e.MetaJSON), &v); err != nil {
			return err
		}
		acceptedCandidate = v
		r.CandidateID = v.ID
		if r.Env == "" {
			r.Env = v.TargetEnv
		}
		if !domain.IsValidDeliveryEnv(r.Env) {
			return &deliveryError{status: 400, message: "invalid env"}
		}
		if r.Stage == domain.AcceptanceStageBusinessAccepted {
			if v.VerificationStatus == domain.VerificationFailed {
				return &deliveryError{status: 422, code: "candidate_failed", message: "验证失败的候选不能记录业务验收，请登记修复后的新候选"}
			}
			if v.InvalidatedByCandidateID != "" {
				return &deliveryError{status: 409, message: "cannot accept a superseded candidate; verify and accept the current candidate instead"}
			}
			currentID := ""
			latestStage := ""
			envAlreadyAccepted := false
			for _, entry := range entries {
				if entry.Kind == domain.CollabEntryKindDeliveryCandidate {
					var cand domain.DeliveryCandidate
					if json.Unmarshal([]byte(entry.MetaJSON), &cand) == nil && cand.InvalidatedByCandidateID == "" {
						currentID = cand.ID
					}
				} else if entry.Kind == domain.CollabEntryKindAcceptanceReceipt {
					var rec domain.AcceptanceReceipt
					if json.Unmarshal([]byte(entry.MetaJSON), &rec) == nil && rec.CandidateID == v.ID {
						latestStage = rec.Stage
						if rec.Stage == domain.AcceptanceStageBusinessAccepted && rec.Env == r.Env {
							envAlreadyAccepted = true
						}
					}
				}
			}
			if currentID != "" && currentID != v.ID {
				return &deliveryError{status: 409, code: "candidate_not_current", message: "只能验收当前最新候选，请核对最新交付版本"}
			}
			if latestStage == domain.AcceptanceStageReturned {
				return &deliveryError{status: 409, code: "candidate_returned", message: "该候选已被退回，请等待修复后的新候选再验收"}
			}
			if envAlreadyAccepted {
				return &deliveryError{status: 409, code: "candidate_already_accepted", message: "该版本已在该环境完成业务验收，无需重复签收", current: &fresh}
			}
			if in.ExpectedRound > 0 && fresh.ActiveRound > 0 && in.ExpectedRound != fresh.ActiveRound {
				return &deliveryError{status: 409, code: "round_conflict", message: fmt.Sprintf("当前执行轮次已更新至第 %d 轮（页面基于第 %d 轮），请刷新核对后再签收", fresh.ActiveRound, in.ExpectedRound), current: &fresh}
			}
			if v.Round > 0 && fresh.ActiveRound > 0 && v.Round < fresh.ActiveRound {
				return &deliveryError{
					status:  409,
					code:    "candidate_round_superseded",
					message: fmt.Sprintf("已开启第 %d 轮执行，不能签收旧轮次（第 %d 轮）的候选，请等待新结果", fresh.ActiveRound, v.Round),
					current: &fresh,
					extra:   map[string]any{"activeRound": fresh.ActiveRound, "candidateRound": v.Round},
				}
			}
			if latestRun, hasLatest, rErr := tx.LatestCollabDispatchRun(t.ID); rErr == nil && hasLatest {
				if v.Round > 0 && latestRun.Round > v.Round {
					return &deliveryError{
						status:  409,
						code:    "candidate_round_superseded",
						message: fmt.Sprintf("已开启第 %d 轮执行，不能签收旧轮次（第 %d 轮）的候选，请等待新结果", latestRun.Round, v.Round),
						current: &fresh,
						extra:   map[string]any{"activeRound": latestRun.Round, "candidateRound": v.Round, "run": latestRun},
					}
				}
				if isActiveCollabRun(latestRun.Status) {
					if v.Round > 0 && (latestRun.Round > v.Round || (latestRun.CandidateID != "" && latestRun.CandidateID != v.ID)) {
						return &deliveryError{status: 409, code: "run_in_progress", message: "新一轮正在执行中，请等待新结果交付后再签收", current: &fresh, extra: map[string]any{"run": latestRun}}
					}
					if v.SourceKind == "loop_verified" {
						activeCmds, _ := listActiveCollabCommands(tx, t.ID)
						for _, cm := range activeCmds {
							if (cm.Kind == "start" || cm.Kind == "continue" || cm.Kind == "reply") && (cm.Status == "queued" || cm.Status == "claimed") && !cm.CreatedAt.Before(e.CreatedAt) {
								return &deliveryError{status: 409, code: "run_in_progress", message: "当前轮次仍有进行中的修改或复验指令，请等待新结果交付后再签收", current: &fresh, extra: map[string]any{"run": latestRun}}
							}
						}
					}
				}
			}
			if in.ExpectedContextVersion > 0 && fresh.ContextVersion > 0 && in.ExpectedContextVersion != fresh.ContextVersion {
				return &deliveryError{status: 409, code: "candidate_stale", message: fmt.Sprintf("页面基于旧版本要求（v%d），议题已更新至 v%d，请刷新后按最新要求复验再验收", in.ExpectedContextVersion, fresh.ContextVersion)}
			}
			if in.ExpectedDecisionRevision > 0 {
				if curRev, _ := formalDecisionRevision(entries); curRev > in.ExpectedDecisionRevision {
					return &deliveryError{status: 409, code: "candidate_stale", message: fmt.Sprintf("议题决定已更新至修订 R%d（页面基于 R%d），请刷新后按最新口径复验再验收", curRev, in.ExpectedDecisionRevision)}
				}
			}
			if reason := requirementDriftReason(fresh, entries, v); reason != "" {
				return &deliveryError{status: 409, code: "candidate_stale", message: reason}
			}
			if v.SourceKind == "loop_verified" && !v.EvidenceComplete {
				missing := missingLoopEvidence(v)
				return &deliveryError{status: 422, code: "evidence_incomplete", message: "本轮交付证据尚未齐全，缺少：" + strings.Join(missing, "、") + "，请补齐后再验收", extra: map[string]any{"missing": missing}}
			}
				if v.SourceKind == "loop_verified" {
					if !v.ArtifactsComplete && (v.ArtifactsOmittedCount > 0 || len(v.RemoteDependencies) > 0 || len(v.UnretrievableArtifacts) > 0) {
						omittedCnt := max(v.ArtifactsOmittedCount, len(v.UnretrievableArtifacts))
						if v.PatchDownloadURL != "" && len(v.UnretrievableArtifacts) > 0 {
							omittedCnt = len(v.UnretrievableArtifacts)
						}
						return &deliveryError{
							status:  422,
							code:    "artifacts_incomplete",
							message: formatIncompleteArtifactsMessage(v, "签收"),
							extra: map[string]any{
								"missingArtifacts":           v.UnretrievableArtifacts,
								"artifactsOmittedCount":      max(1, omittedCnt),
								"artifactCompletenessReason": nonEmptyStr(v.ArtifactCompletenessReason, "unpushed_commit"),
							},
						}
					}
					if missingDeps, withdrawn := verifyCandidateRemoteDependencies(tx, fresh, v); withdrawn {
						vCopy := v
						vCopy.ArtifactsComplete = false
						vCopy.ArtifactCompletenessReason = "unpushed_commit"
						if len(missingDeps) > 0 {
							vCopy.UnretrievableArtifacts = append([]string(nil), missingDeps...)
						}
						if len(vCopy.UnretrievableArtifacts) == 0 {
							vCopy.UnretrievableArtifacts = candidateRemoteDependentPaths(v)
						}
						if vCopy.PatchDownloadURL != "" && len(vCopy.UnretrievableArtifacts) > 0 {
							vCopy.ArtifactsOmittedCount = len(vCopy.UnretrievableArtifacts)
						} else {
							vCopy.ArtifactsOmittedCount = max(vCopy.ArtifactsOmittedCount, len(vCopy.UnretrievableArtifacts))
						}
						return &deliveryError{
							status:  422,
							code:    "artifacts_incomplete",
							message: formatIncompleteArtifactsMessage(vCopy, "签收"),
							extra: map[string]any{
								"missingArtifacts":           vCopy.UnretrievableArtifacts,
								"artifactsOmittedCount":      max(1, vCopy.ArtifactsOmittedCount),
								"artifactCompletenessReason": "unpushed_commit",
							},
						}
					}
				}
			if reason := h.deliveryProvenanceMismatchReason(tx, fresh, v); reason != "" {
				return &deliveryError{status: 409, code: "candidate_stale", message: reason}
			}
			if reason := h.ruleDriftReason(fresh, v); reason != "" {
				return &deliveryError{status: 409, code: "candidate_stale", message: reason}
			}
			// Formal signer & reviewer gates for designated three-user workflows (legacy topics without signer/reviewer unchanged).
			if fresh.SignerUserID > 0 && authRequired() && actorUID != fresh.SignerUserID {
				return &deliveryError{
					status:  403,
					code:    "forbidden",
					message: fmt.Sprintf("只有指定签收人（%s）可以完成业务签收，其他人不能代签", nonEmptyStr(fresh.SignerName, "指定签收人")),
					current: &fresh,
				}
			}
			if fresh.ReviewerUserID > 0 {
				allSources, _ := tx.ListCollabSources(t.ID)
				sourceByID := make(map[string]domain.CollabSource, len(allSources))
				for _, src := range allSources {
					sourceByID[src.ID] = src
				}
				arts := h.buildCandidateArtifacts(t.ID, v, sourceByID)
				candView := &domain.DeliveryCandidateView{
					DeliveryCandidate: v,
					IsCurrent:         true,
					LatestStage:       latestStage,
				}
				revSummary := h.evaluateFormalReviewInStore(tx, fresh, entries, candView, arts)
				if revSummary == nil || !revSummary.Valid {
					msg := fmt.Sprintf("需先由复核人（%s）对 %s 完成复核通过后才能签收", nonEmptyStr(fresh.ReviewerName, "指定复核人"), nonEmptyStr(v.VersionLabel, "当前版本"))
					code := "review_required"
					if revSummary != nil && revSummary.InvalidReason != "" {
						msg = revSummary.InvalidReason
						code = "review_invalidated"
					}
					return &deliveryError{
						status:  409,
						code:    code,
						message: msg,
						current: &fresh,
						extra:   map[string]any{"review": revSummary},
					}
				}
			}
			// P1-3 (#78): Unadopted late feedback from a prior concurrent return must be
			// explicitly addressed (adopted into a new round OR explicitly ignored by signer)
			// rather than silently discarded during signoff.
			allCmdsForLate, _ := tx.ListCollabCommands(t.ID, 50)
			pendingLate := pendingLateFeedbackEntries(entries, allCmdsForLate, false)
			if len(pendingLate) > 0 {
				if !in.IgnorePendingLateFeedback {
					return &deliveryError{
						status:  409,
						code:    "pending_late_feedback",
						message: fmt.Sprintf("还有 %d 条新一轮开始后的补充意见尚未纳入本轮交付，请先确认纳入下一轮修改，或明确选择忽略后再签收", len(pendingLate)),
						current: &fresh,
						extra: map[string]any{
							"pendingLateFeedback": pendingLate,
							"lateFeedbackCount":   len(pendingLate),
						},
					}
				}
				ignoreSet := make(map[string]bool, len(pendingLate))
				for _, lf := range pendingLate {
					ignoreSet[lf.EntryID] = true
				}
				ignoredAt := time.Now().UTC().Format(time.RFC3339)
				for _, entry := range entries {
					if !ignoreSet[entry.ID] {
						continue
					}
					var meta map[string]any
					if json.Unmarshal([]byte(entry.MetaJSON), &meta) != nil {
						meta = map[string]any{}
					}
					meta["pendingNextRound"] = false
					meta["lateFeedbackDisposition"] = "ignored"
					meta["ignoredBy"] = r.ActorName
					meta["ignoredAt"] = ignoredAt
					if raw, mErr := json.Marshal(meta); mErr == nil {
						entry.MetaJSON = string(raw)
						if _, uErr := tx.UpdateCollabEntry(entry); uErr != nil {
							return uErr
						}
					}
				}
			}
			if review := deliveryReview(tx, t.ProjectID, v.ReviewID); review != nil && review.BlindSpotUnacknowledged > 0 {
				return &deliveryError{status: 422, message: "存在未认领的技术盲区，请先完成研发人工核查后再记录业务验收", unacked: review.BlindSpotUnacknowledged}
			}
		}
		r.CreatedAt = time.Now().UTC()
		summary := fmt.Sprintf("%s · %s (%s)", r.Stage, v.VersionLabel, r.Env)
		if err := appendDeliveryEntry(tx, domain.CollabEntry{

			ID:            r.ID,
			TopicID:       t.ID,
			ParentEntryID: v.ID,
			Kind:          domain.CollabEntryKindAcceptanceReceipt,
			AuthorName:    r.ActorName,
			CommitSHA:     v.CommitOrRef,
			Summary:       summary,
			BodyMarkdown:  fmt.Sprintf("### %s\n\n%s：%s", summary, r.ActorName, r.Note),
		}, r); err != nil {
			return err
		}
		if r.Stage == domain.AcceptanceStageBusinessAccepted && (v.RequiredTargetEnv == "" || r.Env == v.RequiredTargetEnv) && fresh.Status != "resolved" {
			// Atomically mark the topic resolved in the same transaction without bumping UpdatedAt.
			fresh.Status = "resolved"
			if err := tx.SaveCollabTopicMetadata(fresh); err != nil {
				return err
			}
		}
		// Atomically update linked issue status inside the exact same acceptance transaction
		// so issue list, issue drawer, and collab view never diverge.
		if strings.TrimSpace(fresh.LinkedIssueID) != "" {
			nextIssStatus := ""
			switch r.Stage {
			case domain.AcceptanceStageBusinessAccepted:
				if v.RequiredTargetEnv == "" || r.Env == v.RequiredTargetEnv {
					nextIssStatus = "done"
				} else {
					nextIssStatus = "in_review"
				}
			case domain.AcceptanceStageReturned:
				nextIssStatus = "in_progress"
			}
			if nextIssStatus != "" {
				if _, ok := tx.Issue(fresh.LinkedIssueID); ok {
					if _, pErr := tx.PatchIssue(fresh.LinkedIssueID, func(iss *domain.Issue) error {
						iss.Status = nextIssStatus
						return nil
					}); pErr != nil {
						return pErr
					}
					updatedLinkedStatus = nextIssStatus
				}
			}
		}
		return nil
	})
	if replay && err == nil {
		c.JSON(200, r)
		return
	}
	if err == nil && t.LinkedIssueID != "" {
		if updatedLinkedStatus != "" {
			defaultEventHub.publish("issue_changed", t.ProjectID, t.LinkedIssueID)
		} else {
			switch r.Stage {
			case domain.AcceptanceStageBusinessAccepted:
				if acceptedCandidate.RequiredTargetEnv == "" || r.Env == acceptedCandidate.RequiredTargetEnv {
					h.updateLinkedIssueStatus(t, "done")
				} else {
					h.updateLinkedIssueStatus(t, "in_review")
				}
			case domain.AcceptanceStageReturned:
				h.updateLinkedIssueStatus(t, "in_progress")
			}
		}
	}
	if err == nil && !replay {
		defaultEventHub.publish("collab_changed", t.ProjectID, t.ID)
	}
	writeDeliveryResult(c, r, err)
}

func deliveryReview(store *repo.Store, projectID, id string) *domain.DeliveryCodeReviewSummary {
	if id == "" {
		return nil
	}
	rec, ok := store.CodeReview(id)
	if !ok || rec.ProjectID != projectID {
		return &domain.DeliveryCodeReviewSummary{
			ReviewID: id,
			Warning:  "关联的代码审查记录未找到",
		}
	}
	spots := codereview.DetectBlindSpots(rec, rec.DiffPreview)
	s := &domain.DeliveryCodeReviewSummary{
		ReviewID:                id,
		Found:                   true,
		Title:                   rec.Title,
		Verdict:                 rec.Verdict,
		RiskTier:                rec.RiskTier,
		HeadCommit:              rec.HeadCommit,
		Round:                   rec.Round,
		BusinessSignoffStatus:   rec.BusinessSignoffStatus,
		BlindSpots:              spots,
		BlindSpotTotal:          len(spots),
		BlindSpotUnacknowledged: codereview.CountUnacknowledgedBlindSpots(spots),
		Endorsement:             codereview.BuildBusinessEndorsement(rec, spots),
	}
	for _, spot := range spots {
		if spot.Status != "acknowledged" {
			continue
		}
		switch spot.AckAction {
		case "manual_verified":
			s.BlindSpotManualVerified++
		case "spot_check":
			s.BlindSpotSpotChecked++
		}
	}
	s.SpotCheckOnly = s.BlindSpotSpotChecked > 0 && s.BlindSpotManualVerified < len(spots)
	if s.BlindSpotUnacknowledged > 0 {
		s.Warning = fmt.Sprintf("存在 %d 处未认领技术盲区，阻断业务验收", s.BlindSpotUnacknowledged)
	} else if s.BlindSpotSpotChecked > 0 {
		s.Warning = fmt.Sprintf("含 %d 处抽查（spot_check）盲区，未覆盖范围需业务方独立确认", s.BlindSpotSpotChecked)
	}
	return s
}

func isSingleTaskDecisionEntry(e domain.CollabEntry) bool {
	if strings.TrimSpace(e.MetaJSON) == "" {
		return false
	}
	var m struct {
		IsSingleTaskDecision bool `json:"isSingleTaskDecision"`
	}
	return json.Unmarshal([]byte(e.MetaJSON), &m) == nil && m.IsSingleTaskDecision
}

func formalDecisionRevision(entries []domain.CollabEntry) (int, *domain.CollabEntry) {
	rev := 0
	var latest *domain.CollabEntry
	for i := range entries {
		e := &entries[i]
		if e.Stance == "decision" && !isSingleTaskDecisionEntry(*e) {
			rev++
			latest = e
		}
	}
	return rev, latest
}

func formalDecisionRevisionAt(entries []domain.CollabEntry, cutoff time.Time) int {
	rev := 0
	for _, e := range entries {
		if e.Stance == "decision" && !isSingleTaskDecisionEntry(e) && !e.CreatedAt.After(cutoff) {
			rev++
		}
	}
	return rev
}

func requirementDriftReason(t domain.CollabTopic, entries []domain.CollabEntry, v domain.DeliveryCandidate) string {
	if v.ContextVersion > 0 && t.ContextVersion > 0 && t.ContextVersion > v.ContextVersion {
		paths := make([]string, 0, len(v.Artifacts))
		for _, a := range v.Artifacts {
			paths = append(paths, a.Path)
		}
		if fmtLabel := domain.ArtifactFormatLabel(paths); fmtLabel != "" {
			return fmt.Sprintf("需求已更新至 v%d（当前成果基于旧要求 v%d 生成 %s），请按新要求验证后再验收", t.ContextVersion, v.ContextVersion, fmtLabel)
		}
		return fmt.Sprintf("需求已更新至 v%d（当前成果基于旧要求 v%d），请按新要求验证后再验收", t.ContextVersion, v.ContextVersion)
	}
	curRev, latest := formalDecisionRevision(entries)
	if v.HasDecisionRevision && curRev > v.DecisionRevision {
		return fmt.Sprintf("议题决定已更新至修订 R%d（当前成果基于 R%d），须按最新口径复验后再验收", curRev, v.DecisionRevision)
	}
	if latest != nil && !v.CreatedAt.IsZero() && latest.CreatedAt.After(v.CreatedAt) {
		return fmt.Sprintf("议题决定已更新至修订 R%d，当前候选须按最新口径复验后再验收", curRev)
	}
	return ""
}

func deliveryDecision(t domain.CollabTopic, entries []domain.CollabEntry) domain.DeliveryDecisionRevision {
	_, open := collabConsensus(t, entries)
	d := domain.DeliveryDecisionRevision{OpenDisagreements: len(open), ConsensusState: "discussing"}
	rev, latest := formalDecisionRevision(entries)
	d.RevisionNumber = rev
	if latest != nil {
		d.DecisionEntryID, d.Summary, d.AuthorName, d.DecidedAt = latest.ID, latest.Summary, latest.AuthorName, &latest.CreatedAt
		d.ConsensusState = "decided"
	}
	if len(open) > 0 {
		d.ConsensusState = "disputed"
	} else if t.Status == "resolved" {
		d.ConsensusState = "resolved"
	}
	return d
}

func (h *collabHandlers) deliverySheet(c *gin.Context) {
	t, ok := h.topic(c)
	if !ok {
		return
	}
	entries, err := h.repo.ListCollabEntries(t.ID)
	if err != nil {
		collabError(c, 500, err)
		return
	}
	sheet, err := h.buildUnifiedDeliverySheet(t, entries)
	if err != nil {
		collabError(c, 500, err)
		return
	}
	var formalRev *CollabFormalReviewSummary
	if t.ReviewerUserID > 0 {
		var arts []CollabArtifactView
		if sheet.CurrentCandidate != nil {
			sources, _ := h.repo.ListCollabSources(t.ID)
			srcByID := make(map[string]domain.CollabSource, len(sources))
			for _, src := range sources {
				srcByID[src.ID] = src
			}
			arts = h.buildCandidateArtifacts(t.ID, sheet.CurrentCandidate.DeliveryCandidate, srcByID)
		}
		formalRev = h.evaluateFormalReviewInStore(h.repo, t, entries, sheet.CurrentCandidate, arts)
	}
	viewerUID := h.actorUserID(c)
	viewerName := ""
	if viewerUID > 0 {
		viewerName = h.lookupUserDisplayName(viewerUID)
	}
	sheet.FormalReview = formalRev
	sheet.ViewerUserID = viewerUID
	sheet.ViewerName = viewerName
	if formalRev != nil && formalRev.Required && !formalRev.Valid &&
		sheet.CurrentCandidate != nil &&
		sheet.CurrentCandidate.LatestStage != domain.AcceptanceStageReturned &&
		sheet.CurrentCandidate.LatestStage != domain.AcceptanceStageBusinessAccepted {
		sheet.NextOwner = nonEmptyStr(strings.TrimSpace(formalRev.ReviewerName), nonEmptyStr(strings.TrimSpace(sheet.Topic.ReviewerName), sheet.NextOwner))
	}
	sheet.DeliveryStage, sheet.NextGap = computeNextGap(sheet)
	c.JSON(200, sheet)
}

func (h *collabHandlers) buildUnifiedDeliverySheet(t domain.CollabTopic, entries []domain.CollabEntry) (domain.UnifiedDeliverySheet, error) {
	assigneeName := strings.TrimSpace(t.AssigneeName)
	if assigneeName == "" && t.AssigneeUserID > 0 {
		assigneeName = h.lookupUserDisplayName(t.AssigneeUserID)
	}
	reviewerName := strings.TrimSpace(t.ReviewerName)
	if reviewerName == "" && t.ReviewerUserID > 0 {
		reviewerName = h.lookupUserDisplayName(t.ReviewerUserID)
	}
	signerName := strings.TrimSpace(t.SignerName)
	if signerName == "" && t.SignerUserID > 0 {
		signerName = h.lookupUserDisplayName(t.SignerUserID)
	}
	defaultNextOwner := nonEmptyStr(signerName, nonEmptyStr(t.CreatedBy, t.UpdatedBy))
	s := domain.UnifiedDeliverySheet{
		Topic: domain.DeliveryTopicSummary{
			ID:             t.ID,
			ProjectID:      t.ProjectID,
			RepositoryID:   t.RepositoryID,
			Title:          t.Title,
			Status:         t.Status,
			ContextVersion: max(1, t.ContextVersion),
			BaseBranch:     t.BaseBranch,
			HeadCommitSHA:  t.HeadCommitSHA,
			AssigneeUserID: t.AssigneeUserID,
			AssigneeName:   assigneeName,
			ReviewerUserID: t.ReviewerUserID,
			ReviewerName:   reviewerName,
			SignerUserID:   t.SignerUserID,
			SignerName:     signerName,
			CreatedBy:      t.CreatedBy,
			UpdatedBy:      t.UpdatedBy,
			UpdatedAt:      t.UpdatedAt,
		},
		DecisionRevision: deliveryDecision(t, entries), GeneratedAt: time.Now().UTC(),
		Candidates: []domain.DeliveryCandidateView{}, AcceptanceReceipts: []domain.AcceptanceReceipt{}, LinkedAutoTestRuns: []domain.DeliveryAutoTestSummary{},
		NextOwner: defaultNextOwner,
	}
	index := map[string]int{}
	for _, e := range entries {
		switch e.Kind {
		case domain.CollabEntryKindDeliveryCandidate:
			var v domain.DeliveryCandidate
			if err := json.Unmarshal([]byte(e.MetaJSON), &v); err != nil {
				return s, err
			}
			index[v.ID] = len(s.Candidates)
			s.Candidates = append(s.Candidates, domain.DeliveryCandidateView{
				DeliveryCandidate: v,
				Receipts:          []domain.AcceptanceReceipt{},
				AutoTestRuns:      []domain.DeliveryAutoTestSummary{},
			})
			if v.InvalidatedByCandidateID == "" {
				s.CurrentCandidateID = v.ID
			}
		case domain.CollabEntryKindAcceptanceReceipt:
			var r domain.AcceptanceReceipt
			if err := json.Unmarshal([]byte(e.MetaJSON), &r); err != nil {
				return s, err
			}
			s.AcceptanceReceipts = append(s.AcceptanceReceipts, r)
		}
	}
	for i := range s.AcceptanceReceipts {
		r := &s.AcceptanceReceipts[i]
		if j, ok := index[r.CandidateID]; ok {
			v := &s.Candidates[j]
			r.PreservedFromSuperseded = v.InvalidatedByCandidateID != ""
			v.Receipts = append(v.Receipts, *r)
			v.LatestStage = r.Stage
		}
	}
	if len(s.Candidates) > 0 && s.CurrentCandidateID == "" {
		s.CurrentCandidateID = s.Candidates[len(s.Candidates)-1].ID
	}
	seen := map[string]bool{}
	for i := range s.Candidates {
		v := &s.Candidates[i]
		v.CodeReview = deliveryReview(h.repo, t.ProjectID, v.ReviewID)
		for _, run := range defaultAutoTestStore.findRunsForCandidate(t.ProjectID, v.ReviewID, v.CommitOrRef, v.AutoTestRunIDs) {
			summary := domain.DeliveryAutoTestSummary{
				ID:          run.ID,
				CandidateID: v.ID,
				CaseID:      run.CaseID,
				CaseTitle:   run.CaseTitle,
				Status:      run.Status,
				Mode:        run.Mode,
				ReviewID:    run.ReviewID,
				CommitSHA:   run.CommitSHA,
				DurationMs:  run.DurationMs,
				FinishedAt:  run.FinishedAt,
			}
			v.AutoTestRuns = append(v.AutoTestRuns, summary)
			if !seen[run.ID] {
				s.LinkedAutoTestRuns = append(s.LinkedAutoTestRuns, summary)
				seen[run.ID] = true
			}
		}
		if v.InvalidatedByCandidateID != "" {
			v.Stale = true
			if verifiedDelivery(v, "") {
				v.NeedsReverify = true
				v.ReverifyReason = v.InvalidationReason
			}
		}
		if v.ID == s.CurrentCandidateID {
			v.IsCurrent = true
			s.CurrentCandidate = v
			s.LinkedCodeReview = v.CodeReview
			if signerName != "" {
				s.NextOwner = signerName
			} else if v.SourceKind == "loop_verified" {
				s.NextOwner = nonEmptyStr(defaultNextOwner, v.OwnerName)
			} else {
				s.NextOwner = nonEmptyStr(v.OwnerName, s.NextOwner)
			}
			if n := len(v.Receipts); n > 0 {
				s.NextOwner = nonEmptyStr(v.Receipts[n-1].NextOwner, s.NextOwner)
			}
			markReverification(v, s.Candidates[:i], s.DecisionRevision)
			if reason := requirementDriftReason(t, entries, v.DeliveryCandidate); reason != "" {
				v.Stale = true
				v.NeedsReverify = true
				v.ReverifyReason = reason
			}
			if reason := h.deliveryProvenanceMismatchReason(h.repo, t, v.DeliveryCandidate); reason != "" {
				v.Stale = true
				v.NeedsReverify = true
				v.EvidenceComplete = false
				if v.ReverifyReason == "" {
					v.ReverifyReason = reason
				}
			}
			if reason, incompleteMandatory := h.ruleDriftReasonDetailed(t, v.DeliveryCandidate); reason != "" {
				v.Stale = true
				v.NeedsReverify = true
				if incompleteMandatory {
					v.EvidenceComplete = false
				}
				if v.ReverifyReason == "" {
					v.ReverifyReason = reason
				}
			}
			if v.SourceKind == "loop_verified" {
				if v.ArtifactsComplete {
					if missingDeps, withdrawn := verifyCandidateRemoteDependencies(h.repo, t, v.DeliveryCandidate); withdrawn {
						v.ArtifactsComplete = false
						v.OmittedFilesPublishedOnRemote = false
						v.ArtifactCompletenessReason = "unpushed_commit"
						v.GitFetchHint = ""
						if len(missingDeps) > 0 {
							v.UnretrievableArtifacts = append([]string(nil), missingDeps...)
						}
						if len(v.UnretrievableArtifacts) == 0 {
							v.UnretrievableArtifacts = candidateRemoteDependentPaths(v.DeliveryCandidate)
						}
						if v.PatchDownloadURL != "" && len(v.UnretrievableArtifacts) > 0 {
							v.ArtifactsOmittedCount = len(v.UnretrievableArtifacts)
						} else {
							v.ArtifactsOmittedCount = max(v.ArtifactsOmittedCount, len(v.UnretrievableArtifacts))
						}
						v.EvidenceSummary = refreshWithdrawnEvidenceSummary(v.DeliveryCandidate)
					}
				}
				v.NextRoundRules = h.nextRoundOrdinaryRules(t, v.DeliveryCandidate)
			}
		}
	}
	s.DeliveryStage, s.NextGap = computeNextGap(s)
	return s, nil
}

func verifiedDelivery(v *domain.DeliveryCandidateView, env string) bool {
	if v.VerificationStatus == domain.VerificationPassed || v.VerificationStatus == domain.VerificationAcceptedWithException {
		return true
	}
	for _, r := range v.Receipts {
		if (env == "" || r.Env == env) && (r.Stage == domain.AcceptanceStageTechReady || r.Stage == domain.AcceptanceStageBusinessAccepted) {
			return true
		}
	}
	return false
}

func missingLoopEvidence(v domain.DeliveryCandidate) []string {
	var missing []string
	if len(v.DeliverableIssues) > 0 {
		missing = append(missing, v.DeliverableIssues...)
	} else if len(v.MissingFiles) > 0 {
		missing = append(missing, "要求的文件（"+strings.Join(v.MissingFiles, "、")+"）")
	} else if len(v.ViolatingFiles) > 0 {
		missing = append(missing, "违规交付文件（"+strings.Join(v.ViolatingFiles, "、")+"）")
	} else if v.DeliveryKind != "text_answer" {
		ref := strings.TrimSpace(v.CommitOrRef)
		base := strings.TrimSpace(v.BaselineCommit)
		sameAsBase := ref != "" && base != "" && (strings.EqualFold(ref, base) || strings.HasPrefix(base, ref) || strings.HasPrefix(ref, base))
		hasRef := ref != "" && !strings.HasPrefix(ref, "loop:") && !sameAsBase
		hasFile := false
		for _, a := range v.Artifacts {
			if a.Change != "deleted" && strings.TrimSpace(a.Path) != "" {
				hasFile = true
				break
			}
		}
		if !hasRef && !hasFile {
			missing = append(missing, "产物文件或提交引用")
		}
	}
	hasPassed := false
	for _, ck := range v.Checks {
		if ck.Status == "passed" {
			hasPassed = true
			break
		}
	}
	if !hasPassed {
		missing = append(missing, "通过的验证检查")
	}
	if len(missing) == 0 {
		missing = append(missing, "完整验证证据")
	}
	return missing
}

var provenanceSCPGitURLRe = regexp.MustCompile(`^(?:([^@/\s]+)@)?([^:/\s]+):(.+)$`)

func normalizeRepoOriginForProvenance(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if !strings.Contains(s, "://") {
		if m := provenanceSCPGitURLRe.FindStringSubmatch(s); len(m) == 4 {
			host := strings.ToLower(strings.TrimSpace(m[2]))
			p := "/" + strings.TrimLeft(strings.TrimSpace(m[3]), "/")
			p = strings.TrimSuffix(strings.TrimRight(p, "/"), ".git")
			return "ssh://" + host + p
		}
		return strings.TrimSuffix(strings.TrimRight(s, "/"), ".git")
	}
	u, err := url.Parse(s)
	if err != nil {
		return strings.TrimSuffix(strings.TrimRight(s, "/"), ".git")
	}
	scheme := strings.ToLower(strings.TrimSpace(u.Scheme))
	host := strings.ToLower(strings.TrimSpace(u.Host))
	p := strings.TrimSuffix(strings.TrimRight(u.Path, "/"), ".git")
	if scheme == "file" {
		if host != "" && host != "localhost" {
			p = "/" + host + p
		}
		return "file://" + p
	}
	return scheme + "://" + host + p
}

func isNetworkRepoOrigin(norm string) bool {
	return strings.HasPrefix(norm, "http://") || strings.HasPrefix(norm, "https://") || strings.HasPrefix(norm, "ssh://") || strings.HasPrefix(norm, "git://")
}

func parseNetworkRepoOriginForProvenance(norm string) (scheme, host, port, path string, ok bool) {
	u, err := url.Parse(strings.TrimSpace(norm))
	if err != nil {
		return "", "", "", "", false
	}
	scheme = strings.ToLower(strings.TrimSpace(u.Scheme))
	if scheme != "ssh" && scheme != "https" && scheme != "http" && scheme != "git" {
		return "", "", "", "", false
	}
	host = strings.ToLower(strings.TrimSpace(u.Hostname()))
	if host == "" {
		return "", "", "", "", false
	}
	port = strings.TrimSpace(u.Port())
	switch {
	case scheme == "ssh" && port == "22":
		port = ""
	case scheme == "https" && port == "443":
		port = ""
	case scheme == "http" && port == "80":
		port = ""
	case scheme == "git" && port == "9418":
		port = ""
	}
	path = strings.TrimSuffix(strings.TrimRight(strings.TrimSpace(u.Path), "/"), ".git")
	if path == "" || path == "/" {
		return "", "", "", "", false
	}
	return scheme, host, port, path, true
}

func isProvenanceProtocolAlias(a, b string) bool {
	if a == b {
		return true
	}
	isAlias := func(s string) bool { return s == "ssh" || s == "https" || s == "git" }
	return isAlias(a) && isAlias(b)
}

// sameGitOriginForProvenance treats identical normalized origins as matching, strips default
// ports (:443 for https, :80 for http, :22 for ssh, :9418 for git), and allows ssh://, https://,
// and git:// aliases only when lowercased host, non-default port, and case-sensitive repo path match.
func sameGitOriginForProvenance(wantNorm, gotNorm string) bool {
	want := strings.TrimSpace(wantNorm)
	got := strings.TrimSpace(gotNorm)
	if want == "" || got == "" {
		return false
	}
	if want == got {
		return true
	}
	ws, wh, wp, wpath, wok := parseNetworkRepoOriginForProvenance(want)
	gs, gh, gp, gpath, gok := parseNetworkRepoOriginForProvenance(got)
	if !wok || !gok {
		return false
	}
	if !isProvenanceProtocolAlias(ws, gs) {
		return false
	}
	return wh == gh && wp == gp && wpath == gpath
}

func normalizeProvenanceBranch(raw string) string {
	b := strings.TrimSpace(raw)
	return strings.TrimPrefix(b, "refs/heads/")
}

func canonicalLocalOriginPath(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" || isNetworkRepoOrigin(normalizeRepoOriginForProvenance(s)) {
		return ""
	}
	if strings.HasPrefix(strings.ToLower(s), "file://") {
		u, err := url.Parse(s)
		if err != nil {
			return ""
		}
		p := u.Path
		if u.Host != "" && !strings.EqualFold(u.Host, "localhost") {
			p = "/" + u.Host + p
		}
		s = p
	} else if strings.Contains(s, "://") || provenanceSCPGitURLRe.MatchString(s) {
		return ""
	}
	abs, err := filepath.Abs(s)
	if err != nil {
		return filepath.Clean(s)
	}
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		return filepath.Clean(resolved)
	}
	return filepath.Clean(abs)
}

func isHexCommitPrefix(s string) bool {
	s = strings.TrimSpace(s)
	if len(s) < 7 || len(s) > 40 {
		return false
	}
	for _, r := range s {
		if !((r >= '0' && r <= '9') || (r >= 'a' && r <= 'f') || (r >= 'A' && r <= 'F')) {
			return false
		}
	}
	return true
}

func commitSHAMatchesPrefix(commit, want string) bool {
	c := strings.ToLower(strings.TrimSpace(commit))
	w := strings.ToLower(strings.TrimSpace(want))
	if c == "" || w == "" {
		return false
	}
	if c == w {
		return true
	}
	if len(w) >= 7 && strings.HasPrefix(c, w) {
		return true
	}
	if len(c) >= 7 && strings.HasPrefix(w, c) {
		return true
	}
	return false
}

func shortSHADisplay(sha string) string {
	s := strings.TrimSpace(sha)
	if len(s) > 8 {
		return s[:8]
	}
	return s
}

func candidateContainsCommit(store *repo.Store, t domain.CollabTopic, v domain.DeliveryCandidate, wantSHA string) bool {
	want := strings.TrimSpace(wantSHA)
	if want == "" {
		return true
	}
	delivered := nonEmptyStr(strings.TrimSpace(v.HeadCommit), strings.TrimSpace(v.BaselineCommit))
	if commitSHAMatchesPrefix(delivered, want) {
		return true
	}
	if isHexCommitPrefix(v.CommitOrRef) && commitSHAMatchesPrefix(v.CommitOrRef, want) {
		return true
	}
	for _, anc := range v.AncestorCommits {
		if commitSHAMatchesPrefix(anc, want) {
			return true
		}
	}
	if store != nil && delivered != "" && isHexCommitPrefix(delivered) {
		if expRepo, ok := store.Repository(strings.TrimSpace(t.RepositoryID)); ok && strings.TrimSpace(expRepo.LocalPath) != "" {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, "git", "-C", expRepo.LocalPath, "merge-base", "--is-ancestor", want, delivered)
			if cmd.Run() == nil {
				return true
			}
		}
	}
	return false
}

func (h *collabHandlers) deliveryProvenanceMismatchReason(store *repo.Store, t domain.CollabTopic, v domain.DeliveryCandidate) string {
	wantRepoID := strings.TrimSpace(t.RepositoryID)
	gotRepoID := strings.TrimSpace(v.RepositoryID)
	if wantRepoID != "" && gotRepoID != "" && gotRepoID != wantRepoID {
		return fmt.Sprintf("本轮交付来自仓库 %s，与议题指定仓库 %s 不一致，不能验收，请切回正确仓库重新执行", gotRepoID, wantRepoID)
	}
	// Defense-in-depth for mixed old/new deployments: on multi-repo projects, never accept a
	// loop_verified candidate that omitted both repositoryId and repoOrigin provenance.
	if v.SourceKind == "loop_verified" && wantRepoID != "" && store != nil && projectRepoCount(store, t.ProjectID) > 1 && gotRepoID == "" && strings.TrimSpace(v.RepoOrigin) == "" {
		return fmt.Sprintf("本轮交付缺少仓库来源证明（执行端版本过旧或未上报 repositoryId/repoOrigin），多仓库项目 %s 禁止放行来源不明的交付，请升级执行端并重新验证", t.ProjectID)
	}
	if wantRepoID != "" && store != nil && strings.TrimSpace(v.RepoOrigin) != "" {
		gotOrigin := normalizeRepoOriginForProvenance(v.RepoOrigin)
		gotLocalPath := canonicalLocalOriginPath(v.RepoOrigin)
		var expRepo domain.Repository
		hasExpRepo := false
		expOrigin := ""
		expLocalPath := ""
		if er, ok := store.Repository(wantRepoID); ok {
			expRepo = er
			hasExpRepo = true
			if strings.TrimSpace(expRepo.CloneURL) != "" {
				expOrigin = normalizeRepoOriginForProvenance(expRepo.CloneURL)
				if expOrigin != "" && gotOrigin != "" && !sameGitOriginForProvenance(expOrigin, gotOrigin) && isNetworkRepoOrigin(gotOrigin) && isNetworkRepoOrigin(expOrigin) {
					return fmt.Sprintf("本轮交付仓库来源（%s）与议题指定仓库 %s（%s）不一致，不能验收，请切回正确仓库重新执行", gotOrigin, wantRepoID, expOrigin)
				}
			}
			if strings.TrimSpace(expRepo.LocalPath) != "" {
				expLocalPath = canonicalLocalOriginPath(expRepo.LocalPath)
			}
		}
		for _, other := range store.Repositories() {
			if other.ID == wantRepoID {
				continue
			}
			if gotOrigin != "" && strings.TrimSpace(other.CloneURL) != "" {
				otherOrigin := normalizeRepoOriginForProvenance(other.CloneURL)
				if !(hasExpRepo && expOrigin != "" && sameGitOriginForProvenance(expOrigin, otherOrigin)) && sameGitOriginForProvenance(otherOrigin, gotOrigin) {
					return fmt.Sprintf("本轮交付来自其他已登记仓库 %s（%s），与议题指定仓库 %s 不一致，不能验收", other.ID, gotOrigin, wantRepoID)
				}
			}
			if gotLocalPath != "" && strings.TrimSpace(other.LocalPath) != "" {
				otherLocal := canonicalLocalOriginPath(other.LocalPath)
				if otherLocal != "" && otherLocal != expLocalPath && gotLocalPath == otherLocal {
					return fmt.Sprintf("本轮交付来自其他已登记本地仓库 %s（%s），与议题指定仓库 %s 不一致，不能验收", other.ID, otherLocal, wantRepoID)
				}
			}
		}
	}
	if wantWT := strings.TrimSpace(t.BoundWorkspaceID); wantWT != "" && v.SourceKind == "loop_verified" {
		gotWT := strings.TrimSpace(v.WorktreeID)
		if gotWT == "" {
			return fmt.Sprintf("本轮交付未记录所属团队工作区，无法确认是否来自指定工作区 %s，不能验收，请在指定工作区重新执行", wantWT)
		}
		if gotWT != wantWT {
			return fmt.Sprintf("本轮交付来自工作区 %s，与议题指定工作区 %s 不一致，不能验收，请切回指定工作区重新执行", gotWT, wantWT)
		}
	}
	gotBranch := normalizeProvenanceBranch(v.Branch)
	wantBranch := normalizeProvenanceBranch(v.ExpectedBranch)
	topicBranch := normalizeProvenanceBranch(t.BaseBranch)
	verifiedTakeoverBranch := isVerifiedTakeoverBranchForTopic(t.ID, topicBranch, gotBranch, wantBranch)
	if topicBranch != "" && gotBranch != "" && gotBranch != topicBranch && !verifiedTakeoverBranch {
		return fmt.Sprintf("本轮交付来自工作分支 %s，与议题指定分支 %s 不一致，不能验收，请切回正确分支重新执行", gotBranch, topicBranch)
	}
	if wantBranch != "" && gotBranch != "" && gotBranch != wantBranch && !(verifiedTakeoverBranch && wantBranch == topicBranch) {
		return fmt.Sprintf("本轮交付来自工作分支 %s，与要求分支 %s 不一致，不能验收，请切回正确分支重新执行", gotBranch, wantBranch)
	}
	if wantSHA := strings.TrimSpace(t.HeadCommitSHA); wantSHA != "" && v.SourceKind == "loop_verified" {
		if !candidateContainsCommit(store, t, v, wantSHA) {
			delivered := nonEmptyStr(strings.TrimSpace(v.HeadCommit), strings.TrimSpace(v.BaselineCommit))
			return fmt.Sprintf("本轮交付基于提交 %s，与议题指定提交 %s 不兼容（未包含该提交），不能验收，请切回目标提交重新执行", nonEmptyStr(shortSHADisplay(delivered), "未知"), shortSHADisplay(wantSHA))
		}
	}
	return ""
}

func (h *collabHandlers) ruleDriftReason(t domain.CollabTopic, v domain.DeliveryCandidate) string {
	reason, _ := h.ruleDriftReasonDetailed(t, v)
	return reason
}

func (h *collabHandlers) ruleDriftReasonDetailed(t domain.CollabTopic, v domain.DeliveryCandidate) (string, bool) {
	if strings.TrimSpace(t.ProjectID) == "" {
		return "", false
	}
	if len(v.AppliedRules) == 0 && v.SourceKind != "loop_verified" {
		return "", false
	}
	tid := defaultTenantStore.projectTenant(t.ProjectID)
	now := time.Now().UTC()
	appliedByID := make(map[string]domain.CollabRuleRef, len(v.AppliedRules))
	for _, ar := range v.AppliedRules {
		appliedByID[ar.ID] = ar
		if ar.Mandatory && ar.Truncated {
			return fmt.Sprintf("强制规则「%s」在派发时发生截断，未完整送达执行器，请复验", nonEmptyStr(ar.Title, ar.ID)), true
		}
		if ar.Mandatory && strings.TrimSpace(ar.DeliveredContentHash) != "" && strings.TrimSpace(ar.ContentHash) != "" && ar.DeliveredContentHash != ar.ContentHash {
			return fmt.Sprintf("强制规则「%s」实际送达内容与已批准原文摘要不一致，请复验", nonEmptyStr(ar.Title, ar.ID)), true
		}
		it, found := defaultSharedKBStore.get(tid, ar.ID)
		if !found || isSharedKBInactive(it, now) || !isSharedKBApproved(it) {
			return fmt.Sprintf("已应用规则「%s」已撤销或失效，请按最新团队规则复验", nonEmptyStr(ar.Title, ar.ID)), false
		}
		if effectiveSharedKBScope(it) == "project" && strings.TrimSpace(it.SourceProjectID) != strings.TrimSpace(t.ProjectID) {
			return fmt.Sprintf("已应用规则「%s」不再适用于当前项目，请按最新团队规则复验", nonEmptyStr(it.Title, ar.ID)), false
		}
		if max(1, it.Version) > max(1, ar.Version) {
			return fmt.Sprintf("已应用规则「%s」已更新至 v%d，请按最新团队规则复验", nonEmptyStr(it.Title, ar.ID), it.Version), false
		}
	}
	if v.SourceKind == "loop_verified" {
		current, _, omittedMandatory, _ := h.resolveEffectiveRulesDetailed(t, "", 10)
		for _, cur := range current {
			if _, ok := appliedByID[cur.ID]; ok {
				continue
			}
			// Mandatory rules must always have been applied regardless of when the candidate finished.
			// Newly approved ordinary rules do not force team-wide reruns; they surface as nextRoundRules.
			if cur.Mandatory {
				return fmt.Sprintf("缺少当前生效的强制规则「%s」，请按最新团队规则复验", nonEmptyStr(cur.Title, cur.ID)), true
			}
		}
		for _, om := range omittedMandatory {
			if _, ok := appliedByID[om.ID]; ok {
				continue
			}
			return fmt.Sprintf("强制规则「%s」因超出预算未送达执行器，请精简规则后复验", nonEmptyStr(om.Title, om.ID)), true
		}
	}
	return "", false
}

func (h *collabHandlers) nextRoundOrdinaryRules(t domain.CollabTopic, v domain.DeliveryCandidate) []domain.CollabRuleRef {
	if strings.TrimSpace(t.ProjectID) == "" || v.SourceKind != "loop_verified" {
		return nil
	}
	applied := make(map[string]bool, len(v.AppliedRules))
	for _, ar := range v.AppliedRules {
		applied[ar.ID] = true
	}
	current, _ := h.resolveEffectiveRules(t, "", 10)
	var out []domain.CollabRuleRef
	for _, cur := range current {
		if cur.Mandatory || applied[cur.ID] {
			continue
		}
		out = append(out, cur)
	}
	return out
}

func requiredDeliveryEnv(v *domain.DeliveryCandidateView) string {
	if v.RequiredTargetEnv != "" {
		return v.RequiredTargetEnv
	}
	return v.TargetEnv
}

func markReverification(v *domain.DeliveryCandidateView, prior []domain.DeliveryCandidateView, d domain.DeliveryDecisionRevision) {
	for i := len(prior) - 1; i >= 0; i-- {
		p := &prior[i]
		if !verifiedDelivery(p, "") {
			continue
		}
		resolved := verifiedDelivery(v, requiredDeliveryEnv(v))
		items := v.AffectedItems
		if len(items) == 0 && !resolved {
			items = []string{fmt.Sprintf("%s (%s) 原有验证结论", p.VersionLabel, deliveryEnvLabel(p.TargetEnv))}
		}
		for _, item := range items {
			v.ReverifyItems = append(v.ReverifyItems, domain.ReverifyItem{
				Item:                 item,
				PreviousCandidateID:  p.ID,
				PreviousVersionLabel: p.VersionLabel,
				PreviousStatus:       p.VerificationStatus,
				PreviousEnv:          p.TargetEnv,
				Reason:               nonEmptyStr(p.InvalidationReason, "新候选变更影响既有验证结论"),
				Resolved:             resolved,
			})
		}
		if !resolved {
			v.NeedsReverify = true
			v.ReverifyReason = nonEmptyStr(p.InvalidationReason, fmt.Sprintf("%s 替换 %s，受影响项须重新验证", v.VersionLabel, p.VersionLabel))
		}
		break
	}
	if d.DecidedAt != nil && d.DecidedAt.After(v.CreatedAt) {
		v.Stale = true
		v.NeedsReverify = true
		v.ReverifyReason = fmt.Sprintf("议题决定已更新至修订 R%d，当前候选须按最新口径复验", d.RevisionNumber)
	}
}

func deliveryEnvLabel(env string) string {
	switch env {
	case domain.DeliveryEnvLocalSample:
		return "本地样例"
	case domain.DeliveryEnvStaging:
		return "预发环境"
	case domain.DeliveryEnvCustomerIntranet:
		return "客户内网"
	case domain.DeliveryEnvProduction:
		return "生产环境"
	}
	return env
}

func computeNextGap(s domain.UnifiedDeliverySheet) (string, string) {
	suffix := ""
	if s.NextOwner != "" {
		suffix = " · 责任人：" + s.NextOwner
	}
	v := s.CurrentCandidate
	if v == nil {
		if n := s.DecisionRevision.OpenDisagreements; n > 0 {
			return "not_started", fmt.Sprintf("存在 %d 条未解决分歧 · 待拍板并登记交付候选", n) + suffix
		}
		return "not_started", "尚无交付候选 · 待登记 V1 候选与验证证据" + suffix
	}
	var last domain.AcceptanceReceipt
	reqEnv := requiredDeliveryEnv(v)
	acceptedTarget := false
	for _, r := range v.Receipts {
		last = r
		if r.Stage == domain.AcceptanceStageBusinessAccepted && (r.Env == reqEnv || r.Env == domain.DeliveryEnvCustomerIntranet || r.Env == domain.DeliveryEnvProduction) {
			acceptedTarget = true
		}
	}
	label := v.VersionLabel
	switch {
	case v.LatestStage == domain.AcceptanceStageReturned:
		return "returned", fmt.Sprintf("%s 已退回（%s）· 待修复并登记新候选", label, strings.Join(strings.Fields(last.Note), " ")) + suffix
	case v.VerificationStatus == domain.VerificationFailed:
		return "returned", fmt.Sprintf("%s %s 验证失败 · 待修复并重验", label, deliveryEnvLabel(v.TargetEnv)) + suffix
	case v.Stale && v.NeedsReverify && v.VerificationStatus == domain.VerificationPassed && len(v.DeliverableIssues) == 0:
		if v.ReverifyReason != "" {
			return "needs_reverify", label + " 须复验：" + v.ReverifyReason + suffix
		}
		return "needs_reverify", label + " 须按最新要求重验" + suffix
	case v.SourceKind == "loop_verified" && !v.EvidenceComplete:
		return "in_verification", fmt.Sprintf("%s 证据待补齐 · 缺少%s", label, strings.Join(missingLoopEvidence(v.DeliveryCandidate), "、")) + suffix
	case v.SourceKind == "loop_verified" && !v.ArtifactsComplete && (v.ArtifactsOmittedCount > 0 || len(v.UnretrievableArtifacts) > 0 || len(v.RemoteDependencies) > 0):
		return "in_verification", fmt.Sprintf("%s 交付文件不完整 · 暂不能复核或签收", label) + suffix
	case v.CodeReview != nil && v.CodeReview.BlindSpotUnacknowledged > 0:
		return "in_verification", fmt.Sprintf("%s 存在 %d 处未认领技术盲区 · 待研发人工核查", label, v.CodeReview.BlindSpotUnacknowledged) + suffix
	case v.NeedsReverify:
		if len(v.ReverifyItems) > 0 && !v.ReverifyItems[0].Resolved {
			return "needs_reverify", fmt.Sprintf("%s 变更需重验（%d 项受影响 · 已保留 %s 接收记录）", label, len(v.ReverifyItems), v.ReverifyItems[0].PreviousVersionLabel) + suffix
		}
		if v.ReverifyReason != "" {
			return "needs_reverify", label + " 须复验：" + v.ReverifyReason + suffix
		}
		return "needs_reverify", label + " 须按最新决定重验" + suffix
	case v.LatestStage != domain.AcceptanceStageBusinessAccepted && s.FormalReview != nil && s.FormalReview.Required && !s.FormalReview.Valid &&
		(v.VerificationStatus == domain.VerificationPassed || v.LatestStage == domain.AcceptanceStageTechReady):
		reviewer := nonEmptyStr(strings.TrimSpace(s.FormalReview.ReviewerName), nonEmptyStr(strings.TrimSpace(s.Topic.ReviewerName), "指定复核人"))
		if s.FormalReview.Status == "invalidated" {
			return "tech_ready", fmt.Sprintf("%s 复核已失效 · 待 %s 重新复核", label, reviewer)
		}
		return "tech_ready", fmt.Sprintf("样例通过，待 %s 复核", reviewer)
	case v.LatestStage != domain.AcceptanceStageBusinessAccepted && v.TargetEnv == domain.DeliveryEnvLocalSample && !acceptedTarget &&
		(v.VerificationStatus == domain.VerificationPassed || v.LatestStage == domain.AcceptanceStageTechReady):
		if reqEnv != "" && reqEnv != domain.DeliveryEnvLocalSample {
			return "awaiting_target_env", "样例已绿 · 待" + deliveryEnvLabel(reqEnv) + "验证" + suffix
		}
		return "tech_ready", "样例通过，可验收" + suffix
	case v.VerificationStatus == domain.VerificationUnverified && v.LatestStage == "":
		return "in_verification", label + " 待" + deliveryEnvLabel(v.TargetEnv) + "验证" + suffix
	case v.LatestStage == domain.AcceptanceStageBusinessAccepted:
		acceptedSuffix := suffix
		if actor := strings.TrimSpace(last.ActorName); actor != "" {
			acceptedSuffix = " · 签收人：" + actor
		}
		if v.RequiredTargetEnv != "" && last.Env != v.RequiredTargetEnv {
			return "awaiting_target_env", fmt.Sprintf("%s 已在%s完成业务验收 · 待%s验证", label, deliveryEnvLabel(last.Env), deliveryEnvLabel(v.RequiredTargetEnv)) + acceptedSuffix
		}
		if v.VerificationStatus == domain.VerificationAcceptedWithException {
			return "business_accepted", fmt.Sprintf("%s 已带例外业务接受（%s）", label, last.Note) + acceptedSuffix
		}
		return "business_accepted", fmt.Sprintf("%s 已在%s完成业务验收", label, deliveryEnvLabel(last.Env)) + acceptedSuffix
	case v.CodeReview != nil && v.CodeReview.SpotCheckOnly:
		return "tech_ready", fmt.Sprintf("%s 技术就绪（含 %d 处抽查）· 待业务方独立确认", label, v.CodeReview.BlindSpotSpotChecked) + suffix
	default:
		return "tech_ready", label + " 技术可交 · 待业务方验收确认" + suffix
	}
}

func formatIncompleteArtifactsMessage(c domain.DeliveryCandidate, actionLabel string) string {
	missing := c.UnretrievableArtifacts
	preview := missing
	if len(preview) > 6 {
		preview = append(append([]string(nil), preview[:6]...), fmt.Sprintf("等 %d 项", len(missing)))
	}
	missingText := strings.Join(preview, "、")
	if missingText == "" {
		missingText = fmt.Sprintf("%d 个超限文件", max(1, c.ArtifactsOmittedCount))
	}
	shortHead := strings.TrimSpace(c.HeadCommit)
	if len(shortHead) > 8 {
		shortHead = shortHead[:8]
	}
	switch strings.TrimSpace(c.ArtifactCompletenessReason) {
	case "legacy_companion_unverified":
		return fmt.Sprintf(
			"当前执行端版本较旧，未提供超限文件的共享仓库核对证明（仅直链上传 %d/%d，未核对 %d 项：%s），暂不能%s；请升级执行端后重新交付",
			c.ArtifactsDownloadable, c.ArtifactsTotal, c.ArtifactsOmittedCount, missingText, actionLabel,
		)
	case "unpushed_commit":
		commitHint := ""
		if shortHead != "" {
			commitHint = "（" + shortHead + "）"
		}
		missingCount := len(missing)
		if missingCount == 0 {
			missingCount = max(1, c.ArtifactsOmittedCount)
		}
		if c.PatchDownloadURL != "" {
			if len(c.PatchDeltaPaths) > 0 {
				return fmt.Sprintf(
					"交付文件尚未完整同步到共享仓库：增量补丁依赖的 %d 份原件无法从共享仓库取回（%s），暂不能%s；请先推送对应基线提交或补传完整文件后重新交付",
					missingCount, missingText, actionLabel,
				)
			}
			return fmt.Sprintf(
				"交付文件尚未完整同步到共享仓库：仍有 %d 份先前依赖文件无法通过补丁或 Git 取全（%s），暂不能%s；请先推送对应提交或补传文件后重新交付",
				missingCount, missingText, actionLabel,
			)
		}
		return fmt.Sprintf(
			"交付文件尚未同步到共享仓库：仅直链上传 %d/%d 个改动文件，其余 %d 个虽已本地提交%s但未推送到共享仓库，同事无法通过 Git 取全（%s），暂不能%s；请先推送提交或补传文件后重新交付",
			c.ArtifactsDownloadable, c.ArtifactsTotal, missingCount, commitHint, missingText, actionLabel,
		)
	default:
		unretCount := len(missing)
		if unretCount > 0 && unretCount != c.ArtifactsOmittedCount {
			return fmt.Sprintf(
				"交付文件不完整：仅单独上传 %d/%d 个改动文件（其余 %d 个超限文件中有 %d 项未提交或提交后已被修改，无法通过附件或 Git 取全：%s），暂不能%s；请先在执行端提交并推送后重新交付",
				c.ArtifactsDownloadable, c.ArtifactsTotal, c.ArtifactsOmittedCount, unretCount, missingText, actionLabel,
			)
		}
		return fmt.Sprintf(
			"交付文件不完整：仅单独上传 %d/%d 个改动文件，其余 %d 个超限且未提交到共享仓库，无法通过附件或 Git 取全（%s），暂不能%s；请先在执行端提交并推送后重新交付",
			c.ArtifactsDownloadable, c.ArtifactsTotal, c.ArtifactsOmittedCount, missingText, actionLabel,
		)
	}
}

func resolveLocalGitRepoPathForCheck(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if strings.HasPrefix(strings.ToLower(s), "file://") {
		if u, err := url.Parse(s); err == nil && strings.TrimSpace(u.Path) != "" {
			s = u.Path
		}
	}
	if strings.Contains(s, "://") {
		return ""
	}
	// Reject SCP-style git@host:path
	if !filepath.IsAbs(s) && strings.Contains(s, ":") && strings.Contains(s, "@") {
		return ""
	}
	if !filepath.IsAbs(s) {
		return ""
	}
	if info, err := os.Stat(s); err == nil && info.IsDir() {
		return s
	}
	return ""
}

func omittedArtifactPaths(artifacts []domain.DeliveryArtifact) []string {
	var out []string
	for _, a := range artifacts {
		if a.Change == "patch" || a.Change == "deleted" || strings.TrimSpace(a.URL) != "" {
			continue
		}
		if p := strings.TrimSpace(a.Path); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func candidatePatchCoveredSet(c domain.DeliveryCandidate) map[string]bool {
	if strings.TrimSpace(c.PatchDownloadURL) == "" {
		return nil
	}
	deltaSet := make(map[string]bool, len(c.PatchDeltaPaths))
	for _, p := range c.PatchDeltaPaths {
		if k := strings.ToLower(strings.TrimSpace(p)); k != "" {
			deltaSet[k] = true
		}
	}
	covered := make(map[string]bool)
	if len(c.PatchCoveredPaths) > 0 || len(c.PatchDeltaPaths) > 0 {
		for _, p := range c.PatchCoveredPaths {
			if k := strings.ToLower(strings.TrimSpace(p)); k != "" && !deltaSet[k] {
				covered[k] = true
			}
		}
		return covered
	}
	// Backward compatibility when older/test payloads set PatchDownloadURL without explicit PatchCoveredPaths/PatchDeltaPaths:
	// ONLY brand-new "added" files are self-contained; modified files require a retrievable base commit!
	for _, a := range c.Artifacts {
		if a.Change == "patch" || a.Change == "deleted" {
			continue
		}
		if !strings.EqualFold(strings.TrimSpace(a.Change), "added") {
			continue
		}
		if k := strings.ToLower(strings.TrimSpace(a.Path)); k != "" {
			covered[k] = true
		}
	}
	return covered
}

func candidateRemoteDependentPaths(c domain.DeliveryCandidate) []string {
	patchCovered := candidatePatchCoveredSet(c)
	var out []string
	addIfUncovered := func(paths ...string) {
		for _, raw := range paths {
			p := strings.TrimSpace(raw)
			if p == "" || patchCovered[strings.ToLower(p)] {
				continue
			}
			out = appendUniqueFold(out, p)
		}
	}
	for _, dep := range c.RemoteDependencies {
		addIfUncovered(dep.Path)
	}
	addIfUncovered(c.RemoteArtifactPaths...)
	addIfUncovered(c.UnretrievableArtifacts...)
	addIfUncovered(omittedArtifactPaths(c.Artifacts)...)
	return out
}

func candidateEffectiveRemoteDeps(c domain.DeliveryCandidate) []domain.DeliveryRemoteDependency {
	if c.SourceKind != "loop_verified" {
		return nil
	}
	patchCovered := candidatePatchCoveredSet(c)
	seen := map[string]bool{}
	var out []domain.DeliveryRemoteDependency
	addDep := func(d domain.DeliveryRemoteDependency) {
		p := strings.TrimSpace(d.Path)
		if p == "" {
			return
		}
		k := strings.ToLower(p)
		if patchCovered[k] || seen[k] {
			return
		}
		seen[k] = true
		d.Path = p
		out = append(out, d)
	}
	for _, dep := range c.RemoteDependencies {
		addDep(dep)
	}
	// Only synthesize fallback remote dependencies from RemoteArtifactPaths or omitted artifacts
	// when the candidate actually recorded remote-dependent paths or omitted files with a real
	// headCommit (never on synthetic metadata-only test candidates where HeadCommit == "").
	if len(c.RemoteArtifactPaths) > 0 || (c.PatchDownloadURL == "" && c.ArtifactsOmittedCount > 0 && strings.TrimSpace(c.HeadCommit) != "") {
		for _, p := range candidateRemoteDependentPaths(c) {
			addDep(domain.DeliveryRemoteDependency{
				Path:         p,
				RepositoryID: strings.TrimSpace(c.RepositoryID),
				RepoOrigin:   strings.TrimSpace(c.RepoOrigin),
				HeadCommit:   strings.TrimSpace(c.HeadCommit),
				PublishedRef: strings.TrimSpace(c.PublishedRef),
			})
		}
	}
	return out
}

func candidateAncestorsContain(c domain.DeliveryCandidate, commit string) bool {
	commit = strings.TrimSpace(commit)
	if commit == "" {
		return false
	}
	if strings.EqualFold(strings.TrimSpace(c.HeadCommit), commit) {
		return true
	}
	for _, anc := range c.AncestorCommits {
		if strings.EqualFold(strings.TrimSpace(anc), commit) {
			return true
		}
	}
	return false
}

// verifyCandidateRemoteDependencies checks live shared-remote reachability for EVERY
// file path that recipients must retrieve via Git — including dependencies inherited
// from earlier rounds (V1/V2) even when the current round (V3) has a changes.patch
// covering only V3's own files!
func verifyCandidateRemoteDependencies(store *repo.Store, t domain.CollabTopic, c domain.DeliveryCandidate) (missingPaths []string, withdrawn bool) {
	if c.SourceKind != "loop_verified" {
		return nil, false
	}
	type checkRes struct {
		checked bool
		present bool
	}
	cache := map[string]checkRes{}
	checkCommit := func(repoID, repoOrigin, commit string) (bool, bool) {
		rid := nonEmptyStr(strings.TrimSpace(repoID), nonEmptyStr(strings.TrimSpace(c.RepositoryID), strings.TrimSpace(t.RepositoryID)))
		orig := nonEmptyStr(strings.TrimSpace(repoOrigin), strings.TrimSpace(c.RepoOrigin))
		commit = strings.TrimSpace(commit)
		if commit == "" {
			return false, false
		}
		k := rid + "\x00" + orig + "\x00" + strings.ToLower(commit)
		if v, ok := cache[k]; ok {
			return v.checked, v.present
		}
		chk, pres := verifyCommitExistsInBoundLocalRepo(store, t, rid, orig, commit)
		cache[k] = checkRes{checked: chk, present: pres}
		return chk, pres
	}

	deps := candidateEffectiveRemoteDeps(c)
	curHead := strings.TrimSpace(c.HeadCommit)
	for _, dep := range deps {
		depHead := nonEmptyStr(strings.TrimSpace(dep.HeadCommit), curHead)
		if depHead == "" {
			missingPaths = appendUniqueFold(missingPaths, dep.Path)
			withdrawn = true
			continue
		}
		checked, present := checkCommit(dep.RepositoryID, dep.RepoOrigin, depHead)
		if checked && !present {
			// If current candidate's own HeadCommit descends from depHead AND is reachable on remote,
			// recipients can still retrieve dep.Path from curHead!
			if curHead != "" && !strings.EqualFold(curHead, depHead) && candidateAncestorsContain(c, depHead) {
				if chkCur, presCur := checkCommit(c.RepositoryID, c.RepoOrigin, curHead); chkCur && presCur {
					continue
				}
			}
			missingPaths = appendUniqueFold(missingPaths, dep.Path)
			withdrawn = true
		}
	}
	if len(deps) == 0 && c.PatchDownloadURL == "" && c.ArtifactsOmittedCount > 0 && c.OmittedFilesCommittedInHead && curHead != "" {
		if checked, present := checkCommit(c.RepositoryID, c.RepoOrigin, curHead); checked && !present {
			withdrawn = true
		}
	}
	return missingPaths, withdrawn
}

func refreshWithdrawnEvidenceSummary(c domain.DeliveryCandidate) string {
	base := strings.TrimSpace(c.EvidenceSummary)
	for _, marker := range []string{
		"（验证证据齐全；",
		"（已补推先前提交",
		"（交付文件尚未同步到共享仓库",
		"（交付文件尚未完整同步到共享仓库",
		"（交付文件不完整",
		"（共享仓库分支或提交已不可用",
	} {
		if idx := strings.Index(base, marker); idx >= 0 {
			base = strings.TrimSpace(base[:idx])
		}
	}
	missing := append([]string(nil), c.UnretrievableArtifacts...)
	if len(missing) == 0 {
		missing = candidateRemoteDependentPaths(c)
	}
	count := len(missing)
	if count == 0 {
		count = max(1, c.ArtifactsOmittedCount)
	}
	warn := fmt.Sprintf("共享仓库分支或提交已不可用，无法通过 Git 取回这 %d 份文件", count)
	if len(missing) > 0 {
		preview := missing
		if len(preview) > 6 {
			preview = append(append([]string(nil), preview[:6]...), fmt.Sprintf("等 %d 项", len(missing)))
		}
		warn += "（" + strings.Join(preview, "、") + "）"
	}
	warn += "；请重新推送提交或补传文件后重新交付"
	if base == "" {
		return warn
	}
	return base + "（" + warn + "）"
}

// verifyCommitExistsInBoundLocalRepo performs a read-only check against a locally reachable
// shared Git repository configured on the project (e.g. local bare repo or mirror) to verify
// that headCommit is reachable from at least one live branch or tag ref (not merely a dangling
// object left behind after branch deletion).
func verifyCommitExistsInBoundLocalRepo(store *repo.Store, t domain.CollabTopic, repoID, repoOrigin, headCommit string) (checked bool, present bool) {
	checked, present, _ = verifyCommitReachableInBoundLocalRepo(store, t, repoID, repoOrigin, headCommit)
	return checked, present
}

func verifyCommitReachableInBoundLocalRepo(store *repo.Store, t domain.CollabTopic, repoID, repoOrigin, headCommit string) (checked bool, present bool, publishedRef string) {
	headCommit = strings.TrimSpace(headCommit)
	if headCommit == "" {
		return false, false, ""
	}
	var candidates []string
	if store != nil {
		id := nonEmptyStr(strings.TrimSpace(repoID), strings.TrimSpace(t.RepositoryID))
		if id != "" {
			if r, ok := store.Repository(id); ok {
				if p := resolveLocalGitRepoPathForCheck(r.CloneURL); p != "" {
					candidates = append(candidates, p)
				}
				if p := resolveLocalGitRepoPathForCheck(r.LocalPath); p != "" {
					candidates = append(candidates, p)
				}
			}
		}
	}
	if p := resolveLocalGitRepoPathForCheck(repoOrigin); p != "" {
		candidates = append(candidates, p)
	}
	wantBranchRef := ""
	if b := strings.TrimSpace(t.BaseBranch); b != "" && b != "HEAD" {
		wantBranchRef = "refs/heads/" + b
	}
	for _, repoDir := range candidates {
		// Ensure repoDir is actually a git repository (bare or worktree) before checking.
		isGit := false
		if _, err := os.Stat(filepath.Join(repoDir, "HEAD")); err == nil {
			isGit = true
		} else if _, err := os.Stat(filepath.Join(repoDir, ".git")); err == nil {
			isGit = true
		}
		if !isGit {
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		cmd := exec.CommandContext(ctx, "git", "-C", repoDir, "for-each-ref", "--format=%(refname)", "--contains", headCommit, "refs/heads", "refs/tags")
		out, err := cmd.Output()
		cancel()
		if err != nil {
			return true, false, ""
		}
		var firstHead, firstTag string
		for _, ln := range strings.Split(string(out), "\n") {
			ref := strings.TrimSpace(ln)
			if ref == "" {
				continue
			}
			if wantBranchRef != "" && ref == wantBranchRef {
				return true, true, ref
			}
			if strings.HasPrefix(ref, "refs/heads/") && firstHead == "" {
				firstHead = ref
			} else if strings.HasPrefix(ref, "refs/tags/") && firstTag == "" {
				firstTag = ref
			}
		}
		if firstHead != "" {
			return true, true, firstHead
		}
		if firstTag != "" {
			return true, true, firstTag
		}
		return true, false, ""
	}
	return false, false, ""
}
