package companion

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// DeepLinkAction represents a parsed webuddy:// URL command.
type DeepLinkAction struct {
	Raw        string `json:"raw"`
	Action     string `json:"action"` // eject | open | wake
	TicketID   string `json:"ticketId,omitempty"`
	ProjectID  string `json:"projectId,omitempty"`
	ReviewID   string `json:"reviewId,omitempty"`
	SpaceID    string `json:"spaceId,omitempty"`
	Branch     string `json:"branch,omitempty"`
	BaseBranch string `json:"baseBranch,omitempty"`
	RepoURL    string `json:"repoUrl,omitempty"`
	RepoPath   string `json:"repoPath,omitempty"`
	ServerURL  string `json:"serverUrl,omitempty"`
	Tool       string `json:"tool,omitempty"`
	File       string `json:"file,omitempty"`
	Line       int    `json:"line,omitempty"`
	Prompt     string `json:"prompt,omitempty"`
	Path       string `json:"path,omitempty"`
	Terminal   bool   `json:"terminal,omitempty"`
}

// DeepLinkResult summarizes the outcome of dispatching a webuddy:// action.
type DeepLinkResult struct {
	Action       string         `json:"action"`
	Worktree     *WorktreeEntry `json:"worktree,omitempty"`
	WokeTool     string         `json:"wokeTool,omitempty"`
	ServerSynced bool           `json:"serverSynced,omitempty"`
	Message      string         `json:"message"`
}

// ParseDeepLink parses and validates a webuddy:// URL.
func ParseDeepLink(rawURL string) (*DeepLinkAction, error) {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return nil, fmt.Errorf("invalid URL: %w", err)
	}
	if !strings.EqualFold(u.Scheme, "webuddy") {
		return nil, fmt.Errorf("unsupported URL scheme %q (expected webuddy://)", u.Scheme)
	}
	action := strings.ToLower(strings.TrimSpace(u.Host))
	if action == "" {
		action = strings.ToLower(strings.Trim(strings.TrimSpace(u.Path), "/"))
	}
	switch action {
	case "eject", "open", "wake":
	default:
		return nil, fmt.Errorf("unsupported webuddy:// action %q", action)
	}

	q := u.Query()
	lineNum, _ := strconv.Atoi(strings.TrimSpace(q.Get("line")))
	termFlag := strings.EqualFold(strings.TrimSpace(q.Get("terminal")), "true") || strings.TrimSpace(q.Get("terminal")) == "1"

	return &DeepLinkAction{
		Raw:        rawURL,
		Action:     action,
		TicketID:   strings.TrimSpace(q.Get("ticketId")),
		ProjectID:  strings.TrimSpace(q.Get("projectId")),
		ReviewID:   strings.TrimSpace(q.Get("reviewId")),
		SpaceID:    strings.TrimSpace(q.Get("spaceId")),
		Branch:     strings.TrimSpace(q.Get("branch")),
		BaseBranch: strings.TrimSpace(q.Get("baseBranch")),
		RepoURL:    firstNonEmptyStr(q.Get("repoCloneUrl"), q.Get("repo")),
		RepoPath:   strings.TrimSpace(q.Get("repoPath")),
		ServerURL:  strings.TrimRight(strings.TrimSpace(q.Get("server")), "/"),
		Tool:       firstNonEmptyStr(q.Get("tool"), q.Get("app")),
		File:       strings.TrimSpace(q.Get("file")),
		Line:       lineNum,
		Prompt:     strings.TrimSpace(q.Get("prompt")),
		Path:       firstNonEmptyStr(q.Get("path"), q.Get("worktree")),
		Terminal:   termFlag,
	}, nil
}

// DispatchDeepLink executes a webuddy:// deep link, optionally delegating to a live local daemon first.
func DispatchDeepLink(ctx context.Context, svc *Service, rawURL string, tryDaemonFirst bool) (*DeepLinkResult, error) {
	act, err := ParseDeepLink(rawURL)
	if err != nil {
		return nil, err
	}
	if tryDaemonFirst && svc != nil {
		addr := svc.Config().ListenAddr
		if addr != "" {
			if res, ok := forwardDeepLinkToDaemon(ctx, addr, rawURL); ok {
				return res, nil
			}
		}
	}

	switch act.Action {
	case "open":
		target := act.Path
		if target == "" {
			return nil, fmt.Errorf("open deep link requires path")
		}
		app := firstNonEmptyStr(act.Tool, PreferredDefaultDesktop(svc.Config(), svc.Tools()))
		if err := WakeDesktop(ctx, app, target, act.File, act.Line); err != nil {
			return nil, err
		}
		return &DeepLinkResult{
			Action:   "open",
			WokeTool: app,
			Message:  fmt.Sprintf("Opened %s in %s", target, app),
		}, nil

	case "wake":
		target := act.Path
		if target != "" {
			if wt, ok := svc.Worktrees.Get(target); ok {
				target = wt.Path
			}
		}
		if target == "" {
			return nil, fmt.Errorf("wake deep link requires path or worktree id")
		}
		tool := firstNonEmptyStr(act.Tool, PreferredDefaultTUI(svc.Config(), svc.Tools()))
		if isTUIID(tool) {
			if err := WakeTUIInNativeTerminal(ctx, tool, svc.Config().DefaultTerminal, target, act.Prompt); err != nil {
				return nil, err
			}
		} else {
			if err := WakeDesktop(ctx, tool, target, act.File, act.Line); err != nil {
				return nil, err
			}
		}
		return &DeepLinkResult{
			Action:   "wake",
			WokeTool: tool,
			Message:  fmt.Sprintf("Woke %s in %s", tool, target),
		}, nil

	case "eject":
		return svc.EjectAndWake(ctx, EjectWakeRequest{
			ReviewID:   act.ReviewID,
			SpaceID:    act.SpaceID,
			TicketID:   act.TicketID,
			ProjectID:  act.ProjectID,
			Branch:     act.Branch,
			BaseBranch: act.BaseBranch,
			CloneURL:   act.RepoURL,
			RepoPath:   act.RepoPath,
			Tool:       act.Tool,
			File:       act.File,
			Line:       act.Line,
			Prompt:     act.Prompt,
			ServerURL:  act.ServerURL,
			InTerminal: act.Terminal,
		})
	default:
		return nil, fmt.Errorf("unsupported action %q", act.Action)
	}
}

func forwardDeepLinkToDaemon(ctx context.Context, addr, rawURL string) (*DeepLinkResult, bool) {
	payload, _ := json.Marshal(map[string]string{"url": rawURL})
	c := &http.Client{Timeout: 1500 * time.Millisecond}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+addr+"/api/deeplink", bytes.NewReader(payload))
	if err != nil {
		return nil, false
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.Do(req)
	if err != nil {
		return nil, false
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return nil, false
	}
	var res DeepLinkResult
	if err := json.NewDecoder(resp.Body).Decode(&res); err != nil {
		return nil, false
	}
	return &res, true
}

func isTUIID(id string) bool {
	switch strings.ToLower(strings.TrimSpace(id)) {
	case "claude", "codex", "gemini", "opencode", "kimi", "kimi-code", "cursor-agent", "shell", "zsh", "bash":
		return true
	default:
		return false
	}
}
