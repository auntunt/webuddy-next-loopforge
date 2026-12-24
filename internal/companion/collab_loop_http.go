package companion

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"agentflow/internal/domain"
	"github.com/gin-gonic/gin"
)

var (
	errLoopCancelled      = errors.New("loop_cancelled: Loop 已取消，请重新开始处理")
	errCatalogUnavailable = errors.New("暂时无法核对目标仓库，仓库列表暂不可用，等待恢复后自动重试")
)

type loopRequest struct {
	RequestID              string                 `json:"requestId"`
	WorkspacePath          string                 `json:"workspacePath"`
	WorktreeID             string                 `json:"worktreeId"`
	Tool                   string                 `json:"tool"`
	ThreadID               string                 `json:"threadId"`
	GoalPrompt             string                 `json:"goalPrompt"`
	BasePromptMarkdown     string                 `json:"basePromptMarkdown,omitempty"`
	PromptMarkdown         string                 `json:"promptMarkdown"`
	RulesMarkdown          string                 `json:"rulesMarkdown,omitempty"`
	HasRules               bool                   `json:"hasRules,omitempty"`
	VerifyCmd              string                 `json:"verifyCmd"`
	ExpectedFiles          []string               `json:"expectedFiles,omitempty"`
	OnlyExts               []string               `json:"onlyExts,omitempty"`
	ForbiddenFiles         []string               `json:"forbiddenFiles,omitempty"`
	ForbiddenExts          []string               `json:"forbiddenExts,omitempty"`
	HasExpectedFiles       bool                   `json:"hasExpectedFiles,omitempty"`
	RequireHumanAcceptance bool                   `json:"requireHumanAcceptance"`
	MaxAttempts            int                    `json:"maxAttempts"`
	MaxDurationSec         int                    `json:"maxDurationSec"`
	CommandID              string                 `json:"commandId,omitempty"`
	Round                  int                    `json:"round,omitempty"`
	ContextVersion         int                    `json:"contextVersion,omitempty"`
	DecisionRevision       int                    `json:"decisionRevision,omitempty"`
	HasDecisionRevision    bool                   `json:"hasDecisionRevision,omitempty"`
	ExpectedUpdatedAt      string                 `json:"expectedUpdatedAt,omitempty"`
	ExpectedContextVersion int                    `json:"expectedContextVersion,omitempty"`
	LinkedIssueID          string                 `json:"linkedIssueId,omitempty"`
	TopicTitle             string                 `json:"topicTitle,omitempty"`
	ProjectID              string                 `json:"projectId,omitempty"`
	ProjectName            string                 `json:"projectName,omitempty"`
	RepositoryID           string                 `json:"repositoryId,omitempty"`
	BaseBranch             string                 `json:"baseBranch,omitempty"`
	HeadCommitSHA          string                 `json:"headCommitSha,omitempty"`
	RuleRefs               []domain.CollabRuleRef `json:"ruleRefs,omitempty"`
}

func extractTopicTitleFromPrompt(prompt string) string {
	for _, line := range strings.Split(prompt, "\n") {
		trimmed := strings.TrimSpace(line)
		if title, ok := strings.CutPrefix(trimmed, "# 协作议题："); ok {
			if t := strings.TrimSpace(title); t != "" {
				return t
			}
		}
	}
	return ""
}

func normalizeGitBranchName(raw string) string {
	b := strings.TrimSpace(raw)
	b = strings.TrimPrefix(b, "refs/heads/")
	return b
}

func localOriginConflictsWithOtherRepo(ctx context.Context, actualOriginRaw, targetRepoID, targetProjectID, expectedCommon string, targetRepo *RepoItem, repos []RepoItem, cfg Config) (bool, string) {
	gotPath := localGitOriginPath(actualOriginRaw)
	if gotPath == "" {
		return false, ""
	}
	gotCommon, _ := canonicalGitCommonDir(ctx, gotPath)
	if expectedCommon != "" && gotCommon != "" && gotCommon == expectedCommon {
		return false, ""
	}
	if targetRepo != nil && strings.TrimSpace(targetRepo.CloneURL) != "" {
		wantOrigin := normalizeCloneURLForIdentity(targetRepo.CloneURL)
		if isNetworkGitOrigin(wantOrigin) {
			upstream := actualRepoOrigin(ctx, gotPath)
			if isNetworkGitOrigin(upstream) && !sameGitOriginIdentity(wantOrigin, normalizeCloneURLForIdentity(upstream)) {
				return true, fmt.Sprintf("本地仓库来源 %s 指向其他远端仓库 %s", gotPath, redactCloneURL(upstream))
			}
		}
	}
	for _, other := range repos {
		if other.ID == "" || other.ID == targetRepoID {
			continue
		}
		if targetRepo != nil && strings.TrimSpace(targetRepo.CloneURL) != "" && strings.TrimSpace(other.CloneURL) != "" &&
			sameGitOriginIdentity(normalizeCloneURLForIdentity(targetRepo.CloneURL), normalizeCloneURLForIdentity(other.CloneURL)) {
			continue
		}
		otherPaths := []string{
			canonicalPath(other.LocalPath),
			canonicalPath(cfg.ResolveRepoPath("", other.ID, "", other.CloneURL)),
		}
		if other.ProjectID != "" && other.ProjectID != targetProjectID {
			otherPaths = append(otherPaths, canonicalPath(cfg.ResolveRepoPath("", "", other.ProjectID, "")))
		}
		for _, op := range otherPaths {
			if op == "" {
				continue
			}
			opCommon, _ := canonicalGitCommonDir(ctx, op)
			if expectedCommon != "" && opCommon != "" && opCommon == expectedCommon {
				continue
			}
			if gotPath == op || (gotCommon != "" && opCommon != "" && gotCommon == opCommon) {
				return true, fmt.Sprintf("本地仓库来源指向其他已登记仓库 %s（%s）", firstNonEmptyStr(other.Name, other.ID), op)
			}
		}
	}
	for key, val := range cfg.RepoPaths {
		k := strings.TrimSpace(key)
		if k == "" || k == targetRepoID || (targetProjectID != "" && k == targetProjectID) {
			continue
		}
		if targetRepo != nil && strings.TrimSpace(targetRepo.CloneURL) != "" &&
			sameGitOriginIdentity(normalizeCloneURLForIdentity(targetRepo.CloneURL), normalizeCloneURLForIdentity(k)) {
			continue
		}
		op := canonicalPath(val)
		if op == "" {
			continue
		}
		opCommon, _ := canonicalGitCommonDir(ctx, op)
		if expectedCommon != "" && opCommon != "" && opCommon == expectedCommon {
			continue
		}
		if gotPath == op || (gotCommon != "" && opCommon != "" && gotCommon == opCommon) {
			return true, fmt.Sprintf("本地仓库来源指向本机已登记的其他仓库映射 %s（%s）", k, op)
		}
	}
	return false, ""
}

func worktreeMatchesTargetRepo(ctx context.Context, wt WorktreeStatus, targetRepoID, targetProjectID string, targetRepo *RepoItem, expectedCommonDir string, repos []RepoItem, cfg Config) bool {
	if !wt.Exists || strings.TrimSpace(wt.Path) == "" {
		return false
	}
	wantRepoID := strings.TrimSpace(targetRepoID)
	wtRepoID := strings.TrimSpace(wt.RepoID)
	if wantRepoID != "" && wtRepoID != "" && wtRepoID != wantRepoID {
		return false
	}
	rawOrigin := firstNonEmptyStr(actualRepoOrigin(ctx, wt.Path), wt.CloneURL)
	if targetRepo != nil && strings.TrimSpace(targetRepo.CloneURL) != "" {
		wantOrigin := normalizeCloneURLForIdentity(targetRepo.CloneURL)
		gotOrigin := normalizeCloneURLForIdentity(rawOrigin)
		if isNetworkGitOrigin(wantOrigin) && isNetworkGitOrigin(gotOrigin) && !sameGitOriginIdentity(wantOrigin, gotOrigin) {
			return false
		}
	}
	if conflict, _ := localOriginConflictsWithOtherRepo(ctx, rawOrigin, wantRepoID, targetProjectID, expectedCommonDir, targetRepo, repos, cfg); conflict {
		return false
	}
	// Priority 1: explicit local RepoPaths mapping (authoritative on this machine even when
	// local clone origin is a local mirror/bare path differing from server metadata cloneUrl).
	if expectedCommonDir != "" {
		wtCommon := canonicalPath(wt.GitCommonDir)
		if wtCommon == "" {
			if c, err := canonicalGitCommonDir(ctx, wt.Path); err == nil {
				wtCommon = c
			}
		}
		if wtCommon != "" && wtCommon == expectedCommonDir {
			return true
		}
	}
	// Priority 2: explicit repository ID persisted on the worktree entry.
	if wantRepoID != "" && wtRepoID == wantRepoID {
		return true
	}
	// Priority 3: normalized remote clone URL identity (e.g. worktrees cloned from remote cloneUrl).
	wantOrigin := ""
	if targetRepo != nil {
		wantOrigin = normalizeCloneURLForIdentity(targetRepo.CloneURL)
	}
	wtOrigin := normalizeCloneURLForIdentity(wt.CloneURL)
	if wtOrigin == "" {
		wtOrigin = normalizeCloneURLForIdentity(actualRepoOrigin(ctx, wt.Path))
	}
	if wantOrigin != "" && wtOrigin != "" {
		return sameGitOriginIdentity(wantOrigin, wtOrigin)
	}
	return false
}

