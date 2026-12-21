package notification

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestFeishuWebhookSignValidateAndSendCard(t *testing.T) {
	if err := ValidateFeishuWebhookURL("https://open.feishu.cn/open-apis/bot/v2/hook/abc123", false); err != nil {
		t.Fatalf("official feishu webhook should be accepted: %v", err)
	}
	if err := ValidateFeishuWebhookURL("https://evil.example.com/hook", false); err == nil {
		t.Fatal("non-feishu webhook host should be rejected by default")
	}

	var gotPayload map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&gotPayload); err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"code":0,"msg":"success"}`))
	}))
	defer srv.Close()

	p := NewFeishuWebhookProvider()
	p.AllowCustomHost = true
	fixedNow := time.Unix(1735000000, 0)
	p.Now = func() time.Time { return fixedNow }

	content := "### 关键工作同步 · 三人协作联调\n项目：零售运营 · 分支 `feat/collab-topics`\n直达任务：https://buddy.example.com/#collab:ct_123"
	if err := p.SendWebhook(context.Background(), srv.URL, "my-sign-secret", content); err != nil {
		t.Fatalf("SendWebhook failed: %v", err)
	}
	if gotPayload["msg_type"] != "interactive" {
		t.Fatalf("expected interactive card, got %v", gotPayload["msg_type"])
	}
	wantSign := FeishuWebhookSign("my-sign-secret", 1735000000)
	if gotPayload["sign"] != wantSign || gotPayload["timestamp"] != "1735000000" {
		t.Fatalf("unexpected signature: got (%v, %v), want %s", gotPayload["timestamp"], gotPayload["sign"], wantSign)
	}
	rawCard, _ := json.Marshal(gotPayload["card"])
	if !strings.Contains(string(rawCard), "打开 Webuddy 处理") || !strings.Contains(string(rawCard), "https://buddy.example.com/#collab:ct_123") {
		t.Fatalf("card missing action button/url: %s", string(rawCard))
	}
}

func TestFeishuAppProviderTokenCacheSessionsAndSend(t *testing.T) {
	var tokenCalls atomic.Int32
	var gotReceiveType string
	var gotReceiveID string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/auth/v3/tenant_access_token/internal":
			tokenCalls.Add(1)
			_, _ = w.Write([]byte(`{"code":0,"msg":"ok","tenant_access_token":"t-feishu-tok-1","expire":7200}`))
		case r.Method == http.MethodGet && r.URL.Path == "/im/v1/chats":
			if r.Header.Get("Authorization") != "Bearer t-feishu-tok-1" {
				http.Error(w, "unauthorized", 401)
				return
			}
			_, _ = w.Write([]byte(`{"code":0,"data":{"items":[{"chat_id":"oc_team_1","name":"产品研发协同群"}]}}`))
		case r.Method == http.MethodPost && r.URL.Path == "/im/v1/messages":
			gotReceiveType = r.URL.Query().Get("receive_id_type")
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			gotReceiveID, _ = body["receive_id"].(string)
			_, _ = w.Write([]byte(`{"code":0,"msg":"ok","data":{"message_id":"om_sent_1"}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	p := NewFeishuAppProvider()
	p.APIBase = srv.URL

	chats, err := p.Sessions(context.Background(), "cli_test_app", "sec_test")
	if err != nil || len(chats) != 1 || chats[0].ID != "oc_team_1" {
		t.Fatalf("unexpected sessions: chats=%+v err=%v", chats, err)
	}
	if err := p.Send(context.Background(), "cli_test_app", "sec_test", "oc_team_1", "### 待苏宁复核\nV1 已产出"); err != nil {
		t.Fatalf("Send to chat failed: %v", err)
	}
	if gotReceiveType != "chat_id" || gotReceiveID != "oc_team_1" {
		t.Fatalf("expected chat_id/oc_team_1, got %s/%s", gotReceiveType, gotReceiveID)
	}
	if err := p.Send(context.Background(), "cli_test_app", "sec_test", "ou_user_99", "### 待你签收\nV2 已复核"); err != nil {
		t.Fatalf("Send to open_id failed: %v", err)
	}
	if gotReceiveType != "open_id" || gotReceiveID != "ou_user_99" {
		t.Fatalf("expected open_id/ou_user_99, got %s/%s", gotReceiveType, gotReceiveID)
	}
	if tokenCalls.Load() != 1 {
		t.Fatalf("expected tenant_access_token to be cached (1 call), got %d", tokenCalls.Load())
	}
}
