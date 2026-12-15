package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"agentflow/internal/codereview"
	"agentflow/internal/domain"
	"agentflow/internal/engine"
	"agentflow/internal/repo"
	"agentflow/internal/runtime"
	"agentflow/internal/tracker"
)

func TestParseForgePRURLAndRepoDetection(t *testing.T) {
	cases := []struct {
		url      string
		provider string
		fullPath string
		number   string
	}{
		{"https://github.com/octocat/hello-world/pull/42", "github", "octocat/hello-world", "42"},
		{"https://gitee.com/zhaozes/comp-upload-table-web-test/pulls/12", "gitee", "zhaozes/comp-upload-table-web-test", "12"},
		{"http://192.168.33.139:3000/cloudwave/ai-seat-gateway/pulls/7", "gitea", "cloudwave/ai-seat-gateway", "7"},
		{"http://gitbucket.local:8080/cloudwave/app/pull/15", "gitbucket", "cloudwave/app", "15"},
		{"https://bitbucket.org/team/repo/pull-requests/9", "bitbucket", "team/repo", "9"},
		{"https://bb.corp.internal/projects/CORE/repos/gateway/pull-requests/12", "bitbucket_server", "CORE/gateway", "12"},
		{"https://gitlab.corp.internal/platform/sub/service/-/merge_requests/88", "gitlab", "platform/sub/service", "88"},
	}
	for _, tc := range cases {
		ref, ok := parseForgePRURL(tc.url)
		if !ok {
			t.Fatalf("expected parseForgePRURL(%q) to succeed", tc.url)
		}
		if ref.Provider != tc.provider || ref.FullPath != tc.fullPath || ref.Number != tc.number {
			t.Fatalf("parseForgePRURL(%q) = %+v, want provider=%s path=%s num=%s", tc.url, ref, tc.provider, tc.fullPath, tc.number)
		}
	}

	if _, ok := parseForgePRURL("https://github.com/../evil/pull/1"); ok {
		t.Fatal("expected path traversal URL to be rejected")
	}

	// Verify ai-seat-gateway style repo (provider:"https", no GongfengProjectID) parses cleanly as Gitea.
	gwRepo := domain.Repository{
		ID:            "repo-gw",
		ProjectID:     "ai-seat-gateway-734r",
		Provider:      "https",
		WebURL:        "http://192.168.33.139:3000/cloudwave/ai-seat-gateway",
		CloneURL:      "http://192.168.33.139:3000/cloudwave/ai-seat-gateway",
		DefaultBranch: "main",
	}
	fr, ok := parseForgeRepoFromRepository(gwRepo)
	if !ok || fr.Provider != "gitea" || fr.FullPath != "cloudwave/ai-seat-gateway" || fr.Host != "192.168.33.139:3000" {
		t.Fatalf("unexpected parsed gwRepo: ok=%v fr=%+v", ok, fr)
	}

	// Verify GitBucket /git/<owner>/<repo>.git URL parses cleanly.
	gbRepo := domain.Repository{
		ID:       "repo-gb",
		Provider: "https",
		WebURL:   "http://10.0.0.5:8080/gitbucket/team/demo",
		CloneURL: "http://10.0.0.5:8080/git/team/demo.git",
	}
	frGB, ok := parseForgeRepoFromRepository(gbRepo)
	if !ok || frGB.Provider != "gitbucket" || frGB.FullPath != "team/demo" {
		t.Fatalf("unexpected parsed gitbucket repo: ok=%v fr=%+v", ok, frGB)
	}

	giteeRepo := domain.Repository{
		ID:            "repo-gitee",
		Provider:      "https",
		WebURL:        "https://gitee.com/zhaozes/comp-upload-table-web-test",
		CloneURL:      "https://gitee.com/zhaozes/comp-upload-table-web-test",
		DefaultBranch: "master",
	}
	frGT, ok := parseForgeRepoFromRepository(giteeRepo)
	if !ok || frGT.Provider != "gitee" || frGT.FullPath != "zhaozes/comp-upload-table-web-test" || frGT.Host != "gitee.com" {
		t.Fatalf("unexpected parsed gitee repo: ok=%v fr=%+v", ok, frGT)
	}
}

