package web

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func TestADEAssetsEmbeddedAndReferenced(t *testing.T) {
	indexHTML, err := fs.ReadFile(Files, "index.html")
	if err != nil {
		t.Fatalf("read embedded index.html: %v", err)
	}
	html := string(indexHTML)

	requiredAssets := []string{
		"app/warm-collab.css",
		"app/ade-workitems.css",
		"app/ade-taste-graph.js",
		"app/ade-workitems.js",
	}
	for _, asset := range requiredAssets {
		data, err := fs.ReadFile(Files, asset)
		if err != nil || len(data) == 0 {
			t.Fatalf("expected embedded asset %s to exist and be non-empty: %v", asset, err)
		}
		if !strings.Contains(html, "/"+asset) {
			t.Fatalf("index.html must load /%s", asset)
		}
	}

	// Strict CSP check: zero external https:// CDN/font stylesheet or script URLs in HTML/CSS.
	externalAssetPattern := regexp.MustCompile(`(?i)(<link[^>]+href=["']https?://|<script[^>]+src=["']https?://|@import\s+url\(["']?https?://|url\(["']?https?://)`)
	for _, path := range []string{"index.html", "vscode.html", "app/harness-ui.css", "app/warm-collab.css", "app/ade-workitems.css"} {
		data, err := fs.ReadFile(Files, path)
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		if loc := externalAssetPattern.FindString(string(data)); loc != "" {
			t.Fatalf("external CDN/font reference %q found in %s (violates strict CSP)", loc, path)
		}
	}
}

func TestADENoLegacyCollabOrSpaceRoutes(t *testing.T) {
	legacyRoute := regexp.MustCompile(`/api/(?:collab|rooms|spaces|webuddy/events)\b`)
	err := filepath.WalkDir(".", func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			if d.Name() == "native-chat" || d.Name() == "vscode-web" {
				return filepath.SkipDir
			}
			return nil
		}
		if strings.HasSuffix(path, ".test.mjs") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		if !(strings.HasSuffix(path, ".js") || strings.HasSuffix(path, ".html")) {
			return nil
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if match := legacyRoute.FindString(string(raw)); match != "" {
			t.Errorf("legacy route %q still referenced in %s; migrate to /api/v1/...", match, path)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk web/: %v", err)
	}
}

func TestADEReadOnlyVSCodeSupport(t *testing.T) {
	vscodeHTML, err := fs.ReadFile(Files, "vscode.html")
	if err != nil {
		t.Fatalf("read vscode.html: %v", err)
	}
	if !strings.Contains(string(vscodeHTML), "vscode-readonly-banner") {
		t.Fatalf("vscode.html missing readonly banner style")
	}

	vscodeJS, err := fs.ReadFile(Files, "vscode.js")
	if err != nil {
		t.Fatalf("read vscode.js: %v", err)
	}
	vs := string(vscodeJS)
	for _, needle := range []string{"params.get('workItem')", "params.get('treeSha')", "params.get('readonly')", "/api/v1/work-items/", "data-ade-readonly-banner"} {
		if !strings.Contains(vs, needle) {
			t.Fatalf("vscode.js missing %q for read-only candidate snapshots", needle)
		}
	}

	extJS, err := fs.ReadFile(Files, "extensions/agentflow-workspace/extension.js")
	if err != nil {
		t.Fatalf("read extension.js: %v", err)
	}
	ext := string(extJS)
	for _, needle := range []string{"/vscode/tree", "/vscode/file", "/vscode/diff", "NoPermissions"} {
		if !strings.Contains(ext, needle) {
			t.Fatalf("extension.js missing %q for read-only candidate snapshots", needle)
		}
	}
}

func TestCloudHubAssetsLightAndStrictCSP(t *testing.T) {
	files := []string{"hub.html", "hub/hub.css", "hub/hub.js"}
	totalBytes := 0
	externalRef := regexp.MustCompile(`(?i)(href=["']https?://|src=["']https?://|@import\s+url\(["']?https?://|url\(["']?https?://)`)
	inlineHandler := regexp.MustCompile(`(?i)\son[a-z]+\s*=`)
	for _, name := range files {
		raw, err := fs.ReadFile(Files, name)
		if err != nil || len(raw) == 0 {
			t.Fatalf("embedded cloud hub asset %s missing or empty: %v", name, err)
		}
		totalBytes += len(raw)
		content := string(raw)
		if loc := externalRef.FindString(content); loc != "" {
			t.Fatalf("external asset URL %q forbidden in %s (strict CSP)", loc, name)
		}
		if name == "hub.html" || name == "hub/hub.js" {
			if strings.Contains(content, "<script>") {
				t.Fatalf("inline <script> forbidden in %s", name)
			}
			if loc := inlineHandler.FindString(content); loc != "" {
				t.Fatalf("inline event handler %q forbidden in %s", loc, name)
			}
		}
	}
	if totalBytes >= 120*1024 {
		t.Fatalf("Cloud Hub shell should stay lightweight (<120KB uncompressed), got %d bytes", totalBytes)
	}
	hubHTML, _ := fs.ReadFile(Files, "hub.html")
	for _, needle := range []string{`/hub/hub.css`, `/hub/hub.js`, `data-nav="my-work"`, `data-nav="projects"`, `data-nav="knowledge"`, `data-nav="overview"`, `data-nav="devices"`, `data-nav="keys"`} {
		if !strings.Contains(string(hubHTML), needle) {
			t.Fatalf("hub.html missing %q", needle)
		}
	}
}
