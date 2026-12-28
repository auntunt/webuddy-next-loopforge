package httpapi

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/preview"

	"github.com/gin-gonic/gin"
)

type previewInstance struct {
	ProjectID      string
	ProjectName    string
	RepoPath       string
	Port           int
	Command        string
	QuickPaths     []string
	StartedAt      time.Time
	lastAccessedAt atomic.Int64
	cmd            *exec.Cmd
	staticSrv      *http.Server
	mu             sync.Mutex
	logs           []string
	exited         bool
	exitErr        string
}

func (p *previewInstance) touch() {
	p.lastAccessedAt.Store(time.Now().Unix())
}

func (p *previewInstance) appendLog(line string) {
	line = strings.TrimSpace(line)
	if line == "" {
		return
	}
	p.mu.Lock()
	p.logs = append(p.logs, line)
	if len(p.logs) > 40 {
		p.logs = p.logs[len(p.logs)-40:]
	}
	p.mu.Unlock()
}

func (p *previewInstance) snapshotLogs() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]string, len(p.logs))
	copy(out, p.logs)
	return out
}

func (p *previewInstance) alive() bool {
	p.mu.Lock()
	exited := p.exited
	p.mu.Unlock()
	if exited {
		return false
	}
	conn, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", p.Port), 250*time.Millisecond)
	if err != nil {
		return false
	}
	_ = conn.Close()
	return true
}

func (p *previewInstance) stop() {
	if p.staticSrv != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		_ = p.staticSrv.Shutdown(ctx)
		cancel()
	}
	if p.cmd != nil && p.cmd.Process != nil {
		_ = syscall.Kill(-p.cmd.Process.Pid, syscall.SIGTERM)
		time.Sleep(300 * time.Millisecond)
		_ = syscall.Kill(-p.cmd.Process.Pid, syscall.SIGKILL)
	}
	p.mu.Lock()
	p.exited = true
	p.mu.Unlock()
}

type previewStatusDTO struct {
	OK          bool     `json:"ok"`
	Running     bool     `json:"running"`
	ProjectID   string   `json:"projectId"`
	ProjectName string   `json:"projectName"`
	Port        int      `json:"port,omitempty"`
	PreviewURL  string   `json:"previewUrl,omitempty"`
	QuickPaths  []string `json:"quickPaths,omitempty"`
	Command     string   `json:"command,omitempty"`
	StartedAt   string   `json:"startedAt,omitempty"`
	Logs        []string `json:"logs,omitempty"`
	Error       string   `json:"error,omitempty"`
}

const previewIdleTTL = 30 * time.Minute

type webuddyPreviewManager struct {
	mu          sync.Mutex
	instances   map[string]*previewInstance
	sweeperOnce sync.Once
}

var defaultPreviewMgr = &webuddyPreviewManager{
	instances: make(map[string]*previewInstance),
}

func (m *webuddyPreviewManager) startIdleSweeper() {
	m.sweeperOnce.Do(func() {
		go func() {
			ticker := time.NewTicker(5 * time.Minute)
			defer ticker.Stop()
			for range ticker.C {
				cutoff := time.Now().Add(-previewIdleTTL).Unix()
				var stale []*previewInstance
				m.mu.Lock()
				for pid, inst := range m.instances {
					last := inst.lastAccessedAt.Load()
					if last == 0 {
						last = inst.StartedAt.Unix()
					}
					if last < cutoff {
						stale = append(stale, inst)
						delete(m.instances, pid)
					}
				}
				m.mu.Unlock()
				for _, inst := range stale {
					inst.stop()
				}
			}
		}()
	})
}

func allocFreeLocalPort() (int, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer ln.Close()
	addr, ok := ln.Addr().(*net.TCPAddr)
	if !ok {
		return 0, fmt.Errorf("failed to allocate local port")
	}
	return addr.Port, nil
}

func detectPreviewQuickPaths(repoPath string) []string {
	contract, found, err := preview.LoadADEContract(repoPath)
	if err == nil && found {
		if len(contract.Preview.QuickPaths) > 0 {
			return contract.Preview.QuickPaths
		}
		if contract.Preview.Runtime == "static" {
			return preview.DiscoverStaticQuickPathsInDir(repoPath, contract.Preview.StaticDir)
		}
	}
	return preview.DiscoverStaticQuickPaths(repoPath)
}

func (m *webuddyPreviewManager) status(pid, projName string) previewStatusDTO {
	m.mu.Lock()
	inst := m.instances[pid]
	m.mu.Unlock()
	if inst == nil {
		return previewStatusDTO{
			OK:          true,
			Running:     false,
			ProjectID:   pid,
			ProjectName: projName,
		}
	}
	alive := inst.alive()
	dto := previewStatusDTO{
		OK:          true,
		Running:     alive,
		ProjectID:   inst.ProjectID,
		ProjectName: inst.ProjectName,
		Port:        inst.Port,
		PreviewURL:  fmt.Sprintf("/app-preview/%s/", url.PathEscape(inst.ProjectID)),
		QuickPaths:  inst.QuickPaths,
		Command:     inst.Command,
		StartedAt:   inst.StartedAt.Format(time.RFC3339),
		Logs:        inst.snapshotLogs(),
	}
	inst.mu.Lock()
	if inst.exitErr != "" && !alive {
		dto.Error = inst.exitErr
	}
	inst.mu.Unlock()
	return dto
}

func (m *webuddyPreviewManager) stop(pid string) {
	m.mu.Lock()
	inst := m.instances[pid]
	delete(m.instances, pid)
	m.mu.Unlock()
	if inst != nil {
		inst.stop()
	}
}

func (m *webuddyPreviewManager) start(ctx context.Context, pid, projName, repoPath string) (previewStatusDTO, error) {
	m.mu.Lock()
	if cur := m.instances[pid]; cur != nil && cur.alive() {
		m.mu.Unlock()
		return m.status(pid, projName), nil
	} else if cur != nil {
		delete(m.instances, pid)
		go cur.stop()
	}
	m.mu.Unlock()

	if info, err := os.Stat(repoPath); err != nil || !info.IsDir() {
		return previewStatusDTO{}, fmt.Errorf("项目代码目录不存在: %s", repoPath)
	}

	port, err := allocFreeLocalPort()
	if err != nil {
		return previewStatusDTO{}, err
	}
	quickPaths := detectPreviewQuickPaths(repoPath)

	inst := &previewInstance{
		ProjectID:   pid,
		ProjectName: projName,
		RepoPath:    repoPath,
		Port:        port,
		QuickPaths:  quickPaths,
		StartedAt:   time.Now(),
	}

	pkgPath := filepath.Join(repoPath, "package.json")
	if _, err := os.Stat(pkgPath); err == nil {
		// Node.js project: install dependencies if node_modules missing
		if _, nmErr := os.Stat(filepath.Join(repoPath, "node_modules")); nmErr != nil {
			inst.appendLog("正在安装 Node.js 依赖 (npm install --omit=dev --ignore-scripts)...")
			icCtx, icCancel := context.WithTimeout(ctx, 2*time.Minute)
			ic := exec.CommandContext(icCtx, "npm", "install", "--omit=dev", "--ignore-scripts", "--no-audit", "--no-fund")
			ic.Dir = repoPath
			out, iErr := ic.CombinedOutput()
			icCancel()
			if iErr != nil {
				tail := strings.TrimSpace(string(out))
				if len(tail) > 500 {
					tail = tail[len(tail)-500:]
				}
				return previewStatusDTO{}, fmt.Errorf("npm install 失败: %v\n%s", iErr, tail)
			}
			inst.appendLog("npm install 完成")
		}

		// Determine start command
		startCmd := []string{"npm", "start"}
		if rawPkg, rErr := os.ReadFile(pkgPath); rErr == nil {
			var pkg struct {
				Scripts map[string]string `json:"scripts"`
			}
			if json.Unmarshal(rawPkg, &pkg) == nil {
				if strings.TrimSpace(pkg.Scripts["start"]) != "" {
					startCmd = []string{"npm", "start"}
				} else if strings.TrimSpace(pkg.Scripts["dev"]) != "" {
					startCmd = []string{"npm", "run", "dev"}
				} else if _, err := os.Stat(filepath.Join(repoPath, "server/index.js")); err == nil {
					startCmd = []string{"node", "server/index.js"}
				}
			}
		}
		inst.Command = strings.Join(startCmd, " ")
		cmd := exec.Command(startCmd[0], startCmd[1:]...)
		cmd.Dir = repoPath
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		// Strip platform secrets from preview child process environment
		var cleanEnv []string
		for _, kv := range os.Environ() {
			k := kv
			if idx := strings.IndexByte(kv, '='); idx > 0 {
				k = strings.ToUpper(kv[:idx])
			}
			if strings.Contains(k, "API_KEY") || strings.Contains(k, "TOKEN") || strings.Contains(k, "SECRET") || strings.Contains(k, "PASSWORD") ||
				strings.Contains(k, "DSN") || strings.Contains(k, "DATABASE_URL") || strings.Contains(k, "ENCRYPT_KEY") || strings.Contains(k, "MYSQL_PWD") {
				continue
			}
			cleanEnv = append(cleanEnv, kv)
		}
		cmd.Env = append(cleanEnv,
			fmt.Sprintf("PORT=%d", port),
			"HOST=127.0.0.1",
			"NODE_ENV=development",
			"DEV_LOGIN=1",
			"DEV_AUTH=1",
			"SESSION_SECRET=webuddy-preview-session-secret-2026",
			fmt.Sprintf("PUBLIC_URL=/app-preview/%s", url.PathEscape(pid)),
		)
		stdout, _ := cmd.StdoutPipe()
		stderr, _ := cmd.StderrPipe()
		if err := cmd.Start(); err != nil {
			return previewStatusDTO{}, fmt.Errorf("启动预览服务失败: %w", err)
		}
		inst.cmd = cmd
		scanPipe := func(r io.Reader) {
			if r == nil {
				return
			}
			sc := bufio.NewScanner(r)
			for sc.Scan() {
				inst.appendLog(sc.Text())
			}
		}
		go scanPipe(stdout)
		go scanPipe(stderr)
		go func() {
			waitErr := cmd.Wait()
			inst.mu.Lock()
			inst.exited = true
			if waitErr != nil {
				inst.exitErr = waitErr.Error()
			}
			inst.mu.Unlock()
		}()
	} else {
		// Fallback: serve static directory (public/ or repo root) directly via Go http.FileServer
		staticRoot := repoPath
		if info, err := os.Stat(filepath.Join(repoPath, "public")); err == nil && info.IsDir() {
			staticRoot = filepath.Join(repoPath, "public")
		}
		inst.Command = "static-http-server (" + filepath.Base(staticRoot) + ")"
		srv := &http.Server{
			Addr:    fmt.Sprintf("127.0.0.1:%d", port),
			Handler: http.FileServer(http.Dir(staticRoot)),
		}
		inst.staticSrv = srv
		go func() {
			if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
				inst.mu.Lock()
				inst.exited = true
				inst.exitErr = err.Error()
				inst.mu.Unlock()
			}
		}()
	}

	// Wait up to 15s for the local TCP port to start listening
	deadline := time.Now().Add(15 * time.Second)
	ready := false
	for time.Now().Before(deadline) {
		if inst.alive() {
			ready = true
			break
		}
		inst.mu.Lock()
		exited := inst.exited
		exitErr := inst.exitErr
		inst.mu.Unlock()
		if exited {
			return previewStatusDTO{}, fmt.Errorf("预览进程提前退出 (%s)：%s", exitErr, strings.Join(inst.snapshotLogs(), " | "))
		}
		time.Sleep(300 * time.Millisecond)
	}
	if !ready {
		inst.stop()
		return previewStatusDTO{}, fmt.Errorf("预览服务在 15 秒内未监听端口 %d，最近日志：%s", port, strings.Join(inst.snapshotLogs(), " | "))
	}

	inst.touch()
	m.mu.Lock()
	m.instances[pid] = inst
	m.mu.Unlock()
	m.startIdleSweeper()
	return m.status(pid, projName), nil
}

// ---------- HTTP Handlers ----------

func (h *webuddyEnvHandlers) previewStatus(c *gin.Context) {
	pid, projName, _ := h.resolveProjectAndRepoPath(c.Query("projectId"))
	if authRequired() && pid != "" && !h.requireProjectReader(c, pid) {
		return
	}
	c.JSON(http.StatusOK, defaultPreviewMgr.status(pid, projName))
}

func (h *webuddyEnvHandlers) previewStart(c *gin.Context) {
	if authRequired() && !h.isPlatformAdmin(c.Request) {
		c.JSON(http.StatusForbidden, gin.H{"error": "安全策略限制：宿主机实时预览当前仅允许平台管理员启停，沙箱隔离上线前暂不对普通成员开放"})
		return
	}
	var req struct {
		ProjectID string `json:"projectId"`
	}
	_ = c.ShouldBindJSON(&req)
	pid, projName, repoPath := h.resolveProjectAndRepoPath(req.ProjectID)
	if pid == "" || repoPath == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "当前项目尚未挂载本地代码仓库，无法启动实时预览"})
		return
	}
	if authRequired() && !h.requireProjectWriter(c, pid) {
		return
	}
	dto, err := defaultPreviewMgr.start(c.Request.Context(), pid, projName, repoPath)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, dto)
}

func (h *webuddyEnvHandlers) previewStop(c *gin.Context) {
	if authRequired() && !h.isPlatformAdmin(c.Request) {
		c.JSON(http.StatusForbidden, gin.H{"error": "安全策略限制：宿主机实时预览当前仅允许平台管理员启停，沙箱隔离上线前暂不对普通成员开放"})
		return
	}
	var req struct {
		ProjectID string `json:"projectId"`
	}
	_ = c.ShouldBindJSON(&req)
	pid, projName, _ := h.resolveProjectAndRepoPath(req.ProjectID)
	if authRequired() && pid != "" && !h.requireProjectWriter(c, pid) {
		return
	}
	defaultPreviewMgr.stop(pid)
	c.JSON(http.StatusOK, defaultPreviewMgr.status(pid, projName))
}

var headOpenTagRe = regexp.MustCompile(`(?i)<head\b[^>]*>`)
var scriptBodyRe = regexp.MustCompile(`(?is)(<script\b(?:[^>"']|"[^"]*"|'[^']*')*>)(.*?)(</script\s*>)`)
var htmlTagRe = regexp.MustCompile(`(?is)<[a-z](?:[^>"']|"[^"]*"|'[^']*')*>`)
var htmlAttrRe = regexp.MustCompile(`(?is)(\s+)([a-zA-Z_:][-a-zA-Z0-9_:.]*)(\s*=\s*)(?:"([^"]*)"|'([^']*)')`)
var jsNavLHS = regexp.MustCompile(`(?:^|[^.\w$])((?:(?:window|self|globalThis)\.)?location)(\.(?:(?:assign|replace)\s*\(|href\s*=)|\s*=)`)
func prevJSCodePos(src string, pos int, spans []byte) int {
	for k := pos - 1; k >= 0; k-- {
		if spans[k] != jsSpanCode {
			continue
		}
		if src[k] == ' ' || src[k] == '\t' || src[k] == '\n' || src[k] == '\r' {
			continue
		}
		return k
	}
	return -1
}

func nextJSCodePos(src string, pos int, spans []byte) int {
	for k := pos; k < len(src); k++ {
		if spans[k] != jsSpanCode {
			continue
		}
		if src[k] == ' ' || src[k] == '\t' || src[k] == '\n' || src[k] == '\r' {
			continue
		}
		return k
	}
	return -1
}

func jsIdentEndingAt(src string, endPos int, spans []byte) string {
	if endPos < 0 || spans[endPos] != jsSpanCode || !isASCIIJSIdentCont(src[endPos]) {
		return ""
	}
	k := endPos
	for k >= 0 && spans[k] == jsSpanCode && isASCIIJSIdentCont(src[k]) {
		k--
	}
	return src[k+1 : endPos+1]
}

func findMatchingJSClose(src string, openPos int, openCh, closeCh byte, spans []byte) int {
	depth := 1
	for k := openPos + 1; k < len(src); k++ {
		if openCh == '{' && spans[k] == jsSpanTplOpen {
			depth++
			continue
		}
		if spans[k] != jsSpanCode {
			continue
		}
		if src[k] == openCh {
			depth++
		} else if src[k] == closeCh {
			depth--
			if depth == 0 {
				return k
			}
		}
	}
	return -1
}

func isJSParenParameterList(src string, openParen int, spans []byte) bool {
	closeParen := findMatchingJSClose(src, openParen, '(', ')', spans)
	if closeParen < 0 {
		return false
	}
	after := nextJSCodePos(src, closeParen+1, spans)
	if after >= 0 && after+1 < len(src) && src[after] == '=' && src[after+1] == '>' {
		return true // arrow parameter list: (location = def) => ...
	}
	if after < 0 || src[after] != '{' {
		return false
	}
	before := prevJSCodePos(src, openParen, spans)
	if before < 0 {
		return false
	}
	word := jsIdentEndingAt(src, before, spans)
	if word == "" {
		return false
	}
	switch word {
	case "if", "while", "for", "switch", "catch", "with":
		return false
	}
	return true // function(location = def) {}, function f(location = def) {}, method(location = def) {}
}

func isJSPropertyBindingColon(src string, colonPos int, spans []byte) (int, bool) {
	keyEnd := prevJSCodePos(src, colonPos, spans)
	if keyEnd < 0 {
		return -1, false
	}
	var beforeKey int
	switch {
	case spans[keyEnd] == jsSpanCode && src[keyEnd] == ']':
		depth := 1
		k := keyEnd - 1
		for ; k >= 0; k-- {
			if spans[k] != jsSpanCode {
				continue
			}
			if src[k] == ']' {
				depth++
			} else if src[k] == '[' {
				depth--
				if depth == 0 {
					break
				}
			}
		}
		if k < 0 {
			return -1, false
		}
		beforeKey = prevJSCodePos(src, k, spans)
	case spans[keyEnd] == jsSpanCode && isASCIIJSIdentCont(src[keyEnd]):
		k := keyEnd
		for k >= 0 && spans[k] == jsSpanCode && isASCIIJSIdentCont(src[k]) {
			k--
		}
		word := src[k+1 : keyEnd+1]
		if word == "case" || word == "default" {
			return -1, false
		}
		beforeKey = prevJSCodePos(src, k+1, spans)
	case spans[keyEnd] == jsSpanCode && (src[keyEnd] == '{' || src[keyEnd] == ','):
		hasLiteralKey := false
		for i := keyEnd + 1; i < colonPos; i++ {
			if spans[i] == jsSpanLiteral {
				hasLiteralKey = true
				break
			}
		}
		if !hasLiteralKey {
			return -1, false
		}
		beforeKey = keyEnd
	default:
		return -1, false
	}
	if beforeKey < 0 || spans[beforeKey] != jsSpanCode || (src[beforeKey] != '{' && src[beforeKey] != ',') {
		return -1, false
	}
	return beforeKey, true
}

func hasJSASILineBreakBetween(src string, leftPos, rightPos int, spans []byte) bool {
	if leftPos < 0 || rightPos <= leftPos || rightPos >= len(src) {
		return false
	}
	if !strings.ContainsAny(src[leftPos+1:rightPos], "\r\n") {
		return false
	}
	leftCh := src[leftPos]
	leftEndsOperand := spans[leftPos] == jsSpanLiteral || leftCh == ')' || leftCh == ']' || leftCh == '}' ||
		(spans[leftPos] == jsSpanCode && isASCIIJSIdentCont(leftCh))
	if !leftEndsOperand {
		return false
	}
	if spans[leftPos] == jsSpanCode && isASCIIJSIdentCont(leftCh) {
		switch jsIdentEndingAt(src, leftPos, spans) {
		case "var", "let", "const", "in", "of", "typeof", "void", "delete", "await", "yield", "new":
			return false
		}
	}
	rightCh := src[rightPos]
	return spans[rightPos] == jsSpanLiteral || rightCh == '{' ||
		(spans[rightPos] == jsSpanCode && isASCIIJSIdentStart(rightCh))
}

