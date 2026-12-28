package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"agentflow/internal/builtinagent"
	"agentflow/internal/domain"
	"agentflow/internal/preview"

	"github.com/gin-gonic/gin"
)

type adeContractHandlers struct {
	*deps
	wi *workItemsHandlers
}

var adeDockerOrphanCleanupOnce sync.Once

func newADEPreviewHandler(d *deps, wi *workItemsHandlers) adePreviewHandler {
	if flag.Lookup("test.v") == nil && shouldUseDockerPreviewRuntime() {
		adeDockerOrphanCleanupOnce.Do(func() {
			go func() {
				ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
				defer cancel()
				_, _ = cleanupOrphanedPreviewContainers(ctx, "")
			}()
		})
	}
	return &adeContractHandlers{deps: d, wi: wi}
}

func (h *adeContractHandlers) resolveRepositoryLocalPath(ctx context.Context, rp domain.Repository, ensureClone bool) string {
	if lp := strings.TrimSpace(rp.LocalPath); lp != "" {
		if st, err := os.Stat(lp); err == nil && st.IsDir() {
			return lp
		}
	}
	if h.deps != nil {
		if lp := strings.TrimSpace(h.deps.effectiveKBRepoPath(ctx, rp, 0, ensureClone, false)); lp != "" {
			return lp
		}
	}
	return strings.TrimSpace(rp.LocalPath)
}

func (h *adeContractHandlers) authorizeRepoRead(c *gin.Context, rp domain.Repository) bool {
	if !authRequired() {
		return true
	}
	if strings.TrimSpace(rp.ProjectID) != "" {
		return h.requireProjectReader(c, rp.ProjectID)
	}
	if _, ok := h.requestUser(c.Request, true); !ok {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "authentication required"})
		return false
	}
	return true
}

func (h *adeContractHandlers) authorizeRepoWrite(c *gin.Context, rp domain.Repository) bool {
	if !authRequired() {
		return true
	}
	if strings.TrimSpace(rp.ProjectID) != "" {
		return h.requireProjectWriter(c, rp.ProjectID)
	}
	if _, ok := h.requestUser(c.Request, true); !ok {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "authentication required"})
		return false
	}
	return true
}

// GET /api/v1/repositories/:id/ade-contract
func (h *adeContractHandlers) GetRepoContract(c *gin.Context) {
	repoID := strings.TrimSpace(c.Param("id"))
	rp, ok := h.repo.Repository(repoID)
	if !ok {
		c.JSON(http.StatusNotFound, gin.H{"error": "repository not found"})
		return
	}
	if !h.authorizeRepoRead(c, rp) {
		return
	}
	repoPath := h.resolveRepositoryLocalPath(c.Request.Context(), rp, false)
	if repoPath == "" {
		c.JSON(http.StatusOK, gin.H{
			"ok":            true,
			"repositoryId":  rp.ID,
			"projectId":     rp.ProjectID,
			"path":          preview.ADEContractRelPath,
			"hasL1Contract": false,
			"l1Valid":       false,
			"tier":          "unconfigured",
		})
		return
	}

	l1Contract, l1Found, l1Err := preview.LoadADEContract(repoPath)
	l2Contract, l2Match, l2Err := preview.DetectADEContractPreset(repoPath)

	resp := gin.H{
		"ok":            true,
		"repositoryId":  rp.ID,
		"projectId":     rp.ProjectID,
		"path":          preview.ADEContractRelPath,
		"hasL1Contract": l1Found,
		"l1Valid":       l1Found && l1Err == nil,
	}
	if l1Err != nil {
		resp["l1Error"] = l1Err.Error()
	}
	if l2Err == nil {
		resp["preset"] = l2Match
		resp["l2Contract"] = l2Contract
	}

	if l1Found && l1Err == nil {
		resp["tier"] = "l1_contract"
		resp["contract"] = l1Contract
		resp["l1Contract"] = l1Contract
		if yamlText, err := preview.RenderADEContractYAML(l1Contract, ""); err == nil {
			resp["yaml"] = yamlText
		}
	} else if l2Err == nil {
		resp["tier"] = "l2_preset"
		resp["contract"] = l2Contract
		if yamlText, err := preview.RenderADEContractYAML(l2Contract, "Detected L2 preset: "+l2Match.Preset); err == nil {
			resp["yaml"] = yamlText
		}
	} else {
		resp["tier"] = "static"
	}
	c.JSON(http.StatusOK, resp)
}

