package codereview_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"agentflow/internal/codereview"
	"agentflow/internal/domain"
	"agentflow/internal/repo"
)

func TestClassifyRiskTierAndBlindSpots(t *testing.T) {
	uiDiff := "diff --git a/web/app/label.js b/web/app/label.js\n+++ b/web/app/label.js\n@@ -1 +1 @@\n-const title = 'Old'\n+const title = 'New'\n"
	if tier := codereview.ClassifyRiskTier(domain.CodeReviewRecord{}, uiDiff); tier != "FAST_TRACK" {
		t.Fatalf("expected FAST_TRACK for UI label change, got %s", tier)
	}

	ddlDiff := "diff --git a/migrations/001.sql b/migrations/001.sql\n+++ b/migrations/001.sql\n@@ -1 +1 @@\n+ALTER TABLE orders ADD COLUMN fee INT;\n"
	if tier := codereview.ClassifyRiskTier(domain.CodeReviewRecord{}, ddlDiff); tier != "RED_LINE" {
		t.Fatalf("expected RED_LINE for DDL migration, got %s", tier)
	}

	testRelaxDiff := "diff --git a/order_test.go b/order_test.go\n--- a/order_test.go\n+++ b/order_test.go\n@@ -10,3 +10,2 @@\n-\tassert.Equal(t, 100, got)\n+\t_ = got\n"
	if tier := codereview.ClassifyRiskTier(domain.CodeReviewRecord{}, testRelaxDiff); tier != "RED_LINE" {
		t.Fatalf("expected RED_LINE for deleting test assertion, got %s", tier)
	}

	blindDiff := strings.Join([]string{
		"diff --git a/dao/order.go b/dao/order.go",
		"--- a/dao/order.go",
		"+++ b/dao/order.go",
		"@@ -10,0 +11,4 @@",
		"+db.Raw(\"SELECT * FROM orders WHERE id=\" + id)",
		"+v := reflect.ValueOf(req)",
		"+http.NewRequest(\"POST\", \"https://billing/api\", nil)",
		"+// CALL sp_settle_month()",
	}, "\n")
	spots := codereview.DetectBlindSpots(domain.CodeReviewRecord{}, blindDiff)
	if len(spots) < 3 {
		t.Fatalf("expected >=3 blind spots (dynamic_sql, reflection, cross_repo_rpc), got %+v", spots)
	}
	if unacked := codereview.CountUnacknowledgedBlindSpots(spots); unacked != len(spots) {
		t.Fatalf("expected all %d blind spots unacknowledged, got %d", len(spots), unacked)
	}

	// Verify acknowledgement state survives re-detection
	spots[0].Status = "acknowledged"
	spots[0].AckedBy = "zhangsan"
	spots[0].AckNote = "已人工核查"
	reDetected := codereview.DetectBlindSpots(domain.CodeReviewRecord{BlindSpots: spots}, blindDiff)
	if reDetected[0].Status != "acknowledged" || codereview.CountUnacknowledgedBlindSpots(reDetected) != len(spots)-1 {
		t.Fatalf("expected acknowledgement preserved across re-detection, got %+v", reDetected)
	}
}

func TestVerifyFreshnessASTCommentExemption(t *testing.T) {
	dir := t.TempDir()
	runGit := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=Tester",
			"GIT_AUTHOR_EMAIL=test@example.com",
			"GIT_COMMITTER_NAME=Tester",
			"GIT_COMMITTER_EMAIL=test@example.com",
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	runGit("init", "-b", "main")
	_ = os.WriteFile(filepath.Join(dir, "calc.go"), []byte("package calc\nfunc Add(a, b int) int { return a + b }\n"), 0o644)
	runGit("add", "-A")
	runGit("commit", "-m", "init")
	_ = os.WriteFile(filepath.Join(dir, "calc.go"), []byte("package calc\nfunc Add(a, b int) int {\n\treturn a + b\n}\n"), 0o644)
	runGit("add", "-A")
	runGit("commit", "-m", "feat: add")

	store, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	svc := codereview.NewService(store, func() string { return "rev-ast-1" })
	rec, err := svc.CreateReview(context.Background(), codereview.CreateReviewInput{
		ProjectID: "proj-ast",
		RepoPath:  dir,
		BaseRef:   "HEAD~1",
		HeadRef:   "HEAD",
	}, "alice")
	if err != nil {
		t.Fatal(err)
	}

	// Follow-up commit with ONLY comment & formatting edits -> exempt409=true, stale=false!
	_ = os.WriteFile(filepath.Join(dir, "calc.go"), []byte("package calc\n\n// Add sums two integers.\nfunc Add(a, b int) int {\n\t/* pure formatting + comment */\n\treturn a + b\n}\n"), 0o644)
	runGit("add", "-A")
	runGit("commit", "-m", "docs: add comment and format")

	stale, exempt409, exemptReason, reason := svc.VerifyFreshnessWithExemption(context.Background(), rec)
	if stale || !exempt409 || exemptReason != "COMMENT_OR_FORMAT_ONLY" {
		t.Fatalf("expected comment/format-only commit to exempt 409, got stale=%v exempt409=%v exReason=%q reason=%q", stale, exempt409, exemptReason, reason)
	}

	// Substantive code change -> MUST become stale=true and exempt409=false!
	_ = os.WriteFile(filepath.Join(dir, "calc.go"), []byte("package calc\n\n// Add sums two integers.\nfunc Add(a, b int) int {\n\treturn a + b + 1\n}\n"), 0o644)
	runGit("add", "-A")
	runGit("commit", "-m", "fix: change logic")

	stale, exempt409, _, reason = svc.VerifyFreshnessWithExemption(context.Background(), rec)
	if !stale || exempt409 || reason == "" {
		t.Fatalf("expected substantive code change to invalidate 409 exemption, got stale=%v exempt409=%v reason=%q", stale, exempt409, reason)
	}
}

