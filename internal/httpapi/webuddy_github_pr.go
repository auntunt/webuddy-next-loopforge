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
	"regexp"
	"strings"
	"time"

	"agentflow/internal/domain"

	"github.com/gin-gonic/gin"
)

var (
	prURLInTextPattern = regexp.MustCompile(`https?://[^\s<>"')]+/(?:pull|pulls|pull-requests|-/merge_requests|merge_requests)/\d+(?:[/?#][^\s<>"')]*)?`)
	gitTestRepoRewrite func(string) string
)

func extractPRURLFromMessage(msg string) string {
	return strings.TrimSpace(prURLInTextPattern.FindString(msg))
}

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
	if h.engine != nil && strings.TrimSpace(mr.URL) != "" {
		alreadyRecorded := false
		for _, ev := range run.Events {
			if ev.Type == "autonomy.pr_created" && strings.Contains(ev.Message, mr.URL) {
				alreadyRecorded = true
				break
			}
		}
		if !alreadyRecorded {
			h.engine.AppendRunEventIfGeneration(runID, "", 0, "autonomy.pr_created", "🤖 已推送独立分支并创建 PR/MR，等待审阅合入："+mr.URL)
		}
	}
	if pid != "" {
		defaultEventHub.publish("run_changed", pid, runID)
	}
	c.JSON(http.StatusOK, gin.H{
		"ok":  true,
		"mr":  mr,
		"url": mr.URL,
	})
}

func resolveRemoteForgeRepo(rc domain.RepositoryContext) (gitForgeRepo, bool) {
	fr, ok := parseForgeRepoFromRepository(domain.Repository{
		ID:                rc.RepositoryID,
		Provider:          rc.Provider,
		Name:              rc.Name,
		GongfengProjectID: rc.GongfengProjectID,
		WebURL:            rc.WebURL,
		CloneURL:          rc.CloneURL,
		DefaultBranch:     rc.DefaultBranch,
		LocalPath:         rc.WorkspaceDir,
	})
	if !ok || strings.TrimSpace(fr.Origin) == "" || fr.Provider == "gongfeng" {
		return gitForgeRepo{}, false
	}
	target := firstNonEmpty(strings.TrimSpace(fr.CloneURL), strings.TrimSpace(fr.WebURL))
	if target == "" {
		return gitForgeRepo{}, false
	}
	if isSyntheticOrLocalLoopbackHost(target) && strings.TrimSpace(forgeTestAPIBase) == "" && gitTestRepoRewrite == nil {
		return gitForgeRepo{}, false
	}
	return fr, true
}

func parseGitHubOwnerRepo(rc domain.RepositoryContext) (owner, repo string, ok bool) {
	fr, valid := resolveRemoteForgeRepo(rc)
	if !valid || fr.Provider != "github" {
		return "", "", false
	}
	return fr.Owner, fr.Repo, true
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
	diff, _ := runUnifiedDiffStatus(run, repoDir)
	return diff
}

func runUnifiedDiffStatus(run domain.Run, repoDir string) (string, bool) {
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
			return diff, strings.Contains(a.Content, "\n... (diff truncated at ")
		}
	}
	for i := len(run.Artifacts) - 1; i >= 0; i-- {
		a := run.Artifacts[i]
		isPatch := a.Name == "repository-patch" || strings.HasSuffix(strings.ToLower(a.Path), ".patch") || strings.HasSuffix(strings.ToLower(a.Name), ".patch")
		if !isPatch {
			continue
		}
		if diff := extractUnifiedDiffFromArtifactContent(a.Content); diff != "" {
			return diff, strings.Contains(a.Content, "\n... (diff truncated at ")
		}
	}
	return "", false
}

