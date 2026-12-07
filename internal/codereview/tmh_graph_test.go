package codereview_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"agentflow/internal/codereview"
	"agentflow/internal/domain"
	"agentflow/internal/repo"
)

type stubTMHGraphProvider struct {
	scanCalls   int
	impactCalls int
	chainCalls  int
}

func (p *stubTMHGraphProvider) Scan(_ context.Context, _ string) (json.RawMessage, error) {
	p.scanCalls++
	return json.RawMessage(`{"ok":true}`), nil
}

func (p *stubTMHGraphProvider) Impact(_ context.Context, _ string, target string, _ int) (json.RawMessage, error) {
	p.impactCalls++
	if strings.Contains(target, "auth.go") {
		return json.RawMessage(`{
			"codeImpact": {
				"tables_used": ["sessions", "users"],
				"referenced_by": [
					{"file": "internal/httpapi/server.go", "level": 1, "via": ["RequireAuth"], "lines": [108, 224]},
					{"file": "internal/httpapi/codereview.go", "level": 2, "via": ["actor"], "lines": [46]}
				],
				"entrypoints_in_referrers": [
					{"kind": "endpoint", "method": "POST", "path": "/api/codereview/reviews", "file": "internal/httpapi/server.go", "line": 700}
				],
				"jobs_in_referrers": [
					{"name": "sessionCleanupJob", "file": "internal/jobs/cleanup.go", "line": 31}
				]
			},
			"affectedDomains": [{"domain": "认证鉴权", "flowCount": 2}],
			"affectedFlows": [
				{"name": "用户会话校验", "domain": "认证鉴权", "trigger": "POST /api/login", "file": "internal/auth/auth.go", "line": 12, "tables": ["sessions"]}
			],
			"affectedTables": [{"name": "audit_logs"}]
		}`), nil
	}
	return json.RawMessage(`{"codeImpact":{},"affectedDomains":[],"affectedFlows":[],"affectedTables":[]}`), nil
}

func (p *stubTMHGraphProvider) Chain(_ context.Context, _ string, _ string, _ int) (json.RawMessage, error) {
	p.chainCalls++
	return json.RawMessage(`{"chain":{"flows":[]}}`), nil
}

func (p *stubTMHGraphProvider) Statecharts(_ context.Context, _ string) (json.RawMessage, error) {
	return json.RawMessage(`{}`), nil
}

