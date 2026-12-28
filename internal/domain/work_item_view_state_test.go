package domain

import (
	"slices"
	"testing"
	"time"
)

func TestWorkItemViewStages(t *testing.T) {
	for _, tc := range []struct {
		stage, label, tone, actor string
		running                   bool
	}{
		{DeliveryStageNotStarted, "未开始", "draft", "", false},
		{DeliveryStageRunning, "正在做", "active", "执行中 Agent", true},
		{DeliveryStageVerifying, "正在做", "active", "执行中 Agent", true},
		{DeliveryStageAwaitingReview, "待复核", "urgent", "待分配复核人", false},
		{DeliveryStageAwaitingSignoff, "等你确认", "urgent", "待分配签收人", false},
		{DeliveryStageReturned, "待修改", "urgent", "待分配执行人", false},
		{DeliveryStageSignedOff, "已完成", "done", "", false},
		{DeliveryStageMerged, "已完成", "done", "", false},
		{DeliveryStageDeployed, "已完成", "done", "", false},
	} {
		t.Run(tc.stage, func(t *testing.T) {
			status := WorkItemStatusActive
			if tc.stage == DeliveryStageNotStarted {
				status = WorkItemStatusOpen
			}
			got := ComputeWorkItemViewState(WorkItemViewStateInput{WorkItem: WorkItem{DeliveryStage: tc.stage, Status: status}})
			want := WorkItemViewState{Stage: tc.stage, DisplayLabel: tc.label, Tone: tc.tone, NextActor: tc.actor, IsRunning: tc.running}
			if got != want {
				t.Fatalf("got %+v, want %+v", got, want)
			}
		})
	}
}

func TestWorkItemViewStatusFallback(t *testing.T) {
	for _, tc := range []struct {
		status WorkItemStatus
		stage  string
	}{
		{WorkItemStatusCompleted, DeliveryStageSignedOff},
		{WorkItemStatusArchived, DeliveryStageSignedOff},
		{WorkItemStatusActive, DeliveryStageRunning},
		{WorkItemStatusAwaitingReview, DeliveryStageAwaitingReview},
		{WorkItemStatusAwaitingSignoff, DeliveryStageAwaitingSignoff},
		{WorkItemStatusReturned, DeliveryStageReturned},
		{WorkItemStatusOpen, DeliveryStageNotStarted},
		{"other", DeliveryStageNotStarted},
	} {
		for _, stage := range []string{"", "invalid", DeliveryStageNotStarted} {
			got := ComputeWorkItemViewState(WorkItemViewStateInput{WorkItem: WorkItem{Status: tc.status, DeliveryStage: stage}})
			if got.Stage != tc.stage {
				t.Errorf("status %s stage %q: got %s, want %s", tc.status, stage, got.Stage, tc.stage)
			}
		}
	}
}

func TestWorkItemViewDoneOverridesStaleActivity(t *testing.T) {
	for _, tc := range []struct {
		status      WorkItemStatus
		stage, want string
	}{
		{WorkItemStatusCompleted, DeliveryStageRunning, DeliveryStageSignedOff},
		{WorkItemStatusArchived, DeliveryStageReturned, DeliveryStageSignedOff},
		{WorkItemStatusCompleted, DeliveryStageMerged, DeliveryStageMerged},
		{WorkItemStatusArchived, DeliveryStageDeployed, DeliveryStageDeployed},
		{WorkItemStatusOpen, DeliveryStageSignedOff, DeliveryStageSignedOff},
		{WorkItemStatusActive, DeliveryStageMerged, DeliveryStageMerged},
		{WorkItemStatusActive, DeliveryStageDeployed, DeliveryStageDeployed},
	} {
		got := ComputeWorkItemViewState(WorkItemViewStateInput{
			WorkItem: WorkItem{Status: tc.status, DeliveryStage: tc.stage, SignerName: "signer"},
			Runs:     []Run{{Status: "running"}, {Status: "waiting"}},
			Entries:  []WorkItemEntry{{Kind: WorkItemEntryKindQuestion}},
		})
		if got != (WorkItemViewState{Stage: tc.want, DisplayLabel: WorkItemLabelDone, Tone: WorkItemViewToneDone}) {
			t.Errorf("%s/%s: got %+v", tc.status, tc.stage, got)
		}
	}
}

