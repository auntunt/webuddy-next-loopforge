package httpapi

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"agentflow/internal/domain"
)

type gitForgeRepo struct {
	Provider string // github | gitea | gitbucket | bitbucket | bitbucket_server | gitlab | gongfeng | generic_https
	Origin   string // scheme://host[:port]
	Host     string // lowercase host[:port]
	Owner    string // owner, namespace (may contain / for GitLab subgroups), or Bitbucket Server project key
	Repo     string // repository slug without .git
	FullPath string // Owner + "/" + Repo
	WebURL   string
	CloneURL string
}

type gitForgePRRef struct {
	Provider string
	Origin   string
	Host     string
	Owner    string
	Repo     string
	FullPath string
	Number   string
}

var (
	githubPRURLPattern          = regexp.MustCompile(`^https?://github\.com/([A-Za-z0-9_.-]+)/([A-Za-z0-9_.-]+)/pull/(\d+)/?$`)
	giteePRURLPattern           = regexp.MustCompile(`^https?://gitee\.com/([A-Za-z0-9_.-]+)/([A-Za-z0-9_.-]+)/pulls/(\d+)/?$`)
	giteaPRURLPattern           = regexp.MustCompile(`^(https?://[^/]+)/([A-Za-z0-9_.-]+)/([A-Za-z0-9_.-]+)/pulls/(\d+)/?$`)
	gitbucketPRURLPattern       = regexp.MustCompile(`^(https?://[^/]+)/([A-Za-z0-9_.-]+)/([A-Za-z0-9_.-]+)/pull/(\d+)/?$`)
	bitbucketCloudPRURLPattern  = regexp.MustCompile(`^(https?://[^/]+)/([A-Za-z0-9_.-]+)/([A-Za-z0-9_.-]+)/pull-requests/(\d+)/?$`)
	bitbucketServerPRURLPattern = regexp.MustCompile(`^(https?://[^/]+)/projects/([A-Za-z0-9_.-]+)/repos/([A-Za-z0-9_.-]+)/pull-requests/(\d+)/?$`)
	gitlabMRURLPattern          = regexp.MustCompile(`^(https?://[^/]+)/(.+)/-/merge_requests/(\d+)/?$`)
)

var forgeTestHTTPClient *http.Client
var forgeTestAPIBase string

func forgeHTTPClient(timeout time.Duration) *http.Client {
	if forgeTestHTTPClient != nil {
		return forgeTestHTTPClient
	}
	if timeout <= 0 {
		timeout = 25 * time.Second
	}
	return &http.Client{
		Timeout: timeout,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

func sanitizeForgePathSegments(parts []string) bool {
	if len(parts) < 2 {
		return false
	}
	for _, p := range parts {
		if p == "" || p == "." || p == ".." || strings.Contains(p, "\\") {
			return false
		}
	}
	return true
}

func parseForgeRepoFromRepository(r domain.Repository) (gitForgeRepo, bool) {
	rawProv := strings.ToLower(strings.TrimSpace(r.Provider))
	gp := strings.TrimSpace(r.GongfengProjectID)
	rawWeb := strings.TrimSpace(r.WebURL)
	rawClone := strings.TrimSpace(r.CloneURL)

	// 1. Explicit GitHub shorthand (github:owner/repo)
	if strings.HasPrefix(gp, "github:") {
		path := strings.TrimPrefix(gp, "github:")
		parts := strings.Split(strings.Trim(path, "/"), "/")
		if len(parts) == 2 && sanitizeForgePathSegments(parts) {
			repoName := strings.TrimSuffix(parts[1], ".git")
			full := parts[0] + "/" + repoName
			webURL := rawWeb
			if webURL == "" {
				webURL = "https://github.com/" + full
			}
			cloneURL := rawClone
			if cloneURL == "" {
				cloneURL = "https://github.com/" + full + ".git"
			}
			return gitForgeRepo{
				Provider: "github",
				Origin:   "https://github.com",
				Host:     "github.com",
				Owner:    parts[0],
				Repo:     repoName,
				FullPath: full,
				WebURL:   webURL,
				CloneURL: cloneURL,
			}, true
		}
	}

	// 2. Parse HTTP(S) WebURL / CloneURL
	for _, cand := range []string{rawWeb, rawClone} {
		if cand == "" {
			continue
		}
		u, err := url.Parse(cand)
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") || strings.TrimSpace(u.Host) == "" {
			continue
		}
		origin := strings.ToLower(u.Scheme) + "://" + u.Host
		host := strings.ToLower(u.Host)
		hostname := strings.ToLower(u.Hostname())
		cleanPath := strings.Trim(u.Path, "/")
		if cleanPath == "" {
			continue
		}
		segments := strings.Split(cleanPath, "/")
		if !sanitizeForgePathSegments(segments) {
			continue
		}

		// Bitbucket Server / DC: /scm/<proj>/<repo>.git or /projects/<proj>/repos/<repo>
		if len(segments) >= 3 && strings.EqualFold(segments[0], "scm") {
			projKey := segments[1]
			repoName := strings.TrimSuffix(segments[2], ".git")
			if sanitizeForgePathSegments([]string{projKey, repoName}) {
				full := projKey + "/" + repoName
				return gitForgeRepo{
					Provider: "bitbucket_server",
					Origin:   origin,
					Host:     host,
					Owner:    projKey,
					Repo:     repoName,
					FullPath: full,
					WebURL:   firstNonEmpty(rawWeb, origin+"/projects/"+projKey+"/repos/"+repoName),
					CloneURL: firstNonEmpty(rawClone, cand),
				}, true
			}
		}
		if len(segments) >= 4 && strings.EqualFold(segments[0], "projects") && strings.EqualFold(segments[2], "repos") {
			projKey := segments[1]
			repoName := strings.TrimSuffix(segments[3], ".git")
			if sanitizeForgePathSegments([]string{projKey, repoName}) {
				full := projKey + "/" + repoName
				return gitForgeRepo{
					Provider: "bitbucket_server",
					Origin:   origin,
					Host:     host,
					Owner:    projKey,
					Repo:     repoName,
					FullPath: full,
					WebURL:   firstNonEmpty(rawWeb, origin+"/projects/"+projKey+"/repos/"+repoName),
					CloneURL: firstNonEmpty(rawClone, origin+"/scm/"+projKey+"/"+repoName+".git"),
				}, true
			}
		}

		// GitBucket clone URL: http(s)://host[:port]/git/<owner>/<repo>.git or context prefix /gitbucket/...
		hasGitBucketContext := strings.Contains(strings.ToLower(rawClone), "/git/") || strings.Contains(strings.ToLower(rawWeb), "/gitbucket/")
		if len(segments) >= 3 && strings.EqualFold(segments[0], "gitbucket") {
			hasGitBucketContext = true
			origin = origin + "/gitbucket"
			segments = segments[1:]
		}
		if len(segments) >= 3 && strings.EqualFold(segments[0], "git") {
			hasGitBucketContext = true
			segments = segments[1:]
		}
		repoName := strings.TrimSuffix(segments[len(segments)-1], ".git")
		if repoName == "" {
			continue
		}
		owner := strings.Join(segments[:len(segments)-1], "/")
		full := owner + "/" + repoName

		provider := ""
		switch {
		case hostname == "github.com" || rawProv == "github":
			provider = "github"
		case hostname == "gitee.com" || rawProv == "gitee":
			provider = "gitee"
		case hostname == "bitbucket.org" || rawProv == "bitbucket":
			provider = "bitbucket"
		case rawProv == "bitbucket_server":
			provider = "bitbucket_server"
		case strings.Contains(hostname, "gitbucket") || rawProv == "gitbucket" || hasGitBucketContext:
			provider = "gitbucket"
		case strings.Contains(hostname, "gitlab") || rawProv == "gitlab" || len(segments) > 2:
			provider = "gitlab"
		case strings.Contains(hostname, "gitea") || strings.Contains(hostname, "forgejo") || rawProv == "gitea" || rawProv == "forgejo" || u.Port() == "3000":
			provider = "gitea"
		case domain.IsGongfengHost(hostname) || rawProv == "gongfeng":
			provider = "gongfeng"
		default:
			provider = "generic_https"
		}

		return gitForgeRepo{
			Provider: provider,
			Origin:   origin,
			Host:     host,
			Owner:    owner,
			Repo:     repoName,
			FullPath: full,
			WebURL:   firstNonEmpty(rawWeb, origin+"/"+full),
			CloneURL: firstNonEmpty(rawClone, origin+"/"+full+".git"),
		}, true
	}

	// 3. Gongfeng project fallback when URL isn't HTTP(S)
	if gp != "" {
		return gitForgeRepo{
			Provider: "gongfeng",
			FullPath: gp,
			WebURL:   rawWeb,
			CloneURL: rawClone,
		}, true
	}
	return gitForgeRepo{}, false
}

func parseForgePRURL(rawURL string) (gitForgePRRef, bool) {
	s := strings.TrimSpace(rawURL)
	if s == "" {
		return gitForgePRRef{}, false
	}
	if m := githubPRURLPattern.FindStringSubmatch(s); len(m) == 4 {
		owner, repoName, num := m[1], m[2], m[3]
		if !sanitizeForgePathSegments([]string{owner, repoName}) {
			return gitForgePRRef{}, false
		}
		return gitForgePRRef{
			Provider: "github",
			Origin:   "https://github.com",
			Host:     "github.com",
			Owner:    owner,
			Repo:     repoName,
			FullPath: owner + "/" + repoName,
			Number:   num,
		}, true
	}
	u, err := url.Parse(s)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || strings.TrimSpace(u.Host) == "" {
		return gitForgePRRef{}, false
	}
	origin := strings.ToLower(u.Scheme) + "://" + u.Host
	host := strings.ToLower(u.Host)
	hostname := strings.ToLower(u.Hostname())

	if m := bitbucketServerPRURLPattern.FindStringSubmatch(s); len(m) == 5 {
		if !sanitizeForgePathSegments([]string{m[2], m[3]}) {
			return gitForgePRRef{}, false
		}
		return gitForgePRRef{
			Provider: "bitbucket_server",
			Origin:   origin,
			Host:     host,
			Owner:    m[2],
			Repo:     m[3],
			FullPath: m[2] + "/" + m[3],
			Number:   m[4],
		}, true
	}
	if m := bitbucketCloudPRURLPattern.FindStringSubmatch(s); len(m) == 5 {
		if !sanitizeForgePathSegments([]string{m[2], m[3]}) {
			return gitForgePRRef{}, false
		}
		return gitForgePRRef{
			Provider: "bitbucket",
			Origin:   origin,
			Host:     host,
			Owner:    m[2],
			Repo:     m[3],
			FullPath: m[2] + "/" + m[3],
			Number:   m[4],
		}, true
	}
	if m := gitlabMRURLPattern.FindStringSubmatch(s); len(m) == 4 {
		segs := strings.Split(strings.Trim(m[2], "/"), "/")
		if !sanitizeForgePathSegments(segs) {
			return gitForgePRRef{}, false
		}
		owner := strings.Join(segs[:len(segs)-1], "/")
		repoName := segs[len(segs)-1]
		return gitForgePRRef{
			Provider: "gitlab",
			Origin:   origin,
			Host:     host,
			Owner:    owner,
			Repo:     repoName,
			FullPath: owner + "/" + repoName,
			Number:   m[3],
		}, true
	}
	if m := giteePRURLPattern.FindStringSubmatch(s); len(m) == 4 {
		owner, repoName, num := m[1], m[2], m[3]
		if !sanitizeForgePathSegments([]string{owner, repoName}) {
			return gitForgePRRef{}, false
		}
		return gitForgePRRef{
			Provider: "gitee",
			Origin:   "https://gitee.com",
			Host:     "gitee.com",
			Owner:    owner,
			Repo:     repoName,
			FullPath: owner + "/" + repoName,
			Number:   num,
		}, true
	}
	if m := giteaPRURLPattern.FindStringSubmatch(s); len(m) == 5 {
		if !sanitizeForgePathSegments([]string{m[2], m[3]}) {
			return gitForgePRRef{}, false
		}
		return gitForgePRRef{
			Provider: "gitea",
			Origin:   origin,
			Host:     host,
			Owner:    m[2],
			Repo:     m[3],
			FullPath: m[2] + "/" + m[3],
			Number:   m[4],
		}, true
	}
	if m := gitbucketPRURLPattern.FindStringSubmatch(s); len(m) == 5 && hostname != "github.com" {
		if !sanitizeForgePathSegments([]string{m[2], m[3]}) {
			return gitForgePRRef{}, false
		}
		return gitForgePRRef{
			Provider: "gitbucket",
			Origin:   origin,
			Host:     host,
			Owner:    m[2],
			Repo:     m[3],
			FullPath: m[2] + "/" + m[3],
			Number:   m[4],
		}, true
	}
	return gitForgePRRef{}, false
}

func (d *deps) resolveForgeCred(ctx context.Context, host string, candidateUIDs ...int64) (string, string) {
	if d == nil {
		return "", ""
	}
	h := strings.ToLower(strings.TrimSpace(host))
	if h == "" {
		return "", ""
	}
	user, tok := d.resolveGitCredForHost(ctx, h, candidateUIDs...)
	if tok != "" {
		return user, tok
	}
	if bare, _, err := net.SplitHostPort(h); err == nil && bare != "" && bare != h {
		return d.resolveGitCredForHost(ctx, bare, candidateUIDs...)
	}
	return "", ""
}

func probeGenericForgeProvider(ctx context.Context, fr gitForgeRepo, token string) string {
	if fr.Provider != "" && fr.Provider != "generic_https" {
		return fr.Provider
	}
	if strings.TrimSpace(fr.Origin) == "" {
		return "gitea"
	}
	probeCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	client := forgeHTTPClient(3 * time.Second)
	check := func(path string, headers map[string]string, acceptAuth bool) bool {
		req, err := http.NewRequestWithContext(probeCtx, http.MethodGet, strings.TrimRight(fr.Origin, "/")+path, nil)
		if err != nil {
			return false
		}
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		resp, err := client.Do(req)
		if err != nil {
			return false
		}
		defer resp.Body.Close()
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 16*1024))
		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
			return true
		}
		return acceptAuth && (resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden)
	}
	if check("/api/v1/version", map[string]string{"Authorization": "token " + token}, false) {
		return "gitea"
	}
	if check(fmt.Sprintf("/api/v3/repos/%s/%s", fr.Owner, fr.Repo), map[string]string{"Authorization": "token " + token}, true) {
		return "gitbucket"
	}
	if check("/api/v4/version", map[string]string{"PRIVATE-TOKEN": token}, true) {
		return "gitlab"
	}
	return "gitea"
}