func TestBuildTMHCodeMapExtractsCallersEntrypointsFlowsAndStats(t *testing.T) {
	repoDir := t.TempDir()
	scDir := filepath.Join(repoDir, ".tmh", "statecharts")
	if err := os.MkdirAll(scDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(scDir, "auth.json"), []byte(`{"title":"Auth","domain":"认证鉴权","status":"已确认","fact_level":"confirmed","rules":[{"text":"未登录必须返回401","where":"auth.go:22"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(scDir, "fake.json"), []byte(`{"title":"Fake","domain":"认证鉴权","status":"已确认","fact_level":"synthesized","rules":[{"text":"fake rule","where":"fake.go:1"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}

	diff := "diff --git a/internal/auth/auth.go b/internal/auth/auth.go\n--- a/internal/auth/auth.go\n+++ b/internal/auth/auth.go\n@@ -1,2 +1,3 @@\n+func RequireAuth() bool { return true }\n"
	prov := &stubTMHGraphProvider{}
	cm := codereview.BuildTMHCodeMap(context.Background(), prov, repoDir, diff)
	if cm == nil || !cm.Available {
		t.Fatalf("expected available CodeMap, got %+v", cm)
	}
	if !cm.Scanned || prov.scanCalls != 1 {
		t.Fatalf("expected initial Scan when graph.db missing, got scanned=%v calls=%d", cm.Scanned, prov.scanCalls)
	}
	if cm.Stats.UpstreamFiles != 2 || cm.Stats.AffectedEntrypoints != 2 || cm.Stats.TouchedTables != 3 || cm.Stats.AffectedFlows != 1 {
		t.Fatalf("unexpected stats: %+v", cm.Stats)
	}
	if len(cm.Files) != 1 || cm.Files[0].Domain != "认证鉴权" || len(cm.Files[0].ReferencedBy) != 2 {
		t.Fatalf("unexpected file impacts: %+v", cm.Files)
	}
	if len(cm.Statecharts) != 1 || strings.Contains(cm.Statecharts[0].Rule, "fake") {
		t.Fatalf("expected only non-synthesized statechart, got %+v", cm.Statecharts)
	}
	promptBlock := codereview.FormatTMHCodeMapForPrompt(cm)
	if !strings.Contains(promptBlock, "internal/httpapi/server.go:L108") || !strings.Contains(promptBlock, "POST /api/codereview/reviews") {
		t.Fatalf("unexpected formatted prompt block:\n%s", promptBlock)
	}
}

func TestParseBatchDiagnosisExtractsLastBalancedJSON(t *testing.T) {
	raw := "先检查这段代码：{foo: not-json}\n\n" +
		"参考上下文示例：\n```json\n{\"hello\":\"world\"}\n```\n\n" +
		"最终结构化审查结论如下（注意大括号 {} 在说明文本中不应干扰解析）：\n" +
		"```json\n" +
		"{\n" +
		"  \"verdict\": \"pass\",\n" +
		"  \"blocking\": [],\n" +
		"  \"advisory\": [\"internal/auth/auth.go:10 建议补充边界单测\"],\n" +
		"  \"ac\": [{\"id\": \"AC-1\", \"result\": \"pass\", \"evidence\": \"auth.go:10\"}],\n" +
		"  \"scope\": {\"invariants\": [\"保留原有鉴权检查\"]},\n" +
		"  \"evidence\": \"已核对鉴权逻辑 {ok}\"\n" +
		"}\n" +
		"```\n确认完毕。"

	diag, err := codereview.ParseBatchDiagnosis(raw)
	if err != nil {
		t.Fatalf("ParseBatchDiagnosis failed: %v", err)
	}
	if diag.Verdict != "pass" || len(diag.Advisory) != 1 || diag.Evidence != "已核对鉴权逻辑 {ok}" {
		t.Fatalf("unexpected diagnosis: %+v", diag)
	}
}

type retryAndSynthDiagnoser struct {
	mu          sync.Mutex
	batchCalls  int
	synthCalled bool
}

func (d *retryAndSynthDiagnoser) DiagnoseBatch(_ context.Context, _ codereview.BatchRequest) (codereview.BatchDiagnosis, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.batchCalls++
	if d.batchCalls == 1 {
		return codereview.BatchDiagnosis{Verdict: "unknown", Text: "正在分析中，忘记输出 JSON"}, fmt.Errorf("no valid diagnosis JSON found")
	}
	return codereview.BatchDiagnosis{
		Verdict:  "pass",
		Advisory: []string{"internal/auth/auth.go:12 可补充日志字段"},
		Scope:    domain.CodeReviewScope{Invariants: []string{"保留 401 拒绝路径"}},
		Evidence: "auth.go:12 已核验通过",
	}, nil
}

func (d *retryAndSynthDiagnoser) Synthesize(_ context.Context, _ codereview.BatchRequest) (string, error) {
	d.mu.Lock()
	d.synthCalled = true
	d.mu.Unlock()
	return "```json\n" + `{
		"executiveSummary": "本次调整了认证拦截守卫并联动 2 个上游 HTTP 入口，鉴权红线保持完整。",
		"featureGroups": [{
			"name": "登录与会话鉴权",
			"summary": "更新 RequireAuth 逻辑，波及 server.go 与 codereview.go",
			"risk": "high",
			"files": ["internal/auth/auth.go"],
			"entrypoints": ["POST /api/codereview/reviews"],
			"tables": ["sessions"],
			"humanCheckpoints": ["确认未登录请求仍返回 401"]
		}],
		"readingOrder": [{"step": 1, "file": "internal/auth/auth.go", "line": 1, "role": "认证鉴权", "reason": "被 2 个上游引用且影响登录入口"}],
		"keyRisks": [],
		"verifiedGuards": ["保留 401 拒绝路径"]
	}` + "\n```", nil
}

func TestRunAutomatedReviewRetriesInvalidJSONAndPopulatesGuidance(t *testing.T) {
	store, err := repo.OpenTest()
	if err != nil {
		t.Fatalf("OpenTest: %v", err)
	}
	defer store.Close()

	repoDir := t.TempDir()
	svc := codereview.NewService(store, func() string { return "rev-30-test" })
	prov := &stubTMHGraphProvider{}
	svc.SetGraphProvider(prov)

	diag := &retryAndSynthDiagnoser{}
	diff := "diff --git a/internal/auth/auth.go b/internal/auth/auth.go\n--- a/internal/auth/auth.go\n+++ b/internal/auth/auth.go\n@@ -1,2 +1,3 @@\n+func RequireAuth() bool { return true }\n"
	rec, err := svc.RunAutomatedReview(context.Background(), codereview.RunAutomatedReviewInput{
		ProjectID: "proj-3",
		Title:     "Review 3.0 联动验证",
		RepoPath:  repoDir,
		Diff:      diff,
		Writer:    "developer",
		Reviewer:  "codex",
	}, "tester", diag)
	if err != nil {
		t.Fatalf("RunAutomatedReview: %v", err)
	}
	if diag.batchCalls != 2 {
		t.Fatalf("expected 1 automatic JSON-format retry (2 total calls), got %d", diag.batchCalls)
	}
	if !diag.synthCalled {
		t.Fatal("expected SynthesisRunner.Synthesize to be invoked")
	}
	if rec.Verdict != "pass" || !rec.Complete {
		t.Fatalf("expected complete pass after JSON retry, got verdict=%s complete=%v uncovered=%v", rec.Verdict, rec.Complete, rec.Uncovered)
	}
	if rec.CodeMap == nil || !rec.CodeMap.Available || !rec.TMHContextUsed {
		t.Fatalf("expected TMH CodeMap populated, got %+v", rec.CodeMap)
	}
	if rec.Guidance == nil || rec.Guidance.Source != "tmh+llm" || len(rec.Guidance.FeatureGroups) != 1 || len(rec.Guidance.ReadingOrder) != 1 {
		t.Fatalf("expected tmh+llm guidance populated, got %+v", rec.Guidance)
	}
}

func TestBuildFallbackGuidanceDeterministicWithoutLLM(t *testing.T) {
	rec := domain.CodeReviewRecord{
		Reviewer:    "codex",
		Verdict:     "fail",
		Blocking:    []string{"internal/auth/auth.go:18 缺少租户隔离校验"},
		DiffPreview: "diff --git a/internal/auth/auth.go b/internal/auth/auth.go\n--- a/internal/auth/auth.go\n+++ b/internal/auth/auth.go\n@@ -1 +1 @@\n+x\n",
	}
	cm := &domain.CodeReviewCodeMap{
		Available: true,
		Files: []domain.CodeReviewFileImpact{
			{
				File:   "internal/auth/auth.go",
				Domain: "认证鉴权",
				Tables: []string{"users"},
				ReferencedBy: []domain.CodeReviewCaller{
					{File: "internal/httpapi/server.go", Level: 1, Lines: []int{42}},
				},
			},
		},
		Stats: domain.CodeReviewImpactStats{ChangedFiles: 1, UpstreamFiles: 1, TouchedTables: 1},
	}
	g := codereview.BuildFallbackGuidance(rec, cm, nil)
	if g == nil || g.Source != "tmh_only" {
		t.Fatalf("expected tmh_only fallback guidance, got %+v", g)
	}
	if len(g.FeatureGroups) != 1 || g.FeatureGroups[0].Risk != "high" {
		t.Fatalf("expected high-risk feature group, got %+v", g.FeatureGroups)
	}
	if len(g.ReadingOrder) != 1 || g.ReadingOrder[0].File != "internal/auth/auth.go" {
		t.Fatalf("unexpected reading order: %+v", g.ReadingOrder)
	}
}

type noiseFilterTMHProvider struct {
	targets []string
}

func (p *noiseFilterTMHProvider) Scan(_ context.Context, _ string) (json.RawMessage, error) {
	return json.RawMessage(`{"ok":true}`), nil
}

func (p *noiseFilterTMHProvider) Impact(_ context.Context, _ string, target string, _ int) (json.RawMessage, error) {
	p.targets = append(p.targets, target)
	if strings.Contains(target, "cmd/wecollect/main.go") {
		return json.RawMessage(`{
			"codeImpact": {
				"referenced_by": [
					{"file": "integration/wemanage/receiver.patch", "level": 1, "via": ["ScanCatalog"], "lines": [10]},
					{"file": "internal/localsessions/noise.go", "level": 1, "via": ["main", "index", "message"], "lines": [20]},
					{"file": "internal/localsessions/catalog.go", "level": 1, "via": ["ScanCatalog", "main"], "lines": [44]}
				]
			},
			"affectedDomains": [{"domain": "会话检索", "flowCount": 1}]
		}`), nil
	}
	return json.RawMessage(`{"codeImpact":{}}`), nil
}

func (p *noiseFilterTMHProvider) Chain(_ context.Context, _ string, _ string, _ int) (json.RawMessage, error) {
	return json.RawMessage(`{"chain":{"flows":[]}}`), nil
}

func (p *noiseFilterTMHProvider) Statecharts(_ context.Context, _ string) (json.RawMessage, error) {
	return json.RawMessage(`{}`), nil
}

func TestBuildTMHCodeMapFiltersNoisyGenericCallersAndNonCodeFiles(t *testing.T) {
	repoDir := t.TempDir()
	diff := strings.Join([]string{
		"diff --git a/integration/wemanage/receiver.patch b/integration/wemanage/receiver.patch",
		"--- a/integration/wemanage/receiver.patch",
		"+++ b/integration/wemanage/receiver.patch",
		"@@ -1 +1 @@",
		"+patch",
		"diff --git a/site/app.webmanifest b/site/app.webmanifest",
		"--- a/site/app.webmanifest",
		"+++ b/site/app.webmanifest",
		"@@ -1 +1 @@",
		"+{}",
		"diff --git a/cmd/wecollect/main.go b/cmd/wecollect/main.go",
		"--- a/cmd/wecollect/main.go",
		"+++ b/cmd/wecollect/main.go",
		"@@ -1 +1 @@",
		"+func run() {}",
	}, "\n") + "\n"

	prov := &noiseFilterTMHProvider{}
	cm := codereview.BuildTMHCodeMap(context.Background(), prov, repoDir, diff)
	if cm == nil || !cm.Available {
		t.Fatalf("expected available CodeMap, got %+v", cm)
	}
	if len(prov.targets) != 1 || prov.targets[0] != "cmd/wecollect/main.go" {
		t.Fatalf("expected only cmd/wecollect/main.go to be queried, got %v", prov.targets)
	}
	if cm.Stats.UpstreamFiles != 1 {
		t.Fatalf("expected 1 meaningful upstream file after noise filtering, got %+v", cm.Stats)
	}
	refs := cm.Files[0].ReferencedBy
	if len(refs) != 1 || refs[0].File != "internal/localsessions/catalog.go" {
		t.Fatalf("expected only catalog.go caller, got %+v", refs)
	}
	if len(refs[0].Via) != 1 || refs[0].Via[0] != "ScanCatalog" {
		t.Fatalf("expected only ScanCatalog in via after removing 'main', got %+v", refs[0].Via)
	}
}

func TestRereviewSingleCommitRepoWithEmptyTreeBase(t *testing.T) {
	repoDir := t.TempDir()
	runGit := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", repoDir}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, out)
		}
	}
	runGit("init")
	runGit("config", "user.email", "test@example.com")
	runGit("config", "user.name", "Test")
	if err := os.WriteFile(filepath.Join(repoDir, "app.go"), []byte("package main\nfunc main() {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runGit("add", "app.go")
	runGit("commit", "-m", "initial import")

	store, err := repo.OpenTest()
	if err != nil {
		t.Fatalf("OpenTest: %v", err)
	}
	defer store.Close()

	seq := 0
	svc := codereview.NewService(store, func() string {
		seq++
		return fmt.Sprintf("rev-single-%d", seq)
	})
	diag := &retryAndSynthDiagnoser{}
	r1, err := svc.RunAutomatedReview(context.Background(), codereview.RunAutomatedReviewInput{
		ProjectID: "proj-single",
		Title:     "单提交导入项目审查",
		RepoPath:  repoDir,
		Writer:    "developer",
		Reviewer:  "codex",
	}, "tester", diag)
	if err != nil {
		t.Fatalf("Round 1 RunAutomatedReview: %v", err)
	}
	const emptyTree = "4b825dc642cb6eb9a060e54bf8d69288fbee4904"
	if r1.BaseCommit != emptyTree {
		t.Fatalf("expected BaseCommit=%s, got %q", emptyTree, r1.BaseCommit)
	}

	r2, err := svc.RunAutomatedReview(context.Background(), codereview.RunAutomatedReviewInput{
		ProjectID:      "proj-single",
		ParentReviewID: r1.ID,
		Title:          r1.Title,
		RepoPath:       repoDir,
		BaseRef:        r1.BaseCommit,
		HeadRef:        "HEAD",
		Writer:         "developer",
		Reviewer:       "codex",
	}, "tester", diag)
	if err != nil {
		t.Fatalf("Round 2 RunAutomatedReview with empty tree BaseCommit failed: %v", err)
	}
	if r2.Round != 2 || r2.BaseCommit != emptyTree || r2.Verdict != "pass" {
		t.Fatalf("unexpected Round 2 review: %+v", r2)
	}
}

type flakySynthDiagnoser struct {
	calls int
}

func (d *flakySynthDiagnoser) DiagnoseBatch(_ context.Context, _ codereview.BatchRequest) (codereview.BatchDiagnosis, error) {
	return codereview.BatchDiagnosis{Verdict: "pass", Evidence: "ok"}, nil
}

func (d *flakySynthDiagnoser) Synthesize(_ context.Context, _ codereview.BatchRequest) (string, error) {
	d.calls++
	if d.calls == 1 {
		return "好的，下面开始分析本次改动（忘记输出 JSON 对象）。", nil
	}
	return "```json\n" + `{
		"executiveSummary": "核心逻辑已重构，测试通过。",
		"featureGroups": [{"name": "采集器", "summary": "更新本地会话扫描", "risk": "medium", "files": ["internal/localsessions/catalog.go"], "entrypoints": [], "tables": [], "humanCheckpoints": ["确认扫描路径白名单"]}],
		"readingOrder": [{"step": 1, "file": "internal/localsessions/catalog.go", "line": 1, "role": "采集器", "reason": "核心业务改动"}],
		"keyRisks": [],
		"verifiedGuards": ["只读访问"]
	}` + "\n```", nil
}

func TestSynthesizeReviewGuidanceRetriesInvalidJSONAndRecovers(t *testing.T) {
	rec := domain.CodeReviewRecord{
		Reviewer:    "codex",
		Verdict:     "pass",
		Complete:    true,
		TotalParts:  1,
		DiffPreview: "diff --git a/internal/localsessions/catalog.go b/internal/localsessions/catalog.go\n--- a/internal/localsessions/catalog.go\n+++ b/internal/localsessions/catalog.go\n@@ -1 +1 @@\n+func Scan() {}\n",
	}
	cm := &domain.CodeReviewCodeMap{Available: true}
	diag := &flakySynthDiagnoser{}
	g := codereview.SynthesizeReviewGuidance(context.Background(), diag, rec, cm, "", nil, "")
	if diag.calls != 2 {
		t.Fatalf("expected 1 retry (2 total Synthesize calls), got %d", diag.calls)
	}
	if g == nil || g.Source != "tmh+llm" {
		t.Fatalf("expected tmh+llm guidance after retry, got %+v", g)
	}
	if !strings.Contains(g.ExecutiveSummary, "核心逻辑已重构") {
		t.Fatalf("unexpected executiveSummary: %q", g.ExecutiveSummary)
	}
	if g.FallbackReason != "" {
		t.Fatalf("expected empty FallbackReason after recovery, got %q", g.FallbackReason)
	}
}

type failingSynthDiagnoser struct {
	err error
}

func (d *failingSynthDiagnoser) DiagnoseBatch(_ context.Context, _ codereview.BatchRequest) (codereview.BatchDiagnosis, error) {
	return codereview.BatchDiagnosis{Verdict: "unknown"}, d.err
}

func (d *failingSynthDiagnoser) Synthesize(_ context.Context, _ codereview.BatchRequest) (string, error) {
	return "", d.err
}

func TestSynthesizeReviewGuidanceSurfacesFallbackReasonOnTimeout(t *testing.T) {
	rec := domain.CodeReviewRecord{
		ID:         "rev-timeout-1",
		Reviewer:   "codex",
		Verdict:    "pass",
		Complete:   true,
		TotalParts: 1,
	}
	cm := &domain.CodeReviewCodeMap{Available: true}
	g := codereview.SynthesizeReviewGuidance(context.Background(), &failingSynthDiagnoser{err: context.DeadlineExceeded}, rec, cm, "", nil, "")
	if g == nil || g.Source != "tmh_only" {
		t.Fatalf("expected tmh_only fallback on timeout, got %+v", g)
	}
	if !strings.Contains(g.FallbackReason, "超时") {
		t.Fatalf("expected Chinese timeout fallbackReason, got %q", g.FallbackReason)
	}
}

func TestBuildFallbackGuidanceRanksProductionAheadOfTestdata(t *testing.T) {
	rec := domain.CodeReviewRecord{
		Reviewer: "codex",
		Verdict:  "unknown",
		DiffPreview: strings.Join([]string{
			"diff --git a/internal/wecollectui/testdata/browser.py b/internal/wecollectui/testdata/browser.py",
			"--- a/internal/wecollectui/testdata/browser.py",
			"+++ b/internal/wecollectui/testdata/browser.py",
			"@@ -1 +1 @@",
			"+pass",
			"diff --git a/internal/wecollectui/files.go b/internal/wecollectui/files.go",
			"--- a/internal/wecollectui/files.go",
			"+++ b/internal/wecollectui/files.go",
			"@@ -1 +1 @@",
			"+func Serve() {}",
		}, "\n") + "\n",
	}
	g := codereview.BuildFallbackGuidance(rec, nil, nil)
	if g == nil || len(g.ReadingOrder) < 2 {
		t.Fatalf("expected at least 2 reading order steps, got %+v", g)
	}
	if g.ReadingOrder[0].File != "internal/wecollectui/files.go" {
		t.Fatalf("expected production file files.go ranked #1 ahead of testdata/browser.py, got %+v", g.ReadingOrder)
	}
}

func TestHasLoggedInLocalExecutorRequiresLoggedIn(t *testing.T) {
	unlogged := []codereview.ExecutorInfo{
		{ID: "codex", Available: true, LoggedIn: false},
		{ID: "claude", Available: false, LoggedIn: false},
	}
	if codereview.HasLoggedInLocalExecutor(unlogged, "") {
		t.Fatal("expected HasLoggedInLocalExecutor=false when codex is unlogged-in")
	}
	if codereview.HasLoggedInLocalExecutor(unlogged, "codex") {
		t.Fatal("expected HasLoggedInLocalExecutor(codex)=false when codex is unlogged-in")
	}
	if got := codereview.PickLoggedInExecutor(unlogged); got != "" {
		t.Fatalf("expected PickLoggedInExecutor empty, got %q", got)
	}

	logged := []codereview.ExecutorInfo{
		{ID: "codex", Available: true, LoggedIn: true},
	}
	if !codereview.HasLoggedInLocalExecutor(logged, "codex") || !codereview.HasLoggedInLocalExecutor(logged, "auto") {
		t.Fatal("expected HasLoggedInLocalExecutor=true when codex is available and logged in")
	}
}
