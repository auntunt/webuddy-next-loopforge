package httpapi

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestBuildDockerPreviewRunArgsHardening(t *testing.T) {
	args := buildDockerPreviewRunArgs(dockerPreviewRunSpec{
		ContainerName: "webuddy-prev-cand1-abcd1234",
		Image:         "node:20-bookworm",
		Port:          3000,
		SnapDir:       "/tmp/snap-cand1",
		DataDir:       "/tmp/data-cand1",
		NodeModules:   "/tmp/isolated-nm",
		CandidateID:   "cand-1",
		UpstreamHTTPS: false,
		StartCmd:      []string{"node", "server/index.js"},
	})
	joined := strings.Join(args, " ")

	required := []string{
		"--pull=never",
		"--network=none",
		"--read-only",
		"--cap-drop=ALL",
		"--security-opt=no-new-privileges:true",
		"--pids-limit=128",
		"--memory=512m",
		"--cpus=1",
		"--user=1000:1000",
		"-v /tmp/snap-cand1:/app:ro",
		"-v /tmp/data-cand1:/data:rw",
		"-v /tmp/isolated-nm:/app/node_modules:ro",
		"-e DATA_DIR=/data",
		"-e PORT=3000",
		"-e HOST=127.0.0.1",
		"-e npm_config_offline=true",
	}
	for _, want := range required {
		if !strings.Contains(joined, want) {
			t.Fatalf("missing required hardening flag %q in docker args: %s", want, joined)
		}
	}

	forbidden := []string{
		"docker.sock",
		" -p ",
		"--publish",
		"--privileged",
		"MYSQL_PWD",
		"DATABASE_URL",
		"API_KEY",
		"Bearer",
	}
	for _, bad := range forbidden {
		if strings.Contains(joined, bad) {
			t.Fatalf("forbidden flag/secret %q found in docker args: %s", bad, joined)
		}
	}
}

