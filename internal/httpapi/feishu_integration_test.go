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
	"time"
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

func TestFeishuCoordinatorCommandsAndWebSocketFlow(t *testing.T) {
	t.Setenv("AGENTFLOW_AUTH_REQUIRED", "0")

	var mu sync.Mutex
	var replies []string

	feishuSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/auth/v3/tenant_access_token/internal":
			_, _ = w.Write([]byte(`{"code":0,"tenant_access_token":"tok-coord","expire":7200}`))
		case strings.HasPrefix(r.URL.Path, "/im/v1/messages/") && strings.HasSuffix(r.URL.Path, "/reply"):
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			replies = append(replies, body["content"].(string))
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

	proj := domain.Project{ID: "intel-system", Key: "IS", Name: "intel-system"}
	if err := store.PutProject(proj); err != nil {
		t.Fatal(err)
	}
	user, err := store.CreateLocalAccount("liyibin", "pass123456", true)
	if err != nil {
		t.Fatal(err)
	}
	// Register live Windows & MacBook devices.
	now := time.Now().UTC()
	for _, dev := range []domain.CollabDevice{
		{ID: "dev_win_laptop", OwnerUserID: user.ID, OwnerName: "李逸斌", Name: "laptop", OS: "windows", Arch: "amd64", Tools: []string{"claude", "cursor-agent", "shell"}, Status: "online", LastSeenAt: now},
		{ID: "dev_mac_pro", OwnerUserID: user.ID, OwnerName: "李逸斌", Name: "liyibindeMacBook-Pro", OS: "darwin", Arch: "arm64", Tools: []string{"claude", "codex", "shell"}, Status: "online", LastSeenAt: now},
	} {
		if _, err := store.UpsertCollabDevice(dev); err != nil {
			t.Fatal(err)
		}
	}

	notifSvc := notification.New(store)
	notifSvc.PublicURL = "https://buddy.cloudwaveai.cn"
	notifSvc.FeishuApp.APIBase = feishuSrv.URL
	srv := NewWithNotifications(store, engine.New(store, runtime.NewManager(filepath.Join(t.TempDir(), "ws"))), tracker.NewService(), "", "", notifSvc)

	bot := domain.NotificationBot{
		ID:                 "bot-feishu-coord",
		ProjectID:          proj.ID,
		OwnerID:            user.ID,
		Provider:           domain.BotProviderFeishuApp,
		Name:               "Webuddy 飞书协作助手",
		BotID:              "cli_webuddy_coord",
		VerificationToken:  "vtok_coord",
		Enabled:            true,
		InteractionEnabled: true,
		SecretConfigured:   true,
	}
	if err := store.SaveNotificationBot(bot, "secret-coord"); err != nil {
		t.Fatal(err)
	}

	sendWS := func(evID, chatType, text string) {
		t.Helper()
		contentJSON, _ := json.Marshal(map[string]string{"text": text})
		evRaw, _ := json.Marshal(map[string]any{
			"schema": "2.0",
			"header": map[string]any{
				"event_id":   evID,
				"event_type": "im.message.receive_v1",
				"app_id":     bot.BotID,
			},
			"event": map[string]any{
				"sender": map[string]any{"sender_type": "user", "sender_id": map[string]any{"open_id": "ou_liyibin"}},
				"message": map[string]any{
					"message_id":   "om_" + evID,
					"chat_id":      "oc_p2p_1",
					"chat_type":    chatType,
					"message_type": "text",
					"content":      string(contentJSON),
				},
			},
		})
		if err := notifSvc.OnFeishuEvent(context.Background(), bot, "event", evRaw); err != nil {
			t.Fatalf("OnFeishuEvent(%s) failed: %v", evID, err)
		}
	}
	lastReply := func() string {
		mu.Lock()
		defer mu.Unlock()
		if len(replies) == 0 {
			return ""
		}
		return replies[len(replies)-1]
	}

	// 1. Unmentioned group chatter must be ignored (0 replies, 0 topics).
	sendWS("ev_chatter", "group", "中午吃什么？")
	if got := lastReply(); got != "" {
		t.Fatalf("expected unmentioned group chatter to be ignored, got %s", got)
	}

	// 2. /help and /devices list live Windows + MacBook devices.
	sendWS("ev_help", "p2p", "帮助")
	if !strings.Contains(lastReply(), "Webuddy 飞书协作助手") {
		t.Fatalf("unexpected help reply: %s", lastReply())
	}
	sendWS("ev_devs", "p2p", "设备")
	if !strings.Contains(lastReply(), "laptop") || !strings.Contains(lastReply(), "windows/amd64") || !strings.Contains(lastReply(), "liyibindeMacBook-Pro") {
		t.Fatalf("unexpected devices reply: %s", lastReply())
	}

	// 3. Natural language P2P message creates real collab topic.
	sendWS("ev_create", "p2p", "#intel-system 给抓取流水线增加超时统计")
	topics, err := store.ListCollabTopics(proj.ID)
	if err != nil || len(topics) != 1 {
		t.Fatalf("expected 1 created topic, got %d err=%v", len(topics), err)
	}
	topic := topics[0]
	shortID := feishuShortID(topic.ID)
	if !strings.Contains(lastReply(), shortID) || !strings.Contains(lastReply(), "https://buddy.cloudwaveai.cn/#collab:") {
		t.Fatalf("expected shortID & deep link in create reply: %s", lastReply())
	}

	// 4. Dispatch to Windows laptop right from Feishu!
	sendWS("ev_disp", "p2p", "派发 laptop claude "+shortID)
	if !strings.Contains(lastReply(), "已派发任务到执行设备") || !strings.Contains(lastReply(), "laptop") {
		t.Fatalf("unexpected dispatch reply: %s", lastReply())
	}

	// 5. Simulate blocking question from Windows agent -> reply from Feishu!
	doJSON := func(method, path string, payload any) *httptest.ResponseRecorder {
		body, _ := json.Marshal(payload)
		req := httptest.NewRequest(method, "http://example.com"+path, bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", "http://example.com")
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, req)
		return w
	}
	if w := doJSON("POST", "/api/collab/topics/"+topic.ID+"/loop-events", map[string]any{
		"eventId": "evq-fs-1", "kind": "question", "status": "waiting_human", "round": 1,
		"questionId": "q_timeout_unit", "question": "超时统计单位用秒还是毫秒？",
	}); w.Code != 200 {
		t.Fatalf("post question failed (%d): %s", w.Code, w.Body.String())
	}
	sendWS("ev_reply", "p2p", "回复 "+shortID+" 统一使用毫秒并在摘要里折算秒")
	if !strings.Contains(lastReply(), "已提交答复并唤醒执行端") {
		t.Fatalf("unexpected reply-question card: %s", lastReply())
	}

	// 6. Simulate V1 candidate -> return from Feishu -> V2 candidate -> approve -> signoff from Feishu!
	if w := doJSON("POST", "/api/collab/topics/"+topic.ID+"/candidates", map[string]any{
		"commitOrRef": "111aaaa", "versionLabel": "V1", "targetEnv": "local_sample", "evidenceSummary": "V1 初版超时统计",
	}); w.Code != 201 {
		t.Fatalf("register V1 failed (%d): %s", w.Code, w.Body.String())
	}
	sendWS("ev_ret", "p2p", "退回 "+shortID+" 请补齐零值边界单测")
	if !strings.Contains(lastReply(), "已退回返修") {
		t.Fatalf("unexpected return card: %s", lastReply())
	}
	if w := doJSON("POST", "/api/collab/topics/"+topic.ID+"/loop-events", map[string]any{
		"eventId":     "ev-v2-out",
		"kind":        "outcome",
		"deviceId":    "dev_win_laptop",
		"round":       2,
		"source":      "loop",
		"status":      "review",
		"commitOrRef": "222bbbb",
		"targetEnv":   "local_sample",
		"summary":     "V2 补齐边界单测全部通过",
		"files":       []map[string]any{{"path": "intel/auto.py", "change": "modified"}},
		"checks":      []map[string]any{{"name": "unit", "status": "passed"}},
	}); w.Code != 200 {
		t.Fatalf("deliver V2 loop outcome failed (%d): %s", w.Code, w.Body.String())
	}
	// Designate formal reviewer and verify PR3 gate is enforced even via Feishu!
	freshTopic, ok, err := store.GetCollabTopic(topic.ID)
	if err != nil || !ok {
		t.Fatalf("get topic failed: ok=%v err=%v", ok, err)
	}
	freshTopic.ReviewerUserID = user.ID
	freshTopic.ReviewerName = "李逸斌"
	if _, err := store.UpdateCollabTopic(freshTopic); err != nil {
		t.Fatalf("set reviewer failed: %v", err)
	}
	sendWS("ev_acc_blocked", "p2p", "签收 "+shortID+" 试图跳过复核")
	if !strings.Contains(lastReply(), "业务签收未放行") || !strings.Contains(lastReply(), "复核") {
		t.Fatalf("expected PR3 formal review gate to block signoff before approval, got: %s", lastReply())
	}
	sendWS("ev_app", "p2p", "复核通过 "+shortID+" 边界单测已核验")
	if !strings.Contains(lastReply(), "正式复核已通过") {
		t.Fatalf("unexpected formal review card: %s", lastReply())
	}
	sendWS("ev_acc", "p2p", "签收 "+shortID+" 业务验收通过")
	if !strings.Contains(lastReply(), "业务验收已签收完成") {
		t.Fatalf("unexpected accept card: %s", lastReply())
	}
}