// isJSLocationBinding distinguishes variable declarations, parameter defaults,
// and destructuring defaults (`const location = ...`, `function f(location = ...)`,
// `const { location = ... } = obj`) from executable assignments (`if (ok) { location = '/x'; }`,
// `ready && (location = '/x')`, `step(), location = '/x'`).
func isJSLocationBinding(src string, start int, spans []byte) bool {
	p := prevJSCodePos(src, start, spans)
	if p < 0 {
		return false
	}
	if word := jsIdentEndingAt(src, p, spans); word != "" {
		return word == "var" || word == "let" || word == "const"
	}
	if src[p] == ':' {
		beforeKey, ok := isJSPropertyBindingColon(src, p, spans)
		if !ok {
			return false
		}
		p = beforeKey
	} else if src[p] != ',' && src[p] != '{' && src[p] != '[' && src[p] != '(' {
		return false
	}
	// Walk back to the enclosing delimiter or statement start at depth 0.
	depth := 0
	nextCodeAtZero := -1
	for k := p; k >= 0; k-- {
		if spans[k] == jsSpanTplOpen {
			if depth == 0 {
				return false
			}
			depth--
			continue
		}
		if spans[k] != jsSpanCode {
			if depth == 0 && spans[k] == jsSpanLiteral {
				if nextCodeAtZero >= 0 && hasJSASILineBreakBetween(src, k, nextCodeAtZero, spans) {
					return false
				}
				for k > 0 && spans[k-1] == jsSpanLiteral {
					k--
				}
				nextCodeAtZero = k
			}
			continue
		}
		if src[k] == ' ' || src[k] == '\t' || src[k] == '\n' || src[k] == '\r' {
			continue
		}
		if depth == 0 && nextCodeAtZero >= 0 && hasJSASILineBreakBetween(src, k, nextCodeAtZero, spans) {
			return false
		}
		switch src[k] {
		case ')', ']', '}':
			if depth == 0 {
				nextCodeAtZero = k
			}
			depth++
		case '(':
			if depth > 0 {
				depth--
				if depth == 0 {
					nextCodeAtZero = k
				}
				continue
			}
			return isJSParenParameterList(src, k, spans)
		case '{', '[':
			if depth > 0 {
				depth--
				if depth == 0 {
					nextCodeAtZero = k
				}
				continue
			}
			closeCh := byte('}')
			if src[k] == '[' {
				closeCh = ']'
			}
			closePos := findMatchingJSClose(src, k, src[k], closeCh, spans)
			if closePos >= 0 {
				after := nextJSCodePos(src, closePos+1, spans)
				if after >= 0 && src[after] == '=' && (after+1 >= len(src) || (src[after+1] != '=' && src[after+1] != '>')) {
					return true // destructuring pattern: { location = def } = rhs
				}
			}
			return isJSLocationBinding(src, k, spans)
		case ';':
			if depth == 0 {
				return false
			}
		default:
			if depth == 0 && isASCIIJSIdentCont(src[k]) {
				endPos := k
				for k >= 0 && spans[k] == jsSpanCode && isASCIIJSIdentCont(src[k]) {
					k--
				}
				word := src[k+1 : endPos+1]
				if word == "var" || word == "let" || word == "const" {
					dot := prevJSCodePos(src, k+1, spans)
					return dot < 0 || src[dot] != '.'
				}
				k++
				nextCodeAtZero = k
				continue
			}
			if depth == 0 {
				nextCodeAtZero = k
			}
		}
	}
	return false
}
var jsRootLiteral = regexp.MustCompile("^\\s*['\"`](/(?:[^/\"'`][^\"'`]*)?[\"'`])")
var jsFetchRootRe = regexp.MustCompile("((?:^|[^.\\w$])(?:window\\.)?fetch\\s*\\(\\s*[\"'`])(/(?:[^/\"'`][^\"'`]*)?[\"'`])")
var jsXHROpenRootRe = regexp.MustCompile("(\\.open\\s*\\(\\s*[\"'`][A-Za-z]+[\"'`]\\s*,\\s*[\"'`])(/(?:[^/\"'`][^\"'`]*)?[\"'`])")
var jsModuleFromRootRe = regexp.MustCompile(`(\b(?:import|export)\b[^;\n]*?\bfrom\s*["'])(/(?:[^/"'][^"']*)?["'])`)
var jsDynamicImportRootRe = regexp.MustCompile("((?:^|[^.\\w$])import\\s*\\(\\s*[\"'`])(/(?:[^/\"'`][^\"'`]*)?[\"'`])")
var jsSideEffectImportRootRe = regexp.MustCompile("((?:^|[;\\n\\r{}])\\s*import\\s*[\"'`])(/(?:[^/\"'`][^\"'`]*)?[\"'`])")

func rewriteRootMatch(re *regexp.Regexp, src, prefix string) string {
	return re.ReplaceAllStringFunc(src, func(m string) string {
		sub := re.FindStringSubmatch(m)
		if len(sub) != 3 {
			return m
		}
		if strings.HasPrefix(sub[2], prefix+"/") || sub[2] == prefix+`"` || sub[2] == prefix+`'` || sub[2] == prefix+"`" {
			return m
		}
		return sub[1] + prefix + sub[2]
	})
}

func isRootPathUnprefixed(val, prefix string) bool {
	if !strings.HasPrefix(val, "/") || strings.HasPrefix(val, "//") {
		return false
	}
	return val != prefix && !strings.HasPrefix(val, prefix+"/") && !strings.HasPrefix(val, prefix+"?") && !strings.HasPrefix(val, prefix+"#")
}

func rewriteHTMLTagPreviewSubpath(tag, prefix string) string {
	matches := htmlAttrRe.FindAllStringSubmatchIndex(tag, -1)
	if len(matches) == 0 {
		return tag
	}
	var buf strings.Builder
	last := 0
	for _, m := range matches {
		if len(m) < 12 {
			continue
		}
		name := tag[m[4]:m[5]]
		attrLower := strings.ToLower(name)
		var quote byte
		var valStart, valEnd int
		if m[8] >= 0 {
			quote = '"'
			valStart, valEnd = m[8], m[9]
		} else if m[10] >= 0 {
			quote = '\''
			valStart, valEnd = m[10], m[11]
		} else {
			continue
		}
		val := tag[valStart:valEnd]
		newVal := val
		switch attrLower {
		case "href", "src", "action", "formaction", "poster":
			if isRootPathUnprefixed(val, prefix) {
				newVal = prefix + val
			}
		default:
			if len(attrLower) >= 3 && strings.HasPrefix(attrLower, "on") {
				hadEntities := strings.Contains(val, "&")
				decoded := val
				if hadEntities {
					decoded = html.UnescapeString(val)
				}
				rewritten := rewriteJSRootNavStatic(decoded, prefix)
				if rewritten != decoded {
					if hadEntities {
						rewritten = strings.ReplaceAll(rewritten, "&", "&amp;")
					}
					if quote == '"' {
						rewritten = strings.ReplaceAll(rewritten, `"`, "&quot;")
					} else {
						rewritten = strings.ReplaceAll(rewritten, `'`, "&#39;")
					}
					newVal = rewritten
				}
			}
		}
		if newVal == val {
			continue
		}
		buf.WriteString(tag[last:valStart])
		buf.WriteString(newVal)
		last = valEnd
	}
	if last == 0 {
		return tag
	}
	buf.WriteString(tag[last:])
	return buf.String()
}

func rewriteHTMLPreviewSubpath(src, prefix string) string {
	rewriteTags := func(chunk string) string {
		return htmlTagRe.ReplaceAllStringFunc(chunk, func(tag string) string {
			return rewriteHTMLTagPreviewSubpath(tag, prefix)
		})
	}
	scripts := scriptBodyRe.FindAllStringSubmatchIndex(src, -1)
	if len(scripts) == 0 {
		return rewriteTags(src)
	}
	var buf strings.Builder
	last := 0
	for _, m := range scripts {
		if len(m) < 8 {
			continue
		}
		buf.WriteString(rewriteTags(src[last:m[0]]))
		buf.WriteString(rewriteHTMLTagPreviewSubpath(src[m[2]:m[3]], prefix))
		buf.WriteString(rewriteJSRootNavStatic(src[m[4]:m[5]], prefix))
		buf.WriteString(src[m[6]:m[7]])
		last = m[1]
	}
	buf.WriteString(rewriteTags(src[last:]))
	return buf.String()
}

const (
	jsSpanCode byte = iota
	jsSpanLiteral
	jsSpanComment
	jsSpanTplOpen
)

func hasJSSpanCode(spans []byte) bool {
	return slices.Contains(spans, jsSpanCode)
}

func rewriteRootMatchInCode(re *regexp.Regexp, src, prefix string) string {
	spans := classifyJSSpans(src)
	var buf strings.Builder
	last := 0
	for _, m := range re.FindAllStringSubmatchIndex(src, -1) {
		if len(m) != 6 || m[0]+1 >= m[4] || !hasJSSpanCode(spans[m[0]+1:m[4]]) {
			continue
		}
		sub2 := src[m[4]:m[5]]
		if strings.HasPrefix(sub2, prefix+"/") || sub2 == prefix+`"` || sub2 == prefix+`'` || sub2 == prefix+"`" {
			continue
		}
		buf.WriteString(src[last:m[4]])
		buf.WriteString(prefix)
		last = m[4]
	}
	buf.WriteString(src[last:])
	return buf.String()
}

func isASCIIJSIdentStart(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '_' || c == '$'
}

func isASCIIJSIdentCont(c byte) bool {
	return isASCIIJSIdentStart(c) || (c >= '0' && c <= '9')
}

func jsSlashStartsRegex(prevByte byte, prevIdent string) bool {
	switch prevIdent {
	case "return", "throw", "case", "typeof", "void", "delete", "in", "instanceof", "new", "yield", "await", "of", "else":
		return true
	}
	return prevByte == 0 || strings.IndexByte("(,=:[!&|?{};~+-*%<>^", prevByte) >= 0
}

// classifyJSSpans labels every byte in src as executable code (jsSpanCode),
// string/template/regex literal (jsSpanLiteral), or comment (jsSpanComment),
// while marking ${...} template expressions as jsSpanCode.
func classifyJSSpans(src string) []byte {
	spans := make([]byte, len(src))
	var tplBraces []int
	var prevByte byte
	var prevIdent string

	fill := func(from, to int, kind byte) {
		for k := from; k < to && k < len(spans); k++ {
			spans[k] = kind
		}
	}

	scanTemplateText := func(start int) int {
		i := start
		for i < len(src) {
			if src[i] == '\\' {
				i += 2
				continue
			}
			if src[i] == '`' {
				fill(start, i+1, jsSpanLiteral)
				prevByte, prevIdent = '`', ""
				return i + 1
			}
			if src[i] == '$' && i+1 < len(src) && src[i+1] == '{' {
				fill(start, i+1, jsSpanLiteral)
				spans[i+1] = jsSpanTplOpen
				tplBraces = append(tplBraces, 1)
				prevByte, prevIdent = '{', ""
				return i + 2
			}
			i++
		}
		fill(start, len(src), jsSpanLiteral)
		return len(src)
	}

	for i := 0; i < len(src); {
		c := src[i]
		if c == '/' && i+1 < len(src) && src[i+1] == '/' {
			start := i
			i += 2
			for i < len(src) && src[i] != '\n' && src[i] != '\r' {
				i++
			}
			fill(start, i, jsSpanComment)
			continue
		}
		if c == '/' && i+1 < len(src) && src[i+1] == '*' {
			start := i
			i += 2
			for i+1 < len(src) && !(src[i] == '*' && src[i+1] == '/') {
				i++
			}
			i = min(len(src), i+2)
			fill(start, i, jsSpanComment)
			continue
		}
		if c == '\'' || c == '"' {
			start, q := i, c
			i++
			for i < len(src) {
				if src[i] == '\\' {
					i += 2
					continue
				}
				if src[i] == q || src[i] == '\n' {
					i++
					break
				}
				i++
			}
			fill(start, min(len(src), i), jsSpanLiteral)
			prevByte, prevIdent = q, ""
			continue
		}
		if c == '`' {
			spans[i] = jsSpanLiteral
			i = scanTemplateText(i + 1)
			continue
		}
		if c == '}' && len(tplBraces) > 0 {
			spans[i] = jsSpanCode
			tplBraces[len(tplBraces)-1]--
			if tplBraces[len(tplBraces)-1] == 0 {
				tplBraces = tplBraces[:len(tplBraces)-1]
				i = scanTemplateText(i + 1)
				continue
			}
			prevByte, prevIdent = '}', ""
			i++
			continue
		}
		if c == '{' && len(tplBraces) > 0 {
			tplBraces[len(tplBraces)-1]++
		}
		if c == '/' && jsSlashStartsRegex(prevByte, prevIdent) {
			start := i
			i++
			inClass := false
			for i < len(src) && src[i] != '\n' && src[i] != '\r' {
				if src[i] == '\\' {
					i += 2
					continue
				}
				if src[i] == '[' {
					inClass = true
				} else if src[i] == ']' {
					inClass = false
				} else if src[i] == '/' && !inClass {
					i++
					for i < len(src) && isASCIIJSIdentCont(src[i]) {
						i++
					}
					break
				}
				i++
			}
			fill(start, min(len(src), i), jsSpanLiteral)
			prevByte, prevIdent = '/', ""
			continue
		}
		if isASCIIJSIdentStart(c) {
			end := i + 1
			for end < len(src) && isASCIIJSIdentCont(src[end]) {
				end++
			}
			prevIdent = src[i:end]
			prevByte = src[end-1]
			i = end
			continue
		}
		if c != ' ' && c != '\t' && c != '\n' && c != '\r' {
			prevByte, prevIdent = c, ""
		}
		i++
	}
	return spans
}

func jsExprContinuesBeforePos(src string, exprEnd int, spans []byte) bool {
	k := exprEnd - 1
	for k >= 0 && (spans[k] == jsSpanComment || src[k] == ' ' || src[k] == '\t' || src[k] == '\r') {
		k--
	}
	if k < 0 || spans[k] != jsSpanCode {
		return false
	}
	if strings.IndexByte("?:+-*/%&|^=<>!.(,[{", src[k]) >= 0 {
		if (src[k] == '+' || src[k] == '-') && k > 0 && spans[k-1] == jsSpanCode && src[k-1] == src[k] {
			return false // postfix ++ / -- ends an expression
		}
		return true
	}
	end := k + 1
	for k >= 0 && spans[k] == jsSpanCode && isASCIIJSIdentCont(src[k]) {
		k--
	}
	switch src[k+1 : end] {
	case "await", "typeof", "void", "delete", "new", "in", "instanceof", "yield":
		return true
	}
	return false
}

func jsExprContinuesAfterNL(src string, nl int, spans []byte) bool {
	k := nl + 1
	for k < len(src) && (spans[k] == jsSpanComment || (spans[k] == jsSpanCode && (src[k] == ' ' || src[k] == '\t' || src[k] == '\r' || src[k] == '\n'))) {
		k++
	}
	if k >= len(src) || spans[k] != jsSpanCode {
		return false
	}
	if (src[k] == '+' || src[k] == '-') && k+1 < len(src) && src[k+1] == src[k] {
		return false // prefix ++ / -- starts a new statement after ASI
	}
	if strings.IndexByte(".?:+-*/%&|^=<>([", src[k]) >= 0 {
		return true
	}
	start := k
	for k < len(src) && spans[k] == jsSpanCode && isASCIIJSIdentCont(src[k]) {
		k++
	}
	switch src[start:k] {
	case "in", "instanceof":
		return true
	}
	return false
}

// scanJSAssignRHS returns exprEnd (right after the last non-comment,
// non-whitespace expression token) and scanEnd (statement/clause terminator),
// so trailing `//` or `/* ... */` comments stay outside `__wbSetLoc(...)`.
func scanJSAssignRHS(src string, from int, spans []byte) (int, int) {
	depth := 0
	ternary := 0
	seen := false
	exprEnd := from
	for k := from; k < len(src); k++ {
		if spans[k] == jsSpanComment {
			continue
		}
		if spans[k] == jsSpanTplOpen {
			depth++
			seen = true
			exprEnd = k + 1
			continue
		}
		if spans[k] == jsSpanLiteral {
			seen = true
			exprEnd = k + 1
			continue
		}
		c := src[k]
		switch c {
		case '(', '[', '{':
			depth++
			seen = true
			exprEnd = k + 1
		case ')', ']', '}':
			if depth == 0 {
				return exprEnd, k
			}
			depth--
			seen = true
			exprEnd = k + 1
		case '?':
			if depth == 0 {
				nextIsQOrDot := k+1 < len(src) && spans[k+1] == jsSpanCode && (src[k+1] == '?' || src[k+1] == '.')
				prevIsQ := k > 0 && spans[k-1] == jsSpanCode && src[k-1] == '?'
				if !nextIsQOrDot && !prevIsQ {
					ternary++
				}
			}
			seen = true
			exprEnd = k + 1
		case ':':
			if depth == 0 {
				if ternary == 0 {
					return exprEnd, k
				}
				ternary--
			}
			seen = true
			exprEnd = k + 1
		case ';', ',':
			if depth == 0 {
				return exprEnd, k
			}
			exprEnd = k + 1
		case '\n', '\r':
			if depth == 0 && seen && !jsExprContinuesBeforePos(src, exprEnd, spans) && !jsExprContinuesAfterNL(src, k, spans) {
				return exprEnd, k
			}
		case ' ', '\t':
		default:
			seen = true
			exprEnd = k + 1
		}
	}
	return exprEnd, len(src)
}

func prefixSingleJSRrootLiteral(expr, prefix string) (prefixed string, alreadyPrefixed bool, isSingleRootLit bool) {
	if len(expr) < 3 {
		return "", false, false
	}
	q := expr[0]
	if (q != '\'' && q != '"' && q != '`') || expr[len(expr)-1] != q || expr[1] != '/' || expr[2] == '/' {
		return "", false, false
	}
	if q == '\'' || q == '"' {
		for i := 1; i < len(expr)-1; i++ {
			if expr[i] == '\\' {
				i++
				continue
			}
			if expr[i] == q || expr[i] == '\n' || expr[i] == '\r' {
				return "", false, false
			}
		}
	} else {
		tSpans := classifyJSSpans(expr)
		tplDepth := 0
		for i := 1; i < len(expr)-1; i++ {
			if tSpans[i] == jsSpanTplOpen {
				tplDepth++
				continue
			}
			if tplDepth > 0 {
				if tSpans[i] == jsSpanCode {
					if expr[i] == '{' {
						tplDepth++
					} else if expr[i] == '}' {
						tplDepth--
					}
				}
				continue
			}
			if tSpans[i] != jsSpanLiteral {
				return "", false, false
			}
			if expr[i] == '\\' {
				i++
				continue
			}
			if expr[i] == '`' {
				return "", false, false
			}
		}
		if tplDepth != 0 {
			return "", false, false
		}
	}
	inner := expr[1 : len(expr)-1]
	if !isRootPathUnprefixed(inner, prefix) {
		return expr, true, true
	}
	return expr[:1] + prefix + expr[1:], false, true
}

