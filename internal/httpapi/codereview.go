package httpapi

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"agentflow/internal/codereview"
	"agentflow/internal/domain"

	"github.com/gin-gonic/gin"
)

type codeReviewJob struct {
	ID               string                   `json:"jobId"`
	ProjectID        string                   `json:"projectId"`
	Status           string                   `json:"status"` // running | succeeded | failed
	CompletedBatches int                      `json:"completedBatches"`
	TotalBatches     int                      `json:"totalBatches"`
	CurrentHeader    string                   `json:"currentHeader"`
	StartedAt        time.Time                `json:"startedAt"`
	ElapsedSec       int                      `json:"elapsedSec"`
	Review           *domain.CodeReviewRecord `json:"review,omitempty"`
	Error            string                   `json:"error,omitempty"`
}

// codeReviewHandlers exposes Webuddy's Complete Diff Code Review + Human Feedback
// endpoints over HTTP.
type codeReviewHandlers struct {
	*deps
	assistant *assistantHandlers
	svc       *codereview.Service
	diagnoser codereview.BatchDiagnoser
	jobsMu    sync.Mutex
	jobs      map[string]*codeReviewJob
}

func (h *codeReviewHandlers) actor(r *http.Request) (string, bool) {
	if user, ok := h.requestUser(r, true); ok && user != nil && user.LoginName != "" {
		return user.LoginName, true
	}
	if !authRequired() {
		return "local", true
	}
	return "", false
}

// GET /api/codereview/reviews?projectId=...&limit=...
func (h *codeReviewHandlers) list(c *gin.Context) {
	limit, _ := strconv.Atoi(c.Query("limit"))
	if limit <= 0 {
		limit = 50
	} else if limit > 200 {
		limit = 200
	}
	pid := strings.TrimSpace(c.Query("projectId"))
	if authRequired() {
		visible := h.visibleProjectIDSetForRequest(c.Request)
		if pid != "" {
			canRead := visible[pid] || h.isPlatformAdmin(c.Request)
			if !canRead {
				if user, ok := h.requestUser(c.Request, true); ok && user != nil && h.projectMemberReads(pid, user.ID) {
					canRead = true
				}
			}
			if !canRead {
				c.JSON(http.StatusOK, gin.H{"reviews": []domain.CodeReviewRecord{}})
				return
			}
			items := h.svc.ListReviews(pid, limit)
			h.svc.VerifyFreshnessList(c.Request.Context(), items)
			c.JSON(http.StatusOK, gin.H{"reviews": h.reviewListResponse(items)})
			return
		}
		// Fetch broader window before tenant filtering so other tenants don't starve results.
		fetchLimit := limit * 4
		if fetchLimit < 200 {
			fetchLimit = 200
		}
		items := h.svc.ListReviews("", fetchLimit)
		scoped := make([]domain.CodeReviewRecord, 0, limit)
		for _, it := range items {
			if it.ProjectID != "" && visible[it.ProjectID] {
				scoped = append(scoped, it)
				if len(scoped) >= limit {
					break
				}
			}
		}
		h.svc.VerifyFreshnessList(c.Request.Context(), scoped)
		c.JSON(http.StatusOK, gin.H{"reviews": h.reviewListResponse(scoped)})
		return
	}
	items := h.svc.ListReviews(pid, limit)
	h.svc.VerifyFreshnessList(c.Request.Context(), items)
	c.JSON(http.StatusOK, gin.H{"reviews": h.reviewListResponse(items)})
}

func (h *codeReviewHandlers) resolveAndAuthorizeProject(c *gin.Context, projectID, repoPath, runID, issueID string) (string, bool) {
	pid := strings.TrimSpace(projectID)
	rp := strings.TrimRight(strings.TrimSpace(repoPath), "/")
	if rp != "" && h.repo != nil {
		matched := false
		cleanRP := filepath.Clean(rp)
		for _, r := range h.repo.Repositories() {
			localMatch := strings.TrimRight(strings.TrimSpace(r.LocalPath), "/") == rp ||
				(strings.TrimSpace(r.LocalPath) != "" && filepath.Clean(strings.TrimSpace(r.LocalPath)) == cleanRP)
			mirrorPath := strings.TrimRight(strings.TrimSpace(remoteMirrorDirForRepo(r)), "/")
			mirrorMatch := mirrorPath != "" && (mirrorPath == rp || filepath.Clean(mirrorPath) == cleanRP)
			if localMatch || mirrorMatch {
				matched = true
				if r.ProjectID != "" {
					if pid != "" && pid != r.ProjectID {
						c.JSON(http.StatusBadRequest, gin.H{"error": "所选仓库与当前项目不匹配"})
						return "", false
					}
					pid = r.ProjectID
				}
				break
			}
		}
		if authRequired() && !matched {
			c.JSON(http.StatusForbidden, gin.H{"error": "无权访问未登记的仓库路径"})
			return "", false
		}
	}
	if iid := strings.TrimSpace(issueID); iid != "" && h.repo != nil {
		if iss, ok := h.repo.Issue(iid); ok && strings.TrimSpace(iss.ProjectID) != "" {
			if pid != "" && pid != iss.ProjectID {
				c.JSON(http.StatusBadRequest, gin.H{"error": "关联需求与当前项目不一致"})
				return "", false
			}
			pid = iss.ProjectID
		}
	}
	if rid := strings.TrimSpace(runID); rid != "" && h.repo != nil {
		if run, ok := h.repo.Run(rid); ok {
			rpid := strings.TrimSpace(run.WorkflowSnapshot.ProjectID)
			if rpid != "" {
				if pid != "" && pid != rpid {
					c.JSON(http.StatusBadRequest, gin.H{"error": "所选仓库与关联运行不属于同一项目"})
					return "", false
				}
				pid = rpid
			}
		}
	}
	if authRequired() {
		if pid == "" {
			c.JSON(http.StatusBadRequest, gin.H{"error": "请先选择所属项目再发起代码审查"})
			return "", false
		}
		if !h.requireProjectWriter(c, pid) {
			return "", false
		}
	}
	return pid, true
}

// POST /api/codereview/reviews
func (h *codeReviewHandlers) create(c *gin.Context) {
	var input codereview.CreateReviewInput
	if !decode(c, &input) {
		return
	}
	pid, ok := h.resolveAndAuthorizeProject(c, input.ProjectID, input.RepoPath, input.RunID, input.IssueID)
	if !ok {
		return
	}
	input.ProjectID = pid
	input.ManualEntry = true
	actor, _ := h.actor(c.Request)
	if actor == "" {
		actor = "anonymous"
	}
	rec, err := h.svc.CreateReview(c.Request.Context(), input, actor)
	render(c, rec, err)
}

// GET /api/codereview/reviews/:id
func (h *codeReviewHandlers) get(c *gin.Context) {
	detail, err := h.svc.GetReview(c.Param("id"))
	if err == nil && authRequired() {
		if detail.Review.ProjectID == "" {
			c.JSON(http.StatusForbidden, gin.H{"error": "无权访问未归属项目的审查记录"})
			return
		}
		if !h.requireProjectReader(c, detail.Review.ProjectID) {
			return
		}
	}
	if err == nil {
		enforcePeer, _ := h.peerReviewRequiredForProject(detail.Review.ProjectID)
		detail.PeerReviewRequired = enforcePeer
		stale, exempt409, exemptReason, reason := h.svc.VerifyFreshnessCachedEx(c.Request.Context(), detail.Review)
		if stale {
			detail.Stale = true
			detail.StaleReason = reason
			for i := range detail.Feedback {
				detail.Feedback[i].Current = false
			}
		}
		detail.FreshnessChecked = true
		detail.Delivery = h.buildDeliveryContext(c.Request.Context(), detail)
		lf := h.reviewLifecycle(detail, defaultAutoTestStore.reviewVerificationSnapshot(detail.Review.ProjectID))
		if exempt409 {
			lf.Exempt409 = true
			lf.Exempt409Reason = exemptReason
		}
		detail.LifecycleFields = lf
	}
	render(c, detail, err)
}

// POST /api/codereview/reviews/:id/feedback
func (h *codeReviewHandlers) saveFeedback(c *gin.Context) {
	if d, err := h.svc.GetReview(c.Param("id")); err == nil {
		h.svc.InvalidateFreshness(d.Review.ID, d.Review.RepoPath)
		defer h.svc.InvalidateFreshness(d.Review.ID, d.Review.RepoPath)
	}
	var input codereview.FeedbackInput
	if !decode(c, &input) {
		return
	}
	if detail, err := h.svc.GetReview(c.Param("id")); err == nil {
		if authRequired() {
			if detail.Review.ProjectID == "" {
				c.JSON(http.StatusForbidden, gin.H{"error": "无权为未归属项目的审查提交反馈"})
				return
			}
			if !h.requireProjectWriter(c, detail.Review.ProjectID) {
				return
			}
		}
		if stale, _, _, reason := h.svc.VerifyFreshnessWithExemption(c.Request.Context(), detail.Review); stale {
			c.JSON(http.StatusConflict, gin.H{"error": reason, "stale": true})
			return
		}
	}
	actor, isHuman := h.actor(c.Request)
	// Reject automated Bearer API tokens or explicit executor headers from spoofing human feedback
	if c.GetHeader("X-Webuddy-Executor") != "" || strings.HasPrefix(strings.ToLower(strings.TrimSpace(c.GetHeader("Authorization"))), "bearer ") {
		isHuman = false
	}
	fb, err := h.svc.SaveFeedback(c.Param("id"), actor, isHuman, input)
	if err == nil && fb.Decision == "request_changes" {
		if latestDetail, derr := h.svc.GetReview(c.Param("id")); derr == nil {
			h.onReviewChangesRequested(c.Request.Context(), latestDetail, fb)
		}
	}
	render(c, fb, err)
}

// onReviewChangesRequested synchronizes an explicit human rejection to the linked Issue
// timeline and the MCP v2 shared context store so external Agents (Cursor / Codex / WorkBuddy)
// immediately receive the exact rework checklist without manual copy-paste.
func (h *codeReviewHandlers) onReviewChangesRequested(ctx context.Context, detail codereview.ReviewDetail, fb domain.CodeReviewFeedback) {
	brief := h.buildReworkBrief(ctx, detail)
	if detail.Review.IssueID != "" && h.repo != nil {
		comment := domain.IssueComment{
			ID:         fmt.Sprintf("cr-reject-%d", time.Now().UnixNano()),
			IssueID:    detail.Review.IssueID,
			AuthorType: "human",
			AuthorID:   fb.Actor,
			Body:       brief.Markdown,
			CreatedAt:  time.Now().UTC(),
		}
		_ = h.repo.PutComment(comment)
		// Reopen the linked requirement back to in_progress so a rejected approach never drops the requirement.
		_, _ = h.repo.PatchIssue(detail.Review.IssueID, func(iss *domain.Issue) error {
			st := strings.ToLower(strings.TrimSpace(iss.Status))
			if st == "" || st == "review" || st == "in_review" || st == "done" || st == "delivered" || st == "todo" || st == "open" {
				iss.Status = "in_progress"
			}
			return nil
		})
	}
	if detail.Review.ProjectID != "" {
		_, _ = defaultMCPv2Store.saveContext(
			detail.Review.ProjectID,
			"rework:"+detail.Review.ID,
			brief.Markdown,
			[]string{"rework", "codereview", "review:" + detail.Review.ID},
			0,
			fb.Actor,
			"webuddy-review",
		)
		// Step 2: Automatically distill rejection reasons & human-reported missed bugs into deduplicated team experience
		tid := defaultTenantStore.projectTenant(detail.Review.ProjectID)
		projName := ""
		if h.repo != nil {
			if p, ok := h.repo.Project(detail.Review.ProjectID); ok {
				projName = p.Name
			}
		}
		// Step 2: Automatically distill ONLY human-reported missed bugs and confirmed valid AI blocking findings
		// (never distill generic remarks like "请改一下"), and strip any text containing hardcoded secrets/tokens.
		lessons := make([]string, 0, len(fb.Missed)+len(detail.Review.Blocking))
		for _, m := range fb.Missed {
			if mt := strings.TrimSpace(m); mt != "" && !codereview.ContainsHardcodedSecret(mt) {
				lessons = append(lessons, mt)
			}
		}
		for _, j := range fb.Findings {
			if strings.HasPrefix(j.ID, "blocking:") && strings.EqualFold(j.Verdict, "valid") {
				var idx int
				if _, err := fmt.Sscanf(j.ID, "blocking:%d", &idx); err == nil && idx >= 0 && idx < len(detail.Review.Blocking) {
					bt := strings.TrimSpace(detail.Review.Blocking[idx])
					if bt != "" && !codereview.ContainsHardcodedSecret(bt) {
						lessons = append(lessons, bt)
					}
				}
			}
		}
		for _, lesson := range lessons {
			title := lesson
			if len([]rune(title)) > 48 {
				title = string([]rune(title)[:48]) + "…"
			}
			_, _ = defaultSharedKBStore.upsert(SharedKnowledgeItem{
				TenantID:          tid,
				Title:             "审查教训：" + title,
				Summary:           lesson,
				Content:           fmt.Sprintf("来源审查：%s（%s）\n打回人：%s\n教训详情：%s", detail.Review.Title, detail.Review.ID, fb.Actor, lesson),
				SourceType:        "experience",
				SourceProjectID:   detail.Review.ProjectID,
				SourceProjectName: projName,
				Commit:            detail.Review.HeadCommit,
				Tags:              []string{"审查经验", "打回教训", projName},
				Author:            fb.Actor,
			})
		}
	}
}

