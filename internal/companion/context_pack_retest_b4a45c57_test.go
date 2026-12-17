package companion

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestRetestB4a45c57ContextPackDuplicatePreventionAndRecovery(t *testing.T) {
	t.Setenv("WEBUDDY_COMPANION_HOME", t.TempDir())
	t.Setenv("WEBUDDY_COMPANION_DISABLE_KEYRING", "1")

	repoDir := initTempGitRepo(t)
	s2 := ContextSnippet{
		ID:      "tz",
		Source:  "taste",
		Title:   "验收时区约定",
		Content: "所有交付日期必须标注 Asia/Shanghai（KB-LOCAL-04）。",
	}

	// 1. Plain unmarked manual file: safe -> unmarked_existing_file (allows append, provides resolvedPreview); append + 3 safe writes keep 1 block and manual header.
	ctxDir := filepath.Join(repoDir, contextDirName)
	if err := os.MkdirAll(ctxDir, 0o755); err != nil {
		t.Fatal(err)
	}
	ctxFile := filepath.Join(ctxDir, contextFileName)
	unmarked := "# Hand written guide\nKEEP-UNMARKED-HEADER\n"
	if err := os.WriteFile(ctxFile, []byte(unmarked), 0o600); err != nil {
		t.Fatal(err)
	}

	_, err := MaterializeContext(t.Context(), nil, nil, MaterializeContextRequest{
		WorktreePath: repoDir,
		Snippets:     []ContextSnippet{s2},
	})
	conf, ok := err.(*ContextConflictError)
	if !ok || conf.Reason != "unmarked_existing_file" {
		t.Fatalf("expected unmarked_existing_file conflict, got %#v", err)
	}
	if !slices.Equal(conf.AllowedModes, []string{"append", "backup_and_replace"}) || !strings.Contains(conf.ResolvedPreview, "KB-LOCAL-04") {
		t.Fatalf("unexpected unmarked conflict metadata: allowed=%v resolved=%q", conf.AllowedModes, conf.ResolvedPreview)
	}
	if _, err := MaterializeContext(t.Context(), nil, nil, MaterializeContextRequest{
		WorktreePath: repoDir,
		Snippets:     []ContextSnippet{s2},
		Mode:         "append",
	}); err != nil {
		t.Fatalf("unmarked append failed: %v", err)
	}
	for i := range 3 {
		if _, err := MaterializeContext(t.Context(), nil, nil, MaterializeContextRequest{
			WorktreePath: repoDir,
			Snippets:     []ContextSnippet{s2},
		}); err != nil {
			t.Fatalf("safe write #%d after unmarked append failed: %v", i+1, err)
		}
	}
	raw, _ := os.ReadFile(ctxFile)
	txt := string(raw)
	if !strings.HasPrefix(txt, unmarked) || strings.Count(txt, contextStartMarker) != 1 || strings.Count(txt, contextEndMarker) != 1 || strings.Count(txt, "KB-LOCAL-04") != 1 {
		t.Fatalf("unmarked append + 3 writes invariant violated:\n%s", txt)
	}

	// 2. Edited inside managed block + external suffix LOCAL-NOTE-71: safe disallows append; append returns append_would_duplicate_markers leaving disk untouched; preserve_and_replace recovers cleanly and 3 safe writes succeed.
	tampered := strings.Replace(txt, "KB-LOCAL-04", "MANUAL-INNER-EDIT-99", 1) + "\nLOCAL-NOTE-71 keep me verbatim\n"
	if err := os.WriteFile(ctxFile, []byte(tampered), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err = MaterializeContext(t.Context(), nil, nil, MaterializeContextRequest{
		WorktreePath: repoDir,
		Snippets:     []ContextSnippet{s2},
	})
	conf, ok = err.(*ContextConflictError)
	if !ok || conf.Reason != "managed_block_modified" {
		t.Fatalf("expected managed_block_modified, got %#v", err)
	}
	if !slices.Equal(conf.AllowedModes, []string{"preserve_and_replace", "backup_and_replace"}) || strings.Contains(conf.Message, "追加") {
		t.Fatalf("conflict should disallow append when marker exists: allowed=%v msg=%q", conf.AllowedModes, conf.Message)
	}
	if !strings.Contains(conf.ResolvedPreview, "## 历史人工修改内容") || !strings.Contains(conf.ResolvedPreview, "MANUAL-INNER-EDIT-99") {
		t.Fatalf("expected resolvedPreview to archive manual edit, got:\n%s", conf.ResolvedPreview)
	}

	// Append rejected without touching disk.
	_, err = MaterializeContext(t.Context(), nil, nil, MaterializeContextRequest{
		WorktreePath: repoDir,
		Snippets:     []ContextSnippet{s2},
		Mode:         "append",
	})
	confDup, ok := err.(*ContextConflictError)
	if !ok || confDup.Code != "append_would_duplicate_markers" {
		t.Fatalf("expected append_would_duplicate_markers, got %#v", err)
	}
	diskAfterDeniedAppend, _ := os.ReadFile(ctxFile)
	if string(diskAfterDeniedAppend) != tampered {
		t.Fatal("rejected append modified disk")
	}

	// Recover via preserve_and_replace + verify backup + 3 consecutive safe writes.
	resPreserve, err := MaterializeContext(t.Context(), nil, nil, MaterializeContextRequest{
		WorktreePath: repoDir,
		Snippets:     []ContextSnippet{s2},
		Mode:         "preserve_and_replace",
	})
	if err != nil {
		t.Fatalf("preserve_and_replace failed: %v", err)
	}
	if resPreserve.BackupPath == "" {
		t.Fatal("expected backup file from preserve_and_replace")
	}
	backupRaw, _ := os.ReadFile(resPreserve.BackupPath)
	if string(backupRaw) != tampered {
		t.Fatal("backup bytes did not match tampered original")
	}
	for i := range 3 {
		if _, err := MaterializeContext(t.Context(), nil, nil, MaterializeContextRequest{
			WorktreePath: repoDir,
			Snippets:     []ContextSnippet{s2},
		}); err != nil {
			t.Fatalf("safe write #%d after preserve_and_replace failed: %v", i+1, err)
		}
	}
	raw, _ = os.ReadFile(ctxFile)
	txt = string(raw)
	if strings.Count(txt, contextStartMarker) != 1 || strings.Count(txt, contextEndMarker) != 1 || strings.Count(txt, "KB-LOCAL-04") != 1 {
		t.Fatalf("expected single block and single KB-LOCAL-04 after preserve_and_replace + 3 safe writes:\n%s", txt)
	}
	if !strings.Contains(txt, "MANUAL-INNER-EDIT-99") || !strings.Contains(txt, "LOCAL-NOTE-71 keep me verbatim") || !strings.Contains(txt, "KEEP-UNMARKED-HEADER") {
		t.Fatalf("lost manual edits or external notes:\n%s", txt)
	}

	// 3. Legacy 3-block duplicate file with between-block notes and suffix notes.
	block, _, _, _, st := parseManagedContextBlock(wrapManagedContextBlock(s2.Content + "\nOLD-A\n"))
	_ = block
	_ = st
	b1 := wrapManagedContextBlock("line1\n" + s2.Content + "\nLEGACY-EDIT-1\n")
	b2 := wrapManagedContextBlock("line2\n" + s2.Content + "\nLEGACY-EDIT-2\n")
	b3 := wrapManagedContextBlock("line3\n" + s2.Content + "\n")
	legacy3 := "# Prefix\n" + b1 + "\nLOCAL-BETWEEN-71\n" + b2 + "\n\n" + b3 + "\nTAIL-NOTE-99\n"
	if err := os.WriteFile(ctxFile, []byte(legacy3), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err = MaterializeContext(t.Context(), nil, nil, MaterializeContextRequest{
		WorktreePath: repoDir,
		Snippets:     []ContextSnippet{s2},
	})
	confLegacy, ok := err.(*ContextConflictError)
	if !ok || confLegacy.Reason != "malformed_markers" || confLegacy.MarkerCount != 3 {
		t.Fatalf("expected malformed_markers MarkerCount=3, got %#v", err)
	}
	if _, err := MaterializeContext(t.Context(), nil, nil, MaterializeContextRequest{
		WorktreePath: repoDir,
		Snippets:     []ContextSnippet{s2},
		Mode:         "append",
	}); err == nil {
		t.Fatal("expected append rejected on legacy 3-block file")
	}
	if _, err := MaterializeContext(t.Context(), nil, nil, MaterializeContextRequest{
		WorktreePath: repoDir,
		Snippets:     []ContextSnippet{s2},
		Mode:         "preserve_and_replace",
	}); err != nil {
		t.Fatalf("preserve_and_replace on legacy 3-block failed: %v", err)
	}
	for i := range 3 {
		if _, err := MaterializeContext(t.Context(), nil, nil, MaterializeContextRequest{
			WorktreePath: repoDir,
			Snippets:     []ContextSnippet{s2},
		}); err != nil {
			t.Fatalf("safe write #%d after legacy consolidation failed: %v", i+1, err)
		}
	}
	raw, _ = os.ReadFile(ctxFile)
	txt = string(raw)
	if strings.Count(txt, contextStartMarker) != 1 || strings.Count(txt, contextEndMarker) != 1 || strings.Count(txt, "KB-LOCAL-04") != 1 {
		t.Fatalf("legacy consolidation failed:\n%s", txt)
	}
	for _, mustKeep := range []string{"LEGACY-EDIT-1", "LEGACY-EDIT-2", "LOCAL-BETWEEN-71", "TAIL-NOTE-99"} {
		if !strings.Contains(txt, mustKeep) {
			t.Fatalf("legacy consolidation lost %q:\n%s", mustKeep, txt)
		}
	}

	// 4. Stray unclosed/extra markers in both outer text and inside block are neutralized safely.
	stray := "OUTER-TOP\n" + contextEndMarker + "\nKEEP-ME-STRAY\n" + contextStartPrefix + "0123456789abcdef" + contextStartSuffix + "\nINSIDE-STRAY\n" + contextStartPrefix + "fedcba9876543210" + contextStartSuffix + "\nSTRAY-UNCLOSED\n"
	if err := os.WriteFile(ctxFile, []byte(stray), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := MaterializeContext(t.Context(), nil, nil, MaterializeContextRequest{
		WorktreePath: repoDir,
		Snippets:     []ContextSnippet{s2},
		Mode:         "preserve_and_replace",
	}); err != nil {
		t.Fatalf("preserve_and_replace on stray markers failed: %v", err)
	}
	if _, err := MaterializeContext(t.Context(), nil, nil, MaterializeContextRequest{
		WorktreePath: repoDir,
		Snippets:     []ContextSnippet{s2},
	}); err != nil {
		t.Fatalf("safe write after stray neutralization failed: %v", err)
	}
	raw, _ = os.ReadFile(ctxFile)
	txt = string(raw)
	if strings.Count(txt, contextStartMarker) != 1 || strings.Count(txt, contextEndMarker) != 1 {
		t.Fatalf("stray markers not neutralized to 1 block:\n%s", txt)
	}
	for _, mustKeep := range []string{"OUTER-TOP", "KEEP-ME-STRAY", "INSIDE-STRAY", "STRAY-UNCLOSED"} {
		if !strings.Contains(txt, mustKeep) {
			t.Fatalf("stray neutralization lost %q:\n%s", mustKeep, txt)
		}
	}
}

func TestRetestB4a45c57MaterializeAppendRejectedOverHTTP(t *testing.T) {
	t.Setenv("WEBUDDY_COMPANION_HOME", t.TempDir())
	t.Setenv("WEBUDDY_COMPANION_DISABLE_KEYRING", "1")

	repoDir := initTempGitRepo(t)
	svc, err := NewService(DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	defer svc.PTYs.CloseAll()

	wt, err := svc.Worktrees.EnsureWorktree(t.Context(), EnsureWorktreeRequest{
		RepoPath: repoDir,
		Branch:   "wt-append-http",
		Title:    "AppendHTTP",
	})
	if err != nil {
		t.Fatal(err)
	}

	ts := httptest.NewServer(NewServer(svc))
	defer ts.Close()

	s1 := ContextSnippet{ID: "tz", Source: "taste", Title: "时区", Content: "Asia/Shanghai KB-LOCAL-04"}
	post := func(mode string) (int, map[string]any) {
		raw, _ := json.Marshal(MaterializeContextRequest{
			WorktreeID: wt.ID,
			Mode:       mode,
			Snippets:   []ContextSnippet{s1},
		})
		resp, err := http.Post(ts.URL+"/api/context/materialize", "application/json", bytes.NewReader(raw))
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var out map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&out)
		return resp.StatusCode, out
	}

	code, _ := post("safe")
	if code != 200 {
		t.Fatalf("initial safe write got %d", code)
	}
	ctxFile := filepath.Join(wt.Path, contextDirName, contextFileName)
	oldBytes, _ := os.ReadFile(ctxFile)
	edited := strings.Replace(string(oldBytes), "KB-LOCAL-04", "MANUAL-EDIT", 1)
	if err := os.WriteFile(ctxFile, []byte(edited), 0o600); err != nil {
		t.Fatal(err)
	}

	code, out := post("append")
	if code != 409 || out["code"] != "append_would_duplicate_markers" || out["fileModified"] != false {
		t.Fatalf("expected 409 append_would_duplicate_markers, got code=%d out=%+v", code, out)
	}
	if _, ok := out["resolvedPreview"].(string); !ok || out["resolvedPreview"] == "" {
		t.Fatalf("expected resolvedPreview in HTTP 409, got %+v", out)
	}
	allowed, _ := out["allowedModes"].([]any)
	if len(allowed) != 2 || allowed[0] != "preserve_and_replace" || allowed[1] != "backup_and_replace" {
		t.Fatalf("unexpected allowedModes: %+v", out["allowedModes"])
	}
	mc, _ := out["markerCount"].(float64)
	if int(mc) != 1 {
		t.Fatalf("expected markerCount=1, got %v", out["markerCount"])
	}
}
