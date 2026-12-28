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

var htmlRootAttrRe = regexp.MustCompile(`(?i)(\b(?:href|src|action)\s*=\s*["'])(/(?:[^/"'][^"']*)?["'])`)
var headOpenTagRe = regexp.MustCompile(`(?i)<head\b[^>]*>`)
var jsRootNavRe = regexp.MustCompile("((?:^|[^.\\w$])(?:(?:window|self|globalThis)\\.)?location(?:\\.href\\s*=|\\s*=|\\.(?:replace|assign)\\s*\\()\\s*[\"'`])(/(?:[^/\"'`][^\"'`]*)?[\"'`])")
var jsFetchRootRe = regexp.MustCompile("((?:^|[^.\\w$])(?:window\\.)?fetch\\s*\\(\\s*[\"'`])(/(?:[^/\"'`][^\"'`]*)?[\"'`])")
var jsXHROpenRootRe = regexp.MustCompile("(\\.open\\s*\\(\\s*[\"'`][A-Za-z]+[\"'`]\\s*,\\s*[\"'`])(/(?:[^/\"'`][^\"'`]*)?[\"'`])")
var jsModuleFromRootRe = regexp.MustCompile(`(\b(?:import|export)\b[^;\n]*?\bfrom\s*["'])(/(?:[^/"'][^"']*)?["'])`)
var jsDynamicImportRootRe = regexp.MustCompile("((?:^|[^.\\w$])import\\s*\\(\\s*[\"'`])(/(?:[^/\"'`][^\"'`]*)?[\"'`])")
var jsSideEffectImportRootRe = regexp.MustCompile("((?:^|[;\\n\\r{}])\\s*import\\s*[\"'`])(/(?:[^/\"'`][^\"'`]*)?[\"'`])")
var htmlScriptBlockRe = regexp.MustCompile(`(?i)(<script\b[^>]*>)([\s\S]*?)(</script>)`)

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

func rewriteJSRootNavStatic(src, prefix string) string {
	out := rewriteRootMatch(jsRootNavRe, src, prefix)
	out = rewriteRootMatch(jsFetchRootRe, out, prefix)
	out = rewriteRootMatch(jsXHROpenRootRe, out, prefix)
	out = rewriteRootMatch(jsModuleFromRootRe, out, prefix)
	out = rewriteRootMatch(jsDynamicImportRootRe, out, prefix)
	return rewriteRootMatch(jsSideEffectImportRootRe, out, prefix)
}

func rewriteJSRootNav(src, prefix string) string {
	out := rewriteJSRootNavStatic(src, prefix)
	out = rewriteDynamicLocationCalls(out, prefix)
	return rewriteDynamicLocationAssignments(out, prefix)
}

func rewriteJSRootNavHTML(htmlStr, prefix string) string {
	out := rewriteJSRootNavStatic(htmlStr, prefix)
	return htmlScriptBlockRe.ReplaceAllStringFunc(out, func(m string) string {
		sub := htmlScriptBlockRe.FindStringSubmatch(m)
		if len(sub) != 4 || strings.TrimSpace(sub[2]) == "" {
			return m
		}
		body := rewriteDynamicLocationCalls(sub[2], prefix)
		body = rewriteDynamicLocationAssignments(body, prefix)
		return sub[1] + body + sub[3]
	})
}

func isJSIdentChar(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_' || b == '$'
}

func isSinglePrefixedJSLiteral(s, prefix string) bool {
	if len(s) < 2 {
		return false
	}
	q := s[0]
	if (q != '\'' && q != '"' && q != '`') || s[len(s)-1] != q {
		return false
	}
	for k := 1; k < len(s)-1; k++ {
		if s[k] == '\\' {
			k++
			if k >= len(s)-1 {
				return false
			}
			continue
		}
		if s[k] == q {
			return false
		}
	}
	return strings.HasPrefix(s[1:len(s)-1], prefix)
}

func matchLocationAssignment(src string, i int) (int, bool) {
	if i > 0 && (isJSIdentChar(src[i-1]) || src[i-1] == '.') {
		return 0, false
	}
	p := i
	for _, obj := range []string{"window.", "self.", "globalThis."} {
		if strings.HasPrefix(src[p:], obj) {
			p += len(obj)
			break
		}
	}
	if !strings.HasPrefix(src[p:], "location") {
		return 0, false
	}
	p += len("location")
	if strings.HasPrefix(src[p:], ".href") {
		p += len(".href")
	}
	for p < len(src) && (src[p] == ' ' || src[p] == '\t' || src[p] == '\r' || src[p] == '\n') {
		p++
	}
	if p >= len(src) || src[p] != '=' {
		return 0, false
	}
	if p > 0 && (src[p-1] == '!' || src[p-1] == '<' || src[p-1] == '>' || src[p-1] == '=') {
		return 0, false
	}
	if p+1 < len(src) && (src[p+1] == '=' || src[p+1] == '>') {
		return 0, false
	}
	return p, true
}

func isJSRegexPrecedingKeyword(ident string) bool {
	switch ident {
	case "return", "throw", "case", "typeof", "void", "delete", "await", "yield", "in", "of", "else", "new", "do", "export", "default":
		return true
	}
	return false
}

