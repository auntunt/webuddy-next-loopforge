package companion

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// EjectWakeRequest requests pulling an eject payload (if online) -> creating/reusing
// a local worktree -> waking a Desktop IDE or TUI CLI.
type EjectWakeRequest struct {
	ReviewID     string `json:"reviewId,omitempty"`
	SpaceID      string `json:"spaceId,omitempty"`
	TicketID     string `json:"ticketId,omitempty"`
	ProjectID    string `json:"projectId,omitempty"`
	RepositoryID string `json:"repositoryId,omitempty"`
	RepoID       string `json:"repoId,omitempty"`
	Branch       string `json:"branch,omitempty"`
	BaseBranch   string `json:"baseBranch,omitempty"`
	CloneURL     string `json:"cloneUrl,omitempty"`
	RepoPath     string `json:"repoPath,omitempty"`
	Tool         string `json:"tool,omitempty"`
	File         string `json:"file,omitempty"`
	Line         int    `json:"line,omitempty"`
	Prompt       string `json:"prompt,omitempty"`
	ServerURL    string `json:"serverUrl,omitempty"`
	InTerminal   bool   `json:"inTerminal,omitempty"`
	NoWake       bool   `json:"noWake,omitempty"`
}

// DoctorReport describes the local companion readiness and discovered tools.
type DoctorReport struct {
	ServerURL         string     `json:"serverUrl"`
	TokenConfigured   bool       `json:"tokenConfigured"`
	RemoteReachable   bool       `json:"remoteReachable"`
	RemoteAuthOK      bool       `json:"remoteAuthOk"`
	RemoteUser        string     `json:"remoteUser,omitempty"`
	RemoteError       string     `json:"remoteError,omitempty"`
	Tools             []ToolInfo `json:"tools"`
	TMHAvailable      bool       `json:"tmhAvailable"`
	TMHCommand        string     `json:"tmhCommand,omitempty"`
	ProtocolInstalled bool       `json:"protocolInstalled"`
	ProtocolAppPath   string     `json:"protocolAppPath,omitempty"`
	WorktreeCount     int        `json:"worktreeCount"`
	WorktreeRoot      string     `json:"worktreeRoot"`
}

// Service coordinates Companion config, remote Webuddy client, worktrees, PTYs, and runner.
type Service struct {
	mu            sync.RWMutex
	cfg           Config
	client        *Client
	saveMu        sync.Mutex
	publishMu     sync.Mutex
	lifecycleMu   sync.RWMutex
	lifecycleCtx  context.Context
	pollSem       chan struct{}
	outcomeEvents sync.Map
	Worktrees     *WorktreeManager
	PTYs          *PTYManager
	Loops         *CollabLoops
	Outbox        *CollabOutbox
	Runner        *RunnerBridge
	Updater       *SelfUpdater
	syncer        *syncCoordinator
}

// NewService constructs a ready-to-use Companion Service from loaded config.
func NewService(cfg Config) (*Service, error) {
	wt, err := NewWorktreeManager(&cfg)
	if err != nil {
		return nil, err
	}
	svc := &Service{
		cfg:       cfg,
		client:    NewClient(cfg.ServerURL, cfg.APIToken),
		pollSem:   make(chan struct{}, 1),
		Worktrees: wt,
		PTYs:      NewPTYManager(),
		Runner:    NewRunnerBridge(),
		syncer:    &syncCoordinator{},
	}
	svc.Outbox = newCollabOutbox(svc)
	svc.Loops = newCollabLoops(svc)
	svc.Updater = newSelfUpdater(svc)
	svc.PTYs.OnSessionExit = func(id, worktree string, code int) {
		// Snapshot before waking a worker that may change the same files.
		if session, ok := svc.PTYs.Get(id); ok && session.topicID != "" {
			loop := svc.Loops.Get(session.topicID)
			// A verified loop can finish just before its terminal closes.
			if !loop.ownsExit(session) {
				session.captureExitFiles()
				go svc.HandlePTYExit(context.Background(), session, code)
			}
		}
		svc.Loops.onSessionExit(id, worktree, code)
	}
	return svc, nil
}

