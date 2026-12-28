package repo

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"agentflow/internal/domain"
)

func TestWorkItemTicketBudget(t *testing.T) {
	store, err := OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	budgets := store.WorkItemBudgets
	if budgets == nil || budgets != store.WorkItemBudgetsRepo {
		t.Fatal("budget repository not wired")
	}
	got, err := budgets.Get(" ticket ", 100)
	if err != nil || got.TicketID != "ticket" || got.TokenLimit != 100 || got.CircuitBroken || len(got.PendingPauseRunIDs) != 0 || got.PauseReason != "" {
		t.Fatalf("default: %+v, %v", got, err)
	}
	var count int64
	if err := store.DB.Model(&workItemTicketBudgetRow{}).Count(&count).Error; err != nil || count != 0 {
		t.Fatalf("get created %d rows: %v", count, err)
	}
	for _, id := range []string{"", "  "} {
		if _, err := budgets.Get(id, 100); err == nil {
			t.Error("empty ID accepted for get")
		}
		if _, err := budgets.Update(id, 100, func(*WorkItemTicketBudget) { t.Error("callback invoked for empty ID") }); err == nil {
			t.Error("empty ID accepted for update")
		}
	}
	if _, err := budgets.Update("bad", 0, nil); err == nil {
		t.Error("accepted zero default")
	}

	created, err := budgets.Update("ticket", 100, func(b *WorkItemTicketBudget) {
		if b.TokenLimit != 100 {
			t.Errorf("initial limit: %d", b.TokenLimit)
		}
		b.TokenLimit = 250
	})
	if err != nil || created.TokenLimit != 250 || created.CreatedAt.IsZero() || created.UpdatedAt.IsZero() {
		t.Fatalf("create: %+v, %v", created, err)
	}
	updated, err := newStore(store.DB).WorkItemBudgets.Update("ticket", 500, func(b *WorkItemTicketBudget) {
		if b.TokenLimit != 250 {
			t.Errorf("lost previous limit: %d", b.TokenLimit)
		}
		b.TicketID = "other"
		b.CircuitBroken = true
		b.PendingPauseRunIDs = []string{"run-b", "run-a", "run-b", " "}
		b.PauseReason = "达到上限 🛑"
	})
	if err != nil || updated.TicketID != "ticket" || !updated.CreatedAt.Equal(created.CreatedAt) || updated.UpdatedAt.Before(created.UpdatedAt) {
		t.Fatalf("update: %+v, %v", updated, err)
	}
	got, err = budgets.Get("ticket", 500)
	if err != nil || got.TokenLimit != 250 || !got.CircuitBroken || !slices.Equal(got.PendingPauseRunIDs, []string{"run-b", "run-a"}) || got.PauseReason != "达到上限 🛑" {
		t.Fatalf("persisted trip: %+v, %v", got, err)
	}
	if other, err := budgets.Get("other", 500); err != nil || other.TokenLimit != 500 || other.CircuitBroken {
		t.Fatalf("unrelated ticket: %+v, %v", other, err)
	}
	for _, limit := range []int64{0, -1} {
		got, err = budgets.Update("ticket", 300, func(b *WorkItemTicketBudget) {
			b.TokenLimit = limit
			b.CircuitBroken = false
			b.PauseReason = ""
		})
		if err != nil || got.TokenLimit != 300 {
			t.Fatalf("invalid limit: %+v, %v", got, err)
		}
	}
	if err := store.DB.Model(&workItemTicketBudgetRow{}).Where("ticket_id = ?", "ticket").Update("token_limit", -1).Error; err != nil {
		t.Fatal(err)
	}
	got, err = budgets.Get("ticket", 600)
	if err != nil || got.TokenLimit != 600 || got.CircuitBroken || got.PauseReason != "" {
		t.Fatalf("stored invalid limit or failed reset: %+v, %v", got, err)
	}
}

