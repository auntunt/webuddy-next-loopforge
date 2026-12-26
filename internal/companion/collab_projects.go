package companion

import (
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"

	"agentflow/internal/domain"
	"github.com/gin-gonic/gin"
)

type CollabAssignedProject struct {
	ID            string `json:"id"`
	Name          string `json:"name"`
	Description   string `json:"description,omitempty"`
	Source        string `json:"source"` // platform_project | repository | collab_topic
	RepoFullName  string `json:"repoFullName,omitempty"`
	CloneURL      string `json:"cloneUrl,omitempty"`
	WebURL        string `json:"webUrl,omitempty"`
	Provider      string `json:"provider,omitempty"` // github | gitea | git
	DefaultBranch string `json:"defaultBranch,omitempty"`
	LocalPath     string `json:"localPath,omitempty"`
	TopicCount    int    `json:"topicCount"`
}

type localGitRepo struct {
	Path      string
	BaseName  string
	OriginURL string
	Slug      string
}

var (
	reGitHTTPURL = regexp.MustCompile(`https?://(?:github\.com|gitlab\.com|git\.cloudwaveai\.cn)/([A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+?)(?:\.git)?(?:[/)\s\],;"']|$)`)
	reRepoLabel  = regexp.MustCompile(`(?:仓库|repo|repository)\s*[：:]\s*([A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+)`)
	reOriginLine = regexp.MustCompile(`(?m)^\s*url\s*=\s*(.+?)\s*$`)
)

// workspaceScanRoots can be overridden in tests.
var workspaceScanRoots func() []string

func defaultWorkspaceScanRoots() []string {
	if workspaceScanRoots != nil {
		return workspaceScanRoots()
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return nil
	}
	candidates := []string{
		filepath.Join(home, "workspace"),
		filepath.Join(home, "Workspace"),
		filepath.Join(home, "Projects"),
		filepath.Join(home, "projects"),
		filepath.Join(home, "code"),
		filepath.Join(home, "src"),
		filepath.Join(home, "dev"),
	}
	seen := map[string]bool{}
	out := make([]string, 0, len(candidates))
	for _, dir := range candidates {
		info, err := os.Stat(dir)
		if err != nil || !info.IsDir() {
			continue
		}
		real, err := filepath.EvalSymlinks(dir)
		if err != nil {
			real = dir
		}
		key := strings.ToLower(real)
		if !seen[key] {
			seen[key] = true
			out = append(out, dir)
		}
	}
	return out
}

func normalizeRepoSlug(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	s = strings.TrimSuffix(s, "/")
	s = strings.TrimSuffix(s, ".git")
	if idx := strings.Index(s, "://"); idx >= 0 {
		s = s[idx+3:]
		if slash := strings.Index(s, "/"); slash >= 0 {
			s = s[slash+1:]
		}
	} else if strings.Contains(s, ":") && strings.Contains(s, "@") {
		if colon := strings.Index(s, ":"); colon >= 0 {
			s = s[colon+1:]
		}
	}
	parts := strings.Split(strings.Trim(s, "/"), "/")
	if len(parts) >= 2 {
		return strings.ToLower(parts[len(parts)-2] + "/" + parts[len(parts)-1])
	}
	return ""
}

func inferProvider(cloneURL string) string {
	low := strings.ToLower(cloneURL)
	switch {
	case strings.Contains(low, "github.com"):
		return "github"
	case strings.Contains(low, "gitlab"):
		return "gitlab"
	case strings.Contains(low, "gitea") || strings.Contains(low, "git.cloudwaveai.cn"):
		return "gitea"
	case cloneURL != "":
		return "git"
	default:
		return ""
	}
}

func readGitOriginURL(repoDir string) string {
	gitPath := filepath.Join(repoDir, ".git")
	info, err := os.Stat(gitPath)
	if err != nil {
		return ""
	}
	configPath := filepath.Join(gitPath, "config")
	if !info.IsDir() {
		raw, err := os.ReadFile(gitPath)
		if err != nil {
			return ""
		}
		line := strings.TrimSpace(string(raw))
		if !strings.HasPrefix(line, "gitdir:") {
			return ""
		}
		target := strings.TrimSpace(strings.TrimPrefix(line, "gitdir:"))
		if !filepath.IsAbs(target) {
			target = filepath.Join(repoDir, target)
		}
		configPath = filepath.Join(target, "config")
		if _, err := os.Stat(configPath); err != nil {
			// Linked worktree points to .git/worktrees/<name>; common dir is two levels up.
			configPath = filepath.Join(filepath.Dir(filepath.Dir(target)), "config")
		}
	}
	raw, err := os.ReadFile(configPath)
	if err != nil {
		return ""
	}
	text := string(raw)
	// Prefer [remote "origin"] section if present.
	if idx := strings.Index(text, `[remote "origin"]`); idx >= 0 {
		sub := text[idx:]
		if next := strings.Index(sub[1:], "\n["); next >= 0 {
			sub = sub[:next+1]
		}
		if m := reOriginLine.FindStringSubmatch(sub); len(m) > 1 {
			return strings.TrimSpace(m[1])
		}
	}
	if m := reOriginLine.FindStringSubmatch(text); len(m) > 1 {
		return strings.TrimSpace(m[1])
	}
	return ""
}

