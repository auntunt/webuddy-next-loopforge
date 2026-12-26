package companion

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

// OnboardingError carries a machine-readable error code safe to display in UI without leaking credentials.
type OnboardingError struct {
	Status int
	Code   string
	Msg    string
}

func (e *OnboardingError) Error() string {
	if e == nil {
		return ""
	}
	return e.Msg
}

// OnboardingTeamInfo describes the verified active team/tenant returned by the Webuddy server.
type OnboardingTeamInfo struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Slug        string `json:"slug,omitempty"`
	Role        string `json:"role,omitempty"`
	MemberCount int    `json:"memberCount,omitempty"`
}

// OnboardingProjectInfo describes an accessible project and whether execution capacity is online for it.
type OnboardingProjectInfo struct {
	ID                  string `json:"id"`
	Key                 string `json:"key"`
	Name                string `json:"name"`
	Description         string `json:"description,omitempty"`
	DefaultRepositoryID string `json:"defaultRepositoryId,omitempty"`
	HasRepository       bool   `json:"hasRepository"`
	Runnable            bool   `json:"runnable"`
	RunnableReason      string `json:"runnableReason,omitempty"`
	OnlineRunners       int    `json:"onlineRunners"`
	OnlineCompanions    int    `json:"onlineCompanions"`
}

// OnboardingDeviceSummary separates team/duty execution devices from the local desktop connection.
type OnboardingDeviceSummary struct {
	OnlineCount     int `json:"onlineCount"`
	OwnOnlineCount  int `json:"ownOnlineCount"`
	TeamOnlineCount int `json:"teamOnlineCount"`
	DutyOnlineCount int `json:"dutyOnlineCount"`
}

// OnboardingSessionVerification is the authoritative read-back result from a target Webuddy server.
type OnboardingSessionVerification struct {
	Verified  bool                    `json:"verified"`
	ServerURL string                  `json:"serverUrl"`
	User      *UserInfo               `json:"user,omitempty"`
	Team      *OnboardingTeamInfo     `json:"team,omitempty"`
	Projects  []OnboardingProjectInfo `json:"projects"`
	Devices   OnboardingDeviceSummary `json:"devices"`
	CheckedAt string                  `json:"checkedAt,omitempty"`
	Code      string                  `json:"code,omitempty"`
	Error     string                  `json:"error,omitempty"`
}

// OnboardingStatus separates team membership, local device online state, and project runnability.
type OnboardingStatus struct {
	TeamConnected         bool                    `json:"teamConnected"`
	TokenConfigured       bool                    `json:"tokenConfigured"`
	ServerURL             string                  `json:"serverUrl"`
	User                  *UserInfo               `json:"user,omitempty"`
	Team                  *OnboardingTeamInfo     `json:"team,omitempty"`
	Projects              []OnboardingProjectInfo `json:"projects"`
	Devices               OnboardingDeviceSummary `json:"devices"`
	DeviceOnline          bool                    `json:"deviceOnline"`
	LocalExecutionEnabled bool                    `json:"localExecutionEnabled"`
	LocalToolsCount       int                     `json:"localToolsCount"`
	WorktreeCount         int                     `json:"worktreeCount"`
	RunnableProjectCount  int                     `json:"runnableProjectCount"`
	CheckedAt             string                  `json:"checkedAt"`
	Code                  string                  `json:"code,omitempty"`
	Error                 string                  `json:"error,omitempty"`
}

// OnboardingJoinRequest exchanges a short-lived single-use invite or pairing code.
type OnboardingJoinRequest struct {
	ServerURL  string `json:"serverUrl"`
	InviteCode string `json:"inviteCode"`
	Code       string `json:"code"`
	LoginName  string `json:"loginName,omitempty"`
	DeviceName string `json:"deviceName,omitempty"`
}

// OnboardingJoinResult reports the verified post-join state (never returning raw tokens to the UI).
type OnboardingJoinResult struct {
	OK        bool                    `json:"ok"`
	Joined    bool                    `json:"joined"`
	ServerURL string                  `json:"serverUrl"`
	Kind      string                  `json:"kind,omitempty"`
	User      *UserInfo               `json:"user"`
	Team      *OnboardingTeamInfo     `json:"team"`
	Projects  []OnboardingProjectInfo `json:"projects"`
	Devices   OnboardingDeviceSummary `json:"devices"`
	TopicID   string                  `json:"topicId,omitempty"`
	ProjectID string                  `json:"projectId,omitempty"`
	Status    OnboardingStatus        `json:"status"`
}

