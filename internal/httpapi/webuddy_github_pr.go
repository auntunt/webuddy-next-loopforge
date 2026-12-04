package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"agentflow/internal/domain"

	"github.com/gin-gonic/gin"
)

func (h *runsHandlers) createGitHubPR(c *gin.Context) {
	runID := strings.TrimSpace(c.Param("id"))
	if runID == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "缺少运行 ID"})
		return
	}
	run, ok := h.repo.Run(runID)
	if !ok {
		c.JSON(http.StatusNotFound, gin.H{"error": "运行不存在"})
		return
	}
	pid := strings.TrimSpace(run.WorkflowSnapshot.ProjectID)
	if pid == "" {
		pid = strings.TrimSpace(run.ExecutionContext.ProjectID)
	}
	if authRequired() && pid != "" && !h.requireProjectWriter(c, pid) {
		return
	}
	var actorUID int64
	if u, ok := h.requestUser(c.Request, true); ok && u != nil {
		actorUID = u.ID
	}
	var reqBody struct {
		RepositoryID string `json:"repositoryId"`
	}
	_ = c.ShouldBindJSON(&reqBody)
	mr, err := h.deps.createGitHubPRFromRunPatchForRepo(c.Request.Context(), runID, actorUID, strings.TrimSpace(reqBody.RepositoryID))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"ok":  true,
		"mr":  mr,
		"url": mr.URL,
	})
}

func parseGitHubOwnerRepo(rc domain.RepositoryContext) (owner, repo string, ok bool) {
	if strings.HasPrefix(rc.GongfengProjectID, "github:") {
		parts := strings.Split(strings.TrimPrefix(rc.GongfengProjectID, "github:"), "/")
		if len(parts) >= 2 && parts[0] != "" && parts[1] != "" {
			return parts[0], strings.TrimSuffix(parts[1], ".git"), true
		}
	}
	for _, raw := range []string{rc.CloneURL, rc.WebURL} {
		u, err := url.Parse(strings.TrimSpace(raw))
		if err != nil || !strings.EqualFold(u.Hostname(), "github.com") {
			continue
		}
		parts := strings.Split(strings.Trim(u.Path, "/"), "/")
		if len(parts) >= 2 && parts[0] != "" && parts[1] != "" {
			return parts[0], strings.TrimSuffix(parts[1], ".git"), true
		}
	}
	return "", "", false
}

func extractUnifiedDiffFromArtifactContent(raw string) string {
	if idx := strings.Index(raw, "--- unified diff ---\n"); idx >= 0 {
		diff := raw[idx+len("--- unified diff ---\n"):]
		if trunc := strings.Index(diff, "\n... (diff truncated at "); trunc >= 0 {
			diff = diff[:trunc]
		}
		diff = strings.TrimLeft(diff, "\r\n")
		if diff != "" && !strings.HasSuffix(diff, "\n") {
			diff += "\n"
		}
		return diff
	}
	trimmed := strings.TrimLeft(raw, "\ufeff \t\r\n")
	if strings.HasPrefix(trimmed, "diff --git ") || strings.HasPrefix(trimmed, "--- ") {
		if !strings.HasSuffix(trimmed, "\n") {
			trimmed += "\n"
		}
		return trimmed
	}
	return ""
}

func latestRunUnifiedDiff(run domain.Run, repoDir string) string {
	for i := len(run.Artifacts) - 1; i >= 0; i-- {
		a := run.Artifacts[i]
		if repoDir != "" && a.RepositoryDir != "" && a.RepositoryDir != repoDir {
			continue
		}
		isPatch := a.Name == "repository-patch" || strings.HasSuffix(strings.ToLower(a.Path), ".patch") || strings.HasSuffix(strings.ToLower(a.Name), ".patch")
		if !isPatch {
			continue
		}
		if diff := extractUnifiedDiffFromArtifactContent(a.Content); diff != "" {
			return diff
		}
	}
	for i := len(run.Artifacts) - 1; i >= 0; i-- {
		if diff := extractUnifiedDiffFromArtifactContent(run.Artifacts[i].Content); diff != "" {
			return diff
		}
	}
	return ""
}

// createGitHubPRFromRunPatch materializes a Runner's repository-patch onto a clean
// GitHub branch from the control plane and opens (or reuses) a real GitHub Pull Request.
func (d *deps) createGitHubPRFromRunPatch(ctx context.Context, runID string, actorUID int64) (domain.DeliveryMR, error) {
	return d.createGitHubPRFromRunPatchForRepo(ctx, runID, actorUID, "")
}

