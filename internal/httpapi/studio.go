package httpapi

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	htmlpkg "html"
	"io/fs"
	"net/http"
	"os"
	"regexp"
	"strings"
)

var studioAssetRef = regexp.MustCompile(`((?:href|src)=")(/[^"]+\.(?:js|css))(\?v=[^"]*)?(")`)

func stampStudioIndex(static fs.FS, raw []byte) []byte {
	html := string(raw)
	html = studioAssetRef.ReplaceAllStringFunc(html, func(m string) string {
		sub := studioAssetRef.FindStringSubmatch(m)
		if len(sub) < 5 {
			return m
		}
		name := strings.TrimPrefix(sub[2], "/")
		body, err := fs.ReadFile(static, name)
		if err != nil {
			return m
		}
		sum := sha256.Sum256(body)
		return sub[1] + sub[2] + "?v=" + hex.EncodeToString(sum[:8]) + sub[4]
	})
	domain := strings.TrimSpace(os.Getenv("AGENTFLOW_APP_DOMAIN"))
	if domain == "" {
		domain = strings.TrimSpace(os.Getenv("APP_DOMAIN"))
	}
	// A meta tag, not an inline script: the CSP is script-src 'self', so an
	// inline assignment would be blocked. app.js copies it onto window.
	if domain != "" && strings.Contains(html, "</head>") {
		tag := fmt.Sprintf(`<meta name="agentflow-app-domain" content="%s"></head>`, htmlpkg.EscapeString(domain))
		html = strings.Replace(html, "</head>", tag, 1)
	}
	html = injectBuildCommit(html)
	return []byte(html)
}

// BuildVersion and BuildCommit may be injected at link time via -ldflags
// (for example -X agentflow/internal/httpapi.BuildVersion=v0.1.0). Runtime
// environment variables and baked files still take precedence when set.
var (
	BuildVersion string
	BuildCommit  string
)

// defaultBuildCommitFile is written by docker build from WEBUDDY_COMMIT (or
// legacy LOOPFORGE_COMMIT) build-arg, or from git HEAD when none was passed.
const (
	defaultBuildCommitFile  = "/app/webuddy-commit"
	legacyBuildCommitFile   = "/app/loopforge-commit"
	defaultBuildVersionFile = "/app/webuddy-version"
)

var buildVersionPattern = regexp.MustCompile(`^v?(?:0|[1-9][0-9]*)\.(?:0|[1-9][0-9]*)\.(?:0|[1-9][0-9]*)(?:-[0-9A-Za-z.-]+)?(?:\+[0-9A-Za-z.-]+)?$`)

// buildVersion returns the normalized SemVer label (prefixed with "v") baked
// into the binary or supplied via environment/file, or "" when unset/invalid.
func buildVersion() string {
	raw := strings.TrimSpace(versionSource())
	if raw == "" || len(raw) > 64 || !buildVersionPattern.MatchString(raw) {
		return ""
	}
	if !strings.HasPrefix(raw, "v") {
		raw = "v" + raw
	}
	return raw
}

func versionSource() string {
	if raw := strings.TrimSpace(os.Getenv("WEBUDDY_VERSION")); raw != "" {
		return raw
	}
	path := strings.TrimSpace(os.Getenv("WEBUDDY_VERSION_FILE"))
	if path == "" {
		path = defaultBuildVersionFile
	}
	if body, err := os.ReadFile(path); err == nil {
		if trimmed := strings.TrimSpace(string(body)); trimmed != "" {
			return trimmed
		}
	}
	return strings.TrimSpace(BuildVersion)
}

// buildCommit is the git SHA baked into a published image. A short label in
// the corner is enough to tell two images apart.
func buildCommit() (short, full string) {
	raw := strings.ToLower(strings.TrimSpace(commitSource()))
	// 64 covers SHA-256 repositories.
	if len(raw) < 7 || len(raw) > 64 {
		return "", ""
	}
	for _, r := range raw {
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') {
			return "", ""
		}
	}
	return raw[:7], raw
}

