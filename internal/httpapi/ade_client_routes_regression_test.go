package httpapi

import (
	"encoding/json"
	"net/http"
	"testing"
)

// Regression test for Gate 2 Shard 3 client-convergence findings:
// Desktop Companion (CandidateAcceptanceCard.tsx / studioFocusHelpers.ts) and
// Web CodeReview (web/app/codereview.js) were migrated onto /api/v1/work-items/...
// URLs whose server handlers were omitted during retirement of /api/collab and /api/spaces.
func TestADEClientConvergedRoutesExist(t *testing.T) {
	h := newADEThreeUserHarness(t, [3]string{"周悦", "林溪", "苏宁"}, "零售运营", "渠道分析")

	_, rawWI := h.call(h.cookieA, http.MethodPost, "/api/v1/work-items/smart-entry", map[string]any{
		"requestId":      "req-client-conv-1",
		"projectId":      h.proj.ID,
		"repositoryId":   h.repoObj.ID,
		"prompt":         "验证客户端收敛路由完整性",
		"assigneeUserId": h.userB.ID,
		"reviewerUserId": h.userC.ID,
		"signerUserId":   h.userA.ID,
	}, http.StatusCreated)
	var wiOut struct {
		WorkItem struct {
			ID string `json:"id"`
		} `json:"workItem"`
	}
	if err := json.Unmarshal(rawWI, &wiOut); err != nil {
		t.Fatalf("unmarshal workItem: %v", err)
	}
	wiID := wiOut.WorkItem.ID

	_, rawCand := h.call(h.cookieB, http.MethodPost, "/api/v1/work-items/"+wiID+"/candidates", map[string]any{
		"commitSha":    "1111111111111111111111111111111111111111",
		"treeSha":      "2222222222222222222222222222222222222222",
		"writerKind":   "human",
		"writerId":     h.userB.LoginName,
		"writerFamily": "openai",
	}, http.StatusCreated)
	var candOut struct {
		Candidate struct {
			ID string `json:"id"`
		} `json:"candidate"`
	}
	if err := json.Unmarshal(rawCand, &candOut); err != nil {
		t.Fatalf("unmarshal candidate: %v", err)
	}
	candID := candOut.Candidate.ID

	// 1. Desktop studioFocusHelpers.ts:286 -> fetchCandidatePRStatus
	prStatusRec, _ := h.call(h.cookieA, http.MethodGet, "/api/v1/work-items/"+wiID+"/candidates/"+candID+"/pr-status", nil, 0)
	if prStatusRec.Code == http.StatusNotFound {
		t.Errorf("GET /api/v1/work-items/%s/candidates/%s/pr-status returned 404 (called by desktop/frontend/src/studio/state/studioFocusHelpers.ts:286)", wiID, candID)
	}

	// 2. Desktop CandidateAcceptanceCard.tsx:293 -> verifyFrozenVersion
	prVerifyRec, _ := h.call(h.cookieA, http.MethodPost, "/api/v1/work-items/"+wiID+"/candidates/"+candID+"/pr-verify", map[string]any{
		"targetBranch": "main",
	}, 0)
	if prVerifyRec.Code == http.StatusNotFound {
		t.Errorf("POST /api/v1/work-items/%s/candidates/%s/pr-verify returned 404 (called by desktop/frontend/src/studio/components/CandidateAcceptanceCard.tsx:293)", wiID, candID)
	}

	// 3. Web codereview.js:3028 -> eject fallback
	ejectRec, _ := h.call(h.cookieA, http.MethodPost, "/api/v1/work-items/"+wiID+"/eject", map[string]any{}, 0)
	if ejectRec.Code == http.StatusNotFound {
		t.Errorf("POST /api/v1/work-items/%s/eject returned 404 (called by web/app/codereview.js:3028)", wiID)
	}
}