func rewriteJSRootNavStatic(src, prefix string) string {
	// Only replace executable code spans. Using identifier-led wrappers
	// preserves JavaScript ASI statement boundaries, shadowed variables,
	// strict-CSP pages where the inline shim cannot run, and trailing comments.
	spans := classifyJSSpans(src)
	var buf strings.Builder
	last := 0
	for _, m := range jsNavLHS.FindAllStringSubmatchIndex(src, -1) {
		start, end := m[2], m[1]
		if start < last || spans[start] != jsSpanCode {
			continue
		}
		loc, op := src[start:m[3]], src[m[4]:end]
		if strings.HasSuffix(op, "=") && (end == len(src) || src[end] == '=' || src[end] == '>') {
			continue
		}
		bare := !strings.HasPrefix(op, ".")
		if bare && loc == "location" {
			if isJSLocationBinding(src, start, spans) {
				continue
			}
			trimmedRHS := strings.TrimLeft(src[end:], " \t")
			if strings.HasPrefix(trimmedRHS, "globalThis.__wbSetLoc(") || strings.HasPrefix(trimmedRHS, "(globalThis.__wbSetLoc") {
				continue
			}
			exprEnd, rhsEnd := scanJSAssignRHS(src, end, spans)
			rhs := strings.TrimSpace(rewriteJSRootNavStatic(src[end:exprEnd], prefix))
			if rhs == "" {
				continue
			}
			prefixedLit, alreadyPrefixed, isRootLit := prefixSingleJSRrootLiteral(rhs, prefix)
			if isRootLit && alreadyPrefixed {
				continue
			}
			buf.WriteString(src[last:start])
			if isRootLit {
				buf.WriteString("location" + op + " (globalThis.__wbSetLoc ? globalThis.__wbSetLoc(location, " + rhs + ") : location === globalThis.location ? " + prefixedLit + " : " + rhs + ")" + src[exprEnd:rhsEnd])
			} else {
				buf.WriteString("location" + op + " (globalThis.__wbSetLoc ? globalThis.__wbSetLoc(location, " + rhs + ") : " + rhs + ")" + src[exprEnd:rhsEnd])
			}
			last = rhsEnd
			continue
		}
		if strings.HasSuffix(op, "=") {
			exprEnd, rhsEnd := scanJSAssignRHS(src, end, spans)
			innerRewritten := strings.TrimSpace(rewriteJSRootNavStatic(src[end:exprEnd], prefix))
			if prefixedLit, alreadyPrefixed, isRootLit := prefixSingleJSRrootLiteral(innerRewritten, prefix); isRootLit {
				if !alreadyPrefixed {
					buf.WriteString(src[last:end])
					if end < exprEnd && (src[end] == ' ' || src[end] == '\t') {
						buf.WriteByte(src[end])
					}
					buf.WriteString(prefixedLit + src[exprEnd:rhsEnd])
					last = rhsEnd
				}
				continue
			}
		}
		if literal := jsRootLiteral.FindStringSubmatchIndex(src[end:]); literal != nil {
			slash := end + literal[2]
			path := src[slash : end+literal[3]-1]
			if path != prefix && !strings.HasPrefix(path, prefix+"/") {
				buf.WriteString(src[last:slash])
				buf.WriteString(prefix)
				last = slash
			}
			continue
		}
		buf.WriteString(src[last:start])
		if bare {
			host, _ := strings.CutSuffix(loc, ".location")
			buf.WriteString("Object(globalThis.__wbLocHost ? globalThis.__wbLocHost(" + host + ") : " + host + ").location" + op)
		} else {
			buf.WriteString("Object(globalThis.__wbLocOf ? globalThis.__wbLocOf(" + loc + ") : " + loc + ")" + op)
		}
		last = end
	}
	buf.WriteString(src[last:])
	out := buf.String()
	out = rewriteRootMatchInCode(jsFetchRootRe, out, prefix)
	out = rewriteRootMatchInCode(jsXHROpenRootRe, out, prefix)
	out = rewriteRootMatchInCode(jsModuleFromRootRe, out, prefix)
	out = rewriteRootMatchInCode(jsDynamicImportRootRe, out, prefix)
	return rewriteRootMatchInCode(jsSideEffectImportRootRe, out, prefix)
}

// ANY /app-preview/:projectId and /app-preview/:projectId/*path
func (h *webuddyEnvHandlers) previewProxy(c *gin.Context) {
	pid := strings.TrimSpace(c.Param("projectId"))
	if pid == "_cand" {
		h.candidatePreviewProxy(c)
		return
	}
	if pid == "_s" {
		h.ephemeralSessionPreviewProxy(c)
		return
	}
	if authRequired() {
		if _, ok := h.requestUser(c.Request, true); !ok {
			c.String(http.StatusUnauthorized, "请先登录 Webuddy 后再访问项目实时预览")
			return
		}
	}
	if pid == "" {
		c.String(http.StatusBadRequest, "missing projectId")
		return
	}
	if authRequired() {
		if c.Request.Method == http.MethodGet || c.Request.Method == http.MethodHead || c.Request.Method == http.MethodOptions {
			if !h.requireProjectReader(c, pid) {
				return
			}
		} else {
			if !h.requireProjectWriter(c, pid) {
				return
			}
		}
	}
	// Ensure trailing slash on base URL so relative assets resolve cleanly
	prefix := "/app-preview/" + url.PathEscape(pid)
	if c.Request.URL.Path == prefix {
		c.Redirect(http.StatusFound, prefix+"/")
		return
	}

	defaultPreviewMgr.mu.Lock()
	inst := defaultPreviewMgr.instances[pid]
	defaultPreviewMgr.mu.Unlock()
	if inst == nil || !inst.alive() {
		c.Header("Content-Type", "text/html; charset=utf-8")
		c.String(http.StatusServiceUnavailable, fmt.Sprintf(`<!doctype html><html><body style="font-family:sans-serif;padding:32px;color:#334155"><h3>项目预览服务尚未启动 (%s)</h3><p>请返回 Webuddy 对话框或知识库点击「一键启动实时预览」后再刷新本页面。</p></body></html>`, html.EscapeString(pid)))
		return
	}
	inst.touch()

	target, _ := url.Parse(fmt.Sprintf("http://127.0.0.1:%d", inst.Port))
	proxy := httputil.NewSingleHostReverseProxy(target)
	restPath := c.Param("path")
	if restPath == "" {
		restPath = "/"
	}
	origDirector := proxy.Director
	proxy.Director = func(r *http.Request) {
		origDirector(r)
		r.URL.Path = restPath
		r.URL.RawPath = ""
		r.Host = target.Host
		// Disable upstream gzip & conditional 304 caching so ModifyResponse always rewrites HTML/JS cleanly
		r.Header.Del("Accept-Encoding")
		r.Header.Del("If-None-Match")
		r.Header.Del("If-Modified-Since")
		// Never forward Webuddy platform auth headers/cookies into the previewed app
		r.Header.Del("Authorization")
		for k := range r.Header {
			if strings.HasPrefix(strings.ToLower(k), "x-webuddy-") {
				r.Header.Del(k)
			}
		}
		if cookies := r.Cookies(); len(cookies) > 0 {
			r.Header.Del("Cookie")
			for _, ck := range cookies {
				if strings.HasPrefix(strings.ToLower(ck.Name), "agentflow") || strings.HasPrefix(strings.ToLower(ck.Name), "webuddy") {
					continue
				}
				r.AddCookie(ck)
			}
		}
	}
	proxy.ModifyResponse = func(resp *http.Response) error {
		// Rewrite root-relative redirect Location headers
		if loc := resp.Header.Get("Location"); strings.HasPrefix(loc, "/") && !strings.HasPrefix(loc, "//") && !strings.HasPrefix(loc, prefix+"/") {
			resp.Header.Set("Location", prefix+loc)
		}
		// Preserve upstream CSP directives while narrowly adjusting frame-ancestors
		// for authorized Webuddy host origins (never drop protective directives!).
		resp.Header.Del("X-Frame-Options")
		resp.Header.Set("Content-Security-Policy", rewritePreviewCSP(resp.Header.Get("Content-Security-Policy"), authorizedPreviewFrameAncestors()))

		return rewritePreviewSubpathResponse(resp, "", prefix, "")
	}
	c.Writer.Header().Del("X-Frame-Options")
	c.Writer.Header().Del("Content-Security-Policy")
	// Wrap c.Writer to avoid Gin's deprecated CloseNotify panic when serving over httptest.ResponseRecorder.
	proxy.ServeHTTP(nonCloseNotifyWriter{ResponseWriter: c.Writer}, c.Request)
}

type nonCloseNotifyWriter struct {
	http.ResponseWriter
}

func (w nonCloseNotifyWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// =============================================================================
// Isolated Per-Candidate App Preview Proxy & One-Time Candidate+User Auth
// =============================================================================

const (
	defaultMaxActiveCandidatePreviews = 1 // 16GB device resource cap; busy requests queue without killing active preview
	previewAuthCodeTTL                = 60 * time.Second
	previewSessionTTL                 = 25 * time.Minute
	previewSessionHeader              = "X-Webuddy-Preview-Session"
)

func authorizedPreviewFrameAncestors() string {
	if env := strings.TrimSpace(os.Getenv("WEBUDDY_PREVIEW_FRAME_ANCESTORS")); env != "" {
		// Reject wildcard "*" to prevent relaxing embedding security.
		parts := strings.Fields(env)
		safe := make([]string, 0, len(parts))
		for _, p := range parts {
			if p == "*" {
				continue
			}
			safe = append(safe, p)
		}
		if len(safe) > 0 {
			return strings.Join(safe, " ")
		}
	}
	return "'self' http://127.0.0.1:* http://localhost:* wails://wails wails://wails.localhost http://wails.localhost https://wails.localhost"
}

// rewritePreviewCSP preserves ALL upstream CSP directives (default-src, script-src,
// object-src, base-uri, form-action, etc.) and narrowly updates ONLY frame-ancestors
// to the authorized Webuddy host origins. Never strips protective directives or uses "*".
func rewritePreviewCSP(upstreamCSP, frameAncestors string) string {
	fa := strings.TrimSpace(frameAncestors)
	if fa == "" || fa == "*" {
		fa = authorizedPreviewFrameAncestors()
	}
	raw := strings.TrimSpace(upstreamCSP)
	if raw == "" {
		return "default-src 'self'; script-src 'self' 'unsafe-inline'; style-src 'self' 'unsafe-inline'; img-src 'self' data: blob: https:; font-src 'self' data:; connect-src 'self'; form-action 'self'; base-uri 'self'; object-src 'none'; frame-ancestors " + fa
	}
	parts := strings.Split(raw, ";")
	out := make([]string, 0, len(parts)+1)
	replaced := false
	for _, p := range parts {
		d := strings.TrimSpace(p)
		if d == "" {
			continue
		}
		lower := strings.ToLower(d)
		if lower == "frame-ancestors" || strings.HasPrefix(lower, "frame-ancestors ") {
			out = append(out, "frame-ancestors "+fa)
			replaced = true
			continue
		}
		out = append(out, d)
	}
	if !replaced {
		out = append(out, "frame-ancestors "+fa)
	}
	return strings.Join(out, "; ")
}

func isAuthorizedPreviewOrigin(origin, reqHost string) bool {
	o := strings.TrimSpace(origin)
	if o == "" {
		return true
	}
	if strings.EqualFold(o, "null") {
		return false
	}
	u, err := url.Parse(o)
	if err != nil || u.Host == "" {
		return false
	}
	if strings.EqualFold(u.Host, strings.TrimSpace(reqHost)) {
		return true
	}
	if strings.EqualFold(u.Scheme, "wails") {
		return true
	}
	hostLower := strings.ToLower(u.Hostname())
	if hostLower == "127.0.0.1" || hostLower == "localhost" || hostLower == "wails" || hostLower == "wails.localhost" {
		return true
	}
	// Allow origins explicitly listed in WEBUDDY_PREVIEW_FRAME_ANCESTORS.
	for _, tok := range strings.Fields(authorizedPreviewFrameAncestors()) {
		if strings.EqualFold(tok, o) {
			return true
		}
	}
	return false
}

func randomPreviewOpaqueToken(nBytes int) string {
	buf := make([]byte, nBytes)
	if _, err := rand.Read(buf); err != nil {
		return fmt.Sprintf("prv_%d", time.Now().UnixNano())
	}
	return base64.RawURLEncoding.EncodeToString(buf)
}

func previewCookieNameForCandidate(candidateID string) string {
	sum := sha256.Sum256([]byte(candidateID))
	return "wb_cprev_" + hex.EncodeToString(sum[:6])
}

type previewAuthCode struct {
	Code        string
	UserID      int64
	UserName    string
	CandidateID string
	ProjectID   string
	TopicID     string
	EntryPath   string
	ExpiresAt   time.Time
	Used        bool
}

type candidatePreviewSession struct {
	SessionID          string
	UserID             int64
	UserName           string
	CandidateID        string
	ProjectID          string
	TopicID            string
	ExpiresAt          time.Time
	revoked            bool // invalidated by explicit reset/revocation (blocks both _s and _cand)
	revokedPathSession bool // invalidated for /app-preview/_s/<sid> path access
	mu                 sync.Mutex
	upstreamCookies    map[string]*http.Cookie // server-side upstream session cookies and signatures
	resetCount         int
}

func (s *candidatePreviewSession) storeUpstreamCookies(cookies []*http.Cookie) {
	if len(cookies) == 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.upstreamCookies == nil {
		s.upstreamCookies = map[string]*http.Cookie{}
	}
	for _, ck := range cookies {
		if ck == nil || strings.TrimSpace(ck.Name) == "" {
			continue
		}
		if ck.MaxAge < 0 || (!ck.Expires.IsZero() && ck.Expires.Before(time.Now())) {
			delete(s.upstreamCookies, ck.Name)
			continue
		}
		cp := *ck
		s.upstreamCookies[ck.Name] = &cp
	}
}

func (s *candidatePreviewSession) snapshotUpstreamCookies() []*http.Cookie {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.upstreamCookies) == 0 {
		return nil
	}
	keys := make([]string, 0, len(s.upstreamCookies))
	for k := range s.upstreamCookies {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]*http.Cookie, 0, len(keys))
	now := time.Now()
	for _, k := range keys {
		ck := s.upstreamCookies[k]
		if !ck.Expires.IsZero() && ck.Expires.Before(now) {
			delete(s.upstreamCookies, k)
			continue
		}
		cp := *ck
		out = append(out, &cp)
	}
	return out
}

func (s *candidatePreviewSession) resetCookies() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.upstreamCookies = map[string]*http.Cookie{}
	s.resetCount++
	return s.resetCount
}

type candidatePreviewInstance struct {
	CandidateID       string
	ProjectID         string
	TopicID           string
	FrozenCommitSHA   string
	FrozenTreeSHA     string
	SnapshotDir       string // preserved on disk even after stop
	DataRootDir       string // isolated per-candidate DATA_DIR (never touches source repo ./data)
	UpstreamURL       string // http://127.0.0.1:<port> or test upstream URL
	UpstreamHTTPS     bool   // true when upstream enforces COOKIE_SECURE=1 / HTTPS Origin
	ResetUpstreamPath string // optional upstream reset endpoint
	Port              int
	QuickPaths        []string
	Command           string
	PreviewTier       string // l1_contract | l2_preset | static
	Preset            string // ade_yaml | node_server | vite_spa | ...
	HealthcheckPath   string
	StartedAt         time.Time
	lastActivityAt    atomic.Int64
	cmd               *exec.Cmd
	staticSrv         *http.Server
	mu                sync.Mutex
	logs              []string
	active            bool
	exited            bool
	exitErr           string
	externalUpstream  bool // true when backed by externally managed/test upstream URL
	dockerBinary      string
	dockerContainer   string
	dockerPort        int
	dockerTransport   *http.Transport
}

func (inst *candidatePreviewInstance) touch() {
	inst.lastActivityAt.Store(time.Now().Unix())
}

func (inst *candidatePreviewInstance) appendLog(line string) {
	line = strings.TrimSpace(line)
	if line == "" {
		return
	}
	inst.mu.Lock()
	inst.logs = append(inst.logs, line)
	if len(inst.logs) > 40 {
		inst.logs = inst.logs[len(inst.logs)-40:]
	}
	inst.mu.Unlock()
}

func (inst *candidatePreviewInstance) snapshotLogs() []string {
	inst.mu.Lock()
	defer inst.mu.Unlock()
	out := make([]string, len(inst.logs))
	copy(out, inst.logs)
	return out
}

func (inst *candidatePreviewInstance) isAlive() bool {
	inst.mu.Lock()
	active := inst.active
	exited := inst.exited
	ext := inst.externalUpstream
	port := inst.Port
	dockerContainer := inst.dockerContainer
	inst.mu.Unlock()
	if !active || exited {
		return false
	}
	if ext {
		return strings.TrimSpace(inst.UpstreamURL) != ""
	}
	if dockerContainer != "" {
		probeCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		conn, err := inst.dialDockerLoopback(probeCtx, "tcp", fmt.Sprintf("127.0.0.1:%d", port))
		if err != nil {
			return false
		}
		_ = conn.Close()
		return true
	}
	if port <= 0 {
		return false
	}
	conn, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), 250*time.Millisecond)
	if err != nil {
		return false
	}
	_ = conn.Close()
	return true
}

func (inst *candidatePreviewInstance) stopProcessPreserveSnapshot() {
	inst.mu.Lock()
	inst.active = false
	inst.exited = true
	srv := inst.staticSrv
	cmd := inst.cmd
	dockerBin := inst.dockerBinary
	dockerContainer := inst.dockerContainer
	dockerTr := inst.dockerTransport
	inst.staticSrv = nil
	inst.cmd = nil
	inst.dockerContainer = ""
	inst.dockerTransport = nil
	inst.mu.Unlock()
	if dockerTr != nil {
		dockerTr.CloseIdleConnections()
	}
	if dockerBin != "" && dockerContainer != "" {
		rmCtx, rmCancel := context.WithTimeout(context.Background(), 5*time.Second)
		_ = exec.CommandContext(rmCtx, dockerBin, "rm", "-f", dockerContainer).Run()
		rmCancel()
	}
	if srv != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		_ = srv.Shutdown(ctx)
		cancel()
	}
	if cmd != nil && cmd.Process != nil {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
		time.Sleep(200 * time.Millisecond)
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
}

type queuedCandidatePreview struct {
	CandidateID string
	ProjectID   string
	TopicID     string
	RequestedBy int64
	QueuedAt    time.Time
}

type candidatePreviewStatusDTO struct {
	OK                bool     `json:"ok"`
	State             string   `json:"state"` // running | queued | stopped
	Running           bool     `json:"running"`
	Queued            bool     `json:"queued,omitempty"`
	QueuePosition     int      `json:"queuePosition,omitempty"`
	ActiveCandidateID string   `json:"activeCandidateId,omitempty"`
	MaxActivePreviews int      `json:"maxActivePreviews"`
	CandidateID       string   `json:"candidateId"`
	ProjectID         string   `json:"projectId,omitempty"`
	TopicID           string   `json:"topicId,omitempty"`
	FrozenCommitSHA   string   `json:"frozenCommitSha,omitempty"`
	FrozenTreeSHA     string   `json:"frozenTreeSha,omitempty"`
	SnapshotPreserved bool     `json:"snapshotPreserved"`
	DataIsolated      bool     `json:"dataIsolated"`
	HostBridgeAccess  bool     `json:"hostBridgeAccess"` // ALWAYS false
	AuthBootstrapURL  string   `json:"authBootstrapUrl,omitempty"`
	ExternalLaunchURL string   `json:"externalLaunchUrl,omitempty"`
	OriginIsolated    bool     `json:"originIsolated"`
	PreviewBaseURL    string   `json:"previewBaseUrl,omitempty"`
	QuickPaths        []string `json:"quickPaths,omitempty"`
	Command           string   `json:"command,omitempty"`
	PreviewTier       string   `json:"previewTier,omitempty"`
	Preset            string   `json:"preset,omitempty"`
	HealthcheckPath   string   `json:"healthcheckPath,omitempty"`
	Message           string   `json:"message,omitempty"`
	Error             string   `json:"error,omitempty"`
}

