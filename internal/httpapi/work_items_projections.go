package httpapi

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"agentflow/internal/codereview"
	"agentflow/internal/domain"
	"agentflow/internal/repo"

	"github.com/gin-gonic/gin"
)

// ---------- User-scoped SSE Event Hub + Per-Tenant/Project /api/v1/events ----------

type adeUserSSEEvent struct {
	Type      string `json:"type"`
	ProjectID string `json:"projectId,omitempty"`
	EntityID  string `json:"entityId,omitempty"`
	UserID    int64  `json:"-"`
	Timestamp int64  `json:"ts"`
}

type adeUserEventHub struct {
	mu   sync.RWMutex
	subs map[chan adeUserSSEEvent]func(adeUserSSEEvent) bool
}

var defaultADEUserEventHub = &adeUserEventHub{
	subs: make(map[chan adeUserSSEEvent]func(adeUserSSEEvent) bool),
}

func (h *adeUserEventHub) subscribe(allow func(adeUserSSEEvent) bool) (chan adeUserSSEEvent, func()) {
	ch := make(chan adeUserSSEEvent, 16)
	h.mu.Lock()
	h.subs[ch] = allow
	h.mu.Unlock()
	return ch, func() {
		h.mu.Lock()
		if _, ok := h.subs[ch]; ok {
			delete(h.subs, ch)
			close(ch)
		}
		h.mu.Unlock()
	}
}

func (h *adeUserEventHub) publish(kind, projectID, entityID string, userID int64) {
	if kind == "" {
		return
	}
	ev := adeUserSSEEvent{
		Type:      kind,
		ProjectID: projectID,
		EntityID:  entityID,
		UserID:    userID,
		Timestamp: time.Now().UnixMilli(),
	}
	h.mu.RLock()
	for ch, allow := range h.subs {
		if allow != nil && !allow(ev) {
			continue
		}
		select {
		case ch <- ev:
		default:
		}
	}
	h.mu.RUnlock()
}

// GET /api/v1/events — Unified SSE stream strictly filtered by tenant/project visibility
// (or matching UserID for user-scoped taste events) when authRequired() is enabled.
func (h *workItemsHandlers) events(c *gin.Context) {
	var userID int64
	isAdmin := !authRequired()
	if authRequired() {
		u, ok := h.requestUser(c.Request, true)
		if !ok || u == nil || u.ID <= 0 {
			c.JSON(http.StatusUnauthorized, gin.H{"error": "authentication required"})
			return
		}
		userID = u.ID
		isAdmin = h.isPlatformAdmin(c.Request)
	}
	activeTID := ""
	if !isAdmin && authRequired() {
		activeTID = h.currentActiveTenant(c.Request)
	}
	allowProject := func(ev webuddySSEEvent) bool {
		if isAdmin {
			return true
		}
		if ev.ProjectID == "" {
			return false
		}
		if defaultTenantStore.projectTenant(ev.ProjectID) != activeTID {
			return false
		}
		return h.projectMemberReads(ev.ProjectID, userID)
	}
	allowUser := func(ev adeUserSSEEvent) bool {
		if isAdmin {
			return true
		}
		if ev.ProjectID != "" {
			if defaultTenantStore.projectTenant(ev.ProjectID) != activeTID {
				return false
			}
			return h.projectMemberReads(ev.ProjectID, userID)
		}
		return ev.UserID > 0 && ev.UserID == userID
	}

	w := c.Writer
	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache, no-transform")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	flusher, canFlush := w.(http.Flusher)
	_, _ = fmt.Fprintf(w, "event: connected\ndata: {\"ok\":true}\n\n")
	if canFlush {
		flusher.Flush()
	}

	chProj, unsubProj := defaultEventHub.subscribe(allowProject)
	defer unsubProj()
	chUser, unsubUser := defaultADEUserEventHub.subscribe(allowUser)
	defer unsubUser()

	ctx := c.Request.Context()
	ticker := time.NewTicker(25 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			_, _ = fmt.Fprintf(w, ": ping\n\n")
			if canFlush {
				flusher.Flush()
			}
		case ev, ok := <-chProj:
			if !ok {
				return
			}
			raw, err := json.Marshal(ev)
			if err != nil {
				continue
			}
			_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev.Type, raw)
			if canFlush {
				flusher.Flush()
			}
		case ev, ok := <-chUser:
			if !ok {
				return
			}
			raw, err := json.Marshal(ev)
			if err != nil {
				continue
			}
			_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev.Type, raw)
			if canFlush {
				flusher.Flush()
			}
		}
	}
}

// ---------- WorkItem ROI Ledger + Retained Insights Ticket Budget/ROI Helpers ----------

const defaultTicketTokenLimit int64 = 100000

type ticketBudgetProjection struct {
	OK                  bool     `json:"ok"`
	TicketID            string   `json:"ticketId"`
	SpaceID             string   `json:"spaceId,omitempty"`
	ProjectID           string   `json:"projectId"`
	RunID               string   `json:"runId,omitempty"`
	TokensUsed          int64    `json:"tokensUsed"`
	TokenLimit          int64    `json:"tokenLimit"`
	WarningThresholdPct int      `json:"warningThresholdPct"`
	UsagePct            float64  `json:"usagePct"`
	CostUSD             float64  `json:"costUsd"`
	CostCNY             float64  `json:"costCny"`
	Status              string   `json:"status"`
	CircuitBroken       bool     `json:"circuitBroken"`
	Paused              bool     `json:"paused"`
	PauseReason         string   `json:"pauseReason,omitempty"`
	Actions             []string `json:"actions"`
}

type ticketROILedger struct {
	OK                        bool      `json:"ok"`
	TicketID                  string    `json:"ticketId"`
	IssueNumber               int       `json:"issueNumber,omitempty"`
	Title                     string    `json:"title"`
	ProjectID                 string    `json:"projectId"`
	TokensUsed                int64     `json:"tokensUsed"`
	CostUSD                   float64   `json:"costUsd"`
	CostCNY                   float64   `json:"costCny"`
	ExecutionMinutes          float64   `json:"executionMinutes"`
	EstimatedManualHoursSaved float64   `json:"estimatedManualHoursSaved"`
	BlockingDefectsCaught     int       `json:"blockingDefectsCaught"`
	BlindSpotsAcknowledged    int       `json:"blindSpotsAcknowledged"`
	NewGuardrailsPinned       int       `json:"newGuardrailsPinned"`
	AutoTestPassed            int       `json:"autoTestPassed"`
	AutoTestHealed            int       `json:"autoTestHealed"`
	DeliveryMode              string    `json:"deliveryMode"`
	DeliveredPR               string    `json:"deliveredPr,omitempty"`
	ROIMultiple               float64   `json:"roiMultiple"`
	GeneratedAt               time.Time `json:"generatedAt"`
}

type resolvedTicketScope struct {
	TicketID  string
	SpaceID   string
	ProjectID string
	Issue     *domain.Issue
	WorkItem  *domain.WorkItem
	Runs      []domain.Run
	LatestRun *domain.Run
}

func resolveTicketScope(d *deps, id string) (resolvedTicketScope, bool) {
	id = strings.TrimSpace(id)
	if id == "" || d == nil || d.repo == nil {
		return resolvedTicketScope{}, false
	}
	var out resolvedTicketScope
	seenRun := map[string]bool{}
	addRun := func(r domain.Run) {
		if r.ID == "" || seenRun[r.ID] {
			return
		}
		seenRun[r.ID] = true
		out.Runs = append(out.Runs, r)
		if out.LatestRun == nil || r.UpdatedAt.After(out.LatestRun.UpdatedAt) {
			cp := r
			out.LatestRun = &cp
		}
	}

	if wi, ok, _ := d.repo.GetWorkItem(id); ok {
		out.TicketID = wi.ID
		out.ProjectID = wi.ProjectID
		out.WorkItem = &wi
		if wi.ActiveRunID != "" {
			if run, rok := d.repo.RunView(wi.ActiveRunID); rok {
				addRun(run)
			} else if run, rok := d.repo.RunState(wi.ActiveRunID); rok {
				addRun(run)
			}
		}
	} else if iss, ok := d.repo.Issue(id); ok {
		out.TicketID = iss.ID
		out.ProjectID = iss.ProjectID
		out.Issue = &iss
	} else if run, ok := d.repo.RunView(id); ok {
		addRun(run)
		out.ProjectID = firstNonEmpty(run.ExecutionContext.ProjectID, run.WorkflowSnapshot.ProjectID)
		out.TicketID = firstNonEmpty(run.ExecutionContext.WorkItemID, run.ExecutionContext.IssueID, run.ID)
		if run.ExecutionContext.WorkItemID != "" {
			if wi, wok, _ := d.repo.GetWorkItem(run.ExecutionContext.WorkItemID); wok {
				out.WorkItem = &wi
			}
		}
		if run.ExecutionContext.IssueID != "" {
			if iss, iok := d.repo.Issue(run.ExecutionContext.IssueID); iok {
				out.Issue = &iss
			}
		}
	} else {
		return resolvedTicketScope{}, false
	}

	for _, r := range d.repo.Runs() {
		match := (out.WorkItem != nil && r.ExecutionContext.WorkItemID == out.WorkItem.ID) ||
			(out.Issue != nil && r.ExecutionContext.IssueID == out.Issue.ID)
		if match {
			if view, ok := d.repo.RunView(r.ID); ok {
				addRun(view)
			} else {
				addRun(r)
			}
		}
	}
	return out, true
}

