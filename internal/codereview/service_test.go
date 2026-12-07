package codereview_test

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"agentflow/internal/apperr"
	"agentflow/internal/codereview"
	"agentflow/internal/domain"
	"agentflow/internal/repo"
)

func TestSplitDiffPartsPreservesEveryCharacter(t *testing.T) {
	fileA := "diff --git a/a.go b/a.go\n--- a/a.go\n+++ b/a.go\n@@ -1 +1 @@\n+" + strings.Repeat("x", 30) + "\n"
	fileB := "diff --git a/b.go b/b.go\n--- a/b.go\n+++ b/b.go\n@@ -1 +1 @@\n+" + strings.Repeat("中", 25) + "\n"
	full := fileA + fileB

	parts := codereview.SplitDiffParts(full, 20)
	if len(parts) < 4 {
		t.Fatalf("expected >=4 parts, got %d", len(parts))
	}
	var rebuilt strings.Builder
	for _, p := range parts {
		rebuilt.WriteString(p.Text)
	}
	if rebuilt.String() != full {
		t.Fatalf("rebuilt diff mismatch: got len=%d want len=%d", rebuilt.Len(), len(full))
	}
	if !strings.HasPrefix(parts[0].Header, "diff --git a/a.go") {
		t.Fatalf("unexpected first header: %q", parts[0].Header)
	}
}

func errKind(err error) apperr.Kind {
	if ae, ok := apperr.As(err); ok {
		return ae.Kind
	}
	return 0
}

func TestCodeReviewAndFeedbackInvariants(t *testing.T) {
	store, err := repo.OpenTest()
	if err != nil {
		t.Fatalf("OpenTest: %v", err)
	}
	defer store.Close()
	seq := 0
	svc := codereview.NewService(store, func() string {
		seq++
		return "id-" + string(rune('0'+seq))
	})

	diff := "diff --git a/auth.go b/auth.go\n--- a/auth.go\n+++ b/auth.go\n@@ -1,2 +1,3 @@\n+func checkAuth() {}\n"
	rec, err := svc.CreateReview(context.Background(), codereview.CreateReviewInput{
		ProjectID: "proj-1",
		Title:     "权限边界审查",
		Diff:      diff,
		Writer:    "codex",
		Reviewer:  "claude-code",
		Blocking:  []string{"auth.go:1 缺少租户校验"},
		Advisory:  []string{"建议补充单元测试"},
	}, "alice")
	if err != nil {
		t.Fatalf("CreateReview: %v", err)
	}
	if rec.Verdict != "fail" || !rec.DifferentExecutor || !rec.Complete {
		t.Fatalf("unexpected review state: %+v", rec)
	}
	if rec.Binding == "" {
		t.Fatalf("expected non-empty binding")
	}

	// Non-human executor must be rejected with Forbidden.
	mins := 15
	_, err = svc.SaveFeedback(rec.ID, "codex", false, codereview.FeedbackInput{
		RequestID: "req-1",
		Binding:   rec.Binding,
		Minutes:   &mins,
		Findings: []domain.CodeReviewFindingJudgment{
			{ID: "blocking:0", Verdict: "valid", Reason: "确实漏了租户隔离"},
			{ID: "advisory:0", Verdict: "false_positive", Reason: "已有集成测试覆盖"},
		},
		Missed: []string{"auth.go:2 未记录审计日志"},
		Note:   "人工核对了 auth.go 全部路径",
	})
	if errKind(err) != apperr.Forbidden {
		t.Fatalf("expected Forbidden for non-human, got %v", err)
	}

	// Valid human feedback succeeds.
	fbInput := codereview.FeedbackInput{
		RequestID: "req-1",
		Binding:   rec.Binding,
		Minutes:   &mins,
		Findings: []domain.CodeReviewFindingJudgment{
			{ID: "blocking:0", Verdict: "valid", Reason: "确实漏了租户隔离"},
			{ID: "advisory:0", Verdict: "false_positive", Reason: "已有集成测试覆盖"},
		},
		Missed: []string{"auth.go:2 未记录审计日志"},
		Note:   "人工核对了 auth.go 全部路径",
	}
	fb1, err := svc.SaveFeedback(rec.ID, "alice", true, fbInput)
	if err != nil {
		t.Fatalf("SaveFeedback: %v", err)
	}
	// Idempotent replay with same requestId and payload returns same record.
	fb2, err := svc.SaveFeedback(rec.ID, "alice", true, fbInput)
	if err != nil || fb2.ID != fb1.ID {
		t.Fatalf("expected idempotent replay, got fb2=%+v err=%v", fb2, err)
	}
	// Same requestId with different payload must return Conflict.
	fbModified := fbInput
	fbModified.Note = "篡改内容"
	if _, err := svc.SaveFeedback(rec.ID, "alice", true, fbModified); errKind(err) != apperr.Conflict {
		t.Fatalf("expected Conflict on changed payload, got %v", err)
	}
	// Wrong binding must return Conflict.
	fbStale := fbInput
	fbStale.RequestID = "req-2"
	fbStale.Binding = "stale-binding"
	if _, err := svc.SaveFeedback(rec.ID, "alice", true, fbStale); errKind(err) != apperr.Conflict {
		t.Fatalf("expected Conflict on stale binding, got %v", err)
	}

	// Summary valid_rate should be 50.0% (1 valid, 1 false_positive).
	sum := svc.FeedbackSummary("proj-1")
	if sum.Valid != 1 || sum.FalsePositive != 1 || sum.Missed != 1 || sum.ValidRate == nil || *sum.ValidRate != 50.0 {
		t.Fatalf("unexpected summary: %+v", sum)
	}
}

