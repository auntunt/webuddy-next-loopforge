package httpapi

import (
	"bytes"
	"context"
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

	"agentflow/internal/domain"
	"agentflow/internal/engine"
	"agentflow/internal/notification"
	"agentflow/internal/repo"
	"agentflow/internal/runtime"
	"agentflow/internal/tracker"
)

type flakyQuestionNotifProvider struct {
	*e2eNotifProvider
	failRemaining atomic.Int32
}

func (p *flakyQuestionNotifProvider) Send(ctx context.Context, botID, secret, targetID, content string) error {
	if p.failRemaining.Add(-1) >= 0 {
		return fmt.Errorf("temporary test outage")
	}
	return p.e2eNotifProvider.Send(ctx, botID, secret, targetID, content)
}

func TestCollabRetest2d838d7eRegressions(t *testing.T) {
	t.Setenv("AGENTFLOW_AUTH_REQUIRED", "1")
	t.Setenv("AGENTFLOW_SESSION_SECRET", "retest-2d838d7e-unit-secret")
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
	baseProvider := &e2eNotifProvider{chats: []domain.BotChat{{ID: "chat-p", Name: "项目P通知群", Type: "group"}}}
	notifProvider := &flakyQuestionNotifProvider{e2eNotifProvider: baseProvider}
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
	drainNotifs := func(tb testing.TB) {
		tb.Helper()
		for i := 0; i < 30; i++ {
			ok, err := notifSvc.ProcessOne(tb.Context())
			if err != nil {
				tb.Fatalf("ProcessOne: %v", err)
			}
			if !ok {
				return
			}
		}
	}

	alice, ckAlice := register("alice-2d8", "甲")
	bob, ckBob := register("bob-2d8", "乙")
	tid := defaultTenantStore.activeTenantForUser(alice.ID, true)
	_ = defaultTenantStore.upsertMember(tid, alice.ID, "owner")
	_ = defaultTenantStore.upsertMember(tid, bob.ID, "member")
	defaultTenantStore.mu.Lock()
	defaultTenantStore.state.UserActiveTenant[alice.ID] = tid
	defaultTenantStore.state.UserActiveTenant[bob.ID] = tid
	defaultTenantStore.mu.Unlock()
	if err := store.PutProject(domain.Project{
		ID: "proj-p", Key: "EXP", Name: "导出项目", OwnerID: alice.ID, DefaultRepositoryID: "repo-p",
		Members: []domain.ProjectMember{{UserID: bob.ID, Role: "writer"}},
	}); err != nil {
		t.Fatalf("PutProject: %v", err)
	}
	mustCall(t, ckAlice, http.MethodPost, "/api/collab/devices/heartbeat", map[string]any{
		"deviceId": "dev_a", "name": "A", "tools": []string{"claude", "codex"},
	}, 200)

	setupDeliveredV1 := func(tb testing.TB, tag, reqTargetEnv string) (string, string) {
		tb.Helper()
		top := mustCall(tb, ckBob, http.MethodPost, "/api/collab/topics", map[string]any{
			"title": tag, "projectId": "proj-p", "docMarkdown": "请导出 result.csv",
		}, 201)
		id := top["id"].(string)
		mustCall(tb, ckAlice, http.MethodPost, "/api/collab/topics/"+id+"/dispatch", map[string]any{
			"requestId": "disp-" + tag, "tool": "codex", "deviceId": "dev_a",
		}, 201)
		cand := map[string]any{
			"requestId": "cand-" + tag, "commitOrRef": "abc1234", "targetEnv": "local_sample",
			"verificationStatus": "passed", "evidenceSummary": "V1 已完成",
		}
		if reqTargetEnv != "" {
			cand["requiredTargetEnv"] = reqTargetEnv
		}
		cr := mustCall(tb, ckAlice, http.MethodPost, "/api/collab/topics/"+id+"/candidates", cand, 201)
		cid := cr["id"].(string)
		return id, cid
	}

	countReceiptsAndCmds := func(tb testing.TB, topicID string) (int, int) {
		tb.Helper()
		entries, err := store.ListCollabEntries(topicID)
		if err != nil {
			tb.Fatalf("ListCollabEntries: %v", err)
		}
		rcpts := 0
		for _, e := range entries {
			if e.Kind == domain.CollabEntryKindAcceptanceReceipt {
				rcpts++
			}
		}
		cmds, err := store.ListCollabCommands(topicID, 100)
		if err != nil {
			tb.Fatalf("ListCollabCommands: %v", err)
		}
		return rcpts, len(cmds)
	}

	t.Run("P0_FollowUpBlockedAfterFinalAcceptWithAndWithoutCandidateID", func(t *testing.T) {
		// 1. Pre-accept follow-up replay stays 200 after accept, while new follow-ups (with/without candidateId) return 409.
		id, cid := setupDeliveredV1(t, "p0-accept-first", "")
		mustCall(t, ckAlice, http.MethodPost, "/api/collab/topics/"+id+"/follow-up", map[string]any{
			"requestId": "pre-fu", "feedback": "先补一行日志",
		}, 201)
		cr2 := mustCall(t, ckAlice, http.MethodPost, "/api/collab/topics/"+id+"/candidates", map[string]any{
			"requestId": "cand-v2", "commitOrRef": "def5678", "targetEnv": "local_sample",
			"verificationStatus": "passed", "evidenceSummary": "V2 已完成",
		}, 201)
		v2ID := cr2["id"].(string)
		// Stale follow-up targeting superseded V1 before V2 is accepted -> 409 candidate_superseded.
		cSup, bSup, _ := callRaw(ckAlice, http.MethodPost, "/api/collab/topics/"+id+"/follow-up", map[string]any{
			"requestId": "fu-old-v1", "candidateId": cid, "feedback": "退回旧版",
		})
		if cSup != 409 || bSup["code"] != "candidate_superseded" {
			t.Fatalf("expected 409 candidate_superseded, got %d %v", cSup, bSup)
		}
		// Final accept V2 by Bob.
		mustCall(t, ckBob, http.MethodPost, "/api/collab/topics/"+id+"/accept", map[string]any{
			"requestId": "acc-v2", "candidateId": v2ID, "stage": "business_accepted",
		}, 201)
		rcptsBefore, cmdsBefore := countReceiptsAndCmds(t, id)

		// With candidateId -> 409 topic_already_resolved.
		c1, b1, r1 := callRaw(ckAlice, http.MethodPost, "/api/collab/topics/"+id+"/follow-up", map[string]any{
			"requestId": "fu-after-with-cid", "candidateId": v2ID, "feedback": "需要增加空表测试",
		})
		if c1 != 409 || b1["code"] != "topic_already_resolved" || b1["accepted"] != true || b1["acceptedBy"] == "" || b1["versionLabel"] != "V2" {
			t.Fatalf("expected 409 topic_already_resolved with metadata, got %d %s", c1, r1)
		}
		// Without candidateId -> 409 topic_already_resolved (no bypass).
		c2, b2, r2 := callRaw(ckAlice, http.MethodPost, "/api/collab/topics/"+id+"/follow-up", map[string]any{
			"requestId": "fu-after-no-cid", "feedback": "不带候选 ID 绕过",
		})
		if c2 != 409 || b2["code"] != "topic_already_resolved" {
			t.Fatalf("expected 409 without candidateId, got %d %s", c2, r2)
		}
		// Replay of earlier pre-accept requestId -> 200 replay:true, no state flip.
		rep := mustCall(t, ckAlice, http.MethodPost, "/api/collab/topics/"+id+"/follow-up", map[string]any{
			"requestId": "pre-fu", "feedback": "先补一行日志",
		}, 200)
		if rep["replay"] != true {
			t.Fatalf("expected replay=true, got %v", rep)
		}
		rcptsAfter, cmdsAfter := countReceiptsAndCmds(t, id)
		if rcptsAfter != rcptsBefore || cmdsAfter != cmdsBefore {
			t.Fatalf("resolved follow-up mutated receipts (%d->%d) or cmds (%d->%d)", rcptsBefore, rcptsAfter, cmdsBefore, cmdsAfter)
		}
		det := mustCall(t, ckBob, http.MethodGet, "/api/collab/topics/"+id, nil, 200)
		if det["topic"].(map[string]any)["status"] != "resolved" || det["linkedIssue"].(map[string]any)["status"] != "done" {
			t.Fatalf("expected resolved/done after rejected follow-ups, got %v", det["topic"])
		}
		// Mark round 1 run done and supersede prior queued command (in real runs V2 lands via loop-events after command ack).
		if run, ok, _ := store.LatestCollabDispatchRun(id); ok {
			run.Status = "done"
			_, _ = store.UpdateCollabDispatchRun(run)
		}
		if cmds, err := store.ListCollabCommands(id, 20); err == nil {
			for _, cm := range cmds {
				if cm.Status == "queued" || cm.Status == "claimed" {
					_ = store.DB.Model(&domain.CollabCommand{}).Where("id = ?", cm.ID).Update("status", "applied").Error
				}
			}
		}
		// Explicit reopen still succeeds.
		mustCall(t, ckAlice, http.MethodPost, "/api/collab/topics/"+id+"/dispatch", map[string]any{
			"requestId": "reopen-explicit", "tool": "codex", "deviceId": "dev_a",
			"intent": "new_round", "reopenReason": "需要增加空表测试",
		}, 201)

		// 2. Follow-first blocks subsequent accept, while a second distinct follow-up on the same returned V1 succeeds (Group 78).
		idF, cidF := setupDeliveredV1(t, "p0-follow-first", "")
		mustCall(t, ckBob, http.MethodPost, "/api/collab/topics/"+idF+"/follow-up", map[string]any{
			"requestId": "fu-b", "candidateId": cidF, "feedback": "请补充边界值校验",
		}, 201)
		cAcc, bAcc, _ := callRaw(ckAlice, http.MethodPost, "/api/collab/topics/"+idF+"/accept", map[string]any{
			"requestId": "acc-after-fu", "candidateId": cidF, "stage": "business_accepted",
		})
		if cAcc != 409 || bAcc["code"] != "candidate_returned" {
			t.Fatalf("expected 409 candidate_returned, got %d %v", cAcc, bAcc)
		}
		// Simulate activeRound advancing to 2 while V1 is still the current returned candidate (before V2 exists).
		topF, okF, _ := store.GetCollabTopic(idF)
		if !okF {
			t.Fatalf("GetCollabTopic missing")
		}
		topF.ActiveRound = 2
		if err := store.SaveCollabTopicMetadata(topF); err != nil {
			t.Fatalf("SaveCollabTopicMetadata: %v", err)
		}
		mustCall(t, ckAlice, http.MethodPost, "/api/collab/topics/"+idF+"/follow-up", map[string]any{
			"requestId": "fu-a", "candidateId": cidF, "expectedRound": 1, "feedback": "需要增加空表测试",
		}, 201)
		// Stale expectedContextVersion is still rejected.
		topF.ContextVersion = 3
		if err := store.SaveCollabTopicMetadata(topF); err != nil {
			t.Fatalf("SaveCollabTopicMetadata: %v", err)
		}
		cStale, bStale, _ := callRaw(ckAlice, http.MethodPost, "/api/collab/topics/"+idF+"/follow-up", map[string]any{
			"requestId": "fu-stale-cv", "candidateId": cidF, "expectedContextVersion": 1, "feedback": "旧版本意见",
		})
		if cStale != 409 || bStale["code"] != "topic_conflict" {
			t.Fatalf("expected 409 topic_conflict, got %d %v", cStale, bStale)
		}

		// 3. Two-stage acceptance allows follow-up while awaiting target env, blocks once final env is accepted.
		id2, cid2 := setupDeliveredV1(t, "p0-two-stage", "production")
		mustCall(t, ckBob, http.MethodPost, "/api/collab/topics/"+id2+"/accept", map[string]any{
			"requestId": "acc-local", "candidateId": cid2, "stage": "business_accepted", "env": "local_sample",
		}, 201)
		mustCall(t, ckAlice, http.MethodPost, "/api/collab/topics/"+id2+"/follow-up", map[string]any{
			"requestId": "fu-mid-stage", "feedback": "生产前补校验",
		}, 201)
		mustCall(t, ckBob, http.MethodPost, "/api/collab/topics/"+id2+"/accept", map[string]any{
			"requestId": "acc-prod", "candidateId": cid2, "stage": "business_accepted", "env": "production",
		}, 201)
		cEnd, bEnd, _ := callRaw(ckAlice, http.MethodPost, "/api/collab/topics/"+id2+"/follow-up", map[string]any{
			"requestId": "fu-post-prod", "feedback": "生产已签收后退回",
		})
		if cEnd != 409 || bEnd["code"] != "topic_already_resolved" {
			t.Fatalf("expected 409 after final stage accept, got %d %v", cEnd, bEnd)
		}

		// 4. 20 concurrent pairs of real /accept vs real /follow-up -> exactly one 201 and one 409 per pair.
		for i := 0; i < 20; i++ {
			idC, cidC := setupDeliveredV1(t, fmt.Sprintf("p0-race-%d", i), "")
			var accCode, fuCode int
			var wg sync.WaitGroup
			ready := make(chan struct{})
			wg.Add(2)
			go func() {
				defer wg.Done()
				<-ready
				accCode, _, _ = callRaw(ckBob, http.MethodPost, "/api/collab/topics/"+idC+"/accept", map[string]any{
					"requestId": fmt.Sprintf("r-acc-%d", i), "candidateId": cidC, "stage": "business_accepted", "expectedRound": 1,
				})
			}()
			go func() {
				defer wg.Done()
				<-ready
				fuCode, _, _ = callRaw(ckAlice, http.MethodPost, "/api/collab/topics/"+idC+"/follow-up", map[string]any{
					"requestId": fmt.Sprintf("r-fu-%d", i), "candidateId": cidC, "parentEntryId": cidC, "feedback": "并发返修",
				})
			}()
			close(ready)
			wg.Wait()
			if !((accCode == 201 && fuCode == 409) || (accCode == 409 && fuCode == 201)) {
				t.Fatalf("pair %d: expected single winner, got accept=%d follow=%d", i, accCode, fuCode)
			}
			rcpts, cmds := countReceiptsAndCmds(t, idC)
			if accCode == 201 && (rcpts != 1 || cmds != 1) {
				t.Fatalf("pair %d: accept won but rcpts=%d cmds=%d", i, rcpts, cmds)
			}
			if fuCode == 201 && (rcpts != 1 || cmds != 2) {
				t.Fatalf("pair %d: follow won but rcpts=%d cmds=%d", i, rcpts, cmds)
			}
		}
	})

	if err := store.SaveNotificationBot(domain.NotificationBot{
		ID: "bot-p", ProjectID: "proj-p", Name: "P-Bot", BotID: "wecom-test", Enabled: true,
		Target: &baseProvider.chats[0], SecretConfigured: true,
	}, "test-only-bot-secret"); err != nil {
		t.Fatalf("SaveNotificationBot: %v", err)
	}

	makeDue := func(tb testing.TB, delivID string, setPending bool) {
		tb.Helper()
		updates := map[string]any{"next_attempt_at": time.Now().UTC().Add(-time.Second)}
		if setPending {
			updates["status"] = "pending"
		}
		if err := store.DB.Model(&domain.NotificationDelivery{}).Where("id = ?", delivID).Updates(updates).Error; err != nil {
			tb.Fatalf("update delivery %s: %v", delivID, err)
		}
	}

	t.Run("P1_StaleQuestionNotificationsSuppressedOnReplyAndRoundAdvance", func(t *testing.T) {
		top := mustCall(t, ckBob, http.MethodPost, "/api/collab/topics", map[string]any{
			"title": "P1-阻塞问题提醒", "projectId": "proj-p", "docMarkdown": "导出报表",
		}, 201)
		id := top["id"].(string)
		mustCall(t, ckAlice, http.MethodPost, "/api/collab/topics/"+id+"/dispatch", map[string]any{
			"requestId": "disp-q", "tool": "codex", "deviceId": "dev_a",
		}, 201)

		// 1. Question fails attempt #1, Bob replies before retry -> delivery cancelled, 0 sent.
		notifProvider.failRemaining.Store(1)
		mustCall(t, ckAlice, http.MethodPost, "/api/collab/topics/"+id+"/loop-events", map[string]any{
			"eventId": "evt-q1", "kind": "question", "deviceId": "dev_a", "round": 1,
			"questionId": "q1", "question": "空结果要保留表头吗？", "assignee": "bob-2d8",
		}, 200)
		deliv1 := domain.CollabNotificationDeliveryID("q:q1", "bot-p")
		drainNotifs(t)
		row1, err := store.NotificationDelivery(deliv1)
		if err != nil || row1.Status != "pending" || row1.Attempts != 1 {
			t.Fatalf("expected q1 pending after 1st failure, got %+v err=%v", row1, err)
		}
		mustCall(t, ckBob, http.MethodPost, "/api/collab/topics/"+id+"/questions/q1/reply", map[string]any{
			"requestId": "rep-q1", "reply": "保留表头",
		}, 201)
		row1, _ = store.NotificationDelivery(deliv1)
		if row1.Status != "cancelled" {
			t.Fatalf("expected q1 cancelled immediately on reply, got %s", row1.Status)
		}
		before := len(baseProvider.snapshot())
		makeDue(t, deliv1, false)
		drainNotifs(t)
		if got := baseProvider.snapshot()[before:]; len(got) != 0 {
			t.Fatalf("expected 0 messages for cancelled q1, got %+v", got)
		}

		// 2. ProcessOne safety net: resetting q1 back to pending still cancels without sending.
		makeDue(t, deliv1, true)
		drainNotifs(t)
		row1, _ = store.NotificationDelivery(deliv1)
		if row1.Status != "cancelled" || len(baseProvider.snapshot()) != before {
			t.Fatalf("ProcessOne safety net failed: status=%s sent=%d", row1.Status, len(baseProvider.snapshot())-before)
		}

		// 3. Control: still-open active-round question retries and sends once with direct link; later reply preserves sent history.
		notifProvider.failRemaining.Store(1)
		mustCall(t, ckAlice, http.MethodPost, "/api/collab/topics/"+id+"/loop-events", map[string]any{
			"eventId": "evt-q2", "kind": "question", "deviceId": "dev_a", "round": 1,
			"questionId": "q2", "question": "是否排除测试账号？", "assignee": "bob-2d8",
		}, 200)
		deliv2 := domain.CollabNotificationDeliveryID("q:q2", "bot-p")
		drainNotifs(t)
		makeDue(t, deliv2, false)
		drainNotifs(t)
		row2, _ := store.NotificationDelivery(deliv2)
		msgs2 := baseProvider.snapshot()[before:]
		if row2.Status != "sent" || row2.Attempts != 2 || len(msgs2) != 1 || !strings.Contains(msgs2[0], "/#collab:"+id) {
			t.Fatalf("expected open q2 retried and sent once, status=%s attempts=%d msgs=%+v", row2.Status, row2.Attempts, msgs2)
		}
		mustCall(t, ckBob, http.MethodPost, "/api/collab/topics/"+id+"/questions/q2/reply", map[string]any{
			"requestId": "rep-q2", "reply": "排除",
		}, 201)
		row2After, _ := store.NotificationDelivery(deliv2)
		if row2After.Status != "sent" {
			t.Fatalf("reply must not overwrite already-sent delivery, got %s", row2After.Status)
		}

		// 4. Older-round open question is cancelled when topic.ActiveRound advances.
		notifProvider.failRemaining.Store(1)
		mustCall(t, ckAlice, http.MethodPost, "/api/collab/topics/"+id+"/loop-events", map[string]any{
			"eventId": "evt-q3", "kind": "question", "deviceId": "dev_a", "round": 1,
			"questionId": "q3", "question": "旧轮次确认", "assignee": "bob-2d8",
		}, 200)
		deliv3 := domain.CollabNotificationDeliveryID("q:q3", "bot-p")
		drainNotifs(t)
		curTop, _, _ := store.GetCollabTopic(id)
		curTop.ActiveRound = 2
		if err := store.SaveCollabTopicMetadata(curTop); err != nil {
			t.Fatalf("SaveCollabTopicMetadata: %v", err)
		}
		before3 := len(baseProvider.snapshot())
		makeDue(t, deliv3, false)
		drainNotifs(t)
		row3, _ := store.NotificationDelivery(deliv3)
		if row3.Status != "cancelled" || len(baseProvider.snapshot()) != before3 {
			t.Fatalf("expected older-round q3 cancelled, status=%s sent=%d", row3.Status, len(baseProvider.snapshot())-before3)
		}

		// 5. Resolved topic cancels pending open question notification.
		notifProvider.failRemaining.Store(1)
		mustCall(t, ckAlice, http.MethodPost, "/api/collab/topics/"+id+"/loop-events", map[string]any{
			"eventId": "evt-q4", "kind": "question", "deviceId": "dev_a", "round": 2,
			"questionId": "q4", "question": "已解决前的确认", "assignee": "bob-2d8",
		}, 200)
		deliv4 := domain.CollabNotificationDeliveryID("q:q4", "bot-p")
		drainNotifs(t)
		curTop.Status = "resolved"
		if err := store.SaveCollabTopicMetadata(curTop); err != nil {
			t.Fatalf("SaveCollabTopicMetadata: %v", err)
		}
		before4 := len(baseProvider.snapshot())
		makeDue(t, deliv4, false)
		drainNotifs(t)
		row4, _ := store.NotificationDelivery(deliv4)
		if row4.Status != "cancelled" || len(baseProvider.snapshot()) != before4 {
			t.Fatalf("expected resolved-topic q4 cancelled, status=%s sent=%d", row4.Status, len(baseProvider.snapshot())-before4)
		}
	})
}