var previewDNSLabel = regexp.MustCompile(`^[a-zA-Z0-9]([a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?$`)

func requestOriginFromContext(c *gin.Context) string {
	if c == nil || c.Request == nil || strings.TrimSpace(c.Request.Host) == "" {
		return ""
	}
	scheme := "http"
	if c.Request.TLS != nil || strings.EqualFold(strings.TrimSpace(c.GetHeader("X-Forwarded-Proto")), "https") {
		scheme = "https"
	}
	return scheme + "://" + strings.TrimSpace(c.Request.Host)
}

func canonicalPreviewOrigin(raw string) (scheme, host, port string, ok bool) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return "", "", "", false
	}
	scheme = strings.ToLower(u.Scheme)
	if (scheme != "http" && scheme != "https") || u.Hostname() == "" {
		return "", "", "", false
	}
	host = strings.ToLower(u.Hostname())
	if addr, err := netip.ParseAddr(host); err == nil {
		if addr.Zone() != "" {
			return "", "", "", false
		}
		host = addr.String()
	}
	port, ok = canonicalPreviewPort(scheme, u.Port())
	return scheme, host, port, ok
}

func canonicalPreviewPort(scheme, raw string) (string, bool) {
	if raw == "" {
		return "", true
	}
	n, err := strconv.ParseUint(raw, 10, 16)
	if err != nil || n == 0 {
		return "", false
	}
	if (scheme == "http" && n == 80) || (scheme == "https" && n == 443) {
		return "", true
	}
	return strconv.FormatUint(n, 10), true
}

func previewOriginsMatch(a, b string) bool {
	as, ah, ap, aok := canonicalPreviewOrigin(a)
	bs, bh, bp, bok := canonicalPreviewOrigin(b)
	return aok && bok && as == bs && ah == bh && ap == bp
}

func resolveExternalPreviewOrigin(rawOrigin, candidateID string) (string, bool) {
	origin, valid, _ := resolveExternalPreviewOriginAgainst(rawOrigin, candidateID, "")
	return origin, valid
}

func candidatePreviewHostLabel(candidateID string) string {
	// Hash the original ID so case, punctuation and long common prefixes stay distinct.
	sum := sha256.Sum256([]byte(candidateID))
	return "cand-" + hex.EncodeToString(sum[:16])
}

func parsePreviewExternalOrigin(raw string) (*url.URL, bool) {
	raw = strings.TrimSpace(raw)
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" ||
		u.User != nil || strings.ContainsAny(raw, "?#") || strings.HasSuffix(u.Host, ":") ||
		(u.EscapedPath() != "" && u.EscapedPath() != "/") {
		return nil, false
	}
	if _, ok := canonicalPreviewPort(u.Scheme, u.Port()); !ok {
		return nil, false
	}

	host := u.Hostname()
	if strings.HasPrefix(u.Host, "[") {
		return u, strings.Contains(host, ":") && net.ParseIP(host) != nil
	}
	if base, wildcard := strings.CutPrefix(host, "*."); wildcard {
		if net.ParseIP(base) != nil {
			return nil, false
		}
		host = candidatePreviewHostLabel("") + "." + base
	}
	if len(host) > 253 {
		return nil, false
	}
	for _, part := range strings.Split(host, ".") {
		if !previewDNSLabel.MatchString(part) {
			return nil, false
		}
	}
	return u, true
}

func parseWildcardPreviewBase(rawOrigin string) (scheme, baseDomain, port string, ok bool) {
	if !strings.Contains(rawOrigin, "://*.") {
		return "", "", "", false
	}
	u, valid := parsePreviewExternalOrigin(rawOrigin)
	if !valid || !strings.HasPrefix(u.Host, "*.") {
		return "", "", "", false
	}
	port, ok = canonicalPreviewPort(u.Scheme, u.Port())
	return u.Scheme, strings.ToLower(u.Hostname()[2:]), port, ok
}

func resolveExternalPreviewOriginAgainst(rawOrigin, candidateID, platformOrigin string) (string, bool, bool) {
	u, ok := parsePreviewExternalOrigin(rawOrigin)
	if !ok {
		return "", false, false
	}
	isWildcard := strings.HasPrefix(u.Host, "*.")
	if isWildcard {
		if candidateID == "" {
			return "", false, false
		}
		u.Host = candidatePreviewHostLabel(candidateID) + u.Host[1:]
	}
	resolved := u.Scheme + "://" + u.Host
	isolated := isWildcard
	if platformOrigin != "" {
		isolated = !previewOriginsMatch(resolved, platformOrigin)
	}
	return resolved, true, isolated
}

func formatExternalPreviewLaunchURL(rawOrigin, candidateID, relativePath string) (string, bool) {
	urlStr, valid, _ := formatExternalPreviewLaunchURLAgainst(rawOrigin, candidateID, relativePath, "")
	return urlStr, valid
}

func formatExternalPreviewLaunchURLAgainst(rawOrigin, candidateID, relativePath, platformOrigin string) (string, bool, bool) {
	origin, ok, isolated := resolveExternalPreviewOriginAgainst(rawOrigin, candidateID, platformOrigin)
	if ok && strings.Contains(rawOrigin, "://*.") {
		for _, id := range []string{url.PathEscape(candidateID), candidateID} {
			prefix := "/app-preview/_cand/" + id
			if strings.HasPrefix(relativePath, prefix+"/") {
				relativePath = relativePath[len(prefix):]
				break
			}
		}
	}
	if !ok || !strings.HasPrefix(relativePath, "/") || strings.HasPrefix(relativePath, "//") {
		return "", false, false
	}
	u, err := url.ParseRequestURI(relativePath)
	if err != nil || strings.HasPrefix(u.Path, "//") || strings.ContainsRune(u.Path, '\\') {
		return "", false, false
	}
	return origin + relativePath, true, isolated
}

type candidatePreviewManager struct {
	mu        sync.Mutex
	maxActive int
	rootDir   string
	instances map[string]*candidatePreviewInstance
	queue     []queuedCandidatePreview
	authCodes map[string]*previewAuthCode
	sessions  map[string]*candidatePreviewSession
}

func newCandidatePreviewManager() *candidatePreviewManager {
	maxAct := defaultMaxActiveCandidatePreviews
	if env := strings.TrimSpace(os.Getenv("WEBUDDY_MAX_ACTIVE_PREVIEWS")); env != "" {
		if n, err := strconv.Atoi(env); err == nil && n > 0 {
			maxAct = n
		}
	}
	return &candidatePreviewManager{
		maxActive: maxAct,
		instances: map[string]*candidatePreviewInstance{},
		authCodes: map[string]*previewAuthCode{},
		sessions:  map[string]*candidatePreviewSession{},
	}
}

var defaultCandidatePreviewMgr = newCandidatePreviewManager()

func (m *candidatePreviewManager) storageRoot() string {
	if strings.TrimSpace(m.rootDir) != "" {
		return m.rootDir
	}
	if env := strings.TrimSpace(os.Getenv("WEBUDDY_CANDIDATE_PREVIEW_DIR")); env != "" {
		return env
	}
	return filepath.Join(os.TempDir(), "webuddy-candidate-previews")
}

func (m *candidatePreviewManager) activeCountLocked(excludeCandidateID string) (int, string) {
	count := 0
	firstActive := ""
	for cid, inst := range m.instances {
		if cid == excludeCandidateID {
			continue
		}
		if inst != nil && inst.isAlive() {
			count++
			if firstActive == "" {
				firstActive = cid
			}
		}
	}
	return count, firstActive
}

func (m *candidatePreviewManager) queuePositionLocked(candidateID string) int {
	for i, q := range m.queue {
		if q.CandidateID == candidateID {
			return i + 1
		}
	}
	return 0
}

func (m *candidatePreviewManager) removeFromQueueLocked(candidateID string) {
	out := m.queue[:0]
	for _, q := range m.queue {
		if q.CandidateID != candidateID {
			out = append(out, q)
		}
	}
	m.queue = out
}

func (m *candidatePreviewManager) mintOneTimeAuthCodeLocked(userID int64, userName, candidateID, projectID, topicID, entryPath string) string {
	now := time.Now()
	// Opportunistically prune expired codes.
	for k, c := range m.authCodes {
		if c.Used || c.ExpiresAt.Before(now) {
			delete(m.authCodes, k)
		}
	}
	code := randomPreviewOpaqueToken(24)
	ep := strings.TrimSpace(entryPath)
	if ep == "" || !strings.HasPrefix(ep, "/") || strings.HasPrefix(ep, "//") {
		ep = "/"
	}
	m.authCodes[code] = &previewAuthCode{
		Code:        code,
		UserID:      userID,
		UserName:    userName,
		CandidateID: candidateID,
		ProjectID:   projectID,
		TopicID:     topicID,
		EntryPath:   ep,
		ExpiresAt:   now.Add(previewAuthCodeTTL),
	}
	return code
}

