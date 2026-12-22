package notification

import (
	"agentflow/internal/domain"
	"agentflow/internal/repo"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
	"google.golang.org/protobuf/encoding/protowire"
)

const (
	feishuWSFrameControl int32 = 0
	feishuWSFrameData    int32 = 1

	feishuWSHeaderType      = "type"
	feishuWSHeaderMessageID = "message_id"
	feishuWSHeaderSum       = "sum"
	feishuWSHeaderSeq       = "seq"
	feishuWSHeaderBizRT     = "biz_rt"

	feishuWSMessagePing  = "ping"
	feishuWSMessagePong  = "pong"
	feishuWSMessageEvent = "event"
	feishuWSMessageCard  = "card"
)

// FeishuWSHeader mirrors Feishu Open Platform pbbp2.Header (field 1=key, 2=value).
type FeishuWSHeader struct {
	Key   string
	Value string
}

// FeishuWSFrame mirrors Feishu Open Platform pbbp2.Frame wire schema.
type FeishuWSFrame struct {
	SeqID           uint64
	LogID           uint64
	Service         int32
	Method          int32
	Headers         []FeishuWSHeader
	PayloadEncoding string
	PayloadType     string
	Payload         []byte
	LogIDNew        string
}

func (f *FeishuWSFrame) HeaderValue(key string) string {
	for _, h := range f.Headers {
		if h.Key == key {
			return h.Value
		}
	}
	return ""
}

func (f *FeishuWSFrame) SetHeader(key, value string) {
	for i := range f.Headers {
		if f.Headers[i].Key == key {
			f.Headers[i].Value = value
			return
		}
	}
	f.Headers = append(f.Headers, FeishuWSHeader{Key: key, Value: value})
}

// MarshalFeishuWSFrame encodes a FeishuWSFrame in pbbp2 protobuf wire format.
func MarshalFeishuWSFrame(f FeishuWSFrame) []byte {
	var b []byte
	b = protowire.AppendTag(b, 1, protowire.VarintType)
	b = protowire.AppendVarint(b, f.SeqID)
	b = protowire.AppendTag(b, 2, protowire.VarintType)
	b = protowire.AppendVarint(b, f.LogID)
	b = protowire.AppendTag(b, 3, protowire.VarintType)
	b = protowire.AppendVarint(b, uint64(int64(f.Service)))
	b = protowire.AppendTag(b, 4, protowire.VarintType)
	b = protowire.AppendVarint(b, uint64(int64(f.Method)))
	for _, h := range f.Headers {
		var hb []byte
		hb = protowire.AppendTag(hb, 1, protowire.BytesType)
		hb = protowire.AppendString(hb, h.Key)
		hb = protowire.AppendTag(hb, 2, protowire.BytesType)
		hb = protowire.AppendString(hb, h.Value)
		b = protowire.AppendTag(b, 5, protowire.BytesType)
		b = protowire.AppendBytes(b, hb)
	}
	if f.PayloadEncoding != "" {
		b = protowire.AppendTag(b, 6, protowire.BytesType)
		b = protowire.AppendString(b, f.PayloadEncoding)
	}
	if f.PayloadType != "" {
		b = protowire.AppendTag(b, 7, protowire.BytesType)
		b = protowire.AppendString(b, f.PayloadType)
	}
	if len(f.Payload) > 0 {
		b = protowire.AppendTag(b, 8, protowire.BytesType)
		b = protowire.AppendBytes(b, f.Payload)
	}
	if f.LogIDNew != "" {
		b = protowire.AppendTag(b, 9, protowire.BytesType)
		b = protowire.AppendString(b, f.LogIDNew)
	}
	return b
}