func sumRunUsage(run domain.Run) (tokens int64, costUSD float64, seconds float64) {
	tokens = run.Usage.TotalTokens
	costUSD = run.Usage.CostUSD
	var nodeTokens int64
	var nodeCost float64
	for _, nr := range run.Nodes {
		if nr == nil {
			continue
		}
		nodeTokens += nr.Usage.TotalTokens
		nodeCost += nr.Usage.CostUSD
		if !nr.StartedAt.IsZero() {
			end := nr.FinishedAt
			if end.IsZero() {
				end = time.Now().UTC()
			}
			if dur := end.Sub(nr.StartedAt); dur > 0 {
				seconds += dur.Seconds()
			}
		}
	}
	if tokens == 0 {
		tokens = nodeTokens
	}
	if costUSD == 0 {
		costUSD = nodeCost
	}
	return tokens, costUSD, seconds
}

func buildTicketBudgetProjection(d *deps, scope resolvedTicketScope) ticketBudgetProjection {
	cfg := repo.WorkItemTicketBudget{TicketID: scope.TicketID, TokenLimit: defaultTicketTokenLimit}
	var budgets *repo.WorkItemBudgetsRepo
	if d != nil && d.repo != nil && d.repo.WorkItemBudgets != nil {
		budgets = d.repo.WorkItemBudgets
		stored, err := budgets.Get(scope.TicketID, defaultTicketTokenLimit)
		if err != nil {
			log.Printf("ticket budget read failed: %v", err)
		} else {
			cfg = stored
		}
	}
	var tokensUsed int64
	var costUSD float64
	paused := false
	for _, r := range scope.Runs {
		t, c, _ := sumRunUsage(r)
		tokensUsed += t
		costUSD += c
		if r.PauseRequested || r.Status == "paused" || r.Status == "waiting" {
			paused = true
		}
	}
	if tokensUsed >= cfg.TokenLimit && !cfg.CircuitBroken {
		var toPause []string
		for _, r := range scope.Runs {
			if (r.Status == "running" || r.Status == "queued") && !r.PauseRequested && strings.TrimSpace(r.ID) != "" {
				toPause = append(toPause, r.ID)
			}
		}
		trip := func(c *repo.WorkItemTicketBudget) {
			// Recheck under the row lock in case another request already tripped or raised the limit.
			if c.CircuitBroken || tokensUsed < c.TokenLimit {
				return
			}
			c.CircuitBroken = true
			c.PendingPauseRunIDs = toPause
			c.PauseReason = fmt.Sprintf("单工单 Token 消耗已达到熔断上限（%d / %d）并自动暂停", tokensUsed, c.TokenLimit)
		}
		if budgets == nil {
			trip(&cfg)
		} else if updated, err := budgets.Update(scope.TicketID, defaultTicketTokenLimit, trip); err != nil {
			log.Printf("ticket budget update failed: %v", err)
			trip(&cfg)
		} else {
			cfg = updated
		}
	}
	if len(cfg.PendingPauseRunIDs) > 0 && d != nil && d.engine != nil {
		const ticketBudgetPauseClaimTTL = 30 * time.Second
		var claimed []string
		if budgets == nil {
			claimed = append([]string(nil), cfg.PendingPauseRunIDs...)
		} else {
			now := time.Now().UTC()
			if updated, err := budgets.Update(scope.TicketID, defaultTicketTokenLimit, func(c *repo.WorkItemTicketBudget) {
				claimed = nil
				if len(c.PendingPauseRunIDs) == 0 {
					c.PauseClaimUntil = nil
					return
				}
				if c.PauseClaimUntil != nil && c.PauseClaimUntil.After(now) {
					return
				}
				until := now.Add(ticketBudgetPauseClaimTTL)
				c.PauseClaimUntil = &until
				claimed = append([]string(nil), c.PendingPauseRunIDs...)
			}); err != nil {
				log.Printf("ticket budget pending-pause claim failed: %v", err)
			} else {
				cfg = updated
			}
		}
		if len(claimed) > 0 {
			resolved := make(map[string]struct{}, len(claimed))
			for _, rid := range claimed {
				if err := d.engine.Pause(rid); err == nil {
					paused = true
					resolved[rid] = struct{}{}
					continue
				} else if d.repo != nil {
					if cur, ok := d.repo.RunState(rid); ok {
						// Never mark a still-running run resolved when Engine.Pause returned an error:
						// PauseRequested may have been written before runner cancellation/interrupt failed.
						if cur.Status != "running" && cur.Status != "queued" {
							if cur.PauseRequested || cur.Status == "paused" || cur.Status == "waiting" {
								paused = true
							}
							resolved[rid] = struct{}{}
							continue
						}
						if cur.Status == "queued" && cur.PauseRequested {
							paused = true
							resolved[rid] = struct{}{}
							continue
						}
					}
					log.Printf("ticket budget pause failed for run %s: %v", rid, err)
				}
			}
			filterRemaining := func(ids []string) []string {
				var remaining []string
				for _, id := range ids {
					if _, done := resolved[id]; !done {
						remaining = append(remaining, id)
					}
				}
				return remaining
			}
			cfg.PendingPauseRunIDs = filterRemaining(cfg.PendingPauseRunIDs)
			cfg.PauseClaimUntil = nil
			if budgets != nil {
				if updated, err := budgets.Update(scope.TicketID, defaultTicketTokenLimit, func(c *repo.WorkItemTicketBudget) {
					c.PendingPauseRunIDs = filterRemaining(c.PendingPauseRunIDs)
					c.PauseClaimUntil = nil
				}); err != nil {
					log.Printf("ticket budget pending-pause update failed: %v", err)
				} else {
					cfg = updated
				}
			}
		}
	}
	usagePct := 0.0
	if cfg.TokenLimit > 0 {
		usagePct = math.Round((float64(tokensUsed)/float64(cfg.TokenLimit))*1000) / 10
	}
	status := "normal"
	if cfg.CircuitBroken || tokensUsed >= cfg.TokenLimit {
		status = "tripped"
	} else if usagePct >= 80.0 {
		status = "warning"
	}
	runID := ""
	if scope.LatestRun != nil {
		runID = scope.LatestRun.ID
	}
	return ticketBudgetProjection{
		OK:                  true,
		TicketID:            scope.TicketID,
		SpaceID:             scope.SpaceID,
		ProjectID:           scope.ProjectID,
		RunID:               runID,
		TokensUsed:          tokensUsed,
		TokenLimit:          cfg.TokenLimit,
		WarningThresholdPct: 80,
		UsagePct:            usagePct,
		CostUSD:             math.Round(costUSD*10000) / 10000,
		CostCNY:             math.Round(costUSD*domain.AnalyticsUSDToCNY*100) / 100,
		Status:              status,
		CircuitBroken:       cfg.CircuitBroken || tokensUsed >= cfg.TokenLimit,
		Paused:              paused,
		PauseReason:         cfg.PauseReason,
		Actions:             []string{"increase_budget", "eject_cursor"},
	}
}

func ticketVerificationCounts(projectID string, reviewIDs, commits map[string]bool) (autoTestPassed, autoTestHealed, newGuardrailsPinned int) {
	if projectID == "" || (len(reviewIDs) == 0 && len(commits) == 0) {
		return 0, 0, 0
	}
	tid := defaultTenantStore.projectTenant(projectID)
	evidence := map[string]bool{}
	for id := range reviewIDs {
		evidence["review:"+id] = true
	}
	seen := map[string]bool{}
	for _, run := range defaultAutoTestStore.reviewVerificationSnapshot(projectID).runs {
		if run.TenantID != "" && run.TenantID != tid {
			continue
		}
		if !reviewIDs[strings.TrimSpace(run.ReviewID)] && !commits[strings.TrimSpace(run.CommitSHA)] {
			continue
		}
		id := strings.TrimSpace(run.ID)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		evidence["run:"+id] = true
		if run.CaseID != "" {
			evidence["case:"+run.CaseID] = true
		}
		if run.Status == "passed" || run.Status == "healed" {
			autoTestPassed++
		}
		if run.Status == "healed" {
			autoTestHealed++
		}
	}
	for _, it := range defaultSharedKBStore.list(tid, "", "experience") {
		if it.SourceProjectID != projectID {
			continue
		}
		linked := commits[strings.TrimSpace(it.Commit)]
		for _, ref := range it.EvidenceRefs {
			linked = linked || evidence[strings.TrimSpace(ref)]
		}
		if linked && (slices.Contains(it.Tags, "pinned-baseline") || slices.Contains(it.Tags, "永久业务底线")) {
			newGuardrailsPinned++
		}
	}
	return autoTestPassed, autoTestHealed, newGuardrailsPinned
}

