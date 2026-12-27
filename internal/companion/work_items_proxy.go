package companion

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"

	"agentflow/internal/domain"

	"github.com/gin-gonic/gin"
)

func (svc *Service) registerWorkItemProxyRoutes(r *gin.Engine) {
	// Projects & members
	r.GET("/api/v1/projects", svc.listAssignedProjects)
	r.GET("/api/v1/projects/:id/members", func(c *gin.Context) {
		out, err := svc.API().ListProjectMembers(c.Request.Context(), c.Param("id"))
		if err != nil {
			writeProxyError(c, err)
			return
		}
		c.JSON(http.StatusOK, out)
	})

	// Unified ADE SSE event stream (/api/v1/events)
	r.GET("/api/v1/events", func(c *gin.Context) {
		resp, err := svc.API().StreamADEEvents(c.Request.Context())
		if err != nil {
			writeProxyError(c, err)
			return
		}
		defer resp.Body.Close()
		c.Header("Content-Type", "text/event-stream; charset=utf-8")
		c.Header("Cache-Control", "no-cache, no-transform")
		c.Header("Connection", "keep-alive")
		c.Header("X-Accel-Buffering", "no")
		c.Status(http.StatusOK)
		flusher, canFlush := c.Writer.(http.Flusher)
		if canFlush {
			flusher.Flush()
		}
		buf := make([]byte, 4096)
		for {
			n, rErr := resp.Body.Read(buf)
			if n > 0 {
				if _, wErr := c.Writer.Write(buf[:n]); wErr != nil {
					return
				}
				if canFlush {
					flusher.Flush()
				}
			}
			if rErr != nil {
				return
			}
		}
	})

	// Unified WorkItem CRUD + Entry + Candidate + Review + Signoff + Verification + ROI + VSCode routes
	r.POST("/api/v1/work-items/smart-entry", func(c *gin.Context) {
		svc.proxyAuthedServerRequest(c)
		if c.Writer.Status() < 400 {
			go svc.PollCollabCommands(context.Background())
		}
	})
	r.GET("/api/v1/work-items", svc.proxyAuthedServerRequest)
	r.POST("/api/v1/work-items", svc.proxyAuthedServerRequest)
	r.GET("/api/v1/work-items/:id", svc.proxyAuthedServerRequest)
	r.PATCH("/api/v1/work-items/:id", svc.proxyAuthedServerRequest)
	r.DELETE("/api/v1/work-items/:id", svc.proxyAuthedServerRequest)
	r.POST("/api/v1/work-items/:id/subtasks", svc.proxyAuthedServerRequest)
	r.PUT("/api/v1/work-items/:id/policy", svc.proxyAuthedServerRequest)
	r.POST("/api/v1/work-items/:id/dispatch", func(c *gin.Context) {
		svc.proxyAuthedServerRequest(c)
		if c.Writer.Status() < 400 {
			go svc.PollCollabCommands(context.Background())
		}
	})
	r.POST("/api/v1/work-items/:id/entries", svc.proxyAuthedServerRequest)
	r.PATCH("/api/v1/work-items/:id/entries/:entryId", svc.proxyAuthedServerRequest)
	r.GET("/api/v1/work-items/:id/candidates", svc.proxyAuthedServerRequest)
	r.POST("/api/v1/work-items/:id/candidates", svc.proxyAuthedServerRequest)
	r.GET("/api/v1/work-items/:id/delivery-sheet", svc.proxyAuthedServerRequest)
	r.POST("/api/v1/work-items/:id/candidates/:candId/confirm-challenge", svc.proxyAuthedServerRequest)
	r.POST("/api/v1/work-items/:id/candidates/:candId/reviews", svc.proxyAuthedServerRequest)
	r.POST("/api/v1/work-items/:id/candidates/:candId/reviews/run", svc.proxyAuthedServerRequest)
	r.POST("/api/v1/work-items/:id/candidates/:candId/blindspots/ack", svc.proxyAuthedServerRequest)
	r.POST("/api/v1/work-items/:id/candidates/:candId/signoffs", svc.proxyAuthedServerRequest)
	r.GET("/api/v1/work-items/:id/candidates/:candId/tmh-impact", svc.proxyAuthedServerRequest)
	r.POST("/api/v1/work-items/:id/candidates/:candId/autotest/run", svc.proxyAuthedServerRequest)
	r.GET("/api/v1/work-items/:id/candidates/:candId/trace-replay", svc.proxyAuthedServerRequest)
	r.POST("/api/v1/work-items/:id/candidates/:candId/trace-replay/pin", svc.proxyAuthedServerRequest)
	r.GET("/api/v1/work-items/:id/candidates/:candId/pr-status", svc.proxyAuthedServerRequest)
	r.POST("/api/v1/work-items/:id/candidates/:candId/pr-verify", svc.handleVerifyOrCreateCandidatePR)
	r.POST("/api/v1/work-items/:id/eject", svc.proxyAuthedServerRequest)
	r.GET("/api/v1/work-items/:id/roi", svc.proxyAuthedServerRequest)
	r.GET("/api/v1/work-items/:id/vscode", svc.proxyAuthedServerRequest)
	r.GET("/api/v1/work-items/:id/vscode/tree", svc.proxyAuthedServerRequest)
	r.GET("/api/v1/work-items/:id/vscode/file", svc.proxyAuthedServerRequest)
	r.GET("/api/v1/work-items/:id/vscode/diff", svc.proxyAuthedServerRequest)

	// ADE contract (L1/L2/L3 preview spec)
	r.GET("/api/v1/repositories/:id/ade-contract", svc.proxyAuthedServerRequest)
	r.POST("/api/v1/repositories/:id/ade-contract/generate", svc.proxyAuthedServerRequest)
	r.POST("/api/v1/repositories/:id/ade-contract/export", svc.proxyAuthedServerRequest)

	// Workspace sessions sync proxy routes
	r.POST("/api/v1/workspace-sessions/sync", svc.proxyAuthedServerRequest)
	r.GET("/api/v1/workspace-sessions", svc.proxyAuthedServerRequest)
	r.GET("/api/v1/workspace-sessions/:id", svc.proxyAuthedServerRequest)
	r.POST("/api/v1/workspace-sessions/:id/notify", svc.proxyAuthedServerRequest)
	r.DELETE("/api/v1/workspace-sessions/:id", svc.proxyAuthedServerRequest)

	// Foolproof Collaboration: Effective Knowledge, Project Workspace Spec, WorkCheckpoints
	r.GET("/api/v1/projects/:id/effective-knowledge", svc.proxyAuthedServerRequest)
	r.GET("/api/v1/projects/:id/workspace-spec", svc.proxyAuthedServerRequest)
	r.PUT("/api/v1/projects/:id/workspace-spec", svc.proxyAuthedServerRequest)
	r.GET("/api/v1/projects/:id/workspace-spec/snapshot", svc.proxyAuthedServerRequest)
	r.POST("/api/v1/checkpoints", svc.proxyAuthedServerRequest)
	r.GET("/api/v1/checkpoints", svc.proxyAuthedServerRequest)
	r.GET("/api/v1/checkpoints/:id", svc.proxyAuthedServerRequest)
	r.GET("/api/v1/checkpoints/:id/snapshot", svc.proxyAuthedServerRequest)
	r.POST("/api/v1/checkpoints/:id/accept", svc.proxyAuthedServerRequest)

	// Candidate L1/L2/L3 preview + freeze + local takeover proxy routes
	svc.registerTakeoverPreviewProxyRoutes(r)

	// Local WorkItem OS / loop / worktree / Astra actions
	svc.registerLoopRoutes(r)
	r.GET("/api/v1/work-items/:id/artifact-preview", svc.artifactPreview)
	r.POST("/api/v1/work-items/:id/astra-review", svc.astraReview)
	r.POST("/api/v1/work-items/:id/astra-queue", svc.astraQueue)
	r.POST("/api/v1/work-items/:id/drop", func(c *gin.Context) {
		var body struct {
			EntryID string `json:"entryId"`
			loopRequest
			TargetDeviceID string `json:"targetDeviceId"`
			Wake           bool   `json:"wake"`
			SyncDoc        *bool  `json:"syncDoc"`
			SyncSources    *bool  `json:"syncSources"`
		}
		if err := c.ShouldBindJSON(&body); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		if wantDev := strings.TrimSpace(body.TargetDeviceID); wantDev != "" {
			if devID, _ := svc.DeviceIdentity(); devID != "" && devID != wantDev {
				c.JSON(http.StatusConflict, gin.H{"error": "该任务已分配给其他执行设备", "code": "wrong_device"})
				return
			}
		}
		s, err := svc.resolveLoop(c.Request.Context(), c.Param("id"), body.loopRequest)
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		syncDoc, syncSources := true, true
		if body.SyncDoc != nil {
			syncDoc = *body.SyncDoc
		}
		if body.SyncSources != nil {
			syncSources = *body.SyncSources
		}
		out, err := svc.DropCollabTopic(c.Request.Context(), CollabDropRequest{
			TopicID:                c.Param("id"),
			EntryID:                body.EntryID,
			WorkspacePath:          s.WorkspacePath,
			SyncDoc:                syncDoc,
			SyncSources:            syncSources,
			ExpectedUpdatedAt:      body.ExpectedUpdatedAt,
			ExpectedContextVersion: body.ExpectedContextVersion,
		})
		if err != nil {
			var upstream *HTTPStatusError
			if errors.Is(err, errCollabTopicConflict) {
				c.JSON(http.StatusConflict, gin.H{"error": err.Error(), "code": "work_item_conflict"})
			} else if errors.As(err, &upstream) {
				writeProxyError(c, err)
			} else {
				c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
			}
			return
		}
		if body.Wake {
			if s.GoalPrompt == "" {
				s.GoalPrompt = out.PromptText
			}
			loop, err := svc.Loops.StartLoop(s)
			if err != nil {
				c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
				return
			}
			if body.CommandID != "" && loop.active() {
				devID, _ := svc.DeviceIdentity()
				go svc.enqueueCommandAck(context.Background(), domain.CollabCommand{ID: body.CommandID, TopicID: c.Param("id"), Kind: "start"}, devID, "applied", "", "", loop)
			}
			c.JSON(http.StatusOK, gin.H{"ok": true, "result": out, "woke": loop.active(), "loop": loop})
			return
		}
		c.JSON(http.StatusOK, gin.H{"ok": true, "result": out})
	})
	r.POST("/api/v1/work-items/:id/receipt", func(c *gin.Context) {
		var req CollabFixReceiptRequest
		if err := c.ShouldBindJSON(&req); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		req.TopicID = c.Param("id")
		if _, err := collabWorkspace(req.WorkspacePath); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		out, err := svc.PostCollabFixReceipt(c.Request.Context(), req)
		if err != nil {
			var upstream *HTTPStatusError
			if errors.As(err, &upstream) {
				writeProxyError(c, err)
			} else {
				c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
			}
			return
		}
		c.JSON(http.StatusCreated, gin.H{"ok": true, "entry": out})
	})
	r.POST("/api/v1/work-items/:id/promote-rule", func(c *gin.Context) {
		var req CollabPromoteRuleRequest
		if err := c.ShouldBindJSON(&req); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		req.TopicID = c.Param("id")
		out, err := svc.PromoteCollabRule(c.Request.Context(), req)
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
			return
		}
		c.JSON(http.StatusOK, gin.H{"ok": true, "result": out})
	})

	// KB search & file bridge onto server /api/webuddy/kb/*
	r.POST("/api/v1/kb/search", func(c *gin.Context) {
		var body map[string]any
		if err := c.ShouldBindJSON(&body); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		out, err := svc.API().ProxyPost(c.Request.Context(), "/api/webuddy/kb/search", body)
		if err != nil {
			writeProxyError(c, err)
			return
		}
		c.JSON(http.StatusOK, out)
	})
	r.GET("/api/v1/kb/document", func(c *gin.Context) {
		path := "/api/webuddy/kb/file?path=" + url.QueryEscape(c.Query("path"))
		if repoID := strings.TrimSpace(c.Query("repositoryId")); repoID != "" {
			path += "&repositoryId=" + url.QueryEscape(repoID)
		}
		if ref := strings.TrimSpace(c.Query("ref")); ref != "" {
			path += "&ref=" + url.QueryEscape(ref)
		}
		out, err := svc.API().ProxyGet(c.Request.Context(), path)
		if err != nil {
			writeProxyError(c, err)
			return
		}
		c.JSON(http.StatusOK, out)
	})

	// Taste Graph <-> Server /api/v1/taste/* bidirectional sync routes
	r.GET("/api/v1/taste/report", svc.handleTasteReport)
	r.POST("/api/v1/taste/atoms", svc.handleTasteUpsertAtoms)
	r.POST("/api/v1/taste/distill-from-work-item", svc.handleTasteDistillFromWorkItem)
	r.POST("/api/v1/taste/publish", svc.handleTastePublish)
}