func (m *candidatePreviewManager) consumeAuthCode(candidateID, code string) (*candidatePreviewSession, string, error) {
	code = strings.TrimSpace(code)
	if code == "" {
		return nil, "", fmt.Errorf("缺少一次性体验授权码")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	ac, ok := m.authCodes[code]
	if !ok {
		return nil, "", fmt.Errorf("体验授权码无效或已过期，请重新点击「立即体验」")
	}
	if ac.Used {
		delete(m.authCodes, code)
		return nil, "", fmt.Errorf("体验授权码已使用（一次性授权不可重复使用）")
	}
	if time.Now().After(ac.ExpiresAt) {
		delete(m.authCodes, code)
		return nil, "", fmt.Errorf("体验授权码已过期，请重新点击「立即体验」")
	}
	if ac.CandidateID != candidateID {
		return nil, "", fmt.Errorf("体验授权码与目标候选版本不匹配")
	}
	// Atomically consume single-use code!
	ac.Used = true
	delete(m.authCodes, code)

	sid := randomPreviewOpaqueToken(24)
	sess := &candidatePreviewSession{
		SessionID:       sid,
		UserID:          ac.UserID,
		UserName:        ac.UserName,
		CandidateID:     ac.CandidateID,
		ProjectID:       ac.ProjectID,
		TopicID:         ac.TopicID,
		ExpiresAt:       time.Now().Add(previewSessionTTL),
		upstreamCookies: map[string]*http.Cookie{},
	}
	m.sessions[sid] = sess
	return sess, ac.EntryPath, nil
}

func (m *candidatePreviewManager) lookupSession(candidateID, sid string) (*candidatePreviewSession, bool) {
	sid = strings.TrimSpace(sid)
	if sid == "" {
		return nil, false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	sess, ok := m.sessions[sid]
	if !ok || sess == nil || sess.revoked {
		return nil, false
	}
	if sess.CandidateID != candidateID || time.Now().After(sess.ExpiresAt) {
		if time.Now().After(sess.ExpiresAt) {
			delete(m.sessions, sid)
		}
		return nil, false
	}
	// Slide short-lived expiry while actively operated.
	sess.ExpiresAt = time.Now().Add(previewSessionTTL)
	return sess, true
}

func (m *candidatePreviewManager) lookupSessionByID(sid string) (*candidatePreviewSession, string) {
	sid = strings.TrimSpace(sid)
	if sid == "" {
		return nil, "missing"
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	sess, ok := m.sessions[sid]
	if !ok || sess == nil {
		return nil, "missing"
	}
	if sess.revoked || sess.revokedPathSession {
		return nil, "revoked"
	}
	if time.Now().After(sess.ExpiresAt) {
		delete(m.sessions, sid)
		return nil, "expired"
	}
	// Slide short-lived expiry while actively operated.
	sess.ExpiresAt = time.Now().Add(previewSessionTTL)
	return sess, ""
}

func (m *candidatePreviewManager) resetUserCandidate(candidateID string, userID int64, revokeSession bool) (int, string, error) {
	m.mu.Lock()
	inst := m.instances[candidateID]
	var matched []*candidatePreviewSession
	for _, s := range m.sessions {
		if s.CandidateID == candidateID && s.UserID == userID {
			s.revokedPathSession = true
			if revokeSession {
				s.revoked = true
			}
			matched = append(matched, s)
		}
	}
	m.mu.Unlock()

	if inst == nil {
		return 0, "", fmt.Errorf("候选预览实例不存在: %s", candidateID)
	}
	totalResets := 0
	for _, s := range matched {
		totalResets = s.resetCookies()
	}
	// Recreate ONLY this user's isolated state directory under this candidate's DataRootDir.
	userDir := filepath.Join(inst.DataRootDir, "users", fmt.Sprintf("u_%d", userID))
	_ = os.RemoveAll(userDir)
	_ = os.MkdirAll(userDir, 0o755)
	return totalResets, userDir, nil
}

// RegisterTestCandidateUpstream attaches an isolated upstream HTTP server directly
// to a candidate preview slot (used for automated tests and isolated external deployments).
func (m *candidatePreviewManager) RegisterTestCandidateUpstream(candidateID, projectID, topicID, upstreamURL string, upstreamHTTPS bool, quickPaths []string) *candidatePreviewInstance {
	m.mu.Lock()
	defer m.mu.Unlock()
	root := m.storageRoot()
	snapDir := filepath.Join(root, "snapshots", safeTakeoverFilename(candidateID))
	dataDir := filepath.Join(root, "data", safeTakeoverFilename(candidateID))
	_ = os.MkdirAll(snapDir, 0o755)
	_ = os.MkdirAll(dataDir, 0o755)
	if len(quickPaths) == 0 {
		quickPaths = []string{"/"}
	}
	inst := &candidatePreviewInstance{
		CandidateID:      candidateID,
		ProjectID:        projectID,
		TopicID:          topicID,
		SnapshotDir:      snapDir,
		DataRootDir:      dataDir,
		UpstreamURL:      strings.TrimRight(upstreamURL, "/"),
		UpstreamHTTPS:    upstreamHTTPS,
		QuickPaths:       quickPaths,
		StartedAt:        time.Now(),
		active:           true,
		externalUpstream: true,
	}
	inst.touch()
	m.instances[candidateID] = inst
	m.removeFromQueueLocked(candidateID)
	return inst
}

type candidatePreviewLaunchInput struct {
	ProjectID           string   `json:"projectId"`
	TopicID             string   `json:"topicId"`
	EntryPath           string   `json:"entryPath"`
	FrozenCommitSHA     string   `json:"frozenCommitSha"`
	FrozenTreeSHA       string   `json:"frozenTreeSha"`
	UpstreamURL         string   `json:"upstreamUrl,omitempty"`       // optional isolated deployment URL (loopback only)
	UpstreamHTTPS       bool     `json:"upstreamHttps,omitempty"`     // true when upstream uses COOKIE_SECURE=1 / HTTPS Origin
	ResetUpstreamPath   string   `json:"resetUpstreamPath,omitempty"` // optional upstream per-user reset endpoint
	QuickPaths          []string `json:"quickPaths,omitempty"`
	SnapshotArchivePath string   `json:"-"` // authoritative WorkItem Candidate snapshot tar.gz path
	SourceRepoPath      string   `json:"-"` // authoritative WorkItem/Candidate repository local path
	PolicyPreviewTier   string   `json:"-"` // optional WorkItem.Policy.PreviewTier
}

func isSafeLoopbackUpstreamURL(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return false
	}
	h := strings.ToLower(u.Hostname())
	return h == "127.0.0.1" || h == "localhost" || h == "::1"
}

func stripPreviewSecretEnv(environ []string) []string {
	var cleanEnv []string
	for _, kv := range environ {
		k := kv
		if idx := strings.IndexByte(kv, '='); idx > 0 {
			k = strings.ToUpper(kv[:idx])
		}
		if strings.Contains(k, "API_KEY") || strings.Contains(k, "TOKEN") || strings.Contains(k, "SECRET") || strings.Contains(k, "PASSWORD") ||
			strings.Contains(k, "DSN") || strings.Contains(k, "DATABASE_URL") || strings.Contains(k, "ENCRYPT_KEY") || strings.Contains(k, "MYSQL_PWD") {
			continue
		}
		cleanEnv = append(cleanEnv, kv)
	}
	return slices.Clip(cleanEnv)
}

func resolveSnapshotADEContract(snapDir, sourceRepoPath, policyTier string) (preview.ADEContract, string, string, error) {
	tierPref := strings.ToLower(strings.TrimSpace(policyTier))
	if tierPref == "static" {
		staticDir := "."
		if st, err := os.Stat(filepath.Join(snapDir, "public")); err == nil && st.IsDir() {
			staticDir = "public"
		}
		c := preview.ADEContract{
			Version: preview.ADEContractSchemaVersion,
			Preview: preview.ADEPreviewSpec{
				Runtime:    "static",
				StaticDir:  staticDir,
				Entry:      "index.html",
				QuickPaths: detectPreviewQuickPaths(snapDir),
			},
			Healthcheck: preview.ADEHealthcheckSpec{Path: "/", TimeoutSec: 30, ExpectStatus: []int{200, 302}},
		}
		return c, "static", "static_html", nil
	}

	contract, found, err := preview.LoadADEContract(snapDir)
	if err != nil {
		// Fail closed on invalid, symlink-escaped, or unsafe .webuddy/ade.yaml.
		return preview.ADEContract{}, "", "", err
	}
	if found {
		return contract, "l1_contract", "ade_yaml", nil
	}
	if strings.TrimSpace(sourceRepoPath) != "" {
		repoContract, repoFound, repoErr := preview.LoadADEContract(sourceRepoPath)
		if repoErr != nil {
			return preview.ADEContract{}, "", "", repoErr
		}
		if repoFound {
			return repoContract, "l1_contract", "ade_yaml", nil
		}
	}
	if tierPref == "l1_contract" {
		return preview.ADEContract{}, "", "", fmt.Errorf("工作项策略要求 L1 契约预览，但快照中未找到 %s", preview.ADEContractRelPath)
	}

	l2Contract, match, l2Err := preview.DetectADEContractPreset(snapDir)
	if l2Err == nil {
		tier := "l2_preset"
		if match.Preset == "static_html" {
			tier = "static"
		}
		return l2Contract, tier, match.Preset, nil
	}

	// Safe static fallback for arbitrary non-empty static directories without index.html.
	staticDir := "."
	if st, err := os.Stat(filepath.Join(snapDir, "public")); err == nil && st.IsDir() {
		staticDir = "public"
	}
	fallback := preview.ADEContract{
		Version: preview.ADEContractSchemaVersion,
		Preview: preview.ADEPreviewSpec{
			Runtime:    "static",
			StaticDir:  staticDir,
			Entry:      "index.html",
			QuickPaths: detectPreviewQuickPaths(snapDir),
		},
	}
	return fallback, "static", "static_html", nil
}

func resolveSafeStaticDirInSnapshot(snapDir, staticRel string) (string, error) {
	absSnap, err := filepath.Abs(snapDir)
	if err != nil {
		return "", err
	}
	snapInfo, err := os.Lstat(absSnap)
	if err != nil || snapInfo.Mode()&os.ModeSymlink != 0 || !snapInfo.IsDir() {
		return "", fmt.Errorf("冻结快照根目录必须为真实目录")
	}
	evalSnap, err := filepath.EvalSymlinks(absSnap)
	if err != nil {
		return "", err
	}
	rel := strings.TrimSpace(staticRel)
	if rel == "" || rel == "." {
		return evalSnap, nil
	}
	target := filepath.Join(absSnap, filepath.FromSlash(rel))
	info, err := os.Lstat(target)
	if err != nil {
		return "", fmt.Errorf("静态目录 %q 不存在: %w", rel, err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return "", fmt.Errorf("静态目录 %q 必须为真实目录，禁止符号链接", rel)
	}
	evalTarget, err := filepath.EvalSymlinks(target)
	if err != nil {
		return "", err
	}
	relCheck, rErr := filepath.Rel(evalSnap, evalTarget)
	if rErr != nil || relCheck == ".." || strings.HasPrefix(relCheck, ".."+string(filepath.Separator)) || filepath.IsAbs(relCheck) {
		return "", fmt.Errorf("静态目录 %q 路径逃逸出快照根目录", rel)
	}
	return evalTarget, nil
}

func runContractHealthcheck(port int, hc preview.ADEHealthcheckSpec) bool {
	if strings.TrimSpace(hc.Path) == "" {
		return true
	}
	client := &http.Client{
		Timeout: 1500 * time.Millisecond,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	resp, err := client.Get(fmt.Sprintf("http://127.0.0.1:%d%s", port, hc.Path))
	if err != nil || resp == nil {
		return false
	}
	_ = resp.Body.Close()
	if len(hc.ExpectStatus) == 0 {
		return resp.StatusCode < 500
	}
	return slices.Contains(hc.ExpectStatus, resp.StatusCode)
}

// Older demo seeds used the database itself as the marker. Avoid reseeding
// existing data when switching to the default .ade_seeded marker.
func hasPreviewDatabase(dataDir string) bool {
	entries, err := os.ReadDir(dataDir)
	if err != nil {
		return false
	}
	for _, entry := range entries {
		if entry.Type().IsRegular() && filepath.Ext(entry.Name()) == ".db" {
			return true
		}
	}
	return false
}

func (m *candidatePreviewManager) startIsolatedNodeOrStaticProcess(ctx context.Context, inst *candidatePreviewInstance, sourceRepoPath string) error {
	return m.startIsolatedNodeOrStaticProcessWithTier(ctx, inst, sourceRepoPath, "")
}

const (
	defaultPreviewSeedMarker        = ".ade_seeded"
	defaultPreviewSeedAttemptMarker = ".ade_seed_attempted"
)

func shouldSkipImplicitSeed(dataDir string) bool {
	if _, err := os.Stat(filepath.Join(dataDir, defaultPreviewSeedMarker)); err == nil {
		return true
	}
	// If a previous implicit seed run started but did not succeed, always allow retry
	// even when it left behind a partial *.db file.
	if _, err := os.Stat(filepath.Join(dataDir, defaultPreviewSeedAttemptMarker)); err == nil {
		return false
	}
	return hasPreviewDatabase(dataDir)
}

func (m *candidatePreviewManager) startIsolatedNodeOrStaticProcessWithTier(ctx context.Context, inst *candidatePreviewInstance, sourceRepoPath, policyTier string) error {
	contract, tier, preset, err := resolveSnapshotADEContract(inst.SnapshotDir, sourceRepoPath, policyTier)
	if err != nil {
		return err
	}
	inst.PreviewTier = tier
	inst.Preset = preset
	inst.HealthcheckPath = contract.Healthcheck.Path
	if tier == "l2_preset" && len(contract.Seed.Commands) > 0 && contract.Seed.MarkerFile == "" && shouldSkipImplicitSeed(inst.DataRootDir) {
		contract.Seed.Commands = nil
	}

	// Always reject symlinked node_modules in snapshot before any runtime/cache check
	// (including runtimeDependencyCount == 0 or when WEBUDDY_PREVIEW_CACHE_ROOT is unset).
	snapNM := filepath.Join(inst.SnapshotDir, "node_modules")
	if nmInfo, lErr := os.Lstat(snapNM); lErr == nil && (nmInfo.Mode()&os.ModeSymlink != 0) {
		return fmt.Errorf("冻结快照内存在非法符号链接 node_modules，安全策略拒绝启动隔离预览")
	}

	pkgPath := filepath.Join(inst.SnapshotDir, "package.json")
	_, hasPkg := os.Stat(pkgPath)
	if contract.Preview.Runtime == "node" && hasPkg == nil && shouldUseDockerPreviewRuntime() {
		return m.startIsolatedDockerNodeProcessWithContract(ctx, inst, pkgPath, &contract)
	}

	port, err := allocFreeLocalPort()
	if err != nil {
		return err
	}
	inst.Port = port
	inst.UpstreamURL = fmt.Sprintf("http://127.0.0.1:%d", port)
	if len(contract.Preview.QuickPaths) > 0 {
		inst.QuickPaths = append([]string(nil), contract.Preview.QuickPaths...)
	} else if contract.Preview.Runtime == "static" {
		inst.QuickPaths = preview.DiscoverStaticQuickPathsInDir(inst.SnapshotDir, contract.Preview.StaticDir)
	} else {
		inst.QuickPaths = detectPreviewQuickPaths(inst.SnapshotDir)
	}

	cleanEnv := stripPreviewSecretEnv(os.Environ())
	publicScheme := "http"
	cookieSecure := "0"
	if inst.UpstreamHTTPS {
		publicScheme = "https"
		cookieSecure = "1"
	}
	mergeContractEnv := func(base []string) []string {
		out := append([]string(nil), base...)
		if len(contract.Preview.Env) > 0 {
			keys := make([]string, 0, len(contract.Preview.Env))
			for k := range contract.Preview.Env {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, k := range keys {
				out = append(out, k+"="+contract.Preview.Env[k])
			}
		}
		return out
	}

	// Prepare Node dependencies if package.json exists and either runtime is node or build commands exist.
	if hasPkg == nil && (contract.Preview.Runtime == "node" || len(contract.Build.Commands) > 0) {
		if strings.TrimSpace(os.Getenv("WEBUDDY_PREVIEW_CACHE_ROOT")) != "" {
			pkg, pErr := parsePreviewPackageJSON(pkgPath)
			if pErr != nil {
				return pErr
			}
			hostTarget, tErr := detectHostNodeRuntimeTarget(ctx)
			if tErr != nil {
				return tErr
			}
			if err := validatePreviewNodeEngines(pkg.Engines["node"], hostTarget); err != nil {
				return err
			}
			if pkg.runtimeDependencyCount() > 0 {
				if _, existsErr := os.Lstat(snapNM); existsErr == nil {
					return fmt.Errorf("冻结快照内已存在 node_modules，拒绝在启用管理员只读依赖缓存时混用工作区/快照自带依赖")
				}
				expectedKey, kErr := computeSnapshotDepCacheKey(inst.SnapshotDir, hostTarget)
				if kErr != nil {
					return kErr
				}
				verifiedNM, cErr := resolveConfiguredAdminDepCache(inst.SnapshotDir, expectedKey, false)
				if cErr != nil {
					return cErr
				}
				if sErr := os.Symlink(verifiedNM, snapNM); sErr != nil {
					return fmt.Errorf("挂载管理员只读依赖缓存失败: %w", sErr)
				}
			}
		} else if contract.Preview.Runtime == "node" {
			// Reuse prebuilt node_modules via read-only symlink when snapshot has no node_modules yet.
			if _, nmErr := os.Stat(snapNM); nmErr != nil {
				nmCandidates := []string{}
				if strings.TrimSpace(sourceRepoPath) != "" {
					nmCandidates = append(nmCandidates, filepath.Join(sourceRepoPath, "node_modules"))
				}
				if envNM := strings.TrimSpace(os.Getenv("WEBUDDY_PREVIEW_NODE_MODULES_DIR")); envNM != "" {
					nmCandidates = append(nmCandidates, envNM, filepath.Join(envNM, "node_modules"))
				}
				for _, srcNM := range nmCandidates {
					if st, sErr := os.Stat(srcNM); sErr == nil && st.IsDir() {
						_ = os.Symlink(srcNM, snapNM)
						break
					}
				}
			}
			if _, nmErr := os.Stat(snapNM); nmErr != nil {
				inst.appendLog("正在安装隔离预览依赖...")
				icCtx, icCancel := context.WithTimeout(ctx, 2*time.Minute)
				ic := exec.CommandContext(icCtx, "npm", "install", "--omit=dev", "--ignore-scripts", "--no-audit", "--no-fund")
				ic.Dir = inst.SnapshotDir
				ic.Env = cleanEnv
				out, iErr := ic.CombinedOutput()
				icCancel()
				if iErr != nil {
					tail := strings.TrimSpace(string(out))
					if len(tail) > 400 {
						tail = tail[len(tail)-400:]
					}
					return fmt.Errorf("隔离预览依赖安装失败: %v (%s)", iErr, tail)
				}
			}
		}
	}

	// Execute L1/L2 build commands when declared (with stripped env and bounded timeout).
	if len(contract.Build.Commands) > 0 {
		buildTimeout := time.Duration(contract.Build.TimeoutSec) * time.Second
		if buildTimeout <= 0 {
			buildTimeout = 120 * time.Second
		}
		for _, buildCmdStr := range contract.Build.Commands {
			argv, pErr := preview.ParseCommandArgv(buildCmdStr)
			if pErr != nil {
				return fmt.Errorf("构建命令非法 (%s): %w", buildCmdStr, pErr)
			}
			inst.appendLog("正在执行预览构建命令: " + buildCmdStr)
			bCtx, bCancel := context.WithTimeout(ctx, buildTimeout)
			bCmd := exec.CommandContext(bCtx, argv[0], argv[1:]...)
			bCmd.Dir = inst.SnapshotDir
			bCmd.Env = append(mergeContractEnv(cleanEnv), "DATA_DIR="+inst.DataRootDir, "CI=true")
			bOut, bErr := bCmd.CombinedOutput()
			bCancel()
			if bErr != nil {
				tail := strings.TrimSpace(string(bOut))
				if len(tail) > 400 {
					tail = tail[len(tail)-400:]
				}
				return fmt.Errorf("预览构建命令 %q 失败: %v (%s)", buildCmdStr, bErr, tail)
			}
		}
	}

	// Execute L1/L2 seed commands when marker file is absent in isolated DATA_DIR.
	if len(contract.Seed.Commands) > 0 {
		markerRel := contract.Seed.MarkerFile
		if markerRel == "" {
			markerRel = defaultPreviewSeedMarker
		}
		markerPath := filepath.Join(inst.DataRootDir, filepath.FromSlash(markerRel))
		attemptPath := filepath.Join(inst.DataRootDir, defaultPreviewSeedAttemptMarker)
		if _, dbErr := os.Stat(markerPath); dbErr != nil {
			if contract.Seed.MarkerFile == "" {
				_ = os.WriteFile(attemptPath, []byte("pending\n"), 0o644)
			}
			allSeedOK := true
			for _, seedCmdStr := range contract.Seed.Commands {
				argv, pErr := preview.ParseCommandArgv(seedCmdStr)
				if pErr != nil {
					return fmt.Errorf("初始化命令非法 (%s): %w", seedCmdStr, pErr)
				}
				inst.appendLog("正在为隔离预览初始化测试数据 (" + seedCmdStr + ")...")
				seedCtx, seedCancel := context.WithTimeout(ctx, 30*time.Second)
				seedCmd := exec.CommandContext(seedCtx, argv[0], argv[1:]...)
				seedCmd.Dir = inst.SnapshotDir
				seedCmd.Env = append(mergeContractEnv(cleanEnv), "DATA_DIR="+inst.DataRootDir)
				seedOut, runErr := seedCmd.CombinedOutput()
				seedCancel()
				if runErr != nil {
					allSeedOK = false
					inst.appendLog(fmt.Sprintf("%s 初始化警告: %v (%s)", seedCmdStr, runErr, strings.TrimSpace(string(seedOut))))
				} else {
					inst.appendLog("隔离预览测试数据初始化完成")
				}
			}
			if allSeedOK && contract.Seed.MarkerFile == "" {
				_ = os.WriteFile(markerPath, []byte("ok\n"), 0o644)
				_ = os.Remove(attemptPath)
			}
		}
	}

	if contract.Preview.Runtime == "static" {
		staticRoot, sErr := resolveSafeStaticDirInSnapshot(inst.SnapshotDir, contract.Preview.StaticDir)
		if sErr != nil {
			return sErr
		}
		inst.Command = fmt.Sprintf("static-%s (%s)", tier, filepath.Base(staticRoot))
		fileHandler := http.FileServer(http.Dir(staticRoot))
		if entry := strings.TrimSpace(contract.Preview.Entry); entry != "" && !strings.HasPrefix(entry, "/") && entry != "index.html" {
			entryClean := filepath.ToSlash(filepath.Clean(entry))
			orig := fileHandler
			fileHandler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/" {
					r2 := r.Clone(r.Context())
					r2.URL.Path = "/" + entryClean
					orig.ServeHTTP(w, r2)
					return
				}
				orig.ServeHTTP(w, r)
			})
		}
		srv := &http.Server{
			Addr:    fmt.Sprintf("127.0.0.1:%d", port),
			Handler: fileHandler,
		}
		inst.staticSrv = srv
		go func() {
			if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
				inst.mu.Lock()
				inst.exited = true
				inst.active = false
				inst.exitErr = err.Error()
				inst.mu.Unlock()
			}
		}()
	} else {
		argv, pErr := preview.ParseCommandArgv(contract.Preview.Command)
		if pErr != nil {
			return fmt.Errorf("预览启动命令非法 (%s): %w", contract.Preview.Command, pErr)
		}
		inst.Command = strings.Join(argv, " ")
		cmd := exec.Command(argv[0], argv[1:]...)
		cmd.Dir = inst.SnapshotDir
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		// Crucial isolation invariants:
		//   - DATA_DIR points to this candidate's isolated scratch directory (NEVER source repo data!)
		//   - PUBLIC_URL is a valid origin URL (parseOriginUrl in server/security.js)
		//   - COOKIE_SECURE aligns with X-Forwarded-Proto forwarded by proxy
		//   - cleanEnv has already stripped secrets and slices.Clip'd
		envList := mergeContractEnv(cleanEnv)
		if _, hasNodeEnv := contract.Preview.Env["NODE_ENV"]; !hasNodeEnv {
			envList = append(envList, "NODE_ENV=development")
		}
		cmd.Env = append(envList,
			fmt.Sprintf("PORT=%d", port),
			"HOST=127.0.0.1",
			"DATA_DIR="+inst.DataRootDir,
			"COOKIE_SECURE="+cookieSecure,
			fmt.Sprintf("PUBLIC_URL=%s://127.0.0.1:%d", publicScheme, port),
			"SESSION_SECRET=webuddy-cand-"+safeTakeoverFilename(inst.CandidateID),
		)

		stdout, _ := cmd.StdoutPipe()
		stderr, _ := cmd.StderrPipe()
		if err := cmd.Start(); err != nil {
			return fmt.Errorf("启动候选隔离预览失败: %w", err)
		}
		inst.cmd = cmd
		scanPipe := func(r io.Reader) {
			if r == nil {
				return
			}
			sc := bufio.NewScanner(r)
			for sc.Scan() {
				inst.appendLog(sc.Text())
			}
		}
		go scanPipe(stdout)
		go scanPipe(stderr)
		go func() {
			waitErr := cmd.Wait()
			inst.mu.Lock()
			inst.exited = true
			inst.active = false
			if waitErr != nil {
				inst.exitErr = waitErr.Error()
			}
			inst.mu.Unlock()
		}()
	}

	hcTimeout := 30 * time.Second
	if contract.Healthcheck.TimeoutSec > 0 {
		hcTimeout = time.Duration(contract.Healthcheck.TimeoutSec) * time.Second
	}
	deadline := time.Now().Add(hcTimeout)
	for time.Now().Before(deadline) {
		conn, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), 200*time.Millisecond)
		if err == nil {
			_ = conn.Close()
			if runContractHealthcheck(port, contract.Healthcheck) {
				inst.mu.Lock()
				inst.active = true
				inst.exited = false
				inst.mu.Unlock()
				inst.touch()
				return nil
			}
		}
		inst.mu.Lock()
		exited := inst.exited
		exitErr := inst.exitErr
		inst.mu.Unlock()
		if exited {
			return fmt.Errorf("隔离预览进程提前退出 (%s): %s", exitErr, strings.Join(inst.snapshotLogs(), " | "))
		}
		time.Sleep(250 * time.Millisecond)
	}
	inst.stopProcessPreserveSnapshot()
	return fmt.Errorf("隔离预览服务 %.0f 秒内未就绪", hcTimeout.Seconds())
}

func (d *deps) resolveCandidatePreviewAuthority(cid string) (authoritativePID string, wi *domain.WorkItem, cand *domain.Candidate) {
	cid = strings.TrimSpace(cid)
	if cid == "" {
		return "", nil, nil
	}
	if d != nil && d.repo != nil && d.repo.WorkItemsRepo != nil {
		if cRow, found, err := d.repo.WorkItemsRepo.GetCandidateByID(cid); err == nil && found {
			if wRow, wFound, wErr := d.repo.WorkItemsRepo.GetWorkItem(cRow.WorkItemID); wErr == nil && wFound {
				return strings.TrimSpace(wRow.ProjectID), &wRow, &cRow
			}
		}
	}
	m := defaultCandidatePreviewMgr
	m.mu.Lock()
	if inst := m.instances[cid]; inst != nil && strings.TrimSpace(inst.ProjectID) != "" {
		authoritativePID = strings.TrimSpace(inst.ProjectID)
	} else {
		for _, q := range m.queue {
			if q.CandidateID == cid && strings.TrimSpace(q.ProjectID) != "" {
				authoritativePID = strings.TrimSpace(q.ProjectID)
				break
			}
		}
	}
	m.mu.Unlock()
	if authoritativePID != "" {
		return authoritativePID, nil, nil
	}
	return defaultTakeoverStore.projectForCandidate(cid), nil, nil
}

func (h *webuddyEnvHandlers) authorizeCandidatePreviewAccess(c *gin.Context, cid, reqPID string, requireWrite bool) (string, *domain.WorkItem, *domain.Candidate, bool) {
	authPID, wi, cand := h.resolveCandidatePreviewAuthority(cid)
	reqPID = strings.TrimSpace(reqPID)
	effectivePID := reqPID
	if authPID != "" {
		if reqPID != "" && reqPID != authPID {
			if authRequired() {
				c.JSON(http.StatusForbidden, gin.H{"error": "projectId 与候选版本所属项目不匹配"})
				return "", nil, nil, false
			}
		}
		effectivePID = authPID
	}
	if authRequired() {
		if effectivePID == "" {
			c.JSON(http.StatusForbidden, gin.H{"error": "projectId is required"})
			return "", nil, nil, false
		}
		if requireWrite {
			if !h.requireProjectWriter(c, effectivePID) {
				return "", nil, nil, false
			}
		} else {
			if !h.requireProjectReader(c, effectivePID) {
				return "", nil, nil, false
			}
		}
	}
	return effectivePID, wi, cand, true
}

