package httpapi

import (
	"agentflow/internal/auth"
	"agentflow/internal/domain"
	"agentflow/internal/notification"
	"agentflow/internal/repo"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
)

var (
	feishuEventDedupMu sync.Mutex
	feishuEventDedup   = map[string]time.Time{}
	feishuMentionRe    = regexp.MustCompile(`@_user_\d+\s*`)
	feishuProjectTagRe = regexp.MustCompile(`^(?:#([^\s#]+)|\[([^\]]+)\])\s+(.+)$`)
)

func claimFeishuEventID(eventID string) bool {
	eventID = strings.TrimSpace(eventID)
	if eventID == "" {
		return true
	}
	feishuEventDedupMu.Lock()
	defer feishuEventDedupMu.Unlock()
	now := time.Now()
	if len(feishuEventDedup) > 512 {
		for k, ts := range feishuEventDedup {
			if now.Sub(ts) > 15*time.Minute {
				delete(feishuEventDedup, k)
			}
		}
	}
	if _, exists := feishuEventDedup[eventID]; exists {
		return false
	}
	feishuEventDedup[eventID] = now
	return true
}

type feishuEventEnvelope struct {
	Type      string `json:"type"`
	Challenge string `json:"challenge"`
	Token     string `json:"token"`
	Schema    string `json:"schema"`
	Header    struct {
		EventID   string `json:"event_id"`
		EventType string `json:"event_type"`
		Token     string `json:"token"`
		AppID     string `json:"app_id"`
	} `json:"header"`
	Event struct {
		Sender struct {
			SenderType string `json:"sender_type"`
			SenderID   struct {
				OpenID string `json:"open_id"`
				UserID string `json:"user_id"`
			} `json:"sender_id"`
		} `json:"sender"`
		Message struct {
			MessageID   string `json:"message_id"`
			RootID      string `json:"root_id"`
			ParentID    string `json:"parent_id"`
			ChatID      string `json:"chat_id"`
			ChatType    string `json:"chat_type"`
			MessageType string `json:"message_type"`
			Content     string `json:"content"`
			Mentions    []struct {
				Key  string `json:"key"`
				Name string `json:"name"`
			} `json:"mentions"`
		} `json:"message"`
	} `json:"event"`
}

func (h *collabHandlers) findFeishuBotForEvent(botParamID, appID, token, chatID string) (domain.NotificationBot, bool) {
	if h.repo == nil {
		return domain.NotificationBot{}, false
	}
	if botParamID = strings.TrimSpace(botParamID); botParamID != "" {
		if b, err := h.repo.NotificationBot(botParamID); err == nil && b.Enabled && b.NormalizedProvider() == domain.BotProviderFeishuApp {
			return b, true
		}
	}
	var fallback *domain.NotificationBot
	for _, p := range h.repo.Projects() {
		bots, err := h.repo.NotificationBots(p.ID)
		if err != nil {
			continue
		}
		for _, b := range bots {
			if !b.Enabled || b.NormalizedProvider() != domain.BotProviderFeishuApp {
				continue
			}
			matched := (appID != "" && b.BotID == appID) || (token != "" && b.VerificationToken != "" && b.VerificationToken == token)
			if !matched {
				continue
			}
			if chatID != "" && b.Target != nil && strings.TrimSpace(b.Target.ID) == chatID {
				return b, true
			}
			if fallback == nil {
				cp := b
				fallback = &cp
			}
		}
	}
	if fallback != nil {
		return *fallback, true
	}
	return domain.NotificationBot{}, false
}

// handleFeishuWSEvent handles events delivered over Feishu Open Platform official
// WebSocket Long Connection (wss://) — zero public webhook URL required.
func (h *collabHandlers) handleFeishuWSEvent(ctx context.Context, bot domain.NotificationBot, _ string, rawPayload []byte) error {
	var env feishuEventEnvelope
	if err := json.Unmarshal(rawPayload, &env); err != nil {
		return fmt.Errorf("decode feishu ws event: %w", err)
	}
	// Resolve the most specific project-bound bot when one AppID serves multiple projects/chats.
	if resolved, ok := h.findFeishuBotForEvent("", nonEmptyStr(strings.TrimSpace(env.Header.AppID), bot.BotID), strings.TrimSpace(env.Header.Token), strings.TrimSpace(env.Event.Message.ChatID)); ok {
		bot = resolved
	}
	_, _, err := h.processFeishuEvent(ctx, bot, env)
	return err
}

