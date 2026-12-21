package httpapi

import (
	"encoding/json"
	"fmt"
	"html"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
)

type desktopReleaseArtifact struct {
	Filename   string `json:"filename"`
	Platform   string `json:"platform,omitempty"`
	Arch       string `json:"arch,omitempty"`
	Label      string `json:"label,omitempty"`
	Size       int64  `json:"size"`
	SHA256     string `json:"sha256"`
	Download   string `json:"downloadUrl"`
	ModifiedAt string `json:"modifiedAt"`
}

type desktopReleaseManifestFile struct {
	Version string `json:"version,omitempty"`
	Commit  string `json:"commit,omitempty"`
	BuiltAt string `json:"builtAt,omitempty"`
}

type desktopReleaseIndex struct {
	Version   string                   `json:"version"`
	Commit    string                   `json:"commit"`
	BuiltAt   string                   `json:"builtAt,omitempty"`
	Artifacts []desktopReleaseArtifact `json:"artifacts"`
}

func resolveDesktopReleaseDir() string {
	if explicit := strings.TrimSpace(os.Getenv("WEBUDDY_DESKTOP_DIR")); explicit != "" {
		if info, err := os.Stat(explicit); err == nil && info.IsDir() {
			return explicit
		}
		return ""
	}
	if pattern := strings.TrimSpace(os.Getenv("WEBUDDY_COMPANION_BINARY")); pattern != "" {
		sibling := filepath.Join(filepath.Dir(pattern), "desktop-releases")
		if info, err := os.Stat(sibling); err == nil && info.IsDir() {
			return sibling
		}
	}
	return ""
}

