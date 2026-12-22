package httpapi

import (
	"agentflow/internal/domain"
	"agentflow/internal/engine"
	"agentflow/internal/notification"
	"agentflow/internal/repo"
	"agentflow/internal/runtime"
	"agentflow/internal/tracker"
	"bytes"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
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
