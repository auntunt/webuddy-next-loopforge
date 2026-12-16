package httpapi

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/engine"
	"agentflow/internal/notification"
	"agentflow/internal/repo"
	"agentflow/internal/runtime"
	"agentflow/internal/tracker"
)

func TestCollabRetest60fec382Regressions(t *testing.T) {
	t.Setenv("AGENTFLOW_AUTH_REQUIRED", "1")
	t.Setenv("AGENTFLOW_SESSION_SECRET", "retest-60fec382-unit-secret")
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

	srv := NewWithNotifications(store, engine.New(store, runtime.NewManager(filepath.Join(t.TempDir(), "ws"))), tracker.NewService(), "", "", notification.New(store))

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
	callRaw := func(ck *http.Cookie, method, p string, payload any) (int, http.Header, map[string]any, string) {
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
		return w.Code, w.Header(), out, w.Body.String()
	}
	call := func(ck *http.Cookie, method, p string, payload any, want int) map[string]any {
		t.Helper()
		code, _, out, raw := callRaw(ck, method, p, payload)
		if want != 0 && code != want {
			t.Fatalf("%s %s: got %d want %d body=%s", method, p, code, want, raw)
		}
		return out
	}
	setOffline := func(devID string) {
		if err := store.DB.Exec("UPDATE collab_devices SET status = 'offline', last_seen_at = ? WHERE id = ?", time.Now().UTC().Add(-10*time.Minute), devID).Error; err != nil {
			t.Fatalf("setOffline %s: %v", devID, err)
		}
	}
	heartbeat := func(ck *http.Cookie, devID, name string, tools []string) {
		t.Helper()
		call(ck, http.MethodPost, "/api/collab/devices/heartbeat", map[string]any{"deviceId": devID, "name": name, "tools": tools}, 200)
	}
	claimForTopic := func(ck *http.Cookie, devID, topicID string) []map[string]any {
		t.Helper()
		res := call(ck, http.MethodGet, "/api/collab/commands/claim?deviceId="+url.QueryEscape(devID), nil, 200)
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

	alice, ckAlice := register("alice", "甲")
	bob, ckBob := register("bob", "乙")
	carol, ckCarol := register("carol", "丙")
	tid1 := defaultTenantStore.activeTenantForUser(alice.ID, true)
	for _, u := range []domain.User{alice, bob, carol} {
		role := "member"
		if u.ID == alice.ID {
			role = "owner"
		}
		_ = defaultTenantStore.upsertMember(tid1, u.ID, role)
	}
	defaultTenantStore.mu.Lock()
	for _, u := range []domain.User{alice, bob, carol} {
		defaultTenantStore.state.UserActiveTenant[u.ID] = tid1
	}
	defaultTenantStore.mu.Unlock()
	_ = store.PutProject(domain.Project{
		ID: "proj-p", Key: "EXP", Name: "导出项目", OwnerID: alice.ID, DefaultRepositoryID: "repo-p",
		Members: []domain.ProjectMember{
			{UserID: bob.ID, Role: "writer"},
			{UserID: carol.ID, Role: "writer"},
		},
	})

	heartbeat(ckAlice, "dev_a_old", "设备 A", []string{"codex"})
	heartbeat(ckAlice, "dev_bak", "备用机", []string{"codex"})
	heartbeat(ckCarol, "dev_c", "设备 C", []string{"codex"})

	startRunning := func(title, reqID, devID string, ck *http.Cookie) string {
		t.Helper()
		top := call(ckAlice, http.MethodPost, "/api/collab/topics", map[string]any{
			"title": title, "projectId": "proj-p", "docMarkdown": "导出报表",
		}, 201)
		id := top["id"].(string)
		call(ckAlice, http.MethodPost, "/api/collab/topics/"+id+"/dispatch", map[string]any{
			"requestId": reqID, "tool": "codex", "deviceId": devID,
		}, 201)
		for _, cm := range claimForTopic(ck, devID, id) {
			call(ck, http.MethodPost, "/api/collab/commands/"+cm["id"].(string)+"/ack", map[string]any{
				"deviceId": devID, "status": "applied", "runId": "r-" + reqID, "leaseId": "l-" + reqID, "contextVersion": 1,
			}, 200)
		}
		return id
	}

	// ---- P0-01: Dual-peer sequential & concurrent handoff while awaiting stop ----
	t.Run("P0_01_DualPeerHandoffGuard", func(t *testing.T) {
		heartbeat(ckAlice, "dev_a_old", "设备 A", []string{"codex"})
		id := startRunning("P0-01先后换机", "p01-seq", "dev_a_old", ckAlice)
		setOffline("dev_a_old")

		ho1 := call(ckAlice, http.MethodPost, "/api/collab/topics/"+id+"/handoff", map[string]any{"targetDeviceId": "dev_bak", "reason": "甲换机"}, 200)
		if ho1["awaitingStop"] != true {
			t.Fatalf("expected awaitingStop=true, got %+v", ho1)
		}
		hid, _ := ho1["handoffId"].(string)
		if hid == "" {
			t.Fatalf("expected non-empty handoffId, got %+v", ho1)
		}

		code2, _, b2, raw2 := callRaw(ckCarol, http.MethodPost, "/api/collab/topics/"+id+"/handoff", map[string]any{"targetDeviceId": "dev_c", "reason": "丙换机"})
		if code2 != 409 || b2["code"] != "handoff_in_progress" {
			t.Fatalf("expected 409 handoff_in_progress, got %d %s", code2, raw2)
		}
		if msg, _ := b2["error"].(string); !strings.Contains(msg, "已发起转交，正在等原电脑停止，无需操作") {
			t.Fatalf("expected peer guidance message, got %q", msg)
		}
		if got := claimForTopic(ckCarol, "dev_c", id); len(got) != 0 {
			t.Fatalf("dev_c must claim 0 while awaiting stop, got %+v", got)
		}
		if got := claimForTopic(ckAlice, "dev_bak", id); len(got) != 0 {
			t.Fatalf("dev_bak must claim 0 while awaiting stop, got %+v", got)
		}

		// Same-target retry is idempotent and does not advance round.
		detBefore := call(ckAlice, http.MethodGet, "/api/collab/topics/"+id, nil, 200)
		rndBefore := int(detBefore["topic"].(map[string]any)["activeRound"].(float64))
		call(ckAlice, http.MethodPost, "/api/collab/topics/"+id+"/handoff", map[string]any{"targetDeviceId": "dev_bak"}, 200)
		detAfter := call(ckAlice, http.MethodGet, "/api/collab/topics/"+id, nil, 200)
		if int(detAfter["topic"].(map[string]any)["activeRound"].(float64)) != rndBefore {
			t.Fatalf("same-target retry bumped round from %d", rndBefore)
		}

		// Stale handoffId & expectedRound on forceImmediate / cancel-handoff return 409.
		call(ckAlice, http.MethodPost, "/api/collab/topics/"+id+"/handoff", map[string]any{
			"targetDeviceId": "dev_bak", "forceImmediate": true, "handoffId": "cmd_stale",
		}, 409)
		call(ckAlice, http.MethodPost, "/api/collab/topics/"+id+"/handoff", map[string]any{
			"targetDeviceId": "dev_bak", "forceImmediate": true, "handoffId": hid, "expectedRound": rndBefore + 9,
		}, 409)
		call(ckAlice, http.MethodPost, "/api/collab/topics/"+id+"/cancel-handoff", map[string]any{
			"handoffId": "cmd_stale",
		}, 409)

		// Cancel stays queued on dev_a_old; undo restores and Carol can retry cleanly.
		call(ckAlice, http.MethodPost, "/api/collab/topics/"+id+"/cancel-handoff", map[string]any{
			"handoffId": hid, "expectedRound": rndBefore,
		}, 200)
		ho3 := call(ckCarol, http.MethodPost, "/api/collab/topics/"+id+"/handoff", map[string]any{"targetDeviceId": "dev_c", "reason": "撤销后重试"}, 200)
		if ho3["awaitingStop"] != true {
			t.Fatalf("expected awaitingStop=true after undo retry, got %+v", ho3)
		}

		// Original device recovers and acks cancel -> dev_c claims exactly once.
		heartbeat(ckAlice, "dev_a_old", "设备 A", []string{"codex"})
		oldCmds := claimForTopic(ckAlice, "dev_a_old", id)
		var cancelID string
		for _, cm := range oldCmds {
			if cm["kind"] == "cancel" {
				cancelID = cm["id"].(string)
			}
		}
		if cancelID == "" {
			t.Fatalf("expected dev_a_old to receive cancel, got %+v", oldCmds)
		}
		call(ckAlice, http.MethodPost, "/api/collab/commands/"+cancelID+"/ack", map[string]any{"deviceId": "dev_a_old", "status": "applied"}, 200)
		if got := claimForTopic(ckCarol, "dev_c", id); len(got) != 1 || got[0]["kind"] != "start" {
			t.Fatalf("expected dev_c to claim 1 start after cancel ack, got %+v", got)
		}

		// Concurrent dual-peer handoff -> exactly one 200 and one 409.
		id2 := startRunning("P0-01并发换机", "p01-conc", "dev_a_old", ckAlice)
		setOffline("dev_a_old")
		var wg sync.WaitGroup
		codes := make([]int, 2)
		wg.Add(2)
		go func() {
			defer wg.Done()
			codes[0], _, _, _ = callRaw(ckAlice, http.MethodPost, "/api/collab/topics/"+id2+"/handoff", map[string]any{"targetDeviceId": "dev_bak"})
		}()
		go func() {
			defer wg.Done()
			codes[1], _, _, _ = callRaw(ckCarol, http.MethodPost, "/api/collab/topics/"+id2+"/handoff", map[string]any{"targetDeviceId": "dev_c"})
		}()
		wg.Wait()
		sort.Ints(codes)
		if codes[0] != 200 || codes[1] != 409 {
			t.Fatalf("expected concurrent handoff [200 409], got %v", codes)
		}
	})

	// ---- P0-02: Long history 48, 49, 50, 51, 200 commands + missing awaiting_stop + duplicate ack ----
	t.Run("P0_02_LongCommandHistoryAndAckGuards", func(t *testing.T) {
		seedApplied := func(topicID string, count int) {
			t.Helper()
			now := time.Now().UTC().Add(-time.Duration(count+5) * time.Second)
			for i := 0; i < count; i++ {
				ts := now.Add(time.Duration(i) * time.Second)
				_, err := store.CreateCollabCommand(domain.CollabCommand{
					ID:                fmt.Sprintf("cmd_hist_%s_%03d", topicID, i),
					TopicID:           topicID,
					RequestID:         fmt.Sprintf("req_hist_%s_%03d", topicID, i),
					Kind:              "reply",
					Status:            "applied",
					TargetDeviceID:    "dev_a_old",
					ClaimedByDeviceID: "dev_a_old",
					TargetRound:       1,
					PayloadMarkdown:   fmt.Sprintf("hist %d", i),
					CreatedAt:         ts,
					UpdatedAt:         ts,
				})
				if err != nil {
					t.Fatalf("seed cmd %d: %v", i, err)
				}
			}
		}

		for _, totalBefore := range []int{48, 49, 50, 51} {
			heartbeat(ckAlice, "dev_a_old", "设备 A", []string{"codex"})
			id := startRunning(fmt.Sprintf("P0-02-%d", totalBefore), fmt.Sprintf("p02-%d", totalBefore), "dev_a_old", ckAlice)
			seedApplied(id, totalBefore-1)
			setOffline("dev_a_old")
			call(ckAlice, http.MethodPost, "/api/collab/topics/"+id+"/handoff", map[string]any{"targetDeviceId": "dev_bak"}, 200)
			det := call(ckAlice, http.MethodGet, "/api/collab/topics/"+id, nil, 200)
			hasCancel, hasStart := false, false
			for _, raw := range det["commands"].([]any) {
				cm := raw.(map[string]any)
				if cm["kind"] == "cancel" && cm["status"] == "queued" {
					hasCancel = true
				}
				if cm["kind"] == "start" && cm["status"] == "awaiting_stop" {
					hasStart = true
				}
			}
			if !hasCancel || !hasStart || det["canUndoHandoff"] != true {
				t.Fatalf("n=%d missing handoff cmds/undo: cancel=%v start=%v canUndo=%v", totalBefore, hasCancel, hasStart, det["canUndoHandoff"])
			}
			call(ckAlice, http.MethodPost, "/api/collab/topics/"+id+"/cancel-handoff", map[string]any{}, 200)
		}

		// 200 historical commands -> promote via activateCommandId & duplicate cancel ack stays safe.
		heartbeat(ckAlice, "dev_a_old", "设备 A", []string{"codex"})
		id200 := startRunning("P0-02-200", "p02-200", "dev_a_old", ckAlice)
		seedApplied(id200, 199)
		setOffline("dev_a_old")
		call(ckAlice, http.MethodPost, "/api/collab/topics/"+id200+"/handoff", map[string]any{"targetDeviceId": "dev_bak"}, 200)
		heartbeat(ckAlice, "dev_a_old", "设备 A", []string{"codex"})
		old200 := claimForTopic(ckAlice, "dev_a_old", id200)
		cancelID := ""
		for _, cm := range old200 {
			if cm["kind"] == "cancel" {
				cancelID = cm["id"].(string)
			}
		}
		if cancelID == "" {
			t.Fatalf("n=200 expected cancel cmd on dev_a_old")
		}
		call(ckAlice, http.MethodPost, "/api/collab/commands/"+cancelID+"/ack", map[string]any{"deviceId": "dev_a_old", "status": "applied"}, 200)
		// Duplicate callback must not flip queued/claimed into failed.
		dupCode, _, _, _ := callRaw(ckAlice, http.MethodPost, "/api/collab/commands/"+cancelID+"/ack", map[string]any{"deviceId": "dev_a_old", "status": "applied"})
		if dupCode != 200 && dupCode != 409 {
			t.Fatalf("unexpected duplicate cancel ack status %d", dupCode)
		}
		bak200 := claimForTopic(ckAlice, "dev_bak", id200)
		if len(bak200) != 1 || bak200[0]["kind"] != "start" {
			t.Fatalf("n=200 expected dev_bak to claim 1 start, got %+v", bak200)
		}

		// Missing awaiting_stop on cancel ack marks run failed (not queued).
		idMiss := startRunning("P0-02-missing", "p02-miss", "dev_a_old", ckAlice)
		setOffline("dev_a_old")
		call(ckAlice, http.MethodPost, "/api/collab/topics/"+idMiss+"/handoff", map[string]any{"targetDeviceId": "dev_bak"}, 200)
		if err := store.DB.Exec("UPDATE collab_commands SET status = 'superseded' WHERE topic_id = ? AND status = 'awaiting_stop'", idMiss).Error; err != nil {
			t.Fatalf("supersede awaiting_stop: %v", err)
		}
		heartbeat(ckAlice, "dev_a_old", "设备 A", []string{"codex"})
		oldMiss := claimForTopic(ckAlice, "dev_a_old", idMiss)
		for _, cm := range oldMiss {
			if cm["kind"] == "cancel" {
				call(ckAlice, http.MethodPost, "/api/collab/commands/"+cm["id"].(string)+"/ack", map[string]any{"deviceId": "dev_a_old", "status": "applied"}, 200)
			}
		}
		detMiss := call(ckAlice, http.MethodGet, "/api/collab/topics/"+idMiss, nil, 200)
		if st := detMiss["latestRun"].(map[string]any)["status"]; st != "failed" {
			t.Fatalf("expected failed when awaiting_stop missing, got %v", st)
		}
	})

	// ---- P0-03: Reopen reason survives claim (+ rule refresh), handoff, retry; isolated across rounds; missing test note ----
	t.Run("P0_03_ReopenReasonPreservedAndScoped", func(t *testing.T) {
		heartbeat(ckAlice, "dev_a_old", "设备 A", []string{"codex"})
		heartbeat(ckAlice, "dev_bak", "备用机", []string{"codex"})
		heartbeat(ckCarol, "dev_c", "设备 C", []string{"codex"})
		id := startRunning("P0-03重开", "p03-r1", "dev_a_old", ckAlice)
		call(ckAlice, http.MethodPost, "/api/collab/topics/"+id+"/loop-events", map[string]any{
			"eventId": "ev-p03-1", "kind": "outcome", "deviceId": "dev_a_old", "round": 1, "source": "loop", "status": "done", "contextVersion": 1,
			"commitOrRef": "c1", "files": []map[string]any{{"path": "result.csv", "change": "added"}}, "checks": []map[string]any{{"name": "ok", "status": "passed"}},
		}, 200)
		call(ckAlice, http.MethodPut, "/api/collab/topics/"+id, map[string]any{"status": "resolved"}, 200)

		reopenR2 := "请对上一版增加空表测试，保留已核验筛选。"
		call(ckAlice, http.MethodPost, "/api/collab/topics/"+id+"/dispatch", map[string]any{
			"requestId": "p03-r2", "tool": "codex", "intent": "new_round", "reopenReason": reopenR2,
		}, 201)
		// Approve a new project rule from a sibling topic AFTER queueing so claimCommands must refresh project rules AND retain reopenR2.
		ruleTop := call(ckAlice, http.MethodPost, "/api/collab/topics", map[string]any{
			"title": "P0-03规则来源", "projectId": "proj-p", "docMarkdown": "导出规范",
		}, 201)
		ruleTopID := ruleTop["id"].(string)
		decEntry := call(ckAlice, http.MethodPost, "/api/collab/topics/"+ruleTopID+"/entries", map[string]any{
			"kind": "comment", "stance": "decision", "summary": "编码规范", "bodyMarkdown": "所有导出必须使用 RULE_UTF8_MARKER",
		}, 201)
		call(ckAlice, http.MethodPost, "/api/collab/topics/"+ruleTopID+"/rules/promote", map[string]any{
			"sourceEntryId": decEntry["id"], "scope": "project", "approve": true,
		}, 201)

		r2Cmds := claimForTopic(ckAlice, "dev_a_old", id)
		if len(r2Cmds) != 1 {
			t.Fatalf("expected 1 r2 cmd, got %d", len(r2Cmds))
		}
		p2 := r2Cmds[0]["payloadMarkdown"].(string)
		if !strings.Contains(p2, "空表测试") || !strings.Contains(p2, "RULE_UTF8_MARKER") {
			t.Fatalf("claimCommands must preserve reopenReason AND refresh rule; got %q", p2)
		}
		// Ack R2, then hand off dev_a_old -> dev_bak -> dev_c (double handoff) and confirm reopenR2 persists.
		call(ckAlice, http.MethodPost, "/api/collab/commands/"+r2Cmds[0]["id"].(string)+"/ack", map[string]any{
			"deviceId": "dev_a_old", "status": "applied", "runId": "r-p03-2", "leaseId": "l-p03-2", "contextVersion": 2,
		}, 200)
		call(ckAlice, http.MethodPost, "/api/collab/topics/"+id+"/handoff", map[string]any{"targetDeviceId": "dev_bak", "forceImmediate": true}, 200)
		bakCmds := claimForTopic(ckAlice, "dev_bak", id)
		if len(bakCmds) != 1 || !strings.Contains(bakCmds[0]["payloadMarkdown"].(string), "空表测试") {
			t.Fatalf("handoff #1 lost reopenReason: %+v", bakCmds)
		}
		call(ckAlice, http.MethodPost, "/api/collab/commands/"+bakCmds[0]["id"].(string)+"/ack", map[string]any{
			"deviceId": "dev_bak", "status": "applied", "runId": "r-p03-3", "leaseId": "l-p03-3", "contextVersion": 2,
		}, 200)
		call(ckCarol, http.MethodPost, "/api/collab/topics/"+id+"/handoff", map[string]any{"targetDeviceId": "dev_c", "forceImmediate": true}, 200)
		cCmds := claimForTopic(ckCarol, "dev_c", id)
		if len(cCmds) != 1 || !strings.Contains(cCmds[0]["payloadMarkdown"].(string), "空表测试") {
			t.Fatalf("handoff #2 lost reopenReason: %+v", cCmds)
		}
		cRound := int(cCmds[0]["targetRound"].(float64))
		// Outcome WITHOUT test file/check appends missing-test-evidence note.
		call(ckCarol, http.MethodPost, "/api/collab/topics/"+id+"/loop-events", map[string]any{
			"eventId": "ev-p03-2", "kind": "outcome", "deviceId": "dev_c", "round": cRound, "source": "loop", "status": "done", "contextVersion": 2,
			"commitOrRef": "c2", "files": []map[string]any{{"path": "result.csv", "change": "modified"}}, "checks": []map[string]any{{"name": "lint", "status": "passed"}},
		}, 200)
		sheet := call(ckAlice, http.MethodGet, "/api/collab/topics/"+id+"/delivery-sheet", nil, 200)
		evSum, _ := sheet["currentCandidate"].(map[string]any)["evidenceSummary"].(string)
		if !strings.Contains(evSum, "待补项提示") {
			t.Fatalf("expected missing test evidence hint, got %q", evSum)
		}

		// Next reopen round with a new reason must NOT leak old reopenR2.
		call(ckAlice, http.MethodPut, "/api/collab/topics/"+id, map[string]any{"status": "resolved"}, 200)
		call(ckAlice, http.MethodPost, "/api/collab/topics/"+id+"/dispatch", map[string]any{
			"requestId": "p03-r3", "tool": "codex", "intent": "new_round", "reopenReason": "新一轮仅改为分页导出",
		}, 201)
		r3Cmds := claimForTopic(ckCarol, "dev_c", id)
		if len(r3Cmds) != 1 {
			t.Fatalf("expected 1 r3 cmd, got %d", len(r3Cmds))
		}
		p3 := r3Cmds[0]["payloadMarkdown"].(string)
		if !strings.Contains(p3, "分页导出") || strings.Contains(p3, "空表测试") {
			t.Fatalf("reopen round leaked old instruction: %q", p3)
		}
	})

	// ---- P0-04: Private note isolation (DB, API, entries, AI prompt, search, legacy redaction, reassign) ----
	t.Run("P0_04_PrivateNoteIsolation", func(t *testing.T) {
		secret := "PRIV_NOTE_SECRET_60F"
		top := call(ckBob, http.MethodPost, "/api/collab/topics", map[string]any{
			"title": "P0-04私密留言", "projectId": "proj-p", "docMarkdown": "导出报表",
		}, 201)
		id := top["id"].(string)
		call(ckBob, http.MethodPost, "/api/collab/topics/"+id+"/request-takeover", map[string]any{
			"requestId": "to-p04-1", "assigneeUserId": alice.ID,
			"taskRequirement": "仅已核验", "privateNote": secret,
		}, 201)

		_, _, detA, rawA := callRaw(ckAlice, http.MethodGet, "/api/collab/topics/"+id, nil)
		_, _, _, rawB := callRaw(ckBob, http.MethodGet, "/api/collab/topics/"+id, nil)
		_, _, _, rawC := callRaw(ckCarol, http.MethodGet, "/api/collab/topics/"+id, nil)
		if !strings.Contains(rawA, secret) || !strings.Contains(rawB, secret) {
			t.Fatalf("alice and bob must see privateNote")
		}
		if strings.Contains(rawC, secret) {
			t.Fatalf("carol must NOT see privateNote: %s", rawC)
		}
		entriesJSON, _ := json.Marshal(detA["entries"])
		if strings.Contains(string(entriesJSON), secret) {
			t.Fatalf("shared entries must NOT contain privateNote: %s", string(entriesJSON))
		}
		// Inject a legacy takeover_request row with inline privateNote to verify read-time redaction & search exclusion.
		legacySecret := "LEGACY_SECRET_60F"
		_, err := store.CreateCollabEntry(domain.CollabEntry{
			ID: "ce_legacy_p04", TopicID: id, Kind: "takeover_request", AuthorKind: "human", AuthorName: "bob",
			BodyMarkdown: "请求接手\n\n仅给接手人的留言（不传给 AI）：" + legacySecret,
			MetaJSON:     fmt.Sprintf(`{"id":"to_legacy","status":"cancelled","privateNote":"%s"}`, legacySecret),
		})
		if err != nil {
			t.Fatalf("create legacy entry: %v", err)
		}
		_, _, _, rawCLegacy := callRaw(ckCarol, http.MethodGet, "/api/collab/topics/"+id, nil)
		if strings.Contains(rawCLegacy, legacySecret) {
			t.Fatalf("legacy privateNote leaked to carol")
		}
		hits, _ := store.CollabMatchingEntryTopics([]string{id}, []string{legacySecret}, 10)
		if len(hits) != 0 {
			t.Fatalf("takeover_request must be excluded from CollabMatchingEntryTopics, got %v", hits)
		}
		searchMap, _ := store.CollabSearchEntries([]string{id})
		for _, e := range searchMap[id] {
			if e.Kind == "takeover_request" {
				t.Fatalf("takeover_request must be excluded from CollabSearchEntries")
			}
		}

		// Reassign to Carol without a new privateNote -> creates new takeover request (201) and Carol must NOT receive Alice's note.
		call(ckBob, http.MethodPost, "/api/collab/topics/"+id+"/request-takeover", map[string]any{
			"requestId": "to-p04-2", "assigneeUserId": carol.ID, "taskRequirement": "仅已核验",
		}, 201)
		_, _, _, rawCAfter := callRaw(ckCarol, http.MethodGet, "/api/collab/topics/"+id, nil)
		if strings.Contains(rawCAfter, secret) {
			t.Fatalf("previous assignee privateNote leaked after reassign")
		}

		// Carol accepts -> AI claimCommands payload must NOT contain secret.
		call(ckCarol, http.MethodPost, "/api/collab/topics/"+id+"/accept-takeover", map[string]any{
			"requestId": "at-p04-1", "deviceId": "dev_c", "tool": "codex",
		}, 201)
		for _, cm := range claimForTopic(ckCarol, "dev_c", id) {
			if strings.Contains(cm["payloadMarkdown"].(string), secret) {
				t.Fatalf("privateNote leaked into AI command payload")
			}
		}
	})

	// ---- P1-05: Independent source_ref binding ----
	t.Run("P1_05_IndependentSourceBinding", func(t *testing.T) {
		ref := "chat:sess_p15#2"
		orig := call(ckBob, http.MethodPost, "/api/collab/topics", map[string]any{
			"title": "P1-05原议题", "projectId": "proj-p", "docMarkdown": "初始正文", "sourceRef": ref,
		}, 201)
		origID := orig["id"].(string)
		// Rewrite docMarkdown completely removing any marker.
		call(ckBob, http.MethodPut, "/api/collab/topics/"+origID, map[string]any{
			"docMarkdown": "完全重写后的业务描述",
		}, 200)
		// Copy marker text into another topic.
		copied := call(ckBob, http.MethodPost, "/api/collab/topics", map[string]any{
			"title": "P1-05复制", "projectId": "proj-p", "docMarkdown": fmt.Sprintf("> 来源：`%s`", ref),
		}, 201)
		if copied["id"] == origID {
			t.Fatalf("copy topic without sourceRef must be distinct")
		}
		// Repeat POST with same sourceRef returns 200 with origID.
		dupCode, dupHdr, dupBody, _ := callRaw(ckBob, http.MethodPost, "/api/collab/topics", map[string]any{
			"title": "P1-05重复", "projectId": "proj-p", "docMarkdown": "重复", "sourceRef": ref,
		})
		if dupCode != 200 || dupHdr.Get("X-Webuddy-Topic-Reused") != "1" || dupBody["id"] != origID {
			t.Fatalf("expected 200 reuse of %s, got %d hdr=%v body=%v", origID, dupCode, dupHdr, dupBody)
		}
		// by-source returns origID, not copied.
		bs := call(ckBob, http.MethodGet, "/api/collab/topics/by-source?projectId=proj-p&sourceRef="+url.QueryEscape(ref), nil, 200)
		items := bs["items"].([]any)
		if len(items) != 1 || items[0].(map[string]any)["topic"].(map[string]any)["id"] != origID {
			t.Fatalf("by-source mismatch: %+v", bs)
		}

		// Concurrent POST with same sourceRef -> one 201 and one 200 with same ID.
		refConc := "chat:sess_p15_conc#0"
		var wg sync.WaitGroup
		resCodes := make([]int, 2)
		resIDs := make([]string, 2)
		for i := 0; i < 2; i++ {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				c, _, b, _ := callRaw(ckBob, http.MethodPost, "/api/collab/topics", map[string]any{
					"title": "并发去重", "projectId": "proj-p", "docMarkdown": "x", "sourceRef": refConc,
				})
				resCodes[idx] = c
				resIDs[idx], _ = b["id"].(string)
			}(i)
		}
		wg.Wait()
		sort.Ints(resCodes)
		if resCodes[0] != 200 || resCodes[1] != 201 || resIDs[0] == "" || resIDs[0] != resIDs[1] {
			t.Fatalf("concurrent create expected [200 201] same ID, got codes=%v ids=%v", resCodes, resIDs)
		}

		// Legacy backfill with 2 duplicate topics returns earliest with conflict=true, conflictCount=2 and keeps both rows.
		refLeg := "chat:sess_p15_legacy#7"
		tEarly := time.Now().UTC().Add(-2 * time.Minute)
		tLate := time.Now().UTC().Add(-1 * time.Minute)
		if _, err := store.CreateCollabTopic(domain.CollabTopic{
			ID: "ct_leg_1", Slug: "ct_leg_1", ProjectID: "proj-p", Title: "旧早", Status: "active",
			DocMarkdown: fmt.Sprintf("早\n> 来源：`%s`", refLeg),
		}); err != nil {
			t.Fatalf("create ct_leg_1: %v", err)
		}
		if _, err := store.CreateCollabTopic(domain.CollabTopic{
			ID: "ct_leg_2", Slug: "ct_leg_2", ProjectID: "proj-p", Title: "旧晚", Status: "active",
			DocMarkdown: fmt.Sprintf("晚\n> 来源：`%s`", refLeg),
		}); err != nil {
			t.Fatalf("create ct_leg_2: %v", err)
		}
		_ = store.DB.Exec("UPDATE collab_topics SET created_at = ?, updated_at = ?, last_activity_at = ? WHERE id = 'ct_leg_1'", tEarly, tEarly, tEarly).Error
		_ = store.DB.Exec("UPDATE collab_topics SET created_at = ?, updated_at = ?, last_activity_at = ? WHERE id = 'ct_leg_2'", tLate, tLate, tLate).Error
		bsLeg := call(ckBob, http.MethodGet, "/api/collab/topics/by-source?projectId=proj-p&sourceRef="+url.QueryEscape(refLeg), nil, 200)
		legItems := bsLeg["items"].([]any)
		if len(legItems) != 1 {
			t.Fatalf("expected 1 resolved legacy item, got %+v", bsLeg)
		}
		li := legItems[0].(map[string]any)
		if li["topic"].(map[string]any)["id"] != "ct_leg_1" || li["conflict"] != true || int(li["conflictCount"].(float64)) != 2 {
			t.Fatalf("expected earliest ct_leg_1 with conflictCount=2, got %+v", li)
		}
		// POST against legacy refLeg backfills binding to earliest and reports conflict count without deleting either.
		legCode, legHdr, legBody, _ := callRaw(ckBob, http.MethodPost, "/api/collab/topics", map[string]any{
			"title": "旧重复提交", "projectId": "proj-p", "docMarkdown": "x", "sourceRef": refLeg,
		})
		if legCode != 200 || legBody["id"] != "ct_leg_1" || legHdr.Get("X-Webuddy-Topic-Conflict-Count") != "2" {
			t.Fatalf("expected 200 backfill to ct_leg_1 conflictCount=2, got %d hdr=%v body=%v", legCode, legHdr, legBody)
		}
		if _, ok1, _ := store.GetCollabTopic("ct_leg_1"); !ok1 {
			t.Fatalf("ct_leg_1 must be preserved")
		}
		if _, ok2, _ := store.GetCollabTopic("ct_leg_2"); !ok2 {
			t.Fatalf("ct_leg_2 must be preserved")
		}
	})

	// ---- P1-06: Explicit tool preserved on takeover accept; switch requires confirmToolSwitch ----
	t.Run("P1_06_ExplicitToolTakeover", func(t *testing.T) {
		setOffline("dev_a_old")
		setOffline("dev_bak")
		heartbeat(ckAlice, "dev_a_dual", "甲双工具", []string{"claude", "codex"})

		top := call(ckBob, http.MethodPost, "/api/collab/topics", map[string]any{
			"title": "P1-06显式工具", "projectId": "proj-p", "docMarkdown": "导出",
		}, 201)
		id := top["id"].(string)
		call(ckBob, http.MethodPost, "/api/collab/topics/"+id+"/request-takeover", map[string]any{
			"requestId": "to-p16-1", "assigneeUserId": alice.ID, "requestedTool": "codex", "toolExplicit": true,
		}, 201)
		// Accept with empty tool uses explicit codex.
		call(ckAlice, http.MethodPost, "/api/collab/topics/"+id+"/accept-takeover", map[string]any{
			"requestId": "at-p16-1", "tool": "",
		}, 201)
		cmds := claimForTopic(ckAlice, "dev_a_dual", id)
		if len(cmds) != 1 || cmds[0]["tool"] != "codex" {
			t.Fatalf("expected explicit codex on claimed cmd, got %+v", cmds)
		}

		// Switching away from explicit codex to claude requires confirmToolSwitch=true.
		top2 := call(ckBob, http.MethodPost, "/api/collab/topics", map[string]any{
			"title": "P1-06切换确认", "projectId": "proj-p", "docMarkdown": "导出",
		}, 201)
		id2 := top2["id"].(string)
		call(ckBob, http.MethodPost, "/api/collab/topics/"+id2+"/request-takeover", map[string]any{
			"requestId": "to-p16-2", "assigneeUserId": alice.ID, "requestedTool": "codex", "toolExplicit": true,
		}, 201)
		swCode, _, swBody, swRaw := callRaw(ckAlice, http.MethodPost, "/api/collab/topics/"+id2+"/accept-takeover", map[string]any{
			"requestId": "at-p16-2a", "tool": "claude",
		})
		if swCode != 409 || swBody["code"] != "tool_switch_confirmation_required" {
			t.Fatalf("expected 409 tool_switch_confirmation_required, got %d %s", swCode, swRaw)
		}
		call(ckAlice, http.MethodPost, "/api/collab/topics/"+id2+"/accept-takeover", map[string]any{
			"requestId": "at-p16-2b", "tool": "claude", "confirmToolSwitch": true,
		}, 201)

		// Implicit request auto-matches without confirmation.
		top3 := call(ckBob, http.MethodPost, "/api/collab/topics", map[string]any{
			"title": "P1-06隐式工具", "projectId": "proj-p", "docMarkdown": "导出",
		}, 201)
		id3 := top3["id"].(string)
		call(ckBob, http.MethodPost, "/api/collab/topics/"+id3+"/request-takeover", map[string]any{
			"requestId": "to-p16-3", "assigneeUserId": alice.ID, "toolExplicit": false,
		}, 201)
		call(ckAlice, http.MethodPost, "/api/collab/topics/"+id3+"/accept-takeover", map[string]any{
			"requestId": "at-p16-3", "tool": "",
		}, 201)
	})
}
