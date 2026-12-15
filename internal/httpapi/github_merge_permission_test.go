package httpapi

import (
	"agentflow/internal/domain"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestGitHubMergePermissionResponses(t *testing.T) {
	for _, tc := range []struct {
		name, body       string
		status           int
		allowed, wantErr bool
	}{
		{"contributor", `{"permissions":{"pull":true,"push":false}}`, 200, false, false},
		{"writer", `{"permissions":{"push":true}}`, 200, true, false},
		{"missing", `{}`, 200, false, true},
		{"unauthorized", `{}`, 401, false, true},
		{"notfound", `{}`, 404, false, true},
		{"limited", `{}`, 403, false, true},
		{"invalid", `bad`, 200, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "GET" || r.URL.Path != "/repos/upstream/project" || r.Header.Get("Authorization") != "Bearer test-token" {
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
				}
				w.WriteHeader(tc.status)
				w.Write([]byte(tc.body))
			}))
			defer srv.Close()
			allowed, err := githubRepositoryMergePermission(context.Background(), srv.URL, "test-token", "upstream", "project")
			if allowed != tc.allowed || (err != nil) != tc.wantErr {
				t.Fatalf("allowed=%v err=%v", allowed, err)
			}
		})
	}
}

func TestGitHubMergePermissionPreflightAndEnforcement(t *testing.T) {
	f := cvBNewHTTPFixture(t)
	if err := f.s.PutRun(domain.Run{ID: "permission-run", Status: "succeeded", ExecutionContext: domain.TelemetryContext{ResponsibleUserID: f.user.ID}}); err != nil {
		t.Fatal(err)
	}
	if err := f.s.SaveGitHTTPCredentialFlexible(f.user.ID, "", domain.GitHTTPCredentialSecret{GitHTTPCredential: domain.GitHTTPCredential{Host: "github.com", Username: "contributor"}, Token: "test-token"}); err != nil {
		t.Fatal(err)
	}
	allowed := false
	merges := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "GET" && r.URL.Path == "/repos/upstream/project" {
			if allowed {
				w.Write([]byte(`{"permissions":{"push":true}}`))
			} else {
				w.Write([]byte(`{"permissions":{"push":false,"pull":true}}`))
			}
			return
		}
		merges++
		w.Write([]byte(`{"merged":true}`))
	}))
	defer srv.Close()
	old := forgeTestAPIBase
	forgeTestAPIBase = srv.URL
	t.Cleanup(func() { forgeTestAPIBase = old })
	endpoint := "/api/runs/permission-run/merge-pr"
	body := map[string]any{"prUrl": "https://github.com/upstream/project/pull/1", "checkOnly": true, "autoRelease": true, "forceMerge": true}
	for _, value := range []bool{false, true} {
		allowed = value
		w := cvBRequest(t, f, "POST", endpoint, body, true)
		expected := `"canMerge":false`
		if value {
			expected = `"canMerge":true`
		}
		if w.Code != 200 || !strings.Contains(w.Body.String(), expected) || merges != 0 {
			t.Fatalf("preflight %d %s mutations=%d", w.Code, w.Body.String(), merges)
		}
	}
	allowed = false
	body["checkOnly"] = false
	w := cvBRequest(t, f, "POST", endpoint, body, true)
	if w.Code != 403 || !strings.Contains(w.Body.String(), "UPSTREAM_MERGE_PERMISSION_REQUIRED") || merges != 0 {
		t.Fatalf("enforcement %d %s mutations=%d", w.Code, w.Body.String(), merges)
	}
	w = cvBRequest(t, f, "POST", endpoint, body, false)
	if strings.Contains(w.Body.String(), "canMerge") || merges != 0 {
		t.Fatalf("unauthenticated %d mutations=%d", w.Code, merges)
	}
	// A permitted user still reaches the original merge flow, without release.
	allowed = true
	body["autoRelease"] = false
	w = cvBRequest(t, f, "POST", endpoint, body, true)
	if w.Code != 200 || merges != 1 {
		t.Fatalf("permitted merge %d %s mutations=%d", w.Code, w.Body.String(), merges)
	}

}
