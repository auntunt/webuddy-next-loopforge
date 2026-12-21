package httpapi

import (
	"agentflow/internal/domain"
	"agentflow/internal/notification"
	"agentflow/internal/repo"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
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
			SenderID struct {
				OpenID string `json:"open_id"`
				UserID string `json:"user_id"`
			} `json:"sender_id"`
		} `json:"sender"`
		Message struct {
			MessageID   string `json:"message_id"`
			ChatID      string `json:"chat_id"`
			ChatType    string `json:"chat_type"`
			MessageType string `json:"message_type"`
			Content     string `json:"content"`
		} `json:"message"`
	} `json:"event"`
}

func (h *collabHandlers) findFeishuBotForEvent(botParamID, appID, token string) (domain.NotificationBot, bool) {
	if h.repo == nil {
		return domain.NotificationBot{}, false
	}
	if botParamID = strings.TrimSpace(botParamID); botParamID != "" {
		if b, err := h.repo.NotificationBot(botParamID); err == nil && b.Enabled && b.NormalizedProvider() == domain.BotProviderFeishuApp {
			return b, true
		}
	}
	for _, p := range h.repo.Projects() {
		bots, err := h.repo.NotificationBots(p.ID)
		if err != nil {
			continue
		}
		for _, b := range bots {
			if !b.Enabled || b.NormalizedProvider() != domain.BotProviderFeishuApp {
				continue
			}
			if appID != "" && b.BotID == appID {
				return b, true
			}
			if token != "" && b.VerificationToken != "" && b.VerificationToken == token {
				return b, true
			}
		}
	}
	return domain.NotificationBot{}, false
}

// feishuEvents handles official Feishu Open Platform Event Subscription callbacks:
// 1. url_verification challenge handshake
// 2. im.message.receive_v1: query live Webuddy progress or create a collaboration topic directly from Feishu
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
	bot, hasBot := h.findFeishuBotForEvent(botParamID, strings.TrimSpace(env.Header.AppID), token)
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

	// 2. Deduplicate repeated Feishu callback deliveries.
	if !claimFeishuEventID(env.Header.EventID) {
		c.JSON(http.StatusOK, gin.H{"ok": true, "deduplicated": true})
		return
	}

	if env.Header.EventType != "im.message.receive_v1" {
		c.JSON(http.StatusOK, gin.H{"ok": true, "ignored": env.Header.EventType})
		return
	}
	if !hasBot {
		c.JSON(http.StatusOK, gin.H{"ok": false, "error": "no matching enabled feishu_app bot configured"})
		return
	}

	// Extract plain text from Feishu message content JSON.
	var textBody struct {
		Text string `json:"text"`
	}
	_ = json.Unmarshal([]byte(env.Event.Message.Content), &textBody)
	cleanText := strings.TrimSpace(feishuMentionRe.ReplaceAllString(textBody.Text, ""))
	if cleanText == "" {
		c.JSON(http.StatusOK, gin.H{"ok": true, "ignored": "empty_text"})
		return
	}

	senderLabel := strings.TrimSpace(env.Event.Sender.SenderID.OpenID)
	if senderLabel == "" {
		senderLabel = "feishu-user"
	}
	publicBase := ""
	if h.notifications != nil && h.notifications.service != nil {
		publicBase = strings.TrimRight(strings.TrimSpace(h.notifications.service.PublicURL), "/")
	}

	lower := strings.ToLower(cleanText)
	if lower == "/status" || lower == "status" || cleanText == "进度" || cleanText == "待办" || cleanText == "查看进度" {
		reply := h.buildFeishuProjectStatusMarkdown(bot.ProjectID, publicBase)
		h.replyFeishuEvent(c.Request.Context(), bot, env.Event.Message.MessageID, env.Event.Message.ChatID, reply)
		c.JSON(http.StatusOK, gin.H{"ok": true, "action": "status"})
		return
	}

	// Create a real Webuddy collaboration topic in the bot's bound project.
	title := cleanText
	if len([]rune(title)) > 48 {
		title = string([]rune(title)[:46]) + "…"
	}
	topicID := "ct_" + randomID()
	slug := "feishu-" + strings.ToLower(randomID()[:8])
	now := time.Now().UTC()
	topic := domain.CollabTopic{
		ID:          topicID,
		ProjectID:   bot.ProjectID,
		Slug:        slug,
		Title:       title,
		Status:      "open",
		DocMarkdown: fmt.Sprintf("# %s\n\n> 来自飞书会话 `%s`（发送者 `%s`）\n\n%s\n", title, env.Event.Message.ChatID, senderLabel, cleanText),
		CreatedBy:   "飞书(" + senderLabel + ")",
		UpdatedBy:   "飞书(" + senderLabel + ")",
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	if _, err := h.repo.CreateCollabTopic(topic); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	defaultEventHub.publish("collab_changed", bot.ProjectID, topicID)

	link := ""
	if publicBase != "" {
		link = publicBase + "/#collab:" + url.PathEscape(topicID)
	}
	replyLines := []string{
		"### 已同步到 Webuddy 协作任务",
		"任务：" + title,
		"状态：已建单，可在 Webuddy 首页或协作页继续派发给同事/AI",
	}
	if link != "" {
		replyLines = append(replyLines, "直达任务："+link)
	}
	h.replyFeishuEvent(c.Request.Context(), bot, env.Event.Message.MessageID, env.Event.Message.ChatID, strings.Join(replyLines, "\n"))
	c.JSON(http.StatusOK, gin.H{"ok": true, "action": "created_topic", "topicId": topicID})
}

func (h *collabHandlers) buildFeishuProjectStatusMarkdown(projectID, publicBase string) string {
	projName := projectID
	if p, ok := h.repo.Project(projectID); ok && strings.TrimSpace(p.Name) != "" {
		projName = p.Name
	}
	topics, _ := h.repo.ListCollabTopics(projectID)
	activeTopics := make([]domain.CollabTopic, 0, 5)
	for _, t := range topics {
		if !strings.EqualFold(t.Status, "resolved") && !strings.EqualFold(t.Status, "archived") {
			activeTopics = append(activeTopics, t)
			if len(activeTopics) >= 5 {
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
			lines = append(lines, fmt.Sprintf("  - **%s**（%s）", t.Title, t.Status))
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