func (h *codeReviewHandlers) teamExperienceContext(projectID string) string {
	pid := strings.TrimSpace(projectID)
	tid := DefaultTenantID
	if pid != "" {
		tid = defaultTenantStore.projectTenant(pid)
	}
	return defaultSharedKBStore.teamExperiencePrompt(tid, pid, 6)
}

func (h *codeReviewHandlers) projectRequirementDocContext(projectID string) string {
	pid := strings.TrimSpace(projectID)
	if pid == "" {
		return ""
	}
	tid := defaultTenantStore.projectTenant(pid)
	return defaultSharedKBStore.requirementDocPrompt(tid, pid)
}

func (h *codeReviewHandlers) issueRequirementContext(issueID string) string {
	if strings.TrimSpace(issueID) == "" || h.repo == nil {
		return ""
	}
	iss, ok := h.repo.Issue(strings.TrimSpace(issueID))
	if !ok {
		return ""
	}
	var b strings.Builder
	fmt.Fprintf(&b, "关联需求 [%s] %s", iss.ID, strings.TrimSpace(iss.Title))
	if desc := strings.TrimSpace(iss.Description); desc != "" {
		b.WriteString("\n需求说明与验收目标：\n")
		b.WriteString(desc)
	}
	return b.String()
}

// POST /api/codereview/reviews/:id/enrich
// Computes/refreshes deterministic TMH CodeMap + independent LLM functional guidance
// for an existing review record without mutating its tamper-evident Binding.
func (h *codeReviewHandlers) enrich(c *gin.Context) {
	if d, err := h.svc.GetReview(c.Param("id")); err == nil {
		h.svc.InvalidateFreshness(d.Review.ID, d.Review.RepoPath)
		defer h.svc.InvalidateFreshness(d.Review.ID, d.Review.RepoPath)
	}
	id := strings.TrimSpace(c.Param("id"))
	detail, err := h.svc.GetReview(id)
	if err != nil {
		render(c, detail, err)
		return
	}
	pid := strings.TrimSpace(detail.Review.ProjectID)
	if authRequired() {
		if pid == "" {
			c.JSON(http.StatusForbidden, gin.H{"error": "无权操作未归属项目的审查记录"})
			return
		}
		if !h.requireProjectWriter(c, pid) {
			return
		}
	}
	var req struct {
		Model string `json:"model"`
	}
	_ = c.ShouldBindJSON(&req)
	if _, err := h.svc.EnrichReview(c.Request.Context(), id, h.diagnoserForRequest(c.Request), strings.TrimSpace(req.Model)); err != nil {
		render[any](c, nil, err)
		return
	}
	updated, err := h.svc.GetReview(id)
	if err == nil {
		enforcePeer, _ := h.peerReviewRequiredForProject(updated.Review.ProjectID)
		updated.PeerReviewRequired = enforcePeer
		stale, exempt409, exemptReason, reason := h.svc.VerifyFreshnessWithExemption(c.Request.Context(), updated.Review)
		if stale {
			updated.Stale = true
			updated.StaleReason = reason
			for i := range updated.Feedback {
				updated.Feedback[i].Current = false
			}
		}
		updated.FreshnessChecked = true
		updated.Delivery = h.buildDeliveryContext(c.Request.Context(), updated)
		lf := h.reviewLifecycle(updated, defaultAutoTestStore.reviewVerificationSnapshot(updated.Review.ProjectID))
		if exempt409 {
			lf.Exempt409 = true
			lf.Exempt409Reason = exemptReason
		}
		updated.LifecycleFields = lf
	}
	render(c, updated, err)
}

// POST /api/codereview/reviews/:id/rereview
// Starts Round N+1 explicitly bound to parent review :id, preserving parent's original
// BaseCommit, RepoPath, IssueID, RunID, and carrying over unresolved & human-rejected items.
func (h *codeReviewHandlers) rereview(c *gin.Context) {
	if d, err := h.svc.GetReview(c.Param("id")); err == nil {
		h.svc.InvalidateFreshness(d.Review.ID, d.Review.RepoPath)
		defer h.svc.InvalidateFreshness(d.Review.ID, d.Review.RepoPath)
	}
	parentID := strings.TrimSpace(c.Param("id"))
	parentDetail, err := h.svc.GetReview(parentID)
	if err != nil {
		render(c, parentDetail, err)
		return
	}
	pid := strings.TrimSpace(parentDetail.Review.ProjectID)
	if authRequired() {
		if pid == "" {
			c.JSON(http.StatusForbidden, gin.H{"error": "无权对未归属项目的审查发起复审"})
			return
		}
		if !h.requireProjectWriter(c, pid) {
			return
		}
	}
	var req struct {
		HeadRef  string `json:"headRef"`
		Reviewer string `json:"reviewer"`
		Model    string `json:"model"`
		Async    bool   `json:"async"`
	}
	_ = c.ShouldBindJSON(&req)
	actor, _ := h.actor(c.Request)
	if actor == "" {
		actor = "anonymous"
	}
	reqCtx := h.issueRequirementContext(parentDetail.Review.IssueID)
	if reqCtx == "" {
		reqCtx = h.projectRequirementDocContext(pid)
	}
	input := codereview.RunAutomatedReviewInput{
		ProjectID:             pid,
		IssueID:               parentDetail.Review.IssueID,
		RunID:                 parentDetail.Review.RunID,
		ParentReviewID:        parentDetail.Review.ID,
		RequirementContext:    reqCtx,
		TeamExperienceContext: h.teamExperienceContext(pid),
		Title:                 parentDetail.Review.Title,
		RepoPath:              parentDetail.Review.RepoPath,
		BaseRef:               parentDetail.Review.BaseCommit,
		HeadRef:               strings.TrimSpace(req.HeadRef),
		WriterKind:            parentDetail.Review.WriterKind,
		Writer:                parentDetail.Review.Writer,
		Reviewer:              strings.TrimSpace(req.Reviewer),
		Model:                 strings.TrimSpace(req.Model),
		Async:                 req.Async || c.Query("async") == "1",
	}
	if input.HeadRef == "" {
		input.HeadRef = "HEAD"
	}
	if input.Reviewer == "" {
		input.Reviewer = parentDetail.Review.Reviewer
	}
	diagnoser := h.diagnoserForRequest(c.Request)
	if input.Async {
		jobID := fmt.Sprintf("crjob-%d", time.Now().UnixNano())
		job := &codeReviewJob{
			ID:            jobID,
			ProjectID:     pid,
			Status:        "running",
			CurrentHeader: fmt.Sprintf("正在基于第 %d 轮审查发起复审（继承原基准提交与打回清单）…", max(1, parentDetail.Review.Round)),
			StartedAt:     time.Now().UTC(),
		}
		h.jobsMu.Lock()
		if h.jobs == nil {
			h.jobs = make(map[string]*codeReviewJob)
		}
		h.jobs[jobID] = job
		initialSnap := *job
		h.jobsMu.Unlock()

		go func(in codereview.RunAutomatedReviewInput, act string, diag codereview.BatchDiagnoser, j *codeReviewJob) {
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
			defer cancel()
			rec, runErr := h.svc.RunAutomatedReviewWithProgress(ctx, in, act, diag, func(completed, total int, hdr string) {
				h.jobsMu.Lock()
				j.CompletedBatches = completed
				j.TotalBatches = total
				j.CurrentHeader = hdr
				h.jobsMu.Unlock()
			})
			h.jobsMu.Lock()
			defer h.jobsMu.Unlock()
			if runErr != nil {
				j.Status = "failed"
				j.Error = runErr.Error()
				return
			}
			j.Status = "succeeded"
			j.CompletedBatches = rec.TotalParts
			j.TotalBatches = rec.TotalParts
			j.CurrentHeader = "复审完成"
			cp := rec
			j.Review = &cp
		}(input, actor, diagnoser, job)
		c.JSON(http.StatusAccepted, initialSnap)
		return
	}
	rec, runErr := h.svc.RunAutomatedReview(c.Request.Context(), input, actor, diagnoser)
	render(c, rec, runErr)
}

// GET /api/codereview/tmh-impact?projectId=...
// Quantifies the real value of TMH code-graph context injection by comparing
// historical reviews WITH TMH vs WITHOUT TMH across valid rate, false-positive rate,
// human missed bugs per review, average human review minutes, and first-round pass rate.
func (h *codeReviewHandlers) tmhImpactReport(c *gin.Context) {
	pid := strings.TrimSpace(c.Query("projectId"))
	var reviews []domain.CodeReviewRecord
	if authRequired() {
		if pid != "" {
			if !h.requireProjectReader(c, pid) {
				return
			}
			reviews = h.svc.ListReviews(pid, 500)
		} else {
			vis := h.visibleProjectIDSetForRequest(c.Request)
			for _, rec := range h.svc.ListReviews("", 500) {
				if vis[rec.ProjectID] {
					reviews = append(reviews, rec)
				}
			}
		}
	} else {
		reviews = h.svc.ListReviews(pid, 500)
	}

	type cohortStats struct {
		ReviewCount          int      `json:"reviewCount"`
		FeedbackReviews      int      `json:"feedbackReviews"`
		TotalBlocking        int      `json:"totalBlocking"`
		AvgBlockingPerReview float64  `json:"avgBlockingPerReview"`
		ValidFindings        int      `json:"validFindings"`
		FalsePositives       int      `json:"falsePositives"`
		ValidRate            *float64 `json:"validRate"`
		FalsePositiveRate    *float64 `json:"falsePositiveRate"`
		TotalHumanMissed     int      `json:"totalHumanMissed"`
		HumanMissedPerReview float64  `json:"humanMissedPerReview"`
		TotalHumanMinutes    int      `json:"totalHumanMinutes"`
		AvgHumanMinutes      *float64 `json:"avgHumanMinutes"`
		FirstPassRate        *float64 `json:"firstPassRate"`
	}

	computeCohort := func(list []domain.CodeReviewRecord) cohortStats {
		var st cohortStats
		st.ReviewCount = len(list)
		if len(list) == 0 {
			return st
		}
		round1Total, round1Pass := 0, 0
		for _, rec := range list {
			st.TotalBlocking += len(rec.Blocking)
			if rec.Round <= 1 {
				round1Total++
				if rec.Verdict == "pass" {
					round1Pass++
				}
			}
			det, err := h.svc.GetReview(rec.ID)
			if err != nil {
				continue
			}
			// Deduplicate latest feedback per actor for this review
			seenActor := map[string]bool{}
			hasFb := false
			for _, fb := range det.Feedback {
				if !fb.Current {
					continue
				}
				ak := strings.ToLower(strings.TrimSpace(fb.Actor))
				if ak != "" && seenActor[ak] {
					continue
				}
				if ak != "" {
					seenActor[ak] = true
				}
				hasFb = true
				st.TotalHumanMinutes += fb.Minutes
				st.TotalHumanMissed += len(fb.Missed)
				for _, j := range fb.Findings {
					switch strings.ToLower(j.Verdict) {
					case "valid":
						st.ValidFindings++
					case "false_positive":
						st.FalsePositives++
					}
				}
			}
			if hasFb {
				st.FeedbackReviews++
			}
		}
		round1 := func(v float64) float64 { return float64(int(v*10+0.5)) / 10 }
		st.AvgBlockingPerReview = round1(float64(st.TotalBlocking) / float64(st.ReviewCount))
		if assessed := st.ValidFindings + st.FalsePositives; assessed > 0 {
			vr := round1(float64(st.ValidFindings) / float64(assessed) * 100)
			fpr := round1(float64(st.FalsePositives) / float64(assessed) * 100)
			st.ValidRate = &vr
			st.FalsePositiveRate = &fpr
		}
		if st.FeedbackReviews > 0 {
			st.HumanMissedPerReview = round1(float64(st.TotalHumanMissed) / float64(st.FeedbackReviews))
			am := round1(float64(st.TotalHumanMinutes) / float64(st.FeedbackReviews))
			st.AvgHumanMinutes = &am
		}
		if round1Total > 0 {
			fp := round1(float64(round1Pass) / float64(round1Total) * 100)
			st.FirstPassRate = &fp
		}
		return st
	}

	var withList, withoutList []domain.CodeReviewRecord
	for _, rec := range reviews {
		if rec.TMHContextUsed {
			withList = append(withList, rec)
		} else {
			withoutList = append(withoutList, rec)
		}
	}
	withTMH := computeCohort(withList)
	withoutTMH := computeCohort(withoutList)

	const minSamplesPerCohort = 10
	sampleSufficient := withTMH.ReviewCount >= minSamplesPerCohort && withoutTMH.ReviewCount >= minSamplesPerCohort
	delta := map[string]any{}
	if sampleSufficient {
		if withTMH.ValidRate != nil && withoutTMH.ValidRate != nil {
			delta["validRateDiffPct"] = float64(int((*withTMH.ValidRate-*withoutTMH.ValidRate)*10+0.5)) / 10
		}
		if withTMH.AvgHumanMinutes != nil && withoutTMH.AvgHumanMinutes != nil && *withoutTMH.AvgHumanMinutes > 0 {
			saved := (*withoutTMH.AvgHumanMinutes - *withTMH.AvgHumanMinutes) / *withoutTMH.AvgHumanMinutes * 100
			delta["minutesSavedPct"] = float64(int(saved*10+0.5)) / 10
		}
		if withTMH.FeedbackReviews > 0 && withoutTMH.FeedbackReviews > 0 {
			delta["missedPerReviewDiff"] = float64(int((withTMH.HumanMissedPerReview-withoutTMH.HumanMissedPerReview)*10+0.5)) / 10
		}
	}

	c.JSON(http.StatusOK, gin.H{
		"ok":                  true,
		"projectId":           pid,
		"reportType":          "observational_history",
		"disclaimer":          "历史观察数据，非严格对照实验（不同项目或时间段可能存在差异）",
		"minSamplesPerCohort": minSamplesPerCohort,
		"totalReviews":        len(reviews),
		"sampleSufficient":    sampleSufficient,
		"withTMH":             withTMH,
		"withoutTMH":          withoutTMH,
		"delta":               delta,
	})
}

