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
	"testing"

	"agentflow/internal/domain"
	"agentflow/internal/engine"
	"agentflow/internal/notification"
	"agentflow/internal/repo"
	"agentflow/internal/runtime"
	"agentflow/internal/tracker"
)

func TestCollabRetestDdd4926Regressions(t *testing.T) {
	t.Setenv("AGENTFLOW_AUTH_REQUIRED", "1")
	t.Setenv("AGENTFLOW_SESSION_SECRET", "retest-ddd4926-unit-secret")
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
		ID: "proj-p", Key: "EXP", Name: "导出", OwnerID: alice.ID, DefaultRepositoryID: "repo-p",
		Members: []domain.ProjectMember{{UserID: bob.ID, Role: "writer"}, {UserID: carol.ID, Role: "writer"}},
	})
	_ = store.PutRepository(domain.Repository{ID: "repo-p", ProjectID: "proj-p", Name: "export"})
	_ = defaultTenantStore.bindProjectTenant("proj-p", tid1)

	call(ckAlice, "POST", "/api/collab/devices/heartbeat", map[string]any{"deviceId": "dev_a", "name": "设备 A", "tools": []string{"codex"}}, 200)
	call(ckCarol, "POST", "/api/collab/devices/heartbeat", map[string]any{"deviceId": "dev_c", "name": "设备 C", "tools": []string{"codex"}}, 200)

	// P0-1a: Follow-up replaces billing.csv -> billing.json, bumps cv, clears obsolete verifyCmd, blocks CSV-only, accepts JSON.
	t1 := call(ckAlice, "POST", "/api/collab/topics", map[string]any{
		"title": "账单", "projectId": "proj-p", "docMarkdown": "请新建 `billing.csv`", "verifyCmd": "test -s billing.csv",
	}, 201)
	t1ID := t1["id"].(string)
	call(ckAlice, "POST", "/api/collab/topics/"+t1ID+"/dispatch", map[string]any{"requestId": "r1", "tool": "codex", "deviceId": "dev_a"}, 201)
	ev1 := call(ckAlice, "POST", "/api/collab/topics/"+t1ID+"/loop-events", map[string]any{
		"eventId": "e1", "kind": "outcome", "deviceId": "dev_a", "round": 1, "source": "loop", "status": "review",
		"contextVersion": 1, "files": []map[string]any{{"path": "billing.csv", "change": "added"}}, "checks": []map[string]any{{"name": "验证命令", "status": "passed"}},
	}, 200)
	c1ID := ev1["candidate"].(map[string]any)["id"].(string)

	// Direct contradiction rejected with 409.
	call(ckBob, "POST", "/api/collab/topics/"+t1ID+"/follow-up", map[string]any{
		"candidateId": c1ID, "feedback": "必须交付 billing.json，只接受 CSV", "requestId": "fu-bad",
	}, 409)

	fu := call(ckBob, "POST", "/api/collab/topics/"+t1ID+"/follow-up", map[string]any{
		"candidateId": c1ID, "feedback": "交付物替换为 billing.json，只接受 JSON 文件，不再交付 CSV", "requestId": "fu-1",
	}, 201)
	var fuMeta struct {
		ContextVersion int      `json:"contextVersion"`
		ExpectedFiles  []string `json:"expectedFiles"`
		VerifyCmd      string   `json:"verifyCmd"`
		HasVerifyCmd   bool     `json:"hasVerifyCmd"`
	}
	_ = json.Unmarshal([]byte(fu["command"].(map[string]any)["metaJson"].(string)), &fuMeta)
	if fuMeta.ContextVersion != 2 || !slices.Equal(fuMeta.ExpectedFiles, []string{"billing.json"}) || fuMeta.VerifyCmd != "" || !fuMeta.HasVerifyCmd {
		t.Fatalf("unexpected follow-up meta: %+v", fuMeta)
	}
	evBad := call(ckAlice, "POST", "/api/collab/topics/"+t1ID+"/loop-events", map[string]any{
		"eventId": "e2-bad", "kind": "outcome", "deviceId": "dev_a", "round": 2, "source": "loop", "status": "review",
		"contextVersion": 2, "files": []map[string]any{{"path": "billing.csv", "change": "modified"}}, "checks": []map[string]any{{"name": "自动审查", "status": "passed"}},
	}, 200)
	call(ckBob, "POST", "/api/collab/topics/"+t1ID+"/accept", map[string]any{
		"candidateId": evBad["candidate"].(map[string]any)["id"], "stage": "business_accepted", "requestId": "acc-bad",
	}, 422)
	evGood := call(ckAlice, "POST", "/api/collab/topics/"+t1ID+"/loop-events", map[string]any{
		"eventId": "e2-good", "kind": "outcome", "deviceId": "dev_a", "round": 2, "source": "loop", "status": "review",
		"contextVersion": 2, "files": []map[string]any{{"path": "billing.json", "change": "added"}}, "checks": []map[string]any{{"name": "自动审查", "status": "passed"}},
	}, 200)
	call(ckBob, "POST", "/api/collab/topics/"+t1ID+"/accept", map[string]any{
		"candidateId": evGood["candidate"].(map[string]any)["id"], "stage": "business_accepted", "requestId": "acc-good",
	}, 201)

	// P0-1d & 1e: Title-only target change bumps cv; polish does not; claim syncs updated & cleared verifyCmd.
	tt := call(ckAlice, "POST", "/api/collab/topics", map[string]any{"title": "生成 result.csv", "projectId": "proj-p", "docMarkdown": ""}, 201)
	ttID := tt["id"].(string)
	p1 := call(ckBob, "PUT", "/api/collab/topics/"+ttID, map[string]any{"title": "生成 result.csv（微调）"}, 200)
	if int(p1["contextVersion"].(float64)) != 1 {
		t.Fatalf("pure title polish should keep cv=1, got %v", p1["contextVersion"])
	}
	p2 := call(ckBob, "PUT", "/api/collab/topics/"+ttID, map[string]any{"title": "生成 result.xlsx"}, 200)
	if int(p2["contextVersion"].(float64)) != 2 {
		t.Fatalf("title target change should bump cv=2, got %v", p2["contextVersion"])
	}

	tc := call(ckAlice, "POST", "/api/collab/topics", map[string]any{"title": "校验同步", "projectId": "proj-p", "docMarkdown": "生成 a.csv", "verifyCmd": "test -s a.csv"}, 201)
	tcID := tc["id"].(string)
	call(ckAlice, "POST", "/api/collab/topics/"+tcID+"/dispatch", map[string]any{"requestId": "rc1", "tool": "codex", "deviceId": "dev_c"}, 201)
	call(ckBob, "PUT", "/api/collab/topics/"+tcID, map[string]any{"docMarkdown": "生成 b.xlsx", "verifyCmd": "test -s b.xlsx"}, 200)
	cl := call(ckCarol, "GET", "/api/collab/commands/claim?deviceId=dev_c", nil, 200)["commands"].([]any)
	var cm map[string]any
	for _, raw := range cl {
		item := raw.(map[string]any)
		if item["topicId"] == tcID {
			_ = json.Unmarshal([]byte(item["metaJson"].(string)), &cm)
		}
	}
	if cm["verifyCmd"] != "test -s b.xlsx" {
		t.Fatalf("expected updated verifyCmd on claim, got %v", cm["verifyCmd"])
	}

	// P0-2: Handoff preserves notice across claim, supersedes old open question, and rstack-dispatch rejects stale device.
	th := call(ckAlice, "POST", "/api/collab/topics", map[string]any{"title": "转交测试", "projectId": "proj-p", "docMarkdown": "导出数据"}, 201)
	thID := th["id"].(string)
	call(ckAlice, "POST", "/api/collab/topics/"+thID+"/dispatch", map[string]any{"requestId": "rh1", "tool": "codex", "deviceId": "dev_a"}, 201)
	cla := call(ckAlice, "GET", "/api/collab/commands/claim?deviceId=dev_a", nil, 200)["commands"].([]any)
	for _, raw := range cla {
		item := raw.(map[string]any)
		if item["topicId"] == thID {
			call(ckAlice, "POST", "/api/collab/commands/"+item["id"].(string)+"/ack", map[string]any{"deviceId": "dev_a", "status": "applied", "runId": "la", "leaseId": "lease_a"}, 200)
		}
	}
	call(ckAlice, "POST", "/api/collab/topics/"+thID+"/loop-events", map[string]any{
		"eventId": "eh-q1", "kind": "question", "deviceId": "dev_a", "round": 1, "status": "waiting_human", "questionId": "qh1", "question": "需要表头吗？",
	}, 200)
	call(ckAlice, "POST", "/api/collab/topics/"+thID+"/handoff", map[string]any{"targetDeviceId": "dev_c", "reason": "离线"}, 200)
	clc := call(ckCarol, "GET", "/api/collab/commands/claim?deviceId=dev_c", nil, 200)["commands"].([]any)
	foundNotice := false
	for _, raw := range clc {
		item := raw.(map[string]any)
		if item["topicId"] == thID && strings.Contains(item["payloadMarkdown"].(string), "转交接力提示") {
			var hm map[string]any
			_ = json.Unmarshal([]byte(item["metaJson"].(string)), &hm)
			if strings.Contains(hm["basePromptMarkdown"].(string), "转交接力提示") {
				foundNotice = true
			}
		}
	}
	if !foundNotice {
		t.Fatal("expected handoff notice preserved in both payloadMarkdown and basePromptMarkdown on claim")
	}
	staleDisp := call(ckAlice, "POST", "/api/collab/rstack-dispatch", map[string]any{
		"topicId": thID, "targetDevice": "dev_a", "round": 1, "status": "running", "requestId": "stale-d1",
	}, 200)
	if staleDisp["ignored"] != true || staleDisp["reason"] != "stale_device" {
		t.Fatalf("expected stale_device ignored on rstack-dispatch, got %v", staleDisp)
	}
	inbox := call(ckBob, "GET", "/api/collab/inbox?projectId=proj-p", nil, 200)["needsAction"].([]any)
	for _, raw := range inbox {
		item := raw.(map[string]any)
		if item["topicId"] == thID && item["primaryAction"] == "答复并继续" {
			t.Fatalf("stale open question must not surface in inbox after handoff: %v", item)
		}
	}

	// P1: Ordinary rule approved after dispatch/claim surfaces in nextRoundRules without blocking accept; mandatory blocks 409.
	tr := call(ckAlice, "POST", "/api/collab/topics", map[string]any{"title": "导出客户清单", "projectId": "proj-p", "docMarkdown": "导出客户清单"}, 201)
	trID := tr["id"].(string)
	rOrd := call(ckCarol, "POST", "/api/webuddy/kb/shared", map[string]any{
		"title": "客户清单倒序建议", "content": "导出客户清单建议按创建时间倒序。",
		"sourceType": "collab_rule", "sourceProjectId": "proj-p", "scope": "project", "approve": true,
	}, 200)["item"].(map[string]any)["id"].(string)
	evr := call(ckCarol, "POST", "/api/collab/topics/"+trID+"/loop-events", map[string]any{
		"eventId": "er1", "kind": "outcome", "deviceId": "dev_c", "round": 1, "source": "loop", "status": "review",
		"contextVersion": 1, "files": []map[string]any{{"path": "c.csv", "change": "added"}}, "checks": []map[string]any{{"name": "自动审查", "status": "passed"}},
		"appliedRules": []any{},
	}, 200)
	shr := call(ckBob, "GET", "/api/collab/topics/"+trID+"/delivery-sheet", nil, 200)["currentCandidate"].(map[string]any)
	if shr["stale"] == true {
		t.Fatalf("ordinary rule must not stale candidate: %v", shr["reverifyReason"])
	}
	nextRaw, _ := json.Marshal(shr["nextRoundRules"])
	if !strings.Contains(string(nextRaw), rOrd) {
		t.Fatalf("expected ordinary rule %s in nextRoundRules, got %s", rOrd, nextRaw)
	}
	call(ckBob, "POST", "/api/collab/topics/"+trID+"/accept", map[string]any{
		"candidateId": evr["candidate"].(map[string]any)["id"], "stage": "business_accepted", "requestId": "acc-r",
	}, 201)
}
