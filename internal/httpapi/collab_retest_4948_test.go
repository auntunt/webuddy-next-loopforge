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

func TestCollabRetest4948Regressions(t *testing.T) {
	t.Setenv("AGENTFLOW_AUTH_REQUIRED", "1")
	t.Setenv("AGENTFLOW_SESSION_SECRET", "retest-4948-unit-secret")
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
		req.RemoteAddr = fmt.Sprintf("10.99.0.%d:12345", regIdx)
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
		return domain.User{}, nil
	}
	call := func(ck *http.Cookie, method, path string, body any, want int) map[string]any {
		t.Helper()
		var rdr *bytes.Reader
		if body != nil {
			raw, _ := json.Marshal(body)
			rdr = bytes.NewReader(raw)
		} else {
			rdr = bytes.NewReader(nil)
		}
		req := httptest.NewRequest(method, "http://example.com"+path, rdr)
		req.Header.Set("Origin", "http://example.com")
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		if ck != nil {
			req.AddCookie(ck)
		}
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, req)
		if want > 0 && w.Code != want {
			t.Fatalf("%s %s: got %d want %d: %s", method, path, w.Code, want, w.Body.String())
		}
		var out map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		return out
	}

	alice, ckAlice := register("alice-r", "甲")
	bob, ckBob := register("bob-r", "乙")
	carol, ckCarol := register("carol-r", "丙")
	eve, ckEve := register("eve-r", "戊")

	tid1 := defaultTenantStore.activeTenantForUser(alice.ID, true)
	tid2 := defaultTenantStore.activeTenantForUser(eve.ID, false)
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
	_ = store.PutProject(domain.Project{ID: "proj-q", Key: "OTH", Name: "Q", OwnerID: alice.ID})
	_ = defaultTenantStore.bindProjectTenant("proj-p", tid1)
	_ = defaultTenantStore.bindProjectTenant("proj-q", tid1)
	_ = tid2

	// 1. Friendly 400 on stringified budget & negative values (no raw Go JSON error).
	top := call(ckAlice, "POST", "/api/collab/topics", map[string]any{"title": "保存测试", "projectId": "proj-p", "docMarkdown": "v1"}, 201)
	tid := top["id"].(string)
	badStr := call(ckAlice, "PUT", "/api/collab/topics/"+tid, map[string]any{"maxAttempts": "3"}, 400)
	if errMsg := fmt.Sprint(badStr["error"]); strings.Contains(errMsg, "cannot unmarshal") || !strings.Contains(errMsg, "整数") {
		t.Fatalf("expected friendly int error, got %q", errMsg)
	}
	call(ckAlice, "PUT", "/api/collab/topics/"+tid, map[string]any{"maxAttempts": -1}, 400)
	okSave := call(ckAlice, "PUT", "/api/collab/topics/"+tid, map[string]any{"docMarkdown": "v2", "maxAttempts": 4, "maxDurationSec": 900}, 200)
	savedUpdatedAt := okSave["updatedAt"].(string)

	// 2. Dispatch with 0 devices -> 409 no_available_device (does not create active orphan).
	noDev := call(ckAlice, "POST", "/api/collab/topics/"+tid+"/dispatch", map[string]any{"requestId": "req-0", "tool": "codex"}, 409)
	if noDev["code"] != "no_available_device" {
		t.Fatalf("want no_available_device, got %v", noDev)
	}

	// Register 1 owned online device -> auto-matches and preserves doc updatedAt!
	call(ckAlice, "POST", "/api/collab/devices/heartbeat", map[string]any{"deviceId": "dev_a", "name": "设备 A", "tools": []string{"codex"}}, 200)
	time.Sleep(10 * time.Millisecond)
	// Tool mismatch (claude requested, only codex available) -> 409 tool_not_supported with empty compatible device list.
	mismatch := call(ckAlice, "POST", "/api/collab/topics/"+tid+"/dispatch", map[string]any{"requestId": "req-mm", "tool": "claude"}, 409)
	if mismatch["code"] != "tool_not_supported" || len(mismatch["devices"].([]any)) != 0 {
		t.Fatalf("want tool_not_supported with 0 compatible devices on tool mismatch, got %v", mismatch)
	}
	disp1 := call(ckAlice, "POST", "/api/collab/topics/"+tid+"/dispatch", map[string]any{"requestId": "req-1", "tool": "codex"}, 201)
	if disp1["targetDeviceId"] != "dev_a" || disp1["hasRules"] != true {
		t.Fatalf("unexpected auto-match dispatch: %v", disp1)
	}
	afterDisp := call(ckAlice, "GET", "/api/collab/topics/"+tid, nil, 200)
	if got := afterDisp["topic"].(map[string]any)["updatedAt"].(string); got != savedUpdatedAt {
		t.Fatalf("dispatch mutated doc updatedAt: before=%s after=%s", savedUpdatedAt, got)
	}

	// Multiple owned online devices -> 409 device_required with candidate list.
	call(ckAlice, "POST", "/api/collab/devices/heartbeat", map[string]any{"deviceId": "dev_a2", "name": "设备 A2", "tools": []string{"codex"}}, 200)
	topM := call(ckAlice, "POST", "/api/collab/topics", map[string]any{"title": "多设备", "projectId": "proj-p"}, 201)
	multi := call(ckAlice, "POST", "/api/collab/topics/"+topM["id"].(string)+"/dispatch", map[string]any{"requestId": "req-m", "tool": "codex"}, 409)
	if multi["code"] != "device_required" || len(multi["devices"].([]any)) != 2 {
		t.Fatalf("want device_required with 2 devices, got %v", multi)
	}
	_ = store.DB.Exec("UPDATE collab_devices SET last_seen_at = ? WHERE id = ?", time.Now().UTC().Add(-10*time.Minute), "dev_a2").Error

	// 2b. Orphan unassigned recovery preserves original requestId.
	call(ckCarol, "POST", "/api/collab/devices/heartbeat", map[string]any{"deviceId": "dev_c", "name": "设备 C", "tools": []string{"codex"}}, 200)
	topRec := call(ckAlice, "POST", "/api/collab/topics", map[string]any{"title": "孤儿恢复", "projectId": "proj-p"}, 201)
	recID := topRec["id"].(string)
	runOrph, _ := store.CreateCollabDispatchRun(domain.CollabDispatchRun{ID: "cdr_orph", RequestID: "orig-req-1", TopicID: recID, Round: 1, Status: "queued", Verdict: "queued"})
	_, _ = store.CreateCollabCommand(domain.CollabCommand{ID: "cmd_orph", TopicID: recID, RequestID: "orig-req-1", Kind: "start", Status: "queued", TargetDeviceID: "", TargetRunID: runOrph.ID, TargetRound: 1, Tool: "codex"})
	_ = store.DB.Exec("UPDATE collab_topics SET active_run_id = ?, active_round = 1 WHERE id = ?", runOrph.ID, recID).Error
	recResp := call(ckCarol, "POST", "/api/collab/topics/"+recID+"/dispatch", map[string]any{"requestId": "retry-req", "tool": "codex", "deviceId": "dev_c"}, 200)
	if recResp["recovered"] != true || recResp["command"].(map[string]any)["requestId"] != "orig-req-1" {
		t.Fatalf("orphan recovery did not preserve requestId: %v", recResp)
	}

	// 2c. C1: Unassigned handoff & offline assigned handoff.
	topOrph := call(ckAlice, "POST", "/api/collab/topics", map[string]any{"title": "未绑定转交", "projectId": "proj-p"}, 201)
	orphID := topOrph["id"].(string)
	_, _ = store.CreateCollabCommand(domain.CollabCommand{ID: "cmd_unassigned", TopicID: orphID, RequestID: "req-un-1", Kind: "start", Status: "queued", TargetDeviceID: "", TargetRound: 1, Tool: "codex"})
	call(ckAlice, "POST", "/api/collab/topics/"+orphID+"/handoff", map[string]any{"targetDeviceId": "dev_c", "reason": "assign"}, 200)
	claimC := call(ckCarol, "GET", "/api/collab/commands/claim?deviceId=dev_c", nil, 200)["commands"].([]any)
	foundUn := false
	for _, raw := range claimC {
		cm := raw.(map[string]any)
		if cm["topicId"] == orphID && cm["requestId"] == "req-un-1" {
			foundUn = true
		}
	}
	if !foundUn {
		t.Fatalf("dev_c did not claim unassigned command with preserved requestId: %v", claimC)
	}

	// 3. Defense against legacy client reusing resolved questionId for a different prompt.
	topQ := call(ckAlice, "POST", "/api/collab/topics", map[string]any{"title": "连续提问防御", "projectId": "proj-p"}, 201)
	qBase := "/api/collab/topics/" + topQ["id"].(string)
	call(ckAlice, "POST", qBase+"/loop-events", map[string]any{"eventId": "evq1", "kind": "question", "status": "waiting_human", "round": 1, "questionId": "q_same", "question": "空结果要保留表头吗？"}, 200)
	rep := call(ckBob, "POST", qBase+"/questions/q_same/reply", map[string]any{"reply": "保留表头"}, 201)
	call(ckAlice, "POST", "/api/collab/commands/"+rep["command"].(map[string]any)["id"].(string)+"/ack", map[string]any{"deviceId": "dev_a", "status": "applied"}, 200)
	call(ckAlice, "POST", qBase+"/loop-events", map[string]any{"eventId": "evq2", "kind": "question", "status": "waiting_human", "round": 1, "questionId": "q_same", "question": "导出 CSV 还是 JSON？"}, 200)
	qDetail := call(ckBob, "GET", qBase, nil, 200)["questions"].([]any)
	openCount := 0
	for _, raw := range qDetail {
		if raw.(map[string]any)["status"] == "open" {
			openCount++
		}
	}
	if openCount != 1 || len(qDetail) != 2 {
		t.Fatalf("expected 2 questions (1 open), got total=%d open=%d (%v)", len(qDetail), openCount, qDetail)
	}

	// 4. Local-sample-only honesty + empty artifact 422 gate.
	topLoc := call(ckAlice, "POST", "/api/collab/topics", map[string]any{"title": "仅本地样例", "projectId": "proj-p"}, 201)
	locBase := "/api/collab/topics/" + topLoc["id"].(string)
	call(ckAlice, "POST", locBase+"/dispatch", map[string]any{"requestId": "req-loc", "tool": "codex", "deviceId": "dev_a"}, 201)
	// Empty artifact receipt rejected.
	evEmpty := call(ckAlice, "POST", locBase+"/loop-events", map[string]any{
		"eventId": "ev-empty", "kind": "outcome", "deviceId": "dev_a", "round": 1, "source": "loop", "status": "review",
		"summary": "无产物", "checks": []map[string]any{{"name": "unit", "status": "passed"}},
	}, 200)
	emptyCand := evEmpty["candidate"].(map[string]any)
	if emptyCand["verificationStatus"] != "unverified" {
		t.Fatalf("empty artifact candidate must stay unverified, got %v", emptyCand)
	}
	incErr := call(ckBob, "POST", locBase+"/accept", map[string]any{"candidateId": emptyCand["id"], "stage": "business_accepted"}, 422)
	if incErr["code"] != "evidence_incomplete" || !strings.Contains(fmt.Sprint(incErr["error"]), "产物文件或提交引用") {
		t.Fatalf("expected missing artifact detail, got %v", incErr)
	}
	// Real artifact with empty requiredTargetEnv -> tech_ready / 样例通过，可验收 -> 1 accept marks issue done.
	evOk := call(ckAlice, "POST", locBase+"/loop-events", map[string]any{
		"eventId": "ev-ok", "kind": "outcome", "deviceId": "dev_a", "round": 1, "source": "loop", "status": "review",
		"commitOrRef": "deadbeef", "targetEnv": "local_sample", "summary": "样例通过",
		"files": []map[string]any{{"path": "export.py", "change": "added"}}, "checks": []map[string]any{{"name": "unit", "status": "passed"}},
	}, 200)
	shLoc := call(ckBob, "GET", locBase+"/delivery-sheet", nil, 200)
	if shLoc["deliveryStage"] != "tech_ready" || !strings.Contains(fmt.Sprint(shLoc["nextGap"]), "样例通过，可验收") || strings.Contains(fmt.Sprint(shLoc["nextGap"]), "客户内网") {
		t.Fatalf("local-sample-only sheet mismatch: %v", shLoc)
	}
	okCandID := evOk["candidate"].(map[string]any)["id"].(string)
	// Return it and verify promoteTopicRule rejects returned receipt!
	fu := call(ckBob, "POST", locBase+"/follow-up", map[string]any{"candidateId": okCandID, "feedback": "退回检查"}, 201)
	retReceiptID := fu["receipt"].(map[string]any)["id"].(string)
	call(ckAlice, "POST", locBase+"/rules/promote", map[string]any{"sourceEntryId": retReceiptID, "scope": "project", "approve": true}, 400)

	// 5. Rule scope (C3) + rule drift re-verification + Shared KB visibility parity (C4).
	rExp := call(ckAlice, "POST", "/api/webuddy/kb/shared", map[string]any{
		"title": "导出规则", "content": "仅导出已核验记录", "sourceType": "collab_rule", "sourceProjectId": "proj-p", "scope": "project", "approve": true,
	}, 200)["item"].(map[string]any)
	rMand := call(ckAlice, "POST", "/api/webuddy/kb/shared", map[string]any{
		"title": "强制安全基线", "content": "禁止打印密钥", "sourceType": "collab_rule", "sourceProjectId": "proj-p", "scope": "project", "approve": true, "mandatory": true,
	}, 200)["item"].(map[string]any)
	rQ := call(ckAlice, "POST", "/api/webuddy/kb/shared", map[string]any{
		"title": "项目Q导出规则", "content": "SECRET_Q", "sourceType": "collab_rule", "sourceProjectId": "proj-q", "scope": "project", "approve": true,
	}, 200)["item"].(map[string]any)
	rExpired := call(ckAlice, "POST", "/api/webuddy/kb/shared", map[string]any{
		"title": "已过期规则", "content": "SECRET_EXP", "sourceType": "collab_rule", "sourceProjectId": "proj-p", "scope": "project", "approve": true, "expiresAt": "2020-01-01T00:00:00Z",
	}, 200)["item"].(map[string]any)

	// Unrelated task "设计登录界面" gets only rMand, NOT rExp!
	topLogin := call(ckCarol, "POST", "/api/collab/topics", map[string]any{"title": "设计登录界面", "projectId": "proj-p", "docMarkdown": "简约登录表单"}, 201)
	loginRules := call(ckCarol, "GET", "/api/collab/topics/"+topLogin["id"].(string), nil, 200)["rules"].([]any)
	if len(loginRules) != 1 || loginRules[0].(map[string]any)["id"] != rMand["id"] {
		t.Fatalf("unrelated topic rules wrong (want only mandatory): %v", loginRules)
	}
	// Project Q task does NOT get proj-p rules.
	topProjQ := call(ckAlice, "POST", "/api/collab/topics", map[string]any{"title": "导出报表", "projectId": "proj-q"}, 201)
	qRules := call(ckAlice, "GET", "/api/collab/topics/"+topProjQ["id"].(string), nil, 200)["rules"].([]any)
	for _, raw := range qRules {
		if raw.(map[string]any)["id"] == rExp["id"] || raw.(map[string]any)["id"] == rMand["id"] {
			t.Fatalf("proj-p rule leaked into proj-q: %v", qRules)
		}
	}
	// Candidate with applied rExp gets flagged needsReverify after rExp is revoked.
	call(ckAlice, "POST", locBase+"/loop-events", map[string]any{
		"eventId": "ev-r2", "kind": "outcome", "deviceId": "dev_a", "round": 2, "source": "loop", "status": "review",
		"commitOrRef": "cafebabe", "files": []map[string]any{{"path": "export.py", "change": "modified"}},
		"checks": []map[string]any{{"name": "unit", "status": "passed"}},
		"appliedRules": []map[string]any{{"id": rExp["id"], "version": 1, "title": "导出规则"}},
	}, 200)
	call(ckAlice, "POST", "/api/webuddy/kb/shared/"+rExp["id"].(string)+"/revoke", map[string]any{"reason": "replaced"}, 200)
	shDrift := call(ckBob, "GET", locBase+"/delivery-sheet", nil, 200)
	curDrift := shDrift["currentCandidate"].(map[string]any)
	if curDrift["needsReverify"] != true {
		t.Fatalf("expected needsReverify=true after applied rule revoked: %v", curDrift)
	}

	// Shared KB visibility parity: Bob (member of P, not Q) cannot see Q, revoked, or expired in general list.
	call(ckBob, "GET", "/api/webuddy/kb/shared?projectId=proj-q", nil, 403)
	bobAll := call(ckBob, "GET", "/api/webuddy/kb/shared", nil, 200)["items"].([]any)
	for _, raw := range bobAll {
		id := raw.(map[string]any)["id"].(string)
		if id == rQ["id"] || id == rExp["id"] || id == rExpired["id"] {
			t.Fatalf("general shared KB leaked forbidden/inactive item %s to bob", id)
		}
	}
	// Bob cannot revoke Q's rule; Eve (tenant 2) gets explicit 403 publishing into proj-p.
	call(ckBob, "POST", "/api/webuddy/kb/shared/"+rQ["id"].(string)+"/revoke", map[string]any{"reason": "nope"}, 403)
	call(ckEve, "POST", "/api/webuddy/kb/shared", map[string]any{"title": "跨租户", "content": "x", "sourceProjectId": "proj-p"}, 403)
}