func TestBinaryDiffMarksIncompleteUnknown(t *testing.T) {
	store, err := repo.OpenTest()
	if err != nil {
		t.Fatalf("OpenTest: %v", err)
	}
	defer store.Close()
	svc := codereview.NewService(store, func() string { return "bin-1" })
	rec, err := svc.CreateReview(context.Background(), codereview.CreateReviewInput{
		ProjectID: "proj-1",
		Diff:      "diff --git a/logo.png b/logo.png\nBinary files a/logo.png and b/logo.png differ\n",
	}, "alice")
	if err != nil {
		t.Fatalf("CreateReview: %v", err)
	}
	if !rec.BinaryDetected || rec.Complete || rec.Verdict != "unknown" {
		t.Fatalf("expected binary incomplete unknown, got %+v", rec)
	}
}

type fakeDiagnoser struct {
	mu    sync.Mutex
	calls int
}

func (f *fakeDiagnoser) DiagnoseBatch(_ context.Context, req codereview.BatchRequest) (codereview.BatchDiagnosis, error) {
	f.mu.Lock()
	f.calls++
	f.mu.Unlock()
	if req.Index == 1 {
		return codereview.ParseBatchDiagnosis("```json\n{\"verdict\":\"fail\",\"blocking\":[\"a.go:10 缺少权限校验\"],\"advisory\":[\"可补充注释\"],\"ac\":[{\"id\":\"AC-1\",\"result\":\"fail\",\"evidence\":\"未鉴权\"}],\"scope\":{\"new\":[\"AC-1\"]},\"evidence\":\"已核查 a.go\",\"cause\":\"缺少鉴权\"}\n```")
	}
	return codereview.ParseBatchDiagnosis(`{"verdict":"pass","advisory":["b.go 风格良好"],"ac":[{"id":"AC-2","result":"pass","evidence":"测试覆盖"}]}`)
}

func TestRunAutomatedReviewBatchedAggregation(t *testing.T) {
	store, err := repo.OpenTest()
	if err != nil {
		t.Fatalf("OpenTest: %v", err)
	}
	defer store.Close()
	svc := codereview.NewService(store, func() string { return "auto-1" })
	pad := strings.Repeat("// pad-line\n", 1600)
	diff := "diff --git a/a.go b/a.go\n--- a/a.go\n+++ b/a.go\n@@ -1 +1 @@\n+func a() {}\n+" + pad +
		"diff --git a/b.go b/b.go\n--- a/b.go\n+++ b/b.go\n@@ -1 +1 @@\n+func b() {}\n+" + pad

	diag := &fakeDiagnoser{}
	rec, err := svc.RunAutomatedReview(context.Background(), codereview.RunAutomatedReviewInput{
		ProjectID: "proj-1",
		Diff:      diff,
		Writer:    "codex",
		Reviewer:  "claude",
	}, "alice", diag)
	if err != nil {
		t.Fatalf("RunAutomatedReview: %v", err)
	}
	if diag.calls != 3 || rec.TotalParts != 2 || !rec.Complete || !rec.DifferentExecutor {
		t.Fatalf("unexpected automated review: calls=%d rec=%+v", diag.calls, rec)
	}
	if rec.Verdict != "fail" || len(rec.Blocking) != 1 || len(rec.Advisory) != 2 || len(rec.AC) != 2 {
		t.Fatalf("unexpected aggregated findings: %+v", rec)
	}
}

