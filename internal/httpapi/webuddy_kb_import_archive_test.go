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
	"testing"
)

func TestWebuddyKBImportArchiveZipCreatesProjectAndGuardsZipSlip(t *testing.T) {
	t.Setenv("AGENTFLOW_WORKSPACES", t.TempDir())

	// Build an in-memory .zip with a single top-level wrapper folder + a ZipSlip attempt
	var zipBuf bytes.Buffer
	zw := zip.NewWriter(&zipBuf)
	addZipFile := func(name, content string) {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = w.Write([]byte(content))
	}
	addZipFile("demo-app/README.md", "# Demo App\n")
	addZipFile("demo-app/main.go", "package main\nfunc main(){}\n")
	addZipFile("../evil.txt", "should-be-ignored")
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}

	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	fw, err := mw.CreateFormFile("file", "demo-app.zip")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = fw.Write(zipBuf.Bytes())
	_ = mw.WriteField("name", "压缩包演示项目")
	_ = mw.Close()

	f := cvBNewHTTPFixture(t)
	req := httptest.NewRequest(http.MethodPost, "/api/webuddy/kb/import-archive", &body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	w := httptest.NewRecorder()
	f.h.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
	}
	var res map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &res); err != nil {
		t.Fatalf("unmarshal failed: %v", err)
	}
	if ok, _ := res["ok"].(bool); !ok {
		t.Fatalf("expected ok=true, got %+v", res)
	}
	localPath, _ := res["localPath"].(string)
	if localPath == "" {
		t.Fatalf("expected non-empty localPath")
	}
	// Single-root unwrap: main.go should live directly under localPath
	if _, err := os.Stat(filepath.Join(localPath, "main.go")); err != nil {
		t.Fatalf("expected unwrapped main.go at %s: %v", localPath, err)
	}
	// ZipSlip file must NOT exist in parent directory
	if _, err := os.Stat(filepath.Join(filepath.Dir(localPath), "evil.txt")); err == nil {
		t.Fatalf("zipslip guard failed: evil.txt should not be extracted")
	}
	proj, _ := res["project"].(map[string]any)
	if proj["name"] != "压缩包演示项目" {
		t.Fatalf("unexpected project name: %+v", proj)
	}
}
