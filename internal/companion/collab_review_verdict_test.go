package companion

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"agentflow/internal/domain"
)

func TestRunLoopNormalizesLegacyDeliveryPromptForHeadlessCLI(t *testing.T) {
	dir := fakeAstra(t)
	ws := t.TempDir()
	legacyPrompt := "# 协作议题：WTS-7\n\n## 文档正文（已冻结 v1）\n仅在根目录新建 WEBUDDY-WTS7-LOCAL-TEST.txt。\n\n## 交付要求\n完成后请将实际改动文件、测试/验证证据及未决问题回写到同一议题。\n"
	if _, err := runLoop(context.Background(), CollabLoopState{
		WorkspacePath:  ws,
		Tool:           "codex",
		GoalPrompt:     legacyPrompt,
		StartedAt:      time.Now(),
		MaxDurationSec: 30,
	}); err != nil {
		t.Fatalf("runLoop failed: %v", err)
	}
	rawArgs, err := os.ReadFile(filepath.Join(dir, "args"))
	if err != nil {
		t.Fatal(err)
	}
	gotArgs := string(rawArgs)
	if strings.Contains(gotArgs, "--approve-for-me") {
		t.Fatalf("headless runLoop must not relax approval flags: %q", gotArgs)
	}
	if !strings.Contains(gotArgs, domain.CollabDeliveryFooterArtifact) {
		t.Fatalf("expected runLoop to upgrade legacy delivery footer for headless CLI, got %q", gotArgs)
	}
	if strings.Contains(gotArgs, "请将实际改动文件、测试/验证证据及未决问题回写到同一议题。") {
		t.Fatalf("legacy manual write-back instruction must not reach headless CLI: %q", gotArgs)
	}
}

func TestEvaluateAutoReviewVerdicts(t *testing.T) {
	passCases := []struct {
		name   string
		review string
	}{
		{
			name:   "wts6_untracked_text_file_no_apparent_functional_regression",
			review: "The only change is an untracked text file, WEBUDDY-WTS6-LOCAL-TEST.txt. No staged or unstaged code changes were found, and the file introduces no apparent functional regression.",
		},
		{
			name:   "classic_no_issues_found",
			review: "No actionable issues found.",
		},
		{
			name:   "did_not_find_any",
			review: "I reviewed the uncommitted changes and did not find any issues.",
		},
		{
			name:   "negated_list_of_risk_nouns",
			review: "No bugs, regressions, or security concerns were found.",
		},
		{
			name:   "path_with_error_word_and_clean_pass",
			review: "Reviewed internal/httpapi/error_handler.go. Error handling looks clean; no issues found.",
		},
		{
			name:   "negated_secrets_clause",
			review: "The new file does not contain secrets or hardcoded credentials; no functional regressions introduced.",
		},
		{
			name:   "patch_is_correct",
			review: "The patch is correct and scoped to the requested file.",
		},
		{
			name:   "short_lgtm_and_pass",
			review: "PASS",
		},
		{
			name:   "chinese_no_regression",
			review: "未发现明显问题，未引入功能回归，审查通过。",
		},
		{
			name:   "chinese_no_risk",
			review: "不存在风险，无明显功能回归。",
		},
	}
	for _, tc := range passCases {
		t.Run("pass/"+tc.name, func(t *testing.T) {
			if err := evaluateAutoReview(tc.review); err != nil {
				t.Fatalf("expected pass for %q, got err=%v", tc.review, err)
			}
		})
	}

	blockDecisionCases := []struct {
		name   string
		review string
	}{
		{
			name:   "empty",
			review: "   ",
		},
		{
			name:   "clean_working_tree_wts3",
			review: "The working tree is clean. There are no staged, unstaged, or untracked changes to review.",
		},
		{
			name:   "untracked_only_without_assessment",
			review: "The only change is an untracked text file, WEBUDDY-WTS6-LOCAL-TEST.txt. No staged or unstaged code changes were found.",
		},
		{
			name:   "could_not_verify_untracked",
			review: "No staged or unstaged code changes were found, and I could not verify whether the untracked file is safe.",
		},
		{
			name:   "unclear_intent",
			review: "The only change is an untracked file. No functional regression, but it is unclear whether this file is intentional.",
		},
		{
			name:   "pass_plus_however_security_risk",
			review: "No apparent functional regression, however there is a potential security risk in token refresh.",
		},
		{
			name:   "pass_plus_but_may_fail",
			review: "No blocking issues found, but login may fail when token is empty.",
		},
		{
			name:   "pass_plus_except_missing_check",
			review: "No issues found, except missing null check in handler.go.",
		},
		{
			name:   "pass_plus_and_introduces_risk",
			review: "No functional regression, and introduces a security risk.",
		},
		{
			name:   "pass_plus_only_hardcoded_secrets",
			review: "No issues found, only an untracked file containing hardcoded secrets.",
		},
		{
			name:   "pass_plus_warning_verify_whether",
			review: "The only change is an untracked text file. No apparent functional regression. Warning: verify whether this test file should be committed.",
		},
		{
			name:   "needs_manual_review",
			review: "No obvious bugs, needs manual review before merge.",
		},
		{
			name:   "chinese_pass_plus_risk",
			review: "未发现功能回归，但存在越权风险，建议人工确认。",
		},
		{
			name:   "chinese_pass_plus_missing_validation",
			review: "未发现明显问题，但缺少边界校验。",
		},
		{
			name:   "chinese_uncertain",
			review: "无法确认该新增文件是否为预期产物，请人工核查。",
		},
		{
			name:   "explicit_approval_required",
			review: "Approval required: allow dropping legacy table?",
		},
		{
			name:   "unrecognized_neutral_prose",
			review: "Reviewed WEBUDDY-WTS6-LOCAL-TEST.txt which contains one line of text.",
		},
	}
	for _, tc := range blockDecisionCases {
		t.Run("block_decision/"+tc.name, func(t *testing.T) {
			err := evaluateAutoReview(tc.review)
			if err == nil {
				t.Fatalf("expected decision block for %q, got nil (falsely passed!)", tc.review)
			}
			if !errors.Is(err, errLoopDecision) {
				t.Fatalf("expected errLoopDecision for %q, got %v", tc.review, err)
			}
		})
	}

	findingCases := []struct {
		name   string
		review string
	}{
		{
			name:   "p1_tag",
			review: "[P1] Missing auth check in routes.go:42",
		},
		{
			name:   "multiline_fail",
			review: "Summary:\nFAIL: regression in parser",
		},
		{
			name:   "patch_is_incorrect",
			review: "The patch is incorrect because it drops error handling.",
		},
		{
			name:   "found_numbered_issues",
			review: "Found 2 blocking issues in auth.go.",
		},
	}
	for _, tc := range findingCases {
		t.Run("finding/"+tc.name, func(t *testing.T) {
			err := evaluateAutoReview(tc.review)
			if err == nil {
				t.Fatalf("expected finding error for %q, got nil", tc.review)
			}
			if errors.Is(err, errLoopDecision) {
				t.Fatalf("expected retryable finding error (not errLoopDecision) for %q, got %v", tc.review, err)
			}
			if !strings.Contains(err.Error(), "自动审查发现待修复项") {
				t.Fatalf("expected finding message for %q, got %v", tc.review, err)
			}
		})
	}
}

