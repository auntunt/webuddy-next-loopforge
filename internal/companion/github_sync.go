package companion

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
)

var (
	ghLoggedInRe = regexp.MustCompile(`Logged in to github\.com account ([A-Za-z0-9-]+)`)
	ghScopesRe   = regexp.MustCompile(`Token scopes:\s*(.+)`)
)

// LocalGHStatus reports local `gh` CLI availability and login metadata without
// ever reading or exposing the underlying token.
type LocalGHStatus struct {
	Installed     bool     `json:"installed"`
	BinaryPath    string   `json:"binaryPath,omitempty"`
	Authenticated bool     `json:"authenticated"`
	Login         string   `json:"login,omitempty"`
	Scopes        []string `json:"scopes,omitempty"`
	Error         string   `json:"error,omitempty"`
}

func resolveGHBinary() string {
	if p, err := exec.LookPath("gh"); err == nil && p != "" {
		return p
	}
	// Finder-launched macOS .app bundles inherit a minimal PATH without Homebrew.
	for _, candidate := range []string{
		"/opt/homebrew/bin/gh",
		"/usr/local/bin/gh",
		"/home/linuxbrew/.linuxbrew/bin/gh",
	} {
		if fi, err := os.Stat(candidate); err == nil && !fi.IsDir() {
			return candidate
		}
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		candidate := filepath.Join(home, ".local", "bin", "gh")
		if fi, err := os.Stat(candidate); err == nil && !fi.IsDir() {
			return candidate
		}
	}
	return ""
}

func parseGHAuthStatus(output string) LocalGHStatus {
	st := LocalGHStatus{Installed: true}
	if m := ghLoggedInRe.FindStringSubmatch(output); len(m) >= 2 {
		st.Authenticated = true
		st.Login = strings.TrimSpace(m[1])
	}
	if m := ghScopesRe.FindStringSubmatch(output); len(m) >= 2 {
		raw := strings.TrimSpace(m[1])
		for _, part := range strings.Split(raw, ",") {
			s := strings.Trim(strings.TrimSpace(part), "'\"")
			if s != "" {
				st.Scopes = append(st.Scopes, s)
			}
		}
	}
	return st
}

func probeLocalGHStatus(ctx context.Context) LocalGHStatus {
	bin := resolveGHBinary()
	if bin == "" {
		return LocalGHStatus{Installed: false, Error: "未检测到本机 gh CLI"}
	}
	env := os.Environ()
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		env = append(env, "HOME="+home)
	}
	c, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(c, bin, "auth", "status", "--hostname", "github.com")
	cmd.Env = env
	var buf bytes.Buffer
	cmd.Stdout = &buf
	cmd.Stderr = &buf
	err := cmd.Run()
	out := buf.String()
	st := parseGHAuthStatus(out)
	st.BinaryPath = bin
	if !st.Authenticated {
		if tok, tErr := readLocalGHToken(ctx); tErr == nil && tok != "" {
			st.Authenticated = true
			apiCtx, apiCancel := context.WithTimeout(ctx, 3*time.Second)
			defer apiCancel()
			apiCmd := exec.CommandContext(apiCtx, bin, "api", "user", "--jq", ".login")
			apiCmd.Env = env
			var loginBuf bytes.Buffer
			apiCmd.Stdout = &loginBuf
			if aErr := apiCmd.Run(); aErr == nil {
				if login := strings.TrimSpace(loginBuf.String()); login != "" {
					st.Login = login
				}
			}
			st.Error = ""
			return st
		}
	}
	if err != nil && !st.Authenticated {
		st.Error = "本机 gh 尚未登录 GitHub（可执行 gh auth login）"
	}
	return st
}

func readLocalGHToken(ctx context.Context) (string, error) {
	bin := resolveGHBinary()
	if bin == "" {
		return "", errors.New("未检测到本机 gh CLI，请先安装或使用网页授权")
	}
	c, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(c, bin, "auth", "token", "--hostname", "github.com")
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("无法读取本机 gh 登录凭据，请先执行 gh auth login")
	}
	tok := strings.TrimSpace(stdout.String())
	if len(tok) < 10 {
		return "", errors.New("本机 gh 返回的凭据无效或为空")
	}
	return tok, nil
}

// FetchHubAccount fetches the signed-in user's account, full-access flag, and
// team GitHub connection metadata (never contains raw tokens).
func (c *Client) FetchHubAccount(ctx context.Context) (map[string]any, error) {
	var out map[string]any
	if err := c.doJSON(ctx, http.MethodGet, "/api/v1/hub/account", nil, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// SyncGitHubTokenToHub posts a verified GitHub token to the team server over
// authenticated API without logging or returning the token.
func (c *Client) SyncGitHubTokenToHub(ctx context.Context, token string) (map[string]any, error) {
	var out map[string]any
	if err := c.doJSON(ctx, http.MethodPost, "/api/v1/hub/github/token", map[string]string{"token": token}, &out); err != nil {
		return nil, err
	}
	return out, nil
}

func (s *Service) registerGitHubSyncRoutes(r *gin.Engine) {
	r.GET("/api/github/local-status", func(c *gin.Context) {
		localStatus := probeLocalGHStatus(c.Request.Context())
		cfg := s.Config()
		out := gin.H{
			"ok":           true,
			"localGh":      localStatus,
			"gitKbRepoUrl": strings.TrimSpace(cfg.GitKBRepoURL),
			"gitKbBranch":  firstNonEmptyStr(strings.TrimSpace(cfg.GitKBBranch), "main"),
		}
		if client := s.API(); client != nil && s.canContactCollabServer() {
			if acct, err := client.FetchHubAccount(c.Request.Context()); err == nil {
				out["cloudAccount"] = acct
			} else {
				out["cloudError"] = err.Error()
			}
		}
		c.JSON(http.StatusOK, out)
	})

	r.POST("/api/github/sync-local-gh", func(c *gin.Context) {
		client := s.API()
		if client == nil || !s.canContactCollabServer() {
			c.JSON(http.StatusBadRequest, gin.H{"error": "请先连接团队服务器，再同步本机 gh"})
			return
		}
		token, err := readLocalGHToken(c.Request.Context())
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		res, err := client.SyncGitHubTokenToHub(c.Request.Context(), token)
		if err != nil {
			writeProxyError(c, err)
			return
		}
		c.JSON(http.StatusOK, res)
	})
}