func buildTicketROILedger(d *deps, scope resolvedTicketScope) ticketROILedger {
	if scope.WorkItem != nil && d != nil && d.repo != nil {
		cands, _ := d.repo.ListCandidates(scope.WorkItem.ID)
		h := &workItemsHandlers{deps: d}
		wiROI := h.buildWorkItemROI(*scope.WorkItem, cands)
		return ticketROILedger{
			OK:                        true,
			TicketID:                  wiROI.WorkItemID,
			Title:                     wiROI.Title,
			ProjectID:                 wiROI.ProjectID,
			TokensUsed:                wiROI.TokensUsed,
			CostUSD:                   wiROI.CostUSD,
			CostCNY:                   wiROI.CostCNY,
			ExecutionMinutes:          wiROI.ExecutionMinutes,
			EstimatedManualHoursSaved: wiROI.EstimatedManualHoursSaved,
			BlockingDefectsCaught:     wiROI.BlockingDefectsCaught,
			BlindSpotsAcknowledged:    wiROI.BlindSpotsAcknowledged,
			NewGuardrailsPinned:       wiROI.NewGuardrailsPinned,
			AutoTestPassed:            wiROI.AutoTestPassed,
			AutoTestHealed:            wiROI.AutoTestHealed,
			DeliveryMode:              wiROI.DeliveryMode,
			DeliveredPR:               wiROI.DeliveredPR,
			ROIMultiple:               wiROI.ROIMultiple,
			GeneratedAt:               wiROI.GeneratedAt,
		}
	}
	var tokensUsed int64
	var costUSD, totalSeconds float64
	for _, r := range scope.Runs {
		t, c, s := sumRunUsage(r)
		tokensUsed += t
		costUSD += c
		totalSeconds += s
	}
	reviewIDs := map[string]bool{}
	commits := map[string]bool{}
	addCommit := func(ref string) {
		if ref = strings.TrimSpace(ref); ref != "" {
			commits[ref] = true
		}
	}
	issueID := scope.TicketID
	title := scope.TicketID
	issueNumber := 0
	deliveredPR := ""
	if scope.Issue != nil {
		issueID = scope.Issue.ID
		if scope.Issue.RepositoryBranches == nil {
			addCommit(scope.Issue.BaseBranch)
		}
		for _, branch := range scope.Issue.RepositoryBranches {
			addCommit(branch)
		}
		title = scope.Issue.Title
		issueNumber = scope.Issue.Number
		deliveredPR = strings.TrimSpace(scope.Issue.DeliveryMRURL)
	}
	blockingCaught := 0
	blindSpotsAcked := 0
	deliveryMode := "patch_only"
	if d != nil && d.repo != nil && scope.ProjectID != "" {
		reviews := d.repo.CodeReviewsForIssue(scope.ProjectID, issueID)
		for _, rev := range reviews {
			if rev.IssueID != issueID {
				continue
			}
			if id := strings.TrimSpace(rev.ID); id != "" {
				reviewIDs[id] = true
			}
			addCommit(rev.HeadCommit)
			blockingCaught += len(rev.Blocking)
			for _, bs := range rev.BlindSpots {
				if bs.Status == "acknowledged" {
					blindSpotsAcked++
				}
			}
			if deliveredPR == "" && strings.TrimSpace(rev.DeliveredPR) != "" {
				deliveredPR = strings.TrimSpace(rev.DeliveredPR)
			}
			if strings.Contains(deliveredPR, "http") || strings.Contains(deliveredPR, "#") {
				deliveryMode = "remote_pr"
			}
		}
	}
	autoTestPassed, autoTestHealed, newGuardrailsPinned := ticketVerificationCounts(scope.ProjectID, reviewIDs, commits)
	execMinutes := math.Round((totalSeconds/60.0)*10) / 10
	costCNY := math.Round(costUSD*domain.AnalyticsUSDToCNY*100) / 100
	manualHoursSaved := 0.0
	if len(scope.Runs) > 0 || blockingCaught > 0 || autoTestPassed > 0 || deliveredPR != "" {
		manualHoursSaved = 2.0 + float64(blockingCaught)*0.5 + float64(blindSpotsAcked)*0.5 + float64(autoTestPassed)*0.5
	}
	roiMultiple := 0.0
	if manualHoursSaved > 0 && costCNY > 0 {
		roiMultiple = math.Round((manualHoursSaved*300.0/costCNY)*10) / 10
	}
	return ticketROILedger{
		OK:                        true,
		TicketID:                  scope.TicketID,
		IssueNumber:               issueNumber,
		Title:                     title,
		ProjectID:                 scope.ProjectID,
		TokensUsed:                tokensUsed,
		CostUSD:                   math.Round(costUSD*10000) / 10000,
		CostCNY:                   costCNY,
		ExecutionMinutes:          execMinutes,
		EstimatedManualHoursSaved: math.Round(manualHoursSaved*10) / 10,
		BlockingDefectsCaught:     blockingCaught,
		BlindSpotsAcknowledged:    blindSpotsAcked,
		NewGuardrailsPinned:       newGuardrailsPinned,
		AutoTestPassed:            autoTestPassed,
		AutoTestHealed:            autoTestHealed,
		DeliveryMode:              deliveryMode,
		DeliveredPR:               deliveredPR,
		ROIMultiple:               roiMultiple,
		GeneratedAt:               time.Now().UTC(),
	}
}

func (h *workItemsHandlers) buildWorkItemROI(wi domain.WorkItem, cands []domain.Candidate) domain.WorkItemROI {
	runIDs := map[string]bool{}
	if wi.ActiveRunID != "" {
		runIDs[wi.ActiveRunID] = true
	}
	for _, c := range cands {
		if c.RunID != "" {
			runIDs[c.RunID] = true
		}
	}
	var runs []domain.Run
	seenRun := map[string]bool{}
	if h.repo != nil {
		for _, r := range h.repo.Runs() {
			if r.ExecutionContext.WorkItemID == wi.ID || runIDs[r.ID] {
				if !seenRun[r.ID] {
					seenRun[r.ID] = true
					if view, ok := h.repo.RunView(r.ID); ok {
						runs = append(runs, view)
					} else {
						runs = append(runs, r)
					}
				}
			}
		}
	}
	var tokensUsed int64
	var costUSD, totalSeconds float64
	for _, r := range runs {
		t, c, s := sumRunUsage(r)
		tokensUsed += t
		costUSD += c
		totalSeconds += s
	}

	var blockingCaught, blindSpotsAcked, autoTestPassed, autoTestHealed, newGuardrailsPinned int
	var deliveredPR string
	deliveryMode := "patch_only"
	reviewIDs := map[string]bool{}
	commits := map[string]bool{}
	for _, c := range cands {
		if c.CommitSHA != "" {
			commits[c.CommitSHA] = true
		}
	}

	if h.repo != nil {
		evs, _ := h.repo.ListCandidateEvidences(wi.ID, "")
		for _, ev := range evs {
			if ev.CodeReview != nil {
				if ev.CodeReview.ID != "" {
					reviewIDs[ev.CodeReview.ID] = true
				}
				blockingCaught += len(ev.CodeReview.Blocking)
				if deliveredPR == "" && strings.TrimSpace(ev.CodeReview.DeliveredPR) != "" {
					deliveredPR = strings.TrimSpace(ev.CodeReview.DeliveredPR)
				}
			}
			for _, bs := range ev.BlindSpots {
				if bs.Status == "acknowledged" {
					blindSpotsAcked++
				}
			}
			if ev.Kind == "autotest" {
				if ev.Status == "passed" || ev.Status == "healed" {
					autoTestPassed++
				}
				if ev.Status == "healed" {
					autoTestHealed++
				}
			}
			if ev.Kind == "trace_replay" {
				for _, row := range ev.TraceReplayRows {
					if row.Pinned {
						newGuardrailsPinned++
					}
				}
			}
		}
	}
	atP, atH, kbPinned := ticketVerificationCounts(wi.ProjectID, reviewIDs, commits)
	autoTestPassed += atP
	autoTestHealed += atH
	newGuardrailsPinned += kbPinned

	if strings.Contains(deliveredPR, "http") || strings.Contains(deliveredPR, "#") {
		deliveryMode = "remote_pr"
	}
	execMinutes := math.Round((totalSeconds/60.0)*10) / 10
	costCNY := math.Round(costUSD*domain.AnalyticsUSDToCNY*100) / 100
	manualHoursSaved := 0.0
	if len(runs) > 0 || len(cands) > 0 || blockingCaught > 0 || autoTestPassed > 0 || deliveredPR != "" {
		manualHoursSaved = 2.0 + float64(blockingCaught)*0.5 + float64(blindSpotsAcked)*0.5 + float64(autoTestPassed)*0.5
	}
	roiMultiple := 0.0
	if manualHoursSaved > 0 && costCNY > 0 {
		roiMultiple = math.Round((manualHoursSaved*300.0/costCNY)*10) / 10
	}
	return domain.WorkItemROI{
		OK:                        true,
		WorkItemID:                wi.ID,
		Key:                       wi.Key,
		Title:                     wi.Title,
		ProjectID:                 wi.ProjectID,
		TokensUsed:                tokensUsed,
		CostUSD:                   math.Round(costUSD*10000) / 10000,
		CostCNY:                   costCNY,
		ExecutionMinutes:          execMinutes,
		EstimatedManualHoursSaved: math.Round(manualHoursSaved*10) / 10,
		BlockingDefectsCaught:     blockingCaught,
		BlindSpotsAcknowledged:    blindSpotsAcked,
		NewGuardrailsPinned:       newGuardrailsPinned,
		AutoTestPassed:            autoTestPassed,
		AutoTestHealed:            autoTestHealed,
		DeliveryMode:              deliveryMode,
		DeliveredPR:               deliveredPR,
		ROIMultiple:               roiMultiple,
		GeneratedAt:               time.Now().UTC(),
	}
}

