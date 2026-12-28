package preview

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"unicode"

	"github.com/goccy/go-yaml"
)

const (
	ADEContractSchemaVersion = 1
	ADEContractRelPath       = ".webuddy/ade.yaml"
	maxADEContractBytes      = 256 << 10
	maxADEBuildTimeoutSec    = 600
	maxADEHealthTimeoutSec   = 120
)

var (
	adeErrorPageRe     = regexp.MustCompile(`^[45][0-9]{2}\.html$`)
	adeEnvKeyRe        = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	adeSafeTokenRe     = regexp.MustCompile(`^[A-Za-z0-9._/@:+=,-]+$`)
	adeBlockedEnvNames = map[string]bool{
		"LD_PRELOAD":            true,
		"LD_LIBRARY_PATH":       true,
		"DYLD_INSERT_LIBRARIES": true,
		"DYLD_LIBRARY_PATH":     true,
		"DYLD_FRAMEWORK_PATH":   true,
		"NODE_OPTIONS":          true,
		"PYTHONPATH":            true,
		"GOFLAGS":               true,
		"PATH":                  true,
		"HOME":                  true,
		"SHELL":                 true,
		"USER":                  true,
		"PORT":                  true,
		"HOST":                  true,
		"DATA_DIR":              true,
		"PUBLIC_URL":            true,
		"SESSION_SECRET":        true,
	}
	adeBlockedEnvSubstrings = []string{
		"API_KEY",
		"TOKEN",
		"SECRET",
		"PASSWORD",
		"PASSWD",
		"PRIVATE_KEY",
		"DSN",
		"DATABASE_URL",
		"ENCRYPT_KEY",
		"MYSQL_PWD",
		"CREDENTIAL",
	}
)

// ADEContract defines the L1 explicit repository contract in .webuddy/ade.yaml.
type ADEContract struct {
	Version       int                `yaml:"version" json:"version"`
	Build         ADEBuildSpec       `yaml:"build,omitempty" json:"build,omitempty"`
	Seed          ADESeedSpec        `yaml:"seed,omitempty" json:"seed,omitempty"`
	Preview       ADEPreviewSpec     `yaml:"preview" json:"preview"`
	Healthcheck   ADEHealthcheckSpec `yaml:"healthcheck,omitempty" json:"healthcheck,omitempty"`
	Verify        ADEVerifySpec      `yaml:"verify,omitempty" json:"verify,omitempty"`
	HighRiskPaths []string           `yaml:"high_risk_paths,omitempty" json:"high_risk_paths,omitempty"`
}

type ADEBuildSpec struct {
	Commands   []string `yaml:"commands,omitempty" json:"commands,omitempty"`
	TimeoutSec int      `yaml:"timeout_sec,omitempty" json:"timeout_sec,omitempty"`
}

type ADESeedSpec struct {
	Commands   []string `yaml:"commands,omitempty" json:"commands,omitempty"`
	MarkerFile string   `yaml:"marker_file,omitempty" json:"marker_file,omitempty"`
}

type ADEPreviewSpec struct {
	Runtime    string            `yaml:"runtime" json:"runtime"` // node | static | python | go
	Command    string            `yaml:"command,omitempty" json:"command,omitempty"`
	Port       int               `yaml:"port,omitempty" json:"port,omitempty"`
	Entry      string            `yaml:"entry,omitempty" json:"entry,omitempty"`
	StaticDir  string            `yaml:"static_dir,omitempty" json:"static_dir,omitempty"`
	Env        map[string]string `yaml:"env,omitempty" json:"env,omitempty"`
	QuickPaths []string          `yaml:"quick_paths,omitempty" json:"quickPaths,omitempty"`
}

type ADEHealthcheckSpec struct {
	Path         string `yaml:"path,omitempty" json:"path,omitempty"`
	TimeoutSec   int    `yaml:"timeout_sec,omitempty" json:"timeout_sec,omitempty"`
	ExpectStatus []int  `yaml:"expect_status,omitempty" json:"expect_status,omitempty"`
}

type ADEVerifySpec struct {
	Commands      []string `yaml:"commands,omitempty" json:"commands,omitempty"`
	AutoTestSuite string   `yaml:"autotest_suite,omitempty" json:"autotest_suite,omitempty"`
}

// ADEPresetMatch describes an L2 zero-config framework preset detection result.
type ADEPresetMatch struct {
	Preset        string   `json:"preset"`
	Confidence    string   `json:"confidence"`
	Reason        string   `json:"reason"`
	DetectedFiles []string `json:"detectedFiles,omitempty"`
}

