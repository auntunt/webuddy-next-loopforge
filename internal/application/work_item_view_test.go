package application

import (
	"testing"

	"agentflow/internal/domain"
)

func TestWorkItemViewHelpers(t *testing.T) {
	wi := domain.WorkItem{ReviewerName: "reviewer"}
	entries := []domain.WorkItemEntry{{ID: "q", Kind: domain.WorkItemEntryKindQuestion}}
	runs := []domain.Run{{Status: "running"}}
	got := BuildWorkItemViewState(wi, nil, entries, runs)
	if wi.ViewState != nil || got.DisplayLabel != domain.WorkItemLabelNeedsAnswer || !got.IsRunning || got.NextActor != "reviewer" {
		t.Fatalf("unexpected view: %+v", got)
	}
	PopulateWorkItemViewState(&wi, nil, entries, runs)
	if wi.ViewState == nil || *wi.ViewState != got {
		t.Fatalf("populated view: %+v", wi.ViewState)
	}
	PopulateWorkItemViewState(&wi, []domain.Candidate{{}}, nil, nil)
	if wi.ViewState.DisplayLabel != domain.WorkItemLabelDiscussing {
		t.Fatalf("stale view: %+v", wi.ViewState)
	}
	PopulateWorkItemViewState(nil, nil, nil, nil)
}

func TestWorkItemListViewLookup(t *testing.T) {
	items := []domain.WorkItem{{ID: "candidate"}, {ID: "entry"}, {ID: "run", ActiveRunID: "r"}, {ID: "empty"}}
	lookup := WorkItemViewLookup{
		Candidates: func(id string) []domain.Candidate {
			if id == "candidate" {
				return []domain.Candidate{{}}
			}
			return nil
		},
		Entries: func(id string) []domain.WorkItemEntry {
			if id == "entry" {
				return []domain.WorkItemEntry{{Kind: domain.WorkItemEntryKindQuestion}}
			}
			return nil
		},
		Runs: func(wi domain.WorkItem) []domain.Run {
			if wi.ActiveRunID == "r" {
				return []domain.Run{{Status: "queued"}}
			}
			return nil
		},
	}
	PopulateWorkItemListViewStates(items, lookup)
	for i, want := range []string{domain.WorkItemLabelDiscussing, domain.WorkItemLabelNeedsAnswer, domain.WorkItemLabelRunning, domain.WorkItemLabelNotStarted} {
		if got := items[i].ViewState; got == nil || got.DisplayLabel != want {
			t.Errorf("%s: got %+v, want %s", items[i].ID, got, want)
		}
	}
	PopulateWorkItemListViewStates(nil, lookup)
	PopulateWorkItemListViewStates(items, WorkItemViewLookup{})
	for _, wi := range items {
		if wi.ViewState == nil || wi.ViewState.DisplayLabel != domain.WorkItemLabelNotStarted {
			t.Errorf("empty lookup: %+v", wi.ViewState)
		}
	}
}
