package companion

import (
	"agentflow/internal/domain"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
)

//go:embed ui/index.html
var controlDeckHTML []byte

//go:embed ui/vendor/xterm.js
var xtermJS []byte

//go:embed ui/vendor/xterm.css
var xtermCSS []byte

// NewServer creates the local loopback Control Deck HTTP + WebSocket handler.
func NewServer(svc *Service) http.Handler {
	gin.SetMode(gin.ReleaseMode)
	r := gin.New()
	r.Use(gin.Recovery())
	r.Use(loopbackOriginGuard())

	upgrader := websocket.Upgrader{
		CheckOrigin: func(r *http.Request) bool {
			return isAllowedLoopbackOrigin(r.Header.Get("Origin"))
		},
	}

	r.GET("/", func(c *gin.Context) {
		c.Data(http.StatusOK, "text/html; charset=utf-8", controlDeckHTML)
	})

	r.GET("/vendor/xterm.js", func(c *gin.Context) {
		c.Data(http.StatusOK, "application/javascript; charset=utf-8", xtermJS)
	})

	r.GET("/vendor/xterm.css", func(c *gin.Context) {
		c.Data(http.StatusOK, "text/css; charset=utf-8", xtermCSS)
	})

	r.GET("/api/sync/status", func(c *gin.Context) {
		force := c.Query("force") == "1" || c.Query("force") == "true"
		c.JSON(http.StatusOK, gin.H{"ok": true, "sync": svc.SyncStatus(c.Request.Context(), force)})
	})
	r.GET("/api/collab/topics", func(c *gin.Context) {
		out, err := svc.Client.ListCollabTopics(c.Request.Context(), c.Query("projectId"))
		if err != nil {
			c.JSON(http.StatusBadGateway, gin.H{"error": err.Error()})
			return
		}
		if out == nil {
			out = []domain.CollabTopic{}
		}
		c.JSON(http.StatusOK, gin.H{"ok": true, "topics": out})
	})
	r.POST("/api/collab/topics", func(c *gin.Context) {
		var body map[string]any
		if err := c.ShouldBindJSON(&body); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		out, err := svc.Client.CreateCollabTopic(c.Request.Context(), body)
		if err != nil {
			c.JSON(http.StatusBadGateway, gin.H{"error": err.Error()})
			return
		}
		c.JSON(http.StatusCreated, gin.H{"ok": true, "topic": out})
	})
	r.PUT("/api/collab/topics/:id", func(c *gin.Context) {
		var body map[string]any
		if err := c.ShouldBindJSON(&body); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		out, err := svc.Client.UpdateCollabTopic(c.Request.Context(), c.Param("id"), body)
		if err != nil {
			c.JSON(http.StatusBadGateway, gin.H{"error": err.Error()})
			return
		}
		c.JSON(http.StatusOK, gin.H{"ok": true, "topic": out})
	})
	r.DELETE("/api/collab/topics/:id", func(c *gin.Context) {
		if err := svc.Client.DeleteCollabTopic(c.Request.Context(), c.Param("id")); err != nil {
			c.JSON(http.StatusBadGateway, gin.H{"error": err.Error()})
			return
		}
		c.JSON(http.StatusOK, gin.H{"ok": true})
	})
	r.POST("/api/collab/topics/:id/sources", func(c *gin.Context) {
		ct := c.GetHeader("Content-Type")
		if strings.HasPrefix(strings.ToLower(ct), "multipart/form-data") {
			out, err := svc.Client.ProxyCollabMultipartUpload(c.Request.Context(), c.Param("id"), ct, c.Request.Body)
			if err != nil {
				c.JSON(http.StatusBadGateway, gin.H{"error": err.Error()})
				return
			}
			c.JSON(http.StatusCreated, gin.H{"ok": true, "source": out})
			return
		}
		var body map[string]any
		if err := c.ShouldBindJSON(&body); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		out, err := svc.Client.UploadCollabSourceJSON(c.Request.Context(), c.Param("id"), body)
		if err != nil {
			c.JSON(http.StatusBadGateway, gin.H{"error": err.Error()})
			return
		}
		c.JSON(http.StatusCreated, gin.H{"ok": true, "source": out})
	})
	r.GET("/api/collab/topics/:id/sources/:sourceId/raw", func(c *gin.Context) {
		resp, err := svc.Client.StreamCollabSourceRaw(c.Request.Context(), c.Param("id"), c.Param("sourceId"), c.GetHeader("Range"))
		if err != nil {
			c.JSON(http.StatusBadGateway, gin.H{"error": err.Error()})
			return
		}
		defer resp.Body.Close()
		for _, hdr := range []string{"Content-Type", "Content-Length", "Content-Range", "Accept-Ranges", "Content-Disposition", "Last-Modified", "ETag"} {
			if v := resp.Header.Get(hdr); v != "" {
				c.Header(hdr, v)
			}
		}
		c.Status(resp.StatusCode)
		_, _ = io.Copy(c.Writer, resp.Body)
	})
	r.GET("/api/collab/topics/:id/delivery-sheet", func(c *gin.Context) {
		out, err := svc.Client.GetCollabDeliverySheet(c.Request.Context(), c.Param("id"))
		if err != nil {
			writeDeliveryProxyError(c, err)
			return
		}
		c.JSON(http.StatusOK, out)
	})
	r.POST("/api/collab/topics/:id/candidates", func(c *gin.Context) {
		var body map[string]any
		if err := c.ShouldBindJSON(&body); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		out, err := svc.Client.CreateCollabDeliveryCandidate(c.Request.Context(), c.Param("id"), body)
		if err != nil {
			writeDeliveryProxyError(c, err)
			return
		}
		c.JSON(http.StatusCreated, out)
	})
	r.POST("/api/collab/topics/:id/accept", func(c *gin.Context) {
		var body map[string]any
		if err := c.ShouldBindJSON(&body); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		out, err := svc.Client.RecordCollabAcceptance(c.Request.Context(), c.Param("id"), body)
		if err != nil {
			writeDeliveryProxyError(c, err)
			return
		}
		c.JSON(http.StatusCreated, out)
	})
	r.POST("/api/collab/topics/:id/entries", func(c *gin.Context) {
		var req domain.CollabEntry
		if err := c.ShouldBindJSON(&req); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		out, err := svc.Client.CreateCollabEntry(c.Request.Context(), c.Param("id"), req)
		if err != nil {
			c.JSON(http.StatusBadGateway, gin.H{"error": err.Error()})
			return
		}
		c.JSON(http.StatusCreated, gin.H{"ok": true, "entry": out})
	})
	r.PATCH("/api/collab/topics/:id/entries/:entryId", func(c *gin.Context) {
		var body map[string]any
		if err := c.ShouldBindJSON(&body); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		out, err := svc.Client.PatchCollabEntry(c.Request.Context(), c.Param("id"), c.Param("entryId"), body)
		if err != nil {
			c.JSON(http.StatusBadGateway, gin.H{"error": err.Error()})
			return
		}
		c.JSON(http.StatusOK, gin.H{"ok": true, "entry": out})
	})
	r.POST("/api/collab/orchestrate", func(c *gin.Context) {
		var body map[string]any
		if err := c.ShouldBindJSON(&body); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		out, err := svc.Client.OrchestrateCollab(c.Request.Context(), body)
		if err != nil {
			c.JSON(http.StatusBadGateway, gin.H{"error": err.Error()})
			return
		}
		c.JSON(http.StatusOK, out)
	})
	r.POST("/api/collab/polish-prompt", func(c *gin.Context) {
		var body map[string]any
		if err := c.ShouldBindJSON(&body); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		out, err := svc.Client.PolishCollabPrompt(c.Request.Context(), body)
		if err != nil {
			c.JSON(http.StatusBadGateway, gin.H{"error": err.Error()})
			return
		}
		c.JSON(http.StatusOK, out)
	})
	r.GET("/api/collab/devices", func(c *gin.Context) {
		out, err := svc.Client.GetCollabDevices(c.Request.Context())
		if err != nil {
			c.JSON(http.StatusBadGateway, gin.H{"error": err.Error()})
			return
		}
		c.JSON(http.StatusOK, out)
	})
	r.POST("/api/collab/kb/search", func(c *gin.Context) {
		var body map[string]any
		if err := c.ShouldBindJSON(&body); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		out, err := svc.Client.SearchCollabKB(c.Request.Context(), body)
		if err != nil {
			c.JSON(http.StatusBadGateway, gin.H{"error": err.Error()})
			return
		}
		c.JSON(http.StatusOK, out)
	})
	r.GET("/api/collab/kb/document", func(c *gin.Context) {
		out, err := svc.Client.GetCollabKBDocument(c.Request.Context(), c.Query("source"), c.Query("path"), c.Query("projectId"))
		if err != nil {
			c.JSON(http.StatusBadGateway, gin.H{"error": err.Error()})
			return
		}
		c.JSON(http.StatusOK, out)
	})
	r.GET("/api/collab/rstack-summary", func(c *gin.Context) {
		out, err := svc.Client.GetCollabRstackSummary(c.Request.Context(), c.Query("topicId"))
		if err != nil {
			c.JSON(http.StatusBadGateway, gin.H{"error": err.Error()})
			return
		}
		c.JSON(http.StatusOK, out)
	})
	r.POST("/api/collab/dispatch-runs", func(c *gin.Context) {
		var body map[string]any
		if err := c.ShouldBindJSON(&body); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		out, err := svc.Client.RecordCollabDispatchRun(c.Request.Context(), body)
		if err != nil {
			c.JSON(http.StatusBadGateway, gin.H{"error": err.Error()})
			return
		}
		c.JSON(http.StatusCreated, out)
	})
	r.GET("/api/collab/topics/:id", func(c *gin.Context) {
		out, err := svc.Client.GetCollabTopic(c.Request.Context(), c.Param("id"))
		if err != nil {
			c.JSON(http.StatusBadGateway, gin.H{"error": err.Error()})
			return
		}
		if out.Sources == nil {
			out.Sources = []domain.CollabSource{}
		}
		if out.Entries == nil {
			out.Entries = []domain.CollabEntry{}
		}
		c.JSON(http.StatusOK, gin.H{"ok": true, "topic": out.Topic, "sources": out.Sources, "entries": out.Entries})
	})
	r.POST("/api/collab/topics/:id/drop", func(c *gin.Context) {
		var body struct {
			EntryID       string `json:"entryId"`
			WorkspacePath string `json:"workspacePath"`
			SyncDoc       *bool  `json:"syncDoc"`
			SyncSources   *bool  `json:"syncSources"`
		}
		if err := c.ShouldBindJSON(&body); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		if _, err := collabWorkspace(body.WorkspacePath); err != nil {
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
			TopicID:       c.Param("id"),
			EntryID:       body.EntryID,
			WorkspacePath: body.WorkspacePath,
			SyncDoc:       syncDoc,
			SyncSources:   syncSources,
		})
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
			return
		}
		c.JSON(http.StatusOK, gin.H{"ok": true, "result": out})
	})
	r.POST("/api/collab/topics/:id/receipt", func(c *gin.Context) {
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
			c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
			return
		}
		c.JSON(http.StatusCreated, gin.H{"ok": true, "entry": out})
	})
	r.POST("/api/collab/topics/:id/promote-rule", func(c *gin.Context) {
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
	r.GET("/api/health", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"ok": true, "service": "webuddy-companion"})
	})

	r.GET("/api/state", func(c *gin.Context) {
		cfg := svc.Config()
		sessions := svc.PTYs.List()
		protoOK, protoPath := IsProtocolInstalled()
		_, _, _, tmhOK := DetectTMH(cfg, "")
		c.JSON(http.StatusOK, gin.H{
			"config":            cfg.Redacted(),
			"tokenConfigured":   cfg.HasAPIToken(),
			"tools":             svc.Tools(),
			"worktrees":         svc.Worktrees.List(c.Request.Context(), sessions),
			"sessions":          sessions,
			"runner":            svc.Runner.Status(cfg.Runner),
			"protocolInstalled": protoOK,
			"protocolAppPath":   protoPath,
			"tmhAvailable":      tmhOK,
		})
	})

	r.GET("/api/remote", func(c *gin.Context) {
		projectID := strings.TrimSpace(c.Query("projectId"))
		snap := svc.Client.SyncSnapshot(c.Request.Context(), projectID)
		c.JSON(http.StatusOK, snap)
	})

	r.PUT("/api/config", func(c *gin.Context) {
		var body struct {
			GitKBRepoURL    *string           `json:"gitKbRepoUrl"`
			GitKBBranch     *string           `json:"gitKbBranch"`
			GitKBLocalPath  *string           `json:"gitKbLocalPath"`
			ServerURL       *string           `json:"serverUrl"`
			APIToken        *string           `json:"apiToken"`
			WorktreeRoot    *string           `json:"worktreeRoot"`
			DefaultTUI      *string           `json:"defaultTui"`
			DefaultDesktop  *string           `json:"defaultDesktop"`
			DefaultTerminal *string           `json:"defaultTerminal"`
			RepoPaths       map[string]string `json:"repoPaths"`
			TMHRoot         *string           `json:"tmhRoot"`
			Runner          *RunnerSettings   `json:"runner"`
		}
		if err := c.ShouldBindJSON(&body); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		next := svc.Config()
		if body.GitKBRepoURL != nil {
			next.GitKBRepoURL = strings.TrimSpace(*body.GitKBRepoURL)
		}
		if body.GitKBBranch != nil {
			next.GitKBBranch = strings.TrimSpace(*body.GitKBBranch)
		}
		if body.GitKBLocalPath != nil {
			next.GitKBLocalPath = strings.TrimSpace(*body.GitKBLocalPath)
		}
		if body.ServerURL != nil {
			next.ServerURL = strings.TrimSpace(*body.ServerURL)
		}
		if body.APIToken != nil && !strings.Contains(*body.APIToken, "...") && *body.APIToken != "********" {
			next.APIToken = strings.TrimSpace(*body.APIToken)
		}
		if body.WorktreeRoot != nil && strings.TrimSpace(*body.WorktreeRoot) != "" {
			next.WorktreeRoot = strings.TrimSpace(*body.WorktreeRoot)
		}
		if body.DefaultTUI != nil {
			next.DefaultTUI = strings.TrimSpace(*body.DefaultTUI)
		}
		if body.DefaultDesktop != nil {
			next.DefaultDesktop = strings.TrimSpace(*body.DefaultDesktop)
		}
		if body.DefaultTerminal != nil {
			next.DefaultTerminal = strings.TrimSpace(*body.DefaultTerminal)
		}
		if body.TMHRoot != nil {
			next.TMHRoot = strings.TrimSpace(*body.TMHRoot)
		}
		if body.RepoPaths != nil {
			next.RepoPaths = body.RepoPaths
		}
		if body.Runner != nil {
			if body.Runner.BootstrapToken != "" && !strings.Contains(body.Runner.BootstrapToken, "...") && body.Runner.BootstrapToken != "********" {
				next.Runner.BootstrapToken = body.Runner.BootstrapToken
			}
			if body.Runner.Concurrency > 0 {
				next.Runner.Concurrency = body.Runner.Concurrency
			}
			if body.Runner.Name != "" {
				next.Runner.Name = body.Runner.Name
			}
			next.Runner.Enabled = body.Runner.Enabled
		}
		if err := svc.UpdateConfig(next); err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
			return
		}
		c.JSON(http.StatusOK, gin.H{"ok": true, "config": svc.Config().Redacted()})
	})

	r.POST("/api/worktrees", func(c *gin.Context) {
		var body struct {
			ProjectID  string `json:"projectId"`
			TicketID   string `json:"ticketId"`
			Title      string `json:"title"`
			RepoPath   string `json:"repoPath"`
			CloneURL   string `json:"cloneUrl"`
			Branch     string `json:"branch"`
			BaseBranch string `json:"baseBranch"`
			Prompt     string `json:"prompt"`
		}
		if err := c.ShouldBindJSON(&body); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		entry, err := svc.Worktrees.EnsureWorktree(c.Request.Context(), EnsureWorktreeRequest{
			ProjectID:  body.ProjectID,
			TicketID:   body.TicketID,
			Title:      body.Title,
			RepoPath:   body.RepoPath,
			CloneURL:   body.CloneURL,
			Branch:     body.Branch,
			BaseBranch: body.BaseBranch,
			Prompt:     body.Prompt,
		})
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		c.JSON(http.StatusOK, gin.H{"ok": true, "worktree": entry})
	})

	r.DELETE("/api/worktrees/:id", func(c *gin.Context) {
		force := c.Query("force") == "1" || c.Query("force") == "true"
		if err := svc.Worktrees.Remove(c.Request.Context(), c.Param("id"), force); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		c.JSON(http.StatusOK, gin.H{"ok": true})
	})

	r.GET("/api/worktrees/:id/diff", func(c *gin.Context) {
		wt, ok := svc.Worktrees.Get(c.Param("id"))
		if !ok {
			c.JSON(http.StatusNotFound, gin.H{"error": "worktree not found"})
			return
		}
		diff, err := svc.Worktrees.DiffStat(c.Request.Context(), wt.Path, wt.BaseBranch)
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
			return
		}
		handoff := ""
		if wt.HandoffPath != "" {
			if raw, rErr := os.ReadFile(wt.HandoffPath); rErr == nil {
				handoff = string(raw)
			}
		}
		c.JSON(http.StatusOK, gin.H{"diff": diff, "handoff": handoff})
	})

	r.POST("/api/worktrees/:id/risk-check", func(c *gin.Context) {
		wt, ok := svc.Worktrees.Get(c.Param("id"))
		if !ok {
			c.JSON(http.StatusNotFound, gin.H{"error": "worktree not found"})
			return
		}
		res, err := RunRiskCheck(c.Request.Context(), svc.Config(), wt.Path, wt.BaseBranch)
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
			return
		}
		c.JSON(http.StatusOK, res)
	})

	r.POST("/api/risk-check", func(c *gin.Context) {
		var body struct {
			WorktreeID    string `json:"worktreeId"`
			WorkspacePath string `json:"workspacePath"`
		}
		if err := c.ShouldBindJSON(&body); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		dirPath, baseBranch := expandHome(body.WorkspacePath), ""
		if strings.TrimSpace(body.WorktreeID) != "" {
			wt, ok := svc.Worktrees.Get(body.WorktreeID)
			if !ok {
				c.JSON(http.StatusNotFound, gin.H{"error": "worktree not found"})
				return
			}
			dirPath, baseBranch = wt.Path, wt.BaseBranch
		}
		if st, err := os.Stat(dirPath); err != nil || !st.IsDir() {
			c.JSON(http.StatusBadRequest, gin.H{"error": "worktreeId or an existing workspacePath directory is required"})
			return
		}
		res, err := RunRiskCheck(c.Request.Context(), svc.Config(), dirPath, baseBranch)
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
			return
		}
		c.JSON(http.StatusOK, res)
	})

	r.POST("/api/eject", func(c *gin.Context) {
		var req EjectWakeRequest
		if err := c.ShouldBindJSON(&req); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		res, err := svc.EjectAndWake(c.Request.Context(), req)
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		c.JSON(http.StatusOK, res)
	})

	r.POST("/api/wake", func(c *gin.Context) {
		var body struct {
			WorktreeID string `json:"worktreeId"`
			Path       string `json:"path"`
			Tool       string `json:"tool"`
			Prompt     string `json:"prompt"`
			File       string `json:"file"`
			Line       int    `json:"line"`
			InTerminal bool   `json:"inTerminal"`
		}
		if err := c.ShouldBindJSON(&body); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		target := strings.TrimSpace(body.Path)
		if body.WorktreeID != "" {
			if wt, ok := svc.Worktrees.Get(body.WorktreeID); ok {
				target = wt.Path
			}
		}
		if target == "" {
			c.JSON(http.StatusBadRequest, gin.H{"error": "worktreeId or path is required"})
			return
		}
		if isTUIID(body.Tool) || body.InTerminal {
			tool := firstNonEmptyStr(body.Tool, PreferredDefaultTUI(svc.Config(), svc.Tools()))
			if err := WakeTUIInNativeTerminal(c.Request.Context(), tool, svc.Config().DefaultTerminal, target, body.Prompt); err != nil {
				c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
				return
			}
		} else {
			app := firstNonEmptyStr(body.Tool, PreferredDefaultDesktop(svc.Config(), svc.Tools()))
			if err := WakeDesktop(c.Request.Context(), app, target, body.File, body.Line); err != nil {
				c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
				return
			}
		}
		c.JSON(http.StatusOK, gin.H{"ok": true, "path": target, "tool": body.Tool})
	})

	r.POST("/api/deeplink", func(c *gin.Context) {
		var body struct {
			URL string `json:"url"`
		}
		if err := c.ShouldBindJSON(&body); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		res, err := DispatchDeepLink(c.Request.Context(), svc, body.URL, false)
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		c.JSON(http.StatusOK, res)
	})

	r.POST("/api/pty/sessions", func(c *gin.Context) {
		var body struct {
			WorktreeID string `json:"worktreeId"`
			Path       string `json:"path"`
			Tool       string `json:"tool"`
			Prompt     string `json:"prompt"`
			Cols       uint16 `json:"cols"`
			Rows       uint16 `json:"rows"`
		}
		if err := c.ShouldBindJSON(&body); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		wtPath := strings.TrimSpace(body.Path)
		if body.WorktreeID != "" {
			if wt, ok := svc.Worktrees.Get(body.WorktreeID); ok {
				wtPath = wt.Path
			}
		}
		if wtPath == "" {
			c.JSON(http.StatusBadRequest, gin.H{"error": "worktreeId or path is required"})
			return
		}
		tool := firstNonEmptyStr(body.Tool, PreferredDefaultTUI(svc.Config(), svc.Tools()))
		sess, err := svc.PTYs.Start(body.WorktreeID, wtPath, tool, body.Prompt, body.Cols, body.Rows)
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		c.JSON(http.StatusOK, gin.H{"ok": true, "session": sess})
	})

	r.DELETE("/api/pty/sessions/:id", func(c *gin.Context) {
		if err := svc.PTYs.Kill(c.Param("id")); err != nil {
			c.JSON(http.StatusNotFound, gin.H{"error": err.Error()})
			return
		}
		c.JSON(http.StatusOK, gin.H{"ok": true})
	})

	r.GET("/ws/pty/:id", func(c *gin.Context) {
		sess, ok := svc.PTYs.Get(c.Param("id"))
		if !ok {
			c.JSON(http.StatusNotFound, gin.H{"error": "pty session not found"})
			return
		}
		conn, err := upgrader.Upgrade(c.Writer, c.Request, nil)
		if err != nil {
			return
		}
		defer conn.Close()

		backlog, ch, unsub := sess.Subscribe()
		defer unsub()
		if len(backlog) > 0 {
			_ = conn.WriteJSON(map[string]any{"type": "data", "data": string(backlog)})
		}

		done := make(chan struct{})
		go func() {
			defer close(done)
			for chunk := range ch {
				if err := conn.WriteJSON(map[string]any{"type": "data", "data": string(chunk)}); err != nil {
					return
				}
			}
			_ = conn.WriteJSON(map[string]any{"type": "exit", "summary": sess.Summary()})
		}()

		for {
			var msg struct {
				Type string `json:"type"`
				Data string `json:"data"`
				Cols uint16 `json:"cols"`
				Rows uint16 `json:"rows"`
			}
			if err := conn.ReadJSON(&msg); err != nil {
				break
			}
			switch msg.Type {
			case "data":
				_ = sess.Write([]byte(msg.Data))
			case "resize":
				_ = sess.Resize(msg.Cols, msg.Rows)
			}
		}
		<-done
	})

	r.POST("/api/runner/start", func(c *gin.Context) {
		cfg := svc.Config()
		if err := svc.Runner.Start(cfg.Runner, cfg.ServerURL); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		c.JSON(http.StatusOK, gin.H{"ok": true, "runner": svc.Runner.Status(cfg.Runner)})
	})

	r.POST("/api/runner/stop", func(c *gin.Context) {
		svc.Runner.Stop()
		c.JSON(http.StatusOK, gin.H{"ok": true, "runner": svc.Runner.Status(svc.Config().Runner)})
	})

	r.POST("/api/kb/git/sync", func(c *gin.Context) {
		res, err := (GitKBStore{cfg: svc.Config()}).Sync(c.Request.Context())
		if err != nil {
			c.JSON(http.StatusBadGateway, gin.H{"error": redactSecrets(err.Error())})
			return
		}
		c.JSON(http.StatusOK, gin.H{"ok": true, "result": res})
	})
	r.POST("/api/kb/git/publish", func(c *gin.Context) {
		var req GitKBPublishRequest
		if err := c.ShouldBindJSON(&req); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		res, err := (GitKBStore{cfg: svc.Config()}).Publish(c.Request.Context(), req)
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": redactSecrets(err.Error())})
			return
		}
		c.JSON(http.StatusOK, gin.H{"ok": true, "result": res})
	})

	r.GET("/api/kb", func(c *gin.Context) {
		pid := strings.TrimSpace(c.Query("projectId"))
		q := strings.TrimSpace(c.Query("q"))
		ctx := c.Request.Context()

		var snippets []ContextSnippet
		var warnings []string
		if items, err := (GitKBStore{cfg: svc.Config()}).List(q); err == nil {
			snippets = append(snippets, items...)
		} else {
			warnings = append(warnings, "git_kb: "+redactSecrets(err.Error()))
		}

		if saved, err := LoadTasteStore(); err == nil {
			for _, a := range saved {
				if a.Status != "approved" && a.Status != "published" {
					continue
				}
				if q != "" && !strings.Contains(strings.ToLower(a.Title+" "+a.Rule), strings.ToLower(q)) {
					continue
				}
				snippets = append(snippets, ContextSnippet{
					ID:       a.ID,
					Source:   "taste",
					Category: a.Dimension,
					Title:    a.Title,
					Summary:  a.SourceTool,
					Content:  a.Rule,
					Tags:     []string{a.Dimension, a.SourceTool},
				})
			}
		}

		if shared, err := svc.Client.ListSharedKB(ctx, q, ""); err == nil {
			for _, it := range shared {
				snippets = append(snippets, ContextSnippet{
					ID:       it.ID,
					Source:   "shared_kb",
					Category: it.SourceType,
					Title:    it.Title,
					Summary:  it.Summary,
					Content:  firstNonEmptyStr(it.Content, it.Summary),
					Tags:     it.Tags,
				})
			}
		} else {
			warnings = append(warnings, "shared_kb: "+err.Error())
		}

		if pid != "" {
			if projKB, err := svc.Client.GetProjectKnowledge(ctx, pid, q); err == nil {
				for _, it := range projKB {
					snippets = append(snippets, ContextSnippet{
						ID:       it.ID,
						Source:   "project_kb",
						Category: firstNonEmptyStr(it.SourceType, "project"),
						Title:    it.Title,
						Summary:  it.Summary,
						Content:  firstNonEmptyStr(it.Content, it.Summary),
						Tags:     it.Tags,
					})
				}
			} else {
				warnings = append(warnings, "project_kb: "+err.Error())
			}
		}

		if rules, err := svc.Client.ListRules(ctx); err == nil {
			for _, rl := range rules {
				if !rl.Enabled {
					continue
				}
				if q != "" && !strings.Contains(strings.ToLower(rl.Name+" "+rl.Description+" "+rl.Content), strings.ToLower(q)) {
					continue
				}
				snippets = append(snippets, ContextSnippet{
					ID:       rl.ID,
					Source:   "rule",
					Category: firstNonEmptyStr(rl.Scope, "rule"),
					Title:    rl.Name,
					Summary:  rl.Description,
					Content:  firstNonEmptyStr(rl.Content, rl.Description),
				})
			}
		} else {
			warnings = append(warnings, "rules: "+err.Error())
		}

		if snippets == nil {
			snippets = []ContextSnippet{}
		}
		c.JSON(http.StatusOK, gin.H{"ok": true, "snippets": snippets, "warnings": warnings})
	})

	r.POST("/api/context/materialize", func(c *gin.Context) {
		var req MaterializeContextRequest
		if err := c.ShouldBindJSON(&req); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		res, err := MaterializeContext(c.Request.Context(), svc.Worktrees, svc.PTYs, req)
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		c.JSON(http.StatusOK, gin.H{"ok": true, "result": res})
	})

	r.GET("/api/distill/report", func(c *gin.Context) {
		summary := HarvestLocalSessions(nil)
		saved, _ := LoadTasteStore()
		var remoteKB []SharedKBItem
		if items, err := svc.Client.ListSharedKB(c.Request.Context(), "", ""); err == nil {
			remoteKB = items
		}
		rep := AnalyzeDistillation(summary, remoteKB, saved)
		c.JSON(http.StatusOK, gin.H{
			"ok":       true,
			"report":   rep,
			"sessions": summary.Sessions,
			"warnings": summary.Warnings,
		})
	})

	r.POST("/api/distill/atoms", func(c *gin.Context) {
		var atom TasteAtom
		if err := c.ShouldBindJSON(&atom); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		saved, err := UpsertTasteAtom(atom)
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
			return
		}
		c.JSON(http.StatusOK, gin.H{"ok": true, "atom": saved})
	})

	r.POST("/api/distill/publish", func(c *gin.Context) {
		var body struct {
			Atom      TasteAtom `json:"atom"`
			ProjectID string    `json:"projectId"`
		}
		if err := c.ShouldBindJSON(&body); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		if strings.TrimSpace(body.Atom.Rule) == "" {
			c.JSON(http.StatusBadRequest, gin.H{"error": "atom.rule is required"})
			return
		}
		resp, err := svc.Client.PublishSharedKB(c.Request.Context(), PublishSharedKBRequest{
			Title:           firstNonEmptyStr(body.Atom.Title, truncateRunes(body.Atom.Rule, 36)),
			Summary:         fmt.Sprintf("由 Webuddy Companion 从 %s 会话蒸馏 (%s)", firstNonEmptyStr(body.Atom.SourceTool, "local"), body.Atom.Dimension),
			Content:         body.Atom.Rule,
			SourceType:      "experience",
			SourceProjectID: body.ProjectID,
			Tags:            []string{"taste", body.Atom.Dimension, firstNonEmptyStr(body.Atom.SourceTool, "local")},
		})
		if err != nil {
			c.JSON(http.StatusBadGateway, gin.H{"error": "发布到远端 Webuddy 失败: " + err.Error()})
			return
		}
		body.Atom.Status = "published"
		if item, ok := resp["item"].(map[string]any); ok {
			body.Atom.SharedKBID = strField(item, "id")
		}
		saved, sErr := UpsertTasteAtom(body.Atom)
		if sErr != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": sErr.Error()})
			return
		}
		c.JSON(http.StatusOK, gin.H{"ok": true, "atom": saved, "remote": resp})
	})

	r.POST("/api/install-protocol", func(c *gin.Context) {
		var body struct {
			BinaryPath string `json:"binaryPath"`
			AppDir     string `json:"appDir"`
		}
		_ = c.ShouldBindJSON(&body)
		installedPath, err := InstallProtocolHandler(body.BinaryPath, body.AppDir)
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error(), "path": installedPath})
			return
		}
		c.JSON(http.StatusOK, gin.H{"ok": true, "path": installedPath})
	})

	return r
}

