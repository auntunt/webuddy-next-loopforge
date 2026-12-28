package httpapi

import (
	"go/ast"
	"go/parser"
	"go/token"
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
