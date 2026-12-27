package companion

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/goccy/go-yaml"
)

// FetchHubKnowledge fetches team and project knowledge rules from Cloud Hub.
func (c *Client) FetchHubKnowledge(ctx context.Context, projectID string) (map[string]any, error) {
	ep := "/api/v1/hub/knowledge"
	if pid := strings.TrimSpace(projectID); pid != "" {
		ep += "?projectId=" + url.QueryEscape(pid)
	}
	var out map[string]any
	if err := c.doJSON(ctx, http.MethodGet, ep, nil, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// PublishHubKnowledgeRule creates and publishes a rule on Cloud Hub so all
// team members immediately receive it via effective-knowledge and sync.
func (c *Client) PublishHubKnowledgeRule(ctx context.Context, req GitKBPublishRequest) (string, error) {
	createBody := map[string]any{
		"action":    "create",
		"title":     strings.TrimSpace(req.Title),
		"rule":      strings.TrimSpace(req.Content),
		"dimension": "workflow",
		"rationale": strings.TrimSpace(req.Summary),
		"projectId": strings.TrimSpace(req.ProjectID),
	}
	var created map[string]any
	if err := c.doJSON(ctx, http.MethodPost, "/api/v1/hub/knowledge/rules", createBody, &created); err != nil {
		return "", err
	}
	ruleID := ""
	for _, key := range []string{"atom", "rule"} {
		if r, ok := created[key].(map[string]any); ok {
			if id, ok := r["id"].(string); ok && strings.TrimSpace(id) != "" {
				ruleID = strings.TrimSpace(id)
				break
			}
		}
	}
	if ruleID == "" {
		if id, ok := created["id"].(string); ok {
			ruleID = strings.TrimSpace(id)
		}
	}
	if ruleID != "" {
		pubBody := map[string]any{
			"action":    "publish",
			"id":        ruleID,
			"mandatory": true,
		}
		if pid := strings.TrimSpace(req.ProjectID); pid != "" {
			pubBody["projectId"] = pid
		}
		var pubResp map[string]any
		if err := c.doJSON(ctx, http.MethodPost, "/api/v1/hub/knowledge/rules", pubBody, &pubResp); err != nil {
			return ruleID, err
		}
	}
	return ruleID, nil
}

// RefreshServerProjectKB triggers server-side Git mirror and TMH index check for a project.
func (c *Client) RefreshServerProjectKB(ctx context.Context, projectID string) error {
	pid := strings.TrimSpace(projectID)
	if pid == "" {
		return nil
	}
	var out map[string]any
	return c.doJSON(ctx, http.MethodGet, "/api/webuddy/kb/status?projectId="+url.QueryEscape(pid), nil, &out)
}

// ensureLocalGitKBInitialized initializes GitKBLocalPath as a local Git repository
// ONLY when GitKBRepoURL is empty (so tests with unreachable remote URLs still fail 502).
func (s GitKBStore) ensureLocalGitKBInitialized(ctx context.Context) error {
	normalizeConfig(&s.cfg)
	if strings.TrimSpace(s.cfg.GitKBRepoURL) != "" {
		return nil
	}
	root, err := filepath.Abs(s.cfg.GitKBLocalPath)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(root, 0o755); err != nil {
		return err
	}
	if _, err := os.Stat(filepath.Join(root, ".git")); err == nil {
		return nil
	}
	branch := firstNonEmptyStr(strings.TrimSpace(s.cfg.GitKBBranch), "main")
	if err := runGit(ctx, root, "init", "-b", branch); err != nil {
		if initErr := runGit(ctx, root, "init"); initErr != nil {
			return initErr
		}
		_ = runGit(ctx, root, "checkout", "-B", branch)
	}
	for _, identity := range [][2]string{{"user.name", "Webuddy Companion"}, {"user.email", "webuddy-companion@localhost"}} {
		_ = runGit(ctx, root, "config", "--local", identity[0], identity[1])
	}
	return nil
}

// syncCloudHubKnowledgeIntoLocal pulls published rules from Cloud Hub into
// <GitKBLocalPath>/cloud-hub/*.md and commits them locally when no external Git remote is configured.
func (s *Service) syncCloudHubKnowledgeIntoLocal(ctx context.Context, res *GitKBSyncResult) {
	if s.API() == nil || !s.canContactCollabServer() || res == nil {
		return
	}
	store := GitKBStore{cfg: s.Config()}
	normalizeConfig(&store.cfg)
	root, err := filepath.Abs(store.cfg.GitKBLocalPath)
	if err != nil {
		return
	}
	hubResp, err := s.API().FetchHubKnowledge(ctx, "")
	if err != nil {
		return
	}
	var rawRules []any
	for _, key := range []string{"teamRules", "rules", "items"} {
		if arr, ok := hubResp[key].([]any); ok && len(arr) > 0 {
			rawRules = append(rawRules, arr...)
		}
	}
	cloudDir := filepath.Join(root, "cloud-hub")
	wroteAny := false
	for _, item := range rawRules {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		id, _ := m["id"].(string)
		title, _ := m["title"].(string)
		body, _ := m["rule"].(string)
		if strings.TrimSpace(body) == "" {
			body, _ = m["content"].(string)
		}
		pid, _ := m["projectId"].(string)
		if strings.TrimSpace(id) == "" || strings.TrimSpace(title) == "" || strings.TrimSpace(body) == "" {
			continue
		}
		slug := gitKBSlug(id)
		if slug == "" {
			continue
		}
		if err := os.MkdirAll(cloudDir, 0o755); err != nil {
			continue
		}
		scope := "org"
		if strings.TrimSpace(pid) != "" {
			scope = "project"
		}
		front, err := yaml.Marshal(gitKBMetadata{
			Title:     strings.TrimSpace(title),
			Category:  "cloud-hub",
			Summary:   strings.TrimSpace(fmt.Sprint(m["rationale"])),
			ProjectID: strings.TrimSpace(pid),
			Scope:     scope,
			UpdatedAt: time.Now().UTC().Format(time.RFC3339),
		})
		if err != nil {
			continue
		}
		if strings.HasPrefix(string(front), "summary: <nil>") {
			front, _ = yaml.Marshal(gitKBMetadata{
				Title:     strings.TrimSpace(title),
				Category:  "cloud-hub",
				ProjectID: strings.TrimSpace(pid),
				Scope:     scope,
				UpdatedAt: time.Now().UTC().Format(time.RFC3339),
			})
		}
		dest := filepath.Join(cloudDir, slug+".md")
		desired := []byte("---\n" + string(front) + "---\n\n# " + strings.TrimSpace(title) + "\n\n" + strings.TrimSpace(body) + "\n")
		if old, rErr := os.ReadFile(dest); rErr == nil && string(old) == string(desired) {
			continue
		}
		if err := writeFileAtomic(dest, desired, 0o644); err == nil {
			wroteAny = true
		}
	}
	if wroteAny {
		if _, err := os.Stat(filepath.Join(root, ".git")); err == nil {
			_ = runGit(ctx, root, "add", "--", "cloud-hub")
			if st, sErr := gitOutput(ctx, root, "status", "--porcelain", "--", "cloud-hub"); sErr == nil && strings.TrimSpace(st) != "" {
				_ = runGit(ctx, root, "commit", "--only", "-m", "kb: sync cloud hub team rules", "--", "cloud-hub")
				if sha, sErr := gitOutput(ctx, root, "rev-parse", "HEAD"); sErr == nil {
					res.HeadSHA = strings.TrimSpace(sha)
				}
			}
		}
	}
	if snips, warns, lErr := store.list(""); lErr == nil {
		res.Snippets = snips
		res.SnippetCount = len(snips)
		res.Warnings = warns
	}
	// Refresh bound project mirrors & TMH code index on the server (best-effort).
	if projs, err := s.API().ListProjects(ctx); err == nil {
		for _, p := range projs {
			if strings.TrimSpace(p.ID) != "" && strings.TrimSpace(p.DefaultRepositoryID) != "" {
				_ = s.API().RefreshServerProjectKB(ctx, p.ID)
			}
		}
	}
}
