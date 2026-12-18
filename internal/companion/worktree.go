package companion

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

// WorktreeEntry is the persisted record of a managed isolated worktree.
type WorktreeEntry struct {
	ID           string `json:"id"`
	ProjectID    string `json:"projectId,omitempty"`
	TicketID     string `json:"ticketId,omitempty"`
	ReviewID     string `json:"reviewId,omitempty"`
	SpaceID      string `json:"spaceId,omitempty"`
	Title        string `json:"title,omitempty"`
	RepoPath     string `json:"repoPath"`
	GitCommonDir string `json:"gitCommonDir,omitempty"`
	CloneURL     string `json:"cloneUrl,omitempty"`
	Path         string `json:"path"`
	Branch       string `json:"branch"`
	BaseBranch   string `json:"baseBranch,omitempty"`
	HandoffPath  string `json:"handoffPath,omitempty"`
	CreatedAt    string `json:"createdAt"`
	LastUsedAt   string `json:"lastUsedAt"`
}

// WorktreeStatus enriches a WorktreeEntry with live git & session state.
type WorktreeStatus struct {
	WorktreeEntry
	Exists         bool     `json:"exists"`
	CurrentBranch  string   `json:"currentBranch,omitempty"`
	DirtyCount     int      `json:"dirtyCount"`
	ChangedFiles   []string `json:"changedFiles,omitempty"`
	LastCommit     string   `json:"lastCommit,omitempty"`
	SessionState   string   `json:"sessionState"` // working | needs_input | ready | idle
	ActiveSessions int      `json:"activeSessions"`
}

// EnsureWorktreeRequest describes inputs to create or reuse an isolated worktree.
type EnsureWorktreeRequest struct {
	ProjectID        string
	TicketID         string
	ReviewID         string
	SpaceID          string
	Title            string
	RepoPath         string
	RepoID           string
	RepoName         string
	CloneURL         string
	Branch           string
	BaseBranch       string
	Diagnosis        string
	MCPCommand       string
	BlockingFindings []string
	BlindSpots       []BlindSpotItem
	Prompt           string
	DiffPreview      string
}

// DiffInfo captures live git working tree changes.
type DiffInfo struct {
	Branch       string   `json:"branch"`
	StatusShort  string   `json:"statusShort"`
	DiffStat     string   `json:"diffStat"`
	ChangedFiles []string `json:"changedFiles"`
}

// WorktreeManager manages local Git worktrees and context handoff injection.
type WorktreeManager struct {
	mu      sync.Mutex
	cfg     *Config
	entries map[string]WorktreeEntry
}

// NewWorktreeManager initializes a manager backed by WorktreesIndexPath().
func NewWorktreeManager(cfg *Config) (*WorktreeManager, error) {
	m := &WorktreeManager{
		cfg:     cfg,
		entries: map[string]WorktreeEntry{},
	}
	if err := m.load(); err != nil {
		return nil, err
	}
	return m, nil
}

// UpdateConfig swaps the underlying config reference.
func (m *WorktreeManager) UpdateConfig(cfg Config) {
	m.mu.Lock()
	defer m.mu.Unlock()
	*m.cfg = cfg
}

var repoLocks sync.Map // absolute repo or clone path -> *sync.Mutex

func lockRepo(path string) func() {
	if abs, err := filepath.Abs(path); err == nil {
		path = abs
	}
	if physical, err := filepath.EvalSymlinks(path); err == nil {
		path = physical
	}
	v, _ := repoLocks.LoadOrStore(path, &sync.Mutex{})
	mu := v.(*sync.Mutex)
	mu.Lock()
	return mu.Unlock
}