func normalizeTargetServerURL(raw, fallback string) (string, error) {
	candidate := strings.TrimRight(strings.TrimSpace(raw), "/")
	if candidate == "" {
		candidate = strings.TrimRight(strings.TrimSpace(fallback), "/")
	}
	u, err := url.Parse(candidate)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return "", &OnboardingError{
			Status: http.StatusBadRequest,
			Code:   "invalid_server_url",
			Msg:    "请输入有效的团队服务器地址（需以 http:// 或 https:// 开头）",
		}
	}
	return candidate, nil
}

// VerifySessionAgainstServer verifies that the token authenticates a real non-guest user,
// resolves their active team, and loads accessible projects from the target server.
func VerifySessionAgainstServer(ctx context.Context, serverURL, token string) (*OnboardingSessionVerification, error) {
	base, err := normalizeTargetServerURL(serverURL, "")
	if err != nil {
		return nil, err
	}
	tok := strings.TrimSpace(token)
	if tok == "" {
		return nil, &OnboardingError{
			Status: http.StatusUnauthorized,
			Code:   "credential_required",
			Msg:    "尚未配置有效团队会话，请输入短期邀请码加入团队",
		}
	}

	httpClient := &http.Client{Transport: apiTransport, Timeout: 10 * time.Second}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/api/onboarding/session", nil)
	if err != nil {
		return nil, &OnboardingError{Status: http.StatusBadRequest, Code: "invalid_server_url", Msg: "无效的团队服务器地址"}
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Accept", "application/json")

	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, &OnboardingError{
			Status: http.StatusBadGateway,
			Code:   "server_unreachable",
			Msg:    "无法连接到团队服务器，请检查服务器地址或网络后重试",
		}
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))

	if resp.StatusCode == http.StatusNotFound {
		// Backward-compatible fallback for servers that do not yet expose /api/onboarding/session.
		return verifySessionLegacy(ctx, base, tok)
	}
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return nil, &OnboardingError{
			Status: http.StatusUnauthorized,
			Code:   "unauthorized",
			Msg:    "团队会话无效或已失效，请重新输入短期邀请码加入",
		}
	}
	if resp.StatusCode >= 400 {
		return nil, &OnboardingError{
			Status: http.StatusBadGateway,
			Code:   "server_error",
			Msg:    fmt.Sprintf("团队服务器返回异常（HTTP %d），请稍后重试", resp.StatusCode),
		}
	}

	var wire struct {
		OK        bool                    `json:"ok"`
		Verified  bool                    `json:"verified"`
		CheckedAt string                  `json:"checkedAt"`
		User      *UserInfo               `json:"user"`
		Team      *OnboardingTeamInfo     `json:"team"`
		Projects  []OnboardingProjectInfo `json:"projects"`
		Devices   OnboardingDeviceSummary `json:"devices"`
	}
	if err := json.Unmarshal(body, &wire); err != nil {
		return nil, &OnboardingError{
			Status: http.StatusBadGateway,
			Code:   "verification_incomplete",
			Msg:    "团队服务器返回的会话信息格式异常，无法确认已入组",
		}
	}
	if !wire.OK || !wire.Verified || wire.User == nil || wire.User.IsGuest || (wire.User.ID <= 0 && strings.TrimSpace(wire.User.LoginName) == "") {
		return nil, &OnboardingError{
			Status: http.StatusUnauthorized,
			Code:   "verification_incomplete",
			Msg:    "未能从目标服务器确认当前成员身份，请重试",
		}
	}
	if wire.Team == nil || (strings.TrimSpace(wire.Team.Name) == "" && strings.TrimSpace(wire.Team.ID) == "") {
		return nil, &OnboardingError{
			Status: http.StatusBadGateway,
			Code:   "verification_incomplete",
			Msg:    "未能从目标服务器读回所属团队信息，暂不能确认已入组",
		}
	}
	if wire.Projects == nil {
		wire.Projects = []OnboardingProjectInfo{}
	}
	checkedAt := strings.TrimSpace(wire.CheckedAt)
	if checkedAt == "" {
		checkedAt = time.Now().UTC().Format(time.RFC3339)
	}
	return &OnboardingSessionVerification{
		Verified:  true,
		ServerURL: base,
		User:      wire.User,
		Team:      wire.Team,
		Projects:  wire.Projects,
		Devices:   wire.Devices,
		CheckedAt: checkedAt,
	}, nil
}

