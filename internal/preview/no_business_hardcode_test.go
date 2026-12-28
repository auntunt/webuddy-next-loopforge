package preview_test

import (
	"bytes"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestNoBusinessHardcode(t *testing.T) {
	walkPreviewSources(t, func(path string) {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		for i, line := range bytes.Split(bytes.ToLower(data), []byte("\n")) {
			for _, term := range []string{"wexam", "we-earn", "wemanage", "exam_session"} {
				if bytes.Contains(line, []byte(term)) {
					t.Errorf("%s:%d: business-specific term %q in preview production source", path, i+1, term)
				}
			}
		}
	})
}

func TestNoDeletedPreviewJSLexerSymbols(t *testing.T) {
	files := token.NewFileSet()
	walkPreviewSources(t, func(path string) {
		if filepath.Base(path) == "ade_contract.go" && filepath.Base(filepath.Dir(path)) == "httpapi" {
			return
		}
		file, err := parser.ParseFile(files, path, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(file, func(n ast.Node) bool {
			if id, ok := n.(*ast.Ident); ok {
				switch id.Name {
				case "scanJSRegexLiteral", "matchLocationAssignment", "isJSRegexPrecedingKeyword",
					"endsWithJSContinuationOp", "startsWithJSContinuationOp",
					"rewriteDynamicLocationAssignments", "rewriteDynamicLocationCalls":
					t.Errorf("%s: deleted preview JS lexer identifier %s", files.Position(id.Pos()), id.Name)
				}
			}
			return true
		})
	})
}

func walkPreviewSources(t *testing.T, visit func(string)) {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot locate preview test")
	}
	dir := filepath.Dir(file)
	if !filepath.IsAbs(dir) { // -trimpath builds run from the package directory.
		dir = "."
	}
	root, err := filepath.Abs(filepath.Join(dir, "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "go.mod")); err != nil {
		t.Fatal(err)
	}

	scan := func(path string) {
		t.Helper()
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return
		}
		visit(path)
	}
	err = filepath.WalkDir(filepath.Join(root, "internal", "preview"), func(path string, entry fs.DirEntry, err error) error {
		if err == nil && !entry.IsDir() {
			scan(path)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	api := filepath.Join(root, "internal", "httpapi")
	entries, err := os.ReadDir(api)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if !entry.IsDir() && (strings.HasPrefix(entry.Name(), "webuddy_preview") || entry.Name() == "ade_contract.go") {
			scan(filepath.Join(api, entry.Name()))
		}
	}
}
