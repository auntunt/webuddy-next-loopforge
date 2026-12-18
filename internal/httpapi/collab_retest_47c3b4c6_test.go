package httpapi

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/repo"
)

func TestCollabRetest47c3b4c6ScopeShrinkBlocksQAllowsPAndReverifyV2(t *testing.T) {
	t.Setenv("WEBUDDY_DATA_DIR", t.TempDir())
	t.Setenv("WEBUDDY_TEAM_KB_DIR", t.TempDir())

	origTenant := defaultTenantStore
	defaultTenantStore = &tenantStore{path: filepath.Join(t.TempDir(), "tenants.json")}
	t.Cleanup(func() { defaultTenantStore = origTenant })

	origKB := defaultSharedKBStore
	defaultSharedKBStore = &sharedKBStore{path: filepath.Join(t.TempDir(), "shared_kb.json")}
	t.Cleanup(func() { defaultSharedKBStore = origKB })

	st, err := repo.OpenTest()
	if err != nil {
		t.Fatalf("OpenTest: %v", err)
	}
	t.Cleanup(func() { st.Close() })

	pidP, pidQ := "proj-p-scope", "proj-q-scope"
	tid := defaultTenantStore.projectTenant(pidP)
	_ = st.PutProject(domain.Project{ID: pidP, Key: "P", Name: "P"})
	_ = st.PutProject(domain.Project{ID: pidQ, Key: "Q", Name: "Q"})

	// 1. Publish org-scoped mandatory rule owned by P.
	rule, err := defaultSharedKBStore.upsert(SharedKnowledgeItem{
		TenantID:        tid,
		Title:           "合规筛选",
		Content:         "P-SCOPE-18 仅已核验的记录可以导出。",
		SourceType:      "collab_rule",
		SourceProjectID: pidP,
		SourceRelPath:   "standards/x.csv.md",
		Scope:           "org",
		ApprovalStatus:  "approved",
		VerifiedByHuman: true,
		Mandatory:       true,
	})
	if err != nil {
		t.Fatal(err)
	}

	h := &collabHandlers{deps: &deps{repo: st}}
	appliedRef := domain.CollabRuleRef{
		ID:        rule.ID,
		Title:     rule.Title,
		Scope:     "org",
		Version:   rule.Version,
		Mandatory: true,
		Content:   rule.Content,
	}
	candV1 := domain.DeliveryCandidate{
		ID:                 "dc_v1",
		VersionLabel:       "V1",
		SourceKind:         "loop_verified",
		VerificationStatus: domain.VerificationPassed,
		EvidenceComplete:   true,
		Checks:             []domain.DeliveryCheck{{Name: "验证", Status: "passed"}},
		Artifacts:          []domain.DeliveryArtifact{{Path: "result.csv", Change: "created"}},
		AppliedRules:       []domain.CollabRuleRef{appliedRef},
	}
	metaV1, _ := json.Marshal(candV1)

	topicP := domain.CollabTopic{ID: "ct_p_1", ProjectID: pidP, Title: "P导出", Status: "active", ContextVersion: 1, UpdatedAt: time.Now().UTC()}
	topicQ := domain.CollabTopic{ID: "ct_q_1", ProjectID: pidQ, Title: "Q导出", Status: "active", ContextVersion: 1, UpdatedAt: time.Now().UTC()}
	entriesV1 := []domain.CollabEntry{{
		ID:        "ce_v1",
		TopicID:   topicQ.ID,
		Kind:      domain.CollabEntryKindDeliveryCandidate,
		MetaJSON:  string(metaV1),
		CreatedAt: time.Now().UTC(),
	}}

	// Before narrowing: both P and Q candidates are fresh and acceptable.
	if reason := h.ruleDriftReason(topicP, candV1); reason != "" {
		t.Fatalf("expected P V1 acceptable before shrink, got %q", reason)
	}
	if reason := h.ruleDriftReason(topicQ, candV1); reason != "" {
		t.Fatalf("expected Q V1 acceptable before shrink, got %q", reason)
	}

	// 2. Narrow scope from org -> project (still owned by P, same ID, same content, same version).
	narrowed, err := defaultSharedKBStore.upsert(SharedKnowledgeItem{
		TenantID:        tid,
		Title:           "合规筛选",
		Content:         "P-SCOPE-18 仅已核验的记录可以导出。",
		SourceType:      "collab_rule",
		SourceProjectID: pidP,
		SourceRelPath:   "standards/x.csv.md",
		Scope:           "project",
		ApprovalStatus:  "approved",
		VerifiedByHuman: true,
		Mandatory:       true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if narrowed.ID != rule.ID || narrowed.Version != rule.Version {
		t.Fatalf("expected in-place scope shrink with same ID/version, got id=%s/%s v=%d/%d", narrowed.ID, rule.ID, narrowed.Version, rule.Version)
	}

	// Q's V1 must now be flagged stale/needsReverify and blocked from acceptance.
	if reason := h.ruleDriftReason(topicQ, candV1); !strings.Contains(reason, "不再适用于当前项目") {
		t.Fatalf("expected Q V1 to be blocked after scope shrink, got %q", reason)
	}
	sheetQ, err := h.buildUnifiedDeliverySheet(topicQ, entriesV1)
	if err != nil {
		t.Fatal(err)
	}
	if sheetQ.CurrentCandidate == nil || !sheetQ.CurrentCandidate.Stale || !sheetQ.CurrentCandidate.NeedsReverify {
		t.Fatalf("expected Q delivery sheet V1 stale & needsReverify, got %+v", sheetQ.CurrentCandidate)
	}

	// Control 1: P itself (owner of the narrowed project rule) MUST still be able to accept its V1 cleanly!
	if reason := h.ruleDriftReason(topicP, candV1); reason != "" {
		t.Fatalf("owner project P should still accept V1 after org->project shrink, got %q", reason)
	}
	sheetP, err := h.buildUnifiedDeliverySheet(topicP, entriesV1)
	if err != nil {
		t.Fatal(err)
	}
	if sheetP.CurrentCandidate == nil || sheetP.CurrentCandidate.Stale || sheetP.CurrentCandidate.NeedsReverify {
		t.Fatalf("expected P V1 to stay fresh/acceptable, got %+v", sheetP.CurrentCandidate)
	}

	// Control 2: Q effective rules exclude the narrowed rule, and reverified V2 without it is fresh & acceptable.
	rulesQ, _ := h.resolveEffectiveRules(topicQ, "", 10)
	for _, r := range rulesQ {
		if r.ID == rule.ID {
			t.Fatalf("narrowed P project rule leaked into Q effective rules: %+v", r)
		}
	}
	candV2 := domain.DeliveryCandidate{
		ID:                 "dc_v2",
		VersionLabel:       "V2",
		SourceKind:         "loop_verified",
		VerificationStatus: domain.VerificationPassed,
		EvidenceComplete:   true,
		Checks:             []domain.DeliveryCheck{{Name: "验证", Status: "passed"}},
		Artifacts:          []domain.DeliveryArtifact{{Path: "result.csv", Change: "created"}},
		AppliedRules:       []domain.CollabRuleRef{},
	}
	metaV2, _ := json.Marshal(candV2)
	entriesV2 := append(entriesV1, domain.CollabEntry{
		ID:        "ce_v2",
		TopicID:   topicQ.ID,
		Kind:      domain.CollabEntryKindDeliveryCandidate,
		MetaJSON:  string(metaV2),
		CreatedAt: time.Now().UTC().Add(time.Second),
	})
	sheetQV2, err := h.buildUnifiedDeliverySheet(topicQ, entriesV2)
	if err != nil {
		t.Fatal(err)
	}
	if sheetQV2.CurrentCandidate == nil || sheetQV2.CurrentCandidate.VersionLabel != "V2" || sheetQV2.CurrentCandidate.Stale || sheetQV2.CurrentCandidate.NeedsReverify {
		t.Fatalf("expected Q reverified V2 to be fresh and acceptable, got %+v", sheetQV2.CurrentCandidate)
	}
}
