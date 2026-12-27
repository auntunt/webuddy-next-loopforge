package webuddykb

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"agentflow/internal/apperr"
	webuddycore "agentflow/webuddy_core"
)

const DefaultTimeout = 60 * time.Second

type kbWorkerProcess struct {
	cmd     *exec.Cmd
	stdin   io.WriteCloser
	scanner *bufio.Scanner
}

func (w *kbWorkerProcess) close() {
	if w == nil {
		return
	}
	if w.stdin != nil {
		_ = w.stdin.Close()
	}
	if w.cmd != nil && w.cmd.Process != nil {
		_ = w.cmd.Process.Kill()
		_ = w.cmd.Wait()
	}
}

// Service bridges LoopForge to the embedded Webuddy Python KB & Code Graph engine
// (webuddy_core/bridge.py).
type Service struct {
	PythonBin    string
	BridgePath   string
	BridgeSource string
	Timeout      time.Duration

	workerMu sync.Mutex
	worker   *kbWorkerProcess
}

func resolveDefaultPython() string {
	for _, name := range []string{"python3.12", "python3.11", "python3.10", "python3.9", "python3.8"} {
		if p, err := exec.LookPath(name); err == nil && p != "" {
			return p
		}
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		for _, rel := range []string{".local/bin/python3.12", ".local/bin/python3.11", ".local/bin/python3.10"} {
			candidate := filepath.Join(home, rel)
			if fi, err := os.Stat(candidate); err == nil && !fi.IsDir() {
				return candidate
			}
		}
	}
	for _, abs := range []string{"/opt/homebrew/bin/python3", "/usr/local/bin/python3"} {
		if fi, err := os.Stat(abs); err == nil && !fi.IsDir() {
			return abs
		}
	}
	return "python3"
}

func NewService() *Service {
	py := strings.TrimSpace(os.Getenv("WEBUDDY_PYTHON"))
	if py == "" {
		py = resolveDefaultPython()
	}
	bridgePath, bridgeSource := resolveBridgePath()
	return &Service{
		PythonBin:    py,
		BridgePath:   bridgePath,
		BridgeSource: bridgeSource,
		Timeout:      DefaultTimeout,
	}
}

var (
	embeddedBridgeOnce sync.Once
	embeddedBridgePath string
	embeddedBridgeErr  error
)

func extractEmbeddedBridge() (string, error) {
	embeddedBridgeOnce.Do(func() {
		h := sha256.New()
		type embeddedFile struct {
			rel  string
			data []byte
		}
		var files []embeddedFile
		err := fs.WalkDir(webuddycore.FS, ".", func(p string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if d.IsDir() {
				return nil
			}
			raw, readErr := fs.ReadFile(webuddycore.FS, p)
			if readErr != nil {
				return readErr
			}
			h.Write([]byte(p))
			h.Write([]byte{0})
			h.Write(raw)
			h.Write([]byte{0})
			files = append(files, embeddedFile{rel: p, data: raw})
			return nil
		})
		if err != nil {
			embeddedBridgeErr = err
			return
		}
		digest := hex.EncodeToString(h.Sum(nil))
		targetDir := filepath.Join(os.TempDir(), "webuddy-core-"+digest[:12])
		bridgeFile := filepath.Join(targetDir, "bridge.py")
		sentinel := filepath.Join(targetDir, ".ready")
		if st, err := os.Stat(sentinel); err == nil && !st.IsDir() {
			if bst, bErr := os.Stat(bridgeFile); bErr == nil && !bst.IsDir() {
				embeddedBridgePath = bridgeFile
				return
			}
		}

		stageDir, err := os.MkdirTemp(os.TempDir(), "webuddy-core-stage-*")
		if err != nil {
			embeddedBridgeErr = err
			return
		}
		defer os.RemoveAll(stageDir)

		for _, f := range files {
			dest := filepath.Join(stageDir, filepath.FromSlash(f.rel))
			if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
				embeddedBridgeErr = err
				return
			}
			if err := os.WriteFile(dest, f.data, 0o644); err != nil {
				embeddedBridgeErr = err
				return
			}
		}
		if err := os.WriteFile(filepath.Join(stageDir, ".ready"), []byte(digest+"\n"), 0o644); err != nil {
			embeddedBridgeErr = err
			return
		}

		if err := os.Rename(stageDir, targetDir); err != nil {
			// Another process/goroutine may have initialized targetDir concurrently; reuse if ready, otherwise overwrite files cleanly.
			if st, sErr := os.Stat(sentinel); sErr != nil || st.IsDir() {
				for _, f := range files {
					dest := filepath.Join(targetDir, filepath.FromSlash(f.rel))
					if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
						embeddedBridgeErr = err
						return
					}
					if err := os.WriteFile(dest, f.data, 0o644); err != nil {
						embeddedBridgeErr = err
						return
					}
				}
				_ = os.WriteFile(sentinel, []byte(digest+"\n"), 0o644)
			}
		}
		if bst, bErr := os.Stat(bridgeFile); bErr != nil || bst.IsDir() {
			embeddedBridgeErr = fmt.Errorf("embedded bridge.py missing after extract: %v", bErr)
			return
		}
		embeddedBridgePath = bridgeFile
	})
	return embeddedBridgePath, embeddedBridgeErr
}