// GET /api/v1/work-items/:id/roi
func (h *workItemsHandlers) roi(c *gin.Context) {
	wi, ok := h.loadWorkItemForRead(c)
	if !ok {
		return
	}
	cands, _ := h.repo.ListCandidates(wi.ID)
	c.JSON(http.StatusOK, h.buildWorkItemROI(wi, cands))
}

// ---------- TMH Impact & .webuddy/ade.yaml high_risk_paths ----------

// GET /api/v1/work-items/:id/candidates/:candId/tmh-impact
func (h *workItemsHandlers) tmhImpact(c *gin.Context) {
	wi, ok := h.loadWorkItemForRead(c)
	if !ok {
		return
	}
	candID := strings.TrimSpace(c.Param("candId"))
	cand, found, err := h.repo.GetCandidate(wi.ID, candID)
	if err != nil || !found {
		c.JSON(http.StatusNotFound, gin.H{"error": "candidate not found"})
		return
	}

	var repoPath string
	repoID := nonEmptyStr(cand.RepositoryID, wi.RepositoryID)
	if repoID != "" && h.repo != nil {
		if rp, rok := h.repo.Repository(repoID); rok {
			repoPath = strings.TrimSpace(rp.LocalPath)
		}
	}

	var diffText strings.Builder
	if repoPath != "" && cand.CommitSHA != "" && !strings.HasPrefix(strings.TrimSpace(cand.CommitSHA), "-") {
		base := nonEmptyStr(strings.TrimSpace(cand.BaselineCommitSHA), nonEmptyStr(strings.TrimSpace(cand.BaseBranch), "HEAD~1"))
		if !strings.HasPrefix(base, "-") {
			if out, err := exec.Command("git", "-C", repoPath, "diff", base+".."+cand.CommitSHA, "--").Output(); err == nil {
				diffText.Write(out)
			}
		}
	}
	if diffText.Len() == 0 {
		for _, cf := range cand.ChangedFiles {
			diffText.WriteString("diff --git a/" + cf + " b/" + cf + "\n+++ b/" + cf + "\n")
		}
	}

	ctx, cancel := context.WithTimeout(c.Request.Context(), 25*time.Second)
	defer cancel()
	report := codereview.BuildTMHCodeMapWithADE(ctx, h.codeKB, repoPath, diffText.String(), cand.ChangedFiles)
	codeMap := report.CodeMap
	if codeMap == nil {
		codeMap = &domain.CodeReviewCodeMap{
			Stats: domain.CodeReviewImpactStats{ChangedFiles: len(cand.ChangedFiles)},
		}
	}
	highRiskHits := report.HighRiskHits
	blindSpots := report.BlindSpots

	// Preserve existing ack status if already persisted
	if existing, exists, _ := h.repo.GetCandidateEvidenceByKind(wi.ID, cand.ID, "tmh_impact"); exists {
		ackMap := map[string]domain.BlindSpotItem{}
		for _, oldBS := range existing.BlindSpots {
			if oldBS.Status == "acknowledged" {
				ackMap[oldBS.ID] = oldBS
			}
		}
		for i := range blindSpots {
			if acked, ok := ackMap[blindSpots[i].ID]; ok {
				blindSpots[i] = acked
			}
		}
	}

	summary := fmt.Sprintf("变更文件 %d 个，命中高风险路径 %d 个", len(cand.ChangedFiles), len(highRiskHits))
	if report.ContractError != "" {
		summary += fmt.Sprintf("（.webuddy/ade.yaml 校验异常: %s）", report.ContractError)
	}
	ev, _ := h.repo.UpsertCandidateEvidence(domain.CandidateEvidence{
		WorkItemID:   wi.ID,
		CandidateID:  cand.ID,
		TreeSHA:      cand.TreeSHA,
		Kind:         "tmh_impact",
		Status:       "completed",
		Summary:      summary,
		CodeMap:      codeMap,
		HighRiskHits: highRiskHits,
		BlindSpots:   blindSpots,
	})
	c.JSON(http.StatusOK, gin.H{
		"ok":                 true,
		"candidateId":        cand.ID,
		"treeSha":            cand.TreeSHA,
		"codeMap":            codeMap,
		"riskTier":           report.RiskTier,
		"codeReviewRiskTier": report.CodeReviewRiskTier,
		"highRiskHits":       highRiskHits,
		"matchedRules":       report.MatchedRules,
		"blindSpots":         blindSpots,
		"contractFound":      report.ContractFound,
		"contractError":      report.ContractError,
		"evidence":           ev,
	})
}

// ---------- AutoTest & Trace-Replay ----------

// POST /api/v1/work-items/:id/candidates/:candId/autotest/run
func (h *workItemsHandlers) runCandidateAutoTest(c *gin.Context) {
	wi, ok := h.loadWorkItemForWrite(c)
	if !ok {
		return
	}
	candID := strings.TrimSpace(c.Param("candId"))
	cand, found, err := h.repo.GetCandidate(wi.ID, candID)
	if err != nil || !found {
		c.JSON(http.StatusNotFound, gin.H{"error": "candidate not found"})
		return
	}
	var in struct {
		Suite   string   `json:"suite"`
		Status  string   `json:"status"` // passed | healed | failed
		Summary string   `json:"summary"`
		RunIDs  []string `json:"runIds"`
	}
	if c.Request.ContentLength > 0 {
		if !decodeLimit(c, &in, 128<<10) {
			return
		}
	}
	status := nonEmptyStr(strings.ToLower(strings.TrimSpace(in.Status)), "passed")
	if status != "passed" && status != "healed" && status != "failed" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "status must be passed | healed | failed"})
		return
	}
	runIDs := in.RunIDs
	if len(runIDs) == 0 {
		runIDs = []string{newADEID("atr_")}
	}
	ev, err := h.repo.UpsertCandidateEvidence(domain.CandidateEvidence{
		WorkItemID:     wi.ID,
		CandidateID:    cand.ID,
		TreeSHA:        cand.TreeSHA,
		Kind:           "autotest",
		Status:         status,
		Summary:        nonEmptyStr(in.Summary, fmt.Sprintf("AutoTest (%s) 完成：%s", nonEmptyStr(in.Suite, "smoke"), status)),
		AutoTestRunIDs: runIDs,
	})
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	verStatus := domain.VerificationPassed
	if status == "failed" {
		verStatus = domain.VerificationFailed
	}
	updatedCand, _ := h.repo.UpdateCandidateVerification(wi.ID, cand.ID, verStatus, ev.Summary)
	defaultEventHub.publish("candidate_changed", wi.ProjectID, cand.ID)
	c.JSON(http.StatusOK, gin.H{
		"ok":        true,
		"evidence":  ev,
		"candidate": updatedCand,
	})
}

func buildDefaultTraceReplayRows(wi domain.WorkItem, cand domain.Candidate, cr *domain.CodeReviewRecord) []domain.TraceReplayRow {
	rows := []domain.TraceReplayRow{
		{
			ID:         "tr-tree-" + adeShortSHA(cand.TreeSHA),
			TicketNo:   nonEmptyStr(wi.Key, wi.ID),
			Scene:      "候选版本不可变锚点核对",
			BeforeText: nonEmptyStr(cand.BaselineCommitSHA, "基线提交"),
			AfterText:  fmt.Sprintf("%s (TreeSHA %s, 变更 %d 个文件)", cand.VersionLabel, adeShortSHA(cand.TreeSHA), len(cand.ChangedFiles)),
			Changed:    len(cand.ChangedFiles) > 0,
			Summary:    cand.EvidenceSummary,
		},
	}
	if cr != nil {
		for idx, b := range cr.Blocking {
			rows = append(rows, domain.TraceReplayRow{
				ID:         fmt.Sprintf("tr-blk-%d", idx),
				TicketNo:   fmt.Sprintf("CRIT-%d", 101+idx),
				Scene:      fmt.Sprintf("高风险边界校验 #%d", idx+1),
				BeforeText: "沿用历史规则执行",
				AfterText:  b,
				Changed:    true,
			})
		}
	}
	return rows
}

// GET /api/v1/work-items/:id/candidates/:candId/trace-replay
func (h *workItemsHandlers) traceReplay(c *gin.Context) {
	wi, ok := h.loadWorkItemForRead(c)
	if !ok {
		return
	}
	candID := strings.TrimSpace(c.Param("candId"))
	cand, found, err := h.repo.GetCandidate(wi.ID, candID)
	if err != nil || !found {
		c.JSON(http.StatusNotFound, gin.H{"error": "candidate not found"})
		return
	}
	ev, exists, _ := h.repo.GetCandidateEvidenceByKind(wi.ID, cand.ID, "trace_replay")
	var rows []domain.TraceReplayRow
	if exists && len(ev.TraceReplayRows) > 0 {
		rows = ev.TraceReplayRows
	} else {
		var cr *domain.CodeReviewRecord
		if crEv, ok, _ := h.repo.GetCandidateEvidenceByKind(wi.ID, cand.ID, "codereview"); ok {
			cr = crEv.CodeReview
		}
		rows = buildDefaultTraceReplayRows(wi, cand, cr)
	}
	c.JSON(http.StatusOK, gin.H{
		"ok":          true,
		"candidateId": cand.ID,
		"treeSha":     cand.TreeSHA,
		"rows":        rows,
	})
}

