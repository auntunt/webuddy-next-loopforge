package companion

import (
	"agentflow/internal/domain"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func runGitTakeoverTest(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v in %s failed: %v\n%s", args, dir, err, string(out))
	}
	return strings.TrimSpace(string(out))
}

func setupTwoDeviceRepos(t *testing.T, targetBranch string) (bare, dutyRepo, localRepo, baselineSHA string) {
	t.Helper()
	tmp := t.TempDir()
	bare = filepath.Join(tmp, "origin.git")
	dutyRepo = filepath.Join(tmp, "duty-wexam")
	localRepo = filepath.Join(tmp, "local-wexam")

	runGitTakeoverTest(t, tmp, "init", "--bare", "-b", targetBranch, bare)
	runGitTakeoverTest(t, tmp, "clone", "file://"+bare, dutyRepo)
	runGitTakeoverTest(t, dutyRepo, "config", "user.email", "duty@webuddy.local")
	runGitTakeoverTest(t, dutyRepo, "config", "user.name", "Duty Machine")

	if err := os.MkdirAll(filepath.Join(dutyRepo, "server"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dutyRepo, "public", "js"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dutyRepo, "server", "grading.js"), []byte("exports.floor = 0.5;\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dutyRepo, "public", "js", "exam.js"), []byte("// baseline exam js\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitTakeoverTest(t, dutyRepo, "add", ".")
	runGitTakeoverTest(t, dutyRepo, "commit", "-m", "baseline vnet")
	runGitTakeoverTest(t, dutyRepo, "push", "-u", "origin", targetBranch)
	baselineSHA = runGitTakeoverTest(t, dutyRepo, "rev-parse", "HEAD")

	// Local machine clones only baseline targetBranch (does NOT have V1 changes yet).
	runGitTakeoverTest(t, tmp, "clone", "file://"+bare, localRepo)
	runGitTakeoverTest(t, localRepo, "config", "user.email", "linxi@webuddy.local")
	runGitTakeoverTest(t, localRepo, "config", "user.name", "Linxi")
	return bare, dutyRepo, localRepo, baselineSHA
}

func newTestCompanionService(t *testing.T, name string) *Service {
	t.Helper()
	home := t.TempDir()
	t.Setenv("WEBUDDY_COMPANION_HOME", home)
	t.Setenv("WEBUDDY_COMPANION_DISABLE_KEYRING", "1")
	cfg := DefaultConfig()
	cfg.DeviceID = "dev-" + name
	cfg.DeviceName = name
	cfg.WorktreeRoot = filepath.Join(home, "worktrees")
	cfg.RepoCacheRoot = filepath.Join(home, "repos")
	svc, err := NewService(cfg)
	if err != nil {
		t.Fatalf("NewService(%s): %v", name, err)
	}
	return svc
}

func TestTakeoverFreeze_PositiveControls_GitRefArchiveAndPatch(t *testing.T) {
	ctx := context.Background()
	_, dutyRepo, localRepo, baselineSHA := setupTwoDeviceRepos(t, "vnet")

	// Duty machine creates V1 changes that do NOT exist on origin/vnet:
	// 1) modified tracked file, 2) newly created business file, 3) uncommitted handoff markdown (MUST stay outside tree!).
	if err := os.WriteFile(filepath.Join(dutyRepo, "server", "grading.js"), []byte("exports.floor = (cnLen >= 10 ? 0.5 : 0);\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dutyRepo, "public", "js", "drop_guard.js"), []byte("export function blockDrop(el) { el.addEventListener('drop', e => e.preventDefault()); }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dutyRepo, ".webuddy-handoff.md"), []byte("# internal handoff must not enter git tree\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	dutySvc := newTestCompanionService(t, "duty")
	frozen, err := dutySvc.FreezeCandidateSnapshot(ctx, FreezeCandidateRequest{
		WorktreePath:    dutyRepo,
		TopicID:         "topic-wexam-drop",
		CandidateID:     "cand-v1",
		VersionLabel:    "V1",
		ProjectID:       "proj-wexam",
		RepositoryID:    "repo-wexam",
		TargetBranch:    "vnet",
		BaselineCommit:  baselineSHA,
		OriginalPrompt:  "简答题禁止拖拽文字，保底分需满 10 个汉字",
		ReviewComments:  []string{"伊默意见：请把提示文案改成中文明确提示"},
		AppliedRules:    []domain.CollabRuleRef{{ID: "rule-1", Version: 2, Title: "不修改生产安全中间件"}},
		HandoffMarkdown: "V1 已完成基础拦截逻辑",
		PushRefToRemote: false, // test non-pushed transfer first via archive & patch, then push ref
	})
	if err != nil {
		t.Fatalf("FreezeCandidateSnapshot failed: %v", err)
	}

	if frozen.Manifest.FrozenCommitSHA == "" || frozen.Manifest.FrozenTreeSHA == "" {
		t.Fatalf("expected non-empty frozenCommitSHA and frozenTreeSHA: %+v", frozen.Manifest)
	}
	if frozen.Manifest.FrozenCommitSHA == baselineSHA {
		t.Fatalf("expected frozenCommitSHA to differ from baseline %s", baselineSHA)
	}
	// Verify handoff markdown is strictly outside the frozen business tree.
	lsTree := runGitTakeoverTest(t, dutyRepo, "ls-tree", "-r", "--name-only", frozen.Manifest.FrozenTreeSHA)
	if strings.Contains(lsTree, ".webuddy") || strings.Contains(lsTree, "handoff") {
		t.Fatalf("handoff markdown leaked into frozenTreeSHA:\n%s", lsTree)
	}
	if !strings.Contains(lsTree, "public/js/drop_guard.js") || !strings.Contains(lsTree, "server/grading.js") {
		t.Fatalf("expected V1 files in frozenTreeSHA:\n%s", lsTree)
	}
	if _, err := os.Stat(frozen.HandoffPath); err != nil {
		t.Fatalf("expected external handoff file at %s: %v", frozen.HandoffPath, err)
	}

	// Put a dirty uncommitted file in localRepo to ensure takeover NEVER overwrites dirty local files!
	dirtySentinel := filepath.Join(localRepo, "local_dirty_wip.txt")
	if err := os.WriteFile(dirtySentinel, []byte("DO NOT OVERWRITE MY LOCAL WIP\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	localSvc := newTestCompanionService(t, "linxi")

	// Positive Control A: Transfer via snapshot tar.gz archive (without pushing candidate ref to origin).
	t.Run("SnapshotArchive", func(t *testing.T) {
		modelCalls := 0
		res, err := localSvc.TakeoverFrozenCandidate(ctx, TakeoverFrozenCandidateRequest{
			Manifest:             frozen.Manifest,
			RepoPath:             localRepo,
			SnapshotArchiveBytes: frozen.SnapshotArchiveBytes,
			RunV2Model: func(_ context.Context, wtPath string) error {
				modelCalls++
				raw, rErr := os.ReadFile(filepath.Join(wtPath, "public", "js", "drop_guard.js"))
				if rErr != nil || !strings.Contains(string(raw), "blockDrop") {
					t.Fatalf("V2 worktree missing drop_guard.js: err=%v raw=%q", rErr, string(raw))
				}
				return nil
			},
		})
		if err != nil {
			t.Fatalf("TakeoverFrozenCandidate(archive) error: %v", err)
		}
		if res.Verification.Status != domain.TakeoverStatusVerified || !res.Verification.CanStartV2 || !res.Verification.TreeMatched {
			t.Fatalf("expected verified takeover, got %+v", res.Verification)
		}
		if res.Verification.ActualTreeSHA != frozen.Manifest.FrozenTreeSHA {
			t.Fatalf("tree SHA mismatch: got %s want %s", res.Verification.ActualTreeSHA, frozen.Manifest.FrozenTreeSHA)
		}
		if modelCalls != 1 || res.Verification.ModelCallsMade != 1 {
			t.Fatalf("expected 1 V2 model call after verification, got calls=%d reported=%d", modelCalls, res.Verification.ModelCallsMade)
		}
		// Verify original prompt, review comments, and applied rules preserved in handoff outside repo.
		handoffRaw, err := os.ReadFile(res.Verification.HandoffPath)
		if err != nil {
			t.Fatalf("read takeover handoff: %v", err)
		}
		if !strings.Contains(string(handoffRaw), "简答题禁止拖拽文字") || !strings.Contains(string(handoffRaw), "伊默意见") || !strings.Contains(string(handoffRaw), "rule-1@v2") {
			t.Fatalf("handoff missing prompt/comments/rules:\n%s", string(handoffRaw))
		}
		// Verify local dirty file was completely untouched!
		dirtyGot, err := os.ReadFile(dirtySentinel)
		if err != nil || string(dirtyGot) != "DO NOT OVERWRITE MY LOCAL WIP\n" {
			t.Fatalf("dirty local file was modified or lost: err=%v content=%q", err, string(dirtyGot))
		}
	})

	// Positive Control B: Transfer via verified baseline patch.
	t.Run("BaselinePatch", func(t *testing.T) {
		modelCalls := 0
		res, err := localSvc.TakeoverFrozenCandidate(ctx, TakeoverFrozenCandidateRequest{
			Manifest:      frozen.Manifest,
			RepoPath:      localRepo,
			BaselinePatch: frozen.BaselinePatch,
			RunV2Model: func(_ context.Context, _ string) error {
				modelCalls++
				return nil
			},
		})
		if err != nil {
			t.Fatalf("TakeoverFrozenCandidate(patch) error: %v", err)
		}
		if !res.Verification.CanStartV2 || res.Verification.ActualTreeSHA != frozen.Manifest.FrozenTreeSHA || modelCalls != 1 {
			t.Fatalf("patch takeover failed: %+v calls=%d", res.Verification, modelCalls)
		}
	})

	// Positive Control C: Transfer via controlled candidate Git ref pushed to origin (targetBranch vnet stays untouched!).
	t.Run("ControlledGitRef", func(t *testing.T) {
		frozenPushed, err := dutySvc.FreezeCandidateSnapshot(ctx, FreezeCandidateRequest{
			WorktreePath:    dutyRepo,
			TopicID:         "topic-wexam-drop",
			CandidateID:     "cand-v1-ref",
			VersionLabel:    "V1",
			ProjectID:       "proj-wexam",
			TargetBranch:    "vnet",
			BaselineCommit:  baselineSHA,
			PushRefToRemote: true,
		})
		if err != nil || !frozenPushed.RefPushedToRemote {
			t.Fatalf("FreezeCandidateSnapshot(pushRef) failed: pushed=%v err=%v", frozenPushed.RefPushedToRemote, err)
		}
		// Confirm origin/vnet was NOT moved!
		vnetHead := runGitTakeoverTest(t, dutyRepo, "rev-parse", "origin/vnet")
		if vnetHead != baselineSHA {
			t.Fatalf("controlled candidate ref push must NEVER move target branch vnet: got %s want %s", vnetHead, baselineSHA)
		}

		modelCalls := 0
		res, err := localSvc.TakeoverFrozenCandidate(ctx, TakeoverFrozenCandidateRequest{
			Manifest: frozenPushed.Manifest,
			RepoPath: localRepo,
			RunV2Model: func(_ context.Context, _ string) error {
				modelCalls++
				return nil
			},
		})
		if err != nil {
			t.Fatalf("TakeoverFrozenCandidate(git_ref) error: %v", err)
		}
		if res.TransferUsed != "git_ref" || !res.Verification.CanStartV2 || res.Verification.ActualTreeSHA != frozenPushed.Manifest.FrozenTreeSHA || modelCalls != 1 {
			t.Fatalf("git_ref takeover failed: transfer=%s ver=%+v calls=%d", res.TransferUsed, res.Verification, modelCalls)
		}
	})
}

func TestTakeoverFreeze_NegativeControls_StopsAtIncompleteWithZeroModelCalls(t *testing.T) {
	ctx := context.Background()
	_, dutyRepo, localRepo, baselineSHA := setupTwoDeviceRepos(t, "vnet")

	// Duty machine creates V1 with 2 changed files (NOT pushed to vnet).
	if err := os.WriteFile(filepath.Join(dutyRepo, "server", "grading.js"), []byte("exports.floor = 0;\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dutyRepo, "public", "js", "drop_guard.js"), []byte("export const guard = true;\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	dutySvc := newTestCompanionService(t, "duty-neg")
	frozen, err := dutySvc.FreezeCandidateSnapshot(ctx, FreezeCandidateRequest{
		WorktreePath:    dutyRepo,
		TopicID:         "topic-neg",
		CandidateID:     "cand-v1",
		VersionLabel:    "V1",
		TargetBranch:    "vnet",
		BaselineCommit:  baselineSHA,
		PushRefToRemote: false,
	})
	if err != nil {
		t.Fatalf("freeze failed: %v", err)
	}
	localSvc := newTestCompanionService(t, "linxi-neg")

	// Negative Control 1: Only branch + handoff markdown (no frozenCommitSHA / frozenTreeSHA).
	t.Run("BranchAndHandoffOnly", func(t *testing.T) {
		modelCalls := 0
		res, err := localSvc.TakeoverFrozenCandidate(ctx, TakeoverFrozenCandidateRequest{
			Manifest: domain.CandidateFreezeManifest{
				TopicID:         "topic-neg",
				CandidateID:     "cand-v1",
				Branch:          "vnet",
				TargetBranch:    "vnet",
				ChangedFiles:    []string{"server/grading.js", "public/js/drop_guard.js"},
				HandoffMarkdown: "# Only branch and markdown, no frozen tree!",
			},
			RepoPath: localRepo,
			RunV2Model: func(_ context.Context, _ string) error {
				modelCalls++
				return nil
			},
		})
		if err != nil {
			t.Fatalf("unexpected hard error: %v", err)
		}
		if res.Verification.Status != domain.TakeoverStatusIncomplete || res.Verification.DisplayLabel != "尚未取齐 V1" {
			t.Fatalf("expected 尚未取齐 V1, got %+v", res.Verification)
		}
		if res.Verification.CanStartV2 || !res.Verification.RefetchAvailable {
			t.Fatalf("expected CanStartV2=false & RefetchAvailable=true, got %+v", res.Verification)
		}
		if modelCalls != 0 || res.Verification.ModelCallsMade != 0 {
			t.Fatalf("negative control MUST have 0 model calls, got %d / %d", modelCalls, res.Verification.ModelCallsMade)
		}
	})

	// Negative Control 2: Missing 1 modified file (only branch exists locally, V1 files not transferred).
	t.Run("MissingOneModifiedFile", func(t *testing.T) {
		modelCalls := 0
		res, err := localSvc.TakeoverFrozenCandidate(ctx, TakeoverFrozenCandidateRequest{
			Manifest: frozen.Manifest, // expects drop_guard.js & updated grading.js, but neither archive nor ref was provided
			RepoPath: localRepo,
			RunV2Model: func(_ context.Context, _ string) error {
				modelCalls++
				return nil
			},
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if res.Verification.Status != domain.TakeoverStatusIncomplete || res.Verification.DisplayLabel != "尚未取齐 V1" {
			t.Fatalf("expected 尚未取齐 V1, got %+v", res.Verification)
		}
		if res.Verification.CanStartV2 || !res.Verification.RefetchAvailable {
			t.Fatalf("expected CanStartV2=false & RefetchAvailable=true, got %+v", res.Verification)
		}
		if len(res.Verification.MissingFiles) == 0 || !strings.Contains(strings.Join(res.Verification.MissingFiles, ","), "public/js/drop_guard.js") {
			t.Fatalf("expected missing file drop_guard.js reported, got %+v", res.Verification.MissingFiles)
		}
		if modelCalls != 0 || res.Verification.ModelCallsMade != 0 {
			t.Fatalf("expected 0 model calls on missing file, got %d / %d", modelCalls, res.Verification.ModelCallsMade)
		}
	})

	// Negative Control 3: Tree SHA mismatch (manifest expects tampered FrozenTreeSHA).
	t.Run("MismatchedTreeSHA", func(t *testing.T) {
		tampered := frozen.Manifest
		tampered.FrozenTreeSHA = "0000000000000000000000000000000000000000"
		modelCalls := 0
		res, err := localSvc.TakeoverFrozenCandidate(ctx, TakeoverFrozenCandidateRequest{
			Manifest:             tampered,
			RepoPath:             localRepo,
			SnapshotArchiveBytes: frozen.SnapshotArchiveBytes,
			RunV2Model: func(_ context.Context, _ string) error {
				modelCalls++
				return nil
			},
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if res.Verification.Status != domain.TakeoverStatusIncomplete || res.Verification.DisplayLabel != "尚未取齐 V1" || res.Verification.TreeMatched {
			t.Fatalf("expected tree mismatch -> 尚未取齐 V1, got %+v", res.Verification)
		}
		if res.Verification.CanStartV2 || !res.Verification.RefetchAvailable || modelCalls != 0 || res.Verification.ModelCallsMade != 0 {
			t.Fatalf("tree mismatch MUST block V2 with 0 model calls, got %+v calls=%d", res.Verification, modelCalls)
		}
	})

	// Negative Control 4: Cancelled task MUST NOT be revived.
	t.Run("CancelledTaskNotRevived", func(t *testing.T) {
		modelCalls := 0
		res, err := localSvc.TakeoverFrozenCandidate(ctx, TakeoverFrozenCandidateRequest{
			Manifest:             frozen.Manifest,
			RepoPath:             localRepo,
			SnapshotArchiveBytes: frozen.SnapshotArchiveBytes,
			TaskStatus:           "cancelled",
			RunV2Model: func(_ context.Context, _ string) error {
				modelCalls++
				return nil
			},
		})
		if err == nil || res.Verification.CanStartV2 || modelCalls != 0 {
			t.Fatalf("cancelled task MUST be rejected with 0 model calls: err=%v ver=%+v calls=%d", err, res.Verification, modelCalls)
		}
	})

	// Negative Control 5: Active/unfinished old execution blocks takeover until finished/handed off.
	t.Run("ActiveOldExecutionBlocked", func(t *testing.T) {
		modelCalls := 0
		res, err := localSvc.TakeoverFrozenCandidate(ctx, TakeoverFrozenCandidateRequest{
			Manifest:                frozen.Manifest,
			RepoPath:                localRepo,
			SnapshotArchiveBytes:    frozen.SnapshotArchiveBytes,
			ExistingExecutionActive: true,
			RunV2Model: func(_ context.Context, _ string) error {
				modelCalls++
				return nil
			},
		})
		if err == nil || res.Verification.CanStartV2 || modelCalls != 0 {
			t.Fatalf("active old execution MUST block takeover: err=%v ver=%+v calls=%d", err, res.Verification, modelCalls)
		}
	})

	// Negative -> Re-fetch Recovery Control: initial missing-file attempt stops at 「尚未取齐 V1」 (0 model calls),
	// then re-fetching the complete snapshot unlocks V2 cleanly with 1 model call.
	t.Run("RefetchAfterIncompleteUnlocksV2", func(t *testing.T) {
		modelCalls := 0
		first, err := localSvc.TakeoverFrozenCandidate(ctx, TakeoverFrozenCandidateRequest{
			Manifest: frozen.Manifest,
			RepoPath: localRepo,
			RunV2Model: func(_ context.Context, _ string) error {
				modelCalls++
				return nil
			},
		})
		if err != nil || first.Verification.CanStartV2 || !first.Verification.RefetchAvailable || modelCalls != 0 {
			t.Fatalf("first incomplete attempt should stop with refetch option & 0 model calls: err=%v ver=%+v calls=%d", err, first.Verification, modelCalls)
		}
		second, err := localSvc.TakeoverFrozenCandidate(ctx, TakeoverFrozenCandidateRequest{
			Manifest:             frozen.Manifest,
			RepoPath:             localRepo,
			SnapshotArchiveBytes: frozen.SnapshotArchiveBytes,
			RunV2Model: func(_ context.Context, _ string) error {
				modelCalls++
				return nil
			},
		})
		if err != nil || !second.Verification.CanStartV2 || second.Verification.ActualTreeSHA != frozen.Manifest.FrozenTreeSHA || modelCalls != 1 {
			t.Fatalf("re-fetch recovery failed: err=%v ver=%+v calls=%d", err, second.Verification, modelCalls)
		}
	})

	// Negative Control 6: Duplicate terminal guard — if a live PTY session already exists for this topic, do not spawn a duplicate.
	t.Run("DuplicateTerminalPrevented", func(t *testing.T) {
		localSvc.PTYs.mu.Lock()
		localSvc.PTYs.sessions["pty-existing-neg"] = &PTYSession{
			id:           "pty-existing-neg",
			topicID:      "topic-neg",
			worktreeID:   "wt-existing",
			worktreePath: localRepo,
			toolID:       "codex",
			exited:       false,
		}
		localSvc.PTYs.mu.Unlock()
		defer func() {
			localSvc.PTYs.mu.Lock()
			delete(localSvc.PTYs.sessions, "pty-existing-neg")
			localSvc.PTYs.mu.Unlock()
		}()

		modelCalls := 0
		res, err := localSvc.TakeoverFrozenCandidate(ctx, TakeoverFrozenCandidateRequest{
			Manifest:             frozen.Manifest,
			RepoPath:             localRepo,
			SnapshotArchiveBytes: frozen.SnapshotArchiveBytes,
			RunV2Model: func(_ context.Context, _ string) error {
				modelCalls++
				return nil
			},
		})
		if err == nil || res.Session == nil || res.Session.ID != "pty-existing-neg" || modelCalls != 0 {
			t.Fatalf("expected duplicate terminal to be blocked and existing session returned: err=%v sess=%+v calls=%d", err, res.Session, modelCalls)
		}
	})
}

func TestTakeoverFreeze_NonASCIIChineseFilenames(t *testing.T) {
	ctx := context.Background()
	_, dutyRepo, localRepo, baselineSHA := setupTwoDeviceRepos(t, "vnet")

	// Modify and create non-ASCII Chinese filenames (like real WExam docs/出题方案指导手册.md).
	docsDir := filepath.Join(dutyRepo, "docs")
	if err := os.MkdirAll(docsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	zhRel := "docs/出题方案指导手册.md"
	zhContent := "# 出题方案指导手册\n\n简答题禁止拖拽输入，保底分需满 10 个汉字。\n"
	if err := os.WriteFile(filepath.Join(dutyRepo, filepath.FromSlash(zhRel)), []byte(zhContent), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dutyRepo, "server", "grading.js"), []byte("exports.floor = (cn >= 10 ? 0.5 : 0);\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	dutySvc := newTestCompanionService(t, "duty-zh")
	frozen, err := dutySvc.FreezeCandidateSnapshot(ctx, FreezeCandidateRequest{
		WorktreePath:   dutyRepo,
		TopicID:        "topic-zh-doc",
		CandidateID:    "cand-v1-zh",
		VersionLabel:   "V1",
		ProjectID:      "proj-wexam",
		TargetBranch:   "vnet",
		BaselineCommit: baselineSHA,
	})
	if err != nil {
		t.Fatalf("FreezeCandidateSnapshot with Chinese filename failed: %v", err)
	}
	if _, ok := frozen.Manifest.KeyFileDigests[zhRel]; !ok {
		t.Fatalf("expected unquoted Chinese path %q in KeyFileDigests, got %+v", zhRel, frozen.Manifest.KeyFileDigests)
	}
	for k := range frozen.Manifest.KeyFileDigests {
		if strings.HasPrefix(k, `"`) || strings.Contains(k, `\345`) {
			t.Fatalf("octal-escaped path leaked into KeyFileDigests: %q", k)
		}
	}

	// Reconstruct V1 on local machine via snapshot archive & verify exact tree SHA + Chinese file content!
	localSvc := newTestCompanionService(t, "linxi-zh")
	modelCalls := 0
	res, err := localSvc.TakeoverFrozenCandidate(ctx, TakeoverFrozenCandidateRequest{
		Manifest:             frozen.Manifest,
		RepoPath:             localRepo,
		SnapshotArchiveBytes: frozen.SnapshotArchiveBytes,
		RunV2Model: func(_ context.Context, wtPath string) error {
			modelCalls++
			got, rErr := os.ReadFile(filepath.Join(wtPath, filepath.FromSlash(zhRel)))
			if rErr != nil || string(got) != zhContent {
				t.Fatalf("reconstructed Chinese file mismatch: err=%v got=%q", rErr, string(got))
			}
			return nil
		},
	})
	if err != nil {
		t.Fatalf("TakeoverFrozenCandidate with Chinese filename failed: %v", err)
	}
	if !res.Verification.CanStartV2 || !res.Verification.TreeMatched || res.Verification.ActualTreeSHA != frozen.Manifest.FrozenTreeSHA || modelCalls != 1 {
		t.Fatalf("Chinese filename takeover verification failed: ver=%+v calls=%d", res.Verification, modelCalls)
	}
}
