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
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

func TestWExamRetestP0AndP1Regressions(t *testing.T) {
	t.Setenv("AGENTFLOW_AUTH_REQUIRED", "1")
	t.Setenv("AGENTFLOW_SESSION_SECRET", "wexam-retest-secret-0123456789abcdef")
	t.Setenv("WEBUDDY_SIGNUP_ENABLED", "1")
	t.Setenv("WEBUDDY_DATA_DIR", t.TempDir())

	var mu sync.Mutex
	var replyPayloads []string
	var failNextReply atomic.Bool

	feishuSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/auth/v3/tenant_access_token/internal":
			_, _ = w.Write([]byte(`{"code":0,"tenant_access_token":"tok-wexam","expire":7200}`))
		case strings.HasPrefix(r.URL.Path, "/im/v1/messages/") && strings.HasSuffix(r.URL.Path, "/reply"),
			r.URL.Path == "/im/v1/messages":
			if failNextReply.Load() {
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = w.Write([]byte(`{"code":500,"msg":"temporary feishu outage"}`))
				return
			}
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			if content, ok := body["content"].(string); ok {
				replyPayloads = append(replyPayloads, content)
			}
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

	notifSvc := notification.New(store)
	notifSvc.PublicURL = "https://buddy.example.com"
	notifSvc.FeishuApp.APIBase = feishuSrv.URL
	srv := NewWithNotifications(store, engine.New(store, runtime.NewManager(filepath.Join(t.TempDir(), "ws"))), tracker.NewService(), "", "", notifSvc)

	regIdx := 0
	register := func(loginName, cnName string) (domain.User, *http.Cookie) {
		t.Helper()
		regIdx++
		raw, _ := json.Marshal(map[string]any{"login": loginName, "password": "pass12345678", "name": cnName})
		req := httptest.NewRequest(http.MethodPost, "http://example.com/api/auth/register", bytes.NewReader(raw))
		req.RemoteAddr = "10.30.0." + string(rune('1'+regIdx)) + ":12345"
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", "http://example.com")
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("register %s failed (%d): %s", loginName, w.Code, w.Body.String())
		}
		var out struct {
			User domain.User `json:"user"`
		}
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		if cnName != "" && out.User.ID > 0 {
			out.User.ChineseName = cnName
			_ = store.PutUser(out.User)
		}
		for _, ck := range w.Result().Cookies() {
			if ck.Value != "" {
				return out.User, ck
			}
		}
		t.Fatalf("no cookie for %s", loginName)
		return domain.User{}, nil
	}

	// Register admin first so 周悦 / 林溪 / 苏宁 are realistic non-admin members
	_, _ = register("wexam_admin", "管理员")
	zhouyue, ckZhou := register("zhouyue", "周悦")
	linxi, ckLin := register("linxi", "林溪")
	suning, ckSu := register("suning", "苏宁")

	defaultProj := domain.Project{
		ID: "proj-default", Key: "DEF", Name: "默认项目", OwnerID: zhouyue.ID,
		Members: []domain.ProjectMember{
			{UserID: zhouyue.ID, Role: "owner"},
			{UserID: linxi.ID, Role: "member"},
			{UserID: suning.ID, Role: "member"},
		},
	}
	wexamProj := domain.Project{
		ID: "proj-wexam", Key: "WEXAM", Name: "WExam", OwnerID: zhouyue.ID,
		Members: []domain.ProjectMember{
			{UserID: zhouyue.ID, Role: "owner"},
			{UserID: linxi.ID, Role: "member"},
			{UserID: suning.ID, Role: "member"},
		},
	}
	for _, p := range []domain.Project{defaultProj, wexamProj} {
		if err := store.PutProject(p); err != nil {
			t.Fatal(err)
		}
	}

	bot := domain.NotificationBot{
		ID:                 "bot-wexam",
		ProjectID:          defaultProj.ID,
		OwnerID:            zhouyue.ID,
		Provider:           domain.BotProviderFeishuApp,
		Name:               "Webuddy",
		BotID:              "cli_wexam_test",
		VerificationToken:  "vtok_wexam",
		Enabled:            true,
		InteractionEnabled: true,
		SecretConfigured:   true,
	}
	if err := store.SaveNotificationBot(bot, "secret-wexam"); err != nil {
		t.Fatal(err)
	}
	if err := store.DB.Create(&domain.BotUserBinding{
		ID:       "bind-zhouyue",
		BotID:    bot.BotID,
		SenderID: "ou_zhouyue",
		UserID:   zhouyue.ID,
	}).Error; err != nil {
		t.Fatal(err)
	}

	callAs := func(ck *http.Cookie, method, path string, payload any) *httptest.ResponseRecorder {
		var body []byte
		if payload != nil {
			body, _ = json.Marshal(payload)
		}
		req := httptest.NewRequest(method, "http://example.com"+path, bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", "http://example.com")
		if ck != nil {
			req.AddCookie(ck)
		}
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, req)
		return w
	}

	postFeishu := func(evID, text string) *httptest.ResponseRecorder {
		contentJSON, _ := json.Marshal(map[string]string{"text": text})
		return callAs(nil, http.MethodPost, "/api/integrations/feishu/events", map[string]any{
			"schema": "2.0",
			"header": map[string]any{
				"event_id":   evID,
				"event_type": "im.message.receive_v1",
				"token":      "vtok_wexam",
				"app_id":     bot.BotID,
			},
			"event": map[string]any{
				"sender": map[string]any{
					"sender_type": "user",
					"sender_id":   map[string]any{"open_id": "ou_zhouyue"},
				},
				"message": map[string]any{
					"message_id":   "om_" + evID,
					"chat_id":      "oc_wexam_p2p",
					"chat_type":    "p2p",
					"message_type": "text",
					"content":      string(contentJSON),
				},
			},
		})
	}

	// ---- P0-1: Multiline Feishu demand with #WExam must route to WExam, NOT default project ----
	t.Run("P0_1_FeishuMultilineProjectRouting", func(t *testing.T) {
		w := postFeishu("ev_wexam_multiline_1", "#WExam AI 自习室断点续学\n用户答完两题退出重进后应从第 3 题继续\n验收：连线题和错题队列保留")
		if w.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
		}
		var resp map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &resp)
		topicID, _ := resp["topicId"].(string)
		if topicID == "" {
			t.Fatalf("expected topicId, got %s", w.Body.String())
		}
		top, ok, err := store.GetCollabTopic(topicID)
		if err != nil || !ok {
			t.Fatalf("load topic failed: ok=%v err=%v", ok, err)
		}
		if top.ProjectID != wexamProj.ID {
			t.Fatalf("multiline #WExam misrouted to project %q (want %q)", top.ProjectID, wexamProj.ID)
		}
		if strings.Contains(top.Title, "\n") {
			t.Fatalf("topic title should be single-line first line, got %q", top.Title)
		}
		if !strings.Contains(top.DocMarkdown, "从第 3 题继续") {
			t.Fatalf("topic doc lost multiline body: %q", top.DocMarkdown)
		}

		// Unknown explicit #project tag must NOT silently create a topic in default project.
		beforeDef, _ := store.ListCollabTopics(defaultProj.ID)
		wBad := postFeishu("ev_wexam_unknown_proj", "#NoSuchProj 需求内容\n第二行")
		if wBad.Code != http.StatusOK {
			t.Fatalf("expected 200 guidance reply for unknown project, got %d: %s", wBad.Code, wBad.Body.String())
		}
		afterDef, _ := store.ListCollabTopics(defaultProj.ID)
		if len(afterDef) != len(beforeDef) {
			t.Fatalf("unknown #NoSuchProj silently created topic in default project (before=%d after=%d)", len(beforeDef), len(afterDef))
		}
	})

	// ---- P1-1: Feishu-created demand must establish role/takeover so teammates see personal inbox items ----
	var feishuTopicID string
	t.Run("P1_1_FeishuDemandPopulatesTeamInbox", func(t *testing.T) {
		topics, _ := store.ListCollabTopics(wexamProj.ID)
		if len(topics) == 0 {
			t.Fatal("expected WExam topic from P0-1")
		}
		top := topics[0]
		feishuTopicID = top.ID
		if top.SignerUserID != zhouyue.ID || top.SignerName != "周悦" {
			t.Fatalf("expected Feishu creator 周悦 bound as signer, got uid=%d name=%q createdBy=%q", top.SignerUserID, top.SignerName, top.CreatedBy)
		}
		// Linxi's personal inbox must see this task in needsAction (scope=mine, takeover_requested).
		wLin := callAs(ckLin, http.MethodGet, "/api/collab/inbox?projectId="+wexamProj.ID, nil)
		if wLin.Code != http.StatusOK {
			t.Fatalf("linxi inbox failed (%d): %s", wLin.Code, wLin.Body.String())
		}
		var inboxLin struct {
			NeedsAction []struct {
				TopicID  string `json:"topicId"`
				Category string `json:"category"`
				Scope    string `json:"scope"`
				ForMe    bool   `json:"forMe"`
			} `json:"needsAction"`
		}
		_ = json.Unmarshal(wLin.Body.Bytes(), &inboxLin)
		foundMine := false
		for _, it := range inboxLin.NeedsAction {
			if it.TopicID == feishuTopicID && it.ForMe && it.Scope == "mine" {
				foundMine = true
			}
		}
		if !foundMine {
			t.Fatalf("expected Feishu topic %s in 林溪 personal needsAction, got: %s", feishuTopicID, wLin.Body.String())
		}

		// Zhouyue (requester) should see it in running as waiting_takeover (not all 3 inboxes empty).
		wZhou := callAs(ckZhou, http.MethodGet, "/api/collab/inbox?projectId="+wexamProj.ID, nil)
		if !strings.Contains(wZhou.Body.String(), feishuTopicID) {
			t.Fatalf("expected Feishu topic %s tracked in 周悦 inbox, got: %s", feishuTopicID, wZhou.Body.String())
		}
	})

	// ---- P0-2: Developer Linxi CANNOT directly PUT status=resolved, and resolved without receipt NEVER claims "周悦已签收" ----
	t.Run("P0_2_NoSelfResolveBypassAndNoForgedSigner", func(t *testing.T) {
		// 1. On Feishu-created topic (where 周悦 is creator/signer), 林溪 calling PUT status=resolved must be rejected!
		wBypass := callAs(ckLin, http.MethodPut, "/api/collab/topics/"+feishuTopicID, map[string]any{"status": "resolved"})
		if wBypass.Code == http.StatusOK {
			t.Fatalf("P0-2 REPRODUCED: 林溪 bypassed formal acceptance via PUT status=resolved (HTTP 200): %s", wBypass.Body.String())
		}

		// 2. Even on a bare POST /api/collab/topics created by 周悦 with NO explicit signerUserId/reviewerUserId,
		//    another developer (林溪) must NOT be able to directly PUT status=resolved!
		wBare := callAs(ckZhou, http.MethodPost, "/api/collab/topics", map[string]any{
			"projectId":   wexamProj.ID,
			"title":       "无显式角色议题",
			"docMarkdown": "验证非发起人无法绕过签收直结",
		})
		if wBare.Code != http.StatusCreated {
			t.Fatalf("create bare topic failed (%d): %s", wBare.Code, wBare.Body.String())
		}
		var bareTopic domain.CollabTopic
		_ = json.Unmarshal(wBare.Body.Bytes(), &bareTopic)
		wLinBypass := callAs(ckLin, http.MethodPut, "/api/collab/topics/"+bareTopic.ID, map[string]any{"status": "resolved"})
		if wLinBypass.Code == http.StatusOK {
			t.Fatalf("P0-2 REPRODUCED on bare topic: developer 林溪 directly resolved 周悦's topic without acceptance: %s", wLinBypass.Body.String())
		}

		// 3. Even if a topic IS directly marked resolved without any acceptance receipt (e.g., closed directly by owner 周悦),
		//    workSummary MUST NOT fabricate "周悦已签收" or claim receipt/signoff happened!
		wOwnerClose := callAs(ckZhou, http.MethodPut, "/api/collab/topics/"+bareTopic.ID, map[string]any{"status": "resolved"})
		if wOwnerClose.Code != http.StatusOK {
			t.Fatalf("owner closing bare topic without candidate failed (%d): %s", wOwnerClose.Code, wOwnerClose.Body.String())
		}
		wDet := callAs(ckSu, http.MethodGet, "/api/collab/topics/"+bareTopic.ID, nil)
		if wDet.Code != http.StatusOK {
			t.Fatalf("get detail failed (%d): %s", wDet.Code, wDet.Body.String())
		}
		var det struct {
			WorkSummary struct {
				State      string `json:"state"`
				StateLabel string `json:"stateLabel"`
				Headline   string `json:"headline"`
				Receipt    any    `json:"receipt"`
			} `json:"workSummary"`
		}
		_ = json.Unmarshal(wDet.Body.Bytes(), &det)
		if strings.Contains(det.WorkSummary.Headline, "已签收") {
			t.Fatalf("P0-2 REPRODUCED: workSummary fabricated signoff %q despite zero acceptance receipts", det.WorkSummary.Headline)
		}
		if det.WorkSummary.Receipt != nil {
			t.Fatalf("expected nil receipt when closed without acceptance, got %+v", det.WorkSummary.Receipt)
		}
	})

	// ---- P1-3: Same-basename delivery artifacts (frontend/learn.js & backend/learn.js) must NOT 409 ----
	t.Run("P1_3_SameBasenameArtifactUploadsDoNotConflict", func(t *testing.T) {
		b64A := base64.StdEncoding.EncodeToString([]byte("// frontend learn.js"))
		b64B := base64.StdEncoding.EncodeToString([]byte("// backend learn.js"))

		w1 := callAs(ckLin, http.MethodPost, "/api/collab/topics/"+feishuTopicID+"/sources", map[string]any{
			"fileName":      "learn.js",
			"contentBase64": b64A,
			"caption":       "artifact:frontend/js/learn.js:r1",
		})
		if w1.Code != http.StatusCreated {
			t.Fatalf("first learn.js upload failed (%d): %s", w1.Code, w1.Body.String())
		}
		w2 := callAs(ckLin, http.MethodPost, "/api/collab/topics/"+feishuTopicID+"/sources", map[string]any{
			"fileName":      "learn.js",
			"contentBase64": b64B,
			"caption":       "artifact:backend/routes/learn.js:r1",
		})
		if w2.Code != http.StatusCreated {
			t.Fatalf("P1-3 REPRODUCED: second learn.js from different dir conflicted (%d): %s", w2.Code, w2.Body.String())
		}
		var s1, s2 domain.CollabSource
		_ = json.Unmarshal(w1.Body.Bytes(), &s1)
		_ = json.Unmarshal(w2.Body.Bytes(), &s2)
		if s1.FileName == s2.FileName {
			t.Fatalf("expected disambiguated fileNames, both got %q", s1.FileName)
		}
	})

	// ---- P1-4: Failed Feishu reply must allow redelivery on retry without duplicating topic ----
	t.Run("P1_4_FeishuReplyFailureRetriesWithoutDuplicateTopic", func(t *testing.T) {
		beforeTopics, _ := store.ListCollabTopics(wexamProj.ID)
		mu.Lock()
		beforeReplies := len(replyPayloads)
		mu.Unlock()

		// 1st attempt: Feishu reply API returns 500 -> server returns 500 (topic created once, reply pending).
		failNextReply.Store(true)
		w1 := postFeishu("ev_reply_retry_01", "#WExam 飞书回执补发验证")
		if w1.Code == http.StatusOK {
			t.Fatalf("P1-4 REPRODUCED: server returned 200 OK even though Feishu reply failed: %s", w1.Body.String())
		}
		midTopics, _ := store.ListCollabTopics(wexamProj.ID)
		if len(midTopics) != len(beforeTopics)+1 {
			t.Fatalf("expected 1 topic created on first attempt, got delta=%d", len(midTopics)-len(beforeTopics))
		}

		// 2nd attempt: Feishu recovers and retries SAME event_id -> must NOT create 2nd topic, MUST deliver reply!
		failNextReply.Store(false)
		w2 := postFeishu("ev_reply_retry_01", "#WExam 飞书回执补发验证")
		if w2.Code != http.StatusOK {
			t.Fatalf("expected 200 on reply retry, got %d: %s", w2.Code, w2.Body.String())
		}
		afterTopics, _ := store.ListCollabTopics(wexamProj.ID)
		if len(afterTopics) != len(beforeTopics)+1 {
			t.Fatalf("duplicate topic created on retry! before=%d after=%d", len(beforeTopics), len(afterTopics))
		}
		mu.Lock()
		afterReplies := len(replyPayloads)
		mu.Unlock()
		if afterReplies != beforeReplies+1 {
			t.Fatalf("P1-4 REPRODUCED: expected retry to deliver 1 reply card, got delta=%d", afterReplies-beforeReplies)
		}

		// 3rd attempt: now reply is already delivered -> deduplicate cleanly (no extra topic, no extra reply).
		w3 := postFeishu("ev_reply_retry_01", "#WExam 飞书回执补发验证")
		if w3.Code != http.StatusOK || !strings.Contains(w3.Body.String(), "deduplicated") {
			t.Fatalf("expected deduplicated on 3rd attempt, got %d: %s", w3.Code, w3.Body.String())
		}
		mu.Lock()
		finalReplies := len(replyPayloads)
		mu.Unlock()
		if finalReplies != afterReplies {
			t.Fatalf("expected no extra reply on 3rd attempt, got %d vs %d", finalReplies, afterReplies)
		}
	})

	// ---- P2: Failed execution must sync linked issue out of in_progress (no failed + running contradiction) ----
	t.Run("P2_FailedRunClearsInProgressStatus", func(t *testing.T) {
		wStart := callAs(ckLin, http.MethodPost, "/api/collab/topics/"+feishuTopicID+"/loop-events", map[string]any{
			"eventId": "ev-p2-run",
			"kind":    "progress",
			"status":  "running",
			"round":   1,
			"summary": "开始执行",
		})
		if wStart.Code != http.StatusOK {
			t.Fatalf("running event failed (%d): %s", wStart.Code, wStart.Body.String())
		}
		wFail := callAs(ckLin, http.MethodPost, "/api/collab/topics/"+feishuTopicID+"/loop-events", map[string]any{
			"eventId": "ev-p2-fail",
			"kind":    "outcome",
			"status":  "failed",
			"round":   1,
			"error":   "unittest exited with code 1",
		})
		if wFail.Code != http.StatusOK {
			t.Fatalf("failed event failed (%d): %s", wFail.Code, wFail.Body.String())
		}
		wDet := callAs(ckZhou, http.MethodGet, "/api/collab/topics/"+feishuTopicID, nil)
		if wDet.Code != http.StatusOK {
			t.Fatalf("detail failed (%d): %s", wDet.Code, wDet.Body.String())
		}
		var det struct {
			LinkedIssue *struct {
				Status string `json:"status"`
			} `json:"linkedIssue"`
			LatestRun *struct {
				Status string `json:"status"`
			} `json:"latestRun"`
			WorkSummary struct {
				State string `json:"state"`
			} `json:"workSummary"`
		}
		_ = json.Unmarshal(wDet.Body.Bytes(), &det)
		if det.WorkSummary.State != "failed" || det.LatestRun == nil || det.LatestRun.Status != "failed" {
			t.Fatalf("expected failed run/summary, got %+v", det)
		}
		if det.LinkedIssue != nil && det.LinkedIssue.Status == "in_progress" {
			t.Fatalf("P2 REPRODUCED: linkedIssue still reports in_progress while run/workSummary is failed!")
		}
	})
}