// POST /api/v1/work-items/:id/candidates/:candId/trace-replay/pin
func (h *workItemsHandlers) pinTraceReplayGuardrail(c *gin.Context) {
	wi, ok := h.loadWorkItemForWrite(c)
	if !ok {
		return
	}
	candID := strings.TrimSpace(c.Param("candId"))
	cand, found, err := h.repo.GetCandidate(wi.ID, candID)
	if err != nil || !found {
		c.JSON(http.StatusNotFound, gin.H{"error": "candidate not found"})
		return
	}
	var in struct {
		RowID      string `json:"rowId"`
		Title      string `json:"title"`
		BeforeText string `json:"beforeText"`
		AfterText  string `json:"afterText"`
	}
	if !decodeLimit(c, &in, 128<<10) {
		return
	}
	title := nonEmptyStr(in.Title, "业务回归基线："+wi.Title)
	tid := defaultTenantStore.projectTenant(wi.ProjectID)
	_, _, actorName := h.actorUser(c)
	item, err := defaultSharedKBStore.upsert(SharedKnowledgeItem{
		TenantID:        tid,
		Title:           title,
		Summary:         nonEmptyStr(in.AfterText, title),
		Content:         fmt.Sprintf("场景：%s\n改前：%s\n改后：%s", title, in.BeforeText, in.AfterText),
		SourceType:      "experience",
		SourceProjectID: wi.ProjectID,
		Commit:          cand.CommitSHA,
		EvidenceRefs:    []string{"candidate:" + cand.ID, "tree:" + cand.TreeSHA},
		Tags:            []string{"pinned-baseline", "永久业务底线"},
		Author:          actorName,
		Scope:           "project",
		ApprovalStatus:  "approved",
		VerifiedByHuman: true,
		Mandatory:       true,
	})
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	ev, exists, _ := h.repo.GetCandidateEvidenceByKind(wi.ID, cand.ID, "trace_replay")
	var rows []domain.TraceReplayRow
	if exists {
		rows = ev.TraceReplayRows
	} else {
		rows = buildDefaultTraceReplayRows(wi, cand, nil)
	}
	pinnedFound := false
	for i := range rows {
		if rows[i].ID == in.RowID {
			rows[i].Pinned = true
			pinnedFound = true
		}
	}
	if !pinnedFound {
		rows = append(rows, domain.TraceReplayRow{
			ID:         nonEmptyStr(in.RowID, newADEID("tr_")),
			TicketNo:   nonEmptyStr(wi.Key, wi.ID),
			Scene:      title,
			BeforeText: in.BeforeText,
			AfterText:  in.AfterText,
			Changed:    true,
			Pinned:     true,
		})
	}
	_, _ = h.repo.UpsertCandidateEvidence(domain.CandidateEvidence{
		WorkItemID:      wi.ID,
		CandidateID:     cand.ID,
		TreeSHA:         cand.TreeSHA,
		Kind:            "trace_replay",
		Status:          "pinned",
		TraceReplayRows: rows,
	})
	defaultEventHub.publish("kb_changed", wi.ProjectID, item.ID)
	c.JSON(http.StatusOK, gin.H{"ok": true, "knowledgeItem": item, "rows": rows})
}

// ---------- Read-Only VS Code Projection & 403 read_only_vscode Guard ----------

// readOnlyVSCodeGuard enforces fail-closed 403 read_only_vscode for any write or terminal
// invocation carrying readonly=1 / treeSha / X-Webuddy-Readonly or targeting /api/v1/work-items/:id/vscode/*.
func readOnlyVSCodeGuard() gin.HandlerFunc {
	return func(c *gin.Context) {
		path := c.FullPath()
		rawPath := c.Request.URL.Path
		isVSCodeRoute := strings.Contains(path, "/vscode") || strings.Contains(rawPath, "/vscode")
		isWriteMethod := c.Request.Method != http.MethodGet && c.Request.Method != http.MethodHead && c.Request.Method != http.MethodOptions
		hasReadOnlyMarker := c.Query("readonly") == "1" ||
			strings.EqualFold(c.Query("readOnly"), "true") ||
			c.GetHeader("X-Webuddy-Readonly") == "1" ||
			strings.TrimSpace(c.Query("treeSha")) != "" ||
			strings.TrimSpace(c.GetHeader("X-Webuddy-Tree-SHA")) != ""

		if isVSCodeRoute && isWriteMethod {
			c.AbortWithStatusJSON(http.StatusForbidden, gin.H{
				"error":   "read_only_vscode",
				"code":    "read_only_vscode",
				"message": "只读 VS Code 冻结快照视图禁止写入或打开终端",
			})
			return
		}
		if hasReadOnlyMarker && isWriteMethod && (strings.Contains(path, "/workspace/") || strings.Contains(rawPath, "/workspace/")) {
			c.AbortWithStatusJSON(http.StatusForbidden, gin.H{
				"error":   "read_only_vscode",
				"code":    "read_only_vscode",
				"message": "只读 VS Code 冻结快照视图禁止写入或打开终端",
			})
			return
		}
		c.Next()
	}
}

func (h *workItemsHandlers) resolveVSCodeTarget(wi domain.WorkItem, candidateID string) (*domain.Candidate, string, string) {
	if strings.TrimSpace(candidateID) == "" {
		candidateID = wi.CurrentCandidateID
	}
	var cand *domain.Candidate
	if candidateID != "" {
		if c, ok, _ := h.repo.GetCandidate(wi.ID, candidateID); ok {
			cand = &c
		}
	} else {
		cands, _ := h.repo.ListCandidates(wi.ID)
		if len(cands) > 0 {
			cp := cands[len(cands)-1]
			cand = &cp
		}
	}
	if cand != nil {
		cand.SnapshotArchivePath = resolveCandidateSnapshotPath(*cand)
	}
	var repoPath string
	repoID := wi.RepositoryID
	if cand != nil && cand.RepositoryID != "" {
		repoID = cand.RepositoryID
	}
	if repoID != "" && h.repo != nil {
		if rp, ok := h.repo.Repository(repoID); ok {
			repoPath = strings.TrimSpace(rp.LocalPath)
		}
	}
	var runRoot string
	if wi.ActiveRunID != "" && h.engine != nil {
		if run, ok := h.repo.RunState(wi.ActiveRunID); ok {
			runRoot, _ = h.engine.LocalRunWorkspace(run)
		}
	}
	return cand, repoPath, runRoot
}

func cleanVSCodeRelPath(raw string) (string, error) {
	p := filepath.ToSlash(strings.TrimSpace(raw))
	p = strings.TrimPrefix(p, "/")
	p = filepath.Clean(p)
	if p == "." {
		return "", nil
	}
	if strings.HasPrefix(p, "../") || p == ".." || strings.Contains(p, "/../") || p == ".git" || strings.HasPrefix(p, ".git/") {
		return "", errors.New("invalid path")
	}
	return p, nil
}

// GET /api/v1/work-items/:id/vscode?candidateId=
func (h *workItemsHandlers) vscodeDescriptor(c *gin.Context) {
	wi, ok := h.loadWorkItemForRead(c)
	if !ok {
		return
	}
	cand, _, _ := h.resolveVSCodeTarget(wi, c.Query("candidateId"))
	var candID, treeSHA, commitSHA string
	if cand != nil {
		candID = cand.ID
		treeSHA = cand.TreeSHA
		commitSHA = cand.CommitSHA
	} else {
		commitSHA = wi.HeadCommitSHA
	}
	q := url.Values{}
	q.Set("workItem", wi.ID)
	if candID != "" {
		q.Set("candidateId", candID)
	}
	if treeSHA != "" {
		q.Set("treeSha", treeSHA)
	}
	q.Set("readonly", "1")
	c.JSON(http.StatusOK, gin.H{
		"readOnly":    true,
		"workItemId":  wi.ID,
		"candidateId": candID,
		"treeSha":     treeSHA,
		"commitSha":   commitSHA,
		"url":         "/vscode.html?" + q.Encode(),
	})
}

type vscodeTreeEntry struct {
	Path string `json:"path"`
	Name string `json:"name"`
	Type string `json:"type"` // file | dir
	Size int64  `json:"size,omitempty"`
}