func isPathWithinEvalRoot(childEval, rootEval string) bool {
	rel, err := filepath.Rel(rootEval, childEval)
	if err != nil {
		return false
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return false
	}
	return true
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

func validateContractRelPath(raw, field string) (string, error) {
	p := strings.TrimSpace(raw)
	if p == "" {
		return "", nil
	}
	if strings.ContainsAny(p, "\x00\r\n\\") {
		return "", fmt.Errorf("%s 包含非法控制字符或反斜杠: %q", field, raw)
	}
	if strings.HasPrefix(p, "/") || strings.HasPrefix(p, "~") || filepath.IsAbs(p) {
		return "", fmt.Errorf("%s 必须为仓库内相对路径，禁止绝对路径: %q", field, raw)
	}
	if len(p) >= 2 && unicode.IsLetter(rune(p[0])) && p[1] == ':' {
		return "", fmt.Errorf("%s 禁止盘符绝对路径: %q", field, raw)
	}
	if hasRawParentTraversal(p) {
		return "", fmt.Errorf("%s 禁止包含路径穿越 '..': %q", field, raw)
	}
	clean := filepath.ToSlash(filepath.Clean(p))
	if clean == ".." || strings.HasPrefix(clean, "../") {
		return "", fmt.Errorf("%s 路径越界: %q", field, raw)
	}
	return clean, nil
}

func validateContractURLPath(raw, field string) (string, error) {
	p := strings.TrimSpace(raw)
	u, err := url.Parse(p)
	if err != nil || u.Scheme != "" || u.Host != "" ||
		!strings.HasPrefix(p, "/") || strings.HasPrefix(p, "//") || strings.HasPrefix(u.Path, "//") {
		return "", fmt.Errorf("%s 必须是以单个 '/' 开头的站内路径: %q", field, raw)
	}
	// Check escaped separators and controls across the untrimmed raw URL before returning it.
	decoded, err := url.PathUnescape(raw)
	if err != nil || strings.ContainsRune(decoded, '\\') || strings.IndexFunc(decoded, unicode.IsControl) >= 0 {
		return "", fmt.Errorf("%s 包含非法字符: %q", field, raw)
	}
	// Check traversal only on decoded path segments so names like /reports/v1..v2.html
	// and queries like /search?range=1..10 remain valid.
	decodedPath, err := url.PathUnescape(u.Path)
	if err != nil || strings.ContainsRune(decodedPath, '\\') || strings.HasPrefix(decodedPath, "//") || hasRawParentTraversal(decodedPath) {
		return "", fmt.Errorf("%s 禁止包含 '..': %q", field, raw)
	}
	first, _, _ := strings.Cut(strings.TrimPrefix(u.Path, "/"), "/")
	if strings.Contains(first, ":") {
		return "", fmt.Errorf("%s 禁止包含 URL 协议: %q", field, raw)
	}
	return p, nil
}

// ParseCommandArgv tokenizes a command string into argv without spawning a shell,
// rejecting shell chaining, redirection, command substitution, and raw shell wrappers.
func ParseCommandArgv(cmd string) ([]string, error) {
	raw := strings.TrimSpace(cmd)
	if raw == "" {
		return nil, errors.New("命令不能为空")
	}
	if strings.ContainsAny(raw, "\x00\r\n") {
		return nil, errors.New("命令禁止包含换行或 NUL 控制字符")
	}

	var args []string
	var cur strings.Builder
	inToken := false
	quote := byte(0)

	for i := 0; i < len(raw); i++ {
		ch := raw[i]
		if quote != 0 {
			if ch == '\\' && quote == '"' && i+1 < len(raw) {
				next := raw[i+1]
				if next == '"' || next == '\\' || next == '$' || next == '`' {
					cur.WriteByte(next)
					i++
					continue
				}
			}
			if ch == quote {
				quote = 0
				continue
			}
			cur.WriteByte(ch)
			continue
		}

		switch ch {
		case ' ', '\t':
			if inToken {
				args = append(args, cur.String())
				cur.Reset()
				inToken = false
			}
		case '\'', '"':
			quote = ch
			inToken = true
		case ';', '|', '&', '>', '<', '`':
			return nil, fmt.Errorf("命令包含禁止的 Shell 元字符 %q: %q", ch, cmd)
		case '$':
			if i+1 < len(raw) && raw[i+1] == '(' {
				return nil, fmt.Errorf("命令包含禁止的命令替换 '$(': %q", cmd)
			}
			cur.WriteByte(ch)
			inToken = true
		case '\\':
			if i+1 >= len(raw) {
				return nil, fmt.Errorf("命令结尾存在孤立转义符: %q", cmd)
			}
			i++
			cur.WriteByte(raw[i])
			inToken = true
		default:
			cur.WriteByte(ch)
			inToken = true
		}
	}
	if quote != 0 {
		return nil, fmt.Errorf("命令存在未闭合引号: %q", cmd)
	}
	if inToken {
		args = append(args, cur.String())
	}
	if len(args) == 0 {
		return nil, errors.New("命令解析为空")
	}

	exe := filepath.ToSlash(strings.TrimSpace(args[0]))
	if exe == "" || strings.HasPrefix(exe, "-") || strings.Contains(exe, "=") || hasRawParentTraversal(exe) || strings.HasPrefix(exe, "/") {
		return nil, fmt.Errorf("不允许的可执行程序路径 %q", args[0])
	}
	base := strings.ToLower(filepath.Base(exe))
	switch base {
	case "sh", "bash", "zsh", "dash", "ksh", "cmd", "powershell", "pwsh", "eval",
		"env", "sudo", "su", "doas", "exec", "source", "nice", "nohup", "timeout", "stdbuf", "xargs":
		return nil, fmt.Errorf("安全策略禁止通过 %q 发起包装/特权调用", base)
	}
	for _, a := range args[1:] {
		if hasRawParentTraversal(a) {
			return nil, fmt.Errorf("命令参数禁止包含路径穿越 '..': %q", a)
		}
		if !strings.HasPrefix(a, "-") {
			if eq := strings.IndexByte(a, '='); eq > 0 {
				envKey := strings.TrimSpace(a[:eq])
				if adeEnvKeyRe.MatchString(envKey) {
					if err := ValidateContractEnv(map[string]string{envKey: a[eq+1:]}); err != nil {
						return nil, fmt.Errorf("命令参数包含被禁止的环境变量注入 %q: %w", envKey, err)
					}
				}
			}
		}
	}
	return args, nil
}

// ValidateContractEnv validates contract preview.env keys and values against injection and secret leakage.
func ValidateContractEnv(env map[string]string) error {
	for k, v := range env {
		key := strings.TrimSpace(k)
		if !adeEnvKeyRe.MatchString(key) {
			return fmt.Errorf("无效的环境变量名 %q", k)
		}
		upper := strings.ToUpper(key)
		if adeBlockedEnvNames[upper] {
			return fmt.Errorf("安全策略禁止在 ade.yaml 中覆盖环境变量 %q", key)
		}
		for _, sub := range adeBlockedEnvSubstrings {
			if strings.Contains(upper, sub) {
				return fmt.Errorf("安全策略禁止在 ade.yaml 中声明敏感环境变量 %q", key)
			}
		}
		if strings.ContainsAny(v, "\x00\r\n") {
			return fmt.Errorf("环境变量 %q 的值包含非法控制字符", key)
		}
	}
	return nil
}

// ValidateADEContract validates and normalizes an ADEContract in-place.
func ValidateADEContract(c *ADEContract) error {
	if c == nil {
		return errors.New("ADEContract is nil")
	}
	if c.Version != ADEContractSchemaVersion {
		return fmt.Errorf("ade.yaml version 必须为 %d，当前为 %d", ADEContractSchemaVersion, c.Version)
	}

	// Build validation
	if c.Build.TimeoutSec < 0 || c.Build.TimeoutSec > maxADEBuildTimeoutSec {
		return fmt.Errorf("build.timeout_sec 超出允许范围 (0..%d): %d", maxADEBuildTimeoutSec, c.Build.TimeoutSec)
	}
	for i, cmd := range c.Build.Commands {
		if _, err := ParseCommandArgv(cmd); err != nil {
			return fmt.Errorf("build.commands[%d] 非法: %w", i, err)
		}
		c.Build.Commands[i] = strings.TrimSpace(cmd)
	}

	// Seed validation
	marker, err := validateContractRelPath(c.Seed.MarkerFile, "seed.marker_file")
	if err != nil {
		return err
	}
	c.Seed.MarkerFile = marker
	for i, cmd := range c.Seed.Commands {
		if _, err := ParseCommandArgv(cmd); err != nil {
			return fmt.Errorf("seed.commands[%d] 非法: %w", i, err)
		}
		c.Seed.Commands[i] = strings.TrimSpace(cmd)
	}

	// Preview validation
	rt := strings.ToLower(strings.TrimSpace(c.Preview.Runtime))
	if rt == "" {
		if strings.TrimSpace(c.Preview.Command) != "" {
			rt = "node"
		} else {
			rt = "static"
		}
	}
	switch rt {
	case "node", "static", "python", "go":
	default:
		return fmt.Errorf("preview.runtime 不受支持: %q (仅支持 node | static | python | go)", c.Preview.Runtime)
	}
	c.Preview.Runtime = rt

	if strings.TrimSpace(c.Preview.Command) != "" {
		if _, err := ParseCommandArgv(c.Preview.Command); err != nil {
			return fmt.Errorf("preview.command 非法: %w", err)
		}
		c.Preview.Command = strings.TrimSpace(c.Preview.Command)
	} else if rt != "static" {
		return fmt.Errorf("preview.runtime=%q 时必须指定 preview.command", rt)
	}

	if c.Preview.Port < 0 || c.Preview.Port > 65535 {
		return fmt.Errorf("preview.port 超出合法端口范围: %d", c.Preview.Port)
	}
	if c.Preview.Port == 0 && rt != "static" {
		c.Preview.Port = 3000
	}

	staticDir, err := validateContractRelPath(c.Preview.StaticDir, "preview.static_dir")
	if err != nil {
		return err
	}
	c.Preview.StaticDir = staticDir

	entry := strings.TrimSpace(c.Preview.Entry)
	if entry != "" {
		first, _, _ := strings.Cut(entry, "/")
		if strings.HasPrefix(entry, "/") || strings.Contains(first, ":") {
			entry, err = validateContractURLPath(c.Preview.Entry, "preview.entry")
		} else {
			entry, err = validateContractRelPath(entry, "preview.entry")
		}
		if err != nil {
			return err
		}
		c.Preview.Entry = entry
	}

	if err := ValidateContractEnv(c.Preview.Env); err != nil {
		return err
	}

	var quickPaths []string
	seen := make(map[string]bool, len(c.Preview.QuickPaths))
	for i, qp := range c.Preview.QuickPaths {
		cleanQP, err := validateContractURLPath(qp, fmt.Sprintf("preview.quick_paths[%d]", i))
		if err != nil {
			return err
		}
		if !seen[cleanQP] {
			seen[cleanQP] = true
			quickPaths = append(quickPaths, cleanQP)
		}
	}
	c.Preview.QuickPaths = quickPaths

	// Healthcheck validation
	if c.Healthcheck.TimeoutSec < 0 || c.Healthcheck.TimeoutSec > maxADEHealthTimeoutSec {
		return fmt.Errorf("healthcheck.timeout_sec 超出允许范围 (0..%d): %d", maxADEHealthTimeoutSec, c.Healthcheck.TimeoutSec)
	}
	if c.Healthcheck.Path != "" {
		hcPath, err := validateContractURLPath(c.Healthcheck.Path, "healthcheck.path")
		if err != nil {
			return err
		}
		c.Healthcheck.Path = hcPath
	}
	for _, st := range c.Healthcheck.ExpectStatus {
		if st < 100 || st > 599 {
			return fmt.Errorf("healthcheck.expect_status 包含非法 HTTP 状态码: %d", st)
		}
	}

	// Verify validation
	for i, cmd := range c.Verify.Commands {
		if _, err := ParseCommandArgv(cmd); err != nil {
			return fmt.Errorf("verify.commands[%d] 非法: %w", i, err)
		}
		c.Verify.Commands[i] = strings.TrimSpace(cmd)
	}
	c.Verify.AutoTestSuite = strings.TrimSpace(c.Verify.AutoTestSuite)
	if strings.ContainsAny(c.Verify.AutoTestSuite, "\x00\r\n/\\") {
		return fmt.Errorf("verify.autotest_suite 包含非法字符: %q", c.Verify.AutoTestSuite)
	}

	// High-risk paths validation
	cleanedRisk := make([]string, 0, len(c.HighRiskPaths))
	for i, pat := range c.HighRiskPaths {
		cp, err := validateContractRelPath(pat, fmt.Sprintf("high_risk_paths[%d]", i))
		if err != nil {
			return err
		}
		if cp != "" {
			cleanedRisk = append(cleanedRisk, cp)
		}
	}
	c.HighRiskPaths = cleanedRisk
	return nil
}

// ParseADEContract parses and validates raw YAML bytes of .webuddy/ade.yaml.
func ParseADEContract(raw []byte) (ADEContract, error) {
	if len(raw) == 0 {
		return ADEContract{}, errors.New(".webuddy/ade.yaml 为空")
	}
	if len(raw) > maxADEContractBytes {
		return ADEContract{}, fmt.Errorf(".webuddy/ade.yaml 体积超限 (%d bytes)", len(raw))
	}
	var c ADEContract
	if err := yaml.Unmarshal(raw, &c); err != nil {
		return ADEContract{}, fmt.Errorf("解析 .webuddy/ade.yaml 失败: %w", err)
	}
	if err := ValidateADEContract(&c); err != nil {
		return ADEContract{}, err
	}
	return c, nil
}

func resolveSafeRootDir(rootDir string) (string, string, error) {
	trimmed := strings.TrimSpace(rootDir)
	if trimmed == "" {
		return "", "", errors.New("repository root directory is empty")
	}
	absRoot, err := filepath.Abs(trimmed)
	if err != nil {
		return "", "", err
	}
	info, err := os.Lstat(absRoot)
	if err != nil {
		return "", "", err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return "", "", errors.New("快照或仓库根目录必须为真实目录，禁止符号链接")
	}
	evalRoot, err := filepath.EvalSymlinks(absRoot)
	if err != nil {
		return "", "", err
	}
	return absRoot, evalRoot, nil
}

// LoadADEContract loads and validates .webuddy/ade.yaml from rootDir, failing closed
// on symlinks escaping rootDir, non-regular files, or invalid contract fields.
// Returns (zero, false, nil) when .webuddy/ade.yaml does not exist.
func LoadADEContract(rootDir string) (ADEContract, bool, error) {
	absRoot, evalRoot, err := resolveSafeRootDir(rootDir)
	if err != nil {
		return ADEContract{}, false, err
	}

	dotWebuddy := filepath.Join(absRoot, ".webuddy")
	dwInfo, err := os.Lstat(dotWebuddy)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return ADEContract{}, false, nil
		}
		return ADEContract{}, false, err
	}
	if dwInfo.Mode()&os.ModeSymlink != 0 || !dwInfo.IsDir() {
		return ADEContract{}, true, errors.New(".webuddy 必须为真实目录，禁止符号链接")
	}

	yamlPath := filepath.Join(dotWebuddy, "ade.yaml")
	yInfo, err := os.Lstat(yamlPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return ADEContract{}, false, nil
		}
		return ADEContract{}, true, err
	}
	if yInfo.Mode()&os.ModeSymlink != 0 || !yInfo.Mode().IsRegular() {
		return ADEContract{}, true, errors.New(".webuddy/ade.yaml 必须为普通文件，禁止符号链接")
	}
	if yInfo.Size() > maxADEContractBytes {
		return ADEContract{}, true, fmt.Errorf(".webuddy/ade.yaml 体积超限 (%d bytes)", yInfo.Size())
	}
	evalYaml, err := filepath.EvalSymlinks(yamlPath)
	if err != nil || !isPathWithinEvalRoot(evalYaml, evalRoot) {
		return ADEContract{}, true, errors.New(".webuddy/ade.yaml 路径逃逸出仓库/快照根目录")
	}
	raw, err := os.ReadFile(evalYaml)
	if err != nil {
		return ADEContract{}, true, err
	}
	contract, err := ParseADEContract(raw)
	if err != nil {
		return ADEContract{}, true, err
	}
	return contract, true, nil
}