// GET /api/codereview/summary?projectId=...
func (h *codeReviewHandlers) summary(c *gin.Context) {
	pid := strings.TrimSpace(c.Query("projectId"))
	if authRequired() {
		if pid == "" {
			// Never expose cross-tenant feedback records when projectId is omitted.
			c.JSON(http.StatusOK, domain.CodeReviewFeedbackSummary{})
			return
		}
		if !h.requireProjectReader(c, pid) {
			return
		}
	}
	c.JSON(http.StatusOK, h.svc.FeedbackSummaryWithOptions(pid, authRequired()))
}

// GET /api/codereview/executors
func (h *codeReviewHandlers) executors(c *gin.Context) {
	isAdmin := !authRequired() || h.isPlatformAdmin(c.Request)
	host := ""
	if isAdmin {
		host, _ = os.Hostname()
	}
	execs := codereview.DetectExecutors()
	// Merge healthy CLIs reported by the current user's online Runner so
	// keyless control-plane Docker containers still surface Review 2.0 engines.
	if user, ok := h.requestUser(c.Request, true); ok && user != nil && h.repo != nil {
		for i := range execs {
			if execs[i].Available && execs[i].LoggedIn {
				continue
			}
			provider := codeReviewExecutorToProvider(execs[i].ID)
			if provider == "" {
				continue
			}
			if r := scheduleLoginRunner(h.repo, user.ID, provider); r.ID != "" {
				execs[i].Available = true
				execs[i].LoggedIn = true
				execs[i].AuthHint = "在线执行机器 " + r.Name
			}
		}
	}
	if !isAdmin {
		for i := range execs {
			execs[i].Path = ""
			execs[i].AuthHint = ""
		}
	}
	c.JSON(http.StatusOK, gin.H{
		"host":            host,
		"canPickDir":      isAdmin && runtime.GOOS == "darwin",
		"defaultExecutor": codereview.PickDefaultExecutor(execs),
		"executors":       execs,
	})
}

func codeReviewExecutorToProvider(id string) string {
	switch strings.ToLower(strings.TrimSpace(id)) {
	case "claude", "claude-code":
		return assistantEngineClaude
	case "codex":
		return assistantEngineCodex
	case "codebuddy":
		return assistantEngineCodeBuddy
	default:
		return ""
	}
}

type runnerFallbackBatchDiagnoser struct {
	local      codereview.BatchDiagnoser
	handlers   *codeReviewHandlers
	user       domain.User
	localExecs []codereview.ExecutorInfo
	runnerExec func(ctx context.Context, req codereview.BatchRequest) (string, error)
}

func (d *runnerFallbackBatchDiagnoser) canRunOnRunner() bool {
	if d.runnerExec != nil {
		return true
	}
	return d.handlers != nil && d.handlers.assistant != nil && d.handlers.repo != nil && d.user.ID > 0
}

func (d *runnerFallbackBatchDiagnoser) DefaultExecutor() string {
	if id := codereview.PickLoggedInExecutor(d.localExecs); id != "" {
		return id
	}
	if d.handlers != nil && d.handlers.repo != nil && d.user.ID > 0 {
		if r, eng := scheduleAnyLoginRunner(d.handlers.repo, d.user.ID, ""); r.ID != "" {
			switch eng {
			case assistantEngineClaude:
				return "claude"
			case assistantEngineCodex:
				return "codex"
			case assistantEngineCodeBuddy:
				return "codebuddy"
			}
		}
	}
	return ""
}

func (d *runnerFallbackBatchDiagnoser) runRunnerWithEngine(ctx context.Context, req codereview.BatchRequest, forcedEngine string) (string, string, error) {
	if d.runnerExec != nil {
		raw, err := d.runnerExec(ctx, req)
		return raw, req.Executor, err
	}
	preferred := strings.TrimSpace(forcedEngine)
	if preferred == "" {
		preferred = codeReviewExecutorToProvider(req.Executor)
	}
	var runner domain.Runner
	var engine string
	if strings.TrimSpace(forcedEngine) != "" {
		runner = scheduleLoginRunner(d.handlers.repo, d.user.ID, preferred)
		engine = preferred
	} else {
		runner, engine = scheduleAnyLoginRunner(d.handlers.repo, d.user.ID, preferred)
	}
	if runner.ID == "" {
		return "", "", fmt.Errorf("未检测到可用的代码审查执行器，请先连接本地执行机器")
	}
	root, err := os.MkdirTemp("", "agentflow-codereview-*")
	if err != nil {
		return "", engine, err
	}
	defer os.RemoveAll(root)
	modelID := engine + ":" + assistantDefaultModel
	if m := strings.TrimSpace(req.Model); m != "" && m != assistantDefaultModel && (preferred == "" || preferred == engine) {
		modelID = engine + ":" + m
	}
	sess := &AgentToolSession{
		ChatOwnerID:       d.user.ID,
		ChatSessionID:     fmt.Sprintf("cr-%d-%d", time.Now().UnixNano(), req.Index),
		ExecutionRunnerID: runner.ID,
		RuntimeMode:       domain.AssistantModePlatform,
		runnerLogin:       true,
	}
	raw, _, err := runAssistantCLI(ctx, assistantCLIRequest{
		Prompt:       req.Prompt,
		Model:        modelID,
		UserID:       d.user.ID,
		SessionRoot:  root,
		ReviewOnly:   true,
		RunnerLogin:  true,
		RemoteBinary: true,
		Execute:      d.handlers.assistant.conversationExecutor(sess, root),
	}, d.user, nil)
	return raw, engine, err
}

func (d *runnerFallbackBatchDiagnoser) runRunnerPrompt(ctx context.Context, req codereview.BatchRequest) (string, error) {
	raw, _, err := d.runRunnerWithEngine(ctx, req, "")
	return raw, err
}

func (d *runnerFallbackBatchDiagnoser) DiagnoseBatch(ctx context.Context, req codereview.BatchRequest) (codereview.BatchDiagnosis, error) {
	localReady := codereview.HasLoggedInLocalExecutor(d.localExecs, req.Executor)
	if localReady && d.local != nil {
		diag, err := d.local.DiagnoseBatch(ctx, req)
		if err == nil && (diag.Verdict == "pass" || diag.Verdict == "fail") {
			return diag, nil
		}
		if !d.canRunOnRunner() {
			return diag, err
		}
	}
	if !d.canRunOnRunner() {
		if d.local != nil {
			return d.local.DiagnoseBatch(ctx, req)
		}
		return codereview.BatchDiagnosis{Verdict: "unknown"}, fmt.Errorf("未检测到可用的代码审查执行器，请先连接本地执行机器")
	}
	runnerReq := req
	if !strings.Contains(runnerReq.Prompt, `"verdict"`) {
		runnerReq.Prompt = runnerReq.Prompt + "\n\n" + codereview.BatchJSONSchemaInstruction
	}
	raw, err := d.runRunnerPrompt(ctx, runnerReq)
	if err != nil {
		if localReady && d.local != nil {
			return d.local.DiagnoseBatch(ctx, req)
		}
		return codereview.BatchDiagnosis{Verdict: "unknown"}, err
	}
	return codereview.ParseBatchDiagnosis(raw)
}

func (d *runnerFallbackBatchDiagnoser) Synthesize(ctx context.Context, req codereview.BatchRequest) (string, error) {
	localReady := codereview.HasLoggedInLocalExecutor(d.localExecs, req.Executor)
	if localReady && d.local != nil {
		var raw string
		var err error
		if sr, ok := d.local.(codereview.SynthesisRunner); ok {
			raw, err = sr.Synthesize(ctx, req)
		} else {
			diag, derr := d.local.DiagnoseBatch(ctx, req)
			raw, err = diag.Text, derr
		}
		if err == nil && strings.TrimSpace(raw) != "" {
			return raw, nil
		}
		if !d.canRunOnRunner() {
			return raw, err
		}
	}
	if !d.canRunOnRunner() {
		if sr, ok := d.local.(codereview.SynthesisRunner); ok {
			return sr.Synthesize(ctx, req)
		}
		return "", fmt.Errorf("未检测到可用的代码审查执行器，请先连接本地执行机器")
	}
	// Reserve enough context budget so a secondary online engine can run if the primary stalls.
	primaryCtx := ctx
	var cancelPrimary context.CancelFunc
	if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) > 85*time.Second {
		primaryCtx, cancelPrimary = context.WithTimeout(ctx, 70*time.Second)
	}
	raw, usedEng, err := d.runRunnerWithEngine(primaryCtx, req, "")
	if cancelPrimary != nil {
		cancelPrimary()
	}
	if err == nil && strings.TrimSpace(raw) != "" {
		return raw, nil
	}
	if d.runnerExec == nil && ctx.Err() == nil && d.handlers != nil && d.handlers.repo != nil {
		for _, alt := range []string{assistantEngineClaude, assistantEngineCodex, assistantEngineCodeBuddy} {
			if alt == usedEng {
				continue
			}
			altRunner := scheduleLoginRunner(d.handlers.repo, d.user.ID, alt)
			if altRunner.ID == "" || altRunner.Status != domain.RunnerStatusOnline {
				continue
			}
			altRaw, _, altErr := d.runRunnerWithEngine(ctx, req, alt)
			if altErr == nil && strings.TrimSpace(altRaw) != "" {
				return altRaw, nil
			}
		}
	}
	return raw, err
}

func (h *codeReviewHandlers) diagnoserForRequest(r *http.Request) codereview.BatchDiagnoser {
	user, ok := h.requestUser(r, true)
	if !ok || user == nil || h.assistant == nil || h.repo == nil {
		return h.diagnoser
	}
	domainUser, found := h.repo.User(user.ID)
	if !found {
		return h.diagnoser
	}
	execs := codereview.DetectExecutors()
	return &runnerFallbackBatchDiagnoser{
		local:      h.diagnoser,
		handlers:   h,
		user:       domainUser,
		localExecs: execs,
	}
}

