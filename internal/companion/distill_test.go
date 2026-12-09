package companion

import (
	"testing"
)

func TestAnalyzeDistillationAndPersistence(t *testing.T) {
	t.Setenv("WEBUDDY_COMPANION_HOME", t.TempDir())
	t.Setenv("WEBUDDY_COMPANION_DISABLE_KEYRING", "1")

	summary := HarvestSummary{
		Counts: map[string]int{"claude": 1, "codex": 1, "cursor": 0, "workbuddy": 0, "companion": 0},
		Sessions: []HarvestedSession{
			{
				ID:     "claude:s1",
				Source: "claude",
				Messages: []HarvestedMessage{
					{Text: "不要再直接修改 webuddy-v2 主分支，所有实验必须在独立 worktree 进行。"},
					{Text: "模块化架构一定要把核心引擎和外部 UI 边界拆分清楚。"},
				},
			},
			{
				ID:     "codex:s2",
				Source: "codex",
				Messages: []HarvestedMessage{
					{Text: "不要再直接修改 webuddy-v2 主分支，所有实验必须在独立 worktree 进行"},
					{Text: "编码风格保持轻量简洁，必须给新函数补充清晰注释。"},
				},
			},
		},
	}

	// Save one approved atom in tooling dimension.
	savedAtom, err := UpsertTasteAtom(TasteAtom{
		Dimension:  "tooling",
		Title:      "用 xterm 多分屏管理本地 TUI",
		Rule:       "通过 Control Deck 多分屏直接驱动本地 TUI 并内嵌 .webuddy/context.md。",
		SourceTool: "manual",
		Status:     "approved",
	})
	if err != nil {
		t.Fatalf("UpsertTasteAtom: %v", err)
	}
	saved, err := LoadTasteStore()
	if err != nil || len(saved) != 1 || saved[0].ID != savedAtom.ID {
		t.Fatalf("LoadTasteStore unexpected: %+v err=%v", saved, err)
	}

	remoteKB := []SharedKBItem{
		{ID: "kb1", Title: "团队交付验收 SOP", Summary: "PR 提交前需通过审查与回归测试"},
	}

	rep := AnalyzeDistillation(summary, remoteKB, saved)
	if len(rep.Dimensions) != 6 {
		t.Fatalf("expected 6 dimensions, got %d", len(rep.Dimensions))
	}
	if len(rep.Atoms) < 3 {
		t.Fatalf("expected at least 3 atoms extracted + saved, got %d", len(rep.Atoms))
	}
	if len(rep.Nodes) < 7 || len(rep.Edges) < 6 {
		t.Fatalf("expected graph topology populated, nodes=%d edges=%d", len(rep.Nodes), len(rep.Edges))
	}

	// Verify repeated rule deduplicated with frequency == 2.
	foundDup := false
	for _, a := range rep.Atoms {
		if a.Frequency >= 2 {
			foundDup = true
			break
		}
	}
	if !foundDup {
		t.Fatalf("expected deduplicated repeated directive to have Frequency >= 2: %+v", rep.Atoms)
	}

	// domain_rule has neither saved atoms nor remote KB items, so blindSpotAdvice should mention it.
	if len(rep.BlindSpotAdvice) == 0 {
		t.Fatal("expected at least one blindSpotAdvice for uncovered dimensions")
	}
}
