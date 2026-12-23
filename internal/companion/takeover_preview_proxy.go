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
	"os"
	"path/filepath"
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
	r.GET("/api/webuddy/preview/candidates/:candidateId/status", s.proxyAuthedServerRequest)
	r.POST("/api/webuddy/preview/candidates/:candidateId/launch", s.proxyAuthedServerRequest)
	r.POST("/api/webuddy/preview/candidates/:candidateId/stop", s.proxyAuthedServerRequest)
	r.POST("/api/webuddy/preview/candidates/:candidateId/reset", s.proxyAuthedServerRequest)

	r.POST("/api/collab/topics/:id/candidates/:candidateId/freeze", s.proxyAuthedServerRequest)
	r.GET("/api/collab/topics/:id/candidates/:candidateId/takeover-package", s.proxyAuthedServerRequest)
	r.GET("/api/collab/topics/:id/candidates/:candidateId/snapshot", s.proxyAuthedServerRequest)
	r.POST("/api/collab/topics/:id/candidates/:candidateId/verify-takeover", s.proxyAuthedServerRequest)
	r.POST("/api/collab/topics/:id/candidates/:candidateId/pr-verify", s.proxyAuthedServerRequest)
	r.GET("/api/collab/topics/:id/candidates/:candidateId/pr-status", s.proxyAuthedServerRequest)

	// Local machine frozen V1 freeze & takeover orchestration.
	r.POST("/api/collab/topics/:id/candidates/:candidateId/local-freeze", s.handleLocalFreezeCandidate)
	r.POST("/api/collab/topics/:id/candidates/:candidateId/local-takeover", s.handleLocalTakeoverCandidate)

	// Isolated candidate preview iframe reverse proxy (NEVER injects Companion Bearer token!).
	r.Any("/app-preview/_cand/*path", s.proxyCandidatePreviewFrame)
	r.Any("/app-preview/_s/*path", s.proxyCandidatePreviewFrame)
}

