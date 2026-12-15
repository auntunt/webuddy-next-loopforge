package tracker

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"agentflow/internal/domain"
	"agentflow/internal/repo"
)

func TestGitHubTrackerUsesRegisteringUsersHostCredential(t *testing.T) {
	st, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	if err := st.PutUser(domain.User{LoginName: "github-speaker"}); err != nil {
		t.Fatal(err)
	}
	u, _ := st.UserByLoginName("github-speaker")
	if err := st.SaveGitHTTPCredential(u.ID, "", domain.GitHTTPCredentialSecret{
		GitHTTPCredential: domain.GitHTTPCredential{Name: "GitHub", Platform: domain.GitPlatformGitHub, Host: "github.com"},
		Token:             "fake-github-http-credential",
	}); err != nil {
		t.Fatal(err)
	}
	project := "github:example/private-test"
	if err := st.EnsureMRDeliveryState(project, 5, "https://github.com/example/private-test/pull/5", ""); err != nil {
		t.Fatal(err)
	}
	if err := st.SetMRDeliveryRegisteredBy(project, 5, u.ID); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer fake-github-http-credential" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"number":5,"state":"open","base":{"ref":"main"}}`))
	}))
	defer srv.Close()
	s := NewService()
	s.ConfigureWithStore(domain.SyncConfig{}, st)
	s.githubAPIBase = srv.URL
	s.SyncMRDeliveryStatesOnce(st)
	state := st.MRDeliveryStatesMap([]domain.MRDeliveryKey{{Project: project, IID: 5}})[domain.MRDeliveryKey{Project: project, IID: 5}]
	if state.State != "opened" {
		t.Fatalf("new per-host credential was ignored: state=%s, registered_by=%d", state.State, state.RegisteredBy)
	}
}

func TestGitHubDeliveryBackfillsFromIssueAndMarksDoneOnMerge(t *testing.T) {
	st, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)

	issue := domain.Issue{
		ID:        "issue-gh-backfill-1",
		ProjectID: "default",
		Title:     "feat: migrate to Vue 3",
		Status:    "in_review",
		Source:    "local",
	}
	issue.SetDeliveryMRs([]domain.DeliveryMR{{
		Project:      "github:zhao-ze/vue2-vue3-test",
		IID:          1,
		URL:          "https://github.com/zhao-ze/vue2-vue3-test/pull/1",
		State:        "opened",
		TargetBranch: "main",
	}})
	if err := st.PutIssue(issue); err != nil {
		t.Fatal(err)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/zhao-ze/vue2-vue3-test/pulls/1" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"number":1,"state":"closed","merged":true,"merged_at":"2026-12-14T06:00:00Z","base":{"ref":"main"}}`))
	}))
	defer srv.Close()

	s := NewService()
	s.ConfigureWithStore(domain.SyncConfig{}, st)
	s.githubAPIBase = srv.URL
	s.RefreshMRDeliveryStatesNow(st)

	got, ok := st.Issue(issue.ID)
	if !ok {
		t.Fatalf("issue missing after refresh")
	}
	if got.Status != "done" || got.DeliveryState != "merged" || got.DeliveryMRState != "merged" {
		t.Fatalf("expected merged/done issue after GitHub PR merge, got status=%q deliveryState=%q deliveryMrState=%q", got.Status, got.DeliveryState, got.DeliveryMRState)
	}
}

func TestGitHubDeliveryFallsBackWhenRegisteredUserTokenFails(t *testing.T) {
	st, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)

	if err := st.PutUser(domain.User{LoginName: "stale-pat-user"}); err != nil {
		t.Fatal(err)
	}
	u, _ := st.UserByLoginName("stale-pat-user")
	if err := st.SaveGitHTTPCredential(u.ID, "", domain.GitHTTPCredentialSecret{
		GitHTTPCredential: domain.GitHTTPCredential{Name: "GitHub", Platform: domain.GitPlatformGitHub, Host: "github.com"},
		Token:             "expired-token",
	}); err != nil {
		t.Fatal(err)
	}

	issue := domain.Issue{
		ID:             "issue-gh-fallback-1",
		ProjectID:      "default",
		Title:          "feat: fallback public PR sync",
		Status:         "in_review",
		Source:         "local",
		AssigneeUserID: u.ID,
	}
	issue.SetDeliveryMRs([]domain.DeliveryMR{{
		Project:      "github:zhao-ze/vue2-vue3-test",
		IID:          2,
		URL:          "https://github.com/zhao-ze/vue2-vue3-test/pull/2",
		State:        "opened",
		TargetBranch: "main",
	}})
	if err := st.PutIssue(issue); err != nil {
		t.Fatal(err)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "Bearer expired-token" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"number":2,"state":"closed","merged":true,"merged_at":"2026-12-14T06:05:00Z","base":{"ref":"main"}}`))
	}))
	defer srv.Close()

	s := NewService()
	s.ConfigureWithStore(domain.SyncConfig{}, st)
	s.githubAPIBase = srv.URL
	s.RefreshMRDeliveryStatesNow(st)

	got, ok := st.Issue(issue.ID)
	if !ok {
		t.Fatalf("issue missing after refresh")
	}
	if got.Status != "done" || got.DeliveryState != "merged" || got.DeliveryMRState != "merged" {
		t.Fatalf("expected fallback to mark issue merged/done, got status=%q deliveryState=%q deliveryMrState=%q", got.Status, got.DeliveryState, got.DeliveryMRState)
	}
}
