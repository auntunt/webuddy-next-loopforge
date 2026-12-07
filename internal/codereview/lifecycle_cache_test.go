package codereview

import (
	"agentflow/internal/domain"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestCodeReviewFreshnessCache(t *testing.T) {
	dir := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		c := exec.Command("git", args...)
		c.Dir = dir
		c.Env = append(os.Environ(), "GIT_AUTHOR_NAME=Test", "GIT_AUTHOR_EMAIL=test@example.com", "GIT_COMMITTER_NAME=Test", "GIT_COMMITTER_EMAIL=test@example.com")
		b, e := c.CombinedOutput()
		if e != nil {
			t.Fatalf("git: %v %s", e, b)
		}
		return strings.TrimSpace(string(b))
	}
	git("init")
	git("commit", "--allow-empty", "-m", "base")
	sha := git("rev-parse", "HEAD")
	r := domain.CodeReviewRecord{ID: "r", RepoPath: dir, HeadCommit: sha, BaseCommit: sha}
	s := NewService(nil, nil)
	now := time.Now()
	s.now = func() time.Time { return now }
	ctx := context.Background()
	if stale, _ := s.VerifyFreshnessCached(ctx, r); stale {
		t.Fatal("initial stale")
	}
	if e := os.WriteFile(filepath.Join(dir, "change.go"), []byte("package changed"), 0600); e != nil {
		t.Fatal(e)
	}
	if stale, _ := s.VerifyFreshnessCached(ctx, r); stale {
		t.Fatal("cache miss")
	}
	if stale, _ := s.VerifyFreshness(ctx, r); !stale {
		t.Fatal("live check used cache")
	}
	items := []domain.CodeReviewRecord{r}
	s.VerifyFreshnessList(ctx, items)
	if items[0].Stale {
		t.Fatal("list cache miss")
	}
	now = now.Add(8 * time.Second)
	if stale, _ := s.VerifyFreshnessCached(ctx, r); !stale {
		t.Fatal("expired cache")
	}
	if e := os.Remove(filepath.Join(dir, "change.go")); e != nil {
		t.Fatal(e)
	}
	s.InvalidateFreshness(r.ID, "")
	if stale, _ := s.VerifyFreshnessCached(ctx, r); stale {
		t.Fatal("id invalidation")
	}
	if e := os.WriteFile(filepath.Join(dir, "change.go"), []byte("package changed"), 0600); e != nil {
		t.Fatal(e)
	}
	s.InvalidateFreshness("", dir)
	if stale, _ := s.VerifyFreshnessCached(ctx, r); !stale {
		t.Fatal("repo invalidation")
	}
}
func TestCodeReviewEffectiveStatus(t *testing.T) {
	now := time.Now()
	tests := []struct {
		r    domain.CodeReviewRecord
		d    string
		s    bool
		want string
	}{
		{domain.CodeReviewRecord{MergedAt: &now, SupersededBy: "x"}, "request_changes", true, "merged"},
		{domain.CodeReviewRecord{SupersededBy: "x"}, "request_changes", true, "superseded"},
		{domain.CodeReviewRecord{}, "request_changes", true, "changes_requested"},
		{domain.CodeReviewRecord{Verdict: "fail"}, "approve", true, "approved"},
		{domain.CodeReviewRecord{Blocking: []string{"bug"}}, "", false, "fail"},
		{domain.CodeReviewRecord{Verdict: "pass"}, "", false, "pass"},
		{domain.CodeReviewRecord{TotalParts: 2, Parts: []domain.CodeReviewPart{{Verdict: "pass"}, {Verdict: "unknown"}}}, "", false, "partial"},
		{domain.CodeReviewRecord{}, "", false, "unknown"},
	}
	for _, tt := range tests {
		if got := ComputeEffectiveStatus(tt.r, tt.d, tt.s); got != tt.want {
			t.Errorf("got %s want %s", got, tt.want)
		}
	}
}
func TestCodeReviewBatchEvidence(t *testing.T) {
	for _, raw := range []string{`{"verdict":"LGTM"}`, `{"verdict":"unknown","evidence":"inspected"}`, `{"scope":{"new":["checked"]}}`} {
		d, e := ParseBatchDiagnosis(raw)
		if e != nil || d.Verdict != "pass" {
			t.Fatalf("%s: %+v %v", raw, d, e)
		}
	}
	for _, raw := range []string{`{"verdict":"pass","blocking":["bug"]}`, `{"verdict":"pass","ac":[{"result":"FAILED"}]}`} {
		d, e := ParseBatchDiagnosis(raw)
		if e != nil || d.Verdict != "fail" {
			t.Fatalf("%s: %+v %v", raw, d, e)
		}
	}
	for _, raw := range []string{`{"verdict":"unknown","evidence":"cannot inspect","cause":"unavailable"}`, `{"verdict":"unknown"}`, `{}`} {
		d, _ := ParseBatchDiagnosis(raw)
		if d.Verdict != "unknown" {
			t.Fatalf("unsafe pass: %s", raw)
		}
	}
}

func TestCodeReviewDetailJSONCompatibility(t *testing.T) {
	d := ReviewDetail{Review: domain.CodeReviewRecord{ID: "review", Verdict: "pass"}, LifecycleFields: LifecycleFields{EffectiveStatus: "approved", HumanSignedOff: true, HumanDecision: "approve", VerificationSummary: VerificationSummary{Status: "passed", Passed: 2, Total: 2}}}
	b, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	var raw map[string]json.RawMessage
	if err = json.Unmarshal(b, &raw); err != nil {
		t.Fatal(err)
	}
	var nested map[string]json.RawMessage
	if err = json.Unmarshal(raw["review"], &nested); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"effectiveStatus", "humanSignedOff", "humanDecision", "verificationSummary"} {
		if string(raw[key]) != string(nested[key]) || len(raw[key]) == 0 {
			t.Fatalf("missing or mismatched %s: %s", key, b)
		}
	}
	var decoded ReviewDetail
	if err = json.Unmarshal(b, &decoded); err != nil || decoded.Review.ID != "review" || decoded.HumanDecision != "approve" {
		t.Fatalf("compatibility: %+v %v", decoded, err)
	}
}
