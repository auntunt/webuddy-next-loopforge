package codereview

import (
	"agentflow/internal/domain"
	"context"
	"encoding/json"
	"strings"
	"time"
)

type freshnessKey struct{ id, path, head, base, digest string }
type freshnessEntry struct {
	at     time.Time
	stale  bool
	reason string
}

func freshnessKeyFor(r domain.CodeReviewRecord) freshnessKey {
	return freshnessKey{r.ID, r.RepoPath, r.HeadCommit, r.BaseCommit, r.DiffSHA256}
}
func (s *Service) cachedFreshness(r domain.CodeReviewRecord) (freshnessEntry, bool, uint64) {
	s.freshnessMu.Lock()
	defer s.freshnessMu.Unlock()
	e, ok := s.freshness[freshnessKeyFor(r)]
	return e, ok && s.now().Sub(e.at) < 8*time.Second, s.freshnessGeneration
}
func (s *Service) storeFreshness(r domain.CodeReviewRecord, stale bool, reason string, generation uint64) {
	s.freshnessMu.Lock()
	defer s.freshnessMu.Unlock()
	if generation != s.freshnessGeneration {
		return
	}
	if s.freshness == nil {
		s.freshness = make(map[freshnessKey]freshnessEntry)
	}
	now := s.now()
	for k, e := range s.freshness {
		if now.Sub(e.at) >= 8*time.Second {
			delete(s.freshness, k)
		}
	}
	s.freshness[freshnessKeyFor(r)] = freshnessEntry{now, stale, reason}
}
func (s *Service) VerifyFreshnessCached(ctx context.Context, r domain.CodeReviewRecord) (bool, string) {
	e, ok, g := s.cachedFreshness(r)
	if ok {
		return e.stale, e.reason
	}
	stale, reason := s.VerifyFreshness(ctx, r)
	s.storeFreshness(r, stale, reason, g)
	return stale, reason
}
func (s *Service) InvalidateFreshness(reviewID, repoPath string) {
	s.freshnessMu.Lock()
	defer s.freshnessMu.Unlock()
	s.freshnessGeneration++
	for k := range s.freshness {
		if reviewID != "" && k.id == reviewID || repoPath != "" && k.path == repoPath {
			delete(s.freshness, k)
		}
	}
}
func normalizeBatchDiagnosis(d *BatchDiagnosis) {
	d.Blocking = cleanStrings(d.Blocking)
	d.Verdict = normalizeVerdict(d.Verdict)
	failed := len(d.Blocking) > 0
	for _, a := range d.AC {
		failed = failed || normalizeVerdict(a.Result) == "fail"
	}
	if failed {
		d.Verdict = "fail"
		return
	}
	evidence := strings.TrimSpace(d.Evidence) != "" || len(cleanStrings(d.Advisory)) > 0 || len(d.AC) > 0 || len(d.Scope.New)+len(d.Scope.Regression)+len(d.Scope.Invariants) > 0
	if (d.Verdict == "" || d.Verdict == "unknown") && strings.TrimSpace(d.Cause) == "" && evidence {
		d.Verdict = "pass"
	}
	if d.Verdict == "" {
		d.Verdict = "unknown"
	}
}

type VerificationSummary struct {
	Status    string `json:"status"`
	Passed    int    `json:"passed"`
	Total     int    `json:"total"`
	LastRunAt string `json:"lastRunAt"`
}
type LifecycleFields struct {
	EffectiveStatus     string              `json:"effectiveStatus"`
	HumanSignedOff      bool                `json:"humanSignedOff"`
	HumanDecision       string              `json:"humanDecision"`
	VerificationSummary VerificationSummary `json:"verificationSummary"`
}
type ReviewResponse struct {
	domain.CodeReviewRecord
	LifecycleFields
}

func (d ReviewDetail) MarshalJSON() ([]byte, error) {
	type plain ReviewDetail
	return json.Marshal(struct {
		plain
		Review ReviewResponse `json:"review"`
	}{plain(d), ReviewResponse{d.Review, d.LifecycleFields}})
}
func ComputeEffectiveStatus(r domain.CodeReviewRecord, decision string, signed bool) string {
	switch {
	case r.MergedAt != nil:
		return "merged"
	case strings.TrimSpace(r.SupersededBy) != "":
		return "superseded"
	case decision == "request_changes":
		return "changes_requested"
	case signed:
		return "approved"
	case r.Verdict == "fail" || len(r.Blocking) > 0:
		return "fail"
	case r.Verdict == "pass":
		return "pass"
	}
	if r.TotalParts > 0 {
		for _, p := range r.Parts {
			if p.Verdict == "pass" {
				return "partial"
			}
		}
	}
	return "unknown"
}
