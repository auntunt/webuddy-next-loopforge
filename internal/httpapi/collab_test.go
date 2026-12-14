package httpapi

import (
	"agentflow/internal/domain"
	"agentflow/internal/repo"
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

func collabTestServer(t *testing.T) (http.Handler, *repo.Store) {
	t.Helper()
	return collabServerWithDeps(t, &deps{})
}

func collabServerWithDeps(t *testing.T, d *deps) (http.Handler, *repo.Store) {
	t.Helper()
	t.Setenv("WEBUDDY_DATA_DIR", t.TempDir())
	t.Setenv("AGENTFLOW_AUTH_REQUIRED", "false")
	store, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	d.repo = store
	h := &collabHandlers{deps: d}
	r := gin.New()
	r.POST("/api/collab/kb/search", h.kbSearch)
	r.POST("/api/collab/orchestrate", h.orchestrate)
	r.POST("/api/collab/polish-prompt", h.polishPrompt)
	r.GET("/api/collab/topics", h.list)
	r.POST("/api/collab/topics", h.saveTopic)
	r.GET("/api/collab/topics/:id", h.detail)
	r.PUT("/api/collab/topics/:id", h.saveTopic)
	r.DELETE("/api/collab/topics/:id", h.deleteTopic)
	r.POST("/api/collab/topics/:id/sources", h.upload)
	r.GET("/api/collab/topics/:id/sources/:sourceId/raw", h.source)
	r.DELETE("/api/collab/topics/:id/sources/:sourceId", h.source)
	r.POST("/api/collab/topics/:id/entries", h.createEntry)
	r.PATCH("/api/collab/topics/:id/entries/:entryId", h.editEntry)
	r.POST("/api/collab/topics/:id/entries/:entryId/build-drop", h.editEntry)
	r.GET("/api/collab/topics/:id/delivery-sheet", h.deliverySheet)
	r.POST("/api/collab/topics/:id/candidates", h.createCandidate)
	r.POST("/api/collab/topics/:id/accept", h.recordAcceptance)
	return r, store
}
func collabRequest(t *testing.T, h http.Handler, method, path string, body any, status int) []byte {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(method, path, bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != status {
		t.Fatalf("%s %s: got %d want %d: %s", method, path, w.Code, status, w.Body.String())
	}
	return w.Body.Bytes()
}
func collabDecode[T any](t *testing.T, b []byte) T {
	t.Helper()
	var out T
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	return out
}
func TestCollabTopicSourcesAndDrop(t *testing.T) {
	h, store := collabTestServer(t)
	topic := collabDecode[domain.CollabTopic](t, collabRequest(t, h, "POST", "/api/collab/topics", map[string]string{"title": "协作 😀", "projectId": "p1", "docMarkdown": "原始文档", "headCommitSha": "abc123"}, 201))
	base := "/api/collab/topics/" + topic.ID
	if !strings.HasPrefix(topic.ID, "ct_") || topic.DocRepoPath != ".webuddy/topics/"+topic.Slug+"/doc.md" {
		t.Fatalf("bad topic: %+v", topic)
	}
	collabRequest(t, h, "PUT", base, map[string]string{"title": "更新标题", "status": "active", "baseBranch": "main"}, 200)
	collabRequest(t, h, "PUT", base, map[string]string{"status": "invalid"}, 400)
	png := []byte("\x89PNG\r\n\x1a\n\x00\xff原始图片")
	source := collabDecode[domain.CollabSource](t, collabRequest(t, h, "POST", base+"/sources", map[string]string{"fileName": "图.png", "mimeType": "image/png", "contentBase64": base64.StdEncoding.EncodeToString(png), "caption": "架构图"}, 201))
	if source.StoragePath != "" || source.DownloadURL == "" {
		t.Fatalf("source exposes storage or lacks URL: %+v", source)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", source.DownloadURL, nil))
	if w.Code != 200 || !bytes.Equal(w.Body.Bytes(), png) || w.Header().Get("Content-Type") != "image/png" || w.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("binary download mismatch: %d %v", w.Code, w.Header())
	}
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	part, err := mw.CreateFormFile("file", "notes.txt")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = part.Write([]byte("untouched")); err != nil {
		t.Fatal(err)
	}
	if err = mw.WriteField("caption", "text source"); err != nil {
		t.Fatal(err)
	}
	if err = mw.Close(); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest("POST", base+"/sources", &buf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != 201 {
		t.Fatalf("multipart: %s", w.Body.String())
	}
	second := collabDecode[domain.CollabSource](t, w.Body.Bytes())
	for _, name := range []string{"../escape.png", "/tmp/a", "a\\b", ".."} {
		collabRequest(t, h, "POST", base+"/sources", map[string]string{"fileName": name, "contentBase64": "eA=="}, 400)
	}
	buf.Reset()
	mw = multipart.NewWriter(&buf)
	part, err = mw.CreateFormFile("file", "../evil.txt")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = part.Write([]byte("evil")); err != nil {
		t.Fatal(err)
	}
	if err = mw.Close(); err != nil {
		t.Fatal(err)
	}
	req = httptest.NewRequest("POST", base+"/sources", &buf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != 400 {
		t.Fatalf("multipart traversal accepted: %d", w.Code)
	}
	collabRequest(t, h, "POST", base+"/sources", map[string]string{"fileName": "图.png", "contentBase64": "eA=="}, 409)
	entry := collabDecode[domain.CollabEntry](t, collabRequest(t, h, "POST", base+"/entries", map[string]any{"kind": "ai_audit", "bodyMarkdown": "开头\n1. 修复超时\n- 被划掉的风险\n* 补充测试", "sessionTranscript": "完整会话", "commitSha": "commit-e"}, 201))
	if len(entry.Items) != 3 || entry.Items[0].ID != "item-1" {
		t.Fatalf("items: %+v", entry.Items)
	}
	ep := base + "/entries/" + entry.ID
	collabRequest(t, h, "PATCH", ep, map[string]any{"items": []map[string]any{{"id": "item-1", "checked": true, "humanNote": "保留兼容性"}, {"id": "item-2", "dismissed": true}}}, 200)
	patched := collabDecode[domain.CollabEntry](t, collabRequest(t, h, "PATCH", ep, map[string]any{"items": []map[string]any{{"id": "item-1", "humanNote": "保留旧接口"}}}, 200))
	if !patched.Items[0].Checked || patched.Items[0].Text != "修复超时" {
		t.Fatal("partial patch lost fields")
	}
	result := collabDecode[struct {
		Bundle domain.CollabDropBundle `json:"bundle"`
	}](t, collabRequest(t, h, "POST", ep+"/build-drop", map[string]any{}, 200))
	b := result.Bundle
	if len(b.ActiveItems) != 2 || b.Entry.DroppedAt == nil {
		t.Fatalf("bad bundle %+v", b)
	}
	for _, s := range []string{"保留旧接口", "原始文档", "abc123", "commit-e", source.RepoRelativePath} {
		if !strings.Contains(b.PromptMarkdown, s) {
			t.Errorf("prompt missing %q", s)
		}
	}
	if strings.Contains(b.PromptMarkdown, "被划掉的风险") {
		t.Fatal("dismissed item leaked")
	}
	stored, ok, err := store.GetCollabEntry(topic.ID, entry.ID)
	if err != nil || !ok || stored.DroppedAt == nil {
		t.Fatal("drop timestamp not persisted")
	}
	list := collabDecode[[]domain.CollabTopic](t, collabRequest(t, h, "GET", "/api/collab/topics?projectId=p1", nil, 200))
	if len(list) != 1 || list[0].SourceCount != 2 || list[0].EntryCount != 1 || list[0].AuditCount != 1 {
		t.Fatalf("counts: %+v", list)
	}
	collabRequest(t, h, "GET", base, nil, 200)
	collabRequest(t, h, "GET", base+"missing", nil, 404)
	file, _, err := store.GetCollabSource(topic.ID, source.ID)
	if err != nil {
		t.Fatal(err)
	}
	collabRequest(t, h, "DELETE", base+"/sources/"+second.ID, nil, 200)
	collabRequest(t, h, "DELETE", base, nil, 200)
	collabRequest(t, h, "GET", base, nil, 404)
	if _, err = os.Stat(file.StoragePath); !os.IsNotExist(err) {
		t.Fatalf("source not removed: %v", err)
	}
	entries, err := store.ListCollabEntries(topic.ID)
	if err != nil || len(entries) != 0 {
		t.Fatal("entries not deleted")
	}
	sources, err := store.ListCollabSources(topic.ID)
	if err != nil || len(sources) != 0 {
		t.Fatal("sources not deleted")
	}
}
func TestCollabUploadLimitAndEntryKinds(t *testing.T) {
	h, _ := collabTestServer(t)
	topic := collabDecode[domain.CollabTopic](t, collabRequest(t, h, "POST", "/api/collab/topics", map[string]string{"title": "limits"}, 201))
	base := "/api/collab/topics/" + topic.ID
	collabRequest(t, h, "POST", base+"/sources", map[string]string{"fileName": "large.bin", "contentBase64": base64.StdEncoding.EncodeToString(make([]byte, collabMaxSource+1))}, 413)
	collabRequest(t, h, "POST", base+"/sources", map[string]string{"fileName": "bad.bin", "contentBase64": "not base64"}, 400)
	for _, kind := range []string{"comment", "ai_session", "ai_review", "fix_receipt"} {
		collabRequest(t, h, "POST", base+"/entries", map[string]string{"kind": kind, "bodyMarkdown": fmt.Sprintf("%s content", kind)}, 201)
	}
	collabRequest(t, h, "POST", base+"/entries", map[string]string{"kind": "invalid"}, 400)
}

func TestCollabOutcomeMetadataRoundTrip(t *testing.T) {
	h, store := collabTestServer(t)
	topic := collabDecode[domain.CollabTopic](t, collabRequest(t, h, "POST", "/api/collab/topics", map[string]string{"title": "成果回写"}, 201))
	meta := `{"schemaVersion":1,"status":"review","files":[{"path":"报告.md"}]}`
	entry := collabDecode[domain.CollabEntry](t, collabRequest(t, h, "POST", "/api/collab/topics/"+topic.ID+"/entries", domain.CollabEntry{Kind: "fix_receipt", AuthorKind: "ai", Summary: "生成报告", BodyMarkdown: "验证通过", MetaJSON: meta}, 201))
	entries, err := store.ListCollabEntries(topic.ID)
	if err != nil || entry.MetaJSON != meta || len(entries) != 1 || entries[0].MetaJSON != meta {
		t.Fatal(entry, entries, err)
	}
}
