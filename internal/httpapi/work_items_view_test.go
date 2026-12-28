package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/engine"
	"agentflow/internal/repo"
	"agentflow/internal/runtime"
)

func TestWorkItemViewStateAcrossReadEndpoints(t *testing.T) {
	h := newADEThreeUserHarness(t, [3]string{"Builder", "Reviewer", "Signer"}, "View Project", "Other Project")
	at := time.Date(2026, 12, 25, 6, 0, 0, 0, time.UTC)
	run := domain.Run{ID: "view-run", Status: "running", StartedAt: at, CreatedAt: at.Add(-time.Hour)}
	if err := h.store.PutRun(run); err != nil {
		t.Fatal(err)
	}
	wi, err := h.store.CreateWorkItem(domain.WorkItem{
		Title: "已完成", ProjectID: h.proj.ID, ActiveRunID: run.ID, SignerName: "Signer",
		ViewState: &domain.WorkItemViewState{DisplayLabel: domain.WorkItemLabelDone},
	})
	if err != nil {
		t.Fatal(err)
	}
	if wi.ViewState != nil {
		t.Fatal("derived state persisted in work item payload")
	}
	if _, _, err := h.store.AppendWorkItemEntry(domain.WorkItemEntry{WorkItemID: wi.ID, Kind: domain.WorkItemEntryKindQuestion}); err != nil {
		t.Fatal(err)
	}

	const base = "/api/v1/work-items"
	for _, path := range []string{base + "?projectId=" + wi.ProjectID, base + "/" + wi.ID, base + "/" + wi.ID + "/delivery-sheet"} {
		_, raw := h.call(h.cookieA, http.MethodGet, path, nil, http.StatusOK)
		var body struct {
			WorkItem domain.WorkItem   `json:"workItem"`
			Items    []domain.WorkItem `json:"items"`
		}
		if err := json.Unmarshal(raw, &body); err != nil {
			t.Fatal(err)
		}
		item := body.WorkItem
		for _, candidate := range body.Items {
			if candidate.ID == wi.ID {
				item = candidate
			}
		}
		got := item.ViewState
		if item.ID != wi.ID || got == nil || got.Stage != domain.DeliveryStageRunning || !got.IsRunning ||
			got.DisplayLabel != domain.WorkItemLabelNeedsAnswer || got.Tone != domain.WorkItemViewToneUrgent ||
			got.NextActor != "Signer" || got.LastDispatchedAt == nil || !got.LastDispatchedAt.Equal(at) {
			t.Errorf("%s: unexpected view %+v", path, got)
		}
	}
}

func TestWorkItemEventsRoute(t *testing.T) {
	h := newADEThreeUserHarness(t, [3]string{"Builder", "Reviewer", "Signer"}, "Events Project", "Other Project")
	// An already cancelled request exercises the SSE handshake without opening a socket.
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/v1/events", nil)
	req.AddCookie(h.cookieA)
	w := httptest.NewRecorder()
	h.srv.ServeHTTP(w, req)
	if w.Code != http.StatusOK || !strings.HasPrefix(w.Header().Get("Content-Type"), "text/event-stream") || !strings.Contains(w.Body.String(), "event: connected") {
		t.Errorf("missing event stream handshake, status %d", w.Code)
	}
}

