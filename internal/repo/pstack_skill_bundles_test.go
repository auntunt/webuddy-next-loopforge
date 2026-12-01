package repo

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agentflow/internal/runtime"
)

func TestPstackSkillBundlesContainRealScriptsAndResources(t *testing.T) {
	coreIDs := []string{
		PstackRecallIntakeWorkflowID,
		PstackVerifiableDeliveryWorkflowID,
		SkillSystematicDebugWorkflowID,
		PstackSubtractRefactorWorkflowID,
		PstackProveAuditWorkflowID,
	}
	for _, wfID := range coreIDs {
		bundles := PstackSkillBundleForWorkflow(wfID, time.Now().UTC())
		if len(bundles) == 0 {
			t.Fatalf("expected skill bundle for %s", wfID)
		}
		sk := bundles[0]
		if strings.TrimSpace(sk.Content) == "" {
			t.Fatalf("expected non-empty SKILL.md content for %s", wfID)
		}
		scripts, refs := 0, 0
		for p, body := range sk.Files {
			if strings.TrimSpace(body) == "" {
				t.Fatalf("empty asset %s in %s", p, wfID)
			}
			if strings.HasPrefix(p, "scripts/") {
				scripts++
			} else {
				refs++
			}
		}
		if scripts < 2 || refs < 2 {
			t.Fatalf("expected >=2 scripts and >=2 references/playbooks for %s, got scripts=%d refs=%d", wfID, scripts, refs)
		}
	}

	// Materialize pstack-verifiable-delivery skill to disk and actually execute prove-gate.sh
	dir := t.TempDir()
	bundles := PstackSkillBundleForWorkflow(PstackVerifiableDeliveryWorkflowID, time.Now().UTC())
	names, err := runtime.WriteSkillTree(dir, bundles, nil)
	if err != nil {
		t.Fatalf("WriteSkillTree failed: %v", err)
	}
	if len(names) != 1 {
		t.Fatalf("expected 1 materialized skill, got %v", names)
	}
	skillRoot := filepath.Join(dir, names[0])
	proveScript := filepath.Join(skillRoot, "scripts", "prove-gate.sh")
	info, err := os.Stat(proveScript)
	if err != nil {
		t.Fatalf("stat prove-gate.sh: %v", err)
	}
	if info.Mode()&0o111 == 0 {
		t.Fatalf("expected prove-gate.sh to be executable, mode=%v", info.Mode())
	}

	logFile := filepath.Join(t.TempDir(), "decision-log.tsv")
	cmd := exec.Command(proveScript, logFile, "prove", "unit-check", "--", "sh", "-c", "echo ok-from-test")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("prove-gate.sh pass case failed: %v\n%s", err, string(out))
	}
	raw, err := os.ReadFile(logFile)
	if err != nil {
		t.Fatalf("read decision-log.tsv: %v", err)
	}
	if !strings.Contains(string(raw), "PASS(rc=0)") || !strings.Contains(string(raw), "unit-check") {
		t.Fatalf("unexpected decision-log.tsv content: %s", string(raw))
	}

	failCmd := exec.Command(proveScript, logFile, "prove", "expected-fail", "--", "sh", "-c", "exit 7")
	if err := failCmd.Run(); err == nil {
		t.Fatalf("expected prove-gate.sh to exit non-zero when inner command fails")
	}
}