// GET /api/webuddy/preview/candidates/:candidateId/status
func (h *webuddyEnvHandlers) candidatePreviewStatus(c *gin.Context) {
	cid := strings.TrimSpace(c.Param("candidateId"))
	reqPID := strings.TrimSpace(c.Query("projectId"))
	if authRequired() {
		if _, ok := h.requestUser(c.Request, true); !ok {
			c.JSON(http.StatusUnauthorized, gin.H{"error": "请先登录"})
			return
		}
	}
	pid, _, _, ok := h.authorizeCandidatePreviewAccess(c, cid, reqPID, false)
	if !ok {
		return
	}
	c.JSON(http.StatusOK, buildCandidatePreviewStatusDTOForOrigin(cid, pid, requestOriginFromContext(c)))
}

func buildCandidatePreviewStatusDTO(cid, pid string) candidatePreviewStatusDTO {
	return buildCandidatePreviewStatusDTOForOrigin(cid, pid, "")
}

func buildCandidatePreviewStatusDTOForOrigin(cid, pid, platformOrigin string) candidatePreviewStatusDTO {
	m := defaultCandidatePreviewMgr
	m.mu.Lock()
	inst := m.instances[cid]
	qPos := m.queuePositionLocked(cid)
	_, activeCID := m.activeCountLocked("")
	maxAct := m.maxActive
	m.mu.Unlock()

	_, _, isolated := resolveExternalPreviewOriginAgainst(os.Getenv("WEBUDDY_PREVIEW_EXTERNAL_ORIGIN"), cid, platformOrigin)
	dto := candidatePreviewStatusDTO{
		OriginIsolated:    isolated,
		OK:                true,
		State:             "stopped",
		Running:           false,
		Queued:            qPos > 0,
		QueuePosition:     qPos,
		ActiveCandidateID: activeCID,
		MaxActivePreviews: maxAct,
		CandidateID:       cid,
		ProjectID:         pid,
		DataIsolated:      true,
		HostBridgeAccess:  false,
		PreviewBaseURL:    fmt.Sprintf("/app-preview/_cand/%s/", url.PathEscape(cid)),
	}
	if inst != nil {
		dto.ProjectID = firstNonEmpty(inst.ProjectID, pid)
		dto.TopicID = inst.TopicID
		dto.FrozenCommitSHA = inst.FrozenCommitSHA
		dto.FrozenTreeSHA = inst.FrozenTreeSHA
		dto.QuickPaths = inst.QuickPaths
		dto.Command = inst.Command
		dto.PreviewTier = inst.PreviewTier
		dto.Preset = inst.Preset
		dto.HealthcheckPath = inst.HealthcheckPath
		if inst.SnapshotDir != "" {
			if _, err := os.Stat(inst.SnapshotDir); err == nil {
				dto.SnapshotPreserved = true
			}
		}
		if inst.isAlive() {
			dto.State = "running"
			dto.Running = true
		} else if qPos > 0 {
			dto.State = "queued"
		}
	} else if qPos > 0 {
		dto.State = "queued"
	}
	return dto
}

// POST /api/webuddy/preview/candidates/:candidateId/launch
// Starts (or queues under 1-active-preview 16GB limit without killing an active preview)
// an isolated per-candidate app preview and issues a short-lived single-use auth code
// bound strictly to (userId, candidateId).
func (h *webuddyEnvHandlers) candidatePreviewLaunch(c *gin.Context) {
	cid := strings.TrimSpace(c.Param("candidateId"))
	if cid == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "candidateId is required"})
		return
	}
	var userID int64
	userName := "preview-user"
	if u, ok := h.requestUser(c.Request, true); ok && u != nil {
		userID = u.ID
		userName = firstNonEmpty(strings.TrimSpace(u.ChineseName), strings.TrimSpace(u.LoginName))
	} else if authRequired() {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "请先登录 Webuddy 后再体验候选预览"})
		return
	}

	var in candidatePreviewLaunchInput
	_ = c.ShouldBindJSON(&in)
	pid, wi, cand, ok := h.authorizeCandidatePreviewAccess(c, cid, strings.TrimSpace(in.ProjectID), false)
	if !ok {
		return
	}
	if wi != nil && cand != nil {
		in.UpstreamURL = ""
		in.ResetUpstreamPath = ""
		in.ProjectID = wi.ProjectID
		in.TopicID = wi.ID
		in.FrozenCommitSHA = cand.CommitSHA
		in.FrozenTreeSHA = cand.TreeSHA
		in.SnapshotArchivePath = resolveCandidateSnapshotPath(*cand)
		in.PolicyPreviewTier = wi.Policy.PreviewTier
		if repoID := nonEmptyStr(cand.RepositoryID, wi.RepositoryID); repoID != "" && h.repo != nil {
			if rp, rok := h.repo.Repository(repoID); rok {
				if lp := strings.TrimSpace(rp.LocalPath); lp != "" {
					in.SourceRepoPath = lp
				} else {
					in.SourceRepoPath = strings.TrimSpace(h.effectiveKBRepoPath(c.Request.Context(), rp, 0, false, false))
				}
			}
		}
	} else {
		in.ProjectID = pid
	}
	h.launchCandidatePreviewWithInput(c, cid, userID, userName, in)
}

func (d *deps) launchCandidatePreviewWithInput(c *gin.Context, cid string, userID int64, userName string, in candidatePreviewLaunchInput) {
	pid := strings.TrimSpace(in.ProjectID)

	m := defaultCandidatePreviewMgr
	m.mu.Lock()
	existing := m.instances[cid]
	if existing != nil && existing.isAlive() {
		existing.touch()
		code := m.mintOneTimeAuthCodeLocked(userID, userName, cid, existing.ProjectID, existing.TopicID, in.EntryPath)
		m.mu.Unlock()
		c.JSON(http.StatusOK, buildCandidatePreviewLaunchDTOForOrigin(existing, m.maxActive, code, "已签发一次性候选体验授权（绑定本人与当前版本）", requestOriginFromContext(c)))
		return
	}

	// Enforce 1-active-preview resource cap (16GB device): NEVER kill an actively operated preview!
	activeCount, activeCID := m.activeCountLocked(cid)
	if activeCount >= m.maxActive {
		qPos := m.queuePositionLocked(cid)
		if qPos == 0 {
			m.queue = append(m.queue, queuedCandidatePreview{
				CandidateID: cid,
				ProjectID:   pid,
				TopicID:     strings.TrimSpace(in.TopicID),
				RequestedBy: userID,
				QueuedAt:    time.Now().UTC(),
			})
			qPos = len(m.queue)
		}
		maxAct := m.maxActive
		m.mu.Unlock()
		c.JSON(http.StatusAccepted, candidatePreviewStatusDTO{
			OK:                true,
			State:             "queued",
			Running:           false,
			Queued:            true,
			QueuePosition:     qPos,
			ActiveCandidateID: activeCID,
			MaxActivePreviews: maxAct,
			CandidateID:       cid,
			ProjectID:         pid,
			TopicID:           strings.TrimSpace(in.TopicID),
			SnapshotPreserved: true,
			DataIsolated:      true,
			HostBridgeAccess:  false,
			Message:           fmt.Sprintf("当前已有正在操作的预览实例（%s），已加入排队第 %d 位，不会终止正在操作的预览", activeCID, qPos),
		})
		return
	}
	m.mu.Unlock()

	// Prepare isolated per-candidate snapshot directory & isolated DATA_DIR.
	root := m.storageRoot()
	snapDir := filepath.Join(root, "snapshots", safeTakeoverFilename(cid))
	dataDir := filepath.Join(root, "data", safeTakeoverFilename(cid))

	inst := &candidatePreviewInstance{
		CandidateID:       cid,
		ProjectID:         pid,
		TopicID:           strings.TrimSpace(in.TopicID),
		FrozenCommitSHA:   strings.TrimSpace(in.FrozenCommitSHA),
		FrozenTreeSHA:     strings.TrimSpace(in.FrozenTreeSHA),
		SnapshotDir:       snapDir,
		DataRootDir:       dataDir,
		UpstreamHTTPS:     in.UpstreamHTTPS,
		ResetUpstreamPath: strings.TrimSpace(in.ResetUpstreamPath),
		StartedAt:         time.Now(),
	}

	if strings.TrimSpace(in.UpstreamURL) != "" {
		if !isSafeLoopbackUpstreamURL(in.UpstreamURL) {
			c.JSON(http.StatusBadRequest, gin.H{"error": "隔离预览上游仅允许回环测试地址 (127.0.0.1 / localhost)"})
			return
		}
		if err := os.MkdirAll(snapDir, 0o755); err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
			return
		}
		if err := os.MkdirAll(dataDir, 0o755); err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
			return
		}
		inst.UpstreamURL = strings.TrimRight(strings.TrimSpace(in.UpstreamURL), "/")
		inst.externalUpstream = true
		inst.active = true
		inst.QuickPaths = in.QuickPaths
		if len(inst.QuickPaths) == 0 {
			inst.QuickPaths = []string{"/"}
		}
		inst.touch()
	} else {
		sourceRepoPath := strings.TrimSpace(in.SourceRepoPath)
		if sourceRepoPath == "" && pid != "" {
			_, _, sourceRepoPath = d.resolveProjectAndRepoPath(pid)
		}
		topicID := strings.TrimSpace(in.TopicID)
		targetCommit := strings.TrimSpace(in.FrozenCommitSHA)
		targetTree := strings.TrimSpace(in.FrozenTreeSHA)
		snapshotLoaded := false

		// 1. Authoritative WorkItem Candidate SnapshotArchivePath bridge
		if archPath := strings.TrimSpace(in.SnapshotArchivePath); archPath != "" {
			if rawArch, err := os.ReadFile(archPath); err == nil {
				if err := os.MkdirAll(snapDir, 0o755); err != nil {
					c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
					return
				}
				if err := extractPreviewSnapshotTarGz(snapDir, rawArch); err != nil {
					c.JSON(http.StatusInternalServerError, gin.H{"error": fmt.Sprintf("解压候选快照失败: %v", err)})
					return
				}
				snapshotLoaded = true
			}
		}

		// 2. Fallback to uploaded takeover snapshot store
		if !snapshotLoaded {
			if rec, found := defaultTakeoverStore.get(topicID, cid); found && rec != nil {
				targetCommit = firstNonEmpty(targetCommit, strings.TrimSpace(rec.Manifest.FrozenCommitSHA))
				targetTree = firstNonEmpty(targetTree, strings.TrimSpace(rec.Manifest.FrozenTreeSHA))
				if rec.SnapshotArchivePath != "" {
					if rawArch, err := os.ReadFile(rec.SnapshotArchivePath); err == nil {
						if err := os.MkdirAll(snapDir, 0o755); err != nil {
							c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
							return
						}
						if err := extractPreviewSnapshotTarGz(snapDir, rawArch); err != nil {
							c.JSON(http.StatusInternalServerError, gin.H{"error": fmt.Sprintf("解压候选快照失败: %v", err)})
							return
						}
						inst.FrozenCommitSHA = firstNonEmpty(inst.FrozenCommitSHA, rec.Manifest.FrozenCommitSHA)
						inst.FrozenTreeSHA = firstNonEmpty(inst.FrozenTreeSHA, rec.Manifest.FrozenTreeSHA)
						snapshotLoaded = true
					}
				}
			}
		}

		if !snapshotLoaded && (targetCommit == "" || targetTree == "") && topicID != "" && d.repo != nil {
			if entries, err := d.repo.ListCollabEntries(topicID); err == nil {
				for _, e := range entries {
					if e.Kind != domain.CollabEntryKindDeliveryCandidate {
						continue
					}
					var dc domain.DeliveryCandidate
					if json.Unmarshal([]byte(e.MetaJSON), &dc) == nil && (dc.ID == cid || e.ID == cid) {
						targetCommit = firstNonEmpty(targetCommit, strings.TrimSpace(dc.FrozenCommitSHA), strings.TrimSpace(dc.HeadCommit), strings.TrimSpace(dc.CommitOrRef))
						targetTree = firstNonEmpty(targetTree, strings.TrimSpace(dc.FrozenTreeSHA))
					}
				}
			}
		}

		if !snapshotLoaded {
			if resolvedCommit, resolvedTree, ok := checkoutVerifiedCandidateSnapshot(c.Request.Context(), sourceRepoPath, targetCommit, targetTree, snapDir); ok {
				inst.FrozenCommitSHA = firstNonEmpty(inst.FrozenCommitSHA, resolvedCommit)
				inst.FrozenTreeSHA = firstNonEmpty(inst.FrozenTreeSHA, resolvedTree)
				snapshotLoaded = true
			}
		}

		if !snapshotLoaded {
			c.JSON(http.StatusConflict, gin.H{
				"error": "当前候选版本快照尚未同步到服务端，请由执行设备完成冻结上传后再点击立即体验",
			})
			return
		}
		if err := os.MkdirAll(dataDir, 0o755); err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
			return
		}
		if err := m.startIsolatedNodeOrStaticProcessWithTier(c.Request.Context(), inst, sourceRepoPath, in.PolicyPreviewTier); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
	}

	m.mu.Lock()
	// Re-check queue limit atomically before committing active instance.
	if act, actCID := m.activeCountLocked(cid); act >= m.maxActive {
		m.mu.Unlock()
		if !inst.externalUpstream {
			inst.stopProcessPreserveSnapshot()
		}
		c.JSON(http.StatusAccepted, candidatePreviewStatusDTO{
			OK:                true,
			State:             "queued",
			Running:           false,
			Queued:            true,
			QueuePosition:     1,
			ActiveCandidateID: actCID,
			MaxActivePreviews: m.maxActive,
			CandidateID:       cid,
			Message:           fmt.Sprintf("当前已有活跃预览 (%s)，已排队等待", actCID),
		})
		return
	}
	m.instances[cid] = inst
	m.removeFromQueueLocked(cid)
	code := m.mintOneTimeAuthCodeLocked(userID, userName, cid, inst.ProjectID, inst.TopicID, in.EntryPath)
	m.mu.Unlock()

	c.JSON(http.StatusOK, buildCandidatePreviewLaunchDTOForOrigin(inst, m.maxActive, code, "隔离候选预览已启动，已签发短期一次性授权", requestOriginFromContext(c)))
}

func buildCandidatePreviewLaunchDTO(inst *candidatePreviewInstance, maxActive int, code, message string) candidatePreviewStatusDTO {
	return buildCandidatePreviewLaunchDTOForOrigin(inst, maxActive, code, message, "")
}

func buildCandidatePreviewLaunchDTOForOrigin(inst *candidatePreviewInstance, maxActive int, code, message, platformOrigin string) candidatePreviewStatusDTO {
	cid := inst.CandidateID
	authURL := fmt.Sprintf("/app-preview/_cand/%s/_auth?code=%s", url.PathEscape(cid), url.QueryEscape(code))
	externalURL, _, isolated := formatExternalPreviewLaunchURLAgainst(os.Getenv("WEBUDDY_PREVIEW_EXTERNAL_ORIGIN"), cid, authURL, platformOrigin)
	return candidatePreviewStatusDTO{
		OK:                true,
		State:             "running",
		Running:           true,
		ActiveCandidateID: cid,
		MaxActivePreviews: maxActive,
		CandidateID:       cid,
		ProjectID:         inst.ProjectID,
		TopicID:           inst.TopicID,
		FrozenCommitSHA:   inst.FrozenCommitSHA,
		FrozenTreeSHA:     inst.FrozenTreeSHA,
		SnapshotPreserved: true,
		DataIsolated:      true,
		HostBridgeAccess:  false,
		AuthBootstrapURL:  authURL,
		ExternalLaunchURL: externalURL,
		OriginIsolated:    isolated,
		PreviewBaseURL:    fmt.Sprintf("/app-preview/_cand/%s/", url.PathEscape(cid)),
		QuickPaths:        inst.QuickPaths,
		Command:           inst.Command,
		PreviewTier:       inst.PreviewTier,
		Preset:            inst.Preset,
		HealthcheckPath:   inst.HealthcheckPath,
		Message:           message,
	}
}

// POST /api/webuddy/preview/candidates/:candidateId/stop
func (h *webuddyEnvHandlers) candidatePreviewStop(c *gin.Context) {
	cid := strings.TrimSpace(c.Param("candidateId"))
	if authRequired() {
		if _, ok := h.requestUser(c.Request, true); !ok {
			c.JSON(http.StatusUnauthorized, gin.H{"error": "请先登录"})
			return
		}
	}
	if _, _, _, ok := h.authorizeCandidatePreviewAccess(c, cid, strings.TrimSpace(c.Query("projectId")), true); !ok {
		return
	}
	m := defaultCandidatePreviewMgr
	m.mu.Lock()
	inst := m.instances[cid]
	var nextQueued string
	if inst != nil {
		inst.stopProcessPreserveSnapshot()
	}
	if len(m.queue) > 0 {
		nextQueued = m.queue[0].CandidateID
	}
	m.mu.Unlock()
	c.JSON(http.StatusOK, gin.H{
		"ok":                true,
		"candidateId":       cid,
		"stopped":           true,
		"snapshotPreserved": true,
		"nextQueued":        nextQueued,
	})
}

// POST /api/webuddy/preview/candidates/:candidateId/reset
func (h *webuddyEnvHandlers) candidatePreviewReset(c *gin.Context) {
	cid := strings.TrimSpace(c.Param("candidateId"))
	var userID int64
	if u, ok := h.requestUser(c.Request, true); ok && u != nil {
		userID = u.ID
	} else if authRequired() {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "请先登录"})
		return
	}
	if _, _, _, ok := h.authorizeCandidatePreviewAccess(c, cid, strings.TrimSpace(c.Query("projectId")), false); !ok {
		return
	}
	m := defaultCandidatePreviewMgr
	m.mu.Lock()
	inst := m.instances[cid]
	var activeUserSessions []*candidatePreviewSession
	if inst != nil && inst.ResetUpstreamPath != "" {
		for _, s := range m.sessions {
			if s.CandidateID == cid && s.UserID == userID && !s.revoked {
				activeUserSessions = append(activeUserSessions, s)
			}
		}
	}
	m.mu.Unlock()
	if inst != nil && inst.ResetUpstreamPath != "" {
		for _, s := range activeUserSessions {
			h.forwardUpstreamUserReset(c.Request.Context(), inst, s)
		}
	}
	count, _, err := m.resetUserCandidate(cid, userID, true)
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"ok":          true,
		"candidateId": cid,
		"userId":      userID,
		"resetCount":  count,
		"scope":       "self_candidate_only",
		"message":     "已仅重置您本人在当前候选版本中的体验数据与会话，不影响他人和其他版本",
	})
}

func extractPreviewSnapshotTarGz(destDir string, raw []byte) error {
	if err := validateBusinessArchiveTarGz(raw); err != nil {
		return err
	}
	return extractSafeTarGz(destDir, raw)
}

func isSafeGitRefArg(raw string) bool {
	s := strings.TrimSpace(raw)
	if s == "" || strings.HasPrefix(s, "-") {
		return false
	}
	return !strings.ContainsAny(s, " \t\r\n\x00")
}