func TestTicketBudgetProjectionPersistence(t *testing.T) {
	store, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	d := &deps{repo: store, engine: engine.New(store, runtime.NewManager(t.TempDir()))}
	run := domain.Run{ID: "budget-run", Status: "running", CreatedAt: time.Now().UTC(), Usage: domain.TokenUsage{TotalTokens: 80}}
	if err := store.PutRun(run); err != nil {
		t.Fatal(err)
	}
	scope := resolvedTicketScope{TicketID: "ticket", Runs: []domain.Run{run}}
	if _, err := store.WorkItemBudgets.Update(scope.TicketID, defaultTicketTokenLimit, func(b *repo.WorkItemTicketBudget) { b.TokenLimit = 100 }); err != nil {
		t.Fatal(err)
	}
	if got := buildTicketBudgetProjection(d, scope); got.Status != "warning" || got.UsagePct != 80 || got.CircuitBroken {
		t.Fatalf("warning: %+v", got)
	}
	scope.Runs[0].Usage.TotalTokens = 100
	got := buildTicketBudgetProjection(d, scope)
	if !got.Paused || !got.CircuitBroken || got.Status != "tripped" || got.PauseReason == "" || got.TokenLimit != 100 {
		t.Fatalf("trip: %+v", got)
	}
	if paused, ok := store.RunState(run.ID); !ok || (!paused.PauseRequested && paused.Status != "paused") {
		t.Fatalf("expected engine pause at the limit, got status %q", paused.Status)
	}
	scope.Runs = nil
	if again := buildTicketBudgetProjection(d, scope); !again.CircuitBroken || again.PauseReason != got.PauseReason {
		t.Fatalf("trip not persisted: %+v", again)
	}
	// Simulate a crash after trip persistence with both a queued run and a missing/unresolvable run ID pending.
	queuedRun := domain.Run{ID: "budget-queued-after-crash", Status: "queued", PauseRequested: false, CreatedAt: time.Now().UTC(), Usage: domain.TokenUsage{TotalTokens: 10}}
	if err := store.PutRun(queuedRun); err != nil {
		t.Fatal(err)
	}
	if _, err := store.WorkItemBudgets.Update(scope.TicketID, defaultTicketTokenLimit, func(b *repo.WorkItemTicketBudget) {
		b.PendingPauseRunIDs = []string{queuedRun.ID, "missing-transient-run"}
	}); err != nil {
		t.Fatal(err)
	}
	// Even when scope.Runs is empty (simulating an incomplete RunsRepo.Runs lookup), pending IDs are enforced directly
	// and unresolved IDs are NOT cleared.
	retryGot := buildTicketBudgetProjection(d, resolvedTicketScope{TicketID: "ticket", Runs: nil})
	if !retryGot.CircuitBroken || !retryGot.Paused {
		t.Fatalf("expected queued run pending pause to succeed even with empty scope.Runs: %+v", retryGot)
	}
	if afterCrash, ok := store.RunState(queuedRun.ID); !ok || !afterCrash.PauseRequested || afterCrash.Status != "queued" {
		t.Fatalf("expected queued run paused in queue, got status=%q pauseRequested=%v", afterCrash.Status, afterCrash.PauseRequested)
	}
	storedBudget, err := store.WorkItemBudgets.Get(scope.TicketID, defaultTicketTokenLimit)
	if err != nil || len(storedBudget.PendingPauseRunIDs) != 1 || storedBudget.PendingPauseRunIDs[0] != "missing-transient-run" {
		t.Fatalf("expected resolved queued run removed while unresolved run stays pending, got err=%v budget=%+v", err, storedBudget)
	}

	// Resuming the queued run (and having another run still pending) MUST NOT re-pause the resumed run or any newly added run!
	if err := d.engine.ResumePaused(queuedRun.ID, ""); err != nil {
		t.Fatalf("ResumePaused on paused queued run failed: %v", err)
	}
	newRun := domain.Run{
		ID:               "budget-new-run-after-resume",
		Status:           "running",
		PauseRequested:   false,
		ExecutionContext: domain.TelemetryContext{ProjectID: "proj-new-run"},
		CreatedAt:        time.Now().UTC(),
		Usage:            domain.TokenUsage{TotalTokens: 5},
	}
	if err := store.PutRun(newRun); err != nil {
		t.Fatal(err)
	}
	resumedGot := buildTicketBudgetProjection(d, resolvedTicketScope{TicketID: "ticket", Runs: []domain.Run{queuedRun, newRun}})
	if !resumedGot.CircuitBroken || resumedGot.Paused {
		t.Fatalf("expected persisted breaker without re-pausing resumed/new runs: %+v", resumedGot)
	}
	if afterQ, ok := store.RunState(queuedRun.ID); !ok || afterQ.PauseRequested {
		t.Fatalf("reading budget re-paused already-resumed queued run: %+v", afterQ)
	}
	if afterNew, ok := store.RunState(newRun.ID); !ok || afterNew.PauseRequested || afterNew.Status != "running" {
		t.Fatalf("reading budget paused newly added run outside pending set: status=%q pauseRequested=%v", afterNew.Status, afterNew.PauseRequested)
	}

	// An active PauseClaimUntil lease prevents a concurrent budget read from executing Pause on claimed pending IDs.
	claimedRun := domain.Run{
		ID:               "budget-claimed-run",
		Status:           "running",
		PauseRequested:   false,
		ExecutionContext: domain.TelemetryContext{ProjectID: "proj-claimed-run"},
		CreatedAt:        time.Now().UTC(),
	}
	if err := store.PutRun(claimedRun); err != nil {
		t.Fatal(err)
	}
	futureClaim := time.Now().UTC().Add(time.Minute)
	if _, err := store.WorkItemBudgets.Update(scope.TicketID, defaultTicketTokenLimit, func(b *repo.WorkItemTicketBudget) {
		b.PendingPauseRunIDs = []string{claimedRun.ID}
		b.PauseClaimUntil = &futureClaim
	}); err != nil {
		t.Fatal(err)
	}
	_ = buildTicketBudgetProjection(d, resolvedTicketScope{TicketID: "ticket", Runs: []domain.Run{claimedRun}})
	if afterClaimed, ok := store.RunState(claimedRun.ID); !ok || afterClaimed.PauseRequested || afterClaimed.Status != "running" {
		t.Fatalf("concurrent budget read must not pause run while claim lease is active: status=%q pauseRequested=%v", afterClaimed.Status, afterClaimed.PauseRequested)
	}
}

