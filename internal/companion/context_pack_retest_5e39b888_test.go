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

func TestRetest5e39b888ManagedClearNoOpUnboundedAndPostPreviewGuard(t *testing.T) {
	t.Setenv("WEBUDDY_COMPANION_HOME", t.TempDir())
	t.Setenv("WEBUDDY_COMPANION_DISABLE_KEYRING", "1")

	repoDir := initTempGitRepo(t)
	ctxDir := filepath.Join(repoDir, contextDirName)
	ctxFile := filepath.Join(ctxDir, contextFileName)
	metaFile := filepath.Join(ctxDir, contextMetaFileName)

	countBackups := func() int {
		entries, err := os.ReadDir(ctxDir)
		if err != nil {
			return 0
		}
		n := 0
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), "context.backup-") {
				n++
			}
		}
		return n
	}

	// 1. Missing file + Clear=true -> no-op, no file/meta/backup created.
	resMissing, err := MaterializeContext(t.Context(), nil, nil, MaterializeContextRequest{
		WorktreePath: repoDir,
		Clear:        true,
	})
	if err != nil {
		t.Fatalf("missing clear failed: %v", err)
	}
	if resMissing.Cleared || !resMissing.NoManagedBlock || resMissing.FileModified {
		t.Fatalf("unexpected missing clear result: %+v", resMissing)
	}
	if _, err := os.Stat(ctxFile); !os.IsNotExist(err) {
		t.Fatalf("expected missing context.md to remain absent, stat err=%v", err)
	}
	if _, err := os.Stat(metaFile); !os.IsNotExist(err) {
		t.Fatalf("expected missing context.meta.json to remain absent, stat err=%v", err)
	}

	// 2. Unmarked non-empty manual file + Clear=true (safe & clear_managed_only) -> no-op, exact bytes preserved, 0 backups.
	if err := os.MkdirAll(ctxDir, 0o755); err != nil {
		t.Fatal(err)
	}
	pureManual := "# Pure Hand-Written Guide\nKeep every single byte MANUAL-03.\n"
	if err := os.WriteFile(ctxFile, []byte(pureManual), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, m := range []string{"safe", "clear_managed_only"} {
		resNoOp, err := MaterializeContext(t.Context(), nil, nil, MaterializeContextRequest{
			WorktreePath: repoDir,
			Mode:         m,
			Clear:        true,
		})
		if err != nil {
			t.Fatalf("unmarked clear (%s) returned unexpected error: %v", m, err)
		}
		if resNoOp.Cleared || !resNoOp.NoManagedBlock || !resNoOp.PreservedManual || resNoOp.FileModified || resNoOp.BackupPath != "" {
			t.Fatalf("unexpected unmarked clear (%s) result: %+v", m, resNoOp)
		}
		got, err := os.ReadFile(ctxFile)
		if err != nil || string(got) != pureManual {
			t.Fatalf("unmarked clear (%s) modified file: %q (err=%v)", m, string(got), err)
		}
	}
	if n := countBackups(); n != 0 {
		t.Fatalf("expected 0 backups for unmarked no-op clear, got %d", n)
	}
	if err := os.Remove(ctxFile); err != nil {
		t.Fatal(err)
	}

	// 3. Initial safe write + clean clear with outside manual notes.
	sA := ContextSnippet{ID: "a", Source: "taste", Title: "空表约定", Content: "验证空表 KB-BOUNDARY-09"}
	sB := ContextSnippet{ID: "b", Source: "taste", Title: "时区约定", Content: "采用 Asia/Shanghai KB-LOCAL-04"}
	if _, err := MaterializeContext(t.Context(), nil, nil, MaterializeContextRequest{
		WorktreePath: repoDir,
		Snippets:     []ContextSnippet{sA, sB},
		SelectedKeys: []string{"taste:a", "taste:b"},
	}); err != nil {
		t.Fatalf("initial write failed: %v", err)
	}
	cleanRaw, err := os.ReadFile(ctxFile)
	if err != nil {
		t.Fatal(err)
	}
	initialManaged := string(cleanRaw)
	head := "# 人工说明\nMANUAL-HEADER-77\n\n"
	tail := "\n尾部 LOCAL-NOTE-71\n"
	if err := os.WriteFile(ctxFile, []byte(head+initialManaged+tail), 0o600); err != nil {
		t.Fatal(err)
	}
	resCleanClear, err := MaterializeContext(t.Context(), nil, nil, MaterializeContextRequest{
		WorktreePath: repoDir,
		Clear:        true,
	})
	if err != nil {
		t.Fatalf("clean outside clear failed: %v", err)
	}
	if !resCleanClear.Cleared || !resCleanClear.PreservedManual || !resCleanClear.FileModified {
		t.Fatalf("unexpected clean outside clear result: %+v", resCleanClear)
	}
	afterClean, _ := os.ReadFile(ctxFile)
	if !strings.Contains(string(afterClean), head) || !strings.Contains(string(afterClean), tail) || strings.Contains(string(afterClean), "KB-BOUNDARY-09") {
		t.Fatalf("clean outside clear broke content: %s", string(afterClean))
	}

	// 4. Edited single block (02-edited) -> safe conflict offers clear_managed_only + resolvedPreview + existingSha256;
	// stale sha256 -> 409 context_file_changed_since_preview without touching disk; matching sha256 -> clear_managed_only creates backup & keeps head/tail verbatim.
	edited02 := head + strings.ReplaceAll(initialManaged, "KB-BOUNDARY-09", "MANUAL-INSIDE-08") + tail
	if err := os.WriteFile(ctxFile, []byte(edited02), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err = MaterializeContext(t.Context(), nil, nil, MaterializeContextRequest{
		WorktreePath: repoDir,
		Clear:        true,
	})
	conf02, ok := err.(*ContextConflictError)
	if !ok {
		t.Fatalf("expected conflict on 02-edited clear, got %v", err)
	}
	if !slices.Equal(conf02.AllowedModes, []string{"clear_managed_only", "backup_and_replace"}) {
		t.Fatalf("unexpected 02-edited allowedModes: %v", conf02.AllowedModes)
	}
	if conf02.ExistingSHA256 == "" || !strings.Contains(conf02.ResolvedPreview, head) || !strings.Contains(conf02.ResolvedPreview, tail) || strings.Contains(conf02.ResolvedPreview, "MANUAL-INSIDE-08") {
		t.Fatalf("unexpected 02-edited preview/sha: sha=%q resolved=%s", conf02.ExistingSHA256, conf02.ResolvedPreview)
	}

	// Stale SHA256 rejection without touching disk.
	backupsBefore := countBackups()
	_, err = MaterializeContext(t.Context(), nil, nil, MaterializeContextRequest{
		WorktreePath:           repoDir,
		Mode:                   "clear_managed_only",
		Clear:                  true,
		ExpectedExistingSHA256: strings.Repeat("0", 64),
	})
	confStale, ok := err.(*ContextConflictError)
	if !ok || confStale.Code != "context_file_changed_since_preview" || confStale.ExistingSHA256 != conf02.ExistingSHA256 {
		t.Fatalf("expected context_file_changed_since_preview with fresh sha, got %#v (err=%v)", confStale, err)
	}
	if countBackups() != backupsBefore {
		t.Fatalf("stale sha guard must not create backups")
	}

	// Matching SHA256 executes clear_managed_only cleanly.
	res02, err := MaterializeContext(t.Context(), nil, nil, MaterializeContextRequest{
		WorktreePath:           repoDir,
		Mode:                   "clear_managed_only",
		Clear:                  true,
		ExpectedExistingSHA256: conf02.ExistingSHA256,
	})
	if err != nil {
		t.Fatalf("clear_managed_only on 02-edited failed: %v", err)
	}
	if !res02.Cleared || !res02.PreservedManual || !res02.FileModified || res02.BackupPath == "" {
		t.Fatalf("unexpected 02-edited clear result: %+v", res02)
	}
	bkBytes, err := os.ReadFile(res02.BackupPath)
	if err != nil || string(bkBytes) != edited02 {
		t.Fatalf("02-edited backup mismatch (err=%v)", err)
	}
	after02, _ := os.ReadFile(ctxFile)
	if !strings.HasPrefix(string(after02), head) || !strings.HasSuffix(string(after02), tail) || strings.Contains(string(after02), "MANUAL-INSIDE-08") {
		t.Fatalf("02-edited clear failed to isolate managed block: %s", string(after02))
	}

	// 5. Duplicate well-bounded blocks with BETWEEN-06 (04-duplicate).
	dup04 := head + initialManaged + "\n人工说明 BETWEEN-06\n" + initialManaged + tail
	if err := os.WriteFile(ctxFile, []byte(dup04), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err = MaterializeContext(t.Context(), nil, nil, MaterializeContextRequest{
		WorktreePath: repoDir,
		Clear:        true,
	})
	conf04, ok := err.(*ContextConflictError)
	if !ok || !slices.Equal(conf04.AllowedModes, []string{"clear_managed_only", "backup_and_replace"}) {
		t.Fatalf("expected clear_managed_only for 04-duplicate, got %#v", conf04)
	}
	res04, err := MaterializeContext(t.Context(), nil, nil, MaterializeContextRequest{
		WorktreePath:           repoDir,
		Mode:                   "clear_managed_only",
		Clear:                  true,
		ExpectedExistingSHA256: conf04.ExistingSHA256,
	})
	if err != nil {
		t.Fatalf("clear_managed_only on 04-duplicate failed: %v", err)
	}
	after04, _ := os.ReadFile(ctxFile)
	if !strings.Contains(string(after04), head) || !strings.Contains(string(after04), "\n人工说明 BETWEEN-06\n") || !strings.Contains(string(after04), tail) {
		t.Fatalf("04-duplicate lost outside notes: %s", string(after04))
	}
	if strings.Contains(string(after04), "KB-BOUNDARY-09") || strings.Contains(string(after04), "KB-LOCAL-04") {
		t.Fatalf("04-duplicate still contains generated KB items: %s", string(after04))
	}
	if strings.Count(string(after04), contextStartMarker) != 1 || strings.Count(string(after04), contextEndMarker) != 1 {
		t.Fatalf("04-duplicate should normalize to 1 empty managed block: %s", string(after04))
	}
	bk04, _ := os.ReadFile(res04.BackupPath)
	if string(bk04) != dup04 {
		t.Fatalf("04-duplicate backup mismatch")
	}

	// 6. Unbalanced/unclosed/nested/truncated markers -> 409 unbounded_markers_for_clear, ONLY backup_and_replace allowed.
	unboundedCases := []struct {
		name string
		raw  string
	}{
		{"unclosed", head + contextStartPrefix + "0123456789abcdef -->\nRule A\n" + tail},
		{"nested", head + contextStartPrefix + "0123456789abcdef -->\n" + contextStartPrefix + "0123456789abcdef -->\nRule\n" + contextEndMarker + "\n" + contextEndMarker + tail},
		{"end_before_start", head + contextEndMarker + "\n" + initialManaged + tail},
		{"truncated_end", head + contextStartPrefix + "0123456789abcdef -->\nRule\n<!-- webuddy:context:end" + tail},
	}
	for _, tc := range unboundedCases {
		if err := os.WriteFile(ctxFile, []byte(tc.raw), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := MaterializeContext(t.Context(), nil, nil, MaterializeContextRequest{
			WorktreePath: repoDir,
			Clear:        true,
		})
		confUb, ok := err.(*ContextConflictError)
		if !ok || confUb.Reason != "unbounded_markers_for_clear" || !slices.Equal(confUb.AllowedModes, []string{"backup_and_replace"}) || confUb.ResolvedPreview != "" {
			t.Fatalf("%s: expected unbounded_markers_for_clear (only backup_and_replace), got %#v (err=%v)", tc.name, confUb, err)
		}
		_, err = MaterializeContext(t.Context(), nil, nil, MaterializeContextRequest{
			WorktreePath: repoDir,
			Mode:         "clear_managed_only",
			Clear:        true,
		})
		if confDirect, ok := err.(*ContextConflictError); !ok || confDirect.Reason != "unbounded_markers_for_clear" {
			t.Fatalf("%s: expected clear_managed_only to reject with unbounded_markers_for_clear, got %#v", tc.name, err)
		}
		got, _ := os.ReadFile(ctxFile)
		if string(got) != tc.raw {
			t.Fatalf("%s: file must not change after conflict", tc.name)
		}
	}

	// 7. HTTP check for existingSha256 + fileModified + 409 context_file_changed_since_preview.
	srv, err := NewService(DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	defer srv.PTYs.CloseAll()
	router := NewServer(srv)
	postMaterialize := func(body MaterializeContextRequest) *httptest.ResponseRecorder {
		raw, _ := json.Marshal(body)
		req := httptest.NewRequest(http.MethodPost, "/api/context/materialize", bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		return w
	}
	if err := os.WriteFile(ctxFile, []byte(edited02), 0o600); err != nil {
		t.Fatal(err)
	}
	w409 := postMaterialize(MaterializeContextRequest{
		WorktreePath:           repoDir,
		Mode:                   "clear_managed_only",
		Clear:                  true,
		ExpectedExistingSHA256: strings.Repeat("a", 64),
	})
	if w409.Code != http.StatusConflict {
		t.Fatalf("expected 409, got %d (%s)", w409.Code, w409.Body.String())
	}
	var payload409 map[string]any
	if err := json.Unmarshal(w409.Body.Bytes(), &payload409); err != nil {
		t.Fatal(err)
	}
	if payload409["code"] != "context_file_changed_since_preview" || payload409["existingSha256"] != conf02.ExistingSHA256 || payload409["fileModified"] != false {
		t.Fatalf("unexpected 409 payload: %v", payload409)
	}

	// 8. preserve_and_replace excludes unmodified prior generated inner lines (LastInner) while archiving manual lines.
	if err := os.WriteFile(ctxFile, []byte(strings.Replace(initialManaged, contextEndMarker, "另行手工补充 MANUAL-222\n"+contextEndMarker, 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	// Restore meta with LastInner matching clean initialManaged inner.
	_, prevInner, _, _, _ := parseManagedContextBlock(initialManaged)
	writeContextMeta(ctxDir, []string{"taste:a", "taste:b"}, initialManaged, prevInner, "2026-12-17T00:00:00Z")

	resPreserve, err := MaterializeContext(t.Context(), nil, nil, MaterializeContextRequest{
		WorktreePath: repoDir,
		Snippets:     []ContextSnippet{sB},
		SelectedKeys: []string{"taste:b"},
		Mode:         "preserve_and_replace",
	})
	if err != nil {
		t.Fatalf("preserve_and_replace failed: %v", err)
	}
	if !resPreserve.PreservedManual || !resPreserve.FileModified {
		t.Fatalf("unexpected preserve result: %+v", resPreserve)
	}
	afterPreserve, _ := os.ReadFile(ctxFile)
	afterStr := string(afterPreserve)
	if !strings.Contains(afterStr, "MANUAL-222") {
		t.Fatalf("expected manual inner note MANUAL-222 preserved in archive: %s", afterStr)
	}
	if idx := strings.Index(afterStr, "## 历史人工修改内容"); idx >= 0 && strings.Contains(afterStr[idx:], "KB-BOUNDARY-09") {
		t.Fatalf("unmodified dismissed rule KB-BOUNDARY-09 must not be copied into archive section: %s", afterStr[idx:])
	}
}