// MatchHighRiskGlob deterministically matches a single glob/prefix rule against a slash-normalized relative file path.
func MatchHighRiskGlob(pattern, filePath string) bool {
	p := strings.TrimPrefix(filepath.ToSlash(filepath.Clean(strings.TrimSpace(pattern))), "./")
	f := strings.TrimPrefix(filepath.ToSlash(filepath.Clean(strings.TrimSpace(filePath))), "./")
	if p == "" || p == "." || f == "" || f == "." {
		return false
	}
	if strings.HasPrefix(p, "**/") {
		sub := strings.TrimPrefix(p, "**/")
		if MatchHighRiskGlob(sub, f) {
			return true
		}
		parts := strings.Split(f, "/")
		for i := 1; i < len(parts); i++ {
			if MatchHighRiskGlob(sub, strings.Join(parts[i:], "/")) {
				return true
			}
		}
		return false
	}
	if strings.HasSuffix(p, "/**") {
		prefix := strings.TrimSuffix(p, "**")
		return strings.HasPrefix(f, prefix) || f == strings.TrimSuffix(prefix, "/")
	}
	if strings.HasSuffix(p, "/*") {
		prefix := strings.TrimSuffix(p, "*")
		return strings.HasPrefix(f, prefix) && !strings.Contains(strings.TrimPrefix(f, prefix), "/")
	}
	if strings.Contains(p, "/**/") {
		segs := strings.SplitN(p, "/**/", 2)
		pre := segs[0]
		post := segs[1]
		if !strings.HasPrefix(f, pre+"/") && f != pre {
			return false
		}
		rest := strings.TrimPrefix(f, pre+"/")
		if MatchHighRiskGlob(post, rest) {
			return true
		}
		parts := strings.Split(rest, "/")
		for i := 1; i < len(parts); i++ {
			if MatchHighRiskGlob(post, strings.Join(parts[i:], "/")) {
				return true
			}
		}
		return false
	}
	if ok, err := filepath.Match(p, f); err == nil && ok {
		return true
	}
	if !strings.ContainsAny(p, "*?[") && strings.HasSuffix(pattern, "/") {
		return strings.HasPrefix(f, p+"/")
	}
	return false
}