func (d *deps) createGitHubPRFromRunPatchForRepo(ctx context.Context, runID string, actorUID int64, targetRepoID string) (domain.DeliveryMR, error) {
	if d == nil || d.repo == nil {
		return domain.DeliveryMR{}, errors.New("服务未就绪")
	}
	run, ok := d.repo.Run(runID)
	if !ok {
		return domain.DeliveryMR{}, errors.New("运行不存在")
	}
	pid := strings.TrimSpace(run.WorkflowSnapshot.ProjectID)
	if pid == "" {
		pid = strings.TrimSpace(run.ExecutionContext.ProjectID)
	}
	issueID := strings.TrimSpace(run.ExecutionContext.IssueID)
	var issue domain.Issue
	var hasIssue bool
	if issueID != "" {
		issue, hasIssue = d.repo.Issue(issueID)
		if hasIssue && pid == "" {
			pid = issue.ProjectID
		}
	}

	// Only return an existing GitHub PR idempotently when this exact run already created one
	// (check run events or matching workBranch), so reruns never silently reuse a stale PR.
	if actorUID == 0 {
		for _, ev := range run.Events {
			if ev.Type == "autonomy.pr_created" {
				if idx := strings.Index(ev.Message, "https://github.com/"); idx >= 0 {
					existingURL := strings.TrimSpace(ev.Message[idx:])
					return domain.DeliveryMR{URL: existingURL, State: "open"}, nil
				}
			}
		}
	}

	var targetRC domain.RepositoryContext
	var ghOwner, ghRepo string
	for _, rc := range run.RepositoryContexts() {
		if targetRepoID != "" && rc.RepositoryID != targetRepoID && !strings.EqualFold(rc.Name, targetRepoID) {
			continue
		}
		if o, r, ok := parseGitHubOwnerRepo(rc); ok {
			targetRC, ghOwner, ghRepo = rc, o, r
			break
		}
	}
	if ghOwner == "" && pid != "" {
		for _, r := range d.repo.Repositories() {
			if r.ProjectID != pid {
				continue
			}
			if targetRepoID != "" && r.ID != targetRepoID && !strings.EqualFold(r.Name, targetRepoID) {
				continue
			}
			rc := domain.RepositoryContext{
				RepositoryID:      r.ID,
				Provider:          r.Provider,
				Name:              r.Name,
				GongfengProjectID: r.GongfengProjectID,
				WebURL:            r.WebURL,
				CloneURL:          r.CloneURL,
				DefaultBranch:     r.DefaultBranch,
			}
			if o, repoName, ok := parseGitHubOwnerRepo(rc); ok {
				targetRC, ghOwner, ghRepo = rc, o, repoName
				break
			}
		}
	}
	if ghOwner == "" || ghRepo == "" {
		return domain.DeliveryMR{}, errors.New("当前运行未关联 GitHub 代码仓库")
	}

	diff := latestRunUnifiedDiff(run, targetRC.WorkspaceDir)
	if strings.TrimSpace(diff) == "" {
		return domain.DeliveryMR{}, errors.New("当前运行没有可提交的代码变更补丁（repository-patch）")
	}

	candidates := []int64{actorUID, run.ExecutionContext.ResponsibleUserID}
	if hasIssue && issue.AssigneeUserID > 0 {
		candidates = append(candidates, issue.AssigneeUserID)
	}
	if pid != "" {
		if p, ok := d.repo.Project(pid); ok && p.OwnerID > 0 {
			candidates = append(candidates, p.OwnerID)
		}
	}
	gitUser, gitToken := d.resolveGitCredForHost(ctx, "github.com", candidates...)
	if strings.TrimSpace(gitToken) == "" {
		return domain.DeliveryMR{}, errors.New("未找到可用的 GitHub 访问令牌，请先在「设置 -> Git 配置」中绑定 GitHub Token")
	}

	cloneURL := fmt.Sprintf("https://github.com/%s/%s.git", ghOwner, ghRepo)
	env := gitAuthEnvForURL(cloneURL, gitUser, gitToken)

	tmpDir, err := os.MkdirTemp("", "webuddy-gh-pr-*")
	if err != nil {
		return domain.DeliveryMR{}, fmt.Errorf("创建临时工作目录失败: %w", err)
	}
	defer os.RemoveAll(tmpDir)

	opCtx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()

	preferredBase := strings.TrimSpace(targetRC.BaseBranch)
	if preferredBase == "" {
		preferredBase = strings.TrimSpace(targetRC.DefaultBranch)
	}

	runGit := func(dir string, args ...string) (string, error) {
		cmd := exec.CommandContext(opCtx, "git", args...)
		if dir != "" {
			cmd.Dir = dir
		}
		cmd.Env = env
		var out bytes.Buffer
		cmd.Stdout = &out
		cmd.Stderr = &out
		if err := cmd.Run(); err != nil {
			redacted := strings.ReplaceAll(strings.TrimSpace(out.String()), gitToken, "***")
			return redacted, fmt.Errorf("%w: %s", err, redacted)
		}
		return strings.TrimSpace(out.String()), nil
	}

	repoDir := filepath.Join(tmpDir, "repo")
	cloned := false
	if preferredBase != "" {
		if _, err := runGit("", "clone", "--depth", "20", "--branch", preferredBase, cloneURL, repoDir); err == nil {
			cloned = true
		} else {
			_ = os.RemoveAll(repoDir)
		}
	}
	if !cloned {
		if _, err := runGit("", "clone", "--depth", "20", cloneURL, repoDir); err != nil {
			return domain.DeliveryMR{}, fmt.Errorf("克隆 GitHub 仓库失败: %v", err)
		}
	}

	actualBase, err := runGit(repoDir, "rev-parse", "--abbrev-ref", "HEAD")
	if err != nil || actualBase == "" || actualBase == "HEAD" {
		if preferredBase != "" {
			actualBase = preferredBase
		} else {
			actualBase = "main"
		}
	}

	workBranch := strings.TrimSpace(targetRC.WorkBranch)
	autoGeneratedBranch := false
	if workBranch == "" || workBranch == actualBase {
		suffix := sanitizeRepoSlug(run.ID)
		if len(suffix) > 20 {
			suffix = suffix[len(suffix)-20:]
		}
		workBranch = "webuddy/pr-" + suffix
		autoGeneratedBranch = true
	}

	// If continuing an existing work branch, fetch and build on top of remote HEAD so we never overwrite collaborators' commits.
	reusedRemoteBranch := false
	if !autoGeneratedBranch {
		if _, fetchErr := runGit(repoDir, "fetch", "--depth", "20", "origin", workBranch); fetchErr == nil {
			if _, coErr := runGit(repoDir, "checkout", "-B", workBranch, "FETCH_HEAD"); coErr == nil {
				reusedRemoteBranch = true
			}
		}
	}
	if !reusedRemoteBranch {
		if _, err := runGit(repoDir, "checkout", "-B", workBranch); err != nil {
			return domain.DeliveryMR{}, fmt.Errorf("创建工作分支 %s 失败: %v", workBranch, err)
		}
	}

	patchFile := filepath.Join(tmpDir, "changes.patch")
	if err := os.WriteFile(patchFile, []byte(diff), 0o600); err != nil {
		return domain.DeliveryMR{}, fmt.Errorf("写入补丁文件失败: %w", err)
	}

	if _, err := runGit(repoDir, "apply", "--3way", "--whitespace=nowarn", patchFile); err != nil {
		if _, err2 := runGit(repoDir, "apply", "--whitespace=nowarn", patchFile); err2 != nil {
			return domain.DeliveryMR{}, fmt.Errorf("应用代码补丁失败（基线可能已变更）: %v", err2)
		}
	}

	_, _ = runGit(repoDir, "config", "user.name", "Webuddy Bot")
	_, _ = runGit(repoDir, "config", "user.email", "webuddy-bot@users.noreply.github.com")
	if _, err := runGit(repoDir, "add", "-A"); err != nil {
		return domain.DeliveryMR{}, fmt.Errorf("暂存变更失败: %v", err)
	}
	statusOut, _ := runGit(repoDir, "status", "--porcelain")
	if strings.TrimSpace(statusOut) == "" {
		return domain.DeliveryMR{}, errors.New("补丁中的变更已存在于目标基线分支，无需重复提交")
	}

	prTitle := strings.TrimSpace(run.WorkflowSnapshot.Name)
	if hasIssue && strings.TrimSpace(issue.Title) != "" {
		prTitle = strings.TrimSpace(issue.Title)
	}
	if prTitle == "" {
		prTitle = "chore: automated delivery from Webuddy SOP (" + run.ID + ")"
	}
	commitMsg := prTitle + "\n\nDelivered by Webuddy Run " + run.ID
	if _, err := runGit(repoDir, "commit", "-m", commitMsg); err != nil {
		return domain.DeliveryMR{}, fmt.Errorf("提交 Git 变更失败: %v", err)
	}

	pushArgs := []string{"push", "origin", "HEAD:refs/heads/" + workBranch}
	if autoGeneratedBranch {
		pushArgs = []string{"push", "--force-with-lease", "origin", "HEAD:refs/heads/" + workBranch}
	}
	if _, err := runGit(repoDir, pushArgs...); err != nil {
		return domain.DeliveryMR{}, fmt.Errorf("推送分支 %s 到 GitHub 失败: %v", workBranch, err)
	}

	prBody := fmt.Sprintf("## Webuddy 自动化交付 PR\n\n- **关联运行**: `%s`\n- **SOP 流程**: %s\n- **源分支**: `%s` → `%s`\n",
		run.ID,
		strings.TrimSpace(run.WorkflowSnapshot.Name),
		workBranch,
		actualBase,
	)
	if hasIssue {
		prBody += fmt.Sprintf("- **关联需求**: #%d %s\n", issue.Number, strings.TrimSpace(issue.Title))
	}

	prNum, prURL, prState, err := openOrFindGitHubPullRequest(opCtx, gitToken, ghOwner, ghRepo, prTitle, prBody, workBranch, actualBase)
	if err != nil {
		return domain.DeliveryMR{}, err
	}

	mr := domain.DeliveryMR{
		RepositoryID: targetRC.RepositoryID,
		Repository:   ghRepo,
		Project:      "github:" + ghOwner + "/" + ghRepo,
		IID:          prNum,
		URL:          prURL,
		State:        prState,
		TargetBranch: actualBase,
	}

	if hasIssue {
		list := issue.DeliveryMRList()
		replaced := false
		for idx := range list {
			if list[idx].URL == mr.URL || list[idx].Project == mr.Project {
				list[idx] = mr
				replaced = true
				break
			}
		}
		if !replaced {
			list = append([]domain.DeliveryMR{mr}, list...)
		}
		issue.SetDeliveryMRs(list)
		issue.DeliveryUpdatedAt = time.Now().UTC()
		if issue.Status == "todo" || issue.Status == "backlog" || issue.Status == "in_progress" {
			issue.Status = "in_review"
		}
		issue.AppendOperation(domain.IssueOperation{
			ActorUserID: actorUID,
			Action:      "create_github_pr",
			Detail:      mr.URL,
		})
		_ = d.repo.PutIssue(issue)
	}

	return mr, nil
}