func listTarGzTree(archivePath string) ([]vscodeTreeEntry, error) {
	f, err := os.Open(archivePath)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	gzr, err := gzip.NewReader(f)
	if err != nil {
		return nil, err
	}
	defer gzr.Close()
	tr := tar.NewReader(gzr)
	var out []vscodeTreeEntry
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
		rel := strings.TrimPrefix(filepath.ToSlash(filepath.Clean(hdr.Name)), "./")
		if rel == "" || rel == "." || strings.HasPrefix(rel, ".git") {
			continue
		}
		kind := "file"
		if hdr.Typeflag == tar.TypeDir {
			kind = "dir"
		}
		out = append(out, vscodeTreeEntry{
			Path: rel,
			Name: filepath.Base(rel),
			Type: kind,
			Size: hdr.Size,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out, nil
}

func readTarGzFile(archivePath, targetPath string) ([]byte, error) {
	f, err := os.Open(archivePath)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	gzr, err := gzip.NewReader(f)
	if err != nil {
		return nil, err
	}
	defer gzr.Close()
	tr := tar.NewReader(gzr)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
		rel := strings.TrimPrefix(filepath.ToSlash(filepath.Clean(hdr.Name)), "./")
		if rel == targetPath && hdr.Typeflag != tar.TypeDir {
			return io.ReadAll(io.LimitReader(tr, 4<<20))
		}
	}
	return nil, os.ErrNotExist
}

// GET /api/v1/work-items/:id/vscode/tree
func (h *workItemsHandlers) vscodeTree(c *gin.Context) {
	wi, ok := h.loadWorkItemForRead(c)
	if !ok {
		return
	}
	cand, repoPath, runRoot := h.resolveVSCodeTarget(wi, c.Query("candidateId"))
	if cand != nil && cand.SnapshotArchivePath != "" {
		entries, err := listTarGzTree(cand.SnapshotArchivePath)
		if err == nil {
			c.JSON(http.StatusOK, gin.H{"readOnly": true, "treeSha": cand.TreeSHA, "entries": entries})
			return
		}
	}
	if repoPath != "" && cand != nil && cand.TreeSHA != "" {
		out, err := exec.Command("git", "-C", repoPath, "ls-tree", "-r", "--long", cand.TreeSHA).Output()
		if err == nil {
			var entries []vscodeTreeEntry
			for _, ln := range strings.Split(strings.TrimSpace(string(out)), "\n") {
				if ln == "" {
					continue
				}
				tabIdx := strings.IndexByte(ln, '\t')
				if tabIdx < 0 {
					continue
				}
				meta := strings.Fields(ln[:tabIdx])
				rel := strings.TrimSpace(ln[tabIdx+1:])
				var sz int64
				if len(meta) >= 4 {
					_, _ = fmt.Sscanf(meta[3], "%d", &sz)
				}
				entries = append(entries, vscodeTreeEntry{Path: rel, Name: filepath.Base(rel), Type: "file", Size: sz})
			}
			c.JSON(http.StatusOK, gin.H{"readOnly": true, "treeSha": cand.TreeSHA, "entries": entries})
			return
		}
	}
	if runRoot != "" {
		var entries []vscodeTreeEntry
		_ = filepath.WalkDir(runRoot, func(p string, d os.DirEntry, werr error) error {
			if werr != nil || p == runRoot {
				return nil
			}
			rel, _ := filepath.Rel(runRoot, p)
			rel = filepath.ToSlash(rel)
			if rel == ".git" || strings.HasPrefix(rel, ".git/") {
				return filepath.SkipDir
			}
			kind := "file"
			if d.IsDir() {
				kind = "dir"
			}
			entries = append(entries, vscodeTreeEntry{Path: rel, Name: d.Name(), Type: kind})
			return nil
		})
		c.JSON(http.StatusOK, gin.H{"readOnly": true, "entries": entries})
		return
	}
	c.JSON(http.StatusOK, gin.H{"readOnly": true, "entries": []vscodeTreeEntry{}})
}

// GET /api/v1/work-items/:id/vscode/file?path=...
func (h *workItemsHandlers) vscodeFile(c *gin.Context) {
	wi, ok := h.loadWorkItemForRead(c)
	if !ok {
		return
	}
	relPath, err := cleanVSCodeRelPath(c.Query("path"))
	if err != nil || relPath == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "valid path query param is required"})
		return
	}
	cand, repoPath, runRoot := h.resolveVSCodeTarget(wi, c.Query("candidateId"))
	if cand != nil && cand.SnapshotArchivePath != "" {
		if raw, rerr := readTarGzFile(cand.SnapshotArchivePath, relPath); rerr == nil {
			c.JSON(http.StatusOK, gin.H{"readOnly": true, "path": relPath, "treeSha": cand.TreeSHA, "content": string(raw)})
			return
		}
	}
	if repoPath != "" && cand != nil && cand.TreeSHA != "" {
		if out, gerr := exec.Command("git", "-C", repoPath, "show", cand.TreeSHA+":"+relPath).Output(); gerr == nil {
			c.JSON(http.StatusOK, gin.H{"readOnly": true, "path": relPath, "treeSha": cand.TreeSHA, "content": string(out)})
			return
		}
	}
	if runRoot != "" {
		full := filepath.Join(runRoot, filepath.FromSlash(relPath))
		if strings.HasPrefix(full, filepath.Clean(runRoot)+string(os.PathSeparator)) {
			if raw, rerr := os.ReadFile(full); rerr == nil {
				c.JSON(http.StatusOK, gin.H{"readOnly": true, "path": relPath, "content": string(raw)})
				return
			}
		}
	}
	c.JSON(http.StatusNotFound, gin.H{"error": "file not found in snapshot"})
}

// GET /api/v1/work-items/:id/vscode/diff
func (h *workItemsHandlers) vscodeDiff(c *gin.Context) {
	wi, ok := h.loadWorkItemForRead(c)
	if !ok {
		return
	}
	cand, repoPath, _ := h.resolveVSCodeTarget(wi, c.Query("candidateId"))
	var diff string
	if repoPath != "" && cand != nil && cand.CommitSHA != "" && !strings.HasPrefix(strings.TrimSpace(cand.CommitSHA), "-") {
		base := nonEmptyStr(strings.TrimSpace(cand.BaselineCommitSHA), nonEmptyStr(strings.TrimSpace(cand.BaseBranch), cand.CommitSHA+"~1"))
		if !strings.HasPrefix(base, "-") {
			if out, err := exec.Command("git", "-C", repoPath, "diff", base+".."+cand.CommitSHA, "--").Output(); err == nil {
				diff = string(out)
			}
		}
	}
	if diff == "" && cand != nil && len(cand.ChangedFiles) > 0 {
		diff = "Changed files:\n" + strings.Join(cand.ChangedFiles, "\n")
	}
	var treeSHA string
	if cand != nil {
		treeSHA = cand.TreeSHA
	}
	c.JSON(http.StatusOK, gin.H{"readOnly": true, "treeSha": treeSHA, "diff": diff})
}

// ---------- Converged Client Routes: PR Status / PR Verify / Local Eject ----------

func (h *workItemsHandlers) resolvePRDeliveryContext(wi domain.WorkItem, cand domain.Candidate) (string, *domain.Repository, bool, string) {
	var repoRec *domain.Repository
	repoID := nonEmptyStr(cand.RepositoryID, wi.RepositoryID)
	if repoID != "" && h.repo != nil {
		if rp, rok := h.repo.Repository(repoID); rok {
			cp := rp
			repoRec = &cp
		}
	}
	if repoRec == nil && h.repo != nil {
		for _, rp := range h.repo.Repositories() {
			if rp.ProjectID == wi.ProjectID {
				cp := rp
				repoRec = &cp
				break
			}
		}
	}
	registeredTarget := nonEmptyStr(cand.BaseBranch, wi.BaseBranch)
	if registeredTarget == "" && repoRec != nil {
		registeredTarget = strings.TrimSpace(repoRec.DefaultBranch)
	}
	var signedOff bool
	var signedOffAt string
	if signoffs, err := h.repo.ListWorkItemSignoffs(wi.ID); err == nil {
		for _, so := range signoffs {
			if so.CandidateID == cand.ID && so.Stage == domain.AcceptanceStageBusinessAccepted {
				signedOff = true
				signedOffAt = so.CreatedAt.UTC().Format(time.RFC3339)
				break
			}
		}
	}
	return registeredTarget, repoRec, signedOff, signedOffAt
}

func sanitizePRBranchSeg(raw string) string {
	var b strings.Builder
	lastDash := false
	for _, r := range strings.ToLower(strings.TrimSpace(raw)) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			lastDash = false
		} else if !lastDash && b.Len() > 0 {
			b.WriteByte('-')
			lastDash = true
		}
	}
	return strings.Trim(b.String(), "-")
}

func deriveAutoWorkItemPRBranch(wi domain.WorkItem, cand domain.Candidate, targetBranch string) string {
	wiSeg := sanitizePRBranchSeg(wi.Key)
	if wiSeg == "" {
		wiSeg = sanitizePRBranchSeg(wi.ID)
		if len(wiSeg) > 12 {
			wiSeg = wiSeg[:12]
		}
	}
	if wiSeg == "" {
		wiSeg = "item"
	}
	verSeg := sanitizePRBranchSeg(cand.VersionLabel)
	if verSeg == "" {
		verSeg = sanitizePRBranchSeg(cand.ID)
		if len(verSeg) > 8 {
			verSeg = verSeg[:8]
		}
	}
	if verSeg == "" {
		verSeg = "v1"
	}
	branch := "webuddy/" + wiSeg + "-" + verSeg
	if branch == strings.TrimSpace(targetBranch) || branch == "main" || branch == "master" {
		branch += "-pr"
	}
	return branch
}

func buildAutoWorkItemPRBody(wi domain.WorkItem, cand domain.Candidate) string {
	var b strings.Builder
	b.WriteString("## 交付摘要\n\n")
	if s := strings.TrimSpace(cand.EvidenceSummary); s != "" {
		b.WriteString(s + "\n\n")
	} else {
		b.WriteString("由 Webuddy 一键推送冻结候选版本并创建 PR。\n\n")
	}
	b.WriteString("## 版本锚点\n")
	if k := strings.TrimSpace(wi.Key); k != "" {
		b.WriteString(fmt.Sprintf("- 需求编号：`%s`\n", k))
	}
	b.WriteString(fmt.Sprintf("- 候选版本：`%s` (`%s`)\n", nonEmptyStr(strings.TrimSpace(cand.VersionLabel), "V1"), cand.ID))
	if csha := strings.TrimSpace(cand.CommitSHA); csha != "" {
		b.WriteString(fmt.Sprintf("- 冻结提交：`%s`\n", csha))
	}
	if tsha := strings.TrimSpace(cand.TreeSHA); tsha != "" {
		b.WriteString(fmt.Sprintf("- 冻结文件树：`%s`\n", tsha))
	}
	return b.String()
}

