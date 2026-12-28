package domain

import (
	"slices"
	"strings"
	"time"
)

const (
	WorkItemViewToneDraft  = "draft"
	WorkItemViewToneActive = "active"
	WorkItemViewToneUrgent = "urgent"
	WorkItemViewToneDone   = "done"

	WorkItemLabelNotStarted      = "未开始"
	WorkItemLabelDiscussing      = "讨论中"
	WorkItemLabelRunning         = "正在做"
	WorkItemLabelNeedsAnswer     = "需要你回答"
	WorkItemLabelAwaitingReview  = "待复核"
	WorkItemLabelAwaitingSignoff = "等你确认"
	WorkItemLabelReturned        = "待修改"
	WorkItemLabelDone            = "已完成"
)

type WorkItemViewState struct {
	Stage            string     `json:"stage"`
	DisplayLabel     string     `json:"displayLabel"`
	Tone             string     `json:"tone"`
	NextActor        string     `json:"nextActor,omitempty"`
	IsRunning        bool       `json:"isRunning"`
	LastDispatchedAt *time.Time `json:"lastDispatchedAt,omitempty"`
}

type WorkItemViewStateInput struct {
	WorkItem   WorkItem
	Candidates []Candidate
	Entries    []WorkItemEntry
	Runs       []Run
}

func workItemViewStage(wi WorkItem) string {
	switch wi.DeliveryStage {
	case DeliveryStageSignedOff, DeliveryStageMerged, DeliveryStageDeployed:
		return wi.DeliveryStage
	}
	if wi.Status == WorkItemStatusCompleted || wi.Status == WorkItemStatusArchived {
		return DeliveryStageSignedOff
	}
	switch wi.DeliveryStage {
	case DeliveryStageNotStarted, DeliveryStageRunning, DeliveryStageVerifying,
		DeliveryStageAwaitingReview, DeliveryStageAwaitingSignoff, DeliveryStageReturned:
		return wi.DeliveryStage
	}
	switch wi.Status {
	case WorkItemStatusActive:
		return DeliveryStageRunning
	case WorkItemStatusAwaitingReview:
		return DeliveryStageAwaitingReview
	case WorkItemStatusAwaitingSignoff:
		return DeliveryStageAwaitingSignoff
	case WorkItemStatusReturned:
		return DeliveryStageReturned
	default:
		return DeliveryStageNotStarted
	}
}

func workItemDiscussion(entries []WorkItemEntry) (discussing, unanswered bool, lastHandoff time.Time) {
	// Sort references so computing the view never reorders the response timeline.
	ordered := make([]*WorkItemEntry, len(entries))
	for i := range entries {
		ordered[i] = &entries[i]
	}
	slices.SortFunc(ordered, func(a, b *WorkItemEntry) int {
		if order := a.CreatedAt.Compare(b.CreatedAt); order != 0 {
			return order
		}
		return strings.Compare(a.ID, b.ID)
	})
	open := make(map[string]struct{})
	for _, entry := range ordered {
		switch entry.Kind {
		case WorkItemEntryKindQuestion:
			discussing = true
			open[entry.ID] = struct{}{}
		case WorkItemEntryKindComment:
			discussing = true
			if entry.ParentEntryID != "" {
				delete(open, entry.ParentEntryID)
			}
		case WorkItemEntryKindDecision, WorkItemEntryKindHandoff:
			discussing = true
			if entry.Kind == WorkItemEntryKindHandoff && !entry.CreatedAt.IsZero() {
				lastHandoff = entry.CreatedAt
			}
			clear(open)
		case WorkItemEntryKindCandidate, WorkItemEntryKindReview, WorkItemEntryKindSignoff:
			clear(open)
		}
	}
	return discussing, len(open) > 0, lastHandoff
}

func workItemActor(names ...string) string {
	for _, name := range names {
		if name = strings.TrimSpace(name); name != "" {
			return name
		}
	}
	return ""
}

