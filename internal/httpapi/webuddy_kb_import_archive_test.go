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
	wsDir := t.TempDir()
	t.Setenv("AGENTFLOW_WORKSPACES", wsDir)

	makeZip := func(files map[string]string) []byte {
		var zipBuf bytes.Buffer
		zw := zip.NewWriter(&zipBuf)
		for name, content := range files {
			w, err := zw.Create(name)
			if err != nil {
				t.Fatal(err)
			}
			_, _ = w.Write([]byte(content))
		}
		if err := zw.Close(); err != nil {
			t.Fatal(err)
		}
		return zipBuf.Bytes()
	}

	upload := func(h http.Handler, zipData []byte) *httptest.ResponseRecorder {
		var body bytes.Buffer
		mw := multipart.NewWriter(&body)
		fw, err := mw.CreateFormFile("file", "demo-app.zip")
		if err != nil {
			t.Fatal(err)
		}
		_, _ = fw.Write(zipData)
		_ = mw.WriteField("name", "压缩包演示项目")
		_ = mw.Close()

		req := httptest.NewRequest(http.MethodPost, "/api/webuddy/kb/import-archive", &body)
		req.Header.Set("Content-Type", mw.FormDataContentType())
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		return w
	}

	f := cvBNewHTTPFixture(t)

	// 1. Archive containing a Zip-Slip traversal entry must be rejected outright with 400.
	slipZip := makeZip(map[string]string{
		"demo-app/README.md": "# Demo App\n",
		"../evil.txt":        "should-be-rejected",
	})
	wSlip := upload(f.h, slipZip)
	if wSlip.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on Zip-Slip archive, got %d: %s", wSlip.Code, wSlip.Body.String())
	}
	if _, err := os.Stat(filepath.Join(wsDir, "evil.txt")); err == nil {
		t.Fatalf("zipslip guard failed: evil.txt should not be extracted")
	}

	// 2. Clean single-root archive (with OS metadata junk filtered out) succeeds with 200.
	cleanZip := makeZip(map[string]string{
		"demo-app/README.md":  "# Demo App\n",
		"demo-app/main.go":    "package main\nfunc main(){}\n",
		"__MACOSX/._main.go":  "apple-double",
		"demo-app/.DS_Store":  "finder-junk",
	})
	w := upload(f.h, cleanZip)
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
	proj, _ := res["project"].(map[string]any)
	if proj["name"] != "压缩包演示项目" {
		t.Fatalf("unexpected project name: %+v", proj)
	}
}