// POST /api/v1/repositories/:id/ade-contract/generate
func (h *adeContractHandlers) GenerateRepoContract(c *gin.Context) {
	repoID := strings.TrimSpace(c.Param("id"))
	rp, ok := h.repo.Repository(repoID)
	if !ok {
		c.JSON(http.StatusNotFound, gin.H{"error": "repository not found"})
		return
	}
	if !h.authorizeRepoWrite(c, rp) {
		return
	}
	repoPath := h.resolveRepositoryLocalPath(c.Request.Context(), rp, true)
	if repoPath == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "repository has no local checkout"})
		return
	}

	var in struct {
		Persist *bool `json:"persist"`
		UseAI   bool  `json:"useAi"`
	}
	if c.Request.ContentLength > 0 {
		if !decodeLimit(c, &in, 64<<10) {
			return
		}
	}
	persist := true
	if in.Persist != nil {
		persist = *in.Persist
	}

	var refineFn func(context.Context, string) (string, error)
	if in.UseAI && h.deps != nil && h.deps.kbBuiltinComplete != nil {
		refineFn = func(ctx context.Context, prompt string) (string, error) {
			res := h.deps.kbBuiltinComplete(ctx, builtinagent.CompletionRequest{
				SystemPrompt: "你是 Webuddy ADE 契约生成助手，仅输出合法的 .webuddy/ade.yaml。",
				UserPrompt:   prompt,
			})
			if strings.TrimSpace(res.Error) != "" {
				return "", errors.New(res.Error)
			}
			return res.Text, nil
		}
	}

	var tmhInspectFn func(context.Context, string) ([]string, []string, string, error)
	if h.wi != nil && h.wi.codeKB != nil {
		kb := h.wi.codeKB
		tmhInspectFn = func(ctx context.Context, rDir string) ([]string, []string, string, error) {
			tmhCtx, cancel := context.WithTimeout(ctx, 6*time.Second)
			defer cancel()
			_, _ = kb.Scan(tmhCtx, rDir)
			raw, err := kb.Chain(tmhCtx, rDir, "auth security login session token payment billing admin db migration schema", 8)
			if err != nil || len(raw) == 0 {
				return nil, nil, "", err
			}
			var payload struct {
				Chain struct {
					Flows []struct {
						Name    string   `json:"name"`
						Domain  string   `json:"domain"`
						Trigger string   `json:"trigger"`
						File    string   `json:"file"`
						Tables  []string `json:"tables"`
					} `json:"flows"`
				} `json:"chain"`
			}
			if uErr := json.Unmarshal(raw, &payload); uErr != nil {
				return nil, nil, "", uErr
			}
			var risks, quicks, summaryLines []string
			seenRisk := map[string]bool{}
			seenQuick := map[string]bool{}
			for _, fl := range payload.Chain.Flows {
				f := filepath.ToSlash(strings.TrimSpace(fl.File))
				if f != "" {
					low := strings.ToLower(f + " " + fl.Domain + " " + fl.Name + " " + strings.Join(fl.Tables, " "))
					isHighRisk := len(fl.Tables) > 0 ||
						strings.Contains(low, "auth") ||
						strings.Contains(low, "security") ||
						strings.Contains(low, "login") ||
						strings.Contains(low, "session") ||
						strings.Contains(low, "token") ||
						strings.Contains(low, "payment") ||
						strings.Contains(low, "billing") ||
						strings.Contains(low, "admin") ||
						strings.Contains(low, "migration") ||
						strings.Contains(low, "schema")
					if isHighRisk && !seenRisk[f] {
						seenRisk[f] = true
						risks = append(risks, f)
					}
					summaryLines = append(summaryLines, fmt.Sprintf("- flow=%s domain=%s file=%s tables=%s", fl.Name, fl.Domain, f, strings.Join(fl.Tables, ",")))
				}
				trig := strings.TrimSpace(fl.Trigger)
				if idx := strings.IndexByte(trig, '/'); idx >= 0 {
					pathCand := strings.Fields(trig[idx:])[0]
					if strings.HasPrefix(pathCand, "/") && !strings.ContainsAny(pathCand, "*:{}") && !seenQuick[pathCand] {
						seenQuick[pathCand] = true
						quicks = append(quicks, pathCand)
					}
				}
			}
			return risks, quicks, strings.Join(summaryLines, "\n"), nil
		}
	}

	contract, match, yamlText, writtenPath, err := preview.GenerateADEContract(c.Request.Context(), repoPath, preview.GenerateADEContractOptions{
		Persist:      persist,
		RefineFn:     refineFn,
		TMHInspectFn: tmhInspectFn,
	})
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"ok":           true,
		"repositoryId": rp.ID,
		"projectId":    rp.ProjectID,
		"persisted":    persist,
		"path":         preview.ADEContractRelPath,
		"writtenPath":  writtenPath,
		"preset":       match,
		"contract":     contract,
		"yaml":         yamlText,
	})
}