func verifySessionLegacy(ctx context.Context, base, tok string) (*OnboardingSessionVerification, error) {
	client := NewClient(base, tok)
	user, err := client.CurrentUser(ctx)
	if err != nil || user == nil || user.IsGuest || (user.ID <= 0 && strings.TrimSpace(user.LoginName) == "") {
		return nil, &OnboardingError{
			Status: http.StatusUnauthorized,
			Code:   "unauthorized",
			Msg:    "未能从目标服务器确认当前成员身份，请检查邀请码或凭证",
		}
	}
	projects, err := client.ListProjects(ctx)
	if err != nil {
		return nil, &OnboardingError{
			Status: http.StatusBadGateway,
			Code:   "verification_incomplete",
			Msg:    "已识别账号但未能加载有权访问的项目列表，请稍后重试",
		}
	}

	team := &OnboardingTeamInfo{ID: "default", Name: "默认团队空间"}
	var tenantResp struct {
		ActiveTenantID string `json:"activeTenantId"`
		Tenants        []struct {
			ID          string `json:"id"`
			Name        string `json:"name"`
			Slug        string `json:"slug"`
			MyRole      string `json:"myRole"`
			MemberCount int    `json:"memberCount"`
		} `json:"tenants"`
	}
	if err := client.getJSON(ctx, "/api/tenants", &tenantResp); err == nil && len(tenantResp.Tenants) > 0 {
		chosen := tenantResp.Tenants[0]
		for _, t := range tenantResp.Tenants {
			if t.ID == tenantResp.ActiveTenantID {
				chosen = t
				break
			}
		}
		team = &OnboardingTeamInfo{
			ID:          chosen.ID,
			Name:        firstNonEmptyStr(chosen.Name, chosen.ID),
			Slug:        chosen.Slug,
			Role:        chosen.MyRole,
			MemberCount: chosen.MemberCount,
		}
	}

	outProjects := make([]OnboardingProjectInfo, 0, len(projects))
	for _, p := range projects {
		outProjects = append(outProjects, OnboardingProjectInfo{
			ID:                  p.ID,
			Key:                 p.Key,
			Name:                p.Name,
			Description:         p.Description,
			DefaultRepositoryID: p.DefaultRepositoryID,
			HasRepository:       strings.TrimSpace(p.DefaultRepositoryID) != "",
		})
	}
	return &OnboardingSessionVerification{
		Verified:  true,
		ServerURL: base,
		User:      user,
		Team:      team,
		Projects:  outProjects,
		CheckedAt: time.Now().UTC().Format(time.RFC3339),
	}, nil
}

