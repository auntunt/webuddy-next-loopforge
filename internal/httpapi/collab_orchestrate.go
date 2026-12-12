package httpapi

import (
	"agentflow/internal/domain"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

const masterOrchestratorSystemPrompt = `你是团队无限画布上的「服务器总控 AI (Master Orchestrator)」。
服务对象是同时使用各自本地 AI（Codex / Claude / Gemini）的跨职能团队（工程师 + 产品/设计/非代码同事）。
核心职责：
1. 绝不输出晦涩内部黑话，全部用简洁清晰的大白话表达。
2. 综合主控指令、团队成员的发言、本地 LLM 会话结论以及盖楼争论（赞成/反对/追问/新方案），提炼成清晰的「最新共识更新」。
3. 明确指出当前存在的分歧焦点（如果有反对意见），给出 1-2 个可拍板建议，并提醒各成员并行边界防止改重。
请严格用中文 Markdown 输出 3 个短小节：
### 最新共识更新
（2-4 条要点）
### 分歧与防撞车提醒
（如有反对意见或并行重叠则点明，证据不足时明确说明，禁止推断并行边界清晰）
### 建议下一步
（1-2 条直接可执行的动作）`

type collabOrchestrateInput struct {
	TopicID       string `json:"topicId"`
	Command       string `json:"command"`
	Mode          string `json:"mode"` // synthesize | resolve_debate
	TargetEntryID string `json:"targetEntryId"`
}

func (h *collabHandlers) orchestrate(c *gin.Context) {
	var in collabOrchestrateInput
	if err := c.ShouldBindJSON(&in); err != nil {
		collabError(c, 400, err)
		return
	}
	cmd := strings.TrimSpace(in.Command)
	actor := h.actor(c)
	if actor == "" {
		actor = "主控成员"
	}

	var t domain.CollabTopic
	if strings.TrimSpace(in.TopicID) != "" {
		var ok bool
		var err error
		t, ok, err = h.repo.GetCollabTopic(in.TopicID)
		if err != nil {
			collabError(c, 500, err)
			return
		}
		if !ok {
			collabError(c, 404, fmt.Errorf("topic not found"))
			return
		}
	} else {
		topics, err := h.repo.ListCollabTopics("")
		if err != nil {
			collabError(c, 500, err)
			return
		}
		if len(topics) > 0 {
			t = topics[len(topics)-1]
			for i := len(topics) - 1; i >= 0; i-- {
				if topics[i].Status == "active" {
					t = topics[i]
					break
				}
			}
		} else {
			title := cmd
			if len([]rune(title)) > 28 {
				title = string([]rune(title)[:28])
			}
			if title == "" {
				title = "团队协作画布共识"
			}
			var err error
			newID := "ct_" + uuid.NewString()
			t, err = h.repo.CreateCollabTopic(domain.CollabTopic{
				ID:          newID,
				Slug:        newID,
				DocRepoPath: ".webuddy/topics/" + newID + "/doc.md",
				Title:       title,
				Status:      "active",
				DocMarkdown: cmd,
				CreatedBy:   actor,
				UpdatedBy:   actor,
			})
			if err != nil {
				collabError(c, 500, err)
				return
			}
		}
	}

	entries, err := h.repo.ListCollabEntries(t.ID)
	if err != nil {
		collabError(c, 500, err)
		return
	}
	sources, err := h.repo.ListCollabSources(t.ID)
	if err != nil {
		collabError(c, 500, err)
		return
	}

	_, disagreements := collabConsensus(t, entries)
	orchestratorBody, usedMode := callMasterOrchestratorLLM(c.Request.Context(), t, cmd, entries, sources)
	if strings.TrimSpace(orchestratorBody) == "" {
		usedMode = "structured"
		orchestratorBody = buildStructuredOrchestration(entries, disagreements, sources)
	}

	// Append synthesized update cleanly to the topic consensus doc when command is provided
	stamp := time.Now().Local().Format("01-02 15:04")
	var docBuilder strings.Builder
	docBuilder.WriteString(strings.TrimSpace(t.DocMarkdown))
	if docBuilder.Len() > 0 {
		docBuilder.WriteString("\n\n---\n\n")
	}
	if cmd != "" {
		fmt.Fprintf(&docBuilder, "## 总控 AI 统筹更新（%s · %s 发起）\n> 主控指令：%s\n\n%s", stamp, actor, cmd, orchestratorBody)
	} else {
		fmt.Fprintf(&docBuilder, "## 总控 AI 统筹更新（%s）\n\n%s", stamp, orchestratorBody)
	}
	t.DocMarkdown = docBuilder.String()
	t.UpdatedBy = "服务器总控 AI"
	t, err = h.repo.UpdateCollabTopic(t)
	if err != nil {
		collabError(c, 500, err)
		return
	}

	summaryTitle := "总控 AI 已完成最新统筹整理"
	if usedMode == "structured" {
		summaryTitle = "讨论汇总" + structuredNotice
	} else if in.Mode == "resolve_debate" {
		summaryTitle = "总控 AI 已完成分歧盖楼定案"
	} else if cmd != "" {
		runes := []rune(cmd)
		if len(runes) > 26 {
			summaryTitle = "总控统筹：" + string(runes[:26]) + "…"
		} else {
			summaryTitle = "总控统筹：" + cmd
		}
	}

	stance := ""
	if usedMode == "llm" && in.Mode == "resolve_debate" {
		stance = "decision"
	}
	entry, err := h.repo.CreateCollabEntry(domain.CollabEntry{
		ID:            "ce_" + uuid.NewString(),
		TopicID:       t.ID,
		ParentEntryID: strings.TrimSpace(in.TargetEntryID),
		Stance:        stance,
		Kind:          "orchestrator_note",
		AuthorName:    "服务器总控 AI",
		AuthorKind:    "ai",
		AgentName:     "Master Orchestrator",
		Summary:       summaryTitle,
		BodyMarkdown:  orchestratorBody,
		Items:         []domain.CollabAuditItem{},
	})
	if err != nil {
		collabError(c, 500, err)
		return
	}

	// The model call can take seconds. Include concurrent changes and the new note.
	entries, err = h.repo.ListCollabEntries(t.ID)
	if err != nil {
		collabError(c, 500, err)
		return
	}
	sources, err = h.repo.ListCollabSources(t.ID)
	if err != nil {
		collabError(c, 500, err)
		return
	}
	t.EntryCount = int64(len(entries))
	t.SourceCount = int64(len(sources))
	_, disagreements = collabConsensus(t, entries)
	c.JSON(200, gin.H{
		"ok":          true,
		"mode":        usedMode,
		"topic":       t,
		"entry":       entry,
		"openDebates": len(disagreements),
	})
}

func callMasterOrchestratorLLM(
	ctx context.Context,
	topic domain.CollabTopic,
	command string,
	entries []domain.CollabEntry,
	sources []domain.CollabSource,
) (string, string) {
	apiKey := strings.TrimSpace(os.Getenv("WEBUDDY_ORCHESTRATOR_API_KEY"))
	if apiKey == "" {
		apiKey = strings.TrimSpace(os.Getenv("OPENAI_API_KEY"))
	}
	if apiKey == "" {
		return "", "structured"
	}
	baseURL := strings.TrimSpace(os.Getenv("WEBUDDY_ORCHESTRATOR_BASE_URL"))
	if baseURL == "" {
		baseURL = strings.TrimSpace(os.Getenv("OPENAI_BASE_URL"))
	}
	if baseURL == "" {
		baseURL = "https://api.openai.com/v1"
	}
	model := strings.TrimSpace(os.Getenv("WEBUDDY_ORCHESTRATOR_MODEL"))
	if model == "" {
		model = "gpt-4o-mini"
	}

	var userPrompt strings.Builder
	fmt.Fprintf(&userPrompt, "当前议题：%s\n议题文档：\n%s\n\n", topic.Title, truncateText(topic.DocMarkdown, 1200))
	if command != "" {
		fmt.Fprintf(&userPrompt, "主控最新指令：%s\n\n", command)
	}
	if len(sources) > 0 {
		fmt.Fprintf(&userPrompt, "关联截图/素材：%d 份\n", len(sources))
	}
	userPrompt.WriteString("近期成员发言、本地 LLM 会话与盖楼争论：\n")
	start := 0
	if len(entries) > 12 {
		start = len(entries) - 12
	}
	for _, e := range entries[start:] {
		fmt.Fprintf(&userPrompt, "- [%s | %s | 立场:%s] %s: %s\n", e.Kind, e.AuthorName, e.Stance, e.Summary, truncateText(e.BodyMarkdown, 260))
	}

	reqBody, _ := json.Marshal(map[string]any{
		"model": model,
		"messages": []map[string]string{
			{"role": "system", "content": masterOrchestratorSystemPrompt},
			{"role": "user", "content": userPrompt.String()},
		},
		"temperature": 0.3,
		"max_tokens":  700,
	})
	reqCtx, cancel := context.WithTimeout(ctx, 18*time.Second)
	defer cancel()
	httpReq, err := http.NewRequestWithContext(reqCtx, http.MethodPost, strings.TrimRight(baseURL, "/")+"/chat/completions", bytes.NewReader(reqBody))
	if err != nil {
		return "", "structured"
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Authorization", "Bearer "+apiKey)

	resp, err := http.DefaultClient.Do(httpReq)
	if err != nil {
		return "", "structured"
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", "structured"
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 256*1024))
	if err != nil {
		return "", "structured"
	}
	var parsed struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil || len(parsed.Choices) == 0 {
		return "", "structured"
	}
	return strings.TrimSpace(parsed.Choices[0].Message.Content), "llm"
}

const structuredNotice = "（结构化整理 · 未启用模型推理）"

func buildStructuredOrchestration(entries, disagreements []domain.CollabEntry, sources []domain.CollabSource) string {
	var b strings.Builder
	discussions := 0
	for _, e := range entries {
		if e.Kind == "comment" || e.Kind == "debate_reply" {
			discussions++
		}
	}
	fmt.Fprintf(&b, "### 讨论汇总%s\n- 讨论 %d 条\n- 未解决反对意见 %d 条\n- 附件 %d 份\n", structuredNotice, discussions, len(disagreements), len(sources))
	for _, e := range disagreements {
		fmt.Fprintf(&b, "  - %s：%s\n", e.AuthorName, truncateText(e.Summary+" "+e.BodyMarkdown, 260))
	}
	b.WriteString("\n当前证据有限，请补充讨论或由负责人人工确认后再派发。\n")
	return b.String()
}

func truncateText(s string, maxRunes int) string {
	s = strings.TrimSpace(strings.ReplaceAll(s, "\n", " "))
	r := []rune(s)
	if len(r) <= maxRunes {
		return s
	}
	return string(r[:maxRunes]) + "…"
}