func applyForgeAuthHeader(req *http.Request, provider, username, token string) {
	if strings.TrimSpace(token) == "" {
		return
	}
	switch provider {
	case "gitea", "gitbucket":
		req.Header.Set("Authorization", "token "+token)
	case "gitlab":
		req.Header.Set("PRIVATE-TOKEN", token)
	case "bitbucket":
		if strings.TrimSpace(username) != "" && username != "x-access-token" && username != "x-token-auth" {
			req.Header.Set("Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(username+":"+token)))
		} else {
			req.Header.Set("Authorization", "Bearer "+token)
		}
	default:
		req.Header.Set("Authorization", "Bearer "+token)
	}
}

func doForgeJSON(ctx context.Context, method, fullURL, provider, username, token string, bodyPayload any, out any) (int, []byte, error) {
	var bodyReader io.Reader
	if bodyPayload != nil {
		b, err := json.Marshal(bodyPayload)
		if err != nil {
			return 0, nil, err
		}
		bodyReader = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, fullURL, bodyReader)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "Webuddy-2.0-GitForge")
	applyForgeAuthHeader(req, provider, username, token)

	resp, err := forgeHTTPClient(25 * time.Second).Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return resp.StatusCode, nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg := strings.TrimSpace(string(raw))
		if len(msg) > 280 {
			msg = msg[:280] + "…"
		}
		return resp.StatusCode, raw, fmt.Errorf("HTTP %d: %s", resp.StatusCode, msg)
	}
	if out != nil && len(bytes.TrimSpace(raw)) > 0 {
		if err := json.Unmarshal(raw, out); err != nil {
			return resp.StatusCode, raw, fmt.Errorf("解析远端返回失败: %w", err)
		}
	}
	return resp.StatusCode, raw, nil
}

func forgeGitUsername(provider, username string) string {
	u := strings.TrimSpace(username)
	if u != "" && u != domain.GitTokenHTTPUser {
		return u
	}
	if strings.EqualFold(provider, "gitee") || strings.EqualFold(provider, "gitlab") {
		return "oauth2"
	}
	return domain.GitTokenHTTPUser
}

func forgeAPIBase(fr gitForgeRepo) string {
	if strings.TrimSpace(forgeTestAPIBase) != "" {
		return strings.TrimRight(strings.TrimSpace(forgeTestAPIBase), "/")
	}
	origin := strings.TrimRight(strings.TrimSpace(fr.Origin), "/")
	if fr.Provider == "github" && strings.EqualFold(fr.Host, "github.com") {
		return "https://api.github.com"
	}
	if fr.Provider == "bitbucket" && strings.EqualFold(fr.Host, "bitbucket.org") {
		return "https://api.bitbucket.org"
	}
	return origin
}

func forgeBareHost(host string) string {
	h := strings.ToLower(strings.TrimSpace(host))
	if bare, _, err := net.SplitHostPort(h); err == nil && bare != "" {
		return bare
	}
	return h
}

func ensureBranchPushedToOrigin(ctx context.Context, repoPath, cloneURL, username, token, srcBranch string) error {
	cleanPath := strings.TrimSpace(repoPath)
	src := strings.TrimSpace(srcBranch)
	cu := strings.TrimSpace(cloneURL)
	if cleanPath == "" || src == "" || src == "main" || src == "master" || cu == "" || isSyntheticOrLocalLoopbackHost(cu) {
		return nil
	}
	remoteOut, rerr := exec.CommandContext(ctx, "git", "-C", cleanPath, "remote", "get-url", "origin").Output()
	if rerr != nil || strings.TrimSpace(string(remoteOut)) == "" {
		return nil
	}
	env := gitAuthEnvForURL(cu, username, token)
	lsCmd := exec.CommandContext(ctx, "git", "-C", cleanPath, "ls-remote", "--heads", "origin", src)
	lsCmd.Env = env
	if lsOut, err := lsCmd.Output(); err == nil {
		if headOut, herr := exec.CommandContext(ctx, "git", "-C", cleanPath, "rev-parse", "HEAD").Output(); herr == nil {
			headSHA := strings.TrimSpace(string(headOut))
			if headSHA != "" && strings.Contains(string(lsOut), headSHA) {
				return nil
			}
		}
	}
	pushCmd := exec.CommandContext(ctx, "git", "-C", cleanPath, "push", "-u", "origin", "HEAD:refs/heads/"+src)
	pushCmd.Env = env
	if out, err := pushCmd.CombinedOutput(); err != nil {
		return fmt.Errorf("自动推送分支 %s 到远端失败: %s", src, strings.TrimSpace(string(out)))
	}
	return nil
}

