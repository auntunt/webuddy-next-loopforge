package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"agentflow/internal/codereview"
	"agentflow/internal/domain"

	"github.com/gin-gonic/gin"
)

// DeliveryEvidenceCard is the 3-in-1 delivery receipt binding:
//  1. Code Review verdict & coverage (using the exact same deliveryGateDecision as deliver-pr)
//  2. Peer Human Signoff
//  3. Review-linked AutoTest regression & screenshots
type DeliveryEvidenceCard struct {
	ReviewID    string                  `json:"reviewId"`
	ProjectID   string                  `json:"projectId"`
	IssueID     string                  `json:"issueId,omitempty"`
	Title       string                  `json:"title"`
	BaseCommit  string                  `json:"baseCommit"`
	HeadCommit  string                  `json:"headCommit,omitempty"`
	DiffSHA256   string                  `json:"diffSha256"`
	Binding      string                  `json:"binding"`
	ReviewState  string                  `json:"reviewState,omitempty"`
	SupersededBy string                  `json:"supersededBy,omitempty"`
	RejectedBy   string                  `json:"rejectedBy,omitempty"`
	RejectReason string                  `json:"rejectReason,omitempty"`
	GatePassed   bool                    `json:"gatePassed"`
	GateReason   string                  `json:"gateReason"`
	Review      evidenceReviewSection   `json:"review"`
	Signoff     evidenceSignoffSection  `json:"signoff"`
	AutoTest    evidenceAutoTestSection `json:"autoTest"`
	PRURL       string                  `json:"prUrl,omitempty"`
	Markdown    string                  `json:"markdown"`
	GeneratedAt time.Time               `json:"generatedAt"`
}

type evidenceReviewSection struct {
	Source         string `json:"source"`
	Reviewer       string `json:"reviewer"`
	Verdict        string `json:"verdict"`
	Complete       bool   `json:"complete"`
	TotalParts     int    `json:"totalParts"`
	Round          int    `json:"round"`
	TMHContextUsed bool   `json:"tmhContextUsed"`
	BlockingCount  int    `json:"blockingCount"`
	AdvisoryCount  int    `json:"advisoryCount"`
	Stale          bool   `json:"stale"`
}

type evidenceSignoffSection struct {
	HasQualifyingPeerSignoff bool     `json:"hasQualifyingPeerSignoff"`
	Actors                   []string `json:"actors,omitempty"`
	TotalMinutes             int      `json:"totalMinutes"`
	ValidFindings            int      `json:"validFindings"`
	FalsePositives           int      `json:"falsePositives"`
	Unassessed               int      `json:"unassessed"`
}

type evidenceAutoTestSection struct {
	BindingKind string   `json:"bindingKind"` // review_linked | none
	RunID       string   `json:"runId,omitempty"`
	CaseTitle   string   `json:"caseTitle,omitempty"`
	Engine      string   `json:"engine,omitempty"`
	Status      string   `json:"status,omitempty"`
	Mode        string   `json:"mode,omitempty"`
	DurationMs  int64    `json:"durationMs,omitempty"`
	TokensUsed  int      `json:"tokensUsed,omitempty"`
	Healed      bool     `json:"healed,omitempty"`
	Screenshots []string `json:"screenshots,omitempty"`
}

