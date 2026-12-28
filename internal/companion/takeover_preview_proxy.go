package companion

import (
	"agentflow/internal/domain"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
)

type nonCloseNotifyResponseWriter struct {
	http.ResponseWriter
}

func (w nonCloseNotifyResponseWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (s *Service) registerTakeoverPreviewProxyRoutes(r *gin.Engine) {
	// Authenticated control-plane proxies (inject Companion Bearer token -> cfg.ServerURL).
	r.GET("/api/v1/work-items/:id/candidates/:candId/preview/status", s.proxyAuthedServerRequest)
	r.POST("/api/v1/work-items/:id/candidates/:candId/preview/launch", s.proxyAuthedServerRequest)
	r.POST("/api/v1/work-items/:id/candidates/:candId/preview/stop", s.proxyAuthedServerRequest)
	r.POST("/api/v1/work-items/:id/candidates/:candId/preview/reset", s.proxyAuthedServerRequest)
	r.GET("/api/v1/work-items/:id/candidates/:candId/snapshot", s.proxyAuthedServerRequest)

	// Local machine frozen candidate freeze & takeover orchestration.
	r.POST("/api/v1/work-items/:id/candidates/:candId/local-freeze", s.handleLocalFreezeCandidate)
	r.POST("/api/v1/work-items/:id/candidates/:candId/local-takeover", s.handleLocalTakeoverCandidate)

	// Isolated candidate preview iframe reverse proxy (NEVER injects Companion Bearer token!).
	r.Any("/app-preview/_cand/*path", s.proxyCandidatePreviewFrame)
	r.Any("/app-preview/_s/*path", s.proxyCandidatePreviewFrame)
}

func (s *Service) companionServerHTTPRequest(ctx context.Context, method, path string, body []byte, contentType string) ([]byte, int, http.Header, error) {
	cfg := s.Config()
	base := strings.TrimRight(strings.TrimSpace(cfg.ServerURL), "/")
	if base == "" && s.client != nil {
		base = strings.TrimRight(strings.TrimSpace(s.client.baseURL), "/")
	}
	if base == "" {
		return nil, 0, nil, errors.New("未配置服务端地址")
	}
	var rdr io.Reader
	if len(body) > 0 {
		rdr = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, base+path, rdr)
	if err != nil {
		return nil, 0, nil, err
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	tok := strings.TrimSpace(cfg.APIToken)
	if tok == "" && s.client != nil {
		tok = strings.TrimSpace(s.client.token)
	}
	if tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	client := &http.Client{Transport: apiTransport, Timeout: 60 * time.Second}
	if api := s.API(); api != nil && api.http != nil && api.http.Transport != nil {
		client.Transport = api.http.Transport
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, 0, nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if err != nil {
		return nil, resp.StatusCode, resp.Header, err
	}
	return raw, resp.StatusCode, resp.Header, nil
}

// uploadFrozenCandidateSnapshot posts a freshly frozen candidate manifest + snapshot archive
// to POST /api/v1/work-items/:id/candidates on the Webuddy server.
func (s *Service) uploadFrozenCandidateSnapshot(ctx context.Context, topicID, candidateID string, frozen FreezeCandidateResult) error {
	payload := map[string]any{
		"versionLabel":          frozen.Manifest.VersionLabel,
		"writerKind":            "human",
		"writerId":              firstNonEmptyStr(frozen.Manifest.SourceDeviceName, frozen.Manifest.SourceDeviceID, "companion"),
		"repositoryId":          frozen.Manifest.RepositoryID,
		"baseBranch":            firstNonEmptyStr(frozen.Manifest.TargetBranch, frozen.Manifest.Branch),
		"baselineCommitSha":     frozen.Manifest.BaselineCommit,
		"commitSha":             frozen.Manifest.FrozenCommitSHA,
		"treeSha":               frozen.Manifest.FrozenTreeSHA,
		"changedFiles":          frozen.Manifest.ChangedFiles,
		"keyFileDigests":        frozen.Manifest.KeyFileDigests,
		"snapshotArchiveSha256": frozen.Manifest.SnapshotArchiveSHA256,
		"evidenceSummary":       frozen.Manifest.HandoffMarkdown,
		"appliedRules":          frozen.Manifest.AppliedRules,
	}
	if len(frozen.SnapshotArchiveBytes) > 0 && len(frozen.SnapshotArchiveBytes) <= 48<<20 {
		payload["snapshotArchiveBase64"] = base64.StdEncoding.EncodeToString(frozen.SnapshotArchiveBytes)
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	endpoint := fmt.Sprintf("/api/v1/work-items/%s/candidates", url.PathEscape(topicID))
	respBytes, status, _, err := s.companionServerHTTPRequest(ctx, http.MethodPost, endpoint, raw, "application/json")
	if err != nil {
		return err
	}
	if status < 200 || status >= 300 {
		return fmt.Errorf("candidate freeze upload failed (%d): %s", status, strings.TrimSpace(string(respBytes)))
	}
	return nil
}

type localFreezeCandidateHTTPInput struct {
	WorktreePath    string `json:"worktreePath"`
	WorkspacePath   string `json:"workspacePath"`
	RepoPath        string `json:"repoPath"`
	ProjectID       string `json:"projectId"`
	RepositoryID    string `json:"repositoryId"`
	VersionLabel    string `json:"versionLabel"`
	TargetBranch    string `json:"targetBranch"`
	BaselineCommit  string `json:"baselineCommit"`
	HandoffMarkdown string `json:"handoffMarkdown"`
	OriginalPrompt  string `json:"originalPrompt"`
	PushRefToRemote bool   `json:"pushRefToRemote"`
}

// POST /api/v1/work-items/:id/candidates/:candId/local-freeze
// Freezes an already-delivered candidate on this Companion's local repo/worktree
// and uploads its frozen commit/tree manifest + snapshot tar.gz to the Webuddy server.
func (s *Service) handleLocalFreezeCandidate(c *gin.Context) {
	ctx := c.Request.Context()
	topicID := strings.TrimSpace(c.Param("id"))
	candidateID := strings.TrimSpace(firstNonEmptyStr(c.Param("candId"), c.Param("candidateId")))
	if topicID == "" {
		c.JSON(http.StatusBadRequest, gin.H{"ok": false, "error": "workItemId is required"})
		return
	}
	var in localFreezeCandidateHTTPInput
	_ = c.ShouldBindJSON(&in)

	projectID := strings.TrimSpace(in.ProjectID)
	repoID := strings.TrimSpace(in.RepositoryID)
	versionLabel := strings.TrimSpace(in.VersionLabel)
	targetBranch := strings.TrimSpace(in.TargetBranch)
	baseline := strings.TrimSpace(in.BaselineCommit)
	handoffMD := strings.TrimSpace(in.HandoffMarkdown)
	origPrompt := strings.TrimSpace(in.OriginalPrompt)
	var appliedRules []domain.CollabRuleRef

	// Enrich missing metadata from /api/v1/work-items/:id/delivery-sheet when available.
	if s.API() != nil {
		if sheet, err := s.API().GetWorkItemDeliverySheet(ctx, topicID); err == nil {
			if projectID == "" {
				projectID = strings.TrimSpace(sheet.WorkItem.ProjectID)
			}
			if repoID == "" {
				repoID = strings.TrimSpace(sheet.WorkItem.RepositoryID)
			}
			if targetBranch == "" {
				targetBranch = strings.TrimSpace(sheet.WorkItem.BaseBranch)
			}
			if origPrompt == "" {
				origPrompt = strings.TrimSpace(sheet.WorkItem.IntentMarkdown)
			}
			for i := range sheet.Candidates {
				if candidateID == "" || sheet.Candidates[i].ID == candidateID {
					cand := sheet.Candidates[i]
					versionLabel = firstNonEmptyStr(versionLabel, cand.VersionLabel)
					repoID = firstNonEmptyStr(repoID, cand.RepositoryID)
					targetBranch = firstNonEmptyStr(targetBranch, cand.BaseBranch)
					baseline = firstNonEmptyStr(baseline, cand.BaselineCommitSHA)
					handoffMD = firstNonEmptyStr(handoffMD, cand.EvidenceSummary)
					appliedRules = append([]domain.CollabRuleRef(nil), cand.AppliedRules...)
					if sheet.Candidates[i].ID == candidateID {
						break
					}
				}
			}
		}
	}

	wtPath := firstNonEmptyStr(strings.TrimSpace(in.WorktreePath), strings.TrimSpace(in.WorkspacePath), strings.TrimSpace(in.RepoPath))
	if wtPath == "" && s.Worktrees != nil {
		list := s.Worktrees.List(ctx, nil)
		for _, wt := range list {
			if wt.Exists && !wt.LocalOnly && wt.TicketID == topicID {
				wtPath = wt.Path
				break
			}
		}
		if wtPath == "" && repoID != "" {
			for _, wt := range list {
				if wt.Exists && !wt.LocalOnly && wt.RepoID == repoID {
					wtPath = wt.Path
					break
				}
			}
		}
		if wtPath == "" && projectID != "" {
			for _, wt := range list {
				if wt.Exists && !wt.LocalOnly && wt.ProjectID == projectID {
					wtPath = wt.Path
					break
				}
			}
		}
	}
	if wtPath == "" {
		cfg := s.Config()
		// Only widen project lookup when the request has no repository target.
		if repoID == "" {
			wtPath = workspaceBindings.resolveProjectDirectory(cfg, projectID)
		} else {
			wtPath = cfg.ResolveRepoPath("", repoID, projectID, "")
		}
	}
	if wtPath == "" {
		c.JSON(http.StatusBadRequest, gin.H{"ok": false, "error": "无法定位本机工作区或仓库目录，请传入 worktreePath/repoPath 或先绑定本地仓库"})
		return
	}

	devID, devName := s.DeviceIdentity()
	frozen, err := s.FreezeCandidateSnapshot(ctx, FreezeCandidateRequest{
		WorktreePath:     wtPath,
		TopicID:          topicID,
		CandidateID:      candidateID,
		VersionLabel:     firstNonEmptyStr(versionLabel, "V1"),
		ProjectID:        projectID,
		RepositoryID:     repoID,
		TargetBranch:     targetBranch,
		BaselineCommit:   baseline,
		SourceDeviceID:   devID,
		SourceDeviceName: devName,
		HandoffMarkdown:  handoffMD,
		OriginalPrompt:   origPrompt,
		AppliedRules:     appliedRules,
		PushRefToRemote:  in.PushRefToRemote,
	})
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"ok": false, "error": fmt.Sprintf("冻结 V1 快照失败: %v", err)})
		return
	}
	if err := s.uploadFrozenCandidateSnapshot(ctx, topicID, candidateID, frozen); err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"ok": false, "manifest": frozen.Manifest, "error": fmt.Sprintf("上传冻结快照失败: %v", err)})
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"ok":                true,
		"uploaded":          true,
		"manifest":          frozen.Manifest,
		"refPushedToRemote": frozen.RefPushedToRemote,
		"handoffPath":       frozen.HandoffPath,
	})
}

