package engine

import (
	"sync"
	"testing"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/repo"
)

func TestRejectClearsStalePauseRequestedAndResetsNodeFields(t *testing.T) {
	store, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	eng := New(store, nil)
	eng.executeRuns = false
	wf := domain.WorkflowDefinition{
		ID:   "wf-reject-test",
		Name: "Reject Test",
		Nodes: []domain.WorkflowNode{
			{ID: "plan", Name: "Plan", Type: "agent"},
			{ID: "review", Name: "Review", Type: "agent", RejectTo: "plan", MaxReworks: 3},
		},
		Edges: []domain.WorkflowEdge{{Source: "plan", Target: "review"}},
	}
	if err := store.PutWorkflow(wf); err != nil {
		t.Fatal(err)
	}
	run := domain.Run{
		ID:               "run-reject-1",
		WorkflowID:       wf.ID,
		WorkflowSnapshot: wf,
		Status:           "waiting",
		Revision:         1,
		Nodes: map[string]*domain.NodeRun{
			"plan": {
				NodeID:          "plan",
				Status:          "succeeded",
				Attempt:         1,
				Activity:        "等待恢复",
				ResumeSessionID: "stale-session-id",
				GateResult:      &domain.GateResult{Decision: "pass", Reason: "old"},
			},
			"review": {
				NodeID:     "review",
				Status:     "waiting_approval",
				Attempt:    1,
				GateResult: &domain.GateResult{Decision: "human", Reason: "need review"},
			},
		},
		CreatedAt: time.Now().UTC(),
		UpdatedAt: time.Now().UTC(),
	}
	if err := store.PutRun(run); err != nil {
		t.Fatal(err)
	}
	// Simulate a stale pause_requested flag in DB before Reject with expected node expectation.
	if _, err := store.RequestRunPause(run.ID); err != nil {
		t.Fatal(err)
	}
	// Rejecting to an invalid target (downstream/unrelated) must fail.
	if err := eng.Reject(run.ID, domain.RejectRequest{NodeID: "plan", TargetID: "review", Reason: "bad target"}); err == nil {
		t.Fatal("expected rejecting to downstream target to fail")
	}

	err = eng.Reject(run.ID, domain.RejectRequest{NodeID: "review", TargetID: "plan", Reason: "fix plan"}, NodeExpectation{
		NodeID:  "review",
		Status:  "waiting_approval",
		Attempt: 1,
	})
	if err != nil {
		t.Fatalf("Reject failed: %v", err)
	}
	got, ok := store.RunState(run.ID)
	if !ok {
		t.Fatal("run not found after Reject")
	}
	if got.PauseRequested || got.CancelRequested {
		t.Fatalf("expected control flags cleared after Reject, got pause=%v cancel=%v", got.PauseRequested, got.CancelRequested)
	}
	if got.Status != "running" {
		t.Fatalf("status=%q, want running", got.Status)
	}
	plan := got.Nodes["plan"]
	if plan.Status != "pending" || plan.ResumeSessionID != "" || plan.Activity != "" || plan.GateResult != nil || plan.ReworkCount != 1 {
		t.Fatalf("plan not cleanly reset: %+v", plan)
	}
	review := got.Nodes["review"]
	if review.Status != "pending" || review.GateResult != nil {
		t.Fatalf("review not cleanly reset: %+v", review)
	}
}

func TestWaitGroupWithGraceReturnsFalseWhenWedged(t *testing.T) {
	var wg sync.WaitGroup
	wg.Add(1)
	defer wg.Done()

	start := time.Now()
	ok := waitGroupWithGrace(&wg, 40*time.Millisecond)
	if ok {
		t.Fatal("expected waitGroupWithGrace to time out when goroutine does not finish")
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("waitGroupWithGrace took too long: %v", elapsed)
	}
}

// TestChildSOPFailRetryRecoverUpdatesParentStateAndUpdatedAt covers #1877:
// when a child SOP fails, the parent node and run track the child and failure;
// when the child is retried or passed, the parent automatically resumes and
// advances its UpdatedAt timestamp.
func TestChildSOPFailRetryRecoverUpdatesParentStateAndUpdatedAt(t *testing.T) {
	store, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	eng := New(store, nil)
	eng.executeRuns = false

	parentWF := domain.WorkflowDefinition{
		ID: "wf-parent-sop", Name: "Parent SOP",
		Nodes: []domain.WorkflowNode{{ID: "step-sop", Name: "Child Step", Type: "sop", SOPWorkflowID: "wf-child-sop"}},
	}
	childWF := domain.WorkflowDefinition{
		ID: "wf-child-sop", Name: "Child SOP",
		Nodes: []domain.WorkflowNode{{ID: "work", Name: "Work", Type: "agent"}},
	}
	if err := store.PutWorkflow(parentWF); err != nil {
		t.Fatal(err)
	}
	if err := store.PutWorkflow(childWF); err != nil {
		t.Fatal(err)
	}
	base := time.Now().UTC().Add(-10 * time.Minute)
	parent := domain.Run{
		ID: "run-parent", WorkflowID: parentWF.ID, WorkflowSnapshot: parentWF,
		Status: "failed", Revision: 1, CreatedAt: base, UpdatedAt: base,
		Nodes: map[string]*domain.NodeRun{
			"step-sop": {NodeID: "step-sop", Status: "failed", Attempt: 1, ChildRunID: "run-child", Error: "child failed"},
		},
	}
	child := domain.Run{
		ID: "run-child", WorkflowID: childWF.ID, WorkflowSnapshot: childWF,
		Status: "failed", Revision: 1, CreatedAt: base, UpdatedAt: base,
		ExecutionContext: domain.TelemetryContext{ParentRunID: parent.ID, ParentNodeID: "step-sop"},
		Nodes: map[string]*domain.NodeRun{
			"work": {NodeID: "work", Status: "failed", Attempt: 1, Error: "boom"},
		},
	}
	if err := store.PutRun(parent); err != nil {
		t.Fatal(err)
	}
	if err := store.PutRun(child); err != nil {
		t.Fatal(err)
	}
	beforeParent, _ := store.RunState(parent.ID)

	if err := eng.Retry(child.ID, "work", "retry child", ""); err != nil {
		t.Fatalf("Retry child failed: %v", err)
	}
	afterParent, ok := store.RunState(parent.ID)
	if !ok {
		t.Fatal("parent run missing after child retry")
	}
	if afterParent.Status != "running" || afterParent.Nodes["step-sop"].Status != "pending" || afterParent.Nodes["step-sop"].ChildRunID != child.ID {
		t.Fatalf("parent did not resume tracking child: status=%s node=%+v", afterParent.Status, afterParent.Nodes["step-sop"])
	}
	if !afterParent.UpdatedAt.After(beforeParent.UpdatedAt) {
		t.Fatalf("parent UpdatedAt did not advance: before=%v after=%v", beforeParent.UpdatedAt, afterParent.UpdatedAt)
	}
}
