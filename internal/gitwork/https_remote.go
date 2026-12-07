package gitwork

import (
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"
	"unicode"
)

var giteeBrowserSections = map[string]bool{
	"tree": true, "blob": true, "pulls": true, "issues": true,
	"commits": true, "releases": true, "tags": true, "branches": true,
	"wikis": true, "raw": true, "edit": true, "blame": true,
}

func normalizeGitCloneInput(raw string) string {
	s := strings.TrimSpace(raw)
	if strings.HasPrefix(strings.ToLower(s), "git clone ") {
		s = strings.TrimSpace(s[len("git clone "):])
	}
	return strings.Trim(strings.TrimSpace(s), "\"'")
}

func validateFlexibleGitHost(hostname string) error {
	h := strings.ToLower(strings.TrimSpace(strings.Trim(hostname, "[]")))
	if h == "" || strings.HasPrefix(h, "-") || strings.Contains(h, "..") {
		return fmt.Errorf("Git 仓库主机名无效")
	}
	if h == "localhost" || strings.HasSuffix(h, ".localhost") ||
		h == "metadata.google.internal" || h == "metadata.goog" || h == "instance-data" {
		return fmt.Errorf("安全策略禁止接入本机或云元数据地址作为 Git 仓库: %s", hostname)
	}
	if ip := net.ParseIP(h); ip != nil {
		if ip.IsLoopback() || ip.IsUnspecified() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsMulticast() {
			return fmt.Errorf("安全策略禁止接入本机回环或云元数据 IP 地址作为 Git 仓库: %s", hostname)
		}
	}
	return nil
}

// FlexibleGitHostScope normalizes an HTTPS or self-hosted LAN HTTP Git host[:port]
// when loose project onboarding is enabled, allowing private LAN IPs while still
// blocking loopback/metadata SSRF, query strings, paths, and embedded credentials.
func FlexibleGitHostScope(raw string) (string, error) {
	s := strings.ToLower(strings.TrimSpace(raw))
	scheme := ""
	if sc, rest, ok := strings.Cut(s, "://"); ok {
		if sc != "https" && sc != "http" {
			return "", errHTTPSHost
		}
		scheme = sc
		s = rest
	}
	s = strings.TrimSuffix(s, "/")
	if s == "" || strings.ContainsAny(s, "/@?#*%[] \t\r\n") {
		return "", errHTTPSHost
	}
	host, port := s, ""
	if strings.Contains(s, ":") {
		h, p, err := net.SplitHostPort(s)
		if err != nil {
			return "", errHTTPSHost
		}
		n, err := strconv.Atoi(p)
		if err != nil || n < 1 || n > 65535 || strconv.Itoa(n) != p {
			return "", errHTTPSHost
		}
		host = h
		if !((scheme == "https" && n == 443) || (scheme == "http" && n == 80) || (scheme == "" && n == 443)) {
			port = p
		}
	}
	if err := validateFlexibleGitHost(host); err != nil {
		return "", err
	}
	if port == "" {
		return host, nil
	}
	return host + ":" + port, nil
}

// normalizeGitHostPath cleans common clueless-user mistakes such as pasting a
// GitHub profile URL (missing repo name), Gitee browser file/tree/PR URLs, or
// GitLab `/-/tree/...` URLs instead of the clone URL.
func normalizeGitHostPath(hostname, path string) (string, error) {
	h := strings.ToLower(strings.TrimSpace(hostname))
	parts := strings.Split(path, "/")
	switch h {
	case "github.com", "www.github.com":
		if len(parts) < 2 {
			return "", fmt.Errorf("GitHub 仓库地址缺少仓库名，正确格式如 https://github.com/owner/repo")
		}
		return parts[0] + "/" + strings.TrimSuffix(parts[1], ".git") + ".git", nil
	case "gitee.com", "www.gitee.com":
		if len(parts) < 2 {
			return "", fmt.Errorf("Gitee 仓库地址缺少仓库名，正确格式如 https://gitee.com/owner/repo")
		}
		if len(parts) > 2 && giteeBrowserSections[strings.ToLower(parts[2])] {
			return parts[0] + "/" + strings.TrimSuffix(parts[1], ".git") + ".git", nil
		}
		return path, nil
	default:
		if idx := strings.Index(path, "/-/"); idx > 0 {
			return strings.TrimSuffix(path[:idx], "/"), nil
		}
		return path, nil
	}
}

