package notification

import (
	"agentflow/internal/domain"
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

const defaultFeishuAPIBase = "https://open.feishu.cn/open-apis"

var feishuURLPattern = regexp.MustCompile(`https?://[^\s<>()]+`)

// FeishuWebhookSign computes the official Feishu custom bot webhook HMAC-SHA256 signature.
func FeishuWebhookSign(secret string, timestamp int64) string {
	stringToSign := fmt.Sprintf("%d\n%s", timestamp, secret)
	mac := hmac.New(sha256.New, []byte(stringToSign))
	_, _ = mac.Write([]byte{})
	return base64.StdEncoding.EncodeToString(mac.Sum(nil))
}

// ValidateFeishuWebhookURL ensures webhook URLs point to Feishu/Lark unless custom hosts are explicitly enabled.
func ValidateFeishuWebhookURL(raw string, allowCustomHost bool) error {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return errors.New("请填写飞书群机器人 Webhook URL")
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return errors.New("飞书 Webhook URL 格式无效")
	}
	scheme := strings.ToLower(u.Scheme)
	if !allowCustomHost && strings.TrimSpace(os.Getenv("WEBUDDY_FEISHU_ALLOW_CUSTOM_WEBHOOK_HOST")) != "1" {
		if scheme != "https" {
			return errors.New("飞书 Webhook URL 必须使用 https://")
		}
		host := strings.ToLower(u.Hostname())
		allowed := host == "open.feishu.cn" || host == "open.larksuite.com" ||
			strings.HasSuffix(host, ".feishu.cn") || strings.HasSuffix(host, ".larksuite.com") ||
			strings.HasSuffix(host, ".larkoffice.com")
		if !allowed {
			return errors.New("飞书 Webhook URL 必须为飞书/Lark 官方域名（私有部署可设置 WEBUDDY_FEISHU_ALLOW_CUSTOM_WEBHOOK_HOST=1）")
		}
		if !strings.Contains(u.Path, "/open-apis/bot/v2/hook/") {
			return errors.New("飞书 Webhook URL 路径应包含 /open-apis/bot/v2/hook/")
		}
	} else if scheme != "http" && scheme != "https" {
		return errors.New("飞书 Webhook URL 必须使用 http:// 或 https://")
	}
	return nil
}

// BuildFeishuCard converts Webuddy markdown notification content into a structured Feishu Interactive Card.
func BuildFeishuCard(content string) map[string]any {
	lines := strings.Split(strings.ReplaceAll(strings.TrimSpace(content), "\r\n", "\n"), "\n")
	title := "Webuddy 协作进展通知"
	var bodyLines []string
	actionURL := ""

	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if i == 0 && strings.HasPrefix(trimmed, "#") {
			t := strings.TrimSpace(strings.TrimLeft(trimmed, "#"))
			if t != "" {
				title = t
				continue
			}
		}
		if actionURL == "" && (strings.Contains(trimmed, "直达任务") || strings.Contains(trimmed, "查看与接力") || strings.Contains(trimmed, "查看详情")) {
			if m := feishuURLPattern.FindString(trimmed); m != "" {
				actionURL = m
				continue
			}
		}
		bodyLines = append(bodyLines, line)
	}
	if actionURL == "" {
		if m := feishuURLPattern.FindString(content); m != "" {
			actionURL = m
		}
	}
	bodyText := strings.TrimSpace(strings.Join(bodyLines, "\n"))
	if bodyText == "" {
		bodyText = strings.TrimSpace(content)
	}
	if len([]rune(bodyText)) > 3500 {
		bodyText = string([]rune(bodyText)[:3500]) + "\n…（更多详情请点击下方按钮前往 Webuddy 查看）"
	}

	template := "blue"
	switch {
	case strings.Contains(title, "失败") || strings.Contains(title, "异常") || strings.Contains(title, "离线") || strings.Contains(bodyText, "处理失败"):
		template = "red"
	case strings.Contains(title, "待") || strings.Contains(title, "接手") || strings.Contains(title, "复核") || strings.Contains(title, "签收") || strings.Contains(title, "确认") || strings.Contains(bodyText, "需要你"):
		template = "orange"
	case strings.Contains(title, "完成") || strings.Contains(title, "签收") || strings.Contains(title, "通过") || strings.Contains(title, "同步") || strings.Contains(title, "测试"):
		template = "green"
	}

	elements := []any{
		map[string]any{
			"tag":     "markdown",
			"content": bodyText,
		},
	}
	if actionURL != "" {
		elements = append(elements,
			map[string]any{"tag": "hr"},
			map[string]any{
				"tag": "action",
				"actions": []any{
					map[string]any{
						"tag":  "button",
						"type": "primary",
						"text": map[string]any{
							"tag":     "plain_text",
							"content": "打开 Webuddy 处理",
						},
						"url": actionURL,
					},
				},
			},
		)
	}
	return map[string]any{
		"config": map[string]any{
			"wide_screen_mode": true,
			"enable_forward":   true,
		},
		"header": map[string]any{
			"template": template,
			"title": map[string]any{
				"tag":     "plain_text",
				"content": title,
			},
		},
		"elements": elements,
	}
}

