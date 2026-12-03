package httpapi

import (
	"agentflow/internal/domain"
	"agentflow/internal/repo"
	"context"
	"net/url"
	"os/exec"
	"strings"
	"time"
)

// silentHealAllProjectsOnBoot runs once on server startup to silently repair
// retired/broken project default SOP bindings (e.g. legacy generic-backend-delivery)
// so users never see disabled "已失效" dropdowns or silently fall back to Code Review SOP.
func (d *deps) silentHealAllProjectsOnBoot() int {
	if d == nil || d.repo == nil {
		return 0
	}
	healed := 0
	for _, p := range d.repo.Projects() {
		if _, changed := d.silentHealProjectDefaultWorkflow(p); changed {
			healed++
		}
	}
	return healed
}

// silentHealProjectDefaultWorkflow ensures p.DefaultWorkflowID points to an active
// workflow (migrating retired IDs like generic-backend-delivery to pstack-verifiable-delivery).
func (d *deps) silentHealProjectDefaultWorkflow(p domain.Project) (domain.Project, bool) {
	if d == nil || d.repo == nil || strings.TrimSpace(p.ID) == "" {
		return p, false
	}
	cur := strings.TrimSpace(p.WorkflowID)
	if cur != "" {
		if _, exists := d.repo.Workflow(cur); exists {
			return p, false
		}
	}
	// Migrate retired/missing default workflow silently to standard delivery SOP.
	fallback := repo.PstackVerifiableDeliveryWorkflowID
	if _, ok := d.repo.Workflow(fallback); !ok {
		return p, false
	}
	p.WorkflowID = fallback
	_ = d.repo.PutProject(p)
	return p, true
}

// normalizeSSHToHTTPSIfCredentialAvailable converts git@host:owner/repo.git into
// https://host/owner/repo.git when the user already configured an HTTPS token for host,
// avoiding SSH DNS/key failures inside sandboxes.
func (d *deps) normalizeSSHToHTTPSIfCredentialAvailable(ctx context.Context, cloneURL string, candidateUIDs ...int64) (string, bool) {
	raw := strings.TrimSpace(cloneURL)
	if !strings.HasPrefix(raw, "git@") {
		return raw, false
	}
	rest := strings.TrimPrefix(raw, "git@")
	colon := strings.IndexByte(rest, ':')
	if colon <= 0 {
		return raw, false
	}
	host := strings.TrimSpace(rest[:colon])
	repoPath := strings.TrimPrefix(strings.TrimSpace(rest[colon+1:]), "/")
	if host == "" || repoPath == "" {
		return raw, false
	}
	_, tok := d.resolveGitCredForHost(ctx, host, candidateUIDs...)
	if strings.TrimSpace(tok) == "" {
		return raw, false
	}
	return "https://" + host + "/" + repoPath, true
}

// silentHealRepositoryBeforeDispatch runs a fast (<=4s) preflight probe against
// r.CloneURL to silently fix common git mismatches before burning LLM tokens:
//  1. Converts SSH URL to HTTPS when an HTTPS token is configured for that host.
//  2. Auto-detects the remote's actual default branch via `git ls-remote --symref`
//     when r.DefaultBranch is empty or does not exist on the remote.
func (d *deps) silentHealRepositoryBeforeDispatch(ctx context.Context, r domain.Repository, actorUID int64) (domain.Repository, []string) {
	if d == nil || d.repo == nil {
		return r, nil
	}
	var actions []string
	changed := false
	candidateUIDs := d.repoCandidateUIDs(r, actorUID)

	if converted, ok := d.normalizeSSHToHTTPSIfCredentialAvailable(ctx, r.CloneURL, candidateUIDs...); ok && converted != r.CloneURL {
		r.CloneURL = converted
		changed = true
		actions = append(actions, "已自动将 SSH 仓库地址对齐为 HTTPS 令牌通道")
	}

	cloneURL := strings.TrimSpace(r.CloneURL)
	if cloneURL == "" {
		return r, actions
	}
	u, err := url.Parse(cloneURL)
	if err != nil {
		return r, actions
	}
	host := strings.ToLower(strings.TrimSpace(u.Hostname()))
	if host == "" || host == "127.0.0.1" || host == "localhost" || host == "::1" {
		return r, actions
	}

	probeCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	user, tok := d.resolveGitCredForHost(probeCtx, u.Host, candidateUIDs...)
	env := gitAuthEnvForURL(cloneURL, user, tok)

	cmd := exec.CommandContext(probeCtx, "git", "ls-remote", "--symref", cloneURL, "HEAD", "refs/heads/*")
	cmd.Env = env
	out, err := cmd.Output()
	if err != nil {
		if changed {
			_ = d.repo.PutRepository(r)
		}
		return r, actions
	}

	remoteDefault, branches := parseLsRemoteBranches(string(out))
	curDefault := strings.TrimSpace(r.DefaultBranch)
	if remoteDefault != "" && (curDefault == "" || (len(branches) > 0 && !branches[curDefault])) {
		oldDefault := curDefault
		r.DefaultBranch = remoteDefault
		if strings.TrimSpace(r.IntegrateBranch) == oldDefault && oldDefault != "" {
			r.IntegrateBranch = remoteDefault
		}
		changed = true
		actions = append(actions, "已自动将仓库默认分支对齐为远端真实分支 "+remoteDefault)
	}

	if changed {
		_ = d.repo.PutRepository(r)
	}
	return r, actions
}

func parseLsRemoteBranches(output string) (defaultBranch string, branches map[string]bool) {
	branches = map[string]bool{}
	for _, line := range strings.Split(output, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "ref: refs/heads/") {
			fields := strings.Fields(line)
			if len(fields) >= 2 && strings.HasPrefix(fields[1], "refs/heads/") {
				defaultBranch = strings.TrimPrefix(fields[1], "refs/heads/")
			}
			continue
		}
		fields := strings.Fields(line)
		if len(fields) >= 2 && strings.HasPrefix(fields[1], "refs/heads/") {
			branches[strings.TrimPrefix(fields[1], "refs/heads/")] = true
		}
	}
	return defaultBranch, branches
}
