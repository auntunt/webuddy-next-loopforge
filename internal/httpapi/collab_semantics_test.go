package httpapi

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agentflow/internal/domain"
)

func collabOfflineServer(t *testing.T) http.Handler {
	t.Helper()
	t.Setenv("WEBUDDY_ORCHESTRATOR_API_KEY", "")
	t.Setenv("OPENAI_API_KEY", "")
	t.Setenv("WEBUDDY_TEAM_KB_DIR", t.TempDir())
	h, _ := collabTestServer(t)
	return h
}

func TestCollabSearchAndPolishConsensus(t *testing.T) {
	h := collabOfflineServer(t)
	create := func(title, status string) string {
		return collabDecode[domain.CollabTopic](t, collabRequest(t, h, "POST", "/api/collab/topics", map[string]string{"title": title, "status": status}, 201)).ID
	}
	id := create("登录当前议题", "active")
	add := func(stance, summary, body string) {
		collabRequest(t, h, "POST", "/api/collab/topics/"+id+"/entries", map[string]string{"kind": "debate_reply", "stance": stance, "summary": summary, "bodyMarkdown": body}, 201)
	}
	check := func(query, kind, reason string) {
		t.Helper()
		out := collabDecode[struct{ Items []collabKBSearchItem }](t, collabRequest(t, h, "POST", "/api/collab/kb/search", map[string]string{"query": query}, 200))
		if len(out.Items) != 1 || out.Items[0].Kind != kind || out.Items[0].Reason != reason || !strings.Contains(out.Items[0].Snippet, query) || strings.Contains(out.Items[0].Snippet, "�") {
			t.Fatalf("%s: %+v", query, out)
		}
	}
	type result struct {
		Mode, PolishedPrompt string
		KBHits               []string
		MatchedSources       []collabKBSearchItem
		SavedPct             int
	}
	polish := func(query string) result {
		return collabDecode[result](t, collabRequest(t, h, "POST", "/api/collab/polish-prompt", map[string]any{"rawText": query, "topicId": id, "totalKbCount": 100, "kbSnippets": []string{"伪造规范"}}, 200))
	}
	add("proposal", "路由提案", "方案")
	check("路由提案", "topic_draft", "讨论中（未拍板）")
	add("decision", "初次确认", "确认路由提案")
	check("路由提案", "topic_doc", "已确认共识")
	add("disagree", "会话失效风险", strings.Repeat("技术依据", 20)+" routes-state.js 登录后会覆盖状态")
	check("routes-state.js", "topic_draft", "存在分歧（未拍板）")
	check("会话失效风险", "topic_draft", "存在分歧（未拍板）")
	for range 5 {
		create("登录草稿", "draft")
	}
	for range 9 {
		add("agree", "后续讨论", "检查其他页面")
	}
	out := polish("登录")
	if out.Mode != "structured" || out.SavedPct != 0 || len(out.KBHits) != 0 || len(out.MatchedSources) != 0 || strings.Contains(out.PolishedPrompt, "按需命中规范") || !strings.Contains(out.PolishedPrompt, "会话失效风险") || !strings.Contains(out.PolishedPrompt, "routes-state.js") {
		t.Fatalf("%+v", out)
	}
	add("decision", "登录确认", "修复状态覆盖")
	check("登录确认", "topic_doc", "已确认共识")
	other := create("登录规则", "resolved")
	out = polish("登录")
	if len(out.KBHits) != 1 || len(out.MatchedSources) != 1 || out.MatchedSources[0].Path != other || out.SavedPct != 0 || !strings.Contains(out.PolishedPrompt, "按需命中规范：登录规则") {
		t.Fatalf("%+v", out)
	}
}

func TestCollabPolishSavedPct(t *testing.T) {
	for _, tc := range []struct {
		mode       string
		hits, want int
	}{{"llm", 0, 0}, {"structured", 0, 0}, {"structured", 1, 0}, {"llm", 1, 90}} {
		if got := polishSavedPct(tc.mode, tc.hits, 10); got != tc.want {
			t.Errorf("%+v got %d", tc, got)
		}
	}
}