func TestManualEntryDisallowsPassAndPromptBlocksHardcodedSecrets(t *testing.T) {
	prompt := codereview.BuildBatchPrompt(1, 2, "diff --git a/pay.go b/pay.go", "+const key = \"sk_live_123\"")
	if !strings.Contains(prompt, "硬编码密钥/凭证（必须定级为阻断 blocking）") {
		t.Fatalf("expected batch prompt to require blocking severity for hardcoded secrets: %s", prompt)
	}

	store, err := repo.OpenTest()
	if err != nil {
		t.Fatalf("OpenTest: %v", err)
	}
	defer store.Close()
	svc := codereview.NewService(store, func() string { return "manual-1" })

	diff := "diff --git a/app.go b/app.go\n--- a/app.go\n+++ b/app.go\n@@ -1 +1 @@\n+func ok() {}\n"
	rec, err := svc.CreateReview(context.Background(), codereview.CreateReviewInput{
		ProjectID:   "proj-1",
		Diff:        diff,
		Writer:      "codex",
		Reviewer:    "claude",
		Verdict:     "pass",
		PartVerdict: []string{"pass"},
		ManualEntry: true,
	}, "alice")
	if err != nil {
		t.Fatalf("CreateReview manual: %v", err)
	}
	if rec.Source != "manual" || rec.DifferentExecutor || rec.Verdict == "pass" || rec.Complete {
		t.Fatalf("manual entry must not forge pass/complete/differentExecutor: %+v", rec)
	}
	if rec.Verdict != "unknown" || len(rec.Parts) != 1 || rec.Parts[0].Verdict != "unknown" {
		t.Fatalf("expected manual pass attempt downgraded to unknown, got %+v", rec)
	}
}

func TestVerifyFreshnessAndExportBinaryDiffIgnoreTMH(t *testing.T) {
	dir := t.TempDir()
	runGit := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=Tester",
			"GIT_AUTHOR_EMAIL=test@example.com",
			"GIT_COMMITTER_NAME=Tester",
			"GIT_COMMITTER_EMAIL=test@example.com",
		)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}

	runGit("init", "-b", "main")
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main\nfunc main() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit("add", "-A")
	runGit("commit", "-m", "init")
	baseHead := runGit("rev-parse", "HEAD")

	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main\nfunc main() { println(1) }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit("add", "-A")
	runGit("commit", "-m", "feat: print")

	store, err := repo.OpenTest()
	if err != nil {
		t.Fatalf("OpenTest: %v", err)
	}
	defer store.Close()
	svc := codereview.NewService(store, func() string { return "rev-fresh" })
	rec, err := svc.CreateReview(context.Background(), codereview.CreateReviewInput{
		ProjectID: "proj-1",
		RepoPath:  dir,
		BaseRef:   baseHead,
		HeadRef:   "HEAD",
	}, "alice")
	if err != nil {
		t.Fatalf("CreateReview: %v", err)
	}
	if stale, reason := svc.VerifyFreshness(context.Background(), rec); stale {
		t.Fatalf("expected clean repo to be fresh, got stale=%v reason=%s", stale, reason)
	}

	// Untracked .tmh/ files must NOT invalidate freshness.
	if err := os.MkdirAll(filepath.Join(dir, ".tmh"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".tmh", "kb.db"), []byte("sqlite"), 0o644); err != nil {
		t.Fatal(err)
	}
	if stale, reason := svc.VerifyFreshness(context.Background(), rec); stale {
		t.Fatalf("untracked .tmh/ should not make review stale, got %s", reason)
	}

	patch, err := svc.ExportBinaryDiff(context.Background(), rec)
	if err != nil || !strings.Contains(patch, "println(1)") || strings.Contains(patch, ".tmh") {
		t.Fatalf("unexpected ExportBinaryDiff err=%v patch=%q", err, patch)
	}

	// Dirty tracked/source worktree marks review stale.
	if err := os.WriteFile(filepath.Join(dir, "extra.go"), []byte("package main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if stale, _ := svc.VerifyFreshness(context.Background(), rec); !stale {
		t.Fatal("expected dirty working tree to make review stale")
	}
	_ = os.Remove(filepath.Join(dir, "extra.go"))

	// New commit (HEAD advance) marks review stale.
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main\n// debug=letmein\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit("add", "-A")
	runGit("commit", "-m", "tamper")
	if stale, reason := svc.VerifyFreshness(context.Background(), rec); !stale || !strings.Contains(reason, "HEAD") {
		t.Fatalf("expected new commit to make review stale, got stale=%v reason=%q", stale, reason)
	}
}

