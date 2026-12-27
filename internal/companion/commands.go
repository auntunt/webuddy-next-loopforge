package companion

import (
	"agentflow/internal/domain"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// DeviceIdentity returns a stable local device ID persisted under HomeDir()/device-id
// along with a human-readable display name.
func (s *Service) DeviceIdentity() (string, string) {
	cfg := s.Config()
	id := strings.TrimSpace(cfg.DeviceID)
	if id == "" {
		idPath := filepath.Join(HomeDir(), "device-id")
		if raw, err := os.ReadFile(idPath); err == nil {
			id = strings.TrimSpace(string(raw))
		}
		if id == "" {
			id = "dev_" + strings.ToLower(rand.Text())[:16]
			_ = os.MkdirAll(HomeDir(), 0o700)
			_ = os.WriteFile(idPath, []byte(id+"\n"), 0o600)
		}
	}
	name := strings.TrimSpace(cfg.DeviceName)
	if name == "" {
		name = strings.TrimSpace(cfg.Runner.Name)
	}
	if name == "" {
		if hn, err := os.Hostname(); err == nil && strings.TrimSpace(hn) != "" {
			name = strings.TrimSpace(hn)
		} else {
			name = id
		}
	}
	return id, name
}

func (s *Service) canContactCollabServer() bool {
	cfg := s.Config()
	if strings.TrimSpace(cfg.ServerURL) == "" {
		return false
	}
	if strings.TrimRight(cfg.ServerURL, "/") == defaultServerURL && !cfg.HasAPIToken() {
		return false
	}
	return true
}

// SendDeviceHeartbeat reports live Companion presence and tool capabilities to
// the lightweight Cloud Hub endpoint (/api/v1/hub/devices/heartbeat).
func (s *Service) SendDeviceHeartbeat(ctx context.Context) error {
	if !s.canContactCollabServer() {
		return nil
	}
	client := s.API()
	if client == nil {
		return nil
	}
	devID, devName := s.DeviceIdentity()
	cfg := s.Config()
	tools := make([]string, 0, len(s.Tools()))
	for _, t := range s.Tools() {
		if t.Available && strings.TrimSpace(t.ID) != "" {
			tools = append(tools, t.ID)
		}
	}
	var ptys []PTYSessionSummary
	if s.PTYs != nil {
		ptys = s.PTYs.List()
	}
	ptyCount := len(ptys)
	wtCount := 0
	if s.Worktrees != nil {
		wtCount = len(s.Worktrees.List(ctx, ptys))
	}
	payload := map[string]any{
		"deviceId":        devID,
		"deviceName":      devName,
		"deviceOs":        runtime.GOOS + "/" + runtime.GOARCH,
		"clientVersion":   nonEmpty(BuildVersion, "dev"),
		"listenAddr":      cfg.ListenAddr,
		"cliTools":        tools,
		"activeWorktrees": wtCount,
		"activeSessions":  ptyCount,
	}
	_, err := client.SendHubDeviceHeartbeat(ctx, payload)
	return err
}

func nonEmpty(v, fallback string) string {
	if strings.TrimSpace(v) != "" {
		return strings.TrimSpace(v)
	}
	return fallback
}

type commandMeta struct {
	ContextVersion      int                    `json:"contextVersion"`
	DecisionRevision    int                    `json:"decisionRevision"`
	HasDecisionRevision bool                   `json:"hasDecisionRevision"`
	Round               int                    `json:"round"`
	RunID               string                 `json:"runId"`
	LinkedIssueID       string                 `json:"linkedIssueId"`
	RepositoryID        string                 `json:"repositoryId"`
	BaseBranch          string                 `json:"baseBranch"`
	HeadCommitSHA       string                 `json:"headCommitSha"`
	BoundWorkspaceID    string                 `json:"boundWorkspaceId"`
	VerifyCmd           string                 `json:"verifyCmd"`
	HasVerifyCmd        bool                   `json:"hasVerifyCmd"`
	ExpectedFiles       []string               `json:"expectedFiles"`
	OnlyExts            []string               `json:"onlyExts"`
	ForbiddenFiles      []string               `json:"forbiddenFiles"`
	ForbiddenExts       []string               `json:"forbiddenExts"`
	HasExpectedFiles    bool                   `json:"hasExpectedFiles"`
	HandoffCancel       bool                   `json:"handoffCancel"`
	MaxAttempts         int                    `json:"maxAttempts"`
	MaxDurationSec      int                    `json:"maxDurationSec"`
	QuestionID              string                 `json:"questionId"`
	ReplyAction             string                 `json:"replyAction"`
	ExpectedWorkspaceDigest string                 `json:"expectedWorkspaceDigest"`
	ExpectedBusinessTreeSHA string                 `json:"expectedBusinessTreeSha"`
	Prompt                  string                 `json:"prompt"`
	RuleRefs            []domain.CollabRuleRef `json:"ruleRefs"`
	RulesMarkdown       string                 `json:"rulesMarkdown"`
	HasRules            bool                   `json:"hasRules"`
	BasePromptMarkdown  string                 `json:"basePromptMarkdown"`
}

// PollCollabCommands flushes pending outbound events and resumes pending local loops.
func (s *Service) PollCollabCommands(ctx context.Context) int {
	if s.pollSem != nil {
		select {
		case s.pollSem <- struct{}{}:
			defer func() { <-s.pollSem }()
		case <-ctx.Done():
			return 0
		}
	}
	if s.Outbox != nil {
		s.Outbox.Flush(ctx)
	}
	if !s.canContactCollabServer() || (s.Updater != nil && s.Updater.IsReady()) {
		return 0
	}
	if s.Loops != nil {
		s.Loops.ResumePending(ctx)
	}
	return 0
}

func (s *Service) applyRemoteCommand(ctx context.Context, cmd domain.CollabCommand) (string, string, string, CollabLoopState) {
	ackStatus := "applied"
	ackReasonCode := ""
	ackReason := ""
	var loopState CollabLoopState
	var applyErr error
	var meta commandMeta
	if strings.TrimSpace(cmd.MetaJSON) != "" {
		_ = json.Unmarshal([]byte(cmd.MetaJSON), &meta)
	}
	switch cmd.Kind {
	case "start":
		resolved, rErr := s.resolveLoop(ctx, cmd.TopicID, loopRequest{
			RequestID:           cmd.RequestID,
			Tool:                cmd.Tool,
			GoalPrompt:          cmd.PayloadMarkdown,
			BasePromptMarkdown:  meta.BasePromptMarkdown,
			RulesMarkdown:       meta.RulesMarkdown,
			HasRules:            meta.HasRules,
			VerifyCmd:           meta.VerifyCmd,
			ExpectedFiles:       meta.ExpectedFiles,
			OnlyExts:            meta.OnlyExts,
			ForbiddenFiles:      meta.ForbiddenFiles,
			ForbiddenExts:       meta.ForbiddenExts,
			HasExpectedFiles:    meta.HasExpectedFiles,
			MaxAttempts:         meta.MaxAttempts,
			MaxDurationSec:      meta.MaxDurationSec,
			CommandID:           cmd.ID,
			Round:               max(cmd.TargetRound, meta.Round),
			ContextVersion:      meta.ContextVersion,
			DecisionRevision:    meta.DecisionRevision,
			HasDecisionRevision: meta.HasDecisionRevision,
			LinkedIssueID:       meta.LinkedIssueID,
			RepositoryID:        meta.RepositoryID,
			BaseBranch:          meta.BaseBranch,
			HeadCommitSHA:       meta.HeadCommitSHA,
			WorktreeID:          meta.BoundWorkspaceID,
			RuleRefs:            meta.RuleRefs,
		})
		if rErr != nil {
			applyErr = rErr
		} else {
			loopState, applyErr = s.Loops.StartLoop(resolved)
		}
	case "continue", "reply":
		loopState, applyErr = s.Loops.ApplyRemoteCommand(ctx, cmd, meta)
	case "cancel":
		if meta.HandoffCancel {
			loopState, applyErr = s.Loops.CancelLoopAndWait(ctx, cmd.TopicID, "任务已转交给其他执行设备，本机已停止", true)
		} else {
			loopState, applyErr = s.Loops.CancelLoop(cmd.TopicID)
		}
	default:
		applyErr = fmt.Errorf("unsupported command kind: %s", cmd.Kind)
	}
	if applyErr != nil {
		if errors.Is(applyErr, errCatalogUnavailable) {
			ackStatus = "deferred"
			ackReasonCode = "repo_catalog_unavailable"
			ackReason = applyErr.Error()
			log.Printf("work-item command %s (%s) deferred until repository catalog recovers: %v", cmd.ID, cmd.Kind, applyErr)
		} else {
			ackStatus = "rejected"
			ackReason = applyErr.Error()
			log.Printf("work-item command %s (%s) rejected: %v", cmd.ID, cmd.Kind, applyErr)
		}
	}
	return ackStatus, ackReasonCode, ackReason, loopState
}

func (s *Service) enqueueCommandAck(ctx context.Context, cmd domain.CollabCommand, deviceID, status, reasonCode, reason string, loopState CollabLoopState) {
	if s.Outbox == nil {
		return
	}
	metaMap := map[string]any{
		"commandId":      cmd.ID,
		"deviceId":       deviceID,
		"status":         status,
		"leaseId":        loopState.LeaseID,
		"runId":          loopState.ID,
		"contextVersion": loopState.ContextVersion,
		"reason":         reason,
	}
	if strings.TrimSpace(reasonCode) != "" {
		metaMap["reasonCode"] = strings.TrimSpace(reasonCode)
	}
	metaBytes, _ := json.Marshal(metaMap)
	bodyText := fmt.Sprintf("本地指令回执 (%s): %s", cmd.Kind, status)
	if strings.TrimSpace(reason) != "" {
		bodyText += " — " + strings.TrimSpace(reason)
	}
	payload, _ := json.Marshal(map[string]any{
		"kind":         domain.WorkItemEntryKindHandoff,
		"bodyMarkdown": bodyText,
		"metaJson":     string(metaBytes),
	})
	eventID := "ack:" + cmd.ID + ":" + status
	if status == "deferred" {
		eventID = "ack:" + cmd.ID + ":deferred:" + rand.Text()[:8]
	}
	_ = s.Outbox.Enqueue(OutboxEvent{
		ID:       eventID,
		TopicID:  cmd.TopicID,
		Endpoint: workItemsAPIPath(cmd.TopicID) + "/entries",
		Payload:  payload,
	})
	s.Outbox.Flush(ctx)
}

var lookupBinary = findBinary

// PreflightLoop checks local workspace, tool binary, and verify command before starting attempt 1.
func PreflightLoop(s CollabLoopState) error {
	if _, err := collabWorkspace(s.WorkspacePath); err != nil {
		return fmt.Errorf("工作区不可用：%w", err)
	}
	tool := strings.TrimSpace(s.Tool)
	if tool == "" {
		tool = "codex"
	}
	if tool == "kimi-code" {
		tool = "kimi"
	}
	if tool != "codex" && tool != "claude" && tool != "kimi" {
		return fmt.Errorf("不支持的执行工具：%s", tool)
	}
	if lookupBinary(tool) == "" {
		return fmt.Errorf("CLI not found on PATH: %s", tool)
	}
	if vc := strings.TrimSpace(s.VerifyCmd); vc != "" {
		fields := strings.Fields(vc)
		for _, tok := range fields {
			if strings.Contains(tok, "=") && !strings.HasPrefix(tok, "-") && !strings.HasPrefix(tok, "./") && !strings.HasPrefix(tok, "/") {
				continue // leading env assignment like FOO=1
			}
			// Skip common POSIX shell builtins/keywords.
			switch tok {
			case "cd", "echo", "printf", "test", "[", "true", "false", "exit", "if", "for", "while", "set", "export", "sh", "bash":
				return nil
			}
			if strings.HasPrefix(tok, "./") || strings.HasPrefix(tok, "/") {
				p := tok
				if !filepath.IsAbs(p) {
					p = filepath.Join(s.WorkspacePath, p)
				}
				if info, err := os.Stat(p); err != nil || info.IsDir() {
					return fmt.Errorf("验证命令不存在：%s", tok)
				}
				return nil
			}
			if lookupBinary(tok) == "" {
				return fmt.Errorf("验证命令未安装（PATH 中未找到）：%s", tok)
			}
			return nil
		}
	}
	return nil
}