type localTakeoverCandidateHTTPInput struct {
	RepoPath       string `json:"repoPath"`
	Handoff        bool   `json:"handoff"`
	ForceImmediate *bool  `json:"forceImmediate"`
	Note           string `json:"note"`
	Tool           string `json:"tool"`
}

// POST /api/v1/work-items/:id/candidates/:candId/local-takeover
// End-to-end "在我的电脑继续" orchestration:
//  1. Fetches GET /api/v1/work-items/:id/delivery-sheet & GET .../candidates/:candId/snapshot from Webuddy server
//  2. Resolves local repo via cfg.ResolveRepoPath / existing managed worktrees (never mutates dirty files)
//  3. Reconstructs exact V1 tree into isolated worktree under cfg.WorktreeRoot & verifies tree SHA + key files
//  4. On incomplete / mismatch: returns 409 「尚未取齐 V1」 with refetchAvailable=true & 0 handoff/V2 calls
//  5. On verified: registers verified worktree and optionally records a handoff entry on the WorkItem
func (s *Service) handleLocalTakeoverCandidate(c *gin.Context) {
	ctx := c.Request.Context()
	topicID := strings.TrimSpace(c.Param("id"))
	candidateID := strings.TrimSpace(firstNonEmptyStr(c.Param("candId"), c.Param("candidateId")))
	if topicID == "" || candidateID == "" {
		c.JSON(http.StatusBadRequest, gin.H{"ok": false, "error": "workItemId and candidateId are required"})
		return
	}
	var in localTakeoverCandidateHTTPInput
	_ = c.ShouldBindJSON(&in)

	sheet, err := s.API().GetWorkItemDeliverySheet(ctx, topicID)
	if err != nil {
		var hs *HTTPStatusError
		if errors.As(err, &hs) && (hs.StatusCode == http.StatusNotFound || hs.StatusCode == http.StatusConflict) {
			ver := domain.CandidateTakeoverVerification{
				Status:           domain.TakeoverStatusIncomplete,
				DisplayLabel:     domain.TakeoverDisplayIncomplete,
				CanStartV2:       false,
				TreeMatched:      false,
				RefetchAvailable: true,
				RefetchReason:    "服务端尚未冻结该候选版本的文件树快照",
				Message:          fmt.Sprintf("%s：服务端尚未提供该候选版本的冻结快照，请先完成冻结或点击重新获取", domain.TakeoverDisplayIncomplete),
				ModelCallsMade:   0,
			}
			c.JSON(http.StatusConflict, gin.H{
				"ok":               false,
				"verification":     ver,
				"handoffTriggered": false,
				"error":            ver.Message,
			})
			return
		}
		c.JSON(http.StatusBadGateway, gin.H{"ok": false, "error": fmt.Sprintf("获取工作项交付单失败: %v", err)})
		return
	}

	var targetCand *domain.Candidate
	for i := range sheet.Candidates {
		if sheet.Candidates[i].ID == candidateID {
			cp := sheet.Candidates[i]
			targetCand = &cp
			break
		}
	}
	if targetCand == nil && sheet.CurrentCandidate != nil && sheet.CurrentCandidate.ID == candidateID {
		cp := *sheet.CurrentCandidate
		targetCand = &cp
	}
	if targetCand == nil {
		ver := domain.CandidateTakeoverVerification{
			Status:           domain.TakeoverStatusIncomplete,
			DisplayLabel:     domain.TakeoverDisplayIncomplete,
			CanStartV2:       false,
			TreeMatched:      false,
			RefetchAvailable: true,
			RefetchReason:    "服务端未找到指定候选版本",
			Message:          fmt.Sprintf("%s：未找到候选版本 %s", domain.TakeoverDisplayIncomplete, candidateID),
			ModelCallsMade:   0,
		}
		c.JSON(http.StatusConflict, gin.H{
			"ok":               false,
			"verification":     ver,
			"handoffTriggered": false,
			"error":            ver.Message,
		})
		return
	}

	manifest := domain.CandidateFreezeManifest{
		TopicID:               sheet.WorkItem.ID,
		CandidateID:           targetCand.ID,
		VersionLabel:          targetCand.VersionLabel,
		ProjectID:             sheet.WorkItem.ProjectID,
		RepositoryID:          firstNonEmptyStr(targetCand.RepositoryID, sheet.WorkItem.RepositoryID),
		TargetBranch:          firstNonEmptyStr(targetCand.BaseBranch, sheet.WorkItem.BaseBranch),
		Branch:                firstNonEmptyStr(targetCand.BaseBranch, sheet.WorkItem.BaseBranch),
		BaselineCommit:        targetCand.BaselineCommitSHA,
		FrozenCommitSHA:       targetCand.CommitSHA,
		FrozenTreeSHA:         targetCand.TreeSHA,
		ChangedFiles:          targetCand.ChangedFiles,
		KeyFileDigests:        targetCand.KeyFileDigests,
		SnapshotArchiveSHA256: targetCand.SnapshotArchiveSHA256,
		HandoffMarkdown:       targetCand.EvidenceSummary,
		OriginalPrompt:        sheet.WorkItem.IntentMarkdown,
		AppliedRules:          targetCand.AppliedRules,
	}

	snapPath := fmt.Sprintf("/api/v1/work-items/%s/candidates/%s/snapshot", url.PathEscape(topicID), url.PathEscape(candidateID))
	var archBytes []byte
	if raw, st, _, rErr := s.companionServerHTTPRequest(ctx, http.MethodGet, snapPath, nil, ""); rErr == nil && st == http.StatusOK {
		archBytes = raw
	}
	if len(archBytes) == 0 && manifest.FrozenTreeSHA == "" {
		ver := domain.CandidateTakeoverVerification{
			Status:           domain.TakeoverStatusIncomplete,
			DisplayLabel:     domain.TakeoverDisplayIncomplete,
			CanStartV2:       false,
			TreeMatched:      false,
			RefetchAvailable: true,
			RefetchReason:    "服务端尚未上传该候选版本的快照归档或 TreeSHA",
			Message:          fmt.Sprintf("%s：服务端尚未提供该候选版本的冻结快照，请先完成冻结或点击重新获取", domain.TakeoverDisplayIncomplete),
			ModelCallsMade:   0,
		}
		c.JSON(http.StatusConflict, gin.H{
			"ok":               false,
			"verification":     ver,
			"handoffTriggered": false,
			"error":            ver.Message,
		})
		return
	}

	cfg := s.Config()
	repoPath := cfg.ResolveRepoPath(strings.TrimSpace(in.RepoPath), manifest.RepositoryID, "", manifest.RepoOrigin)
	if repoPath == "" && manifest.ProjectID != "" {
		if manifest.RepositoryID == "" {
			repoPath = workspaceBindings.resolveProjectDirectory(cfg, manifest.ProjectID)
		} else {
			repoPath = cfg.ResolveRepoPath("", manifest.ProjectID, manifest.ProjectID, manifest.RepoOrigin)
		}
	}
	if repoPath == "" && s.Worktrees != nil {
		for _, wt := range s.Worktrees.List(ctx, nil) {
			if !wt.Exists || wt.LocalOnly {
				continue
			}
			if (manifest.RepositoryID != "" && wt.RepoID == manifest.RepositoryID) ||
				(manifest.ProjectID != "" && wt.ProjectID == manifest.ProjectID) {
				repoPath = firstNonEmptyStr(wt.RepoPath, wt.Path)
				break
			}
		}
	}
	if repoPath == "" && manifest.FrozenTreeSHA != "" {
		ver := domain.CandidateTakeoverVerification{
			Status:            domain.TakeoverStatusIncomplete,
			DisplayLabel:      domain.TakeoverDisplayIncomplete,
			CanStartV2:        false,
			TreeMatched:       false,
			ExpectedCommitSHA: manifest.FrozenCommitSHA,
			ExpectedTreeSHA:   manifest.FrozenTreeSHA,
			RefetchAvailable:  true,
			RefetchReason:     "本机尚未绑定对应仓库目录，无法重建 V1 独立工作树",
			Message:           "本机尚未绑定该项目的本地 Git 仓库，请先在设置或工作区中绑定仓库目录后再点击「在我的电脑继续」",
			ModelCallsMade:    0,
		}
		c.JSON(http.StatusConflict, gin.H{
			"ok":               false,
			"verification":     ver,
			"handoffTriggered": false,
			"error":            ver.Message,
		})
		return
	}

	takeoverRes, err := s.TakeoverFrozenCandidate(ctx, TakeoverFrozenCandidateRequest{
		Manifest:             manifest,
		RepoPath:             repoPath,
		TargetWorktreeRoot:   cfg.WorktreeRoot,
		SnapshotArchiveBytes: archBytes,
	})
	if err != nil {
		c.JSON(http.StatusConflict, gin.H{
			"ok":               false,
			"verification":     takeoverRes.Verification,
			"handoffTriggered": false,
			"error":            err.Error(),
		})
		return
	}

	if !takeoverRes.Verification.CanStartV2 {
		c.JSON(http.StatusConflict, gin.H{
			"ok":               false,
			"verification":     takeoverRes.Verification,
			"transferUsed":     takeoverRes.TransferUsed,
			"handoffTriggered": false,
			"error":            firstNonEmptyStr(takeoverRes.Verification.Message, domain.TakeoverDisplayIncomplete),
		})
		return
	}

	// Verification passed -> optionally record handoff entry & dispatch metadata on the WorkItem.
	handoffTriggered := false
	var handoffResp map[string]any
	if in.Handoff {
		devID, devName := s.DeviceIdentity()
		if takeoverRes.Worktree != nil && takeoverRes.Worktree.ID != "" {
			_, _ = s.API().UpdateWorkItem(ctx, topicID, map[string]any{
				"boundWorkspaceId": takeoverRes.Worktree.ID,
			})
		}
		note := firstNonEmptyStr(strings.TrimSpace(in.Note), fmt.Sprintf("已在 %s 核对 %s 文件树 (%s) 并本地接管", firstNonEmptyStr(devName, devID), firstNonEmptyStr(targetCand.VersionLabel, "V1"), takeoverShortSHA(takeoverRes.Verification.ActualTreeSHA)))
		entry, eErr := s.API().CreateWorkItemEntry(ctx, topicID, map[string]any{
			"candidateId":  candidateID,
			"kind":         domain.WorkItemEntryKindHandoff,
			"bodyMarkdown": note,
			"metaJson": fmt.Sprintf(`{"deviceId":%q,"worktreeId":%q,"treeSha":%q}`, devID, func() string {
				if takeoverRes.Worktree != nil {
					return takeoverRes.Worktree.ID
				}
				return ""
			}(), takeoverRes.Verification.ActualTreeSHA),
		})
		if eErr == nil {
			handoffTriggered = true
			handoffResp = map[string]any{"entry": entry}
		}
	}

	c.JSON(http.StatusOK, gin.H{
		"ok":               true,
		"verification":     takeoverRes.Verification,
		"worktree":         takeoverRes.Worktree,
		"transferUsed":     takeoverRes.TransferUsed,
		"handoffTriggered": handoffTriggered,
		"handoff":          handoffResp,
	})
}

