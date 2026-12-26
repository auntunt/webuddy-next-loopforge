package codereview_test

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"agentflow/internal/codereview"
	"agentflow/internal/domain"
	"agentflow/internal/repo"
)

func TestTMHADEHighRiskPathsIntegration(t *testing.T) {
	repoDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(repoDir, ".webuddy"), 0o755); err != nil {
		t.Fatal(err)
	}
	adeYAML := `version: 1
preview:
  runtime: "node"
  command: "node server/index.js"
  port: 3000
high_risk_paths:
  - "server/security*"
  - "core/ledger/**"
`
	if err := os.WriteFile(filepath.Join(repoDir, ".webuddy", "ade.yaml"), []byte(adeYAML), 0o644); err != nil {
		t.Fatal(err)
	}

	t.Run("non_matching_custom_path_stays_normal_and_fast_track", func(t *testing.T) {
		diff := "diff --git a/ui/label.js b/ui/label.js\n+++ b/ui/label.js\n@@ -1 +1 @@\n+const ok = 1;\n"
		rep := codereview.BuildTMHCodeMapWithADE(context.Background(), nil, repoDir, diff, nil)
		if rep.RiskTier != "normal" || rep.CodeReviewRiskTier != "FAST_TRACK" {
			t.Fatalf("expected normal/FAST_TRACK for non-high-risk change, got %+v", rep)
		}
		if len(rep.HighRiskHits) != 0 || len(rep.BlindSpots) != 0 {
			t.Fatalf("expected zero hits/blindspots, got %+v", rep)
		}
	})

	t.Run("matching_custom_high_risk_path_escalates_tier_and_emits_blindspot", func(t *testing.T) {
		diff := "diff --git a/core/ledger/calc.go b/core/ledger/calc.go\n+++ b/core/ledger/calc.go\n@@ -1 +1 @@\n+func sum(a, b int) int { return a + b }\n"
		rep := codereview.BuildTMHCodeMapWithADE(context.Background(), nil, repoDir, diff, nil)
		if rep.RiskTier != "high" || rep.CodeReviewRiskTier != "RED_LINE" {
			t.Fatalf("expected high/RED_LINE escalation, got %+v", rep)
		}
		if !reflect.DeepEqual(rep.HighRiskHits, []string{"core/ledger/calc.go"}) {
			t.Fatalf("expected HighRiskHits=[core/ledger/calc.go], got %+v", rep.HighRiskHits)
		}
		if len(rep.BlindSpots) != 1 || rep.BlindSpots[0].Kind != "high_risk_path" || rep.BlindSpots[0].Status != "unacknowledged" {
			t.Fatalf("expected mandatory unacknowledged high_risk_path blindspot, got %+v", rep.BlindSpots)
		}
	})

	t.Run("deterministic_across_invocations_and_wired_into_CreateReview", func(t *testing.T) {
		diff := "diff --git a/server/security.js b/server/security.js\n+++ b/server/security.js\n@@ -1 +1 @@\n+exports.ok = true;\n"
		rep1 := codereview.BuildTMHCodeMapWithADE(context.Background(), nil, repoDir, diff, nil)
		rep2 := codereview.BuildTMHCodeMapWithADE(context.Background(), nil, repoDir, diff, nil)
		if !reflect.DeepEqual(rep1.HighRiskHits, rep2.HighRiskHits) || !reflect.DeepEqual(rep1.BlindSpots, rep2.BlindSpots) {
			t.Fatalf("expected deterministic output: %+v vs %+v", rep1, rep2)
		}

		store, err := repo.OpenTest()
		if err != nil {
			t.Fatal(err)
		}
		defer store.Close()
		svc := codereview.NewService(store, func() string { return "rev-ade-hr-1" })
		rec, err := svc.CreateReview(context.Background(), codereview.CreateReviewInput{
			ProjectID: "proj-ade",
			RepoPath:  repoDir,
			Diff:      diff,
		}, "alice")
		if err != nil {
			t.Fatal(err)
		}
		if rec.RiskTier != "RED_LINE" {
			t.Fatalf("expected CreateReview RiskTier=RED_LINE for ade.yaml high_risk_paths hit, got %q", rec.RiskTier)
		}
		if len(rec.BlindSpots) == 0 || rec.BlindSpots[0].Kind != "high_risk_path" {
			t.Fatalf("expected mandatory high_risk_path BlindSpot in CreateReview, got %+v", rec.BlindSpots)
		}

		// Acknowledgement survives re-detection via DetectBlindSpots
		rec.BlindSpots[0].Status = "acknowledged"
		rec.BlindSpots[0].AckedBy = "bob"
		re := codereview.DetectBlindSpots(rec, diff)
		if len(re) == 0 || re[0].Status != "acknowledged" {
			t.Fatalf("expected high_risk_path acknowledgement preserved, got %+v", re)
		}
	})

	t.Run("invalid_ade_yaml_symlink_escalates_and_blocks_fast_track", func(t *testing.T) {
		badRepo := t.TempDir()
		outside := filepath.Join(t.TempDir(), "outside.yaml")
		_ = os.WriteFile(outside, []byte("version: 1\npreview:\n  runtime: static\n"), 0o644)
		_ = os.MkdirAll(filepath.Join(badRepo, ".webuddy"), 0o755)
		_ = os.Symlink(outside, filepath.Join(badRepo, ".webuddy", "ade.yaml"))

		diff := "diff --git a/ui/a.js b/ui/a.js\n+++ b/ui/a.js\n@@ -1 +1 @@\n+const a = 1;\n"
		rep := codereview.BuildTMHCodeMapWithADE(context.Background(), nil, badRepo, diff, nil)
		if rep.RiskTier != "high" || rep.CodeReviewRiskTier != "RED_LINE" || rep.ContractError == "" {
			t.Fatalf("expected invalid ade.yaml symlink to escalate to high/RED_LINE, got %+v", rep)
		}
		if len(rep.BlindSpots) == 0 || rep.BlindSpots[0].Kind != "high_risk_path" {
			t.Fatalf("expected mandatory blindspot for invalid ade.yaml, got %+v", rep.BlindSpots)
		}
		_ = domain.CodeReviewRecord{}
	})
}