func escapeMarkdownCell(s string) string {
	s = strings.ReplaceAll(s, "\r", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	s = strings.ReplaceAll(s, "`", "'")
	s = strings.ReplaceAll(s, "|", "\\|")
	s = strings.ReplaceAll(s, "@", "@\u200b")
	s = strings.ReplaceAll(s, "[", "\\[")
	s = strings.ReplaceAll(s, "]", "\\]")
	return strings.TrimSpace(s)
}

func (h *codeReviewHandlers) buildEvidenceCard(ctx context.Context, detail codereview.ReviewDetail, baseURL string) DeliveryEvidenceCard {
	rec := detail.Review
	feedbacks := detail.Feedback
	eval := h.evaluateReviewState(ctx, detail)
	gateOK, stale, gateReason := eval.GatePassed, eval.Stale, eval.Reason

	signoffActorsSeen := map[string]bool{}
	var signoffActors []string
	totalMin, validCnt, fpCnt, unassCnt := 0, 0, 0, 0
	// Deduplicate by actor (latest feedback per actor) to stay aligned with evaluateReviewState and FeedbackSummary.
	for _, fb := range feedbacks {
		if !fb.Current {
			continue
		}
		actor := strings.TrimSpace(fb.Actor)
		actorKey := strings.ToLower(actor)
		if actorKey != "" && signoffActorsSeen[actorKey] {
			continue
		}
		if actorKey != "" {
			signoffActorsSeen[actorKey] = true
			signoffActors = append(signoffActors, actor)
		}
		totalMin += fb.Minutes
		for _, j := range fb.Findings {
			switch j.Verdict {
			case "valid":
				validCnt++
			case "false_positive":
				fpCnt++
			default:
				unassCnt++
			}
		}
	}
	hasPeer := eval.HasQualifyingPeerSignoff

	runs, bindKind := defaultAutoTestStore.findRunsForReview(rec.ProjectID, rec.ID, rec.HeadCommit)
	atSec := evidenceAutoTestSection{BindingKind: bindKind}
	if len(runs) > 0 && bindKind == "review_linked" {
		latest := runs[0]
		atSec.RunID = latest.ID
		atSec.CaseTitle = latest.CaseTitle
		atSec.Engine = latest.EngineUsed
		atSec.Status = latest.Status
		atSec.Mode = latest.Mode
		atSec.DurationMs = latest.DurationMs
		atSec.TokensUsed = latest.TokensUsed
		atSec.Healed = latest.Status == "healed" || latest.HealDiff != nil
		for _, sr := range latest.StepResults {
			u := strings.TrimSpace(sr.ScreenshotURL)
			if u == "" {
				continue
			}
			if strings.HasPrefix(u, "/") {
				if baseURL != "" {
					u = strings.TrimRight(baseURL, "/") + u
				}
				atSec.Screenshots = append(atSec.Screenshots, u)
			} else if strings.HasPrefix(u, "https://") {
				atSec.Screenshots = append(atSec.Screenshots, u)
			}
		}
	}

	prURL := ""
	if rec.IssueID != "" && h.repo != nil {
		if iss, ok := h.repo.Issue(rec.IssueID); ok {
			cand := strings.TrimSpace(iss.DeliveryMRURL)
			if _, okRef := parseForgePRURL(cand); okRef {
				prURL = cand
			}
		}
	}
	if prURL == "" {
		if cand := strings.TrimSpace(rec.DeliveredPR); cand != "" {
			if _, okRef := parseForgePRURL(cand); okRef {
				prURL = cand
			}
		}
	}

	round := rec.Round
	if round <= 0 {
		round = 1
	}
	card := DeliveryEvidenceCard{
		ReviewID:     rec.ID,
		ProjectID:    rec.ProjectID,
		IssueID:      rec.IssueID,
		Title:        rec.Title,
		BaseCommit:   rec.BaseCommit,
		HeadCommit:   rec.HeadCommit,
		DiffSHA256:   rec.DiffSHA256,
		Binding:      rec.Binding,
		ReviewState:  eval.State,
		SupersededBy: rec.SupersededBy,
		RejectedBy:   eval.RejectedBy,
		RejectReason: eval.RejectReason,
		GatePassed:   gateOK,
		GateReason:   gateReason,
		Review: evidenceReviewSection{
			Source:         rec.Source,
			Reviewer:       rec.Reviewer,
			Verdict:        rec.Verdict,
			Complete:       rec.Complete,
			TotalParts:     rec.TotalParts,
			Round:          round,
			TMHContextUsed: rec.TMHContextUsed,
			BlockingCount:  len(rec.Blocking),
			AdvisoryCount:  len(rec.Advisory),
			Stale:          stale,
		},
		Signoff: evidenceSignoffSection{
			HasQualifyingPeerSignoff: hasPeer,
			Actors:                   signoffActors,
			TotalMinutes:             totalMin,
			ValidFindings:            validCnt,
			FalsePositives:           fpCnt,
			Unassessed:               unassCnt,
		},
		AutoTest:    atSec,
		PRURL:       prURL,
		GeneratedAt: time.Now().UTC(),
	}
	card.Markdown = renderEvidenceCardMarkdown(card, baseURL)
	return card
}

func renderEvidenceCardMarkdown(card DeliveryEvidenceCard, baseURL string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "<!-- webuddy-evidence:%s -->\n", escapeMarkdownCell(card.ReviewID))
	gateIcon := "✅ 可放行"
	if !card.GatePassed {
		gateIcon = "⛔ 门禁拦截"
	}
	b.WriteString("### 🏅 Webuddy 2.0 三合一交付证据卡\n\n")
	fmt.Fprintf(&b, "- **门禁总判**：%s（%s）\n", gateIcon, escapeMarkdownCell(card.GateReason))
	fmt.Fprintf(&b, "- **绑定快照**：Base `%s` · Head `%s` · Diff SHA256 `%s` · Binding `%s`\n\n",
		shortHash(card.BaseCommit), shortHash(card.HeadCommit), shortHash(card.DiffSHA256), shortHash(card.Binding))

	b.WriteString("| 维度 | 状态 | 实证摘要 |\n| :--- | :--- | :--- |\n")
	revStatus := "✅ PASS"
	if card.Review.Verdict == "fail" {
		revStatus = "❌ FAIL"
	} else if card.Review.Verdict != "pass" {
		revStatus = "⚠️ UNKNOWN"
	}
	tmhNote := ""
	if card.Review.TMHContextUsed {
		tmhNote = " · 已注入 TMH 业务图谱"
	}
	fmt.Fprintf(&b, "| **1. 深度代码审查** | %s | 第 %d 轮 · %d 批 · 阻断 %d / 建议 %d · Reviewer `%s`%s |\n",
		revStatus, card.Review.Round, card.Review.TotalParts, card.Review.BlockingCount, card.Review.AdvisoryCount, escapeMarkdownCell(card.Review.Reviewer), tmhNote)

	signStatus := "⏳ 待同行签收"
	if card.ReviewState == "changes_requested" {
		signStatus = "↩️ 已打回修改"
	} else if card.ReviewState == "superseded" {
		signStatus = "🔁 已被新轮次取代"
	} else if card.Signoff.HasQualifyingPeerSignoff {
		signStatus = "✅ 同行已签收"
	}
	actorsText := "—"
	if len(card.Signoff.Actors) > 0 {
		escapedActors := make([]string, 0, len(card.Signoff.Actors))
		for _, a := range card.Signoff.Actors {
			escapedActors = append(escapedActors, escapeMarkdownCell(a))
		}
		actorsText = strings.Join(escapedActors, ", ")
	}
	fmt.Fprintf(&b, "| **2. 人工复审签收** | %s | 复核人 `%s` · 耗时 %d 分钟 · 有效 %d / 误报 %d / 未评估 %d |\n",
		signStatus, actorsText, card.Signoff.TotalMinutes, card.Signoff.ValidFindings, card.Signoff.FalsePositives, card.Signoff.Unassessed)

	atStatus := "— 未关联"
	atSummary := "尚未关联本次审查的回归测试记录"
	if card.AutoTest.RunID != "" && card.AutoTest.BindingKind == "review_linked" {
		if card.AutoTest.Status == "passed" || card.AutoTest.Status == "healed" {
			atStatus = "✅ " + strings.ToUpper(escapeMarkdownCell(card.AutoTest.Status))
		} else {
			atStatus = "❌ " + strings.ToUpper(escapeMarkdownCell(card.AutoTest.Status))
		}
		engineLabel := "HTTP 轻量引擎"
		if card.AutoTest.Engine == "headless-chrome-cdp" {
			engineLabel = "Headless Chrome 真机"
		}
		atSummary = fmt.Sprintf("关联审查运行 · %s · `%s` · %dms · %d Token · %d 张截图",
			engineLabel, escapeMarkdownCell(card.AutoTest.CaseTitle), card.AutoTest.DurationMs, card.AutoTest.TokensUsed, len(card.AutoTest.Screenshots))
	}
	fmt.Fprintf(&b, "| **3. 回归验证** | %s | %s |\n", atStatus, atSummary)

	if len(card.AutoTest.Screenshots) > 0 {
		b.WriteString("\n**回归截图证据**：")
		for i, u := range card.AutoTest.Screenshots {
			if i >= 4 {
				break
			}
			fmt.Fprintf(&b, " [步骤 %d](%s)", i+1, u)
		}
		b.WriteString("\n")
	}
	if baseURL != "" {
		fmt.Fprintf(&b, "\n> 🔗 [在 Webuddy 中打开完整代码审查](%s/#/codereview?reviewId=%s)\n", strings.TrimRight(baseURL, "/"), card.ReviewID)
	}
	return b.String()
}

