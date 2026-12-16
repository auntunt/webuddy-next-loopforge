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
	"sync"
	"testing"

	"agentflow/internal/domain"
	"agentflow/internal/engine"
	"agentflow/internal/notification"
	"agentflow/internal/repo"
	"agentflow/internal/runtime"
	"agentflow/internal/tracker"
)

func TestCollabRetestD33eee20Regressions(t *testing.T) {
	t.Setenv("AGENTFLOW_AUTH_REQUIRED", "1")
	t.Setenv("AGENTFLOW_SESSION_SECRET", "retest-d33eee20-unit-secret")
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
		req.RemoteAddr = fmt.Sprintf("10.97.0.%d:12345", regIdx)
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
		t.Fatalf("missing auth cookie for %s", login)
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
	drainNotifs := func(tb testing.TB) {
		tb.Helper()
		for i := 0; i < 20; i++ {
			ok, err := notifSvc.ProcessOne(tb.Context())
			if err != nil {
				tb.Fatalf("ProcessOne: %v", err)
			}
			if !ok {
				return
			}
		}
	}

	alice, ckAlice := register("alice-d33", "甲")
	bob, ckBob := register("bob-d33", "乙")
	carol, ckCarol := register("carol-d33", "丙")
	tid := defaultTenantStore.activeTenantForUser(alice.ID, true)
	for _, u := range []domain.User{alice, bob, carol} {
		role := "member"
		if u.ID == alice.ID {
			role = "owner"
		}
		_ = defaultTenantStore.upsertMember(tid, u.ID, role)
	}
	defaultTenantStore.mu.Lock()
	for _, u := range []domain.User{alice, bob, carol} {
		defaultTenantStore.state.UserActiveTenant[u.ID] = tid
	}
	defaultTenantStore.mu.Unlock()
	_ = store.PutProject(domain.Project{
		ID: "proj-p", Key: "EXP", Name: "导出项目", OwnerID: alice.ID, DefaultRepositoryID: "repo-p",
		Members: []domain.ProjectMember{
			{UserID: bob.ID, Role: "writer"},
			{UserID: carol.ID, Role: "writer"},
		},
	})
	mustCall(t, ckAlice, http.MethodPost, "/api/collab/devices/heartbeat", map[string]any{"deviceId": "dev_a", "name": "设备 A", "tools": []string{"claude", "codex"}}, 200)
	_ = ckCarol

	// ---- P0: pending-acceptance dispatch, cross-round accept, atomic resolve, late event & concurrency ----
	t.Run("P0_PendingAcceptanceBlocksDispatchAndCrossRoundAccept", func(t *testing.T) {
		top := mustCall(t, ckBob, http.MethodPost, "/api/collab/topics", map[string]any{
			"title": "P0-待验收隔离", "projectId": "proj-p", "docMarkdown": "导出 result.csv",
		}, 201)
		id := top["id"].(string)
		mustCall(t, ckAlice, http.MethodPost, "/api/collab/topics/"+id+"/dispatch", map[string]any{"requestId": "d1", "tool": "codex", "deviceId": "dev_a"}, 201)
		for _, cm := range claimForTopic(t, ckAlice, "dev_a", id) {
			mustCall(t, ckAlice, http.MethodPost, "/api/collab/commands/"+cm["id"].(string)+"/ack", map[string]any{"deviceId": "dev_a", "status": "applied", "runId": "run1", "leaseId": "l1", "contextVersion": 1}, 200)
		}
		ev1 := mustCall(t, ckAlice, http.MethodPost, "/api/collab/topics/"+id+"/loop-events", map[string]any{
			"eventId": "ev1", "kind": "outcome", "deviceId": "dev_a", "round": 1, "source": "loop", "status": "done",
			"commitOrRef": "aaa111", "targetEnv": "local_sample", "summary": "V1 已就绪",
			"files":  []map[string]any{{"path": "result.csv", "change": "added"}},
			"checks": []map[string]any{{"name": "verify", "status": "passed"}},
		}, 200)
		v1ID := ev1["candidate"].(map[string]any)["id"].(string)

		// Both Alice (device holder) and Bob (browser-only) are blocked on plain POST /dispatch (no sourceRef).
		for name, ck := range map[string]*http.Cookie{"alice": ckAlice, "bob": ckBob} {
			code, body, raw := callRaw(ck, http.MethodPost, "/api/collab/topics/"+id+"/dispatch", map[string]any{"requestId": "dup-" + name, "tool": "codex"})
			if code != 409 || body["code"] != "topic_pending_acceptance" {
				t.Fatalf("%s expected 409 topic_pending_acceptance, got %d %s", name, code, raw)
			}
		}
		if got := claimForTopic(t, ckAlice, "dev_a", id); len(got) != 0 {
			t.Fatalf("expected 0 new commands after blocked dispatch, got %+v", got)
		}

		// Force-restarting to round 2 must block stale acceptance of round-1 V1.
		mustCall(t, ckAlice, http.MethodPost, "/api/collab/topics/"+id+"/dispatch", map[string]any{"requestId": "force-r2", "tool": "codex", "deviceId": "dev_a", "forceRestart": true}, 201)
		for _, cm := range claimForTopic(t, ckAlice, "dev_a", id) {
			mustCall(t, ckAlice, http.MethodPost, "/api/collab/commands/"+cm["id"].(string)+"/ack", map[string]any{"deviceId": "dev_a", "status": "applied", "runId": "run2", "leaseId": "l2", "contextVersion": 1}, 200)
		}
		c1, b1, r1 := callRaw(ckBob, http.MethodPost, "/api/collab/topics/"+id+"/accept", map[string]any{"candidateId": v1ID, "stage": "business_accepted", "requestId": "stale-v1-a", "expectedRound": 1})
		if c1 != 409 || b1["code"] != "round_conflict" {
			t.Fatalf("expected 409 round_conflict for stale V1, got %d %s", c1, r1)
		}
		c2, b2, r2 := callRaw(ckBob, http.MethodPost, "/api/collab/topics/"+id+"/accept", map[string]any{"candidateId": v1ID, "stage": "business_accepted", "requestId": "stale-v1-b"})
		if c2 != 409 || b2["code"] != "candidate_round_superseded" {
			t.Fatalf("expected 409 candidate_round_superseded without expectedRound, got %d %s", c2, r2)
		}
		detMid := mustCall(t, ckAlice, http.MethodGet, "/api/collab/topics/"+id, nil, 200)
		if detMid["topic"].(map[string]any)["status"] == "resolved" {
			t.Fatalf("stale V1 accept must not resolve topic")
		}

		// Deliver V2 in round 2 and accept V2 -> topic atomically resolves without changing updatedAt; issue is done.
		beforeUpdatedAt := detMid["topic"].(map[string]any)["updatedAt"].(string)
		ev2 := mustCall(t, ckAlice, http.MethodPost, "/api/collab/topics/"+id+"/loop-events", map[string]any{
			"eventId": "ev2", "kind": "outcome", "deviceId": "dev_a", "round": 2, "source": "loop", "status": "done",
			"commitOrRef": "bbb222", "targetEnv": "local_sample", "summary": "V2 已就绪",
			"files":  []map[string]any{{"path": "result.csv", "change": "modified"}},
			"checks": []map[string]any{{"name": "verify", "status": "passed"}},
		}, 200)
		v2ID := ev2["candidate"].(map[string]any)["id"].(string)
		mustCall(t, ckBob, http.MethodPost, "/api/collab/topics/"+id+"/accept", map[string]any{"candidateId": v2ID, "stage": "business_accepted", "requestId": "acc-v2", "expectedRound": 2}, 201)

		detDone := mustCall(t, ckAlice, http.MethodGet, "/api/collab/topics/"+id, nil, 200)
		if detDone["topic"].(map[string]any)["status"] != "resolved" {
			t.Fatalf("expected topic atomically resolved on accept, got %v", detDone["topic"].(map[string]any)["status"])
		}
		if detDone["topic"].(map[string]any)["updatedAt"].(string) != beforeUpdatedAt {
			t.Fatalf("accept must preserve updatedAt: before=%s after=%s", beforeUpdatedAt, detDone["topic"].(map[string]any)["updatedAt"])
		}
		if detDone["linkedIssue"].(map[string]any)["status"] != "done" {
			t.Fatalf("expected linkedIssue done, got %v", detDone["linkedIssue"])
		}

		// Repeat accept with new requestId -> 409 candidate_already_accepted; plain dispatch -> 409 topic_already_resolved.
		ca, ba, ra := callRaw(ckAlice, http.MethodPost, "/api/collab/topics/"+id+"/accept", map[string]any{"candidateId": v2ID, "stage": "business_accepted", "requestId": "acc-v2-dup"})
		if ca != 409 || ba["code"] != "candidate_already_accepted" {
			t.Fatalf("expected 409 candidate_already_accepted, got %d %s", ca, ra)
		}
		cd, bd, rd := callRaw(ckAlice, http.MethodPost, "/api/collab/topics/"+id+"/dispatch", map[string]any{"requestId": "after-done", "tool": "codex"})
		if cd != 409 || bd["code"] != "topic_already_resolved" {
			t.Fatalf("expected 409 topic_already_resolved, got %d %s", cd, rd)
		}

		// Late loop-event on resolved topic is ignored and does NOT revert linkedIssue to in_review.
		late := mustCall(t, ckAlice, http.MethodPost, "/api/collab/topics/"+id+"/loop-events", map[string]any{
			"eventId": "ev-late", "kind": "outcome", "deviceId": "dev_a", "round": 2, "source": "loop", "status": "done",
			"commitOrRef": "ccc333", "targetEnv": "local_sample", "summary": "迟到回执",
			"files":  []map[string]any{{"path": "result.csv", "change": "modified"}},
			"checks": []map[string]any{{"name": "verify", "status": "passed"}},
		}, 200)
		if late["ignored"] != true || late["reason"] != "topic_resolved" {
			t.Fatalf("expected late event ignored as topic_resolved, got %+v", late)
		}
		detStill := mustCall(t, ckAlice, http.MethodGet, "/api/collab/topics/"+id, nil, 200)
		if detStill["topic"].(map[string]any)["status"] != "resolved" || detStill["linkedIssue"].(map[string]any)["status"] != "done" {
			t.Fatalf("late event drifted resolved state: topic=%v issue=%v", detStill["topic"].(map[string]any)["status"], detStill["linkedIssue"])
		}

		// Explicit reopen still succeeds and starts round 3.
		mustCall(t, ckAlice, http.MethodPost, "/api/collab/topics/"+id+"/dispatch", map[string]any{
			"requestId": "reopen-r3", "tool": "codex", "deviceId": "dev_a", "intent": "new_round", "reopenReason": "补充汇总列",
		}, 201)
		detR3 := mustCall(t, ckAlice, http.MethodGet, "/api/collab/topics/"+id, nil, 200)
		if detR3["topic"].(map[string]any)["status"] != "active" || int(detR3["topic"].(map[string]any)["activeRound"].(float64)) != 3 {
			t.Fatalf("expected reopened active round 3, got %v / %v", detR3["topic"].(map[string]any)["status"], detR3["topic"].(map[string]any)["activeRound"])
		}
	})

	// ---- P0 concurrency: simultaneous accept vs follow-up yield consistent single winner ----
	t.Run("P0_ConcurrentAcceptVsFollowUp", func(t *testing.T) {
		top := mustCall(t, ckBob, http.MethodPost, "/api/collab/topics", map[string]any{
			"title": "P0-并发签收返修", "projectId": "proj-p", "docMarkdown": "导出 result.csv",
		}, 201)
		id := top["id"].(string)
		mustCall(t, ckAlice, http.MethodPost, "/api/collab/topics/"+id+"/dispatch", map[string]any{"requestId": "cd1", "tool": "codex", "deviceId": "dev_a"}, 201)
		for _, cm := range claimForTopic(t, ckAlice, "dev_a", id) {
			mustCall(t, ckAlice, http.MethodPost, "/api/collab/commands/"+cm["id"].(string)+"/ack", map[string]any{"deviceId": "dev_a", "status": "applied", "runId": "crun1", "leaseId": "cl1", "contextVersion": 1}, 200)
		}
		ev := mustCall(t, ckAlice, http.MethodPost, "/api/collab/topics/"+id+"/loop-events", map[string]any{
			"eventId": "cev1", "kind": "outcome", "deviceId": "dev_a", "round": 1, "source": "loop", "status": "done",
			"commitOrRef": "ddd111", "targetEnv": "local_sample", "summary": "V1",
			"files":  []map[string]any{{"path": "result.csv", "change": "added"}},
			"checks": []map[string]any{{"name": "verify", "status": "passed"}},
		}, 200)
		cid := ev["candidate"].(map[string]any)["id"].(string)

		var wg sync.WaitGroup
		wg.Add(2)
		var accCode, folCode int
		go func() {
			defer wg.Done()
			accCode, _, _ = callRaw(ckBob, http.MethodPost, "/api/collab/topics/"+id+"/accept", map[string]any{
				"candidateId": cid, "stage": "business_accepted", "requestId": "c-acc", "expectedRound": 1,
			})
		}()
		go func() {
			defer wg.Done()
			folCode, _, _ = callRaw(ckAlice, http.MethodPost, "/api/collab/topics/"+id+"/dispatch", map[string]any{
				"requestId": "c-force", "tool": "codex", "deviceId": "dev_a", "forceRestart": true,
			})
		}()
		wg.Wait()
		if accCode == 201 && folCode == 201 {
			t.Fatalf("accept and force-restart dispatch must NOT both succeed")
		}
		if accCode != 201 && folCode != 201 {
			t.Fatalf("at least one must succeed: acc=%d fol=%d", accCode, folCode)
		}
	})

	// Enable project notification bot for P1 & P2 tests.
	if err := store.SaveNotificationBot(domain.NotificationBot{
		ID: "bot-p", ProjectID: "proj-p", Name: "P-Bot", BotID: "wecom-test", Enabled: true,
		Target: &notifProvider.chats[0], SecretConfigured: true,
	}, "test-only-bot-secret"); err != nil {
		t.Fatalf("SaveNotificationBot: %v", err)
	}

	// ---- P1: stale takeover notifications cancelled on reassign, accept, and direct dispatch ----
	t.Run("P1_StaleTakeoverNotificationsSuppressedOnReassignAndAccept", func(t *testing.T) {
		// Reassign Alice -> Carol before drain.
		t1 := mustCall(t, ckBob, http.MethodPost, "/api/collab/topics", map[string]any{"title": "P1-改派", "projectId": "proj-p", "docMarkdown": "汇总"}, 201)
		id1 := t1["id"].(string)
		rA := mustCall(t, ckBob, http.MethodPost, "/api/collab/topics/"+id1+"/request-takeover", map[string]any{
			"requestId": "rt-a", "assigneeUserId": alice.ID, "privateNote": "SECRET_A",
		}, 201)
		reqAID := rA["takeoverRequest"].(map[string]any)["id"].(string)
		mustCall(t, ckBob, http.MethodPost, "/api/collab/topics/"+id1+"/request-takeover", map[string]any{
			"requestId": "rt-c", "assigneeUserId": carol.ID,
		}, 201)
		before := len(notifProvider.snapshot())
		drainNotifs(t)
		msgs := notifProvider.snapshot()[before:]
		if len(msgs) != 1 || !strings.Contains(msgs[0], "carol-d33") || strings.Contains(msgs[0], "alice-d33") || strings.Contains(msgs[0], "SECRET_A") || !strings.Contains(msgs[0], "/#collab:"+id1) {
			t.Fatalf("unexpected reassigned messages: %+v", msgs)
		}
		rowA, err := store.NotificationDelivery(domain.CollabNotificationDeliveryID("takeover:"+reqAID, "bot-p"))
		if err != nil || rowA.Status != "cancelled" {
			t.Fatalf("expected Alice delivery cancelled, got %+v err=%v", rowA, err)
		}

		// Accept by Alice before drain -> 0 messages sent.
		t2 := mustCall(t, ckBob, http.MethodPost, "/api/collab/topics", map[string]any{"title": "P1-已接手", "projectId": "proj-p", "docMarkdown": "汇总"}, 201)
		id2 := t2["id"].(string)
		r2 := mustCall(t, ckBob, http.MethodPost, "/api/collab/topics/"+id2+"/request-takeover", map[string]any{
			"requestId": "rt-acc-a", "assigneeUserId": alice.ID,
		}, 201)
		req2ID := r2["takeoverRequest"].(map[string]any)["id"].(string)
		mustCall(t, ckAlice, http.MethodPost, "/api/collab/topics/"+id2+"/accept-takeover", map[string]any{
			"requestId": "at-acc-a", "tool": "codex",
		}, 201)
		before2 := len(notifProvider.snapshot())
		drainNotifs(t)
		if got := notifProvider.snapshot()[before2:]; len(got) != 0 {
			t.Fatalf("expected 0 messages after accept, got %+v", got)
		}

		// Service.ProcessOne safety net: even if manually set back to pending, ProcessOne cancels it without sending.
		deliv2ID := domain.CollabNotificationDeliveryID("takeover:"+req2ID, "bot-p")
		if err := store.DB.Model(&domain.NotificationDelivery{}).Where("id = ?", deliv2ID).Update("status", "pending").Error; err != nil {
			t.Fatalf("reset status: %v", err)
		}
		before3 := len(notifProvider.snapshot())
		drainNotifs(t)
		if got := notifProvider.snapshot()[before3:]; len(got) != 0 {
			t.Fatalf("ProcessOne safety net failed, sent %+v", got)
		}
		row2, _ := store.NotificationDelivery(deliv2ID)
		if row2.Status != "cancelled" {
			t.Fatalf("expected cancelled by ProcessOne safety net, got %s", row2.Status)
		}

		// Direct dispatch closing an open takeover also cancels its pending alert.
		t3 := mustCall(t, ckBob, http.MethodPost, "/api/collab/topics", map[string]any{"title": "P1-直派接管", "projectId": "proj-p", "docMarkdown": "汇总"}, 201)
		id3 := t3["id"].(string)
		mustCall(t, ckBob, http.MethodPost, "/api/collab/topics/"+id3+"/request-takeover", map[string]any{
			"requestId": "rt-disp-a", "assigneeUserId": alice.ID,
		}, 201)
		mustCall(t, ckAlice, http.MethodPost, "/api/collab/topics/"+id3+"/dispatch", map[string]any{
			"requestId": "dp-close-a", "tool": "codex", "deviceId": "dev_a",
		}, 201)
		before4 := len(notifProvider.snapshot())
		drainNotifs(t)
		if got := notifProvider.snapshot()[before4:]; len(got) != 0 {
			t.Fatalf("expected 0 messages after dispatch closed takeover, got %+v", got)
		}
	})

	// ---- P2: takeoverNotificationSummary reads exact delivery ID regardless of 100+ newer notifications ----
	t.Run("P2_TakeoverNotificationSummaryIgnoresProjectPagination", func(t *testing.T) {
		top := mustCall(t, ckBob, http.MethodPost, "/api/collab/topics", map[string]any{"title": "P2-首条通知", "projectId": "proj-p", "docMarkdown": "汇总"}, 201)
		id := top["id"].(string)
		mustCall(t, ckBob, http.MethodPost, "/api/collab/topics/"+id+"/request-takeover", map[string]any{
			"requestId": "p2-first", "assigneeUserId": alice.ID,
		}, 201)
		drainNotifs(t)
		getMode := func() string {
			det := mustCall(t, ckBob, http.MethodGet, "/api/collab/topics/"+id, nil, 200)
			return det["takeoverNotification"].(map[string]any)["mode"].(string)
		}
		if m := getMode(); m != "sent" {
			t.Fatalf("expected initial sent, got %s", m)
		}
		for i := 1; i <= 101; i++ {
			other := mustCall(t, ckBob, http.MethodPost, "/api/collab/topics", map[string]any{
				"title": fmt.Sprintf("P2-后续-%d", i), "projectId": "proj-p", "docMarkdown": "汇总",
			}, 201)
			mustCall(t, ckBob, http.MethodPost, "/api/collab/topics/"+other["id"].(string)+"/request-takeover", map[string]any{
				"requestId": fmt.Sprintf("p2-later-%d", i), "assigneeUserId": carol.ID,
			}, 201)
			if i == 99 || i == 100 || i == 101 {
				if m := getMode(); m != "sent" {
					t.Fatalf("after %d newer notifications, expected sent, got %s", i, m)
				}
			}
		}
		list, err := store.NotificationDeliveries("proj-p")
		if err != nil || len(list) != 100 {
			t.Fatalf("expected paginated NotificationDeliveries length 100, got %d err=%v", len(list), err)
		}
	})
}