func headCommitMatchesPin(head, pin string) bool {
	h := strings.ToLower(strings.TrimSpace(head))
	p := strings.ToLower(strings.TrimSpace(pin))
	if h == "" || p == "" {
		return false
	}
	if h == p {
		return true
	}
	if len(p) >= 7 && strings.HasPrefix(h, p) {
		return true
	}
	if len(h) >= 7 && strings.HasPrefix(p, h) {
		return true
	}
	return false
}

func isVerifiedTakeoverWorktreeForTopic(wt WorktreeEntry, topicID, wantBranch string) bool {
	if !strings.HasPrefix(strings.TrimSpace(wt.Branch), "webuddy/takeover-") {
		return false
	}
	if strings.TrimSpace(topicID) == "" || strings.TrimSpace(wt.TicketID) != strings.TrimSpace(topicID) {
		return false
	}
	want := normalizeGitBranchName(wantBranch)
	if want == "" {
		return true
	}
	return normalizeGitBranchName(wt.BaseBranch) == want
}

func (l *CollabLoops) isVerifiedTakeoverLoopForBranch(s CollabLoopState, wantBranch string) bool {
	exp := normalizeGitBranchName(s.ExpectedBranch)
	if !strings.HasPrefix(exp, "webuddy/takeover-") || l == nil || l.svc == nil || l.svc.Worktrees == nil {
		return false
	}
	if strings.TrimSpace(s.TopicID) == "" {
		return false
	}
	key := strings.TrimSpace(s.WorktreeID)
	if key == "" {
		key = strings.TrimSpace(s.WorkspacePath)
	}
	if key == "" {
		return false
	}
	wt, ok := l.svc.Worktrees.Get(key)
	if !ok || wt == nil {
		return false
	}
	return isVerifiedTakeoverWorktreeForTopic(*wt, s.TopicID, wantBranch) && normalizeGitBranchName(wt.Branch) == exp
}

func worktreeMatchesExplicitBranch(wt WorktreeStatus, wantBranch string) bool {
	want := normalizeGitBranchName(wantBranch)
	if want == "" {
		return true
	}
	cur := normalizeGitBranchName(firstNonEmptyStr(wt.CurrentBranch, wt.Branch))
	return normalizeGitBranchName(wt.Branch) == want || cur == want
}

func worktreeMatchesExplicitSHA(ctx context.Context, wt WorktreeStatus, wantSHA string) (exact bool, ancestor bool) {
	want := strings.TrimSpace(wantSHA)
	if want == "" {
		return true, true
	}
	if head, err := gitOutput(ctx, wt.Path, "rev-parse", "HEAD"); err == nil && headCommitMatchesPin(head, want) {
		return true, true
	}
	if err := runGit(ctx, wt.Path, "merge-base", "--is-ancestor", want, "HEAD"); err == nil {
		return false, true
	}
	return false, false
}

// selectManagedWorktreeCandidate chooses a unique team worktree without falling back to LastUsedAt,
// and validates explicit BoundWorkspaceID, HeadCommitSHA, and BaseBranch even when only 1 worktree exists.
func selectManagedWorktreeCandidate(ctx context.Context, topic domain.CollabTopic, targetRepoID, explicitWorktreeID string, candidates []WorktreeStatus) (WorktreeStatus, error) {
	if len(candidates) == 0 {
		return WorktreeStatus{}, nil
	}
	repoLabel := firstNonEmptyStr(targetRepoID, topic.ProjectID, "目标仓库")
	wantWTID := firstNonEmptyStr(explicitWorktreeID, topic.BoundWorkspaceID)
	wantSHA := strings.TrimSpace(topic.HeadCommitSHA)
	wantBranch := strings.TrimSpace(topic.BaseBranch)

	if wantWTID != "" {
		for _, wt := range candidates {
			if wt.ID == wantWTID {
				if wantBranch != "" && !worktreeMatchesExplicitBranch(wt, wantBranch) && !isVerifiedTakeoverWorktreeForTopic(wt.WorktreeEntry, topic.ID, wantBranch) {
					return WorktreeStatus{}, fmt.Errorf("指定工作区 %s 当前分支为 %s，与任务要求分支 %s 不一致，请核对后重试", wantWTID, firstNonEmptyStr(wt.CurrentBranch, wt.Branch), wantBranch)
				}
				if wantSHA != "" && !isVerifiedTakeoverWorktreeForTopic(wt.WorktreeEntry, topic.ID, wantBranch) {
					if exact, anc := worktreeMatchesExplicitSHA(ctx, wt, wantSHA); !exact && !anc {
						return WorktreeStatus{}, fmt.Errorf("指定工作区 %s 未包含任务要求的提交 %s，请核对后重试", wantWTID, wantSHA)
					}
				}
				return wt, nil
			}
		}
		return WorktreeStatus{}, fmt.Errorf("仓库 %s 未找到任务指定的工作区 %s，已暂停以避免误入其他工作区", repoLabel, wantWTID)
	}

	// Prefer a verified takeover worktree explicitly reconstructed for this topic & target branch.
	if strings.TrimSpace(topic.ID) != "" {
		var takeoverMatches []WorktreeStatus
		for _, wt := range candidates {
			if isVerifiedTakeoverWorktreeForTopic(wt.WorktreeEntry, topic.ID, wantBranch) {
				takeoverMatches = append(takeoverMatches, wt)
			}
		}
		if len(takeoverMatches) > 0 {
			best := takeoverMatches[0]
			for _, wt := range takeoverMatches[1:] {
				if wt.LastUsedAt > best.LastUsedAt {
					best = wt
				}
			}
			return best, nil
		}
	}

	if wantBranch != "" {
		var exactBr []WorktreeStatus
		for _, wt := range candidates {
			if worktreeMatchesExplicitBranch(wt, wantBranch) {
				exactBr = append(exactBr, wt)
			}
		}
		if len(exactBr) > 0 {
			candidates = exactBr
		} else {
			return WorktreeStatus{}, fmt.Errorf("仓库 %s 未找到匹配指定分支 %s 的团队工作区，已暂停以避免误入其他分支", repoLabel, wantBranch)
		}
	}

	if wantSHA != "" {
		var exact []WorktreeStatus
		for _, wt := range candidates {
			if ex, _ := worktreeMatchesExplicitSHA(ctx, wt, wantSHA); ex {
				exact = append(exact, wt)
			}
		}
		if len(exact) > 0 {
			candidates = exact
		} else {
			var derived []WorktreeStatus
			for _, wt := range candidates {
				if _, anc := worktreeMatchesExplicitSHA(ctx, wt, wantSHA); anc {
					derived = append(derived, wt)
				}
			}
			if len(derived) > 0 {
				candidates = derived
			} else {
				return WorktreeStatus{}, fmt.Errorf("仓库 %s 未找到匹配指定提交 %s 的团队工作区，请切到对应分支或提交后重试", repoLabel, wantSHA)
			}
		}
	}

	if len(candidates) == 1 {
		return candidates[0], nil
	}
	return WorktreeStatus{}, fmt.Errorf("仓库 %s 存在 %d 个候选团队工作区，无法自动判断本次执行位置，请明确指定工作区、基线分支或提交后重试", repoLabel, len(candidates))
}

func hasExistingLocalOnlyWorktree(ctx context.Context, wm *WorktreeManager) bool {
	if wm == nil {
		return false
	}
	for _, wt := range wm.List(ctx, nil) {
		if wt.Exists && wt.LocalOnly {
			return true
		}
	}
	return false
}

