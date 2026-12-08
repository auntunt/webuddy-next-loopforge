package engine

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/repo"
	"agentflow/internal/runtime"
)

func TestApplyGateResultDistinguishesTerminalDecisions(t *testing.T) {
	t.Parallel()
	tests := []struct {
		decision     string
		rejectTarget string
		action       string
		rework       bool
		hasError     bool
	}{
		{decision: "pass"},
		{decision: "rework", rejectTarget: "implement", action: "reject", rework: true, hasError: true},
		{decision: "fail", action: "fail", hasError: true},
		{decision: "human", action: "human", hasError: true},
	}
	for _, tt := range tests {
		t.Run(tt.decision, func(t *testing.T) {
			err, action, rework := applyGateResult(&domain.GateResult{Decision: tt.decision, Reason: "reason"}, tt.rejectTarget)
			if (err != nil) != tt.hasError || action != tt.action || rework != tt.rework {
				t.Fatalf("err=%v action=%q rework=%v", err, action, rework)
			}
		})
	}
}

func TestApplyGateResultDegradesReworkWithoutTarget(t *testing.T) {
	t.Parallel()
	err, action, rework := applyGateResult(&domain.GateResult{Decision: "rework", Reason: "upstream must fix inputs"}, "")
	if err == nil || action != "fail" || rework {
		t.Fatalf("rework without rejectTo must degrade to fail: err=%v action=%q rework=%v", err, action, rework)
	}
	if !strings.Contains(err.Error(), "no rework target") || !strings.Contains(err.Error(), "upstream must fix inputs") {
		t.Fatalf("degraded error should explain the missing target and keep the agent reason: %v", err)
	}
}

func TestSubmitGateInstructionExplainsReworkAvailability(t *testing.T) {
	t.Parallel()
	withTarget := appendSubmitGateInstruction("task", "implement", false)
	for _, want := range []string{"pass", "rework", "fail", "human", "implement"} {
		if !strings.Contains(withTarget, want) {
			t.Fatalf("instruction missing %q:\n%s", want, withTarget)
		}
	}
	withoutTarget := appendSubmitGateInstruction("task", "", false)
	if !strings.Contains(withoutTarget, "rework：本节点没有配置返工目标，不可选择") {
		t.Fatalf("missing no-target warning:\n%s", withoutTarget)
	}
}

func TestSubmitGateRetryInstructionCoversCursor(t *testing.T) {
	t.Parallel()
	retry := appendSubmitGateInstruction("请从刚才中断的位置继续执行。", "", true)
	for _, want := range []string{"agentflow-gate-submit_gate_result", "不要根据进程命令行有没有 --mcp-config 判断工具是否存在"} {
		if !strings.Contains(retry, want) {
			t.Fatalf("retry instruction missing %q:\n%s", want, retry)
		}
	}
	if first := appendSubmitGateInstruction("task", "", false); !strings.Contains(first, "agentflow-gate-submit_gate_result") {
		t.Fatalf("instruction missing the Cursor tool name:\n%s", first)
	}
}

func TestReadGateResultRequiresHumanAction(t *testing.T) {
	t.Parallel()
	workspace := t.TempDir()
	path := ".agentflow/gate-results/human/attempt-1.json"
	target := filepath.Join(workspace, filepath.FromSlash(path))
	if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target, []byte(`{"decision":"human","reason":"evidence is ambiguous"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := readGateResult(workspace, path); err == nil || !strings.Contains(err.Error(), "actionRequired") {
		t.Fatalf("human result without requested action must fail validation: %v", err)
	}
	if err := os.WriteFile(target, []byte(`{"decision":"human","reason":"evidence is ambiguous","actionRequired":"confirm whether the exception is acceptable"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	result, err := readGateResult(workspace, path)
	if err != nil || result.ActionRequired == "" {
		t.Fatalf("valid human result=%+v err=%v", result, err)
	}
}

func TestApplyGateResultRejectsPassWithErrorFinding(t *testing.T) {
	t.Parallel()
	for _, sev := range []string{"error", "critical", "blocker", "fatal"} {
		err, next, rework := applyGateResult(&domain.GateResult{
			Decision: "pass",
			Reason:   "looks good overall",
			Findings: []domain.GateFinding{{Title: "npm test failed", Severity: sev}},
		}, "")
		if err == nil || next != "fail" || rework {
			t.Fatalf("severity %q must reject pass: err=%v next=%q rework=%v", sev, err, next, rework)
		}
	}
	err, next, _ := applyGateResult(&domain.GateResult{
		Decision: "pass",
		Reason:   "minor lint note only",
		Findings: []domain.GateFinding{{Title: "prefer const", Severity: "warning"}},
	}, "")
	if err != nil || next != "" {
		t.Fatalf("warning finding should allow pass, got err=%v next=%q", err, next)
	}
}

func TestFinishAtArchiveSOPMarksPatchReady(t *testing.T) {
	store, err := repo.OpenTest()
	if err != nil {
		t.Fatalf("OpenTest: %v", err)
	}
	defer store.Close()

	if err := store.PutProject(domain.Project{ID: "proj-arch", Name: "Archive Proj"}); err != nil {
		t.Fatal(err)
	}
	if err := store.PutRepository(domain.Repository{
		ID:        "repo-arch",
		ProjectID: "proj-arch",
		Provider:  "archive",
		Name:      "arch",
		LocalPath: t.TempDir(),
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.PutIssue(domain.Issue{
		ID:        "iss-arch",
		ProjectID: "proj-arch",
		Title:     "Fix title",
		Source:    "local",
		Status:    "todo",
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.PutRun(domain.Run{
		ID:                 "run-arch",
		WorkflowID:         "pstack",
		Status:             "running",
		WorkspaceCleanedAt: time.Now().UTC(),
		ExecutionContext: domain.TelemetryContext{
			ProjectID: "proj-arch",
			IssueID:   "iss-arch",
		},
		Repositories: []domain.RepositoryContext{{RepositoryID: "repo-arch", Name: "arch"}},
	}); err != nil {
		t.Fatal(err)
	}

	e := New(store, runtime.NewManager(filepath.Join(t.TempDir(), "ws")))
	e.finishAt("run-arch", 0, "succeeded", "completed")

	got, ok := store.Issue("iss-arch")
	if !ok {
		t.Fatal("missing issue")
	}
	if got.DeliveryState != "patch_ready" {
		t.Fatalf("expected archive SOP DeliveryState=patch_ready, got %q (deliveryLocked=%v)", got.DeliveryState, got.DeliveryLocked())
	}
}