func TestWExamAef37e72RetestGaps(t *testing.T) {
	t.Setenv("AGENTFLOW_AUTH_REQUIRED", "1")
	t.Setenv("AGENTFLOW_SESSION_SECRET", "wexam-aef37e72-secret-0123456789abcdef")
	t.Setenv("WEBUDDY_SIGNUP_ENABLED", "1")
	t.Setenv("AGENTFLOW_SCHEDULER_ENABLED", "false")
	t.Setenv("WEBUDDY_DATA_DIR", t.TempDir())

	var mu sync.Mutex
	var cards, attempted []string
	var failOut int
	chanWS := make(chan *websocket.Conn, 1)
	releaseWS := make(chan struct{})
	up := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}

	feishuSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/callback/ws/endpoint":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0,
				"data": map[string]any{
					"URL":          "ws://" + r.Host + "/ws?service_id=42",
					"ClientConfig": map[string]any{"ReconnectCount": -1, "ReconnectInterval": 5, "PingInterval": 60},
				},
			})
		case r.URL.Path == "/ws":
			ws, err := up.Upgrade(w, r, nil)
			if err != nil {
				return
			}
			defer ws.Close()
			chanWS <- ws
			<-releaseWS
		case r.URL.Path == "/auth/v3/tenant_access_token/internal":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "tenant_access_token": "tok-aef", "expire": 7200})
		case strings.HasPrefix(r.URL.Path, "/im/v1/messages"):
			var body map[string]string
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			defer mu.Unlock()
			attempted = append(attempted, body["content"])
			if failOut > 0 {
				failOut--
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 888, "msg": "simulated interruption"})
				return
			}
			cards = append(cards, body["content"])
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "msg": "ok"})
		default:
			http.NotFound(w, r)
		}
	}))
	defer feishuSrv.Close()
	defer close(releaseWS)

	store, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	notifSvc := notification.New(store)
	notifSvc.PublicURL = "https://buddy.example.com"
	notifSvc.FeishuApp.APIBase = feishuSrv.URL
	notifSvc.FeishuWS.EndpointURL = feishuSrv.URL + "/callback/ws/endpoint"
	srv := NewWithNotifications(store, engine.New(store, runtime.NewManager(filepath.Join(t.TempDir(), "ws"))), tracker.NewService(), "", "", notifSvc)
	notifSvc.FeishuWS.OnEvent = notifSvc.OnFeishuEvent

	regIdx := 0
	register := func(loginName, cnName string) (domain.User, *http.Cookie) {
		t.Helper()
		regIdx++
		raw, _ := json.Marshal(map[string]any{"login": loginName, "password": "pass12345678", "name": cnName})
		req := httptest.NewRequest(http.MethodPost, "http://example.com/api/auth/register", bytes.NewReader(raw))
		req.RemoteAddr = fmt.Sprintf("10.31.0.%d:12345", regIdx)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", "http://example.com")
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("register %s failed (%d): %s", loginName, w.Code, w.Body.String())
		}
		var out struct {
			User domain.User `json:"user"`
		}
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		if cnName != "" && out.User.ID > 0 {
			out.User.ChineseName = cnName
			_ = store.PutUser(out.User)
		}
		for _, ck := range w.Result().Cookies() {
			if ck.Value != "" {
				return out.User, ck
			}
		}
		t.Fatalf("no cookie for %s", loginName)
		return domain.User{}, nil
	}

	_, _ = register("aef_admin", "管理员")
	zhouyue, ckZhou := register("zhouyue", "周悦")
	linxi, ckLin := register("linxi", "林溪")
	suning, ckSu := register("suning", "苏宁")
	linxiDup, _ := register("linxi_dup", "林溪")

	members := []domain.ProjectMember{
		{UserID: zhouyue.ID, Role: "owner"},
		{UserID: linxi.ID, Role: "member"},
		{UserID: suning.ID, Role: "member"},
	}
	otherProj := domain.Project{ID: "proj-other", Key: "OTHER", Name: "其他业务", OwnerID: zhouyue.ID, Members: members}
	wexamProj := domain.Project{ID: "proj-wexam", Key: "WEXAM", Name: "WExam", OwnerID: zhouyue.ID, Members: members}
	teacherProj := domain.Project{ID: "proj-wexam-teacher", Key: "TCH", Name: "WExam教师端", OwnerID: zhouyue.ID, Members: members}
	dupProj := domain.Project{
		ID: "proj-dup", Key: "DUP", Name: "重名测试项目", OwnerID: zhouyue.ID,
		Members: append(append([]domain.ProjectMember{}, members...), domain.ProjectMember{UserID: linxiDup.ID, Role: "member"}),
	}
	for _, p := range []domain.Project{otherProj, wexamProj, teacherProj, dupProj} {
		if err := store.PutProject(p); err != nil {
			t.Fatal(err)
		}
	}

	bot := domain.NotificationBot{
		ID:                 "bot-aef",
		ProjectID:          otherProj.ID,
		OwnerID:            zhouyue.ID,
		Provider:           domain.BotProviderFeishuApp,
		Name:               "Webuddy",
		BotID:              "cli_aef_test",
		VerificationToken:  "vtok_aef",
		Enabled:            true,
		InteractionEnabled: true,
		SecretConfigured:   true,
	}
	if err := store.SaveNotificationBot(bot, "secret-aef"); err != nil {
		t.Fatal(err)
	}
	if err := store.DB.Create(&domain.BotUserBinding{
		ID:       "bind-aef-zhouyue",
		BotID:    bot.BotID,
		SenderID: "ou_zhouyue",
		UserID:   zhouyue.ID,
	}).Error; err != nil {
		t.Fatal(err)
	}

	callAs := func(ck *http.Cookie, method, path string, payload any) *httptest.ResponseRecorder {
		var body []byte
		if payload != nil {
			body, _ = json.Marshal(payload)
		}
		req := httptest.NewRequest(method, "http://example.com"+path, bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", "http://example.com")
		if ck != nil {
			req.AddCookie(ck)
		}
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, req)
		return w
	}

	postFeishu := func(evID, text string) *httptest.ResponseRecorder {
		contentJSON, _ := json.Marshal(map[string]string{"text": text})
		return callAs(nil, http.MethodPost, "/api/integrations/feishu/events", map[string]any{
			"schema": "2.0",
			"header": map[string]any{
				"event_id":   evID,
				"event_type": "im.message.receive_v1",
				"token":      "vtok_aef",
				"app_id":     bot.BotID,
			},
			"event": map[string]any{
				"sender": map[string]any{
					"sender_type": "user",
					"sender_id":   map[string]any{"open_id": "ou_zhouyue"},
				},
				"message": map[string]any{
					"message_id":   "om_" + evID,
					"chat_id":      "oc_aef_group",
					"chat_type":    "group",
					"message_type": "text",
					"content":      string(contentJSON),
				},
			},
		})
	}
	totalTopics := func() int {
		all, _ := store.ListCollabTopics("")
		return len(all)
	}

	// ---- P0-2: Trailing Chinese/ASCII punctuation, typos, and duplicate member names ----
	t.Run("P0_2_FeishuRolePunctuationTypoAmbiguous", func(t *testing.T) {
		// 1. Trailing Chinese period on reviewer MUST NOT drop reviewer!
		w1 := postFeishu("ev_p02_period", "@_user_1 #WEXAM 断点续学。\n执行：林溪，复核：苏宁。")
		if w1.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d: %s", w1.Code, w1.Body.String())
		}
		var r1 map[string]any
		_ = json.Unmarshal(w1.Body.Bytes(), &r1)
		tid1, _ := r1["topicId"].(string)
		top1, ok, _ := store.GetCollabTopic(tid1)
		if !ok || top1.AssigneeUserID != linxi.ID || top1.ReviewerUserID != suning.ID || top1.SignerUserID != zhouyue.ID {
			t.Fatalf("P0-2 REPRODUCED (period): got assignee=%d(%s) reviewer=%d(%s) signer=%d(%s), want linxi=%d suning=%d zhouyue=%d",
				top1.AssigneeUserID, top1.AssigneeName, top1.ReviewerUserID, top1.ReviewerName, top1.SignerUserID, top1.SignerName,
				linxi.ID, suning.ID, zhouyue.ID)
		}

		// 2. Period mid-line before signer MUST preserve both reviewer & signer
		w2 := postFeishu("ev_p02_midperiod", "@_user_1 #WEXAM 断点续学。\n执行:林溪 复核:苏宁。 签收:周悦")
		var r2 map[string]any
		_ = json.Unmarshal(w2.Body.Bytes(), &r2)
		top2, ok, _ := store.GetCollabTopic(fmt.Sprint(r2["topicId"]))
		if !ok || top2.ReviewerUserID != suning.ID || top2.SignerUserID != zhouyue.ID {
			t.Fatalf("P0-2 REPRODUCED (mid-period): got reviewer=%d signer=%d", top2.ReviewerUserID, top2.SignerUserID)
		}

		// 3. Period on explicit signer MUST bind Linxi, NOT silently fall back to Zhouyue
		w3 := postFeishu("ev_p02_signer_period", "@_user_1 #WEXAM 断点续学。\n执行:林溪 复核:苏宁 签收:林溪。")
		var r3 map[string]any
		_ = json.Unmarshal(w3.Body.Bytes(), &r3)
		top3, ok, _ := store.GetCollabTopic(fmt.Sprint(r3["topicId"]))
		if !ok || top3.SignerUserID != linxi.ID {
			t.Fatalf("P0-2 REPRODUCED (signer period): expected signer=%d(林溪), got %d(%s)", linxi.ID, top3.SignerUserID, top3.SignerName)
		}

		// 4. Typo in reviewer (苏伫) MUST stop topic creation — NEVER silently drop review!
		before := totalTopics()
		w4 := postFeishu("ev_p02_typo_rev", "@_user_1 #WEXAM 断点续学。\n执行：林溪，复核：苏伫，签收：周悦")
		if w4.Code != http.StatusOK || totalTopics() != before {
			t.Fatalf("P0-2 REPRODUCED (reviewer typo): created topic instead of rejecting! code=%d body=%s delta=%d", w4.Code, w4.Body.String(), totalTopics()-before)
		}

		// 5. Typo in assignee (林希) MUST stop topic creation!
		before = totalTopics()
		w5 := postFeishu("ev_p02_typo_ass", "@_user_1 #WEXAM 断点续学。\n执行:林希 复核:苏宁 签收:周悦")
		if w5.Code != http.StatusOK || totalTopics() != before {
			t.Fatalf("P0-2 REPRODUCED (assignee typo): created topic instead of rejecting! code=%d body=%s delta=%d", w5.Code, w5.Body.String(), totalTopics()-before)
		}

		// 6. Duplicate/ambiguous member name (two "林溪" in proj-dup) MUST stop topic creation!
		before = totalTopics()
		w6 := postFeishu("ev_p02_dup_name", "@_user_1 #DUP 断点续学。\n执行:林溪 复核:苏宁")
		if w6.Code != http.StatusOK || totalTopics() != before {
			t.Fatalf("P0-2 REPRODUCED (ambiguous duplicate member name): created topic instead of asking disambiguation! body=%s delta=%d", w6.Body.String(), totalTopics()-before)
		}
		// Control: loginName disambiguates cleanly!
		w6ok := postFeishu("ev_p02_dup_login", "@_user_1 #DUP 断点续学。\n执行:linxi 复核:苏宁")
		var r6 map[string]any
		_ = json.Unmarshal(w6ok.Body.Bytes(), &r6)
		top6, ok, _ := store.GetCollabTopic(fmt.Sprint(r6["topicId"]))
		if !ok || top6.AssigneeUserID != linxi.ID || top6.ReviewerUserID != suning.ID {
			t.Fatalf("expected loginName disambiguation to succeed, got body=%s top=%+v", w6ok.Body.String(), top6)
		}
	})

	// ---- P0-3: Strict explicit project tag routing (colon, empty body, ambiguous prefix) ----
	t.Run("P0_3_FeishuExplicitProjectRouting", func(t *testing.T) {
		// 1. Chinese colon "#WEXAM：断点续学" must route to proj-wexam with clean title
		w1 := postFeishu("ev_p03_colon", "@_user_1 #WEXAM：断点续学")
		var r1 map[string]any
		_ = json.Unmarshal(w1.Body.Bytes(), &r1)
		top1, ok, _ := store.GetCollabTopic(fmt.Sprint(r1["topicId"]))
		if !ok || top1.ProjectID != wexamProj.ID || top1.Title != "断点续学" {
			t.Fatalf("P0-3 REPRODUCED (chinese colon): got ok=%v proj=%q title=%q body=%s", ok, top1.ProjectID, top1.Title, w1.Body.String())
		}

		// 2. Bare "#WEXAM" (empty body) must NOT create a topic in default project
		before := totalTopics()
		w2 := postFeishu("ev_p03_bare", "@_user_1 #WEXAM")
		if w2.Code != http.StatusOK || totalTopics() != before {
			t.Fatalf("P0-3 REPRODUCED (bare tag): created topic! delta=%d body=%s", totalTopics()-before, w2.Body.String())
		}

		// 3. Ambiguous "#WEX 断点续学" matches both WExam and WExam教师端 -> MUST block creation!
		before = totalTopics()
		w3 := postFeishu("ev_p03_ambig", "@_user_1 #WEX 断点续学。\n需处理教师班级报告")
		if w3.Code != http.StatusOK || totalTopics() != before {
			t.Fatalf("P0-3 REPRODUCED (ambiguous tag): created topic instead of blocking! delta=%d body=%s", totalTopics()-before, w3.Body.String())
		}

		// 4. Exact "#WEXAM教师端 断点续学" routes to proj-wexam-teacher
		w4 := postFeishu("ev_p03_teacher", "@_user_1 #WEXAM教师端 断点续学。\n需处理教师班级报告")
		var r4 map[string]any
		_ = json.Unmarshal(w4.Body.Bytes(), &r4)
		top4, ok, _ := store.GetCollabTopic(fmt.Sprint(r4["topicId"]))
		if !ok || top4.ProjectID != teacherProj.ID {
			t.Fatalf("expected proj-wexam-teacher, got ok=%v proj=%q body=%s", ok, top4.ProjectID, w4.Body.String())
		}

		// 5. No tag falls back to bot's default project (proj-other)
		w5 := postFeishu("ev_p03_default", "@_user_1 默认项目普通需求")
		var r5 map[string]any
		_ = json.Unmarshal(w5.Body.Bytes(), &r5)
		top5, ok, _ := store.GetCollabTopic(fmt.Sprint(r5["topicId"]))
		if !ok || top5.ProjectID != otherProj.ID {
			t.Fatalf("expected default proj-other for untagged demand, got ok=%v proj=%q", ok, top5.ProjectID)
		}
	})

	// ---- P0-1: Atomic single-owner takeover + launch rejection release ----
	t.Run("P0_1_AtomicTakeoverSingleOwnershipAndRejectRelease", func(t *testing.T) {
		now := time.Now().UTC()
		_, _ = store.UpsertCollabDevice(domain.CollabDevice{ID: "dev-linxi-1", OwnerUserID: linxi.ID, OwnerName: "林溪", Name: "林溪电脑", OS: "linux", Arch: "amd64", Tools: []string{"codex", "claude"}, Status: "online", LastSeenAt: now})
		_, _ = store.UpsertCollabDevice(domain.CollabDevice{ID: "dev-suning-1", OwnerUserID: suning.ID, OwnerName: "苏宁", Name: "苏宁电脑", OS: "linux", Arch: "amd64", Tools: []string{"codex", "claude"}, Status: "online", LastSeenAt: now})

		createOpen := func(reqID string) string {
			w := callAs(ckZhou, http.MethodPost, "/api/collab/work-requests", map[string]any{
				"requestId":   reqID,
				"projectId":   wexamProj.ID,
				"title":       "未指派团队需求 " + reqID,
				"description": "实现断点续学",
				"openToTeam":  true,
			})
			if w.Code != http.StatusCreated {
				t.Fatalf("create work-request failed (%d): %s", w.Code, w.Body.String())
			}
			var out map[string]any
			_ = json.Unmarshal(w.Body.Bytes(), &out)
			return fmt.Sprint(out["topicId"])
		}

		tid := createOpen("wr-p01-single")
		wA := callAs(ckLin, http.MethodPost, "/api/collab/topics/"+tid+"/accept-takeover", map[string]any{
			"requestId": "at-linxi-1",
			"deviceId":  "dev-linxi-1",
			"tool":      "claude",
		})
		if wA.Code != http.StatusCreated {
			t.Fatalf("expected 201 for first takeover, got %d: %s", wA.Code, wA.Body.String())
		}
		topAfter, _, _ := store.GetCollabTopic(tid)
		if topAfter.AssigneeUserID != linxi.ID {
			t.Fatalf("expected accepting user linxi (%d) recorded as topic AssigneeUserID, got %d", linxi.ID, topAfter.AssigneeUserID)
		}

		// Second colleague MUST be rejected with 409 takeover_already_accepted!
		wC := callAs(ckSu, http.MethodPost, "/api/collab/topics/"+tid+"/accept-takeover", map[string]any{
			"requestId": "at-suning-1",
			"deviceId":  "dev-suning-1",
			"tool":      "codex",
		})
		if wC.Code != http.StatusConflict || !strings.Contains(wC.Body.String(), "takeover_already_accepted") {
			t.Fatalf("expected 409 takeover_already_accepted for second colleague, got %d: %s", wC.Code, wC.Body.String())
		}

		// Launch failure release: if Device A's start command is rejected before CLI runs, takeover must release!
		tid2 := createOpen("wr-p01-reject-release")
		wA2 := callAs(ckLin, http.MethodPost, "/api/collab/topics/"+tid2+"/accept-takeover", map[string]any{
			"requestId": "at-linxi-2",
			"deviceId":  "dev-linxi-1",
			"tool":      "claude",
		})
		if wA2.Code != http.StatusCreated {
			t.Fatalf("expected 201, got %d: %s", wA2.Code, wA2.Body.String())
		}
		var outA2 struct {
			Command struct {
				ID string `json:"id"`
			} `json:"command"`
		}
		_ = json.Unmarshal(wA2.Body.Bytes(), &outA2)
		_ = callAs(ckLin, http.MethodGet, "/api/collab/commands/claim?deviceId=dev-linxi-1", nil)
		wAck := callAs(ckLin, http.MethodPost, "/api/collab/commands/"+outA2.Command.ID+"/ack", map[string]any{
			"deviceId": "dev-linxi-1",
			"status":   "rejected",
			"reason":   "缺少本机工作区路径",
		})
		if wAck.Code != http.StatusOK {
			t.Fatalf("ack rejected failed (%d): %s", wAck.Code, wAck.Body.String())
		}
		// Now colleague C must be able to take over since Device A failed to launch!
		wC2 := callAs(ckSu, http.MethodPost, "/api/collab/topics/"+tid2+"/accept-takeover", map[string]any{
			"requestId": "at-suning-2",
			"deviceId":  "dev-suning-1",
			"tool":      "codex",
		})
		if wC2.Code != http.StatusCreated {
			t.Fatalf("P0-1 launch reject release failed: expected colleague C takeover 201 after Device A start reject, got %d: %s", wC2.Code, wC2.Body.String())
		}
	})

	// ---- P1-4: Feishu WS returns code 500 on reply error AND auto-redelivers once without manual replay ----
	t.Run("P1_4_FeishuWSFailureReturns500AndAutoRedeliversOnce", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		notifSvc.FeishuWS.Start(ctx)
		var ws *websocket.Conn
		select {
		case ws = <-chanWS:
		case <-time.After(5 * time.Second):
			t.Fatalf("WS not ready: %+v", notifSvc.FeishuWS.Status())
		}

		beforeTopics, _ := store.ListCollabTopics(wexamProj.ID)
		mu.Lock()
		beforeCards := len(cards)
		failOut = 2 // both ReplyCard and Send fail on initial attempt
		mu.Unlock()

		evID := "ev_ws_auto_retry_01"
		msgBody, _ := json.Marshal(map[string]string{"text": "@_user_1 #WEXAM 断点续学 ws-drop\n执行:林溪 复核:苏宁 签收:周悦"})
		payload, _ := json.Marshal(map[string]any{
			"schema": "2.0",
			"header": map[string]any{"event_id": evID, "event_type": "im.message.receive_v1", "app_id": bot.BotID, "token": bot.VerificationToken},
			"event": map[string]any{
				"sender":  map[string]any{"sender_type": "user", "sender_id": map[string]any{"open_id": "ou_zhouyue"}},
				"message": map[string]any{"message_id": "om_" + evID, "chat_id": "oc_wexam", "chat_type": "group", "message_type": "text", "content": string(msgBody)},
			},
		})
		sendWS := func(seq uint64) string {
			f := notification.FeishuWSFrame{SeqID: seq, LogID: seq, Service: 42, Method: 1, Payload: payload}
			f.SetHeader("type", "event")
			f.SetHeader("message_id", fmt.Sprintf("m%d", seq))
			f.SetHeader("sum", "1")
			f.SetHeader("seq", "0")
			if err := ws.WriteMessage(websocket.BinaryMessage, notification.MarshalFeishuWSFrame(f)); err != nil {
				t.Fatal(err)
			}
			_ = ws.SetReadDeadline(time.Now().Add(5 * time.Second))
			_, raw, err := ws.ReadMessage()
			if err != nil {
				t.Fatal(err)
			}
			ack, err := notification.UnmarshalFeishuWSFrame(raw)
			if err != nil {
				t.Fatal(err)
			}
			return string(ack.Payload)
		}

		firstAck := sendWS(1)
		if firstAck == `{"code":200}` || !strings.Contains(firstAck, `"code":500`) {
			t.Fatalf("P1-4 REPRODUCED: expected WS ACK {\"code\":500} on reply failure, got %s", firstAck)
		}

		// Without ANY manual replay, automatic background redelivery must deliver 1 card within 4s!
		deadline := time.Now().Add(4 * time.Second)
		delivered := 0
		for time.Now().Before(deadline) {
			mu.Lock()
			delivered = len(cards) - beforeCards
			mu.Unlock()
			if delivered >= 1 {
				break
			}
			time.Sleep(100 * time.Millisecond)
		}
		if delivered != 1 {
			t.Fatalf("P1-4 REPRODUCED: expected 1 auto-redelivered card without manual replay within 4s, got %d", delivered)
		}

		// Subsequent WS + HTTP replays of same event_id must deduplicate (still 1 topic, 1 card)!
		_ = sendWS(2)
		_ = postFeishu(evID, "@_user_1 #WEXAM 断点续学 ws-drop\n执行:林溪 复核:苏宁 签收:周悦")
		afterTopics, _ := store.ListCollabTopics(wexamProj.ID)
		if len(afterTopics) != len(beforeTopics)+1 {
			t.Fatalf("expected exactly 1 topic created, got delta=%d", len(afterTopics)-len(beforeTopics))
		}
		mu.Lock()
		finalDelivered := len(cards) - beforeCards
		mu.Unlock()
		if finalDelivered != 1 {
			t.Fatalf("expected exactly 1 card total after replays, got %d", finalDelivered)
		}
	})
}
