package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agentflow/internal/codereview"
	"agentflow/internal/domain"
	"agentflow/internal/engine"
	"agentflow/internal/repo"
	"agentflow/internal/runtime"
	"agentflow/internal/tracker"
)

func TestSoloWorkspaceAuthorSignoffUnlocksDeliveryAndPR(t *testing.T) {
	t.Setenv("AGENTFLOW_AUTH_REQUIRED", "1")
	t.Setenv("AGENTFLOW_SESSION_SECRET", "solo-delivery-secret")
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

	wReg := doAuthed(http.MethodPost, "/api/auth/register", map[string]any{
		"login":    "liyibin",
		"password": "Passw0rd1!",
		"name":     "Liyibin",
	}, nil)
	if wReg.Code != http.StatusOK {
		t.Fatalf("register solo user failed: %d %s", wReg.Code, wReg.Body.String())
	}
	var authorCk *http.Cookie
	for _, ck := range wReg.Result().Cookies() {
		if ck.Name == authCookieName {
			authorCk = ck
			break
		}
	}
	if authorCk == nil {
		t.Fatal("missing auth cookie for liyibin")
	}

	if wProj := doAuthed(http.MethodPost, "/api/projects", map[string]any{
		"id":   "solo-proj",
		"name": "Solo Project",
	}, authorCk); wProj.Code != http.StatusOK {
		t.Fatalf("create solo-proj failed: %d %s", wProj.Code, wProj.Body.String())
	}

	v1 := buildTestZip(t, map[string]string{"app/main.go": "package main\nfunc main(){}\n"})
	wUp1 := uploadArchiveReqWithCookie(t, srv, "solo-proj", "v1.zip", v1, authorCk)
	if wUp1.Code != http.StatusOK {
		t.Fatalf("upload v1: %d %s", wUp1.Code, wUp1.Body.String())
	}
	var upRes struct {
		LocalPath string `json:"localPath"`
	}
	_ = json.Unmarshal(wUp1.Body.Bytes(), &upRes)
	v1Head := runGitCmd(t, upRes.LocalPath, "rev-parse", "HEAD")

	v2 := buildTestZip(t, map[string]string{"app/main.go": "package main\nfunc main(){ println(42) }\n"})
	if wUp2 := uploadArchiveReqWithCookie(t, srv, "solo-proj", "v2.zip", v2, authorCk); wUp2.Code != http.StatusOK {
		t.Fatalf("upload v2: %d %s", wUp2.Code, wUp2.Body.String())
	}
	v2Head := runGitCmd(t, upRes.LocalPath, "rev-parse", "HEAD")

	wRev := doAuthed(http.MethodPost, "/api/codereview/reviews", map[string]any{
		"projectId": "solo-proj",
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

	// Simulate an automated partial/unknown review before human signoff (exact user screenshot scenario).
	storedRev, ok := store.CodeReview(rev.ID)
	if !ok {
		t.Fatalf("expected stored review %s", rev.ID)
	}
	storedRev.Source = "automated"
	storedRev.Verdict = "unknown"
	storedRev.Complete = false
	storedRev.Uncovered = []string{"批次 #2: 需人工确认"}
	if err := store.PutCodeReview(storedRev); err != nil {
		t.Fatalf("PutCodeReview: %v", err)
	}

	// Author submits approve feedback in solo workspace -> should unlock delivery immediately!
	wFB := doAuthed(http.MethodPost, "/api/codereview/reviews/"+rev.ID+"/feedback", map[string]any{
		"requestId": "req-solo-approve",
		"binding":   rev.Binding,
		"decision":  "approve",
		"minutes":   3,
		"findings":  []map[string]any{},
		"missed":    []string{},
		"note":      "solo review approved",
	}, authorCk)
	if wFB.Code != http.StatusOK {
		t.Fatalf("solo feedback failed: %d %s", wFB.Code, wFB.Body.String())
	}

	wGet := doAuthed(http.MethodGet, "/api/codereview/reviews/"+rev.ID, nil, authorCk)
	if wGet.Code != http.StatusOK {
		t.Fatalf("get review failed: %d %s", wGet.Code, wGet.Body.String())
	}
	var detail codereview.ReviewDetail
	if err := json.Unmarshal(wGet.Body.Bytes(), &detail); err != nil {
		t.Fatalf("unmarshal detail: %v", err)
	}
	if detail.PeerReviewRequired {
		t.Fatalf("expected PeerReviewRequired=false in solo workspace")
	}
	if detail.Delivery == nil || !detail.Delivery.SoloMode || detail.Delivery.WritableMembers != 1 {
		t.Fatalf("unexpected solo delivery context: %+v", detail.Delivery)
	}
	if !detail.Delivery.GatePassed || detail.Delivery.GateState != "approved" || !detail.Delivery.CanExportPatch {
		t.Fatalf("expected solo author signoff to unlock delivery gate, got: %+v", detail.Delivery)
	}

	wDeliv := doAuthed(http.MethodPost, "/api/codereview/reviews/"+rev.ID+"/deliver-pr", map[string]any{}, authorCk)
	if wDeliv.Code != http.StatusOK {
		t.Fatalf("solo author deliver-pr expected 200 OK, got %d %s", wDeliv.Code, wDeliv.Body.String())
	}
}

func TestMultiMemberTeamStillEnforcesPeerReview(t *testing.T) {
	t.Setenv("AGENTFLOW_AUTH_REQUIRED", "1")
	t.Setenv("AGENTFLOW_SESSION_SECRET", "team-delivery-secret")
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

	_, aliceCk := register("alice")
	bobID, bobCk := register("bob")

	wTeam := doAuthed(http.MethodPost, "/api/tenants", map[string]any{"name": "Team PR"}, aliceCk)
	var teamRes struct {
		Tenant Tenant `json:"tenant"`
	}
	_ = json.Unmarshal(wTeam.Body.Bytes(), &teamRes)
	_ = doAuthed(http.MethodPost, "/api/tenants/"+teamRes.Tenant.ID+"/members", map[string]any{"loginName": "bob", "role": "member"}, aliceCk)

	if wProj := doAuthed(http.MethodPost, "/api/projects", map[string]any{
		"id":      "team-proj",
		"name":    "Team Proj",
		"members": []map[string]any{{"userId": bobID, "role": "member"}},
	}, aliceCk); wProj.Code != http.StatusOK {
		t.Fatalf("create team-proj failed: %d %s", wProj.Code, wProj.Body.String())
	}

	v1 := buildTestZip(t, map[string]string{"app/main.go": "package main\nfunc main(){}\n"})
	wUp1 := uploadArchiveReqWithCookie(t, srv, "team-proj", "v1.zip", v1, aliceCk)
	if wUp1.Code != http.StatusOK {
		t.Fatalf("upload v1: %d %s", wUp1.Code, wUp1.Body.String())
	}
	var upRes struct {
		LocalPath string `json:"localPath"`
	}
	_ = json.Unmarshal(wUp1.Body.Bytes(), &upRes)
	v1Head := runGitCmd(t, upRes.LocalPath, "rev-parse", "HEAD")

	v2 := buildTestZip(t, map[string]string{"app/main.go": "package main\nfunc main(){ println(99) }\n"})
	if wUp2 := uploadArchiveReqWithCookie(t, srv, "team-proj", "v2.zip", v2, aliceCk); wUp2.Code != http.StatusOK {
		t.Fatalf("upload v2: %d %s", wUp2.Code, wUp2.Body.String())
	}
	v2Head := runGitCmd(t, upRes.LocalPath, "rev-parse", "HEAD")

	wRev := doAuthed(http.MethodPost, "/api/codereview/reviews", map[string]any{
		"projectId": "team-proj",
		"repoPath":  upRes.LocalPath,
		"baseRef":   v1Head,
		"headRef":   v2Head,
	}, aliceCk)
	if wRev.Code != http.StatusOK {
		t.Fatalf("create review: %d %s", wRev.Code, wRev.Body.String())
	}
	var rev struct {
		ID      string `json:"id"`
		Binding string `json:"binding"`
	}
	_ = json.Unmarshal(wRev.Body.Bytes(), &rev)

	// Self signoff by alice must NOT pass the gate in a 2-member team.
	wSelfFB := doAuthed(http.MethodPost, "/api/codereview/reviews/"+rev.ID+"/feedback", map[string]any{
		"requestId": "req-alice-self",
		"binding":   rev.Binding,
		"decision":  "approve",
		"minutes":   2,
		"findings":  []map[string]any{},
		"missed":    []string{},
		"note":      "alice self check",
	}, aliceCk)
	if wSelfFB.Code != http.StatusOK {
		t.Fatalf("self feedback failed: %d %s", wSelfFB.Code, wSelfFB.Body.String())
	}

	wGetBefore := doAuthed(http.MethodGet, "/api/codereview/reviews/"+rev.ID, nil, aliceCk)
	var detailBefore codereview.ReviewDetail
	_ = json.Unmarshal(wGetBefore.Body.Bytes(), &detailBefore)
	if !detailBefore.PeerReviewRequired || detailBefore.Delivery == nil || detailBefore.Delivery.SoloMode || detailBefore.Delivery.WritableMembers != 2 {
		t.Fatalf("expected team peer review required (writable=2), got peer=%v delivery=%+v", detailBefore.PeerReviewRequired, detailBefore.Delivery)
	}
	if detailBefore.Delivery.GatePassed {
		t.Fatalf("expected GatePassed=false after self-signoff in team mode")
	}
	if wDelivBlocked := doAuthed(http.MethodPost, "/api/codereview/reviews/"+rev.ID+"/deliver-pr", map[string]any{}, aliceCk); wDelivBlocked.Code != http.StatusConflict {
		t.Fatalf("expected 409 Conflict for self-signoff in team mode, got %d %s", wDelivBlocked.Code, wDelivBlocked.Body.String())
	}

	// Switch bob to the team tenant and sign off independently -> unlocks delivery!
	_ = doAuthed(http.MethodPost, "/api/tenants/switch", map[string]any{"tenantId": teamRes.Tenant.ID}, bobCk)
	wPeerFB := doAuthed(http.MethodPost, "/api/codereview/reviews/"+rev.ID+"/feedback", map[string]any{
		"requestId": "req-bob-peer",
		"binding":   rev.Binding,
		"decision":  "approve",
		"minutes":   4,
		"findings":  []map[string]any{},
		"missed":    []string{},
		"note":      "bob peer approved",
	}, bobCk)
	if wPeerFB.Code != http.StatusOK {
		t.Fatalf("bob peer feedback failed: %d %s", wPeerFB.Code, wPeerFB.Body.String())
	}

	wDelivOK := doAuthed(http.MethodPost, "/api/codereview/reviews/"+rev.ID+"/deliver-pr", map[string]any{}, bobCk)
	if wDelivOK.Code != http.StatusOK {
		t.Fatalf("expected 200 OK after peer signoff, got %d %s", wDelivOK.Code, wDelivOK.Body.String())
	}
}

type failingUnloggedLocalDiagnoser struct {
	batchCalls int
	synthCalls int
}

func (d *failingUnloggedLocalDiagnoser) DiagnoseBatch(_ context.Context, _ codereview.BatchRequest) (codereview.BatchDiagnosis, error) {
	d.batchCalls++
	return codereview.BatchDiagnosis{Verdict: "unknown"}, fmt.Errorf("executor codex failed: not logged in")
}

func (d *failingUnloggedLocalDiagnoser) Synthesize(_ context.Context, _ codereview.BatchRequest) (string, error) {
	d.synthCalls++
	return "", fmt.Errorf("executor codex failed: not logged in")
}

func TestRunnerFallbackSkipsUnloggedLocalAndAppendsSchema(t *testing.T) {
	localStub := &failingUnloggedLocalDiagnoser{}
	var seenBatchPrompts []string
	var seenSynthPrompts []string
	diag := &runnerFallbackBatchDiagnoser{
		local: localStub,
		localExecs: []codereview.ExecutorInfo{
			{ID: "codex", Available: true, LoggedIn: false},
		},
		runnerExec: func(_ context.Context, req codereview.BatchRequest) (string, error) {
			if req.Header == "review-guidance-synthesis" {
				seenSynthPrompts = append(seenSynthPrompts, req.Prompt)
				return "```json\n{\"executiveSummary\":\"Runner 导读生成成功\",\"featureGroups\":[{\"name\":\"Core\",\"summary\":\"ok\",\"risk\":\"low\",\"files\":[\"main.go\"],\"humanCheckpoints\":[\"ok\"]}],\"readingOrder\":[{\"step\":1,\"file\":\"main.go\",\"line\":1,\"role\":\"Core\",\"reason\":\"main\"}]}\n```", nil
			}
			seenBatchPrompts = append(seenBatchPrompts, req.Prompt)
			return "```json\n{\"verdict\":\"pass\",\"blocking\":[],\"advisory\":[],\"evidence\":\"runner verified\"}\n```", nil
		},
	}

	bDiag, err := diag.DiagnoseBatch(context.Background(), codereview.BatchRequest{
		Index:    1,
		Total:    1,
		Header:   "diff --git a/main.go b/main.go",
		Prompt:   "请审查 main.go 的变更",
		Executor: "codex",
	})
	if err != nil {
		t.Fatalf("DiagnoseBatch failed: %v", err)
	}
	if localStub.batchCalls != 0 {
		t.Fatalf("expected unlogged local CLI to be skipped, got %d local batch calls", localStub.batchCalls)
	}
	if bDiag.Verdict != "pass" {
		t.Fatalf("expected verdict=pass from runner fallback, got %+v", bDiag)
	}
	if len(seenBatchPrompts) != 1 || !strings.Contains(seenBatchPrompts[0], `"verdict": "pass" | "fail" | "unknown"`) {
		t.Fatalf("expected BatchJSONSchemaInstruction appended to runner prompt, got %v", seenBatchPrompts)
	}

	g := codereview.SynthesizeReviewGuidance(context.Background(), diag, domain.CodeReviewRecord{
		Reviewer:    "codex",
		Verdict:     "pass",
		Complete:    true,
		DiffPreview: "diff --git a/main.go b/main.go\n--- a/main.go\n+++ b/main.go\n@@ -1 +1 @@\n+func main(){}\n",
	}, &domain.CodeReviewCodeMap{Available: true}, "", nil, "")
	if localStub.synthCalls != 0 {
		t.Fatalf("expected unlogged local Synthesize to be skipped, got %d local synth calls", localStub.synthCalls)
	}
	if len(seenSynthPrompts) != 1 || g == nil || g.Source != "tmh+llm" {
		t.Fatalf("expected tmh+llm guidance via runner fallback, got %+v", g)
	}
}

func TestRereviewUsesDiagnoserForRequestNotRawLocalDiagnoser(t *testing.T) {
	t.Setenv("AGENTFLOW_AUTH_REQUIRED", "1")
	t.Setenv("AGENTFLOW_SESSION_SECRET", "rereview-runner-secret")
	t.Setenv("WEBUDDY_SIGNUP_ENABLED", "1")
	t.Setenv("WEBUDDY_UPLOADED_REPOS_DIR", t.TempDir())
	t.Setenv("HOME", t.TempDir())
	gitBin, err := exec.LookPath("git")
	if err != nil {
		t.Fatalf("git not found: %v", err)
	}
	gitOnlyDir := t.TempDir()
	if err := os.Symlink(gitBin, filepath.Join(gitOnlyDir, "git")); err != nil {
		t.Fatalf("symlink git: %v", err)
	}
	t.Setenv("PATH", gitOnlyDir)

	origTenantStore := defaultTenantStore
	defaultTenantStore = &tenantStore{path: filepath.Join(t.TempDir(), "tenants.json")}
	t.Cleanup(func() { defaultTenantStore = origTenantStore })

	store, err := repo.OpenTest()
	if err != nil {
		t.Fatalf("OpenTest: %v", err)
	}
	defer store.Close()

	srv := New(store, engine.New(store, runtime.NewManager(filepath.Join(t.TempDir(), "workspaces"))), tracker.NewService(), "", "")

	// Register user & create project + repo archive.
	regBody, _ := json.Marshal(map[string]any{"login": "rereviewer", "password": "Passw0rd1!", "name": "Rereviewer"})
	wReg := httptest.NewRecorder()
	reqReg := httptest.NewRequest(http.MethodPost, "http://example.com/api/auth/register", bytes.NewReader(regBody))
	reqReg.Header.Set("Content-Type", "application/json")
	reqReg.Header.Set("Origin", "http://example.com")
	srv.ServeHTTP(wReg, reqReg)
	var authCk *http.Cookie
	for _, ck := range wReg.Result().Cookies() {
		if ck.Name == authCookieName {
			authCk = ck
			break
		}
	}
	if authCk == nil {
		t.Fatal("missing auth cookie")
	}
	var regOut struct {
		User struct {
			ID int64 `json:"id"`
		} `json:"user"`
	}
	_ = json.Unmarshal(wReg.Body.Bytes(), &regOut)

	doAuthed := func(method, path string, body any) *httptest.ResponseRecorder {
		var buf bytes.Buffer
		if body != nil {
			_ = json.NewEncoder(&buf).Encode(body)
		}
		req := httptest.NewRequest(method, "http://example.com"+path, &buf)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", "http://example.com")
		req.AddCookie(authCk)
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, req)
		return w
	}

	if wProj := doAuthed(http.MethodPost, "/api/projects", map[string]any{"id": "rr-proj", "name": "Rereview Proj"}); wProj.Code != http.StatusOK {
		t.Fatalf("create project: %d %s", wProj.Code, wProj.Body.String())
	}
	v1 := buildTestZip(t, map[string]string{"app/main.go": "package main\nfunc main(){}\n"})
	wUp := uploadArchiveReqWithCookie(t, srv, "rr-proj", "v1.zip", v1, authCk)
	if wUp.Code != http.StatusOK {
		t.Fatalf("upload: %d %s", wUp.Code, wUp.Body.String())
	}
	var upRes struct {
		LocalPath string `json:"localPath"`
	}
	_ = json.Unmarshal(wUp.Body.Bytes(), &upRes)

	wRev := doAuthed(http.MethodPost, "/api/codereview/reviews", map[string]any{
		"projectId": "rr-proj",
		"repoPath":  upRes.LocalPath,
		"baseRef":   "4b825dc642cb6eb9a060e54bf8d69288fbee4904",
		"headRef":   "HEAD",
		"reviewer":  "codex",
	})
	if wRev.Code != http.StatusOK {
		t.Fatalf("create parent review: %d %s", wRev.Code, wRev.Body.String())
	}
	var parentRev struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(wRev.Body.Bytes(), &parentRev)

	// Register an online personal Runner supporting codex local-login for this user,
	// with a failing local diagnoser installed on codeReviewHandlers to prove
	// /rereview uses diagnoserForRequest (runnerFallbackBatchDiagnoser) rather than raw h.diagnoser.
	runnerID := "runner-rr-1"
	now := time.Now().UTC()
	_ = store.PutRunner(domain.Runner{
		ID:            runnerID,
		Name:          "MacBook-Pro",
		OwnerUserID:   regOut.User.ID,
		RunnerVersion: domain.RunnerVersionCLISettings,
		Status:        domain.RunnerStatusOnline,
		LastSeenAt:    &now,
		Runtimes: []domain.RunnerRuntime{
			{
				Provider:   assistantEngineCodex,
				BinaryPath: "/usr/local/bin/codex",
				Status:     "ready",
				AuthMode:   domain.RuntimeAuthLocal,
			},
		},
	})

	rawLocal := &failingUnloggedLocalDiagnoser{}
	sharedDeps := &deps{repo: store}
	sharedDeps.assistant = &assistantHandlers{deps: sharedDeps}
	h := &codeReviewHandlers{
		deps:      sharedDeps,
		assistant: sharedDeps.assistant,
		svc:       codereview.NewService(store, func() string { return "rev-next" }),
		diagnoser: rawLocal,
	}
	reqHTTP := httptest.NewRequest(http.MethodPost, "http://example.com/api/codereview/reviews/"+parentRev.ID+"/rereview", nil)
	reqHTTP.AddCookie(authCk)
	selected := h.diagnoserForRequest(reqHTTP)
	rf, ok := selected.(*runnerFallbackBatchDiagnoser)
	if !ok {
		t.Fatalf("expected diagnoserForRequest to return *runnerFallbackBatchDiagnoser, got %T", selected)
	}
	if def := rf.DefaultExecutor(); def != "codex" {
		t.Fatalf("expected DefaultExecutor()=codex via online runner, got %q", def)
	}

	// Test full router path (with 150ms ctx so it exercises /rereview handler end-to-end quickly
	// without invoking any raw local CLI since PATH="" and HOME is empty).
	rctx, rcancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer rcancel()
	reqRereview := httptest.NewRequest(http.MethodPost, "http://example.com/api/codereview/reviews/"+parentRev.ID+"/rereview", strings.NewReader(`{}`)).WithContext(rctx)
	reqRereview.Header.Set("Content-Type", "application/json")
	reqRereview.Header.Set("Origin", "http://example.com")
	reqRereview.AddCookie(authCk)
	wRR := httptest.NewRecorder()
	srv.ServeHTTP(wRR, reqRereview)
	if wRR.Code == http.StatusNotFound || wRR.Code == http.StatusForbidden {
		t.Fatalf("unexpected route/auth status from /rereview: %d %s", wRR.Code, wRR.Body.String())
	}
	if rawLocal.batchCalls != 0 || rawLocal.synthCalls != 0 {
		t.Fatalf("expected raw unlogged local diagnoser not to be called directly, got batch=%d synth=%d", rawLocal.batchCalls, rawLocal.synthCalls)
	}
}