func TestWorkItemViewQuestions(t *testing.T) {
	at := time.Unix(1000, 0)
	q := WorkItemEntry{ID: "b", Kind: WorkItemEntryKindQuestion, CreatedAt: at}
	other := WorkItemEntry{ID: "c", Kind: WorkItemEntryKindQuestion, CreatedAt: at}
	reply := WorkItemEntry{ID: "d", Kind: WorkItemEntryKindComment, ParentEntryID: q.ID, CreatedAt: at}
	for _, tc := range []struct {
		name    string
		entries []WorkItemEntry
		open    bool
	}{
		{"pending", []WorkItemEntry{q}, true},
		{"matching reply sorted by id", []WorkItemEntry{reply, q}, false},
		{"only one resolved", []WorkItemEntry{reply, other, q}, true},
		{"both resolved", []WorkItemEntry{reply, other, q, {ID: "e", Kind: WorkItemEntryKindComment, ParentEntryID: other.ID, CreatedAt: at}}, false},
		{"unrelated", []WorkItemEntry{q, {Kind: WorkItemEntryKindComment, ParentEntryID: "other", CreatedAt: at.Add(time.Hour)}}, true},
		{"unthreaded", []WorkItemEntry{q, {Kind: WorkItemEntryKindComment, CreatedAt: at.Add(time.Hour)}}, true},
		{"earlier decision", []WorkItemEntry{q, {ID: "z", Kind: WorkItemEntryKindDecision, CreatedAt: at.Add(-time.Hour)}}, true},
		{"earlier reply", []WorkItemEntry{q, {ID: "a", Kind: WorkItemEntryKindComment, ParentEntryID: q.ID, CreatedAt: at}}, true},
		{"audit", []WorkItemEntry{q, {Kind: WorkItemEntryKindAudit, CreatedAt: at.Add(time.Hour)}}, true},
		{"command ack handoff", []WorkItemEntry{q, {ID: "ack", Kind: WorkItemEntryKindHandoff, MetaJSON: `{"commandId":"cmd-1","status":"applied","runId":"r1"}`, CreatedAt: at.Add(time.Hour)}}, true},
		{"status handoff", []WorkItemEntry{q, {ID: "st", Kind: WorkItemEntryKindHandoff, MetaJSON: `{"kind":"status","status":"cancelled","round":1}`, CreatedAt: at.Add(time.Hour)}}, true},
		{"untyped handoff", []WorkItemEntry{q, {ID: "raw", Kind: WorkItemEntryKindHandoff, CreatedAt: at.Add(time.Hour)}}, true},
		{"receipt with question stance", []WorkItemEntry{q, {ID: "rq", Kind: WorkItemEntryKindHandoff, Stance: "question", MetaJSON: `{"status":"review","source":"loop"}`, CreatedAt: at.Add(time.Hour)}}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := slices.Clone(tc.entries)
			got := ComputeWorkItemViewState(WorkItemViewStateInput{Entries: tc.entries})
			label, tone := "讨论中", "active"
			if tc.open {
				label, tone = "需要你回答", "urgent"
			}
			if got.DisplayLabel != label || got.Tone != tone || !slices.Equal(before, tc.entries) {
				t.Fatalf("got %+v, want %s/%s and unchanged timeline", got, label, tone)
			}
		})
	}
	for _, resolver := range []WorkItemEntry{
		{ID: "a", Kind: WorkItemEntryKindDecision, CreatedAt: at.Add(time.Second)},
		{ID: "a", Kind: WorkItemEntryKindCandidate, CreatedAt: at.Add(time.Second)},
		{ID: "a", Kind: WorkItemEntryKindHandoff, MetaJSON: `{"kind":"dispatch","round":2}`, CreatedAt: at.Add(time.Second)},
		{ID: "a", Kind: WorkItemEntryKindHandoff, MetaJSON: `{"status":"review","source":"loop"}`, CreatedAt: at.Add(time.Second)},
		{ID: "a", Kind: WorkItemEntryKindReview, CreatedAt: at.Add(time.Second)},
		{ID: "a", Kind: WorkItemEntryKindSignoff, CreatedAt: at.Add(time.Second)},
	} {
		got := ComputeWorkItemViewState(WorkItemViewStateInput{Entries: []WorkItemEntry{
			resolver, q, other,
		}})
		if got.DisplayLabel != WorkItemLabelDiscussing {
			t.Errorf("%s/%s did not resolve both questions: %+v", resolver.Kind, resolver.MetaJSON, got)
		}
	}
}