func scanJSRegexLiteral(src string, start int) (int, bool) {
	if start >= len(src) || src[start] != '/' {
		return start, false
	}
	if start+1 < len(src) && (src[start+1] == '/' || src[start+1] == '*') {
		return start, false
	}
	j := start + 1
	inClass := false
	for j < len(src) {
		c := src[j]
		if c == '\\' {
			if j+1 >= len(src) || src[j+1] == '\n' || src[j+1] == '\r' {
				return start, false
			}
			j += 2
			continue
		}
		if c == '\n' || c == '\r' {
			return start, false
		}
		if c == '[' {
			inClass = true
			j++
			continue
		}
		if c == ']' {
			inClass = false
			j++
			continue
		}
		if c == '/' && !inClass {
			j++
			for j < len(src) && ((src[j] >= 'a' && src[j] <= 'z') || (src[j] >= 'A' && src[j] <= 'Z')) {
				j++
			}
			return j, true
		}
		j++
	}
	return start, false
}

func endsWithJSContinuationOp(s string) bool {
	t := strings.TrimRight(s, " \t\r\n")
	if t == "" {
		return false
	}
	if strings.HasSuffix(t, "&&") || strings.HasSuffix(t, "||") || strings.HasSuffix(t, "??") {
		return true
	}
	last := t[len(t)-1]
	if last == '?' || last == ':' {
		return true
	}
	if last == '+' {
		return len(t) < 2 || t[len(t)-2] != '+'
	}
	return false
}

func startsWithJSContinuationOp(src string, pos int) bool {
	k := pos
	for k < len(src) {
		c := src[k]
		if c == ' ' || c == '\t' || c == '\r' || c == '\n' {
			k++
			continue
		}
		if c == '/' && k+1 < len(src) {
			if src[k+1] == '/' {
				k += 2
				for k < len(src) && src[k] != '\n' && src[k] != '\r' {
					k++
				}
				continue
			}
			if src[k+1] == '*' {
				k += 2
				for k+1 < len(src) && !(src[k] == '*' && src[k+1] == '/') {
					k++
				}
				if k+1 < len(src) {
					k += 2
				} else {
					k = len(src)
				}
				continue
			}
		}
		break
	}
	if k >= len(src) {
		return false
	}
	switch src[k] {
	case '?', ':':
		return true
	case '.':
		return !strings.HasPrefix(src[k:], "...")
	case '&':
		return strings.HasPrefix(src[k:], "&&")
	case '|':
		return strings.HasPrefix(src[k:], "||")
	case '+':
		return k+1 >= len(src) || src[k+1] != '+'
	}
	return false
}

