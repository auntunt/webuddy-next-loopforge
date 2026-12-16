package httpapi

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/engine"
	"agentflow/internal/notification"
	"agentflow/internal/repo"
	"agentflow/internal/runtime"
	"agentflow/internal/tracker"
)

func TestCollabRetest43715efRegressions(t *testing.T) {
	t.Setenv("AGENTFLOW_AUTH_REQUIRED", "1")
	t.Setenv("AGENTFLOW_SESSION_SECRET", "retest-43715ef-unit-secret")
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

	call(ckAlice, http.MethodPost, "/api/collab/devices/heartbeat", map[string]any{"deviceId": "dev_a", "name": "设备 A", "tools": []string{"codex"}}, 200)
	call(ckCarol, http.MethodPost, "/api/collab/devices/heartbeat", map[string]any{"deviceId": "dev_c", "name": "设备 C", "tools": []string{"codex"}}, 200)

	// ---- P0-1 & P0-2: sourceRef reuse header, by-source lookup, resolved topic blocks default dispatch, explicit new_round works, PUT version bump + conflict ----
	ref1 := "chat:sess_1#0"
	t1 := call(ckBob, http.MethodPost, "/api/collab/topics", map[string]any{
		"title": "导出订单", "projectId": "proj-p", "docMarkdown": "请导出订单",
		"acceptanceCriteria": "交付 result.csv", "sourceRef": ref1,
	}, 201)
	id1 := t1["id"].(string)

	// Repeat POST with same sourceRef returns 200 + X-Webuddy-Topic-Reused header and preserves old record.
	code2, hdr2, t1Dup, _ := callRaw(ckBob, http.MethodPost, "/api/collab/topics", map[string]any{
		"title": "导出订单", "projectId": "proj-p", "docMarkdown": "请导出订单",
		"acceptanceCriteria": "改为 JSON", "sourceRef": ref1,
	})
	if code2 != 200 || hdr2.Get("X-Webuddy-Topic-Reused") != "1" || t1Dup["id"] != id1 {
		t.Fatalf("expected 200 reuse header, got %d hdr=%v body=%v", code2, hdr2, t1Dup)
	}
	if t1Dup["acceptanceCriteria"] != "交付 result.csv" {
		t.Fatalf("POST reuse should not silently overwrite criteria: %v", t1Dup)
	}

	// Explicit PUT with matching contextVersion updates criteria & bumps version; stale version returns 409.
	updated1 := call(ckBob, http.MethodPut, "/api/collab/topics/"+id1, map[string]any{
		"acceptanceCriteria":     "改为仅交付 JSON，必须包含订单编号。",
		"expectedContextVersion": 1,
	}, 200)
	if int(updated1["contextVersion"].(float64)) != 2 {
		t.Fatalf("expected contextVersion=2 after criteria edit, got %v", updated1["contextVersion"])
	}
	stalePut := call(ckBob, http.MethodPut, "/api/collab/topics/"+id1, map[string]any{
		"acceptanceCriteria":     "过期覆盖",
		"expectedContextVersion": 1,
	}, 409)
	if stalePut["code"] != "topic_conflict" {
		t.Fatalf("expected 409 topic_conflict on stale PUT, got %v", stalePut)
	}

	// Dispatch once, resolve, verify by-source reports resolved, then block repeat dispatch from both Bob & Alice.
	call(ckAlice, http.MethodPost, "/api/collab/topics/"+id1+"/dispatch", map[string]any{"requestId": "d1", "tool": "codex", "deviceId": "dev_a"}, 201)
	clA := call(ckAlice, http.MethodGet, "/api/collab/commands/claim?deviceId=dev_a", nil, 200)
	for _, raw := range clA["commands"].([]any) {
		cm := raw.(map[string]any)
		if cm["topicId"] == id1 {
			call(ckAlice, http.MethodPost, "/api/collab/commands/"+cm["id"].(string)+"/ack", map[string]any{"deviceId": "dev_a", "status": "applied", "runId": "r1", "leaseId": "l1", "contextVersion": 2}, 200)
		}
	}
	call(ckAlice, http.MethodPost, "/api/collab/topics/"+id1+"/loop-events", map[string]any{
		"eventId": "ev-h1-done", "kind": "outcome", "deviceId": "dev_a", "round": 1, "source": "loop", "status": "done", "contextVersion": 2,
		"commitOrRef": "abc111", "files": []map[string]any{{"path": "orders.json", "change": "added"}}, "checks": []map[string]any{{"name": "ok", "status": "passed"}},
	}, 200)
	call(ckAlice, http.MethodPut, "/api/collab/topics/"+id1, map[string]any{"status": "resolved"}, 200)

	bySrc := call(ckBob, http.MethodGet, "/api/collab/topics/by-source?projectId=proj-p&prefix=chat:sess_1%23", nil, 200)
	items := bySrc["items"].([]any)
	if len(items) != 1 || items[0].(map[string]any)["stage"] != "resolved" {
		t.Fatalf("expected by-source resolved item, got %+v", bySrc)
	}

	dupB := call(ckBob, http.MethodPost, "/api/collab/topics/"+id1+"/dispatch", map[string]any{"requestId": "dup-b", "tool": "codex"}, 409)
	dupA := call(ckAlice, http.MethodPost, "/api/collab/topics/"+id1+"/dispatch", map[string]any{"requestId": "dup-a", "tool": "codex"}, 409)
	if dupB["code"] != "topic_already_resolved" || dupA["code"] != "topic_already_resolved" {
		t.Fatalf("expected 409 topic_already_resolved, got bob=%v alice=%v", dupB, dupA)
	}
	// Missing reopenReason is still rejected.
	noReason := call(ckAlice, http.MethodPost, "/api/collab/topics/"+id1+"/dispatch", map[string]any{"requestId": "dup-nr", "tool": "codex", "intent": "new_round"}, 409)
	if noReason["code"] != "topic_already_resolved" {
		t.Fatalf("expected 409 without reopenReason, got %v", noReason)
	}
	// Explicit new_round with reason succeeds and injects reopenReason into prompt.
	reopen := call(ckAlice, http.MethodPost, "/api/collab/topics/"+id1+"/dispatch", map[string]any{
		"requestId": "reopen-1", "tool": "codex", "intent": "new_round", "reopenReason": "请补充汇总列",
	}, 201)
	if !strings.Contains(fmt.Sprint(reopen["promptMarkdown"]), "请补充汇总列") {
		t.Fatalf("expected reopenReason in prompt: %v", reopen["promptMarkdown"])
	}
	call(ckAlice, http.MethodPut, "/api/collab/topics/"+id1, map[string]any{"status": "resolved"}, 200)

	// ---- P0-3 & P1-1: Assigned takeover blocks Carol dispatch & reassign; openToTeam allows Carol; taskRequirement passed to AI, privateNote excluded ----
	t3 := call(ckBob, http.MethodPost, "/api/collab/topics", map[string]any{"title": "指定甲", "projectId": "proj-p", "docMarkdown": "导出 result.csv"}, 201)
	id3 := t3["id"].(string)
	call(ckBob, http.MethodPost, "/api/collab/topics/"+id3+"/request-takeover", map[string]any{
		"requestId": "to3", "assigneeUserId": alice.ID,
		"taskRequirement": "仅已核验，严格排除未核验的记录",
		"privateNote":     "辛苦甲哥下午抽空看一下",
	}, 201)
	// Repeat group dispatch with sourceRef on open takeover returns 409 for requester.
	grpDup := call(ckBob, http.MethodPost, "/api/collab/topics/"+id3+"/dispatch", map[string]any{
		"requestId": "d3-grp", "tool": "codex", "sourceRef": "chat:x#1",
	}, 403)
	if grpDup["code"] != "takeover_assigned_to_other" {
		t.Fatalf("expected 403 takeover_assigned_to_other for unassigned bob on alice's takeover, got %v", grpDup)
	}
	// Carol cannot hijack via dispatch or request-takeover reassign.
	cDisp := call(ckCarol, http.MethodPost, "/api/collab/topics/"+id3+"/dispatch", map[string]any{"requestId": "d3-c", "tool": "codex", "deviceId": "dev_c"}, 403)
	cReass := call(ckCarol, http.MethodPost, "/api/collab/topics/"+id3+"/request-takeover", map[string]any{"requestId": "to3-c", "assigneeUserId": bob.ID}, 403)
	if cDisp["code"] != "takeover_assigned_to_other" || cReass["code"] != "takeover_assigned_to_other" {
		t.Fatalf("expected 403 takeover_assigned_to_other for carol, got disp=%v reass=%v", cDisp, cReass)
	}
	// Alice accepts -> prompt contains taskRequirement, NOT privateNote!
	acc3 := call(ckAlice, http.MethodPost, "/api/collab/topics/"+id3+"/accept-takeover", map[string]any{"requestId": "at3", "tool": "codex", "deviceId": "dev_a"}, 201)
	prompt3 := fmt.Sprint(acc3["command"].(map[string]any)["payloadMarkdown"])
	if !strings.Contains(prompt3, "仅已核验，严格排除未核验的记录") || strings.Contains(prompt3, "辛苦甲哥") {
		t.Fatalf("prompt leak/missing taskRequirement:\n%s", prompt3)
	}
	call(ckAlice, http.MethodPut, "/api/collab/topics/"+id3, map[string]any{"status": "resolved"}, 200)

	// openToTeam keeps assigneeUserId=0 even on owned project and allows Carol to accept.
	t3b := call(ckBob, http.MethodPost, "/api/collab/topics", map[string]any{"title": "团队值班", "projectId": "proj-p", "docMarkdown": "导出"}, 201)
	id3b := t3b["id"].(string)
	to3b := call(ckBob, http.MethodPost, "/api/collab/topics/"+id3b+"/request-takeover", map[string]any{
		"requestId": "to3b", "assigneeUserId": 0, "openToTeam": true,
	}, 201)
	if int(to3b["takeoverRequest"].(map[string]any)["assigneeUserId"].(float64)) != 0 {
		t.Fatalf("expected assigneeUserId=0 with openToTeam=true, got %v", to3b["takeoverRequest"])
	}
	call(ckCarol, http.MethodPost, "/api/collab/topics/"+id3b+"/accept-takeover", map[string]any{"requestId": "at3b", "tool": "codex", "deviceId": "dev_c"}, 201)
	call(ckAlice, http.MethodPut, "/api/collab/topics/"+id3b, map[string]any{"status": "resolved"}, 200)

	// ---- P0-4: Offline RUNNING handoff -> stop_unconfirmed + cancel queued + undo via cancel-handoff + forceImmediate + queued control ----
	t4 := call(ckAlice, http.MethodPost, "/api/collab/topics", map[string]any{"title": "运行中离线", "projectId": "proj-p", "docMarkdown": "同步"}, 201)
	id4 := t4["id"].(string)
	call(ckAlice, http.MethodPost, "/api/collab/topics/"+id4+"/dispatch", map[string]any{"requestId": "d4", "tool": "codex", "deviceId": "dev_c"}, 201)
	clC := call(ckCarol, http.MethodGet, "/api/collab/commands/claim?deviceId=dev_c", nil, 200)
	for _, raw := range clC["commands"].([]any) {
		cm := raw.(map[string]any)
		if cm["topicId"] == id4 {
			call(ckCarol, http.MethodPost, "/api/collab/commands/"+cm["id"].(string)+"/ack", map[string]any{"deviceId": "dev_c", "status": "applied", "runId": "r4", "leaseId": "l4", "contextVersion": 2}, 200)
		}
	}
	_ = store.DB.Exec("UPDATE collab_devices SET status = 'offline', last_seen_at = ? WHERE id = 'dev_c'", time.Now().UTC().Add(-10*time.Minute)).Error
	ho4 := call(ckAlice, http.MethodPost, "/api/collab/topics/"+id4+"/handoff", map[string]any{"targetDeviceId": "dev_a", "reason": "失联"}, 200)
	if ho4["awaitingStop"] != true || ho4["handoffState"] != "stop_unconfirmed" {
		t.Fatalf("expected stop_unconfirmed awaitingStop, got %+v", ho4)
	}
	det4 := call(ckAlice, http.MethodGet, "/api/collab/topics/"+id4, nil, 200)
	if det4["canUndoHandoff"] != true {
		t.Fatalf("expected canUndoHandoff=true, got %+v", det4)
	}
	// dev_a claims 0 while awaiting stop; cancel command exists for dev_c.
	clA4 := call(ckAlice, http.MethodGet, "/api/collab/commands/claim?deviceId=dev_a", nil, 200)
	for _, raw := range clA4["commands"].([]any) {
		if raw.(map[string]any)["topicId"] == id4 {
			t.Fatalf("dev_a should not claim before stop confirmation: %+v", raw)
		}
	}
	hasCancel := false
	for _, raw := range det4["commands"].([]any) {
		cm := raw.(map[string]any)
		if cm["kind"] == "cancel" && cm["targetDeviceId"] == "dev_c" && cm["status"] == "queued" {
			hasCancel = true
		}
	}
	if !hasCancel {
		t.Fatalf("expected queued cancel command for offline dev_c: %+v", det4["commands"])
	}
	// Undo restores dev_c & running.
	undo4 := call(ckAlice, http.MethodPost, "/api/collab/topics/"+id4+"/cancel-handoff", map[string]any{}, 200)
	if undo4["restoredDeviceId"] != "dev_c" || undo4["run"].(map[string]any)["status"] != "running" {
		t.Fatalf("unexpected undo response: %+v", undo4)
	}
	// Re-handoff and release via forceImmediate.
	call(ckAlice, http.MethodPost, "/api/collab/topics/"+id4+"/handoff", map[string]any{"targetDeviceId": "dev_a"}, 200)
	fi4 := call(ckAlice, http.MethodPost, "/api/collab/topics/"+id4+"/handoff", map[string]any{"targetDeviceId": "dev_a", "forceImmediate": true}, 200)
	if fi4["awaitingStop"] != false {
		t.Fatalf("expected forceImmediate release: %+v", fi4)
	}
	// Second cancel-handoff after release fails with 409.
	call(ckAlice, http.MethodPost, "/api/collab/topics/"+id4+"/cancel-handoff", map[string]any{}, 409)
	call(ckAlice, http.MethodPut, "/api/collab/topics/"+id4, map[string]any{"status": "resolved"}, 200)

	// Queued (unclaimed) offline control still hands off immediately.
	t4q := call(ckAlice, http.MethodPost, "/api/collab/topics", map[string]any{"title": "排队离线", "projectId": "proj-p"}, 201)
	id4q := t4q["id"].(string)
	call(ckAlice, http.MethodPost, "/api/collab/topics/"+id4q+"/dispatch", map[string]any{"requestId": "d4q", "tool": "codex", "deviceId": "dev_c"}, 201)
	ho4q := call(ckAlice, http.MethodPost, "/api/collab/topics/"+id4q+"/handoff", map[string]any{"targetDeviceId": "dev_a"}, 200)
	if ho4q["awaitingStop"] != false {
		t.Fatalf("queued offline control should hand off immediately, got %+v", ho4q)
	}
	call(ckAlice, http.MethodPut, "/api/collab/topics/"+id4q, map[string]any{"status": "resolved"}, 200)

	// ---- P1-3: Offline executor with compatible backup appears in Alice's inbox needsAction, not Bob's ----
	call(ckAlice, http.MethodPost, "/api/collab/devices/heartbeat", map[string]any{"deviceId": "dev_a_old", "name": "AO", "tools": []string{"codex"}}, 200)
	t7 := call(ckAlice, http.MethodPost, "/api/collab/topics", map[string]any{"title": "离线换机提醒", "projectId": "proj-p"}, 201)
	id7 := t7["id"].(string)
	call(ckAlice, http.MethodPost, "/api/collab/topics/"+id7+"/dispatch", map[string]any{"requestId": "d7", "tool": "codex", "deviceId": "dev_a_old"}, 201)
	_ = store.DB.Exec("UPDATE collab_devices SET status = 'offline', last_seen_at = ? WHERE id = 'dev_a_old'", time.Now().UTC().Add(-10*time.Minute)).Error
	inbA := call(ckAlice, http.MethodGet, "/api/collab/inbox?projectId=proj-p", nil, 200)
	inbB := call(ckBob, http.MethodGet, "/api/collab/inbox?projectId=proj-p", nil, 200)
	foundA := false
	for _, raw := range inbA["needsAction"].([]any) {
		it := raw.(map[string]any)
		if it["topicId"] == id7 && it["category"] == "executor_offline" && it["forMe"] == true {
			foundA = true
		}
	}
	for _, raw := range inbB["needsAction"].([]any) {
		if raw.(map[string]any)["topicId"] == id7 {
			t.Fatalf("bob without backup device should not get executor_offline alert: %+v", raw)
		}
	}
	if !foundA {
		t.Fatalf("expected executor_offline in alice needsAction: %+v", inbA["needsAction"])
	}
	call(ckAlice, http.MethodPost, "/api/collab/devices/heartbeat", map[string]any{"deviceId": "dev_a_old", "name": "AO", "tools": []string{"codex"}}, 200)
	inbA2 := call(ckAlice, http.MethodGet, "/api/collab/inbox?projectId=proj-p", nil, 200)
	for _, raw := range inbA2["needsAction"].([]any) {
		if raw.(map[string]any)["topicId"] == id7 && raw.(map[string]any)["category"] == "executor_offline" {
			t.Fatalf("expected executor_offline cleared after heartbeat: %+v", raw)
		}
	}
	call(ckAlice, http.MethodPut, "/api/collab/topics/"+id7, map[string]any{"status": "resolved"}, 200)

	// ---- P1-4: Single Claude-only device auto-matches when tool omitted; explicit codex returns tool_not_supported with empty devices ----
	call(ckBob, http.MethodPost, "/api/collab/devices/heartbeat", map[string]any{"deviceId": "dev_b_claude", "name": "Claude本", "tools": []string{"claude"}}, 200)
	t8a := call(ckBob, http.MethodPost, "/api/collab/topics", map[string]any{"title": "自动匹配Claude", "projectId": "proj-p"}, 201)
	d8a := call(ckBob, http.MethodPost, "/api/collab/topics/"+t8a["id"].(string)+"/dispatch", map[string]any{"requestId": "d8a", "tool": ""}, 201)
	if d8a["targetDeviceId"] != "dev_b_claude" || d8a["command"].(map[string]any)["tool"] != "claude" {
		t.Fatalf("expected auto-match claude device, got %+v", d8a)
	}
	t8b := call(ckBob, http.MethodPost, "/api/collab/topics", map[string]any{"title": "显式Codex不匹配", "projectId": "proj-p"}, 201)
	d8b := call(ckBob, http.MethodPost, "/api/collab/topics/"+t8b["id"].(string)+"/dispatch", map[string]any{"requestId": "d8b", "tool": "codex"}, 409)
	if d8b["code"] != "tool_not_supported" || len(d8b["devices"].([]any)) != 0 {
		t.Fatalf("expected 409 tool_not_supported with devices=[], got %+v", d8b)
	}
}
