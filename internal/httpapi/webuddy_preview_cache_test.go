package httpapi

import (
	"context"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func makeTreeWritable(t *testing.T, root string) {
	t.Helper()
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.Type()&os.ModeSymlink != 0 {
			return nil
		}
		if d.IsDir() {
			_ = os.Chmod(p, 0o700)
		} else {
			_ = os.Chmod(p, 0o600)
		}
		return nil
	})
}

func makeTreeReadOnly(t *testing.T, root string) {
	t.Helper()
	var dirs []string
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.Type()&os.ModeSymlink != 0 {
			return nil
		}
		if d.IsDir() {
			dirs = append(dirs, p)
			return nil
		}
		return os.Chmod(p, 0o444)
	})
	if err != nil {
		t.Fatalf("makeTreeReadOnly files %s: %v", root, err)
	}
	// Chmod directories deepest-first so children remain accessible while traversing.
	for i := len(dirs) - 1; i >= 0; i-- {
		if err := os.Chmod(dirs[i], 0o555); err != nil {
			t.Fatalf("makeTreeReadOnly dir %s: %v", dirs[i], err)
		}
	}
}

func createAdminCacheSlotFixture(t *testing.T, parentDir string, key previewDepCacheKey, resolvedLockBody string, readOnly bool) (slotDir string, nmDir string) {
	t.Helper()
	slotDir = filepath.Join(parentDir, key.CacheKey)
	nmDir = filepath.Join(slotDir, "node_modules")
	t.Cleanup(func() { makeTreeWritable(t, slotDir) })

	if err := os.MkdirAll(filepath.Join(nmDir, "express"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(nmDir, ".bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(nmDir, "express", "index.js"), []byte("module.exports = {};\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Include a legitimate intra-node_modules relative .bin symlink (standard npm layout).
	if err := os.Symlink("../express/index.js", filepath.Join(nmDir, ".bin", "express-cli")); err != nil {
		t.Fatal(err)
	}

	manifest := previewDepCacheManifest{
		SchemaVersion: previewDepCacheSchemaVersion,
		CacheKey:      key.CacheKey,
		KeyDigest:     key.KeyDigest,
		Platform: previewDepCacheManifestPlatform{
			OS:   key.Platform.OS,
			Arch: key.Platform.Arch,
		},
		NodeMajor:         key.Platform.NodeMajor,
		NodeVersion:       key.Platform.NodeVersion,
		PackageJSONSHA256: key.PackageJSONSHA256,
		LockMode:          key.LockMode,
		LockFiles:         key.LockFiles,
		SourceRef:         "test-fixture",
	}
	if key.LockMode == previewDepLockModeManifest && resolvedLockBody != "" {
		resBytes := []byte(resolvedLockBody)
		if err := os.WriteFile(filepath.Join(slotDir, "resolved-lock.json"), resBytes, 0o644); err != nil {
			t.Fatal(err)
		}
		manifest.GeneratedResolution = &previewDepGeneratedResolution{
			Path:   "resolved-lock.json",
			SHA256: sha256HexBytes(resBytes),
		}
	}
	rawManifest, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(slotDir, previewDepCacheManifestName), rawManifest, 0o644); err != nil {
		t.Fatal(err)
	}
	if readOnly {
		makeTreeReadOnly(t, slotDir)
	}
	return slotDir, nmDir
}

func TestComputeSnapshotDepCacheKeySensitivityAndNoWorkspaceLock(t *testing.T) {
	targetLinux22 := previewDepRuntimeTarget{OS: "linux", Arch: "arm64", NodeMajor: 22, NodeVersion: "22.14.0"}
	targetLinux20 := previewDepRuntimeTarget{OS: "linux", Arch: "arm64", NodeMajor: 20, NodeVersion: "20.20.2"}
	targetAmd22 := previewDepRuntimeTarget{OS: "linux", Arch: "amd64", NodeMajor: 22, NodeVersion: "22.14.0"}

	// 1. Locked snapshot (origin/main style)
	lockedSnap := t.TempDir()
	pkgMain := `{"name":"wexam","dependencies":{"express":"^4.21.0","better-sqlite3":"^11.10.0"}}`
	lockMain := `{"name":"wexam","lockfileVersion":3,"packages":{"":{"dependencies":{"express":"^4.21.0"}}}}`
	if err := os.WriteFile(filepath.Join(lockedSnap, "package.json"), []byte(pkgMain), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(lockedSnap, "package-lock.json"), []byte(lockMain), 0o644); err != nil {
		t.Fatal(err)
	}

	kMain22, err := computeSnapshotDepCacheKey(lockedSnap, targetLinux22)
	if err != nil {
		t.Fatalf("computeSnapshotDepCacheKey locked failed: %v", err)
	}
	if kMain22.LockMode != previewDepLockModeLocked || len(kMain22.LockFiles) != 1 || kMain22.LockFiles[0].Name != "package-lock.json" {
		t.Fatalf("unexpected locked key metadata: %+v", kMain22)
	}
	if !strings.HasPrefix(kMain22.CacheKey, "v1-linux-arm64-node22-locked-") {
		t.Fatalf("unexpected cacheKey prefix: %s", kMain22.CacheKey)
	}

	// Changing Node major or platform MUST produce a different key.
	kMain20, err := computeSnapshotDepCacheKey(lockedSnap, targetLinux20)
	if err != nil {
		t.Fatal(err)
	}
	kMainAmd, err := computeSnapshotDepCacheKey(lockedSnap, targetAmd22)
	if err != nil {
		t.Fatal(err)
	}
	if kMain20.CacheKey == kMain22.CacheKey || kMainAmd.CacheKey == kMain22.CacheKey {
		t.Fatalf("node major/platform must affect cacheKey: 22=%s 20=%s amd64=%s", kMain22.CacheKey, kMain20.CacheKey, kMainAmd.CacheKey)
	}

	// Changing 1 byte in package-lock.json MUST change key.
	if err := os.WriteFile(filepath.Join(lockedSnap, "package-lock.json"), []byte(lockMain+" "), 0o644); err != nil {
		t.Fatal(err)
	}
	kMainLockChanged, err := computeSnapshotDepCacheKey(lockedSnap, targetLinux22)
	if err != nil {
		t.Fatal(err)
	}
	if kMainLockChanged.CacheKey == kMain22.CacheKey {
		t.Fatalf("lockfile content change must alter cacheKey")
	}

	// 2. Lockless snapshot (origin/vnet style) + workspace node_modules/.package-lock.json MUST NOT be treated as lockfile.
	vnetSnap := t.TempDir()
	pkgVnet := `{"name":"vnet-ai-exam","engines":{"node":">=22"},"dependencies":{"express":"^4.21.0","better-sqlite3":"^12.2.0","nodemailer":"^10.6.4"}}`
	if err := os.WriteFile(filepath.Join(vnetSnap, "package.json"), []byte(pkgVnet), 0o644); err != nil {
		t.Fatal(err)
	}
	kVnetClean, err := computeSnapshotDepCacheKey(vnetSnap, targetLinux22)
	if err != nil {
		t.Fatalf("computeSnapshotDepCacheKey lockless failed: %v", err)
	}
	if kVnetClean.LockMode != previewDepLockModeManifest || len(kVnetClean.LockFiles) != 0 {
		t.Fatalf("expected manifest-only lockMode, got %+v", kVnetClean)
	}
	if !strings.HasPrefix(kVnetClean.CacheKey, "v1-linux-arm64-node22-nolock-") {
		t.Fatalf("unexpected nolock cacheKey prefix: %s", kVnetClean.CacheKey)
	}

	// Add workspace/snapshot node_modules/.package-lock.json -> key MUST remain identical manifest-only!
	if err := os.MkdirAll(filepath.Join(vnetSnap, "node_modules"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(vnetSnap, "node_modules", ".package-lock.json"), []byte(`{"lockfileVersion":3,"packages":{"node_modules/express":{"version":"4.22.3"}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	kVnetWithWSNM, err := computeSnapshotDepCacheKey(vnetSnap, targetLinux22)
	if err != nil {
		t.Fatalf("computeSnapshotDepCacheKey with workspace node_modules failed: %v", err)
	}
	if kVnetWithWSNM.CacheKey != kVnetClean.CacheKey || kVnetWithWSNM.LockMode != previewDepLockModeManifest || len(kVnetWithWSNM.LockFiles) != 0 {
		t.Fatalf("workspace node_modules/.package-lock.json must NEVER act as lockfile: clean=%+v withNM=%+v", kVnetClean, kVnetWithWSNM)
	}

	// 3. Symlinked lockfile or symlinked node_modules in snapshot MUST fail closed.
	evilSnap := t.TempDir()
	outsideFile := filepath.Join(t.TempDir(), "outside-lock.json")
	_ = os.WriteFile(outsideFile, []byte(`{}`), 0o644)
	_ = os.WriteFile(filepath.Join(evilSnap, "package.json"), []byte(pkgMain), 0o644)
	_ = os.Symlink(outsideFile, filepath.Join(evilSnap, "package-lock.json"))
	if _, err := computeSnapshotDepCacheKey(evilSnap, targetLinux22); err == nil {
		t.Fatalf("expected symlinked package-lock.json in snapshot to fail closed")
	}
}

func TestResolveConfiguredAdminDepCacheMatchingAndFailClosed(t *testing.T) {
	targetLinux22 := previewDepRuntimeTarget{OS: "linux", Arch: "arm64", NodeMajor: 22, NodeVersion: "22.14.0"}

	// Create two distinct frozen snapshots (locked main-style + lockless vnet-style).
	snapMain := t.TempDir()
	_ = os.WriteFile(filepath.Join(snapMain, "package.json"), []byte(`{"name":"wexam","dependencies":{"express":"^4.21.0","better-sqlite3":"^11.10.0"}}`), 0o644)
	_ = os.WriteFile(filepath.Join(snapMain, "package-lock.json"), []byte(`{"name":"wexam","lockfileVersion":3,"packages":{}}`), 0o644)
	keyMain, err := computeSnapshotDepCacheKey(snapMain, targetLinux22)
	if err != nil {
		t.Fatal(err)
	}

	snapVnet := t.TempDir()
	_ = os.WriteFile(filepath.Join(snapVnet, "package.json"), []byte(`{"name":"vnet-ai-exam","engines":{"node":">=22"},"dependencies":{"express":"^4.21.0","better-sqlite3":"^12.2.0","nodemailer":"^10.6.4"}}`), 0o644)
	keyVnet, err := computeSnapshotDepCacheKey(snapVnet, targetLinux22)
	if err != nil {
		t.Fatal(err)
	}

	// Admin multi-slot root containing BOTH read-only slots side-by-side.
	cacheRoot := t.TempDir()
	_, nmMain := createAdminCacheSlotFixture(t, cacheRoot, keyMain, "", true)
	slotVnet, nmVnet := createAdminCacheSlotFixture(t, cacheRoot, keyVnet, `{"name":"vnet-ai-exam","lockfileVersion":3,"packages":{"node_modules/better-sqlite3":{"version":"12.11.1"}}}`, true)

	t.Run("multi_slot_root_selects_exact_matching_slot_for_both_branches", func(t *testing.T) {
		t.Setenv("WEBUDDY_PREVIEW_DOCKER_CACHE_ROOT", cacheRoot)
		t.Setenv("WEBUDDY_PREVIEW_CACHE_ROOT", "")
		t.Setenv("WEBUDDY_PREVIEW_DOCKER_NODE_MODULES_DIR", "")
		t.Setenv("WEBUDDY_PREVIEW_NODE_MODULES_DIR", "")

		gotMain, err := resolveConfiguredAdminDepCache(snapMain, keyMain, true)
		if err != nil {
			t.Fatalf("expected locked main slot to resolve, got err=%v", err)
		}
		wantMainEval, _ := filepath.EvalSymlinks(nmMain)
		if gotMain != wantMainEval {
			t.Fatalf("main slot mismatch: got=%s want=%s", gotMain, wantMainEval)
		}

		gotVnet, err := resolveConfiguredAdminDepCache(snapVnet, keyVnet, true)
		if err != nil {
			t.Fatalf("expected manifest-only vnet slot to resolve, got err=%v", err)
		}
		wantVnetEval, _ := filepath.EvalSymlinks(nmVnet)
		if gotVnet != wantVnetEval {
			t.Fatalf("vnet slot mismatch: got=%s want=%s", gotVnet, wantVnetEval)
		}
	})

	t.Run("single_slot_compat_matches_exact_key_and_rejects_wrong_branch", func(t *testing.T) {
		t.Setenv("WEBUDDY_PREVIEW_DOCKER_CACHE_ROOT", "")
		t.Setenv("WEBUDDY_PREVIEW_CACHE_ROOT", "")
		t.Setenv("WEBUDDY_PREVIEW_DOCKER_NODE_MODULES_DIR", nmVnet)
		t.Setenv("WEBUDDY_PREVIEW_NODE_MODULES_DIR", "")

		// Exact match via .../node_modules path works.
		got, err := resolveConfiguredAdminDepCache(snapVnet, keyVnet, true)
		if err != nil {
			t.Fatalf("expected single-slot node_modules compat to pass for matching vnet snapshot: %v", err)
		}
		wantVnetEval, _ := filepath.EvalSymlinks(nmVnet)
		if got != wantVnetEval {
			t.Fatalf("got=%s want=%s", got, wantVnetEval)
		}

		// Pointing vnet slot at main snapshot MUST fail closed (never silently reuse wrong branch cache).
		if _, err := resolveConfiguredAdminDepCache(snapMain, keyMain, true); err == nil || !strings.Contains(err.Error(), "不匹配") {
			t.Fatalf("expected key mismatch error when mounting vnet slot for main snapshot, got %v", err)
		}

		// Pointing directly at slotDir also works for matching snapshot.
		t.Setenv("WEBUDDY_PREVIEW_DOCKER_NODE_MODULES_DIR", slotVnet)
		if _, err := resolveConfiguredAdminDepCache(snapVnet, keyVnet, true); err != nil {
			t.Fatalf("expected slotDir compat to pass, got %v", err)
		}
	})

	t.Run("unmanifested_legacy_node_modules_dir_rejected", func(t *testing.T) {
		rawNM := filepath.Join(t.TempDir(), "raw-nm")
		_ = os.MkdirAll(filepath.Join(rawNM, "express"), 0o755)
		_ = os.WriteFile(filepath.Join(rawNM, "express", "index.js"), []byte("module.exports={};"), 0o644)
		makeTreeReadOnly(t, rawNM)
		t.Cleanup(func() { makeTreeWritable(t, rawNM) })

		t.Setenv("WEBUDDY_PREVIEW_DOCKER_CACHE_ROOT", "")
		t.Setenv("WEBUDDY_PREVIEW_CACHE_ROOT", "")
		t.Setenv("WEBUDDY_PREVIEW_DOCKER_NODE_MODULES_DIR", rawNM)
		t.Setenv("WEBUDDY_PREVIEW_NODE_MODULES_DIR", "")

		if _, err := resolveConfiguredAdminDepCache(snapMain, keyMain, true); err == nil || !strings.Contains(err.Error(), previewDepCacheManifestName) {
			t.Fatalf("expected unmanifested legacy dir to fail closed, got %v", err)
		}
	})

	t.Run("lockless_slot_missing_or_tampered_generated_resolution_rejected", func(t *testing.T) {
		badRoot := t.TempDir()
		// Missing generatedResolution completely.
		createAdminCacheSlotFixture(t, badRoot, keyVnet, "", true)
		t.Setenv("WEBUDDY_PREVIEW_DOCKER_CACHE_ROOT", badRoot)
		if _, err := resolveConfiguredAdminDepCache(snapVnet, keyVnet, true); err == nil || !strings.Contains(err.Error(), "generatedResolution") {
			t.Fatalf("expected missing generatedResolution error, got %v", err)
		}

		// Tampered resolved-lock.json content (SHA mismatch).
		tamperRoot := t.TempDir()
		slot, _ := createAdminCacheSlotFixture(t, tamperRoot, keyVnet, `{"packages":{"express":"4.22.3"}}`, false)
		_ = os.WriteFile(filepath.Join(slot, "resolved-lock.json"), []byte(`{"packages":{"express":"4.99.9"}}`), 0o644)
		makeTreeReadOnly(t, slot)
		t.Setenv("WEBUDDY_PREVIEW_DOCKER_CACHE_ROOT", tamperRoot)
		if _, err := resolveConfiguredAdminDepCache(snapVnet, keyVnet, true); err == nil || !strings.Contains(err.Error(), "SHA-256") {
			t.Fatalf("expected tampered resolved-lock.json SHA mismatch error, got %v", err)
		}
	})

	t.Run("writable_cache_rejected", func(t *testing.T) {
		writableRoot := t.TempDir()
		createAdminCacheSlotFixture(t, writableRoot, keyMain, "", false)
		t.Setenv("WEBUDDY_PREVIEW_DOCKER_CACHE_ROOT", writableRoot)
		if _, err := resolveConfiguredAdminDepCache(snapMain, keyMain, true); err == nil || !strings.Contains(err.Error(), "只读") {
			t.Fatalf("expected writable cache slot to be rejected, got %v", err)
		}
	})

	t.Run("unsafe_paths_and_symlink_escapes_rejected", func(t *testing.T) {
		t.Setenv("WEBUDDY_PREVIEW_CACHE_ROOT", "")
		t.Setenv("WEBUDDY_PREVIEW_DOCKER_NODE_MODULES_DIR", "")
		t.Setenv("WEBUDDY_PREVIEW_NODE_MODULES_DIR", "")

		// Relative path
		t.Setenv("WEBUDDY_PREVIEW_DOCKER_CACHE_ROOT", "./relative-cache")
		if _, err := resolveConfiguredAdminDepCache(snapMain, keyMain, true); err == nil || !strings.Contains(err.Error(), "绝对路径") {
			t.Fatalf("expected relative path rejection, got %v", err)
		}

		// Parent traversal
		t.Setenv("WEBUDDY_PREVIEW_DOCKER_CACHE_ROOT", "/tmp/../tmp/cache")
		if _, err := resolveConfiguredAdminDepCache(snapMain, keyMain, true); err == nil || !strings.Contains(err.Error(), "不安全") {
			t.Fatalf("expected parent traversal rejection, got %v", err)
		}

		// Colon in path (breaks docker -v bind syntax)
		t.Setenv("WEBUDDY_PREVIEW_DOCKER_CACHE_ROOT", "/tmp/bad:cache")
		if _, err := resolveConfiguredAdminDepCache(snapMain, keyMain, true); err == nil || !strings.Contains(err.Error(), "不安全") {
			t.Fatalf("expected colon path rejection, got %v", err)
		}

		// Symlinked cache root
		symRoot := filepath.Join(t.TempDir(), "sym-root")
		_ = os.Symlink(cacheRoot, symRoot)
		t.Setenv("WEBUDDY_PREVIEW_DOCKER_CACHE_ROOT", symRoot)
		if _, err := resolveConfiguredAdminDepCache(snapMain, keyMain, true); err == nil || !strings.Contains(err.Error(), "符号链接") {
			t.Fatalf("expected symlinked cache root rejection, got %v", err)
		}

		// Cache root pointing to snapshot dir itself
		t.Setenv("WEBUDDY_PREVIEW_DOCKER_CACHE_ROOT", snapMain)
		if _, err := resolveConfiguredAdminDepCache(snapMain, keyMain, true); err == nil || !strings.Contains(err.Error(), "快照目录") {
			t.Fatalf("expected snapshot dir cache rejection, got %v", err)
		}

		// Escaping symlink inside node_modules
		escRoot := t.TempDir()
		outsideSecret := filepath.Join(t.TempDir(), "secret.txt")
		_ = os.WriteFile(outsideSecret, []byte("secret"), 0o600)
		escSlot, escNM := createAdminCacheSlotFixture(t, escRoot, keyMain, "", false)
		_ = os.Symlink(outsideSecret, filepath.Join(escNM, "leak"))
		makeTreeReadOnly(t, escSlot)
		t.Setenv("WEBUDDY_PREVIEW_DOCKER_CACHE_ROOT", escRoot)
		if _, err := resolveConfiguredAdminDepCache(snapMain, keyMain, true); err == nil || !strings.Contains(err.Error(), "缓存目录外部") {
			t.Fatalf("expected escaping symlink inside node_modules to fail closed, got %v", err)
		}
	})
}

func TestDockerPreviewEnginesAndAdminCacheEndToEndFailClosed(t *testing.T) {
	// Fake docker script returning realistic image metadata for node:20 vs node:22 and recording `docker run`.
	writeFakeDocker := func(t *testing.T, nodeVer string) (binDir, logPath string) {
		t.Helper()
		binDir = t.TempDir()
		logPath = filepath.Join(binDir, "docker.log")
		fakeDocker := filepath.Join(binDir, "docker")
		script := `#!/bin/sh
echo "$@" >> "` + logPath + `"
if [ "$1" = "image" ] && [ "$2" = "inspect" ]; then
  case "$*" in
    *"{{.Id}}"*) echo "sha256:fakeimg` + nodeVer + `"; exit 0 ;;
    *"Config.Env"*) echo '{"os":"linux","arch":"arm64","env":["PATH=/usr/local/bin","NODE_VERSION=` + nodeVer + `"]}'; exit 0 ;;
  esac
fi
if [ "$1" = "run" ]; then
  echo "fake-cid-123"
  exit 0
fi
if [ "$1" = "inspect" ]; then
  echo "false"
  exit 0
fi
exit 0
`
		if err := os.WriteFile(fakeDocker, []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
		return binDir, logPath
	}

	t.Run("vnet_engines_node_22_rejected_on_node_20_before_docker_run", func(t *testing.T) {
		binDir, logPath := writeFakeDocker(t, "20.20.2")
		t.Setenv("PATH", binDir)
		t.Setenv("WEBUDDY_PREVIEW_RUNTIME", "docker")
		t.Setenv("WEBUDDY_PREVIEW_DOCKER_IMAGE", "node:20-bookworm")

		snapDir := t.TempDir()
		_ = os.WriteFile(filepath.Join(snapDir, "package.json"), []byte(`{"name":"vnet-ai-exam","engines":{"node":">=22"},"scripts":{"start":"node server/index.js"},"dependencies":{"express":"^4.21.0"}}`), 0o644)

		mgr := &candidatePreviewManager{maxActive: 1}
		inst := &candidatePreviewInstance{CandidateID: "cand-vnet-node20", SnapshotDir: snapDir, DataRootDir: filepath.Join(t.TempDir(), "data")}
		err := mgr.startIsolatedNodeOrStaticProcess(context.Background(), inst, "")
		if err == nil || !strings.Contains(err.Error(), "engines.node") {
			t.Fatalf("expected engines.node rejection on Node 20, got %v", err)
		}
		rawLog, _ := os.ReadFile(logPath)
		if strings.Contains(string(rawLog), "\nrun ") || strings.HasPrefix(string(rawLog), "run ") {
			t.Fatalf("docker run must NOT execute when engines.node is violated, log=%q", string(rawLog))
		}
	})

	t.Run("snapshot_bundled_node_modules_never_bypasses_admin_cache", func(t *testing.T) {
		binDir, logPath := writeFakeDocker(t, "22.14.0")
		t.Setenv("PATH", binDir)
		t.Setenv("WEBUDDY_PREVIEW_RUNTIME", "docker")
		t.Setenv("WEBUDDY_PREVIEW_DOCKER_IMAGE", "node:22-bookworm")
		t.Setenv("WEBUDDY_PREVIEW_DOCKER_CACHE_ROOT", "")
		t.Setenv("WEBUDDY_PREVIEW_CACHE_ROOT", "")
		t.Setenv("WEBUDDY_PREVIEW_DOCKER_NODE_MODULES_DIR", "")
		t.Setenv("WEBUDDY_PREVIEW_NODE_MODULES_DIR", "")

		snapDir := t.TempDir()
		_ = os.WriteFile(filepath.Join(snapDir, "package.json"), []byte(`{"name":"vnet-ai-exam","engines":{"node":">=22"},"scripts":{"start":"node server/index.js"},"dependencies":{"express":"^4.21.0"}}`), 0o644)
		_ = os.MkdirAll(filepath.Join(snapDir, "node_modules", "express"), 0o755)
		_ = os.WriteFile(filepath.Join(snapDir, "node_modules", ".package-lock.json"), []byte(`{"lockfileVersion":3}`), 0o644)

		mgr := &candidatePreviewManager{maxActive: 1}
		inst := &candidatePreviewInstance{CandidateID: "cand-snap-nm", SnapshotDir: snapDir, DataRootDir: filepath.Join(t.TempDir(), "data")}
		err := mgr.startIsolatedNodeOrStaticProcess(context.Background(), inst, "")
		if err == nil || !strings.Contains(err.Error(), "禁止使用工作区自带 node_modules") {
			t.Fatalf("expected fail-closed error rejecting snapshot node_modules, got %v", err)
		}
		rawLog, _ := os.ReadFile(logPath)
		if strings.Contains(string(rawLog), "run ") {
			t.Fatalf("docker run must NOT execute using snapshot node_modules, log=%q", string(rawLog))
		}
	})

	t.Run("matched_admin_cache_mounts_readonly_in_docker_run", func(t *testing.T) {
		binDir, logPath := writeFakeDocker(t, "22.14.0")
		t.Setenv("PATH", binDir)
		t.Setenv("WEBUDDY_PREVIEW_RUNTIME", "docker")
		t.Setenv("WEBUDDY_PREVIEW_DOCKER_IMAGE", "node:22-bookworm")

		snapDir := t.TempDir()
		_ = os.WriteFile(filepath.Join(snapDir, "package.json"), []byte(`{"name":"vnet-ai-exam","engines":{"node":">=22"},"scripts":{"start":"node server/index.js"},"dependencies":{"express":"^4.21.0"}}`), 0o644)
		key, err := computeSnapshotDepCacheKey(snapDir, previewDepRuntimeTarget{OS: "linux", Arch: "arm64", NodeMajor: 22, NodeVersion: "22.14.0"})
		if err != nil {
			t.Fatal(err)
		}
		cacheRoot := t.TempDir()
		_, nmDir := createAdminCacheSlotFixture(t, cacheRoot, key, `{"name":"vnet-ai-exam","lockfileVersion":3,"packages":{"node_modules/express":{"version":"4.22.3"}}}`, true)
		wantNMEval, _ := filepath.EvalSymlinks(nmDir)

		t.Setenv("WEBUDDY_PREVIEW_DOCKER_CACHE_ROOT", cacheRoot)
		t.Setenv("WEBUDDY_PREVIEW_CACHE_ROOT", "")
		t.Setenv("WEBUDDY_PREVIEW_DOCKER_NODE_MODULES_DIR", "")
		t.Setenv("WEBUDDY_PREVIEW_NODE_MODULES_DIR", "")

		mgr := &candidatePreviewManager{maxActive: 1}
		inst := &candidatePreviewInstance{CandidateID: "cand-vnet-ok", SnapshotDir: snapDir, DataRootDir: filepath.Join(t.TempDir(), "data")}
		// Container exits early in fake docker after `docker run`, so inspect the exact recorded `docker run` invocation.
		_ = mgr.startIsolatedNodeOrStaticProcess(context.Background(), inst, "")
		rawLog, err := os.ReadFile(logPath)
		if err != nil {
			t.Fatal(err)
		}
		logStr := string(rawLog)
		wantMount := "-v " + wantNMEval + ":/app/node_modules:ro"
		for _, want := range []string{"run -d --rm", "--pull=never", "--network=none", "--read-only", "--cap-drop=ALL", "--user=1000:1000", wantMount} {
			if !strings.Contains(logStr, want) {
				t.Fatalf("expected %q in docker run invocation, got log=%q", want, logStr)
			}
		}
	})
}