// rewriteDynamicLocationAssignments wraps dynamic RHS expressions assigned to
// standalone (window|self|globalThis.)?location(.href)? = expr via window.__wbPrevRw
// so runtime redirects (including multi-line ternaries like data.role === 'admin' ? '/admin.html' : '/')
// stay inside the isolated preview prefix without mutating object properties or comparisons.
func rewriteDynamicLocationAssignments(src, prefix string) string {
	var b strings.Builder
	b.Grow(len(src))
	i := 0
	regexAllowed := true
	var templateStack []int

	scanTemplateSegment := func() {
		for i < len(src) {
			c := src[i]
			if c == '\\' && i+1 < len(src) {
				b.WriteString(src[i : i+2])
				i += 2
				continue
			}
			if c == '`' {
				b.WriteByte(c)
				i++
				regexAllowed = false
				return
			}
			if c == '$' && i+1 < len(src) && src[i+1] == '{' {
				b.WriteString("${")
				i += 2
				templateStack = append(templateStack, 1)
				regexAllowed = true
				return
			}
			b.WriteByte(c)
			i++
		}
	}

	for i < len(src) {
		ch := src[i]
		if ch == '/' && i+1 < len(src) && src[i+1] == '/' {
			start := i
			i += 2
			for i < len(src) && src[i] != '\n' && src[i] != '\r' {
				i++
			}
			b.WriteString(src[start:i])
			continue
		}
		if ch == '/' && i+1 < len(src) && src[i+1] == '*' {
			start := i
			i += 2
			for i+1 < len(src) && !(src[i] == '*' && src[i+1] == '/') {
				i++
			}
			if i+1 < len(src) {
				i += 2
			} else {
				i = len(src)
			}
			b.WriteString(src[start:i])
			continue
		}
		if ch == '\'' || ch == '"' {
			start := i
			q := ch
			i++
			for i < len(src) {
				if src[i] == '\\' && i+1 < len(src) {
					i += 2
					continue
				}
				if src[i] == q {
					i++
					break
				}
				i++
			}
			b.WriteString(src[start:i])
			regexAllowed = false
			continue
		}
		if ch == '`' {
			b.WriteByte(ch)
			i++
			scanTemplateSegment()
			continue
		}
		if ch == '/' && regexAllowed {
			if end, ok := scanJSRegexLiteral(src, i); ok {
				b.WriteString(src[i:end])
				i = end
				regexAllowed = false
				continue
			}
		}
		if len(templateStack) > 0 {
			if ch == '{' {
				templateStack[len(templateStack)-1]++
				b.WriteByte(ch)
				i++
				regexAllowed = true
				continue
			}
			if ch == '}' {
				top := len(templateStack) - 1
				templateStack[top]--
				b.WriteByte(ch)
				i++
				if templateStack[top] == 0 {
					templateStack = templateStack[:top]
					scanTemplateSegment()
				} else {
					regexAllowed = true
				}
				continue
			}
		}

		eqIdx, ok := matchLocationAssignment(src, i)
		if !ok {
			if isJSIdentChar(ch) {
				start := i
				for i < len(src) && isJSIdentChar(src[i]) {
					i++
				}
				ident := src[start:i]
				b.WriteString(ident)
				if (start == 0 || src[start-1] != '.') && isJSRegexPrecedingKeyword(ident) {
					regexAllowed = true
				} else {
					regexAllowed = false
				}
				continue
			}
			if (ch == '+' || ch == '-') && i+1 < len(src) && src[i+1] == ch {
				b.WriteString(src[i : i+2])
				i += 2
				regexAllowed = false
				continue
			}
			b.WriteByte(ch)
			i++
			switch ch {
			case ' ', '\t':
				// preserve regexAllowed
			case ')', ']', '.':
				regexAllowed = false
			default:
				regexAllowed = true
			}
			continue
		}

		rhsStart := eqIdx + 1
		j := rhsStart
		parenDepth, bracketDepth, braceDepth := 0, 0, 0
		var quote byte
		inTemplate := false
		var rhsTplStack []int
		hasToken := false
		rhsRegexAllowed := true
		lastNonTriviaEnd := rhsStart

		for j < len(src) {
			c := src[j]
			if quote != 0 {
				if c == '\\' && j+1 < len(src) {
					j += 2
					continue
				}
				if c == quote {
					quote = 0
					rhsRegexAllowed = false
					lastNonTriviaEnd = j + 1
				}
				j++
				continue
			}
			if inTemplate {
				if c == '\\' && j+1 < len(src) {
					j += 2
					continue
				}
				if c == '`' {
					inTemplate = false
					rhsRegexAllowed = false
					lastNonTriviaEnd = j + 1
					j++
					continue
				}
				if c == '$' && j+1 < len(src) && src[j+1] == '{' {
					inTemplate = false
					rhsTplStack = append(rhsTplStack, 1)
					rhsRegexAllowed = true
					j += 2
					continue
				}
				j++
				continue
			}
			if c == ' ' || c == '\t' {
				j++
				continue
			}
			if c == '\n' || c == '\r' {
				if hasToken && parenDepth == 0 && bracketDepth == 0 && braceDepth == 0 && len(rhsTplStack) == 0 {
					if !endsWithJSContinuationOp(src[rhsStart:lastNonTriviaEnd]) && !startsWithJSContinuationOp(src, j) {
						goto rhsEnd
					}
				}
				rhsRegexAllowed = true
				j++
				continue
			}
			if c == '/' && j+1 < len(src) {
				if src[j+1] == '/' {
					j += 2
					for j < len(src) && src[j] != '\n' && src[j] != '\r' {
						j++
					}
					continue
				}
				if src[j+1] == '*' {
					j += 2
					for j+1 < len(src) && !(src[j] == '*' && src[j+1] == '/') {
						j++
					}
					if j+1 < len(src) {
						j += 2
					} else {
						j = len(src)
					}
					continue
				}
				if rhsRegexAllowed {
					if end, rOK := scanJSRegexLiteral(src, j); rOK {
						hasToken = true
						j = end
						lastNonTriviaEnd = j
						rhsRegexAllowed = false
						continue
					}
				}
			}
			if c == '\'' || c == '"' {
				hasToken = true
				quote = c
				j++
				lastNonTriviaEnd = j
				continue
			}
			if c == '`' {
				hasToken = true
				inTemplate = true
				j++
				lastNonTriviaEnd = j
				continue
			}
			if c == '(' {
				hasToken = true
				parenDepth++
				j++
				lastNonTriviaEnd = j
				rhsRegexAllowed = true
				continue
			}
			if c == ')' {
				if parenDepth == 0 && bracketDepth == 0 && braceDepth == 0 && len(rhsTplStack) == 0 {
					goto rhsEnd
				}
				if parenDepth > 0 {
					parenDepth--
				}
				hasToken = true
				j++
				lastNonTriviaEnd = j
				rhsRegexAllowed = false
				continue
			}
			if c == '[' {
				hasToken = true
				bracketDepth++
				j++
				lastNonTriviaEnd = j
				rhsRegexAllowed = true
				continue
			}
			if c == ']' {
				if bracketDepth > 0 {
					bracketDepth--
				}
				hasToken = true
				j++
				lastNonTriviaEnd = j
				rhsRegexAllowed = false
				continue
			}
			if c == '{' {
				hasToken = true
				if len(rhsTplStack) > 0 {
					rhsTplStack[len(rhsTplStack)-1]++
				} else {
					braceDepth++
				}
				j++
				lastNonTriviaEnd = j
				rhsRegexAllowed = true
				continue
			}
			if c == '}' {
				if len(rhsTplStack) > 0 {
					top := len(rhsTplStack) - 1
					rhsTplStack[top]--
					j++
					lastNonTriviaEnd = j
					if rhsTplStack[top] == 0 {
						rhsTplStack = rhsTplStack[:top]
						inTemplate = true
					} else {
						rhsRegexAllowed = true
					}
					continue
				}
				if braceDepth > 0 {
					braceDepth--
					hasToken = true
					j++
					lastNonTriviaEnd = j
					rhsRegexAllowed = true
					continue
				}
				if parenDepth == 0 && bracketDepth == 0 {
					goto rhsEnd
				}
			}
			if c == ';' || c == ',' {
				if parenDepth == 0 && bracketDepth == 0 && braceDepth == 0 && len(rhsTplStack) == 0 {
					goto rhsEnd
				}
				hasToken = true
				j++
				lastNonTriviaEnd = j
				rhsRegexAllowed = true
				continue
			}
			if isJSIdentChar(c) {
				start := j
				for j < len(src) && isJSIdentChar(src[j]) {
					j++
				}
				hasToken = true
				lastNonTriviaEnd = j
				ident := src[start:j]
				if (start == 0 || src[start-1] != '.') && isJSRegexPrecedingKeyword(ident) {
					rhsRegexAllowed = true
				} else {
					rhsRegexAllowed = false
				}
				continue
			}
			if (c == '+' || c == '-') && j+1 < len(src) && src[j+1] == c {
				hasToken = true
				j += 2
				lastNonTriviaEnd = j
				rhsRegexAllowed = false
				continue
			}
			hasToken = true
			j++
			lastNonTriviaEnd = j
			if c == '.' {
				rhsRegexAllowed = false
			} else {
				rhsRegexAllowed = true
			}
		}
	rhsEnd:
		rawRHS := src[rhsStart:lastNonTriviaEnd]
		trailingTrivia := src[lastNonTriviaEnd:j]
		rhsTrimmed := strings.TrimSpace(rawRHS)
		if quote != 0 || inTemplate || len(rhsTplStack) != 0 || parenDepth != 0 || bracketDepth != 0 || braceDepth != 0 ||
			rhsTrimmed == "" || strings.Contains(rhsTrimmed, "__wbPrevRw") || isSinglePrefixedJSLiteral(rhsTrimmed, prefix) {
			b.WriteString(src[i:j])
			i = j
			regexAllowed = false
			continue
		}
		trimmedStart := strings.Index(rawRHS, rhsTrimmed)
		leadWS := rawRHS[:trimmedStart]
		trailWS := rawRHS[trimmedStart+len(rhsTrimmed):]
		b.WriteString(src[i:rhsStart])
		b.WriteString(leadWS)
		b.WriteString("(window.__wbPrevRw?window.__wbPrevRw(")
		b.WriteString(rhsTrimmed)
		b.WriteString("):(")
		b.WriteString(rhsTrimmed)
		b.WriteString("))")
		b.WriteString(trailWS)
		b.WriteString(trailingTrivia)
		i = j
		regexAllowed = false
	}
	return b.String()
}