func TestWorkItemViewRuns(t *testing.T) {
	for _, tc := range []struct {
		status, label string
		active        bool
	}{
		{" RUNNING ", "正在做", true}, {"Queued", "正在做", true},
		{"paused", "未开始", false}, {"succeeded", "未开始", false}, {"failed", "未开始", false},
		{"waiting", "需要你回答", false}, {" WAITING_INPUT ", "需要你回答", false},
	} {
		got := ComputeWorkItemViewState(WorkItemViewStateInput{Runs: []Run{{Status: tc.status}}})
		stage := DeliveryStageNotStarted
		if tc.active {
			stage = DeliveryStageRunning
		}
		if got.Stage != stage || got.DisplayLabel != tc.label || got.IsRunning != tc.active {
			t.Errorf("%q: got %+v", tc.status, got)
		}
	}
	for _, stage := range []string{DeliveryStageAwaitingReview, DeliveryStageAwaitingSignoff, DeliveryStageReturned} {
		in := WorkItemViewStateInput{WorkItem: WorkItem{DeliveryStage: stage}, Runs: []Run{{Status: "queued"}, {Status: "failed"}}}
		if got := ComputeWorkItemViewState(in); got.DisplayLabel != WorkItemLabelRunning || got.Stage != stage || !got.IsRunning {
			t.Errorf("%s: got %+v", stage, got)
		}
		in.Runs = append(in.Runs, Run{Status: "waiting"})
		if got := ComputeWorkItemViewState(in); got.DisplayLabel != WorkItemLabelNeedsAnswer || !got.IsRunning {
			t.Errorf("waiting takes precedence: %+v", got)
		}
	}
}

func TestWorkItemViewDispatchTime(t *testing.T) {
	base := time.Date(2026, 12, 27, 12, 0, 0, 0, time.FixedZone("UTC+8", 8*3600))
	later, latest, after := base.Add(time.Hour), base.Add(2*time.Hour), base.Add(3*time.Hour)
	dispatchMeta := `{"kind":"dispatch","round":2,"tool":"codex"}`
	legacyPlatformMeta := `{"round":2,"runId":"run_1","tool":"codex","requestId":"req_1"}`
	legacyLoopMeta := `{"instanceId":"loop_1","leaseId":"lease_1","round":2,"status":"running"}`
	receiptMeta := `{"status":"review","source":"loop","summary":"done"}`
	fixReceiptMeta := `{"source":"fix_receipt","commitSha":"abc123"}`
	ackMeta := `{"commandId":"cmd_1","status":"applied","runId":"run_1"}`
	statusMeta := `{"kind":"status","status":"cancelled","round":2,"tool":"codex","runId":"run_1"}`
	handoffs := []WorkItemEntry{
		{Kind: WorkItemEntryKindHandoff, MetaJSON: dispatchMeta, CreatedAt: latest},
		{Kind: WorkItemEntryKindHandoff, MetaJSON: dispatchMeta, CreatedAt: later},
	}
	for _, tc := range []struct {
		name    string
		runs    []Run
		entries []WorkItemEntry
		want    time.Time
	}{
		{"started before created", []Run{{StartedAt: base, CreatedAt: later}}, handoffs, base},
		{"latest start", []Run{{StartedAt: later}, {StartedAt: base}}, handoffs, later},
		{"created fallback per run", []Run{{StartedAt: base}, {CreatedAt: later}}, handoffs, later},
		{"dispatch handoff only", []Run{{}}, handoffs, latest},
		{"legacy platform dispatch", nil, []WorkItemEntry{{Kind: WorkItemEntryKindHandoff, MetaJSON: legacyPlatformMeta, CreatedAt: later}}, later},
		{"legacy loop dispatch", nil, []WorkItemEntry{{Kind: WorkItemEntryKindHandoff, MetaJSON: legacyLoopMeta, CreatedAt: later}}, later},
		{"receipts acks and status do not overwrite dispatch", nil, []WorkItemEntry{
			{Kind: WorkItemEntryKindHandoff, MetaJSON: legacyLoopMeta, CreatedAt: later},
			{Kind: WorkItemEntryKindHandoff, MetaJSON: receiptMeta, CreatedAt: latest},
			{Kind: WorkItemEntryKindHandoff, MetaJSON: fixReceiptMeta, CreatedAt: after},
			{Kind: WorkItemEntryKindHandoff, MetaJSON: ackMeta, CreatedAt: after.Add(time.Minute)},
			{Kind: WorkItemEntryKindHandoff, MetaJSON: statusMeta, CreatedAt: after.Add(2 * time.Minute)},
		}, later},
		{"receipt only never sets dispatch", nil, []WorkItemEntry{{Kind: WorkItemEntryKindHandoff, MetaJSON: receiptMeta, CreatedAt: latest}}, time.Time{}},
		{"zero handoff", nil, []WorkItemEntry{{Kind: WorkItemEntryKindHandoff, MetaJSON: dispatchMeta}, {Kind: WorkItemEntryKindComment, CreatedAt: latest}}, time.Time{}},
		{"empty", nil, nil, time.Time{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := WorkItemViewStateInput{Runs: tc.runs, Entries: tc.entries}
			got := ComputeWorkItemViewState(in).LastDispatchedAt
			if tc.want.IsZero() {
				if got != nil {
					t.Fatalf("unexpected dispatch: %v", got)
				}
				return
			}
			if got == nil || !got.Equal(tc.want) || got.Location() != time.UTC || got == ComputeWorkItemViewState(in).LastDispatchedAt {
				t.Fatalf("got %v, want fresh UTC copy of %v", got, tc.want)
			}
		})
	}
}

