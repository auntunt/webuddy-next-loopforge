package companion

import (
	"context"
	"crypto/sha1"
	"strings"
	"sync"
	"time"

	"agentflow/internal/textmatch"
)

func (s *Service) localKBParts(q string) (gitItems, taste []ContextSnippet, localWarnings []string) {
	gitItems, localWarnings, err := (GitKBStore{cfg: s.Config()}).list(q)
	if err != nil {
		localWarnings = append(localWarnings, "git_kb: "+redactSecrets(err.Error()))
	}
	saved, _ := LoadTasteStore()
	for _, a := range saved {
		if (a.Status == "approved" || a.Status == "published") && textmatch.Score(q, a.Title, a.Dimension, a.SourceTool, a.Rule) > 0 {
			taste = append(taste, ContextSnippet{ID: a.ID, Source: "taste", Category: a.Dimension, Title: a.Title, Summary: a.SourceTool, Content: a.Rule, Tags: []string{a.Dimension, a.SourceTool}})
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
	gitItems, taste, localWarnings := s.localKBParts(q)
	return mergeKBGroups(gitItems, taste), localWarnings
}

func (s *Service) aggregateKB(ctx context.Context, pid, q string) ([]ContextSnippet, []string) {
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
		items, err := client.ListSharedKB(ctx, q, "")
		return knowledgeSnippets(items, "shared_kb"), err
	})
	if pid != "" {
		fetch("project_kb", func(ctx context.Context) ([]ContextSnippet, error) {
			items, err := client.GetProjectKnowledge(ctx, pid, q)
			return knowledgeSnippets(items, "project_kb"), err
		})
	}
	fetch("rules", func(ctx context.Context) ([]ContextSnippet, error) {
		rules, err := client.ListRules(ctx)
		var items []ContextSnippet
		for _, r := range rules {
			if r.Enabled && textmatch.Score(q, r.Name, r.Description, r.Scope, r.Content) > 0 {
				items = append(items, ContextSnippet{ID: r.ID, Source: "rule", Category: firstNonEmptyStr(r.Scope, "rule"), Title: r.Name, Summary: r.Description, Content: firstNonEmptyStr(r.Content, r.Description)})
			}
		}
		return items, err
	})
	gitItems, taste, localWarnings := s.localKBParts(q)
	wg.Wait()
	// Merge in priority order regardless of network completion order.
	snippets := mergeKBGroups(gitItems, groups["rules"], groups["project_kb"], groups["shared_kb"], taste)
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

func knowledgeSnippets(items []SharedKBItem, source string) []ContextSnippet {
	now := time.Now().UTC()
	out := make([]ContextSnippet, 0, len(items))
	for _, it := range items {
		if isSharedKBItemInactive(it, now) {
			continue
		}
		category := it.SourceType
		if source == "project_kb" {
			category = firstNonEmptyStr(category, "project")
		}
		out = append(out, ContextSnippet{ID: it.ID, Source: source, Category: category, Title: it.Title, Summary: it.Summary, Content: firstNonEmptyStr(it.Content, it.Summary), Tags: it.Tags, Version: it.Version})
	}
	return out
}