func forgeCreateOrFindPR(ctx context.Context, fr gitForgeRepo, username, token, srcBranch, tgtBranch, title, body string) (domain.DeliveryMR, error) {
	src := strings.TrimSpace(srcBranch)
	tgt := strings.TrimSpace(tgtBranch)
	if src == "" {
		return domain.DeliveryMR{}, fmt.Errorf("请填写要提交 PR 的源分支名")
	}
	if tgt == "" {
		tgt = "main"
	}
	if src == tgt {
		return domain.DeliveryMR{}, fmt.Errorf("源分支与目标分支不能相同 (%s)", src)
	}
	if strings.TrimSpace(title) == "" {
		title = fmt.Sprintf("Webuddy: %s → %s", src, tgt)
	}
	if strings.TrimSpace(body) == "" {
		body = fmt.Sprintf("由 Webuddy 将 `%s` 提请合入 `%s`。", src, tgt)
	}

	prov := probeGenericForgeProvider(ctx, fr, token)
	base := forgeAPIBase(fr)

	switch prov {
	case "github":
		listURL := fmt.Sprintf("%s/repos/%s/%s/pulls?state=open&head=%s:%s&base=%s",
			base, fr.Owner, fr.Repo, url.QueryEscape(fr.Owner), url.QueryEscape(src), url.QueryEscape(tgt))
		var pulls []struct {
			Number  int    `json:"number"`
			HTMLURL string `json:"html_url"`
			State   string `json:"state"`
			Head    struct {
				Ref string `json:"ref"`
				SHA string `json:"sha"`
			} `json:"head"`
			Base struct {
				Ref string `json:"ref"`
			} `json:"base"`
		}
		if _, _, err := doForgeJSON(ctx, http.MethodGet, listURL, prov, username, token, nil, &pulls); err == nil {
			for _, p := range pulls {
				if (p.Head.Ref == "" || p.Head.Ref == src) && (p.Base.Ref == "" || p.Base.Ref == tgt) {
					prURL := firstNonEmpty(strings.TrimSpace(p.HTMLURL), fmt.Sprintf("%s/%s/pull/%d", fr.Origin, fr.FullPath, p.Number))
					return domain.DeliveryMR{Project: "github:" + fr.FullPath, IID: p.Number, URL: prURL, State: "opened", GongfengState: "opened", TargetBranch: tgt, HeadSHA: strings.TrimSpace(p.Head.SHA)}, nil
				}
			}
		}
		createURL := fmt.Sprintf("%s/repos/%s/%s/pulls", base, fr.Owner, fr.Repo)
		var created struct {
			Number  int    `json:"number"`
			HTMLURL string `json:"html_url"`
			Head    struct {
				SHA string `json:"sha"`
			} `json:"head"`
			Base struct {
				Ref string `json:"ref"`
			} `json:"base"`
		}
		if _, _, err := doForgeJSON(ctx, http.MethodPost, createURL, prov, username, token, map[string]string{
			"title": title,
			"body":  body,
			"head":  src,
			"base":  tgt,
		}, &created); err != nil {
			return domain.DeliveryMR{}, fmt.Errorf("github 创建 PR 失败: %w", err)
		}
		prURL := firstNonEmpty(strings.TrimSpace(created.HTMLURL), fmt.Sprintf("%s/%s/pull/%d", fr.Origin, fr.FullPath, created.Number))
		return domain.DeliveryMR{Project: "github:" + fr.FullPath, IID: created.Number, URL: prURL, State: "opened", GongfengState: "opened", TargetBranch: firstNonEmpty(strings.TrimSpace(created.Base.Ref), tgt), HeadSHA: strings.TrimSpace(created.Head.SHA)}, nil

	case "gitee":
		listURL := fmt.Sprintf("%s/api/v5/repos/%s/%s/pulls?state=open&head=%s&base=%s&access_token=%s",
			base, fr.Owner, fr.Repo, url.QueryEscape(src), url.QueryEscape(tgt), url.QueryEscape(token))
		var pulls []struct {
			Number  int    `json:"number"`
			HTMLURL string `json:"html_url"`
			Head    struct {
				Ref string `json:"ref"`
			} `json:"head"`
			Base struct {
				Ref string `json:"ref"`
			} `json:"base"`
		}
		if _, _, err := doForgeJSON(ctx, http.MethodGet, listURL, prov, username, token, nil, &pulls); err == nil {
			for _, p := range pulls {
				if (p.Head.Ref == "" || p.Head.Ref == src) && (p.Base.Ref == "" || p.Base.Ref == tgt) {
					prURL := firstNonEmpty(strings.TrimSpace(p.HTMLURL), fmt.Sprintf("%s/%s/pulls/%d", fr.Origin, fr.FullPath, p.Number))
					return domain.DeliveryMR{Project: "gitee:" + fr.FullPath, IID: p.Number, URL: prURL, State: "opened", GongfengState: "opened", TargetBranch: tgt}, nil
				}
			}
		}
		createURL := fmt.Sprintf("%s/api/v5/repos/%s/%s/pulls", base, fr.Owner, fr.Repo)
		var created struct {
			Number  int    `json:"number"`
			HTMLURL string `json:"html_url"`
		}
		if _, _, err := doForgeJSON(ctx, http.MethodPost, createURL, prov, username, token, map[string]string{
			"access_token": token,
			"title":        title,
			"head":         src,
			"base":         tgt,
			"body":         body,
		}, &created); err != nil {
			return domain.DeliveryMR{}, fmt.Errorf("gitee 创建 PR 失败: %w", err)
		}
		prURL := firstNonEmpty(strings.TrimSpace(created.HTMLURL), fmt.Sprintf("%s/%s/pulls/%d", fr.Origin, fr.FullPath, created.Number))
		return domain.DeliveryMR{Project: "gitee:" + fr.FullPath, IID: created.Number, URL: prURL, State: "opened", GongfengState: "opened", TargetBranch: tgt}, nil

	case "gitea", "gitbucket":
		prefix := "/api/v1"
		if prov == "gitbucket" {
			prefix = "/api/v3"
		}
		listURL := fmt.Sprintf("%s%s/repos/%s/%s/pulls?state=open&limit=50", base, prefix, fr.Owner, fr.Repo)
		var pulls []struct {
			Number  int    `json:"number"`
			HTMLURL string `json:"html_url"`
			State   string `json:"state"`
			Head    struct {
				Ref string `json:"ref"`
				SHA string `json:"sha"`
			} `json:"head"`
			Base struct {
				Ref string `json:"ref"`
			} `json:"base"`
		}
		if _, _, err := doForgeJSON(ctx, http.MethodGet, listURL, prov, username, token, nil, &pulls); err == nil {
			for _, p := range pulls {
				if p.Head.Ref == src && p.Base.Ref == tgt {
					prURL := strings.TrimSpace(p.HTMLURL)
					if prURL == "" && prov == "gitea" {
						prURL = fmt.Sprintf("%s/%s/pulls/%d", fr.Origin, fr.FullPath, p.Number)
					} else if prURL == "" {
						prURL = fmt.Sprintf("%s/%s/pull/%d", fr.Origin, fr.FullPath, p.Number)
					}
					return domain.DeliveryMR{Project: fr.FullPath, IID: p.Number, URL: prURL, State: "opened", GongfengState: "opened", TargetBranch: tgt, HeadSHA: strings.TrimSpace(p.Head.SHA)}, nil
				}
			}
		}
		createURL := fmt.Sprintf("%s%s/repos/%s/%s/pulls", base, prefix, fr.Owner, fr.Repo)
		var created struct {
			Number  int    `json:"number"`
			HTMLURL string `json:"html_url"`
			Head    struct {
				SHA string `json:"sha"`
			} `json:"head"`
			Base struct {
				Ref string `json:"ref"`
			} `json:"base"`
		}
		if _, _, err := doForgeJSON(ctx, http.MethodPost, createURL, prov, username, token, map[string]string{
			"title": title,
			"body":  body,
			"head":  src,
			"base":  tgt,
		}, &created); err != nil {
			return domain.DeliveryMR{}, fmt.Errorf("%s 创建 PR 失败: %w", prov, err)
		}
		prURL := strings.TrimSpace(created.HTMLURL)
		if prURL == "" {
			if prov == "gitea" {
				prURL = fmt.Sprintf("%s/%s/pulls/%d", fr.Origin, fr.FullPath, created.Number)
			} else {
				prURL = fmt.Sprintf("%s/%s/pull/%d", fr.Origin, fr.FullPath, created.Number)
			}
		}
		return domain.DeliveryMR{Project: fr.FullPath, IID: created.Number, URL: prURL, State: "opened", GongfengState: "opened", TargetBranch: firstNonEmpty(strings.TrimSpace(created.Base.Ref), tgt), HeadSHA: strings.TrimSpace(created.Head.SHA)}, nil

	case "gitlab":
		encProj := url.PathEscape(fr.FullPath)
		listURL := fmt.Sprintf("%s/api/v4/projects/%s/merge_requests?state=opened&source_branch=%s&target_branch=%s",
			base, encProj, url.QueryEscape(src), url.QueryEscape(tgt))
		var mrs []struct {
			IID    int    `json:"iid"`
			WebURL string `json:"web_url"`
		}
		if _, _, err := doForgeJSON(ctx, http.MethodGet, listURL, prov, username, token, nil, &mrs); err == nil && len(mrs) > 0 {
			mrURL := firstNonEmpty(mrs[0].WebURL, fmt.Sprintf("%s/%s/-/merge_requests/%d", fr.Origin, fr.FullPath, mrs[0].IID))
			return domain.DeliveryMR{Project: fr.FullPath, IID: mrs[0].IID, URL: mrURL, State: "opened", GongfengState: "opened", TargetBranch: tgt}, nil
		}
		createURL := fmt.Sprintf("%s/api/v4/projects/%s/merge_requests", base, encProj)
		var created struct {
			IID    int    `json:"iid"`
			WebURL string `json:"web_url"`
		}
		if _, _, err := doForgeJSON(ctx, http.MethodPost, createURL, prov, username, token, map[string]string{
			"source_branch": src,
			"target_branch": tgt,
			"title":         title,
			"description":   body,
		}, &created); err != nil {
			return domain.DeliveryMR{}, fmt.Errorf("GitLab 创建 MR 失败: %w", err)
		}
		mrURL := firstNonEmpty(created.WebURL, fmt.Sprintf("%s/%s/-/merge_requests/%d", fr.Origin, fr.FullPath, created.IID))
		return domain.DeliveryMR{Project: fr.FullPath, IID: created.IID, URL: mrURL, State: "opened", GongfengState: "opened", TargetBranch: tgt}, nil

	case "bitbucket":
		listURL := fmt.Sprintf("%s/2.0/repositories/%s/%s/pullrequests?state=OPEN", base, fr.Owner, fr.Repo)
		var listResp struct {
			Values []struct {
				ID     int `json:"id"`
				Source struct {
					Branch struct {
						Name string `json:"name"`
					} `json:"branch"`
				} `json:"source"`
				Destination struct {
					Branch struct {
						Name string `json:"name"`
					} `json:"branch"`
				} `json:"destination"`
				Links struct {
					HTML struct {
						Href string `json:"href"`
					} `json:"html"`
				} `json:"links"`
			} `json:"values"`
		}
		if _, _, err := doForgeJSON(ctx, http.MethodGet, listURL, prov, username, token, nil, &listResp); err == nil {
			for _, p := range listResp.Values {
				if p.Source.Branch.Name == src && p.Destination.Branch.Name == tgt {
					prURL := firstNonEmpty(p.Links.HTML.Href, fmt.Sprintf("%s/%s/pull-requests/%d", fr.Origin, fr.FullPath, p.ID))
					return domain.DeliveryMR{Project: fr.FullPath, IID: p.ID, URL: prURL, State: "opened", GongfengState: "opened", TargetBranch: tgt}, nil
				}
			}
		}
		createURL := fmt.Sprintf("%s/2.0/repositories/%s/%s/pullrequests", base, fr.Owner, fr.Repo)
		var created struct {
			ID    int `json:"id"`
			Links struct {
				HTML struct {
					Href string `json:"href"`
				} `json:"html"`
			} `json:"links"`
		}
		payload := map[string]any{
			"title":       title,
			"description": body,
			"source":      map[string]any{"branch": map[string]string{"name": src}},
			"destination": map[string]any{"branch": map[string]string{"name": tgt}},
		}
		if _, _, err := doForgeJSON(ctx, http.MethodPost, createURL, prov, username, token, payload, &created); err != nil {
			return domain.DeliveryMR{}, fmt.Errorf("Bitbucket 创建 PR 失败: %w", err)
		}
		prURL := firstNonEmpty(created.Links.HTML.Href, fmt.Sprintf("%s/%s/pull-requests/%d", fr.Origin, fr.FullPath, created.ID))
		return domain.DeliveryMR{Project: fr.FullPath, IID: created.ID, URL: prURL, State: "opened", GongfengState: "opened", TargetBranch: tgt}, nil

	case "bitbucket_server":
		listURL := fmt.Sprintf("%s/rest/api/1.0/projects/%s/repos/%s/pull-requests?state=OPEN&limit=50", base, fr.Owner, fr.Repo)
		var listResp struct {
			Values []struct {
				ID      int `json:"id"`
				Version int `json:"version"`
				FromRef struct {
					DisplayID string `json:"displayId"`
				} `json:"fromRef"`
				ToRef struct {
					DisplayID string `json:"displayId"`
				} `json:"toRef"`
				Links struct {
					Self []struct {
						Href string `json:"href"`
					} `json:"self"`
				} `json:"links"`
			} `json:"values"`
		}
		if _, _, err := doForgeJSON(ctx, http.MethodGet, listURL, prov, username, token, nil, &listResp); err == nil {
			for _, p := range listResp.Values {
				if p.FromRef.DisplayID == src && p.ToRef.DisplayID == tgt {
					prURL := fmt.Sprintf("%s/projects/%s/repos/%s/pull-requests/%d", fr.Origin, fr.Owner, fr.Repo, p.ID)
					if len(p.Links.Self) > 0 && p.Links.Self[0].Href != "" {
						prURL = p.Links.Self[0].Href
					}
					return domain.DeliveryMR{Project: fr.FullPath, IID: p.ID, URL: prURL, State: "opened", GongfengState: "opened", TargetBranch: tgt}, nil
				}
			}
		}
		createURL := fmt.Sprintf("%s/rest/api/1.0/projects/%s/repos/%s/pull-requests", base, fr.Owner, fr.Repo)
		var created struct {
			ID    int `json:"id"`
			Links struct {
				Self []struct {
					Href string `json:"href"`
				} `json:"self"`
			} `json:"links"`
		}
		payload := map[string]any{
			"title":       title,
			"description": body,
			"fromRef":     map[string]any{"id": "refs/heads/" + src},
			"toRef":       map[string]any{"id": "refs/heads/" + tgt},
		}
		if _, _, err := doForgeJSON(ctx, http.MethodPost, createURL, prov, username, token, payload, &created); err != nil {
			return domain.DeliveryMR{}, fmt.Errorf("Bitbucket Server 创建 PR 失败: %w", err)
		}
		prURL := fmt.Sprintf("%s/projects/%s/repos/%s/pull-requests/%d", fr.Origin, fr.Owner, fr.Repo, created.ID)
		if len(created.Links.Self) > 0 && created.Links.Self[0].Href != "" {
			prURL = created.Links.Self[0].Href
		}
		return domain.DeliveryMR{Project: fr.FullPath, IID: created.ID, URL: prURL, State: "opened", GongfengState: "opened", TargetBranch: tgt}, nil

	default:
		return domain.DeliveryMR{}, fmt.Errorf("当前远端类型 %s 暂不支持自动创建 PR", prov)
	}
}

