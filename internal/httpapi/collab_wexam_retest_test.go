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
	"os"
	"os/exec"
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

func TestWExamD254528fRetestGaps(t *testing.T) {
	t.Setenv("AGENTFLOW_AUTH_REQUIRED", "1")
	t.Setenv("AGENTFLOW_SESSION_SECRET", "wexam-d254528f-secret-0123456789abcdef")
	t.Setenv("WEBUDDY_SIGNUP_ENABLED", "1")
	t.Setenv("AGENTFLOW_SCHEDULER_ENABLED", "false")
	t.Setenv("WEBUDDY_DATA_DIR", t.TempDir())

	var mu sync.Mutex
	var cards []string
	feishuSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/auth/v3/tenant_access_token/internal":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "tenant_access_token": "tok-d25", "expire": 7200})
		case strings.HasPrefix(r.URL.Path, "/im/v1/messages"):
			var body map[string]string
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			cards = append(cards, body["content"])
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "msg": "ok"})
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
		req.RemoteAddr = fmt.Sprintf("10.32.0.%d:12345", regIdx)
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

	_, _ = register("d25_admin", "管理员")
	zhouyue, ckZhou := register("zhouyue", "周悦")
	linxi, ckLin := register("linxi", "林溪")
	suning, ckSu := register("suning", "苏宁")

	members := []domain.ProjectMember{
		{UserID: zhouyue.ID, Role: "owner"},
		{UserID: linxi.ID, Role: "member"},
		{UserID: suning.ID, Role: "member"},
	}
	otherProj := domain.Project{ID: "proj-other", Key: "OTHER", Name: "其他业务", OwnerID: zhouyue.ID, Members: members}
	wexamProj := domain.Project{ID: "proj-wexam", Key: "WEXAM", Name: "WExam", OwnerID: zhouyue.ID, Members: members}
	for _, p := range []domain.Project{otherProj, wexamProj} {
		if err := store.PutProject(p); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now().UTC()
	_, _ = store.UpsertCollabDevice(domain.CollabDevice{
		ID: "dev-linux-box", OwnerUserID: linxi.ID, OwnerName: "林溪",
		Name: "dev-linux-box", OS: "linux", Arch: "amd64",
		Tools: []string{"codex"}, Status: "online", LastSeenAt: now,
	})

	bot := domain.NotificationBot{
		ID: "bot-d25", ProjectID: otherProj.ID, OwnerID: zhouyue.ID,
		Provider: domain.BotProviderFeishuApp, Name: "Webuddy",
		BotID: "cli_d25_test", VerificationToken: "vtok_d25",
		Enabled: true, InteractionEnabled: true, SecretConfigured: true,
	}
	if err := store.SaveNotificationBot(bot, "secret-d25"); err != nil {
		t.Fatal(err)
	}
	for _, b := range []struct {
		id  string
		uid int64
	}{{"ou_zhouyue", zhouyue.ID}, {"ou_linxi", linxi.ID}, {"ou_suning", suning.ID}} {
		if err := store.DB.Create(&domain.BotUserBinding{
			ID: "bind-" + b.id, BotID: bot.BotID, SenderID: b.id, UserID: b.uid,
		}).Error; err != nil {
			t.Fatal(err)
		}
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

	postFeishuAs := func(senderOpenID, evID, text string) *httptest.ResponseRecorder {
		contentJSON, _ := json.Marshal(map[string]string{"text": text})
		return callAs(nil, http.MethodPost, "/api/integrations/feishu/events", map[string]any{
			"schema": "2.0",
			"header": map[string]any{
				"event_id":   evID,
				"event_type": "im.message.receive_v1",
				"token":      "vtok_d25",
				"app_id":     bot.BotID,
			},
			"event": map[string]any{
				"sender": map[string]any{
					"sender_type": "user",
					"sender_id":   map[string]any{"open_id": senderOpenID},
				},
				"message": map[string]any{
					"message_id":   "om_" + evID,
					"chat_id":      "oc_d25_group",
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

	// ---- P0-1: Explicit project tag MUST be a hard scope constraint for signoff/dispatch/review/return/show ----
	t.Run("P0_1_ExplicitProjectHardBoundAndFullwidthTags", func(t *testing.T) {
		wCreate := postFeishuAs("ou_zhouyue", "ev_d25_p01_create", "@_user_1 #WEXAM 断点续学\n执行：林溪，签收：周悦。")
		var rCreate map[string]any
		_ = json.Unmarshal(wCreate.Body.Bytes(), &rCreate)
		wexamID := fmt.Sprint(rCreate["topicId"])
		shortID := feishuShortID(wexamID)
		if wexamID == "" || shortID == "" {
			t.Fatalf("create WExam topic failed: %s", wCreate.Body.String())
		}

		// Attach a verified delivery candidate on WExam so it is ready to sign off.
		wEv := callAs(ckLin, http.MethodPost, "/api/collab/topics/"+wexamID+"/loop-events", map[string]any{
			"eventId": "ev-d25-v1", "kind": "outcome", "source": "loop", "status": "review",
			"round": 1, "tool": "codex", "deviceId": "dev-linux-box", "summary": "学习中断后可继续上次进度",
			"files":  []map[string]any{{"path": "resume.patch", "change": "added"}},
			"checks": []map[string]any{{"name": "verify", "status": "passed"}},
		})
		if wEv.Code != http.StatusOK {
			t.Fatalf("post candidate failed (%d): %s", wEv.Code, wEv.Body.String())
		}

		// 1. "#OTHER 签收" when OTHER is empty MUST NOT close WExam!
		wEmptySign := postFeishuAs("ou_zhouyue", "ev_d25_empty_no", "@_user_1 #OTHER 签收")
		topAfter1, _, _ := store.GetCollabTopic(wexamID)
		if topAfter1.Status == "resolved" {
			t.Fatalf("P0-1 REPRODUCED (#OTHER 签收 on empty OTHER): closed WExam topic %s! resp=%s", wexamID, wEmptySign.Body.String())
		}

		// 2. "#OTHER 签收 <wexamShort>" when OTHER is empty MUST NOT close WExam!
		wEmptyIDSign := postFeishuAs("ou_zhouyue", "ev_d25_empty_id", "@_user_1 #OTHER 签收 "+shortID)
		topAfter2, _, _ := store.GetCollabTopic(wexamID)
		if topAfter2.Status == "resolved" {
			t.Fatalf("P0-1 REPRODUCED (#OTHER 签收 <wexamShort>): closed WExam topic %s! resp=%s", wexamID, wEmptyIDSign.Body.String())
		}

		// 3. "#OTHER 派发 dev-linux-box codex <wexamShort>" MUST NOT dispatch WExam (0 commands created)!
		cmdsBefore, _ := store.ListCollabCommands(wexamID, 50)
		wWrongRun := postFeishuAs("ou_linxi", "ev_d25_wrong_run", "@_user_1 #OTHER 派发 dev-linux-box codex "+shortID)
		cmdsAfter, _ := store.ListCollabCommands(wexamID, 50)
		if len(cmdsAfter) != len(cmdsBefore) {
			t.Fatalf("P0-1 REPRODUCED (#OTHER 派发 <wexamShort>): created command on WExam! before=%d after=%d resp=%s", len(cmdsBefore), len(cmdsAfter), wWrongRun.Body.String())
		}

		// 4. Even when OTHER has its own topic, "#OTHER 签收 <wexamShort>" & "#OTHER 派发 ... <wexamShort>" MUST NOT touch WExam!
		_ = postFeishuAs("ou_zhouyue", "ev_d25_other_seed", "@_user_1 #OTHER 其他团队报表")
		_ = postFeishuAs("ou_zhouyue", "ev_d25_busy_id", "@_user_1 #OTHER 签收 "+shortID)
		topAfter4, _, _ := store.GetCollabTopic(wexamID)
		if topAfter4.Status == "resolved" {
			t.Fatalf("P0-1 REPRODUCED (#OTHER 签收 <wexamShort> with populated OTHER): closed WExam!")
		}
		_ = postFeishuAs("ou_linxi", "ev_d25_pop_run", "@_user_1 #OTHER 派发 dev-linux-box codex "+shortID)
		cmdsAfterPop, _ := store.ListCollabCommands(wexamID, 50)
		if len(cmdsAfterPop) != len(cmdsBefore) {
			t.Fatalf("P0-1 REPRODUCED (#OTHER 派发 with populated OTHER): dispatched WExam!")
		}

		// 5. Control: "#WEXAM 签收" properly signs off WExam!
		wRight := postFeishuAs("ou_zhouyue", "ev_d25_right_no", "@_user_1 #WEXAM 签收")
		topRight, _, _ := store.GetCollabTopic(wexamID)
		if topRight.Status != "resolved" {
			t.Fatalf("control failed (#WEXAM 签收): expected resolved, got %s resp=%s", topRight.Status, wRight.Body.String())
		}

		// 6. Fullwidth tags: "【WEXAM】断点续学" and "＃WEXAM：断点续学" must route to proj-wexam!
		for idx, msg := range []string{"@_user_1 【WEXAM】断点续学", "@_user_1 ＃WEXAM：断点续学"} {
			wFW := postFeishuAs("ou_zhouyue", fmt.Sprintf("ev_d25_fw_%d", idx), msg)
			var rFW map[string]any
			_ = json.Unmarshal(wFW.Body.Bytes(), &rFW)
			topFW, ok, _ := store.GetCollabTopic(fmt.Sprint(rFW["topicId"]))
			if !ok || topFW.ProjectID != wexamProj.ID || topFW.Title != "断点续学" {
				t.Fatalf("P0-1 REPRODUCED (fullwidth tag %q): got ok=%v proj=%q title=%q body=%s", msg, ok, topFW.ProjectID, topFW.Title, wFW.Body.String())
			}
		}
	})

	// ---- P0-2: Spaces before colon, role aliases (复核人), natural language, and 验收 criteria separation ----
	t.Run("P0_2_FeishuRoleSpacesAliasesNaturalLanguageAndCriteria", func(t *testing.T) {
		cases := []struct {
			id       string
			msg      string
			wantAss  int64
			wantRev  int64
			wantSign int64
		}{
			{"space_cn", "@_user_1 #WEXAM 断点续学。\n执行：林溪，复核 ：苏宁。", linxi.ID, suning.ID, zhouyue.ID},
			{"space_en", "@_user_1 #WEXAM 断点续学。\n执行：林溪，复核 : 苏宁。", linxi.ID, suning.ID, zhouyue.ID},
			{"alias_rev", "@_user_1 #WEXAM 断点续学。\n执行：林溪，复核人：苏宁。", linxi.ID, suning.ID, zhouyue.ID},
			{"space_ass", "@_user_1 #WEXAM 断点续学。\n执行 ：林溪，复核：苏宁。", linxi.ID, suning.ID, zhouyue.ID},
			{"space_sign", "@_user_1 #WEXAM 断点续学。\n执行：林溪，签收 ：苏宁。", linxi.ID, 0, suning.ID},
			{"natural_1", "@_user_1 #WEXAM 断点续学。\n请林溪执行，苏宁复核，我签收。", linxi.ID, suning.ID, zhouyue.ID},
			{"natural_2", "@_user_1 #WEXAM 请林溪处理断点续学，苏宁复核，我签收。", linxi.ID, suning.ID, zhouyue.ID},
			{"paren_role", "@_user_1 #WEXAM 断点续学。\n执行：林溪，复核：苏宁（测试）", linxi.ID, suning.ID, zhouyue.ID},
			{"criteria_short", "@_user_1 #WEXAM 断点续学。\n执行：林溪，复核：苏宁。\n验收：不发重奖", linxi.ID, suning.ID, zhouyue.ID},
		}
		for _, tc := range cases {
			w := postFeishuAs("ou_zhouyue", "ev_d25_p02_"+tc.id, tc.msg)
			var r map[string]any
			_ = json.Unmarshal(w.Body.Bytes(), &r)
			top, ok, _ := store.GetCollabTopic(fmt.Sprint(r["topicId"]))
			if !ok {
				t.Fatalf("P0-2 REPRODUCED (%s): topic not created! body=%s", tc.id, w.Body.String())
			}
			if top.AssigneeUserID != tc.wantAss || top.ReviewerUserID != tc.wantRev || top.SignerUserID != tc.wantSign {
				t.Fatalf("P0-2 REPRODUCED (%s): got ass=%d(%s) rev=%d(%s) sign=%d(%s), want %d/%d/%d",
					tc.id, top.AssigneeUserID, top.AssigneeName, top.ReviewerUserID, top.ReviewerName, top.SignerUserID, top.SignerName,
					tc.wantAss, tc.wantRev, tc.wantSign)
			}
		}

		// P2: Creation card should recommend ACTUAL online Linux device (dev-linux-box), NOT hardcoded laptop/Windows!
		mu.Lock()
		lastCard := ""
		if len(cards) > 0 {
			lastCard = cards[len(cards)-1]
		}
		mu.Unlock()
		if strings.Contains(lastCard, "laptop claude") || strings.Contains(lastCard, "Windows") {
			t.Fatalf("P2 REPRODUCED: Feishu receipt hardcoded laptop/Windows when only Linux dev-linux-box is online: %s", lastCard)
		}
		if !strings.Contains(lastCard, "dev-linux-box") {
			t.Fatalf("P2 REPRODUCED: Feishu receipt did not mention actual online device dev-linux-box: %s", lastCard)
		}

		// Conflicting duplicate reviewer ("复核：苏宁，复核：林溪") must be blocked!
		before := totalTopics()
		wDupRev := postFeishuAs("ou_zhouyue", "ev_d25_p02_duprev", "@_user_1 #WEXAM 断点续学。\n执行：林溪，复核：苏宁，复核：林溪。")
		if wDupRev.Code != http.StatusOK || totalTopics() != before {
			t.Fatalf("expected conflicting duplicate reviewer to be rejected, got body=%s delta=%d", wDupRev.Body.String(), totalTopics()-before)
		}
	})

	// ---- P1-2: Restart recovery must paginate >50 receipts AND preserve attempts count ----
	t.Run("P1_2_FeishuRestartRecoveryPaginatesOver50AndPreservesAttempts", func(t *testing.T) {
		mu.Lock()
		beforeCards := len(cards)
		mu.Unlock()

		baseTime := time.Now().UTC().Add(-2 * time.Minute)
		for i := 1; i <= 55; i++ {
			eid := fmt.Sprintf("ev_batch_%03d", i)
			if err := store.SaveFeishuEventReceipt(domain.FeishuEventReceipt{
				EventID:   eid,
				BotID:     bot.ID,
				MessageID: "om_" + eid,
				ChatID:    "oc_d25_group",
				Action:    "created_topic",
				TopicID:   fmt.Sprintf("ct_batch_%03d", i),
				ReplyMD:   fmt.Sprintf("### 回执 %03d", i),
				ReplySent: false,
				Attempts:  1,
				CreatedAt: baseTime.Add(time.Duration(i) * time.Millisecond),
			}); err != nil {
				t.Fatal(err)
			}
		}

		// Trigger restart recovery on a fresh collabHandlers (empty memory map, simulating process restart).
		freshH := &collabHandlers{deps: &deps{repo: store}, notifications: &notificationHandlers{service: notifSvc}}
		freshH.recoverPendingFeishuReceipts()

		deadline := time.Now().Add(4 * time.Second)
		sentDelta := 0
		for time.Now().Before(deadline) {
			mu.Lock()
			sentDelta = len(cards) - beforeCards
			mu.Unlock()
			if sentDelta >= 55 {
				break
			}
			time.Sleep(100 * time.Millisecond)
		}
		if sentDelta != 55 {
			t.Fatalf("P1-2 REPRODUCED: expected all 55 pending receipts recovered after restart, got %d", sentDelta)
		}
		rec55, found, _ := store.GetFeishuEventReceipt("ev_batch_055")
		if !found || !rec55.ReplySent || rec55.Attempts < 2 {
			t.Fatalf("P1-2/P2 REPRODUCED: batch-055 expected ReplySent=true & Attempts>=2, got found=%v rec=%+v", found, rec55)
		}
	})

	// ---- P1-3 (#78): Pending late feedback requires explicit disposition before signoff & clears on V3 adoption ----
	t.Run("P1_3_LateFeedbackDispositionAndV3Adoption", func(t *testing.T) {
		createTopicWithLate := func(tag string) (string, string) {
			wWR := callAs(ckZhou, http.MethodPost, "/api/collab/work-requests", map[string]any{
				"requestId":      "wr-78-" + tag,
				"projectId":      wexamProj.ID,
				"title":          "双人返修测试 " + tag,
				"description":    "实现边界校验",
				"assigneeUserId": linxi.ID,
				"reviewerUserId": suning.ID,
				"signerUserId":   zhouyue.ID,
			})
			var wr struct {
				TopicID string `json:"topicId"`
			}
			_ = json.Unmarshal(wWR.Body.Bytes(), &wr)
			// Deliver V1
			wEv1 := callAs(ckLin, http.MethodPost, "/api/collab/topics/"+wr.TopicID+"/loop-events", map[string]any{
				"eventId": "ev-78-v1-" + tag, "kind": "outcome", "source": "loop", "status": "review",
				"round": 1, "tool": "codex", "deviceId": "dev-linux-box", "summary": "V1 完成",
				"files":  []map[string]any{{"path": "a.txt", "change": "added"}},
				"checks": []map[string]any{{"name": "verify", "status": "passed"}},
			})
			var ev1Out struct {
				Candidate struct {
					ID string `json:"id"`
				} `json:"candidate"`
			}
			_ = json.Unmarshal(wEv1.Body.Bytes(), &ev1Out)
			v1ID := ev1Out.Candidate.ID
			if v1ID == "" {
				t.Fatalf("missing v1 candidate id: %s", wEv1.Body.String())
			}
			// B triggers round 2 rework, Companion claims it
			callAs(ckZhou, http.MethodPost, "/api/collab/topics/"+wr.TopicID+"/follow-up", map[string]any{
				"requestId": "fu-78-1-" + tag, "candidateId": v1ID, "feedback": "请补充边界值校验",
			})
			cmds, _ := store.ListCollabCommandsByFilter(wr.TopicID, nil, "continue", 0, 10)
			cmds[0].Status = "claimed"
			_, _ = store.UpdateCollabCommand(cmds[0])
			// A submits late feedback after round 2 already started
			wLate := callAs(ckLin, http.MethodPost, "/api/collab/topics/"+wr.TopicID+"/follow-up", map[string]any{
				"requestId": "fu-78-late-" + tag, "candidateId": v1ID, "feedback": "需要增加空表测试",
			})
			if wLate.Code != http.StatusCreated || !strings.Contains(wLate.Body.String(), "pending_next_round") {
				t.Fatalf("expected pending_next_round on late feedback, got %d: %s", wLate.Code, wLate.Body.String())
			}
			// Round 2 completes V2, C approves V2
			cmds[0].Status = "applied"
			_, _ = store.UpdateCollabCommand(cmds[0])
			if top, ok, _ := store.GetCollabTopic(wr.TopicID); ok {
				top.ActiveRound = 2
				_ = store.SaveCollabTopicMetadata(top)
			}
			wEv2 := callAs(ckLin, http.MethodPost, "/api/collab/topics/"+wr.TopicID+"/loop-events", map[string]any{
				"eventId": "ev-78-v2-" + tag, "kind": "outcome", "source": "loop", "status": "review",
				"round": 2, "tool": "codex", "deviceId": "dev-linux-box", "summary": "V2 完成边界校验",
				"files":  []map[string]any{{"path": "a.txt", "change": "modified"}},
				"checks": []map[string]any{{"name": "verify", "status": "passed"}},
			})
			var ev2Out struct {
				Candidate struct {
					ID string `json:"id"`
				} `json:"candidate"`
			}
			_ = json.Unmarshal(wEv2.Body.Bytes(), &ev2Out)
			v2ID := ev2Out.Candidate.ID
			callAs(ckSu, http.MethodPost, "/api/collab/topics/"+wr.TopicID+"/reviews", map[string]any{
				"requestId": "rev-78-v2-" + tag, "candidateId": v2ID, "decision": "approved",
			})
			return wr.TopicID, v2ID
		}

		// Path A: Bare signoff on V2 with unadopted late feedback MUST return 409 pending_late_feedback;
		// explicit ignorePendingLateFeedback=true succeeds and clears lateFeedbackCount!
		tidA, v2A := createTopicWithLate("ignore")
		wBareAcc := callAs(ckZhou, http.MethodPost, "/api/collab/topics/"+tidA+"/accept", map[string]any{
			"requestId": "acc-78-bare", "candidateId": v2A, "stage": "business_accepted",
		})
		if wBareAcc.Code != http.StatusConflict || !strings.Contains(wBareAcc.Body.String(), "pending_late_feedback") {
			t.Fatalf("P1-3 REPRODUCED: bare accept on V2 with unadopted late feedback returned %d instead of 409 pending_late_feedback: %s", wBareAcc.Code, wBareAcc.Body.String())
		}
		wIgnAcc := callAs(ckZhou, http.MethodPost, "/api/collab/topics/"+tidA+"/accept", map[string]any{
			"requestId": "acc-78-ignore", "candidateId": v2A, "stage": "business_accepted", "ignorePendingLateFeedback": true,
		})
		if wIgnAcc.Code != http.StatusCreated {
			t.Fatalf("expected explicit ignorePendingLateFeedback=true to succeed, got %d: %s", wIgnAcc.Code, wIgnAcc.Body.String())
		}

		// Path B: Opening V3 adopts the late feedback -> lateFeedbackCount becomes 0 and V3 signs off cleanly!
		tidB, v2B := createTopicWithLate("v3")
		time.Sleep(10 * time.Millisecond)
		callAs(ckZhou, http.MethodPost, "/api/collab/topics/"+tidB+"/follow-up", map[string]any{
			"requestId": "fu-78-v3", "candidateId": v2B, "feedback": "另请更新标题",
		})
		cmdsB, _ := store.ListCollabCommandsByFilter(tidB, nil, "continue", 0, 10)
		for _, cm := range cmdsB {
			if cm.Status == "queued" {
				cm.Status = "applied"
				_, _ = store.UpdateCollabCommand(cm)
			}
		}
		if top, ok, _ := store.GetCollabTopic(tidB); ok {
			top.ActiveRound = 3
			_ = store.SaveCollabTopicMetadata(top)
		}
		callAs(ckLin, http.MethodPost, "/api/collab/topics/"+tidB+"/loop-events", map[string]any{
			"eventId": "ev-78-v3", "kind": "outcome", "source": "loop", "status": "review",
			"round": 3, "tool": "codex", "deviceId": "dev-linux-box", "summary": "V3 已纳入空表测试并更新标题",
			"files":  []map[string]any{{"path": "a.txt", "change": "modified"}},
			"checks": []map[string]any{{"name": "verify", "status": "passed"}},
		})
		wDet3 := callAs(ckZhou, http.MethodGet, "/api/collab/topics/"+tidB, nil)
		var d3 struct {
			WorkSummary *CollabWorkSummary `json:"workSummary"`
		}
		_ = json.Unmarshal(wDet3.Body.Bytes(), &d3)
		if d3.WorkSummary == nil || d3.WorkSummary.LateFeedbackCount != 0 || d3.WorkSummary.CandidateID == "" {
			t.Fatalf("P1-3 REPRODUCED: after V3 adopted late feedback, expected LateFeedbackCount=0 and candidateId, got %+v", d3.WorkSummary)
		}
		v3ID := d3.WorkSummary.CandidateID
		callAs(ckSu, http.MethodPost, "/api/collab/topics/"+tidB+"/reviews", map[string]any{
			"requestId": "rev-78-v3", "candidateId": v3ID, "decision": "approved",
		})
		wAccV3 := callAs(ckZhou, http.MethodPost, "/api/collab/topics/"+tidB+"/accept", map[string]any{
			"requestId": "acc-78-v3", "candidateId": v3ID, "stage": "business_accepted",
		})
		if wAccV3.Code != http.StatusCreated {
			t.Fatalf("expected V3 signoff to succeed without ignore flag after V3 adopted late feedback, got %d: %s", wAccV3.Code, wAccV3.Body.String())
		}
	})
}

func TestWExam9360d8bfRetestGaps(t *testing.T) {
	t.Setenv("AGENTFLOW_AUTH_REQUIRED", "1")
	t.Setenv("AGENTFLOW_SESSION_SECRET", "wexam-9360-retest-secret-0123456789abcdef")
	t.Setenv("WEBUDDY_SIGNUP_ENABLED", "1")
	t.Setenv("AGENTFLOW_SCHEDULER_ENABLED", "false")
	t.Setenv("WEBUDDY_DATA_DIR", t.TempDir())

	var mu sync.Mutex
	var cards []string
	fakeFeishu := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(req.URL.Path, "tenant_access_token") {
			_, _ = w.Write([]byte(`{"code":0,"tenant_access_token":"t-9360","expire":7200}`))
			return
		}
		if strings.Contains(req.URL.Path, "/im/v1/messages") {
			var body map[string]any
			_ = json.NewDecoder(req.Body).Decode(&body)
			mu.Lock()
			cards = append(cards, fmt.Sprint(body["content"]))
			mu.Unlock()
			_, _ = w.Write([]byte(`{"code":0,"msg":"ok"}`))
			return
		}
		_, _ = w.Write([]byte(`{"code":0,"msg":"ok"}`))
	}))
	defer fakeFeishu.Close()

	store, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	notifSvc := notification.New(store)
	notifSvc.PublicURL = "https://buddy.example.com"
	notifSvc.FeishuApp.APIBase = fakeFeishu.URL
	srv := NewWithNotifications(store, engine.New(store, runtime.NewManager(filepath.Join(t.TempDir(), "ws"))), tracker.NewService(), "", "", notifSvc)

	regIdx := 0
	register := func(loginName, cnName string) (domain.User, *http.Cookie) {
		t.Helper()
		regIdx++
		raw, _ := json.Marshal(map[string]any{"login": loginName, "password": "pass12345678", "name": cnName})
		req := httptest.NewRequest(http.MethodPost, "http://example.com/api/auth/register", bytes.NewReader(raw))
		req.RemoteAddr = fmt.Sprintf("10.33.0.%d:12345", regIdx)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", "http://example.com")
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("register %s failed %d: %s", loginName, w.Code, w.Body.String())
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
	_, _ = register("admin9360", "管理员")
	zhouyue, ckZhou := register("zhouyue", "周悦")
	linxi, ckLin := register("linxi", "林溪")
	suning, ckSu := register("suning", "苏宁")

	members := []domain.ProjectMember{
		{UserID: zhouyue.ID, Role: "owner"},
		{UserID: linxi.ID, Role: "member"},
		{UserID: suning.ID, Role: "member"},
	}
	wexamProj := domain.Project{ID: "proj-wexam-9360", Name: "WExam", Key: "WEXAM", OwnerID: zhouyue.ID, Members: members}
	otherProj := domain.Project{ID: "proj-other-9360", Name: "其他业务", Key: "OTHER", OwnerID: zhouyue.ID, Members: members}
	for _, p := range []domain.Project{otherProj, wexamProj} {
		if err := store.PutProject(p); err != nil {
			t.Fatal(err)
		}
	}
	bot := domain.NotificationBot{
		ID: "bot-9360", ProjectID: otherProj.ID, OwnerID: zhouyue.ID,
		Provider: domain.BotProviderFeishuApp, Name: "Webuddy",
		BotID: "cli_wexam_9360", VerificationToken: "tok-9360",
		Enabled: true, InteractionEnabled: true, SecretConfigured: true,
	}
	if err := store.SaveNotificationBot(bot, "sec-9360"); err != nil {
		t.Fatal(err)
	}
	for _, b := range []struct {
		id  string
		uid int64
	}{{"ou_zhouyue", zhouyue.ID}, {"ou_linxi", linxi.ID}, {"ou_suning", suning.ID}} {
		if err := store.DB.Create(&domain.BotUserBinding{
			ID: repo.BotMessageID(bot.BotID, b.id), BotID: bot.BotID, SenderID: b.id, UserID: b.uid,
		}).Error; err != nil {
			t.Fatal(err)
		}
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

	type mentionSpec struct {
		Key    string `json:"key"`
		Name   string `json:"name"`
		OpenID string `json:"open_id"`
	}
	postFeishuMentions := func(senderOpenID, eventID, text string, mentions []mentionSpec) *httptest.ResponseRecorder {
		contentBytes, _ := json.Marshal(map[string]string{"text": text})
		mArr := make([]map[string]any, 0, len(mentions))
		for _, m := range mentions {
			mArr = append(mArr, map[string]any{
				"key":  m.Key,
				"name": m.Name,
				"id":   map[string]string{"open_id": m.OpenID},
			})
		}
		env := map[string]any{
			"schema": "2.0",
			"header": map[string]any{"event_id": eventID, "event_type": "im.message.receive_v1", "token": "tok-9360", "app_id": "cli_wexam_9360"},
			"event": map[string]any{
				"sender": map[string]any{"sender_type": "user", "sender_id": map[string]any{"open_id": senderOpenID}},
				"message": map[string]any{
					"message_id": "om_" + eventID, "chat_id": "oc_9360", "chat_type": "group", "message_type": "text",
					"mentions": mArr,
					"content":  string(contentBytes),
				},
			},
		}
		return callAs(nil, http.MethodPost, "/api/integrations/feishu/events", env)
	}
	totalTopics := func() int {
		all, _ := store.ListCollabTopics("")
		return len(all)
	}

	// ---- P0-1: Feishu @mentions keep bound member identity & unknown natural-language reviewer stops creation ----
	t.Run("P0_1_FeishuMentionsAndUnknownNaturalLanguageReviewer", func(t *testing.T) {
		allMentions := []mentionSpec{
			{Key: "@_user_1", Name: "Webuddy", OpenID: "ou_webuddy"},
			{Key: "@_user_2", Name: "林溪", OpenID: "ou_linxi"},
			{Key: "@_user_3", Name: "苏宁", OpenID: "ou_suning"},
		}
		mentionsFor := func(text string) []mentionSpec {
			var out []mentionSpec
			for _, m := range allMentions {
				if strings.Contains(text, m.Key) {
					out = append(out, m)
				}
			}
			return out
		}
		validCases := []struct {
			id       string
			text     string
			wantAss  int64
			wantRev  int64
			wantSign int64
			wantCrit string
		}{
			{"m_one", "@_user_1 #WEXAM 断点续学。\n请林溪执行，@_user_3 复核，我签收。", linxi.ID, suning.ID, zhouyue.ID, ""},
			{"m_both", "@_user_1 #WEXAM 断点续学。\n请@_user_2 执行，@_user_3 复核，我签收。", linxi.ID, suning.ID, zhouyue.ID, ""},
			{"m_kv_rev", "@_user_1 #WEXAM 断点续学。\n执行：林溪，复核：@_user_3 。", linxi.ID, suning.ID, zhouyue.ID, ""},
			{"m_kv_both", "@_user_1 #WEXAM 断点续学。\n执行：@_user_2 ，复核：@_user_3 ，签收：我。", linxi.ID, suning.ID, zhouyue.ID, ""},
			{"m_at_name", "@_user_1 #WEXAM 断点续学。\n请@林溪执行，@苏宁复核，我签收。", linxi.ID, suning.ID, zhouyue.ID, ""},
			{"nl_shenhe", "@_user_1 #WEXAM 断点续学。\n请林溪执行，苏宁审核，我签收。", linxi.ID, suning.ID, zhouyue.ID, ""},
			{"nl_after", "@_user_1 #WEXAM 断点续学。\n请林溪执行，苏宁复核后我签收。", linxi.ID, suning.ID, zhouyue.ID, ""},
			{"kv_crit_std", "@_user_1 #WEXAM 断点续学。\n执行：林溪\n复核：苏宁\n验收标准：不重复发星。", linxi.ID, suning.ID, zhouyue.ID, "不重复发星。"},
			{"kv_slash_sep", "@_user_1 #WEXAM 断点续学。\n执行:林溪 / 复核:苏宁 / 签收:周悦", linxi.ID, suning.ID, zhouyue.ID, ""},
		}
		for _, tc := range validCases {
			w := postFeishuMentions("ou_zhouyue", "ev_9360_p01_"+tc.id, tc.text, mentionsFor(tc.text))
			var out map[string]any
			_ = json.Unmarshal(w.Body.Bytes(), &out)
			top, ok, _ := store.GetCollabTopic(fmt.Sprint(out["topicId"]))
			if !ok {
				t.Fatalf("P0-1 REPRODUCED (%s): topic not created! body=%s", tc.id, w.Body.String())
			}
			if top.AssigneeUserID != tc.wantAss || top.ReviewerUserID != tc.wantRev || top.SignerUserID != tc.wantSign {
				t.Fatalf("P0-1 REPRODUCED (%s): got ass=%d(%s) rev=%d(%s) sign=%d(%s), want %d/%d/%d",
					tc.id, top.AssigneeUserID, top.AssigneeName, top.ReviewerUserID, top.ReviewerName, top.SignerUserID, top.SignerName,
					tc.wantAss, tc.wantRev, tc.wantSign)
			}
			if tc.wantCrit != "" && strings.TrimSpace(top.AcceptanceCriteria) != tc.wantCrit {
				t.Fatalf("P0-1 (%s): expected acceptanceCriteria=%q, got %q", tc.id, tc.wantCrit, top.AcceptanceCriteria)
			}
		}

		// Unknown natural-language reviewer ("王小明复核") AND ambiguous multi-reviewer ("复核：苏宁/周悦") MUST block creation!
		for _, bad := range []struct {
			id   string
			text string
		}{
			{"unknown_nl_rev", "@_user_1 #WEXAM 断点续学。\n请林溪执行，王小明复核，我签收。"},
			{"unknown_nl_ass", "@_user_1 #WEXAM 断点续学。\n请王小明执行，苏宁复核，我签收。"},
			{"multi_slash_rev", "@_user_1 #WEXAM 断点续学。\n执行：林溪，复核：苏宁/周悦"},
		} {
			before := totalTopics()
			w := postFeishuMentions("ou_zhouyue", "ev_9360_p01_bad_"+bad.id, bad.text, mentionsFor(bad.text))
			if totalTopics() != before || !strings.Contains(w.Body.String(), "invalid_role") {
				t.Fatalf("P0-1 REPRODUCED (%s): expected invalid_role with 0 topics created, got delta=%d body=%s", bad.id, totalTopics()-before, w.Body.String())
			}
		}
	})

	// ---- P0-2: Cross-project /reply with mismatched short ID MUST return reply_error, NEVER write into OTHER ----
	t.Run("P0_2_CrossProjectReplyMismatchNeverFallsBack", func(t *testing.T) {
		botMent := []mentionSpec{{Key: "@_user_1", Name: "Webuddy", OpenID: "ou_webuddy"}}
		wW := postFeishuMentions("ou_zhouyue", "ev_9360_p02_w", "@_user_1 #WEXAM 学生错题重新练习，答对奖励多少星？", botMent)
		wO := postFeishuMentions("ou_zhouyue", "ev_9360_p02_o", "@_user_1 #OTHER 年度经营报表使用什么金额单位？", botMent)
		var outW, outO map[string]any
		_ = json.Unmarshal(wW.Body.Bytes(), &outW)
		_ = json.Unmarshal(wO.Body.Bytes(), &outO)
		tidW, tidO := fmt.Sprint(outW["topicId"]), fmt.Sprint(outO["topicId"])
		shortW, shortO := feishuShortID(tidW), feishuShortID(tidO)

		callAs(ckLin, http.MethodPost, "/api/collab/topics/"+tidW+"/loop-events", map[string]any{
			"eventId": "evq-9360-w", "kind": "question", "status": "waiting_human", "round": 1,
			"questionId": "q_9360_w", "question": "学生答对题目后奖励多少星？",
		})
		callAs(ckLin, http.MethodPost, "/api/collab/topics/"+tidO+"/loop-events", map[string]any{
			"eventId": "evq-9360-o", "kind": "question", "status": "waiting_human", "round": 1,
			"questionId": "q_9360_o", "question": "年度经营报表使用什么金额单位？",
		})

		// Mismatched cross-project short ID (bare & #prefixed) + unknown 8-hex short ID must all fail with reply_error and 0 writes.
		for _, tc := range []struct {
			id   string
			text string
		}{
			{"bare", "@_user_1 #OTHER 回复 " + shortW + " 每题奖励两颗星"},
			{"hash", "@_user_1 #OTHER 回复 #" + shortW + " 每题奖励两颗星"},
			{"fake_hex", "@_user_1 #OTHER 回复 deadbeef 每题奖励两颗星"},
		} {
			wRep := postFeishuMentions("ou_zhouyue", "ev_9360_p02_bad_"+tc.id, tc.text, botMent)
			if !strings.Contains(wRep.Body.String(), "reply_error") {
				t.Fatalf("P0-2 REPRODUCED (%s): expected reply_error, got %s", tc.id, wRep.Body.String())
			}
			cmdsO, _ := store.ListCollabCommandsByFilter(tidO, nil, "reply", 0, 10)
			if len(cmdsO) != 0 {
				t.Fatalf("P0-2 REPRODUCED (%s): OTHER received %d leaked reply commands!", tc.id, len(cmdsO))
			}
		}

		// Positive control 1: matching short ID succeeds on OTHER
		wOkRef := postFeishuMentions("ou_zhouyue", "ev_9360_p02_okref", "@_user_1 #OTHER 回复 "+shortO+" 统一使用万元", botMent)
		if !strings.Contains(wOkRef.Body.String(), "replied_question") {
			t.Fatalf("expected matching short ID reply to succeed, got %s", wOkRef.Body.String())
		}
		// Positive control 2: natural language reply without topic ID succeeds on WExam (single open question in WExam)
		wOkAuto := postFeishuMentions("ou_zhouyue", "ev_9360_p02_okauto", "@_user_1 #WEXAM 回复 每题 奖励 两颗星", botMent)
		if !strings.Contains(wOkAuto.Body.String(), "replied_question") {
			t.Fatalf("expected natural language reply without ID to succeed, got %s", wOkAuto.Body.String())
		}
	})

	// ---- P1-1: Oversized delivery with unretrievable omitted files blocks formal review AND signoff ----
	t.Run("P1_1_IncompleteOversizedArtifactsBlockReviewAndSignoff", func(t *testing.T) {
		makeOversized := func(tag string, committedInHead bool, unretrievable []string) (string, string, map[string]any) {
			wWR := callAs(ckZhou, http.MethodPost, "/api/collab/work-requests", map[string]any{
				"requestId": "wr-big-" + tag, "projectId": wexamProj.ID, "title": "超限交付测试 " + tag,
				"description": "验证 45 文件交付完整性", "assigneeUserId": linxi.ID, "reviewerUserId": suning.ID, "signerUserId": zhouyue.ID,
			})
			var wr struct {
				TopicID string `json:"topicId"`
			}
			_ = json.Unmarshal(wWR.Body.Bytes(), &wr)
			files := make([]map[string]any, 0, 45)
			for i := 1; i <= 45; i++ {
				item := map[string]any{"path": fmt.Sprintf("zextra/f-%02d.txt", i), "change": "added"}
				if i <= 40 {
					item["url"] = fmt.Sprintf("/api/collab/topics/%s/sources/s_%02d/raw", wr.TopicID, i)
				}
				files = append(files, item)
			}
			wEv := callAs(ckLin, http.MethodPost, "/api/collab/topics/"+wr.TopicID+"/loop-events", map[string]any{
				"eventId": "ev-big-" + tag, "kind": "outcome", "source": "loop", "status": "review",
				"round": 1, "tool": "codex", "branch": "main", "headCommit": "a84666c512345678",
				"summary": "45 文件交付", "files": files, "checks": []map[string]any{{"name": "verify", "status": "passed"}},
				"artifactProofChecked":          true,
				"omittedFilesCommittedInHead":   committedInHead,
				"omittedFilesPublishedOnRemote": committedInHead,
				"unretrievableArtifacts":        unretrievable,
			})
			var evOut map[string]any
			_ = json.Unmarshal(wEv.Body.Bytes(), &evOut)
			cand, _ := evOut["candidate"].(map[string]any)
			return wr.TopicID, fmt.Sprint(cand["id"]), cand
		}

		// Case 1 (large45): 5 omitted files NOT committed in HEAD -> artifactsComplete=false, review & accept MUST fail 422!
		tidBad, cidBad, candBad := makeOversized("large45", false, []string{"zextra/f-41.txt", "zextra/f-45.txt"})
		acVal, acPresent := candBad["artifactsComplete"]
		if !acPresent || acVal != false {
			t.Fatalf("P1-1 REPRODUCED: expected explicit artifactsComplete=false in JSON, got present=%v val=%v cand=%v", acPresent, acVal, candBad)
		}
		if strings.Contains(fmt.Sprint(candBad["evidenceSummary"]), "请通过 Git 获取") {
			t.Fatalf("P1-1 REPRODUCED: large45 falsely told user to fetch uncommitted files via Git: %v", candBad["evidenceSummary"])
		}
		wRevBad := callAs(ckSu, http.MethodPost, "/api/collab/topics/"+tidBad+"/reviews", map[string]any{
			"requestId": "rev-bad-45", "candidateId": cidBad, "decision": "approved",
		})
		if wRevBad.Code != http.StatusUnprocessableEntity || !strings.Contains(wRevBad.Body.String(), "artifacts_incomplete") {
			t.Fatalf("P1-1 REPRODUCED: large45 formal review returned %d instead of 422 artifacts_incomplete: %s", wRevBad.Code, wRevBad.Body.String())
		}
		wAccBad := callAs(ckZhou, http.MethodPost, "/api/collab/topics/"+tidBad+"/accept", map[string]any{
			"requestId": "acc-bad-45", "candidateId": cidBad, "stage": "business_accepted",
		})
		if wAccBad.Code != http.StatusUnprocessableEntity || !strings.Contains(wAccBad.Body.String(), "artifacts_incomplete") {
			t.Fatalf("P1-1 REPRODUCED: large45 accept returned %d instead of 422 artifacts_incomplete: %s", wAccBad.Code, wAccBad.Body.String())
		}

		// Case 2 (published45): all 5 omitted files verified committed in HEAD -> artifactsComplete=true, review & accept return 201!
		tidGood, cidGood, candGood := makeOversized("published45", true, nil)
		if candGood["artifactsComplete"] != true {
			t.Fatalf("published45 expected artifactsComplete=true, got %v", candGood)
		}
		wRevGood := callAs(ckSu, http.MethodPost, "/api/collab/topics/"+tidGood+"/reviews", map[string]any{
			"requestId": "rev-good-45", "candidateId": cidGood, "decision": "approved",
		})
		if wRevGood.Code != http.StatusCreated {
			t.Fatalf("published45 expected formal review 201, got %d: %s", wRevGood.Code, wRevGood.Body.String())
		}
		wAccGood := callAs(ckZhou, http.MethodPost, "/api/collab/topics/"+tidGood+"/accept", map[string]any{
			"requestId": "acc-good-45", "candidateId": cidGood, "stage": "business_accepted",
		})
		if wAccGood.Code != http.StatusCreated {
			t.Fatalf("published45 expected accept 201, got %d: %s", wAccGood.Code, wAccGood.Body.String())
		}
	})
}

func TestWExamF71eff00RetestGaps(t *testing.T) {
	t.Setenv("AGENTFLOW_AUTH_REQUIRED", "true")
	t.Setenv("AGENTFLOW_SECRET", "test-secret-f71eff00-gaps")
	fakeFeishu := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(r.URL.Path, "tenant_access_token") {
			_, _ = w.Write([]byte(`{"code":0,"tenant_access_token":"t-f71","expire":7200}`))
			return
		}
		_, _ = w.Write([]byte(`{"code":0,"data":{"message_id":"om_reply_f71"}}`))
	}))
	defer fakeFeishu.Close()

	store, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	notifSvc := notification.New(store)
	notifSvc.PublicURL = "https://buddy.example.com"
	notifSvc.FeishuApp.APIBase = fakeFeishu.URL
	srv := NewWithNotifications(store, engine.New(store, runtime.NewManager(filepath.Join(t.TempDir(), "ws"))), tracker.NewService(), "", "", notifSvc)

	regIdx := 0
	register := func(loginName, cn string) (domain.User, *http.Cookie) {
		t.Helper()
		regIdx++
		body, _ := json.Marshal(map[string]any{"login": loginName, "password": "Password123!", "name": cn})
		req := httptest.NewRequest(http.MethodPost, "http://example.com/api/auth/register", bytes.NewReader(body))
		req.RemoteAddr = fmt.Sprintf("10.34.0.%d:12345", regIdx)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", "http://example.com")
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, req)
		if w.Code != http.StatusOK && w.Code != http.StatusCreated {
			t.Fatalf("register %s failed: %d %s", loginName, w.Code, w.Body.String())
		}
		var out struct {
			User domain.User `json:"user"`
		}
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		if cn != "" && out.User.ID > 0 {
			out.User.ChineseName = cn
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
	_, _ = register("adminf71", "管理员")
	zhouyue, ckZhou := register("zhouyue_f71", "周悦")
	linxi, ckLin := register("linxi_f71", "林溪")
	suning, ckSu := register("suning_f71", "苏宁")

	members := []domain.ProjectMember{
		{UserID: zhouyue.ID, Role: "owner"},
		{UserID: linxi.ID, Role: "member"},
		{UserID: suning.ID, Role: "member"},
	}
	wexamProj := domain.Project{ID: "proj-wexam-f71", Name: "WExam", Key: "WEXAM", OwnerID: zhouyue.ID, Members: members}
	otherProj := domain.Project{ID: "proj-other-f71", Name: "其他业务", Key: "OTHER", OwnerID: zhouyue.ID, Members: members}
	for _, p := range []domain.Project{otherProj, wexamProj} {
		if err := store.PutProject(p); err != nil {
			t.Fatal(err)
		}
	}

	bot := domain.NotificationBot{
		ID: "bot-f71", ProjectID: otherProj.ID, OwnerID: zhouyue.ID,
		Provider: domain.BotProviderFeishuApp, Name: "Webuddy",
		BotID: "cli_wexam_f71", VerificationToken: "tok-f71",
		Enabled: true, InteractionEnabled: true, SecretConfigured: true,
	}
	if err := store.SaveNotificationBot(bot, "sec-f71"); err != nil {
		t.Fatal(err)
	}
	for _, b := range []struct {
		id  string
		uid int64
	}{{"ou_zhouyue", zhouyue.ID}, {"ou_linxi", linxi.ID}, {"ou_suning", suning.ID}} {
		if err := store.DB.Create(&domain.BotUserBinding{
			ID: repo.BotMessageID(bot.BotID, b.id), BotID: bot.BotID, SenderID: b.id, UserID: b.uid,
		}).Error; err != nil {
			t.Fatal(err)
		}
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

	type mentionSpec struct {
		Key    string `json:"key"`
		Name   string `json:"name"`
		OpenID string `json:"open_id"`
	}
	postFeishu := func(senderOpenID, eventID, text string, mentions []mentionSpec) *httptest.ResponseRecorder {
		contentBytes, _ := json.Marshal(map[string]string{"text": text})
		mArr := make([]map[string]any, 0, len(mentions))
		for _, m := range mentions {
			mArr = append(mArr, map[string]any{
				"key":  m.Key,
				"name": m.Name,
				"id":   map[string]string{"open_id": m.OpenID},
			})
		}
		env := map[string]any{
			"schema": "2.0",
			"header": map[string]any{"event_id": eventID, "event_type": "im.message.receive_v1", "token": "tok-f71", "app_id": "cli_wexam_f71"},
			"event": map[string]any{
				"sender": map[string]any{"sender_type": "user", "sender_id": map[string]any{"open_id": senderOpenID}},
				"message": map[string]any{
					"message_id": "om_" + eventID, "chat_id": "oc_f71", "chat_type": "group", "message_type": "text",
					"mentions": mArr,
					"content":  string(contentBytes),
				},
			},
		}
		return callAs(nil, http.MethodPost, "/api/integrations/feishu/events", env)
	}
	totalTopics := func() int {
		all, _ := store.ListCollabTopics("")
		return len(all)
	}
	stdMentions := []mentionSpec{
		{Key: "@_user_1", Name: "Webuddy", OpenID: "ou_webuddy"},
		{Key: "@_user_2", Name: "林溪", OpenID: "ou_linxi"},
		{Key: "@_user_3", Name: "苏宁", OpenID: "ou_suning"},
	}
	mentionsFor := func(text string) []mentionSpec {
		var out []mentionSpec
		for _, m := range stdMentions {
			if strings.Contains(text, m.Key) {
				out = append(out, m)
			}
		}
		return out
	}

	// ---- P0-1: 审核/审核人/复核请/复核交给/多动作连写均必须保留复核人；普通需求短语不误判；未绑定同名账号必须拦截 ----
	t.Run("P0_1_AuditLabelRoleFirstProseAndUnboundSameName", func(t *testing.T) {
		positiveCases := []struct {
			id   string
			text string
		}{
			{"audit_at", "@_user_1 #WEXAM 断点续学。\n执行：林溪，审核：@_user_3 ，签收：周悦。"},
			{"audit_name", "@_user_1 #WEXAM 断点续学。\n执行：林溪，审核：苏宁，我签收。"},
			{"audit_label", "@_user_1 #WEXAM 断点续学。\n执行：林溪，审核人：苏宁，签收：周悦。"},
			{"audit_multiline", "@_user_1 #WEXAM 断点续学。\n执行：林溪\n审核：苏宁\n验收标准：不重复发星。"},
			{"role_first_hand", "@_user_1 #WEXAM 断点续学。\n交给林溪开发，复核交给苏宁，我签收。"},
			{"role_first_please", "@_user_1 #WEXAM 断点续学。\n请林溪执行，复核请@_user_3 ，我签收。"},
			{"space_clauses", "@_user_1 #WEXAM 断点续学。\n请@_user_2 执行 @_user_3 复核 我签收。"},
			{"conj_please", "@_user_1 #WEXAM 断点续学。\n请@_user_2 执行并请@_user_3 复核，我签收。"},
			{"after_hand", "@_user_1 #WEXAM 断点续学。\n请@_user_2 执行后交给@_user_3 复核，我签收。"},
		}
		for _, tc := range positiveCases {
			w := postFeishu("ou_zhouyue", "ev_f71_pos_"+tc.id, tc.text, mentionsFor(tc.text))
			var out map[string]any
			_ = json.Unmarshal(w.Body.Bytes(), &out)
			if out["action"] != "created_topic" {
				t.Fatalf("[%s] expected created_topic, got %s", tc.id, w.Body.String())
			}
			tid := fmt.Sprint(out["topicId"])
			tp, ok, _ := store.GetCollabTopic(tid)
			if !ok {
				t.Fatalf("[%s] topic missing: %s", tc.id, tid)
			}
			if tp.AssigneeUserID != linxi.ID || tp.ReviewerUserID != suning.ID || tp.SignerUserID != zhouyue.ID {
				t.Fatalf("P0-1 REPRODUCED [%s]: expected assignee=%d reviewer=%d signer=%d, got assignee=%d(%s) reviewer=%d(%s) signer=%d(%s)",
					tc.id, linxi.ID, suning.ID, zhouyue.ID,
					tp.AssigneeUserID, tp.AssigneeName, tp.ReviewerUserID, tp.ReviewerName, tp.SignerUserID, tp.SignerName)
			}
		}

		// P1-4: Ordinary feature sentences mentioning 审核/复核 MUST NOT be rejected as unknown person!
		proseCases := []struct {
			id   string
			text string
		}{
			{"prose_audit_status", "@_user_1 #WEXAM 添加答案审核状态。"},
			{"prose_self_review", "@_user_1 #WEXAM 答题结束后，用户可自行复核答案。"},
			{"prose_teacher_audit", "@_user_1 #WEXAM 学生查看老师审核后的答案。"},
		}
		for _, tc := range proseCases {
			before := totalTopics()
			w := postFeishu("ou_zhouyue", "ev_f71_prose_"+tc.id, tc.text, mentionsFor(tc.text))
			var out map[string]any
			_ = json.Unmarshal(w.Body.Bytes(), &out)
			if out["action"] != "created_topic" || totalTopics() != before+1 {
				t.Fatalf("P1-4 REPRODUCED [%s]: ordinary requirement falsely rejected: %s", tc.id, w.Body.String())
			}
			tp, _, _ := store.GetCollabTopic(fmt.Sprint(out["topicId"]))
			if tp.ReviewerUserID != 0 {
				t.Fatalf("P1-4 [%s]: ordinary requirement must not assign reviewer, got %d", tc.id, tp.ReviewerUserID)
			}
		}

		// Negative controls: explicit unknown reviewer / multi-person MUST STILL be rejected (invalid_role).
		rejectCases := []struct {
			id   string
			text string
		}{
			{"unknown_lead", "@_user_1 #WEXAM 断点续学。\n请林溪执行，交由王小明复核。"},
			{"unknown_bare", "@_user_1 #WEXAM 断点续学。\n请林溪执行，王小明复核，我签收。"},
			{"unknown_role_first", "@_user_1 #WEXAM 断点续学。\n请林溪执行，审核：王小明，我签收。"},
			{"multi_and_mention", "@_user_1 #WEXAM 断点续学。\n请林溪执行，@_user_3 和周悦复核。"},
		}
		for _, tc := range rejectCases {
			before := totalTopics()
			w := postFeishu("ou_zhouyue", "ev_f71_rej_"+tc.id, tc.text, mentionsFor(tc.text))
			var out map[string]any
			_ = json.Unmarshal(w.Body.Bytes(), &out)
			if out["action"] != "invalid_role" || totalTopics() != before {
				t.Fatalf("negative control [%s] must reject with invalid_role (countDelta=0), got %s", tc.id, w.Body.String())
			}
		}

		// P1-5: Unbound Feishu open_id whose display name matches an ALREADY-BOUND member ("苏宁") MUST NOT bind to existing suning!
		beforeUnbound := totalTopics()
		wUnboundSame := postFeishu("ou_zhouyue", "ev_f71_unbound_same", "@_user_1 #WEXAM 断点续学。\n执行：林溪，复核：@_user_3 ，签收：周悦。", []mentionSpec{
			{Key: "@_user_1", Name: "Webuddy", OpenID: "ou_webuddy"},
			{Key: "@_user_3", Name: "苏宁", OpenID: "ou_other_staff"},
		})
		var outUnbound map[string]any
		_ = json.Unmarshal(wUnboundSame.Body.Bytes(), &outUnbound)
		if outUnbound["action"] != "invalid_role" || totalTopics() != beforeUnbound {
			t.Fatalf("P1-5 REPRODUCED: unbound open_id with same display name as bound member was assigned instead of rejected: %s", wUnboundSame.Body.String())
		}
		// Control: bound ou_suning with mismatched display name "林溪" STILL resolves to suning!
		wBoundAlias := postFeishu("ou_zhouyue", "ev_f71_bound_alias", "@_user_1 #WEXAM 断点续学。\n执行：林溪，复核：@_user_3 ，签收：周悦。", []mentionSpec{
			{Key: "@_user_1", Name: "Webuddy", OpenID: "ou_webuddy"},
			{Key: "@_user_3", Name: "林溪", OpenID: "ou_suning"},
		})
		var outAlias map[string]any
		_ = json.Unmarshal(wBoundAlias.Body.Bytes(), &outAlias)
		if outAlias["action"] != "created_topic" {
			t.Fatalf("bound open_id alias control expected created_topic, got %s", wBoundAlias.Body.String())
		}
		tpAlias, _, _ := store.GetCollabTopic(fmt.Sprint(outAlias["topicId"]))
		if tpAlias.ReviewerUserID != suning.ID {
			t.Fatalf("bound open_id alias control expected reviewer=%d, got %d", suning.ID, tpAlias.ReviewerUserID)
		}
	})

	// ---- P0-2 & reply P2s: Punctuation-attached short ID, title-contains-shortID, own issue key, pure number ----
	t.Run("P0_2_ReplyPunctuationTitleOwnIssueAndRealNumber", func(t *testing.T) {
		createWithQuestion := func(projID, title, question, reqID string) (string, string) {
			wWR := callAs(ckZhou, http.MethodPost, "/api/collab/work-requests", map[string]any{
				"requestId": reqID, "projectId": projID, "title": title, "description": title,
				"assigneeUserId": linxi.ID, "signerUserId": zhouyue.ID,
			})
			var wr struct {
				TopicID  string `json:"topicId"`
				IssueKey string `json:"issueKey"`
			}
			_ = json.Unmarshal(wWR.Body.Bytes(), &wr)
			_ = callAs(ckLin, http.MethodPost, "/api/collab/topics/"+wr.TopicID+"/loop-events", map[string]any{
				"eventId": "ev-q-" + reqID, "kind": "question", "source": "loop", "status": "waiting_human",
				"round": 1, "tool": "codex", "questionId": "q-" + reqID, "question": question, "assignee": zhouyue.ChineseName,
			})
			return wr.TopicID, wr.IssueKey
		}

		wexamTID, _ := createWithQuestion(wexamProj.ID, "学生错题重新练习，答对奖励多少星？", "每道题奖励多少颗星？", "wr-f71-wexam")
		wexamShort := feishuShortID(wexamTID)
		otherTID, otherIssueKey := createWithQuestion(otherProj.ID, "年度经营报表参考任务 "+wexamShort, "年度经营报表采用什么金额单位？", "wr-f71-other")
		otherShort := feishuShortID(otherTID)
		botMent := []mentionSpec{{Key: "@_user_1", Name: "Webuddy", OpenID: "ou_webuddy"}}

		// All 4 cross-project variants MUST return reply_error and leave OTHER untouched!
		crossCases := []struct {
			id   string
			text string
		}{
			{"q_colon", fmt.Sprintf("@_user_1 #OTHER 回复 %s：每题奖励两颗星", wexamShort)},
			{"q_colon_space", fmt.Sprintf("@_user_1 #OTHER 回复 %s： 每题奖励两颗星", wexamShort)},
			{"q_comma", fmt.Sprintf("@_user_1 #OTHER 回复 %s，每题奖励两颗星", wexamShort)},
			{"q_title_collision", fmt.Sprintf("@_user_1 #OTHER 回复 %s 每题奖励两颗星", wexamShort)},
		}
		for _, tc := range crossCases {
			w := postFeishu("ou_zhouyue", "ev_f71_"+tc.id, tc.text, botMent)
			if !strings.Contains(w.Body.String(), "reply_error") {
				t.Fatalf("P0-2 REPRODUCED [%s]: cross-project reply was NOT blocked: %s", tc.id, w.Body.String())
			}
			if cmds, _ := store.ListCollabCommandsByFilter(otherTID, nil, "reply", 0, 10); len(cmds) != 0 {
				t.Fatalf("P0-2 REPRODUCED [%s]: OTHER received unexpected pending commands: %+v", tc.id, cmds)
			}
		}

		// P2: Own short ID with Chinese colon MUST strip the ID+colon from the recorded answer!
		wLocalColon := postFeishu("ou_zhouyue", "ev_f71_localcolon", fmt.Sprintf("@_user_1 #OTHER 回复 %s：统一使用万元", otherShort), botMent)
		if !strings.Contains(wLocalColon.Body.String(), "replied_question") {
			t.Fatalf("q-localcolon expected replied_question, got %s", wLocalColon.Body.String())
		}
		otherEntries, _ := store.ListCollabEntries(otherTID)
		foundCleanAnswer := false
		for _, e := range otherEntries {
			if strings.Contains(e.BodyMarkdown, "统一使用万元") {
				if strings.Contains(e.BodyMarkdown, otherShort) {
					t.Fatalf("P2 REPRODUCED [q-localcolon]: answer retained short ID prefix: %q", e.BodyMarkdown)
				}
				foundCleanAnswer = true
			}
		}
		if !foundCleanAnswer {
			t.Fatalf("q-localcolon expected clean answer '统一使用万元' in entries")
		}

		// Create fresh OTHER open question to test own IssueKey ("OTHER-1") and pure number ("100000 元").
		// First resolve previous OTHER topic so only 1 open question exists in OTHER.
		if tp, ok, _ := store.GetCollabTopic(otherTID); ok {
			tp.Status = "resolved"
			_, _ = store.UpdateCollabTopic(tp)
		}
		otherTID2, otherIssueKey2 := createWithQuestion(otherProj.ID, "第二份年度报表", "报表金额单位？", "wr-f71-other2")
		if otherIssueKey2 == "" {
			otherIssueKey2 = otherIssueKey
		}
		wOwnIssue := postFeishu("ou_zhouyue", "ev_f71_ownissue", fmt.Sprintf("@_user_1 #OTHER 回复 %s 统一使用万元", otherIssueKey2), botMent)
		if !strings.Contains(wOwnIssue.Body.String(), "replied_question") {
			t.Fatalf("P2 REPRODUCED [q-ownissue]: replying with own issue key %s failed: %s", otherIssueKey2, wOwnIssue.Body.String())
		}
		if tp, ok, _ := store.GetCollabTopic(otherTID2); ok {
			tp.Status = "resolved"
			_, _ = store.UpdateCollabTopic(tp)
		}
		_, _ = createWithQuestion(otherProj.ID, "预算上限确认", "预算上限是多少？", "wr-f71-other3")
		wRealNum := postFeishu("ou_zhouyue", "ev_f71_realnum", "@_user_1 #OTHER 回复 100000 元", botMent)
		if !strings.Contains(wRealNum.Body.String(), "replied_question") {
			t.Fatalf("P2 REPRODUCED [q-realnum]: numeric answer '100000 元' was falsely rejected as task ID: %s", wRealNum.Body.String())
		}
	})

	// ---- P1-1 / P1-2 / P2: Unpushed local commit, legacy zero-direct-link single file, exact checkout hint, incomplete WorkSummary ----
	t.Run("P1_1_P1_2_UnpushedAndLegacyZeroDirectBlockSignoff", func(t *testing.T) {
		// Case A: stale45 / private45 — Companion committed locally (omittedFilesCommittedInHead=true)
		// but omittedFilesPublishedOnRemote=false -> MUST be artifactsComplete=false, 422 on review & signoff,
		// and WorkSummary must switch reviewer primaryAction to "退回补齐" without "approve_review"!
		wWRStale := callAs(ckZhou, http.MethodPost, "/api/collab/work-requests", map[string]any{
			"requestId": "wr-f71-stale45", "projectId": wexamProj.ID, "title": "本地提交未推送",
			"description": "验证未推送提交不能签收", "assigneeUserId": linxi.ID, "reviewerUserId": suning.ID, "signerUserId": zhouyue.ID,
		})
		var wrStale struct {
			TopicID string `json:"topicId"`
		}
		_ = json.Unmarshal(wWRStale.Body.Bytes(), &wrStale)
		files45 := make([]map[string]any, 0, 45)
		for i := 1; i <= 45; i++ {
			item := map[string]any{"path": fmt.Sprintf("zextra/sample-%02d.txt", i), "change": "added", "sizeBytes": 128}
			if i <= 40 {
				item["url"] = fmt.Sprintf("/api/collab/topics/%s/sources/s_%02d/raw", wrStale.TopicID, i)
			}
			files45 = append(files45, item)
		}
		wEvStale := callAs(ckLin, http.MethodPost, "/api/collab/topics/"+wrStale.TopicID+"/loop-events", map[string]any{
			"eventId": "ev-f71-stale45", "kind": "outcome", "source": "loop", "status": "review",
			"round": 1, "tool": "codex", "branch": "feat/wexam", "headCommit": "c1158c3c762c9db0ae0bf09f4011257d718b79c9",
			"summary": "45 文件本地提交", "files": files45, "checks": []map[string]any{{"name": "verify", "status": "passed"}},
			"artifactProofChecked":          true,
			"omittedFilesCommittedInHead":   true,
			"omittedFilesPublishedOnRemote": false,
			"artifactCompletenessReason":    "unpushed_commit",
			"unretrievableArtifacts":        []string{"zextra/sample-41.txt", "zextra/sample-45.txt"},
		})
		var evStaleOut map[string]any
		_ = json.Unmarshal(wEvStale.Body.Bytes(), &evStaleOut)
		candStale, _ := evStaleOut["candidate"].(map[string]any)
		if candStale["artifactsComplete"] != false {
			t.Fatalf("P1-1 REPRODUCED [stale45]: expected artifactsComplete=false, got %v", candStale)
		}
		wRevStale := callAs(ckSu, http.MethodPost, "/api/collab/topics/"+wrStale.TopicID+"/reviews", map[string]any{
			"requestId": "rev-f71-stale45", "candidateId": fmt.Sprint(candStale["id"]), "decision": "approved",
		})
		if wRevStale.Code != http.StatusUnprocessableEntity {
			t.Fatalf("P1-1 REPRODUCED [stale45]: review expected 422, got %d %s", wRevStale.Code, wRevStale.Body.String())
		}
		// Check WorkSummary for reviewer SuNing: primaryAction should be "退回补齐" and NOT include "approve_review"
		wDetSu := callAs(ckSu, http.MethodGet, "/api/collab/topics/"+wrStale.TopicID, nil)
		var detSu struct {
			WorkSummary struct {
				PrimaryAction       string   `json:"primaryAction"`
				AllowedActions      []string `json:"allowedActions"`
				ArtifactsIncomplete bool     `json:"artifactsIncomplete"`
			} `json:"workSummary"`
		}
		_ = json.Unmarshal(wDetSu.Body.Bytes(), &detSu)
		hasApprove := false
		for _, a := range detSu.WorkSummary.AllowedActions {
			if a == "approve_review" {
				hasApprove = true
			}
		}
		if !detSu.WorkSummary.ArtifactsIncomplete || detSu.WorkSummary.PrimaryAction != "退回补齐" || hasApprove {
			t.Fatalf("P2 REPRODUCED [incomplete UI action]: expected primaryAction=退回补齐 without approve_review, got %+v", detSu.WorkSummary)
		}

		// Case B: old-single — Legacy 9360d8bf Companion delivers 1 oversized (4.25 MiB) untracked file with 0 direct URLs,
		// NO artifactProofChecked / omittedFilesCommittedInHead fields -> MUST be artifactsComplete=false and 422!
		wWROld := callAs(ckZhou, http.MethodPost, "/api/collab/work-requests", map[string]any{
			"requestId": "wr-f71-oldsingle", "projectId": wexamProj.ID, "title": "旧端单大文件",
			"description": "旧端单文件零直链", "assigneeUserId": linxi.ID, "reviewerUserId": suning.ID, "signerUserId": zhouyue.ID,
		})
		var wrOld struct {
			TopicID string `json:"topicId"`
		}
		_ = json.Unmarshal(wWROld.Body.Bytes(), &wrOld)
		wEvOld := callAs(ckLin, http.MethodPost, "/api/collab/topics/"+wrOld.TopicID+"/loop-events", map[string]any{
			"eventId": "ev-f71-oldsingle", "kind": "outcome", "source": "loop", "status": "review",
			"round": 1, "tool": "codex", "branch": "feat/wexam", "headCommit": "8c1c83e9b04ef7a4fd9336f806f7f55c41c28f91",
			"summary": "单大文件交付", "files": []map[string]any{{"path": "zextra/z-large.dat", "change": "added", "sizeBytes": 4456448}},
			"checks": []map[string]any{{"name": "verify", "status": "passed"}},
		})
		var evOldOut map[string]any
		_ = json.Unmarshal(wEvOld.Body.Bytes(), &evOldOut)
		candOld, _ := evOldOut["candidate"].(map[string]any)
		if candOld["artifactsComplete"] != false {
			t.Fatalf("P1-2 REPRODUCED [old-single]: legacy 0/1 oversized file was marked artifactsComplete=%v", candOld["artifactsComplete"])
		}
		wRevOld := callAs(ckSu, http.MethodPost, "/api/collab/topics/"+wrOld.TopicID+"/reviews", map[string]any{
			"requestId": "rev-f71-oldsingle", "candidateId": fmt.Sprint(candOld["id"]), "decision": "approved",
		})
		if wRevOld.Code != http.StatusUnprocessableEntity {
			t.Fatalf("P1-2 REPRODUCED [old-single]: review expected 422, got %d %s", wRevOld.Code, wRevOld.Body.String())
		}
		if strings.Contains(wRevOld.Body.String(), "未提交到 Git") {
			t.Fatalf("P2 [old-single/old-published]: legacy companion error should ask to upgrade Companion, not claim uncommitted: %s", wRevOld.Body.String())
		}

		// Case C: advanced45 / published45 — exact commit checkout in gitFetchHint (NOT `# short` comment!)
		wWRPub := callAs(ckZhou, http.MethodPost, "/api/collab/work-requests", map[string]any{
			"requestId": "wr-f71-pub45", "projectId": wexamProj.ID, "title": "已推送完整交付",
			"description": "验证精确提交检出提示", "assigneeUserId": linxi.ID, "reviewerUserId": suning.ID, "signerUserId": zhouyue.ID,
		})
		var wrPub struct {
			TopicID string `json:"topicId"`
		}
		_ = json.Unmarshal(wWRPub.Body.Bytes(), &wrPub)
		fullSHA := "e306e1005139b68dc8b353eb77f31e1f9851ce70"
		wEvPub := callAs(ckLin, http.MethodPost, "/api/collab/topics/"+wrPub.TopicID+"/loop-events", map[string]any{
			"eventId": "ev-f71-pub45", "kind": "outcome", "source": "loop", "status": "review",
			"round": 1, "tool": "codex", "branch": "feat/browser-guard", "headCommit": fullSHA,
			"summary": "45 文件已推送", "files": files45, "checks": []map[string]any{{"name": "verify", "status": "passed"}},
			"artifactProofChecked":          true,
			"omittedFilesCommittedInHead":   true,
			"omittedFilesPublishedOnRemote": true,
		})
		var evPubOut map[string]any
		_ = json.Unmarshal(wEvPub.Body.Bytes(), &evPubOut)
		candPub, _ := evPubOut["candidate"].(map[string]any)
		hint := fmt.Sprint(candPub["gitFetchHint"])
		if !strings.Contains(hint, "git checkout "+fullSHA) || strings.Contains(hint, "# ") {
			t.Fatalf("P2 REPRODUCED [advanced45]: gitFetchHint must checkout exact commit SHA instead of branch # comment, got %q", hint)
		}
	})
}

func TestWExam964fdf09RetestGaps(t *testing.T) {
	t.Setenv("AGENTFLOW_AUTH_REQUIRED", "true")
	t.Setenv("AGENTFLOW_SECRET", "test-secret-964fdf09-gaps")
	replySeq := 0
	fakeFeishu := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(r.URL.Path, "tenant_access_token") {
			_, _ = w.Write([]byte(`{"code":0,"tenant_access_token":"t-964","expire":7200}`))
			return
		}
		replySeq++
		_, _ = fmt.Fprintf(w, `{"code":0,"data":{"message_id":"om_bot_reply_%d"}}`, replySeq)
	}))
	defer fakeFeishu.Close()

	store, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	notifSvc := notification.New(store)
	notifSvc.PublicURL = "https://buddy.example.com"
	notifSvc.FeishuApp.APIBase = fakeFeishu.URL
	srv := NewWithNotifications(store, engine.New(store, runtime.NewManager(filepath.Join(t.TempDir(), "ws"))), tracker.NewService(), "", "", notifSvc)

	regIdx := 0
	register := func(loginName, cn string) (domain.User, *http.Cookie) {
		t.Helper()
		regIdx++
		body, _ := json.Marshal(map[string]any{"login": loginName, "password": "Password123!", "name": cn})
		req := httptest.NewRequest(http.MethodPost, "http://example.com/api/auth/register", bytes.NewReader(body))
		req.RemoteAddr = fmt.Sprintf("10.35.0.%d:12345", regIdx)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", "http://example.com")
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, req)
		if w.Code != http.StatusOK && w.Code != http.StatusCreated {
			t.Fatalf("register %s failed: %d %s", loginName, w.Code, w.Body.String())
		}
		var out struct {
			User domain.User `json:"user"`
		}
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		if cn != "" && out.User.ID > 0 {
			out.User.ChineseName = cn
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
	_, _ = register("admin964", "管理员")
	zhouyue, ckZhou := register("zhouyue_964", "周悦")
	linxi, ckLin := register("linxi_964", "林溪")
	suning, ckSu := register("suning_964", "苏宁")

	members := []domain.ProjectMember{
		{UserID: zhouyue.ID, Role: "owner"},
		{UserID: linxi.ID, Role: "member"},
		{UserID: suning.ID, Role: "member"},
	}
	wexamProj := domain.Project{ID: "proj-wexam-964", Name: "WExam", Key: "WEXAM", OwnerID: zhouyue.ID, Members: members}
	otherProj := domain.Project{ID: "proj-other-964", Name: "其他业务", Key: "OTHER", OwnerID: zhouyue.ID, Members: members}
	for _, p := range []domain.Project{otherProj, wexamProj} {
		if err := store.PutProject(p); err != nil {
			t.Fatal(err)
		}
	}

	bot := domain.NotificationBot{
		ID: "bot-964", ProjectID: otherProj.ID, OwnerID: zhouyue.ID,
		Provider: domain.BotProviderFeishuApp, Name: "Webuddy",
		BotID: "cli_wexam_964", VerificationToken: "tok-964",
		Enabled: true, InteractionEnabled: true, SecretConfigured: true,
	}
	if err := store.SaveNotificationBot(bot, "sec-964"); err != nil {
		t.Fatal(err)
	}
	for _, b := range []struct {
		id  string
		uid int64
	}{{"ou_zhouyue", zhouyue.ID}, {"ou_linxi", linxi.ID}, {"ou_suning", suning.ID}} {
		if err := store.DB.Create(&domain.BotUserBinding{
			ID: repo.BotMessageID(bot.BotID, b.id), BotID: bot.BotID, SenderID: b.id, UserID: b.uid,
		}).Error; err != nil {
			t.Fatal(err)
		}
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

	type mentionSpec struct {
		Key    string
		Name   string
		OpenID string
	}
	postFeishuEx := func(senderOpenID, eventID, msgID, parentID, rootID, text string, mentions []mentionSpec) *httptest.ResponseRecorder {
		contentBytes, _ := json.Marshal(map[string]string{"text": text})
		mArr := make([]map[string]any, 0, len(mentions))
		for _, m := range mentions {
			mArr = append(mArr, map[string]any{
				"key":  m.Key,
				"name": m.Name,
				"id":   map[string]string{"open_id": m.OpenID},
			})
		}
		msg := map[string]any{
			"message_id": msgID, "chat_id": "oc_964", "chat_type": "group", "message_type": "text",
			"mentions": mArr,
			"content":  string(contentBytes),
		}
		if parentID != "" {
			msg["parent_id"] = parentID
		}
		if rootID != "" {
			msg["root_id"] = rootID
		}
		env := map[string]any{
			"schema": "2.0",
			"header": map[string]any{"event_id": eventID, "event_type": "im.message.receive_v1", "token": "tok-964", "app_id": "cli_wexam_964"},
			"event": map[string]any{
				"sender":  map[string]any{"sender_type": "user", "sender_id": map[string]any{"open_id": senderOpenID}},
				"message": msg,
			},
		}
		return callAs(nil, http.MethodPost, "/api/integrations/feishu/events", env)
	}
	stdMentions := []mentionSpec{
		{Key: "@_user_1", Name: "Webuddy", OpenID: "ou_webuddy"},
		{Key: "@_user_2", Name: "林溪", OpenID: "ou_linxi"},
		{Key: "@_user_3", Name: "苏宁", OpenID: "ou_suning"},
	}
	mentionsFor := func(text string) []mentionSpec {
		var out []mentionSpec
		for _, m := range stdMentions {
			if strings.Contains(text, m.Key) {
				out = append(out, m)
			}
		}
		return out
	}
	totalTopics := func() int {
		all, _ := store.ListCollabTopics("")
		return len(all)
	}

	// ---- P0-1: Missing colon, "复核人是", "@苏宁 测试", "复核通过后", conflicting natural reviewers, unknown "审核人是王小明" ----
	t.Run("P0_1_RoleSpaceIsTestAfterPassAndConflict", func(t *testing.T) {
		posCases := []struct {
			id   string
			text string
		}{
			{"space_role", "@_user_1 #WEXAM 学习关卡支持断点续学。\n请@_user_2 执行，复核 @_user_3 ，我签收。"},
			{"role_is", "@_user_1 #WEXAM 学习关卡支持断点续学。\n请@_user_2 执行，复核人是@_user_3 ，我签收。"},
			{"role_noun_space", "@_user_1 #WEXAM 学习关卡支持断点续学。\n请@_user_2 执行，复核人 @_user_3 ，我签收。"},
			{"actor_test", "@_user_1 #WEXAM 学习关卡支持断点续学。\n@_user_2 开发，@_user_3 测试，我签收。"},
			{"actor_resp_test", "@_user_1 #WEXAM 学习关卡支持断点续学。\n@_user_2 开发，@_user_3 负责测试，我签收。"},
			{"review_pass_after", "@_user_1 #WEXAM 学习关卡支持断点续学。\n请林溪执行，@_user_3 复核通过后我签收。"},
		}
		for _, tc := range posCases {
			w := postFeishuEx("ou_zhouyue", "ev_964_p01_"+tc.id, "om_964_p01_"+tc.id, "", "", tc.text, mentionsFor(tc.text))
			var out map[string]any
			_ = json.Unmarshal(w.Body.Bytes(), &out)
			if out["action"] != "created_topic" {
				t.Fatalf("P0-1 REPRODUCED [%s]: expected created_topic, got %s", tc.id, w.Body.String())
			}
			tp, _, _ := store.GetCollabTopic(fmt.Sprint(out["topicId"]))
			if tp.AssigneeUserID != linxi.ID || tp.ReviewerUserID != suning.ID || tp.SignerUserID != zhouyue.ID {
				t.Fatalf("P0-1 REPRODUCED [%s]: expected assignee=%d reviewer=%d signer=%d, got assignee=%d reviewer=%d signer=%d",
					tc.id, linxi.ID, suning.ID, zhouyue.ID, tp.AssigneeUserID, tp.ReviewerUserID, tp.SignerUserID)
			}
		}

		// Conflicting natural reviewers & unknown "审核人是王小明" MUST return invalid_role!
		negCases := []struct {
			id   string
			text string
		}{
			{"conflict_two_natural", "@_user_1 #WEXAM 学习关卡支持断点续学。\n林溪执行，苏宁复核，周悦复核。"},
			{"conflict_changed_to", "@_user_1 #WEXAM 学习关卡支持断点续学。\n林溪执行，苏宁复核，改为周悦复核。"},
			{"unknown_is", "@_user_1 #WEXAM 学习关卡支持断点续学。\n请林溪执行，审核人是王小明，我签收。"},
		}
		for _, tc := range negCases {
			before := totalTopics()
			w := postFeishuEx("ou_zhouyue", "ev_964_neg_"+tc.id, "om_964_neg_"+tc.id, "", "", tc.text, mentionsFor(tc.text))
			var out map[string]any
			_ = json.Unmarshal(w.Body.Bytes(), &out)
			if out["action"] != "invalid_role" || totalTopics() != before {
				t.Fatalf("P0-1 REPRODUCED [%s]: expected invalid_role (countDelta=0), got %s", tc.id, w.Body.String())
			}
		}

		// Learning prose control: all ordinary requirements MUST still create topics cleanly!
		for i, prose := range []string{
			"@_user_1 #WEXAM 学生提交答案后进入待审核。",
			"@_user_1 #WEXAM 增加教师复核。",
			"@_user_1 #WEXAM 答案审核通过后给学生发星。",
			"@_user_1 #WEXAM 允许学生申请复核。",
			"@_user_1 #WEXAM 错题本补充单元测试。",
		} {
			before := totalTopics()
			id := fmt.Sprintf("prose_%d", i)
			w := postFeishuEx("ou_zhouyue", "ev_964_"+id, "om_964_"+id, "", "", prose, mentionsFor(prose))
			var out map[string]any
			_ = json.Unmarshal(w.Body.Bytes(), &out)
			if out["action"] != "created_topic" || totalTopics() != before+1 {
				t.Fatalf("prose control [%s] falsely rejected: %s", prose, w.Body.String())
			}
		}
	})

	// ---- P0-2: Quoted Feishu reply (parent_id/root_id) + copied card short ID / no-gap / backticks / brackets ----
	t.Run("P0_2_QuotedReplyAndCopiedCardShortID", func(t *testing.T) {
		botMent := []mentionSpec{{Key: "@_user_1", Name: "Webuddy", OpenID: "ou_webuddy"}}
		// Create WExam topic via Feishu event om_wexam_orig, and OTHER topic via om_other_orig (bot default is OTHER!)
		wCreateW := postFeishuEx("ou_zhouyue", "ev_964_cw", "om_wexam_orig", "", "", "@_user_1 #WEXAM 学生错题重新练习，答对奖励多少星？", botMent)
		var outCW map[string]any
		_ = json.Unmarshal(wCreateW.Body.Bytes(), &outCW)
		wexamTID := fmt.Sprint(outCW["topicId"])
		wexamShort := feishuShortID(wexamTID)

		wCreateO := postFeishuEx("ou_zhouyue", "ev_964_co", "om_other_orig", "", "", "@_user_1 #OTHER 年度经营报表使用什么金额单位？", botMent)
		var outCO map[string]any
		_ = json.Unmarshal(wCreateO.Body.Bytes(), &outCO)
		otherTID := fmt.Sprint(outCO["topicId"])
		otherShort := feishuShortID(otherTID)

		// Open one blocking question on each topic
		_ = callAs(ckLin, http.MethodPost, "/api/collab/topics/"+wexamTID+"/loop-events", map[string]any{
			"eventId": "ev-964-qw", "kind": "question", "source": "loop", "status": "waiting_human",
			"round": 1, "tool": "codex", "questionId": "q_964_w", "question": "每道题奖励多少颗星？", "assignee": zhouyue.ChineseName,
		})
		_ = callAs(ckLin, http.MethodPost, "/api/collab/topics/"+otherTID+"/loop-events", map[string]any{
			"eventId": "ev-964-qo", "kind": "question", "source": "loop", "status": "waiting_human",
			"round": 1, "tool": "codex", "questionId": "q_964_o", "question": "报表金额单位？", "assignee": zhouyue.ChineseName,
		})

		// 1. Cross-project copied card / label / backtick / no-gap formats MUST ALL return reply_error & leave OTHER untouched!
		badCross := []struct {
			id   string
			text string
		}{
			{"card_copied", fmt.Sprintf("@_user_1 #OTHER 回复 （短号 %s） 每题奖励两颗星", wexamShort)},
			{"card_plain", fmt.Sprintf("@_user_1 #OTHER 回复 短号 %s 每题奖励两颗星", wexamShort)},
			{"backtick", fmt.Sprintf("@_user_1 #OTHER 回复 `%s` 每题奖励两颗星", wexamShort)},
			{"nogap_hex", fmt.Sprintf("@_user_1 #OTHER 回复 %s每题奖励两颗星", wexamShort)},
			{"nogap_issue", "@_user_1 #OTHER 回复 WEXAM-1每题奖励两颗星"},
			{"talk_issue", "@_user_1 #OTHER 回复 任务 WEXAM-1：每题奖励两颗星"},
		}
		for _, tc := range badCross {
			w := postFeishuEx("ou_zhouyue", "ev_964_bad_"+tc.id, "om_964_bad_"+tc.id, "", "", tc.text, botMent)
			if !strings.Contains(w.Body.String(), "reply_error") {
				t.Fatalf("P0-2 REPRODUCED [%s]: cross-project ref was NOT blocked: %s", tc.id, w.Body.String())
			}
			if cmds, _ := store.ListCollabCommandsByFilter(otherTID, nil, "reply", 0, 10); len(cmds) != 0 {
				t.Fatalf("P0-2 REPRODUCED [%s]: OTHER got unexpected reply command", tc.id)
			}
		}

		// 2. Default-project copied card short ID for WExam (NO #OTHER!) MUST route to WExam (NOT default project OTHER)!
		// First check quoted-message contradiction: quoting WExam om_wexam_orig with #OTHER MUST return reply_error!
		wContra := postFeishuEx("ou_zhouyue", "ev_964_qcontra", "om_964_qcontra", "om_wexam_orig", "om_wexam_orig", "@_user_1 #OTHER 回复 每题奖励两颗星", botMent)
		if !strings.Contains(wContra.Body.String(), "reply_error") {
			t.Fatalf("P0-2 REPRODUCED [quoted-contradiction]: expected reply_error when quoting WExam under #OTHER, got %s", wContra.Body.String())
		}

		// 3. Quoting WExam original message om_wexam_orig with bare "回复 每题奖励两颗星" MUST route to WExam (NOT OTHER)!
		wQuoted := postFeishuEx("ou_zhouyue", "ev_964_quoted", "om_964_quoted", "om_wexam_orig", "om_wexam_orig", "@_user_1 回复 每题奖励两颗星", botMent)
		var outQuoted map[string]any
		_ = json.Unmarshal(wQuoted.Body.Bytes(), &outQuoted)
		if outQuoted["action"] != "replied_question" || fmt.Sprint(outQuoted["topicId"]) != wexamTID {
			t.Fatalf("P0-2 REPRODUCED [quoted-reply]: expected WExam %s, got %s", wexamTID, wQuoted.Body.String())
		}
		if cmdsO, _ := store.ListCollabCommandsByFilter(otherTID, nil, "reply", 0, 10); len(cmdsO) != 0 {
			t.Fatalf("P0-2 REPRODUCED [quoted-reply]: OTHER received reply command when WExam was quoted!")
		}

		// 4. Positive controls on OTHER: 【ownShort】 & ownShort。统一使用万元 strip brackets/period cleanly!
		wOwnB := postFeishuEx("ou_zhouyue", "ev_964_ownbrack", "om_964_ownbrack", "", "", fmt.Sprintf("@_user_1 #OTHER 回复 【%s】 统一使用万元", otherShort), botMent)
		if !strings.Contains(wOwnB.Body.String(), "replied_question") {
			t.Fatalf("P2 REPRODUCED [q-ownerparent]: own short ID in 【...】 rejected: %s", wOwnB.Body.String())
		}
	})

	// ---- P1-1, P1-2, P2: Inbox artifactsIncomplete, unpushed_commit reason, rework carry-forward (note-stale45 vs repair-stale45 vs upload-stale45), withdraw45 ----
	t.Run("P1_1_P1_2_ReworkIncompleteCarryForwardInboxAndWithdraw", func(t *testing.T) {
		root := t.TempDir()
		bareDir := filepath.Join(root, "origin.git")
		workDir := filepath.Join(root, "work")
		runGit := func(dir string, args ...string) string {
			t.Helper()
			cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
			cmd.Env = append(os.Environ(),
				"GIT_AUTHOR_NAME=Tester", "GIT_AUTHOR_EMAIL=test@example.com",
				"GIT_COMMITTER_NAME=Tester", "GIT_COMMITTER_EMAIL=test@example.com",
			)
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("git %v in %s: %v\n%s", args, dir, err, string(out))
			}
			return strings.TrimSpace(string(out))
		}
		_ = os.MkdirAll(bareDir, 0o755)
		_ = os.MkdirAll(workDir, 0o755)
		runGit(bareDir, "init", "--bare", "-q", "-b", "main")
		runGit(workDir, "init", "-q", "-b", "main")
		runGit(workDir, "remote", "add", "origin", bareDir)
		_ = os.WriteFile(filepath.Join(workDir, "README.md"), []byte("init\n"), 0o644)
		runGit(workDir, "add", ".")
		runGit(workDir, "commit", "-q", "-m", "base")
		runGit(workDir, "push", "-q", "-u", "origin", "main")

		// Bind local bare repo to WExam project
		boundRepo := domain.Repository{ID: "repo-wexam-964", ProjectID: wexamProj.ID, Name: "wexam-repo", CloneURL: bareDir}
		if err := store.PutRepository(boundRepo); err != nil {
			t.Fatal(err)
		}

		// Create local V1 commit H1 (NOT pushed yet!)
		runGit(workDir, "checkout", "-q", "-b", "feat/rework-test")
		_ = os.WriteFile(filepath.Join(workDir, "v1-missing.dat"), []byte("big-v1-content"), 0o644)
		runGit(workDir, "add", ".")
		runGit(workDir, "commit", "-q", "-m", "v1 unpushed")
		h1 := runGit(workDir, "rev-parse", "HEAD")

		// Helper to create work request bound to repo-wexam-964 and deliver stale V1 (40/45, 5 unpushed)
		makeStaleV1 := func(tag string) (string, string) {
			wWR := callAs(ckZhou, http.MethodPost, "/api/collab/work-requests", map[string]any{
				"requestId": "wr-964-" + tag, "projectId": wexamProj.ID, "repositoryId": boundRepo.ID,
				"title": "返修缺件验证 " + tag, "description": "验证返修缺件延续",
				"assigneeUserId": linxi.ID, "reviewerUserId": suning.ID, "signerUserId": zhouyue.ID,
			})
			var wr struct {
				TopicID string `json:"topicId"`
			}
			_ = json.Unmarshal(wWR.Body.Bytes(), &wr)
			files45 := make([]map[string]any, 0, 45)
			for i := 1; i <= 45; i++ {
				item := map[string]any{"path": fmt.Sprintf("zextra/f-%02d.txt", i), "change": "added", "sizeBytes": 100}
				if i <= 40 {
					item["url"] = fmt.Sprintf("/api/collab/topics/%s/sources/s_%02d/raw", wr.TopicID, i)
				}
				files45 = append(files45, item)
			}
			wEv := callAs(ckLin, http.MethodPost, "/api/collab/topics/"+wr.TopicID+"/loop-events", map[string]any{
				"eventId": "ev-v1-" + tag, "kind": "outcome", "source": "loop", "status": "review",
				"round": 1, "tool": "codex", "repositoryId": boundRepo.ID, "repoOrigin": bareDir,
				"branch": "feat/rework-test", "headCommit": h1, "commitOrRef": h1[:8],
				"summary": "V1 本地提交", "files": files45, "checks": []map[string]any{{"name": "verify", "status": "passed"}},
				"artifactProofChecked":          true,
				"omittedFilesCommittedInHead":   true,
				"omittedFilesPublishedOnRemote": false,
				"artifactCompletenessReason":    "unpushed_commit",
				"unretrievableArtifacts":        []string{"zextra/f-41.txt", "zextra/f-42.txt", "zextra/f-43.txt", "zextra/f-44.txt", "zextra/f-45.txt"},
			})
			var evOut map[string]any
			_ = json.Unmarshal(wEv.Body.Bytes(), &evOut)
			cand, _ := evOut["candidate"].(map[string]any)
			if fmt.Sprint(cand["artifactCompletenessReason"]) != "unpushed_commit" {
				t.Fatalf("P2 REPRODUCED [unpushed_commit]: expected reason=unpushed_commit, got %v", cand["artifactCompletenessReason"])
			}
			return wr.TopicID, fmt.Sprint(cand["id"])
		}

		// 1. Check P1-2: GET /api/collab/inbox MUST expose artifactsIncomplete=true AND delivery-sheet must NOT say 可验收!
		tidNote, cidV1 := makeStaleV1("note-stale45")
		wInboxSu := callAs(ckSu, http.MethodGet, "/api/collab/inbox", nil)
		var inboxOut struct {
			NeedsAction []map[string]any `json:"needsAction"`
		}
		_ = json.Unmarshal(wInboxSu.Body.Bytes(), &inboxOut)
		foundInbox := false
		for _, it := range inboxOut.NeedsAction {
			if fmt.Sprint(it["topicId"]) == tidNote {
				foundInbox = true
				if it["artifactsIncomplete"] != true {
					t.Fatalf("P1-2 REPRODUCED [inbox]: GET /api/collab/inbox missing artifactsIncomplete=true: %v", it)
				}
			}
		}
		if !foundInbox {
			t.Fatalf("expected tidNote %s in SuNing inbox", tidNote)
		}
		wSheet := callAs(ckSu, http.MethodGet, "/api/collab/topics/"+tidNote+"/delivery-sheet", nil)
		if strings.Contains(wSheet.Body.String(), "可验收") {
			t.Fatalf("P1-2 REPRODUCED [sheet]: delivery-sheet falsely said 可验收 while artifactsComplete=false: %s", wSheet.Body.String())
		}

		// 2. Check P1-1 [note-stale45]: SuNing returns V1 -> Linxi adds ONLY 1 note file (still unpushed!) -> V2 MUST STILL BE BLOCKED 422!
		wRet := callAs(ckSu, http.MethodPost, "/api/collab/topics/"+tidNote+"/follow-up", map[string]any{
			"requestId": "ret-note-1", "candidateId": cidV1, "feedback": "请补齐缺失文件",
		})
		if wRet.Code != http.StatusCreated {
			t.Fatalf("return V1 failed: %d %s", wRet.Code, wRet.Body.String())
		}
		_ = os.WriteFile(filepath.Join(workDir, "zextra-redelivery.txt"), []byte("redelivery note\n"), 0o644)
		runGit(workDir, "add", ".")
		runGit(workDir, "commit", "-q", "-m", "v2 note only still unpushed")
		h2 := runGit(workDir, "rev-parse", "HEAD")

		wEvV2Bad := callAs(ckLin, http.MethodPost, "/api/collab/topics/"+tidNote+"/loop-events", map[string]any{
			"eventId": "ev-v2-note-stale45", "kind": "outcome", "source": "loop", "status": "review",
			"round": 2, "tool": "codex", "repositoryId": boundRepo.ID, "repoOrigin": bareDir,
			"branch": "feat/rework-test", "baselineCommit": h1[:8], "headCommit": h2, "ancestorCommits": []string{h2, h1},
			"commitOrRef": h2[:8], "summary": "新增复验说明",
			"files": []map[string]any{{"path": "zextra/redelivery.txt", "change": "added", "sizeBytes": 32, "url": "/api/collab/topics/" + tidNote + "/sources/s_note/raw"}},
			"checks":                []map[string]any{{"name": "verify", "status": "passed"}},
			"artifactProofChecked":  true,
			"headPublishedOnRemote": false,
		})
		var evV2BadOut map[string]any
		_ = json.Unmarshal(wEvV2Bad.Body.Bytes(), &evV2BadOut)
		candV2Bad, _ := evV2BadOut["candidate"].(map[string]any)
		if candV2Bad["artifactsComplete"] != false {
			t.Fatalf("P1-1 REPRODUCED [note-stale45]: V2 with unresolved V1 missing files had artifactsComplete=%v", candV2Bad["artifactsComplete"])
		}
		wRevV2Bad := callAs(ckSu, http.MethodPost, "/api/collab/topics/"+tidNote+"/reviews", map[string]any{
			"requestId": "rev-v2-note-bad", "candidateId": fmt.Sprint(candV2Bad["id"]), "decision": "approved",
		})
		if wRevV2Bad.Code != http.StatusUnprocessableEntity {
			t.Fatalf("P1-1 REPRODUCED [note-stale45]: V2 formal review expected 422, got %d %s", wRevV2Bad.Code, wRevV2Bad.Body.String())
		}

		// 3. Check P1-1 [repair-stale45]: Push H1 to bareDir, deliver V2 with NO new file edits (headCommit == h1, headPublishedOnRemote == true) -> MUST become reviewable & pass 201!
		tidRepair, cidRepairV1 := makeStaleV1("repair-stale45")
		_ = callAs(ckSu, http.MethodPost, "/api/collab/topics/"+tidRepair+"/follow-up", map[string]any{
			"requestId": "ret-repair-1", "candidateId": cidRepairV1, "feedback": "请推送提交补齐缺失文件",
		})
		// Push feat/rework-test (contains both h1 and h2!) to bareDir
		runGit(workDir, "push", "-q", "-u", "origin", "feat/rework-test")
		commitChangedFalse := false
		wEvRepair := callAs(ckLin, http.MethodPost, "/api/collab/topics/"+tidRepair+"/loop-events", map[string]any{
			"eventId": "ev-v2-repair", "kind": "outcome", "source": "loop", "status": "review",
			"round": 2, "tool": "codex", "repositoryId": boundRepo.ID, "repoOrigin": bareDir,
			"branch": "feat/rework-test", "baselineCommit": h1[:8], "headCommit": h1, "ancestorCommits": []string{h1},
			"commitChanged": &commitChangedFalse, "commitOrRef": h1[:8], "summary": "已补推原提交到共享仓库",
			"files":                 []map[string]any{},
			"checks":                []map[string]any{{"name": "verify", "status": "passed"}},
			"artifactProofChecked":  true,
			"headPublishedOnRemote": true,
			"publishedRef":          "refs/heads/feat/rework-test",
		})
		var evRepairOut map[string]any
		_ = json.Unmarshal(wEvRepair.Body.Bytes(), &evRepairOut)
		candRepair, _ := evRepairOut["candidate"].(map[string]any)
		if candRepair["evidenceComplete"] != true || candRepair["artifactsComplete"] != true {
			t.Fatalf("P1-1 REPRODUCED [repair-stale45]: re-pushing H1 without dummy edits should produce complete V2, got %+v", candRepair)
		}
		wRevRepair := callAs(ckSu, http.MethodPost, "/api/collab/topics/"+tidRepair+"/reviews", map[string]any{
			"requestId": "rev-repair-ok", "candidateId": fmt.Sprint(candRepair["id"]), "decision": "approved",
		})
		if wRevRepair.Code != http.StatusCreated {
			t.Fatalf("P1-1 [repair-stale45]: expected review 201, got %d %s", wRevRepair.Code, wRevRepair.Body.String())
		}

		// 4. Check P2 [withdraw45]: Delete remote branch from bareDir (loose object h1 still in bareDir) -> review MUST fail 422!
		tidWithdraw, cidWithdrawV1 := makeStaleV1("withdraw45")
		_ = callAs(ckSu, http.MethodPost, "/api/collab/topics/"+tidWithdraw+"/follow-up", map[string]any{
			"requestId": "ret-withdraw-1", "candidateId": cidWithdrawV1, "feedback": "请补推",
		})
		wEvW2 := callAs(ckLin, http.MethodPost, "/api/collab/topics/"+tidWithdraw+"/loop-events", map[string]any{
			"eventId": "ev-v2-withdraw", "kind": "outcome", "source": "loop", "status": "review",
			"round": 2, "tool": "codex", "repositoryId": boundRepo.ID, "repoOrigin": bareDir,
			"branch": "feat/rework-test", "baselineCommit": h1[:8], "headCommit": h1, "ancestorCommits": []string{h1},
			"commitChanged": &commitChangedFalse, "commitOrRef": h1[:8], "summary": "已补推",
			"files": []map[string]any{}, "checks": []map[string]any{{"name": "verify", "status": "passed"}},
			"artifactProofChecked": true, "headPublishedOnRemote": true, "publishedRef": "refs/heads/feat/rework-test",
		})
		var evW2Out map[string]any
		_ = json.Unmarshal(wEvW2.Body.Bytes(), &evW2Out)
		candW2, _ := evW2Out["candidate"].(map[string]any)
		// Now withdraw/delete the branch from shared bare repo before review!
		runGit(bareDir, "branch", "-D", "feat/rework-test")
		wRevWithdrawn := callAs(ckSu, http.MethodPost, "/api/collab/topics/"+tidWithdraw+"/reviews", map[string]any{
			"requestId": "rev-withdrawn", "candidateId": fmt.Sprint(candW2["id"]), "decision": "approved",
		})
		if wRevWithdrawn.Code != http.StatusUnprocessableEntity {
			t.Fatalf("P2 REPRODUCED [withdraw45]: deleting shared branch before review should fail 422, got %d %s", wRevWithdrawn.Code, wRevWithdrawn.Body.String())
		}
	})
}

// TestWExam7edc7241RetestGaps reproduces all P0, P1, and backend P2 findings from
// ChatGPT's independent retest of 7edc7241 (Webuddy-7edc7241-Retest.zip):
//   - P0-1: Copying full task card line / title+(短号) / #collab URL / **WEXAM-1** routes to OTHER instead of WExam
//   - P0-2: Hand-typing compact role "复核人苏宁" / "审核人苏宁" / "测试人苏宁" / "质量复核人苏宁" / "复核人由苏宁担任" / "QA：苏宁"
//   - P1-1: Multi-round V1 -> V2 push -> branch withdraw -> V3 note-only loses zextra/z-large.dat and passes 201/201
//   - P1-2: Reply command with colon/no-gap ("回复：...", "回复: ...", "答复：...", "回复...") or bare quoted reply creates new topic
//   - P2: Answer prefix cleanup (q-card-tail, q-copy-title, q-carry-space) and withdrawn card summary contradiction
func TestWExam7edc7241RetestGaps(t *testing.T) {
	t.Setenv("AGENTFLOW_AUTH_REQUIRED", "true")
	t.Setenv("AGENTFLOW_SECRET", "test-secret-7edc7241-gaps")
	replySeq := 0
	fakeFeishu := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(r.URL.Path, "tenant_access_token") {
			_, _ = w.Write([]byte(`{"code":0,"tenant_access_token":"t-7edc","expire":7200}`))
			return
		}
		replySeq++
		_, _ = fmt.Fprintf(w, `{"code":0,"data":{"message_id":"om_bot_reply_7edc_%d"}}`, replySeq)
	}))
	defer fakeFeishu.Close()

	store, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	notifSvc := notification.New(store)
	notifSvc.PublicURL = "https://buddy.example.com"
	notifSvc.FeishuApp.APIBase = fakeFeishu.URL
	srv := NewWithNotifications(store, engine.New(store, runtime.NewManager(filepath.Join(t.TempDir(), "ws"))), tracker.NewService(), "", "", notifSvc)

	regIdx := 0
	register := func(loginName, cn string) (domain.User, *http.Cookie) {
		t.Helper()
		regIdx++
		body, _ := json.Marshal(map[string]any{"login": loginName, "password": "Password123!", "name": cn})
		req := httptest.NewRequest(http.MethodPost, "http://example.com/api/auth/register", bytes.NewReader(body))
		req.RemoteAddr = fmt.Sprintf("10.36.0.%d:12345", regIdx)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", "http://example.com")
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, req)
		if w.Code != http.StatusOK && w.Code != http.StatusCreated {
			t.Fatalf("register %s failed: %d %s", loginName, w.Code, w.Body.String())
		}
		var out struct {
			User domain.User `json:"user"`
		}
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		if cn != "" && out.User.ID > 0 {
			out.User.ChineseName = cn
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
	_, _ = register("admin7edc", "管理员")
	zhouyue, ckZhou := register("zhouyue_7edc", "周悦")
	linxi, ckLin := register("linxi_7edc", "林溪")
	suning, ckSu := register("suning_7edc", "苏宁")

	members := []domain.ProjectMember{
		{UserID: zhouyue.ID, Role: "owner"},
		{UserID: linxi.ID, Role: "member"},
		{UserID: suning.ID, Role: "member"},
	}
	wexamProj := domain.Project{ID: "proj-wexam-7edc", Name: "WExam", Key: "WEXAM", OwnerID: zhouyue.ID, Members: members}
	otherProj := domain.Project{ID: "proj-other-7edc", Name: "经营报表", Key: "OTHER", OwnerID: zhouyue.ID, Members: members}
	for _, p := range []domain.Project{otherProj, wexamProj} {
		if err := store.PutProject(p); err != nil {
			t.Fatal(err)
		}
	}

	bot := domain.NotificationBot{
		ID: "bot-7edc", ProjectID: otherProj.ID, OwnerID: zhouyue.ID,
		Provider: domain.BotProviderFeishuApp, Name: "Webuddy",
		BotID: "cli_7edc", VerificationToken: "tok_7edc",
		Enabled: true, InteractionEnabled: true, SecretConfigured: true,
	}
	if err := store.SaveNotificationBot(bot, "sec-7edc"); err != nil {
		t.Fatal(err)
	}
	for _, b := range []struct {
		id  string
		uid int64
	}{{"ou_zhouyue", zhouyue.ID}, {"ou_linxi", linxi.ID}, {"ou_suning", suning.ID}} {
		if err := store.DB.Create(&domain.BotUserBinding{
			ID: repo.BotMessageID(bot.BotID, b.id), BotID: bot.BotID, SenderID: b.id, UserID: b.uid,
		}).Error; err != nil {
			t.Fatal(err)
		}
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

	type mentionSpec struct {
		Key, Name, OpenID string
	}
	postFeishuEx := func(senderOpenID, eventID, msgID, parentID, rootID, text string, mentions []mentionSpec) *httptest.ResponseRecorder {
		t.Helper()
		contentRaw, _ := json.Marshal(map[string]string{"text": text})
		mArr := make([]map[string]any, 0, len(mentions))
		for _, m := range mentions {
			mArr = append(mArr, map[string]any{
				"key":  m.Key,
				"name": m.Name,
				"id":   map[string]string{"open_id": m.OpenID},
			})
		}
		msg := map[string]any{
			"message_id":   msgID,
			"chat_id":      "oc_group_7edc",
			"chat_type":    "group",
			"message_type": "text",
			"mentions":     mArr,
			"content":      string(contentRaw),
		}
		if parentID != "" {
			msg["parent_id"] = parentID
		}
		if rootID != "" {
			msg["root_id"] = rootID
		}
		env := map[string]any{
			"schema": "2.0",
			"header": map[string]any{
				"event_id":   eventID,
				"event_type": "im.message.receive_v1",
				"token":      "tok_7edc",
				"app_id":     "cli_7edc",
			},
			"event": map[string]any{
				"sender":  map[string]any{"sender_type": "user", "sender_id": map[string]any{"open_id": senderOpenID}},
				"message": msg,
			},
		}
		return callAs(nil, http.MethodPost, "/api/integrations/feishu/events", env)
	}
	stdMentions := []mentionSpec{
		{Key: "@_user_1", Name: "Webuddy", OpenID: "ou_webuddy"},
		{Key: "@_user_2", Name: "林溪", OpenID: "ou_linxi"},
		{Key: "@_user_3", Name: "苏宁", OpenID: "ou_suning"},
	}
	mentionsFor := func(text string) []mentionSpec {
		var out []mentionSpec
		for _, m := range stdMentions {
			if strings.Contains(text, m.Key) {
				out = append(out, m)
			}
		}
		return out
	}
	totalTopics := func() int {
		all, _ := store.ListCollabTopics("")
		return len(all)
	}

	// ---- P0-1 & P1-2: Copied full card line / URL / bold key / colon replies / bare quoted reply ----
	t.Run("P0_1_P1_2_CopiedFullCardLineURLBoldAndColonReply", func(t *testing.T) {
		createQuestionPair := func(tag string) (wTopicID, oTopicID, wMsgID, oMsgID, wIssueKey string) {
			t.Helper()
			wMsgID = "om_w_" + tag
			oMsgID = "om_o_" + tag
			w1 := postFeishuEx("ou_zhouyue", "ev_w_"+tag, wMsgID, "", "", "@_user_1 #WEXAM 学生错题重新练习，答对奖励多少星？", mentionsFor("@_user_1"))
			var out1 map[string]any
			_ = json.Unmarshal(w1.Body.Bytes(), &out1)
			wTopicID = fmt.Sprint(out1["topicId"])
			w2 := postFeishuEx("ou_zhouyue", "ev_o_"+tag, oMsgID, "", "", "@_user_1 #OTHER 年度经营报表采用什么金额单位？", mentionsFor("@_user_1"))
			var out2 map[string]any
			_ = json.Unmarshal(w2.Body.Bytes(), &out2)
			oTopicID = fmt.Sprint(out2["topicId"])

			// Open a blocking question on both topics
			_ = callAs(ckLin, http.MethodPost, "/api/collab/topics/"+wTopicID+"/loop-events", map[string]any{
				"eventId": "ev_qw_" + tag, "kind": "question", "status": "waiting_human",
				"round": 1, "questionId": "q_w_" + tag, "question": "学生错题重新练习，答对奖励多少星？",
			})
			_ = callAs(ckLin, http.MethodPost, "/api/collab/topics/"+oTopicID+"/loop-events", map[string]any{
				"eventId": "ev_qo_" + tag, "kind": "question", "status": "waiting_human",
				"round": 1, "questionId": "q_o_" + tag, "question": "年度经营报表采用什么金额单位？",
			})
			wTop, _, _ := store.GetCollabTopic(wTopicID)
			if wTop.LinkedIssueID != "" {
				if iss, ok := store.Issue(wTop.LinkedIssueID); ok {
					wIssueKey = fmt.Sprintf("WEXAM-%d", iss.Number)
				}
			}
			return
		}
		replyAnswerFor := func(topicID string) string {
			entries, _ := store.ListCollabEntries(topicID)
			qs := extractBlockingQuestions(entries)
			if len(qs) == 0 || qs[len(qs)-1].Status != "replied" {
				return ""
			}
			return qs[len(qs)-1].Reply
		}

		// 1. P0-1 & P2 positive routing to WExam with clean answer (no leaked card prefix/title/colon!)
		type routeCase struct {
			id       string
			buildMsg func(wID, wShort, wKey string) string
			parent   string // "" | "w"
		}
		for _, tc := range []routeCase{
			{"same_line", func(_, s, _ string) string {
				return "@_user_1 回复 任务：学生错题重新练习，答对奖励多少星？（短号 " + s + "） 每题奖励两颗星"
			}, ""},
			{"copy_plain", func(_, s, _ string) string {
				return "@_user_1 回复 学生错题重新练习（短号 " + s + "） 每题奖励两颗星"
			}, ""},
			{"copy_url", func(id, _, _ string) string {
				return "@_user_1 回复 http://127.0.0.1:43667/#collab:" + id + " 每题奖励两颗星"
			}, ""},
			{"copy_star", func(_, _, key string) string {
				return "@_user_1 回复 **" + key + "** 每题奖励两颗星"
			}, ""},
			{"card_tail", func(_, s, key string) string {
				return "@_user_1 回复 " + key + "（短号 " + s + "） 每题奖励两颗星"
			}, ""},
			{"copy_title", func(_, _, key string) string {
				return "@_user_1 回复 " + key + " · 学生错题重新练习，答对奖励多少星？ 每题奖励两颗星"
			}, ""},
			{"carry_good", func(_, s, _ string) string {
				return "@_user_1 回复 任务：学生错题重新练习，答对奖励多少星？（短号 " + s + "） 每题奖励两颗星"
			}, "w"},
			{"carry_space", func(_, _, _ string) string {
				return "@_user_1 回复 ：每题奖励两颗星"
			}, "w"},
			{"cn_colon", func(_, _, _ string) string {
				return "@_user_1 回复：每题奖励两颗星"
			}, "w"},
			{"ascii_colon", func(_, _, _ string) string {
				return "@_user_1 回复: 每题奖励两颗星"
			}, "w"},
			{"carry_colon", func(_, _, _ string) string {
				return "@_user_1 回复： 每题奖励两颗星"
			}, "w"},
			{"carry_word", func(_, _, _ string) string {
				return "@_user_1 答复：每题奖励两颗星"
			}, "w"},
			{"no_gap", func(_, _, _ string) string {
				return "@_user_1 回复每题奖励两颗星"
			}, "w"},
		} {
			wID, oID, wMsg, _, wKey := createQuestionPair(tc.id)
			beforeTopics := totalTopics()
			parent := ""
			if tc.parent == "w" {
				parent = wMsg
			}
			txt := tc.buildMsg(wID, feishuShortID(wID), wKey)
			res := postFeishuEx("ou_zhouyue", "ev_r_"+tc.id, "om_r_"+tc.id, parent, parent, txt, mentionsFor(txt))
			var out map[string]any
			_ = json.Unmarshal(res.Body.Bytes(), &out)
			if out["action"] != "replied_question" || totalTopics() != beforeTopics {
				t.Fatalf("P0-1/P1-2 REPRODUCED [%s]: expected replied_question (delta=0), got action=%v delta=%d body=%s",
					tc.id, out["action"], totalTopics()-beforeTopics, res.Body.String())
			}
			if gotO := replyAnswerFor(oID); gotO != "" {
				t.Fatalf("P0-1 REPRODUCED [%s]: wrongly wrote to OTHER: %q", tc.id, gotO)
			}
			if gotW := replyAnswerFor(wID); gotW != "每题奖励两颗星" {
				t.Fatalf("P0-1/P2 REPRODUCED [%s]: expected clean WExam answer '每题奖励两颗星', got %q", tc.id, gotW)
			}
		}

		// 2. Conflict cases MUST be intercepted (0 writes to BOTH WExam and OTHER, 0 new topics!)
		type conflictCase struct {
			id       string
			buildMsg func(wID, wShort string) string
			parent   string // "" | "o"
		}
		for _, tc := range []conflictCase{
			{"line_other", func(_, s string) string {
				return "@_user_1 #OTHER 回复 任务：学生错题重新练习，答对奖励多少星？（短号 " + s + "） 每题奖励两颗星"
			}, ""},
			{"carry_conflict", func(_, s string) string {
				return "@_user_1 回复 任务：学生错题重新练习，答对奖励多少星？（短号 " + s + "） 每题奖励两颗星"
			}, "o"},
			{"carry_link", func(id, _ string) string {
				return "@_user_1 回复 http://127.0.0.1:43503/#collab:" + id + " 每题奖励两颗星"
			}, "o"},
		} {
			wID, oID, _, oMsg, _ := createQuestionPair(tc.id)
			beforeTopics := totalTopics()
			parent := ""
			if tc.parent == "o" {
				parent = oMsg
			}
			txt := tc.buildMsg(wID, feishuShortID(wID))
			res := postFeishuEx("ou_zhouyue", "ev_c_"+tc.id, "om_c_"+tc.id, parent, parent, txt, mentionsFor(txt))
			var out map[string]any
			_ = json.Unmarshal(res.Body.Bytes(), &out)
			if out["action"] != "reply_error" || totalTopics() != beforeTopics || replyAnswerFor(wID) != "" || replyAnswerFor(oID) != "" {
				t.Fatalf("P0-1 REPRODUCED [conflict:%s]: expected reply_error with 0 writes, got action=%v w=%q o=%q delta=%d",
					tc.id, out["action"], replyAnswerFor(wID), replyAnswerFor(oID), totalTopics()-beforeTopics)
			}
		}

		// 3. P1-2: Bare quoted reply without command word when quoted task has open question MUST ask confirmation instead of silently creating a topic!
		wIDBare, oIDBare, wMsgBare, _, _ := createQuestionPair("bare_quote")
		beforeBare := totalTopics()
		resBare := postFeishuEx("ou_zhouyue", "ev_bare_quote", "om_bare_quote", wMsgBare, wMsgBare, "@_user_1 每题奖励两颗星", mentionsFor("@_user_1"))
		var outBare map[string]any
		_ = json.Unmarshal(resBare.Body.Bytes(), &outBare)
		if outBare["action"] == "created_topic" || totalTopics() != beforeBare || replyAnswerFor(oIDBare) != "" {
			t.Fatalf("P1-2 REPRODUCED [bare_quote]: quoting an open question without command must NOT silently create topic or touch OTHER, got %s delta=%d",
				resBare.Body.String(), totalTopics()-beforeBare)
		}
		_ = wIDBare

		// 4. Controls: amounts and date must stay plain answers on default project OTHER!
		// Close previous OTHER topics from earlier cases so OTHER has a single unambiguous open question.
		if allPrev, err := store.ListCollabTopics(otherProj.ID); err == nil {
			for _, pt := range allPrev {
				pt.Status = "resolved"
				_ = store.SaveCollabTopicMetadata(pt)
			}
		}
		for i, ans := range []string{"100,000 元", "100000 元", "10000000 元", "20261222 起生效"} {
			_, oID, _, _, _ := createQuestionPair(fmt.Sprintf("num_%d", i))
			txt := "@_user_1 回复 " + ans
			res := postFeishuEx("ou_zhouyue", fmt.Sprintf("ev_num_%d", i), fmt.Sprintf("om_num_%d", i), "", "", txt, mentionsFor(txt))
			var out map[string]any
			_ = json.Unmarshal(res.Body.Bytes(), &out)
			if out["action"] != "replied_question" || replyAnswerFor(oID) != ans {
				t.Fatalf("control [num_%d]: expected OTHER answer %q, got action=%v ans=%q body=%s", i, ans, out["action"], replyAnswerFor(oID), res.Body.String())
			}
			if ot, ok, _ := store.GetCollabTopic(oID); ok {
				ot.Status = "resolved"
				_ = store.SaveCollabTopicMetadata(ot)
			}
		}
	})

	// ---- P0-2: Compact no-space role phrasing + controls ----
	t.Run("P0_2_CompactNoSpaceRolesAndControls", func(t *testing.T) {
		for _, tc := range []struct {
			id   string
			text string
		}{
			{"compact_reviewer", "@_user_1 #WEXAM 实现学习关卡断点续学。\n林溪执行，复核人苏宁，我签收。"},
			{"compact_auditor", "@_user_1 #WEXAM 实现学习关卡断点续学。\n林溪执行，审核人苏宁，我签收。"},
			{"compact_tester", "@_user_1 #WEXAM 实现学习关卡断点续学。\n林溪执行，测试人苏宁，我签收。"},
			{"compact_quality_reviewer", "@_user_1 #WEXAM 实现学习关卡断点续学。\n林溪执行，质量复核人苏宁，我签收。"},
			{"compact_mention", "@_user_1 #WEXAM 实现学习关卡断点续学。\n林溪执行，复核人@_user_3 ，我签收。"},
			{"compact_danren", "@_user_1 #WEXAM 实现学习关卡断点续学。\n林溪执行，复核人由苏宁担任，我签收。"},
			{"compact_danren_mention", "@_user_1 #WEXAM 实现学习关卡断点续学。\n@_user_2 执行，复核人由 @_user_3 担任，验收人是我。"},
			{"qa_colon", "@_user_1 #WEXAM 实现学习关卡断点续学。\n林溪开发，QA：苏宁，我验收。"},
		} {
			w := postFeishuEx("ou_zhouyue", "ev_cpos_"+tc.id, "om_cpos_"+tc.id, "", "", tc.text, mentionsFor(tc.text))
			var out map[string]any
			_ = json.Unmarshal(w.Body.Bytes(), &out)
			if out["action"] != "created_topic" {
				t.Fatalf("P0-2 REPRODUCED [%s]: expected created_topic, got %s", tc.id, w.Body.String())
			}
			tp, _, _ := store.GetCollabTopic(fmt.Sprint(out["topicId"]))
			if tp.AssigneeUserID != linxi.ID || tp.ReviewerUserID != suning.ID || tp.SignerUserID != zhouyue.ID {
				t.Fatalf("P0-2 REPRODUCED [%s]: expected assignee=%d reviewer=%d signer=%d, got assignee=%d reviewer=%d signer=%d",
					tc.id, linxi.ID, suning.ID, zhouyue.ID, tp.AssigneeUserID, tp.ReviewerUserID, tp.SignerUserID)
			}
		}

		for _, tc := range []struct {
			id   string
			text string
		}{
			{"compact_unknown", "@_user_1 #WEXAM 实现学习关卡断点续学。\n林溪执行，复核人王小明，我签收。"},
			{"compact_multi_he", "@_user_1 #WEXAM 实现学习关卡断点续学。\n林溪执行，复核人苏宁和周悦，我签收。"},
			{"compact_multi_dun", "@_user_1 #WEXAM 实现学习关卡断点续学。\n林溪执行，复核人苏宁、周悦，我签收。"},
			{"compact_multi_mention", "@_user_1 #WEXAM 实现学习关卡断点续学。\n林溪执行，复核人@_user_3 和周悦，我签收。"},
		} {
			before := totalTopics()
			w := postFeishuEx("ou_zhouyue", "ev_cneg_"+tc.id, "om_cneg_"+tc.id, "", "", tc.text, mentionsFor(tc.text))
			var out map[string]any
			_ = json.Unmarshal(w.Body.Bytes(), &out)
			if out["action"] != "invalid_role" || totalTopics() != before {
				t.Fatalf("P0-2 REPRODUCED [%s]: expected invalid_role (delta=0), got %s", tc.id, w.Body.String())
			}
		}

		for i, prose := range []string{
			"@_user_1 #WEXAM 学习页显示复核人姓名。",
			"@_user_1 #WEXAM 错题记录中显示复核人姓名。",
			"@_user_1 #WEXAM 复核人可以看见答题明细。",
			"@_user_1 #WEXAM 复核人没有填写时不要显示空白。",
			"@_user_1 #WEXAM 学习页显示测试人员姓名。",
			"@_user_1 #WEXAM 审核人可查看错题。",
		} {
			w := postFeishuEx("ou_zhouyue", fmt.Sprintf("ev_cprose_%d", i), fmt.Sprintf("om_cprose_%d", i), "", "", prose, mentionsFor(prose))
			var out map[string]any
			_ = json.Unmarshal(w.Body.Bytes(), &out)
			if out["action"] != "created_topic" {
				t.Fatalf("P0-2 prose control [%d]: expected created_topic, got %s", i, w.Body.String())
			}
			tp, _, _ := store.GetCollabTopic(fmt.Sprint(out["topicId"]))
			if tp.ReviewerUserID != 0 {
				t.Fatalf("P0-2 prose control [%d]: must not assign reviewer, got %d", i, tp.ReviewerUserID)
			}
		}
	})

	// ---- P1-1 & P2: Multi-round V1 -> V2 push -> branch withdraw -> V3 note-only (drop-stale45) ----
	t.Run("P1_1_MultiRoundWithdrawV3DropAndSummary", func(t *testing.T) {
		runGit := func(dir string, args ...string) string {
			t.Helper()
			cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
			cmd.Env = append(os.Environ(),
				"GIT_AUTHOR_NAME=Tester", "GIT_AUTHOR_EMAIL=tester@example.com",
				"GIT_COMMITTER_NAME=Tester", "GIT_COMMITTER_EMAIL=tester@example.com",
			)
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("git %v in %s: %v\n%s", args, dir, err, string(out))
			}
			return strings.TrimSpace(string(out))
		}
		tmpRoot := t.TempDir()
		bareDir := filepath.Join(tmpRoot, "shared.git")
		_ = os.MkdirAll(bareDir, 0o755)
		runGit(bareDir, "init", "--bare", "-q")
		workDir := filepath.Join(tmpRoot, "work")
		runGit(tmpRoot, "clone", "-q", bareDir, workDir)
		_ = os.WriteFile(filepath.Join(workDir, "README.md"), []byte("init\n"), 0o644)
		runGit(workDir, "add", ".")
		runGit(workDir, "commit", "-q", "-m", "init")
		runGit(workDir, "branch", "-M", "main")
		runGit(workDir, "push", "-q", "-u", "origin", "main")
		baseCommit := runGit(workDir, "rev-parse", "HEAD")

		runGit(workDir, "checkout", "-q", "-b", "feat/drop-v3")
		_ = os.MkdirAll(filepath.Join(workDir, "zextra"), 0o755)
		_ = os.WriteFile(filepath.Join(workDir, "zextra/sample-28.txt"), []byte("s28\n"), 0o644)
		_ = os.WriteFile(filepath.Join(workDir, "zextra/z-large.dat"), []byte("bigdata\n"), 0o644)
		runGit(workDir, "add", ".")
		runGit(workDir, "commit", "-q", "-m", "v1 45 files")
		h1 := runGit(workDir, "rev-parse", "HEAD")

		boundRepo := domain.Repository{
			ID: "repo_drop_7edc", ProjectID: wexamProj.ID, Name: "intel",
			CloneURL: bareDir, DefaultBranch: "main",
		}
		if err := store.PutRepository(boundRepo); err != nil {
			t.Fatal(err)
		}

		// Create work request
		wCreate := callAs(ckZhou, http.MethodPost, "/api/collab/work-requests", map[string]any{
			"projectId": wexamProj.ID, "repositoryId": boundRepo.ID, "baseBranch": "feat/drop-v3",
			"title": "drop-stale45", "description": "交付 45 件", "requestId": "wr-drop-7edc",
			"assigneeUserId": linxi.ID, "reviewerUserId": suning.ID, "signerUserId": zhouyue.ID,
		})
		var wrOut struct {
			TopicID string `json:"topicId"`
		}
		_ = json.Unmarshal(wCreate.Body.Bytes(), &wrOut)
		tid := wrOut.TopicID

		// V1: 1 uploaded + 2 omitted (sample-28 + z-large.dat), NOT pushed
		commitTrue := true
		wV1 := callAs(ckLin, http.MethodPost, "/api/collab/topics/"+tid+"/loop-events", map[string]any{
			"eventId": "ev-drop-v1", "kind": "outcome", "source": "loop", "status": "review",
			"round": 1, "tool": "codex", "repositoryId": boundRepo.ID, "repoOrigin": bareDir,
			"branch": "feat/drop-v3", "baselineCommit": baseCommit[:8], "headCommit": h1,
			"ancestorCommits": []string{h1, baseCommit}, "commitChanged": &commitTrue, "commitOrRef": h1[:8],
			"summary": "V1 完成",
			"files": []map[string]any{
				{"path": "wesearch/a.py", "change": "modified", "sizeBytes": 12, "url": "/api/collab/topics/" + tid + "/sources/s1/raw"},
				{"path": "zextra/sample-28.txt", "change": "added", "sizeBytes": 12},
				{"path": "zextra/z-large.dat", "change": "added", "sizeBytes": 4456448},
			},
			"checks":                        []map[string]any{{"name": "verify", "status": "passed"}},
			"artifactProofChecked":          true,
			"omittedFilesCommittedInHead":   true,
			"omittedFilesPublishedOnRemote": false,
			"headPublishedOnRemote":         false,
			"artifactCompletenessReason":    "unpushed_commit",
			"unretrievableArtifacts":        []string{"zextra/sample-28.txt", "zextra/z-large.dat"},
		})
		var v1Out map[string]any
		_ = json.Unmarshal(wV1.Body.Bytes(), &v1Out)
		cidV1 := fmt.Sprint(v1Out["candidate"].(map[string]any)["id"])

		// Return V1
		_ = callAs(ckSu, http.MethodPost, "/api/collab/topics/"+tid+"/follow-up", map[string]any{
			"requestId": "ret-drop-1", "candidateId": cidV1, "feedback": "请补齐缺失文件并推送",
		})

		// V2: uploads sample-28 + redelivery.txt directly, leaves z-large.dat on Git, PUSHES H2!
		_ = os.WriteFile(filepath.Join(workDir, "zextra/redelivery.txt"), []byte("v2 note\n"), 0o644)
		runGit(workDir, "add", ".")
		runGit(workDir, "commit", "-q", "-m", "v2 note + push")
		h2 := runGit(workDir, "rev-parse", "HEAD")
		runGit(workDir, "push", "-q", "-u", "origin", "feat/drop-v3")

		wV2 := callAs(ckLin, http.MethodPost, "/api/collab/topics/"+tid+"/loop-events", map[string]any{
			"eventId": "ev-drop-v2", "kind": "outcome", "source": "loop", "status": "review",
			"round": 2, "tool": "codex", "repositoryId": boundRepo.ID, "repoOrigin": bareDir,
			"branch": "feat/drop-v3", "baselineCommit": h1[:8], "headCommit": h2,
			"ancestorCommits": []string{h2, h1, baseCommit}, "commitChanged": &commitTrue, "commitOrRef": h2[:8],
			"summary": "V2 补推并附说明",
			"files": []map[string]any{
				{"path": "zextra/sample-28.txt", "change": "added", "sizeBytes": 12, "url": "/api/collab/topics/" + tid + "/sources/s28/raw"},
				{"path": "zextra/redelivery.txt", "change": "added", "sizeBytes": 12, "url": "/api/collab/topics/" + tid + "/sources/sred/raw"},
			},
			"checks":                []map[string]any{{"name": "verify", "status": "passed"}},
			"artifactProofChecked":  true,
			"headPublishedOnRemote": true,
			"publishedRef":          "refs/heads/feat/drop-v3",
		})
		var v2Out map[string]any
		_ = json.Unmarshal(wV2.Body.Bytes(), &v2Out)
		cidV2 := fmt.Sprint(v2Out["candidate"].(map[string]any)["id"])

		// Now withdraw the shared branch from bareDir BEFORE review!
		runGit(bareDir, "branch", "-D", "feat/drop-v3")

		// Check P2: deliverySheet & inbox MUST expose zextra/z-large.dat AND MUST NOT claim "可按精确提交通过 Git 获取"!
		wSheet2 := callAs(ckSu, http.MethodGet, "/api/collab/topics/"+tid+"/delivery-sheet", nil)
		var sheet2 struct {
			CurrentCandidate struct {
				ArtifactsComplete      bool     `json:"artifactsComplete"`
				UnretrievableArtifacts []string `json:"unretrievableArtifacts"`
				EvidenceSummary        string   `json:"evidenceSummary"`
			} `json:"currentCandidate"`
		}
		_ = json.Unmarshal(wSheet2.Body.Bytes(), &sheet2)
		if sheet2.CurrentCandidate.ArtifactsComplete {
			t.Fatalf("P1-1: V2 after branch withdrawal must have artifactsComplete=false")
		}
		hasLarge := false
		for _, p := range sheet2.CurrentCandidate.UnretrievableArtifacts {
			if p == "zextra/z-large.dat" {
				hasLarge = true
				break
			}
		}
		if !hasLarge {
			t.Fatalf("P1-1 REPRODUCED [drop-stale45 V2]: missing zextra/z-large.dat in unretrievableArtifacts after withdraw, got %v",
				sheet2.CurrentCandidate.UnretrievableArtifacts)
		}
		if strings.Contains(sheet2.CurrentCandidate.EvidenceSummary, "可按精确提交通过 Git 获取") {
			t.Fatalf("P2 REPRODUCED [drop-stale45 summary]: withdrawn V2 evidenceSummary still claims Git fetchable: %q",
				sheet2.CurrentCandidate.EvidenceSummary)
		}

		// Return V2 for V3
		_ = callAs(ckSu, http.MethodPost, "/api/collab/topics/"+tid+"/follow-up", map[string]any{
			"requestId": "ret-drop-2", "candidateId": cidV2, "feedback": "共享分支已撤回，请重新补齐 zextra/z-large.dat",
		})

		// V3: modifies ONLY redelivery.txt, does NOT push!
		_ = os.WriteFile(filepath.Join(workDir, "zextra/redelivery.txt"), []byte("v3 note only\n"), 0o644)
		runGit(workDir, "add", ".")
		runGit(workDir, "commit", "-q", "-m", "v3 note unpushed")
		h3 := runGit(workDir, "rev-parse", "HEAD")

		wV3 := callAs(ckLin, http.MethodPost, "/api/collab/topics/"+tid+"/loop-events", map[string]any{
			"eventId": "ev-drop-v3", "kind": "outcome", "source": "loop", "status": "review",
			"round": 3, "tool": "codex", "repositoryId": boundRepo.ID, "repoOrigin": bareDir,
			"branch": "feat/drop-v3", "baselineCommit": h2[:8], "headCommit": h3,
			"ancestorCommits": []string{h3, h2, h1, baseCommit}, "commitChanged": &commitTrue, "commitOrRef": h3[:8],
			"summary": "V3 仅改说明未推送",
			"files": []map[string]any{
				{"path": "zextra/redelivery.txt", "change": "modified", "sizeBytes": 16, "url": "/api/collab/topics/" + tid + "/sources/sred3/raw"},
			},
			"checks":                []map[string]any{{"name": "verify", "status": "passed"}},
			"artifactProofChecked":  true,
			"headPublishedOnRemote": false,
		})
		var v3Out map[string]any
		_ = json.Unmarshal(wV3.Body.Bytes(), &v3Out)
		candV3 := v3Out["candidate"].(map[string]any)
		if candV3["artifactsComplete"] != false {
			t.Fatalf("P1-1 REPRODUCED [drop-stale45 V3]: V3 after withdrawn V2 must have artifactsComplete=false, got %+v", candV3)
		}
		wRev3 := callAs(ckSu, http.MethodPost, "/api/collab/topics/"+tid+"/reviews", map[string]any{
			"requestId": "rev-drop-v3", "candidateId": fmt.Sprint(candV3["id"]), "decision": "approved",
		})
		if wRev3.Code != http.StatusUnprocessableEntity {
			t.Fatalf("P1-1 REPRODUCED [drop-stale45 V3]: expected review 422, got %d %s", wRev3.Code, wRev3.Body.String())
		}
		wAcc3 := callAs(ckZhou, http.MethodPost, "/api/collab/topics/"+tid+"/accept", map[string]any{
			"requestId": "acc-drop-v3", "candidateId": fmt.Sprint(candV3["id"]), "stage": "business_accepted",
		})
		if wAcc3.Code != http.StatusUnprocessableEntity {
			t.Fatalf("P1-1 REPRODUCED [drop-stale45 V3]: expected signoff 422, got %d %s", wAcc3.Code, wAcc3.Body.String())
		}

		// Positive control: return V3, push H3, deliver V4 -> review & signoff 201/201!
		_ = callAs(ckSu, http.MethodPost, "/api/collab/topics/"+tid+"/follow-up", map[string]any{
			"requestId": "ret-drop-3", "candidateId": fmt.Sprint(candV3["id"]), "feedback": "请把提交推送到共享仓库",
		})
		runGit(workDir, "push", "-q", "-u", "origin", "feat/drop-v3")
		commitFalse := false
		wV4 := callAs(ckLin, http.MethodPost, "/api/collab/topics/"+tid+"/loop-events", map[string]any{
			"eventId": "ev-drop-v4", "kind": "outcome", "source": "loop", "status": "review",
			"round": 4, "tool": "codex", "repositoryId": boundRepo.ID, "repoOrigin": bareDir,
			"branch": "feat/drop-v3", "baselineCommit": h3[:8], "headCommit": h3,
			"ancestorCommits": []string{h3, h2, h1, baseCommit}, "commitChanged": &commitFalse, "commitOrRef": h3[:8],
			"summary": "V4 补推完成",
			"files":                 []map[string]any{},
			"checks":                []map[string]any{{"name": "verify", "status": "passed"}},
			"artifactProofChecked":  true,
			"headPublishedOnRemote": true,
			"publishedRef":          "refs/heads/feat/drop-v3",
		})
		var v4Out map[string]any
		_ = json.Unmarshal(wV4.Body.Bytes(), &v4Out)
		candV4 := v4Out["candidate"].(map[string]any)
		wRev4 := callAs(ckSu, http.MethodPost, "/api/collab/topics/"+tid+"/reviews", map[string]any{
			"requestId": "rev-drop-v4", "candidateId": fmt.Sprint(candV4["id"]), "decision": "approved",
		})
		if wRev4.Code != http.StatusCreated {
			t.Fatalf("P1-1 control [thenpush]: expected review 201, got %d %s", wRev4.Code, wRev4.Body.String())
		}
		wAcc4 := callAs(ckZhou, http.MethodPost, "/api/collab/topics/"+tid+"/accept", map[string]any{
			"requestId": "acc-drop-v4", "candidateId": fmt.Sprint(candV4["id"]), "stage": "business_accepted",
		})
		if wAcc4.Code != http.StatusCreated {
			t.Fatalf("P1-1 control [thenpush]: expected signoff 201, got %d %s", wAcc4.Code, wAcc4.Body.String())
		}
	})
}