func (svc *Service) handleTasteReport(c *gin.Context) {
	projectID := strings.TrimSpace(c.Query("projectId"))
	rep, serverRep, summary, err := svc.BuildSyncedTasteReport(c.Request.Context(), projectID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"ok":           true,
		"report":       rep,
		"serverReport": serverRep,
		"sessions":     summary.Sessions,
		"warnings":     summary.Warnings,
	})
}

func (svc *Service) handleTasteUpsertAtoms(c *gin.Context) {
	var raw json.RawMessage
	if err := c.ShouldBindJSON(&raw); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	var batch struct {
		ProjectID string      `json:"projectId"`
		Atoms     []TasteAtom `json:"atoms"`
	}
	_ = json.Unmarshal(raw, &batch)
	if len(batch.Atoms) > 0 {
		savedList := make([]TasteAtom, 0, len(batch.Atoms))
		domainList := make([]domain.TasteAtom, 0, len(batch.Atoms))
		for _, a := range batch.Atoms {
			if strings.TrimSpace(a.Rule) == "" {
				continue
			}
			saved, err := UpsertTasteAtom(a)
			if err != nil {
				c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
				return
			}
			savedList = append(savedList, saved)
			domainList = append(domainList, ToDomainTasteAtom(saved, batch.ProjectID))
		}
		var serverAtoms []domain.TasteAtom
		if len(domainList) > 0 && svc.API() != nil && strings.TrimSpace(svc.Config().ServerURL) != "" {
			if srv, err := svc.API().UpsertServerTasteAtoms(c.Request.Context(), batch.ProjectID, domainList); err == nil {
				serverAtoms = srv
			}
		}
		c.JSON(http.StatusOK, gin.H{"ok": true, "atoms": savedList, "serverAtoms": serverAtoms})
		return
	}

	var single TasteAtom
	if err := json.Unmarshal(raw, &single); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	if strings.TrimSpace(single.Rule) == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "rule is required"})
		return
	}
	saved, serverAtoms, syncErr := svc.SyncAndSaveTasteAtom(c.Request.Context(), batch.ProjectID, single)
	if syncErr != nil && saved.ID == "" {
		c.JSON(http.StatusInternalServerError, gin.H{"error": syncErr.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true, "atom": saved, "serverAtoms": serverAtoms})
}