// EnsureWorktree resolves or clones the repo, creates or reuses an isolated worktree,
// and injects .webuddy-handoff.md (ignored via .git/info/exclude so git status stays clean).
func (m *WorktreeManager) EnsureWorktree(ctx context.Context, req EnsureWorktreeRequest) (*WorktreeEntry, error) {
	m.mu.Lock()
	cfg := *m.cfg
	m.mu.Unlock()

	repoRoot, err := m.resolveOrCloneRepo(ctx, cfg, req)
	if err != nil {
		return nil, err
	}
	repoRoot = canonicalPath(repoRoot)
	repoCommonDir, commonErr := canonicalGitCommonDir(ctx, repoRoot)
	if commonErr != nil || repoCommonDir == "" {
		return nil, fmt.Errorf("target repository %s is not a valid git repository: %w", repoRoot, commonErr)
	}
	repoHash := repoIdentityHash(repoCommonDir)

	defer lockRepo(repoCommonDir)()
	branch := strings.TrimSpace(req.Branch)
	if branch == "" {
		slug := sanitizeSlug(firstNonEmptyStr(req.TicketID, req.Title, req.ReviewID, "task"))
		branch = "webuddy/" + slug
	}
	baseBranch := strings.TrimSpace(req.BaseBranch)

	var wtPath string
	// Reuse existing worktree if branch is already checked out anywhere in THIS repo.
	if existingWT, err := findWorktreeForBranch(ctx, repoRoot, branch); err == nil && existingWT != "" {
		existingCommon, exErr := canonicalGitCommonDir(ctx, existingWT)
		if exErr != nil || existingCommon != repoCommonDir {
			return nil, fmt.Errorf("worktree %s git identity mismatch (%s != %s)", existingWT, existingCommon, repoCommonDir)
		}
		wtPath = existingWT
	} else {
		_ = runGit(ctx, repoRoot, "fetch", "origin")
		repoSlug := sanitizeSlug(filepath.Base(repoRoot)) + "-" + repoHash
		taskSlug := sanitizeSlug(firstNonEmptyStr(req.TicketID, branch))
		wtPath = filepath.Join(cfg.WorktreeRoot, repoSlug, taskSlug)
		if err := os.MkdirAll(filepath.Dir(wtPath), 0o755); err != nil {
			return nil, err
		}

		if st, statErr := os.Stat(wtPath); statErr == nil && st.IsDir() {
			// Directory exists; verify it belongs to THIS git repo AND branch before reusing.
			wtCommon, wtCommonErr := canonicalGitCommonDir(ctx, wtPath)
			if wtCommonErr != nil || wtCommon == "" {
				return nil, fmt.Errorf("target worktree directory exists and is not a git worktree: %s", wtPath)
			}
			if wtCommon != repoCommonDir {
				return nil, fmt.Errorf("target worktree directory %s belongs to a different git repository (%s != %s)", wtPath, wtCommon, repoCommonDir)
			}
			if curBr, brErr := gitOutput(ctx, wtPath, "rev-parse", "--abbrev-ref", "HEAD"); brErr == nil {
				curBr = strings.TrimSpace(curBr)
				if curBr != "" && curBr != "HEAD" && curBr != branch {
					// Disambiguate when sanitized slugs collide across distinct branches in the same repo.
					branchHash := repoIdentityHash(branch)
					wtPath = filepath.Join(cfg.WorktreeRoot, repoSlug, taskSlug+"-"+branchHash)
					if st2, err2 := os.Stat(wtPath); err2 == nil && st2.IsDir() {
						wtCommon2, errC2 := canonicalGitCommonDir(ctx, wtPath)
						if errC2 != nil || wtCommon2 != repoCommonDir {
							return nil, fmt.Errorf("target worktree directory %s belongs to a different git repository", wtPath)
						}
					} else {
						if err := addGitWorktree(ctx, repoRoot, wtPath, branch, baseBranch); err != nil {
							return nil, err
						}
					}
				}
			}
		} else {
			if err := addGitWorktree(ctx, repoRoot, wtPath, branch, baseBranch); err != nil {
				return nil, err
			}
		}
	}

	// Match Git's physical path on reuse (e.g. /var -> /private/var on macOS).
	wtPath = canonicalPath(wtPath)
	commonGitDir, err := canonicalGitCommonDir(ctx, wtPath)
	if err != nil || commonGitDir != repoCommonDir {
		return nil, fmt.Errorf("verified worktree %s belongs to %s, expected %s", wtPath, commonGitDir, repoCommonDir)
	}
	_ = ensureGitExclude(commonGitDir, []string{".webuddy-handoff.md", ".webuddy-tmh-mcp.json"})

	// Check existing entry project binding before modifying handoff file.
	entryID := makeEntryID(repoCommonDir, repoRoot, branch, wtPath)
	m.mu.Lock()
	prev, exists := m.entries[entryID]
	sameRepoPrev := exists && (prev.GitCommonDir == repoCommonDir || (prev.GitCommonDir == "" && canonicalPath(prev.RepoPath) == repoRoot))
	if exists && !sameRepoPrev {
		m.mu.Unlock()
		return nil, fmt.Errorf("worktree entry id %s already bound to a different repository", entryID)
	}
	reqPID := strings.TrimSpace(req.ProjectID)
	if sameRepoPrev && reqPID != "" && strings.TrimSpace(prev.ProjectID) != "" && strings.TrimSpace(prev.ProjectID) != reqPID {
		m.mu.Unlock()
		return nil, fmt.Errorf("worktree %s is already bound to project %s, cannot rebind to %s", wtPath, prev.ProjectID, reqPID)
	}
	m.mu.Unlock()

	handoffPath := filepath.Join(wtPath, ".webuddy-handoff.md")
	if req.TicketID != "" || req.Diagnosis != "" || len(req.BlockingFindings) > 0 || len(req.BlindSpots) > 0 || req.Prompt != "" {
		content := renderHandoffMarkdown(req, branch, wtPath)
		if err := os.WriteFile(handoffPath, []byte(content), 0o600); err != nil {
			return nil, fmt.Errorf("write task handoff: %w", err)
		}
	}
	if _, _, _, hasTMH := DetectTMH(cfg, wtPath); hasTMH {
		_ = writeTMHMCPSnippet(wtPath, cfg)
	}

	now := time.Now().UTC().Format(time.RFC3339)

	m.mu.Lock()
	defer m.mu.Unlock()
	prev, exists = m.entries[entryID]
	sameRepoPrev = exists && (prev.GitCommonDir == repoCommonDir || (prev.GitCommonDir == "" && canonicalPath(prev.RepoPath) == repoRoot))
	createdAt := now
	var prevPID, prevTicket, prevReview, prevSpace, prevTitle, prevClone, prevBase string
	if sameRepoPrev {
		if prev.CreatedAt != "" {
			createdAt = prev.CreatedAt
		}
		prevPID = prev.ProjectID
		prevTicket = prev.TicketID
		prevReview = prev.ReviewID
		prevSpace = prev.SpaceID
		prevTitle = prev.Title
		prevClone = prev.CloneURL
		prevBase = prev.BaseBranch
	}
	entry := WorktreeEntry{
		ID:           entryID,
		ProjectID:    firstNonEmptyStr(req.ProjectID, prevPID),
		TicketID:     firstNonEmptyStr(req.TicketID, prevTicket),
		ReviewID:     firstNonEmptyStr(req.ReviewID, prevReview),
		SpaceID:      firstNonEmptyStr(req.SpaceID, prevSpace),
		Title:        firstNonEmptyStr(req.Title, req.TicketID, branch, prevTitle),
		RepoPath:     repoRoot,
		GitCommonDir: repoCommonDir,
		CloneURL:     firstNonEmptyStr(req.CloneURL, prevClone),
		Path:         wtPath,
		Branch:       branch,
		BaseBranch:   firstNonEmptyStr(baseBranch, prevBase),
		HandoffPath:  handoffPath,
		CreatedAt:    createdAt,
		LastUsedAt:   now,
	}
	m.entries[entryID] = entry
	if err := m.saveLocked(); err != nil {
		return nil, err
	}
	return &entry, nil
}

