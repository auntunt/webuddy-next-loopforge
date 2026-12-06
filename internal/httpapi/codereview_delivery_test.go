package httpapi

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"agentflow/internal/codereview"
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