// JoinWithInviteCode exchanges a short-lived single-use invite or pairing code with the target server,
// reads back verified user + team + accessible projects, and ONLY THEN saves the session.
func JoinWithInviteCode(ctx context.Context, svc *Service, req OnboardingJoinRequest) (*OnboardingJoinResult, error) {
	if svc == nil {
		return nil, &OnboardingError{Status: http.StatusInternalServerError, Code: "service_unavailable", Msg: "本地 Companion 服务未就绪"}
	}
	prev := svc.Config()
	targetURL, err := normalizeTargetServerURL(req.ServerURL, prev.ServerURL)
	if err != nil {
		return nil, err
	}
	rawCode := strings.TrimSpace(req.InviteCode)
	if rawCode == "" {
		rawCode = strings.TrimSpace(req.Code)
	}
	if rawCode == "" {
		return nil, &OnboardingError{
			Status: http.StatusBadRequest,
			Code:   "invite_code_required",
			Msg:    "请输入短期一次性邀请码后再加入团队",
		}
	}

	deviceName := strings.TrimSpace(req.DeviceName)
	if deviceName == "" {
		deviceName = strings.TrimSpace(prev.DeviceName)
	}
	if deviceName == "" {
		if hn, hErr := os.Hostname(); hErr == nil {
			deviceName = strings.TrimSpace(hn)
		}
	}

	payload, _ := json.Marshal(map[string]any{
		"code":       rawCode,
		"deviceId":   strings.TrimSpace(prev.DeviceID),
		"deviceName": deviceName,
		"loginName":  strings.TrimSpace(req.LoginName),
	})

	httpClient := &http.Client{Transport: apiTransport, Timeout: 12 * time.Second}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, targetURL+"/api/onboarding/exchange", bytes.NewReader(payload))
	if err != nil {
		return nil, &OnboardingError{Status: http.StatusBadRequest, Code: "invalid_server_url", Msg: "无效的团队服务器地址"}
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "application/json")

	resp, err := httpClient.Do(httpReq)
	if err != nil {
		return nil, &OnboardingError{
			Status: http.StatusBadGateway,
			Code:   "server_unreachable",
			Msg:    "无法连接到团队服务器，请检查服务器地址或网络后重试",
		}
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))

	if resp.StatusCode >= 400 {
		var errBody struct {
			Code  string `json:"code"`
			Error string `json:"error"`
		}
		_ = json.Unmarshal(body, &errBody)
		code := strings.TrimSpace(errBody.Code)
		msg := strings.TrimSpace(errBody.Error)
		if code == "" {
			switch resp.StatusCode {
			case http.StatusConflict:
				code = "invite_already_used"
			case http.StatusGone:
				code = "invite_expired"
			case http.StatusNotFound:
				code = "invite_invalid"
			case http.StatusBadRequest:
				code = "invite_code_required"
			default:
				code = "exchange_failed"
			}
		}
		if msg == "" {
			msg = fmt.Sprintf("邀请码验证失败（HTTP %d），请核对后重试", resp.StatusCode)
		}
		return nil, &OnboardingError{
			Status: resp.StatusCode,
			Code:   code,
			Msg:    msg,
		}
	}

	var exch struct {
		OK           bool                    `json:"ok"`
		SessionToken string                  `json:"sessionToken"`
		Kind         string                  `json:"kind"`
		TopicID      string                  `json:"topicId"`
		ProjectID    string                  `json:"projectId"`
		User         *UserInfo               `json:"user"`
		Team         *OnboardingTeamInfo     `json:"team"`
		Projects     []OnboardingProjectInfo `json:"projects"`
		Devices      OnboardingDeviceSummary `json:"devices"`
	}
	if err := json.Unmarshal(body, &exch); err != nil || !exch.OK || strings.TrimSpace(exch.SessionToken) == "" {
		return nil, &OnboardingError{
			Status: http.StatusBadGateway,
			Code:   "exchange_failed",
			Msg:    "服务器未返回有效桌面会话，请重试",
		}
	}

	// Mandatory authoritative read-back from the target server BEFORE persisting or reporting joined!
	verified, err := VerifySessionAgainstServer(ctx, targetURL, exch.SessionToken)
	if err != nil {
		return nil, err
	}

	next := svc.Config()
	next.ServerURL = targetURL
	next.APIToken = strings.TrimSpace(exch.SessionToken)
	if err := svc.UpdateConfig(next); err != nil {
		return nil, &OnboardingError{
			Status: http.StatusInternalServerError,
			Code:   "config_save_failed",
			Msg:    "保存本地会话失败: " + err.Error(),
		}
	}

	status := buildOnboardingStatus(ctx, svc, verified, nil)
	return &OnboardingJoinResult{
		OK:        true,
		Joined:    true,
		ServerURL: targetURL,
		Kind:      exch.Kind,
		User:      verified.User,
		Team:      verified.Team,
		Projects:  verified.Projects,
		Devices:   verified.Devices,
		TopicID:   strings.TrimSpace(exch.TopicID),
		ProjectID: strings.TrimSpace(exch.ProjectID),
		Status:    status,
	}, nil
}