func (s *Service) proxyAuthedServerRequest(c *gin.Context) {
	cfg := s.Config()
	base := strings.TrimRight(strings.TrimSpace(cfg.ServerURL), "/")
	if base == "" && s.client != nil {
		base = strings.TrimRight(strings.TrimSpace(s.client.baseURL), "/")
	}
	if base == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "未配置服务端地址，无法访问候选快照或隔离预览"})
		return
	}
	targetURL := base + c.Request.URL.RequestURI()
	req, err := http.NewRequestWithContext(c.Request.Context(), c.Request.Method, targetURL, c.Request.Body)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	if ct := c.GetHeader("Content-Type"); ct != "" {
		req.Header.Set("Content-Type", ct)
	}
	if accept := c.GetHeader("Accept"); accept != "" {
		req.Header.Set("Accept", accept)
	}
	tok := strings.TrimSpace(cfg.APIToken)
	if tok == "" && s.client != nil {
		tok = strings.TrimSpace(s.client.token)
	}
	if tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	// Do not forward desktop Origin (e.g. wails://wails) on server-to-server Bearer API calls,
	// matching Companion Client.do() so the server's same-origin CORS guard does not reject it.

	httpClient := &http.Client{Transport: apiTransport, Timeout: 60 * time.Second}
	if api := s.API(); api != nil && api.http != nil && api.http.Transport != nil {
		httpClient.Transport = api.http.Transport
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"error": fmt.Sprintf("连接 Webuddy 服务端失败: %v", err)})
		return
	}
	defer resp.Body.Close()

	// Preserve binary/JSON response headers (including snapshot verification headers).
	for _, hName := range []string{
		"Content-Type",
		"Content-Disposition",
		"Cache-Control",
		"X-Webuddy-Frozen-Commit",
		"X-Webuddy-Frozen-Tree",
		"X-Webuddy-Archive-Sha256",
	} {
		if v := resp.Header.Get(hName); v != "" {
			c.Header(hName, v)
		}
	}
	c.Status(resp.StatusCode)
	_, _ = io.Copy(c.Writer, io.LimitReader(resp.Body, 64<<20))
}

