package companion

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"agentflow/internal/domain"
	"github.com/gin-gonic/gin"
)

var (
	astraCodexBin = "codex"
	// Linux kernel MAX_ARG_STRLEN is 131072 bytes (128 KiB) for a single argv string.
	// Switch to stdin + managed prompt file above 104 KiB UTF-8 so multi-byte CJK
	// rule sets never trigger kernel E2BIG ("argument list too long").
	maxArgvPromptBytes = 104 * 1024
	maxSingleArgBytes  = 120 * 1024
	// errPromptTooLargeForArgv indicates a tool invocation cannot pass an oversized
	// prompt safely via argv and does not support stdin/file transport.
	errPromptTooLargeForArgv = errors.New("提示词超出执行工具命令行参数上限且当前模式不支持标准输入传递")
)

func validateArgvByteBudget(args []string) error {
	for i, arg := range args {
		if n := len(arg); n > maxSingleArgBytes {
			return fmt.Errorf("%w（参数 #%d 长度 %d UTF-8 字节，超过单参数安全上限 %d 字节）", errPromptTooLargeForArgv, i+1, n, maxSingleArgBytes)
		}
	}
	return nil
}

// writeManagedPromptFile persists the full prompt atomically inside .webuddy/loop-prompt.md
// (which is excluded from user deliverable diffs) and verifies SHA-256 readback integrity.
func writeManagedPromptFile(workspaceDir, prompt string) (string, string, error) {
	if strings.TrimSpace(workspaceDir) == "" {
		return "", "", nil
	}
	dir := filepath.Join(workspaceDir, ".webuddy")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", "", fmt.Errorf("create managed prompt dir: %w", err)
	}
	wantBytes := []byte(prompt)
	wantSum := sha256.Sum256(wantBytes)
	wantHex := hex.EncodeToString(wantSum[:])
	tmp, err := os.CreateTemp(dir, ".loop-prompt-*.md")
	if err != nil {
		return "", "", fmt.Errorf("create managed prompt temp file: %w", err)
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)
	if _, err := tmp.Write(wantBytes); err != nil {
		_ = tmp.Close()
		return "", "", fmt.Errorf("write managed prompt file: %w", err)
	}
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return "", "", fmt.Errorf("chmod managed prompt file: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return "", "", fmt.Errorf("sync managed prompt file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return "", "", fmt.Errorf("close managed prompt file: %w", err)
	}
	targetPath := filepath.Join(dir, "loop-prompt.md")
	if err := os.Rename(tmpPath, targetPath); err != nil {
		return "", "", fmt.Errorf("rename managed prompt file: %w", err)
	}
	gotBytes, err := os.ReadFile(targetPath)
	if err != nil {
		return "", "", fmt.Errorf("verify managed prompt file: %w", err)
	}
	gotSum := sha256.Sum256(gotBytes)
	gotHex := hex.EncodeToString(gotSum[:])
	if gotHex != wantHex {
		return "", "", fmt.Errorf("managed prompt integrity mismatch: want %s got %s", wantHex, gotHex)
	}
	return targetPath, wantHex, nil
}

func resolveAstraBinary() string {
	bin := strings.TrimSpace(astraCodexBin)
	if bin == "" {
		bin = "codex"
	}
	if p, err := exec.LookPath(bin); err == nil && p != "" {
		return p
	}
	if bin == "codex" {
		if found := findBinary("codex"); found != "" {
			return found
		}
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			if matches, _ := filepath.Glob(filepath.Join(home, ".nvm", "versions", "node", "*", "bin", "codex")); len(matches) > 0 {
				return matches[len(matches)-1]
			}
		}
	}
	return bin
}

func astraCommandEnv(binPath string) []string {
	extras := []string{}
	if dir := filepath.Dir(binPath); dir != "" && dir != "." {
		extras = append(extras, dir)
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		extras = append(extras, filepath.Join(home, ".local", "bin"))
	}
	if runtime.GOOS != "windows" {
		extras = append(extras, "/opt/homebrew/bin", "/usr/local/bin")
	}
	return mergePathIntoEnv(os.Environ(), extras, string(os.PathListSeparator))
}

func mergePathIntoEnv(env []string, extras []string, sep string) []string {
	prefix := strings.Join(extras, sep)
	out := make([]string, 0, len(env)+1)
	replaced := false
	for _, kv := range env {
		if len(kv) >= 5 && strings.EqualFold(kv[:5], "PATH=") {
			if !replaced {
				key := kv[:4]
				val := kv[5:]
				if prefix != "" && val != "" {
					out = append(out, key+"="+prefix+sep+val)
				} else if prefix != "" {
					out = append(out, key+"="+prefix)
				} else {
					out = append(out, kv)
				}
				replaced = true
			}
		} else {
			out = append(out, kv)
		}
	}
	if !replaced && prefix != "" {
		out = append(out, "PATH="+prefix)
	}
	return out
}

// Keep CLI diagnostics out of the shared timeline.
func runAstra(ctx context.Context, timeout time.Duration, dir string, args ...string) (string, error) {
	return runAstraWithStdin(ctx, timeout, dir, "", args...)
}