func (svc *Service) resolveLoop(ctx context.Context, id string, r loopRequest) (CollabLoopState, error) {
	devID, _ := svc.DeviceIdentity()
	s := CollabLoopState{TopicID: id, RequestID: r.RequestID, DeviceID: devID, CommandID: r.CommandID, Round: r.Round, ContextVersion: r.ContextVersion, DecisionRevision: r.DecisionRevision, HasDecisionRevision: r.HasDecisionRevision, LinkedIssueID: r.LinkedIssueID, TopicTitle: strings.TrimSpace(r.TopicTitle), ProjectID: strings.TrimSpace(r.ProjectID), ProjectName: strings.TrimSpace(r.ProjectName), RepositoryID: strings.TrimSpace(r.RepositoryID), RuleRefs: r.RuleRefs, RulesMarkdown: r.RulesMarkdown, HasRules: r.HasRules, ExpectedFiles: slices.Clone(r.ExpectedFiles), OnlyExts: slices.Clone(r.OnlyExts), ForbiddenFiles: slices.Clone(r.ForbiddenFiles), ForbiddenExts: slices.Clone(r.ForbiddenExts), HasExpectedFiles: r.HasExpectedFiles, WorkspacePath: strings.TrimSpace(r.WorkspacePath), WorktreeID: r.WorktreeID, Tool: r.Tool, ThreadID: r.ThreadID, GoalPrompt: r.GoalPrompt, BaseGoalPrompt: r.BasePromptMarkdown, VerifyCmd: r.VerifyCmd, RequireHumanAcceptance: r.RequireHumanAcceptance, MaxAttempts: r.MaxAttempts, MaxDurationSec: r.MaxDurationSec}
	if s.GoalPrompt == "" {
		s.GoalPrompt = r.PromptMarkdown
	}
	if s.TopicTitle == "" {
		s.TopicTitle = extractTopicTitleFromPrompt(firstNonEmptyStr(s.BaseGoalPrompt, s.GoalPrompt))
	}
	if s.BaseGoalPrompt == "" && s.HasRules {
		s.BaseGoalPrompt = stripBakedRulesSection(s.GoalPrompt)
	}
	var targetRepo *RepoItem
	var repos []RepoItem
	cfg := svc.Config()
	expectedCommon := ""
	wantBranch := normalizeGitBranchName(r.BaseBranch)
	wantSHA := strings.TrimSpace(r.HeadCommitSHA)
	wantBoundWT := strings.TrimSpace(r.WorktreeID)
	boundWTNotFoundErr := func(repoLabel, wtID string) error {
		if svc.Worktrees != nil {
			if wt, ok := svc.Worktrees.Get(wtID); ok && wt.LocalOnly {
				return fmt.Errorf("任务指定的工作区 %s 为纯本地工作区，不接收团队派发，请改选已绑定项目的团队工作区后重试", wtID)
			}
		}
		return fmt.Errorf("仓库 %s 未找到任务指定的已登记团队工作区 %s（可能已取消登记或不属于当前仓库），已暂停以避免误入仓库根目录，请重新登记或修改绑定工作区后重试", firstNonEmptyStr(repoLabel, "目标仓库"), wtID)
	}
	if s.WorkspacePath == "" && r.WorktreeID != "" && !svc.canContactCollabServer() {
		if wt, ok := svc.Worktrees.Get(r.WorktreeID); ok {
			if wt.LocalOnly && (s.ProjectID != "" || r.RepositoryID != "") {
				return s, errors.New("纯本地工作区不接收团队派发，请选择已绑定项目的团队工作区")
			}
			if _, err := collabWorkspace(wt.Path); err == nil {
				s.WorkspacePath = wt.Path
				s.WorktreeID = wt.ID
				if s.ProjectID == "" {
					s.ProjectID = wt.ProjectID
				}
				if s.RepositoryID == "" {
					s.RepositoryID = wt.RepoID
				}
				if s.ProjectName == "" && strings.TrimSpace(wt.RepoPath) != "" {
					s.ProjectName = filepath.Base(wt.RepoPath)
				}
			}
		}
	}
	if s.WorkspacePath == "" {
		d, err := svc.API().GetCollabTopic(ctx, id)
		if err != nil {
			return s, err
		}
		if s.TopicTitle == "" {
			s.TopicTitle = strings.TrimSpace(d.Topic.Title)
		}
		if s.ProjectID == "" {
			s.ProjectID = strings.TrimSpace(d.Topic.ProjectID)
		}
		targetRepoID := firstNonEmptyStr(s.RepositoryID, d.Topic.RepositoryID)
		s.RepositoryID = targetRepoID
		wantBranch = normalizeGitBranchName(firstNonEmptyStr(wantBranch, d.Topic.BaseBranch))
		wantSHA = firstNonEmptyStr(wantSHA, d.Topic.HeadCommitSHA)
		wantBoundWT = firstNonEmptyStr(wantBoundWT, d.Topic.BoundWorkspaceID)
		effectiveTopic := d.Topic
		effectiveTopic.BaseBranch = wantBranch
		effectiveTopic.HeadCommitSHA = wantSHA
		effectiveTopic.BoundWorkspaceID = wantBoundWT
		s.WorktreeID = ""

		var projRepos []RepoItem
		reposKnown := false
		if list, rErr := svc.API().ListRepositories(ctx); rErr == nil {
			repos = list
			reposKnown = true
			for _, rp := range repos {
				if d.Topic.ProjectID == "" || rp.ProjectID == d.Topic.ProjectID {
					projRepos = append(projRepos, rp)
				}
			}
		}
		// Do not guess a fallback directory or project mapping when the repository catalog
		// is temporarily unavailable; defer and auto-retry once /api/repositories recovers.
		if !reposKnown && (targetRepoID != "" || d.Topic.ProjectID != "") {
			return s, fmt.Errorf("%w", errCatalogUnavailable)
		}

		// If topic omitted repositoryId on a multi-repo project, check the project's explicit defaultRepositoryId.
		if targetRepoID == "" && d.Topic.ProjectID != "" && len(projRepos) > 1 {
			if projs, pErr := svc.API().ListProjects(ctx); pErr == nil {
				for _, p := range projs {
					if p.ID == d.Topic.ProjectID && strings.TrimSpace(p.DefaultRepositoryID) != "" {
						targetRepoID = strings.TrimSpace(p.DefaultRepositoryID)
						s.RepositoryID = targetRepoID
						break
					}
				}
			}
			if targetRepoID == "" {
				return s, fmt.Errorf("项目 %s 包含多个仓库，当前议题未指定目标仓库，请明确选择 repositoryId 后再执行", d.Topic.ProjectID)
			}
		}
		if targetRepoID == "" && len(projRepos) == 1 {
			targetRepo = &projRepos[0]
			targetRepoID = targetRepo.ID
			s.RepositoryID = targetRepoID
		} else if targetRepoID != "" && reposKnown {
			for i := range repos {
				rp := &repos[i]
				if rp.ID == targetRepoID && (d.Topic.ProjectID == "" || rp.ProjectID == "" || rp.ProjectID == d.Topic.ProjectID) {
					targetRepo = rp
					break
				}
			}
		}

		strictRepoTarget := targetRepoID != "" && (len(projRepos) > 1 || targetRepo != nil || (reposKnown && len(repos) > 0))
		if strictRepoTarget {
			targetCloneURL := ""
			if targetRepo != nil {
				targetCloneURL = targetRepo.CloneURL
			}
			// Never accept remote server targetRepo.LocalPath ahead of this device's local RepoPaths config.
			expectedLocal := cfg.ResolveRepoPath("", targetRepoID, "", targetCloneURL)
			if expectedLocal != "" {
				if c, cErr := canonicalGitCommonDir(ctx, expectedLocal); cErr == nil {
					expectedCommon = c
				}
			}
			// 1. Match ONLY managed team worktrees (excluding pure-local and unbound entries)
			// that belong to the exact target repository; disambiguate explicitly rather than by LastUsedAt.
			var candidates []WorktreeStatus
			for _, wt := range svc.Worktrees.List(ctx, nil) {
				if !wt.Exists || wt.LocalOnly || (d.Topic.ProjectID != "" && wt.ProjectID != d.Topic.ProjectID) {
					continue
				}
				if worktreeMatchesTargetRepo(ctx, wt, targetRepoID, d.Topic.ProjectID, targetRepo, expectedCommon, repos, cfg) {
					candidates = append(candidates, wt)
				}
			}
			if len(candidates) > 0 {
				chosen, pickErr := selectManagedWorktreeCandidate(ctx, effectiveTopic, targetRepoID, r.WorktreeID, candidates)
				if pickErr != nil {
					return s, pickErr
				}
				s.WorkspacePath = chosen.Path
				s.WorktreeID = chosen.ID
			} else if wantBoundWT != "" {
				return s, boundWTNotFoundErr(firstNonEmptyStr(targetRepoID, d.Topic.ProjectID), wantBoundWT)
			}
			// 2. Fallback to exact repository local path mapping (never projectID mapping on multi-repo projects).
			if s.WorkspacePath == "" && expectedLocal != "" {
				s.WorkspacePath = expectedLocal
			}
			// 3. Fallback to local git repo matching exact normalized clone URL (never short basename on multi-repo).
			if s.WorkspacePath == "" && targetCloneURL != "" {
				wantNorm := normalizeCloneURLForIdentity(targetCloneURL)
				for _, local := range discoverLocalGitRepos(defaultWorkspaceScanRoots()) {
					if wantNorm != "" && sameGitOriginIdentity(wantNorm, normalizeCloneURLForIdentity(local.OriginURL)) {
						s.WorkspacePath = local.Path
						break
					}
				}
			}
			// 4. Single-repo legacy fallback ONLY when project has <=1 repo AND targetRepo exists (never when unknown repo or multi-repo).
			if s.WorkspacePath == "" && len(projRepos) <= 1 && targetRepo != nil && d.Topic.ProjectID != "" {
				var singleCandidates []WorktreeStatus
				for _, wt := range svc.Worktrees.List(ctx, nil) {
					if !wt.Exists || wt.LocalOnly || wt.ProjectID != d.Topic.ProjectID {
						continue
					}
					if wt.RepoID != "" && wt.RepoID != targetRepoID {
						continue
					}
					singleCandidates = append(singleCandidates, wt)
				}
				if len(singleCandidates) > 0 {
					chosen, pickErr := selectManagedWorktreeCandidate(ctx, effectiveTopic, targetRepoID, r.WorktreeID, singleCandidates)
					if pickErr != nil {
						return s, pickErr
					}
					s.WorkspacePath = chosen.Path
					s.WorktreeID = chosen.ID
				}
				if s.WorkspacePath == "" {
					if cand := cfg.ResolveRepoPath("", "", d.Topic.ProjectID, ""); cand != "" {
						s.WorkspacePath = cand
					}
				}
			}
			if s.WorkspacePath == "" {
				msg := fmt.Sprintf("未找到目标仓库 %s 对应的本机工作区或仓库路径，已中止以避免误入同项目其他仓库", targetRepoID)
				if hasExistingLocalOnlyWorktree(ctx, svc.Worktrees) {
					msg += "（检测到本机仅有纯本地工作区，团队派发不会自动写入纯本地工作区；请为该项目关联本机仓库目录或新建关联项目的团队工作区）"
				}
				return s, errors.New(msg)
			}
		} else {
			if d.Topic.ProjectID != "" {
				var projCandidates []WorktreeStatus
				for _, wt := range svc.Worktrees.List(ctx, nil) {
					if wt.Exists && !wt.LocalOnly && wt.ProjectID == d.Topic.ProjectID {
						projCandidates = append(projCandidates, wt)
					}
				}
				if len(projCandidates) > 0 {
					chosen, pickErr := selectManagedWorktreeCandidate(ctx, effectiveTopic, targetRepoID, r.WorktreeID, projCandidates)
					if pickErr != nil {
						return s, pickErr
					}
					s.WorkspacePath = chosen.Path
					s.WorktreeID = chosen.ID
				} else if wantBoundWT != "" {
					return s, boundWTNotFoundErr(firstNonEmptyStr(targetRepoID, d.Topic.ProjectID), wantBoundWT)
				}
			}
			if s.WorkspacePath == "" {
				s.WorkspacePath = cfg.ResolveRepoPath("", targetRepoID, d.Topic.ProjectID, "")
			}
			if s.WorkspacePath == "" && strings.TrimSpace(d.Topic.ProjectID) != "" {
				full, cloneURL := extractRepoHintFromTopic(d.Topic)
				probe := CollabAssignedProject{
					ID:           d.Topic.ProjectID,
					Name:         d.Topic.ProjectID,
					RepoFullName: full,
					CloneURL:     cloneURL,
				}
				s.WorkspacePath = matchLocalGitRepo(probe, discoverLocalGitRepos(defaultWorkspaceScanRoots()))
			}
			if s.WorkspacePath == "" {
				msg := "缺少本机工作区路径，请指定 workspacePath、有效 worktreeId 或配置项目仓库路径"
				if hasExistingLocalOnlyWorktree(ctx, svc.Worktrees) {
					msg += "（检测到本机仅有纯本地工作区，团队派发不会自动写入纯本地工作区；请为该项目关联本机仓库目录或新建关联项目的团队工作区）"
				}
				return s, errors.New(msg)
			}
		}
	}
	dir, err := collabWorkspace(s.WorkspacePath)
	s.WorkspacePath = dir
	if err != nil {
		return s, err
	}
	if s.WorktreeID == "" && svc.Worktrees != nil {
		if wt, ok := svc.Worktrees.Get(dir); ok && canonicalPath(wt.Path) == canonicalPath(dir) {
			s.WorktreeID = wt.ID
		}
	}
	if s.WorktreeID != "" && svc.Worktrees != nil {
		if wt, ok := svc.Worktrees.Get(s.WorktreeID); ok {
			if wt.LocalOnly && s.ProjectID != "" {
				return s, errors.New("纯本地工作区不接收团队派发，请选择已绑定项目的团队工作区")
			}
			s.ExpectedBranch = firstNonEmptyStr(s.ExpectedBranch, wt.Branch)
			s.ExpectedGitCommonDir = firstNonEmptyStr(s.ExpectedGitCommonDir, wt.GitCommonDir)
			if s.ExpectedGitCommonDir == "" && strings.TrimSpace(wt.RepoPath) != "" {
				if c, cErr := canonicalGitCommonDir(ctx, wt.RepoPath); cErr == nil {
					s.ExpectedGitCommonDir = c
				}
			}
			s.ExpectedRepoOrigin = firstNonEmptyStr(s.ExpectedRepoOrigin, wt.CloneURL)
			s.RepositoryID = firstNonEmptyStr(s.RepositoryID, wt.RepoID)
		}
	} else {
		if c, cErr := canonicalGitCommonDir(ctx, dir); cErr == nil {
			s.ExpectedGitCommonDir = firstNonEmptyStr(s.ExpectedGitCommonDir, c)
		}
		if br, brErr := gitOutput(ctx, dir, "rev-parse", "--abbrev-ref", "HEAD"); brErr == nil {
			if trimmed := strings.TrimSpace(br); trimmed != "" && trimmed != "HEAD" {
				s.ExpectedBranch = firstNonEmptyStr(s.ExpectedBranch, trimmed)
			}
		}
	}
	if wantBoundWT != "" && s.WorktreeID != wantBoundWT {
		return s, boundWTNotFoundErr(firstNonEmptyStr(s.RepositoryID, s.ProjectID), wantBoundWT)
	}
	if wantBranch != "" {
		isVerifiedTakeoverWT := false
		if s.WorktreeID != "" && svc.Worktrees != nil {
			if wt, ok := svc.Worktrees.Get(s.WorktreeID); ok && isVerifiedTakeoverWorktreeForTopic(*wt, id, wantBranch) {
				isVerifiedTakeoverWT = true
				s.ExpectedBranch = wt.Branch
			}
		}
		if !isVerifiedTakeoverWT {
			if curBr, brErr := gitOutput(ctx, dir, "rev-parse", "--abbrev-ref", "HEAD"); brErr == nil {
				curBr = normalizeGitBranchName(curBr)
				if curBr != "" && curBr != wantBranch {
					return s, fmt.Errorf("本机工作区当前分支为 %s，与任务指定分支 %s 不一致，已暂停以避免误入其他分支", curBr, wantBranch)
				}
			}
			s.ExpectedBranch = wantBranch
		}
	}
	s.TargetHeadCommitSHA = wantSHA
	if wantSHA != "" {
		head, hErr := gitOutput(ctx, dir, "rev-parse", "HEAD")
		if hErr != nil || (!headCommitMatchesPin(head, wantSHA) && runGit(ctx, dir, "merge-base", "--is-ancestor", wantSHA, "HEAD") != nil) {
			return s, fmt.Errorf("本机工作区当前提交与任务指定提交 %s 不匹配，已暂停以避免误用旧基线", wantSHA)
		}
	}
	actualOriginRaw := actualRepoOrigin(ctx, dir)
	if expectedCommon == "" {
		if c, cErr := canonicalGitCommonDir(ctx, dir); cErr == nil {
			expectedCommon = c
		}
	}
	if conflict, reason := localOriginConflictsWithOtherRepo(ctx, actualOriginRaw, s.RepositoryID, s.ProjectID, expectedCommon, targetRepo, repos, cfg); conflict {
		return s, fmt.Errorf("本机工作区仓库来源校验未通过（%s），已暂停以保留原文件并避免跨仓库写入", reason)
	}
	if targetRepo != nil && strings.TrimSpace(targetRepo.CloneURL) != "" {
		wantOriginNorm := normalizeCloneURLForIdentity(targetRepo.CloneURL)
		gotOriginNorm := normalizeCloneURLForIdentity(actualOriginRaw)
		if isNetworkGitOrigin(wantOriginNorm) && isNetworkGitOrigin(gotOriginNorm) && !sameGitOriginIdentity(wantOriginNorm, gotOriginNorm) {
			return s, fmt.Errorf("本机工作区仓库来源（%s）与目标仓库 %s（%s）不一致，已暂停以保留原文件并避免跨仓库写入", redactCloneURL(actualOriginRaw), firstNonEmptyStr(s.RepositoryID, targetRepo.ID), redactCloneURL(targetRepo.CloneURL))
		}
		if isNetworkGitOrigin(wantOriginNorm) && isNetworkGitOrigin(gotOriginNorm) {
			s.ExpectedRepoOrigin = redactCloneURL(targetRepo.CloneURL)
		}
	}
	if s.ExpectedRepoOrigin == "" {
		s.ExpectedRepoOrigin = redactCloneURL(actualOriginRaw)
	}
	if s.ExpectedRepoOrigin == "" && targetRepo != nil && strings.TrimSpace(targetRepo.CloneURL) != "" {
		s.ExpectedRepoOrigin = targetRepo.CloneURL
	}
	if s.ProjectName == "" && dir != "" {
		s.ProjectName = filepath.Base(dir)
	}
	return s, nil
}