func TestDetectHardcodedSecretsAndStaleSummary(t *testing.T) {
	diff := "diff --git a/pay/client.go b/pay/client.go\n--- a/pay/client.go\n+++ b/pay/client.go\n@@ -1 +1,2 @@\n+const stripeKey = \"sk_live_51HxYzAbCdEfGhIjK\"\n+const safe = \"ok\"\n"
	hits := codereview.DetectHardcodedSecretsInDiff(diff)
	if len(hits) != 1 || !strings.Contains(hits[0], "pay/client.go") {
		t.Fatalf("expected hardcoded secret detection on pay/client.go, got %+v", hits)
	}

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
	_ = os.WriteFile(filepath.Join(dir, "a.go"), []byte("package a\n"), 0o644)
	runGit("add", "-A")
	runGit("commit", "-m", "init")
	_ = os.WriteFile(filepath.Join(dir, "a.go"), []byte("package a\nfunc F(){}\n"), 0o644)
	runGit("add", "-A")
	runGit("commit", "-m", "v2")

	store, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	svc := codereview.NewService(store, func() string { return "rev-sum-1" })
	rec, err := svc.CreateReview(context.Background(), codereview.CreateReviewInput{
		ProjectID: "proj-sum",
		RepoPath:  dir,
		BaseRef:   "HEAD~1",
		HeadRef:   "HEAD",
	}, "alice")
	if err != nil {
		t.Fatal(err)
	}
	mins := 5
	if _, err := svc.SaveFeedback(rec.ID, "bob", true, codereview.FeedbackInput{
		RequestID: "req-sum-1",
		Binding:   rec.Binding,
		Minutes:   &mins,
		Findings:  []domain.CodeReviewFindingJudgment{},
		Missed:    []string{},
		Note:      "verified clean",
	}); err != nil {
		t.Fatal(err)
	}
	if sum := svc.FeedbackSummary("proj-sum"); sum.Reviews != 1 {
		t.Fatalf("expected 1 review in fresh summary, got %+v", sum)
	}

	// Advance HEAD -> review becomes stale and must drop out of FeedbackSummary.
	_ = os.WriteFile(filepath.Join(dir, "a.go"), []byte("package a\nfunc F(){/*tampered*/}\n"), 0o644)
	runGit("add", "-A")
	runGit("commit", "-m", "v3")
	if sum := svc.FeedbackSummary("proj-sum"); sum.Reviews != 0 || sum.Observations != 0 {
		t.Fatalf("expected stale review feedback excluded from summary, got %+v", sum)
	}
}