func TestWorkItemTicketBudgetTransactions(t *testing.T) {
	store, err := OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	const writers = 8
	results := make(chan error, writers)
	for range writers {
		go func() {
			_, err := store.WorkItemBudgets.Update("shared", 10, func(b *WorkItemTicketBudget) { b.TokenLimit++ })
			results <- err
		}()
	}
	for range writers {
		if err := <-results; err != nil {
			t.Error(err)
		}
	}
	got, err := store.WorkItemBudgets.Get("shared", 10)
	if err != nil || got.TokenLimit != 10+writers {
		t.Fatalf("lost update: %+v, %v", got, err)
	}

	// Force the final save to fail after the initial insert and mutation.
	if err := store.DB.Exec(`CREATE TRIGGER reject_budget BEFORE UPDATE ON work_item_ticket_budgets
		WHEN NEW.token_limit = 42 BEGIN SELECT RAISE(ABORT, 'rejected'); END`).Error; err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"new", "shared"} {
		if _, err := store.WorkItemBudgets.Update(id, 10, func(b *WorkItemTicketBudget) { b.TokenLimit = 42 }); err == nil {
			t.Fatalf("expected rollback for %s", id)
		}
	}
	if got, err := store.WorkItemBudgets.Get("new", 11); err != nil || got.TokenLimit != 11 || !got.CreatedAt.IsZero() {
		t.Fatalf("insert survived rollback: %+v, %v", got, err)
	}
	if got, err := store.WorkItemBudgets.Get("shared", 11); err != nil || got.TokenLimit != 10+writers {
		t.Fatalf("update survived rollback: %+v, %v", got, err)
	}
}

func TestRunStartedAtOnAdmitAndPromote(t *testing.T) {
	store, err := OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	// Immediate running admission populates StartedAt automatically.
	running := domain.Run{ID: "admit-run", Status: "running", CreatedAt: time.Now().UTC().Add(-time.Minute)}
	if err := store.PutRun(running); err != nil {
		t.Fatal(err)
	}
	hdrs, err := store.RunViewHeaders([]string{running.ID})
	if err != nil {
		t.Fatal(err)
	}
	firstStart := hdrs[running.ID].StartedAt
	if firstStart.IsZero() {
		t.Fatalf("expected StartedAt populated for immediately running run")
	}
	// Subsequent write with zero StartedAt preserves the original start timestamp.
	if err := store.PutRun(running); err != nil {
		t.Fatal(err)
	}
	hdrs, err = store.RunViewHeaders([]string{running.ID})
	if err != nil {
		t.Fatal(err)
	}
	if !hdrs[running.ID].StartedAt.Equal(firstStart) {
		t.Fatalf("expected StartedAt preserved (%v), got %v", firstStart, hdrs[running.ID].StartedAt)
	}

	// Queued run keeps StartedAt zero until promoted.
	queued := domain.Run{ID: "queued-run", Status: "queued", CreatedAt: time.Now().UTC().Add(-time.Hour)}
	if err := store.PutRun(queued); err != nil {
		t.Fatal(err)
	}
	if err := store.DB.Model(&runRow{}).Where("id = ?", queued.ID).Update("quota_bucket", "project:test").Error; err != nil {
		t.Fatal(err)
	}
	hdrs, err = store.RunViewHeaders([]string{queued.ID})
	if err != nil {
		t.Fatal(err)
	}
	if !hdrs[queued.ID].StartedAt.IsZero() {
		t.Fatalf("expected queued run StartedAt zero, got %v", hdrs[queued.ID].StartedAt)
	}
	promoted, err := store.PromoteQueuedRuns()
	if err != nil {
		t.Fatal(err)
	}
	if len(promoted) != 1 || promoted[0] != queued.ID {
		t.Fatalf("expected queued run promoted, got %v", promoted)
	}
	hdrs, err = store.RunViewHeaders([]string{queued.ID})
	if err != nil {
		t.Fatal(err)
	}
	if hdrs[queued.ID].StartedAt.IsZero() {
		t.Fatalf("expected StartedAt populated when promoted from queued to running")
	}

	// Paused queued runs must NOT be promoted until ClearQueuedRunPause releases them.
	pausedQueued := domain.Run{ID: "queued-paused-run", Status: "queued", CreatedAt: time.Now().UTC().Add(-time.Hour)}
	if err := store.PutRun(pausedQueued); err != nil {
		t.Fatal(err)
	}
	if err := store.DB.Model(&runRow{}).Where("id = ?", pausedQueued.ID).Update("quota_bucket", "project:test-paused").Error; err != nil {
		t.Fatal(err)
	}
	if _, err := store.RequestRunPause(pausedQueued.ID); err != nil {
		t.Fatalf("RequestRunPause on queued run failed: %v", err)
	}
	if promoted, err := store.PromoteQueuedRuns(); err != nil || len(promoted) != 0 {
		t.Fatalf("paused queued run must not be promoted, got promoted=%v err=%v", promoted, err)
	}
	if _, err := store.ClearQueuedRunPause(pausedQueued.ID); err != nil {
		t.Fatalf("ClearQueuedRunPause failed: %v", err)
	}
	if promoted, err := store.PromoteQueuedRuns(); err != nil || len(promoted) != 1 || promoted[0] != pausedQueued.ID {
		t.Fatalf("resumed queued run should promote, got promoted=%v err=%v", promoted, err)
	}

	// Cancelling a paused queued run must clear PauseRequested atomically.
	cancelQueued := domain.Run{ID: "queued-paused-cancel-run", Status: "queued", CreatedAt: time.Now().UTC().Add(-time.Hour)}
	if err := store.PutRun(cancelQueued); err != nil {
		t.Fatal(err)
	}
	if _, err := store.RequestRunPause(cancelQueued.ID); err != nil {
		t.Fatalf("RequestRunPause on queued cancel run failed: %v", err)
	}
	if cancelled, err := store.CancelQueuedRun(cancelQueued.ID); err != nil || !cancelled {
		t.Fatalf("CancelQueuedRun failed: cancelled=%v err=%v", cancelled, err)
	}
	if afterCancel, ok := store.RunState(cancelQueued.ID); !ok || afterCancel.Status != "cancelled" || afterCancel.PauseRequested || afterCancel.CancelRequested {
		t.Fatalf("CancelQueuedRun must clear pause_requested, got %+v", afterCancel)
	}
}

