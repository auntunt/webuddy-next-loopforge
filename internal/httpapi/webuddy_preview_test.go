package httpapi

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/engine"
	"agentflow/internal/repo"
	"agentflow/internal/runtime"
	"agentflow/internal/tracker"

	"github.com/gin-gonic/gin"
)

// TestPreviewCandidateProxy_WExamStrictSecurityAndCookieLessFlow verifies Section 4 against
// a WExam vnet @94dec8f-equivalent upstream server that enforces:
//   - Strict CSP with frame-ancestors 'self' + X-Frame-Options: SAMEORIGIN
//   - cookie-session pair (exam_session + exam_session.sig) with Secure + HttpOnly + SameSite=Lax
//     requiring X-Forwarded-Proto: https
//   - Strict Same-Origin CSRF guard on POST/PUT/PATCH/DELETE (rejecting Origin mismatch with 403 CSRF_ORIGIN_MISMATCH)
//
// And verifies that WITHOUT sending ANY browser cookies (simulating WKWebView/WebKitGTK 3rd-party cookie blocking)
// and WITHOUT putting long-lived tokens in URLs, first load, next page, refresh, data submit, and isolated
// per-user reset all succeed, while 1-active-preview queuing preserves active previews and old snapshots!
func TestPreviewCandidateProxy_WExamStrictSecurityAndCookieLessFlow(t *testing.T) {
	t.Setenv("AGENTFLOW_AUTH_REQUIRED", "1")
	t.Setenv("AGENTFLOW_SESSION_SECRET", "preview-test-secret")
	t.Setenv("WEBUDDY_SIGNUP_ENABLED", "1")

	origTenantStore := defaultTenantStore
	defaultTenantStore = &tenantStore{path: filepath.Join(t.TempDir(), "tenants.json")}
	t.Cleanup(func() { defaultTenantStore = origTenantStore })

	origMgr := defaultCandidatePreviewMgr
	mgr := newCandidatePreviewManager()
	mgr.maxActive = 1
	mgr.rootDir = t.TempDir()
	defaultCandidatePreviewMgr = mgr
	t.Cleanup(func() { defaultCandidatePreviewMgr = origMgr })

	// Realistic WExam vnet @94dec8f mock upstream enforcing CSP, Secure cookie-session, and Same-Origin CSRF.
	var upMu sync.Mutex
	userDrafts := map[string]string{} // exam_session cookie value -> submitted answer
	sessionSeq := 0
	wexamUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Always emit WExam's exact production security headers!
		w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self' 'unsafe-inline'; style-src 'self' 'unsafe-inline'; img-src 'self' data: blob: https:; font-src 'self' data:; connect-src 'self'; form-action 'self'; base-uri 'self'; object-src 'none'; frame-ancestors 'self'")
		w.Header().Set("X-Frame-Options", "SAMEORIGIN")
		w.Header().Set("X-Content-Type-Options", "nosniff")

		// Enforce WExam Same-Origin CSRF guard on mutating methods.
		if r.Method == http.MethodPost || r.Method == http.MethodPut || r.Method == http.MethodPatch || r.Method == http.MethodDelete {
			origin := r.Header.Get("Origin")
			wantOrigin := "https://" + r.Host
			if origin != wantOrigin {
				w.WriteHeader(http.StatusForbidden)
				_, _ = w.Write([]byte(`{"code":"CSRF_ORIGIN_MISMATCH","error":"origin mismatch: got ` + origin + ` want ` + wantOrigin + `"}`))
				return
			}
		}

		// Enforce WExam COOKIE_SECURE=1 requirement: only issue Secure session cookie when X-Forwarded-Proto: https.
		requireHTTPSProto := func() bool {
			return strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
		}

		switch r.URL.Path {
		case "/login":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte(`<!doctype html><html><head><title>WExam Login</title></head><body><a href="/exam">Enter Exam</a><script>function go(){location.replace(` + "`/result?id=1`" + `);}</script></body></html>`))
		case "/api/login":
			if !requireHTTPSProto() {
				http.Error(w, "secure cookie requires https proto", http.StatusBadRequest)
				return
			}
			upMu.Lock()
			sessionSeq++
			sidVal := fmt.Sprintf("wexam-sess-%d", sessionSeq)
			upMu.Unlock()
			http.SetCookie(w, &http.Cookie{Name: "exam_session", Value: sidVal, Path: "/", HttpOnly: true, Secure: true, SameSite: http.SameSiteLaxMode})
			http.SetCookie(w, &http.Cookie{Name: "exam_session.sig", Value: "sig-" + sidVal, Path: "/", HttpOnly: true, Secure: true, SameSite: http.SameSiteLaxMode})
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true,"session":"` + sidVal + `"}`))
		case "/exam":
			ck, err := r.Cookie("exam_session")
			sig, err2 := r.Cookie("exam_session.sig")
			if err != nil || err2 != nil || sig.Value != "sig-"+ck.Value {
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				_, _ = w.Write([]byte(`<!doctype html><html><head></head><body>unauthenticated-exam</body></html>`))
				return
			}
			upMu.Lock()
			draft := userDrafts[ck.Value]
			upMu.Unlock()
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte(fmt.Sprintf(`<!doctype html><html><head></head><body><h1>Exam Page</h1><div id="sid">%s</div><div id="saved">%s</div><a href="/result">Next Result</a></body></html>`, ck.Value, draft)))
		case "/result":
			ck, err := r.Cookie("exam_session")
			if err != nil {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			upMu.Lock()
			draft := userDrafts[ck.Value]
			upMu.Unlock()
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte(fmt.Sprintf(`<!doctype html><html><head></head><body><h1>Result Page</h1><div id="answer">%s</div></body></html>`, draft)))
		case "/api/attempts/1/submit":
			ck, err := r.Cookie("exam_session")
			if err != nil {
				http.Error(w, `{"error":"unauthorized"}`, http.StatusUnauthorized)
				return
			}
			var payload struct {
				Answer string `json:"answer"`
			}
			_ = json.NewDecoder(r.Body).Decode(&payload)
			upMu.Lock()
			userDrafts[ck.Value] = payload.Answer
			upMu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true,"saved":"` + payload.Answer + `"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer wexamUpstream.Close()

	store, err := repo.OpenTest()
	if err != nil {
		t.Fatalf("OpenTest: %v", err)
	}
	defer store.Close()

	srv := New(store, engine.New(store, runtime.NewManager(filepath.Join(t.TempDir(), "workspaces"))), tracker.NewService(), "", "")

	doReq := func(method, path string, body any, ck *http.Cookie, headers map[string]string) *httptest.ResponseRecorder {
		var buf bytes.Buffer
		if body != nil {
			_ = json.NewEncoder(&buf).Encode(body)
		}
		req := httptest.NewRequest(method, "http://127.0.0.1:8080"+path, &buf)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		req.Header.Set("Origin", "http://127.0.0.1:8080")
		if ck != nil {
			req.AddCookie(ck)
		}
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, req)
		return w
	}

	register := func(login, name string) (domain.User, *http.Cookie) {
		w := doReq(http.MethodPost, "/api/auth/register", map[string]any{"login": login, "password": "Passw0rd1!", "name": name}, nil, nil)
		if w.Code != http.StatusOK {
			t.Fatalf("register %s failed: %d %s", login, w.Code, w.Body.String())
		}
		var out struct {
			User domain.User `json:"user"`
		}
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		for _, ck := range w.Result().Cookies() {
			if ck.Name == authCookieName {
				return out.User, ck
			}
		}
		t.Fatalf("no auth cookie for %s", login)
		return domain.User{}, nil
	}

	admin, adminCookie := register("yimo", "伊默")
	suning, suningCookie := register("suning", "苏宁")
	_ = doReq(http.MethodPost, "/api/tenants/"+DefaultTenantID+"/members", map[string]any{
		"loginName": suning.LoginName,
		"role":      "member",
	}, adminCookie, nil)
	_ = store.PutProject(domain.Project{
		ID:      "proj-wexam",
		Name:    "WExam",
		OwnerID: admin.ID,
		Members: []domain.ProjectMember{{UserID: suning.ID, Role: "member"}},
	})
	_ = defaultTenantStore.bindProjectTenant("proj-wexam", DefaultTenantID)

	// 1. Launch isolated candidate V1 preview attached to WExam mock upstream (HTTPS Secure Cookie mode).
	wLaunch := doReq(http.MethodPost, "/api/webuddy/preview/candidates/cand-v1/launch", map[string]any{
		"projectId":       "proj-wexam",
		"topicId":         "topic-1",
		"entryPath":       "/login",
		"upstreamUrl":     wexamUpstream.URL,
		"upstreamHttps":   true,
		"frozenCommitSha": "94dec8fa341b96757cf3f26d293b898c1a950391",
		"frozenTreeSha":   "bee306c1d606c9bb6ed727a7e97b10d346f8efda",
	}, adminCookie, nil)
	if wLaunch.Code != http.StatusOK {
		t.Fatalf("launch cand-v1 failed: %d %s", wLaunch.Code, wLaunch.Body.String())
	}
	var launchDTO candidatePreviewStatusDTO
	_ = json.Unmarshal(wLaunch.Body.Bytes(), &launchDTO)
	if !launchDTO.Running || launchDTO.HostBridgeAccess || !launchDTO.DataIsolated || launchDTO.AuthBootstrapURL == "" {
		t.Fatalf("unexpected launch DTO: %+v", launchDTO)
	}

	// 2. Security check: URL long-lived token parameters MUST be rejected!
	wBadURL := doReq(http.MethodGet, "/app-preview/_cand/cand-v1/login?token=long-lived-secret", nil, nil, nil)
	if wBadURL.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 when passing token in preview URL, got %d %s", wBadURL.Code, wBadURL.Body.String())
	}

	// 3. Exchange short-lived one-time code (NO browser cookies sent!):
	//    MUST return native HTTP 302 redirect to /app-preview/_s/<ephemeralSid>/login with ZERO document.open/write!
	wAuth := doReq(http.MethodGet, launchDTO.AuthBootstrapURL, nil, nil, nil)
	if wAuth.Code != http.StatusFound && wAuth.Code != http.StatusSeeOther {
		t.Fatalf("one-time _auth expected 302/303 native redirect, got %d %s", wAuth.Code, wAuth.Body.String())
	}
	if strings.Contains(wAuth.Body.String(), "document.open") || strings.Contains(wAuth.Body.String(), "document.write") {
		t.Fatalf("_auth MUST NOT emit document.open/document.write bootstrap HTML: %s", wAuth.Body.String())
	}
	yimoPreviewSID := wAuth.Header().Get(previewSessionHeader)
	if yimoPreviewSID == "" {
		t.Fatal("expected ephemeral preview session ID header on _auth")
	}
	wantRedirectLoc := "/app-preview/_s/" + yimoPreviewSID + "/login"
	if gotLoc := wAuth.Header().Get("Location"); gotLoc != wantRedirectLoc {
		t.Fatalf("expected _auth Location=%q, got %q", wantRedirectLoc, gotLoc)
	}

	// 4. Replay of the same one-time code MUST be rejected with 401!
	wReplay := doReq(http.MethodGet, launchDTO.AuthBootstrapURL, nil, nil, nil)
	if wReplay.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 on replayed one-time auth code, got %d", wReplay.Code)
	}

	// 5. Verify ZERO-COOKIE-DEPENDENCY end-to-end flow for Yimo (no browser cookies sent on any request!):
	//    (a) First load /login via _attach -> verify CSP preserved (object-src 'none') + narrow frame-ancestors + template literal rewrite!
	wFirst := doReq(http.MethodPost, "/app-preview/_cand/cand-v1/_attach", map[string]any{"path": "/login"}, nil, map[string]string{
		previewSessionHeader: yimoPreviewSID,
	})
	if wFirst.Code != http.StatusOK {
		t.Fatalf("first load _attach failed: %d %s", wFirst.Code, wFirst.Body.String())
	}
	csp := wFirst.Header().Get("Content-Security-Policy")
	if !strings.Contains(csp, "object-src 'none'") || !strings.Contains(csp, "default-src 'self'") || !strings.Contains(csp, "frame-ancestors 'self'") || !strings.Contains(csp, "wails://wails") || strings.Contains(csp, "frame-ancestors *") {
		t.Fatalf("CSP must preserve upstream directives & narrow frame-ancestors including wails://wails (never *): got %q", csp)
	}
	if len(wFirst.Header().Values("Content-Security-Policy")) != 1 {
		t.Fatalf("expected exactly 1 CSP header (no middleware conflict), got %v", wFirst.Header().Values("Content-Security-Policy"))
	}
	if wFirst.Header().Get("X-Frame-Options") != "" {
		t.Fatalf("X-Frame-Options should be removed when replaced by strict CSP frame-ancestors, got %q", wFirst.Header().Get("X-Frame-Options"))
	}
	if !strings.Contains(wFirst.Body.String(), "location.replace(`/app-preview/_cand/cand-v1/result?id=1`)") {
		t.Fatalf("expected template literal location.replace rewrite in HTML:\n%s", wFirst.Body.String())
	}

	//    (b) Login POST /api/login (upstream enforces Same-Origin CSRF + COOKIE_SECURE=1 + X-Forwarded-Proto: https)
	//        Server-side jar captures exam_session & exam_session.sig and strips Set-Cookie from iframe response!
	wLogin := doReq(http.MethodPost, "/app-preview/_cand/cand-v1/api/login", map[string]any{"username": "tester01"}, nil, map[string]string{
		previewSessionHeader: yimoPreviewSID,
	})
	if wLogin.Code != http.StatusOK {
		t.Fatalf("WExam POST /api/login failed (CSRF/SecureCookie proxy broken): %d %s", wLogin.Code, wLogin.Body.String())
	}
	if len(wLogin.Result().Cookies()) != 0 {
		t.Fatalf("upstream Set-Cookie should stay in server-side jar, not leak to iframe browser: %+v", wLogin.Result().Cookies())
	}

	//    (c) Cross-site CSRF attempt against proxy MUST be blocked with 403!
	wEvilCSRF := doReq(http.MethodPost, "/app-preview/_cand/cand-v1/api/attempts/1/submit", map[string]any{"answer": "hacked"}, nil, map[string]string{
		previewSessionHeader: yimoPreviewSID,
		"Origin":             "https://evil.attacker.example",
	})
	if wEvilCSRF.Code != http.StatusForbidden {
		t.Fatalf("expected 403 CSRF block for evil Origin, got %d %s", wEvilCSRF.Code, wEvilCSRF.Body.String())
	}

	//    (d) Real data submit POST /api/attempts/1/submit from macOS WKWebView origin wails://wails (NO cookies sent!)
	wSubmit := doReq(http.MethodPost, "/app-preview/_cand/cand-v1/api/attempts/1/submit", map[string]any{"answer": "伊默提交了超过十个汉字的真实简答题答案"}, nil, map[string]string{
		previewSessionHeader: yimoPreviewSID,
		"Origin":             "wails://wails",
	})
	if wSubmit.Code != http.StatusOK {
		t.Fatalf("WExam data submit from macOS wails://wails origin failed: %d %s", wSubmit.Code, wSubmit.Body.String())
	}

	//    (e) Next page (/result) & Refresh (/exam via _attach without cookies) preserve Yimo's submitted state!
	wNext := doReq(http.MethodPost, "/app-preview/_cand/cand-v1/_attach", map[string]any{"path": "/result"}, nil, map[string]string{
		previewSessionHeader: yimoPreviewSID,
	})
	if wNext.Code != http.StatusOK || !strings.Contains(wNext.Body.String(), "伊默提交了超过十个汉字的真实简答题答案") {
		t.Fatalf("next page /result lost session/data: %d %s", wNext.Code, wNext.Body.String())
	}
	// Simulate cookie-less legacy iframe refresh on /_cand/: raw GET /exam without cookies returns
	// lightweight redirect shell to /app-preview/_s/ (NEVER leaking upstream data and NEVER using document.write!),
	// while backward-compatible _attach still restores the exact authenticated /exam page!
	wRefreshShell := doReq(http.MethodGet, "/app-preview/_cand/cand-v1/exam", nil, nil, map[string]string{"Accept": "text/html"})
	if wRefreshShell.Code != http.StatusOK || strings.Contains(wRefreshShell.Body.String(), "伊默提交") || !strings.Contains(wRefreshShell.Body.String(), "/app-preview/_s/") || strings.Contains(wRefreshShell.Body.String(), "document.write") {
		t.Fatalf("expected cookie-less redirect shell without leaking upstream data or using document.write: %d %s", wRefreshShell.Code, wRefreshShell.Body.String())
	}
	wRefresh := doReq(http.MethodPost, "/app-preview/_cand/cand-v1/_attach", map[string]any{"path": "/exam"}, nil, map[string]string{
		previewSessionHeader: yimoPreviewSID,
	})
	if wRefresh.Code != http.StatusOK || !strings.Contains(wRefresh.Body.String(), "伊默提交了超过十个汉字的真实简答题答案") {
		t.Fatalf("refresh /exam lost session/data: %d %s", wRefresh.Code, wRefresh.Body.String())
	}

	// 6. Per-user isolation & self-only reset: Suning gets her OWN session on cand-v1; Yimo resetting MUST NOT disturb Suning!
	wSuningLaunch := doReq(http.MethodPost, "/api/webuddy/preview/candidates/cand-v1/launch", map[string]any{
		"projectId": "proj-wexam",
		"entryPath": "/login",
	}, suningCookie, nil)
	if wSuningLaunch.Code != http.StatusOK {
		t.Fatalf("Suning launch existing cand-v1 failed: %d %s", wSuningLaunch.Code, wSuningLaunch.Body.String())
	}
	var suningDTO candidatePreviewStatusDTO
	_ = json.Unmarshal(wSuningLaunch.Body.Bytes(), &suningDTO)
	wSuningAuth := doReq(http.MethodGet, suningDTO.AuthBootstrapURL, nil, nil, nil)
	suningPreviewSID := wSuningAuth.Header().Get(previewSessionHeader)
	if suningPreviewSID == "" || suningPreviewSID == yimoPreviewSID {
		t.Fatalf("Suning must get a distinct user-bound preview session: %q vs %q", suningPreviewSID, yimoPreviewSID)
	}
	_ = doReq(http.MethodPost, "/app-preview/_cand/cand-v1/api/login", map[string]any{"username": "suning"}, nil, map[string]string{previewSessionHeader: suningPreviewSID})
	_ = doReq(http.MethodPost, "/app-preview/_cand/cand-v1/api/attempts/1/submit", map[string]any{"answer": "苏宁独立复核答案内容超过十个字"}, nil, map[string]string{previewSessionHeader: suningPreviewSID})

	// Yimo resets her own preview session/data.
	wReset := doReq(http.MethodPost, "/app-preview/_cand/cand-v1/_reset", nil, nil, map[string]string{previewSessionHeader: yimoPreviewSID})
	if wReset.Code != http.StatusOK {
		t.Fatalf("Yimo _reset failed: %d %s", wReset.Code, wReset.Body.String())
	}
	// After Yimo's reset, Yimo's /exam is cleared (unauthenticated), while Suning's /result STILL has Suning's answer!
	wYimoAfterReset := doReq(http.MethodPost, "/app-preview/_cand/cand-v1/_attach", map[string]any{"path": "/exam"}, nil, map[string]string{previewSessionHeader: yimoPreviewSID})
	if !strings.Contains(wYimoAfterReset.Body.String(), "unauthenticated-exam") {
		t.Fatalf("expected Yimo's session to be reset, got: %s", wYimoAfterReset.Body.String())
	}
	wSuningAfterYimoReset := doReq(http.MethodPost, "/app-preview/_cand/cand-v1/_attach", map[string]any{"path": "/result"}, nil, map[string]string{previewSessionHeader: suningPreviewSID})
	if !strings.Contains(wSuningAfterYimoReset.Body.String(), "苏宁独立复核答案内容超过十个字") {
		t.Fatalf("Yimo's reset MUST NOT disturb Suning's isolated preview data: %s", wSuningAfterYimoReset.Body.String())
	}

	// 7. 1-active-preview queue limit (16GB device): launching cand-v2 while cand-v1 is active MUST queue (202) and NOT kill cand-v1!
	wLaunchV2 := doReq(http.MethodPost, "/api/webuddy/preview/candidates/cand-v2/launch", map[string]any{
		"projectId":     "proj-wexam",
		"entryPath":     "/login",
		"upstreamUrl":   wexamUpstream.URL,
		"upstreamHttps": true,
	}, adminCookie, nil)
	if wLaunchV2.Code != http.StatusAccepted {
		t.Fatalf("expected 202 queued when 1 active preview is busy, got %d %s", wLaunchV2.Code, wLaunchV2.Body.String())
	}
	var v2DTO candidatePreviewStatusDTO
	_ = json.Unmarshal(wLaunchV2.Body.Bytes(), &v2DTO)
	if !v2DTO.Queued || v2DTO.QueuePosition != 1 || v2DTO.ActiveCandidateID != "cand-v1" {
		t.Fatalf("unexpected queue DTO: %+v", v2DTO)
	}
	// Verify cand-v1 is STILL alive and Suning can keep using it uninterrupted!
	wSuningStillWorks := doReq(http.MethodPost, "/app-preview/_cand/cand-v1/_attach", map[string]any{"path": "/result"}, nil, map[string]string{previewSessionHeader: suningPreviewSID})
	if wSuningStillWorks.Code != http.StatusOK || !strings.Contains(wSuningStillWorks.Body.String(), "苏宁独立复核答案内容超过十个字") {
		t.Fatalf("queuing cand-v2 MUST NOT kill active cand-v1: %d %s", wSuningStillWorks.Code, wSuningStillWorks.Body.String())
	}

	// Stop cand-v1 -> preserves snapshot, reports cand-v2 as nextQueued, and now cand-v2 can launch!
	wStopV1 := doReq(http.MethodPost, "/api/webuddy/preview/candidates/cand-v1/stop", nil, adminCookie, nil)
	if wStopV1.Code != http.StatusOK || !strings.Contains(wStopV1.Body.String(), `"snapshotPreserved":true`) || !strings.Contains(wStopV1.Body.String(), `"nextQueued":"cand-v2"`) {
		t.Fatalf("stop cand-v1 unexpected response: %d %s", wStopV1.Code, wStopV1.Body.String())
	}
	wLaunchV2Now := doReq(http.MethodPost, "/api/webuddy/preview/candidates/cand-v2/launch", map[string]any{
		"projectId":     "proj-wexam",
		"entryPath":     "/login",
		"upstreamUrl":   wexamUpstream.URL,
		"upstreamHttps": true,
	}, adminCookie, nil)
	if wLaunchV2Now.Code != http.StatusOK {
		t.Fatalf("expected cand-v2 to launch cleanly after cand-v1 stopped, got %d %s", wLaunchV2Now.Code, wLaunchV2Now.Body.String())
	}
	// Verify cand-v1 snapshot is still marked preserved in status!
	wV1Status := doReq(http.MethodGet, "/api/webuddy/preview/candidates/cand-v1/status?projectId="+url.QueryEscape("proj-wexam"), nil, adminCookie, nil)
	if wV1Status.Code != http.StatusOK || !strings.Contains(wV1Status.Body.String(), `"snapshotPreserved":true`) {
		t.Fatalf("expected cand-v1 snapshotPreserved=true after stop: %d %s", wV1Status.Code, wV1Status.Body.String())
	}
}

func TestPreviewStaticNavigationAndWExamAutoSeed(t *testing.T) {
	prefix := "/app-preview/_cand/cand-v1"

	loginJS := `if (me) { location.assign(destination(me)); } else { window.location.replace(buildNext(user, '/')); }`
	if got := rewriteJSRootNavStatic(loginJS, prefix); !strings.Contains(got, "Object(globalThis.__wbLocOf ? globalThis.__wbLocOf(location) : location).assign(destination(me))") || !strings.Contains(got, "Object(globalThis.__wbLocOf ? globalThis.__wbLocOf(window.location) : window.location).replace(buildNext(user, '/'))") {
		t.Fatalf("dynamic navigation missing: %s", got)
	}
	// Static template literal still rewrites directly without double-wrapping.
	tplJS := "location.replace(`/result?id=${id}`);"
	rewrittenTpl := rewriteJSRootNavStatic(tplJS, prefix)
	if rewrittenTpl != "location.replace(`/app-preview/_cand/cand-v1/result?id=${id}`);" {
		t.Fatalf("unexpected static template literal rewrite: %s", rewrittenTpl)
	}
	// Candidate preview shim exposes window.__wbPrevRw.
	shim := buildCandidatePreviewShim("cand-v1", prefix, "sid-1")
	if !strings.Contains(shim, "window.__wbPrevRw = rw;") {
		t.Fatalf("expected shim to expose window.__wbPrevRw, got:\n%s", shim)
	}

	// 2. macOS WKWebView origin wails://wails is accepted by isAuthorizedPreviewOrigin and included in frame-ancestors.
	if !isAuthorizedPreviewOrigin("wails://wails", "127.0.0.1:8080") {
		t.Fatal("expected wails://wails to be authorized preview origin")
	}
	if !strings.Contains(authorizedPreviewFrameAncestors(), "wails://wails") {
		t.Fatalf("expected wails://wails in frame-ancestors, got %q", authorizedPreviewFrameAncestors())
	}

	// 3. Auto-seed WExam DATA_DIR via scripts/seed_demo.js when exam.db does not exist yet.
	tmp := t.TempDir()
	snapDir := filepath.Join(tmp, "snap")
	dataDir := filepath.Join(tmp, "data")
	if err := os.MkdirAll(filepath.Join(snapDir, "scripts"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(snapDir, "node_modules"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		t.Fatal(err)
	}
	pkgJSON := `{"name":"wexam-seed-test","scripts":{"start":"node server.js"}}`
	if err := os.WriteFile(filepath.Join(snapDir, "package.json"), []byte(pkgJSON), 0o644); err != nil {
		t.Fatal(err)
	}
	seedJS := `const fs=require('fs'),path=require('path'); fs.writeFileSync(path.join(process.env.DATA_DIR,'exam.db'),'SEEDED_DEMO_OK');`
	if err := os.WriteFile(filepath.Join(snapDir, "scripts", "seed_demo.js"), []byte(seedJS), 0o644); err != nil {
		t.Fatal(err)
	}
	serverJS := `const http=require('http'); http.createServer((req,res)=>res.end('ok')).listen(Number(process.env.PORT),'127.0.0.1');`
	if err := os.WriteFile(filepath.Join(snapDir, "server.js"), []byte(serverJS), 0o644); err != nil {
		t.Fatal(err)
	}

	mgr := newCandidatePreviewManager()
	inst := &candidatePreviewInstance{
		CandidateID: "cand-seed-test",
		SnapshotDir: snapDir,
		DataRootDir: dataDir,
	}
	if err := mgr.startIsolatedNodeOrStaticProcess(context.Background(), inst, ""); err != nil {
		t.Fatalf("startIsolatedNodeOrStaticProcess failed: %v", err)
	}
	defer inst.stopProcessPreserveSnapshot()

	seededBytes, err := os.ReadFile(filepath.Join(dataDir, "exam.db"))
	if err != nil || string(seededBytes) != "SEEDED_DEMO_OK" {
		t.Fatalf("expected scripts/seed_demo.js to seed DATA_DIR/exam.db automatically: err=%v content=%q logs=%v", err, string(seededBytes), inst.snapshotLogs())
	}

	// 4. WEBUDDY_PREVIEW_NODE_MODULES_DIR env fallback symlinks prebuilt node_modules when sourceRepoPath is empty.
	fallbackNM := filepath.Join(tmp, "prebuilt_nm")
	if err := os.MkdirAll(filepath.Join(fallbackNM, "dummy-mod"), 0o755); err != nil {
		t.Fatal(err)
	}
	snapDir2 := filepath.Join(tmp, "snap2")
	dataDir2 := filepath.Join(tmp, "data2")
	_ = os.MkdirAll(snapDir2, 0o755)
	_ = os.MkdirAll(dataDir2, 0o755)
	_ = os.WriteFile(filepath.Join(snapDir2, "package.json"), []byte(pkgJSON), 0o644)
	_ = os.WriteFile(filepath.Join(snapDir2, "server.js"), []byte(serverJS), 0o644)
	t.Setenv("WEBUDDY_PREVIEW_NODE_MODULES_DIR", fallbackNM)

	inst2 := &candidatePreviewInstance{
		CandidateID: "cand-nm-fallback",
		SnapshotDir: snapDir2,
		DataRootDir: dataDir2,
	}
	if err := mgr.startIsolatedNodeOrStaticProcess(context.Background(), inst2, ""); err != nil {
		t.Fatalf("startIsolatedNodeOrStaticProcess with WEBUDDY_PREVIEW_NODE_MODULES_DIR failed: %v", err)
	}
	defer inst2.stopProcessPreserveSnapshot()
	if target, err := os.Readlink(filepath.Join(snapDir2, "node_modules")); err != nil || target != fallbackNM {
		t.Fatalf("expected node_modules symlink to %s, got target=%q err=%v", fallbackNM, target, err)
	}
}

// TestPreviewNativeRedirectSession_DeferScriptsDOMContentLoadedAndUserIsolation proves Item 3 end-to-end:
//   - GET /app-preview/_cand/:cid/_auth?code=...&next=... atomically consumes single-use code and returns 302
//     to /app-preview/_s/<ephemeralSid>/<next> (preserving query params, rejecting open redirects & code replays,
//     ZERO document.open/write/close).
//   - Native HTTP requests on /app-preview/_s/:sid and /app-preview/_s/:sid/*path across GET/HEAD/POST/PUT/PATCH/DELETE/OPTIONS
//     serve genuine HTML with <base>, <script defer>, ES module imports, <form action>, DOMContentLoaded, fetch, XHR,
//     location.assign/replace, backtick template literals, and HTTP 302 Location redirects rewritten to /app-preview/_s/<sid>/...
//   - Server-side per-user CookieJar captures & replays Secure/HttpOnly/SameSite=Lax cookies with ZERO browser cookies.
//   - POST /api/webuddy/preview/candidates/:cid/reset invalidates ONLY that user's _s/<sid> (410 Gone) + upstream cookies
//     without kicking other users (Suning keeps working uninterrupted!).
//   - Expired, revoked, unknown sessions and stopped candidates return clean 401/410 with safe CSP & no X-Frame-Options.
func TestPreviewNativeRedirectSession_DeferScriptsDOMContentLoadedAndUserIsolation(t *testing.T) {
	t.Setenv("AGENTFLOW_AUTH_REQUIRED", "1")
	t.Setenv("AGENTFLOW_SESSION_SECRET", "preview-native-redirect-secret")
	t.Setenv("WEBUDDY_SIGNUP_ENABLED", "1")

	origTenantStore := defaultTenantStore
	defaultTenantStore = &tenantStore{path: filepath.Join(t.TempDir(), "tenants.json")}
	t.Cleanup(func() { defaultTenantStore = origTenantStore })

	origMgr := defaultCandidatePreviewMgr
	mgr := newCandidatePreviewManager()
	mgr.maxActive = 2
	mgr.rootDir = t.TempDir()
	defaultCandidatePreviewMgr = mgr
	t.Cleanup(func() { defaultCandidatePreviewMgr = origMgr })

	var upMu sync.Mutex
	savedBySession := map[string]string{}
	methodsSeen := map[string]bool{}
	seq := 0
	var upstreamURL string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upMu.Lock()
		methodsSeen[r.Method+" "+r.URL.Path] = true
		upMu.Unlock()

		w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self' 'unsafe-inline'; object-src 'none'; frame-ancestors 'self'")
		w.Header().Set("X-Frame-Options", "DENY")

		if r.Method == http.MethodPost || r.Method == http.MethodPut || r.Method == http.MethodPatch || r.Method == http.MethodDelete {
			if got, want := r.Header.Get("Origin"), "https://"+r.Host; got != want {
				w.WriteHeader(http.StatusForbidden)
				_, _ = w.Write([]byte(`{"code":"CSRF_ORIGIN_MISMATCH"}`))
				return
			}
		}

		switch r.URL.Path {
		case "/", "/login":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte(`<!doctype html><html><head data-app="wexam"><base href="/"><title>WExam</title><link rel="stylesheet" href="/css/main.css"><script defer src="/js/login.js"></script><script type="module" src="/js/mod.js"></script></head><body><form method="POST" action="/login-submit"><button type="submit">Go</button></form><a href="/exam">Exam</a><script>document.addEventListener('DOMContentLoaded',function(){fetch('/api/me');});</script></body></html>`))
		case "/js/login.js":
			w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
			_, _ = w.Write([]byte("document.addEventListener('DOMContentLoaded', () => {\n  fetch('/api/login', { method: 'POST' });\n  fetch(`/api/attempts/${attemptId}/submit`, { method: 'POST' });\n  const x = new XMLHttpRequest(); x.open('PATCH', '/api/draft');\n  location.assign(nextTarget);\n  location.replace(`/result?id=${attemptId}`);\n});\n"))
		case "/js/mod.js":
			w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
			_, _ = w.Write([]byte("import { boot } from '/js/helper.js';\nimport '/js/poly.js';\nconst lazy = () => import(`/js/${page}.js`);\nboot(lazy);\n"))
		case "/login-submit":
			if !strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https") {
				http.Error(w, "https required", http.StatusBadRequest)
				return
			}
			upMu.Lock()
			seq++
			sval := fmt.Sprintf("wexam-native-%d", seq)
			upMu.Unlock()
			http.SetCookie(w, &http.Cookie{Name: "exam_session", Value: sval, Path: "/", HttpOnly: true, Secure: true, SameSite: http.SameSiteLaxMode})
			http.SetCookie(w, &http.Cookie{Name: "exam_session.sig", Value: "sig-" + sval, Path: "/", HttpOnly: true, Secure: true, SameSite: http.SameSiteLaxMode})
			w.Header().Set("Location", "/exam?from=form")
			w.WriteHeader(http.StatusFound)
		case "/abs-redirect":
			w.Header().Set("Location", upstreamURL+"/exam?from=abs#top")
			w.WriteHeader(http.StatusFound)
		case "/exam":
			ck, err1 := r.Cookie("exam_session")
			sig, err2 := r.Cookie("exam_session.sig")
			if err1 != nil || err2 != nil || sig.Value != "sig-"+ck.Value {
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				_, _ = w.Write([]byte(`<!doctype html><html><head></head><body>unauthenticated</body></html>`))
				return
			}
			upMu.Lock()
			ans := savedBySession[ck.Value]
			upMu.Unlock()
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte(fmt.Sprintf(`<!doctype html><html><head><script defer src="/js/login.js"></script></head><body><div id="sess">%s</div><div id="ans">%s</div><div id="q">%s</div></body></html>`, ck.Value, ans, r.URL.RawQuery)))
		case "/api/draft":
			ck, err := r.Cookie("exam_session")
			if err != nil {
				http.Error(w, `{"error":"unauthorized"}`, http.StatusUnauthorized)
				return
			}
			var body struct {
				Answer string `json:"answer"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			upMu.Lock()
			savedBySession[ck.Value] = r.Method + ":" + body.Answer
			upMu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true,"method":"` + r.Method + `"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()
	upstreamURL = upstream.URL

	store, err := repo.OpenTest()
	if err != nil {
		t.Fatalf("OpenTest: %v", err)
	}
	defer store.Close()
	srv := New(store, engine.New(store, runtime.NewManager(filepath.Join(t.TempDir(), "workspaces"))), tracker.NewService(), "", "")

	doReq := func(method, path string, body any, ck *http.Cookie, headers map[string]string) *httptest.ResponseRecorder {
		var buf bytes.Buffer
		if body != nil {
			_ = json.NewEncoder(&buf).Encode(body)
		}
		req := httptest.NewRequest(method, "http://127.0.0.1:8080"+path, &buf)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		if ck != nil {
			req.AddCookie(ck)
		}
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, req)
		return w
	}

	reg := func(login, name string) (domain.User, *http.Cookie) {
		w := doReq(http.MethodPost, "/api/auth/register", map[string]any{"login": login, "password": "Passw0rd1!", "name": name}, nil, map[string]string{"Origin": "http://127.0.0.1:8080"})
		if w.Code != http.StatusOK {
			t.Fatalf("register %s: %d %s", login, w.Code, w.Body.String())
		}
		var out struct {
			User domain.User `json:"user"`
		}
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		for _, ck := range w.Result().Cookies() {
			if ck.Name == authCookieName {
				return out.User, ck
			}
		}
		t.Fatalf("missing cookie for %s", login)
		return domain.User{}, nil
	}

	yimo, yimoCk := reg("yimo", "伊默")
	suning, suningCk := reg("suning", "苏宁")
	_ = doReq(http.MethodPost, "/api/tenants/"+DefaultTenantID+"/members", map[string]any{"loginName": suning.LoginName, "role": "member"}, yimoCk, map[string]string{"Origin": "http://127.0.0.1:8080"})
	_ = store.PutProject(domain.Project{
		ID:      "proj-wexam",
		Name:    "WExam",
		OwnerID: yimo.ID,
		Members: []domain.ProjectMember{{UserID: suning.ID, Role: "member"}},
	})
	_ = defaultTenantStore.bindProjectTenant("proj-wexam", DefaultTenantID)

	// 1. Launch cand-native for Yimo.
	wLaunch := doReq(http.MethodPost, "/api/webuddy/preview/candidates/cand-native/launch", map[string]any{
		"projectId":     "proj-wexam",
		"entryPath":     "/login",
		"upstreamUrl":   upstream.URL,
		"upstreamHttps": true,
	}, yimoCk, map[string]string{"Origin": "http://127.0.0.1:8080"})
	if wLaunch.Code != http.StatusOK {
		t.Fatalf("launch failed: %d %s", wLaunch.Code, wLaunch.Body.String())
	}
	var launchDTO candidatePreviewStatusDTO
	_ = json.Unmarshal(wLaunch.Body.Bytes(), &launchDTO)

	// 2. Native HTTP 302 redirect on /_auth?code=...&next=/exam?tab=2&extra=1 (preserves query params, no code in target!).
	authURLWithNext := launchDTO.AuthBootstrapURL + "&next=" + url.QueryEscape("/exam?tab=2") + "&extra=1"
	wAuth := doReq(http.MethodGet, authURLWithNext, nil, nil, nil)
	if wAuth.Code != http.StatusFound {
		t.Fatalf("expected 302 from _auth, got %d %s", wAuth.Code, wAuth.Body.String())
	}
	if rp := wAuth.Header().Get("Referrer-Policy"); rp != "no-referrer" {
		t.Fatalf("expected _auth 302 to keep Referrer-Policy: no-referrer so ?code= never leaks, got %q", rp)
	}
	yimoLoc := wAuth.Header().Get("Location")
	if !strings.HasPrefix(yimoLoc, "/app-preview/_s/") || !strings.Contains(yimoLoc, "/exam?") || !strings.Contains(yimoLoc, "tab=2") || !strings.Contains(yimoLoc, "extra=1") || strings.Contains(yimoLoc, "code=") {
		t.Fatalf("unexpected _auth redirect Location: %q", yimoLoc)
	}
	if strings.Contains(wAuth.Body.String(), "document.open") || strings.Contains(wAuth.Body.String(), "document.write") {
		t.Fatalf("_auth response must never contain document.open/write: %s", wAuth.Body.String())
	}
	// Single-use code replay rejected with 401.
	if wReplay := doReq(http.MethodGet, launchDTO.AuthBootstrapURL, nil, nil, nil); wReplay.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 on replayed code, got %d", wReplay.Code)
	}

	// Extract ephemeral sid from Location: /app-preview/_s/<sid>/exam?...
	yimoSID := strings.Split(strings.TrimPrefix(yimoLoc, "/app-preview/_s/"), "/")[0]
	yimoBase := "/app-preview/_s/" + yimoSID

	// 2b. Open-redirect guard on next=https://evil.example falls back safely to entryPath (/login).
	wLaunch2 := doReq(http.MethodPost, "/api/webuddy/preview/candidates/cand-native/launch", map[string]any{
		"projectId": "proj-wexam",
		"entryPath": "/login",
	}, suningCk, map[string]string{"Origin": "http://127.0.0.1:8080"})
	var suningLaunch candidatePreviewStatusDTO
	_ = json.Unmarshal(wLaunch2.Body.Bytes(), &suningLaunch)
	wSuningAuth := doReq(http.MethodGet, suningLaunch.AuthBootstrapURL+"&next="+url.QueryEscape("https://evil.example/steal"), nil, nil, nil)
	if wSuningAuth.Code != http.StatusFound {
		t.Fatalf("suning _auth failed: %d", wSuningAuth.Code)
	}
	suningLoc := wSuningAuth.Header().Get("Location")
	if !strings.HasPrefix(suningLoc, "/app-preview/_s/") || !strings.HasSuffix(suningLoc, "/login") || strings.Contains(suningLoc, "evil.example") {
		t.Fatalf("open redirect not blocked in next param: %q", suningLoc)
	}
	suningSID := strings.Split(strings.TrimPrefix(suningLoc, "/app-preview/_s/"), "/")[0]
	suningBase := "/app-preview/_s/" + suningSID

	// 3. Bare /app-preview/_s/<sid> redirects cleanly to trailing slash /app-preview/_s/<sid>/
	wBare := doReq(http.MethodGet, yimoBase+"?v=1", nil, nil, nil)
	if wBare.Code != http.StatusFound || wBare.Header().Get("Location") != yimoBase+"/?v=1" {
		t.Fatalf("expected bare _s/<sid> redirect to trailing slash, got %d loc=%q", wBare.Code, wBare.Header().Get("Location"))
	}

	// 4. Native GET HTML load: verifies <base>, <script defer>, ES module, <form action>, DOMContentLoaded,
	//    fetch, safe frame-ancestors, stripped X-Frame-Options, and ZERO document.write!
	wLoginPage := doReq(http.MethodGet, yimoBase+"/login", nil, nil, map[string]string{"Accept": "text/html"})
	if wLoginPage.Code != http.StatusOK {
		t.Fatalf("GET %s/login failed: %d %s", yimoBase, wLoginPage.Code, wLoginPage.Body.String())
	}
	loginHTML := wLoginPage.Body.String()
	for _, want := range []string{
		`<base href="` + yimoBase + `/">`,
		`href="` + yimoBase + `/css/main.css"`,
		`<script defer src="` + yimoBase + `/js/login.js"></script>`,
		`<script type="module" src="` + yimoBase + `/js/mod.js"></script>`,
		`<form method="POST" action="` + yimoBase + `/login-submit">`,
		`<a href="` + yimoBase + `/exam">`,
		`DOMContentLoaded`,
		`window.__wbPrevRw = rw;`,
		`fetch('` + yimoBase + `/api/me')`,
	} {
		if !strings.Contains(loginHTML, want) {
			t.Fatalf("rewritten native HTML missing %q\nHTML:\n%s", want, loginHTML)
		}
	}
	if strings.Contains(loginHTML, "document.write") || strings.Contains(loginHTML, "document.open") {
		t.Fatalf("native HTML must never contain document.open/write")
	}
	if wLoginPage.Header().Get("X-Frame-Options") != "" {
		t.Fatalf("X-Frame-Options must be stripped, got %q", wLoginPage.Header().Get("X-Frame-Options"))
	}
	csp := wLoginPage.Header().Get("Content-Security-Policy")
	if !strings.Contains(csp, "wails://wails") || !strings.Contains(csp, "wails://wails.localhost") || !strings.Contains(csp, "http://127.0.0.1:*") || !strings.Contains(csp, "object-src 'none'") {
		t.Fatalf("unexpected CSP header: %q", csp)
	}
	if len(wLoginPage.Header().Values("Cache-Control")) != 1 || len(wLoginPage.Header().Values("Referrer-Policy")) != 1 {
		t.Fatalf("duplicate security headers detected: cache=%v ref=%v", wLoginPage.Header().Values("Cache-Control"), wLoginPage.Header().Values("Referrer-Policy"))
	}
	if rp := wLoginPage.Header().Get("Referrer-Policy"); rp != "same-origin" {
		t.Fatalf("proxied /app-preview/_s/ document MUST emit Referrer-Policy: same-origin (never no-referrer, which forces Origin: null on form POST), got %q", rp)
	}

	// 5. External deferred JS & ES module JS rewriting (fetch, template literal, XHR.open, location.assign/replace, ES import).
	wJS := doReq(http.MethodGet, yimoBase+"/js/login.js", nil, nil, nil)
	if wJS.Code != http.StatusOK {
		t.Fatalf("GET login.js failed: %d", wJS.Code)
	}
	for _, want := range []string{
		"fetch('" + yimoBase + "/api/login'",
		"fetch(`" + yimoBase + "/api/attempts/${attemptId}/submit`",
		"x.open('PATCH', '" + yimoBase + "/api/draft')",
		"Object(globalThis.__wbLocOf ? globalThis.__wbLocOf(location) : location).assign(nextTarget)",
		"location.replace(`" + yimoBase + "/result?id=${attemptId}`)",
	} {
		if !strings.Contains(wJS.Body.String(), want) {
			t.Fatalf("rewritten login.js missing %q\nJS:\n%s", want, wJS.Body.String())
		}
	}
	wMod := doReq(http.MethodGet, yimoBase+"/js/mod.js", nil, nil, nil)
	if wMod.Code != http.StatusOK {
		t.Fatalf("GET mod.js failed: %d", wMod.Code)
	}
	for _, want := range []string{
		"from '" + yimoBase + "/js/helper.js'",
		"import '" + yimoBase + "/js/poly.js'",
		"import(`" + yimoBase + "/js/${page}.js`)",
	} {
		if !strings.Contains(wMod.Body.String(), want) {
			t.Fatalf("rewritten mod.js missing %q\nJS:\n%s", want, wMod.Body.String())
		}
	}

	// 6. Native form POST login -> 302 Location rewritten to /app-preview/_s/<sid>/exam?from=form,
	//    upstream Secure/HttpOnly/SameSite=Lax cookies stored server-side & stripped from browser!
	wFormPost := doReq(http.MethodPost, yimoBase+"/login-submit", nil, nil, map[string]string{"Origin": "http://127.0.0.1:17390"})
	if wFormPost.Code != http.StatusFound || wFormPost.Header().Get("Location") != yimoBase+"/exam?from=form" {
		t.Fatalf("expected 302 to %s/exam?from=form, got %d loc=%q body=%s", yimoBase, wFormPost.Code, wFormPost.Header().Get("Location"), wFormPost.Body.String())
	}
	if len(wFormPost.Result().Cookies()) != 0 {
		t.Fatalf("upstream Set-Cookie leaked to browser: %+v", wFormPost.Result().Cookies())
	}
	// Upstream absolute Location redirect (http://127.0.0.1:<port>/exam?from=abs#top) also rewrites into _s/<sid>!
	wAbsRedir := doReq(http.MethodGet, yimoBase+"/abs-redirect", nil, nil, nil)
	if wAbsRedir.Code != http.StatusFound || wAbsRedir.Header().Get("Location") != yimoBase+"/exam?from=abs#top" {
		t.Fatalf("expected rewritten absolute Location, got %d loc=%q", wAbsRedir.Code, wAbsRedir.Header().Get("Location"))
	}

	// 7. All HTTP methods (HEAD, OPTIONS, PUT, PATCH, DELETE) + CSRF guard on /app-preview/_s/<sid>/*
	if wHead := doReq(http.MethodHead, yimoBase+"/exam", nil, nil, nil); wHead.Code != http.StatusOK {
		t.Fatalf("HEAD /exam failed: %d", wHead.Code)
	}
	wOpt := doReq(http.MethodOptions, yimoBase+"/api/draft", nil, nil, map[string]string{"Origin": "wails://wails"})
	if wOpt.Code != http.StatusNoContent || wOpt.Header().Get("Access-Control-Allow-Origin") != "wails://wails" {
		t.Fatalf("OPTIONS with wails://wails failed: %d acao=%q", wOpt.Code, wOpt.Header().Get("Access-Control-Allow-Origin"))
	}
	if wEvil := doReq(http.MethodPost, yimoBase+"/api/draft", map[string]any{"answer": "csrf"}, nil, map[string]string{"Origin": "https://evil.attacker"}); wEvil.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for cross-origin POST on _s, got %d", wEvil.Code)
	}
	for _, m := range []string{http.MethodPut, http.MethodPatch, http.MethodDelete} {
		wMut := doReq(m, yimoBase+"/api/draft", map[string]any{"answer": "yimo-" + m}, nil, map[string]string{"Origin": "wails://wails"})
		if wMut.Code != http.StatusOK {
			t.Fatalf("%s /api/draft failed: %d %s", m, wMut.Code, wMut.Body.String())
		}
	}
	// Verify native GET /exam sees Yimo's saved state with ZERO browser cookies!
	wYimoExam := doReq(http.MethodGet, yimoBase+"/exam?check=1", nil, nil, nil)
	if wYimoExam.Code != http.StatusOK || !strings.Contains(wYimoExam.Body.String(), "DELETE:yimo-DELETE") || !strings.Contains(wYimoExam.Body.String(), "check=1") {
		t.Fatalf("Yimo native GET /exam did not preserve session state/query: %d %s", wYimoExam.Code, wYimoExam.Body.String())
	}

	// 8. Suning logs in & saves her own answer on the same candidate (complete isolation from Yimo!).
	if wSLogin := doReq(http.MethodPost, suningBase+"/login-submit", nil, nil, map[string]string{"Origin": "http://127.0.0.1:17390"}); wSLogin.Code != http.StatusFound {
		t.Fatalf("Suning login-submit failed: %d", wSLogin.Code)
	}
	if wSDraft := doReq(http.MethodPut, suningBase+"/api/draft", map[string]any{"answer": "suning-isolated-ok"}, nil, map[string]string{"Origin": "http://127.0.0.1:17390"}); wSDraft.Code != http.StatusOK {
		t.Fatalf("Suning PUT /api/draft failed: %d", wSDraft.Code)
	}

	// 9. Yimo calls POST /api/webuddy/preview/candidates/cand-native/reset ->
	//    invalidates ONLY Yimo's _s/<yimoSID> (410 Gone) + clears cookies, WITHOUT disturbing Suning!
	wReset := doReq(http.MethodPost, "/api/webuddy/preview/candidates/cand-native/reset", nil, yimoCk, map[string]string{"Origin": "http://127.0.0.1:8080"})
	if wReset.Code != http.StatusOK {
		t.Fatalf("Yimo candidate reset failed: %d %s", wReset.Code, wReset.Body.String())
	}
	wYimoAfterReset := doReq(http.MethodGet, yimoBase+"/exam", nil, nil, map[string]string{"Accept": "text/html"})
	if wYimoAfterReset.Code != http.StatusGone {
		t.Fatalf("expected 410 Gone for Yimo's invalidated _s/<sid> after reset, got %d %s", wYimoAfterReset.Code, wYimoAfterReset.Body.String())
	}
	wSuningAfterReset := doReq(http.MethodGet, suningBase+"/exam", nil, nil, nil)
	if wSuningAfterReset.Code != http.StatusOK || !strings.Contains(wSuningAfterReset.Body.String(), "PUT:suning-isolated-ok") {
		t.Fatalf("Yimo reset MUST NOT disturb Suning's _s/<sid> session: %d %s", wSuningAfterReset.Code, wSuningAfterReset.Body.String())
	}

	// 10. Negative security & lifecycle checks: unknown sid -> 401, expired sid -> 410,
	//     in-preview _s/<sid>/_reset -> 410 (self-only), forbidden ?token= -> 400, stopped candidate -> 410.
	if wUnknown := doReq(http.MethodGet, "/app-preview/_s/nonexistent-sid/exam", nil, nil, nil); wUnknown.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for unknown _s sid, got %d", wUnknown.Code)
	}
	// Mint a third session for Yimo, expire it on the server, and verify 410 Gone.
	wLaunchExp := doReq(http.MethodPost, "/api/webuddy/preview/candidates/cand-native/launch", map[string]any{
		"projectId": "proj-wexam",
		"entryPath": "/login",
	}, yimoCk, map[string]string{"Origin": "http://127.0.0.1:8080"})
	var expDTO candidatePreviewStatusDTO
	_ = json.Unmarshal(wLaunchExp.Body.Bytes(), &expDTO)
	wExpAuth := doReq(http.MethodGet, expDTO.AuthBootstrapURL, nil, nil, nil)
	expSID := strings.Split(strings.TrimPrefix(wExpAuth.Header().Get("Location"), "/app-preview/_s/"), "/")[0]
	mgr.mu.Lock()
	if s := mgr.sessions[expSID]; s != nil {
		s.ExpiresAt = s.ExpiresAt.Add(-2 * previewSessionTTL)
	}
	mgr.mu.Unlock()
	if wExpired := doReq(http.MethodGet, "/app-preview/_s/"+expSID+"/exam", nil, nil, map[string]string{"Accept": "text/html"}); wExpired.Code != http.StatusGone {
		t.Fatalf("expected 410 Gone for expired _s sid, got %d %s", wExpired.Code, wExpired.Body.String())
	}
	// Mint a fourth session for Yimo and call in-preview POST /app-preview/_s/<sid>/_reset -> invalidates ONLY Yimo, Suning intact!
	wLaunchRst := doReq(http.MethodPost, "/api/webuddy/preview/candidates/cand-native/launch", map[string]any{
		"projectId": "proj-wexam",
		"entryPath": "/login",
	}, yimoCk, map[string]string{"Origin": "http://127.0.0.1:8080"})
	var rstDTO candidatePreviewStatusDTO
	_ = json.Unmarshal(wLaunchRst.Body.Bytes(), &rstDTO)
	wRstAuth := doReq(http.MethodGet, rstDTO.AuthBootstrapURL, nil, nil, nil)
	rstSID := strings.Split(strings.TrimPrefix(wRstAuth.Header().Get("Location"), "/app-preview/_s/"), "/")[0]
	if wInRst := doReq(http.MethodPost, "/app-preview/_s/"+rstSID+"/_reset", nil, nil, map[string]string{"Origin": "http://127.0.0.1:17390"}); wInRst.Code != http.StatusOK {
		t.Fatalf("in-preview _s/_reset failed: %d %s", wInRst.Code, wInRst.Body.String())
	}
	if wAfterInRst := doReq(http.MethodGet, "/app-preview/_s/"+rstSID+"/exam", nil, nil, nil); wAfterInRst.Code != http.StatusGone {
		t.Fatalf("expected 410 Gone after in-preview _s/_reset, got %d", wAfterInRst.Code)
	}
	if wSuningStill := doReq(http.MethodGet, suningBase+"/exam", nil, nil, nil); wSuningStill.Code != http.StatusOK || !strings.Contains(wSuningStill.Body.String(), "PUT:suning-isolated-ok") {
		t.Fatalf("in-preview _s/_reset by Yimo must not affect Suning: %d %s", wSuningStill.Code, wSuningStill.Body.String())
	}
	if wBadQ := doReq(http.MethodGet, suningBase+"/exam?token=leak", nil, nil, nil); wBadQ.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for forbidden ?token= on _s, got %d", wBadQ.Code)
	}
	if wStop := doReq(http.MethodPost, "/api/webuddy/preview/candidates/cand-native/stop", nil, yimoCk, map[string]string{"Origin": "http://127.0.0.1:8080"}); wStop.Code != http.StatusOK {
		t.Fatalf("stop candidate failed: %d", wStop.Code)
	}
	if wStopped := doReq(http.MethodGet, suningBase+"/exam", nil, nil, nil); wStopped.Code != http.StatusGone {
		t.Fatalf("expected 410 Gone for _s/<sid> after candidate stopped, got %d %s", wStopped.Code, wStopped.Body.String())
	}
}

