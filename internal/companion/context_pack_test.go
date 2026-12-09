package companion

import (
	"context"
	"os"
	"strings"
	"testing"
)

func TestMaterializeContextCleanGitAndTokens(t *testing.T) {
	t.Setenv("WEBUDDY_COMPANION_HOME", t.TempDir())
	t.Setenv("WEBUDDY_COMPANION_DISABLE_KEYRING", "1")

	repoDir := initTempGitRepo(t)
	cfg := DefaultConfig()
	mgr, err := NewWorktreeManager(&cfg)
	if err != nil {
		t.Fatalf("NewWorktreeManager: %v", err)
	}
	ptyMgr := NewPTYManager()
	defer ptyMgr.CloseAll()

	ctx := context.Background()
	res, err := MaterializeContext(ctx, mgr, ptyMgr, MaterializeContextRequest{
		WorktreePath: repoDir,
		Snippets: []ContextSnippet{
			{
				ID:       "taste-1",
				Source:   "taste",
				Category: "anti_pattern",
				Title:    "不要碰主分支",
				Content:  "所有新特性都必须开独立平行 worktree 分支开发。",
				Tags:     []string{"worktree"},
			},
			{
				ID:       "kb-2",
				Source:   "shared_kb",
				Category: "architecture",
				Title:    "零 MCP 上下文直挂",
				Content:  "优先将团队规范整理成精简 .webuddy/context.md，避免高消耗 MCP 往返。",
			},
		},
	})
	if err != nil {
		t.Fatalf("MaterializeContext: %v", err)
	}
	if res.SnippetCount != 2 || res.EstimatedTokens <= 0 || res.MCPBaselineTokens <= res.EstimatedTokens {
		t.Fatalf("unexpected token accounting: %+v", res)
	}
	raw, err := os.ReadFile(res.ContextFilePath)
	if err != nil {
		t.Fatalf("read context file: %v", err)
	}
	if !strings.Contains(string(raw), "不要碰主分支") || !strings.Contains(string(raw), "零 MCP 上下文直挂") {
		t.Fatalf("unexpected context.md body:\n%s", string(raw))
	}

	// Verify .git/info/exclude keeps git status completely clean.
	statusOut, err := gitOutput(ctx, repoDir, "status", "--porcelain")
	if err != nil {
		t.Fatalf("git status failed: %v", err)
	}
	if strings.TrimSpace(statusOut) != "" {
		t.Fatalf("expected clean git status after context mount, got %q", statusOut)
	}
}
