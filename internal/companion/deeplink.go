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
	Action       string `json:"action"` // eject | open | wake | topic | pair | continue
	TopicID      string `json:"topicId,omitempty"`
	CheckpointID string `json:"checkpointId,omitempty"`
	CollabMode   string `json:"collabMode,omitempty"` // handoff | co_work | watch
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
	ReadOnly   bool   `json:"readOnly,omitempty"`
	LoginName  string `json:"loginName,omitempty"`
	HasCode    bool   `json:"hasCode,omitempty"`
	// Code is intentionally excluded from JSON so short-lived pairing/invite codes are never logged or emitted to UI state.
	Code string `json:"-"`
}

// DeepLinkResult summarizes the outcome of dispatching a webuddy:// action.
type DeepLinkResult struct {
	OK              bool                    `json:"ok"`
	Action          string                  `json:"action"`
	ReadOnly        bool                    `json:"readOnly,omitempty"`
	TopicID         string                  `json:"topicId,omitempty"`
	TopicTitle      string                  `json:"topicTitle,omitempty"`
	ProjectID       string                  `json:"projectId,omitempty"`
	CheckpointID    string                  `json:"checkpointId,omitempty"`
	WorktreeID      string                  `json:"worktreeId,omitempty"`
	WorktreePath    string                  `json:"worktreePath,omitempty"`
	ServerURL       string                  `json:"serverUrl,omitempty"`
	Verified        bool                    `json:"verified,omitempty"`
	Located         bool                    `json:"located,omitempty"`
	RequiresPairing bool                    `json:"requiresPairing,omitempty"`
	Paired          bool                    `json:"paired,omitempty"`
	User            *UserInfo               `json:"user,omitempty"`
	Team            *OnboardingTeamInfo     `json:"team,omitempty"`
	Projects        []OnboardingProjectInfo `json:"projects,omitempty"`
	Worktree        *WorktreeEntry          `json:"worktree,omitempty"`
	WokeTool        string                  `json:"wokeTool,omitempty"`
	ServerSynced    bool                    `json:"serverSynced,omitempty"`
	Code            string                  `json:"code,omitempty"`
	Error           string                  `json:"error,omitempty"`
	Message         string                  `json:"message"`
}

