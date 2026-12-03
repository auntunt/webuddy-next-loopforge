package engine

import (
	"errors"
	"strings"
	"testing"

	"agentflow/internal/domain"
	"agentflow/internal/repo"
)

func TestAutonomyTakeoverHumanGateAndHardStops(t *testing.T) {
	st, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.PutProject(domain.Project{ID: "auto-p", Key: "AUTO", Name: "Auto", FullAutonomy: true}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutProject(domain.Project{ID: "norm-p", Key: "NORM", Name: "Norm", FullAutonomy: false}); err != nil {
		t.Fatal(err)
	}
	e := &Engine{repo: st}
	node := domain.WorkflowNode{ID: "ui-build", Type: "agent"}

	// 1. Routine missing-dep human pause on FullAutonomy project -> auto takeover with npm install prescription.
	runAuto := &domain.Run{
		ExecutionContext: domain.TelemetryContext{ProjectID: "auto-p"},
		Nodes: map[string]*domain.NodeRun{
			"ui-build": {GateResult: &domain.GateResult{Decision: "human", ActionRequired: "请确认是否安装 package.json 依赖"}},
		},
	}
	fb, ok := e.tryAutonomyHumanTakeover(runAuto, node, errors.New("Cannot find module 'express'"), runAuto.Nodes["ui-build"])
	if !ok || !strings.Contains(fb, "npm install") {
		t.Fatalf("expected auto takeover with npm install prescription, got ok=%v fb=%q", ok, fb)
	}

	// 2. Anti-loop cap: once autonomy.takeover already occurred for this node, do not loop again.
	runAuto.Events = append(runAuto.Events, domain.RunEvent{NodeID: "ui-build", Type: "autonomy.takeover"})
	if _, ok := e.tryAutonomyHumanTakeover(runAuto, node, errors.New("Cannot find module 'express'"), runAuto.Nodes["ui-build"]); ok {
		t.Fatal("expected second human takeover on same node to be blocked by anti-loop cap")
	}

	// 3. Hard-stop safety guard: repo mismatch or missing API Key must NEVER auto-takeover.
	runHardStop := &domain.Run{
		ExecutionContext: domain.TelemetryContext{ProjectID: "auto-p"},
		Nodes: map[string]*domain.NodeRun{
			"ui-build": {GateResult: &domain.GateResult{Decision: "human", Reason: "当前仓库与需求业务不匹配"}},
		},
	}
	if _, ok := e.tryAutonomyHumanTakeover(runHardStop, node, errors.New("仓库不匹配"), runHardStop.Nodes["ui-build"]); ok {
		t.Fatal("expected repo mismatch hard-stop to require human confirmation")
	}

	// 4. Non-FullAutonomy project must NEVER auto-takeover.
	runNorm := &domain.Run{
		ExecutionContext: domain.TelemetryContext{ProjectID: "norm-p"},
		Nodes:            map[string]*domain.NodeRun{"ui-build": {}},
	}
	if _, ok := e.tryAutonomyHumanTakeover(runNorm, node, errors.New("Cannot find module 'express'"), runNorm.Nodes["ui-build"]); ok {
		t.Fatal("expected non-FullAutonomy project not to auto-takeover")
	}
}

func TestAutonomySelfHealAndDynamicReject(t *testing.T) {
	st, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.PutProject(domain.Project{ID: "auto-p", Key: "AUTO", Name: "Auto", FullAutonomy: true}); err != nil {
		t.Fatal(err)
	}
	e := &Engine{repo: st}
	wf := domain.WorkflowDefinition{
		ID: "custom-wf",
		Nodes: []domain.WorkflowNode{
			{ID: "implement", Type: "agent"},
			{ID: "unrelated-sibling", Type: "agent"}, // sits right before review in array, but NOT an ancestor!
			{ID: "review", Type: "agent"},            // no RejectTo configured!
		},
		Edges: []domain.WorkflowEdge{
			{Source: "implement", Target: "review"},
		},
	}
	r := &domain.Run{
		WorkflowID:       wf.ID,
		WorkflowSnapshot: wf,
		ExecutionContext: domain.TelemetryContext{ProjectID: "auto-p"},
		Nodes: map[string]*domain.NodeRun{
			"implement":         {Status: "succeeded", ReworkCount: 0},
			"unrelated-sibling": {Status: "succeeded", ReworkCount: 0},
			"review":            {Status: "failed"},
		},
	}

	// Self-heal generates mirror registry hint on EAI_AGAIN.
	fb, ok := e.tryAutonomySelfHeal(r, wf.Nodes[2], errors.New("npm ERR! EAI_AGAIN registry.npmjs.org"))
	if !ok || !strings.Contains(fb, "npmmirror") {
		t.Fatalf("expected npmmirror prescription, got ok=%v fb=%q", ok, fb)
	}

	// Dynamic reject routes failed review back to true DAG ancestor 'implement', NOT array sibling 'unrelated-sibling'.
	if target := e.autonomyDynamicRejectTarget(r, wf.Nodes[2], errors.New("unit test failed")); target != "implement" {
		t.Fatalf("expected dynamic reject target 'implement', got %q", target)
	}

	// Respects ReworkCount cap (2).
	r.Nodes["implement"].ReworkCount = 2
	if target := e.autonomyDynamicRejectTarget(r, wf.Nodes[2], errors.New("unit test failed")); target != "" {
		t.Fatalf("expected empty target after rework cap reached, got %q", target)
	}
}
