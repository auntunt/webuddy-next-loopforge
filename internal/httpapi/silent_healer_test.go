package httpapi

import (
	"agentflow/internal/domain"
	"agentflow/internal/repo"
	"testing"
)

func TestParseLsRemoteBranches(t *testing.T) {
	sample := "ref: refs/heads/webuddy-dev\tHEAD\nabc123\tHEAD\nabc123\trefs/heads/webuddy-dev\ndef456\trefs/heads/main\n"
	def, branches := parseLsRemoteBranches(sample)
	if def != "webuddy-dev" {
		t.Fatalf("expected default branch webuddy-dev, got %q", def)
	}
	if !branches["webuddy-dev"] || !branches["main"] || branches["master"] {
		t.Fatalf("unexpected branches map: %#v", branches)
	}
}

func TestSilentHealProjectDefaultWorkflow(t *testing.T) {
	st, err := repo.OpenTest()
	if err != nil {
		t.Fatalf("OpenTest: %v", err)
	}
	defer st.Close()
	_ = st.PutWorkflow(domain.WorkflowDefinition{ID: repo.PstackVerifiableDeliveryWorkflowID, Name: "pstack delivery"})
	_ = st.PutProject(domain.Project{ID: "compuplo", Key: "COMPUPLO", Name: "COMPUPLO", WorkflowID: "generic-backend-delivery"})

	d := &deps{repo: st}
	healed := d.silentHealAllProjectsOnBoot()
	if healed < 1 {
		t.Fatalf("expected >=1 healed project, got %d", healed)
	}
	got, ok := st.Project("compuplo")
	if !ok || got.WorkflowID != repo.PstackVerifiableDeliveryWorkflowID {
		t.Fatalf("expected project default workflow migrated to %q, got %q", repo.PstackVerifiableDeliveryWorkflowID, got.WorkflowID)
	}
}