func materializeGitBundleTempRepo(ctx context.Context, bundlePath, cloneURL, commitSHA string) (string, func(), error) {
	bp := strings.TrimSpace(bundlePath)
	cu := strings.TrimSpace(cloneURL)
	sha := strings.TrimSpace(commitSHA)
	if bp == "" || cu == "" || sha == "" {
		return "", nil, fmt.Errorf("bundlePath, cloneURL and commitSHA are required")
	}
	if _, err := os.Stat(bp); err != nil {
		return "", nil, err
	}
	tmpDir, err := os.MkdirTemp("", "webuddy-pr-bundle-*")
	if err != nil {
		return "", nil, err
	}
	cleanup := func() { _ = os.RemoveAll(tmpDir) }
	if out, err := exec.CommandContext(ctx, "git", "init", "--bare", tmpDir).CombinedOutput(); err != nil {
		cleanup()
		return "", nil, fmt.Errorf("git init --bare: %s", strings.TrimSpace(string(out)))
	}
	if out, err := exec.CommandContext(ctx, "git", "-C", tmpDir, "remote", "add", "origin", cu).CombinedOutput(); err != nil {
		cleanup()
		return "", nil, fmt.Errorf("git remote add origin: %s", strings.TrimSpace(string(out)))
	}
	if out, err := exec.CommandContext(ctx, "git", "-C", tmpDir, "fetch", bp, "+refs/*:refs/bundle/*").CombinedOutput(); err != nil {
		cleanup()
		return "", nil, fmt.Errorf("git fetch bundle: %s", strings.TrimSpace(string(out)))
	}
	if out, err := exec.CommandContext(ctx, "git", "-C", tmpDir, "rev-parse", "--verify", sha+"^{commit}").CombinedOutput(); err != nil {
		cleanup()
		return "", nil, fmt.Errorf("bundle missing commit %s: %s", sha, strings.TrimSpace(string(out)))
	}
	return tmpDir, cleanup, nil
}

// GET /api/v1/work-items/:id/candidates/:candId/pr-status
func (h *workItemsHandlers) candidatePRStatus(c *gin.Context) {
	wi, ok := h.loadWorkItemForRead(c)
	if !ok {
		return
	}
	candID := strings.TrimSpace(c.Param("candId"))
	cand, found, err := h.repo.GetCandidate(wi.ID, candID)
	if err != nil || !found {
		c.JSON(http.StatusNotFound, gin.H{"error": "candidate not found"})
		return
	}
	registeredTarget, _, signedOff, signedOffAt := h.resolvePRDeliveryContext(wi, cand)
	stored, _ := defaultTakeoverStore.get(wi.ID, cand.ID)
	if stored != nil && stored.PRStatus != nil {
		st := *stored.PRStatus
		st = enrichCandidateDeliveryProgress(st, signedOff, signedOffAt, strings.EqualFold(st.PRState, "merged"), st.CurrentStage == domain.DeliveryProgressDeployed, "")
		c.JSON(http.StatusOK, gin.H{"ok": true, "status": st})
		return
	}
	st := domain.CandidatePRDeliveryStatus{
		CandidateID:            cand.ID,
		TopicID:                wi.ID,
		ProjectID:              wi.ProjectID,
		TargetBranch:           registeredTarget,
		SignoffFrozenCommitSHA: cand.CommitSHA,
		SignoffFrozenTreeSHA:   cand.TreeSHA,
	}
	st = enrichCandidateDeliveryProgress(st, signedOff, signedOffAt, false, false, "")
	c.JSON(http.StatusOK, gin.H{"ok": true, "status": st})
}

// POST /api/v1/work-items/:id/candidates/:candId/pr-verify
func (h *workItemsHandlers) verifyCandidatePR(c *gin.Context) {
	wi, ok := h.loadWorkItemForWrite(c)
	if !ok {
		return
	}
	candID := strings.TrimSpace(c.Param("candId"))
	cand, found, err := h.repo.GetCandidate(wi.ID, candID)
	if err != nil || !found {
		c.JSON(http.StatusNotFound, gin.H{"error": "candidate not found"})
		return
	}
	var in struct {
		TargetBranch   string `json:"targetBranch"`
		SourceBranch   string `json:"sourceBranch"`
		RepoPath       string `json:"repoPath"`
		Title          string `json:"title"`
		Body           string `json:"body"`
		CreateRemotePR bool   `json:"createRemotePr"`
		PRURL          string `json:"prUrl"`
		PRBaseBranch   string `json:"prBaseBranch"`
		PRHeadSHA      string `json:"prHeadSha"`
		PRTreeSHA      string `json:"prTreeSha"`
		PRState        string `json:"prState"`
		MarkMerged     bool   `json:"markMerged"`
		MarkDeployed   bool   `json:"markDeployed"`
		DeployedDetail string `json:"deployedDetail"`
	}
	if c.Request.ContentLength > 0 {
		if !decodeLimit(c, &in, 256<<10) {
			return
		}
	}
	if strings.TrimSpace(cand.CommitSHA) == "" {
		c.JSON(http.StatusConflict, gin.H{"ok": false, "error": "该候选版本缺少冻结提交 SHA (commitSha)，无法核验 PR"})
		return
	}
	registeredTarget, repoRec, signedOff, signedOffAt := h.resolvePRDeliveryContext(wi, cand)
	stored, _ := defaultTakeoverStore.get(wi.ID, cand.ID)
	var existingStatus *domain.CandidatePRDeliveryStatus
	if stored != nil && stored.PRStatus != nil {
		cp := *stored.PRStatus
		existingStatus = &cp
	}
	repoPath := strings.TrimSpace(in.RepoPath)
	if repoPath == "" && repoRec != nil {
		repoPath = strings.TrimSpace(repoRec.LocalPath)
	}
	var forgeRepo *gitForgeRepo
	gitUser, gitToken := "", ""
	if in.CreateRemotePR && repoRec != nil {
		if fr, okFR := parseForgeRepoFromRepository(*repoRec); okFR {
			forgeRepo = &fr
			var uid int64
			if u, uok := h.requestUser(c.Request, true); uok && u != nil && u.ID > 0 {
				uid = u.ID
			}
			if uid > 0 && h.repo != nil {
				if cred, okCred := h.repo.GitHTTPCredentialForHost(c.Request.Context(), uid, fr.Host); okCred && strings.TrimSpace(cred.Token) != "" {
					gitUser = cred.GitUsername()
					gitToken = cred.Token
				}
			}
		}
	}
	sourceBranch := strings.TrimSpace(in.SourceBranch)
	prTitle := strings.TrimSpace(in.Title)
	prBody := strings.TrimSpace(in.Body)
	if in.CreateRemotePR {
		if sourceBranch == "" {
			sourceBranch = deriveAutoWorkItemPRBranch(wi, cand, registeredTarget)
		}
		if prTitle == "" {
			prefix := strings.TrimSpace(wi.Key)
			ver := nonEmptyStr(strings.TrimSpace(cand.VersionLabel), "V1")
			prTitle = fmt.Sprintf("%s (%s)", nonEmptyStr(strings.TrimSpace(wi.Title), "Webuddy 候选交付"), ver)
			if prefix != "" {
				prTitle = fmt.Sprintf("[%s] %s", prefix, prTitle)
			}
		}
		if prBody == "" {
			prBody = buildAutoWorkItemPRBody(wi, cand)
		}
	}
	var cleanupBundleRepo func()
	if in.CreateRemotePR && repoPath == "" && forgeRepo != nil && stored != nil && strings.TrimSpace(stored.GitBundlePath) != "" {
		if tmpDir, cleanFn, bErr := materializeGitBundleTempRepo(c.Request.Context(), stored.GitBundlePath, forgeRepo.CloneURL, cand.CommitSHA); bErr == nil {
			repoPath = tmpDir
			cleanupBundleRepo = cleanFn
		}
	}
	if cleanupBundleRepo != nil {
		defer cleanupBundleRepo()
	}
	status, verr := VerifyOrCreateFrozenPR(c.Request.Context(), FrozenPRVerifyRequest{
		CandidateID:            cand.ID,
		TopicID:                wi.ID,
		ProjectID:              wi.ProjectID,
		RegisteredTargetBranch: registeredTarget,
		RequestedBaseBranch:    strings.TrimSpace(in.TargetBranch),
		SourceBranch:           sourceBranch,
		SignoffFrozenCommitSHA: cand.CommitSHA,
		SignoffFrozenTreeSHA:   cand.TreeSHA,
		SignedOff:              signedOff,
		SignedOffAt:            signedOffAt,
		RepoPath:               repoPath,
		Title:                  prTitle,
		Body:                   prBody,
		CreateRemotePR:         in.CreateRemotePR,
		ForgeRepo:              forgeRepo,
		GitUsername:            gitUser,
		GitToken:               gitToken,
		ExistingStatus:         existingStatus,
		ObservedPRURL:          strings.TrimSpace(in.PRURL),
		ObservedPRBaseBranch:   strings.TrimSpace(in.PRBaseBranch),
		ObservedPRHeadSHA:      strings.TrimSpace(in.PRHeadSHA),
		ObservedPRTreeSHA:      strings.TrimSpace(in.PRTreeSHA),
		ObservedPRState:        strings.TrimSpace(in.PRState),
		MarkMerged:             in.MarkMerged,
		MarkDeployed:           in.MarkDeployed,
		DeployedDetail:         strings.TrimSpace(in.DeployedDetail),
	})
	if verr != nil {
		c.JSON(http.StatusConflict, gin.H{"ok": false, "error": verr.Error(), "status": status})
		return
	}
	if _, err := defaultTakeoverStore.mutate(wi.ID, cand.ID, func(current *storedTakeoverSnapshot) error {
		if current.Manifest.CandidateID == "" {
			*current = storedTakeoverSnapshot{
				Manifest: domain.CandidateFreezeManifest{
					CandidateID:     cand.ID,
					TopicID:         wi.ID,
					ProjectID:       wi.ProjectID,
					TargetBranch:    registeredTarget,
					FrozenCommitSHA: cand.CommitSHA,
					FrozenTreeSHA:   cand.TreeSHA,
				},
			}
		}
		current.PRStatus = &status
		return nil
	}); err != nil {
		writeADEMutationError(c, err)
		return
	}
	defaultEventHub.publish("candidate_changed", wi.ProjectID, cand.ID)
	c.JSON(http.StatusOK, gin.H{"ok": true, "status": status})
}