func shortHash(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > 12 {
		return s[:12]
	}
	if s == "" {
		return "—"
	}
	return s
}

func configuredPublicBaseURL(r *http.Request) string {
	for _, envKey := range []string{"APP_DOMAIN", "AGENTFLOW_PUBLIC_BASE_URL"} {
		if raw := strings.TrimSpace(os.Getenv(envKey)); raw != "" {
			if strings.HasPrefix(raw, "https://") || strings.HasPrefix(raw, "http://") {
				return strings.TrimRight(raw, "/")
			}
			return "https://" + strings.TrimRight(raw, "/")
		}
	}
	host := strings.TrimSpace(r.Host)
	if host == "" {
		return ""
	}
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	return scheme + "://" + host
}

func (h *codeReviewHandlers) projectOwnsGitHubRepo(projectID, owner, repoName string) bool {
	if h.repo == nil || strings.TrimSpace(projectID) == "" {
		return false
	}
	for _, r := range h.repo.Repositories() {
		if r.ProjectID != projectID {
			continue
		}
		rc := domain.RepositoryContext{
			RepositoryID:      r.ID,
			Provider:          r.Provider,
			Name:              r.Name,
			GongfengProjectID: r.GongfengProjectID,
			WebURL:            r.WebURL,
			CloneURL:          r.CloneURL,
		}
		if o, rn, ok := parseGitHubOwnerRepo(rc); ok && strings.EqualFold(o, owner) && strings.EqualFold(rn, repoName) {
			return true
		}
	}
	return false
}