func openOrFindGitHubPullRequest(ctx context.Context, token, owner, repo, title, body, headBranch, baseBranch string) (int, string, string, error) {
	apiBase := "https://api.github.com"
	payload, _ := json.Marshal(map[string]any{
		"title": title,
		"body":  body,
		"head":  headBranch,
		"base":  baseBranch,
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, fmt.Sprintf("%s/repos/%s/%s/pulls", apiBase, owner, repo), bytes.NewReader(payload))
	if err != nil {
		return 0, "", "", err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, "", "", fmt.Errorf("请求 GitHub Pull Request API 失败: %w", err)
	}
	defer resp.Body.Close()
	respBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 64*1024))

	var prResp struct {
		Number  int    `json:"number"`
		HTMLURL string `json:"html_url"`
		State   string `json:"state"`
		Merged  bool   `json:"merged"`
		Message string `json:"message"`
	}
	_ = json.Unmarshal(respBytes, &prResp)

	if resp.StatusCode == http.StatusCreated || resp.StatusCode == http.StatusOK {
		st := "opened"
		if prResp.Merged {
			st = "merged"
		} else if prResp.State == "closed" {
			st = "closed"
		}
		return prResp.Number, prResp.HTMLURL, st, nil
	}

	// If PR already exists for head -> base (HTTP 422), look it up via GET /pulls.
	if resp.StatusCode == http.StatusUnprocessableEntity {
		q := url.Values{}
		q.Set("state", "open")
		q.Set("head", owner+":"+headBranch)
		q.Set("base", baseBranch)
		listReq, err := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf("%s/repos/%s/%s/pulls?%s", apiBase, owner, repo, q.Encode()), nil)
		if err == nil {
			listReq.Header.Set("Authorization", "Bearer "+token)
			listReq.Header.Set("Accept", "application/vnd.github+json")
			if listResp, err := http.DefaultClient.Do(listReq); err == nil {
				defer listResp.Body.Close()
				var items []struct {
					Number  int    `json:"number"`
					HTMLURL string `json:"html_url"`
					State   string `json:"state"`
				}
				if lb, _ := io.ReadAll(io.LimitReader(listResp.Body, 64*1024)); json.Unmarshal(lb, &items) == nil && len(items) > 0 {
					return items[0].Number, items[0].HTMLURL, "opened", nil
				}
			}
		}
	}

	msg := strings.TrimSpace(prResp.Message)
	if msg == "" {
		msg = fmt.Sprintf("HTTP %d", resp.StatusCode)
	}
	return 0, "", "", fmt.Errorf("创建 GitHub PR 失败: %s", msg)
}