// POST /api/codereview/reviews/run
func (h *codeReviewHandlers) runAutomated(c *gin.Context) {
	var input codereview.RunAutomatedReviewInput
	if !decode(c, &input) {
		return
	}
	pid, ok := h.resolveAndAuthorizeProject(c, input.ProjectID, input.RepoPath, input.RunID, input.IssueID)
	if !ok {
		return
	}
	input.ProjectID = pid
	if strings.TrimSpace(input.RequirementContext) == "" {
		if strings.TrimSpace(input.IssueID) != "" {
			input.RequirementContext = h.issueRequirementContext(input.IssueID)
		} else {
			input.RequirementContext = h.projectRequirementDocContext(pid)
		}
	}
	if strings.TrimSpace(input.TeamExperienceContext) == "" {
		input.TeamExperienceContext = h.teamExperienceContext(pid)
	}
	if strings.TrimSpace(input.DefaultBranch) == "" && h.repo != nil && pid != "" {
		cleanRP := strings.TrimRight(strings.TrimSpace(input.RepoPath), "/")
		for _, rp := range h.repo.Repositories() {
			if rp.ProjectID == pid && strings.TrimSpace(rp.DefaultBranch) != "" {
				if cleanRP == "" || strings.TrimRight(strings.TrimSpace(rp.LocalPath), "/") == cleanRP {
					input.DefaultBranch = strings.TrimSpace(rp.DefaultBranch)
					break
				}
			}
		}
	}
	actor, _ := h.actor(c.Request)
	if actor == "" {
		actor = "anonymous"
	}
	diagnoser := h.diagnoserForRequest(c.Request)
	if input.Async || c.Query("async") == "1" {
		jobID := fmt.Sprintf("crjob-%d", time.Now().UnixNano())
		job := &codeReviewJob{
			ID:            jobID,
			ProjectID:     pid,
			Status:        "running",
			CurrentHeader: "正在读取仓库 Diff 与智能分批打包…",
			StartedAt:     time.Now().UTC(),
		}
		h.jobsMu.Lock()
		if h.jobs == nil {
			h.jobs = make(map[string]*codeReviewJob)
		}
		// Keep memory bounded to recent jobs.
		if len(h.jobs) > 100 {
			cutoff := time.Now().Add(-2 * time.Hour)
			for k, v := range h.jobs {
				if v.Status != "running" && v.StartedAt.Before(cutoff) {
					delete(h.jobs, k)
				}
			}
		}
		h.jobs[jobID] = job
		initialSnap := *job
		h.jobsMu.Unlock()

		go func(in codereview.RunAutomatedReviewInput, act string, j *codeReviewJob) {
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
			defer cancel()
			rec, err := h.svc.RunAutomatedReviewWithProgress(ctx, in, act, diagnoser, func(completed, total int, header string) {
				h.jobsMu.Lock()
				j.CompletedBatches = completed
				j.TotalBatches = total
				j.CurrentHeader = header
				h.jobsMu.Unlock()
			})
			h.jobsMu.Lock()
			defer h.jobsMu.Unlock()
			if err != nil {
				j.Status = "failed"
				j.Error = err.Error()
				return
			}
			j.Status = "succeeded"
			j.CompletedBatches = rec.TotalParts
			j.TotalBatches = rec.TotalParts
			j.CurrentHeader = "审查完成"
			cp := rec
			j.Review = &cp
		}(input, actor, job)

		c.JSON(http.StatusAccepted, initialSnap)
		return
	}
	rec, err := h.svc.RunAutomatedReview(c.Request.Context(), input, actor, diagnoser)
	render(c, rec, err)
}

// GET /api/codereview/jobs/:jobId
func (h *codeReviewHandlers) getJob(c *gin.Context) {
	id := strings.TrimSpace(c.Param("jobId"))
	h.jobsMu.Lock()
	j, ok := h.jobs[id]
	if !ok {
		h.jobsMu.Unlock()
		c.JSON(http.StatusNotFound, gin.H{"error": "审查任务不存在或已过期"})
		return
	}
	snap := *j
	snap.ElapsedSec = int(time.Since(j.StartedAt).Seconds())
	h.jobsMu.Unlock()

	if authRequired() && snap.ProjectID != "" && !h.requireProjectReader(c, snap.ProjectID) {
		return
	}
	c.JSON(http.StatusOK, snap)
}

func isAuthorOrWriterActor(r domain.CodeReviewRecord, actor string) bool {
	a := strings.TrimSpace(actor)
	if a == "" {
		return false
	}
	return strings.EqualFold(a, strings.TrimSpace(r.CreatedBy)) || strings.EqualFold(a, strings.TrimSpace(r.Writer))
}

func isQualifyingSignoff(r domain.CodeReviewRecord, fb domain.CodeReviewFeedback, enforcePeerReview bool) bool {
	if !fb.Current {
		return false
	}
	if enforcePeerReview && isAuthorOrWriterActor(r, fb.Actor) {
		return false
	}
	return true
}

func buildReviewPREvidenceBody(detail codereview.ReviewDetail, enforcePeerReview bool) string {
	r := detail.Review
	var b strings.Builder
	b.WriteString("## Webuddy 代码审查与人工签收凭证\n\n")
	verdictLabel := "待核实 (unknown)"
	switch r.Verdict {
	case "pass":
		verdictLabel = "通过 (pass)"
	case "fail":
		verdictLabel = "阻断 (fail · 所有阻断项均已人工核实为误报)"
	}
	sourceLabel := "AI 独立分批审查"
	if r.Source == "manual" {
		sourceLabel = "手动录入审查"
	}
	execLabel := "手动录入 / 同执行器（非独立 AI 执行器）"
	if r.DifferentExecutor && r.Source != "manual" {
		execLabel = fmt.Sprintf("Writer `%s` ≠ Reviewer `%s`（独立执行器）", r.Writer, r.Reviewer)
	}
	fmt.Fprintf(&b, "- **审查结论**：%s\n", verdictLabel)
	fmt.Fprintf(&b, "- **审查来源**：%s（共 %d 批）\n", sourceLabel, r.TotalParts)
	fmt.Fprintf(&b, "- **独立性校验**：%s\n", execLabel)
	if r.IssueID != "" {
		fmt.Fprintf(&b, "- **关联需求**：`%s`\n", r.IssueID)
	}
	if r.RunID != "" {
		fmt.Fprintf(&b, "- **关联运行**：`%s`\n", r.RunID)
	}
	fmt.Fprintf(&b, "- **Diff SHA256**：`%s`\n", r.DiffSHA256)
	fmt.Fprintf(&b, "- **凭证指纹 (Binding)**：`%s`\n", r.Binding)
	var qualifying []domain.CodeReviewFeedback
	var selfNotes []domain.CodeReviewFeedback
	for _, fb := range detail.Feedback {
		if !fb.Current {
			continue
		}
		if isQualifyingSignoff(r, fb, enforcePeerReview) {
			qualifying = append(qualifying, fb)
		} else {
			selfNotes = append(selfNotes, fb)
		}
	}
	for _, fb := range qualifying {
		roleLabel := "复核人"
		if enforcePeerReview {
			roleLabel = "独立同伴复核"
		}
		fmt.Fprintf(&b, "- **人工复核签收**：`%s`（%s，耗时 %d 分钟，%s）\n", fb.Actor, roleLabel, fb.Minutes, fb.CreatedAt.UTC().Format(time.RFC3339))
		if strings.TrimSpace(fb.Note) != "" {
			fmt.Fprintf(&b, "- **复核说明**：%s\n", strings.TrimSpace(fb.Note))
		}
	}
	if len(selfNotes) > 0 {
		b.WriteString("- **作者自查备注（非放行签收）**：\n")
		for _, fb := range selfNotes {
			fmt.Fprintf(&b, "  - `%s`（耗时 %d 分钟，%s）：%s\n", fb.Actor, fb.Minutes, fb.CreatedAt.UTC().Format(time.RFC3339), strings.TrimSpace(fb.Note))
		}
	}
	if len(r.Blocking) > 0 {
		b.WriteString("\n### 审查阻断项记录\n")
		for i, item := range r.Blocking {
			fmt.Fprintf(&b, "%d. %s\n", i+1, item)
		}
	}
	return b.String()
}

// reviewGateEvaluation is the single source of truth shared across deliveryGateDecision,
// DeliveryEvidenceCard, ReviewReworkBrief, and MCP v2 review_get.
type reviewGateEvaluation struct {
	State                    string   `json:"state"` // superseded | stale | changes_requested | approved | awaiting_signoff
	GatePassed               bool     `json:"gatePassed"`
	Stale                    bool     `json:"stale"`
	Reason                   string   `json:"reason"`
	HasQualifyingPeerSignoff bool     `json:"hasQualifyingPeerSignoff"`
	RejectedBy               string   `json:"rejectedBy,omitempty"`
	RejectReason             string   `json:"rejectReason,omitempty"`
	ReworkItems              []string `json:"reworkItems,omitempty"`
	HumanMissed              []string `json:"humanMissed,omitempty"`
}

func (h *codeReviewHandlers) peerReviewRequiredForProject(projectID string) (bool, int) {
	if !authRequired() {
		return false, 1
	}
	pid := strings.TrimSpace(projectID)
	tid := DefaultTenantID
	if pid != "" {
		tid = defaultTenantStore.projectTenant(pid)
	}
	seen := map[int64]struct{}{}
	countUser := func(uid int64) {
		if uid <= 0 {
			return
		}
		if h.repo != nil {
			if u, ok := h.repo.User(uid); ok && h.isUserDisabled(u.ID, u.LoginName) {
				return
			}
		}
		seen[uid] = struct{}{}
	}

	tn, ok := defaultTenantStore.getTenant(tid)
	if ok {
		if tn.OwnerID > 0 {
			countUser(tn.OwnerID)
		}
		for _, m := range tn.Members {
			if strings.EqualFold(strings.TrimSpace(m.Role), "viewer") {
				continue
			}
			countUser(m.UserID)
		}
	}
	if pid != "" && h.repo != nil {
		if proj, pok := h.repo.Project(pid); pok {
			if proj.OwnerID > 0 {
				countUser(proj.OwnerID)
			}
			for _, m := range proj.Members {
				rl := strings.ToLower(strings.TrimSpace(m.Role))
				if rl == "viewer" || rl == "reporter" {
					continue
				}
				countUser(m.UserID)
			}
		}
	}
	if len(seen) == 0 && h.repo != nil {
		for _, u := range h.repo.Users() {
			if h.isUserDisabled(u.ID, u.LoginName) {
				continue
			}
			seen[u.ID] = struct{}{}
		}
	}
	writable := len(seen)
	if writable <= 0 {
		writable = 1
	}
	return writable >= 2, writable
}

func (h *codeReviewHandlers) resolveDeliveryTarget(ctx context.Context, r domain.CodeReviewRecord, overrideTarget, overrideSource string) (remoteProject, remoteProvider, sourceBranch, targetBranch string, forgeRepo *gitForgeRepo) {
	pid := strings.TrimSpace(r.ProjectID)
	targetBranch = strings.TrimSpace(overrideTarget)
	revRepoClean := strings.TrimRight(strings.TrimSpace(r.RepoPath), "/")
	var matchedRepo domain.Repository
	var matchedForge gitForgeRepo
	var hasMatchedRepo bool
	if h.repo != nil && pid != "" {
		for _, repoItem := range h.repo.Repositories() {
			if repoItem.ProjectID != pid {
				continue
			}
			fr, okForge := parseForgeRepoFromRepository(repoItem)
			if !okForge && strings.TrimSpace(repoItem.GongfengProjectID) == "" {
				continue
			}
			localClean := strings.TrimRight(strings.TrimSpace(repoItem.LocalPath), "/")
			mirrorClean := strings.TrimRight(remoteMirrorDirForRepo(repoItem), "/")
			exactMatch := revRepoClean != "" && (localClean == revRepoClean || (mirrorClean != "" && mirrorClean == revRepoClean))
			if exactMatch {
				matchedRepo = repoItem
				if okForge {
					matchedForge = fr
				}
				hasMatchedRepo = true
				break
			}
			if !hasMatchedRepo {
				matchedRepo = repoItem
				if okForge {
					matchedForge = fr
				}
				hasMatchedRepo = true
			}
		}
	}
	if hasMatchedRepo {
		if targetBranch == "" && strings.TrimSpace(matchedRepo.DefaultBranch) != "" {
			targetBranch = strings.TrimSpace(matchedRepo.DefaultBranch)
		}
		if matchedForge.Provider != "" {
			forgeRepo = &matchedForge
			remoteProvider = matchedForge.Provider
			remoteProject = firstNonEmpty(strings.TrimSpace(matchedRepo.GongfengProjectID), matchedForge.FullPath)
		} else {
			remoteProject = strings.TrimSpace(matchedRepo.GongfengProjectID)
			if remoteProject != "" {
				remoteProvider = "git"
			}
		}
	}
	if targetBranch == "" {
		targetBranch = "main"
	}

	sourceBranch = strings.TrimSpace(overrideSource)
	if sourceBranch == "" && r.RunID != "" && h.repo != nil {
		if run, ok := h.repo.Run(r.RunID); ok && strings.TrimSpace(run.Repository.WorkBranch) != "" {
			sourceBranch = strings.TrimSpace(run.Repository.WorkBranch)
		}
	}
	if sourceBranch == "" && revRepoClean != "" {
		if out, gerr := exec.CommandContext(ctx, "git", "-C", revRepoClean, "symbolic-ref", "--short", "HEAD").Output(); gerr == nil {
			cand := strings.TrimSpace(string(out))
			if cand != "" && cand != targetBranch && cand != "main" && cand != "master" {
				sourceBranch = cand
			}
		}
	}
	return remoteProject, remoteProvider, sourceBranch, targetBranch, forgeRepo
}

