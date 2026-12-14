package companion

import (
	"encoding/xml"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBuildInfoPlistValidXML(t *testing.T) {
	plist := BuildInfoPlist("ai.webuddy.companion", "Webuddy Companion")
	var v any
	if err := xml.Unmarshal([]byte(plist), &v); err != nil {
		t.Fatalf("generated Info.plist is not valid XML: %v\n%s", err, plist)
	}
	if !strings.Contains(plist, "<string>webuddy</string>") {
		t.Fatal("expected webuddy URL scheme in Info.plist")
	}
}

func TestDiscoverToolsIncludesShell(t *testing.T) {
	tools := DiscoverTools()
	foundShell := false
	for _, tool := range tools {
		if tool.ID == "shell" && tool.Available {
			foundShell = true
			break
		}
	}
	if !foundShell {
		t.Fatal("expected shell tool to always be available")
	}

	bin, args, err := BuildTUICommand("shell", t.TempDir(), "")
	if err != nil || bin == "" || len(args) == 0 {
		t.Fatalf("unexpected BuildTUICommand for shell: bin=%q args=%v err=%v", bin, args, err)
	}
	if _, _, err := BuildTUICommand("nonexistent-tool-xyz", t.TempDir(), ""); err == nil {
		t.Fatal("expected error for unknown TUI tool")
	}
}

func TestDetectActiveModelFromLocalConfigs(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Setenv("CODEX_HOME", "")
	t.Setenv("ANTHROPIC_BASE_URL", "")

	claudeDir := filepath.Join(home, ".claude")
	if err := os.MkdirAll(claudeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(claudeDir, "settings.json"), []byte(`{
		"model": "commandcode-plan/z-ai/glm-5.3-flash[1m]",
		"env": {
			"ANTHROPIC_BASE_URL": "http://127.0.0.1:3425",
			"ANTHROPIC_DEFAULT_OPUS_MODEL": "commandcode-plan/z-ai/glm-5.3-flash[1m]"
		}
	}`), 0o600); err != nil {
		t.Fatal(err)
	}

	codexDir := filepath.Join(home, ".codex")
	if err := os.MkdirAll(codexDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(codexDir, "config.toml"), []byte("model = \"gpt-6.3-astra\"\nmodel_provider = \"aiseat\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	claudeModel, claudeProxied := detectActiveModel("claude")
	if claudeModel != "glm-5.3-flash" || !claudeProxied {
		t.Fatalf("claude got (%q, %v), want (glm-5.3-flash, true)", claudeModel, claudeProxied)
	}
	codexModel, codexProxied := detectActiveModel("codex")
	if codexModel != "gpt-6.3-astra" || !codexProxied {
		t.Fatalf("codex got (%q, %v), want (gpt-6.3-astra, true)", codexModel, codexProxied)
	}
}
