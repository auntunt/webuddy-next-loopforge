package repo

import (
	"fmt"
	"sync"
	"testing"
	"time"

	"agentflow/internal/domain"
)

func TestWorkItemsRepoConcurrencyKeyAndCandidateLifecycle(t *testing.T) {
	store, err := OpenTest()
	if err != nil {
		t.Fatalf("OpenTest: %v", err)
	}
	defer store.Close()

	if err := store.PutProject(domain.Project{ID: "proj-wi", Key: "ADE", Name: "ADE Project"}); err != nil {
		t.Fatal(err)
	}

	// 1. Concurrent WorkItem creations must produce unique monotonic keys without collisions.
	const nItems = 8
	var wg sync.WaitGroup
	errs := make(chan error, nItems)
	ids := make(chan domain.WorkItem, nItems)
	for i := 0; i < nItems; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			wi, cerr := store.CreateWorkItem(domain.WorkItem{
				ProjectID:      "proj-wi",
				Title:          fmt.Sprintf("Concurrent item %d", idx),
				IntentMarkdown: "goal",
			})
			if cerr != nil {
				errs <- cerr
				return
			}
			ids <- wi
		}(i)
	}
	wg.Wait()
	close(errs)
	close(ids)
	for e := range errs {
		t.Fatalf("concurrent CreateWorkItem error: %v", e)
	}
	seenKeys := map[string]bool{}
	var firstWI domain.WorkItem
	for wi := range ids {
		if seenKeys[wi.Key] {
			t.Fatalf("duplicate monotonic key generated: %s", wi.Key)
		}
		seenKeys[wi.Key] = true
		if firstWI.ID == "" {
			firstWI = wi
		}
	}
	if len(seenKeys) != nItems {
		t.Fatalf("expected %d unique keys, got %d", nItems, len(seenKeys))
	}

	// 2. ContextVersion only bumps when bumpContext == true.
	wiNoBump, err := store.UpdateWorkItem(firstWI.ID, func(cur *domain.WorkItem) (bool, error) {
		cur.CanvasLayout = &domain.CanvasPos{X: 120, Y: 240}
		return false, nil
	})
	if err != nil || wiNoBump.ContextVersion != 1 {
		t.Fatalf("expected ContextVersion=1 without bump, got %d err=%v", wiNoBump.ContextVersion, err)
	}
	wiBumped, err := store.UpdateWorkItem(firstWI.ID, func(cur *domain.WorkItem) (bool, error) {
		cur.Title = "Updated Title"
		return true, nil
	})
	if err != nil || wiBumped.ContextVersion != 2 {
		t.Fatalf("expected ContextVersion=2 after bump, got %d err=%v", wiBumped.ContextVersion, err)
	}

	// 3. Decision entries bump DecisionRevision atomically; comments do not.
	_, wiAfterComment, err := store.AppendWorkItemEntry(domain.WorkItemEntry{
		WorkItemID:   firstWI.ID,
		Kind:         domain.WorkItemEntryKindComment,
		AuthorName:   "alice",
		BodyMarkdown: "plain comment",
	})
	if err != nil || wiAfterComment.DecisionRevision != 0 {
		t.Fatalf("comment must not bump DecisionRevision, got %d err=%v", wiAfterComment.DecisionRevision, err)
	}
	_, wiAfterDecision, err := store.AppendWorkItemEntry(domain.WorkItemEntry{
		WorkItemID:   firstWI.ID,
		Kind:         domain.WorkItemEntryKindDecision,
		AuthorName:   "alice",
		BodyMarkdown: "use milliseconds",
	})
	if err != nil || wiAfterDecision.DecisionRevision != 1 {
		t.Fatalf("decision must bump DecisionRevision=1, got %d err=%v", wiAfterDecision.DecisionRevision, err)
	}

	// 4. Candidates: RunID deduplication & SupersededByID chain.
	c1, wiAfterC1, dedup, err := store.CreateCandidate(domain.Candidate{
		WorkItemID: firstWI.ID,
		RunID:      "run-dedup-1",
		CommitSHA:  "1111111111111111111111111111111111111111",
		TreeSHA:    "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		WriterID:   "alice",
	}, true)
	if err != nil || dedup || c1.VersionLabel != "V1" || wiAfterC1.CurrentCandidateID != c1.ID {
		t.Fatalf("unexpected V1 creation: c1=%+v dedup=%v err=%v", c1, dedup, err)
	}
	c1Dup, _, dedup2, err := store.CreateCandidate(domain.Candidate{
		WorkItemID: firstWI.ID,
		RunID:      "run-dedup-1",
		CommitSHA:  "1111111111111111111111111111111111111111",
		TreeSHA:    "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
	}, true)
	if err != nil || !dedup2 || c1Dup.ID != c1.ID {
		t.Fatalf("expected RunID deduplication to return %s, got %+v dedup=%v err=%v", c1.ID, c1Dup, dedup2, err)
	}

	c2, wiAfterC2, _, err := store.CreateCandidate(domain.Candidate{
		WorkItemID: firstWI.ID,
		CommitSHA:  "2222222222222222222222222222222222222222",
		TreeSHA:    "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
		WriterID:   "alice",
	}, true)
	if err != nil || c2.VersionLabel != "V2" || c2.SupersedesCandidateID != c1.ID || wiAfterC2.CurrentCandidateID != c2.ID {
		t.Fatalf("unexpected V2 creation: c2=%+v wi=%+v err=%v", c2, wiAfterC2, err)
	}
	c1Reloaded, _, _ := store.GetCandidate(firstWI.ID, c1.ID)
	if c1Reloaded.SupersededByID != c2.ID {
		t.Fatalf("expected c1.SupersededByID=%s, got %q", c2.ID, c1Reloaded.SupersededByID)
	}
}