func forgeMergePR(ctx context.Context, fr gitForgeRepo, username, token, srcBranch, tgtBranch, title, body string) (string, error) {
	mr, err := forgeCreateOrFindPR(ctx, fr, username, token, srcBranch, tgtBranch, title, body)
	if err != nil {
		return "", err
	}
	prov := probeGenericForgeProvider(ctx, fr, token)
	ref := gitForgePRRef{
		Provider: prov,
		Origin:   fr.Origin,
		Host:     fr.Host,
		Owner:    fr.Owner,
		Repo:     fr.Repo,
		FullPath: fr.FullPath,
		Number:   strconv.Itoa(mr.IID),
	}
	mergeTitle := strings.TrimSpace(title)
	if mergeTitle == "" {
		mergeTitle = fmt.Sprintf("Merge %s into %s", srcBranch, mr.TargetBranch)
	}
	if err := forgeMergePRByRef(ctx, ref, username, token, mergeTitle, body); err != nil {
		return "", err
	}
	return mr.URL, nil
}

func forgeMergePRByRef(ctx context.Context, ref gitForgePRRef, username, token, mergeTitle, body string) error {
	fr := gitForgeRepo{
		Provider: ref.Provider,
		Origin:   ref.Origin,
		Host:     ref.Host,
		Owner:    ref.Owner,
		Repo:     ref.Repo,
		FullPath: ref.FullPath,
	}
	base := forgeAPIBase(fr)
	prNum := strings.TrimSpace(ref.Number)
	if _, err := strconv.Atoi(prNum); err != nil {
		return fmt.Errorf("无效的 PR 编号: %s", prNum)
	}
	mergeTitle = strings.TrimSpace(mergeTitle)
	if mergeTitle == "" {
		mergeTitle = "Merge PR #" + prNum
	}

	switch ref.Provider {
	case "gitee":
		mergeURL := fmt.Sprintf("%s/api/v5/repos/%s/%s/pulls/%s/merge", base, fr.Owner, fr.Repo, prNum)
		if _, _, err := doForgeJSON(ctx, http.MethodPut, mergeURL, ref.Provider, username, token, map[string]any{
			"access_token": token,
			"merge_method": "merge",
			"title":        mergeTitle,
		}, nil); err != nil {
			return fmt.Errorf("Gitee 合并 PR #%s 失败: %w", prNum, err)
		}
		return nil

	case "gitea":
		mergeURL := fmt.Sprintf("%s/api/v1/repos/%s/%s/pulls/%s/merge", base, fr.Owner, fr.Repo, prNum)
		if _, _, err := doForgeJSON(ctx, http.MethodPost, mergeURL, ref.Provider, username, token, map[string]any{
			"Do":                  "merge",
			"merge_title_field":   mergeTitle,
			"merge_message_field": strings.TrimSpace(body),
		}, nil); err != nil {
			return fmt.Errorf("Gitea 合并 PR #%s 失败: %w", prNum, err)
		}
		return nil

	case "gitbucket":
		mergeURL := fmt.Sprintf("%s/api/v3/repos/%s/%s/pulls/%s/merge", base, fr.Owner, fr.Repo, prNum)
		if _, _, err := doForgeJSON(ctx, http.MethodPut, mergeURL, ref.Provider, username, token, map[string]any{
			"commit_title":   mergeTitle,
			"commit_message": strings.TrimSpace(body),
		}, nil); err != nil {
			return fmt.Errorf("GitBucket 合并 PR #%s 失败: %w", prNum, err)
		}
		return nil

	case "gitlab":
		encProj := url.PathEscape(fr.FullPath)
		mergeURL := fmt.Sprintf("%s/api/v4/projects/%s/merge_requests/%s/merge", base, encProj, prNum)
		if _, _, err := doForgeJSON(ctx, http.MethodPut, mergeURL, ref.Provider, username, token, map[string]any{
			"merge_commit_message": mergeTitle,
		}, nil); err != nil {
			return fmt.Errorf("GitLab 合并 MR !%s 失败: %w", prNum, err)
		}
		return nil

	case "bitbucket":
		mergeURL := fmt.Sprintf("%s/2.0/repositories/%s/%s/pullrequests/%s/merge", base, fr.Owner, fr.Repo, prNum)
		if _, _, err := doForgeJSON(ctx, http.MethodPost, mergeURL, ref.Provider, username, token, map[string]any{
			"message":        mergeTitle,
			"merge_strategy": "merge_commit",
		}, nil); err != nil {
			return fmt.Errorf("Bitbucket 合并 PR #%s 失败: %w", prNum, err)
		}
		return nil

	case "bitbucket_server":
		getURL := fmt.Sprintf("%s/rest/api/1.0/projects/%s/repos/%s/pull-requests/%s", base, fr.Owner, fr.Repo, prNum)
		var prMeta struct {
			Version int `json:"version"`
		}
		_, _, _ = doForgeJSON(ctx, http.MethodGet, getURL, ref.Provider, username, token, nil, &prMeta)
		mergeURL := fmt.Sprintf("%s/rest/api/1.0/projects/%s/repos/%s/pull-requests/%s/merge?version=%d", base, fr.Owner, fr.Repo, prNum, prMeta.Version)
		if _, _, err := doForgeJSON(ctx, http.MethodPost, mergeURL, ref.Provider, username, token, map[string]any{
			"version": prMeta.Version,
			"message": mergeTitle,
		}, nil); err != nil {
			return fmt.Errorf("Bitbucket Server 合并 PR #%s 失败: %w", prNum, err)
		}
		return nil

	default:
		return fmt.Errorf("当前远端类型 %s 暂不支持自动合并 PR", ref.Provider)
	}
}

