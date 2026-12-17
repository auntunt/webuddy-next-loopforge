package companion

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRetest4b43d58dContextPackManualProtectionAndClear(t *testing.T) {
	t.Setenv("WEBUDDY_COMPANION_HOME", t.TempDir())
	t.Setenv("WEBUDDY_COMPANION_DISABLE_KEYRING", "1")

	repoDir := initTempGitRepo(t)
	s1 := ContextSnippet{
		ID:      "taste-boundary",
		Source:  "taste",
		Title:   "验收空表约定",
		Content: "交付前必须验证空表不会触发异常（KB-BOUNDARY-09）。",
	}
	s2 := ContextSnippet{
		ID:      "taste-tz",
		Source:  "taste",
		Title:   "验收时区约定",
		Content: "所有交付日期必须标注 Asia/Shanghai（KB-LOCAL-04）。",
	}

	// 1. Initial write includes both rules and managed block markers.
	res1, err := MaterializeContext(t.Context(), nil, nil, MaterializeContextRequest{
		WorktreePath: repoDir,
		Snippets:     []ContextSnippet{s1, s2},
		SelectedKeys: []string{"taste:taste-boundary", "taste:taste-tz"},
	})
	if err != nil {
		t.Fatalf("initial MaterializeContext: %v", err)
	}
	if res1.SnippetCount != 2 || res1.RequestedCount != 2 || res1.OmittedCount != 0 || res1.PreservedManual {
		t.Fatalf("unexpected initial result: %+v", res1)
	}

	// 2. Append manual local addendum outside managed block, rewrite -> both rules & manual note preserved byte-for-byte.
	noteSuffix := "\n## Temporary local addendum\nLOCAL-NOTE-71 — 人工追加的验收说明。\n"
	raw0, err := os.ReadFile(res1.ContextFilePath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(res1.ContextFilePath, append(raw0, []byte(noteSuffix)...), 0o600); err != nil {
		t.Fatal(err)
	}

	res2, err := MaterializeContext(t.Context(), nil, nil, MaterializeContextRequest{
		WorktreePath: repoDir,
		Snippets:     []ContextSnippet{s1, s2},
		SelectedKeys: []string{"taste:taste-boundary", "taste:taste-tz"},
	})
	if err != nil {
		t.Fatalf("safe rewrite with external manual note: %v", err)
	}
	if !res2.PreservedManual || res2.SnippetCount != 2 {
		t.Fatalf("expected PreservedManual=true and SnippetCount=2, got %+v", res2)
	}
	raw2, err := os.ReadFile(res1.ContextFilePath)
	if err != nil {
		t.Fatal(err)
	}
	text2 := string(raw2)
	if !strings.Contains(text2, "KB-BOUNDARY-09") || !strings.Contains(text2, "KB-LOCAL-04") || !strings.HasSuffix(text2, noteSuffix) {
		t.Fatalf("expected both rules and exact manual suffix preserved, got:\n%s", text2)
	}

	// 3. Empty selection is rejected without touching existing file bytes.
	if _, err := MaterializeContext(t.Context(), nil, nil, MaterializeContextRequest{
		WorktreePath: repoDir,
		Snippets:     nil,
	}); err != ErrEmptyContextSelection {
		t.Fatalf("expected ErrEmptyContextSelection, got %v", err)
	}
	rawAfterEmpty, _ := os.ReadFile(res1.ContextFilePath)
	if !bytes.Equal(rawAfterEmpty, raw2) {
		t.Fatal("empty selection modified context.md bytes")
	}

	// 4. Editing inside the managed block triggers ContextConflictError without touching disk.
	tampered := strings.Replace(text2, "KB-BOUNDARY-09", "MANUAL-EDITED-INNER", 1)
	if err := os.WriteFile(res1.ContextFilePath, []byte(tampered), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err = MaterializeContext(t.Context(), nil, nil, MaterializeContextRequest{
		WorktreePath: repoDir,
		Snippets:     []ContextSnippet{s1, s2},
	})
	confErr, ok := err.(*ContextConflictError)
	if !ok || confErr.Reason != "managed_block_modified" {
		t.Fatalf("expected managed_block_modified conflict, got %#v", err)
	}
	afterConflict, _ := os.ReadFile(res1.ContextFilePath)
	if string(afterConflict) != tampered {
		t.Fatal("safe conflict write modified tampered file")
	}

	// 5. backup_and_replace saves exact tampered bytes and writes clean managed block.
	resBackup, err := MaterializeContext(t.Context(), nil, nil, MaterializeContextRequest{
		WorktreePath: repoDir,
		Snippets:     []ContextSnippet{s1, s2},
		Mode:         "backup_and_replace",
	})
	if err != nil {
		t.Fatalf("backup_and_replace: %v", err)
	}
	if resBackup.BackupPath == "" {
		t.Fatal("expected backupPath")
	}
	backupRaw, err := os.ReadFile(resBackup.BackupPath)
	if err != nil || string(backupRaw) != tampered {
		t.Fatalf("backup did not preserve exact prior bytes: err=%v", err)
	}

	// 6. Unmarked hand-authored file triggers unmarked_existing_file conflict; append keeps old file intact.
	unmarked := "# Hand written notes\nDO-NOT-OVERWRITE-88\n"
	if err := os.WriteFile(res1.ContextFilePath, []byte(unmarked), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err = MaterializeContext(t.Context(), nil, nil, MaterializeContextRequest{
		WorktreePath: repoDir,
		Snippets:     []ContextSnippet{s1},
	})
	confUnmarked, ok := err.(*ContextConflictError)
	if !ok || confUnmarked.Reason != "unmarked_existing_file" {
		t.Fatalf("expected unmarked_existing_file conflict, got %#v", err)
	}
	stillUnmarked, _ := os.ReadFile(res1.ContextFilePath)
	if string(stillUnmarked) != unmarked {
		t.Fatal("unmarked conflict modified disk")
	}
	if _, err := MaterializeContext(t.Context(), nil, nil, MaterializeContextRequest{
		WorktreePath: repoDir,
		Snippets:     []ContextSnippet{s1},
		Mode:         "append",
	}); err != nil {
		t.Fatalf("append mode failed: %v", err)
	}
	appendedRaw, _ := os.ReadFile(res1.ContextFilePath)
	if !strings.HasPrefix(string(appendedRaw), unmarked) || !strings.Contains(string(appendedRaw), "KB-BOUNDARY-09") {
		t.Fatalf("append mode corrupted prefix or missed rule:\n%s", string(appendedRaw))
	}

	// 7. Malformed markers trigger malformed_markers without touching disk.
	malformed := contextStartPrefix + "0123456789abcdef" + contextStartSuffix + "\nbroken without end\n"
	if err := os.WriteFile(res1.ContextFilePath, []byte(malformed), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err = MaterializeContext(t.Context(), nil, nil, MaterializeContextRequest{
		WorktreePath: repoDir,
		Snippets:     []ContextSnippet{s1},
	})
	confMalformed, ok := err.(*ContextConflictError)
	if !ok || confMalformed.Reason != "malformed_markers" {
		t.Fatalf("expected malformed_markers conflict, got %#v", err)
	}

	// 8. Clear=true preserves manual suffix outside managed block, then re-writing works seamlessly; Clear without manual removes file.
	if _, err := MaterializeContext(t.Context(), nil, nil, MaterializeContextRequest{
		WorktreePath: repoDir,
		Snippets:     []ContextSnippet{s1, s2},
		Mode:         "replace",
	}); err != nil {
		t.Fatal(err)
	}
	curBytes, _ := os.ReadFile(res1.ContextFilePath)
	_ = os.WriteFile(res1.ContextFilePath, append(curBytes, []byte(noteSuffix)...), 0o600)
	resClear, err := MaterializeContext(t.Context(), nil, nil, MaterializeContextRequest{
		WorktreePath: repoDir,
		Clear:        true,
	})
	if err != nil || !resClear.Cleared || !resClear.PreservedManual {
		t.Fatalf("clear with manual suffix unexpected: %+v err=%v", resClear, err)
	}
	afterClearBytes, _ := os.ReadFile(res1.ContextFilePath)
	if strings.Contains(string(afterClearBytes), "KB-BOUNDARY-09") || !strings.Contains(string(afterClearBytes), "LOCAL-NOTE-71") {
		t.Fatalf("clear did not remove rules while keeping manual note:\n%s", string(afterClearBytes))
	}
	// Re-selecting after clear still works with safe mode and preserves manual note.
	resReadd, err := MaterializeContext(t.Context(), nil, nil, MaterializeContextRequest{
		WorktreePath: repoDir,
		Snippets:     []ContextSnippet{s1},
	})
	if err != nil || resReadd.SnippetCount != 1 || !resReadd.PreservedManual {
		t.Fatalf("re-select after clear failed: %+v err=%v", resReadd, err)
	}

	// Remove manual note by replacing cleanly, then Clear=true deletes context.md.
	if _, err := MaterializeContext(t.Context(), nil, nil, MaterializeContextRequest{
		WorktreePath: repoDir,
		Snippets:     []ContextSnippet{s1},
		Mode:         "replace",
	}); err != nil {
		t.Fatal(err)
	}
	resClearEmpty, err := MaterializeContext(t.Context(), nil, nil, MaterializeContextRequest{
		WorktreePath: repoDir,
		Clear:        true,
	})
	if err != nil || !resClearEmpty.Cleared || resClearEmpty.PreservedManual {
		t.Fatalf("unexpected empty clear result: %+v err=%v", resClearEmpty, err)
	}
	if _, err := os.Stat(res1.ContextFilePath); !os.IsNotExist(err) {
		t.Fatalf("expected context.md removed on clear without manual notes, stat err=%v", err)
	}
}

func TestRetest4b43d58dContextServerVerifyCatalogWarningsAndIsolation(t *testing.T) {
	t.Setenv("WEBUDDY_COMPANION_HOME", t.TempDir())
	t.Setenv("WEBUDDY_COMPANION_DISABLE_KEYRING", "1")

	repoA := initTempGitRepo(t)
	repoB := initTempGitRepo(t)

	cfg := DefaultConfig()
	cfg.ServerURL = "http://127.0.0.1:9999"
	cfg.APIToken = "test-tok"
	svc, err := NewService(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer svc.PTYs.CloseAll()

	var allowRule = true
	var unreachableRemote = false
	svc.API().http.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if unreachableRemote {
			return jsonResp(500, `{"error":"upstream down"}`), nil
		}
		if r.URL.Path == "/api/rules" {
			if !allowRule {
				return jsonResp(200, `{"ok":true,"rules":[]}`), nil
			}
			return jsonResp(200, `{"ok":true,"rules":[{"id":"r_auth","name":"远端规则","description":"desc","content":"远端规则正文","scope":"global","enabled":true}]}`), nil
		}
		if r.URL.Path == "/api/knowledge" {
			return jsonResp(200, `{"ok":true,"items":[]}`), nil
		}
		if strings.Contains(r.URL.Path, "/projects/proj_a/knowledge") {
			return jsonResp(200, `{"ok":true,"items":[{"id":"pk_a","title":"项目A机密规范","content":"仅项目A可用"}]}`), nil
		}
		if strings.Contains(r.URL.Path, "/projects/proj_b/knowledge") {
			return jsonResp(200, `{"ok":true,"items":[]}`), nil
		}
		return jsonResp(200, `{"ok":true,"items":[]}`), nil
	})

	wtA, err := svc.Worktrees.EnsureWorktree(t.Context(), EnsureWorktreeRequest{RepoPath: repoA, Branch: "wt-a", ProjectID: "proj_a", Title: "A"})
	if err != nil {
		t.Fatal(err)
	}
	wtB, err := svc.Worktrees.EnsureWorktree(t.Context(), EnsureWorktreeRequest{RepoPath: repoB, Branch: "wt-b", ProjectID: "proj_b", Title: "B"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := UpsertTasteAtom(TasteAtom{
		ID:         "local_taste_1",
		Dimension:  "coding_taste",
		SourceTool: "manual",
		Status:     "approved",
		Title:      "本地品味",
		Rule:       "LOCAL-TASTE-ONLY",
	}); err != nil {
		t.Fatal(err)
	}

	ts := httptest.NewServer(NewServer(svc))
	defer ts.Close()

	postMat := func(body any) (int, map[string]any) {
		raw, _ := json.Marshal(body)
		resp, err := http.Post(ts.URL+"/api/context/materialize", "application/json", bytes.NewReader(raw))
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var out map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&out)
		return resp.StatusCode, out
	}

	// 1. Unrelated remote outage warning does NOT block writing local approved taste snippet.
	unreachableRemote = true
	status, out := postMat(MaterializeContextRequest{
		WorktreeID:    wtA.ID,
		ProjectID:     "proj_a",
		SelectedKeys:  []string{"taste:local_taste_1"},
		VerifyCatalog: true,
		Snippets:      []ContextSnippet{{ID: "local_taste_1", Source: "taste", Title: "本地品味", Content: "stale"}},
	})
	if status != 200 || out["ok"] != true {
		t.Fatalf("expected 200 for local taste despite remote warning, got status=%d out=%+v", status, out)
	}

	// 2. Selecting a rule when remote rules source fails returns 409 context_selection_unavailable and leaves disk untouched.
	ctxAPath := filepath.Join(wtA.Path, ".webuddy", "context.md")
	beforeBytes, _ := os.ReadFile(ctxAPath)
	status, out = postMat(MaterializeContextRequest{
		WorktreeID:    wtA.ID,
		ProjectID:     "proj_a",
		SelectedKeys:  []string{"taste:local_taste_1", "rule:r_auth"},
		VerifyCatalog: true,
		Snippets: []ContextSnippet{
			{ID: "local_taste_1", Source: "taste", Title: "本地品味", Content: "LOCAL-TASTE-ONLY"},
			{ID: "r_auth", Source: "rule", Title: "远端规则", Content: "old"},
		},
	})
	if status != 409 || out["code"] != "context_selection_unavailable" || out["fileModified"] != false {
		t.Fatalf("expected 409 context_selection_unavailable, got status=%d out=%+v", status, out)
	}
	afterBytes, _ := os.ReadFile(ctxAPath)
	if !bytes.Equal(beforeBytes, afterBytes) {
		t.Fatal("failed catalog verification altered context.md")
	}

	// 3. When rule is deleted/revoked (not warned), VerifyCatalog=true returns 409 context_selection_unavailable.
	unreachableRemote = false
	allowRule = false
	status, out = postMat(MaterializeContextRequest{
		WorktreeID:    wtA.ID,
		ProjectID:     "proj_a",
		SelectedKeys:  []string{"rule:r_auth"},
		VerifyCatalog: true,
	})
	if status != 409 || out["code"] != "context_selection_unavailable" {
		t.Fatalf("expected 409 on revoked rule, got status=%d out=%+v", status, out)
	}

	// 4. Incomplete SelectedKeys (e.g. client dropped hidden item before POST) returns 409 incomplete_context_selection.
	status, out = postMat(MaterializeContextRequest{
		WorktreeID:   wtA.ID,
		SelectedKeys: []string{"taste:local_taste_1", "taste:missing_hidden"},
		Snippets:     []ContextSnippet{{ID: "local_taste_1", Source: "taste", Title: "本地品味", Content: "LOCAL-TASTE-ONLY"}},
	})
	if status != 409 || out["code"] != "incomplete_context_selection" {
		t.Fatalf("expected 409 incomplete_context_selection, got status=%d out=%+v", status, out)
	}

	// 5. Cross-project isolation: proj_b worktree cannot carry proj_a's projectId or project_kb item.
	status, out = postMat(MaterializeContextRequest{
		WorktreeID:    wtB.ID,
		ProjectID:     "proj_a",
		SelectedKeys:  []string{"taste:local_taste_1"},
		VerifyCatalog: true,
	})
	if status != 409 || out["code"] != "worktree_project_mismatch" {
		t.Fatalf("expected 409 worktree_project_mismatch, got status=%d out=%+v", status, out)
	}
	status, out = postMat(MaterializeContextRequest{
		WorktreeID:    wtB.ID,
		ProjectID:     "proj_b",
		SelectedKeys:  []string{"project_kb:pk_a"},
		VerifyCatalog: true,
		Snippets:      []ContextSnippet{{ID: "pk_a", Source: "project_kb", Title: "项目A机密规范", Content: "仅项目A可用"}},
	})
	if status != 409 || out["code"] != "context_selection_unavailable" {
		t.Fatalf("expected 409 cross-project kb rejection, got status=%d out=%+v", status, out)
	}

	// 6. PTY injection guard: rejected empty/missing materialize does NOT inject into PTY, while valid write injects cleanly.
	t.Setenv("SHELL", "/bin/sh")
	ptySess, err := svc.PTYs.Start(wtA.ID, wtA.Path, "shell", "", 80, 24)
	if err != nil {
		t.Fatal(err)
	}
	sess, ok := svc.PTYs.Get(ptySess.ID)
	if !ok {
		t.Fatal("missing pty session")
	}

	// Mismatched worktreeId with empty snippets and VerifyCatalog still fails with session_worktree_mismatch.
	status, out = postMat(MaterializeContextRequest{
		WorktreeID:      wtB.ID,
		VerifyCatalog:   true,
		InjectSessionID: ptySess.ID,
		Snippets:        nil,
	})
	if status != 409 || out["code"] != "session_worktree_mismatch" {
		t.Fatalf("expected 409 session_worktree_mismatch before empty-selection check, got status=%d out=%+v", status, out)
	}

	status, _ = postMat(MaterializeContextRequest{
		WorktreeID:      wtA.ID,
		ProjectID:       "proj_a",
		VerifyCatalog:   true,
		InjectSessionID: ptySess.ID,
		Snippets:        nil,
	})
	if status != 409 {
		t.Fatalf("expected 409 on empty inject materialize, got %d", status)
	}
	time.Sleep(150 * time.Millisecond)
	rawBefore := strings.ReplaceAll(strings.ReplaceAll(string(sess.SnapshotOutput()), " \r", ""), "\r", "")
	if cnt := strings.Count(rawBefore, "请先阅读并严格遵循工作区 .webuddy/context.md"); cnt != 0 {
		t.Fatalf("rejected materialize injected %d times into PTY", cnt)
	}

	status, out = postMat(MaterializeContextRequest{
		WorktreeID:      wtA.ID,
		ProjectID:       "proj_a",
		VerifyCatalog:   true,
		SelectedKeys:    []string{"taste:local_taste_1"},
		InjectSessionID: ptySess.ID,
		Mode:            "replace",
	})
	if status != 200 {
		t.Fatalf("expected 200 on valid inject materialize, got %d out=%+v", status, out)
	}
	resMap, _ := out["result"].(map[string]any)
	if resMap["injectedSessionId"] != ptySess.ID || resMap["snippetCount"] != float64(1) {
		t.Fatalf("unexpected inject result: %+v", resMap)
	}
	foundInject := false
	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); {
		rawOut := strings.ReplaceAll(strings.ReplaceAll(string(sess.SnapshotOutput()), " \r", ""), "\r", "")
		if strings.Count(rawOut, "请先阅读并严格遵循工作区 .webuddy/context.md") >= 1 {
			foundInject = true
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if !foundInject {
		t.Fatalf("expected injection pointer in PTY snapshot, got %q", string(sess.SnapshotOutput()))
	}
	_ = svc.PTYs.Kill(ptySess.ID)
	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); {
		if sess.Summary().State == "exited" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	time.Sleep(50 * time.Millisecond)

	// 7. Token budget truncation accurately reports RequestedCount = SnippetCount + OmittedCount.
	var bigSnippets []ContextSnippet
	for i := range 200 {
		bigSnippets = append(bigSnippets, ContextSnippet{Source: "rule", ID: fmt.Sprintf("b%d", i), Content: strings.Repeat("规", 1200)})
	}
	resTrunc, err := MaterializeContext(t.Context(), nil, nil, MaterializeContextRequest{
		WorktreePath: t.TempDir(),
		Snippets:     bigSnippets,
	})
	if err != nil {
		t.Fatal(err)
	}
	if resTrunc.RequestedCount != 200 || resTrunc.OmittedCount <= 0 || resTrunc.SnippetCount+resTrunc.OmittedCount != 200 {
		t.Fatalf("unexpected truncation accounting: %+v", resTrunc)
	}
}