// MatchHighRiskPaths deterministically matches changed files against ade.yaml high_risk_paths.
// Returns sorted unique hit file paths and a map of file -> first matched rule pattern.
func MatchHighRiskPaths(patterns []string, files []string) ([]string, map[string]string) {
	if len(patterns) == 0 || len(files) == 0 {
		return nil, nil
	}
	seen := make(map[string]bool)
	matched := make(map[string]string)
	var hits []string
	for _, rawFile := range files {
		cf := strings.TrimPrefix(filepath.ToSlash(filepath.Clean(strings.TrimSpace(rawFile))), "./")
		if cf == "" || cf == "." || seen[cf] {
			continue
		}
		for _, pat := range patterns {
			if MatchHighRiskGlob(pat, cf) {
				seen[cf] = true
				matched[cf] = strings.TrimSpace(pat)
				hits = append(hits, cf)
				break
			}
		}
	}
	sort.Strings(hits)
	return hits, matched
}

type adePkgJSON struct {
	Name            string            `json:"name"`
	Scripts         map[string]string `json:"scripts"`
	Dependencies    map[string]string `json:"dependencies"`
	DevDependencies map[string]string `json:"devDependencies"`
}

func (p adePkgJSON) hasDep(name string) bool {
	if _, ok := p.Dependencies[name]; ok {
		return true
	}
	if _, ok := p.DevDependencies[name]; ok {
		return true
	}
	return false
}

func readSafeRegularInRoot(absRoot, evalRoot, rel string, maxBytes int64) ([]byte, bool) {
	clean, err := validateContractRelPath(rel, "file")
	if err != nil || clean == "" {
		return nil, false
	}
	full := filepath.Join(absRoot, filepath.FromSlash(clean))
	info, err := os.Lstat(full)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return nil, false
	}
	if maxBytes > 0 && info.Size() > maxBytes {
		return nil, false
	}
	evalPath, err := filepath.EvalSymlinks(full)
	if err != nil || !isPathWithinEvalRoot(evalPath, evalRoot) {
		return nil, false
	}
	raw, err := os.ReadFile(evalPath)
	if err != nil {
		return nil, false
	}
	return raw, true
}

func hasSafeFileInRoot(absRoot, evalRoot, rel string) bool {
	clean, err := validateContractRelPath(rel, "file")
	if err != nil || clean == "" {
		return false
	}
	full := filepath.Join(absRoot, filepath.FromSlash(clean))
	info, err := os.Lstat(full)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return false
	}
	evalPath, err := filepath.EvalSymlinks(full)
	return err == nil && isPathWithinEvalRoot(evalPath, evalRoot)
}

func hasSafeDirInRoot(absRoot, evalRoot, rel string) bool {
	clean, err := validateContractRelPath(rel, "dir")
	if err != nil || clean == "" {
		return false
	}
	full := filepath.Join(absRoot, filepath.FromSlash(clean))
	info, err := os.Lstat(full)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return false
	}
	evalPath, err := filepath.EvalSymlinks(full)
	return err == nil && isPathWithinEvalRoot(evalPath, evalRoot)
}

func firstSafeFile(absRoot, evalRoot string, candidates ...string) string {
	for _, c := range candidates {
		if hasSafeFileInRoot(absRoot, evalRoot, c) {
			return c
		}
	}
	return ""
}

// DiscoverStaticQuickPaths lists top-level HTML entrypoints for previews without explicit routes.
// When public/index.html exists it scans only public/; otherwise it checks public/ and the root directory.
func DiscoverStaticQuickPaths(root string) []string {
	absRoot, evalRoot, err := resolveSafeRootDir(root)
	if err != nil {
		return []string{"/"}
	}
	return detectQuickPathsForContract(absRoot, evalRoot)
}

// DiscoverStaticQuickPathsInDir lists top-level HTML entrypoints relative to the served static directory.
func DiscoverStaticQuickPathsInDir(root, staticDir string) []string {
	absRoot, evalRoot, err := resolveSafeRootDir(root)
	if err != nil {
		return []string{"/"}
	}
	rel, err := validateContractRelPath(staticDir, "preview.static_dir")
	if err != nil {
		return []string{"/"}
	}
	if rel == "" {
		rel = "."
	}
	return discoverQuickPathsInDirs(absRoot, evalRoot, rel)
}

func detectQuickPathsForContract(absRoot, evalRoot string) []string {
	if hasSafeFileInRoot(absRoot, evalRoot, "public/index.html") {
		return discoverQuickPathsInDirs(absRoot, evalRoot, "public")
	}
	return discoverQuickPathsInDirs(absRoot, evalRoot, "public", ".")
}