func discoverLocalGitRepos(roots []string) []localGitRepo {
	var found []localGitRepo
	seen := map[string]bool{}
	addRepo := func(dir string) {
		clean := filepath.Clean(dir)
		key := strings.ToLower(clean)
		if seen[key] {
			return
		}
		seen[key] = true
		origin := readGitOriginURL(clean)
		found = append(found, localGitRepo{
			Path:      clean,
			BaseName:  filepath.Base(clean),
			OriginURL: origin,
			Slug:      normalizeRepoSlug(origin),
		})
	}
	skipNames := map[string]bool{
		"node_modules": true, "vendor": true, "dist": true, "build": true,
		"target": true, ".git": true, ".venv": true, "venv": true,
	}
	var walk func(dir string, depth int)
	walk = func(dir string, depth int) {
		if depth > 2 {
			return
		}
		if _, err := os.Stat(filepath.Join(dir, ".git")); err == nil {
			addRepo(dir)
			return
		}
		if depth == 2 {
			return
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			return
		}
		for _, e := range entries {
			if !e.IsDir() {
				continue
			}
			name := e.Name()
			if strings.HasPrefix(name, ".") || skipNames[name] {
				continue
			}
			walk(filepath.Join(dir, name), depth+1)
		}
	}
	for _, root := range roots {
		walk(root, 0)
	}
	return found
}

func extractRepoHintFromWorkItem(wi domain.WorkItem) (repoFullName, cloneURL string) {
	haystack := wi.IntentMarkdown + "\n" + wi.Title + "\n" + wi.AcceptanceCriteria
	if m := reGitHTTPURL.FindStringSubmatch(haystack); len(m) > 1 {
		full := strings.TrimSuffix(m[1], ".git")
		base := strings.TrimRight(m[0], "/)\n\r\t ,;\"']")
		if !strings.HasSuffix(base, ".git") {
			base += ".git"
		}
		return full, base
	}
	if m := reRepoLabel.FindStringSubmatch(haystack); len(m) > 1 {
		full := strings.TrimSuffix(m[1], ".git")
		return full, "https://github.com/" + full + ".git"
	}
	return "", ""
}

func matchLocalGitRepo(p CollabAssignedProject, repos []localGitRepo) string {
	wantSlug := normalizeRepoSlug(p.CloneURL)
	if wantSlug == "" && strings.Contains(p.RepoFullName, "/") {
		wantSlug = strings.ToLower(strings.TrimSpace(p.RepoFullName))
	}
	if wantSlug != "" {
		for _, r := range repos {
			if r.Slug != "" && r.Slug == wantSlug {
				return r.Path
			}
		}
	}
	keys := []string{}
	for _, k := range []string{p.ID, p.Name} {
		k = strings.ToLower(strings.TrimSpace(k))
		if k != "" {
			keys = append(keys, k)
		}
	}
	if wantSlug != "" {
		if idx := strings.LastIndex(wantSlug, "/"); idx >= 0 {
			keys = append(keys, wantSlug[idx+1:])
		}
	}
	for _, r := range repos {
		base := strings.ToLower(r.BaseName)
		for _, k := range keys {
			if base == k {
				return r.Path
			}
		}
	}
	return ""
}