func (svc *Service) handleTasteDistillFromWorkItem(c *gin.Context) {
	var body struct {
		WorkItemID string `json:"workItemId"`
		Note       string `json:"note"`
	}
	if err := c.ShouldBindJSON(&body); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	resp, err := svc.API().DistillTasteFromWorkItem(c.Request.Context(), body.WorkItemID, body.Note)
	if err != nil {
		writeProxyError(c, err)
		return
	}
	var toMerge []domain.TasteAtom
	if distilledRaw, ok := resp["distilled"]; ok {
		if b, mErr := json.Marshal(distilledRaw); mErr == nil {
			var dAtoms []domain.TasteAtom
			if uErr := json.Unmarshal(b, &dAtoms); uErr == nil {
				for _, da := range dAtoms {
					if strings.TrimSpace(da.Rule) != "" {
						toMerge = append(toMerge, da)
					}
				}
			}
		}
	}
	if len(toMerge) == 0 {
		if atomRaw, ok := resp["atom"]; ok {
			if b, mErr := json.Marshal(atomRaw); mErr == nil {
				var dAtom domain.TasteAtom
				if uErr := json.Unmarshal(b, &dAtom); uErr == nil && strings.TrimSpace(dAtom.Rule) != "" {
					toMerge = append(toMerge, dAtom)
				}
			}
		}
	}
	if len(toMerge) > 0 {
		_, _ = MergeServerTasteAtoms(toMerge)
	}
	c.JSON(http.StatusOK, resp)
}

func (svc *Service) handleTastePublish(c *gin.Context) {
	var body struct {
		AtomID        string     `json:"atomId"`
		Atom          *TasteAtom `json:"atom"`
		ProjectID     string     `json:"projectId"`
		Scope         string     `json:"scope"`
		Mandatory     bool       `json:"mandatory"`
		PromoteAsRule bool       `json:"promoteAsRule"`
	}
	if err := c.ShouldBindJSON(&body); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	resp, saved, err := svc.PublishTasteAtomToServer(
		c.Request.Context(),
		body.AtomID,
		body.Atom,
		body.ProjectID,
		firstNonEmptyStr(body.Scope, "project"),
		body.Mandatory,
		body.PromoteAsRule,
	)
	if err != nil {
		var upstream *HTTPStatusError
		if errors.As(err, &upstream) {
			writeProxyError(c, err)
			return
		}
		status := http.StatusInternalServerError
		if strings.Contains(err.Error(), "required") {
			status = http.StatusBadRequest
		}
		c.JSON(status, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"ok":            true,
		"atom":          saved,
		"knowledgeItem": resp["knowledgeItem"],
		"ruleId":        resp["ruleId"],
		"remote":        resp,
	})
}
