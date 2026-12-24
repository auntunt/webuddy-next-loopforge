package domain

import (
	"slices"
	"strings"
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
	if !IsConsultationGoal("咨询：导出权限方案，不要修改代码，给出简要建议即可。", nil) {
		t.Fatal("consultation with negated mutation phrase should still be consultation")
	}

	// Read-only report goals (WTS-2 style) & negated mutation phrases.
	wts2Goal := "WTS-2：这是隔离只读验证，仅在当前关联的 Webuddy-team-sim-20261224-0618 worktree 中执行。请报告工作区绝对路径、Git 当前分支和 HEAD 短提交，列出根目录文件名，并摘要 README 前几段。不要读取 .env、密钥或个人数据；不要修改文件、运行服务、提交、推送或部署。完成后返回结果。"
	if !IsReadOnlyReportGoal(wts2Goal, nil) || !IsTextOnlyDeliveryGoal(wts2Goal, nil) {
		t.Fatal("WTS-2 explicit read-only goal should qualify as read-only text delivery")
	}
	if !IsReadOnlyReportGoal("列出根目录并摘要 README 前几段，不要修改任何文件。", nil) {
		t.Fatal("no-modification + report cue should qualify as read-only text delivery")
	}
	if !IsReadOnlyReportGoal("Read-only inspection: do not modify any files, report git branch and README summary.", nil) {
		t.Fatal("English read-only inspection should qualify")
	}

	// Negative controls: normal code-modification tasks or affirmative mutations after negation MUST NOT match.
	for _, neg := range []string{
		"修复登录接口空指针",
		"支持批量导出（仅导出已核验记录）",
		"不要修改旧文件，请新建 report.md",
		"不要改动业务代码，只修复登录 bug",
		"不要删除旧数据，修改导出脚本",
		"只读检查后顺便修复 README 错别字",
		"不要修改 config.yaml",
		"don't modify existing files, fix the login bug",
	} {
		if IsReadOnlyReportGoal(neg, nil) || IsTextOnlyDeliveryGoal(neg, nil) {
			t.Fatalf("must NOT classify non-readonly/mutating goal as text-only: %q", neg)
		}
	}
	if IsReadOnlyReportGoal(wts2Goal, []string{"report.md"}) {
		t.Fatal("goal with explicit expectedFiles must not be read-only text delivery")
	}

	// Substantive text answer check: rejects empty & bare no-changes stubs, allows real reports mentioning no-changes.
	for _, emptyOrStub := range []string{"", "   ", "No changes made.", "未作任何修改。", "The working tree is clean."} {
		if HasSubstantiveTextAnswer(emptyOrStub) {
			t.Fatalf("empty/bare stub must NOT be substantive text answer: %q", emptyOrStub)
		}
	}
	if !HasSubstantiveTextAnswer("建议按项目成员角色分级授权。") {
		t.Fatal("real consultation text answer should be substantive")
	}
	if !HasSubstantiveTextAnswer("## WTS-2 只读验证通过\n当前分支：Webuddy-team-sim-20261224-0618\nHEAD：164bf19\n工作区无变更（working tree is clean），未作任何修改。") {
		t.Fatal("substantive read-only report mentioning clean tree/no changes should pass")
	}

	// Frozen context envelope (exact WTS-3 production prompt with server "## 交付要求" boilerplate containing "实际改动文件").
	wts3FrozenPrompt := "# 协作议题：WTS-3：这是隔离只读验证，仅在当前关联的 Webuddy-team-sim-20261224\n\n" +
		"## 冻结上下文快照\n- 议题：ct_5d0dfafc\n- 项目：wexam-team-sim-20261224-0618\n- 基线分支：Webuddy-team-sim-20261224-0618\n\n" +
		"## 文档正文（已冻结 v1）\n" +
		"WTS-3：这是隔离只读验证，仅在当前关联的 Webuddy-team-sim-20261224-0618 worktree 中执行。请报告工作区绝对路径、Git 当前分支和 HEAD 短提交，列出根目录文件名，并摘要 README 前几段。不要读取 .env、密钥或个人数据；不要修改文件、运行服务、提交、推送或部署。完成后返回结果。\n\n" +
		"## 交付要求\n完成后请将实际改动文件、测试/验证证据及未决问题回写到同一议题。\n"
	if !IsReadOnlyReportGoal(wts3FrozenPrompt, nil) || !IsTextOnlyDeliveryGoal(wts3FrozenPrompt, nil) {
		t.Fatalf("frozen WTS-3 prompt with server delivery footer must qualify as read-only report; stripped=%q", StripCollabPromptBoilerplate(wts3FrozenPrompt))
	}

	// Frozen context envelope with an affirmative user mutation inside "## 本次追加指示" or "## 未解决意见与修改要求" MUST stay non-readonly!
	wts3MutatedFrozen := wts3FrozenPrompt + "\n## 未解决意见与修改要求\n- [alice] 补充：顺便修复 README 错别字\n"
	if IsReadOnlyReportGoal(wts3MutatedFrozen, nil) || IsTextOnlyDeliveryGoal(wts3MutatedFrozen, nil) {
		t.Fatal("frozen prompt with affirmative user mutation in follow-up section must NOT be read-only")
	}
	normalFrozenCode := "# 协作议题：修复登录空指针\n\n## 冻结上下文快照\n- 议题：ct_code\n\n## 文档正文（已冻结 v1）\n请修复登录接口空指针异常。\n\n## 交付要求\n完成后请将实际改动文件、测试/验证证据及未决问题回写到同一议题。\n"
	if IsReadOnlyReportGoal(normalFrozenCode, nil) || IsTextOnlyDeliveryGoal(normalFrozenCode, nil) {
		t.Fatal("normal coding frozen prompt must NOT be read-only")
	}

	// New headless delivery footer (both artifact & read-only) must also be stripped cleanly
	// so read-only vs artifact classification never drifts.
	wts3NewFrozen := "# 协作议题：WTS-3\n\n## 文档正文（已冻结 v1）\n只读核查当前分支与 HEAD，不要修改文件，完成后返回结果。\n\n## 交付要求\n" + CollabDeliveryFooterArtifact + "\n"
	if !IsReadOnlyReportGoal(wts3NewFrozen, nil) || !IsTextOnlyDeliveryGoal(wts3NewFrozen, nil) {
		t.Fatalf("new artifact delivery footer must be stripped for read-only classification; stripped=%q", StripCollabPromptBoilerplate(wts3NewFrozen))
	}
	wts3NewRO := "# 协作议题：WTS-3\n\n## 文档正文（已冻结 v1）\n只读核查当前分支与 HEAD，不要修改文件，完成后返回结果。\n\n## 交付要求\n" + CollabDeliveryFooterReadOnly + "\n"
	if !IsReadOnlyReportGoal(wts3NewRO, nil) || !IsTextOnlyDeliveryGoal(wts3NewRO, nil) {
		t.Fatalf("new read-only delivery footer must be stripped cleanly; stripped=%q", StripCollabPromptBoilerplate(wts3NewRO))
	}
	normalNewCode := "# 协作议题：修复登录空指针\n\n## 文档正文（已冻结 v1）\n请修复登录接口空指针异常。\n\n## 交付要求\n" + CollabDeliveryFooterArtifact + "\n"
	if IsReadOnlyReportGoal(normalNewCode, nil) || IsTextOnlyDeliveryGoal(normalNewCode, nil) {
		t.Fatal("normal coding prompt with new footer must NOT be read-only")
	}

	// Headless delivery prompt normalizer upgrades legacy server boilerplate, is idempotent,
	// and leaves plain user prompts untouched.
	normalized := NormalizeHeadlessDeliveryPrompt(normalFrozenCode)
	if !strings.Contains(normalized, CollabDeliveryFooterArtifact) || strings.Contains(normalized, "请将实际改动文件、测试/验证证据及未决问题回写到同一议题。") {
		t.Fatalf("expected legacy artifact footer upgraded, got %q", normalized)
	}
	if NormalizeHeadlessDeliveryPrompt(normalized) != normalized {
		t.Fatal("NormalizeHeadlessDeliveryPrompt must be idempotent")
	}
	if got := NormalizeHeadlessDeliveryPrompt("goal"); got != "goal" {
		t.Fatalf("plain user prompt must remain untouched, got %q", got)
	}
	drop := BuildCollabDropBundle(CollabTopic{ID: "ct-1", Title: "修复空指针", DocMarkdown: "修复登录空指针"}, nil, nil)
	if !strings.Contains(drop.PromptMarkdown, CollabDropFooterLine) {
		t.Fatalf("expected BuildCollabDropBundle to use updated headless footer, got %q", drop.PromptMarkdown)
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

	// E3b: Chinese comma, English comma, enumeration comma, "和", and newline bullet list.
	if got := ExtractExpectedOutputFiles("请生成 销售报表.csv，汇总表.csv", nil); !slices.Equal(got, []string{"销售报表.csv", "汇总表.csv"}) {
		t.Fatalf("E3b chinese comma got %v", got)
	}
	if got := ExtractExpectedOutputFiles("请生成 销售报表.csv，old.csv 仅供参考", nil); !slices.Equal(got, []string{"销售报表.csv"}) {
		t.Fatalf("E3b trailing reference must be excluded, got %v", got)
	}
	if got := ExtractExpectedOutputFiles("请生成 a.csv、b.csv 和 c.csv", nil); !slices.Equal(got, []string{"a.csv", "b.csv", "c.csv"}) {
		t.Fatalf("E3b multi sep got %v", got)
	}
	if got := ExtractExpectedOutputFiles("请生成：\n- a.csv\n- b.csv\n\n参考 note.csv", nil); !slices.Equal(got, []string{"a.csv", "b.csv"}) {
		t.Fatalf("E3b bullet list got %v", got)
	}

	// E3c: Quoted/book-titled filenames with internal spaces and embedded verbs.
	for _, txt := range []string{
		"请生成「销售 报表.csv」",
		"请生成《销售 报表.csv》",
		"请生成 `销售 报表.csv`",
		`请生成 "销售 报表.csv"`,
	} {
		if got := ExtractExpectedOutputFiles(txt, nil); !slices.Equal(got, []string{"销售 报表.csv"}) {
			t.Fatalf("E3c %q got %v", txt, got)
		}
	}

	// E3d: Filenames with year and embedded verb (spaced and adjacent).
	if got := ExtractExpectedOutputFiles("请生成 2026年新增客户.csv", nil); !slices.Equal(got, []string{"2026年新增客户.csv"}) {
		t.Fatalf("E3d spaced got %v", got)
	}
	if got := ExtractExpectedOutputFiles("请生成2026年新增客户.csv", nil); !slices.Equal(got, []string{"2026年新增客户.csv"}) {
		t.Fatalf("E3d adjacent got %v", got)
	}

	// E3e: Rename single file (Chinese and English).
	ren := ParseDeliverableDirective("只将 billing.csv 重命名为 income.csv", nil)
	if ren.ReplaceAll || !slices.Equal(ren.ReplacedFiles, []string{"billing.csv"}) || !slices.Equal(ren.ExpectedFiles, []string{"income.csv"}) {
		t.Fatalf("E3e directive unexpected: %+v", ren)
	}
	if got := ApplyDeliverableDirective([]string{"billing.csv"}, ren); !slices.Equal(got, []string{"income.csv"}) {
		t.Fatalf("E3e apply got %v", got)
	}
	renEn := ParseDeliverableDirective("rename billing.csv to income.csv", nil)
	if got := ApplyDeliverableDirective([]string{"billing.csv", "summary.csv"}, renEn); !slices.Equal(got, []string{"summary.csv", "income.csv"}) {
		t.Fatalf("E3e en apply got %v", got)
	}

	// E3f: Replace 1 of 2 retaining summary.csv (and implicit retention on targeted replace).
	part := ParseDeliverableDirective("把 billing.csv 替换为 income.json，明确保留 summary.csv", nil)
	if part.ReplaceAll || !slices.Equal(part.RetainedFiles, []string{"summary.csv"}) {
		t.Fatalf("E3f directive unexpected: %+v", part)
	}
	if got := ApplyDeliverableDirective([]string{"billing.csv", "summary.csv"}, part); !EqualDeliverableSets(got, []string{"income.json", "summary.csv"}) {
		t.Fatalf("E3f apply got %v", got)
	}
	partImpl := ParseDeliverableDirective("把 billing.csv 替换为 income.json", nil)
	if got := ApplyDeliverableDirective([]string{"billing.csv", "summary.csv"}, partImpl); !EqualDeliverableSets(got, []string{"income.json", "summary.csv"}) {
		t.Fatalf("E3f implicit retain got %v", got)
	}
}

func TestValidateDeliverables(t *testing.T) {
	base := DeliverableContract{ExpectedFiles: []string{"plain1.csv"}}
	pureDir := ParseDeliverableDirective("请改成 JSON，只接受 JSON，不再交付 CSV。", nil)
	cPure := ApplyDeliverableContract(base, pureDir, "follow_up", 2)
	if len(cPure.ExpectedFiles) != 0 || !slices.Equal(cPure.OnlyExts, []string{"json"}) || !slices.Equal(cPure.ForbiddenExts, []string{"csv"}) {
		t.Fatalf("unexpected pure contract: %+v", cPure)
	}
	// Only CSV updated -> blocked (missing JSON + violating CSV).
	_, viol, issues := ValidateDeliverables(cPure, []DeliverableFile{{Path: "plain1.csv", Change: "modified"}}, nil)
	if !slices.Equal(viol, []string{"plain1.csv"}) || len(issues) < 2 {
		t.Fatalf("expected csv violation + missing json, viol=%v issues=%v", viol, issues)
	}
	// Only source/test/config files -> no violation, still missing JSON deliverable.
	_, viol, issues = ValidateDeliverables(cPure, []DeliverableFile{
		{Path: "export.py", Change: "added"},
		{Path: "test_export.py", Change: "added"},
		{Path: "package.json", Change: "modified"},
		{Path: "README.md", Change: "modified"},
	}, nil)
	if len(viol) != 0 || len(issues) != 1 {
		t.Fatalf("expected only missing json issue, viol=%v issues=%v", viol, issues)
	}
	// JSON + source/test + deleted CSV + uploaded CSV input -> passes.
	miss, viol, issues := ValidateDeliverables(cPure, []DeliverableFile{
		{Path: "output.json", Change: "added"},
		{Path: "export.py", Change: "added"},
		{Path: "test_export.py", Change: "added"},
		{Path: "plain1.csv", Change: "deleted"},
		{Path: "raw.csv", Change: "added"},
	}, []string{".webuddy/topics/t/sources/raw.csv"})
	if len(miss) != 0 || len(viol) != 0 || len(issues) != 0 {
		t.Fatalf("expected pass, miss=%v viol=%v issues=%v", miss, viol, issues)
	}

	// Named replacement + updated forbidden CSV -> blocked.
	bothDir := ParseDeliverableDirective("交付物替换为 plainboth.json，只接受 JSON，不再交付 CSV。", nil)
	cBoth := ApplyDeliverableContract(DeliverableContract{ExpectedFiles: []string{"plainboth.csv"}}, bothDir, "follow_up", 2)
	miss, viol, issues = ValidateDeliverables(cBoth, []DeliverableFile{
		{Path: "plainboth.json", Change: "added"},
		{Path: "plainboth.csv", Change: "modified"},
	}, nil)
	if len(miss) != 0 || !slices.Equal(viol, []string{"plainboth.csv"}) || len(issues) == 0 {
		t.Fatalf("expected plainboth.csv violation, miss=%v viol=%v issues=%v", miss, viol, issues)
	}

	// Rename contract: deleted old file allowed, modified old file flagged.
	cRen := ApplyDeliverableContract(DeliverableContract{ExpectedFiles: []string{"billing.csv"}}, ParseDeliverableDirective("只将 billing.csv 重命名为 income.csv", nil), "follow_up", 2)
	miss, viol, issues = ValidateDeliverables(cRen, []DeliverableFile{
		{Path: "billing.csv", Change: "deleted"},
		{Path: "income.csv", Change: "added"},
	}, nil)
	if len(miss) != 0 || len(viol) != 0 || len(issues) != 0 {
		t.Fatalf("expected rename pass, miss=%v viol=%v issues=%v", miss, viol, issues)
	}
	miss, viol, _ = ValidateDeliverables(cRen, []DeliverableFile{{Path: "billing.csv", Change: "modified"}}, nil)
	if !slices.Equal(miss, []string{"income.csv"}) || !slices.Equal(viol, []string{"billing.csv"}) {
		t.Fatalf("expected rename violation, miss=%v viol=%v", miss, viol)
	}

	// Switching format back clears previous contradiction.
	cBack := ApplyDeliverableContract(cPure, ParseDeliverableDirective("改回 billing.csv，不再交付 JSON", nil), "follow_up", 3)
	if !slices.Equal(cBack.ExpectedFiles, []string{"billing.csv"}) || len(cBack.OnlyExts) != 0 || !slices.Equal(cBack.ForbiddenExts, []string{"json"}) {
		t.Fatalf("unexpected switch-back contract: %+v", cBack)
	}
	if !EqualDeliverableContracts(DeliverableContract{ExpectedFiles: []string{"a.csv", "./b.json"}}, DeliverableContract{ExpectedFiles: []string{"B.json", "a.csv"}, Source: "doc", ContextVersion: 5}) {
		t.Fatal("expected contracts with same rules to be equal")
	}
}

func TestDeliverableGluedCJKConjunctions(t *testing.T) {
	cases := []struct {
		name string
		text string
		want []string
	}{
		{"he_glued", "请生成销售报表.csv和汇总表.csv", []string{"销售报表.csv", "汇总表.csv"}},
		{"multi_conj", "请生成a.csv与b.csv及c.csv以及d.csv", []string{"a.csv", "b.csv", "c.csv", "d.csv"}},
		{"hejie_standalone", "请生成和解记录.csv", []string{"和解记录.csv"}},
		{"hejie_after_he", "请生成销售报表.csv和和解记录.csv", []string{"销售报表.csv", "和解记录.csv"}},
		{"hejie_after_dunhao", "请生成销售报表.csv、和解记录.csv", []string{"销售报表.csv", "和解记录.csv"}},
		{"quoted_then_he", "请生成「销售报表.csv」和汇总表.csv", []string{"销售报表.csv", "汇总表.csv"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := ParseDeliverableDirective(tc.text, nil)
			if !slices.Equal(d.ExpectedFiles, tc.want) {
				t.Fatalf("text=%q got=%v want=%v", tc.text, d.ExpectedFiles, tc.want)
			}
		})
	}
	cBoth := DeliverableContract{ExpectedFiles: ParseDeliverableDirective("请生成销售报表.csv和汇总表.csv", nil).ExpectedFiles}
	if miss, viol, _ := ValidateDeliverables(cBoth, []DeliverableFile{{Path: "销售报表.csv", Change: "added"}, {Path: "汇总表.csv", Change: "added"}}, nil); len(miss) != 0 || len(viol) != 0 {
		t.Fatalf("expected both files pass, miss=%v viol=%v", miss, viol)
	}
	if miss, _, _ := ValidateDeliverables(cBoth, []DeliverableFile{{Path: "销售报表.csv", Change: "added"}}, nil); !slices.Equal(miss, []string{"汇总表.csv"}) {
		t.Fatalf("expected missing 汇总表.csv, got %v", miss)
	}
	cHejie := DeliverableContract{ExpectedFiles: ParseDeliverableDirective("请生成和解记录.csv", nil).ExpectedFiles}
	if miss, _, _ := ValidateDeliverables(cHejie, []DeliverableFile{{Path: "解记录.csv", Change: "added"}}, nil); !slices.Equal(miss, []string{"和解记录.csv"}) {
		t.Fatalf("expected missing 和解记录.csv when short name given, got %v", miss)
	}
}
