package companion

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"strings"
)

// WorkspaceBindingResolver resolves device-local repository and project bindings.
// Its zero value is ready to use. Callers own the config and synchronize writes.
type WorkspaceBindingResolver struct{}

var workspaceBindings WorkspaceBindingResolver

const projectKeyPrefix = "project:"

// NormalizeProjectRepoKey returns the legacy bare ID and canonical binding key.
// An empty ID has neither a bare nor a canonical key.
func NormalizeProjectRepoKey(projectID string) (bareID, prefixedKey string) {
	bareID = strings.TrimSpace(projectID)
	for strings.HasPrefix(bareID, projectKeyPrefix) {
		bareID = strings.TrimSpace(strings.TrimPrefix(bareID, projectKeyPrefix))
	}
	if bareID == "" {
		return "", ""
	}
	return bareID, projectKeyPrefix + bareID
}

// ProjectBindingKeyMatches reports whether mapKey names either form of projectID.
func ProjectBindingKeyMatches(mapKey, projectID string) bool {
	bare, prefixed := NormalizeProjectRepoKey(projectID)
	key := strings.TrimSpace(mapKey)
	return bare != "" && (key == bare || key == prefixed)
}

// LookupExplicitRepoPath looks up only the given key, without project fallback.
func (WorkspaceBindingResolver) LookupExplicitRepoPath(cfg Config, repoID string) string {
	key := strings.TrimSpace(repoID)
	if key == "" {
		return ""
	}
	return strings.TrimSpace(cfg.RepoPaths[key])
}

// LookupProjectRepoPath prefers the canonical project key over the legacy bare ID.
// It returns the configured path without checking the filesystem.
func (r WorkspaceBindingResolver) LookupProjectRepoPath(cfg Config, projectID string) string {
	bare, prefixed := NormalizeProjectRepoKey(projectID)
	if p := r.LookupExplicitRepoPath(cfg, prefixed); p != "" {
		return p
	}
	return r.LookupExplicitRepoPath(cfg, bare)
}

// SetExplicitRepoPath stores a non-empty path under an exact key and reports a change.
func (WorkspaceBindingResolver) SetExplicitRepoPath(cfg *Config, key, path string) bool {
	key, path = strings.TrimSpace(key), strings.TrimSpace(path)
	if cfg == nil || key == "" || path == "" || cfg.RepoPaths[key] == path {
		return false
	}
	if cfg.RepoPaths == nil {
		cfg.RepoPaths = make(map[string]string)
	}
	cfg.RepoPaths[key] = path
	return true
}

// SetProjectRepoPath writes only the canonical key, leaving legacy bindings intact.
func (r WorkspaceBindingResolver) SetProjectRepoPath(cfg *Config, projectID, path string) bool {
	_, key := NormalizeProjectRepoKey(projectID)
	return r.SetExplicitRepoPath(cfg, key, path)
}

// RepoPathsSnapshot returns an independent copy for inspecting all local bindings.
func RepoPathsSnapshot(cfg Config) map[string]string { return maps.Clone(cfg.RepoPaths) }

// HasRepoPaths reports whether any bindings have been configured.
func HasRepoPaths(cfg Config) bool { return len(cfg.RepoPaths) > 0 }

func existingRepoDirectory(path string) string {
	if abs := expandHome(path); abs != "" {
		if st, err := os.Stat(abs); err == nil && st.IsDir() {
			return abs
		}
	}
	return ""
}

// ResolveRepoPath tries an explicit directory, repository ID, clone URL (with
// then without the .git suffix), and finally the short repository name.
func (r WorkspaceBindingResolver) ResolveRepoPath(cfg Config, explicitPath, repoID, repoName, cloneURL string) string {
	if dir := existingRepoDirectory(explicitPath); dir != "" {
		return dir
	}
	cloneURL = strings.TrimSpace(cloneURL)
	for _, key := range []string{repoID, cloneURL, strings.TrimSuffix(cloneURL, ".git"), repoName} {
		if dir := existingRepoDirectory(r.LookupExplicitRepoPath(cfg, key)); dir != "" {
			return dir
		}
	}
	return ""
}

func (r WorkspaceBindingResolver) resolveProjectDirectory(cfg Config, projectID string) string {
	return existingRepoDirectory(r.LookupProjectRepoPath(cfg, projectID))
}

