package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"agentflow/internal/companion"
	"agentflow/internal/domain"
	"agentflow/internal/engine"
	"agentflow/internal/notification"
	"agentflow/internal/repo"
	"agentflow/internal/runtime"
	"agentflow/internal/tracker"
)

type e2eNotifProvider struct {
	mu       sync.Mutex
	chats    []domain.BotChat
	messages []string
}

func (p *e2eNotifProvider) Sessions(context.Context, string, string) ([]domain.BotChat, error) {
	return p.chats, nil
}

func (p *e2eNotifProvider) Send(_ context.Context, _, _, _, content string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.messages = append(p.messages, content)
	return nil
}

func (p *e2eNotifProvider) snapshot() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]string, len(p.messages))
	copy(out, p.messages)
	return out
}

func runCmdInDir(t *testing.T, dir, name string, args ...string) string {
	t.Helper()
	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%s %v failed: %v\n%s", name, args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func TestCollabContinuitySection2E2E(t *testing.T) {
	t.Setenv("AGENTFLOW_AUTH_REQUIRED", "1")
	t.Setenv("AGENTFLOW_SESSION_SECRET", "collab-e2e-session-secret-only-for-test")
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
	notifProvider := &e2eNotifProvider{chats: []domain.BotChat{{ID: "chat-p", Name: "项目P测试群", Type: "group"}}}
	notifSvc.Provider = notifProvider

	srv := NewWithNotifications(store, engine.New(store, runtime.NewManager(filepath.Join(t.TempDir(), "workspaces"))), tracker.NewService(), "", "", notifSvc)
	ts := httptest.NewServer(srv)
	t.Cleanup(ts.Close)

	type traceStep struct {
		Step   string         `json:"step"`
		Actor  string         `json:"actor"`
		Detail map[string]any `json:"detail"`
	}
	var trace []traceStep
	record := func(step, actor string, detail map[string]any) {
		trace = append(trace, traceStep{Step: step, Actor: actor, Detail: detail})
	}

	regIdx := 0
	register := func(login, name string) (domain.User, *http.Cookie) {
		regIdx++
		body, _ := json.Marshal(map[string]any{"login": login, "password": "test-password-12345", "name": name})
		req := httptest.NewRequest(http.MethodPost, "http://example.com/api/auth/register", bytes.NewReader(body))
		req.RemoteAddr = fmt.Sprintf("10.10.0.%d:12345", regIdx)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", "http://example.com")
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("register %s failed: %d %s", login, w.Code, w.Body.String())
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
		return domain.User{}, nil
	}

	call := func(ck *http.Cookie, method, path string, body any, wantCode int) []byte {
		t.Helper()
		var rdr *bytes.Reader
		if body != nil {
			raw, err := json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}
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
		if wantCode > 0 && w.Code != wantCode {
			t.Fatalf("%s %s: got %d want %d: %s", method, path, w.Code, wantCode, w.Body.String())
		}
		return w.Body.Bytes()
	}

	callJSON := func(ck *http.Cookie, method, path string, body any, wantCode int) map[string]any {
		t.Helper()
		var out map[string]any
		raw := call(ck, method, path, body, wantCode)
		if err := json.Unmarshal(raw, &out); err != nil {
			t.Fatalf("%s %s invalid json: %v (%s)", method, path, err, raw)
		}
		return out
	}

	// Register 5 distinct users: 甲(owner/admin), 乙(member), 丙(member), 丁(outsider), 戊(tenant 2).
	alice, ckAlice := register("alice-e2e", "甲")
	bob, ckBob := register("bob-e2e", "乙")
	carol, ckCarol := register("carol-e2e", "丙")
	_, ckDave := register("dave-e2e", "丁")
	eve, ckEve := register("eve-e2e", "戊")

	tid1 := defaultTenantStore.activeTenantForUser(alice.ID, true)
	tid2 := defaultTenantStore.activeTenantForUser(eve.ID, false)
	if tid1 == tid2 {
		t.Fatalf("expected distinct tenants for alice and eve, both %s", tid1)
	}
	_ = defaultTenantStore.upsertMember(tid1, bob.ID, "member")
	_ = defaultTenantStore.upsertMember(tid1, carol.ID, "member")
	defaultTenantStore.mu.Lock()
	defaultTenantStore.state.UserActiveTenant[bob.ID] = tid1
	defaultTenantStore.state.UserActiveTenant[carol.ID] = tid1
	defaultTenantStore.mu.Unlock()

	// Prepare synthetic export Git repository with 3 sample rows: 已核验 A, 未核验 B, 已核验 C.
	repoDir := filepath.Join(t.TempDir(), "export-sample")
	if err := os.MkdirAll(repoDir, 0o755); err != nil {
		t.Fatal(err)
	}
	runCmdInDir(t, repoDir, "git", "init", "-b", "main")
	runCmdInDir(t, repoDir, "git", "config", "user.email", "test@webuddy.local")
	runCmdInDir(t, repoDir, "git", "config", "user.name", "Webuddy Test")
	sampleRows := `[
  {"id": "A", "name": "记录A", "verified": true},
  {"id": "B", "name": "记录B", "verified": false},
  {"id": "C", "name": "记录C", "verified": true}
]
`
	_ = os.WriteFile(filepath.Join(repoDir, "rows.json"), []byte(sampleRows), 0o644)
	_ = os.WriteFile(filepath.Join(repoDir, "README.md"), []byte("# Export Sample\n"), 0o644)
	runCmdInDir(t, repoDir, "git", "add", ".")
	runCmdInDir(t, repoDir, "git", "commit", "-m", "init sample fixture")

	// Create projects P, Q (tenant 1) and T2 (tenant 2).
	_ = store.PutProject(domain.Project{
		ID: "proj-p", Key: "EXP", Name: "P", OwnerID: alice.ID, DefaultRepositoryID: "repo-p",
		Members: []domain.ProjectMember{
			{UserID: bob.ID, Role: "writer"},
			{UserID: carol.ID, Role: "writer"},
		},
	})
	_ = store.PutProject(domain.Project{ID: "proj-q", Key: "OTH", Name: "Q", OwnerID: alice.ID})
	_ = store.PutProject(domain.Project{ID: "proj-t2", Key: "EXT", Name: "T2", OwnerID: eve.ID})
	_ = defaultTenantStore.bindProjectTenant("proj-p", tid1)
	_ = defaultTenantStore.bindProjectTenant("proj-q", tid1)
	_ = defaultTenantStore.bindProjectTenant("proj-t2", tid2)
	_ = store.PutRepository(domain.Repository{ID: "repo-p", ProjectID: "proj-p", Name: "export-sample", LocalPath: repoDir, CloneURL: "https://example.invalid/acme/export-sample.git"})

	// Issue a real Bearer PAT for 甲's real Companion instance (dev_a).
	tokResp := callJSON(ckAlice, "POST", "/api/auth/tokens", map[string]any{"name": "device-a-companion", "expiresInDays": 1}, 201)
	alicePAT, _ := tokResp["token"].(string)
	if alicePAT == "" {
		t.Fatalf("expected non-empty PAT from /api/auth/tokens: %v", tokResp)
	}
	compCfg := companion.DefaultConfig()
	compCfg.ServerURL = ts.URL
	compCfg.APIToken = alicePAT
	compCfg.DeviceID = "dev_a"
	compCfg.DeviceName = "设备 A"
	compCfg.RepoPaths["proj-p"] = repoDir
	compCfg.RepoPaths["repo-p"] = repoDir
	compA, err := companion.NewService(compCfg)
	if err != nil {
		t.Fatalf("companion.NewService: %v", err)
	}
	if err := compA.SendDeviceHeartbeat(t.Context()); err != nil {
		t.Fatalf("compA heartbeat over real HTTP failed: %v", err)
	}

	// Register Carol's device C for later authorized handoff test.
	call(ckCarol, "POST", "/api/collab/devices/heartbeat", map[string]any{"deviceId": "dev_c", "name": "设备 C", "os": "darwin", "arch": "arm64", "tools": []string{"codex"}}, 200)
	// Unauthorized hijack of dev_a by 乙 must fail with 403.
	call(ckBob, "POST", "/api/collab/devices/heartbeat", map[string]any{"deviceId": "dev_a", "name": "冒充 A"}, 403)
	call(ckBob, "GET", "/api/collab/commands/claim?deviceId=dev_a", nil, 403)

	// Step 1: 甲 creates draft topic in P (no linked issue yet, defaultRepositoryId inherited).
	topic := collabDecode[domain.CollabTopic](t, call(ckAlice, "POST", "/api/collab/topics", map[string]any{
		"title":              "支持批量导出",
		"projectId":          "proj-p",
		"status":             "draft",
		"docMarkdown":        "全部导出",
		"acceptanceCriteria": "仅导出已核验记录；空输入保留表头",
		"verifyCmd":          "python3 -m unittest discover -s . -p test_*.py",
	}, 201))
	if topic.ProjectID != "proj-p" || topic.RepositoryID != "repo-p" || topic.Status != "draft" || topic.LinkedIssueID != "" || topic.ContextVersion != 1 {
		t.Fatalf("unexpected created topic: %+v", topic)
	}
	base := "/api/collab/topics/" + topic.ID
	record("1_create_draft", "甲", map[string]any{"topicId": topic.ID, "projectId": topic.ProjectID, "repositoryId": topic.RepositoryID, "status": topic.Status, "linkedIssueId": topic.LinkedIssueID, "contextVersion": topic.ContextVersion})

	// Before adding a notification bot, detail honestly reports notificationConfigured: false.
	initDetail := callJSON(ckAlice, "GET", base, nil, 200)
	if cfg, _ := initDetail["notificationConfigured"].(bool); cfg {
		t.Fatalf("expected notificationConfigured=false before bot setup")
	}
	// Enable project test notification bot so we can verify real ProcessOne delivery + dedup.
	if err := store.SaveNotificationBot(domain.NotificationBot{
		ID: "bot-p", ProjectID: "proj-p", Name: "P-Bot", BotID: "wecom-test", Enabled: true,
		Target: &notifProvider.chats[0], SecretConfigured: true,
	}, "test-only-bot-secret"); err != nil {
		t.Fatalf("SaveNotificationBot: %v", err)
	}

	// Promote with NO saved decision must return 400 (cannot promote unsaved draft).
	call(ckAlice, "POST", base+"/rules/promote", map[string]any{"scope": "project", "approve": true}, 400)

	// Outsider 丁 cannot read topic.
	wOut := httptest.NewRecorder()
	reqOut := httptest.NewRequest("GET", "http://example.com"+base, nil)
	reqOut.AddCookie(ckDave)
	srv.ServeHTTP(wOut, reqOut)
	if wOut.Code != 403 && wOut.Code != 404 {
		t.Fatalf("expected outsider 丁 blocked (403/404), got %d", wOut.Code)
	}

	// Step 2: 乙 updates doc to V2 ("只导出已核验结果") and posts decision ("按第二版执行").
	staleUpdatedAt := topic.UpdatedAt.UTC().Format(time.RFC3339Nano)
	v2Topic := collabDecode[domain.CollabTopic](t, call(ckBob, "PUT", base, map[string]any{
		"docMarkdown":       "只导出已核验结果",
		"expectedUpdatedAt": staleUpdatedAt,
	}, 200))
	if v2Topic.ContextVersion != 2 {
		t.Fatalf("expected contextVersion=2, got %d", v2Topic.ContextVersion)
	}
	decEntry := collabDecode[domain.CollabEntry](t, call(ckBob, "POST", base+"/entries", map[string]any{
		"kind":         "comment",
		"stance":       "decision",
		"summary":      "仅导出已核验结果",
		"bodyMarkdown": "按第二版执行：仅导出已核验结果，排除未核验记录。",
	}, 201))

	// 甲 holding stale v1 gets 409 topic_conflict on /dispatch AND error on real Companion DropCollabTopic.
	conflictResp := callJSON(ckAlice, "POST", base+"/dispatch", map[string]any{
		"requestId":              "req-stale",
		"tool":                   "codex",
		"deviceId":               "dev_a",
		"expectedUpdatedAt":      staleUpdatedAt,
		"expectedContextVersion": 1,
	}, 409)
	if conflictResp["code"] != "topic_conflict" {
		t.Fatalf("expected topic_conflict, got %v", conflictResp)
	}
	if _, dErr := compA.DropCollabTopic(t.Context(), companion.CollabDropRequest{
		TopicID: topic.ID, WorkspacePath: repoDir, ExpectedUpdatedAt: staleUpdatedAt, ExpectedContextVersion: 1,
	}); dErr == nil {
		t.Fatalf("expected real Companion DropCollabTopic to reject stale v1")
	}

	// After refresh, 甲 dispatches with v2 -> 201, creates linked Issue, freezes V2 prompt (no V1 text).
	freshUpdatedAt := v2Topic.UpdatedAt.UTC().Format(time.RFC3339Nano)
	disp := callJSON(ckAlice, "POST", base+"/dispatch", map[string]any{
		"requestId":              "req-disp-1",
		"tool":                   "codex",
		"deviceId":               "dev_a",
		"expectedUpdatedAt":      freshUpdatedAt,
		"expectedContextVersion": 2,
	}, 201)
	prompt1, _ := disp["promptMarkdown"].(string)
	if strings.Contains(prompt1, "全部导出") || !strings.Contains(prompt1, "只导出已核验结果") || !strings.Contains(prompt1, "按第二版执行") {
		t.Fatalf("frozen prompt mixed/missed content: %s", prompt1)
	}
	linkedIssueMap := disp["linkedIssue"].(map[string]any)
	linkedIssueID := linkedIssueMap["id"].(string)
	if linkedIssueID != "iss_"+topic.ID {
		t.Fatalf("unexpected linkedIssueId: %s", linkedIssueID)
	}
	issObj, ok := store.Issue(linkedIssueID)
	if !ok || issObj.SOPMode != "none" || issObj.Status != "in_progress" {
		t.Fatalf("unexpected linked issue record: ok=%v %+v", ok, issObj)
	}
	// Repeat dispatch while active must return alreadyActive: true without bumping round.
	dupDisp := callJSON(ckAlice, "POST", base+"/dispatch", map[string]any{"requestId": "req-disp-dup", "tool": "codex"}, 200)
	if aa, _ := dupDisp["alreadyActive"].(bool); !aa {
		t.Fatalf("expected alreadyActive=true, got %v", dupDisp)
	}
	// Real Companion claims start command ONCE over HTTP (second claim returns empty).
	claimed1 := callJSON(ckAlice, "GET", "/api/collab/commands/claim?deviceId=dev_a", nil, 200)
	cmds1 := claimed1["commands"].([]any)
	if len(cmds1) != 1 {
		t.Fatalf("expected 1 start command claimed, got %d", len(cmds1))
	}
	startCmdID := cmds1[0].(map[string]any)["id"].(string)
	claimed1Again := callJSON(ckAlice, "GET", "/api/collab/commands/claim?deviceId=dev_a", nil, 200)
	if len(claimed1Again["commands"].([]any)) != 0 {
		t.Fatalf("start command must be claim-once")
	}
	call(ckAlice, "POST", "/api/collab/commands/"+startCmdID+"/ack", map[string]any{
		"deviceId": "dev_a", "status": "applied", "runId": "loop_e2e_1", "leaseId": "lease_r1_a", "contextVersion": 2,
	}, 200)
	record("2_dispatch_r1", "甲", map[string]any{"linkedIssueId": linkedIssueID, "contextVersion": 2, "staleRejected": true, "commandId": startCmdID, "round": 1})

	// Step 3: Blocking question posted via /loop-events -> notification sent once with /#collab:<id>.
	qPayload := map[string]any{
		"eventId": "evt:r1:q1", "kind": "question", "deviceId": "dev_a", "runId": "loop_e2e_1",
		"leaseId": "lease_r1_a", "round": 1, "attempt": 1, "tool": "codex", "source": "loop",
		"status": "waiting_human", "contextVersion": 2, "reason": "decision_required",
		"questionId": "q_empty_header", "question": "空结果要保留表头吗？",
		"options": []string{"保留表头", "返回空文件"}, "impact": "影响空批次 CSV 消费端解析", "assignee": "乙",
	}
	qRes := callJSON(ckAlice, "POST", base+"/loop-events", qPayload, 200)
	if qRes["notificationsQueued"].(float64) != 1 || !qRes["notificationConfigured"].(bool) {
		t.Fatalf("expected 1 notification queued, got %v", qRes)
	}
	// Replay same question event -> 0 duplicate notifications.
	qReplay := callJSON(ckAlice, "POST", base+"/loop-events", qPayload, 200)
	if qReplay["notificationsQueued"].(float64) != 0 {
		t.Fatalf("expected 0 duplicate notifications on replay, got %v", qReplay)
	}
	processed, pErr := notifSvc.ProcessOne(t.Context())
	if pErr != nil || !processed {
		t.Fatalf("ProcessOne failed: processed=%v err=%v", processed, pErr)
	}
	msgs := notifProvider.snapshot()
	wantLink := "https://test.webuddy.local/#collab:" + topic.ID
	if len(msgs) != 1 || !strings.Contains(msgs[0], wantLink) {
		t.Fatalf("expected 1 notification with %s, got %v", wantLink, msgs)
	}
	inboxQ := callJSON(ckBob, "GET", "/api/collab/inbox?projectId=proj-p", nil, 200)
	needs := inboxQ["needsAction"].([]any)
	if len(needs) != 1 || needs[0].(map[string]any)["category"] != "needs_reply" {
		t.Fatalf("expected needs_reply in inbox, got %v", inboxQ)
	}
	// Outsider 丁 cannot reply.
	call(ckDave, "POST", base+"/questions/q_empty_header/reply", map[string]any{"reply": "越权"}, 403)
	// 乙 replies on browser-only device B -> status=replied (NOT resolved yet), deliveryState=waiting_device_ack.
	repRes := callJSON(ckBob, "POST", base+"/questions/q_empty_header/reply", map[string]any{
		"requestId": "req-rep-1", "reply": "空结果也保留表头",
	}, 201)
	if repRes["deliveryState"] != "waiting_device_ack" || repRes["question"].(map[string]any)["status"] != "replied" {
		t.Fatalf("unexpected reply response: %v", repRes)
	}
	// Same requestId replays 200; different requestId returns 409.
	call(ckBob, "POST", base+"/questions/q_empty_header/reply", map[string]any{"requestId": "req-rep-1", "reply": "空结果也保留表头"}, 200)
	call(ckBob, "POST", base+"/questions/q_empty_header/reply", map[string]any{"requestId": "req-rep-2", "reply": "重复答复"}, 409)
	// dev_a claims & acks reply -> question becomes resolved, run becomes running.
	claimedRep := callJSON(ckAlice, "GET", "/api/collab/commands/claim?deviceId=dev_a", nil, 200)["commands"].([]any)
	if len(claimedRep) != 1 || claimedRep[0].(map[string]any)["kind"] != "reply" {
		t.Fatalf("expected 1 reply command, got %v", claimedRep)
	}
	repCmdID := claimedRep[0].(map[string]any)["id"].(string)
	call(ckAlice, "POST", "/api/collab/commands/"+repCmdID+"/ack", map[string]any{
		"deviceId": "dev_a", "status": "applied", "runId": "loop_e2e_1", "leaseId": "lease_r1_b", "contextVersion": 2,
	}, 200)
	afterRepDetail := callJSON(ckBob, "GET", base, nil, 200)
	if afterRepDetail["questions"].([]any)[0].(map[string]any)["status"] != "resolved" || afterRepDetail["latestRun"].(map[string]any)["status"] != "running" {
		t.Fatalf("expected resolved question & running run after ack: %v", afterRepDetail)
	}
	record("3_blocking_question_reply", "乙", map[string]any{"questionId": "q_empty_header", "reply": "空结果也保留表头", "notificationCount": len(msgs), "notificationHasDirectLink": true, "ackCommandId": repCmdID})

	// Step 4: Round 1 writes export.py in synthetic repo, verifies 3-row output (A, C only) + empty header, posts V1 via real Companion Outbox!
	exportPy := `import csv, io, json, sys

def export_verified_csv(rows):
    buf = io.StringIO()
    w = csv.writer(buf, lineterminator="\n")
    w.writerow(["id", "name", "verified"])
    for r in rows:
        if r.get("verified") is True:
            w.writerow([r["id"], r["name"], "true"])
    return buf.getvalue()

if __name__ == "__main__":
    data = json.load(open(sys.argv[1], encoding="utf-8")) if len(sys.argv) > 1 else []
    sys.stdout.write(export_verified_csv(data))
`
	_ = os.WriteFile(filepath.Join(repoDir, "export.py"), []byte(exportPy), 0o644)
	runCmdInDir(t, repoDir, "git", "add", "export.py")
	runCmdInDir(t, repoDir, "git", "commit", "-m", "feat: export verified rows only")
	shaV1 := runCmdInDir(t, repoDir, "git", "rev-parse", "--short", "HEAD")
	csvV1 := runCmdInDir(t, repoDir, "python3", "export.py", "rows.json")
	if !strings.Contains(csvV1, "A,记录A,true") || strings.Contains(csvV1, "B,记录B") || !strings.Contains(csvV1, "C,记录C,true") {
		t.Fatalf("unexpected V1 export output:\n%s", csvV1)
	}
	v1EvRaw, _ := json.Marshal(map[string]any{
		"eventId": "loop:lease_r1_b:verified", "kind": "outcome", "deviceId": "dev_a",
		"runId": "loop_e2e_1", "leaseId": "lease_r1_b", "round": 1, "attempt": 1,
		"tool": "codex", "source": "loop", "status": "review", "contextVersion": 2,
		"commitOrRef": shaV1, "targetEnv": "local_sample", "summary": "实现导出脚本（仅导出已核验记录）",
		"detail": "样例导出仅包含 A、C", "files": []map[string]any{{"path": "export.py", "change": "added"}},
		"checks": []map[string]any{{"name": "样例导出检查", "status": "passed"}},
	})
	if err := compA.Outbox.Enqueue(companion.OutboxEvent{
		ID: "loop:lease_r1_b:verified", TopicID: topic.ID, Endpoint: base + "/loop-events", Payload: v1EvRaw,
	}); err != nil {
		t.Fatal(err)
	}
	deliv, rem := compA.Outbox.Flush(t.Context())
	if deliv != 1 || rem != 0 {
		t.Fatalf("compA outbox flush want 1/0, got %d/%d", deliv, rem)
	}
	sheetAfterFlush := collabDecode[domain.UnifiedDeliverySheet](t, call(ckBob, "GET", base+"/delivery-sheet", nil, 200))
	if len(sheetAfterFlush.Candidates) != 1 || sheetAfterFlush.CurrentCandidate.VersionLabel != "V1" {
		t.Fatalf("expected compA outbox flush itself to create V1 candidate, got %+v", sheetAfterFlush)
	}
	// Replay same V1 eventId -> 0 duplicate candidates.
	var v1Body map[string]any
	_ = json.Unmarshal(v1EvRaw, &v1Body)
	call(ckAlice, "POST", base+"/loop-events", v1Body, 200)
	sheetV1 := collabDecode[domain.UnifiedDeliverySheet](t, call(ckBob, "GET", base+"/delivery-sheet", nil, 200))
	if len(sheetV1.Candidates) != 1 || sheetV1.CurrentCandidate.VersionLabel != "V1" || sheetV1.CurrentCandidate.VerificationStatus != "passed" || !sheetV1.CurrentCandidate.EvidenceComplete {
		t.Fatalf("unexpected sheet after V1: %+v", sheetV1)
	}
	v1ID := sheetV1.CurrentCandidate.ID
	record("4_round1_v1_outbox", "甲/dev_a", map[string]any{"commit": shaV1, "candidateId": v1ID, "version": "V1", "csvRows": strings.Split(csvV1, "\n"), "replayDuplicateCount": 0})

	// Step 5: dev_a goes offline; 乙 on browser-only device B returns V1 with "请补充空表测试".
	if err := store.DB.Exec("UPDATE collab_devices SET last_seen_at = ? WHERE id = ?", time.Now().UTC().Add(-5*time.Minute), "dev_a").Error; err != nil {
		t.Fatal(err)
	}
	fuRes := callJSON(ckBob, "POST", base+"/follow-up", map[string]any{
		"requestId": "req-fu-1", "candidateId": v1ID, "feedback": "请补充空表测试",
	}, 201)
	if fuRes["deliveryState"] != "queued_for_offline_device" || fuRes["deviceOnline"].(bool) {
		t.Fatalf("expected queued_for_offline_device, got %v", fuRes)
	}
	// Replaying follow-up with same requestId returns 200 without duplicating.
	fuReplay := callJSON(ckBob, "POST", base+"/follow-up", map[string]any{
		"requestId": "req-fu-1", "candidateId": v1ID, "feedback": "请补充空表测试",
	}, 200)
	if !fuReplay["replay"].(bool) {
		t.Fatalf("expected follow-up replay=true")
	}
	// Attempting to accept returned V1 must return 409 candidate_returned!
	retAcc := callJSON(ckBob, "POST", base+"/accept", map[string]any{"candidateId": v1ID, "stage": "business_accepted"}, 409)
	if retAcc["code"] != "candidate_returned" {
		t.Fatalf("expected candidate_returned, got %v", retAcc)
	}
	record("5_offline_return_v1", "乙", map[string]any{"candidateId": v1ID, "deliveryState": fuRes["deliveryState"], "acceptReturnedBlockedCode": retAcc["code"]})

	// Step 6: dev_a reconnects, claims continue ONCE, adds test_export.py, runs python3 -m unittest, posts V2 (requiredTargetEnv=production).
	claimedCont := callJSON(ckAlice, "GET", "/api/collab/commands/claim?deviceId=dev_a", nil, 200)["commands"].([]any)
	if len(claimedCont) != 1 || claimedCont[0].(map[string]any)["kind"] != "continue" {
		t.Fatalf("expected 1 continue command on reconnect, got %v", claimedCont)
	}
	if len(callJSON(ckAlice, "GET", "/api/collab/commands/claim?deviceId=dev_a", nil, 200)["commands"].([]any)) != 0 {
		t.Fatalf("continue command must be claim-once")
	}
	contCmdID := claimedCont[0].(map[string]any)["id"].(string)
	call(ckAlice, "POST", "/api/collab/commands/"+contCmdID+"/ack", map[string]any{
		"deviceId": "dev_a", "status": "applied", "runId": "loop_e2e_1", "leaseId": "lease_r2", "contextVersion": 2,
	}, 200)

	testExportPy := `import json, unittest
from export import export_verified_csv

class ExportTest(unittest.TestCase):
    def test_verified_only_order(self):
        rows = json.load(open("rows.json", encoding="utf-8"))
        out = export_verified_csv(rows).splitlines()
        self.assertEqual(out, ["id,name,verified", "A,记录A,true", "C,记录C,true"])

    def test_empty_keeps_header(self):
        self.assertEqual(export_verified_csv([]), "id,name,verified\n")

if __name__ == "__main__":
    unittest.main()
`
	_ = os.WriteFile(filepath.Join(repoDir, "test_export.py"), []byte(testExportPy), 0o644)
	runCmdInDir(t, repoDir, "git", "add", "test_export.py")
	runCmdInDir(t, repoDir, "git", "commit", "-m", "test: cover verified filter and empty header")
	shaV2 := runCmdInDir(t, repoDir, "git", "rev-parse", "--short", "HEAD")
	unitOut := runCmdInDir(t, repoDir, "python3", "-m", "unittest", "discover", "-s", ".", "-p", "test_*.py")
	if !strings.Contains(unitOut, "OK") {
		t.Fatalf("expected unittest OK, got: %s", unitOut)
	}

	v2Body := map[string]any{
		"eventId": "loop:lease_r2:verified", "kind": "outcome", "deviceId": "dev_a",
		"runId": "loop_e2e_1", "leaseId": "lease_r2", "round": 2, "attempt": 1,
		"tool": "codex", "source": "loop", "status": "review", "contextVersion": 2,
		"commitOrRef": shaV2, "targetEnv": "local_sample", "requiredTargetEnv": "production",
		"summary": "补充空表测试并通过单元测试", "detail": unitOut,
		"files":  []map[string]any{{"path": "test_export.py", "change": "added"}},
		"checks": []map[string]any{{"name": "python3 -m unittest", "status": "passed"}},
	}
	call(ckAlice, "POST", base+"/loop-events", v2Body, 200)
	call(ckAlice, "POST", base+"/loop-events", v2Body, 200) // replay
	sheetV2 := collabDecode[domain.UnifiedDeliverySheet](t, call(ckBob, "GET", base+"/delivery-sheet", nil, 200))
	if len(sheetV2.Candidates) != 2 || sheetV2.CurrentCandidate.VersionLabel != "V2" {
		t.Fatalf("unexpected sheet after V2: %+v", sheetV2)
	}
	v2ID := sheetV2.CurrentCandidate.ID
	record("6_round2_v2_verified", "甲/dev_a", map[string]any{"commit": shaV2, "candidateId": v2ID, "version": "V2", "unittestSummary": "Ran 2 tests - OK", "claimOnceCommandId": contCmdID})

	// Step 7: Two-stage acceptance on V2 (local_sample -> awaiting_target_env / in_review; production -> business_accepted / done).
	call(ckBob, "POST", base+"/accept", map[string]any{"candidateId": v2ID, "stage": "business_accepted", "env": "local_sample", "note": "本地样例通过"}, 201)
	sheetMid := collabDecode[domain.UnifiedDeliverySheet](t, call(ckBob, "GET", base+"/delivery-sheet", nil, 200))
	if sheetMid.DeliveryStage != "awaiting_target_env" {
		t.Fatalf("expected awaiting_target_env after local_sample acceptance, got %s", sheetMid.DeliveryStage)
	}
	if issMid, _ := store.Issue(linkedIssueID); issMid.Status != "in_review" {
		t.Fatalf("expected linked issue in_review while awaiting production, got %s", issMid.Status)
	}
	call(ckBob, "POST", base+"/accept", map[string]any{"candidateId": v2ID, "stage": "business_accepted", "env": "production", "note": "生产环境验收通过"}, 201)
	sheetDone := collabDecode[domain.UnifiedDeliverySheet](t, call(ckAlice, "GET", base+"/delivery-sheet", nil, 200))
	if sheetDone.DeliveryStage != "business_accepted" {
		t.Fatalf("expected business_accepted after production acceptance, got %s", sheetDone.DeliveryStage)
	}
	if issDone, _ := store.Issue(linkedIssueID); issDone.Status != "done" {
		t.Fatalf("expected linked issue done, got %s", issDone.Status)
	}
	// Accepting superseded V1 must fail with 409.
	call(ckBob, "POST", base+"/accept", map[string]any{"candidateId": v1ID, "stage": "business_accepted"}, 409)
	// Both 甲 and 乙 reopen and see identical state.
	reopenAlice := callJSON(ckAlice, "GET", base, nil, 200)
	reopenBob := callJSON(ckBob, "GET", base, nil, 200)
	if reopenAlice["linkedIssue"].(map[string]any)["status"] != "done" || reopenBob["linkedIssue"].(map[string]any)["status"] != "done" ||
		reopenAlice["latestRun"].(map[string]any)["round"].(float64) != 2 || reopenBob["latestRun"].(map[string]any)["round"].(float64) != 2 {
		t.Fatalf("reopened view mismatch between alice and bob")
	}
	record("7_accept_v2_two_stage", "乙", map[string]any{"localSampleStage": "awaiting_target_env", "productionStage": "business_accepted", "linkedIssueStatus": "done", "supersededV1Blocked": true})

	// Step 8: Negative acceptance guards (evidence_incomplete 422 & candidate_stale 409) on a scratch topic.
	guardTopic := collabDecode[domain.CollabTopic](t, call(ckAlice, "POST", "/api/collab/topics", map[string]any{"title": "验收守卫校验", "projectId": "proj-p"}, 201))
	gBase := "/api/collab/topics/" + guardTopic.ID
	// Incomplete loop candidate (source=loop, no checks).
	incRes := callJSON(ckAlice, "POST", gBase+"/loop-events", map[string]any{
		"eventId": "evt:inc:1", "kind": "outcome", "deviceId": "dev_a", "round": 1,
		"source": "loop", "status": "review", "summary": "缺少验证证据",
	}, 200)
	incCandID := incRes["candidate"].(map[string]any)["id"].(string)
	incAcc := callJSON(ckBob, "POST", gBase+"/accept", map[string]any{"candidateId": incCandID, "stage": "business_accepted"}, 422)
	if incAcc["code"] != "evidence_incomplete" {
		t.Fatalf("expected evidence_incomplete, got %v", incAcc)
	}
	// Newer decision makes a passed candidate stale (409 candidate_stale).
	staleRes := callJSON(ckAlice, "POST", gBase+"/loop-events", map[string]any{
		"eventId": "evt:stale:1", "kind": "outcome", "deviceId": "dev_a", "round": 2,
		"source": "loop", "status": "review", "commitOrRef": shaV2, "summary": "有证据",
		"checks": []map[string]any{{"name": "test", "status": "passed"}},
	}, 200)
	staleCandID := staleRes["candidate"].(map[string]any)["id"].(string)
	time.Sleep(5 * time.Millisecond)
	call(ckBob, "POST", gBase+"/entries", map[string]any{"kind": "comment", "stance": "decision", "summary": "新决议", "bodyMarkdown": "新增口径"}, 201)
	staleAcc := callJSON(ckBob, "POST", gBase+"/accept", map[string]any{"candidateId": staleCandID, "stage": "business_accepted"}, 409)
	if staleAcc["code"] != "candidate_stale" {
		t.Fatalf("expected candidate_stale, got %v", staleAcc)
	}

	// Step 9: Resolved topic rejects stale /follow-up (even without candidateId); explicitly reopen before handoff.
	// Authorized handoff from dev_a -> dev_c; late event from dev_a (even with forged round 99) is ignored.
	call(ckBob, "POST", base+"/follow-up", map[string]any{"requestId": "req-pre-handoff-stale", "feedback": "准备转交前排队"}, 409)
	call(ckAlice, "POST", base+"/dispatch", map[string]any{
		"requestId": "req-reopen-handoff", "tool": "codex", "deviceId": "dev_a",
		"intent": "new_round", "reopenReason": "准备转交前排队",
	}, 201)
	hoRes := callJSON(ckAlice, "POST", base+"/handoff", map[string]any{"targetDeviceId": "dev_c", "reason": "甲请假由丙接手"}, 200)
	if hoRes["topic"].(map[string]any)["executorDeviceId"] != "dev_c" {
		t.Fatalf("expected handoff to dev_c, got %v", hoRes)
	}
	// Old queued command for dev_a must be superseded (0 claimed).
	if len(callJSON(ckAlice, "GET", "/api/collab/commands/claim?deviceId=dev_a", nil, 200)["commands"].([]any)) != 0 {
		t.Fatalf("expected old dev_a command superseded after handoff")
	}
	lateEv := callJSON(ckAlice, "POST", base+"/loop-events", map[string]any{
		"eventId": "evt:late:a", "kind": "status", "deviceId": "dev_a", "round": 99, "status": "done",
	}, 200)
	if ignored, _ := lateEv["ignored"].(bool); !ignored || lateEv["reason"] != "stale_device" {
		t.Fatalf("expected stale_device ignore, got %v", lateEv)
	}
	record("8_handoff_and_stale_ignore", "甲->丙/dev_c", map[string]any{"newDeviceId": "dev_c", "lateEventIgnored": true, "reason": "stale_device"})

	// Step 10: P0.3 Promote rule with provenance + RBAC + scope/tenant/draft/expired/revoked/conflict + MCP workbench_brief.
	// Regular member 乙 cannot promote org-wide rule -> 403.
	call(ckBob, "POST", base+"/rules/promote", map[string]any{"sourceEntryId": decEntry.ID, "scope": "org", "approve": true}, 403)
	// 甲 promotes saved decision as approved project rule.
	prom := callJSON(ckAlice, "POST", base+"/rules/promote", map[string]any{
		"sourceEntryId":   decEntry.ID,
		"scope":           "project",
		"title":           "仅导出已核验结果",
		"acceptanceCheck": "三行样例仅导出 A、C",
		"approve":         true,
	}, 201)
	ruleItem := prom["item"].(map[string]any)
	ruleID := ruleItem["id"].(string)
	if ruleItem["sourceTopicId"] != topic.ID || ruleItem["sourceEntryId"] != decEntry.ID || ruleItem["approvalStatus"] != "approved" {
		t.Fatalf("unexpected promoted rule: %v", ruleItem)
	}

	// Seed negative rules: draft (P), approved (Q), approved (tenant 2), expired (P), and revoked (P).
	_, _ = defaultSharedKBStore.upsert(SharedKnowledgeItem{
		TenantID: tid1, Title: "草稿导出规则", Content: "SECRET_DRAFT_RULE_SHOULD_NOT_LEAK",
		SourceType: "collab_rule", SourceProjectID: "proj-p", Scope: "project", ApprovalStatus: "draft", VerifiedByHuman: false,
	})
	_, _ = defaultSharedKBStore.upsert(SharedKnowledgeItem{
		TenantID: tid1, Title: "项目Q导出规则", Content: "SECRET_PROJ_Q_RULE_SHOULD_NOT_LEAK",
		SourceType: "collab_rule", SourceProjectID: "proj-q", Scope: "project", ApprovalStatus: "approved", VerifiedByHuman: true, ApprovedBy: "甲",
	})
	_, _ = defaultSharedKBStore.upsert(SharedKnowledgeItem{
		TenantID: tid2, Title: "租户2导出规则", Content: "SECRET_TENANT2_RULE_SHOULD_NOT_LEAK",
		SourceType: "collab_rule", SourceProjectID: "proj-t2", Scope: "org", ApprovalStatus: "approved", VerifiedByHuman: true, ApprovedBy: "戊",
	})
	_, _ = defaultSharedKBStore.upsert(SharedKnowledgeItem{
		TenantID: tid1, Title: "已过期导出规则", Content: "SECRET_EXPIRED_RULE_SHOULD_NOT_LEAK",
		SourceType: "collab_rule", SourceProjectID: "proj-p", Scope: "project", ApprovalStatus: "approved", VerifiedByHuman: true, ExpiresAt: "2020-01-01T00:00:00Z",
	})
	toRevoke, _ := defaultSharedKBStore.upsert(SharedKnowledgeItem{
		TenantID: tid1, Title: "待撤销导出规则", Content: "SECRET_REVOKED_RULE_SHOULD_NOT_LEAK",
		SourceType: "collab_rule", SourceProjectID: "proj-p", Scope: "project", ApprovalStatus: "approved", VerifiedByHuman: true, ApprovedBy: "甲",
	})
	call(ckAlice, "POST", "/api/webuddy/kb/shared/"+toRevoke.ID+"/revoke", map[string]any{"reason": "已废止"}, 200)

	// Next day: 丙 creates "再支持定时导出" in P without repeating the rule.
	carolTopic := collabDecode[domain.CollabTopic](t, call(ckCarol, "POST", "/api/collab/topics", map[string]any{
		"title":       "再支持定时导出",
		"projectId":   "proj-p",
		"docMarkdown": "每天凌晨执行批量导出任务",
	}, 201))
	carolDisp := callJSON(ckCarol, "POST", "/api/collab/topics/"+carolTopic.ID+"/dispatch", map[string]any{
		"requestId": "req-carol-1", "tool": "codex", "deviceId": "dev_c",
	}, 201)
	carolPrompt := carolDisp["promptMarkdown"].(string)
	if !strings.Contains(carolPrompt, ruleID+"@v1") || !strings.Contains(carolPrompt, "仅导出已核验结果") {
		t.Fatalf("approved rule missing from carol's prompt:\n%s", carolPrompt)
	}
	for _, forbidden := range []string{
		"空结果也保留表头", // single-task decision must NOT auto-promote
		"SECRET_DRAFT_RULE_SHOULD_NOT_LEAK",
		"SECRET_PROJ_Q_RULE_SHOULD_NOT_LEAK",
		"SECRET_TENANT2_RULE_SHOULD_NOT_LEAK",
		"SECRET_EXPIRED_RULE_SHOULD_NOT_LEAK",
		"SECRET_REVOKED_RULE_SHOULD_NOT_LEAK",
	} {
		if strings.Contains(carolPrompt, forbidden) {
			t.Fatalf("forbidden rule/decision %q leaked into carol's prompt", forbidden)
		}
	}

	// Execute scheduled_export output check using same 3-row fixture -> A, C only.
	schedOut := runCmdInDir(t, repoDir, "python3", "-c",
		"import json; from export import export_verified_csv; rows=json.load(open('rows.json',encoding='utf-8')); print(','.join(r.split(',')[0] for r in export_verified_csv(rows).splitlines()[1:]))")
	if schedOut != "A,C" {
		t.Fatalf("expected scheduled export IDs A,C, got %q", schedOut)
	}

	// Verify MCP workbench_brief swapped-args fix + scope/tenant/revoked isolation.
	mcpReqBody, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "tools/call",
		"params": map[string]any{"name": "workbench_brief", "arguments": map[string]any{"projectId": "proj-p", "query": "导出"}},
	})
	mcpReq := httptest.NewRequest(http.MethodPost, "http://example.com/mcp/v2", bytes.NewReader(mcpReqBody))
	mcpReq.Header.Set("Content-Type", "application/json")
	mcpReq.Header.Set("Origin", "http://example.com")
	mcpReq.Header.Set("X-MCP-Client", "Codex/0.177")
	mcpReq.AddCookie(ckCarol)
	mcpW := httptest.NewRecorder()
	srv.ServeHTTP(mcpW, mcpReq)
	mcpText := mcpW.Body.String()
	if mcpW.Code != 200 || !strings.Contains(mcpText, ruleID) || !strings.Contains(mcpText, "仅导出已核验结果") {
		t.Fatalf("MCP workbench_brief failed to return project P rule: %d %s", mcpW.Code, mcpText)
	}
	for _, forbidden := range []string{"SECRET_PROJ_Q", "SECRET_TENANT2", "SECRET_REVOKED"} {
		if strings.Contains(mcpText, forbidden) {
			t.Fatalf("MCP workbench_brief leaked %q", forbidden)
		}
	}
	// Cross-tenant MCP call by 戊 targeting proj-p must NOT return proj-p rule.
	mcpEveReq := httptest.NewRequest(http.MethodPost, "http://example.com/mcp/v2", bytes.NewReader(mcpReqBody))
	mcpEveReq.Header.Set("Content-Type", "application/json")
	mcpEveReq.Header.Set("Origin", "http://example.com")
	mcpEveReq.AddCookie(ckEve)
	mcpEveW := httptest.NewRecorder()
	srv.ServeHTTP(mcpEveW, mcpEveReq)
	if strings.Contains(mcpEveW.Body.String(), ruleID) {
		t.Fatalf("tenant 2 user 戊 leaked proj-p rule via MCP!")
	}

	// Conflicting approved rule ("全部导出") must surface in ruleConflicts and return 409 when blockOnRuleConflict=true.
	_, _ = defaultSharedKBStore.upsert(SharedKnowledgeItem{
		TenantID: tid1, Title: "冲突测试规则", Content: "全部导出所有记录",
		SourceType: "collab_rule", SourceProjectID: "proj-p", Scope: "project", ApprovalStatus: "approved", VerifiedByHuman: true, ApprovedBy: "甲",
	})
	cfTopic := collabDecode[domain.CollabTopic](t, call(ckCarol, "POST", "/api/collab/topics", map[string]any{"title": "冲突检测导出", "projectId": "proj-p", "docMarkdown": "导出数据"}, 201))
	cfRes := callJSON(ckCarol, "POST", "/api/collab/topics/"+cfTopic.ID+"/dispatch", map[string]any{
		"requestId": "req-cf-1", "tool": "codex", "blockOnRuleConflict": true,
	}, 409)
	if cfRes["code"] != "rule_conflict" {
		t.Fatalf("expected rule_conflict 409, got %v", cfRes)
	}
	record("9_next_day_rule_and_mcp", "丙", map[string]any{
		"ruleId": ruleID, "ruleVersion": 1, "carolTopicId": carolTopic.ID,
		"singleTaskDecisionExcluded": true, "draftExcluded": true, "projectQExcluded": true,
		"tenant2Excluded": true, "expiredExcluded": true, "revokedExcluded": true,
		"conflictBlocked409": true, "mcpBriefMatched": true, "mcpCrossTenantBlocked": true,
		"scheduledExportIDs": schedOut,
	})

	if outPath := strings.TrimSpace(os.Getenv("COLLAB_E2E_TRACE_OUT")); outPath != "" {
		_ = os.MkdirAll(filepath.Dir(outPath), 0o755)
		raw, _ := json.MarshalIndent(map[string]any{
			"suite": "TestCollabContinuitySection2E2E",
			"tier":  "真实测试服务",
			"steps": trace,
		}, "", "  ")
		_ = os.WriteFile(outPath, raw, 0o600)
	}
}
