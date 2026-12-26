package httpapi

import (
	"os"
	"path/filepath"
	"testing"
)

// Tests isolate assistant state by pointing AGENTFLOW_ASSISTANT_SESSION_DIR at
// a temporary directory. Conversation roots follow it only while
// AGENTFLOW_CONVERSATION_DIR is unset, so a value from the shell would send
// them to a real directory shared by every test.
// We also isolate package-level Webuddy JSON stores so tests never read or
// pollute the developer's $HOME/.webuddy-*.json files.
func TestMain(m *testing.M) {
	os.Unsetenv("AGENTFLOW_CONVERSATION_DIR")
	tmpDir, err := os.MkdirTemp("", "webuddy-httpapi-test-*")
	if err == nil {
		webuddyTestFallbackDir = tmpDir
		defaultTenantStore.path = filepath.Join(tmpDir, "tenants.json")
		defaultGovStore.baseDir = filepath.Join(tmpDir, "gov")
		defaultSharedKBStore.path = filepath.Join(tmpDir, "shared-kb.json")
		_ = os.Setenv("AGENTFLOW_AUTOTEST_DIR", filepath.Join(tmpDir, "autotest"))
	}
	code := m.Run()
	if tmpDir != "" {
		_ = os.RemoveAll(tmpDir)
	}
	os.Exit(code)
}