func TestUntrackedNewFileReviewPassDeliversArtifact(t *testing.T) {
	t.Setenv("WEBUDDY_COMPANION_HOME", t.TempDir())
	t.Setenv("WEBUDDY_COMPANION_DISABLE_KEYRING", "1")

	// Mock `codex review --uncommitted` returning the exact WTS-6 observed review text.
	binDir := t.TempDir()
	script := `#!/bin/sh
if [ "$1" = "review" ]; then
  printf '%s\n' "The only change is an untracked text file, WEBUDDY-WTS6-LOCAL-TEST.txt. No staged or unstaged code changes were found, and the file introduces no apparent functional regression."
  exit 0
fi
exit 2
`
	if err := os.WriteFile(filepath.Join(binDir, "codex"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	dir := t.TempDir()
	if err := runGit(context.Background(), dir, "init", "-b", "Webuddy-team-sim-20261224-0618"); err != nil {
		t.Fatal(err)
	}
	_ = runGit(context.Background(), dir, "config", "user.email", "t@example.com")
	_ = runGit(context.Background(), dir, "config", "user.name", "t")
	_ = os.WriteFile(filepath.Join(dir, "README.md"), []byte("# WExam\n"), 0o600)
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
		if strings.HasSuffix(r.URL.Path, "/loop-events") && r.Body != nil {
			var ev map[string]any
			if json.NewDecoder(r.Body).Decode(&ev) == nil && ev["kind"] == "outcome" {
				mu.Lock()
				outcomeEv = ev
				mu.Unlock()
			}
		}
		return jsonResp(200, `{"ok":true}`), nil
	})
	svc.Loops.skipPreflight = true
	svc.Loops.verify = verifyLoop
	svc.Loops.run = func(_ context.Context, st CollabLoopState) (string, error) {
		if err := os.WriteFile(filepath.Join(st.WorkspacePath, "WEBUDDY-WTS6-LOCAL-TEST.txt"), []byte("webuddy wts6 local test\n"), 0o644); err != nil {
			return "", err
		}
		return "已新建 WEBUDDY-WTS6-LOCAL-TEST.txt，唯一内容为一行 webuddy wts6 local test。", nil
	}

	wts6Goal := "WTS-6：隔离写入验证。若根目录没有 WEBUDDY-WTS6-LOCAL-TEST.txt，请新建它，唯一内容为一行 webuddy wts6 local test；不要修改其他文件，不要提交、推送或部署。"
	if _, err := svc.Loops.StartLoop(CollabLoopState{
		TopicID:          "t",
		TopicTitle:       "WTS-6：隔离写入验证",
		WorkspacePath:    dir,
		ExpectedBranch:   "Webuddy-team-sim-20261224-0618",
		Tool:             "codex",
		GoalPrompt:       wts6Goal,
		BaseGoalPrompt:   wts6Goal,
		HasExpectedFiles: true,
		MaxAttempts:      3,
	}); err != nil {
		t.Fatal(err)
	}

	end := loopIdle(t, svc.Loops, "done")
	if end.DeliveryKind != "artifact" {
		t.Fatalf("expected DeliveryKind=artifact, got %q (lastErr=%q)", end.DeliveryKind, end.LastError)
	}
	if end.HumanQuestion != "" {
		t.Fatalf("expected empty HumanQuestion on verified untracked artifact, got %q", end.HumanQuestion)
	}
	mu.Lock()
	ev := outcomeEv
	mu.Unlock()
	if ev == nil {
		t.Fatal("expected outcome loop-event to be emitted")
	}
	rawFiles, _ := json.Marshal(ev["files"])
	if !strings.Contains(string(rawFiles), "WEBUDDY-WTS6-LOCAL-TEST.txt") {
		t.Fatalf("expected WEBUDDY-WTS6-LOCAL-TEST.txt in outcome files, got %s", rawFiles)
	}
}