func (svc *Service) listAssignedProjects(c *gin.Context) {
	ctx := c.Request.Context()
	api := svc.API()

	var (
		projects  []ProjectItem
		repos     []RepoItem
		workItems []domain.WorkItem
		wg        sync.WaitGroup
	)
	wg.Add(3)
	go func() {
		defer wg.Done()
		if items, err := api.ListProjects(ctx); err == nil {
			projects = items
		}
	}()
	go func() {
		defer wg.Done()
		if items, err := api.ListRepositories(ctx); err == nil {
			repos = items
		}
	}()
	go func() {
		defer wg.Done()
		if items, err := api.ListWorkItems(ctx, "", "", ""); err == nil {
			workItems = items
		}
	}()
	wg.Wait()

	byID := map[string]*CollabAssignedProject{}
	order := []string{}
	ensure := func(id, name, source string) *CollabAssignedProject {
		id = strings.TrimSpace(id)
		if id == "" {
			return nil
		}
		if p, ok := byID[id]; ok {
			if p.Name == "" || p.Name == p.ID {
				if strings.TrimSpace(name) != "" {
					p.Name = strings.TrimSpace(name)
				}
			}
			return p
		}
		if strings.TrimSpace(name) == "" {
			name = id
		}
		p := &CollabAssignedProject{ID: id, Name: strings.TrimSpace(name), Source: source}
		byID[id] = p
		order = append(order, id)
		return p
	}

	for _, prj := range projects {
		p := ensure(prj.ID, prj.Name, "platform_project")
		if p != nil && prj.Description != "" {
			p.Description = prj.Description
		}
	}
	for _, repo := range repos {
		targetID := strings.TrimSpace(repo.ProjectID)
		if targetID == "" {
			targetID = strings.TrimSpace(repo.ID)
		}
		p := ensure(targetID, repo.Name, "repository")
		if p == nil {
			continue
		}
		if p.CloneURL == "" {
			p.CloneURL = strings.TrimSpace(repo.CloneURL)
		}
		if p.WebURL == "" {
			p.WebURL = strings.TrimSpace(repo.WebURL)
		}
		if p.Provider == "" {
			p.Provider = strings.TrimSpace(repo.Provider)
		}
		if p.DefaultBranch == "" {
			p.DefaultBranch = strings.TrimSpace(repo.DefaultBranch)
		}
		if p.RepoFullName == "" {
			p.RepoFullName = normalizeRepoSlug(p.CloneURL)
		}
		if p.LocalPath == "" && strings.TrimSpace(repo.LocalPath) != "" {
			if st, err := os.Stat(repo.LocalPath); err == nil && st.IsDir() {
				p.LocalPath = repo.LocalPath
			}
		}
	}
	for _, wi := range workItems {
		pid := strings.TrimSpace(wi.ProjectID)
		if pid == "" || pid == "__inbox__" {
			continue
		}
		p := ensure(pid, pid, "work_item")
		if p == nil {
			continue
		}
		p.TopicCount++
		if p.CloneURL == "" || p.RepoFullName == "" {
			full, url := extractRepoHintFromWorkItem(wi)
			if p.RepoFullName == "" && full != "" {
				p.RepoFullName = full
			}
			if p.CloneURL == "" && url != "" {
				p.CloneURL = url
			}
		}
	}

	// Discover local repos on disk + Companion worktrees so assigned projects auto-bind with 1 click.
	localRepos := discoverLocalGitRepos(defaultWorkspaceScanRoots())
	cfg := svc.Config()
	out := make([]CollabAssignedProject, 0, len(order))
	for _, id := range order {
		p := *byID[id]
		if p.Provider == "" {
			p.Provider = inferProvider(p.CloneURL)
		}
		if p.LocalPath == "" {
			if resolved := cfg.ResolveRepoPath("", "", p.ID, p.Name); resolved != "" {
				if st, err := os.Stat(resolved); err == nil && st.IsDir() {
					p.LocalPath = resolved
				}
			}
		}
		if p.LocalPath == "" {
			p.LocalPath = matchLocalGitRepo(p, localRepos)
		}
		if p.CloneURL == "" && p.LocalPath != "" {
			if origin := readGitOriginURL(p.LocalPath); origin != "" {
				p.CloneURL = origin
				if p.RepoFullName == "" {
					p.RepoFullName = normalizeRepoSlug(origin)
				}
				if p.Provider == "" {
					p.Provider = inferProvider(origin)
				}
			}
		}
		out = append(out, p)
	}

	sort.SliceStable(out, func(i, j int) bool {
		// Prioritize projects that are either already discovered locally or have active collab topics.
		iLocal := out[i].LocalPath != ""
		jLocal := out[j].LocalPath != ""
		if iLocal != jLocal {
			return iLocal
		}
		if out[i].TopicCount != out[j].TopicCount {
			return out[i].TopicCount > out[j].TopicCount
		}
		return out[i].Name < out[j].Name
	})

	c.JSON(http.StatusOK, gin.H{"ok": true, "projects": out})
}
