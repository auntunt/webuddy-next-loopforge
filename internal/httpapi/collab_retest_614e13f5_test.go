package httpapi

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/repo"
)

func TestCollabRetest614e13f5MandatoryRuleDeliveryAndAcceptanceIntegrity(t *testing.T) {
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

	pid := "proj-p1a-test"
	tid := defaultTenantStore.projectTenant(pid)
	_ = st.PutProject(domain.Project{ID: pid, Key: "P1A", Name: "P1A Project"})

	addRule := func(title, content string, mandatory bool) SharedKnowledgeItem {
		it, err := defaultSharedKBStore.upsert(SharedKnowledgeItem{
			TenantID:        tid,
			Title:           title,
			Content:         content,
			SourceType:      "collab_rule",
			SourceProjectID: pid,
			Scope:           "project",
			ApprovalStatus:  "approved",
			VerifiedByHuman: true,
			Mandatory:       mandatory,
		})
		if err != nil {
			t.Fatalf("upsert rule %s: %v", title, err)
		}
		return it
	}

	h := &collabHandlers{deps: &deps{repo: st}}
	topic := domain.CollabTopic{
		ID:          "ct_p1a_1",
		ProjectID:   pid,
		Title:       "本周订单导出",
		DocMarkdown: "按项目约定导出本周订单并生成 CSV。",
		Status:      "active",
		UpdatedAt:   time.Now().UTC(),
	}

	// 1. 1066-rune mandatory rule & 451-rune ordinary rule must both pass without truncation.
	longMandatory := "LONG-START " + strings.Repeat("编号结构与排序遵守标准规范。", 75) + "END-CHECK-54 仅已核验"
	if len([]rune(longMandatory)) <= 801 {
		t.Fatalf("expected >801 runes, got %d", len([]rune(longMandatory)))
	}
	mItem := addRule("本周订单导出规范", longMandatory, true)
	longOrdinary := "ORD-START " + strings.Repeat("普通导出参考口径。", 50) + "ORD-END-451 仅已核验"
	if len([]rune(longOrdinary)) <= 451 {
		t.Fatalf("expected >451 runes, got %d", len([]rune(longOrdinary)))
	}
	oItem := addRule("本周订单参考", longOrdinary, false)

	rules, _, omitted, truncated := h.resolveEffectiveRulesDetailed(topic, "", 5)
	if len(omitted) != 0 || len(truncated) != 0 {
		t.Fatalf("expected no omitted/truncated rules, omitted=%d truncated=%d", len(omitted), len(truncated))
	}
	byID := map[string]domain.CollabRuleRef{}
	for _, r := range rules {
		byID[r.ID] = r
	}
	if r, ok := byID[mItem.ID]; !ok || r.Truncated || !strings.Contains(r.Content, "END-CHECK-54 仅已核验") || r.ContentHash != r.DeliveredContentHash {
		t.Fatalf("mandatory 1066-rune rule not delivered intact: %+v", r)
	}
	if r, ok := byID[oItem.ID]; !ok || r.Truncated || !strings.Contains(r.Content, "ORD-END-451 仅已核验") {
		t.Fatalf("ordinary 451-rune rule not delivered intact: %+v", r)
	}

	// 2. 21 mandatory rules & >6001 total runes must all be delivered completely.
	var extraIDs []string
	for i := 1; i <= 21; i++ {
		content := fmt.Sprintf("RULE-%02d-START %s RULE-%02d-END", i, strings.Repeat("明细校验规则条款。", 40), i)
		it := addRule(fmt.Sprintf("操作规范%d", i), content, true)
		extraIDs = append(extraIDs, it.ID)
	}
	rules2, _, omitted2, truncated2 := h.resolveEffectiveRulesDetailed(topic, "", 5)
	if len(omitted2) != 0 || len(truncated2) != 0 {
		t.Fatalf("expected 22 mandatory rules (>6001 runes) to fit cleanly, omitted=%d truncated=%d", len(omitted2), len(truncated2))
	}
	got2 := map[string]domain.CollabRuleRef{}
	for _, r := range rules2 {
		got2[r.ID] = r
	}
	for i, id := range extraIDs {
		r, ok := got2[id]
		if !ok || !strings.Contains(r.Content, fmt.Sprintf("RULE-%02d-END", i+1)) {
			t.Fatalf("mandatory rule #%d missing or truncated: %+v", i+1, r)
		}
	}

	// 3. Acceptance integrity: a candidate with a truncated mandatory rule MUST NOT be evidenceComplete or ready.
	cand := domain.DeliveryCandidate{
		ID:                 "dc_trunc_1",
		VersionLabel:       "V1",
		SourceKind:         "loop_verified",
		VerificationStatus: domain.VerificationPassed,
		EvidenceComplete:   true,
		AppliedRules: []domain.CollabRuleRef{
			{
				ID:                   mItem.ID,
				Version:              1,
				Scope:                "project",
				Title:                mItem.Title,
				Mandatory:            true,
				Truncated:            true,
				ContentHash:          "aaaaaaaa",
				DeliveredContentHash: "bbbbbbbb",
			},
		},
	}
	reason, incomplete := h.ruleDriftReasonDetailed(topic, cand)
	if reason == "" || !incomplete {
		t.Fatalf("expected incomplete mandatory rule drift reason, got reason=%q incomplete=%v", reason, incomplete)
	}
	candJSON, _ := json.Marshal(cand)
	sheet, err := h.buildUnifiedDeliverySheet(topic, []domain.CollabEntry{
		{
			ID:       "ce_cand_1",
			TopicID:  topic.ID,
			Kind:     domain.CollabEntryKindDeliveryCandidate,
			MetaJSON: string(candJSON),
		},
	})
	if err != nil {
		t.Fatalf("buildUnifiedDeliverySheet: %v", err)
	}
	if sheet.CurrentCandidate == nil || sheet.CurrentCandidate.EvidenceComplete || !sheet.CurrentCandidate.NeedsReverify || !sheet.CurrentCandidate.Stale {
		t.Fatalf("truncated mandatory rule candidate must have EvidenceComplete=false, NeedsReverify=true, Stale=true; got %+v", sheet.CurrentCandidate)
	}
	if sheet.DeliveryStage == "tech_ready" || sheet.DeliveryStage == "business_accepted" {
		t.Fatalf("truncated mandatory rule candidate must NOT be ready for acceptance; stage=%s", sheet.DeliveryStage)
	}

	// 4. Hard cap guard: single mandatory rule exceeding 16000 runes must be flagged in truncatedMandatory (never silent!).
	huge := addRule("超长规则", strings.Repeat("长", 16050)+"TAIL-MARKER", true)
	_, _, _, truncHuge := h.resolveEffectiveRulesDetailed(topic, "", 5)
	foundHuge := false
	for _, tr := range truncHuge {
		if tr.ID == huge.ID && tr.Truncated && tr.ContentHash != tr.DeliveredContentHash {
			foundHuge = true
		}
	}
	if !foundHuge {
		t.Fatalf("expected >16000-rune mandatory rule to be reported in truncatedMandatory")
	}
}