// UnmarshalFeishuWSFrame decodes a FeishuWSFrame from pbbp2 protobuf wire bytes.
func UnmarshalFeishuWSFrame(raw []byte) (FeishuWSFrame, error) {
	var f FeishuWSFrame
	b := raw
	for len(b) > 0 {
		num, typ, n := protowire.ConsumeTag(b)
		if n < 0 {
			return f, protowire.ParseError(n)
		}
		b = b[n:]
		switch num {
		case 1:
			v, m := protowire.ConsumeVarint(b)
			if m < 0 {
				return f, protowire.ParseError(m)
			}
			f.SeqID = v
			b = b[m:]
		case 2:
			v, m := protowire.ConsumeVarint(b)
			if m < 0 {
				return f, protowire.ParseError(m)
			}
			f.LogID = v
			b = b[m:]
		case 3:
			v, m := protowire.ConsumeVarint(b)
			if m < 0 {
				return f, protowire.ParseError(m)
			}
			f.Service = int32(v)
			b = b[m:]
		case 4:
			v, m := protowire.ConsumeVarint(b)
			if m < 0 {
				return f, protowire.ParseError(m)
			}
			f.Method = int32(v)
			b = b[m:]
		case 5:
			hb, m := protowire.ConsumeBytes(b)
			if m < 0 {
				return f, protowire.ParseError(m)
			}
			h, err := unmarshalFeishuWSHeader(hb)
			if err != nil {
				return f, err
			}
			f.Headers = append(f.Headers, h)
			b = b[m:]
		case 6:
			v, m := protowire.ConsumeString(b)
			if m < 0 {
				return f, protowire.ParseError(m)
			}
			f.PayloadEncoding = v
			b = b[m:]
		case 7:
			v, m := protowire.ConsumeString(b)
			if m < 0 {
				return f, protowire.ParseError(m)
			}
			f.PayloadType = v
			b = b[m:]
		case 8:
			v, m := protowire.ConsumeBytes(b)
			if m < 0 {
				return f, protowire.ParseError(m)
			}
			f.Payload = append([]byte(nil), v...)
			b = b[m:]
		case 9:
			v, m := protowire.ConsumeString(b)
			if m < 0 {
				return f, protowire.ParseError(m)
			}
			f.LogIDNew = v
			b = b[m:]
		default:
			m := protowire.ConsumeFieldValue(num, typ, b)
			if m < 0 {
				return f, protowire.ParseError(m)
			}
			b = b[m:]
		}
	}
	return f, nil
}

func unmarshalFeishuWSHeader(raw []byte) (FeishuWSHeader, error) {
	var h FeishuWSHeader
	b := raw
	for len(b) > 0 {
		num, typ, n := protowire.ConsumeTag(b)
		if n < 0 {
			return h, protowire.ParseError(n)
		}
		b = b[n:]
		switch num {
		case 1:
			v, m := protowire.ConsumeString(b)
			if m < 0 {
				return h, protowire.ParseError(m)
			}
			h.Key = v
			b = b[m:]
		case 2:
			v, m := protowire.ConsumeString(b)
			if m < 0 {
				return h, protowire.ParseError(m)
			}
			h.Value = v
			b = b[m:]
		default:
			m := protowire.ConsumeFieldValue(num, typ, b)
			if m < 0 {
				return h, protowire.ParseError(m)
			}
			b = b[m:]
		}
	}
	return h, nil
}

type feishuWSClientConfig struct {
	ReconnectCount    int `json:"ReconnectCount"`
	ReconnectInterval int `json:"ReconnectInterval"`
	ReconnectNonce    int `json:"ReconnectNonce"`
	PingInterval      int `json:"PingInterval"`
}

type feishuWSEndpointResponse struct {
	Code int    `json:"code"`
	Msg  string `json:"msg"`
	Data struct {
		URL          string               `json:"URL"`
		ClientConfig feishuWSClientConfig `json:"ClientConfig"`
	} `json:"data"`
}

// FeishuWSBotStatus reports live long-connection diagnostics for a configured Feishu App bot.
type FeishuWSBotStatus struct {
	AppID         string     `json:"appId"`
	BotID         string     `json:"botId"`
	BotName       string     `json:"botName"`
	ProjectID     string     `json:"projectId"`
	Connected     bool       `json:"connected"`
	LastError     string     `json:"lastError,omitempty"`
	ConnectedAt   *time.Time `json:"connectedAt,omitempty"`
	LastEventAt   *time.Time `json:"lastEventAt,omitempty"`
	LastPongAt    *time.Time `json:"lastPongAt,omitempty"`
	EventsHandled int64      `json:"eventsHandled"`
	Reconnects    int64      `json:"reconnects"`
}

// FeishuEventHandler processes an incoming raw JSON event payload received over WebSocket.
type FeishuEventHandler func(ctx context.Context, bot domain.NotificationBot, eventType string, rawPayload []byte) error

type feishuWSChunkBuffer struct {
	parts     [][]byte
	received  int
	createdAt time.Time
}

type feishuWSWorker struct {
	bot      domain.NotificationBot
	secret   string
	credHash [32]byte
	cancel   context.CancelFunc

	mu            sync.RWMutex
	connected     bool
	lastError     string
	connectedAt   *time.Time
	lastEventAt   *time.Time
	lastPongAt    *time.Time
	eventsHandled int64
	reconnects    int64
}