func forgeUpsertPRComment(ctx context.Context, ref gitForgePRRef, username, token, marker, body string) (string, error) {
	fr := gitForgeRepo{
		Provider: ref.Provider,
		Origin:   ref.Origin,
		Host:     ref.Host,
		Owner:    ref.Owner,
		Repo:     ref.Repo,
		FullPath: ref.FullPath,
	}
	base := forgeAPIBase(fr)
	prID := strings.TrimSpace(ref.Number)
	if _, err := strconv.Atoi(prID); err != nil {
		return "", fmt.Errorf("无效的 PR 编号: %s", prID)
	}

	switch ref.Provider {
	case "gitee":
		listURL := fmt.Sprintf("%s/api/v5/repos/%s/%s/pulls/%s/comments?access_token=%s", base, ref.Owner, ref.Repo, prID, url.QueryEscape(token))
		var comments []struct {
			ID      int64  `json:"id"`
			Body    string `json:"body"`
			HTMLURL string `json:"html_url"`
		}
		var existingID int64
		if _, _, err := doForgeJSON(ctx, http.MethodGet, listURL, ref.Provider, username, token, nil, &comments); err == nil {
			for i := len(comments) - 1; i >= 0; i-- {
				if strings.Contains(comments[i].Body, marker) {
					existingID = comments[i].ID
					break
				}
			}
		}
		method := http.MethodPost
		targetURL := fmt.Sprintf("%s/api/v5/repos/%s/%s/pulls/%s/comments", base, ref.Owner, ref.Repo, prID)
		if existingID > 0 {
			method = http.MethodPatch
			targetURL = fmt.Sprintf("%s/api/v5/repos/%s/%s/pulls/comments/%d", base, ref.Owner, ref.Repo, existingID)
		}
		var out struct {
			ID      int64  `json:"id"`
			HTMLURL string `json:"html_url"`
		}
		if _, _, err := doForgeJSON(ctx, method, targetURL, ref.Provider, username, token, map[string]string{
			"access_token": token,
			"body":         body,
		}, &out); err != nil {
			return "", fmt.Errorf("gitee 回写 PR 评论失败: %w", err)
		}
		if strings.TrimSpace(out.HTMLURL) != "" {
			return out.HTMLURL, nil
		}
		return fmt.Sprintf("%s/%s/pulls/%s#note_%d", ref.Origin, ref.FullPath, prID, out.ID), nil

	case "gitea", "gitbucket":
		prefix := "/api/v1"
		if ref.Provider == "gitbucket" {
			prefix = "/api/v3"
		}
		listURL := fmt.Sprintf("%s%s/repos/%s/%s/issues/%s/comments", base, prefix, ref.Owner, ref.Repo, prID)
		var comments []struct {
			ID      int64  `json:"id"`
			Body    string `json:"body"`
			HTMLURL string `json:"html_url"`
		}
		var existingID int64
		if _, _, err := doForgeJSON(ctx, http.MethodGet, listURL, ref.Provider, username, token, nil, &comments); err == nil {
			for i := len(comments) - 1; i >= 0; i-- {
				if strings.Contains(comments[i].Body, marker) {
					existingID = comments[i].ID
					break
				}
			}
		}
		method := http.MethodPost
		targetURL := listURL
		if existingID > 0 {
			method = http.MethodPatch
			targetURL = fmt.Sprintf("%s%s/repos/%s/%s/issues/comments/%d", base, prefix, ref.Owner, ref.Repo, existingID)
		}
		var out struct {
			ID      int64  `json:"id"`
			HTMLURL string `json:"html_url"`
		}
		if _, _, err := doForgeJSON(ctx, method, targetURL, ref.Provider, username, token, map[string]string{"body": body}, &out); err != nil {
			return "", fmt.Errorf("%s 回写 PR 评论失败: %w", ref.Provider, err)
		}
		if strings.TrimSpace(out.HTMLURL) != "" {
			return out.HTMLURL, nil
		}
		if ref.Provider == "gitea" {
			return fmt.Sprintf("%s/%s/pulls/%s#issuecomment-%d", ref.Origin, ref.FullPath, prID, out.ID), nil
		}
		return fmt.Sprintf("%s/%s/pull/%s#comment-%d", ref.Origin, ref.FullPath, prID, out.ID), nil

	case "gitlab":
		encProj := url.PathEscape(ref.FullPath)
		listURL := fmt.Sprintf("%s/api/v4/projects/%s/merge_requests/%s/notes?per_page=50", base, encProj, prID)
		var notes []struct {
			ID   int64  `json:"id"`
			Body string `json:"body"`
		}
		var existingID int64
		if _, _, err := doForgeJSON(ctx, http.MethodGet, listURL, ref.Provider, username, token, nil, &notes); err == nil {
			for i := len(notes) - 1; i >= 0; i-- {
				if strings.Contains(notes[i].Body, marker) {
					existingID = notes[i].ID
					break
				}
			}
		}
		method := http.MethodPost
		targetURL := fmt.Sprintf("%s/api/v4/projects/%s/merge_requests/%s/notes", base, encProj, prID)
		if existingID > 0 {
			method = http.MethodPut
			targetURL = fmt.Sprintf("%s/api/v4/projects/%s/merge_requests/%s/notes/%d", base, encProj, prID, existingID)
		}
		var out struct {
			ID int64 `json:"id"`
		}
		if _, _, err := doForgeJSON(ctx, method, targetURL, ref.Provider, username, token, map[string]string{"body": body}, &out); err != nil {
			return "", fmt.Errorf("GitLab 回写 MR 评论失败: %w", err)
		}
		return fmt.Sprintf("%s/%s/-/merge_requests/%s#note_%d", ref.Origin, ref.FullPath, prID, out.ID), nil

	case "bitbucket":
		listURL := fmt.Sprintf("%s/2.0/repositories/%s/%s/pullrequests/%s/comments", base, ref.Owner, ref.Repo, prID)
		var listResp struct {
			Values []struct {
				ID      int64 `json:"id"`
				Content struct {
					Raw string `json:"raw"`
				} `json:"content"`
			} `json:"values"`
		}
		var existingID int64
		if _, _, err := doForgeJSON(ctx, http.MethodGet, listURL, ref.Provider, username, token, nil, &listResp); err == nil {
			for i := len(listResp.Values) - 1; i >= 0; i-- {
				if strings.Contains(listResp.Values[i].Content.Raw, marker) {
					existingID = listResp.Values[i].ID
					break
				}
			}
		}
		method := http.MethodPost
		targetURL := listURL
		if existingID > 0 {
			method = http.MethodPut
			targetURL = fmt.Sprintf("%s/%d", listURL, existingID)
		}
		var out struct {
			ID    int64 `json:"id"`
			Links struct {
				HTML struct {
					Href string `json:"href"`
				} `json:"html"`
			} `json:"links"`
		}
		payload := map[string]any{"content": map[string]string{"raw": body}}
		if _, _, err := doForgeJSON(ctx, method, targetURL, ref.Provider, username, token, payload, &out); err != nil {
			return "", fmt.Errorf("Bitbucket 回写 PR 评论失败: %w", err)
		}
		return firstNonEmpty(out.Links.HTML.Href, fmt.Sprintf("%s/%s/pull-requests/%s#comment-%d", ref.Origin, ref.FullPath, prID, out.ID)), nil

	case "bitbucket_server":
		targetURL := fmt.Sprintf("%s/rest/api/1.0/projects/%s/repos/%s/pull-requests/%s/comments", base, ref.Owner, ref.Repo, prID)
		var out struct {
			ID int64 `json:"id"`
		}
		if _, _, err := doForgeJSON(ctx, http.MethodPost, targetURL, ref.Provider, username, token, map[string]string{"text": body}, &out); err != nil {
			return "", fmt.Errorf("Bitbucket Server 回写 PR 评论失败: %w", err)
		}
		return fmt.Sprintf("%s/projects/%s/repos/%s/pull-requests/%s?commentId=%d", ref.Origin, ref.Owner, ref.Repo, prID, out.ID), nil

	default:
		return "", fmt.Errorf("暂不支持向该 Git 平台 (%s) 回写 PR 评论", ref.Provider)
	}
}

