package companion

import (
	"context"
	"crypto/sha1"
	"errors"
	"strings"
	"sync"
	"time"

	"agentflow/internal/textmatch"
)

func isGitKBSnippetInProjectScope(sn ContextSnippet, pid string) bool {
	scope := strings.ToLower(strings.TrimSpace(sn.Scope))
	srcPID := strings.TrimSpace(sn.SourceProjectID)
	pid = strings.TrimSpace(pid)
	if scope == "project" || (srcPID != "" && scope != "org") {
		return pid != "" && strings.EqualFold(srcPID, pid)
	}
	// Legacy unscoped git_kb files or explicit org-scoped items remain visible for team worktrees.
	return true
}

func (s *Service) localTasteSnippets(q string) []ContextSnippet {
	var taste []ContextSnippet
	saved, _ := LoadTasteStore()
	for _, a := range saved {
		if (a.Status == "approved" || a.Status == "published") && textmatch.Score(q, a.Title, a.Dimension, a.SourceTool, a.Rule) > 0 {
			taste = append(taste, ContextSnippet{ID: a.ID, Source: "taste", Category: a.Dimension, Title: a.Title, Summary: a.SourceTool, Content: a.Rule, Tags: []string{a.Dimension, a.SourceTool}})
		}
	}
	return taste
}

func (s *Service) localKBParts(q string) (gitItems, taste []ContextSnippet, localWarnings []string) {
	return s.localKBPartsForProject("", q, false)
}

func (s *Service) localKBPartsForProject(pid, q string, localOnly bool) (gitItems, taste []ContextSnippet, localWarnings []string) {
	taste = s.localTasteSnippets(q)
	if localOnly {
		return nil, taste, nil
	}
	rawGitItems, localWarnings, err := (GitKBStore{cfg: s.Config()}).list(q)
	if err != nil {
		localWarnings = append(localWarnings, "git_kb: "+redactSecrets(err.Error()))
	}
	for _, sn := range rawGitItems {
		if isGitKBSnippetInProjectScope(sn, pid) {
			gitItems = append(gitItems, sn)
		}
	}
	return gitItems, taste, localWarnings
}

func mergeKBGroups(groups ...[]ContextSnippet) []ContextSnippet {
	seen := make(map[[sha1.Size]byte]bool)
	snippets := []ContextSnippet{}
	for _, group := range groups {
		for _, sn := range group {
			content := sn.Content
			if sn.Source == "git_kb" {
				// Publish includes the title as a Markdown heading.
				content = strings.TrimSpace(strings.TrimPrefix(content, "# "+sn.Title+"\n"))
			}
			key := sha1.Sum([]byte(textmatch.Normalize(sn.Title) + "\x00" + textmatch.Normalize(content)))
			if !seen[key] {
				seen[key] = true
				snippets = append(snippets, sn)
			}
		}
	}
	return snippets
}

// localKBSnippets loads only local git_kb and approved taste snippets without network roundtrips.
func (s *Service) localKBSnippets(q string) ([]ContextSnippet, []string) {
	return s.localKBSnippetsForProject("", q, false)
}

func (s *Service) localKBSnippetsForProject(pid, q string, localOnly bool) ([]ContextSnippet, []string) {
	gitItems, taste, localWarnings := s.localKBPartsForProject(pid, q, localOnly)
	return mergeKBGroups(gitItems, taste), localWarnings
}

func (s *Service) aggregateKB(ctx context.Context, pid, q string) ([]ContextSnippet, []string) {
	return s.aggregateKBWithScope(ctx, pid, q, false)
}