func discoverQuickPathsInDirs(absRoot, evalRoot string, dirs ...string) []string {
	const maxPages = 32
	paths := []string{"/"}
	seen := make(map[string]bool)
	for _, dir := range dirs {
		if !hasSafeDirInRoot(absRoot, evalRoot, dir) {
			continue
		}
		entries, err := os.ReadDir(filepath.Join(absRoot, dir))
		if err != nil {
			continue
		}
		// ReadDir sorts by name. Limit each directory before merging multiple directories.
		count := 0
		for _, entry := range entries {
			name := entry.Name()
			lower := strings.ToLower(name)
			if !strings.HasSuffix(lower, ".html") || strings.HasPrefix(name, ".") || seen[name] {
				continue
			}
			if lower == "index.html" || adeErrorPageRe.MatchString(lower) {
				continue
			}
			path := "/" + url.PathEscape(name)
			if _, err := validateContractURLPath(path, "preview.quick_paths"); err != nil || !hasSafeFileInRoot(absRoot, evalRoot, filepath.Join(dir, name)) {
				continue
			}
			seen[name] = true
			paths = append(paths, path)
			count++
			if count == maxPages {
				break
			}
		}
	}
	sort.Strings(paths[1:])
	return paths[:min(len(paths), maxPages+1)]
}

func resolveSafeNodeStartCommand(absRoot, evalRoot string, pkg adePkgJSON) string {
	if start := strings.TrimSpace(pkg.Scripts["start"]); start != "" {
		fields := strings.Fields(start)
		if len(fields) == 2 && fields[0] == "node" && adeSafeTokenRe.MatchString(fields[1]) && !strings.HasPrefix(fields[1], "/") && !hasRawParentTraversal(fields[1]) {
			return "node " + fields[1]
		}
		if _, err := ParseCommandArgv("npm start"); err == nil {
			return "npm start"
		}
	}
	if strings.TrimSpace(pkg.Scripts["dev"]) != "" {
		return "npm run dev"
	}
	if hasSafeFileInRoot(absRoot, evalRoot, "server/index.js") {
		return "node server/index.js"
	}
	if hasSafeFileInRoot(absRoot, evalRoot, "server.js") {
		return "node server.js"
	}
	return ""
}