func (s *Service) companionServerHTTPRequest(ctx context.Context, method, path string, body []byte, contentType string) ([]byte, int, http.Header, error) {
	cfg := s.Config()
	base := strings.TrimRight(strings.TrimSpace(cfg.ServerURL), "/")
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
	if tok := strings.TrimSpace(cfg.APIToken); tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	resp, err := (&http.Client{Timeout: 60 * time.Second}).Do(req)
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

// uploadFrozenCandidateSnapshot posts a freshly frozen V1/Vn manifest + snapshot archive
// to POST /api/collab/topics/:id/candidates/:candidateId/freeze on the Webuddy server.
func (s *Service) uploadFrozenCandidateSnapshot(ctx context.Context, topicID, candidateID string, frozen FreezeCandidateResult) error {
	payload := map[string]any{
		"versionLabel":          frozen.Manifest.VersionLabel,
		"repositoryId":          frozen.Manifest.RepositoryID,
		"repoOrigin":            frozen.Manifest.RepoOrigin,
		"targetBranch":          frozen.Manifest.TargetBranch,
		"branch":                frozen.Manifest.Branch,
		"baselineCommit":        frozen.Manifest.BaselineCommit,
		"frozenCommitSha":       frozen.Manifest.FrozenCommitSHA,
		"frozenTreeSha":         frozen.Manifest.FrozenTreeSHA,
		"takeoverRef":           frozen.Manifest.TakeoverRef,
		"transferMethod":        frozen.Manifest.TransferMethod,
		"changedFiles":          frozen.Manifest.ChangedFiles,
		"keyFileDigests":        frozen.Manifest.KeyFileDigests,
		"snapshotArchiveSha256": frozen.Manifest.SnapshotArchiveSHA256,
		"patchBaseCommit":       frozen.Manifest.PatchBaseCommit,
		"sourceDeviceId":        frozen.Manifest.SourceDeviceID,
		"sourceDeviceName":      frozen.Manifest.SourceDeviceName,
		"handoffMarkdown":       frozen.Manifest.HandoffMarkdown,
		"originalPrompt":        frozen.Manifest.OriginalPrompt,
		"reviewComments":        frozen.Manifest.ReviewComments,
		"appliedRules":          frozen.Manifest.AppliedRules,
	}
	if len(frozen.SnapshotArchiveBytes) > 0 && len(frozen.SnapshotArchiveBytes) <= 48<<20 {
		payload["snapshotArchiveBase64"] = base64.StdEncoding.EncodeToString(frozen.SnapshotArchiveBytes)
	}
	if len(frozen.GitBundleBytes) > 0 && len(frozen.GitBundleBytes) <= 48<<20 {
		payload["gitBundleBase64"] = base64.StdEncoding.EncodeToString(frozen.GitBundleBytes)
	}
	if strings.TrimSpace(frozen.BaselinePatch) != "" {
		payload["baselinePatch"] = frozen.BaselinePatch
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	endpoint := fmt.Sprintf("/api/collab/topics/%s/candidates/%s/freeze", url.PathEscape(topicID), url.PathEscape(candidateID))
	respBytes, status, _, err := s.companionServerHTTPRequest(ctx, http.MethodPost, endpoint, raw, "application/json")
	if err != nil {
		return err
	}
	if status < 200 || status >= 300 {
		return fmt.Errorf("freeze upload failed (%d): %s", status, strings.TrimSpace(string(respBytes)))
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

// POST /api/collab/topics/:id/candidates/:candidateId/local-freeze
// Freezes an already-delivered candidate on this Companion's local repo/worktree
// and uploads its frozen commit/tree manifest + snapshot tar.gz to the Webuddy server.
func (s *Service) handleLocalFreezeCandidate(c *gin.Context) {
	ctx := c.Request.Context()
	topicID := strings.TrimSpace(c.Param("id"))
	candidateID := strings.TrimSpace(c.Param("candidateId"))
	if topicID == "" || candidateID == "" {
		c.JSON(http.StatusBadRequest, gin.H{"ok": false, "error": "topicId and candidateId are required"})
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

	// Enrich missing metadata from delivery-sheet when available.
	if s.API() != nil {
		if sheet, err := s.API().GetCollabDeliverySheet(ctx, topicID); err == nil {
			if projectID == "" {
				projectID = strings.TrimSpace(sheet.Topic.ProjectID)
			}
			if repoID == "" {
				repoID = strings.TrimSpace(sheet.Topic.RepositoryID)
			}
			if targetBranch == "" {
				targetBranch = strings.TrimSpace(sheet.Topic.BaseBranch)
			}
			for i := range sheet.Candidates {
				if sheet.Candidates[i].ID == candidateID {
					cand := sheet.Candidates[i]
					versionLabel = firstNonEmptyStr(versionLabel, cand.VersionLabel)
					repoID = firstNonEmptyStr(repoID, cand.RepositoryID)
					targetBranch = firstNonEmptyStr(targetBranch, cand.ExpectedBranch, cand.Branch)
					baseline = firstNonEmptyStr(baseline, cand.BaselineCommit, cand.PatchBaseCommit)
					handoffMD = firstNonEmptyStr(handoffMD, cand.EvidenceSummary)
					appliedRules = append([]domain.CollabRuleRef(nil), cand.AppliedRules...)
					break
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
		wtPath = cfg.ResolveRepoPath("", repoID, projectID, "")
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

// POST /api/collab/topics/:id/candidates/:candidateId/local-takeover
// End-to-end "在我的电脑继续" orchestration:
//  1. Fetches GET .../takeover-package & GET .../snapshot from Webuddy server
//  2. Resolves local repo via cfg.ResolveRepoPath / existing managed worktrees (never mutates dirty files)
//  3. Reconstructs exact V1 tree into isolated worktree under cfg.WorktreeRoot & verifies tree SHA + key files
//  4. Reports verification to POST .../verify-takeover
//  5. On incomplete / mismatch: returns 409 「尚未取齐 V1」 with refetchAvailable=true & 0 handoff/V2 calls
//  6. On verified: registers verified worktree and optionally triggers POST /api/collab/topics/:id/handoff
func (s *Service) handleLocalTakeoverCandidate(c *gin.Context) {
	ctx := c.Request.Context()
	topicID := strings.TrimSpace(c.Param("id"))
	candidateID := strings.TrimSpace(c.Param("candidateId"))
	if topicID == "" || candidateID == "" {
		c.JSON(http.StatusBadRequest, gin.H{"ok": false, "error": "topicId and candidateId are required"})
		return
	}
	var in localTakeoverCandidateHTTPInput
	_ = c.ShouldBindJSON(&in)

	pkgPath := fmt.Sprintf("/api/collab/topics/%s/candidates/%s/takeover-package", url.PathEscape(topicID), url.PathEscape(candidateID))
	pkgRaw, pkgStatus, _, err := s.companionServerHTTPRequest(ctx, http.MethodGet, pkgPath, nil, "")
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"ok": false, "error": fmt.Sprintf("获取 V1 接管包失败: %v", err)})
		return
	}
	if pkgStatus == http.StatusNotFound || pkgStatus == http.StatusConflict {
		ver := domain.CandidateTakeoverVerification{
			Status:           domain.TakeoverStatusIncomplete,
			DisplayLabel:     domain.TakeoverDisplayIncomplete,
			CanStartV2:       false,
			TreeMatched:      false,
			RefetchAvailable: true,
			RefetchReason:    "服务端尚未冻结该候选版本的 V1 文件树快照",
			Message:          fmt.Sprintf("%s：服务端尚未提供该候选版本的冻结快照，请先完成 V1 冻结或点击重新获取", domain.TakeoverDisplayIncomplete),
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
	if pkgStatus < 200 || pkgStatus >= 300 {
		c.JSON(pkgStatus, gin.H{"ok": false, "error": strings.TrimSpace(string(pkgRaw))})
		return
	}

	var pkg struct {
		OK                 bool                           `json:"ok"`
		Manifest           domain.CandidateFreezeManifest `json:"manifest"`
		HasSnapshotArchive bool                           `json:"hasSnapshotArchive"`
		HasGitBundle       bool                           `json:"hasGitBundle"`
		HasBaselinePatch   bool                           `json:"hasBaselinePatch"`
	}
	if err := json.Unmarshal(pkgRaw, &pkg); err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"ok": false, "error": fmt.Sprintf("解析接管包失败: %v", err)})
		return
	}
	manifest := pkg.Manifest
	if manifest.TopicID == "" {
		manifest.TopicID = topicID
	}
	if manifest.CandidateID == "" {
		manifest.CandidateID = candidateID
	}

	snapBase := fmt.Sprintf("/api/collab/topics/%s/candidates/%s/snapshot", url.PathEscape(topicID), url.PathEscape(candidateID))
	var archBytes, bundleBytes []byte
	var patchStr string
	if pkg.HasSnapshotArchive {
		if raw, st, _, rErr := s.companionServerHTTPRequest(ctx, http.MethodGet, snapBase+"?format=archive", nil, ""); rErr == nil && st == http.StatusOK {
			archBytes = raw
		}
	}
	if pkg.HasGitBundle {
		if raw, st, _, rErr := s.companionServerHTTPRequest(ctx, http.MethodGet, snapBase+"?format=bundle", nil, ""); rErr == nil && st == http.StatusOK {
			bundleBytes = raw
		}
	}
	if pkg.HasBaselinePatch {
		if raw, st, _, rErr := s.companionServerHTTPRequest(ctx, http.MethodGet, snapBase+"?format=patch", nil, ""); rErr == nil && st == http.StatusOK {
			patchStr = string(raw)
		}
	}

	cfg := s.Config()
	repoPath := cfg.ResolveRepoPath(strings.TrimSpace(in.RepoPath), manifest.RepositoryID, "", manifest.RepoOrigin)
	if repoPath == "" && manifest.ProjectID != "" {
		repoPath = cfg.ResolveRepoPath("", manifest.ProjectID, manifest.ProjectID, manifest.RepoOrigin)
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
		GitBundleBytes:       bundleBytes,
		BaselinePatch:        patchStr,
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

	// Report actual tree SHA + reconstructed key file digests to server POST .../verify-takeover.
	fileDigests := map[string]string{}
	var presentFiles []string
	if wtPath := takeoverRes.Verification.WorktreePath; wtPath != "" {
		for rel := range manifest.KeyFileDigests {
			full := filepath.Join(wtPath, filepath.FromSlash(rel))
			if raw, rErr := os.ReadFile(full); rErr == nil {
				fileDigests[rel] = sha256HexBytes(raw)
				presentFiles = append(presentFiles, rel)
			} else if manifest.KeyFileDigests[rel] == domain.KeyFileDeletedDigest {
				fileDigests[rel] = domain.KeyFileDeletedDigest
			}
		}
	}
	verifyBody, _ := json.Marshal(map[string]any{
		"actualCommitSha": takeoverRes.Verification.ActualCommitSHA,
		"actualTreeSha":   takeoverRes.Verification.ActualTreeSHA,
		"fileDigests":     fileDigests,
		"presentFiles":    presentFiles,
		"branchOnly":      takeoverRes.TransferUsed == "none" && takeoverRes.Verification.ActualTreeSHA == "",
		"worktreePath":    takeoverRes.Verification.WorktreePath,
		"handoffPath":     takeoverRes.Verification.HandoffPath,
	})
	verifyPath := fmt.Sprintf("/api/collab/topics/%s/candidates/%s/verify-takeover", url.PathEscape(topicID), url.PathEscape(candidateID))
	if vRaw, vSt, _, vErr := s.companionServerHTTPRequest(ctx, http.MethodPost, verifyPath, verifyBody, "application/json"); vErr == nil && vSt == http.StatusOK {
		var srvVerify struct {
			Verification domain.CandidateTakeoverVerification `json:"verification"`
		}
		if json.Unmarshal(vRaw, &srvVerify) == nil && srvVerify.Verification.Status != "" {
			// Both local and server verification must agree before unlocking V2.
			if !srvVerify.Verification.CanStartV2 {
				takeoverRes.Verification = srvVerify.Verification
			}
		}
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

	// Verification passed -> optionally hand off the topic to THIS device using the verified takeover worktree.
	handoffTriggered := false
	var handoffResp map[string]any
	if in.Handoff {
		devID, devName := s.DeviceIdentity()
		forceImm := true
		if in.ForceImmediate != nil {
			forceImm = *in.ForceImmediate
		}
		hoPayload := map[string]any{
			"targetDeviceId": devID,
			"forceImmediate": forceImm,
			"note":           firstNonEmptyStr(strings.TrimSpace(in.Note), fmt.Sprintf("已在 %s 核对 V1 文件树 (%s) 并本地接管", firstNonEmptyStr(devName, devID), takeoverShortSHA(takeoverRes.Verification.ActualTreeSHA))),
		}
		if takeoverRes.Worktree != nil && takeoverRes.Worktree.ID != "" {
			hoPayload["worktreeId"] = takeoverRes.Worktree.ID
		}
		if strings.TrimSpace(in.Tool) != "" {
			hoPayload["tool"] = strings.TrimSpace(in.Tool)
		}
		hoBytes, _ := json.Marshal(hoPayload)
		hoPath := fmt.Sprintf("/api/collab/topics/%s/handoff", url.PathEscape(topicID))
		if hRaw, hSt, _, hErr := s.companionServerHTTPRequest(ctx, http.MethodPost, hoPath, hoBytes, "application/json"); hErr == nil && hSt >= 200 && hSt < 300 {
			handoffTriggered = true
			_ = json.Unmarshal(hRaw, &handoffResp)
			go s.PollCollabCommands(context.Background())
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
	if tok := strings.TrimSpace(cfg.APIToken); tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	// Do not forward desktop Origin (e.g. wails://wails) on server-to-server Bearer API calls,
	// matching Companion Client.do() so the server's same-origin CORS guard does not reject it.

	httpClient := &http.Client{Timeout: 60 * time.Second}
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
