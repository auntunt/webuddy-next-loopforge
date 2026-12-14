package companion

import (
	"agentflow/internal/domain"
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestCollabDropAndReceipt(t *testing.T) {
	png := []byte("\x89PNG\r\n\x1a\n\x00\xff\xfe")
	topic := domain.CollabTopic{ID: "ct_test", Slug: "safe-topic", Title: "文档议题", DocMarkdown: "完整文档 😀", HeadCommitSHA: "sha-topic"}
	entry := domain.CollabEntry{ID: "ce_latest", Kind: "ai_audit", CreatedAt: time.Now(), Items: []domain.CollabAuditItem{{ID: "a", Text: "修复超时", HumanNote: "保留兼容"}, {ID: "b", Text: "不要处理这个风险", Dismissed: true}}}
	source := domain.CollabSource{ID: "cs_img", TopicID: topic.ID, FileName: "原图.png", RepoRelativePath: ".webuddy/topics/safe-topic/sources/原图.png"}
	var receipt domain.CollabEntry
	dropCalls := 0
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer token" {
			t.Error("missing bearer token")
			w.WriteHeader(401)
			return
		}
		switch r.URL.Path {
		case "/api/collab/topics":
			json.NewEncoder(w).Encode([]domain.CollabTopic{topic})
		case "/api/collab/topics/ct_test":
			json.NewEncoder(w).Encode(CollabTopicDetail{Topic: topic, Sources: []domain.CollabSource{source}, Entries: []domain.CollabEntry{{ID: "old", Kind: "ai_audit", CreatedAt: entry.CreatedAt.Add(-time.Hour)}, entry}})
		case "/api/collab/topics/ct_test/entries/ce_latest/build-drop":
			dropCalls++
			json.NewEncoder(w).Encode(map[string]any{"bundle": domain.BuildCollabDropBundle(topic, &entry, []domain.CollabSource{source})})
		case "/api/collab/topics/ct_test/sources/cs_img/raw":
			w.Header().Set("Content-Type", "image/png")
			w.Write(png)
		case "/api/collab/topics/ct_test/entries":
			if err := json.NewDecoder(r.Body).Decode(&receipt); err != nil {
				t.Error(err)
			}
			w.WriteHeader(201)
			json.NewEncoder(w).Encode(receipt)
		default:
			t.Errorf("unexpected route %s", r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer remote.Close()
	svc := &Service{client: NewClient(remote.URL, "token")}
	ctx := context.Background()
	workspace := t.TempDir()
	out, err := svc.DropCollabTopic(ctx, CollabDropRequest{TopicID: topic.ID, WorkspacePath: workspace, SyncDoc: true, SyncSources: true})
	if err != nil {
		t.Fatal(err)
	}
	if out.EntryID != entry.ID || dropCalls != 1 || len(out.SyncedSources) != 1 || len(out.ImagePaths) != 1 || out.ImagePaths[0] != out.SyncedSources[0] {
		t.Fatalf("bad result: %+v", out)
	}
	actual, err := os.ReadFile(out.SyncedSources[0])
	if err != nil || !bytes.Equal(actual, png) {
		t.Fatalf("original PNG changed: %v", err)
	}
	doc, err := os.ReadFile(out.DocFilePath)
	if err != nil || string(doc) != topic.DocMarkdown {
		t.Fatal("doc mismatch")
	}
	prompt, err := os.ReadFile(out.DropFilePath)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"保留兼容", "sha-topic", source.RepoRelativePath, out.SyncedSources[0], topic.DocMarkdown, "系统性排查"} {
		if !strings.Contains(string(prompt), want) {
			t.Errorf("missing %q", want)
		}
	}
	if strings.Contains(string(prompt), "不要处理这个风险") {
		t.Fatal("dismissed item in drop")
	}
	list, err := svc.API().ListCollabTopics(ctx, "")
	if err != nil || len(list) != 1 {
		t.Fatal("list failed", err)
	}
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", workspace}, args...)...)
		b, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v %s", args, err, b)
		}
		return strings.TrimSpace(string(b))
	}
	git("init")
	git("config", "user.name", "Collab Test")
	git("config", "user.email", "collab@example.test")
	git("add", ".")
	git("commit", "-m", "initial")
	// Root commits have no HEAD~1; preserve their evidence too.
	if _, err = svc.PostCollabFixReceipt(ctx, CollabFixReceiptRequest{TopicID: topic.ID, WorkspacePath: workspace, Summary: "首次回执"}); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(workspace, "fix.txt"), []byte("fix"), 0644); err != nil {
		t.Fatal(err)
	}
	git("add", "fix.txt")
	git("commit", "-m", "fix timeout")
	if _, err = svc.PostCollabFixReceipt(ctx, CollabFixReceiptRequest{TopicID: topic.ID, WorkspacePath: workspace, Summary: "已修复", AuthorName: "测试"}); err != nil {
		t.Fatal(err)
	}
	if receipt.Kind != "fix_receipt" || receipt.CommitSHA != git("rev-parse", "--short", "HEAD") || !strings.Contains(receipt.BodyMarkdown, "fix.txt") || receipt.AuthorName != "测试" {
		t.Fatalf("bad receipt: %+v", receipt)
	}
	if err = os.WriteFile(filepath.Join(workspace, "fix.txt"), []byte("dirty"), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err = svc.PostCollabFixReceipt(ctx, CollabFixReceiptRequest{TopicID: topic.ID, WorkspacePath: workspace}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(receipt.BodyMarkdown, "M fix.txt") {
		t.Fatalf("dirty status missing: %s", receipt.BodyMarkdown)
	}
}
func TestCollabDropRejectsUnsafePaths(t *testing.T) {
	for _, tc := range []struct {
		name, slug, path string
		symlink          bool
	}{
		{"slug", "../escape", "", false}, {"traversal", "safe", ".webuddy/topics/safe/sources/../escape", false}, {"outside", "safe", ".webuddy/topics/other/sources/x", false}, {"backslash", "safe", ".webuddy/topics/safe/sources/a\\b", false}, {"symlink", "safe", "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			detail := CollabTopicDetail{Topic: domain.CollabTopic{ID: "ct_test", Slug: tc.slug, DocMarkdown: "document"}}
			if tc.path != "" {
				detail.Sources = []domain.CollabSource{{ID: "s", RepoRelativePath: tc.path}}
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { json.NewEncoder(w).Encode(detail) }))
			defer server.Close()
			svc := &Service{client: NewClient(server.URL, "token")}
			workspace := t.TempDir()
			if tc.symlink {
				if err := os.Symlink(t.TempDir(), filepath.Join(workspace, ".webuddy")); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := svc.DropCollabTopic(context.Background(), CollabDropRequest{TopicID: "ct_test", WorkspacePath: workspace, SyncDoc: true, SyncSources: true}); err == nil {
				t.Fatal("unsafe path accepted")
			}
		})
	}
}
func TestCollabDocOnlyDrop(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" {
			t.Error("unexpected build-drop request")
		}
		json.NewEncoder(w).Encode(CollabTopicDetail{Topic: domain.CollabTopic{ID: "ct_doc", Slug: "doc", DocMarkdown: "仅文档"}})
	}))
	defer server.Close()
	svc := &Service{client: NewClient(server.URL, "")}
	out, err := svc.DropCollabTopic(context.Background(), CollabDropRequest{TopicID: "ct_doc", WorkspacePath: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if out.EntryID != "" || out.DocFilePath != "" || !strings.Contains(out.PromptText, "仅文档") {
		t.Fatalf("bad doc-only result: %+v", out)
	}
}
func TestCollabServerRoutes(t *testing.T) {
	t.Run("delivery contract", func(t *testing.T) {
		for _, tc := range []struct {
			method, path, body string
			status             int
			response           any
		}{
			{"GET", "delivery-sheet", "", 200, domain.UnifiedDeliverySheet{NextGap: "样例已绿 · 待客户内网验证"}},
			{"POST", "candidates", `{"commitOrRef":"abc","targetEnv":"staging"}`, 201, domain.DeliveryCandidate{ID: "dc_a", VersionLabel: "V1"}},
			{"POST", "accept", `{"candidateId":"dc_a","stage":"tech_ready"}`, 201, domain.AcceptanceReceipt{CandidateID: "dc_a", Stage: "tech_ready"}},
			{"POST", "accept", `{"candidateId":"dc_a","stage":"business_accepted"}`, 422, map[string]any{"error": "blocked", "unacknowledgedBlindSpots": 1}},
			{"POST", "accept", `{"candidateId":"dc_old","stage":"business_accepted"}`, 409, map[string]string{"error": "superseded"}},
		} {
			path := "/api/collab/topics/ct_srv/" + tc.path
			want, err := json.Marshal(tc.response)
			if err != nil {
				t.Fatal(err)
			}
			remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != tc.method || r.URL.Path != path {
					t.Errorf("upstream %s %s", r.Method, r.URL.Path)
				}
				if tc.body != "" {
					var body map[string]any
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
						t.Error(err)
					}
					if raw, _ := json.Marshal(body); string(raw) != tc.body {
						t.Errorf("upstream body %s", raw)
					}
				}
				w.WriteHeader(tc.status)
				w.Write(want)
			}))
			defer remote.Close()
			h := NewServer(&Service{client: NewClient(remote.URL, "")})
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, httptest.NewRequest(tc.method, path, strings.NewReader(tc.body)))
			if rec.Code != tc.status || !bytes.Equal(rec.Body.Bytes(), want) {
				t.Fatalf("%s got %d %s want %d %s", path, rec.Code, rec.Body.String(), tc.status, want)
			}
		}
	})

	topic := domain.CollabTopic{ID: "ct_srv", Slug: "srv", Title: "服务端路由测试", DocMarkdown: "doc body"}
	entry := domain.CollabEntry{ID: "ce_srv", TopicID: topic.ID, Kind: "ai_audit", Items: []domain.CollabAuditItem{{ID: "i1", Text: "check item"}}}
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/collab/topics":
			json.NewEncoder(w).Encode([]domain.CollabTopic{topic})
		case "/api/collab/topics/ct_srv":
			json.NewEncoder(w).Encode(CollabTopicDetail{Topic: topic, Entries: []domain.CollabEntry{entry}})
		case "/api/collab/topics/ct_srv/entries/ce_srv/build-drop":
			json.NewEncoder(w).Encode(map[string]any{"bundle": domain.BuildCollabDropBundle(topic, &entry, nil)})
		case "/api/collab/topics/ct_srv/entries":
			var got domain.CollabEntry
			if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
				t.Error(err)
			}
			got.ID = "ce_receipt"
			w.WriteHeader(201)
			json.NewEncoder(w).Encode(got)
		default:
			w.WriteHeader(404)
		}
	}))
	defer remote.Close()
	svc := &Service{client: NewClient(remote.URL, "")}
	h := NewServer(svc)

	req := httptest.NewRequest(http.MethodGet, "/api/collab/topics", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("topics status=%d body=%s", rec.Code, rec.Body.String())
	}
	var topicsResp struct {
		OK     bool                 `json:"ok"`
		Topics []domain.CollabTopic `json:"topics"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &topicsResp); err != nil || !topicsResp.OK || len(topicsResp.Topics) != 1 {
		t.Fatalf("unexpected topics envelope: %s", rec.Body.String())
	}

	req = httptest.NewRequest(http.MethodGet, "/api/collab/topics/ct_srv", nil)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	var detailResp struct {
		OK      bool                  `json:"ok"`
		Topic   domain.CollabTopic    `json:"topic"`
		Sources []domain.CollabSource `json:"sources"`
		Entries []domain.CollabEntry  `json:"entries"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &detailResp); err != nil || !detailResp.OK || detailResp.Topic.ID != "ct_srv" || detailResp.Sources == nil {
		t.Fatalf("unexpected detail envelope: %s", rec.Body.String())
	}

	ws := t.TempDir()
	for _, cmdArgs := range [][]string{{"init"}, {"config", "user.name", "Test"}, {"config", "user.email", "t@e.test"}} {
		if b, err := exec.Command("git", append([]string{"-C", ws}, cmdArgs...)...).CombinedOutput(); err != nil {
			t.Fatalf("%v: %v %s", cmdArgs, err, b)
		}
	}
	if err := os.WriteFile(filepath.Join(ws, "a.txt"), []byte("a"), 0644); err != nil {
		t.Fatal(err)
	}
	for _, cmdArgs := range [][]string{{"add", "."}, {"commit", "-m", "init"}} {
		if b, err := exec.Command("git", append([]string{"-C", ws}, cmdArgs...)...).CombinedOutput(); err != nil {
			t.Fatalf("%v: %v %s", cmdArgs, err, b)
		}
	}

	dropBody, _ := json.Marshal(map[string]any{"workspacePath": ws})
	req = httptest.NewRequest(http.MethodPost, "/api/collab/topics/ct_srv/drop", bytes.NewReader(dropBody))
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	var dropResp struct {
		OK     bool             `json:"ok"`
		Result CollabDropResult `json:"result"`
	}
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &dropResp) != nil || !dropResp.OK || dropResp.Result.DocFilePath == "" {
		t.Fatalf("unexpected drop envelope code=%d body=%s", rec.Code, rec.Body.String())
	}
	if statusOut, err := exec.Command("git", "-C", ws, "status", "--porcelain").CombinedOutput(); err != nil || strings.TrimSpace(string(statusOut)) != "" {
		t.Fatalf("drop polluted git working tree: err=%v status=%q", err, string(statusOut))
	}

	recBody, _ := json.Marshal(map[string]any{"workspacePath": ws, "summary": "done"})
	req = httptest.NewRequest(http.MethodPost, "/api/collab/topics/ct_srv/receipt", bytes.NewReader(recBody))
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	var receiptResp struct {
		OK    bool               `json:"ok"`
		Entry domain.CollabEntry `json:"entry"`
	}
	if rec.Code != 201 || json.Unmarshal(rec.Body.Bytes(), &receiptResp) != nil || !receiptResp.OK || receiptResp.Entry.ID != "ce_receipt" {
		t.Fatalf("unexpected receipt envelope code=%d body=%s", rec.Code, rec.Body.String())
	}
}