// ComputeWorkItemViewState derives a view solely from structured lifecycle and timeline data.
func ComputeWorkItemViewState(in WorkItemViewStateInput) WorkItemViewState {
	wi := in.WorkItem
	state := WorkItemViewState{Stage: workItemViewStage(wi)}
	discussing, unanswered, lastHandoff := workItemDiscussion(in.Entries)
	var active, waiting, failedOrCancelled bool
	var last time.Time
	for i := range in.Runs {
		run := &in.Runs[i]
		switch strings.ToLower(strings.TrimSpace(run.Status)) {
		case "running", "queued":
			active = true
		case "waiting", "waiting_input":
			waiting = true
		case "failed", "cancelled", "canceled", "error":
			failedOrCancelled = true
		}
		at := run.StartedAt
		if at.IsZero() {
			at = run.CreatedAt
		}
		if !at.IsZero() && (last.IsZero() || at.After(last)) {
			last = at
		}
	}
	if last.IsZero() {
		last = lastHandoff
	}
	if !last.IsZero() {
		utc := last.UTC()
		state.LastDispatchedAt = &utc
	}

	switch state.Stage {
	case DeliveryStageSignedOff, DeliveryStageMerged, DeliveryStageDeployed:
		state.DisplayLabel, state.Tone = WorkItemLabelDone, WorkItemViewToneDone
		return state
	}
	if active && state.Stage == DeliveryStageNotStarted {
		state.Stage = DeliveryStageRunning
	}
	state.IsRunning = active || (len(in.Runs) == 0 && (state.Stage == DeliveryStageRunning || state.Stage == DeliveryStageVerifying))
	staleActiveStage := len(in.Runs) > 0 && !active && (state.Stage == DeliveryStageRunning || state.Stage == DeliveryStageVerifying)
	switch {
	case waiting || unanswered:
		state.DisplayLabel, state.Tone = WorkItemLabelNeedsAnswer, WorkItemViewToneUrgent
		// Ask the signer or reviewer first, then the creator, then the assignee.
		state.NextActor = workItemActor(wi.SignerName, wi.ReviewerName, wi.CreatedBy, wi.AssigneeName)
	case state.IsRunning:
		state.DisplayLabel, state.Tone = WorkItemLabelRunning, WorkItemViewToneActive
		state.NextActor = workItemActor(wi.AssigneeName, "执行中 Agent")
	case failedOrCancelled && staleActiveStage:
		state.DisplayLabel, state.Tone = WorkItemLabelReturned, WorkItemViewToneUrgent
		state.NextActor = workItemActor(wi.AssigneeName, wi.CreatedBy, "待分配执行人")
	case state.Stage == DeliveryStageAwaitingReview:
		state.DisplayLabel, state.Tone = WorkItemLabelAwaitingReview, WorkItemViewToneUrgent
		state.NextActor = workItemActor(wi.ReviewerName, "待分配复核人")
	case state.Stage == DeliveryStageAwaitingSignoff:
		state.DisplayLabel, state.Tone = WorkItemLabelAwaitingSignoff, WorkItemViewToneUrgent
		state.NextActor = workItemActor(wi.SignerName, wi.ReviewerName, "待分配签收人")
	case state.Stage == DeliveryStageReturned:
		state.DisplayLabel, state.Tone = WorkItemLabelReturned, WorkItemViewToneUrgent
		state.NextActor = workItemActor(wi.AssigneeName, wi.CreatedBy, "待分配执行人")
	case discussing || len(in.Candidates) > 0 || staleActiveStage:
		state.DisplayLabel, state.Tone = WorkItemLabelDiscussing, WorkItemViewToneActive
		state.NextActor = workItemActor(wi.AssigneeName, wi.ReviewerName, wi.CreatedBy)
	default:
		state.DisplayLabel, state.Tone = WorkItemLabelNotStarted, WorkItemViewToneDraft
		state.NextActor = workItemActor(wi.AssigneeName, wi.CreatedBy)
	}
	return state
}