func TestWorkItemViewStateStatusOnlyPatch(t *testing.T) {
	h := newADEThreeUserHarness(t, [3]string{"Builder", "Reviewer", "Signer"}, "Status Patch Project", "Other Project")
	wi, err := h.store.CreateWorkItem(domain.WorkItem{
		Title: "Status only patch", ProjectID: h.proj.ID, ReviewerName: "Reviewer",
	})
	if err != nil {
		t.Fatal(err)
	}
	h.call(h.cookieA, http.MethodPatch, "/api/v1/work-items/"+wi.ID, map[string]any{
		"status": string(domain.WorkItemStatusAwaitingReview),
	}, http.StatusOK)

	const base = "/api/v1/work-items"
	for _, path := range []string{base + "?projectId=" + wi.ProjectID, base + "/" + wi.ID} {
		_, raw := h.call(h.cookieA, http.MethodGet, path, nil, http.StatusOK)
		var body struct {
			WorkItem domain.WorkItem   `json:"workItem"`
			Items    []domain.WorkItem `json:"items"`
		}
		if err := json.Unmarshal(raw, &body); err != nil {
			t.Fatal(err)
		}
		item := body.WorkItem
		for _, candidate := range body.Items {
			if candidate.ID == wi.ID {
				item = candidate
			}
		}
		if item.ViewState == nil || item.ViewState.Stage != domain.DeliveryStageAwaitingReview || item.ViewState.DisplayLabel != domain.WorkItemLabelAwaitingReview {
			t.Fatalf("%s: status-only patch masked by default delivery stage: %+v", path, item.ViewState)
		}
	}
}

func TestWorkItemViewStateListAndDetailAgreeOnHandoffMetadata(t *testing.T) {
	h := newADEThreeUserHarness(t, [3]string{"Builder", "Reviewer", "Signer"}, "Handoff Meta Project", "Other Project")
	wi, err := h.store.CreateWorkItem(domain.WorkItem{
		Title: "Local execution item", ProjectID: h.proj.ID, SignerName: "Signer",
	})
	if err != nil {
		t.Fatal(err)
	}
	dispatchEntry, _, err := h.store.AppendWorkItemEntry(domain.WorkItemEntry{
		WorkItemID: wi.ID,
		Kind:       domain.WorkItemEntryKindHandoff,
		MetaJSON:   `{"kind":"dispatch","instanceId":"loop-1","leaseId":"lease-1","round":1,"status":"running"}`,
	})
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(5 * time.Millisecond)
	if _, _, err := h.store.AppendWorkItemEntry(domain.WorkItemEntry{
		WorkItemID: wi.ID,
		Kind:       domain.WorkItemEntryKindHandoff,
		MetaJSON:   `{"status":"review","source":"loop","summary":"ready for review"}`,
	}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := h.store.AppendWorkItemEntry(domain.WorkItemEntry{
		WorkItemID: wi.ID,
		Kind:       domain.WorkItemEntryKindQuestion,
	}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := h.store.AppendWorkItemEntry(domain.WorkItemEntry{
		WorkItemID: wi.ID,
		Kind:       domain.WorkItemEntryKindHandoff,
		MetaJSON:   `{"commandId":"cmd-1","status":"applied","runId":"loop-1"}`,
	}); err != nil {
		t.Fatal(err)
	}

	const base = "/api/v1/work-items"
	for _, path := range []string{base + "?projectId=" + wi.ProjectID, base + "/" + wi.ID, base + "/" + wi.ID + "/delivery-sheet"} {
		_, raw := h.call(h.cookieA, http.MethodGet, path, nil, http.StatusOK)
		var body struct {
			WorkItem domain.WorkItem   `json:"workItem"`
			Items    []domain.WorkItem `json:"items"`
		}
		if err := json.Unmarshal(raw, &body); err != nil {
			t.Fatal(err)
		}
		item := body.WorkItem
		for _, candidate := range body.Items {
			if candidate.ID == wi.ID {
				item = candidate
			}
		}
		got := item.ViewState
		if got == nil || got.DisplayLabel != domain.WorkItemLabelNeedsAnswer || got.Tone != domain.WorkItemViewToneUrgent {
			t.Fatalf("%s: command ack hid unanswered question or changed label: %+v", path, got)
		}
		if got.LastDispatchedAt == nil || !got.LastDispatchedAt.Equal(dispatchEntry.CreatedAt.UTC()) {
			t.Fatalf("%s: expected LastDispatchedAt=%v (dispatch only, ignoring receipt/ack), got %v", path, dispatchEntry.CreatedAt.UTC(), got.LastDispatchedAt)
		}
	}
}

func TestTicketBudgetProjectionNilRepoIsStateless(t *testing.T) {
	for _, d := range []*deps{nil, {}, {repo: &repo.Store{}}} {
		scope := resolvedTicketScope{TicketID: "ticket", Runs: []domain.Run{{Status: "paused", Usage: domain.TokenUsage{TotalTokens: defaultTicketTokenLimit}}}}
		got := buildTicketBudgetProjection(d, scope)
		if !got.Paused || !got.CircuitBroken || got.PauseReason == "" {
			t.Fatalf("local trip: %+v", got)
		}
		scope.Runs = nil
		if again := buildTicketBudgetProjection(d, scope); again.CircuitBroken || again.TokenLimit != defaultTicketTokenLimit || again.Status != "normal" {
			t.Fatalf("leaked local state: %+v", again)
		}
	}
}