// DetectADEContractPreset implements L2 zero-config framework preset detection over snapDir.
// Supported presets: node_server, vite_spa, webpack_spa, nextjs, nuxt, sveltekit, astro, python_web, go_web, static_html.
func DetectADEContractPreset(snapDir string) (ADEContract, ADEPresetMatch, error) {
	absRoot, evalRoot, err := resolveSafeRootDir(snapDir)
	if err != nil {
		return ADEContract{}, ADEPresetMatch{}, err
	}

	var pkg adePkgJSON
	hasPkg := false
	if rawPkg, ok := readSafeRegularInRoot(absRoot, evalRoot, "package.json", 4<<20); ok {
		if json.Unmarshal(rawPkg, &pkg) == nil {
			hasPkg = true
		}
	}

	quickPaths := detectQuickPathsForContract(absRoot, evalRoot)
	var verifyCmds []string
	if hasPkg && strings.TrimSpace(pkg.Scripts["test"]) != "" && !strings.Contains(pkg.Scripts["test"], "no test specified") {
		verifyCmds = []string{"npm test"}
	}

	baseHealth := ADEHealthcheckSpec{
		Path:         "/",
		TimeoutSec:   30,
		ExpectStatus: []int{200, 302},
	}

	// 1. Next.js
	if cfg := firstSafeFile(absRoot, evalRoot, "next.config.js", "next.config.mjs", "next.config.ts", "next.config.cjs"); cfg != "" || (hasPkg && pkg.hasDep("next")) {
		detected := []string{}
		if hasPkg {
			detected = append(detected, "package.json")
		}
		if cfg != "" {
			detected = append(detected, cfg)
		}
		var buildCmds []string
		cmd := "npm run dev"
		if hasPkg && strings.TrimSpace(pkg.Scripts["build"]) != "" {
			buildCmds = []string{"npm run build"}
			cmd = "npm start"
		}
		if start := resolveSafeNodeStartCommand(absRoot, evalRoot, pkg); start != "" && len(buildCmds) == 0 {
			cmd = start
		}
		contract := ADEContract{
			Version:     ADEContractSchemaVersion,
			Build:       ADEBuildSpec{Commands: buildCmds, TimeoutSec: 180},
			Preview:     ADEPreviewSpec{Runtime: "node", Command: cmd, Port: 3000, Env: map[string]string{"NODE_ENV": "development"}, QuickPaths: quickPaths},
			Healthcheck: baseHealth,
			Verify:      ADEVerifySpec{Commands: verifyCmds, AutoTestSuite: "smoke"},
		}
		_ = ValidateADEContract(&contract)
		return contract, ADEPresetMatch{Preset: "nextjs", Confidence: "high", Reason: "检测到 Next.js 配置/依赖", DetectedFiles: detected}, nil
	}

	// 2. Nuxt
	if cfg := firstSafeFile(absRoot, evalRoot, "nuxt.config.ts", "nuxt.config.js", "nuxt.config.mjs"); cfg != "" || (hasPkg && pkg.hasDep("nuxt")) {
		detected := []string{}
		if hasPkg {
			detected = append(detected, "package.json")
		}
		if cfg != "" {
			detected = append(detected, cfg)
		}
		var buildCmds []string
		cmd := "npm run dev"
		if hasPkg && strings.TrimSpace(pkg.Scripts["build"]) != "" {
			buildCmds = []string{"npm run build"}
			if hasSafeFileInRoot(absRoot, evalRoot, ".output/server/index.mjs") || strings.TrimSpace(pkg.Scripts["start"]) == "" {
				cmd = "node .output/server/index.mjs"
			} else {
				cmd = "npm start"
			}
		}
		contract := ADEContract{
			Version:     ADEContractSchemaVersion,
			Build:       ADEBuildSpec{Commands: buildCmds, TimeoutSec: 180},
			Preview:     ADEPreviewSpec{Runtime: "node", Command: cmd, Port: 3000, Env: map[string]string{"NODE_ENV": "development"}, QuickPaths: quickPaths},
			Healthcheck: baseHealth,
			Verify:      ADEVerifySpec{Commands: verifyCmds, AutoTestSuite: "smoke"},
		}
		_ = ValidateADEContract(&contract)
		return contract, ADEPresetMatch{Preset: "nuxt", Confidence: "high", Reason: "检测到 Nuxt 配置/依赖", DetectedFiles: detected}, nil
	}

	// 3. SvelteKit
	if cfg := firstSafeFile(absRoot, evalRoot, "svelte.config.js", "svelte.config.mjs", "svelte.config.ts"); cfg != "" || (hasPkg && pkg.hasDep("@sveltejs/kit")) {
		detected := []string{}
		if hasPkg {
			detected = append(detected, "package.json")
		}
		if cfg != "" {
			detected = append(detected, cfg)
		}
		var buildCmds []string
		cmd := "npm run dev"
		port := 5173
		if hasPkg && strings.TrimSpace(pkg.Scripts["build"]) != "" {
			buildCmds = []string{"npm run build"}
			if strings.TrimSpace(pkg.Scripts["preview"]) != "" {
				cmd = "npm run preview"
				port = 4173
			} else if strings.TrimSpace(pkg.Scripts["start"]) != "" {
				cmd = "npm start"
				port = 3000
			}
		}
		contract := ADEContract{
			Version:     ADEContractSchemaVersion,
			Build:       ADEBuildSpec{Commands: buildCmds, TimeoutSec: 180},
			Preview:     ADEPreviewSpec{Runtime: "node", Command: cmd, Port: port, Env: map[string]string{"NODE_ENV": "development"}, QuickPaths: quickPaths},
			Healthcheck: baseHealth,
			Verify:      ADEVerifySpec{Commands: verifyCmds, AutoTestSuite: "smoke"},
		}
		_ = ValidateADEContract(&contract)
		return contract, ADEPresetMatch{Preset: "sveltekit", Confidence: "high", Reason: "检测到 SvelteKit 配置/依赖", DetectedFiles: detected}, nil
	}

	// 4. Astro
	if cfg := firstSafeFile(absRoot, evalRoot, "astro.config.mjs", "astro.config.js", "astro.config.ts"); cfg != "" || (hasPkg && pkg.hasDep("astro")) {
		detected := []string{}
		if hasPkg {
			detected = append(detected, "package.json")
		}
		if cfg != "" {
			detected = append(detected, cfg)
		}
		var buildCmds []string
		if !hasSafeFileInRoot(absRoot, evalRoot, "dist/index.html") && hasPkg && strings.TrimSpace(pkg.Scripts["build"]) != "" {
			buildCmds = []string{"npm run build"}
		}
		contract := ADEContract{
			Version:     ADEContractSchemaVersion,
			Build:       ADEBuildSpec{Commands: buildCmds, TimeoutSec: 120},
			Preview:     ADEPreviewSpec{Runtime: "static", StaticDir: "dist", Entry: "index.html", QuickPaths: discoverQuickPathsInDirs(absRoot, evalRoot, "dist")},
			Healthcheck: baseHealth,
			Verify:      ADEVerifySpec{Commands: verifyCmds, AutoTestSuite: "smoke"},
		}
		_ = ValidateADEContract(&contract)
		return contract, ADEPresetMatch{Preset: "astro", Confidence: "high", Reason: "检测到 Astro 配置/依赖", DetectedFiles: detected}, nil
	}

	// 5. Vite SPA
	if cfg := firstSafeFile(absRoot, evalRoot, "vite.config.ts", "vite.config.js", "vite.config.mjs", "vite.config.mts"); cfg != "" || (hasPkg && pkg.hasDep("vite")) {
		detected := []string{}
		if hasPkg {
			detected = append(detected, "package.json")
		}
		if cfg != "" {
			detected = append(detected, cfg)
		}
		var buildCmds []string
		if !hasSafeFileInRoot(absRoot, evalRoot, "dist/index.html") && hasPkg && strings.TrimSpace(pkg.Scripts["build"]) != "" {
			buildCmds = []string{"npm run build"}
		}
		contract := ADEContract{
			Version:     ADEContractSchemaVersion,
			Build:       ADEBuildSpec{Commands: buildCmds, TimeoutSec: 120},
			Preview:     ADEPreviewSpec{Runtime: "static", StaticDir: "dist", Entry: "index.html", QuickPaths: discoverQuickPathsInDirs(absRoot, evalRoot, "dist")},
			Healthcheck: baseHealth,
			Verify:      ADEVerifySpec{Commands: verifyCmds, AutoTestSuite: "smoke"},
		}
		_ = ValidateADEContract(&contract)
		return contract, ADEPresetMatch{Preset: "vite_spa", Confidence: "high", Reason: "检测到 Vite SPA 配置/依赖", DetectedFiles: detected}, nil
	}

	// 6. Webpack SPA
	if cfg := firstSafeFile(absRoot, evalRoot, "webpack.config.js", "webpack.config.ts", "webpack.config.mjs"); cfg != "" || (hasPkg && pkg.hasDep("webpack")) {
		detected := []string{}
		if hasPkg {
			detected = append(detected, "package.json")
		}
		if cfg != "" {
			detected = append(detected, cfg)
		}
		staticDir := "dist"
		if hasSafeDirInRoot(absRoot, evalRoot, "build") && !hasSafeDirInRoot(absRoot, evalRoot, "dist") {
			staticDir = "build"
		}
		var buildCmds []string
		if !hasSafeFileInRoot(absRoot, evalRoot, staticDir+"/index.html") && hasPkg && strings.TrimSpace(pkg.Scripts["build"]) != "" {
			buildCmds = []string{"npm run build"}
		}
		contract := ADEContract{
			Version:     ADEContractSchemaVersion,
			Build:       ADEBuildSpec{Commands: buildCmds, TimeoutSec: 120},
			Preview:     ADEPreviewSpec{Runtime: "static", StaticDir: staticDir, Entry: "index.html", QuickPaths: discoverQuickPathsInDirs(absRoot, evalRoot, staticDir)},
			Healthcheck: baseHealth,
			Verify:      ADEVerifySpec{Commands: verifyCmds, AutoTestSuite: "smoke"},
		}
		_ = ValidateADEContract(&contract)
		return contract, ADEPresetMatch{Preset: "webpack_spa", Confidence: "high", Reason: "检测到 Webpack SPA 配置/依赖", DetectedFiles: detected}, nil
	}

	// 7. Node Server (Express / Koa / Fastify)
	if hasPkg || hasSafeFileInRoot(absRoot, evalRoot, "server/index.js") || hasSafeFileInRoot(absRoot, evalRoot, "server.js") {
		startCmd := resolveSafeNodeStartCommand(absRoot, evalRoot, pkg)
		if startCmd != "" {
			detected := []string{}
			if hasPkg {
				detected = append(detected, "package.json")
			}
			if hasSafeFileInRoot(absRoot, evalRoot, "server/index.js") {
				detected = append(detected, "server/index.js")
			} else if hasSafeFileInRoot(absRoot, evalRoot, "server.js") {
				detected = append(detected, "server.js")
			}
			var seed ADESeedSpec
			if hasSafeFileInRoot(absRoot, evalRoot, "scripts/seed_demo.js") {
				seed.Commands = []string{"node scripts/seed_demo.js"}
				detected = append(detected, "scripts/seed_demo.js")
			}
			var buildCmds []string
			if hasPkg && strings.TrimSpace(pkg.Scripts["build"]) != "" {
				buildCmds = []string{"npm run build"}
			}
			contract := ADEContract{
				Version:     ADEContractSchemaVersion,
				Build:       ADEBuildSpec{Commands: buildCmds, TimeoutSec: 120},
				Seed:        seed,
				Preview:     ADEPreviewSpec{Runtime: "node", Command: startCmd, Port: 3000, Env: map[string]string{"NODE_ENV": "development"}, QuickPaths: quickPaths},
				Healthcheck: baseHealth,
				Verify:      ADEVerifySpec{Commands: verifyCmds, AutoTestSuite: "smoke"},
			}
			_ = ValidateADEContract(&contract)
			return contract, ADEPresetMatch{Preset: "node_server", Confidence: "high", Reason: "检测到 Node.js 服务端应用入口", DetectedFiles: detected}, nil
		}
	}

	// 8. Python Web
	if hasSafeFileInRoot(absRoot, evalRoot, "requirements.txt") || hasSafeFileInRoot(absRoot, evalRoot, "pyproject.toml") {
		entry := firstSafeFile(absRoot, evalRoot, "app.py", "main.py", "manage.py")
		if entry != "" {
			detected := []string{entry}
			if hasSafeFileInRoot(absRoot, evalRoot, "requirements.txt") {
				detected = append(detected, "requirements.txt")
			}
			if hasSafeFileInRoot(absRoot, evalRoot, "pyproject.toml") {
				detected = append(detected, "pyproject.toml")
			}
			cmd := "python3 " + entry
			if entry == "manage.py" {
				cmd = "python3 manage.py runserver 127.0.0.1:8000"
			}
			var pyVerify []string
			if hasSafeDirInRoot(absRoot, evalRoot, "tests") {
				pyVerify = []string{"pytest"}
			}
			contract := ADEContract{
				Version:     ADEContractSchemaVersion,
				Preview:     ADEPreviewSpec{Runtime: "python", Command: cmd, Port: 8000, QuickPaths: quickPaths},
				Healthcheck: baseHealth,
				Verify:      ADEVerifySpec{Commands: pyVerify, AutoTestSuite: "smoke"},
			}
			_ = ValidateADEContract(&contract)
			return contract, ADEPresetMatch{Preset: "python_web", Confidence: "medium", Reason: "检测到 Python Web 项目入口", DetectedFiles: detected}, nil
		}
	}

	// 9. Go Web
	if hasSafeFileInRoot(absRoot, evalRoot, "go.mod") {
		var goCmd string
		detected := []string{"go.mod"}
		if hasSafeFileInRoot(absRoot, evalRoot, "main.go") {
			goCmd = "go run ."
			detected = append(detected, "main.go")
		} else if hasSafeDirInRoot(absRoot, evalRoot, "cmd") {
			if entries, rErr := os.ReadDir(filepath.Join(absRoot, "cmd")); rErr == nil {
				for _, e := range entries {
					if e.IsDir() && hasSafeFileInRoot(absRoot, evalRoot, "cmd/"+e.Name()+"/main.go") {
						goCmd = "go run ./cmd/" + e.Name()
						detected = append(detected, "cmd/"+e.Name()+"/main.go")
						break
					}
				}
			}
		}
		if goCmd != "" {
			contract := ADEContract{
				Version:     ADEContractSchemaVersion,
				Preview:     ADEPreviewSpec{Runtime: "go", Command: goCmd, Port: 8080, QuickPaths: quickPaths},
				Healthcheck: baseHealth,
				Verify:      ADEVerifySpec{Commands: []string{"go test ./..."}, AutoTestSuite: "smoke"},
			}
			_ = ValidateADEContract(&contract)
			return contract, ADEPresetMatch{Preset: "go_web", Confidence: "medium", Reason: "检测到 Go HTTP 服务入口", DetectedFiles: detected}, nil
		}
	}

	// 10. Static HTML fallback
	if hasSafeFileInRoot(absRoot, evalRoot, "public/index.html") {
		contract := ADEContract{
			Version:     ADEContractSchemaVersion,
			Preview:     ADEPreviewSpec{Runtime: "static", StaticDir: "public", Entry: "index.html", QuickPaths: discoverQuickPathsInDirs(absRoot, evalRoot, "public")},
			Healthcheck: baseHealth,
		}
		_ = ValidateADEContract(&contract)
		return contract, ADEPresetMatch{Preset: "static_html", Confidence: "high", Reason: "检测到 public/index.html 静态站点", DetectedFiles: []string{"public/index.html"}}, nil
	}
	if hasSafeFileInRoot(absRoot, evalRoot, "index.html") {
		contract := ADEContract{
			Version:     ADEContractSchemaVersion,
			Preview:     ADEPreviewSpec{Runtime: "static", StaticDir: ".", Entry: "index.html", QuickPaths: discoverQuickPathsInDirs(absRoot, evalRoot, ".")},
			Healthcheck: baseHealth,
		}
		_ = ValidateADEContract(&contract)
		return contract, ADEPresetMatch{Preset: "static_html", Confidence: "high", Reason: "检测到根目录 index.html 静态站点", DetectedFiles: []string{"index.html"}}, nil
	}

	return ADEContract{}, ADEPresetMatch{}, errors.New("未检测到受支持的项目入口或静态页面 (L2 preset)")
}