func TestCollabStructuredOrchestrationAndCounts(t *testing.T) {
	h := collabOfflineServer(t)
	id := collabDecode[domain.CollabTopic](t, collabRequest(t, h, "POST", "/api/collab/topics", map[string]string{"title": "登录"}, 201)).ID
	base := "/api/collab/topics/" + id
	for i := 0; i < 2; i++ {
		if i == 1 {
			collabRequest(t, h, "POST", base+"/sources", map[string]string{"fileName": "source.txt", "contentBase64": "YWJj"}, 201)
			for _, stance := range []string{"disagree", "decision", "disagree"} {
				collabRequest(t, h, "POST", base+"/entries", map[string]string{"kind": "comment", "stance": stance, "bodyMarkdown": "检查状态"}, 201)
			}
		}
		before := time.Now().Local().Format("01-02 15:04")
		out := collabDecode[struct {
			Topic       domain.CollabTopic
			Entry       domain.CollabEntry
			Mode        string
			OpenDebates int
		}](t, collabRequest(t, h, "POST", "/api/collab/orchestrate", map[string]string{"topicId": id, "mode": "resolve_debate"}, 200))
		if out.Mode != "structured" || out.OpenDebates != i || out.Entry.Stance == "decision" || !strings.Contains(out.Entry.Summary, "未启用模型推理") || strings.Contains(out.Topic.DocMarkdown, "可放心派发") {
			t.Fatalf("%+v", out)
		}
		if !strings.Contains(out.Topic.DocMarkdown, before) && !strings.Contains(out.Topic.DocMarkdown, time.Now().Local().Format("01-02 15:04")) {
			t.Fatal(out.Topic.DocMarkdown)
		}
		for _, want := range []string{"（结构化整理 · 未启用模型推理）", "当前证据有限，请补充讨论或由负责人人工确认后再派发", fmt.Sprintf("讨论 %d 条", 3*i), fmt.Sprintf("未解决反对意见 %d 条", i), fmt.Sprintf("附件 %d 份", i)} {
			if !strings.Contains(out.Entry.BodyMarkdown, want) {
				t.Fatalf("missing %s in %s", want, out.Entry.BodyMarkdown)
			}
		}
		detail := collabDecode[struct {
			Topic   domain.CollabTopic
			Entries []domain.CollabEntry
			Sources []domain.CollabSource
		}](t, collabRequest(t, h, "GET", base, nil, 200))
		list := collabDecode[[]domain.CollabTopic](t, collabRequest(t, h, "GET", "/api/collab/topics", nil, 200))
		for _, topic := range []domain.CollabTopic{out.Topic, detail.Topic, list[0]} {
			if topic.EntryCount != int64(len(detail.Entries)) || topic.SourceCount != int64(len(detail.Sources)) || topic.EntryCount != int64(1+4*i) || topic.SourceCount != int64(i) {
				t.Fatalf("%+v", topic)
			}
		}
	}
}

func TestCollabLocalKBSearch(t *testing.T) {
	h := collabOfflineServer(t)
	root := t.TempDir()
	write := func(rel, text string) {
		name := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(name), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("docs/user/login.md", "# 登录指南")
	write("README.md", "登录说明")
	write("src/routes-state.js", strings.Repeat("前置内容", 100)+"\n登录失败请重试")
	write("src/binary.js", "登录\x00")
	write("src/large.ts", strings.Repeat("x", 32<<10)+"登录")
	for _, dir := range []string{".git", "node_modules", "dist"} {
		write(dir+"/ignored.js", "登录")
	}
	if err := os.Symlink(filepath.Join(root, "README.md"), filepath.Join(root, "link.js")); err != nil {
		t.Fatal(err)
	}
	search := func(query string) []collabKBSearchItem {
		return collabDecode[struct{ Items []collabKBSearchItem }](t, collabRequest(t, h, "POST", "/api/collab/kb/search", map[string]string{"repoPath": root, "query": query}, 200)).Items
	}
	items := search("登录")
	if len(items) != 3 {
		t.Fatalf("%+v", items)
	}
	for _, item := range items {
		want := map[string]string{"README.md": "human_doc", "docs/user/login.md": "human_doc", "src/routes-state.js": "code_ref"}
		if want[item.Path] != item.Kind || !strings.Contains(item.Snippet, "登录") {
			t.Fatalf("%+v", item)
		}
	}
	if items = search("routes-state.js"); len(items) != 1 || items[0].Path != "src/routes-state.js" {
		t.Fatalf("%+v", items)
	}
	for i := range 151 {
		write(fmt.Sprintf("a%03d.go", i), "budget")
	}
	hits, n := searchCollabFiles(t.Context(), root, "budget")
	if n != 150 || len(hits) > 150 || len(hits) == 0 {
		t.Fatalf("scanned %d, matched %d", n, len(hits))
	}
}