func resolveBridgePath() (string, string) {
	if custom := strings.TrimSpace(os.Getenv("WEBUDDY_CORE_DIR")); custom != "" {
		return filepath.Join(custom, "bridge.py"), "env"
	}
	cwdCandidates := []string{
		"webuddy_core/bridge.py",
		"../webuddy_core/bridge.py",
		"../../webuddy_core/bridge.py",
	}
	for _, c := range cwdCandidates {
		if abs, err := filepath.Abs(c); err == nil {
			if st, err := os.Stat(abs); err == nil && !st.IsDir() {
				return abs, "cwd"
			}
		}
	}
	if exe, err := os.Executable(); err == nil {
		dir := filepath.Dir(exe)
		exeCandidates := []string{
			filepath.Join(dir, "webuddy_core", "bridge.py"),
			filepath.Join(dir, "..", "webuddy_core", "bridge.py"),
			filepath.Join(dir, "..", "..", "webuddy_core", "bridge.py"),
		}
		for _, c := range exeCandidates {
			if abs, err := filepath.Abs(c); err == nil {
				if st, err := os.Stat(abs); err == nil && !st.IsDir() {
					return abs, "exe"
				}
			}
		}
	}
	if extracted, err := extractEmbeddedBridge(); err == nil && extracted != "" {
		return extracted, "embedded"
	}
	return "webuddy_core/bridge.py", "missing"
}

// HealthStatus reports whether the embedded Python KB bridge script is reachable
// along with its resolution source (env | cwd | exe | embedded | missing).
func (s *Service) HealthStatus() (bool, string, string) {
	p := strings.TrimSpace(s.BridgePath)
	src := strings.TrimSpace(s.BridgeSource)
	if src == "" {
		src = "custom"
	}
	if p == "" {
		return false, "bridge path is empty", src
	}
	st, err := os.Stat(p)
	if err != nil {
		return false, fmt.Sprintf("webuddy_core bridge missing at %s: %v", p, err), src
	}
	if st.IsDir() {
		return false, fmt.Sprintf("webuddy_core bridge path is a directory: %s", p), src
	}
	return true, "", src
}

// HealthCheck reports whether the embedded Python KB bridge script is reachable.
func (s *Service) HealthCheck() (bool, string) {
	ok, reason, _ := s.HealthStatus()
	return ok, reason
}

func (s *Service) runJSON(ctx context.Context, args ...string) (json.RawMessage, error) {
	return s.runJSONWithStdin(ctx, "", args...)
}

