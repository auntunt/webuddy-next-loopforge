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

func TestCollabRetest9a844ca7Regressions(t *testing.T) {
	t.Setenv("AGENTFLOW_AUTH_REQUIRED", "1")
	t.Setenv("AGENTFLOW_SESSION_SECRET", "retest-9a844ca7-unit-secret")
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
		req.RemoteAddr = fmt.Sprintf("10.96.0.%d:12345", regIdx)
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
	cmdBasePrompt := func(cm map[string]any) string {
		var m map[string]any
		if s, _ := cm["metaJson"].(string); s != "" {
			_ = json.Unmarshal([]byte(s), &m)
		}
		bp, _ := m["basePromptMarkdown"].(string)
		return bp
	}

	alice, ckAlice := register("alice", "甲")
	bob, ckBob := register("bob", "乙")
	carol, ckCarol := register("carol", "丙")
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
	mustCall(t, ckCarol, http.MethodPost, "/api/collab/devices/heartbeat", map[string]any{"deviceId": "dev_c", "name": "设备 C", "tools": []string{"claude", "codex"}}, 200)

	// ---- P0-1: Reopen & follow-up modification requirements survive blocking-question replies & handoff ----
	t.Run("P0_01_ReopenAndFollowUpSurviveReplyAndHandoff", func(t *testing.T) {
		// Case A: Reopen R2 -> question -> reply -> claimed reply basePromptMarkdown retains reopen filter AND reply.
		top := mustCall(t, ckAlice, http.MethodPost, "/api/collab/topics", map[string]any{
			"title": "P0-1-重开答复", "projectId": "proj-p", "docMarkdown": "导出订单，生成 result.csv",
		}, 201)
		id := top["id"].(string)
		mustCall(t, ckAlice, http.MethodPost, "/api/collab/topics/"+id+"/dispatch", map[string]any{"requestId": "r1", "tool": "codex", "deviceId": "dev_a"}, 201)
		for _, cm := range claimForTopic(t, ckAlice, "dev_a", id) {
			mustCall(t, ckAlice, http.MethodPost, "/api/collab/commands/"+cm["id"].(string)+"/ack", map[string]any{"deviceId": "dev_a", "status": "applied", "runId": "run1", "leaseId": "l1", "contextVersion": 1}, 200)
		}
		mustCall(t, ckAlice, http.MethodPost, "/api/collab/topics/"+id+"/loop-events", map[string]any{
			"eventId": "ev1", "kind": "outcome", "deviceId": "dev_a", "round": 1, "source": "loop", "status": "done", "contextVersion": 1,
			"commitOrRef": "c1", "files": []map[string]any{{"path": "result.csv", "change": "added"}}, "checks": []map[string]any{{"name": "ok", "status": "passed"}},
		}, 200)
		sh1 := mustCall(t, ckAlice, http.MethodGet, "/api/collab/topics/"+id+"/delivery-sheet", nil, 200)
		mustCall(t, ckBob, http.MethodPost, "/api/collab/topics/"+id+"/accept", map[string]any{"candidateId": sh1["currentCandidate"].(map[string]any)["id"], "stage": "business_accepted", "requestId": "acc1"}, 201)
		mustCall(t, ckBob, http.MethodPut, "/api/collab/topics/"+id, map[string]any{"status": "resolved"}, 200)

		mustCall(t, ckAlice, http.MethodPost, "/api/collab/topics/"+id+"/dispatch", map[string]any{
			"requestId": "r2", "tool": "codex", "deviceId": "dev_a", "intent": "new_round", "reopenReason": "修改筛选条件，改为仅已核验，原有列不变。",
		}, 201)
		for _, cm := range claimForTopic(t, ckAlice, "dev_a", id) {
			mustCall(t, ckAlice, http.MethodPost, "/api/collab/commands/"+cm["id"].(string)+"/ack", map[string]any{"deviceId": "dev_a", "status": "applied", "runId": "run2", "leaseId": "l2", "contextVersion": 2}, 200)
		}
		mustCall(t, ckAlice, http.MethodPost, "/api/collab/topics/"+id+"/loop-events", map[string]any{
			"eventId": "evq2", "kind": "question", "deviceId": "dev_a", "round": 2, "status": "waiting_human",
			"questionId": "q_r2", "question": "空记录时需要保留首行吗？",
		}, 200)
		repRes := mustCall(t, ckBob, http.MethodPost, "/api/collab/topics/"+id+"/questions/q_r2/reply", map[string]any{
			"requestId": "rep_r2", "reply": "请保留表头。",
		}, 201)
		if bp := cmdBasePrompt(repRes["command"].(map[string]any)); !strings.Contains(bp, "仅已核验") || !strings.Contains(bp, "请保留表头") {
			t.Fatalf("reply command basePrompt missing reopen or reply before claim: %q", bp)
		}
		claimedRep := claimForTopic(t, ckAlice, "dev_a", id)
		if len(claimedRep) != 1 || claimedRep[0]["kind"] != "reply" {
			t.Fatalf("expected 1 reply command on claim, got %+v", claimedRep)
		}
		if bp := cmdBasePrompt(claimedRep[0]); !strings.Contains(bp, "仅已核验") || !strings.Contains(bp, "请保留表头") {
			t.Fatalf("reply command basePrompt lost reopen or reply on claim: %q", bp)
		}
		mustCall(t, ckAlice, http.MethodPost, "/api/collab/commands/"+claimedRep[0]["id"].(string)+"/ack", map[string]any{
			"deviceId": "dev_a", "status": "applied", "runId": "run2", "leaseId": "l2", "contextVersion": 2,
		}, 200)

		// Accept V2 and reopen R3 -> R2's reopen reason and R2's single-task reply must NOT leak into R3.
		mustCall(t, ckAlice, http.MethodPost, "/api/collab/topics/"+id+"/loop-events", map[string]any{
			"eventId": "ev2", "kind": "outcome", "deviceId": "dev_a", "round": 2, "source": "loop", "status": "done", "contextVersion": 2,
			"commitOrRef": "c2", "files": []map[string]any{{"path": "result.csv", "change": "modified"}}, "checks": []map[string]any{{"name": "ok", "status": "passed"}},
		}, 200)
		sh2 := mustCall(t, ckAlice, http.MethodGet, "/api/collab/topics/"+id+"/delivery-sheet", nil, 200)
		mustCall(t, ckBob, http.MethodPost, "/api/collab/topics/"+id+"/accept", map[string]any{"candidateId": sh2["currentCandidate"].(map[string]any)["id"], "stage": "business_accepted", "requestId": "acc2"}, 201)
		mustCall(t, ckBob, http.MethodPut, "/api/collab/topics/"+id, map[string]any{"status": "resolved"}, 200)
		mustCall(t, ckAlice, http.MethodPost, "/api/collab/topics/"+id+"/dispatch", map[string]any{
			"requestId": "r3", "tool": "codex", "deviceId": "dev_a", "intent": "new_round", "reopenReason": "第三轮改为仅交付 JSON。",
		}, 201)
		r3Cmds := claimForTopic(t, ckAlice, "dev_a", id)
		if len(r3Cmds) != 1 {
			t.Fatalf("expected 1 r3 start, got %d", len(r3Cmds))
		}
		if p3 := r3Cmds[0]["payloadMarkdown"].(string); !strings.Contains(p3, "仅交付 JSON") || strings.Contains(p3, "仅已核验") || strings.Contains(p3, "请保留表头") {
			t.Fatalf("R3 leaked prior accepted cycle instructions/reply: %q", p3)
		}

		// Case B: V1 returned via follow-up -> question -> reply -> handoff to dev_c -> dev_c retains follow-up AND reply.
		topB := mustCall(t, ckAlice, http.MethodPost, "/api/collab/topics", map[string]any{
			"title": "P0-1-退回换机", "projectId": "proj-p", "docMarkdown": "导出订单，生成 result.csv",
		}, 201)
		idB := topB["id"].(string)
		mustCall(t, ckAlice, http.MethodPost, "/api/collab/topics/"+idB+"/dispatch", map[string]any{"requestId": "br1", "tool": "codex", "deviceId": "dev_a"}, 201)
		for _, cm := range claimForTopic(t, ckAlice, "dev_a", idB) {
			mustCall(t, ckAlice, http.MethodPost, "/api/collab/commands/"+cm["id"].(string)+"/ack", map[string]any{"deviceId": "dev_a", "status": "applied", "runId": "brun1", "leaseId": "bl1", "contextVersion": 1}, 200)
		}
		mustCall(t, ckAlice, http.MethodPost, "/api/collab/topics/"+idB+"/loop-events", map[string]any{
			"eventId": "bev1", "kind": "outcome", "deviceId": "dev_a", "round": 1, "source": "loop", "status": "done", "contextVersion": 1,
			"commitOrRef": "bc1", "files": []map[string]any{{"path": "result.csv", "change": "added"}}, "checks": []map[string]any{{"name": "ok", "status": "passed"}},
		}, 200)
		shB := mustCall(t, ckAlice, http.MethodGet, "/api/collab/topics/"+idB+"/delivery-sheet", nil, 200)
		mustCall(t, ckBob, http.MethodPost, "/api/collab/topics/"+idB+"/follow-up", map[string]any{
			"candidateId": shB["currentCandidate"].(map[string]any)["id"], "feedback": "修改筛选条件，改为仅已核验，原有列不变。", "requestId": "bfu1",
		}, 201)
		for _, cm := range claimForTopic(t, ckAlice, "dev_a", idB) {
			mustCall(t, ckAlice, http.MethodPost, "/api/collab/commands/"+cm["id"].(string)+"/ack", map[string]any{"deviceId": "dev_a", "status": "applied", "runId": "brun2", "leaseId": "bl2", "contextVersion": 1}, 200)
		}
		mustCall(t, ckAlice, http.MethodPost, "/api/collab/topics/"+idB+"/loop-events", map[string]any{
			"eventId": "bevq", "kind": "question", "deviceId": "dev_a", "round": 2, "status": "waiting_human",
			"questionId": "bq_r2", "question": "空记录时需要保留首行吗？",
		}, 200)
		mustCall(t, ckBob, http.MethodPost, "/api/collab/topics/"+idB+"/questions/bq_r2/reply", map[string]any{
			"requestId": "brep", "reply": "请保留表头。",
		}, 201)
		mustCall(t, ckAlice, http.MethodPost, "/api/collab/topics/"+idB+"/handoff", map[string]any{
			"targetDeviceId": "dev_c", "reason": "转交 C",
		}, 200)
		cCmds := claimForTopic(t, ckCarol, "dev_c", idB)
		var cReply map[string]any
		for _, cm := range cCmds {
			if cm["kind"] == "reply" {
				cReply = cm
			}
		}
		if cReply == nil {
			t.Fatalf("expected dev_c to claim reply after handoff, got %+v", cCmds)
		}
		if bp := cmdBasePrompt(cReply); !strings.Contains(bp, "仅已核验") || !strings.Contains(bp, "请保留表头") {
			t.Fatalf("handoff reply lost follow-up feedback or reply: %q", bp)
		}
	})

	// ---- P0-2: Direct/stale POST /dispatch blocked while waiting_human without superseding question ----
	t.Run("P0_02_DispatchBlockedWhileWaitingHuman", func(t *testing.T) {
		top := mustCall(t, ckAlice, http.MethodPost, "/api/collab/topics", map[string]any{
			"title": "P0-2-等答复拦截", "projectId": "proj-p", "docMarkdown": "导出 JSON",
		}, 201)
		id := top["id"].(string)
		mustCall(t, ckAlice, http.MethodPost, "/api/collab/topics/"+id+"/dispatch", map[string]any{"requestId": "w1", "tool": "codex", "deviceId": "dev_a"}, 201)
		for _, cm := range claimForTopic(t, ckAlice, "dev_a", id) {
			mustCall(t, ckAlice, http.MethodPost, "/api/collab/commands/"+cm["id"].(string)+"/ack", map[string]any{"deviceId": "dev_a", "status": "applied", "runId": "wrun1", "leaseId": "wl1", "contextVersion": 1}, 200)
		}
		mustCall(t, ckAlice, http.MethodPost, "/api/collab/topics/"+id+"/loop-events", map[string]any{
			"eventId": "wevq", "kind": "question", "deviceId": "dev_a", "round": 1, "status": "waiting_human",
			"questionId": "wq1", "question": "请确认是否调整目标",
		}, 200)

		code, body, raw := callRaw(ckBob, http.MethodPost, "/api/collab/topics/"+id+"/dispatch", map[string]any{"requestId": "w_stale", "tool": "codex"})
		if code != 409 || body["code"] != "topic_waiting_human" {
			t.Fatalf("expected 409 topic_waiting_human without sourceRef, got %d %s", code, raw)
		}
		det := mustCall(t, ckAlice, http.MethodGet, "/api/collab/topics/"+id, nil, 200)
		if int(det["topic"].(map[string]any)["activeRound"].(float64)) != 1 {
			t.Fatalf("round must stay 1, got %v", det["topic"].(map[string]any)["activeRound"])
		}
		qs := det["questions"].([]any)
		if len(qs) != 1 || qs[0].(map[string]any)["status"] != "open" {
			t.Fatalf("question must remain open, got %+v", qs)
		}
		if got := claimForTopic(t, ckAlice, "dev_a", id); len(got) != 0 {
			t.Fatalf("expected 0 new commands on dev_a, got %+v", got)
		}

		// Stale expectedRound returns 409 round_conflict.
		rcCode, rcBody, rcRaw := callRaw(ckBob, http.MethodPost, "/api/collab/topics/"+id+"/dispatch", map[string]any{"requestId": "w_rc", "tool": "codex", "expectedRound": 9})
		if rcCode != 409 || rcBody["code"] != "round_conflict" {
			t.Fatalf("expected 409 round_conflict, got %d %s", rcCode, rcRaw)
		}
	})

	// ---- P0-3: accept-takeover checks expectedContextVersion and supports atomic docMarkdown update ----
	t.Run("P0_03_AcceptTakeoverVersionAndAtomicEdit", func(t *testing.T) {
		top := mustCall(t, ckBob, http.MethodPost, "/api/collab/topics", map[string]any{
			"title": "P0-3-接手版本", "projectId": "proj-p", "docMarkdown": "旧稿正文",
		}, 201)
		id := top["id"].(string)
		mustCall(t, ckBob, http.MethodPost, "/api/collab/topics/"+id+"/request-takeover", map[string]any{
			"requestId": "to-p03", "assigneeUserId": alice.ID,
		}, 201)
		// Concurrent update bumps contextVersion to 2.
		upd := mustCall(t, ckBob, http.MethodPut, "/api/collab/topics/"+id, map[string]any{"docMarkdown": "乙更新后的正文"}, 200)
		newCV := int(upd["contextVersion"].(float64))

		// Stale accept-takeover returns 409 topic_conflict with 0 commands and takeover still open.
		cCode, cBody, cRaw := callRaw(ckAlice, http.MethodPost, "/api/collab/topics/"+id+"/accept-takeover", map[string]any{
			"requestId": "at-stale", "expectedContextVersion": 1, "docMarkdown": "甲基于旧稿的修改",
		})
		if cCode != 409 || cBody["code"] != "topic_conflict" {
			t.Fatalf("expected 409 topic_conflict, got %d %s", cCode, cRaw)
		}
		if got := claimForTopic(t, ckAlice, "dev_a", id); len(got) != 0 {
			t.Fatalf("stale accept must not queue command")
		}

		// Matching version with inline docMarkdown saves atomically and injects into claimed start command.
		mustCall(t, ckAlice, http.MethodPost, "/api/collab/topics/"+id+"/accept-takeover", map[string]any{
			"requestId": "at-ok", "expectedContextVersion": newCV, "docMarkdown": "甲补充空表测试正文",
		}, 201)
		cmds := claimForTopic(t, ckAlice, "dev_a", id)
		if len(cmds) != 1 || !strings.Contains(cmds[0]["payloadMarkdown"].(string), "甲补充空表测试正文") {
			t.Fatalf("expected atomic docMarkdown in claimed start, got %+v", cmds)
		}
	})

	// ---- P1-4: Stale/direct POST /dispatch enforces open takeover explicit tool ----
	t.Run("P1_04_DispatchEnforcesExplicitTakeoverTool", func(t *testing.T) {
		top := mustCall(t, ckBob, http.MethodPost, "/api/collab/topics", map[string]any{
			"title": "P1-4-工具一致", "projectId": "proj-p", "docMarkdown": "导出",
		}, 201)
		id := top["id"].(string)
		mustCall(t, ckBob, http.MethodPost, "/api/collab/topics/"+id+"/request-takeover", map[string]any{
			"requestId": "to-p14", "assigneeUserId": alice.ID, "requestedTool": "codex", "toolExplicit": true,
		}, 201)
		code, body, raw := callRaw(ckAlice, http.MethodPost, "/api/collab/topics/"+id+"/dispatch", map[string]any{
			"requestId": "dp-sw-1", "tool": "claude",
		})
		if code != 409 || body["code"] != "tool_switch_confirmation_required" {
			t.Fatalf("expected 409 tool_switch_confirmation_required, got %d %s", code, raw)
		}
		if got := claimForTopic(t, ckAlice, "dev_a", id); len(got) != 0 {
			t.Fatalf("blocked dispatch must queue 0 commands")
		}
		mustCall(t, ckAlice, http.MethodPost, "/api/collab/topics/"+id+"/dispatch", map[string]any{
			"requestId": "dp-sw-2", "tool": "claude", "confirmToolSwitch": true,
		}, 201)
		cmds := claimForTopic(t, ckAlice, "dev_a", id)
		if len(cmds) != 1 || cmds[0]["tool"] != "claude" {
			t.Fatalf("expected claude after explicit confirm, got %+v", cmds)
		}

		// Empty tool on /dispatch inherits explicit codex.
		top2 := mustCall(t, ckBob, http.MethodPost, "/api/collab/topics", map[string]any{
			"title": "P1-4-继承", "projectId": "proj-p", "docMarkdown": "导出",
		}, 201)
		id2 := top2["id"].(string)
		mustCall(t, ckBob, http.MethodPost, "/api/collab/topics/"+id2+"/request-takeover", map[string]any{
			"requestId": "to-p14-2", "assigneeUserId": alice.ID, "requestedTool": "codex", "toolExplicit": true,
		}, 201)
		mustCall(t, ckAlice, http.MethodPost, "/api/collab/topics/"+id2+"/dispatch", map[string]any{
			"requestId": "dp-inh", "tool": "",
		}, 201)
		cmds2 := claimForTopic(t, ckAlice, "dev_a", id2)
		if len(cmds2) != 1 || cmds2[0]["tool"] != "codex" {
			t.Fatalf("expected inherited codex, got %+v", cmds2)
		}
	})

	// ---- P1-5: Duty-pool private note hidden from unclaimed writers before AND from non-acceptors after ----
	t.Run("P1_05_TeamDutyPrivateNoteVisibility", func(t *testing.T) {
		secret := "DUTY_POOL_SECRET_9A"
		top := mustCall(t, ckBob, http.MethodPost, "/api/collab/topics", map[string]any{
			"title": "P1-5-值班留言", "projectId": "proj-p", "docMarkdown": "导出",
		}, 201)
		id := top["id"].(string)
		mustCall(t, ckBob, http.MethodPost, "/api/collab/topics/"+id+"/request-takeover", map[string]any{
			"requestId": "to-p15", "assigneeUserId": 0, "openToTeam": true, "taskRequirement": "仅已核验", "privateNote": secret,
		}, 201)
		_, _, rawB := callRaw(ckBob, http.MethodGet, "/api/collab/topics/"+id, nil)
		_, _, rawA := callRaw(ckAlice, http.MethodGet, "/api/collab/topics/"+id, nil)
		_, _, rawC := callRaw(ckCarol, http.MethodGet, "/api/collab/topics/"+id, nil)
		if !strings.Contains(rawB, secret) {
			t.Fatalf("sender bob must see own duty-pool privateNote")
		}
		if strings.Contains(rawA, secret) || strings.Contains(rawC, secret) {
			t.Fatalf("unclaimed writers must NOT see duty-pool privateNote before accept")
		}

		// Alice accepts -> Bob and Alice see it; Carol does NOT; AI payload does NOT.
		mustCall(t, ckAlice, http.MethodPost, "/api/collab/topics/"+id+"/accept-takeover", map[string]any{
			"requestId": "at-p15", "tool": "codex",
		}, 201)
		_, _, rawBAfter := callRaw(ckBob, http.MethodGet, "/api/collab/topics/"+id, nil)
		_, _, rawAAfter := callRaw(ckAlice, http.MethodGet, "/api/collab/topics/"+id, nil)
		_, _, rawCAfter := callRaw(ckCarol, http.MethodGet, "/api/collab/topics/"+id, nil)
		if !strings.Contains(rawBAfter, secret) || !strings.Contains(rawAAfter, secret) {
			t.Fatalf("sender bob and acceptor alice must see privateNote after accept")
		}
		if strings.Contains(rawCAfter, secret) {
			t.Fatalf("non-acceptor carol must NOT see privateNote after accept: %s", rawCAfter)
		}
		for _, cm := range claimForTopic(t, ckAlice, "dev_a", id) {
			if strings.Contains(cm["payloadMarkdown"].(string), secret) {
				t.Fatalf("privateNote leaked to AI payload")
			}
		}
	})

	// ---- OBS-62: Takeover notification enqueued, deduplicated, never leaks privateNote, reports status ----
	t.Run("OBS_62_TakeoverNotificationEnqueuedAndRedacted", func(t *testing.T) {
		if err := store.SaveNotificationBot(domain.NotificationBot{
			ID: "bot-p", ProjectID: "proj-p", Name: "P-Bot", BotID: "wecom-test", Enabled: true,
			Target: &notifProvider.chats[0], SecretConfigured: true,
		}, "test-only-bot-secret"); err != nil {
			t.Fatalf("SaveNotificationBot: %v", err)
		}
		top := mustCall(t, ckBob, http.MethodPost, "/api/collab/topics", map[string]any{
			"title": "OBS-62-接手通知", "projectId": "proj-p", "docMarkdown": "汇总周报",
		}, 201)
		id := top["id"].(string)
		res := mustCall(t, ckBob, http.MethodPost, "/api/collab/topics/"+id+"/request-takeover", map[string]any{
			"requestId": "to-obs62-1", "assigneeUserId": alice.ID, "privateNote": "NEVER_IN_BOT_MSG",
		}, 201)
		if res["notificationsQueued"].(float64) != 1 || res["notificationConfigured"] != true {
			t.Fatalf("expected 1 queued notification, got %+v", res)
		}
		// Replay must deduplicate.
		rep := mustCall(t, ckBob, http.MethodPost, "/api/collab/topics/"+id+"/request-takeover", map[string]any{
			"requestId": "to-obs62-1", "assigneeUserId": alice.ID, "privateNote": "NEVER_IN_BOT_MSG",
		}, 200)
		if rep["notificationsQueued"].(float64) != 0 {
			t.Fatalf("replay must not queue duplicate notification, got %+v", rep)
		}
		for i := 0; i < 10; i++ {
			ok, err := notifSvc.ProcessOne(t.Context())
			if err != nil {
				t.Fatalf("ProcessOne: %v", err)
			}
			if !ok {
				break
			}
		}
		msgs := notifProvider.snapshot()
		if len(msgs) != 1 || !strings.Contains(msgs[0], "/#collab:"+id) || strings.Contains(msgs[0], "NEVER_IN_BOT_MSG") {
			t.Fatalf("unexpected bot notification messages: %+v", msgs)
		}
		det := mustCall(t, ckBob, http.MethodGet, "/api/collab/topics/"+id, nil, 200)
		tn := det["takeoverNotification"].(map[string]any)
		if tn["mode"] != "sent" || int(tn["sentCount"].(float64)) != 1 {
			t.Fatalf("expected takeoverNotification sentCount=1, got %+v", tn)
		}
		// Reassign to Carol queues 1 new notification for Carol's takeover request.
		reass := mustCall(t, ckBob, http.MethodPost, "/api/collab/topics/"+id+"/request-takeover", map[string]any{
			"requestId": "to-obs62-2", "assigneeUserId": carol.ID,
		}, 201)
		if reass["notificationsQueued"].(float64) != 1 {
			t.Fatalf("reassign should queue 1 notification, got %+v", reass)
		}
	})
}