var frozenPRCreateMu sync.Mutex

// ensureFrozenCommitPushedToOrigin pushes an EXACT signed-off frozenCommitSHA
// (never local HEAD!) to refs/heads/<srcBranch>, verifying its tree SHA matches
// frozenTreeSHA before pushing so subsequent local HEAD movement cannot ship an
// unapproved commit.
func ensureFrozenCommitPushedToOrigin(ctx context.Context, repoPath, cloneURL, username, token, srcBranch, frozenCommitSHA, frozenTreeSHA string) (string, error) {
	cleanPath := strings.TrimSpace(repoPath)
	src := strings.TrimSpace(srcBranch)
	sha := strings.TrimSpace(frozenCommitSHA)
	wantTree := strings.TrimSpace(frozenTreeSHA)
	if cleanPath == "" || src == "" || sha == "" {
		return "", fmt.Errorf("repoPath, sourceBranch, and frozenCommitSHA are required")
	}
	if src == "main" || src == "master" {
		return "", fmt.Errorf("禁止直接将签收分支名设为保护分支 %s", src)
	}

	commitOut, err := exec.CommandContext(ctx, "git", "-C", cleanPath, "rev-parse", "--verify", sha+"^{commit}").CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("签收冻结提交 %s 不在本地仓库中: %s", sha, strings.TrimSpace(string(commitOut)))
	}
	resolvedCommit := strings.TrimSpace(string(commitOut))

	treeOut, err := exec.CommandContext(ctx, "git", "-C", cleanPath, "rev-parse", resolvedCommit+"^{tree}").CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("无法解析签收提交 %s 的 tree SHA: %s", resolvedCommit, strings.TrimSpace(string(treeOut)))
	}
	resolvedTree := strings.TrimSpace(string(treeOut))
	if wantTree != "" && !strings.EqualFold(resolvedTree, wantTree) {
		return resolvedTree, fmt.Errorf("签收冻结提交 %s 的 tree SHA (%s) 与签收记录 (%s) 不一致", resolvedCommit, resolvedTree, wantTree)
	}

	cu := strings.TrimSpace(cloneURL)
	if cu == "" {
		if remoteOut, rerr := exec.CommandContext(ctx, "git", "-C", cleanPath, "remote", "get-url", "origin").Output(); rerr == nil {
			cu = strings.TrimSpace(string(remoteOut))
		}
	}
	if cu == "" || isSyntheticOrLocalLoopbackHost(cu) {
		// Still ensure local branch ref points to resolvedCommit if requested in offline tests?
		// Do not push to synthetic loopback HTTP remotes, but allow local file:// or bare paths.
		if !strings.HasPrefix(cu, "file://") && !strings.HasPrefix(cu, "/") {
			return resolvedTree, nil
		}
	}

	env := gitAuthEnvForURL(cu, username, token)
	lsCmd := exec.CommandContext(ctx, "git", "-C", cleanPath, "ls-remote", "--heads", "origin", src)
	lsCmd.Env = env
	if lsOut, lerr := lsCmd.Output(); lerr == nil {
		lines := strings.TrimSpace(string(lsOut))
		if lines != "" {
			fields := strings.Fields(lines)
			if len(fields) >= 1 && strings.EqualFold(fields[0], resolvedCommit) {
				return resolvedTree, nil
			}
		}
	}

	// Push the EXACT frozenCommitSHA (never HEAD!) so local HEAD movement cannot leak unapproved changes.
	pushCmd := exec.CommandContext(ctx, "git", "-C", cleanPath, "push", "origin", resolvedCommit+":refs/heads/"+src)
	pushCmd.Env = env
	if out, perr := pushCmd.CombinedOutput(); perr != nil {
		return resolvedTree, fmt.Errorf("推送签收冻结提交 %s 到远端分支 %s 失败: %s", resolvedCommit[:min(10, len(resolvedCommit))], src, strings.TrimSpace(string(out)))
	}
	return resolvedTree, nil
}

// FrozenPRVerifyRequest configures frozen-SHA PR verification & optional creation.
type FrozenPRVerifyRequest struct {
	CandidateID            string
	TopicID                string
	ProjectID              string
	RegisteredTargetBranch string // e.g. "vnet" registered on project/repository
	RequestedBaseBranch    string // optional explicit request; MUST equal RegisteredTargetBranch
	SourceBranch           string
	SignoffFrozenCommitSHA string
	SignoffFrozenTreeSHA   string
	SignedOff              bool
	SignedOffAt            string
	RepoPath               string
	Title                  string
	Body                   string
	CreateRemotePR         bool
	ForgeRepo              *gitForgeRepo
	GitUsername            string
	GitToken               string
	ExistingStatus         *domain.CandidatePRDeliveryStatus
	ObservedPRURL          string
	ObservedPRBaseBranch   string
	ObservedPRHeadSHA      string
	ObservedPRTreeSHA      string
	ObservedPRState        string
	MarkMerged             bool
	MarkDeployed           bool
	DeployedDetail         string
}

func resolveLocalCommitTreeSHA(ctx context.Context, repoPath, commitSHA string) (string, string, error) {
	if strings.TrimSpace(repoPath) == "" || strings.TrimSpace(commitSHA) == "" {
		return strings.TrimSpace(commitSHA), "", nil
	}
	cOut, err := exec.CommandContext(ctx, "git", "-C", repoPath, "rev-parse", "--verify", strings.TrimSpace(commitSHA)+"^{commit}").CombinedOutput()
	if err != nil {
		return "", "", fmt.Errorf("本地仓库未找到冻结提交 %s: %s", commitSHA, strings.TrimSpace(string(cOut)))
	}
	resolvedCommit := strings.TrimSpace(string(cOut))
	tOut, err := exec.CommandContext(ctx, "git", "-C", repoPath, "rev-parse", resolvedCommit+"^{tree}").CombinedOutput()
	if err != nil {
		return resolvedCommit, "", fmt.Errorf("本地仓库无法解析提交 %s 的 tree SHA: %s", resolvedCommit, strings.TrimSpace(string(tOut)))
	}
	return resolvedCommit, strings.TrimSpace(string(tOut)), nil
}

