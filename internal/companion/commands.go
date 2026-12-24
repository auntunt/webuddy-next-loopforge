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
	"time"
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

// SendDeviceHeartbeat registers or refreshes this Companion's authenticated device presence.
func (s *Service) SendDeviceHeartbeat(ctx context.Context) error {
	if !s.canContactCollabServer() {
		return nil
	}
	id, name := s.DeviceIdentity()
	tools := []string{}
	for _, t := range s.Tools() {
		if t.Available && (t.Kind == "tui" || t.ID == "codex" || t.ID == "claude") {
			tools = append(tools, t.ID)
		}
	}
	reqCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return s.API().CollabDeviceHeartbeat(reqCtx, map[string]any{
		"deviceId":     id,
		"name":         name,
		"os":           runtime.GOOS,
		"arch":         runtime.GOARCH,
		"tools":        tools,
		"capabilities": []string{"repo_provenance_v1", "workspace_guard_v1"},
	})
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

// PollCollabCommands flushes pending outbound events, claims queued commands for
// this device, applies each exactly once, and enqueues durable acks.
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
	deviceID, _ := s.DeviceIdentity()
	reqCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	cmds, err := s.API().ClaimCollabCommands(reqCtx, deviceID)
	cancel()
	if err != nil {
		var httpErr *HTTPStatusError
		if errors.As(err, &httpErr) && (httpErr.StatusCode == 404 || httpErr.StatusCode == 401) {
			return 0
		}
		return 0
	}
	if s.Loops != nil {
		s.Loops.ResumePending(ctx)
	}
	applied := 0
	for _, cmd := range cmds {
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
			// Never accept an arbitrary remote path; resolve strictly from local repo/worktree config.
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
				log.Printf("collab command %s (%s) deferred until repository catalog recovers: %v", cmd.ID, cmd.Kind, applyErr)
			} else {
				ackStatus = "rejected"
				ackReason = applyErr.Error()
				log.Printf("collab command %s (%s) rejected: %v", cmd.ID, cmd.Kind, applyErr)
			}
		} else {
			applied++
		}
		s.enqueueCommandAck(ctx, cmd, deviceID, ackStatus, ackReasonCode, ackReason, loopState)
	}
	return applied
}

func (s *Service) enqueueCommandAck(ctx context.Context, cmd domain.CollabCommand, deviceID, status, reasonCode, reason string, loopState CollabLoopState) {
	if s.Outbox == nil {
		return
	}
	payloadMap := map[string]any{
		"deviceId":       deviceID,
		"status":         status,
		"leaseId":        loopState.LeaseID,
		"runId":          loopState.ID,
		"contextVersion": loopState.ContextVersion,
		"reason":         reason,
	}
	if strings.TrimSpace(reasonCode) != "" {
		payloadMap["reasonCode"] = strings.TrimSpace(reasonCode)
	}
	payload, _ := json.Marshal(payloadMap)
	eventID := "ack:" + cmd.ID + ":" + status
	if status == "deferred" {
		eventID = "ack:" + cmd.ID + ":deferred:" + rand.Text()[:8]
	}
	_ = s.Outbox.Enqueue(OutboxEvent{
		ID:       eventID,
		TopicID:  cmd.TopicID,
		Endpoint: "/api/collab/commands/" + cmd.ID + "/ack",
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
	if tool != "codex" && tool != "claude" {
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