func TestForgePRFlow_GiteaAndGitBucketAndGitLabAndBitbucket(t *testing.T) {
	ctx := context.Background()

	// 0. Gitee mock server + token verification
	t.Run("Gitee", func(t *testing.T) {
		var mu sync.Mutex
		var createdTitle, commentBody string
		var mergedCalled bool
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			defer mu.Unlock()
			switch {
			case r.Method == http.MethodGet && r.URL.Path == "/api/v5/user" && r.URL.Query().Get("access_token") == "gitee-pat":
				_, _ = w.Write([]byte(`{"login":"zhaoze"}`))
			case r.Method == http.MethodGet && r.URL.Path == "/api/v5/repos/zhaozes/demo/pulls":
				_, _ = w.Write([]byte(`[]`))
			case r.Method == http.MethodPost && r.URL.Path == "/api/v5/repos/zhaozes/demo/pulls":
				var in map[string]string
				_ = json.NewDecoder(r.Body).Decode(&in)
				if in["access_token"] != "gitee-pat" {
					http.Error(w, "unauthorized", http.StatusUnauthorized)
					return
				}
				createdTitle = in["title"]
				w.WriteHeader(http.StatusCreated)
				_, _ = w.Write([]byte(`{"number":6,"html_url":"https://gitee.com/zhaozes/demo/pulls/6"}`))
			case r.Method == http.MethodGet && r.URL.Path == "/api/v5/repos/zhaozes/demo/pulls/6/comments":
				_, _ = w.Write([]byte(`[]`))
			case r.Method == http.MethodPost && r.URL.Path == "/api/v5/repos/zhaozes/demo/pulls/6/comments":
				var in map[string]string
				_ = json.NewDecoder(r.Body).Decode(&in)
				commentBody = in["body"]
				w.WriteHeader(http.StatusCreated)
				_, _ = w.Write([]byte(`{"id":88}`))
			case r.Method == http.MethodPut && r.URL.Path == "/api/v5/repos/zhaozes/demo/pulls/6/merge":
				var in map[string]any
				_ = json.NewDecoder(r.Body).Decode(&in)
				if in["access_token"] != "gitee-pat" {
					http.Error(w, "unauthorized", http.StatusUnauthorized)
					return
				}
				mergedCalled = true
				_, _ = w.Write([]byte(`{"merged":true}`))
			default:
				http.NotFound(w, r)
			}
		}))
		defer ts.Close()

		oldVerify := giteeVerifyBase
		oldVerifyClient := gitHTTPVerifyClient
		oldForgeBase := forgeTestAPIBase
		giteeVerifyBase = ts.URL
		gitHTTPVerifyClient = func() *http.Client { return ts.Client() }
		forgeTestAPIBase = ts.URL
		defer func() {
			giteeVerifyBase = oldVerify
			gitHTTPVerifyClient = oldVerifyClient
			forgeTestAPIBase = oldForgeBase
		}()

		vres := verifyGitHTTPToken(ctx, domain.GitHTTPCredentialSecret{
			GitHTTPCredential: domain.GitHTTPCredential{Host: "gitee.com", Platform: domain.GitPlatformOther},
			Token:             "gitee-pat",
		})
		if !vres.Valid || vres.Login != "zhaoze" {
			t.Fatalf("expected valid gitee token verification, got %+v", vres)
		}

		fr := gitForgeRepo{Provider: "gitee", Origin: "https://gitee.com", Host: "gitee.com", Owner: "zhaozes", Repo: "demo", FullPath: "zhaozes/demo"}
		mr, err := forgeCreateOrFindPR(ctx, fr, "oauth2", "gitee-pat", "feat/ui", "master", "Upgrade Vue3", "review body")
		if err != nil || mr.IID != 6 || createdTitle != "Upgrade Vue3" {
			t.Fatalf("Gitee create PR failed: mr=%+v err=%v title=%q", mr, err, createdTitle)
		}
		ref, okRef := parseForgePRURL(mr.URL)
		if !okRef || ref.Provider != "gitee" {
			t.Fatalf("expected gitee PR ref, got ok=%v ref=%+v", okRef, ref)
		}
		cURL, err := forgeUpsertPRComment(ctx, ref, "oauth2", "gitee-pat", "<!-- marker -->", "<!-- marker -->\nGitee OK")
		if err != nil || !strings.Contains(cURL, "#note_88") || !strings.Contains(commentBody, "Gitee OK") {
			t.Fatalf("Gitee comment failed: url=%q err=%v body=%q", cURL, err, commentBody)
		}
		mergedURL, err := forgeMergePR(ctx, fr, "oauth2", "gitee-pat", "feat/ui", "master", "Merge Vue3", "evidence")
		if err != nil || !mergedCalled || !strings.HasSuffix(mergedURL, "/pulls/6") {
			t.Fatalf("Gitee merge failed: url=%q err=%v mergedCalled=%v", mergedURL, err, mergedCalled)
		}
	})

	// 1. Gitea mock server
	t.Run("Gitea", func(t *testing.T) {
		var mu sync.Mutex
		var createdTitle, commentBody string
		var mergedCalled bool
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "token gitea-pat" {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			mu.Lock()
			defer mu.Unlock()
			switch {
			case r.Method == http.MethodGet && r.URL.Path == "/api/v1/repos/cloudwave/ai-seat-gateway/pulls":
				_, _ = w.Write([]byte(`[]`))
			case r.Method == http.MethodPost && r.URL.Path == "/api/v1/repos/cloudwave/ai-seat-gateway/pulls":
				var in map[string]string
				_ = json.NewDecoder(r.Body).Decode(&in)
				createdTitle = in["title"]
				w.WriteHeader(http.StatusCreated)
				_, _ = w.Write([]byte(`{"number":5,"html_url":"http://` + r.Host + `/cloudwave/ai-seat-gateway/pulls/5"}`))
			case r.Method == http.MethodGet && r.URL.Path == "/api/v1/repos/cloudwave/ai-seat-gateway/issues/5/comments":
				_, _ = w.Write([]byte(`[]`))
			case r.Method == http.MethodPost && r.URL.Path == "/api/v1/repos/cloudwave/ai-seat-gateway/issues/5/comments":
				var in map[string]string
				_ = json.NewDecoder(r.Body).Decode(&in)
				commentBody = in["body"]
				w.WriteHeader(http.StatusCreated)
				_, _ = w.Write([]byte(`{"id":91,"html_url":"http://` + r.Host + `/cloudwave/ai-seat-gateway/pulls/5#issuecomment-91"}`))
			case r.Method == http.MethodPost && r.URL.Path == "/api/v1/repos/cloudwave/ai-seat-gateway/pulls/5/merge":
				mergedCalled = true
				_, _ = w.Write([]byte(`{}`))
			default:
				http.NotFound(w, r)
			}
		}))
		defer ts.Close()

		u, _ := url.Parse(ts.URL)
		fr := gitForgeRepo{Provider: "gitea", Origin: ts.URL, Host: u.Host, Owner: "cloudwave", Repo: "ai-seat-gateway", FullPath: "cloudwave/ai-seat-gateway"}
		mr, err := forgeCreateOrFindPR(ctx, fr, "liyibin", "gitea-pat", "feat/log", "main", "Optimize logging", "review body")
		if err != nil || mr.IID != 5 || createdTitle != "Optimize logging" {
			t.Fatalf("Gitea create PR failed: mr=%+v err=%v title=%q", mr, err, createdTitle)
		}
		ref, _ := parseForgePRURL(mr.URL)
		cURL, err := forgeUpsertPRComment(ctx, ref, "liyibin", "gitea-pat", "<!-- marker -->", "<!-- marker -->\nOK")
		if err != nil || !strings.Contains(cURL, "#issuecomment-91") || !strings.Contains(commentBody, "OK") {
			t.Fatalf("Gitea comment failed: url=%q err=%v body=%q", cURL, err, commentBody)
		}
		mergedURL, err := forgeMergePR(ctx, fr, "liyibin", "gitea-pat", "feat/log", "main", "Merge log", "evidence")
		if err != nil || !mergedCalled || !strings.HasSuffix(mergedURL, "/pulls/5") {
			t.Fatalf("Gitea merge failed: url=%q err=%v mergedCalled=%v", mergedURL, err, mergedCalled)
		}
	})

	// 2. GitBucket mock server
	t.Run("GitBucket", func(t *testing.T) {
		var mergedPut bool
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "token gb-pat" {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			switch {
			case r.Method == http.MethodGet && r.URL.Path == "/api/v3/repos/team/demo/pulls":
				_, _ = w.Write([]byte(`[]`))
			case r.Method == http.MethodPost && r.URL.Path == "/api/v3/repos/team/demo/pulls":
				w.WriteHeader(http.StatusCreated)
				_, _ = w.Write([]byte(`{"number":3,"html_url":"` + "http://" + r.Host + `/team/demo/pull/3"}`))
			case r.Method == http.MethodPut && r.URL.Path == "/api/v3/repos/team/demo/pulls/3/merge":
				mergedPut = true
				_, _ = w.Write([]byte(`{"merged":true}`))
			default:
				http.NotFound(w, r)
			}
		}))
		defer ts.Close()

		u, _ := url.Parse(ts.URL)
		fr := gitForgeRepo{Provider: "gitbucket", Origin: ts.URL, Host: u.Host, Owner: "team", Repo: "demo", FullPath: "team/demo"}
		mURL, err := forgeMergePR(ctx, fr, "alice", "gb-pat", "feat/a", "main", "Title", "Body")
		if err != nil || !mergedPut || !strings.HasSuffix(mURL, "/pull/3") {
			t.Fatalf("GitBucket merge failed: url=%q err=%v put=%v", mURL, err, mergedPut)
		}
	})

	// 3. GitLab mock server (supports subgroup encoded path + PRIVATE-TOKEN)
	t.Run("GitLab", func(t *testing.T) {
		var notePosted, mrMerged bool
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("PRIVATE-TOKEN") != "gl-pat" {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			p := r.URL.EscapedPath()
			switch {
			case r.Method == http.MethodGet && strings.Contains(p, "/api/v4/projects/grp%2Fsub%2Fsvc/merge_requests") && !strings.HasSuffix(p, "/notes"):
				_, _ = w.Write([]byte(`[]`))
			case r.Method == http.MethodPost && strings.HasSuffix(p, "/api/v4/projects/grp%2Fsub%2Fsvc/merge_requests"):
				w.WriteHeader(http.StatusCreated)
				_, _ = w.Write([]byte(`{"iid":11,"web_url":"http://` + r.Host + `/grp/sub/svc/-/merge_requests/11"}`))
			case r.Method == http.MethodGet && strings.HasSuffix(p, "/merge_requests/11/notes"):
				_, _ = w.Write([]byte(`[]`))
			case r.Method == http.MethodPost && strings.HasSuffix(p, "/merge_requests/11/notes"):
				notePosted = true
				w.WriteHeader(http.StatusCreated)
				_, _ = w.Write([]byte(`{"id":77}`))
			case r.Method == http.MethodPut && strings.HasSuffix(p, "/merge_requests/11/merge"):
				mrMerged = true
				_, _ = w.Write([]byte(`{"state":"merged"}`))
			default:
				http.NotFound(w, r)
			}
		}))
		defer ts.Close()

		u, _ := url.Parse(ts.URL)
		fr := gitForgeRepo{Provider: "gitlab", Origin: ts.URL, Host: u.Host, Owner: "grp/sub", Repo: "svc", FullPath: "grp/sub/svc"}
		mr, err := forgeCreateOrFindPR(ctx, fr, "alice", "gl-pat", "feat/x", "main", "GL MR", "body")
		if err != nil || mr.IID != 11 {
			t.Fatalf("GitLab MR create failed: %+v err=%v", mr, err)
		}
		ref, _ := parseForgePRURL(mr.URL)
		cURL, err := forgeUpsertPRComment(ctx, ref, "alice", "gl-pat", "m1", "m1 body")
		if err != nil || !notePosted || !strings.Contains(cURL, "#note_77") {
			t.Fatalf("GitLab comment failed: %q err=%v", cURL, err)
		}
		if _, err := forgeMergePR(ctx, fr, "alice", "gl-pat", "feat/x", "main", "GL Merge", "body"); err != nil || !mrMerged {
			t.Fatalf("GitLab merge failed: err=%v merged=%v", err, mrMerged)
		}
	})

	// 4. Bitbucket Cloud mock server
	t.Run("BitbucketCloud", func(t *testing.T) {
		var bbMerged bool
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.Method == http.MethodGet && r.URL.Path == "/2.0/repositories/ws/app/pullrequests":
				_, _ = w.Write([]byte(`{"values":[]}`))
			case r.Method == http.MethodPost && r.URL.Path == "/2.0/repositories/ws/app/pullrequests":
				w.WriteHeader(http.StatusCreated)
				_, _ = w.Write([]byte(`{"id":8,"links":{"html":{"href":"http://` + r.Host + `/ws/app/pull-requests/8"}}}`))
			case r.Method == http.MethodPost && r.URL.Path == "/2.0/repositories/ws/app/pullrequests/8/merge":
				bbMerged = true
				_, _ = w.Write([]byte(`{"state":"MERGED"}`))
			default:
				http.NotFound(w, r)
			}
		}))
		defer ts.Close()

		u, _ := url.Parse(ts.URL)
		fr := gitForgeRepo{Provider: "bitbucket", Origin: ts.URL, Host: u.Host, Owner: "ws", Repo: "app", FullPath: "ws/app"}
		mURL, err := forgeMergePR(ctx, fr, "bbuser", "bb-app-pw", "feat/bb", "main", "BB PR", "desc")
		if err != nil || !bbMerged || !strings.HasSuffix(mURL, "/pull-requests/8") {
			t.Fatalf("Bitbucket merge failed: url=%q err=%v merged=%v", mURL, err, bbMerged)
		}
	})
}