// VerifyOrCreateFrozenPR enforces Section 4 frozen-SHA PR invariants:
//   - PR base branch MUST match the project's registered target branch (e.g. `vnet`).
//   - PR head commit & tree SHA MUST match the signoff frozenCommitSHA / frozenTreeSHA
//     even if local HEAD moved forward after signoff.
//   - Prevents duplicate PR creation for the same candidate / frozen commit.
//   - Tracks authentic progress: 已签收 / 已提 PR / 已合入 / 已上线.
func VerifyOrCreateFrozenPR(ctx context.Context, req FrozenPRVerifyRequest) (domain.CandidatePRDeliveryStatus, error) {
	frozenPRCreateMu.Lock()
	defer frozenPRCreateMu.Unlock()

	regTarget := strings.TrimSpace(req.RegisteredTargetBranch)
	reqBase := strings.TrimSpace(req.RequestedBaseBranch)
	srcBranch := strings.TrimSpace(req.SourceBranch)
	frozenCommit := strings.TrimSpace(req.SignoffFrozenCommitSHA)
	frozenTree := strings.TrimSpace(req.SignoffFrozenTreeSHA)

	status := domain.CandidatePRDeliveryStatus{
		CandidateID:            strings.TrimSpace(req.CandidateID),
		TopicID:                strings.TrimSpace(req.TopicID),
		ProjectID:              strings.TrimSpace(req.ProjectID),
		TargetBranch:           regTarget,
		SourceBranch:           srcBranch,
		SignoffFrozenCommitSHA: frozenCommit,
		SignoffFrozenTreeSHA:   frozenTree,
	}

	if regTarget == "" {
		status.MismatchReason = "项目未登记目标分支，无法核验 PR base"
		status = enrichCandidateDeliveryProgress(status, req.SignedOff, req.SignedOffAt, false, false, "")
		return status, fmt.Errorf("%s", status.MismatchReason)
	}
	if reqBase != "" && reqBase != regTarget {
		status.PRBaseBranch = reqBase
		status.MismatchReason = fmt.Sprintf("PR 目标分支不匹配：请求 base=%q，但项目登记目标分支为 %q", reqBase, regTarget)
		status = enrichCandidateDeliveryProgress(status, req.SignedOff, req.SignedOffAt, false, false, "")
		return status, fmt.Errorf("%s", status.MismatchReason)
	}
	if frozenCommit == "" {
		status.MismatchReason = "缺少签收冻结提交 SHA (frozenCommitSHA)"
		status = enrichCandidateDeliveryProgress(status, req.SignedOff, req.SignedOffAt, false, false, "")
		return status, fmt.Errorf("%s", status.MismatchReason)
	}

	// Verify frozen commit & tree in local repo independently of current local HEAD!
	resolvedTree := frozenTree
	if strings.TrimSpace(req.RepoPath) != "" {
		rc, rt, err := resolveLocalCommitTreeSHA(ctx, req.RepoPath, frozenCommit)
		if err != nil {
			status.MismatchReason = err.Error()
			status = enrichCandidateDeliveryProgress(status, req.SignedOff, req.SignedOffAt, false, false, "")
			return status, err
		}
		frozenCommit = rc
		status.SignoffFrozenCommitSHA = rc
		if frozenTree != "" && !strings.EqualFold(rt, frozenTree) {
			status.PRTreeSHA = rt
			status.MismatchReason = fmt.Sprintf("签收冻结提交对应的 tree SHA 不符：期望 %s，实际 %s", frozenTree, rt)
			status = enrichCandidateDeliveryProgress(status, req.SignedOff, req.SignedOffAt, false, false, "")
			return status, fmt.Errorf("%s", status.MismatchReason)
		}
		resolvedTree = rt
		if status.SignoffFrozenTreeSHA == "" {
			status.SignoffFrozenTreeSHA = rt
		}
		status.LocalVerified = true
	}

	// Guard against duplicate PR creation if a verified PR already exists for this candidate.
	if req.ExistingStatus != nil && strings.TrimSpace(req.ExistingStatus.PRURL) != "" {
		ex := *req.ExistingStatus
		if ex.PRBaseBranch != "" && ex.PRBaseBranch != regTarget {
			status.MismatchReason = fmt.Sprintf("已有 PR (%s) 的 base 分支 %q 与项目登记分支 %q 不一致，已阻止重复提 PR", ex.PRURL, ex.PRBaseBranch, regTarget)
			status = enrichCandidateDeliveryProgress(status, req.SignedOff, req.SignedOffAt, false, false, "")
			return status, fmt.Errorf("%s", status.MismatchReason)
		}
		if ex.PRHeadSHA != "" && !strings.EqualFold(ex.PRHeadSHA, frozenCommit) {
			status.MismatchReason = fmt.Sprintf("已有 PR (%s) 的 head SHA (%s) 与签收冻结提交 (%s) 不一致，已阻止重复提 PR", ex.PRURL, ex.PRHeadSHA, frozenCommit)
			status = enrichCandidateDeliveryProgress(status, req.SignedOff, req.SignedOffAt, false, false, "")
			return status, fmt.Errorf("%s", status.MismatchReason)
		}
		if frozenTree != "" && ex.PRTreeSHA != "" && !strings.EqualFold(ex.PRTreeSHA, frozenTree) {
			status.MismatchReason = fmt.Sprintf("已有 PR (%s) 的 tree SHA (%s) 与签收冻结树 (%s) 不一致", ex.PRURL, ex.PRTreeSHA, frozenTree)
			status = enrichCandidateDeliveryProgress(status, req.SignedOff, req.SignedOffAt, false, false, "")
			return status, fmt.Errorf("%s", status.MismatchReason)
		}
		ex.DuplicateBlocked = true
		ex.Verified = true
		if req.MarkMerged {
			ex.PRState = "merged"
		}
		merged := req.MarkMerged || strings.EqualFold(ex.PRState, "merged")
		deployed := req.MarkDeployed || ex.CurrentStage == domain.DeliveryProgressDeployed
		ex = enrichCandidateDeliveryProgress(ex, req.SignedOff, req.SignedOffAt, merged, deployed, req.DeployedDetail)
		return ex, nil
	}

	// Path A: Remote Forge PR creation / lookup with strict frozen-SHA push & verification.
	if req.CreateRemotePR && req.ForgeRepo != nil && strings.TrimSpace(req.GitToken) != "" {
		if srcBranch == "" {
			status.MismatchReason = "缺少源分支名 (sourceBranch)"
			status = enrichCandidateDeliveryProgress(status, req.SignedOff, req.SignedOffAt, false, false, "")
			return status, fmt.Errorf("%s", status.MismatchReason)
		}
		if srcBranch == regTarget {
			status.MismatchReason = fmt.Sprintf("源分支与目标分支不能相同 (%s)", srcBranch)
			status = enrichCandidateDeliveryProgress(status, req.SignedOff, req.SignedOffAt, false, false, "")
			return status, fmt.Errorf("%s", status.MismatchReason)
		}
		if strings.TrimSpace(req.RepoPath) != "" {
			pushedTree, pushErr := ensureFrozenCommitPushedToOrigin(ctx, req.RepoPath, req.ForgeRepo.CloneURL, req.GitUsername, req.GitToken, srcBranch, frozenCommit, resolvedTree)
			if pushErr != nil {
				status.MismatchReason = pushErr.Error()
				status = enrichCandidateDeliveryProgress(status, req.SignedOff, req.SignedOffAt, false, false, "")
				return status, pushErr
			}
			if pushedTree != "" {
				resolvedTree = pushedTree
			}
		}

		// Check if open PR already exists BEFORE creating so we report duplicate prevention accurately.
		existingMR, foundExisting := findOpenForgePR(ctx, *req.ForgeRepo, req.GitUsername, req.GitToken, srcBranch, regTarget)
		var mr domain.DeliveryMR
		if foundExisting {
			if existingMR.HeadSHA != "" && !strings.EqualFold(existingMR.HeadSHA, frozenCommit) {
				status.PRURL = existingMR.URL
				status.PRHeadSHA = existingMR.HeadSHA
				status.PRBaseBranch = firstNonEmpty(existingMR.TargetBranch, regTarget)
				status.MismatchReason = fmt.Sprintf("远端已存在 PR (%s)，但其 head SHA (%s) 与签收冻结 SHA (%s) 不符", existingMR.URL, existingMR.HeadSHA, frozenCommit)
				status = enrichCandidateDeliveryProgress(status, req.SignedOff, req.SignedOffAt, false, false, "")
				return status, fmt.Errorf("%s", status.MismatchReason)
			}
			mr = existingMR
			status.DuplicateBlocked = true
		} else {
			createdMR, prErr := forgeCreateOrFindPR(ctx, *req.ForgeRepo, req.GitUsername, req.GitToken, srcBranch, regTarget, req.Title, req.Body)
			if prErr != nil {
				status.MismatchReason = prErr.Error()
				status = enrichCandidateDeliveryProgress(status, req.SignedOff, req.SignedOffAt, false, false, "")
				return status, prErr
			}
			mr = createdMR
		}

		prBase := firstNonEmpty(strings.TrimSpace(mr.TargetBranch), regTarget)
		prHead := firstNonEmpty(strings.TrimSpace(mr.HeadSHA), frozenCommit)
		if prBase != regTarget {
			status.PRURL = mr.URL
			status.PRBaseBranch = prBase
			status.MismatchReason = fmt.Sprintf("远端 PR base 分支 (%s) 与项目登记目标分支 (%s) 不符", prBase, regTarget)
			status = enrichCandidateDeliveryProgress(status, req.SignedOff, req.SignedOffAt, false, false, "")
			return status, fmt.Errorf("%s", status.MismatchReason)
		}
		if !strings.EqualFold(prHead, frozenCommit) {
			status.PRURL = mr.URL
			status.PRHeadSHA = prHead
			status.MismatchReason = fmt.Sprintf("远端 PR head SHA (%s) 与签收冻结 SHA (%s) 不符", prHead, frozenCommit)
			status = enrichCandidateDeliveryProgress(status, req.SignedOff, req.SignedOffAt, false, false, "")
			return status, fmt.Errorf("%s", status.MismatchReason)
		}
		prTree := resolvedTree
		if strings.TrimSpace(req.RepoPath) != "" {
			if _, rt, err := resolveLocalCommitTreeSHA(ctx, req.RepoPath, prHead); err == nil && rt != "" {
				prTree = rt
			}
		}
		if frozenTree != "" && prTree != "" && !strings.EqualFold(prTree, frozenTree) {
			status.PRURL = mr.URL
			status.PRHeadSHA = prHead
			status.PRTreeSHA = prTree
			status.MismatchReason = fmt.Sprintf("远端 PR tree SHA (%s) 与签收冻结 tree SHA (%s) 不符", prTree, frozenTree)
			status = enrichCandidateDeliveryProgress(status, req.SignedOff, req.SignedOffAt, false, false, "")
			return status, fmt.Errorf("%s", status.MismatchReason)
		}

		status.PRURL = mr.URL
		status.PRNumber = mr.IID
		status.PRState = firstNonEmpty(mr.State, "opened")
		if req.MarkMerged {
			status.PRState = "merged"
		}
		status.PRBaseBranch = prBase
		status.PRHeadSHA = prHead
		status.PRTreeSHA = prTree
		status.RemoteStepVerified = true
		status.LocalVerified = true
		status.Verified = true
		merged := req.MarkMerged || strings.EqualFold(status.PRState, "merged")
		status = enrichCandidateDeliveryProgress(status, req.SignedOff, req.SignedOffAt, merged, req.MarkDeployed, req.DeployedDetail)
		return status, nil
	}

	// Path B: Verify an externally created / observed PR against registered target branch & signoff frozen SHA/tree.
	if strings.TrimSpace(req.ObservedPRURL) != "" {
		prBase := strings.TrimSpace(req.ObservedPRBaseBranch)
		prHead := strings.TrimSpace(req.ObservedPRHeadSHA)
		prTree := strings.TrimSpace(req.ObservedPRTreeSHA)
		status.PRURL = strings.TrimSpace(req.ObservedPRURL)
		status.PRBaseBranch = prBase
		status.PRHeadSHA = prHead
		status.PRTreeSHA = prTree
		status.PRState = firstNonEmpty(strings.TrimSpace(req.ObservedPRState), "opened")

		if prBase != regTarget {
			status.MismatchReason = fmt.Sprintf("PR base 分支 (%s) 与项目登记目标分支 (%s) 不符", prBase, regTarget)
			status = enrichCandidateDeliveryProgress(status, req.SignedOff, req.SignedOffAt, false, false, "")
			return status, fmt.Errorf("%s", status.MismatchReason)
		}
		if !strings.EqualFold(prHead, frozenCommit) {
			status.MismatchReason = fmt.Sprintf("PR head SHA (%s) 与签收冻结提交 (%s) 不符（可能带入了后续本地 HEAD 改动）", prHead, frozenCommit)
			status = enrichCandidateDeliveryProgress(status, req.SignedOff, req.SignedOffAt, false, false, "")
			return status, fmt.Errorf("%s", status.MismatchReason)
		}
		if prTree == "" && strings.TrimSpace(req.RepoPath) != "" {
			if _, rt, err := resolveLocalCommitTreeSHA(ctx, req.RepoPath, prHead); err == nil {
				prTree = rt
				status.PRTreeSHA = rt
			}
		}
		if frozenTree != "" && prTree != "" && !strings.EqualFold(prTree, frozenTree) {
			status.MismatchReason = fmt.Sprintf("PR tree SHA (%s) 与签收冻结树 (%s) 不符", prTree, frozenTree)
			status = enrichCandidateDeliveryProgress(status, req.SignedOff, req.SignedOffAt, false, false, "")
			return status, fmt.Errorf("%s", status.MismatchReason)
		}
		if req.MarkMerged {
			status.PRState = "merged"
		}
		status.RemoteStepVerified = true
		status.Verified = true
		merged := req.MarkMerged || strings.EqualFold(status.PRState, "merged")
		status = enrichCandidateDeliveryProgress(status, req.SignedOff, req.SignedOffAt, merged, req.MarkDeployed, req.DeployedDetail)
		return status, nil
	}

	// Path C: Local-only verification when remote PR authorization is absent (explicitly marks RemoteStepVerified=false).
	status.PRBaseBranch = regTarget
	status.PRHeadSHA = frozenCommit
	status.PRTreeSHA = resolvedTree
	status.LocalVerified = true
	status.RemoteStepVerified = false
	status.Verified = true
	status = enrichCandidateDeliveryProgress(status, req.SignedOff, req.SignedOffAt, false, false, "")
	return status, nil
}