func TestWExam31e2a709RetestGaps(t *testing.T) {
	t.Setenv("AGENTFLOW_AUTH_REQUIRED", "true")
	t.Setenv("AGENTFLOW_SECRET", "test-secret-31e2a709-gaps")
	replySeq := 0
	fakeFeishu := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(r.URL.Path, "tenant_access_token") {
			_, _ = w.Write([]byte(`{"code":0,"tenant_access_token":"t-31e","expire":7200}`))
			return
		}
		replySeq++
		_, _ = fmt.Fprintf(w, `{"code":0,"data":{"message_id":"om_reply_31e_%d"}}`, replySeq)
	}))
	defer fakeFeishu.Close()

	tmp := t.TempDir()
	store, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	notifSvc := notification.New(store)
	notifSvc.PublicURL = "https://buddy.example.com"
	notifSvc.FeishuApp.APIBase = fakeFeishu.URL
	srv := NewWithNotifications(store, engine.New(store, runtime.NewManager(filepath.Join(tmp, "ws"))), tracker.NewService(), "", "", notifSvc)

	regIdx := 0
	register := func(loginName, cn string) (domain.User, *http.Cookie) {
		t.Helper()
		regIdx++
		body, _ := json.Marshal(map[string]any{"login": loginName, "password": "Password123!", "name": cn})
		req := httptest.NewRequest(http.MethodPost, "http://example.com/api/auth/register", bytes.NewReader(body))
		req.RemoteAddr = fmt.Sprintf("10.37.0.%d:12345", regIdx)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", "http://example.com")
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, req)
		if w.Code != http.StatusOK && w.Code != http.StatusCreated {
			t.Fatalf("register %s failed: %d %s", loginName, w.Code, w.Body.String())
		}
		var out struct {
			User domain.User `json:"user"`
		}
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		if cn != "" && out.User.ID > 0 {
			out.User.ChineseName = cn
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
	_, _ = register("admin31e", "管理员")
	zhouyue, ckZhou := register("zhouyue_31e", "周悦")
	linxi, ckLin := register("linxi_31e", "林溪")
	suning, ckSu := register("suning_31e", "苏宁")

	members := []domain.ProjectMember{
		{UserID: zhouyue.ID, Role: "owner"},
		{UserID: linxi.ID, Role: "member"},
		{UserID: suning.ID, Role: "member"},
	}
	wexamProj := domain.Project{ID: "proj-wexam-31e", Key: "WEXAM", Name: "WExam", OwnerID: zhouyue.ID, Members: members}
	otherProj := domain.Project{ID: "proj-other-31e", Key: "OTHER", Name: "OTHER", OwnerID: zhouyue.ID, Members: members}
	for _, p := range []domain.Project{otherProj, wexamProj} {
		if err := store.PutProject(p); err != nil {
			t.Fatal(err)
		}
	}

	callAs := func(ck *http.Cookie, method, path string, body any) *httptest.ResponseRecorder {
		var buf bytes.Buffer
		if body != nil {
			_ = json.NewEncoder(&buf).Encode(body)
		}
		req := httptest.NewRequest(method, "http://example.com"+path, &buf)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", "http://example.com")
		if ck != nil {
			req.AddCookie(ck)
		}
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, req)
		return w
	}

	botRec := domain.NotificationBot{
		ID: "bot-31e", ProjectID: otherProj.ID, OwnerID: zhouyue.ID,
		Provider: domain.BotProviderFeishuApp, Name: "Webuddy 31e Bot",
		BotID: "cli_31e", VerificationToken: "tok_31e",
		Enabled: true, InteractionEnabled: true, SecretConfigured: true,
	}
	if err := store.SaveNotificationBot(botRec, "sec_31e"); err != nil {
		t.Fatal(err)
	}
	for _, b := range []struct {
		id  string
		uid int64
	}{{"ou_zhouyue", zhouyue.ID}, {"ou_linxi", linxi.ID}, {"ou_suning", suning.ID}} {
		if err := store.DB.Create(&domain.BotUserBinding{
			ID: repo.BotMessageID(botRec.BotID, b.id), BotID: botRec.BotID, SenderID: b.id, UserID: b.uid,
		}).Error; err != nil {
			t.Fatal(err)
		}
	}

	postFeishu := func(senderOpenID, eventID, msgID, parentID, rootID, text string, mentions []map[string]any) *httptest.ResponseRecorder {
		contentBytes, _ := json.Marshal(map[string]string{"text": text})
		msg := map[string]any{
			"message_id":   msgID,
			"chat_id":      "oc_31e",
			"chat_type":    "group",
			"message_type": "text",
			"content":      string(contentBytes),
			"mentions":     mentions,
		}
		if parentID != "" {
			msg["parent_id"] = parentID
		}
		if rootID != "" {
			msg["root_id"] = rootID
		}
		payload := map[string]any{
			"schema": "2.0",
			"header": map[string]any{"event_id": eventID, "event_type": "im.message.receive_v1", "app_id": "cli_31e", "token": "tok_31e"},
			"event": map[string]any{
				"sender":  map[string]any{"sender_id": map[string]any{"open_id": senderOpenID}},
				"message": msg,
			},
		}
		b, _ := json.Marshal(payload)
		req := httptest.NewRequest(http.MethodPost, "http://example.com/api/integrations/feishu/events", bytes.NewReader(b))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, req)
		return w
	}

	botMent := []map[string]any{{"key": "@_user_1", "id": map[string]any{"open_id": "ou_bot_31e"}, "name": "Webuddy"}}
	allMents := []map[string]any{
		{"key": "@_user_1", "id": map[string]any{"open_id": "ou_bot_31e"}, "name": "Webuddy"},
		{"key": "@_user_2", "id": map[string]any{"open_id": "ou_linxi"}, "name": "林溪"},
		{"key": "@_user_3", "id": map[string]any{"open_id": "ou_suning"}, "name": "苏宁"},
	}

	// ---- P0-1 & P1-2: Multi-line card copy, URL variants, conflicting refs, colon+newline reply ----
	t.Run("P0_1_P1_2_MultilineCardConflictURLAndColonReply", func(t *testing.T) {
		mkPair := func(tag string) (tidW, shortW, keyW, msgW, tidO, shortO, keyO, msgO string) {
			wCreateW := postFeishu("ou_zhouyue", "ev-w-"+tag, "om_w_"+tag, "", "", "@_user_1 #WEXAM 学生错题重新练习，答对奖励多少星？", botMent)
			var cw struct {
				TopicID string `json:"topicId"`
			}
			_ = json.Unmarshal(wCreateW.Body.Bytes(), &cw)
			tidW = cw.TopicID
			shortW = feishuShortID(tidW)
			msgW = "om_w_" + tag
			if tw, ok, _ := store.GetCollabTopic(tidW); ok && tw.LinkedIssueID != "" {
				if iss, ok2 := store.Issue(tw.LinkedIssueID); ok2 && iss.Number > 0 {
					keyW = fmt.Sprintf("WEXAM-%d", iss.Number)
				}
			}
			wCreateO := postFeishu("ou_zhouyue", "ev-o-"+tag, "om_o_"+tag, "", "", "@_user_1 #OTHER 年度经营报表采用什么金额单位？", botMent)
			var co struct {
				TopicID string `json:"topicId"`
			}
			_ = json.Unmarshal(wCreateO.Body.Bytes(), &co)
			tidO = co.TopicID
			shortO = feishuShortID(tidO)
			msgO = "om_o_" + tag
			if to, ok, _ := store.GetCollabTopic(tidO); ok && to.LinkedIssueID != "" {
				if iss, ok2 := store.Issue(to.LinkedIssueID); ok2 && iss.Number > 0 {
					keyO = fmt.Sprintf("OTHER-%d", iss.Number)
				}
			}
			_ = callAs(ckLin, http.MethodPost, "/api/collab/topics/"+tidW+"/loop-events", map[string]any{
				"eventId": "q-w-" + tag, "kind": "question", "status": "waiting_human", "questionId": "qw_" + tag, "question": "学生答对题目后奖励多少星？", "round": 1,
			})
			_ = callAs(ckLin, http.MethodPost, "/api/collab/topics/"+tidO+"/loop-events", map[string]any{
				"eventId": "q-o-" + tag, "kind": "question", "status": "waiting_human", "questionId": "qo_" + tag, "question": "年度经营报表使用什么金额单位？", "round": 1,
			})
			return
		}
		replyState := func(tid string) (status, answer string, replyCmds int) {
			entries, _ := store.ListCollabEntries(tid)
			qs := extractBlockingQuestions(entries)
			if len(qs) > 0 {
				status = qs[len(qs)-1].Status
				answer = qs[len(qs)-1].Reply
			}
			cmds, _ := store.ListPendingCollabCommandsForTopics([]string{tid})
			for _, c := range cmds {
				if c.Kind == "reply" {
					replyCmds++
				}
			}
			return
		}
		closeBoth := func(tidW, tidO string) {
			for _, tid := range []string{tidW, tidO} {
				if top, ok, _ := store.GetCollabTopic(tid); ok {
					top.Status = "resolved"
					_ = store.DB.Save(&top).Error
				}
			}
		}

		// 1. x-pair / x-twolines: copied Project + Task lines -> MUST hit WExam with clean answer!
		tidW, shortW, keyW, msgW, tidO, shortO, keyO, msgO := mkPair("pair")
		_ = keyW
		_ = keyO
		_ = msgW
		_ = msgO
		wPair := postFeishu("ou_zhouyue", "ev-xpair", "om_xpair", "", "",
			fmt.Sprintf("@_user_1 回复 项目：WExam\n任务：学生错题重新练习，答对奖励多少星？（短号 %s）\n每题奖励两颗星", shortW), botMent)
		stW, ansW, cmdW := replyState(tidW)
		stO, ansO, cmdO := replyState(tidO)
		if stW != "replied" || ansW != "每题奖励两颗星" || cmdW != 1 || stO != "open" || cmdO != 0 {
			t.Fatalf("P0-1 REPRODUCED [x-pair]: resp=%s WExam=(%s,%q,cmd=%d) OTHER=(%s,%q,cmd=%d)", wPair.Body.String(), stW, ansW, cmdW, stO, ansO, cmdO)
		}
		closeBoth(tidW, tidO)

		// 2. x-full & x-fullquoted: copied full 5-line bot card -> MUST hit WExam with clean answer!
		for _, tc := range []struct {
			name   string
			quoted bool
		}{{"x-full", false}, {"x-fullquoted", true}} {
			tidW, shortW, _, msgW, tidO, _, _, _ := mkPair(tc.name)
			parent := ""
			if tc.quoted {
				parent = msgW
			}
			fullText := fmt.Sprintf("@_user_1 回复 项目：WExam\n任务：学生错题重新练习，答对奖励多少星？（短号 %s）\n分工：待同事接手 · 签收 周悦\n状态：已建单并推送至项目成员待办、工作台与无限画布\n快捷协同：回复 派发 林溪的电脑 claude %s 可直接交由当前在线设备执行，或回复 进度 查看全局进展\n每题奖励两颗星", shortW, shortW)
			wRes := postFeishu("ou_zhouyue", "ev-"+tc.name, "om_"+tc.name, parent, parent, fullText, botMent)
			stW, ansW, cmdW := replyState(tidW)
			stO, _, cmdO := replyState(tidO)
			if stW != "replied" || ansW != "每题奖励两颗星" || cmdW != 1 || stO != "open" || cmdO != 0 {
				t.Fatalf("P0-1 REPRODUCED [%s]: resp=%s WExam=(%s,%q,cmd=%d) OTHER=(%s,cmd=%d)", tc.name, wRes.Body.String(), stW, ansW, cmdW, stO, cmdO)
			}
			closeBoth(tidW, tidO)
		}

		// 3. x-separate: newline between title and （短号 ...）
		tidW, shortW, _, _, tidO, _, _, _ = mkPair("sep")
		wSep := postFeishu("ou_zhouyue", "ev-xsep", "om_xsep", "", "",
			fmt.Sprintf("@_user_1 回复 任务：学生错题重新练习，答对奖励多少星？\n（短号 %s） 每题奖励两颗星", shortW), botMent)
		stW, ansW, cmdW = replyState(tidW)
		stO, _, cmdO = replyState(tidO)
		if stW != "replied" || ansW != "每题奖励两颗星" || cmdW != 1 || stO != "open" || cmdO != 0 {
			t.Fatalf("P0-1 REPRODUCED [x-separate]: resp=%s WExam=(%s,%q,cmd=%d) OTHER=(%s,cmd=%d)", wSep.Body.String(), stW, ansW, cmdW, stO, cmdO)
		}
		closeBoth(tidW, tidO)

		// 4. x-twolines-w (consistent #WEXAM + card -> clean answer) vs x-twolines-other (#OTHER vs WExam card -> BLOCKED!)
		tidW, shortW, _, _, tidO, _, _, _ = mkPair("twow")
		wTwoW := postFeishu("ou_zhouyue", "ev-xtwow", "om_xtwow", "", "",
			fmt.Sprintf("@_user_1 #WEXAM 回复 项目：WExam\n任务：学生错题重新练习，答对奖励多少星？（短号 %s）\n每题奖励两颗星", shortW), botMent)
		stW, ansW, cmdW = replyState(tidW)
		stO, _, cmdO = replyState(tidO)
		if stW != "replied" || ansW != "每题奖励两颗星" || cmdW != 1 || stO != "open" || cmdO != 0 {
			t.Fatalf("P0-1 REPRODUCED [x-twolines-w]: resp=%s WExam=(%s,%q,cmd=%d) OTHER=(%s,cmd=%d)", wTwoW.Body.String(), stW, ansW, cmdW, stO, cmdO)
		}
		closeBoth(tidW, tidO)

		tidW, shortW, _, _, tidO, _, _, _ = mkPair("twoo")
		wTwoO := postFeishu("ou_zhouyue", "ev-xtwoo", "om_xtwoo", "", "",
			fmt.Sprintf("@_user_1 #OTHER 回复 项目：WExam\n任务：学生错题重新练习，答对奖励多少星？（短号 %s）\n每题奖励两颗星", shortW), botMent)
		stW, _, cmdW = replyState(tidW)
		stO, _, cmdO = replyState(tidO)
		if !strings.Contains(wTwoO.Body.String(), "reply_error") || stW != "open" || cmdW != 0 || stO != "open" || cmdO != 0 {
			t.Fatalf("P0-1 REPRODUCED [x-twolines-other]: conflict must return reply_error with 0 writes, got resp=%s WExam=(%s,%d) OTHER=(%s,%d)", wTwoO.Body.String(), stW, cmdW, stO, cmdO)
		}
		closeBoth(tidW, tidO)

		// 5. Conflicting multi-refs: x-twokeys, x-mismatched-link, x-url-double -> ALL MUST return reply_error with 0 writes!
		tidW, shortW, keyW, _, tidO, shortO, keyO, _ = mkPair("conflicts")
		conflictInputs := []struct {
			name string
			text string
		}{
			{"x-twokeys", fmt.Sprintf("@_user_1 回复 %s（短号 %s） 每题奖励两颗星", keyW, shortO)},
			{"x-mismatched-link", fmt.Sprintf("@_user_1 回复 [%s](http://127.0.0.1:46025/#collab:%s) 每题奖励两颗星", keyO, tidW)},
			{"x-url-double", fmt.Sprintf("@_user_1 回复 http://127.0.0.1:35417/#collab:%s （短号 %s） 每题奖励两颗星", tidW, shortO)},
		}
		for _, tc := range conflictInputs {
			wC := postFeishu("ou_zhouyue", "ev-"+tc.name, "om_"+tc.name, "", "", tc.text, botMent)
			stW, _, cmdW = replyState(tidW)
			stO, _, cmdO = replyState(tidO)
			if !strings.Contains(wC.Body.String(), "reply_error") || stW != "open" || cmdW != 0 || stO != "open" || cmdO != 0 {
				t.Fatalf("P0-1 REPRODUCED [%s]: conflicting refs must reject with 0 writes, got resp=%s WExam=(%s,%d) OTHER=(%s,%d)", tc.name, wC.Body.String(), stW, cmdW, stO, cmdO)
			}
		}
		// Consistent x-twokeys-ok -> succeeds cleanly!
		wOkTwo := postFeishu("ou_zhouyue", "ev-twokeys-ok", "om_twokeys_ok", "", "",
			fmt.Sprintf("@_user_1 回复 %s（短号 %s） 每题奖励两颗星", keyW, shortW), botMent)
		stW, ansW, cmdW = replyState(tidW)
		if !strings.Contains(wOkTwo.Body.String(), "replied_question") || stW != "replied" || ansW != "每题奖励两颗星" || cmdW != 1 {
			t.Fatalf("control [x-twokeys-ok] failed: resp=%s WExam=(%s,%q,%d)", wOkTwo.Body.String(), stW, ansW, cmdW)
		}
		closeBoth(tidW, tidO)

		// 6. URL variants: x-bracketurl, x-url-colon, x-url-add, x-refer -> ALL hit WExam with clean answer!
		for _, tc := range []struct {
			name string
			mk   func(tidW string) string
		}{
			{"x-bracketurl", func(id string) string { return fmt.Sprintf("@_user_1 回复 <http://127.0.0.1:39521/#collab:%s> 每题奖励两颗星", id) }},
			{"x-url-colon", func(id string) string { return fmt.Sprintf("@_user_1 回复 链接：http://127.0.0.1:45579/#collab:%s 每题奖励两颗星", id) }},
			{"x-url-add", func(id string) string { return fmt.Sprintf("@_user_1 回复 http://127.0.0.1:46109/#collab:%s?focus=result 每题奖励两颗星", id) }},
			{"x-refer", func(id string) string { return fmt.Sprintf("@_user_1 回复 见 http://127.0.0.1:42505/#collab:%s，每题奖励两颗星", id) }},
		} {
			tidW, _, _, _, tidO, _, _, _ = mkPair(tc.name)
			wU := postFeishu("ou_zhouyue", "ev-"+tc.name, "om_"+tc.name, "", "", tc.mk(tidW), botMent)
			stW, ansW, cmdW = replyState(tidW)
			stO, _, cmdO = replyState(tidO)
			if stW != "replied" || ansW != "每题奖励两颗星" || cmdW != 1 || stO != "open" || cmdO != 0 {
				t.Fatalf("P0-1/P2 REPRODUCED [%s]: resp=%s WExam=(%s,%q,cmd=%d) OTHER=(%s,cmd=%d)", tc.name, wU.Body.String(), stW, ansW, cmdW, stO, cmdO)
			}
			closeBoth(tidW, tidO)
		}

		// 7. P1-2: Colon + newline replies (x-multibare & x-multiline) MUST NOT create new topic or stall in confirm!
		tidW, shortW, _, _, tidO, _, _, _ = mkPair("multibare")
		beforeAll, _ := store.ListCollabTopics("")
		wMB := postFeishu("ou_zhouyue", "ev-multibare", "om_multibare", "", "",
			fmt.Sprintf("@_user_1 回复：任务：学生错题重新练习，答对奖励多少星？（短号 %s）\n每题奖励两颗星", shortW), botMent)
		afterAll, _ := store.ListCollabTopics("")
		stW, ansW, cmdW = replyState(tidW)
		stO, _, cmdO = replyState(tidO)
		if len(afterAll) != len(beforeAll) || stW != "replied" || ansW != "每题奖励两颗星" || cmdW != 1 || stO != "open" {
			t.Fatalf("P1-2 REPRODUCED [x-multibare]: topics %d->%d resp=%s WExam=(%s,%q,%d) OTHER=(%s,%d)", len(beforeAll), len(afterAll), wMB.Body.String(), stW, ansW, cmdW, stO, cmdO)
		}
		closeBoth(tidW, tidO)

		tidW, _, _, msgW, tidO, _, _, _ = mkPair("multiline")
		wML := postFeishu("ou_zhouyue", "ev-multiline", "om_multiline", msgW, msgW,
			"@_user_1 回复：每题奖励两颗星\n错题重练不重复发星。", botMent)
		stW, ansW, cmdW = replyState(tidW)
		stO, _, cmdO = replyState(tidO)
		if !strings.Contains(wML.Body.String(), "replied_question") || stW != "replied" || ansW != "每题奖励两颗星\n错题重练不重复发星。" || cmdW != 1 || stO != "open" {
			t.Fatalf("P1-2 REPRODUCED [x-multiline]: resp=%s WExam=(%s,%q,%d) OTHER=(%s,%d)", wML.Body.String(), stW, ansW, cmdW, stO, cmdO)
		}
		closeBoth(tidW, tidO)

		// Control: normal feature demand starting with "回复列表..." still creates a topic in WExam
		wReg := postFeishu("ou_zhouyue", "ev-new-regular", "om_new_regular", "", "", "@_user_1 #WEXAM 回复列表按时间倒序显示", botMent)
		if !strings.Contains(wReg.Body.String(), "created_topic") {
			t.Fatalf("control [x-new-regular] must create topic, got %s", wReg.Body.String())
		}
	})

	// ---- P0-2 & P1-3: Unified role modifiers/honorifics/disjunctions AND business prose safety ----
	t.Run("P0_2_P1_3_UnifiedRoleModifiersHonorificsAndBusinessProse", func(t *testing.T) {
		// 1. All explicit reviewer assignments MUST bind Suning!
		bindCases := []struct {
			id   string
			text string
		}{
			{"quality-colon", "@_user_1 #WEXAM 学习关卡支持断点续学。\n林溪执行，质量复核人：苏宁，我签收。"},
			{"quality-plain", "@_user_1 #WEXAM 学习关卡支持断点续学。\n林溪执行，质量复核人苏宁，我签收。"},
			{"testlead-plain", "@_user_1 #WEXAM 学习关卡支持断点续学。\n林溪执行，测试负责人苏宁，我签收。"},
			{"testlead-colon", "@_user_1 #WEXAM 学习关卡支持断点续学。\n林溪执行，测试负责人：苏宁，我签收。"},
			{"codereview-colon", "@_user_1 #WEXAM 学习关卡支持断点续学。\n林溪执行，代码评审：苏宁，我签收。"},
			{"qa-compact", "@_user_1 #WEXAM 学习关卡支持断点续学。\n林溪执行，QA苏宁，我签收。"},
			{"paren-qa", "@_user_1 #WEXAM 学习关卡支持断点续学。\n林溪执行，复核人苏宁（QA），我签收。"},
			{"just-decide", "@_user_1 #WEXAM 学习关卡支持断点续学。\n林溪执行，复核人就定苏宁，我签收。"},
			{"pick-suning", "@_user_1 #WEXAM 学习关卡支持断点续学。\n林溪执行，复核人选苏宁，我签收。"},
			{"trouble-suning", "@_user_1 #WEXAM 学习关卡支持断点续学。\n林溪执行，复核麻烦苏宁，我签收。"},
			{"before-accept-test", "@_user_1 #WEXAM 学习关卡支持断点续学。\n林溪执行，苏宁负责验收前的测试，我签收。"},
		}
		for _, tc := range bindCases {
			w := postFeishu("ou_zhouyue", "ev-role-"+tc.id, "om_role_"+tc.id, "", "", tc.text, allMents)
			var out struct {
				Action  string `json:"action"`
				TopicID string `json:"topicId"`
			}
			_ = json.Unmarshal(w.Body.Bytes(), &out)
			if out.Action != "created_topic" || out.TopicID == "" {
				t.Fatalf("P0-2 REPRODUCED [%s]: expected created_topic, got %s", tc.id, w.Body.String())
			}
			top, ok, _ := store.GetCollabTopic(out.TopicID)
			if !ok || top.ReviewerUserID != suning.ID || top.AssigneeUserID != linxi.ID || top.SignerUserID != zhouyue.ID {
				t.Fatalf("P0-2 REPRODUCED [%s]: expected linxi/suning/zhouyue, got assignee=%d reviewer=%d signer=%d", tc.id, top.AssigneeUserID, top.ReviewerUserID, top.SignerUserID)
			}
		}

		// 2. Ambiguous multi-person ("或") and honorifics ("苏宁老师", "苏宁同学") MUST NEVER silently create a reviewer-less topic!
		mustNotSkipCases := []struct {
			id   string
			text string
			// If mustReject is true, MUST return invalid_role; otherwise either invalid_role OR reviewer==suning is acceptable (never empty reviewer!).
			mustReject bool
		}{
			{"either-or", "@_user_1 #WEXAM 学习关卡支持断点续学。\n林溪执行，复核人苏宁或周悦，我签收。", true},
			{"unknown-wang", "@_user_1 #WEXAM 学习关卡支持断点续学。\n林溪执行，复核人王小明，我签收。", true},
			{"teacher-plain", "@_user_1 #WEXAM 学习关卡支持断点续学。\n林溪执行，复核人苏宁老师，我签收。", false},
			{"teacher-is", "@_user_1 #WEXAM 学习关卡支持断点续学。\n林溪执行，复核人是苏宁老师，我签收。", false},
			{"classmate", "@_user_1 #WEXAM 学习关卡支持断点续学。\n林溪执行，复核人苏宁同学，我签收。", false},
		}
		for _, tc := range mustNotSkipCases {
			w := postFeishu("ou_zhouyue", "ev-noskip-"+tc.id, "om_noskip_"+tc.id, "", "", tc.text, allMents)
			var out struct {
				Action  string `json:"action"`
				TopicID string `json:"topicId"`
			}
			_ = json.Unmarshal(w.Body.Bytes(), &out)
			if tc.mustReject {
				if out.Action != "invalid_role" || out.TopicID != "" {
					t.Fatalf("P0-2 REPRODUCED [%s]: expected invalid_role with 0 created topics, got %s", tc.id, w.Body.String())
				}
			} else {
				if out.Action == "created_topic" {
					top, ok, _ := store.GetCollabTopic(out.TopicID)
					if !ok || top.ReviewerUserID != suning.ID {
						t.Fatalf("P0-2 REPRODUCED [%s]: silently dropped reviewer (reviewer=%d) on %q!", tc.id, top.ReviewerUserID, tc.text)
					}
				} else if out.Action != "invalid_role" {
					t.Fatalf("P0-2 [%s]: unexpected action %s", tc.id, w.Body.String())
				}
			}
		}

		// 3. P1-3: Ordinary business / form / UI prose MUST create topic cleanly with NO reviewer and NEVER trigger invalid_role!
		proseCases := []string{
			"@_user_1 #WEXAM 调整错题申诉表单，复核人必填。",
			"@_user_1 #WEXAM 调整错题申诉表单，复核人姓名必填。",
			"@_user_1 #WEXAM 调整错题申诉表单，审核人可选。",
			"@_user_1 #WEXAM 学习页增加权限，复核人可退回。",
			"@_user_1 #WEXAM 学习页调整审批表单，复核人为空时隐藏。",
			"@_user_1 #WEXAM 学习页调整审批表单，复核人只读。",
			"@_user_1 #WEXAM 学习页展示测评统计，测试人数为三人。",
			"@_user_1 #WEXAM 学习页展示测评统计，测试人次统计。",
			"@_user_1 #WEXAM 调整错题申诉表单，复核人字段必填。",
			"@_user_1 #WEXAM 学习页调整审批表单，复核人可选。",
			"@_user_1 #WEXAM 复核人能撤销。",
			"@_user_1 #WEXAM 审核人改为选填。",
			"@_user_1 #WEXAM 审核人签字。",
			"@_user_1 #WEXAM 审核人签名。",
			"@_user_1 #WEXAM 复核人头像。",
			"@_user_1 #WEXAM 审核人手机号。",
			"@_user_1 #WEXAM QA反馈页加一个入口。",
		}
		for i, text := range proseCases {
			w := postFeishu("ou_zhouyue", fmt.Sprintf("ev-prose-%d", i), fmt.Sprintf("om_prose_%d", i), "", "", text, botMent)
			var out struct {
				Action  string `json:"action"`
				TopicID string `json:"topicId"`
			}
			_ = json.Unmarshal(w.Body.Bytes(), &out)
			if out.Action != "created_topic" || out.TopicID == "" {
				t.Fatalf("P1-3 REPRODUCED [prose %d]: business demand %q misclassified as %s", i, text, w.Body.String())
			}
			top, ok, _ := store.GetCollabTopic(out.TopicID)
			if !ok || top.ReviewerUserID != 0 {
				t.Fatalf("P1-3 [prose %d]: expected empty reviewer for %q, got %d", i, text, top.ReviewerUserID)
			}
		}
	})

	// ---- P1-1: Cross-round remote artifact dependencies when V2's branch is withdrawn AFTER V3 arrives (late & between) ----
	t.Run("P1_1_CrossRoundLateAndBetweenWithdraw", func(t *testing.T) {
		runGit := func(dir string, args ...string) string {
			cmd := exec.Command("git", args...)
			cmd.Dir = dir
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("git %v in %s failed: %v (%s)", args, dir, err, string(out))
			}
			return strings.TrimSpace(string(out))
		}
		setupFlow := func(tag string) (tid, bareDir, workDir, boundRepoID, h2, h3, cidV3 string) {
			bareDir = filepath.Join(tmp, "bare-"+tag+".git")
			workDir = filepath.Join(tmp, "work-"+tag)
			_ = os.MkdirAll(bareDir, 0o755)
			runGit(bareDir, "init", "--bare", "-q")
			_ = os.MkdirAll(workDir, 0o755)
			runGit(workDir, "init", "-q")
			runGit(workDir, "config", "user.email", "linxi@test.local")
			runGit(workDir, "config", "user.name", "Linxi")
			_ = os.WriteFile(filepath.Join(workDir, "README.md"), []byte("seed\n"), 0o644)
			runGit(workDir, "add", ".")
			runGit(workDir, "commit", "-q", "-m", "seed")
			runGit(workDir, "branch", "-M", "main")
			runGit(workDir, "remote", "add", "origin", bareDir)
			runGit(workDir, "push", "-q", "-u", "origin", "main")
			baseCommit := runGit(workDir, "rev-parse", "HEAD")

			boundRepo := domain.Repository{ID: "repo-" + tag, ProjectID: wexamProj.ID, Name: "intel-" + tag, CloneURL: bareDir, DefaultBranch: "main"}
			if err := store.PutRepository(boundRepo); err != nil {
				t.Fatal(err)
			}
			boundRepoID = boundRepo.ID
			wWR := callAs(ckZhou, http.MethodPost, "/api/collab/work-requests", map[string]any{
				"requestId": "wr-" + tag, "projectId": wexamProj.ID, "repositoryId": boundRepo.ID, "baseBranch": "feat/v2-" + tag,
				"title": "跨轮大文件 " + tag, "description": "验证 V3 到达后再撤回 V2 分支",
				"assigneeUserId": linxi.ID, "reviewerUserId": suning.ID, "signerUserId": zhouyue.ID,
			})
			var wr struct {
				TopicID string `json:"topicId"`
			}
			_ = json.Unmarshal(wWR.Body.Bytes(), &wr)
			tid = wr.TopicID
			commitTrue := true

			// V1: 45 files local commit (40 uploaded, 5 omitted including zextra/z-large.dat), unpushed
			runGit(workDir, "checkout", "-q", "-b", "feat/v2-"+tag)
			_ = os.MkdirAll(filepath.Join(workDir, "zextra"), 0o755)
			v1Files := make([]map[string]any, 0, 45)
			for i := 1; i <= 44; i++ {
				p := fmt.Sprintf("zextra/f-%02d.txt", i)
				_ = os.WriteFile(filepath.Join(workDir, p), []byte("ok\n"), 0o644)
				item := map[string]any{"path": p, "change": "added", "sizeBytes": 3}
				if i <= 40 {
					item["url"] = fmt.Sprintf("/api/collab/topics/%s/sources/s_%s_%02d/raw", tid, tag, i)
				}
				v1Files = append(v1Files, item)
			}
			_ = os.WriteFile(filepath.Join(workDir, "zextra/z-large.dat"), bytes.Repeat([]byte("L"), 1024), 0o644)
			v1Files = append(v1Files, map[string]any{"path": "zextra/z-large.dat", "change": "added", "sizeBytes": 1024})
			runGit(workDir, "add", ".")
			runGit(workDir, "commit", "-q", "-m", "v1 45 files")
			h1 := runGit(workDir, "rev-parse", "HEAD")
			wV1 := callAs(ckLin, http.MethodPost, "/api/collab/topics/"+tid+"/loop-events", map[string]any{
				"eventId": "ev-v1-" + tag, "kind": "outcome", "source": "loop", "status": "review",
				"round": 1, "tool": "codex", "repositoryId": boundRepo.ID, "repoOrigin": bareDir,
				"branch": "feat/v2-" + tag, "baselineCommit": baseCommit[:8], "headCommit": h1,
				"ancestorCommits": []string{h1, baseCommit}, "commitChanged": &commitTrue, "commitOrRef": h1[:8],
				"summary": "V1 45 文件", "files": v1Files,
				"checks": []map[string]any{{"name": "verify", "status": "passed"}},
				"artifactProofChecked": true, "omittedFilesCommittedInHead": true, "omittedFilesPublishedOnRemote": false,
				"unretrievableArtifacts": []string{"zextra/f-41.txt", "zextra/f-42.txt", "zextra/f-43.txt", "zextra/f-44.txt", "zextra/z-large.dat"},
			})
			var v1Out map[string]any
			_ = json.Unmarshal(wV1.Body.Bytes(), &v1Out)
			cidV1 := fmt.Sprint(v1Out["candidate"].(map[string]any)["id"])
			_ = callAs(ckSu, http.MethodPost, "/api/collab/topics/"+tid+"/follow-up", map[string]any{
				"requestId": "ret-v1-" + tag, "candidateId": cidV1, "feedback": "请补齐并推送",
			})

			// V2: uploads 4 small files + pushes branch to bareDir (so zextra/z-large.dat is satisfied ONLY via V2's pushed branch!)
			_ = os.WriteFile(filepath.Join(workDir, "zextra/redelivery.txt"), []byte("v2\n"), 0o644)
			runGit(workDir, "add", ".")
			runGit(workDir, "commit", "-q", "-m", "v2 push")
			h2 = runGit(workDir, "rev-parse", "HEAD")
			runGit(workDir, "push", "-q", "-u", "origin", "feat/v2-"+tag)
			wV2 := callAs(ckLin, http.MethodPost, "/api/collab/topics/"+tid+"/loop-events", map[string]any{
				"eventId": "ev-v2-" + tag, "kind": "outcome", "source": "loop", "status": "review",
				"round": 2, "tool": "codex", "repositoryId": boundRepo.ID, "repoOrigin": bareDir,
				"branch": "feat/v2-" + tag, "baselineCommit": h1[:8], "headCommit": h2,
				"ancestorCommits": []string{h2, h1, baseCommit}, "commitChanged": &commitTrue, "commitOrRef": h2[:8],
				"summary": "V2 推送",
				"files": []map[string]any{
					{"path": "zextra/f-41.txt", "change": "modified", "sizeBytes": 4, "url": "/api/collab/topics/" + tid + "/sources/s41/raw"},
					{"path": "zextra/f-42.txt", "change": "modified", "sizeBytes": 4, "url": "/api/collab/topics/" + tid + "/sources/s42/raw"},
					{"path": "zextra/f-43.txt", "change": "modified", "sizeBytes": 4, "url": "/api/collab/topics/" + tid + "/sources/s43/raw"},
					{"path": "zextra/f-44.txt", "change": "modified", "sizeBytes": 4, "url": "/api/collab/topics/" + tid + "/sources/s44/raw"},
					{"path": "zextra/redelivery.txt", "change": "added", "sizeBytes": 3, "url": "/api/collab/topics/" + tid + "/sources/sred2/raw"},
				},
				"checks": []map[string]any{{"name": "verify", "status": "passed"}},
				"artifactProofChecked": true, "headPublishedOnRemote": true, "omittedFilesCommittedInHead": true, "omittedFilesPublishedOnRemote": true,
				"publishedRef": "refs/heads/feat/v2-" + tag,
			})
			var v2Out map[string]any
			_ = json.Unmarshal(wV2.Body.Bytes(), &v2Out)
			cidV2 := fmt.Sprint(v2Out["candidate"].(map[string]any)["id"])

			// Return V2 while V2 branch is STILL alive -> deliver V3 modifying ONLY redelivery.txt (unpushed)!
			_ = callAs(ckSu, http.MethodPost, "/api/collab/topics/"+tid+"/follow-up", map[string]any{
				"requestId": "ret-v2-" + tag, "candidateId": cidV2, "feedback": "请再补一句说明",
			})
			_ = os.WriteFile(filepath.Join(workDir, "zextra/redelivery.txt"), []byte("v3 note\n"), 0o644)
			runGit(workDir, "add", ".")
			runGit(workDir, "commit", "-q", "-m", "v3 note unpushed")
			h3 = runGit(workDir, "rev-parse", "HEAD")
			wV3 := callAs(ckLin, http.MethodPost, "/api/collab/topics/"+tid+"/loop-events", map[string]any{
				"eventId": "ev-v3-" + tag, "kind": "outcome", "source": "loop", "status": "review",
				"round": 3, "tool": "codex", "repositoryId": boundRepo.ID, "repoOrigin": bareDir,
				"branch": "feat/v2-" + tag, "baselineCommit": h2[:8], "headCommit": h3,
				"ancestorCommits": []string{h3, h2, h1, baseCommit}, "commitChanged": &commitTrue, "commitOrRef": h3[:8],
				"summary": "V3 补充说明",
				"files": []map[string]any{
					{"path": "zextra/redelivery.txt", "change": "modified", "sizeBytes": 8, "url": "/api/collab/topics/" + tid + "/sources/sred3/raw"},
				},
				"checks": []map[string]any{{"name": "verify", "status": "passed"}},
				"artifactProofChecked": true, "headPublishedOnRemote": false,
			})
			var v3Out map[string]any
			_ = json.Unmarshal(wV3.Body.Bytes(), &v3Out)
			cidV3 = fmt.Sprint(v3Out["candidate"].(map[string]any)["id"])
			return
		}

		// Case A (late): V3 delivered -> THEN withdraw V2 branch -> V3 review MUST be 422 AND accept MUST be 422!
		tidL, bareL, workL, repoL, _, h3L, cidV3L := setupFlow("late")
		runGit(bareL, "branch", "-D", "feat/v2-late")
		runGit(bareL, "prune", "--expire=now")
		wShL := callAs(ckSu, http.MethodGet, "/api/collab/topics/"+tidL+"/delivery-sheet", nil)
		var shL domain.UnifiedDeliverySheet
		_ = json.Unmarshal(wShL.Body.Bytes(), &shL)
		if shL.CurrentCandidate == nil || shL.CurrentCandidate.ArtifactsComplete {
			t.Fatalf("P1-1 REPRODUCED [late sheet]: expected V3 artifactsComplete=false after V2 branch withdrawn, got %+v", shL.CurrentCandidate)
		}
		wRevL := callAs(ckSu, http.MethodPost, "/api/collab/topics/"+tidL+"/reviews", map[string]any{
			"requestId": "rev-late", "candidateId": cidV3L, "decision": "approved",
		})
		if wRevL.Code != http.StatusUnprocessableEntity {
			t.Fatalf("P1-1 REPRODUCED [late review]: expected 422, got %d %s", wRevL.Code, wRevL.Body.String())
		}
		wAccL := callAs(ckZhou, http.MethodPost, "/api/collab/topics/"+tidL+"/accept", map[string]any{
			"requestId": "acc-late", "candidateId": cidV3L, "stage": "business_accepted",
		})
		if wAccL.Code != http.StatusUnprocessableEntity {
			t.Fatalf("P1-1 REPRODUCED [late accept]: expected 422, got %d %s", wAccL.Code, wAccL.Body.String())
		}
		// Recovery to V4: return V3, push H3, deliver V4 -> review 201 & accept 201!
		_ = callAs(ckSu, http.MethodPost, "/api/collab/topics/"+tidL+"/follow-up", map[string]any{
			"requestId": "ret-late-v3", "candidateId": cidV3L, "feedback": "请重推 V3 分支",
		})
		runGit(workL, "push", "-q", "-u", "origin", "feat/v2-late")
		commitFalse := false
		wV4L := callAs(ckLin, http.MethodPost, "/api/collab/topics/"+tidL+"/loop-events", map[string]any{
			"eventId": "ev-v4-late", "kind": "outcome", "source": "loop", "status": "review",
			"round": 4, "tool": "codex", "repositoryId": repoL, "repoOrigin": bareL,
			"branch": "feat/v2-late", "baselineCommit": h3L[:8], "headCommit": h3L,
			"ancestorCommits": []string{h3L}, "commitChanged": &commitFalse, "commitOrRef": h3L[:8],
			"summary": "V4 补推", "files": []map[string]any{},
			"checks": []map[string]any{{"name": "verify", "status": "passed"}},
			"artifactProofChecked": true, "headPublishedOnRemote": true, "publishedRef": "refs/heads/feat/v2-late",
		})
		var v4LOut map[string]any
		_ = json.Unmarshal(wV4L.Body.Bytes(), &v4LOut)
		cidV4L := fmt.Sprint(v4LOut["candidate"].(map[string]any)["id"])
		if w := callAs(ckSu, http.MethodPost, "/api/collab/topics/"+tidL+"/reviews", map[string]any{"requestId": "rev-v4-late", "candidateId": cidV4L, "decision": "approved"}); w.Code != http.StatusCreated {
			t.Fatalf("P1-1 [late V4 review]: expected 201, got %d %s", w.Code, w.Body.String())
		}
		if w := callAs(ckZhou, http.MethodPost, "/api/collab/topics/"+tidL+"/accept", map[string]any{"requestId": "acc-v4-late", "candidateId": cidV4L, "stage": "business_accepted"}); w.Code != http.StatusCreated {
			t.Fatalf("P1-1 [late V4 accept]: expected 201, got %d %s", w.Code, w.Body.String())
		}

		// Case B (between): V3 delivered -> Suning reviews V3 (201) -> THEN withdraw V2 branch -> Zhouyue accept MUST be 422!
		tidB, bareB, _, _, _, _, cidV3B := setupFlow("between")
		wRevB := callAs(ckSu, http.MethodPost, "/api/collab/topics/"+tidB+"/reviews", map[string]any{
			"requestId": "rev-between", "candidateId": cidV3B, "decision": "approved",
		})
		if wRevB.Code != http.StatusCreated {
			t.Fatalf("P1-1 [between review while alive]: expected 201, got %d %s", wRevB.Code, wRevB.Body.String())
		}
		runGit(bareB, "branch", "-D", "feat/v2-between")
		runGit(bareB, "prune", "--expire=now")
		wAccB := callAs(ckZhou, http.MethodPost, "/api/collab/topics/"+tidB+"/accept", map[string]any{
			"requestId": "acc-between", "candidateId": cidV3B, "stage": "business_accepted",
		})
		if wAccB.Code != http.StatusUnprocessableEntity {
			t.Fatalf("P1-1 REPRODUCED [between accept]: expected 422 after branch withdrawn post-review, got %d %s", wAccB.Code, wAccB.Body.String())
		}

		// Case C (keep): V3 delivered -> branch stays alive -> review 201 & accept 201!
		tidK, _, _, _, _, _, cidV3K := setupFlow("keep")
		if w := callAs(ckSu, http.MethodPost, "/api/collab/topics/"+tidK+"/reviews", map[string]any{"requestId": "rev-keep", "candidateId": cidV3K, "decision": "approved"}); w.Code != http.StatusCreated {
			t.Fatalf("P1-1 control [keep review]: expected 201, got %d %s", w.Code, w.Body.String())
		}
		if w := callAs(ckZhou, http.MethodPost, "/api/collab/topics/"+tidK+"/accept", map[string]any{"requestId": "acc-keep", "candidateId": cidV3K, "stage": "business_accepted"}); w.Code != http.StatusCreated {
			t.Fatalf("P1-1 control [keep accept]: expected 201, got %d %s", w.Code, w.Body.String())
		}
	})
}

