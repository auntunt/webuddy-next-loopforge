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
