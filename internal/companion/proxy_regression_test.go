package companion

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"agentflow/internal/domain"
)

func testLocalService(t *testing.T, handler http.HandlerFunc) *Service {
	t.Helper()
	t.Setenv("WEBUDDY_COMPANION_HOME", t.TempDir())
	remote := httptest.NewServer(handler)
	t.Cleanup(remote.Close)
	cfg := DefaultConfig()
	cfg.ServerURL = remote.URL
	svc, err := NewService(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return svc
}

func localRequest(t *testing.T, h http.Handler, method, path, body string, status int) string {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != status {
		t.Fatalf("%s %s: got %d %s", method, path, rec.Code, rec.Body.String())
	}
	return rec.Body.String()
}

func TestPutConfigRejectsBadServerURL(t *testing.T) {
	svc := testLocalService(t, http.NotFound)
	h := NewServer(svc)
	for _, url := range []string{"ftp://x", "buddy.cloudwaveai.cn"} {
		localRequest(t, h, "PUT", "/api/config", fmt.Sprintf("{\"serverUrl\":%q}", url), 400)
	}
	localRequest(t, h, "PUT", "/api/config", "{\"gitKbRepoUrl\":\"ftp://x\"}", 400)
	localRequest(t, h, "PUT", "/api/config", "{\"runner\":{\"concurrency\":99}}", 200)
	if svc.Config().Runner.Concurrency != 16 {
		t.Fatal("missing concurrency cap")
	}
}

func TestProxyPreservesUpstreamConflict(t *testing.T) {
	const payload = "{\"error\":\"conflict\",\"current\":{\"id\":\"t\"}}"
	svc := testLocalService(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "PATCH /api/v1/work-items/t":
			w.WriteHeader(409)
		case "POST /api/v1/work-items/smart-entry":
			w.WriteHeader(403)
		default:
			http.NotFound(w, r)
			return
		}
		fmt.Fprint(w, payload)
	})
	h := NewServer(svc)
	for _, tc := range []struct {
		method, path string
		status       int
	}{{"PATCH", "/api/v1/work-items/t", 409}, {"POST", "/api/v1/work-items/smart-entry", 403}} {
		if got := localRequest(t, h, tc.method, tc.path, "{}", tc.status); got != payload {
			t.Fatalf("lost upstream body: %s", got)
		}
	}
}

func TestClientRetriesIdempotentGET(t *testing.T) {
	var gets, posts atomic.Int32
	svc := testLocalService(t, func(w http.ResponseWriter, r *http.Request) {
		hits := &gets
		if r.Method == "POST" {
			hits = &posts
		}
		if hits.Add(1) == 1 {
			w.WriteHeader(503)
			return
		}
		fmt.Fprint(w, "{}")
	})
	if err := svc.API().getJSON(t.Context(), "/get", &struct{}{}); err != nil || gets.Load() != 2 {
		t.Fatalf("GET hits %d %v", gets.Load(), err)
	}
	if err := svc.API().postJSON(t.Context(), "/post", nil, nil); err == nil || posts.Load() != 1 {
		t.Fatalf("POST hits %d %v", posts.Load(), err)
	}
}

func TestClientReportsOversizeBody(t *testing.T) {
	svc := testLocalService(t, func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, strings.Repeat(" ", 5<<20), `{"items":[]}`) })
	if _, err := svc.API().Health(t.Context()); err == nil || !strings.Contains(err.Error(), "exceeds") {
		t.Fatalf("oversize: %v", err)
	}
	if _, err := svc.API().ListWorkItems(t.Context(), "", "", ""); err != nil {
		t.Fatal(err)
	}
}

