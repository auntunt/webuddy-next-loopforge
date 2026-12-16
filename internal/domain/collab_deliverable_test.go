package domain

import (
	"slices"
	"testing"
)

func TestExtractExpectedOutputFiles(t *testing.T) {
	cases := []struct {
		name    string
		text    string
		exclude []string
		want    []string
	}{
		{"backticked csv", "请新建 `result.csv` 导出全部记录。", nil, []string{"result.csv"}},
		{"cjk adjacent", "必须产生result.xlsx并保留表头", nil, []string{"result.xlsx"}},
		{"skips input source", "从 rows.json 导出到 result.csv", nil, []string{"result.csv"}},
		{"excludes uploaded source", "请生成 input.csv 和 output.csv", []string{".webuddy/topics/t/sources/input.csv"}, []string{"output.csv"}},
		{"short input then output", "从 a.csv 生成 b.csv", nil, []string{"b.csv"}},
		{"output then reference", "请生成 result.csv，参考 old.csv", nil, []string{"result.csv"}},
		{"chinese spaced", "请新建 销售报表.csv", nil, []string{"销售报表.csv"}},
		{"chinese adjacent", "请新建销售报表.csv并保留表头", nil, []string{"销售报表.csv"}},
		{"chinese mixed digits", "请新建 月报2026.csv", nil, []string{"月报2026.csv"}},
		{"chinese mixed adjacent", "必须生成月报2026.csv", nil, []string{"月报2026.csv"}},
		{"chinese backticked", "请生成 `销售报表.csv`", nil, []string{"销售报表.csv"}},
		{"chinese input then output", "从月报2025.csv生成月报2026.csv", nil, []string{"月报2026.csv"}},
		{"relative subdir", "请新建 reports/export.csv", nil, []string{"reports/export.csv"}},
		{"relative subdir chinese", "请导出到 reports/月报2026.csv", nil, []string{"reports/月报2026.csv"}},
		{"replace inside doc", "原计划生成 billing.csv。现改为 billing.json，不再交付 CSV。", nil, []string{"billing.json"}},
		{"replace pair", "请把 billing.csv 替换为 billing.json", nil, []string{"billing.json"}},
		{"skips urls and doc.md", "参考 https://example.com/a.csv 并更新 doc.md 后生成 report.md", nil, []string{"report.md"}},
		{"no filename", "支持批量导出（仅导出已核验记录）", nil, nil},
		{"english create", "Create summary.json from input.json", nil, []string{"summary.json"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ExtractExpectedOutputFiles(tc.text, tc.exclude)
			if !slices.Equal(got, tc.want) {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
		})
	}
}

func TestConsultationAndNoChangesHelpers(t *testing.T) {
	if !LooksLikeNoChangesOutput("No changes made.") {
		t.Fatal("expected No changes made to match")
	}
	if !LooksLikeNoChangesOutput("未作任何修改") {
		t.Fatal("expected 未作任何修改 to match")
	}
	if LooksLikeNoChangesOutput("已生成 result.csv") {
		t.Fatal("unexpected match")
	}
	if !IsConsultationGoal("咨询：导出权限方案\n请问如何规划项目导出权限方案？给出简要建议即可。", nil) {
		t.Fatal("expected consultation goal to match")
	}
	if IsConsultationGoal("请新建 result.csv", []string{"result.csv"}) {
		t.Fatal("file creation task must not be consultation")
	}
	if IsConsultationGoal("咨询：导出权限方案，请新建 policy.md", nil) {
		t.Fatal("explicit create verb must not be consultation")
	}
}

func TestDeliverableMatchingAndDirectives(t *testing.T) {
	if MatchDeliverableFile("reports/export.csv", "scratch/export.csv") {
		t.Fatal("subdir mismatch must not match by basename")
	}
	if MatchDeliverableFile("reports/export.csv", "export.csv") {
		t.Fatal("subdir requirement must not match root file")
	}
	if !MatchDeliverableFile("reports/export.csv", "./reports/export.csv") {
		t.Fatal("normalized subdir should match")
	}
	if !MatchDeliverableFile("sales.csv", "out/sales.csv") {
		t.Fatal("basename-only target should allow subdir match")
	}
	if !MatchDeliverableFile("月报2026.csv", "月报2026.csv") {
		t.Fatal("unicode filename should match")
	}
	if MatchDeliverableFile("2026.csv", "月报2026.csv") {
		t.Fatal("suffix substring must not match")
	}
	if got := FindMissingDeliverableFiles([]string{"reports/export.csv", "月报2026.csv"}, []string{"scratch/export.csv", "月报2026.csv"}); !slices.Equal(got, []string{"reports/export.csv"}) {
		t.Fatalf("missing got %v", got)
	}

	d := ParseDeliverableDirective("交付物替换为 billing.json，只接受 JSON 文件，不再交付 CSV", nil)
	if !d.Replace || d.Conflict != "" || !slices.Equal(d.ExpectedFiles, []string{"billing.json"}) {
		t.Fatalf("unexpected directive: %+v", d)
	}
	next := ApplyDeliverableDirective([]string{"billing.csv"}, d)
	if !slices.Equal(next, []string{"billing.json"}) {
		t.Fatalf("expected [billing.json], got %v", next)
	}
	if !VerifyCmdReferencesObsoleteTarget("test -s billing.csv", []string{"billing.csv"}, next, d) {
		t.Fatal("expected obsolete verifyCmd to be flagged")
	}
	if VerifyCmdReferencesObsoleteTarget("test -s billing.json", []string{"billing.csv"}, next, d) {
		t.Fatal("updated verifyCmd must not be flagged obsolete")
	}
	if VerifyCmdReferencesObsoleteTarget("go test ./...", []string{"billing.csv"}, next, d) {
		t.Fatal("generic test verifyCmd must not be flagged obsolete")
	}

	add := ParseDeliverableDirective("同时补充 summary.csv", nil)
	if got := ApplyDeliverableDirective([]string{"billing.csv"}, add); !slices.Equal(got, []string{"billing.csv", "summary.csv"}) {
		t.Fatalf("expected append, got %v", got)
	}

	conflict := ParseDeliverableDirective("必须交付 billing.json，只接受 CSV", nil)
	if conflict.Conflict == "" {
		t.Fatal("expected contradiction conflict")
	}
	if EqualDeliverableSets([]string{"result.csv"}, []string{"result.xlsx"}) {
		t.Fatal("expected unequal sets")
	}
	if !EqualDeliverableSets([]string{"./reports/A.csv"}, []string{"reports/a.csv"}) {
		t.Fatal("expected equal sets")
	}
	if !slices.Equal(ExtractExplicitFormatIntents("导出 CSV 与 Excel 报表"), []string{"csv", "xlsx"}) {
		t.Fatalf("unexpected format intents: %v", ExtractExplicitFormatIntents("导出 CSV 与 Excel 报表"))
	}
}
