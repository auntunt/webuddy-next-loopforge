package domain

import (
	"encoding/json"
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

type handoffClass uint8

const (
	handoffOther handoffClass = iota
	handoffDispatch
	handoffReceipt
)

func isNonDispatchHandoffEventKind(v string) bool {
	switch v {
	case "status", "outcome", "command_ack", "ack", "cancel", "cancelled", "canceled",
		"question", "reply", "receipt", "progress", "heartbeat", "review",
		"blocked", "error", "failed", "done", "completed", "env_blocked":
		return true
	default:
		return false
	}
}

func isNonDispatchHandoffStatus(v string) bool {
	switch v {
	case "cancelled", "canceled", "failed", "error", "done", "completed",
		"deferred", "rejected", "applied", "ignored", "review",
		"waiting_human", "blocked", "stopped", "exited":
		return true
	default:
		return false
	}
}

func isDispatchHandoffToken(v string) bool {
	for _, token := range strings.FieldsFunc(strings.ToLower(strings.TrimSpace(v)), func(r rune) bool {
		return r == '.' || r == '_' || r == ':' || r == '-'
	}) {
		if token == "dispatch" || token == "dispatched" {
			return true
		}
	}
	return false
}

func metaString(meta map[string]any, key string) string {
	v, ok := meta[key].(string)
	if !ok {
		return ""
	}
	return strings.TrimSpace(v)
}

func metaPositiveFloat(meta map[string]any, key string) bool {
	v, ok := meta[key].(float64)
	return ok && v > 0
}

func classifyHandoffEntry(entry WorkItemEntry) handoffClass {
	raw := strings.TrimSpace(entry.MetaJSON)
	if raw == "" {
		return handoffOther
	}
	var meta map[string]any
	if err := json.Unmarshal([]byte(raw), &meta); err != nil || meta == nil {
		return handoffOther
	}
	if metaString(meta, "commandId") != "" {
		return handoffOther
	}
	kind := strings.ToLower(metaString(meta, "kind"))
	status := strings.ToLower(metaString(meta, "status"))
	source := strings.ToLower(metaString(meta, "source"))
	if kind == "outcome" || source == "fix_receipt" || status == "review" {
		return handoffReceipt
	}

	var eventFields []string
	for _, key := range []string{"kind", "type", "event", "action"} {
		if val := strings.ToLower(metaString(meta, key)); val != "" {
			if isNonDispatchHandoffEventKind(val) {
				return handoffOther
			}
			eventFields = append(eventFields, val)
		}
	}
	if status != "" && isNonDispatchHandoffStatus(status) {
		return handoffOther
	}
	for _, val := range eventFields {
		if isDispatchHandoffToken(val) {
			return handoffDispatch
		}
	}
	if b, ok := meta["dispatch"].(bool); ok && b {
		return handoffDispatch
	}
	if b, ok := meta["dispatched"].(bool); ok && b {
		return handoffDispatch
	}
	if sub, ok := meta["dispatch"].(map[string]any); ok && sub != nil {
		return handoffDispatch
	}

	// Transitional support for structured dispatch payloads emitted before explicit kind="dispatch".
	if metaString(meta, "eventId") != "" || len(eventFields) > 0 {
		return handoffOther
	}
	if metaString(meta, "instanceId") != "" && metaString(meta, "leaseId") != "" && status == "running" {
		return handoffDispatch
	}
	if metaPositiveFloat(meta, "round") && metaString(meta, "tool") != "" {
		for _, key := range []string{"runId", "targetDeviceId", "requestId", "appliedRules", "appliedRulesHash"} {
			if _, ok := meta[key]; ok {
				return handoffDispatch
			}
		}
	}
	return handoffOther
}

func workItemDiscussion(entries []WorkItemEntry) (discussing, unanswered bool, lastDispatch time.Time) {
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
		case WorkItemEntryKindDecision:
			discussing = true
			clear(open)
		case WorkItemEntryKindHandoff:
			discussing = true
			switch classifyHandoffEntry(*entry) {
			case handoffDispatch:
				if !entry.CreatedAt.IsZero() {
					lastDispatch = entry.CreatedAt
				}
				clear(open)
			case handoffReceipt:
				if strings.EqualFold(strings.TrimSpace(entry.Stance), "question") {
					open[entry.ID] = struct{}{}
				} else {
					clear(open)
				}
			}
		case WorkItemEntryKindCandidate, WorkItemEntryKindReview, WorkItemEntryKindSignoff:
			clear(open)
		}
	}
	return discussing, len(open) > 0, lastDispatch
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