func (w *feishuWSWorker) status() FeishuWSBotStatus {
	w.mu.RLock()
	defer w.mu.RUnlock()
	return FeishuWSBotStatus{
		AppID:         w.bot.BotID,
		BotID:         w.bot.ID,
		BotName:       w.bot.Name,
		ProjectID:     w.bot.ProjectID,
		Connected:     w.connected,
		LastError:     w.lastError,
		ConnectedAt:   w.connectedAt,
		LastEventAt:   w.lastEventAt,
		LastPongAt:    w.lastPongAt,
		EventsHandled: w.eventsHandled,
		Reconnects:    w.reconnects,
	}
}

// FeishuWSManager maintains persistent official Feishu Long Connections (wss://)
// for all enabled feishu_app bots with InteractionEnabled=true so inbound Feishu
// coordination works behind SSO/NAT without exposing a public webhook URL.
type FeishuWSManager struct {
	Store       *repo.Store
	FeishuApp   *FeishuAppProvider
	EndpointURL string // optional override (mainly for unit tests)
	HTTP        *http.Client
	Dialer      *websocket.Dialer
	OnEvent     FeishuEventHandler

	mu      sync.Mutex
	rootCtx context.Context
	syncCh  chan struct{}
	workers map[string]*feishuWSWorker // keyed by Feishu AppID (bot.BotID)
}

func NewFeishuWSManager(store *repo.Store, app *FeishuAppProvider) *FeishuWSManager {
	return &FeishuWSManager{
		Store:     store,
		FeishuApp: app,
		HTTP:      &http.Client{Timeout: 15 * time.Second},
		Dialer:    &websocket.Dialer{HandshakeTimeout: 15 * time.Second, Proxy: http.ProxyFromEnvironment},
		syncCh:    make(chan struct{}, 1),
		workers:   map[string]*feishuWSWorker{},
	}
}

func (m *FeishuWSManager) Start(ctx context.Context) {
	m.mu.Lock()
	m.rootCtx = ctx
	m.mu.Unlock()
	go func() {
		m.reconcile(ctx)
		ticker := time.NewTicker(15 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				m.stopAll()
				return
			case <-m.syncCh:
				m.reconcile(ctx)
			case <-ticker.C:
				m.reconcile(ctx)
			}
		}
	}()
}

// Sync requests an immediate reconciliation against the database (e.g. after bot save/delete).
func (m *FeishuWSManager) Sync() {
	if m == nil {
		return
	}
	select {
	case m.syncCh <- struct{}{}:
	default:
	}
}

// Status returns live connection diagnostics for all managed Feishu App bots.
func (m *FeishuWSManager) Status() []FeishuWSBotStatus {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]FeishuWSBotStatus, 0, len(m.workers))
	for _, w := range m.workers {
		out = append(out, w.status())
	}
	return out
}

func (m *FeishuWSManager) stopAll() {
	m.mu.Lock()
	defer m.mu.Unlock()
	for appID, w := range m.workers {
		if w.cancel != nil {
			w.cancel()
		}
		delete(m.workers, appID)
	}
}

func (m *FeishuWSManager) desiredBots() map[string]struct {
	bot    domain.NotificationBot
	secret string
} {
	want := map[string]struct {
		bot    domain.NotificationBot
		secret string
	}{}
	if m.Store == nil {
		return want
	}
	for _, p := range m.Store.Projects() {
		bots, err := m.Store.NotificationBots(p.ID)
		if err != nil {
			continue
		}
		for _, b := range bots {
			if !b.Enabled || !b.InteractionEnabled || b.NormalizedProvider() != domain.BotProviderFeishuApp {
				continue
			}
			appID := strings.TrimSpace(b.BotID)
			if appID == "" {
				continue
			}
			secret, err := m.Store.BotCredential(b.ID)
			if err != nil || strings.TrimSpace(secret) == "" {
				continue
			}
			if _, exists := want[appID]; !exists {
				want[appID] = struct {
					bot    domain.NotificationBot
					secret string
				}{bot: b, secret: strings.TrimSpace(secret)}
			}
		}
	}
	return want
}

func (m *FeishuWSManager) reconcile(ctx context.Context) {
	if ctx == nil || ctx.Err() != nil {
		return
	}
	want := m.desiredBots()
	m.mu.Lock()
	defer m.mu.Unlock()

	for appID, w := range m.workers {
		target, keep := want[appID]
		if !keep {
			if w.cancel != nil {
				w.cancel()
			}
			delete(m.workers, appID)
			continue
		}
		newHash := sha256.Sum256([]byte(target.secret))
		if w.credHash != newHash || w.bot.ID != target.bot.ID || w.bot.ProjectID != target.bot.ProjectID {
			if w.cancel != nil {
				w.cancel()
			}
			delete(m.workers, appID)
		}
	}
	for appID, target := range want {
		if _, running := m.workers[appID]; running {
			continue
		}
		wCtx, cancel := context.WithCancel(ctx)
		w := &feishuWSWorker{
			bot:      target.bot,
			secret:   target.secret,
			credHash: sha256.Sum256([]byte(target.secret)),
			cancel:   cancel,
		}
		m.workers[appID] = w
		go m.runWorker(wCtx, w)
	}
}