func isAllowedDesktopArtifactName(name string) bool {
	if name == "" || strings.HasPrefix(name, ".") || strings.ContainsAny(name, `/\`) {
		return false
	}
	if filepath.Base(name) != name {
		return false
	}
	ext := strings.ToLower(filepath.Ext(name))
	switch ext {
	case ".zip", ".dmg", ".exe", ".msi", ".pkg", ".txt", ".json":
		return true
	default:
		return false
	}
}

func classifyDesktopArtifact(name string) (platform, arch, label string) {
	lower := strings.ToLower(name)
	switch {
	case strings.Contains(lower, "macos") || strings.Contains(lower, "darwin"):
		platform = "darwin"
	case strings.Contains(lower, "windows") || strings.Contains(lower, "win"):
		platform = "windows"
	case strings.Contains(lower, "linux"):
		platform = "linux"
	}
	switch {
	case strings.Contains(lower, "arm64") || strings.Contains(lower, "aarch64"):
		arch = "arm64"
	case strings.Contains(lower, "universal"):
		arch = "universal"
	case strings.Contains(lower, "amd64") || strings.Contains(lower, "x64") || strings.Contains(lower, "x86_64"):
		arch = "amd64"
	}
	switch {
	case platform == "darwin" && arch == "arm64":
		label = "macOS (Apple Silicon / M1-M4)"
	case platform == "darwin" && arch == "amd64":
		label = "macOS (Intel x64)"
	case platform == "darwin":
		label = "macOS 桌面端"
	case platform == "windows" && arch == "arm64":
		label = "Windows (ARM64)"
	case platform == "windows":
		label = "Windows (64-bit / Win10-11)"
	case platform == "linux":
		label = "Linux 桌面端"
	case lower == "sha256sums.txt":
		label = "SHA-256 校验清单"
	default:
		label = name
	}
	return platform, arch, label
}

func loadDesktopReleaseIndex(dir, basePrefix string) (desktopReleaseIndex, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return desktopReleaseIndex{}, err
	}
	_, fullCommit := buildCommit()
	out := desktopReleaseIndex{
		Version:   buildVersion(),
		Commit:    fullCommit,
		Artifacts: make([]desktopReleaseArtifact, 0),
	}
	if raw, err := readFileInRoot(dir, "manifest.json"); err == nil {
		var mf desktopReleaseManifestFile
		if json.Unmarshal(raw, &mf) == nil {
			if strings.TrimSpace(mf.Version) != "" {
				out.Version = strings.TrimSpace(mf.Version)
			}
			if strings.TrimSpace(mf.Commit) != "" {
				out.Commit = strings.TrimSpace(mf.Commit)
			}
			out.BuiltAt = strings.TrimSpace(mf.BuiltAt)
		}
	}
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !isAllowedDesktopArtifactName(name) || strings.EqualFold(name, "manifest.json") {
			continue
		}
		fullPath := filepath.Join(dir, name)
		digest, size, err := companionBinaryDigest(fullPath)
		if err != nil {
			continue
		}
		info, err := os.Stat(fullPath)
		if err != nil {
			continue
		}
		platform, arch, label := classifyDesktopArtifact(name)
		out.Artifacts = append(out.Artifacts, desktopReleaseArtifact{
			Filename:   name,
			Platform:   platform,
			Arch:       arch,
			Label:      label,
			Size:       size,
			SHA256:     digest,
			Download:   basePrefix + "/" + name,
			ModifiedAt: info.ModTime().UTC().Format(time.RFC3339),
		})
	}
	sort.Slice(out.Artifacts, func(i, j int) bool {
		// Prioritize primary installers/zips before checksum text files.
		iZip := strings.HasSuffix(strings.ToLower(out.Artifacts[i].Filename), ".zip") || strings.HasSuffix(strings.ToLower(out.Artifacts[i].Filename), ".dmg") || strings.HasSuffix(strings.ToLower(out.Artifacts[i].Filename), ".exe")
		jZip := strings.HasSuffix(strings.ToLower(out.Artifacts[j].Filename), ".zip") || strings.HasSuffix(strings.ToLower(out.Artifacts[j].Filename), ".dmg") || strings.HasSuffix(strings.ToLower(out.Artifacts[j].Filename), ".exe")
		if iZip != jZip {
			return iZip
		}
		return out.Artifacts[i].Filename < out.Artifacts[j].Filename
	})
	return out, nil
}

func readFileInRoot(dir, name string) ([]byte, error) {
	f, err := os.OpenInRoot(dir, name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > 1<<20 {
		return nil, os.ErrInvalid
	}
	buf := make([]byte, info.Size())
	_, err = f.Read(buf)
	return buf, err
}

func formatByteSize(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for v := n / unit; v >= unit; v /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %cB", float64(n)/float64(div), "KMGTPE"[exp])
}

func serveDesktopReleaseIndex(c *gin.Context) {
	dir := resolveDesktopReleaseDir()
	if dir == "" {
		c.JSON(http.StatusNotFound, gin.H{"error": "desktop release distribution is not configured"})
		return
	}
	basePrefix := strings.TrimSuffix(c.Request.URL.Path, "/")
	if basePrefix == "" {
		basePrefix = "/deploy/desktop"
	}
	idx, err := loadDesktopReleaseIndex(dir, basePrefix)
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "desktop release directory is not readable"})
		return
	}
	c.Header("Cache-Control", "no-store")
	c.Header("X-Content-Type-Options", "nosniff")

	wantJSON := strings.EqualFold(c.Query("format"), "json") || !strings.Contains(c.GetHeader("Accept"), "text/html")
	if wantJSON {
		c.JSON(http.StatusOK, idx)
		return
	}

	var rows strings.Builder
	for _, a := range idx.Artifacts {
		shortSHA := a.SHA256
		if len(shortSHA) > 12 {
			shortSHA = shortSHA[:12]
		}
		rows.WriteString(fmt.Sprintf(
			`<div class="card"><div><div class="title">%s</div><div class="meta">%s · %s · SHA256 <code>%s…</code></div></div><a class="btn" href="%s">下载</a></div>`,
			html.EscapeString(a.Label),
			html.EscapeString(a.Filename),
			html.EscapeString(formatByteSize(a.Size)),
			html.EscapeString(shortSHA),
			html.EscapeString(a.Download),
		))
	}
	if len(idx.Artifacts) == 0 {
		rows.WriteString(`<div class="empty">当前尚未发布桌面端安装包，请在 Mac mini 上运行打包脚本。</div>`)
	}
	shortCommit := idx.Commit
	if len(shortCommit) > 8 {
		shortCommit = shortCommit[:8]
	}
	page := fmt.Sprintf(`<!doctype html>
<html lang="zh-CN">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1">
<title>Webuddy Companion 客户端下载</title>
<style>
  body { font-family: -apple-system, BlinkMacSystemFont, "Segoe UI", Roboto, sans-serif; background: #f6f7f9; color: #111827; margin: 0; padding: 32px 16px; }
  .wrap { max-width: 720px; margin: 0 auto; }
  h1 { font-size: 24px; margin: 0 0 8px; }
  .sub { color: #6b7280; font-size: 14px; margin-bottom: 24px; }
  .card { background: #fff; border: 1px solid #e5e7eb; border-radius: 12px; padding: 16px 20px; margin-bottom: 12px; display: flex; justify-content: space-between; align-items: center; gap: 16px; }
  .title { font-weight: 600; font-size: 16px; margin-bottom: 4px; }
  .meta { color: #6b7280; font-size: 13px; }
  code { background: #f3f4f6; padding: 2px 5px; border-radius: 4px; font-size: 12px; }
  .btn { background: #2563eb; color: #fff; text-decoration: none; padding: 9px 18px; border-radius: 8px; font-size: 14px; font-weight: 500; white-space: nowrap; }
  .btn:hover { background: #1d4ed8; }
  .tip { background: #eff6ff; border: 1px solid #bfdbfe; color: #1e40af; border-radius: 10px; padding: 12px 16px; font-size: 13px; line-height: 1.6; margin-top: 20px; }
  .empty { background: #fff; border: 1px dashed #d1d5db; border-radius: 12px; padding: 24px; color: #6b7280; text-align: center; }
</style>
</head>
<body>
<div class="wrap">
  <h1>Webuddy Companion 客户端下载</h1>
  <div class="sub">版本 <code>%s</code> · 提交 <code>%s</code>%s · <a href="%s?format=json">JSON 清单</a></div>
  %s
  <div class="tip">
    <strong>使用提示：</strong><br>
    · <strong>Windows</strong>：解压 <code>.zip</code> 后直接双击 <code>Webuddy Companion.exe</code>（Windows 10/11 内置 WebView2，开箱即用）。<br>
    · <strong>macOS</strong>：解压 <code>.zip</code> 后将 <code>Webuddy Companion.app</code> 拖入「应用程序」；如遇未签名提示，可右键 → 打开，或运行 <code>xattr -dr com.apple.quarantine "/Applications/Webuddy Companion.app"</code>。
  </div>
</div>
</body>
</html>`,
		html.EscapeString(idx.Version),
		html.EscapeString(shortCommit),
		func() string {
			if idx.BuiltAt != "" {
				return " · 构建于 " + html.EscapeString(idx.BuiltAt)
			}
			return ""
		}(),
		html.EscapeString(basePrefix),
		rows.String(),
	)
	c.Data(http.StatusOK, "text/html; charset=utf-8", []byte(page))
}

func serveDesktopReleaseArtifact(c *gin.Context) {
	dir := resolveDesktopReleaseDir()
	if dir == "" {
		c.JSON(http.StatusNotFound, gin.H{"error": "desktop release distribution is not configured"})
		return
	}
	filename := strings.TrimSpace(c.Param("filename"))
	if !isAllowedDesktopArtifactName(filename) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid desktop artifact filename"})
		return
	}
	fullPath := filepath.Join(dir, filename)
	c.Header("Cache-Control", "no-store")
	c.Header("X-Content-Type-Options", "nosniff")
	if c.Query("metadata") == "1" {
		digest, size, err := companionBinaryDigest(fullPath)
		if err != nil {
			c.JSON(http.StatusNotFound, gin.H{"error": "desktop artifact is not available"})
			return
		}
		info, err := os.Stat(fullPath)
		if err != nil {
			c.JSON(http.StatusNotFound, gin.H{"error": "desktop artifact is not available"})
			return
		}
		_, fullCommit := buildCommit()
		c.JSON(http.StatusOK, gin.H{
			"filename":   filename,
			"sha256":     digest,
			"size":       size,
			"modifiedAt": info.ModTime().UTC().Format(time.RFC3339),
			"version":    buildVersion(),
			"commit":     fullCommit,
		})
		return
	}
	serveBinaryArtifact(c, fullPath, filename)
}
