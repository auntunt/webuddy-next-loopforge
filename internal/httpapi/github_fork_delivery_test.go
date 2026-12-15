package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestGitHubForkDeliveryHeadAndExistingPR(t *testing.T) {
	target := gitForgeRepo{Provider: "github", Host: "github.com", Owner: "upstream", Repo: "project", FullPath: "upstream/project", CloneURL: "https://github.com/contributor/project.git"}
	head, err := githubDeliveryHead(target, "work/fix")
	if err != nil || head != "contributor:work/fix" {
		t.Fatalf("head=%q err=%v", head, err)
	}
	var calls int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.URL.Path != "/repos/upstream/project/pulls" {
			t.Errorf("wrong target %s", r.URL.Path)
		}
		if r.Method == http.MethodPost {
			var body map[string]string
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body["head"] != head || body["base"] != "master" {
				t.Errorf("payload=%v", body)
			}
			w.WriteHeader(422)
			_, _ = w.Write([]byte(`{"message":"already exists"}`))
			return
		}
		if r.URL.Query().Get("head") != head || r.URL.Query().Get("base") != "master" {
			t.Errorf("query=%s", r.URL.RawQuery)
		}
		_, _ = w.Write([]byte(`[{"number":12,"html_url":"https://github.com/upstream/project/pull/12","state":"open"}]`))
	}))
	defer srv.Close()
	n, _, state, err := openOrFindGitHubPullRequest(context.Background(), srv.URL, "test-token", "upstream", "project", "fix", "body", head, "master")
	if err != nil || n != 12 || state != "opened" || calls != 2 {
		t.Fatalf("n=%d state=%s calls=%d err=%v", n, state, calls, err)
	}
	target.CloneURL = "https://github.com/upstream/project.git"
	if h, e := githubDeliveryHead(target, "work/fix"); e != nil || h != "work/fix" {
		t.Fatalf("same-repo %q %v", h, e)
	}
	target.CloneURL = "https://other.example/contributor/project.git"
	if _, e := githubDeliveryHead(target, "work/fix"); e == nil {
		t.Fatal("accepted cross-host push target")
	}
}
