package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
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

func TestReadOnlyReportTextAnswerParityWithNormalCodeGate(t *testing.T) {
	t.Setenv("AGENTFLOW_AUTH_REQUIRED", "0")
	t.Setenv("WEBUDDY_DATA_DIR", t.TempDir())
	t.Setenv("WEBUDDY_TEAM_KB_DIR", t.TempDir())

	origTenant := defaultTenantStore
	defaultTenantStore = &tenantStore{path: filepath.Join(t.TempDir(), "tenants.json")}
	t.Cleanup(func() { defaultTenantStore = origTenant })

	store, err := repo.OpenTest()
	if err != nil {
		t.Fatalf("OpenTest: %v", err)
	}
	t.Cleanup(func() { store.Close() })

	_ = store.PutProject(domain.Project{ID: "wexam-sim", Key: "WTS", Name: "WExam Sim"})
	if _, err := store.UpsertCollabDevice(domain.CollabDevice{
		ID:     "dev-mac-1",
		Name:   "MacBook",
		Status: "online",
		Tools:  []string{"codex"},
	}); err != nil {
		t.Fatalf("UpsertCollabDevice: %v", err)
	}

	srv := New(
		store,
		engine.New(store, runtime.NewManager(filepath.Join(t.TempDir(), "ws"))),
		tracker.NewService(),
		"",
		"",
	)

	call := func(method, path string, body any, wantCode int) map[string]any {
		t.Helper()
		var buf bytes.Buffer
		if body != nil {
			_ = json.NewEncoder(&buf).Encode(body)
		}
		req := httptest.NewRequest(method, "http://127.0.0.1"+path, &buf)
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, req)
		if w.Code != wantCode {
			t.Fatalf("%s %s: got %d want %d: %s", method, path, w.Code, wantCode, w.Body.String())
		}
		var out map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		return out
	}

	// 1. WTS-3 read-only report topic: dispatch freezes read-only prompt (no "实际改动文件" boilerplate),
	//    and loop-events with deliveryKind=text_answer + substantive report mentioning "working tree is clean" / "未作任何修改"
	//    MUST deliver as text_answer and pass acceptance.
	wts2Doc := "WTS-3：这是隔离只读验证，仅在当前关联的 Webuddy-team-sim-20261224-0618 worktree 中执行。请报告工作区绝对路径、Git 当前分支和 HEAD 短提交，列出根目录文件名，并摘要 README 前几段。不要读取 .env、密钥或个人数据；不要修改文件、运行服务、提交、推送或部署。完成后返回结果。"
	tRO := call("POST", "/api/collab/topics", map[string]any{
		"title":       "WTS-3：这是隔离只读验证，仅在当前关联的 Webuddy-team-sim-20261224",
		"projectId":   "wexam-sim",
		"docMarkdown": wts2Doc,
	}, 201)
	bRO := "/api/collab/topics/" + tRO["id"].(string)
	dispRO := call("POST", bRO+"/dispatch", map[string]any{
		"requestId": "req-wts3-dispatch",
		"deviceId":  "dev-mac-1",
		"tool":      "codex",
	}, 201)
	promptRO, _ := dispRO["promptMarkdown"].(string)
	if !domain.IsReadOnlyReportGoal(promptRO, nil) {
		t.Fatalf("dispatched frozen prompt for WTS-3 must still classify as read-only: %q", promptRO)
	}
	if !strings.Contains(promptRO, domain.CollabDeliveryFooterReadOnly) {
		t.Fatalf("expected read-only headless delivery footer in dispatched prompt, got %q", promptRO)
	}
	evRO := call("POST", bRO+"/loop-events", map[string]any{
		"eventId":       "ev-wts2-ok",
		"kind":          "outcome",
		"deviceId":      "dev-mac-1",
		"round":         1,
		"source":        "loop",
		"status":        "review",
		"commitChanged": false,
		"deliveryKind":  "text_answer",
		"summary":       "## WTS-2 只读验证通过（分支 Webuddy-team-sim-20261224-0618 @ 164bf19）",
		"detail":        "## WTS-2 只读验证通过\n绝对路径：/tmp/wt\n当前分支：Webuddy-team-sim-20261224-0618\nHEAD：164bf19\n根目录：README.md, package.json\n工作区校验：working tree is clean，未作任何修改。",
		"checks":        []map[string]any{{"name": "文字答复", "status": "passed"}},
	}, 200)
	candRO := evRO["candidate"].(map[string]any)
	if candRO["deliveryKind"] != "text_answer" || candRO["evidenceComplete"] != true {
		t.Fatalf("expected read-only report candidate verified as text_answer, got %+v", candRO)
	}
	call("POST", bRO+"/accept", map[string]any{
		"candidateId": candRO["id"],
		"stage":       "business_accepted",
		"requestId":   "acc-wts2-ok",
	}, 201)

	// 2. Read-only topic with bare "No changes made." / empty text MUST be rejected.
	tROEmpty := call("POST", "/api/collab/topics", map[string]any{
		"title":       "WTS-2 空结果对照",
		"projectId":   "wexam-sim",
		"docMarkdown": wts2Doc,
	}, 201)
	bROEmpty := "/api/collab/topics/" + tROEmpty["id"].(string)
	evROEmpty := call("POST", bROEmpty+"/loop-events", map[string]any{
		"eventId":       "ev-wts2-empty",
		"kind":          "outcome",
		"deviceId":      "dev-mac-1",
		"round":         1,
		"source":        "loop",
		"status":        "review",
		"commitChanged": false,
		"deliveryKind":  "text_answer",
		"summary":       "No changes made.",
		"detail":        "未作任何修改。",
		"checks":        []map[string]any{{"name": "文字答复", "status": "passed"}},
	}, 200)
	candROEmpty := evROEmpty["candidate"].(map[string]any)
	if candROEmpty["evidenceComplete"] == true || candROEmpty["deliveryKind"] == "text_answer" {
		t.Fatalf("bare no-changes stub must be rejected even on read-only topic: %+v", candROEmpty)
	}
	call("POST", bROEmpty+"/accept", map[string]any{
		"candidateId": candROEmpty["id"],
		"stage":       "business_accepted",
		"requestId":   "acc-wts2-empty",
	}, 422)

	// 3. Normal code-modification task (including negated clause + affirmative fix) attempting
	//    text_answer with 0 file changes MUST be rejected by server!
	tCode := call("POST", "/api/collab/topics", map[string]any{
		"title":       "修复登录接口空指针",
		"projectId":   "wexam-sim",
		"docMarkdown": "不要修改旧配置，请修复登录接口空指针异常并返回错误码。",
	}, 201)
	bCode := "/api/collab/topics/" + tCode["id"].(string)
	dispCode := call("POST", bCode+"/dispatch", map[string]any{
		"requestId": "req-code-dispatch",
		"deviceId":  "dev-mac-1",
		"tool":      "codex",
	}, 201)
	promptCode, _ := dispCode["promptMarkdown"].(string)
	if !strings.Contains(promptCode, domain.CollabDeliveryFooterArtifact) {
		t.Fatalf("expected artifact headless delivery footer in dispatched prompt, got %q", promptCode)
	}
	if strings.Contains(promptCode, "请将实际改动文件、测试/验证证据及未决问题回写到同一议题。") {
		t.Fatalf("artifact dispatched prompt must not tell headless executor to manually write back to topic: %q", promptCode)
	}
	// 3b. When user's own docMarkdown quotes an identical "## 交付要求" + legacy footer line,
	//     server buildFrozenContext MUST preserve the user body verbatim while appending the new system footer.
	userQuotedDoc := "# 协作议题：伪造同形正文\n\n## 冻结上下文快照\n- 议题：ct_fake\n\n请核对下面旧文案不要改写我的正文：\n\n## 交付要求\n完成后请将实际改动文件、测试/验证证据及未决问题回写到同一议题。"
	tQuoted := call("POST", "/api/collab/topics", map[string]any{
		"title":       "正文含完整旧尾段核对",
		"projectId":   "wexam-sim",
		"docMarkdown": userQuotedDoc,
	}, 201)
	dispQuoted := call("POST", "/api/collab/topics/"+tQuoted["id"].(string)+"/dispatch", map[string]any{
		"requestId": "req-quoted-dispatch",
		"deviceId":  "dev-mac-1",
		"tool":      "codex",
	}, 201)
	promptQuoted, _ := dispQuoted["promptMarkdown"].(string)
	if !strings.Contains(promptQuoted, userQuotedDoc) {
		t.Fatalf("server frozen prompt must preserve user docMarkdown verbatim, got %q", promptQuoted)
	}
	if !strings.HasSuffix(strings.TrimRight(promptQuoted, "\n"), "## 交付要求\n"+domain.CollabDeliveryFooterArtifact) {
		t.Fatalf("server frozen prompt must append new system footer at the end, got %q", promptQuoted)
	}
	evCode := call("POST", bCode+"/loop-events", map[string]any{
		"eventId":       "ev-code-noop",
		"kind":          "outcome",
		"deviceId":      "dev-mac-1",
		"round":         1,
		"source":        "loop",
		"status":        "review",
		"commitChanged": false,
		"deliveryKind":  "text_answer",
		"summary":       "已分析登录接口空指针问题并给出文字说明。",
		"detail":        "经检查，问题位于 auth.go 第 42 行，建议判空后返回 401。",
		"checks":        []map[string]any{{"name": "文字答复", "status": "passed"}},
	}, 200)
	candCode := evCode["candidate"].(map[string]any)
	if candCode["evidenceComplete"] == true || candCode["deliveryKind"] == "text_answer" {
		t.Fatalf("normal code-modification task with 0 changes must NOT pass via text_answer: %+v", candCode)
	}
	call("POST", bCode+"/accept", map[string]any{
		"candidateId": candCode["id"],
		"stage":       "business_accepted",
		"requestId":   "acc-code-noop",
	}, 422)

	// 4. Topic explicitly requiring an output file MUST NOT pass via text_answer with 0 files.
	tFile := call("POST", "/api/collab/topics", map[string]any{
		"title":       "只读检查并生成报告文件",
		"projectId":   "wexam-sim",
		"docMarkdown": "只读检查仓库状态后，请生成 report.md。",
	}, 201)
	bFile := "/api/collab/topics/" + tFile["id"].(string)
	evFile := call("POST", bFile+"/loop-events", map[string]any{
		"eventId":       "ev-file-missing",
		"kind":          "outcome",
		"deviceId":      "dev-mac-1",
		"round":         1,
		"source":        "loop",
		"status":        "review",
		"commitChanged": false,
		"deliveryKind":  "text_answer",
		"summary":       "仓库检查完成，工作树干净，分支 main。",
		"checks":        []map[string]any{{"name": "文字答复", "status": "passed"}},
	}, 200)
	candFile := evFile["candidate"].(map[string]any)
	if candFile["evidenceComplete"] == true || candFile["deliveryKind"] == "text_answer" {
		t.Fatalf("topic requiring report.md must NOT pass via text_answer: %+v", candFile)
	}
	call("POST", bFile+"/accept", map[string]any{
		"candidateId": candFile["id"],
		"stage":       "business_accepted",
		"requestId":   "acc-file-missing",
	}, 422)
}