func TestWorkItemViewNextActor(t *testing.T) {
	roles := WorkItem{AssigneeName: " builder ", ReviewerName: "reviewer", SignerName: "signer", CreatedBy: "creator"}
	for _, tc := range []struct {
		wi                        WorkItem
		stage, kind, label, actor string
	}{
		{roles, "", "", "未开始", "builder"},
		{WorkItem{CreatedBy: "creator"}, "", "", "未开始", "creator"},
		{roles, "", "question", "需要你回答", "signer"},
		{WorkItem{SignerName: " ", ReviewerName: "reviewer", CreatedBy: "creator"}, "", "question", "需要你回答", "reviewer"},
		{WorkItem{AssigneeName: "builder", CreatedBy: "creator"}, "", "question", "需要你回答", "creator"},
		{WorkItem{AssigneeName: "builder"}, "", "question", "需要你回答", "builder"},
		{roles, "awaiting_review", "", "待复核", "reviewer"},
		{roles, "awaiting_signoff", "", "等你确认", "signer"},
		{WorkItem{ReviewerName: "reviewer"}, "awaiting_signoff", "", "等你确认", "reviewer"},
		{roles, "returned", "", "待修改", "builder"},
		{WorkItem{CreatedBy: "creator"}, "returned", "", "待修改", "creator"},
		{roles, "running", "", "正在做", "builder"},
		{roles, "", "comment", "讨论中", "builder"},
		{WorkItem{ReviewerName: "reviewer", CreatedBy: "creator"}, "", "decision", "讨论中", "reviewer"},
		{WorkItem{CreatedBy: "creator"}, "", "handoff", "讨论中", "creator"},
	} {
		tc.wi.DeliveryStage = tc.stage
		got := ComputeWorkItemViewState(WorkItemViewStateInput{WorkItem: tc.wi, Entries: []WorkItemEntry{{Kind: tc.kind}}})
		if got.NextActor != tc.actor || got.DisplayLabel != tc.label {
			t.Errorf("%s/%s: got %+v, want %s/%s", tc.stage, tc.kind, got, tc.label, tc.actor)
		}
	}
	if got := ComputeWorkItemViewState(WorkItemViewStateInput{Candidates: []Candidate{{}}}); got.DisplayLabel != WorkItemLabelDiscussing || got.Tone != WorkItemViewToneActive {
		t.Errorf("candidate alone: %+v", got)
	}
}

func TestWorkItemViewIgnoresProse(t *testing.T) {
	for _, text := range []string{"执行项目：...", "已完成", "待复核", "需要你回答"} {
		for _, kind := range []string{"", WorkItemEntryKindAudit, WorkItemEntryKindComment, WorkItemEntryKindQuestion} {
			in := WorkItemViewStateInput{WorkItem: WorkItem{AssigneeName: "builder", SignerName: "signer"}, Entries: []WorkItemEntry{{Kind: kind}}}
			want := ComputeWorkItemViewState(in)
			in.WorkItem.Title, in.WorkItem.IntentMarkdown, in.Entries[0].BodyMarkdown = text, text, text
			if got := ComputeWorkItemViewState(in); got != want {
				t.Errorf("%q/%q changed %+v to %+v", text, kind, want, got)
			}
		}
	}
}

