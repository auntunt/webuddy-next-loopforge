package companion

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"agentflow/internal/domain"
)

func TestRunLoopPreservesPromptVerbatimWithoutSpeculativeRewrite(t *testing.T) {
	dir := fakeAstra(t)
	ws := t.TempDir()
	// Even when a prompt is 100% isomorphic to a legacy frozen envelope ending with the old
	// system footer, Companion MUST pass it verbatim without speculative text-based rewriting
	// because text shape alone cannot prove system provenance over user-authored content.
	isomorphicPrompt := "# 协作议题：WTS-7\n\n## 冻结上下文快照\n- 议题：ct_wts7\n\n## 文档正文（已冻结 v1）\n仅在根目录新建 WEBUDDY-WTS7-LOCAL-TEST.txt。\n\n## 交付要求\n完成后请将实际改动文件、测试/验证证据及未决问题回写到同一议题。\n"
	if _, err := runLoop(context.Background(), CollabLoopState{
		WorkspacePath:  ws,
		Tool:           "codex",
		GoalPrompt:     isomorphicPrompt,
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
	wantArgs := "exec\n-C\n" + ws + "\n--\n" + isomorphicPrompt + "\n"
	if gotArgs != wantArgs {
		t.Fatalf("runLoop must pass GoalPrompt verbatim without speculative rewrite.\ngot:  %q\nwant: %q", gotArgs, wantArgs)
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
		{
			name:   "wts8_no_behavior_effect_whitespace_only_must_stay_default_deny",
			review: "The changes consist of a README HTML comment and an untracked local test text file. Neither affects application behavior, and the diff passes whitespace validation.",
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

	// Verify strict classification: only pure default-deny prose yields errAutoReviewAmbiguous;
	// risks, uncertainty, clean-tree, and explicit approvals MUST NOT yield errAutoReviewAmbiguous.
	if err := evaluateAutoReview("The changes consist of a README HTML comment and an untracked local test text file. Neither affects application behavior, and the diff passes whitespace validation."); !errors.Is(err, errAutoReviewAmbiguous) {
		t.Fatalf("expected pure default-deny WTS-8 wording to classify as errAutoReviewAmbiguous, got %v", err)
	}
	for _, nonConfirmable := range []string{
		"",
		"The working tree is clean. There are no staged, unstaged, or untracked changes to review.",
		"No apparent functional regression, however it contains hardcoded credentials.",
		"No blocking issues found, but login may fail when token is empty.",
		"无法确认该新增文件是否为预期产物，请人工核查。",
		"Approval required: allow dropping legacy table?",
	} {
		err := evaluateAutoReview(nonConfirmable)
		if errors.Is(err, errAutoReviewAmbiguous) {
			t.Fatalf("risk/uncertainty/clean-tree/approval %q must NEVER classify as confirmable errAutoReviewAmbiguous", nonConfirmable)
		}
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
	if end.PausedWorkspaceDigest != "" {
		t.Fatalf("risk pause must NOT record confirmable workspace digest, got %q", end.PausedWorkspaceDigest)
	}
	// Attempting explicit confirm_review_delivery on a risk pause MUST be rejected.
	if _, cErr := svc.Loops.ApplyRemoteCommand(context.Background(), domain.CollabCommand{
		ID: "cmd-bad-confirm-risk", TopicID: "t", RequestID: "req-bad-confirm-risk",
		Kind: "reply", QuestionID: end.QuestionID, TargetRound: end.Round,
		PayloadMarkdown: "强行确认风险",
	}, commandMeta{ReplyAction: "confirm_review_delivery"}); cErr == nil {
		t.Fatal("confirm_review_delivery must be rejected when paused due to review risk/uncertainty")
	}
}

func TestHumanConfirmAmbiguousReviewBindingRestartAndInvalidation(t *testing.T) {
	home := t.TempDir()
	t.Setenv("WEBUDDY_COMPANION_HOME", home)
	t.Setenv("WEBUDDY_COMPANION_DISABLE_KEYRING", "1")

	dir := t.TempDir()
	if err := runGit(context.Background(), dir, "init", "-b", "Webuddy-team-sim-20261224-wts7"); err != nil {
		t.Fatal(err)
	}
	_ = runGit(context.Background(), dir, "config", "user.email", "t@example.com")
	_ = runGit(context.Background(), dir, "config", "user.name", "t")
	_ = os.WriteFile(filepath.Join(dir, "README.md"), []byte("# WExam\n"), 0o600)
	_ = runGit(context.Background(), dir, "add", "README.md")
	if err := runGit(context.Background(), dir, "commit", "-m", "init"); err != nil {
		t.Fatal(err)
	}
	// Pre-existing untracked WTS-7 file already in worktree before WTS-8 starts.
	_ = os.WriteFile(filepath.Join(dir, "WEBUDDY-WTS7-LOCAL-TEST.txt"), []byte("webuddy wts7 local test\n"), 0o644)

	binDir := t.TempDir()
	reviewScript := `#!/bin/sh
if [ "$1" = "review" ]; then
  printf '%s\n' "The changes consist of a README HTML comment and an untracked local test text file. Neither affects application behavior, and the diff passes whitespace validation."
  exit 0
fi
exit 2
`
	if err := os.WriteFile(filepath.Join(binDir, "codex"), []byte(reviewScript), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	var mu sync.Mutex
	var outcomes []map[string]any
	newSvc := func() *Service {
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
					outcomes = append(outcomes, ev)
					mu.Unlock()
				}
			}
			return jsonResp(200, `{"ok":true}`), nil
		})
		svc.Loops.skipPreflight = true
		svc.Loops.verify = verifyLoop
		svc.Loops.run = func(_ context.Context, st CollabLoopState) (string, error) {
			if err := os.WriteFile(filepath.Join(st.WorkspacePath, "README.md"), []byte("# WExam\n\n<!-- WEBUDDY-WTS8-LOCAL-TEST -->\n"), 0o600); err != nil {
				return "", err
			}
			return "已追加合法 ASCII HTML 注释到 README.md。", nil
		}
		return svc
	}

	svc1 := newSvc()
	if _, err := svc1.Loops.StartLoop(CollabLoopState{
		TopicID:             "t",
		TopicTitle:          "WTS-8：隔离已跟踪文件修改验证",
		WorkspacePath:       dir,
		ExpectedBranch:      "Webuddy-team-sim-20261224-wts7",
		Tool:                "codex",
		ContextVersion:      2,
		DecisionRevision:    1,
		HasDecisionRevision: true,
		GoalPrompt:          "修改 README.md 追加 HTML 注释",
		BaseGoalPrompt:      "修改 README.md 追加 HTML 注释",
		HasExpectedFiles:    true,
		MaxAttempts:         3,
	}); err != nil {
		t.Fatal(err)
	}

	paused := loopIdle(t, svc1.Loops, "waiting_human")
	if paused.WaitReason != "auto_review_ambiguous" || paused.PausedWorkspaceDigest == "" || paused.PausedBusinessTreeSHA == "" || paused.PausedRound != 1 || paused.PausedContextVersion != 2 || !paused.PausedHasDecisionRevision || paused.PausedDecisionRevision != 1 {
		t.Fatalf("expected auto_review_ambiguous pause with full immutable bindings, got %+v", paused)
	}

	// Simulate Companion restart: RecoverLoops must restore baseline, PausedWorkspaceDigest, PausedBusinessTreeSHA, and PausedFileHashes from disk.
	svc2 := newSvc()
	if err := svc2.Loops.RecoverLoops(context.Background()); err != nil {
		t.Fatal(err)
	}
	validMeta := commandMeta{
		ReplyAction:             "confirm_review_delivery",
		ContextVersion:          2,
		DecisionRevision:        1,
		HasDecisionRevision:     true,
		ExpectedWorkspaceDigest: paused.PausedWorkspaceDigest,
		ExpectedBusinessTreeSHA: paused.PausedBusinessTreeSHA,
	}
	// Negative binding checks: missing/zero/old/new/wrong bindings MUST ALL be rejected (fail-closed).
	badCases := []struct {
		name string
		cmd  domain.CollabCommand
		meta commandMeta
	}{
		{"wrong_question_id", domain.CollabCommand{ID: "c1", TopicID: "t", RequestID: "r1", Kind: "reply", QuestionID: "wrong-q", TargetRound: 1, PayloadMarkdown: "确认"}, validMeta},
		{"zero_target_round", domain.CollabCommand{ID: "c2", TopicID: "t", RequestID: "r2", Kind: "reply", QuestionID: paused.QuestionID, TargetRound: 0, PayloadMarkdown: "确认"}, validMeta},
		{"wrong_target_round", domain.CollabCommand{ID: "c3", TopicID: "t", RequestID: "r3", Kind: "reply", QuestionID: paused.QuestionID, TargetRound: 2, PayloadMarkdown: "确认"}, validMeta},
		{"missing_context_version", domain.CollabCommand{ID: "c4", TopicID: "t", RequestID: "r4", Kind: "reply", QuestionID: paused.QuestionID, TargetRound: 1, PayloadMarkdown: "确认"}, func() commandMeta { m := validMeta; m.ContextVersion = 0; return m }()},
		{"older_context_version", domain.CollabCommand{ID: "c5", TopicID: "t", RequestID: "r5", Kind: "reply", QuestionID: paused.QuestionID, TargetRound: 1, PayloadMarkdown: "确认"}, func() commandMeta { m := validMeta; m.ContextVersion = 1; return m }()},
		{"newer_context_version", domain.CollabCommand{ID: "c6", TopicID: "t", RequestID: "r6", Kind: "reply", QuestionID: paused.QuestionID, TargetRound: 1, PayloadMarkdown: "确认"}, func() commandMeta { m := validMeta; m.ContextVersion = 3; return m }()},
		{"missing_decision_revision", domain.CollabCommand{ID: "c7", TopicID: "t", RequestID: "r7", Kind: "reply", QuestionID: paused.QuestionID, TargetRound: 1, PayloadMarkdown: "确认"}, func() commandMeta { m := validMeta; m.HasDecisionRevision = false; m.DecisionRevision = 0; return m }()},
		{"older_decision_revision", domain.CollabCommand{ID: "c8", TopicID: "t", RequestID: "r8", Kind: "reply", QuestionID: paused.QuestionID, TargetRound: 1, PayloadMarkdown: "确认"}, func() commandMeta { m := validMeta; m.DecisionRevision = 0; return m }()},
		{"newer_decision_revision", domain.CollabCommand{ID: "c9", TopicID: "t", RequestID: "r9", Kind: "reply", QuestionID: paused.QuestionID, TargetRound: 1, PayloadMarkdown: "确认"}, func() commandMeta { m := validMeta; m.DecisionRevision = 2; return m }()},
		{"empty_workspace_digest", domain.CollabCommand{ID: "c10", TopicID: "t", RequestID: "r10", Kind: "reply", QuestionID: paused.QuestionID, TargetRound: 1, PayloadMarkdown: "确认"}, func() commandMeta { m := validMeta; m.ExpectedWorkspaceDigest = ""; return m }()},
		{"wrong_workspace_digest", domain.CollabCommand{ID: "c11", TopicID: "t", RequestID: "r11", Kind: "reply", QuestionID: paused.QuestionID, TargetRound: 1, PayloadMarkdown: "确认"}, func() commandMeta { m := validMeta; m.ExpectedWorkspaceDigest = "0000bad"; return m }()},
		{"empty_business_tree", domain.CollabCommand{ID: "c12a", TopicID: "t", RequestID: "r12a", Kind: "reply", QuestionID: paused.QuestionID, TargetRound: 1, PayloadMarkdown: "确认"}, func() commandMeta { m := validMeta; m.ExpectedBusinessTreeSHA = ""; return m }()},
		{"wrong_business_tree", domain.CollabCommand{ID: "c12", TopicID: "t", RequestID: "r12", Kind: "reply", QuestionID: paused.QuestionID, TargetRound: 1, PayloadMarkdown: "确认"}, func() commandMeta { m := validMeta; m.ExpectedBusinessTreeSHA = "deadbeef"; return m }()},
	}
	for _, bc := range badCases {
		if _, err := svc2.Loops.ApplyRemoteCommand(context.Background(), bc.cmd, bc.meta); err == nil {
			t.Fatalf("case %s: expected rejection, got nil", bc.name)
		}
	}

	// Positive explicit human confirmation with exact bindings delivers README.md (excluding pre-existing untouched WTS-7!)
	// and marks check as "人工复核确认" (not "自动审查").
	done, err := svc2.Loops.ApplyRemoteCommand(context.Background(), domain.CollabCommand{
		ID: "c-ok", TopicID: "t", RequestID: "r-ok", Kind: "reply", QuestionID: paused.QuestionID, TargetRound: 1,
		PayloadMarkdown: "已独立核对 README.md diff 与空白检查，确认放行交付。",
	}, validMeta)
	if err != nil {
		t.Fatalf("expected valid confirm_review_delivery to succeed, got %v", err)
	}
	if done.Status != "done" || done.PausedWorkspaceDigest != "" || done.ReviewConfirmSource != "human_confirmed_ambiguous_review" {
		t.Fatalf("unexpected confirmed state: %+v", done)
	}
	if !strings.Contains(done.LastEvidence, "Neither affects application behavior") || !strings.Contains(done.LastEvidence, "已独立核对 README.md diff") {
		t.Fatalf("LastEvidence must preserve both original review and human confirmation: %q", done.LastEvidence)
	}
	mu.Lock()
	if len(outcomes) != 1 {
		mu.Unlock()
		t.Fatalf("expected 1 emitted outcome, got %d", len(outcomes))
	}
	rawEv, _ := json.Marshal(outcomes[0])
	mu.Unlock()
	if !strings.Contains(string(rawEv), "README.md") || strings.Contains(string(rawEv), "WEBUDDY-WTS7-LOCAL-TEST.txt") {
		t.Fatalf("outcome files must include README.md from pre-pause baseline and exclude untouched WTS-7, got %s", rawEv)
	}
	if !strings.Contains(string(rawEv), "人工复核确认") {
		t.Fatalf("outcome checks must audibly record 人工复核确认, got %s", rawEv)
	}
}

func TestWorkspaceMutationAfterPauseInvalidatesConfirmAndBaselineSurvivesSameRoundReply(t *testing.T) {
	home := t.TempDir()
	t.Setenv("WEBUDDY_COMPANION_HOME", home)
	t.Setenv("WEBUDDY_COMPANION_DISABLE_KEYRING", "1")

	dir := t.TempDir()
	if err := runGit(context.Background(), dir, "init", "-b", "Webuddy-team-sim-20261224-wts7"); err != nil {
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
	var lastOutcome map[string]any
	var runCount int
	var reviewMode string
	reviewMode = "ambiguous"

	makeSvc := func() *Service {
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
					lastOutcome = ev
					mu.Unlock()
				}
			}
			return jsonResp(200, `{"ok":true}`), nil
		})
		svc.Loops.skipPreflight = true
		svc.Loops.verify = func(_ context.Context, _ CollabLoopState) (string, error) {
			if reviewMode == "ambiguous" {
				out := "The changes consist of a README HTML comment. Neither affects application behavior, and the diff passes whitespace validation."
				return out, evaluateAutoReview(out)
			}
			out := "No issues found."
			return out, evaluateAutoReview(out)
		}
		svc.Loops.run = func(_ context.Context, st CollabLoopState) (string, error) {
			runCount++
			if runCount == 1 {
				if err := os.WriteFile(filepath.Join(st.WorkspacePath, "README.md"), []byte("# WExam\n\n<!-- WEBUDDY-WTS8-LOCAL-TEST -->\n"), 0o600); err != nil {
					return "", err
				}
				return "已修改 README.md。", nil
			}
			// Subsequent same-round reply: add NOTES.md if requested, otherwise zero-edit re-check.
			if strings.Contains(st.GoalPrompt, "再补充 NOTES.md") {
				if err := os.WriteFile(filepath.Join(st.WorkspacePath, "NOTES.md"), []byte("extra note\n"), 0o600); err != nil {
					return "", err
				}
				return "已补充 NOTES.md。", nil
			}
			if strings.Contains(st.GoalPrompt, "不要再修改文件") {
				return "已复核 README.md，未再次修改文件。", nil
			}
			return "已复核。", nil
		}
		return svc
	}

	svc1 := makeSvc()
	if _, err := svc1.Loops.StartLoop(CollabLoopState{
		TopicID: "t", TopicTitle: "WTS-8 基线与变更失效回归", WorkspacePath: dir,
		ExpectedBranch: "Webuddy-team-sim-20261224-wts7", Tool: "codex",
		GoalPrompt: "修改 README.md", BaseGoalPrompt: "修改 README.md",
		HasExpectedFiles: true, MaxAttempts: 3,
	}); err != nil {
		t.Fatal(err)
	}
	paused := loopIdle(t, svc1.Loops, "waiting_human")
	if paused.WaitReason != "auto_review_ambiguous" || paused.PausedWorkspaceDigest == "" {
		t.Fatalf("expected auto_review_ambiguous pause, got %+v", paused)
	}

	// 1. Mutate README.md after pause -> restart -> confirm_review_delivery MUST fail and invalidate old binding!
	_ = os.WriteFile(filepath.Join(dir, "README.md"), []byte("# WExam\n\n<!-- WEBUDDY-WTS8-LOCAL-TEST-MODIFIED -->\n"), 0o600)
	svc2 := makeSvc()
	if err := svc2.Loops.RecoverLoops(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := svc2.Loops.ApplyRemoteCommand(context.Background(), domain.CollabCommand{
		ID: "c-stale", TopicID: "t", RequestID: "r-stale", Kind: "reply", QuestionID: paused.QuestionID, TargetRound: 1,
		PayloadMarkdown: "文件已变但尝试确认旧审查",
	}, commandMeta{
		ReplyAction: "confirm_review_delivery", ContextVersion: 1, DecisionRevision: 0, HasDecisionRevision: true,
		ExpectedWorkspaceDigest: paused.PausedWorkspaceDigest, ExpectedBusinessTreeSHA: paused.PausedBusinessTreeSHA,
	}); err == nil || !strings.Contains(err.Error(), "已发生变化") {
		t.Fatalf("expected file-mutation invalidation error, got %v", err)
	}
	afterInvalid := svc2.Loops.Get("t")
	if afterInvalid == nil || afterInvalid.PausedWorkspaceDigest != "" || afterInvalid.PausedBusinessTreeSHA != "" || afterInvalid.WaitReason != "decision_required" {
		t.Fatalf("expected stale confirmation invalidated, got %+v", afterInvalid)
	}

	// 2. Normal free-text reply ("本次范围满足要求，不要再修改文件") MUST NOT auto-confirm when review is still ambiguous!
	if _, err := svc2.Loops.ApplyRemoteCommand(context.Background(), domain.CollabCommand{
		ID: "c-free-text", TopicID: "t", RequestID: "r-free-text", Kind: "reply", QuestionID: paused.QuestionID, TargetRound: 1,
		PayloadMarkdown: "本次范围满足要求，不要再修改文件，继续现有审查与交付流程。",
	}, commandMeta{}); err != nil {
		t.Fatalf("free-text reply failed: %v", err)
	}
	pausedAgain := loopIdle(t, svc2.Loops, "waiting_human")
	if pausedAgain.WaitReason != "auto_review_ambiguous" {
		t.Fatalf("free-text reply must still re-run review and stay default-deny paused, got %+v", pausedAgain)
	}

	// 3. Now review passes after a same-round reply making a subsequent file addition (NOTES.md)
	//    without touching pre-pause README.md: preserved baseline across restart MUST retain BOTH!
	reviewMode = "pass"
	if _, err := svc2.Loops.ApplyRemoteCommand(context.Background(), domain.CollabCommand{
		ID: "c-pass-followup", TopicID: "t", RequestID: "r-pass-followup", Kind: "reply", QuestionID: pausedAgain.QuestionID, TargetRound: 1,
		PayloadMarkdown: "保留已改 README.md，再补充 NOTES.md 并继续审查。",
	}, commandMeta{}); err != nil {
		t.Fatalf("same-round follow-up reply failed: %v", err)
	}
	done := loopIdle(t, svc2.Loops, "done")
	if done.DeliveryKind != "artifact" {
		t.Fatalf("expected artifact delivery with preserved baseline, got kind=%q err=%q", done.DeliveryKind, done.LastError)
	}
	mu.Lock()
	rawEv, _ := json.Marshal(lastOutcome)
	mu.Unlock()
	if !strings.Contains(string(rawEv), "README.md") || !strings.Contains(string(rawEv), "NOTES.md") {
		t.Fatalf("same-round reply after restart must deliver BOTH pre-pause README.md and post-pause NOTES.md, got %s", rawEv)
	}

	// 4. Also verify a same-round reply making ZERO extra edits after pause + restart STILL delivers pre-pause README.md.
	reviewMode = "ambiguous"
	runCount = 0
	dir2 := t.TempDir()
	if err := runGit(context.Background(), dir2, "init", "-b", "Webuddy-team-sim-20261224-wts7"); err != nil {
		t.Fatal(err)
	}
	_ = runGit(context.Background(), dir2, "config", "user.email", "t@example.com")
	_ = runGit(context.Background(), dir2, "config", "user.name", "t")
	_ = os.WriteFile(filepath.Join(dir2, "README.md"), []byte("# WExam\n"), 0o600)
	_ = runGit(context.Background(), dir2, "add", "README.md")
	if err := runGit(context.Background(), dir2, "commit", "-m", "init"); err != nil {
		t.Fatal(err)
	}
	t.Setenv("WEBUDDY_COMPANION_HOME", t.TempDir())
	svc3 := makeSvc()
	if _, err := svc3.Loops.StartLoop(CollabLoopState{
		TopicID: "t", TopicTitle: "WTS-8 零额外修改续跑回归", WorkspacePath: dir2,
		ExpectedBranch: "Webuddy-team-sim-20261224-wts7", Tool: "codex",
		GoalPrompt: "修改 README.md", BaseGoalPrompt: "修改 README.md",
		HasExpectedFiles: true, MaxAttempts: 3,
	}); err != nil {
		t.Fatal(err)
	}
	p3 := loopIdle(t, svc3.Loops, "waiting_human")
	svc4 := makeSvc()
	if err := svc4.Loops.RecoverLoops(context.Background()); err != nil {
		t.Fatal(err)
	}
	reviewMode = "pass"
	if _, err := svc4.Loops.ApplyRemoteCommand(context.Background(), domain.CollabCommand{
		ID: "c-pass-noedit", TopicID: "t", RequestID: "r-pass-noedit", Kind: "reply", QuestionID: p3.QuestionID, TargetRound: 1,
		PayloadMarkdown: "不要再修改文件，继续审查并交付。",
	}, commandMeta{}); err != nil {
		t.Fatalf("same-round zero-edit reply failed: %v", err)
	}
	done4 := loopIdle(t, svc4.Loops, "done")
	if done4.DeliveryKind != "artifact" {
		t.Fatalf("expected artifact delivery on zero-edit reply after restart, got kind=%q err=%q", done4.DeliveryKind, done4.LastError)
	}
	mu.Lock()
	rawEv4, _ := json.Marshal(lastOutcome)
	mu.Unlock()
	if !strings.Contains(string(rawEv4), "README.md") {
		t.Fatalf("same-round zero-edit reply after restart must still deliver pre-pause README.md, got %s", rawEv4)
	}
}