// GET /api/codereview/reviews/:id/diff?file=<relative-path>
// On-demand single-file unified diff loader for large (>256KB) reviews whose diffPreview was truncated.
func (h *codeReviewHandlers) fileDiff(c *gin.Context) {
	id := strings.TrimSpace(c.Param("id"))
	fileRel := strings.TrimLeft(strings.TrimSpace(c.Query("file")), "/")
	if fileRel == "" || strings.Contains(fileRel, "..") || filepath.IsAbs(fileRel) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请提供合法的相对文件路径 file 参数"})
		return
	}
	det, err := h.svc.GetReview(id)
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": err.Error()})
		return
	}
	if authRequired() {
		if det.Review.ProjectID == "" || !h.requireProjectReader(c, det.Review.ProjectID) {
			return
		}
	}
	r := det.Review
	repoPath := strings.TrimSpace(r.RepoPath)
	if repoPath == "" || r.BaseCommit == "" || r.BaseCommit == "manual-diff" {
		c.JSON(http.StatusOK, gin.H{"file": fileRel, "diff": "", "source": "preview_only"})
		return
	}
	args := []string{"-c", "core.fsmonitor=", "diff", "--no-ext-diff", "--no-textconv", "--no-color", r.BaseCommit}
	if strings.TrimSpace(r.HeadCommit) != "" {
		args = append(args, strings.TrimSpace(r.HeadCommit))
	}
	args = append(args, "--", fileRel)
	ctx, cancel := context.WithTimeout(c.Request.Context(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = repoPath
	out, gerr := cmd.Output()
	if gerr != nil {
		c.JSON(http.StatusOK, gin.H{"file": fileRel, "diff": "", "error": "git diff 读取失败"})
		return
	}
	const maxBytes = 128 * 1024
	truncated := false
	if len(out) > maxBytes {
		out = out[:maxBytes]
		truncated = true
	}
	c.JSON(http.StatusOK, gin.H{
		"file":      fileRel,
		"diff":      string(out),
		"truncated": truncated,
		"source":    "git",
	})
}

// GET /api/codereview/reviews/:id/evidence-card
func (h *codeReviewHandlers) evidenceCard(c *gin.Context) {
	id := strings.TrimSpace(c.Param("id"))
	det, err := h.svc.GetReview(id)
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": err.Error()})
		return
	}
	if authRequired() {
		if det.Review.ProjectID == "" || !h.requireProjectReader(c, det.Review.ProjectID) {
			return
		}
	}
	card := h.buildEvidenceCard(c.Request.Context(), det, configuredPublicBaseURL(c.Request))
	c.JSON(http.StatusOK, card)
}

