package notification

import (
	"agentflow/internal/domain"
	"agentflow/internal/repo"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

func TestFeishuWSFrameRoundTripAndChunks(t *testing.T) {
	orig := FeishuWSFrame{
		SeqID:           42,
		LogID:           999,
		Service:         7,
		Method:          feishuWSFrameData,
		Headers:         []FeishuWSHeader{{Key: feishuWSHeaderType, Value: feishuWSMessageEvent}, {Key: feishuWSHeaderMessageID, Value: "m1"}},
		PayloadEncoding: "json",
		PayloadType:     "event",
		Payload:         []byte(`{"hello":"webuddy"}`),
		LogIDNew:        "log-abc-123",
	}
	raw := MarshalFeishuWSFrame(orig)
	got, err := UnmarshalFeishuWSFrame(raw)
	if err != nil {
		t.Fatalf("unmarshal failed: %v", err)
	}
	if got.SeqID != orig.SeqID || got.LogID != orig.LogID || got.Service != orig.Service || got.Method != orig.Method ||
		got.PayloadEncoding != orig.PayloadEncoding || got.PayloadType != orig.PayloadType ||
		string(got.Payload) != string(orig.Payload) || got.LogIDNew != orig.LogIDNew {
		t.Fatalf("frame round-trip mismatch: got=%+v orig=%+v", got, orig)
	}
	if got.HeaderValue(feishuWSHeaderType) != feishuWSMessageEvent || got.HeaderValue(feishuWSHeaderMessageID) != "m1" {
		t.Fatalf("headers mismatch: %+v", got.Headers)
	}

	cache := map[string]*feishuWSChunkBuffer{}
	if out, ok := combineFeishuWSChunk(cache, "m2", 2, 1, []byte("world")); ok || out != nil {
		t.Fatalf("expected incomplete chunk")
	}
	out, ok := combineFeishuWSChunk(cache, "m2", 2, 0, []byte("hello-"))
	if !ok || string(out) != "hello-world" {
		t.Fatalf("expected reassembled hello-world, got ok=%v out=%q", ok, string(out))
	}
}

func TestNotificationPublicURLFallbackToWebuddyPublicURL(t *testing.T) {
	t.Setenv("AGENTFLOW_PUBLIC_URL", "")
	t.Setenv("WEBUDDY_PUBLIC_URL", "https://buddy.cloudwaveai.cn/")
	store, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	svc := New(store)
	if svc.PublicURL != "https://buddy.cloudwaveai.cn" {
		t.Fatalf("expected PublicURL fallback to WEBUDDY_PUBLIC_URL, got %q", svc.PublicURL)
	}
}

func TestFeishuWSManagerLongConnectionReceivesEventAndAcks(t *testing.T) {
	store, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	proj := domain.Project{ID: "proj-ws", Key: "WS", Name: "WS 测试"}
	if err := store.PutProject(proj); err != nil {
		t.Fatal(err)
	}
	bot := domain.NotificationBot{
		ID:                 "bot-feishu-ws-1",
		ProjectID:          proj.ID,
		Provider:           domain.BotProviderFeishuApp,
		Name:               "Webuddy 飞书长连接测试",
		BotID:              "cli_ws_test_001",
		Enabled:            true,
		InteractionEnabled: true,
		SecretConfigured:   true,
	}
	if err := store.SaveNotificationBot(bot, "secret-ws-001"); err != nil {
		t.Fatal(err)
	}

	upgrader := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	ackCh := make(chan FeishuWSFrame, 1)
	eventBody := `{"schema":"2.0","header":{"event_id":"ev_ws_1","event_type":"im.message.receive_v1","app_id":"cli_ws_test_001"},"event":{"message":{"message_id":"om_1","chat_id":"oc_1","chat_type":"p2p","content":"{\"text\":\"/status\"}"}}}`

	var srvURL string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/callback/ws/endpoint":
			var reqBody map[string]string
			_ = json.NewDecoder(r.Body).Decode(&reqBody)
			if reqBody["AppID"] != "cli_ws_test_001" || reqBody["AppSecret"] != "secret-ws-001" {
				http.Error(w, "bad creds", http.StatusUnauthorized)
				return
			}
			wsURL := "ws" + strings.TrimPrefix(srvURL, "http") + "/ws?service_id=42"
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0,
				"msg":  "ok",
				"data": map[string]any{
					"URL": wsURL,
					"ClientConfig": map[string]int{
						"ReconnectCount":    -1,
						"ReconnectInterval": 5,
						"PingInterval":      60,
					},
				},
			})
		case "/ws":
			conn, err := upgrader.Upgrade(w, r, nil)
			if err != nil {
				return
			}
			defer conn.Close()
			push := FeishuWSFrame{
				SeqID:   101,
				LogID:   202,
				Service: 42,
				Method:  feishuWSFrameData,
				Headers: []FeishuWSHeader{
					{Key: feishuWSHeaderType, Value: feishuWSMessageEvent},
					{Key: feishuWSHeaderMessageID, Value: "msg-ws-1"},
					{Key: feishuWSHeaderSum, Value: "1"},
					{Key: feishuWSHeaderSeq, Value: "0"},
				},
				Payload: []byte(eventBody),
			}
			_ = conn.WriteMessage(websocket.BinaryMessage, MarshalFeishuWSFrame(push))
			_, rawAck, err := conn.ReadMessage()
			if err == nil {
				if ack, uErr := UnmarshalFeishuWSFrame(rawAck); uErr == nil {
					ackCh <- ack
				}
			}
			time.Sleep(200 * time.Millisecond)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	srvURL = srv.URL

	mgr := NewFeishuWSManager(store, NewFeishuAppProvider())
	mgr.EndpointURL = srv.URL + "/callback/ws/endpoint"

	var mu sync.Mutex
	var gotEvents []string
	gotCh := make(chan struct{}, 1)
	mgr.OnEvent = func(_ context.Context, b domain.NotificationBot, evType string, raw []byte) error {
		mu.Lock()
		gotEvents = append(gotEvents, b.BotID+"|"+evType+"|"+string(raw))
		mu.Unlock()
		select {
		case gotCh <- struct{}{}:
		default:
		}
		return nil
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	mgr.Start(ctx)

	select {
	case <-gotCh:
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for Feishu WS event; status=%+v", mgr.Status())
	}
	select {
	case ack := <-ackCh:
		if ack.SeqID != 101 || !strings.Contains(string(ack.Payload), `"code":200`) || ack.HeaderValue(feishuWSHeaderBizRT) == "" {
			t.Fatalf("unexpected ACK frame: %+v payload=%s", ack, string(ack.Payload))
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for Feishu WS ACK frame")
	}

	statuses := mgr.Status()
	if len(statuses) != 1 || !statuses[0].Connected || statuses[0].EventsHandled != 1 {
		t.Fatalf("unexpected WS status: %+v", statuses)
	}
}

func TestFeishuWSEventHandlerErrorReturnsCode500AndProviderErrorLabel(t *testing.T) {
	store, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	proj := domain.Project{ID: "proj-ws-err", Key: "WSE", Name: "WS 错误测试"}
	if err := store.PutProject(proj); err != nil {
		t.Fatal(err)
	}
	bot := domain.NotificationBot{
		ID:                 "bot-feishu-ws-err",
		ProjectID:          proj.ID,
		Provider:           domain.BotProviderFeishuApp,
		Name:               "Webuddy WS 错误测试",
		BotID:              "cli_ws_err_001",
		Enabled:            true,
		InteractionEnabled: true,
		SecretConfigured:   true,
	}
	if err := store.SaveNotificationBot(bot, "secret-ws-err"); err != nil {
		t.Fatal(err)
	}

	upgrader := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	ackCh := make(chan FeishuWSFrame, 1)
	var srvURL string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/callback/ws/endpoint":
			wsURL := "ws" + strings.TrimPrefix(srvURL, "http") + "/ws?service_id=43"
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0,
				"data": map[string]any{
					"URL":          wsURL,
					"ClientConfig": map[string]int{"ReconnectCount": -1, "ReconnectInterval": 5, "PingInterval": 60},
				},
			})
		case "/ws":
			conn, err := upgrader.Upgrade(w, r, nil)
			if err != nil {
				return
			}
			defer conn.Close()
			push := FeishuWSFrame{
				SeqID:   201,
				LogID:   202,
				Service: 43,
				Method:  feishuWSFrameData,
				Headers: []FeishuWSHeader{
					{Key: feishuWSHeaderType, Value: feishuWSMessageEvent},
					{Key: feishuWSHeaderMessageID, Value: "msg-ws-err-1"},
					{Key: feishuWSHeaderSum, Value: "1"},
					{Key: feishuWSHeaderSeq, Value: "0"},
				},
				Payload: []byte(`{"schema":"2.0","header":{"event_id":"ev_err_1","event_type":"im.message.receive_v1"}}`),
			}
			_ = conn.WriteMessage(websocket.BinaryMessage, MarshalFeishuWSFrame(push))
			_, rawAck, err := conn.ReadMessage()
			if err == nil {
				if ack, uErr := UnmarshalFeishuWSFrame(rawAck); uErr == nil {
					ackCh <- ack
				}
			}
			time.Sleep(150 * time.Millisecond)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	srvURL = srv.URL

	mgr := NewFeishuWSManager(store, NewFeishuAppProvider())
	mgr.EndpointURL = srv.URL + "/callback/ws/endpoint"
	mgr.OnEvent = func(_ context.Context, _ domain.NotificationBot, _ string, _ []byte) error {
		return errors.New("simulated reply delivery failure")
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	mgr.Start(ctx)

	select {
	case ack := <-ackCh:
		if !strings.Contains(string(ack.Payload), `"code":500`) {
			t.Fatalf("P1-4 REPRODUCED: expected {\"code\":500} on WS OnEvent error, got %s", string(ack.Payload))
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for Feishu WS error ACK frame")
	}

	feishuErr := &ProviderError{Code: 888, Message: "飞书回复失败：simulated interruption"}
	if strings.Contains(feishuErr.Error(), "企业微信") {
		t.Fatalf("Feishu ProviderError mislabeled as WeCom: %s", feishuErr.Error())
	}
}
