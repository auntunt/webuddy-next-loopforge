package httpapi

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"agentflow/internal/domain"
)

func TestChallengerADEConcurrencyAndLocking(t *testing.T) {
	h := newADEThreeUserHarness(t, [3]string{"周悦", "林溪", "苏宁"}, "并发测试项目", "备用项目")

	// 1. Parallel CreateWorkItem burst via repo + HTTP (16 goroutines)
	const nWI = 16
	var wgWI sync.WaitGroup
	wiErrs := make(chan error, nWI)
	wiRes := make(chan domain.WorkItem, nWI)
	for i := 0; i < nWI; i++ {
		wgWI.Add(1)
		go func(idx int) {
			defer wgWI.Done()
			wi, err := h.store.CreateWorkItem(domain.WorkItem{
				ProjectID:      h.proj.ID,
				Title:          fmt.Sprintf("并发工单-%d", idx),
				IntentMarkdown: "并发键唯一性测试",
			})
			if err != nil {
				wiErrs <- err
				return
			}
			wiRes <- wi
		}(i)
	}
	wgWI.Wait()
	close(wiErrs)
	close(wiRes)
	for err := range wiErrs {
		t.Fatalf("parallel CreateWorkItem failed: %v", err)
	}
	seenWIKeys := map[string]bool{}
	var targetWI domain.WorkItem
	for wi := range wiRes {
		if wi.Key == "" || seenWIKeys[wi.Key] {
			t.Fatalf("duplicate or empty WorkItem.Key: %q", wi.Key)
		}
		seenWIKeys[wi.Key] = true
		if targetWI.ID == "" {
			targetWI = wi
		}
	}
	if len(seenWIKeys) != nWI {
		t.Fatalf("expected %d unique WorkItem keys, got %d", nWI, len(seenWIKeys))
	}

	// 2. Parallel CreateCandidate burst (16 goroutines) -> unique VersionLabel & single non-superseded tip
	const nCand = 16
	var wgCand sync.WaitGroup
	candErrs := make(chan error, nCand)
	for i := 0; i < nCand; i++ {
		wgCand.Add(1)
		go func(idx int) {
			defer wgCand.Done()
			_, _, _, err := h.store.CreateCandidate(domain.Candidate{
				WorkItemID: targetWI.ID,
				CommitSHA:  fmt.Sprintf("%040x", idx+1),
				TreeSHA:    fmt.Sprintf("%040x", idx+1001),
				WriterKind: "human",
				WriterID:   h.userA.LoginName,
			}, true)
			if err != nil {
				candErrs <- err
			}
		}(i)
	}
	wgCand.Wait()
	close(candErrs)
	for err := range candErrs {
		t.Fatalf("parallel CreateCandidate failed: %v", err)
	}

	cands, err := h.store.ListCandidates(targetWI.ID)
	if err != nil {
		t.Fatalf("ListCandidates failed: %v", err)
	}
	if len(cands) != nCand {
		t.Fatalf("expected %d candidates, got %d", nCand, len(cands))
	}
	reloadedWI, found, err := h.store.GetWorkItem(targetWI.ID)
	if err != nil || !found {
		t.Fatalf("GetWorkItem failed: found=%v err=%v", found, err)
	}
	seenLabels := map[string]bool{}
	activeTips := 0
	var activeCand domain.Candidate
	for _, c := range cands {
		if c.VersionLabel == "" || seenLabels[c.VersionLabel] {
			t.Fatalf("duplicate or empty candidate versionLabel: %q", c.VersionLabel)
		}
		seenLabels[c.VersionLabel] = true
		if c.SupersededByID == "" {
			activeTips++
			activeCand = c
		}
	}
	if activeTips != 1 {
		t.Fatalf("expected exactly 1 non-superseded tip candidate, got %d", activeTips)
	}
	if reloadedWI.CurrentCandidateID != activeCand.ID {
		t.Fatalf("WorkItem.CurrentCandidateID (%s) != active tip (%s)", reloadedWI.CurrentCandidateID, activeCand.ID)
	}

	// 3. Parallel CreateCandidate with same RunID -> exactly 1 created (idempotent dedup)
	const nDedup = 10
	var wgDedup sync.WaitGroup
	dedupErrs := make(chan error, nDedup)
	dedupIDs := make(chan string, nDedup)
	for i := 0; i < nDedup; i++ {
		wgDedup.Add(1)
		go func() {
			defer wgDedup.Done()
			c, _, _, cerr := h.store.CreateCandidate(domain.Candidate{
				WorkItemID: targetWI.ID,
				RunID:      "run-parallel-dedup",
				CommitSHA:  "9999999999999999999999999999999999999999",
				TreeSHA:    "8888888888888888888888888888888888888888",
				WriterKind: "agent",
				WriterID:   "codex",
			}, true)
			if cerr != nil {
				dedupErrs <- cerr
				return
			}
			dedupIDs <- c.ID
		}()
	}
	wgDedup.Wait()
	close(dedupErrs)
	close(dedupIDs)
	for err := range dedupErrs {
		t.Fatalf("parallel RunID dedup CreateCandidate failed: %v", err)
	}
	firstDedupID := ""
	for id := range dedupIDs {
		if firstDedupID == "" {
			firstDedupID = id
		} else if id != firstDedupID {
			t.Fatalf("RunID dedup produced multiple candidate IDs: %s vs %s", firstDedupID, id)
		}
	}

	// 4. Explicit VersionLabel ("V2") followed by auto-assigned VersionLabel must not collide on (work_item_id, version_label)
	wiVL, err := h.store.CreateWorkItem(domain.WorkItem{
		ProjectID: h.proj.ID,
		Title:     "VersionLabel collision probe",
	})
	if err != nil {
		t.Fatal(err)
	}
	_, wiVL, _, err = h.store.CreateCandidate(domain.Candidate{
		WorkItemID:   wiVL.ID,
		VersionLabel: "V2",
		CommitSHA:    "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		TreeSHA:      "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
		WriterKind:   "human",
		WriterID:     h.userA.LoginName,
	}, true)
	if err != nil {
		t.Fatalf("create explicit V2 failed: %v", err)
	}
	cAuto, _, _, err := h.store.CreateCandidate(domain.Candidate{
		WorkItemID: wiVL.ID,
		CommitSHA:  "cccccccccccccccccccccccccccccccccccccccc",
		TreeSHA:    "dddddddddddddddddddddddddddddddddddddddd",
		WriterKind: "human",
		WriterID:   h.userA.LoginName,
	}, true)
	if err != nil {
		t.Errorf("BUG: auto VersionLabel collided after explicit V2 candidate: %v", err)
	} else if cAuto.VersionLabel == "V2" {
		t.Errorf("BUG: auto VersionLabel reused V2")
	}

	// 5. Parallel challenge consumption race: 8 goroutines try to consume the same challengeNonce
	wiRace, err := h.store.CreateWorkItem(domain.WorkItem{
		ProjectID:      h.proj.ID,
		Title:          "Challenge race",
		AssigneeUserID: h.userA.ID,
		ReviewerUserID: h.userC.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	candRace, wiRace, _, err := h.store.CreateCandidate(domain.Candidate{
		WorkItemID: wiRace.ID,
		CommitSHA:  "1212121212121212121212121212121212121212",
		TreeSHA:    "3434343434343434343434343434343434343434",
		WriterKind: "human",
		WriterID:   h.userA.LoginName,
	}, true)
	if err != nil {
		t.Fatal(err)
	}
	chal := h.issueChallenge(h.cookieC, wiRace.ID, candRace.ID, "review_approve")
	const nRace = 8
	var wgRace sync.WaitGroup
	codes := make(chan int, nRace)
	for i := 0; i < nRace; i++ {
		wgRace.Add(1)
		go func(idx int) {
			defer wgRace.Done()
			w, _ := h.call(h.cookieC, http.MethodPost, "/api/v1/work-items/"+wiRace.ID+"/candidates/"+candRace.ID+"/reviews", map[string]any{
				"decision":                 "approved",
				"note":                     "concurrent review",
				"requestId":                fmt.Sprintf("race-req-%d", idx),
				"challengeNonce":           chal["nonce"],
				"expectedTreeSha":          candRace.TreeSHA,
				"expectedContextVersion":   wiRace.ContextVersion,
				"expectedDecisionRevision": wiRace.DecisionRevision,
				"expectedRound":            wiRace.ActiveRound,
			}, 0)
			codes <- w.Code
		}(i)
	}
	wgRace.Wait()
	close(codes)
	okCount := 0
	conflictCount := 0
	for code := range codes {
		switch code {
		case http.StatusOK:
			okCount++
		case http.StatusConflict:
			conflictCount++
		default:
			t.Fatalf("unexpected status code in challenge race: %d", code)
		}
	}
	if okCount != 1 || conflictCount != nRace-1 {
		t.Fatalf("expected exactly 1 OK and %d Conflict on challenge race, got ok=%d conflict=%d", nRace-1, okCount, conflictCount)
	}
}

func TestChallengerADEABAAndWriterNotReviewer(t *testing.T) {
	h := newADEThreeUserHarness(t, [3]string{"周悦", "林溪", "苏宁"}, "ABA测试项目", "备用项目")

	// 1. A -> B -> A candidate supersession with identical-looking TreeSHA
	_, rawWI := h.call(h.cookieA, http.MethodPost, "/api/v1/work-items", map[string]any{
		"projectId":      h.proj.ID,
		"title":          "ABA Candidate Tree Oscillation",
		"assigneeUserId": h.userA.ID,
		"reviewerUserId": h.userC.ID,
		"signerUserId":   h.userB.ID,
	}, http.StatusCreated)
	var wiOut struct {
		WorkItem domain.WorkItem `json:"workItem"`
	}
	_ = json.Unmarshal(rawWI, &wiOut)
	wi := wiOut.WorkItem

	treeT1 := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	treeT2 := "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	createCand := func(commit, tree string) domain.Candidate {
		_, raw := h.call(h.cookieA, http.MethodPost, "/api/v1/work-items/"+wi.ID+"/candidates", map[string]any{
			"commitSha":  commit,
			"treeSha":    tree,
			"writerKind": "human",
			"writerId":   h.userA.LoginName,
		}, http.StatusCreated)
		var out struct {
			Candidate domain.Candidate `json:"candidate"`
		}
		_ = json.Unmarshal(raw, &out)
		return out.Candidate
	}
	c1 := createCand("1111111111111111111111111111111111111111", treeT1)
	chalC1 := h.issueChallenge(h.cookieC, wi.ID, c1.ID, "review_approve")
	// Supersede V1 -> V2(T2) -> V3(T1)
	_ = createCand("2222222222222222222222222222222222222222", treeT2)
	c3 := createCand("3333333333333333333333333333333333333333", treeT1)

	// Using chalC1 against c1 must fail 409 aba_state_changed
	_, rawOld := h.call(h.cookieC, http.MethodPost, "/api/v1/work-items/"+wi.ID+"/candidates/"+c1.ID+"/reviews", map[string]any{
		"decision":                 "approved",
		"note":                     "old cand",
		"challengeNonce":           chalC1["nonce"],
		"expectedTreeSha":          treeT1,
		"expectedContextVersion":   wi.ContextVersion,
		"expectedDecisionRevision": wi.DecisionRevision,
		"expectedRound":            wi.ActiveRound,
	}, http.StatusConflict)
	if !strings.Contains(string(rawOld), "aba_state_changed") {
		t.Fatalf("expected aba_state_changed on superseded c1, got %s", string(rawOld))
	}
	// Using chalC1 against c3 (even though TreeSHA == T1!) must fail 409 aba_state_changed
	_, rawRebound := h.call(h.cookieC, http.MethodPost, "/api/v1/work-items/"+wi.ID+"/candidates/"+c3.ID+"/reviews", map[string]any{
		"decision":                 "approved",
		"note":                     "rebound tree T1",
		"challengeNonce":           chalC1["nonce"],
		"expectedTreeSha":          treeT1,
		"expectedContextVersion":   wi.ContextVersion,
		"expectedDecisionRevision": wi.DecisionRevision,
		"expectedRound":            wi.ActiveRound,
	}, http.StatusConflict)
	if !strings.Contains(string(rawRebound), "aba_state_changed") {
		t.Fatalf("expected aba_state_changed when reusing c1 nonce on c3 with same tree, got %s", string(rawRebound))
	}

	// 2. Expired challenge must fail 409 challenge_expired
	expiredCh, err := h.store.CreateConfirmChallenge(domain.WorkItemConfirmChallenge{
		WorkItemID:       wi.ID,
		CandidateID:      c3.ID,
		TreeSHA:          c3.TreeSHA,
		ContextVersion:   wi.ContextVersion,
		DecisionRevision: wi.DecisionRevision,
		Round:            1,
		Action:           domain.ConfirmActionReviewApprove,
		ActorUserID:      h.userC.ID,
		ExpiresAt:        time.Now().UTC().Add(-10 * time.Second),
	})
	if err != nil {
		t.Fatal(err)
	}
	_, rawExp := h.call(h.cookieC, http.MethodPost, "/api/v1/work-items/"+wi.ID+"/candidates/"+c3.ID+"/reviews", map[string]any{
		"decision":                 "approved",
		"note":                     "expired",
		"challengeNonce":           expiredCh.Nonce,
		"expectedTreeSha":          c3.TreeSHA,
		"expectedContextVersion":   wi.ContextVersion,
		"expectedDecisionRevision": wi.DecisionRevision,
		"expectedRound":            1,
	}, http.StatusConflict)
	if !strings.Contains(string(rawExp), "challenge_expired") {
		t.Fatalf("expected challenge_expired, got %s", string(rawExp))
	}

	// 3. Cross-actor challenge theft when ReviewerUserID == 0 and SignerUserID == 0
	_, rawWIOpen := h.call(h.cookieA, http.MethodPost, "/api/v1/work-items", map[string]any{
		"projectId":      h.proj.ID,
		"title":          "Open reviewer/signer item",
		"assigneeUserId": h.userA.ID,
	}, http.StatusCreated)
	var wiOpenOut struct {
		WorkItem domain.WorkItem `json:"workItem"`
	}
	_ = json.Unmarshal(rawWIOpen, &wiOpenOut)
	wiOpen := wiOpenOut.WorkItem
	_, rawCandOpen := h.call(h.cookieA, http.MethodPost, "/api/v1/work-items/"+wiOpen.ID+"/candidates", map[string]any{
		"commitSha":  "4444444444444444444444444444444444444444",
		"treeSha":    "dddddddddddddddddddddddddddddddddddddddd",
		"writerKind": "human",
		"writerId":   h.userA.LoginName,
	}, http.StatusCreated)
	var candOpenOut struct {
		Candidate domain.Candidate `json:"candidate"`
	}
	_ = json.Unmarshal(rawCandOpen, &candOpenOut)
	cOpen := candOpenOut.Candidate

	chalB := h.issueChallenge(h.cookieB, wiOpen.ID, cOpen.ID, "review_approve")
	_, rawTheft := h.call(h.cookieC, http.MethodPost, "/api/v1/work-items/"+wiOpen.ID+"/candidates/"+cOpen.ID+"/reviews", map[string]any{
		"decision":                 "approved",
		"note":                     "stealing B challenge",
		"challengeNonce":           chalB["nonce"],
		"expectedTreeSha":          cOpen.TreeSHA,
		"expectedContextVersion":   wiOpen.ContextVersion,
		"expectedDecisionRevision": wiOpen.DecisionRevision,
		"expectedRound":            wiOpen.ActiveRound,
	}, http.StatusForbidden)
	if !strings.Contains(string(rawTheft), "challenge_actor_mismatch") {
		t.Fatalf("expected challenge_actor_mismatch on cross-actor theft, got %s", string(rawTheft))
	}

	// 4. ReviewerUserID == 0: check all 3 self-review conditions independently (Assignee, CreatedBy, Candidate.WriterID)
	// 4a. Assignee == userB (CreatedBy=userA, WriterID=userA) -> userB blocked 422 self_review_forbidden
	_, rawWIAssign := h.call(h.cookieA, http.MethodPost, "/api/v1/work-items", map[string]any{
		"projectId":      h.proj.ID,
		"title":          "Assignee self-review check",
		"assigneeUserId": h.userB.ID,
	}, http.StatusCreated)
	var wiAssignOut struct {
		WorkItem domain.WorkItem `json:"workItem"`
	}
	_ = json.Unmarshal(rawWIAssign, &wiAssignOut)
	_, rawCandAssign := h.call(h.cookieA, http.MethodPost, "/api/v1/work-items/"+wiAssignOut.WorkItem.ID+"/candidates", map[string]any{
		"commitSha":  "5555555555555555555555555555555555555555",
		"treeSha":    "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee",
		"writerKind": "human",
		"writerId":   h.userA.LoginName,
	}, http.StatusCreated)
	var candAssignOut struct {
		Candidate domain.Candidate `json:"candidate"`
	}
	_ = json.Unmarshal(rawCandAssign, &candAssignOut)
	_, rawSelfB := h.call(h.cookieB, http.MethodPost, "/api/v1/work-items/"+wiAssignOut.WorkItem.ID+"/candidates/"+candAssignOut.Candidate.ID+"/reviews", map[string]any{
		"decision": "approved",
		"note":     "direct submit without challenge",
	}, http.StatusUnprocessableEntity)
	if !strings.Contains(string(rawSelfB), "self_review_forbidden") {
		t.Fatalf("expected self_review_forbidden for AssigneeUserID, got %s", string(rawSelfB))
	}

	// 4b. CreatedBy == userA (Assignee=0, WriterID=userB) -> userA blocked 422 self_review_forbidden
	_, rawWICreator := h.call(h.cookieA, http.MethodPost, "/api/v1/work-items", map[string]any{
		"projectId": h.proj.ID,
		"title":     "Creator self-review check",
	}, http.StatusCreated)
	var wiCreatorOut struct {
		WorkItem domain.WorkItem `json:"workItem"`
	}
	_ = json.Unmarshal(rawWICreator, &wiCreatorOut)
	_, rawCandCreator := h.call(h.cookieB, http.MethodPost, "/api/v1/work-items/"+wiCreatorOut.WorkItem.ID+"/candidates", map[string]any{
		"commitSha":  "6666666666666666666666666666666666666666",
		"treeSha":    "ffffffffffffffffffffffffffffffffffffffff",
		"writerKind": "human",
		"writerId":   h.userB.LoginName,
	}, http.StatusCreated)
	var candCreatorOut struct {
		Candidate domain.Candidate `json:"candidate"`
	}
	_ = json.Unmarshal(rawCandCreator, &candCreatorOut)
	_, rawSelfCreator := h.call(h.cookieA, http.MethodPost, "/api/v1/work-items/"+wiCreatorOut.WorkItem.ID+"/candidates/"+candCreatorOut.Candidate.ID+"/reviews", map[string]any{
		"decision": "approved",
		"note":     "creator tries to review",
	}, http.StatusUnprocessableEntity)
	if !strings.Contains(string(rawSelfCreator), "self_review_forbidden") {
		t.Fatalf("expected self_review_forbidden for CreatedByUserID, got %s", string(rawSelfCreator))
	}

	// 4c. Candidate.WriterID == userB (Assignee=0, CreatedBy=userA) -> userB blocked 422 self_review_forbidden AND 422 self_signoff_forbidden
	_, rawSelfWriterRev := h.call(h.cookieB, http.MethodPost, "/api/v1/work-items/"+wiCreatorOut.WorkItem.ID+"/candidates/"+candCreatorOut.Candidate.ID+"/reviews", map[string]any{
		"decision": "approved",
		"note":     "writer tries to review",
	}, http.StatusUnprocessableEntity)
	if !strings.Contains(string(rawSelfWriterRev), "self_review_forbidden") {
		t.Fatalf("expected self_review_forbidden for Candidate.WriterID, got %s", string(rawSelfWriterRev))
	}
	_, rawSelfWriterSign := h.call(h.cookieB, http.MethodPost, "/api/v1/work-items/"+wiCreatorOut.WorkItem.ID+"/candidates/"+candCreatorOut.Candidate.ID+"/signoffs", map[string]any{
		"stage": "business_accepted",
		"note":  "writer tries to signoff",
	}, http.StatusUnprocessableEntity)
	if !strings.Contains(string(rawSelfWriterSign), "self_signoff_forbidden") {
		t.Fatalf("expected self_signoff_forbidden for Candidate.WriterID, got %s", string(rawSelfWriterSign))
	}

	// 5. Viewer member must NOT be allowed to submit formal review or signoff when ReviewerUserID==0 / SignerUserID==0!
	viewerUser, viewerCookie := h.register("viewer_v", "只读成员")
	defaultTenantStore.mu.Lock()
	tnt := defaultTenantStore.state.Tenants["tenant-ade-team"]
	tnt.Members = append(tnt.Members, TenantMember{UserID: viewerUser.ID, Role: "viewer", JoinedAt: time.Now().UTC().Format(time.RFC3339)})
	defaultTenantStore.state.Tenants["tenant-ade-team"] = tnt
	defaultTenantStore.state.UserActiveTenant[viewerUser.ID] = "tenant-ade-team"
	_ = defaultTenantStore.saveLocked()
	defaultTenantStore.mu.Unlock()
	h.proj.Members = append(h.proj.Members, domain.ProjectMember{UserID: viewerUser.ID, Role: "viewer"})
	_ = h.store.PutProject(h.proj)

	// Viewer tries to signoff business_accepted when SignerUserID == 0 AND review when ReviewerUserID == 0
	wViewerSign, rawViewerSign := h.call(viewerCookie, http.MethodPost, "/api/v1/work-items/"+wiCreatorOut.WorkItem.ID+"/candidates/"+candCreatorOut.Candidate.ID+"/confirm-challenge", map[string]any{
		"action": "signoff_accept",
	}, 0)
	if wViewerSign.Code != http.StatusForbidden {
		t.Errorf("BUG: read-only viewer was allowed to mint signoff_accept challenge when SignerUserID==0 (status=%d body=%s)", wViewerSign.Code, string(rawViewerSign))
	}
	wViewerRevChal, _ := h.call(viewerCookie, http.MethodPost, "/api/v1/work-items/"+wiCreatorOut.WorkItem.ID+"/candidates/"+candCreatorOut.Candidate.ID+"/confirm-challenge", map[string]any{
		"action": "review_approve",
	}, 0)
	if wViewerRevChal.Code == http.StatusCreated {
		var chOut map[string]any
		_ = json.Unmarshal(wViewerRevChal.Body.Bytes(), &chOut)
		wViewerRev, rawViewerRev := h.call(viewerCookie, http.MethodPost, "/api/v1/work-items/"+wiCreatorOut.WorkItem.ID+"/candidates/"+candCreatorOut.Candidate.ID+"/reviews", map[string]any{
			"decision":                 "approved",
			"note":                     "viewer self-escalated review",
			"challengeNonce":           chOut["nonce"],
			"expectedTreeSha":          candCreatorOut.Candidate.TreeSHA,
			"expectedContextVersion":   wiCreatorOut.WorkItem.ContextVersion,
			"expectedDecisionRevision": wiCreatorOut.WorkItem.DecisionRevision,
			"expectedRound":            wiCreatorOut.WorkItem.ActiveRound,
		}, 0)
		if wViewerRev.Code == http.StatusOK {
			t.Errorf("BUG: read-only viewer was allowed to approve formal review when ReviewerUserID==0 (status=200 body=%s)", string(rawViewerRev))
		}
	}
	if wViewerSign.Code == http.StatusCreated {
		var chOut map[string]any
		_ = json.Unmarshal(wViewerSign.Body.Bytes(), &chOut)
		wViewerSignPost, rawViewerSignPost := h.call(viewerCookie, http.MethodPost, "/api/v1/work-items/"+wiCreatorOut.WorkItem.ID+"/candidates/"+candCreatorOut.Candidate.ID+"/signoffs", map[string]any{
			"stage":                    "business_accepted",
			"note":                     "viewer self-escalated signoff",
			"challengeNonce":           chOut["nonce"],
			"expectedTreeSha":          candCreatorOut.Candidate.TreeSHA,
			"expectedContextVersion":   wiCreatorOut.WorkItem.ContextVersion,
			"expectedDecisionRevision": wiCreatorOut.WorkItem.DecisionRevision,
			"expectedRound":            wiCreatorOut.WorkItem.ActiveRound,
		}, 0)
		if wViewerSignPost.Code == http.StatusOK {
			t.Errorf("BUG: read-only viewer was allowed to signoff business_accepted when SignerUserID==0 (status=200 body=%s)", string(rawViewerSignPost))
		}
	}

	// 6. Empty / malformed / forged TreeSHA on POST .../candidates
	_, rawEmpty := h.call(h.cookieA, http.MethodPost, "/api/v1/work-items/"+wi.ID+"/candidates", map[string]any{
		"commitSha": "1111111111111111111111111111111111111111",
		"treeSha":   "",
	}, http.StatusBadRequest)
	if !strings.Contains(string(rawEmpty), "invalid_tree_sha") {
		t.Fatalf("expected invalid_tree_sha for empty treeSha, got %s", string(rawEmpty))
	}
	_, rawBadHex := h.call(h.cookieA, http.MethodPost, "/api/v1/work-items/"+wi.ID+"/candidates", map[string]any{
		"commitSha": "1111111111111111111111111111111111111111",
		"treeSha":   "not-a-valid-sha!",
	}, http.StatusBadRequest)
	if !strings.Contains(string(rawBadHex), "invalid_tree_sha") {
		t.Fatalf("expected invalid_tree_sha for non-hex treeSha, got %s", string(rawBadHex))
	}

	// Real git repo with forged commitSha+treeSha (neither exists in local repo, no snapshot archive)
	repoDir := t.TempDir()
	runGit := func(args ...string) string {
		cmd := exec.Command("git", append([]string{"-C", repoDir}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v (%s)", args, err, string(out))
		}
		return strings.TrimSpace(string(out))
	}
	runGit("init", "-b", "main")
	runGit("config", "user.email", "test@webuddy.local")
	runGit("config", "user.name", "Test")
	_ = os.WriteFile(filepath.Join(repoDir, "a.go"), []byte("package a\n"), 0o644)
	runGit("add", "a.go")
	runGit("commit", "-m", "init")
	realCommit := runGit("rev-parse", "HEAD")

	_ = h.store.PutRepository(domain.Repository{
		ID:            "repo-forged-probe",
		ProjectID:     h.proj.ID,
		Name:          "forged-probe",
		LocalPath:     repoDir,
		DefaultBranch: "main",
	})
	_, rawWIGit := h.call(h.cookieA, http.MethodPost, "/api/v1/work-items", map[string]any{
		"projectId":    h.proj.ID,
		"repositoryId": "repo-forged-probe",
		"title":        "Git TreeSHA forgery probe",
	}, http.StatusCreated)
	var wiGitOut struct {
		WorkItem domain.WorkItem `json:"workItem"`
	}
	_ = json.Unmarshal(rawWIGit, &wiGitOut)

	// Forged treeSha with real commitSha -> must fail 400
	h.call(h.cookieA, http.MethodPost, "/api/v1/work-items/"+wiGitOut.WorkItem.ID+"/candidates", map[string]any{
		"commitSha": realCommit,
		"treeSha":   "deadbeefdeadbeefdeadbeefdeadbeefdeadbeef",
	}, http.StatusBadRequest)

	// Forged commitSha + forged treeSha against local repo with NO snapshot archive MUST fail 400 invalid_tree_sha
	wForgedBoth, rawForgedBoth := h.call(h.cookieA, http.MethodPost, "/api/v1/work-items/"+wiGitOut.WorkItem.ID+"/candidates", map[string]any{
		"commitSha": "deadbeefdeadbeefdeadbeefdeadbeefdeadbeef",
		"treeSha":   "cafebabecafebabecafebabecafebabecafebabe",
	}, 0)
	if wForgedBoth.Code == http.StatusCreated {
		t.Errorf("BUG: forged commitSha+treeSha (no snapshot) against local git repo was accepted with 201: %s", string(rawForgedBoth))
	}
}

func TestChallengerADEMultiTenantSSEAndReadOnlyVSCode(t *testing.T) {
	h := newADEThreeUserHarness(t, [3]string{"周悦", "林溪", "苏宁"}, "租户A项目", "备用项目")

	// Set up explicit Tenant B + userB2 + projB
	userB2, cookieB2 := h.register("tenant_b_owner", "租户B负责人")
	defaultTenantStore.mu.Lock()
	nowRFC := time.Now().UTC().Format(time.RFC3339)
	defaultTenantStore.state.Tenants["tenant-b"] = Tenant{
		ID:      "tenant-b",
		Name:    "租户B",
		Slug:    "tenant-b",
		OwnerID: userB2.ID,
		Members: []TenantMember{{UserID: userB2.ID, Role: "owner", JoinedAt: nowRFC}},
	}
	defaultTenantStore.state.UserActiveTenant[userB2.ID] = "tenant-b"
	defaultTenantStore.state.ProjectTenants["proj-tenant-b"] = "tenant-b"
	_ = defaultTenantStore.saveLocked()
	defaultTenantStore.mu.Unlock()
	_ = h.store.PutProject(domain.Project{ID: "proj-tenant-b", Key: "TNB", Name: "Tenant B Project", OwnerID: userB2.ID})

	// Also set up two isolated DefaultTenantID projects (projDefA owned by defA, projDefB owned by defB)
	// where both users' active tenant is DefaultTenantID ("default"), matching legacy/default-tenant users.
	defA, cookieDefA := h.register("def_a", "默认租户甲")
	defB, cookieDefB := h.register("def_b", "默认租户乙")
	_ = h.store.PutProject(domain.Project{ID: "proj-def-a", Key: "DFA", Name: "Default Project A", OwnerID: defA.ID})
	_ = h.store.PutProject(domain.Project{ID: "proj-def-b", Key: "DFB", Name: "Default Project B", OwnerID: defB.ID})
	defaultTenantStore.mu.Lock()
	defTnt := defaultTenantStore.state.Tenants[DefaultTenantID]
	defTnt.Members = append(defTnt.Members,
		TenantMember{UserID: defA.ID, Role: "member", JoinedAt: nowRFC},
		TenantMember{UserID: defB.ID, Role: "member", JoinedAt: nowRFC},
	)
	defaultTenantStore.state.Tenants[DefaultTenantID] = defTnt
	defaultTenantStore.state.UserActiveTenant[defA.ID] = DefaultTenantID
	defaultTenantStore.state.UserActiveTenant[defB.ID] = DefaultTenantID
	_ = defaultTenantStore.saveLocked()
	defaultTenantStore.mu.Unlock()

	// Create a private WorkItem in proj-def-a (defB is NOT a member of proj-def-a)
	_, rawDefWI := h.call(cookieDefA, http.MethodPost, "/api/v1/work-items", map[string]any{
		"projectId": "proj-def-a",
		"title":     "DefaultTenant Private Secret WI",
	}, http.StatusCreated)
	var defWIOut struct {
		WorkItem domain.WorkItem `json:"workItem"`
	}
	_ = json.Unmarshal(rawDefWI, &defWIOut)
	// Direct detail read by defB is 403, so GET /api/v1/work-items list MUST NOT leak it either!
	h.call(cookieDefB, http.MethodGet, "/api/v1/work-items/"+defWIOut.WorkItem.ID, nil, http.StatusForbidden)
	_, rawDefList := h.call(cookieDefB, http.MethodGet, "/api/v1/work-items", nil, http.StatusOK)
	if strings.Contains(string(rawDefList), defWIOut.WorkItem.ID) {
		t.Errorf("BUG: GET /api/v1/work-items leaked DefaultTenantID isolated project WorkItem %s to non-member defB", defWIOut.WorkItem.ID)
	}

	ts := httptest.NewServer(h.srv)
	defer ts.Close()

	openSSE := func(ck *http.Cookie) (*http.Response, context.CancelFunc, chan string) {
		ctx, cancel := context.WithCancel(context.Background())
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, ts.URL+"/api/v1/events", nil)
		req.AddCookie(ck)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("SSE connect failed: %v", err)
		}
		lines := make(chan string, 64)
		go func() {
			sc := bufio.NewScanner(resp.Body)
			for sc.Scan() {
				lines <- sc.Text()
			}
		}()
		return resp, cancel, lines
	}

	respA, cancelA, linesA := openSSE(h.cookieA)
	defer cancelA()
	defer respA.Body.Close()

	respB, cancelB, linesB := openSSE(cookieB2)
	defer cancelB()
	defer respB.Body.Close()

	respDefB, cancelDefB, linesDefB := openSSE(cookieDefB)
	defer cancelDefB()
	defer respDefB.Body.Close()

	time.Sleep(100 * time.Millisecond)
	// Drain initial connected lines
	drain := func(ch chan string) {
		for {
			select {
			case <-ch:
			default:
				return
			}
		}
	}
	drain(linesA)
	drain(linesB)
	drain(linesDefB)

	// 1. Trigger work_item_changed, candidate_changed, taste_changed on Tenant A
	_, rawWI := h.call(h.cookieA, http.MethodPost, "/api/v1/work-items", map[string]any{
		"projectId": h.proj.ID,
		"title":     "SSE Multi-Tenant Probe",
	}, http.StatusCreated)
	var wiOut struct {
		WorkItem domain.WorkItem `json:"workItem"`
	}
	_ = json.Unmarshal(rawWI, &wiOut)
	wi := wiOut.WorkItem

	_, rawCand := h.call(h.cookieA, http.MethodPost, "/api/v1/work-items/"+wi.ID+"/candidates", map[string]any{
		"commitSha": "7777777777777777777777777777777777777777",
		"treeSha":   "1234567890abcdef1234567890abcdef12345678",
	}, http.StatusCreated)
	var candOut struct {
		Candidate domain.Candidate `json:"candidate"`
	}
	_ = json.Unmarshal(rawCand, &candOut)

	h.call(h.cookieA, http.MethodPost, "/api/v1/taste/atoms", map[string]any{
		"projectId": h.proj.ID,
		"dimension": "security",
		"title":     "Tenant A Secret Taste",
		"rule":      "Tenant A private taste rule",
	}, http.StatusOK)
	// User-scoped (no projectId) taste event for userA
	h.call(h.cookieA, http.MethodPost, "/api/v1/taste/atoms", map[string]any{
		"dimension": "coding_taste",
		"title":     "User A Personal Taste",
		"rule":      "User A personal taste rule",
	}, http.StatusOK)

	// Tenant A must see wi.ID & candOut.Candidate.ID
	gotWIOnA := false
	gotCandOnA := false
	deadlineA := time.After(2 * time.Second)
	for !(gotWIOnA && gotCandOnA) {
		select {
		case ln := <-linesA:
			if strings.Contains(ln, wi.ID) {
				gotWIOnA = true
			}
			if strings.Contains(ln, candOut.Candidate.ID) {
				gotCandOnA = true
			}
		case <-deadlineA:
			t.Fatalf("Tenant A missed expected SSE events: wi=%v cand=%v", gotWIOnA, gotCandOnA)
		}
	}

	// Tenant B must receive ZERO events from Tenant A
	select {
	case ln := <-linesB:
		if strings.TrimSpace(ln) != "" {
			t.Errorf("BUG: Tenant B received leaked SSE event from Tenant A: %s", ln)
		}
	case <-time.After(200 * time.Millisecond):
	}

	// 2. Default-tenant per-project isolation: defA publishes event on proj-def-a -> defB (different project in DefaultTenantID) must NOT receive it!
	defaultEventHub.publish("work_item_changed", "proj-def-a", "wi_def_secret_123")
	defaultEventHub.publish("candidate_changed", "proj-def-a", "cand_def_secret_456")
	defaultADEUserEventHub.publish("taste_changed", "proj-def-a", "ta_def_secret_789", defA.ID)

	leakedToDefB := false
	waitDefB := time.After(250 * time.Millisecond)
loopDefB:
	for {
		select {
		case ln := <-linesDefB:
			if strings.Contains(ln, "proj-def-a") || strings.Contains(ln, "def_secret") {
				leakedToDefB = true
				t.Errorf("BUG: DefaultTenantID user defB received SSE event from defA's isolated project proj-def-a: %s", ln)
			}
		case <-waitDefB:
			break loopDefB
		}
	}
	_ = leakedToDefB

	// 3. Read-Only VS Code write/terminal block + path traversal check
	wiVS := wi.ID
	for _, m := range []string{http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete} {
		for _, suffix := range []string{"", "/tree", "/file", "/diff", "/write", "/save", "/delete", "/terminal", "/custom"} {
			w, raw := h.call(h.cookieA, m, "/api/v1/work-items/"+wiVS+"/vscode"+suffix, map[string]any{"path": "a.go", "content": "x"}, http.StatusForbidden)
			if w.Code != http.StatusForbidden || !strings.Contains(string(raw), "read_only_vscode") {
				t.Errorf("expected 403 read_only_vscode for %s %s, got %d %s", m, suffix, w.Code, string(raw))
			}
		}
	}
	for _, badPath := range []string{
		"../../etc/passwd",
		"../../../etc/passwd",
		"a/../../etc/passwd",
		"..",
		"../",
		".git/config",
		".git",
	} {
		w, raw := h.call(h.cookieA, http.MethodGet, "/api/v1/work-items/"+wiVS+"/vscode/file?path="+badPath, nil, 0)
		if w.Code != http.StatusBadRequest && w.Code != http.StatusNotFound {
			t.Errorf("expected 400/404 for traversal path %q, got %d %s", badPath, w.Code, string(raw))
		}
		if strings.Contains(string(raw), "root:") {
			t.Fatalf("CRITICAL: /etc/passwd leaked for path %q", badPath)
		}
	}
	// Also test ///etc/passwd and /etc/passwd with an ActiveRunID workspace
	runDir := t.TempDir()
	_ = os.WriteFile(filepath.Join(runDir, "ok.txt"), []byte("hello"), 0o644)
	_ = os.Symlink("/etc/passwd", filepath.Join(runDir, "sym_passwd"))
	// Ensure symlink inside runRoot or ///etc/passwd cannot leak /etc/passwd
	for _, badPath := range []string{"///etc/passwd", "/etc/passwd"} {
		w, raw := h.call(h.cookieA, http.MethodGet, "/api/v1/work-items/"+wiVS+"/vscode/file?path="+badPath, nil, 0)
		if strings.Contains(string(raw), "root:") || w.Code == http.StatusOK {
			t.Errorf("unexpected response for %q: %d %s", badPath, w.Code, string(raw))
		}
	}
}
