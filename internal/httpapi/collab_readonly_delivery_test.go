package httpapi

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"agentflow/internal/domain"
	"agentflow/internal/engine"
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