func (s *Service) aggregateKBWithScope(ctx context.Context, pid, q string, localOnly bool) ([]ContextSnippet, []string) {
	if localOnly {
		return s.localKBSnippetsForProject("", q, true)
	}
	client := s.API()
	var wg sync.WaitGroup
	var mu sync.Mutex
	groups := make(map[string][]ContextSnippet)
	var warnings []string
	fetch := func(name string, load func(context.Context) ([]ContextSnippet, error)) {
		wg.Go(func() {
			sub, cancel := context.WithTimeout(ctx, 5*time.Second)
			defer cancel()
			items, err := load(sub)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				warnings = append(warnings, name+": "+err.Error())
				return
			}
			groups[name] = items
		})
	}
	fetch("shared_kb", func(ctx context.Context) ([]ContextSnippet, error) {
		items, err := client.ListSharedKBForProject(ctx, q, "", pid)
		return knowledgeSnippetsForProject(items, "shared_kb", pid), err
	})
	if pid != "" {
		fetch("project_kb", func(ctx context.Context) ([]ContextSnippet, error) {
			items, err := client.GetProjectKnowledge(ctx, pid, q)
			return knowledgeSnippetsForProject(items, "project_kb", pid), err
		})
	}
	fetch("rules", func(ctx context.Context) ([]ContextSnippet, error) {
		rules, err := client.ListRules(ctx)
		var items []ContextSnippet
		for _, r := range rules {
			rPID := strings.TrimSpace(r.ProjectID)
			if rPID != "" && rPID != strings.TrimSpace(pid) {
				continue
			}
			if r.Enabled && textmatch.Score(q, r.Name, r.Description, r.Scope, r.Content) > 0 {
				execFlag := true
				items = append(items, ContextSnippet{
					ID:              r.ID,
					Source:          "rule",
					Category:        firstNonEmptyStr(r.Scope, "rule"),
					Title:           r.Name,
					Summary:         r.Description,
					Content:         firstNonEmptyStr(r.Content, r.Description),
					Scope:           firstNonEmptyStr(r.Scope, "project"),
					SourceProjectID: rPID,
					Executable:      &execFlag,
				})
			}
		}
		return items, err
	})
	fetch("server_taste", func(ctx context.Context) ([]ContextSnippet, error) {
		rep, err := client.GetTasteReport(ctx, pid)
		if err != nil {
			var he *HTTPStatusError
			if errors.As(err, &he) && he.StatusCode == 404 {
				return nil, nil
			}
			return nil, err
		}
		var items []ContextSnippet
		for _, a := range rep.Atoms {
			if a.Status != "approved" && a.Status != "published" {
				continue
			}
			aPID := strings.TrimSpace(a.ProjectID)
			if aPID != "" && strings.TrimSpace(pid) != "" && aPID != strings.TrimSpace(pid) {
				continue
			}
			if aPID != "" && strings.TrimSpace(pid) == "" {
				continue
			}
			if textmatch.Score(q, a.Title, a.Dimension, a.SourceTool, a.Rule) > 0 {
				execFlag := true
				items = append(items, ContextSnippet{
					ID:              a.ID,
					Source:          "taste",
					Category:        a.Dimension,
					Title:           a.Title,
					Summary:         firstNonEmptyStr(a.SourceTool, "taste"),
					Content:         a.Rule,
					Tags:            []string{a.Dimension, firstNonEmptyStr(a.SourceTool, "taste")},
					Scope:           "project",
					SourceProjectID: aPID,
					Executable:      &execFlag,
				})
			}
		}
		return items, nil
	})
	gitItems, taste, localWarnings := s.localKBPartsForProject(pid, q, false)
	wg.Wait()
	// Merge in priority order regardless of network completion order.
	snippets := mergeKBGroups(gitItems, groups["rules"], groups["project_kb"], groups["shared_kb"], groups["server_taste"], taste)
	return snippets, append(localWarnings, warnings...)
}

func isSharedKBItemInactive(it SharedKBItem, now time.Time) bool {
	if it.Revoked || strings.EqualFold(strings.TrimSpace(it.ApprovalStatus), "revoked") {
		return true
	}
	rawExp := strings.TrimSpace(it.ExpiresAt)
	if rawExp == "" {
		return false
	}
	ts, err := time.Parse(time.RFC3339Nano, rawExp)
	if err != nil {
		ts, err = time.Parse(time.RFC3339, rawExp)
	}
	if err != nil {
		return false
	}
	return now.After(ts)
}

func isSharedKBItemInProjectScope(it SharedKBItem, pid string) bool {
	scope := strings.ToLower(strings.TrimSpace(it.Scope))
	srcPID := strings.TrimSpace(it.SourceProjectID)
	pid = strings.TrimSpace(pid)
	if scope == "org" {
		return true
	}
	if scope == "project" || srcPID != "" {
		return pid != "" && srcPID == pid
	}
	// Legacy unscoped items (no scope and no sourceProjectId) remain visible.
	return true
}

func isSharedKBItemExecutable(it SharedKBItem) bool {
	st := strings.ToLower(strings.TrimSpace(it.ApprovalStatus))
	if st == "draft" || st == "pending" || st == "rejected" || st == "revoked" {
		return false
	}
	if strings.EqualFold(strings.TrimSpace(it.SourceType), "collab_rule") {
		return st == "approved" || it.VerifiedByHuman
	}
	return true
}

func knowledgeSnippets(items []SharedKBItem, source string) []ContextSnippet {
	return knowledgeSnippetsForProject(items, source, "")
}

func knowledgeSnippetsForProject(items []SharedKBItem, source, pid string) []ContextSnippet {
	now := time.Now().UTC()
	out := make([]ContextSnippet, 0, len(items))
	for _, it := range items {
		if isSharedKBItemInactive(it, now) {
			continue
		}
		if !isSharedKBItemInProjectScope(it, pid) {
			continue
		}
		category := it.SourceType
		if source == "project_kb" {
			category = firstNonEmptyStr(category, "project")
		}
		execFlag := isSharedKBItemExecutable(it)
		out = append(out, ContextSnippet{
			ID:              it.ID,
			Source:          source,
			Category:        category,
			Title:           it.Title,
			Summary:         it.Summary,
			Content:         firstNonEmptyStr(it.Content, it.Summary),
			Tags:            it.Tags,
			Version:         it.Version,
			Scope:           strings.TrimSpace(it.Scope),
			SourceProjectID: strings.TrimSpace(it.SourceProjectID),
			ApprovalStatus:  strings.TrimSpace(it.ApprovalStatus),
			Executable:      &execFlag,
		})
	}
	return out
}
