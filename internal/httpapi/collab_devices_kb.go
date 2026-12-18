package httpapi

import (
	"agentflow/internal/textmatch"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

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
	ID          string                        `json:"id"`
	Name        string                        `json:"name"`
	OS          string                        `json:"os"`
	Arch        string                        `json:"arch"`
	Status      string                        `json:"status"` // "online" | "offline" | "busy"
	Role        string                        `json:"role"`   // "hub" | "runner" | "companion"
	OwnerUserID int64                         `json:"ownerUserId,omitempty"`
	OwnerName   string                        `json:"ownerName,omitempty"`
	OwnedByMe   bool                          `json:"ownedByMe,omitempty"`
	CanDispatch bool                          `json:"canDispatch,omitempty"`
	Runtimes    []string                      `json:"runtimes,omitempty"`
	LastSeenAt  *time.Time                    `json:"lastSeenAt,omitempty"`
	Cells       map[string]collabBoundaryCell `json:"cells"`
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
			if online && r.LastSeenAt != nil && time.Since(*r.LastSeenAt) > runnerOfflineThreshold {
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
		ownOnlineCount := 0
		peerOnlineCount := 0
		dispatchableCount := 0
		actorUID := int64(0)
		isAdmin := false
		authReq := authRequired()
		if authReq {
			actorUID = h.actorUserID(c)
			isAdmin = h.isPlatformAdmin(c.Request)
		}
		if compDevices, err := h.repo.ListCollabDevices(); err == nil {
			for _, d := range compDevices {
				seen := d.LastSeenAt
				cells := map[string]collabBoundaryCell{
					"repo":        {State: "unknown", Explanation: "Companion 离线，待恢复后继续"},
					"human_kb":    {State: "conditional", Explanation: "按引用只读获取已批准规则"},
					"local_files": {State: "unknown", Explanation: "Companion 离线"},
					"external":    {State: "denied", Explanation: "外发动作默认禁止，需人工确认"},
				}
				if d.Status == "online" {
					cells["repo"] = collabBoundaryCell{State: "allowed", Explanation: "本机已绑定工作区可执行与验证"}
					cells["local_files"] = collabBoundaryCell{State: "conditional", Explanation: "仅限本机授权项目目录"}
				}
				// Unknown owner (OwnerUserID == 0) must never be claimed as "mine".
				ownedByMe := false
				canDispatch := false
				if !authReq {
					ownedByMe = true
					canDispatch = d.Status == "online"
				} else {
					ownedByMe = d.OwnerUserID > 0 && d.OwnerUserID == actorUID
					canDispatch = d.Status == "online" && (d.OwnerUserID == actorUID || d.OwnerUserID == 0 || isAdmin)
				}
				if d.Status == "online" {
					if ownedByMe {
						ownOnlineCount++
					} else {
						peerOnlineCount++
					}
					if canDispatch {
						dispatchableCount++
					}
				}
				rows = append(rows, collabDeviceRow{
					ID:          d.ID,
					Name:        nonEmptyStr(d.Name, d.ID),
					OS:          d.OS,
					Arch:        d.Arch,
					Status:      d.Status,
					Role:        "companion",
					OwnerUserID: d.OwnerUserID,
					OwnerName:   d.OwnerName,
					OwnedByMe:   ownedByMe,
					CanDispatch: canDispatch,
					Runtimes:    d.Tools,
					LastSeenAt:  &seen,
					Cells:       cells,
				})
			}
		}
		c.JSON(200, gin.H{
			"ok":                true,
			"columns":           defaultBoundaryColumns,
			"devices":           rows,
			"ownOnlineCount":    ownOnlineCount,
			"peerOnlineCount":   peerOnlineCount,
			"dispatchableCount": dispatchableCount,
			"updatedAt":         now.Format(time.RFC3339),
		})
		return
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
	if projectID != "" && !h.requireProjectReader(c, projectID) {
		return
	}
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
			if t.ProjectID != "" && !h.requireProjectReader(c, t.ProjectID) {
				return
			}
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

	type candidate struct {
		item            collabKBSearchItem
		score, priority int
	}
	var candidates []candidate
	addItem := func(item collabKBSearchItem, priority, score int) {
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
		candidates = append(candidates, candidate{item, score, priority})
	}
	// 1. Upstream Webuddy Human Knowledge Base (internal/knowledge)
	if h.knowSvc != nil && qLower != "" {
		if out, err := h.knowSvc.Search(ctx, projectID, query, nil); err == nil {
			totalIndexed += len(out.Result.Results)
			for _, hit := range out.Result.Results {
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
				}, 0, scoreTextMatch(qLower, hit.Title, hit.Path, hit.Snippet))
			}
		}
	}

	// 2. Local Team Git-MD KB directory (human-readable markdown docs + team rules)
	if root := resolveTeamKBDir(); root != "" {
		for _, doc := range teamKBDocs(root) {
			totalIndexed++
			rel, title, text := doc.rel, doc.title, doc.text
			score := scoreTextMatch(qLower, title, rel, text)
			if score == 0 {
				continue
			}
			kind := "human_doc"
			audience := "both"
			relLower := strings.ToLower(rel)
			if strings.Contains(relLower, "rule") || strings.Contains(relLower, "convention") || strings.Contains(title, "规范") || strings.Contains(title, "红线") {
				kind = "team_rule"
			}
			updated := doc.mod.UTC().Format(time.RFC3339)
			addItem(collabKBSearchItem{
				ID:        "local-kb:" + rel,
				Title:     title,
				Kind:      kind,
				Audience:  audience,
				Source:    "local-team-kb",
				Path:      filepath.ToSlash(rel),
				Snippet:   extractMatchSnippet(text, qLower, 150),
				Reason:    matchReasonLabel(kind, qLower),
				UpdatedAt: updated,
			}, 1, score)
		}
	}
	// 3. Search discussions too, but only inject confirmed material into prompts.
	if h.repo != nil {
		if topics, err := h.repo.ListCollabTopics(projectID); err == nil {
			var ids, discussionOnly []string
			visible := topics[:0]
			scores := make(map[string]int)
			for _, t := range topics {
				if t.ProjectID != "" && scope.canRead != nil && !scope.canRead(t.ProjectID) {
					continue
				}
				totalIndexed++
				if t.ID == scope.excludeTopic {
					continue
				}
				visible = append(visible, t)
				scores[t.ID] = scoreTextMatch(qLower, t.Title, t.DocMarkdown)
				if t.EntryCount == 0 {
					continue
				}
				if scores[t.ID] > 0 {
					ids = append(ids, t.ID)
				} else {
					discussionOnly = append(discussionOnly, t.ID)
				}
			}
			// Spend the consensus lookup budget on the strongest document matches first.
			sort.SliceStable(ids, func(i, j int) bool { return scores[ids[i]] > scores[ids[j]] })
			budget := 3 * limit
			if len(ids) > budget {
				ids = ids[:budget]
			}
			if len(discussionOnly) > 0 && len(ids) < budget {
				tokens := textmatch.Tokens(qLower)
				if len(tokens) == 0 {
					tokens = []string{qLower}
				}
				if hits, err := h.repo.CollabMatchingEntryTopics(discussionOnly, tokens, budget-len(ids)); err == nil {
					ids = append(ids, hits...)
				}
			}
			byTopic, entryErr := h.repo.CollabSearchEntries(ids)
			for _, t := range visible {
				entries, loaded := byTopic[t.ID]
				if t.EntryCount > 0 && (!loaded || entryErr != nil) {
					continue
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
				score := scores[t.ID]
				if scope.forPolish && decision >= 0 {
					// A decision can supersede the original proposal in the topic body.
					e := entries[decision]
					text = e.Summary + " " + e.BodyMarkdown
					score = max(score, scoreTextMatch(qLower, t.Title, text))
				} else if !scope.forPolish && qLower != "" {
					for i := len(entries) - 1; i >= 0; i-- {
						e := entries[i]
						body := stripLegacyPrivateNoteBody(e.BodyMarkdown)
						if scoreTextMatch(qLower, e.Summary, body) > 0 {
							text = e.Summary + " " + body
							score = max(score, scoreTextMatch(qLower, t.Title, text))
							break
						}
					}
				}
				if score == 0 {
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
				}, 2, score)
			}
		}
	}

	// 4. Webuddy Code Knowledge Graph (internal/webuddykb) when repoPath & query are provided
	if h.codeKB != nil && repoPath != "" && qLower != "" {
		result := make(chan json.RawMessage, 1)
		go func() {
			searchCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 20*time.Second)
			defer cancel()
			raw, err := h.codeKB.Search(searchCtx, repoPath, query, 3)
			if err != nil {
				raw = nil
			}
			result <- raw
		}()
		select {
		case raw := <-result:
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
					addItem(collabKBSearchItem{
						ID:       "code-kb:" + r.Path,
						Title:    nonEmptyStr(r.Title, filepath.Base(r.Path)),
						Kind:     "code_ref",
						Audience: "agent",
						Source:   "webuddy-code-kb",
						Path:     r.Path,
						Snippet:  truncateText(strings.TrimSpace(r.Snippet), 140),
						Reason:   "命中代码知识图谱",
					}, 3, scoreTextMatch(qLower, r.Title, r.Path, r.Snippet))
				}
			}
		case <-ctx.Done():
		case <-time.After(3 * time.Second):
		}
	}
	if repoPath != "" && qLower != "" {
		items, scanned := searchCollabFiles(ctx, repoPath, qLower)
		totalIndexed += scanned
		for _, item := range items {
			addItem(item, 4, scoreTextMatch(qLower, item.Title, item.Path, item.Snippet))
		}
	}
	sort.SliceStable(candidates, func(i, j int) bool {
		a, b := candidates[i], candidates[j]
		if a.score != b.score {
			return a.score > b.score
		}
		return a.priority < b.priority
	})
	for _, hit := range candidates {
		item := hit.item
		key := item.Source + "::" + item.Path
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		results = append(results, item)
		if len(results) == limit {
			break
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

func scoreTextMatch(q string, fields ...string) int { return textmatch.Score(q, fields...) }
func extractMatchSnippet(text, q string, maxRunes int) string {
	return textmatch.Snippet(text, q, maxRunes)
}

type teamKBDoc struct {
	mod              time.Time
	size             int64
	rel, title, text string
}

var teamKBCache struct {
	mu    sync.RWMutex
	files map[string]teamKBDoc
}

// Publish a complete snapshot so deleted documents disappear on the next walk.
func teamKBDocs(root string) []teamKBDoc {
	teamKBCache.mu.RLock()
	previous := teamKBCache.files
	teamKBCache.mu.RUnlock()
	next := make(map[string]teamKBDoc)
	var docs []teamKBDoc
	_ = filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if path != root && (strings.HasPrefix(d.Name(), ".") || d.Name() == "node_modules") {
				return filepath.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() || !strings.EqualFold(filepath.Ext(path), ".md") {
			return nil
		}
		info, err := d.Info()
		if err != nil || info.Size() > 1<<20 {
			return nil
		}
		doc, ok := previous[path]
		if !ok || doc.size != info.Size() || !doc.mod.Equal(info.ModTime()) {
			rel, err := filepath.Rel(root, path)
			if err != nil {
				return nil
			}
			raw, err := os.ReadFile(path)
			if err != nil {
				return nil
			}
			text := string(raw)
			doc = teamKBDoc{mod: info.ModTime(), size: info.Size(), rel: rel, title: extractMarkdownTitle(rel, text), text: text}
		}
		next[path] = doc
		docs = append(docs, doc)
		return nil
	})
	teamKBCache.mu.Lock()
	teamKBCache.files = next
	teamKBCache.mu.Unlock()
	return docs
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