func (s *Service) startWorkerLocked() (*kbWorkerProcess, error) {
	if s.worker != nil {
		return s.worker, nil
	}
	cmd := exec.Command(s.PythonBin, s.BridgePath, "worker")
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		return nil, err
	}
	sc := bufio.NewScanner(stdout)
	sc.Buffer(make([]byte, 64*1024), 32*1024*1024)
	w := &kbWorkerProcess{cmd: cmd, stdin: stdin, scanner: sc}
	s.worker = w
	return w, nil
}

func (s *Service) runViaWorker(ctx context.Context, stdinText string, args ...string) (json.RawMessage, error) {
	if os.Getenv("WEBUDDY_KB_NO_WORKER") == "1" {
		return nil, fmt.Errorf("worker disabled")
	}
	payload, err := json.Marshal(map[string]any{
		"args":  args,
		"stdin": stdinText,
	})
	if err != nil {
		return nil, err
	}
	payload = append(payload, '\n')

	s.workerMu.Lock()
	defer s.workerMu.Unlock()

	w, err := s.startWorkerLocked()
	if err != nil {
		return nil, err
	}
	type workerResult struct {
		line []byte
		ok   bool
		err  error
	}
	resCh := make(chan workerResult, 1)
	go func() {
		if _, werr := w.stdin.Write(payload); werr != nil {
			resCh <- workerResult{err: werr}
			return
		}
		if !w.scanner.Scan() {
			serr := w.scanner.Err()
			if serr == nil {
				serr = io.EOF
			}
			resCh <- workerResult{err: serr}
			return
		}
		lineCopy := append([]byte(nil), w.scanner.Bytes()...)
		resCh <- workerResult{line: lineCopy, ok: true}
	}()

	select {
	case <-ctx.Done():
		// Kill the child first so the blocked reader goroutine unblocks cleanly,
		// then wait for it before closing/reaping to avoid os/exec pipe data races.
		if w.cmd != nil && w.cmd.Process != nil {
			_ = w.cmd.Process.Kill()
		}
		<-resCh
		w.close()
		s.worker = nil
		return nil, ctx.Err()
	case res := <-resCh:
		if res.err != nil {
			w.close()
			s.worker = nil
			return nil, res.err
		}
		var env struct {
			OK    bool            `json:"ok"`
			Data  json.RawMessage `json:"data"`
			Error string          `json:"error"`
		}
		if uerr := json.Unmarshal(res.line, &env); uerr != nil {
			w.close()
			s.worker = nil
			return nil, uerr
		}
		if !env.OK {
			if env.Error != "" {
				return nil, apperr.New(apperr.Invalid, env.Error)
			}
			return nil, apperr.New(apperr.Invalid, "webuddy kb worker error")
		}
		if len(bytes.TrimSpace(env.Data)) == 0 {
			return json.RawMessage(`{}`), nil
		}
		return env.Data, nil
	}
}

