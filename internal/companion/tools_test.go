package companion

import (
	"encoding/xml"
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