func TestWorkItemViewInactiveRunDoesNotReportRunning(t *testing.T) {
	for _, tc := range []struct {
		name      string
		stage     string
		runStatus string
		wantLabel string
		wantTone  string
	}{
		{"running+failed", DeliveryStageRunning, "failed", WorkItemLabelReturned, WorkItemViewToneUrgent},
		{"running+cancelled", DeliveryStageRunning, "cancelled", WorkItemLabelReturned, WorkItemViewToneUrgent},
		{"verifying+failed", DeliveryStageVerifying, "failed", WorkItemLabelReturned, WorkItemViewToneUrgent},
		{"running+paused", DeliveryStageRunning, "paused", WorkItemLabelDiscussing, WorkItemViewToneActive},
		{"verifying+succeeded", DeliveryStageVerifying, "succeeded", WorkItemLabelDiscussing, WorkItemViewToneActive},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := ComputeWorkItemViewState(WorkItemViewStateInput{
				WorkItem: WorkItem{DeliveryStage: tc.stage, AssigneeName: "builder"},
				Runs:     []Run{{Status: tc.runStatus}},
			})
			if got.IsRunning || got.DisplayLabel != tc.wantLabel || got.Tone != tc.wantTone {
				t.Fatalf("got %+v, want isRunning=false label=%s tone=%s", got, tc.wantLabel, tc.wantTone)
			}
		})
	}
}