func (h *codeReviewHandlers) buildDeliveryContext(ctx context.Context, detail codereview.ReviewDetail) *codereview.ReviewDeliveryContext {
	r := detail.Review
	ev := h.evaluateReviewState(ctx, detail, false)
	peerReq, writableCnt := h.peerReviewRequiredForProject(r.ProjectID)
	remoteProject, remoteProvider, srcBranch, targetBranch, forgeRepo := h.resolveDeliveryTarget(ctx, r, "", "")
	deliveryMode := "patch_only"
	if forgeRepo != nil {
		switch forgeRepo.Provider {
		case "github", "gongfeng", "git":
			if remoteProject != "" && h.sync != nil {
				deliveryMode = "remote_pr"
			}
		default:
			deliveryMode = "remote_pr"
		}
	} else if remoteProject != "" && h.sync != nil {
		deliveryMode = "remote_pr"
	}
	isMerged := r.MergedAt != nil
	isSuperseded := strings.TrimSpace(r.SupersededBy) != ""
	ready := ev.GatePassed && !ev.Stale && !isSuperseded
	return &codereview.ReviewDeliveryContext{
		GatePassed:           ev.GatePassed,
		GateState:            ev.State,
		GateReason:           ev.Reason,
		HasQualifyingSignoff: ev.HasQualifyingPeerSignoff,
		SoloMode:             !peerReq,
		WritableMembers:      writableCnt,
		DeliveryMode:         deliveryMode,
		RemoteProject:        remoteProject,
		RemoteProvider:       remoteProvider,
		SourceBranch:         srcBranch,
		TargetBranch:         targetBranch,
		DeliveredPR:          strings.TrimSpace(r.DeliveredPR),
		CanDeliverPR:         ready && !isMerged && deliveryMode == "remote_pr",
		CanMergePR:           ready && !isMerged && deliveryMode == "remote_pr",
		CanExportPatch:       ready,
	}
}

func (h *codeReviewHandlers) evaluateReviewState(ctx context.Context, detail codereview.ReviewDetail, live ...bool) reviewGateEvaluation {
	r := detail.Review
	if strings.TrimSpace(r.SupersededBy) != "" {
		return reviewGateEvaluation{
			State:      "superseded",
			GatePassed: false,
			Reason:     fmt.Sprintf("当前审查已被更新的复审记录（%s）取代，请以最新一轮审查为准。", r.SupersededBy),
		}
	}
	check := func(c context.Context, rec domain.CodeReviewRecord) (bool, string) {
		st, _, _, rsn := h.svc.VerifyFreshnessWithExemption(c, rec)
		return st, rsn
	}
	if len(live) > 0 && !live[0] {
		check = h.svc.VerifyFreshnessCached
	}
	isStale, staleReason := detail.Stale, detail.StaleReason
	if len(live) == 0 || live[0] || !detail.FreshnessChecked {
		isStale, staleReason = check(ctx, r)
	}
	if isStale {
		return reviewGateEvaluation{
			State:      "stale",
			GatePassed: false,
			Stale:      true,
			Reason:     staleReason,
		}
	}

	enforcePeerReview, _ := h.peerReviewRequiredForProject(r.ProjectID)
	// Group current decisive feedbacks by actor (rows are ordered DESC by created_at; first seen is latest).
	// Comment-only feedbacks are skipped so a follow-up comment NEVER overwrites a prior request_changes or approve!
	latestByActor := make(map[string]domain.CodeReviewFeedback)
	var latestList []domain.CodeReviewFeedback
	for _, fb := range detail.Feedback {
		if !fb.Current {
			continue
		}
		fb.Decision = codereview.NormalizeFeedbackDecision(fb)
		if fb.Decision == "comment" {
			continue
		}
		ak := strings.ToLower(strings.TrimSpace(fb.Actor))
		if ak == "" {
			ak = fb.ID
		}
		if _, exists := latestByActor[ak]; exists {
			continue
		}
		latestByActor[ak] = fb
		latestList = append(latestList, fb)
	}

	isBlockingCleared := func(fb domain.CodeReviewFeedback) (bool, string) {
		judgments := make(map[string]domain.CodeReviewFindingJudgment, len(fb.Findings))
		for _, f := range fb.Findings {
			judgments[f.ID] = f
		}
		for i := range r.Blocking {
			fid := fmt.Sprintf("blocking:%d", i)
			j, exists := judgments[fid]
			if !exists {
				return false, "存在未逐项核实的阻断项，已拦截交付。所有阻断项必须全部确认为误报或修复后重新审查。"
			}
			if strings.EqualFold(j.Verdict, "valid") {
				return false, "人工复核已确认存在有效阻断项，已拦截交付。请先修复阻断项并重新发起代码审查。"
			}
			if !strings.EqualFold(j.Verdict, "false_positive") {
				return false, "阻断项仍处于「待核实」状态，不能放行交付。请修复阻断项并重新审查，或逐项明确判定为误报并填写依据。"
			}
		}
		return true, ""
	}

	hasAnySignoff := false
	hasQualifyingSignoff := false
	allBlockingClearedByQualifying := false
	var blockingClearErr string
	rejectedBy := ""
	rejectReason := ""
	var humanMissed []string
	var reworkItems []string
	seenRework := map[string]bool{}
	addRework := func(item string) {
		t := strings.TrimSpace(item)
		if t != "" && !seenRework[t] {
			seenRework[t] = true
			reworkItems = append(reworkItems, t)
		}
	}

	for _, fb := range latestList {
		dec := codereview.NormalizeFeedbackDecision(fb)
		isSelf := enforcePeerReview && isAuthorOrWriterActor(r, fb.Actor)

		// Collect confirmed valid blocking items and human-reported missed issues
		hasValidBlocker := false
		for _, f := range fb.Findings {
			if strings.HasPrefix(f.ID, "blocking:") && strings.EqualFold(f.Verdict, "valid") {
				hasValidBlocker = true
				var idx int
				if _, err := fmt.Sscanf(f.ID, "blocking:%d", &idx); err == nil && idx >= 0 && idx < len(r.Blocking) {
					addRework(r.Blocking[idx])
				}
			}
		}
		for _, m := range fb.Missed {
			mt := strings.TrimSpace(m)
			if mt != "" {
				humanMissed = append(humanMissed, mt)
				addRework("[人工遗漏] " + mt)
			}
		}

		// Any explicit request_changes, confirmed valid blocker, or human missed bug blocks delivery
		if dec == "request_changes" || hasValidBlocker || len(fb.Missed) > 0 {
			if rejectedBy == "" {
				rejectedBy = fb.Actor
				rejectReason = strings.TrimSpace(fb.Note)
			}
			if strings.TrimSpace(fb.Note) != "" && len(fb.Missed) == 0 && !hasValidBlocker {
				addRework("[打回说明] " + strings.TrimSpace(fb.Note))
			}
			continue
		}
		if dec == "comment" {
			// Comment-only feedback never grants signoff and never blocks.
			continue
		}

		// dec == "approve"
		hasAnySignoff = true
		if isSelf {
			continue
		}
		if len(r.Blocking) == 0 {
			hasQualifyingSignoff = true
			allBlockingClearedByQualifying = true
		} else {
			cleared, errMsg := isBlockingCleared(fb)
			if cleared {
				hasQualifyingSignoff = true
				allBlockingClearedByQualifying = true
			} else if blockingClearErr == "" {
				blockingClearErr = errMsg
			}
		}
	}

	// If rejected by human (explicit request_changes, missed bug, or confirmed valid blocker), block immediately!
	if rejectedBy != "" {
		reason := fmt.Sprintf("已被 %s 打回修改，等待返工后发起新一轮复审。", rejectedBy)
		if rejectReason != "" {
			reason = fmt.Sprintf("已被 %s 打回修改：%s", rejectedBy, rejectReason)
		}
		return reviewGateEvaluation{
			State:                    "changes_requested",
			GatePassed:               false,
			Reason:                   reason,
			HasQualifyingPeerSignoff: false,
			RejectedBy:               rejectedBy,
			RejectReason:             rejectReason,
			ReworkItems:              reworkItems,
			HumanMissed:              humanMissed,
		}
	}

	if strings.TrimSpace(r.RepoPath) == "" || strings.TrimSpace(r.BaseCommit) == "" || strings.TrimSpace(r.BaseCommit) == "manual-diff" || strings.TrimSpace(r.HeadCommit) == "" {
		return reviewGateEvaluation{
			State:                    "awaiting_signoff",
			GatePassed:               false,
			Reason:                   "纯文本 Diff（manual-diff）或未绑定完整仓库提交（缺少 baseCommit/headCommit）的审查记录仅作参考不可直接交付，请基于仓库提交发起审查。",
			HasQualifyingPeerSignoff: hasQualifyingSignoff,
		}
	}

	if r.Verdict == "fail" || len(r.Blocking) > 0 {
		for _, b := range r.Blocking {
			addRework(b)
		}
		if !hasQualifyingSignoff {
			msg := "当前代码审查存在阻断项，需要团队内其他成员完成人工复核签收（作者不可自签放行）。"
			if !hasAnySignoff {
				msg = "当前代码审查存在阻断项且尚未完成人工复核签收，已拦截交付。请先修复阻断项，或由其他成员逐项核实后再发起交付。"
			}
			return reviewGateEvaluation{
				State:                    "awaiting_signoff",
				GatePassed:               false,
				Reason:                   msg,
				HasQualifyingPeerSignoff: false,
				ReworkItems:              reworkItems,
			}
		}
		if !allBlockingClearedByQualifying {
			if blockingClearErr == "" {
				blockingClearErr = "阻断项仍未解决或处于待核实状态，已拦截交付。"
			}
			return reviewGateEvaluation{
				State:                    "awaiting_signoff",
				GatePassed:               false,
				Reason:                   blockingClearErr,
				HasQualifyingPeerSignoff: false,
				ReworkItems:              reworkItems,
			}
		}
	}

	if strings.EqualFold(strings.TrimSpace(r.Source), "manual") && !hasQualifyingSignoff {
		return reviewGateEvaluation{
			State:                    "awaiting_signoff",
			GatePassed:               false,
			Reason:                   "手动录入的审查记录不可自动放行，必须由团队内非作者成员完成人工复核签收后方可交付。",
			HasQualifyingPeerSignoff: false,
		}
	}
	if !strings.EqualFold(strings.TrimSpace(r.Source), "manual") && (!r.Complete || len(r.Uncovered) > 0 || r.Verdict == "unknown") && !hasQualifyingSignoff {
		return reviewGateEvaluation{
			State:                    "awaiting_signoff",
			GatePassed:               false,
			Reason:                   "当前 AI 审查尚未完整覆盖全部变更或结论为待核实（unknown），已拦截交付。请重新运行完整审查或由同伴人工复核签收。",
			HasQualifyingPeerSignoff: false,
		}
	}
	if r.Verdict != "pass" && !hasQualifyingSignoff {
		msg := "作者不能自行签收放行自己提交的代码审查，请由团队内其他成员完成人工复核签收。"
		if !hasAnySignoff {
			msg = "当前代码审查尚未通过或未完成人工复核签收，已拦截交付。请先完成独立 AI 审查，或在本页提交人工复核反馈后再发起交付。"
		}
		return reviewGateEvaluation{
			State:                    "awaiting_signoff",
			GatePassed:               false,
			Reason:                   msg,
			HasQualifyingPeerSignoff: false,
		}
	}
	if hasQualifyingSignoff {
		reason := "人工复核签收通过（单人空间模式）"
		if enforcePeerReview {
			reason = "同行人工复核签收通过"
		}
		return reviewGateEvaluation{
			State:                    "approved",
			GatePassed:               true,
			Reason:                   reason,
			HasQualifyingPeerSignoff: true,
		}
	}
	return reviewGateEvaluation{
		State:                    "awaiting_signoff",
		GatePassed:               true,
		Reason:                   "AI 完整覆盖审查通过",
		HasQualifyingPeerSignoff: false,
	}
}

// deliveryGateDecision is the single source of truth shared by deliver-pr,
// exportPatch, and DeliveryEvidenceCard so external PR receipts never diverge
// from the actual delivery gate.
func (h *codeReviewHandlers) deliveryGateDecision(ctx context.Context, detail codereview.ReviewDetail) (ok bool, stale bool, reason string) {
	ev := h.evaluateReviewState(ctx, detail)
	return ev.GatePassed, ev.Stale, ev.Reason
}

func (h *codeReviewHandlers) evaluateDeliveryGate(c *gin.Context, detail codereview.ReviewDetail) bool {
	ok, stale, reason := h.deliveryGateDecision(c.Request.Context(), detail)
	if !ok {
		payload := gin.H{"error": reason, "blocked": true}
		if stale {
			payload["stale"] = true
		}
		c.JSON(http.StatusConflict, payload)
		return false
	}
	return true
}

