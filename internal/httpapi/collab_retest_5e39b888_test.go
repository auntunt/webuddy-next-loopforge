package httpapi

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"

	"agentflow/internal/domain"
	"agentflow/internal/engine"
	"agentflow/internal/notification"
	"agentflow/internal/repo"
	"agentflow/internal/runtime"
	"agentflow/internal/tracker"
)

func TestCollabRetest5e39b888CancelClosesQuestionsAndStopsStaleReplies(t *testing.T) {
	t.Setenv("AGENTFLOW_AUTH_REQUIRED", "1")
	t.Setenv("AGENTFLOW_SESSION_SECRET", "retest-5e39b888-p02-secret")
	t.Setenv("WEBUDDY_SIGNUP_ENABLED", "1")
	t.Setenv("WEBUDDY_DATA_DIR", t.TempDir())
	t.Setenv("WEBUDDY_TEAM_KB_DIR", t.TempDir())
	t.Setenv("AGENTFLOW_MCP_V2_STORE", filepath.Join(t.TempDir(), "mcp_v2.json"))
	t.Setenv("WEBUDDY_COMPANION_HOME", t.TempDir())

	origTenant := defaultTenantStore
	defaultTenantStore = &tenantStore{path: filepath.Join(t.TempDir(), "tenants.json")}
	t.Cleanup(func() { defaultTenantStore = origTenant })

	origKB := defaultSharedKBStore
	defaultSharedKBStore = &sharedKBStore{path: filepath.Join(t.TempDir(), "shared_kb.json")}
	t.Cleanup(func() { defaultSharedKBStore = origKB })

	origMCP := defaultMCPv2Store
	defaultMCPv2Store = &sharedContextStore{entries: map[string]sharedContextEntry{}}
	t.Cleanup(func() { defaultMCPv2Store = origMCP })

	store, err := repo.OpenTest()
	if err != nil {
		t.Fatalf("OpenTest: %v", err)
	}
	t.Cleanup(func() { store.Close() })

	notifSvc := notification.New(store)
	notifSvc.PublicURL = "https://test.webuddy.local"
	notifProvider := &e2eNotifProvider{chats: []domain.BotChat{{ID: "chat-p", Name: "项目P通知群", Type: "group"}}}
	notifSvc.Provider = notifProvider

	srv := NewWithNotifications(store, engine.New(store, runtime.NewManager(filepath.Join(t.TempDir(), "ws"))), tracker.NewService(), "", "", notifSvc)

	regIdx := 0
	register := func(login, name string) (domain.User, *http.Cookie) {
		regIdx++
		body, _ := json.Marshal(map[string]any{"login": login, "password": "test-password-12345", "name": name})
		req := httptest.NewRequest(http.MethodPost, "http://example.com/api/auth/register", bytes.NewReader(body))
		req.RemoteAddr = fmt.Sprintf("10.98.0.%d:12345", regIdx)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", "http://example.com")
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, req)
		if w.Code != 200 {
			t.Fatalf("register %s: %d %s", login, w.Code, w.Body.String())
		}
		var out struct {
			User domain.User `json:"user"`
		}
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		for _, ck := range w.Result().Cookies() {
			if ck.Name == authCookieName {
				return out.User, ck
			}
		}
		t.Fatalf("missing cookie for %s", login)
		return out.User, nil
	}
	callRaw := func(ck *http.Cookie, method, p string, payload any) (int, map[string]any, string) {
		var rdr *bytes.Reader
		if payload != nil {
			b, _ := json.Marshal(payload)
			rdr = bytes.NewReader(b)
		} else {
			rdr = bytes.NewReader(nil)
		}
		req := httptest.NewRequest(method, "http://example.com"+p, rdr)
		req.Header.Set("Origin", "http://example.com")
		if payload != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		if ck != nil {
			req.AddCookie(ck)
		}
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, req)
		var out map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		return w.Code, out, w.Body.String()
	}
	mustCall := func(tb testing.TB, ck *http.Cookie, method, p string, payload any, want int) map[string]any {
		tb.Helper()
		code, out, raw := callRaw(ck, method, p, payload)
		if want != 0 && code != want {
			tb.Fatalf("%s %s: got %d want %d body=%s", method, p, code, want, raw)
		}
		return out
	}
	claimForTopic := func(tb testing.TB, ck *http.Cookie, devID, topicID string) []map[string]any {
		tb.Helper()
		res := mustCall(tb, ck, http.MethodGet, "/api/collab/commands/claim?deviceId="+url.QueryEscape(devID), nil, 200)
		var out []map[string]any
		if rawList, ok := res["commands"].([]any); ok {
			for _, raw := range rawList {
				cm := raw.(map[string]any)
				if cm["topicId"] == topicID {
					out = append(out, cm)
				}
			}
		}
		return out
	}

	alice, ckAlice := register("alice-5e39", "甲")
	bob, ckBob := register("bob-5e39", "乙")
	tid := defaultTenantStore.activeTenantForUser(alice.ID, true)
	for _, u := range []domain.User{alice, bob} {
		role := "member"
		if u.ID == alice.ID {
			role = "owner"
		}
		_ = defaultTenantStore.upsertMember(tid, u.ID, role)
	}
	defaultTenantStore.mu.Lock()
	for _, u := range []domain.User{alice, bob} {
		defaultTenantStore.state.UserActiveTenant[u.ID] = tid
	}
	defaultTenantStore.mu.Unlock()
	_ = store.PutProject(domain.Project{
		ID: "proj-p", Key: "EXP", Name: "导出项目", OwnerID: alice.ID, DefaultRepositoryID: "repo-p",
		Members: []domain.ProjectMember{{UserID: bob.ID, Role: "writer"}},
	})
	mustCall(t, ckAlice, http.MethodPost, "/api/collab/devices/heartbeat", map[string]any{"deviceId": "dev_a", "name": "设备 A", "tools": []string{"claude", "codex"}}, 200)

	t.Run("CancelClosesQuestionClearsInboxAndBlocksReply", func(t *testing.T) {
		top := mustCall(t, ckAlice, http.MethodPost, "/api/collab/topics", map[string]any{
			"title": "P0-2 取消闭环", "projectId": "proj-p", "docMarkdown": "导出 result.csv",
		}, 201)
		id := top["id"].(string)

		mustCall(t, ckAlice, http.MethodPost, "/api/collab/topics/"+id+"/dispatch", map[string]any{
			"requestId": "req-d1", "tool": "codex", "deviceId": "dev_a",
		}, 201)
		for _, cm := range claimForTopic(t, ckAlice, "dev_a", id) {
			mustCall(t, ckAlice, http.MethodPost, "/api/collab/commands/"+cm["id"].(string)+"/ack", map[string]any{
				"deviceId": "dev_a", "status": "applied", "runId": "loop_1", "leaseId": "l1", "contextVersion": 1,
			}, 200)
		}
		mustCall(t, ckAlice, http.MethodPost, "/api/collab/topics/"+id+"/loop-events", map[string]any{
			"eventId": "ev_q1", "kind": "question", "deviceId": "dev_a", "deviceName": "设备 A",
			"runId": "loop_1", "leaseId": "l1", "round": 1, "tool": "codex", "status": "waiting_human",
			"questionId": "q_1", "question": "空表时需要保留表头吗？",
		}, 200)

		inboxBefore := mustCall(t, ckBob, http.MethodGet, "/api/collab/inbox?projectId=proj-p", nil, 200)
		if rawNeeds, ok := inboxBefore["needsAction"].([]any); !ok || len(rawNeeds) == 0 {
			t.Fatalf("expected needs_reply in inbox before cancel, got %+v", inboxBefore)
		}

		// Local cancel syncs to server.
		mustCall(t, ckAlice, http.MethodPost, "/api/collab/topics/"+id+"/loop-events", map[string]any{
			"eventId": "ev_cancel_1", "kind": "status", "deviceId": "dev_a", "deviceName": "设备 A",
			"runId": "loop_1", "round": 1, "tool": "codex", "status": "cancelled", "reason": "user_cancelled",
		}, 200)
		// Replay idempotency check.
		mustCall(t, ckAlice, http.MethodPost, "/api/collab/topics/"+id+"/loop-events", map[string]any{
			"eventId": "ev_cancel_1", "kind": "status", "deviceId": "dev_a", "deviceName": "设备 A",
			"runId": "loop_1", "round": 1, "tool": "codex", "status": "cancelled", "reason": "user_cancelled",
		}, 200)

		// Detail shows run=cancelled with who cancelled, questions closed, linked issue not blocked.
		det := mustCall(t, ckBob, http.MethodGet, "/api/collab/topics/"+id, nil, 200)
		run := det["latestRun"].(map[string]any)
		if run["status"] != "cancelled" || !strings.Contains(run["summary"].(string), "alice-5e39") {
			t.Fatalf("expected cancelled summary naming actor, got %+v", run)
		}
		for _, rawQ := range det["questions"].([]any) {
			qm := rawQ.(map[string]any)
			if qm["status"] == "open" || qm["status"] == "replied" {
				t.Fatalf("expected question closed after cancel, got %+v", qm)
			}
		}
		if li, ok := det["linkedIssue"].(map[string]any); ok && li["status"] == "blocked" {
			t.Fatalf("linked issue must not remain blocked after cancel: %+v", li)
		}

		// Inbox no longer holds needs_reply for cancelled topic.
		inboxAfter := mustCall(t, ckBob, http.MethodGet, "/api/collab/inbox?projectId=proj-p", nil, 200)
		for _, rawItem := range inboxAfter["needsAction"].([]any) {
			it := rawItem.(map[string]any)
			if it["topicId"] == id && it["category"] == "needs_reply" {
				t.Fatalf("cancelled topic still in inbox needs_reply: %+v", it)
			}
		}

		// Stale browser submits reply -> rejected 409 run_cancelled without enqueueing commands.
		rCode, rBody, rRaw := callRaw(ckBob, http.MethodPost, "/api/collab/topics/"+id+"/questions/q_1/reply", map[string]any{
			"reply": "保留表头", "requestId": "rep-after-cancel",
		})
		if rCode != http.StatusConflict || rBody["code"] != "run_cancelled" {
			t.Fatalf("expected 409 run_cancelled, got %d %s", rCode, rRaw)
		}
		if left := claimForTopic(t, ckAlice, "dev_a", id); len(left) != 0 {
			t.Fatalf("expected 0 queued commands after rejected reply, got %+v", left)
		}

		// Late stale waiting_human event from cancelled run is ignored.
		late := mustCall(t, ckAlice, http.MethodPost, "/api/collab/topics/"+id+"/loop-events", map[string]any{
			"eventId": "ev_late_wh", "kind": "question", "deviceId": "dev_a", "runId": "loop_1",
			"round": 1, "tool": "codex", "status": "waiting_human", "questionId": "q_late", "question": "晚到问题？",
		}, 200)
		if late["ignored"] != true || late["reason"] != "run_cancelled" {
			t.Fatalf("expected late waiting_human ignored as run_cancelled, got %+v", late)
		}

		// Restart after cancel creates round 2 and dispatches cleanly.
		mustCall(t, ckBob, http.MethodPost, "/api/collab/topics/"+id+"/dispatch", map[string]any{
			"requestId": "req-restart", "tool": "codex", "deviceId": "dev_a",
		}, 201)
		det2 := mustCall(t, ckBob, http.MethodGet, "/api/collab/topics/"+id, nil, 200)
		run2 := det2["latestRun"].(map[string]any)
		if int(run2["round"].(float64)) != 2 || run2["status"] != "queued" {
			t.Fatalf("expected restarted round 2 queued, got %+v", run2)
		}
	})

	t.Run("ConcurrentReplyAndCancelDoesNotReopenOrFlipToFailed", func(t *testing.T) {
		top := mustCall(t, ckAlice, http.MethodPost, "/api/collab/topics", map[string]any{
			"title": "P0-2 并发拒单收敛", "projectId": "proj-p", "docMarkdown": "导出 result.csv",
		}, 201)
		id := top["id"].(string)

		mustCall(t, ckAlice, http.MethodPost, "/api/collab/topics/"+id+"/dispatch", map[string]any{
			"requestId": "req-d2", "tool": "codex", "deviceId": "dev_a",
		}, 201)
		for _, cm := range claimForTopic(t, ckAlice, "dev_a", id) {
			mustCall(t, ckAlice, http.MethodPost, "/api/collab/commands/"+cm["id"].(string)+"/ack", map[string]any{
				"deviceId": "dev_a", "status": "applied", "runId": "loop_c", "leaseId": "lc", "contextVersion": 1,
			}, 200)
		}
		mustCall(t, ckAlice, http.MethodPost, "/api/collab/topics/"+id+"/loop-events", map[string]any{
			"eventId": "ev_qc", "kind": "question", "deviceId": "dev_a", "runId": "loop_c",
			"leaseId": "lc", "round": 1, "tool": "codex", "status": "waiting_human",
			"questionId": "q_race", "question": "要保留表头吗？",
		}, 200)

		// Bob replies slightly before cancel reaches the server.
		mustCall(t, ckBob, http.MethodPost, "/api/collab/topics/"+id+"/questions/q_race/reply", map[string]any{
			"reply": "需要保留", "requestId": "rep-race-1",
		}, 201)
		claimed := claimForTopic(t, ckAlice, "dev_a", id)
		if len(claimed) != 1 || claimed[0]["kind"] != "reply" {
			t.Fatalf("expected claimed reply cmd, got %+v", claimed)
		}
		// Meanwhile Alice cancels locally, and Companion rejects the reply command with loop_cancelled.
		mustCall(t, ckAlice, http.MethodPost, "/api/collab/commands/"+claimed[0]["id"].(string)+"/ack", map[string]any{
			"deviceId": "dev_a", "status": "rejected", "runId": "loop_c", "reason": "loop_cancelled: Loop 已取消，请重新开始处理",
		}, 200)

		det := mustCall(t, ckBob, http.MethodGet, "/api/collab/topics/"+id, nil, 200)
		run := det["latestRun"].(map[string]any)
		if run["status"] != "cancelled" {
			t.Fatalf("expected run status cancelled (not failed!), got %+v", run)
		}
		for _, rawQ := range det["questions"].([]any) {
			qm := rawQ.(map[string]any)
			if qm["status"] != "closed" {
				t.Fatalf("terminal cancel reject must close question (never reopen), got %+v", qm)
			}
		}
		if li, ok := det["linkedIssue"].(map[string]any); ok && li["status"] == "blocked" {
			t.Fatalf("linked issue must not be blocked after terminal cancel reject: %+v", li)
		}

		// Restart into round 2, then deliver a stale round-1 loop_cancelled ack -> must NOT cancel round 2.
		mustCall(t, ckBob, http.MethodPost, "/api/collab/topics/"+id+"/dispatch", map[string]any{
			"requestId": "req-r2-after-race", "tool": "codex", "deviceId": "dev_a",
		}, 201)
		staleReply, _ := store.CreateCollabCommand(domain.CollabCommand{
			ID:             "cmd_stale_r1_reply",
			RequestID:      "req_stale_r1_reply",
			TopicID:        id,
			TargetDeviceID: "dev_a",
			TargetRunID:    "run_old_r1",
			TargetRound:    1,
			Kind:           "reply",
			QuestionID:     "q_race",
			Status:         "claimed",
		})
		mustCall(t, ckAlice, http.MethodPost, "/api/collab/commands/"+staleReply.ID+"/ack", map[string]any{
			"deviceId": "dev_a", "status": "rejected", "runId": "loop_c", "reason": "loop_cancelled: Loop 已取消，请重新开始处理",
		}, 200)
		detR2 := mustCall(t, ckBob, http.MethodGet, "/api/collab/topics/"+id, nil, 200)
		runR2 := detR2["latestRun"].(map[string]any)
		if int(runR2["round"].(float64)) != 2 || runR2["status"] != "queued" {
			t.Fatalf("stale round-1 cancel reject must not clobber restarted round 2, got %+v", runR2)
		}
	})
}