// InferAuthorizedProjectFromRepoPaths matches a canonical target against local
// mappings. Only a single distinct authorized project can be inferred.
func (WorkspaceBindingResolver) InferAuthorizedProjectFromRepoPaths(ctx context.Context, cfg Config, target string, authorizedProjects map[string]bool, repoIDToProject map[string]string) string {
	target = canonicalPath(expandHome(target))
	if target == "" {
		return ""
	}
	var match string
	for key, mapped := range cfg.RepoPaths {
		key = strings.TrimSpace(key)
		pid, _ := NormalizeProjectRepoKey(key)
		if pid == "" {
			continue
		}
		repoProject := repoIDToProject[key]
		if !authorizedProjects[pid] && (repoProject == "" || !authorizedProjects[repoProject]) {
			continue
		}
		dir := expandHome(mapped)
		if dir == "" {
			continue
		}
		if canonicalPath(dir) != target {
			top, err := gitOutput(ctx, dir, "rev-parse", "--show-toplevel")
			if err != nil || canonicalPath(top) != target {
				continue
			}
		}
		// A legacy bare key can also be a repository ID. Count both
		// interpretations instead of guessing if they disagree.
		for _, id := range []string{pid, repoProject} {
			if id == "" || !authorizedProjects[id] {
				continue
			}
			if match != "" && match != id {
				return ""
			}
			match = id
		}
	}
	return match
}

// ResolveProjectLocalRepoForEject is the fallback after direct repository resolution.
// Both project keys and all eligible team worktrees must agree on Git identity.
// Multi-repository callers disable project mapping and require an exact repository ID.
func (r WorkspaceBindingResolver) ResolveProjectLocalRepoForEject(ctx context.Context, wtMgr *WorktreeManager, cfg Config, projectID, repoID string, allowProjectMapping, requireExactRepoID bool) (string, error) {
	projectID, prefixed := NormalizeProjectRepoKey(projectID)
	repoID = strings.TrimSpace(repoID)
	if projectID == "" {
		return "", errors.New("缺少项目标识，无法解析项目本地仓库")
	}
	// A configured repository path that failed direct resolution must never
	// silently fall through to a project or team worktree.
	if raw := r.LookupExplicitRepoPath(cfg, repoID); raw != "" {
		return "", fmt.Errorf("仓库 %s 配置的本地仓库映射不存在或不是有效目录: %s", repoID, expandHome(raw))
	}

	var mappedRoot, mappedCommon string
	if allowProjectMapping {
		for _, key := range []string{prefixed, projectID} {
			raw := r.LookupExplicitRepoPath(cfg, key)
			if raw == "" {
				continue
			}
			abs := expandHome(raw)
			st, err := os.Stat(abs)
			if err != nil || !st.IsDir() {
				return "", fmt.Errorf("项目 %s 配置的本地仓库映射不存在或不是目录: %s", projectID, abs)
			}
			top, err := gitOutput(ctx, abs, "rev-parse", "--show-toplevel")
			if err != nil || strings.TrimSpace(top) == "" {
				return "", fmt.Errorf("项目 %s 配置的本地仓库映射不是有效的 Git 仓库: %s", projectID, abs)
			}
			root := canonicalPath(top)
			common, err := canonicalGitCommonDir(ctx, root)
			if err != nil || common == "" {
				return "", fmt.Errorf("项目 %s 配置的本地仓库 Git 元数据不可验证: %s", projectID, root)
			}
			if mappedCommon != "" && common != mappedCommon {
				return "", fmt.Errorf("项目仓库映射冲突：%s (%s) 与 %s (%s) 指向不同 Git 仓库，已中止", prefixed, mappedRoot, projectID, root)
			}
			if mappedCommon == "" {
				mappedRoot, mappedCommon = root, common
			}
		}
	}

	hasLocalOnly := false
	boundRoots := map[string]string{} // canonicalGitCommonDir -> canonical repo root
	if wtMgr != nil {
		for _, wt := range wtMgr.List(ctx, nil) {
			if !wt.Exists {
				continue
			}
			if wt.LocalOnly {
				hasLocalOnly = true
				continue
			}
			if strings.TrimSpace(wt.ProjectID) != projectID {
				continue
			}
			wtRepoID := strings.TrimSpace(wt.RepoID)
			if requireExactRepoID {
				if repoID == "" || wtRepoID != repoID {
					continue
				}
			} else if repoID != "" && wtRepoID != "" && wtRepoID != repoID {
				continue
			}
			wtCommon, err := canonicalGitCommonDir(ctx, wt.Path)
			if err != nil || wtCommon == "" {
				return "", fmt.Errorf("项目 %s 的已绑定团队工作区 %s 无法验证 Git 仓库身份，已中止", projectID, wt.Path)
			}
			candidateRoot := expandHome(strings.TrimSpace(wt.RepoPath))
			if candidateRoot != "" {
				top, topErr := gitOutput(ctx, candidateRoot, "rev-parse", "--show-toplevel")
				repoCommon, comErr := canonicalGitCommonDir(ctx, candidateRoot)
				if topErr != nil || comErr != nil || repoCommon != wtCommon {
					return "", fmt.Errorf("项目 %s 的已绑定团队工作区 %s 与其登记仓库 %s 身份不一致，已中止", projectID, wt.Path, candidateRoot)
				}
				candidateRoot = canonicalPath(strings.TrimSpace(top))
			} else {
				top, topErr := gitOutput(ctx, wt.Path, "rev-parse", "--show-toplevel")
				if topErr != nil || strings.TrimSpace(top) == "" {
					return "", fmt.Errorf("项目 %s 的已绑定团队工作区 %s 不是有效的 Git 仓库，已中止", projectID, wt.Path)
				}
				candidateRoot = canonicalPath(strings.TrimSpace(top))
			}
			if _, exists := boundRoots[wtCommon]; !exists {
				boundRoots[wtCommon] = candidateRoot
			}
		}
	}

	if len(boundRoots) > 1 {
		return "", fmt.Errorf("项目 %s 在本机绑定了 %d 个不同 Git 仓库的工作区，存在多候选歧义，已中止；请先清理冲突工作区或显式传入 repoPath", projectID, len(boundRoots))
	}
	var boundCommon, boundRoot string
	for c, r := range boundRoots {
		boundCommon, boundRoot = c, r
	}
	if mappedCommon != "" && boundCommon != "" && boundCommon != mappedCommon {
		return "", fmt.Errorf("项目 %s 的本地仓库映射 (%s) 与已绑定团队工作区所属仓库 (%s) 不一致，已中止以避免写错仓库", projectID, mappedRoot, boundRoot)
	}
	if mappedCommon != "" {
		return mappedRoot, nil
	}
	if boundRoot != "" {
		return boundRoot, nil
	}
	msg := fmt.Sprintf("未找到项目 %s 对应的本机仓库映射或已绑定团队工作区，请先配置项目本地路径映射或新建关联该项目的团队工作区", projectID)
	if hasLocalOnly {
		msg += "（检测到本机存在纯本地工作区，团队项目不会自动复用纯本地工作区）"
	}
	return "", errors.New(msg)
}