// HTTPSRepositoryURL validates a transport URL without identifying the host's
// product. Credentials are requested separately through the Git helper.
func HTTPSRepositoryURL(raw string) (remote, name string, err error) {
	raw = normalizeGitCloneInput(raw)
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || strings.ContainsAny(raw, "\\\t\r\n ") {
		return "", "", fmt.Errorf("请提供不含凭据、查询参数或片段的 HTTPS Git 克隆地址")
	}
	host, err := HTTPSHostScope(u.Host)
	if err != nil {
		return "", "", err
	}
	path := strings.Trim(u.Path, "/")
	if path == "" {
		return "", "", fmt.Errorf("Git 地址缺少仓库路径")
	}
	for _, part := range strings.Split(path, "/") {
		if part == "" || part == "." || part == ".." || strings.IndexFunc(part, unicode.IsControl) >= 0 {
			return "", "", fmt.Errorf("Git 仓库路径无效")
		}
	}
	origPath := path
	path, err = normalizeGitHostPath(u.Hostname(), path)
	if err != nil {
		return "", "", err
	}
	u.Host, u.Path = host, "/"+path
	if path != origPath {
		u.RawPath = ""
	} else if u.RawPath != "" {
		u.RawPath = "/" + strings.Trim(u.RawPath, "/")
	}
	name = strings.TrimSuffix(path[strings.LastIndex(path, "/")+1:], ".git")
	if name == "" {
		return "", "", fmt.Errorf("Git 仓库名称不能为空")
	}
	return u.String(), name, nil
}

// FlexibleGitHTTPURL validates HTTP or HTTPS Git clone URLs including self-hosted
// LAN GitLab/Gitea instances when loose repository onboarding is enabled,
// while still rejecting loopback/metadata SSRF, embedded credentials, query
// parameters, fragments, and path traversal.
func FlexibleGitHTTPURL(raw string) (remote, name string, err error) {
	raw = normalizeGitCloneInput(raw)
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.User != nil || u.RawQuery != "" || u.Fragment != "" || strings.ContainsAny(raw, "\\\t\r\n ") {
		return "", "", fmt.Errorf("请提供不含凭据、查询参数或片段的 HTTP(S) Git 克隆地址")
	}
	hostname := strings.ToLower(strings.TrimSpace(u.Hostname()))
	if err := validateFlexibleGitHost(hostname); err != nil {
		return "", "", err
	}
	port := u.Port()
	host := hostname
	if strings.Contains(hostname, ":") && !strings.HasPrefix(hostname, "[") {
		host = "[" + hostname + "]"
	}
	if port != "" {
		if (u.Scheme == "https" && port == "443") || (u.Scheme == "http" && port == "80") {
			port = ""
		} else {
			host = host + ":" + port
		}
	}
	path := strings.Trim(u.Path, "/")
	if path == "" {
		return "", "", fmt.Errorf("Git 地址缺少仓库路径")
	}
	for _, part := range strings.Split(path, "/") {
		if part == "" || part == "." || part == ".." || strings.IndexFunc(part, unicode.IsControl) >= 0 {
			return "", "", fmt.Errorf("Git 仓库路径无效")
		}
	}
	origPath := path
	path, err = normalizeGitHostPath(hostname, path)
	if err != nil {
		return "", "", err
	}
	u.Scheme = strings.ToLower(u.Scheme)
	u.Host, u.Path = host, "/"+path
	if path != origPath {
		u.RawPath = ""
	} else if u.RawPath != "" {
		u.RawPath = "/" + strings.Trim(u.RawPath, "/")
	}
	name = strings.TrimSuffix(path[strings.LastIndex(path, "/")+1:], ".git")
	if name == "" {
		return "", "", fmt.Errorf("Git 仓库名称不能为空")
	}
	return u.String(), name, nil
}