func TestConfirmAmbiguousReviewDeliveryServerGate(t *testing.T) {
	t.Setenv("AGENTFLOW_AUTH_REQUIRED", "0")
	t.Setenv("WEBUDDY_DATA_DIR", t.TempDir())
	t.Setenv("WEBUDDY_TEAM_KB_DIR", t.TempDir())

	origTenant := defaultTenantStore
	defaultTenantStore = &tenantStore{path: filepath.Join(t.TempDir(), "tenants.json")}
	t.Cleanup(func() { defaultTenantStore = origTenant })

	store, err := repo.OpenTest()
	if err != nil {
		t.Fatalf("OpenTest: %v", err)
	}
	t.Cleanup(func() { store.Close() })

	_ = store.PutProject(domain.Project{ID: "wexam-sim", Key: "WTS", Name: "WExam Sim"})
	_, _ = store.UpsertCollabDevice(domain.CollabDevice{ID: "dev-mac-1", Name: "MacBook", Status: "online", Tools: []string{"codex"}})

	srv := New(store, engine.New(store, runtime.NewManager(filepath.Join(t.TempDir(), "ws"))), tracker.NewService(), "", "")
	call := func(method, path string, body any, wantCode int) map[string]any {
		t.Helper()
		var buf bytes.Buffer
		if body != nil {
			_ = json.NewEncoder(&buf).Encode(body)
		}
		req := httptest.NewRequest(method, "http://127.0.0.1"+path, &buf)
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, req)
		if w.Code != wantCode {
			t.Fatalf("%s %s: got %d want %d: %s", method, path, w.Code, wantCode, w.Body.String())
		}
		var out map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		return out
	}

	// 1. decision_required question (e.g. risk/approval) MUST reject action=confirm_review_delivery with 409.
	tRisk := call("POST", "/api/collab/topics", map[string]any{"title": "风险暂停测试", "projectId": "wexam-sim", "docMarkdown": "修改 README.md"}, 201)
	bRisk := "/api/collab/topics/" + tRisk["id"].(string)
	call("POST", bRisk+"/dispatch", map[string]any{"requestId": "disp-risk", "deviceId": "dev-mac-1", "tool": "codex"}, 201)
	call("POST", bRisk+"/loop-events", map[string]any{
		"eventId": "ev-risk-q", "kind": "question", "deviceId": "dev-mac-1", "round": 1, "source": "loop",
		"status": "waiting_human", "reason": "decision_required", "questionId": "q-risk-1",
		"question": "执行已暂停，需要人工确认：存在潜在安全风险",
	}, 200)
	call("POST", bRisk+"/questions/q-risk-1/reply", map[string]any{
		"requestId": "rep-risk-bad", "action": "confirm_review_delivery", "reply": "尝试跳过风险",
	}, 409)
	call("POST", bRisk+"/questions/q-risk-1/reply", map[string]any{
		"requestId": "rep-risk-bogus", "action": "unknown_action", "reply": "无效动作",
	}, 400)

	// 2. auto_review_ambiguous WITHOUT workspaceDigest or WITHOUT businessTreeSha or WITHOUT contextVersion/decisionRevision MUST reject confirm_review_delivery with 409.
	tNoDig := call("POST", "/api/collab/topics", map[string]any{"title": "无指纹暂停测试", "projectId": "wexam-sim", "docMarkdown": "修改 README.md"}, 201)
	bNoDig := "/api/collab/topics/" + tNoDig["id"].(string)
	call("POST", bNoDig+"/dispatch", map[string]any{"requestId": "disp-nodig", "deviceId": "dev-mac-1", "tool": "codex"}, 201)
	call("POST", bNoDig+"/loop-events", map[string]any{
		"eventId": "ev-nodig-q", "kind": "question", "deviceId": "dev-mac-1", "round": 1, "source": "loop",
		"status": "waiting_human", "reason": "auto_review_ambiguous", "questionId": "q-nodig-1",
		"question": "执行已暂停，需要人工确认：自动审查结论不明确",
	}, 200)
	call("POST", bNoDig+"/questions/q-nodig-1/reply", map[string]any{
		"requestId": "rep-nodig-bad", "action": "confirm_review_delivery", "round": 1, "contextVersion": 1, "decisionRevision": 0, "reply": "缺少指纹应被拒绝",
	}, 409)

	// 3. auto_review_ambiguous WITH complete bindings: enforce every required field (no missing/zero/stale bypass).
	tAmb := call("POST", "/api/collab/topics", map[string]any{"title": "WTS-8 人工确认闭环测试", "projectId": "wexam-sim", "docMarkdown": "修改 README.md 追加注释"}, 201)
	bAmb := "/api/collab/topics/" + tAmb["id"].(string)
	call("POST", bAmb+"/dispatch", map[string]any{"requestId": "disp-amb", "deviceId": "dev-mac-1", "tool": "codex"}, 201)
	const wantDigest = "a1b2c3d4e5f60718293a4b5c6d7e8f90"
	const wantTree = "11223344556677889900aabbccddeeff00112233"
	call("POST", bAmb+"/loop-events", map[string]any{
		"eventId": "ev-amb-q", "kind": "question", "deviceId": "dev-mac-1", "round": 1, "source": "loop",
		"status": "waiting_human", "reason": "auto_review_ambiguous",
		"contextVersion": 1, "decisionRevision": 0, "hasDecisionRevision": true,
		"workspaceDigest": wantDigest, "businessTreeSha": wantTree,
		"changedFiles": []string{"M README.md"},
		"questionId": "q-amb-1", "question": "执行已暂停，需要人工确认：自动审查结论不明确；Neither affects application behavior.",
	}, 200)
	// Missing or mismatched binding fields MUST ALL be rejected with 409.
	call("POST", bAmb+"/questions/q-amb-1/reply", map[string]any{
		"requestId": "rep-amb-no-dig", "action": "confirm_review_delivery",
		"round": 1, "contextVersion": 1, "decisionRevision": 0, "reply": "缺少指纹",
	}, 409)
	call("POST", bAmb+"/questions/q-amb-1/reply", map[string]any{
		"requestId": "rep-amb-wrong-dig", "action": "confirm_review_delivery",
		"round": 1, "contextVersion": 1, "decisionRevision": 0, "workspaceDigest": "wrongdigest", "reply": "错误指纹",
	}, 409)
	call("POST", bAmb+"/questions/q-amb-1/reply", map[string]any{
		"requestId": "rep-amb-no-tree", "action": "confirm_review_delivery",
		"round": 1, "contextVersion": 1, "decisionRevision": 0, "workspaceDigest": wantDigest, "reply": "缺少不可变树摘要",
	}, 409)
	call("POST", bAmb+"/questions/q-amb-1/reply", map[string]any{
		"requestId": "rep-amb-wrong-tree", "action": "confirm_review_delivery",
		"round": 1, "contextVersion": 1, "decisionRevision": 0, "workspaceDigest": wantDigest, "businessTreeSha": "deadbeef", "reply": "错误树",
	}, 409)
	call("POST", bAmb+"/questions/q-amb-1/reply", map[string]any{
		"requestId": "rep-amb-no-round", "action": "confirm_review_delivery",
		"contextVersion": 1, "decisionRevision": 0, "workspaceDigest": wantDigest, "businessTreeSha": wantTree, "reply": "缺少轮次",
	}, 409)
	call("POST", bAmb+"/questions/q-amb-1/reply", map[string]any{
		"requestId": "rep-amb-wrong-round", "action": "confirm_review_delivery",
		"round": 2, "contextVersion": 1, "decisionRevision": 0, "workspaceDigest": wantDigest, "businessTreeSha": wantTree, "reply": "错误轮次",
	}, 409)
	call("POST", bAmb+"/questions/q-amb-1/reply", map[string]any{
		"requestId": "rep-amb-no-ctx", "action": "confirm_review_delivery",
		"round": 1, "decisionRevision": 0, "workspaceDigest": wantDigest, "businessTreeSha": wantTree, "reply": "缺少上下文版本",
	}, 409)
	call("POST", bAmb+"/questions/q-amb-1/reply", map[string]any{
		"requestId": "rep-amb-wrong-ctx", "action": "confirm_review_delivery",
		"round": 1, "contextVersion": 2, "decisionRevision": 0, "workspaceDigest": wantDigest, "businessTreeSha": wantTree, "reply": "错误上下文版本",
	}, 409)
	call("POST", bAmb+"/questions/q-amb-1/reply", map[string]any{
		"requestId": "rep-amb-no-dec", "action": "confirm_review_delivery",
		"round": 1, "contextVersion": 1, "workspaceDigest": wantDigest, "businessTreeSha": wantTree, "reply": "缺少决议版本",
	}, 409)
	call("POST", bAmb+"/questions/q-amb-1/reply", map[string]any{
		"requestId": "rep-amb-wrong-dec", "action": "confirm_review_delivery",
		"round": 1, "contextVersion": 1, "decisionRevision": 1, "workspaceDigest": wantDigest, "businessTreeSha": wantTree, "reply": "错误决议版本",
	}, 409)

	// Exact bindings succeed once and propagate expectedWorkspaceDigest + expectedBusinessTreeSha in command metaJson.
	resOK := call("POST", bAmb+"/questions/q-amb-1/reply", map[string]any{
		"requestId": "rep-amb-ok", "action": "confirm_review_delivery",
		"round": 1, "contextVersion": 1, "decisionRevision": 0,
		"workspaceDigest": wantDigest, "businessTreeSha": wantTree,
		"reply": "已独立核对 README diff 与空白检查，确认交付。",
	}, 201)
	cmdObj, _ := resOK["command"].(map[string]any)
	metaRaw, _ := cmdObj["metaJson"].(string)
	if !strings.Contains(metaRaw, `"replyAction":"confirm_review_delivery"`) ||
		!strings.Contains(metaRaw, `"expectedWorkspaceDigest":"`+wantDigest+`"`) ||
		!strings.Contains(metaRaw, `"expectedBusinessTreeSha":"`+wantTree+`"`) {
		t.Fatalf("expected replyAction, expectedWorkspaceDigest, expectedBusinessTreeSha in command metaJson, got %q", metaRaw)
	}
	// Second different requestId on already-replied question must be rejected (non-reuse).
	call("POST", bAmb+"/questions/q-amb-1/reply", map[string]any{
		"requestId": "rep-amb-second", "action": "confirm_review_delivery",
		"round": 1, "contextVersion": 1, "decisionRevision": 0,
		"workspaceDigest": wantDigest, "businessTreeSha": wantTree, "reply": "重复确认",
	}, 409)

	// 4. When Companion rejects a confirm_review_delivery command (e.g. drift/TOCTOU), server reopens
	//    the question downgraded to decision_required with cleared digest/tree so stale confirmation cannot retry.
	cmdID := cmdObj["id"].(string)
	call("POST", "/api/collab/commands/"+cmdID+"/ack", map[string]any{
		"deviceId": "dev-mac-1", "status": "rejected", "reason": "工作区在封存交付期间发生变化，旧审查确认已失效",
	}, 200)
	call("POST", bAmb+"/questions/q-amb-1/reply", map[string]any{
		"requestId": "rep-amb-after-reject", "action": "confirm_review_delivery",
		"round": 1, "contextVersion": 1, "decisionRevision": 0,
		"workspaceDigest": wantDigest, "businessTreeSha": wantTree, "reply": "被拒后不能再复用旧确认",
	}, 409)
	// Normal free-text reply on the reopened question still works.
	call("POST", bAmb+"/questions/q-amb-1/reply", map[string]any{
		"requestId": "rep-amb-normal-after-reject", "reply": "请重新执行审查",
	}, 201)

	// 5. Formal decision recorded AFTER pause bumps DecisionRevision (0 -> 1) and invalidates confirmation.
	tDec := call("POST", "/api/collab/topics", map[string]any{"title": "决议变更失效测试", "projectId": "wexam-sim", "docMarkdown": "修改 README.md"}, 201)
	bDec := "/api/collab/topics/" + tDec["id"].(string)
	call("POST", bDec+"/dispatch", map[string]any{"requestId": "disp-dec", "deviceId": "dev-mac-1", "tool": "codex"}, 201)
	call("POST", bDec+"/loop-events", map[string]any{
		"eventId": "ev-dec-q", "kind": "question", "deviceId": "dev-mac-1", "round": 1, "source": "loop",
		"status": "waiting_human", "reason": "auto_review_ambiguous",
		"contextVersion": 1, "decisionRevision": 0, "hasDecisionRevision": true,
		"workspaceDigest": wantDigest, "businessTreeSha": wantTree,
		"questionId": "q-dec-1", "question": "自动审查结论不明确",
	}, 200)
	// Add a formal decision entry (Stance=decision, not single-task) after pause.
	call("POST", bDec+"/entries", map[string]any{
		"kind": "comment", "stance": "decision", "summary": "新增正式决议", "bodyMarkdown": "要求额外改写标题",
	}, 201)
	call("POST", bDec+"/questions/q-dec-1/reply", map[string]any{
		"requestId": "rep-dec-stale", "action": "confirm_review_delivery",
		"round": 1, "contextVersion": 1, "decisionRevision": 0,
		"workspaceDigest": wantDigest, "businessTreeSha": wantTree, "reply": "旧决议确认应被拒绝",
	}, 409)
	call("POST", bDec+"/questions/q-dec-1/reply", map[string]any{
		"requestId": "rep-dec-new", "action": "confirm_review_delivery",
		"round": 1, "contextVersion": 1, "decisionRevision": 1,
		"workspaceDigest": wantDigest, "businessTreeSha": wantTree, "reply": "新决议确认暂停于旧决议的审查也应被拒绝",
	}, 409)

	// 6. Topic contextVersion bumped AFTER pause invalidates confirmation.
	tCtx := call("POST", "/api/collab/topics", map[string]any{"title": "上下文变更失效测试", "projectId": "wexam-sim", "docMarkdown": "修改 README.md"}, 201)
	bCtx := "/api/collab/topics/" + tCtx["id"].(string)
	call("POST", bCtx+"/dispatch", map[string]any{"requestId": "disp-ctx", "deviceId": "dev-mac-1", "tool": "codex"}, 201)
	call("POST", bCtx+"/loop-events", map[string]any{
		"eventId": "ev-ctx-q", "kind": "question", "deviceId": "dev-mac-1", "round": 1, "source": "loop",
		"status": "waiting_human", "reason": "auto_review_ambiguous",
		"contextVersion": 1, "decisionRevision": 0, "hasDecisionRevision": true,
		"workspaceDigest": wantDigest, "businessTreeSha": wantTree,
		"questionId": "q-ctx-1", "question": "自动审查结论不明确",
	}, 200)
	call("PUT", bCtx, map[string]any{"title": "上下文变更失效测试", "docMarkdown": "修改 README.md 并新增章节"}, 200)
	call("POST", bCtx+"/questions/q-ctx-1/reply", map[string]any{
		"requestId": "rep-ctx-stale", "action": "confirm_review_delivery",
		"round": 1, "contextVersion": 1, "decisionRevision": 0,
		"workspaceDigest": wantDigest, "businessTreeSha": wantTree, "reply": "旧版本确认应被拒绝",
	}, 409)
	call("POST", bCtx+"/questions/q-ctx-1/reply", map[string]any{
		"requestId": "rep-ctx-new", "action": "confirm_review_delivery",
		"round": 1, "contextVersion": 2, "decisionRevision": 0,
		"workspaceDigest": wantDigest, "businessTreeSha": wantTree, "reply": "新版本也不能确认旧暂停审查",
	}, 409)

	// 7. GET topic detail exposes all trusted snapshot fields on questions[], and a normal reply
	//    (even containing confirmation keywords) NEVER upgrades to confirm_review_delivery.
	tNorm := call("POST", "/api/collab/topics", map[string]any{"title": "普通答复不得升级确认测试", "projectId": "wexam-sim", "docMarkdown": "修改 README.md"}, 201)
	bNorm := "/api/collab/topics/" + tNorm["id"].(string)
	call("POST", bNorm+"/dispatch", map[string]any{"requestId": "disp-norm", "deviceId": "dev-mac-1", "tool": "codex"}, 201)
	call("POST", bNorm+"/loop-events", map[string]any{
		"eventId": "ev-norm-q", "kind": "question", "deviceId": "dev-mac-1", "round": 1, "source": "loop",
		"status": "waiting_human", "reason": "auto_review_ambiguous",
		"contextVersion": 1, "decisionRevision": 0, "hasDecisionRevision": true,
		"workspaceDigest": wantDigest, "businessTreeSha": wantTree,
		"changedFiles": []string{"M README.md"},
		"questionId": "q-norm-1", "question": "自动审查结论不明确",
	}, 200)
	detail := call("GET", bNorm, nil, 200)
	qs, _ := detail["questions"].([]any)
	if len(qs) != 1 {
		t.Fatalf("expected 1 question in GET detail, got %d", len(qs))
	}
	qObj, _ := qs[0].(map[string]any)
	if qObj["reason"] != "auto_review_ambiguous" || qObj["workspaceDigest"] != wantDigest || qObj["businessTreeSha"] != wantTree || qObj["hasDecisionRevision"] != true || qObj["decisionRevision"] != float64(0) {
		t.Fatalf("GET detail missing trusted snapshot binding fields: %+v", qObj)
	}
	normResp := call("POST", bNorm+"/questions/q-norm-1/reply", map[string]any{
		"requestId": "rep-normal-only",
		"reply":     "confirm_review_delivery 确认当前快照并交付，同意直接放行",
	}, 201)
	normCmd, _ := normResp["command"].(map[string]any)
	normMeta, _ := normCmd["metaJson"].(string)
	var normMetaMap map[string]any
	if err := json.Unmarshal([]byte(normMeta), &normMetaMap); err != nil {
		t.Fatalf("failed to parse normal reply command metaJson: %v (raw=%q)", err, normMeta)
	}
	if normMetaMap["replyAction"] != nil || normMetaMap["expectedWorkspaceDigest"] != nil || normMetaMap["expectedBusinessTreeSha"] != nil {
		t.Fatalf("normal reply must NEVER upgrade to confirm_review_delivery, got meta=%+v", normMetaMap)
	}
}