// POST /api/v1/repositories/:id/ade-contract/export
func (h *adeContractHandlers) ExportRepoContract(c *gin.Context) {
	repoID := strings.TrimSpace(c.Param("id"))
	rp, ok := h.repo.Repository(repoID)
	if !ok {
		c.JSON(http.StatusNotFound, gin.H{"error": "repository not found"})
		return
	}
	if !h.authorizeRepoWrite(c, rp) {
		return
	}
	repoPath := h.resolveRepositoryLocalPath(c.Request.Context(), rp, true)
	if repoPath == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "repository has no local checkout"})
		return
	}

	var in struct {
		Contract *preview.ADEContract `json:"contract"`
		Preset   string               `json:"preset"`
	}
	if c.Request.ContentLength > 0 {
		if !decodeLimit(c, &in, 128<<10) {
			return
		}
	}

	var contract preview.ADEContract
	var match preview.ADEPresetMatch
	if in.Contract != nil {
		contract = *in.Contract
		if err := preview.ValidateADEContract(&contract); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		match = preview.ADEPresetMatch{
			Preset:     nonEmptyStr(in.Preset, "custom"),
			Confidence: "high",
			Reason:     "用户确认导出的契约",
		}
	} else {
		var err error
		contract, match, err = preview.DetectADEContractPreset(repoPath)
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
	}

	writtenPath, yamlText, err := preview.ExportADEContractYAML(repoPath, contract, match.Preset)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"ok":           true,
		"repositoryId": rp.ID,
		"projectId":    rp.ProjectID,
		"path":         preview.ADEContractRelPath,
		"writtenPath":  writtenPath,
		"preset":       match,
		"contract":     contract,
		"yaml":         yamlText,
	})
}

func (h *adeContractHandlers) loadAuthoritativeWorkItemAndCandidate(c *gin.Context) (domain.WorkItem, domain.Candidate, bool) {
	workItemID := strings.TrimSpace(c.Param("id"))
	candID := strings.TrimSpace(c.Param("candId"))
	wi, found, err := h.repo.GetWorkItem(workItemID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return domain.WorkItem{}, domain.Candidate{}, false
	}
	if !found {
		c.JSON(http.StatusNotFound, gin.H{"error": "work item not found"})
		return domain.WorkItem{}, domain.Candidate{}, false
	}
	// Always enforce authoritative WorkItem.ProjectID, ignoring client-supplied projectId.
	if authRequired() && wi.ProjectID != "" && !h.requireProjectReader(c, wi.ProjectID) {
		return domain.WorkItem{}, domain.Candidate{}, false
	}
	cand, cFound, err := h.repo.GetCandidate(wi.ID, candID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return domain.WorkItem{}, domain.Candidate{}, false
	}
	if !cFound {
		c.JSON(http.StatusNotFound, gin.H{"error": "candidate not found"})
		return domain.WorkItem{}, domain.Candidate{}, false
	}
	return wi, cand, true
}