func TestWorkItemsRepoABAChallengeAndTasteRepo(t *testing.T) {
	store, err := OpenTest()
	if err != nil {
		t.Fatalf("OpenTest: %v", err)
	}
	defer store.Close()

	if err := store.PutProject(domain.Project{ID: "proj-aba", Key: "ABA", Name: "ABA"}); err != nil {
		t.Fatal(err)
	}
	wi, err := store.CreateWorkItem(domain.WorkItem{
		ProjectID: "proj-aba",
		Title:     "ABA item",
	})
	if err != nil {
		t.Fatal(err)
	}
	cand, wi, _, err := store.CreateCandidate(domain.Candidate{
		WorkItemID: wi.ID,
		CommitSHA:  "3333333333333333333333333333333333333333",
		TreeSHA:    "cccccccccccccccccccccccccccccccccccccccc",
	}, true)
	if err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC()
	ch, err := store.CreateConfirmChallenge(domain.WorkItemConfirmChallenge{
		WorkItemID:       wi.ID,
		CandidateID:      cand.ID,
		TreeSHA:          cand.TreeSHA,
		ContextVersion:   wi.ContextVersion,
		DecisionRevision: wi.DecisionRevision,
		Round:            wi.ActiveRound,
		Action:           domain.ConfirmActionReviewApprove,
		ActorUserID:      101,
		ExpiresAt:        now.Add(5 * time.Minute),
	})
	if err != nil {
		t.Fatal(err)
	}

	// Wrong actor fails
	if _, _, err := store.RecordReview(RecordReviewTxParams{
		Review: domain.WorkItemReview{
			WorkItemID:     wi.ID,
			CandidateID:    cand.ID,
			ReviewKind:     "formal_human",
			Decision:       "approved",
			ReviewerUserID: 999,
		},
		RequireChallenge:         true,
		ChallengeNonce:           ch.Nonce,
		ActorUserID:              999,
		AuthRequired:             true,
		ExpectedAction:           domain.ConfirmActionReviewApprove,
		ExpectedTreeSHA:          cand.TreeSHA,
		ExpectedContextVersion:   wi.ContextVersion,
		ExpectedDecisionRevision: wi.DecisionRevision,
		ExpectedRound:            wi.ActiveRound,
	}); err != ErrChallengeActorInvalid {
		t.Fatalf("expected ErrChallengeActorInvalid, got %v", err)
	}

	// Valid consumption succeeds once
	rev, _, err := store.RecordReview(RecordReviewTxParams{
		Review: domain.WorkItemReview{
			WorkItemID:     wi.ID,
			CandidateID:    cand.ID,
			RequestID:      "req-1",
			ReviewKind:     "formal_human",
			Decision:       "approved",
			ReviewerUserID: 101,
		},
		RequireChallenge:         true,
		ChallengeNonce:           ch.Nonce,
		ActorUserID:              101,
		AuthRequired:             true,
		ExpectedAction:           domain.ConfirmActionReviewApprove,
		ExpectedTreeSHA:          cand.TreeSHA,
		ExpectedContextVersion:   wi.ContextVersion,
		ExpectedDecisionRevision: wi.DecisionRevision,
		ExpectedRound:            wi.ActiveRound,
	})
	if err != nil || !rev.Valid {
		t.Fatalf("expected review to succeed, got rev=%+v err=%v", rev, err)
	}

	// Replay with different requestId fails ErrChallengeReplayed
	if _, _, err := store.RecordReview(RecordReviewTxParams{
		Review: domain.WorkItemReview{
			WorkItemID:     wi.ID,
			CandidateID:    cand.ID,
			RequestID:      "req-2",
			ReviewKind:     "formal_human",
			Decision:       "approved",
			ReviewerUserID: 101,
		},
		RequireChallenge:         true,
		ChallengeNonce:           ch.Nonce,
		ActorUserID:              101,
		AuthRequired:             true,
		ExpectedAction:           domain.ConfirmActionReviewApprove,
		ExpectedTreeSHA:          cand.TreeSHA,
		ExpectedContextVersion:   wi.ContextVersion,
		ExpectedDecisionRevision: wi.DecisionRevision,
		ExpectedRound:            wi.ActiveRound,
	}); err != ErrChallengeReplayed {
		t.Fatalf("expected ErrChallengeReplayed, got %v", err)
	}

	// TasteRepo upsert & frequency deduplication
	a1, err := store.UpsertTasteAtom(domain.TasteAtom{
		TenantID:  "default",
		ProjectID: "proj-aba",
		Dimension: "anti_pattern",
		Title:     "Never bypass ABA",
		Rule:      "Always verify TreeSHA and single-use nonce",
		Status:    "candidate",
	})
	if err != nil || a1.Frequency != 1 {
		t.Fatalf("unexpected atom a1: %+v err=%v", a1, err)
	}
	a2, err := store.UpsertTasteAtom(domain.TasteAtom{
		TenantID:  "default",
		ProjectID: "proj-aba",
		Dimension: "anti_pattern",
		Title:     "Never bypass ABA",
		Rule:      "Always verify TreeSHA and single-use nonce",
		Status:    "candidate",
	})
	if err != nil || a2.ID != a1.ID || a2.Frequency != 2 {
		t.Fatalf("expected frequency=2 deduplicated atom, got %+v err=%v", a2, err)
	}
}