// ResolveCandidateRepoPaths returns distinct expanded paths in priority order:
// explicit path, team worktrees by topic, repository and project, then local bindings.
func (r WorkspaceBindingResolver) ResolveCandidateRepoPaths(ctx context.Context, wtMgr *WorktreeManager, cfg Config, explicit, topicID, repoID, projectID string) []string {
	projectID, _ = NormalizeProjectRepoKey(projectID)
	seen := map[string]bool{}
	var paths []string
	add := func(p string) {
		p = strings.TrimSpace(p)
		if p == "" {
			return
		}
		abs := expandHome(p)
		if seen[abs] {
			return
		}
		seen[abs] = true
		paths = append(paths, abs)
	}
	add(explicit)
	if wtMgr != nil {
		list := wtMgr.List(ctx, nil)
		for _, wt := range list {
			if wt.Exists && !wt.LocalOnly && topicID != "" && wt.TicketID == topicID {
				add(wt.Path)
			}
		}
		if repoID != "" {
			for _, wt := range list {
				if wt.Exists && !wt.LocalOnly && wt.RepoID == repoID {
					add(wt.Path)
				}
			}
		}
		if projectID != "" {
			for _, wt := range list {
				if wt.Exists && !wt.LocalOnly && wt.ProjectID == projectID {
					add(wt.Path)
				}
			}
		}
	}
	add(r.ResolveRepoPath(cfg, "", repoID, projectID, ""))
	add(r.resolveProjectDirectory(cfg, projectID))
	return paths
}

// ManagedGitExcludePatterns returns a fresh list of companion artifacts.
// Keep project configuration such as .webuddy/ade.yaml visible to Git.
func ManagedGitExcludePatterns() []string {
	return []string{
		".webuddy/context*", ".webuddy/loop-prompt.md", ".webuddy/notes.md",
		".webuddy/*.json", ".webuddy-handoff.md", ".webuddy-tmh-mcp.json",
	}
}

// ManagedGitExcludePatternsWith adds files owned by a particular workflow.
func ManagedGitExcludePatternsWith(extra ...string) []string {
	return append(ManagedGitExcludePatterns(), extra...)
}

// legacyManagedGitExcludePatterns covers all private companion-generated files
// that could already exist in worktrees created under an older blanket .webuddy
// exclusion, while keeping .webuddy/ade.yaml visible to Git.
func legacyManagedGitExcludePatterns() []string {
	return ManagedGitExcludePatternsWith(
		".webuddy/baseline.sha256",
		".webuddy/checkpoint-handoff.md",
		".webuddy/session-handoff/",
		".webuddy/drop-active.md",
		".webuddy/collab-drop.md",
		".webuddy/task.md",
		".webuddy/work-items/",
	)
}
