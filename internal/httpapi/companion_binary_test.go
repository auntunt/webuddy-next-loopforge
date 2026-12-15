package httpapi

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/gin-gonic/gin"
)

func serveCompanionBinaryViaGin(target string) *httptest.ResponseRecorder {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.GET("/runners/webuddy-companion", serveCompanionBinary)
	r.GET("/deploy/webuddy-companion", serveCompanionBinary)
	req := httptest.NewRequest(http.MethodGet, target, nil)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	return rec
}

func TestServeCompanionBinaryMetadataDownloadAndCacheInvalidation(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "webuddy-companion-darwin-arm64")
	v1 := []byte("\xcf\xfa\xed\xfepayload-v1")
	if err := os.WriteFile(bin, v1, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("WEBUDDY_COMPANION_BINARY", filepath.Join(dir, "webuddy-companion-{os}-{arch}"))
	prevVer, prevCommit := BuildVersion, BuildCommit
	t.Cleanup(func() { BuildVersion, BuildCommit = prevVer, prevCommit })
	BuildVersion = "v0.1.0-collab"
	BuildCommit = "abcdef1234567890abcdef1234567890abcdef12"

	rec := serveCompanionBinaryViaGin("/runners/webuddy-companion?os=darwin&arch=arm64&metadata=1")
	if rec.Code != http.StatusOK {
		t.Fatalf("metadata status=%d body=%s", rec.Code, rec.Body.String())
	}
	if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
		t.Fatalf("expected Cache-Control=no-store, got %q", cc)
	}
	var meta struct {
		SHA256  string `json:"sha256"`
		Size    int64  `json:"size"`
		OS      string `json:"os"`
		Arch    string `json:"arch"`
		Version string `json:"version"`
		Commit  string `json:"commit"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &meta); err != nil {
		t.Fatal(err)
	}
	wantV1 := sha256.Sum256(v1)
	if meta.SHA256 != hex.EncodeToString(wantV1[:]) || meta.Size != int64(len(v1)) || meta.OS != "darwin" || meta.Arch != "arm64" {
		t.Fatalf("unexpected metadata: %+v", meta)
	}
	if meta.Version != "v0.1.0-collab" || meta.Commit != BuildCommit {
		t.Fatalf("unexpected version/commit: %+v", meta)
	}

	dl := serveCompanionBinaryViaGin("/deploy/webuddy-companion?os=darwin&arch=arm64")
	if dl.Code != http.StatusOK || dl.Body.String() != string(v1) {
		t.Fatalf("download status=%d len=%d", dl.Code, dl.Body.Len())
	}
	if cd := dl.Header().Get("Content-Disposition"); cd != `attachment; filename="webuddy-companion"` {
		t.Fatalf("unexpected Content-Disposition: %q", cd)
	}

	// Atomic rename with identical length must invalidate digest cache via os.SameFile.
	v2 := []byte("\xcf\xfa\xed\xfepayload-v2")
	tmp := filepath.Join(dir, ".tmp-v2")
	if err := os.WriteFile(tmp, v2, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, bin); err != nil {
		t.Fatal(err)
	}
	rec2 := serveCompanionBinaryViaGin("/runners/webuddy-companion?os=darwin&arch=arm64&metadata=1")
	var meta2 struct {
		SHA256 string `json:"sha256"`
	}
	_ = json.Unmarshal(rec2.Body.Bytes(), &meta2)
	wantV2 := sha256.Sum256(v2)
	if meta2.SHA256 != hex.EncodeToString(wantV2[:]) {
		t.Fatalf("stale cached digest: got %s want %x", meta2.SHA256, wantV2)
	}
}

func TestServeCompanionBinaryWindowsExeFallbackAndGuards(t *testing.T) {
	dir := t.TempDir()
	outside := filepath.Join(t.TempDir(), "secret")
	_ = os.WriteFile(outside, []byte("nope"), 0o600)
	_ = os.WriteFile(filepath.Join(dir, "webuddy-companion-windows-amd64.exe"), []byte("MZexe"), 0o755)
	_ = os.Symlink(outside, filepath.Join(dir, "webuddy-companion-linux-amd64"))

	// Unconfigured env returns 404.
	t.Setenv("WEBUDDY_COMPANION_BINARY", "")
	if rec := serveCompanionBinaryViaGin("/runners/webuddy-companion?os=darwin&arch=arm64"); rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 when unconfigured, got %d", rec.Code)
	}

	t.Setenv("WEBUDDY_COMPANION_BINARY", filepath.Join(dir, "webuddy-companion-{os}-{arch}"))
	win := serveCompanionBinaryViaGin("/runners/webuddy-companion?os=windows&arch=amd64")
	if win.Code != http.StatusOK || win.Header().Get("Content-Disposition") != `attachment; filename="webuddy-companion.exe"` {
		t.Fatalf("windows fallback failed: code=%d cd=%q", win.Code, win.Header().Get("Content-Disposition"))
	}
	// Symlink escaping root must be rejected by os.OpenInRoot.
	if esc := serveCompanionBinaryViaGin("/runners/webuddy-companion?os=linux&arch=amd64&metadata=1"); esc.Code != http.StatusNotFound {
		t.Fatalf("expected symlink escape rejected with 404, got %d", esc.Code)
	}
	// Missing platform returns 404; unsupported OS returns 400.
	if miss := serveCompanionBinaryViaGin("/runners/webuddy-companion?os=darwin&arch=amd64"); miss.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for missing arch, got %d", miss.Code)
	}
	if bad := serveCompanionBinaryViaGin("/runners/webuddy-companion?os=freebsd&arch=amd64"); bad.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for unsupported os, got %d", bad.Code)
	}
}