func TestDropWritesLargeIntentDoc(t *testing.T) {
	bigDoc := strings.Repeat("a", 128*1024)
	svc := testLocalService(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/work-items/t":
			_ = json.NewEncoder(w).Encode(WorkItemDetail{WorkItem: domain.WorkItem{ID: "t", Key: "topic", IntentMarkdown: bigDoc}})
		default:
			http.NotFound(w, r)
		}
	})
	out, err := svc.DropCollabTopic(t.Context(), CollabDropRequest{TopicID: "t", WorkspacePath: t.TempDir(), SyncDoc: true})
	if err != nil || out.DocFilePath == "" {
		t.Fatalf("drop: %+v %v", out, err)
	}
	info, err := os.Stat(out.DocFilePath)
	if err != nil || info.Size() != int64(len(bigDoc)) {
		t.Fatalf("doc: %v %v", info, err)
	}
}

func TestWorkItemSyncState304UsesCache(t *testing.T) {
	var hits atomic.Int32
	svc := testLocalService(t, func(w http.ResponseWriter, r *http.Request) {
		if hits.Add(1) == 1 {
			w.Header().Set("ETag", "\"rev1\"")
			fmt.Fprint(w, "{\"items\":[{\"id\":\"wi_1\"}],\"total\":4}")
			return
		}
		if r.Header.Get("If-None-Match") != "\"rev1\"" {
			t.Error("missing If-None-Match")
		}
		w.WriteHeader(304)
	})
	for range 2 {
		st, err := svc.API().GetWorkItemSyncState(t.Context(), "p")
		if err != nil || st.TopicCount != 4 {
			t.Fatalf("%+v %v", st, err)
		}
	}
	if hits.Load() != 2 {
		t.Fatal("expected conditional refresh")
	}
}

func TestKBAggregateParallel(t *testing.T) {
	var hits atomic.Int32
	svc := testLocalService(t, func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		time.Sleep(time.Second)
		fmt.Fprint(w, "{\"items\":[]}")
	})
	h := NewServer(svc)
	start := time.Now()
	localRequest(t, h, "GET", "/api/kb?projectId=p", "", 200)
	if elapsed := time.Since(start); elapsed >= 2*time.Second || hits.Load() != 4 {
		t.Fatalf("hits %d elapsed %v", hits.Load(), elapsed)
	}
}

func TestKBAggregateDedup(t *testing.T) {
	svc := testLocalService(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/rules" {
			json.NewEncoder(w).Encode([]RuleItem{{Name: "Title", Content: "body", Enabled: true}})
			return
		}
		fmt.Fprint(w, "{\"items\":[]}")
	})
	if _, err := (GitKBStore{cfg: svc.Config()}).Publish(t.Context(), GitKBPublishRequest{Title: "Title", Content: "body", Category: "rules"}); err != nil {
		t.Fatal(err)
	}
	raw := localRequest(t, NewServer(svc), "GET", "/api/kb", "", 200)
	var result struct{ Snippets []ContextSnippet }
	if err := json.Unmarshal([]byte(raw), &result); err != nil || len(result.Snippets) != 1 || result.Snippets[0].Source != "git_kb" {
		t.Fatalf("%s %v", raw, err)
	}
}

func TestDistillPublishIdempotent(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEBUDDY_COMPANION_HOME", t.TempDir())
	var hits atomic.Int32
	svc := testLocalService(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == "POST" && r.URL.Path == "/api/v1/taste/atoms":
			fmt.Fprint(w, `{"ok":true,"atoms":[]}`)
		case r.Method == "POST" && r.URL.Path == "/api/v1/taste/publish":
			hits.Add(1)
			fmt.Fprint(w, `{"ok":true,"knowledgeItem":{"id":"remote"}}`)
		default:
			http.NotFound(w, r)
		}
	})
	h := NewServer(svc)
	for i := range 2 {
		raw := localRequest(t, h, "POST", "/api/v1/taste/publish", `{"atom":{"rule":"keep tests green"}}`, 200)
		if i == 1 && (!strings.Contains(raw, `"deduplicated":true`) || !strings.Contains(raw, `"id":"remote"`)) {
			t.Fatal(raw)
		}
	}
	if hits.Load() != 1 {
		t.Fatalf("publish hits %d", hits.Load())
	}
}