// GetOnboardingStatus probes the target server when a token is configured and returns
// cleanly separated team-connected, device-online, and project-runnable states.
func GetOnboardingStatus(ctx context.Context, svc *Service) OnboardingStatus {
	if svc == nil {
		return OnboardingStatus{
			DeviceOnline: false,
			Projects:     []OnboardingProjectInfo{},
			CheckedAt:    time.Now().UTC().Format(time.RFC3339),
			Code:         "service_unavailable",
			Error:        "本地 Companion 服务未就绪",
		}
	}
	cfg := svc.Config()
	if !cfg.HasAPIToken() {
		return buildOnboardingStatus(ctx, svc, nil, &OnboardingError{
			Status: http.StatusUnauthorized,
			Code:   "not_connected",
			Msg:    "尚未加入团队",
		})
	}
	ver, err := VerifySessionAgainstServer(ctx, cfg.ServerURL, cfg.APIToken)
	return buildOnboardingStatus(ctx, svc, ver, err)
}

func buildOnboardingStatus(ctx context.Context, svc *Service, ver *OnboardingSessionVerification, verErr error) OnboardingStatus {
	cfg := svc.Config()
	tools := svc.Tools()
	aiTools := 0
	for _, t := range tools {
		if t.Available && t.Kind == "tui" && t.ID != "shell" {
			aiTools++
		}
	}
	wtCount := 0
	if svc.Worktrees != nil {
		wtCount = len(svc.Worktrees.List(ctx, svc.PTYs.List()))
	}
	localExecEnabled := cfg.Runner.Enabled || len(cfg.RepoPaths) > 0 || wtCount > 0

	st := OnboardingStatus{
		TeamConnected:         false,
		TokenConfigured:       cfg.HasAPIToken(),
		ServerURL:             cfg.ServerURL,
		Projects:              []OnboardingProjectInfo{},
		DeviceOnline:          true,
		LocalExecutionEnabled: localExecEnabled,
		LocalToolsCount:       aiTools,
		WorktreeCount:         wtCount,
		CheckedAt:             time.Now().UTC().Format(time.RFC3339),
	}
	if ver != nil && ver.Verified {
		st.TeamConnected = true
		st.ServerURL = ver.ServerURL
		st.User = ver.User
		st.Team = ver.Team
		st.Projects = ver.Projects
		st.Devices = ver.Devices
		if ver.CheckedAt != "" {
			st.CheckedAt = ver.CheckedAt
		}
		for _, p := range ver.Projects {
			if p.Runnable {
				st.RunnableProjectCount++
			}
		}
		return st
	}
	if verErr != nil {
		var oe *OnboardingError
		if errors.As(verErr, &oe) {
			st.Code = oe.Code
			st.Error = oe.Msg
		} else {
			st.Code = "verification_failed"
			st.Error = verErr.Error()
		}
	}
	return st
}

