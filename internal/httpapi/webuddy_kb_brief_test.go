package httpapi

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"agentflow/internal/domain"
)

func TestBuildKBProjectBriefExtractsSummaryTechAndIntegrations(t *testing.T) {
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, "README.md"), []byte("# we-earn 报销系统\n\n面向中小团队的费用报销、发票归档与企微同步管理平台。\n"), 0o644)
	_ = os.MkdirAll(filepath.Join(dir, "server"), 0o755)
	_ = os.WriteFile(filepath.Join(dir, "server", "package.json"), []byte(`{"name":"we-earn-server","dependencies":{"express":"^4.18.0","better-sqlite3":"^9.0.0"}}`), 0o644)
	_ = os.MkdirAll(filepath.Join(dir, "client"), 0o755)
	_ = os.WriteFile(filepath.Join(dir, "client", "package.json"), []byte(`{"name":"we-earn-web","dependencies":{"react":"^18.2.0","vite":"^5.0.0"}}`), 0o644)
	_ = os.WriteFile(filepath.Join(dir, ".env.example"), []byte("WECOM_CORP_ID=demo\nINVOICE_OCR_KEY=demo\n"), 0o644)

	brief := buildKBProjectBrief(dir, &domain.Project{Name: "we-earn报销系统"}, &domain.Repository{CloneURL: "https://github.com/org/we-earn.git"})
	if !strings.Contains(brief.Summary, "费用报销") {
		t.Fatalf("expected README summary, got %q", brief.Summary)
	}
	for _, want := range []string{"Node.js", "Express", "SQLite", "React", "Vite"} {
		if !slices.Contains(brief.TechStack, want) {
			t.Fatalf("expected techStack to contain %q, got %v", want, brief.TechStack)
		}
	}
	for _, want := range []string{"GitHub 代码仓库", "企业微信 / WeCom", "OCR / 票据识别"} {
		if !slices.Contains(brief.Integrations, want) {
			t.Fatalf("expected integrations to contain %q, got %v", want, brief.Integrations)
		}
	}
}