// Config returns a copy of current configuration.
func (s *Service) Config() Config {
	s.mu.RLock()
	defer s.mu.RUnlock()
	cfg := s.cfg
	cfg.RepoPaths = maps.Clone(cfg.RepoPaths)
	return cfg
}

func (s *Service) setLifecycleContext(ctx context.Context) {
	if s == nil {
		return
	}
	s.lifecycleMu.Lock()
	s.lifecycleCtx = ctx
	s.lifecycleMu.Unlock()
}

func (s *Service) lifecycleContext() context.Context {
	if s == nil {
		return context.Background()
	}
	s.lifecycleMu.RLock()
	ctx := s.lifecycleCtx
	s.lifecycleMu.RUnlock()
	if ctx != nil {
		return ctx
	}
	return context.Background()
}

// API returns a stable server and token pair for an operation.
func (s *Service) API() *Client {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.client
}

// UpdateConfig updates configuration in memory and persists it to disk.
func (s *Service) UpdateConfig(next Config) error {
	s.saveMu.Lock()
	defer s.saveMu.Unlock()
	prev := s.Config()
	if err := validateConfig(next); err != nil && !(errors.Is(err, errGitURL) && next.GitKBRepoURL == prev.GitKBRepoURL) {
		return err
	}
	normalizeConfig(&next)
	if err := SaveConfig(next); err != nil {
		return err
	}
	s.mu.Lock()
	s.cfg = next
	s.client = NewClient(next.ServerURL, next.APIToken)
	s.mu.Unlock()
	s.Worktrees.UpdateConfig(next)
	return nil
}

// Tools returns discovered local tools.
func (s *Service) Tools() []ToolInfo {
	return DiscoverTools()
}

// InferAuthorizedProjectForRepoPath returns a project ID ONLY when the logged-in user
// is authenticated, the canonical repository path uniquely matches an explicit cfg.RepoPaths
// mapping (or remote repository localPath), and that mapping corresponds to exactly ONE
// project the user is authorized to access. It never guesses by directory basename.
func (s *Service) InferAuthorizedProjectForRepoPath(ctx context.Context, repoPath string) string {
	if s == nil {
		return ""
	}
	cfg := s.Config()
	if strings.TrimSpace(cfg.APIToken) == "" || strings.TrimSpace(repoPath) == "" {
		return ""
	}
	abs := expandHome(strings.TrimSpace(repoPath))
	target := canonicalPath(abs)
	if top, err := gitOutput(ctx, abs, "rev-parse", "--show-toplevel"); err == nil && strings.TrimSpace(top) != "" {
		target = canonicalPath(top)
	}
	if target == "" {
		return ""
	}

	probeCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	api := s.API()
	user, uErr := api.CurrentUser(probeCtx)
	if uErr != nil || user == nil || user.IsGuest {
		return ""
	}
	projects, pErr := api.ListProjects(probeCtx)
	if pErr != nil || len(projects) == 0 {
		return ""
	}
	authorizedProjects := make(map[string]bool, len(projects))
	for _, p := range projects {
		if id := strings.TrimSpace(p.ID); id != "" {
			authorizedProjects[id] = true
		}
	}
	repoIDToProject := map[string]string{}
	if repos, err := api.ListRepositories(probeCtx); err == nil {
		for _, rp := range repos {
			pid := strings.TrimSpace(rp.ProjectID)
			if pid == "" || !authorizedProjects[pid] {
				continue
			}
			if rid := strings.TrimSpace(rp.ID); rid != "" {
				repoIDToProject[rid] = pid
			}
		}
	}

	matchedProjects := make(map[string]bool)
	for k, mapped := range cfg.RepoPaths {
		mappedAbs := expandHome(strings.TrimSpace(mapped))
		if mappedAbs == "" {
			continue
		}
		mappedCanon := canonicalPath(mappedAbs)
		if mappedCanon != target {
			if top, err := gitOutput(probeCtx, mappedAbs, "rev-parse", "--show-toplevel"); err == nil && strings.TrimSpace(top) != "" {
				mappedCanon = canonicalPath(top)
			}
		}
		if mappedCanon != target {
			continue
		}
		key := strings.TrimSpace(k)
		if authorizedProjects[key] {
			matchedProjects[key] = true
		} else if pid := repoIDToProject[key]; pid != "" && authorizedProjects[pid] {
			matchedProjects[pid] = true
		}
	}
	if len(matchedProjects) == 1 {
		for pid := range matchedProjects {
			return pid
		}
	}
	return ""
}