func TestConfirmAmbiguousReviewTOCTOUAndABAAgainstSnapshotArtifactsAndFreeze(t *testing.T) {
	const contentA = "# WExam\n\n<!-- WEBUDDY-WTS8-LOCAL-TEST -->\n"
	const contentB = "# WExam\n\n<!-- TAMPERED-IN-FLIGHT-B -->\n"

	initRepo := func(t *testing.T) string {
		t.Helper()
		dir := t.TempDir()
		if err := runGit(context.Background(), dir, "init", "-b", "Webuddy-team-sim-20261224-wts7"); err != nil {
			t.Fatal(err)
		}
		_ = runGit(context.Background(), dir, "config", "user.email", "t@example.com")
		_ = runGit(context.Background(), dir, "config", "user.name", "t")
		_ = os.WriteFile(filepath.Join(dir, "README.md"), []byte("# WExam\n"), 0o600)
		_ = runGit(context.Background(), dir, "add", "README.md")
		if err := runGit(context.Background(), dir, "commit", "-m", "init"); err != nil {
			t.Fatal(err)
		}
		return dir
	}

	// 1. ABA during captureWorkspaceSnapshot itself (tree captures A, file read sees B, disk restored to A):
	//    Single-pass hashFileSinglePass computes fileSHA and Git blob OID from the exact same stream,
	//    so tree(A) vs blobOID(B) MUST fail closed instead of splitting PausedBusinessTreeSHA and PausedFileHashes.
	t.Run("capture_snapshot_aba_fails_closed", func(t *testing.T) {
		dir := initRepo(t)
		readmePath := filepath.Join(dir, "README.md")
		_ = os.WriteFile(readmePath, []byte(contentA), 0o600)

		beforeSnapshotFileReadHook = func(rel string) {
			if rel == "README.md" {
				_ = os.WriteFile(readmePath, []byte(contentB), 0o600)
			}
		}
		afterSnapshotFileReadHook = func(rel string) {
			if rel == "README.md" {
				_ = os.WriteFile(readmePath, []byte(contentA), 0o600)
			}
		}
		t.Cleanup(func() {
			beforeSnapshotFileReadHook = nil
			afterSnapshotFileReadHook = nil
		})

		if _, err := captureWorkspaceSnapshot(context.Background(), dir); err == nil {
			t.Fatal("captureWorkspaceSnapshot MUST reject A->B->A write between ComputeBusinessTreeSHA and file read")
		}
		// Disk is back to A; without the ABA write, snapshot succeeds cleanly.
		beforeSnapshotFileReadHook = nil
		afterSnapshotFileReadHook = nil
		snap, err := captureWorkspaceSnapshot(context.Background(), dir)
		if err != nil || snap.BusinessTreeSHA == "" || snap.FileHashes["README.md"] != sha256HexBytes([]byte(contentA)) {
			t.Fatalf("clean captureWorkspaceSnapshot failed: snap=%+v err=%v", snap, err)
		}
	})

	// 2. ABA during artifact upload read (disk is A before and after, os.OpenInRoot reads B, restored to A):
	//    Direct per-file SHA-256 verification against immutable pause pin MUST reject with 0 /sources uploads and 0 outcomes.
	t.Run("artifact_read_aba_rejected_before_upload_and_commit", func(t *testing.T) {
		t.Setenv("WEBUDDY_COMPANION_HOME", t.TempDir())
		t.Setenv("WEBUDDY_COMPANION_DISABLE_KEYRING", "1")
		dir := initRepo(t)
		readmePath := filepath.Join(dir, "README.md")

		var mu sync.Mutex
		sourceUploads := 0
		outcomes := 0
		svc, err := NewService(Config{ServerURL: "http://127.0.0.1:9", APIToken: "tok-test"})
		if err != nil {
			t.Fatal(err)
		}
		svc.API().http.Transport = rtFunc(func(r *http.Request) (*http.Response, error) {
			mu.Lock()
			defer mu.Unlock()
			if strings.HasSuffix(r.URL.Path, "/entries") && r.Body != nil {
				var entry struct {
					MetaJSON string `json:"metaJson"`
				}
				var ev map[string]any
				if json.NewDecoder(r.Body).Decode(&entry) == nil && entry.MetaJSON != "" && json.Unmarshal([]byte(entry.MetaJSON), &ev) == nil && ev["kind"] == "outcome" {
					outcomes++
				}
			}
			return jsonResp(200, `{"ok":true}`), nil
		})
		svc.Loops.skipPreflight = true
		svc.Loops.verify = func(_ context.Context, _ CollabLoopState) (string, error) {
			out := "The changes consist of a README HTML comment. Neither affects application behavior."
			return out, evaluateAutoReview(out)
		}
		svc.Loops.run = func(_ context.Context, st CollabLoopState) (string, error) {
			if err := os.WriteFile(filepath.Join(st.WorkspacePath, "README.md"), []byte(contentA), 0o600); err != nil {
				return "", err
			}
			return "done A", nil
		}
		if _, err := svc.Loops.StartLoop(CollabLoopState{
			TopicID: "t", TopicTitle: "ABA Artifact Test", WorkspacePath: dir,
			ExpectedBranch: "Webuddy-team-sim-20261224-wts7", Tool: "codex",
			ContextVersion: 1, DecisionRevision: 0, HasDecisionRevision: true,
			GoalPrompt: "修改 README.md", BaseGoalPrompt: "修改 README.md", HasExpectedFiles: true, MaxAttempts: 3,
		}); err != nil {
			t.Fatal(err)
		}
		paused := loopIdle(t, svc.Loops, "waiting_human")
		if paused.WaitReason != "auto_review_ambiguous" || paused.PausedBusinessTreeSHA == "" {
			t.Fatalf("expected ambiguous pause, got %+v", paused)
		}

		// Inject exact A->B->A right around os.OpenInRoot for README.md.
		svc.Loops.beforeArtifactRead = func(rel string) {
			if rel == "README.md" {
				_ = os.WriteFile(readmePath, []byte(contentB), 0o600)
			}
		}
		svc.Loops.afterArtifactRead = func(rel string) {
			if rel == "README.md" {
				_ = os.WriteFile(readmePath, []byte(contentA), 0o600)
			}
		}

		_, cErr := svc.Loops.ApplyRemoteCommand(context.Background(), domain.CollabCommand{
			ID: "c-aba-art", TopicID: "t", RequestID: "r-aba-art", Kind: "reply",
			QuestionID: paused.QuestionID, TargetRound: 1, PayloadMarkdown: "确认交付",
		}, commandMeta{
			ReplyAction: "confirm_review_delivery", ContextVersion: 1, DecisionRevision: 0, HasDecisionRevision: true,
			ExpectedWorkspaceDigest: paused.PausedWorkspaceDigest, ExpectedBusinessTreeSHA: paused.PausedBusinessTreeSHA,
		})
		if cErr == nil {
			t.Fatal("confirm_review_delivery MUST abort on artifact-read A->B->A even when disk is restored to A")
		}
		// Prove disk really is back to A right now (showing before/after digest alone would have been fooled!).
		afterDisk, _ := os.ReadFile(readmePath)
		if string(afterDisk) != contentA {
			t.Fatalf("expected disk restored to A, got %q", string(afterDisk))
		}
		mu.Lock()
		gotUploads, gotOutcomes := sourceUploads, outcomes
		mu.Unlock()
		if gotUploads != 0 || gotOutcomes != 0 {
			t.Fatalf("expected 0 source uploads and 0 outcomes on artifact-read ABA, got uploads=%d outcomes=%d", gotUploads, gotOutcomes)
		}
		cur := svc.Loops.Get("t")
		if cur == nil || cur.Status != "waiting_human" || cur.WaitReason != "decision_required" || cur.PausedWorkspaceDigest != "" || cur.PausedBusinessTreeSHA != "" {
			t.Fatalf("expected loop stayed waiting_human and invalidated confirmation, got %+v", cur)
		}
	})

	// 3. Concurrent drift right before commit (after staging/upload, before l.save(done)):
	//    MUST abort with 0 emitted outcome events and invalidate confirmation.
	t.Run("pre_commit_drift_aborts_before_done_and_outcome", func(t *testing.T) {
		t.Setenv("WEBUDDY_COMPANION_HOME", t.TempDir())
		t.Setenv("WEBUDDY_COMPANION_DISABLE_KEYRING", "1")
		dir := initRepo(t)
		readmePath := filepath.Join(dir, "README.md")

		var mu sync.Mutex
		outcomes := 0
		svc, err := NewService(Config{ServerURL: "http://127.0.0.1:9", APIToken: "tok-test"})
		if err != nil {
			t.Fatal(err)
		}
		svc.API().http.Transport = rtFunc(func(r *http.Request) (*http.Response, error) {
			mu.Lock()
			defer mu.Unlock()
			if strings.HasSuffix(r.URL.Path, "/entries") && r.Body != nil {
				var entry struct {
					MetaJSON string `json:"metaJson"`
				}
				var ev map[string]any
				if json.NewDecoder(r.Body).Decode(&entry) == nil && entry.MetaJSON != "" && json.Unmarshal([]byte(entry.MetaJSON), &ev) == nil && ev["kind"] == "outcome" {
					outcomes++
				}
			}
			return jsonResp(200, `{"ok":true}`), nil
		})
		svc.Loops.skipPreflight = true
		svc.Loops.verify = func(_ context.Context, _ CollabLoopState) (string, error) {
			out := "The changes consist of a README HTML comment. Neither affects application behavior."
			return out, evaluateAutoReview(out)
		}
		svc.Loops.run = func(_ context.Context, st CollabLoopState) (string, error) {
			return "done A", os.WriteFile(filepath.Join(st.WorkspacePath, "README.md"), []byte(contentA), 0o600)
		}
		if _, err := svc.Loops.StartLoop(CollabLoopState{
			TopicID: "t", TopicTitle: "Pre-commit Drift Test", WorkspacePath: dir,
			ExpectedBranch: "Webuddy-team-sim-20261224-wts7", Tool: "codex",
			ContextVersion: 1, DecisionRevision: 0, HasDecisionRevision: true,
			GoalPrompt: "修改 README.md", BaseGoalPrompt: "修改 README.md", HasExpectedFiles: true, MaxAttempts: 3,
		}); err != nil {
			t.Fatal(err)
		}
		paused := loopIdle(t, svc.Loops, "waiting_human")
		svc.Loops.beforeConfirmCommit = func() {
			_ = os.WriteFile(readmePath, []byte(contentB), 0o600)
		}
		if _, err := svc.Loops.ApplyRemoteCommand(context.Background(), domain.CollabCommand{
			ID: "c-drift", TopicID: "t", RequestID: "r-drift", Kind: "reply",
			QuestionID: paused.QuestionID, TargetRound: 1, PayloadMarkdown: "确认交付",
		}, commandMeta{
			ReplyAction: "confirm_review_delivery", ContextVersion: 1, DecisionRevision: 0, HasDecisionRevision: true,
			ExpectedWorkspaceDigest: paused.PausedWorkspaceDigest, ExpectedBusinessTreeSHA: paused.PausedBusinessTreeSHA,
		}); err == nil {
			t.Fatal("pre-commit drift MUST abort confirmation")
		}
		mu.Lock()
		gotOutcomes := outcomes
		mu.Unlock()
		if gotOutcomes != 0 {
			t.Fatalf("expected 0 outcomes on pre-commit drift, got %d", gotOutcomes)
		}
		cur := svc.Loops.Get("t")
		if cur == nil || cur.Status != "waiting_human" || cur.WaitReason != "decision_required" || cur.PausedWorkspaceDigest != "" {
			t.Fatalf("expected loop stayed waiting_human and invalidated confirmation, got %+v", cur)
		}
	})

	// 4. Auto-freeze ABA counterexample (A->B right before git add -A in ComputeBusinessTreeSHA, B->A right after):
	//    Both pre-freeze and post-freeze workspace digests equal A, YET FreezeCandidateSnapshot's direct
	//    immutable ExpectedTreeSHA check MUST catch tree(B) != tree(A) and emit 0 freeze uploads & 0 refs;
	//    then the clean path succeeds with FrozenTreeSHA == tree(A) and keyFileDigests["README.md"] == sha256(A).
	t.Run("autofreeze_aba_rejected_and_clean_path_succeeds", func(t *testing.T) {
		t.Setenv("WEBUDDY_COMPANION_HOME", t.TempDir())
		t.Setenv("WEBUDDY_COMPANION_DISABLE_KEYRING", "1")
		dir := initRepo(t)
		readmePath := filepath.Join(dir, "README.md")
		_ = os.WriteFile(readmePath, []byte(contentA), 0o600)

		snapA, err := captureWorkspaceSnapshot(context.Background(), dir)
		if err != nil {
			t.Fatal(err)
		}
		pin := &confirmedWorkspacePin{
			WorkspaceDigest: snapA.Digest,
			HeadSHA:         snapA.HeadSHA,
			BusinessTreeSHA: snapA.BusinessTreeSHA,
			FileHashes:      snapA.FileHashes,
		}

		var mu sync.Mutex
		freezeUploads := 0
		var uploadedTreeSHA string
		var uploadedReadmeDigest string
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			defer mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			if strings.HasSuffix(r.URL.Path, "/delivery-sheet") {
				_, _ = w.Write([]byte(`{"workItem":{"id":"t-freeze","projectId":"p1","baseBranch":"Webuddy-team-sim-20261224-wts7"},"candidates":[{"id":"cand_1","runId":"ev_1","versionLabel":"V1"}]}`))
				return
			}
			if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/candidates") {
				freezeUploads++
				var body map[string]any
				_ = json.NewDecoder(r.Body).Decode(&body)
				uploadedTreeSHA, _ = body["treeSha"].(string)
				if kfd, ok := body["keyFileDigests"].(map[string]any); ok {
					uploadedReadmeDigest, _ = kfd["README.md"].(string)
				}
				_, _ = w.Write([]byte(`{"ok":true,"candidate":{"id":"cand_1","treeSha":"` + uploadedTreeSHA + `"}}`))
				return
			}
			_, _ = w.Write([]byte(`{"ok":true}`))
		}))
		defer ts.Close()

		svc, err := NewService(Config{ServerURL: ts.URL, APIToken: "tok-test"})
		if err != nil {
			t.Fatal(err)
		}

		// Inject exact A->B->A inside ComputeBusinessTreeSHA ONLY during FreezeCandidateSnapshot (second call after pre-check).
		calls := 0
		beforeBusinessTreeAddHook = func(wt string) {
			calls++
			if calls == 2 {
				_ = os.WriteFile(readmePath, []byte(contentB), 0o600)
			}
		}
		afterBusinessTreeAddHook = func(wt string) {
			if calls == 2 {
				_ = os.WriteFile(readmePath, []byte(contentA), 0o600)
			}
		}
		t.Cleanup(func() {
			beforeBusinessTreeAddHook = nil
			afterBusinessTreeAddHook = nil
		})

		loopSt := CollabLoopState{TopicID: "t-freeze", WorkspacePath: dir, ExpectedBranch: "Webuddy-team-sim-20261224-wts7"}
		svc.autoFreezeDeliveredLoopCandidateWithPin(context.Background(), loopSt, "ev_1", "summary", "", pin)
		if calls != 2 {
			t.Fatalf("expected ComputeBusinessTreeSHA ABA hook to fire on freeze call #2, got calls=%d", calls)
		}

		// Verify disk is STILL A (proving before/after workspace digest alone would have been fooled!).
		beforeBusinessTreeAddHook = nil
		afterBusinessTreeAddHook = nil
		postSnap, err := captureWorkspaceSnapshot(context.Background(), dir)
		if err != nil || postSnap.Digest != snapA.Digest {
			t.Fatalf("expected disk restored to A, got err=%v digest=%s want=%s", err, postSnap.Digest, snapA.Digest)
		}
		mu.Lock()
		gotFreezeUploads := freezeUploads
		mu.Unlock()
		if gotFreezeUploads != 0 {
			t.Fatalf("auto-freeze MUST NOT upload frozen tree B under A->B->A attack, got uploads=%d", gotFreezeUploads)
		}
		if _, refErr := gitOutput(context.Background(), dir, "rev-parse", "--verify", "refs/webuddy/candidates/t-freeze/cand_1"); refErr == nil {
			t.Fatal("candidate ref MUST NOT be created when FreezeCandidateSnapshot rejects ABA tree mismatch")
		}

		// Clean path (no ABA mutation): freeze MUST succeed and upload exact immutable FrozenTreeSHA == tree(A) & README digest == sha256(A).
		svc.autoFreezeDeliveredLoopCandidateWithPin(context.Background(), loopSt, "ev_1", "summary", "", pin)
		mu.Lock()
		gotFreezeUploads = freezeUploads
		gotTree := uploadedTreeSHA
		gotReadme := uploadedReadmeDigest
		mu.Unlock()
		if gotFreezeUploads != 1 || gotTree != snapA.BusinessTreeSHA || gotReadme != sha256HexBytes([]byte(contentA)) {
			t.Fatalf("clean auto-freeze expected 1 upload with tree=%s readme=%s, got uploads=%d tree=%s readme=%s",
				snapA.BusinessTreeSHA, sha256HexBytes([]byte(contentA)), gotFreezeUploads, gotTree, gotReadme)
		}
	})

	// 5. Mode, symlink ABA, and exclusion boundaries.
	t.Run("mode_symlink_aba_and_exclusions", func(t *testing.T) {
		dir := initRepo(t)
		scriptPath := filepath.Join(dir, "run.sh")
		_ = os.WriteFile(scriptPath, []byte("#!/bin/sh\necho ok\n"), 0o644)
		snap1, err := captureWorkspaceSnapshot(context.Background(), dir)
		if err != nil {
			t.Fatal(err)
		}
		// Flip executable mode bit (0644 -> 0755): digest AND businessTreeSHA MUST change.
		if err := os.Chmod(scriptPath, 0o755); err != nil {
			t.Fatal(err)
		}
		snap2, err := captureWorkspaceSnapshot(context.Background(), dir)
		if err != nil {
			t.Fatal(err)
		}
		if snap2.Digest == snap1.Digest || snap2.BusinessTreeSHA == snap1.BusinessTreeSHA {
			t.Fatalf("chmod +x must change both Digest and BusinessTreeSHA: snap1=%+v snap2=%+v", snap1, snap2)
		}

		// Symlink ABA during snapshot capture (tree sees targetA, os.Readlink sees targetB, restored to targetA): MUST fail closed.
		linkPath := filepath.Join(dir, "doc-link")
		if err := os.Symlink("README.md", linkPath); err != nil {
			t.Fatal(err)
		}
		beforeSnapshotFileReadHook = func(rel string) {
			if rel == "doc-link" {
				_ = os.Remove(linkPath)
				_ = os.Symlink("run.sh", linkPath)
			}
		}
		afterSnapshotFileReadHook = func(rel string) {
			if rel == "doc-link" {
				_ = os.Remove(linkPath)
				_ = os.Symlink("README.md", linkPath)
			}
		}
		t.Cleanup(func() {
			beforeSnapshotFileReadHook = nil
			afterSnapshotFileReadHook = nil
		})
		if _, err := captureWorkspaceSnapshot(context.Background(), dir); err == nil {
			t.Fatal("symlink target ABA during captureWorkspaceSnapshot MUST fail closed")
		}
		beforeSnapshotFileReadHook = nil
		afterSnapshotFileReadHook = nil
		snapLink, err := captureWorkspaceSnapshot(context.Background(), dir)
		if err != nil || snapLink.FileHashes["doc-link"] != "link:README.md" {
			t.Fatalf("clean symlink snapshot failed: snap=%+v err=%v", snapLink, err)
		}

		// Excluded metadata (.webuddy-handoff.md) must NOT pollute BusinessTreeSHA.
		_ = os.WriteFile(filepath.Join(dir, ".webuddy-handoff.md"), []byte("handoff\n"), 0o600)
		snapWithMeta, err := captureWorkspaceSnapshot(context.Background(), dir)
		if err != nil {
			t.Fatal(err)
		}
		if snapWithMeta.BusinessTreeSHA != snapLink.BusinessTreeSHA {
			t.Fatalf("excluded .webuddy-handoff.md must not alter BusinessTreeSHA: got %s want %s", snapWithMeta.BusinessTreeSHA, snapLink.BusinessTreeSHA)
		}
	})
}