// RenderADEContractYAML serializes an ADEContract with optional preset header comment.
func RenderADEContractYAML(contract ADEContract, headerComment string) (string, error) {
	if err := ValidateADEContract(&contract); err != nil {
		return "", err
	}
	raw, err := yaml.Marshal(contract)
	if err != nil {
		return "", err
	}
	var buf bytes.Buffer
	if strings.TrimSpace(headerComment) != "" {
		for _, ln := range strings.Split(strings.TrimSpace(headerComment), "\n") {
			buf.WriteString("# ")
			buf.WriteString(strings.TrimSpace(strings.TrimPrefix(ln, "#")))
			buf.WriteByte('\n')
		}
	}
	buf.Write(raw)
	return buf.String(), nil
}

// writeADEContractAtomically writes yamlText to <repoDir>/.webuddy/ade.yaml safely with 0644 permissions.
func writeADEContractAtomically(repoDir, yamlText string) (string, error) {
	absRoot, evalRoot, err := resolveSafeRootDir(repoDir)
	if err != nil {
		return "", err
	}
	dotWebuddy := filepath.Join(absRoot, ".webuddy")
	if info, lErr := os.Lstat(dotWebuddy); lErr == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return "", errors.New(".webuddy 必须为真实目录，禁止符号链接")
		}
	} else if errors.Is(lErr, os.ErrNotExist) {
		if mkErr := os.MkdirAll(dotWebuddy, 0o755); mkErr != nil {
			return "", mkErr
		}
	} else {
		return "", lErr
	}
	evalDW, err := filepath.EvalSymlinks(dotWebuddy)
	if err != nil || !isPathWithinEvalRoot(evalDW, evalRoot) {
		return "", errors.New(".webuddy 目录路径逃逸出仓库根目录")
	}

	targetPath := filepath.Join(evalDW, "ade.yaml")
	if info, lErr := os.Lstat(targetPath); lErr == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			return "", errors.New(".webuddy/ade.yaml 存在且为符号链接或非普通文件，拒绝覆盖")
		}
	}

	tmp, err := os.CreateTemp(evalDW, ".ade.yaml.tmp-*")
	if err != nil {
		return "", err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if _, err := io.WriteString(tmp, yamlText); err != nil {
		_ = tmp.Close()
		return "", err
	}
	if err := tmp.Chmod(0o644); err != nil {
		_ = tmp.Close()
		return "", err
	}
	if err := tmp.Close(); err != nil {
		return "", err
	}
	if err := os.Rename(tmpName, targetPath); err != nil {
		return "", err
	}
	cleanup = false
	return targetPath, nil
}