// Serve runs the local loopback Control Deck HTTP server until ctx is cancelled.
func Serve(ctx context.Context, svc *Service, addr string) error {
	if strings.TrimSpace(addr) == "" {
		addr = svc.Config().ListenAddr
	}
	if !isLoopbackListenAddr(addr) {
		return errors.New("companion server only permits binding to loopback addresses (127.0.0.1 / localhost)")
	}
	svc.StartBackgroundSync(ctx)
	srv := &http.Server{
		Addr:              addr,
		Handler:           NewServer(svc),
		ReadHeaderTimeout: 10 * time.Second,
	}
	go func() {
		<-ctx.Done()
		shutCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutCtx)
		svc.PTYs.CloseAll()
		svc.Runner.Stop()
	}()
	err := srv.ListenAndServe()
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

func loopbackOriginGuard() gin.HandlerFunc {
	return func(c *gin.Context) {
		origin := strings.TrimSpace(c.GetHeader("Origin"))
		if origin != "" {
			if !isAllowedLoopbackOrigin(origin) {
				c.AbortWithStatusJSON(http.StatusForbidden, gin.H{"error": "forbidden non-loopback origin"})
				return
			}
			c.Header("Access-Control-Allow-Origin", origin)
			c.Header("Vary", "Origin")
			c.Header("Access-Control-Allow-Methods", "GET, POST, PUT, PATCH, DELETE, OPTIONS")
			c.Header("Access-Control-Allow-Headers", "Content-Type, Authorization")
			if c.Request.Method == http.MethodOptions {
				c.AbortWithStatus(http.StatusNoContent)
				return
			}
		}
		c.Next()
	}
}