func TestWExamE7eb69b6RetestGaps(t *testing.T) {
	t.Setenv("AGENTFLOW_AUTH_REQUIRED", "1")
	t.Setenv("AGENTFLOW_SESSION_SECRET", "wexam-e7eb69b6-secret-0123456789abcd")
	t.Setenv("WEBUDDY_SIGNUP_ENABLED", "1")
	t.Setenv("WEBUDDY_DATA_DIR", t.TempDir())

	feishuSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/auth/v3/tenant_access_token/internal":
			_, _ = w.Write([]byte(`{"code":0,"tenant_access_token":"tok-e7eb","expire":7200}`))
		case strings.HasPrefix(r.URL.Path, "/im/v1/messages/") && strings.HasSuffix(r.URL.Path, "/reply"),
			r.URL.Path == "/im/v1/messages":
			_, _ = w.Write([]byte(`{"code":0,"msg":"ok","data":{"message_id":"om_bot_e7eb"}}`))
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
	notifSvc.PublicURL = "http://127.0.0.1:41065"
	notifSvc.FeishuApp.APIBase = feishuSrv.URL
	srv := NewWithNotifications(store, engine.New(store, runtime.NewManager(filepath.Join(t.TempDir(), "ws"))), tracker.NewService(), "", "", notifSvc)

	regIdx := 0
	register := func(loginName, cnName string) (domain.User, *http.Cookie) {
		t.Helper()
		regIdx++
		raw, _ := json.Marshal(map[string]any{"login": loginName, "password": "pass12345678", "name": cnName})
		req := httptest.NewRequest(http.MethodPost, "http://example.com/api/auth/register", bytes.NewReader(raw))
		req.RemoteAddr = fmt.Sprintf("10.97.0.%d:12345", regIdx)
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

	_, _ = register("e7eb_admin", "管理员")
	zhouyue, ckZhou := register("zhouyue", "周悦")
	linxi, ckLin := register("linxi", "林溪")
	suning, ckSu := register("suning", "苏宁")

	members := []domain.ProjectMember{
		{UserID: zhouyue.ID, Role: "owner"},
		{UserID: linxi.ID, Role: "member"},
		{UserID: suning.ID, Role: "member"},
	}
	otherProj := domain.Project{ID: "proj-other", Key: "OTHER", Name: "其他业务", OwnerID: zhouyue.ID, Members: members}
	wexamProj := domain.Project{ID: "proj-wexam", Key: "WEXAM", Name: "WExam", OwnerID: zhouyue.ID, Members: members}
	for _, p := range []domain.Project{otherProj, wexamProj} {
		if err := store.PutProject(p); err != nil {
			t.Fatal(err)
		}
	}

	bot := domain.NotificationBot{
		ID: "bot-e7eb", ProjectID: otherProj.ID, OwnerID: zhouyue.ID,
		Provider: domain.BotProviderFeishuApp, Name: "Webuddy", BotID: "cli_e7eb_test",
		VerificationToken: "vtok_e7eb", Enabled: true, InteractionEnabled: true, SecretConfigured: true,
	}
	if err := store.SaveNotificationBot(bot, "secret-e7eb"); err != nil {
		t.Fatal(err)
	}
	for _, b := range []domain.BotUserBinding{
		{ID: "bind-z-e7eb", BotID: bot.BotID, SenderID: "ou_zhouyue", UserID: zhouyue.ID},
		{ID: "bind-l-e7eb", BotID: bot.BotID, SenderID: "ou_linxi", UserID: linxi.ID},
		{ID: "bind-s-e7eb", BotID: bot.BotID, SenderID: "ou_suning", UserID: suning.ID},
	} {
		if err := store.DB.Create(&b).Error; err != nil {
			t.Fatal(err)
		}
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

	postFeishu := func(evID, text, parentID string) map[string]any {
		contentJSON, _ := json.Marshal(map[string]string{"text": text})
		msg := map[string]any{
			"message_id": "om_" + evID, "chat_id": "oc_e7eb_p2p",
			"chat_type": "p2p", "message_type": "text", "content": string(contentJSON),
		}
		if parentID != "" {
			msg["parent_id"] = parentID
		}
		w := callAs(nil, http.MethodPost, "/api/integrations/feishu/events", map[string]any{
			"schema": "2.0",
			"header": map[string]any{"event_id": evID, "event_type": "im.message.receive_v1", "token": "vtok_e7eb", "app_id": bot.BotID},
			"event": map[string]any{
				"sender":  map[string]any{"sender_type": "user", "sender_id": map[string]any{"open_id": "ou_zhouyue"}},
				"message": msg,
			},
		})
		if w.Code != http.StatusOK {
			t.Fatalf("feishu %s status %d: %s", evID, w.Code, w.Body.String())
		}
		var out map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		return out
	}

	// ---- P0-1 & P0-3: Wrapped title, blockquote card, multi-ref conflicts, and business 备注：/时间： preservation ----
	t.Run("P0_1_And_P0_3_FeishuReplyRoutingConflictAndNotePreservation", func(t *testing.T) {
		mkBlockedPair := func(tag string) (wexamID, wexamShort, wexamKey, otherID, otherShort, otherKey, wexamMsgID string) {
			t.Helper()
			// Clean previous open questions so OTHER default fallback can easily fire if parser misses ref!
			for _, pid := range []string{wexamProj.ID, otherProj.ID} {
				if tops, err := store.ListCollabTopics(pid); err == nil {
					for _, tp := range tops {
						tp.Status = "resolved"
						_, _ = store.UpdateCollabTopic(tp)
					}
				}
			}
			createQ := func(pid, title, qText string) (string, string, string) {
				w := callAs(ckZhou, http.MethodPost, "/api/collab/work-requests", map[string]any{
					"projectId": pid, "title": title, "description": title,
					"assigneeUserId": linxi.ID, "reviewerUserId": suning.ID, "signerUserId": zhouyue.ID,
				})
				if w.Code != http.StatusCreated {
					t.Fatalf("create %s failed: %d %s", tag, w.Code, w.Body.String())
				}
				var res struct {
					Topic struct {
						ID            string `json:"id"`
						LinkedIssueID string `json:"linkedIssueId"`
					} `json:"topic"`
				}
				_ = json.Unmarshal(w.Body.Bytes(), &res)
				tid := res.Topic.ID
				short := feishuShortID(tid)
				key := ""
				if iss, ok := store.Issue(res.Topic.LinkedIssueID); ok {
					if pr, ok2 := store.Project(pid); ok2 {
						key = fmt.Sprintf("%s-%d", pr.Key, iss.Number)
					}
				}
				wq := callAs(ckLin, http.MethodPost, "/api/collab/topics/"+tid+"/loop-events", map[string]any{
					"eventId": "evq-" + tag + "-" + short, "kind": "question", "source": "loop",
					"round": 1, "tool": "codex", "questionId": "q_" + short, "question": qText,
				})
				if wq.Code != http.StatusOK {
					t.Fatalf("question %s failed: %d %s", tag, wq.Code, wq.Body.String())
				}
				return tid, short, key
			}
			wexamID, wexamShort, wexamKey = createQ(wexamProj.ID, "学生错题重新练习，答对奖励多少星？", "每题答对奖励多少颗星？")
			otherID, otherShort, otherKey = createQ(otherProj.ID, "年度经营报表使用什么金额单位？", "金额单位用元还是万元？")
			wexamMsgID = "om_quote_" + tag + "_" + wexamShort
			_ = store.DB.Create(&domain.FeishuEventReceipt{
				EventID: "ev_rec_" + tag + "_" + wexamShort, BotID: bot.ID, ChatID: "oc_e7eb_p2p", Action: "created_topic",
				TopicID: wexamID, MessageID: wexamMsgID, ReplyMessageID: wexamMsgID, ReplySent: true,
			}).Error
			return
		}

		latestReply := func(tid string) (string, int) {
			entries, _ := store.ListCollabEntries(tid)
			qs := extractBlockingQuestions(entries)
			cmds, _ := store.ListCollabCommands(tid, 20)
			replyCmds := 0
			for _, cm := range cmds {
				if cm.Kind == "reply" {
					replyCmds++
				}
			}
			if len(qs) > 0 {
				return strings.TrimSpace(qs[len(qs)-1].Reply), replyCmds
			}
			return "", replyCmds
		}

		// 1. Wrapped title (z-hardbreak / y-mobilewrap)
		wID, wShort, _, oID, _, _, _ := mkBlockedPair("hardbreak")
		res := postFeishu("ev_z_hardbreak", fmt.Sprintf("回复 任务：学生错题重新练习，\n答对奖励多少星？（短号 %s）\n每题奖励两颗星", wShort), "")
		wAns, wCmds := latestReply(wID)
		oAns, oCmds := latestReply(oID)
		if res["action"] != "replied_question" || wCmds != 1 || oCmds != 0 || wAns != "每题奖励两颗星" || oAns != "" {
			t.Fatalf("P0-1 REPRODUCED [z-hardbreak]: action=%v wCmds=%d oCmds=%d wAns=%q oAns=%q", res["action"], wCmds, oCmds, wAns, oAns)
		}

		// 2. Double wrapped title (y-mobilewrap2)
		wID, wShort, _, oID, _, _, _ = mkBlockedPair("mobilewrap2")
		res = postFeishu("ev_y_mobilewrap2", fmt.Sprintf("回复 任务：学生错题重新练习，\n答对奖励多少星？\n（短号 %s）\n每题奖励两颗星", wShort), "")
		wAns, wCmds = latestReply(wID)
		oAns, oCmds = latestReply(oID)
		if res["action"] != "replied_question" || wCmds != 1 || oCmds != 0 || wAns != "每题奖励两颗星" || oAns != "" {
			t.Fatalf("P0-1 REPRODUCED [y-mobilewrap2]: action=%v wCmds=%d oCmds=%d wAns=%q oAns=%q", res["action"], wCmds, oCmds, wAns, oAns)
		}

		// 3. Blockquote copied card (z-quote / y-forward)
		wID, wShort, _, oID, _, _, _ = mkBlockedPair("quote")
		res = postFeishu("ev_z_quote", fmt.Sprintf("回复 > 项目：WExam\n> 任务：学生错题重新练习，答对奖励多少星？（短号 %s）\n每题奖励两颗星", wShort), "")
		wAns, wCmds = latestReply(wID)
		oAns, oCmds = latestReply(oID)
		if res["action"] != "replied_question" || wCmds != 1 || oCmds != 0 || wAns != "每题奖励两颗星" || oAns != "" {
			t.Fatalf("P0-1 REPRODUCED [z-quote]: action=%v wCmds=%d oCmds=%d wAns=%q oAns=%q", res["action"], wCmds, oCmds, wAns, oAns)
		}

		// 4. Multi-ref conflicts MUST reject with reply_error and 0 writes to BOTH tasks!
		conflicts := []struct {
			name  string
			build func(wID, wShort, wKey, oID, oShort, oKey string) string
		}{
			{"y-multikey", func(_, _, wKey, _, _, oKey string) string { return fmt.Sprintf("回复 %s %s 每题奖励两颗星", wKey, oKey) }},
			{"z-two", func(wID, _, _, _, _, oKey string) string { return fmt.Sprintf("回复 %s\nhttp://127.0.0.1:41065/#collab:%s\n每题奖励两颗星", oKey, wID) }},
			{"y-url2", func(wID, _, _, oID, _, _ string) string { return fmt.Sprintf("回复 http://127.0.0.1:41065/#collab:%s\nhttp://127.0.0.1:41065/#collab:%s\n每题奖励两颗星", oID, wID) }},
			{"y-url2rev", func(wID, _, _, oID, _, _ string) string { return fmt.Sprintf("回复 http://127.0.0.1:41065/#collab:%s\nhttp://127.0.0.1:41065/#collab:%s\n每题奖励两颗星", wID, oID) }},
			{"y-cardnumber", func(_, wShort, _, _, oShort, _ string) string { return fmt.Sprintf("回复 项目：WExam\n任务：学生错题重新练习，答对奖励多少星？（短号 %s）\n短号：%s\n每题奖励两颗星", wShort, oShort) }},
			{"y-multicard", func(_, wShort, _, _, oShort, _ string) string { return fmt.Sprintf("回复 项目：WExam\n任务：学生错题重新练习，答对奖励多少星？（短号 %s）\n项目：其他业务\n任务：年度经营报表使用什么金额单位？（短号 %s）\n每题奖励两颗星", wShort, oShort) }},
			{"y-multicardother", func(_, wShort, _, _, oShort, _ string) string { return fmt.Sprintf("回复 项目：其他业务\n任务：年度经营报表使用什么金额单位？（短号 %s）\n项目：WExam\n任务：学生错题重新练习，答对奖励多少星？（短号 %s）\n每题奖励两颗星", oShort, wShort) }},
		}
		for _, tc := range conflicts {
			wID, wShort, wKey, oID, oShort, oKey, _ := mkBlockedPair(tc.name)
			r := postFeishu("ev_"+tc.name, tc.build(wID, wShort, wKey, oID, oShort, oKey), "")
			_, wc := latestReply(wID)
			_, oc := latestReply(oID)
			if r["action"] != "reply_error" || wc != 0 || oc != 0 {
				t.Fatalf("P0-1 REPRODUCED [%s]: expected reply_error & 0/0 cmds, got action=%v wCmds=%d oCmds=%d", tc.name, r["action"], wc, oc)
			}
		}

		// 5. Same-target repeated refs (y-samecard, y-sametwice, y-projectcard) -> WExam with clean answer!
		wID, wShort, wKey, oID, _, _, _ := mkBlockedPair("samecard")
		rSame := postFeishu("ev_y_samecard", fmt.Sprintf("回复 项目：WExam\n任务：学生错题重新练习，答对奖励多少星？（短号 %s）\n项目：WExam\n任务：学生错题重新练习，答对奖励多少星？（短号 %s）\n每题奖励两颗星", wShort, wShort), "")
		wAns, wCmds = latestReply(wID)
		if rSame["action"] != "replied_question" || wCmds != 1 || wAns != "每题奖励两颗星" {
			t.Fatalf("P2 REPRODUCED [y-samecard]: action=%v wCmds=%d wAns=%q", rSame["action"], wCmds, wAns)
		}
		wID, wShort, wKey, oID, _, _, _ = mkBlockedPair("sametwice")
		rTwice := postFeishu("ev_y_sametwice", fmt.Sprintf("回复 %s\nhttp://127.0.0.1:41065/#collab:%s\n每题奖励两颗星", wKey, wID), "")
		wAns, wCmds = latestReply(wID)
		if rTwice["action"] != "replied_question" || wCmds != 1 || wAns != "每题奖励两颗星" {
			t.Fatalf("P2 REPRODUCED [y-sametwice]: action=%v wCmds=%d wAns=%q", rTwice["action"], wCmds, wAns)
		}

		// 6. P0-3: Business constraints starting with 备注： and 时间： MUST NOT be stripped!
		wID, wShort, wKey, _, _, _, _ = mkBlockedPair("biznote")
		rNote := postFeishu("ev_y_biznote", fmt.Sprintf("回复 %s 备注：只限首答，重练不发星。\n每题奖励两颗星", wKey), "")
		wAns, wCmds = latestReply(wID)
		if rNote["action"] != "replied_question" || wCmds != 1 || !strings.Contains(wAns, "备注：只限首答，重练不发星。") || !strings.Contains(wAns, "每题奖励两颗星") {
			t.Fatalf("P0-3 REPRODUCED [y-business-note]: action=%v wAns=%q", rNote["action"], wAns)
		}

		wID, wShort, _, _, _, _, _ = mkBlockedPair("bizcard")
		rCard := postFeishu("ev_y_bizcard", fmt.Sprintf("回复 项目：WExam\n任务：学生错题重新练习，答对奖励多少星？（短号 %s）\n备注：只限首答，重练不发星。\n每题奖励两颗星", wShort), "")
		wAns, wCmds = latestReply(wID)
		if rCard["action"] != "replied_question" || wCmds != 1 || !strings.Contains(wAns, "备注：只限首答，重练不发星。") || !strings.Contains(wAns, "每题奖励两颗星") {
			t.Fatalf("P0-3 REPRODUCED [y-business-card]: action=%v wAns=%q", rCard["action"], wAns)
		}

		wID, _, _, _, _, _, wMsg := mkBlockedPair("bizquote")
		rQ := postFeishu("ev_y_bizquote", "回复 备注：只限首答，重练不发星。\n每题奖励两颗星", wMsg)
		wAns, wCmds = latestReply(wID)
		if rQ["action"] != "replied_question" || wCmds != 1 || !strings.Contains(wAns, "备注：只限首答，重练不发星。") || !strings.Contains(wAns, "每题奖励两颗星") {
			t.Fatalf("P0-3 REPRODUCED [y-business-quoted]: action=%v wAns=%q", rQ["action"], wAns)
		}

		wID, _, wKey, _, _, _, _ = mkBlockedPair("bizdate")
		rDate := postFeishu("ev_y_bizdate", fmt.Sprintf("回复 %s 时间：每天早上 8 点", wKey), "")
		wAns, wCmds = latestReply(wID)
		if rDate["action"] != "replied_question" || wCmds != 1 || wAns != "时间：每天早上 8 点" {
			t.Fatalf("P0-3 REPRODUCED [y-business-date]: action=%v wAns=%q", rDate["action"], wAns)
		}

		wID, _, wKey, _, _, _, _ = mkBlockedPair("biztime")
		rTime := postFeishu("ev_y_biztime", fmt.Sprintf("回复 %s 时间：每天早上 8 点\n每题奖励两颗星", wKey), "")
		wAns, wCmds = latestReply(wID)
		if rTime["action"] != "replied_question" || wCmds != 1 || !strings.Contains(wAns, "时间：每天早上 8 点") || !strings.Contains(wAns, "每题奖励两颗星") {
			t.Fatalf("P0-3 REPRODUCED [y-business-time]: action=%v wAns=%q", rTime["action"], wAns)
		}
	})

	// ---- P0-2 + P1-5: Natural-language role patterns ("请苏宁做代码复核", "苏宁做 QA", "复核人请指定苏宁") ----
	t.Run("P0_2_And_P1_5_NaturalLanguageRoleGaps", func(t *testing.T) {
		positiveCases := []struct {
			id   string
			text string
		}{
			{"doreview", "#WEXAM 学习关卡支持断点续学。\n林溪执行，请苏宁做代码复核，我签收。"},
			{"simpledo", "#WEXAM 学习关卡支持断点续学。\n林溪执行，苏宁做代码复核，我签收。"},
			{"doqa", "#WEXAM 学习关卡支持断点续学。\n林溪执行，苏宁做 QA，我签收。"},
			{"please_assign", "#WEXAM 学习关卡支持断点续学。\n林溪执行，复核人请指定苏宁，我签收。"},
		}
		for _, tc := range positiveCases {
			res := postFeishu("ev_nat_"+tc.id, tc.text, "")
			if res["action"] != "created_topic" {
				t.Fatalf("P0-2/P1-5 REPRODUCED [%s]: expected created_topic, got %v", tc.id, res)
			}
			tid := fmt.Sprint(res["topicId"])
			top, ok, _ := store.GetCollabTopic(tid)
			if !ok || top.ReviewerUserID != suning.ID {
				t.Fatalf("P0-2 REPRODUCED [%s]: expected reviewerUserId=%d (苏宁), got %d", tc.id, suning.ID, top.ReviewerUserID)
			}
			if top.AssigneeUserID != linxi.ID || top.SignerUserID != zhouyue.ID {
				t.Fatalf("P0-2 [%s]: expected assignee=%d signer=%d, got assignee=%d signer=%d", tc.id, linxi.ID, zhouyue.ID, top.AssigneeUserID, top.SignerUserID)
			}
		}
		for _, bad := range []struct{ id, text string }{
			{"unknown_do", "#WEXAM 学习关卡支持断点续学。\n林溪执行，请王小明做代码复核，我签收。"},
			{"unknown_qa", "#WEXAM 学习关卡支持断点续学。\n林溪执行，王小明做 QA，我签收。"},
		} {
			res := postFeishu("ev_nat_"+bad.id, bad.text, "")
			if res["action"] != "invalid_role" {
				t.Fatalf("P0-2 guard [%s]: expected invalid_role, got %v", bad.id, res)
			}
		}
		for _, prose := range []struct{ id, text string }{
			{"prose_qa", "#WEXAM QA反馈页增加统计入口"},
			{"prose_req", "#WEXAM 复核人必填"},
		} {
			res := postFeishu("ev_nat_"+prose.id, prose.text, "")
			if res["action"] != "created_topic" {
				t.Fatalf("P0-2 prose control [%s]: expected created_topic, got %v", prose.id, res)
			}
			top, _, _ := store.GetCollabTopic(fmt.Sprint(res["topicId"]))
			if top.ReviewerUserID != 0 {
				t.Fatalf("P0-2 prose control [%s]: expected reviewer=0, got %d", prose.id, top.ReviewerUserID)
			}
		}
	})

	// ---- P1-1 + P2s: Cross-round patch delivery MUST preserve & live-verify uncovered prior RemoteDependencies ----
	t.Run("P1_1_CrossRoundPatchDeliveryPreservesPriorRemoteDeps", func(t *testing.T) {
		runGit := func(dir string, args ...string) string {
			t.Helper()
			cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
			cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0",
				"GIT_AUTHOR_NAME=Linxi", "GIT_AUTHOR_EMAIL=linxi@example.com",
				"GIT_COMMITTER_NAME=Linxi", "GIT_COMMITTER_EMAIL=linxi@example.com")
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("git %v in %s failed: %v\n%s", args, dir, err, string(out))
			}
			return strings.TrimSpace(string(out))
		}

		setupPatchFlow := func(tag string, withdrawBeforeV3 bool) (tid, bare, work, repoID, h2, h3, cidV3 string) {
			t.Helper()
			root := t.TempDir()
			bare = filepath.Join(root, "remote.git")
			work = filepath.Join(root, "work")
			_ = os.MkdirAll(bare, 0o755)
			runGit(bare, "init", "--bare", "-q")
			runGit(root, "clone", "-q", bare, work)
			_ = os.WriteFile(filepath.Join(work, "README.md"), []byte("init\n"), 0o644)
			runGit(work, "add", ".")
			runGit(work, "commit", "-q", "-m", "init")
			runGit(work, "branch", "-M", "main")
			runGit(work, "push", "-q", "-u", "origin", "main")
			baseHead := runGit(work, "rev-parse", "HEAD")

			repoID = "repo-e7eb-" + tag
			if err := store.PutRepository(domain.Repository{
				ID: repoID, ProjectID: wexamProj.ID, Name: "repo-" + tag, CloneURL: bare, LocalPath: bare, DefaultBranch: "main",
			}); err != nil {
				t.Fatal(err)
			}
			wCr := callAs(ckZhou, http.MethodPost, "/api/collab/work-requests", map[string]any{
				"projectId": wexamProj.ID, "repositoryId": repoID, "baseBranch": "feat/v2-" + tag, "title": "跨轮补丁测试 " + tag,
				"description": "保留旧轮次大文件", "assigneeUserId": linxi.ID, "reviewerUserId": suning.ID, "signerUserId": zhouyue.ID,
			})
			var crOut struct {
				Topic struct{ ID string `json:"id"` } `json:"topic"`
			}
			_ = json.Unmarshal(wCr.Body.Bytes(), &crOut)
			tid = crOut.Topic.ID

			// V2: commit zextra/z-large.dat on feat/v2-<tag> and push it; deliver V2 with z-large.dat omitted (remote dep).
			runGit(work, "checkout", "-q", "-b", "feat/v2-"+tag)
			_ = os.MkdirAll(filepath.Join(work, "zextra"), 0o755)
			_ = os.WriteFile(filepath.Join(work, "zextra/z-large.dat"), []byte("LARGE_V2_PAYLOAD"), 0o644)
			runGit(work, "add", ".")
			runGit(work, "commit", "-q", "-m", "v2 large")
			h2 = runGit(work, "rev-parse", "HEAD")
			runGit(work, "push", "-q", "-u", "origin", "feat/v2-"+tag)

			wV2 := callAs(ckLin, http.MethodPost, "/api/collab/topics/"+tid+"/loop-events", map[string]any{
				"eventId": "ev-v2-" + tag, "kind": "outcome", "source": "loop", "status": "review",
				"round": 2, "tool": "codex", "repositoryId": repoID, "repoOrigin": bare,
				"branch": "feat/v2-" + tag, "baselineCommit": baseHead[:8], "headCommit": h2,
				"ancestorCommits": []string{h2, baseHead}, "commitOrRef": h2[:8], "summary": "V2 大文件提交",
				"files": []map[string]any{
					{"path": "zextra/z-large.dat", "change": "added", "sizeBytes": 3145728},
					{"path": "zextra/a.txt", "change": "added", "sizeBytes": 12, "url": "/api/collab/topics/" + tid + "/sources/sa2/raw"},
				},
				"checks": []map[string]any{{"name": "verify", "status": "passed"}},
				"artifactProofChecked": true, "omittedFilesCommittedInHead": true, "omittedFilesPublishedOnRemote": true,
				"headPublishedOnRemote": true, "publishedRef": "refs/heads/feat/v2-" + tag,
			})
			var v2Out map[string]any
			_ = json.Unmarshal(wV2.Body.Bytes(), &v2Out)
			cidV2 := fmt.Sprint(v2Out["candidate"].(map[string]any)["id"])

			if withdrawBeforeV3 {
				runGit(bare, "branch", "-D", "feat/v2-"+tag)
				runGit(bare, "prune", "--expire=now")
			}

			// Return V2 -> V3 creates a NEW >2MiB file covered by changes.patch, unpushed commit H3!
			_ = callAs(ckSu, http.MethodPost, "/api/collab/topics/"+tid+"/follow-up", map[string]any{
				"requestId": "ret-v2-" + tag, "candidateId": cidV2, "feedback": "请追加新文件",
			})
			_ = os.WriteFile(filepath.Join(work, "zextra/v3-plus.bin"), []byte("V3_PLUS_PATCHED"), 0o644)
			runGit(work, "add", ".")
			runGit(work, "commit", "-q", "-m", "v3 plus unpushed")
			h3 = runGit(work, "rev-parse", "HEAD")

			wV3 := callAs(ckLin, http.MethodPost, "/api/collab/topics/"+tid+"/loop-events", map[string]any{
				"eventId": "ev-v3-" + tag, "kind": "outcome", "source": "loop", "status": "review",
				"round": 3, "tool": "codex", "repositoryId": repoID, "repoOrigin": bare,
				"branch": "feat/v2-" + tag, "baselineCommit": h2[:8], "headCommit": h3,
				"ancestorCommits": []string{h3, h2, baseHead}, "commitOrRef": h3[:8], "summary": "V3 补丁交付",
				"files": []map[string]any{
					{"path": "zextra/v3-plus.bin", "change": "added", "sizeBytes": 2097153},
					{"path": "changes.patch", "change": "patch", "sizeBytes": 2098000, "url": "/api/collab/topics/" + tid + "/sources/spatch3/raw"},
				},
				"checks": []map[string]any{{"name": "verify", "status": "passed"}},
				"artifactProofChecked": true, "headPublishedOnRemote": false,
			})
			var v3Out map[string]any
			_ = json.Unmarshal(wV3.Body.Bytes(), &v3Out)
			cidV3 = fmt.Sprint(v3Out["candidate"].(map[string]any)["id"])
			return
		}

		// Case 1 (fileplus): V2 alive when V3 (with changes.patch) arrives -> THEN V2 branch withdrawn -> V3 review & accept MUST be 422!
		tidP, bareP, _, _, h2P, h3P, cidV3P := setupPatchFlow("fileplus", false)
		// Before withdrawal (filekeep): V3 is complete, AND GitFetchHint must NOT suggest unpushed h3P!
		wShKeep := callAs(ckSu, http.MethodGet, "/api/collab/topics/"+tidP+"/delivery-sheet", nil)
		var shKeep domain.UnifiedDeliverySheet
		_ = json.Unmarshal(wShKeep.Body.Bytes(), &shKeep)
		if shKeep.CurrentCandidate == nil || !shKeep.CurrentCandidate.ArtifactsComplete {
			t.Fatalf("P1-1 control [filekeep]: expected V3 artifactsComplete=true while V2 alive, got %+v", shKeep.CurrentCandidate)
		}
		if strings.Contains(shKeep.CurrentCandidate.GitFetchHint, h3P) || strings.Contains(shKeep.CurrentCandidate.GitFetchHint, h3P[:8]) {
			t.Fatalf("P2 REPRODUCED [filekeep GitFetchHint]: hint points to unpushed V3 HEAD %s: %q (published V2 is %s)", h3P[:8], shKeep.CurrentCandidate.GitFetchHint, h2P[:8])
		}
		// Verify domain.UnifiedDeliverySheet round-trip preserves FormalReview, ViewerUserID, ViewerName (Companion proxy!) AND NextGap says pending review!
		rtRaw, _ := json.Marshal(shKeep)
		var rtMap map[string]any
		_ = json.Unmarshal(rtRaw, &rtMap)
		if _, hasFR := rtMap["formalReview"]; !hasFR {
			t.Fatalf("P1-3 REPRODUCED [Companion UnifiedDeliverySheet]: formalReview dropped on domain.UnifiedDeliverySheet round-trip!")
		}
		if int64(rtMap["viewerUserId"].(float64)) != suning.ID || fmt.Sprint(rtMap["viewerName"]) != "苏宁" {
			t.Fatalf("P1-3 REPRODUCED [Companion UnifiedDeliverySheet]: viewerUserId/viewerName dropped: %v / %v", rtMap["viewerUserId"], rtMap["viewerName"])
		}
		if strings.Contains(shKeep.NextGap, "可验收") {
			t.Fatalf("P2 REPRODUCED [nextGap pending formal review]: should not say 可验收 before 苏宁 reviews, got %q", shKeep.NextGap)
		}

		// Now withdraw V2 branch!
		runGit(bareP, "branch", "-D", "feat/v2-fileplus")
		runGit(bareP, "prune", "--expire=now")
		wRevP := callAs(ckSu, http.MethodPost, "/api/collab/topics/"+tidP+"/reviews", map[string]any{
			"requestId": "rev-fileplus", "candidateId": cidV3P, "decision": "approved",
		})
		if wRevP.Code != http.StatusUnprocessableEntity {
			t.Fatalf("P1-1 REPRODUCED [fileplus review]: V3 with changes.patch allowed review after V2 branch withdrawn! got %d %s", wRevP.Code, wRevP.Body.String())
		}
		var revPErr map[string]any
		_ = json.Unmarshal(wRevP.Body.Bytes(), &revPErr)
		if ma, ok := revPErr["missingArtifacts"].([]any); !ok || len(ma) != 1 || fmt.Sprint(ma[0]) != "zextra/z-large.dat" {
			t.Fatalf("P2 REPRODUCED [fileplus missingArtifacts]: expected only [zextra/z-large.dat], got %v (full body: %s)", revPErr["missingArtifacts"], wRevP.Body.String())
		}
		wAccP := callAs(ckZhou, http.MethodPost, "/api/collab/topics/"+tidP+"/accept", map[string]any{
			"requestId": "acc-fileplus", "candidateId": cidV3P, "stage": "business_accepted",
		})
		if wAccP.Code != http.StatusUnprocessableEntity {
			t.Fatalf("P1-1 REPRODUCED [fileplus accept]: expected 422, got %d %s", wAccP.Code, wAccP.Body.String())
		}

		// Case 2 (deckbetween): Suning approves V3 (with changes.patch) while V2 alive -> THEN V2 branch withdrawn -> Zhouyue accept MUST be 422!
		tidB, bareB, _, _, _, _, cidV3B := setupPatchFlow("deckbetween", false)
		if w := callAs(ckSu, http.MethodPost, "/api/collab/topics/"+tidB+"/reviews", map[string]any{"requestId": "rev-db", "candidateId": cidV3B, "decision": "approved"}); w.Code != http.StatusCreated {
			t.Fatalf("P1-1 [deckbetween review]: expected 201, got %d %s", w.Code, w.Body.String())
		}
		runGit(bareB, "branch", "-D", "feat/v2-deckbetween")
		runGit(bareB, "prune", "--expire=now")
		if w := callAs(ckZhou, http.MethodPost, "/api/collab/topics/"+tidB+"/accept", map[string]any{"requestId": "acc-db", "candidateId": cidV3B, "stage": "business_accepted"}); w.Code != http.StatusUnprocessableEntity {
			t.Fatalf("P1-1 REPRODUCED [deckbetween accept]: expected 422, got %d %s", w.Code, w.Body.String())
		}

		// Case 3 (deck4): V3 had changes.patch -> V4 has NO patch -> THEN V2 branch withdrawn -> V4 review & accept MUST STILL be 422!
		tid4, bare4, work4, repo4, h24, h34, cidV34 := setupPatchFlow("deck4", false)
		_ = callAs(ckSu, http.MethodPost, "/api/collab/topics/"+tid4+"/follow-up", map[string]any{
			"requestId": "ret-v3-d4", "candidateId": cidV34, "feedback": "请再调一个小文件",
		})
		_ = os.WriteFile(filepath.Join(work4, "zextra/v4-small.txt"), []byte("v4"), 0o644)
		runGit(work4, "add", ".")
		runGit(work4, "commit", "-q", "-m", "v4 small")
		h4 := runGit(work4, "rev-parse", "HEAD")
		wV4 := callAs(ckLin, http.MethodPost, "/api/collab/topics/"+tid4+"/loop-events", map[string]any{
			"eventId": "ev-v4-d4", "kind": "outcome", "source": "loop", "status": "review",
			"round": 4, "tool": "codex", "repositoryId": repo4, "repoOrigin": bare4,
			"branch": "feat/v2-deck4", "baselineCommit": h34[:8], "headCommit": h4,
			"ancestorCommits": []string{h4, h34, h24}, "commitOrRef": h4[:8], "summary": "V4 小改动",
			"files": []map[string]any{{"path": "zextra/v4-small.txt", "change": "added", "sizeBytes": 2, "url": "/api/collab/topics/" + tid4 + "/sources/sv4/raw"}},
			"checks": []map[string]any{{"name": "verify", "status": "passed"}},
			"artifactProofChecked": true, "headPublishedOnRemote": false,
		})
		var v4Out map[string]any
		_ = json.Unmarshal(wV4.Body.Bytes(), &v4Out)
		cidV4 := fmt.Sprint(v4Out["candidate"].(map[string]any)["id"])
		runGit(bare4, "branch", "-D", "feat/v2-deck4")
		runGit(bare4, "prune", "--expire=now")
		if w := callAs(ckSu, http.MethodPost, "/api/collab/topics/"+tid4+"/reviews", map[string]any{"requestId": "rev-d4", "candidateId": cidV4, "decision": "approved"}); w.Code != http.StatusUnprocessableEntity {
			t.Fatalf("P1-1 REPRODUCED [deck4 review]: V4 lost V2 dep after V3 had patch! got %d %s", w.Code, w.Body.String())
		}

		// Case 4 (uiearly): V2 branch already withdrawn BEFORE V3 delivers with changes.patch -> summary MUST NOT say 验证证据齐全 and missing count MUST be 1!
		tidE, _, _, _, _, _, _ := setupPatchFlow("uiearly", true)
		wShE := callAs(ckSu, http.MethodGet, "/api/collab/topics/"+tidE+"/delivery-sheet", nil)
		var shE domain.UnifiedDeliverySheet
		_ = json.Unmarshal(wShE.Body.Bytes(), &shE)
		if shE.CurrentCandidate == nil || shE.CurrentCandidate.ArtifactsComplete {
			t.Fatalf("P1-1 [uiearly]: expected V3 artifactsComplete=false, got %+v", shE.CurrentCandidate)
		}
		if strings.Contains(shE.CurrentCandidate.EvidenceSummary, "验证证据齐全") {
			t.Fatalf("P2 REPRODUCED [uiearly summary]: incomplete V3 still says 验证证据齐全: %q", shE.CurrentCandidate.EvidenceSummary)
		}
		if len(shE.CurrentCandidate.UnretrievableArtifacts) != 1 || shE.CurrentCandidate.UnretrievableArtifacts[0] != "zextra/z-large.dat" {
			t.Fatalf("P2 REPRODUCED [uiearly missing list]: expected [zextra/z-large.dat], got %v", shE.CurrentCandidate.UnretrievableArtifacts)
		}
	})
}

