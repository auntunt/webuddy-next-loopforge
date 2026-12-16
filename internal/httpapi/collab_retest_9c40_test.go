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

func TestCollabRetest9c40Regressions(t *testing.T) {
	t.Setenv("AGENTFLOW_AUTH_REQUIRED", "1")
	t.Setenv("AGENTFLOW_SESSION_SECRET", "retest-9c40-unit-secret")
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
	call := func(ck *http.Cookie, method, path string, payload any, want int) map[string]any {
		t.Helper()
		var rdr *bytes.Reader
		if payload != nil {
			b, _ := json.Marshal(payload)
			rdr = bytes.NewReader(b)
		} else {
			rdr = bytes.NewReader(nil)
		}
		req := httptest.NewRequest(method, "http://example.com"+path, rdr)
		req.Header.Set("Origin", "http://example.com")
		if payload != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		if ck != nil {
			req.AddCookie(ck)
		}
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, req)
		if want != 0 && w.Code != want {
			t.Fatalf("%s %s: got %d want %d body=%s", method, path, w.Code, want, w.Body.String())
		}
		var out map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		return out
	}

	alice, ckAlice := register("alice", "甲")
	bob, ckBob := register("bob", "乙")
	carol, ckCarol := register("carol", "丙")
	tid1 := defaultTenantStore.activeTenantForUser(alice.ID, true)
	_ = defaultTenantStore.upsertMember(tid1, alice.ID, "owner")
	_ = defaultTenantStore.upsertMember(tid1, bob.ID, "member")
	_ = defaultTenantStore.upsertMember(tid1, carol.ID, "member")
	defaultTenantStore.mu.Lock()
	defaultTenantStore.state.UserActiveTenant[alice.ID] = tid1
	defaultTenantStore.state.UserActiveTenant[bob.ID] = tid1
	defaultTenantStore.state.UserActiveTenant[carol.ID] = tid1
	defaultTenantStore.mu.Unlock()
	_ = store.PutProject(domain.Project{
		ID: "proj-p", Key: "EXP", Name: "P", OwnerID: alice.ID,
		Members: []domain.ProjectMember{{UserID: bob.ID, Role: "writer"}, {UserID: carol.ID, Role: "writer"}},
	})
	_ = defaultTenantStore.bindProjectTenant("proj-p", tid1)

	call(ckAlice, "POST", "/api/collab/devices/heartbeat", map[string]any{"deviceId": "dev_a", "name": "设备 A", "tools": []string{"codex"}}, 200)
	call(ckCarol, "POST", "/api/collab/devices/heartbeat", map[string]any{"deviceId": "dev_c", "name": "设备 C", "tools": []string{"codex", "claude"}}, 200)

	// 1. Unchanged baseline HEAD & missing requested file cannot pass evidence gate.
	t1 := call(ckAlice, "POST", "/api/collab/topics", map[string]any{"title": "新建CSV", "projectId": "proj-p", "docMarkdown": "请新建 result.csv"}, 201)
	b1 := "/api/collab/topics/" + t1["id"].(string)
	ev1 := call(ckAlice, "POST", b1+"/loop-events", map[string]any{
		"eventId": "ev1-noop", "kind": "outcome", "deviceId": "dev_a", "round": 1, "source": "loop", "status": "review",
		"baselineCommit": "1111aaaa", "commitChanged": false, "commitOrRef": "1111aaaa",
		"summary": "No changes made.", "checks": []map[string]any{{"name": "自动审查", "status": "passed"}},
	}, 200)
	c1 := ev1["candidate"].(map[string]any)
	if c1["evidenceComplete"] == true {
		t.Fatalf("expected unchanged baseline HEAD rejected: %+v", c1)
	}
	acc1 := call(ckBob, "POST", b1+"/accept", map[string]any{"candidateId": c1["id"], "stage": "business_accepted", "requestId": "a1"}, 422)
	if !strings.Contains(fmt.Sprint(acc1["missing"]), "result.csv") {
		t.Fatalf("expected missing result.csv, got %+v", acc1)
	}

	// Consultation text_answer passes without code files.
	tc := call(ckAlice, "POST", "/api/collab/topics", map[string]any{"title": "咨询：权限方案", "projectId": "proj-p", "docMarkdown": "请问如何规划导出权限？"}, 201)
	bc := "/api/collab/topics/" + tc["id"].(string)
	evc := call(ckAlice, "POST", bc+"/loop-events", map[string]any{
		"eventId": "evc-1", "kind": "outcome", "round": 1, "source": "loop", "status": "review",
		"commitChanged": false, "deliveryKind": "text_answer", "summary": "建议按项目成员角色分级授权。",
		"checks": []map[string]any{{"name": "文字答复", "status": "passed"}},
	}, 200)
	if evc["candidate"].(map[string]any)["evidenceComplete"] != true {
		t.Fatalf("expected consultation answer allowed: %+v", evc["candidate"])
	}

	// 2. Title-only edit keeps contextVersion; doc edit bumps & blocks stale candidate + auto-queues reverify; mid-run decision blocks accept.
	t2 := call(ckAlice, "POST", "/api/collab/topics", map[string]any{"title": "导出CSV", "projectId": "proj-p", "docMarkdown": "生成 result.csv"}, 201)
	b2 := "/api/collab/topics/" + t2["id"].(string)
	call(ckAlice, "PUT", b2, map[string]any{"title": "导出CSV（微调标题）"}, 200)
	d2Title := call(ckAlice, "GET", b2, nil, 200)
	if int(d2Title["topic"].(map[string]any)["contextVersion"].(float64)) != 1 {
		t.Fatalf("title-only edit must not bump contextVersion: %+v", d2Title["topic"])
	}
	call(ckAlice, "POST", b2+"/dispatch", map[string]any{"requestId": "d2", "tool": "codex", "deviceId": "dev_a"}, 201)
	call(ckBob, "PUT", b2, map[string]any{"docMarkdown": "必须产生 result.xlsx", "verifyCmd": "test -s result.xlsx"}, 200)
	ev2 := call(ckAlice, "POST", b2+"/loop-events", map[string]any{
		"eventId": "ev2-v1", "kind": "outcome", "deviceId": "dev_a", "round": 1, "source": "loop", "status": "review",
		"contextVersion": 1, "files": []map[string]any{{"path": "result.csv", "change": "added"}},
		"checks": []map[string]any{{"name": "验证命令", "status": "passed"}},
	}, 200)
	c2 := ev2["candidate"].(map[string]any)
	if int(c2["contextVersion"].(float64)) != 1 {
		t.Fatalf("candidate must preserve adopted contextVersion=1, got %+v", c2["contextVersion"])
	}
	call(ckBob, "POST", b2+"/accept", map[string]any{"candidateId": c2["id"], "stage": "business_accepted", "requestId": "a2"}, 409)
	d2After := call(ckAlice, "GET", b2, nil, 200)
	reverifyQueued := false
	for _, raw := range d2After["commands"].([]any) {
		cm := raw.(map[string]any)
		if cm["kind"] == "continue" && cm["status"] == "queued" && strings.Contains(fmt.Sprint(cm["requestId"]), "reverify:") {
			reverifyQueued = true
		}
	}
	if !reverifyQueued {
		t.Fatalf("expected auto-queued reverify continue command")
	}

	// Mid-run formal decision (DecidedAt < candidate.CreatedAt) blocks accept.
	t2d := call(ckAlice, "POST", "/api/collab/topics", map[string]any{"title": "执行中决议", "projectId": "proj-p", "docMarkdown": "导出"}, 201)
	b2d := "/api/collab/topics/" + t2d["id"].(string)
	call(ckAlice, "POST", b2d+"/dispatch", map[string]any{"requestId": "d2d", "tool": "codex", "deviceId": "dev_a"}, 201)
	time.Sleep(20 * time.Millisecond)
	call(ckAlice, "POST", b2d+"/entries", map[string]any{"kind": "comment", "stance": "decision", "summary": "精度", "bodyMarkdown": "保留两位小数"}, 201)
	time.Sleep(20 * time.Millisecond)
	ev2d := call(ckAlice, "POST", b2d+"/loop-events", map[string]any{
		"eventId": "ev2d-1", "kind": "outcome", "deviceId": "dev_a", "round": 1, "source": "loop", "status": "review",
		"contextVersion": 1, "files": []map[string]any{{"path": "a.csv", "change": "added"}},
		"checks": []map[string]any{{"name": "验证命令", "status": "passed"}},
	}, 200)
	call(ckBob, "POST", b2d+"/accept", map[string]any{"candidateId": ev2d["candidate"].(map[string]any)["id"], "stage": "business_accepted", "requestId": "a2d"}, 409)

	// 3. Tool mismatch rejected; ack(rejected) marks run failed + inbox needsAction + allows retry; handoff after applied mints start cmd.
	call(ckAlice, "POST", b2d+"/dispatch", map[string]any{"requestId": "d-tm", "tool": "claude", "deviceId": "dev_a"}, 409)
	t3 := call(ckAlice, "POST", "/api/collab/topics", map[string]any{"title": "拒单恢复", "projectId": "proj-p", "docMarkdown": "测试"}, 201)
	b3 := "/api/collab/topics/" + t3["id"].(string)
	call(ckAlice, "POST", b3+"/dispatch", map[string]any{"requestId": "d3-1", "tool": "codex", "deviceId": "dev_a"}, 201)
	cl3 := call(ckAlice, "GET", "/api/collab/commands/claim?deviceId=dev_a", nil, 200)
	var cmd3ID string
	for _, raw := range cl3["commands"].([]any) {
		cm := raw.(map[string]any)
		if cm["topicId"] == t3["id"] {
			cmd3ID = cm["id"].(string)
		}
	}
	if cmd3ID == "" {
		t.Fatalf("dev_a did not claim t3")
	}
	ack3 := call(ckAlice, "POST", "/api/collab/commands/"+cmd3ID+"/ack", map[string]any{"deviceId": "dev_a", "status": "rejected", "reason": "缺少本机工作区路径"}, 200)
	if !strings.Contains(fmt.Sprint(ack3["friendlyReason"]), "找不到项目目录") {
		t.Fatalf("unexpected friendlyReason: %+v", ack3)
	}
	d3 := call(ckBob, "GET", b3, nil, 200)
	if d3["latestRun"].(map[string]any)["status"] != "failed" {
		t.Fatalf("expected run failed after reject, got %+v", d3["latestRun"])
	}
	inbox := call(ckBob, "GET", "/api/collab/inbox?projectId=proj-p", nil, 200)
	foundInNeeds := false
	for _, raw := range inbox["needsAction"].([]any) {
		if raw.(map[string]any)["topicId"] == t3["id"] {
			foundInNeeds = true
		}
	}
	if !foundInNeeds {
		t.Fatalf("rejected topic missing from inbox.needsAction: %+v", inbox)
	}
	retry3 := call(ckAlice, "POST", b3+"/dispatch", map[string]any{"requestId": "d3-2", "tool": "codex"}, 201)
	if retry3["alreadyActive"] == true {
		t.Fatalf("retry after reject returned alreadyActive")
	}

	// Handoff after applied gives C a command.
	t3h := call(ckAlice, "POST", "/api/collab/topics", map[string]any{"title": "接单转交", "projectId": "proj-p", "docMarkdown": "同步任务"}, 201)
	b3h := "/api/collab/topics/" + t3h["id"].(string)
	call(ckAlice, "POST", b3h+"/dispatch", map[string]any{"requestId": "d3h", "tool": "codex", "deviceId": "dev_a"}, 201)
	cl3h := call(ckAlice, "GET", "/api/collab/commands/claim?deviceId=dev_a", nil, 200)
	for _, raw := range cl3h["commands"].([]any) {
		cm := raw.(map[string]any)
		if cm["topicId"] == t3h["id"] {
			call(ckAlice, "POST", "/api/collab/commands/"+cm["id"].(string)+"/ack", map[string]any{"deviceId": "dev_a", "status": "applied", "runId": "l3h", "leaseId": "le3h", "contextVersion": 1}, 200)
		}
	}
	// Mark dev_a offline before offline handoff (matches retest_9c40d50.py F3d; live online handoff is verified in TestCollabRetest75ec8cdRegressions).
	if err := store.DB.Exec("UPDATE collab_devices SET last_seen_at = ?, status = 'offline' WHERE id = ?", time.Now().UTC().Add(-10*time.Minute), "dev_a").Error; err != nil {
		t.Fatalf("mark dev_a offline: %v", err)
	}
	// Offline running handoff without forceImmediate must wait (stop_unconfirmed) and enqueue cancel for dev_a.
	ho := call(ckAlice, "POST", b3h+"/handoff", map[string]any{"targetDeviceId": "dev_c", "reason": "离线"}, 200)
	if ho["mayHavePartialProgress"] != true || ho["awaitingStop"] != true || ho["handoffState"] != "stop_unconfirmed" {
		t.Fatalf("expected stop_unconfirmed awaitingStop on offline running handoff: %+v", ho)
	}
	clC0 := call(ckCarol, "GET", "/api/collab/commands/claim?deviceId=dev_c", nil, 200)
	for _, raw := range clC0["commands"].([]any) {
		if raw.(map[string]any)["topicId"] == t3h["id"] {
			t.Fatalf("expected dev_c to claim 0 before forceImmediate, got %+v", raw)
		}
	}
	// Explicit forceImmediate after review releases dev_c.
	hoForce := call(ckAlice, "POST", b3h+"/handoff", map[string]any{"targetDeviceId": "dev_c", "forceImmediate": true, "reason": "核对后强行接管"}, 200)
	if hoForce["awaitingStop"] != false || hoForce["mayHavePartialProgress"] != true {
		t.Fatalf("expected released forceImmediate handoff: %+v", hoForce)
	}
	clC := call(ckCarol, "GET", "/api/collab/commands/claim?deviceId=dev_c", nil, 200)
	gotC := 0
	for _, raw := range clC["commands"].([]any) {
		if raw.(map[string]any)["topicId"] == t3h["id"] {
			gotC++
		}
	}
	if gotC != 1 {
		t.Fatalf("expected dev_c to claim 1 command after applied handoff, got %d", gotC)
	}

	// 4. Promote after acceptance keeps formal decision; boilerplate receipt rejected; mandatory beats 6 ordinary rules & refreshes on claim & blocks stale accept.
	t4 := call(ckAlice, "POST", "/api/collab/topics", map[string]any{"title": "开票规则", "projectId": "proj-p", "docMarkdown": "开票"}, 201)
	b4 := "/api/collab/topics/" + t4["id"].(string)
	call(ckAlice, "POST", b4+"/entries", map[string]any{"kind": "comment", "stance": "decision", "summary": "抬头", "bodyMarkdown": "每次开票需填写采购方全称"}, 201)
	ev4 := call(ckAlice, "POST", b4+"/loop-events", map[string]any{
		"eventId": "ev4", "kind": "outcome", "round": 1, "source": "loop", "status": "review",
		"commitOrRef": "aaaa111", "files": []map[string]any{{"path": "inv.md", "change": "added"}},
		"checks": []map[string]any{{"name": "验证命令", "status": "passed"}},
	}, 200)
	accRec4 := call(ckBob, "POST", b4+"/accept", map[string]any{"candidateId": ev4["candidate"].(map[string]any)["id"], "stage": "business_accepted", "requestId": "a4"}, 201)
	call(ckAlice, "POST", b4+"/rules/promote", map[string]any{"sourceEntryId": accRec4["id"], "scope": "project", "approve": true}, 400)
	prom4 := call(ckAlice, "POST", b4+"/rules/promote", map[string]any{"scope": "project", "approve": true}, 201)
	if !strings.Contains(fmt.Sprint(prom4["item"].(map[string]any)["content"]), "每次开票需填写采购方全称") {
		t.Fatalf("expected formal decision promoted, got %+v", prom4["item"])
	}

	t4m := call(ckAlice, "POST", "/api/collab/topics", map[string]any{"title": "订单对账", "projectId": "proj-p", "docMarkdown": "导出订单对账"}, 201)
	b4m := "/api/collab/topics/" + t4m["id"].(string)
	call(ckAlice, "POST", b4m+"/dispatch", map[string]any{"requestId": "d4m", "tool": "codex", "deviceId": "dev_c"}, 201)
	for i := 1; i <= 6; i++ {
		call(ckAlice, "POST", "/api/webuddy/kb/shared", map[string]any{
			"title": fmt.Sprintf("普通规则%d", i), "content": fmt.Sprintf("订单对账导出说明%d", i),
			"sourceType": "collab_rule", "sourceProjectId": "proj-p", "scope": "project", "approve": true,
		}, 200)
	}
	rm := call(ckAlice, "POST", "/api/webuddy/kb/shared", map[string]any{
		"title": "强制脱敏", "content": "禁止输出手机号明文",
		"sourceType": "collab_rule", "sourceProjectId": "proj-p", "scope": "project", "approve": true, "mandatory": true,
	}, 200)
	rmID := rm["item"].(map[string]any)["id"].(string)
	cl4m := call(ckCarol, "GET", "/api/collab/commands/claim?deviceId=dev_c", nil, 200)
	hasM := false
	for _, raw := range cl4m["commands"].([]any) {
		cm := raw.(map[string]any)
		if cm["topicId"] == t4m["id"] && strings.Contains(fmt.Sprint(cm["metaJson"]), rmID) {
			hasM = true
		}
	}
	if !hasM {
		t.Fatalf("mandatory rule %s evicted or missing on claim", rmID)
	}
	ev4m := call(ckCarol, "POST", b4m+"/loop-events", map[string]any{
		"eventId": "ev4m", "kind": "outcome", "deviceId": "dev_c", "round": 1, "source": "loop", "status": "review",
		"commitOrRef": "bbbb222", "files": []map[string]any{{"path": "ord.csv", "change": "added"}},
		"checks": []map[string]any{{"name": "验证命令", "status": "passed"}}, "appliedRules": []any{},
	}, 200)
	call(ckBob, "POST", b4m+"/accept", map[string]any{"candidateId": ev4m["candidate"].(map[string]any)["id"], "stage": "business_accepted", "requestId": "a4m"}, 409)
}
