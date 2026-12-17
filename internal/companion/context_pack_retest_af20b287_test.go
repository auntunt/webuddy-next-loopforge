package companion

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRetestAf20b287PreviewGuardBeforeMissingAndEmptyBranches(t *testing.T) {
	t.Setenv("WEBUDDY_COMPANION_HOME", t.TempDir())
	t.Setenv("WEBUDDY_COMPANION_DISABLE_KEYRING", "1")

	repoDir := initTempGitRepo(t)
	ctxDir := filepath.Join(repoDir, contextDirName)
	ctxFile := filepath.Join(ctxDir, contextFileName)
	metaFile := filepath.Join(ctxDir, contextMetaFileName)

	sA := ContextSnippet{ID: "a", Source: "taste", Title: "Rule A", Content: "Validate every row."}
	sB := ContextSnippet{ID: "b", Source: "taste", Title: "Rule B", Content: "Keep header row."}
	selected := []string{"taste:a", "taste:b"}

	svc, err := NewService(DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	router := NewServer(svc)

	postHTTP := func(req MaterializeContextRequest) (int, map[string]any) {
		raw, err := json.Marshal(req)
		if err != nil {
			t.Fatal(err)
		}
		httpReq := httptest.NewRequest(http.MethodPost, "/api/context/materialize", bytes.NewReader(raw))
		httpReq.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httpReq)
		var body map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
			t.Fatalf("invalid json response %d: %s", w.Code, w.Body.String())
		}
		return w.Code, body
	}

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

	// Normal first write (exp == "") succeeds.
	code, _ := postHTTP(MaterializeContextRequest{
		WorktreePath: repoDir,
		Snippets:     []ContextSnippet{sA, sB},
		SelectedKeys: selected,
		Mode:         "safe",
	})
	if code != http.StatusOK {
		t.Fatalf("expected initial first write 200, got %d", code)
	}

	setupConflict := func(clear bool) (string, string, time.Time, int) {
		if _, err := MaterializeContext(t.Context(), nil, nil, MaterializeContextRequest{
			WorktreePath: repoDir,
			Snippets:     []ContextSnippet{sA, sB},
			SelectedKeys: selected,
			Mode:         "replace",
		}); err != nil {
			t.Fatal(err)
		}
		origBytes, err := os.ReadFile(ctxFile)
		if err != nil {
			t.Fatal(err)
		}
		edited := strings.Replace(string(origBytes), "Validate every row.", "EDITED IN BLOCK", 1) + "\nOUTSIDE MANUAL NOTE\n"
		if err := os.WriteFile(ctxFile, []byte(edited), 0o600); err != nil {
			t.Fatal(err)
		}
		code, body := postHTTP(MaterializeContextRequest{
			WorktreePath: repoDir,
			Snippets:     []ContextSnippet{sA, sB},
			SelectedKeys: selected,
			Clear:        clear,
			Mode:         "safe",
		})
		if code != http.StatusConflict {
			t.Fatalf("expected 409 conflict preview, got %d (%v)", code, body)
		}
		sha, _ := body["existingSha256"].(string)
		if sha == "" {
			t.Fatalf("missing existingSha256 in 409 payload: %v", body)
		}
		metaBytes, _ := os.ReadFile(metaFile)
		metaInfo, _ := os.Stat(metaFile)
		return sha, string(metaBytes), metaInfo.ModTime(), countBackups()
	}

	// 1. Deleted after preview -> 409, stays deleted, meta & backups untouched.
	sha, metaBefore, metaModBefore, bkBefore := setupConflict(false)
	if err := os.Remove(ctxFile); err != nil {
		t.Fatal(err)
	}
	code, body := postHTTP(MaterializeContextRequest{
		WorktreePath:           repoDir,
		Snippets:               []ContextSnippet{sA, sB},
		SelectedKeys:           selected,
		Mode:                   "backup_and_replace",
		ExpectedExistingSHA256: sha,
	})
	if code != http.StatusConflict || body["code"] != "context_file_changed_since_preview" || body["reason"] != "context_file_deleted_since_preview" || body["existingExists"] != false || body["fileModified"] != false {
		t.Fatalf("deleted post-preview mismatch: code=%d body=%v", code, body)
	}
	if _, err := os.Stat(ctxFile); !os.IsNotExist(err) {
		t.Fatalf("deleted file was recreated: err=%v", err)
	}
	metaNow, _ := os.ReadFile(metaFile)
	metaInfoNow, _ := os.Stat(metaFile)
	if string(metaNow) != metaBefore || !metaInfoNow.ModTime().Equal(metaModBefore) || countBackups() != bkBefore {
		t.Fatalf("meta or backups changed after rejected deleted write")
	}

	// Missing file with empty-string sha256 also rejected (missing != empty).
	code, body = postHTTP(MaterializeContextRequest{
		WorktreePath:           repoDir,
		Snippets:               []ContextSnippet{sA, sB},
		SelectedKeys:           selected,
		Mode:                   "backup_and_replace",
		ExpectedExistingSHA256: fullContextSHA256(""),
	})
	if code != http.StatusConflict || body["existingExists"] != false || body["fileModified"] != false {
		t.Fatalf("missing file must not match empty sha256: code=%d body=%v", code, body)
	}

	// 2. Truncated to 0 bytes -> 409, stays 0 bytes, meta & backups untouched.
	sha, metaBefore, metaModBefore, bkBefore = setupConflict(false)
	if err := os.WriteFile(ctxFile, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	blankInfoBefore, _ := os.Stat(ctxFile)
	code, body = postHTTP(MaterializeContextRequest{
		WorktreePath:           repoDir,
		Snippets:               []ContextSnippet{sA, sB},
		SelectedKeys:           selected,
		Mode:                   "backup_and_replace",
		ExpectedExistingSHA256: sha,
	})
	if code != http.StatusConflict || body["code"] != "context_file_changed_since_preview" || body["reason"] != "context_file_emptied_since_preview" || body["existingExists"] != true || body["fileModified"] != false {
		t.Fatalf("blank post-preview mismatch: code=%d body=%v", code, body)
	}
	gotBlank, _ := os.ReadFile(ctxFile)
	blankInfoAfter, _ := os.Stat(ctxFile)
	metaNow, _ = os.ReadFile(metaFile)
	if len(gotBlank) != 0 || !blankInfoAfter.ModTime().Equal(blankInfoBefore.ModTime()) || string(metaNow) != metaBefore || countBackups() != bkBefore {
		t.Fatalf("blank file, meta, or backups modified on 409")
	}

	// 3. blank-clear (0-byte + clear_managed_only) -> 409, 0-byte file NOT deleted, meta & backups untouched.
	sha, metaBefore, _, bkBefore = setupConflict(true)
	if err := os.WriteFile(ctxFile, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	code, body = postHTTP(MaterializeContextRequest{
		WorktreePath:           repoDir,
		Clear:                  true,
		Mode:                   "clear_managed_only",
		ExpectedExistingSHA256: sha,
	})
	if code != http.StatusConflict || body["code"] != "context_file_changed_since_preview" || body["reason"] != "context_file_emptied_since_preview" || body["existingExists"] != true || body["fileModified"] != false {
		t.Fatalf("blank-clear post-preview mismatch: code=%d body=%v", code, body)
	}
	if info, err := os.Stat(ctxFile); err != nil || info.Size() != 0 {
		t.Fatalf("blank-clear must preserve 0-byte file, stat=%v err=%v", info, err)
	}
	if metaNow, err := os.ReadFile(metaFile); err != nil || string(metaNow) != metaBefore || countBackups() != bkBefore {
		t.Fatalf("blank-clear modified meta or backups")
	}

	// 4. Whitespace-only -> 409 for both write and clear, exact bytes preserved.
	sha, metaBefore, _, bkBefore = setupConflict(false)
	ws := "  \n\t \n"
	if err := os.WriteFile(ctxFile, []byte(ws), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, clearMode := range []bool{false, true} {
		mode := "backup_and_replace"
		if clearMode {
			mode = "clear_managed_only"
		}
		code, body = postHTTP(MaterializeContextRequest{
			WorktreePath:           repoDir,
			Snippets:               []ContextSnippet{sA, sB},
			SelectedKeys:           selected,
			Clear:                  clearMode,
			Mode:                   mode,
			ExpectedExistingSHA256: sha,
		})
		if code != http.StatusConflict || body["code"] != "context_file_changed_since_preview" || body["existingExists"] != true || body["fileModified"] != false {
			t.Fatalf("whitespace-only (clear=%v) mismatch: code=%d body=%v", clearMode, code, body)
		}
		if got, _ := os.ReadFile(ctxFile); string(got) != ws || countBackups() != bkBefore {
			t.Fatalf("whitespace-only mutated file or backups")
		}
		if metaNow, _ := os.ReadFile(metaFile); string(metaNow) != metaBefore {
			t.Fatalf("whitespace-only mutated meta")
		}
	}

	// 5. Same-length different content -> 409 with refreshed allowedModes & preview.
	sha, _, _, bkBefore = setupConflict(false)
	curBytes, _ := os.ReadFile(ctxFile)
	sameLen := strings.Replace(string(curBytes), "OUTSIDE MANUAL NOTE", "OUTSIDE DIFF!  NOTE", 1)
	if len(sameLen) != len(curBytes) {
		t.Fatalf("expected equal byte lengths: %d != %d", len(sameLen), len(curBytes))
	}
	if err := os.WriteFile(ctxFile, []byte(sameLen), 0o600); err != nil {
		t.Fatal(err)
	}
	code, body = postHTTP(MaterializeContextRequest{
		WorktreePath:           repoDir,
		Snippets:               []ContextSnippet{sA, sB},
		SelectedKeys:           selected,
		Mode:                   "backup_and_replace",
		ExpectedExistingSHA256: sha,
	})
	if code != http.StatusConflict || body["code"] != "context_file_changed_since_preview" || body["existingExists"] != true || body["fileModified"] != false {
		t.Fatalf("same-length modification mismatch: code=%d body=%v", code, body)
	}
	allowed, _ := body["allowedModes"].([]any)
	if len(allowed) == 0 || countBackups() != bkBefore {
		t.Fatalf("expected refreshed allowedModes & 0 backups for non-empty change: %v", body)
	}

	// 6. Pure handwritten file clear (fresh exp=="") preserves exact bytes/mtime & 0 backups.
	pureManual := "# Pure Handwritten\nKeep untouched.\n"
	if err := os.WriteFile(ctxFile, []byte(pureManual), 0o600); err != nil {
		t.Fatal(err)
	}
	pureInfoBefore, _ := os.Stat(ctxFile)
	code, resMap := postHTTP(MaterializeContextRequest{
		WorktreePath: repoDir,
		Clear:        true,
		Mode:         "safe",
	})
	if code != http.StatusOK {
		t.Fatalf("pure handwritten clear failed: %d %v", code, resMap)
	}
	pureInfoAfter, _ := os.Stat(ctxFile)
	if got, _ := os.ReadFile(ctxFile); string(got) != pureManual || !pureInfoAfter.ModTime().Equal(pureInfoBefore.ModTime()) || countBackups() != bkBefore {
		t.Fatalf("pure handwritten clear altered file or backups")
	}

	// 7. Explicit re-initiate after stale 409 succeeds.
	if err := os.Remove(ctxFile); err != nil {
		t.Fatal(err)
	}
	code, _ = postHTTP(MaterializeContextRequest{
		WorktreePath: repoDir,
		Snippets:     []ContextSnippet{sA, sB},
		SelectedKeys: selected,
		Mode:         "safe",
	})
	if code != http.StatusOK {
		t.Fatalf("explicit fresh re-initiate write failed: %d", code)
	}
	if _, err := os.Stat(ctxFile); err != nil {
		t.Fatalf("expected context.md recreated on explicit re-initiate: %v", err)
	}
}