// feishuEvents handles official Feishu Open Platform HTTP Event Subscription callbacks:
// 1. url_verification challenge handshake
// 2. im.message.receive_v1: full Webuddy daily coordination commands or topic creation
func (h *collabHandlers) feishuEvents(c *gin.Context) {
	var env feishuEventEnvelope
	if err := c.ShouldBindJSON(&env); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid feishu event payload"})
		return
	}

	botParamID := strings.TrimSpace(c.Param("botId"))
	token := strings.TrimSpace(env.Header.Token)
	if token == "" {
		token = strings.TrimSpace(env.Token)
	}
	bot, hasBot := h.findFeishuBotForEvent(botParamID, strings.TrimSpace(env.Header.AppID), token, strings.TrimSpace(env.Event.Message.ChatID))
	if hasBot && bot.VerificationToken != "" && token != bot.VerificationToken {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "invalid feishu verification token"})
		return
	}
	if authRequired() && env.Type != "url_verification" && (!hasBot || strings.TrimSpace(bot.VerificationToken) == "" || token != bot.VerificationToken) {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "feishu verification token is required when auth is enabled"})
		return
	}

	// 1. Official URL verification challenge.
	if env.Type == "url_verification" && strings.TrimSpace(env.Challenge) != "" {
		c.JSON(http.StatusOK, gin.H{"challenge": env.Challenge})
		return
	}
	if !hasBot {
		c.JSON(http.StatusOK, gin.H{"ok": false, "error": "no matching enabled feishu_app bot configured"})
		return
	}

	action, topicID, err := h.processFeishuEvent(c.Request.Context(), bot, env)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	resp := gin.H{"ok": true, "action": action}
	if topicID != "" {
		resp["topicId"] = topicID
	}
	c.JSON(http.StatusOK, resp)
}