func (h *codeReviewHandlers) projectOwnsForgeRepo(projectID string, ref gitForgePRRef) bool {
	if h.repo == nil || strings.TrimSpace(projectID) == "" {
		return false
	}
	if ref.Provider == "github" && h.projectOwnsGitHubRepo(projectID, ref.Owner, ref.Repo) {
		return true
	}
	for _, r := range h.repo.Repositories() {
		if r.ProjectID != projectID {
			continue
		}
		fr, ok := parseForgeRepoFromRepository(r)
		if !ok {
			continue
		}
		if !strings.EqualFold(fr.FullPath, ref.FullPath) {
			continue
		}
		if fr.Host != "" && ref.Host != "" && !strings.EqualFold(forgeBareHost(fr.Host), forgeBareHost(ref.Host)) {
			continue
		}
		return true
	}
	return false
}

// POST /api/codereview/reviews/:id/publish-pr-comment
func (h *codeReviewHandlers) publishPRComment(c *gin.Context) {
	id := strings.TrimSpace(c.Param("id"))
	det, err := h.svc.GetReview(id)
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": err.Error()})
		return
	}
	if authRequired() {
		if det.Review.ProjectID == "" || !h.requireProjectWriter(c, det.Review.ProjectID) {
			return
		}
	}
	var req struct {
		PRURL string `json:"prUrl"`
	}
	if c.Request.ContentLength > 0 {
		if err := c.ShouldBindJSON(&req); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "请求体 JSON 格式错误: " + err.Error()})
			return
		}
	}
	card := h.buildEvidenceCard(c.Request.Context(), det, configuredPublicBaseURL(c.Request))
	prURL := strings.TrimSpace(req.PRURL)
	if prURL == "" {
		prURL = card.PRURL
	}
	ref, okRef := parseForgePRURL(prURL)
	if !okRef {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请提供有效的 PR / MR 地址（支持 GitHub / Gitea / GitBucket / GitLab / Bitbucket，如 http://host/owner/repo/pulls/1）"})
		return
	}
	if !h.projectOwnsForgeRepo(det.Review.ProjectID, ref) {
		c.JSON(http.StatusForbidden, gin.H{"error": fmt.Sprintf("目标仓库 %s 未绑定到当前项目，禁止向无关仓库回写审查证据", ref.FullPath)})
		return
	}

	// Strictly use the caller's own Git credential — never borrow another user's token.
	var callerUID int64
	if u, ok := h.requestUser(c.Request, true); ok && u != nil && u.ID > 0 {
		callerUID = u.ID
	}
	if callerUID == 0 {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "请先登录后再使用个人 Git 凭据回写 PR 评论"})
		return
	}
	gitUser, gitToken := h.deps.resolveForgeCred(c.Request.Context(), ref.Host, callerUID)
	if strings.TrimSpace(gitToken) == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": fmt.Sprintf("未找到当前登录用户针对 %s 的 Git Token，请先在「个人配置 -> Git 配置」绑定个人令牌", ref.Host)})
		return
	}

	marker := fmt.Sprintf("<!-- webuddy-evidence:%s -->", escapeMarkdownCell(card.ReviewID))
	var commentURL string
	if ref.Provider == "github" {
		commentURL, err = upsertGitHubPRComment(c.Request.Context(), ref.Owner, ref.Repo, ref.Number, gitToken, marker, card.Markdown)
	} else {
		commentURL, err = forgeUpsertPRComment(c.Request.Context(), ref, gitUser, gitToken, marker, card.Markdown)
	}
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"ok":         true,
		"commentUrl": commentURL,
		"prUrl":      prURL,
		"card":       card,
	})
}