func TestWorkItemViewLocalExecutionTerminalStatus(t *testing.T) {
	base := time.Date(2026, 12, 28, 1, 0, 0, 0, time.UTC)
	dispatchR1 := WorkItemEntry{
		ID: "d1", Kind: WorkItemEntryKindHandoff, CreatedAt: base,
		MetaJSON: `{"kind":"dispatch","instanceId":"loop-1","leaseId":"lease-1","round":1,"status":"running"}`,
	}
	dispatchR2 := WorkItemEntry{
		ID: "d2", Kind: WorkItemEntryKindHandoff, CreatedAt: base.Add(2 * time.Minute),
		MetaJSON: `{"kind":"dispatch","instanceId":"loop-2","leaseId":"lease-2","round":2,"status":"running"}`,
	}
	for _, tc := range []struct {
		name        string
		entries     []WorkItemEntry
		wantRunning bool
		wantLabel   string
		wantTone    string
		wantDispAt  time.Time
	}{
		{
			name: "cancelled local execution stops reporting running",
			entries: []WorkItemEntry{
				dispatchR1,
				{ID: "c1", Kind: WorkItemEntryKindHandoff, CreatedAt: base.Add(time.Minute), MetaJSON: `{"kind":"status","status":"cancelled","runId":"loop-1","round":1}`},
			},
			wantRunning: false, wantLabel: WorkItemLabelReturned, wantTone: WorkItemViewToneUrgent, wantDispAt: base,
		},
		{
			name: "failed local execution reports returned",
			entries: []WorkItemEntry{
				dispatchR1,
				{ID: "f1", Kind: WorkItemEntryKindHandoff, CreatedAt: base.Add(time.Minute), MetaJSON: `{"kind":"status","status":"failed","runId":"loop-1","round":1}`},
			},
			wantRunning: false, wantLabel: WorkItemLabelReturned, wantTone: WorkItemViewToneUrgent, wantDispAt: base,
		},
		{
			name: "unrelated non-loop failed audit does not stop running local execution",
			entries: []WorkItemEntry{
				dispatchR1,
				{ID: "a-review", Kind: WorkItemEntryKindAudit, CreatedAt: base.Add(time.Minute), MetaJSON: `{"source":"astra_review","status":"failed"}`},
			},
			wantRunning: true, wantLabel: WorkItemLabelRunning, wantTone: WorkItemViewToneActive, wantDispAt: base,
		},
		{
			name: "CollabLoops.report failed audit entry stops reporting running",
			entries: []WorkItemEntry{
				dispatchR1,
				{ID: "a-fail", Kind: WorkItemEntryKindAudit, CreatedAt: base.Add(time.Minute), MetaJSON: `{"eventId":"loop:loop-1:report:l1:1","kind":"status","source":"loop","status":"failed","runId":"loop-1","round":1}`},
			},
			wantRunning: false, wantLabel: WorkItemLabelReturned, wantTone: WorkItemViewToneUrgent, wantDispAt: base,
		},
		{
			name: "CollabLoops.report env_blocked audit entry stops reporting running",
			entries: []WorkItemEntry{
				dispatchR1,
				{ID: "a-env", Kind: WorkItemEntryKindAudit, CreatedAt: base.Add(time.Minute), MetaJSON: `{"eventId":"loop:loop-1:env:l1:1","kind":"env_blocked","source":"loop","status":"env_blocked","runId":"loop-1","round":1}`},
			},
			wantRunning: false, wantLabel: WorkItemLabelReturned, wantTone: WorkItemViewToneUrgent, wantDispAt: base,
		},
		{
			name: "CollabLoops.report question entry stops reporting running while waiting",
			entries: []WorkItemEntry{
				dispatchR1,
				{ID: "q-loop", Kind: WorkItemEntryKindQuestion, Stance: "question", CreatedAt: base.Add(time.Minute), MetaJSON: `{"eventId":"loop:loop-1:report:l1:1","kind":"question","source":"loop","status":"waiting_human","runId":"loop-1","round":1}`},
			},
			wantRunning: false, wantLabel: WorkItemLabelNeedsAnswer, wantTone: WorkItemViewToneUrgent, wantDispAt: base,
		},
		{
			name: "answered CollabLoops.report question leaves waiting without falsely reporting running",
			entries: []WorkItemEntry{
				dispatchR1,
				{ID: "q-loop", Kind: WorkItemEntryKindQuestion, Stance: "question", CreatedAt: base.Add(time.Minute), MetaJSON: `{"eventId":"loop:loop-1:report:l1:1","kind":"question","source":"loop","status":"waiting_human","runId":"loop-1","round":1}`},
				{ID: "q-reply", Kind: WorkItemEntryKindComment, ParentEntryID: "q-loop", CreatedAt: base.Add(2 * time.Minute)},
			},
			wantRunning: false, wantLabel: WorkItemLabelDiscussing, wantTone: WorkItemViewToneActive, wantDispAt: base,
		},
		{
			name: "waiting_human local status reports needs answer",
			entries: []WorkItemEntry{
				dispatchR1,
				{ID: "w1", Kind: WorkItemEntryKindHandoff, CreatedAt: base.Add(time.Minute), MetaJSON: `{"kind":"status","status":"waiting_human","runId":"loop-1","round":1}`},
			},
			wantRunning: false, wantLabel: WorkItemLabelNeedsAnswer, wantTone: WorkItemViewToneUrgent, wantDispAt: base,
		},
		{
			name: "review receipt ends local running without overwriting dispatch timestamp",
			entries: []WorkItemEntry{
				dispatchR1,
				{ID: "r1", Kind: WorkItemEntryKindHandoff, CreatedAt: base.Add(time.Minute), MetaJSON: `{"status":"review","source":"loop","runId":"loop-1","round":1}`},
			},
			wantRunning: false, wantLabel: WorkItemLabelDiscussing, wantTone: WorkItemViewToneActive, wantDispAt: base,
		},
		{
			name: "stale cancel from round 1 does not stop round 2 dispatch",
			entries: []WorkItemEntry{
				dispatchR1,
				dispatchR2,
				{ID: "c1-late", Kind: WorkItemEntryKindHandoff, CreatedAt: base.Add(3 * time.Minute), MetaJSON: `{"kind":"status","status":"cancelled","runId":"loop-1","round":1}`},
			},
			wantRunning: true, wantLabel: WorkItemLabelRunning, wantTone: WorkItemViewToneActive, wantDispAt: base.Add(2 * time.Minute),
		},
		{
			name: "redispatch after cancel resumes running",
			entries: []WorkItemEntry{
				dispatchR1,
				{ID: "c1", Kind: WorkItemEntryKindHandoff, CreatedAt: base.Add(time.Minute), MetaJSON: `{"kind":"status","status":"cancelled","runId":"loop-1","round":1}`},
				dispatchR2,
			},
			wantRunning: true, wantLabel: WorkItemLabelRunning, wantTone: WorkItemViewToneActive, wantDispAt: base.Add(2 * time.Minute),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := ComputeWorkItemViewState(WorkItemViewStateInput{
				WorkItem: WorkItem{DeliveryStage: DeliveryStageRunning, Status: WorkItemStatusActive, AssigneeName: "builder", SignerName: "signer"},
				Entries:  tc.entries,
			})
			if got.IsRunning != tc.wantRunning || got.DisplayLabel != tc.wantLabel || got.Tone != tc.wantTone {
				t.Fatalf("got %+v, want running=%v label=%s tone=%s", got, tc.wantRunning, tc.wantLabel, tc.wantTone)
			}
			if got.LastDispatchedAt == nil || !got.LastDispatchedAt.Equal(tc.wantDispAt) {
				t.Fatalf("LastDispatchedAt = %v, want %v", got.LastDispatchedAt, tc.wantDispAt)
			}
		})
	}
}