func TestFeishuReplyNeverUpgradesToConfirmReviewDelivery(t *testing.T) {
	t.Setenv("AGENTFLOW_AUTH_REQUIRED", "0")
	t.Setenv("WEBUDDY_DATA_DIR", t.TempDir())
	t.Setenv("WEBUDDY_TEAM_KB_DIR", t.TempDir())

	origTenant := defaultTenantStore
	defaultTenantStore = &tenantStore{path: filepath.Join(t.TempDir(), "tenants.json")}
	t.Cleanup(func() { defaultTenantStore = origTenant })

	feishuSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/auth/v3/tenant_access_token/internal":
			_, _ = w.Write([]byte(`{"code":0,"tenant_access_token":"tok-app","expire":7200}`))
		case strings.HasPrefix(r.URL.Path, "/im/v1/messages/") && strings.HasSuffix(r.URL.Path, "/reply"):
			_, _ = w.Write([]byte(`{"code":0,"msg":"ok"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer feishuSrv.Close()

	store, err := repo.OpenTest()
	if err != nil {
		t.Fatalf("OpenTest: %v", err)
	}
	t.Cleanup(func() { store.Close() })

	_ = store.PutProject(domain.Project{ID: "wexam-sim", Key: "WTS", Name: "WExam Sim"})
	_, _ = store.UpsertCollabDevice(domain.CollabDevice{ID: "dev-mac-1", Name: "MacBook", Status: "online", Tools: []string{"codex"}})

	notifSvc := notification.New(store)
	notifSvc.PublicURL = "https://buddy.example.com"
	notifSvc.FeishuApp.APIBase = feishuSrv.URL
	srv := NewWithNotifications(store, engine.New(store, runtime.NewManager(filepath.Join(t.TempDir(), "ws"))), tracker.NewService(), "", "", notifSvc)

	call := func(method, path string, body any, wantCode int) map[string]any {
		t.Helper()
		var buf bytes.Buffer
		if body != nil {
			_ = json.NewEncoder(&buf).Encode(body)
		}
		req := httptest.NewRequest(method, "http://127.0.0.1"+path, &buf)
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, req)
		if w.Code != wantCode {
			t.Fatalf("%s %s: got %d want %d: %s", method, path, w.Code, wantCode, w.Body.String())
		}
		var out map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		return out
	}

	call("POST", "/api/notification-bots", map[string]any{
		"projectId":         "wexam-sim",
		"provider":          "feishu_app",
		"name":              "飞书助手",
		"botId":             "cli_feishu_offline_test",
		"secret":            "app-secret-offline",
		"verificationToken": "vtok_offline_123",
		"enabled":           true,
	}, 200)

	tp := call("POST", "/api/collab/topics", map[string]any{"title": "飞书回复不得升级确认", "projectId": "wexam-sim", "docMarkdown": "修改 README.md"}, 201)
	tid := tp["id"].(string)
	call("POST", "/api/collab/topics/"+tid+"/dispatch", map[string]any{"requestId": "disp-fs", "deviceId": "dev-mac-1", "tool": "codex"}, 201)
	call("POST", "/api/collab/topics/"+tid+"/loop-events", map[string]any{
		"eventId": "ev-fs-q", "kind": "question", "deviceId": "dev-mac-1", "round": 1, "source": "loop",
		"status": "waiting_human", "reason": "auto_review_ambiguous",
		"contextVersion": 1, "decisionRevision": 0, "hasDecisionRevision": true,
		"workspaceDigest": "a1b2c3d4e5f60718293a4b5c6d7e8f90", "businessTreeSha": "11223344556677889900aabbccddeeff00112233",
		"changedFiles": []string{"M README.md"},
		"questionId": "q-fs-1", "question": "自动审查结论不明确",
	}, 200)

	msgText, _ := json.Marshal(map[string]string{
		"text": "@_user_1 回复 " + feishuShortID(tid) + " confirm_review_delivery 确认当前快照并交付",
	})
	resp := call("POST", "/api/integrations/feishu/events", map[string]any{
		"schema": "2.0",
		"header": map[string]any{
			"event_id":   "fs-evt-offline-1",
			"event_type": "im.message.receive_v1",
			"token":      "vtok_offline_123",
			"app_id":     "cli_feishu_offline_test",
		},
		"event": map[string]any{
			"sender": map[string]any{"sender_id": map[string]any{"open_id": "ou_offline_1"}},
			"message": map[string]any{
				"message_id":   "om_offline_1",
				"chat_id":      "oc_offline_1",
				"chat_type":    "group",
				"message_type": "text",
				"content":      string(msgText),
			},
		},
	}, 200)
	if resp["action"] != "replied_question" {
		t.Fatalf("expected Feishu normal replied_question, got %+v", resp)
	}
	cmds, _ := store.ListCollabCommands(tid, 20)
	var replyCmd *domain.CollabCommand
	for i := range cmds {
		if cmds[i].Kind == "reply" {
			replyCmd = &cmds[i]
		}
	}
	if replyCmd == nil {
		t.Fatal("expected a reply command created by Feishu")
	}
	var fsMetaMap map[string]any
	if err := json.Unmarshal([]byte(replyCmd.MetaJSON), &fsMetaMap); err != nil {
		t.Fatalf("failed to parse Feishu reply command metaJson: %v (raw=%q)", err, replyCmd.MetaJSON)
	}
	if fsMetaMap["replyAction"] != nil || fsMetaMap["expectedWorkspaceDigest"] != nil || fsMetaMap["expectedBusinessTreeSha"] != nil {
		t.Fatalf("Feishu reply must NEVER open a confirm_review_delivery shortcut, got meta=%+v", fsMetaMap)
	}
}

func TestConfirmReviewDeliveryEndToEndServerAndCompanion(t *testing.T) {
	t.Setenv("AGENTFLOW_AUTH_REQUIRED", "0")
	t.Setenv("WEBUDDY_DATA_DIR", t.TempDir())
	t.Setenv("WEBUDDY_TEAM_KB_DIR", t.TempDir())
	t.Setenv("WEBUDDY_COMPANION_HOME", t.TempDir())
	t.Setenv("WEBUDDY_COMPANION_DISABLE_KEYRING", "1")

	origTenant := defaultTenantStore
	defaultTenantStore = &tenantStore{path: filepath.Join(t.TempDir(), "tenants.json")}
	t.Cleanup(func() { defaultTenantStore = origTenant })

	store, err := repo.OpenTest()
	if err != nil {
		t.Fatalf("OpenTest: %v", err)
	}
	t.Cleanup(func() { store.Close() })

	srv := New(store, engine.New(store, runtime.NewManager(filepath.Join(t.TempDir(), "ws"))), tracker.NewService(), "", "")
	ts := httptest.NewServer(srv)
	defer ts.Close()

	// Real isolated git workspace on the expected working branch.
	workDir := t.TempDir()
	runCmdInDir(t, workDir, "git", "init", "-b", "Webuddy-team-sim-20261224-wts7")
	runCmdInDir(t, workDir, "git", "config", "user.email", "sim@example.com")
	runCmdInDir(t, workDir, "git", "config", "user.name", "sim")
	if err := os.WriteFile(filepath.Join(workDir, "README.md"), []byte("# WExam\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runCmdInDir(t, workDir, "git", "add", "README.md")
	runCmdInDir(t, workDir, "git", "commit", "-m", "init")

	// Controlled offline codex stub: edits README.md on `exec`, outputs ambiguous default-deny prose on `review`.
	binDir := t.TempDir()
	codexStub := `#!/bin/sh
if [ "$1" = "--version" ]; then
  echo "codex 0.0.1-test"
  exit 0
fi
if [ "$1" = "review" ]; then
  printf '%s\n' "The changes consist of a README HTML comment. Neither affects application behavior, and the diff passes whitespace validation."
  exit 0
fi
if [ "$1" = "exec" ]; then
  printf '# WExam\n\n<!-- WEBUDDY-WTS8-LOCAL-TEST -->\n' > README.md
  printf '%s\n' "已追加合法 ASCII HTML 注释到 README.md。"
  exit 0
fi
exit 2
`
	if err := os.WriteFile(filepath.Join(binDir, "codex"), []byte(codexStub), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	// Companion connected to the real local HTTP server.
	svc, err := companion.NewService(companion.Config{
		ServerURL: ts.URL,
		APIToken:  "tok-offline-e2e",
		RepoPaths: map[string]string{"wexam-sim": workDir},
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	devID, _ := svc.DeviceIdentity()
	_ = store.PutProject(domain.Project{ID: "wexam-sim", Key: "WTS", Name: "WExam Sim"})
	_, _ = store.UpsertCollabDevice(domain.CollabDevice{ID: devID, Name: "MacBook-Test", Status: "online", Tools: []string{"codex"}})

	httpJSON := func(method, path string, body any, wantCode int) map[string]any {
		t.Helper()
		var buf bytes.Buffer
		if body != nil {
			_ = json.NewEncoder(&buf).Encode(body)
		}
		req, err := http.NewRequest(method, ts.URL+path, &buf)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var raw bytes.Buffer
		_, _ = raw.ReadFrom(resp.Body)
		if resp.StatusCode != wantCode {
			t.Fatalf("%s %s: got %d want %d: %s", method, path, resp.StatusCode, wantCode, raw.String())
		}
		var out map[string]any
		_ = json.Unmarshal(raw.Bytes(), &out)
		return out
	}

	// 1. Create topic & dispatch -> Companion executes -> pauses on auto_review_ambiguous -> reports snapshot to server.
	tp := httpJSON("POST", "/api/collab/topics", map[string]any{
		"title":       "WTS-8 端到端人工确认闭环",
		"projectId":   "wexam-sim",
		"baseBranch":  "Webuddy-team-sim-20261224-wts7",
		"docMarkdown": "修改 README.md 追加 ASCII HTML 注释",
	}, 201)
	tid := tp["id"].(string)
	httpJSON("POST", "/api/collab/topics/"+tid+"/dispatch", map[string]any{
		"requestId": "disp-e2e-1", "deviceId": devID, "tool": "codex",
	}, 201)

	if applied := svc.PollCollabCommands(context.Background()); applied != 1 {
		t.Fatalf("expected Companion to claim & start 1 dispatch command, got %d", applied)
	}
	deadline := time.Now().Add(15 * time.Second)
	var pausedQ map[string]any
	for time.Now().Before(deadline) {
		svc.Outbox.Flush(context.Background())
		detail := httpJSON("GET", "/api/collab/topics/"+tid, nil, 200)
		if qs, ok := detail["questions"].([]any); ok && len(qs) > 0 {
			q0, _ := qs[len(qs)-1].(map[string]any)
			if q0["status"] == "open" && q0["reason"] == "auto_review_ambiguous" {
				pausedQ = q0
				break
			}
		}
		time.Sleep(80 * time.Millisecond)
	}
	if pausedQ == nil {
		t.Fatal("timed out waiting for auto_review_ambiguous question with trusted snapshot on server")
	}
	qid, _ := pausedQ["questionId"].(string)
	wantDigest, _ := pausedQ["workspaceDigest"].(string)
	wantTree, _ := pausedQ["businessTreeSha"].(string)
	decRevFloat, hasDecRevFloat := pausedQ["decisionRevision"].(float64)
	if qid == "" || wantDigest == "" || wantTree == "" || pausedQ["hasDecisionRevision"] != true || !hasDecRevFloat || int(decRevFloat) != 0 {
		t.Fatalf("server question missing immutable bindings (including explicit R0 decisionRevision): %+v", pausedQ)
	}
	changedRaw, _ := json.Marshal(pausedQ["changedFiles"])
	if !strings.Contains(string(changedRaw), "README.md") {
		t.Fatalf("server question missing changedFiles for user review: %s", changedRaw)
	}

	// 2a. Stale / mismatched binding MUST fail closed with 409 and keep the question open.
	httpJSON("POST", "/api/collab/topics/"+tid+"/questions/"+qid+"/reply", map[string]any{
		"requestId":        "req-e2e-confirm-stale",
		"action":           "confirm_review_delivery",
		"round":            int(pausedQ["round"].(float64)),
		"contextVersion":   int(pausedQ["contextVersion"].(float64)),
		"decisionRevision": int(decRevFloat),
		"workspaceDigest":  "00000000000000000000000000000000",
		"businessTreeSha":  wantTree,
		"reply":            "陈旧指纹必须被拒绝",
	}, 409)

	// 2b. Explicit UI confirmation built strictly from GET detail's pausedQ -> Companion polls -> delivers & freezes!
	httpJSON("POST", "/api/collab/topics/"+tid+"/questions/"+qid+"/reply", map[string]any{
		"requestId":        "req-e2e-confirm",
		"action":           "confirm_review_delivery",
		"round":            int(pausedQ["round"].(float64)),
		"contextVersion":   int(pausedQ["contextVersion"].(float64)),
		"decisionRevision": int(decRevFloat),
		"workspaceDigest":  wantDigest,
		"businessTreeSha":  wantTree,
		"reply":            "已独立核对 README.md diff 与空白校验，确认当前快照交付。",
	}, 201)

	if applied := svc.PollCollabCommands(context.Background()); applied != 1 {
		t.Fatalf("expected Companion to apply confirm_review_delivery command, got %d", applied)
	}
	svc.Outbox.Flush(context.Background())

	sheet := httpJSON("GET", "/api/collab/topics/"+tid+"/delivery-sheet", nil, 200)
	curCand, _ := sheet["currentCandidate"].(map[string]any)
	if curCand == nil {
		t.Fatalf("expected verified candidate in delivery-sheet after confirm, got %+v", sheet)
	}
	rawCand, _ := json.Marshal(curCand)
	if !strings.Contains(string(rawCand), "人工复核确认") || !strings.Contains(string(rawCand), "README.md") {
		t.Fatalf("expected 人工复核确认 check and README.md artifact in candidate, got %s", rawCand)
	}
	if gotTree, _ := curCand["frozenTreeSha"].(string); gotTree != wantTree {
		t.Fatalf("expected frozenTreeSha == paused businessTreeSha (%s), got %q (raw=%s)", wantTree, gotTree, rawCand)
	}
}

// TestStaleConfirmRejectionRecoversViaNormalReplyEndToEnd reproduces the real UI bug where:
//  1. A pause happens on auto_review_ambiguous (tree1).
//  2. The workspace mutates on disk (tree2 != tree1).
//  3. Explicit confirm_review_delivery for tree1 is queued (201) and asynchronously rejected by Companion.
//  4. The server MUST keep latestRun in waiting_human (NOT failed!), emit truthful rejection copy
//     (NEVER "找不到项目目录"), and reopen the question downgraded to decision_required with 0 candidates.
//  5. A subsequent normal reply on the reopened question MUST NOT retire the local loop, MUST re-run
//     codex exec + review preserving Round 1 baseline, and produce a fresh snapshot bound to tree2.
//  6. Explicit confirm_review_delivery against tree2 MUST succeed and freeze tree2 cleanly.
func TestStaleConfirmRejectionRecoversViaNormalReplyEndToEnd(t *testing.T) {
	t.Setenv("AGENTFLOW_AUTH_REQUIRED", "0")
	t.Setenv("WEBUDDY_DATA_DIR", t.TempDir())
	t.Setenv("WEBUDDY_TEAM_KB_DIR", t.TempDir())
	t.Setenv("WEBUDDY_COMPANION_HOME", t.TempDir())
	t.Setenv("WEBUDDY_COMPANION_DISABLE_KEYRING", "1")

	origTenant := defaultTenantStore
	defaultTenantStore = &tenantStore{path: filepath.Join(t.TempDir(), "tenants.json")}
	t.Cleanup(func() { defaultTenantStore = origTenant })

	store, err := repo.OpenTest()
	if err != nil {
		t.Fatalf("OpenTest: %v", err)
	}
	t.Cleanup(func() { store.Close() })

	srv := New(store, engine.New(store, runtime.NewManager(filepath.Join(t.TempDir(), "ws"))), tracker.NewService(), "", "")
	ts := httptest.NewServer(srv)
	defer ts.Close()

	workDir := t.TempDir()
	runCmdInDir(t, workDir, "git", "init", "-b", "sim-ui-test")
	runCmdInDir(t, workDir, "git", "config", "user.email", "sim@example.com")
	runCmdInDir(t, workDir, "git", "config", "user.name", "sim")
	if err := os.WriteFile(filepath.Join(workDir, "README.md"), []byte("# Sim Repo\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runCmdInDir(t, workDir, "git", "add", "README.md")
	runCmdInDir(t, workDir, "git", "commit", "-m", "init")

	binDir := t.TempDir()
	codexStub := `#!/bin/sh
if [ "$1" = "--version" ]; then
  echo "codex 0.0.1-test"
  exit 0
fi
if [ "$1" = "review" ]; then
  printf '%s\n' "The changes consist of a README HTML comment. Neither affects application behavior, and the diff passes whitespace validation."
  exit 0
fi
if [ "$1" = "exec" ]; then
  if ! grep -q "SYNTHETIC-MODE-A" README.md; then
    printf '\n<!-- SYNTHETIC-MODE-A -->\n' >> README.md
  fi
  printf '%s\n' "已更新 README.md。"
  exit 0
fi
exit 2
`
	if err := os.WriteFile(filepath.Join(binDir, "codex"), []byte(codexStub), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	svc, err := companion.NewService(companion.Config{
		ServerURL: ts.URL,
		APIToken:  "tok-offline-e2e-recover",
		RepoPaths: map[string]string{"sim-ui": workDir},
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	devID, _ := svc.DeviceIdentity()
	_ = store.PutProject(domain.Project{ID: "sim-ui", Key: "SIM", Name: "Sim UI"})
	_, _ = store.UpsertCollabDevice(domain.CollabDevice{ID: devID, Name: "Isolated-ModeA-Sim", Status: "online", Tools: []string{"codex"}})

	httpJSON := func(method, path string, body any, wantCode int) map[string]any {
		t.Helper()
		var buf bytes.Buffer
		if body != nil {
			_ = json.NewEncoder(&buf).Encode(body)
		}
		req, err := http.NewRequest(method, ts.URL+path, &buf)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var raw bytes.Buffer
		_, _ = raw.ReadFrom(resp.Body)
		if resp.StatusCode != wantCode {
			t.Fatalf("%s %s: got %d want %d: %s", method, path, resp.StatusCode, wantCode, raw.String())
		}
		var out map[string]any
		_ = json.Unmarshal(raw.Bytes(), &out)
		return out
	}

	waitOpenAmbiguous := func(tid, skipQID string) map[string]any {
		t.Helper()
		deadline := time.Now().Add(15 * time.Second)
		for time.Now().Before(deadline) {
			svc.Outbox.Flush(context.Background())
			detail := httpJSON("GET", "/api/collab/topics/"+tid, nil, 200)
			if qs, ok := detail["questions"].([]any); ok {
				for i := len(qs) - 1; i >= 0; i-- {
					q, _ := qs[i].(map[string]any)
					qid, _ := q["questionId"].(string)
					if qid != skipQID && q["status"] == "open" && q["reason"] == "auto_review_ambiguous" {
						return q
					}
				}
			}
			time.Sleep(80 * time.Millisecond)
		}
		t.Fatalf("timed out waiting for open auto_review_ambiguous question (skipQID=%q)", skipQID)
		return nil
	}

	// 1. Dispatch -> first pause on tree1.
	tp := httpJSON("POST", "/api/collab/topics", map[string]any{
		"title":       "过期确认拒绝后普通答复恢复闭环",
		"projectId":   "sim-ui",
		"baseBranch":  "sim-ui-test",
		"docMarkdown": "修改 README.md 追加测试注释",
	}, 201)
	tid := tp["id"].(string)
	httpJSON("POST", "/api/collab/topics/"+tid+"/dispatch", map[string]any{
		"requestId": "disp-rec-1", "deviceId": devID, "tool": "codex",
	}, 201)
	if applied := svc.PollCollabCommands(context.Background()); applied != 1 {
		t.Fatalf("expected initial dispatch applied=1, got %d", applied)
	}
	q1 := waitOpenAmbiguous(tid, "")
	qid1, _ := q1["questionId"].(string)
	digest1, _ := q1["workspaceDigest"].(string)
	tree1, _ := q1["businessTreeSha"].(string)

	// 2. Mutate README.md on disk after pause (stale drift).
	f, err := os.OpenFile(filepath.Join(workDir, "README.md"), os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString("<!-- STALE-AFTER-PAUSE -->\n"); err != nil {
		f.Close()
		t.Fatal(err)
	}
	f.Close()

	// 3. Submit confirm_review_delivery bound to old tree1 -> Companion rejects asynchronously.
	staleResp := httpJSON("POST", "/api/collab/topics/"+tid+"/questions/"+qid1+"/reply", map[string]any{
		"requestId":        "req-stale-confirm",
		"action":           "confirm_review_delivery",
		"round":            int(q1["round"].(float64)),
		"contextVersion":   int(q1["contextVersion"].(float64)),
		"decisionRevision": int(q1["decisionRevision"].(float64)),
		"workspaceDigest":  digest1,
		"businessTreeSha":  tree1,
		"reply":            "过期确认说明：用于验证异步拒单保留与恢复",
	}, 201)
	staleCmdObj, _ := staleResp["command"].(map[string]any)
	staleCmdID, _ := staleCmdObj["id"].(string)
	svc.PollCollabCommands(context.Background())
	svc.Outbox.Flush(context.Background())

	// 4. Verify run stayed waiting_human (NOT failed!), copy is truthful (NEVER 找不到项目目录),
	//    question reopened as decision_required with cleared bindings, and 0 candidates exist.
	afterReject := httpJSON("GET", "/api/collab/topics/"+tid, nil, 200)
	latestRun, _ := afterReject["latestRun"].(map[string]any)
	if latestRun["status"] != "waiting_human" {
		t.Fatalf("stale confirm rejection MUST keep latestRun in waiting_human (never failed), got %+v", latestRun)
	}
	ws, _ := afterReject["workSummary"].(map[string]any)
	if ws["state"] != "needs_reply" {
		t.Fatalf("expected workSummary.state=needs_reply after stale confirm reject, got %+v", ws)
	}
	rawRejectDetail, _ := json.Marshal(afterReject)
	if strings.Contains(string(rawRejectDetail), "找不到项目目录") || strings.Contains(string(rawRejectDetail), "恢复项目目录") {
		t.Fatalf("stale confirm rejection MUST NOT emit misleading 找不到项目目录 copy: %s", rawRejectDetail)
	}
	if !strings.Contains(string(rawRejectDetail), "拒绝了已失效的审查确认") || !strings.Contains(string(rawRejectDetail), "答复并继续") {
		t.Fatalf("expected truthful stale rejection copy with 答复并继续 recovery hint: %s", rawRejectDetail)
	}
	sheetMid := httpJSON("GET", "/api/collab/topics/"+tid+"/delivery-sheet", nil, 200)
	if sheetMid["currentCandidate"] != nil {
		t.Fatalf("expected 0 candidates after stale confirm rejection, got %+v", sheetMid["currentCandidate"])
	}
	// Verify rejected command retains payloadMarkdown and rejectReason for UI editable draft restore.
	var foundRejCmd bool
	if cmds, ok := afterReject["commands"].([]any); ok {
		for _, item := range cmds {
			cm, _ := item.(map[string]any)
			pm, _ := cm["payloadMarkdown"].(string)
			rr, _ := cm["rejectReason"].(string)
			if cm["id"] == staleCmdID && cm["status"] == "rejected" &&
				strings.Contains(pm, "过期确认说明") &&
				strings.Contains(rr, "旧审查确认已失效") {
				foundRejCmd = true
			}
		}
	}
	if !foundRejCmd {
		t.Fatalf("expected rejected confirm command %s with payloadMarkdown & rejectReason in topic detail", staleCmdID)
	}

	// 5. Submit normal recovery reply on the reopened question -> Companion MUST NOT retire loop ->
	//    re-runs exec + review preserving Round 1 baseline -> emits fresh auto_review_ambiguous bound to tree2!
	httpJSON("POST", "/api/collab/topics/"+tid+"/questions/"+qid1+"/reply", map[string]any{
		"requestId": "req-normal-recover",
		"reply":     "请按当前工作区最新 README.md 重新执行审查",
	}, 201)
	if applied := svc.PollCollabCommands(context.Background()); applied != 1 {
		t.Fatalf("expected normal recovery reply applied=1, got %d", applied)
	}
	q2 := waitOpenAmbiguous(tid, qid1)
	qid2, _ := q2["questionId"].(string)
	digest2, _ := q2["workspaceDigest"].(string)
	tree2, _ := q2["businessTreeSha"].(string)
	if tree2 == "" || tree2 == tree1 || digest2 == "" || digest2 == digest1 {
		t.Fatalf("expected fresh snapshot reflecting mutated README (tree1=%s tree2=%s digest1=%s digest2=%s)", tree1, tree2, digest1, digest2)
	}

	// 6. Explicit confirm_review_delivery against fresh consistent tree2 -> succeeds & freezes tree2!
	httpJSON("POST", "/api/collab/topics/"+tid+"/questions/"+qid2+"/reply", map[string]any{
		"requestId":        "req-fresh-confirm",
		"action":           "confirm_review_delivery",
		"round":            int(q2["round"].(float64)),
		"contextVersion":   int(q2["contextVersion"].(float64)),
		"decisionRevision": int(q2["decisionRevision"].(float64)),
		"workspaceDigest":  digest2,
		"businessTreeSha":  tree2,
		"reply":            "已核对最新 README.md（含新增标记），确认当前快照并交付。",
	}, 201)
	if applied := svc.PollCollabCommands(context.Background()); applied != 1 {
		t.Fatalf("expected fresh confirm_review_delivery applied=1, got %d", applied)
	}
	svc.Outbox.Flush(context.Background())

	sheetFinal := httpJSON("GET", "/api/collab/topics/"+tid+"/delivery-sheet", nil, 200)
	curCand, _ := sheetFinal["currentCandidate"].(map[string]any)
	if curCand == nil {
		t.Fatalf("expected delivered candidate after recovery + consistent confirm, got %+v", sheetFinal)
	}
	if gotTree, _ := curCand["frozenTreeSha"].(string); gotTree != tree2 {
		t.Fatalf("expected frozenTreeSha == fresh tree2 (%s), got %q", tree2, gotTree)
	}
	rawFinal, _ := json.Marshal(curCand)
	if !strings.Contains(string(rawFinal), "人工复核确认") || !strings.Contains(string(rawFinal), "README.md") {
		t.Fatalf("expected 人工复核确认 and README.md in recovered candidate, got %s", rawFinal)
	}
}
