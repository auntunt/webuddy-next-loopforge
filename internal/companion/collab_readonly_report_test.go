package companion

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestReadOnlyReportGoalDeliversTextAnswerWithoutDiffReview(t *testing.T) {
	t.Setenv("WEBUDDY_COMPANION_HOME", t.TempDir())
	t.Setenv("WEBUDDY_COMPANION_DISABLE_KEYRING", "1")

	dir := t.TempDir()
	if err := runGit(context.Background(), dir, "init", "-b", "Webuddy-team-sim-20261224-0618"); err != nil {
		t.Fatal(err)
	}
	_ = runGit(context.Background(), dir, "config", "user.email", "t@example.com")
	_ = runGit(context.Background(), dir, "config", "user.name", "t")
	_ = os.WriteFile(filepath.Join(dir, "README.md"), []byte("# WExam\nAI online exam system.\n"), 0o600)
	_ = runGit(context.Background(), dir, "add", "README.md")
	if err := runGit(context.Background(), dir, "commit", "-m", "init"); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	var outcomeEv map[string]any
	svc, err := NewService(Config{ServerURL: "http://127.0.0.1:9", APIToken: "tok-test"})
	if err != nil {
		t.Fatal(err)
	}
	svc.API().http.Transport = rtFunc(func(r *http.Request) (*http.Response, error) {
		if strings.HasSuffix(r.URL.Path, "/entries") && r.Body != nil {
			var entry struct {
				MetaJSON string `json:"metaJson"`
			}
			var ev map[string]any
			if json.NewDecoder(r.Body).Decode(&entry) == nil && entry.MetaJSON != "" && json.Unmarshal([]byte(entry.MetaJSON), &ev) == nil && ev["kind"] == "outcome" {
				mu.Lock()
				outcomeEv = ev
				mu.Unlock()
			}
		}
		return jsonResp(200, `{"ok":true}`), nil
	})
	svc.Loops.skipPreflight = true
	// Keep the REAL verifyLoop! If it invoked `codex review --uncommitted`, it would fail
	// because no astra/codex review tool is run in this unit test.
	svc.Loops.verify = verifyLoop
	svc.Loops.run = func(_ context.Context, _ CollabLoopState) (string, error) {
		return "## WTS-2 只读验证通过\n- 当前分支：Webuddy-team-sim-20261224-0618\n- HEAD：164bf19\n- 根目录：README.md\n- 摘要：WeXam 在线考试系统。\n- 工作区校验：working tree is clean，未作任何修改。", nil
	}

	wts2Goal := "# 协作议题：WTS-3：这是隔离只读验证，仅在当前关联的 Webuddy-team-sim-20261224\n\n" +
		"## 冻结上下文快照\n- 议题：ct_5d0dfafc\n- 项目：wexam-team-sim-20261224-0618\n- 基线分支：Webuddy-team-sim-20261224-0618\n\n" +
		"## 文档正文（已冻结 v1）\n" +
		"WTS-3：这是隔离只读验证，仅在当前关联的 Webuddy-team-sim-20261224-0618 worktree 中执行。请报告工作区绝对路径、Git 当前分支和 HEAD 短提交，列出根目录文件名，并摘要 README 前几段。不要读取 .env、密钥或个人数据；不要修改文件、运行服务、提交、推送或部署。完成后返回结果。\n\n" +
		"## 交付要求\n完成后请将实际改动文件、测试/验证证据及未决问题回写到同一议题。\n"
	if _, err := svc.Loops.StartLoop(CollabLoopState{
		TopicID:          "t",
		TopicTitle:       "WTS-3：这是隔离只读验证，仅在当前关联的 Webuddy-team-sim-20261224",
		WorkspacePath:    dir,
		ExpectedBranch:   "Webuddy-team-sim-20261224-0618",
		Tool:             "codex",
		GoalPrompt:       wts2Goal,
		BaseGoalPrompt:   wts2Goal,
		HasExpectedFiles: true,
		MaxAttempts:      3,
	}); err != nil {
		t.Fatal(err)
	}
	end := loopIdle(t, svc.Loops, "done")
	if end.DeliveryKind != "text_answer" {
		t.Fatalf("expected DeliveryKind=text_answer, got %q (lastErr=%q)", end.DeliveryKind, end.LastError)
	}
	if end.HumanQuestion != "" {
		t.Fatalf("expected empty HumanQuestion on clean read-only delivery, got %q", end.HumanQuestion)
	}
	mu.Lock()
	ev := outcomeEv
	mu.Unlock()
	if ev == nil {
		t.Fatal("expected outcome loop-event to be emitted")
	}
	if ev["deliveryKind"] != "text_answer" {
		t.Fatalf("expected emitted outcome deliveryKind=text_answer, got %+v", ev)
	}
}