// Get returns a worktree entry by ID or unambiguous path/ticket/branch.
func (m *WorktreeManager) Get(idOrPath string) (*WorktreeEntry, bool) {
	q := strings.TrimSpace(idOrPath)
	if q == "" {
		return nil, false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if e, ok := m.entries[q]; ok {
		cp := e
		return &cp, true
	}
	qCanon := canonicalPath(q)
	for _, e := range m.entries {
		if e.Path == q || (qCanon != "" && canonicalPath(e.Path) == qCanon) {
			cp := e
			return &cp, true
		}
	}
	var ticketMatch *WorktreeEntry
	ticketCount := 0
	var branchMatch *WorktreeEntry
	branchCount := 0
	for _, e := range m.entries {
		if e.TicketID != "" && e.TicketID == q {
			cp := e
			ticketMatch = &cp
			ticketCount++
		}
		if e.Branch != "" && e.Branch == q {
			cp := e
			branchMatch = &cp
			branchCount++
		}
	}
	if ticketCount == 1 {
		return ticketMatch, true
	}
	if branchCount == 1 {
		return branchMatch, true
	}
	return nil, false
}

// VerifyWorktreeIdentity checks that a registered worktree's on-disk git common-dir
// and branch still match its recorded repository identity before writing context or launching tools.
func VerifyWorktreeIdentity(ctx context.Context, wt *WorktreeEntry) error {
	if wt == nil || strings.TrimSpace(wt.Path) == "" {
		return fmt.Errorf("worktree is required")
	}
	wtPath := canonicalPath(wt.Path)
	st, err := os.Stat(wtPath)
	if err != nil || !st.IsDir() {
		return fmt.Errorf("worktree directory missing: %s", wtPath)
	}
	hasExpectedRepo := strings.TrimSpace(wt.GitCommonDir) != "" || strings.TrimSpace(wt.RepoPath) != ""
	if !hasExpectedRepo {
		return nil
	}
	actualCommon, err := canonicalGitCommonDir(ctx, wtPath)
	if err != nil || actualCommon == "" {
		return fmt.Errorf("worktree %s is not a valid git worktree: %w", wtPath, err)
	}
	expectedCommon := strings.TrimSpace(wt.GitCommonDir)
	if expectedCommon == "" && strings.TrimSpace(wt.RepoPath) != "" {
		c, cErr := canonicalGitCommonDir(ctx, wt.RepoPath)
		if cErr != nil || c == "" {
			return fmt.Errorf("worktree repo %s is not a valid git repository: %w", wt.RepoPath, cErr)
		}
		expectedCommon = c
	}
	if expectedCommon != "" && canonicalPath(expectedCommon) != actualCommon {
		return fmt.Errorf("工作区 Git 来源不匹配（当前目录属于 %s，登记仓库为 %s），已中止操作以防跨仓库错写", actualCommon, expectedCommon)
	}
	return nil
}

// List returns live status for every tracked worktree.
func (m *WorktreeManager) List(ctx context.Context, sessions []PTYSessionSummary) []WorktreeStatus {
	m.mu.Lock()
	snapshot := make([]WorktreeEntry, 0, len(m.entries))
	for _, e := range m.entries {
		snapshot = append(snapshot, e)
	}
	m.mu.Unlock()

	sessionStateByWT := map[string]string{}
	sessionCountByWT := map[string]int{}
	for _, s := range sessions {
		sessionCountByWT[s.WorktreePath]++
		if s.State == "needs_input" {
			sessionStateByWT[s.WorktreePath] = "needs_input"
		} else if s.State == "working" && sessionStateByWT[s.WorktreePath] != "needs_input" {
			sessionStateByWT[s.WorktreePath] = "working"
		}
	}

	out := make([]WorktreeStatus, 0, len(snapshot))
	for _, e := range snapshot {
		st := WorktreeStatus{
			WorktreeEntry:  e,
			SessionState:   "idle",
			ActiveSessions: sessionCountByWT[e.Path],
		}
		if info, err := os.Stat(e.Path); err == nil && info.IsDir() {
			st.Exists = true
			if br, bErr := gitOutput(ctx, e.Path, "rev-parse", "--abbrev-ref", "HEAD"); bErr == nil {
				st.CurrentBranch = strings.TrimSpace(br)
			}
			if commit, cErr := gitOutput(ctx, e.Path, "log", "-1", "--oneline"); cErr == nil {
				st.LastCommit = strings.TrimSpace(commit)
			}
			if statusOut, sErr := gitOutput(ctx, e.Path, "status", "--porcelain"); sErr == nil {
				lines := splitNonEmptyLines(statusOut)
				st.DirtyCount = len(lines)
				st.ChangedFiles = parsePorcelainPaths(lines)
			}
			if activeState, ok := sessionStateByWT[e.Path]; ok {
				st.SessionState = activeState
			} else if st.DirtyCount > 0 {
				st.SessionState = "ready"
			}
		}
		out = append(out, st)
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].LastUsedAt > out[j].LastUsedAt
	})
	return out
}

