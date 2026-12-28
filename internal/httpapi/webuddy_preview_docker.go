package httpapi

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"agentflow/internal/preview"
)

const (
	defaultPreviewDockerImage = "node:20-bookworm"
	defaultPreviewDockerPort  = 3000
	dockerPreviewBridgeScript = `const net=require('net');const p=Number(process.argv[1]||3000);const s=net.connect({host:'127.0.0.1',port:p});let ok=false;s.once('connect',()=>{ok=true;process.stdout.write('OK\n');process.stdin.pipe(s);s.pipe(process.stdout);});s.on('error',e=>{if(!ok)process.stderr.write((e&&e.message)||'connect error');process.exit(1);});s.on('close',()=>process.exit(0));process.stdin.on('end',()=>s.end());`
)

var safeDockerImageRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:@/-]{0,199}$`)
var safeNodeEntryTokenRe = regexp.MustCompile(`^[A-Za-z0-9._/-]+$`)

type previewPackageJSON struct {
	Scripts              map[string]string `json:"scripts"`
	Dependencies         map[string]string `json:"dependencies"`
	OptionalDependencies map[string]string `json:"optionalDependencies"`
	Engines              map[string]string `json:"engines"`
}

func (p previewPackageJSON) runtimeDependencyCount() int {
	return len(p.Dependencies) + len(p.OptionalDependencies)
}

func shouldUseDockerPreviewRuntime() bool {
	pref := strings.ToLower(strings.TrimSpace(os.Getenv("WEBUDDY_PREVIEW_RUNTIME")))
	if pref == "docker" {
		return true
	}
	if pref == "host" {
		return false
	}
	_, nodeErr := exec.LookPath("node")
	_, npmErr := exec.LookPath("npm")
	return nodeErr != nil || npmErr != nil
}

func resolvePreviewDockerImage() (string, error) {
	img := strings.TrimSpace(os.Getenv("WEBUDDY_PREVIEW_DOCKER_IMAGE"))
	if img == "" {
		img = defaultPreviewDockerImage
	}
	if !safeDockerImageRe.MatchString(img) || strings.HasPrefix(img, "-") {
		return "", fmt.Errorf("无效的 Docker 预览镜像名称: %q", img)
	}
	return img, nil
}

func parsePreviewPackageJSON(pkgPath string) (previewPackageJSON, error) {
	raw, err := os.ReadFile(pkgPath)
	if err != nil {
		return previewPackageJSON{}, err
	}
	var pkg previewPackageJSON
	if err := json.Unmarshal(raw, &pkg); err != nil {
		return previewPackageJSON{}, fmt.Errorf("解析 package.json 失败: %w", err)
	}
	return pkg, nil
}

// resolveDockerPreviewStartCmd picks a safe container start command without shell interpolation.
func resolveDockerPreviewStartCmd(snapDir string, pkg previewPackageJSON) ([]string, error) {
	if start := strings.TrimSpace(pkg.Scripts["start"]); start != "" {
		fields := strings.Fields(start)
		if len(fields) == 2 && fields[0] == "node" && safeNodeEntryTokenRe.MatchString(fields[1]) && !strings.HasPrefix(fields[1], "/") && !strings.Contains(fields[1], "..") {
			return []string{"node", fields[1]}, nil
		}
		return []string{"npm", "start"}, nil
	}
	if strings.TrimSpace(pkg.Scripts["dev"]) != "" {
		return []string{"npm", "run", "dev"}, nil
	}
	if _, err := os.Stat(filepath.Join(snapDir, "server", "index.js")); err == nil {
		return []string{"node", "server/index.js"}, nil
	}
	if _, err := os.Stat(filepath.Join(snapDir, "server.js")); err == nil {
		return []string{"node", "server.js"}, nil
	}
	return nil, errors.New("package.json 未提供可启动的 Node 预览入口")
}

type dockerPreviewRunSpec struct {
	ContainerName string
	Image         string
	Port          int
	SnapDir       string
	DataDir       string
	NodeModules   string // optional read-only external isolated cache dir mounted at /app/node_modules
	CandidateID   string
	UpstreamHTTPS bool
	StartCmd      []string
	Env           map[string]string
	BuildCommands [][]string
	SeedCommands  [][]string
	SeedMarker    string
}

func shellSingleQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func buildDockerPreviewEntryScript(spec dockerPreviewRunSpec) string {
	var b strings.Builder
	for _, argv := range spec.BuildCommands {
		if len(argv) == 0 {
			continue
		}
		for i, tok := range argv {
			if i > 0 {
				b.WriteByte(' ')
			}
			b.WriteString(shellSingleQuote(tok))
		}
		b.WriteString(" || exit $?; ")
	}
	if len(spec.SeedCommands) > 0 {
		marker := strings.TrimSpace(spec.SeedMarker)
		if marker == "" {
			marker = defaultPreviewSeedMarker
		}
		markerPath := "/data/" + strings.TrimPrefix(filepath.ToSlash(filepath.Clean(marker)), "/")
		attemptPath := "/data/" + defaultPreviewSeedAttemptMarker
		b.WriteString("if [ ! -f ")
		b.WriteString(shellSingleQuote(markerPath))
		b.WriteString(" ]; then ")
		onFailure := " || true; "
		if spec.SeedMarker == "" {
			b.WriteString("touch ")
			b.WriteString(shellSingleQuote(attemptPath))
			b.WriteString(" || true; seed_ok=1; ")
			onFailure = " || seed_ok=0; "
		}
		for _, argv := range spec.SeedCommands {
			if len(argv) == 0 {
				continue
			}
			for i, tok := range argv {
				if i > 0 {
					b.WriteByte(' ')
				}
				b.WriteString(shellSingleQuote(tok))
			}
			b.WriteString(onFailure)
		}
		if spec.SeedMarker == "" {
			b.WriteString(`[ "$seed_ok" = 1 ] && touch `)
			b.WriteString(shellSingleQuote(markerPath))
			b.WriteString(" && rm -f ")
			b.WriteString(shellSingleQuote(attemptPath))
			b.WriteString(" || true; ")
		}
		b.WriteString("fi; ")
	} else if !shouldSkipImplicitSeed(spec.DataDir) {
		b.WriteString("if [ -f /app/scripts/seed_demo.js ] && [ ! -f /data/.ade_seeded ]; then touch /data/.ade_seed_attempted || true; node /app/scripts/seed_demo.js && touch /data/.ade_seeded && rm -f /data/.ade_seed_attempted || true; fi; ")
	}
	b.WriteString("exec \"$@\"")
	return b.String()
}

func buildDockerPreviewRunArgs(spec dockerPreviewRunSpec) []string {
	publicScheme := "http"
	cookieSecure := "0"
	if spec.UpstreamHTTPS {
		publicScheme = "https"
		cookieSecure = "1"
	}
	port := spec.Port
	if port <= 0 {
		port = defaultPreviewDockerPort
	}
	args := []string{
		"run", "-d", "--rm",
		"--name", spec.ContainerName,
		"--label", "webuddy.preview=1",
		"--label", "webuddy.candidate=" + safeTakeoverFilename(spec.CandidateID),
		"--pull=never",
		"--network=none",
		"--read-only",
		"--tmpfs", "/tmp:rw,noexec,nosuid,size=64m",
		"--cap-drop=ALL",
		"--security-opt=no-new-privileges:true",
		"--pids-limit=128",
		"--memory=512m",
		"--cpus=1",
		"--user=1000:1000",
		"-w", "/app",
		"-v", spec.SnapDir + ":/app:ro",
		"-v", spec.DataDir + ":/data:rw",
	}
	if strings.TrimSpace(spec.NodeModules) != "" {
		args = append(args, "-v", spec.NodeModules+":/app/node_modules:ro")
	}
	// Apply contract env only if valid & non-secret; system isolation vars below always override.
	if len(spec.Env) > 0 && preview.ValidateContractEnv(spec.Env) == nil {
		keys := make([]string, 0, len(spec.Env))
		for k := range spec.Env {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			args = append(args, "-e", k+"="+spec.Env[k])
		}
	}
	// Explicit minimal environment allowlist ONLY (never inherit host env, tokens, or secrets).
	args = append(args,
		"-e", fmt.Sprintf("PORT=%d", port),
		"-e", "HOST=127.0.0.1",
		"-e", "NODE_ENV=development",
		"-e", "DATA_DIR=/data",
		"-e", "COOKIE_SECURE="+cookieSecure,
		"-e", fmt.Sprintf("PUBLIC_URL=%s://127.0.0.1:%d", publicScheme, port),
		"-e", "SESSION_SECRET=webuddy-cand-"+safeTakeoverFilename(spec.CandidateID),
		"-e", "HOME=/tmp",
		"-e", "npm_config_cache=/tmp/.npm",
		"-e", "npm_config_offline=true",
		"-e", "npm_config_update_notifier=false",
		spec.Image,
		"sh", "-c", buildDockerPreviewEntryScript(spec), "--",
	)
	args = append(args, spec.StartCmd...)
	return args
}

var adePreviewContainerPrefixes = []string{"webuddy-prev-", "webuddy-cand-"}

func isADEPreviewContainerName(name string) bool {
	trimmed := strings.TrimPrefix(strings.TrimSpace(name), "/")
	for _, prefix := range adePreviewContainerPrefixes {
		if strings.HasPrefix(trimmed, prefix) {
			return true
		}
	}
	return false
}

func filterADEPreviewContainerNames(names []string) []string {
	var out []string
	seen := map[string]bool{}
	for _, raw := range names {
		name := strings.TrimPrefix(strings.TrimSpace(raw), "/")
		if name == "" || seen[name] || !isADEPreviewContainerName(name) {
			continue
		}
		seen[name] = true
		out = append(out, name)
	}
	return out
}

// cleanupOrphanedPreviewContainers removes ONLY containers matching webuddy-prev- or webuddy-cand-
// prefixes so unrelated or Mode-A containers are never touched.
func cleanupOrphanedPreviewContainers(ctx context.Context, dockerBin string) ([]string, error) {
	if strings.TrimSpace(dockerBin) == "" {
		var err error
		dockerBin, err = exec.LookPath("docker")
		if err != nil {
			return nil, nil
		}
	}
	psCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	out, err := exec.CommandContext(psCtx, dockerBin, "ps", "-a", "--format", "{{.Names}}").CombinedOutput()
	cancel()
	if err != nil {
		return nil, fmt.Errorf("list preview containers: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	targets := filterADEPreviewContainerNames(strings.Split(string(out), "\n"))
	var removed []string
	for _, name := range targets {
		rmCtx, rmCancel := context.WithTimeout(ctx, 5*time.Second)
		rmErr := exec.CommandContext(rmCtx, dockerBin, "rm", "-f", name).Run()
		rmCancel()
		if rmErr == nil {
			removed = append(removed, name)
		}
	}
	return removed, nil
}

func (m *candidatePreviewManager) CleanupOrphanedDockerPreviews(ctx context.Context) ([]string, error) {
	if !shouldUseDockerPreviewRuntime() {
		return nil, nil
	}
	return cleanupOrphanedPreviewContainers(ctx, "")
}

func makeDockerPreviewContainerName(candidateID string) string {
	var b [4]byte
	_, _ = rand.Read(b[:])
	slug := strings.ToLower(safeTakeoverFilename(candidateID))
	if len(slug) > 32 {
		slug = slug[:32]
	}
	return fmt.Sprintf("webuddy-prev-%s-%s", slug, hex.EncodeToString(b[:]))
}

// resolveVerifiedLocalDockerImage verifies that img exists locally without pulling
// and returns the immutable local image reference/ID to pass to `docker run --pull=never`.
func resolveVerifiedLocalDockerImage(ctx context.Context, dockerBin, img string) (string, error) {
	inspectCtx, inspectCancel := context.WithTimeout(ctx, 8*time.Second)
	inspectOut, inspectErr := exec.CommandContext(inspectCtx, dockerBin, "image", "inspect", "--format", "{{.Id}}", "--", img).CombinedOutput()
	inspectCancel()
	if inspectErr == nil {
		if id := strings.TrimSpace(string(inspectOut)); id != "" {
			return id, nil
		}
		return img, nil
	}
	// Fallback for Docker containerd stores where `docker images` lists the tag
	// even if short-name `docker image inspect <repo:tag>` misses it: resolve exact tag -> sha256 ID.
	listCtx, listCancel := context.WithTimeout(ctx, 8*time.Second)
	listOut, listErr := exec.CommandContext(listCtx, dockerBin, "images", "--no-trunc", "--format", "{{.Repository}}:{{.Tag}}\t{{.ID}}").CombinedOutput()
	listCancel()
	if listErr == nil {
		for _, line := range strings.Split(string(listOut), "\n") {
			parts := strings.SplitN(strings.TrimSpace(line), "\t", 2)
			if len(parts) != 2 {
				continue
			}
			repoTag, id := strings.TrimSpace(parts[0]), strings.TrimSpace(parts[1])
			if (repoTag == img || repoTag == "docker.io/library/"+img) && id != "" {
				vCtx, vCancel := context.WithTimeout(ctx, 8*time.Second)
				vOut, vErr := exec.CommandContext(vCtx, dockerBin, "image", "inspect", "--format", "{{.Id}}", "--", id).CombinedOutput()
				vCancel()
				if vErr == nil && strings.TrimSpace(string(vOut)) != "" {
					return strings.TrimSpace(string(vOut)), nil
				}
			}
		}
	}
	return "", fmt.Errorf("本机 Docker 未预置隔离预览镜像 %s（离线模式禁止拉取镜像）: %s", img, strings.TrimSpace(string(inspectOut)))
}

// ensureDockerNodeModulesMountpoint guarantees that <snapDir>/node_modules exists
// as an empty read-only (0555) directory before `docker run` mounts /app:ro and
// /app/node_modules:ro, avoiding runc EROFS mkdirat failures while failing closed
// on any pre-existing non-empty directory, symlink, or regular file.
func ensureDockerNodeModulesMountpoint(snapDir string) error {
	absSnap, err := filepath.Abs(snapDir)
	if err != nil {
		return err
	}
	snapInfo, err := os.Lstat(absSnap)
	if err != nil {
		return fmt.Errorf("检查冻结快照根目录失败: %w", err)
	}
	if snapInfo.Mode()&os.ModeSymlink != 0 || !snapInfo.IsDir() {
		return errors.New("冻结快照根目录禁止为符号链接或非目录")
	}
	mp := filepath.Join(absSnap, "node_modules")
	info, err := os.Lstat(mp)
	if err != nil {
		if os.IsNotExist(err) {
			if mkErr := os.Mkdir(mp, 0o555); mkErr != nil {
				return fmt.Errorf("创建 Docker 预览 node_modules 挂载点失败: %w", mkErr)
			}
			if chErr := os.Chmod(mp, 0o555); chErr != nil {
				return fmt.Errorf("设置 Docker 预览 node_modules 挂载点权限失败: %w", chErr)
			}
			return nil
		}
		return fmt.Errorf("检查冻结快照 node_modules 挂载点失败: %w", err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return errors.New("冻结快照内禁止包含 node_modules 符号链接")
	}
	if !info.IsDir() {
		return errors.New("冻结快照内 node_modules 必须为空目录，禁止包含同名文件")
	}
	entries, err := os.ReadDir(mp)
	if err != nil {
		return fmt.Errorf("读取冻结快照 node_modules 目录失败: %w", err)
	}
	if len(entries) > 0 {
		return errors.New("冻结快照内禁止包含非空 node_modules")
	}
	if err := os.Chmod(mp, 0o555); err != nil {
		return fmt.Errorf("设置冻结快照 node_modules 空挂载点只读权限失败: %w", err)
	}
	return nil
}

func (m *candidatePreviewManager) startIsolatedDockerNodeProcess(ctx context.Context, inst *candidatePreviewInstance, pkgPath string) error {
	return m.startIsolatedDockerNodeProcessWithContract(ctx, inst, pkgPath, nil)
}

func (m *candidatePreviewManager) startIsolatedDockerNodeProcessWithContract(ctx context.Context, inst *candidatePreviewInstance, pkgPath string, contract *preview.ADEContract) error {
	dockerBin, err := exec.LookPath("docker")
	if err != nil {
		return errors.New("宿主机缺少 node/npm 且未找到 docker，无法启动隔离预览（离线模式禁止自动安装软件）")
	}
	img, err := resolvePreviewDockerImage()
	if err != nil {
		return err
	}
	// Verify local image exists strictly offline (never pull) and pin to immutable local image ID.
	resolvedImg, err := resolveVerifiedLocalDockerImage(ctx, dockerBin, img)
	if err != nil {
		return err
	}
	runtimeTarget, runtimeMetaErr := inspectVerifiedDockerImageRuntime(ctx, dockerBin, resolvedImg, img)

	pkg, err := parsePreviewPackageJSON(pkgPath)
	if err != nil {
		return err
	}
	if runtimeMetaErr == nil {
		if err := validatePreviewNodeEngines(pkg.Engines["node"], runtimeTarget); err != nil {
			return err
		}
	}

	var startCmd []string
	var contractEnv map[string]string
	var buildCmds [][]string
	var seedCmds [][]string
	var seedMarker string
	port := defaultPreviewDockerPort
	quickPaths := detectPreviewQuickPaths(inst.SnapshotDir)
	if contract != nil {
		if contract.Preview.Port > 0 {
			port = contract.Preview.Port
		}
		for _, bc := range contract.Build.Commands {
			argv, bErr := preview.ParseCommandArgv(bc)
			if bErr != nil {
				return bErr
			}
			buildCmds = append(buildCmds, argv)
		}
		if strings.TrimSpace(contract.Preview.Command) != "" {
			argv, pErr := preview.ParseCommandArgv(contract.Preview.Command)
			if pErr != nil {
				return pErr
			}
			startCmd = argv
		}
		if len(contract.Preview.Env) > 0 {
			if eErr := preview.ValidateContractEnv(contract.Preview.Env); eErr != nil {
				return eErr
			}
			contractEnv = contract.Preview.Env
		}
		for _, sc := range contract.Seed.Commands {
			argv, sErr := preview.ParseCommandArgv(sc)
			if sErr != nil {
				return sErr
			}
			seedCmds = append(seedCmds, argv)
		}
		seedMarker = contract.Seed.MarkerFile
		if len(contract.Preview.QuickPaths) > 0 {
			quickPaths = append([]string(nil), contract.Preview.QuickPaths...)
		}
	}
	if len(startCmd) == 0 {
		startCmd, err = resolveDockerPreviewStartCmd(inst.SnapshotDir, pkg)
		if err != nil {
			return err
		}
	}

	var nmMount string
	if depCount := pkg.runtimeDependencyCount(); depCount > 0 {
		// Never trust workspace/snapshot node_modules as dependency cache or lockfile.
		if !hasAnyDockerAdminCacheEnv() {
			if runtimeMetaErr == nil {
				expectedKey, keyErr := computeSnapshotDepCacheKey(inst.SnapshotDir, runtimeTarget)
				if keyErr != nil {
					return keyErr
				}
				return fmt.Errorf("离线 Docker 隔离预览缺少预构建的隔离依赖缓存 node_modules（应用声明了 %d 个依赖，期望 cacheKey=%s，平台=%s，Node=%d，锁模式=%s；请先由管理员准备只读缓存并配置 WEBUDDY_PREVIEW_DOCKER_CACHE_ROOT 或 WEBUDDY_PREVIEW_DOCKER_NODE_MODULES_DIR）；预览容器禁用外网且禁止使用工作区自带 node_modules",
					depCount, expectedKey.CacheKey, expectedKey.Platform.platformString(), expectedKey.Platform.NodeMajor, expectedKey.LockMode)
			}
			return fmt.Errorf("离线 Docker 隔离预览缺少预构建的隔离依赖缓存 node_modules（应用声明了 %d 个依赖，请先由管理员准备只读缓存并配置 WEBUDDY_PREVIEW_DOCKER_CACHE_ROOT 或 WEBUDDY_PREVIEW_DOCKER_NODE_MODULES_DIR）；预览容器禁用外网且禁止联网下载依赖", depCount)
		}
		if runtimeMetaErr != nil {
			return fmt.Errorf("离线 Docker 隔离预览无法确定镜像运行平台与 Node 主版本，拒绝挂载未校验的依赖缓存: %w", runtimeMetaErr)
		}
		expectedKey, err := computeSnapshotDepCacheKey(inst.SnapshotDir, runtimeTarget)
		if err != nil {
			return err
		}
		nmMount, err = resolveConfiguredAdminDepCache(inst.SnapshotDir, expectedKey, true)
		if err != nil {
			return err
		}
	} else if nmInfo, nmErr := os.Lstat(filepath.Join(inst.SnapshotDir, "node_modules")); nmErr == nil && nmInfo.Mode()&os.ModeSymlink != 0 {
		return errors.New("冻结快照内禁止包含 node_modules 符号链接")
	}

	// Ensure parent preview data root stays private to host user while candidate scratch DATA_DIR
	// is writable by the non-root container UID (1000:1000).
	_ = os.Chmod(filepath.Dir(inst.DataRootDir), 0o700)
	if err := os.MkdirAll(inst.DataRootDir, 0o777); err != nil {
		return err
	}
	_ = os.Chmod(inst.DataRootDir, 0o777)

	absSnap, err := filepath.Abs(inst.SnapshotDir)
	if err != nil {
		return err
	}
	absData, err := filepath.Abs(inst.DataRootDir)
	if err != nil {
		return err
	}
	if nmMount != "" {
		if err := ensureDockerNodeModulesMountpoint(absSnap); err != nil {
			return err
		}
	}

	containerName := makeDockerPreviewContainerName(inst.CandidateID)
	runArgs := buildDockerPreviewRunArgs(dockerPreviewRunSpec{
		ContainerName: containerName,
		Image:         resolvedImg,
		Port:          port,
		SnapDir:       absSnap,
		DataDir:       absData,
		NodeModules:   nmMount,
		CandidateID:   inst.CandidateID,
		UpstreamHTTPS: inst.UpstreamHTTPS,
		StartCmd:      startCmd,
		Env:           contractEnv,
		BuildCommands: buildCmds,
		SeedCommands:  seedCmds,
		SeedMarker:    seedMarker,
	})

	runCtx, runCancel := context.WithTimeout(ctx, 20*time.Second)
	runOut, runErr := exec.CommandContext(runCtx, dockerBin, runArgs...).CombinedOutput()
	runCancel()
	if runErr != nil {
		return fmt.Errorf("启动离线 Docker 隔离预览容器失败: %v (%s)", runErr, strings.TrimSpace(string(runOut)))
	}

	inst.Port = port
	inst.UpstreamURL = fmt.Sprintf("http://127.0.0.1:%d", port)
	inst.QuickPaths = quickPaths
	inst.Command = fmt.Sprintf("docker(--network=none %s): %s", img, strings.Join(startCmd, " "))
	inst.mu.Lock()
	inst.dockerBinary = dockerBin
	inst.dockerContainer = containerName
	inst.dockerPort = port
	inst.dockerTransport = &http.Transport{
		DialContext:         inst.dialDockerLoopback,
		MaxIdleConns:        8,
		MaxIdleConnsPerHost: 8,
		IdleConnTimeout:     60 * time.Second,
		DisableCompression:  true,
	}
	inst.mu.Unlock()

	// Stream container logs in background without keeping container tied to request ctx.
	logCmd := exec.Command(dockerBin, "logs", "-f", containerName)
	logOut, _ := logCmd.StdoutPipe()
	logErr, _ := logCmd.StderrPipe()
	if logCmd.Start() == nil {
		scanPipe := func(r io.Reader) {
			if r == nil {
				return
			}
			sc := bufio.NewScanner(r)
			for sc.Scan() {
				inst.appendLog(sc.Text())
			}
		}
		go scanPipe(logOut)
		go scanPipe(logErr)
		go func() {
			_ = logCmd.Wait()
		}()
	}

	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		probeCtx, probeCancel := context.WithTimeout(ctx, 2*time.Second)
		conn, dErr := inst.dialDockerLoopback(probeCtx, "tcp", fmt.Sprintf("127.0.0.1:%d", port))
		probeCancel()
		if dErr == nil {
			_ = conn.Close()
			inst.mu.Lock()
			inst.active = true
			inst.exited = false
			inst.mu.Unlock()
			inst.touch()
			return nil
		}
		// Check whether container already exited early.
		stCtx, stCancel := context.WithTimeout(ctx, 2*time.Second)
		stOut, stErr := exec.CommandContext(stCtx, dockerBin, "inspect", "-f", "{{.State.Running}}", containerName).CombinedOutput()
		stCancel()
		if stErr != nil || strings.TrimSpace(string(stOut)) != "true" {
			inst.stopProcessPreserveSnapshot()
			return fmt.Errorf("Docker 隔离预览容器提前退出: %s", strings.Join(inst.snapshotLogs(), " | "))
		}
		time.Sleep(300 * time.Millisecond)
	}
	inst.stopProcessPreserveSnapshot()
	return fmt.Errorf("Docker 隔离预览服务 30 秒内未就绪: %s", strings.Join(inst.snapshotLogs(), " | "))
}

func (inst *candidatePreviewInstance) upstreamTransport() http.RoundTripper {
	inst.mu.Lock()
	defer inst.mu.Unlock()
	if inst.dockerContainer != "" && inst.dockerTransport != nil {
		return inst.dockerTransport
	}
	return nil
}

// dialDockerLoopback bridges a single host-side TCP stream to container 127.0.0.1:<port>
// over `docker exec -i` stdio pipes while the container itself stays strictly on `--network=none`.
func (inst *candidatePreviewInstance) dialDockerLoopback(ctx context.Context, _, _ string) (net.Conn, error) {
	inst.mu.Lock()
	dockerBin := inst.dockerBinary
	container := inst.dockerContainer
	port := inst.dockerPort
	inst.mu.Unlock()
	if dockerBin == "" || container == "" || port <= 0 {
		return nil, errors.New("docker preview instance not running")
	}

	cmd := exec.Command(dockerBin, "exec", "-i", container, "node", "-e", dockerPreviewBridgeScript, strconv.Itoa(port))
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return nil, err
	}
	var errBuf strings.Builder
	stderr, err := cmd.StderrPipe()
	if err != nil {
		_ = stdin.Close()
		_ = stdout.Close()
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		_ = stdout.Close()
		_ = stderr.Close()
		return nil, err
	}

	br := bufio.NewReader(stdout)
	readyCh := make(chan error, 1)
	go func() {
		line, rErr := br.ReadString('\n')
		if rErr != nil {
			errBytes, _ := io.ReadAll(io.LimitReader(stderr, 512))
			errBuf.Write(errBytes)
			readyCh <- fmt.Errorf("docker loopback bridge read failed: %w (%s)", rErr, strings.TrimSpace(errBuf.String()))
			return
		}
		if strings.TrimSpace(line) != "OK" {
			readyCh <- fmt.Errorf("docker loopback bridge unexpected handshake: %q", strings.TrimSpace(line))
			return
		}
		readyCh <- nil
	}()

	select {
	case <-ctx.Done():
		_ = stdin.Close()
		_ = stdout.Close()
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		_ = cmd.Wait()
		return nil, ctx.Err()
	case err := <-readyCh:
		if err != nil {
			_ = stdin.Close()
			_ = stdout.Close()
			if cmd.Process != nil {
				_ = cmd.Process.Kill()
			}
			_ = cmd.Wait()
			return nil, err
		}
	}

	go func() {
		_, _ = io.Copy(io.Discard, stderr)
	}()

	return &dockerExecConn{
		cmd:       cmd,
		stdin:     stdin,
		stdout:    stdout,
		br:        br,
		container: container,
		port:      port,
	}, nil
}

type dockerExecAddr string

func (a dockerExecAddr) Network() string { return "docker-exec" }
func (a dockerExecAddr) String() string  { return string(a) }

type dockerExecConn struct {
	cmd       *exec.Cmd
	stdin     io.WriteCloser
	stdout    io.ReadCloser
	br        *bufio.Reader
	container string
	port      int
	closeOnce sync.Once
}

func (c *dockerExecConn) Read(p []byte) (int, error)  { return c.br.Read(p) }
func (c *dockerExecConn) Write(p []byte) (int, error) { return c.stdin.Write(p) }
func (c *dockerExecConn) Close() error {
	c.closeOnce.Do(func() {
		_ = c.stdin.Close()
		_ = c.stdout.Close()
		if c.cmd != nil && c.cmd.Process != nil {
			done := make(chan struct{})
			go func() {
				_ = c.cmd.Wait()
				close(done)
			}()
			select {
			case <-done:
			case <-time.After(150 * time.Millisecond):
				_ = c.cmd.Process.Kill()
				<-done
			}
		}
	})
	return nil
}
func (c *dockerExecConn) LocalAddr() net.Addr { return dockerExecAddr("host-preview-proxy") }
func (c *dockerExecConn) RemoteAddr() net.Addr {
	return dockerExecAddr(fmt.Sprintf("%s:127.0.0.1:%d", c.container, c.port))
}
func (c *dockerExecConn) SetDeadline(time.Time) error      { return nil }
func (c *dockerExecConn) SetReadDeadline(time.Time) error  { return nil }
func (c *dockerExecConn) SetWriteDeadline(time.Time) error { return nil }