func TestReadOnlyGuardsRejectEmptyNormalNoChangeAndDirtyWorkspace(t *testing.T) {
	dir := t.TempDir()
	if err := runGit(context.Background(), dir, "init", "-b", "main"); err != nil {
		t.Fatal(err)
	}
	_ = runGit(context.Background(), dir, "config", "user.email", "t@example.com")
	_ = runGit(context.Background(), dir, "config", "user.name", "t")
	_ = os.WriteFile(filepath.Join(dir, "README.md"), []byte("hello\n"), 0o600)
	_ = runGit(context.Background(), dir, "add", "README.md")
	_ = runGit(context.Background(), dir, "commit", "-m", "init")

	base := CaptureWorkspaceBaseline(dir)
	wts2Goal := "只读验证：请报告当前分支与 README 摘要，不要修改文件。"

	// 1. Read-only goal with empty or bare "No changes made." output MUST be rejected.
	for _, badOut := range []string{"", "   ", "No changes made.", "未作任何修改。"} {
		st := CollabLoopState{
			WorkspacePath:    dir,
			BaseGoalPrompt:   wts2Goal,
			HasExpectedFiles: true,
			ExecutionOutput:  badOut,
			baseline:         base,
		}
		if canVerifyAsCleanTextOnlyDelivery(context.Background(), st) {
			t.Fatalf("empty/stub output %q must NOT skip verify", badOut)
		}
		if _, _, _, _, kind, err := checkLoopDeliverablesWithContract(st, nil, false, true); err == nil || kind == "text_answer" {
			t.Fatalf("empty/stub output %q must fail deliverable check, got kind=%q err=%v", badOut, kind, err)
		}
	}

	// 2. Normal code-modification goal with 0 changes MUST still be rejected even with long text output.
	for _, codeGoal := range []string{
		"修复登录接口空指针异常",
		"不要修改旧接口，请新增 v2 导出接口",
	} {
		st := CollabLoopState{
			WorkspacePath:    dir,
			BaseGoalPrompt:   codeGoal,
			HasExpectedFiles: true,
			ExecutionOutput:  "已完成详细代码分析与修复方案说明，请查看本次执行输出记录。",
			baseline:         base,
		}
		if canVerifyAsCleanTextOnlyDelivery(context.Background(), st) {
			t.Fatalf("normal code goal %q must NOT skip code review", codeGoal)
		}
		if _, _, _, _, kind, err := checkLoopDeliverablesWithContract(st, nil, false, true); err == nil || kind == "text_answer" {
			t.Fatalf("normal code goal %q with 0 changes must fail deliverable check, got kind=%q err=%v", codeGoal, kind, err)
		}
	}

	// 3. Explicit VerifyCmd MUST NOT be skipped even for a read-only goal.
	stVerify := CollabLoopState{
		WorkspacePath:    dir,
		BaseGoalPrompt:   wts2Goal,
		HasExpectedFiles: true,
		VerifyCmd:        "git status --short",
		ExecutionOutput:  "当前分支 main，工作区干净，README 摘要完成。",
		baseline:         base,
	}
	if canVerifyAsCleanTextOnlyDelivery(context.Background(), stVerify) {
		t.Fatal("explicit verifyCmd must never be bypassed")
	}

	// 4. Read-only goal when workspace was actually modified MUST NOT skip diff review.
	_ = os.WriteFile(filepath.Join(dir, "unexpected.txt"), []byte("dirty\n"), 0o600)
	stDirty := CollabLoopState{
		WorkspacePath:    dir,
		BaseGoalPrompt:   wts2Goal,
		HasExpectedFiles: true,
		ExecutionOutput:  "当前分支 main，根目录包含 README.md，摘要已完成。",
		baseline:         base,
	}
	if canVerifyAsCleanTextOnlyDelivery(context.Background(), stDirty) {
		t.Fatal("dirty workspace must NOT bypass diff review")
	}
}

func TestDecisionBlockingQuestionSurfacesRealReasonNotToolApproval(t *testing.T) {
	// 1. Ambiguous auto-review surfaces concrete reason & review detail, never "工具需要人工确认".
	l, s, _ := loopFixture(t)
	l.verify = func(context.Context, CollabLoopState) (string, error) {
		return "The working tree is clean. There are no staged, unstaged, or untracked changes to review.", fmt.Errorf("%w：自动审查结论不明确", errLoopDecision)
	}
	if _, err := l.StartLoop(s); err != nil {
		t.Fatal(err)
	}
	end := loopIdle(t, l, "waiting_human")
	if strings.Contains(end.HumanQuestion, "工具需要人工确认") {
		t.Fatalf("must not display misleading tool-approval copy, got: %q", end.HumanQuestion)
	}
	if !strings.Contains(end.HumanQuestion, "自动审查结论不明确") || !strings.Contains(end.HumanQuestion, "The working tree is clean") {
		t.Fatalf("expected real blocking reason & review output in HumanQuestion, got: %q", end.HumanQuestion)
	}

	// 2. Real tool approval / explicit human question is preserved verbatim.
	qReal := extractDecisionQuestion("Approval required: allow running database migration on staging?", errLoopDecision.Error())
	if qReal != "allow running database migration on staging?" {
		t.Fatalf("expected real approval prompt preserved, got: %q", qReal)
	}
	qZh := extractDecisionQuestion("需要人工确认：每道题答对奖励几颗星？", errLoopDecision.Error())
	if qZh != "每道题答对奖励几颗星？" {
		t.Fatalf("expected real Chinese question preserved, got: %q", qZh)
	}

	// 3. Bare empty errLoopDecision never falsely claims "工具需要人工确认".
	l2, s2, _ := loopFixture(t)
	l2.verify = func(context.Context, CollabLoopState) (string, error) {
		return "", errLoopDecision
	}
	if _, err := l2.StartLoop(s2); err != nil {
		t.Fatal(err)
	}
	end2 := loopIdle(t, l2, "waiting_human")
	if strings.Contains(end2.HumanQuestion, "工具需要人工确认") {
		t.Fatalf("empty fallback must not claim tool approval, got: %q", end2.HumanQuestion)
	}
	if !strings.Contains(end2.HumanQuestion, "人工确认") {
		t.Fatalf("expected human confirmation wording preserved, got: %q", end2.HumanQuestion)
	}
}
