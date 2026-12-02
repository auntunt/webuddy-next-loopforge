package httpapi

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"agentflow/internal/domain"
)

func buildTestZipBytes(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, content := range files {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatalf("zip create %s: %v", name, err)
		}
		if _, err := w.Write([]byte(content)); err != nil {
			t.Fatalf("zip write %s: %v", name, err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("zip close: %v", err)
	}
	return buf.Bytes()
}

func postArchiveMultipart(t *testing.T, srv http.Handler, ck *http.Cookie, urlPath, filename string, data []byte) *httptest.ResponseRecorder {
	t.Helper()
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	part, err := mw.CreateFormFile("file", filename)
	if err != nil {
		t.Fatalf("CreateFormFile: %v", err)
	}
	if _, err := part.Write(data); err != nil {
		t.Fatalf("part.Write: %v", err)
	}
	_ = mw.Close()
	req := httptest.NewRequest(http.MethodPost, "http://example.com"+urlPath, &body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("Origin", "http://example.com")
	req.AddCookie(ck)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	return rec
}

func TestArchiveUploadFoolproofGuardsAndConcurrentBurst(t *testing.T) {
	t.Setenv("WEBUDDY_UPLOADED_REPOS_DIR", t.TempDir())
	store, srv := setupSecurityRegressionServer(t)
	ckAdmin, adminID := regSecurityUser(t, srv, store, "admin", "Admin")
	if err := store.PutProject(domain.Project{ID: "proj-zip-fool", Key: "ZFL", Name: "Zip Fool", OwnerID: adminID}); err != nil {
		t.Fatalf("PutProject: %v", err)
	}

	// 1. macOS / Windows junk-only archive must return 400 (never 200 with fatal gitHead).
	junkZip := buildTestZipBytes(t, map[string]string{
		"__MACOSX/._main.go": "junk",
		".DS_Store":          "junk",
		"Thumbs.db":          "junk",
	})
	recJunk := postArchiveMultipart(t, srv, ckAdmin, "/api/webuddy/projects/proj-zip-fool/upload-archive", "mac-junk.zip", junkZip)
	if recJunk.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on OS-junk-only archive, got %d %s", recJunk.Code, recJunk.Body.String())
	}

	// 2. Mixed Zip-Slip archive (traversal + valid file) must reject whole archive with 400.
	slipZip := buildTestZipBytes(t, map[string]string{
		"../../escaped_fool_test.txt": "pwned",
		"ok.go":                       "package main\nfunc main(){}\n",
	})
	recSlip := postArchiveMultipart(t, srv, ckAdmin, "/api/webuddy/projects/proj-zip-fool/upload-archive", "mixed-slip.zip", slipZip)
	if recSlip.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on mixed Zip-Slip archive, got %d %s", recSlip.Code, recSlip.Body.String())
	}
	if _, err := os.Stat(filepath.Join(os.TempDir(), "escaped_fool_test.txt")); err == nil {
		t.Fatalf("zip-slip file escaped to temp dir")
	}

	// 3. 5-way concurrent burst upload of a valid ZIP must all succeed (no 500 race).
	validZip := buildTestZipBytes(t, map[string]string{
		"app/main.go": "package main\nfunc main(){}\n",
	})
	const burst = 5
	codes := make([]int, burst)
	heads := make([]string, burst)
	var wg sync.WaitGroup
	for i := 0; i < burst; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			rec := postArchiveMultipart(t, srv, ckAdmin, "/api/webuddy/projects/proj-zip-fool/upload-archive", "valid.zip", validZip)
			codes[idx] = rec.Code
			var resp struct {
				GitHead string `json:"gitHead"`
			}
			_ = json.Unmarshal(rec.Body.Bytes(), &resp)
			heads[idx] = resp.GitHead
		}(i)
	}
	wg.Wait()
	for i, code := range codes {
		if code != http.StatusOK {
			t.Fatalf("burst upload %d failed with HTTP %d (codes=%v)", i, code, codes)
		}
		if strings.Contains(strings.ToLower(heads[i]), "fatal:") {
			t.Fatalf("burst upload %d returned corrupted gitHead %q", i, heads[i])
		}
	}
}

func TestProjectAndIssueWhitespaceAndLengthGuards(t *testing.T) {
	store, srv := setupSecurityRegressionServer(t)
	ckAdmin, adminID := regSecurityUser(t, srv, store, "admin", "Admin")
	if err := store.PutProject(domain.Project{ID: "proj-valid-1", Key: "PV1", Name: "Valid Project", OwnerID: adminID}); err != nil {
		t.Fatalf("PutProject: %v", err)
	}

	postJSON := func(path string, payload map[string]any) *httptest.ResponseRecorder {
		raw, _ := json.Marshal(payload)
		req := httptest.NewRequest(http.MethodPost, "http://example.com"+path, bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", "http://example.com")
		req.AddCookie(ckAdmin)
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		return rec
	}

	// Whitespace project name, traversal ID, and >200 rune name must be rejected with 400.
	badProjects := []map[string]any{
		{"id": "p-space", "name": "   \t\n  "},
		{"id": "../escape", "name": "Escape"},
		{"id": "p-huge", "name": strings.Repeat("超", 201)},
	}
	for _, p := range badProjects {
		if rec := postJSON("/api/projects", p); rec.Code != http.StatusBadRequest {
			t.Fatalf("POST /api/projects %+v expected 400, got %d %s", p, rec.Code, rec.Body.String())
		}
	}

	// Whitespace issue title and >500 rune title must be rejected with 400.
	badIssues := []map[string]any{
		{"projectId": "proj-valid-1", "title": "   \t\n  "},
		{"projectId": "proj-valid-1", "title": strings.Repeat("长", 501)},
	}
	for _, iss := range badIssues {
		if rec := postJSON("/api/issues", iss); rec.Code != http.StatusBadRequest {
			t.Fatalf("POST /api/issues expected 400, got %d %s", rec.Code, rec.Body.String())
		}
	}
}
