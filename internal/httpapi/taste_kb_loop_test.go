package httpapi

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"agentflow/internal/domain"
)

func TestTasteGraphToKBAndNextWorkItemFeedbackLoop(t *testing.T) {
	h := newADEThreeUserHarness(t, [3]string{"周悦", "林溪", "苏宁"}, "零售运营", "渠道分析")

	// 1. Create WorkItem #1 and Candidate V1, then return via formal review with a concrete lesson note.
	_, rawWI1 := h.call(h.cookieA, http.MethodPost, "/api/v1/work-items", map[string]any{
		"projectId":      h.proj.ID,
		"title":          "订单退款计算模块",
		"assigneeUserId": h.userA.ID,
		"reviewerUserId": h.userC.ID,
		"signerUserId":   h.userB.ID,
	}, http.StatusCreated)
	var wi1Out struct {
		WorkItem domain.WorkItem `json:"workItem"`
	}
	_ = json.Unmarshal(rawWI1, &wi1Out)
	wi1 := wi1Out.WorkItem

	_, rawCand1 := h.call(h.cookieA, http.MethodPost, "/api/v1/work-items/"+wi1.ID+"/candidates", map[string]any{
		"commitSha":  "1111111111111111111111111111111111111111",
		"treeSha":    "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		"writerKind": "human",
		"writerId":   h.userA.LoginName,
	}, http.StatusCreated)
	var cand1Out struct {
		Candidate domain.Candidate `json:"candidate"`
	}
	_ = json.Unmarshal(rawCand1, &cand1Out)
	c1 := cand1Out.Candidate

	chalRet := h.issueChallenge(h.cookieC, wi1.ID, c1.ID, "review_return")
	h.call(h.cookieC, http.MethodPost, "/api/v1/work-items/"+wi1.ID+"/candidates/"+c1.ID+"/reviews", map[string]any{
		"decision":                 "returned",
		"note":                     "禁止使用浮点数计算退款金额，业务规则必须统一采用分整型避免精度丢失",
		"challengeNonce":           chalRet["nonce"],
		"expectedTreeSha":          c1.TreeSHA,
		"expectedContextVersion":   wi1.ContextVersion,
		"expectedDecisionRevision": wi1.DecisionRevision,
		"expectedRound":            wi1.ActiveRound,
	}, http.StatusOK)

	// 2. Also submit a manual TasteAtom & explicitly call distill-from-work-item.
	h.call(h.cookieA, http.MethodPost, "/api/v1/taste/atoms", map[string]any{
		"projectId": h.proj.ID,
		"dimension": "architecture",
		"title":     "Repo/Handler 分层边界",
		"rule":      "禁止在 Store 上新增领域方法，必须在独立 XxxRepo 中实现",
	}, http.StatusOK)
	h.call(h.cookieA, http.MethodPost, "/api/v1/taste/distill-from-work-item", map[string]any{
		"workItemId": wi1.ID,
	}, http.StatusOK)

	// 3. Query Taste Report -> verify 6 dimensions, SVG topology Nodes/Edges, and auto-distilled atom.
	_, rawReport := h.call(h.cookieA, http.MethodGet, "/api/v1/taste/report?projectId="+h.proj.ID, nil, http.StatusOK)
	var report domain.TasteReport
	_ = json.Unmarshal(rawReport, &report)
	if len(report.Dimensions) != 6 || len(report.Nodes) == 0 || len(report.Edges) == 0 {
		t.Fatalf("unexpected taste report topology: dims=%d nodes=%d edges=%d", len(report.Dimensions), len(report.Nodes), len(report.Edges))
	}
	var targetAtom domain.TasteAtom
	for _, a := range report.Atoms {
		if a.SourceWorkItemID == wi1.ID && strings.Contains(a.Rule, "分整型") {
			targetAtom = a
			break
		}
	}
	if targetAtom.ID == "" || targetAtom.Status != "candidate" {
		t.Fatalf("expected auto-distilled candidate TasteAtom from returned review, got %+v", report.Atoms)
	}

	// 4. Publish TasteAtom to Shared KB AND promote to RuleDefinition!
	_, rawPub := h.call(h.cookieA, http.MethodPost, "/api/v1/taste/publish", map[string]any{
		"atomId":        targetAtom.ID,
		"projectId":     h.proj.ID,
		"scope":         "project",
		"mandatory":     true,
		"promoteAsRule": true,
	}, http.StatusOK)
	var pubOut struct {
		Atom          domain.TasteAtom    `json:"atom"`
		KnowledgeItem SharedKnowledgeItem `json:"knowledgeItem"`
		RuleID        string              `json:"ruleId"`
	}
	_ = json.Unmarshal(rawPub, &pubOut)
	if pubOut.Atom.Status != "published" || pubOut.Atom.SharedKBID == "" || pubOut.KnowledgeItem.ID != pubOut.Atom.SharedKBID || pubOut.RuleID == "" {
		t.Fatalf("unexpected taste publish response: %+v", pubOut)
	}

	// Verify it appears in /api/webuddy/kb/shared
	_, rawKB := h.call(h.cookieA, http.MethodGet, "/api/webuddy/kb/shared", nil, http.StatusOK)
	if !strings.Contains(string(rawKB), pubOut.KnowledgeItem.ID) {
		t.Fatalf("published taste atom missing from Shared KB: %s", string(rawKB))
	}

	// 5. Create WorkItem #2 and dispatch -> published KB + promoted Rule MUST be pinned into AppliedRules!
	_, rawWI2 := h.call(h.cookieA, http.MethodPost, "/api/v1/work-items/smart-entry", map[string]any{
		"projectId": h.proj.ID,
		"prompt":    "开发退款优惠券抵扣逻辑",
	}, http.StatusCreated)
	var wi2Out struct {
		WorkItem domain.WorkItem `json:"workItem"`
	}
	_ = json.Unmarshal(rawWI2, &wi2Out)
	wi2 := wi2Out.WorkItem

	_, rawDisp2 := h.call(h.cookieA, http.MethodPost, "/api/v1/work-items/"+wi2.ID+"/dispatch", map[string]any{}, http.StatusOK)
	var dispOut struct {
		AppliedRules     []domain.CollabRuleRef `json:"appliedRules"`
		AppliedRulesHash string                 `json:"appliedRulesHash"`
	}
	_ = json.Unmarshal(rawDisp2, &dispOut)
	foundKB := false
	foundRule := false
	for _, rf := range dispOut.AppliedRules {
		if rf.ID == pubOut.KnowledgeItem.ID && rf.ContentHash != "" {
			foundKB = true
		}
		if rf.ID == pubOut.RuleID && rf.ContentHash != "" {
			foundRule = true
		}
	}
	if !foundKB || !foundRule || dispOut.AppliedRulesHash == "" {
		t.Fatalf("expected next WorkItem dispatch to pin published KB & promoted Rule, got %+v", dispOut)
	}

	// Candidate created on WorkItem #2 also pins AppliedRules + AppliedRulesHash!
	_, rawCand2 := h.call(h.cookieA, http.MethodPost, "/api/v1/work-items/"+wi2.ID+"/candidates", map[string]any{
		"commitSha": "4444444444444444444444444444444444444444",
		"treeSha":   "dddddddddddddddddddddddddddddddddddddddd",
	}, http.StatusCreated)
	var cand2Out struct {
		Candidate domain.Candidate `json:"candidate"`
	}
	_ = json.Unmarshal(rawCand2, &cand2Out)
	if cand2Out.Candidate.AppliedRulesHash != dispOut.AppliedRulesHash || len(cand2Out.Candidate.AppliedRules) == 0 {
		t.Fatalf("expected Candidate to freeze AppliedRulesHash=%s, got %+v", dispOut.AppliedRulesHash, cand2Out.Candidate)
	}
}
