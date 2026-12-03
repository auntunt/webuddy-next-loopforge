package gitwork

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

// ProbeRemoteRefs runs a short non-interactive `git ls-remote --symref` against
// cloneURL inside an isolated process group so an unresponsive SSH or HTTP host
// can never hang the caller past the 4-second deadline.
func ProbeRemoteRefs(ctx context.Context, cloneURL string, baseEnv []string, refs ...string) (string, error) {
	cloneURL = strings.TrimSpace(cloneURL)
	if cloneURL == "" || strings.HasPrefix(cloneURL, "-") {
		return "", fmt.Errorf("invalid clone URL")
	}
	probeCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()

	args := append([]string{"ls-remote", "--symref", "--", cloneURL}, refs...)
	cmd := exec.Command("git", args...)
	setProbeProcessGroup(cmd)
	env := baseEnv
	if len(env) == 0 {
		env = cmd.Environ()
	} else {
		env = append([]string(nil), env...)
	}
	env = append(env,
		"GIT_TERMINAL_PROMPT=0",
		"GIT_SSH_COMMAND=ssh -o BatchMode=yes -o ConnectTimeout=3 -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null",
	)
	cmd.Env = env

	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	if err := cmd.Start(); err != nil {
		return "", err
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()

	select {
	case err := <-done:
		if err != nil {
			return "", err
		}
		return stdout.String(), nil
	case <-probeCtx.Done():
		killProbeProcessGroup(cmd)
		<-done
		return "", probeCtx.Err()
	}
}

// DetectRemoteDefaultBranch probes a Git remote's HEAD symref (via a short
// non-interactive `git ls-remote --symref`) and returns the real default branch
// name (e.g. "master" or "main"), or "" if unreachable or auth-gated.
func DetectRemoteDefaultBranch(ctx context.Context, cloneURL string) string {
	out, err := ProbeRemoteRefs(ctx, cloneURL, nil, "HEAD")
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(out, "\n") {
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