func (h *collabHandlers) processFeishuEvent(ctx context.Context, bot domain.NotificationBot, env feishuEventEnvelope) (string, string, error) {
	if !claimFeishuEventID(env.Header.EventID) {
		return "deduplicated", "", nil
	}
	if env.Header.EventType != "im.message.receive_v1" {
		return "ignored:" + env.Header.EventType, "", nil
	}
	if st := strings.ToLower(strings.TrimSpace(env.Event.Sender.SenderType)); st == "app" || st == "bot" {
		return "ignored:bot_sender", "", nil
	}

	var textBody struct {
		Text string `json:"text"`
	}
	_ = json.Unmarshal([]byte(env.Event.Message.Content), &textBody)
	rawText := strings.TrimSpace(textBody.Text)
	if rawText == "" {
		return "ignored:empty_text", "", nil
	}

	hasMention := len(env.Event.Message.Mentions) > 0 || feishuMentionRe.MatchString(rawText)
	cleanText := strings.TrimSpace(feishuMentionRe.ReplaceAllString(rawText, ""))
	if cleanText == "" {
		cleanText = "/help"
	}

	// In group chats, only respond when @mentioned or invoked with an explicit slash command
	// so casual human-to-human chatter never accidentally spawns Webuddy topics.
	if strings.EqualFold(strings.TrimSpace(env.Event.Message.ChatType), "group") && !hasMention && !strings.HasPrefix(cleanText, "/") {
		return "ignored:group_unmentioned", "", nil
	}

	senderOpenID := strings.TrimSpace(env.Event.Sender.SenderID.OpenID)
	senderLabel := senderOpenID
	if senderLabel == "" {
		senderLabel = "feishu-user"
	}
	publicBase := ""
	if h.notifications != nil && h.notifications.service != nil {
		publicBase = strings.TrimRight(strings.TrimSpace(h.notifications.service.PublicURL), "/")
	}

	reply := func(md string) {
		h.replyFeishuEvent(ctx, bot, env.Event.Message.MessageID, env.Event.Message.ChatID, md)
	}

	// Allow optional "#projectName ..." or "[projectName] ..." routing override.
	projectID := bot.ProjectID
	effectiveText := cleanText
	if m := feishuProjectTagRe.FindStringSubmatch(cleanText); len(m) == 4 {
		tag := strings.TrimSpace(nonEmptyStr(m[1], m[2]))
		if resolvedProj := h.resolveFeishuProjectID(tag); resolvedProj != "" {
			projectID = resolvedProj
			effectiveText = strings.TrimSpace(m[3])
		}
	}

	lower := strings.ToLower(effectiveText)
	fields := strings.Fields(effectiveText)
	cmd := ""
	if len(fields) > 0 {
		cmd = strings.ToLower(fields[0])
	}

	// 1. /help
	if cmd == "/help" || cmd == "help" || cmd == "帮助" || cmd == "?" || cmd == "？" {
		reply(h.buildFeishuHelpMarkdown(projectID, publicBase))
		return "help", "", nil
	}

	// 2. /status
	if lower == "/status" || lower == "status" || effectiveText == "进度" || effectiveText == "待办" || effectiveText == "查看进度" {
		reply(h.buildFeishuProjectStatusMarkdown(projectID, publicBase))
		return "status", "", nil
	}

	// 3. /devices
	if cmd == "/devices" || cmd == "devices" || cmd == "设备" || cmd == "机器" {
		reply(h.buildFeishuDevicesMarkdown(publicBase))
		return "devices", "", nil
	}

	// 4. /show <id>
	if cmd == "/show" || cmd == "详情" || cmd == "查看" {
		ref := ""
		if len(fields) >= 2 {
			ref = fields[1]
		}
		topic, errMsg := h.resolveFeishuTopic(projectID, ref, false)
		if errMsg != "" {
			reply("### 无法定位任务\n" + errMsg)
			return "show_error", "", nil
		}
		reply(h.buildFeishuTopicDetailMarkdown(topic, publicBase))
		return "show", topic.ID, nil
	}

	// 5. /reply <id> <answer>  (or /reply <answer> when only 1 open question exists)
	if cmd == "/reply" || cmd == "回复" || cmd == "答复" {
		rest := strings.TrimSpace(strings.TrimPrefix(effectiveText, fields[0]))
		topicRef, answer := parseFeishuTopicAndRest(rest)
		topic, errMsg := h.resolveFeishuTopic(projectID, topicRef, true)
		if errMsg != "" && topicRef != "" {
			// Caller may have omitted the topic ID and written "/reply <answer>" directly.
			if single, singleErr := h.resolveFeishuTopic(projectID, "", true); singleErr == "" {
				topic = single
				answer = rest
				errMsg = ""
			}
		}
		if errMsg != "" {
			reply("### 回复失败\n" + errMsg + "\n\n用法：`回复 <任务短ID> <答复内容>`")
			return "reply_error", "", nil
		}
		if strings.TrimSpace(answer) == "" {
			reply("### 回复失败\n请填写具体答复内容，例如：`回复 " + feishuShortID(topic.ID) + " 保留空表头并采用分整型`")
			return "reply_error", topic.ID, nil
		}
		qID := h.latestOpenQuestionID(topic.ID)
		if qID == "" {
			reply(fmt.Sprintf("### 任务「%s」当前没有待答复的阻塞问题\n%s", topic.Title, feishuTopicLinkLine(publicBase, topic.ID)))
			return "reply_no_open_question", topic.ID, nil
		}
		code, body := h.invokeFeishuInternalAPI(ctx, bot, senderOpenID, http.MethodPost,
			"/api/collab/topics/"+url.PathEscape(topic.ID)+"/questions/"+url.PathEscape(qID)+"/reply",
			map[string]any{"reply": answer, "requestId": "feishu-" + nonEmptyStr(env.Header.EventID, randomID())},
		)
		if code >= 400 {
			reply(fmt.Sprintf("### 回复提交失败（HTTP %d）\n%s\n%s", code, extractFeishuAPIError(body), feishuTopicLinkLine(publicBase, topic.ID)))
			return "reply_failed", topic.ID, nil
		}
		reply(fmt.Sprintf("### 已提交答复并唤醒执行端\n任务：**%s**（`%s`）\n答复：%s\n%s", topic.Title, feishuShortID(topic.ID), answer, feishuTopicLinkLine(publicBase, topic.ID)))
		return "replied_question", topic.ID, nil
	}

	// 6. /dispatch <device> <tool> <id>
	if cmd == "/dispatch" || cmd == "派发" || cmd == "执行" {
		if len(fields) < 4 {
			reply("### 派发格式提示\n用法：`派发 <设备关键词> <工具> <任务短ID>`\n示例：`派发 laptop claude ab12cd34` 或 `派发 mac codex ab12cd34`\n发送 `设备` 可查看所有在线设备与可用工具。")
			return "dispatch_usage", "", nil
		}
		devQuery, toolName, topicRef := fields[1], strings.ToLower(strings.TrimSpace(fields[2])), fields[3]
		dev, devErr := h.resolveFeishuDevice(devQuery)
		if devErr != "" {
			reply("### 无法匹配目标设备\n" + devErr + "\n发送 `设备` 查看在线列表。")
			return "dispatch_error", "", nil
		}
		topic, topicErr := h.resolveFeishuTopic(projectID, topicRef, false)
		if topicErr != "" {
			reply("### 无法定位任务\n" + topicErr)
			return "dispatch_error", "", nil
		}
		code, body := h.invokeFeishuInternalAPI(ctx, bot, senderOpenID, http.MethodPost,
			"/api/collab/topics/"+url.PathEscape(topic.ID)+"/dispatch",
			map[string]any{
				"deviceId":  dev.ID,
				"tool":      toolName,
				"requestId": "feishu-" + nonEmptyStr(env.Header.EventID, randomID()),
			},
		)
		if code >= 400 {
			reply(fmt.Sprintf("### 派发失败（HTTP %d）\n%s\n%s", code, extractFeishuAPIError(body), feishuTopicLinkLine(publicBase, topic.ID)))
			return "dispatch_failed", topic.ID, nil
		}
		reply(fmt.Sprintf("### 已派发任务到执行设备\n任务：**%s**（`%s`）\n目标设备：**%s**（`%s/%s`）\n执行工具：`%s`\n%s",
			topic.Title, feishuShortID(topic.ID), dev.Name, dev.OS, dev.Arch, toolName, feishuTopicLinkLine(publicBase, topic.ID)))
		return "dispatched", topic.ID, nil
	}

	// 7. /approve <id> [note] (PR3 formal review approval)
	if cmd == "/approve" || cmd == "复核通过" || cmd == "通过复核" {
		rest := strings.TrimSpace(strings.TrimPrefix(effectiveText, fields[0]))
		topicRef, note := parseFeishuTopicAndRest(rest)
		topic, errMsg := h.resolveFeishuTopic(projectID, topicRef, false)
		if errMsg != "" {
			reply("### 正式复核失败\n" + errMsg + "\n用法：`复核通过 <任务短ID> [复核意见]`")
			return "approve_error", "", nil
		}
		candID, verLabel := h.latestCandidateID(topic.ID)
		if candID == "" {
			reply(fmt.Sprintf("### 正式复核失败\n任务「%s」当前尚无待复核交付候选。\n%s", topic.Title, feishuTopicLinkLine(publicBase, topic.ID)))
			return "approve_no_candidate", topic.ID, nil
		}
		if note == "" {
			note = "通过飞书协作助手确认复核通过"
		}
		code, body := h.invokeFeishuInternalAPI(ctx, bot, senderOpenID, http.MethodPost,
			"/api/collab/topics/"+url.PathEscape(topic.ID)+"/reviews",
			map[string]any{
				"candidateId": candID,
				"decision":    "approved",
				"note":        note,
				"requestId":   "feishu-" + nonEmptyStr(env.Header.EventID, randomID()),
			},
		)
		if code >= 400 {
			reply(fmt.Sprintf("### 正式复核未通过（HTTP %d）\n%s\n%s", code, extractFeishuAPIError(body), feishuTopicLinkLine(publicBase, topic.ID)))
			return "approve_failed", topic.ID, nil
		}
		reply(fmt.Sprintf("### 正式复核已通过（%s）\n任务：**%s**（`%s`）\n意见：%s\n状态：已解锁业务签收\n%s",
			nonEmptyStr(verLabel, "当前版本"), topic.Title, feishuShortID(topic.ID), note, feishuTopicLinkLine(publicBase, topic.ID)))
		return "approved_review", topic.ID, nil
	}

	// 8. /return <id> <reason>
	if cmd == "/return" || cmd == "退回" || cmd == "返修" {
		rest := strings.TrimSpace(strings.TrimPrefix(effectiveText, fields[0]))
		topicRef, feedback := parseFeishuTopicAndRest(rest)
		topic, errMsg := h.resolveFeishuTopic(projectID, topicRef, false)
		if errMsg != "" {
			reply("### 退回返修失败\n" + errMsg + "\n用法：`退回 <任务短ID> <退回原因与修改要求>`")
			return "return_error", "", nil
		}
		if strings.TrimSpace(feedback) == "" {
			reply("### 退回返修失败\n请填写具体修改意见，例如：`退回 " + feishuShortID(topic.ID) + " 补齐单测并修复金额精度`")
			return "return_error", topic.ID, nil
		}
		candID, verLabel := h.latestCandidateID(topic.ID)
		payload := map[string]any{
			"feedback":  feedback,
			"requestId": "feishu-" + nonEmptyStr(env.Header.EventID, randomID()),
		}
		if candID != "" {
			payload["candidateId"] = candID
		}
		code, body := h.invokeFeishuInternalAPI(ctx, bot, senderOpenID, http.MethodPost,
			"/api/collab/topics/"+url.PathEscape(topic.ID)+"/follow-up",
			payload,
		)
		if code >= 400 {
			reply(fmt.Sprintf("### 退回返修失败（HTTP %d）\n%s\n%s", code, extractFeishuAPIError(body), feishuTopicLinkLine(publicBase, topic.ID)))
			return "return_failed", topic.ID, nil
		}
		reply(fmt.Sprintf("### 已退回返修（%s）\n任务：**%s**（`%s`）\n修改意见：%s\n状态：已通知执行端按新要求继续推进\n%s",
			nonEmptyStr(verLabel, "当前版本"), topic.Title, feishuShortID(topic.ID), feedback, feishuTopicLinkLine(publicBase, topic.ID)))
		return "returned", topic.ID, nil
	}

	// 9. /accept <id> [note]
	if cmd == "/accept" || cmd == "签收" || cmd == "验收通过" {
		rest := strings.TrimSpace(strings.TrimPrefix(effectiveText, fields[0]))
		topicRef, note := parseFeishuTopicAndRest(rest)
		topic, errMsg := h.resolveFeishuTopic(projectID, topicRef, false)
		if errMsg != "" {
			reply("### 业务签收失败\n" + errMsg + "\n用法：`签收 <任务短ID> [验收备注]`")
			return "accept_error", "", nil
		}
		candID, verLabel := h.latestCandidateID(topic.ID)
		if candID == "" {
			reply(fmt.Sprintf("### 业务签收失败\n任务「%s」当前没有可签收的交付版本。\n%s", topic.Title, feishuTopicLinkLine(publicBase, topic.ID)))
			return "accept_no_candidate", topic.ID, nil
		}
		if note == "" {
			note = "通过飞书协作助手确认业务签收"
		}
		code, body := h.invokeFeishuInternalAPI(ctx, bot, senderOpenID, http.MethodPost,
			"/api/collab/topics/"+url.PathEscape(topic.ID)+"/accept",
			map[string]any{
				"candidateId": candID,
				"stage":       "business_accepted",
				"note":        note,
			},
		)
		if code >= 400 {
			reply(fmt.Sprintf("### 业务签收未放行（HTTP %d）\n%s\n%s", code, extractFeishuAPIError(body), feishuTopicLinkLine(publicBase, topic.ID)))
			return "accept_failed", topic.ID, nil
		}
		reply(fmt.Sprintf("### 业务验收已签收完成（%s）\n任务：**%s**（`%s`）\n备注：%s\n%s",
			nonEmptyStr(verLabel, "当前版本"), topic.Title, feishuShortID(topic.ID), note, feishuTopicLinkLine(publicBase, topic.ID)))
		return "accepted", topic.ID, nil
	}

	// 10. Default: create a real Webuddy collaboration topic in the resolved project.
	title := effectiveText
	if len([]rune(title)) > 48 {
		title = string([]rune(title)[:46]) + "…"
	}
	topicID := "ct_" + randomID()
	slug := "feishu-" + strings.ToLower(randomID()[:8])
	now := time.Now().UTC()
	topic := domain.CollabTopic{
		ID:          topicID,
		ProjectID:   projectID,
		Slug:        slug,
		Title:       title,
		Status:      "open",
		DocMarkdown: fmt.Sprintf("# %s\n\n> 来自飞书会话 `%s`（发送者 `%s`）\n\n%s\n", title, env.Event.Message.ChatID, senderLabel, effectiveText),
		CreatedBy:   "飞书(" + senderLabel + ")",
		UpdatedBy:   "飞书(" + senderLabel + ")",
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	if _, err := h.repo.CreateCollabTopic(topic); err != nil {
		return "", "", err
	}
	defaultEventHub.publish("collab_changed", projectID, topicID)

	projLabel := h.projectDisplayName(projectID)
	replyLines := []string{
		"### 已同步到 Webuddy 协作任务",
		fmt.Sprintf("项目：**%s**", projLabel),
		fmt.Sprintf("任务：**%s**（短号 `%s`）", title, feishuShortID(topicID)),
		"状态：已建单并实时同步至所有客户端工作台与无限画布",
		fmt.Sprintf("快捷协同：回复 `派发 laptop claude %s` 可直接交由 Windows 执行，或回复 `进度` 查看全局进展", feishuShortID(topicID)),
	}
	if link := feishuTopicLinkLine(publicBase, topicID); link != "" {
		replyLines = append(replyLines, link)
	}
	reply(strings.Join(replyLines, "\n"))
	return "created_topic", topicID, nil
}

func feishuShortID(topicID string) string {
	trimmed := strings.TrimPrefix(strings.TrimSpace(topicID), "ct_")
	if len(trimmed) > 8 {
		return trimmed[:8]
	}
	return trimmed
}

func feishuTopicLinkLine(publicBase, topicID string) string {
	if publicBase == "" || strings.TrimSpace(topicID) == "" {
		return ""
	}
	return "直达任务：" + publicBase + "/#collab:" + url.PathEscape(topicID)
}

func parseFeishuTopicAndRest(rest string) (string, string) {
	rest = strings.TrimSpace(rest)
	if rest == "" {
		return "", ""
	}
	idx := strings.IndexAny(rest, " \t\n")
	if idx < 0 {
		return strings.TrimPrefix(rest, "#"), ""
	}
	return strings.TrimPrefix(strings.TrimSpace(rest[:idx]), "#"), strings.TrimSpace(rest[idx+1:])
}

func extractFeishuAPIError(body []byte) string {
	var parsed map[string]any
	if json.Unmarshal(body, &parsed) == nil {
		if msg, _ := parsed["error"].(string); strings.TrimSpace(msg) != "" {
			return strings.TrimSpace(msg)
		}
		if msg, _ := parsed["message"].(string); strings.TrimSpace(msg) != "" {
			return strings.TrimSpace(msg)
		}
	}
	s := strings.TrimSpace(string(body))
	if s == "" {
		return "操作未通过校验"
	}
	if len([]rune(s)) > 240 {
		return string([]rune(s)[:240]) + "…"
	}
	return s
}

func (h *collabHandlers) projectDisplayName(projectID string) string {
	if h.repo != nil && strings.TrimSpace(projectID) != "" {
		if p, ok := h.repo.Project(projectID); ok && strings.TrimSpace(p.Name) != "" {
			return p.Name
		}
	}
	return projectID
}

func (h *collabHandlers) resolveFeishuProjectID(tag string) string {
	tag = strings.TrimSpace(tag)
	if tag == "" || h.repo == nil {
		return ""
	}
	lower := strings.ToLower(tag)
	for _, p := range h.repo.Projects() {
		if strings.EqualFold(p.ID, tag) || strings.EqualFold(p.Key, tag) || strings.EqualFold(p.Name, tag) {
			return p.ID
		}
		if strings.Contains(strings.ToLower(p.Name), lower) || strings.Contains(strings.ToLower(p.ID), lower) {
			return p.ID
		}
	}
	return ""
}

func (h *collabHandlers) resolveFeishuTopic(projectID, ref string, requireOpenQuestion bool) (domain.CollabTopic, string) {
	if h.repo == nil {
		return domain.CollabTopic{}, "服务端存储未就绪"
	}
	topics, _ := h.repo.ListCollabTopics(projectID)
	if len(topics) == 0 && projectID != "" {
		topics, _ = h.repo.ListCollabTopics("")
	}
	ref = strings.TrimSpace(strings.TrimPrefix(ref, "#"))
	if ref == "" {
		var cands []domain.CollabTopic
		for _, t := range topics {
			if strings.EqualFold(t.Status, "resolved") || strings.EqualFold(t.Status, "archived") {
				continue
			}
			if requireOpenQuestion && h.latestOpenQuestionID(t.ID) == "" {
				continue
			}
			cands = append(cands, t)
		}
		if len(cands) == 1 {
			return cands[0], ""
		}
		if len(cands) == 0 {
			if requireOpenQuestion {
				return domain.CollabTopic{}, "当前项目没有待答复的阻塞问题"
			}
			return domain.CollabTopic{}, "当前项目没有进行中的协作任务"
		}
		return domain.CollabTopic{}, fmt.Sprintf("存在 %d 项进行中任务，请指定任务短号（发送 `进度` 可查看短号）", len(cands))
	}

	lower := strings.ToLower(ref)
	var matches []domain.CollabTopic
	for _, t := range topics {
		idLower := strings.ToLower(t.ID)
		shortLower := strings.ToLower(feishuShortID(t.ID))
		if idLower == lower || shortLower == lower || strings.HasPrefix(strings.TrimPrefix(idLower, "ct_"), lower) || strings.HasSuffix(idLower, lower) || strings.Contains(strings.ToLower(t.Title), lower) {
			matches = append(matches, t)
		}
	}
	if len(matches) == 0 && projectID != "" {
		all, _ := h.repo.ListCollabTopics("")
		for _, t := range all {
			idLower := strings.ToLower(t.ID)
			shortLower := strings.ToLower(feishuShortID(t.ID))
			if idLower == lower || shortLower == lower || strings.HasPrefix(strings.TrimPrefix(idLower, "ct_"), lower) {
				matches = append(matches, t)
			}
		}
	}
	if len(matches) == 0 {
		return domain.CollabTopic{}, fmt.Sprintf("未找到匹配 `%s` 的协作任务（发送 `进度` 查看列表）", ref)
	}
	if len(matches) > 1 {
		return domain.CollabTopic{}, fmt.Sprintf("匹配到 %d 个任务，请使用更完整的 8 位短号", len(matches))
	}
	return matches[0], ""
}

func (h *collabHandlers) resolveFeishuDevice(query string) (domain.CollabDevice, string) {
	if h.repo == nil {
		return domain.CollabDevice{}, "服务端存储未就绪"
	}
	devs, err := h.repo.ListCollabDevices()
	if err != nil || len(devs) == 0 {
		return domain.CollabDevice{}, "当前没有已注册的在线执行设备"
	}
	q := strings.ToLower(strings.TrimSpace(query))
	var onlineMatches []domain.CollabDevice
	var allMatches []domain.CollabDevice
	for _, d := range devs {
		hay := strings.ToLower(d.ID + " " + d.Name + " " + d.OS + " " + d.Arch)
		if q == "win" {
			q = "windows"
		}
		if q == "mac" {
			q = "darwin"
		}
		if strings.Contains(hay, q) {
			allMatches = append(allMatches, d)
			if isFeishuDeviceOnline(d) {
				onlineMatches = append(onlineMatches, d)
			}
		}
	}
	if len(onlineMatches) == 1 {
		return onlineMatches[0], ""
	}
	if len(onlineMatches) > 1 {
		var names []string
		for _, d := range onlineMatches {
			names = append(names, fmt.Sprintf("%s (`%s`)", d.Name, d.ID))
		}
		return domain.CollabDevice{}, "匹配到多台在线设备，请改用更精确的名称或设备 ID：" + strings.Join(names, "、")
	}
	if len(allMatches) > 0 {
		return domain.CollabDevice{}, fmt.Sprintf("设备「%s」当前离线，请确认该机器上的 Webuddy Companion 正在运行", allMatches[0].Name)
	}
	return domain.CollabDevice{}, fmt.Sprintf("未找到匹配 `%s` 的设备", query)
}

func isFeishuDeviceOnline(d domain.CollabDevice) bool {
	return strings.EqualFold(strings.TrimSpace(d.Status), "online") && time.Since(d.LastSeenAt) < 5*time.Minute
}

func (h *collabHandlers) latestOpenQuestionID(topicID string) string {
	entries, err := h.repo.ListCollabEntries(topicID)
	if err != nil {
		return ""
	}
	qs := extractBlockingQuestions(entries)
	for i := len(qs) - 1; i >= 0; i-- {
		st := strings.ToLower(strings.TrimSpace(qs[i].Status))
		if st == "" || st == "open" {
			return qs[i].QuestionID
		}
	}
	return ""
}

func (h *collabHandlers) latestCandidateID(topicID string) (string, string) {
	entries, err := h.repo.ListCollabEntries(topicID)
	if err != nil {
		return "", ""
	}
	for i := len(entries) - 1; i >= 0; i-- {
		if entries[i].Kind != domain.CollabEntryKindDeliveryCandidate || strings.TrimSpace(entries[i].MetaJSON) == "" {
			continue
		}
		var cand domain.DeliveryCandidate
		if json.Unmarshal([]byte(entries[i].MetaJSON), &cand) == nil && strings.TrimSpace(cand.ID) != "" {
			return cand.ID, nonEmptyStr(cand.VersionLabel, "V1")
		}
	}
	return "", ""
}

func (h *collabHandlers) resolveFeishuActorUser(bot domain.NotificationBot, senderOpenID string) *auth.User {
	if h.repo == nil {
		return nil
	}
	var uid int64
	if strings.TrimSpace(senderOpenID) != "" {
		if binding, err := h.repo.BotUserBinding(bot.BotID, senderOpenID); err == nil && binding.UserID > 0 {
			uid = binding.UserID
		}
	}
	if uid == 0 && bot.OwnerID > 0 {
		uid = bot.OwnerID
	}
	if uid == 0 {
		return nil
	}
	u, ok := h.repo.User(uid)
	if !ok {
		return nil
	}
	return &auth.User{
		ID:              u.ID,
		StaffID:         u.StaffID,
		LoginName:       u.LoginName,
		ChineseName:     nonEmptyStr(u.ChineseName, u.LoginName),
		DeptID:          u.DeptID,
		DeptName:        u.DeptName,
		IsPlatformAdmin: strings.EqualFold(strings.TrimSpace(u.PlatformRole), "admin"),
		AuthTime:        time.Now().UTC(),
	}
}

func (h *collabHandlers) invokeFeishuInternalAPI(ctx context.Context, bot domain.NotificationBot, senderOpenID, method, path string, payload any) (int, []byte) {
	if h.router == nil {
		return http.StatusServiceUnavailable, []byte(`{"error":"internal router unavailable"}`)
	}
	raw, _ := json.Marshal(payload)
	req := httptest.NewRequest(method, "http://webuddy.internal"+path, bytes.NewReader(raw))
	req = req.WithContext(ctx)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "http://webuddy.internal")
	if actor := h.resolveFeishuActorUser(bot, senderOpenID); actor != nil {
		req = req.WithContext(context.WithValue(req.Context(), requestUserContextKey{}, actor))
	}
	w := httptest.NewRecorder()
	h.router.ServeHTTP(w, req)
	return w.Code, w.Body.Bytes()
}