// rewriteCompanionPreviewRedirectLocation converts absolute or server-rooted redirect
// Location headers pointing back at cfg.ServerURL into path-rooted relative URLs
// (e.g. /app-preview/_s/<sid>/...) so the preview iframe stays on Companion's loopback origin.
func rewriteCompanionPreviewRedirectLocation(loc string, target *url.URL) (string, bool) {
	loc = strings.TrimSpace(loc)
	if loc == "" || target == nil || target.Host == "" {
		return "", false
	}
	basePath := strings.TrimRight(target.Path, "/")
	stripBasePath := func(p string) string {
		if basePath != "" && strings.HasPrefix(p, basePath+"/app-preview/") {
			return strings.TrimPrefix(p, basePath)
		}
		return p
	}
	if strings.HasPrefix(loc, "//") {
		if lu, err := url.Parse("http:" + loc); err == nil && strings.EqualFold(lu.Host, target.Host) {
			out := stripBasePath(lu.Path)
			if out == "" {
				out = "/"
			}
			if lu.RawQuery != "" {
				out += "?" + lu.RawQuery
			}
			if lu.Fragment != "" {
				out += "#" + lu.Fragment
			}
			return out, true
		}
		return "", false
	}
	if strings.HasPrefix(loc, "/") {
		if basePath != "" && strings.HasPrefix(loc, basePath+"/app-preview/") {
			return strings.TrimPrefix(loc, basePath), true
		}
		return "", false
	}
	lu, err := url.Parse(loc)
	if err != nil || !lu.IsAbs() || !strings.EqualFold(lu.Host, target.Host) {
		return "", false
	}
	out := stripBasePath(lu.Path)
	if out == "" {
		out = "/"
	}
	if !strings.HasPrefix(out, "/") {
		out = "/" + out
	}
	if lu.RawQuery != "" {
		out += "?" + lu.RawQuery
	}
	if lu.Fragment != "" {
		out += "#" + lu.Fragment
	}
	return out, true
}