// POST /api/v1/work-items/:id/candidates/:candId/preview/launch
func (h *adeContractHandlers) LaunchCandidatePreview(c *gin.Context) {
	wi, cand, ok := h.loadAuthoritativeWorkItemAndCandidate(c)
	if !ok {
		return
	}
	var userID int64
	userName := "preview-user"
	if u, uok := h.requestUser(c.Request, true); uok && u != nil {
		userID = u.ID
		userName = firstNonEmpty(strings.TrimSpace(u.ChineseName), strings.TrimSpace(u.LoginName))
	} else if authRequired() {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "请先登录 Webuddy 后再体验候选预览"})
		return
	}

	var in candidatePreviewLaunchInput
	if c.Request.ContentLength > 0 {
		_ = c.ShouldBindJSON(&in)
	}
	// Never trust client-supplied upstream loopback URLs or project/commit/tree metadata on authoritative launch.
	in.UpstreamURL = ""
	in.ResetUpstreamPath = ""
	// Authoritative snapshot & project bridge from WorkItemsRepo (never trust client projectId/commit/tree).
	in.ProjectID = wi.ProjectID
	in.TopicID = wi.ID
	in.FrozenCommitSHA = cand.CommitSHA
	in.FrozenTreeSHA = cand.TreeSHA
	in.SnapshotArchivePath = resolveCandidateSnapshotPath(cand)
	in.PolicyPreviewTier = wi.Policy.PreviewTier
	repoID := nonEmptyStr(cand.RepositoryID, wi.RepositoryID)
	if repoID != "" && h.repo != nil {
		if rp, rok := h.repo.Repository(repoID); rok {
			in.SourceRepoPath = h.resolveRepositoryLocalPath(c.Request.Context(), rp, false)
		}
	}

	h.deps.launchCandidatePreviewWithInput(c, cand.ID, userID, userName, in)
	defaultEventHub.publish("preview_changed", wi.ProjectID, cand.ID)
}

// GET /api/v1/work-items/:id/candidates/:candId/preview/status
func (h *adeContractHandlers) CandidatePreviewStatus(c *gin.Context) {
	wi, cand, ok := h.loadAuthoritativeWorkItemAndCandidate(c)
	if !ok {
		return
	}
	c.JSON(http.StatusOK, buildCandidatePreviewStatusDTOForOrigin(cand.ID, wi.ProjectID, requestOriginFromContext(c)))
}

// POST /api/v1/work-items/:id/candidates/:candId/preview/stop
func (h *adeContractHandlers) StopCandidatePreview(c *gin.Context) {
	wi, cand, ok := h.loadAuthoritativeWorkItemAndCandidate(c)
	if !ok {
		return
	}
	if authRequired() {
		if _, uok := h.requestUser(c.Request, true); !uok {
			c.JSON(http.StatusUnauthorized, gin.H{"error": "请先登录"})
			return
		}
	}
	m := defaultCandidatePreviewMgr
	m.mu.Lock()
	inst := m.instances[cand.ID]
	var nextQueued string
	if inst != nil {
		inst.stopProcessPreserveSnapshot()
	}
	if len(m.queue) > 0 {
		nextQueued = m.queue[0].CandidateID
	}
	m.mu.Unlock()
	defaultEventHub.publish("preview_changed", wi.ProjectID, cand.ID)
	c.JSON(http.StatusOK, gin.H{
		"ok":                true,
		"workItemId":        wi.ID,
		"candidateId":       cand.ID,
		"stopped":           true,
		"snapshotPreserved": true,
		"nextQueued":        nextQueued,
	})
}

// POST /api/v1/work-items/:id/candidates/:candId/preview/reset
func (h *adeContractHandlers) ResetCandidatePreview(c *gin.Context) {
	wi, cand, ok := h.loadAuthoritativeWorkItemAndCandidate(c)
	if !ok {
		return
	}
	var userID int64
	if u, uok := h.requestUser(c.Request, true); uok && u != nil {
		userID = u.ID
	} else if authRequired() {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "请先登录"})
		return
	}
	m := defaultCandidatePreviewMgr
	m.mu.Lock()
	inst := m.instances[cand.ID]
	var activeUserSessions []*candidatePreviewSession
	if inst != nil && inst.ResetUpstreamPath != "" {
		for _, s := range m.sessions {
			if s.CandidateID == cand.ID && s.UserID == userID && !s.revoked {
				activeUserSessions = append(activeUserSessions, s)
			}
		}
	}
	m.mu.Unlock()
	if inst != nil && inst.ResetUpstreamPath != "" {
		for _, s := range activeUserSessions {
			h.forwardUpstreamUserReset(c.Request.Context(), inst, s)
		}
	}
	count, _, err := m.resetUserCandidate(cand.ID, userID, true)
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": err.Error()})
		return
	}
	defaultEventHub.publish("preview_changed", wi.ProjectID, cand.ID)
	c.JSON(http.StatusOK, gin.H{
		"ok":          true,
		"workItemId":  wi.ID,
		"candidateId": cand.ID,
		"userId":      userID,
		"resetCount":  count,
		"scope":       "self_candidate_only",
		"message":     "已仅重置您本人在当前候选版本中的体验数据与会话，不影响他人和其他版本",
	})
}