func isAllowedLoopbackOrigin(origin string) bool {
	if strings.TrimSpace(origin) == "" {
		return true
	}
	u, err := url.Parse(origin)
	if err != nil {
		return false
	}
	if strings.EqualFold(u.Scheme, "wails") || strings.EqualFold(u.Scheme, "t3code") || strings.EqualFold(u.Scheme, "t3code-dev") {
		return true
	}
	host := strings.ToLower(u.Hostname())
	return host == "127.0.0.1" || host == "localhost" || host == "::1" || host == "wails.localhost" || host == "wails"
}

func isLoopbackListenAddr(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	host = strings.TrimSpace(strings.ToLower(host))
	return host == "127.0.0.1" || host == "localhost" || host == "::1"
}

// Unused import guard for json if needed by callers.
var _ = json.Marshal

func writeDeliveryProxyError(c *gin.Context, err error) {
	var upstream *HTTPStatusError
	if errors.As(err, &upstream) && upstream.StatusCode >= 400 && upstream.StatusCode < 500 {
		if json.Valid(upstream.body) {
			c.Data(upstream.StatusCode, "application/json; charset=utf-8", upstream.body)
		} else {
			c.JSON(upstream.StatusCode, gin.H{"error": err.Error()})
		}
		return
	}
	c.JSON(http.StatusBadGateway, gin.H{"error": err.Error()})
}