func TestWExam4f4c1a59RetestGaps(t *testing.T) {
	t.Setenv("AGENTFLOW_AUTH_REQUIRED", "1")
	t.Setenv("AGENTFLOW_SESSION_SECRET", "wexam-4f4c1a59-secret-0123456789abcd")
	t.Setenv("WEBUDDY_SIGNUP_ENABLED", "1")
	t.Setenv("WEBUDDY_DATA_DIR", t.TempDir())

	feishuSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/auth/v3/tenant_access_token/internal":
			_, _ = w.Write([]byte(`{"code":0,"tenant_access_token":"tok-4f4c","expire":7200}`))
		case strings.HasPrefix(r.URL.Path, "/im/v1/messages/") && strings.HasSuffix(r.URL.Path, "/reply"),
			r.URL.Path == "/im/v1/messages":
			_, _ = w.Write([]byte(`{"code":0,"msg":"ok","data":{"message_id":"om_bot_4f4c"}}`))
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
	notifSvc.PublicURL = "http://127.0.0.1:41065"
	notifSvc.FeishuApp.APIBase = feishuSrv.URL
	srv := NewWithNotifications(store, engine.New(store, runtime.NewManager(filepath.Join(t.TempDir(), "ws"))), tracker.NewService(), "", "", notifSvc)

	regIdx := 0
	register := func(loginName, cnName string) (domain.User, *http.Cookie) {
		t.Helper()
		regIdx++
		raw, _ := json.Marshal(map[string]any{"login": loginName, "password": "pass12345678", "name": cnName})
		req := httptest.NewRequest(http.MethodPost, "http://example.com/api/auth/register", bytes.NewReader(raw))
		req.RemoteAddr = fmt.Sprintf("10.98.0.%d:12345", regIdx)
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

	_, _ = register("admin_4f4c", "管理员")
	zhouyue, ckZhou := register("zhouyue", "周悦")
	linxi, ckLin := register("linxi", "林溪")
	suning, ckSu := register("suning", "苏宁")

	members := []domain.ProjectMember{
		{UserID: zhouyue.ID, Role: "owner"},
		{UserID: linxi.ID, Role: "member"},
		{UserID: suning.ID, Role: "member"},
	}
	otherProj := domain.Project{ID: "proj-other", Key: "OTHER", Name: "其他业务", OwnerID: zhouyue.ID, Members: members}
	wexamProj := domain.Project{ID: "proj-wexam", Key: "WEXAM", Name: "WExam", OwnerID: zhouyue.ID, Members: members}
	for _, p := range []domain.Project{otherProj, wexamProj} {
		if err := store.PutProject(p); err != nil {
			t.Fatal(err)
		}
	}

	bot := domain.NotificationBot{
		ID: "bot-4f4c", ProjectID: otherProj.ID, OwnerID: zhouyue.ID,
		Provider: domain.BotProviderFeishuApp, Name: "Webuddy", BotID: "cli_4f4c_test",
		VerificationToken: "vtok_4f4c", Enabled: true, InteractionEnabled: true, SecretConfigured: true,
	}
	if err := store.SaveNotificationBot(bot, "secret-4f4c"); err != nil {
		t.Fatal(err)
	}
	for _, b := range []domain.BotUserBinding{
		{ID: "bind-z-4f4c", BotID: bot.BotID, SenderID: "ou_zhouyue", UserID: zhouyue.ID},
		{ID: "bind-l-4f4c", BotID: bot.BotID, SenderID: "ou_linxi", UserID: linxi.ID},
		{ID: "bind-s-4f4c", BotID: bot.BotID, SenderID: "ou_suning", UserID: suning.ID},
	} {
		if err := store.DB.Create(&b).Error; err != nil {
			t.Fatal(err)
		}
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

	postFeishu := func(evID, text string) map[string]any {
		contentJSON, _ := json.Marshal(map[string]string{"text": text})
		w := callAs(nil, http.MethodPost, "/api/integrations/feishu/events", map[string]any{
			"schema": "2.0",
			"header": map[string]any{"event_id": evID, "event_type": "im.message.receive_v1", "token": "vtok_4f4c", "app_id": bot.BotID},
			"event": map[string]any{
				"sender": map[string]any{"sender_type": "user", "sender_id": map[string]any{"open_id": "ou_zhouyue"}},
				"message": map[string]any{
					"message_id": "om_" + evID, "chat_id": "oc_4f4c_p2p",
					"chat_type": "p2p", "message_type": "text", "content": string(contentJSON),
				},
			},
		})
		if w.Code != http.StatusOK {
			t.Fatalf("feishu %s status %d: %s", evID, w.Code, w.Body.String())
		}
		var out map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		return out
	}

	// ---- P0-1, P0-3, P2-3: Multi-card newline conflict, pre-card & 状态：/链接： preservation, 4-line wrapped title ----
	t.Run("P0_1_P0_3_P2_FeishuReplyConflictsRulesAndFourLineWrap", func(t *testing.T) {
		mkPair := func(tag string) (wID, wShort, oID, oShort string) {
			t.Helper()
			for _, pid := range []string{wexamProj.ID, otherProj.ID} {
				if tops, err := store.ListCollabTopics(pid); err == nil {
					for _, tp := range tops {
						tp.Status = "resolved"
						_, _ = store.UpdateCollabTopic(tp)
					}
				}
			}
			createQ := func(pid, title, qText string) (string, string) {
				w := callAs(ckZhou, http.MethodPost, "/api/collab/work-requests", map[string]any{
					"projectId": pid, "title": title, "description": title,
					"assigneeUserId": linxi.ID, "reviewerUserId": suning.ID, "signerUserId": zhouyue.ID,
				})
				var res struct{ Topic struct{ ID string `json:"id"` } `json:"topic"` }
				_ = json.Unmarshal(w.Body.Bytes(), &res)
				tid := res.Topic.ID
				short := feishuShortID(tid)
				_ = callAs(ckLin, http.MethodPost, "/api/collab/topics/"+tid+"/loop-events", map[string]any{
					"eventId": "evq-" + tag + "-" + short, "kind": "question", "source": "loop",
					"round": 1, "tool": "codex", "questionId": "q_" + short, "question": qText,
				})
				return tid, short
			}
			wID, wShort = createQ(wexamProj.ID, "学生错题重新练习，答对奖励多少星？", "每题答对奖励多少颗星？")
			oID, oShort = createQ(otherProj.ID, "年度经营报表使用什么金额单位？", "金额单位用元还是万元？")
			return
		}
		latestReply := func(tid string) (string, int) {
			entries, _ := store.ListCollabEntries(tid)
			qs := extractBlockingQuestions(entries)
			cmds, _ := store.ListCollabCommands(tid, 20)
			n := 0
			for _, cm := range cmds {
				if cm.Kind == "reply" {
					n++
				}
			}
			if len(qs) > 0 {
				return strings.TrimSpace(qs[len(qs)-1].Reply), n
			}
			return "", n
		}

		// P0-1: Two task lines separated by newline MUST return reply_error with 0/0 commands in BOTH orders!
		wID, wShort, oID, oShort := mkPair("two-titles")
		r1 := postFeishu("ev_p_two_titles", fmt.Sprintf("回复 任务：学生错题重新练习，答对奖励多少星？（短号 %s）\n任务：年度经营报表使用什么金额单位？（短号 %s）\n每题奖励两颗星", wShort, oShort))
		_, wc1 := latestReply(wID)
		_, oc1 := latestReply(oID)
		if r1["action"] != "reply_error" || wc1 != 0 || oc1 != 0 {
			t.Fatalf("P0-1 REPRODUCED [p-two-titles]: expected reply_error & 0/0 cmds, got action=%v wCmds=%d oCmds=%d", r1["action"], wc1, oc1)
		}

		wID, wShort, oID, oShort = mkPair("two-rev")
		r2 := postFeishu("ev_p_two_rev", fmt.Sprintf("回复 任务：年度经营报表使用什么金额单位？（短号 %s）\n任务：学生错题重新练习，答对奖励多少星？（短号 %s）\n每题奖励两颗星", oShort, wShort))
		_, wc2 := latestReply(wID)
		_, oc2 := latestReply(oID)
		if r2["action"] != "reply_error" || wc2 != 0 || oc2 != 0 {
			t.Fatalf("P0-1 REPRODUCED [p-two-reversetitles]: expected reply_error & 0/0 cmds, got action=%v wCmds=%d oCmds=%d", r2["action"], wc2, oc2)
		}

		// P0-3: Business rule BEFORE copied card (rule-first, rule-bottom, p-first, p-first-quote) MUST survive!
		for _, tc := range []struct {
			name  string
			build func(short string) string
			want  []string
			deny  []string
		}{
			{
				"rule-first",
				func(s string) string {
					return fmt.Sprintf("回复 只限首答，重练不发星。\n项目：WExam\n任务：学生错题重新练习，答对奖励多少星？（短号 %s）\n每题奖励两颗星", s)
				},
				[]string{"只限首答，重练不发星。", "每题奖励两颗星"}, []string{"项目：WExam", "短号"},
			},
			{
				"rule-bottom",
				func(s string) string {
					return fmt.Sprintf("回复 只限首答，重练不发星。\n项目：WExam\n任务：学生错题重新练习，答对奖励多少星？（短号 %s）\n分工：执行 林溪 · 复核 苏宁 · 签收 周悦\n状态：已建单并推送至项目成员待办、工作台与无限画布\n快捷协同：回复 派发 林溪的电脑 claude %s 可直接交由当前在线设备执行\n每题奖励两颗星", s, s)
				},
				[]string{"只限首答，重练不发星。", "每题奖励两颗星"}, []string{"已建单", "快捷协同"},
			},
			{
				"p-first-quote",
				func(s string) string {
					return fmt.Sprintf("回复 只限首答，重练不发星。\n> 项目：WExam\n> 任务：学生错题重新练习，答对奖励多少星？（短号 %s）\n每题奖励两颗星", s)
				},
				[]string{"只限首答，重练不发星。", "每题奖励两颗星"}, []string{"项目：WExam"},
			},
			{
				"rule-status",
				func(s string) string {
					return fmt.Sprintf("回复 项目：WExam\n任务：学生错题重新练习，答对奖励多少星？（短号 %s）\n状态：错题已掌握时只限首答，重练不发星。\n每题奖励两颗星", s)
				},
				[]string{"状态：错题已掌握时只限首答，重练不发星。", "每题奖励两颗星"}, []string{"项目：WExam"},
			},
			{
				"rule-full",
				func(s string) string {
					return fmt.Sprintf("回复 项目：WExam\n任务：学生错题重新练习，答对奖励多少星？（短号 %s）\n分工：执行 林溪 · 复核 苏宁 · 签收 周悦\n状态：已建单并推送至项目成员待办、工作台与无限画布\n快捷协同：回复 派发 林溪的电脑 claude %s 可直接交由当前在线设备执行\n状态：错题已掌握时只限首答，重练不发星。\n每题奖励两颗星", s, s)
				},
				[]string{"状态：错题已掌握时只限首答，重练不发星。", "每题奖励两颗星"}, []string{"已建单", "快捷协同"},
			},
			{
				"p-answer-link",
				func(s string) string {
					return fmt.Sprintf("回复 项目：WExam\n任务：学生错题重新练习，答对奖励多少星？（短号 %s）\n链接：/learn/practice\n每题奖励两颗星", s)
				},
				[]string{"链接：/learn/practice", "每题奖励两颗星"}, []string{"项目：WExam"},
			},
			{
				"p-four",
				func(s string) string {
					return fmt.Sprintf("回复 任务：学生错题重\n新练习，\n答对奖励多少星？\n（短号 %s）\n每题奖励两颗星", s)
				},
				[]string{"每题奖励两颗星"}, []string{"新练习", "短号"},
			},
			{
				"p-four-quoted",
				func(s string) string {
					return fmt.Sprintf("回复 > 任务：学生错题重\n> 新练习，\n> 答对奖励多少星？\n> （短号 %s）\n每题奖励两颗星", s)
				},
				[]string{"每题奖励两颗星"}, []string{"新练习", "短号"},
			},
		} {
			wID, wShort, oID, _ = mkPair(tc.name)
			res := postFeishu("ev_"+tc.name, tc.build(wShort))
			wAns, wc := latestReply(wID)
			_, oc := latestReply(oID)
			if res["action"] != "replied_question" || wc != 1 || oc != 0 {
				t.Fatalf("P0-3/P2 REPRODUCED [%s]: action=%v wc=%d oc=%d wAns=%q", tc.name, res["action"], wc, oc, wAns)
			}
			for _, w := range tc.want {
				if !strings.Contains(wAns, w) {
					t.Fatalf("P0-3 REPRODUCED [%s]: answer %q missing required text %q", tc.name, wAns, w)
				}
			}
			for _, d := range tc.deny {
				if strings.Contains(wAns, d) {
					t.Fatalf("P2 REPRODUCED [%s]: answer %q leaked card boilerplate %q", tc.name, wAns, d)
				}
			}
		}
	})

	// ---- P0-2 + P1-4: "苏宁负责复核代码", "复核人设为苏宁", "复核人设为王小明" ----
	t.Run("P0_2_And_P1_4_NaturalVerbOrderAndSetToDirective", func(t *testing.T) {
		for _, tc := range []struct {
			id   string
			text string
		}{
			{"reverse_code", "#WEXAM 学习关卡支持断点续学。\n林溪执行，苏宁负责复核代码，我签收。"},
			{"set_suning", "#WEXAM 学习关卡支持断点续学。\n林溪执行，复核人设为苏宁，我签收。"},
		} {
			res := postFeishu("ev_v_"+tc.id, tc.text)
			if res["action"] != "created_topic" {
				t.Fatalf("P0-2/P1-4 REPRODUCED [%s]: expected created_topic, got %v", tc.id, res)
			}
			top, ok, _ := store.GetCollabTopic(fmt.Sprint(res["topicId"]))
			if !ok || top.ReviewerUserID != suning.ID {
				t.Fatalf("P0-2 REPRODUCED [%s]: expected reviewer=苏宁 (%d), got %d", tc.id, suning.ID, top.ReviewerUserID)
			}
		}
		resBad := postFeishu("ev_v_set_unknown", "#WEXAM 学习关卡支持断点续学。\n林溪执行，复核人设为王小明，我签收。")
		if resBad["action"] != "invalid_role" {
			t.Fatalf("P0-2 REPRODUCED [复核人设为王小明]: expected invalid_role, got %v", resBad)
		}
		resProse := postFeishu("ev_v_prose_set", "#WEXAM 复核人设为选填")
		if resProse["action"] != "created_topic" {
			t.Fatalf("P0-2 prose control [复核人设为选填]: expected created_topic, got %v", resProse)
		}
		if top, _, _ := store.GetCollabTopic(fmt.Sprint(resProse["topicId"])); top.ReviewerUserID != 0 {
			t.Fatalf("P0-2 prose control: expected reviewer=0, got %d", top.ReviewerUserID)
		}
	})

	// ---- P1-1: Incremental delta patch on unretrievable base file MUST block review & accept (422) ----
	t.Run("P1_1_DeltaPatchRequiresRetrievableBaseFile", func(t *testing.T) {
		runGit := func(dir string, args ...string) string {
			t.Helper()
			cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
			cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0",
				"GIT_AUTHOR_NAME=Linxi", "GIT_AUTHOR_EMAIL=linxi@example.com",
				"GIT_COMMITTER_NAME=Linxi", "GIT_COMMITTER_EMAIL=linxi@example.com")
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("git %v in %s failed: %v\n%s", args, dir, err, string(out))
			}
			return strings.TrimSpace(string(out))
		}

		// Case A (limbo/fileunpublished): V1 creates zextra/z-large.dat UNPUSHED; V2 appends 1 byte and uploads 485B delta changes.patch -> MUST be 422!
		rootA := t.TempDir()
		bareA, workA := filepath.Join(rootA, "remote.git"), filepath.Join(rootA, "work")
		_ = os.MkdirAll(bareA, 0o755)
		runGit(bareA, "init", "--bare", "-q")
		runGit(rootA, "clone", "-q", bareA, workA)
		_ = os.WriteFile(filepath.Join(workA, "README.md"), []byte("init\n"), 0o644)
		runGit(workA, "add", ".")
		runGit(workA, "commit", "-q", "-m", "init")
		runGit(workA, "branch", "-M", "main")
		runGit(workA, "push", "-q", "-u", "origin", "main")
		baseA := runGit(workA, "rev-parse", "HEAD")

		repoA := "repo-delta-unpub"
		_ = store.PutRepository(domain.Repository{ID: repoA, ProjectID: wexamProj.ID, Name: repoA, CloneURL: bareA, LocalPath: bareA, DefaultBranch: "feat/review-deck"})
		wCrA := callAs(ckZhou, http.MethodPost, "/api/collab/work-requests", map[string]any{
			"projectId": wexamProj.ID, "repositoryId": repoA, "baseBranch": "feat/review-deck", "title": "增量补丁缺底稿",
			"description": "大文件增量补丁", "assigneeUserId": linxi.ID, "reviewerUserId": suning.ID, "signerUserId": linxi.ID,
		})
		var crA struct{ Topic struct{ ID string `json:"id"` } `json:"topic"` }
		_ = json.Unmarshal(wCrA.Body.Bytes(), &crA)
		tidA := crA.Topic.ID

		runGit(workA, "checkout", "-q", "-b", "feat/review-deck")
		_ = os.MkdirAll(filepath.Join(workA, "zextra"), 0o755)
		_ = os.WriteFile(filepath.Join(workA, "zextra/z-large.dat"), []byte("UNPUSHED_LARGE_V1"), 0o644)
		runGit(workA, "add", ".")
		runGit(workA, "commit", "-q", "-m", "v1 unpushed large")
		h1A := runGit(workA, "rev-parse", "HEAD")

		wV1A := callAs(ckLin, http.MethodPost, "/api/collab/topics/"+tidA+"/loop-events", map[string]any{
			"eventId": "ev-v1-unpub", "kind": "outcome", "source": "loop", "status": "review",
			"round": 1, "tool": "codex", "repositoryId": repoA, "repoOrigin": bareA,
			"branch": "feat/review-deck", "baselineCommit": baseA[:8], "headCommit": h1A,
			"ancestorCommits": []string{h1A, baseA}, "commitOrRef": h1A[:8], "summary": "V1 未推大文件",
			"files": []map[string]any{
				{"path": "zextra/z-large.dat", "change": "added", "sizeBytes": 4456448},
				{"path": "zextra/a.txt", "change": "added", "sizeBytes": 12, "url": "/api/collab/topics/" + tidA + "/sources/sa1/raw"},
			},
			"checks": []map[string]any{{"name": "verify", "status": "passed"}},
			"artifactProofChecked": true, "omittedFilesCommittedInHead": true, "omittedFilesPublishedOnRemote": false,
			"headPublishedOnRemote": false, "unretrievableArtifacts": []string{"zextra/z-large.dat"},
		})
		var v1AOut map[string]any
		_ = json.Unmarshal(wV1A.Body.Bytes(), &v1AOut)
		cidV1A := fmt.Sprint(v1AOut["candidate"].(map[string]any)["id"])

		// Return V1 -> V2 appends 1 byte to zextra/z-large.dat (still unpushed!) -> uploads small delta changes.patch!
		_ = callAs(ckSu, http.MethodPost, "/api/collab/topics/"+tidA+"/follow-up", map[string]any{
			"requestId": "ret-v1-unpub", "candidateId": cidV1A, "feedback": "请补齐 zextra/z-large.dat",
		})
		_ = os.WriteFile(filepath.Join(workA, "zextra/z-large.dat"), []byte("UNPUSHED_LARGE_V1_1"), 0o644)
		runGit(workA, "add", ".")
		runGit(workA, "commit", "-q", "-m", "v2 +1B unpushed")
		h2A := runGit(workA, "rev-parse", "HEAD")

		wV2A := callAs(ckLin, http.MethodPost, "/api/collab/topics/"+tidA+"/loop-events", map[string]any{
			"eventId": "ev-v2-unpub", "kind": "outcome", "source": "loop", "status": "review",
			"round": 2, "tool": "codex", "repositoryId": repoA, "repoOrigin": bareA,
			"branch": "feat/review-deck", "baselineCommit": h1A[:8], "headCommit": h2A,
			"ancestorCommits": []string{h2A, h1A, baseA}, "commitOrRef": h2A[:8], "summary": "V2 增量 1B",
			"files": []map[string]any{
				{"path": "zextra/z-large.dat", "change": "modified", "sizeBytes": 4456449},
				{"path": "changes.patch", "change": "patch", "sizeBytes": 485, "url": "/api/collab/topics/" + tidA + "/sources/sp2/raw"},
			},
			"checks": []map[string]any{{"name": "verify", "status": "passed"}},
			"artifactProofChecked": true, "headPublishedOnRemote": false,
		})
		var v2AOut map[string]any
		_ = json.Unmarshal(wV2A.Body.Bytes(), &v2AOut)
		cidV2A := fmt.Sprint(v2AOut["candidate"].(map[string]any)["id"])

		if wRev := callAs(ckSu, http.MethodPost, "/api/collab/topics/"+tidA+"/reviews", map[string]any{"requestId": "rev-v2-unpub", "candidateId": cidV2A, "decision": "approved"}); wRev.Code != http.StatusUnprocessableEntity {
			t.Fatalf("P1-1 REPRODUCED [limbo/fileunpublished review]: delta patch on unpushed base allowed review! got %d %s", wRev.Code, wRev.Body.String())
		}
		if wAcc := callAs(ckLin, http.MethodPost, "/api/collab/topics/"+tidA+"/accept", map[string]any{"requestId": "acc-v2-unpub", "candidateId": cidV2A, "stage": "business_accepted"}); wAcc.Code != http.StatusUnprocessableEntity {
			t.Fatalf("P1-1 REPRODUCED [limbo/fileunpublished accept]: expected 422, got %d %s", wAcc.Code, wAcc.Body.String())
		}

		// Case B (delta/filelive + filechanged + P2-1 owner consistency):
		// Push V2 -> V3 modifies z-large.dat (+1B delta patch, unpushed H3) -> while V2 live: review 201 + NextOwner MUST be designated signer 林溪 (NOT creator 周悦!) -> withdraw V2 -> accept MUST be 422!
		runGit(workA, "push", "-q", "-u", "origin", "feat/review-deck")
		_ = callAs(ckSu, http.MethodPost, "/api/collab/topics/"+tidA+"/follow-up", map[string]any{
			"requestId": "ret-v2-push", "candidateId": cidV2A, "feedback": "请再调 1 字节",
		})
		_ = os.WriteFile(filepath.Join(workA, "zextra/z-large.dat"), []byte("UNPUSHED_LARGE_V1_12"), 0o644)
		runGit(workA, "add", ".")
		runGit(workA, "commit", "-q", "-m", "v3 +1B on pushed v2")
		h3A := runGit(workA, "rev-parse", "HEAD")

		wV3A := callAs(ckLin, http.MethodPost, "/api/collab/topics/"+tidA+"/loop-events", map[string]any{
			"eventId": "ev-v3-delta", "kind": "outcome", "source": "loop", "status": "review",
			"round": 3, "tool": "codex", "repositoryId": repoA, "repoOrigin": bareA,
			"branch": "feat/review-deck", "baselineCommit": h2A[:8], "headCommit": h3A,
			"ancestorCommits": []string{h3A, h2A, h1A, baseA}, "commitOrRef": h3A[:8], "summary": "V3 增量于已推 V2",
			"files": []map[string]any{
				{"path": "zextra/z-large.dat", "change": "modified", "sizeBytes": 4456450},
				{"path": "changes.patch", "change": "patch", "sizeBytes": 485, "url": "/api/collab/topics/" + tidA + "/sources/sp3/raw"},
			},
			"checks": []map[string]any{{"name": "verify", "status": "passed"}},
			"artifactProofChecked": true, "headPublishedOnRemote": false,
		})
		var v3AOut map[string]any
		_ = json.Unmarshal(wV3A.Body.Bytes(), &v3AOut)
		cidV3A := fmt.Sprint(v3AOut["candidate"].(map[string]any)["id"])

		// While V2 is live on remote, Suning review succeeds (201) -> check P2-1 NextOwner/NextGap MUST be 林溪 (designated signer), NEVER 周悦 (creator)!
		if wRevLive := callAs(ckSu, http.MethodPost, "/api/collab/topics/"+tidA+"/reviews", map[string]any{"requestId": "rev-v3-live", "candidateId": cidV3A, "decision": "approved"}); wRevLive.Code != http.StatusCreated {
			t.Fatalf("P1-1 [filelive review]: expected 201 while V2 base pushed, got %d %s", wRevLive.Code, wRevLive.Body.String())
		}
		wShLive := callAs(ckZhou, http.MethodGet, "/api/collab/topics/"+tidA+"/delivery-sheet", nil)
		var shLive domain.UnifiedDeliverySheet
		_ = json.Unmarshal(wShLive.Body.Bytes(), &shLive)
		if shLive.NextOwner != "林溪" || !strings.Contains(shLive.NextGap, "林溪") || strings.Contains(shLive.NextGap, "周悦") {
			t.Fatalf("P2-1 REPRODUCED [owner-carol/teamself]: designated signer is 林溪, but sheet showed nextOwner=%q nextGap=%q", shLive.NextOwner, shLive.NextGap)
		}

		// Now withdraw V2 branch -> accept MUST return 422 (fileafterreview)!
		runGit(bareA, "branch", "-D", "feat/review-deck")
		runGit(bareA, "prune", "--expire=now")
		if wAccAfter := callAs(ckLin, http.MethodPost, "/api/collab/topics/"+tidA+"/accept", map[string]any{"requestId": "acc-v3-after", "candidateId": cidV3A, "stage": "business_accepted"}); wAccAfter.Code != http.StatusUnprocessableEntity {
			t.Fatalf("P1-1 REPRODUCED [delta/fileafterreview accept]: expected 422 after V2 base branch withdrawn, got %d %s", wAccAfter.Code, wAccAfter.Body.String())
		}
	})
}
