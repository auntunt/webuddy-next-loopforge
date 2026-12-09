package companion

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func TestHarvestLocalSessionsAllFiveSourcesAndRedaction(t *testing.T) {
	tmp := t.TempDir()

	// 1. Mock Claude JSONL
	claudeSessDir := filepath.Join(tmp, "claude", "projects", "-Users-test-demo")
	if err := os.MkdirAll(claudeSessDir, 0o755); err != nil {
		t.Fatal(err)
	}
	claudeLine, _ := json.Marshal(map[string]any{
		"type":      "user",
		"timestamp": "2026-12-09T01:00:00Z",
		"message": map[string]any{
			"role":    "user",
			"content": "<system-reminder>ignore</system-reminder>记住，以后千万不要直接改动 webuddy-v2 主分支，Bearer sk-secret1234567890",
		},
	})
	if err := os.WriteFile(filepath.Join(claudeSessDir, "c1.jsonl"), append(claudeLine, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}

	// 2. Mock Codex JSONL
	codexSessDir := filepath.Join(tmp, "codex", "sessions", "2026", "12", "09")
	if err := os.MkdirAll(codexSessDir, 0o755); err != nil {
		t.Fatal(err)
	}
	codexMeta, _ := json.Marshal(map[string]any{"type": "session_meta", "payload": map[string]any{"cwd": "/tmp/my-app"}})
	codexMsg, _ := json.Marshal(map[string]any{
		"type":      "response_item",
		"timestamp": "2026-12-09T02:00:00Z",
		"payload": map[string]any{
			"type": "message",
			"role": "user",
			"content": []map[string]any{
				{"type": "input_text", "text": "必须把公共逻辑抽取成统一 helper 函数，不要复制粘贴"},
			},
		},
	})
	if err := os.WriteFile(filepath.Join(codexSessDir, "rollout-1.jsonl"), []byte(string(codexMeta)+"\n"+string(codexMsg)+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// 3. Mock Cursor state.vscdb SQLite DB
	cursorWSDir := filepath.Join(tmp, "cursor", "User", "workspaceStorage", "ws1")
	if err := os.MkdirAll(cursorWSDir, 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(cursorWSDir, "workspace.json"), []byte(`{"folder":"file:///Users/test/webuddy-ui"}`), 0o644)
	dbPath := filepath.Join(cursorWSDir, "state.vscdb")
	db, err := gorm.Open(sqlite.Open(dbPath), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatalf("open test cursor sqlite: %v", err)
	}
	if err := db.Exec("CREATE TABLE ItemTable (key TEXT PRIMARY KEY, value TEXT)").Error; err != nil {
		t.Fatal(err)
	}
	promptsJSON, _ := json.Marshal([]map[string]string{{"text": "Prefer concise functions and never bypass auth checks with sk-secret1234567890"}})
	if err := db.Exec("INSERT INTO ItemTable (key, value) VALUES (?, ?)", "aiService.prompts", string(promptsJSON)).Error; err != nil {
		t.Fatal(err)
	}
	sqlDB, _ := db.DB()
	_ = sqlDB.Close()

	// 4. Mock WorkBuddy USER.md
	wbDir := filepath.Join(tmp, "workbuddy")
	if err := os.MkdirAll(wbDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wbDir, "USER.md"), []byte("# User Taste\n- 优先使用轻量级 Go 单二进制工具，避免臃肿桌面容器\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// 5. Mock Companion session JSONL
	compSessDir := filepath.Join(tmp, "companion", "sessions")
	if err := os.MkdirAll(compSessDir, 0o755); err != nil {
		t.Fatal(err)
	}
	cMeta, _ := json.Marshal(map[string]any{"type": "meta", "tool": "claude", "worktreePath": "/tmp/wt1"})
	cUser, _ := json.Marshal(map[string]any{"type": "user", "text": "每次交付前一定要运行 tmh risk-check 做预检"})
	if err := os.WriteFile(filepath.Join(compSessDir, "pty-1.jsonl"), []byte(string(cMeta)+"\n"+string(cUser)+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	summary := HarvestLocalSessions(&HarvestOptions{
		ClaudeDir:      filepath.Join(tmp, "claude"),
		CodexDir:       filepath.Join(tmp, "codex"),
		CursorDir:      filepath.Join(tmp, "cursor"),
		WorkBuddyDir:   wbDir,
		CompanionDir:   filepath.Join(tmp, "companion"),
		LimitPerSource: 10,
	})

	for _, src := range []string{"claude", "codex", "cursor", "workbuddy", "companion"} {
		if summary.Counts[src] != 1 {
			t.Fatalf("expected 1 harvested session for %s, got counts=%+v warnings=%v", src, summary.Counts, summary.Warnings)
		}
	}

	// Verify secrets and XML tags were stripped cleanly.
	for _, s := range summary.Sessions {
		for _, m := range s.Messages {
			if strings.Contains(m.Text, "sk-secret1234567890") {
				t.Fatalf("secret leaked in harvested message from %s: %q", s.Source, m.Text)
			}
			if strings.Contains(m.Text, "<system-reminder>") {
				t.Fatalf("system-reminder tag not stripped: %q", m.Text)
			}
		}
	}
}
