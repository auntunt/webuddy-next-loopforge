package companion

import (
	"agentflow/internal/domain"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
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

func TestTakeoverPreviewCompanionProxy_NativeRedirectAndSessionPathZeroBearerLeak(t *testing.T) {
	var mu sync.Mutex
	seenAuthHeaders := map[string]string{}
	seenMethods := []string{}
	var mockServerURL string

	mockServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seenAuthHeaders[r.Method+" "+r.URL.Path] = r.Header.Get("Authorization")
		seenMethods = append(seenMethods, r.Method+" "+r.URL.Path)
		mu.Unlock()

		// Echo CORS header like Webuddy server does to verify Companion deduplicates Access-Control-Allow-Origin.
		if orig := r.Header.Get("Origin"); orig != "" {
			w.Header().Set("Access-Control-Allow-Origin", orig)
			w.Header().Set("Vary", "Origin")
		}

		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/app-preview/_cand/cand-v1/_auth":
			// Simulate server returning a server-rooted absolute 302 Location to verify Companion rewrites it
			// back to a path-rooted relative Location so the iframe stays on Companion's loopback origin!
			w.Header().Set("Content-Security-Policy", "default-src 'self'; object-src 'none'; frame-ancestors 'self' wails://wails http://127.0.0.1:*")
			w.Header().Set("Location", mockServerURL+"/app-preview/_s/ephemeral-sid-99/login?tab=1")
			w.WriteHeader(http.StatusFound)

		case r.Method == http.MethodGet && r.URL.Path == "/app-preview/_s/ephemeral-sid-99/login":
			w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self' 'unsafe-inline'; object-src 'none'; frame-ancestors 'self' wails://wails http://127.0.0.1:*")
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte(`<!doctype html><html><head><script defer src="/app-preview/_s/ephemeral-sid-99/js/login.js"></script></head><body><script>document.addEventListener('DOMContentLoaded',()=>console.log('ready'));</script>native-wexam-login</body></html>`))

		case r.Method == http.MethodPost && r.URL.Path == "/app-preview/_s/ephemeral-sid-99/api/login":
			w.Header().Set("Location", "/app-preview/_s/ephemeral-sid-99/exam")
			w.WriteHeader(http.StatusFound)

		case (r.Method == http.MethodPut || r.Method == http.MethodPatch || r.Method == http.MethodDelete) && r.URL.Path == "/app-preview/_s/ephemeral-sid-99/api/draft":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true,"method":"` + r.Method + `"}`))

		case r.Method == http.MethodGet && r.URL.Path == "/app-preview/_s/revoked-sid/exam":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusGone)
			_, _ = w.Write([]byte(`{"ok":false,"error":"session reset"}`))

		default:
			http.NotFound(w, r)
		}
	}))
	defer mockServer.Close()
	mockServerURL = mockServer.URL

	home := t.TempDir()
	t.Setenv("WEBUDDY_COMPANION_HOME", home)
	t.Setenv("WEBUDDY_COMPANION_DISABLE_KEYRING", "1")
	cfg := DefaultConfig()
	cfg.ServerURL = mockServer.URL
	cfg.APIToken = "companion-secret-bearer-token-must-never-leak"
	cfg.WorktreeRoot = filepath.Join(home, "worktrees")
	cfg.RepoCacheRoot = filepath.Join(home, "repos")
	svc, err := NewService(cfg)
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	handler := NewServer(svc)

	doReq := func(method, path string, body string, headers map[string]string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, "http://127.0.0.1:17390"+path, strings.NewReader(body))
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		return w
	}

	// 1. /_cand/:cid/_auth?code=... returns 302 and Companion rewrites server-rooted Location -> relative /app-preview/_s/...
	wAuth := doReq(http.MethodGet, "/app-preview/_cand/cand-v1/_auth?code=one-time-xyz", "", map[string]string{
		"Authorization": "Bearer incoming-must-be-stripped",
	})
	if wAuth.Code != http.StatusFound {
		t.Fatalf("expected 302 from Companion _auth proxy, got %d %s", wAuth.Code, wAuth.Body.String())
	}
	gotLoc := wAuth.Header().Get("Location")
	if gotLoc != "/app-preview/_s/ephemeral-sid-99/login?tab=1" {
		t.Fatalf("expected Companion to rewrite server-rooted Location to relative path, got %q", gotLoc)
	}
	if strings.Contains(wAuth.Body.String(), "document.write") || strings.Contains(wAuth.Body.String(), "document.open") {
		t.Fatalf("_auth redirect must not contain document.write")
	}

	// 2. Follow Location natively on Companion's /app-preview/_s/*path -> serves native HTML with <script defer> & DOMContentLoaded!
	wPage := doReq(http.MethodGet, gotLoc, "", map[string]string{
		"Authorization": "Bearer incoming-must-be-stripped-2",
		"Origin":        "http://127.0.0.1:17390",
	})
	if wPage.Code != http.StatusOK || !strings.Contains(wPage.Body.String(), `<script defer src="/app-preview/_s/ephemeral-sid-99/js/login.js">`) || !strings.Contains(wPage.Body.String(), "DOMContentLoaded") {
		t.Fatalf("GET %s via Companion proxy failed: %d %s", gotLoc, wPage.Code, wPage.Body.String())
	}
	if aca := wPage.Header().Values("Access-Control-Allow-Origin"); len(aca) != 1 || aca[0] != "http://127.0.0.1:17390" {
		t.Fatalf("expected single deduplicated Access-Control-Allow-Origin header, got %v", aca)
	}
	if !strings.Contains(wPage.Header().Get("Content-Security-Policy"), "wails://wails") {
		t.Fatalf("CSP lost frame-ancestors through Companion proxy: %q", wPage.Header().Get("Content-Security-Policy"))
	}

	// 3. POST redirect + PUT/PATCH/DELETE on /app-preview/_s/*path with zero Bearer leak!
	wPost := doReq(http.MethodPost, "/app-preview/_s/ephemeral-sid-99/api/login", `{"user":"yimo"}`, map[string]string{
		"Authorization": "Bearer must-not-leak",
		"Origin":        "http://127.0.0.1:17390",
	})
	if wPost.Code != http.StatusFound || wPost.Header().Get("Location") != "/app-preview/_s/ephemeral-sid-99/exam" {
		t.Fatalf("POST /app-preview/_s/.../api/login failed: %d loc=%q", wPost.Code, wPost.Header().Get("Location"))
	}
	for _, m := range []string{http.MethodPut, http.MethodPatch, http.MethodDelete} {
		wMut := doReq(m, "/app-preview/_s/ephemeral-sid-99/api/draft", `{"answer":"ok"}`, map[string]string{
			"Authorization": "Bearer must-not-leak-" + m,
			"Origin":        "wails://wails",
		})
		if wMut.Code != http.StatusOK {
			t.Fatalf("%s /app-preview/_s/.../api/draft failed: %d %s", m, wMut.Code, wMut.Body.String())
		}
	}

	// 4. Revoked/expired 410 status propagates cleanly through Companion proxy.
	wGone := doReq(http.MethodGet, "/app-preview/_s/revoked-sid/exam", "", nil)
	if wGone.Code != http.StatusGone {
		t.Fatalf("expected 410 propagated for revoked _s sid, got %d", wGone.Code)
	}

	// 5. CRITICAL security invariant: ZERO Authorization headers EVER reached upstream on ANY preview route!
	mu.Lock()
	defer mu.Unlock()
	for route, authHdr := range seenAuthHeaders {
		if authHdr != "" {
			t.Fatalf("CRITICAL: Companion leaked Authorization header %q on preview route %s", authHdr, route)
		}
	}
}

func TestAutoFreezeAndLocalTakeoverEndpoint_EndToEndAndNegativeControl(t *testing.T) {
	ctx := context.Background()
	_, dutyRepo, localRepo, baselineSHA := setupTwoDeviceRepos(t, "vnet")

	// Duty machine creates V1 changes + untracked node_modules + .webuddy-handoff.md.
	if err := os.WriteFile(filepath.Join(dutyRepo, "server", "grading.js"), []byte("exports.floor = (cn >= 10 ? 0.5 : 0);\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dutyRepo, "public", "js", "drop_guard.js"), []byte("export const blockDrop = true;\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dutyRepo, "node_modules", "pkg"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dutyRepo, "node_modules", "pkg", "index.js"), []byte("// must be excluded\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dutyRepo, ".webuddy-handoff.md"), []byte("# handoff excluded\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Dirty local WIP on Linxi's machine that MUST NEVER be overwritten!
	dirtyFile := filepath.Join(localRepo, "linxi_wip.txt")
	if err := os.WriteFile(dirtyFile, []byte("keep me intact\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	var frozenManifest domain.CandidateFreezeManifest
	var frozenArchive []byte
	var verifyCalled bool
	var handoffCalls int
	var lastHandoffBody map[string]any
	tamperTree := false

	mockServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/collab/topics/topic-e2e/delivery-sheet":
			_ = json.NewEncoder(w).Encode(domain.UnifiedDeliverySheet{
				Topic: domain.DeliveryTopicSummary{
					ID:           "topic-e2e",
					ProjectID:    "proj-wexam",
					RepositoryID: "repo-wexam",
					BaseBranch:   "vnet",
				},
				CurrentCandidate: &domain.DeliveryCandidateView{
					DeliveryCandidate: domain.DeliveryCandidate{
						ID:             "cand-v1",
						EventID:        "evt-v1",
						VersionLabel:   "V1",
						RepositoryID:   "repo-wexam",
						ExpectedBranch: "vnet",
						BaselineCommit: baselineSHA,
					},
				},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/collab/topics/topic-e2e/candidates/cand-v1/freeze":
			var body struct {
				VersionLabel          string            `json:"versionLabel"`
				RepositoryID          string            `json:"repositoryId"`
				RepoOrigin            string            `json:"repoOrigin"`
				TargetBranch          string            `json:"targetBranch"`
				Branch                string            `json:"branch"`
				BaselineCommit        string            `json:"baselineCommit"`
				FrozenCommitSHA       string            `json:"frozenCommitSha"`
				FrozenTreeSHA         string            `json:"frozenTreeSha"`
				TakeoverRef           string            `json:"takeoverRef"`
				ChangedFiles          []string          `json:"changedFiles"`
				KeyFileDigests        map[string]string `json:"keyFileDigests"`
				SnapshotArchiveBase64 string            `json:"snapshotArchiveBase64"`
				SnapshotArchiveSHA256 string            `json:"snapshotArchiveSha256"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			rawArch, _ := base64.StdEncoding.DecodeString(body.SnapshotArchiveBase64)
			frozenArchive = rawArch
			frozenManifest = domain.CandidateFreezeManifest{
				CandidateID:           "cand-v1",
				TopicID:               "topic-e2e",
				ProjectID:             "proj-wexam",
				RepositoryID:          body.RepositoryID,
				RepoOrigin:            body.RepoOrigin,
				TargetBranch:          body.TargetBranch,
				Branch:                body.Branch,
				BaselineCommit:        body.BaselineCommit,
				FrozenCommitSHA:       body.FrozenCommitSHA,
				FrozenTreeSHA:         body.FrozenTreeSHA,
				TakeoverRef:           body.TakeoverRef,
				ChangedFiles:          body.ChangedFiles,
				KeyFileDigests:        body.KeyFileDigests,
				SnapshotArchiveSHA256: body.SnapshotArchiveSHA256,
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "manifest": frozenManifest})
		case r.Method == http.MethodGet && r.URL.Path == "/api/collab/topics/topic-e2e/candidates/cand-v1/takeover-package":
			m := frozenManifest
			if tamperTree {
				m.FrozenTreeSHA = "0000000000000000000000000000000000000000"
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":                 true,
				"manifest":           m,
				"hasSnapshotArchive": len(frozenArchive) > 0,
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/collab/topics/topic-e2e/candidates/cand-v1/snapshot":
			w.Header().Set("Content-Type", "application/gzip")
			_, _ = w.Write(frozenArchive)
		case r.Method == http.MethodPost && r.URL.Path == "/api/collab/topics/topic-e2e/candidates/cand-v1/verify-takeover":
			verifyCalled = true
			var in struct {
				ActualTreeSHA string `json:"actualTreeSha"`
			}
			_ = json.NewDecoder(r.Body).Decode(&in)
			want := frozenManifest.FrozenTreeSHA
			if tamperTree {
				want = "0000000000000000000000000000000000000000"
			}
			okMatch := in.ActualTreeSHA == want
			st := domain.TakeoverStatusVerified
			lbl := domain.TakeoverDisplayVerified
			if !okMatch {
				st = domain.TakeoverStatusIncomplete
				lbl = domain.TakeoverDisplayIncomplete
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok": true,
				"verification": domain.CandidateTakeoverVerification{
					Status:           st,
					DisplayLabel:     lbl,
					CanStartV2:       okMatch,
					TreeMatched:      okMatch,
					ExpectedTreeSHA:  want,
					ActualTreeSHA:    in.ActualTreeSHA,
					RefetchAvailable: !okMatch,
				},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/collab/topics/topic-e2e/handoff":
			handoffCalls++
			_ = json.NewDecoder(r.Body).Decode(&lastHandoffBody)
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "handedOff": true})
		default:
			http.NotFound(w, r)
		}
	}))
	defer mockServer.Close()

	// 1. Duty machine runs autoFreezeDeliveredLoopCandidate after loop outcome flush!
	dutyHome := t.TempDir()
	t.Setenv("WEBUDDY_COMPANION_HOME", dutyHome)
	t.Setenv("WEBUDDY_COMPANION_DISABLE_KEYRING", "1")
	dutyCfg := DefaultConfig()
	dutyCfg.DeviceID = "dev-duty"
	dutyCfg.DeviceName = "Duty Mini"
	dutyCfg.ServerURL = mockServer.URL
	dutyCfg.APIToken = "duty-token"
	dutyCfg.WorktreeRoot = filepath.Join(dutyHome, "worktrees")
	dutyCfg.RepoCacheRoot = filepath.Join(dutyHome, "repos")
	dutySvc, err := NewService(dutyCfg)
	if err != nil {
		t.Fatalf("duty NewService: %v", err)
	}
	dutySvc.autoFreezeDeliveredLoopCandidate(ctx, CollabLoopState{
		TopicID:        "topic-e2e",
		ProjectID:      "proj-wexam",
		RepositoryID:   "repo-wexam",
		WorkspacePath:  dutyRepo,
		ExpectedBranch: "vnet",
		BaseGoalPrompt: "简答题禁止拖拽，保底分需满 10 汉字",
	}, "evt-v1", "V1 已完成", "")

	if frozenManifest.FrozenTreeSHA == "" || len(frozenArchive) == 0 {
		t.Fatalf("autoFreezeDeliveredLoopCandidate failed to upload frozen manifest/archive: %+v archLen=%d", frozenManifest, len(frozenArchive))
	}
	for _, f := range frozenManifest.ChangedFiles {
		if strings.HasPrefix(f, "node_modules/") || strings.HasPrefix(f, ".webuddy") {
			t.Fatalf("auto-freeze must exclude node_modules and .webuddy, got %s", f)
		}
	}

	// 2. Linxi's local Companion calls POST /api/collab/topics/topic-e2e/candidates/cand-v1/local-takeover!
	linxiHome := t.TempDir()
	t.Setenv("WEBUDDY_COMPANION_HOME", linxiHome)
	linxiCfg := DefaultConfig()
	linxiCfg.DeviceID = "dev-linxi"
	linxiCfg.DeviceName = "Linxi MacBook"
	linxiCfg.ServerURL = mockServer.URL
	linxiCfg.APIToken = "linxi-token"
	linxiCfg.WorktreeRoot = filepath.Join(linxiHome, "worktrees")
	linxiCfg.RepoCacheRoot = filepath.Join(linxiHome, "repos")
	linxiCfg.RepoPaths = map[string]string{"repo-wexam": localRepo}
	linxiSvc, err := NewService(linxiCfg)
	if err != nil {
		t.Fatalf("linxi NewService: %v", err)
	}
	linxiHTTP := NewServer(linxiSvc)

	// 2a. Negative control: tampered tree SHA -> HTTP 409 「尚未取齐 V1」, 0 handoff calls!
	mu.Lock()
	tamperTree = true
	mu.Unlock()
	negReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:17390/api/collab/topics/topic-e2e/candidates/cand-v1/local-takeover", strings.NewReader(`{"handoff":true}`))
	negReq.Header.Set("Content-Type", "application/json")
	negW := httptest.NewRecorder()
	linxiHTTP.ServeHTTP(negW, negReq)
	if negW.Code != http.StatusConflict || !strings.Contains(negW.Body.String(), "尚未取齐 V1") || handoffCalls != 0 {
		t.Fatalf("expected 409 尚未取齐 V1 with 0 handoff calls, got %d handoff=%d body=%s", negW.Code, handoffCalls, negW.Body.String())
	}

	// 2b. Positive control: valid frozen snapshot -> HTTP 200, exact tree verified, worktree registered, handoff triggered!
	mu.Lock()
	tamperTree = false
	mu.Unlock()
	posReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:17390/api/collab/topics/topic-e2e/candidates/cand-v1/local-takeover", strings.NewReader(`{"handoff":true}`))
	posReq.Header.Set("Content-Type", "application/json")
	posW := httptest.NewRecorder()
	linxiHTTP.ServeHTTP(posW, posReq)
	if posW.Code != http.StatusOK {
		t.Fatalf("expected 200 on valid local-takeover, got %d %s", posW.Code, posW.Body.String())
	}
	var posOut struct {
		OK               bool                                 `json:"ok"`
		HandoffTriggered bool                                 `json:"handoffTriggered"`
		Worktree         *WorktreeEntry                       `json:"worktree"`
		Verification     domain.CandidateTakeoverVerification `json:"verification"`
	}
	_ = json.Unmarshal(posW.Body.Bytes(), &posOut)
	if !posOut.OK || !posOut.Verification.CanStartV2 || !posOut.HandoffTriggered || posOut.Worktree == nil || !verifyCalled || handoffCalls != 1 {
		t.Fatalf("unexpected local-takeover response: %+v verifyCalled=%v handoffCalls=%d", posOut, verifyCalled, handoffCalls)
	}
	if lastHandoffBody["targetDeviceId"] != "dev-linxi" || lastHandoffBody["forceImmediate"] != true {
		t.Fatalf("unexpected handoff payload: %+v", lastHandoffBody)
	}
	// Verify dirty file in localRepo was NOT overwritten!
	if got, err := os.ReadFile(dirtyFile); err != nil || string(got) != "keep me intact\n" {
		t.Fatalf("dirty file in local repo was modified: err=%v content=%q", err, string(got))
	}

	// 3. Verify selectManagedWorktreeCandidate picks the verified takeover worktree without worktree_branch_mismatch!
	allWTs := linxiSvc.Worktrees.List(ctx, nil)
	chosen, pickErr := selectManagedWorktreeCandidate(ctx, domain.CollabTopic{
		ID:         "topic-e2e",
		ProjectID:  "proj-wexam",
		BaseBranch: "vnet",
	}, "repo-wexam", posOut.Worktree.ID, allWTs)
	if pickErr != nil || chosen.ID != posOut.Worktree.ID {
		t.Fatalf("selectManagedWorktreeCandidate must accept verified takeover worktree without branch mismatch: chosen=%+v err=%v", chosen, pickErr)
	}

	// 4. Verify POST /api/collab/topics/:id/candidates/:candidateId/local-freeze freezes & uploads on-demand (incl. Chinese filename)!
	if err := os.MkdirAll(filepath.Join(dutyRepo, "docs"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dutyRepo, "docs", "出题方案指导手册.md"), []byte("# 更新手册\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	dutyHTTP := NewServer(dutySvc)
	lfBody, _ := json.Marshal(map[string]any{
		"worktreePath":   dutyRepo,
		"targetBranch":   "vnet",
		"baselineCommit": baselineSHA,
	})
	lfReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:17390/api/collab/topics/topic-e2e/candidates/cand-v1/local-freeze", bytes.NewReader(lfBody))
	lfReq.Header.Set("Content-Type", "application/json")
	lfW := httptest.NewRecorder()
	dutyHTTP.ServeHTTP(lfW, lfReq)
	if lfW.Code != http.StatusOK || !strings.Contains(lfW.Body.String(), `"uploaded":true`) || !strings.Contains(lfW.Body.String(), "docs/出题方案指导手册.md") {
		t.Fatalf("local-freeze endpoint failed: code=%d body=%s", lfW.Code, lfW.Body.String())
	}
}

func TestTakeoverVerifyExecutionAuthority_AllowsVerifiedTakeoverBranchAndRejectsDrift(t *testing.T) {
	ctx := context.Background()
	topicBaseBranch := "vnet"

	mockSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodGet && r.URL.Path == "/api/collab/topics/topic-auth" {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"topic": map[string]any{
					"id":               "topic-auth",
					"projectId":        "proj-wexam",
					"repositoryId":     "repo-wexam",
					"baseBranch":       topicBaseBranch,
					"status":           "active",
					"executorDeviceId": "dev-linxi-e2e",
					"activeRound":      2,
				},
			})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer mockSrv.Close()

	svc := newTestCompanionService(t, "dev-linxi-e2e")
	cfg := svc.Config()
	cfg.ServerURL = mockSrv.URL
	cfg.APIToken = "linxi-test-token"
	cfg.DeviceID = "dev-linxi-e2e"
	if err := svc.UpdateConfig(cfg); err != nil {
		t.Fatalf("UpdateConfig: %v", err)
	}

	takeoverBranch := "webuddy/takeover-dc_13ae759a-1766489000"
	wtDir := filepath.Join(t.TempDir(), "wt-takeover")
	if err := os.MkdirAll(wtDir, 0o755); err != nil {
		t.Fatal(err)
	}
	svc.Worktrees.mu.Lock()
	svc.Worktrees.entries["wt-takeover-v1"] = WorktreeEntry{
		ID:         "wt-takeover-v1",
		ProjectID:  "proj-wexam",
		RepoID:     "repo-wexam",
		TicketID:   "topic-auth",
		Branch:     takeoverBranch,
		BaseBranch: "vnet",
		Path:       wtDir,
	}
	svc.Worktrees.entries["wt-other-topic"] = WorktreeEntry{
		ID:         "wt-other-topic",
		ProjectID:  "proj-wexam",
		RepoID:     "repo-wexam",
		TicketID:   "topic-other",
		Branch:     takeoverBranch,
		BaseBranch: "vnet",
		Path:       wtDir,
	}
	svc.Worktrees.mu.Unlock()

	baseState := CollabLoopState{
		ID:             "loop-v2",
		TopicID:        "topic-auth",
		RepositoryID:   "repo-wexam",
		WorktreeID:     "wt-takeover-v1",
		WorkspacePath:  wtDir,
		ExpectedBranch: takeoverBranch,
		CommandID:      "cmd-v2",
		DeviceID:       "dev-linxi-e2e",
		Round:          2,
		Status:         "queued",
	}

	loops := svc.Loops
	if loops == nil {
		loops = newCollabLoops(svc)
	}

	// 1. Positive: verified takeover worktree on webuddy/takeover-* targeting vnet MUST be allowed.
	if auth, reason := loops.verifyExecutionAuthority(ctx, baseState); auth != authorityAllow {
		t.Fatalf("expected authorityAllow for verified takeover worktree targeting vnet, got auth=%v reason=%q", auth, reason)
	}

	// 2. Negative: topic baseBranch changed from vnet to main -> MUST revoke authority.
	topicBaseBranch = "main"
	if auth, reason := loops.verifyExecutionAuthority(ctx, baseState); auth != authorityRevoked || !strings.Contains(reason, "议题目标分支已变更为 main") {
		t.Fatalf("expected authorityRevoked when topic baseBranch changed to main, got auth=%v reason=%q", auth, reason)
	}
	topicBaseBranch = "vnet"

	// 3. Negative: unrelated branch (not webuddy/takeover-*) -> MUST revoke authority.
	unrelated := baseState
	unrelated.ExpectedBranch = "feat/unrelated"
	if auth, reason := loops.verifyExecutionAuthority(ctx, unrelated); auth != authorityRevoked {
		t.Fatalf("expected authorityRevoked for unrelated branch, got auth=%v reason=%q", auth, reason)
	}

	// 4. Negative: takeover worktree belongs to another topic -> MUST revoke authority.
	wrongTopic := baseState
	wrongTopic.WorktreeID = "wt-other-topic"
	if auth, reason := loops.verifyExecutionAuthority(ctx, wrongTopic); auth != authorityRevoked {
		t.Fatalf("expected authorityRevoked when takeover worktree belongs to another topic, got auth=%v reason=%q", auth, reason)
	}
}