// DiffStat gathers git status and diff stat for a worktree.
func (m *WorktreeManager) DiffStat(ctx context.Context, wtPath, baseBranch string) (DiffInfo, error) {
	info := DiffInfo{}
	if br, err := gitOutput(ctx, wtPath, "rev-parse", "--abbrev-ref", "HEAD"); err == nil {
		info.Branch = strings.TrimSpace(br)
	}
	if st, err := gitOutput(ctx, wtPath, "status", "--short"); err == nil {
		info.StatusShort = strings.TrimSpace(st)
		info.ChangedFiles = parsePorcelainPaths(splitNonEmptyLines(st))
	}
	diffArgs := []string{"diff", "--stat"}
	if strings.TrimSpace(baseBranch) != "" {
		if _, err := gitOutput(ctx, wtPath, "rev-parse", "--verify", baseBranch); err == nil {
			diffArgs = []string{"diff", "--stat", baseBranch + "...HEAD"}
		}
	}
	if ds, err := gitOutput(ctx, wtPath, diffArgs...); err == nil {
		info.DiffStat = strings.TrimSpace(ds)
	}
	return info, nil
}

type ErrWorktreeDirty struct {
	DirtyFiles []string
}

func (*ErrWorktreeDirty) Error() string {
	return "工作区存在未提交修改，请选择仅移出列表或强制删除"
}

