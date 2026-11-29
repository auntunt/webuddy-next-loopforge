package codereview

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAnnotateDiffWithHeadLinesAndTMHContextFilter(t *testing.T) {
	diff := "diff --git a/order.go b/order.go\n--- a/order.go\n+++ b/order.go\n@@ -10,2 +10,3 @@\n func pay() {\n+  amount = -1\n   return\n"
	ann := AnnotateDiffWithHeadLines(diff)
	if !strings.Contains(ann, "[L11] +  amount = -1") {
		t.Fatalf("expected [L11] annotation on added line, got:\n%s", ann)
	}

	repoDir := t.TempDir()
	scDir := filepath.Join(repoDir, ".tmh", "statecharts")
	_ = os.MkdirAll(scDir, 0o755)
	// Write one synthesized chart (MUST be ignored!) and one confirmed chart (MUST be included!)
	_ = os.WriteFile(filepath.Join(scDir, "fake.json"), []byte(`{"domain":"order","status":"待确认","fact_level":"synthesized","rules":[{"text":"FAKE_RULE","where":"order.go:1"}]}`), 0o644)
	_ = os.WriteFile(filepath.Join(scDir, "real.json"), []byte(`{"domain":"order","status":"已确认","fact_level":"human_confirmed","rules":[{"text":"已审批单据禁止改金额","where":"order.go:10"}]}`), 0o644)

	ctxStr, used := LoadTMHReviewContext(repoDir, diff)
	if !used {
		t.Fatalf("expected TMH context to be loaded")
	}
	if strings.Contains(ctxStr, "FAKE_RULE") {
		t.Fatalf("synthesized rule must NOT be injected: %s", ctxStr)
	}
	if !strings.Contains(ctxStr, "已审批单据禁止改金额") {
		t.Fatalf("confirmed rule should be injected: %s", ctxStr)
	}

	delta := ComputeMultiRoundDelta(
		[]string{"order.go:11 金额未校验非负", "auth.go:20 缺少鉴权"},
		[]string{"auth.go:20 缺少鉴权", "pay.go:45 重复扣款"},
	)
	if len(delta.FixedItems) != 1 || len(delta.PersistedItems) != 1 || len(delta.NewItems) != 1 {
		t.Fatalf("unexpected delta: %+v", delta)
	}
}

func TestAnalyzeBaseHeadGuardDeltaAndCrossBatchSynthesis(t *testing.T) {
	diff := strings.Join([]string{
		"diff --git a/internal/httpapi/orders.go b/internal/httpapi/orders.go",
		"--- a/internal/httpapi/orders.go",
		"+++ b/internal/httpapi/orders.go",
		"@@ -40,6 +40,3 @@ func deleteOrder(c *gin.Context) {",
		"-  if !h.requireProjectWriter(c, pid) {",
		"-    return",
		"-  }",
		"   db.Delete(orderID)",
	}, "\n")
	alerts := AnalyzeBaseHeadGuardDelta(diff)
	if len(alerts) == 0 || !strings.Contains(alerts[0], "鉴权/租户校验") || !strings.Contains(alerts[0], "base:L40") {
		t.Fatalf("expected Base vs Head guard-removal alert with base:L40, got: %+v", alerts)
	}

	// Privilege downgrade (requireProjectWriter -> requireProjectReader) must be flagged!
	downgradeDiff := "diff --git a/api.go b/api.go\n@@ -10,2 +10,2 @@\n-  if !h.requireProjectWriter(c, pid) { return }\n+  if !h.requireProjectReader(c, pid) { return }\n"
	dgAlerts := AnalyzeBaseHeadGuardDelta(downgradeDiff)
	if len(dgAlerts) == 0 || !strings.Contains(dgAlerts[0], "权限降级告警") {
		t.Fatalf("expected privilege downgrade alert, got: %+v", dgAlerts)
	}

	prompt := BuildCrossBatchSynthesisPrompt("大重构审查", "", []string{"internal/httpapi/orders.go", "internal/repo/orders.go"}, []string{"orders.go:40 缺少鉴权"}, nil, alerts)
	if !strings.Contains(prompt, "跨文件事务") || !strings.Contains(prompt, "Base vs Head 基线守卫变更信号") {
		t.Fatalf("expected cross-batch synthesis prompt to include baseline signals and cross-file instructions, got:\n%s", prompt)
	}
}