// FeishuWebhookProvider sends Feishu Interactive Cards directly to a custom group bot webhook URL.
type FeishuWebhookProvider struct {
	HTTP            *http.Client
	AllowCustomHost bool
	Now             func() time.Time
}

func NewFeishuWebhookProvider() *FeishuWebhookProvider {
	return &FeishuWebhookProvider{
		HTTP: &http.Client{
			Timeout: 15 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}
}

func (p *FeishuWebhookProvider) SendWebhook(ctx context.Context, webhookURL, secret, content string) error {
	if err := ValidateFeishuWebhookURL(webhookURL, p.AllowCustomHost); err != nil {
		return err
	}
	if strings.TrimSpace(content) == "" {
		return errors.New("通知内容不能为空")
	}
	payload := map[string]any{
		"msg_type": "interactive",
		"card":     BuildFeishuCard(content),
	}
	if sec := strings.TrimSpace(secret); sec != "" {
		nowFn := p.Now
		if nowFn == nil {
			nowFn = time.Now
		}
		ts := nowFn().Unix()
		payload["timestamp"] = strconv.FormatInt(ts, 10)
		payload["sign"] = FeishuWebhookSign(sec, ts)
	}
	rawBody, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	client := p.HTTP
	if client == nil {
		client = http.DefaultClient
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimSpace(webhookURL), bytes.NewReader(rawBody))
	if err != nil {
		return fmt.Errorf("创建飞书 Webhook 请求失败：%w", err)
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("飞书 Webhook 网络请求失败：%w", err)
	}
	defer resp.Body.Close()
	rawResp, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode >= 400 {
		return &ProviderError{Code: resp.StatusCode, Message: fmt.Sprintf("飞书 Webhook 返回 HTTP %d：%s", resp.StatusCode, strings.TrimSpace(string(rawResp)))}
	}
	var out struct {
		Code       int    `json:"code"`
		StatusCode int    `json:"StatusCode"`
		Msg        string `json:"msg"`
		StatusMsg  string `json:"StatusMessage"`
	}
	if json.Unmarshal(rawResp, &out) == nil {
		code := out.Code
		if code == 0 {
			code = out.StatusCode
		}
		if code != 0 {
			msg := strings.TrimSpace(out.Msg)
			if msg == "" {
				msg = strings.TrimSpace(out.StatusMsg)
			}
			if msg == "" {
				msg = "请检查飞书机器人安全设置（加签密钥或关键词）"
			}
			return &ProviderError{Code: code, Message: "飞书 Webhook 错误：" + msg}
		}
	}
	return nil
}

// FeishuAppProvider communicates directly with Feishu Open Platform REST APIs
// using App ID + App Secret (zero external CLI dependency).
type FeishuAppProvider struct {
	HTTP    *http.Client
	APIBase string
	mu      sync.Mutex
	tokens  map[string]feishuCachedToken
}

type feishuCachedToken struct {
	token      string
	credential [32]byte
	expiresAt  time.Time
}

func NewFeishuAppProvider() *FeishuAppProvider {
	base := strings.TrimRight(strings.TrimSpace(os.Getenv("WEBUDDY_FEISHU_API_BASE")), "/")
	if base == "" {
		base = defaultFeishuAPIBase
	}
	return &FeishuAppProvider{
		HTTP: &http.Client{
			Timeout: 15 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
		APIBase: base,
	}
}

func (p *FeishuAppProvider) baseURL() string {
	if b := strings.TrimRight(strings.TrimSpace(p.APIBase), "/"); b != "" {
		return b
	}
	return defaultFeishuAPIBase
}

func (p *FeishuAppProvider) httpClient() *http.Client {
	if p.HTTP != nil {
		return p.HTTP
	}
	return http.DefaultClient
}

func (p *FeishuAppProvider) tenantAccessToken(ctx context.Context, appID, appSecret string, forceRefresh bool) (string, error) {
	cred := sha256.Sum256([]byte(appSecret))
	if !forceRefresh {
		p.mu.Lock()
		cached, ok := p.tokens[appID]
		p.mu.Unlock()
		if ok && cached.credential == cred && time.Now().Before(cached.expiresAt) {
			return cached.token, nil
		}
	}
	body, _ := json.Marshal(map[string]string{
		"app_id":     strings.TrimSpace(appID),
		"app_secret": strings.TrimSpace(appSecret),
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.baseURL()+"/auth/v3/tenant_access_token/internal", bytes.NewReader(body))
	if err != nil {
		return "", fmt.Errorf("飞书鉴权请求创建失败：%w", err)
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	resp, err := p.httpClient().Do(req)
	if err != nil {
		return "", fmt.Errorf("飞书鉴权网络请求失败：%w", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var out struct {
		Code              int    `json:"code"`
		Msg               string `json:"msg"`
		TenantAccessToken string `json:"tenant_access_token"`
		Expire            int    `json:"expire"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return "", errors.New("飞书鉴权响应格式异常")
	}
	if out.Code != 0 || strings.TrimSpace(out.TenantAccessToken) == "" {
		msg := strings.TrimSpace(out.Msg)
		if msg == "" {
			msg = "请检查飞书 App ID 和 App Secret"
		}
		code := out.Code
		if code == 0 {
			code = 853004
		}
		return "", &ProviderError{Code: code, Message: "飞书应用鉴权失败：" + msg}
	}
	ttl := time.Duration(out.Expire-120) * time.Second
	if ttl < time.Minute {
		ttl = 5 * time.Minute
	}
	p.mu.Lock()
	if p.tokens == nil {
		p.tokens = map[string]feishuCachedToken{}
	}
	p.tokens[appID] = feishuCachedToken{
		token:      out.TenantAccessToken,
		credential: cred,
		expiresAt:  time.Now().Add(ttl),
	}
	p.mu.Unlock()
	return out.TenantAccessToken, nil
}

// Sessions lists Feishu group chats the app bot has joined (GET /im/v1/chats).
func (p *FeishuAppProvider) Sessions(ctx context.Context, appID, appSecret string) ([]domain.BotChat, error) {
	for attempt := 0; attempt < 2; attempt++ {
		tok, err := p.tenantAccessToken(ctx, appID, appSecret, attempt > 0)
		if err != nil {
			return nil, err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.baseURL()+"/im/v1/chats?page_size=50", nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", "Bearer "+tok)
		resp, err := p.httpClient().Do(req)
		if err != nil {
			return nil, fmt.Errorf("获取飞书群列表失败：%w", err)
		}
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
		_ = resp.Body.Close()

		var out struct {
			Code int    `json:"code"`
			Msg  string `json:"msg"`
			Data struct {
				Items []struct {
					ChatID string `json:"chat_id"`
					Name   string `json:"name"`
				} `json:"items"`
			} `json:"data"`
		}
		if err := json.Unmarshal(raw, &out); err != nil {
			return nil, errors.New("飞书群列表响应格式异常")
		}
		if out.Code == 99991663 && attempt == 0 {
			continue
		}
		if out.Code != 0 {
			return nil, &ProviderError{Code: out.Code, Message: "飞书获取群列表失败：" + out.Msg}
		}
		chats := make([]domain.BotChat, 0, len(out.Data.Items))
		for _, item := range out.Data.Items {
			if strings.TrimSpace(item.ChatID) == "" {
				continue
			}
			name := strings.TrimSpace(item.Name)
			if name == "" {
				name = item.ChatID
			}
			chats = append(chats, domain.BotChat{
				ID:   strings.TrimSpace(item.ChatID),
				Name: name,
				Type: "group",
			})
		}
		return chats, nil
	}
	return nil, errors.New("飞书获取群列表重试失败")
}

func inferFeishuReceiveIDType(targetID string) string {
	id := strings.TrimSpace(targetID)
	switch {
	case strings.HasPrefix(id, "oc_"):
		return "chat_id"
	case strings.HasPrefix(id, "ou_"):
		return "open_id"
	case strings.HasPrefix(id, "on_"):
		return "union_id"
	case strings.Contains(id, "@"):
		return "email"
	default:
		return "chat_id"
	}
}

// Send delivers a Feishu Interactive Card to a group chat (oc_...), user open_id (ou_...), or email.
func (p *FeishuAppProvider) Send(ctx context.Context, appID, appSecret, targetID, content string) error {
	targetID = strings.TrimSpace(targetID)
	if targetID == "" {
		return &ProviderError{Code: 404, Message: "未指定飞书接收群或成员 ID"}
	}
	cardBytes, err := json.Marshal(BuildFeishuCard(content))
	if err != nil {
		return err
	}
	payload, _ := json.Marshal(map[string]any{
		"receive_id": targetID,
		"msg_type":   "interactive",
		"content":    string(cardBytes),
	})
	recvType := inferFeishuReceiveIDType(targetID)
	endpoint := p.baseURL() + "/im/v1/messages?receive_id_type=" + url.QueryEscape(recvType)

	for attempt := 0; attempt < 2; attempt++ {
		tok, err := p.tenantAccessToken(ctx, appID, appSecret, attempt > 0)
		if err != nil {
			return err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
		if err != nil {
			return err
		}
		req.Header.Set("Authorization", "Bearer "+tok)
		req.Header.Set("Content-Type", "application/json; charset=utf-8")
		resp, err := p.httpClient().Do(req)
		if err != nil {
			return fmt.Errorf("飞书发送消息网络失败：%w", err)
		}
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		_ = resp.Body.Close()

		var out struct {
			Code int    `json:"code"`
			Msg  string `json:"msg"`
		}
		if err := json.Unmarshal(raw, &out); err != nil {
			return errors.New("飞书发送消息响应格式异常")
		}
		if out.Code == 99991663 && attempt == 0 {
			continue
		}
		if out.Code != 0 {
			return &ProviderError{Code: out.Code, Message: "飞书发送消息失败：" + out.Msg}
		}
		return nil
	}
	return errors.New("飞书发送消息失败")
}

// ReplyCard replies directly to a Feishu message ID with an Interactive Card.
func (p *FeishuAppProvider) ReplyCard(ctx context.Context, appID, appSecret, messageID, content string) error {
	_, err := p.ReplyCardWithID(ctx, appID, appSecret, messageID, content)
	return err
}

func (p *FeishuAppProvider) ReplyCardWithID(ctx context.Context, appID, appSecret, messageID, content string) (string, error) {
	messageID = strings.TrimSpace(messageID)
	if messageID == "" {
		return "", errors.New("messageID is required")
	}
	cardBytes, err := json.Marshal(BuildFeishuCard(content))
	if err != nil {
		return "", err
	}
	payload, _ := json.Marshal(map[string]any{
		"msg_type": "interactive",
		"content":  string(cardBytes),
	})
	endpoint := p.baseURL() + "/im/v1/messages/" + url.PathEscape(messageID) + "/reply"
	for attempt := 0; attempt < 2; attempt++ {
		tok, err := p.tenantAccessToken(ctx, appID, appSecret, attempt > 0)
		if err != nil {
			return "", err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
		if err != nil {
			return "", err
		}
		req.Header.Set("Authorization", "Bearer "+tok)
		req.Header.Set("Content-Type", "application/json; charset=utf-8")
		resp, err := p.httpClient().Do(req)
		if err != nil {
			return "", err
		}
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		_ = resp.Body.Close()
		var out struct {
			Code int    `json:"code"`
			Msg  string `json:"msg"`
			Data struct {
				MessageID string `json:"message_id"`
			} `json:"data"`
		}
		if json.Unmarshal(raw, &out) == nil {
			if out.Code == 99991663 && attempt == 0 {
				continue
			}
			if out.Code != 0 {
				return "", &ProviderError{Code: out.Code, Message: "飞书回复失败：" + out.Msg}
			}
			return strings.TrimSpace(out.Data.MessageID), nil
		}
		return "", nil
	}
	return "", errors.New("飞书回复消息失败")
}
