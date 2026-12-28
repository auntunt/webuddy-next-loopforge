package httpapi

import (
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

func visitAgentsMDSource(t *testing.T, dir string, visit func(*token.FileSet, *ast.File)) {
	t.Helper()
	files, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	for _, entry := range files {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, filepath.Join(dir, name), nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		visit(fset, file)
	}
}

func checkAgentsMDMethods(t *testing.T, dir, receiver string, allowed []string) {
	t.Helper()
	visitAgentsMDSource(t, dir, func(fset *token.FileSet, file *ast.File) {
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Recv == nil {
				continue
			}
			typ := ast.Unparen(fn.Recv.List[0].Type)
			if ptr, ok := typ.(*ast.StarExpr); ok {
				typ = ast.Unparen(ptr.X)
			}
			id, ok := typ.(*ast.Ident)
			if !ok || id.Name != receiver {
				continue
			}
			name := fn.Name.Name
			if receiver == "Server" && name == "adeEvents" {
				t.Errorf("%s: adeEvents belongs on workItemsHandlers as events", fset.Position(fn.Pos()))
			} else if !slices.Contains(allowed, name) {
				t.Errorf("%s: %s.%s must move to its domain owner", fset.Position(fn.Pos()), receiver, name)
			}
		}
	})
}

func TestAgentsMDRepoStoreOnlyLifecycleMethods(t *testing.T) {
	checkAgentsMDMethods(t, "../repo", "Store", []string{"Close", "StorageInfo"})
}

func TestAgentsMDServerOnlyServiceLevelMethods(t *testing.T) {
	checkAgentsMDMethods(t, ".", "Server", []string{
		"health", "capabilities", "openAPI", "bootstrap", "observabilitySpec", "otel",
		"webuddyEvents", "handleAgentToolMCP",
	})
}

func TestAgentsMDFrozenDefaultStoreVars(t *testing.T) {
	legacy := []string{
		"defaultTenantStore", "defaultTakeoverStore", "defaultGovStore", "defaultMCPv2Store",
		"defaultSelfHealStore", "defaultAutoTestStore", "defaultGovernanceStore", "defaultSharedKBStore",
	}
	pattern := regexp.MustCompile(`^default.*Store$`)
	visitAgentsMDSource(t, ".", func(fset *token.FileSet, file *ast.File) {
		ast.Inspect(file, func(node ast.Node) bool {
			if id, ok := node.(*ast.Ident); ok && id.Name == "defaultTicketBudgetStore" {
				t.Errorf("%s: use the persistent WorkItemBudgets repo", fset.Position(id.Pos()))
			}
			return true
		})
		for _, decl := range file.Decls {
			group, ok := decl.(*ast.GenDecl)
			if !ok || group.Tok != token.VAR {
				continue
			}
			for _, spec := range group.Specs {
				for _, id := range spec.(*ast.ValueSpec).Names {
					if pattern.MatchString(id.Name) && !slices.Contains(legacy, id.Name) {
						t.Errorf("%s: new package-level store %s violates AGENTS.md", fset.Position(id.Pos()), id.Name)
					}
				}
			}
		}
	})
}

// Each allowance covers one existing call site, including its destination.
// Adding another write in an allowed function must still fail this test.
func TestAgentsMDNoNewJSONStateStores(t *testing.T) {
	allowed := map[string][]string{
		// CLI invocation files, provider guards, and per-workspace CLI resume metadata.
		"agent_tool_native.go:writeAgentToolFiles":                        {"files.MCPConfig", "files.Settings"},
		"assistant.go:runAssistantCLI":                                    {"config"},
		"assistant_engine_agentcli.go:prepareAssistantAgentCLIInvocation": {"systemFile"},
		"assistant_engine_agentcli.go:writeAgentCLISession":               {"agentCLISessionsPath(root)"},
		"assistant_engine_cli.go:prepareAssistantClaudeInvocation":        {"mcpPath", "settingsPath"},
		"assistant_engine_cli.go:writeCodexThread":                        {"codexThreadsPath(root)"},
		"assistant_engine_codex.go:prepareAssistantCodexInvocation":       {"guard"},
		"assistant_engines.go:writeAssistantEngineState":                  {`filepath.Join(root, "engine.json")`},
		"assistant_process.go:stageConversationToolFiles":                 {"target"},
		"assistant_provider.go:prepareAlternateAssistantCommand":          {"guard", `filepath.Join(dir, ".codex", "config.toml")`},
		"assistant_subagents.go:writeConversationAssets":                  {`filepath.Join(agents, name + ".md")`},
		"assistant_workspace_mode.go:workspaceRepositoryPrompt":           {"path"},

		// Attachments, their metadata and cleanup markers.
		"assistant_attachment_sweep.go:queueConversationAttachments":         {"name"},
		"assistant_conversation_attachments.go:writeConversationAttachments": {"target"},
		"assistant_fork.go:copyForkAttachment":                               {`filepath.Join(dir, record.ID + ".bin")`, `filepath.Join(dir, record.ID + ".json")`},
		"assistant_workbench.go:saveWorkbenchImage":                          {`filepath.Join(dir, id + ".bin")`, `filepath.Join(dir, id + ".json")`},
		"assistant_workbench.go:uploadAttachment":                            {`filepath.Join(dir, id + ".bin")`, `filepath.Join(dir, id + ".json")`},

		// Binary archives, screenshots, git inputs and preview markers.
		"foolproof_collab.go:upsertProjectWorkspaceSpec":              {"tmpPath"},
		"foolproof_collab.go:createCheckpoint":                        {"archPath"},
		"work_items.go:createCandidate":                               {"archPath"},
		"work_items.go:ensureCandidateForSettledRun":                  {"archPath"},
		"webuddy_autotest_cdp.go:capturePNG":                          {"destPath"},
		"webuddy_github_pr.go:createGitHubPRFromRunPatchForRepo":      {"patchFile"},
		"webuddy_governance.go:ensureLocalGitRepo":                    {"excludePath"},
		"webuddy_preview.go:startIsolatedNodeOrStaticProcessWithTier": {"attemptPath", "markerPath"},

		// Only the unmigrated onboarding caller may use this legacy helper.
		"webuddy_governance.go:writeAtomicJSON": {"tmp"},
		"collab_onboarding.go:saveLocked":       {"writeAtomicJSON(s.path)"},
	}
	visitAgentsMDSource(t, ".", func(fset *token.FileSet, file *ast.File) {
		osName := "os"
		for _, imp := range file.Imports {
			if imp.Path.Value == `"os"` && imp.Name != nil {
				osName = imp.Name.Name
			}
		}
		for _, decl := range file.Decls {
			fn := ""
			if d, ok := decl.(*ast.FuncDecl); ok {
				fn = d.Name.Name
			}
			ast.Inspect(decl, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok || len(call.Args) == 0 {
					return true
				}
				name := types.ExprString(ast.Unparen(call.Fun))
				target := types.ExprString(call.Args[0])
				switch {
				case name == "writeAtomicJSON":
					target = "writeAtomicJSON(" + target + ")"
				case name == osName+".WriteFile" || (osName == "." && name == "WriteFile"):
				default:
					return true
				}
				pos := fset.Position(call.Pos())
				key := filepath.Base(pos.Filename) + ":" + fn
				if i := slices.Index(allowed[key], target); i >= 0 {
					allowed[key] = slices.Delete(allowed[key], i, i+1)
				} else {
					t.Errorf("%s: unexpected %s targeting %s, persist platform state through repo.PlatformStateRepo", pos, name, target)
				}
				return true
			})
		}
	})
}
