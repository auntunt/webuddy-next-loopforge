package companion

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"agentflow/internal/domain"
)

func fakeAstra(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	script := `#!/bin/sh
printf '%s\n' "$@" > "$ASTRA_ARGS"
echo diagnostic >&2
if [ "$ASTRA_FAIL" = yes ]; then exit 2; fi
echo "## result"
`
	if err := os.WriteFile(filepath.Join(dir, "codex"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("ASTRA_ARGS", filepath.Join(dir, "args"))
	return dir
}

func astraServer(t *testing.T, dir string) http.Handler {
	t.Helper()
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.URL.Path != "/api/collab/topics/test/entries" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		var entry domain.CollabEntry
		if err := json.NewDecoder(r.Body).Decode(&entry); err != nil {
			t.Error(err)
		}
		entry.ID = "posted"
		w.WriteHeader(http.StatusCreated)
		json.NewEncoder(w).Encode(entry)
	}))
	t.Cleanup(remote.Close)
	return NewServer(&Service{client: NewClient(remote.URL, "token"), Worktrees: &WorktreeManager{entries: map[string]WorktreeEntry{"wt": {Path: dir}}}})
}

type astraResponse struct {
	OK, Queued                                    bool
	ThreadID, Output, Mode, ReviewMarkdown, Error string
	Entry                                         domain.CollabEntry
}

func postAstra(t *testing.T, h http.Handler, action string, body map[string]any, status int) astraResponse {
	t.Helper()
	data, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("POST", "/api/collab/topics/test/astra-"+action, bytes.NewReader(data)))
	var got astraResponse
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || w.Code != status || got.OK != (status == 200) || (status != 200 && got.Error == "") {
		t.Fatalf("response %d: %s", w.Code, w.Body)
	}
	return got
}

func checkAstraArgs(t *testing.T, want string) {
	t.Helper()
	data, err := os.ReadFile(os.Getenv("ASTRA_ARGS"))
	if err != nil || string(data) != want+"\n" {
		t.Fatalf("got args %q, expected %q (%v)", data, want, err)
	}
}

func TestAstraReviewPostsCollabEntry(t *testing.T) {
	dir := fakeAstra(t)
	h := astraServer(t, dir)
	for _, tc := range []struct {
		body       map[string]any
		mode, args string
	}{
		{map[string]any{"worktreeId": "wt", "commit": "abc", "baseBranch": "main", "prompt": "check tests"}, "commit", "--commit\nabc\ncheck tests"},
		{map[string]any{"workspacePath": dir, "baseBranch": "dev"}, "base", "--base\ndev"},
		{map[string]any{"workspacePath": dir}, "uncommitted", "--uncommitted"},
	} {
		got := postAstra(t, h, "review", tc.body, 200)
		e := got.Entry
		if got.Mode != tc.mode || got.ReviewMarkdown != "## result" || e.ID != "posted" || e.Kind != "ai_review" || e.AgentName != "GPT-6.3-Astra Review" || e.Summary != "Astra 自动代码审查" || e.BodyMarkdown != got.ReviewMarkdown {
			t.Fatalf("%+v", got)
		}
		checkAstraArgs(t, "review\n"+tc.args)
	}
	postAstra(t, h, "review", map[string]any{"worktreeId": "missing"}, 400)
	t.Setenv("ASTRA_FAIL", "yes")
	got := postAstra(t, h, "review", map[string]any{"workspacePath": dir}, 502)
	if !strings.Contains(got.Error, "diagnostic") {
		t.Fatal(got.Error)
	}
	prevBin := astraCodexBin
	astraCodexBin = "nonexistent-codex-bin-xyz"
	t.Cleanup(func() { astraCodexBin = prevBin })
	got = postAstra(t, h, "review", map[string]any{"workspacePath": dir}, 502)
	if !strings.Contains(got.Error, "not found") {
		t.Fatal(got.Error)
	}
}

func TestAstraQueueSendsMessageAndRecordsEntry(t *testing.T) {
	dir := fakeAstra(t)
	h := astraServer(t, dir)
	req := map[string]any{"message": "follow up", "workspacePath": dir}
	postAstra(t, h, "queue", req, 400)
	req["threadId"] = "thread"
	got := postAstra(t, h, "queue", req, 200)
	e := got.Entry
	if !got.Queued || got.ThreadID != "thread" || got.Output != "## result" || e.ID != "posted" || e.Kind != "debate_reply" || e.AgentName != "GPT-6.3-Astra Queue" || e.Summary != "已追加到运行中会话" || e.BodyMarkdown != "follow up" {
		t.Fatalf("%+v", got)
	}
	checkAstraArgs(t, "queue\n--thread\nthread\n--message\nfollow up\n--resume\n-C\n"+dir)
	req["resume"] = false
	delete(req, "workspacePath")
	postAstra(t, h, "queue", req, 200)
	checkAstraArgs(t, "queue\n--thread\nthread\n--message\nfollow up")
	req["message"] = " "
	postAstra(t, h, "queue", req, 400)
}

func TestCodexCommandIncludesImagesAndApproveForMe(t *testing.T) {
	dir := fakeAstra(t)
	src := filepath.Join(dir, ".webuddy", "sources")
	if err := os.MkdirAll(src, 0700); err != nil {
		t.Fatal(err)
	}
	images := []string{"missing.png", "codex"}
	want := []string{"--approve-for-me"}
	for i, ext := range []string{"PNG", "jpg", "jpeg", "webp", "gif", "png", "png", "png", "png"} {
		path := filepath.Join(src, fmt.Sprintf("%d test.%s", i, ext))
		if err := os.WriteFile(path, []byte("image"), 0600); err != nil {
			t.Fatal(err)
		}
		images = append(images, path)
		if i < 8 {
			want = append(want, "-i", path)
		}
	}
	_, args, err := BuildTUICommandWithOptions("codex", dir, "prompt", TUICommandOptions{Images: images, ApproveForMe: true})
	if err != nil || !slices.Equal(args, append(want, "prompt")) {
		t.Fatalf("%q: %v", args, err)
	}
	_, args, err = BuildTUICommandWithOptions("codex", dir, "", TUICommandOptions{Images: discoverCollabImages(dir)})
	if err != nil || !slices.Equal(args, want[1:9]) {
		t.Fatalf("%q: %v", args, err)
	}
}