// POST /api/codereview/reviews/:id/deliver-pr
// Enforces the code-review blocking gate, attaches review + signoff evidence,
// and creates a remote PR/MR (without auto-merging) or returns patch_only mode
// for archive/local-only repositories without a configured remote.
func (h *codeReviewHandlers) deliverPR(c *gin.Context) {
	if d, err := h.svc.GetReview(c.Param("id")); err == nil {
		h.svc.InvalidateFreshness(d.Review.ID, d.Review.RepoPath)
		defer h.svc.InvalidateFreshness(d.Review.ID, d.Review.RepoPath)
	}
	id := strings.TrimSpace(c.Param("id"))
	detail, err := h.svc.GetReview(id)
	if err != nil {
		render(c, detail, err)
		return
	}
	pid := strings.TrimSpace(detail.Review.ProjectID)
	if authRequired() {
		if pid == "" {
			c.JSON(http.StatusForbidden, gin.H{"error": "无权操作未归属项目的审查记录"})
			return
		}
		if !h.requireProjectWriter(c, pid) {
			return
		}
	}

	var input struct {
		SourceBranch string `json:"sourceBranch"`
		TargetBranch string `json:"targetBranch"`
		Title        string `json:"title"`
	}
	_ = c.ShouldBindJSON(&input)

	if !h.evaluateDeliveryGate(c, detail) {
		return
	}

	enforcePeer, _ := h.peerReviewRequiredForProject(detail.Review.ProjectID)
	desc := buildReviewPREvidenceBody(detail, enforcePeer)
	title := strings.TrimSpace(input.Title)
	if title == "" {
		title = strings.TrimSpace(detail.Review.Title)
	}
	if title == "" {
		title = "Webuddy 交付变更"
	}

	remoteProject, _, srcBranch, defaultTarget, forgeRepo := h.resolveDeliveryTarget(c.Request.Context(), detail.Review, input.TargetBranch, input.SourceBranch)
	useForgeDirect := forgeRepo != nil && forgeRepo.Provider != "" && forgeRepo.Provider != "github" && forgeRepo.Provider != "gongfeng" && forgeRepo.Provider != "git"

	// Graceful fallback for local/archive-imported repositories with no remote.
	if !useForgeDirect && (remoteProject == "" || h.sync == nil) {
		c.JSON(http.StatusOK, gin.H{
			"mode":        "patch_only",
			"patchUrl":    "/api/codereview/reviews/" + id + "/patch",
			"description": desc,
			"message":     "当前项目为本地/压缩包导入仓库（未绑定 GitHub/Gitea/GitBucket/GitLab/Bitbucket/工蜂远端），已生成带审查与签收凭证的交付 Patch，可直接一键下载交付。",
		})
		return
	}

	if srcBranch == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请填写要提交 PR 的源分支名（例如 feature/...）"})
		return
	}
	if okBranch, branchReason := h.svc.VerifyBranchHead(c.Request.Context(), detail.Review, srcBranch); !okBranch {
		c.JSON(http.StatusConflict, gin.H{"error": branchReason, "blocked": true})
		return
	}

	var mr domain.DeliveryMR
	var prErr error
	if useForgeDirect {
		gitUser, gitToken := h.resolveForgeCredForReview(c, pid, forgeRepo.Host)
		if strings.TrimSpace(gitToken) == "" {
			c.JSON(http.StatusBadRequest, gin.H{"error": fmt.Sprintf("未找到远端 Git 仓库 (%s) 的访问令牌，请在「个人配置 -> Git 配置」添加对应主机的个人访问令牌 (PAT)", forgeRepo.Host)})
			return
		}
		if pushErr := ensureBranchPushedToOrigin(c.Request.Context(), detail.Review.RepoPath, forgeRepo.CloneURL, gitUser, gitToken, srcBranch); pushErr != nil {
			c.JSON(http.StatusBadGateway, gin.H{"error": pushErr.Error()})
			return
		}
		mr, prErr = forgeCreateOrFindPR(c.Request.Context(), *forgeRepo, gitUser, gitToken, srcBranch, defaultTarget, title, desc)
	} else {
		mr, prErr = h.sync.CreateBranchPRForProject(pid, remoteProject, srcBranch, defaultTarget, title, desc)
	}
	if prErr != nil {
		c.JSON(http.StatusBadGateway, gin.H{"error": "创建远端 PR/MR 失败: " + prErr.Error()})
		return
	}
	prRef := strings.TrimSpace(mr.URL)
	if prRef == "" && mr.IID > 0 {
		prRef = fmt.Sprintf("%s#%d", mr.Project, mr.IID)
	}
	if prRef != "" {
		updatedRec := detail.Review
		updatedRec.DeliveredPR = prRef
		_ = h.repo.PutCodeReview(updatedRec)
		if updatedRec.IssueID != "" {
			_, _ = h.repo.PatchIssue(updatedRec.IssueID, func(iss *domain.Issue) error {
				iss.DeliveryMRURL = prRef
				if strings.ToLower(strings.TrimSpace(iss.Status)) == "in_progress" {
					iss.Status = "review"
				}
				return nil
			})
		}
	}
	c.JSON(http.StatusOK, gin.H{
		"mode":        "pr_created",
		"mr":          mr,
		"deliveredPr": prRef,
		"description": desc,
		"message":     "已创建/更新 PR/MR（未自动合并），并附带 Webuddy 代码审查与人工签收凭证。",
	})
}

func (h *codeReviewHandlers) resolveForgeCredForReview(c *gin.Context, projectID, host string) (string, string) {
	var candidates []int64
	if u, ok := h.requestUser(c.Request, true); ok && u != nil && u.ID > 0 {
		candidates = append(candidates, u.ID)
	}
	if h.repo != nil && strings.TrimSpace(projectID) != "" {
		if proj, ok := h.repo.Project(strings.TrimSpace(projectID)); ok && proj.OwnerID > 0 {
			candidates = append(candidates, proj.OwnerID)
		}
	}
	return h.deps.resolveForgeCred(c.Request.Context(), host, candidates...)
}

// POST /api/codereview/reviews/:id/merge-pr
// Human-only gated PR merge: verifies human caller, delivery gate pass, and branch HEAD
// match before merging the PR on GitHub/Gitea/GitBucket/GitLab/Bitbucket/Gongfeng and closing the linked Issue.
func (h *codeReviewHandlers) mergePR(c *gin.Context) {
	if d, err := h.svc.GetReview(c.Param("id")); err == nil {
		h.svc.InvalidateFreshness(d.Review.ID, d.Review.RepoPath)
		defer h.svc.InvalidateFreshness(d.Review.ID, d.Review.RepoPath)
	}
	id := strings.TrimSpace(c.Param("id"))
	detail, err := h.svc.GetReview(id)
	if err != nil {
		render(c, detail, err)
		return
	}
	_, isHuman := h.actor(c.Request)
	if !isHuman || c.GetHeader("X-Webuddy-Executor") != "" || strings.HasPrefix(strings.ToLower(strings.TrimSpace(c.GetHeader("Authorization"))), "bearer ") {
		c.JSON(http.StatusForbidden, gin.H{"error": "PR 合并必须由团队成员人工触发，外部 Agent / API Token 无权自动合并代码"})
		return
	}
	pid := strings.TrimSpace(detail.Review.ProjectID)
	if authRequired() {
		if pid == "" || !h.requireProjectWriter(c, pid) {
			return
		}
	}
	var input struct {
		SourceBranch string `json:"sourceBranch"`
		TargetBranch string `json:"targetBranch"`
		Title        string `json:"title"`
	}
	_ = c.ShouldBindJSON(&input)
	if !h.evaluateDeliveryGate(c, detail) {
		return
	}
	remoteProject, _, srcBranch, defaultTarget, forgeRepo := h.resolveDeliveryTarget(c.Request.Context(), detail.Review, input.TargetBranch, input.SourceBranch)
	useForgeDirect := forgeRepo != nil && forgeRepo.Provider != "" && forgeRepo.Provider != "github" && forgeRepo.Provider != "gongfeng" && forgeRepo.Provider != "git"
	if !useForgeDirect && (remoteProject == "" || h.sync == nil) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "当前项目未绑定远端 Git 仓库（GitHub/Gitea/GitBucket/GitLab/Bitbucket/工蜂），无法执行远端 PR 合并"})
		return
	}
	if srcBranch == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请指定要合并的源分支名"})
		return
	}
	if okBranch, branchReason := h.svc.VerifyBranchHead(c.Request.Context(), detail.Review, srcBranch); !okBranch {
		c.JSON(http.StatusConflict, gin.H{"error": branchReason, "blocked": true})
		return
	}
	enforcePeer, _ := h.peerReviewRequiredForProject(detail.Review.ProjectID)
	desc := buildReviewPREvidenceBody(detail, enforcePeer)
	title := strings.TrimSpace(input.Title)
	if title == "" {
		title = strings.TrimSpace(detail.Review.Title)
	}
	var mrURL string
	var merr error
	if useForgeDirect {
		gitUser, gitToken := h.resolveForgeCredForReview(c, pid, forgeRepo.Host)
		if strings.TrimSpace(gitToken) == "" {
			c.JSON(http.StatusBadRequest, gin.H{"error": fmt.Sprintf("未找到远端 Git 仓库 (%s) 的访问令牌，请在「个人配置 -> Git 配置」添加对应主机的个人访问令牌 (PAT)", forgeRepo.Host)})
			return
		}
		if pushErr := ensureBranchPushedToOrigin(c.Request.Context(), detail.Review.RepoPath, forgeRepo.CloneURL, gitUser, gitToken, srcBranch); pushErr != nil {
			c.JSON(http.StatusBadGateway, gin.H{"error": pushErr.Error()})
			return
		}
		mrURL, merr = forgeMergePR(c.Request.Context(), *forgeRepo, gitUser, gitToken, srcBranch, defaultTarget, title, desc)
	} else {
		mrURL, merr = h.sync.EnsureAndMergeBranchMR(remoteProject, srcBranch, defaultTarget, title, desc)
	}
	if merr != nil {
		c.JSON(http.StatusBadGateway, gin.H{"error": "合并远端 PR/MR 失败: " + merr.Error()})
		return
	}
	updatedRec := detail.Review
	mergedNow := time.Now().UTC()
	updatedRec.MergedAt = &mergedNow
	if strings.TrimSpace(mrURL) != "" {
		updatedRec.DeliveredPR = strings.TrimSpace(mrURL)
	}
	_ = h.repo.PutCodeReview(updatedRec)
	issueClosed := false
	if updatedRec.IssueID != "" && h.repo != nil {
		if derr := h.repo.MarkIssueDelivered(updatedRec.IssueID, strings.TrimSpace(mrURL), time.Now().UTC()); derr == nil {
			issueClosed = true
		}
	}
	c.JSON(http.StatusOK, gin.H{
		"ok":          true,
		"merged":      true,
		"mrUrl":       strings.TrimSpace(mrURL),
		"issueId":     updatedRec.IssueID,
		"issueClosed": issueClosed,
		"message":     "PR/MR 已合入主线，关联需求已自动完结交付。",
	})
}

// POST /api/codereview/reviews/:id/complete
// Human-only gated completion for local / archive-imported repositories without a remote Git PR:
// verifies human caller and delivery gate pass, marks the review delivered/merged, and closes any linked Issue.
func (h *codeReviewHandlers) completeLocalDelivery(c *gin.Context) {
	if d, err := h.svc.GetReview(c.Param("id")); err == nil {
		h.svc.InvalidateFreshness(d.Review.ID, d.Review.RepoPath)
		defer h.svc.InvalidateFreshness(d.Review.ID, d.Review.RepoPath)
	}
	id := strings.TrimSpace(c.Param("id"))
	detail, err := h.svc.GetReview(id)
	if err != nil {
		render(c, detail, err)
		return
	}
	_, isHuman := h.actor(c.Request)
	if !isHuman || c.GetHeader("X-Webuddy-Executor") != "" || strings.HasPrefix(strings.ToLower(strings.TrimSpace(c.GetHeader("Authorization"))), "bearer ") {
		c.JSON(http.StatusForbidden, gin.H{"error": "确认交付完结必须由团队成员人工触发，外部 Agent / API Token 无权自动完结交付"})
		return
	}
	pid := strings.TrimSpace(detail.Review.ProjectID)
	if authRequired() {
		if pid == "" || !h.requireProjectWriter(c, pid) {
			return
		}
	}
	if detail.Review.MergedAt != nil {
		c.JSON(http.StatusOK, gin.H{
			"ok":          true,
			"completed":   true,
			"merged":      true,
			"deliveredPr": strings.TrimSpace(detail.Review.DeliveredPR),
			"issueId":     detail.Review.IssueID,
			"issueClosed": false,
			"message":     "本次审查已完成交付并归档。",
		})
		return
	}
	if !h.evaluateDeliveryGate(c, detail) {
		return
	}
	updatedRec := detail.Review
	now := time.Now().UTC()
	updatedRec.MergedAt = &now
	if strings.TrimSpace(updatedRec.DeliveredPR) == "" {
		updatedRec.DeliveredPR = "local-delivered"
	}
	_ = h.repo.PutCodeReview(updatedRec)
	issueClosed := false
	if updatedRec.IssueID != "" && h.repo != nil {
		if derr := h.repo.MarkIssueDelivered(updatedRec.IssueID, updatedRec.DeliveredPR, now); derr == nil {
			issueClosed = true
		}
	}
	c.JSON(http.StatusOK, gin.H{
		"ok":          true,
		"completed":   true,
		"merged":      true,
		"deliveredPr": updatedRec.DeliveredPR,
		"issueId":     updatedRec.IssueID,
		"issueClosed": issueClosed,
		"message":     "已确认本地交付并完结本次审查。",
	})
}