// proxyCandidatePreviewFrame reverse-proxies /app-preview/_cand/*path and
// /app-preview/_s/*path to cfg.ServerURL WITHOUT injecting Companion's
// Authorization: Bearer token, while preserving Origin, Referer, Cookie,
// Set-Cookie, Content-Security-Policy, and rewriting server-rooted 302
// Location redirects so the iframe stays on the Companion loopback origin.
func (s *Service) proxyCandidatePreviewFrame(c *gin.Context) {
	cfg := s.Config()
	base := strings.TrimRight(strings.TrimSpace(cfg.ServerURL), "/")
	if base == "" {
		c.String(http.StatusServiceUnavailable, "未配置 Webuddy 服务端地址")
		return
	}
	target, err := url.Parse(base)
	if err != nil || target.Host == "" {
		c.String(http.StatusBadGateway, "无效的 Webuddy 服务端地址")
		return
	}

	proxy := httputil.NewSingleHostReverseProxy(target)
	origDirector := proxy.Director
	proxy.Director = func(r *http.Request) {
		origDirector(r)
		r.Host = target.Host
		// CRITICAL: NEVER forward or inject Companion's Bearer token into the preview iframe proxy!
		r.Header.Del("Authorization")
	}
	proxy.ModifyResponse = func(resp *http.Response) error {
		if loc := resp.Header.Get("Location"); loc != "" {
			if rewritten, ok := rewriteCompanionPreviewRedirectLocation(loc, target); ok {
				resp.Header.Set("Location", rewritten)
			}
		}
		// Avoid duplicate CORS headers when Companion's loopbackOriginGuard and the
		// upstream server both emit Access-Control-Allow-* headers.
		for _, hdr := range []string{
			"Access-Control-Allow-Origin",
			"Access-Control-Allow-Methods",
			"Access-Control-Allow-Headers",
			"Vary",
		} {
			if resp.Header.Get(hdr) != "" && c.Writer.Header().Get(hdr) != "" {
				c.Writer.Header().Del(hdr)
			}
		}
		return nil
	}
	proxy.ErrorHandler = func(w http.ResponseWriter, _ *http.Request, perr error) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusBadGateway)
		_, _ = fmt.Fprintf(w, "候选预览代理转发失败: %v", perr)
	}
	proxy.ServeHTTP(nonCloseNotifyResponseWriter{ResponseWriter: c.Writer}, c.Request)
}