// ExportADEContractYAML validates and atomically writes an L2-detected contract to .webuddy/ade.yaml.
func ExportADEContractYAML(repoDir string, contract ADEContract, preset string) (string, string, error) {
	header := "Generated from L2 preset: " + strings.TrimSpace(preset)
	if strings.TrimSpace(preset) == "" {
		header = "Generated from L2 preset: custom"
	}
	yamlText, err := RenderADEContractYAML(contract, header)
	if err != nil {
		return "", "", err
	}
	writtenPath, err := writeADEContractAtomically(repoDir, yamlText)
	if err != nil {
		return "", "", err
	}
	return writtenPath, yamlText, nil
}

// GenerateADEContractOptions configures TMH/Agent-assisted L1 contract synthesis.
type GenerateADEContractOptions struct {
	Persist      bool
	RefineFn     func(ctx context.Context, prompt string) (string, error)
	TMHInspectFn func(ctx context.Context, repoDir string) (highRiskPaths []string, quickPaths []string, summary string, err error)
}

func discoverDefaultHighRiskPaths(absRoot, evalRoot string) []string {
	candidates := []struct {
		checkPath string
		isDir     bool
		pattern   string
	}{
		{"internal/auth", true, "internal/auth/**"},
		{"server/auth", true, "server/auth/**"},
		{"migrations", true, "migrations/**"},
		{"server/security.js", false, "server/security*"},
		{"server/security.ts", false, "server/security*"},
		{"internal/repo/models.go", false, "internal/repo/models.go"},
	}
	seen := map[string]bool{}
	var out []string
	for _, c := range candidates {
		ok := false
		if c.isDir {
			ok = hasSafeDirInRoot(absRoot, evalRoot, c.checkPath)
		} else {
			ok = hasSafeFileInRoot(absRoot, evalRoot, c.checkPath)
		}
		if ok && !seen[c.pattern] {
			seen[c.pattern] = true
			out = append(out, c.pattern)
		}
	}
	return out
}

// GenerateADEContract synthesizes a validated L1 ADEContract using L2 detection,
// repository high-risk path discovery, and optional TMH/LLM refinement.
func GenerateADEContract(ctx context.Context, repoDir string, opts GenerateADEContractOptions) (ADEContract, ADEPresetMatch, string, string, error) {
	absRoot, evalRoot, err := resolveSafeRootDir(repoDir)
	if err != nil {
		return ADEContract{}, ADEPresetMatch{}, "", "", err
	}

	contract, match, err := DetectADEContractPreset(absRoot)
	if err != nil {
		// Minimal fallback when repository has no recognized entrypoint yet.
		contract = ADEContract{
			Version: ADEContractSchemaVersion,
			Preview: ADEPreviewSpec{
				Runtime:    "static",
				StaticDir:  ".",
				Entry:      "index.html",
				QuickPaths: []string{"/"},
			},
			Healthcheck: ADEHealthcheckSpec{
				Path:         "/",
				TimeoutSec:   30,
				ExpectStatus: []int{200, 302},
			},
		}
		match = ADEPresetMatch{
			Preset:     "static_html",
			Confidence: "low",
			Reason:     "未检测到特定框架入口，生成默认静态预览契约",
		}
	}

	if riskPaths := discoverDefaultHighRiskPaths(absRoot, evalRoot); len(riskPaths) > 0 {
		contract.HighRiskPaths = riskPaths
	}

	var tmhSummary string
	if opts.TMHInspectFn != nil {
		if tmhRisks, tmhQuick, summary, tErr := opts.TMHInspectFn(ctx, absRoot); tErr == nil {
			tmhSummary = strings.TrimSpace(summary)
			if len(tmhRisks) > 0 {
				seenRisk := map[string]bool{}
				for _, p := range contract.HighRiskPaths {
					seenRisk[p] = true
				}
				for _, r := range tmhRisks {
					norm, nErr := validateContractRelPath(r, "high_risk_paths")
					if nErr == nil && norm != "" && !seenRisk[norm] {
						seenRisk[norm] = true
						contract.HighRiskPaths = append(contract.HighRiskPaths, norm)
					}
				}
			}
			if len(tmhQuick) > 0 {
				seenQuick := map[string]bool{}
				for _, q := range contract.Preview.QuickPaths {
					seenQuick[q] = true
				}
				for _, q := range tmhQuick {
					normQ, qErr := validateContractURLPath(q, "preview.quick_paths")
					if qErr == nil && normQ != "" && !seenQuick[normQ] {
						seenQuick[normQ] = true
						contract.Preview.QuickPaths = append(contract.Preview.QuickPaths, normQ)
					}
				}
			}
		}
	}

	if opts.RefineFn != nil {
		baseYAML, _ := RenderADEContractYAML(contract, "")
		tmhBlock := ""
		if tmhSummary != "" {
			tmhBlock = "\nTMH Context:\n" + tmhSummary + "\n"
		}
		prompt := fmt.Sprintf("请基于以下预设检查并完善 .webuddy/ade.yaml（仅输出合法 YAML，version 必须为 1，禁止 shell 元字符或敏感环境变量）：\nPreset: %s\nFiles: %s%s\n\n%s",
			match.Preset, strings.Join(match.DetectedFiles, ", "), tmhBlock, baseYAML)
		if refinedRaw, rErr := opts.RefineFn(ctx, prompt); rErr == nil && strings.TrimSpace(refinedRaw) != "" {
			cleaned := stripYAMLMarkdownFence(refinedRaw)
			if refinedContract, pErr := ParseADEContract([]byte(cleaned)); pErr == nil {
				contract = refinedContract
			}
		}
	}

	yamlText, err := RenderADEContractYAML(contract, "Generated by Webuddy ADE (preset: "+match.Preset+")")
	if err != nil {
		return ADEContract{}, ADEPresetMatch{}, "", "", err
	}
	var writtenPath string
	if opts.Persist {
		writtenPath, err = writeADEContractAtomically(absRoot, yamlText)
		if err != nil {
			return ADEContract{}, ADEPresetMatch{}, "", "", err
		}
	}
	return contract, match, yamlText, writtenPath, nil
}

func stripYAMLMarkdownFence(raw string) string {
	s := strings.TrimSpace(raw)
	if strings.HasPrefix(s, "```") {
		if idx := strings.IndexByte(s, '\n'); idx >= 0 {
			s = s[idx+1:]
		}
		if end := strings.LastIndex(s, "```"); end >= 0 {
			s = s[:end]
		}
	}
	return strings.TrimSpace(s)
}

// ContractDigest returns a deterministic SHA-256 hex digest of a validated ADEContract.
func ContractDigest(c ADEContract) string {
	raw, _ := json.Marshal(c)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}