func (h *runsHandlers) mergeGitHubPR(c *gin.Context) {
	runID := strings.TrimSpace(c.Param("id"))
	user, ok := h.requestUser(c.Request, true)
	if !ok {
		return
	}
	run, found := h.repo.RunState(runID)
	if !found {
		c.JSON(http.StatusNotFound, gin.H{"error": "运行不存在"})
		return
	}
	var issue domain.Issue
	var hasIssue bool
	if iid := strings.TrimSpace(run.ExecutionContext.IssueID); iid != "" {
		issue, hasIssue = h.repo.Issue(iid)
	}
	pid := strings.TrimSpace(run.WorkflowSnapshot.ProjectID)
	if pid == "" {
		pid = strings.TrimSpace(run.ExecutionContext.ProjectID)
	}
	if hasIssue && pid == "" {
		pid = strings.TrimSpace(issue.ProjectID)
	}
	if authRequired() && pid != "" && !h.requireProjectWriter(c, pid) {
		return
	}
	var reqBody struct {
		AutoRelease  bool   `json:"autoRelease"`
		ReleaseTag   string `json:"releaseTag"`
		ReleaseName  string `json:"releaseName"`
		ForceMerge   bool   `json:"forceMerge"`
		RepositoryID string `json:"repositoryId"`
		PRURL        string `json:"prUrl"`
	}
	_ = c.ShouldBindJSON(&reqBody)

	if !reqBody.ForceMerge && pid != "" {
		for _, rev := range h.repo.CodeReviews(pid, 30) {
			if strings.TrimSpace(rev.SupersededBy) != "" {
				continue
			}
			linked := (strings.TrimSpace(rev.RunID) != "" && rev.RunID == runID) ||
				(hasIssue && strings.TrimSpace(rev.IssueID) != "" && rev.IssueID == issue.ID)
			if !linked {
				continue
			}
			if strings.EqualFold(rev.Verdict, "fail") || len(rev.Blocking) > 0 {
				c.JSON(http.StatusConflict, gin.H{
					"error":       fmt.Sprintf("关联的代码审查「%s」仍有 %d 个阻断项未解除，请先前往「代码审查」处理或显式确认放行合入", firstNonEmpty(rev.Title, rev.ID), len(rev.Blocking)),
					"gateBlocked": true,
					"reviewId":    rev.ID,
				})
				return
			}
			break
		}
	}

	prURL := strings.TrimSpace(reqBody.PRURL)
	if prURL == "" && hasIssue {
		if reqBody.RepositoryID != "" {
			for _, m := range issue.DeliveryMRs {
				if m.RepositoryID == reqBody.RepositoryID && strings.TrimSpace(m.URL) != "" {
					prURL = strings.TrimSpace(m.URL)
					break
				}
			}
		}
		if prURL == "" {
			for _, m := range issue.DeliveryMRs {
				if !strings.EqualFold(m.State, "merged") && strings.TrimSpace(m.URL) != "" {
					prURL = strings.TrimSpace(m.URL)
					break
				}
			}
		}
		if prURL == "" {
			prURL = strings.TrimSpace(issue.DeliveryMRURL)
		}
	}
	if prURL == "" {
		for _, ev := range run.Events {
			if ev.Type == "autonomy.pr_created" {
				if idx := strings.Index(ev.Message, "https://github.com/"); idx >= 0 {
					prURL = strings.TrimSpace(ev.Message[idx:])
					break
				}
			}
		}
	}
	u, err := url.Parse(prURL)
	if err != nil || !strings.Contains(strings.ToLower(u.Host), "github.com") {
		c.JSON(http.StatusBadRequest, gin.H{"error": "当前运行没有可合入的 GitHub PR"})
		return
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	if len(parts) < 4 || parts[2] != "pull" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "GitHub PR 地址格式无效: " + prURL})
		return
	}
	owner, repoName, prNum := parts[0], parts[1], parts[3]
	candidates := []int64{user.ID, run.ExecutionContext.ResponsibleUserID}
	if pid != "" {
		if p, ok := h.repo.Project(pid); ok && p.OwnerID > 0 {
			candidates = append(candidates, p.OwnerID)
		}
	}
	_, gitToken := h.deps.resolveGitCredForHost(c.Request.Context(), "github.com", candidates...)
	if strings.TrimSpace(gitToken) == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "未找到可用的 GitHub 访问令牌，请先在个人配置中绑定 GitHub Token"})
		return
	}
	apiBase := "https://api.github.com"
	if !strings.EqualFold(u.Host, "github.com") {
		apiBase = "https://" + u.Host + "/api/v3"
	}
	bodyBytes, _ := json.Marshal(map[string]any{"merge_method": "merge"})
	req, err := http.NewRequestWithContext(c.Request.Context(), http.MethodPut, fmt.Sprintf("%s/repos/%s/%s/pulls/%s/merge", apiBase, owner, repoName, prNum), bytes.NewReader(bodyBytes))
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	req.Header.Set("Authorization", "Bearer "+gitToken)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"error": "请求 GitHub Merge API 失败: " + err.Error()})
		return
	}
	defer resp.Body.Close()
	respRaw, _ := io.ReadAll(io.LimitReader(resp.Body, 32*1024))
	var mergeResp struct {
		Merged  bool   `json:"merged"`
		Message string `json:"message"`
	}
	_ = json.Unmarshal(respRaw, &mergeResp)
	if resp.StatusCode != http.StatusOK && !strings.Contains(strings.ToLower(mergeResp.Message), "already merged") {
		msg := strings.TrimSpace(mergeResp.Message)
		if msg == "" {
			msg = fmt.Sprintf("HTTP %d", resp.StatusCode)
		}
		c.JSON(http.StatusBadRequest, gin.H{"error": "合并 GitHub PR 失败: " + msg})
		return
	}
	if hasIssue {
		updatedMRs := make([]domain.DeliveryMR, 0, len(issue.DeliveryMRs)+1)
		matched := false
		for _, existing := range issue.DeliveryMRs {
			if strings.EqualFold(strings.TrimSpace(existing.URL), prURL) {
				existing.State = "merged"
				matched = true
			}
			updatedMRs = append(updatedMRs, existing)
		}
		if !matched {
			updatedMRs = append(updatedMRs, domain.DeliveryMR{RepositoryID: strings.TrimSpace(reqBody.RepositoryID), URL: prURL, State: "merged"})
		}
		_ = h.repo.MarkIssueDeliveredFromSOPMRs(issue.ID, updatedMRs, time.Now().UTC())
	}
	h.engine.AppendRunEventIfGeneration(runID, "", 0, "autonomy.pr_merged", "✅ 已在 Webuddy 站内一键合入 GitHub PR #"+prNum+"，并自动触发知识库增量同步："+prURL)

	releaseURL := ""
	releaseTag := strings.TrimSpace(reqBody.ReleaseTag)
	releaseErr := ""
	if reqBody.AutoRelease || releaseTag != "" {
		if releaseTag == "" {
			releaseTag = fmt.Sprintf("v%s-pr%s", time.Now().UTC().Format("20060102.1504"), prNum)
		}
		relTitle := strings.TrimSpace(reqBody.ReleaseName)
		if relTitle == "" {
			if hasIssue && strings.TrimSpace(issue.Title) != "" {
				relTitle = fmt.Sprintf("%s (%s)", releaseTag, strings.TrimSpace(issue.Title))
			} else {
				relTitle = fmt.Sprintf("Release %s (PR #%s)", releaseTag, prNum)
			}
		}
		relPayload := map[string]any{
			"tag_name":               releaseTag,
			"name":                   relTitle,
			"generate_release_notes": true,
		}
		if baseBr := strings.TrimSpace(run.Repository.BaseBranch); baseBr != "" {
			relPayload["target_commitish"] = baseBr
		}
		relBytes, _ := json.Marshal(relPayload)
		relReq, rErr := http.NewRequestWithContext(c.Request.Context(), http.MethodPost, fmt.Sprintf("%s/repos/%s/%s/releases", apiBase, owner, repoName), bytes.NewReader(relBytes))
		if rErr == nil {
			relReq.Header.Set("Authorization", "Bearer "+gitToken)
			relReq.Header.Set("Accept", "application/vnd.github+json")
			relReq.Header.Set("Content-Type", "application/json")
			relReq.Header.Set("X-GitHub-Api-Version", "2022-11-28")
			if relResp, doErr := http.DefaultClient.Do(relReq); doErr == nil {
				relRaw, _ := io.ReadAll(io.LimitReader(relResp.Body, 32*1024))
				relResp.Body.Close()
				var relObj struct {
					HTMLURL string `json:"html_url"`
					Message string `json:"message"`
				}
				_ = json.Unmarshal(relRaw, &relObj)
				if relResp.StatusCode == http.StatusCreated && strings.TrimSpace(relObj.HTMLURL) != "" {
					releaseURL = strings.TrimSpace(relObj.HTMLURL)
					h.engine.AppendRunEventIfGeneration(runID, "", 0, "autonomy.release_created", "🚀 已自动创建 GitHub Release "+releaseTag+"："+releaseURL)
				} else {
					releaseErr = firstNonEmpty(strings.TrimSpace(relObj.Message), fmt.Sprintf("HTTP %d", relResp.StatusCode))
				}
			} else {
				releaseErr = doErr.Error()
			}
		}
	}

	if pid != "" {
		_ = h.deps.startAsyncKBBatchUpdate("pr-merge-sync", pid, 3, "", false)
	}
	defaultEventHub.publish("run_changed", pid, runID)
	c.JSON(http.StatusOK, gin.H{
		"ok":         true,
		"merged":     true,
		"url":        prURL,
		"prNumber":   prNum,
		"releaseUrl": releaseURL,
		"releaseTag": releaseTag,
		"releaseErr": releaseErr,
	})
}