// Remove forgets a worktree and, unless keepFiles is set, removes it from Git.
func (m *WorktreeManager) Remove(ctx context.Context, idOrPath string, force bool, keepFiles ...bool) error {
	entry, ok := m.Get(idOrPath)
	if !ok {
		return fmt.Errorf("worktree %q not found", idOrPath)
	}
	defer lockRepo(entry.RepoPath)()
	if current, ok := m.Get(entry.ID); !ok || current.Path != entry.Path {
		return fmt.Errorf("worktree %q changed during removal", idOrPath)
	}
	if len(keepFiles) == 0 || !keepFiles[0] {
		if err := removeGitWorktree(ctx, entry, force); err != nil {
			return err
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.entries, entry.ID)
	if err := m.saveLocked(); err != nil {
		m.entries[entry.ID] = *entry
		return err
	}
	return nil
}

func removeGitWorktree(ctx context.Context, entry *WorktreeEntry, force bool) error {
	if _, err := os.Stat(entry.Path); err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	if entry.RepoPath == "" {
		return errors.New("missing repository path")
	}
	args := []string{"worktree", "remove"}
	if force {
		args = append(args, "--force")
	} else {
		// NUL delimiters preserve whitespace and newlines in file names.
		status, err := gitOutput(ctx, entry.Path, "status", "--porcelain", "-z", "--no-renames", "--untracked-files=all", "--ignore-submodules=none")
		if err != nil {
			return err
		}
		if status != "" {
			paths := strings.Split(strings.TrimSuffix(status, "\x00"), "\x00")
			for i, record := range paths {
				paths[i] = record[3:]
			}
			return &ErrWorktreeDirty{DirtyFiles: paths}
		}
	}
	return runGit(ctx, entry.RepoPath, append(args, "--", entry.Path)...)
}

func (m *WorktreeManager) resolveOrCloneRepo(ctx context.Context, cfg Config, req EnsureWorktreeRequest) (string, error) {
	if resolved := cfg.ResolveRepoPath(req.RepoPath, req.RepoID, req.RepoName, req.CloneURL); resolved != "" {
		top, err := gitOutput(ctx, resolved, "rev-parse", "--show-toplevel")
		if err != nil {
			return "", fmt.Errorf("path %s is not a git repository: %w", resolved, err)
		}
		return strings.TrimSpace(top), nil
	}
	cloneURL := strings.TrimSpace(req.CloneURL)
	if cloneURL == "" {
		return "", errors.New("no local repoPath matched and no cloneUrl provided (configure mapping via `webuddy-companion config map-repo`)")
	}
	if !supportedCloneURL(cloneURL) {
		return "", fmt.Errorf("unsupported clone URL scheme: %s", cloneURL)
	}
	repoName := req.RepoName
	if repoName == "" {
		repoName = strings.TrimSuffix(filepath.Base(strings.TrimRight(cloneURL, "/")), ".git")
	}
	target := filepath.Join(cfg.RepoCacheRoot, sanitizeSlug(repoName))
	defer lockRepo(target)()
	if st, err := os.Stat(filepath.Join(target, ".git")); err == nil && st.IsDir() {
		return target, nil
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return "", err
	}
	if err := runGit(ctx, "", "clone", "--", cloneURL, target); err != nil {
		return "", err
	}
	return target, nil
}

func addGitWorktree(ctx context.Context, repoRoot, wtPath, branch, baseBranch string) error {
	// 1. Local branch already exists.
	if _, err := gitOutput(ctx, repoRoot, "show-ref", "--verify", "refs/heads/"+branch); err == nil {
		return runGit(ctx, repoRoot, "worktree", "add", wtPath, branch)
	}
	// 2. Remote origin/<branch> exists.
	if _, err := gitOutput(ctx, repoRoot, "show-ref", "--verify", "refs/remotes/origin/"+branch); err == nil {
		return runGit(ctx, repoRoot, "worktree", "add", "-b", branch, wtPath, "origin/"+branch)
	}
	// 3. Create new branch from baseBranch or HEAD.
	startPoint := "HEAD"
	if baseBranch != "" {
		if _, err := gitOutput(ctx, repoRoot, "rev-parse", "--verify", baseBranch); err == nil {
			startPoint = baseBranch
		} else if _, err := gitOutput(ctx, repoRoot, "rev-parse", "--verify", "origin/"+baseBranch); err == nil {
			startPoint = "origin/" + baseBranch
		}
	}
	return runGit(ctx, repoRoot, "worktree", "add", "-b", branch, wtPath, startPoint)
}

func findWorktreeForBranch(ctx context.Context, repoRoot, branch string) (string, error) {
	out, err := gitOutput(ctx, repoRoot, "worktree", "list", "--porcelain")
	if err != nil {
		return "", err
	}
	var currentWT string
	targetRef := "refs/heads/" + branch
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "worktree ") {
			currentWT = strings.TrimPrefix(line, "worktree ")
		} else if strings.HasPrefix(line, "branch ") {
			ref := strings.TrimPrefix(line, "branch ")
			if ref == targetRef && currentWT != "" {
				return currentWT, nil
			}
		} else if line == "" {
			currentWT = ""
		}
	}
	return "", nil
}