// checkoutVerifiedCandidateSnapshot exports an exact, cryptographically verified
// commit/tree from sourceRepoPath into the isolated snapDir. It NEVER falls back
// to an unverified working tree or moving branch without a matching tree SHA.
func checkoutVerifiedCandidateSnapshot(ctx context.Context, sourceRepoPath, targetCommit, targetTree, snapDir string) (string, string, bool) {
	repoDir := strings.TrimSpace(sourceRepoPath)
	commitRef := strings.TrimSpace(targetCommit)
	treeRef := strings.TrimSpace(targetTree)
	if repoDir == "" || (commitRef == "" && treeRef == "") {
		return "", "", false
	}
	if info, err := os.Stat(repoDir); err != nil || !info.IsDir() {
		return "", "", false
	}
	if commitRef != "" && !isSafeGitRefArg(commitRef) {
		return "", "", false
	}
	if treeRef != "" && !isSafeGitRefArg(treeRef) {
		return "", "", false
	}

	gitCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()

	var resolvedCommit, resolvedTree, archiveTarget string
	if commitRef != "" {
		// Require either an immutable hex commit SHA or an explicit frozenTreeSha to verify against.
		if !isHexCommitPrefix(commitRef) && treeRef == "" {
			return "", "", false
		}
		out, err := exec.CommandContext(gitCtx, "git", "-C", repoDir, "rev-parse", "--verify", "--quiet", commitRef+"^{commit}").Output()
		if err != nil {
			return "", "", false
		}
		resolvedCommit = strings.TrimSpace(string(out))
		if !isHexCommitPrefix(resolvedCommit) {
			return "", "", false
		}
		treeOut, err := exec.CommandContext(gitCtx, "git", "-C", repoDir, "rev-parse", "--verify", "--quiet", resolvedCommit+"^{tree}").Output()
		if err != nil {
			return "", "", false
		}
		resolvedTree = strings.TrimSpace(string(treeOut))
		if resolvedTree == "" {
			return "", "", false
		}
		if treeRef != "" && !commitSHAMatchesPrefix(resolvedTree, treeRef) {
			return "", "", false
		}
		archiveTarget = resolvedCommit
	} else {
		if !isHexCommitPrefix(treeRef) {
			return "", "", false
		}
		typeOut, err := exec.CommandContext(gitCtx, "git", "-C", repoDir, "cat-file", "-t", treeRef).Output()
		if err != nil || strings.TrimSpace(string(typeOut)) != "tree" {
			return "", "", false
		}
		treeOut, err := exec.CommandContext(gitCtx, "git", "-C", repoDir, "rev-parse", "--verify", "--quiet", treeRef+"^{tree}").Output()
		if err != nil {
			return "", "", false
		}
		resolvedTree = strings.TrimSpace(string(treeOut))
		if resolvedTree == "" {
			return "", "", false
		}
		archiveTarget = resolvedTree
	}

	rawArchive, err := exec.CommandContext(gitCtx, "git", "-C", repoDir, "archive", "--format=tar.gz", archiveTarget).Output()
	if err != nil || len(rawArchive) == 0 {
		return "", "", false
	}
	if err := os.RemoveAll(snapDir); err != nil {
		return "", "", false
	}
	if err := os.MkdirAll(snapDir, 0o755); err != nil {
		return "", "", false
	}
	if err := extractSafeTarGz(snapDir, rawArchive); err != nil {
		return "", "", false
	}
	return resolvedCommit, resolvedTree, true
}

func extractSafeTarGz(destDir string, raw []byte) error {
	// Reuse tar.gz extraction with strict traversal & .webuddy guard.
	gzr, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		return err
	}
	defer gzr.Close()
	tr := tar.NewReader(gzr)
	absDest, err := filepath.Abs(destDir)
	if err != nil {
		return err
	}
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		if hdr.Typeflag == tar.TypeXGlobalHeader || hdr.Typeflag == tar.TypeXHeader {
			continue
		}
		rel := filepath.ToSlash(filepath.Clean(hdr.Name))
		rel = strings.TrimPrefix(rel, "./")
		if rel == "" || rel == "." || strings.HasPrefix(rel, "/") || strings.HasPrefix(rel, "../") || strings.Contains(rel, "/../") || rel == ".git" || strings.HasPrefix(rel, ".git/") {
			continue
		}
		target := filepath.Join(absDest, filepath.FromSlash(rel))
		if target != absDest && !strings.HasPrefix(target, absDest+string(filepath.Separator)) {
			continue
		}
		switch hdr.Typeflag {
		case tar.TypeDir:
			_ = os.MkdirAll(target, 0o755)
		case tar.TypeReg, tar.TypeRegA:
			_ = os.MkdirAll(filepath.Dir(target), 0o755)
			mode := os.FileMode(hdr.Mode & 0o777)
			if mode == 0 {
				mode = 0o644
			}
			f, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
			if err != nil {
				return err
			}
			_, copyErr := io.Copy(f, io.LimitReader(tr, 64<<20))
			_ = f.Close()
			if copyErr != nil {
				return copyErr
			}
		}
	}
	return nil
}

func sanitizePreviewNextPath(raw, fallback string) string {
	cand := strings.TrimSpace(raw)
	if cand == "" || !strings.HasPrefix(cand, "/") || strings.HasPrefix(cand, "//") || strings.ContainsAny(cand, "\\\r\n") {
		cand = strings.TrimSpace(fallback)
	}
	if cand == "" || !strings.HasPrefix(cand, "/") || strings.HasPrefix(cand, "//") || strings.ContainsAny(cand, "\\\r\n") {
		return "/"
	}
	return cand
}

func buildPreviewAuthRedirectTarget(prefix, nextPath string, reqQuery url.Values) string {
	u, err := url.Parse(nextPath)
	if err != nil || u.Host != "" || !strings.HasPrefix(u.Path, "/") ||
		strings.HasPrefix(u.Path, "//") || strings.ContainsRune(u.Path, '\\') {
		u = &url.URL{Path: "/"}
	}
	target := u.Query()
	target.Del("code")
	target.Del("next")
	extra := url.Values{}
	for k, vals := range reqQuery {
		if k != "code" && k != "next" && !target.Has(k) {
			extra[k] = vals
		}
	}
	u.RawQuery = strings.Trim(target.Encode()+"&"+extra.Encode(), "&")
	u.ForceQuery = false
	return prefix + u.String()
}

func hasForbiddenPreviewQueryParam(c *gin.Context) bool {
	for _, forbiddenKey := range []string{"token", "api_key", "apiKey", "access_token", "session", "sid", "password"} {
		for _, value := range c.QueryArray(forbiddenKey) {
			if strings.TrimSpace(value) != "" {
				return true
			}
		}
	}
	return false
}

func writePreviewSessionError(c *gin.Context, status int, title, detail string) {
	c.Header("Content-Security-Policy", rewritePreviewCSP("", authorizedPreviewFrameAncestors()))
	accept := strings.ToLower(c.GetHeader("Accept"))
	isDocNav := c.Request.Method == http.MethodGet &&
		(strings.Contains(accept, "text/html") || accept == "" || accept == "*/*") &&
		!strings.Contains(accept, "application/json") &&
		!strings.Contains(c.Request.URL.Path, "/api/")
	if isDocNav {
		c.Data(status, "text/html; charset=utf-8", []byte(fmt.Sprintf(
			`<!doctype html><html lang="zh-CN"><head><meta charset="utf-8"><title>%s</title></head><body style="font-family:-apple-system,BlinkMacSystemFont,sans-serif;padding:28px;color:#334155"><h3 style="margin:0 0 8px;color:#991b1b">%s</h3><p style="margin:0;line-height:1.6">%s</p></body></html>`,
			html.EscapeString(title),
			html.EscapeString(title),
			html.EscapeString(detail),
		)))
		return
	}
	c.JSON(status, gin.H{"ok": false, "error": detail})
}

func setCandidatePreviewHeaders(c *gin.Context) {
	// Clear default middleware X-Frame-Options / CSP so there is NEVER a conflicting duplicate CSP header.
	// Use Referrer-Policy: same-origin (not no-referrer!) so Chromium/WebKit preserve the real same-origin
	// Origin header on <form method="POST"> navigations while still stripping Referer for all cross-origin requests.
	c.Writer.Header().Del("X-Frame-Options")
	c.Writer.Header().Del("Content-Security-Policy")
	c.Header("Referrer-Policy", "same-origin")
	c.Header("Cache-Control", "no-store, private")
	c.Header("X-Webuddy-Preview-Isolated", "1")
}

func requestIsHTTPS(c *gin.Context) bool {
	return c.Request.TLS != nil || strings.EqualFold(strings.TrimSpace(c.GetHeader("X-Forwarded-Proto")), "https")
}

func setCandidatePreviewCookie(c *gin.Context, cid, sid, prefix string) {
	http.SetCookie(c.Writer, &http.Cookie{
		Name:     previewCookieNameForCandidate(cid),
		Value:    sid,
		Path:     prefix + "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   requestIsHTTPS(c),
		MaxAge:   int(previewSessionTTL.Seconds()),
	})
}

func exchangeCandidatePreviewCode(c *gin.Context, cid, prefix string) {
	c.Header("Referrer-Policy", "no-referrer")
	c.Header("Content-Security-Policy", rewritePreviewCSP("", authorizedPreviewFrameAncestors()))
	code := c.Query("code")
	sess, entryPath, err := defaultCandidatePreviewMgr.consumeAuthCode(cid, code)
	if err != nil {
		c.Data(http.StatusUnauthorized, "text/html; charset=utf-8", []byte(fmt.Sprintf(`<!doctype html><html><body style="font-family:sans-serif;padding:28px;color:#991b1b"><h3>体验授权无效</h3><p>%s</p></body></html>`, html.EscapeString(err.Error()))))
		return
	}
	nextPath := sanitizePreviewNextPath(c.Query("next"), entryPath)
	redirectPrefix := ""
	query := c.Request.URL.Query()
	if prefix == "" && (strings.EqualFold(strings.TrimSpace(c.GetHeader("Sec-Fetch-Dest")), "iframe") || strings.TrimSpace(c.Query("embed")) == "1") {
		redirectPrefix = "/_s/" + url.PathEscape(sess.SessionID)
		query.Del("embed")
	} else {
		setCandidatePreviewCookie(c, cid, sess.SessionID, prefix)
	}
	if prefix != "" {
		redirectPrefix = "/app-preview/_s/" + url.PathEscape(sess.SessionID)
		c.Header(previewSessionHeader, sess.SessionID)
	}
	c.Header("Location", buildPreviewAuthRedirectTarget(redirectPrefix, nextPath, query))
	c.Data(http.StatusFound, "text/plain; charset=utf-8", []byte("Redirecting to isolated preview..."))
}

func (h *webuddyEnvHandlers) resetPreviewSession(c *gin.Context, inst *candidatePreviewInstance, sess *candidatePreviewSession, revoke bool) {
	if inst.ResetUpstreamPath != "" {
		h.forwardUpstreamUserReset(c.Request.Context(), inst, sess)
	}
	count, _, _ := defaultCandidatePreviewMgr.resetUserCandidate(sess.CandidateID, sess.UserID, revoke)
	c.JSON(http.StatusOK, gin.H{
		"ok":          true,
		"candidateId": sess.CandidateID,
		"userId":      sess.UserID,
		"resetCount":  count,
		"scope":       "self_candidate_only",
	})
}

var candidatePreviewLabelRE = regexp.MustCompile(`^cand-[0-9a-f]{32}$`)

func (h *webuddyEnvHandlers) candidatePreviewHost() gin.HandlerFunc {
	return func(c *gin.Context) {
		scheme, base, port, ok := parseWildcardPreviewBase(strings.TrimSpace(os.Getenv("WEBUDDY_PREVIEW_EXTERNAL_ORIGIN")))
		if !ok {
			c.Next()
			return
		}
		// Wildcard bases are DNS names, so IPv6 authorities cannot match.
		host, rawPort, explicit := strings.Cut(strings.TrimSpace(c.Request.Host), ":")
		label, domain, _ := strings.Cut(strings.ToLower(strings.TrimSuffix(host, ".")), ".")
		if domain != base || !candidatePreviewLabelRE.MatchString(label) {
			c.Next()
			return
		}

		// Reserve the entire hostname, even on a bad port or an unknown candidate.
		c.Abort()
		setCandidatePreviewHeaders(c)
		if c.Request.URL.Path == "/_auth" {
			c.Header("Referrer-Policy", "no-referrer")
		}
		reqScheme := "http"
		if requestIsHTTPS(c) {
			reqScheme = "https"
		}
		if reqScheme != scheme {
			writePreviewSessionError(c, http.StatusMisdirectedRequest, "预览协议无效", "请使用与预览域匹配的协议访问。")
			return
		}
		reqPort, valid := canonicalPreviewPort(scheme, rawPort)
		if !valid || (explicit && rawPort == "") || reqPort != port {
			writePreviewSessionError(c, http.StatusMisdirectedRequest, "预览地址无效", "预览端口不匹配")
			return
		}
		if hasForbiddenPreviewQueryParam(c) {
			c.JSON(http.StatusBadRequest, gin.H{"error": "安全策略禁止通过 URL 传递长期凭据或会话令牌"})
			return
		}

		m := defaultCandidatePreviewMgr
		var cid string
		var inst *candidatePreviewInstance
		m.mu.Lock()
		for id, candidate := range m.instances {
			if candidatePreviewHostLabel(id) == label {
				cid, inst = id, candidate
				break
			}
		}
		m.mu.Unlock()
		if inst == nil || !inst.isAlive() {
			writePreviewSessionError(c, http.StatusServiceUnavailable, "候选预览未运行", "请返回 Webuddy 重新启动预览。")
			return
		}
		inst.touch()

		r := c.Request
		switch r.Method {
		case http.MethodGet, http.MethodHead, http.MethodOptions:
		default:
			if !isSamePreviewHostOrigin(c) {
				c.JSON(http.StatusForbidden, gin.H{"code": "CSRF_ORIGIN_MISMATCH", "error": "跨站请求已拦截"})
				return
			}
		}
		if r.URL.Path == "/_auth" {
			exchangeCandidatePreviewCode(c, cid, "")
			return
		}
		if rest, ok := strings.CutPrefix(r.URL.Path, "/_s/"); ok {
			sid, tail, hasSlash := strings.Cut(rest, "/")
			sess, authed := m.lookupSession(cid, sid)
			if !authed {
				writePreviewSessionError(c, http.StatusUnauthorized, "体验会话未授权", "请返回 Webuddy 重新点击「立即体验」。")
				return
			}
			prefix := "/_s/" + url.PathEscape(sid)
			if !hasSlash && (r.Method == http.MethodGet || r.Method == http.MethodHead) {
				dest := prefix + "/"
				if r.URL.RawQuery != "" {
					dest += "?" + r.URL.RawQuery
				}
				c.Header("Content-Security-Policy", rewritePreviewCSP("", authorizedPreviewFrameAncestors()))
				c.Header("Location", dest)
				c.Status(http.StatusFound)
				return
			}
			subPath := "/" + tail
			if r.Method == http.MethodPost && subPath == "/_reset" {
				h.resetPreviewSession(c, inst, sess, true)
				return
			}
			h.proxyCandidateRequest(c, inst, sess, prefix, r.Method, subPath, r.URL.RawQuery)
			return
		}
		sid := c.GetHeader(previewSessionHeader)
		fromCookie := false
		if ck, err := r.Cookie(previewCookieNameForCandidate(cid)); err == nil {
			sid = ck.Value
			fromCookie = true
		}
		sess, authed := m.lookupSession(cid, sid)
		if !authed {
			writePreviewSessionError(c, http.StatusUnauthorized, "体验会话未授权", "请返回 Webuddy 重新点击「立即体验」。")
			return
		}
		if r.Method == http.MethodPost && r.URL.Path == "/_reset" {
			h.resetPreviewSession(c, inst, sess, true)
			return
		}
		if fromCookie {
			// Keep browser cookie lifetime aligned with the sliding server-side session TTL.
			setCandidatePreviewCookie(c, cid, sess.SessionID, "")
		}
		h.proxyCandidateRequest(c, inst, sess, "", r.Method, r.URL.Path, r.URL.RawQuery)
	}
}

// Embedding permission does not grant a parent origin permission to submit requests.
func isSamePreviewHostOrigin(c *gin.Context) bool {
	origins := c.Request.Header.Values("Origin")
	if len(origins) == 0 {
		return true
	}
	if len(origins) != 1 {
		return false
	}
	origin := strings.TrimSpace(origins[0])
	if origin == "" {
		return true
	}
	u, err := url.Parse(origin)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil ||
		u.Path != "" || strings.ContainsAny(origin, "?#") || !strings.EqualFold(u.Host, strings.TrimSpace(c.Request.Host)) {
		return false
	}
	return !requestIsHTTPS(c) || u.Scheme == "https"
}

// ephemeralSessionPreviewProxy serves ALL HTTP methods on /app-preview/_s/:sid
// and /app-preview/_s/:sid/*path as native HTTP requests backed by the
// short-lived server-side ephemeral session (zero 3rd-party cookies, zero
// document.write, full native <script defer> & DOMContentLoaded execution).
func (h *webuddyEnvHandlers) ephemeralSessionPreviewProxy(c *gin.Context) {
	setCandidatePreviewHeaders(c)

	if hasForbiddenPreviewQueryParam(c) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "安全策略禁止通过 URL 传递长期凭据或会话令牌"})
		return
	}

	// Parse /app-preview/_s/<sid>/<rest...> from c.Param("path") (or :sid if directly routed).
	rawRest := strings.TrimPrefix(c.Param("path"), "/")
	sid := strings.TrimSpace(c.Param("sid"))
	subPath := "/"
	if sid != "" {
		if rawRest != "" {
			subPath = "/" + rawRest
		}
	} else {
		if rawRest == "" {
			writePreviewSessionError(c, http.StatusUnauthorized, "体验会话未授权", "缺少临时体验会话标识，请返回 Webuddy 点击「立即体验」。")
			return
		}
		parts := strings.SplitN(rawRest, "/", 2)
		sid = strings.TrimSpace(parts[0])
		if len(parts) == 2 && parts[1] != "" {
			subPath = "/" + parts[1]
		}
	}
	if sid == "" {
		writePreviewSessionError(c, http.StatusUnauthorized, "体验会话未授权", "缺少临时体验会话标识，请返回 Webuddy 点击「立即体验」。")
		return
	}

	m := defaultCandidatePreviewMgr
	sess, reason := m.lookupSessionByID(sid)
	if sess == nil {
		if reason == "revoked" {
			writePreviewSessionError(c, http.StatusGone, "体验会话已重置", "当前体验会话已被重置或回收，请返回 Webuddy 重新点击「立即体验」。")
			return
		}
		if reason == "expired" {
			writePreviewSessionError(c, http.StatusGone, "体验会话已过期", "临时体验会话已过期，请返回 Webuddy 重新点击「立即体验」。")
			return
		}
		writePreviewSessionError(c, http.StatusUnauthorized, "体验会话无效", "未找到对应的临时体验会话，请返回 Webuddy 重新点击「立即体验」。")
		return
	}

	m.mu.Lock()
	inst := m.instances[sess.CandidateID]
	m.mu.Unlock()
	if inst == nil || !inst.isAlive() {
		writePreviewSessionError(c, http.StatusGone, "候选预览已停止", fmt.Sprintf("候选版本预览 (%s) 当前未运行，请返回 Webuddy 点击「立即体验」重新启动。", sess.CandidateID))
		return
	}
	inst.touch()

	prefix := "/app-preview/_s/" + url.PathEscape(sid)
	// Ensure trailing slash on bare /app-preview/_s/<sid> so relative assets resolve inside the session prefix.
	if c.Request.URL.Path == prefix && (c.Request.Method == http.MethodGet || c.Request.Method == http.MethodHead) {
		dest := prefix + "/"
		if c.Request.URL.RawQuery != "" {
			dest += "?" + c.Request.URL.RawQuery
		}
		c.Header("Content-Security-Policy", rewritePreviewCSP("", authorizedPreviewFrameAncestors()))
		c.Header("Location", dest)
		c.Status(http.StatusFound)
		return
	}

	// In-preview isolated per-user reset: POST /app-preview/_s/:sid/_reset
	if subPath == "/_reset" && c.Request.Method == http.MethodPost {
		if !isAuthorizedPreviewOrigin(c.GetHeader("Origin"), c.Request.Host) {
			c.JSON(http.StatusForbidden, gin.H{"code": "CSRF_ORIGIN_MISMATCH", "error": "跨站请求已拦截"})
			return
		}
		h.resetPreviewSession(c, inst, sess, true)
		return
	}

	// Enforce Same-Origin CSRF protection on state-changing requests at the proxy boundary.
	if c.Request.Method != http.MethodGet && c.Request.Method != http.MethodHead && c.Request.Method != http.MethodOptions {
		if !isAuthorizedPreviewOrigin(c.GetHeader("Origin"), c.Request.Host) {
			c.JSON(http.StatusForbidden, gin.H{"code": "CSRF_ORIGIN_MISMATCH", "error": "禁止跨站伪造请求提交到预览实例"})
			return
		}
	}

	h.proxyCandidateRequest(c, inst, sess, prefix, c.Request.Method, subPath, c.Request.URL.RawQuery)
}