func (h *runsHandlers) markRunPatchDelivered(c *gin.Context) {
	runID := strings.TrimSpace(c.Param("id"))
	if _, ok := h.requestUser(c.Request, true); !ok {
		return
	}
	run, found := h.repo.RunState(runID)
	if !found {
		c.JSON(http.StatusNotFound, gin.H{"error": "运行不存在"})
		return
	}
	iid := strings.TrimSpace(run.ExecutionContext.IssueID)
	issue, hasIssue := h.repo.Issue(iid)
	pid := strings.TrimSpace(run.WorkflowSnapshot.ProjectID)
	if pid == "" {
		pid = strings.TrimSpace(run.ExecutionContext.ProjectID)
	}
	if hasIssue && pid == "" {
		pid = strings.TrimSpace(issue.ProjectID)
	}
	if authRequired() && pid != "" && !h.requireProjectWriter(c, pid) {
		return
	}
	if !hasIssue {
		c.JSON(http.StatusBadRequest, gin.H{"error": "当前运行未绑定需求，无需确认补丁闭环"})
		return
	}
	mr := domain.DeliveryMR{URL: "patch://" + runID, State: "merged"}
	if err := h.repo.MarkIssueDeliveredFromSOPMRs(issue.ID, []domain.DeliveryMR{mr}, time.Now().UTC()); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	h.engine.AppendRunEventIfGeneration(runID, "", 0, "autonomy.pr_merged", "✅ 已确认代码补丁线下合入并完成交付闭环，已自动触发知识库增量同步")
	if pid != "" {
		_ = h.deps.startAsyncKBBatchUpdate("patch-delivered-sync", pid, 3, "", false)
	}
	defaultEventHub.publish("run_changed", pid, runID)
	c.JSON(http.StatusOK, gin.H{"ok": true, "delivered": true, "issueId": issue.ID})
}

