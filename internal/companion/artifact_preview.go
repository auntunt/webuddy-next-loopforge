package companion

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
)

const previewLimit = 200 * 1024

func (svc *Service) artifactWorkspace(ctx context.Context, topic string) string {
	if strings.TrimSpace(topic) == "" {
		return ""
	}
	loop := svc.Loops.Get(topic)
	svc.PTYs.mu.Lock()
	var latest *PTYSession
	for _, session := range svc.PTYs.sessions {
		if session.topicID == topic && (latest == nil || session.startedAt.After(latest.startedAt)) {
			latest = session
		}
	}
	svc.PTYs.mu.Unlock()
	if latest != nil && (loop == nil || latest.startedAt.After(loop.StartedAt)) {
		return latest.worktreePath
	}
	if loop != nil {
		return loop.WorkspacePath
	}
	resolved, err := svc.resolveLoop(ctx, topic, loopRequest{})
	if err != nil {
		return ""
	}
	return resolved.WorkspacePath
}

func previewPath(path string) bool {
	if !outcomePath(path) || !utf8.ValidString(path) || strings.ContainsAny(path, "\\:\x00") || filepath.Clean(path) != path {
		return false
	}
	for _, p := range strings.Split(strings.ToLower(path), "/") {
		if strings.HasPrefix(p, ".env") || strings.Contains(p, "secret") || strings.Contains(p, "token") || strings.HasSuffix(p, ".pem") || strings.HasSuffix(p, ".key") {
			return false
		}
	}
	return true
}

func (svc *Service) artifactPreview(c *gin.Context) {
	path := c.Query("path")
	if !previewPath(path) {
		c.JSON(400, gin.H{"error": "文件路径不允许预览"})
		return
	}
	// Never accept an arbitrary client-supplied directory as the trust root.
	dir := svc.artifactWorkspace(c.Request.Context(), c.Param("id"))
	root, err := os.OpenRoot(dir)
	if err != nil {
		c.JSON(404, gin.H{"error": "未找到议题工作区"})
		return
	}
	defer root.Close()
	// Reject even in-tree symlinks, which could alias a protected filename.
	var info os.FileInfo
	for prefix := path; prefix != "."; prefix = filepath.Dir(prefix) {
		st, err := root.Lstat(prefix)
		if err != nil || st.Mode()&os.ModeSymlink != 0 {
			c.JSON(404, gin.H{"error": "文件不可用"})
			return
		}
		if prefix == path {
			info = st
		}
	}
	if !info.Mode().IsRegular() {
		c.JSON(400, gin.H{"error": "仅支持普通文件"})
		return
	}
	file, err := root.Open(path)
	if err != nil {
		c.JSON(404, gin.H{"error": "文件不可用"})
		return
	}
	defer file.Close()
	actual, err := file.Stat()
	if err != nil || !os.SameFile(info, actual) {
		c.JSON(409, gin.H{"error": "文件已变化"})
		return
	}
	data, err := io.ReadAll(io.LimitReader(file, previewLimit))
	if err != nil {
		c.JSON(500, gin.H{"error": "读取文件失败"})
		return
	}
	truncated := actual.Size() > int64(len(data))
	if truncated {
		start := len(data) - 1
		for start > 0 && !utf8.RuneStart(data[start]) {
			start--
		}
		if start >= 0 && !utf8.FullRune(data[start:]) {
			data = data[:start]
		}
	}
	if !utf8.Valid(data) || strings.IndexFunc(string(data), func(r rune) bool { return unicode.IsControl(r) && r != '\t' && r != '\n' && r != '\r' }) >= 0 {
		c.JSON(415, gin.H{"error": "仅支持 UTF-8 文本"})
		return
	}
	c.JSON(200, gin.H{"ok": true, "path": path, "name": filepath.Base(path), "content": string(data), "truncated": truncated, "size": actual.Size()})
}
