package runner

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/gitwork"
)

type repoArchiveFetcher func(ctx context.Context, repoID, destDir string) error

type repoArchiveFetcherKey struct{}

func withRepoArchiveFetcher(ctx context.Context, fn repoArchiveFetcher) context.Context {
	if fn == nil {
		return ctx
	}
	return context.WithValue(ctx, repoArchiveFetcherKey{}, fn)
}

func repoArchiveFetcherFromContext(ctx context.Context) repoArchiveFetcher {
	if ctx == nil {
		return nil
	}
	fn, _ := ctx.Value(repoArchiveFetcherKey{}).(repoArchiveFetcher)
	return fn
}

// isLocalFilesystemPath reports whether raw looks like an absolute local
// filesystem path (Unix or Windows) rather than a remote Git URL.
func isLocalFilesystemPath(raw string) bool {
	s := strings.TrimSpace(raw)
	if s == "" || strings.Contains(s, "://") || gitwork.IsSSHReference(s) {
		return false
	}
	if strings.HasPrefix(s, "/") || filepath.IsAbs(s) {
		return true
	}
	// Windows drive letter path such as C:\... or C:/...
	if len(s) >= 3 && ((s[0] >= 'a' && s[0] <= 'z') || (s[0] >= 'A' && s[0] <= 'Z')) && s[1] == ':' && (s[2] == '\\' || s[2] == '/') {
		return true
	}
	return false
}

// DownloadRepositoryArchive downloads a control-plane-hosted archive repository
// (.tar.gz) and extracts it safely into destDir.
func (c *Client) DownloadRepositoryArchive(ctx context.Context, repoID, destDir string) error {
	repoID = strings.TrimSpace(repoID)
	if repoID == "" {
		return fmt.Errorf("missing repository id for archive download")
	}
	reqCtx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()

	endpoint := c.base + "/runners/repo-archives/" + url.PathEscape(repoID)
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, endpoint, nil)
	if err != nil {
		return err
	}
	if session := c.sessionToken(); session != "" {
		req.Header.Set("Authorization", "Bearer "+session)
	}
	client := &http.Client{Timeout: 5 * time.Minute}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("download repository archive %s: %w", repoID, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized {
		return ErrUnauthorized
	}
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("download repository archive %s: HTTP %d: %s", repoID, resp.StatusCode, strings.TrimSpace(string(body)))
	}
	log.Printf("runner archive sync: downloading repository %s into %s", repoID, destDir)
	return extractTarGzSafely(resp.Body, destDir)
}

const maxExtractedArchiveBytes = 512 << 20 // 512 MiB safety cap

func extractTarGzSafely(r io.Reader, destDir string) error {
	gz, err := gzip.NewReader(r)
	if err != nil {
		return fmt.Errorf("open archive gzip stream: %w", err)
	}
	defer gz.Close()

	absDest, err := filepath.Abs(destDir)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(absDest, 0o755); err != nil {
		return err
	}
	tr := tar.NewReader(gz)
	var totalBytes int64
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return fmt.Errorf("read archive tar stream: %w", err)
		}
		cleanRel := filepath.Clean(filepath.FromSlash(strings.TrimSpace(hdr.Name)))
		if cleanRel == "." || cleanRel == "" || filepath.IsAbs(cleanRel) || strings.HasPrefix(cleanRel, ".."+string(filepath.Separator)) || cleanRel == ".." {
			continue
		}
		target := filepath.Join(absDest, cleanRel)
		if !strings.HasPrefix(target, absDest+string(filepath.Separator)) && target != absDest {
			continue
		}
		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, 0o755); err != nil {
				return err
			}
		case tar.TypeReg, tar.TypeRegA:
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			perm := os.FileMode(hdr.Mode) & 0o777
			if perm == 0 {
				perm = 0o644
			}
			f, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, perm)
			if err != nil {
				return err
			}
			remaining := maxExtractedArchiveBytes - totalBytes
			if remaining <= 0 {
				_ = f.Close()
				return fmt.Errorf("repository archive exceeds maximum extracted size (%d bytes)", maxExtractedArchiveBytes)
			}
			n, copyErr := io.Copy(f, io.LimitReader(tr, remaining+1))
			closeErr := f.Close()
			if copyErr != nil {
				return copyErr
			}
			if closeErr != nil {
				return closeErr
			}
			totalBytes += n
			if totalBytes > maxExtractedArchiveBytes {
				return fmt.Errorf("repository archive exceeds maximum extracted size (%d bytes)", maxExtractedArchiveBytes)
			}
		}
	}
	return nil
}

// prepareExtractedArchiveGitRepo ensures an archive synced from the control
// plane is a valid Git repository checked out on the requested WorkBranch so
// downstream baseline recording, diffing, and artifact handoff work identically
// to a Git clone.
func prepareExtractedArchiveGitRepo(ctx context.Context, workspace string, repo *domain.RunnerRepository) error {
	if _, err := os.Stat(filepath.Join(workspace, ".git")); os.IsNotExist(err) {
		if _, initErr := gitwork.C(ctx, workspace, "init", "-b", "main"); initErr != nil {
			if _, fallbackErr := gitwork.C(ctx, workspace, "init"); fallbackErr != nil {
				return fmt.Errorf("git init archive workspace: %w", fallbackErr)
			}
		}
		_, _ = gitwork.C(ctx, workspace, "config", "--local", "user.name", "Webuddy Archive")
		_, _ = gitwork.C(ctx, workspace, "config", "--local", "user.email", "archive@webuddy.local")
		if _, addErr := gitwork.C(ctx, workspace, "add", "-A"); addErr != nil {
			return fmt.Errorf("git add archive workspace: %w", addErr)
		}
		_, _ = gitwork.C(ctx, workspace, "commit", "--allow-empty", "-m", "chore: import control-plane archive")
	}
	if _, ok := gitwork.RevParse(ctx, workspace, "HEAD"); !ok {
		_, _ = gitwork.C(ctx, workspace, "config", "--local", "user.name", "Webuddy Archive")
		_, _ = gitwork.C(ctx, workspace, "config", "--local", "user.email", "archive@webuddy.local")
		_, _ = gitwork.C(ctx, workspace, "add", "-A")
		_, _ = gitwork.C(ctx, workspace, "commit", "--allow-empty", "-m", "chore: import control-plane archive")
	}
	if detected, revErr := gitwork.C(ctx, workspace, "rev-parse", "--abbrev-ref", "HEAD"); revErr == nil {
		if b := strings.TrimSpace(detected); b != "" && b != "HEAD" && strings.TrimSpace(repo.Ref) == "" {
			repo.Ref = b
		}
	}
	workBranch := strings.TrimSpace(repo.WorkBranch)
	if workBranch != "" {
		if _, err := gitwork.C(ctx, workspace, "checkout", "-B", workBranch); err != nil {
			return fmt.Errorf("checkout archive work branch %s: %w", workBranch, err)
		}
	}
	return nil
}