func TestUntrackedNewFileReviewWithRiskStillBlocks(t *testing.T) {
	t.Setenv("WEBUDDY_COMPANION_HOME", t.TempDir())
	t.Setenv("WEBUDDY_COMPANION_DISABLE_KEYRING", "1")

	binDir := t.TempDir()
	script := `#!/bin/sh
if [ "$1" = "review" ]; then
  printf '%s\n' "The only change is an untracked text file, WEBUDDY-WTS6-LOCAL-TEST.txt. No apparent functional regression, however it contains hardcoded credentials."
  exit 0
fi
exit 2
`
	if err := os.WriteFile(filepath.Join(binDir, "codex"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	dir := t.TempDir()
	if err := runGit(context.Background(), dir, "init", "-b", "Webuddy-team-sim-20261224-0618"); err != nil {
		t.Fatal(err)
	}
	_ = runGit(context.Background(), dir, "config", "user.email", "t@example.com")
	_ = runGit(context.Background(), dir, "config", "user.name", "t")
	_ = os.WriteFile(filepath.Join(dir, "README.md"), []byte("# WExam\n"), 0o600)
	_ = runGit(context.Background(), dir, "add", "README.md")
	if err := runGit(context.Background(), dir, "commit", "-m", "init"); err != nil {
		t.Fatal(err)
	}

	svc, err := NewService(Config{ServerURL: "http://127.0.0.1:9", APIToken: "tok-test"})
	if err != nil {
		t.Fatal(err)
	}
	svc.API().http.Transport = rtFunc(func(r *http.Request) (*http.Response, error) {
		return jsonResp(200, `{"ok":true}`), nil
	})
	svc.Loops.skipPreflight = true
	svc.Loops.verify = verifyLoop
	svc.Loops.run = func(_ context.Context, st CollabLoopState) (string, error) {
		if err := os.WriteFile(filepath.Join(st.WorkspacePath, "WEBUDDY-WTS6-LOCAL-TEST.txt"), []byte("webuddy wts6 local test\n"), 0o644); err != nil {
			return "", err
		}
		return "已新建 WEBUDDY-WTS6-LOCAL-TEST.txt。", nil
	}

	if _, err := svc.Loops.StartLoop(CollabLoopState{
		TopicID:          "t",
		TopicTitle:       "WTS-6 风险拦截验证",
		WorkspacePath:    dir,
		ExpectedBranch:   "Webuddy-team-sim-20261224-0618",
		Tool:             "codex",
		GoalPrompt:       "新建 WEBUDDY-WTS6-LOCAL-TEST.txt",
		BaseGoalPrompt:   "新建 WEBUDDY-WTS6-LOCAL-TEST.txt",
		HasExpectedFiles: true,
		MaxAttempts:      3,
	}); err != nil {
		t.Fatal(err)
	}

	end := loopIdle(t, svc.Loops, "waiting_human")
	if end.WaitReason != "decision_required" {
		t.Fatalf("expected decision_required block, got WaitReason=%q Status=%q", end.WaitReason, end.Status)
	}
	if !strings.Contains(end.HumanQuestion, "自动审查结论不明确") || !strings.Contains(end.HumanQuestion, "hardcoded credentials") {
		t.Fatalf("expected risk detail preserved in HumanQuestion, got %q", end.HumanQuestion)
	}
}
