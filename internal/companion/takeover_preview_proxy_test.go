package companion

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestTakeoverAndPreviewCompanionProxy_RoundtripAndZeroBearerLeak(t *testing.T) {
	var mu sync.Mutex
	var lastPreviewAuthHeader string
	var lastPreviewSessionHeader string
	var lastPreviewOrigin string
	var lastPreviewReferer string
	var lastPreviewCookie string
	var lastAPIAuthHeader string
	var seenPaths []string

	mockServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seenPaths = append(seenPaths, r.Method+" "+r.URL.Path)
		mu.Unlock()

		switch {
		case strings.HasPrefix(r.URL.Path, "/app-preview/_cand/"):
			mu.Lock()
			lastPreviewAuthHeader = r.Header.Get("Authorization")
			lastPreviewSessionHeader = r.Header.Get("X-Webuddy-Preview-Session")
			lastPreviewOrigin = r.Header.Get("Origin")
			lastPreviewReferer = r.Header.Get("Referer")
			lastPreviewCookie = r.Header.Get("Cookie")
			mu.Unlock()
			w.Header().Set("Content-Security-Policy", "default-src 'self'; object-src 'none'; frame-ancestors 'self' wails://wails")
			http.SetCookie(w, &http.Cookie{Name: "wb_cprev_test", Value: "ephemeral-sid", Path: "/app-preview/_cand/cand-v1/", HttpOnly: true})
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte(`<!doctype html><html><body>proxied-wexam-frame</body></html>`))

		case r.Method == http.MethodPost && r.URL.Path == "/api/webuddy/preview/candidates/cand-v1/launch":
			mu.Lock()
			lastAPIAuthHeader = r.Header.Get("Authorization")
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"ok":true,"state":"running","running":true,"authBootstrapUrl":"/app-preview/_cand/cand-v1/_auth?code=abc"}`))

		case r.Method == http.MethodPost && r.URL.Path == "/api/webuddy/preview/candidates/cand-v2/launch":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusAccepted)
			_, _ = w.Write([]byte(`{"ok":true,"state":"queued","queued":true,"queuePosition":1}`))

		case r.Method == http.MethodGet && r.URL.Path == "/api/collab/topics/t-1/candidates/cand-v1/snapshot":
			mu.Lock()
			lastAPIAuthHeader = r.Header.Get("Authorization")
			mu.Unlock()
			w.Header().Set("Content-Type", "application/gzip")
			w.Header().Set("X-Webuddy-Frozen-Commit", "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")
			w.Header().Set("X-Webuddy-Frozen-Tree", "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb")
			w.Header().Set("X-Webuddy-Archive-Sha256", "deadbeef")
			_, _ = w.Write([]byte("RAW-TAR-GZ-BYTES"))

		case strings.HasPrefix(r.URL.Path, "/api/collab/topics/t-1/candidates/cand-v1/") ||
			strings.HasPrefix(r.URL.Path, "/api/webuddy/preview/candidates/cand-v1/"):
			mu.Lock()
			lastAPIAuthHeader = r.Header.Get("Authorization")
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true,"path":"` + r.URL.Path + `"}`))

		default:
			http.NotFound(w, r)
		}
	}))
	defer mockServer.Close()

	home := t.TempDir()
	t.Setenv("WEBUDDY_COMPANION_HOME", home)
	t.Setenv("WEBUDDY_COMPANION_DISABLE_KEYRING", "1")
	cfg := DefaultConfig()
	cfg.ServerURL = mockServer.URL
	cfg.APIToken = "companion-secret-bearer-token"
	cfg.WorktreeRoot = filepath.Join(home, "worktrees")
	cfg.RepoCacheRoot = filepath.Join(home, "repos")
	svc, err := NewService(cfg)
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	handler := NewServer(svc)

	doReq := func(method, path string, body any, headers map[string]string) *httptest.ResponseRecorder {
		var buf bytes.Buffer
		if body != nil {
			_ = json.NewEncoder(&buf).Encode(body)
		}
		req := httptest.NewRequest(method, "http://127.0.0.1:17390"+path, &buf)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		return w
	}

	// 1. Authenticated API proxy routes inject Companion Bearer token and preserve 200/202 & headers.
	wLaunch := doReq(http.MethodPost, "/api/webuddy/preview/candidates/cand-v1/launch", map[string]any{"projectId": "proj-wexam"}, map[string]string{
		"Origin": "wails://wails",
	})
	if wLaunch.Code != http.StatusOK || !strings.Contains(wLaunch.Body.String(), "/app-preview/_cand/cand-v1/_auth") {
		t.Fatalf("companion preview launch proxy failed: %d %s", wLaunch.Code, wLaunch.Body.String())
	}
	if lastAPIAuthHeader != "Bearer companion-secret-bearer-token" {
		t.Fatalf("expected Companion Bearer token forwarded to control-plane API, got %q", lastAPIAuthHeader)
	}

	wQueued := doReq(http.MethodPost, "/api/webuddy/preview/candidates/cand-v2/launch", map[string]any{"projectId": "proj-wexam"}, nil)
	if wQueued.Code != http.StatusAccepted || !strings.Contains(wQueued.Body.String(), `"queued":true`) {
		t.Fatalf("expected 202 queued preserved through companion proxy, got %d %s", wQueued.Code, wQueued.Body.String())
	}

	for _, tc := range []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/api/webuddy/preview/candidates/cand-v1/status?projectId=proj-wexam"},
		{http.MethodPost, "/api/webuddy/preview/candidates/cand-v1/reset"},
		{http.MethodPost, "/api/webuddy/preview/candidates/cand-v1/stop"},
		{http.MethodPost, "/api/collab/topics/t-1/candidates/cand-v1/freeze"},
		{http.MethodGet, "/api/collab/topics/t-1/candidates/cand-v1/takeover-package"},
		{http.MethodPost, "/api/collab/topics/t-1/candidates/cand-v1/verify-takeover"},
		{http.MethodPost, "/api/collab/topics/t-1/candidates/cand-v1/pr-verify"},
		{http.MethodGet, "/api/collab/topics/t-1/candidates/cand-v1/pr-status"},
	} {
		w := doReq(tc.method, tc.path, map[string]any{}, nil)
		if w.Code != http.StatusOK {
			t.Fatalf("proxy %s %s failed: %d %s", tc.method, tc.path, w.Code, w.Body.String())
		}
	}

	wSnap := doReq(http.MethodGet, "/api/collab/topics/t-1/candidates/cand-v1/snapshot", nil, nil)
	if wSnap.Code != http.StatusOK || wSnap.Body.String() != "RAW-TAR-GZ-BYTES" || wSnap.Header().Get("X-Webuddy-Frozen-Tree") != "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb" {
		t.Fatalf("snapshot proxy failed: code=%d hdr=%q body=%q", wSnap.Code, wSnap.Header().Get("X-Webuddy-Frozen-Tree"), wSnap.Body.String())
	}

	// 2. Preview iframe reverse proxy MUST NEVER leak Companion's Bearer token (and strips any incoming Authorization),
	//    while preserving X-Webuddy-Preview-Session, Origin, Referer, Cookie, Set-Cookie, and CSP!
	wFrame := doReq(http.MethodPost, "/app-preview/_cand/cand-v1/_attach", map[string]any{"path": "/login"}, map[string]string{
		"Authorization":             "Bearer must-be-stripped",
		"X-Webuddy-Preview-Session": "ephemeral-sid-123",
		"Origin":                    "wails://wails",
		"Referer":                   "wails://wails/",
		"Cookie":                    "wb_cprev_test=ephemeral-sid-123",
	})
	if wFrame.Code != http.StatusOK || !strings.Contains(wFrame.Body.String(), "proxied-wexam-frame") {
		t.Fatalf("preview iframe proxy failed: %d %s", wFrame.Code, wFrame.Body.String())
	}
	if lastPreviewAuthHeader != "" {
		t.Fatalf("CRITICAL: preview iframe proxy leaked Authorization header upstream: %q", lastPreviewAuthHeader)
	}
	if lastPreviewSessionHeader != "ephemeral-sid-123" || lastPreviewOrigin != "wails://wails" || lastPreviewReferer != "wails://wails/" || !strings.Contains(lastPreviewCookie, "wb_cprev_test=ephemeral-sid-123") {
		t.Fatalf("preview iframe proxy dropped required headers: sid=%q origin=%q ref=%q cookie=%q",
			lastPreviewSessionHeader, lastPreviewOrigin, lastPreviewReferer, lastPreviewCookie)
	}
	if !strings.Contains(wFrame.Header().Get("Content-Security-Policy"), "wails://wails") {
		t.Fatalf("preview iframe proxy did not preserve Content-Security-Policy: %q", wFrame.Header().Get("Content-Security-Policy"))
	}
	if len(wFrame.Result().Cookies()) == 0 || wFrame.Result().Cookies()[0].Name != "wb_cprev_test" {
		t.Fatalf("preview iframe proxy did not preserve Set-Cookie: %+v", wFrame.Result().Cookies())
	}
}