func gitCommonDir(ctx context.Context, repoDir string) (string, error) {
	raw, err := gitOutput(ctx, repoDir, "rev-parse", "--git-common-dir")
	if err != nil {
		return "", err
	}
	d := strings.TrimSpace(raw)
	if !filepath.IsAbs(d) {
		d = filepath.Join(repoDir, d)
	}
	return filepath.Clean(d), nil
}

func ensureGitExclude(commonGitDir string, patterns []string) error {
	excludePath := filepath.Join(commonGitDir, "info", "exclude")
	if err := os.MkdirAll(filepath.Dir(excludePath), 0o755); err != nil {
		return err
	}
	existing, _ := os.ReadFile(excludePath)
	seen := map[string]bool{}
	for _, line := range strings.Split(string(existing), "\n") {
		seen[strings.TrimSpace(line)] = true
	}
	var toAdd []string
	for _, p := range patterns {
		if !seen[p] {
			toAdd = append(toAdd, p)
		}
	}
	if len(toAdd) == 0 {
		return nil
	}
	content := string(existing)
	if content != "" && !strings.HasSuffix(content, "\n") {
		content += "\n"
	}
	content += strings.Join(toAdd, "\n") + "\n"
	return os.WriteFile(excludePath, []byte(content), 0o644)
}

