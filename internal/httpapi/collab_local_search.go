package httpapi

import (
	"bytes"
	"context"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"unicode/utf8"
)

// Use a rooted filesystem so even a replaced directory cannot lead outside the repository.
func searchCollabFiles(ctx context.Context, repoPath, query string) ([]collabKBSearchItem, int) {
	const maxBytes = 32 << 10
	abs, err := filepath.Abs(repoPath)
	if err != nil || filepath.Dir(abs) == abs {
		return nil, 0
	}
	info, err := os.Lstat(abs)
	if err != nil || !info.IsDir() {
		return nil, 0
	}
	root, err := os.OpenRoot(abs)
	if err != nil {
		return nil, 0
	}
	defer root.Close()
	var items []collabKBSearchItem
	frequencies := make(map[string]int)
	scanned, visited := 0, 0
	_ = fs.WalkDir(root.FS(), ".", func(rel string, d fs.DirEntry, err error) error {
		visited++
		if ctx.Err() != nil || scanned >= 150 || visited > 10000 {
			return fs.SkipAll
		}
		if err != nil || rel == "." {
			return nil
		}
		name := strings.ToLower(d.Name())
		if d.IsDir() {
			if strings.HasPrefix(name, ".") || name == "node_modules" || name == "dist" {
				return fs.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() || strings.HasPrefix(name, ".") {
			return nil
		}
		doc := strings.EqualFold(rel, "README.md") || (strings.HasPrefix(rel, "docs/") && path.Ext(name) == ".md")
		if !doc {
			switch path.Ext(name) {
			case ".js", ".ts", ".tsx", ".go", ".py", ".html", ".css":
			default:
				return nil
			}
		}
		f, err := root.Open(filepath.FromSlash(rel))
		if err != nil {
			return nil
		}
		scanned++
		data, err := io.ReadAll(io.LimitReader(f, maxBytes))
		f.Close()
		if err != nil || bytes.IndexByte(data, 0) >= 0 {
			return nil
		}
		if len(data) == maxBytes {
			start := len(data) - 1
			for start > len(data)-utf8.UTFMax && !utf8.RuneStart(data[start]) {
				start--
			}
			if !utf8.FullRune(data[start:]) {
				data = data[:start]
			}
		}
		if !utf8.Valid(data) {
			return nil
		}
		text := string(data)
		if scoreTextMatch(query, rel, text) == 0 {
			return nil
		}
		frequencies[rel] = strings.Count(strings.ToLower(text), query)
		item := collabKBSearchItem{
			ID:       "local-repo:" + rel,
			Source:   "local-repo",
			Path:     rel,
			Title:    d.Name(),
			Kind:     "code_ref",
			Audience: "agent",
			Reason:   "命中项目源码",
			Snippet:  extractMatchSnippet(text, query, 160),
		}
		if doc {
			item.Kind, item.Title, item.Audience, item.Reason = "human_doc", extractMarkdownTitle(rel, text), "both", "命中项目文档"
		}
		items = append(items, item)
		return nil
	})
	sort.SliceStable(items, func(i, j int) bool {
		a, b := items[i], items[j]
		if diff := scoreTextMatch(query, a.Path) - scoreTextMatch(query, b.Path); diff != 0 {
			return diff > 0
		}
		if a.Kind != b.Kind {
			return a.Kind == "human_doc"
		}
		return frequencies[a.Path] > frequencies[b.Path]
	})
	return items, scanned
}
