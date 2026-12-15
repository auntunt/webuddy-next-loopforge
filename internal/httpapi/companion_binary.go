package httpapi

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/gin-gonic/gin"
)

type cachedBinaryDigest struct {
	info   os.FileInfo
	sha256 string
}

var (
	companionDigestMu    sync.Mutex
	companionDigestCache = map[string]cachedBinaryDigest{}
)

// serveCompanionBinary distributes prebuilt webuddy-companion binaries for
// self-updating local daemons. It mirrors serveRunnerBinary / serveGateMCPBinary
// on the machine plane, configured via WEBUDDY_COMPANION_BINARY (supporting
// {os} and {arch} placeholders, with automatic .exe lookup on windows).
func serveCompanionBinary(c *gin.Context) {
	targetOS, targetArch, ok := binaryDownloadPlatform(c)
	if !ok {
		return
	}
	pattern := strings.TrimSpace(os.Getenv("WEBUDDY_COMPANION_BINARY"))
	if pattern == "" {
		c.JSON(http.StatusNotFound, gin.H{"error": "companion binary distribution is not configured"})
		return
	}
	path := resolvePlatformBinaryPath(pattern, targetOS, targetArch)
	if path == "" {
		c.JSON(http.StatusNotFound, gin.H{"error": fmt.Sprintf("companion binary %s/%s is not deployed", targetOS, targetArch)})
		return
	}
	c.Header("Cache-Control", "no-store")
	c.Header("X-Content-Type-Options", "nosniff")
	if c.Query("metadata") == "1" {
		digest, size, err := companionBinaryDigest(path)
		if err != nil {
			c.JSON(http.StatusNotFound, gin.H{"error": "binary is not available"})
			return
		}
		_, fullCommit := buildCommit()
		c.JSON(http.StatusOK, gin.H{
			"sha256":  digest,
			"size":    size,
			"os":      targetOS,
			"arch":    targetArch,
			"version": buildVersion(),
			"commit":  fullCommit,
		})
		return
	}
	name := "webuddy-companion"
	if targetOS == "windows" {
		name += ".exe"
	}
	serveBinaryArtifact(c, path, name)
}

func resolvePlatformBinaryPath(pattern, targetOS, targetArch string) string {
	path := strings.ReplaceAll(strings.ReplaceAll(pattern, "{os}", targetOS), "{arch}", targetArch)
	info, err := os.Stat(path)
	if (err != nil || info.IsDir() || info.Size() == 0) && targetOS == "windows" && !strings.HasSuffix(strings.ToLower(path), ".exe") {
		if exeInfo, exeErr := os.Stat(path + ".exe"); exeErr == nil && !exeInfo.IsDir() && exeInfo.Size() > 0 {
			return path + ".exe"
		}
	}
	if err != nil || info.IsDir() || info.Size() == 0 {
		return ""
	}
	return path
}

func companionBinaryDigest(path string) (string, int64, error) {
	file, err := os.OpenInRoot(filepath.Dir(path), filepath.Base(path))
	if err != nil {
		return "", 0, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
		return "", 0, os.ErrNotExist
	}
	companionDigestMu.Lock()
	if cached, ok := companionDigestCache[path]; ok && os.SameFile(cached.info, info) && cached.info.Size() == info.Size() && cached.info.ModTime().Equal(info.ModTime()) {
		companionDigestMu.Unlock()
		return cached.sha256, info.Size(), nil
	}
	companionDigestMu.Unlock()

	h := sha256.New()
	if _, err := io.Copy(h, file); err != nil {
		return "", 0, err
	}
	digest := hex.EncodeToString(h.Sum(nil))
	companionDigestMu.Lock()
	companionDigestCache[path] = cachedBinaryDigest{info: info, sha256: digest}
	companionDigestMu.Unlock()
	return digest, info.Size(), nil
}
