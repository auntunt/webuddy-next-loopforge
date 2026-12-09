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
					return domain.DeliveryMR{Project: fr.FullPath, IID: p.Number, URL: prURL, State: "opened", GongfengState: "opened", TargetBranch: tgt}, nil
				}
			}
		}
		createURL := fmt.Sprintf("%s%s/repos/%s/%s/pulls", base, prefix, fr.Owner, fr.Repo)
		var created struct {
			Number  int    `json:"number"`
			HTMLURL string `json:"html_url"`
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
		return domain.DeliveryMR{Project: fr.FullPath, IID: created.Number, URL: prURL, State: "opened", GongfengState: "opened", TargetBranch: tgt}, nil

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