// EjectAndWake orchestrates Eject -> Worktree -> Wake tool.
func (s *Service) EjectAndWake(ctx context.Context, req EjectWakeRequest) (*DeepLinkResult, error) {
	cfg := s.Config()
	client := s.API()
	if strings.TrimSpace(req.ServerURL) != "" && strings.TrimRight(req.ServerURL, "/") != cfg.ServerURL {
		client = NewClient(req.ServerURL, cfg.APIToken)
	}

	var payload *EjectPayload
	synced := false
	if req.ReviewID != "" {
		if p, err := client.EjectReview(ctx, req.ReviewID); err == nil {
			payload = p
			synced = true
		}
	} else if req.SpaceID != "" {
		if p, err := client.EjectWorkItem(ctx, req.SpaceID); err == nil {
			payload = p
			synced = true
		}
	}

	targetRepoID := firstNonEmptyStr(req.RepositoryID, req.RepoID)
	wtReq := EnsureWorktreeRequest{
		ProjectID:  req.ProjectID,
		RepoID:     targetRepoID,
		TicketID:   req.TicketID,
		ReviewID:   req.ReviewID,
		SpaceID:    req.SpaceID,
		RepoPath:   req.RepoPath,
		CloneURL:   req.CloneURL,
		Branch:     req.Branch,
		BaseBranch: req.BaseBranch,
		Prompt:     req.Prompt,
	}
	if payload != nil {
		wtReq.TicketID = firstNonEmptyStr(payload.TicketID, wtReq.TicketID)
		wtReq.ProjectID = firstNonEmptyStr(payload.ProjectID, wtReq.ProjectID)
		wtReq.RepoID = firstNonEmptyStr(payload.RepositoryID, wtReq.RepoID)
		wtReq.ReviewID = firstNonEmptyStr(payload.LatestReviewID, wtReq.ReviewID)
		wtReq.SpaceID = firstNonEmptyStr(payload.SpaceID, wtReq.SpaceID)
		wtReq.Branch = firstNonEmptyStr(payload.Branch, wtReq.Branch)
		wtReq.BaseBranch = firstNonEmptyStr(payload.BaseBranch, wtReq.BaseBranch)
		wtReq.CloneURL = firstNonEmptyStr(payload.RepoCloneURL, wtReq.CloneURL)
		wtReq.RepoPath = firstNonEmptyStr(payload.RepoPath, wtReq.RepoPath)
		wtReq.MCPCommand = payload.MCPCommand
		wtReq.Diagnosis = payload.FailureDiagnosis
		wtReq.BlockingFindings = payload.BlockingFindings
		wtReq.BlindSpots = payload.BlindSpots
		wtReq.DiffPreview = payload.DiffPreview
	}

	// If caller ejected a remote issue without passing repositoryId directly, resolve it from the issue record.
	if wtReq.RepoID == "" && wtReq.TicketID != "" && wtReq.RepoPath == "" && wtReq.CloneURL == "" {
		if issues, err := client.ListIssues(ctx, wtReq.ProjectID); err == nil {
			for _, iss := range issues {
				if iss.ID == wtReq.TicketID {
					if wtReq.ProjectID == "" {
						wtReq.ProjectID = strings.TrimSpace(iss.ProjectID)
					}
					if rid := iss.EffectiveRepositoryID(); rid != "" {
						wtReq.RepoID = rid
					}
					break
				}
			}
		}
	}

	// Resolve exact target repository from remote repository list. Never silently grab repos[0]
	// when a project has multiple repositories or an explicit repositoryId was requested.
	wtReq.ProjectID = strings.TrimSpace(wtReq.ProjectID)
	wtReq.RepoID = strings.TrimSpace(wtReq.RepoID)
	wtReq.RepoPath = strings.TrimSpace(wtReq.RepoPath)
	wtReq.CloneURL = strings.TrimSpace(wtReq.CloneURL)

	allowCWDFallback := true
	if wtReq.RepoPath == "" && wtReq.CloneURL == "" && (wtReq.RepoID != "" || wtReq.ProjectID != "") {
		allowCWDFallback = false
		if repos, err := client.ListRepositories(ctx); err == nil {
			if wtReq.RepoID != "" {
				var matched *RepoItem
				for i := range repos {
					rp := &repos[i]
					if rp.ID == wtReq.RepoID && (wtReq.ProjectID == "" || rp.ProjectID == "" || rp.ProjectID == wtReq.ProjectID) {
						matched = rp
						break
					}
				}
				if matched != nil {
					wtReq.CloneURL = matched.CloneURL
					wtReq.RepoName = matched.Name
					wtReq.RepoID = matched.ID
					wtReq.RepoPath = matched.LocalPath
					matchedProjectID := firstNonEmptyStr(wtReq.ProjectID, strings.TrimSpace(matched.ProjectID))
					if wtReq.ProjectID == "" && matchedProjectID != "" {
						wtReq.ProjectID = matchedProjectID
					}
					matchedProjRepos := 0
					if matchedProjectID != "" {
						for _, rp := range repos {
							if strings.TrimSpace(rp.ProjectID) == matchedProjectID {
								matchedProjRepos++
							}
						}
					}
					hasDirectLocalMatch := cfg.ResolveRepoPath(wtReq.RepoPath, wtReq.RepoID, "", "") != "" ||
						(matchedProjRepos <= 1 && cfg.ResolveRepoPath("", "", wtReq.RepoName, "") != "")
					if strings.TrimSpace(wtReq.CloneURL) == "" && !hasDirectLocalMatch {
						if matchedProjectID == "" {
							return nil, fmt.Errorf("仓库 %s 缺少 cloneUrl/本地路径且无所属项目标识，已中止以避免误猜仓库", wtReq.RepoID)
						}
						isSoleProjectRepo := strings.TrimSpace(matched.ProjectID) == matchedProjectID && matchedProjRepos == 1
						resolvedPath, resolveErr := s.resolveProjectLocalRepoForEject(
							ctx, cfg, matchedProjectID, wtReq.RepoID,
							isSoleProjectRepo,
							!isSoleProjectRepo,
						)
						if resolveErr != nil {
							return nil, resolveErr
						}
						wtReq.RepoPath = resolvedPath
					}
				} else if cfg.ResolveRepoPath("", wtReq.RepoID, "", "") == "" {
					return nil, fmt.Errorf("未找到任务指定的仓库 %s，已中止以避免检出同项目其他仓库", wtReq.RepoID)
				}
			} else if wtReq.ProjectID != "" {
				var projRepos []RepoItem
				for _, rp := range repos {
					if rp.ProjectID == wtReq.ProjectID {
						projRepos = append(projRepos, rp)
					}
				}
				if len(projRepos) == 1 {
					rp := projRepos[0]
					wtReq.CloneURL = rp.CloneURL
					wtReq.RepoName = rp.Name
					wtReq.RepoID = rp.ID
					wtReq.RepoPath = rp.LocalPath
					if strings.TrimSpace(wtReq.CloneURL) == "" && cfg.ResolveRepoPath(wtReq.RepoPath, wtReq.RepoID, wtReq.RepoName, "") == "" {
						resolvedPath, resolveErr := s.resolveProjectLocalRepoForEject(ctx, cfg, wtReq.ProjectID, wtReq.RepoID, true, false)
						if resolveErr != nil {
							return nil, resolveErr
						}
						wtReq.RepoPath = resolvedPath
					}
				} else if len(projRepos) > 1 {
					return nil, fmt.Errorf("项目 %s 关联了 %d 个仓库，当前任务未明确指定目标仓库，请先指定仓库后再检出", wtReq.ProjectID, len(projRepos))
				} else {
					resolvedPath, resolveErr := s.resolveProjectLocalRepoForEject(ctx, cfg, wtReq.ProjectID, "", true, false)
					if resolveErr != nil {
						return nil, resolveErr
					}
					wtReq.RepoPath = resolvedPath
				}
			}
		} else if wtReq.RepoID == "" && wtReq.ProjectID != "" {
			return nil, fmt.Errorf("查询项目 %s 的远端仓库列表失败，已中止以避免误检出多仓库或错误仓库: %w", wtReq.ProjectID, err)
		}
	}
	// Fallback to current working directory only when no explicit repository or project target was set
	// and no remote repository mapping exists.
	if allowCWDFallback && wtReq.RepoPath == "" && wtReq.CloneURL == "" {
		if cwd, err := os.Getwd(); err == nil {
			if _, statErr := os.Stat(filepath.Join(cwd, ".git")); statErr == nil {
				wtReq.RepoPath = cwd
			}
		}
	}

	entry, err := s.Worktrees.EnsureWorktree(ctx, wtReq)
	if err != nil {
		return nil, err
	}

	res := &DeepLinkResult{
		OK:           true,
		Action:       "eject",
		Worktree:     entry,
		WorktreeID:   entry.ID,
		WorktreePath: entry.Path,
		ServerSynced: synced,
		Message:      fmt.Sprintf("Worktree ready at %s (%s)", entry.Path, entry.Branch),
	}
	if req.NoWake {
		return res, nil
	}

	tool := firstNonEmptyStr(req.Tool, PreferredDefaultDesktop(cfg, s.Tools()))
	if isTUIID(tool) {
		prompt := req.Prompt
		if prompt == "" && entry.HandoffPath != "" {
			prompt = "请先阅读 .webuddy-handoff.md 中的交接诊断、阻断项与技术盲区，再继续修复当前分支。"
		}
		if err := WakeTUIInNativeTerminal(ctx, tool, cfg.DefaultTerminal, entry.Path, prompt); err != nil {
			return res, err
		}
	} else {
		if err := WakeDesktop(ctx, tool, entry.Path, req.File, req.Line); err != nil {
			return res, err
		}
	}
	res.WokeTool = tool
	res.Message = fmt.Sprintf("Ready & woke %s in %s", tool, entry.Path)
	return res, nil
}