// rewriteDynamicLocationCalls keeps dynamic location.assign and location.replace
// destinations inside the isolated preview prefix via window.__wbPrevRw.
func rewriteDynamicLocationCalls(src, prefix string) string {
	targets := []string{"location.assign(", "location.replace("}
	var b strings.Builder
	b.Grow(len(src))
	i := 0
	for i < len(src) {
		matched := ""
		for _, tok := range targets {
			if strings.HasPrefix(src[i:], tok) {
				if i == 0 || !isJSIdentChar(src[i-1]) {
					matched = tok
					break
				}
			}
		}
		if matched == "" {
			b.WriteByte(src[i])
			i++
			continue
		}
		argStart := i + len(matched)
		// Find balanced closing paren respecting JS quotes, template literals, and escapes.
		depth := 1
		j := argStart
		var quote byte
		for j < len(src) && depth > 0 {
			ch := src[j]
			if quote != 0 {
				if ch == '\\' && j+1 < len(src) {
					j += 2
					continue
				}
				if ch == quote {
					quote = 0
				}
				j++
				continue
			}
			switch ch {
			case '\'', '"', '`':
				quote = ch
			case '(':
				depth++
			case ')':
				depth--
				if depth == 0 {
					goto foundEnd
				}
			}
			j++
		}
	foundEnd:
		if depth != 0 {
			b.WriteString(matched)
			i = argStart
			continue
		}
		arg := strings.TrimSpace(src[argStart:j])
		alreadyStaticPrefixed := len(arg) >= 2 &&
			((arg[0] == '\'' && arg[len(arg)-1] == '\'') ||
				(arg[0] == '"' && arg[len(arg)-1] == '"') ||
				(arg[0] == '`' && arg[len(arg)-1] == '`')) &&
			strings.HasPrefix(arg[1:len(arg)-1], prefix)
		alreadyWrapped := strings.Contains(arg, "__wbPrevRw")
		if arg == "" || alreadyStaticPrefixed || alreadyWrapped {
			b.WriteString(src[i : j+1])
		} else {
			b.WriteString(matched)
			b.WriteString("(window.__wbPrevRw?window.__wbPrevRw(")
			b.WriteString(arg)
			b.WriteString("):(")
			b.WriteString(arg)
			b.WriteString(")))")
		}
		i = j + 1
	}
	return b.String()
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

		ct := strings.ToLower(resp.Header.Get("Content-Type"))
		if strings.Contains(ct, "text/html") {
			bodyBytes, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
			resp.Body.Close()
			if err != nil {
				return err
			}
			htmlStr := string(bodyBytes)
			// Rewrite root-relative href="/...", src="/...", action="/..."
			htmlStr = htmlRootAttrRe.ReplaceAllStringFunc(htmlStr, func(m string) string {
				sub := htmlRootAttrRe.FindStringSubmatch(m)
				if len(sub) != 3 {
					return m
				}
				if strings.HasPrefix(sub[2], prefix+"/") {
					return m
				}
				return sub[1] + prefix + sub[2]
			})
			// Also rewrite inline JS root-relative location redirects (e.g. location.href = '/login.html')
			htmlStr = rewriteJSRootNavHTML(htmlStr, prefix)
			// Inject fetch/XHR/history prefix shim so SPA /api/, /auth/, /files/ calls route through /app-preview/<pid>
			shim := fmt.Sprintf(`<script>(function(){var P=%q;function rw(u){return(typeof u==='string'&&u.startsWith('/')&&!u.startsWith('//')&&!u.startsWith(P+'/')&&u!==P)?P+u:u;}window.__wbPrevRw=rw;var f=window.fetch;if(f){window.fetch=function(u,o){return f.call(this,rw(u),o);};}if(window.XMLHttpRequest){var xo=XMLHttpRequest.prototype.open;XMLHttpRequest.prototype.open=function(m,u){var a=Array.prototype.slice.call(arguments);a[1]=rw(u);return xo.apply(this,a);};}if(window.history){['pushState','replaceState'].forEach(function(k){var orig=history[k];if(orig){history[k]=function(s,t,u){return orig.call(this,s,t,u!=null?rw(String(u)):u);};}});}})();</script>`, prefix)
			lower := strings.ToLower(htmlStr)
			if idx := strings.Index(lower, "<head>"); idx >= 0 {
				htmlStr = htmlStr[:idx+6] + shim + htmlStr[idx+6:]
			} else {
				htmlStr = shim + htmlStr
			}
			newBytes := []byte(htmlStr)
			resp.Body = io.NopCloser(bytes.NewReader(newBytes))
			resp.ContentLength = int64(len(newBytes))
			resp.Header.Set("Content-Length", strconv.Itoa(len(newBytes)))
			resp.Header.Del("ETag")
			resp.Header.Set("Cache-Control", "no-store")
		} else if strings.Contains(ct, "javascript") {
			bodyBytes, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
			resp.Body.Close()
			if err != nil {
				return err
			}
			jsStr := rewriteJSRootNav(string(bodyBytes), prefix)
			newBytes := []byte(jsStr)
			resp.Body = io.NopCloser(bytes.NewReader(newBytes))
			resp.ContentLength = int64(len(newBytes))
			resp.Header.Set("Content-Length", strconv.Itoa(len(newBytes)))
			resp.Header.Del("ETag")
			resp.Header.Set("Cache-Control", "no-store")
		}
		return nil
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
	if rawPort := u.Port(); rawPort != "" {
		n, err := strconv.ParseUint(rawPort, 10, 16)
		if err != nil || n == 0 {
			return "", "", "", false
		}
		port = strconv.FormatUint(n, 10)
	}
	if (scheme == "http" && port == "80") || (scheme == "https" && port == "443") {
		port = ""
	}
	return scheme, host, port, true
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

func resolveExternalPreviewOriginAgainst(rawOrigin, candidateID, platformOrigin string) (string, bool, bool) {
	rawOrigin = strings.TrimSpace(rawOrigin)
	u, err := url.Parse(rawOrigin)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" ||
		u.User != nil || strings.ContainsAny(rawOrigin, "?#") ||
		(u.EscapedPath() != "" && u.EscapedPath() != "/") || strings.HasSuffix(u.Host, ":") {
		return "", false, false
	}
	if port := u.Port(); port != "" {
		n, err := strconv.ParseUint(port, 10, 16)
		if err != nil || n == 0 {
			return "", false, false
		}
	}

	host := u.Hostname()
	isWildcard := false
	if strings.HasPrefix(u.Host, "[") {
		if !strings.Contains(host, ":") || net.ParseIP(host) == nil {
			return "", false, false
		}
	} else {
		if base, wildcard := strings.CutPrefix(host, "*."); wildcard {
			isWildcard = true
			if candidateID == "" || net.ParseIP(base) != nil {
				return "", false, false
			}
			// Hash the original ID so case, punctuation and long common prefixes stay distinct.
			sum := sha256.Sum256([]byte(candidateID))
			label := "cand-" + hex.EncodeToString(sum[:16])
			host = label + "." + base
			u.Host = label + strings.TrimPrefix(u.Host, "*")
		}
		if len(host) > 253 {
			return "", false, false
		}
		for _, part := range strings.Split(host, ".") {
			if !previewDNSLabel.MatchString(part) {
				return "", false, false
			}
		}
	}
	resolved := u.Scheme + "://" + u.Host
	// Wildcard origins isolate each candidate onto a dedicated subdomain.
	// Single external origins are isolated only when distinct from the platform origin.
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
	defaultTakeoverStore.mu.RLock()
	for _, rec := range defaultTakeoverStore.records {
		if rec != nil && strings.TrimSpace(rec.Manifest.CandidateID) == cid && strings.TrimSpace(rec.Manifest.ProjectID) != "" {
			authoritativePID = strings.TrimSpace(rec.Manifest.ProjectID)
			break
		}
	}
	defaultTakeoverStore.mu.RUnlock()
	return authoritativePID, nil, nil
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

func buildPreviewAuthRedirectTarget(sid, nextPath string, reqQuery url.Values) string {
	cleanPath := nextPath
	var targetQuery url.Values
	if idx := strings.IndexByte(nextPath, '?'); idx >= 0 {
		cleanPath = nextPath[:idx]
		if parsed, err := url.ParseQuery(nextPath[idx+1:]); err == nil {
			targetQuery = parsed
		}
	}
	if cleanPath == "" || !strings.HasPrefix(cleanPath, "/") || strings.HasPrefix(cleanPath, "//") {
		cleanPath = "/"
	}
	for k, vals := range reqQuery {
		if k == "code" || k == "next" {
			continue
		}
		if targetQuery == nil {
			targetQuery = url.Values{}
		}
		if _, exists := targetQuery[k]; !exists {
			for _, v := range vals {
				targetQuery.Add(k, v)
			}
		}
	}
	dest := "/app-preview/_s/" + url.PathEscape(sid) + cleanPath
	if encoded := targetQuery.Encode(); encoded != "" {
		dest += "?" + encoded
	}
	return dest
}

func hasForbiddenPreviewQueryParam(c *gin.Context) bool {
	for _, forbiddenKey := range []string{"token", "api_key", "apiKey", "access_token", "session", "sid", "password"} {
		if strings.TrimSpace(c.Query(forbiddenKey)) != "" {
			return true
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

// ephemeralSessionPreviewProxy serves ALL HTTP methods on /app-preview/_s/:sid
// and /app-preview/_s/:sid/*path as native HTTP requests backed by the
// short-lived server-side ephemeral session (zero 3rd-party cookies, zero
// document.write, full native <script defer> & DOMContentLoaded execution).
func (h *webuddyEnvHandlers) ephemeralSessionPreviewProxy(c *gin.Context) {
	// Clear default middleware X-Frame-Options / CSP so there is NEVER a conflicting duplicate CSP header.
	// Use Referrer-Policy: same-origin (not no-referrer!) so Chromium/WebKit preserve the real same-origin
	// Origin header on <form method="POST"> navigations while still stripping Referer for all cross-origin requests.
	c.Writer.Header().Del("X-Frame-Options")
	c.Writer.Header().Del("Content-Security-Policy")
	c.Header("Referrer-Policy", "same-origin")
	c.Header("Cache-Control", "no-store, private")
	c.Header("X-Webuddy-Preview-Isolated", "1")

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
		if inst.ResetUpstreamPath != "" {
			h.forwardUpstreamUserReset(c.Request.Context(), inst, sess)
		}
		count, _, _ := m.resetUserCandidate(sess.CandidateID, sess.UserID, true)
		c.JSON(http.StatusOK, gin.H{
			"ok":          true,
			"candidateId": sess.CandidateID,
			"userId":      sess.UserID,
			"resetCount":  count,
			"scope":       "self_candidate_only",
		})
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

	// Clear default middleware X-Frame-Options / CSP so there is NEVER a conflicting duplicate CSP header.
	// Use Referrer-Policy: same-origin (not no-referrer!) so Chromium/WebKit preserve the real same-origin
	// Origin header on <form method="POST"> navigations while still stripping Referer for all cross-origin requests.
	c.Writer.Header().Del("X-Frame-Options")
	c.Writer.Header().Del("Content-Security-Policy")
	c.Header("Referrer-Policy", "same-origin")
	c.Header("Cache-Control", "no-store, private")
	c.Header("X-Webuddy-Preview-Isolated", "1")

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

	// 1. One-time short-lived auth code exchange: /_auth?code=<single-use-code>&next=<optional-path>
	//    Atomically consumes code, binds ephemeral session, and issues native HTTP 302 redirect
	//    to /app-preview/_s/<ephemeralSid>/<nextPath> so the iframe loads HTML natively!
	if subPath == "/_auth" {
		c.Header("Referrer-Policy", "no-referrer")
		code := c.Query("code")
		sess, entryPath, err := m.consumeAuthCode(cid, code)
		if err != nil {
			c.Header("Content-Security-Policy", rewritePreviewCSP("", authorizedPreviewFrameAncestors()))
			c.Data(http.StatusUnauthorized, "text/html; charset=utf-8", []byte(fmt.Sprintf(`<!doctype html><html><body style="font-family:sans-serif;padding:28px;color:#991b1b"><h3>体验授权无效</h3><p>%s</p></body></html>`, html.EscapeString(err.Error()))))
			return
		}
		cookieName := previewCookieNameForCandidate(cid)
		http.SetCookie(c.Writer, &http.Cookie{
			Name:     cookieName,
			Value:    sess.SessionID,
			Path:     prefix + "/",
			HttpOnly: true,
			SameSite: http.SameSiteLaxMode,
			Secure:   c.Request.TLS != nil || strings.EqualFold(c.GetHeader("X-Forwarded-Proto"), "https"),
			MaxAge:   int(previewSessionTTL.Seconds()),
		})
		nextPath := sanitizePreviewNextPath(c.Query("next"), entryPath)
		redirectTarget := buildPreviewAuthRedirectTarget(sess.SessionID, nextPath, c.Request.URL.Query())
		c.Header("Content-Security-Policy", rewritePreviewCSP("", authorizedPreviewFrameAncestors()))
		c.Header(previewSessionHeader, sess.SessionID)
		c.Header("Location", redirectTarget)
		c.Data(http.StatusFound, "text/plain; charset=utf-8", []byte("Redirecting to isolated preview..."))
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
		// Forward reset to upstream reset endpoint if configured, using ONLY this user's cookies.
		if inst.ResetUpstreamPath != "" {
			h.forwardUpstreamUserReset(c.Request.Context(), inst, sess)
		}
		count, _, _ := m.resetUserCandidate(cid, sess.UserID, false)
		c.JSON(http.StatusOK, gin.H{
			"ok":          true,
			"candidateId": cid,
			"userId":      sess.UserID,
			"resetCount":  count,
			"scope":       "self_candidate_only",
		})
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

func (d *deps) forwardUpstreamUserReset(ctx context.Context, inst *candidatePreviewInstance, sess *candidatePreviewSession) {
	target, err := url.Parse(inst.UpstreamURL)
	if err != nil {
		return
	}
	reqURL := strings.TrimRight(inst.UpstreamURL, "/") + inst.ResetUpstreamPath
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, reqURL, nil)
	if err != nil {
		return
	}
	scheme := "http"
	if inst.UpstreamHTTPS {
		scheme = "https"
		req.Header.Set("X-Forwarded-Proto", "https")
	}
	req.Host = target.Host
	req.Header.Set("Origin", scheme+"://"+target.Host)
	req.Header.Set("Referer", scheme+"://"+target.Host+"/")
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	for _, ck := range sess.snapshotUpstreamCookies() {
		req.AddCookie(ck)
	}
	resp, err := (&http.Client{Timeout: 5 * time.Second}).Do(req)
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
	upstreamScheme := "http"
	if inst.UpstreamHTTPS || strings.EqualFold(target.Scheme, "https") {
		upstreamScheme = "https"
	}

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
		r.URL.RawPath = ""
		r.URL.RawQuery = rawQuery
		r.Host = target.Host
		r.Header.Del("Accept-Encoding")
		r.Header.Del("If-None-Match")
		r.Header.Del("If-Modified-Since")

		// Strip ALL Webuddy platform auth headers & cookies so host credentials NEVER reach upstream!
		r.Header.Del("Authorization")
		r.Header.Del("Cookie")
		for k := range r.Header {
			if strings.HasPrefix(strings.ToLower(k), "x-webuddy-") {
				r.Header.Del(k)
			}
		}

		// Align Same-Origin CSRF headers and X-Forwarded-Proto with the upstream.
		originURL := upstreamScheme + "://" + target.Host
		if upstreamScheme == "https" {
			r.Header.Set("X-Forwarded-Proto", "https")
		}
		r.Header.Set("Origin", originURL)
		r.Header.Set("Referer", originURL+upstreamPath)
		r.Header.Set("Sec-Fetch-Site", "same-origin")

		// Replay only the upstream cookies for this user and candidate.
		for _, ck := range sess.snapshotUpstreamCookies() {
			r.AddCookie(ck)
		}
	}

	proxy.ModifyResponse = func(resp *http.Response) error {
		// Capture upstream Set-Cookie headers (including session and signature cookies)
		// into the server-side per-user-per-candidate jar and strip from browser response
		// so cookies NEVER collide across candidates or fail under WebView 3rd-party cookie blocking!
		if upstreamSet := resp.Cookies(); len(upstreamSet) > 0 {
			sess.storeUpstreamCookies(upstreamSet)
			resp.Header.Del("Set-Cookie")
		}

		// Rewrite root-relative or upstream-origin redirect Location headers to stay inside this preview prefix.
		if loc := strings.TrimSpace(resp.Header.Get("Location")); loc != "" {
			if strings.HasPrefix(loc, "/") && !strings.HasPrefix(loc, "//") {
				if !strings.HasPrefix(loc, prefix+"/") && loc != prefix {
					resp.Header.Set("Location", prefix+loc)
				}
			} else if lu, err := url.Parse(loc); err == nil && lu.IsAbs() && strings.EqualFold(lu.Host, target.Host) {
				reqURI := lu.RequestURI()
				if !strings.HasPrefix(reqURI, "/") {
					reqURI = "/" + reqURI
				}
				if !strings.HasPrefix(reqURI, prefix+"/") && reqURI != prefix {
					reqURI = prefix + reqURI
				}
				if lu.Fragment != "" {
					reqURI += "#" + lu.Fragment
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

		ct := strings.ToLower(resp.Header.Get("Content-Type"))
		if strings.Contains(ct, "text/html") {
			bodyBytes, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
			resp.Body.Close()
			if err != nil {
				return err
			}
			htmlStr := string(bodyBytes)
			htmlStr = rewriteRootMatch(htmlRootAttrRe, htmlStr, prefix)
			htmlStr = rewriteJSRootNavHTML(htmlStr, prefix)
			shim := buildCandidatePreviewShim(inst.CandidateID, prefix, sess.SessionID)
			if locIdx := headOpenTagRe.FindStringIndex(htmlStr); locIdx != nil {
				htmlStr = htmlStr[:locIdx[1]] + shim + htmlStr[locIdx[1]:]
			} else {
				htmlStr = shim + htmlStr
			}
			newBytes := []byte(htmlStr)
			resp.Body = io.NopCloser(bytes.NewReader(newBytes))
			resp.ContentLength = int64(len(newBytes))
			resp.Header.Set("Content-Length", strconv.Itoa(len(newBytes)))
			resp.Header.Del("ETag")
		} else if strings.Contains(ct, "javascript") {
			bodyBytes, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
			resp.Body.Close()
			if err != nil {
				return err
			}
			jsStr := rewriteJSRootNav(string(bodyBytes), prefix)
			newBytes := []byte(jsStr)
			resp.Body = io.NopCloser(bytes.NewReader(newBytes))
			resp.ContentLength = int64(len(newBytes))
			resp.Header.Set("Content-Length", strconv.Itoa(len(newBytes)))
			resp.Header.Del("ETag")
		}
		return nil
	}

	c.Writer.Header().Del("X-Frame-Options")
	c.Writer.Header().Del("Content-Security-Policy")
	c.Writer.Header().Del("Referrer-Policy")
	c.Writer.Header().Del("Cache-Control")
	c.Writer.Header().Del("X-Webuddy-Preview-Isolated")
	// Wrap c.Writer to avoid Gin's deprecated CloseNotify panic when serving over httptest.ResponseRecorder.
	proxy.ServeHTTP(nonCloseNotifyWriter{ResponseWriter: c.Writer}, c.Request)
}

func buildCandidatePreviewShim(candidateID, prefix, sid string) string {
	useHeader := !strings.HasPrefix(prefix, "/app-preview/_s/")
	return fmt.Sprintf(`<script>(function(){var CID=%q,P=%q,SID=%q,HDR=%q,USE_HDR=%t;try{if(SID)sessionStorage.setItem('wb_cprev_sid:'+CID,SID);}catch(e){}function getSid(){try{return sessionStorage.getItem('wb_cprev_sid:'+CID)||SID;}catch(e){return SID;}}function rwStr(u){if(typeof u!=='string')return u;if(u.startsWith('/')&&!u.startsWith('//')&&!u.startsWith(P+'/')&&u!==P)return P+u;if(window.location&&location.origin&&u.startsWith(location.origin+'/')){var p=u.slice(location.origin.length);if(!p.startsWith(P+'/')&&p!==P)return location.origin+P+p;}return u;}function rw(u){if(typeof u==='string')return rwStr(u);if(typeof URL!=='undefined'&&u instanceof URL&&window.location&&u.origin===location.origin){var p=u.pathname;if(p.startsWith('/')&&!p.startsWith(P+'/')&&p!==P){var nu=new URL(u.href);nu.pathname=P+p;return nu;}}return u;}window.__wbPrevRw=rw;var f=window.fetch;if(f){window.fetch=function(u,o){var req=u;if(typeof Request!=='undefined'&&u instanceof Request){var ru=rwStr(u.url);if(ru!==u.url)req=new Request(ru,u);}else{req=rw(u);}if(!USE_HDR)return f.call(this,req,o);var opts=Object.assign({},o||{});var h=new Headers(opts.headers||undefined);var s=getSid();if(s&&!h.has(HDR))h.set(HDR,s);opts.headers=h;return f.call(this,req,opts);};}if(window.XMLHttpRequest){var xo=XMLHttpRequest.prototype.open;var xs=XMLHttpRequest.prototype.send;XMLHttpRequest.prototype.open=function(m,u){var a=Array.prototype.slice.call(arguments);a[1]=rw(u);return xo.apply(this,a);};if(USE_HDR){XMLHttpRequest.prototype.send=function(){try{var s=getSid();if(s)this.setRequestHeader(HDR,s);}catch(e){}return xs.apply(this,arguments);};}}if(window.history){['pushState','replaceState'].forEach(function(k){var orig=history[k];if(orig){history[k]=function(st,t,u){return orig.call(this,st,t,u!=null?rw(String(u)):u);};}});}document.addEventListener('click',function(ev){var a=ev.target&&ev.target.closest?ev.target.closest('a[href]'):null;if(!a)return;var href=a.getAttribute('href');if(href&&href.startsWith('/')&&!href.startsWith('//')&&!href.startsWith(P+'/')&&href!==P){a.setAttribute('href',P+href);}},true);document.addEventListener('submit',function(ev){var form=ev.target&&ev.target.tagName==='FORM'?ev.target:null;if(!form)return;var act=form.getAttribute('action');if(act&&act.startsWith('/')&&!act.startsWith('//')&&!act.startsWith(P+'/')&&act!==P){form.setAttribute('action',P+act);}},true);})();</script>`,
		candidateID, prefix, sid, previewSessionHeader, useHeader)
}
