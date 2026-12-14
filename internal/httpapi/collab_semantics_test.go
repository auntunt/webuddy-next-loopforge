package httpapi

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agentflow/internal/builtinagent"
	"agentflow/internal/domain"
)

func collabOfflineServer(t *testing.T) http.Handler {
	t.Helper()
	return collabModelServer(t, &deps{kbBuiltinComplete: func(context.Context, builtinagent.CompletionRequest) builtinagent.CompletionResult {
		return builtinagent.CompletionResult{Error: "offline"}
	}})
}

func collabModelServer(t *testing.T, d *deps) http.Handler {
	t.Helper()
	t.Setenv("WEBUDDY_ORCHESTRATOR_API_KEY", "")
	t.Setenv("OPENAI_API_KEY", "")
	t.Setenv("WEBUDDY_TEAM_KB_DIR", t.TempDir())
	h, _ := collabServerWithDeps(t, d)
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

func TestCollabBuiltinCompletion(t *testing.T) {
	for _, tc := range []struct {
		name   string
		result builtinagent.CompletionResult
		mode   string
	}{
		{"success", builtinagent.CompletionResult{Text: "  模型回复  ", Model: "gateway-model"}, "llm"},
		{"error", builtinagent.CompletionResult{Text: "部分回复", Model: "failed-model", Error: "unavailable"}, "structured"},
		{"blank", builtinagent.CompletionResult{Text: " \n ", Model: "empty-model"}, "structured"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls []builtinagent.CompletionRequest
			d := &deps{}
			d.kbBuiltinComplete = func(_ context.Context, req builtinagent.CompletionRequest) builtinagent.CompletionResult {
				calls = append(calls, req)
				return tc.result
			}
			h := collabModelServer(t, d)
			const command = "若证据不足请明确写出缺什么，未经确认不要建议派发"
			o := collabDecode[struct {
				Mode, Model    string
				Fallback       bool
				FallbackReason string
				Entry          domain.CollabEntry
			}](t, collabRequest(t, h, "POST", "/api/collab/orchestrate", map[string]string{"command": command}, 200))
			p := collabDecode[struct {
				Mode, Model, PolishedPrompt string
				SavedPct                    *int
			}](t, collabRequest(t, h, "POST", "/api/collab/polish-prompt", map[string]any{"rawText": command, "totalKbCount": 100}, 200))
			if len(calls) != 2 || calls[0].SystemPrompt != masterOrchestratorSystemPrompt || calls[1].SystemPrompt != seamlessPolishSystemPrompt {
				t.Fatalf("unexpected requests: %+v", calls)
			}
			for i, req := range calls {
				want := []collabOverrideOptions{{maxTokens: 700, temperature: 0.3, timeout: 18 * time.Second}, {maxTokens: 450, temperature: 0.2, timeout: 10 * time.Second}}[i]
				if !strings.Contains(req.UserPrompt, command) || req.MaxTokens != want.maxTokens || req.Temperature != want.temperature || req.Timeout <= 0 || req.Timeout > want.timeout {
					t.Fatalf("unexpected request: %+v", req)
				}
			}
			if o.Mode != tc.mode || p.Mode != tc.mode {
				t.Fatalf("unexpected modes: %s, %s", o.Mode, p.Mode)
			}
			if tc.mode == "llm" {
				if o.Model != tc.result.Model || p.Model != tc.result.Model || o.Entry.BodyMarkdown != "模型回复" || p.PolishedPrompt != "模型回复" {
					t.Fatalf("unexpected completion: %+v %+v", o, p)
				}
			} else if !o.Fallback || o.FallbackReason == "" || o.Model != "" || p.Model != "" || !strings.Contains(o.Entry.BodyMarkdown, structuredNotice) || !strings.Contains(p.PolishedPrompt, command) || p.SavedPct == nil || *p.SavedPct != 0 {
				t.Fatalf("unexpected fallback: %+v %+v", o, p)
			}
		})
	}
}

type collabTestTransport func(*http.Request) (*http.Response, error)

func (f collabTestTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func TestCollabOverridePriority(t *testing.T) {
	calls := 0
	h := collabModelServer(t, &deps{kbBuiltinComplete: func(context.Context, builtinagent.CompletionRequest) builtinagent.CompletionResult {
		calls++
		return builtinagent.CompletionResult{Text: "内置回复", Model: "builtin"}
	}})
	original := http.DefaultClient
	t.Cleanup(func() { http.DefaultClient = original })
	var requests int
	http.DefaultClient = &http.Client{Transport: collabTestTransport(func(r *http.Request) (*http.Response, error) {
		requests++
		w := httptest.NewRecorder()
		switch r.Header.Get("Authorization") {
		case "Bearer primary":
			fmt.Fprint(w, `{"model":"override","choices":[{"message":{"content":"显式回复"}}]}`)
		case "Bearer secondary":
			w.WriteHeader(http.StatusServiceUnavailable)
		default:
			t.Error("unexpected authorization")
			w.WriteHeader(http.StatusUnauthorized)
		}
		return w.Result(), nil
	})}
	t.Setenv("WEBUDDY_ORCHESTRATOR_BASE_URL", "https://override.invalid/v1")
	t.Setenv("OPENAI_API_KEY", "secondary")
	for i, tc := range []struct {
		key, model, reply string
		wantCalls         int
	}{{"primary", "override", "显式回复", 0}, {"", "builtin", "内置回复", 1}} {
		t.Setenv("WEBUDDY_ORCHESTRATOR_API_KEY", tc.key)
		out := collabDecode[struct{ Mode, Model, PolishedPrompt string }](t, collabRequest(t, h, "POST", "/api/collab/polish-prompt", map[string]string{"rawText": "检查登录"}, 200))
		if out.Mode != "llm" || out.Model != tc.model || out.PolishedPrompt != tc.reply || calls != tc.wantCalls || requests != i+1 {
			t.Fatalf("unexpected override result: %+v, builtin calls=%d", out, calls)
		}
	}
}

func TestCollabPolishHonorsBudget(t *testing.T) {
	h := collabModelServer(t, &deps{kbBuiltinComplete: func(ctx context.Context, _ builtinagent.CompletionRequest) builtinagent.CompletionResult {
		<-ctx.Done()
		return builtinagent.CompletionResult{Error: "timeout"}
	}})
	start := time.Now()
	out := collabDecode[struct{ Mode, FallbackReason string }](t, collabRequest(t, h, "POST", "/api/collab/polish-prompt", map[string]string{"rawText": "检查登录"}, 200))
	if elapsed := time.Since(start); elapsed >= 11*time.Second || out.Mode != "structured" || out.FallbackReason != "timeout" {
		t.Fatalf("polish took %v: %+v", elapsed, out)
	}
}