// resolveProjectLocalRepoForEject resolves an unambiguous local Git repository for a project
// that has no remote repository cloneUrl/localPath match, using exact cfg.RepoPaths[projectID]
// (only when allowProjectMapping is true) and/or explicitly bound non-local-only team worktrees
// for projectID (requiring exact wt.RepoID == repoID when requireExactRepoID is true).
// Any conflict, broken explicit mapping, multi-repo ambiguity, or missing binding fails closed.
func (s *Service) resolveProjectLocalRepoForEject(ctx context.Context, cfg Config, projectID, repoID string, allowProjectMapping, requireExactRepoID bool) (string, error) {
	projectID = strings.TrimSpace(projectID)
	repoID = strings.TrimSpace(repoID)
	if projectID == "" {
		return "", errors.New("缺少项目标识，无法解析项目本地仓库")
	}
	if repoID != "" && cfg.RepoPaths != nil {
		if raw, ok := cfg.RepoPaths[repoID]; ok && strings.TrimSpace(raw) != "" {
			return "", fmt.Errorf("仓库 %s 配置的本地仓库映射不存在或不是有效目录: %s", repoID, expandHome(strings.TrimSpace(raw)))
		}
	}

	var mappedRoot, mappedCommon string
	hasMapped := false
	if allowProjectMapping && cfg.RepoPaths != nil {
		if raw, ok := cfg.RepoPaths[projectID]; ok && strings.TrimSpace(raw) != "" {
			hasMapped = true
			abs := expandHome(strings.TrimSpace(raw))
			st, err := os.Stat(abs)
			if err != nil || !st.IsDir() {
				return "", fmt.Errorf("项目 %s 配置的本地仓库映射不存在或不是目录: %s", projectID, abs)
			}
			top, err := gitOutput(ctx, abs, "rev-parse", "--show-toplevel")
			if err != nil || strings.TrimSpace(top) == "" {
				return "", fmt.Errorf("项目 %s 配置的本地仓库映射不是有效的 Git 仓库: %s", projectID, abs)
			}
			mappedRoot = canonicalPath(strings.TrimSpace(top))
			common, err := canonicalGitCommonDir(ctx, mappedRoot)
			if err != nil || common == "" {
				return "", fmt.Errorf("项目 %s 配置的本地仓库 Git 元数据不可验证: %s", projectID, mappedRoot)
			}
			mappedCommon = common
		}
	}

	boundRoots := map[string]string{} // canonicalGitCommonDir -> canonical repo root
	if s.Worktrees != nil {
		for _, wt := range s.Worktrees.List(ctx, nil) {
			if wt.LocalOnly || strings.TrimSpace(wt.ProjectID) != projectID {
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
			if !wt.Exists {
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
	if hasMapped && boundCommon != "" && boundCommon != mappedCommon {
		return "", fmt.Errorf("项目 %s 的本地仓库映射 (%s) 与已绑定团队工作区所属仓库 (%s) 不一致，已中止以避免写错仓库", projectID, mappedRoot, boundRoot)
	}
	if hasMapped {
		return mappedRoot, nil
	}
	if boundRoot != "" {
		return boundRoot, nil
	}
	msg := fmt.Sprintf("未找到项目 %s 对应的本机仓库映射或已绑定团队工作区，请先配置项目本地路径映射或新建关联该项目的团队工作区", projectID)
	if s.Worktrees != nil && hasExistingLocalOnlyWorktree(ctx, s.Worktrees) {
		msg += "（检测到本机存在纯本地工作区，团队项目不会自动复用纯本地工作区）"
	}
	return "", errors.New(msg)
}

// Doctor probes local environment, tools, TMH, protocol registration, and remote server.
func (s *Service) Doctor(ctx context.Context) DoctorReport {
	cfg := s.Config()
	tools := s.Tools()
	tmhCmd, tmhArgs, pyPath, hasTMH := DetectTMH(cfg, "")
	protoOK, protoPath := IsProtocolInstalled()
	wtList := s.Worktrees.List(ctx, s.PTYs.List())

	rep := DoctorReport{
		ServerURL:         cfg.ServerURL,
		TokenConfigured:   cfg.HasAPIToken(),
		Tools:             tools,
		TMHAvailable:      hasTMH,
		ProtocolInstalled: protoOK,
		ProtocolAppPath:   protoPath,
		WorktreeCount:     len(wtList),
		WorktreeRoot:      cfg.WorktreeRoot,
	}
	if hasTMH {
		rep.TMHCommand = strings.TrimSpace(tmhCmd + " " + strings.Join(tmhArgs, " "))
		if pyPath != "" {
			rep.TMHCommand += " (PYTHONPATH=" + pyPath + ")"
		}
	}

	if _, err := s.API().Health(ctx); err != nil {
		rep.RemoteError = err.Error()
		return rep
	}
	rep.RemoteReachable = true
	if u, err := s.API().CurrentUser(ctx); err == nil && u != nil {
		rep.RemoteAuthOK = !u.IsGuest
		rep.RemoteUser = firstNonEmptyStr(u.ChineseName, u.LoginName)
	}
	return rep
}
