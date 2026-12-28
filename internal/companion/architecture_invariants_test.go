package companion

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestWorkspaceBindingArchitecture(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil || len(files) == 0 {
		t.Fatalf("enumerating companion sources: %v", err)
	}
	fset := token.NewFileSet()
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, name, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(file, func(n ast.Node) bool {
			switch expr := n.(type) {
			case *ast.IndexExpr:
				// Even config initialization, serialization and cloning need no indexing.
				sel, ok := ast.Unparen(expr.X).(*ast.SelectorExpr)
				if ok && sel.Sel.Name == "RepoPaths" && name != "workspace_binding.go" {
					t.Errorf("%s: use WorkspaceBindingResolver instead of indexing RepoPaths", fset.Position(expr.Pos()))
				}
			case *ast.SelectorExpr:
				if expr.Sel.Name == "RepoPaths" {
					switch name {
					case "workspace_binding.go", "config.go", "server.go", "service.go":
					default:
						t.Errorf("%s: access RepoPaths through workspace binding helpers", fset.Position(expr.Pos()))
					}
				}
			case *ast.CallExpr:
				id, ok := ast.Unparen(expr.Fun).(*ast.Ident)
				if !ok || id.Name != "ensureGitExclude" {
					break
				}
				// Inspect nested arguments, including helper calls and slice literals.
				for _, arg := range expr.Args {
					ast.Inspect(arg, func(n ast.Node) bool {
						lit, ok := n.(*ast.BasicLit)
						if ok && lit.Kind == token.STRING {
							value, err := strconv.Unquote(lit.Value)
							if err != nil {
								t.Fatal(err)
							}
							switch strings.TrimSpace(value) {
							case ".webuddy", ".webuddy/":
								t.Errorf("%s: blanket Git exclude hides .webuddy/ade.yaml", fset.Position(lit.Pos()))
							}
						}
						return true
					})
				}
			}
			return true
		})
	}
}
