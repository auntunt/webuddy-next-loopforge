package gitwork

import (
	"bytes"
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
	if cloneURL == "" || strings.HasPrefix(cloneURL, "-") {
		return ""
	}
	probeCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()

	cmd := exec.Command("git", "ls-remote", "--symref", "--", cloneURL, "HEAD")
	setProbeProcessGroup(cmd)
	cmd.Env = append(cmd.Environ(),
		"GIT_TERMINAL_PROMPT=0",
		"GIT_SSH_COMMAND=ssh -o BatchMode=yes -o ConnectTimeout=3 -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null",
	)
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	if err := cmd.Start(); err != nil {
		return ""
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()

	select {
	case err := <-done:
		if err != nil {
			return ""
		}
	case <-probeCtx.Done():
		killProbeProcessGroup(cmd)
		<-done
		return ""
	}

	for _, line := range strings.Split(stdout.String(), "\n") {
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