func writeTMHMCPSnippet(wtPath string, cfg Config) error {
	_, _, pyPath, ok := DetectTMH(cfg, wtPath)
	if !ok {
		return nil
	}
	args := []string{"-m", "tmh", "mcp", "--repo", wtPath}
	envMap := map[string]string{}
	if pyPath != "" {
		envMap["PYTHONPATH"] = pyPath
	}
	snippet := map[string]any{
		"mcpServers": map[string]any{
			"tmh": map[string]any{
				"command": "python3",
				"args":    args,
				"env":     envMap,
			},
		},
	}
	raw, err := json.MarshalIndent(snippet, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(wtPath, ".webuddy-tmh-mcp.json"), raw, 0o600)
}

func renderHandoffMarkdown(req EnsureWorktreeRequest, branch, wtPath string) string {
	var b strings.Builder
	b.WriteString("# Webuddy Local Handoff Context\n\n")
	if req.TicketID != "" {
		b.WriteString(fmt.Sprintf("- **Ticket**: `%s`\n", req.TicketID))
	}
	if req.ProjectID != "" {
		b.WriteString(fmt.Sprintf("- **Project**: `%s`\n", req.ProjectID))
	}
	if req.ReviewID != "" {
		b.WriteString(fmt.Sprintf("- **Review**: `%s`\n", req.ReviewID))
	}
	b.WriteString(fmt.Sprintf("- **Branch**: `%s`\n", branch))
	b.WriteString(fmt.Sprintf("- **Worktree**: `%s`\n", wtPath))
	if req.MCPCommand != "" {
		b.WriteString(fmt.Sprintf("- **MCP Pickup**: `%s`\n", req.MCPCommand))
	}
	if req.Diagnosis != "" {
		b.WriteString("\n## Diagnosis\n\n" + req.Diagnosis + "\n")
	}
	if len(req.BlockingFindings) > 0 {
		b.WriteString("\n## Blocking Findings\n\n")
		for _, item := range req.BlockingFindings {
			b.WriteString("- " + item + "\n")
		}
	}
	if len(req.BlindSpots) > 0 {
		b.WriteString("\n## Technical Blind Spots\n\n")
		for _, bs := range req.BlindSpots {
			loc := bs.File
			if bs.Line > 0 {
				loc = fmt.Sprintf("%s:%d", bs.File, bs.Line)
			}
			b.WriteString(fmt.Sprintf("- [%s] **%s** (%s) %s\n", firstNonEmptyStr(bs.Severity, "info"), bs.Title, loc, bs.Summary))
		}
	}
	if req.Prompt != "" {
		b.WriteString("\n## Initial Instructions\n\n" + req.Prompt + "\n")
	}
	return b.String()
}

func (m *WorktreeManager) load() error {
	raw, err := os.ReadFile(WorktreesIndexPath())
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	var list []WorktreeEntry
	if err := json.Unmarshal(raw, &list); err != nil {
		return err
	}
	for _, e := range list {
		if e.ID != "" {
			m.entries[e.ID] = e
		}
	}
	return nil
}