func TestDockerPreviewFailClosedMissingCacheAndMissingImage(t *testing.T) {
	t.Run("invalid_image_name_rejected", func(t *testing.T) {
		t.Setenv("WEBUDDY_PREVIEW_DOCKER_IMAGE", "--privileged")
		if _, err := resolvePreviewDockerImage(); err == nil {
			t.Fatalf("expected invalid image name to be rejected")
		}
	})

	t.Run("missing_local_image_fails_closed_without_pull_or_run", func(t *testing.T) {
		binDir := t.TempDir()
		logPath := filepath.Join(binDir, "docker.log")
		fakeDocker := filepath.Join(binDir, "docker")
		script := "#!/bin/sh\necho \"$@\" >> " + logPath + "\nexit 1\n"
		if err := os.WriteFile(fakeDocker, []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PATH", binDir)
		t.Setenv("WEBUDDY_PREVIEW_RUNTIME", "docker")
		t.Setenv("WEBUDDY_PREVIEW_DOCKER_IMAGE", "node:20-bookworm")

		snapDir := t.TempDir()
		dataDir := filepath.Join(t.TempDir(), "data")
		if err := os.WriteFile(filepath.Join(snapDir, "package.json"), []byte(`{"name":"wexam","scripts":{"start":"node server/index.js"}}`), 0o644); err != nil {
			t.Fatal(err)
		}
		mgr := &candidatePreviewManager{maxActive: 1}
		inst := &candidatePreviewInstance{CandidateID: "cand-no-img", SnapshotDir: snapDir, DataRootDir: dataDir}
		err := mgr.startIsolatedNodeOrStaticProcess(context.Background(), inst, "")
		if err == nil || !strings.Contains(err.Error(), "禁止拉取镜像") {
			t.Fatalf("expected fail-closed missing image error, got %v", err)
		}
		rawLog, _ := os.ReadFile(logPath)
		logStr := string(rawLog)
		if strings.Contains(logStr, "pull ") || strings.Contains(logStr, "run ") {
			t.Fatalf("docker must NEVER pull or run when local image inspect fails, log=%q", logStr)
		}
	})

	t.Run("missing_isolated_node_modules_cache_fails_closed_without_running_container", func(t *testing.T) {
		binDir := t.TempDir()
		logPath := filepath.Join(binDir, "docker.log")
		fakeDocker := filepath.Join(binDir, "docker")
		// Succeed on `image inspect`, fail on anything else (which should never be called).
		script := "#!/bin/sh\necho \"$@\" >> " + logPath + "\nif [ \"$1\" = \"image\" ] && [ \"$2\" = \"inspect\" ]; then echo sha256:verified; exit 0; fi\nexit 99\n"
		if err := os.WriteFile(fakeDocker, []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PATH", binDir)
		t.Setenv("WEBUDDY_PREVIEW_RUNTIME", "docker")
		t.Setenv("WEBUDDY_PREVIEW_DOCKER_IMAGE", "node:20-bookworm")
		t.Setenv("WEBUDDY_PREVIEW_DOCKER_NODE_MODULES_DIR", "")
		t.Setenv("WEBUDDY_PREVIEW_NODE_MODULES_DIR", "")

		snapDir := t.TempDir()
		dataDir := filepath.Join(t.TempDir(), "data")
		pkg := `{"name":"wexam","scripts":{"start":"node server/index.js"},"dependencies":{"express":"^4.21.0","better-sqlite3":"^11.10.0"}}`
		if err := os.WriteFile(filepath.Join(snapDir, "package.json"), []byte(pkg), 0o644); err != nil {
			t.Fatal(err)
		}
		mgr := &candidatePreviewManager{maxActive: 1}
		inst := &candidatePreviewInstance{CandidateID: "cand-no-cache", SnapshotDir: snapDir, DataRootDir: dataDir}
		err := mgr.startIsolatedNodeOrStaticProcess(context.Background(), inst, "")
		if err == nil || !strings.Contains(err.Error(), "缺少预构建的隔离依赖缓存") {
			t.Fatalf("expected fail-closed missing cache error, got %v", err)
		}
		rawLog, _ := os.ReadFile(logPath)
		if strings.Contains(string(rawLog), "run ") {
			t.Fatalf("docker run must NOT execute when isolated node_modules cache is missing, log=%q", string(rawLog))
		}
	})
}

func TestDockerPreviewZeroNetStdioBridgeLiveExistingImage(t *testing.T) {
	dockerBin, err := exec.LookPath("docker")
	if err != nil {
		t.Skip("docker binary not available locally")
	}
	out, err := exec.Command(dockerBin, "images", "--format", "{{.Repository}}:{{.Tag}}").CombinedOutput()
	if err != nil {
		t.Skipf("local docker daemon unavailable: %v", err)
	}
	var existingNodeImage string
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "node:") && !strings.Contains(line, "<none>") {
			existingNodeImage = line
			break
		}
	}
	if existingNodeImage == "" {
		t.Skip("no pre-existing local node:* Docker image available (never pulling)")
	}

	t.Setenv("WEBUDDY_PREVIEW_RUNTIME", "docker")
	t.Setenv("WEBUDDY_PREVIEW_DOCKER_IMAGE", existingNodeImage)
	t.Setenv("WEBUDDY_TEST_HOST_SECRET", "top-secret-must-not-leak")

	snapDir := t.TempDir()
	dataDir := filepath.Join(t.TempDir(), "data")
	if err := os.MkdirAll(filepath.Join(snapDir, "server"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(snapDir, "package.json"), []byte(`{"name":"wexam-zero-dep-probe","scripts":{"start":"node server/index.js"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	// Synthetic zero-dep Node HTTP server asserting isolation invariants inside --network=none container.
	serverJS := `
const http = require('http');
const fs = require('fs');
const net = require('net');
const path = require('path');
const port = Number(process.env.PORT || 3000);
const dataDir = process.env.DATA_DIR || '/data';

http.createServer((req, res) => {
  if (req.url === '/probe') {
    let appReadOnly = false;
    try { fs.writeFileSync('/app/should-fail.txt', 'x'); } catch (e) { appReadOnly = true; }
    let dataWritable = false;
    try { fs.writeFileSync(path.join(dataDir, 'probe.txt'), 'ok'); dataWritable = true; } catch (e) {}
    const hasDockerSock = fs.existsSync('/var/run/docker.sock');
    const hostSecretPresent = Boolean(process.env.WEBUDDY_TEST_HOST_SECRET);
    const sock = net.connect({ host: '1.1.1.1', port: 80 });
    sock.setTimeout(500);
    let netBlocked = false;
    const finish = () => {
      res.writeHead(200, { 'Content-Type': 'application/json', 'Set-Cookie': 'exam_session=iso-123; Path=/; HttpOnly' });
      res.end(JSON.stringify({ appReadOnly, dataWritable, hasDockerSock, hostSecretPresent, netBlocked, cookieSeen: req.headers.cookie || '' }));
    };
    sock.on('error', () => { netBlocked = true; finish(); });
    sock.on('timeout', () => { netBlocked = true; sock.destroy(); finish(); });
    sock.on('connect', () => { netBlocked = false; sock.destroy(); finish(); });
    return;
  }
  res.writeHead(200, { 'Content-Type': 'text/html; charset=utf-8' });
  res.end('<!doctype html><html><head><title>WExam Isolated</title></head><body><a href="/exam">开始正式考试</a></body></html>');
}).listen(port, '127.0.0.1');
`
	if err := os.WriteFile(filepath.Join(snapDir, "server", "index.js"), []byte(serverJS), 0o644); err != nil {
		t.Fatal(err)
	}

	mgr := &candidatePreviewManager{maxActive: 1}
	inst := &candidatePreviewInstance{
		CandidateID: "cand-docker-live",
		SnapshotDir: snapDir,
		DataRootDir: dataDir,
	}
	t.Cleanup(func() {
		inst.stopProcessPreserveSnapshot()
	})

	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	if err := mgr.startIsolatedNodeOrStaticProcess(ctx, inst, ""); err != nil {
		t.Fatalf("startIsolatedNodeOrStaticProcess with existing image %s failed: %v", existingNodeImage, err)
	}
	if !inst.isAlive() {
		t.Fatalf("expected docker preview instance to report alive")
	}

	client := &http.Client{Transport: inst.upstreamTransport(), Timeout: 8 * time.Second}
	resp, err := client.Get("http://127.0.0.1:3000/probe")
	if err != nil {
		t.Fatalf("HTTP GET over --network=none docker stdio bridge failed: %v", err)
	}
	raw, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 from /probe, got %d: %s", resp.StatusCode, string(raw))
	}
	var probe struct {
		AppReadOnly       bool `json:"appReadOnly"`
		DataWritable      bool `json:"dataWritable"`
		HasDockerSock     bool `json:"hasDockerSock"`
		HostSecretPresent bool `json:"hostSecretPresent"`
		NetBlocked        bool `json:"netBlocked"`
	}
	if err := json.Unmarshal(raw, &probe); err != nil {
		t.Fatalf("unmarshal probe JSON %q: %v", string(raw), err)
	}
	if !probe.AppReadOnly || !probe.DataWritable || probe.HasDockerSock || probe.HostSecretPresent || !probe.NetBlocked {
		t.Fatalf("isolation invariant failed: %+v", probe)
	}

	// Verify stop removes container while preserving snapshot on disk.
	containerName := inst.dockerContainer
	inst.stopProcessPreserveSnapshot()
	if inst.isAlive() {
		t.Fatalf("expected stopped docker preview instance not alive")
	}
	if _, err := os.Stat(filepath.Join(snapDir, "package.json")); err != nil {
		t.Fatalf("expected snapshot preserved after stop: %v", err)
	}
	if err := exec.Command(dockerBin, "inspect", containerName).Run(); err == nil {
		t.Fatalf("expected container %s to be removed after stop", containerName)
	}
	_ = bytes.NewReader(nil)
	_ = httptest.NewRecorder()
}

func TestDockerPreviewEnsureNodeModulesMountpoint(t *testing.T) {
	t.Run("missing_node_modules_creates_empty_0555_dir", func(t *testing.T) {
		snapDir := t.TempDir()
		if err := ensureDockerNodeModulesMountpoint(snapDir); err != nil {
			t.Fatalf("ensureDockerNodeModulesMountpoint failed: %v", err)
		}
		mp := filepath.Join(snapDir, "node_modules")
		info, err := os.Lstat(mp)
		if err != nil {
			t.Fatalf("expected node_modules mountpoint to exist: %v", err)
		}
		if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			t.Fatalf("expected real dir, got mode=%v", info.Mode())
		}
		if perm := info.Mode().Perm(); perm != 0o555 {
			t.Fatalf("expected perm 0555, got %04o", perm)
		}
		entries, err := os.ReadDir(mp)
		if err != nil || len(entries) != 0 {
			t.Fatalf("expected empty node_modules, got len=%d err=%v", len(entries), err)
		}
	})

	t.Run("existing_empty_node_modules_succeeds_and_sets_0555", func(t *testing.T) {
		snapDir := t.TempDir()
		mp := filepath.Join(snapDir, "node_modules")
		if err := os.Mkdir(mp, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := ensureDockerNodeModulesMountpoint(snapDir); err != nil {
			t.Fatalf("expected existing empty node_modules to succeed, got %v", err)
		}
		info, err := os.Lstat(mp)
		if err != nil {
			t.Fatal(err)
		}
		if perm := info.Mode().Perm(); perm != 0o555 {
			t.Fatalf("expected perm 0555, got %04o", perm)
		}
	})

	t.Run("non_empty_node_modules_fails_closed", func(t *testing.T) {
		snapDir := t.TempDir()
		mp := filepath.Join(snapDir, "node_modules")
		if err := os.MkdirAll(filepath.Join(mp, "express"), 0o755); err != nil {
			t.Fatal(err)
		}
		err := ensureDockerNodeModulesMountpoint(snapDir)
		if err == nil || !strings.Contains(err.Error(), "冻结快照内禁止包含非空 node_modules") {
			t.Fatalf("expected non-empty node_modules fail-closed error, got %v", err)
		}
	})

	t.Run("symlink_and_file_node_modules_fail_closed", func(t *testing.T) {
		snapDir := t.TempDir()
		target := filepath.Join(t.TempDir(), "real_nm")
		if err := os.MkdirAll(target, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, filepath.Join(snapDir, "node_modules")); err != nil {
			t.Fatal(err)
		}
		if err := ensureDockerNodeModulesMountpoint(snapDir); err == nil || !strings.Contains(err.Error(), "符号链接") {
			t.Fatalf("expected symlink node_modules fail-closed error, got %v", err)
		}

		snapFileDir := t.TempDir()
		if err := os.WriteFile(filepath.Join(snapFileDir, "node_modules"), []byte("not-a-dir"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := ensureDockerNodeModulesMountpoint(snapFileDir); err == nil {
			t.Fatalf("expected regular file node_modules fail-closed error")
		}
	})

	t.Run("symlinked_snapDir_fails_closed", func(t *testing.T) {
		realSnap := t.TempDir()
		symSnap := filepath.Join(t.TempDir(), "sym-snap")
		if err := os.Symlink(realSnap, symSnap); err != nil {
			t.Fatal(err)
		}
		err := ensureDockerNodeModulesMountpoint(symSnap)
		if err == nil || !strings.Contains(err.Error(), "冻结快照根目录禁止为符号链接或非目录") {
			t.Fatalf("expected symlinked snapDir fail-closed error, got %v", err)
		}
		// Trailing slash must also be cleaned and rejected.
		errSlash := ensureDockerNodeModulesMountpoint(symSnap + string(filepath.Separator))
		if errSlash == nil || !strings.Contains(errSlash.Error(), "冻结快照根目录禁止为符号链接或非目录") {
			t.Fatalf("expected symlinked snapDir with trailing slash to fail closed, got %v", errSlash)
		}
	})

	t.Run("re_extract_and_cleanup_compatibility_with_0555_mountpoint", func(t *testing.T) {
		parent := t.TempDir()
		snapDir := filepath.Join(parent, "snap-cand-b1")
		if err := os.MkdirAll(snapDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := ensureDockerNodeModulesMountpoint(snapDir); err != nil {
			t.Fatal(err)
		}

		// Re-extract into preserved snapDir with existing empty 0555 node_modules.
		var buf bytes.Buffer
		gzw := gzip.NewWriter(&buf)
		tw := tar.NewWriter(gzw)
		pkgBody := []byte(`{"name":"wexam","scripts":{"start":"node server/index.js"}}`)
		if err := tw.WriteHeader(&tar.Header{Name: "package.json", Mode: 0o644, Size: int64(len(pkgBody))}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(pkgBody); err != nil {
			t.Fatal(err)
		}
		if err := tw.Close(); err != nil {
			t.Fatal(err)
		}
		if err := gzw.Close(); err != nil {
			t.Fatal(err)
		}
		if err := extractPreviewSnapshotTarGz(snapDir, buf.Bytes()); err != nil {
			t.Fatalf("extractPreviewSnapshotTarGz failed on snapDir with empty 0555 node_modules: %v", err)
		}
		if err := ensureDockerNodeModulesMountpoint(snapDir); err != nil {
			t.Fatalf("ensureDockerNodeModulesMountpoint after re-extract failed: %v", err)
		}

		// Cleanup via os.RemoveAll must succeed on empty 0555 subdir when parent snapDir is 0755.
		if err := os.RemoveAll(snapDir); err != nil {
			t.Fatalf("os.RemoveAll failed on snapDir with empty 0555 node_modules: %v", err)
		}
		if _, err := os.Stat(snapDir); !os.IsNotExist(err) {
			t.Fatalf("expected snapDir to be removed, stat err=%v", err)
		}
	})

	t.Run("startIsolatedDockerNodeProcess_prepares_mountpoint_before_run_and_rejects_nonempty", func(t *testing.T) {
		cacheRoot := t.TempDir()
		snapDir := t.TempDir()
		dataDir := filepath.Join(t.TempDir(), "data")
		pkgBytes := []byte(`{"name":"wexam","scripts":{"start":"node server/index.js"},"dependencies":{"express":"^4.21.0"}}`)
		lockBytes := []byte(`{"name":"wexam","lockfileVersion":3}`)
		if err := os.WriteFile(filepath.Join(snapDir, "package.json"), pkgBytes, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(snapDir, "package-lock.json"), lockBytes, 0o644); err != nil {
			t.Fatal(err)
		}

		target := previewDepRuntimeTarget{OS: "linux", Arch: "arm64", NodeMajor: 22, NodeVersion: "22.24.0"}
		expectedKey, err := computeSnapshotDepCacheKey(snapDir, target)
		if err != nil {
			t.Fatal(err)
		}
		slotDir := filepath.Join(cacheRoot, expectedKey.CacheKey)
		slotNM := filepath.Join(slotDir, "node_modules")
		if err := os.MkdirAll(filepath.Join(slotNM, "express"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(slotNM, "express", "index.js"), []byte("module.exports={}"), 0o444); err != nil {
			t.Fatal(err)
		}
		manifest := previewDepCacheManifest{
			SchemaVersion:     previewDepCacheSchemaVersion,
			CacheKey:          expectedKey.CacheKey,
			KeyDigest:         expectedKey.KeyDigest,
			Platform:          previewDepCacheManifestPlatform{OS: target.OS, Arch: target.Arch},
			NodeMajor:         target.NodeMajor,
			NodeVersion:       target.NodeVersion,
			PackageJSONSHA256: expectedKey.PackageJSONSHA256,
			LockMode:          expectedKey.LockMode,
			LockFiles:         expectedKey.LockFiles,
		}
		manifestBytes, err := json.Marshal(manifest)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(slotDir, previewDepCacheManifestName), manifestBytes, 0o444); err != nil {
			t.Fatal(err)
		}
		// Make cache slot strictly read-only as required by verifyReadOnlyNodeModulesDir.
		_ = os.Chmod(filepath.Join(slotNM, "express"), 0o555)
		_ = os.Chmod(slotNM, 0o555)
		_ = os.Chmod(slotDir, 0o555)
		t.Cleanup(func() {
			_ = os.Chmod(slotDir, 0o755)
			_ = os.Chmod(slotNM, 0o755)
			_ = os.Chmod(filepath.Join(slotNM, "express"), 0o755)
		})

		binDir := t.TempDir()
		logPath := filepath.Join(binDir, "docker.log")
		mpCheckPath := filepath.Join(binDir, "mp.mode")
		fakeDocker := filepath.Join(binDir, "docker")
		script := "#!/bin/sh\necho \"$@\" >> \"" + logPath + "\"\n" +
			"if [ \"$1\" = \"image\" ] && [ \"$2\" = \"inspect\" ]; then\n" +
			"  case \"$*\" in\n" +
			"    *\"Config.Env\"*) echo '{\"os\":\"linux\",\"arch\":\"arm64\",\"env\":[\"NODE_VERSION=22.24.0\"]}'; exit 0 ;;\n" +
			"    *) echo sha256:verified22; exit 0 ;;\n" +
			"  esac\n" +
			"fi\n" +
			"if [ \"$1\" = \"run\" ]; then\n" +
			"  if [ -d \"" + filepath.Join(snapDir, "node_modules") + "\" ]; then echo present > \"" + mpCheckPath + "\"; fi\n" +
			"  echo fake-run-stop >&2\n" +
			"  exit 42\n" +
			"fi\n" +
			"exit 1\n"
		if err := os.WriteFile(fakeDocker, []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PATH", binDir)
		t.Setenv("WEBUDDY_PREVIEW_RUNTIME", "docker")
		t.Setenv("WEBUDDY_PREVIEW_DOCKER_IMAGE", "node:22-bookworm")
		t.Setenv("WEBUDDY_PREVIEW_DOCKER_CACHE_ROOT", cacheRoot)
		t.Setenv("WEBUDDY_PREVIEW_CACHE_ROOT", "")
		t.Setenv("WEBUDDY_PREVIEW_DOCKER_NODE_MODULES_DIR", "")
		t.Setenv("WEBUDDY_PREVIEW_NODE_MODULES_DIR", "")

		mgr := &candidatePreviewManager{maxActive: 1}
		inst := &candidatePreviewInstance{CandidateID: "cand-b1-mp", SnapshotDir: snapDir, DataRootDir: dataDir}
		err = mgr.startIsolatedNodeOrStaticProcess(context.Background(), inst, "")
		if err == nil || !strings.Contains(err.Error(), "fake-run-stop") {
			t.Fatalf("expected fake docker run invocation error, got %v", err)
		}
		if raw, rErr := os.ReadFile(mpCheckPath); rErr != nil || strings.TrimSpace(string(raw)) != "present" {
			t.Fatalf("expected node_modules mountpoint to exist BEFORE docker run, err=%v raw=%q", rErr, string(raw))
		}
		info, lErr := os.Lstat(filepath.Join(snapDir, "node_modules"))
		if lErr != nil || info.Mode().Perm() != 0o555 {
			t.Fatalf("expected node_modules perm 0555, got err=%v mode=%v", lErr, info)
		}

		// Now test fail-closed when snapshot already contains non-empty node_modules: docker run MUST NOT be called.
		snapNonEmpty := t.TempDir()
		if err := os.WriteFile(filepath.Join(snapNonEmpty, "package.json"), pkgBytes, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(snapNonEmpty, "package-lock.json"), lockBytes, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(snapNonEmpty, "node_modules", "evil"), 0o755); err != nil {
			t.Fatal(err)
		}
		_ = os.WriteFile(logPath, nil, 0o644)
		inst2 := &candidatePreviewInstance{CandidateID: "cand-b1-nonempty", SnapshotDir: snapNonEmpty, DataRootDir: filepath.Join(t.TempDir(), "data2")}
		err2 := mgr.startIsolatedNodeOrStaticProcess(context.Background(), inst2, "")
		if err2 == nil || !strings.Contains(err2.Error(), "冻结快照内禁止包含非空 node_modules") {
			t.Fatalf("expected fail-closed non-empty node_modules error, got %v", err2)
		}
		logBytes, _ := os.ReadFile(logPath)
		if strings.Contains(string(logBytes), "run ") {
			t.Fatalf("docker run MUST NOT execute when snapshot has non-empty node_modules, log=%q", string(logBytes))
		}
	})
}
