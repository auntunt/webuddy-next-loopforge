package companion

import (
	"agentflow/internal/domain"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/gin-gonic/gin"
)

func sanitizeGitBranchSegment(raw string) string {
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

func deriveAutoCandidatePRBranch(workItemKey, workItemID, versionLabel, candID, targetBranch string) string {
	wiSeg := sanitizeGitBranchSegment(workItemKey)
	if wiSeg == "" {
		wiSeg = sanitizeGitBranchSegment(workItemID)
		if len(wiSeg) > 12 {
			wiSeg = wiSeg[:12]
		}
	}
	if wiSeg == "" {
		wiSeg = "item"
	}
	verSeg := sanitizeGitBranchSegment(versionLabel)
	if verSeg == "" {
		verSeg = sanitizeGitBranchSegment(candID)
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

func buildAutoCandidatePRTitleBody(wi domain.WorkItem, cand domain.Candidate) (string, string) {
	prefix := strings.TrimSpace(wi.Key)
	ver := firstNonEmptyStr(strings.TrimSpace(cand.VersionLabel), "V1")
	baseTitle := firstNonEmptyStr(strings.TrimSpace(wi.Title), "Webuddy 候选交付")
	title := fmt.Sprintf("%s (%s)", baseTitle, ver)
	if prefix != "" {
		title = fmt.Sprintf("[%s] %s", prefix, title)
	}
	var b strings.Builder
	b.WriteString("## 交付摘要\n\n")
	if s := strings.TrimSpace(cand.EvidenceSummary); s != "" {
		b.WriteString(s + "\n\n")
	} else {
		b.WriteString("由 Webuddy 一键推送冻结候选版本并创建 PR。\n\n")
	}
	b.WriteString("## 版本锚点\n")
	if prefix != "" {
		b.WriteString(fmt.Sprintf("- 需求编号：`%s`\n", prefix))
	}
	b.WriteString(fmt.Sprintf("- 候选版本：`%s` (`%s`)\n", ver, cand.ID))
	if csha := strings.TrimSpace(cand.CommitSHA); csha != "" {
		b.WriteString(fmt.Sprintf("- 冻结提交：`%s`\n", csha))
	}
	if tsha := strings.TrimSpace(cand.TreeSHA); tsha != "" {
		b.WriteString(fmt.Sprintf("- 冻结文件树：`%s`\n", tsha))
	}
	return title, b.String()
}

func (s *Service) resolveLocalCandidateRepoPaths(ctx context.Context, explicit, topicID, repoID, projectID string) []string {
	seen := map[string]bool{}
	var paths []string
	add := func(p string) {
		p = strings.TrimSpace(p)
		if p == "" {
			return
		}
		abs := expandHome(p)
		if seen[abs] {
			return
		}
		seen[abs] = true
		paths = append(paths, abs)
	}
	add(explicit)
	if s.Worktrees != nil {
		list := s.Worktrees.List(ctx, nil)
		for _, wt := range list {
			if wt.Exists && !wt.LocalOnly && topicID != "" && wt.TicketID == topicID {
				add(wt.Path)
			}
		}
		if repoID != "" {
			for _, wt := range list {
				if wt.Exists && !wt.LocalOnly && wt.RepoID == repoID {
					add(wt.Path)
				}
			}
		}
		if projectID != "" {
			for _, wt := range list {
				if wt.Exists && !wt.LocalOnly && wt.ProjectID == projectID {
					add(wt.Path)
				}
			}
		}
	}
	cfg := s.Config()
	add(cfg.ResolveRepoPath("", repoID, projectID, ""))
	if projectID != "" {
		add(cfg.ResolveRepoPath("", "project:"+projectID, "", ""))
	}
	return paths
}

func (s *Service) selectLocalRepoContainingCommit(ctx context.Context, candidates []string, commitSHA string) string {
	sha := strings.TrimSpace(commitSHA)
	if len(candidates) == 0 {
		return ""
	}
	if sha == "" {
		return candidates[0]
	}
	for _, p := range candidates {
		if _, err := gitOutput(ctx, p, "rev-parse", "--verify", sha+"^{commit}"); err == nil {
			return p
		}
	}
	return candidates[0]
}

func pushExactFrozenCommitFromLocalRepo(ctx context.Context, repoPath, sourceBranch, frozenCommitSHA, frozenTreeSHA string) (string, error) {
	cleanPath := strings.TrimSpace(repoPath)
	src := strings.TrimSpace(sourceBranch)
	sha := strings.TrimSpace(frozenCommitSHA)
	wantTree := strings.TrimSpace(frozenTreeSHA)
	if cleanPath == "" || src == "" || sha == "" {
		return "", fmt.Errorf("缺少仓库路径、目标分支名或冻结提交 SHA")
	}
	if src == "main" || src == "master" {
		return "", fmt.Errorf("禁止直接推送至受保护分支 %s", src)
	}
	rawCommit, err := gitOutput(ctx, cleanPath, "rev-parse", "--verify", sha+"^{commit}")
	if err != nil {
		return "", fmt.Errorf("本地仓库未找到冻结提交 %s（请先在本机完成该候选提交/冻结）: %w", sha[:min(8, len(sha))], err)
	}
	resolvedCommit := strings.TrimSpace(rawCommit)
	rawTree, err := gitOutput(ctx, cleanPath, "rev-parse", resolvedCommit+"^{tree}")
	if err != nil {
		return "", fmt.Errorf("无法解析冻结提交 %s 的文件树: %w", resolvedCommit[:min(8, len(resolvedCommit))], err)
	}
	resolvedTree := strings.TrimSpace(rawTree)
	if wantTree != "" && !strings.EqualFold(resolvedTree, wantTree) {
		return resolvedTree, fmt.Errorf("冻结提交 %s 的文件树 (%s) 与候选记录 (%s) 不一致，已中止推送", resolvedCommit[:min(8, len(resolvedCommit))], resolvedTree[:min(8, len(resolvedTree))], wantTree[:min(8, len(wantTree))])
	}
	if lsOut, lsErr := gitOutput(ctx, cleanPath, "ls-remote", "--heads", "origin", src); lsErr == nil {
		lines := strings.TrimSpace(lsOut)
		if lines != "" {
			fields := strings.Fields(lines)
			if len(fields) >= 1 && strings.EqualFold(fields[0], resolvedCommit) {
				return resolvedTree, nil
			}
			if len(fields) >= 1 {
				return resolvedTree, fmt.Errorf("远端分支 %s 已存在且指向不同提交 %s（期望冻结提交 %s），未执行覆盖推送", src, fields[0][:min(8, len(fields[0]))], resolvedCommit[:min(8, len(resolvedCommit))])
			}
		}
	}
	// Push ONLY the exact frozen commit SHA (never HEAD) so unreviewed local commits cannot leak.
	if err := runGit(ctx, cleanPath, "push", "origin", resolvedCommit+":refs/heads/"+src); err != nil {
		return resolvedTree, fmt.Errorf("推送冻结提交 %s 到 GitHub 分支 %s 失败: %w", resolvedCommit[:min(8, len(resolvedCommit))], src, err)
	}
	return resolvedTree, nil
}

// POST /api/v1/work-items/:id/candidates/:candId/pr-verify
// When createRemotePr=true, pushes the exact local frozenCommitSHA to origin/<sourceBranch>
// before forwarding the request to the Webuddy server to create/verify the GitHub PR.
func (s *Service) handleVerifyOrCreateCandidatePR(c *gin.Context) {
	rawBody, err := io.ReadAll(io.LimitReader(c.Request.Body, 256<<10))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"ok": false, "error": "读取请求体失败"})
		return
	}
	var payload map[string]any
	if len(bytes.TrimSpace(rawBody)) > 0 {
		if jErr := json.Unmarshal(rawBody, &payload); jErr != nil {
			c.Request.Body = io.NopCloser(bytes.NewReader(rawBody))
			s.proxyAuthedServerRequest(c)
			return
		}
	}
	if payload == nil {
		payload = map[string]any{}
	}
	createRemote, _ := payload["createRemotePr"].(bool)
	if !createRemote {
		c.Request.Body = io.NopCloser(bytes.NewReader(rawBody))
		s.proxyAuthedServerRequest(c)
		return
	}

	ctx := c.Request.Context()
	topicID := strings.TrimSpace(c.Param("id"))
	candID := strings.TrimSpace(c.Param("candId"))
	strField := func(k string) string {
		if v, ok := payload[k].(string); ok {
			return strings.TrimSpace(v)
		}
		return ""
	}

	var wi domain.WorkItem
	var cand domain.Candidate
	foundCand := false
	if s.API() != nil {
		if sheet, sErr := s.API().GetWorkItemDeliverySheet(ctx, topicID); sErr == nil {
			wi = sheet.WorkItem
			for i := range sheet.Candidates {
				if sheet.Candidates[i].ID == candID {
					cand = sheet.Candidates[i]
					foundCand = true
					break
				}
			}
		}
	}

	targetBranch := firstNonEmptyStr(strField("targetBranch"), cand.BaseBranch, wi.BaseBranch)
	sourceBranch := strField("sourceBranch")
	if sourceBranch == "" {
		sourceBranch = deriveAutoCandidatePRBranch(wi.Key, topicID, cand.VersionLabel, candID, targetBranch)
	}
	title := strField("title")
	body := strField("body")
	if foundCand && (title == "" || body == "") {
		autoTitle, autoBody := buildAutoCandidatePRTitleBody(wi, cand)
		if title == "" {
			title = autoTitle
		}
		if body == "" {
			body = autoBody
		}
	}

	repoID := firstNonEmptyStr(cand.RepositoryID, wi.RepositoryID)
	projectID := strings.TrimSpace(wi.ProjectID)
	candidates := s.resolveLocalCandidateRepoPaths(ctx, strField("repoPath"), topicID, repoID, projectID)
	localRepoPath := s.selectLocalRepoContainingCommit(ctx, candidates, cand.CommitSHA)
	if foundCand && strings.TrimSpace(cand.CommitSHA) != "" && localRepoPath != "" {
		if _, pushErr := pushExactFrozenCommitFromLocalRepo(ctx, localRepoPath, sourceBranch, cand.CommitSHA, cand.TreeSHA); pushErr != nil {
			c.JSON(http.StatusConflict, gin.H{"ok": false, "error": pushErr.Error()})
			return
		}
	}

	// Never forward macOS localRepoPath to the Linux server.
	delete(payload, "repoPath")
	if targetBranch != "" {
		payload["targetBranch"] = targetBranch
	}
	if sourceBranch != "" {
		payload["sourceBranch"] = sourceBranch
	}
	if title != "" {
		payload["title"] = title
	}
	if body != "" {
		payload["body"] = body
	}
	fwdBody, err := json.Marshal(payload)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"ok": false, "error": "序列化 PR 请求失败"})
		return
	}
	endpoint := fmt.Sprintf("/api/v1/work-items/%s/candidates/%s/pr-verify", url.PathEscape(topicID), url.PathEscape(candID))
	respBody, statusCode, respHdr, reqErr := s.companionServerHTTPRequest(ctx, http.MethodPost, endpoint, fwdBody, "application/json")
	if reqErr != nil {
		writeProxyError(c, reqErr)
		return
	}
	ct := "application/json; charset=utf-8"
	if respHdr != nil && respHdr.Get("Content-Type") != "" {
		ct = respHdr.Get("Content-Type")
	}
	c.Data(statusCode, ct, respBody)
}
