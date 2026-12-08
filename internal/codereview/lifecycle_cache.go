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
	at              time.Time
	stale           bool
	exempt409       bool
	exempt409Reason string
	reason          string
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
func (s *Service) storeFreshness(r domain.CodeReviewRecord, stale, exempt409 bool, exemptReason, reason string, generation uint64) {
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
	s.freshness[freshnessKeyFor(r)] = freshnessEntry{
		at:              now,
		stale:           stale,
		exempt409:       exempt409,
		exempt409Reason: exemptReason,
		reason:          reason,
	}
}
func (s *Service) VerifyFreshnessCached(ctx context.Context, r domain.CodeReviewRecord) (bool, string) {
	stale, _, _, reason := s.VerifyFreshnessCachedEx(ctx, r)
	return stale, reason
}
func (s *Service) VerifyFreshnessCachedEx(ctx context.Context, r domain.CodeReviewRecord) (stale bool, exempt409 bool, exemptReason string, reason string) {
	e, ok, g := s.cachedFreshness(r)
	if ok {
		return e.stale, e.exempt409, e.exempt409Reason, e.reason
	}
	stale, exempt409, exemptReason, reason = s.VerifyFreshnessWithExemption(ctx, r)
	s.storeFreshness(r, stale, exempt409, exemptReason, reason, g)
	return stale, exempt409, exemptReason, reason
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
	EffectiveStatus          string                 `json:"effectiveStatus"`
	HumanSignedOff           bool                   `json:"humanSignedOff"`
	HumanDecision            string                 `json:"humanDecision"`
	VerificationSummary      VerificationSummary    `json:"verificationSummary"`
	RiskTier                 string                 `json:"riskTier"`
	Exempt409                bool                   `json:"exempt409"`
	Exempt409Reason          string                 `json:"exempt409Reason,omitempty"`
	BlindSpots               []domain.BlindSpotItem `json:"blindSpots"`
	UnacknowledgedBlindSpots int                    `json:"unacknowledgedBlindSpots"`
	HasPickupReceipt         bool                   `json:"hasPickupReceipt"`
	PickupReceipt            *domain.PickupReceipt  `json:"pickupReceipt,omitempty"`
	BusinessSignoffStatus    string                 `json:"businessSignoffStatus,omitempty"`
	BusinessEndorsement      string                 `json:"businessEndorsement,omitempty"`
	DisplayState             string                 `json:"displayState"`
	AllowedActions           []string               `json:"allowedActions"`
	BlockingReasons          []string               `json:"blockingReasons"`
}
type ReviewResponse struct {
	domain.CodeReviewRecord
	LifecycleFields LifecycleFields `json:"-"`
}

func (r ReviewResponse) MarshalJSON() ([]byte, error) {
	type recAlias domain.CodeReviewRecord
	type lifeAlias struct {
		EffectiveStatus          string              `json:"effectiveStatus"`
		HumanSignedOff           bool                `json:"humanSignedOff"`
		HumanDecision            string              `json:"humanDecision"`
		VerificationSummary      VerificationSummary `json:"verificationSummary"`
		Exempt409                bool                `json:"exempt409"`
		Exempt409Reason          string              `json:"exempt409Reason,omitempty"`
		UnacknowledgedBlindSpots int                 `json:"unacknowledgedBlindSpots"`
		HasPickupReceipt         bool                `json:"hasPickupReceipt"`
		DisplayState             string              `json:"displayState"`
		AllowedActions           []string            `json:"allowedActions"`
		BlockingReasons          []string            `json:"blockingReasons"`
	}
	rec := r.CodeReviewRecord
	if r.LifecycleFields.RiskTier != "" {
		rec.RiskTier = r.LifecycleFields.RiskTier
	}
	if r.LifecycleFields.BlindSpots != nil {
		rec.BlindSpots = r.LifecycleFields.BlindSpots
	}
	if r.LifecycleFields.PickupReceipt != nil {
		rec.PickupReceipt = r.LifecycleFields.PickupReceipt
	}
	if r.LifecycleFields.BusinessSignoffStatus != "" {
		rec.BusinessSignoffStatus = r.LifecycleFields.BusinessSignoffStatus
	}
	if r.LifecycleFields.BusinessEndorsement != "" {
		rec.BusinessEndorsement = r.LifecycleFields.BusinessEndorsement
	}
	return json.Marshal(struct {
		recAlias
		lifeAlias
	}{
		recAlias: recAlias(rec),
		lifeAlias: lifeAlias{
			EffectiveStatus:          r.LifecycleFields.EffectiveStatus,
			HumanSignedOff:           r.LifecycleFields.HumanSignedOff,
			HumanDecision:            r.LifecycleFields.HumanDecision,
			VerificationSummary:      r.LifecycleFields.VerificationSummary,
			Exempt409:                r.LifecycleFields.Exempt409,
			Exempt409Reason:          r.LifecycleFields.Exempt409Reason,
			UnacknowledgedBlindSpots: r.LifecycleFields.UnacknowledgedBlindSpots,
			HasPickupReceipt:         r.LifecycleFields.HasPickupReceipt,
			DisplayState:             r.LifecycleFields.DisplayState,
			AllowedActions:           r.LifecycleFields.AllowedActions,
			BlockingReasons:          r.LifecycleFields.BlockingReasons,
		},
	})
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