// VerifyReadOnlyTopicAccess verifies auth and project membership for a read-only topic deep link.
// It NEVER creates worktrees, spawns PTYs, dispatches commands, or starts a model.
func VerifyReadOnlyTopicAccess(ctx context.Context, svc *Service, topicID, expectedProjectID, hintServerURL string) (*DeepLinkResult, error) {
	tid := strings.TrimSpace(topicID)
	pidHint := strings.TrimSpace(expectedProjectID)
	serverHint := strings.TrimRight(strings.TrimSpace(hintServerURL), "/")
	if tid == "" {
		return nil, &OnboardingError{
			Status: http.StatusBadRequest,
			Code:   "topic_id_required",
			Msg:    "议题链接缺少 topicId",
		}
	}
	if svc == nil {
		return nil, &OnboardingError{
			Status: http.StatusInternalServerError,
			Code:   "service_unavailable",
			Msg:    "本地 Companion 服务未就绪",
		}
	}
	cfg := svc.Config()
	if !cfg.HasAPIToken() {
		return &DeepLinkResult{
			OK:              true,
			Action:          "topic",
			ReadOnly:        true,
			TopicID:         tid,
			ProjectID:       pidHint,
			ServerURL:       firstNonEmptyStr(serverHint, cfg.ServerURL),
			Verified:        false,
			Located:         false,
			RequiresPairing: true,
			Code:            "pairing_required",
			Message:         "尚未加入团队，已暂存目标议题；完成加入后将自动在应用内只读打开",
		}, nil
	}

	ver, err := VerifySessionAgainstServer(ctx, cfg.ServerURL, cfg.APIToken)
	if err != nil {
		var oe *OnboardingError
		if errors.As(err, &oe) && oe.Code == "unauthorized" {
			return &DeepLinkResult{
				OK:              true,
				Action:          "topic",
				ReadOnly:        true,
				TopicID:         tid,
				ProjectID:       pidHint,
				ServerURL:       firstNonEmptyStr(serverHint, cfg.ServerURL),
				Verified:        false,
				Located:         false,
				RequiresPairing: true,
				Code:            "pairing_required",
				Message:         "当前团队会话已失效，已暂存目标议题；重新连接后将自动打开",
			}, nil
		}
		return nil, err
	}

	detail, err := svc.API().GetWorkItem(ctx, tid)
	if err != nil {
		var hs *HTTPStatusError
		if errors.As(err, &hs) {
			switch hs.StatusCode {
			case http.StatusUnauthorized:
				return &DeepLinkResult{
					OK:              true,
					Action:          "topic",
					ReadOnly:        true,
					TopicID:         tid,
					ProjectID:       pidHint,
					ServerURL:       cfg.ServerURL,
					Verified:        false,
					Located:         false,
					RequiresPairing: true,
					Code:            "pairing_required",
					Message:         "当前团队会话已失效，请重新连接后查看工作项",
				}, nil
			case http.StatusForbidden:
				return nil, &OnboardingError{
					Status: http.StatusForbidden,
					Code:   "topic_forbidden",
					Msg:    "当前账号无权查看该工作项",
				}
			case http.StatusNotFound:
				return nil, &OnboardingError{
					Status: http.StatusNotFound,
					Code:   "topic_not_found",
					Msg:    "未找到该工作项，请核对链接是否正确",
				}
			}
		}
		return nil, &OnboardingError{
			Status: http.StatusBadGateway,
			Code:   "topic_fetch_failed",
			Msg:    "校验工作项归属失败，请稍后重试",
		}
	}

	topicPID := strings.TrimSpace(detail.WorkItem.ProjectID)
	if pidHint != "" && topicPID != "" && pidHint != topicPID {
		return nil, &OnboardingError{
			Status: http.StatusForbidden,
			Code:   "topic_project_mismatch",
			Msg:    "工作项所属项目与链接声明的项目不一致，已拦截打开",
		}
	}
	if topicPID != "" {
		allowed := false
		for _, p := range ver.Projects {
			if p.ID == topicPID {
				allowed = true
				break
			}
		}
		if !allowed {
			return nil, &OnboardingError{
				Status: http.StatusForbidden,
				Code:   "topic_forbidden",
				Msg:    "当前账号无权访问该工作项所属项目",
			}
		}
	}

	return &DeepLinkResult{
		OK:         true,
		Action:     "topic",
		ReadOnly:   true,
		TopicID:    firstNonEmptyStr(detail.WorkItem.ID, tid),
		TopicTitle: strings.TrimSpace(detail.WorkItem.Title),
		ProjectID:  topicPID,
		ServerURL:  cfg.ServerURL,
		Verified:   true,
		Located:    false, // Located becomes true only in the desktop UI after openInAppTopic runs.
		User:       ver.User,
		Team:       ver.Team,
		Message:    fmt.Sprintf("已校验议题「%s」，准备在应用内只读打开", firstNonEmptyStr(detail.WorkItem.Title, tid)),
	}, nil
}

// SanitizeDeepLinkURL strips sensitive pairing/invite/token query parameters so secrets never enter logs or events.
func SanitizeDeepLinkURL(rawURL string) string {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return ""
	}
	q := u.Query()
	for k := range q {
		switch strings.ToLower(strings.TrimSpace(k)) {
		case "code", "paircode", "pair_code", "invitecode", "invite_code", "token", "apitoken", "api_token", "sessiontoken", "secret", "password":
			q.Set(k, "[REDACTED]")
		}
	}
	u.RawQuery = q.Encode()
	return u.String()
}