func TestSaveFeedbackRelaxesAdvisoryReasonOnly(t *testing.T) {
	store, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	svc := codereview.NewService(store, func() string { return "rev-adv-1" })
	rec, err := svc.CreateReview(context.Background(), codereview.CreateReviewInput{
		ProjectID: "proj-adv",
		Diff:      "diff --git a/a.go b/a.go\n+++ b/a.go\n@@ -1 +1 @@\n+func ok(){}\n",
		Blocking:  []string{"a.go:1 缺少校验"},
		Advisory:  []string{"建议补充注释", "建议抽取常量"},
	}, "alice")
	if err != nil {
		t.Fatal(err)
	}

	mins := 3
	// Blocking without reason must STILL fail
	_, err = svc.SaveFeedback(rec.ID, "bob", true, codereview.FeedbackInput{
		RequestID: "req-block-no-reason",
		Binding:   rec.Binding,
		Decision:  "approve",
		Minutes:   &mins,
		Findings: []domain.CodeReviewFindingJudgment{
			{ID: "blocking:0", Verdict: "false_positive", Reason: ""},
			{ID: "advisory:0", Verdict: "false_positive", Reason: ""},
		},
		Note: "尝试无理由跳过阻断",
	})
	if err == nil || !strings.Contains(err.Error(), "blocking:0") {
		t.Fatalf("expected blocking finding without reason to be rejected, got %v", err)
	}

	// Blocking WITH reason + advisory WITHOUT reason (and omitted advisory:1) MUST succeed!
	fb, err := svc.SaveFeedback(rec.ID, "bob", true, codereview.FeedbackInput{
		RequestID: "req-adv-relaxed",
		Binding:   rec.Binding,
		Decision:  "approve",
		Minutes:   &mins,
		Findings: []domain.CodeReviewFindingJudgment{
			{ID: "blocking:0", Verdict: "false_positive", Reason: "已有前置中间件拦截"},
			{ID: "advisory:0", Verdict: "false_positive", Reason: ""},
		},
		Note: "阻断项已核实，建议项免填直接签收",
	})
	if err != nil {
		t.Fatalf("expected advisory without reason and omitted advisory to succeed, got %v", err)
	}
	if len(fb.Findings) != 3 {
		t.Fatalf("expected auto-filled advisory:1 so total 3 findings, got %+v", fb.Findings)
	}
}

func TestBuildBusinessEndorsementSpotCheckDistinction(t *testing.T) {
	spots := []domain.BlindSpotItem{
		{Status: "acknowledged", AckAction: "manual_verified", Verifier: "Lin"},
		{Status: "acknowledged", AckAction: "manual_verified", AckedBy: "Chen"},
	}
	build := func() string { return codereview.BuildBusinessEndorsement(domain.CodeReviewRecord{}, spots) }
	if got := build(); !strings.Contains(got, "核查全部 2 处") || !strings.Contains(got, "确认风险可控") {
		t.Fatalf("full verification: %s", got)
	}
	spots[1].AckAction = "spot_check"
	got := build()
	for _, want := range []string{"人工核查 1 处", "抽查 1 处", "未覆盖范围", "1 处未完整核查", "Chen", "业务方独立确认"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in %q", want, got)
		}
	}
	if strings.Contains(got, "核查全部") || strings.Contains(got, "确认风险可控") {
		t.Errorf("sampling overstated: %s", got)
	}
}
