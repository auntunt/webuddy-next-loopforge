package companion

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func initMarkedGitRepo(t *testing.T, dir, marker string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := runGit(t.Context(), "", "init", "-q", "-b", "main", dir); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "PROJECT.txt"), []byte(marker+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := runGit(t.Context(), dir, "add", "."); err != nil {
		t.Fatal(err)
	}
	if err := runGit(t.Context(), dir, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "-q", "-m", "init "+marker); err != nil {
		t.Fatal(err)
	}
	return dir
}

func fileCloneURL(dir string) string {
	return (&url.URL{Scheme: "file", Path: filepath.ToSlash(dir)}).String()
}

func TestRetest47c3b4c6CloneCacheIsolationAndOriginGuard(t *testing.T) {
	// Credential-stripping & namespace preservation check.
	pNorm := normalizeCloneURLForIdentity("https://alice:secret@Git.Example.Invalid/P/orders.git/")
	qNorm := normalizeCloneURLForIdentity("https://bob:other@git.example.invalid/Q/orders.git")
	if pNorm == qNorm {
		t.Fatalf("distinct namespaces collapsed: %q vs %q", pNorm, qNorm)
	}
	if strings.Contains(pNorm, "secret") || strings.Contains(redactCloneURL("https://alice:secret@git.example.invalid/P/orders.git"), "secret") {
		t.Fatalf("credentials leaked in normalized/redacted URL: %q", pNorm)
	}

	root := t.TempDir()
	repoP := initMarkedGitRepo(t, filepath.Join(root, "P", "orders"), "P")
	repoQ := initMarkedGitRepo(t, filepath.Join(root, "Q", "orders"), "Q")
	urlP, urlQ := fileCloneURL(repoP), fileCloneURL(repoQ)

	svc := workspaceService(t)
	// Seed a legacy short-name cache directory pointing to P/orders to verify non-destructive migration.
	legacyCache := filepath.Join(svc.Config().RepoCacheRoot, "orders")
	if err := os.MkdirAll(filepath.Dir(legacyCache), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := runGit(t.Context(), "", "clone", "--", urlP, legacyCache); err != nil {
		t.Fatal(err)
	}

	wp, err := svc.Worktrees.EnsureWorktree(t.Context(), EnsureWorktreeRequest{
		ProjectID:  "proj-p",
		Title:      "P 订单",
		CloneURL:   urlP,
		Branch:     "monthly-export",
		BaseBranch: "main",
		Prompt:     "P-notes-118",
	})
	if err != nil {
		t.Fatalf("EnsureWorktree(P) failed: %v", err)
	}
	wq, err := svc.Worktrees.EnsureWorktree(t.Context(), EnsureWorktreeRequest{
		ProjectID:  "proj-q",
		Title:      "Q 订单",
		CloneURL:   urlQ,
		Branch:     "monthly-export",
		BaseBranch: "main",
		Prompt:     "Q-notes-733",
	})
	if err != nil {
		t.Fatalf("EnsureWorktree(Q) failed: %v", err)
	}

	if wp.ID == wq.ID || canonicalPath(wp.Path) == canonicalPath(wq.Path) {
		t.Fatalf("P and Q collided: P=%+v Q=%+v", wp, wq)
	}
	if canonicalPath(wp.RepoPath) == canonicalPath(wq.RepoPath) {
		t.Fatalf("P and Q shared clone cache repo: %s", wp.RepoPath)
	}
	// Legacy P cache must remain untouched.
	if _, err := os.Stat(filepath.Join(legacyCache, ".git")); err != nil {
		t.Fatalf("legacy cache should be preserved, got %v", err)
	}
	pMark, _ := os.ReadFile(filepath.Join(wp.Path, "PROJECT.txt"))
	qMark, _ := os.ReadFile(filepath.Join(wq.Path, "PROJECT.txt"))
	if strings.TrimSpace(string(pMark)) != "P" || strings.TrimSpace(string(qMark)) != "Q" {
		t.Fatalf("unexpected project markers: P=%q Q=%q", string(pMark), string(qMark))
	}
	pHead, _ := gitOutput(t.Context(), repoP, "rev-parse", "HEAD")
	qHead, _ := gitOutput(t.Context(), repoQ, "rev-parse", "HEAD")
	wpHead, _ := gitOutput(t.Context(), wp.Path, "rev-parse", "HEAD")
	wqHead, _ := gitOutput(t.Context(), wq.Path, "rev-parse", "HEAD")
	if strings.TrimSpace(wpHead) != strings.TrimSpace(pHead) || strings.TrimSpace(wqHead) != strings.TrimSpace(qHead) {
		t.Fatalf("HEAD mismatch: P(%s vs %s) Q(%s vs %s)", wpHead, pHead, wqHead, qHead)
	}
	if err := svc.Worktrees.VerifyIdentity(t.Context(), wq); err != nil {
		t.Fatalf("VerifyIdentity(Q) failed: %v", err)
	}
	// Tampering Q's origin to P must be rejected before write/launch.
	if err := runGit(t.Context(), wq.Path, "remote", "set-url", "origin", urlP); err != nil {
		t.Fatal(err)
	}
	if err := svc.Worktrees.VerifyIdentity(t.Context(), wq); err == nil {
		t.Fatalf("expected VerifyIdentity to reject tampered origin")
	}
}

func TestRetest47c3b4c6PhysicalWorktreeExclusivityBranchDriftAndHandoffVerify(t *testing.T) {
	root := t.TempDir()
	repoP := initMarkedGitRepo(t, filepath.Join(root, "P", "orders"), "P")
	svc := workspaceService(t)

	wp, err := svc.Worktrees.EnsureWorktree(t.Context(), EnsureWorktreeRequest{
		ProjectID:  "proj-p",
		Title:      "P 订单",
		RepoPath:   repoP,
		Branch:     "monthly-export",
		BaseBranch: "main",
		Prompt:     "P 独有交接 P-notes-118",
	})
	if err != nil {
		t.Fatal(err)
	}
	origHandoff, _ := os.ReadFile(wp.HandoffPath)

	// 1. Simulate legacy 614e13f5 registration ID & empty GitCommonDir.
	legacyID := "orders--monthly-export--monthly-export"
	legacyEntry := *wp
	legacyEntry.ID = legacyID
	legacyEntry.GitCommonDir = ""
	svc.Worktrees.mu.Lock()
	delete(svc.Worktrees.entries, wp.ID)
	svc.Worktrees.entries[legacyID] = legacyEntry
	svc.Worktrees.mu.Unlock()

	// Q trying to bind the same physical path must be rejected and preserve P's handoff.
	if _, err := svc.Worktrees.EnsureWorktree(t.Context(), EnsureWorktreeRequest{
		ProjectID:  "proj-q",
		Title:      "Q 订单",
		RepoPath:   repoP,
		Branch:     "monthly-export",
		BaseBranch: "main",
		Prompt:     "Q 独有交接 Q-notes-733",
	}); err == nil {
		t.Fatalf("expected cross-project physical worktree rebind after upgrade to be rejected")
	}
	afterRejectHandoff, _ := os.ReadFile(wp.HandoffPath)
	if string(afterRejectHandoff) != string(origHandoff) {
		t.Fatalf("P handoff modified after rejected Q bind")
	}

	// Same-project P re-opening after upgrade must migrate in place, keeping exactly 1 entry.
	migrated, err := svc.Worktrees.EnsureWorktree(t.Context(), EnsureWorktreeRequest{
		ProjectID:  "proj-p",
		Title:      "P 订单",
		RepoPath:   repoP,
		Branch:     "monthly-export",
		BaseBranch: "main",
		Prompt:     "P 独有交接 P-notes-118",
	})
	if err != nil {
		t.Fatalf("same-project upgrade reopen failed: %v", err)
	}
	if len(svc.Worktrees.List(t.Context(), nil)) != 1 {
		t.Fatalf("expected 1 worktree after legacy migration, got %d", len(svc.Worktrees.List(t.Context(), nil)))
	}

	// Control: same repo with a DIFFERENT branch creates an independent physical worktree cleanly.
	wqSplit, err := svc.Worktrees.EnsureWorktree(t.Context(), EnsureWorktreeRequest{
		ProjectID:  "proj-q",
		Title:      "Q 独立分支",
		RepoPath:   repoP,
		Branch:     "weekly-export",
		BaseBranch: "main",
		Prompt:     "Q 独有交接 Q-notes-733",
	})
	if err != nil {
		t.Fatalf("same-repo independent branch worktree failed: %v", err)
	}
	if canonicalPath(wqSplit.Path) == canonicalPath(migrated.Path) {
		t.Fatalf("expected separate physical worktree for different branch")
	}

	// 2. Simulate external IDE branch switch on P (monthly-export -> release).
	if err := runGit(t.Context(), migrated.Path, "switch", "-q", "-c", "release"); err != nil {
		t.Fatal(err)
	}
	// Q requesting branch "release" on the same repo hits P's physical directory and must be rejected.
	if _, err := svc.Worktrees.EnsureWorktree(t.Context(), EnsureWorktreeRequest{
		ProjectID:  "proj-q",
		Title:      "Q 冲突分支",
		RepoPath:   repoP,
		Branch:     "release",
		BaseBranch: "main",
		Prompt:     "Q 独有交接 Q-notes-733",
	}); err == nil {
		t.Fatalf("expected branch-switched physical worktree conflict with Q to be rejected")
	}
	// Launching PTY or materializing context on drifted P must return 409 worktree_branch_mismatch.
	h := NewServer(svc)
	var conflict struct {
		OK    bool   `json:"ok"`
		Code  string `json:"code"`
		Error string `json:"error"`
	}
	workspaceRequest(t, h, "POST", "/api/pty/sessions", map[string]any{
		"worktreeId": migrated.ID,
		"tool":       "codex",
	}, http.StatusConflict, &conflict)
	if conflict.Code != "worktree_branch_mismatch" {
		t.Fatalf("expected worktree_branch_mismatch, got %+v", conflict)
	}

	// 3. Switch P back to monthly-export, then tamper .webuddy-handoff.md with proj-q header;
	//    launching PTY must reject with 409 handoff_identity_mismatch and never start CLI.
	if err := runGit(t.Context(), migrated.Path, "switch", "-q", "monthly-export"); err != nil {
		t.Fatal(err)
	}
	tampered := "# Webuddy Local Handoff Context\n\n- **Project**: `proj-q`\n- **Branch**: `monthly-export`\n\n## Initial Instructions\n\nQ-notes-733\n"
	if err := os.WriteFile(migrated.HandoffPath, []byte(tampered), 0o600); err != nil {
		t.Fatal(err)
	}
	var handoffConflict struct {
		OK    bool   `json:"ok"`
		Code  string `json:"code"`
		Error string `json:"error"`
	}
	workspaceRequest(t, h, "POST", "/api/pty/sessions", map[string]any{
		"worktreeId": migrated.ID,
		"tool":       "claude",
	}, http.StatusConflict, &handoffConflict)
	if handoffConflict.Code != "handoff_identity_mismatch" {
		t.Fatalf("expected handoff_identity_mismatch, got %+v", handoffConflict)
	}
}

func TestRetest47c3b4c6ManualWorktreeAuthorizedProjectInference(t *testing.T) {
	root := t.TempDir()
	repoP := initMarkedGitRepo(t, filepath.Join(root, "P", "orders"), "P")
	repoQ := initMarkedGitRepo(t, filepath.Join(root, "Q", "orders"), "Q")
	repoR := initMarkedGitRepo(t, filepath.Join(root, "R", "orders"), "R")
	repoAmbig := initMarkedGitRepo(t, filepath.Join(root, "S", "shared"), "S")

	// Mock remote server authorizing proj-p and proj-q (and NOT proj-secret).
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/health":
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
		case "/api/auth/current":
			_ = json.NewEncoder(w).Encode(map[string]any{"user": map[string]any{"id": 1, "loginName": "alice", "isGuest": false}})
		case "/api/projects":
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"id": "proj-p", "key": "P", "name": "P"},
				{"id": "proj-q", "key": "Q", "name": "Q"},
			})
		case "/api/repositories":
			_ = json.NewEncoder(w).Encode([]map[string]any{})
		case "/api/issues", "/api/reviews", "/api/runs":
			_ = json.NewEncoder(w).Encode([]any{})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer ts.Close()

	svc := workspaceService(t)
	cfg := svc.Config()
	cfg.ServerURL = ts.URL
	cfg.APIToken = "test-pat-token"
	cfg.RepoPaths = map[string]string{
		"proj-p":      repoP,
		"proj-q":      repoQ,
		"proj-secret": repoR,
		"ambig-1":     repoAmbig,
	}
	if err := svc.UpdateConfig(cfg); err != nil {
		t.Fatal(err)
	}
	h := NewServer(svc)

	// 1. Unique authorized mapping -> auto-associates proj-q (NOT proj-p).
	var resQ struct {
		OK       bool          `json:"ok"`
		Worktree WorktreeEntry `json:"worktree"`
	}
	workspaceRequest(t, h, "POST", "/api/worktrees", map[string]any{
		"repoPath":   repoQ,
		"branch":     "manual-q",
		"baseBranch": "main",
	}, http.StatusOK, &resQ)
	if resQ.Worktree.ProjectID != "proj-q" {
		t.Fatalf("expected manual worktree for Q to bind proj-q, got %q", resQ.Worktree.ProjectID)
	}

	// 2. Explicit localOnly=true preserves pure local mode even when mapping exists.
	var resLocal struct {
		OK       bool          `json:"ok"`
		Worktree WorktreeEntry `json:"worktree"`
	}
	workspaceRequest(t, h, "POST", "/api/worktrees", map[string]any{
		"repoPath":   repoQ,
		"branch":     "manual-q-local",
		"baseBranch": "main",
		"localOnly":  true,
	}, http.StatusOK, &resLocal)
	if resLocal.Worktree.ProjectID != "" {
		t.Fatalf("expected localOnly worktree to stay unbound, got %q", resLocal.Worktree.ProjectID)
	}

	// 3. Unauthorized mapping / same basename "orders" (R/orders) must NOT infer proj-p, proj-q, or proj-secret.
	var resR struct {
		OK       bool          `json:"ok"`
		Worktree WorktreeEntry `json:"worktree"`
	}
	workspaceRequest(t, h, "POST", "/api/worktrees", map[string]any{
		"repoPath":   repoR,
		"branch":     "manual-r",
		"baseBranch": "main",
	}, http.StatusOK, &resR)
	if resR.Worktree.ProjectID != "" {
		t.Fatalf("unauthorized / basename-only repo must stay unbound, got %q", resR.Worktree.ProjectID)
	}

	// 4. Ambiguous mapping (two authorized projects pointing to same repo) must NOT guess.
	cfg = svc.Config()
	cfg.RepoPaths["proj-p"] = repoAmbig
	cfg.RepoPaths["proj-q"] = repoAmbig
	if err := svc.UpdateConfig(cfg); err != nil {
		t.Fatal(err)
	}
	var resAmbig struct {
		OK       bool          `json:"ok"`
		Worktree WorktreeEntry `json:"worktree"`
	}
	workspaceRequest(t, h, "POST", "/api/worktrees", map[string]any{
		"repoPath":   repoAmbig,
		"branch":     "manual-ambig",
		"baseBranch": "main",
	}, http.StatusOK, &resAmbig)
	if resAmbig.Worktree.ProjectID != "" {
		t.Fatalf("ambiguous repo mapping must stay unbound, got %q", resAmbig.Worktree.ProjectID)
	}
}

