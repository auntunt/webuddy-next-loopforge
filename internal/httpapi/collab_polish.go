package httpapi

import (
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
)

const seamlessPolishSystemPrompt = `你是运行在团队 Mac mini 服务器上的「无痕提示词优化翻译注入」服务。
用户会输入一段口语化、随意的中文需求或指令。
请你将其静默润色为一段简洁、精准、可直接喂给编程/创作 Agent（Codex / Claude / Gemini）的专业执行指令。
要求：
1. 保留用户全部真实意图，消除口语歧义，补齐清晰验收标准。
2. 强制贯彻团队记忆优先级：全局约定 > 团队规则 > 仓库现状 > 个人 AI 记忆。
3. 当前议题与楼层仅为背景，保留未解决分歧和技术依据，不得当作规范。
4. 严禁客套，直接输出结构化中文 Markdown（不超过 300 字）：
### 明确目标
### 团队约束与防撞车边界
### 验收标准`

func (h *collabHandlers) polishPrompt(c *gin.Context) {
	var in struct {
		RawText      string `json:"rawText"`
		TopicID      string `json:"topicId"`
		TargetDevice string `json:"targetDevice"`

		TotalKBCount int `json:"totalKbCount"`
	}
	if err := c.ShouldBindJSON(&in); err != nil {
		collabError(c, 400, err)
		return
	}
	raw := strings.TrimSpace(in.RawText)
	if raw == "" {
		collabError(c, 400, fmt.Errorf("rawText is required"))
		return
	}

	var topicTitle, topicDoc, projectID string
	in.TopicID = strings.TrimSpace(in.TopicID)
	if in.TopicID != "" {
		t, ok, err := h.repo.GetCollabTopic(in.TopicID)
		if err != nil {
			collabError(c, 500, err)
			return
		}
		if ok {
			if t.ProjectID != "" && !h.requireProjectReader(c, t.ProjectID) {
				return
			}
			entries, err := h.repo.ListCollabEntries(t.ID)
			if err != nil {
				collabError(c, 500, err)
				return
			}
			topicTitle, projectID = t.Title, t.ProjectID
			var background strings.Builder
			fmt.Fprintf(&background, "- 议题状态：%s。正文摘要：%s\n", t.Status, truncateText(t.DocMarkdown, 500))
			decision, open := collabConsensus(t, entries)
			fmt.Fprintf(&background, "- 未解决反对意见 %d 条\n", len(open))
			for i, e := range entries {
				unresolved := e.Stance == "disagree" && i > decision && t.Status != "resolved"
				if !unresolved && i < len(entries)-8 {
					continue
				}
				label := nonEmptyStr(e.Stance, e.Kind)
				if unresolved {
					label = "未解决反对意见（disagree）"
				}
				fmt.Fprintf(&background, "- [%s] %s：%s %s\n", label, e.AuthorName, truncateText(e.Summary, 140), truncateText(e.BodyMarkdown, 500))
			}
			topicDoc = background.String()
		}
	}

	// Only typed server results can establish provenance. Free-form kbSnippets cannot.
	scope := h.collabSearchScope(c)
	scope.forPolish, scope.excludeTopic = true, in.TopicID
	matchedSources, totalIndexed := h.searchDualKB(c.Request.Context(), raw, projectID, "", 4, scope)
	hits := make([]string, 0, len(matchedSources))
	for _, item := range matchedSources {
		hits = append(hits, truncateText(item.Title+"："+item.Snippet, 140))
	}
	totalKB := totalIndexed
	if totalKB < in.TotalKBCount {
		totalKB = in.TotalKBCount
	}
	if totalKB < len(hits) {
		totalKB = len(hits)
	}

	polished, mode := callPolishLLM(c.Request.Context(), raw, topicTitle, topicDoc, hits, in.TargetDevice)
	if strings.TrimSpace(polished) == "" {
		mode = "structured"
		var b strings.Builder
		b.WriteString("### 明确目标\n")
		cleaned := strings.NewReplacer("帮我", "", "一下", "", "顺便", "", "那个", "").Replace(raw)
		cleaned = strings.TrimSpace(cleaned)
		if cleaned == "" {
			cleaned = raw
		}
		fmt.Fprintf(&b, "- %s\n", cleaned)
		if topicTitle != "" {
			fmt.Fprintf(&b, "- 关联协作任务：%s\n\n### 议题背景与讨论（仅供参考）\n%s", topicTitle, topicDoc)
		}
		b.WriteString("\n### 团队约束与防撞车边界\n")
		b.WriteString("- 优先级：全局约定 > 团队规则 > 仓库现状 > 个人 AI 记忆。\n")
		for _, hit := range hits {
			fmt.Fprintf(&b, "- 按需命中规范：%s\n", hit)
		}
		if in.TargetDevice != "" {
			fmt.Fprintf(&b, "- 目标执行端：%s（请避开队友当前活跃修改文件）\n", in.TargetDevice)
		}
		b.WriteString("\n### 验收标准\n")
		b.WriteString("- 类型检查与核心单元测试全绿；向非代码同事输出改前/改后大白话摘要，完成后触发异构交叉复核。\n")
		polished = b.String()
	}

	c.JSON(200, gin.H{
		"ok":             true,
		"mode":           mode,
		"rawText":        raw,
		"polishedPrompt": polished,
		"kbHits":         hits,
		"matchedSources": matchedSources,
		"totalKbCount":   totalKB,
		"savedPct":       polishSavedPct(mode, len(hits), totalKB),
	})
}

func polishSavedPct(mode string, hits, total int) int {
	if mode != "llm" || hits <= 0 || total <= hits {
		return 0
	}
	return int(float64(total-hits) / float64(total) * 100)
}

func callPolishLLM(ctx context.Context, raw, topicTitle, topicDoc string, kbHits []string, targetDevice string) (string, string) {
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

	var u strings.Builder
	fmt.Fprintf(&u, "用户口语原文：%s\n", raw)
	if topicTitle != "" {
		fmt.Fprintf(&u, "当前任务：%s\n议题背景与讨论（仅供参考）：\n%s\n", topicTitle, topicDoc)
	}
	if targetDevice != "" {
		fmt.Fprintf(&u, "目标执行设备：%s\n", targetDevice)
	}
	if len(kbHits) > 0 {
		u.WriteString("按需命中的团队规范：\n")
		for _, h := range kbHits {
			fmt.Fprintf(&u, "- %s\n", h)
		}
	}

	body, _ := json.Marshal(map[string]any{
		"model": model,
		"messages": []map[string]string{
			{"role": "system", "content": seamlessPolishSystemPrompt},
			{"role": "user", "content": u.String()},
		},
		"temperature": 0.2,
		"max_tokens":  450,
	})
	reqCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, strings.TrimRight(baseURL, "/")+"/chat/completions", bytes.NewReader(body))
	if err != nil {
		return "", "structured"
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+apiKey)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", "structured"
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", "structured"
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 128*1024))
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
	if err := json.Unmarshal(data, &parsed); err != nil || len(parsed.Choices) == 0 {
		return "", "structured"
	}
	return strings.TrimSpace(parsed.Choices[0].Message.Content), "llm"
}
