package companion

import (
	"agentflow/internal/domain"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"strings"

	"github.com/gin-gonic/gin"
)

func normalizeDispatchTool(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "claude":
		return "claude"
	case "kimi", "kimi-code":
		return "kimi"
	case "codex":
		return "codex"
	default:
		return "codex"
	}
}

func buildWorkItemLoopPrompt(wi domain.WorkItem) string {
	var b strings.Builder
	title := strings.TrimSpace(wi.Title)
	if wi.Key != "" {
		b.WriteString(fmt.Sprintf("# 任务 [%s] %s\n\n", strings.TrimSpace(wi.Key), title))
	} else if title != "" {
		b.WriteString(fmt.Sprintf("# 任务 %s\n\n", title))
	}
	if intent := strings.TrimSpace(wi.IntentMarkdown); intent != "" {
		b.WriteString("## 需求说明\n\n")
		b.WriteString(intent + "\n\n")
	}
	if ac := strings.TrimSpace(wi.AcceptanceCriteria); ac != "" {
		b.WriteString("## 验收标准\n\n")
		b.WriteString(ac + "\n\n")
	}
	if b.Len() == 0 {
		return "请完成当前工作项要求并输出清晰的改动说明。"
	}
	return strings.TrimSpace(b.String())
}

func (s *Service) isLocalDispatchTarget(targetDeviceID string) bool {
	target := strings.TrimSpace(targetDeviceID)
	if target == "" {
		return true
	}
	localID, _ := s.DeviceIdentity()
	return target == localID || target == "local-agent" || strings.HasPrefix(target, "local-agent:")
}

type localDispatchRequest struct {
	RequestID        string `json:"requestId"`
	Tool             string `json:"tool"`
	ExecutorTool     string `json:"executorTool"`
	DeviceID         string `json:"deviceId"`
	RepositoryID     string `json:"repositoryId"`
	BoundWorkspaceID string `json:"boundWorkspaceId"`
	BaseBranch       string `json:"baseBranch"`
	HeadCommitSHA    string `json:"headCommitSha"`
	Note             string `json:"note"`
	NextRound        bool   `json:"nextRound"`
}

func (s *Service) startLocalDispatchedLoop(ctx context.Context, topicID string, in localDispatchRequest, wi domain.WorkItem, appliedRules []domain.CollabRuleRef) (CollabLoopState, error) {
	if s.Loops == nil {
		return CollabLoopState{}, fmt.Errorf("本地执行循环未初始化")
	}
	tool := normalizeDispatchTool(firstNonEmptyStr(in.ExecutorTool, in.Tool, wi.Policy.ExecutorTool))
	basePrompt := buildWorkItemLoopPrompt(wi)
	goalPrompt := basePrompt
	if note := strings.TrimSpace(in.Note); note != "" {
		goalPrompt = basePrompt + "\n\n## 本轮补充要求\n\n" + note
	}
	round := wi.ActiveRound
	if round <= 0 {
		round = 1
	}
	req := loopRequest{
		RequestID:          strings.TrimSpace(in.RequestID),
		Tool:               tool,
		GoalPrompt:         goalPrompt,
		BasePromptMarkdown: basePrompt,
		TopicTitle:         strings.TrimSpace(wi.Title),
		ProjectID:          strings.TrimSpace(wi.ProjectID),
		RepositoryID:       firstNonEmptyStr(in.RepositoryID, wi.RepositoryID),
		BaseBranch:         firstNonEmptyStr(in.BaseBranch, wi.BaseBranch),
		HeadCommitSHA:      firstNonEmptyStr(in.HeadCommitSHA, wi.HeadCommitSHA),
		WorktreeID:         firstNonEmptyStr(in.BoundWorkspaceID, wi.BoundWorkspaceID),
		Round:              round,
		RuleRefs:           appliedRules,
	}
	resolved, err := s.resolveLoop(ctx, topicID, req)
	if err != nil {
		return CollabLoopState{}, err
	}
	return s.Loops.StartLoop(resolved)
}

// POST /api/v1/work-items/:id/dispatch
// Forwards dispatch to the Webuddy server and, when targeting this machine,
// immediately resolves the local repo/worktree and launches the local CLI loop.
func (s *Service) handleWorkItemDispatchProxy(c *gin.Context) {
	rawBody, err := io.ReadAll(io.LimitReader(c.Request.Body, 256<<10))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"ok": false, "error": "读取派发请求失败"})
		return
	}
	var payload map[string]any
	if len(bytes.TrimSpace(rawBody)) > 0 {
		_ = json.Unmarshal(rawBody, &payload)
	}
	if payload == nil {
		payload = map[string]any{}
	}
	var in localDispatchRequest
	if len(bytes.TrimSpace(rawBody)) > 0 {
		_ = json.Unmarshal(rawBody, &in)
	}
	normTool := normalizeDispatchTool(firstNonEmptyStr(in.ExecutorTool, in.Tool))
	if in.ExecutorTool == "" && in.Tool != "" {
		payload["executorTool"] = normTool
	}
	if in.Tool == "" && in.ExecutorTool != "" {
		payload["tool"] = normTool
	}
	fwdBody, err := json.Marshal(payload)
	if err != nil {
		fwdBody = rawBody
	}

	ctx := c.Request.Context()
	topicID := strings.TrimSpace(c.Param("id"))
	endpoint := fmt.Sprintf("/api/v1/work-items/%s/dispatch", url.PathEscape(topicID))
	respBody, statusCode, respHdr, reqErr := s.companionServerHTTPRequest(ctx, http.MethodPost, endpoint, fwdBody, "application/json")
	if reqErr != nil {
		writeProxyError(c, reqErr)
		return
	}
	ct := "application/json; charset=utf-8"
	if respHdr != nil && respHdr.Get("Content-Type") != "" {
		ct = respHdr.Get("Content-Type")
	}
	if statusCode >= 400 {
		c.Data(statusCode, ct, respBody)
		return
	}

	var srvResp struct {
		OK           bool                   `json:"ok"`
		WorkItem     domain.WorkItem        `json:"workItem"`
		AppliedRules []domain.CollabRuleRef `json:"appliedRules"`
	}
	_ = json.Unmarshal(respBody, &srvResp)
	if srvResp.WorkItem.ID == "" {
		srvResp.WorkItem.ID = topicID
	}

	if s.isLocalDispatchTarget(in.DeviceID) {
		loopState, loopErr := s.startLocalDispatchedLoop(ctx, topicID, in, srvResp.WorkItem, srvResp.AppliedRules)
		var out map[string]any
		if jErr := json.Unmarshal(respBody, &out); jErr != nil || out == nil {
			out = map[string]any{"ok": true}
		}
		if loopErr != nil {
			log.Printf("work-item %s local dispatch failed: %v", topicID, loopErr)
			out["localStarted"] = false
			out["localError"] = loopErr.Error()
			out["deviceOnline"] = true
			if patched, mErr := json.Marshal(out); mErr == nil {
				c.Data(http.StatusConflict, "application/json; charset=utf-8", patched)
				return
			}
			c.JSON(http.StatusConflict, gin.H{"ok": false, "error": loopErr.Error()})
			return
		}
		out["localStarted"] = true
		out["deviceOnline"] = true
		out["loop"] = loopState
		if patched, mErr := json.Marshal(out); mErr == nil {
			c.Data(statusCode, "application/json; charset=utf-8", patched)
			return
		}
	}

	c.Data(statusCode, ct, respBody)
}