func TestRetest47c3b4c6OversizedMultibytePromptUsesStdinAndVerifiesDigest(t *testing.T) {
	root := t.TempDir()
	ws := initMarkedGitRepo(t, filepath.Join(root, "orders-p"), "P")
	binDir := filepath.Join(root, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	logFile := filepath.Join(root, "invocations.jsonl")
	stubScript := `#!/usr/bin/env python3
import hashlib, json, os, sys
args = sys.argv[1:]
stdin_text = sys.stdin.read() if not sys.stdin.isatty() else ""
rec = {
    "bin": os.path.basename(sys.argv[0]),
    "args": args,
    "max_arg_bytes": max((len(a.encode("utf-8")) for a in args), default=0),
    "stdin_len": len(stdin_text.encode("utf-8")),
    "stdin_sha256": hashlib.sha256(stdin_text.encode("utf-8")).hexdigest() if stdin_text else "",
    "stdin_tail": stdin_text[-64:] if stdin_text else "",
    "stdin_end_count": stdin_text.count("END-CHECK-54 仅已核验"),
    "arg_end_count": args[-1].count("END-CHECK-54 仅已核验") if args else 0,
}
with open(os.environ["WB_STUB_LOG"], "a", encoding="utf-8") as f:
    f.write(json.dumps(rec, ensure_ascii=False) + "\n")
print("交付已生成。")
`
	for _, name := range []string{"codex", "claude"} {
		p := filepath.Join(binDir, name)
		if err := os.WriteFile(p, []byte(stubScript), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	origCodex := astraCodexBin
	astraCodexBin = filepath.Join(binDir, "codex")
	t.Cleanup(func() { astraCodexBin = origCodex })
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("WB_STUB_LOG", logFile)

	makeRule := func(i int) string {
		head := "LONG-START 发票字段。"
		tail := "END-CHECK-54 仅已核验"
		return head + strings.Repeat("参", 16000-len([]rune(head))-len([]rune(tail))) + tail
	}
	// 3 x 16,000 CJK chars ≈ 144 KB UTF-8 (> Linux 128 KiB MAX_ARG_STRLEN).
	bigPrompt := "# 协作议题：本周订单导出规范\n\n" + makeRule(0) + "\n\n" + makeRule(1) + "\n\n" + makeRule(2)
	if len(bigPrompt) <= 131072 {
		t.Fatalf("expected multibyte prompt > 128 KiB UTF-8, got %d bytes", len(bigPrompt))
	}
	wantSum := sha256.Sum256([]byte(bigPrompt))
	wantHex := hex.EncodeToString(wantSum[:])

	base := CaptureWorkspaceBaseline(ws)

	// 1. codex exec uses stdin + managed prompt file, never puts 144 KB in argv!
	out, err := runLoop(t.Context(), CollabLoopState{
		Tool:           "codex",
		WorkspacePath:  ws,
		GoalPrompt:     bigPrompt,
		MaxDurationSec: 30,
		StartedAt:      time.Now().UTC(),
	})
	if err != nil {
		t.Fatalf("codex exec oversized prompt failed: %v (out=%q)", err, out)
	}
	// 2. claude -p also uses stdin + managed prompt file cleanly!
	out2, err := runLoop(t.Context(), CollabLoopState{
		Tool:           "claude",
		WorkspacePath:  ws,
		GoalPrompt:     bigPrompt,
		MaxDurationSec: 30,
		StartedAt:      time.Now().UTC(),
	})
	if err != nil {
		t.Fatalf("claude -p oversized prompt failed: %v (out=%q)", err, out2)
	}

	// Verify managed prompt file matches SHA-256 and is ignored by deliverable diff!
	managedRaw, err := os.ReadFile(filepath.Join(ws, ".webuddy", "loop-prompt.md"))
	if err != nil {
		t.Fatalf("read managed prompt file: %v", err)
	}
	managedSum := sha256.Sum256(managedRaw)
	if hex.EncodeToString(managedSum[:]) != wantHex {
		t.Fatalf("managed prompt sha256 mismatch")
	}
	if diffFiles := DiffWorkspaceSinceBaseline(ws, base); len(diffFiles) != 0 {
		t.Fatalf("managed prompt file leaked into deliverable diff: %+v", diffFiles)
	}

	// 3. codex queue (argv-only --message) fails pre-flight BEFORE spawning, with 0 spawns!
	_, errQueue := runLoop(t.Context(), CollabLoopState{
		Tool:           "codex",
		ThreadID:       "thread_abc",
		WorkspacePath:  ws,
		GoalPrompt:     bigPrompt,
		MaxDurationSec: 30,
		StartedAt:      time.Now().UTC(),
	})
	if !errors.Is(errQueue, errPromptTooLargeForArgv) {
		t.Fatalf("expected errPromptTooLargeForArgv for oversized codex queue, got %v", errQueue)
	}

	// 4. Control (cjkcontrol: 2 x 16,000 CJK chars ≈ 96 KB UTF-8): fits under 104 KiB and passes via argv.
	ctrlPrompt := "# 对照\n\n" + makeRule(0) + "\n\n" + makeRule(1)
	if _, err := runLoop(t.Context(), CollabLoopState{
		Tool:           "codex",
		WorkspacePath:  ws,
		GoalPrompt:     ctrlPrompt,
		MaxDurationSec: 30,
		StartedAt:      time.Now().UTC(),
	}); err != nil {
		t.Fatalf("cjkcontrol prompt failed: %v", err)
	}

	rawLines, err := os.ReadFile(logFile)
	if err != nil {
		t.Fatalf("read stub log: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(rawLines)), "\n")
	if len(lines) != 3 {
		t.Fatalf("expected exactly 3 spawns (codex exec stdin, claude stdin, codex argv control; 0 for codex queue), got %d", len(lines))
	}
	type stubRec struct {
		Bin           string   `json:"bin"`
		Args          []string `json:"args"`
		MaxArgBytes   int      `json:"max_arg_bytes"`
		StdinLen      int      `json:"stdin_len"`
		StdinSHA256   string   `json:"stdin_sha256"`
		StdinTail     string   `json:"stdin_tail"`
		StdinEndCount int      `json:"stdin_end_count"`
		ArgEndCount   int      `json:"arg_end_count"`
	}
	var recs [3]stubRec
	for i, ln := range lines {
		if err := json.Unmarshal([]byte(ln), &recs[i]); err != nil {
			t.Fatalf("parse log line %d: %v", i, err)
		}
	}
	// Check codex exec stdin record
	if recs[0].Bin != "codex" || recs[0].MaxArgBytes > 1024 || recs[0].StdinSHA256 != wantHex || recs[0].StdinEndCount != 3 || !strings.HasSuffix(recs[0].StdinTail, "END-CHECK-54 仅已核验") {
		t.Fatalf("codex exec stdin verification failed: %+v", recs[0])
	}
	// Check claude -p stdin record
	if recs[1].Bin != "claude" || recs[1].MaxArgBytes > 1024 || recs[1].StdinSHA256 != wantHex || recs[1].StdinEndCount != 3 || !strings.HasSuffix(recs[1].StdinTail, "END-CHECK-54 仅已核验") {
		t.Fatalf("claude -p stdin verification failed: %+v", recs[1])
	}
	// Check cjkcontrol argv record
	if recs[2].Bin != "codex" || recs[2].ArgEndCount != 2 || recs[2].StdinLen != 0 {
		t.Fatalf("cjkcontrol argv verification failed: %+v", recs[2])
	}
}