func TestPreviewCandidateHotfix_CleanEnvClip_ForbidStaleFallback_DefaultQuickPaths(t *testing.T) {
	// --- (a) Point 1a: slices.Clip(cleanEnv) isolates cmd.Env PORT from seedCmd.Env ---
	// Pad os.Environ() until an unclipped cleanEnv slice has >= 16 spare capacity slots,
	// which without slices.Clip deterministically causes seedCmd.Env = append(cleanEnv, "DATA_DIR=...")
	// to overwrite PORT=... in cmd.Env.
	for pad := 0; ; pad++ {
		var probe []string
		for _, kv := range os.Environ() {
			k := kv
			if idx := strings.IndexByte(kv, '='); idx > 0 {
				k = strings.ToUpper(kv[:idx])
			}
			if strings.Contains(k, "API_KEY") || strings.Contains(k, "TOKEN") || strings.Contains(k, "SECRET") || strings.Contains(k, "PASSWORD") ||
				strings.Contains(k, "DSN") || strings.Contains(k, "DATABASE_URL") || strings.Contains(k, "ENCRYPT_KEY") || strings.Contains(k, "MYSQL_PWD") {
				continue
			}
			probe = append(probe, kv)
		}
		if cap(probe)-len(probe) >= 16 {
			break
		}
		t.Setenv(fmt.Sprintf("WB_PREVIEW_CLIP_PAD_%d", pad), "1")
	}

	tmp := t.TempDir()
	clipSnap := filepath.Join(tmp, "clip-snap")
	clipData := filepath.Join(tmp, "clip-data")
	if err := os.MkdirAll(filepath.Join(clipSnap, "scripts"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(clipSnap, "node_modules"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(clipData, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(clipSnap, "package.json"), []byte(`{"name":"clip-test","scripts":{"start":"node server.js"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(clipSnap, "scripts", "seed_demo.js"), []byte(`const fs=require('fs'),path=require('path'); fs.writeFileSync(path.join(process.env.DATA_DIR,'exam.db'),'SEEDED_CLIP_OK');`), 0o644); err != nil {
		t.Fatal(err)
	}
	serverClipJS := `const http=require('http');
const p=Number(process.env.PORT);
if(!Number.isInteger(p)||p<=0){ console.error('MISSING_PORT:'+process.env.PORT); process.exit(2); }
http.createServer((req,res)=>{ res.setHeader('Content-Type','application/json'); res.end(JSON.stringify({port:String(process.env.PORT), dataDir:process.env.DATA_DIR||''})); }).listen(p,'127.0.0.1');`
	if err := os.WriteFile(filepath.Join(clipSnap, "server.js"), []byte(serverClipJS), 0o644); err != nil {
		t.Fatal(err)
	}
	clipMgr := newCandidatePreviewManager()
	clipInst := &candidatePreviewInstance{
		CandidateID: "cand-clip-port",
		SnapshotDir: clipSnap,
		DataRootDir: clipData,
	}
	if err := clipMgr.startIsolatedNodeOrStaticProcess(context.Background(), clipInst, ""); err != nil {
		t.Fatalf("startIsolatedNodeOrStaticProcess failed (PORT likely overwritten by seedCmd.Env): %v", err)
	}
	defer clipInst.stopProcessPreserveSnapshot()
	resp, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d/check", clipInst.Port))
	if err != nil {
		t.Fatalf("GET isolated preview failed: %v", err)
	}
	var envEcho struct {
		Port    string `json:"port"`
		DataDir string `json:"dataDir"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&envEcho)
	_ = resp.Body.Close()
	if envEcho.Port != strconv.Itoa(clipInst.Port) || envEcho.DataDir != clipData {
		t.Fatalf("expected isolated env port=%d dataDir=%q, got %+v", clipInst.Port, clipData, envEcho)
	}
	if seeded, err := os.ReadFile(filepath.Join(clipData, "exam.db")); err != nil || string(seeded) != "SEEDED_CLIP_OK" {
		t.Fatalf("expected seed_demo.js output, got err=%v content=%q", err, string(seeded))
	}

	// --- (b) & (c) Point 1b: forbid silent stale-repo fallback + default QuickPaths == ["/"] ---
	t.Setenv("AGENTFLOW_AUTH_REQUIRED", "1")
	t.Setenv("AGENTFLOW_SESSION_SECRET", "preview-hotfix-1b-secret")
	t.Setenv("WEBUDDY_SIGNUP_ENABLED", "1")

	origTenantStore := defaultTenantStore
	defaultTenantStore = &tenantStore{path: filepath.Join(t.TempDir(), "tenants.json")}
	t.Cleanup(func() { defaultTenantStore = origTenantStore })

	origMgr := defaultCandidatePreviewMgr
	mgr := newCandidatePreviewManager()
	mgr.maxActive = 1
	mgr.rootDir = t.TempDir()
	defaultCandidatePreviewMgr = mgr
	t.Cleanup(func() {
		mgr.mu.Lock()
		for _, inst := range mgr.instances {
			inst.stopProcessPreserveSnapshot()
		}
		mgr.mu.Unlock()
		defaultCandidatePreviewMgr = origMgr
	})

	origTakeover := defaultTakeoverStore
	defaultTakeoverStore = &takeoverSnapshotStore{
		baseDir: t.TempDir(),
		records: map[string]*storedTakeoverSnapshot{},
	}
	t.Cleanup(func() { defaultTakeoverStore = origTakeover })

	// Create a real local git repository representing the server's stale sourceRepoPath.
	staleRepo := filepath.Join(tmp, "stale-repo")
	if err := os.MkdirAll(staleRepo, 0o755); err != nil {
		t.Fatal(err)
	}
	runGit := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", staleRepo}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v failed: %v (%s)", args, err, string(out))
		}
		return strings.TrimSpace(string(out))
	}
	runGit("init", "-b", "main")
	runGit("config", "user.email", "test@webuddy.local")
	runGit("config", "user.name", "Webuddy Test")
	if err := os.WriteFile(filepath.Join(staleRepo, "index.html"), []byte("<html><body>STALE_SERVER_REPO_V0</body></html>"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit("add", "index.html")
	runGit("commit", "-m", "initial stale commit")
	c1Commit := runGit("rev-parse", "HEAD")
	c1Tree := runGit("rev-parse", "HEAD^{tree}")

	store, err := repo.OpenTest()
	if err != nil {
		t.Fatalf("OpenTest: %v", err)
	}
	defer store.Close()
	srv := New(store, engine.New(store, runtime.NewManager(filepath.Join(t.TempDir(), "workspaces"))), tracker.NewService(), "", "")

	doReq := func(method, path string, body any, ck *http.Cookie) *httptest.ResponseRecorder {
		var buf bytes.Buffer
		if body != nil {
			_ = json.NewEncoder(&buf).Encode(body)
		}
		req := httptest.NewRequest(method, "http://127.0.0.1:8080"+path, &buf)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		req.Header.Set("Origin", "http://127.0.0.1:8080")
		if ck != nil {
			req.AddCookie(ck)
		}
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, req)
		return w
	}

	wReg := doReq(http.MethodPost, "/api/auth/register", map[string]any{"login": "owner1b", "password": "Passw0rd1!", "chineseName": "负责人"}, nil)
	if wReg.Code != http.StatusOK {
		t.Fatalf("register owner failed: %d %s", wReg.Code, wReg.Body.String())
	}
	var regOut struct {
		User domain.User `json:"user"`
	}
	_ = json.Unmarshal(wReg.Body.Bytes(), &regOut)
	var ownerCk *http.Cookie
	for _, ck := range wReg.Result().Cookies() {
		if ck.Name == authCookieName {
			ownerCk = ck
		}
	}
	if err := store.PutProject(domain.Project{
		ID:                  "proj-stale",
		Name:                "StaleApp",
		OwnerID:             regOut.User.ID,
		DefaultRepositoryID: "repo-stale",
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.PutRepository(domain.Repository{
		ID:            "repo-stale",
		ProjectID:     "proj-stale",
		Name:          "stale-app",
		LocalPath:     staleRepo,
		DefaultBranch: "main",
	}); err != nil {
		t.Fatal(err)
	}
	_ = defaultTenantStore.bindProjectTenant("proj-stale", DefaultTenantID)

	const wantMissingSnapshotErr = "当前候选版本快照尚未同步到服务端，请由执行设备完成冻结上传后再点击立即体验"

	// (b1) Missing snapshot + no commit/tree -> MUST return 409 with exact Chinese error, never fall back to staleRepo.
	wMissing := doReq(http.MethodPost, "/api/webuddy/preview/candidates/cand-unsynced-1/launch", map[string]any{
		"projectId": "proj-stale",
		"topicId":   "topic-1b",
	}, ownerCk)
	if wMissing.Code != http.StatusConflict {
		t.Fatalf("expected 409 when snapshot is missing and commit is unverified, got %d %s", wMissing.Code, wMissing.Body.String())
	}
	var missErr struct {
		Error string `json:"error"`
	}
	_ = json.Unmarshal(wMissing.Body.Bytes(), &missErr)
	if missErr.Error != wantMissingSnapshotErr {
		t.Fatalf("expected exact error %q, got %q", wantMissingSnapshotErr, missErr.Error)
	}

	// (b2) Missing snapshot + unknown commit SHA not present in local repo -> MUST return 409 with exact message.
	wUnknownSHA := doReq(http.MethodPost, "/api/webuddy/preview/candidates/cand-unsynced-2/launch", map[string]any{
		"projectId":       "proj-stale",
		"topicId":         "topic-1b",
		"frozenCommitSha": "deadbeefdeadbeefdeadbeefdeadbeefdeadbeef",
	}, ownerCk)
	if wUnknownSHA.Code != http.StatusConflict {
		t.Fatalf("expected 409 for commit missing from local repo, got %d %s", wUnknownSHA.Code, wUnknownSHA.Body.String())
	}
	_ = json.Unmarshal(wUnknownSHA.Body.Bytes(), &missErr)
	if missErr.Error != wantMissingSnapshotErr {
		t.Fatalf("expected exact error %q, got %q", wantMissingSnapshotErr, missErr.Error)
	}

	// (b3) Missing snapshot + moving branch ref without frozenTreeSha -> MUST return 409 (never serve stale branch).
	wBranchOnly := doReq(http.MethodPost, "/api/webuddy/preview/candidates/cand-unsynced-3/launch", map[string]any{
		"projectId":       "proj-stale",
		"topicId":         "topic-1b",
		"frozenCommitSha": "main",
	}, ownerCk)
	if wBranchOnly.Code != http.StatusConflict {
		t.Fatalf("expected 409 for unverified moving branch ref, got %d %s", wBranchOnly.Code, wBranchOnly.Body.String())
	}

	// (b4) Missing snapshot + verified exact commit & tree in local repo -> exports into isolated snapDir and succeeds!
	wVerifiedCommit := doReq(http.MethodPost, "/api/webuddy/preview/candidates/cand-verified-commit/launch", map[string]any{
		"projectId":       "proj-stale",
		"topicId":         "topic-1b",
		"frozenCommitSha": c1Commit,
		"frozenTreeSha":   c1Tree,
	}, ownerCk)
	if wVerifiedCommit.Code != http.StatusOK {
		t.Fatalf("expected 200 for verified exact commit in local repo, got %d %s", wVerifiedCommit.Code, wVerifiedCommit.Body.String())
	}
	mgr.mu.Lock()
	verInst := mgr.instances["cand-verified-commit"]
	mgr.mu.Unlock()
	if verInst == nil || verInst.SnapshotDir == staleRepo {
		t.Fatalf("verified commit checkout must run from isolated snapDir, never sourceRepoPath directly: %+v", verInst)
	}
	_ = doReq(http.MethodPost, "/api/webuddy/preview/candidates/cand-verified-commit/stop", nil, ownerCk)

	// (b5) Uploaded frozen snapshot archive in defaultTakeoverStore -> extracts & serves frozen snapshot!
	var archBuf bytes.Buffer
	gzw := gzip.NewWriter(&archBuf)
	tw := tar.NewWriter(gzw)
	frozenHTML := []byte("<html><body>FROZEN_SNAPSHOT_V2_OK</body></html>")
	if err := tw.WriteHeader(&tar.Header{Name: "index.html", Mode: 0o644, Size: int64(len(frozenHTML))}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(frozenHTML); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gzw.Close(); err != nil {
		t.Fatal(err)
	}
	archPath := filepath.Join(tmp, "cand-snap-v2.tar.gz")
	if err := os.WriteFile(archPath, archBuf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := defaultTakeoverStore.put(&storedTakeoverSnapshot{
		Manifest: domain.CandidateFreezeManifest{
			TopicID:         "topic-1b",
			CandidateID:     "cand-snap-v2",
			FrozenCommitSHA: "1111111111111111111111111111111111111111",
			FrozenTreeSHA:   "2222222222222222222222222222222222222222",
		},
		SnapshotArchivePath: archPath,
	}); err != nil {
		t.Fatal(err)
	}
	wSnap := doReq(http.MethodPost, "/api/webuddy/preview/candidates/cand-snap-v2/launch", map[string]any{
		"projectId": "proj-stale",
		"topicId":   "topic-1b",
	}, ownerCk)
	if wSnap.Code != http.StatusOK {
		t.Fatalf("expected 200 when frozen snapshot archive exists, got %d %s", wSnap.Code, wSnap.Body.String())
	}
	_ = doReq(http.MethodPost, "/api/webuddy/preview/candidates/cand-snap-v2/stop", nil, ownerCk)

	// (c) Default unconfigured QuickPaths is ["/"] (no hardcoded /exam).
	dummyUp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("<html><body>ok</body></html>"))
	}))
	defer dummyUp.Close()
	wQP := doReq(http.MethodPost, "/api/webuddy/preview/candidates/cand-default-qp/launch", map[string]any{
		"projectId":   "proj-stale",
		"upstreamUrl": dummyUp.URL,
	}, ownerCk)
	if wQP.Code != http.StatusOK {
		t.Fatalf("launch with upstreamUrl failed: %d %s", wQP.Code, wQP.Body.String())
	}
	var qpDTO candidatePreviewStatusDTO
	_ = json.Unmarshal(wQP.Body.Bytes(), &qpDTO)
	if !reflect.DeepEqual(qpDTO.QuickPaths, []string{"/"}) {
		t.Fatalf("expected default QuickPaths to be [\"/\"], got %#v", qpDTO.QuickPaths)
	}
}

func TestDetectPreviewQuickPaths_CleanRoutesVsStaticHTML(t *testing.T) {
	// Because public/index.html exists, public/ is the served static root and root-level about.html is excluded.
	publicOnly := []string{"/", "/admin.html", "/login.html", "/reports.html"}
	for _, tc := range []struct {
		name string
		doc  string
		want []string
	}{
		{"contract_overrides_html", `version: 1
preview:
  runtime: node
  command: node server/index.js
  quick_paths: ["/login", "/dashboard", " /login ", "/admin", "/"]
`, []string{"/login", "/dashboard", "/admin", "/"}},
		{"static_discovery", "", publicOnly},
		{"malformed_contract", "version: [", publicOnly},
		{"invalid_contract", "version: 1\npreview:\n  runtime: static\n  quick_paths: [\"//other.example\"]\n", publicOnly},
		{"no_explicit_paths", "version: 1\npreview:\n  runtime: static\n", []string{"/", "/about.html", "/admin.html"}},
		{"static_dir_dist", "version: 1\npreview:\n  runtime: static\n  static_dir: dist\n", []string{"/", "/dashboard.html"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			write := func(rel, content string) {
				t.Helper()
				path := filepath.Join(root, rel)
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			for _, name := range []string{"public/admin.html", "public/login.html", "public/reports.html",
				"public/index.html", "public/404.html", "500.html", "about.html", "admin.html", ".hidden.html",
				"dist/index.html", "dist/dashboard.html"} {
				write(name, "")
			}
			write("server/index.js", "app.get('/login', handler)")
			if tc.doc != "" {
				write(".webuddy/ade.yaml", tc.doc)
			}
			if got := detectPreviewQuickPaths(root); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestPreviewDemoSeedMarker(t *testing.T) {
	spec := dockerPreviewRunSpec{DataDir: t.TempDir()}
	if script := buildDockerPreviewEntryScript(spec); !strings.Contains(script, "/data/.ade_seeded") || !strings.Contains(script, "seed_demo.js") {
		t.Fatal("expected generic demo seed marker for an empty data directory")
	}
	if err := os.WriteFile(filepath.Join(spec.DataDir, "existing.db"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(buildDockerPreviewEntryScript(spec), "seed_demo.js") {
		t.Fatal("implicit seeding should leave existing databases alone")
	}
	spec.SeedCommands = [][]string{{"node", "custom.js"}}
	spec.SeedMarker = "custom.marker"
	if script := buildDockerPreviewEntryScript(spec); !strings.Contains(script, "/data/custom.marker") || !strings.Contains(script, "custom.js") {
		t.Fatal("explicit seed must retain its own marker")
	}
}

func TestExternalPreviewLaunchURL(t *testing.T) {
	const path = "/app-preview/_cand/Cand-1/_auth?code=test%2Bvalue"
	for _, tc := range []struct{ raw, want string }{
		{" https://preview.example.com/ ", "https://preview.example.com"},
		{"http://preview.example.com", "http://preview.example.com"},
		{"HTTP://127.0.0.1:9090/", "http://127.0.0.1:9090"},
		{"HTTPS://preview.example.com:8443", "https://preview.example.com:8443"},
		{"http://[::1]:9090", "http://[::1]:9090"},
	} {
		got, isolated := formatExternalPreviewLaunchURL(tc.raw, "Cand-1", path)
		if !isolated || got != tc.want+path {
			t.Errorf("%q gave %q isolated=%v", tc.raw, got, isolated)
		}
	}

	for _, origin := range []string{
		"", "  ", "javascript:alert(1)", "data:text/html,example", "file:///path", "ftp://example.com",
		"preview.example.com", "//example.com", "https:///missing", "http://:9000", "https://user@example.com",
		"https://example.com?", "https://example.com?a=1", "https://example.com#", "https://example.com/#frag",
		"https://example.com/path", "https://example.com/%2f", "https://example.com//", "https://bad host",
		"https://*", "https://*.", "https://*.*.example.com", "https://foo.*.example.com", "https://*..example.com",
		"https://*.foo_bar.example.com", "https://*.-invalid.example.com", "https://*.example.com:65536",
		"https://*.example.com:", "https://*.example.com:abc", "https://[broken", "https://example.com:0",
		"https://*." + strings.Repeat("a", 64) + ".example.com",
	} {
		if got, isolated := formatExternalPreviewLaunchURL(origin, "Cand-1", path); isolated || got != "" {
			t.Errorf("accepted invalid origin %q", origin)
		}
	}
	for _, invalid := range []string{"", "relative", "https://other.example", "//other.example", "/%2Fother.example", "/\\other.example", "/x\r\n"} {
		if got, isolated := formatExternalPreviewLaunchURL("https://preview.example.com", "Cand-1", invalid); isolated || got != "" {
			t.Errorf("accepted unsafe launch path %q", invalid)
		}
	}
}

func TestExternalPreviewWildcardOrigin(t *testing.T) {
	const path = "/app-preview/_cand/example/"
	prefix := strings.Repeat("same-prefix-", 10)
	validLabel := regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?$`)
	for _, port := range []string{"", ":8443"} {
		origin := "https://*.preview.example.com" + port + "/"
		seen := make(map[string]bool)
		for _, id := range []string{"Cand-1", "cand-1", "cand_1", "---", "中文?!", prefix + "a", prefix + "b"} {
			got, ok := formatExternalPreviewLaunchURL(origin, id, path)
			again, _ := formatExternalPreviewLaunchURL(origin, id, path)
			label, _, _ := strings.Cut(strings.TrimPrefix(got, "https://"), ".")
			if !ok || got != again || got != "https://"+label+".preview.example.com"+port+path ||
				len(label) > 63 || !validLabel.MatchString(label) || seen[label] {
				t.Errorf("invalid or duplicate wildcard URL for %q: %q", id, got)
			}
			seen[label] = true
		}
	}
}

func TestCandidatePreviewLaunchExternalOrigin(t *testing.T) {
	t.Setenv("AGENTFLOW_AUTH_REQUIRED", "0")
	const origin = "https://preview.example.com"
	t.Setenv("WEBUDDY_PREVIEW_EXTERNAL_ORIGIN", origin+"/")
	prev := defaultCandidatePreviewMgr
	defaultCandidatePreviewMgr = newCandidatePreviewManager()
	defaultCandidatePreviewMgr.rootDir = t.TempDir()
	t.Cleanup(func() { defaultCandidatePreviewMgr = prev })

	store, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	srv := New(store, engine.New(store, runtime.NewManager(t.TempDir())), tracker.NewService(), "", "")
	// This test only exchanges codes and never contacts the upstream.
	const upstream = "http://127.0.0.1:8123"
	const base = "/api/webuddy/preview/candidates/cand-external/"
	request := func(method, path, body string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, req)
		return w
	}
	type response struct {
		Auth     string `json:"authBootstrapUrl"`
		External string `json:"externalLaunchUrl"`
		Isolated *bool  `json:"originIsolated"`
	}
	read := func(w *httptest.ResponseRecorder) response {
		t.Helper()
		var dto response
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &dto) != nil || dto.Isolated == nil {
			t.Fatalf("unexpected preview response (HTTP %d)", w.Code)
		}
		return dto
	}

	for _, body := range []string{fmt.Sprintf(`{"projectId":"proj-1","upstreamUrl":%q}`, upstream), `{"projectId":"proj-1"}`} {
		launch := read(request(http.MethodPost, base+"launch", body))
		if !*launch.Isolated || !strings.HasPrefix(launch.Auth, "/app-preview/_cand/cand-external/_auth?code=") || launch.External != origin+launch.Auth {
			t.Fatal("expected an isolated launch URL matching the relative bootstrap URL")
		}
		if w := request(http.MethodGet, launch.External, ""); w.Code != http.StatusFound || !strings.HasPrefix(w.Header().Get("Location"), "/app-preview/_s/") {
			t.Fatalf("external bootstrap failed (HTTP %d)", w.Code)
		}
		if w := request(http.MethodGet, launch.Auth, ""); w.Code != http.StatusUnauthorized {
			t.Fatalf("expected one-time bootstrap to reject replay (HTTP %d)", w.Code)
		}
	}
	status := read(request(http.MethodGet, base+"status?projectId=proj-1", ""))
	if !*status.Isolated || status.Auth != "" || status.External != "" {
		t.Fatal("status should report isolation without issuing bootstrap URLs")
	}
	t.Setenv("WEBUDDY_PREVIEW_EXTERNAL_ORIGIN", "https://invalid.example/path")
	launch := read(request(http.MethodPost, base+"launch", `{"projectId":"proj-1"}`))
	if *launch.Isolated || launch.External != "" || launch.Auth == "" {
		t.Fatal("invalid origins should retain only the relative bootstrap URL")
	}

	// Same origin as the platform request (httptest default host is example.com) must NOT report originIsolated=true.
	t.Setenv("WEBUDDY_PREVIEW_EXTERNAL_ORIGIN", "http://example.com:80")
	sameOrigin := read(request(http.MethodPost, base+"launch", `{"projectId":"proj-1"}`))
	if *sameOrigin.Isolated || !strings.HasPrefix(sameOrigin.External, "http://example.com:80/app-preview/_cand/cand-external/_auth?code=") {
		t.Fatalf("same-origin external URL must report originIsolated=false, got isolated=%v url=%q", *sameOrigin.Isolated, sameOrigin.External)
	}

	// Leading-zero ports and equivalent IPv6 spellings normalize to the same browser origin.
	for _, tc := range []struct {
		name     string
		external string
		platform string
		isolated bool
	}{
		{"leading-zero https default port", "https://example.org:0443", "https://example.org", false},
		{"leading-zero http default port", "http://example.com:0080", "http://example.com", false},
		{"leading-zero non-default port", "https://example.org:08443", "https://example.org:8443", false},
		{"equivalent IPv6 spelling with default port", "https://[2001:0db8:0000:0000::0001]:0443", "https://[2001:db8::1]", false},
		{"distinct IPv6 port", "https://[2001:0db8::0001]:8443", "https://[2001:db8::1]", true},
		{"distinct IPv6 address", "https://[2001:0db8::0002]", "https://[2001:db8::1]", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, ok, isolated := resolveExternalPreviewOriginAgainst(tc.external, "cand-1", tc.platform)
			if !ok || isolated != tc.isolated {
				t.Fatalf("resolveExternalPreviewOriginAgainst(%q, %q): ok=%v isolated=%v, want ok=true isolated=%v", tc.external, tc.platform, ok, isolated, tc.isolated)
			}
		})
	}
}

func TestShouldSkipImplicitSeed_RetriesAfterPartialFailure(t *testing.T) {
	emptyDir := t.TempDir()
	if shouldSkipImplicitSeed(emptyDir) {
		t.Fatal("empty data dir must not skip implicit seed")
	}

	legacyDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(legacyDir, "app.db"), []byte("legacy"), 0o644); err != nil {
		t.Fatal(err)
	}
	if !shouldSkipImplicitSeed(legacyDir) {
		t.Fatal("legacy data dir with existing db and no attempt marker must skip implicit seed")
	}

	partialDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(partialDir, "app.db"), []byte("partial"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(partialDir, defaultPreviewSeedAttemptMarker), []byte("pending\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if shouldSkipImplicitSeed(partialDir) {
		t.Fatal("data dir with attempt marker and partial db must retry implicit seed")
	}

	seededDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(seededDir, defaultPreviewSeedMarker), []byte("ok\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(seededDir, defaultPreviewSeedAttemptMarker), []byte("stale\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if !shouldSkipImplicitSeed(seededDir) {
		t.Fatal("completed seed marker must skip implicit seed")
	}
}

func TestPreviewSubpathStaticNavigation(t *testing.T) {
	prefix := "/app-preview/_cand/cand-v1"
	t.Run("html_inline_onclick_preserved_through_ModifyResponse", func(t *testing.T) {
		origMgr := defaultCandidatePreviewMgr
		mgr := newCandidatePreviewManager()
		mgr.maxActive = 1
		mgr.rootDir = t.TempDir()
		defaultCandidatePreviewMgr = mgr
		t.Cleanup(func() { defaultCandidatePreviewMgr = origMgr })

		upstream := previewTestUpstream(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte(`<!doctype html><html><head><title>Login</title></head><body><button class="secondary" onclick="location.href='/'">返回大厅</button><script>
async function doLogin(data) {
  location.href = data.role === 'admin' ? '/admin.html' : '/';
}
</script></body></html>`))
		})

		store, err := repo.OpenTest()
		if err != nil {
			t.Fatal(err)
		}
		defer store.Close()
		t.Setenv("AGENTFLOW_AUTH_REQUIRED", "0")
		srv := New(store, engine.New(store, runtime.NewManager(filepath.Join(t.TempDir(), "workspaces"))), tracker.NewService(), "", "")

		inst := mgr.RegisterTestCandidateUpstream("cand-b2b", "proj-1", "topic-1", "http://127.0.0.1:8123", false, []string{"/", "/login.html"})
		upstream.attach(inst)
		reqLaunch := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8080/api/webuddy/preview/candidates/cand-b2b/launch", strings.NewReader(`{"projectId":"proj-1","entryPath":"/login.html"}`))
		reqLaunch.Header.Set("Content-Type", "application/json")
		wLaunch := httptest.NewRecorder()
		srv.ServeHTTP(wLaunch, reqLaunch)
		if wLaunch.Code != http.StatusOK {
			t.Fatalf("launch failed: %d %s", wLaunch.Code, wLaunch.Body.String())
		}
		var launchDTO candidatePreviewStatusDTO
		_ = json.Unmarshal(wLaunch.Body.Bytes(), &launchDTO)
		reqAuth := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8080"+launchDTO.AuthBootstrapURL, nil)
		wAuth := httptest.NewRecorder()
		srv.ServeHTTP(wAuth, reqAuth)
		if wAuth.Code != http.StatusFound {
			t.Fatalf("auth failed: %d", wAuth.Code)
		}
		sessPrefix := strings.TrimSuffix(wAuth.Header().Get("Location"), "/login.html")

		reqPage := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8080"+sessPrefix+"/login.html", nil)
		wPage := httptest.NewRecorder()
		srv.ServeHTTP(wPage, reqPage)
		if wPage.Code != http.StatusOK {
			t.Fatalf("GET /login.html failed: %d %s", wPage.Code, wPage.Body.String())
		}
		body := wPage.Body.String()
		wantBtn := `<button class="secondary" onclick="location.href='` + sessPrefix + `/'">返回大厅</button>`
		if !strings.Contains(body, wantBtn) {
			t.Fatalf("expected inline onclick attribute statically rewritten and NOT wrapped/truncated (%q), got:\n%s", wantBtn, body)
		}
		if !strings.Contains(body, "Object(globalThis.__wbLocOf ? globalThis.__wbLocOf(location) : location).href = data.role === 'admin' ? '/admin.html' : '/';") ||
			strings.Contains(body, "window.__wbPrevRw?") || !strings.Contains(body, "window.__wbPrevRw = rw;") {
			t.Fatalf("expected the proxied dynamic assignment and the runtime shim, got:\n%s", body)
		}
	})

	t.Run("non_global_property_rejection", func(t *testing.T) {
		js := `obj.location = '/x'; foo.location.href = '/y'; mylocation = '/z'; foo.window.location.assign(dest); mylocation.href = url;
 const location = '/a'; function f({ location = '/b' } = {}) {}
 var location = url; let location = url; function g(location = url) {} const { a, location = url } = obj;
 const { loc: location = '/renamed', ['computed']: other = 1 } = {}; const { 'quoted': location = '/q' } = {}; const { a = ` + "`${\"bar\"}`" + `, location = '/destruct-tpl' } = {}; const arrowParam = ({ location = '/arrow' }) => location;`
		got := rewriteJSRootNavStatic(js, prefix)
		if got != js {
			t.Fatalf("expected non-global property assignments untouched, got:\n%s", got)
		}
	})

	t.Run("comparison_and_arrow_rejection", func(t *testing.T) {
		js := `if (location.href === '/admin.html') {} if (window.location == '/login.html') {} const f = location => location;`
		got := rewriteJSRootNavStatic(js, prefix)
		if got != js {
			t.Fatalf("expected comparisons/arrow untouched, got:\n%s", got)
		}
	})

	t.Run("idempotency", func(t *testing.T) {
		already := `location.href = '/app-preview/_cand/cand-v1/admin.html';`
		if got := rewriteJSRootNavStatic(already, prefix); got != already {
			t.Fatalf("expected already-prefixed assignment untouched, got:\n%s", got)
		}
		ternary := `location.href = data.role === 'admin' ? '/admin.html' : '/';`
		once := rewriteJSRootNavStatic(ternary, prefix)
		twice := rewriteJSRootNavStatic(once, prefix)
		if once != twice {
			t.Fatalf("expected idempotent rewrite:\nonce:  %s\ntwice: %s", once, twice)
		}
	})

	t.Run("static_literals", func(t *testing.T) {
		js := `location.href = '/home'; fetch('/api'); xhr.open('GET', '/data'); import '/side'; export { x } from '/mod'; import('/lazy');`
		want := strings.ReplaceAll(js, "'/", "'"+prefix+"/")
		if got := rewriteJSRootNavStatic(js, prefix); got != want {
			t.Fatalf("static rewrite: got %s, want %s", got, want)
		}
	})
}

func TestPreviewSubpathShim(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node unavailable")
	}
	for _, tc := range []struct{ cid, prefix, sid, header string }{
		{"cand", "/app-preview/_cand/cand", "test-session", "test-session"},
		{"cand", "/app-preview/_s/test-session", "test-session", ""},
		{"cand", "/_s/test-session", "test-session", ""},
		{"", "/app-preview/project", "", ""},
	} {
		t.Run(tc.prefix, func(t *testing.T) {
			shim := buildCandidatePreviewShim(tc.cid, tc.prefix, tc.sid)
			js := strings.TrimSuffix(strings.TrimPrefix(shim, "<script>"), "</script>")
			check := exec.Command(node, "--check")
			check.Stdin = strings.NewReader(js)
			if out, err := check.CombinedOutput(); err != nil {
				t.Fatalf("node --check: %v: %s", err, out)
			}
			const setup = `
const assert = require('node:assert/strict');
const [P, expected] = process.argv.slice(1), origin = 'https://preview.example';
const events = {};
global.document = { addEventListener(k, f, capture) { assert.equal(capture, true); events[k] = f; } };
global.window = {
  location: new URL(origin + P + '/'),
  fetch: (u, opts) => [u, opts?.headers?.get('X-Webuddy-Preview-Session') || ''],
  XMLHttpRequest: class {
    open(m, u) { this.url = u; this.header = ''; }
    setRequestHeader(k, v) { assert.equal(k, 'X-Webuddy-Preview-Session'); this.header = v; }
    send() {}
  },
  history: { pushState: (s,t,u) => u, replaceState: (s,t,u) => u },
  navigation: { addEventListener(k, f) { assert.equal(k, 'navigate'); events[k] = f; } }
};
const navCalls = [];
window.location.assign = u => navCalls.push(['assign', u]);
window.location.replace = u => navCalls.push(['replace', u]);
`
			const assertions = `
const rw = window.__wbPrevRw;
for (const u of ['/', '/page?q=1#top']) {
  assert.equal(rw(u), P + u);
  assert.equal(rw(origin + u), origin + P + u);
  const obj = new URL(origin + u);
  assert.equal(rw(obj).href, origin + P + u);
  assert.equal(obj.href, origin + u);
}
for (const u of ['relative', '//cdn.test/a', 'data:text/plain,a', 'javascript:void(0)',
                 'https://other.test/a', P, P + '?q=1', P + '/a', origin + P + '/', new URL('https://other.test/')])
  assert.equal(rw(u), u);
assert.deepEqual(window.fetch('/api'), [P + '/api', expected]);
assert.equal(window.fetch(new URL(origin + '/api'))[0].href, origin + P + '/api');
assert.deepEqual(window.fetch('https://other.test/a'), ['https://other.test/a', '']);
if (typeof Request !== 'undefined') {
  const [req, header] = window.fetch(new Request(origin + '/api', {method:'POST', headers:{'X-Test':'ok'}}));
  assert.equal(req.url, origin + P + '/api');
  assert.equal(req.method, 'POST');
  assert.equal(req.headers.get('X-Test'), 'ok');
  assert.equal(header, expected);
}
const xhr = new window.XMLHttpRequest();
xhr.open('POST', '/data'); xhr.send();
assert.equal(xhr.url, P + '/data'); assert.equal(xhr.header, expected);
xhr.open('GET', 'https://other.test/'); xhr.send(); assert.equal(xhr.header, '');
for (const fn of Object.values(window.history)) assert.equal(fn({}, '', '/route'), P + '/route');
window.__wbLoc.assign('/admin.html');
window.__wbLoc.replace(origin + '/');
assert.deepEqual(navCalls.splice(0), [['assign', P + '/admin.html'], ['replace', origin + P + '/']]);
let prevented = 0;
events.navigate({ canIntercept: true, navigationType: 'push', destination: { url: origin + '/admin.html' }, preventDefault() { prevented++; } });
events.navigate({ canIntercept: true, navigationType: 'replace', destination: { url: origin + '/home' }, preventDefault() { prevented++; } });
events.navigate({ canIntercept: true, navigationType: 'push', destination: { url: origin + P + '/already' }, preventDefault() { prevented++; } });
events.navigate({ canIntercept: true, navigationType: 'push', formData: {}, destination: { url: origin + '/submit' }, preventDefault() { prevented++; } });
events.navigate({ canIntercept: true, navigationType: 'push', hashChange: true, destination: { url: origin + '/#h' }, preventDefault() { prevented++; } });
events.navigate({ canIntercept: true, navigationType: 'push', destination: { url: origin + '/same', sameDocument: true }, preventDefault() { prevented++; } });
assert.equal(prevented, 2);
assert.deepEqual(navCalls, [['assign', origin + P + '/admin.html'], ['replace', origin + P + '/home']]);
for (const [k, selector, attr] of [['click','a[href]','href'], ['submit','form[action]','action']]) {
  let path = '/go';
  events[k]({target: {closest(s) {
    assert.equal(s, selector);
    return {getAttribute: () => path, setAttribute(a, v) { assert.equal(a, attr); path = v; }};
  }}});
  assert.equal(path, P + '/go');
}
`
			if out, err := exec.Command(node, "-e", setup+js+assertions, tc.prefix, tc.header).CombinedOutput(); err != nil {
				t.Fatalf("shim behavior: %v: %s", err, out)
			}
		})
	}
}

func TestExternalPreviewRootLaunchURL(t *testing.T) {
	const wildcard = "https://*.preview.example.com"
	const cid = "Team A/1"
	root := "https://" + candidatePreviewHostLabel(cid) + ".preview.example.com"
	const auth = "/_auth?code=a%2Bb&v=1#section%202"
	const prefix = "/app-preview/_cand/Team%20A%2F1"
	for _, tc := range []struct{ origin, path, want string }{
		{wildcard, prefix + auth, root + auth},
		{wildcard, "/app-preview/_cand/" + cid + auth, root + auth},
		{wildcard, auth, root + auth},
		{wildcard, prefix + "/", root + "/"},
		{wildcard, prefix + "0/", root + prefix + "0/"},
		{"https://preview.example.com", prefix + auth, "https://preview.example.com" + prefix + auth},
		{wildcard, prefix + "//evil.example", ""},
		{wildcard, prefix + "/%2Fevil.example", ""},
		{wildcard, prefix + "/%5Cevil.example", ""},
		{"https://*.127.0.0.1", auth, ""},
		{"https://*.example.com:0", auth, ""},
		{"https://*." + strings.Repeat("a.", 108) + "x", auth, ""},
	} {
		got, valid, isolated := formatExternalPreviewLaunchURLAgainst(tc.origin, cid, tc.path, "https://platform.example.com")
		if got != tc.want || valid != (tc.want != "") || isolated != valid {
			t.Errorf("%s %s: got %q valid=%t isolated=%t, want %q", tc.origin, tc.path, got, valid, isolated, tc.want)
		}
	}
}

func TestPreviewAuthRedirectTarget(t *testing.T) {
	query := url.Values{"code": {"secret"}, "next": {"/ignored"}, "extra": {"1", "2"}, "tab": {"3"}}
	got := buildPreviewAuthRedirectTarget("", "/login.html?tab=2&code=nested&next=bad#top", query)
	if got != "/login.html?tab=2&extra=1&extra=2#top" {
		t.Fatalf("redirect leaked or lost query values: %q", got)
	}
	for _, path := range []string{"//evil.example", "/%2fevil.example", "/%5cevil.example", "/\\evil.example"} {
		if got := buildPreviewAuthRedirectTarget("", sanitizePreviewNextPath(path, "/"), nil); got != "/" {
			t.Errorf("unsafe redirect %q -> %q", path, got)
		}
	}
}

// Use an instance-local transport so the real reverse proxy runs without a TCP listener.
type previewTestUpstream http.HandlerFunc

func (serve previewTestUpstream) attach(inst *candidatePreviewInstance) {
	inst.dockerContainer = "in-memory"
	inst.dockerTransport = &http.Transport{}
	inst.dockerTransport.RegisterProtocol("http", serve)
}

func (serve previewTestUpstream) RoundTrip(r *http.Request) (*http.Response, error) {
	w := httptest.NewRecorder()
	serve(w, r)
	return w.Result(), nil
}

func TestCandidatePreviewWildcardHost(t *testing.T) {
	t.Setenv("AGENTFLOW_AUTH_REQUIRED", "0")
	t.Setenv("WEBUDDY_PREVIEW_FRAME_ANCESTORS", "'self' https://platform.example.com")
	prev := defaultCandidatePreviewMgr
	mgr := newCandidatePreviewManager()
	mgr.rootDir = t.TempDir()
	defaultCandidatePreviewMgr = mgr
	t.Cleanup(func() { defaultCandidatePreviewMgr = prev })
	store, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	srv := New(store, engine.New(store, runtime.NewManager(t.TempDir())), tracker.NewService(), "", "")
	const cid = "cand-root"
	const wildcard = "https://*.preview.example.com"
	const upstream = "http://127.0.0.1:8123"
	const page = `<!doctype html><head><script src="/app.js"></script></head><a href="/login">Login</a>`
	const script = `import '/module.js'; fetch('/api'); location.assign(destination());`
	inst := mgr.RegisterTestCandidateUpstream(cid, "proj-1", "", upstream, true, nil)
	inst.ResetUpstreamPath = "/reset-user"
	var reset bool
	previewTestUpstream(func(w http.ResponseWriter, r *http.Request) {
		if r.Host != "127.0.0.1:8123" || r.Header.Get("Origin") != "https://"+r.Host ||
			r.Header.Get("Referer") != "https://"+r.Host+r.URL.Path || r.Header.Get("Sec-Fetch-Site") != "same-origin" ||
			r.Header.Get("X-Forwarded-Proto") != "https" {
			t.Errorf("bad upstream origin headers on %s: %v", r.URL, r.Header)
		}
		for k := range r.Header {
			if strings.EqualFold(k, "Authorization") || strings.HasPrefix(strings.ToLower(k), "x-webuddy-") {
				t.Errorf("platform header reached upstream: %s", k)
			}
		}
		wantCookie := "app=server-only"
		if r.URL.Path == "/" {
			wantCookie = ""
		}
		if r.Header.Get("Cookie") != wantCookie {
			t.Errorf("unexpected upstream cookies on %s: %q", r.URL, r.Header.Get("Cookie"))
		}
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Content-Security-Policy", "object-src 'none'; frame-ancestors *")
		w.Header().Set("ETag", `"original"`)
		switch r.URL.Path {
		case "/", "/app.js":
			body := page
			w.Header().Set("Content-Type", "text/html")
			if r.URL.Path == "/" {
				w.Header().Set("Set-Cookie", "app=server-only; Path=/; HttpOnly")
			} else {
				body = script
				w.Header().Set("Content-Type", "application/javascript")
			}
			if r.Header.Get("Accept-Encoding") != "br" || r.Header.Get("If-None-Match") != `"old"` ||
				r.Header.Get("If-Modified-Since") == "" {
				t.Error("conditional or encoding headers stripped")
			}
			w.Header().Set("Content-Length", strconv.Itoa(len(body)))
			_, _ = w.Write([]byte(body))
		case "/relative", "/absolute":
			loc := "/dashboard"
			if r.URL.Path == "/absolute" {
				loc = upstream + loc + "?x=1#top"
			}
			w.Header().Set("Location", loc)
			w.WriteHeader(http.StatusFound)
		case "/api/health":
			_, _ = w.Write([]byte("candidate"))
		case "/reset-user":
			reset = r.Method == http.MethodPost
		default:
			t.Errorf("unexpected upstream request: %s", r.URL)
			w.WriteHeader(http.StatusNotFound)
		}
	}).attach(inst)

	t.Setenv("WEBUDDY_PREVIEW_EXTERNAL_ORIGIN", wildcard)
	launch := func() *url.URL {
		t.Helper()
		req := httptest.NewRequest("POST", "/api/webuddy/preview/candidates/"+cid+"/launch", strings.NewReader(`{"projectId":"proj-1"}`))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, req)
		var dto candidatePreviewStatusDTO
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &dto) != nil || !dto.OriginIsolated ||
			!regexp.MustCompile(`^https://cand-[0-9a-f]{32}\.preview\.example\.com/_auth\?code=[A-Za-z0-9_-]+$`).MatchString(dto.ExternalLaunchURL) {
			t.Fatalf("unexpected launch: %d %s", w.Code, w.Body)
		}
		u, err := url.Parse(dto.ExternalLaunchURL)
		if err != nil {
			t.Fatal(err)
		}
		return u
	}
	auth := launch()
	host := auth.Host
	origin := "https://" + host
	request := func(method, authority, path, from string, cookie *http.Cookie, want int) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, path, nil)
		req.Host = authority
		req.Header.Set("Authorization", "Bearer platform")
		req.Header.Set("X-Webuddy-Token", "platform")
		req.Header.Set("Accept-Encoding", "br")
		req.Header.Set("If-None-Match", `"old"`)
		req.Header.Set("If-Modified-Since", "Wed, 21 Oct 2015 07:28:00 GMT")
		req.AddCookie(&http.Cookie{Name: "platform", Value: "private"})
		if from != "" {
			req.Header.Set("Origin", from)
		}
		if authority != "example.com" {
			req.Header.Set("X-Forwarded-Proto", "https")
		}
		if cookie != nil {
			if cookie.Name == "" {
				req.Header.Set(previewSessionHeader, cookie.Value)
			} else {
				req.AddCookie(cookie)
			}
		}
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, req)
		if w.Code != want {
			t.Fatalf("%s %s%s from %q: got %d, want %d: %s", method, authority, path, from, w.Code, want, w.Body)
		}
		return w
	}
	// Plain HTTP against an https:// wildcard origin must fail before consuming the one-time auth code.
	plainReq := httptest.NewRequest("GET", auth.RequestURI(), nil)
	plainReq.Host = host
	plainW := httptest.NewRecorder()
	srv.ServeHTTP(plainW, plainReq)
	if plainW.Code != http.StatusMisdirectedRequest {
		t.Fatalf("expected 421 for plain HTTP on https wildcard origin, got %d %s", plainW.Code, plainW.Body)
	}
	w := request("GET", host, auth.RequestURI()+"&next=/login.html?tab=2&extra=1", "", nil, 302)
	if w.Header().Get("Location") != "/login.html?tab=2&extra=1" || w.Header().Get(previewSessionHeader) != "" ||
		w.Header().Get("Referrer-Policy") != "no-referrer" || !strings.Contains(w.Header().Get("Content-Security-Policy"), "frame-ancestors "+authorizedPreviewFrameAncestors()) {
		t.Fatalf("unsafe auth response: %v", w.Header())
	}
	cookies := w.Result().Cookies()
	if len(cookies) != 1 {
		t.Fatalf("expected one preview cookie, got %d", len(cookies))
	}
	ck := cookies[0]
	if ck.Name != previewCookieNameForCandidate(cid) || ck.Value == "" || ck.Domain != "" || ck.Path != "/" ||
		!ck.HttpOnly || !ck.Secure || ck.SameSite != http.SameSiteLaxMode || ck.MaxAge != int(previewSessionTTL.Seconds()) {
		t.Fatalf("unexpected preview cookie: %v", ck)
	}
	request("GET", host, auth.RequestURI(), "", ck, 401)
	if w := request("GET", host, launch().RequestURI(), "", nil, 302); w.Header().Get("Location") != "/" {
		t.Fatalf("default target: %q", w.Header().Get("Location"))
	}
	request("GET", host, "/?token=secret", "", ck, 400)
	request("GET", host, "/?token=&token=secret", "", ck, 400)
	request("GET", host, "/api/health", "", nil, 401)
	if w := request("GET", host, "/", "", nil, 401); strings.Contains(w.Body.String(), "sessionStorage") || strings.Contains(w.Body.String(), "/app-preview/") {
		t.Fatal("root origin attempted subpath reattachment")
	}
	request("GET", candidatePreviewHostLabel("unknown")+".preview.example.com", "/api/health", "", ck, 503)
	request("GET", "example.com", "/api/health", "", nil, 200)
	request("GET", strings.ToUpper(host)+":0443", "/", "", nil, 401)
	request("GET", host+":8080", "/api/health", "", ck, 421)
	t.Setenv("WEBUDDY_PREVIEW_EXTERNAL_ORIGIN", wildcard+":08443")
	request("GET", host+":8443", "/", "", nil, 401)
	request("GET", host, "/api/health", "", ck, 421)
	t.Setenv("WEBUDDY_PREVIEW_EXTERNAL_ORIGIN", wildcard)

	for _, tc := range []struct{ path, body string }{{"/", page}, {"/app.js", script}} {
		w := request("GET", host, tc.path, "", ck, 200)
		respCookies := w.Result().Cookies()
		if w.Body.String() != tc.body || w.Header().Get("Content-Length") != strconv.Itoa(len(tc.body)) ||
			w.Header().Get("ETag") != `"original"` || w.Header().Get("X-Frame-Options") != "" ||
			len(respCookies) != 1 || respCookies[0].Name != previewCookieNameForCandidate(cid) ||
			respCookies[0].Value != ck.Value || respCookies[0].Path != "/" || !respCookies[0].HttpOnly ||
			!respCookies[0].Secure || respCookies[0].SameSite != http.SameSiteLaxMode ||
			respCookies[0].MaxAge != int(previewSessionTTL.Seconds()) {
			t.Fatalf("body, headers, or refreshed cookie changed on %s: cookies=%v headers=%v %s", tc.path, respCookies, w.Header(), w.Body)
		}
		for k, v := range map[string]string{
			"Content-Security-Policy":    "object-src 'none'; frame-ancestors " + authorizedPreviewFrameAncestors(),
			"X-Webuddy-Preview-Isolated": "1", "Cache-Control": "no-store, private", "Referrer-Policy": "same-origin",
		} {
			if values := w.Header().Values(k); len(values) != 1 || values[0] != v {
				t.Errorf("unexpected %s: %v", k, values)
			}
		}
	}
	for path, loc := range map[string]string{"/relative": "/dashboard", "/absolute": "/dashboard?x=1#top"} {
		if got := request("GET", host, path, "", ck, 302).Header().Get("Location"); got != loc {
			t.Errorf("%s redirected to %q, want %q", path, got, loc)
		}
	}
	if w := request("GET", host, "/api/health", "", &http.Cookie{Value: ck.Value}, 200); w.Body.String() != "candidate" {
		t.Fatal("platform route reached from preview host")
	}
	for _, from := range []string{"https://evil.example", "null", "http://localhost", "https://platform.example.com", "http://" + host, origin + "/bad", "https://user@" + host} {
		request("POST", host, "/api/health", from, ck, 403)
	}
	request("POST", host, "/_reset", "https://evil.example", ck, 403)
	if reset {
		t.Fatal("cross-origin reset reached upstream")
	}
	request("POST", host, "/api/health", origin, ck, 200)
	request("POST", host, "/_reset", origin, ck, 200)
	if !reset {
		t.Fatal("user reset did not reach upstream")
	}
	request("GET", host, "/", "", ck, 401)
}

func TestPreviewSubpathDynamicNavigation(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node unavailable")
	}
	const prefix = "/_s/test-session"
	const source = `location.assign(destination(me));
 window.location.replace(buildNext(user, '/'));
 location.href = data.role === 'admin' ? '/admin.html' : '/';
 window.location = dynamicPath;
 self.location.href = '/literal';
 globalThis.location = next;
 location = bareDynamic;
 location = "/login" // back to login
 afterLineComment();
 location = "/after-block" /* trailing block comment */
 afterBlockComment();
 const asiTarget = getNext()
 location.assign(asiTarget)
 const asiHref = getNext()
 window.location = asiHref
 const ready = true;
 if (ready) { location = '/dashboard'; } else { location = '/unused'; }
 ready && (location = '/paren');
 let priorDecl = 1
 noopStep(), location = '/comma-after-asi';
 const picked = ready ? location = '/ternary-branch' : '/no';
 switch ('go') { case 'go': location = '/switch-case'; break; }
 location = ` + "`/foo/${\"bar\"}`" + `;
 location = ` + "`/nested/${`inner-${\"deep\"}`}/${ { k: 'val' }.k }`" + `;
 const inTplAssign = ` + "`assigned:${location = tplAssignTarget}`" + `;
 const shadowedValue = (() => {
   let location;
   location = getRoute();
   return location;
 })();
 const shadowedLiteral = (() => {
   let location;
   location = '/local-literal';
   return location;
 })();
 const shadowedObj = (() => {
   const customHref = '/custom-href', customAssign = '/custom-assign';
   let location = { href: '/orig', assign(u) { this.assigned = u; } };
   const first = location;
   location.href = customHref;
   location.assign(customAssign);
   location = { href: '/replaced', prevHref: first.href, prevAssigned: first.assigned };
   return location;
 })();
 const queryUrl = '/search?location=London&window.location.href=/bad';
 const quotedCall = "fetch('/do-not-touch'); location.assign(bad)";
 const tplText = ` + "`redirecting via location.href=${queryUrl} after ${(location.replace(tplTarget), 'ok')}`" + `;
 const navRe = /location\.href=|location=London|window\.location\.assign\(/;
 // location.assign(commentedOut)`
	const setup = `
const assert=require('node:assert/strict');
globalThis.window=globalThis.self=globalThis;
window.navigation=undefined;
globalThis.document={addEventListener(){}};
const calls=[], me={}, user={}, data={role:'admin'}, dynamicPath='/dynamic', next='/next', bareDynamic='/bare-dyn', tplTarget='/from-tpl', tplAssignTarget='/from-tpl-assign';
let seq=0, lineCommentRan=0, blockCommentRan=0;
const getNext = () => '/asi-'+(++seq);
const afterLineComment = () => { lineCommentRan++; };
const afterBlockComment = () => { blockCommentRan++; };
const noopStep = () => {};
const getRoute = () => '/local-shadowed-route';
const destination = who => { assert.equal(who,me); return '/me'; };
const buildNext = (who,root) => {assert.equal(who,user);return root+'user';};
const loc={origin:'https://preview.example'};
Object.defineProperties(loc,{
 assign:{configurable:false,writable:false,value(u){assert.equal(this,loc);calls.push(['assign',u]);}},
 replace:{configurable:false,writable:false,value(u){assert.equal(this,loc);calls.push(['replace',u]);}},
 href:{configurable:false,get(){return this.origin+'/'},set(u){assert.equal(this,loc);calls.push(['href',u]);}},
 reload:{value(){assert.equal(this,loc);}}
});
Object.defineProperty(globalThis,'location',{configurable:false,get(){return loc;},set(u){loc.href=u;}});
`
	const assertions = `
window.__wbLoc.reload();
assert.equal(window.__wbLoc.href,loc.origin+'/');
assert.equal(shadowedValue,'/local-shadowed-route');
assert.equal(shadowedLiteral,'/local-literal');
assert.deepEqual(shadowedObj,{href:'/replaced',prevHref:'/custom-href',prevAssigned:'/custom-assign'});
assert.equal(queryUrl,'/search?location=London&window.location.href=/bad');
assert.equal(quotedCall,"fetch('/do-not-touch'); location.assign(bad)");
assert.equal(tplText,'redirecting via location.href=/search?location=London&window.location.href=/bad after ok');
assert.equal(inTplAssign,'assigned:'+process.argv[1]+'/from-tpl-assign');
assert.equal(navRe.test('location=London'),true);
assert.equal(lineCommentRan,1);
assert.equal(blockCommentRan,1);
const P=process.argv[1];
assert.deepEqual(calls,[
 ['assign',P+'/me'],
 ['replace',P+'/user'],
 ['href',P+'/admin.html'],
 ['href',P+'/dynamic'],
 ['href',P+'/literal'],
 ['href',P+'/next'],
 ['href',P+'/bare-dyn'],
 ['href',P+'/login'],
 ['href',P+'/after-block'],
 ['assign',P+'/asi-1'],
 ['href',P+'/asi-2'],
 ['href',P+'/dashboard'],
 ['href',P+'/paren'],
 ['href',P+'/comma-after-asi'],
 ['href',P+'/ternary-branch'],
 ['href',P+'/switch-case'],
 ['href',P+'/foo/bar'],
 ['href',P+'/nested/inner-deep/val'],
 ['href',P+'/from-tpl-assign'],
 ['replace',P+'/from-tpl']
]);
`
	rewrite := func(ct, body string) string {
		t.Helper()
		resp := &http.Response{Header: http.Header{"Content-Type": {ct}}, Body: io.NopCloser(strings.NewReader(body))}
		if err := rewritePreviewSubpathResponse(resp, "cand", prefix, "test-session"); err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		raw, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	js := rewrite("application/javascript", source)
	const visibleText = `<p>location.href = '/body'; window.location = dynamicPath;</p>`
	const inlineHandlers = `<button onclick="location.href=dynamicPath">Go</button>` +
		`<button onclick="location.assign('/login')">Login</button>` +
		`<button onclick="if (1 > 0) window.location.replace('/dash')">Dash</button>` +
		`<form action="/submit" onsubmit='fetch("/api/submit"); location = "/done"'></form>` +
		`<span data-example="location.assign('/keep-data-attr')"></span>`
	const wantInlineHandlers = `<button onclick="Object(globalThis.__wbLocOf ? globalThis.__wbLocOf(location) : location).href=dynamicPath">Go</button>` +
		`<button onclick="location.assign('` + prefix + `/login')">Login</button>` +
		`<button onclick="if (1 > 0) window.location.replace('` + prefix + `/dash')">Dash</button>` +
		`<form action="` + prefix + `/submit" onsubmit='fetch("` + prefix + `/api/submit"); location = (globalThis.__wbSetLoc ? globalThis.__wbSetLoc(location, "/done") : location === globalThis.location ? "` + prefix + `/done" : "/done")'></form>` +
		`<span data-example="location.assign('/keep-data-attr')"></span>`
	htmlOut := rewrite("text/html", "<head></head>"+visibleText+inlineHandlers+`<script type="module">`+source+"</script>")
	if !strings.Contains(htmlOut, visibleText) || !strings.Contains(htmlOut, wantInlineHandlers) || !strings.Contains(htmlOut, `<script type="module">`+js+"</script>") {
		t.Fatalf("incorrect HTML/inline-handler/script rewrite:\n%s", htmlOut)
	}
	shim := strings.TrimSuffix(strings.TrimPrefix(buildCandidatePreviewShim("cand", prefix, "test-session"), "<script>"), "</script>")
	if out, err := exec.Command(node, "-e", setup+shim+"\n"+js+assertions, prefix).CombinedOutput(); err != nil {
		t.Fatalf("%s\n%v: %s", js, err, out)
	}
	// Strict-CSP fallback (`script-src 'self'` blocks the inline shim so globalThis.__wb* are all undefined):
	// script execution MUST NOT throw TypeError, all root-literal navigations MUST still prefix with P,
	// and shadowed `let location` variables MUST remain unprefixed!
	const cspNoShimAssertions = `
const P=process.argv[1];
assert.equal(typeof globalThis.__wbSetLoc,'undefined');
assert.equal(typeof globalThis.__wbLocOf,'undefined');
assert.equal(shadowedValue,'/local-shadowed-route');
assert.equal(shadowedLiteral,'/local-literal');
assert.deepEqual(shadowedObj,{href:'/replaced',prevHref:'/custom-href',prevAssigned:'/custom-assign'});
for (const expected of [P+'/literal', P+'/login', P+'/after-block', P+'/dashboard', P+'/paren', P+'/comma-after-asi', P+'/ternary-branch', P+'/switch-case', P+'/foo/bar', P+'/nested/inner-deep/val']) {
  assert.ok(calls.some(([kind, u]) => kind === 'href' && u === expected), 'missing CSP-fallback literal rewrite for ' + expected + ' in ' + JSON.stringify(calls));
}
`
	if out, err := exec.Command(node, "-e", setup+"\n"+js+cspNoShimAssertions, prefix).CombinedOutput(); err != nil {
		t.Fatalf("CSP shim-blocked execution failed:\n%s\n%v: %s", js, err, out)
	}
}

func TestCandidatePreviewWildcardHostCookieFreeIframe(t *testing.T) {
	t.Setenv("WEBUDDY_PREVIEW_EXTERNAL_ORIGIN", "https://*.preview.example.com")
	prev := defaultCandidatePreviewMgr
	mgr := newCandidatePreviewManager()
	defaultCandidatePreviewMgr = mgr
	t.Cleanup(func() { defaultCandidatePreviewMgr = prev })
	const cid = "frame"
	for _, id := range []string{cid, "other"} {
		inst := mgr.RegisterTestCandidateUpstream(id, "p", "", "http://127.0.0.1:8123", true, nil)
		previewTestUpstream(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/start":
				w.Header().Set("Content-Type", "text/html")
				w.Header().Set("Set-Cookie", "upstream=private; Path=/")
				_, _ = w.Write([]byte(`<head></head><script>fetch('/api')</script>`))
			case "/api":
				if r.Header.Get("Cookie") != "upstream=private" || r.URL.RawQuery != "k=1" {
					t.Errorf("lost upstream session or query: %s %v", r.URL, r.Header)
				}
				_, _ = w.Write([]byte("ok"))
			default:
				t.Errorf("unexpected proxy path %q", r.URL.Path)
			}
		}).attach(inst)
	}
	router := gin.New()
	router.Use((&webuddyEnvHandlers{}).candidatePreviewHost())
	request := func(method, id, path, dest, origin string, want int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, "https://"+candidatePreviewHostLabel(id)+".preview.example.com"+path, nil)
		r.Header.Set("Sec-Fetch-Dest", dest)
		if dest != "" {
			r.Header.Set("Sec-Fetch-Site", "cross-site")
		}
		if origin != "" {
			r.Header.Set("Origin", origin)
		}
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)
		if w.Code != want || len(w.Result().Cookies()) != 0 {
			t.Fatalf("%s %s: %d %v %s", method, path, w.Code, w.Header(), w.Body)
		}
		return w
	}
	auth := func(dest, extra string) string {
		t.Helper()
		mgr.mu.Lock()
		code := mgr.mintOneTimeAuthCodeLocked(7, "name", cid, "p", "", "/start")
		mgr.mu.Unlock()
		w := request("GET", cid, "/_auth?code="+code+extra, dest, "", 302)
		loc := w.Header().Get("Location")
		if !regexp.MustCompile(`^/_s/[A-Za-z0-9_-]+/start$`).MatchString(loc) {
			t.Fatalf("unexpected iframe target %q", loc)
		}
		return strings.TrimSuffix(loc, "/start")
	}
	prefix := auth("iframe", "")
	for _, method := range []string{"GET", "HEAD"} {
		w := request(method, cid, prefix+"?q=1", "", "", 302)
		if w.Header().Get("Location") != prefix+"/?q=1" || !strings.Contains(w.Header().Get("Content-Security-Policy"), "frame-ancestors") {
			t.Fatalf("bad slash redirect: %v", w.Header())
		}
	}
	page := request("GET", cid, prefix+"/start", "", "", 200)
	if !strings.Contains(page.Body.String(), "fetch('"+prefix+"/api')") || !strings.Contains(page.Body.String(), "USE_HDR = false") {
		t.Fatal(page.Body.String())
	}
	request("GET", "other", prefix+"/api?k=1", "", "", 401)
	if w := request("GET", cid, prefix+"/api?k=1", "", "", 200); w.Body.String() != "ok" {
		t.Fatal(w.Body.String())
	}
	request("POST", cid, prefix+"/_reset", "", "https://evil.example", 403)
	request("POST", cid, prefix+"/_reset", "", "https://"+candidatePreviewHostLabel(cid)+".preview.example.com", 200)
	request("GET", cid, prefix+"/start", "", "", 401)
	expired := auth("", "&embed=1")
	mgr.mu.Lock()
	mgr.sessions[strings.TrimPrefix(expired, "/_s/")].ExpiresAt = time.Time{}
	mgr.mu.Unlock()
	request("GET", cid, expired+"/start", "", "", 401)
}
