package companion

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/zalando/go-keyring"
)

const (
	defaultServerURL     = "https://buddy.cloudwaveai.cn"
	defaultListenAddr    = "127.0.0.1:17390"
	defaultConcurrency   = 3
	keyringService       = "webuddy-companion"
	keyringAPITokenUser  = "api-token"
	keyringRunnerTokUser = "runner-bootstrap-token"
)

// RunnerSettings controls the optional embedded agentflow-runner daemon.
type RunnerSettings struct {
	Enabled        bool   `json:"enabled"`
	BootstrapToken string `json:"bootstrapToken,omitempty"`
	Name           string `json:"name,omitempty"`
	Concurrency    int    `json:"concurrency,omitempty"`
	WorkspaceRoot  string `json:"workspaceRoot,omitempty"`
	StatePath      string `json:"statePath,omitempty"`
}

// Config stores local Webuddy Companion settings persisted in ~/.webuddy-companion/config.json.
type Config struct {
	GitKBRepoURL    string            `json:"gitKbRepoUrl,omitempty"`
	GitKBBranch     string            `json:"gitKbBranch,omitempty"`
	GitKBLocalPath  string            `json:"gitKbLocalPath,omitempty"`
	ServerURL       string            `json:"serverUrl"`
	APIToken        string            `json:"apiToken,omitempty"`
	WorktreeRoot    string            `json:"worktreeRoot"`
	RepoCacheRoot   string            `json:"repoCacheRoot"`
	RepoPaths       map[string]string `json:"repoPaths,omitempty"`
	DefaultTUI      string            `json:"defaultTui,omitempty"`
	DefaultDesktop  string            `json:"defaultDesktop,omitempty"`
	DefaultTerminal string            `json:"defaultTerminal,omitempty"`
	ListenAddr      string            `json:"listenAddr"`
	TMHRoot         string            `json:"tmhRoot,omitempty"`
	Runner          RunnerSettings    `json:"runner,omitempty"`
}

// HomeDir returns the base directory for companion state and worktrees.
func HomeDir() string {
	if env := strings.TrimSpace(os.Getenv("WEBUDDY_COMPANION_HOME")); env != "" {
		return env
	}
	home, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(home) == "" {
		return filepath.Join(os.TempDir(), "webuddy-companion")
	}
	return filepath.Join(home, ".webuddy-companion")
}

// ConfigPath returns the JSON config file path.
func ConfigPath() string {
	return filepath.Join(HomeDir(), "config.json")
}

// WorktreesIndexPath returns the metadata file tracking managed worktrees.
func WorktreesIndexPath() string {
	return filepath.Join(HomeDir(), "worktrees.json")
}

// DefaultConfig returns sensible defaults without reading disk.
func DefaultConfig() Config {
	home := HomeDir()
	return Config{
		GitKBBranch:    "main",
		GitKBLocalPath: filepath.Join(home, "team-kb"),
		ServerURL:      defaultServerURL,
		WorktreeRoot:   filepath.Join(home, "worktrees"),
		RepoCacheRoot:  filepath.Join(home, "repos"),
		RepoPaths:      map[string]string{},
		ListenAddr:     defaultListenAddr,
		Runner: RunnerSettings{
			Concurrency:   defaultConcurrency,
			WorkspaceRoot: filepath.Join(home, "runner-workspaces"),
			StatePath:     filepath.Join(home, "runner-state.json"),
		},
	}
}

// LoadConfig loads configuration from disk, env overrides, and OS keyring.
func LoadConfig() (Config, error) {
	cfg := DefaultConfig()
	raw, err := os.ReadFile(ConfigPath())
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return cfg, err
	}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &cfg); err != nil {
			return cfg, err
		}
	}
	normalizeConfig(&cfg)

	if strings.TrimSpace(cfg.APIToken) == "" && !keyringDisabled() {
		if sec, kErr := keyring.Get(keyringService, keyringAPITokenUser); kErr == nil && strings.TrimSpace(sec) != "" {
			cfg.APIToken = strings.TrimSpace(sec)
		}
	}
	if strings.TrimSpace(cfg.Runner.BootstrapToken) == "" && !keyringDisabled() {
		if sec, kErr := keyring.Get(keyringService, keyringRunnerTokUser); kErr == nil && strings.TrimSpace(sec) != "" {
			cfg.Runner.BootstrapToken = strings.TrimSpace(sec)
		}
	}

	if env := strings.TrimSpace(os.Getenv("WEBUDDY_SERVER_URL")); env != "" {
		cfg.ServerURL = strings.TrimRight(env, "/")
	}
	if env := strings.TrimSpace(os.Getenv("WEBUDDY_API_TOKEN")); env != "" {
		cfg.APIToken = env
	}
	if env := strings.TrimSpace(os.Getenv("WEBUDDY_LISTEN_ADDR")); env != "" {
		cfg.ListenAddr = env
	}
	if env := strings.TrimSpace(os.Getenv("WEBUDDY_TMH_ROOT")); env != "" {
		cfg.TMHRoot = env
	}
	if env := strings.TrimSpace(os.Getenv("WEBUDDY_GIT_KB_REPO")); env != "" {
		cfg.GitKBRepoURL = env
	}
	if env := strings.TrimSpace(os.Getenv("WEBUDDY_GIT_KB_BRANCH")); env != "" {
		cfg.GitKBBranch = env
	}
	if env := strings.TrimSpace(os.Getenv("WEBUDDY_GIT_KB_PATH")); env != "" {
		cfg.GitKBLocalPath = env
	}
	normalizeConfig(&cfg)
	return cfg, nil
}