// GET /api/codereview/reviews/:id/patch
// Exports a tamper-evident .patch artifact with review + human signoff metadata
// so local/archive-imported repos without a remote still have a complete delivery handoff.
func (h *codeReviewHandlers) exportPatch(c *gin.Context) {
	id := strings.TrimSpace(c.Param("id"))
	detail, err := h.svc.GetReview(id)
	if err != nil {
		render(c, detail, err)
		return
	}
	if authRequired() {
		if detail.Review.ProjectID == "" {
			c.JSON(http.StatusForbidden, gin.H{"error": "无权导出未归属项目的审查 Patch"})
			return
		}
		if !h.requireProjectReader(c, detail.Review.ProjectID) {
			return
		}
	}
	if !h.evaluateDeliveryGate(c, detail) {
		return
	}
	var b strings.Builder
	b.WriteString("# Webuddy Delivery Patch\n")
	fmt.Fprintf(&b, "# Review-ID: %s\n", detail.Review.ID)
	fmt.Fprintf(&b, "# Verdict: %s\n", detail.Review.Verdict)
	if detail.Review.Source != "" {
		fmt.Fprintf(&b, "# Source: %s\n", detail.Review.Source)
	}
	fmt.Fprintf(&b, "# Writer: %s | Reviewer: %s\n", detail.Review.Writer, detail.Review.Reviewer)
	fmt.Fprintf(&b, "# Diff-SHA256: %s\n", detail.Review.DiffSHA256)
	fmt.Fprintf(&b, "# Binding-Fingerprint: %s\n", detail.Review.Binding)
	enforcePeer := authRequired()
	for _, fb := range detail.Feedback {
		if !fb.Current {
			continue
		}
		note := strings.ReplaceAll(strings.TrimSpace(fb.Note), "\n", " ")
		if isQualifyingSignoff(detail.Review, fb, enforcePeer) {
			role := "reviewer"
			if enforcePeer {
				role = "peer-reviewer"
			}
			fmt.Fprintf(&b, "# Human-Signoff: %s [%s] (%s) - %s\n", fb.Actor, role, fb.CreatedAt.UTC().Format(time.RFC3339), note)
		} else {
			fmt.Fprintf(&b, "# Author-Self-Note: %s (%s) - %s\n", fb.Actor, fb.CreatedAt.UTC().Format(time.RFC3339), note)
		}
	}
	b.WriteString("\n")
	liveDiff, diffErr := h.svc.ExportBinaryDiff(c.Request.Context(), detail.Review)
	if diffErr != nil || strings.TrimSpace(liveDiff) == "" {
		c.JSON(http.StatusConflict, gin.H{
			"error":   "无法从审查绑定的 Git 提交导出完整补丁，已拦截导出",
			"blocked": true,
		})
		return
	}
	patchBody := liveDiff
	b.WriteString(patchBody)
	if !strings.HasSuffix(patchBody, "\n") {
		b.WriteString("\n")
	}

	safeID := strings.Map(func(r rune) rune {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			return r
		}
		return '_'
	}, detail.Review.ID)
	c.Header("Content-Disposition", fmt.Sprintf(`attachment; filename="webuddy-review-%s.patch"`, safeID))
	c.Data(http.StatusOK, "text/x-patch; charset=utf-8", []byte(b.String()))
}

// reviewListResponse loads feedback and verification data once per project.
func (h *codeReviewHandlers) reviewListResponse(items []domain.CodeReviewRecord) []codereview.ReviewResponse {
	out := make([]codereview.ReviewResponse, 0, len(items))
	feedback := map[string][]domain.CodeReviewFeedback{}
	snapshots := map[string]reviewVerificationSnapshot{}
	for _, r := range items {
		if _, ok := snapshots[r.ProjectID]; !ok {
			snapshots[r.ProjectID] = defaultAutoTestStore.reviewVerificationSnapshot(r.ProjectID)
			feedback[r.ProjectID] = h.repo.CodeReviewFeedbacksByProject(r.ProjectID)
		}
		d := codereview.ReviewDetail{Review: r, Stale: r.Stale}
		for _, f := range feedback[r.ProjectID] {
			if f.ReviewID == r.ID {
				f.Current = !r.Stale && r.Binding != "" && f.Binding == r.Binding
				d.Feedback = append(d.Feedback, f)
			}
		}
		lf := h.reviewLifecycle(d, snapshots[r.ProjectID])
		_, exempt409, exemptReason, _ := h.svc.VerifyFreshnessCachedEx(context.Background(), r)
		if !r.Stale && exempt409 {
			lf.Exempt409 = true
			lf.Exempt409Reason = exemptReason
		}
		out = append(out, codereview.ReviewResponse{CodeReviewRecord: r, LifecycleFields: lf})
	}
	return out
}

// reviewPickupReceipt returns true ONLY when an authentic IDE wb_task_pickup receipt
// exists for this review (explicitly recorded on the review or logged by MCP wb_task_pickup).
// Saving rework context (rework:<id>) NEVER fabricates a pickup receipt.
func (h *codeReviewHandlers) reviewPickupReceipt(r domain.CodeReviewRecord) (*domain.PickupReceipt, bool) {
	if r.PickupReceipt != nil && strings.TrimSpace(r.PickupReceipt.PickedUpAt) != "" {
		cp := *r.PickupReceipt
		return &cp, true
	}
	if defaultMCPv2Store != nil {
		if entries, ok := defaultMCPv2Store.getContext(r.ProjectID, "pickup:"+r.ID, ""); ok && len(entries) > 0 {
			e := entries[0]
			return &domain.PickupReceipt{
				Client:     e.Client,
				Actor:      e.UpdatedBy,
				PickedUpAt: e.UpdatedAt.UTC().Format(time.RFC3339),
				TicketID:   firstNonEmpty(r.IssueID, r.ID),
			}, true
		}
		audits := defaultMCPv2Store.listAuditsFiltered(200, func(a mcpAuditEntry) bool {
			if a.Status != "ok" || a.Tool != "wb_task_pickup" {
				return false
			}
			if r.ProjectID != "" && a.ProjectID != "" && a.ProjectID != r.ProjectID {
				return false
			}
			ref := strings.TrimSpace(a.ResourceRef)
			return ref == r.ID || (r.IssueID != "" && ref == r.IssueID) || strings.Contains(ref, r.ID)
		})
		if len(audits) > 0 {
			a := audits[0]
			return &domain.PickupReceipt{
				Client:     a.ClientInfo,
				Actor:      a.Actor,
				PickedUpAt: a.Timestamp.UTC().Format(time.RFC3339),
				TicketID:   firstNonEmpty(r.IssueID, r.ID),
			}, true
		}
	}
	return nil, false
}

func (h *codeReviewHandlers) reviewLifecycle(d codereview.ReviewDetail, snapshot reviewVerificationSnapshot) codereview.LifecycleFields {
	r := d.Review
	riskTier := strings.TrimSpace(r.RiskTier)
	if riskTier == "" {
		riskTier = codereview.ClassifyRiskTier(r, r.DiffPreview)
	}
	blindSpots := codereview.DetectBlindSpots(r, r.DiffPreview)
	if blindSpots == nil {
		blindSpots = []domain.BlindSpotItem{}
	}
	unacked := codereview.CountUnacknowledgedBlindSpots(blindSpots)
	receipt, hasPickup := h.reviewPickupReceipt(r)

	fields := codereview.LifecycleFields{
		VerificationSummary:      snapshot.summary(r),
		RiskTier:                 riskTier,
		BlindSpots:               blindSpots,
		UnacknowledgedBlindSpots: unacked,
		HasPickupReceipt:         hasPickup,
		PickupReceipt:            receipt,
		BusinessSignoffStatus:    strings.TrimSpace(r.BusinessSignoffStatus),
		BusinessEndorsement:      strings.TrimSpace(r.BusinessEndorsement),
		AllowedActions:           []string{},
		BlockingReasons:          []string{},
	}
	peer, _ := h.peerReviewRequiredForProject(r.ProjectID)
	seen := map[string]bool{}
	hasValidBlocker := false
	allBlockingCleared := len(r.Blocking) == 0
	for _, f := range d.Feedback {
		if d.Stale || r.Stale || !f.Current {
			continue
		}
		dec := codereview.NormalizeFeedbackDecision(f)
		if dec == "comment" {
			if fields.HumanDecision == "" {
				fields.HumanDecision = "comment"
			}
			continue
		}
		actor := strings.ToLower(strings.TrimSpace(f.Actor))
		if actor == "" {
			actor = f.ID
		}
		if seen[actor] {
			continue
		}
		seen[actor] = true
		reject := dec == "request_changes" || len(f.Missed) > 0
		judgments := map[string]string{}
		for _, j := range f.Findings {
			judgments[j.ID] = j.Verdict
			if strings.HasPrefix(j.ID, "blocking:") && strings.EqualFold(j.Verdict, "valid") {
				reject = true
				hasValidBlocker = true
			}
		}
		if reject {
			fields.HumanDecision = "request_changes"
			fields.HumanSignedOff = false
			continue
		}
		if fields.HumanDecision == "request_changes" {
			continue
		}
		if dec == "approve" {
			fields.HumanDecision = "approve"
			cleared := true
			for i := range r.Blocking {
				if !strings.EqualFold(judgments[fmt.Sprintf("blocking:%d", i)], "false_positive") {
					cleared = false
				}
			}
			if cleared && (!peer || !isAuthorOrWriterActor(r, f.Actor)) {
				fields.HumanSignedOff = true
				allBlockingCleared = true
			}
		}
	}
	fields.EffectiveStatus = codereview.ComputeEffectiveStatus(r, fields.HumanDecision, fields.HumanSignedOff)

	isMerged := r.MergedAt != nil
	isSuperseded := strings.TrimSpace(r.SupersededBy) != ""
	isStale := d.Stale || r.Stale

	if unacked > 0 {
		fields.BlockingReasons = append(fields.BlockingReasons, fmt.Sprintf("尚有 %d 处技术盲区未经研发认领，请先完成研发兜底后再推送业务方", unacked))
	}
	if isStale {
		if msg := strings.TrimSpace(firstNonEmpty(d.StaleReason, r.StaleReason)); msg != "" {
			fields.BlockingReasons = append(fields.BlockingReasons, msg)
		} else {
			fields.BlockingReasons = append(fields.BlockingReasons, "代码快照已变更，原签收已失效（409），请重新发起代码审查")
		}
	}
	if fields.HumanDecision == "request_changes" || hasValidBlocker {
		fields.BlockingReasons = append(fields.BlockingReasons, "人工复核已打回或确认存在有效阻断项，请修复后发起复审")
	} else if !allBlockingCleared && len(r.Blocking) > 0 {
		fields.BlockingReasons = append(fields.BlockingReasons, fmt.Sprintf("尚有 %d 个阻断项未完成核实", len(r.Blocking)))
	}
	if d.Delivery != nil && !d.Delivery.GatePassed && strings.TrimSpace(d.Delivery.GateReason) != "" {
		already := false
		for _, br := range fields.BlockingReasons {
			if br == d.Delivery.GateReason {
				already = true
				break
			}
		}
		if !already {
			fields.BlockingReasons = append(fields.BlockingReasons, d.Delivery.GateReason)
		}
	}

	// Single authoritative View-Model displayState + allowedActions derivation
	switch {
	case isMerged:
		fields.DisplayState = "merged"
	case isSuperseded:
		fields.DisplayState = "superseded"
	case isStale:
		fields.DisplayState = "stale"
		fields.AllowedActions = append(fields.AllowedActions, "rereview", "eject_cursor")
	case fields.HumanDecision == "request_changes" || hasValidBlocker:
		fields.DisplayState = "changes_requested"
		fields.AllowedActions = append(fields.AllowedActions, "rereview", "comment", "eject_cursor")
	case unacked > 0:
		fields.DisplayState = "blindspots_pending"
		fields.AllowedActions = append(fields.AllowedActions, "ack_blindspots", "rereview", "enrich", "comment", "request_changes", "eject_cursor")
	case len(r.Blocking) > 0 && !allBlockingCleared:
		fields.DisplayState = "blocking_unresolved"
		fields.AllowedActions = append(fields.AllowedActions, "push_business_signoff", "approve", "request_changes", "comment", "rereview", "enrich", "eject_cursor")
	case d.Delivery != nil && d.Delivery.GatePassed:
		if fields.HumanSignedOff {
			fields.DisplayState = "approved"
		} else {
			fields.DisplayState = "ready_to_deliver"
		}
		fields.AllowedActions = append(fields.AllowedActions, "push_business_signoff", "approve", "request_changes", "comment", "rereview", "enrich", "export_patch", "complete_local")
		if d.Delivery.CanDeliverPR {
			fields.AllowedActions = append(fields.AllowedActions, "deliver_pr", "merge_pr")
		}
	default:
		fields.DisplayState = "awaiting_signoff"
		fields.AllowedActions = append(fields.AllowedActions, "push_business_signoff", "approve", "request_changes", "comment", "rereview", "enrich", "eject_cursor")
	}
	return fields
}

