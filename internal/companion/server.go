package companion

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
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
		if uiDir := strings.TrimSpace(os.Getenv("WEBUDDY_COMPANION_UI_DIR")); uiDir != "" {
			idx := filepath.Join(uiDir, "index.html")
			if raw, err := os.ReadFile(idx); err == nil {
				c.Data(http.StatusOK, "text/html; charset=utf-8", raw)
				return
			}
		}
		c.Data(http.StatusOK, "text/html; charset=utf-8", controlDeckHTML)
	})
	r.GET("/control-deck", func(c *gin.Context) {
		c.Data(http.StatusOK, "text/html; charset=utf-8", controlDeckHTML)
	})
	if uiDir := strings.TrimSpace(os.Getenv("WEBUDDY_COMPANION_UI_DIR")); uiDir != "" {
		assetsDir := filepath.Join(uiDir, "assets")
		if fi, err := os.Stat(assetsDir); err == nil && fi.IsDir() {
			r.Static("/assets", assetsDir)
		}
		r.NoRoute(func(c *gin.Context) {
			if strings.HasPrefix(c.Request.URL.Path, "/api/") || strings.HasPrefix(c.Request.URL.Path, "/ws/") {
				c.JSON(http.StatusNotFound, gin.H{"error": "not found"})
				return
			}
			clean := filepath.Clean("/" + c.Request.URL.Path)
			candidate := filepath.Join(uiDir, strings.TrimPrefix(clean, "/"))
			if fi, err := os.Stat(candidate); err == nil && !fi.IsDir() {
				c.File(candidate)
				return
			}
			c.JSON(http.StatusNotFound, gin.H{"error": "not found"})
		})
	}

	r.GET("/vendor/xterm.js", func(c *gin.Context) {
		c.Data(http.StatusOK, "application/javascript; charset=utf-8", xtermJS)
	})

	r.GET("/vendor/xterm.css", func(c *gin.Context) {
		c.Data(http.StatusOK, "text/css; charset=utf-8", xtermCSS)
	})

	r.GET("/api/cloud-hub/status", func(c *gin.Context) {
		devID, devName := svc.DeviceIdentity()
		cfg := svc.Config()
		out := gin.H{
			"ok":         true,
			"deviceId":   devID,
			"deviceName": devName,
			"serverUrl":  cfg.ServerURL,
			"connected":  false,
		}
		if client := svc.API(); client != nil && svc.canContactCollabServer() {
			if ov, err := client.FetchHubOverview(c.Request.Context()); err == nil {
				out["connected"] = true
				out["overview"] = ov
			} else {
				out["error"] = err.Error()
			}
			if rk, err := client.FetchHubRuntimeKeys(c.Request.Context(), devID); err == nil {
				// Return strictly masked summaries to local browser/UI callers.
				maskList := func(raw any) []gin.H {
					arr, ok := raw.([]any)
					if !ok {
						return []gin.H{}
					}
					res := make([]gin.H, 0, len(arr))
					for _, item := range arr {
						if m, ok := item.(map[string]any); ok {
							res = append(res, gin.H{
								"keyId":           m["keyId"],
								"label":           m["label"],
								"provider":        m["provider"],
								"envVarName":      m["envVarName"],
								"maskedPreview":   m["maskedPreview"],
								"ownerName":       m["ownerName"],
								"allowedModels":   m["allowedModels"],
								"dailyTokenLimit": m["dailyTokenLimit"],
								"usedTokensToday": m["usedTokensToday"],
								"borrowMode":      m["borrowMode"],
							})
						}
					}
					return res
				}
				out["personalKeys"] = maskList(rk["personalKeys"])
				out["sharedKeys"] = maskList(rk["sharedKeys"])
			}
		}
		c.JSON(http.StatusOK, out)
	})
	r.POST("/api/cloud-hub/usage", func(c *gin.Context) {
		var body struct {
			Events []map[string]any `json:"events"`
		}
		if err := c.ShouldBindJSON(&body); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		devID, devName := svc.DeviceIdentity()
		res, err := svc.API().ReportHubTokenUsage(c.Request.Context(), devID, devName, body.Events)
		if err != nil {
			writeProxyError(c, err)
			return
		}
		c.JSON(http.StatusOK, res)
	})
	r.GET("/api/sync/status", func(c *gin.Context) {
		force := c.Query("force") == "1" || c.Query("force") == "true"
		c.JSON(http.StatusOK, gin.H{"ok": true, "sync": svc.SyncStatus(c.Request.Context(), force)})
	})
	r.GET("/api/workspace-sessions", func(c *gin.Context) {
		scope := c.DefaultQuery("scope", "mine")
		projectID := c.Query("projectId")
		items, err := svc.API().ListWorkspaceSessions(c.Request.Context(), scope, projectID)
		if err != nil {
			writeProxyError(c, err)
			return
		}
		c.JSON(http.StatusOK, gin.H{
			"ok":              true,
			"items":           items,
			"currentDeviceId": svc.Config().DeviceID,
		})
	})
	r.POST("/api/workspace-sessions/push", func(c *gin.Context) {
		var req PushWorkspaceSessionsRequest
		_ = c.ShouldBindJSON(&req)
		items, notified, err := svc.PushWorkspaceSessions(c.Request.Context(), req)
		if err != nil {
			writeProxyError(c, err)
			return
		}
		c.JSON(http.StatusOK, gin.H{"ok": true, "items": items, "notified": notified})
	})
	r.POST("/api/workspace-sessions/resume", func(c *gin.Context) {
		var req ResumeWorkspaceSessionRequest
		if err := c.ShouldBindJSON(&req); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		res, err := svc.ResumeWorkspaceSession(c.Request.Context(), req)
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		c.JSON(http.StatusOK, gin.H{"ok": true, "result": res})
	})
	r.POST("/api/workspace-sessions/:id/notify", func(c *gin.Context) {
		var body struct {
			ProjectID string `json:"projectId"`
			Note      string `json:"note"`
		}
		_ = c.ShouldBindJSON(&body)
		queued, err := svc.API().NotifyWorkspaceSession(c.Request.Context(), c.Param("id"), body.ProjectID, body.Note)
		if err != nil {
			writeProxyError(c, err)
			return
		}
		c.JSON(http.StatusOK, gin.H{"ok": true, "queued": queued})
	})
	svc.registerWorkItemProxyRoutes(r)
	svc.registerFoolproofCollabRoutes(r)
	svc.registerGitHubSyncRoutes(r)
	r.GET("/api/health", func(c *gin.Context) {
		devID, devName := svc.DeviceIdentity()
		pending := 0
		if svc.Outbox != nil {
			pending = svc.Outbox.PendingCount("")
		}
		activeLoops, waitingLoops, needsPoll := 0, 0, false
		var recentFinished []RecentFinishedLoop
		if svc.Loops != nil {
			activeLoops = svc.Loops.ActiveCount()
			waitingLoops = svc.Loops.WaitingHumanCount()
			needsPoll = svc.Loops.NeedsSyncPoll()
			recentFinished = svc.Loops.RecentFinished(2 * time.Minute)
		}
		if recentFinished == nil {
			recentFinished = []RecentFinishedLoop{}
		}
		resp := gin.H{
			"ok":                  true,
			"service":             "webuddy-companion",
			"version":             BuildVersion,
			"commit":              BuildCommit,
			"deviceId":            devID,
			"deviceName":          devName,
			"activeLoops":         activeLoops,
			"waitingLoops":        waitingLoops,
			"needsSyncPoll":       needsPoll,
			"pendingSyncCount":    pending,
			"recentFinishedLoops": recentFinished,
		}
		if svc.Updater != nil {
			resp["update"] = svc.Updater.Status()
		}
		c.JSON(http.StatusOK, resp)
	})
	r.POST("/api/system/check-update", func(c *gin.Context) {
		if svc.Updater == nil {
			c.JSON(http.StatusOK, gin.H{"ok": true, "update": UpdateStatus{State: "disabled"}})
			return
		}
		st, err := svc.Updater.CheckAndApply(c.Request.Context())
		if err != nil {
			c.JSON(http.StatusOK, gin.H{"ok": false, "error": err.Error(), "update": st})
			return
		}
		c.JSON(http.StatusOK, gin.H{"ok": true, "update": st})
	})

	r.GET("/api/tools", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"ok": true, "tools": svc.Tools()})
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
		snap := svc.API().SyncSnapshot(c.Request.Context(), projectID)
		c.JSON(http.StatusOK, snap)
	})

	r.GET("/api/onboarding/status", func(c *gin.Context) {
		c.Header("Cache-Control", "no-store")
		c.JSON(http.StatusOK, GetOnboardingStatus(c.Request.Context(), svc))
	})

	r.POST("/api/onboarding/join", func(c *gin.Context) {
		c.Header("Cache-Control", "no-store")
		var req OnboardingJoinRequest
		if err := c.ShouldBindJSON(&req); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"ok": false, "code": "invalid_request", "error": err.Error()})
			return
		}
		res, err := JoinWithInviteCode(c.Request.Context(), svc, req)
		if err != nil {
			var oe *OnboardingError
			if errors.As(err, &oe) {
				status := oe.Status
				if status == 0 {
					status = http.StatusBadRequest
				}
				c.JSON(status, gin.H{"ok": false, "code": oe.Code, "error": oe.Msg})
				return
			}
			c.JSON(http.StatusBadRequest, gin.H{"ok": false, "code": "join_failed", "error": err.Error()})
			return
		}
		c.JSON(http.StatusOK, res)
	})

	r.POST("/api/onboarding/disconnect", func(c *gin.Context) {
		c.Header("Cache-Control", "no-store")
		next := svc.Config()
		next.APIToken = ""
		if err := svc.UpdateConfig(next); err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"ok": false, "code": "disconnect_failed", "error": err.Error()})
			return
		}
		c.JSON(http.StatusOK, gin.H{"ok": true, "tokenConfigured": false})
	})

	r.POST("/api/onboarding/verify-topic", func(c *gin.Context) {
		c.Header("Cache-Control", "no-store")
		var req struct {
			TopicID   string `json:"topicId"`
			ProjectID string `json:"projectId"`
			ServerURL string `json:"serverUrl"`
		}
		if err := c.ShouldBindJSON(&req); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"ok": false, "code": "invalid_request", "error": err.Error()})
			return
		}
		res, err := VerifyReadOnlyTopicAccess(c.Request.Context(), svc, req.TopicID, req.ProjectID, req.ServerURL)
		if err != nil {
			var oe *OnboardingError
			if errors.As(err, &oe) {
				status := oe.Status
				if status == 0 {
					status = http.StatusBadRequest
				}
				c.JSON(status, gin.H{"ok": false, "code": oe.Code, "error": oe.Msg})
				return
			}
			c.JSON(http.StatusBadRequest, gin.H{"ok": false, "code": "verify_failed", "error": err.Error()})
			return
		}
		c.JSON(http.StatusOK, res)
	})

	r.PUT("/api/config", func(c *gin.Context) {
		var body struct {
			GitKBRepoURL    *string           `json:"gitKbRepoUrl"`
			GitKBBranch     *string           `json:"gitKbBranch"`
			GitKBLocalPath  *string           `json:"gitKbLocalPath"`
			ServerURL       *string           `json:"serverUrl"`
			APIToken        *string           `json:"apiToken"`
			VerifyAuth      *bool             `json:"verifyAuth"`
			RequireAuth     *bool             `json:"requireAuth"`
			WorktreeRoot    *string           `json:"worktreeRoot"`
			DefaultTUI      *string           `json:"defaultTui"`
			DefaultDesktop  *string           `json:"defaultDesktop"`
			DefaultTerminal *string           `json:"defaultTerminal"`
			RepoPaths       map[string]string `json:"repoPaths"`
			TMHRoot         *string           `json:"tmhRoot"`
			Runner          *struct {
				RunnerSettings
				Concurrency *int `json:"concurrency"`
			} `json:"runner"`
		}
		if err := c.ShouldBindJSON(&body); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		prev := svc.Config()
		next := prev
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

		tokenProvided := false
		if body.APIToken != nil {
			trimmedTok := strings.TrimSpace(*body.APIToken)
			if trimmedTok == "" {
				// P0-1 guard:
				// - Unconfigured client submitting a blank token MUST be rejected.
				// - Already connected client submitting blank MUST preserve existing valid session.
				if !prev.HasAPIToken() {
					c.JSON(http.StatusBadRequest, gin.H{
						"ok":    false,
						"code":  "credential_required",
						"error": "尚未连接团队，请输入短期邀请码或有效凭证后再连接",
					})
					return
				}
			} else if !strings.Contains(trimmedTok, "...") && trimmedTok != "********" {
				next.APIToken = trimmedTok
				tokenProvided = true
			}
		}
		if (body.RequireAuth != nil && *body.RequireAuth) && !next.HasAPIToken() {
			c.JSON(http.StatusBadRequest, gin.H{
				"ok":    false,
				"code":  "credential_required",
				"error": "尚未连接团队，请输入短期邀请码或有效凭证后再连接",
			})
			return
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
			if body.Runner.Concurrency != nil {
				next.Runner.Concurrency = *body.Runner.Concurrency
			}
			if body.Runner.Name != "" {
				next.Runner.Name = body.Runner.Name
			}
			next.Runner.Enabled = body.Runner.Enabled
		}

		// Validate serverUrl & gitUrl before verifying auth against remote.
		if err := validateConfig(next); err != nil && !(errors.Is(err, errGitURL) && next.GitKBRepoURL == prev.GitKBRepoURL) {
			status := http.StatusInternalServerError
			if errors.Is(err, errServerURL) || errors.Is(err, errGitURL) {
				status = http.StatusBadRequest
			}
			c.JSON(status, gin.H{"ok": false, "code": "invalid_config", "error": err.Error()})
			return
		}

		var verification *OnboardingSessionVerification
		shouldVerify := (body.VerifyAuth != nil && *body.VerifyAuth) || (tokenProvided && (body.VerifyAuth == nil || *body.VerifyAuth))
		if shouldVerify {
			ver, vErr := VerifySessionAgainstServer(c.Request.Context(), next.ServerURL, next.APIToken)
			if vErr != nil {
				var oe *OnboardingError
				if errors.As(vErr, &oe) {
					status := oe.Status
					if status == 0 {
						status = http.StatusUnauthorized
					}
					c.JSON(status, gin.H{"ok": false, "code": oe.Code, "error": oe.Msg})
					return
				}
				c.JSON(http.StatusUnauthorized, gin.H{"ok": false, "code": "auth_verify_failed", "error": vErr.Error()})
				return
			}
			verification = ver
		}

		if err := svc.UpdateConfig(next); err != nil {
			status := http.StatusInternalServerError
			if errors.Is(err, errServerURL) || errors.Is(err, errGitURL) {
				status = http.StatusBadRequest
			}
			c.JSON(status, gin.H{"error": err.Error()})
			return
		}
		resp := gin.H{
			"ok":              true,
			"config":          svc.Config().Redacted(),
			"tokenConfigured": svc.Config().HasAPIToken(),
		}
		if verification != nil {
			resp["verified"] = true
			resp["user"] = verification.User
			resp["team"] = verification.Team
			resp["projects"] = verification.Projects
		}
		c.JSON(http.StatusOK, resp)
	})

	r.POST("/api/worktrees", func(c *gin.Context) {
		var body struct {
			ProjectID  string `json:"projectId"`
			LocalOnly  bool   `json:"localOnly"`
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
		projectID := strings.TrimSpace(body.ProjectID)
		if projectID == "" && !body.LocalOnly && strings.TrimSpace(body.RepoPath) != "" {
			projectID = svc.InferAuthorizedProjectForRepoPath(c.Request.Context(), body.RepoPath)
		}
		effectiveLocalOnly := body.LocalOnly || (projectID == "" && strings.TrimSpace(body.TicketID) == "")
		entry, err := svc.Worktrees.EnsureWorktree(c.Request.Context(), EnsureWorktreeRequest{
			ProjectID:  projectID,
			LocalOnly:  effectiveLocalOnly,
			TicketID:   body.TicketID,
			Title:      body.Title,
			RepoPath:   body.RepoPath,
			CloneURL:   body.CloneURL,
			Branch:     body.Branch,
			BaseBranch: body.BaseBranch,
			Prompt:     body.Prompt,
		})
		if err != nil {
			var idErr *ErrWorktreeIdentity
			if errors.As(err, &idErr) {
				c.JSON(http.StatusConflict, gin.H{"ok": false, "code": idErr.Code, "error": idErr.Message})
				return
			}
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		c.JSON(http.StatusOK, gin.H{"ok": true, "worktree": entry})
	})

	r.DELETE("/api/worktrees/:id", func(c *gin.Context) {
		force := c.Query("force") == "1"
		keepFiles := c.Query("keepFiles") == "1" || c.Query("keepFiles") == "true"
		if err := svc.Worktrees.Remove(c.Request.Context(), c.Param("id"), force, keepFiles); err != nil {
			var dirty *ErrWorktreeDirty
			if errors.As(err, &dirty) {
				c.JSON(http.StatusConflict, gin.H{"ok": false, "error": dirty.Error(), "code": "worktree_dirty", "dirtyFiles": dirty.DirtyFiles})
				return
			}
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
			if err := VerifyHandoffFile(wt.HandoffPath, wt, wt.ProjectID, ""); err != nil {
				handoff = "[已拦截不匹配的交接文件] " + err.Error()
			} else if raw, rErr := os.ReadFile(wt.HandoffPath); rErr == nil {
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
			c.JSON(http.StatusBadRequest, gin.H{"ok": false, "code": "invalid_request", "error": err.Error()})
			return
		}
		res, err := DispatchDeepLink(c.Request.Context(), svc, body.URL, false)
		if err != nil {
			var oe *OnboardingError
			if errors.As(err, &oe) {
				status := oe.Status
				if status == 0 {
					status = http.StatusBadRequest
				}
				c.JSON(status, gin.H{"ok": false, "code": oe.Code, "error": oe.Msg})
				return
			}
			c.JSON(http.StatusBadRequest, gin.H{"ok": false, "code": "deeplink_failed", "error": err.Error()})
			return
		}
		c.JSON(http.StatusOK, res)
	})

	launchTUI := func(c *gin.Context) {
		var body struct {
			TopicID      string   `json:"topicId"`
			WorktreeID   string   `json:"worktreeId"`
			Path         string   `json:"path"`
			Tool         string   `json:"tool"`
			Prompt       string   `json:"prompt"`
			SyncDrop     *bool    `json:"syncDrop"`
			ApproveForMe bool     `json:"approveForMe"`
			Images       []string `json:"images"`
			Cols         uint16   `json:"cols"`
			Rows         uint16   `json:"rows"`
		}
		if err := c.ShouldBindJSON(&body); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		body.TopicID = strings.TrimSpace(body.TopicID)
		wtPath := strings.TrimSpace(body.Path)
		wtProjectID := ""
		var activeWT *WorktreeEntry
		if body.WorktreeID != "" && svc.Worktrees != nil {
			if wt, ok := svc.Worktrees.Get(body.WorktreeID); ok {
				if err := svc.Worktrees.VerifyIdentity(c.Request.Context(), wt); err != nil {
					code := "worktree_identity_mismatch"
					var idErr *ErrWorktreeIdentity
					if errors.As(err, &idErr) && idErr.Code != "" {
						code = idErr.Code
					}
					c.JSON(http.StatusConflict, gin.H{"ok": false, "code": code, "error": err.Error()})
					return
				}
				activeWT = wt
				wtPath = wt.Path
				wtProjectID = strings.TrimSpace(wt.ProjectID)
			}
		}
		if wtPath == "" && body.TopicID != "" {
			if resolved, err := svc.resolveLoop(c.Request.Context(), body.TopicID, loopRequest{WorktreeID: body.WorktreeID}); err == nil && resolved.WorkspacePath != "" {
				wtPath = resolved.WorkspacePath
				if body.WorktreeID == "" {
					body.WorktreeID = resolved.WorktreeID
				}
			}
		}
		if wtPath == "" {
			c.JSON(http.StatusBadRequest, gin.H{"error": "worktreeId or path is required"})
			return
		}
		if wtProjectID == "" && svc.Worktrees != nil {
			cleanTarget := filepath.Clean(wtPath)
			for _, wt := range svc.Worktrees.List(c.Request.Context(), nil) {
				if filepath.Clean(wt.Path) == cleanTarget && strings.TrimSpace(wt.ProjectID) != "" {
					wtProjectID = strings.TrimSpace(wt.ProjectID)
					break
				}
			}
		}
		tool := firstNonEmptyStr(body.Tool, PreferredDefaultTUI(svc.Config(), svc.Tools()))
		shouldDrop := body.TopicID != "" && (body.SyncDrop == nil || *body.SyncDrop)
		if shouldDrop {
			if dropOut, err := svc.DropCollabTopic(c.Request.Context(), CollabDropRequest{
				TopicID:       body.TopicID,
				WorkspacePath: wtPath,
				SyncDoc:       true,
				SyncSources:   true,
			}); err == nil && strings.TrimSpace(body.Prompt) == "" && strings.TrimSpace(dropOut.PromptText) != "" {
				body.Prompt = dropOut.PromptText
			}
		}
		var contextStale *ContextStaleStatus
		var contextWarning string
		contextSkipped := false
		if strings.TrimSpace(body.Prompt) == "" && tool != "shell" {
			// Zero-touch auto-apply only for fresh worktrees or already auto-managed context files
			// so legacy manually materialized context.md keeps its strict stale-gate behavior.
			if wtProjectID != "" {
				ctxDir := filepath.Join(wtPath, contextDirName)
				_, ctxStatErr := os.Stat(filepath.Join(ctxDir, contextFileName))
				prevMeta, metaOK := readContextMetaWithFound(ctxDir)
				if os.IsNotExist(ctxStatErr) || (metaOK && prevMeta.AutoManaged) {
					if autoSt, aErr := AutoApplyEffectiveKnowledge(c.Request.Context(), svc, wtPath, wtProjectID); aErr != nil {
						contextWarning = "自动同步项目规范失败：" + aErr.Error()
					} else if autoSt != nil && (autoSt.Status == "warning" || autoSt.NeedsDiffConfirm) && autoSt.MandatoryWarning != "" {
						contextWarning = autoSt.MandatoryWarning
					}
				}
			}
			for _, name := range []string{".webuddy/checkpoint-handoff.md", ".webuddy/drop-active.md", ".webuddy/collab-drop.md", ".webuddy/task.md", ".webuddy/context.md", ".webuddy-handoff.md"} {
				full := filepath.Join(wtPath, name)
				if info, err := os.Lstat(full); err == nil && info.Mode().IsRegular() {
					if name == ".webuddy/checkpoint-handoff.md" {
						// Still verify context.md health so stale/unreachable mandatory rules are surfaced honestly.
						if _, cErr := os.Stat(filepath.Join(wtPath, ".webuddy", "context.md")); cErr == nil {
							if st, warn := EvaluateWorktreeContextForLaunch(c.Request.Context(), svc, wtPath, wtProjectID); st != nil {
								contextStale = st
								if !st.SafeToAutoReference {
									contextWarning = warn
									contextSkipped = true
								}
							}
						}
					} else if name == ".webuddy/context.md" {
						st, warn := EvaluateWorktreeContextForLaunch(c.Request.Context(), svc, wtPath, wtProjectID)
						if st != nil {
							contextStale = st
							if !st.SafeToAutoReference {
								contextWarning = warn
								contextSkipped = true
								continue
							}
						}
					} else {
						if hErr := VerifyHandoffFile(full, activeWT, wtProjectID, body.TopicID); hErr != nil {
							c.JSON(http.StatusConflict, gin.H{
								"ok":             false,
								"code":           "handoff_identity_mismatch",
								"error":          hErr.Error(),
								"contextStale":   contextStale,
								"contextSkipped": contextSkipped,
								"contextWarning": contextWarning,
							})
							return
						}
					}
					body.Prompt = "请先阅读工作区 " + name + "，按交接内容继续执行当前任务并验证结果。"
					break
				}
			}
		}
		opts := TUICommandOptions{ApproveForMe: body.ApproveForMe, Images: body.Images}
		if strings.EqualFold(tool, "codex") && len(opts.Images) == 0 {
			opts.Images = discoverCollabImages(wtPath)
		}
		sess, err := svc.PTYs.StartForTopic(body.TopicID, body.WorktreeID, wtPath, tool, body.Prompt, body.Cols, body.Rows, opts)
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		resp := gin.H{"ok": true, "session": sess}
		if contextStale != nil {
			resp["contextStale"] = contextStale
		}
		if contextSkipped {
			resp["contextSkipped"] = true
			resp["contextWarning"] = contextWarning
		}
		c.JSON(http.StatusOK, resp)
	}
	r.GET("/api/pty/sessions", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"ok": true, "sessions": svc.PTYs.ListByTopic(c.Query("topicId"))})
	})
	r.POST("/api/pty/sessions", launchTUI)
	r.POST("/api/sessions", launchTUI)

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
		store := GitKBStore{cfg: svc.Config()}
		_ = store.ensureLocalGitKBInitialized(c.Request.Context())
		res, err := store.Sync(c.Request.Context())
		if err != nil {
			c.JSON(http.StatusBadGateway, gin.H{"error": redactSecrets(err.Error())})
			return
		}
		svc.syncCloudHubKnowledgeIntoLocal(c.Request.Context(), res)
		c.JSON(http.StatusOK, gin.H{"ok": true, "result": res})
	})
	r.POST("/api/kb/git/publish", func(c *gin.Context) {
		var req GitKBPublishRequest
		if err := c.ShouldBindJSON(&req); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		store := GitKBStore{cfg: svc.Config()}
		_ = store.ensureLocalGitKBInitialized(c.Request.Context())
		localReq := req
		if strings.TrimSpace(store.cfg.GitKBRepoURL) == "" {
			localReq.Push = false
		}
		res, err := store.Publish(c.Request.Context(), localReq)
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": redactSecrets(err.Error())})
			return
		}
		if svc.API() != nil && svc.canContactCollabServer() {
			if _, hubErr := svc.API().PublishHubKnowledgeRule(c.Request.Context(), req); hubErr == nil {
				res.Pushed = true
			}
		}
		c.JSON(http.StatusOK, gin.H{"ok": true, "result": res})
	})

	r.GET("/api/kb", func(c *gin.Context) {
		pid := strings.TrimSpace(c.Query("projectId"))
		q := strings.TrimSpace(c.Query("q"))
		wtID := strings.TrimSpace(c.Query("worktreeId"))
		ctx := c.Request.Context()

		var targetWT *WorktreeEntry
		localOnly := false
		if wtID != "" && svc.Worktrees != nil {
			if wt, ok := svc.Worktrees.Get(wtID); ok {
				targetWT = wt
				localOnly = wt.LocalOnly
			}
		}

		snippets, warnings := svc.aggregateKBWithScope(ctx, pid, q, localOnly)
		for i := range snippets {
			snippets[i].ContentSHA256 = snippetContentDigest(snippets[i])
		}
		resp := gin.H{"ok": true, "snippets": snippets, "warnings": warnings}
		if q == "" && targetWT != nil {
			resp["contextStale"] = checkWorktreeContextStale(targetWT.Path, pid != "" && !localOnly, snippets, warnings)
		}
		c.JSON(http.StatusOK, resp)
	})

	r.POST("/api/context/materialize", func(c *gin.Context) {
		var req struct {
			MaterializeContextRequest
			SessionID string `json:"sessionId"`
		}
		if err := c.ShouldBindJSON(&req); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error(), "fileModified": false})
			return
		}
		if req.SessionID != "" {
			if req.InjectSessionID != "" && req.InjectSessionID != req.SessionID {
				c.JSON(http.StatusBadRequest, gin.H{"error": "conflicting session IDs", "fileModified": false})
				return
			}
			req.InjectSessionID = req.SessionID
		}

		if _, _, _, _, err := resolveContextTarget(svc.Worktrees, svc.PTYs, req.MaterializeContextRequest); errors.Is(err, ErrSessionWorktreeMismatch) {
			c.JSON(http.StatusConflict, gin.H{"ok": false, "error": err.Error(), "code": "session_worktree_mismatch", "fileModified": false})
			return
		}
		if req.WorktreeID != "" && svc.Worktrees != nil {
			if wt, ok := svc.Worktrees.Get(req.WorktreeID); ok {
				if err := svc.Worktrees.VerifyIdentity(c.Request.Context(), wt); err != nil {
					code := "worktree_identity_mismatch"
					var idErr *ErrWorktreeIdentity
					if errors.As(err, &idErr) && idErr.Code != "" {
						code = idErr.Code
					}
					c.JSON(http.StatusConflict, gin.H{"ok": false, "code": code, "error": err.Error(), "fileModified": false})
					return
				}
			}
		}
		if !req.Clear {
			for _, sn := range req.Snippets {
				if !sn.IsExecutable() {
					c.JSON(http.StatusConflict, gin.H{
						"ok":           false,
						"code":         "context_selection_not_executable",
						"error":        "所选规则尚未批准或不在当前项目可执行范围，已阻止写入 .webuddy/context.md。",
						"fileModified": false,
					})
					return
				}
			}
		}

		if req.VerifyCatalog && !req.Clear {
			_, wtProjectID, wtLocalOnly, _, err := resolveContextTarget(svc.Worktrees, svc.PTYs, req.MaterializeContextRequest)
			if errors.Is(err, ErrSessionWorktreeMismatch) {
				c.JSON(http.StatusConflict, gin.H{"ok": false, "error": err.Error(), "code": "session_worktree_mismatch", "fileModified": false})
				return
			}
			if err != nil {
				c.JSON(http.StatusBadRequest, gin.H{"ok": false, "error": err.Error(), "fileModified": false})
				return
			}
			reqPID := strings.TrimSpace(req.ProjectID)
			if err := validateContextTargetProjectScope(reqPID, wtProjectID, wtLocalOnly, req.Clear, req.Snippets); errors.Is(err, ErrWorktreeProjectMismatch) {
				c.JSON(http.StatusConflict, gin.H{"ok": false, "error": ErrWorktreeProjectMismatch.Error(), "code": "worktree_project_mismatch", "fileModified": false})
				return
			}

			desiredKeys := make([]string, 0, max(len(req.SelectedKeys), len(req.Snippets)))
			titleByKey := make(map[string]string, len(req.Snippets))
			seen := make(map[string]bool)
			for _, sn := range req.Snippets {
				if k := KBSnippetKey(sn.Source, sn.ID); k != "" && sn.Title != "" {
					titleByKey[k] = sn.Title
				}
			}
			if len(req.SelectedKeys) > 0 {
				for _, raw := range req.SelectedKeys {
					k := strings.TrimSpace(raw)
					if k == "" || seen[k] {
						continue
					}
					seen[k] = true
					desiredKeys = append(desiredKeys, k)
				}
			} else {
				for _, sn := range req.Snippets {
					if k := KBSnippetKey(sn.Source, sn.ID); k != "" && !seen[k] {
						seen[k] = true
						desiredKeys = append(desiredKeys, k)
					}
				}
			}

			if len(desiredKeys) > 0 {
				pid := firstNonEmptyStr(reqPID, wtProjectID)
				needsRemote := false
				for _, k := range desiredKeys {
					src, _, ok := strings.Cut(k, ":")
					if !ok || (src != "taste" && src != "git_kb") {
						needsRemote = true
						break
					}
				}
				var catalog []ContextSnippet
				var warnings []string
				if wtLocalOnly {
					for _, k := range desiredKeys {
						src, _, ok := strings.Cut(k, ":")
						if !ok || src != "taste" {
							c.JSON(http.StatusConflict, gin.H{"ok": false, "error": ErrWorktreeProjectMismatch.Error(), "code": "worktree_project_mismatch", "fileModified": false})
							return
						}
					}
					catalog, warnings = svc.aggregateKBWithScope(c.Request.Context(), "", "", true)
				} else if needsRemote {
					catalog, warnings = svc.aggregateKB(c.Request.Context(), pid, "")
				} else {
					catalog, warnings = svc.localKBSnippetsForProject(pid, "", false)
				}
				catalogByKey := make(map[string]ContextSnippet, len(catalog))
				nonExecutableByKey := make(map[string]ContextSnippet)
				for _, sn := range catalog {
					if k := KBSnippetKey(sn.Source, sn.ID); k != "" {
						if !sn.IsExecutable() {
							nonExecutableByKey[k] = sn
							continue
						}
						catalogByKey[k] = sn
					}
				}
				failedSources := make(map[string]string)
				for _, w := range warnings {
					switch {
					case strings.HasPrefix(w, "shared_kb:"):
						failedSources["shared_kb"] = w
					case strings.HasPrefix(w, "project_kb:"):
						failedSources["project_kb"] = w
					case strings.HasPrefix(w, "rules:"):
						failedSources["rule"] = w
					case strings.HasPrefix(w, "git_kb:"):
						failedSources["git_kb"] = w
					}
				}

				resolvedSnippets := make([]ContextSnippet, 0, len(desiredKeys))
				submittedByKey := make(map[string]ContextSnippet, len(req.Snippets))
				for _, sn := range req.Snippets {
					if k := KBSnippetKey(sn.Source, sn.ID); k != "" {
						submittedByKey[k] = sn
					}
				}
				expectedByKey := make(map[string]ExpectedSnippetRef, len(req.ExpectedSnippets))
				for _, ref := range req.ExpectedSnippets {
					if k := strings.TrimSpace(ref.Key); k != "" {
						expectedByKey[k] = ref
					}
				}
				type changedKBItem struct {
					Key             string `json:"key"`
					Title           string `json:"title"`
					PreviousVersion int    `json:"previousVersion,omitempty"`
					CurrentVersion  int    `json:"currentVersion,omitempty"`
					PreviousSHA256  string `json:"previousSha256,omitempty"`
					CurrentSHA256   string `json:"currentSha256,omitempty"`
				}
				changedKeys := make([]string, 0)
				changedItems := make([]changedKBItem, 0)
				missingKeys := make([]string, 0)
				confirmedMissingKeys := make([]string, 0)
				transientUnavailableKeys := make([]string, 0)
				missingTitles := make([]string, 0)
				relevantWarnings := make([]string, 0)
				seenWarn := make(map[string]bool)
				for _, k := range desiredKeys {
					if sn, ok := catalogByKey[k]; ok {
						curDigest := snippetContentDigest(sn)
						sn.ContentSHA256 = curDigest
						var prevVer int
						var prevDigest string
						drifted := false
						expRef, hasExp := expectedByKey[k]
						if hasExp {
							prevVer = expRef.Version
							prevDigest = strings.TrimSpace(expRef.ContentSHA256)
							if prevDigest != "" && prevDigest != curDigest {
								drifted = true
							}
							if expRef.Version > 0 && sn.Version > 0 && expRef.Version != sn.Version {
								drifted = true
							}
						}
						if sub, hasSub := submittedByKey[k]; hasSub && (hasExp || strings.TrimSpace(sub.ContentSHA256) != "" || sub.Version > 0) {
							subDigest := snippetContentDigest(sub)
							if prevVer == 0 {
								prevVer = sub.Version
							}
							if prevDigest == "" {
								prevDigest = firstNonEmptyStr(strings.TrimSpace(sub.ContentSHA256), subDigest)
							}
							if sub.ContentSHA256 != "" && sub.ContentSHA256 != curDigest {
								drifted = true
							}
							if sub.Version > 0 && sn.Version > 0 && sub.Version != sn.Version {
								drifted = true
							}
							if sub.Title != "" && sub.Title != sn.Title {
								drifted = true
							}
							if strings.TrimSpace(sub.Content) != "" && strings.TrimSpace(sub.Content) != strings.TrimSpace(sn.Content) {
								drifted = true
							}
						}
						if drifted {
							changedKeys = append(changedKeys, k)
							changedItems = append(changedItems, changedKBItem{
								Key:             k,
								Title:           sn.Title,
								PreviousVersion: prevVer,
								CurrentVersion:  sn.Version,
								PreviousSHA256:  prevDigest,
								CurrentSHA256:   curDigest,
							})
						}
						resolvedSnippets = append(resolvedSnippets, sn)
						continue
					}
					if _, isDraft := nonExecutableByKey[k]; isDraft {
						missingKeys = append(missingKeys, k)
						missingTitles = append(missingTitles, k)
						confirmedMissingKeys = append(confirmedMissingKeys, k)
						continue
					}
					missingKeys = append(missingKeys, k)
					if strings.HasPrefix(k, "taste:") {
						missingTitles = append(missingTitles, firstNonEmptyStr(titleByKey[k], k))
					} else {
						missingTitles = append(missingTitles, k)
					}
					src, _, has := strings.Cut(k, ":")
					if has {
						if w, failed := failedSources[src]; failed {
							transientUnavailableKeys = append(transientUnavailableKeys, k)
							if !seenWarn[w] {
								seenWarn[w] = true
								relevantWarnings = append(relevantWarnings, w)
							}
							continue
						}
					}
					confirmedMissingKeys = append(confirmedMissingKeys, k)
				}
				if len(missingKeys) > 0 {
					errMsg := fmt.Sprintf("有 %d 条已选知识已删除、跨项目隔离或无访问权限，未修改 .webuddy/context.md，请刷新或移除失效项。", len(missingKeys))
					if len(relevantWarnings) > 0 && len(confirmedMissingKeys) == 0 {
						errMsg = fmt.Sprintf("部分已选知识来源暂时不可达（%d 项未核验），未修改 .webuddy/context.md，请重试刷新。", len(missingKeys))
					} else if len(relevantWarnings) > 0 {
						errMsg = fmt.Sprintf("有 %d 条已选知识已失效且 %d 条来源暂时不可达，未修改 .webuddy/context.md，请重试刷新或移除失效项。", len(confirmedMissingKeys), len(transientUnavailableKeys))
					}
					c.JSON(http.StatusConflict, gin.H{
						"ok":                       false,
						"code":                     "context_selection_unavailable",
						"error":                    errMsg,
						"missingKeys":              missingKeys,
						"confirmedMissingKeys":     confirmedMissingKeys,
						"transientUnavailableKeys": transientUnavailableKeys,
						"missingTitles":            missingTitles,
						"warnings":                 relevantWarnings,
						"fileModified":             false,
					})
					return
				}
				if len(changedKeys) > 0 {
					c.JSON(http.StatusConflict, gin.H{
						"ok":           false,
						"code":         "context_selection_changed_since_preview",
						"error":        fmt.Sprintf("有 %d 条已选知识或规则在预览或加载后内容/版本已变化，已取消本次写入与注入；请刷新确认最新内容。", len(changedKeys)),
						"changedKeys":  changedKeys,
						"changedItems": changedItems,
						"fileModified": false,
					})
					return
				}
				req.Snippets = resolvedSnippets
			}
		}

		res, err := MaterializeContext(c.Request.Context(), svc.Worktrees, svc.PTYs, req.MaterializeContextRequest)
		if errors.Is(err, ErrSessionWorktreeMismatch) {
			c.JSON(http.StatusConflict, gin.H{"ok": false, "error": err.Error(), "code": "session_worktree_mismatch", "fileModified": false})
			return
		}
		if errors.Is(err, ErrWorktreeProjectMismatch) {
			c.JSON(http.StatusConflict, gin.H{"ok": false, "error": err.Error(), "code": "worktree_project_mismatch", "fileModified": false})
			return
		}
		if errors.Is(err, ErrEmptyContextSelection) {
			c.JSON(http.StatusConflict, gin.H{"ok": false, "error": err.Error(), "code": "empty_context_selection", "fileModified": false})
			return
		}
		var selErr *ContextSelectionError
		if errors.As(err, &selErr) {
			c.JSON(http.StatusConflict, gin.H{
				"ok":            false,
				"code":          selErr.Code,
				"error":         selErr.Message,
				"missingKeys":   selErr.MissingKeys,
				"missingTitles": selErr.MissingTitles,
				"warnings":      selErr.Warnings,
				"fileModified":  false,
			})
			return
		}
		var confErr *ContextConflictError
		if errors.As(err, &confErr) {
			code := firstNonEmptyStr(confErr.Code, "context_manual_edit_conflict")
			allowed := confErr.AllowedModes
			if allowed == nil {
				allowed = []string{}
			}
			c.JSON(http.StatusConflict, gin.H{
				"ok":              false,
				"code":            code,
				"reason":          confErr.Reason,
				"error":           confErr.Message,
				"existingPreview": confErr.ExistingPreview,
				"resolvedPreview": confErr.ResolvedPreview,
				"existingSha256":  confErr.ExistingSHA256,
				"existingExists":  confErr.ExistingExists,
				"allowedModes":    allowed,
				"markerCount":     confErr.MarkerCount,
				"fileModified":    false,
			})
			return
		}
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"ok": false, "error": err.Error(), "fileModified": false})
			return
		}
		c.JSON(http.StatusOK, gin.H{"ok": true, "result": res})
	})

	r.GET("/api/distill/report", svc.handleTasteReport)
	r.POST("/api/distill/atoms", svc.handleTasteUpsertAtoms)
	r.POST("/api/distill/publish", svc.handleTastePublish)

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
	// Claim the listener before recovering work. A second launch must not
	// resume the first Companion's active leases.
	listener, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	defer listener.Close()
	serveCtx, serveCancel := context.WithCancel(ctx)
	defer serveCancel()
	svc.setLifecycleContext(serveCtx)
	defer svc.setLifecycleContext(nil)
	if err := svc.Loops.RecoverLoops(serveCtx); err != nil {
		return err
	}
	svc.StartBackgroundSync(serveCtx)
	if svc.Updater != nil {
		svc.Updater.Start(serveCtx)
		go func() {
			select {
			case <-svc.Updater.Ready():
				// Brief delay so a manual POST /api/system/check-update reply flushes cleanly.
				time.AfterFunc(150*time.Millisecond, serveCancel)
			case <-serveCtx.Done():
			}
		}()
	}
	srv := &http.Server{
		Addr:              addr,
		Handler:           NewServer(svc),
		ReadHeaderTimeout: 10 * time.Second,
	}
	shutdownDone := make(chan struct{})
	go func() {
		defer close(shutdownDone)
		<-serveCtx.Done()
		shutCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutCtx)
		svc.PTYs.CloseAll()
		svc.Runner.Stop()
	}()
	err = srv.Serve(listener)
	serveCancel()
	<-shutdownDone
	if svc.Updater != nil && svc.Updater.IsReady() {
		return ErrUpdateReady
	}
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

func writeProxyError(c *gin.Context, err error) {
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
