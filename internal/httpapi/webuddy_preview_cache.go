package httpapi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"
)

const (
	previewDepCacheSchemaVersion = 1
	previewDepCacheManifestName  = "cache-manifest.json"
	previewDepLockModeLocked     = "locked"
	previewDepLockModeManifest   = "manifest-only"
	maxPreviewManifestBytes      = 4 << 20
	maxPreviewResolutionBytes    = 32 << 20
)

// previewTrackedLockfileNames defines the ONLY snapshot-root lockfiles recognized
// for dependency cache key computation (in fixed canonical order).
// Workspace/snapshot node_modules (including node_modules/.package-lock.json) is NEVER treated as a lockfile.
var previewTrackedLockfileNames = []string{
	"package-lock.json",
	"npm-shrinkwrap.json",
	"pnpm-lock.yaml",
	"yarn.lock",
	"bun.lock",
	"bun.lockb",
}

var (
	safePlatformTokenRe   = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,31}$`)
	nodeMajorSemverRe     = regexp.MustCompile(`^v?(\d+)(?:\.\d+){0,2}(?:[+-].*)?$`)
	nodeImageTagMajorRe   = regexp.MustCompile(`(?:^|/)node:(\d+)(?:[.\-_]|$)`)
	simpleMinNodeEngineRe = regexp.MustCompile(`^\s*>=\s*v?(\d+)(?:\.\d+){0,2}\s*$`)
	hexSHA256Re           = regexp.MustCompile(`^[0-9a-fA-F]{64}$`)
)

type previewDepRuntimeTarget struct {
	OS          string `json:"os"`
	Arch        string `json:"arch"`
	NodeMajor   int    `json:"nodeMajor"`
	NodeVersion string `json:"nodeVersion,omitempty"`
}

func (t previewDepRuntimeTarget) valid() bool {
	return safePlatformTokenRe.MatchString(t.OS) && safePlatformTokenRe.MatchString(t.Arch) && t.NodeMajor > 0
}

func (t previewDepRuntimeTarget) platformString() string {
	return t.OS + "/" + t.Arch
}

type previewDepLockFileDigest struct {
	Name   string `json:"name"`
	SHA256 string `json:"sha256"`
}

type previewDepCacheKey struct {
	SchemaVersion     int                        `json:"schemaVersion"`
	CacheKey          string                     `json:"cacheKey"`
	KeyDigest         string                     `json:"keyDigest"`
	Platform          previewDepRuntimeTarget    `json:"platform"`
	PackageJSONSHA256 string                     `json:"packageJsonSha256"`
	LockMode          string                     `json:"lockMode"`
	LockFiles         []previewDepLockFileDigest `json:"lockFiles"`
}

type previewDepGeneratedResolution struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
}

type previewDepCacheManifestPlatform struct {
	OS   string `json:"os"`
	Arch string `json:"arch"`
}

type previewDepCacheManifest struct {
	SchemaVersion       int                             `json:"schemaVersion"`
	CacheKey            string                          `json:"cacheKey"`
	KeyDigest           string                          `json:"keyDigest"`
	Platform            previewDepCacheManifestPlatform `json:"platform"`
	NodeMajor           int                             `json:"nodeMajor"`
	NodeVersion         string                          `json:"nodeVersion,omitempty"`
	PackageJSONSHA256   string                          `json:"packageJsonSha256"`
	LockMode            string                          `json:"lockMode"`
	LockFiles           []previewDepLockFileDigest      `json:"lockFiles"`
	GeneratedResolution *previewDepGeneratedResolution  `json:"generatedResolution,omitempty"`
	SourceRef           string                          `json:"sourceRef,omitempty"`
	BuiltAt             string                          `json:"builtAt,omitempty"`
}

func parseNodeMajorVersion(raw string) int {
	m := nodeMajorSemverRe.FindStringSubmatch(strings.TrimSpace(raw))
	if len(m) < 2 {
		return 0
	}
	v, err := strconv.Atoi(m[1])
	if err != nil || v <= 0 {
		return 0
	}
	return v
}

func parseNodeMajorFromImageRef(ref string) int {
	// Strip optional @sha256:... digest before inspecting tag.
	base := strings.TrimSpace(ref)
	if idx := strings.IndexByte(base, '@'); idx >= 0 {
		base = base[:idx]
	}
	m := nodeImageTagMajorRe.FindStringSubmatch(strings.ToLower(base))
	if len(m) < 2 {
		return 0
	}
	v, err := strconv.Atoi(m[1])
	if err != nil || v <= 0 {
		return 0
	}
	return v
}

func validatePreviewNodeEngines(enginesNode string, target previewDepRuntimeTarget) error {
	req := strings.TrimSpace(enginesNode)
	if req == "" || target.NodeMajor <= 0 {
		return nil
	}
	m := simpleMinNodeEngineRe.FindStringSubmatch(req)
	if len(m) < 2 {
		return nil
	}
	minMajor, err := strconv.Atoi(m[1])
	if err != nil || minMajor <= 0 {
		return nil
	}
	if target.NodeMajor < minMajor {
		ver := target.NodeVersion
		if ver == "" {
			ver = fmt.Sprintf("%d.x", target.NodeMajor)
		}
		return fmt.Errorf("候选快照 package.json 要求 engines.node=%q，但当前预览运行环境为 Node %s（主版本 %d），请使用匹配的离线 Node 镜像", req, ver, target.NodeMajor)
	}
	return nil
}

// inspectVerifiedDockerImageRuntime inspects local image metadata offline (no pull, no container run)
// to obtain the container platform (os/arch) and Node.js major version.
func inspectVerifiedDockerImageRuntime(ctx context.Context, dockerBin, resolvedID, requestedRef string) (previewDepRuntimeTarget, error) {
	inspectCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	const tmpl = `{"os":{{json .Os}},"arch":{{json .Architecture}},"env":{{json .Config.Env}}}`
	out, err := exec.CommandContext(inspectCtx, dockerBin, "image", "inspect", "--format", tmpl, "--", resolvedID).CombinedOutput()
	if err != nil {
		return previewDepRuntimeTarget{}, fmt.Errorf("检查本地 Docker 镜像运行平台元数据失败: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	var meta struct {
		OS   string   `json:"os"`
		Arch string   `json:"arch"`
		Env  []string `json:"env"`
	}
	if err := json.Unmarshal(bytesTrimSpace(out), &meta); err != nil {
		return previewDepRuntimeTarget{}, fmt.Errorf("解析本地 Docker 镜像元数据失败: %w", err)
	}
	target := previewDepRuntimeTarget{
		OS:   strings.ToLower(strings.TrimSpace(meta.OS)),
		Arch: strings.ToLower(strings.TrimSpace(meta.Arch)),
	}
	for _, kv := range meta.Env {
		if strings.HasPrefix(kv, "NODE_VERSION=") {
			val := strings.TrimSpace(strings.TrimPrefix(kv, "NODE_VERSION="))
			if major := parseNodeMajorVersion(val); major > 0 {
				target.NodeVersion = val
				target.NodeMajor = major
				break
			}
		}
	}
	if target.NodeMajor == 0 {
		target.NodeMajor = parseNodeMajorFromImageRef(requestedRef)
	}
	if !target.valid() {
		return previewDepRuntimeTarget{}, fmt.Errorf("无法从本地 Docker 镜像 %s 确定有效平台与 Node 主版本（os=%q arch=%q nodeMajor=%d）", requestedRef, target.OS, target.Arch, target.NodeMajor)
	}
	return target, nil
}

func detectHostNodeRuntimeTarget(ctx context.Context) (previewDepRuntimeTarget, error) {
	c, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(c, "node", "-v").CombinedOutput()
	if err != nil {
		return previewDepRuntimeTarget{}, fmt.Errorf("读取宿主机 Node 版本失败: %w", err)
	}
	ver := strings.TrimSpace(string(out))
	major := parseNodeMajorVersion(ver)
	target := previewDepRuntimeTarget{
		OS:          strings.ToLower(runtime.GOOS),
		Arch:        strings.ToLower(runtime.GOARCH),
		NodeMajor:   major,
		NodeVersion: strings.TrimPrefix(ver, "v"),
	}
	if !target.valid() {
		return previewDepRuntimeTarget{}, fmt.Errorf("无法确定宿主机运行平台与 Node 主版本（os=%q arch=%q version=%q）", target.OS, target.Arch, ver)
	}
	return target, nil
}

func bytesTrimSpace(in []byte) []byte {
	return []byte(strings.TrimSpace(string(in)))
}

func sha256HexBytes(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func isPathWithinRoot(childEval, rootEval string) bool {
	rel, err := filepath.Rel(rootEval, childEval)
	if err != nil {
		return false
	}
	if rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return false
	}
	return true
}

func hasUnsafePathChars(raw string) bool {
	return strings.ContainsAny(raw, "\x00\r\n:")
}

func hasRawParentTraversal(raw string) bool {
	norm := strings.ReplaceAll(raw, "\\", "/")
	for _, seg := range strings.Split(norm, "/") {
		if seg == ".." {
			return true
		}
	}
	return false
}

func isSafeSingleFilename(name string) bool {
	name = strings.TrimSpace(name)
	if name == "" || name == "." || name == ".." {
		return false
	}
	if strings.ContainsAny(name, "/\\\x00\r\n:") {
		return false
	}
	return filepath.Base(name) == name
}

func readSnapshotRegularFile(snapDirEval, snapDir, name string, maxBytes int64) ([]byte, bool, error) {
	if !isSafeSingleFilename(name) {
		return nil, false, fmt.Errorf("不安全的快照文件名: %q", name)
	}
	full := filepath.Join(snapDir, name)
	info, err := os.Lstat(full)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, false, nil
		}
		return nil, false, fmt.Errorf("读取快照文件 %s 状态失败: %w", name, err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return nil, true, fmt.Errorf("快照文件 %s 非普通文件或为符号链接，拒绝用于依赖缓存匹配", name)
	}
	if maxBytes > 0 && info.Size() > maxBytes {
		return nil, true, fmt.Errorf("快照文件 %s 体积超限（%d 字节）", name, info.Size())
	}
	evalPath, err := filepath.EvalSymlinks(full)
	if err != nil || !isPathWithinRoot(evalPath, snapDirEval) {
		return nil, true, fmt.Errorf("快照文件 %s 路径逃逸出快照目录，拒绝读取", name)
	}
	raw, err := os.ReadFile(evalPath)
	if err != nil {
		return nil, true, fmt.Errorf("读取快照文件 %s 失败: %w", name, err)
	}
	return raw, true, nil
}

// computeSnapshotDepCacheKey computes the deterministic dependency cache key strictly
// from the frozen snapshot's package.json, any tracked root lockfiles, and runtime target (os/arch/nodeMajor).
// Workspace/snapshot node_modules (including node_modules/.package-lock.json) is NEVER inspected as a lockfile.
func computeSnapshotDepCacheKey(snapDir string, target previewDepRuntimeTarget) (previewDepCacheKey, error) {
	if !target.valid() {
		return previewDepCacheKey{}, fmt.Errorf("无效的预览运行平台或 Node 主版本（os=%q arch=%q nodeMajor=%d）", target.OS, target.Arch, target.NodeMajor)
	}
	snapAbs, err := filepath.Abs(snapDir)
	if err != nil {
		return previewDepCacheKey{}, err
	}
	snapEval, err := filepath.EvalSymlinks(snapAbs)
	if err != nil {
		return previewDepCacheKey{}, fmt.Errorf("解析快照目录失败: %w", err)
	}

	pkgBytes, exists, err := readSnapshotRegularFile(snapEval, snapAbs, "package.json", maxPreviewManifestBytes)
	if err != nil {
		return previewDepCacheKey{}, err
	}
	if !exists {
		return previewDepCacheKey{}, errors.New("冻结快照缺少 package.json")
	}
	pkgSHA := sha256HexBytes(pkgBytes)

	// Reject a symlinked node_modules inside the snapshot (never trust workspace/snapshot node_modules).
	if nmInfo, nmErr := os.Lstat(filepath.Join(snapAbs, "node_modules")); nmErr == nil {
		if nmInfo.Mode()&os.ModeSymlink != 0 {
			return previewDepCacheKey{}, errors.New("冻结快照内禁止包含 node_modules 符号链接")
		}
	}

	lockFiles := make([]previewDepLockFileDigest, 0, 2)
	for _, lf := range previewTrackedLockfileNames {
		raw, found, lErr := readSnapshotRegularFile(snapEval, snapAbs, lf, maxPreviewResolutionBytes)
		if lErr != nil {
			return previewDepCacheKey{}, lErr
		}
		if !found {
			continue
		}
		lockFiles = append(lockFiles, previewDepLockFileDigest{
			Name:   lf,
			SHA256: sha256HexBytes(raw),
		})
	}

	lockMode := previewDepLockModeManifest
	modeShort := "nolock"
	if len(lockFiles) > 0 {
		lockMode = previewDepLockModeLocked
		modeShort = "locked"
	}

	var preimage strings.Builder
	preimage.WriteString("webuddy-preview-dep-cache-v1\n")
	preimage.WriteString("platform=")
	preimage.WriteString(target.OS)
	preimage.WriteByte('/')
	preimage.WriteString(target.Arch)
	preimage.WriteByte('\n')
	preimage.WriteString("node_major=")
	preimage.WriteString(strconv.Itoa(target.NodeMajor))
	preimage.WriteByte('\n')
	preimage.WriteString("lock_mode=")
	preimage.WriteString(lockMode)
	preimage.WriteByte('\n')
	preimage.WriteString("package.json=")
	preimage.WriteString(pkgSHA)
	preimage.WriteByte('\n')
	for _, lf := range lockFiles {
		preimage.WriteString("lock:")
		preimage.WriteString(lf.Name)
		preimage.WriteByte('=')
		preimage.WriteString(lf.SHA256)
		preimage.WriteByte('\n')
	}

	keyDigest := sha256HexBytes([]byte(preimage.String()))
	cacheKey := fmt.Sprintf("v1-%s-%s-node%d-%s-%s", target.OS, target.Arch, target.NodeMajor, modeShort, keyDigest[:32])
	return previewDepCacheKey{
		SchemaVersion:     previewDepCacheSchemaVersion,
		CacheKey:          cacheKey,
		KeyDigest:         keyDigest,
		Platform:          target,
		PackageJSONSHA256: pkgSHA,
		LockMode:          lockMode,
		LockFiles:         lockFiles,
	}, nil
}

func validateAdminBaseDir(rawPath, envName, snapEval string) (string, error) {
	trimmed := strings.TrimSpace(rawPath)
	if trimmed == "" {
		return "", fmt.Errorf("%s 为空", envName)
	}
	if hasUnsafePathChars(trimmed) || hasRawParentTraversal(trimmed) {
		return "", fmt.Errorf("不安全的管理员缓存路径 %s=%q（禁止相对跳转、冒号或控制字符）", envName, trimmed)
	}
	if !filepath.IsAbs(trimmed) {
		return "", fmt.Errorf("不安全的管理员缓存路径 %s=%q（必须为绝对路径）", envName, trimmed)
	}
	cleaned := filepath.Clean(trimmed)
	if cleaned == "/" || cleaned == "." {
		return "", fmt.Errorf("不安全的管理员缓存路径 %s=%q（禁止根目录）", envName, trimmed)
	}
	info, err := os.Lstat(cleaned)
	if err != nil {
		return "", fmt.Errorf("管理员缓存目录不可访问（%s=%q）: %w", envName, cleaned, err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return "", fmt.Errorf("不安全的管理员缓存路径 %s=%q（禁止目录本身为符号链接）", envName, cleaned)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("管理员缓存路径不是目录（%s=%q）", envName, cleaned)
	}
	evalDir, err := filepath.EvalSymlinks(cleaned)
	if err != nil {
		return "", fmt.Errorf("解析管理员缓存目录失败（%s=%q）: %w", envName, cleaned, err)
	}
	if hasUnsafePathChars(evalDir) {
		return "", fmt.Errorf("解析后的管理员缓存路径包含不安全字符（%s）", envName)
	}
	if snapEval != "" {
		if evalDir == snapEval || isPathWithinRoot(evalDir, snapEval) || isPathWithinRoot(snapEval, evalDir) {
			return "", fmt.Errorf("不安全的管理员缓存路径 %s（不得指向或包含冻结快照目录）", envName)
		}
	}
	return evalDir, nil
}

func verifyReadOnlyFileNoSymlink(path, rootEval, label string, maxBytes int64) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, fmt.Errorf("管理员缓存缺少 %s: %w", label, err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return nil, fmt.Errorf("不安全的管理员缓存 %s（必须为普通文件且禁止符号链接）", label)
	}
	if info.Mode().Perm()&0o222 != 0 {
		return nil, fmt.Errorf("管理员缓存 %s 未设置为只读权限（mode=%04o，需先执行 chmod a-w）", label, info.Mode().Perm())
	}
	if maxBytes > 0 && info.Size() > maxBytes {
		return nil, fmt.Errorf("管理员缓存 %s 体积超限（%d 字节）", label, info.Size())
	}
	evalPath, err := filepath.EvalSymlinks(path)
	if err != nil || !isPathWithinRoot(evalPath, rootEval) {
		return nil, fmt.Errorf("不安全的管理员缓存 %s（路径逃逸出允许的缓存目录）", label)
	}
	return os.ReadFile(evalPath)
}

func verifyReadOnlyNodeModulesDir(nmPath, allowedParentEval, snapEval string) (string, error) {
	info, err := os.Lstat(nmPath)
	if err != nil {
		return "", fmt.Errorf("管理员缓存缺少 node_modules 目录: %w", err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return "", errors.New("不安全的管理员缓存 node_modules（必须为真实目录且禁止符号链接）")
	}
	if info.Mode().Perm()&0o222 != 0 {
		return "", fmt.Errorf("管理员缓存 node_modules 未设置为只读权限（mode=%04o，需先执行 chmod -R a-w）", info.Mode().Perm())
	}
	nmEval, err := filepath.EvalSymlinks(nmPath)
	if err != nil {
		return "", fmt.Errorf("解析管理员缓存 node_modules 目录失败: %w", err)
	}
	if hasUnsafePathChars(nmEval) {
		return "", errors.New("管理员缓存 node_modules 路径包含不安全字符")
	}
	if !isPathWithinRoot(nmEval, allowedParentEval) {
		return "", errors.New("不安全的管理员缓存 node_modules（路径逃逸出管理员缓存根目录）")
	}
	if snapEval != "" && (nmEval == snapEval || isPathWithinRoot(nmEval, snapEval)) {
		return "", errors.New("禁止将冻结快照/工作区内的 node_modules 当作管理员预置缓存")
	}

	entries, err := os.ReadDir(nmEval)
	if err != nil {
		return "", fmt.Errorf("读取管理员缓存 node_modules 目录失败: %w", err)
	}
	if len(entries) == 0 {
		return "", errors.New("管理员缓存 node_modules 目录为空")
	}

	err = filepath.WalkDir(nmEval, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if p == nmEval {
			return nil
		}
		if d.Type()&os.ModeSymlink != 0 {
			targetEval, sErr := filepath.EvalSymlinks(p)
			if sErr != nil {
				return fmt.Errorf("管理员缓存 node_modules 内存在损坏的符号链接 %s: %w", filepath.Base(p), sErr)
			}
			if !isPathWithinRoot(targetEval, nmEval) {
				return fmt.Errorf("不安全的管理员缓存：node_modules 内符号链接 %s 指向缓存目录外部", filepath.Base(p))
			}
			return nil
		}
		st, sErr := d.Info()
		if sErr != nil {
			return sErr
		}
		if st.Mode().Perm()&0o222 != 0 {
			return fmt.Errorf("管理员缓存 node_modules 内存在可写条目（%s，mode=%04o，需先执行 chmod -R a-w）", filepath.Base(p), st.Mode().Perm())
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	return nmEval, nil
}

func validateAdminCacheSlot(slotDir, nmDir, boundaryEval, snapEval string, expected previewDepCacheKey) (string, error) {
	slotInfo, err := os.Lstat(slotDir)
	if err != nil {
		return "", fmt.Errorf("未找到匹配的管理员预置依赖缓存槽位（cacheKey=%s）: %w", expected.CacheKey, err)
	}
	if slotInfo.Mode()&os.ModeSymlink != 0 || !slotInfo.IsDir() {
		return "", fmt.Errorf("不安全的管理员缓存槽位（禁止符号链接，cacheKey=%s）", expected.CacheKey)
	}
	if slotInfo.Mode().Perm()&0o222 != 0 {
		return "", fmt.Errorf("管理员缓存槽位目录未设置为只读权限（mode=%04o，需先执行 chmod -R a-w，cacheKey=%s）", slotInfo.Mode().Perm(), expected.CacheKey)
	}
	slotEval, err := filepath.EvalSymlinks(slotDir)
	if err != nil {
		return "", fmt.Errorf("解析管理员缓存槽位失败: %w", err)
	}
	if slotEval != boundaryEval && !isPathWithinRoot(slotEval, boundaryEval) {
		return "", errors.New("不安全的管理员缓存槽位（路径逃逸出配置的缓存根目录）")
	}

	manifestPath := filepath.Join(slotEval, previewDepCacheManifestName)
	rawManifest, err := verifyReadOnlyFileNoSymlink(manifestPath, slotEval, previewDepCacheManifestName, maxPreviewManifestBytes)
	if err != nil {
		return "", fmt.Errorf("管理员缓存校验失败（期望 cacheKey=%s）: %w", expected.CacheKey, err)
	}

	var manifest previewDepCacheManifest
	if err := json.Unmarshal(rawManifest, &manifest); err != nil {
		return "", fmt.Errorf("解析管理员缓存 %s 失败: %w", previewDepCacheManifestName, err)
	}
	if manifest.SchemaVersion != previewDepCacheSchemaVersion {
		return "", fmt.Errorf("管理员缓存 schemaVersion=%d 不受支持（期望 %d）", manifest.SchemaVersion, previewDepCacheSchemaVersion)
	}
	if manifest.CacheKey != expected.CacheKey {
		return "", fmt.Errorf("管理员缓存键不匹配：槽位清单 cacheKey=%q，当前冻结快照期望 %q（拒绝静默复用错误缓存）", manifest.CacheKey, expected.CacheKey)
	}
	if !hexSHA256Re.MatchString(manifest.KeyDigest) || !strings.EqualFold(manifest.KeyDigest, expected.KeyDigest) {
		return "", fmt.Errorf("管理员缓存 keyDigest 不匹配：期望 %s，实际 %q（拒绝静默复用错误缓存）", expected.KeyDigest, manifest.KeyDigest)
	}
	if strings.ToLower(strings.TrimSpace(manifest.Platform.OS)) != expected.Platform.OS ||
		strings.ToLower(strings.TrimSpace(manifest.Platform.Arch)) != expected.Platform.Arch {
		return "", fmt.Errorf("管理员缓存平台不匹配：清单为 %s/%s，当前预览容器为 %s", manifest.Platform.OS, manifest.Platform.Arch, expected.Platform.platformString())
	}
	if manifest.NodeMajor != expected.Platform.NodeMajor {
		return "", fmt.Errorf("管理员缓存 Node 主版本不匹配：清单为 Node %d，当前预览容器为 Node %d", manifest.NodeMajor, expected.Platform.NodeMajor)
	}
	if strings.TrimSpace(manifest.NodeVersion) != "" && parseNodeMajorVersion(manifest.NodeVersion) != expected.Platform.NodeMajor {
		return "", fmt.Errorf("管理员缓存 nodeVersion=%q 与 nodeMajor=%d 不一致", manifest.NodeVersion, expected.Platform.NodeMajor)
	}
	if !hexSHA256Re.MatchString(manifest.PackageJSONSHA256) || !strings.EqualFold(manifest.PackageJSONSHA256, expected.PackageJSONSHA256) {
		return "", fmt.Errorf("管理员缓存 package.json 哈希不匹配：期望 %s，清单为 %q", expected.PackageJSONSHA256, manifest.PackageJSONSHA256)
	}
	if manifest.LockMode != expected.LockMode {
		return "", fmt.Errorf("管理员缓存锁模式不匹配：期望 %q，清单为 %q", expected.LockMode, manifest.LockMode)
	}
	if len(manifest.LockFiles) != len(expected.LockFiles) {
		return "", fmt.Errorf("管理员缓存锁文件列表数量不匹配：期望 %d 项，清单为 %d 项", len(expected.LockFiles), len(manifest.LockFiles))
	}
	for i, wantLF := range expected.LockFiles {
		gotLF := manifest.LockFiles[i]
		if gotLF.Name != wantLF.Name || !hexSHA256Re.MatchString(gotLF.SHA256) || !strings.EqualFold(gotLF.SHA256, wantLF.SHA256) {
			return "", fmt.Errorf("管理员缓存锁文件 %s 哈希不匹配：期望 %s，清单为 %s=%q", wantLF.Name, wantLF.SHA256, gotLF.Name, gotLF.SHA256)
		}
	}

	if expected.LockMode == previewDepLockModeManifest {
		if manifest.GeneratedResolution == nil {
			return "", fmt.Errorf("无锁冻结快照的管理员缓存缺少 generatedResolution 解析记录（cacheKey=%s）；禁止把工作区 node_modules 当锁文件", expected.CacheKey)
		}
		resName := strings.TrimSpace(manifest.GeneratedResolution.Path)
		if !isSafeSingleFilename(resName) || resName == previewDepCacheManifestName || resName == "node_modules" {
			return "", fmt.Errorf("不安全的管理员缓存解析记录路径 %q（必须为槽位目录内的单个普通文件名）", manifest.GeneratedResolution.Path)
		}
		if !hexSHA256Re.MatchString(manifest.GeneratedResolution.SHA256) {
			return "", fmt.Errorf("管理员缓存 generatedResolution.sha256 格式无效: %q", manifest.GeneratedResolution.SHA256)
		}
		resRaw, err := verifyReadOnlyFileNoSymlink(filepath.Join(slotEval, resName), slotEval, "解析记录 "+resName, maxPreviewResolutionBytes)
		if err != nil {
			return "", err
		}
		if len(resRaw) == 0 {
			return "", fmt.Errorf("管理员缓存解析记录 %s 为空", resName)
		}
		actualSHA := sha256HexBytes(resRaw)
		if !strings.EqualFold(actualSHA, manifest.GeneratedResolution.SHA256) {
			return "", fmt.Errorf("管理员缓存解析记录 %s SHA-256 校验失败：期望 %s，实际 %s", resName, manifest.GeneratedResolution.SHA256, actualSHA)
		}
		var parsedObj map[string]any
		if err := json.Unmarshal(resRaw, &parsedObj); err != nil || len(parsedObj) == 0 {
			return "", fmt.Errorf("管理员缓存解析记录 %s 不是有效的非空 JSON 解析记录", resName)
		}
	}

	return verifyReadOnlyNodeModulesDir(nmDir, slotEval, snapEval)
}

func resolveConfiguredAdminDepCache(snapDir string, expected previewDepCacheKey, dockerMode bool) (string, error) {
	snapAbs, err := filepath.Abs(snapDir)
	if err != nil {
		return "", err
	}
	snapEval, err := filepath.EvalSymlinks(snapAbs)
	if err != nil {
		return "", fmt.Errorf("解析快照目录失败: %w", err)
	}

	type cacheEnvCandidate struct {
		envName         string
		allowSingleSlot bool
	}
	var envOrder []cacheEnvCandidate
	if dockerMode {
		envOrder = []cacheEnvCandidate{
			{envName: "WEBUDDY_PREVIEW_DOCKER_CACHE_ROOT", allowSingleSlot: false},
			{envName: "WEBUDDY_PREVIEW_CACHE_ROOT", allowSingleSlot: false},
			{envName: "WEBUDDY_PREVIEW_DOCKER_NODE_MODULES_DIR", allowSingleSlot: true},
			{envName: "WEBUDDY_PREVIEW_NODE_MODULES_DIR", allowSingleSlot: true},
		}
	} else {
		envOrder = []cacheEnvCandidate{
			{envName: "WEBUDDY_PREVIEW_CACHE_ROOT", allowSingleSlot: false},
		}
	}

	var chosen cacheEnvCandidate
	var rawVal string
	for _, c := range envOrder {
		if v := strings.TrimSpace(os.Getenv(c.envName)); v != "" {
			chosen = c
			rawVal = v
			break
		}
	}
	if rawVal == "" {
		return "", fmt.Errorf("离线 Docker 隔离预览缺少预构建的隔离依赖缓存 node_modules（期望 cacheKey=%s，平台=%s，Node=%d，锁模式=%s；请先准备只读缓存目录并配置 WEBUDDY_PREVIEW_DOCKER_CACHE_ROOT 或 WEBUDDY_PREVIEW_DOCKER_NODE_MODULES_DIR）；预览容器禁用外网且禁止使用工作区自带 node_modules",
			expected.CacheKey, expected.Platform.platformString(), expected.Platform.NodeMajor, expected.LockMode)
	}

	baseEval, err := validateAdminBaseDir(rawVal, chosen.envName, snapEval)
	if err != nil {
		return "", err
	}

	// 1. Multi-slot keyed lookup: <base>/<cacheKey>/cache-manifest.json + node_modules
	keyedSlot := filepath.Join(baseEval, expected.CacheKey)
	if _, statErr := os.Lstat(keyedSlot); statErr == nil {
		return validateAdminCacheSlot(keyedSlot, filepath.Join(keyedSlot, "node_modules"), baseEval, snapEval, expected)
	}
	if !chosen.allowSingleSlot {
		return "", fmt.Errorf("管理员预置依赖缓存根目录（%s）未找到匹配的只读缓存槽位 %s（平台=%s，Node=%d，锁模式=%s，package.json=%s）；禁止静默使用其他缓存或联网安装",
			chosen.envName, expected.CacheKey, expected.Platform.platformString(), expected.Platform.NodeMajor, expected.LockMode, expected.PackageJSONSHA256[:12])
	}

	// 2. Single-slot compatibility layout on WEBUDDY_PREVIEW_DOCKER_NODE_MODULES_DIR / WEBUDDY_PREVIEW_NODE_MODULES_DIR:
	//    either <base>/cache-manifest.json + <base>/node_modules,
	//    or <base> is .../node_modules with sibling <parent>/cache-manifest.json.
	if _, mErr := os.Lstat(filepath.Join(baseEval, previewDepCacheManifestName)); mErr == nil {
		return validateAdminCacheSlot(baseEval, filepath.Join(baseEval, "node_modules"), baseEval, snapEval, expected)
	}
	if filepath.Base(baseEval) == "node_modules" {
		rawParentDir := filepath.Dir(filepath.Clean(strings.TrimSpace(rawVal)))
		parentEval, pErr := validateAdminBaseDir(rawParentDir, chosen.envName+"(parent)", snapEval)
		if pErr != nil {
			return "", pErr
		}
		if _, mErr := os.Lstat(filepath.Join(parentEval, previewDepCacheManifestName)); mErr == nil {
			return validateAdminCacheSlot(parentEval, baseEval, parentEval, snapEval, expected)
		}
	}

	return "", fmt.Errorf("管理员缓存目录（%s）缺少 %s 且不含匹配槽位 %s（平台=%s，Node=%d，锁模式=%s）；拒绝静默挂载未校验的 node_modules",
		chosen.envName, previewDepCacheManifestName, expected.CacheKey, expected.Platform.platformString(), expected.Platform.NodeMajor, expected.LockMode)
}

func hasAnyDockerAdminCacheEnv() bool {
	for _, k := range []string{
		"WEBUDDY_PREVIEW_DOCKER_CACHE_ROOT",
		"WEBUDDY_PREVIEW_CACHE_ROOT",
		"WEBUDDY_PREVIEW_DOCKER_NODE_MODULES_DIR",
		"WEBUDDY_PREVIEW_NODE_MODULES_DIR",
	} {
		if strings.TrimSpace(os.Getenv(k)) != "" {
			return true
		}
	}
	return false
}
