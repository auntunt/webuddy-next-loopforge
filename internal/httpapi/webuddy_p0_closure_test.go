package httpapi

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"agentflow/internal/domain"
	"agentflow/internal/engine"
	"agentflow/internal/repo"
	"agentflow/internal/runtime"
	"agentflow/internal/tracker"
)

func buildTestZip(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, content := range files {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatalf("zip create %s: %v", name, err)
		}
		if _, err := w.Write([]byte(content)); err != nil {
			t.Fatalf("zip write %s: %v", name, err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("zip close: %v", err)
	}
	return buf.Bytes()
}

func uploadArchiveReq(t *testing.T, srv http.Handler, projectID, filename string, zipBytes []byte) *httptest.ResponseRecorder {
	return uploadArchiveReqWithCookie(t, srv, projectID, filename, zipBytes, nil)
}

func uploadArchiveReqWithCookie(t *testing.T, srv http.Handler, projectID, filename string, zipBytes []byte, ck *http.Cookie) *httptest.ResponseRecorder {
	t.Helper()
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	part, err := mw.CreateFormFile("file", filename)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := part.Write(zipBytes); err != nil {
		t.Fatal(err)
	}
	_ = mw.Close()

	req := httptest.NewRequest(http.MethodPost, "http://example.com/api/webuddy/projects/"+projectID+"/upload-archive", &body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("Origin", "http://example.com")
	if ck != nil {
		req.AddCookie(ck)
	}
	w := httptest.NewRecorder()
	srv.ServeHTTP(w, req)
	return w
}

func runGitCmd(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=Tester",
		"GIT_AUTHOR_EMAIL=test@example.com",
		"GIT_COMMITTER_NAME=Tester",
		"GIT_COMMITTER_EMAIL=test@example.com",
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v in %s failed: %v\n%s", args, dir, err, out)
	}
	return strings.TrimSpace(string(out))
}

func TestWebuddyP0ClosureWorkspaceAndReviewTamperProof(t *testing.T) {
	t.Setenv("AGENTFLOW_AUTH_REQUIRED", "0")
	t.Setenv("WEBUDDY_UPLOADED_REPOS_DIR", t.TempDir())

	// #5a: workspaceRepositoryRoots discovers ad-hoc git clones inside workspace subdirs.
	wsRoot := t.TempDir()
	clonedDir := filepath.Join(wsRoot, "ad-hoc-repo")
	if err := os.MkdirAll(clonedDir, 0o755); err != nil {
		t.Fatal(err)
	}
	runGitCmd(t, clonedDir, "init", "-b", "main")
	roots := workspaceRepositoryRoots(wsRoot, domain.Run{ID: "run-empty"})
	if len(roots) != 1 || roots[0].label != "ad-hoc-repo" || roots[0].path != clonedDir {
		t.Fatalf("expected ad-hoc subdir repo discovery, got %+v", roots)
	}

	// #5b: startConversationWorkspace pre-binds Provider=archive repo with existing LocalPath.
	archiveDir := t.TempDir()
	runGitCmd(t, archiveDir, "init", "-b", "main")
	_ = os.WriteFile(filepath.Join(archiveDir, "app.go"), []byte("package main\nfunc main() {}\n"), 0o644)
	runGitCmd(t, archiveDir, "add", "-A")
	runGitCmd(t, archiveDir, "commit", "-m", "init archive")

	store, err := repo.OpenTest()
	if err != nil {
		t.Fatalf("OpenTest: %v", err)
	}
	defer store.Close()

	if err := store.PutProject(domain.Project{ID: "proj-closure", Name: "Closure App"}); err != nil {
		t.Fatal(err)
	}
	if err := store.PutSandbox(domain.SandboxProfile{ID: "sb-closure", ProjectID: "proj-closure", Name: "sandbox", Driver: "native"}); err != nil {
		t.Fatal(err)
	}
	if err := store.PutRepository(domain.Repository{
		ID:            "repo-archive-closure",
		ProjectID:     "proj-closure",
		Provider:      "archive",
		Name:          "closure-zip",
		DefaultBranch: "main",
		LocalPath:     archiveDir,
	}); err != nil {
		t.Fatal(err)
	}

	eng := engine.New(store, runtime.NewManager(filepath.Join(t.TempDir(), "workspaces")))
	gw := &agentToolGateway{deps: &deps{repo: store, engine: eng}}
	wsRun, err := gw.startConversationWorkspace(
		&AgentToolSession{ProjectID: "proj-closure", UserID: 1},
		domain.AssistantSession{ID: "conv-1", ProjectID: "proj-closure"},
		"sb-closure",
	)
	if err != nil {
		t.Fatalf("startConversationWorkspace: %v", err)
	}
	if len(wsRun.RepositoryContexts()) != 1 || wsRun.RepositoryContexts()[0].RepositoryID != "repo-archive-closure" {
		t.Fatalf("expected archive repo pre-bound to conversation workspace, got %+v", wsRun.RepositoryContexts())
	}

	// #7 & #8: Archive upload/re-upload preserves git history, strips untrusted .git, excludes .tmh/.
	srv := New(store, eng, tracker.NewService(), "", "")

	v1 := buildTestZip(t, map[string]string{
		"demo/main.go":                   "package main\nfunc main() {}\n",
		"demo/.tmh/kb.db":                "sqlite-binary-stub",
		"demo/.git/hooks/post-checkout":  "#!/bin/sh\necho pwned\n",
	})
	wUp1 := uploadArchiveReq(t, srv, "proj-closure", "demo-v1.zip", v1)
	if wUp1.Code != http.StatusOK {
		t.Fatalf("upload v1 failed: %d %s", wUp1.Code, wUp1.Body.String())
	}
	var upRes struct {
		LocalPath string `json:"localPath"`
	}
	_ = json.Unmarshal(wUp1.Body.Bytes(), &upRes)
	if upRes.LocalPath == "" {
		t.Fatalf("expected localPath from upload v1: %s", wUp1.Body.String())
	}
	if _, err := os.Stat(filepath.Join(upRes.LocalPath, ".git", "hooks", "post-checkout")); err == nil {
		t.Fatal("uploaded .git/hooks/post-checkout must be stripped on archive import")
	}
	v1Head := runGitCmd(t, upRes.LocalPath, "rev-parse", "HEAD")

	v2 := buildTestZip(t, map[string]string{
		"demo/main.go":    "package main\nfunc main() { println(\"v2\") }\n",
		"demo/.tmh/kb.db": "sqlite-binary-stub-updated",
	})
	wUp2 := uploadArchiveReq(t, srv, "proj-closure", "demo-v2.zip", v2)
	if wUp2.Code != http.StatusOK {
		t.Fatalf("upload v2 failed: %d %s", wUp2.Code, wUp2.Body.String())
	}
	if count := runGitCmd(t, upRes.LocalPath, "rev-list", "--count", "HEAD"); count != "2" {
		t.Fatalf("expected archive re-upload to preserve commit history (count=2), got %q", count)
	}
	if tracked := runGitCmd(t, upRes.LocalPath, "ls-files", ".tmh"); tracked != "" {
		t.Fatalf(".tmh files must not be tracked in git, got %q", tracked)
	}
	v2Head := runGitCmd(t, upRes.LocalPath, "rev-parse", "HEAD")

	doReq := func(method, path string, body any) *httptest.ResponseRecorder {
		var buf bytes.Buffer
		if body != nil {
			_ = json.NewEncoder(&buf).Encode(body)
		}
		req := httptest.NewRequest(method, path, &buf)
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, req)
		return w
	}

	// #7a: Manual POST /api/codereview/reviews forces Source=manual and refuses forged verdict=pass.
	wManual := doReq(http.MethodPost, "/api/codereview/reviews", map[string]any{
		"projectId": "proj-closure",
		"repoPath":  upRes.LocalPath,
		"baseRef":   v1Head,
		"headRef":   v2Head,
		"writer":    "codex",
		"reviewer":  "claude-code",
		"verdict":   "pass",
	})
	if wManual.Code != http.StatusOK {
		t.Fatalf("create manual review failed: %d %s", wManual.Code, wManual.Body.String())
	}
	var manualRec struct {
		ID      string `json:"id"`
		Source  string `json:"source"`
		Verdict string `json:"verdict"`
	}
	_ = json.Unmarshal(wManual.Body.Bytes(), &manualRec)
	if manualRec.Source != "manual" || manualRec.Verdict == "pass" {
		t.Fatalf("expected manual review with source=manual and non-pass verdict, got %+v", manualRec)
	}

	// #7b: Create review with a blocking finding, confirm it valid -> deliver-pr returns 409.
	wFail := doReq(http.MethodPost, "/api/codereview/reviews", map[string]any{
		"projectId": "proj-closure",
		"repoPath":  upRes.LocalPath,
		"baseRef":   v1Head,
		"headRef":   v2Head,
		"blocking":  []string{"main.go:2 missing auth"},
	})
	if wFail.Code != http.StatusOK {
		t.Fatalf("create failing review failed: %d %s", wFail.Code, wFail.Body.String())
	}
	var failRec struct {
		ID      string `json:"id"`
		Binding string `json:"binding"`
	}
	_ = json.Unmarshal(wFail.Body.Bytes(), &failRec)
	wFBValid := doReq(http.MethodPost, "/api/codereview/reviews/"+failRec.ID+"/feedback", map[string]any{
		"requestId": "req-valid-1",
		"binding":   failRec.Binding,
		"minutes":   5,
		"findings":  []map[string]any{{"id": "blocking:0", "verdict": "valid", "reason": "确认缺失鉴权"}},
		"missed":    []string{},
		"note":      "需修复后再交付",
	})
	if wFBValid.Code != http.StatusOK {
		t.Fatalf("save valid blocking feedback failed: %d %s", wFBValid.Code, wFBValid.Body.String())
	}
	if wDeliv := doReq(http.MethodPost, "/api/codereview/reviews/"+failRec.ID+"/deliver-pr", map[string]any{}); wDeliv.Code != http.StatusConflict {
		t.Fatalf("deliver-pr must reject valid confirmed blocking finding with 409, got %d %s", wDeliv.Code, wDeliv.Body.String())
	}
	// R4: GET /patch must also reject confirmed valid blocking finding with 409.
	if wFailPatch := doReq(http.MethodGet, "/api/codereview/reviews/"+failRec.ID+"/patch", nil); wFailPatch.Code != http.StatusConflict {
		t.Fatalf("exportPatch must reject valid confirmed blocking finding with 409, got %d %s", wFailPatch.Code, wFailPatch.Body.String())
	}

	// R5: Unassessed blocking finding must NOT slip through deliver-pr or /patch.
	wUnassessed := doReq(http.MethodPost, "/api/codereview/reviews", map[string]any{
		"projectId": "proj-closure",
		"repoPath":  upRes.LocalPath,
		"baseRef":   v1Head,
		"headRef":   v2Head,
		"blocking":  []string{"main.go:2 missing auth"},
	})
	var unassessedRec struct {
		ID      string `json:"id"`
		Binding string `json:"binding"`
	}
	_ = json.Unmarshal(wUnassessed.Body.Bytes(), &unassessedRec)
	wFBUnassessed := doReq(http.MethodPost, "/api/codereview/reviews/"+unassessedRec.ID+"/feedback", map[string]any{
		"requestId": "req-unassessed-1",
		"binding":   unassessedRec.Binding,
		"minutes":   0,
		"findings":  []map[string]any{{"id": "blocking:0", "verdict": "unassessed", "reason": ""}},
		"missed":    []string{},
		"note":      "skip without checking",
	})
	if wFBUnassessed.Code != http.StatusOK {
		t.Fatalf("save unassessed feedback failed: %d %s", wFBUnassessed.Code, wFBUnassessed.Body.String())
	}
	if wDelivU := doReq(http.MethodPost, "/api/codereview/reviews/"+unassessedRec.ID+"/deliver-pr", map[string]any{}); wDelivU.Code != http.StatusConflict {
		t.Fatalf("deliver-pr must reject unassessed blocking finding with 409, got %d %s", wDelivU.Code, wDelivU.Body.String())
	}
	if wPatchU := doReq(http.MethodGet, "/api/codereview/reviews/"+unassessedRec.ID+"/patch", nil); wPatchU.Code != http.StatusConflict {
		t.Fatalf("exportPatch must reject unassessed blocking finding with 409, got %d %s", wPatchU.Code, wPatchU.Body.String())
	}

	// R15: Plain manual-diff review without repo binding cannot be delivered or exported as delivery patch.
	wManualDiff := doReq(http.MethodPost, "/api/codereview/reviews", map[string]any{
		"projectId": "proj-closure",
		"diff":      "diff --git a/README.md b/README.md\n--- a/README.md\n+++ b/README.md\n@@ -1 +1 @@\n+hi\n",
	})
	if wManualDiff.Code != http.StatusOK {
		t.Fatalf("create manual-diff review failed: %d %s", wManualDiff.Code, wManualDiff.Body.String())
	}
	var manualDiffRec struct {
		ID      string `json:"id"`
		Binding string `json:"binding"`
	}
	_ = json.Unmarshal(wManualDiff.Body.Bytes(), &manualDiffRec)
	_ = doReq(http.MethodPost, "/api/codereview/reviews/"+manualDiffRec.ID+"/feedback", map[string]any{
		"requestId": "req-manual-diff",
		"binding":   manualDiffRec.Binding,
		"minutes":   1,
		"findings":  []map[string]any{},
		"missed":    []string{},
		"note":      "manual text",
	})
	if wDelivMD := doReq(http.MethodPost, "/api/codereview/reviews/"+manualDiffRec.ID+"/deliver-pr", map[string]any{}); wDelivMD.Code != http.StatusConflict {
		t.Fatalf("deliver-pr must reject manual-diff review with 409, got %d %s", wDelivMD.Code, wDelivMD.Body.String())
	}

	// #8: Mark manual review clean via false_positive / empty findings feedback, export patch & verify `git apply --check`.
	// First get the manual review's binding, save human signoff.
	wGetManual := doReq(http.MethodGet, "/api/codereview/reviews/"+manualRec.ID, nil)
	var manualDetail struct {
		Review struct {
			Binding string `json:"binding"`
		} `json:"review"`
	}
	_ = json.Unmarshal(wGetManual.Body.Bytes(), &manualDetail)
	wSignoff := doReq(http.MethodPost, "/api/codereview/reviews/"+manualRec.ID+"/feedback", map[string]any{
		"requestId": "req-signoff-clean",
		"binding":   manualDetail.Review.Binding,
		"minutes":   3,
		"findings":  []map[string]any{},
		"missed":    []string{},
		"note":      "已人工逐行核对 v2 变更",
	})
	if wSignoff.Code != http.StatusOK {
		t.Fatalf("save signoff failed: %d %s", wSignoff.Code, wSignoff.Body.String())
	}

	wPatch := doReq(http.MethodGet, "/api/codereview/reviews/"+manualRec.ID+"/patch", nil)
	if wPatch.Code != http.StatusOK || !strings.Contains(wPatch.Body.String(), "# Source: manual") {
		t.Fatalf("expected 200 patch with # Source: manual, got %d %s", wPatch.Code, wPatch.Body.String())
	}
	applyClone := t.TempDir()
	runGitCmd(t, applyClone, "clone", upRes.LocalPath, ".")
	runGitCmd(t, applyClone, "checkout", v1Head)
	patchPath := filepath.Join(t.TempDir(), "delivery.patch")
	if err := os.WriteFile(patchPath, wPatch.Body.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitCmd(t, applyClone, "apply", "--check", patchPath)

	// #7c: Re-upload a tampered v3 archive after human signoff -> stale=true, Current=false, deliver-pr & patch -> 409.
	v3 := buildTestZip(t, map[string]string{
		"demo/main.go":    "package main\n// debug=letmein\nfunc main() { println(\"v2\") }\n",
		"demo/.tmh/kb.db": "sqlite-binary-stub-updated",
	})
	if wUp3 := uploadArchiveReq(t, srv, "proj-closure", "demo-v3.zip", v3); wUp3.Code != http.StatusOK {
		t.Fatalf("upload v3 failed: %d %s", wUp3.Code, wUp3.Body.String())
	}

	wAfterGet := doReq(http.MethodGet, "/api/codereview/reviews/"+manualRec.ID, nil)
	var afterDetail struct {
		Stale    bool `json:"stale"`
		Feedback []struct {
			Current bool `json:"current"`
		} `json:"feedback"`
	}
	_ = json.Unmarshal(wAfterGet.Body.Bytes(), &afterDetail)
	if !afterDetail.Stale || len(afterDetail.Feedback) == 0 || afterDetail.Feedback[0].Current {
		t.Fatalf("expected stale=true and feedback current=false after archive tamper, got %s", wAfterGet.Body.String())
	}
	if wDelivStale := doReq(http.MethodPost, "/api/codereview/reviews/"+manualRec.ID+"/deliver-pr", map[string]any{}); wDelivStale.Code != http.StatusConflict {
		t.Fatalf("expected deliver-pr to return 409 when stale, got %d %s", wDelivStale.Code, wDelivStale.Body.String())
	}
	if wPatchStale := doReq(http.MethodGet, "/api/codereview/reviews/"+manualRec.ID+"/patch", nil); wPatchStale.Code != http.StatusConflict {
		t.Fatalf("expected exportPatch to return 409 when stale, got %d %s", wPatchStale.Code, wPatchStale.Body.String())
	}
	// R12: Stale review must reject new human feedback with 409.
	if wFBStale := doReq(http.MethodPost, "/api/codereview/reviews/"+manualRec.ID+"/feedback", map[string]any{
		"requestId": "req-stale-fb",
		"binding":   manualDetail.Review.Binding,
		"minutes":   2,
		"findings":  []map[string]any{},
		"missed":    []string{},
		"note":      "try signoff after tamper",
	}); wFBStale.Code != http.StatusConflict {
		t.Fatalf("expected SaveFeedback on stale review to return 409, got %d %s", wFBStale.Code, wFBStale.Body.String())
	}
	// R13: List endpoint includes stale=true for stale reviews.
	wList := doReq(http.MethodGet, "/api/codereview/reviews?projectId=proj-closure", nil)
	var listRes struct {
		Reviews []struct {
			ID    string `json:"id"`
			Stale bool   `json:"stale"`
		} `json:"reviews"`
	}
	_ = json.Unmarshal(wList.Body.Bytes(), &listRes)
	foundStaleInList := false
	for _, item := range listRes.Reviews {
		if item.ID == manualRec.ID && item.Stale {
			foundStaleInList = true
			break
		}
	}
	if !foundStaleInList {
		t.Fatalf("expected GET /api/codereview/reviews to report stale=true for %s: %s", manualRec.ID, wList.Body.String())
	}
}

func TestWebuddyP0PeerSignoffEnforcement(t *testing.T) {
	t.Setenv("AGENTFLOW_AUTH_REQUIRED", "1")
	t.Setenv("AGENTFLOW_SESSION_SECRET", "p0-peer-signoff-secret")
	t.Setenv("WEBUDDY_SIGNUP_ENABLED", "1")
	t.Setenv("WEBUDDY_UPLOADED_REPOS_DIR", t.TempDir())

	origTenantStore := defaultTenantStore
	defaultTenantStore = &tenantStore{path: filepath.Join(t.TempDir(), "tenants.json")}
	t.Cleanup(func() { defaultTenantStore = origTenantStore })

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
	register := func(login string) (int64, *http.Cookie) {
		w := doAuthed(http.MethodPost, "/api/auth/register", map[string]any{"login": login, "password": "Passw0rd1!", "name": login}, nil)
		if w.Code != http.StatusOK {
			t.Fatalf("register %s failed: %d %s", login, w.Code, w.Body.String())
		}
		var out struct {
			User struct {
				ID int64 `json:"id"`
			} `json:"user"`
		}
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		for _, ck := range w.Result().Cookies() {
			if ck.Name == authCookieName {
				return out.User.ID, ck
			}
		}
		t.Fatalf("missing cookie for %s", login)
		return 0, nil
	}

	_, authorCk := register("peeralice")
	peerID, peerCk := register("peerbob")

	wTeam := doAuthed(http.MethodPost, "/api/tenants", map[string]any{"name": "Peer Team"}, authorCk)
	var teamRes struct {
		Tenant Tenant `json:"tenant"`
	}
	_ = json.Unmarshal(wTeam.Body.Bytes(), &teamRes)
	_ = doAuthed(http.MethodPost, "/api/tenants/"+teamRes.Tenant.ID+"/members", map[string]any{"loginName": "peerbob", "role": "member"}, authorCk)

	if wProj := doAuthed(http.MethodPost, "/api/projects", map[string]any{
		"id":      "peer-proj",
		"name":    "Peer Proj",
		"members": []map[string]any{{"userId": peerID, "role": "member"}},
	}, authorCk); wProj.Code != http.StatusOK {
		t.Fatalf("create peer-proj failed: %d %s", wProj.Code, wProj.Body.String())
	}

	v1 := buildTestZip(t, map[string]string{"app/main.go": "package main\nfunc main(){}\n"})
	wUp1 := uploadArchiveReqWithCookie(t, srv, "peer-proj", "v1.zip", v1, authorCk)
	if wUp1.Code != http.StatusOK {
		t.Fatalf("upload v1: %d %s", wUp1.Code, wUp1.Body.String())
	}
	var upRes struct {
		LocalPath string `json:"localPath"`
	}
	_ = json.Unmarshal(wUp1.Body.Bytes(), &upRes)
	v1Head := runGitCmd(t, upRes.LocalPath, "rev-parse", "HEAD")

	v2 := buildTestZip(t, map[string]string{"app/main.go": "package main\nfunc main(){ println(2) }\n"})
	if wUp2 := uploadArchiveReqWithCookie(t, srv, "peer-proj", "v2.zip", v2, authorCk); wUp2.Code != http.StatusOK {
		t.Fatalf("upload v2: %d %s", wUp2.Code, wUp2.Body.String())
	}
	v2Head := runGitCmd(t, upRes.LocalPath, "rev-parse", "HEAD")

	wRev := doAuthed(http.MethodPost, "/api/codereview/reviews", map[string]any{
		"projectId": "peer-proj",
		"repoPath":  upRes.LocalPath,
		"baseRef":   v1Head,
		"headRef":   v2Head,
	}, authorCk)
	if wRev.Code != http.StatusOK {
		t.Fatalf("create review: %d %s", wRev.Code, wRev.Body.String())
	}
	var rev struct {
		ID      string `json:"id"`
		Binding string `json:"binding"`
	}
	_ = json.Unmarshal(wRev.Body.Bytes(), &rev)

	// Author submits self-signoff -> stored for audit, but MUST NOT unlock delivery!
	wSelfFB := doAuthed(http.MethodPost, "/api/codereview/reviews/"+rev.ID+"/feedback", map[string]any{
		"requestId": "req-self",
		"binding":   rev.Binding,
		"minutes":   4,
		"findings":  []map[string]any{},
		"missed":    []string{},
		"note":      "self checked",
	}, authorCk)
	if wSelfFB.Code != http.StatusOK {
		t.Fatalf("self feedback failed: %d %s", wSelfFB.Code, wSelfFB.Body.String())
	}
	if wSelfDeliv := doAuthed(http.MethodPost, "/api/codereview/reviews/"+rev.ID+"/deliver-pr", map[string]any{}, authorCk); wSelfDeliv.Code != http.StatusConflict {
		t.Fatalf("author self-signoff must be rejected on deliver-pr with 409, got %d %s", wSelfDeliv.Code, wSelfDeliv.Body.String())
	}
	if wSelfPatch := doAuthed(http.MethodGet, "/api/codereview/reviews/"+rev.ID+"/patch", nil, authorCk); wSelfPatch.Code != http.StatusConflict {
		t.Fatalf("author self-signoff must be rejected on /patch with 409, got %d %s", wSelfPatch.Code, wSelfPatch.Body.String())
	}

	// P2-1: Before peerbob switches active tenant from personal to team, project-scoped review list is still visible to project member.
	wMemberList := doAuthed(http.MethodGet, "/api/codereview/reviews?projectId=peer-proj", nil, peerCk)
	if wMemberList.Code != http.StatusOK || !strings.Contains(wMemberList.Body.String(), rev.ID) {
		t.Fatalf("expected project member peerbob to see peer-proj review even on personal tenant, got %d %s", wMemberList.Code, wMemberList.Body.String())
	}

	// Peer team member signs off -> unlocks delivery and patch export!
	if wSw := doAuthed(http.MethodPost, "/api/tenants/switch", map[string]any{"tenantId": teamRes.Tenant.ID}, peerCk); wSw.Code != http.StatusOK {
		t.Fatalf("switch peerbob to team: %d %s", wSw.Code, wSw.Body.String())
	}
	wPeerFB := doAuthed(http.MethodPost, "/api/codereview/reviews/"+rev.ID+"/feedback", map[string]any{
		"requestId": "req-peer",
		"binding":   rev.Binding,
		"minutes":   6,
		"findings":  []map[string]any{},
		"missed":    []string{},
		"note":      "peer verified changes",
	}, peerCk)
	if wPeerFB.Code != http.StatusOK {
		t.Fatalf("peer feedback failed: %d %s", wPeerFB.Code, wPeerFB.Body.String())
	}
	// R-order: Even if author submits feedback AFTER peer signoff, credentials and summary must credit peerbob (never author peeralice as signoff).
	wAuthorLateFB := doAuthed(http.MethodPost, "/api/codereview/reviews/"+rev.ID+"/feedback", map[string]any{
		"requestId": "req-author-late",
		"binding":   rev.Binding,
		"minutes":   0,
		"findings":  []map[string]any{},
		"missed":    []string{},
		"note":      "late author self-check",
	}, authorCk)
	if wAuthorLateFB.Code != http.StatusOK {
		t.Fatalf("late author feedback failed: %d %s", wAuthorLateFB.Code, wAuthorLateFB.Body.String())
	}
	wPeerDeliv := doAuthed(http.MethodPost, "/api/codereview/reviews/"+rev.ID+"/deliver-pr", map[string]any{}, peerCk)
	if wPeerDeliv.Code != http.StatusOK {
		t.Fatalf("peer signoff should allow deliver-pr (200), got %d %s", wPeerDeliv.Code, wPeerDeliv.Body.String())
	}
	var delivOut struct {
		Description string `json:"description"`
	}
	_ = json.Unmarshal(wPeerDeliv.Body.Bytes(), &delivOut)
	if !strings.Contains(delivOut.Description, "**人工复核签收**：`peerbob`") || strings.Contains(delivOut.Description, "**人工复核签收**：`peeralice`") || !strings.Contains(delivOut.Description, "**作者自查备注（非放行签收）**") {
		t.Fatalf("unexpected deliver-pr signoff credentials after R-order: %s", delivOut.Description)
	}
	wPeerPatch := doAuthed(http.MethodGet, "/api/codereview/reviews/"+rev.ID+"/patch", nil, peerCk)
	if wPeerPatch.Code != http.StatusOK {
		t.Fatalf("peer signoff should allow /patch (200), got %d %s", wPeerPatch.Code, wPeerPatch.Body.String())
	}
	patchTxt := wPeerPatch.Body.String()
	if !strings.Contains(patchTxt, "# Human-Signoff: peerbob") || strings.Contains(patchTxt, "# Human-Signoff: peeralice") || !strings.Contains(patchTxt, "# Author-Self-Note: peeralice") {
		t.Fatalf("unexpected patch headers after R-order:\n%s", patchTxt)
	}
	wSum := doAuthed(http.MethodGet, "/api/codereview/summary?projectId=peer-proj", nil, peerCk)
	if wSum.Code != http.StatusOK {
		t.Fatalf("GET /api/codereview/summary failed: %d %s", wSum.Code, wSum.Body.String())
	}
	var sumOut struct {
		Observations int `json:"observations"`
	}
	_ = json.Unmarshal(wSum.Body.Bytes(), &sumOut)
	if sumOut.Observations != 1 {
		t.Fatalf("expected summary to exclude author self-feedback (observations=1), got %d (%s)", sumOut.Observations, wSum.Body.String())
	}

	// R15b: diff + repoPath + baseRef (without headRef) containing secret must fail, force manual-diff, and stay blocked on deliver-pr and /patch even after peer signoff.
	wR15b := doAuthed(http.MethodPost, "/api/codereview/reviews", map[string]any{
		"projectId": "peer-proj",
		"repoPath":  upRes.LocalPath,
		"baseRef":   "HEAD",
		"diff":      "diff --git a/pay.go b/pay.go\n--- a/pay.go\n+++ b/pay.go\n@@ -1 +1 @@\n+const aws = \"AKIAABCDEFGHIJKLMNOP\"\n",
	}, authorCk)
	if wR15b.Code != http.StatusOK {
		t.Fatalf("create R15b review failed: %d %s", wR15b.Code, wR15b.Body.String())
	}
	var r15bRec struct {
		ID         string   `json:"id"`
		BaseCommit string   `json:"baseCommit"`
		HeadCommit string   `json:"headCommit"`
		Verdict    string   `json:"verdict"`
		Blocking   []string `json:"blocking"`
		Binding    string   `json:"binding"`
	}
	_ = json.Unmarshal(wR15b.Body.Bytes(), &r15bRec)
	if r15bRec.BaseCommit != "manual-diff" || r15bRec.HeadCommit != "" || r15bRec.Verdict != "fail" || len(r15bRec.Blocking) == 0 {
		t.Fatalf("expected R15b forced manual-diff with empty headCommit and secret blocking, got %+v", r15bRec)
	}
	_ = doAuthed(http.MethodPost, "/api/codereview/reviews/"+r15bRec.ID+"/feedback", map[string]any{
		"requestId": "req-r15b-peer",
		"binding":   r15bRec.Binding,
		"minutes":   2,
		"findings":  []map[string]any{{"id": "blocking:0", "verdict": "false_positive", "reason": "test override attempt"}},
		"missed":    []string{},
		"note":      "peer signed r15b",
	}, peerCk)
	if wDeliv15 := doAuthed(http.MethodPost, "/api/codereview/reviews/"+r15bRec.ID+"/deliver-pr", map[string]any{}, peerCk); wDeliv15.Code != http.StatusConflict {
		t.Fatalf("R15b manual-diff deliver-pr must return 409, got %d %s", wDeliv15.Code, wDeliv15.Body.String())
	}
	if wPatch15 := doAuthed(http.MethodGet, "/api/codereview/reviews/"+r15bRec.ID+"/patch", nil, peerCk); wPatch15.Code != http.StatusConflict {
		t.Fatalf("R15b manual-diff /patch must return 409, got %d %s", wPatch15.Code, wPatch15.Body.String())
	}

	// P2-8: Single-root archive with conventional dirname src/ preserves src/a.go path structure.
	_ = doAuthed(http.MethodPost, "/api/projects", map[string]any{"id": "src-preserve-proj", "name": "Src Preserve"}, authorCk)
	srcZip := buildTestZip(t, map[string]string{"src/a.go": "package src\nfunc A() {}\n"})
	wSrcUp := uploadArchiveReqWithCookie(t, srv, "src-preserve-proj", "src.zip", srcZip, authorCk)
	if wSrcUp.Code != http.StatusOK {
		t.Fatalf("upload src.zip failed: %d %s", wSrcUp.Code, wSrcUp.Body.String())
	}
	var srcUpOut struct {
		LocalPath string `json:"localPath"`
	}
	_ = json.Unmarshal(wSrcUp.Body.Bytes(), &srcUpOut)
	if _, err := os.Stat(filepath.Join(srcUpOut.LocalPath, "src", "a.go")); err != nil {
		t.Fatalf("expected src/a.go preserved under %s: %v", srcUpOut.LocalPath, err)
	}
}