func (s *Service) runJSONWithStdin(ctx context.Context, stdinText string, args ...string) (json.RawMessage, error) {
	timeout := s.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	// Heavy long-running scan operations bypass the shared interactive worker
	// so a 30-60s scan never head-of-line blocks concurrent Overview/Search calls.
	useWorker := len(args) > 0 && args[0] != "scan"
	if useWorker {
		if raw, err := s.runViaWorker(cctx, stdinText, args...); err == nil {
			return raw, nil
		} else if _, isAppErr := err.(*apperr.Error); isAppErr {
			return nil, err
		} else if cctx.Err() != nil {
			return nil, cctx.Err()
		}
	}

	cmdArgs := append([]string{s.BridgePath}, args...)
	cmd := exec.CommandContext(cctx, s.PythonBin, cmdArgs...)
	if stdinText != "" {
		cmd.Stdin = strings.NewReader(stdinText)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	if err := cmd.Run(); err != nil {
		var errBody struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(stderr.Bytes(), &errBody) == nil && errBody.Error != "" {
			return nil, apperr.New(apperr.Invalid, errBody.Error)
		}
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return nil, fmt.Errorf("webuddy kb bridge: %s", msg)
	}
	raw := bytes.TrimSpace(stdout.Bytes())
	if len(raw) == 0 {
		return json.RawMessage(`{}`), nil
	}
	return json.RawMessage(raw), nil
}

type kbMtimeCacheEntry struct {
	fingerprint string
	data        json.RawMessage
}

var kbOverviewCache = struct {
	mu      sync.RWMutex
	entries map[string]kbMtimeCacheEntry
}{entries: make(map[string]kbMtimeCacheEntry)}

var repoGen sync.Map // cleaned repository path -> *atomic.Uint64

func bumpRepoGeneration(p string) {
	gen, _ := repoGen.LoadOrStore(filepath.Clean(p), new(atomic.Uint64))
	gen.(*atomic.Uint64).Add(1)
}

func (s *Service) runMutation(ctx context.Context, p, body string, args ...string) (json.RawMessage, error) {
	raw, err := s.runJSONWithStdin(ctx, body, args...)
	if err == nil {
		bumpRepoGeneration(p)
	}
	return raw, err
}

// RepoFingerprint returns a cheap filesystem fingerprint covering graph.db and
// .tmh/knowledge metadata so Overview/QA caches invalidate whenever graph or KB docs change.
func RepoFingerprint(repoPath string) string {
	p := strings.TrimSpace(repoPath)
	if p == "" {
		return "builtin-only"
	}
	var b strings.Builder
	for _, rel := range []string{".tmh/cache/graph.db", ".tmh/knowledge", ".tmh/knowledge/registry.json", ".tmh/knowledge/open-questions.md"} {
		if st, err := os.Stat(filepath.Join(p, filepath.FromSlash(rel))); err == nil {
			fmt.Fprintf(&b, "%s:%d:%d|", rel, st.ModTime().UnixNano(), st.Size())
		} else {
			fmt.Fprintf(&b, "%s:missing|", rel)
		}
	}
	var generation uint64
	if gen, ok := repoGen.Load(filepath.Clean(p)); ok {
		generation = gen.(*atomic.Uint64).Load()
	}
	fmt.Fprintf(&b, "gen:%d|", generation)
	return b.String()
}

func (s *Service) Overview(ctx context.Context, repoPath string) (json.RawMessage, error) {
	p := strings.TrimSpace(repoPath)
	key := "overview|" + p
	fp := RepoFingerprint(p)
	kbOverviewCache.mu.RLock()
	if hit, ok := kbOverviewCache.entries[key]; ok && hit.fingerprint == fp {
		kbOverviewCache.mu.RUnlock()
		return hit.data, nil
	}
	kbOverviewCache.mu.RUnlock()

	args := []string{"overview"}
	if p != "" {
		args = append(args, "--repo", p)
	}
	raw, err := s.runJSON(ctx, args...)
	if err == nil {
		kbOverviewCache.mu.Lock()
		if len(kbOverviewCache.entries) > 64 {
			kbOverviewCache.entries = make(map[string]kbMtimeCacheEntry)
		}
		kbOverviewCache.entries[key] = kbMtimeCacheEntry{fingerprint: fp, data: raw}
		kbOverviewCache.mu.Unlock()
	}
	return raw, err
}

func (s *Service) Scan(ctx context.Context, repoPath string) (json.RawMessage, error) {
	p := strings.TrimSpace(repoPath)
	if p == "" {
		return nil, apperr.New(apperr.Invalid, "请提供要扫描的本地代码仓库路径")
	}
	return s.runMutation(ctx, p, "", "scan", "--repo", p)
}

func (s *Service) Search(ctx context.Context, repoPath, query string, limit int) (json.RawMessage, error) {
	q := strings.TrimSpace(query)
	if q == "" {
		return nil, apperr.New(apperr.Invalid, "搜索关键词不能为空")
	}
	if limit <= 0 {
		limit = 30
	}
	args := []string{"search", "--query", q, "--limit", strconv.Itoa(limit)}
	if p := strings.TrimSpace(repoPath); p != "" {
		args = append(args, "--repo", p)
	}
	return s.runJSON(ctx, args...)
}

var sensitiveExactNames = map[string]bool{
	".env": true, "id_rsa": true, "id_ed25519": true, "id_ecdsa": true, "id_dsa": true,
	"credentials.json": true, ".credentials.json": true, "auth.json": true,
	"secrets.yaml": true, "secrets.yml": true, "secrets.json": true, ".npmrc": true, ".pypirc": true,
}

var sensitiveAllowedExamples = map[string]bool{
	".env.example": true, ".env.sample": true, ".env.template": true, ".env.dist": true,
}

var sensitiveSuffixes = []string{".pem", ".key", ".p12", ".pfx", ".jks", ".keystore"}

func isSensitiveRelPath(relPath string) bool {
	norm := strings.TrimSpace(strings.ReplaceAll(relPath, "\\", "/"))
	parts := strings.Split(norm, "/")
	base := ""
	for i := len(parts) - 1; i >= 0; i-- {
		if parts[i] != "" {
			base = strings.ToLower(parts[i])
			break
		}
	}
	if base == "" {
		return false
	}
	if sensitiveAllowedExamples[base] {
		return false
	}
	if sensitiveExactNames[base] || strings.HasPrefix(base, ".env.") {
		return true
	}
	for _, ext := range sensitiveSuffixes {
		if strings.HasSuffix(base, ext) {
			return true
		}
	}
	return false
}

func isWithinRoot(root, target string) bool {
	rel, err := filepath.Rel(root, target)
	if err != nil {
		return false
	}
	return rel == "." || (!strings.HasPrefix(rel, ".."+string(filepath.Separator)) && rel != "..")
}

func splitLinesPreserve(raw []byte) []string {
	text := strings.ReplaceAll(string(raw), "\r\n", "\n")
	text = strings.ReplaceAll(text, "\r", "\n")
	if text == "" {
		return nil
	}
	lines := strings.Split(text, "\n")
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	return lines
}

func (s *Service) ReadFile(ctx context.Context, repoPath, relPath string, start, end int) (json.RawMessage, error) {
	rp := strings.TrimSpace(relPath)
	if rp == "" {
		return nil, apperr.New(apperr.Invalid, "文档路径不能为空")
	}
	var targetPath, source string
	if strings.HasPrefix(rp, "builtin:") {
		name := filepath.Base(strings.TrimPrefix(rp, "builtin:"))
		builtinDir := filepath.Join(filepath.Dir(s.BridgePath), "kb")
		absDir, err := filepath.EvalSymlinks(builtinDir)
		if err != nil {
			absDir, _ = filepath.Abs(builtinDir)
		}
		candidate := filepath.Join(absDir, name)
		resolved, err := filepath.EvalSymlinks(candidate)
		if err != nil || !isWithinRoot(absDir, resolved) {
			return nil, apperr.New(apperr.Invalid, fmt.Sprintf("内置知识文档不存在: %s", name))
		}
		st, err := os.Stat(resolved)
		if err != nil || st.IsDir() {
			return nil, apperr.New(apperr.Invalid, fmt.Sprintf("内置知识文档不存在: %s", name))
		}
		targetPath = resolved
		source = "builtin"
	} else {
		p := strings.TrimSpace(repoPath)
		if p == "" {
			return nil, apperr.New(apperr.Invalid, "读取项目文件需要提供 repoPath")
		}
		if isSensitiveRelPath(rp) {
			return nil, apperr.New(apperr.Invalid, fmt.Sprintf("安全策略禁止读取敏感凭据或密钥文件: %s", rp))
		}
		if filepath.IsAbs(rp) {
			return nil, apperr.New(apperr.Invalid, "路径必须是仓库内相对路径")
		}
		for _, part := range strings.Split(strings.ReplaceAll(rp, "\\", "/"), "/") {
			if part == ".." {
				return nil, apperr.New(apperr.Invalid, "路径必须是仓库内相对路径")
			}
		}
		absRoot, err := filepath.EvalSymlinks(p)
		if err != nil {
			absRoot, err = filepath.Abs(p)
			if err != nil {
				return nil, apperr.New(apperr.Invalid, fmt.Sprintf("文件不存在: %s", rp))
			}
		}
		candidate := filepath.Join(absRoot, filepath.FromSlash(rp))
		resolved, err := filepath.EvalSymlinks(candidate)
		if err != nil || !isWithinRoot(absRoot, resolved) {
			return nil, apperr.New(apperr.Invalid, fmt.Sprintf("文件不存在: %s", rp))
		}
		if relResolved, rerr := filepath.Rel(absRoot, resolved); rerr == nil && isSensitiveRelPath(relResolved) {
			return nil, apperr.New(apperr.Invalid, fmt.Sprintf("安全策略禁止读取敏感凭据或密钥文件: %s", rp))
		}
		st, err := os.Stat(resolved)
		if err != nil || st.IsDir() {
			return nil, apperr.New(apperr.Invalid, fmt.Sprintf("文件不存在: %s", rp))
		}
		if st.Size() > 2<<20 {
			return nil, apperr.New(apperr.Invalid, fmt.Sprintf("文件过大（超过 2MB），请分段查看: %s", rp))
		}
		targetPath = resolved
		source = "project"
	}

	raw, err := os.ReadFile(targetPath)
	if err != nil {
		return nil, apperr.New(apperr.Unavailable, fmt.Sprintf("读取文件失败: %v", err))
	}
	lines := splitLinesPreserve(raw)
	total := len(lines)
	sLine := 1
	if start > 0 {
		sLine = start
	}
	eLine := total
	if end > 0 && end < total {
		eLine = end
	}
	if eLine < sLine {
		eLine = sLine
	}
	var sliced string
	if total > 0 && sLine <= total {
		if eLine > total {
			eLine = total
		}
		sliced = strings.Join(lines[sLine-1:eLine], "\n")
	}
	out, err := json.Marshal(map[string]any{
		"source":     source,
		"path":       rp,
		"start":      sLine,
		"end":        eLine,
		"totalLines": total,
		"content":    sliced,
	})
	if err != nil {
		return nil, err
	}
	return json.RawMessage(out), nil
}

func (s *Service) VerifyEvidence(ctx context.Context, repoPath, ref string) (json.RawMessage, error) {
	p := strings.TrimSpace(repoPath)
	r := strings.TrimSpace(ref)
	if p == "" || r == "" {
		return nil, apperr.New(apperr.Invalid, "需要提供仓库路径和源码证据引用（格式：文件:行 或 文件:起行-止行）")
	}
	// Pure-Go fast path for standard file:line[-end] references (avoids Python cold start).
	if colonIdx := strings.LastIndex(r, ":"); colonIdx > 0 {
		filePart := strings.TrimSpace(r[:colonIdx])
		lineSpec := strings.TrimSpace(r[colonIdx+1:])
		if isSensitiveRelPath(filePart) {
			return nil, apperr.New(apperr.Invalid, fmt.Sprintf("安全策略禁止核验敏感凭据或密钥文件: %s", filePart))
		}
		startLine, endLine := 0, 0
		if dashIdx := strings.Index(lineSpec, "-"); dashIdx > 0 {
			sVal, err1 := strconv.Atoi(strings.TrimSpace(lineSpec[:dashIdx]))
			eVal, err2 := strconv.Atoi(strings.TrimSpace(lineSpec[dashIdx+1:]))
			if err1 == nil && err2 == nil && sVal > 0 && eVal >= sVal {
				startLine, endLine = sVal, eVal
			}
		} else if sVal, err1 := strconv.Atoi(lineSpec); err1 == nil && sVal > 0 {
			startLine, endLine = sVal, sVal
		}
		if startLine > 0 && !filepath.IsAbs(filePart) && !strings.Contains(filePart, "..") {
			absRoot, err := filepath.EvalSymlinks(p)
			if err != nil {
				absRoot, _ = filepath.Abs(p)
			}
			if absRoot != "" {
				resolved, err := filepath.EvalSymlinks(filepath.Join(absRoot, filepath.FromSlash(filePart)))
				if err == nil {
					if !isWithinRoot(absRoot, resolved) {
						return nil, apperr.New(apperr.Invalid, fmt.Sprintf("安全策略禁止访问仓库外路径: %s", filePart))
					}
					if relResolved, rerr := filepath.Rel(absRoot, resolved); rerr == nil && isSensitiveRelPath(relResolved) {
						return nil, apperr.New(apperr.Invalid, fmt.Sprintf("安全策略禁止核验敏感凭据或密钥文件: %s", filePart))
					}
					st, serr := os.Stat(resolved)
					if serr == nil && !st.IsDir() {
						if st.Size() > 2<<20 {
							return nil, apperr.New(apperr.Invalid, fmt.Sprintf("文件过大（超过 2MB），无法直接核验: %s", filePart))
						}
						if raw, rerr := os.ReadFile(resolved); rerr == nil {
							lines := splitLinesPreserve(raw)
							if startLine <= len(lines) {
								if endLine > len(lines) {
									endLine = len(lines)
								}
								var b strings.Builder
								for ln := startLine; ln <= endLine; ln++ {
									if b.Len() > 0 {
										b.WriteByte('\n')
									}
									fmt.Fprintf(&b, "%d: %s", ln, lines[ln-1])
								}
								where := fmt.Sprintf("%s:%d", filePart, startLine)
								if endLine > startLine {
									where = fmt.Sprintf("%s:%d-%d", filePart, startLine, endLine)
								}
								if out, merr := json.Marshal(map[string]any{
									"valid":   true,
									"where":   where,
									"file":    filePart,
									"line":    startLine,
									"end":     endLine,
									"snippet": b.String(),
								}); merr == nil {
									return json.RawMessage(out), nil
								}
							}
						}
					}
				}
			}
		}
	}
	return s.runJSON(ctx, "verify-evidence", "--repo", p, "--ref", r)
}

func (s *Service) Statecharts(ctx context.Context, repoPath string) (json.RawMessage, error) {
	args := []string{"statecharts"}
	if p := strings.TrimSpace(repoPath); p != "" {
		args = append(args, "--repo", p)
	}
	return s.runJSON(ctx, args...)
}

func (s *Service) Impact(ctx context.Context, repoPath, target string, depth int) (json.RawMessage, error) {
	p := strings.TrimSpace(repoPath)
	t := strings.TrimSpace(target)
	if p == "" || t == "" {
		return nil, apperr.New(apperr.Invalid, "需要提供仓库路径和变更影响分析目标（文件/符号/表名/接口）")
	}
	if depth <= 0 {
		depth = 3
	}
	return s.runJSON(ctx, "impact", "--repo", p, "--target", t, "--depth", strconv.Itoa(depth))
}

func (s *Service) Chain(ctx context.Context, repoPath, query string, flows int) (json.RawMessage, error) {
	p := strings.TrimSpace(repoPath)
	q := strings.TrimSpace(query)
	if p == "" || q == "" {
		return nil, apperr.New(apperr.Invalid, "需要提供仓库路径和业务问题")
	}
	if flows <= 0 {
		flows = 6
	}
	return s.runJSON(ctx, "chain", "--repo", p, "--query", q, "--flows", strconv.Itoa(flows))
}

func (s *Service) Questions(ctx context.Context, repoPath string) (json.RawMessage, error) {
	p := strings.TrimSpace(repoPath)
	if p == "" {
		return nil, apperr.New(apperr.Invalid, "需要提供仓库路径")
	}
	return s.runJSON(ctx, "questions", "--repo", p)
}

func (s *Service) AskQuestion(ctx context.Context, repoPath, question, pages, who string) (json.RawMessage, error) {
	p := strings.TrimSpace(repoPath)
	q := strings.TrimSpace(question)
	if p == "" || q == "" {
		return nil, apperr.New(apperr.Invalid, "需要提供仓库路径与问题内容")
	}
	args := []string{"ask", "--repo", p, "--question", q}
	if strings.TrimSpace(pages) != "" {
		args = append(args, "--pages", strings.TrimSpace(pages))
	}
	if strings.TrimSpace(who) != "" {
		args = append(args, "--who", strings.TrimSpace(who))
	}
	return s.runMutation(ctx, p, "", args...)
}

func (s *Service) AnswerQuestion(ctx context.Context, repoPath string, num int, text, by string) (json.RawMessage, error) {
	p := strings.TrimSpace(repoPath)
	t := strings.TrimSpace(text)
	if p == "" || num <= 0 || t == "" {
		return nil, apperr.New(apperr.Invalid, "需要提供仓库路径、问题编号与回答内容")
	}
	args := []string{"answer", "--repo", p, "--num", strconv.Itoa(num), "--text", t}
	if strings.TrimSpace(by) != "" {
		args = append(args, "--by", strings.TrimSpace(by))
	}
	return s.runMutation(ctx, p, "", args...)
}

func (s *Service) ConfirmPage(ctx context.Context, repoPath, pageID, by string) (json.RawMessage, error) {
	p := strings.TrimSpace(repoPath)
	pid := strings.TrimSpace(pageID)
	if p == "" || pid == "" {
		return nil, apperr.New(apperr.Invalid, "需要提供仓库路径与知识页 ID")
	}
	args := []string{"confirm-page", "--repo", p, "--page-id", pid}
	if strings.TrimSpace(by) != "" {
		args = append(args, "--by", strings.TrimSpace(by))
	}
	return s.runMutation(ctx, p, "", args...)
}

func (s *Service) KBStatus(ctx context.Context, repoPath string) (json.RawMessage, error) {
	p := strings.TrimSpace(repoPath)
	if p == "" {
		return nil, apperr.New(apperr.Invalid, "需要提供仓库路径")
	}
	return s.runJSON(ctx, "kb-status", "--repo", p)
}

func (s *Service) KBNext(ctx context.Context, repoPath string, limit int, query, who string) (json.RawMessage, error) {
	p := strings.TrimSpace(repoPath)
	if p == "" {
		return nil, apperr.New(apperr.Invalid, "需要提供仓库路径")
	}
	if limit <= 0 {
		limit = 3
	}
	if limit > 5 {
		limit = 5
	}
	args := []string{"kb-next", "--repo", p, "--limit", strconv.Itoa(limit)}
	if q := strings.TrimSpace(query); q != "" {
		args = append(args, "--query", q)
	}
	if w := strings.TrimSpace(who); w != "" {
		args = append(args, "--who", w)
	}
	return s.runJSON(ctx, args...)
}

func (s *Service) KBCommit(ctx context.Context, repoPath, pageID, title, summary, body, who string) (json.RawMessage, error) {
	p := strings.TrimSpace(repoPath)
	pid := strings.TrimSpace(pageID)
	if p == "" || pid == "" {
		return nil, apperr.New(apperr.Invalid, "需要提供仓库路径与知识页 ID")
	}
	args := []string{"kb-commit", "--repo", p, "--page-id", pid, "--title", strings.TrimSpace(title), "--summary", strings.TrimSpace(summary)}
	if w := strings.TrimSpace(who); w != "" {
		args = append(args, "--who", w)
	}
	return s.runMutation(ctx, p, body, args...)
}