func hasForbiddenLongLivedCredentialParam(q url.Values) bool {
	for k, vals := range q {
		switch strings.ToLower(strings.TrimSpace(k)) {
		case "token", "apitoken", "api_token", "sessiontoken", "session_token", "password", "secret":
			for _, v := range vals {
				if strings.TrimSpace(v) != "" {
					return true
				}
			}
		}
	}
	return false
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
	q := u.Query()
	if hasForbiddenLongLivedCredentialParam(q) {
		return nil, &OnboardingError{
			Status: http.StatusBadRequest,
			Code:   "credential_in_url_forbidden",
			Msg:    "禁止在 webuddy:// 链接中传递长期凭据，请使用短期一次性邀请码或配对码",
		}
	}

	action := strings.ToLower(strings.TrimSpace(u.Host))
	pathRest := strings.Trim(strings.TrimSpace(u.Path), "/")
	if action == "" && pathRest != "" {
		if head, tail, ok := strings.Cut(pathRest, "/"); ok {
			action = strings.ToLower(strings.TrimSpace(head))
			pathRest = strings.TrimSpace(tail)
		} else {
			action = strings.ToLower(pathRest)
			pathRest = ""
		}
	}
	switch action {
	case "eject", "open", "wake", "continue":
	case "topic", "locate":
		action = "topic"
	case "pair", "join":
		action = "pair"
	default:
		return nil, fmt.Errorf("unsupported webuddy:// action %q", action)
	}

	lineNum, _ := strconv.Atoi(strings.TrimSpace(q.Get("line")))
	termFlag := strings.EqualFold(strings.TrimSpace(q.Get("terminal")), "true") || strings.TrimSpace(q.Get("terminal")) == "1"

	topicID := strings.TrimSpace(firstNonEmptyStr(q.Get("topicId"), q.Get("topic")))
	if action == "topic" && topicID == "" && pathRest != "" && !strings.Contains(pathRest, "/") {
		topicID = pathRest
	}
	checkpointID := strings.TrimSpace(firstNonEmptyStr(q.Get("checkpointId"), q.Get("cp")))
	if action == "continue" && checkpointID == "" && pathRest != "" && !strings.Contains(pathRest, "/") {
		checkpointID = pathRest
	}
	collabMode := strings.ToLower(strings.TrimSpace(firstNonEmptyStr(q.Get("mode"), q.Get("collabMode"))))
	code := strings.TrimSpace(firstNonEmptyStr(q.Get("code"), q.Get("pairCode"), q.Get("inviteCode")))
	serverURL := strings.TrimRight(strings.TrimSpace(firstNonEmptyStr(q.Get("server"), q.Get("serverUrl"))), "/")

	if action == "topic" && topicID == "" {
		return nil, &OnboardingError{
			Status: http.StatusBadRequest,
			Code:   "topic_id_required",
			Msg:    "只读议题链接缺少 topicId",
		}
	}
	if action == "continue" && checkpointID == "" && strings.TrimSpace(q.Get("projectId")) == "" {
		return nil, &OnboardingError{
			Status: http.StatusBadRequest,
			Code:   "checkpoint_or_project_required",
			Msg:    "接力链接缺少 checkpointId 或 projectId",
		}
	}
	if action == "pair" && code == "" {
		return nil, &OnboardingError{
			Status: http.StatusBadRequest,
			Code:   "invite_code_required",
			Msg:    "配对回连链接缺少一次性配对码",
		}
	}

	return &DeepLinkAction{
		Raw:        SanitizeDeepLinkURL(rawURL),
		Action:       action,
		TopicID:      topicID,
		CheckpointID: checkpointID,
		CollabMode:   collabMode,
		TicketID:   strings.TrimSpace(q.Get("ticketId")),
		ProjectID:  strings.TrimSpace(q.Get("projectId")),
		ReviewID:   strings.TrimSpace(q.Get("reviewId")),
		SpaceID:    strings.TrimSpace(q.Get("spaceId")),
		Branch:     strings.TrimSpace(q.Get("branch")),
		BaseBranch: strings.TrimSpace(q.Get("baseBranch")),
		RepoURL:    firstNonEmptyStr(q.Get("repoCloneUrl"), q.Get("repo")),
		RepoPath:   strings.TrimSpace(q.Get("repoPath")),
		ServerURL:  serverURL,
		Tool:       firstNonEmptyStr(q.Get("tool"), q.Get("app")),
		File:       strings.TrimSpace(q.Get("file")),
		Line:       lineNum,
		Prompt:     strings.TrimSpace(q.Get("prompt")),
		Path:       firstNonEmptyStr(q.Get("path"), q.Get("worktree")),
		Terminal:   termFlag,
		ReadOnly:   action == "topic" || action == "pair",
		LoginName:  strings.TrimSpace(q.Get("loginName")),
		HasCode:    code != "",
		Code:       code,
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
	case "topic":
		// Strictly read-only: verifies auth and project membership, never creates worktrees,
		// never spawns PTYs, never dispatches commands, and never starts a model.
		return VerifyReadOnlyTopicAccess(ctx, svc, act.TopicID, act.ProjectID, act.ServerURL)

	case "pair":
		// Strictly pairing callback: exchanges short-lived single-use code, reads back verified
		// user + team + accessible projects, and optionally verifies an accompanying read-only topicId.
		joinRes, jErr := JoinWithInviteCode(ctx, svc, OnboardingJoinRequest{
			ServerURL:  act.ServerURL,
			InviteCode: act.Code,
			LoginName:  act.LoginName,
		})
		if jErr != nil {
			return nil, jErr
		}
		res := &DeepLinkResult{
			OK:        true,
			Action:    "pair",
			ReadOnly:  true,
			Paired:    true,
			ServerURL: joinRes.ServerURL,
			User:      joinRes.User,
			Team:      joinRes.Team,
			Projects:  joinRes.Projects,
			TopicID:   firstNonEmptyStr(act.TopicID, joinRes.TopicID),
			ProjectID: firstNonEmptyStr(act.ProjectID, joinRes.ProjectID),
			Message: fmt.Sprintf("已加入团队「%s」（%s）",
				firstNonEmptyStr(joinRes.Team.Name, joinRes.Team.ID),
				firstNonEmptyStr(joinRes.User.ChineseName, joinRes.User.LoginName),
			),
		}
		if res.TopicID != "" {
			if topicCheck, tErr := VerifyReadOnlyTopicAccess(ctx, svc, res.TopicID, res.ProjectID, ""); tErr == nil && topicCheck != nil && topicCheck.Verified {
				res.Verified = true
				res.TopicID = topicCheck.TopicID
				res.TopicTitle = topicCheck.TopicTitle
				res.ProjectID = topicCheck.ProjectID
			}
		}
		return res, nil

	case "continue":
		if act.CheckpointID != "" {
			cpRes, err := svc.ContinueFromCheckpoint(ctx, ContinueCheckpointRequest{
				CheckpointID: act.CheckpointID,
				CollabMode:   act.CollabMode,
				Wake:         act.Terminal,
				Tool:         act.Tool,
			})
			if err != nil {
				return nil, err
			}
			woke := ""
			if cpRes.ModelCallsMade > 0 {
				woke = cpRes.ToolID
			}
			ok := cpRes.Status == "restored" || cpRes.Status == "discussion_only"
			wtID, wtPath := "", ""
			if cpRes.Worktree != nil {
				wtID = cpRes.Worktree.ID
				wtPath = cpRes.Worktree.Path
			}
			errMsg := ""
			if !ok {
				errMsg = cpRes.Message
			}
			return &DeepLinkResult{
				OK:           ok,
				Action:       "continue",
				ProjectID:    cpRes.ProjectID,
				TopicID:      cpRes.WorkItemID,
				CheckpointID: cpRes.CheckpointID,
				WorktreeID:   wtID,
				WorktreePath: wtPath,
				Verified:     cpRes.CodeRestored && cpRes.TreeMatched,
				Worktree:     cpRes.Worktree,
				WokeTool:     woke,
				Code:         cpRes.Status,
				Error:        errMsg,
				Message:      cpRes.Message,
			}, nil
		}
		prepRes, err := svc.EnsureProjectReady(ctx, EnsureProjectReadyRequest{
			ProjectID: act.ProjectID,
			TicketID:  act.TicketID,
			Branch:    act.Branch,
		})
		if err != nil {
			return nil, err
		}
		ok := prepRes.CodeReady && prepRes.Worktree != nil
		wtID, wtPath := "", ""
		if prepRes.Worktree != nil {
			wtID = prepRes.Worktree.ID
			wtPath = prepRes.Worktree.Path
		}
		errMsg := ""
		if !ok {
			errMsg = prepRes.Message
		}
		return &DeepLinkResult{
			OK:           ok,
			Action:       "continue",
			ProjectID:    prepRes.ProjectID,
			WorktreeID:   wtID,
			WorktreePath: wtPath,
			Verified:     prepRes.CodeReady,
			Worktree:     prepRes.Worktree,
			Code:         prepRes.ActionCode,
			Error:        errMsg,
			Message:      prepRes.Message,
		}, nil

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
			OK:       true,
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
			OK:       true,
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