// POST /api/v1/work-items/:id/eject
func (h *workItemsHandlers) eject(c *gin.Context) {
	wi, ok := h.loadWorkItemForWrite(c)
	if !ok {
		return
	}
	scope, _ := resolveTicketScope(h.deps, wi.ID)
	if scope.TicketID == "" {
		scope.TicketID = wi.ID
		scope.ProjectID = wi.ProjectID
	}
	cand, repoPath, _ := h.resolveVSCodeTarget(wi, c.Query("candidateId"))

	runPaused := false
	runID := wi.ActiveRunID
	branch := ""
	baseBranch := nonEmptyStr(wi.BaseBranch, "main")
	repoCloneURL := ""
	failureDiag := ""

	repoID := wi.RepositoryID
	if cand != nil && cand.RepositoryID != "" {
		repoID = cand.RepositoryID
	}
	if repoID != "" && h.repo != nil {
		if rp, rok := h.repo.Repository(repoID); rok {
			if repoPath == "" {
				repoPath = strings.TrimSpace(rp.LocalPath)
			}
			if rp.CloneURL != "" {
				repoCloneURL = domain.StripURLCredentials(rp.CloneURL)
			}
			if wi.BaseBranch == "" && rp.DefaultBranch != "" {
				baseBranch = rp.DefaultBranch
			}
		}
	}
	for _, r := range scope.Runs {
		if runID == "" {
			runID = r.ID
		}
		for _, rc := range r.RepositoryContexts() {
			if branch == "" {
				branch = nonEmptyStr(rc.WorkBranch, rc.BaseBranch)
			}
			if rc.BaseBranch != "" {
				baseBranch = rc.BaseBranch
			}
			if repoCloneURL == "" && rc.CloneURL != "" {
				repoCloneURL = domain.StripURLCredentials(rc.CloneURL)
			}
			if repoPath == "" && rc.LocalPath != "" {
				repoPath = rc.LocalPath
			}
		}
		if failureDiag == "" {
			for _, nr := range r.Nodes {
				if nr != nil && strings.TrimSpace(nr.Error) != "" {
					failureDiag = strings.TrimSpace(nr.Error)
					break
				}
			}
		}
		if h.engine != nil && (r.Status == "running" || r.Status == "waiting" || r.Status == "queued") {
			if err := h.engine.Pause(r.ID); err == nil {
				runPaused = true
				defaultEventHub.publish("run_changed", wi.ProjectID, r.ID)
			}
		}
	}

	var latestReviewID string
	var blindSpots []domain.BlindSpotItem
	var blockingFindings []string
	var diffPreview string
	if h.repo != nil {
		for _, rev := range h.repo.CodeReviews(wi.ProjectID, 50) {
			if scope.Issue != nil && rev.IssueID != "" && rev.IssueID != scope.Issue.ID {
				continue
			}
			latestReviewID = rev.ID
			blindSpots = codereview.DetectBlindSpots(rev, rev.DiffPreview)
			blockingFindings = append([]string(nil), rev.Blocking...)
			diffPreview = rev.DiffPreview
			if repoPath == "" && rev.RepoPath != "" {
				repoPath = rev.RepoPath
			}
			break
		}
	}
	if len(blindSpots) == 0 && cand != nil {
		if ev, ok, _ := h.repo.GetCandidateEvidenceByKind(wi.ID, cand.ID, "tmh_impact"); ok {
			blindSpots = append([]domain.BlindSpotItem(nil), ev.BlindSpots...)
		}
	}
	if blindSpots == nil {
		blindSpots = []domain.BlindSpotItem{}
	}
	if blockingFindings == nil {
		blockingFindings = []string{}
	}

	_, _, actorName := h.actorUser(c)
	ctxKey := "eject:" + scope.TicketID
	if defaultMCPv2Store != nil && wi.ProjectID != "" {
		summaryText := fmt.Sprintf("Ejected work item %s (branch %s)\nDiagnosis: %s", scope.TicketID, branch, failureDiag)
		_, _ = defaultMCPv2Store.saveContext(wi.ProjectID, ctxKey, summaryText, []string{"eject", "cursor", "work_item:" + scope.TicketID}, 0, actorName, "webuddy-eject")
	}
	gitCmd := "git status"
	if branch != "" && !strings.HasPrefix(branch, "-") {
		gitCmd = fmt.Sprintf("git fetch origin && git checkout %s", branch)
	}
	c.JSON(http.StatusOK, gin.H{
		"ok":                 true,
		"ejected":            true,
		"ticketId":           scope.TicketID,
		"workItemId":         wi.ID,
		"spaceId":            wi.ID,
		"projectId":          wi.ProjectID,
		"runId":              runID,
		"runPaused":          runPaused,
		"branch":             branch,
		"baseBranch":         baseBranch,
		"repoCloneUrl":       repoCloneURL,
		"repoPath":           repoPath,
		"mcpCommand":         fmt.Sprintf(`wb_task_pickup(ticket=%q, ejectToLocal=true)`, scope.TicketID),
		"gitCheckoutCommand": gitCmd,
		"cursorDeepLink":     fmt.Sprintf("cursor://webuddy.mcp/pickup?ticketId=%s&projectId=%s", url.QueryEscape(scope.TicketID), url.QueryEscape(wi.ProjectID)),
		"companionDeepLink":  buildCompanionEjectDeepLink(scope.TicketID, wi.ProjectID, latestReviewID, wi.ID, branch, baseBranch, repoCloneURL, repoPath),
		"contextKey":         ctxKey,
		"latestReviewId":     latestReviewID,
		"blindSpots":         blindSpots,
		"blockingFindings":   blockingFindings,
		"failureDiagnosis":   failureDiag,
		"diffPreview":        diffPreview,
		"exportedAt":         time.Now().UTC().Format(time.RFC3339),
	})
}

// ---------- Non-route compatibility helpers shared by preview / codereview ----------

func isHexCommitPrefix(s string) bool {
	s = strings.TrimSpace(s)
	if len(s) < 7 || len(s) > 40 {
		return false
	}
	for _, r := range s {
		if !((r >= '0' && r <= '9') || (r >= 'a' && r <= 'f') || (r >= 'A' && r <= 'F')) {
			return false
		}
	}
	return true
}

func commitSHAMatchesPrefix(commit, want string) bool {
	c := strings.ToLower(strings.TrimSpace(commit))
	w := strings.ToLower(strings.TrimSpace(want))
	if c == "" || w == "" {
		return false
	}
	if c == w {
		return true
	}
	if len(w) >= 7 && strings.HasPrefix(c, w) {
		return true
	}
	if len(c) >= 7 && strings.HasPrefix(w, c) {
		return true
	}
	return false
}

func buildCompanionEjectDeepLink(ticketID, projectID, reviewID, spaceID, branch, baseBranch, repoCloneURL, repoPath string) string {
	q := url.Values{}
	if strings.TrimSpace(ticketID) != "" {
		q.Set("ticketId", strings.TrimSpace(ticketID))
	}
	if strings.TrimSpace(projectID) != "" {
		q.Set("projectId", strings.TrimSpace(projectID))
	}
	if strings.TrimSpace(reviewID) != "" {
		q.Set("reviewId", strings.TrimSpace(reviewID))
	}
	if strings.TrimSpace(spaceID) != "" {
		q.Set("spaceId", strings.TrimSpace(spaceID))
	}
	if strings.TrimSpace(branch) != "" {
		q.Set("branch", strings.TrimSpace(branch))
	}
	if strings.TrimSpace(baseBranch) != "" {
		q.Set("baseBranch", strings.TrimSpace(baseBranch))
	}
	if strings.TrimSpace(repoCloneURL) != "" {
		q.Set("repoCloneUrl", strings.TrimSpace(repoCloneURL))
	}
	if strings.TrimSpace(repoPath) != "" {
		q.Set("repoPath", strings.TrimSpace(repoPath))
	}
	return "webuddy://eject?" + q.Encode()
}
