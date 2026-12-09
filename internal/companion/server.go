package companion

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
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
		if origin != "" && !isAllowedLoopbackOrigin(origin) {
			c.AbortWithStatusJSON(http.StatusForbidden, gin.H{"error": "forbidden non-loopback origin"})
			return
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
	host := strings.ToLower(u.Hostname())
	return host == "127.0.0.1" || host == "localhost" || host == "::1"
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