func runAstraWithStdin(ctx context.Context, timeout time.Duration, dir, stdinText string, args ...string) (string, error) {
	if err := validateArgvByteBudget(args); err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	bin := resolveAstraBinary()
	cmd := exec.CommandContext(ctx, bin, args...)
	cancelCommandGroup(cmd)
	cmd.Dir = dir
	cmd.Env = astraCommandEnv(bin)
	if stdinText != "" {
		cmd.Stdin = strings.NewReader(stdinText)
	}
	cmd.WaitDelay = 3 * time.Second
	out, err := cmd.Output()
	subcmd := ""
	if len(args) > 0 {
		subcmd = args[0]
	}
	if err != nil {
		if ctx.Err() != nil {
			return "", fmt.Errorf("codex %s: %w", subcmd, ctx.Err())
		}
		if errors.Is(err, exec.ErrNotFound) {
			return "", errors.New("codex CLI not found on PATH")
		}
		var exit *exec.ExitError
		if errors.As(err, &exit) && len(exit.Stderr) > 0 {
			return "", fmt.Errorf("codex %s: %w: %s", subcmd, err, strings.TrimSpace(string(exit.Stderr)))
		}
		return "", fmt.Errorf("codex %s: %w", subcmd, err)
	}
	return strings.TrimSpace(string(out)), nil
}

func runAstraReview(ctx context.Context, dir string, args ...string) (string, error) {
	review, err := runAstra(ctx, 180*time.Second, dir, args...)
	if err == nil && review == "" {
		err = errors.New("codex review returned no review text")
	}
	return review, err
}

func (svc *Service) astraReview(c *gin.Context) {
	var req struct {
		WorktreeID    string `json:"worktreeId"`
		WorkspacePath string `json:"workspacePath"`
		BaseBranch    string `json:"baseBranch"`
		Commit        string `json:"commit"`
		Uncommitted   bool   `json:"uncommitted"`
		Prompt        string `json:"prompt"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	if strings.TrimSpace(req.WorktreeID) != "" {
		var wt *WorktreeEntry
		if svc.Worktrees != nil {
			wt, _ = svc.Worktrees.Get(req.WorktreeID)
		}
		if wt == nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "worktree not found"})
			return
		}
		req.WorkspacePath = wt.Path
	}
	dir, err := collabWorkspace(req.WorkspacePath)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	mode := "uncommitted"
	args := []string{"review"}
	req.Commit = strings.TrimSpace(req.Commit)
	req.BaseBranch = strings.TrimSpace(req.BaseBranch)
	switch {
	case req.Commit != "":
		mode = "commit"
		args = append(args, "--commit", req.Commit)
	case req.BaseBranch != "":
		mode = "base"
		args = append(args, "--base", req.BaseBranch)
	default:
		args = append(args, "--uncommitted")
	}
	if req.Prompt != "" {
		if strings.HasPrefix(req.Prompt, "-") {
			args = append(args, "--")
		}
		args = append(args, req.Prompt)
	}
	ctx := c.Request.Context()
	review, err := runAstraReview(ctx, dir, args...)
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"error": err.Error()})
		return
	}
	entry, err := svc.API().CreateWorkItemEntry(ctx, c.Param("id"), map[string]any{
		"kind":         domain.WorkItemEntryKindAudit,
		"bodyMarkdown": review,
		"metaJson":     fmt.Sprintf(`{"source":"astra_review","mode":%q,"commit":%q}`, mode, req.Commit),
	})
	if err != nil {
		writeProxyError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true, "reviewMarkdown": review, "entry": entry, "mode": mode})
}

func (svc *Service) astraQueue(c *gin.Context) {
	var req struct {
		ThreadID      string `json:"threadId"`
		Message       string `json:"message"`
		WorkspacePath string `json:"workspacePath"`
		Resume        *bool  `json:"resume"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	req.ThreadID = strings.TrimSpace(req.ThreadID)
	if req.ThreadID == "" || strings.TrimSpace(req.Message) == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "threadId and message are required"})
		return
	}
	args := []string{"queue", "--thread", req.ThreadID, "--message", req.Message}
	if req.Resume == nil || *req.Resume {
		args = append(args, "--resume")
	}
	if req.WorkspacePath != "" {
		args = append(args, "-C", req.WorkspacePath)
	}
	ctx := c.Request.Context()
	output, err := runAstra(ctx, 30*time.Second, "", args...)
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"error": err.Error()})
		return
	}
	entry, err := svc.API().CreateWorkItemEntry(ctx, c.Param("id"), map[string]any{
		"kind":         domain.WorkItemEntryKindComment,
		"bodyMarkdown": req.Message,
		"metaJson":     fmt.Sprintf(`{"source":"astra_queue","threadId":%q}`, req.ThreadID),
	})
	result := gin.H{"ok": err == nil, "threadId": req.ThreadID, "queued": true, "output": output}
	if err != nil {
		result["error"] = "message already queued, failed to record topic entry: " + err.Error()
		c.JSON(http.StatusBadGateway, result)
		return
	}
	result["entry"] = entry
	c.JSON(http.StatusOK, result)
}