// createGitHubPRFromRunPatch materializes a Runner's repository-patch (or live workspace /
// already-pushed work branch) onto a remote branch and opens (or reuses) a PR/MR on any
// supported remote Git forge (GitHub, Gitee, GitLab, Gitea, GitBucket, Bitbucket).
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

	var targetRC domain.RepositoryContext
	var fr gitForgeRepo
	var hasForge bool
	for _, rc := range run.RepositoryContexts() {
		if targetRepoID != "" && rc.RepositoryID != targetRepoID && !strings.EqualFold(rc.Name, targetRepoID) {
			continue
		}
		if parsed, ok := resolveRemoteForgeRepo(rc); ok {
			targetRC, fr, hasForge = rc, parsed, true
			break
		}
	}
	if !hasForge && pid != "" {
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
			if parsed, ok := resolveRemoteForgeRepo(rc); ok {
				targetRC, fr, hasForge = rc, parsed, true
				break
			}
		}
	}
	if !hasForge || fr.Host == "" || fr.FullPath == "" {
		return domain.DeliveryMR{}, errors.New("当前运行未关联可推送的远端 Git 代码仓库")
	}

	// Only return an existing PR idempotently when this exact run already recorded one for this repo.
	if actorUID == 0 {
		for _, ev := range run.Events {
			if ev.Type == "autonomy.pr_created" {
				if existingURL := extractPRURLFromMessage(ev.Message); existingURL != "" && strings.Contains(strings.ToLower(existingURL), "/"+strings.ToLower(fr.FullPath)+"/") {
					return domain.DeliveryMR{
						RepositoryID: targetRC.RepositoryID,
						Repository:   fr.Repo,
						URL:          existingURL,
						State:        "opened",
					}, nil
				}
			}
		}
	}

	if fr.Provider == "github" {
		if _, err := githubDeliveryHead(fr, ""); err != nil {
			return domain.DeliveryMR{}, err
		}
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
	gitUser, gitToken := d.resolveForgeCred(ctx, fr.Host, candidates...)
	if strings.TrimSpace(gitToken) == "" {
		return domain.DeliveryMR{}, fmt.Errorf("未找到远端 Git 仓库 (%s) 的访问令牌，请先在「个人设置 -> Git 访问令牌」中为 %s 绑定个人访问令牌 (PAT)", fr.Host, fr.Host)
	}
	pushUser := forgeGitUsername(fr.Provider, gitUser)

	prTitle := strings.TrimSpace(run.WorkflowSnapshot.Name)
	if hasIssue && strings.TrimSpace(issue.Title) != "" {
		prTitle = strings.TrimSpace(issue.Title)
	}
	if prTitle == "" && strings.TrimSpace(run.Input) != "" {
		prTitle = strings.TrimSpace(run.Input)
		if runes := []rune(prTitle); len(runes) > 72 {
			prTitle = string(runes[:72]) + "…"
		}
	}
	if prTitle == "" {
		prTitle = "chore: automated delivery from Webuddy (" + run.ID + ")"
	}

	diff, diffTruncated := runUnifiedDiffStatus(run, targetRC.WorkspaceDir)
	preferredBase := firstNonEmpty(strings.TrimSpace(targetRC.BaseBranch), strings.TrimSpace(targetRC.DefaultBranch), "main")
	workBranch := strings.TrimSpace(targetRC.WorkBranch)
	actualBase := preferredBase
	branchReadyOnRemote := false

	opCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()

	// Path 1: If patch is missing or truncated while the workspace may still be live (e.g. right after coding),
	// try pushing the live workspace branch directly.
	if (strings.TrimSpace(diff) == "" || diffTruncated) && d.engine != nil && (run.IsWorkspace() || run.Status == "waiting" || run.Status == "failed" || run.Status == "running") {
		var pushUID int64
		for _, uid := range candidates {
			if uid > 0 {
				pushUID = uid
				break
			}
		}
		if pushUID > 0 {
			if heads, pushErr := d.engine.PushConversationWorkspace(opCtx, run.ID, pushUID, firstNonEmpty(gitUser, "Webuddy Bot"), "webuddy-bot@webuddy.local", prTitle, ""); pushErr == nil {
				for _, h := range heads {
					matchesRepo := (targetRC.RepositoryID != "" && h.RepositoryID == targetRC.RepositoryID) ||
						(targetRC.Name != "" && strings.EqualFold(h.Name, targetRC.Name)) ||
						len(heads) == 1
					if matchesRepo && strings.TrimSpace(h.WorkBranch) != "" {
						workBranch = strings.TrimSpace(h.WorkBranch)
						branchReadyOnRemote = true
						break
					}
				}
			}
		}
	}

	remoteTarget := strings.TrimSpace(fr.CloneURL)
	if gitTestRepoRewrite != nil {
		remoteTarget = gitTestRepoRewrite(remoteTarget)
	}
	env := gitAuthEnvForURL(fr.CloneURL, pushUser, gitToken)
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

	// Path 2: Check whether the agent already committed and pushed a work branch ahead of base.
	if !branchReadyOnRemote && strings.TrimSpace(diff) == "" {
		if workBranch != "" && workBranch != preferredBase && remoteTarget != "" {
			if lsOut, lsErr := runGit("", "ls-remote", "--heads", remoteTarget, workBranch, preferredBase); lsErr == nil && lsOut != "" {
				var workSHA, baseSHA string
				for _, line := range strings.Split(lsOut, "\n") {
					fields := strings.Fields(line)
					if len(fields) < 2 {
						continue
					}
					switch fields[1] {
					case "refs/heads/" + workBranch:
						workSHA = fields[0]
					case "refs/heads/" + preferredBase:
						baseSHA = fields[0]
					}
				}
				if workSHA != "" && workSHA != baseSHA {
					branchReadyOnRemote = true
				}
			}
		}
		if !branchReadyOnRemote {
			return domain.DeliveryMR{}, errors.New("当前运行没有可提交的代码变更（既无 repository-patch 补丁，也未检测到已推送的工作分支改动）")
		}
	}

	// Path 3: Materialize repository-patch onto a clean clone and push to remote.
	if !branchReadyOnRemote {
		if diffTruncated {
			return domain.DeliveryMR{}, errors.New("当前代码补丁超过 512KB 已被截断且运行工作区已回收，请在工作区仍保留时点击提交 PR，或下载补丁手工合入")
		}
		tmpDir, err := os.MkdirTemp("", "webuddy-forge-pr-*")
		if err != nil {
			return domain.DeliveryMR{}, fmt.Errorf("创建临时工作目录失败: %w", err)
		}
		defer os.RemoveAll(tmpDir)

		repoDir := filepath.Join(tmpDir, "repo")
		cloned := false
		if preferredBase != "" {
			if _, err := runGit("", "clone", "--depth", "20", "--branch", preferredBase, remoteTarget, repoDir); err == nil {
				cloned = true
			} else {
				_ = os.RemoveAll(repoDir)
			}
		}
		if !cloned {
			if _, err := runGit("", "clone", "--depth", "20", remoteTarget, repoDir); err != nil {
				return domain.DeliveryMR{}, fmt.Errorf("克隆远端 Git 仓库失败: %v", err)
			}
		}

		if cur, err := runGit(repoDir, "rev-parse", "--abbrev-ref", "HEAD"); err == nil && cur != "" && cur != "HEAD" {
			actualBase = cur
		}

		autoGeneratedBranch := false
		if workBranch == "" || workBranch == actualBase {
			suffix := sanitizeRepoSlug(run.ID)
			if len(suffix) > 20 {
				suffix = suffix[len(suffix)-20:]
			}
			workBranch = "webuddy/pr-" + suffix
			autoGeneratedBranch = true
		}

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

		commitMsg := prTitle + "\n\nDelivered by Webuddy Run " + run.ID
		if _, err := runGit(repoDir, "commit", "-m", commitMsg); err != nil {
			return domain.DeliveryMR{}, fmt.Errorf("提交 Git 变更失败: %v", err)
		}

		pushArgs := []string{"push", "origin", "HEAD:refs/heads/" + workBranch}
		if autoGeneratedBranch {
			pushArgs = []string{"push", "--force-with-lease", "origin", "HEAD:refs/heads/" + workBranch}
		}
		if _, err := runGit(repoDir, pushArgs...); err != nil {
			return domain.DeliveryMR{}, fmt.Errorf("推送分支 %s 到远端仓库失败: %v", workBranch, err)
		}
	}

	if workBranch == "" || workBranch == actualBase {
		return domain.DeliveryMR{}, fmt.Errorf("工作分支与目标分支相同 (%s)，无法创建 PR", actualBase)
	}

	prBody := fmt.Sprintf("## Webuddy 自动化交付 PR\n\n- **关联运行**: `%s`\n- **流程 / 模式**: %s\n- **源分支**: `%s` → `%s`\n",
		run.ID,
		firstNonEmpty(strings.TrimSpace(run.WorkflowSnapshot.Name), strings.TrimSpace(run.Kind)),
		workBranch,
		actualBase,
	)
	if hasIssue {
		prBody += fmt.Sprintf("- **关联需求**: #%d %s\n", issue.Number, strings.TrimSpace(issue.Title))
	}

	var mr domain.DeliveryMR
	if fr.Provider == "github" {
		ghAPIBase := strings.TrimRight(githubAPIBase, "/")
		if !strings.EqualFold(fr.Host, "github.com") {
			ghAPIBase = fr.Origin + "/api/v3"
		}
		if strings.TrimSpace(forgeTestAPIBase) != "" {
			ghAPIBase = strings.TrimRight(strings.TrimSpace(forgeTestAPIBase), "/")
		}
		headBranch, headErr := githubDeliveryHead(fr, workBranch)
		if headErr != nil {
			return domain.DeliveryMR{}, headErr
		}
		prNum, prURL, prState, perr := openOrFindGitHubPullRequest(opCtx, ghAPIBase, gitToken, fr.Owner, fr.Repo, prTitle, prBody, headBranch, actualBase)
		if perr != nil {
			return domain.DeliveryMR{}, perr
		}
		mr = domain.DeliveryMR{
			RepositoryID: targetRC.RepositoryID,
			Repository:   fr.Repo,
			Project:      "github:" + fr.FullPath,
			IID:          prNum,
			URL:          prURL,
			State:        prState,
			TargetBranch: actualBase,
		}
	} else {
		createdMR, perr := forgeCreateOrFindPR(opCtx, fr, pushUser, gitToken, workBranch, actualBase, prTitle, prBody)
		if perr != nil {
			return domain.DeliveryMR{}, perr
		}
		createdMR.RepositoryID = targetRC.RepositoryID
		createdMR.Repository = fr.Repo
		if createdMR.Project == "" {
			createdMR.Project = fr.FullPath
		}
		if createdMR.TargetBranch == "" {
			createdMR.TargetBranch = actualBase
		}
		mr = createdMR
	}

	if hasIssue {
		list := issue.DeliveryMRList()
		replaced := false
		for idx := range list {
			if list[idx].URL == mr.URL || (list[idx].Project != "" && list[idx].Project == mr.Project) {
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
			Action:      "create_pr",
			Detail:      mr.URL,
		})
		_ = d.repo.PutIssue(issue)
		if project, iid, parsedURL, ok := domain.ParseDeliveryMRURL(mr.URL); ok {
			_ = d.repo.EnsureMRDeliveryState(project, iid, parsedURL, issue.ID)
			if actorUID > 0 {
				_ = d.repo.SetMRDeliveryRegisteredBy(project, iid, actorUID)
			}
		}
	}

	return mr, nil
}

