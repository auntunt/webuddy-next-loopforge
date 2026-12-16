package httpapi

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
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

func TestCollabRetestBe6d292Regressions(t *testing.T) {
	t.Setenv("AGENTFLOW_AUTH_REQUIRED", "1")
	t.Setenv("AGENTFLOW_SESSION_SECRET", "retest-be6d292-unit-secret")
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
	call := func(ck *http.Cookie, method, p string, payload any, want int) map[string]any {
		t.Helper()
		code, out, raw := callRaw(ck, method, p, payload)
		if want != 0 && code != want {
			t.Fatalf("%s %s: got %d want %d body=%s", method, p, code, want, raw)
		}
		return out
	}

	alice, ckAlice := register("alice", "甲")
	bob, ckBob := register("bob", "乙")
	carol, ckCarol := register("carol", "丙")
	dave, ckDave := register("dave", "只读")
	tid1 := defaultTenantStore.activeTenantForUser(alice.ID, true)
	for _, u := range []domain.User{alice, bob, carol, dave} {
		role := "member"
		if u.ID == alice.ID {
			role = "owner"
		}
		_ = defaultTenantStore.upsertMember(tid1, u.ID, role)
	}
	defaultTenantStore.mu.Lock()
	for _, u := range []domain.User{alice, bob, carol, dave} {
		defaultTenantStore.state.UserActiveTenant[u.ID] = tid1
	}
	defaultTenantStore.mu.Unlock()
	_ = store.PutProject(domain.Project{
		ID: "proj-p", Key: "EXP", Name: "导出项目", OwnerID: alice.ID, DefaultRepositoryID: "repo-p",
		Members: []domain.ProjectMember{
			{UserID: bob.ID, Role: "writer"},
			{UserID: carol.ID, Role: "writer"},
			{UserID: dave.ID, Role: "viewer"},
		},
	})
	_ = store.PutProject(domain.Project{
		ID: "proj-q", Key: "OTHER", Name: "其他项目", OwnerID: alice.ID,
		Members: []domain.ProjectMember{{UserID: bob.ID, Role: "writer"}},
	})
	_ = store.PutRepository(domain.Repository{ID: "repo-p", ProjectID: "proj-p", Name: "export"})
	_ = defaultTenantStore.bindProjectTenant("proj-p", tid1)
	_ = defaultTenantStore.bindProjectTenant("proj-q", tid1)

	call(ckAlice, http.MethodPost, "/api/collab/devices/heartbeat", map[string]any{"deviceId": "dev_a", "name": "设备 A", "tools": []string{"codex"}}, 200)
	call(ckCarol, http.MethodPost, "/api/collab/devices/heartbeat", map[string]any{"deviceId": "dev_c", "name": "设备 C", "tools": []string{"codex"}}, 200)

	// ---- Issue #1: Zero-side-effect GET detail/inbox + background sweeper + forceImmediate warning + late cancel ack ----
	t1 := call(ckAlice, http.MethodPost, "/api/collab/topics", map[string]any{"title": "停机确认", "projectId": "proj-p", "docMarkdown": "导出"}, 201)
	id1 := t1["id"].(string)
	call(ckAlice, http.MethodPost, "/api/collab/topics/"+id1+"/dispatch", map[string]any{"requestId": "d1", "tool": "codex", "deviceId": "dev_c"}, 201)
	clC := call(ckCarol, http.MethodGet, "/api/collab/commands/claim?deviceId=dev_c", nil, 200)
	cmdC := clC["commands"].([]any)[0].(map[string]any)["id"].(string)
	call(ckCarol, http.MethodPost, "/api/collab/commands/"+cmdC+"/ack", map[string]any{"deviceId": "dev_c", "status": "applied", "runId": "lc1", "leaseId": "le1", "contextVersion": 1}, 200)
	call(ckAlice, http.MethodPost, "/api/collab/topics/"+id1+"/handoff", map[string]any{"targetDeviceId": "dev_a", "reason": "切换"}, 200)
	if err := store.DB.Exec("UPDATE collab_commands SET created_at = ? WHERE topic_id = ? AND kind = 'cancel'", time.Now().UTC().Add(-30*time.Second), id1).Error; err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		det := call(ckBob, http.MethodGet, "/api/collab/topics/"+id1, nil, 200)
		if det["latestRun"].(map[string]any)["status"] != "stopping_old_device" || det["handoffStopState"] != "stop_unconfirmed" {
			t.Fatalf("GET detail #%d mutated state: status=%v stopState=%v", i, det["latestRun"].(map[string]any)["status"], det["handoffStopState"])
		}
		inb := call(ckBob, http.MethodGet, "/api/collab/inbox?projectId=proj-p", nil, 200)
		found := false
		for _, raw := range inb["needsAction"].([]any) {
			it := raw.(map[string]any)
			if it["topicId"] == id1 && it["category"] == "stop_unconfirmed" {
				found = true
			}
		}
		if !found {
			t.Fatalf("expected stop_unconfirmed in inbox needsAction, got %+v", inb["needsAction"])
		}
		clA := call(ckAlice, http.MethodGet, "/api/collab/commands/claim?deviceId=dev_a", nil, 200)
		if len(clA["commands"].([]any)) != 0 {
			t.Fatalf("dev_a must not claim awaiting_stop after GET, got %+v", clA["commands"])
		}
	}
	if n := sweepHandoffStopTimeouts(store); n != 1 {
		t.Fatalf("expected sweeper count 1, got %d", n)
	}
	if n := sweepHandoffStopTimeouts(store); n != 0 {
		t.Fatalf("expected sweeper idempotent 0, got %d", n)
	}
	// Non-forced retry stays stop_unconfirmed.
	hoRetry := call(ckAlice, http.MethodPost, "/api/collab/topics/"+id1+"/handoff", map[string]any{"targetDeviceId": "dev_a", "reason": "重试"}, 200)
	if hoRetry["awaitingStop"] != true || hoRetry["handoffState"] != "stop_unconfirmed" {
		t.Fatalf("expected non-forced retry to remain stop_unconfirmed, got %+v", hoRetry)
	}
	// Forced takeover releases dev_a with unconfirmed-stop warning.
	hoForce := call(ckAlice, http.MethodPost, "/api/collab/topics/"+id1+"/handoff", map[string]any{"targetDeviceId": "dev_a", "forceImmediate": true, "reason": "已核对"}, 200)
	if hoForce["awaitingStop"] != false || hoForce["handoffState"] != "handed_off" {
		t.Fatalf("expected forceImmediate release, got %+v", hoForce)
	}
	clA := call(ckAlice, http.MethodGet, "/api/collab/commands/claim?deviceId=dev_a", nil, 200)
	cmdsA := clA["commands"].([]any)
	if len(cmdsA) != 1 || !strings.Contains(cmdsA[0].(map[string]any)["payloadMarkdown"].(string), "未确认停止强行接管提示") {
		t.Fatalf("expected 1 start cmd with unconfirmed-stop warning, got %+v", cmdsA)
	}

	// Late cancel ack after stop_unconfirmed releases cleanly.
	t1b := call(ckAlice, http.MethodPost, "/api/collab/topics", map[string]any{"title": "迟到确认", "projectId": "proj-p", "docMarkdown": "导出"}, 201)
	id1b := t1b["id"].(string)
	call(ckAlice, http.MethodPost, "/api/collab/topics/"+id1b+"/dispatch", map[string]any{"requestId": "d1b", "tool": "codex", "deviceId": "dev_c"}, 201)
	clCb := call(ckCarol, http.MethodGet, "/api/collab/commands/claim?deviceId=dev_c", nil, 200)
	for _, raw := range clCb["commands"].([]any) {
		cm := raw.(map[string]any)
		if cm["topicId"] == id1b && cm["kind"] == "start" {
			call(ckCarol, http.MethodPost, "/api/collab/commands/"+cm["id"].(string)+"/ack", map[string]any{"deviceId": "dev_c", "status": "applied", "runId": "lc1b", "leaseId": "le1b", "contextVersion": 1}, 200)
		}
	}
	call(ckAlice, http.MethodPost, "/api/collab/topics/"+id1b+"/handoff", map[string]any{"targetDeviceId": "dev_a", "reason": "切换"}, 200)
	_ = store.DB.Exec("UPDATE collab_commands SET created_at = ? WHERE topic_id = ? AND kind = 'cancel'", time.Now().UTC().Add(-30*time.Second), id1b).Error
	sweepHandoffStopTimeouts(store)
	clCc := call(ckCarol, http.MethodGet, "/api/collab/commands/claim?deviceId=dev_c", nil, 200)
	for _, raw := range clCc["commands"].([]any) {
		cm := raw.(map[string]any)
		if cm["topicId"] == id1b && cm["kind"] == "cancel" {
			call(ckCarol, http.MethodPost, "/api/collab/commands/"+cm["id"].(string)+"/ack", map[string]any{"deviceId": "dev_c", "status": "applied"}, 200)
		}
	}
	det1b := call(ckAlice, http.MethodGet, "/api/collab/topics/"+id1b, nil, 200)
	if det1b["latestRun"].(map[string]any)["status"] != "queued" || det1b["handoffStopState"] != "stop_confirmed" {
		t.Fatalf("expected queued + stop_confirmed after late cancel ack, got status=%v stop=%v", det1b["latestRun"].(map[string]any)["status"], det1b["handoffStopState"])
	}
	call(ckAlice, http.MethodPut, "/api/collab/topics/"+id1, map[string]any{"status": "resolved"}, 200)
	call(ckAlice, http.MethodPut, "/api/collab/topics/"+id1b, map[string]any{"status": "resolved"}, 200)

	// ---- Issue #2: Offline reply blocks duplicate dispatch (concurrent) and stays scoped to the topic ----
	t2 := call(ckAlice, http.MethodPost, "/api/collab/topics", map[string]any{"title": "离线答复", "projectId": "proj-p", "docMarkdown": "导出 orders.csv"}, 201)
	id2 := t2["id"].(string)
	call(ckAlice, http.MethodPost, "/api/collab/topics/"+id2+"/loop-events", map[string]any{
		"eventId": "ev-q2", "kind": "question", "deviceId": "dev_a", "round": 1, "status": "waiting_human",
		"questionId": "q2", "question": "空结果要保留表头吗？",
	}, 200)
	_ = store.DB.Exec("UPDATE collab_devices SET status = 'offline', last_seen_at = ? WHERE id = 'dev_a'", time.Now().UTC().Add(-5*time.Minute)).Error
	call(ckBob, http.MethodPost, "/api/collab/topics/"+id2+"/questions/q2/reply", map[string]any{"reply": "请保留表头，确认格式 CSV", "requestId": "rep-2"}, 201)
	var wg sync.WaitGroup
	dupResults := make([]map[string]any, 2)
	dupCodes := make([]int, 2)
	for i, ck := range []*http.Cookie{ckAlice, ckBob} {
		wg.Add(1)
		go func(idx int, cookie *http.Cookie) {
			defer wg.Done()
			code, out, _ := callRaw(cookie, http.MethodPost, "/api/collab/topics/"+id2+"/dispatch", map[string]any{
				"requestId": fmt.Sprintf("dup-%d", idx), "tool": "codex", "deviceId": "dev_a",
			})
			dupCodes[idx], dupResults[idx] = code, out
		}(i, ck)
	}
	wg.Wait()
	for i := range 2 {
		if dupCodes[i] != 200 || dupResults[i]["alreadyActive"] != true || dupResults[i]["pendingReply"] != true || dupResults[i]["code"] != "pending_reply_waiting_device" {
			t.Fatalf("caller %d expected 200 alreadyActive+pendingReply, got code=%d body=%+v", i, dupCodes[i], dupResults[i])
		}
	}
	// Handoff to dev_c after reply is acked -> fresh start carries Bob's answer in promptMarkdown!
	call(ckAlice, http.MethodPost, "/api/collab/devices/heartbeat", map[string]any{"deviceId": "dev_a", "name": "设备 A", "tools": []string{"codex"}}, 200)
	clA2 := call(ckAlice, http.MethodGet, "/api/collab/commands/claim?deviceId=dev_a", nil, 200)
	var repCmdID string
	for _, raw := range clA2["commands"].([]any) {
		cm := raw.(map[string]any)
		if cm["topicId"] == id2 {
			if cm["kind"] != "reply" {
				t.Fatalf("expected only reply cmd for id2, got %+v", cm)
			}
			repCmdID = cm["id"].(string)
		}
	}
	if repCmdID == "" {
		t.Fatal("missing reply command on dev_a")
	}
	call(ckAlice, http.MethodPost, "/api/collab/commands/"+repCmdID+"/ack", map[string]any{"deviceId": "dev_a", "status": "applied", "runId": "la2", "leaseId": "lea2", "contextVersion": 1}, 200)
	_ = store.DB.Exec("UPDATE collab_devices SET status = 'offline', last_seen_at = ? WHERE id = 'dev_a'", time.Now().UTC().Add(-5*time.Minute)).Error
	// Offline running device after reply ack requires stop_unconfirmed check before forceImmediate release.
	ho2 := call(ckAlice, http.MethodPost, "/api/collab/topics/"+id2+"/handoff", map[string]any{"targetDeviceId": "dev_c", "reason": "离线转交"}, 200)
	if ho2["awaitingStop"] != true || ho2["handoffState"] != "stop_unconfirmed" {
		t.Fatalf("expected stop_unconfirmed on offline running handoff, got %+v", ho2)
	}
	call(ckAlice, http.MethodPost, "/api/collab/topics/"+id2+"/handoff", map[string]any{"targetDeviceId": "dev_c", "forceImmediate": true, "reason": "核对后强行接管"}, 200)
	clC2 := call(ckCarol, http.MethodGet, "/api/collab/commands/claim?deviceId=dev_c", nil, 200)
	var c2Prompt string
	for _, raw := range clC2["commands"].([]any) {
		cm := raw.(map[string]any)
		if cm["topicId"] == id2 && cm["kind"] == "start" {
			c2Prompt = cm["payloadMarkdown"].(string)
		}
	}
	if !strings.Contains(c2Prompt, "请保留表头，确认格式 CSV") || !strings.Contains(c2Prompt, "本次任务已确认的业务答复") {
		t.Fatalf("expected fresh handoff start to carry Bob's single-task reply, got:\n%s", c2Prompt)
	}
	call(ckAlice, http.MethodPut, "/api/collab/topics/"+id2, map[string]any{"status": "resolved"}, 200)

	// ---- Issue #6: Admin with incompatible Claude-only laptop still sees Carol's compatible Codex device ----
	call(ckAlice, http.MethodPost, "/api/collab/devices/heartbeat", map[string]any{"deviceId": "dev_a_claude", "name": "Claude本", "tools": []string{"claude"}}, 200)
	t6 := call(ckAlice, http.MethodPost, "/api/collab/topics", map[string]any{"title": "不兼容过滤", "projectId": "proj-p", "docMarkdown": "导出"}, 201)
	id6 := t6["id"].(string)
	call(ckAlice, http.MethodPost, "/api/collab/topics/"+id6+"/dispatch", map[string]any{"requestId": "d6", "tool": "codex", "deviceId": "dev_a"}, 201)
	det6A := call(ckAlice, http.MethodGet, "/api/collab/topics/"+id6, nil, 200)
	var aIDs []string
	for _, raw := range det6A["availableDevices"].([]any) {
		aIDs = append(aIDs, raw.(map[string]any)["id"].(string))
	}
	if len(aIDs) == 0 || aIDs[0] != "dev_c" {
		t.Fatalf("expected dev_c prioritized first for admin Alice, got %v", aIDs)
	}
	det6B := call(ckBob, http.MethodGet, "/api/collab/topics/"+id6, nil, 200)
	if len(det6B["availableDevices"].([]any)) != 0 {
		t.Fatalf("non-admin Bob must not see private devices, got %+v", det6B["availableDevices"])
	}
	// Dispatch without deviceId on fresh draft prioritizes compatible team device dev_c.
	t6b := call(ckAlice, http.MethodPost, "/api/collab/topics", map[string]any{"title": "首派筛选", "projectId": "proj-p", "docMarkdown": "导出"}, 201)
	d6b := call(ckAlice, http.MethodPost, "/api/collab/topics/"+t6b["id"].(string)+"/dispatch", map[string]any{"requestId": "d6b", "tool": "codex"}, 409)
	d6bDevs := d6b["devices"].([]any)
	if len(d6bDevs) != 1 || d6bDevs[0].(map[string]any)["id"] != "dev_c" {
		t.Fatalf("expected 409 device_required with compatible dev_c first, got %+v", d6b)
	}
	_ = store.DB.Exec("UPDATE collab_devices SET status = 'offline' WHERE id = 'dev_a_claude'").Error
	call(ckAlice, http.MethodPut, "/api/collab/topics/"+id6, map[string]any{"status": "resolved"}, 200)
	call(ckAlice, http.MethodPut, "/api/collab/topics/"+t6b["id"].(string), map[string]any{"status": "resolved"}, 200)

	// ---- Issue #3 & #4: Takeover request/accept, RBAC, concurrent 409, sourceRef dedup, inbox summary/forMe ----
	call(ckAlice, http.MethodPost, "/api/collab/devices/heartbeat", map[string]any{"deviceId": "dev_a", "name": "设备 A", "tools": []string{"codex"}}, 200)
	tg1 := call(ckBob, http.MethodPost, "/api/collab/topics", map[string]any{
		"title": "群消息交办", "projectId": "proj-p", "docMarkdown": "导出日报", "acceptanceCriteria": "含表头", "sourceRef": "chat:sess_1#2",
	}, 201)
	tg2 := call(ckBob, http.MethodPost, "/api/collab/topics", map[string]any{
		"title": "群消息交办", "projectId": "proj-p", "docMarkdown": "导出日报", "sourceRef": "chat:sess_1#2",
	}, 200)
	if tg1["id"] != tg2["id"] {
		t.Fatalf("expected sourceRef idempotent reuse, got %v vs %v", tg1["id"], tg2["id"])
	}
	id3 := tg1["id"].(string)
	// Viewer cannot request takeover.
	call(ckDave, http.MethodPost, "/api/collab/topics/"+id3+"/request-takeover", map[string]any{"assigneeUserId": alice.ID}, 403)
	// Bob assigns specifically to Alice -> Carol gets 403.
	call(ckBob, http.MethodPost, "/api/collab/topics/"+id3+"/request-takeover", map[string]any{"requestId": "to-1", "assigneeUserId": alice.ID, "note": "请帮忙执行"}, 201)
	// Alice's device has NOT been triggered before she accepts.
	clABefore := call(ckAlice, http.MethodGet, "/api/collab/commands/claim?deviceId=dev_a", nil, 200)
	for _, raw := range clABefore["commands"].([]any) {
		if raw.(map[string]any)["topicId"] == id3 {
			t.Fatalf("device A must not be triggered before Alice accepts: %+v", raw)
		}
	}
	call(ckCarol, http.MethodPost, "/api/collab/topics/"+id3+"/accept-takeover", map[string]any{"requestId": "at-c-403", "tool": "codex", "deviceId": "dev_c"}, 403)
	// Inbox separation: Alice sees forMe=true takeover_requested, Bob sees waiting_takeover in running, Dave sees forMe=false.
	inbA := call(ckAlice, http.MethodGet, "/api/collab/inbox?projectId=proj-p", nil, 200)
	inbB := call(ckBob, http.MethodGet, "/api/collab/inbox?projectId=proj-p", nil, 200)
	inbD := call(ckDave, http.MethodGet, "/api/collab/inbox?projectId=proj-p", nil, 200)
	if int(inbA["summary"].(map[string]any)["takeoverRequested"].(float64)) != 1 || int(inbA["summary"].(map[string]any)["mineCount"].(float64)) < 1 {
		t.Fatalf("unexpected Alice inbox summary: %+v", inbA["summary"])
	}
	bobInRunning := false
	for _, raw := range inbB["running"].([]any) {
		if raw.(map[string]any)["topicId"] == id3 && raw.(map[string]any)["category"] == "waiting_takeover" {
			bobInRunning = true
		}
	}
	if !bobInRunning {
		t.Fatalf("expected Bob waiting_takeover in running, got %+v", inbB)
	}
	for _, raw := range inbD["needsAction"].([]any) {
		if raw.(map[string]any)["forMe"] == true {
			t.Fatalf("viewer Dave must never have forMe=true, got %+v", raw)
		}
	}

	// Open duty takeover on a project with no owner (or via unassigned project): concurrent accept by Alice & Carol yields [201, 409].
	_ = store.PutProject(domain.Project{
		ID: "proj-duty", Key: "DUTY", Name: "值班项目", OwnerID: 0,
		Members: []domain.ProjectMember{
			{UserID: alice.ID, Role: "writer"},
			{UserID: bob.ID, Role: "writer"},
			{UserID: carol.ID, Role: "writer"},
		},
	})
	_ = defaultTenantStore.bindProjectTenant("proj-duty", tid1)
	td := call(ckBob, http.MethodPost, "/api/collab/topics", map[string]any{"title": "并发接单", "projectId": "proj-duty", "docMarkdown": "导出"}, 201)
	idd := td["id"].(string)
	call(ckBob, http.MethodPost, "/api/collab/topics/"+idd+"/request-takeover", map[string]any{"requestId": "to-d", "assigneeUserId": 0}, 201)
	// Bob with 0 devices gets 409 no_available_device and does NOT flip status from open.
	call(ckBob, http.MethodPost, "/api/collab/topics/"+idd+"/accept-takeover", map[string]any{"requestId": "at-b-0", "tool": "codex"}, 409)
	accCodes := make([]int, 2)
	var wg2 sync.WaitGroup
	for i, pair := range []struct {
		ck  *http.Cookie
		dev string
	}{{ckAlice, "dev_a"}, {ckCarol, "dev_c"}} {
		wg2.Add(1)
		go func(idx int, ck *http.Cookie, dev string) {
			defer wg2.Done()
			code, _, _ := callRaw(ck, http.MethodPost, "/api/collab/topics/"+idd+"/accept-takeover", map[string]any{
				"requestId": fmt.Sprintf("at-race-%d", idx), "tool": "codex", "deviceId": dev,
			})
			accCodes[idx] = code
		}(i, pair.ck, pair.dev)
	}
	wg2.Wait()
	slices.Sort(accCodes)
	if !slices.Equal(accCodes, []int{201, 409}) {
		t.Fatalf("expected concurrent accept-takeover [201, 409], got %v", accCodes)
	}
	cmdsD, _ := store.ListCollabCommands(idd, 20)
	if len(cmdsD) != 1 {
		t.Fatalf("expected exactly 1 start command after concurrent accept, got %d", len(cmdsD))
	}
}