type loopFeedback struct {
	RequestID     string `json:"requestId"`
	Feedback      string `json:"feedback"`
	CandidateID   string `json:"candidateId"`
	ParentEntryID string `json:"parentEntryId"`
}

func (l *CollabLoops) ContinueLoop(ctx context.Context, id string, f loopFeedback) (CollabLoopState, error) {
	// Serialize retries across the acceptance, comment and durable enqueue.
	// Workers and cancellation never wait on the upstream HTTP calls.
	l.feedbackMu.Lock()
	defer l.feedbackMu.Unlock()
	if f.RequestID == "" {
		f.RequestID = rand.Text()
	}
	l.mu.Lock()
	old := l.find(id, f.RequestID)
	current := l.find(id, "")
	l.mu.Unlock()
	if old.ID != "" {
		return old, nil
	}
	if strings.TrimSpace(f.Feedback) == "" {
		return current, errors.New("请填写修改意见")
	}
	if current.Status == "cancelled" {
		return current, errLoopCancelled
	}
	api := l.svc.API()
	d, err := api.GetCollabTopic(ctx, id)
	if err != nil {
		return current, err
	}
	var seed CollabLoopState
	if current.ID == "" {
		seed, err = l.svc.resolveLoop(ctx, id, loopRequest{RequestID: f.RequestID, GoalPrompt: domain.BuildCollabDropBundle(d.Topic, nil, d.Sources).PromptMarkdown})
		if err != nil {
			return current, err
		}
		seed.defaults()
		seed.ID = "loop_" + rand.Text()
	}
	if f.CandidateID != "" {
		_, err = api.RecordCollabAcceptance(ctx, id, map[string]any{"candidateId": f.CandidateID, "stage": "returned", "note": f.Feedback, "requestId": f.RequestID})
		if err != nil {
			return current, err
		}
		if f.ParentEntryID == "" {
			f.ParentEntryID = f.CandidateID
		}
	}
	if d.Topic.Status != "active" {
		if _, err = api.UpdateCollabTopic(ctx, id, map[string]any{"status": "active"}); err != nil {
			return current, err
		}
	}
	meta, _ := json.Marshal(map[string]string{"loopFeedback": f.RequestID})
	recorded := false
	for _, e := range d.Entries {
		if e.Kind == "comment" && e.MetaJSON == string(meta) {
			recorded = true
			break
		}
	}
	if !recorded {
		_, err = api.CreateCollabEntry(ctx, id, domain.CollabEntry{ParentEntryID: f.ParentEntryID, Kind: "comment", Stance: "disagree", Summary: "继续修改", BodyMarkdown: f.Feedback, MetaJSON: string(meta)})
		if err != nil {
			return current, err
		}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	s := l.find(id, "")
	if s.Status == "cancelled" || s.ID != current.ID {
		if s.Status == "cancelled" {
			return s, errLoopCancelled
		}
		return s, errors.New("Loop 已变更，请重新确认修改意见")
	}
	if s.ID == "" {
		s = seed
	}
	s.Requests = append(s.Requests, f.RequestID)
	s.PendingFeedback = append(s.PendingFeedback, f.Feedback)
	if !s.active() {
		s.Round++
		return l.enqueue(s)
	}
	err = l.save(&s)
	return s, err
}

// ApplyRemoteCommand executes a durable server-queued continue/reply command
// exactly once without duplicating acceptance or comment entries already
// recorded atomically by the platform.
func (l *CollabLoops) ApplyRemoteCommand(ctx context.Context, cmd domain.CollabCommand, meta commandMeta) (CollabLoopState, error) {
	l.feedbackMu.Lock()
	defer l.feedbackMu.Unlock()
	reqID := strings.TrimSpace(cmd.RequestID)
	if reqID == "" {
		reqID = cmd.ID
	}
	l.mu.Lock()
	if old := l.find(cmd.TopicID, reqID); old.ID != "" {
		l.mu.Unlock()
		return old, nil
	}
	current := l.find(cmd.TopicID, "")
	l.mu.Unlock()
	if current.Status == "cancelled" {
		if current.WaitReason != "superseded_handoff" {
			return current, errLoopCancelled
		}
		current = CollabLoopState{}
	}
	var seed CollabLoopState
	if current.ID == "" {
		d, err := l.svc.API().GetCollabTopic(ctx, cmd.TopicID)
		if err != nil {
			return current, err
		}
		basePrompt := strings.TrimSpace(meta.BasePromptMarkdown)
		if basePrompt == "" {
			basePrompt = domain.BuildCollabDropBundle(d.Topic, nil, d.Sources).PromptMarkdown
		}
		seed, err = l.svc.resolveLoop(ctx, cmd.TopicID, loopRequest{
			RequestID:           reqID,
			RepositoryID:        meta.RepositoryID,
			BaseBranch:          meta.BaseBranch,
			HeadCommitSHA:       meta.HeadCommitSHA,
			WorktreeID:          meta.BoundWorkspaceID,
			Tool:                cmd.Tool,
			GoalPrompt:         basePrompt,
			BasePromptMarkdown: basePrompt,
			RulesMarkdown:      meta.RulesMarkdown,
			HasRules:           meta.HasRules,
			VerifyCmd:           meta.VerifyCmd,
			ExpectedFiles:       meta.ExpectedFiles,
			OnlyExts:            meta.OnlyExts,
			ForbiddenFiles:      meta.ForbiddenFiles,
			ForbiddenExts:       meta.ForbiddenExts,
			HasExpectedFiles:    meta.HasExpectedFiles,
			ContextVersion:      meta.ContextVersion,
			DecisionRevision:    meta.DecisionRevision,
			HasDecisionRevision: meta.HasDecisionRevision,
			RuleRefs:            meta.RuleRefs,
		})
		if err != nil {
			return current, err
		}
		seed.defaults()
		seed.ID = "loop_" + rand.Text()
		seed.Round = max(cmd.TargetRound, 0)
	}
	// If the topic's target repository, branch, commit pin, or bound workspace changed while
	// the loop was paused or completed, re-resolve cleanly into the new workspace, drop any
	// prior CLI thread/baseline bound to the old directory, and preserve all prior feedback and answers.
	var redirect *CollabLoopState
	nextRepo := strings.TrimSpace(meta.RepositoryID)
	nextBranch := normalizeGitBranchName(meta.BaseBranch)
	nextSHA := strings.TrimSpace(meta.HeadCommitSHA)
	nextBoundWT := strings.TrimSpace(meta.BoundWorkspaceID)
	repoChanged := nextRepo != "" && current.ID != "" && nextRepo != strings.TrimSpace(current.RepositoryID)
	branchChanged := nextBranch != "" && current.ID != "" && nextBranch != normalizeGitBranchName(current.ExpectedBranch) && !l.isVerifiedTakeoverLoopForBranch(current, nextBranch)
	boundChanged := nextBoundWT != "" && current.ID != "" && nextBoundWT != strings.TrimSpace(current.WorktreeID)
	shaChanged := false
	if nextSHA != "" && current.ID != "" && strings.TrimSpace(current.WorkspacePath) != "" {
		curHead, hErr := gitOutput(ctx, current.WorkspacePath, "rev-parse", "HEAD")
		if hErr != nil || (!headCommitMatchesPin(curHead, nextSHA) && runGit(ctx, current.WorkspacePath, "merge-base", "--is-ancestor", nextSHA, "HEAD") != nil) {
			shaChanged = true
		} else if prevTargetSHA := strings.TrimSpace(current.TargetHeadCommitSHA); prevTargetSHA != "" {
			if !headCommitMatchesPin(prevTargetSHA, nextSHA) {
				shaChanged = true
			}
		} else if !headCommitMatchesPin(curHead, nextSHA) {
			shaChanged = true
		}
	}
	if current.ID != "" && (repoChanged || branchChanged || boundChanged || shaChanged) {
		if current.active() {
			return current, errors.New("目标仓库或分支已变更，请先结束当前执行后再在新工作区继续")
		}
		if repoChanged && strings.TrimSpace(current.ProjectID) == "" {
			return current, errors.New("目标仓库已变更，缺少项目归属，已阻止在旧仓库继续执行")
		}
		target, resolveErr := l.svc.resolveLoop(ctx, cmd.TopicID, loopRequest{
			RepositoryID:  firstNonEmptyStr(nextRepo, current.RepositoryID),
			ProjectID:     current.ProjectID,
			BaseBranch:    nextBranch,
			HeadCommitSHA: nextSHA,
			WorktreeID:    nextBoundWT,
		})
		if resolveErr != nil {
			return current, resolveErr
		}
		if repoChanged {
			if target.RepositoryID != nextRepo || target.ProjectID != current.ProjectID ||
				target.ExpectedGitCommonDir == "" || target.ExpectedGitCommonDir == current.ExpectedGitCommonDir ||
				canonicalPath(target.WorkspacePath) == canonicalPath(current.WorkspacePath) {
				return current, errors.New("目标仓库已变更，但无法唯一确认新仓库工作区，已阻止在旧仓库继续执行")
			}
		} else {
			if branchChanged && normalizeGitBranchName(target.ExpectedBranch) != nextBranch && !l.isVerifiedTakeoverLoopForBranch(target, nextBranch) {
				return current, fmt.Errorf("目标分支已变更为 %s，但解析结果分支为 %s，已阻止在旧目录继续执行", nextBranch, target.ExpectedBranch)
			}
			if boundChanged && target.WorktreeID != nextBoundWT {
				return current, fmt.Errorf("目标工作区已变更为 %s，但未能匹配对应工作区，已阻止在旧目录继续执行", nextBoundWT)
			}
		}
		redirect = &target
	}
	if cmd.Kind == "reply" && strings.TrimSpace(meta.ReplyAction) == "confirm_review_delivery" {
		return l.confirmAmbiguousReviewDelivery(ctx, cmd, meta, reqID, redirect != nil)
	}
	note := strings.TrimSpace(cmd.PayloadMarkdown)
	if cmd.Kind == "reply" && cmd.QuestionID != "" {
		note = "人工答复（" + cmd.QuestionID + "）：" + note
	}
	if !meta.HasRules && len(meta.RuleRefs) > 0 {
		var rb strings.Builder
		rb.WriteString("\n[生效规则引用]")
		for _, r := range meta.RuleRefs {
			fmt.Fprintf(&rb, " %s@v%d", r.ID, max(r.Version, 1))
		}
		note += rb.String()
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if old := l.find(cmd.TopicID, reqID); old.ID != "" {
		return old, nil
	}
	s := l.find(cmd.TopicID, "")
	if s.Status == "cancelled" && s.WaitReason != "superseded_handoff" {
		return s, errLoopCancelled
	}
	if s.ID == "" || (s.Status == "cancelled" && s.WaitReason == "superseded_handoff" && seed.ID != "") {
		s = seed
	}
	if redirect != nil {
		if s.ID != current.ID || s.StateVersion != current.StateVersion || s.active() {
			return s, errors.New("工作区重新解析期间任务状态已变化，已停止以防写入旧仓库")
		}
		sameWorkspace := canonicalPath(redirect.WorkspacePath) == canonicalPath(s.WorkspacePath) &&
			redirect.WorktreeID == s.WorktreeID &&
			normalizeGitBranchName(redirect.ExpectedBranch) == normalizeGitBranchName(s.ExpectedBranch)
		s.WorkspacePath = redirect.WorkspacePath
		s.WorktreeID = redirect.WorktreeID
		s.RepositoryID = redirect.RepositoryID
		s.ExpectedGitCommonDir = redirect.ExpectedGitCommonDir
		s.ExpectedRepoOrigin = redirect.ExpectedRepoOrigin
		s.ExpectedBranch = redirect.ExpectedBranch
		s.TargetHeadCommitSHA = redirect.TargetHeadCommitSHA
		if !sameWorkspace {
			s.ThreadID = ""
			s.baseline = nil
		}
	}
	if meta.ContextVersion > s.ContextVersion {
		s.ContextVersion = meta.ContextVersion
		if strings.TrimSpace(meta.BasePromptMarkdown) != "" {
			s.BaseGoalPrompt = meta.BasePromptMarkdown
		}
	}
	if meta.HasDecisionRevision || meta.DecisionRevision > s.DecisionRevision {
		s.DecisionRevision = meta.DecisionRevision
		s.HasDecisionRevision = true
	}
	if meta.HasExpectedFiles {
		s.ExpectedFiles = slices.Clone(meta.ExpectedFiles)
		s.OnlyExts = slices.Clone(meta.OnlyExts)
		s.ForbiddenFiles = slices.Clone(meta.ForbiddenFiles)
		s.ForbiddenExts = slices.Clone(meta.ForbiddenExts)
		s.HasExpectedFiles = true
	}
	if meta.HasRules {
		// Replace rules completely (including empty list when all rules are revoked)
		// and strip any legacy baked rule section from BaseGoalPrompt.
		s.HasRules = true
		s.RuleRefs = slices.Clone(meta.RuleRefs)
		s.RulesMarkdown = meta.RulesMarkdown
		if strings.TrimSpace(meta.BasePromptMarkdown) != "" {
			s.BaseGoalPrompt = meta.BasePromptMarkdown
		} else if strings.TrimSpace(s.BaseGoalPrompt) == "" {
			s.BaseGoalPrompt = stripBakedRulesSection(s.GoalPrompt)
		} else {
			s.BaseGoalPrompt = stripBakedRulesSection(s.BaseGoalPrompt)
		}
	} else if len(meta.RuleRefs) > 0 {
		s.RuleRefs = slices.Clone(meta.RuleRefs)
	}
	if meta.HasVerifyCmd || strings.TrimSpace(meta.VerifyCmd) != "" {
		s.VerifyCmd = strings.TrimSpace(meta.VerifyCmd)
	}
	s.CommandID = cmd.ID
	s.Requests = append(s.Requests, reqID)
	s.PendingFeedback = append(s.PendingFeedback, note)
	if !s.active() {
		preserveBaseline := false
		if cmd.Kind == "reply" {
			sameRound := cmd.TargetRound <= 0 || cmd.TargetRound == s.Round
			preserveBaseline = redirect == nil && s.baseline != nil && sameRound
			s.Round = max(s.Round, cmd.TargetRound)
		} else {
			s.Round = max(s.Round, cmd.TargetRound) + 1
		}
		return l.enqueueWithOptions(s, preserveBaseline)
	}
	err := l.save(&s)
	return s, err
}

// confirmAmbiguousReviewDelivery handles an explicit authorized human confirmation for
// an ambiguous default-deny auto-review pause (WaitReason == "auto_review_ambiguous").
// It never runs on free-text replies, requires exact non-zero bindings for questionId,
// round, contextVersion, decisionRevision, workspaceDigest, and immutable businessTreeSHA,
// verifies every delivered file/patch/frozen tree directly against the immutable pause-time
// content pin (defeating A->B->A TOCTOU), and invalidates stale paused confirmations on drift.
func (l *CollabLoops) confirmAmbiguousReviewDelivery(ctx context.Context, cmd domain.CollabCommand, meta commandMeta, reqID string, redirected bool) (CollabLoopState, error) {
	rationale := strings.TrimSpace(cmd.PayloadMarkdown)
	if rationale == "" {
		return CollabLoopState{}, errors.New("请填写人工确认说明")
	}
	l.mu.Lock()
	if old := l.find(cmd.TopicID, reqID); old.ID != "" {
		l.mu.Unlock()
		return old, nil
	}
	s := l.find(cmd.TopicID, "")
	l.mu.Unlock()

	if s.ID == "" {
		return s, errors.New("未找到对应的本机任务，无法确认审查并交付")
	}
	if s.Status == "cancelled" {
		return s, errLoopCancelled
	}
	if s.Status != "waiting_human" || s.WaitReason != "auto_review_ambiguous" {
		return s, errors.New("当前任务未处于可人工确认的自动审查暂停状态，不能直接放行交付")
	}
	if strings.TrimSpace(cmd.QuestionID) == "" || strings.TrimSpace(cmd.QuestionID) != strings.TrimSpace(s.QuestionID) {
		return s, errors.New("人工确认对应的阻塞问题编号不匹配，不能复用旧确认")
	}
	if s.PausedRound <= 0 || s.PausedRound != s.Round || cmd.TargetRound <= 0 || cmd.TargetRound != s.Round {
		return s, errors.New("人工确认对应的执行轮次缺失或已变更，不能跨轮复用旧确认")
	}
	if redirected {
		return s, errors.New("目标仓库、分支或工作区绑定已变更，不能确认旧审查结果，请重新执行审查")
	}
	wantCtx := s.PausedContextVersion
	if wantCtx <= 0 || max(1, s.ContextVersion) != wantCtx || meta.ContextVersion <= 0 || meta.ContextVersion != wantCtx {
		return s, errors.New("议题上下文版本缺失或与暂停时版本不一致，不能确认旧审查结果，请重新核验")
	}
	if !s.PausedHasDecisionRevision || !meta.HasDecisionRevision || s.DecisionRevision != s.PausedDecisionRevision || meta.DecisionRevision != s.PausedDecisionRevision {
		return s, errors.New("议题决议版本缺失或与暂停时版本不一致，不能确认旧审查结果，请重新核验")
	}
	pausedDigest := strings.TrimSpace(s.PausedWorkspaceDigest)
	pausedTreeSHA := strings.TrimSpace(s.PausedBusinessTreeSHA)
	if pausedDigest == "" || pausedTreeSHA == "" {
		return s, errors.New("缺少暂停时的不可变工作区指纹或文件树摘要绑定，不能直接确认审查并交付")
	}
	wantDigest := strings.TrimSpace(meta.ExpectedWorkspaceDigest)
	if wantDigest == "" || wantDigest != pausedDigest {
		return s, errors.New("工作区状态指纹缺失或与当前待确认审查不一致，不能跳过或复用旧确认")
	}
	wantTree := strings.TrimSpace(meta.ExpectedBusinessTreeSHA)
	if wantTree == "" || wantTree != pausedTreeSHA {
		return s, errors.New("不可变文件树摘要缺失或与当前待确认审查不一致，不能跳过或复用旧确认")
	}

	invalidatePausedConfirm := func() CollabLoopState {
		l.mu.Lock()
		defer l.mu.Unlock()
		if cur := l.find(cmd.TopicID, ""); cur.ID == s.ID && cur.StateVersion == s.StateVersion {
			cur.clearPausedConfirm()
			cur.WaitReason = "decision_required"
			_ = l.save(&cur)
			return cur
		}
		return s
	}

	pin := &confirmedWorkspacePin{
		WorkspaceDigest: pausedDigest,
		HeadSHA:         strings.TrimSpace(s.PausedHeadSHA),
		BusinessTreeSHA: pausedTreeSHA,
		FileHashes:      s.PausedFileHashes,
	}

	// Hold the repo-level lock across verification, artifact reading/packaging, state commit,
	// and freeze so concurrent Companion worktree mutations are serialized.
	repoLockKey := firstNonEmptyStr(strings.TrimSpace(s.ExpectedGitCommonDir), strings.TrimSpace(s.WorkspacePath))
	if repoLockKey != "" {
		unlockRepo := lockRepo(repoLockKey)
		defer unlockRepo()
	}

	if idErr := verifyLoopWorkspaceIdentity(ctx, l.svc, s); idErr != nil {
		return s, idErr
	}
	// Verify immutable pause-time tree object still exists in Git object store.
	if objType, tErr := gitOutput(ctx, s.WorkspacePath, "cat-file", "-t", pausedTreeSHA); tErr != nil || strings.TrimSpace(objType) != "tree" {
		return invalidatePausedConfirm(), errors.New("暂停时的不可变文件树对象不可用，旧审查确认已失效，请重新执行审查")
	}
	liveSnap1, err := captureWorkspaceSnapshot(ctx, s.WorkspacePath)
	if err != nil {
		return s, fmt.Errorf("无法校验当前工作区指纹，已拒绝放行交付：%w", err)
	}
	if !pin.matchesSnapshot(liveSnap1) {
		return invalidatePausedConfirm(), errors.New("工作区自上次自动审查暂停后已发生变化，旧审查确认已失效，请重新执行审查")
	}

	baseHead := ""
	if s.baseline != nil {
		baseHead = strings.TrimSpace(s.baseline.Head)
	}
	commitChanged := false
	if baseHead != "" && liveSnap1.HeadSHA != "" && liveSnap1.HeadSHA != baseHead {
		commitChanged = true
	}
	files := DiffWorkspaceSinceBaseline(s.WorkspacePath, s.baseline)
	checkState := s
	if meta.HasExpectedFiles {
		checkState.ExpectedFiles = slices.Clone(meta.ExpectedFiles)
		checkState.OnlyExts = slices.Clone(meta.OnlyExts)
		checkState.ForbiddenFiles = slices.Clone(meta.ForbiddenFiles)
		checkState.ForbiddenExts = slices.Clone(meta.ForbiddenExts)
		checkState.HasExpectedFiles = true
	}
	files, missingFiles, violatingFiles, deliverableIssues, deliveryKind, delivErr := checkLoopDeliverablesWithContract(checkState, files, commitChanged, true)
	if delivErr != nil {
		return s, delivErr
	}

	digestPrefix := pausedDigest
	if len(digestPrefix) > 12 {
		digestPrefix = digestPrefix[:12]
	}
	treePrefix := pausedTreeSHA
	if len(treePrefix) > 12 {
		treePrefix = treePrefix[:12]
	}
	confirmNote := fmt.Sprintf("人工确认审查并交付（%s / digest:%s / tree:%s）：%s", cmd.QuestionID, digestPrefix, treePrefix, rationale)
	evidence := confirmNote
	if prevReview := strings.TrimSpace(s.PausedReviewOutput); prevReview != "" {
		evidence = prevReview + "\n\n" + confirmNote
	}
	lease := rand.Text()

	draftCur := s
	if meta.HasExpectedFiles {
		draftCur.ExpectedFiles = slices.Clone(meta.ExpectedFiles)
		draftCur.OnlyExts = slices.Clone(meta.OnlyExts)
		draftCur.ForbiddenFiles = slices.Clone(meta.ForbiddenFiles)
		draftCur.ForbiddenExts = slices.Clone(meta.ForbiddenExts)
		draftCur.HasExpectedFiles = true
	}
	draftCur.CommandID = cmd.ID
	draftCur.Requests = append(slices.Clone(s.Requests), reqID)
	draftCur.HistoryFeedback = append(slices.Clone(s.HistoryFeedback), confirmNote)
	draftCur.PendingFeedback = nil
	draftCur.DeliveryKind = deliveryKind
	draftCur.MissingFiles = slices.Clone(missingFiles)
	draftCur.ViolatingFiles = slices.Clone(violatingFiles)
	draftCur.DeliverableIssues = slices.Clone(deliverableIssues)
	draftCur.LastEvidence = evidence
	draftCur.LastError = ""
	draftCur.HumanQuestion = ""
	draftCur.QuestionID = ""
	draftCur.WaitReason = ""
	draftCur.FailureKind = ""
	draftCur.ErrorClass = ""
	draftCur.clearPausedConfirm()
	draftCur.ReviewConfirmSource = "human_confirmed_ambiguous_review"
	draftCur.Status = "done"
	draftCur.ExecutionStage = "delivered"
	if draftCur.RequireHumanAcceptance {
		draftCur.Status = "waiting_human"
		draftCur.WaitReason = "acceptance_required"
		draftCur.ExecutionStage = "waiting_business"
		draftCur.HumanQuestion = "人工确认审查通过，请议题负责人核对本轮交付与目标，确认验收或提出修改意见。"
	}

	// Read, cryptographically verify every file/patch against the immutable pause-time pin,
	// and prepare the exact outcome payload BEFORE mutating loop state or emitting any outcome.
	prep, prepErr := l.prepareReceipt(ctx, draftCur, files, lease, baseHead, commitChanged, pin)
	if prepErr != nil {
		if errors.Is(prepErr, errConfirmWorkspaceDrifted) {
			return invalidatePausedConfirm(), errors.New("工作区在封存交付期间发生变化，旧审查确认已失效，已中止交付并请重新执行审查")
		}
		return s, prepErr
	}

	if l.beforeConfirmCommit != nil {
		l.beforeConfirmCommit()
	}
	if idErr := verifyLoopWorkspaceIdentity(ctx, l.svc, s); idErr != nil {
		return invalidatePausedConfirm(), idErr
	}
	liveSnap2, err := captureWorkspaceSnapshot(ctx, s.WorkspacePath)
	if err != nil || !pin.matchesSnapshot(liveSnap2) {
		return invalidatePausedConfirm(), errors.New("工作区在提交交付前发生变化，旧审查确认已失效，已中止交付并请重新执行审查")
	}

	l.mu.Lock()
	if old := l.find(cmd.TopicID, reqID); old.ID != "" {
		l.mu.Unlock()
		return old, nil
	}
	cur := l.find(cmd.TopicID, "")
	if cur.ID != s.ID || cur.StateVersion != s.StateVersion || cur.Status != "waiting_human" || cur.WaitReason != "auto_review_ambiguous" {
		l.mu.Unlock()
		return cur, errors.New("任务状态已变化，人工确认审查已取消，请重新核对")
	}
	if meta.HasExpectedFiles {
		cur.ExpectedFiles = slices.Clone(meta.ExpectedFiles)
		cur.OnlyExts = slices.Clone(meta.OnlyExts)
		cur.ForbiddenFiles = slices.Clone(meta.ForbiddenFiles)
		cur.ForbiddenExts = slices.Clone(meta.ForbiddenExts)
		cur.HasExpectedFiles = true
	}
	cur.CommandID = cmd.ID
	cur.Requests = append(cur.Requests, reqID)
	cur.HistoryFeedback = append(cur.HistoryFeedback, confirmNote)
	cur.PendingFeedback = nil
	cur.DeliveryKind = deliveryKind
	cur.MissingFiles = slices.Clone(missingFiles)
	cur.ViolatingFiles = slices.Clone(violatingFiles)
	cur.DeliverableIssues = slices.Clone(deliverableIssues)
	cur.LastEvidence = evidence
	cur.LastError = ""
	cur.HumanQuestion = draftCur.HumanQuestion
	cur.QuestionID = ""
	cur.WaitReason = draftCur.WaitReason
	cur.FailureKind = ""
	cur.ErrorClass = ""
	cur.clearPausedConfirm()
	cur.ReviewConfirmSource = "human_confirmed_ambiguous_review"
	cur.Status = draftCur.Status
	cur.ExecutionStage = draftCur.ExecutionStage
	saveErr := l.save(&cur)
	l.mu.Unlock()
	if saveErr != nil {
		return cur, saveErr
	}
	l.emitPreparedReceipt(ctx, cur, prep, pin)
	return cur, nil
}

func (svc *Service) enrichWaitingLoopAssignee(ctx context.Context, lp *CollabLoopState) {
	if svc == nil || svc.Loops == nil || lp == nil || strings.TrimSpace(lp.TopicID) == "" {
		return
	}
	api := svc.API()
	if api == nil || strings.TrimSpace(api.baseURL) == "" {
		return
	}
	qCtx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
	defer cancel()
	detail, err := api.GetCollabTopic(qCtx, lp.TopicID)
	if err != nil || len(detail.Questions) == 0 {
		return
	}
	var matched *domain.CollabBlockingQuestion
	if strings.TrimSpace(lp.QuestionID) != "" {
		for i := len(detail.Questions) - 1; i >= 0; i-- {
			if detail.Questions[i].QuestionID == lp.QuestionID {
				q := detail.Questions[i]
				matched = &q
				break
			}
		}
	}
	if matched == nil && lp.Round > 0 {
		for i := len(detail.Questions) - 1; i >= 0; i-- {
			if detail.Questions[i].Status == "open" && detail.Questions[i].Round == lp.Round {
				q := detail.Questions[i]
				matched = &q
				break
			}
		}
	}
	if matched == nil {
		for i := len(detail.Questions) - 1; i >= 0; i-- {
			if detail.Questions[i].Status == "open" {
				q := detail.Questions[i]
				matched = &q
				break
			}
		}
	}
	if matched == nil {
		return
	}
	var forMePtr *bool
	if matched.ForMe != nil {
		v := *matched.ForMe
		forMePtr = &v
	}
	if strings.TrimSpace(lp.QuestionID) == "" && strings.TrimSpace(matched.QuestionID) != "" {
		lp.QuestionID = strings.TrimSpace(matched.QuestionID)
	}
	if strings.TrimSpace(matched.Assignee) != "" {
		lp.Assignee = strings.TrimSpace(matched.Assignee)
	}
	if matched.AssigneeUserID > 0 {
		lp.AssigneeUserID = matched.AssigneeUserID
	}
	if forMePtr != nil {
		lp.ForMe = forMePtr
	}
	svc.Loops.mu.Lock()
	for i := range svc.Loops.states {
		st := &svc.Loops.states[i]
		if st.ID == lp.ID && st.Round == lp.Round && st.Status == "waiting_human" {
			if strings.TrimSpace(st.QuestionID) == "" && lp.QuestionID != "" {
				st.QuestionID = lp.QuestionID
			}
			if lp.Assignee != "" {
				st.Assignee = lp.Assignee
			}
			if lp.AssigneeUserID > 0 {
				st.AssigneeUserID = lp.AssigneeUserID
			}
			if forMePtr != nil {
				v := *forMePtr
				st.ForMe = &v
			}
			break
		}
	}
	svc.Loops.mu.Unlock()
}

func (svc *Service) registerLoopRoutes(r *gin.Engine) {
	const path = "/api/collab/topics/:id/loop"
	reply := func(c *gin.Context, s CollabLoopState, err error) {
		if err != nil {
			var upstream *HTTPStatusError
			if errors.As(err, &upstream) {
				writeProxyError(c, err)
			} else {
				c.JSON(400, gin.H{"error": err.Error()})
			}
			return
		}
		c.JSON(200, gin.H{"ok": true, "loop": s})
	}
	type pendingSummary struct {
		ID             string `json:"id"`
		TopicID        string `json:"topicId"`
		TopicTitle     string `json:"topicTitle,omitempty"`
		ProjectID      string `json:"projectId,omitempty"`
		ProjectName    string `json:"projectName,omitempty"`
		Status         string `json:"status"`
		Round          int    `json:"round"`
		QuestionID     string `json:"questionId,omitempty"`
		HumanQuestion  string `json:"humanQuestion,omitempty"`
		Assignee       string `json:"assignee,omitempty"`
		AssigneeUserID int64  `json:"assigneeUserId,omitempty"`
		ForMe          *bool  `json:"forMe,omitempty"`
		StateVersion   int64  `json:"stateVersion,omitempty"`
		GuardToken     string `json:"guardToken,omitempty"`
		UpdatedAt      string `json:"updatedAt"`
	}
	toSummary := func(lp CollabLoopState) pendingSummary {
		sv := lp.StateVersion
		if sv <= 0 {
			sv = 1
		}
		gt := lp.GuardToken
		if gt == "" {
			gt = lp.computeGuardToken()
		}
		projName := strings.TrimSpace(lp.ProjectName)
		if projName == "" && svc.Worktrees != nil && lp.WorktreeID != "" {
			if wt, ok := svc.Worktrees.Get(lp.WorktreeID); ok && strings.TrimSpace(wt.RepoPath) != "" {
				projName = filepath.Base(wt.RepoPath)
			}
		}
		if projName == "" && strings.TrimSpace(lp.WorkspacePath) != "" {
			projName = filepath.Base(lp.WorkspacePath)
		}
		topicTitle := strings.TrimSpace(lp.TopicTitle)
		if topicTitle == "" {
			topicTitle = extractTopicTitleFromPrompt(firstNonEmptyStr(lp.BaseGoalPrompt, lp.GoalPrompt))
		}
		return pendingSummary{
			ID:             lp.ID,
			TopicID:        lp.TopicID,
			TopicTitle:     topicTitle,
			ProjectID:      lp.ProjectID,
			ProjectName:    projName,
			Status:         lp.Status,
			Round:          lp.Round,
			QuestionID:     lp.QuestionID,
			HumanQuestion:  lp.HumanQuestion,
			Assignee:       lp.Assignee,
			AssigneeUserID: lp.AssigneeUserID,
			ForMe:          lp.ForMe,
			StateVersion:   sv,
			GuardToken:     gt,
			UpdatedAt:      lp.UpdatedAt.UTC().Format(time.RFC3339Nano),
		}
	}
	r.GET(path, func(c *gin.Context) {
		lp := svc.Loops.Get(c.Param("id"))
		if lp != nil && lp.ID != "" && lp.GuardToken == "" {
			lp.GuardToken = lp.computeGuardToken()
		}
		c.JSON(200, gin.H{"ok": true, "loop": lp})
	})
	r.GET("/api/collab/loops", func(c *gin.Context) {
		loops := svc.Loops.ListPending()
		for i := range loops {
			if loops[i].Status == "waiting_human" && (loops[i].ForMe == nil || strings.TrimSpace(loops[i].Assignee) == "") {
				svc.enrichWaitingLoopAssignee(c.Request.Context(), &loops[i])
			}
		}
		items := make([]pendingSummary, 0, len(loops))
		for _, lp := range loops {
			items = append(items, toSummary(lp))
		}
		c.JSON(200, gin.H{"ok": true, "loops": items})
	})
	r.POST(path+"/start", func(c *gin.Context) {
		var req loopRequest
		if err := c.ShouldBindJSON(&req); err != nil {
			c.JSON(400, gin.H{"error": err.Error()})
			return
		}
		id := c.Param("id")
		svc.Loops.mu.Lock()
		existing := svc.Loops.find(id, req.RequestID)
		svc.Loops.mu.Unlock()
		if req.RequestID != "" && existing.ID != "" {
			reply(c, existing, nil)
			return
		}
		s, err := svc.resolveLoop(c.Request.Context(), id, req)
		if err == nil {
			s, err = svc.Loops.StartLoop(s)
		}
		reply(c, s, err)
	})
	r.POST(path+"/continue", func(c *gin.Context) {
		var f loopFeedback
		if err := c.ShouldBindJSON(&f); err != nil {
			c.JSON(400, gin.H{"error": err.Error()})
			return
		}
		s, err := svc.Loops.ContinueLoop(c.Request.Context(), c.Param("id"), f)
		reply(c, s, err)
	})
	r.POST(path+"/cancel", func(c *gin.Context) {
		var guard CancelLoopGuard
		if err := c.ShouldBindJSON(&guard); err != nil && !errors.Is(err, io.EOF) {
			c.JSON(http.StatusBadRequest, gin.H{"ok": false, "outcome": "failed", "code": "invalid_cancel_guard", "error": err.Error()})
			return
		}
		s, outcome, err := svc.Loops.CancelLoopGuarded(c.Request.Context(), c.Param("id"), guard)
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"ok": false, "outcome": "failed", "code": "cancel_failed", "error": err.Error()})
			return
		}
		var loopPtr *pendingSummary
		if s.ID != "" {
			sm := toSummary(s)
			loopPtr = &sm
		}
		switch outcome {
		case CancelOutcomeCancelled:
			c.JSON(http.StatusOK, gin.H{"ok": true, "outcome": string(outcome), "loop": loopPtr})
		case CancelOutcomeGuardRequired:
			c.JSON(http.StatusConflict, gin.H{"ok": false, "outcome": string(outcome), "code": "cancel_guard_required", "error": "取消请求缺少当前任务状态版本，请刷新后确认最新状态再试", "loop": loopPtr})
		case CancelOutcomeNotFound:
			c.JSON(http.StatusNotFound, gin.H{"ok": false, "outcome": string(outcome), "code": "loop_not_found", "error": "未找到对应的本机任务"})
		case CancelOutcomeAlreadyDone:
			c.JSON(http.StatusConflict, gin.H{"ok": false, "outcome": string(outcome), "code": "loop_already_done", "error": "该任务已完成交付，未执行取消", "loop": loopPtr})
		case CancelOutcomeAlreadyCancelled:
			c.JSON(http.StatusConflict, gin.H{"ok": false, "outcome": string(outcome), "code": "loop_already_cancelled", "error": "该任务此前已取消，无需重复操作", "loop": loopPtr})
		case CancelOutcomeAlreadyTerminal:
			c.JSON(http.StatusConflict, gin.H{"ok": false, "outcome": string(outcome), "code": "loop_already_terminal", "error": "该任务已结束，未执行取消", "loop": loopPtr})
		case CancelOutcomeStaleState:
			c.JSON(http.StatusConflict, gin.H{"ok": false, "outcome": string(outcome), "code": "loop_state_changed", "error": "任务进度已更新（已进入新问题或新轮次），未执行取消，请核对最新状态", "loop": loopPtr})
		default:
			c.JSON(http.StatusInternalServerError, gin.H{"ok": false, "outcome": "failed", "code": "cancel_failed", "error": "未知取消结果"})
		}
	})
	r.POST(path+"/preflight", func(c *gin.Context) {
		var req loopRequest
		if err := c.ShouldBindJSON(&req); err != nil {
			c.JSON(400, gin.H{"ok": false, "error": err.Error()})
			return
		}
		s, err := svc.resolveLoop(c.Request.Context(), c.Param("id"), req)
		if err != nil {
			c.JSON(400, gin.H{"ok": false, "error": err.Error()})
			return
		}
		if err := PreflightLoop(s); err != nil {
			c.JSON(422, gin.H{"ok": false, "error": err.Error(), "workspacePath": s.WorkspacePath, "tool": s.Tool})
			return
		}
		devID, devName := svc.DeviceIdentity()
		c.JSON(200, gin.H{"ok": true, "deviceId": devID, "deviceName": devName, "workspacePath": s.WorkspacePath, "tool": s.Tool})
	})
	r.POST("/api/collab/commands/poll", func(c *gin.Context) {
		// Detach from transient HTTP wake-up client timeouts (e.g. Web UI AbortSignal.timeout(1500))
		// while remaining bound to the Companion service lifecycle context so service shutdown
		// still cancels in-flight polls cleanly without orphan execution.
		pollCtx, cancel := context.WithTimeout(svc.lifecycleContext(), 45*time.Second)
		defer cancel()
		applied := svc.PollCollabCommands(pollCtx)
		devID, _ := svc.DeviceIdentity()
		c.JSON(200, gin.H{"ok": true, "deviceId": devID, "applied": applied, "pendingSyncCount": svc.Outbox.PendingCount("")})
	})
}
