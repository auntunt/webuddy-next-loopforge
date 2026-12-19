package domain

import (
	"slices"
	"testing"
)

func TestDeliverableParserIgnoresVerbsInsideBranchNames(t *testing.T) {
	branches := []string{
		"monthly-export",
		"monthly-orders",
		"v2-dev",
		"monthly-export-2027",
		"feature/create-order",
	}
	for _, br := range branches {
		goal := "月度订单处理\n导出订单 CSV，按当前团队规则筛选。本次必须读取 " + br + " 分支上的 rows.json。请勿使用其他分支的数据。"
		got := ExtractExpectedOutputFiles(goal, nil)
		if slices.Contains(got, "rows.json") {
			t.Fatalf("branch %q: input rows.json should not be extracted as output deliverable, got %v", br, got)
		}
	}

	// Positive control: reading rows.json from monthly-export AND exporting result.csv extracts ONLY result.csv.
	combo := "请从 monthly-export 分支读取 rows.json，筛选后导出 result.csv。"
	gotCombo := ExtractExpectedOutputFiles(combo, nil)
	if !slices.Equal(gotCombo, []string{"result.csv"}) {
		t.Fatalf("expected [result.csv] only, got %v", gotCombo)
	}

	// Standalone English verbs with whitespace boundaries still extract expected outputs.
	en := "Read rows.json from feature/create-order branch and export summary.csv."
	gotEn := ExtractExpectedOutputFiles(en, nil)
	if !slices.Equal(gotEn, []string{"summary.csv"}) {
		t.Fatalf("expected [summary.csv] only, got %v", gotEn)
	}
}