func (h *runsHandlers) revertGitHubPR(c *gin.Context) {
	runID := strings.TrimSpace(c.Param("id"))
	user, ok := h.requestUser(c.Request, true)
	if !ok {
		return
	}
	run, found := h.repo.RunState(runID)
	if !found {
		c.JSON(http.StatusNotFound, gin.H{"error": "运行不存在"})
		return
	}
	var issue domain.Issue
	var hasIssue bool
	if iid := strings.TrimSpace(run.ExecutionContext.IssueID); iid != "" {
		issue, hasIssue = h.repo.Issue(iid)
	}
	pid := strings.TrimSpace(run.WorkflowSnapshot.ProjectID)
	if pid == "" {
		pid = strings.TrimSpace(run.ExecutionContext.ProjectID)
	}
	if hasIssue && pid == "" {
		pid = strings.TrimSpace(issue.ProjectID)
	}
	if authRequired() && pid != "" && !h.requireProjectWriter(c, pid) {
		return
	}
	var reqBody struct {
		RepositoryID string `json:"repositoryId"`
		PRURL        string `json:"prUrl"`
	}
	_ = c.ShouldBindJSON(&reqBody)
	prURL := strings.TrimSpace(reqBody.PRURL)
	if prURL == "" && hasIssue {
		if reqBody.RepositoryID != "" {
			for _, m := range issue.DeliveryMRs {
				if m.RepositoryID == reqBody.RepositoryID && strings.TrimSpace(m.URL) != "" {
					prURL = strings.TrimSpace(m.URL)
					break
				}
			}
		}
		if prURL == "" {
			for _, m := range issue.DeliveryMRs {
				if !strings.EqualFold(m.State, "merged") && strings.TrimSpace(m.URL) != "" {
					prURL = strings.TrimSpace(m.URL)
					break
				}
			}
		}
		if prURL == "" {
			prURL = strings.TrimSpace(issue.DeliveryMRURL)
		}
	}
	if prURL == "" {
		for _, ev := range run.Events {
			if ev.Type == "autonomy.pr_created" || ev.Type == "autonomy.pr_merged" {
				if idx := strings.Index(ev.Message, "https://github.com/"); idx >= 0 {
					prURL = strings.TrimSpace(ev.Message[idx:])
					break
				}
			}
		}
	}
	u, err := url.Parse(prURL)
	if err != nil || !strings.Contains(strings.ToLower(u.Host), "github.com") {
		c.JSON(http.StatusBadRequest, gin.H{"error": "当前运行没有可回滚的 GitHub PR"})
		return
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	if len(parts) < 4 || parts[2] != "pull" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "GitHub PR 地址格式无效"})
		return
	}
	owner, repoName, prNum := parts[0], parts[1], parts[3]
	candidates := []int64{user.ID, run.ExecutionContext.ResponsibleUserID}
	if pid != "" {
		if p, ok := h.repo.Project(pid); ok && p.OwnerID > 0 {
			candidates = append(candidates, p.OwnerID)
		}
	}
	gitUser, gitToken := h.deps.resolveGitCredForHost(c.Request.Context(), "github.com", candidates...)
	if strings.TrimSpace(gitToken) == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "未找到可用的 GitHub 访问令牌，请先在个人配置中绑定 GitHub Token"})
		return
	}
	apiBase := "https://api.github.com"
	if !strings.EqualFold(u.Host, "github.com") {
		apiBase = "https://" + u.Host + "/api/v3"
	}
	getReq, _ := http.NewRequestWithContext(c.Request.Context(), http.MethodGet, fmt.Sprintf("%s/repos/%s/%s/pulls/%s", apiBase, owner, repoName, prNum), nil)
	getReq.Header.Set("Authorization", "Bearer "+gitToken)
	getReq.Header.Set("Accept", "application/vnd.github+json")
	getResp, err := http.DefaultClient.Do(getReq)
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"error": "查询 GitHub PR 失败: " + err.Error()})
		return
	}
	prRaw, _ := io.ReadAll(io.LimitReader(getResp.Body, 64*1024))
	getResp.Body.Close()
	var prInfo struct {
		Merged         bool   `json:"merged"`
		MergeCommitSHA string `json:"merge_commit_sha"`
		Title          string `json:"title"`
		Base           struct {
			Ref string `json:"ref"`
		} `json:"base"`
	}
	_ = json.Unmarshal(prRaw, &prInfo)
	if !prInfo.Merged || strings.TrimSpace(prInfo.MergeCommitSHA) == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "该 PR 尚未合入，无需创建回滚 PR"})
		return
	}
	baseBranch := firstNonEmpty(strings.TrimSpace(prInfo.Base.Ref), "main")
	tmpDir, err := os.MkdirTemp("", "webuddy-revert-*")
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	defer os.RemoveAll(tmpDir)

	cloneURL := fmt.Sprintf("https://%s/%s/%s.git", u.Host, owner, repoName)
	gitEnv := gitAuthEnvForURL(cloneURL, gitUser, gitToken)
	runGit := func(dir string, args ...string) (string, error) {
		cmd := exec.CommandContext(c.Request.Context(), "git", args...)
		cmd.Dir = dir
		cmd.Env = gitEnv
		out, gerr := cmd.CombinedOutput()
		return strings.TrimSpace(string(out)), gerr
	}
	if out, gerr := runGit(tmpDir, "clone", "--depth=20", "--branch", baseBranch, cloneURL, "repo"); gerr != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "克隆仓库准备回滚失败: " + clipBuildOutput([]byte(out))})
		return
	}
	repoDir := filepath.Join(tmpDir, "repo")
	_, _ = runGit(repoDir, "config", "user.name", firstNonEmpty(user.LoginName, "Webuddy Bot"))
	_, _ = runGit(repoDir, "config", "user.email", firstNonEmpty(user.LoginName, "webuddy")+"@webuddy.local")
	revertBranch := fmt.Sprintf("webuddy/revert-pr-%s-%d", prNum, time.Now().UTC().Unix()%100000)
	if out, gerr := runGit(repoDir, "checkout", "-b", revertBranch); gerr != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "创建回滚分支失败: " + clipBuildOutput([]byte(out))})
		return
	}
	if _, gerr := runGit(repoDir, "revert", "-m", "1", "--no-edit", prInfo.MergeCommitSHA); gerr != nil {
		_, _ = runGit(repoDir, "revert", "--abort")
		if out2, gerr2 := runGit(repoDir, "revert", "--no-edit", prInfo.MergeCommitSHA); gerr2 != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "自动回滚存在冲突，请手工处理: " + clipBuildOutput([]byte(out2))})
			return
		}
	}
	if out, gerr := runGit(repoDir, "push", "origin", revertBranch); gerr != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "推送回滚分支失败: " + clipBuildOutput([]byte(out))})
		return
	}
	prTitle := fmt.Sprintf("Revert #%s: %s", prNum, firstNonEmpty(strings.TrimSpace(prInfo.Title), "Webuddy delivery"))
	prBody := fmt.Sprintf("由 Webuddy 控制面一键发起的回滚 PR，用于撤销已合入的 PR #%s（`%s`）。", prNum, prInfo.MergeCommitSHA)
	newNum, newURL, _, perr := openOrFindGitHubPullRequest(c.Request.Context(), gitToken, owner, repoName, prTitle, prBody, revertBranch, baseBranch)
	if perr != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": perr.Error()})
		return
	}
	h.engine.AppendRunEventIfGeneration(runID, "", 0, "autonomy.pr_reverted", fmt.Sprintf("⏪ 已一键创建回滚 PR #%d（撤销 #%s）：%s", newNum, prNum, newURL))
	defaultEventHub.publish("run_changed", pid, runID)
	c.JSON(http.StatusOK, gin.H{"ok": true, "url": newURL, "prNumber": newNum, "branch": revertBranch})
}