// SaveConfig writes configuration to disk (with mode 0600) and stores secrets in keyring when available.
func SaveConfig(cfg Config) error {
	normalizeConfig(&cfg)
	if err := os.MkdirAll(HomeDir(), 0o700); err != nil {
		return err
	}

	persisted := cfg
	if !keyringDisabled() {
		if strings.TrimSpace(cfg.APIToken) != "" {
			if err := keyring.Set(keyringService, keyringAPITokenUser, cfg.APIToken); err == nil {
				persisted.APIToken = ""
			}
		} else {
			_ = keyring.Delete(keyringService, keyringAPITokenUser)
		}
		if strings.TrimSpace(cfg.Runner.BootstrapToken) != "" {
			if err := keyring.Set(keyringService, keyringRunnerTokUser, cfg.Runner.BootstrapToken); err == nil {
				persisted.Runner.BootstrapToken = ""
			}
		} else {
			_ = keyring.Delete(keyringService, keyringRunnerTokUser)
		}
	}

	data, err := json.MarshalIndent(persisted, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(ConfigPath(), data, 0o600)
}

// Redacted returns a copy safe for displaying in CLI/UI responses without exposing raw secrets.
func (c Config) Redacted() Config {
	out := c
	if out.APIToken != "" {
		out.APIToken = maskSecret(out.APIToken)
	}
	if out.Runner.BootstrapToken != "" {
		out.Runner.BootstrapToken = maskSecret(out.Runner.BootstrapToken)
	}
	return out
}

// HasAPIToken reports whether a non-empty Bearer token is configured.
func (c Config) HasAPIToken() bool {
	return strings.TrimSpace(c.APIToken) != ""
}

// ResolveRepoPath finds a mapped local repository path for an ID, name, clone URL, or explicit hint.
func (c Config) ResolveRepoPath(explicitPath, repoID, repoName, cloneURL string) string {
	candidates := []string{explicitPath}
	if c.RepoPaths != nil {
		for _, k := range []string{repoID, repoName, cloneURL, strings.TrimSuffix(cloneURL, ".git")} {
			if k == "" {
				continue
			}
			if mapped, ok := c.RepoPaths[k]; ok {
				candidates = append(candidates, mapped)
			}
		}
	}
	for _, p := range candidates {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		abs := expandHome(p)
		if st, err := os.Stat(abs); err == nil && st.IsDir() {
			return abs
		}
	}
	return ""
}

func normalizeConfig(cfg *Config) {
	home := HomeDir()
	cfg.GitKBBranch = firstNonEmptyStr(cfg.GitKBBranch, "main")
	if strings.TrimSpace(cfg.GitKBLocalPath) == "" {
		cfg.GitKBLocalPath = filepath.Join(home, "team-kb")
	} else {
		cfg.GitKBLocalPath = expandHome(cfg.GitKBLocalPath)
	}
	cfg.ServerURL = strings.TrimRight(strings.TrimSpace(cfg.ServerURL), "/")
	if cfg.ServerURL == "" {
		cfg.ServerURL = defaultServerURL
	}
	if strings.TrimSpace(cfg.WorktreeRoot) == "" {
		cfg.WorktreeRoot = filepath.Join(home, "worktrees")
	} else {
		cfg.WorktreeRoot = expandHome(cfg.WorktreeRoot)
	}
	if strings.TrimSpace(cfg.RepoCacheRoot) == "" {
		cfg.RepoCacheRoot = filepath.Join(home, "repos")
	} else {
		cfg.RepoCacheRoot = expandHome(cfg.RepoCacheRoot)
	}
	if cfg.RepoPaths == nil {
		cfg.RepoPaths = map[string]string{}
	}
	if strings.TrimSpace(cfg.ListenAddr) == "" {
		cfg.ListenAddr = defaultListenAddr
	}
	if cfg.Runner.Concurrency <= 0 {
		cfg.Runner.Concurrency = defaultConcurrency
	}
	if strings.TrimSpace(cfg.Runner.WorkspaceRoot) == "" {
		cfg.Runner.WorkspaceRoot = filepath.Join(home, "runner-workspaces")
	} else {
		cfg.Runner.WorkspaceRoot = expandHome(cfg.Runner.WorkspaceRoot)
	}
	if strings.TrimSpace(cfg.Runner.StatePath) == "" {
		cfg.Runner.StatePath = filepath.Join(home, "runner-state.json")
	} else {
		cfg.Runner.StatePath = expandHome(cfg.Runner.StatePath)
	}
}

func keyringDisabled() bool {
	return strings.TrimSpace(os.Getenv("WEBUDDY_COMPANION_DISABLE_KEYRING")) == "1" ||
		strings.TrimSpace(os.Getenv("WEBUDDY_COMPANION_HOME")) != ""
}

func expandHome(p string) string {
	p = strings.TrimSpace(p)
	if p == "~" || strings.HasPrefix(p, "~/") {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			if p == "~" {
				return home
			}
			return filepath.Join(home, p[2:])
		}
	}
	return p
}

func maskSecret(s string) string {
	s = strings.TrimSpace(s)
	if len(s) <= 8 {
		return "********"
	}
	return s[:4] + "..." + s[len(s)-4:]
}
