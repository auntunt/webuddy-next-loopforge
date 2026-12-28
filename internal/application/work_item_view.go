package application

import "agentflow/internal/domain"

func BuildWorkItemViewState(wi domain.WorkItem, cands []domain.Candidate, entries []domain.WorkItemEntry, runs []domain.Run) domain.WorkItemViewState {
	return domain.ComputeWorkItemViewState(domain.WorkItemViewStateInput{
		WorkItem: wi, Candidates: cands, Entries: entries, Runs: runs,
	})
}

func PopulateWorkItemViewState(wi *domain.WorkItem, cands []domain.Candidate, entries []domain.WorkItemEntry, runs []domain.Run) {
	if wi == nil {
		return
	}
	state := BuildWorkItemViewState(*wi, cands, entries, runs)
	wi.ViewState = &state
}

// WorkItemViewLookup allows each source to be omitted or supplied from a preloaded list.
type WorkItemViewLookup struct {
	Candidates func(workItemID string) []domain.Candidate
	Entries    func(workItemID string) []domain.WorkItemEntry
	Runs       func(wi domain.WorkItem) []domain.Run
}

func PopulateWorkItemListViewStates(items []domain.WorkItem, lookup WorkItemViewLookup) {
	for i := range items {
		wi := &items[i]
		var cands []domain.Candidate
		var entries []domain.WorkItemEntry
		var runs []domain.Run
		if lookup.Candidates != nil {
			cands = lookup.Candidates(wi.ID)
		}
		if lookup.Entries != nil {
			entries = lookup.Entries(wi.ID)
		}
		if lookup.Runs != nil {
			runs = lookup.Runs(*wi)
		}
		PopulateWorkItemViewState(wi, cands, entries, runs)
	}
}