func upsertGitHubPRComment(ctx context.Context, owner, repoName, prNum, token, marker, body string) (string, error) {
	client := &http.Client{
		Timeout: 15 * time.Second,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}

	// 1. Check existing comments for idempotent update (avoid spamming duplicate cards)
	var existingID int64
	listURL := fmt.Sprintf("https://api.github.com/repos/%s/%s/issues/%s/comments?per_page=50", owner, repoName, prNum)
	if lreq, err := http.NewRequestWithContext(ctx, http.MethodGet, listURL, nil); err == nil {
		lreq.Header.Set("Authorization", "Bearer "+token)
		lreq.Header.Set("Accept", "application/vnd.github+json")
		lreq.Header.Set("User-Agent", "Webuddy-2.0-EvidenceCard")
		if lresp, lerr := client.Do(lreq); lerr == nil {
			defer lresp.Body.Close()
			if lresp.StatusCode == http.StatusOK {
				var comments []struct {
					ID   int64  `json:"id"`
					Body string `json:"body"`
				}
				if json.NewDecoder(io.LimitReader(lresp.Body, 2<<20)).Decode(&comments) == nil {
					for i := len(comments) - 1; i >= 0; i-- {
						if strings.Contains(comments[i].Body, marker) {
							existingID = comments[i].ID
							break
						}
					}
				}
			}
		}
	}

	method := http.MethodPost
	apiURL := fmt.Sprintf("https://api.github.com/repos/%s/%s/issues/%s/comments", owner, repoName, prNum)
	if existingID > 0 {
		method = http.MethodPatch
		apiURL = fmt.Sprintf("https://api.github.com/repos/%s/%s/issues/comments/%d", owner, repoName, existingID)
	}

	payload, _ := json.Marshal(map[string]string{"body": body})
	req, err := http.NewRequestWithContext(ctx, method, apiURL, bytes.NewReader(payload))
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "Webuddy-2.0-EvidenceCard")

	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("调用 GitHub API 失败: %w", err)
	}
	defer resp.Body.Close()
	raw, rerr := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if rerr != nil {
		return "", fmt.Errorf("读取 GitHub API 响应失败: %w", rerr)
	}
	if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("GitHub 回写评论失败 (HTTP %d): %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	var out struct {
		ID      int64  `json:"id"`
		HTMLURL string `json:"html_url"`
	}
	if err := json.Unmarshal(raw, &out); err != nil || out.ID == 0 || strings.TrimSpace(out.HTMLURL) == "" {
		return "", fmt.Errorf("GitHub 返回了无效的评论响应: %s", strings.TrimSpace(string(raw)))
	}
	return out.HTMLURL, nil
}

// ReviewReworkBrief is the unified human+AI rework checklist shared by the Web UI
// ("复制返工指令"), Issue timeline comments, MCP v2 shared context, and MCP review_get.
type ReviewReworkBrief struct {
	ReviewID       string                   `json:"reviewId"`
	ProjectID      string                   `json:"projectId"`
	IssueID        string                   `json:"issueId,omitempty"`
	Title          string                   `json:"title"`
	Round          int                      `json:"round"`
	ParentReviewID string                   `json:"parentReviewId,omitempty"`
	SupersededBy   string                   `json:"supersededBy,omitempty"`
	State          string                   `json:"state"`
	GatePassed     bool                     `json:"gatePassed"`
	GateReason     string                   `json:"gateReason"`
	RejectedBy     string                   `json:"rejectedBy,omitempty"`
	RejectReason   string                   `json:"rejectReason,omitempty"`
	MustFixItems   []string                 `json:"mustFixItems"`
	HumanMissed    []string                 `json:"humanMissed"`
	Carry          []domain.CodeReviewCarry `json:"carry,omitempty"`
	NextAction     string                   `json:"nextAction"`
	Markdown       string                   `json:"markdown"`
}