func commitSource() string {
	for _, key := range []string{"WEBUDDY_COMMIT", "LOOPFORGE_COMMIT"} {
		if raw := strings.TrimSpace(os.Getenv(key)); raw != "" {
			return raw
		}
	}
	var candidates []string
	for _, key := range []string{"WEBUDDY_COMMIT_FILE", "LOOPFORGE_COMMIT_FILE"} {
		if path := strings.TrimSpace(os.Getenv(key)); path != "" {
			candidates = append(candidates, path)
		}
	}
	if len(candidates) == 0 {
		candidates = []string{defaultBuildCommitFile, legacyBuildCommitFile}
	}
	for _, path := range candidates {
		if body, err := os.ReadFile(path); err == nil {
			if trimmed := strings.TrimSpace(string(body)); trimmed != "" {
				return trimmed
			}
		}
	}
	return strings.TrimSpace(BuildCommit)
}

func injectBuildCommit(html string) string {
	version := buildVersion()
	short, full := buildCommit()
	if (version == "" && short == "") || !strings.Contains(html, "</body>") {
		return html
	}
	text, title := short, "镜像版本 "+full
	switch {
	case version != "" && short != "":
		text = version + " · " + short
		title = "Webuddy " + version + " (" + full + ")"
	case version != "":
		text = version
		title = "Webuddy " + version
	}
	// Inline style: login and vscode pages do not share the workbench stylesheet.
	// The CSP allows style-src 'unsafe-inline' and forbids inline scripts.
	label := fmt.Sprintf(
		`<style>.webuddy-build{position:fixed;right:12px;bottom:8px;z-index:35;margin:0;font:11px/1 ui-monospace,SFMono-Regular,Menlo,Consolas,monospace;letter-spacing:.02em;color:#7c7c82;user-select:text}</style><span class="webuddy-build" title="%s">%s</span></body>`,
		htmlpkg.EscapeString(title),
		htmlpkg.EscapeString(text),
	)
	return strings.Replace(html, "</body>", label, 1)
}

func studioFileServer(static fs.FS) http.Handler {
	files := http.FileServer(http.FS(static))
	native, _ := fs.Sub(static, "native-chat")
	nativeFiles := http.StripPrefix("/chatbot/", http.FileServer(http.FS(native)))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/chatbot/") {
			if strings.HasPrefix(r.URL.Path, "/chatbot/assets/") {
				// Vite emits content-hashed filenames under /chatbot/assets/, safe for immutable caching.
				w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
			} else {
				w.Header().Set("Cache-Control", "no-store")
			}
			nativeFiles.ServeHTTP(w, r)
			return
		}
		if r.URL.Path == "/landing" || r.URL.Path == "/landing.html" {
			raw, err := fs.ReadFile(static, "landing.html")
			if err != nil {
				files.ServeHTTP(w, r)
				return
			}
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("Cache-Control", "no-cache")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(raw)
			return
		}
		if r.URL.Path == "/login.html" {
			raw, err := fs.ReadFile(static, "login.html")
			if err != nil {
				files.ServeHTTP(w, r)
				return
			}
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("Cache-Control", "no-cache")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(injectBuildCommit(string(raw))))
			return
		}
		if r.URL.Path == "/hub" || r.URL.Path == "/hub.html" || (r.URL.Path == "/" && r.URL.Query().Get("view") == "" && r.URL.Query().Get("legacy") == "") {
			if raw, err := fs.ReadFile(static, "hub.html"); err == nil {
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				w.Header().Set("Cache-Control", "no-cache")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write(stampStudioIndex(static, raw))
				return
			}
		}
		if r.URL.Path == "/" || r.URL.Path == "/index.html" || r.URL.Path == "/studio.html" || r.URL.Path == "/vscode.html" {
			// 每次请求实时读取并重新计算版本哈希，
			// 保证前端文件修改后无需重启服务即可生效。
			name := "index.html"
			if r.URL.Path == "/vscode.html" {
				name = "vscode.html"
			}
			raw, err := fs.ReadFile(static, name)
			if err != nil {
				files.ServeHTTP(w, r)
				return
			}
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("Cache-Control", "no-cache")
			// 显式写状态码：gin 的 NoRoute 预设 404，隐式 WriteHeader 会沿用。
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(stampStudioIndex(static, raw))
			return
		}
		if strings.HasPrefix(r.URL.Path, "/extensions/agentflow-workspace/") ||
			r.URL.Path == "/vscode.js" || r.URL.Path == "/vscode.css" {
			w.Header().Set("Cache-Control", "no-store")
		} else if r.URL.Query().Get("v") != "" && (strings.HasSuffix(r.URL.Path, ".js") || strings.HasSuffix(r.URL.Path, ".css")) {
			// stampStudioIndex appends a SHA-256 content hash (?v=<hex>) to every JS/CSS asset.
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		}
		files.ServeHTTP(w, r)
	})
}
