package httpapi

import (
	"bytes"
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