// githubDeliveryHead separates a configured fork push remote from the upstream
// PR target. GitHub requires owner:branch for a cross-repository PR.
func githubDeliveryHead(target gitForgeRepo, branch string) (string, error) {
	push, ok := parseForgeRepoFromRepository(domain.Repository{Provider: "github", CloneURL: target.CloneURL})
	if !ok || !strings.EqualFold(push.Host, target.Host) {
		return "", errors.New("GitHub 推送仓库与 PR 目标主机不一致，请检查仓库配置")
	}
	if strings.EqualFold(push.FullPath, target.FullPath) {
		return branch, nil
	}
	if strings.Contains(push.Owner, "/") {
		return "", errors.New("GitHub fork 所有者无效，请检查仓库配置")
	}
	return push.Owner + ":" + branch, nil
}

func openOrFindGitHubPullRequest(ctx context.Context, apiBase, token, owner, repo, title, body, headBranch, baseBranch string) (int, string, string, error) {
	if strings.TrimSpace(apiBase) == "" {
		apiBase = "https://api.github.com"
	}
	apiBase = strings.TrimRight(apiBase, "/")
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
		qualifiedHead := headBranch
		if !strings.Contains(qualifiedHead, ":") {
			qualifiedHead = owner + ":" + qualifiedHead
		}
		q.Set("head", qualifiedHead)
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
		CheckOnly    bool   `json:"checkOnly"`
		RepositoryID string `json:"repositoryId"`
		PRURL        string `json:"prUrl"`
	}
	if err := c.ShouldBindJSON(&reqBody); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "无效的合入请求"})
		return
	}

	if !reqBody.CheckOnly && !reqBody.ForceMerge && pid != "" {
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
				if foundURL := extractPRURLFromMessage(ev.Message); foundURL != "" {
					prURL = foundURL
					break
				}
			}
		}
	}
	ref, okRef := parseForgePRURL(prURL)
	if !okRef || ref.Host == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "当前运行没有可合入的远端 PR/MR"})
		return
	}
	prNum := ref.Number
	candidates := []int64{user.ID, run.ExecutionContext.ResponsibleUserID}
	if pid != "" {
		if p, ok := h.repo.Project(pid); ok && p.OwnerID > 0 {
			candidates = append(candidates, p.OwnerID)
		}
	}
	gitUser, gitToken := h.deps.resolveForgeCred(c.Request.Context(), ref.Host, candidates...)
	if strings.TrimSpace(gitToken) == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": fmt.Sprintf("未找到 %s 的访问令牌，请在「个人设置 -> Git 访问令牌」绑定 PAT", ref.Host)})
		return
	}

	if ref.Provider == "github" {
		apiBase := "https://api.github.com"
		if !strings.EqualFold(ref.Host, "github.com") {
			apiBase = ref.Origin + "/api/v3"
		}
		if forgeTestAPIBase != "" {
			apiBase = strings.TrimRight(forgeTestAPIBase, "/")
		}
		allowed, err := githubRepositoryMergePermission(c.Request.Context(), apiBase, gitToken, ref.Owner, ref.Repo)
		if err != nil {
			c.JSON(http.StatusBadGateway, gin.H{"error": err.Error()})
			return
		}
		if reqBody.CheckOnly {
			c.JSON(http.StatusOK, gin.H{"canMerge": allowed, "reason": githubMergePermissionReason(allowed)})
			return
		}
		if !allowed {
			c.JSON(http.StatusForbidden, gin.H{"error": githubMergePermissionReason(false), "code": "UPSTREAM_MERGE_PERMISSION_REQUIRED"})
			return
		}
	}
	if reqBody.CheckOnly {
		c.JSON(http.StatusOK, gin.H{"canMerge": true})
		return
	}

	releaseURL := ""
	releaseTag := strings.TrimSpace(reqBody.ReleaseTag)
	releaseErr := ""
	if ref.Provider == "github" {
		apiBase := "https://api.github.com"
		if !strings.EqualFold(ref.Host, "github.com") {
			apiBase = ref.Origin + "/api/v3"
		}
		if strings.TrimSpace(forgeTestAPIBase) != "" {
			apiBase = strings.TrimRight(strings.TrimSpace(forgeTestAPIBase), "/")
		}
		bodyBytes, _ := json.Marshal(map[string]any{"merge_method": "merge"})
		req, err := http.NewRequestWithContext(c.Request.Context(), http.MethodPut, fmt.Sprintf("%s/repos/%s/%s/pulls/%s/merge", apiBase, ref.Owner, ref.Repo, prNum), bytes.NewReader(bodyBytes))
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
			if resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusForbidden {
				msg = "GitHub 拒绝合并，请检查当前令牌对上游仓库的写入权限及分支保护规则；已提交的 PR 不受影响"
			}
			if msg == "" {
				msg = fmt.Sprintf("HTTP %d", resp.StatusCode)
			}
			c.JSON(http.StatusBadRequest, gin.H{"error": "合并 GitHub PR 失败: " + msg})
			return
		}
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
			relReq, rErr := http.NewRequestWithContext(c.Request.Context(), http.MethodPost, fmt.Sprintf("%s/repos/%s/%s/releases", apiBase, ref.Owner, ref.Repo), bytes.NewReader(relBytes))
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
	} else {
		mergeTitle := firstNonEmpty(strings.TrimSpace(issue.Title), strings.TrimSpace(run.WorkflowSnapshot.Name), "Webuddy PR #"+prNum)
		if merr := forgeMergePRByRef(c.Request.Context(), ref, forgeGitUsername(ref.Provider, gitUser), gitToken, mergeTitle, ""); merr != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": merr.Error()})
			return
		}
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
	h.engine.AppendRunEventIfGeneration(runID, "", 0, "autonomy.pr_merged", "✅ 已在 Webuddy 站内一键合入 PR #"+prNum+"，并自动触发知识库增量同步："+prURL)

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
	newNum, newURL, _, perr := openOrFindGitHubPullRequest(c.Request.Context(), apiBase, gitToken, owner, repoName, prTitle, prBody, revertBranch, baseBranch)
	if perr != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": perr.Error()})
		return
	}
	h.engine.AppendRunEventIfGeneration(runID, "", 0, "autonomy.pr_reverted", fmt.Sprintf("⏪ 已一键创建回滚 PR #%d（撤销 #%s）：%s", newNum, prNum, newURL))
	defaultEventHub.publish("run_changed", pid, runID)
	c.JSON(http.StatusOK, gin.H{"ok": true, "url": newURL, "prNumber": newNum, "branch": revertBranch})
}
