package httpapi

import (
	"agentflow/internal/domain"
	"strings"
	"testing"
)

func TestCollabDeliverySheetIssue10Step2Lifecycle(t *testing.T) {
	t.Setenv("AGENTFLOW_AUTOTEST_DIR", t.TempDir())
	oldTests := defaultAutoTestStore
	t.Cleanup(func() { defaultAutoTestStore = oldTests })
	defaultAutoTestStore = &autoTestStore{}

	h, store := collabTestServer(t)

	// Seed a topic with a confirmed decision (Revision R1) — topic is even marked "resolved"
	// to prove topic.Status=="resolved" never masks pending target-env verification.
	topic := collabDecode[domain.CollabTopic](t, collabRequest(t, h, "POST", "/api/collab/topics", map[string]any{
		"title":       "交易接口新旧金额单位与重复通知幂等",
		"projectId":   "proj-pay",
		"status":      "resolved",
		"docMarkdown": "兼容分/元单位映射，并按 notify_id 幂等防重复入账。",
	}, 201))
	base := "/api/collab/topics/" + topic.ID
	collabRequest(t, h, "POST", base+"/entries", map[string]any{
		"kind": "debate_reply", "stance": "decision", "summary": "确认以 notify_id 为幂等键", "bodyMarkdown": "新旧金额统一转分入账",
	}, 201)

	// Seed CodeReview for V2 with 1 spot_check blind spot, and 2 AutoTestRuns (1 linked to V2, 1 unrelated in same project).
	if err := store.PutCodeReview(domain.CodeReviewRecord{
		ID: "rev-v2", ProjectID: "proj-pay", Title: "V2 幂等修复审查", HeadCommit: "commit-v2", Verdict: "pass", RiskTier: "RED_LINE",
		BlindSpots: []domain.BlindSpotItem{{
			ID: "bs-map-1", Kind: "dynamic_sql", Title: "金额映射动态 SQL", File: "pay/callback.go", Line: 42,
			Status: "acknowledged", AckAction: "spot_check", AckedBy: "林夏", Verifier: "林夏", AckNote: "抽查2组样本",
		}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := defaultAutoTestStore.appendRun(AutoTestRun{
		ID: "at-v2", ProjectID: "proj-pay", CaseID: "case-dup-notify", CaseTitle: "重复通知幂等", ReviewID: "rev-v2", CommitSHA: "commit-v2", Status: "passed",
	}); err != nil {
		t.Fatal(err)
	}
	if err := defaultAutoTestStore.appendRun(AutoTestRun{
		ID: "at-other-ticket", ProjectID: "proj-pay", CaseID: "case-other", ReviewID: "rev-unrelated", CommitSHA: "commit-other", Status: "passed",
	}); err != nil {
		t.Fatal(err)
	}

	// --- Step 2.1: V1 duplicate-credit returned ---
	v1 := collabDecode[domain.DeliveryCandidate](t, collabRequest(t, h, "POST", base+"/candidates", map[string]any{
		"versionLabel":       "V1",
		"commitOrRef":        "commit-v1",
		"targetEnv":          "local_sample",
		"verificationStatus": "failed",
		"evidenceSummary":    "重放重复回调通知触发重复入账",
		"ownerName":          "林夏",
		"createdBy":          "林夏",
	}, 201))
	if v1.VersionLabel != "V1" || !strings.HasPrefix(v1.ID, "dc_") {
		t.Fatalf("unexpected V1: %+v", v1)
	}
	r1 := collabDecode[domain.AcceptanceReceipt](t, collabRequest(t, h, "POST", base+"/accept", map[string]any{
		"candidateId": v1.ID,
		"stage":       "returned",
		"actorName":   "陈峰",
		"env":         "local_sample",
		"note":        "重复入账，退回修复幂等键",
		"nextOwner":   "林夏",
	}, 201))
	if r1.Stage != "returned" || r1.CandidateID != v1.ID {
		t.Fatalf("unexpected R1: %+v", r1)
	}
	s1 := collabDecode[domain.UnifiedDeliverySheet](t, collabRequest(t, h, "GET", base+"/delivery-sheet", nil, 200))
	if s1.DeliveryStage != "returned" || s1.CurrentCandidateID != v1.ID ||
		!strings.Contains(s1.NextGap, "V1 已退回") || !strings.Contains(s1.NextGap, "重复入账") || !strings.Contains(s1.NextGap, "责任人：林夏") {
		t.Fatalf("unexpected sheet after V1 return: stage=%s gap=%q", s1.DeliveryStage, s1.NextGap)
	}

	// --- Step 2.2: V2 local passed, awaiting customer intranet ---
	v2 := collabDecode[domain.DeliveryCandidate](t, collabRequest(t, h, "POST", base+"/candidates", map[string]any{
		"versionLabel":       "V2",
		"commitOrRef":        "commit-v2",
		"reviewId":           "rev-v2",
		"targetEnv":          "local_sample",
		"requiredTargetEnv":  "customer_intranet",
		"verificationStatus": "passed",
		"evidenceSummary":    "本地样例新旧金额单位+重复通知幂等全部通过",
		"ownerName":          "林夏",
		"createdBy":          "林夏",
		"invalidationReason": "V2 已修复重复入账幂等缺陷",
	}, 201))
	r2 := collabDecode[domain.AcceptanceReceipt](t, collabRequest(t, h, "POST", base+"/accept", map[string]any{
		"candidateId": v2.ID,
		"stage":       "tech_ready",
		"actorName":   "王强",
		"env":         "local_sample",
		"note":        "本地样例验收记录已留痕，待客户内网实测",
		"nextOwner":   "林夏",
	}, 201))
	s2 := collabDecode[domain.UnifiedDeliverySheet](t, collabRequest(t, h, "GET", base+"/delivery-sheet", nil, 200))
	if s2.DeliveryStage != "awaiting_target_env" || s2.NextGap != "样例已绿 · 待客户内网验证 · 责任人：林夏" {
		t.Fatalf("unexpected sheet after V2: stage=%s gap=%q", s2.DeliveryStage, s2.NextGap)
	}
	if s2.DecisionRevision.RevisionNumber != 1 || s2.Topic.Status != "resolved" {
		t.Fatalf("decision/topic mismatch: %+v %+v", s2.DecisionRevision, s2.Topic)
	}
	if s2.LinkedCodeReview == nil || !s2.LinkedCodeReview.SpotCheckOnly || s2.LinkedCodeReview.BlindSpotSpotChecked != 1 || !strings.Contains(s2.LinkedCodeReview.Endorsement, "抽查 1 处") {
		t.Fatalf("spot_check disclosure missing: %+v", s2.LinkedCodeReview)
	}
	// Verify AutoTestRun scoping: ONLY at-v2 linked, at-other-ticket MUST NOT leak!
	if len(s2.LinkedAutoTestRuns) != 1 || s2.LinkedAutoTestRuns[0].ID != "at-v2" {
		t.Fatalf("autotest leak or missing link: %+v", s2.LinkedAutoTestRuns)
	}

	// --- Step 2.3: V3 mapping changed -> preserves V2 receipt while flagging re-verification ---
	v3 := collabDecode[domain.DeliveryCandidate](t, collabRequest(t, h, "POST", base+"/candidates", map[string]any{
		"versionLabel":       "V3",
		"commitOrRef":        "commit-v3",
		"targetEnv":          "local_sample",
		"requiredTargetEnv":  "customer_intranet",
		"verificationStatus": "unverified",
		"evidenceSummary":    "调整旧版金额字段映射表",
		"ownerName":          "林夏",
		"createdBy":          "林夏",
		"invalidationReason": "V3 改动金额单位字段映射，影响 V2 样例结论",
		"affectedItems":      []string{"新旧金额单位映射", "重复入账幂等回归"},
	}, 201))
	s3 := collabDecode[domain.UnifiedDeliverySheet](t, collabRequest(t, h, "GET", base+"/delivery-sheet", nil, 200))

	if len(s3.Candidates) != 3 || s3.CurrentCandidateID != v3.ID {
		t.Fatalf("expected 3 candidates with current V3, got %d current=%s", len(s3.Candidates), s3.CurrentCandidateID)
	}
	// V1 preserved
	c1, c2, c3 := s3.Candidates[0], s3.Candidates[1], s3.Candidates[2]
	if c1.VerificationStatus != "failed" || c1.InvalidatedByCandidateID != v2.ID || !c1.Stale || len(c1.Receipts) != 1 || c1.Receipts[0].ID != r1.ID {
		t.Fatalf("V1 history corrupted: %+v", c1)
	}
	// V2 evidence + receipt preserved, marked stale & superseded by V3
	if c2.VerificationStatus != "passed" || c2.EvidenceSummary == "" || c2.InvalidatedByCandidateID != v3.ID ||
		!c2.Stale || !c2.NeedsReverify || len(c2.Receipts) != 1 || c2.Receipts[0].ID != r2.ID || !c2.Receipts[0].PreservedFromSuperseded {
		t.Fatalf("V2 evidence/receipt not preserved properly: %+v", c2)
	}
	// V3 current & flagged for re-verification with affectedItems referencing V2
	if !c3.IsCurrent || !c3.NeedsReverify || len(c3.ReverifyItems) != 2 ||
		c3.ReverifyItems[0].Item != "新旧金额单位映射" || c3.ReverifyItems[0].PreviousVersionLabel != "V2" || c3.ReverifyItems[0].Resolved {
		t.Fatalf("V3 reverify projection wrong: %+v", c3)
	}
	// Full receipt log preserved (R1 + R2)
	if len(s3.AcceptanceReceipts) != 2 || s3.DeliveryStage != "needs_reverify" ||
		!strings.Contains(s3.NextGap, "V3") || !strings.Contains(s3.NextGap, "V2") || !strings.Contains(s3.NextGap, "责任人：林夏") {
		t.Fatalf("sheet after V3 wrong: receipts=%d stage=%s gap=%q", len(s3.AcceptanceReceipts), s3.DeliveryStage, s3.NextGap)
	}
	// Reject business_accepted on superseded V2 with 409
	collabRequest(t, h, "POST", base+"/accept", map[string]any{
		"candidateId": v2.ID, "stage": "business_accepted", "actorName": "业务负责人", "env": "customer_intranet", "note": "误签旧版",
	}, 409)
}

func TestCollabDeliverySheetBlindSpotGate(t *testing.T) {
	h, store := collabTestServer(t)
	topic := collabDecode[domain.CollabTopic](t, collabRequest(t, h, "POST", "/api/collab/topics", map[string]string{"title": "验收", "projectId": "pay"}, 201))
	base := "/api/collab/topics/" + topic.ID
	sheet := func() domain.UnifiedDeliverySheet {
		return collabDecode[domain.UnifiedDeliverySheet](t, collabRequest(t, h, "GET", base+"/delivery-sheet", nil, 200))
	}
	if s := sheet(); s.DeliveryStage != "not_started" || s.Candidates == nil || s.AcceptanceReceipts == nil || s.LinkedAutoTestRuns == nil {
		t.Fatalf("empty sheet: %+v", s)
	}
	rec := domain.CodeReviewRecord{ID: "rev-unack", ProjectID: "pay", BlindSpots: []domain.BlindSpotItem{{ID: "sql", Kind: "dynamic_sql", Status: "unacknowledged"}}}
	if err := store.PutCodeReview(rec); err != nil {
		t.Fatal(err)
	}
	input := map[string]string{"commitOrRef": " sha ", "reviewId": rec.ID, "targetEnv": "staging", "verificationStatus": "passed"}
	v := collabDecode[domain.DeliveryCandidate](t, collabRequest(t, h, "POST", base+"/candidates", input, 201))
	if v.VersionLabel != "V1" || v.CommitOrRef != "sha" {
		t.Fatal(v)
	}
	input["versionLabel"] = "v1"
	collabRequest(t, h, "POST", base+"/candidates", input, 409)
	s := sheet()
	if s.LinkedCodeReview == nil || s.LinkedCodeReview.BlindSpotUnacknowledged != 1 || !strings.Contains(s.NextGap, "未认领技术盲区") {
		t.Fatalf("missing blind spot: %+v", s)
	}
	accept := map[string]string{"candidateId": v.ID, "stage": "business_accepted"}
	problem := collabDecode[map[string]any](t, collabRequest(t, h, "POST", base+"/accept", accept, 422))
	if problem["unacknowledgedBlindSpots"] != float64(1) {
		t.Fatal(problem)
	}
	rec.BlindSpots[0].Status = "acknowledged"
	rec.BlindSpots[0].AckAction = "manual_verified"
	if err := store.PutCodeReview(rec); err != nil {
		t.Fatal(err)
	}
	receipt := collabDecode[domain.AcceptanceReceipt](t, collabRequest(t, h, "POST", base+"/accept", accept, 201))
	if receipt.Env != "staging" || !strings.HasPrefix(receipt.ID, "ar_") {
		t.Fatal(receipt)
	}
	s = sheet()
	if s.DeliveryStage != "business_accepted" || s.LinkedCodeReview == nil || s.LinkedCodeReview.BlindSpotManualVerified != 1 || s.LinkedCodeReview.SpotCheckOnly || len(s.AcceptanceReceipts) != 1 || !s.Topic.UpdatedAt.Equal(topic.UpdatedAt) {
		t.Fatalf("unexpected acceptance: %+v", s)
	}
	collabRequest(t, h, "PATCH", base+"/entries/"+receipt.ID, map[string]string{"summary": "changed"}, 409)
	collabRequest(t, h, "POST", base+"/entries", map[string]string{"kind": "delivery_candidate", "summary": "bypass"}, 400)
	collabRequest(t, h, "POST", base+"/entries", map[string]string{"kind": "debate_reply", "stance": "decision", "summary": "updated", "bodyMarkdown": "new scope"}, 201)
	s = sheet()
	if s.DeliveryStage != "needs_reverify" || !s.CurrentCandidate.Stale || !strings.Contains(s.CurrentCandidate.ReverifyReason, "R1") {
		t.Fatalf("decision did not invalidate: %+v", s)
	}
}

func TestCollabDeliveryRunScope(t *testing.T) {
	t.Setenv("AGENTFLOW_AUTOTEST_DIR", t.TempDir())
	store := &autoTestStore{}
	for _, r := range []AutoTestRun{
		{ID: "other-project", ProjectID: "q", ReviewID: "rev", CommitSHA: "abc"},
		{ID: "wrong-review", ProjectID: "p", ReviewID: "other", CommitSHA: "abc"},
		{ID: "wrong-commit", ProjectID: "p", ReviewID: "rev", CommitSHA: "def"},
		{ID: "unbound", ProjectID: "p"},
		{ID: "pinned", ProjectID: "p"},
		{ID: "review", ProjectID: "p", ReviewID: "rev"},
		{ID: "sha", ProjectID: "p", CommitSHA: "ABC"},
	} {
		if err := store.appendRun(r); err != nil {
			t.Fatal(err)
		}
	}
	runs := store.findRunsForCandidate("p", "rev", "abc", []string{"other-project", "pinned", "sha"})
	ids := map[string]bool{}
	for _, r := range runs {
		ids[r.ID] = true
	}
	if len(runs) != 3 || !ids["review"] || !ids["sha"] || !ids["pinned"] {
		t.Fatal(ids)
	}
}

func TestCollabDeliverySupersedeRollback(t *testing.T) {
	h, store := collabTestServer(t)
	topic := collabDecode[domain.CollabTopic](t, collabRequest(t, h, "POST", "/api/collab/topics", map[string]string{"title": "rollback"}, 201))
	base := "/api/collab/topics/" + topic.ID
	input := map[string]string{"commitOrRef": "one", "targetEnv": "staging", "evidenceSummary": "original"}
	v := collabDecode[domain.DeliveryCandidate](t, collabRequest(t, h, "POST", base+"/candidates", input, 201))
	if err := store.DB.Exec(`CREATE TRIGGER reject_invalidation BEFORE UPDATE OF meta_json ON collab_entries
 BEGIN SELECT RAISE(ABORT, 'invalidation failed'); END`).Error; err != nil {
		t.Fatal(err)
	}
	input["commitOrRef"] = "two"
	collabRequest(t, h, "POST", base+"/candidates", input, 500)
	s := collabDecode[domain.UnifiedDeliverySheet](t, collabRequest(t, h, "GET", base+"/delivery-sheet", nil, 200))
	if len(s.Candidates) != 1 || s.CurrentCandidateID != v.ID || s.Candidates[0].Stale || s.Candidates[0].EvidenceSummary != "original" {
		t.Fatalf("partial supersession: %+v", s)
	}
}