func TestPollCollabCommandsHTTPDisconnectDoesNotKillConfirmAutoFreeze(t *testing.T) {
	t.Setenv("WEBUDDY_COMPANION_HOME", t.TempDir())
	t.Setenv("WEBUDDY_COMPANION_DISABLE_KEYRING", "1")

	dir := t.TempDir()
	runGitOrFail := func(args ...string) string {
		t.Helper()
		out, err := gitOutput(context.Background(), dir, args...)
		if err != nil {
			t.Fatalf("git %v: %v", args, err)
		}
		return strings.TrimSpace(out)
	}
	runGitOrFail("init", "-b", "sim-ui-test")
	runGitOrFail("config", "user.email", "test@example.com")
	runGitOrFail("config", "user.name", "Test")
	readmePath := filepath.Join(dir, "README.md")
	if err := os.WriteFile(readmePath, []byte("# Repo\n\nBaseline.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runGitOrFail("add", "README.md")
	runGitOrFail("commit", "-m", "init")
	baseHead := runGitOrFail("rev-parse", "HEAD")

	// Keep working tree clean at HEAD before StartLoop so baseline == HEAD;
	// svc.Loops.run writes deliveredBody and triggers the ambiguous-review pause.
	deliveredBody := "# Repo\n\nBaseline.\n\n<!-- SYNTHETIC-MODE-A-UI-TEST -->\n<!-- SYNTHETIC-STALE-PATCH-20261224 -->\n"
	commonDir, err := gitCommonDir(context.Background(), dir)
	if err != nil {
		t.Fatalf("gitCommonDir: %v", err)
	}

	const topicID = "t"
	const cmdID = "cmd_poll_disconnect_1"
	const candID = "dc_poll_disconnect_v1"

	var mu sync.Mutex
	var pollClientCancel context.CancelFunc
	var queuedCmd *domain.CollabCommand
	freezeDoneCh := make(chan struct{}, 1)
	ackDoneCh := make(chan struct{}, 1)
	var freezeBody map[string]any
	var ackStatus string
	var verifiedEventID string

	collabSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/entries"):
			var entry struct {
				MetaJSON string `json:"metaJson"`
			}
			_ = json.NewDecoder(r.Body).Decode(&entry)
			var ev map[string]any
			if entry.MetaJSON != "" && json.Unmarshal([]byte(entry.MetaJSON), &ev) == nil {
				if id, _ := ev["eventId"].(string); id != "" {
					mu.Lock()
					verifiedEventID = id
					mu.Unlock()
				}
				if cid, _ := ev["commandId"].(string); cid != "" {
					if st, _ := ev["status"].(string); st != "" {
						mu.Lock()
						ackStatus = st
						mu.Unlock()
						select {
						case ackDoneCh <- struct{}{}:
						default:
						}
					}
				}
			}
			_, _ = w.Write([]byte(`{"ok":true,"entry":{"id":"e_1"}}`))
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/delivery-sheet"):
			// Simulate the browser's 1.5s AbortSignal.timeout firing right before FreezeCandidateSnapshot
			// runs `git archive --format=tar.gz` — previously this killed git with `signal: killed`.
			mu.Lock()
			evID := verifiedEventID
			cancelFn := pollClientCancel
			mu.Unlock()
			if cancelFn != nil {
				cancelFn()
				time.Sleep(40 * time.Millisecond)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"workItem": map[string]any{"id": topicID, "projectId": "sim-ui", "baseBranch": "sim-ui-test"},
				"candidates": []map[string]any{{
					"id":                candID,
					"runId":             evID,
					"versionLabel":      "V1",
					"baselineCommitSha": baseHead,
					"baseBranch":        "sim-ui-test",
				}},
			})
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/candidates"):
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			freezeBody = body
			mu.Unlock()
			select {
			case freezeDoneCh <- struct{}{}:
			default:
			}
			_, _ = w.Write([]byte(`{"ok":true,"candidate":{"id":"cand_1"}}`))
		default:
			_, _ = w.Write([]byte(`{"ok":true}`))
		}
	}))
	defer collabSrv.Close()

	svc, err := NewService(Config{
		ServerURL:  collabSrv.URL,
		APIToken:   "tok-test",
		DeviceID:   "dev_test_poll",
		DeviceName: "Test-Poll-Disconnect",
		RepoPaths:  map[string]string{"sim-ui": dir},
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	svc.Loops.skipPreflight = true
	svc.Loops.run = func(_ context.Context, st CollabLoopState) (string, error) {
		if err := os.WriteFile(filepath.Join(st.WorkspacePath, "README.md"), []byte(deliveredBody), 0o600); err != nil {
			return "", err
		}
		return "已向合成仓库 README.md 追加 HTML 注释。", nil
	}
	svc.Loops.verify = func(_ context.Context, _ CollabLoopState) (string, error) {
		out := "The changes consist of a README HTML comment. Neither affects application behavior."
		return out, evaluateAutoReview(out)
	}
	if _, err := svc.Loops.StartLoop(CollabLoopState{
		TopicID:              topicID,
		TopicTitle:           "Poll Disconnect Auto-Freeze Test",
		ProjectID:            "sim-ui",
		WorkspacePath:        dir,
		ExpectedGitCommonDir: commonDir,
		ExpectedBranch:       "sim-ui-test",
		Tool:                 "codex",
		Round:                1,
		ContextVersion:       2,
		DecisionRevision:     0,
		HasDecisionRevision:  true,
		HasExpectedFiles:     true,
		GoalPrompt:           "仅修改 README.md",
		BaseGoalPrompt:       "仅修改 README.md",
		MaxAttempts:          3,
		MaxDurationSec:       300,
	}); err != nil {
		t.Fatalf("StartLoop: %v", err)
	}
	paused := loopIdle(t, svc.Loops, "waiting_human")
	if paused.WaitReason != "auto_review_ambiguous" || paused.PausedBusinessTreeSHA == "" {
		t.Fatalf("expected ambiguous review pause with pinned tree, got %+v", paused)
	}
	snap, err := captureWorkspaceSnapshot(context.Background(), dir)
	if err != nil {
		t.Fatalf("captureWorkspaceSnapshot: %v", err)
	}
	if paused.PausedBusinessTreeSHA != snap.BusinessTreeSHA {
		t.Fatalf("paused businessTreeSha=%s, want %s", paused.PausedBusinessTreeSHA, snap.BusinessTreeSHA)
	}

	metaBytes, _ := json.Marshal(map[string]any{
		"replyAction":             "confirm_review_delivery",
		"questionId":              paused.QuestionID,
		"contextVersion":          2,
		"decisionRevision":        0,
		"hasDecisionRevision":     true,
		"round":                   1,
		"expectedWorkspaceDigest": paused.PausedWorkspaceDigest,
		"expectedBusinessTreeSha": paused.PausedBusinessTreeSHA,
	})
	mu.Lock()
	queuedCmd = &domain.CollabCommand{
		ID:              cmdID,
		TopicID:         topicID,
		RequestID:       "req-poll-disconnect-confirm",
		Kind:            "reply",
		TargetDeviceID:  "dev_test_poll",
		TargetRound:     1,
		QuestionID:      paused.QuestionID,
		Tool:            "codex",
		PayloadMarkdown: "已核对一致快照，确认交付",
		MetaJSON:        string(metaBytes),
	}
	mu.Unlock()

	serveCtx, serveCancel := context.WithCancel(context.Background())
	defer serveCancel()
	svc.setLifecycleContext(serveCtx)
	defer svc.setLifecycleContext(nil)

	compSrv := httptest.NewServer(NewServer(svc))
	defer compSrv.Close()

	clientCtx, cancel := context.WithCancel(context.Background())
	mu.Lock()
	pollClientCancel = cancel
	cmdToRun := queuedCmd
	queuedCmd = nil
	mu.Unlock()
	defer cancel()

	// Enqueue an initial outbox event so /api/v1/commands/poll executes real outbound work under lifecycleContext,
	// and apply the confirmation command under svc.lifecycleContext() (not clientCtx).
	cmdDoneCh := make(chan struct{})
	go func() {
		defer close(cmdDoneCh)
		if cmdToRun != nil {
			st, code, reason, lp := svc.applyRemoteCommand(svc.lifecycleContext(), *cmdToRun)
			svc.enqueueCommandAck(svc.lifecycleContext(), *cmdToRun, "dev_test_poll", st, code, reason, lp)
		}
	}()
	defer func() {
		<-cmdDoneCh
	}()
	req, err := http.NewRequestWithContext(clientCtx, http.MethodPost, compSrv.URL+"/api/v1/commands/poll", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, reqErr := compSrv.Client().Do(req)
	if resp != nil {
		_ = resp.Body.Close()
	}
	// The client intentionally cancelled mid-poll when delivery-sheet was hit.
	if reqErr == nil {
		t.Log("poll completed before client cancel propagated; verifying freeze and ack still succeeded")
	}

	select {
	case <-freezeDoneCh:
	case <-time.After(15 * time.Second):
		t.Fatal("timed out waiting for auto-freeze upload after HTTP /api/v1/commands/poll client disconnect")
	}
	select {
	case <-ackDoneCh:
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for command ack flush after HTTP /api/v1/commands/poll client disconnect")
	}

	mu.Lock()
	gotFreeze := freezeBody
	gotAck := ackStatus
	mu.Unlock()

	if gotTree, _ := gotFreeze["treeSha"].(string); gotTree != snap.BusinessTreeSHA {
		t.Fatalf("uploaded treeSha=%q, want %q", gotTree, snap.BusinessTreeSHA)
	}
	if b64, _ := gotFreeze["snapshotArchiveBase64"].(string); strings.TrimSpace(b64) == "" {
		t.Fatalf("expected non-empty snapshotArchiveBase64 in freeze upload, got %+v", gotFreeze)
	}
	if kfd, _ := gotFreeze["keyFileDigests"].(map[string]any); kfd["README.md"] != sha256HexBytes([]byte(deliveredBody)) {
		t.Fatalf("uploaded README.md digest=%v, want %s", kfd["README.md"], sha256HexBytes([]byte(deliveredBody)))
	}
	if gotAck != "applied" {
		t.Fatalf("expected command ack status=applied, got %q", gotAck)
	}
	cur := svc.Loops.Get(topicID)
	if cur == nil || cur.Status != "done" || cur.ReviewConfirmSource != "human_confirmed_ambiguous_review" {
		t.Fatalf("expected delivered done loop, got %+v", cur)
	}
	<-cmdDoneCh
	loopIdle(t, svc.Loops, "done")
}

func TestPollCollabCommandsServiceStopCancelsInFlightAndPreventsOrphan(t *testing.T) {
	t.Setenv("WEBUDDY_COMPANION_HOME", t.TempDir())
	t.Setenv("WEBUDDY_COMPANION_DISABLE_KEYRING", "1")

	claimEntered := make(chan struct{}, 1)
	claimUnblocked := make(chan struct{}, 1)
	testDone := make(chan struct{})
	defer close(testDone)
	collabSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Body != nil {
			_, _ = io.Copy(io.Discard, r.Body)
		}
		if r.URL.Path == "/api/v1/work-items/t_stop/entries" {
			select {
			case claimEntered <- struct{}{}:
			default:
			}
			select {
			case <-r.Context().Done():
			case <-testDone:
			}
			select {
			case claimUnblocked <- struct{}{}:
			default:
			}
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer collabSrv.Close()

	svc, err := NewService(Config{
		ServerURL:  collabSrv.URL,
		APIToken:   "tok-test",
		DeviceID:   "dev_test_shutdown",
		DeviceName: "Test-Shutdown",
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	svc.Outbox.Enqueue(OutboxEvent{
		ID:       "ev_stop_test",
		TopicID:  "t_stop",
		Endpoint: "/api/v1/work-items/t_stop/entries",
		Payload:  json.RawMessage(`{"kind":"comment","bodyMarkdown":"stop-check"}`),
	})
	serveCtx, serveCancel := context.WithCancel(context.Background())
	defer serveCancel()
	svc.setLifecycleContext(serveCtx)
	defer svc.setLifecycleContext(nil)

	compSrv := httptest.NewServer(NewServer(svc))
	defer compSrv.Close()

	clientCtx, clientCancel := context.WithCancel(context.Background())
	req, err := http.NewRequestWithContext(clientCtx, http.MethodPost, compSrv.URL+"/api/v1/commands/poll", nil)
	if err != nil {
		t.Fatal(err)
	}
	reqDone := make(chan error, 1)
	go func() {
		resp, doErr := compSrv.Client().Do(req)
		if resp != nil {
			_ = resp.Body.Close()
		}
		reqDone <- doErr
	}()

	select {
	case <-claimEntered:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for PollCollabCommands to call /commands/claim")
	}

	// 1. Cancel HTTP client request: in-flight poll MUST stay alive (not aborted by client disconnect).
	clientCancel()
	select {
	case <-reqDone:
	case <-time.After(2 * time.Second):
		t.Fatal("client request did not return after clientCancel")
	}
	select {
	case <-claimUnblocked:
		t.Fatal("client disconnect MUST NOT cancel in-flight PollCollabCommands")
	case <-time.After(150 * time.Millisecond):
	}

	// 2. Cancel service lifecycle context (service stop): in-flight poll MUST terminate promptly without orphan execution.
	serveCancel()
	select {
	case <-claimUnblocked:
	case <-time.After(2 * time.Second):
		t.Fatal("service stop did not cancel in-flight PollCollabCommands promptly (orphan risk)")
	}

	// 3. Verify pollSem was released cleanly after shutdown cancellation.
	acquired := make(chan struct{}, 1)
	go func() {
		svc.pollSem <- struct{}{}
		<-svc.pollSem
		acquired <- struct{}{}
	}()
	select {
	case <-acquired:
	case <-time.After(2 * time.Second):
		t.Fatal("pollSem remained locked after service stop cancellation")
	}
}

func TestPollCollabCommandsConcurrentRetryAndDuplicateLeaseNoDoubleDelivery(t *testing.T) {
	t.Setenv("WEBUDDY_COMPANION_HOME", t.TempDir())
	t.Setenv("WEBUDDY_COMPANION_DISABLE_KEYRING", "1")

	dir := t.TempDir()
	runGitOrFail := func(args ...string) string {
		t.Helper()
		out, err := gitOutput(context.Background(), dir, args...)
		if err != nil {
			t.Fatalf("git %v: %v", args, err)
		}
		return strings.TrimSpace(out)
	}
	runGitOrFail("init", "-b", "sim-ui-test")
	runGitOrFail("config", "user.email", "test@example.com")
	runGitOrFail("config", "user.name", "Test")
	readmePath := filepath.Join(dir, "README.md")
	if err := os.WriteFile(readmePath, []byte("# Repo\n\nBaseline.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runGitOrFail("add", "README.md")
	runGitOrFail("commit", "-m", "init")
	baseHead := runGitOrFail("rev-parse", "HEAD")

	deliveredBody := "# Repo\n\nBaseline.\n\n<!-- SYNTHETIC-MODE-A-UI-TEST -->\n"
	commonDir, err := gitCommonDir(context.Background(), dir)
	if err != nil {
		t.Fatalf("gitCommonDir: %v", err)
	}

	const topicID = "t"
	const cmdID = "cmd_poll_dedupe_1"
	const candID = "dc_poll_dedupe_v1"

	var mu sync.Mutex
	inFlightClaims := 0
	maxConcurrentClaims := 0
	var deliverCmd domain.CollabCommand
	claimCalls := 0
	verifiedEvents := 0
	freezeUploads := 0
	ackStatuses := []string{}
	var verifiedEventID string

	collabSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/entries"):
			var entry struct {
				MetaJSON string `json:"metaJson"`
			}
			_ = json.NewDecoder(r.Body).Decode(&entry)
			var ev map[string]any
			if entry.MetaJSON != "" && json.Unmarshal([]byte(entry.MetaJSON), &ev) == nil {
				mu.Lock()
				if ev["kind"] == "verified" || strings.HasSuffix(fmt.Sprint(ev["eventId"]), ":verified") {
					verifiedEvents++
					verifiedEventID, _ = ev["eventId"].(string)
				}
				if cid, _ := ev["commandId"].(string); cid != "" {
					if st, _ := ev["status"].(string); st != "" {
						ackStatuses = append(ackStatuses, st)
					}
				}
				mu.Unlock()
			}
			_, _ = w.Write([]byte(`{"ok":true,"entry":{"id":"e_1"}}`))
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/delivery-sheet"):
			mu.Lock()
			evID := verifiedEventID
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{
				"workItem": map[string]any{"id": topicID, "projectId": "sim-ui", "baseBranch": "sim-ui-test"},
				"candidates": []map[string]any{{
					"id": candID, "runId": evID, "versionLabel": "V1", "baselineCommitSha": baseHead, "baseBranch": "sim-ui-test",
				}},
			})
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/candidates"):
			mu.Lock()
			freezeUploads++
			mu.Unlock()
			_, _ = w.Write([]byte(`{"ok":true,"candidate":{"id":"cand_1"}}`))
		default:
			_, _ = w.Write([]byte(`{"ok":true}`))
		}
	}))
	defer collabSrv.Close()

	svc, err := NewService(Config{
		ServerURL:  collabSrv.URL,
		APIToken:   "tok-test",
		DeviceID:   "dev_test_dedupe",
		DeviceName: "Test-Dedupe",
		RepoPaths:  map[string]string{"sim-ui": dir},
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	svc.Loops.skipPreflight = true
	svc.Loops.run = func(_ context.Context, st CollabLoopState) (string, error) {
		if err := os.WriteFile(filepath.Join(st.WorkspacePath, "README.md"), []byte(deliveredBody), 0o600); err != nil {
			return "", err
		}
		return "done", nil
	}
	svc.Loops.verify = func(_ context.Context, _ CollabLoopState) (string, error) {
		out := "The changes consist of a README HTML comment. Neither affects application behavior."
		return out, evaluateAutoReview(out)
	}
	if _, err := svc.Loops.StartLoop(CollabLoopState{
		TopicID:              topicID,
		TopicTitle:           "Poll Dedupe Test",
		ProjectID:            "sim-ui",
		WorkspacePath:        dir,
		ExpectedGitCommonDir: commonDir,
		ExpectedBranch:       "sim-ui-test",
		Tool:                 "codex",
		Round:                1,
		ContextVersion:       2,
		DecisionRevision:     0,
		HasDecisionRevision:  true,
		HasExpectedFiles:     true,
		GoalPrompt:           "仅修改 README.md",
		BaseGoalPrompt:       "仅修改 README.md",
		MaxAttempts:          3,
		MaxDurationSec:       300,
	}); err != nil {
		t.Fatalf("StartLoop: %v", err)
	}
	paused := loopIdle(t, svc.Loops, "waiting_human")
	metaBytes, _ := json.Marshal(map[string]any{
		"replyAction":             "confirm_review_delivery",
		"questionId":              paused.QuestionID,
		"contextVersion":          2,
		"decisionRevision":        0,
		"hasDecisionRevision":     true,
		"round":                   1,
		"expectedWorkspaceDigest": paused.PausedWorkspaceDigest,
		"expectedBusinessTreeSha": paused.PausedBusinessTreeSHA,
	})
	mu.Lock()
	deliverCmd = domain.CollabCommand{
		ID:              cmdID,
		TopicID:         topicID,
		RequestID:       "req-poll-dedupe-1",
		Kind:            "reply",
		TargetDeviceID:  "dev_test_dedupe",
		TargetRound:     1,
		QuestionID:      paused.QuestionID,
		Tool:            "codex",
		PayloadMarkdown: "已核对一致快照，确认交付",
		MetaJSON:        string(metaBytes),
	}
	mu.Unlock()

	compSrv := httptest.NewServer(NewServer(svc))
	defer compSrv.Close()

	// Fire 2 concurrent duplicate confirmation deliveries + HTTP /api/v1/commands/poll calls.
	var wg sync.WaitGroup
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			st, code, reason, lp := svc.applyRemoteCommand(context.Background(), deliverCmd)
			svc.enqueueCommandAck(context.Background(), deliverCmd, "dev_test_dedupe", st, code, reason, lp)
			resp, postErr := compSrv.Client().Post(compSrv.URL+"/api/v1/commands/poll", "application/json", nil)
			if postErr == nil && resp != nil {
				_ = resp.Body.Close()
			}
		}()
	}
	wg.Wait()
	_ = claimCalls

	mu.Lock()
	gotVerified := verifiedEvents
	gotFreezes := freezeUploads
	gotAcks := append([]string(nil), ackStatuses...)
	mu.Unlock()

	if gotVerified != 1 {
		t.Fatalf("expected exactly 1 verified delivery event despite duplicate claim/retry, got %d", gotVerified)
	}
	if gotFreezes != 1 {
		t.Fatalf("expected exactly 1 freeze upload despite duplicate claim/retry, got %d", gotFreezes)
	}
	if len(gotAcks) == 0 || gotAcks[0] != "applied" {
		t.Fatalf("expected applied ack, got %v", gotAcks)
	}
	_ = maxConcurrentClaims
	_ = inFlightClaims
}
