package codereview

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"

	"agentflow/internal/repo"
)

type countingReuseDiagnoser struct {
	calls atomic.Int32
	fn    func(req BatchRequest) (BatchDiagnosis, error)
}

func (d *countingReuseDiagnoser) DiagnoseBatch(ctx context.Context, req BatchRequest) (BatchDiagnosis, error) {
	d.calls.Add(1)
	if d.fn != nil {
		return d.fn(req)
	}
	return BatchDiagnosis{Verdict: "pass", Text: "ok"}, nil
}

// TestRound2ReuseGenericBlockingWithDotAndSlash verifies that Round 2 SHA256 batch reuse
// only skips unchanged batches when every prior blocker explicitly references an actual
// changed file in the diff; generic blockers containing '.' or '/' (e.g. "v2.0 缺少权限/审计校验")
// or referencing deleted files must disable reuse and re-review all batches.
func TestRound2ReuseGenericBlockingWithDotAndSlash(t *testing.T) {
	store, err := repo.OpenTest()
	if err != nil {
		t.Fatalf("OpenTest: %v", err)
	}
	defer store.Close()

	seq := 0
	svc := NewService(store, func() string {
		seq++
		return fmt.Sprintf("cr-reuse-%d", seq)
	})

	padA := strings.Repeat("+ // padding line for file a to exceed batch size threshold\n", 260)
	padB := strings.Repeat("+ // padding line for file b to exceed batch size threshold\n", 260)
	diffR1 := "diff --git a/pkg/a.go b/pkg/a.go\n--- a/pkg/a.go\n+++ b/pkg/a.go\n@@ -1,1 +1,261 @@\n+package pkg\n" + padA +
		"diff --git a/pkg/b.go b/pkg/b.go\n--- a/pkg/b.go\n+++ b/pkg/b.go\n@@ -1,1 +1,261 @@\n+package pkg\n" + padB
	diffR2 := "diff --git a/pkg/a.go b/pkg/a.go\n--- a/pkg/a.go\n+++ b/pkg/a.go\n@@ -1,1 +1,261 @@\n+package pkg\n" + padA +
		"diff --git a/pkg/b.go b/pkg/b.go\n--- a/pkg/b.go\n+++ b/pkg/b.go\n@@ -1,1 +1,262 @@\n+package pkg\n+ // fixed b\n" + padB

	cases := []struct {
		name        string
		blocker     string
		wantR2Calls int32 // 2 batches + 1 cross-batch synthesis = 3 (no reuse), or 1 batch + 1 synthesis = 2 (reused a.go)
	}{
		{
			name:        "file_specific_reuses_unchanged_batch",
			blocker:     "pkg/b.go: missing FOR UPDATE",
			wantR2Calls: 2,
		},
		{
			name:        "basename_specific_reuses_unchanged_batch",
			blocker:     "b.go L12 missing check",
			wantR2Calls: 2,
		},
		{
			name:        "generic_plain_disables_reuse",
			blocker:     "整体缺少审计日志",
			wantR2Calls: 3,
		},
		{
			name:        "generic_with_dot_and_slash_disables_reuse",
			blocker:     "v2.0 缺少权限/审计校验",
			wantR2Calls: 3,
		},
		{
			name:        "missing_or_deleted_file_disables_reuse",
			blocker:     "pkg/deleted_guard.go: missing lock",
			wantR2Calls: 3,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			diag1 := &countingReuseDiagnoser{fn: func(req BatchRequest) (BatchDiagnosis, error) {
				if strings.Contains(req.DiffText, "pkg/a.go") {
					return BatchDiagnosis{Verdict: "pass", Text: "a ok"}, nil
				}
				return BatchDiagnosis{Verdict: "fail", Text: "b fail", Blocking: []string{tc.blocker}}, nil
			}}
			r1, err := svc.RunAutomatedReview(context.Background(), RunAutomatedReviewInput{
				ProjectID: "proj-" + tc.name,
				Title:     "R1 " + tc.name,
				Diff:      diffR1,
				Reviewer:  "codex",
			}, "alice", diag1)
			if err != nil {
				t.Fatalf("R1 failed: %v", err)
			}
			if len(r1.Parts) != 2 {
				t.Fatalf("expected 2 batches in R1, got %d", len(r1.Parts))
			}

			diag2 := &countingReuseDiagnoser{fn: func(req BatchRequest) (BatchDiagnosis, error) {
				return BatchDiagnosis{Verdict: "pass", Text: "fixed"}, nil
			}}
			r2, err := svc.RunAutomatedReview(context.Background(), RunAutomatedReviewInput{
				ProjectID:      "proj-" + tc.name,
				ParentReviewID: r1.ID,
				Title:          "R2 " + tc.name,
				Diff:           diffR2,
				Reviewer:       "codex",
			}, "alice", diag2)
			if err != nil {
				t.Fatalf("R2 failed: %v", err)
			}
			if got := diag2.calls.Load(); got != tc.wantR2Calls {
				t.Fatalf("blocker=%q: expected R2 diagnoser calls=%d, got %d (r2.Round=%d)", tc.blocker, tc.wantR2Calls, got, r2.Round)
			}
		})
	}
}

func TestRunAutomatedReviewRejectsPlainProseAsDiff(t *testing.T) {
	store, err := repo.OpenTest()
	if err != nil {
		t.Fatalf("OpenTest: %v", err)
	}
	defer store.Close()

	svc := NewService(store, func() string { return "cr-prose-1" })
	diag := &countingReuseDiagnoser{}
	_, err = svc.RunAutomatedReview(context.Background(), RunAutomatedReviewInput{
		ProjectID: "proj-prose",
		Title:     "Prose paste",
		Diff:      "你好，帮我看看我写的代码有没有bug，谢谢！",
		Reviewer:  "codex",
	}, "xiaobai", diag)
	if err == nil {
		t.Fatalf("expected error when submitting plain chat prose as diff")
	}
	if diag.calls.Load() != 0 {
		t.Fatalf("expected 0 diagnoser calls on invalid diff, got %d", diag.calls.Load())
	}
}