func TestDeliverPRDetectsHTTPSGiteaRepoWithoutGongfengID(t *testing.T) {
	t.Setenv("AGENTFLOW_AUTH_REQUIRED", "1")
	t.Setenv("AGENTFLOW_SESSION_SECRET", "gitea-e2e-secret")
	t.Setenv("WEBUDDY_SIGNUP_ENABLED", "1")
	t.Setenv("WEBUDDY_UPLOADED_REPOS_DIR", t.TempDir())

	origTenantStore := defaultTenantStore
	defaultTenantStore = &tenantStore{path: filepath.Join(t.TempDir(), "tenants.json")}
	t.Cleanup(func() { defaultTenantStore = origTenantStore })

	var prCreated, prCommented, prMerged bool
	giteaTS := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/repos/cloudwave/ai-seat-gateway/pulls":
			if !prCreated {
				_, _ = w.Write([]byte(`[]`))
				return
			}
			_, _ = w.Write([]byte(fmt.Sprintf(`[{"number":2,"html_url":"http://%s/cloudwave/ai-seat-gateway/pulls/2","state":"open","head":{"ref":"feature/log-opt"},"base":{"ref":"main"}}]`, r.Host)))
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/repos/cloudwave/ai-seat-gateway/pulls":
			prCreated = true
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(fmt.Sprintf(`{"number":2,"html_url":"http://%s/cloudwave/ai-seat-gateway/pulls/2"}`, r.Host)))
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/repos/cloudwave/ai-seat-gateway/issues/2/comments":
			_, _ = w.Write([]byte(`[]`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/repos/cloudwave/ai-seat-gateway/issues/2/comments":
			prCommented = true
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(fmt.Sprintf(`{"id":31,"html_url":"http://%s/cloudwave/ai-seat-gateway/pulls/2#issuecomment-31"}`, r.Host)))
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/repos/cloudwave/ai-seat-gateway/pulls/2/merge":
			prMerged = true
			_, _ = w.Write([]byte(`{}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer giteaTS.Close()

	store, err := repo.OpenTest()
	if err != nil {
		t.Fatalf("OpenTest: %v", err)
	}
	defer store.Close()

	srv := New(store, engine.New(store, runtime.NewManager(filepath.Join(t.TempDir(), "workspaces"))), tracker.NewService(), "", "")

	doAuthed := func(method, path string, body any, ck *http.Cookie) *httptest.ResponseRecorder {
		var buf bytes.Buffer
		if body != nil {
			_ = json.NewEncoder(&buf).Encode(body)
		}
		req := httptest.NewRequest(method, "http://example.com"+path, &buf)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", "http://example.com")
		if ck != nil {
			req.AddCookie(ck)
		}
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, req)
		return w
	}

	wReg := doAuthed(http.MethodPost, "/api/auth/register", map[string]any{"login": "liyibin", "password": "Passw0rd1!", "name": "Liyibin"}, nil)
	if wReg.Code != http.StatusOK {
		t.Fatalf("register failed: %d %s", wReg.Code, wReg.Body.String())
	}
	var regOut struct {
		User struct {
			ID int64 `json:"id"`
		} `json:"user"`
	}
	_ = json.Unmarshal(wReg.Body.Bytes(), &regOut)
	var ck *http.Cookie
	for _, c := range wReg.Result().Cookies() {
		if c.Name == authCookieName {
			ck = c
			break
		}
	}

	origTestClient := forgeTestHTTPClient
	forgeTestHTTPClient = &http.Client{
		Timeout: 10 * time.Second,
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
				return (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, network, giteaTS.Listener.Addr().String())
			},
		},
	}
	t.Cleanup(func() { forgeTestHTTPClient = origTestClient })

	giteaBase := "http://gitea.lan.internal:3000"
	if err := store.SaveGitHTTPCredential(regOut.User.ID, "", domain.GitHTTPCredentialSecret{
		GitHTTPCredential: domain.GitHTTPCredential{
			Host:     "gitea.lan.internal:3000",
			Username: "liyibin",
		},
		Token: "gitea-live-pat",
	}); err != nil {
		t.Fatalf("SaveGitHTTPCredential: %v", err)
	}

	if wProj := doAuthed(http.MethodPost, "/api/projects", map[string]any{"id": "gw-proj", "name": "ai-seat-gateway"}, ck); wProj.Code != http.StatusOK {
		t.Fatalf("create project: %d %s", wProj.Code, wProj.Body.String())
	}

	// Upload a local snapshot so we have a real git repository on disk, and attach a Gitea HTTPS repo record.
	v1 := buildTestZip(t, map[string]string{"main.go": "package main\nfunc main(){}\n"})
	wUp1 := uploadArchiveReqWithCookie(t, srv, "gw-proj", "v1.zip", v1, ck)
	var upRes struct {
		LocalPath string `json:"localPath"`
	}
	_ = json.Unmarshal(wUp1.Body.Bytes(), &upRes)
	v1Head := runGitCmd(t, upRes.LocalPath, "rev-parse", "HEAD")

	v2 := buildTestZip(t, map[string]string{"main.go": "package main\nfunc main(){ println(\"ok\") }\n"})
	_ = uploadArchiveReqWithCookie(t, srv, "gw-proj", "v2.zip", v2, ck)
	v2Head := runGitCmd(t, upRes.LocalPath, "rev-parse", "HEAD")
	runGitCmd(t, upRes.LocalPath, "checkout", "-B", "feature/log-opt")

	if err := store.PutRepository(domain.Repository{
		ID:            "repo-gw-gitea",
		ProjectID:     "gw-proj",
		Provider:      "https",
		Name:          "ai-seat-gateway",
		WebURL:        giteaBase + "/cloudwave/ai-seat-gateway",
		CloneURL:      giteaBase + "/cloudwave/ai-seat-gateway",
		DefaultBranch: "main",
		LocalPath:     upRes.LocalPath,
	}); err != nil {
		t.Fatalf("PutRepository: %v", err)
	}

	wRev := doAuthed(http.MethodPost, "/api/codereview/reviews", map[string]any{
		"projectId": "gw-proj",
		"repoPath":  upRes.LocalPath,
		"baseRef":   v1Head,
		"headRef":   v2Head,
	}, ck)
	if wRev.Code != http.StatusOK {
		t.Fatalf("create review: %d %s", wRev.Code, wRev.Body.String())
	}
	var rev struct {
		ID      string `json:"id"`
		Binding string `json:"binding"`
	}
	_ = json.Unmarshal(wRev.Body.Bytes(), &rev)

	wFB := doAuthed(http.MethodPost, "/api/codereview/reviews/"+rev.ID+"/feedback", map[string]any{
		"requestId": "req-gw-1",
		"binding":   rev.Binding,
		"decision":  "approve",
		"minutes":   2,
		"findings":  []map[string]any{},
		"missed":    []string{},
		"note":      "LGTM",
	}, ck)
	if wFB.Code != http.StatusOK {
		t.Fatalf("feedback failed: %d %s", wFB.Code, wFB.Body.String())
	}

	wGet := doAuthed(http.MethodGet, "/api/codereview/reviews/"+rev.ID, nil, ck)
	var det codereview.ReviewDetail
	_ = json.Unmarshal(wGet.Body.Bytes(), &det)
	if det.Delivery == nil || det.Delivery.DeliveryMode != "remote_pr" || det.Delivery.RemoteProvider != "gitea" || !det.Delivery.CanDeliverPR || det.Delivery.SourceBranch != "feature/log-opt" {
		t.Fatalf("unexpected delivery context for Gitea repo: %+v", det.Delivery)
	}

	wDeliv := doAuthed(http.MethodPost, "/api/codereview/reviews/"+rev.ID+"/deliver-pr", map[string]any{}, ck)
	if wDeliv.Code != http.StatusOK || !prCreated {
		t.Fatalf("deliver-pr failed: code=%d body=%s prCreated=%v", wDeliv.Code, wDeliv.Body.String(), prCreated)
	}

	wComment := doAuthed(http.MethodPost, "/api/codereview/reviews/"+rev.ID+"/publish-pr-comment", map[string]any{
		"prUrl": giteaBase + "/cloudwave/ai-seat-gateway/pulls/2",
	}, ck)
	if wComment.Code != http.StatusOK || !prCommented {
		t.Fatalf("publish-pr-comment failed: code=%d body=%s prCommented=%v", wComment.Code, wComment.Body.String(), prCommented)
	}

	// Cross-repo guard must return 403.
	wBadComment := doAuthed(http.MethodPost, "/api/codereview/reviews/"+rev.ID+"/publish-pr-comment", map[string]any{
		"prUrl": giteaBase + "/evil/other/pulls/2",
	}, ck)
	if wBadComment.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for unbound repo PR comment, got %d %s", wBadComment.Code, wBadComment.Body.String())
	}

	wMerge := doAuthed(http.MethodPost, "/api/codereview/reviews/"+rev.ID+"/merge-pr", map[string]any{}, ck)
	if wMerge.Code != http.StatusOK || !prMerged {
		t.Fatalf("merge-pr failed: code=%d body=%s prMerged=%v", wMerge.Code, wMerge.Body.String(), prMerged)
	}
}

func TestLoosePolicyAllowsLANGiteaCredentialAndBlocksLoopbackSSRF(t *testing.T) {
	f := cvBNewHTTPFixture(t)
	if err := f.s.PutProject(domain.Project{ID: "lan-proj", OwnerID: f.user.ID, Name: "LAN Proj"}); err != nil {
		t.Fatalf("PutProject: %v", err)
	}
	if err := f.s.PutRepository(domain.Repository{
		ID:        "repo-lan-gitea",
		ProjectID: "lan-proj",
		Provider:  "https",
		Name:      "ai-seat-gateway",
		WebURL:    "http://192.168.33.139:3000/cloudwave/ai-seat-gateway",
		CloneURL:  "http://192.168.33.139:3000/cloudwave/ai-seat-gateway",
	}); err != nil {
		t.Fatalf("PutRepository: %v", err)
	}
	endpoint := fmt.Sprintf("/api/users/%d/git-http-credentials", f.user.ID)

	// Bound LAN Gitea host (IP + HTTP + port) must succeed cleanly.
	wOK := cvBRequest(t, f, http.MethodPut, endpoint, map[string]any{
		"host":     "http://192.168.33.139:3000/",
		"name":     "LAN Gitea",
		"username": "liyibin",
		"token":    "lan-gitea-pat",
	}, true)
	if wOK.Code != http.StatusOK {
		t.Fatalf("expected bound LAN Gitea host to succeed, got %d %s", wOK.Code, wOK.Body.String())
	}
	got, ok := f.s.GitHTTPCredentialForHost(context.Background(), f.user.ID, "192.168.33.139:3000")
	if !ok || got.Token != "lan-gitea-pat" || got.Host != "192.168.33.139:3000" {
		t.Fatalf("failed to resolve LAN credential: ok=%v got=%+v", ok, got.GitHTTPCredential)
	}

	// Unbound IP or SSRF loopback/metadata hosts MUST still be rejected.
	for _, blockedHost := range []string{"10.0.0.1", "http://127.0.0.1:3000", "http://localhost:3000", "http://169.254.169.254"} {
		wBad := cvBRequest(t, f, http.MethodPut, endpoint, map[string]any{
			"host":  blockedHost,
			"name":  "Blocked",
			"token": "tok",
		}, true)
		if wBad.Code != http.StatusBadRequest {
			t.Fatalf("expected 400 for blocked/unbound host %q, got %d %s", blockedHost, wBad.Code, wBad.Body.String())
		}
	}
}

func TestCreateAndMergeRunPR_GiteeAndAlreadyPushedWorkBranch(t *testing.T) {
	f := cvBNewHTTPFixture(t)
	if err := f.s.PutProject(domain.Project{ID: "gitee-proj", OwnerID: f.user.ID, Name: "Gitee Proj"}); err != nil {
		t.Fatalf("PutProject: %v", err)
	}
	if err := f.s.PutRepository(domain.Repository{
		ID:            "repo-gitee-1",
		ProjectID:     "gitee-proj",
		Provider:      "https",
		Name:          "comp-upload-table-web-test",
		WebURL:        "https://gitee.com/zhaozes/comp-upload-table-web-test",
		CloneURL:      "https://gitee.com/zhaozes/comp-upload-table-web-test",
		DefaultBranch: "master",
	}); err != nil {
		t.Fatalf("PutRepository: %v", err)
	}
	if err := f.s.SaveGitHTTPCredentialFlexible(f.user.ID, "", domain.GitHTTPCredentialSecret{
		GitHTTPCredential: domain.GitHTTPCredential{
			Name:     "Gitee PAT",
			Platform: domain.GitPlatformOther,
			Host:     "gitee.com",
			Username: "zhaoze",
		},
		Token: "gitee-secret-pat",
	}); err != nil {
		t.Fatalf("SaveGitHTTPCredentialFlexible: %v", err)
	}

	// Build a local bare repo seeded with README.md on master, and compute a real unified diff.
	bareDir := filepath.Join(t.TempDir(), "bare.git")
	runGitCmd(t, "", "init", "--bare", "--initial-branch=master", bareDir)
	workSeed := t.TempDir()
	runGitCmd(t, "", "clone", bareDir, workSeed)
	runGitCmd(t, workSeed, "config", "user.name", "Tester")
	runGitCmd(t, workSeed, "config", "user.email", "tester@example.com")
	if err := os.WriteFile(filepath.Join(workSeed, "README.md"), []byte("# Base\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitCmd(t, workSeed, "add", "README.md")
	runGitCmd(t, workSeed, "commit", "-m", "init master")
	runGitCmd(t, workSeed, "push", "-u", "origin", "master")

	// Prepare a patch in a temporary branch without pushing it yet (Case A).
	if err := os.WriteFile(filepath.Join(workSeed, "README.md"), []byte("# Base\n\nUpdated by SOP\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	patchBytes := []byte("diff --git a/README.md b/README.md\n--- a/README.md\n+++ b/README.md\n@@ -1 +1,3 @@\n # Base\n+\n+Updated by SOP\n")
	// Reset workSeed and push an already-committed feature branch for Case B (no patch artifact).
	runGitCmd(t, workSeed, "checkout", "--", "README.md")
	runGitCmd(t, workSeed, "checkout", "-b", "feature/coding-done")
	if err := os.WriteFile(filepath.Join(workSeed, "coding.txt"), []byte("coded directly\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitCmd(t, workSeed, "add", "coding.txt")
	runGitCmd(t, workSeed, "commit", "-m", "coding commit")
	runGitCmd(t, workSeed, "push", "-u", "origin", "feature/coding-done")

	var mu sync.Mutex
	prSeq := 0
	var createdHeads []string
	var mergedPRs []string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v5/repos/zhaozes/comp-upload-table-web-test/pulls":
			_, _ = w.Write([]byte(`[]`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/v5/repos/zhaozes/comp-upload-table-web-test/pulls":
			var in map[string]string
			_ = json.NewDecoder(r.Body).Decode(&in)
			prSeq++
			createdHeads = append(createdHeads, in["head"]+"->"+in["base"])
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(fmt.Sprintf(`{"number":%d,"html_url":"https://gitee.com/zhaozes/comp-upload-table-web-test/pulls/%d"}`, prSeq, prSeq)))
		case r.Method == http.MethodPut && strings.HasSuffix(r.URL.Path, "/merge"):
			mergedPRs = append(mergedPRs, r.URL.Path)
			_, _ = w.Write([]byte(`{"merged":true}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer ts.Close()

	oldForgeBase := forgeTestAPIBase
	oldRewrite := gitTestRepoRewrite
	forgeTestAPIBase = ts.URL
	gitTestRepoRewrite = func(raw string) string {
		if strings.Contains(raw, "gitee.com/zhaozes/comp-upload-table-web-test") {
			return bareDir
		}
		return raw
	}
	t.Cleanup(func() {
		forgeTestAPIBase = oldForgeBase
		gitTestRepoRewrite = oldRewrite
	})

	// Case A: SOP run with repository-patch creates PR on Gitee and updates Issue, then merges via merge-pr.
	if err := f.s.PutIssue(domain.Issue{
		ID:        "iss-gitee-a",
		ProjectID: "gitee-proj",
		Number:    1,
		Title:     "Upgrade component to Vue 3",
		Status:    "in_progress",
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.s.PutRun(domain.Run{
		ID:               "run-gitee-patch",
		Status:           "succeeded",
		WorkflowID:       "pstack-verifiable-delivery",
		WorkflowSnapshot: domain.WorkflowDefinition{ID: "pstack-verifiable-delivery", ProjectID: "gitee-proj", Name: "小步交付 SOP"},
		ExecutionContext: domain.TelemetryContext{
			ProjectID:         "gitee-proj",
			IssueID:           "iss-gitee-a",
			ResponsibleUserID: f.user.ID,
		},
		Repository: domain.RepositoryContext{
			RepositoryID:  "repo-gitee-1",
			Name:          "comp-upload-table-web-test",
			Provider:      "https",
			WebURL:        "https://gitee.com/zhaozes/comp-upload-table-web-test",
			CloneURL:      "https://gitee.com/zhaozes/comp-upload-table-web-test",
			DefaultBranch: "master",
			BaseBranch:    "master",
		},
		Artifacts: []domain.Artifact{{
			ID:      "art-patch-1",
			NodeID:  "implement",
			Name:    "repository-patch",
			Content: "files 1\n\n--- unified diff ---\n" + string(patchBytes),
		}},
	}); err != nil {
		t.Fatal(err)
	}

	wCreate := cvBRequest(t, f, http.MethodPost, "/api/runs/run-gitee-patch/create-pr", map[string]any{}, true)
	if wCreate.Code != http.StatusOK || !strings.Contains(wCreate.Body.String(), "https://gitee.com/zhaozes/comp-upload-table-web-test/pulls/1") {
		t.Fatalf("create-pr Gitee patch flow failed: HTTP %d %s", wCreate.Code, wCreate.Body.String())
	}
	issAfter, _ := f.s.Issue("iss-gitee-a")
	if len(issAfter.DeliveryMRs) != 1 || issAfter.DeliveryMRs[0].URL != "https://gitee.com/zhaozes/comp-upload-table-web-test/pulls/1" {
		t.Fatalf("expected issue delivery MR linked, got %+v", issAfter.DeliveryMRs)
	}

	wMerge := cvBRequest(t, f, http.MethodPost, "/api/runs/run-gitee-patch/merge-pr", map[string]any{}, true)
	if wMerge.Code != http.StatusOK || len(mergedPRs) != 1 {
		t.Fatalf("merge-pr Gitee flow failed: HTTP %d %s merged=%v", wMerge.Code, wMerge.Body.String(), mergedPRs)
	}

	// Case B: Conversation workspace / post-coding run without repository-patch, with remote workBranch already pushed.
	if err := f.s.PutRun(domain.Run{
		ID:               "run-gitee-coding",
		Kind:             domain.RunKindWorkspace,
		Status:           "waiting",
		WorkflowSnapshot: domain.WorkflowDefinition{ProjectID: "gitee-proj"},
		ExecutionContext: domain.TelemetryContext{
			ProjectID:         "gitee-proj",
			ResponsibleUserID: f.user.ID,
		},
		Repository: domain.RepositoryContext{
			RepositoryID:  "repo-gitee-1",
			Name:          "comp-upload-table-web-test",
			Provider:      "https",
			WebURL:        "https://gitee.com/zhaozes/comp-upload-table-web-test",
			CloneURL:      "https://gitee.com/zhaozes/comp-upload-table-web-test",
			DefaultBranch: "master",
			BaseBranch:    "master",
			WorkBranch:    "feature/coding-done",
		},
	}); err != nil {
		t.Fatal(err)
	}
	wCreateB := cvBRequest(t, f, http.MethodPost, "/api/runs/run-gitee-coding/create-pr", map[string]any{}, true)
	if wCreateB.Code != http.StatusOK || !strings.Contains(wCreateB.Body.String(), "https://gitee.com/zhaozes/comp-upload-table-web-test/pulls/2") {
		t.Fatalf("create-pr Gitee post-coding branch flow failed: HTTP %d %s", wCreateB.Code, wCreateB.Body.String())
	}
	if len(createdHeads) != 2 || createdHeads[1] != "feature/coding-done->master" {
		t.Fatalf("unexpected PR heads: %v", createdHeads)
	}
}
