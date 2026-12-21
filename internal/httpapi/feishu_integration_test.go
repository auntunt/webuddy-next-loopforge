package httpapi

import (
	"agentflow/internal/domain"
	"agentflow/internal/engine"
	"agentflow/internal/notification"
	"agentflow/internal/repo"
	"agentflow/internal/runtime"
	"agentflow/internal/tracker"
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestFeishuWebhookBotWorkspaceNotifyAndEventsCallback(t *testing.T) {
	t.Setenv("AGENTFLOW_AUTH_REQUIRED", "0")
	t.Setenv("WEBUDDY_FEISHU_ALLOW_CUSTOM_WEBHOOK_HOST", "1")

	var mu sync.Mutex
	var webhookHits []map[string]any
	var appReplies []string

	feishuSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/webhook/team":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			webhookHits = append(webhookHits, body)
			mu.Unlock()
			_, _ = w.Write([]byte(`{"code":0,"msg":"ok"}`))
		case r.URL.Path == "/auth/v3/tenant_access_token/internal":
			_, _ = w.Write([]byte(`{"code":0,"tenant_access_token":"tok-app","expire":7200}`))
		case strings.HasPrefix(r.URL.Path, "/im/v1/messages/") && strings.HasSuffix(r.URL.Path, "/reply"):
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			appReplies = append(appReplies, body["content"].(string))
			mu.Unlock()
			_, _ = w.Write([]byte(`{"code":0,"msg":"ok"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer feishuSrv.Close()

	store, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	proj := domain.Project{ID: "proj-feishu", Key: "FS", Name: "飞书协同测试"}
	if err := store.PutProject(proj); err != nil {
		t.Fatal(err)
	}

	notifSvc := notification.New(store)
	notifSvc.PublicURL = "https://buddy.example.com"
	notifSvc.FeishuWebhook.AllowCustomHost = true
	notifSvc.FeishuApp.APIBase = feishuSrv.URL

	srv := NewWithNotifications(store, engine.New(store, runtime.NewManager(filepath.Join(t.TempDir(), "ws"))), tracker.NewService(), "", "", notifSvc)

	doJSON := func(method, path string, payload any) *httptest.ResponseRecorder {
		var body []byte
		if payload != nil {
			body, _ = json.Marshal(payload)
		}
		req := httptest.NewRequest(method, "http://example.com"+path, bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", "http://example.com")
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, req)
		return w
	}

	// 1. Create a Feishu Webhook bot (no secret required; auto-ready).
	createW := doJSON("POST", "/api/notification-bots", map[string]any{
		"projectId":  proj.ID,
		"provider":   "feishu_webhook",
		"name":       "飞书研发群",
		"webhookUrl": feishuSrv.URL + "/webhook/team",
		"enabled":    true,
	})
	if createW.Code != http.StatusOK {
		t.Fatalf("create feishu webhook bot failed (%d): %s", createW.Code, createW.Body.String())
	}
	var whBot domain.NotificationBot
	_ = json.Unmarshal(createW.Body.Bytes(), &whBot)
	if whBot.Target == nil || whBot.Health != "ready" {
		t.Fatalf("expected auto-bound ready webhook bot, got %+v", whBot)
	}

	// 2. Send test card directly to Feishu Webhook.
	testW := doJSON("POST", "/api/notification-bots/"+whBot.ID+"/test", nil)
	if testW.Code != http.StatusOK {
		t.Fatalf("test feishu webhook failed (%d): %s", testW.Code, testW.Body.String())
	}

	// 3. Push a cross-device key workspace sync with notifyTeam=true and drain queue.
	syncW := doJSON("POST", "/api/collab/workspace-sessions/sync", map[string]any{
		"projectId":    proj.ID,
		"repoName":     "intel-system",
		"deviceId":     "dev-win-1",
		"deviceName":   "Windows 工作站",
		"deviceOs":     "windows",
		"branch":       "feat/feishu",
		"headSha":      "abcdef123456",
		"dirty":        true,
		"dirtySummary": "3 个未提交改动",
		"title":        "Windows 端飞书打通",
		"summary":      "ConPTY 与跨设备工作区同步已完成",
		"keyWork":      true,
		"notifyTeam":   true,
	})
	if syncW.Code != http.StatusOK {
		t.Fatalf("workspace sync failed (%d): %s", syncW.Code, syncW.Body.String())
	}
	processed, err := notifSvc.ProcessOne(context.Background())
	if err != nil || !processed {
		t.Fatalf("expected notification delivery to process: processed=%v err=%v", processed, err)
	}
	mu.Lock()
	hitCount := len(webhookHits)
	mu.Unlock()
	if hitCount != 2 {
		t.Fatalf("expected 2 Feishu webhook hits (test + workspace sync), got %d", hitCount)
	}

	// 4. Register a Feishu App bot and verify Event Callback (url_verification + message -> topic + /status).
	appBotW := doJSON("POST", "/api/notification-bots", map[string]any{
		"projectId":         proj.ID,
		"provider":          "feishu_app",
		"name":              "飞书应用助手",
		"botId":             "cli_webuddy_demo",
		"secret":            "app-secret-demo",
		"verificationToken": "vtok_secret_123",
		"enabled":           true,
	})
	if appBotW.Code != http.StatusOK {
		t.Fatalf("create feishu app bot failed (%d): %s", appBotW.Code, appBotW.Body.String())
	}

	// 4a. URL Verification Challenge
	chalW := doJSON("POST", "/api/integrations/feishu/events", map[string]any{
		"type":      "url_verification",
		"challenge": "chal_xyz_789",
		"token":     "vtok_secret_123",
	})
	if chalW.Code != http.StatusOK || !strings.Contains(chalW.Body.String(), "chal_xyz_789") {
		t.Fatalf("feishu url_verification failed (%d): %s", chalW.Code, chalW.Body.String())
	}

	// 4b. Incoming Feishu message creates a real Webuddy CollabTopic & replies with card!
	msgW := doJSON("POST", "/api/integrations/feishu/events", map[string]any{
		"schema": "2.0",
		"header": map[string]any{
			"event_id":   "ev_001",
			"event_type": "im.message.receive_v1",
			"token":      "vtok_secret_123",
			"app_id":     "cli_webuddy_demo",
		},
		"event": map[string]any{
			"sender": map[string]any{"sender_id": map[string]any{"open_id": "ou_sender_1"}},
			"message": map[string]any{
				"message_id":   "om_msg_1",
				"chat_id":      "oc_chat_1",
				"chat_type":    "group",
				"message_type": "text",
				"content":      `{"text":"@_user_1 请整理本周 Windows 桌面端发版清单"}`,
			},
		},
	})
	if msgW.Code != http.StatusOK || !strings.Contains(msgW.Body.String(), "created_topic") {
		t.Fatalf("feishu message->topic failed (%d): %s", msgW.Code, msgW.Body.String())
	}

	// 4c. /status command returns live project topics + synced cross-device work.
	statusW := doJSON("POST", "/api/integrations/feishu/events", map[string]any{
		"schema": "2.0",
		"header": map[string]any{
			"event_id":   "ev_002",
			"event_type": "im.message.receive_v1",
			"token":      "vtok_secret_123",
			"app_id":     "cli_webuddy_demo",
		},
		"event": map[string]any{
			"sender": map[string]any{"sender_id": map[string]any{"open_id": "ou_sender_1"}},
			"message": map[string]any{
				"message_id":   "om_msg_2",
				"chat_id":      "oc_chat_1",
				"chat_type":    "group",
				"message_type": "text",
				"content":      `{"text":"@_user_1 /status"}`,
			},
		},
	})
	if statusW.Code != http.StatusOK || !strings.Contains(statusW.Body.String(), `"action":"status"`) {
		t.Fatalf("feishu /status failed (%d): %s", statusW.Code, statusW.Body.String())
	}
	mu.Lock()
	replyCount := len(appReplies)
	statusReply := ""
	if replyCount >= 2 {
		statusReply = appReplies[1]
	}
	mu.Unlock()
	if replyCount != 2 || !strings.Contains(statusReply, "Windows 端飞书打通") || !strings.Contains(statusReply, "Windows 桌面端发版清单") {
		t.Fatalf("unexpected Feishu replies (count=%d): %v", replyCount, appReplies)
	}
}
