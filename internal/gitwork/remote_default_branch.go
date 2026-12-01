package gitwork

import (
	"context"
	"os/exec"
	"strings"
	"time"
)

// DetectRemoteDefaultBranch probes a Git remote's HEAD symref (via a short
// non-interactive `git ls-remote --symref`) and returns the real default branch
// name (e.g. "master" or "main"), or "" if unreachable or auth-gated.
func DetectRemoteDefaultBranch(ctx context.Context, cloneURL string) string {
	cloneURL = strings.TrimSpace(cloneURL)
	if cloneURL == "" {
		return ""
	}
	probeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(probeCtx, "git", "ls-remote", "--symref", cloneURL, "HEAD")
	cmd.Env = append(cmd.Environ(), "GIT_TERMINAL_PROMPT=0")
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "ref: refs/heads/") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) >= 2 && strings.HasPrefix(fields[1], "refs/heads/") {
			branch := strings.TrimPrefix(fields[1], "refs/heads/")
			if branch != "" {
				return branch
			}
		}
	}
	return ""
}
