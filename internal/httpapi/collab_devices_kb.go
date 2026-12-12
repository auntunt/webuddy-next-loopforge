package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"agentflow/internal/domain"
	"agentflow/internal/knowledge"
	"agentflow/internal/webuddykb"

	"github.com/gin-gonic/gin"
)

type collabBoundaryCell struct {
	State       string `json:"state"` // "allowed" | "conditional" | "denied" | "unknown"
	Explanation string `json:"explanation"`
}

type collabDeviceRow struct {
	ID         string                        `json:"id"`
	Name       string                        `json:"name"`
	OS         string                        `json:"os"`
	Arch       string                        `json:"arch"`
	Status     string                        `json:"status"` // "online" | "offline" | "busy"
	Role       string                        `json:"role"`   // "hub" | "runner"
	Runtimes   []string                      `json:"runtimes,omitempty"`
	LastSeenAt *time.Time                    `json:"lastSeenAt,omitempty"`
	Cells      map[string]collabBoundaryCell `json:"cells"`
}

type collabBoundaryColumn struct {
	ID       string `json:"id"`
	Label    string `json:"label"`
	External bool   `json:"external"`
}

type collabKBSearchItem struct {
	ID        string `json:"id"`
	Title     string `json:"title"`
	Kind      string `json:"kind"`     // "human_doc" | "team_rule" | "code_ref" | "topic_doc" | "topic_draft"
	Audience  string `json:"audience"` // "human" | "both" | "agent"
	Source    string `json:"source"`
	Path      string `json:"path"`
	Snippet   string `json:"snippet"`
	Reason    string `json:"reason"`
	UpdatedAt string `json:"updatedAt,omitempty"`
}

var defaultBoundaryColumns = []collabBoundaryColumn{
	{ID: "repo", Label: "代码仓库", External: false},
	{ID: "human_kb", Label: "人类知识库", External: false},
	{ID: "local_files", Label: "本地文件", External: false},
	{ID: "external", Label: "外发", External: true},
}

func (h *collabHandlers) devices(c *gin.Context) {
	now := time.Now().UTC()
	rows := make([]collabDeviceRow, 0, 8)

	// 1. Always include the live Webuddy Hub / Mac mini orchestration server itself.
	hubName := strings.TrimSpace(os.Getenv("WEBUDDY_HUB_DEVICE_NAME"))
	if hubName == "" {
		if hn, err := os.Hostname(); err == nil && strings.TrimSpace(hn) != "" {
			hubName = hn + "（总控与知识中枢）"
		} else {
			hubName = "Mac mini 总控中枢"
		}
	}
	rows = append(rows, collabDeviceRow{
		ID:         "webuddy-hub",
		Name:       hubName,
		OS:         "server",
		Arch:       "hub",
		Status:     "online",
		Role:       "hub",
		Runtimes:   []string{"总控整理", "无痕润色", "双栖知识库"},
		LastSeenAt: &now,
		Cells: map[string]collabBoundaryCell{
			"repo":        {State: "conditional", Explanation: "仅只读索引代码库与变更摘要"},
			"human_kb":    {State: "allowed", Explanation: "可读写团队人类知识文档与规范"},
			"local_files": {State: "denied", Explanation: "服务端不访问成员个人电脑文件"},
			"external":    {State: "denied", Explanation: "对外发送消息/邮件/发版默认禁止"},
		},
	})

	// 2. Append real registered CLI runners from the Webuddy runner registry.
	if h.repo != nil {
		runners := domain.PublicRunners(h.repo.Runners())
		for _, r := range runners {
			online := strings.EqualFold(strings.TrimSpace(r.Status), "online")
			if online && r.LastSeenAt != nil && time.Since(*r.LastSeenAt) > 5*time.Minute {
				online = false
			}
			status := "offline"
			if online {
				status = "online"
			}
			runtimes := make([]string, 0, len(r.Runtimes))
			for _, rt := range r.Runtimes {
				if strings.TrimSpace(rt.Provider) != "" {
					runtimes = append(runtimes, rt.Provider)
				}
			}
			cells := map[string]collabBoundaryCell{
				"repo":        {State: "unknown", Explanation: "设备离线，未获取当前授权"},
				"human_kb":    {State: "unknown", Explanation: "设备离线，未获取当前授权"},
				"local_files": {State: "unknown", Explanation: "设备离线，未获取当前授权"},
				"external":    {State: "denied", Explanation: "外发动作默认禁止，需人工确认"},
			}
			if online {
				cells["repo"] = collabBoundaryCell{State: "allowed", Explanation: "可在已绑定工作区读写代码与提交"}
				cells["human_kb"] = collabBoundaryCell{State: "conditional", Explanation: "按任务需求只读引用人类知识文档与规则"}
				cells["local_files"] = collabBoundaryCell{State: "conditional", Explanation: "仅限当前授权项目目录"}
			}
			rows = append(rows, collabDeviceRow{
				ID:         r.ID,
				Name:       r.Name,
				OS:         r.OS,
				Arch:       r.Arch,
				Status:     status,
				Role:       "runner",
				Runtimes:   runtimes,
				LastSeenAt: r.LastSeenAt,
				Cells:      cells,
			})
		}
	}

	c.JSON(200, gin.H{
		"ok":        true,
		"columns":   defaultBoundaryColumns,
		"devices":   rows,
		"updatedAt": now.Format(time.RFC3339),
	})
}

