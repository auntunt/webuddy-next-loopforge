package httpapi

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/engine"
	"agentflow/internal/notification"
	"agentflow/internal/repo"
	"agentflow/internal/runtime"
	"agentflow/internal/tracker"
)

func TestCollabRetest75ec8cdRegressions(t *testing.T) {
	t.Setenv("AGENTFLOW_AUTH_REQUIRED", "1")
	t.Setenv("AGENTFLOW_SESSION_SECRET", "retest-75ec8cd-unit-secret")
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
	call := func(ck *http.Cookie, method, p string, payload any, want int) map[string]any {
		t.Helper()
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
		if want != 0 && w.Code != want {
			t.Fatalf("%s %s: got %d want %d body=%s", method, p, w.Code, want, w.Body.String())
		}
		var out map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		return out
	}

	alice, ckAlice := register("alice", "甲")
	bob, ckBob := register("bob", "乙")
	carol, ckCarol := register("carol", "丙")
	dave, ckDave := register("dave", "只读")
	tid1 := defaultTenantStore.activeTenantForUser(alice.ID, true)
	_ = defaultTenantStore.upsertMember(tid1, alice.ID, "owner")
	_ = defaultTenantStore.upsertMember(tid1, bob.ID, "member")
	_ = defaultTenantStore.upsertMember(tid1, carol.ID, "member")
	_ = defaultTenantStore.upsertMember(tid1, dave.ID, "member")
	defaultTenantStore.mu.Lock()
	defaultTenantStore.state.UserActiveTenant[alice.ID] = tid1
	defaultTenantStore.state.UserActiveTenant[bob.ID] = tid1
	defaultTenantStore.state.UserActiveTenant[carol.ID] = tid1
	defaultTenantStore.state.UserActiveTenant[dave.ID] = tid1
	defaultTenantStore.mu.Unlock()
	_ = store.PutProject(domain.Project{
		ID: "proj-p", Key: "EXP", Name: "导出", OwnerID: alice.ID, DefaultRepositoryID: "repo-p",
		Members: []domain.ProjectMember{
			{UserID: bob.ID, Role: "writer"},
			{UserID: carol.ID, Role: "writer"},
			{UserID: dave.ID, Role: "viewer"},
		},
	})
	_ = store.PutRepository(domain.Repository{ID: "repo-p", ProjectID: "proj-p", Name: "export"})
	_ = defaultTenantStore.bindProjectTenant("proj-p", tid1)

	call(ckAlice, http.MethodPost, "/api/collab/devices/heartbeat", map[string]any{"deviceId": "dev_a", "name": "设备 A", "tools": []string{"codex"}}, 200)
	call(ckCarol, http.MethodPost, "/api/collab/devices/heartbeat", map[string]any{"deviceId": "dev_c", "name": "设备 C", "tools": []string{"codex"}}, 200)

	// 1. P0-1: Pure-format JSON-only follow-up blocks CSV-only and allows JSON + source/test files.
	t1 := call(ckAlice, http.MethodPost, "/api/collab/topics", map[string]any{
		"title": "纯格式约束", "projectId": "proj-p", "docMarkdown": "请新建 `plain1.csv`",
	}, 201)
	id1 := t1["id"].(string)
	ev1 := call(ckCarol, http.MethodPost, "/api/collab/topics/"+id1+"/loop-events", map[string]any{
		"eventId": "e1-v1", "kind": "outcome", "deviceId": "dev_c", "round": 1, "source": "loop", "status": "review",
		"contextVersion": 1, "files": []map[string]any{{"path": "plain1.csv", "change": "added"}},
		"checks": []map[string]any{{"name": "自动审查", "status": "passed"}},
	}, 200)
	v1ID := ev1["candidate"].(map[string]any)["id"].(string)
	call(ckBob, http.MethodPost, "/api/collab/topics/"+id1+"/follow-up", map[string]any{
		"candidateId": v1ID, "feedback": "请改成 JSON，只接受 JSON，不再交付 CSV。", "requestId": "fu-1",
	}, 201)
	evBad := call(ckCarol, http.MethodPost, "/api/collab/topics/"+id1+"/loop-events", map[string]any{
		"eventId": "e1-bad", "kind": "outcome", "deviceId": "dev_c", "round": 2, "source": "loop", "status": "review",
		"contextVersion": 2, "files": []map[string]any{{"path": "plain1.csv", "change": "modified"}},
		"checks": []map[string]any{{"name": "自动审查", "status": "passed"}},
	}, 200)
	badCand := evBad["candidate"].(map[string]any)
	if badCand["evidenceComplete"] == true {
		t.Fatalf("expected evidenceComplete=false for CSV-only update, got %+v", badCand)
	}
	errRes := call(ckBob, http.MethodPost, "/api/collab/topics/"+id1+"/accept", map[string]any{
		"candidateId": badCand["id"], "stage": "business_accepted", "requestId": "acc-bad",
	}, 422)
	if errRes["code"] != "evidence_incomplete" {
		t.Fatalf("expected evidence_incomplete, got %+v", errRes)
	}
	evOk := call(ckCarol, http.MethodPost, "/api/collab/topics/"+id1+"/loop-events", map[string]any{
		"eventId": "e1-ok", "kind": "outcome", "deviceId": "dev_c", "round": 3, "source": "loop", "status": "review",
		"contextVersion": 2, "files": []map[string]any{
			{"path": "output.json", "change": "added"},
			{"path": "export.py", "change": "added"},
			{"path": "test_export.py", "change": "added"},
		},
		"checks": []map[string]any{{"name": "自动审查", "status": "passed"}},
	}, 200)
	okCand := evOk["candidate"].(map[string]any)
	call(ckBob, http.MethodPost, "/api/collab/topics/"+id1+"/accept", map[string]any{
		"candidateId": okCand["id"], "stage": "business_accepted", "requestId": "acc-ok",
	}, 201)

	// 2. P0-1 plainboth: JSON + updated CSV blocked.
	tBoth := call(ckAlice, http.MethodPost, "/api/collab/topics", map[string]any{
		"title": "同时交双文件", "projectId": "proj-p", "docMarkdown": "请新建 `plainboth.csv`",
	}, 201)
	idBoth := tBoth["id"].(string)
	evB1 := call(ckCarol, http.MethodPost, "/api/collab/topics/"+idBoth+"/loop-events", map[string]any{
		"eventId": "eb-1", "kind": "outcome", "deviceId": "dev_c", "round": 1, "source": "loop", "status": "review",
		"contextVersion": 1, "files": []map[string]any{{"path": "plainboth.csv", "change": "added"}},
		"checks": []map[string]any{{"name": "自动审查", "status": "passed"}},
	}, 200)
	call(ckBob, http.MethodPost, "/api/collab/topics/"+idBoth+"/follow-up", map[string]any{
		"candidateId": evB1["candidate"].(map[string]any)["id"], "feedback": "交付物替换为 plainboth.json，只接受 JSON，不再交付 CSV。", "requestId": "fu-b",
	}, 201)
	evBBad := call(ckCarol, http.MethodPost, "/api/collab/topics/"+idBoth+"/loop-events", map[string]any{
		"eventId": "eb-2", "kind": "outcome", "deviceId": "dev_c", "round": 2, "source": "loop", "status": "review",
		"contextVersion": 2, "files": []map[string]any{
			{"path": "plainboth.json", "change": "added"},
			{"path": "plainboth.csv", "change": "modified"},
		},
		"checks": []map[string]any{{"name": "自动审查", "status": "passed"}},
	}, 200)
	call(ckBob, http.MethodPost, "/api/collab/topics/"+idBoth+"/accept", map[string]any{
		"candidateId": evBBad["candidate"].(map[string]any)["id"], "stage": "business_accepted", "requestId": "acc-bbad",
	}, 422)

	// 3. P0-3 E3a: acceptanceCriteria edit keeps follow-up JSON contract, while doc target edit overrides it.
	t3 := call(ckAlice, http.MethodPost, "/api/collab/topics", map[string]any{
		"title": "补验收保留", "projectId": "proj-p", "docMarkdown": "请新建 `billing.csv`",
	}, 201)
	id3 := t3["id"].(string)
	call(ckAlice, http.MethodPost, "/api/collab/topics/"+id3+"/dispatch", map[string]any{
		"requestId": "d-3", "tool": "codex", "deviceId": "dev_c",
	}, 201)
	call(ckCarol, http.MethodGet, "/api/collab/commands/claim?deviceId=dev_c", nil, 200)
	ev3 := call(ckCarol, http.MethodPost, "/api/collab/topics/"+id3+"/loop-events", map[string]any{
		"eventId": "e3-1", "kind": "outcome", "deviceId": "dev_c", "round": 1, "source": "loop", "status": "review",
		"contextVersion": 1, "files": []map[string]any{{"path": "billing.csv", "change": "added"}},
		"checks": []map[string]any{{"name": "自动审查", "status": "passed"}},
	}, 200)
	call(ckBob, http.MethodPost, "/api/collab/topics/"+id3+"/follow-up", map[string]any{
		"candidateId": ev3["candidate"].(map[string]any)["id"], "feedback": "交付物替换为 billing.json，只接受 JSON，不再交付 CSV", "requestId": "fu-3",
	}, 201)
	call(ckBob, http.MethodPut, "/api/collab/topics/"+id3, map[string]any{"acceptanceCriteria": "必须包含 id 字段"}, 200)
	cl3 := call(ckCarol, http.MethodGet, "/api/collab/commands/claim?deviceId=dev_c", nil, 200)
	var meta3 struct {
		ContextVersion int      `json:"contextVersion"`
		ExpectedFiles  []string `json:"expectedFiles"`
		OnlyExts       []string `json:"onlyExts"`
	}
	for _, raw := range cl3["commands"].([]any) {
		cm := raw.(map[string]any)
		if cm["topicId"] == id3 {
			_ = json.Unmarshal([]byte(cm["metaJson"].(string)), &meta3)
		}
	}
	if meta3.ContextVersion != 3 || !slices.Equal(meta3.ExpectedFiles, []string{"billing.json"}) || !slices.Equal(meta3.OnlyExts, []string{"json"}) {
		t.Fatalf("expected billing.json JSON-only at v3, got %+v", meta3)
	}
	// Editing docMarkdown to a new concrete deliverable overrides the prior follow-up.
	call(ckBob, http.MethodPut, "/api/collab/topics/"+id3, map[string]any{"docMarkdown": "请新建 `final.xlsx`"}, 200)
	ev3Old := call(ckCarol, http.MethodPost, "/api/collab/topics/"+id3+"/loop-events", map[string]any{
		"eventId": "e3-old", "kind": "outcome", "deviceId": "dev_c", "round": 2, "source": "loop", "status": "review",
		"contextVersion": 4, "files": []map[string]any{{"path": "billing.json", "change": "added"}},
		"checks": []map[string]any{{"name": "自动审查", "status": "passed"}},
	}, 200)
	if ev3Old["candidate"].(map[string]any)["evidenceComplete"] == true {
		t.Fatalf("expected doc edit final.xlsx to override prior billing.json follow-up")
	}

	// 4. P0-2: Live handoff holds C in awaiting_stop until A acks cancel without overwriting C's run.
	tHo := call(ckAlice, http.MethodPost, "/api/collab/topics", map[string]any{
		"title": "在线转交", "projectId": "proj-p", "docMarkdown": "请新建 `result.csv`",
	}, 201)
	idHo := tHo["id"].(string)
	call(ckAlice, http.MethodPost, "/api/collab/topics/"+idHo+"/dispatch", map[string]any{
		"requestId": "d-ho", "tool": "codex", "deviceId": "dev_a",
	}, 201)
	clA := call(ckAlice, http.MethodGet, "/api/collab/commands/claim?deviceId=dev_a", nil, 200)
	cmdA := clA["commands"].([]any)[0].(map[string]any)["id"].(string)
	call(ckAlice, http.MethodPost, "/api/collab/commands/"+cmdA+"/ack", map[string]any{
		"deviceId": "dev_a", "status": "applied", "runId": "loop_a", "leaseId": "lease_a", "contextVersion": 1,
	}, 200)
	ho := call(ckAlice, http.MethodPost, "/api/collab/topics/"+idHo+"/handoff", map[string]any{
		"targetDeviceId": "dev_c", "reason": "在线切换",
	}, 200)
	if ho["awaitingStop"] != true || ho["handoffState"] != "stopping_old_device" {
		t.Fatalf("expected awaitingStop=true, got %+v", ho)
	}
	// C must not claim while A hasn't stopped.
	clCEarly := call(ckCarol, http.MethodGet, "/api/collab/commands/claim?deviceId=dev_c", nil, 200)
	for _, raw := range clCEarly["commands"].([]any) {
		if raw.(map[string]any)["topicId"] == idHo {
			t.Fatalf("C must not claim command before A acks cancel: %+v", raw)
		}
	}
	// A receives cancel command and acks applied.
	clACancel := call(ckAlice, http.MethodGet, "/api/collab/commands/claim?deviceId=dev_a", nil, 200)
	cancelID := ""
	for _, raw := range clACancel["commands"].([]any) {
		cm := raw.(map[string]any)
		if cm["topicId"] == idHo && cm["kind"] == "cancel" {
			cancelID = cm["id"].(string)
		}
	}
	if cancelID == "" {
		t.Fatalf("expected cancel command for dev_a, got %+v", clACancel)
	}
	call(ckAlice, http.MethodPost, "/api/collab/commands/"+cancelID+"/ack", map[string]any{
		"deviceId": "dev_a", "status": "applied",
	}, 200)
	detHo := call(ckAlice, http.MethodGet, "/api/collab/topics/"+idHo, nil, 200)
	lr := detHo["latestRun"].(map[string]any)
	if lr["status"] != "queued" || lr["targetDevice"] != "dev_c" {
		t.Fatalf("expected latestRun queued on dev_c after cancel ack, got %+v", lr)
	}
	if detHo["canHandoff"] != true {
		t.Fatalf("expected alice canHandoff=true")
	}
	detDave := call(ckDave, http.MethodGet, "/api/collab/topics/"+idHo, nil, 200)
	if detDave["canHandoff"] != false {
		t.Fatalf("expected viewer dave canHandoff=false, got %v", detDave["canHandoff"])
	}
	clC := call(ckCarol, http.MethodGet, "/api/collab/commands/claim?deviceId=dev_c", nil, 200)
	cClaimed := 0
	for _, raw := range clC["commands"].([]any) {
		if raw.(map[string]any)["topicId"] == idHo && raw.(map[string]any)["kind"] == "start" {
			cClaimed++
		}
	}
	if cClaimed != 1 {
		t.Fatalf("expected dev_c to claim 1 start command after cancel ack, got %d", cClaimed)
	}

	// 5. P0-2: forceImmediate and >20s timeout release awaiting_stop.
	tTo := call(ckAlice, http.MethodPost, "/api/collab/topics", map[string]any{
		"title": "超时放行", "projectId": "proj-p", "docMarkdown": "导出",
	}, 201)
	idTo := tTo["id"].(string)
	call(ckAlice, http.MethodPost, "/api/collab/topics/"+idTo+"/dispatch", map[string]any{
		"requestId": "d-to", "tool": "codex", "deviceId": "dev_a",
	}, 201)
	clATo := call(ckAlice, http.MethodGet, "/api/collab/commands/claim?deviceId=dev_a", nil, 200)
	cmdATo := clATo["commands"].([]any)[0].(map[string]any)["id"].(string)
	call(ckAlice, http.MethodPost, "/api/collab/commands/"+cmdATo+"/ack", map[string]any{
		"deviceId": "dev_a", "status": "applied", "runId": "loop_to", "leaseId": "lease_to", "contextVersion": 1,
	}, 200)
	call(ckAlice, http.MethodPost, "/api/collab/topics/"+idTo+"/handoff", map[string]any{
		"targetDeviceId": "dev_c", "reason": "wait",
	}, 200)
	// Age cancel command past 20s and fetch topic -> GET is strictly read-only (must NOT release awaiting_stop).
	if err := store.DB.Exec("UPDATE collab_commands SET created_at = ? WHERE topic_id = ? AND kind = 'cancel'", time.Now().UTC().Add(-30*time.Second), idTo).Error; err != nil {
		t.Fatalf("age cancel cmd: %v", err)
	}
	detTo := call(ckAlice, http.MethodGet, "/api/collab/topics/"+idTo, nil, 200)
	if detTo["latestRun"].(map[string]any)["status"] != "stopping_old_device" || detTo["handoffStopState"] != "stop_unconfirmed" {
		t.Fatalf("expected GET to stay stopping_old_device with read-only stop_unconfirmed, got status=%v stopState=%v", detTo["latestRun"].(map[string]any)["status"], detTo["handoffStopState"])
	}
	if n := sweepHandoffStopTimeouts(store); n != 1 {
		t.Fatalf("expected background sweeper to transition 1 topic to stop_unconfirmed, got %d", n)
	}
	detTo2 := call(ckAlice, http.MethodGet, "/api/collab/topics/"+idTo, nil, 200)
	if detTo2["latestRun"].(map[string]any)["status"] != "stop_unconfirmed" {
		t.Fatalf("expected stop_unconfirmed after sweep, got %+v", detTo2["latestRun"])
	}

	// forceImmediate: true on retry releases stopping_old_device immediately; late cancel ack leaves dev_c running.
	tFi := call(ckAlice, http.MethodPost, "/api/collab/topics", map[string]any{
		"title": "强制放行", "projectId": "proj-p", "docMarkdown": "导出",
	}, 201)
	idFi := tFi["id"].(string)
	call(ckAlice, http.MethodPost, "/api/collab/topics/"+idFi+"/dispatch", map[string]any{
		"requestId": "d-fi", "tool": "codex", "deviceId": "dev_a",
	}, 201)
	clAFi := call(ckAlice, http.MethodGet, "/api/collab/commands/claim?deviceId=dev_a", nil, 200)
	cmdAFi := ""
	for _, raw := range clAFi["commands"].([]any) {
		cm := raw.(map[string]any)
		if cm["topicId"] == idFi {
			cmdAFi = cm["id"].(string)
		}
	}
	call(ckAlice, http.MethodPost, "/api/collab/commands/"+cmdAFi+"/ack", map[string]any{
		"deviceId": "dev_a", "status": "applied", "runId": "loop_fi", "leaseId": "lease_fi", "contextVersion": 1,
	}, 200)
	call(ckAlice, http.MethodPost, "/api/collab/topics/"+idFi+"/handoff", map[string]any{
		"targetDeviceId": "dev_c", "reason": "wait",
	}, 200)
	hoFi := call(ckAlice, http.MethodPost, "/api/collab/topics/"+idFi+"/handoff", map[string]any{
		"targetDeviceId": "dev_c", "forceImmediate": true, "reason": "force",
	}, 200)
	if hoFi["awaitingStop"] != false || hoFi["handoffState"] != "handed_off" {
		t.Fatalf("expected forceImmediate release, got %+v", hoFi)
	}
	clCFi := call(ckCarol, http.MethodGet, "/api/collab/commands/claim?deviceId=dev_c", nil, 200)
	cmdCFi := ""
	for _, raw := range clCFi["commands"].([]any) {
		cm := raw.(map[string]any)
		if cm["topicId"] == idFi {
			cmdCFi = cm["id"].(string)
		}
	}
	call(ckCarol, http.MethodPost, "/api/collab/commands/"+cmdCFi+"/ack", map[string]any{
		"deviceId": "dev_c", "status": "applied", "runId": "loop_c_fi", "leaseId": "lease_c_fi", "contextVersion": 1,
	}, 200)
	clACancelFi := call(ckAlice, http.MethodGet, "/api/collab/commands/claim?deviceId=dev_a", nil, 200)
	for _, raw := range clACancelFi["commands"].([]any) {
		cm := raw.(map[string]any)
		if cm["topicId"] == idFi && cm["kind"] == "cancel" {
			call(ckAlice, http.MethodPost, "/api/collab/commands/"+cm["id"].(string)+"/ack", map[string]any{
				"deviceId": "dev_a", "status": "applied",
			}, 200)
		}
	}
	detFi := call(ckAlice, http.MethodGet, "/api/collab/topics/"+idFi, nil, 200)
	lrFi := detFi["latestRun"].(map[string]any)
	if lrFi["status"] != "running" || lrFi["targetDevice"] != "dev_c" {
		t.Fatalf("late cancel ack must not overwrite dev_c running state, got %+v", lrFi)
	}
}