func (h *collabHandlers) buildFeishuHelpMarkdown(projectID, publicBase string) string {
	onlineCount := 0
	if devs, err := h.repo.ListCollabDevices(); err == nil {
		for _, d := range devs {
			if isFeishuDeviceOnline(d) {
				onlineCount++
			}
		}
	}
	lines := []string{
		"### Webuddy 飞书协作助手 · 快捷指令",
		fmt.Sprintf("当前默认项目：**%s** · 在线执行设备：**%d 台**", h.projectDisplayName(projectID), onlineCount),
		"",
		"**1. 查全局与设备**",
		"- `进度` 或 `/status`：查看进行中协作任务、待答复问题与跨设备同步摘要",
		"- `设备` 或 `/devices`：查看 MacBook / Mac mini / Windows 在线状态与可用 AI 工具",
		"- `详情 <短号>`：查看指定任务的最新交付版本、复核状态与阻塞问题",
		"",
		"**2. 协同推进与交接**",
		"- 直接发一句需求（群里 `@我`）：立即建单并同步到所有客户端工作台与无限画布（支持 `#项目名 需求内容` 跨项目指定）",
		"- `派发 <设备> <工具> <短号>`：如 `派发 laptop claude ab12cd34`",
		"- `回复 <短号> <内容>`：答复 AI 阻塞问题并自动唤醒远端执行器",
		"- `复核通过 <短号> [意见]` / `退回 <短号> <原因>` / `签收 <短号> [备注]`",
	}
	if publicBase != "" {
		lines = append(lines, "直达任务："+publicBase+"/#/collaboration")
	}
	return strings.Join(lines, "\n")
}