func (m *WorktreeManager) saveLocked() error {
	if err := os.MkdirAll(filepath.Dir(WorktreesIndexPath()), 0o700); err != nil {
		return err
	}
	list := make([]WorktreeEntry, 0, len(m.entries))
	for _, e := range m.entries {
		list = append(list, e)
	}
	sort.Slice(list, func(i, j int) bool {
		return list[i].LastUsedAt > list[j].LastUsedAt
	})
	raw, err := json.MarshalIndent(list, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(WorktreesIndexPath(), raw, 0o600)
}

func supportedCloneURL(raw string) bool {
	for _, prefix := range []string{"http://", "https://", "ssh://", "git@", "file://"} {
		if strings.HasPrefix(raw, prefix) && len(raw) > len(prefix) {
			return true
		}
	}
	return false
}

func isNetworkGit(args []string) bool {
	if len(args) == 0 {
		return false
	}
	switch args[0] {
	case "clone", "fetch", "pull", "push", "ls-remote":
		return true
	}
	return false
}

func hasSSHCommand(ctx context.Context, dir string) bool {
	probeCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	c := exec.CommandContext(probeCtx, "git", "config", "--get", "core.sshCommand")
	c.Dir = dir
	c.WaitDelay = 200 * time.Millisecond
	out, err := c.Output()
	return err == nil && len(bytes.TrimSpace(out)) > 0
}

func gitCommand(ctx context.Context, dir string, args ...string) (*exec.Cmd, context.CancelFunc) {
	cancel := context.CancelFunc(func() {})
	if _, ok := ctx.Deadline(); !ok {
		timeout := 2 * time.Minute
		if len(args) > 0 {
			switch args[0] {
			case "clone", "fetch", "pull", "push":
				timeout = 5 * time.Minute
			}
		}
		ctx, cancel = context.WithTimeout(ctx, timeout)
	}
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	cmd.WaitDelay = 3 * time.Second
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "GCM_INTERACTIVE=never")
	if os.Getenv("GIT_SSH_COMMAND") == "" && os.Getenv("GIT_SSH") == "" && isNetworkGit(args) && !hasSSHCommand(ctx, dir) {
		cmd.Env = append(cmd.Env, "GIT_SSH_COMMAND=ssh -o BatchMode=yes -o ConnectTimeout=15")
	}
	return cmd, cancel
}

func runGit(ctx context.Context, dir string, args ...string) error {
	_, err := gitOutput(ctx, dir, args...)
	return err
}

func gitOutput(ctx context.Context, dir string, args ...string) (string, error) {
	cmd, cancel := gitCommand(ctx, dir, args...)
	defer cancel()
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("git %s: %w (%s)", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return string(out), nil
}

var slugRe = regexp.MustCompile(`[^a-zA-Z0-9._-]+`)

func sanitizeSlug(s string) string {
	s = strings.TrimSpace(s)
	s = strings.ReplaceAll(s, "/", "-")
	s = slugRe.ReplaceAllString(s, "-")
	s = strings.Trim(s, "-.")
	if s == "" {
		return "task"
	}
	if len(s) > 64 {
		return s[:64]
	}
	return s
}

func canonicalPath(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	if abs, err := filepath.Abs(p); err == nil {
		p = abs
	}
	if physical, err := filepath.EvalSymlinks(p); err == nil {
		p = physical
	}
	return filepath.Clean(p)
}

func canonicalGitCommonDir(ctx context.Context, dir string) (string, error) {
	d, err := gitCommonDir(ctx, dir)
	if err != nil {
		return "", err
	}
	return canonicalPath(d), nil
}

func repoIdentityHash(canonical string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(canonical)))
	return hex.EncodeToString(sum[:4])
}

func makeEntryID(repoCommonDir, repoRoot, branch, wtPath string) string {
	repoKey := canonicalPath(firstNonEmptyStr(repoCommonDir, repoRoot))
	wtKey := canonicalPath(wtPath)
	sum := sha256.Sum256([]byte(repoKey + "\x00" + strings.TrimSpace(branch) + "\x00" + wtKey))
	suffix := hex.EncodeToString(sum[:4])
	prefix := sanitizeSlug(filepath.Base(repoRoot) + "--" + branch)
	if len(prefix) > 55 {
		prefix = strings.Trim(prefix[:55], "-.")
	}
	if prefix == "" {
		prefix = "wt"
	}
	return prefix + "-" + suffix
}

func splitNonEmptyLines(raw string) []string {
	var out []string
	for _, line := range strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n") {
		if strings.TrimSpace(line) != "" {
			out = append(out, line)
		}
	}
	return out
}

func parsePorcelainPaths(lines []string) []string {
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		if len(line) > 3 {
			out = append(out, strings.TrimSpace(line[3:]))
		} else {
			out = append(out, strings.TrimSpace(line))
		}
	}
	return out
}

func firstNonEmptyStr(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}