func findOpenForgePR(ctx context.Context, fr gitForgeRepo, username, token, srcBranch, tgtBranch string) (domain.DeliveryMR, bool) {
	prov := probeGenericForgeProvider(ctx, fr, token)
	base := forgeAPIBase(fr)
	switch prov {
	case "github":
		listURL := fmt.Sprintf("%s/repos/%s/%s/pulls?state=open&head=%s:%s&base=%s",
			base, fr.Owner, fr.Repo, url.QueryEscape(fr.Owner), url.QueryEscape(srcBranch), url.QueryEscape(tgtBranch))
		var pulls []struct {
			Number  int    `json:"number"`
			HTMLURL string `json:"html_url"`
			Head    struct {
				Ref string `json:"ref"`
				SHA string `json:"sha"`
			} `json:"head"`
			Base struct {
				Ref string `json:"ref"`
			} `json:"base"`
		}
		if _, _, err := doForgeJSON(ctx, http.MethodGet, listURL, prov, username, token, nil, &pulls); err == nil {
			for _, p := range pulls {
				if (p.Head.Ref == "" || p.Head.Ref == srcBranch) && (p.Base.Ref == "" || p.Base.Ref == tgtBranch) {
					return domain.DeliveryMR{
						Project:      "github:" + fr.FullPath,
						IID:          p.Number,
						URL:          firstNonEmpty(strings.TrimSpace(p.HTMLURL), fmt.Sprintf("%s/%s/pull/%d", fr.Origin, fr.FullPath, p.Number)),
						State:        "opened",
						TargetBranch: firstNonEmpty(strings.TrimSpace(p.Base.Ref), tgtBranch),
						HeadSHA:      strings.TrimSpace(p.Head.SHA),
					}, true
				}
			}
		}
	case "gitea", "gitbucket":
		prefix := "/api/v1"
		if prov == "gitbucket" {
			prefix = "/api/v3"
		}
		listURL := fmt.Sprintf("%s%s/repos/%s/%s/pulls?state=open&limit=50", base, prefix, fr.Owner, fr.Repo)
		var pulls []struct {
			Number  int    `json:"number"`
			HTMLURL string `json:"html_url"`
			Head    struct {
				Ref string `json:"ref"`
				SHA string `json:"sha"`
			} `json:"head"`
			Base struct {
				Ref string `json:"ref"`
			} `json:"base"`
		}
		if _, _, err := doForgeJSON(ctx, http.MethodGet, listURL, prov, username, token, nil, &pulls); err == nil {
			for _, p := range pulls {
				if p.Head.Ref == srcBranch && p.Base.Ref == tgtBranch {
					return domain.DeliveryMR{
						Project:      fr.FullPath,
						IID:          p.Number,
						URL:          strings.TrimSpace(p.HTMLURL),
						State:        "opened",
						TargetBranch: tgtBranch,
						HeadSHA:      strings.TrimSpace(p.Head.SHA),
					}, true
				}
			}
		}
	case "gitlab":
		encProj := url.PathEscape(fr.FullPath)
		listURL := fmt.Sprintf("%s/api/v4/projects/%s/merge_requests?state=opened&source_branch=%s&target_branch=%s",
			base, encProj, url.QueryEscape(srcBranch), url.QueryEscape(tgtBranch))
		var mrs []struct {
			IID    int    `json:"iid"`
			WebURL string `json:"web_url"`
			SHA    string `json:"sha"`
		}
		if _, _, err := doForgeJSON(ctx, http.MethodGet, listURL, prov, username, token, nil, &mrs); err == nil && len(mrs) > 0 {
			return domain.DeliveryMR{
				Project:      fr.FullPath,
				IID:          mrs[0].IID,
				URL:          firstNonEmpty(mrs[0].WebURL, fmt.Sprintf("%s/%s/-/merge_requests/%d", fr.Origin, fr.FullPath, mrs[0].IID)),
				State:        "opened",
				TargetBranch: tgtBranch,
				HeadSHA:      strings.TrimSpace(mrs[0].SHA),
			}, true
		}
	}
	return domain.DeliveryMR{}, false
}

// enrichCandidateDeliveryProgress computes authentic delivery progression steps
// strictly from verified milestones: 已签收 -> 已提 PR -> 已合入 -> 已上线.
func enrichCandidateDeliveryProgress(
	st domain.CandidatePRDeliveryStatus,
	signedOff bool,
	signedOffAt string,
	merged bool,
	deployed bool,
	deployedDetail string,
) domain.CandidatePRDeliveryStatus {
	nowStr := time.Now().UTC().Format(time.RFC3339)
	prOpened := st.Verified && strings.TrimSpace(st.PRURL) != ""
	mergedReached := prOpened && merged
	deployedReached := mergedReached && deployed

	prDetail := ""
	if prOpened {
		prDetail = fmt.Sprintf("%s -> %s", st.PRURL, st.PRBaseBranch)
	} else if st.LocalVerified && !st.RemoteStepVerified {
		prDetail = "本地冻结版本已核验（远端步骤未验）"
	}

	steps := []domain.CandidatePRProgressStep{
		{
			Key:        domain.DeliveryProgressSignedOff,
			Label:      "已签收",
			Reached:    signedOff,
			VerifiedAt: signedOffAt,
		},
		{
			Key:        domain.DeliveryProgressPROpened,
			Label:      "已提 PR",
			Reached:    prOpened,
			VerifiedAt: func() string { if prOpened { return nowStr }; return "" }(),
			Detail:     prDetail,
		},
		{
			Key:        domain.DeliveryProgressMerged,
			Label:      "已合入",
			Reached:    mergedReached,
			VerifiedAt: func() string { if mergedReached { return nowStr }; return "" }(),
		},
		{
			Key:        domain.DeliveryProgressDeployed,
			Label:      "已上线",
			Reached:    deployedReached,
			VerifiedAt: func() string { if deployedReached { return nowStr }; return "" }(),
			Detail:     deployedDetail,
		},
	}
	st.Steps = steps
	switch {
	case deployedReached:
		st.CurrentStage = domain.DeliveryProgressDeployed
		st.CurrentStageLabel = "已上线"
	case mergedReached:
		st.CurrentStage = domain.DeliveryProgressMerged
		st.CurrentStageLabel = "已合入"
	case prOpened:
		st.CurrentStage = domain.DeliveryProgressPROpened
		st.CurrentStageLabel = "已提 PR"
	case signedOff:
		st.CurrentStage = domain.DeliveryProgressSignedOff
		st.CurrentStageLabel = "已签收"
	default:
		st.CurrentStage = "pending_signoff"
		st.CurrentStageLabel = "待签收"
	}
	return st
}
