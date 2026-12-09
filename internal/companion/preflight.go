package companion

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// RiskCheckResult summarizes a local 0-Token TMH preflight or git-diff fallback check.
type RiskCheckResult struct {
	Engine       string         `json:"engine"` // tmh | git-fallback
	Tier         string         `json:"tier"`   // FAST_TRACK | RED_LINE | CLEAN
	ChangedFiles []string       `json:"changedFiles,omitempty"`
	Reasons      []string       `json:"reasons,omitempty"`
	Summary      string         `json:"summary"`
	Raw          map[string]any `json:"raw,omitempty"`
}

// DetectTMH locates either a `tmh` CLI binary or Python `webuddy_core/tmh`.
func DetectTMH(cfg Config, hintRepo string) (cmdName string, prefixArgs []string, pythonPath string, ok bool) {
	if bin := findBinary("tmh"); bin != "" {
		return bin, nil, "", true
	}
	py := findBinary("python3")
	if py == "" {
		return "", nil, "", false
	}

	candidates := []string{}
	if cfg.TMHRoot != "" {
		candidates = append(candidates, expandHome(cfg.TMHRoot), filepath.Join(expandHome(cfg.TMHRoot), "webuddy_core"))
	}
	if hintRepo != "" {
		candidates = append(candidates, filepath.Join(hintRepo, "webuddy_core"))
	}
	if cwd, err := os.Getwd(); err == nil {
		candidates = append(candidates, filepath.Join(cwd, "webuddy_core"))
	}
	if exe, err := os.Executable(); err == nil {
		dir := filepath.Dir(exe)
		candidates = append(candidates,
			filepath.Join(dir, "webuddy_core"),
			filepath.Join(dir, "..", "webuddy_core"),
		)
	}
	candidates = append(candidates,
		"/Users/auntlee/workspace/运维智能体/webuddy-loopforge/webuddy_core",
		"/Users/auntlee/workspace/运维智能体/webuddy-loopforge-companion/webuddy_core",
	)

	for _, root := range candidates {
		if root == "" {
			continue
		}
		if st, err := os.Stat(filepath.Join(root, "tmh", "cli.py")); err == nil && !st.IsDir() {
			return py, []string{"-m", "tmh"}, root, true
		}
	}
	return "", nil, "", false
}

// RunRiskCheck executes local TMH 0-Token risk-check or falls back to git diff summary.
func RunRiskCheck(ctx context.Context, cfg Config, worktreePath, baseBranch string) (*RiskCheckResult, error) {
	diff, _ := (&WorktreeManager{cfg: &cfg}).DiffStat(ctx, worktreePath, baseBranch)
	cmdName, prefixArgs, pyPath, ok := DetectTMH(cfg, worktreePath)
	if ok {
		args := append([]string{}, prefixArgs...)
		args = append(args, "risk-check", "--repo", worktreePath, "--json")
		if strings.TrimSpace(baseBranch) != "" {
			args = append(args, "--base", strings.TrimSpace(baseBranch))
		}
		cmd := exec.CommandContext(ctx, cmdName, args...)
		cmd.Dir = worktreePath
		if pyPath != "" {
			cmd.Env = append(os.Environ(), "PYTHONPATH="+pyPath)
		}
		out, err := cmd.CombinedOutput()
		if err == nil {
			var raw map[string]any
			if jErr := json.Unmarshal(out, &raw); jErr == nil {
				res := &RiskCheckResult{
					Engine:       "tmh",
					Tier:         strField(raw, "tier"),
					ChangedFiles: extractStringSlice(raw["changed_files"]),
					Reasons:      extractReasons(raw["reasons"]),
					Raw:          raw,
				}
				if len(res.ChangedFiles) == 0 {
					res.ChangedFiles = diff.ChangedFiles
				}
				if res.Tier == "" {
					res.Tier = "FAST_TRACK"
				}
				res.Summary = buildRiskSummary(res)
				return res, nil
			}
		}
	}

	tier := "CLEAN"
	if len(diff.ChangedFiles) > 0 {
		tier = "FAST_TRACK"
	}
	res := &RiskCheckResult{
		Engine:       "git-fallback",
		Tier:         tier,
		ChangedFiles: diff.ChangedFiles,
		Summary:      diff.DiffStat,
	}
	if res.Summary == "" {
		res.Summary = diff.StatusShort
	}
	if res.Summary == "" {
		res.Summary = "工作区干净，暂无未提交改动"
	}
	return res, nil
}

func extractStringSlice(v any) []string {
	arr, ok := v.([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(arr))
	for _, item := range arr {
		if s, ok := item.(string); ok && strings.TrimSpace(s) != "" {
			out = append(out, s)
		}
	}
	return out
}

func extractReasons(v any) []string {
	arr, ok := v.([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(arr))
	for _, item := range arr {
		switch x := item.(type) {
		case string:
			if strings.TrimSpace(x) != "" {
				out = append(out, x)
			}
		case map[string]any:
			if msg := strField(x, "reason", "message", "rule", "summary"); msg != "" {
				out = append(out, msg)
			}
		}
	}
	return out
}

func buildRiskSummary(r *RiskCheckResult) string {
	if r == nil {
		return ""
	}
	if len(r.Reasons) > 0 {
		return strings.Join(r.Reasons, "；")
	}
	if len(r.ChangedFiles) == 0 {
		return "TMH 80/20 本地预检通过（无高危命中）"
	}
	return strings.Join(r.ChangedFiles, ", ")
}
