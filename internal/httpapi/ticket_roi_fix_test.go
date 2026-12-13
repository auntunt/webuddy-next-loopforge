package httpapi

import (
	"testing"

	"agentflow/internal/domain"
	"agentflow/internal/repo"
)

func TestTicketROILedgerNoCrossTicketLeak(t *testing.T) {
	store, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	d := &deps{repo: store}
	if err := store.PutCodeReview(domain.CodeReviewRecord{
		ID: "rev-A", ProjectID: "P", IssueID: "A", HeadCommit: "vA",
	}); err != nil {
		t.Fatal(err)
	}

	t.Setenv("AGENTFLOW_AUTOTEST_DIR", t.TempDir())
	oldTests, oldKB := defaultAutoTestStore, defaultSharedKBStore
	t.Cleanup(func() { defaultAutoTestStore, defaultSharedKBStore = oldTests, oldKB })
	defaultAutoTestStore = &autoTestStore{}
	tid := defaultTenantStore.projectTenant("P")
	defaultSharedKBStore = &sharedKBStore{loaded: true, items: []SharedKnowledgeItem{
		{TenantID: tid, SourceProjectID: "P", SourceType: "experience", Tags: []string{"pinned-baseline"}, EvidenceRefs: []string{"review:rev-A"}},
		{TenantID: tid, SourceProjectID: "P", SourceType: "experience", Tags: []string{"pinned-baseline"}},
	}}
	run := AutoTestRun{ID: "run-A", TenantID: tid, ProjectID: "P", ReviewID: "rev-A", CommitSHA: "vA", Status: "passed"}
	if err := defaultAutoTestStore.appendRun(run); err != nil {
		t.Fatal(err)
	}
	ledger := func(project, id string) ticketROILedger {
		return buildTicketROILedger(d, resolvedTicketScope{
			ProjectID: project, TicketID: id, Issue: &domain.Issue{ID: id, ProjectID: project},
		})
	}
	for _, tc := range []struct {
		project, id    string
		passed, pinned int
		hours          float64
	}{
		{"P", "A", 1, 1, 2.5},
		{"P", "B", 0, 0, 0},
		{"Z", "C", 0, 0, 0},
	} {
		got := ledger(tc.project, tc.id)
		if got.AutoTestPassed != tc.passed || got.NewGuardrailsPinned != tc.pinned ||
			got.EstimatedManualHoursSaved != tc.hours || got.CostCNY != 0 || got.ROIMultiple != 0 {
			t.Errorf("ticket %s: unexpected ROI ledger %+v", tc.id, got)
		}
	}

	// Simulate duplicate history plus runs linked by just one of the two keys.
	defaultAutoTestStore.data.Runs = append(defaultAutoTestStore.data.Runs, run,
		AutoTestRun{ID: "healed", ProjectID: "P", CommitSHA: "vA", Status: "healed"},
		AutoTestRun{ID: "review-only", ProjectID: "P", ReviewID: "rev-A", Status: "passed"},
		AutoTestRun{ID: "unlinked", ProjectID: "P", Status: "healed"},
		AutoTestRun{ID: "other-project", ProjectID: "Z", CommitSHA: "vA", Status: "passed"},
	)
	if got := ledger("P", "A"); got.AutoTestPassed != 3 || got.AutoTestHealed != 1 || got.ROIMultiple != 0 {
		t.Errorf("unexpected linked results: %+v", got)
	}
	if got := ledger("P", "B"); got.AutoTestPassed != 0 || got.AutoTestHealed != 0 {
		t.Errorf("unrelated ticket received test credit: %+v", got)
	}
}