// candidatePreviewProxy serves /app-preview/_cand/:candidateId/*path with:
//   - Short-lived single-use candidate+user auth (_auth) returning a native HTTP 302
//     redirect to /app-preview/_s/<ephemeralSid>/<nextPath> — ZERO long-lived tokens
//     in URL and ZERO document.open/write/close!
//   - Backward-compatible cookie-less /_attach & /_reset endpoints for existing callers.
//   - Server-side upstream cookie jar scoped to each user and candidate, including signed session cookies.
//   - Safe CSP preservation (keeps all upstream directives, narrowly sets frame-ancestors).
//   - Same-Origin CSRF headers and X-Forwarded-Proto alignment.
func (h *webuddyEnvHandlers) candidatePreviewProxy(c *gin.Context) {
	// Parse /app-preview/_cand/<candidateId>/<rest...> from c.Param("path")
	rawRest := strings.TrimPrefix(c.Param("path"), "/")
	if rawRest == "" {
		c.String(http.StatusBadRequest, "missing candidateId")
		return
	}
	parts := strings.SplitN(rawRest, "/", 2)
	cid := strings.TrimSpace(parts[0])
	subPath := "/"
	if len(parts) == 2 && parts[1] != "" {
		subPath = "/" + parts[1]
	}
	if cid == "" {
		c.String(http.StatusBadRequest, "missing candidateId")
		return
	}
	prefix := "/app-preview/_cand/" + url.PathEscape(cid)

	// Strictly reject any long-lived token/credential passed via URL query parameters!
	if hasForbiddenPreviewQueryParam(c) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "安全策略禁止通过 URL 传递长期凭据或会话令牌"})
		return
	}

	setCandidatePreviewHeaders(c)

	m := defaultCandidatePreviewMgr
	m.mu.Lock()
	inst := m.instances[cid]
	m.mu.Unlock()
	if inst == nil || !inst.isAlive() {
		c.Header("Content-Security-Policy", rewritePreviewCSP("", authorizedPreviewFrameAncestors()))
		c.Data(http.StatusServiceUnavailable, "text/html; charset=utf-8", []byte(fmt.Sprintf(`<!doctype html><html><body style="font-family:sans-serif;padding:28px;color:#334155"><h3>候选版本预览未运行 (%s)</h3><p>请在 Webuddy 详情卡中点击「立即体验」启动或排队进入该候选版本。</p></body></html>`, html.EscapeString(cid))))
		return
	}
	inst.touch()

	if subPath == "/_auth" {
		exchangeCandidatePreviewCode(c, cid, prefix)
		return
	}

	// Authenticate request via ephemeral preview session header OR first-party cookie (NO URL tokens!).
	sid := strings.TrimSpace(c.GetHeader(previewSessionHeader))
	if sid == "" {
		if ck, err := c.Request.Cookie(previewCookieNameForCandidate(cid)); err == nil && ck != nil {
			sid = strings.TrimSpace(ck.Value)
		}
	}
	sess, authed := m.lookupSession(cid, sid)

	// 2. Cookie-less re-attach endpoint (backward compatibility): POST /_attach { path, query } with X-Webuddy-Preview-Session
	if subPath == "/_attach" && c.Request.Method == http.MethodPost {
		if !authed {
			c.JSON(http.StatusUnauthorized, gin.H{"error": "体验会话已过期，请重新点击「立即体验」"})
			return
		}
		var body struct {
			Path  string `json:"path"`
			Query string `json:"query"`
		}
		_ = c.ShouldBindJSON(&body)
		targetPath := strings.TrimSpace(body.Path)
		if targetPath == "" || !strings.HasPrefix(targetPath, "/") || strings.HasPrefix(targetPath, "//") {
			targetPath = "/"
		}
		targetPath = strings.TrimPrefix(targetPath, prefix)
		if targetPath == "" {
			targetPath = "/"
		}
		h.proxyCandidateRequest(c, inst, sess, prefix, http.MethodGet, targetPath, strings.TrimPrefix(strings.TrimSpace(body.Query), "?"))
		return
	}

	// 3. In-preview isolated per-user reset: POST /_reset
	if subPath == "/_reset" && c.Request.Method == http.MethodPost {
		if !authed {
			c.JSON(http.StatusUnauthorized, gin.H{"error": "体验会话已过期"})
			return
		}
		if !isAuthorizedPreviewOrigin(c.GetHeader("Origin"), c.Request.Host) {
			c.JSON(http.StatusForbidden, gin.H{"code": "CSRF_ORIGIN_MISMATCH", "error": "跨站请求已拦截"})
			return
		}
		h.resetPreviewSession(c, inst, sess, false)
		return
	}

	// 4. Handle unauthenticated browser navigation on legacy /_cand/:cid/* when 3rd-party cookies
	//    are blocked: redirect cleanly to native /app-preview/_s/<sid>/<subPath> (NEVER document.write!).
	if !authed {
		accept := strings.ToLower(c.GetHeader("Accept"))
		isDocNav := c.Request.Method == http.MethodGet && (strings.Contains(accept, "text/html") || accept == "" || accept == "*/*")
		if isDocNav && !strings.HasPrefix(subPath, "/api/") {
			c.Header("Content-Security-Policy", rewritePreviewCSP("", authorizedPreviewFrameAncestors()))
			reattachHTML := fmt.Sprintf(`<!doctype html><html><head><meta charset="utf-8"><title>正在恢复隔离体验…</title></head><body><script>(function(){var cid=%q,sub=%q,q=%q;var sid='';try{sid=sessionStorage.getItem('wb_cprev_sid:'+cid)||'';}catch(e){}if(!sid){document.body.innerHTML='<p style="font-family:sans-serif;padding:24px;color:#991b1b">未获得体验授权或会话已过期，请返回 Webuddy 点击「立即体验」。</p>';return;}window.location.replace('/app-preview/_s/'+encodeURIComponent(sid)+sub+(q?'?'+q:''));})();</script></body></html>`,
				cid, subPath, c.Request.URL.RawQuery)
			c.Data(http.StatusOK, "text/html; charset=utf-8", []byte(reattachHTML))
			return
		}
		c.JSON(http.StatusUnauthorized, gin.H{"error": "体验会话未授权或已过期"})
		return
	}

	// 5. Enforce Same-Origin CSRF protection on state-changing requests at the proxy boundary itself!
	if c.Request.Method != http.MethodGet && c.Request.Method != http.MethodHead && c.Request.Method != http.MethodOptions {
		if !isAuthorizedPreviewOrigin(c.GetHeader("Origin"), c.Request.Host) {
			c.JSON(http.StatusForbidden, gin.H{"code": "CSRF_ORIGIN_MISMATCH", "error": "禁止跨站伪造请求提交到预览实例"})
			return
		}
	}

	h.proxyCandidateRequest(c, inst, sess, prefix, c.Request.Method, subPath, c.Request.URL.RawQuery)
}

// Both the proxy and the reset endpoint send only the current session's upstream cookies.
func setPreviewUpstreamHeaders(r *http.Request, inst *candidatePreviewInstance, sess *candidatePreviewSession) {
	for k := range r.Header {
		if strings.EqualFold(k, "Authorization") || strings.EqualFold(k, "Cookie") || strings.HasPrefix(strings.ToLower(k), "x-webuddy-") {
			delete(r.Header, k)
		}
	}
	scheme := "http"
	if inst.UpstreamHTTPS || strings.EqualFold(r.URL.Scheme, "https") {
		scheme = "https"
		r.Header.Set("X-Forwarded-Proto", "https")
	}
	r.Host = r.URL.Host
	origin := scheme + "://" + r.Host
	r.Header.Set("Origin", origin)
	r.Header.Set("Referer", origin+r.URL.EscapedPath())
	r.Header.Set("Sec-Fetch-Site", "same-origin")
	for _, ck := range sess.snapshotUpstreamCookies() {
		r.AddCookie(ck)
	}
}

func (d *deps) forwardUpstreamUserReset(ctx context.Context, inst *candidatePreviewInstance, sess *candidatePreviewSession) {
	reqURL := strings.TrimRight(inst.UpstreamURL, "/") + "/" + strings.TrimLeft(inst.ResetUpstreamPath, "/")
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, reqURL, nil)
	if err != nil {
		return
	}
	setPreviewUpstreamHeaders(req, inst, sess)
	client := &http.Client{
		Timeout:       5 * time.Second,
		Transport:     inst.upstreamTransport(),
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	resp, err := client.Do(req)
	if err == nil && resp != nil {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
	}
}

func (h *webuddyEnvHandlers) proxyCandidateRequest(
	c *gin.Context,
	inst *candidatePreviewInstance,
	sess *candidatePreviewSession,
	prefix, method, upstreamPath, rawQuery string,
) {
	target, err := url.Parse(inst.UpstreamURL)
	if err != nil {
		c.String(http.StatusBadGateway, "invalid preview upstream")
		return
	}
	// An empty prefix reserves the whole origin. Only subpath responses need rewriting.
	rootOrigin := prefix == ""

	proxy := httputil.NewSingleHostReverseProxy(target)
	if tr := inst.upstreamTransport(); tr != nil {
		proxy.Transport = tr
	}
	origDirector := proxy.Director
	proxy.Director = func(r *http.Request) {
		origDirector(r)
		r.Method = method
		if method == http.MethodGet {
			r.Body = http.NoBody
			r.ContentLength = 0
		}
		r.URL.Path = upstreamPath
		if rootOrigin {
			r.URL.RawPath = c.Request.URL.RawPath
		} else {
			r.URL.RawPath = ""
			r.Header.Del("Accept-Encoding")
			r.Header.Del("If-None-Match")
			r.Header.Del("If-Modified-Since")
		}
		r.URL.RawQuery = rawQuery
		setPreviewUpstreamHeaders(r, inst, sess)
	}

	proxy.ModifyResponse = func(resp *http.Response) error {
		// Capture upstream Set-Cookie headers (including session and signature cookies)
		// into the server-side per-user-per-candidate jar and strip from browser response
		// so cookies NEVER collide across candidates or fail under WebView 3rd-party cookie blocking!
		if upstreamSet := resp.Cookies(); len(upstreamSet) > 0 {
			sess.storeUpstreamCookies(upstreamSet)
		}
		resp.Header.Del("Set-Cookie")

		// Rewrite root-relative or upstream-origin redirect Location headers to stay inside this preview prefix.
		if loc := strings.TrimSpace(resp.Header.Get("Location")); loc != "" {
			if strings.HasPrefix(loc, "/") && !strings.HasPrefix(loc, "//") {
				if !rootOrigin && !strings.HasPrefix(loc, prefix+"/") && loc != prefix {
					resp.Header.Set("Location", prefix+loc)
				}
			} else if lu, err := url.Parse(loc); err == nil && lu.IsAbs() && strings.EqualFold(lu.Host, target.Host) {
				reqURI := lu.RequestURI()
				if !strings.HasPrefix(reqURI, "/") {
					reqURI = "/" + reqURI
				}
				if !rootOrigin && !strings.HasPrefix(reqURI, prefix+"/") && reqURI != prefix {
					reqURI = prefix + reqURI
				}
				if lu.Fragment != "" {
					reqURI += "#" + lu.EscapedFragment()
				}
				resp.Header.Set("Location", reqURI)
			}
		}

		// Preserve ALL upstream CSP directives while narrowly updating ONLY frame-ancestors!
		// Use Referrer-Policy: same-origin so Chromium/WebKit send real same-origin Origin on
		// <form method="POST"> while keeping Referer stripped on cross-origin requests.
		resp.Header.Del("X-Frame-Options")
		resp.Header.Set("Content-Security-Policy", rewritePreviewCSP(resp.Header.Get("Content-Security-Policy"), authorizedPreviewFrameAncestors()))
		resp.Header.Set("Referrer-Policy", "same-origin")
		resp.Header.Set("Cache-Control", "no-store, private")
		resp.Header.Set("X-Webuddy-Preview-Isolated", "1")

		if rootOrigin {
			return nil
		}
		return rewritePreviewSubpathResponse(resp, inst.CandidateID, prefix, sess.SessionID)
	}

	c.Writer.Header().Del("X-Frame-Options")
	c.Writer.Header().Del("Content-Security-Policy")
	c.Writer.Header().Del("Referrer-Policy")
	c.Writer.Header().Del("Cache-Control")
	c.Writer.Header().Del("X-Webuddy-Preview-Isolated")
	// Wrap c.Writer to avoid Gin's deprecated CloseNotify panic when serving over httptest.ResponseRecorder.
	proxy.ServeHTTP(nonCloseNotifyWriter{ResponseWriter: c.Writer}, c.Request)
}

func rewritePreviewSubpathResponse(resp *http.Response, candidateID, prefix, sid string) error {
	ct := strings.ToLower(resp.Header.Get("Content-Type"))
	isHTML := strings.Contains(ct, "text/html")
	if !isHTML && !strings.Contains(ct, "javascript") {
		return nil
	}
	// Keep the rewrite buffer bounded. Pass larger responses through intact.
	const limit = 4 << 20
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err == nil && len(body) > limit {
		resp.Body = struct {
			io.Reader
			io.Closer
		}{io.MultiReader(bytes.NewReader(body), resp.Body), resp.Body}
		return nil
	}
	resp.Body.Close()
	if err != nil {
		return err
	}
	src := string(body)
	if isHTML {
		src = rewriteHTMLPreviewSubpath(src, prefix)

		shim := buildCandidatePreviewShim(candidateID, prefix, sid)
		idx := 0
		if head := headOpenTagRe.FindStringIndex(src); head != nil {
			idx = head[1]
		}
		src = src[:idx] + shim + src[idx:]
	} else {
		src = rewriteJSRootNavStatic(src, prefix)
	}
	resp.Body = io.NopCloser(strings.NewReader(src))
	resp.ContentLength = int64(len(src))
	resp.Header.Set("Content-Length", strconv.Itoa(len(src)))
	resp.Header.Del("ETag")
	if candidateID == "" {
		resp.Header.Set("Cache-Control", "no-store")
	}
	return nil
}

func buildCandidatePreviewShim(candidateID, prefix, sid string) string {
	useHeader := candidateID != "" && !strings.HasPrefix(prefix, "/app-preview/_s/") && !strings.HasPrefix(prefix, "/_s/")
	return fmt.Sprintf(`<script>(function () {
  const CID = %q, P = %q, SID = %q, HDR = %q, USE_HDR = %t;
  const key = 'wb_cprev_sid:' + CID;
  try { if (SID) sessionStorage.setItem(key, SID); } catch {}
  function getSid() { try { return sessionStorage.getItem(key) || SID; } catch { return SID; } }
  const prefixed = path => path === P || path.startsWith(P + '/');
  function rw(u) {
    if (typeof u === 'string' && u.startsWith('/'))
      return u.startsWith('//') || prefixed(u.split(/[?#]/, 1)[0]) ? u : P + u;
    if (!(u instanceof URL) && (typeof u !== 'string' || !/^https?:\/\//i.test(u))) return u;
    let url;
    try { url = new URL(u); } catch { return u; }
    if (url.origin !== window.location.origin || prefixed(url.pathname)) return u;
    url.pathname = P + url.pathname;
    return typeof u === 'string' ? url.href : url;
  }
  window.__wbPrevRw = rw;
  function local(u) {
    try {
      const url = new URL(u, document.baseURI || window.location.href);
      return url.origin === window.location.origin && prefixed(url.pathname);
    } catch { return false; }
  }
  const fetch = window.fetch;
  if (fetch) window.fetch = function (u, opts) {
    const req = typeof Request !== 'undefined' && u instanceof Request;
    const dest = rw(req ? u.url : u);
    if (req && dest !== u.url) u = new Request(dest, u);
    if (USE_HDR && local(dest)) {
      const headers = new Headers(opts?.headers ?? (req ? u.headers : undefined));
      if (!headers.has(HDR)) headers.set(HDR, getSid());
      opts = { ...opts, headers };
    }
    return fetch.call(this, req ? u : dest, opts);
  };
  if (window.XMLHttpRequest) {
    const proto = window.XMLHttpRequest.prototype, { open, send } = proto, attach = new WeakSet();
    proto.open = function (method, u, ...args) {
      const dest = rw(u);
      if (USE_HDR && local(dest)) attach.add(this); else attach.delete(this);
      return open.call(this, method, dest, ...args);
    };
    if (USE_HDR) proto.send = function (...args) {
      if (attach.has(this)) this.setRequestHeader(HDR, getSid());
      return send.apply(this, args);
    };
  }
  for (const key of ['pushState', 'replaceState']) {
    const orig = window.history?.[key];
    if (orig) window.history[key] = function (s, t, u) { return orig.call(this, s, t, rw(u)); };
  }
  // Location has non-configurable own methods. An empty proxy target lets
  // us wrap them while keeping the native receiver for all other operations.
  const loc = window.location;
  window.__wbLoc = new Proxy({}, {
    get(_, p) {
      if (p === 'assign' || p === 'replace') return u => loc[p](rw(u));
      const v = loc[p];
      return typeof v === 'function' ? v.bind(loc) : v;
    },
    set(_, p, v) {
      loc[p] = p === 'href' ? rw(v) : v;
      return true;
    }
  });
  window.__wbLocOf = l => l === loc ? window.__wbLoc : l;
  const winHost = new Proxy({}, {
    get(_, p) { return p === 'location' ? window.__wbLoc : window[p]; },
    set(_, p, v) { if (p === 'location') loc.href = rw(v); else window[p] = v; return true; }
  });
  window.__wbLocHost = o => (o === window ? winHost : o);
  window.__wbSetLoc = (cur, v) => (cur === loc ? rw(v) : v);
  if (window.navigation?.addEventListener) {
    window.navigation.addEventListener('navigate', e => {
      if (!e.canIntercept || e.hashChange || e.formData || e.downloadRequest || e.destination?.sameDocument) return;
      if (e.navigationType !== 'push' && e.navigationType !== 'replace') return;
      const raw = e.destination?.url, dest = rw(raw);
      if (typeof dest === 'string' && dest !== raw) {
        e.preventDefault();
        window.location[e.navigationType === 'replace' ? 'replace' : 'assign'](dest);
      }
    });
  }
  for (const [event, selector, attr] of [['click', 'a[href]', 'href'], ['submit', 'form[action]', 'action']]) {
    document.addEventListener(event, e => {
      const el = e.target?.closest?.(selector);
      if (!el) return;
      const path = el.getAttribute(attr), dest = rw(path);
      if (dest !== path) el.setAttribute(attr, dest);
    }, true);
  }
})();</script>`, candidateID, prefix, sid, previewSessionHeader, useHeader)
}