func (h *collabHandlers) buildFeishuDevicesMarkdown(publicBase string) string {
	devs, _ := h.repo.ListCollabDevices()
	lines := []string{"### Webuddy 跨设备执行节点"}
	if len(devs) == 0 {
		lines = append(lines, "- 暂无已登记的客户端设备")
	} else {
		for _, d := range devs {
			online := isFeishuDeviceOnline(d)
			badge := "离线"
			if online {
				badge = "在线"
			}
			tools := d.Tools
			if len(tools) == 0 && strings.TrimSpace(d.ToolsJSON) != "" {
				_ = json.Unmarshal([]byte(d.ToolsJSON), &tools)
			}
			toolText := "无"
			if len(tools) > 0 {
				toolText = strings.Join(tools, ", ")
			}
			lines = append(lines, fmt.Sprintf("- **%s**（`%s/%s` · %s）\n  - ID：`%s` · 工具：`%s`", d.Name, d.OS, d.Arch, badge, d.ID, toolText))
		}
	}
	if publicBase != "" {
		lines = append(lines, "直达任务："+publicBase+"/#/collaboration")
	}
	return strings.Join(lines, "\n")
}

func (h *collabHandlers) buildFeishuTopicDetailMarkdown(t domain.CollabTopic, publicBase string) string {
	candID, verLabel := h.latestCandidateID(t.ID)
	openQ := h.latestOpenQuestionID(t.ID)
	lines := []string{
		fmt.Sprintf("### 任务详情 · %s", t.Title),
		fmt.Sprintf("- 短号：`%s`（完整 `%s`）", feishuShortID(t.ID), t.ID),
		fmt.Sprintf("- 项目：**%s** · 状态：`%s`", h.projectDisplayName(t.ProjectID), t.Status),
	}
	if t.AssigneeName != "" || t.ReviewerName != "" || t.SignerName != "" {
		lines = append(lines, fmt.Sprintf("- 分工：主责 %s · 复核 %s · 签收 %s",
			nonEmptyStr(t.AssigneeName, "未指定"), nonEmptyStr(t.ReviewerName, "未指定"), nonEmptyStr(t.SignerName, "未指定")))
	}
	if candID != "" {
		lines = append(lines, fmt.Sprintf("- 最新交付候选：**%s**（`%s`）", verLabel, candID))
	}
	if openQ != "" {
		lines = append(lines, fmt.Sprintf("- 待答复阻塞问题：`%s`（发送 `回复 %s <答复>` 可直接唤醒）", openQ, feishuShortID(t.ID)))
	}
	if link := feishuTopicLinkLine(publicBase, t.ID); link != "" {
		lines = append(lines, link)
	}
	return strings.Join(lines, "\n")
}