func TestR15bManualDiffForcedAndSecretFallbackAndFeedbackSummaryExcludesAuthor(t *testing.T) {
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
	_ = os.WriteFile(filepath.Join(dir, "a.go"), []byte("package a\n"), 0o644)
	runGit("add", "-A")
	runGit("commit", "-m", "init")
	_ = os.WriteFile(filepath.Join(dir, "a.go"), []byte("package a\nfunc G(){}\n"), 0o644)
	runGit("add", "-A")
	runGit("commit", "-m", "v2")

	store, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	seq := 0
	svc := codereview.NewService(store, func() string {
		seq++
		return fmt.Sprintf("r15b-%d", seq)
	})

	// R15b + P1-3: Supplying raw diff alongside repoPath+baseRef (no headRef) must force manual-diff, clear headCommit, and run secret detection.
	recManual, err := svc.CreateReview(context.Background(), codereview.CreateReviewInput{
		ProjectID:   "proj-r15b",
		RepoPath:    dir,
		BaseRef:     "HEAD",
		Diff:        "diff --git a/secret.go b/secret.go\n--- a/secret.go\n+++ b/secret.go\n@@ -1 +1 @@\n+const awsKey = \"AKIAABCDEFGHIJKLMNOP\"\n",
		ManualEntry: true,
	}, "alice")
	if err != nil {
		t.Fatalf("CreateReview R15b: %v", err)
	}
	if recManual.BaseCommit != "manual-diff" || recManual.HeadCommit != "" {
		t.Fatalf("expected manual-diff and empty headCommit, got base=%q head=%q", recManual.BaseCommit, recManual.HeadCommit)
	}
	if recManual.Verdict != "fail" || len(recManual.Blocking) == 0 {
		t.Fatalf("expected hardcoded secret fallback to mark review fail with blocking item, got %+v", recManual)
	}
	if okBranch, _ := svc.VerifyBranchHead(context.Background(), recManual, "main"); okBranch {
		t.Fatal("VerifyBranchHead must reject manual-diff / empty headCommit")
	}

	// Commit-bound review: author self-feedback is excluded when excludeAuthor=true.
	recCommit, err := svc.CreateReview(context.Background(), codereview.CreateReviewInput{
		ProjectID: "proj-r15b",
		RepoPath:  dir,
		BaseRef:   "HEAD~1",
		HeadRef:   "HEAD",
	}, "alice")
	if err != nil {
		t.Fatalf("CreateReview commit-bound: %v", err)
	}
	mins := 3
	if _, err := svc.SaveFeedback(recCommit.ID, "alice", true, codereview.FeedbackInput{
		RequestID: "req-self",
		Binding:   recCommit.Binding,
		Minutes:   &mins,
		Findings:  []domain.CodeReviewFindingJudgment{},
		Missed:    []string{},
		Note:      "author self note",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SaveFeedback(recCommit.ID, "bob", true, codereview.FeedbackInput{
		RequestID: "req-peer",
		Binding:   recCommit.Binding,
		Minutes:   &mins,
		Findings:  []domain.CodeReviewFindingJudgment{},
		Missed:    []string{},
		Note:      "peer reviewed",
	}); err != nil {
		t.Fatal(err)
	}
	if sumAll := svc.FeedbackSummary("proj-r15b"); sumAll.Observations != 2 {
		t.Fatalf("expected FeedbackSummary to count both records, got %+v", sumAll)
	}
	if sumPeer := svc.FeedbackSummaryWithOptions("proj-r15b", true); sumPeer.Observations != 1 || len(sumPeer.Records) != 1 || sumPeer.Records[0].Actor != "bob" {
		t.Fatalf("expected FeedbackSummaryWithOptions(excludeAuthor=true) to exclude alice, got %+v", sumPeer)
	}
}

type noopPassDiagnoser struct{}

func (noopPassDiagnoser) DiagnoseBatch(_ context.Context, _ codereview.BatchRequest) (codereview.BatchDiagnosis, error) {
	return codereview.BatchDiagnosis{Verdict: "pass", Evidence: "ok"}, nil
}

func TestWorktreeDirtyIgnoresTMHAndDefaultBranchMergeBase(t *testing.T) {
	dir := t.TempDir()
	runGit := func(args ...string) string {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v %s", args, err, string(out))
		}
		return strings.TrimSpace(string(out))
	}
	runGit("init", "-b", "develop")
	runGit("config", "user.email", "test@webuddy.local")
	runGit("config", "user.name", "Test")
	_ = os.WriteFile(filepath.Join(dir, "app.go"), []byte("package app\n"), 0o644)
	runGit("add", ".")
	runGit("commit", "-m", "init develop")
	devBase := runGit("rev-parse", "HEAD")

	// Branch off develop with 2 commits -> empty baseRef with DefaultBranch="develop" must use merge-base (devBase), not HEAD~1!
	runGit("checkout", "-b", "feat/two-commits")
	_ = os.WriteFile(filepath.Join(dir, "f1.go"), []byte("package app\nvar A = 1\n"), 0o644)
	runGit("add", ".")
	runGit("commit", "-m", "commit 1")
	_ = os.WriteFile(filepath.Join(dir, "f2.go"), []byte("package app\nvar B = 2\n"), 0o644)
	runGit("add", ".")
	runGit("commit", "-m", "commit 2")

	// Write untracked files inside .tmh/knowledge/ (simulating TMH scan update) -> MUST NOT block review or mark stale!
	_ = os.MkdirAll(filepath.Join(dir, ".tmh", "knowledge", "domains"), 0o755)
	_ = os.WriteFile(filepath.Join(dir, ".tmh", "knowledge", "domains", "orders.md"), []byte("# orders\n"), 0o644)

	store, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	svc := codereview.NewService(store, func() string { return "rev-mb-1" })
	rec, err := svc.RunAutomatedReview(context.Background(), codereview.RunAutomatedReviewInput{
		ProjectID:     "proj-mb",
		RepoPath:      dir,
		DefaultBranch: "develop",
		BaseRef:       "",
		HeadRef:       "HEAD",
		Reviewer:      "codex",
	}, "alice", noopPassDiagnoser{})
	if err != nil {
		t.Fatalf("expected .tmh/ update not to block review, got err: %v", err)
	}
	if rec.BaseCommit != devBase {
		t.Fatalf("expected merge-base against develop (%s), got %s", devBase, rec.BaseCommit)
	}
	if stale, reason := svc.VerifyFreshness(context.Background(), rec); stale {
		t.Fatalf("expected .tmh/ update not to mark review stale, got: %s", reason)
	}

	// Now create an untracked source file -> BOTH pre-review and VerifyFreshness must catch it consistently and name the file!
	_ = os.WriteFile(filepath.Join(dir, "untracked_draft.go"), []byte("package app\n"), 0o644)
	if _, err := svc.RunAutomatedReview(context.Background(), codereview.RunAutomatedReviewInput{
		ProjectID:     "proj-mb",
		RepoPath:      dir,
		DefaultBranch: "develop",
		Reviewer:      "codex",
	}, "alice", noopPassDiagnoser{}); err == nil || !strings.Contains(err.Error(), "untracked_draft.go") {
		t.Fatalf("expected pre-review dirty check to catch untracked_draft.go, got: %v", err)
	}
	if stale, reason := svc.VerifyFreshness(context.Background(), rec); !stale || !strings.Contains(reason, "untracked_draft.go") {
		t.Fatalf("expected VerifyFreshness to also catch untracked_draft.go, got stale=%v reason=%s", stale, reason)
	}
}

type cleanUnknownDiagnoser struct{ fail bool }

func (d cleanUnknownDiagnoser) DiagnoseBatch(_ context.Context, req codereview.BatchRequest) (codereview.BatchDiagnosis, error) {
	if d.fail && req.Index == 2 {
		return codereview.BatchDiagnosis{}, fmt.Errorf("executor unavailable")
	}
	return codereview.BatchDiagnosis{Verdict: "unknown", Evidence: "Inspected batch: no blocking defects"}, nil
}
func TestCodeReviewFourCleanBatches(t *testing.T) {
	for _, mode := range []string{"clean", "error", "binary"} {
		t.Run(mode, func(t *testing.T) {
			store, err := repo.OpenTest()
			if err != nil {
				t.Fatal(err)
			}
			defer store.Close()
			svc := codereview.NewService(store, func() string { return "four-" + mode })
			diff := ""
			for i := 0; i < 4; i++ {
				diff += fmt.Sprintf("diff --git a/file%d.go b/file%d.go\n--- a/file%d.go\n+++ b/file%d.go\n@@ -1 +1 @@\n+", i, i, i, i) + strings.Repeat("// inspected padding\n", 900)
			}
			if mode == "binary" {
				diff += "diff --git a/image.png b/image.png\nBinary files a/image.png and b/image.png differ\n"
			}
			rec, err := svc.RunAutomatedReview(context.Background(), codereview.RunAutomatedReviewInput{ProjectID: "p", Diff: diff, Writer: "codex", Reviewer: "claude"}, "alice", cleanUnknownDiagnoser{mode == "error"})
			if err != nil {
				t.Fatal(err)
			}
			if rec.TotalParts != 4 {
				t.Fatalf("want 4 batches got %d", rec.TotalParts)
			}
			want := "pass"
			if mode != "clean" {
				want = "unknown"
			}
			if rec.Verdict != want {
				t.Fatalf("want %s got %s uncovered=%v", want, rec.Verdict, rec.Uncovered)
			}
		})
	}
}
