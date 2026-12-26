package companion

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"agentflow/internal/domain"
)

func TestFoolproofAutoApplyKnowledgeAndCheckpointRestore(t *testing.T) {
	t.Setenv("WEBUDDY_COMPANION_DISABLE_KEYRING", "1")
	t.Setenv("WEBUDDY_COMPANION_HOME", t.TempDir())

	// Create a synthetic no-remote Git repo with a dirty uncommitted edit from User A.
	srcRepo := initTempGitRepo(t)
	if err := os.WriteFile(filepath.Join(srcRepo, "amount.go"), []byte("package demo\n// DECIMAL_FIX_V1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	dirtyTreeSHA, err := ComputeBusinessTreeSHA(t.Context(), srcRepo)
	if err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	knowledgeDown := false
	specs := map[string]domain.ProjectWorkspaceSpec{}
	checkpoints := map[string]domain.WorkCheckpoint{}
	cpArchives := map[string][]byte{}
	baseArchives := map[string][]byte{}
	bundle := domain.EffectiveKnowledgeBundle{
		ProjectID:      "proj-fp",
		Revision:       "kbrev_v1",
		MandatoryCount: 1,
		Items: []domain.EffectiveKnowledgeItem{
			{
				ID:         "k1",
				Key:        "shared_kb:k1",
				SourceType: "shared_kb",
				Kind:       "rule",
				Title:      "金额精度规范",
				Content:    "所有金额统一使用 Decimal",
				Mandatory:  true,
				ContentSHA: "abcdef0123456789",
			},
		},
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/projects/proj-fp/effective-knowledge":
			if knowledgeDown {
				w.WriteHeader(http.StatusBadGateway)
				_, _ = w.Write([]byte(`{"error":"upstream down"}`))
				return
			}
			_ = json.NewEncoder(w).Encode(bundle)
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/projects/proj-fp/workspace-spec":
			sp, ok := specs["proj-fp"]
			if !ok {
				sp = domain.ProjectWorkspaceSpec{ProjectID: "proj-fp", BaseBranch: "main", KnowledgePolicy: "auto"}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "spec": sp})
		case r.Method == http.MethodPut && r.URL.Path == "/api/v1/projects/proj-fp/workspace-spec":
			var in map[string]any
			_ = json.NewDecoder(r.Body).Decode(&in)
			sp := domain.ProjectWorkspaceSpec{
				ProjectID:              "proj-fp",
				BaseBranch:             "main",
				BaselineCommitSHA:      strField(in, "baselineCommitSha"),
				BaselineTreeSHA:        strField(in, "baselineTreeSha"),
				BaselineSnapshotSHA256: strField(in, "baselineSnapshotSha256"),
				HasBaselineSnapshot:    strField(in, "baselineSnapshotBase64") != "",
				CodeSourceReady:        strField(in, "baselineSnapshotBase64") != "",
			}
			if b64 := strField(in, "baselineSnapshotBase64"); b64 != "" {
				raw, _ := base64.StdEncoding.DecodeString(b64)
				baseArchives["proj-fp"] = raw
			}
			specs["proj-fp"] = sp
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "spec": sp})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/projects/proj-fp/workspace-spec/snapshot":
			raw, ok := baseArchives["proj-fp"]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			sp := specs["proj-fp"]
			w.Header().Set("Content-Type", "application/gzip")
			w.Header().Set("X-Snapshot-Sha256", sp.BaselineSnapshotSHA256)
			w.Header().Set("X-Tree-Sha", sp.BaselineTreeSHA)
			_, _ = w.Write(raw)
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/checkpoints":
			var in map[string]any
			_ = json.NewDecoder(r.Body).Decode(&in)
			id := "cp_test_01"
			cp := domain.WorkCheckpoint{
				ID:                    id,
				ProjectID:             strField(in, "projectId"),
				CollabMode:            strField(in, "collabMode"),
				BaseBranch:            "main",
				Goal:                  strField(in, "goal"),
				TreeSHA:               strField(in, "treeSha"),
				SnapshotArchiveSHA256: strField(in, "snapshotArchiveSha256"),
				HasCodeSnapshot:       strField(in, "snapshotArchiveBase64") != "",
				DeepLink:              "webuddy://continue?checkpointId=" + id,
			}
			if b64 := strField(in, "snapshotArchiveBase64"); b64 != "" {
				raw, _ := base64.StdEncoding.DecodeString(b64)
				cpArchives[id] = raw
			}
			checkpoints[id] = cp
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "checkpoint": cp, "deepLink": cp.DeepLink})
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/v1/checkpoints/") && strings.HasSuffix(r.URL.Path, "/snapshot"):
			id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/v1/checkpoints/"), "/snapshot")
			raw, ok := cpArchives[id]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			cp := checkpoints[id]
			w.Header().Set("Content-Type", "application/gzip")
			w.Header().Set("X-Snapshot-Sha256", cp.SnapshotArchiveSHA256)
			w.Header().Set("X-Tree-Sha", cp.TreeSHA)
			_, _ = w.Write(raw)
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/v1/checkpoints/"):
			id := strings.TrimPrefix(r.URL.Path, "/api/v1/checkpoints/")
			cp, ok := checkpoints[id]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "checkpoint": cp})
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/accept"):
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	// Device A binds no-remote repo (auto-uploads baseline snapshot) and creates checkpoint with dirty edit.
	cfgA := DefaultConfig()
	cfgA.DeviceID = "dev-a"
	cfgA.ServerURL = srv.URL
	cfgA.APIToken = "tok-a"
	svcA, err := NewService(cfgA)
	if err != nil {
		t.Fatal(err)
	}
	spec, err := svcA.BindLocalProjectSource(t.Context(), "proj-fp", srcRepo)
	if err != nil {
		t.Fatalf("BindLocalProjectSource failed: %v", err)
	}
	if !spec.HasBaselineSnapshot || !spec.CodeSourceReady {
		t.Fatalf("expected baseline snapshot uploaded: %+v", spec)
	}
	cp, err := svcA.CreateWorkspaceCheckpoint(t.Context(), CreateCheckpointRequest{
		WorktreePath: srcRepo,
		ProjectID:    "proj-fp",
		CollabMode:   "handoff",
		Goal:         "交接 Decimal 修改",
		Completed:    []string{"修改 amount.go"},
		Decisions:    []string{"统一 Decimal"},
		Remaining:    []string{"补单测"},
	})
	if err != nil {
		t.Fatalf("CreateWorkspaceCheckpoint failed: %v", err)
	}

	// Device B has ZERO repoPaths configured!
	t.Setenv("WEBUDDY_COMPANION_HOME", t.TempDir())
	cfgB := DefaultConfig()
	cfgB.DeviceID = "dev-b"
	cfgB.ServerURL = srv.URL
	cfgB.APIToken = "tok-b"
	cfgB.RepoPaths = map[string]string{}
	svcB, err := NewService(cfgB)
	if err != nil {
		t.Fatal(err)
	}

	// 1. EnsureProjectReady bootstraps no-remote project from baseline snapshot & auto-applies knowledge.
	prep, err := svcB.EnsureProjectReady(t.Context(), EnsureProjectReadyRequest{ProjectID: "proj-fp"})
	if err != nil || !prep.CodeReady || prep.SourceUsed != "baseline_snapshot" {
		t.Fatalf("EnsureProjectReady failed: prep=%+v err=%v", prep, err)
	}
	// Preserve personal notes across auto-apply.
	notesPath := filepath.Join(prep.Worktree.Path, ".webuddy", "notes.md")
	if err := os.WriteFile(notesPath, []byte("MY-PERSONAL-NOTE-99"), 0o600); err != nil {
		t.Fatal(err)
	}
	ks, err := AutoApplyEffectiveKnowledge(t.Context(), svcB, prep.Worktree.Path, "proj-fp")
	if err != nil || ks.Status != "applied" || ks.MandatoryCount != 1 {
		t.Fatalf("AutoApplyEffectiveKnowledge unexpected: ks=%+v err=%v", ks, err)
	}
	ctxBytes, _ := os.ReadFile(filepath.Join(prep.Worktree.Path, ".webuddy", "context.md"))
	if !strings.Contains(string(ctxBytes), "所有金额统一使用 Decimal") || !strings.Contains(string(ctxBytes), "MY-PERSONAL-NOTE-99") {
		t.Fatalf("expected auto-applied rule and preserved note in context.md, got: %s", string(ctxBytes))
	}

	// Mandatory warning when server becomes unreachable.
	mu.Lock()
	knowledgeDown = true
	mu.Unlock()
	ksWarn, err := AutoApplyEffectiveKnowledge(t.Context(), svcB, prep.Worktree.Path, "proj-fp")
	if err != nil || ksWarn.Status != "warning" || ksWarn.MandatoryWarning == "" {
		t.Fatalf("expected explicit mandatory warning when server unreachable, got: %+v err=%v", ksWarn, err)
	}
	mu.Lock()
	knowledgeDown = false
	mu.Unlock()

	// 2. webuddy://continue?checkpointId=... restores exact dirty code & TreeSHA!
	act, err := ParseDeepLink("webuddy://continue?checkpointId=" + cp.ID)
	if err != nil || act.Action != "continue" || act.CheckpointID != cp.ID {
		t.Fatalf("ParseDeepLink continue failed: act=%+v err=%v", act, err)
	}
	dlRes, err := DispatchDeepLink(t.Context(), svcB, "webuddy://continue?checkpointId="+cp.ID, false)
	if err != nil || !dlRes.Verified || dlRes.Worktree == nil {
		t.Fatalf("DispatchDeepLink continue failed: res=%+v err=%v", dlRes, err)
	}
	restoredTree, _ := ComputeBusinessTreeSHA(t.Context(), dlRes.Worktree.Path)
	if restoredTree != dirtyTreeSHA {
		t.Fatalf("restored tree mismatch: got %s want %s", restoredTree, dirtyTreeSHA)
	}

	// 3. Corrupt snapshot MUST fail closed at status="incomplete", CodeRestored=false, ModelCallsMade=0.
	mu.Lock()
	cpArchives[cp.ID] = []byte("corrupted-bytes")
	mu.Unlock()
	badRes, err := svcB.ContinueFromCheckpoint(t.Context(), ContinueCheckpointRequest{CheckpointID: cp.ID, Wake: true})
	if err != nil {
		t.Fatalf("unexpected error on corrupt snapshot: %v", err)
	}
	if badRes.Status != "incomplete" || badRes.CodeRestored || badRes.ModelCallsMade != 0 {
		t.Fatalf("corrupt snapshot must fail closed with 0 model calls, got %+v", badRes)
	}

	// 4. Verify SHA helper usage
	sum := sha256.Sum256([]byte("x"))
	_ = hex.EncodeToString(sum[:])

	// 5. Repeated ContinueFromCheckpoint MUST allocate a fresh worktree and preserve manual context.md (no notes.md!).
	ctxDir := filepath.Join(dlRes.Worktree.Path, contextDirName)
	_ = os.MkdirAll(ctxDir, 0o755)
	_ = os.Remove(filepath.Join(ctxDir, userNotesFileName))
	manualCtx := "# HANDWRITTEN MANUAL CONTEXT DO NOT DELETE\n"
	if err := os.WriteFile(filepath.Join(ctxDir, contextFileName), []byte(manualCtx), 0o600); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(ctxDir, contextMetaFileName), []byte(`{"autoManaged":false}`), 0o600)
	mu.Lock()
	cpArchives[cp.ID] = nil // Re-upload fresh snapshot via CreateWorkspaceCheckpoint
	mu.Unlock()
	cp2, err := svcA.CreateWorkspaceCheckpoint(t.Context(), CreateCheckpointRequest{
		WorktreePath: srcRepo,
		ProjectID:    "proj-fp",
		CollabMode:   "handoff",
		Goal:         "重复恢复保护验证",
	})
	if err != nil {
		t.Fatalf("second CreateWorkspaceCheckpoint failed: %v", err)
	}
	// Restore snapshot bytes for original cp.ID and call DispatchDeepLink again.
	firstWTPath := dlRes.Worktree.Path
	dlRes2, err := DispatchDeepLink(t.Context(), svcB, "webuddy://continue?checkpointId="+cp2.ID, false)
	if err != nil || !dlRes2.OK || dlRes2.Worktree == nil || dlRes2.WorktreeID == "" {
		t.Fatalf("second DispatchDeepLink continue failed: res=%+v err=%v", dlRes2, err)
	}
	if dlRes2.Worktree.Path == firstWTPath {
		t.Fatalf("expected second restore to allocate a fresh path instead of overwriting %s", firstWTPath)
	}
	if gotManual, rerr := os.ReadFile(filepath.Join(firstWTPath, contextDirName, contextFileName)); rerr != nil || string(gotManual) != manualCtx {
		t.Fatalf("expected manual context.md preserved in first worktree, got %q err=%v", string(gotManual), rerr)
	}

	// 6. project:<pid> cache fallback MUST reject a tampered snapshot cache whose business tree drifted.
	tamperedRepo := filepath.Join(t.TempDir(), "tampered-snap")
	if err := os.MkdirAll(tamperedRepo, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := runGit(t.Context(), tamperedRepo, "init", "-b", "main"); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(tamperedRepo, "amount.go"), []byte("package demo\n// TAMPERED_TREE\n"), 0o644)
	_ = os.MkdirAll(filepath.Join(tamperedRepo, contextDirName), 0o755)
	_ = os.WriteFile(filepath.Join(tamperedRepo, contextDirName, "baseline.sha256"), []byte(spec.BaselineSnapshotSHA256), 0o600)
	cfgC := DefaultConfig()
	cfgC.DeviceID = "dev-c"
	cfgC.ServerURL = srv.URL
	cfgC.APIToken = "tok-c"
	cfgC.RepoPaths = map[string]string{"project:proj-fp": tamperedRepo}
	svcC, err := NewService(cfgC)
	if err != nil {
		t.Fatal(err)
	}
	prepC, err := svcC.EnsureProjectReady(t.Context(), EnsureProjectReadyRequest{ProjectID: "proj-fp"})
	if err != nil || !prepC.CodeReady {
		t.Fatalf("EnsureProjectReady with tampered cache failed: prep=%+v err=%v", prepC, err)
	}
	if prepC.SourceUsed != "baseline_snapshot" {
		t.Fatalf("expected tampered project:<pid> cache to be rejected and re-bootstrapped from baseline_snapshot, got %q", prepC.SourceUsed)
	}

	// 7. LocalOnly worktree MUST refuse CreateWorkspaceCheckpoint even if caller supplies ProjectID!
	localOnlyRepo := initTempGitRepo(t)
	localEntry := WorktreeEntry{
		ID:        "wt-local-only-test",
		Path:      localOnlyRepo,
		RepoPath:  localOnlyRepo,
		LocalOnly: true,
		ProjectID: "",
		Branch:    "main",
	}
	svcB.Worktrees.mu.Lock()
	svcB.Worktrees.entries[localEntry.ID] = localEntry
	svcB.Worktrees.mu.Unlock()
	if _, err := svcB.CreateWorkspaceCheckpoint(t.Context(), CreateCheckpointRequest{
		WorktreeID:   localEntry.ID,
		WorktreePath: localOnlyRepo,
		ProjectID:    "proj-fp",
		CollabMode:   "handoff",
		Goal:         "should be blocked",
	}); err == nil {
		t.Fatal("expected LocalOnly worktree handoff to be rejected even when ProjectID is supplied")
	}

	// 8. Unbound directory path and mismatched WorktreeID+WorktreePath MUST be rejected before freezing.
	unboundRepo := initTempGitRepo(t)
	if _, err := svcB.CreateWorkspaceCheckpoint(t.Context(), CreateCheckpointRequest{
		WorktreePath: unboundRepo,
		ProjectID:    "proj-fp",
		CollabMode:   "handoff",
		Goal:         "unbound path should fail",
	}); err == nil {
		t.Fatal("expected unbound directory handoff to be rejected")
	}
	teamRepo := initTempGitRepo(t)
	teamEntry := WorktreeEntry{
		ID:        "wt-team-mismatch-test",
		Path:      teamRepo,
		RepoPath:  teamRepo,
		LocalOnly: false,
		ProjectID: "proj-fp",
		Branch:    "main",
	}
	svcB.Worktrees.mu.Lock()
	svcB.Worktrees.entries[teamEntry.ID] = teamEntry
	svcB.Worktrees.mu.Unlock()
	if _, err := svcB.CreateWorkspaceCheckpoint(t.Context(), CreateCheckpointRequest{
		WorktreeID:   teamEntry.ID,
		WorktreePath: unboundRepo,
		ProjectID:    "proj-fp",
		CollabMode:   "handoff",
		Goal:         "id/path mismatch should fail",
	}); err == nil {
		t.Fatal("expected mismatched WorktreeID and WorktreePath to be rejected")
	}
}
