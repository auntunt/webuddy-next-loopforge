package repo

import (
	"testing"
)

func TestEnsureBuiltinSkillSOPsSeedCleanly(t *testing.T) {
	s, err := OpenTest()
	if err != nil {
		t.Fatalf("OpenTest: %v", err)
	}
	defer s.Close()

	s.EnsurePstackSOPsAndCodexDefaults()

	expectedIDs := []string{
		PstackRecallIntakeWorkflowID,
		PstackVerifiableDeliveryWorkflowID,
		PstackProveAuditWorkflowID,
		PstackSubtractRefactorWorkflowID,
		SkillSystematicDebugWorkflowID,
		SkillTDDDeliveryWorkflowID,
		SkillDualExpertReviewWorkflowID,
		SkillGrillMeSpecWorkflowID,
		SkillWorktreeClosureWorkflowID,
		SkillDesignTasteUIWorkflowID,
	}
	for _, id := range expectedIDs {
		tpl, ok := s.GenericTemplateByWorkflow(id)
		if !ok {
			t.Fatalf("expected builtin SOP %q to be seeded", id)
		}
		if tpl.Workflow.Status != "published" || !tpl.Workflow.Generic {
			t.Fatalf("builtin SOP %q must be published & generic, got status=%q generic=%v", id, tpl.Workflow.Status, tpl.Workflow.Generic)
		}
		if len(tpl.Workflow.Nodes) < 2 || len(tpl.Workflow.Edges) < 1 || len(tpl.Agents) < 2 {
			t.Fatalf("builtin SOP %q has incomplete graph: nodes=%d edges=%d agents=%d", id, len(tpl.Workflow.Nodes), len(tpl.Workflow.Edges), len(tpl.Agents))
		}
	}
}