func (h *collabHandlers) buildFeishuProjectStatusMarkdown(projectID, publicBase string) string {
	projName := h.projectDisplayName(projectID)
	topics, _ := h.repo.ListCollabTopics(projectID)
	activeTopics := make([]domain.CollabTopic, 0, 8)
	for _, t := range topics {
		if !strings.EqualFold(t.Status, "resolved") && !strings.EqualFold(t.Status, "archived") {
			activeTopics = append(activeTopics, t)
			if len(activeTopics) >= 8 {
				break
			}
		}
	}
	wsItems, _ := h.repo.ListWorkspaceSessionSyncs(repo.WorkspaceSessionSyncFilter{
		ProjectID: projectID,
		KeyOnly:   true,
		Limit:     5,
	})
	var lines []string
	lines = append(lines, "### Webuddy 项目实时进度 · "+projName)
	if len(activeTopics) == 0 {
		lines = append(lines, "- 当前无进行中的协作议题")
	} else {
		lines = append(lines, fmt.Sprintf("- 进行中协作任务（%d 项）：", len(activeTopics)))
		for _, t := range activeTopics {
			extra := ""
			if h.latestOpenQuestionID(t.ID) != "" {
				extra += " · 待答复"
			}
			if _, ver := h.latestCandidateID(t.ID); ver != "" {
				extra += " · " + ver
			}
			lines = append(lines, fmt.Sprintf("  - `%s` **%s**（%s%s）", feishuShortID(t.ID), t.Title, t.Status, extra))
		}
	}
	if len(wsItems) > 0 {
		lines = append(lines, fmt.Sprintf("- 最近同步的跨设备关键工作（%d 项）：", len(wsItems)))
		for _, ws := range wsItems {
			lines = append(lines, fmt.Sprintf("  - `%s` · %s (%s) — %s", ws.Branch, ws.Title, ws.DeviceName, ws.Summary))
		}
	}
	if publicBase != "" {
		lines = append(lines, "直达任务："+publicBase+"/#/collaboration")
	}
	return strings.Join(lines, "\n")
}

func (h *collabHandlers) replyFeishuEvent(ctx context.Context, bot domain.NotificationBot, messageID, chatID, markdown string) {
	if h.notifications == nil || h.notifications.service == nil || h.repo == nil {
		return
	}
	secret, err := h.repo.BotCredential(bot.ID)
	if err != nil || strings.TrimSpace(secret) == "" {
		return
	}
	appProv := h.notifications.service.FeishuApp
	if appProv == nil {
		appProv = notification.NewFeishuAppProvider()
	}
	if strings.TrimSpace(messageID) != "" {
		if err := appProv.ReplyCard(ctx, bot.BotID, secret, messageID, markdown); err == nil {
			return
		}
	}
	if strings.TrimSpace(chatID) != "" {
		_ = appProv.Send(ctx, bot.BotID, secret, chatID, markdown)
	}
}