func (h *collabHandlers) kbSearch(c *gin.Context) {
	var in struct {
		Query     string `json:"query"`
		ProjectID string `json:"projectId"`
		RepoPath  string `json:"repoPath"`
		Limit     int    `json:"limit"`
	}
	if err := c.ShouldBindJSON(&in); err != nil {
		collabError(c, 400, err)
		return
	}
	limit := in.Limit
	if limit <= 0 || limit > 20 {
		limit = 10
	}
	projectID, repoPath := strings.TrimSpace(in.ProjectID), strings.TrimSpace(in.RepoPath)
	if projectID != "" && !h.requireProjectReader(c, projectID) {
		return
	}
	if repoPath != "" && authRequired() {
		kb := webuddyKBHandlers{deps: h.deps}
		var ok bool
		repoPath, ok = kb.resolveAuthorizedKBRepo(c, repoPath, false)
		if !ok {
			return
		}
	}
	items, totalIndexed := h.searchDualKB(c.Request.Context(), strings.TrimSpace(in.Query), projectID, repoPath, limit, h.collabSearchScope(c))
	c.JSON(200, gin.H{
		"ok":           true,
		"query":        strings.TrimSpace(in.Query),
		"items":        items,
		"totalIndexed": totalIndexed,
	})
}

func (h *collabHandlers) kbDocument(c *gin.Context) {
	source := strings.TrimSpace(c.Query("source"))
	docPath := strings.TrimSpace(c.Query("path"))
	projectID := strings.TrimSpace(c.Query("projectId"))
	if docPath == "" {
		collabError(c, 400, fmt.Errorf("path is required"))
		return
	}

	// 1. Local team KB markdown file (human-readable docs & team rules)
	if source == "local-team-kb" {
		root := resolveTeamKBDir()
		if root == "" {
			collabError(c, 404, fmt.Errorf("team knowledge directory is not configured"))
			return
		}
		cleanRel := filepath.Clean(strings.TrimPrefix(docPath, "/"))
		if strings.HasPrefix(cleanRel, "..") || filepath.IsAbs(cleanRel) {
			collabError(c, 400, fmt.Errorf("invalid document path"))
			return
		}
		absPath := filepath.Join(root, cleanRel)
		raw, err := os.ReadFile(absPath)
		if err != nil {
			collabError(c, 404, fmt.Errorf("document not found"))
			return
		}
		content := string(raw)
		if len(content) > 64*1024 {
			content = content[:64*1024] + "\n\n...(内容过长已截断)"
		}
		c.JSON(200, gin.H{
			"ok":      true,
			"source":  source,
			"path":    cleanRel,
			"title":   extractMarkdownTitle(cleanRel, content),
			"content": content,
		})
		return
	}

	// 2. Topic consensus document
	if source == "collab-topic" && h.repo != nil {
		if t, ok, err := h.repo.GetCollabTopic(docPath); err == nil && ok {
			c.JSON(200, gin.H{
				"ok":      true,
				"source":  source,
				"path":    docPath,
				"title":   t.Title,
				"content": t.DocMarkdown,
			})
			return
		}
	}

	// 3. Upstream knowledge service (Git-MD / Feishu / Team Knowledge)
	if h.knowSvc != nil {
		doc, err := h.knowSvc.Document(c.Request.Context(), projectID, source, docPath, 1, 400)
		if err == nil {
			lines := make([]string, 0, len(doc.Lines))
			for _, ln := range doc.Lines {
				lines = append(lines, ln.Text)
			}
			content := strings.Join(lines, "\n")
			c.JSON(200, gin.H{
				"ok":      true,
				"source":  doc.Source,
				"path":    doc.Path,
				"title":   extractMarkdownTitle(doc.Path, content),
				"content": content,
			})
			return
		}
	}

	collabError(c, 404, fmt.Errorf("document not found"))
}