func (h *codeReviewHandlers) buildReworkBrief(ctx context.Context, detail codereview.ReviewDetail) ReviewReworkBrief {
	rec := detail.Review
	eval := h.evaluateReviewState(ctx, detail)
	round := rec.Round
	if round <= 0 {
		round = 1
	}
	mustFix := eval.ReworkItems
	if mustFix == nil {
		mustFix = []string{}
	}
	humanMissed := eval.HumanMissed
	if humanMissed == nil {
		humanMissed = []string{}
	}

	nextAction := "请修复以下必改项，提交新 commit 后调用 review_run(mode=\"commit\", parentReviewId=\"" + rec.ID + "\") 发起第 " + fmt.Sprintf("%d", round+1) + " 轮复审。"
	switch eval.State {
	case "approved":
		nextAction = "当前审查已由同行签收通过，可推进真机回归或直接交付 PR。"
	case "superseded":
		nextAction = fmt.Sprintf("当前轮次已被更新的审查记录（%s）取代，请直接查看最新一轮。", rec.SupersededBy)
	case "stale":
		nextAction = fmt.Sprintf("工作区或提交已更新，请调用 review_run(mode=\"commit\", parentReviewId=\"%s\") 基于原基准重新审查。", rec.ID)
	case "awaiting_signoff":
		if eval.GatePassed {
			nextAction = "AI 审查已通过，请由同行在网页端核对并签收。"
		}
	}

	var b strings.Builder
	fmt.Fprintf(&b, "## ↩️ Webuddy 代码审查返工清单（第 %d 轮 · `%s`）\n\n", round, rec.ID)
	fmt.Fprintf(&b, "- **标题**：%s\n", rec.Title)
	if rec.IssueID != "" {
		fmt.Fprintf(&b, "- **关联工单**：`%s`\n", rec.IssueID)
		if h.repo != nil {
			if iss, ok := h.repo.Issue(rec.IssueID); ok {
				fmt.Fprintf(&b, "- **原需求目标（返工严禁回避）**：%s\n", strings.TrimSpace(iss.Title))
				if desc := strings.TrimSpace(iss.Description); desc != "" {
					if len([]rune(desc)) > 400 {
						desc = string([]rune(desc)[:400]) + "…"
					}
					fmt.Fprintf(&b, "  > %s\n", strings.ReplaceAll(desc, "\n", "\n  > "))
				}
			}
		}
	}
	fmt.Fprintf(&b, "- **当前状态**：`%s`（%s）\n", eval.State, eval.Reason)
	if eval.RejectedBy != "" {
		fmt.Fprintf(&b, "- **打回人**：`%s`\n", eval.RejectedBy)
	}
	if eval.RejectReason != "" {
		fmt.Fprintf(&b, "- **打回原因**：%s\n", eval.RejectReason)
	}
	if len(mustFix) > 0 {
		b.WriteString("\n### 必改问题清单\n")
		for i, item := range mustFix {
			fmt.Fprintf(&b, "%d. %s\n", i+1, item)
		}
	}
	fmt.Fprintf(&b, "\n### 下一步执行指令（可直接交给 Cursor / Codex / Claude Code）\n")
	fmt.Fprintf(&b, "1. 逐条修复上述必改问题并补齐测试；\n")
	fmt.Fprintf(&b, "2. 提交修复 commit 后，通过 MCP 调用 `review_run(mode=\"commit\", parentReviewId=\"%s\")`（或在 Webuddy 审查页点击「提交返工复审」），系统会自动保留原始基准提交 `%s` 并生成第 %d 轮差量复审。\n",
		rec.ID, shortHash(rec.BaseCommit), round+1)

	return ReviewReworkBrief{
		ReviewID:       rec.ID,
		ProjectID:      rec.ProjectID,
		IssueID:        rec.IssueID,
		Title:          rec.Title,
		Round:          round,
		ParentReviewID: rec.ParentReviewID,
		SupersededBy:   rec.SupersededBy,
		State:          eval.State,
		GatePassed:     eval.GatePassed,
		GateReason:     eval.Reason,
		RejectedBy:     eval.RejectedBy,
		RejectReason:   eval.RejectReason,
		MustFixItems:   mustFix,
		HumanMissed:    humanMissed,
		Carry:          rec.Carry,
		NextAction:     nextAction,
		Markdown:       b.String(),
	}
}

// GET /api/codereview/reviews/:id/rework-brief
func (h *codeReviewHandlers) reworkBrief(c *gin.Context) {
	id := strings.TrimSpace(c.Param("id"))
	detail, err := h.svc.GetReview(id)
	if err != nil {
		render(c, detail, err)
		return
	}
	if authRequired() {
		if detail.Review.ProjectID == "" || !h.requireProjectReader(c, detail.Review.ProjectID) {
			return
		}
	}
	c.JSON(http.StatusOK, h.buildReworkBrief(c.Request.Context(), detail))
}
