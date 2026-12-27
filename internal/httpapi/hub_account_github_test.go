package httpapi

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"agentflow/internal/auth"
	"agentflow/internal/domain"
	"agentflow/internal/engine"
	"agentflow/internal/repo"
	"agentflow/internal/runtime"
	"agentflow/internal/tracker"
)

func TestTeamFullAccessAndHubAccountGitHub(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("HOME", tmp)
	t.Setenv("AGENTFLOW_AUTH_REQUIRED", "true")
	t.Setenv("AGENTFLOW_TEAM_FULL_ACCESS", "true")
	t.Setenv("AGENTFLOW_SESSION_SECRET", "test-secret-full-access-32bytes!!")
	t.Setenv("AGENTFLOW_TRUST_IDENTITY_HEADERS", "false")
	defaultTenantStore.resetForTest(tmp)
	defaultGovStore.resetForTest(tmp)
	defaultSharedKBStore.resetForTest(tmp)

	store, err := repo.OpenTest()
	if err != nil {
		t.Fatalf("open test store: %v", err)
	}
	t.Cleanup(func() { store.Close() })

	alice, err := store.CreateLocalAccount("alice_gh", "pass-123456", true)
	if err != nil {
		t.Fatalf("create alice: %v", err)
	}
	alice.ChineseName = "Alice"
	_ = store.PutUser(alice)

	bob, err := store.CreateLocalAccount("linyimo_gh", "pass-123456", false)
	if err != nil {
		t.Fatalf("create bob: %v", err)
	}
	bob.ChineseName = "林伊默"
	_ = store.PutUser(bob)

	// Alice saves a GitHub credential (simulating synced gh CLI / Device Flow token).
	if err := store.SaveGitHTTPCredential(alice.ID, "", domain.GitHTTPCredentialSecret{
		GitHTTPCredential: domain.GitHTTPCredential{
			Name:     "GitHub (@auntunt)",
			Host:     "github.com",
			Platform: domain.GitPlatformGitHub,
			Username: domain.GitTokenHTTPUser,
		},
		Token: "gho_synthetic_test_token_do_not_leak_12345",
	}); err != nil {
		t.Fatalf("save github cred: %v", err)
	}

	h := New(store, engine.New(store, runtime.NewManager(filepath.Join(tmp, "ws"))), tracker.NewService(), "", "")
	authClient := auth.NewClientFromEnv()

	makeCookie := func(u domain.User) *http.Cookie {
		tok, signErr := authClient.SignUser(&auth.User{
			ID: u.ID, LoginName: u.LoginName, ChineseName: u.ChineseName, IsGuest: false,
		})
		if signErr != nil {
			t.Fatalf("sign user: %v", signErr)
		}
		return &http.Cookie{Name: authCookieName, Value: tok}
	}
	doReq := func(method, path string, u domain.User, body any) *httptest.ResponseRecorder {
		var buf bytes.Buffer
		if body != nil {
			_ = json.NewEncoder(&buf).Encode(body)
		}
		req := httptest.NewRequest(method, "http://example.test"+path, &buf)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", "http://example.test")
		req.AddCookie(makeCookie(u))
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	// 1. Alice binds cloudwaveai/WeExam to a Webuddy project.
	bindRec := doReq(http.MethodPost, "/api/v1/hub/github/bind-project", alice, map[string]any{
		"fullName":      "cloudwaveai/WeExam",
		"htmlUrl":       "https://github.com/cloudwaveai/WeExam",
		"defaultBranch": "main",
	})
	if bindRec.Code != http.StatusOK {
		t.Fatalf("bind-project expected 200, got %d: %s", bindRec.Code, bindRec.Body.String())
	}
	if _, ok := store.Project("weexam"); !ok {
		t.Fatalf("expected project 'weexam' to be created")
	}

	// 2. Bob (second teammate) checks /api/v1/hub/account -> full access + team_shared GitHub, no raw token leak.
	acctRec := doReq(http.MethodGet, "/api/v1/hub/account", bob, nil)
	if acctRec.Code != http.StatusOK {
		t.Fatalf("bob account expected 200, got %d: %s", acctRec.Code, acctRec.Body.String())
	}
	rawAcct := acctRec.Body.String()
	if bytes.Contains([]byte(rawAcct), []byte("gho_synthetic_test_token")) {
		t.Fatalf("raw GitHub token leaked in /api/v1/hub/account response!")
	}
	var acctResp struct {
		TeamFullAccess bool `json:"teamFullAccess"`
		GitHub         struct {
			Connected      bool   `json:"connected"`
			Source         string `json:"source"`
			SharedWithTeam bool   `json:"sharedWithTeam"`
			AccountLabel   string `json:"accountLabel"`
		} `json:"github"`
		User struct {
			TenantID string `json:"tenantId"`
		} `json:"user"`
	}
	if err := json.Unmarshal(acctRec.Body.Bytes(), &acctResp); err != nil {
		t.Fatalf("decode account resp: %v", err)
	}
	if !acctResp.TeamFullAccess {
		t.Fatalf("expected teamFullAccess=true")
	}
	if acctResp.User.TenantID != DefaultTenantID {
		t.Fatalf("expected bob in default tenant, got %q", acctResp.User.TenantID)
	}
	if !acctResp.GitHub.Connected || acctResp.GitHub.Source != "team_shared" || !acctResp.GitHub.SharedWithTeam {
		t.Fatalf("expected bob to inherit team_shared GitHub connection, got %+v", acctResp.GitHub)
	}

	// 3. Bob inherits server-side GitHub credential lookup for repo operations.
	cred, ok := store.GitHTTPCredentialForHost(t.Context(), bob.ID, "github.com")
	if !ok || cred.Token == "" {
		t.Fatalf("expected bob to inherit github.com credential in full-access mode")
	}

	// 4. Bob sees 'weexam' in /api/v1/hub/my-work and can read/write it in full-access mode.
	mwRec := doReq(http.MethodGet, "/api/v1/hub/my-work", bob, nil)
	if mwRec.Code != http.StatusOK || !bytes.Contains(mwRec.Body.Bytes(), []byte(`"weexam"`)) {
		t.Fatalf("expected bob my-work to include weexam, got %d: %s", mwRec.Code, mwRec.Body.String())
	}
	d := &deps{repo: store, authClient: authClient}
	if !d.projectMemberReads("weexam", bob.ID) || !d.projectMemberWrites("weexam", bob.ID) {
		t.Fatalf("expected bob to have read/write access on weexam in full-access mode")
	}

	// 5. Human Writer != Reviewer check remains strictly enforced even in full-access mode.
	wiH := &workItemsHandlers{deps: d}
	wi := domain.WorkItem{
		ID:             "wi-test-sep",
		ProjectID:      "weexam",
		AssigneeUserID: alice.ID,
	}
	cand := domain.Candidate{
		ID:         "cand-1",
		WriterKind: "human",
		WriterID:   alice.LoginName,
	}
	code, errCode, _ := wiH.checkHumanReviewerEligible(wi, cand, &auth.User{ID: alice.ID, LoginName: alice.LoginName}, alice.ID)
	if code == 0 || errCode != "self_review_forbidden" {
		t.Fatalf("expected self-review to be blocked for alice, got code=%d errCode=%q", code, errCode)
	}
	codeBob, _, _ := wiH.checkHumanReviewerEligible(wi, cand, &auth.User{ID: bob.ID, LoginName: bob.LoginName}, bob.ID)
	if codeBob != 0 {
		t.Fatalf("expected bob to be eligible to review alice's work item, got code=%d", codeBob)
	}
}