type collabKBScope struct {
	canRead      func(string) bool
	forPolish    bool
	excludeTopic string
}

func (h *collabHandlers) collabSearchScope(c *gin.Context) collabKBScope {
	var scope collabKBScope
	if u, ok := h.requestUser(c.Request, true); authRequired() && ok && !h.isPlatformAdmin(c.Request) {
		access := make(map[string]bool)
		scope.canRead = func(id string) bool {
			if _, checked := access[id]; !checked {
				access[id] = h.projectMemberReads(id, u.ID)
			}
			return access[id]
		}
	}
	return scope
}

// searchDualKB queries BOTH human-readable knowledge (Git-MD docs, product/design/meeting notes,
// team rules, topic consensus docs) AND code knowledge graph when available.
func (h *collabHandlers) searchDualKB(ctx context.Context, query, projectID, repoPath string, limit int, scopes ...collabKBScope) ([]collabKBSearchItem, int) {
	var scope collabKBScope
	if len(scopes) > 0 {
		scope = scopes[0]
	}
	if limit <= 0 {
		limit = 8
	}
	results := make([]collabKBSearchItem, 0, limit)
	seen := make(map[string]struct{})
	totalIndexed := 0
	qLower := strings.ToLower(strings.TrimSpace(query))

	addItem := func(item collabKBSearchItem) {
		if scope.forPolish {
			switch item.Kind {
			case "human_doc", "team_rule", "code_ref", "topic_doc":
			default:
				return
			}
			if item.Source == "collab-topic" && (item.Path == scope.excludeTopic || item.Kind != "topic_doc") {
				return
			}
		}
		key := item.Source + "::" + item.Path
		if _, dup := seen[key]; dup {
			return
		}
		seen[key] = struct{}{}
		results = append(results, item)
	}

	// 1. Upstream Webuddy Human Knowledge Base (internal/knowledge)
	if h.knowSvc != nil && qLower != "" {
		if out, err := h.knowSvc.Search(ctx, projectID, query, nil); err == nil {
			totalIndexed += len(out.Result.Results)
			for _, hit := range out.Result.Results {
				if len(results) >= limit {
					break
				}
				kind := "human_doc"
				audience := "both"
				if strings.Contains(strings.ToLower(hit.Path), "rule") || strings.Contains(hit.Title, "规范") || strings.Contains(hit.Title, "规则") {
					kind = "team_rule"
				}
				addItem(collabKBSearchItem{
					ID:       "know:" + hit.Source + ":" + hit.Path,
					Title:    nonEmptyStr(hit.Title, filepath.Base(hit.Path)),
					Kind:     kind,
					Audience: audience,
					Source:   hit.Source,
					Path:     hit.Path,
					Snippet:  truncateText(strings.TrimSpace(hit.Snippet), 160),
					Reason:   "命中团队人类知识库",
				})
			}
		}
	}

	// 2. Local Team Git-MD KB directory (human-readable markdown docs + team rules)
	if root := resolveTeamKBDir(); root != "" {
		type scoredDoc struct {
			item  collabKBSearchItem
			score int
		}
		var scored []scoredDoc
		_ = filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if d.IsDir() {
				if strings.HasPrefix(d.Name(), ".") || d.Name() == "node_modules" {
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(strings.ToLower(d.Name()), ".md") {
				return nil
			}
			totalIndexed++
			rel, err := filepath.Rel(root, p)
			if err != nil {
				return nil
			}
			raw, err := os.ReadFile(p)
			if err != nil {
				return nil
			}
			text := string(raw)
			title := extractMarkdownTitle(rel, text)
			score := scoreTextMatch(qLower, title, rel, text)
			if qLower != "" && score == 0 {
				return nil
			}
			kind := "human_doc"
			audience := "both"
			relLower := strings.ToLower(rel)
			if strings.Contains(relLower, "rule") || strings.Contains(relLower, "convention") || strings.Contains(title, "规范") || strings.Contains(title, "红线") {
				kind = "team_rule"
			}
			info, _ := d.Info()
			updated := ""
			if info != nil {
				updated = info.ModTime().UTC().Format(time.RFC3339)
			}
			scored = append(scored, scoredDoc{
				score: score,
				item: collabKBSearchItem{
					ID:        "local-kb:" + rel,
					Title:     title,
					Kind:      kind,
					Audience:  audience,
					Source:    "local-team-kb",
					Path:      filepath.ToSlash(rel),
					Snippet:   extractMatchSnippet(text, qLower, 150),
					Reason:    matchReasonLabel(kind, qLower),
					UpdatedAt: updated,
				},
			})
			return nil
		})
		sort.Slice(scored, func(i, j int) bool { return scored[i].score > scored[j].score })
		for _, s := range scored {
			if len(results) >= limit {
				break
			}
			addItem(s.item)
		}
	}

	// 3. Search discussions too, but only inject confirmed material into prompts.
	if h.repo != nil {
		if topics, err := h.repo.ListCollabTopics(projectID); err == nil {
			for _, t := range topics {
				if t.ProjectID != "" && scope.canRead != nil && !scope.canRead(t.ProjectID) {
					continue
				}
				totalIndexed++
				if len(results) >= limit || t.ID == scope.excludeTopic {
					continue
				}
				var entries []domain.CollabEntry
				if t.EntryCount > 0 {
					entries, err = h.repo.ListCollabEntries(t.ID)
					if err != nil {
						continue
					}
				}
				decision, open := collabConsensus(t, entries)
				kind, reason := "topic_draft", "讨论中（未拍板）"
				switch {
				case len(open) > 0:
					reason = "存在分歧（未拍板）"
				case t.Status == "resolved" || decision >= 0:
					kind, reason = "topic_doc", "已确认共识"
				}
				text := t.DocMarkdown
				matched := scoreTextMatch(qLower, t.Title, text) > 0
				if scope.forPolish && decision >= 0 {
					// A decision can supersede the original proposal in the topic body.
					e := entries[decision]
					text = e.Summary + " " + e.BodyMarkdown
					matched = matched || scoreTextMatch(qLower, text) > 0
				} else if !scope.forPolish && qLower != "" {
					for i := len(entries) - 1; i >= 0; i-- {
						e := entries[i]
						if scoreTextMatch(qLower, e.Summary, e.BodyMarkdown) > 0 {
							text = e.Summary + " " + e.BodyMarkdown
							matched = true
							break
						}
					}
				}
				if !matched {
					continue
				}
				addItem(collabKBSearchItem{
					ID:        "topic:" + t.ID,
					Title:     t.Title,
					Kind:      kind,
					Audience:  "both",
					Source:    "collab-topic",
					Path:      t.ID,
					Snippet:   extractMatchSnippet(text, qLower, 140),
					Reason:    reason,
					UpdatedAt: t.UpdatedAt.UTC().Format(time.RFC3339),
				})
			}
		}
	}

	// 4. Webuddy Code Knowledge Graph (internal/webuddykb) when repoPath & query are provided
	beforeCode := len(results)
	if h.codeKB != nil && repoPath != "" && qLower != "" && len(results) < limit {
		if raw, err := h.codeKB.Search(ctx, repoPath, query, 3); err == nil && len(raw) > 0 {
			var parsed struct {
				Results []struct {
					Path    string `json:"path"`
					Title   string `json:"title"`
					Snippet string `json:"snippet"`
				} `json:"results"`
			}
			if json.Unmarshal(raw, &parsed) == nil {
				totalIndexed += len(parsed.Results)
				for _, r := range parsed.Results {
					if len(results) >= limit {
						break
					}
					addItem(collabKBSearchItem{
						ID:       "code-kb:" + r.Path,
						Title:    nonEmptyStr(r.Title, filepath.Base(r.Path)),
						Kind:     "code_ref",
						Audience: "agent",
						Source:   "webuddy-code-kb",
						Path:     r.Path,
						Snippet:  truncateText(strings.TrimSpace(r.Snippet), 140),
						Reason:   "命中代码知识图谱",
					})
				}
			}
		}
	}

	if repoPath != "" && qLower != "" && len(results) == beforeCode && len(results) < limit {
		items, scanned := searchCollabFiles(ctx, repoPath, qLower)
		totalIndexed += scanned
		for _, item := range items {
			if len(results) >= limit {
				break
			}
			addItem(item)
		}
	}
	return results, totalIndexed
}