func (m *FeishuWSManager) wsEndpointURL() string {
	if custom := strings.TrimSpace(m.EndpointURL); custom != "" {
		return custom
	}
	base := defaultFeishuAPIBase
	if m.FeishuApp != nil {
		base = m.FeishuApp.baseURL()
	}
	base = strings.TrimRight(base, "/")
	if strings.HasSuffix(base, "/open-apis") {
		base = strings.TrimSuffix(base, "/open-apis")
	}
	return base + "/callback/ws/endpoint"
}

func (m *FeishuWSManager) fetchEndpoint(ctx context.Context, appID, appSecret string) (string, feishuWSClientConfig, error) {
	payload, _ := json.Marshal(map[string]string{
		"AppID":     strings.TrimSpace(appID),
		"AppSecret": strings.TrimSpace(appSecret),
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, m.wsEndpointURL(), bytes.NewReader(payload))
	if err != nil {
		return "", feishuWSClientConfig{}, err
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	req.Header.Set("locale", "zh")
	httpClient := m.HTTP
	if httpClient == nil {
		httpClient = http.DefaultClient
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		return "", feishuWSClientConfig{}, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode >= 400 {
		return "", feishuWSClientConfig{}, fmt.Errorf("feishu ws endpoint HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	var out feishuWSEndpointResponse
	if err := json.Unmarshal(raw, &out); err != nil {
		return "", feishuWSClientConfig{}, fmt.Errorf("feishu ws endpoint decode: %w", err)
	}
	if out.Code != 0 || strings.TrimSpace(out.Data.URL) == "" {
		msg := strings.TrimSpace(out.Msg)
		if msg == "" {
			msg = fmt.Sprintf("code=%d", out.Code)
		}
		return "", feishuWSClientConfig{}, errors.New("feishu ws endpoint failed: " + msg)
	}
	return strings.TrimSpace(out.Data.URL), out.Data.ClientConfig, nil
}

func (m *FeishuWSManager) runWorker(ctx context.Context, w *feishuWSWorker) {
	backoff := 2 * time.Second
	for {
		if ctx.Err() != nil {
			return
		}
		err := m.runSession(ctx, w)
		w.mu.Lock()
		w.connected = false
		if err != nil && ctx.Err() == nil {
			w.lastError = err.Error()
			w.reconnects++
		}
		w.mu.Unlock()
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			log.Printf("[feishu-ws] bot=%s app=%s disconnected: %v (retry in %s)", w.bot.ID, w.bot.BotID, err, backoff)
		}
		timer := time.NewTimer(backoff)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		if backoff < 60*time.Second {
			backoff *= 2
			if backoff > 60*time.Second {
				backoff = 60 * time.Second
			}
		}
	}
}

func parseFeishuServiceID(wsURL string) int32 {
	u, err := url.Parse(wsURL)
	if err != nil {
		return 0
	}
	n, err := strconv.Atoi(strings.TrimSpace(u.Query().Get("service_id")))
	if err != nil {
		return 0
	}
	return int32(n)
}

func (m *FeishuWSManager) runSession(ctx context.Context, w *feishuWSWorker) error {
	wsURL, cfg, err := m.fetchEndpoint(ctx, w.bot.BotID, w.secret)
	if err != nil {
		return err
	}
	dialer := m.Dialer
	if dialer == nil {
		dialer = websocket.DefaultDialer
	}
	conn, _, err := dialer.DialContext(ctx, wsURL, nil)
	if err != nil {
		return err
	}
	defer conn.Close()

	serviceID := parseFeishuServiceID(wsURL)
	now := time.Now().UTC()
	w.mu.Lock()
	w.connected = true
	w.lastError = ""
	w.connectedAt = &now
	w.mu.Unlock()
	if m.Store != nil {
		_ = m.Store.SetNotificationBotHealth(w.bot.ID, "ready")
	}
	log.Printf("[feishu-ws] connected bot=%s app=%s service_id=%d", w.bot.ID, w.bot.BotID, serviceID)

	pingSec := cfg.PingInterval
	if pingSec <= 0 {
		pingSec = 120
	}
	var (
		writeMu sync.Mutex
		cfgMu   sync.Mutex
		pingDur = time.Duration(pingSec) * time.Second
	)
	writeFrame := func(frame FeishuWSFrame) error {
		writeMu.Lock()
		defer writeMu.Unlock()
		_ = conn.SetWriteDeadline(time.Now().Add(15 * time.Second))
		return conn.WriteMessage(websocket.BinaryMessage, MarshalFeishuWSFrame(frame))
	}

	sessionCtx, cancelSession := context.WithCancel(ctx)
	defer cancelSession()

	// Periodic control ping loop.
	go func() {
		for {
			cfgMu.Lock()
			d := pingDur
			cfgMu.Unlock()
			timer := time.NewTimer(d)
			select {
			case <-sessionCtx.Done():
				timer.Stop()
				return
			case <-timer.C:
				pingFrame := FeishuWSFrame{
					Service: serviceID,
					Method:  feishuWSFrameControl,
					Headers: []FeishuWSHeader{{Key: feishuWSHeaderType, Value: feishuWSMessagePing}},
				}
				if err := writeFrame(pingFrame); err != nil {
					cancelSession()
					_ = conn.Close()
					return
				}
			}
		}
	}()

	go func() {
		<-sessionCtx.Done()
		_ = conn.Close()
	}()

	chunks := map[string]*feishuWSChunkBuffer{}
	for {
		msgType, raw, err := conn.ReadMessage()
		if err != nil {
			return err
		}
		if msgType != websocket.BinaryMessage || len(raw) == 0 {
			continue
		}
		frame, err := UnmarshalFeishuWSFrame(raw)
		if err != nil {
			continue
		}
		switch frame.Method {
		case feishuWSFrameControl:
			if frame.HeaderValue(feishuWSHeaderType) == feishuWSMessagePong {
				tNow := time.Now().UTC()
				w.mu.Lock()
				w.lastPongAt = &tNow
				w.mu.Unlock()
				if len(frame.Payload) > 0 {
					var newCfg feishuWSClientConfig
					if json.Unmarshal(frame.Payload, &newCfg) == nil && newCfg.PingInterval > 0 {
						cfgMu.Lock()
						pingDur = time.Duration(newCfg.PingInterval) * time.Second
						cfgMu.Unlock()
					}
				}
			}
		case feishuWSFrameData:
			payload := frame.Payload
			sum, _ := strconv.Atoi(frame.HeaderValue(feishuWSHeaderSum))
			seq, _ := strconv.Atoi(frame.HeaderValue(feishuWSHeaderSeq))
			msgID := frame.HeaderValue(feishuWSHeaderMessageID)
			if sum > 1 && msgID != "" && seq >= 0 && seq < sum {
				assembled, ready := combineFeishuWSChunk(chunks, msgID, sum, seq, payload)
				if !ready {
					continue
				}
				payload = assembled
			}
			evType := frame.HeaderValue(feishuWSHeaderType)
			go func(fr FeishuWSFrame, et string, body []byte) {
				start := time.Now()
				respCode := 200
				if m.OnEvent != nil && (et == feishuWSMessageEvent || et == feishuWSMessageCard || et == "") {
					if err := m.OnEvent(sessionCtx, w.bot, et, body); err != nil {
						respCode = 500
						log.Printf("[feishu-ws] bot=%s handle %s error: %v", w.bot.ID, et, err)
					} else {
						evNow := time.Now().UTC()
						w.mu.Lock()
						w.lastEventAt = &evNow
						w.eventsHandled++
						w.mu.Unlock()
					}
				}
				ackPayload, _ := json.Marshal(map[string]int{"code": respCode})
				fr.SetHeader(feishuWSHeaderBizRT, strconv.FormatInt(time.Since(start).Milliseconds(), 10))
				fr.Payload = ackPayload
				_ = writeFrame(fr)
			}(frame, evType, payload)
		}
	}
}

func combineFeishuWSChunk(cache map[string]*feishuWSChunkBuffer, msgID string, sum, seq int, part []byte) ([]byte, bool) {
	now := time.Now()
	for k, v := range cache {
		if now.Sub(v.createdAt) > 2*time.Minute {
			delete(cache, k)
		}
	}
	buf, ok := cache[msgID]
	if !ok || len(buf.parts) != sum {
		buf = &feishuWSChunkBuffer{parts: make([][]byte, sum), createdAt: now}
		cache[msgID] = buf
	}
	if buf.parts[seq] == nil {
		buf.received++
	}
	buf.parts[seq] = append([]byte(nil), part...)
	if buf.received < sum {
		return nil, false
	}
	var merged bytes.Buffer
	for _, p := range buf.parts {
		merged.Write(p)
	}
	delete(cache, msgID)
	return merged.Bytes(), true
}