func TestWorkItemViewEntriesProjectionBoundedAndBatched(t *testing.T) {
	store, err := OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	wi, err := store.CreateWorkItem(domain.WorkItem{
		ProjectID: "proj-bound",
		Title:     "Bounded metadata test",
	})
	if err != nil {
		t.Fatal(err)
	}
	hugeBlob := strings.Repeat("x", 128*1024)
	dispatchMeta := fmt.Sprintf(`{"kind":"dispatch","instanceId":"loop-1","leaseId":"lease-1","round":1,"status":"running","hugeDetail":%q}`, hugeBlob)
	receiptMeta := fmt.Sprintf(`{"status":"review","source":"loop","runId":"loop-1","round":1,"files":[{"path":"a.go","evidence":%q}]}`, hugeBlob)
	cancelMeta := `{"kind":"status","status":"cancelled","runId":"loop-1","round":1}`

	if _, _, err := store.AppendWorkItemEntry(domain.WorkItemEntry{WorkItemID: wi.ID, Kind: domain.WorkItemEntryKindAudit, MetaJSON: `{"source":"astra_review","status":"failed"}`, BodyMarkdown: "review-audit"}); err != nil {
		t.Fatal(err)
	}
	envBlockedAuditMeta := fmt.Sprintf(`{"eventId":"loop:loop-1:env:l1:1","kind":"env_blocked","runId":"loop-1","round":1,"source":"loop","status":"env_blocked","diagnostic":%q}`, hugeBlob)
	if _, _, err := store.AppendWorkItemEntry(domain.WorkItemEntry{WorkItemID: wi.ID, Kind: domain.WorkItemEntryKindAudit, MetaJSON: envBlockedAuditMeta, BodyMarkdown: "env-blocked"}); err != nil {
		t.Fatal(err)
	}
	loopQuestionMeta := fmt.Sprintf(`{"eventId":"loop:loop-1:report:l1:2","kind":"question","runId":"loop-1","round":1,"source":"loop","status":"waiting_human","changedFiles":[%q]}`, hugeBlob)
	if _, _, err := store.AppendWorkItemEntry(domain.WorkItemEntry{WorkItemID: wi.ID, Kind: domain.WorkItemEntryKindQuestion, Stance: "question", MetaJSON: loopQuestionMeta, BodyMarkdown: "need input"}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.AppendWorkItemEntry(domain.WorkItemEntry{WorkItemID: wi.ID, Kind: domain.WorkItemEntryKindComment, MetaJSON: dispatchMeta, BodyMarkdown: "comment"}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.AppendWorkItemEntry(domain.WorkItemEntry{WorkItemID: wi.ID, Kind: domain.WorkItemEntryKindHandoff, MetaJSON: "{not-json", BodyMarkdown: "corrupt"}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.AppendWorkItemEntry(domain.WorkItemEntry{WorkItemID: wi.ID, Kind: domain.WorkItemEntryKindHandoff, MetaJSON: dispatchMeta, BodyMarkdown: "dispatch"}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.AppendWorkItemEntry(domain.WorkItemEntry{WorkItemID: wi.ID, Kind: domain.WorkItemEntryKindHandoff, MetaJSON: receiptMeta, BodyMarkdown: "receipt"}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.AppendWorkItemEntry(domain.WorkItemEntry{WorkItemID: wi.ID, Kind: domain.WorkItemEntryKindHandoff, MetaJSON: cancelMeta, BodyMarkdown: "cancel"}); err != nil {
		t.Fatal(err)
	}

	// Build >200 work item IDs to exercise batching across chunk boundaries.
	ids := make([]string, 0, workItemViewQueryBatchSize+15)
	for i := 0; i < workItemViewQueryBatchSize+10; i++ {
		ids = append(ids, fmt.Sprintf("missing-wi-%d", i))
	}
	ids = append(ids, wi.ID, wi.ID, "")

	projected, err := store.ListWorkItemViewEntries(ids)
	if err != nil {
		t.Fatalf("ListWorkItemViewEntries failed: %v", err)
	}
	entries := projected[wi.ID]
	if len(entries) != 7 {
		t.Fatalf("expected 7 projected entries (excluding plain audit, keeping loop audit & question), got %d: %+v", len(entries), entries)
	}
	for _, e := range entries {
		if e.Kind == domain.WorkItemEntryKindComment && e.MetaJSON != "" {
			t.Fatalf("comment entry should have empty MetaJSON, got %q", e.MetaJSON)
		}
		if len(e.MetaJSON) > 512 {
			t.Fatalf("%s MetaJSON was not compacted (len=%d)", e.Kind, len(e.MetaJSON))
		}
		if strings.Contains(e.MetaJSON, "hugeDetail") || strings.Contains(e.MetaJSON, "evidence") || strings.Contains(e.MetaJSON, "diagnostic") || strings.Contains(e.MetaJSON, "changedFiles") {
			t.Fatalf("compact MetaJSON leaked bulky payload fields: %q", e.MetaJSON)
		}
	}
	fullEntries, err := store.ListWorkItemEntries(wi.ID)
	if err != nil {
		t.Fatal(err)
	}
	wantView := domain.ComputeWorkItemViewState(domain.WorkItemViewStateInput{
		WorkItem: domain.WorkItem{ID: wi.ID, DeliveryStage: domain.DeliveryStageRunning, Status: domain.WorkItemStatusActive},
		Entries:  fullEntries,
	})
	gotView := domain.ComputeWorkItemViewState(domain.WorkItemViewStateInput{
		WorkItem: domain.WorkItem{ID: wi.ID, DeliveryStage: domain.DeliveryStageRunning, Status: domain.WorkItemStatusActive},
		Entries:  entries,
	})
	if gotView.Stage != wantView.Stage || gotView.DisplayLabel != wantView.DisplayLabel || gotView.Tone != wantView.Tone || gotView.IsRunning != wantView.IsRunning ||
		(gotView.LastDispatchedAt == nil) != (wantView.LastDispatchedAt == nil) ||
		(gotView.LastDispatchedAt != nil && !gotView.LastDispatchedAt.Equal(*wantView.LastDispatchedAt)) {
		t.Fatalf("compact projection view %+v diverged from full view %+v", gotView, wantView)
	}
}