func resolveTeamKBDir() string {
	candidates := []string{
		strings.TrimSpace(os.Getenv("WEBUDDY_TEAM_KB_DIR")),
		strings.TrimSpace(os.Getenv("AGENTFLOW_TEAM_KB_DIR")),
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		candidates = append(candidates,
			filepath.Join(home, "webuddy-team-kb"),
			filepath.Join(home, ".webuddy", "team-kb"),
		)
	}
	for _, dir := range candidates {
		if dir == "" {
			continue
		}
		if st, err := os.Stat(dir); err == nil && st.IsDir() {
			return dir
		}
	}
	return ""
}

func extractMarkdownTitle(relPath, content string) string {
	for _, line := range strings.Split(content, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "# ") {
			return strings.TrimSpace(strings.TrimPrefix(trimmed, "# "))
		}
	}
	base := filepath.Base(relPath)
	return strings.TrimSuffix(base, filepath.Ext(base))
}

func scoreTextMatch(qLower string, fields ...string) int {
	if qLower == "" {
		return 1
	}
	tokens := strings.Fields(qLower)
	if len(tokens) == 0 {
		tokens = []string{qLower}
	}
	score := 0
	for idx, field := range fields {
		fLower := strings.ToLower(field)
		weight := 1
		if idx == 0 {
			weight = 3
		}
		if strings.Contains(fLower, qLower) {
			score += 4 * weight
		}
		for _, tok := range tokens {
			if len([]rune(tok)) >= 2 && strings.Contains(fLower, tok) {
				score += weight
			}
		}
	}
	return score
}

