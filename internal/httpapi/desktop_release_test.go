package httpapi

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

func serveDesktopReleaseViaGin(target, accept string) *httptest.ResponseRecorder {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.GET("/deploy/desktop", serveDesktopReleaseIndex)
	r.GET("/deploy/desktop/:filename", serveDesktopReleaseArtifact)
	r.GET("/runners/desktop", serveDesktopReleaseIndex)
	r.GET("/runners/desktop/:filename", serveDesktopReleaseArtifact)
	req := httptest.NewRequest(http.MethodGet, target, nil)
	if accept != "" {
		req.Header.Set("Accept", accept)
	}
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	return rec
}

func TestServeDesktopReleaseIndexDownloadAndGuards(t *testing.T) {
	dir := t.TempDir()
	macPayload := []byte("PK\x03\x04mac-zip-payload")
	winPayload := []byte("PK\x03\x04win-zip-payload")
	if err := os.WriteFile(filepath.Join(dir, "Webuddy-Companion-macOS-arm64.zip"), macPayload, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "Webuddy-Companion-Windows-amd64.zip"), winPayload, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "SHA256SUMS.txt"), []byte("checksums\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "manifest.json"), []byte(`{"version":"v0.2.0-desktop","commit":"1234567890abcdef","builtAt":"2026-12-21T06:00:00Z"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "secret.zip")
	_ = os.WriteFile(outside, []byte("secret"), 0o600)
	_ = os.Symlink(outside, filepath.Join(dir, "escape.zip"))
	_ = os.WriteFile(filepath.Join(dir, "ignored.sh"), []byte("#!/bin/sh\n"), 0o644)

	// Unconfigured returns 404.
	t.Setenv("WEBUDDY_DESKTOP_DIR", "")
	t.Setenv("WEBUDDY_COMPANION_BINARY", "")
	if rec := serveDesktopReleaseViaGin("/deploy/desktop", "application/json"); rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 when unconfigured, got %d", rec.Code)
	}

	t.Setenv("WEBUDDY_DESKTOP_DIR", dir)

	// JSON index excludes manifest.json, ignored.sh, and escaping symlinks.
	rec := serveDesktopReleaseViaGin("/deploy/desktop?format=json", "text/html")
	if rec.Code != http.StatusOK {
		t.Fatalf("index status=%d body=%s", rec.Code, rec.Body.String())
	}
	var idx desktopReleaseIndex
	if err := json.Unmarshal(rec.Body.Bytes(), &idx); err != nil {
		t.Fatal(err)
	}
	if idx.Version != "v0.2.0-desktop" || idx.Commit != "1234567890abcdef" || idx.BuiltAt != "2026-12-21T06:00:00Z" {
		t.Fatalf("unexpected manifest metadata: %+v", idx)
	}
	if len(idx.Artifacts) != 3 {
		t.Fatalf("expected 3 artifacts (mac zip, win zip, SHA256SUMS.txt), got %d: %+v", len(idx.Artifacts), idx.Artifacts)
	}
	if idx.Artifacts[0].Filename != "Webuddy-Companion-Windows-amd64.zip" || idx.Artifacts[0].Platform != "windows" || idx.Artifacts[0].Arch != "amd64" {
		t.Fatalf("unexpected first artifact: %+v", idx.Artifacts[0])
	}
	if idx.Artifacts[1].Filename != "Webuddy-Companion-macOS-arm64.zip" || idx.Artifacts[1].Platform != "darwin" || idx.Artifacts[1].Arch != "arm64" {
		t.Fatalf("unexpected second artifact: %+v", idx.Artifacts[1])
	}

	// Browser Accept: text/html renders download page.
	htmlRec := serveDesktopReleaseViaGin("/deploy/desktop", "text/html,application/xhtml+xml")
	if htmlRec.Code != http.StatusOK || !strings.Contains(htmlRec.Header().Get("Content-Type"), "text/html") {
		t.Fatalf("expected HTML download page, got code=%d ct=%q", htmlRec.Code, htmlRec.Header().Get("Content-Type"))
	}
	if !strings.Contains(htmlRec.Body.String(), "Webuddy-Companion-Windows-amd64.zip") || !strings.Contains(htmlRec.Body.String(), "Webuddy-Companion-macOS-arm64.zip") {
		t.Fatalf("HTML page missing release links")
	}

	// Download + metadata endpoint work and verify SHA256.
	metaRec := serveDesktopReleaseViaGin("/deploy/desktop/Webuddy-Companion-Windows-amd64.zip?metadata=1", "")
	if metaRec.Code != http.StatusOK {
		t.Fatalf("metadata status=%d body=%s", metaRec.Code, metaRec.Body.String())
	}
	var meta struct {
		SHA256 string `json:"sha256"`
		Size   int64  `json:"size"`
	}
	if err := json.Unmarshal(metaRec.Body.Bytes(), &meta); err != nil {
		t.Fatal(err)
	}
	wantWin := sha256.Sum256(winPayload)
	if meta.SHA256 != hex.EncodeToString(wantWin[:]) || meta.Size != int64(len(winPayload)) {
		t.Fatalf("unexpected metadata: %+v", meta)
	}

	dl := serveDesktopReleaseViaGin("/deploy/desktop/Webuddy-Companion-Windows-amd64.zip", "")
	if dl.Code != http.StatusOK || dl.Body.String() != string(winPayload) {
		t.Fatalf("download failed: code=%d len=%d", dl.Code, dl.Body.Len())
	}
	if cd := dl.Header().Get("Content-Disposition"); cd != `attachment; filename="Webuddy-Companion-Windows-amd64.zip"` {
		t.Fatalf("unexpected Content-Disposition: %q", cd)
	}

	// Guards: symlink escape rejected, disallowed extension rejected, dotfile rejected.
	if esc := serveDesktopReleaseViaGin("/deploy/desktop/escape.zip", ""); esc.Code != http.StatusNotFound {
		t.Fatalf("expected symlink escape rejected with 404, got %d", esc.Code)
	}
	if badExt := serveDesktopReleaseViaGin("/deploy/desktop/ignored.sh", ""); badExt.Code != http.StatusBadRequest {
		t.Fatalf("expected disallowed extension 400, got %d", badExt.Code)
	}
	if dot := serveDesktopReleaseViaGin("/deploy/desktop/.hidden.zip", ""); dot.Code != http.StatusBadRequest {
		t.Fatalf("expected hidden file 400, got %d", dot.Code)
	}
}

func TestResolveDesktopReleaseDirSiblingFallback(t *testing.T) {
	binDir := t.TempDir()
	desktopDir := filepath.Join(binDir, "desktop-releases")
	if err := os.MkdirAll(desktopDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(desktopDir, "Webuddy-Companion-macOS-arm64.zip"), []byte("PKzip"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("WEBUDDY_DESKTOP_DIR", "")
	t.Setenv("WEBUDDY_COMPANION_BINARY", filepath.Join(binDir, "webuddy-companion-{os}-{arch}"))

	rec := serveDesktopReleaseViaGin("/runners/desktop", "application/json")
	if rec.Code != http.StatusOK {
		t.Fatalf("sibling fallback status=%d body=%s", rec.Code, rec.Body.String())
	}
	var idx desktopReleaseIndex
	if err := json.Unmarshal(rec.Body.Bytes(), &idx); err != nil {
		t.Fatal(err)
	}
	if len(idx.Artifacts) != 1 || idx.Artifacts[0].Download != "/runners/desktop/Webuddy-Companion-macOS-arm64.zip" {
		t.Fatalf("unexpected sibling artifacts: %+v", idx.Artifacts)
	}
}
