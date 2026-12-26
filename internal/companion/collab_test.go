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
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEBUDDY_COMPANION_HOME", t.TempDir())
	t.Setenv("WEBUDDY_COMPANION_DISABLE_KEYRING", "1")
	wi := domain.WorkItem{ID: "ct_test", Key: "safe-topic", Title: "文档议题", IntentMarkdown: "完整文档 😀", AcceptanceCriteria: "保留兼容", HeadCommitSHA: "sha-topic"}
	entry := domain.WorkItemEntry{ID: "ce_latest", WorkItemID: wi.ID, Kind: domain.WorkItemEntryKindDecision, AuthorName: "Owner", BodyMarkdown: "修复超时 · 保留兼容", CreatedAt: time.Now()}
	var receipt map[string]any
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer token" {
			t.Error("missing bearer token")
			w.WriteHeader(401)
			return
		}
		switch r.URL.Path {
		case "/api/v1/work-items":
			_ = json.NewEncoder(w).Encode(map[string]any{"items": []domain.WorkItem{wi}, "total": 1})
		case "/api/v1/work-items/ct_test":
			_ = json.NewEncoder(w).Encode(WorkItemDetail{WorkItem: wi, Entries: []domain.WorkItemEntry{{ID: "old", Kind: domain.WorkItemEntryKindAudit, CreatedAt: entry.CreatedAt.Add(-time.Hour)}, entry}})
		case "/api/v1/work-items/ct_test/entries":
			if err := json.NewDecoder(r.Body).Decode(&receipt); err != nil {
				t.Error(err)
			}
			w.WriteHeader(201)
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "entry": domain.WorkItemEntry{
				ID:           "ce_rec",
				WorkItemID:   wi.ID,
				Kind:         domain.WorkItemEntryKindHandoff,
				BodyMarkdown: strField(receipt, "bodyMarkdown"),
				MetaJSON:     strField(receipt, "metaJson"),
			}})
		default:
			t.Errorf("unexpected route %s", r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer remote.Close()
	svc := &Service{client: NewClient(remote.URL, "token")}
	ctx := context.Background()
	workspace := t.TempDir()
	out, err := svc.DropCollabTopic(ctx, CollabDropRequest{TopicID: wi.ID, EntryID: entry.ID, WorkspacePath: workspace, SyncDoc: true, SyncSources: true})
	if err != nil {
		t.Fatal(err)
	}
	if out.EntryID != entry.ID {
		t.Fatalf("bad result: %+v", out)
	}
	doc, err := os.ReadFile(out.DocFilePath)
	if err != nil || string(doc) != wi.IntentMarkdown {
		t.Fatal("doc mismatch")
	}
	prompt, err := os.ReadFile(out.DropFilePath)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"保留兼容", wi.IntentMarkdown, "修复超时"} {
		if !strings.Contains(string(prompt), want) {
			t.Errorf("missing %q in %s", want, string(prompt))
		}
	}
	list, err := svc.API().ListWorkItems(ctx, "", "", "")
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
	if _, err = svc.PostCollabFixReceipt(ctx, CollabFixReceiptRequest{TopicID: wi.ID, WorkspacePath: workspace, Summary: "首次回执"}); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(workspace, "fix.txt"), []byte("fix"), 0644); err != nil {
		t.Fatal(err)
	}
	git("add", "fix.txt")
	git("commit", "-m", "fix timeout")
	gotRec, err := svc.PostCollabFixReceipt(ctx, CollabFixReceiptRequest{TopicID: wi.ID, WorkspacePath: workspace, Summary: "已修复", AuthorName: "测试"})
	if err != nil {
		t.Fatal(err)
	}
	if gotRec.Kind != domain.WorkItemEntryKindHandoff || !strings.Contains(gotRec.MetaJSON, git("rev-parse", "--short", "HEAD")) || !strings.Contains(gotRec.BodyMarkdown, "fix.txt") || !strings.Contains(gotRec.MetaJSON, "测试") {
		t.Fatalf("bad receipt: %+v", gotRec)
	}
	if err = os.WriteFile(filepath.Join(workspace, "fix.txt"), []byte("dirty"), 0644); err != nil {
		t.Fatal(err)
	}
	gotDirty, err := svc.PostCollabFixReceipt(ctx, CollabFixReceiptRequest{TopicID: wi.ID, WorkspacePath: workspace})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(gotDirty.BodyMarkdown, "M fix.txt") {
		t.Fatalf("dirty status missing: %s", gotDirty.BodyMarkdown)
	}
}
func TestCollabDropRejectsUnsafePaths(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEBUDDY_COMPANION_HOME", t.TempDir())
	for _, tc := range []struct {
		name, slug string
		symlink    bool
	}{
		{"symlink", "safe", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			detail := WorkItemDetail{WorkItem: domain.WorkItem{ID: "ct_test", Key: tc.slug, IntentMarkdown: "document"}}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _ = json.NewEncoder(w).Encode(detail) }))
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
			t.Error("unexpected non-GET request")
		}
		_ = json.NewEncoder(w).Encode(WorkItemDetail{WorkItem: domain.WorkItem{ID: "ct_doc", Key: "doc", IntentMarkdown: "仅文档"}})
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
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEBUDDY_COMPANION_HOME", t.TempDir())
	t.Setenv("WEBUDDY_COMPANION_DISABLE_KEYRING", "1")
	t.Run("delivery contract", func(t *testing.T) {
		for _, tc := range []struct {
			method, path, body string
			status             int
			response           any
		}{
			{"GET", "delivery-sheet", "", 200, domain.WorkItemDeliverySheet{NextGap: "样例已绿 · 待客户内网验证"}},
			{"POST", "candidates", `{"commitSha":"abc","targetEnv":"staging"}`, 201, domain.Candidate{ID: "cand_a", VersionLabel: "V1"}},
			{"POST", "candidates/cand_a/confirm-challenge", `{"action":"review_approve"}`, 201, domain.WorkItemConfirmChallenge{Nonce: "n_1", CandidateID: "cand_a"}},
			{"POST", "candidates/cand_a/signoffs", `{"challengeNonce":"n_1","stage":"business_accepted"}`, 422, map[string]any{"error": "blocked", "unacknowledgedBlindSpots": 1}},
			{"POST", "candidates/cand_old/signoffs", `{"challengeNonce":"n_1","stage":"business_accepted"}`, 409, map[string]string{"error": "superseded"}},
		} {
			path := "/api/v1/work-items/wi_srv/" + tc.path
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
						t.Errorf("upstream body %s want %s", raw, tc.body)
					}
				}
				w.WriteHeader(tc.status)
				_, _ = w.Write(want)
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

	wi := domain.WorkItem{ID: "wi_srv", Key: "srv", Title: "服务端路由测试", IntentMarkdown: "doc body"}
	entry := domain.WorkItemEntry{ID: "ce_srv", WorkItemID: wi.ID, Kind: domain.WorkItemEntryKindDecision, AuthorName: "Lead", BodyMarkdown: "check item"}
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/work-items":
			_ = json.NewEncoder(w).Encode(map[string]any{"items": []domain.WorkItem{wi}, "total": 1})
		case "/api/v1/work-items/wi_srv":
			_ = json.NewEncoder(w).Encode(WorkItemDetail{WorkItem: wi, Entries: []domain.WorkItemEntry{entry}})
		case "/api/v1/work-items/wi_srv/entries":
			var got map[string]any
			if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
				t.Error(err)
			}
			w.WriteHeader(201)
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "entry": domain.WorkItemEntry{ID: "ce_receipt", WorkItemID: wi.ID, Kind: strField(got, "kind"), BodyMarkdown: strField(got, "bodyMarkdown")}})
		default:
			w.WriteHeader(404)
		}
	}))
	defer remote.Close()
	svc := &Service{client: NewClient(remote.URL, "")}
	h := NewServer(svc)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/work-items", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("work-items status=%d body=%s", rec.Code, rec.Body.String())
	}
	var listResp struct {
		Items []domain.WorkItem `json:"items"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &listResp); err != nil || len(listResp.Items) != 1 {
		t.Fatalf("unexpected work-items envelope: %s", rec.Body.String())
	}

	req = httptest.NewRequest(http.MethodGet, "/api/v1/work-items/wi_srv", nil)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	var detailResp WorkItemDetail
	if err := json.Unmarshal(rec.Body.Bytes(), &detailResp); err != nil || detailResp.WorkItem.ID != "wi_srv" || len(detailResp.Entries) != 1 {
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
	req = httptest.NewRequest(http.MethodPost, "/api/v1/work-items/wi_srv/drop", bytes.NewReader(dropBody))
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
	req = httptest.NewRequest(http.MethodPost, "/api/v1/work-items/wi_srv/receipt", bytes.NewReader(recBody))
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	var receiptResp struct {
		OK    bool                 `json:"ok"`
		Entry domain.WorkItemEntry `json:"entry"`
	}
	if rec.Code != 201 || json.Unmarshal(rec.Body.Bytes(), &receiptResp) != nil || !receiptResp.OK || receiptResp.Entry.ID != "ce_receipt" {
		t.Fatalf("unexpected receipt envelope code=%d body=%s", rec.Code, rec.Body.String())
	}
}