// POST /api/codereview/reviews/:id/blindspots/ack
func (h *codeReviewHandlers) ackBlindSpots(c *gin.Context) {
	id := strings.TrimSpace(c.Param("id"))
	detail, err := h.svc.GetReview(id)
	if err != nil {
		render(c, detail, err)
		return
	}
	pid := strings.TrimSpace(detail.Review.ProjectID)
	if authRequired() {
		if pid == "" {
			c.JSON(http.StatusForbidden, gin.H{"error": "无权操作未归属项目的审查记录"})
			return
		}
		if !h.requireProjectWriter(c, pid) {
			return
		}
	}
	actor, isHuman := h.actor(c.Request)
	if !isHuman || c.GetHeader("X-Webuddy-Executor") != "" || strings.HasPrefix(strings.ToLower(strings.TrimSpace(c.GetHeader("Authorization"))), "bearer ") {
		c.JSON(http.StatusForbidden, gin.H{"error": "技术盲区认领必须由研发人员人工确认，外部 Agent / Token 不可代签"})
		return
	}
	var req struct {
		BlindSpotID  string   `json:"blindSpotId"`
		BlindSpotIDs []string `json:"blindSpotIds"`
		AckAll       bool     `json:"ackAll"`
		Action       string   `json:"action"` // manual_verified | spot_check
		Note         string   `json:"note"`
		Verifier     string   `json:"verifier"`
	}
	if !decode(c, &req) {
		return
	}
	note := strings.TrimSpace(req.Note)
	if note == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请填写人工核查或抽查说明"})
		return
	}
	action := strings.TrimSpace(req.Action)
	if action == "" {
		action = "manual_verified"
	}
	if action != "manual_verified" && action != "spot_check" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "action 仅支持 manual_verified 或 spot_check"})
		return
	}
	verifier := strings.TrimSpace(req.Verifier)
	if verifier == "" {
		verifier = actor
	}

	spots := codereview.DetectBlindSpots(detail.Review, detail.Review.DiffPreview)
	targets := map[string]bool{}
	if bsID := strings.TrimSpace(req.BlindSpotID); bsID != "" {
		targets[bsID] = true
	}
	for _, bsID := range req.BlindSpotIDs {
		if t := strings.TrimSpace(bsID); t != "" {
			targets[t] = true
		}
	}
	if !req.AckAll && len(targets) == 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请指定要认领的 blindSpotId 或设置 ackAll=true"})
		return
	}

	now := time.Now().UTC().Format(time.RFC3339)
	matched := 0
	for i := range spots {
		if req.AckAll || targets[spots[i].ID] {
			spots[i].Status = "acknowledged"
			spots[i].AckedBy = actor
			spots[i].AckNote = note
			spots[i].AckAction = action
			spots[i].Verifier = verifier
			spots[i].AckedAt = now
			matched++
		}
	}
	if matched == 0 {
		c.JSON(http.StatusNotFound, gin.H{"error": "未找到匹配的技术盲区条目"})
		return
	}
	updatedRec := detail.Review
	updatedRec.BlindSpots = spots
	// A later spot check can supersede a full verification already pushed to business.
	if updatedRec.BusinessEndorsement != "" {
		_, note, _ := strings.Cut(updatedRec.BusinessEndorsement, " 补充说明：")
		updatedRec.BusinessEndorsement = businessEndorsement(updatedRec, note)
	}
	if err := h.repo.PutCodeReview(updatedRec); err != nil {
		respond(c, err)
		return
	}
	h.svc.InvalidateFreshness(updatedRec.ID, updatedRec.RepoPath)
	updatedDetail, _ := h.svc.GetReview(updatedRec.ID)
	updatedDetail.Delivery = h.buildDeliveryContext(c.Request.Context(), updatedDetail)
	updatedDetail.LifecycleFields = h.reviewLifecycle(updatedDetail, defaultAutoTestStore.reviewVerificationSnapshot(updatedRec.ProjectID))
	c.JSON(http.StatusOK, gin.H{
		"ok":                       true,
		"reviewId":                 updatedRec.ID,
		"blindSpots":               updatedDetail.BlindSpots,
		"unacknowledgedBlindSpots": updatedDetail.UnacknowledgedBlindSpots,
		"review":                   codereview.ReviewResponse{CodeReviewRecord: updatedDetail.Review, LifecycleFields: updatedDetail.LifecycleFields},
	})
}

func businessEndorsement(rec domain.CodeReviewRecord, note string) string {
	endorsement := codereview.BuildBusinessEndorsement(rec, rec.BlindSpots)
	if note = strings.TrimSpace(note); note != "" {
		endorsement += " 补充说明：" + note
	}
	return endorsement
}

// POST /api/codereview/reviews/:id/push-business-signoff
// Hard-locks with 422 if unacknowledgedBlindSpots > 0.
func (h *codeReviewHandlers) pushBusinessSignoff(c *gin.Context) {
	id := strings.TrimSpace(c.Param("id"))
	detail, err := h.svc.GetReview(id)
	if err != nil {
		render(c, detail, err)
		return
	}
	pid := strings.TrimSpace(detail.Review.ProjectID)
	if authRequired() {
		if pid == "" {
			c.JSON(http.StatusForbidden, gin.H{"error": "无权操作未归属项目的审查记录"})
			return
		}
		if !h.requireProjectWriter(c, pid) {
			return
		}
	}
	actor, isHuman := h.actor(c.Request)
	if !isHuman {
		c.JSON(http.StatusForbidden, gin.H{"error": "推送业务方签字必须由研发成员触发"})
		return
	}
	if stale, _, _, reason := h.svc.VerifyFreshnessWithExemption(c.Request.Context(), detail.Review); stale {
		c.JSON(http.StatusConflict, gin.H{"error": reason, "stale": true, "blocked": true})
		return
	}
	spots := codereview.DetectBlindSpots(detail.Review, detail.Review.DiffPreview)
	unacked := codereview.CountUnacknowledgedBlindSpots(spots)
	if unacked > 0 {
		c.JSON(http.StatusUnprocessableEntity, gin.H{
			"error":                    fmt.Sprintf("尚有 %d 处技术盲区未经研发认领，请先完成研发兜底后再推送业务方", unacked),
			"code":                     "UNACKNOWLEDGED_BLIND_SPOTS",
			"blocked":                  true,
			"unacknowledgedBlindSpots": unacked,
		})
		return
	}
	var req struct {
		Note string `json:"note"`
	}
	_ = c.ShouldBindJSON(&req)
	now := time.Now().UTC()
	updatedRec := detail.Review
	updatedRec.BlindSpots = spots
	updatedRec.BusinessSignoffStatus = "pushed"
	updatedRec.BusinessSignoffBy = actor
	updatedRec.BusinessSignoffAt = &now
	updatedRec.BusinessEndorsement = businessEndorsement(updatedRec, req.Note)
	if err := h.repo.PutCodeReview(updatedRec); err != nil {
		respond(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"ok":                    true,
		"reviewId":              updatedRec.ID,
		"businessSignoffStatus": updatedRec.BusinessSignoffStatus,
		"businessEndorsement":   updatedRec.BusinessEndorsement,
		"pushedBy":              updatedRec.BusinessSignoffBy,
		"pushedAt":              now.Format(time.RFC3339),
	})
}

// POST /api/codereview/reviews/:id/pickup-receipt
// Records an authentic external IDE wb_task_pickup receipt so UI can upgrade
// status from "waiting for IDE" to "picked up by IDE".
func (h *codeReviewHandlers) recordPickupReceipt(c *gin.Context) {
	id := strings.TrimSpace(c.Param("id"))
	detail, err := h.svc.GetReview(id)
	if err != nil {
		render(c, detail, err)
		return
	}
	pid := strings.TrimSpace(detail.Review.ProjectID)
	if authRequired() {
		if pid == "" || !h.requireProjectReader(c, pid) {
			return
		}
	}
	var req struct {
		Client   string `json:"client"`
		TicketID string `json:"ticketId"`
	}
	_ = c.ShouldBindJSON(&req)
	actor, _ := h.actor(c.Request)
	client := strings.TrimSpace(req.Client)
	if client == "" {
		client = firstNonEmpty(strings.TrimSpace(c.GetHeader("X-MCP-Client")), strings.TrimSpace(c.GetHeader("User-Agent")), "cursor-ide")
	}
	now := time.Now().UTC().Format(time.RFC3339)
	receipt := &domain.PickupReceipt{
		Client:     client,
		Actor:      actor,
		PickedUpAt: now,
		TicketID:   firstNonEmpty(strings.TrimSpace(req.TicketID), detail.Review.IssueID, detail.Review.ID),
	}
	updatedRec := detail.Review
	updatedRec.PickupReceipt = receipt
	if err := h.repo.PutCodeReview(updatedRec); err != nil {
		respond(c, err)
		return
	}
	if defaultMCPv2Store != nil && pid != "" {
		_, _ = defaultMCPv2Store.saveContext(pid, "pickup:"+updatedRec.ID, fmt.Sprintf("picked up by %s at %s", client, now), []string{"pickup", "review:" + updatedRec.ID}, 0, actor, client)
	}
	c.JSON(http.StatusOK, gin.H{
		"ok":               true,
		"hasPickupReceipt": true,
		"pickupReceipt":    receipt,
	})
}

// POST /api/codereview/reviews/:id/eject
// Exports review context, rework items, and blind spots for local Cursor takeover,
// pausing any active linked SOP run if running.
func (h *codeReviewHandlers) ejectToCursor(c *gin.Context) {
	id := strings.TrimSpace(c.Param("id"))
	detail, err := h.svc.GetReview(id)
	if err != nil {
		render(c, detail, err)
		return
	}
	pid := strings.TrimSpace(detail.Review.ProjectID)
	if authRequired() {
		if pid == "" || !h.requireProjectWriter(c, pid) {
			return
		}
	}
	actor, _ := h.actor(c.Request)
	r := detail.Review
	runPaused := false
	if strings.TrimSpace(r.RunID) != "" && h.engine != nil {
		if err := h.engine.Pause(r.RunID); err == nil {
			runPaused = true
			if h.repo != nil {
				defaultEventHub.publish("run_changed", pid, r.RunID)
			}
		}
	}
	_, _, srcBranch, targetBranch, forgeRepo := h.resolveDeliveryTarget(c.Request.Context(), r, "", "")
	cloneURL := ""
	if forgeRepo != nil {
		cloneURL = domain.StripURLCredentials(forgeRepo.CloneURL)
	}
	ticketID := firstNonEmpty(r.IssueID, r.ID)
	spots := codereview.DetectBlindSpots(r, r.DiffPreview)
	brief := h.buildReworkBrief(c.Request.Context(), detail)

	ctxKey := "eject:" + ticketID
	if defaultMCPv2Store != nil && pid != "" {
		_, _ = defaultMCPv2Store.saveContext(pid, ctxKey, brief.Markdown, []string{"eject", "cursor", "review:" + r.ID}, 0, actor, "webuddy-eject")
	}
	gitCmd := "git status"
	if srcBranch != "" {
		gitCmd = fmt.Sprintf("git fetch origin && git checkout %s", srcBranch)
	}
	c.JSON(http.StatusOK, gin.H{
		"ok":                 true,
		"ejected":            true,
		"ticketId":           ticketID,
		"projectId":          pid,
		"runId":              r.RunID,
		"runPaused":          runPaused,
		"branch":             srcBranch,
		"baseBranch":         firstNonEmpty(targetBranch, "main"),
		"repoCloneUrl":       cloneURL,
		"repoPath":           r.RepoPath,
		"mcpCommand":         fmt.Sprintf(`wb_task_pickup(ticket=%q, ejectToLocal=true)`, ticketID),
		"gitCheckoutCommand": gitCmd,
		"cursorDeepLink":     fmt.Sprintf("cursor://webuddy.mcp/pickup?ticketId=%s&projectId=%s", ticketID, pid),
		"companionDeepLink":  buildCompanionEjectDeepLink(ticketID, pid, r.ID, "", srcBranch, firstNonEmpty(targetBranch, "main"), cloneURL, r.RepoPath),
		"contextKey":         ctxKey,
		"latestReviewId":     r.ID,
		"blindSpots":         spots,
		"blockingFindings":   brief.MustFixItems,
		"failureDiagnosis":   brief.GateReason,
		"diffPreview":        r.DiffPreview,
		"exportedAt":         time.Now().UTC().Format(time.RFC3339),
	})
}
