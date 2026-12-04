package httpapi

import (
	"agentflow/internal/domain"
	"agentflow/internal/gitwork"
	"agentflow/internal/repo"
	"context"
	"net/url"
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

// normalizeSSHToHTTPSIfCredentialAvailable converts git@host:owner/repo.git or
// ssh://[user@]host[:22]/owner/repo.git into https://host/owner/repo.git when the
// user already configured an HTTPS token for host, avoiding SSH DNS/key failures
// inside sandboxes.
func (d *deps) normalizeSSHToHTTPSIfCredentialAvailable(ctx context.Context, cloneURL string, candidateUIDs ...int64) (string, bool) {
	raw := strings.TrimSpace(cloneURL)
	var host, repoPath string
	switch {
	case strings.HasPrefix(raw, "git@"):
		rest := strings.TrimPrefix(raw, "git@")
		colon := strings.IndexByte(rest, ':')
		if colon <= 0 {
			return raw, false
		}
		host = strings.TrimSpace(rest[:colon])
		repoPath = strings.TrimPrefix(strings.TrimSpace(rest[colon+1:]), "/")
	case strings.HasPrefix(strings.ToLower(raw), "ssh://"):
		u, err := url.Parse(raw)
		if err != nil || strings.TrimSpace(u.Hostname()) == "" {
			return raw, false
		}
		host = strings.TrimSpace(u.Hostname())
		repoPath = strings.TrimPrefix(strings.TrimSpace(u.Path), "/")
	default:
		return raw, false
	}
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
//  1. Uses HTTPS transport for this dispatch when the actor has an HTTPS token
//     configured for that host, WITHOUT permanently overwriting the shared
//     team repository CloneURL in the database (so SSH-only teammates are unaffected).
//  2. Auto-detects the remote's actual default branch via bounded process-group
//     `git ls-remote --symref` when r.DefaultBranch is empty or missing remotely.
func (d *deps) silentHealRepositoryBeforeDispatch(ctx context.Context, r domain.Repository, actorUID int64) (domain.Repository, []string) {
	if d == nil || d.repo == nil {
		return r, nil
	}
	var actions []string
	origCloneURL := r.CloneURL
	candidateUIDs := d.repoCandidateUIDs(r, actorUID)

	effectiveCloneURL := strings.TrimSpace(r.CloneURL)
	if converted, ok := d.normalizeSSHToHTTPSIfCredentialAvailable(ctx, effectiveCloneURL, candidateUIDs...); ok && converted != effectiveCloneURL {
		effectiveCloneURL = converted
		r.CloneURL = converted
		actions = append(actions, "本次派单已自动使用 HTTPS 令牌通道（保留团队原 SSH 仓库配置）")
	}

	if effectiveCloneURL == "" || strings.HasPrefix(effectiveCloneURL, "-") {
		return r, actions
	}
	if strings.HasPrefix(effectiveCloneURL, "git@") {
		hostPart, _, ok := strings.Cut(strings.TrimPrefix(effectiveCloneURL, "git@"), ":")
		if !ok || isSyntheticOrLocalLoopbackHost("https://"+strings.TrimSpace(hostPart)+"/x") {
			return r, actions
		}
	} else if isSyntheticOrLocalLoopbackHost(effectiveCloneURL) {
		return r, actions
	}

	probeCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	var env []string
	if u, err := url.Parse(effectiveCloneURL); err == nil && (u.Scheme == "https" || u.Scheme == "http") && u.Host != "" {
		user, tok := d.resolveGitCredForHost(probeCtx, u.Host, candidateUIDs...)
		env = gitAuthEnvForURL(effectiveCloneURL, user, tok)
	}

	out, err := gitwork.ProbeRemoteRefs(probeCtx, effectiveCloneURL, env, "HEAD", "refs/heads/*")
	if err != nil {
		return r, actions
	}

	remoteDefault, branches := parseLsRemoteBranches(out)
	curDefault := strings.TrimSpace(r.DefaultBranch)
	if remoteDefault == "" && len(branches) == 0 && curDefault == "" {
		r.DefaultBranch = "main"
		toSave := r
		toSave.CloneURL = origCloneURL
		_ = d.repo.PutRepository(toSave)
		actions = append(actions, "检测到空仓库（尚无分支），已自动设置默认分支为 main")
	} else if remoteDefault != "" && (curDefault == "" || (len(branches) > 0 && !branches[curDefault])) {
		oldDefault := curDefault
		r.DefaultBranch = remoteDefault
		if strings.TrimSpace(r.IntegrateBranch) == oldDefault && oldDefault != "" {
			r.IntegrateBranch = remoteDefault
		}
		// Persist only the repaired branch names, preserving the shared CloneURL.
		toSave := r
		toSave.CloneURL = origCloneURL
		_ = d.repo.PutRepository(toSave)
		actions = append(actions, "已自动将仓库默认分支对齐为远端真实分支 "+remoteDefault)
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