func extractMatchSnippet(text, qLower string, maxRunes int) string {
	cleaned := strings.Join(strings.Fields(text), " ")
	if cleaned == "" {
		return ""
	}
	if qLower != "" {
		lower := strings.ToLower(cleaned)
		idx := strings.Index(lower, qLower)
		if idx < 0 {
			for _, token := range strings.Fields(qLower) {
				if utf8.RuneCountInString(token) >= 2 {
					idx = strings.Index(lower, token)
					if idx >= 0 {
						break
					}
				}
			}
		}
		if idx > 0 {
			start := utf8.RuneCountInString(lower[:idx]) - 24
			if start > 0 {
				cleaned = "…" + string([]rune(cleaned)[start:])
			}
		}
	}
	return truncateText(cleaned, maxRunes)
}

func matchReasonLabel(kind, qLower string) string {
	if qLower == "" {
		if kind == "team_rule" {
			return "团队规范文档"
		}
		return "团队人类知识文档"
	}
	if kind == "team_rule" {
		return "按需命中团队规范"
	}
	return "按需命中人类知识文档"
}

func nonEmptyStr(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return strings.TrimSpace(a)
	}
	return strings.TrimSpace(b)
}

// Keep explicit references to imported packages so service types remain wired.
var (
	_ *knowledge.Service
	_ *webuddykb.Service
)
