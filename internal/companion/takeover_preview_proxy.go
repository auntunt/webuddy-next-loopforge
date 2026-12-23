package companion

import (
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

	// Isolated candidate preview iframe reverse proxy (NEVER injects Companion Bearer token!).
	r.Any("/app-preview/_cand/*path", s.proxyCandidatePreviewFrame)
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

// proxyCandidatePreviewFrame reverse-proxies /app-preview/_cand/*path to cfg.ServerURL
// WITHOUT injecting Companion's Authorization: Bearer token, while preserving
// X-Webuddy-Preview-Session, Origin, Referer, Cookie, Set-Cookie, and Content-Security-Policy.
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
		// Preserve exact /app-preview/_cand/... path & query against target base path.
		r.Host = target.Host
		// CRITICAL: NEVER forward or inject Companion's Bearer token into the preview iframe proxy!
		r.Header.Del("Authorization")
	}
	proxy.ErrorHandler = func(w http.ResponseWriter, _ *http.Request, perr error) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusBadGateway)
		_, _ = fmt.Fprintf(w, "候选预览代理转发失败: %v", perr)
	}
	proxy.ServeHTTP(nonCloseNotifyResponseWriter{ResponseWriter: c.Writer}, c.Request)
}
