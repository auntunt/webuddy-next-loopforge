package httpapi

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agentflow/internal/builtinagent"
	"agentflow/internal/domain"
	"agentflow/internal/repo"
)

func TestParseKBGeneratedPage_Formats(t *testing.T) {
	raw := "TITLE: 报销提交模块\nSUMMARY: 负责员工报销单创建与发票校验\n---\n## 职责\n处理报销申请 `server/routes/me.js:31`。\n## 核心流程\n校验参数并落库。"
	got, err := parseKBGeneratedPage(raw)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got.Title != "报销提交模块" || got.Summary != "负责员工报销单创建与发票校验" {
		t.Fatalf("unexpected title/summary: %+v", got)
	}
	if got.Body == "" {
		t.Fatalf("expected non-empty body")
	}

	// Fenced output should also parse cleanly
	fenced := "```markdown\n" + raw + "\n```"
	got2, err := parseKBGeneratedPage(fenced)
	if err != nil || got2.Title != "报销提交模块" {
		t.Fatalf("fenced parse failed: err=%v got=%+v", err, got2)
	}
}

func TestSyncProjectKBFilesToShared_SkipsStubsAndSyncsAnalyzed(t *testing.T) {
	store, err := repo.OpenTest()
	if err != nil {
		t.Fatalf("OpenTest: %v", err)
	}
	defer store.Close()

	tmpRepo := t.TempDir()
	modDir := filepath.Join(tmpRepo, ".tmh", "knowledge", "modules")
	flowDir := filepath.Join(tmpRepo, ".tmh", "knowledge", "flows")
	if err := os.MkdirAll(modDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(flowDir, 0o755); err != nil {
		t.Fatal(err)
	}

	// 1. Unanalyzed stub (>260 bytes with facts block) MUST be skipped!
	stub := "---\ntitle: 未分析模块\nstatus: 未分析\n---\n<!-- tmh:facts -->\n" +
		"files: a.js, b.js, c.js, d.js, e.js, f.js, g.js, h.js, i.js, j.js\n<!-- /tmh:facts -->\n" +
		"本页尚未分析，等待 AI 补全，这里故意凑够超过两百六十个字节来验证布尔优先级修复是否真正生效，防止未分析空白桩泄露到共享知识库。"
	if err := os.WriteFile(filepath.Join(modDir, "stub.md"), []byte(stub), 0o644); err != nil {
		t.Fatal(err)
	}

	// 2. Analyzed module page MUST be synced
	analyzedMod := "---\ntitle: 报销审核模块\nsummary: 管理端报销单审核\nstatus: 已确认\ncommit: abc1234\n---\n## 职责\n负责管理员审批 `server/routes/admin.js:20`。"
	if err := os.WriteFile(filepath.Join(modDir, "admin.md"), []byte(analyzedMod), 0o644); err != nil {
		t.Fatal(err)
	}

	// 3. Analyzed flow page in flows/ MUST ALSO be synced
	analyzedFlow := "---\ntitle: 提交报销单流程\nsummary: POST /api/me/claims 完整链路\nstatus: 待确认\ncommit: abc1234\n---\n## 入口\n`server/routes/me.js:31`"
	if err := os.WriteFile(filepath.Join(flowDir, "submit-claim.md"), []byte(analyzedFlow), 0o644); err != nil {
		t.Fatal(err)
	}

	_ = store.PutProject(domain.Project{ID: "p-sync-test", Name: "测试报销项目"})
	_ = store.PutRepository(domain.Repository{ID: "r-sync-test", ProjectID: "p-sync-test", Name: "repo", LocalPath: tmpRepo})

	origShared := defaultSharedKBStore
	tmpSharedPath := filepath.Join(t.TempDir(), "shared-kb.json")
	defaultSharedKBStore = &sharedKBStore{path: tmpSharedPath}
	defer func() { defaultSharedKBStore = origShared }()

	d := &deps{repo: store}
	count := d.syncProjectKBFilesToShared("p-sync-test", "tester")
	if count != 2 {
		t.Fatalf("expected 2 synced pages (skipping stub, syncing modules+flows), got %d", count)
	}
	items := defaultSharedKBStore.list(DefaultTenantID, "", "kb_page")
	if len(items) != 2 {
		t.Fatalf("expected 2 shared items in store, got %d", len(items))
	}
}

func TestCompleteKBPromptFallsBackToOnlinePersonalRunner(t *testing.T) {
	origTenantStore := defaultTenantStore
	defaultTenantStore = &tenantStore{path: filepath.Join(t.TempDir(), "tenants.json")}
	t.Cleanup(func() { defaultTenantStore = origTenantStore })

	s, err := repo.OpenTest()
	if err != nil {
		t.Fatalf("OpenTest: %v", err)
	}
	defer s.Close()

	alice := domain.User{ID: 101, StaffID: 101, LoginName: "alice", ChineseName: "Alice"}
	if err := s.PutUser(alice); err != nil {
		t.Fatalf("PutUser: %v", err)
	}
	if err := s.PutProject(domain.Project{ID: "proj-weco", Name: "WeCollect"}); err != nil {
		t.Fatalf("PutProject: %v", err)
	}
	defaultTenantStore.ensureUserInDefaultTenant(alice.ID, false)
	if err := defaultTenantStore.bindProjectTenant("proj-weco", DefaultTenantID); err != nil {
		t.Fatalf("bindProjectTenant: %v", err)
	}

	runner := domain.Runner{
		ID:            "runner-alice-mac",
		Name:          "alice-mac",
		OwnerUserID:   alice.ID,
		Status:        domain.RunnerStatusOnline,
		RunnerVersion: domain.RunnerVersionCLISettings,
		Runtimes: []domain.RunnerRuntime{
			{Provider: assistantEngineCodex, AuthMode: domain.RuntimeAuthLocal},
		},
	}
	if err := s.PutRunner(runner); err != nil {
		t.Fatalf("PutRunner: %v", err)
	}

	var runnerCalls int
	d := &deps{
		repo: s,
		kbBuiltinComplete: func(context.Context, builtinagent.CompletionRequest) builtinagent.CompletionResult {
			return builtinagent.CompletionResult{Error: "未配置内置模型 API Key"}
		},
		kbRunnerComplete: func(_ context.Context, u domain.User, r domain.Runner, eng, prompt string) (string, error) {
			runnerCalls++
			if u.ID != alice.ID || r.ID != runner.ID || eng != assistantEngineCodex {
				t.Fatalf("unexpected runner target: user=%d runner=%s engine=%s", u.ID, r.ID, eng)
			}
			if !strings.Contains(prompt, "PAGE_BODY") {
				t.Fatalf("prompt missing user payload: %s", prompt)
			}
			return "TITLE: 登录入口\nSUMMARY: 处理登录认证流程\n---\n## 概览\n核心入口见 `cmd/wecollect/main.go:1-20`。", nil
		},
	}

	for _, actor := range []string{"alice", "sop-auto-sync"} {
		txt, model, fatalNoModel, err := d.completeKBPrompt(
			context.Background(),
			"proj-weco",
			actor,
			"page-entry",
			"SYSTEM_SPEC",
			"PAGE_BODY",
			5*time.Second,
		)
		if err != nil {
			t.Fatalf("actor=%s unexpected err: %v", actor, err)
		}
		if fatalNoModel {
			t.Fatalf("actor=%s expected fatalNoModel=false", actor)
		}
		if model != "runner:alice-mac/codex" {
			t.Fatalf("actor=%s model = %q, want %q", actor, model, "runner:alice-mac/codex")
		}
		if _, parseErr := parseKBGeneratedPage(txt); parseErr != nil {
			t.Fatalf("actor=%s parseKBGeneratedPage: %v", actor, parseErr)
		}
	}
	if runnerCalls != 2 {
		t.Fatalf("runnerCalls = %d, want 2", runnerCalls)
	}
}

func TestResolveKBRunnerCandidateEnforcesTenantIsolation(t *testing.T) {
	origTenantStore := defaultTenantStore
	defaultTenantStore = &tenantStore{path: filepath.Join(t.TempDir(), "tenants.json")}
	t.Cleanup(func() { defaultTenantStore = origTenantStore })

	s, err := repo.OpenTest()
	if err != nil {
		t.Fatalf("OpenTest: %v", err)
	}
	defer s.Close()

	userA := domain.User{ID: 201, StaffID: 201, LoginName: "tenant_a_user"}
	userB := domain.User{ID: 202, StaffID: 202, LoginName: "tenant_b_user"}
	for _, u := range []domain.User{userA, userB} {
		if err := s.PutUser(u); err != nil {
			t.Fatalf("PutUser: %v", err)
		}
	}
	tidA := defaultTenantStore.ensureUserTenantMembership(userA.ID, userA.LoginName, false, false)
	_ = defaultTenantStore.ensureUserTenantMembership(userB.ID, userB.LoginName, false, false)
	if err := s.PutProject(domain.Project{ID: "proj-tenant-a", Name: "Tenant A Project"}); err != nil {
		t.Fatalf("PutProject: %v", err)
	}
	if err := defaultTenantStore.bindProjectTenant("proj-tenant-a", tidA); err != nil {
		t.Fatalf("bindProjectTenant: %v", err)
	}

	if err := s.PutRunner(domain.Runner{
		ID:            "runner-b",
		Name:          "b-mac",
		OwnerUserID:   userB.ID,
		Status:        domain.RunnerStatusOnline,
		RunnerVersion: domain.RunnerVersionCLISettings,
		Runtimes: []domain.RunnerRuntime{
			{Provider: assistantEngineCodex, AuthMode: domain.RuntimeAuthLocal},
		},
	}); err != nil {
		t.Fatalf("PutRunner: %v", err)
	}

	d := &deps{
		repo: s,
		kbRunnerComplete: func(context.Context, domain.User, domain.Runner, string, string) (string, error) {
			return "unused", nil
		},
	}

	if _, runner, _ := d.resolveKBRunnerCandidate("proj-tenant-a", "sop-auto-sync"); runner.ID != "" {
		t.Fatalf("expected tenant isolation to block cross-tenant runner %q", runner.ID)
	}
	if _, runner, _ := d.resolveKBRunnerCandidate("proj-tenant-a", "tenant_b_user"); runner.ID != "" {
		t.Fatalf("expected tenant isolation to block unauthorized actor runner %q", runner.ID)
	}
}

func TestSelectSettledRunKnowledgeArtifact(t *testing.T) {
	runWithKnowledge := domain.Run{
		Status: "succeeded",
		Artifacts: []domain.Artifact{
			{Name: "design.md", Path: "design.md", Content: "# Design"},
			{Name: "deliver.md", Path: "deliver.md", Content: "# Deliver"},
			{Name: "knowledge.md", Path: "knowledge.md", Content: "# Knowledge"},
		},
	}
	art, fallback := selectSettledRunKnowledgeArtifact(runWithKnowledge)
	if art == nil || fallback || art.Name != "knowledge.md" {
		t.Fatalf("got (%+v, %v), want knowledge.md with fallback=false", art, fallback)
	}

	runWithDeliver := domain.Run{
		Status: "succeeded",
		Artifacts: []domain.Artifact{
			{Name: "design.md", Path: "design.md", Content: "# Design"},
			{Name: "deliver.md", Path: "deliver.md", Content: "# Deliver"},
		},
	}
	art, fallback = selectSettledRunKnowledgeArtifact(runWithDeliver)
	if art == nil || !fallback || art.Name != "deliver.md" {
		t.Fatalf("got (%+v, %v), want deliver.md with fallback=true", art, fallback)
	}

	runWithDesignOnly := domain.Run{
		Status: "succeeded",
		Artifacts: []domain.Artifact{
			{Name: "design", Path: ".agentflow/design.md", Content: "# Full Design"},
		},
	}
	art, fallback = selectSettledRunKnowledgeArtifact(runWithDesignOnly)
	if art == nil || !fallback || art.Path != ".agentflow/design.md" {
		t.Fatalf("got (%+v, %v), want design.md fallback", art, fallback)
	}

	failedWithoutKnowledge := domain.Run{
		Status: "failed",
		Artifacts: []domain.Artifact{
			{Name: "deliver.md", Path: "deliver.md", Content: "# Partial Deliver"},
			{Name: "design.md", Path: "design.md", Content: "# Partial Design"},
		},
	}
	art, _ = selectSettledRunKnowledgeArtifact(failedWithoutKnowledge)
	if art != nil {
		t.Fatalf("expected failed run without knowledge.md to return nil, got %+v", art)
	}
}
