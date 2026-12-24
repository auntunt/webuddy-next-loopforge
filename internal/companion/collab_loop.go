package companion

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"agentflow/internal/domain"
)

// Keep the dirty file inventory on disk for crash recovery, out of API responses.
type loopDiskState struct {
	CollabLoopState
	Baseline *RunBaseline `json:"baseline,omitempty"`
}

type CollabLoopState struct {
	baseline *RunBaseline

	ID                     string                 `json:"id"`
	TopicID                string                 `json:"topicId"`
	RequestID              string                 `json:"requestId"`
	LeaseID                string                 `json:"leaseId"`
	DeviceID               string                 `json:"deviceId,omitempty"`
	CommandID              string                 `json:"commandId,omitempty"`
	TopicTitle             string                 `json:"topicTitle,omitempty"`
	ProjectID              string                 `json:"projectId,omitempty"`
	ProjectName            string                 `json:"projectName,omitempty"`
	RepositoryID           string                 `json:"repositoryId,omitempty"`
	ExpectedRepoOrigin     string                 `json:"expectedRepoOrigin,omitempty"`
	ExpectedGitCommonDir   string                 `json:"expectedGitCommonDir,omitempty"`
	ExpectedBranch         string                 `json:"expectedBranch,omitempty"`
	TargetHeadCommitSHA    string                 `json:"targetHeadCommitSha,omitempty"`
	StateVersion           int64                  `json:"stateVersion,omitempty"`
	GuardToken             string                 `json:"guardToken,omitempty"`
	LinkedIssueID          string                 `json:"linkedIssueId,omitempty"`
	Round                  int                    `json:"round,omitempty"`
	ContextVersion         int                    `json:"contextVersion,omitempty"`
	DecisionRevision       int                    `json:"decisionRevision,omitempty"`
	HasDecisionRevision    bool                   `json:"hasDecisionRevision,omitempty"`
	ExpectedFiles          []string               `json:"expectedFiles,omitempty"`
	OnlyExts               []string               `json:"onlyExts,omitempty"`
	ForbiddenFiles         []string               `json:"forbiddenFiles,omitempty"`
	ForbiddenExts          []string               `json:"forbiddenExts,omitempty"`
	HasExpectedFiles       bool                   `json:"hasExpectedFiles,omitempty"`
	DeliveryKind           string                 `json:"deliveryKind,omitempty"`
	MissingFiles           []string               `json:"missingFiles,omitempty"`
	ViolatingFiles         []string               `json:"violatingFiles,omitempty"`
	DeliverableIssues      []string               `json:"deliverableIssues,omitempty"`
	RuleRefs               []domain.CollabRuleRef `json:"ruleRefs,omitempty"`
	RulesMarkdown          string                 `json:"rulesMarkdown,omitempty"`
	HasRules               bool                   `json:"hasRules,omitempty"`
	WorkspacePath          string                 `json:"workspacePath"`
	WorktreeID             string                 `json:"worktreeId"`
	Tool                   string                 `json:"tool"`
	ThreadID               string                 `json:"threadId"`
	GoalPrompt             string                 `json:"goalPrompt"`
	BaseGoalPrompt         string                 `json:"baseGoalPrompt,omitempty"`
	HistoryFeedback        []string               `json:"historyFeedback,omitempty"`
	VerifyCmd              string                 `json:"verifyCmd"`
	RequireHumanAcceptance bool                   `json:"requireHumanAcceptance"`
	Status                 string                 `json:"status"`
	Attempt                int                    `json:"attempt"`
	MaxAttempts            int                    `json:"maxAttempts"`
	MaxDurationSec         int                    `json:"maxDurationSec"`
	ExecutionOutput        string                 `json:"executionOutput,omitempty"`
	LastEvidence           string                 `json:"lastEvidence"`
	LastError              string                 `json:"lastError"`
	WaitReason             string                 `json:"waitReason,omitempty"`
	ExecutionStage         string                 `json:"executionStage,omitempty"`
	FailureKind            string                 `json:"failureKind,omitempty"`
	ErrorClass             string                 `json:"errorClass,omitempty"`
	DiagnosticSnippet      string                 `json:"diagnosticSnippet,omitempty"`
	ModelInvoked           bool                   `json:"modelInvoked,omitempty"`
	QuestionID             string                 `json:"questionId,omitempty"`
	HumanQuestion          string                 `json:"humanQuestion"`
	PausedRound               int                    `json:"pausedRound,omitempty"`
	PausedContextVersion      int                    `json:"pausedContextVersion,omitempty"`
	PausedDecisionRevision    int                    `json:"pausedDecisionRevision,omitempty"`
	PausedHasDecisionRevision bool                   `json:"pausedHasDecisionRevision,omitempty"`
	PausedHeadSHA             string                 `json:"pausedHeadSha,omitempty"`
	PausedBusinessTreeSHA     string                 `json:"pausedBusinessTreeSha,omitempty"`
	PausedWorkspaceDigest     string                 `json:"pausedWorkspaceDigest,omitempty"`
	PausedChangedFiles        []string               `json:"pausedChangedFiles,omitempty"`
	PausedFileHashes          map[string]string      `json:"pausedFileHashes,omitempty"`
	PausedReviewOutput        string                 `json:"pausedReviewOutput,omitempty"`
	ReviewConfirmSource       string                 `json:"reviewConfirmSource,omitempty"`
	Assignee               string                 `json:"assignee,omitempty"`
	AssigneeUserID         int64                  `json:"assigneeUserId,omitempty"`
	ForMe                  *bool                  `json:"forMe,omitempty"`
	PendingFeedback        []string               `json:"pendingFeedback"`
	PendingSyncCount       int                    `json:"pendingSyncCount,omitempty"`
	StartedAt              time.Time              `json:"startedAt"`
	UpdatedAt              time.Time              `json:"updatedAt"`
	Requests               []string               `json:"requests,omitempty"`
}

func (s CollabLoopState) active() bool {
	return s.Status == "queued" || s.Status == "running" || s.Status == "verifying"
}

func (s *CollabLoopState) clearPausedConfirm() {
	s.PausedRound = 0
	s.PausedContextVersion = 0
	s.PausedDecisionRevision = 0
	s.PausedHasDecisionRevision = false
	s.PausedHeadSHA = ""
	s.PausedBusinessTreeSHA = ""
	s.PausedWorkspaceDigest = ""
	s.PausedChangedFiles = nil
	s.PausedFileHashes = nil
	s.PausedReviewOutput = ""
}

func (s CollabLoopState) isServerDispatched() bool {
	return strings.TrimSpace(s.CommandID) != ""
}

type loopAuthority int

const (
	authorityAllow loopAuthority = iota
	authorityRevoked
	authorityRetryLater
)

var errWaitingAuthority = errors.New("waiting for server authority confirmation")

// verifyExecutionAuthority confirms with the platform that a server-dispatched
// loop still belongs to this device, round, and non-terminal state before it
// is resumed or invokes an external CLI executor. Purely local loops bypass it.
func (l *CollabLoops) verifyExecutionAuthority(ctx context.Context, s CollabLoopState) (loopAuthority, string) {
	if !s.isServerDispatched() || l.svc == nil || !l.svc.canContactCollabServer() {
		return authorityAllow, ""
	}
	myDev := strings.TrimSpace(s.DeviceID)
	if myDev == "" {
		myDev, _ = l.svc.DeviceIdentity()
	}
	checkCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	detail, err := l.svc.API().GetCollabTopic(checkCtx, s.TopicID)
	if err != nil {
		var httpErr *HTTPStatusError
		if errors.As(err, &httpErr) && (httpErr.StatusCode == 403 || httpErr.StatusCode == 404) {
			return authorityRevoked, "议题不存在或当前设备已无执行权限，停止本机续跑"
		}
		return authorityRetryLater, err.Error()
	}
	if detail.Topic.Status == "resolved" {
		return authorityRevoked, "议题已完成，停止本机续跑"
	}
	if wantRepo := strings.TrimSpace(detail.Topic.RepositoryID); wantRepo != "" && strings.TrimSpace(s.RepositoryID) != "" && wantRepo != strings.TrimSpace(s.RepositoryID) {
		return authorityRevoked, fmt.Sprintf("议题目标仓库已变更为 %s（当前本机工作区属于 %s），停止在旧仓库续跑", wantRepo, s.RepositoryID)
	}
	if wantBranch := normalizeGitBranchName(detail.Topic.BaseBranch); wantBranch != "" && normalizeGitBranchName(s.ExpectedBranch) != "" && wantBranch != normalizeGitBranchName(s.ExpectedBranch) {
		if !l.isVerifiedTakeoverLoopForBranch(s, wantBranch) {
			return authorityRevoked, fmt.Sprintf("议题目标分支已变更为 %s（当前本机工作区属于 %s），停止在旧分支续跑", wantBranch, s.ExpectedBranch)
		}
	}
	if detail.Topic.ExecutorDeviceID != "" && myDev != "" && detail.Topic.ExecutorDeviceID != myDev {
		return authorityRevoked, "任务已转交给其他执行设备，停止本机续跑"
	}
	if s.Round > 0 && detail.Topic.ActiveRound > s.Round {
		return authorityRevoked, "任务已进入更新轮次，停止本机续跑"
	}
	if detail.LatestRun != nil {
		if detail.LatestRun.TargetDevice != "" && myDev != "" && detail.LatestRun.TargetDevice != myDev {
			return authorityRevoked, "最新执行轮次已分配给其他设备，停止本机续跑"
		}
		if detail.LatestRun.Status == "stopping_old_device" || detail.LatestRun.Status == "stop_unconfirmed" {
			return authorityRetryLater, "服务端正在等待原设备确认停止，暂不启动本机执行"
		}
		if s.Round > 0 && detail.LatestRun.Round == s.Round && (detail.LatestRun.Status == "done" || detail.LatestRun.Status == "cancelled" || detail.LatestRun.Status == "failed") {
			return authorityRevoked, "当前轮次在服务端已结束，停止本机续跑"
		}
	}
	for _, cm := range detail.Commands {
		if cm.ID == s.CommandID && cm.Status == "awaiting_stop" {
			return authorityRetryLater, "对应派发指令正在等待原设备停止确认，暂不启动"
		}
		if cm.ID == s.CommandID && (cm.Status == "superseded" || cm.Status == "cancelled") {
			return authorityRevoked, "对应派发指令已被替代或取消，停止本机续跑"
		}
	}
	return authorityAllow, ""
}

func (l *CollabLoops) retireStaleLoopLocked(s *CollabLoopState, reason string) error {
	s.Status = "cancelled"
	s.WaitReason = "superseded_handoff"
	s.LastError = reason
	s.HumanQuestion = ""
	s.Assignee = ""
	s.AssigneeUserID = 0
	s.ForMe = nil
	s.PendingFeedback = nil
	return l.save(s)
}

// ResumePending re-schedules queued server-dispatched loops that paused while
// waiting for server reachability to confirm execution authority.
func (l *CollabLoops) ResumePending(ctx context.Context) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.ctx.Err() != nil || ctx.Err() != nil {
		return
	}
	for _, s := range l.states {
		if !s.isServerDispatched() || !s.active() || l.find(s.TopicID, "").ID != s.ID || l.workers[s.TopicID] != nil {
			continue
		}
		if s.LeaseID == "" {
			s.LeaseID = rand.Text()
			if err := l.save(&s); err != nil {
				continue
			}
		}
		l.schedule(s)
	}
}

func (s *CollabLoopState) ownsExit(session *PTYSession) bool {
	if s == nil {
		return false
	}
	if s.active() {
		return true
	}
	if session.startedAt.IsZero() || session.startedAt.After(s.UpdatedAt) {
		return false
	}
	return s.Status == "done" || s.Status == "waiting_human" && s.LastError == ""
}

func (s *CollabLoopState) defaults() {
	if s.Tool == "" {
		s.Tool = "codex"
	}
	if s.MaxAttempts <= 0 {
		s.MaxAttempts = 3
	}
	s.MaxAttempts = min(s.MaxAttempts, 10)
	if s.MaxDurationSec <= 0 {
		s.MaxDurationSec = 1800
	}
	if s.StartedAt.IsZero() {
		s.StartedAt = time.Now().UTC()
	}
}

func (s CollabLoopState) deadline() time.Time {
	return s.StartedAt.Add(time.Duration(s.MaxDurationSec) * time.Second)
}

type loopAction func(context.Context, CollabLoopState) (string, error)
type CollabLoops struct {
	mu          sync.Mutex
	feedbackMu  sync.Mutex
	svc         *Service
	path        string
	ctx         context.Context
	states      []CollabLoopState
	workers     map[string]context.CancelFunc
	workerDone  map[string]chan struct{}
	run, verify         loopAction
	checkEnv            func(context.Context, CollabLoopState) *EnvBlockFailure
	skipPreflight       bool
	beforeArtifactRead  func(rel string)
	afterArtifactRead   func(rel string)
	beforeConfirmUpload func()
	beforeConfirmCommit func()
}

// EnvBlockFailure captures a deterministic local environment or CLI initialization
// failure that belongs to the executor/device owner rather than the business initiator.
type EnvBlockFailure struct {
	Reason     string `json:"reason"`
	ErrorClass string `json:"errorClass"`
	Summary    string `json:"summary"`
	Diagnostic string `json:"diagnostic,omitempty"`
}

func (e *EnvBlockFailure) Error() string {
	if e == nil {
		return ""
	}
	if strings.TrimSpace(e.Summary) != "" {
		return e.Summary
	}
	return e.Diagnostic
}

func isEnvBlockedWaitReason(reason string) bool {
	switch strings.ToLower(strings.TrimSpace(reason)) {
	case "env_blocked", "tool_init_failed", "missing_tool", "missing_verify_tool",
		"readonly_filesystem", "state_db_unwritable", "permission_denied", "cli_unconfigured",
		"worktree_branch_mismatch", "worktree_identity_mismatch", "worktree_origin_mismatch",
		"worktree_local_only", "worktree_handoff_mismatch", "worktree_history_changed":
		return true
	}
	return false
}

func clipDiagnosticSnippet(raw string) string {
	clean := strings.TrimSpace(CleanTerminalText([]byte(raw)))
	if clean == "" {
		return ""
	}
	return clipArtifactPreview(clean, 12, 600)
}

func classifyLoopEnvFailure(err error, output, tool string) *EnvBlockFailure {
	if err == nil {
		return nil
	}
	if errors.Is(err, errLoopDecision) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return nil
	}
	toolName := strings.TrimSpace(tool)
	if toolName == "" {
		toolName = "codex"
	}
	combined := strings.TrimSpace(err.Error())
	if out := strings.TrimSpace(output); out != "" {
		if combined == "" {
			combined = out
		} else {
			combined = combined + "\n" + out
		}
	}
	lower := strings.ToLower(combined)
	diag := clipDiagnosticSnippet(combined)

	// 1. Missing CLI binary on PATH.
	if errors.Is(err, exec.ErrNotFound) ||
		strings.Contains(lower, "cli not found on path") ||
		strings.Contains(lower, "executable file not found") ||
		(strings.Contains(lower, "command not found") && (strings.Contains(lower, toolName) || strings.Contains(lower, "codex") || strings.Contains(lower, "claude"))) {
		return &EnvBlockFailure{
			Reason:     "missing_tool",
			ErrorClass: "cli_missing",
			Summary:    fmt.Sprintf("本机未检测到执行工具 %s（PATH 中不存在），请安装并确认可执行路径后重检", toolName),
			Diagnostic: diag,
		}
	}

	// 2. Read-only filesystem or unwritable CLI state DB (e.g. codex app-server / state_5.sqlite os error 30).
	hasSQLite := strings.Contains(lower, "sqlite") || strings.Contains(lower, "state_5.sqlite")
	hasROFS := strings.Contains(lower, "read-only file system") ||
		strings.Contains(lower, "os error 30") ||
		strings.Contains(lower, "erofs") ||
		strings.Contains(lower, "readonly database") ||
		strings.Contains(lower, "failed to initialize in-process app-server client")
	if hasROFS || (hasSQLite && (strings.Contains(lower, "unable to open") || strings.Contains(lower, "cannot open") || strings.Contains(lower, "readonly") || strings.Contains(lower, "read-only") || strings.Contains(lower, "permission denied") || strings.Contains(lower, "os error 13"))) {
		errClass := "readonly_filesystem"
		summary := fmt.Sprintf("执行工具 %s 初始化失败：本机文件系统只读，无法写入状态目录", toolName)
		if hasSQLite {
			errClass = "state_db_unwritable"
			summary = fmt.Sprintf("执行工具 %s 初始化失败：本机状态库不可写（只读文件系统或权限受限）", toolName)
		}
		return &EnvBlockFailure{
			Reason:     "tool_init_failed",
			ErrorClass: errClass,
			Summary:    summary,
			Diagnostic: diag,
		}
	}

	// 3. Unconfigured / unauthenticated CLI during initialization.
	if strings.Contains(lower, "not logged in") ||
		strings.Contains(lower, "please run `codex login`") ||
		strings.Contains(lower, "please run codex login") ||
		strings.Contains(lower, "please log in") ||
		strings.Contains(lower, "authentication required") ||
		strings.Contains(lower, "missing api key") ||
		strings.Contains(lower, "invalid_api_key") ||
		((strings.Contains(lower, "openai_api_key") || strings.Contains(lower, "anthropic_api_key")) &&
			(strings.Contains(lower, "not set") || strings.Contains(lower, "missing") || strings.Contains(lower, "required"))) {
		return &EnvBlockFailure{
			Reason:     "tool_init_failed",
			ErrorClass: "cli_unconfigured",
			Summary:    fmt.Sprintf("执行工具 %s 未完成认证或配置，请在本机完成登录/配置后重检", toolName),
			Diagnostic: diag,
		}
	}

	// 4. Deterministic permission denied accessing CLI config/state/workspace.
	if strings.Contains(lower, "permission denied") ||
		strings.Contains(lower, "os error 13") ||
		strings.Contains(lower, "eacces") ||
		strings.Contains(lower, "operation not permitted") {
		return &EnvBlockFailure{
			Reason:     "env_blocked",
			ErrorClass: "permission_denied",
			Summary:    fmt.Sprintf("执行工具 %s 访问本机目录或状态文件权限受阻，请检查权限后重检", toolName),
			Diagnostic: diag,
		}
	}

	return nil
}

func probeDirWritable(dir string) error {
	f, err := os.CreateTemp(dir, ".webuddy-write-probe-*")
	if err != nil {
		return err
	}
	name := f.Name()
	closeErr := f.Close()
	rmErr := os.Remove(name)
	return errors.Join(closeErr, rmErr)
}

func defaultCheckLoopEnv(ctx context.Context, svc *Service, s CollabLoopState) *EnvBlockFailure {
	tool := strings.TrimSpace(s.Tool)
	if tool == "" {
		tool = "codex"
	}
	if _, err := collabWorkspace(s.WorkspacePath); err != nil {
		return &EnvBlockFailure{
			Reason:     "env_blocked",
			ErrorClass: "workspace_unwritable",
			Summary:    fmt.Sprintf("工作区目录不可用：%v", err),
			Diagnostic: clipDiagnosticSnippet(err.Error()),
		}
	}
	if err := probeDirWritable(s.WorkspacePath); err != nil {
		if cls := classifyLoopEnvFailure(err, s.WorkspacePath, tool); cls != nil {
			return cls
		}
		return &EnvBlockFailure{
			Reason:     "env_blocked",
			ErrorClass: "workspace_unwritable",
			Summary:    fmt.Sprintf("工作区目录不可写（%s），请检查磁盘与权限后重检", s.WorkspacePath),
			Diagnostic: clipDiagnosticSnippet(err.Error()),
		}
	}
	if idErr := verifyLoopWorkspaceIdentity(ctx, svc, s); idErr != nil {
		return &EnvBlockFailure{
			Reason:     idErr.Code,
			ErrorClass: "worktree_mismatch",
			Summary:    idErr.Error(),
			Diagnostic: clipDiagnosticSnippet(idErr.Error()),
		}
	}
	if pfErr := PreflightLoop(s); pfErr != nil {
		if strings.Contains(pfErr.Error(), "验证命令") {
			return &EnvBlockFailure{
				Reason:     "missing_verify_tool",
				ErrorClass: "verify_tool_missing",
				Summary:    pfErr.Error(),
				Diagnostic: clipDiagnosticSnippet(pfErr.Error()),
			}
		}
		if cls := classifyLoopEnvFailure(pfErr, "", tool); cls != nil {
			return cls
		}
		return &EnvBlockFailure{
			Reason:     "missing_tool",
			ErrorClass: "cli_missing",
			Summary:    pfErr.Error(),
			Diagnostic: clipDiagnosticSnippet(pfErr.Error()),
		}
	}

	// Probe CLI state directory & SQLite state files (e.g. ~/.codex/state_5.sqlite) before running CLI.
	var stateDir string
	if tool == "codex" {
		stateDir = strings.TrimSpace(os.Getenv("CODEX_HOME"))
		if stateDir == "" {
			if home, err := os.UserHomeDir(); err == nil && strings.TrimSpace(home) != "" {
				stateDir = filepath.Join(home, ".codex")
			}
		}
	} else if tool == "claude" {
		stateDir = strings.TrimSpace(os.Getenv("CLAUDE_CONFIG_DIR"))
		if stateDir == "" {
			if home, err := os.UserHomeDir(); err == nil && strings.TrimSpace(home) != "" {
				stateDir = filepath.Join(home, ".claude")
			}
		}
	}
	if stateDir != "" {
		if info, err := os.Stat(stateDir); err == nil && info.IsDir() {
			if wErr := probeDirWritable(stateDir); wErr != nil {
				if cls := classifyLoopEnvFailure(wErr, stateDir, tool); cls != nil {
					return cls
				}
				return &EnvBlockFailure{
					Reason:     "tool_init_failed",
					ErrorClass: "readonly_filesystem",
					Summary:    fmt.Sprintf("执行工具 %s 状态目录不可写（%s）", tool, stateDir),
					Diagnostic: clipDiagnosticSnippet(wErr.Error() + " (" + stateDir + ")"),
				}
			}
			if tool == "codex" {
				if entries, rErr := os.ReadDir(stateDir); rErr == nil {
					for _, ent := range entries {
						name := ent.Name()
						if ent.IsDir() || !strings.HasSuffix(strings.ToLower(name), ".sqlite") {
							continue
						}
						dbPath := filepath.Join(stateDir, name)
						f, oErr := os.OpenFile(dbPath, os.O_RDWR, 0)
						if oErr != nil {
							return &EnvBlockFailure{
								Reason:     "tool_init_failed",
								ErrorClass: "state_db_unwritable",
								Summary:    fmt.Sprintf("执行工具 %s 状态库不可写：%s", tool, dbPath),
								Diagnostic: clipDiagnosticSnippet(fmt.Sprintf("cannot open %s for read-write: %v", dbPath, oErr)),
							}
						}
						_ = f.Close()
					}
				}
			}
		}
	}
	return nil
}

func (l *CollabLoops) runEnvCheck(ctx context.Context, s CollabLoopState) *EnvBlockFailure {
	if l.checkEnv != nil {
		return l.checkEnv(ctx, s)
	}
	return defaultCheckLoopEnv(ctx, l.svc, s)
}

func newCollabLoops(s *Service) *CollabLoops {
	return &CollabLoops{svc: s, path: filepath.Join(HomeDir(), "collab-loops.json"), ctx: context.Background(), workers: make(map[string]context.CancelFunc), workerDone: make(map[string]chan struct{}), run: runLoop, verify: verifyLoop}
}

// Published states are immutable. Only the scheduler may claim a lease.
func (l *CollabLoops) find(topic, request string) CollabLoopState {
	for i := len(l.states) - 1; i >= 0; i-- {
		s := l.states[i]
		if s.TopicID == topic && (request == "" || s.RequestID == request || slices.Contains(s.Requests, request)) {
			s.PendingFeedback = slices.Clone(s.PendingFeedback)
			s.HistoryFeedback = slices.Clone(s.HistoryFeedback)
			s.RuleRefs = slices.Clone(s.RuleRefs)
			s.ExpectedFiles = slices.Clone(s.ExpectedFiles)
			s.OnlyExts = slices.Clone(s.OnlyExts)
			s.ForbiddenFiles = slices.Clone(s.ForbiddenFiles)
			s.ForbiddenExts = slices.Clone(s.ForbiddenExts)
			s.MissingFiles = slices.Clone(s.MissingFiles)
			s.ViolatingFiles = slices.Clone(s.ViolatingFiles)
			s.DeliverableIssues = slices.Clone(s.DeliverableIssues)
			s.Requests = slices.Clone(s.Requests)
			return s
		}
	}
	return CollabLoopState{}
}

func (l *CollabLoops) Get(topic string) *CollabLoopState {
	l.mu.Lock()
	s := l.find(topic, "")
	l.mu.Unlock()
	if s.ID == "" {
		return nil
	}
	if l.svc != nil && l.svc.Outbox != nil {
		s.PendingSyncCount = l.svc.Outbox.PendingCount(topic)
	}
	return &s
}

func (l *CollabLoops) ActiveCount() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := 0
	for _, s := range l.states {
		if s.active() && l.find(s.TopicID, "").ID == s.ID {
			n++
		}
	}
	return n
}

// WaitingHumanCount returns the number of latest-per-topic loops currently waiting on a human reply.
func (l *CollabLoops) WaitingHumanCount() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := 0
	for _, s := range l.states {
		if s.Status == "waiting_human" && l.find(s.TopicID, "").ID == s.ID {
			n++
		}
	}
	return n
}

func (l *CollabLoops) NeedsSyncPoll() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, s := range l.states {
		if l.find(s.TopicID, "").ID == s.ID && (s.active() || s.Status == "waiting_human" || s.Status == "env_blocked") {
			return true
		}
	}
	return false
}

// ListPending returns copies of the latest-per-topic loops currently active or waiting on human input.
func (l *CollabLoops) ListPending() []CollabLoopState {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []CollabLoopState
	for _, s := range l.states {
		if l.find(s.TopicID, "").ID == s.ID && (s.active() || s.Status == "waiting_human") {
			cp := s
			cp.Requests = nil
			cp.PendingFeedback = nil
			cp.HistoryFeedback = nil
			cp.RuleRefs = nil
			out = append(out, cp)
		}
	}
	slices.SortFunc(out, func(a, b CollabLoopState) int {
		return b.UpdatedAt.Compare(a.UpdatedAt)
	})
	return out
}

// RecentFinishedLoop is a lightweight watermark exposed by /api/health so desktop
// clients never miss a fast task that started and finished between 600ms UI polls.
type RecentFinishedLoop struct {
	TopicID    string `json:"topicId"`
	LoopID     string `json:"loopId"`
	Round      int    `json:"round"`
	Status     string `json:"status"`
	FinishedAt string `json:"finishedAt"`
}

// RecentFinished returns latest-per-topic loops that completed (review/done) within window.
func (l *CollabLoops) RecentFinished(window time.Duration) []RecentFinishedLoop {
	l.mu.Lock()
	defer l.mu.Unlock()
	if window <= 0 {
		window = 2 * time.Minute
	}
	cutoff := time.Now().UTC().Add(-window)
	var out []RecentFinishedLoop
	for _, s := range l.states {
		if l.find(s.TopicID, "").ID != s.ID {
			continue
		}
		if s.Status != "review" && s.Status != "done" {
			continue
		}
		if !s.UpdatedAt.IsZero() && s.UpdatedAt.After(cutoff) {
			out = append(out, RecentFinishedLoop{
				TopicID:    s.TopicID,
				LoopID:     s.ID,
				Round:      s.Round,
				Status:     s.Status,
				FinishedAt: s.UpdatedAt.UTC().Format(time.RFC3339Nano),
			})
		}
	}
	slices.SortFunc(out, func(a, b RecentFinishedLoop) int {
		return strings.Compare(b.FinishedAt, a.FinishedAt)
	})
	return out
}

func (l *CollabLoops) save(s *CollabLoopState) error {
	s.StateVersion++
	s.UpdatedAt = time.Now().UTC()
	if !s.active() {
		s.LeaseID = ""
		// Preserve round baseline across waiting_human/env_blocked (and restarts) so same-round
		// replies retain files already modified before the pause. Clear baseline on terminal states.
		if s.Status != "waiting_human" && s.Status != "env_blocked" {
			s.baseline = nil
		}
		if s.Status != "waiting_human" || s.WaitReason != "auto_review_ambiguous" {
			s.clearPausedConfirm()
		}
	}
	s.GuardToken = s.computeGuardToken()
	// Do not share writable slices with API callers or injected executors.
	stored := *s
	stored.Requests = slices.Clone(s.Requests)
	stored.PendingFeedback = slices.Clone(s.PendingFeedback)
	stored.HistoryFeedback = slices.Clone(s.HistoryFeedback)
	stored.RuleRefs = slices.Clone(s.RuleRefs)
	stored.ExpectedFiles = slices.Clone(s.ExpectedFiles)
	stored.OnlyExts = slices.Clone(s.OnlyExts)
	stored.ForbiddenFiles = slices.Clone(s.ForbiddenFiles)
	stored.ForbiddenExts = slices.Clone(s.ForbiddenExts)
	stored.MissingFiles = slices.Clone(s.MissingFiles)
	stored.ViolatingFiles = slices.Clone(s.ViolatingFiles)
	stored.DeliverableIssues = slices.Clone(s.DeliverableIssues)
	stored.PausedChangedFiles = slices.Clone(s.PausedChangedFiles)
	stored.PausedFileHashes = maps.Clone(s.PausedFileHashes)
	next := slices.Clone(l.states)
	i := slices.IndexFunc(next, func(old CollabLoopState) bool { return old.ID == s.ID })
	if i < 0 {
		next = append(next, stored)
	} else {
		next[i] = stored
	}
	dir := filepath.Dir(l.path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".collab-loops-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	records := make([]loopDiskState, len(next))
	for i, state := range next {
		records[i] = loopDiskState{state, state.baseline}
	}
	err = json.NewEncoder(f).Encode(records)
	if err == nil {
		err = f.Sync()
	}
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	if err = os.Rename(f.Name(), l.path); err != nil {
		return err
	}
	l.states = next
	return nil
}

func (l *CollabLoops) RecoverLoops(ctx context.Context) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.workers) > 0 {
		return nil
	}
	l.ctx = ctx
	raw, err := os.ReadFile(l.path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var records []loopDiskState
	if err = json.Unmarshal(raw, &records); err != nil {
		return err
	}
	states := make([]CollabLoopState, len(records))
	for i, rec := range records {
		states[i] = rec.CollabLoopState
		states[i].baseline = rec.Baseline
		if states[i].StateVersion <= 0 {
			states[i].StateVersion = 1
		}
		states[i].GuardToken = states[i].computeGuardToken()
	}
	l.states = states
	var candidates []CollabLoopState
	var waitingCandidates []CollabLoopState
	for _, s := range states {
		if l.find(s.TopicID, "").ID != s.ID {
			continue
		}
		if s.active() {
			candidates = append(candidates, s)
		} else if (s.Status == "waiting_human" || s.Status == "env_blocked") && s.isServerDispatched() {
			waitingCandidates = append(waitingCandidates, s)
		}
	}
	type pendingReport struct {
		state CollabLoopState
		lease string
	}
	var toReport []pendingReport
	for _, cand := range candidates {
		auth := authorityAllow
		reason := ""
		if cand.isServerDispatched() {
			l.mu.Unlock()
			auth, reason = l.verifyExecutionAuthority(ctx, cand)
			l.mu.Lock()
		}
		s := l.find(cand.TopicID, "")
		if s.ID != cand.ID || !s.active() {
			continue
		}
		if auth == authorityRevoked {
			log.Printf("collab loop %s retired on recovery: %s", s.ID, reason)
			if err = l.retireStaleLoopLocked(&s, reason); err != nil {
				return err
			}
			continue
		}
		s.defaults()
		lease := rand.Text()
		s.LeaseID = lease
		if auth == authorityRetryLater {
			if s.Status == "running" {
				s.Status = "queued"
			}
			log.Printf("collab loop %s waiting for server reconnect to confirm authority: %s", s.ID, reason)
			if err = l.save(&s); err != nil {
				return err
			}
			continue
		}
		if s.Attempt >= s.MaxAttempts || !time.Now().Before(s.deadline()) {
			s.LastError = "重启时已达到执行轮次或时间上限"
			s.wait(s.LastError)
		} else if s.Status == "running" {
			s.Status = "queued"
		}
		if err = l.save(&s); err != nil {
			return err
		}
		if s.active() {
			l.schedule(s)
		} else {
			toReport = append(toReport, pendingReport{state: s, lease: lease})
		}
	}
	for _, cand := range waitingCandidates {
		l.mu.Unlock()
		auth, reason := l.verifyExecutionAuthority(ctx, cand)
		l.mu.Lock()
		s := l.find(cand.TopicID, "")
		if s.ID != cand.ID || (s.Status != "waiting_human" && s.Status != "env_blocked") {
			continue
		}
		if auth == authorityRevoked {
			log.Printf("collab loop %s retired waiting_human on recovery: %s", s.ID, reason)
			if err = l.retireStaleLoopLocked(&s, reason); err != nil {
				return err
			}
		}
	}
	l.mu.Unlock()
	for _, item := range toReport {
		l.report(ctx, item.state, item.lease)
	}
	if l.svc != nil && l.svc.Outbox != nil && l.svc.Outbox.PendingCount("") > 0 {
		flushCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		l.svc.Outbox.Flush(flushCtx)
		cancel()
	}
	l.mu.Lock()
	return nil
}

func (l *CollabLoops) StartLoop(s CollabLoopState) (CollabLoopState, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if s.RequestID != "" {
		if old := l.find(s.TopicID, s.RequestID); old.ID != "" {
			return old, nil
		}
	}
	resumedEnvBlock := false
	if old := l.find(s.TopicID, ""); old.active() {
		if s.RequestID != "" {
			old.Requests = append(old.Requests, s.RequestID)
			err := l.save(&old)
			return old, err
		}
		return old, nil
	} else if old.ID != "" && (old.Status == "env_blocked" || isEnvBlockedWaitReason(old.WaitReason)) {
		resumedEnvBlock = true
		if strings.TrimSpace(s.BaseGoalPrompt) == "" {
			s.BaseGoalPrompt = old.BaseGoalPrompt
		}
		for _, fb := range old.HistoryFeedback {
			if !slices.Contains(s.HistoryFeedback, fb) {
				s.HistoryFeedback = append(s.HistoryFeedback, fb)
			}
		}
		for _, fb := range old.PendingFeedback {
			if !slices.Contains(s.PendingFeedback, fb) {
				s.PendingFeedback = append(s.PendingFeedback, fb)
			}
		}
		if old.Round > 0 && s.Round <= old.Round {
			s.Round = old.Round
		}
	}
	s.defaults()
	if s.Tool != "codex" && s.Tool != "claude" {
		return s, errors.New("tool 必须为 codex 或 claude")
	}
	if strings.TrimSpace(s.GoalPrompt) == "" && strings.TrimSpace(s.BaseGoalPrompt) == "" {
		return s, errors.New("缺少任务目标 goalPrompt")
	}
	if strings.TrimSpace(s.BaseGoalPrompt) == "" {
		if s.HasRules {
			s.BaseGoalPrompt = stripBakedRulesSection(s.GoalPrompt)
		} else {
			s.BaseGoalPrompt = s.GoalPrompt
		}
	}
	if strings.TrimSpace(s.GoalPrompt) == "" || s.HasRules || (resumedEnvBlock && (len(s.HistoryFeedback) > 0 || len(s.PendingFeedback) > 0)) {
		s.GoalPrompt = s.effectivePrompt()
	}
	dir, err := collabWorkspace(s.WorkspacePath)
	if err != nil {
		return s, err
	}
	s.WorkspacePath = dir
	if s.WorktreeID == "" && l.svc != nil && l.svc.Worktrees != nil {
		if wt, ok := l.svc.Worktrees.Get(dir); ok && canonicalPath(wt.Path) == canonicalPath(dir) {
			s.WorktreeID = wt.ID
		}
	}
	if s.WorktreeID != "" && l.svc != nil && l.svc.Worktrees != nil {
		if wt, ok := l.svc.Worktrees.Get(s.WorktreeID); ok {
			s.ExpectedBranch = firstNonEmptyStr(s.ExpectedBranch, wt.Branch)
			s.ExpectedGitCommonDir = firstNonEmptyStr(s.ExpectedGitCommonDir, wt.GitCommonDir)
			if s.ExpectedGitCommonDir == "" && strings.TrimSpace(wt.RepoPath) != "" {
				if c, cErr := canonicalGitCommonDir(context.Background(), wt.RepoPath); cErr == nil {
					s.ExpectedGitCommonDir = c
				}
			}
			s.ExpectedRepoOrigin = firstNonEmptyStr(s.ExpectedRepoOrigin, wt.CloneURL)
			s.RepositoryID = firstNonEmptyStr(s.RepositoryID, wt.RepoID)
		}
	} else {
		if s.ExpectedGitCommonDir == "" {
			if c, cErr := canonicalGitCommonDir(context.Background(), dir); cErr == nil {
				s.ExpectedGitCommonDir = c
			}
		}
		if s.ExpectedBranch == "" {
			if br, brErr := gitOutput(context.Background(), dir, "rev-parse", "--abbrev-ref", "HEAD"); brErr == nil {
				if trimmed := strings.TrimSpace(br); trimmed != "" && trimmed != "HEAD" {
					s.ExpectedBranch = trimmed
				}
			}
		}
		if s.ExpectedRepoOrigin == "" {
			s.ExpectedRepoOrigin = redactCloneURL(actualRepoOrigin(context.Background(), dir))
		}
	}
	s.ID = "loop_" + rand.Text()
	return l.enqueue(s)
}

func (l *CollabLoops) enqueue(s CollabLoopState) (CollabLoopState, error) {
	return l.enqueueWithOptions(s, false)
}

func (l *CollabLoops) enqueueWithOptions(s CollabLoopState, preserveBaseline bool) (CollabLoopState, error) {
	if s.DeviceID == "" && l.svc != nil {
		s.DeviceID, _ = l.svc.DeviceIdentity()
	}
	if s.Round <= 0 {
		s.Round = 1
	}
	s.Status, s.LeaseID, s.StartedAt = "queued", rand.Text(), time.Now().UTC()
	s.ExecutionStage = "queued"
	s.Attempt, s.LastError, s.HumanQuestion, s.WaitReason, s.QuestionID = 0, "", "", "", ""
	s.clearPausedConfirm()
	s.ReviewConfirmSource = ""
	s.FailureKind, s.ErrorClass, s.DiagnosticSnippet, s.ModelInvoked = "", "", "", false
	s.Assignee, s.AssigneeUserID, s.ForMe = "", 0, nil
	if !preserveBaseline {
		s.baseline = nil
	}
	s.ExecutionOutput, s.LastEvidence = "", ""
	s.DeliveryKind, s.MissingFiles, s.ViolatingFiles, s.DeliverableIssues = "", nil, nil, nil
	if err := l.save(&s); err != nil {
		return s, err
	}
	l.schedule(s)
	return s, nil
}

// RecheckAndResume re-checks the local execution environment for an env_blocked loop.
// If the environment is still unhealthy, it updates diagnostics without consuming an
// attempt, bumping the round, or invoking the model. Only when healthy does it resume
// the original task ONCE, preserving the original prompt and all collected answers.
func (l *CollabLoops) RecheckAndResume(ctx context.Context, topicID, requestID string) (CollabLoopState, error) {
	l.mu.Lock()
	if requestID != "" {
		if old := l.find(topicID, requestID); old.ID != "" {
			l.mu.Unlock()
			return old, nil
		}
	}
	cur := l.find(topicID, "")
	if cur.ID == "" {
		l.mu.Unlock()
		return cur, errors.New("未找到对应的本机任务")
	}
	if cur.active() {
		l.mu.Unlock()
		return cur, nil
	}
	if cur.Status != "env_blocked" && !isEnvBlockedWaitReason(cur.WaitReason) {
		l.mu.Unlock()
		return cur, errors.New("当前任务未处于环境受阻状态")
	}
	l.mu.Unlock()

	if envFail := l.runEnvCheck(ctx, cur); envFail != nil {
		l.mu.Lock()
		latest := l.find(topicID, "")
		if latest.ID != cur.ID || latest.active() {
			l.mu.Unlock()
			return latest, envFail
		}
		latest.Status = "env_blocked"
		latest.ExecutionStage = "env_blocked"
		latest.FailureKind = envFail.Reason
		latest.WaitReason = envFail.Reason
		latest.ErrorClass = envFail.ErrorClass
		latest.LastError = envFail.Summary
		latest.DiagnosticSnippet = envFail.Diagnostic
		latest.HumanQuestion = ""
		latest.QuestionID = ""
		latest.ModelInvoked = false
		_ = l.save(&latest)
		l.mu.Unlock()
		l.report(ctx, latest, "")
		return latest, envFail
	}

	l.mu.Lock()
	defer l.mu.Unlock()
	if requestID != "" {
		if old := l.find(topicID, requestID); old.ID != "" {
			return old, nil
		}
	}
	s := l.find(topicID, "")
	if s.ID == "" || s.active() {
		return s, nil
	}
	if s.Status != "env_blocked" && !isEnvBlockedWaitReason(s.WaitReason) {
		return s, nil
	}
	if requestID != "" {
		s.Requests = append(s.Requests, requestID)
	}
	return l.enqueue(s)
}

func waitWorkerDone(ctx context.Context, done <-chan struct{}, limit time.Duration) {
	if done == nil {
		return
	}
	timer := time.NewTimer(limit)
	defer timer.Stop()
	select {
	case <-done:
	case <-timer.C:
	case <-ctx.Done():
	}
}

// computeGuardToken builds a deterministic token bound to the exact state
// version, loop ID, round, status, question ID, and question text so callers
// cannot cancel across same-round question changes or round advances.
func (s CollabLoopState) computeGuardToken() string {
	v := s.StateVersion
	if v <= 0 {
		v = 1
	}
	return fmt.Sprintf("v%d:%s:r%d:%s:%s:%s", v, s.ID, s.Round, s.Status, s.QuestionID, shortContextSHA256(s.HumanQuestion))
}

type CancelLoopGuard struct {
	ExpectedGuard        string  `json:"expectedGuard,omitempty"`
	ExpectedStateVersion int64   `json:"expectedStateVersion,omitempty"`
	ExpectedLoopID       string  `json:"expectedLoopId,omitempty"`
	ExpectedRound        int     `json:"expectedRound,omitempty"`
	ExpectedStatus       string  `json:"expectedStatus,omitempty"`
	ExpectedQuestionID   *string `json:"expectedQuestionId,omitempty"`
}

func (g CancelLoopGuard) hasStrongGuard() bool {
	if strings.TrimSpace(g.ExpectedGuard) != "" {
		return true
	}
	return g.ExpectedStateVersion > 0 && strings.TrimSpace(g.ExpectedLoopID) != ""
}

type CancelLoopOutcome string

const (
	CancelOutcomeCancelled        CancelLoopOutcome = "cancelled"
	CancelOutcomeGuardRequired    CancelLoopOutcome = "guard_required"
	CancelOutcomeNotFound         CancelLoopOutcome = "not_found"
	CancelOutcomeAlreadyDone      CancelLoopOutcome = "already_done"
	CancelOutcomeAlreadyCancelled CancelLoopOutcome = "already_cancelled"
	CancelOutcomeAlreadyTerminal  CancelLoopOutcome = "already_terminal"
	CancelOutcomeStaleState       CancelLoopOutcome = "stale_state"
)

func (l *CollabLoops) CancelLoop(topic string) (CollabLoopState, error) {
	return l.cancelLoop(context.Background(), topic, "", false, false)
}

// CancelLoopGuarded verifies the caller's expected execution state version and
// question identity atomically inside l.mu before cancelling the local loop.
func (l *CollabLoops) CancelLoopGuarded(ctx context.Context, topic string, guard CancelLoopGuard) (CollabLoopState, CancelLoopOutcome, error) {
	l.mu.Lock()
	s := l.find(topic, "")
	if !guard.hasStrongGuard() {
		l.mu.Unlock()
		return s, CancelOutcomeGuardRequired, nil
	}
	if s.ID == "" {
		l.mu.Unlock()
		return s, CancelOutcomeNotFound, nil
	}
	if s.Status == "done" {
		l.mu.Unlock()
		return s, CancelOutcomeAlreadyDone, nil
	}
	if s.Status == "cancelled" {
		l.mu.Unlock()
		return s, CancelOutcomeAlreadyCancelled, nil
	}
	if !s.active() && s.Status != "waiting_human" && s.Status != "env_blocked" {
		l.mu.Unlock()
		return s, CancelOutcomeAlreadyTerminal, nil
	}
	curGuard := s.GuardToken
	if curGuard == "" {
		curGuard = s.computeGuardToken()
	}
	if (strings.TrimSpace(guard.ExpectedGuard) != "" && strings.TrimSpace(guard.ExpectedGuard) != curGuard) ||
		(guard.ExpectedStateVersion > 0 && guard.ExpectedStateVersion != s.StateVersion) ||
		(strings.TrimSpace(guard.ExpectedLoopID) != "" && strings.TrimSpace(guard.ExpectedLoopID) != s.ID) ||
		(guard.ExpectedRound > 0 && guard.ExpectedRound != s.Round) ||
		(strings.TrimSpace(guard.ExpectedStatus) != "" && strings.TrimSpace(guard.ExpectedStatus) != s.Status) ||
		(guard.ExpectedQuestionID != nil && *guard.ExpectedQuestionID != s.QuestionID) {
		l.mu.Unlock()
		return s, CancelOutcomeStaleState, nil
	}
	s.Status = "cancelled"
	s.WaitReason = "user_cancelled"
	s.HumanQuestion = ""
	s.QuestionID = ""
	s.Assignee = ""
	s.AssigneeUserID = 0
	s.ForMe = nil
	if err := l.save(&s); err != nil {
		l.mu.Unlock()
		return s, "", err
	}
	cancel := l.workers[topic]
	l.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if l.svc != nil && l.svc.Outbox != nil {
		l.enqueueStatusEvent(context.Background(), s, "cancelled", fmt.Sprintf("cancel:%s:v%d", s.ID, s.StateVersion))
	}
	return s, CancelOutcomeCancelled, nil
}

// CancelLoopAndWait cancels any running loop worker for topic and waits (up to 3s)
// for the worker goroutine to exit. When silent is true (used for handoff cancel),
// the local loop is retired without emitting a stray server "cancelled" event and
// missing loops return nil so the handoff can proceed.
func (l *CollabLoops) CancelLoopAndWait(ctx context.Context, topic, reason string, silent bool) (CollabLoopState, error) {
	return l.cancelLoop(ctx, topic, reason, silent, true)
}

func (l *CollabLoops) cancelLoop(ctx context.Context, topic, reason string, silent, wait bool) (CollabLoopState, error) {
	l.mu.Lock()
	s := l.find(topic, "")
	if s.ID == "" {
		cancel := l.workers[topic]
		done := l.workerDone[topic]
		l.mu.Unlock()
		if cancel != nil {
			cancel()
		}
		if wait {
			waitWorkerDone(ctx, done, 3*time.Second)
		}
		if silent {
			return s, nil
		}
		return s, errors.New("议题没有 Loop")
	}
	if !s.active() && s.Status != "waiting_human" && s.Status != "env_blocked" {
		cancel := l.workers[topic]
		done := l.workerDone[topic]
		l.mu.Unlock()
		if cancel != nil {
			cancel()
		}
		if wait {
			waitWorkerDone(ctx, done, 3*time.Second)
		}
		return s, nil
	}
	var saveErr error
	if silent {
		saveErr = l.retireStaleLoopLocked(&s, reason)
	} else {
		s.Status = "cancelled"
		s.WaitReason = "user_cancelled"
		s.HumanQuestion = ""
		s.QuestionID = ""
		s.Assignee = ""
		s.AssigneeUserID = 0
		s.ForMe = nil
		saveErr = l.save(&s)
	}
	if saveErr != nil {
		l.mu.Unlock()
		return s, saveErr
	}
	cancel := l.workers[topic]
	done := l.workerDone[topic]
	l.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if wait {
		waitWorkerDone(ctx, done, 3*time.Second)
	}
	if !silent && l.svc != nil && l.svc.Outbox != nil {
		l.enqueueStatusEvent(context.Background(), s, "cancelled", "cancel:"+s.ID+":"+s.UpdatedAt.Format(time.RFC3339Nano))
	}
	return s, nil
}

func (l *CollabLoops) onSessionExit(_, worktree string, _ int) {
	if worktree == "" {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, s := range l.states {
		if s.WorktreeID == worktree && s.active() {
			l.schedule(s)
		}
	}
}

// Keep the worker slot until the command has actually exited, even on cancel.
func (l *CollabLoops) schedule(s CollabLoopState) {
	if !s.active() || l.workers[s.TopicID] != nil || l.ctx.Err() != nil {
		return
	}
	ctx, cancel := context.WithCancel(l.ctx)
	done := make(chan struct{})
	l.workers[s.TopicID] = cancel
	if l.workerDone == nil {
		l.workerDone = make(map[string]chan struct{})
	}
	l.workerDone[s.TopicID] = done
	go func() {
		defer close(done)
		defer cancel()
		err := l.advance(ctx, s)
		l.mu.Lock()
		defer l.mu.Unlock()
		delete(l.workers, s.TopicID)
		if l.workerDone[s.TopicID] == done {
			delete(l.workerDone, s.TopicID)
		}
		next := l.find(s.TopicID, "")
		if errors.Is(err, errWaitingAuthority) {
			return
		}
		if err != nil && next.LeaseID == s.LeaseID {
			// Stop in memory on disk failure. The last committed state remains
			// recoverable after storage is repaired and Companion restarts.
			log.Printf("collab loop %s: %v", s.ID, err)
			next.Status, next.LeaseID, next.LastError = "failed", "", err.Error()
			if saveErr := l.save(&next); saveErr != nil {
				for i := range l.states {
					if l.states[i].ID == next.ID {
						l.states[i] = next
						break
					}
				}
			}
			return
		}
		l.schedule(next)
	}()
}

func (s *CollabLoopState) assignQuestionID() {
	if s.QuestionID != "" {
		return
	}
	lease := s.LeaseID
	if lease == "" {
		lease = rand.Text()
	}
	s.QuestionID = fmt.Sprintf("q_%s_%s_%d", s.ID, lease, s.Attempt)
}

func (s *CollabLoopState) wait(reason string) {
	s.Status = "waiting_human"
	s.HumanQuestion = reason + "。请议题负责人确认是否调整目标或验证条件后继续修改。"
	s.assignQuestionID()
}

func (s *CollabLoopState) waitQuestion(question string) {
	q := strings.TrimSpace(question)
	if q == "" {
		s.wait("执行已暂停等待人工确认（未返回具体原因），请查看本机执行记录")
		return
	}
	s.Status = "waiting_human"
	s.HumanQuestion = q
	s.assignQuestionID()
}

func extractDecisionQuestion(output, lastErr string) string {
	extractFrom := func(raw string) string {
		clean := strings.TrimSpace(CleanTerminalText([]byte(raw)))
		if clean == "" {
			return ""
		}
		lines := strings.Split(clean, "\n")
		for i, line := range lines {
			loc := requiresDecision.FindStringIndex(line)
			if loc == nil {
				continue
			}
			rest := strings.TrimLeft(line[loc[1]:], ":：-— \t")
			var parts []string
			if rest != "" {
				parts = append(parts, rest)
			} else {
				for j := i + 1; j < len(lines) && len(parts) < 3; j++ {
					t := strings.TrimSpace(lines[j])
					if t != "" {
						parts = append(parts, t)
					}
				}
			}
			joined := strings.TrimSpace(strings.Join(parts, "\n"))
			if joined != "" {
				runes := []rune(joined)
				if len(runes) > 400 {
					return strings.TrimSpace(string(runes[:400])) + "…"
				}
				return joined
			}
		}
		return ""
	}
	if q := extractFrom(output); q != "" {
		return q
	}
	trimmedErr := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(lastErr), errLoopDecision.Error()))
	trimmedErr = strings.TrimLeft(trimmedErr, ":：-— \t\n")
	if q := extractFrom(trimmedErr); q != "" {
		return q
	}
	// Surface the concrete blocking cause/output rather than replacing it with
	// a misleading generic "tool requires manual confirmation" fallback.
	fallback := strings.TrimSpace(CleanTerminalText([]byte(trimmedErr)))
	if fallback == "" {
		fallback = strings.TrimSpace(CleanTerminalText([]byte(output)))
	}
	if fallback == "" {
		return ""
	}
	lines := strings.Split(fallback, "\n")
	kept := make([]string, 0, 4)
	for _, ln := range lines {
		t := strings.TrimSpace(ln)
		if t == "" {
			continue
		}
		kept = append(kept, t)
		if len(kept) >= 4 {
			break
		}
	}
	joined := strings.TrimSpace(strings.Join(kept, "；"))
	if joined == "" {
		return ""
	}
	runes := []rune(joined)
	if len(runes) > 360 {
		joined = strings.TrimSpace(string(runes[:360])) + "…"
	}
	return "执行已暂停，需要人工确认：" + joined
}

func stripBakedRulesSection(prompt string) string {
	lines := strings.Split(prompt, "\n")
	var out []string
	skipping := false
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "## ") {
			if strings.HasPrefix(trimmed, "## 本次生效的已批准规则") || strings.HasPrefix(trimmed, "## 规则冲突提醒") {
				skipping = true
				continue
			}
			skipping = false
		}
		if !skipping {
			out = append(out, line)
		}
	}
	return strings.TrimSpace(strings.Join(out, "\n"))
}

func formatRuleRefsFallback(refs []domain.CollabRuleRef) string {
	if len(refs) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("## 本次生效的已批准规则\n")
	for _, r := range refs {
		fmt.Fprintf(&b, "- [%s@v%d] %s", r.ID, max(r.Version, 1), strings.TrimSpace(r.Title))
		if strings.TrimSpace(r.Content) != "" {
			fmt.Fprintf(&b, "：%s", strings.TrimSpace(r.Content))
		}
		b.WriteByte('\n')
		if strings.TrimSpace(r.AcceptanceCheck) != "" {
			fmt.Fprintf(&b, "  验收项：%s\n", strings.TrimSpace(r.AcceptanceCheck))
		}
	}
	return strings.TrimSpace(b.String())
}

// effectivePrompt rebuilds the executable prompt from separate base goal,
// current effective rules (omitted cleanly when empty/revoked), and history.
func (s CollabLoopState) effectivePrompt() string {
	base := strings.TrimSpace(s.BaseGoalPrompt)
	if base == "" {
		base = strings.TrimSpace(s.GoalPrompt)
		if s.HasRules {
			base = stripBakedRulesSection(base)
		}
	} else if s.HasRules {
		base = stripBakedRulesSection(base)
	}
	var parts []string
	if base != "" {
		parts = append(parts, base)
	}
	if s.HasRules {
		if rm := strings.TrimSpace(s.RulesMarkdown); rm != "" {
			parts = append(parts, rm)
		} else if len(s.RuleRefs) > 0 {
			if fb := formatRuleRefsFallback(s.RuleRefs); fb != "" {
				parts = append(parts, fb)
			}
		}
	} else if len(s.RuleRefs) > 0 {
		if fb := formatRuleRefsFallback(s.RuleRefs); fb != "" && !strings.Contains(base, "## 本次生效的已批准规则") {
			parts = append(parts, fb)
		}
	}
	for _, fb := range s.HistoryFeedback {
		note := strings.TrimSpace(fb)
		if note == "" {
			continue
		}
		if strings.HasPrefix(note, "人工答复") {
			parts = append(parts, note)
		} else {
			parts = append(parts, "继续修改：\n"+note)
		}
	}
	return strings.Join(parts, "\n\n")
}

// verifyLoopWorkspaceIdentity enforces git repository, origin, branch, and handoff identity
// for both registered managed worktrees and unregistered local repository directories.
func verifyLoopWorkspaceIdentity(ctx context.Context, svc *Service, s CollabLoopState) *ErrWorktreeIdentity {
	dir := strings.TrimSpace(s.WorkspacePath)
	if dir == "" {
		return &ErrWorktreeIdentity{Code: "worktree_identity_mismatch", Message: "已暂停。缺少本机工作区目录，请检查工作区配置后继续"}
	}
	if _, err := collabWorkspace(dir); err != nil {
		return &ErrWorktreeIdentity{Code: "worktree_identity_mismatch", Message: fmt.Sprintf("已暂停。工作区目录不可用（%v），请恢复目录后继续", err)}
	}
	var wt *WorktreeEntry
	if s.WorktreeID != "" && svc != nil && svc.Worktrees != nil {
		if found, ok := svc.Worktrees.Get(s.WorktreeID); ok {
			wt = found
			if wt.LocalOnly && s.ProjectID != "" {
				return &ErrWorktreeIdentity{Code: "worktree_local_only", Message: "已暂停。此工作区为纯本地工作区，不接收团队派发，请选择团队工作区后继续"}
			}
			if canonicalPath(wt.Path) != canonicalPath(dir) {
				return &ErrWorktreeIdentity{
					Code:    "worktree_identity_mismatch",
					Message: fmt.Sprintf("已暂停。工作区路径与登记目录不一致（当前 %s，预期 %s），请核对后继续", dir, wt.Path),
				}
			}
			if idErr := svc.Worktrees.VerifyIdentity(ctx, wt); idErr != nil {
				var typed *ErrWorktreeIdentity
				if errors.As(idErr, &typed) && typed.Code == "worktree_branch_mismatch" {
					actualBr, _ := gitOutput(ctx, dir, "rev-parse", "--abbrev-ref", "HEAD")
					actualBr = strings.TrimSpace(actualBr)
					return &ErrWorktreeIdentity{
						Code:    "worktree_branch_mismatch",
						Message: fmt.Sprintf("已暂停。工作区切到了 %s，切回 %s 后继续（已保留未提交修改与先前答复）", firstNonEmptyStr(actualBr, "未知分支"), wt.Branch),
					}
				}
				if errors.As(idErr, &typed) {
					return &ErrWorktreeIdentity{Code: typed.Code, Message: "已暂停。" + typed.Message}
				}
				return &ErrWorktreeIdentity{Code: "worktree_identity_mismatch", Message: "已暂停。" + idErr.Error()}
			}
		}
	} else if svc != nil && svc.Worktrees != nil && s.ProjectID != "" {
		if found, ok := svc.Worktrees.Get(dir); ok && canonicalPath(found.Path) == canonicalPath(dir) && found.LocalOnly {
			return &ErrWorktreeIdentity{Code: "worktree_local_only", Message: "已暂停。此工作区为纯本地工作区，不接收团队派发，请选择团队工作区后继续"}
		}
	}
	if expCommon := strings.TrimSpace(s.ExpectedGitCommonDir); expCommon != "" {
		actualCommon, err := canonicalGitCommonDir(ctx, dir)
		if err != nil || actualCommon == "" {
			return &ErrWorktreeIdentity{Code: "worktree_identity_mismatch", Message: fmt.Sprintf("已暂停。工作区 %s 已不再是有效的 Git 仓库，请恢复后继续", dir)}
		}
		if canonicalPath(expCommon) != actualCommon {
			return &ErrWorktreeIdentity{Code: "worktree_identity_mismatch", Message: fmt.Sprintf("已暂停。工作区 Git 来源已变更（当前 %s，预期 %s），请切回原仓库后继续", actualCommon, expCommon)}
		}
	}
	if expOrigin := strings.TrimSpace(s.ExpectedRepoOrigin); expOrigin != "" {
		requireOrigin := svc != nil && isUnderDir(dir, svc.Config().RepoCacheRoot)
		if err := verifyRepoOriginIfConfigured(ctx, dir, expOrigin, requireOrigin); err != nil {
			return &ErrWorktreeIdentity{Code: "worktree_origin_mismatch", Message: "已暂停。" + err.Error()}
		}
	}
	if wantBranch := strings.TrimSpace(s.ExpectedBranch); wantBranch != "" {
		if curBr, brErr := gitOutput(ctx, dir, "rev-parse", "--abbrev-ref", "HEAD"); brErr == nil {
			curBr = strings.TrimSpace(curBr)
			if curBr != "" && curBr != wantBranch {
				return &ErrWorktreeIdentity{
					Code:    "worktree_branch_mismatch",
					Message: fmt.Sprintf("已暂停。工作区切到了 %s，切回 %s 后继续（已保留未提交修改与先前答复）", curBr, wantBranch),
				}
			}
		}
	}
	handoffPath := filepath.Join(dir, ".webuddy-handoff.md")
	if _, statErr := os.Stat(handoffPath); statErr == nil {
		if hErr := VerifyHandoffFile(handoffPath, wt, s.ProjectID, ""); hErr != nil {
			return &ErrWorktreeIdentity{Code: "worktree_handoff_mismatch", Message: "已暂停。" + hErr.Error()}
		}
	}
	return nil
}

// workspaceHeadMonitor tracks both Git's HEAD reflog (logs/HEAD) and polls the worktree's
// HEAD pointer file so a mid-run branch switch followed by switching back before verification
// is still detected even if reflogs are disabled, while legitimate commits on the same branch pass.
type workspaceHeadMonitor struct {
	reflogPath string
	reflogInfo os.FileInfo
	headPath   string
	wantBranch string
	wantRef    string
	drifted    atomic.Bool
	stopCh     chan struct{}
	stopOnce   sync.Once
}

func startWorkspaceHeadMonitor(ctx context.Context, s CollabLoopState) *workspaceHeadMonitor {
	if strings.TrimSpace(s.WorkspacePath) == "" || strings.TrimSpace(s.ExpectedBranch) == "" || strings.TrimSpace(s.ExpectedGitCommonDir) == "" {
		return nil
	}
	branch := strings.TrimSpace(s.ExpectedBranch)
	m := &workspaceHeadMonitor{
		wantBranch: branch,
		wantRef:    "ref: refs/heads/" + branch,
		stopCh:     make(chan struct{}),
	}
	if name, err := gitOutput(ctx, s.WorkspacePath, "rev-parse", "--git-path", "logs/HEAD"); err == nil {
		name = strings.TrimSpace(name)
		if name != "" {
			if !filepath.IsAbs(name) {
				name = filepath.Join(s.WorkspacePath, name)
			}
			if info, statErr := os.Stat(name); statErr == nil && info.Mode().IsRegular() {
				m.reflogPath = name
				m.reflogInfo = info
			}
		}
	}
	if headName, err := gitOutput(ctx, s.WorkspacePath, "rev-parse", "--git-path", "HEAD"); err == nil {
		headName = strings.TrimSpace(headName)
		if headName != "" {
			if !filepath.IsAbs(headName) {
				headName = filepath.Join(s.WorkspacePath, headName)
			}
			if raw, rErr := os.ReadFile(headName); rErr == nil && strings.TrimSpace(string(raw)) == m.wantRef {
				m.headPath = headName
				go func() {
					ticker := time.NewTicker(80 * time.Millisecond)
					defer ticker.Stop()
					for {
						select {
						case <-m.stopCh:
							return
						case <-ctx.Done():
							return
						case <-ticker.C:
							if cur, cErr := os.ReadFile(m.headPath); cErr != nil || strings.TrimSpace(string(cur)) != m.wantRef {
								m.drifted.Store(true)
								return
							}
						}
					}
				}()
			}
		}
	}
	return m
}

func (m *workspaceHeadMonitor) Stop() {
	if m == nil {
		return
	}
	m.stopOnce.Do(func() { close(m.stopCh) })
}

func (m *workspaceHeadMonitor) switchedOrLost() bool {
	if m == nil {
		return false
	}
	if m.drifted.Load() {
		return true
	}
	if m.reflogInfo == nil {
		return false
	}
	f, err := os.Open(m.reflogPath)
	if err != nil {
		return true
	}
	defer f.Close()
	now, err := f.Stat()
	if err != nil || !os.SameFile(m.reflogInfo, now) || now.Size() < m.reflogInfo.Size() || now.Size()-m.reflogInfo.Size() > 1<<20 {
		return true
	}
	newBytes, err := io.ReadAll(io.NewSectionReader(f, m.reflogInfo.Size(), now.Size()-m.reflogInfo.Size()))
	if err != nil {
		return true
	}
	for _, line := range strings.Split(string(newBytes), "\n") {
		meta, message, ok := strings.Cut(line, "\t")
		if !ok {
			continue
		}
		if rest, ok2 := strings.CutPrefix(message, "checkout: moving from "); ok2 {
			from, to, ok3 := strings.Cut(rest, " to ")
			fields := strings.Fields(meta)
			if ok3 && m.wantBranch != "" && from == m.wantBranch && to == m.wantBranch && len(fields) >= 2 && fields[0] == fields[1] {
				continue
			}
			return true
		}
	}
	return false
}

func verifyLoopExecutionWindow(ctx context.Context, svc *Service, s CollabLoopState, m *workspaceHeadMonitor) *ErrWorktreeIdentity {
	if err := verifyLoopWorkspaceIdentity(ctx, svc, s); err != nil {
		return err
	}
	if m != nil && m.switchedOrLost() {
		return &ErrWorktreeIdentity{
			Code:    "worktree_history_changed",
			Message: "已暂停。检测到本轮执行期间工作区曾发生分支切换或 HEAD 记录异常，可能已读入其他分支数据。为防错误交付已拦截本次产出，请核对分支与现场后重新执行。",
		}
	}
	return nil
}

// Re-read pending feedback under the lock at each boundary. Stale completions
// cannot commit over a cancellation or a newer lease.
func (l *CollabLoops) advance(parent context.Context, initial CollabLoopState) error {
	ctx, cancel := context.WithDeadline(parent, initial.deadline())
	defer cancel()
	transition := func(update func(*CollabLoopState)) (CollabLoopState, error) {
		l.mu.Lock()
		defer l.mu.Unlock()
		s := l.find(initial.TopicID, "")
		if parent.Err() != nil || s.LeaseID != initial.LeaseID {
			return CollabLoopState{}, nil
		}
		update(&s)
		err := l.save(&s)
		return s, err
	}
	s := initial
	var headMonitor *workspaceHeadMonitor
	defer func() { headMonitor.Stop() }()
	var output string
	var err error
	if s.Status != "verifying" {
		if s.isServerDispatched() {
			auth, reason := l.verifyExecutionAuthority(parent, s)
			if parent.Err() != nil {
				return nil
			}
			if auth == authorityRevoked {
				log.Printf("collab loop %s retired before run: %s", s.ID, reason)
				_, err = transition(func(st *CollabLoopState) {
					st.Status = "cancelled"
					st.WaitReason = "superseded_handoff"
					st.LastError = reason
					st.HumanQuestion = ""
					st.Assignee = ""
					st.AssigneeUserID = 0
					st.ForMe = nil
					st.PendingFeedback = nil
				})
				return err
			}
			if auth == authorityRetryLater {
				log.Printf("collab loop %s paused waiting for server authority: %s", s.ID, reason)
				return errWaitingAuthority
			}
		}
		// Fold pending human feedback into HistoryFeedback first so pausing on workspace drift
		// never loses earlier replies or follow-up instructions, without consuming an attempt.
		s, err = transition(func(s *CollabLoopState) {
			if strings.TrimSpace(s.BaseGoalPrompt) == "" {
				s.BaseGoalPrompt = s.GoalPrompt
			}
			if len(s.PendingFeedback) > 0 {
				s.HistoryFeedback = append(s.HistoryFeedback, s.PendingFeedback...)
				s.PendingFeedback = nil
			}
			s.GoalPrompt = s.effectivePrompt()
		})
		if err != nil || s.ID == "" {
			return err
		}
		if _, statErr := collabWorkspace(s.WorkspacePath); statErr != nil {
			s, err = transition(func(s *CollabLoopState) { s.Status = "failed"; s.LastError = statErr.Error() })
			if err == nil && s.ID != "" {
				l.report(parent, s, initial.LeaseID)
			}
			return err
		}
		if idErr := verifyLoopWorkspaceIdentity(ctx, l.svc, s); idErr != nil {
			s, err = transition(func(s *CollabLoopState) {
				s.LastError = idErr.Error()
				s.WaitReason = idErr.Code
				s.FailureKind = "env_blocked"
				s.ErrorClass = "worktree_mismatch"
				s.DiagnosticSnippet = clipDiagnosticSnippet(idErr.Error())
				s.ExecutionStage = "env_blocked"
				s.waitQuestion(idErr.Error())
			})
			if err == nil && s.ID != "" {
				l.report(parent, s, initial.LeaseID)
			}
			return err
		}
		if s.Attempt == 0 && (l.checkEnv != nil || (!l.skipPreflight && reflect.ValueOf(l.run).Pointer() == reflect.ValueOf(runLoop).Pointer())) {
			if envFail := l.runEnvCheck(ctx, s); envFail != nil {
				s, err = transition(func(s *CollabLoopState) {
					s.Status = "env_blocked"
					s.ExecutionStage = "env_blocked"
					s.FailureKind = envFail.Reason
					s.WaitReason = envFail.Reason
					s.ErrorClass = envFail.ErrorClass
					s.LastError = envFail.Summary
					s.DiagnosticSnippet = envFail.Diagnostic
					s.HumanQuestion = ""
					s.QuestionID = ""
					s.ModelInvoked = false
				})
				if err == nil && s.ID != "" {
					l.report(parent, s, initial.LeaseID)
				}
				return err
			}
		}
		headMonitor = startWorkspaceHeadMonitor(ctx, s)
		s, err = transition(func(s *CollabLoopState) {
			s.Status = "running"
			s.ExecutionStage = "model_running"
			s.ModelInvoked = true
			s.Attempt++
		})
		if err != nil || s.ID == "" {
			return err
		}
		if s.Attempt == 1 && s.baseline == nil {
			base := CaptureWorkspaceBaseline(s.WorkspacePath)
			s, err = transition(func(s *CollabLoopState) { s.baseline = base })
			if err != nil || s.ID == "" {
				return err
			}
		}
		l.dispatch(ctx, s)
		task := s
		if s.LastError != "" {
			task.GoalPrompt += "\n上轮失败，请修复并复验：\n" + s.LastError
		}
		if err = ctx.Err(); err == nil {
			output, err = l.run(ctx, task)
		}
		if err == nil && requiresDecision.MatchString(output) {
			err = errLoopDecision
		}
		if err == nil {
			cleanOutput := CleanTerminalText([]byte(output))
			s, err = transition(func(s *CollabLoopState) {
				s.Status = "verifying"
				s.ExecutionStage = "verifying"
				s.ExecutionOutput = cleanOutput
				s.LastEvidence = ""
			})
			if err != nil || s.ID == "" {
				return err
			}
		}
	}
	if err == nil && ctx.Err() == nil {
		if idErr := verifyLoopExecutionWindow(ctx, l.svc, s, headMonitor); idErr != nil {
			s, err = transition(func(s *CollabLoopState) {
				s.LastError = idErr.Error()
				s.WaitReason = idErr.Code
				s.FailureKind = "env_blocked"
				s.ErrorClass = "worktree_mismatch"
				s.DiagnosticSnippet = clipDiagnosticSnippet(idErr.Error())
				s.ExecutionStage = "env_blocked"
				s.waitQuestion(idErr.Error())
			})
			if err == nil && s.ID != "" {
				l.report(parent, s, initial.LeaseID)
			}
			return err
		}
		output, err = l.verify(ctx, s)
	}
	if ctx.Err() != nil {
		err = ctx.Err()
	}
	if err == nil {
		// Re-verify workspace identity and execution HEAD window right before emitting a delivery
		// receipt so mid-run branch switches or repository drift can never produce a verified candidate.
		if idErr := verifyLoopExecutionWindow(ctx, l.svc, s, headMonitor); idErr != nil {
			s, err = transition(func(s *CollabLoopState) {
				s.LastError = idErr.Error()
				s.WaitReason = idErr.Code
				s.FailureKind = "env_blocked"
				s.ErrorClass = "worktree_mismatch"
				s.DiagnosticSnippet = clipDiagnosticSnippet(idErr.Error())
				s.ExecutionStage = "env_blocked"
				s.waitQuestion(idErr.Error())
			})
			if err == nil && s.ID != "" {
				l.report(parent, s, initial.LeaseID)
			}
			return err
		}
	}
	failure := err
	verified := false
	baseHead := ""
	if s.baseline != nil {
		baseHead = strings.TrimSpace(s.baseline.Head)
	}
	commitChanged := false
	if baseHead != "" {
		if outHead, hErr := gitOutput(ctx, s.WorkspacePath, "rev-parse", "--verify", "HEAD"); hErr == nil {
			if curHead := strings.TrimSpace(outHead); curHead != "" && curHead != baseHead {
				commitChanged = true
			}
		}
	}
	var files []OutcomeFile
	var missingFiles, violatingFiles, deliverableIssues []string
	deliveryKind := "artifact"
	isRealRun := reflect.ValueOf(l.run).Pointer() == reflect.ValueOf(runLoop).Pointer()
	if failure == nil {
		files = DiffWorkspaceSinceBaseline(s.WorkspacePath, s.baseline)
		effectiveCommitChanged := commitChanged
		if !effectiveCommitChanged && len(files) == 0 && s.Round > 1 && baseHead != "" && strings.TrimSpace(s.VerifyCmd) == "" {
			if pub, _ := verifyCommitPublishedOnRemote(ctx, s.WorkspacePath, s.ExpectedRepoOrigin, "", baseHead); pub {
				effectiveCommitChanged = true
			}
		}
		files, missingFiles, violatingFiles, deliverableIssues, deliveryKind, failure = checkLoopDeliverablesWithContract(s, files, effectiveCommitChanged, isRealRun)
	}
	var envFail *EnvBlockFailure
	if failure != nil && ctx.Err() == nil {
		envFail = classifyLoopEnvFailure(failure, output, s.Tool)
	}
	var pausedSnap workspaceSnapshot
	hasPausedSnap := false
	if failure != nil && ctx.Err() == nil && errors.Is(failure, errAutoReviewAmbiguous) {
		if snap, dErr := captureWorkspaceSnapshot(ctx, s.WorkspacePath); dErr == nil && snap.Digest != "" && snap.BusinessTreeSHA != "" {
			pausedSnap = snap
			hasPausedSnap = true
		}
	}
	s, err = transition(func(s *CollabLoopState) {
		previous := s.LastError
		s.LastEvidence, s.LastError = output, ""
		s.DeliveryKind = deliveryKind
		s.MissingFiles = slices.Clone(missingFiles)
		s.ViolatingFiles = slices.Clone(violatingFiles)
		s.DeliverableIssues = slices.Clone(deliverableIssues)
		s.clearPausedConfirm()
		s.ReviewConfirmSource = ""
		if failure != nil {
			s.LastError = strings.TrimSpace(failure.Error() + "\n" + output)
		}
		switch {
		case ctx.Err() != nil:
			s.WaitReason = "timeout"
			s.ExecutionStage = "waiting_business"
			s.wait("已达到执行时间上限")
		case errors.Is(failure, errLoopDecision) || requiresDecision.MatchString(s.LastError):
			s.WaitReason = "decision_required"
			if errors.Is(failure, errAutoReviewAmbiguous) && hasPausedSnap {
				s.WaitReason = "auto_review_ambiguous"
				s.PausedRound = max(1, s.Round)
				s.PausedContextVersion = max(1, s.ContextVersion)
				s.PausedDecisionRevision = s.DecisionRevision
				s.PausedHasDecisionRevision = true
				s.PausedHeadSHA = pausedSnap.HeadSHA
				s.PausedBusinessTreeSHA = pausedSnap.BusinessTreeSHA
				s.PausedWorkspaceDigest = pausedSnap.Digest
				s.PausedChangedFiles = slices.Clone(pausedSnap.ChangedFiles)
				s.PausedFileHashes = maps.Clone(pausedSnap.FileHashes)
				s.PausedReviewOutput = strings.TrimSpace(output)
			}
			s.FailureKind = "business_decision"
			s.ExecutionStage = "waiting_business"
			s.waitQuestion(extractDecisionQuestion(output, s.LastError))
		case envFail != nil:
			// Deterministic environment / CLI initialization failure: stop immediately,
			// NEVER retry or rewrite as budget_exhausted asking business to adjust goals.
			s.Status = "env_blocked"
			s.ExecutionStage = "env_blocked"
			s.FailureKind = envFail.Reason
			s.WaitReason = envFail.Reason
			s.ErrorClass = envFail.ErrorClass
			s.LastError = envFail.Summary
			s.DiagnosticSnippet = envFail.Diagnostic
			s.HumanQuestion = ""
			s.QuestionID = ""
			s.ModelInvoked = false
		case errors.Is(failure, errPromptTooLargeForArgv):
			s.WaitReason = "prompt_too_large"
			s.ExecutionStage = "waiting_business"
			s.wait(failure.Error())
		case failure == nil && len(s.PendingFeedback) == 0:
			verified = true
			s.Status = "done"
			s.ExecutionStage = "delivered"
			if s.RequireHumanAcceptance {
				s.Status = "waiting_human"
				s.WaitReason = "acceptance_required"
				s.ExecutionStage = "waiting_business"
				s.HumanQuestion = "验证通过，请议题负责人核对本轮交付与目标，确认验收或提出修改意见。"
			}
		case s.Attempt >= s.MaxAttempts:
			s.WaitReason = "budget_exhausted"
			s.ExecutionStage = "waiting_business"
			if len(deliverableIssues) > 0 {
				s.wait(fmt.Sprintf("已用完 %d 次执行尝试预算，交付仍不满足要求：%s", s.MaxAttempts, strings.Join(deliverableIssues, "；")))
			} else if len(missingFiles) > 0 {
				s.wait(fmt.Sprintf("已用完 %d 次执行尝试预算，仍缺少要求的文件：%s", s.MaxAttempts, strings.Join(missingFiles, "、")))
			} else {
				s.wait(fmt.Sprintf("已用完 %d 次执行尝试预算", s.MaxAttempts))
			}
		case failure != nil && previous == s.LastError:
			s.WaitReason = "repeated_error"
			s.ExecutionStage = "waiting_business"
			if len(deliverableIssues) > 0 {
				s.wait(fmt.Sprintf("连续两次尝试交付仍不满足要求：%s", strings.Join(deliverableIssues, "；")))
			} else if len(missingFiles) > 0 {
				s.wait(fmt.Sprintf("连续两次尝试未生成要求的文件：%s", strings.Join(missingFiles, "、")))
			} else if strings.Contains(failure.Error(), "未产生任何文件改动") {
				s.wait(failure.Error())
			} else {
				s.wait("连续两次尝试出现相同错误，请检查本机验证记录")
			}
		default:
			s.Status = "queued"
			s.ExecutionStage = "queued"
		}
	})
	if err == nil && s.ID != "" {
		if verified {
			l.receipt(parent, s, files, initial.LeaseID, baseHead, commitChanged)
		} else if s.Status != "queued" {
			l.report(parent, s, initial.LeaseID)
		}
	}
	return err
}

var (
	errLoopDecision              = errors.New("需要人工确认")
	errAutoReviewAmbiguous       = fmt.Errorf("%w：自动审查结论不明确", errLoopDecision)
	errAutoReviewRiskOrUncertain = fmt.Errorf("%w：自动审查结论不明确", errLoopDecision)
	errAutoReviewNoChanges       = fmt.Errorf("%w：自动审查结论不明确", errLoopDecision)
)
var requiresDecision = regexp.MustCompile(`(?im)^(waiting_human|approval required|human (approval|decision) required|需要人工(确认|决策)|请确认是否授权)`)

func runLoop(ctx context.Context, s CollabLoopState) (string, error) {
	timeout := time.Until(s.deadline())
	promptBytes := len(s.GoalPrompt)
	if s.Tool == "claude" {
		if promptBytes > maxArgvPromptBytes {
			if _, _, err := writeManagedPromptFile(s.WorkspacePath, s.GoalPrompt); err != nil {
				return "", err
			}
			return loopCommandWithStdin(ctx, s.WorkspacePath, s.GoalPrompt, "claude", "-p")
		}
		return loopCommand(ctx, s.WorkspacePath, "claude", "-p", "--", s.GoalPrompt)
	}
	if s.ThreadID != "" {
		if promptBytes > maxArgvPromptBytes {
			return "", fmt.Errorf("%w（codex queue 仅支持 --message 命令行参数，当前提示词 %d UTF-8 字节超出安全上限 %d 字节，请精简规则或开启新会话执行）", errPromptTooLargeForArgv, promptBytes, maxArgvPromptBytes)
		}
		return runAstra(ctx, timeout, s.WorkspacePath, "queue", "--thread", s.ThreadID, "--message", s.GoalPrompt, "--resume", "-C", s.WorkspacePath)
	}
	if promptBytes > maxArgvPromptBytes {
		if _, _, err := writeManagedPromptFile(s.WorkspacePath, s.GoalPrompt); err != nil {
			return "", err
		}
		return runAstraWithStdin(ctx, timeout, s.WorkspacePath, s.GoalPrompt, "exec", "-C", s.WorkspacePath, "-")
	}
	return runAstra(ctx, timeout, s.WorkspacePath, "exec", "-C", s.WorkspacePath, "--", s.GoalPrompt)
}

func loopCommand(ctx context.Context, dir, bin string, args ...string) (string, error) {
	return loopCommandWithStdin(ctx, dir, "", bin, args...)
}

func loopCommandWithStdin(ctx context.Context, dir, stdinText, bin string, args ...string) (string, error) {
	if err := validateArgvByteBudget(args); err != nil {
		return "", err
	}
	cmd := exec.CommandContext(ctx, bin, args...)
	cancelCommandGroup(cmd)
	cmd.Dir = dir
	cmd.Env = astraCommandEnv(bin)
	if stdinText != "" {
		cmd.Stdin = strings.NewReader(stdinText)
	}
	cmd.WaitDelay = 3 * time.Second
	out, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		err = ctx.Err()
	}
	return strings.TrimSpace(string(out)), err
}

var reviewFinding = regexp.MustCompile(`(?im)\[P[0-3]\]|^(?:\s*[-*•]\s*)?(?:FAIL|REJECT(?:ED)?|REQUEST[ _]CHANGES)\b|\bpatch\s+is\s+incorrect\b|\b(?:found|identified|detected)\s+[1-9]\d*\s+(?:(?:actionable|blocking|critical|high[- ]severity|security)\s+){0,2}(?:issues?|findings?|bugs?|defects?|problems?|regressions?|vulnerabilities)\b`)

var reviewNoChangesToReview = regexp.MustCompile(`(?i)\bworking\s+tree\s+is\s+clean\b|\bnothing\s+to\s+review\b|\bno\s+(?:staged,?\s*unstaged,?\s*(?:or|and)\s*untracked\s+)?changes\s+to\s+review\b|\bthere\s+are\s+no\s+[^.\n]{0,60}changes\s+to\s+review\b|工作区(?:干净|无改动|没有任何改动)|无可审查(?:的)?(?:改动|变更)|没有可审查的(?:改动|变更)`)

var reviewUncertaintyOrCaveat = regexp.MustCompile(`(?i)` +
	`\b(?:unable|could\s+not|couldn't|cannot|can't|failed)\s+to\s+(?:review|inspect|verify|confirm|assess|determine|validate|evaluate|check)\b` +
	`|\b(?:did\s+not|didn't)\s+(?:review|inspect|verify|check)\b` +
	`|\b(?:unclear|uncertain|ambiguous|inconclusive|not\s+enough\s+context|insufficient\s+context|cannot\s+be\s+sure|cannot\s+guarantee|hard\s+to\s+tell)\b` +
	`|\b(?:needs?|requires?)\s+(?:manual|human|further)\s+(?:review|verification|confirmation|inspection|check|attention)\b` +
	`|\b(?:verify\s+manually|verify\s+whether|please\s+confirm|manual\s+verification\s+recommended)\b` +
	`|\b(?:however|except|nonetheless|nevertheless)\b` +
	`|\bbut\b[^.\n]{0,120}\b(?:may|might|could|should|need|needs|missing|lacks?|fail|fails|failing|break|breaks|broken|risk|risks|risky|issue|issues|bug|bugs|problem|problems|concern|concerns|warning|unclear|uncertain|unsafe|wrong|incorrect|invalid|unexpected|unintended|untested|unverified|leak|leaks|secret|secrets|credential|credentials)\b` +
	`|无法(?:审查|检查|确认|验证|判断|评估)|未能(?:审查|检查|验证)|不能(?:确认|保证|判断)|不确定|存疑|待(?:人工)?(?:确认|核实|核查|复核)|需(?:要)?(?:人工|手动|进一步)(?:确认|核查|验证|审查)|结论不明确|上下文不足` +
	`|(?:(?:但是|不过|然而|除了|警告|注意：)|(?:[，,；;。\n]|^)\s*但)[^。\n]{0,80}(?:风险|隐患|问题|缺陷|错误|漏洞|回归|失败|异常|缺失|缺少|不确定|无法|需要|建议修复|可能|越权|泄露|未验证|未测试)`)

var reviewCodeSpanOrPath = regexp.MustCompile("`[^`]*`|(?:[A-Za-z0-9._-]+/)+[A-Za-z0-9._-]+|\\b[A-Za-z0-9-]+(?:_[A-Za-z0-9-]+)+\\b|\\b[A-Za-z0-9_-]+\\.(?:go|ts|tsx|js|jsx|py|rs|java|rb|php|sh|md|txt|json|ya?ml|toml|sql|css|html|env|bak)\\b")

var reviewRiskTermEN = regexp.MustCompile(`(?i)` +
	`\b(?:regressions?|vulnerabilities|vulnerability|bugs?|defects?|risks?|risky|concerns?|warnings?|caveats?|unsafe|suspicious|unintended|unintentional|accidental|accidentally|broken|breaks|failing|corrupts?)\b` +
	`|\b(?:race\s+condition|data\s+loss|memory\s+leak|null\s+pointer|nil\s+pointer|sql\s+injection|infinite\s+loop|deadlock)\b` +
	`|\b(?:security\s+(?:risk|issue|flaw|problem|concern|bug|vulnerability|hole)|(?:credential|secret|token)\s+leaks?|hardcoded\s+(?:secrets?|passwords?|credentials?|tokens?|api\s*keys?))\b` +
	`|\b(?:high|medium|critical|potential|possible|significant|serious|severe|major|blocking|actionable|remaining|residual|unresolved)\s+(?:risks?|issues?|problems?|concerns?|findings?|bugs?|defects?|regressions?|errors?|failures?|vulnerabilities)\b` +
	`|\bmissing\s+(?:check|validation|auth|authentication|authorization|guard|error\s+handling|null\s+check|nil\s+check|lock|test|tests|file|files)\b`)

var reviewRiskTermZH = regexp.MustCompile(`(?:安全风险|安全隐患|安全漏洞|漏洞|越权风险|注入风险|数据丢失|竞态条件|死锁|内存泄漏|硬编码(?:密钥|密码|凭据)|功能回归|回归风险|回归问题|待修复项|潜在风险|潜在问题|潜在缺陷|明显风险|明显缺陷|严重问题|阻塞问题|阻塞项|不安全|存在风险|存在隐患|存在问题|存在缺陷|存在错误|风险较高|仍有风险|有风险|有隐患|需修复|建议修复)`)

var reviewClauseResetEN = regexp.MustCompile(`(?i)(?:[.;:!?\n]|\b(?:found|detected|identified|observed|seen|reported|introduced)\s*,|,\s*(?:and|while|whereas|only|just|with|containing|introducing|causing|exposing|leaving|missing|it|this|there|the|a|an|which)\b|\b(?:and|while|whereas)\s+(?:(?:it|this|there)\s+)?(?:is|are|was|were|has|have|had|introduces?|causes?|creates?|leaves?|contains?|exposes?|allows?|breaks?|fails?|may|might|could|would|should)\b)`)

var reviewLocalNegationEN = regexp.MustCompile(`(?i)\b(?:no|not|without|zero|neither|nor|never|none|free\s+of|didn't|did\s+not|doesn't|does\s+not|don't|do\s+not|won't|will\s+not)\b`)

var reviewClauseResetZH = regexp.MustCompile(`[。；：！？\n，,;:]`)

var reviewLocalNegationZH = regexp.MustCompile(`(?:未|无|没有|没|不|非|零)`)

var reviewPass = regexp.MustCompile(`(?i)` +
	`^(?:pass(?:ed)?|ok|lgtm)\b` +
	`|\b(?:no|zero)\s+(?:(?:apparent|obvious|actionable|blocking|significant|material|critical|major|minor|functional|behavioral|behavioural|runtime|code|security|review)\s+){0,3}(?:issues?|findings?|bugs?|problems?|defects?|errors?|regressions?|vulnerabilities|concerns?|risks?)\b` +
	`|\b(?:did(?:n't| not)|does(?:n't| not)|do(?:n't| not))\s+(?:find|identify|detect|spot|see|observe|introduce)\s+(?:any\s+)?(?:(?:apparent|obvious|actionable|blocking|significant|functional|security)\s+){0,2}(?:issues?|findings?|bugs?|problems?|defects?|errors?|regressions?|vulnerabilities|concerns?|risks?)\b` +
	`|\bdid(?:n.t| not)\s+(?:find|identify)\s+any\b` +
	`|\bwithout\s+(?:any\s+)?(?:(?:apparent|obvious|functional|blocking|significant|security)\s+){0,2}(?:issues?|findings?|bugs?|problems?|defects?|errors?|regressions?|vulnerabilities|concerns?|risks?)\b` +
	`|\b(?:patch\s+is\s+correct|looks\s+good(?:\s+to\s+me)?|changes?\s+look\s+good|nothing\s+to\s+flag)\b` +
	`|(?:未发现|没有发现|无明显(?:问题|风险|缺陷|隐患|功能回归|回归)|未引入(?:明显的?|潜在的?)?(?:问题|风险|缺陷|隐患|功能回归|回归)|审查通过)`)

func hasUnnegatedReviewRisk(review string) bool {
	prose := reviewCodeSpanOrPath.ReplaceAllString(review, " ")
	for _, loc := range reviewRiskTermEN.FindAllStringIndex(prose, -1) {
		prefix := prose[:loc[0]]
		if resets := reviewClauseResetEN.FindAllStringIndex(prefix, -1); len(resets) > 0 {
			prefix = prefix[resets[len(resets)-1][1]:]
		}
		if !reviewLocalNegationEN.MatchString(prefix) {
			return true
		}
	}
	for _, loc := range reviewRiskTermZH.FindAllStringIndex(prose, -1) {
		prefix := prose[:loc[0]]
		if resets := reviewClauseResetZH.FindAllStringIndex(prefix, -1); len(resets) > 0 {
			prefix = prefix[resets[len(resets)-1][1]:]
		}
		if !reviewLocalNegationZH.MatchString(prefix) {
			return true
		}
	}
	return false
}

var errConfirmWorkspaceDrifted = errors.New("workspace drifted during confirmed review delivery")

type workspaceSnapshot struct {
	Digest          string
	HeadSHA         string
	BusinessTreeSHA string
	ChangedFiles    []string
	FileHashes      map[string]string
}

type confirmedWorkspacePin struct {
	WorkspaceDigest string
	HeadSHA         string
	BusinessTreeSHA string
	FileHashes      map[string]string
}

func (p *confirmedWorkspacePin) matchesSnapshot(snap workspaceSnapshot) bool {
	if p == nil {
		return true
	}
	if strings.TrimSpace(p.WorkspaceDigest) == "" || strings.TrimSpace(p.BusinessTreeSHA) == "" {
		return false
	}
	if snap.Digest != strings.TrimSpace(p.WorkspaceDigest) {
		return false
	}
	if snap.BusinessTreeSHA != strings.TrimSpace(p.BusinessTreeSHA) {
		return false
	}
	if strings.TrimSpace(p.HeadSHA) != "" && snap.HeadSHA != strings.TrimSpace(p.HeadSHA) {
		return false
	}
	return true
}

func isExcludedFromBusinessTree(rel string) bool {
	clean := filepath.ToSlash(filepath.Clean(strings.TrimSpace(rel)))
	if isWebuddyMetaRelPath(clean) {
		return true
	}
	return clean == "node_modules" || strings.HasPrefix(clean, "node_modules/")
}

var (
	beforeSnapshotFileReadHook func(rel string)
	afterSnapshotFileReadHook  func(rel string)
)

func gitBlobOIDForBytes(ctx context.Context, workspacePath, repoRel string, data []byte) (string, error) {
	args := []string{"-C", workspacePath, "hash-object", "--stdin"}
	if repoRel != "" {
		args = []string{"-C", workspacePath, "hash-object", "--path=" + repoRel, "--stdin"}
	}
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Stdin = bytes.NewReader(data)
	out, err := cmd.Output()
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

// gitTreeEntry inspects an immutable tree object entry without touching the working tree.
func gitTreeEntry(ctx context.Context, workspacePath, treeSHA, repoRel string) (mode, objType, oid string, found bool, err error) {
	raw, err := gitBytesWithEnv(ctx, workspacePath, nil, "-c", "core.quotepath=false", "ls-tree", "-z", treeSHA, "--", repoRel)
	if err != nil {
		return "", "", "", false, err
	}
	for _, rec := range bytes.Split(raw, []byte{0}) {
		if len(rec) == 0 {
			continue
		}
		tab := bytes.IndexByte(rec, '\t')
		if tab <= 0 {
			continue
		}
		name := string(rec[tab+1:])
		if name != repoRel {
			continue
		}
		fields := strings.Fields(string(rec[:tab]))
		if len(fields) != 3 {
			continue
		}
		return fields[0], fields[1], fields[2], true, nil
	}
	return "", "", "", false, nil
}

// hashFileSinglePass reads fullPath ONCE and streams the exact same byte sequence
// simultaneously into SHA-256 and (optionally) `git hash-object --path=<repoRel> --stdin`.
// This makes it impossible for fileSHA and gitOID to come from two different reads (defeats ABA).
func hashFileSinglePass(ctx context.Context, workspacePath, repoRel, fullPath string, computeGitOID bool) (int64, string, string, error) {
	f, err := os.Open(fullPath)
	if err != nil {
		return 0, "", "", err
	}
	defer f.Close()
	fh := sha256.New()
	if !computeGitOID {
		n, copyErr := io.Copy(fh, f)
		if copyErr != nil {
			return 0, "", "", copyErr
		}
		return n, fmt.Sprintf("%x", fh.Sum(nil)), "", nil
	}
	cmd := exec.CommandContext(ctx, "git", "-C", workspacePath, "hash-object", "--path="+repoRel, "--stdin")
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return 0, "", "", err
	}
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		return 0, "", "", err
	}
	n, copyErr := io.Copy(io.MultiWriter(fh, stdin), f)
	closeErr := stdin.Close()
	waitErr := cmd.Wait()
	if copyErr != nil {
		return 0, "", "", copyErr
	}
	if closeErr != nil {
		return 0, "", "", closeErr
	}
	if waitErr != nil {
		return 0, "", "", fmt.Errorf("git hash-object: %s", strings.TrimSpace(stderr.String()))
	}
	return n, fmt.Sprintf("%x", fh.Sum(nil)), strings.TrimSpace(stdout.String()), nil
}

func (p *confirmedWorkspacePin) verifyFileBytes(ctx context.Context, workspacePath, rel string, fullData []byte, rawSHA256, gotGitOID string) bool {
	if p == nil {
		return true
	}
	normRel := filepath.ToSlash(filepath.Clean(strings.TrimSpace(rel)))
	if normRel == "" || normRel == "." {
		return false
	}
	if want, ok := p.FileHashes[normRel]; ok {
		return want != "" && rawSHA256 != "" && rawSHA256 == want
	}
	// File was clean (committed in HeadSHA) at pause time: verify directly against immutable BusinessTreeSHA blob OID.
	if strings.TrimSpace(p.BusinessTreeSHA) == "" || isExcludedFromBusinessTree(normRel) {
		return false
	}
	prefix, err := gitOutput(ctx, workspacePath, "rev-parse", "--show-prefix")
	if err != nil {
		return false
	}
	repoRel := strings.TrimSuffix(prefix, "\n") + normRel
	mode, objType, wantOID, found, err := gitTreeEntry(ctx, workspacePath, p.BusinessTreeSHA, repoRel)
	if err != nil || !found || objType != "blob" || (mode != "100644" && mode != "100755") {
		return false
	}
	if gotGitOID != "" {
		return gotGitOID == wantOID
	}
	if fullData != nil {
		oid, err := gitBlobOIDForBytes(ctx, workspacePath, repoRel, fullData)
		return err == nil && oid == wantOID
	}
	return false
}

func (p *confirmedWorkspacePin) verifyDeletedPath(ctx context.Context, workspacePath, rel string) bool {
	if p == nil {
		return true
	}
	normRel := filepath.ToSlash(filepath.Clean(strings.TrimSpace(rel)))
	if normRel == "" || normRel == "." {
		return false
	}
	if want, ok := p.FileHashes[normRel]; ok {
		return want == "deleted"
	}
	if strings.TrimSpace(p.BusinessTreeSHA) == "" || isExcludedFromBusinessTree(normRel) {
		return false
	}
	prefix, err := gitOutput(ctx, workspacePath, "rev-parse", "--show-prefix")
	if err != nil {
		return false
	}
	repoRel := strings.TrimSuffix(prefix, "\n") + normRel
	_, err = gitOutput(ctx, workspacePath, "rev-parse", "--verify", p.BusinessTreeSHA+":"+repoRel)
	return err != nil
}

func computeWorkspaceDigest(ctx context.Context, workspacePath string) (string, error) {
	snap, err := captureWorkspaceSnapshot(ctx, workspacePath)
	if err != nil {
		return "", err
	}
	return snap.Digest, nil
}

func captureWorkspaceSnapshot(ctx context.Context, workspacePath string) (workspaceSnapshot, error) {
	var snap workspaceSnapshot
	if strings.TrimSpace(workspacePath) == "" {
		return snap, errors.New("empty workspace path")
	}
	treeSHA, err := ComputeBusinessTreeSHA(ctx, workspacePath)
	if err != nil || strings.TrimSpace(treeSHA) == "" {
		return snap, fmt.Errorf("failed to compute business tree SHA: %w", err)
	}
	prefix, err := gitOutput(ctx, workspacePath, "rev-parse", "--show-prefix")
	if err != nil {
		return snap, fmt.Errorf("failed to resolve repo prefix: %w", err)
	}
	prefix = strings.TrimSuffix(prefix, "\n")
	head, changes := workspaceStatus(ctx, workspacePath)
	if changes == nil {
		return snap, errors.New("failed to inspect workspace status")
	}
	branch, _ := gitOutput(ctx, workspacePath, "rev-parse", "--abbrev-ref", "HEAD")
	stagedRaw, _ := gitOutput(ctx, workspacePath, "--no-optional-locks", "diff", "--cached", "--raw", "--no-abbrev", "--", ".")
	respectsFileMode := true
	if fm, fmErr := gitOutput(ctx, workspacePath, "config", "--bool", "core.filemode"); fmErr == nil && strings.EqualFold(strings.TrimSpace(fm), "false") {
		respectsFileMode = false
	}
	h := sha256.New()
	fmt.Fprintf(h, "head:%s\nbranch:%s\ntree:%s\nstaged:%s\n", head, strings.TrimSpace(branch), treeSHA, stagedRaw)
	paths := make([]string, 0, len(changes))
	for p := range changes {
		paths = append(paths, p)
	}
	slices.Sort(paths)
	changedFiles := make([]string, 0, len(paths))
	fileHashes := make(map[string]string, len(paths))
	for _, p := range paths {
		status := changes[p]
		changedFiles = append(changedFiles, strings.TrimSpace(status)+" "+p)
		full := filepath.Join(workspacePath, filepath.FromSlash(p))
		repoRel := prefix + p
		excluded := isExcludedFromBusinessTree(p)
		if beforeSnapshotFileReadHook != nil {
			beforeSnapshotFileReadHook(p)
		}
		info, statErr := os.Lstat(full)
		if statErr != nil {
			if afterSnapshotFileReadHook != nil {
				afterSnapshotFileReadHook(p)
			}
			if os.IsNotExist(statErr) {
				if !excluded {
					_, _, _, found, tErr := gitTreeEntry(ctx, workspacePath, treeSHA, repoRel)
					if tErr != nil || found {
						return snap, errors.New("concurrent workspace modification detected during snapshot capture (deleted file still in tree)")
					}
				}
				fileHashes[p] = "deleted"
				fmt.Fprintf(h, "file:%s\x00%s\x00missing\n", p, status)
				continue
			}
			return snap, statErr
		}
		if info.Mode()&os.ModeSymlink != 0 {
			target, rlErr := os.Readlink(full)
			if afterSnapshotFileReadHook != nil {
				afterSnapshotFileReadHook(p)
			}
			if rlErr != nil {
				return snap, rlErr
			}
			if !excluded {
				mode, objType, wantOID, found, tErr := gitTreeEntry(ctx, workspacePath, treeSHA, repoRel)
				if tErr != nil || !found || mode != "120000" || objType != "blob" {
					return snap, errors.New("concurrent workspace modification detected during snapshot capture (symlink mode mismatch)")
				}
				gotOID, oidErr := gitBlobOIDForBytes(ctx, workspacePath, "", []byte(target))
				if oidErr != nil || gotOID != wantOID {
					return snap, errors.New("concurrent workspace modification detected during snapshot capture (symlink target mismatch)")
				}
			}
			fileHashes[p] = "link:" + target
			fmt.Fprintf(h, "link:%s\x00%s\x00%s\n", p, status, target)
			continue
		}
		if !info.Mode().IsRegular() {
			if afterSnapshotFileReadHook != nil {
				afterSnapshotFileReadHook(p)
			}
			if !excluded {
				mode, objType, wantOID, found, tErr := gitTreeEntry(ctx, workspacePath, treeSHA, repoRel)
				if tErr != nil || !found || mode != "160000" || objType != "commit" {
					return snap, errors.New("concurrent workspace modification detected during snapshot capture (unsupported non-regular entry)")
				}
				fileHashes[p] = "gitlink:" + wantOID
				fmt.Fprintf(h, "gitlink:%s\x00%s\x00%s\n", p, status, wantOID)
				continue
			}
			fileHashes[p] = fmt.Sprintf("mode:%o", info.Mode())
			fmt.Fprintf(h, "mode:%s\x00%s\x00%o\n", p, status, info.Mode())
			continue
		}
		// Single-pass read: compute raw SHA-256 and Git blob OID from the exact same byte stream
		// so treeSHA and fileHashes can NEVER split even under A->B->A writes.
		n, fileSHA, gotOID, readErr := hashFileSinglePass(ctx, workspacePath, repoRel, full, !excluded)
		if afterSnapshotFileReadHook != nil {
			afterSnapshotFileReadHook(p)
		}
		if readErr != nil {
			return snap, readErr
		}
		execMode := "100644"
		if info.Mode()&0111 != 0 {
			execMode = "100755"
		}
		if !excluded {
			mode, objType, wantOID, found, tErr := gitTreeEntry(ctx, workspacePath, treeSHA, repoRel)
			if tErr != nil || !found || objType != "blob" || (mode != "100644" && mode != "100755") {
				return snap, errors.New("concurrent workspace modification detected during snapshot capture (regular file tree entry mismatch)")
			}
			if respectsFileMode && mode != execMode {
				return snap, errors.New("concurrent workspace modification detected during snapshot capture (file mode mismatch)")
			}
			if gotOID != wantOID {
				return snap, errors.New("concurrent workspace modification detected during snapshot capture (blob OID mismatch)")
			}
		}
		fileHashes[p] = fileSHA
		fmt.Fprintf(h, "file:%s\x00%s\x00%s\x00%d\x00%s\n", p, status, execMode, n, fileSHA)
	}
	if head != "" {
		if head2, hErr := gitOutput(ctx, workspacePath, "rev-parse", "--verify", "HEAD"); hErr != nil || strings.TrimSpace(head2) != head {
			return snap, errors.New("concurrent HEAD change detected during snapshot capture")
		}
	}
	snap.Digest = fmt.Sprintf("%x", h.Sum(nil))
	snap.HeadSHA = head
	snap.BusinessTreeSHA = treeSHA
	snap.ChangedFiles = changedFiles
	snap.FileHashes = fileHashes
	return snap, nil
}

func evaluateAutoReview(review string) error {
	trimmed := strings.TrimSpace(review)
	if trimmed == "" {
		return errAutoReviewNoChanges
	}
	if requiresDecision.MatchString(trimmed) {
		return errLoopDecision
	}
	if reviewFinding.MatchString(trimmed) {
		return errors.New("自动审查发现待修复项")
	}
	if reviewNoChangesToReview.MatchString(trimmed) {
		return errAutoReviewNoChanges
	}
	if reviewUncertaintyOrCaveat.MatchString(trimmed) || hasUnnegatedReviewRisk(trimmed) {
		return errAutoReviewRiskOrUncertain
	}
	if !reviewPass.MatchString(trimmed) {
		return errAutoReviewAmbiguous
	}
	return nil
}

func verifyLoop(ctx context.Context, s CollabLoopState) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 180*time.Second)
	defer cancel()
	if strings.TrimSpace(s.VerifyCmd) != "" {
		return loopCommand(ctx, s.WorkspacePath, "sh", "-c", s.VerifyCmd)
	}
	if canVerifyAsCleanTextOnlyDelivery(ctx, s) {
		return "只读/咨询文字报告已核验（工作区无改动）", nil
	}
	review, err := runAstraReview(ctx, s.WorkspacePath, "review", "--uncommitted")
	if err != nil {
		return "", err
	}
	if err := evaluateAutoReview(review); err != nil {
		return review, err
	}
	return review, nil
}

func (l *CollabLoops) dispatch(ctx context.Context, s CollabLoopState) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	deviceID, deviceName := s.DeviceID, ""
	if l.svc != nil {
		id, name := l.svc.DeviceIdentity()
		if deviceID == "" {
			deviceID = id
		}
		deviceName = name
	}
	data := map[string]any{
		"topicId":          s.TopicID,
		"requestId":        fmt.Sprintf("%s-%d", s.LeaseID, s.Attempt),
		"instanceId":       s.ID,
		"leaseId":          s.LeaseID,
		"round":            s.Round,
		"targetDevice":     deviceID,
		"targetDeviceName": deviceName,
		"threadId":         s.ThreadID,
		"builderModel":     s.Tool,
		"contextVersion":   s.ContextVersion,
		"status":           "running",
		"verdict":          "running",
	}
	api := l.svc.API()
	err := api.postJSON(ctx, "/api/collab/rstack-dispatch", data, nil)
	var status *HTTPStatusError
	if errors.As(err, &status) && status.StatusCode == 404 {
		_, err = api.RecordCollabDispatchRun(ctx, data)
	}
	if err != nil {
		log.Printf("collab loop %s dispatch: %v", s.ID, err)
	}
}

func (l *CollabLoops) enqueueStatusEvent(ctx context.Context, s CollabLoopState, status, eventID string) {
	if l.svc == nil || l.svc.Outbox == nil {
		return
	}
	devID, devName := l.svc.DeviceIdentity()
	if s.DeviceID != "" {
		devID = s.DeviceID
	}
	summary := ""
	if status == "cancelled" {
		summary = fmt.Sprintf("已在设备 %s 取消第 %d 轮任务；如需继续请重新开始。", firstNonEmptyStr(devName, devID, "本机"), max(s.Round, 1))
	}
	payload, _ := json.Marshal(map[string]any{
		"eventId":        eventID,
		"kind":           "status",
		"deviceId":       devID,
		"deviceName":     devName,
		"runId":          s.ID,
		"leaseId":        s.LeaseID,
		"round":          s.Round,
		"attempt":        s.Attempt,
		"tool":           s.Tool,
		"source":         "loop",
		"status":         status,
		"reason":         s.WaitReason,
		"summary":        summary,
		"contextVersion": s.ContextVersion,
		"error":          s.LastError,
	})
	_ = l.svc.Outbox.Enqueue(OutboxEvent{
		ID:       eventID,
		TopicID:  s.TopicID,
		Endpoint: collabAPIPath(s.TopicID) + "/loop-events",
		Payload:  payload,
	})
	l.svc.Outbox.Flush(ctx)
}

func (l *CollabLoops) report(ctx context.Context, s CollabLoopState, lease string) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if lease == "" {
		lease = s.LeaseID
	}
	e := domain.CollabEntry{
		Kind:         "ai_session",
		AuthorKind:   "ai",
		AgentName:    s.Tool,
		Summary:      fmt.Sprintf("第 %d 轮（第 %d 次尝试）验证通过", max(1, s.Round), max(1, s.Attempt)),
		BodyMarkdown: "验证已通过，详细证据已同步至交付单。",
	}
	if s.VerifyCmd == "" && strings.TrimSpace(s.LastEvidence) != "" {
		e.BodyMarkdown = CleanTerminalText([]byte(s.LastEvidence))
	}
	if s.Status == "env_blocked" {
		e.Kind = "orchestrator_note"
		e.AuthorKind = "system"
		e.Summary = firstNonEmptyStr(s.LastError, "执行环境受阻，待设备负责人检查后继续")
		e.BodyMarkdown = e.Summary
		if strings.TrimSpace(s.DiagnosticSnippet) != "" {
			e.BodyMarkdown += "\n\n```\n" + s.DiagnosticSnippet + "\n```"
		}
	} else if s.LastError != "" {
		e.Kind = "orchestrator_note"
		e.AuthorKind = "system"
		e.Summary = fmt.Sprintf("第 %d 轮（第 %d 次尝试）执行未通过", max(1, s.Round), max(1, s.Attempt))
		e.BodyMarkdown = firstNonEmptyStr(clipDiagnosticSnippet(s.LastError), e.Summary)
	}
	if s.HumanQuestion != "" {
		e.Kind = "comment"
		e.Stance = "question"
		e.Summary = s.HumanQuestion
		e.BodyMarkdown = s.HumanQuestion
	}
	if l.svc != nil && l.svc.Outbox != nil && (s.HumanQuestion != "" || s.Status == "failed" || s.Status == "env_blocked") {
		devID, devName := l.svc.DeviceIdentity()
		if s.DeviceID != "" {
			devID = s.DeviceID
		}
		leaseKey := lease
		if leaseKey == "" {
			leaseKey = s.UpdatedAt.Format("20060102T150405.000Z")
		}
		eventID := fmt.Sprintf("loop:%s:report:%s:%d", s.ID, leaseKey, s.Attempt)
		kind := "status"
		qid := ""
		if s.Status == "env_blocked" {
			kind = "env_blocked"
			eventID = fmt.Sprintf("loop:%s:env:%s:%d", s.ID, leaseKey, s.StateVersion)
		} else if s.HumanQuestion != "" {
			kind = "question"
			qid = s.QuestionID
			if qid == "" {
				qid = fmt.Sprintf("q_%s_%s_%d", s.ID, leaseKey, s.Attempt)
			}
		}
		evBody := map[string]any{
			"eventId":        eventID,
			"kind":           kind,
			"stance":         e.Stance,
			"deviceId":       devID,
			"deviceName":     devName,
			"runId":          s.ID,
			"leaseId":        lease,
			"round":          s.Round,
			"attempt":        s.Attempt,
			"tool":           s.Tool,
			"source":         "loop",
			"status":         s.Status,
			"executionStage": s.ExecutionStage,
			"failureKind":    s.FailureKind,
			"errorClass":     s.ErrorClass,
			"diagnostic":     s.DiagnosticSnippet,
			"modelInvoked":        s.ModelInvoked,
			"contextVersion":      func() int { if s.WaitReason == "auto_review_ambiguous" && s.PausedContextVersion > 0 { return s.PausedContextVersion }; return s.ContextVersion }(),
			"decisionRevision":    func() int { if s.WaitReason == "auto_review_ambiguous" && s.PausedHasDecisionRevision { return s.PausedDecisionRevision }; return s.DecisionRevision }(),
			"hasDecisionRevision": s.HasDecisionRevision || (s.WaitReason == "auto_review_ambiguous" && s.PausedHasDecisionRevision),
			"summary":             e.Summary,
			"detail":              e.BodyMarkdown,
			"error":               s.LastError,
			"reason":              s.WaitReason,
			"workspaceDigest":     s.PausedWorkspaceDigest,
			"businessTreeSha":     s.PausedBusinessTreeSHA,
			"changedFiles":        s.PausedChangedFiles,
			"questionId":          qid,
			"question":            s.HumanQuestion,
		}
		raw, _ := json.Marshal(evBody)
		fb, _ := json.Marshal(e)
		_ = l.svc.Outbox.Enqueue(OutboxEvent{
			ID:           eventID,
			TopicID:      s.TopicID,
			Endpoint:     collabAPIPath(s.TopicID) + "/loop-events",
			Payload:      raw,
			FallbackPath: collabAPIPath(s.TopicID) + "/entries",
			FallbackBody: fb,
		})
		l.svc.Outbox.Flush(ctx)
		return
	}
	if s.Status == "queued" {
		return
	}
	if _, err := l.svc.API().CreateCollabEntry(ctx, s.TopicID, e); err != nil {
		log.Printf("collab loop %s receipt: %v", s.ID, err)
	}
}

func checkLoopDeliverables(s CollabLoopState, files []OutcomeFile, commitChanged, isRealRun bool) ([]OutcomeFile, []string, string, error) {
	out, missing, _, _, kind, err := checkLoopDeliverablesWithContract(s, files, commitChanged, isRealRun)
	return out, missing, kind, err
}

func loopGoalAndContract(s CollabLoopState, isRealRun bool) (string, domain.DeliverableContract) {
	goalText := strings.TrimSpace(s.BaseGoalPrompt)
	if goalText == "" {
		goalText = stripBakedRulesSection(s.GoalPrompt)
	}
	if title := strings.TrimSpace(s.TopicTitle); title != "" && !strings.Contains(goalText, title) {
		if goalText != "" {
			goalText = title + "\n" + goalText
		} else {
			goalText = title
		}
	}
	contract := domain.DeliverableContract{
		ExpectedFiles:  s.ExpectedFiles,
		OnlyExts:       s.OnlyExts,
		ForbiddenFiles: s.ForbiddenFiles,
		ForbiddenExts:  s.ForbiddenExts,
	}
	if !s.HasExpectedFiles && isRealRun {
		d := domain.ParseDeliverableDirective(goalText, nil)
		contract = domain.ApplyDeliverableContract(domain.DeliverableContract{}, d, "goal", s.ContextVersion)
	}
	return goalText, contract.Normalize()
}

func canVerifyAsCleanTextOnlyDelivery(ctx context.Context, s CollabLoopState) bool {
	if strings.TrimSpace(s.VerifyCmd) != "" {
		return false
	}
	goalText, contract := loopGoalAndContract(s, true)
	if contract.RequiresArtifactFiles() || !domain.IsTextOnlyDeliveryGoal(goalText, contract.ExpectedFiles) {
		return false
	}
	if !domain.HasSubstantiveTextAnswer(s.ExecutionOutput) {
		return false
	}
	if strings.TrimSpace(s.WorkspacePath) == "" {
		return true
	}
	if s.baseline != nil {
		files := DiffWorkspaceSinceBaseline(s.WorkspacePath, s.baseline)
		for _, f := range files {
			if f.Change != "deleted" && strings.TrimSpace(f.Path) != "" {
				return false
			}
		}
		if baseHead := strings.TrimSpace(s.baseline.Head); baseHead != "" {
			if outHead, hErr := gitOutput(ctx, s.WorkspacePath, "rev-parse", "--verify", "HEAD"); hErr == nil {
				if curHead := strings.TrimSpace(outHead); curHead != "" && curHead != baseHead {
					return false
				}
			}
		}
		return true
	}
	_, changes := workspaceStatus(ctx, s.WorkspacePath)
	return len(changes) == 0
}

func checkLoopDeliverablesWithContract(s CollabLoopState, files []OutcomeFile, commitChanged, isRealRun bool) ([]OutcomeFile, []string, []string, []string, string, error) {
	goalText, contract := loopGoalAndContract(s, isRealRun)
	expected := contract.ExpectedFiles
	actualPaths := make([]string, 0, len(files))
	hasRealFile := false
	for _, f := range files {
		if f.Change == "deleted" || strings.TrimSpace(f.Path) == "" {
			continue
		}
		hasRealFile = true
		actualPaths = append(actualPaths, f.Path)
	}
	noChanges := domain.LooksLikeNoChangesOutput(s.ExecutionOutput)
	var missing []string
	for _, ef := range expected {
		norm := domain.NormalizeDeliverablePath(ef)
		if norm == "" {
			continue
		}
		matchedPath, ok := domain.FindMatchingDeliverablePath(norm, actualPaths)
		checkRel := norm
		if ok && matchedPath != "" {
			checkRel = matchedPath
		}
		full := filepath.Join(s.WorkspacePath, filepath.FromSlash(checkRel))
		info, statErr := os.Stat(full)
		existsNonEmpty := statErr == nil && info.Mode().IsRegular() && info.Size() > 0
		if ok && existsNonEmpty {
			continue
		}
		// Allow reusing an already-existing verified file only when the verify command ran or commit changed and agent didn't claim no-changes.
		if !ok && existsNonEmpty && !noChanges && (strings.TrimSpace(s.VerifyCmd) != "" || commitChanged) {
			files = append(files, OutcomeFile{Path: norm, Change: "reused", Evidence: "reused verified existing file"})
			hasRealFile = true
			continue
		}
		missing = append(missing, norm)
	}
	if contract.HasConstraints() {
		dFiles := make([]domain.DeliverableFile, 0, len(files))
		for _, f := range files {
			dFiles = append(dFiles, domain.DeliverableFile{Path: f.Path, Change: f.Change})
		}
		cMissing, violating, issues := domain.ValidateDeliverables(contract, dFiles, nil)
		for _, mf := range cMissing {
			if !slices.Contains(missing, mf) {
				missing = append(missing, mf)
			}
		}
		if len(missing) > 0 || len(violating) > 0 || len(issues) > 0 {
			allIssues := slices.Clone(issues)
			if len(missing) > 0 && len(cMissing) == 0 {
				allIssues = append([]string{"未生成或文件为空（" + strings.Join(missing, "、") + "）"}, allIssues...)
			}
			msg := strings.Join(allIssues, "；")
			if len(missing) > 0 && len(violating) == 0 && len(allIssues) <= 1 {
				if !hasRealFile && !commitChanged {
					msg = fmt.Sprintf("未生成要求的文件：%s", strings.Join(missing, "、"))
				} else {
					msg = fmt.Sprintf("未生成或文件为空：%s", strings.Join(missing, "、"))
				}
			}
			return files, missing, violating, allIssues, "artifact", errors.New(msg)
		}
	}
	if !hasRealFile && !commitChanged {
		if !contract.RequiresArtifactFiles() && domain.IsTextOnlyDeliveryGoal(goalText, expected) {
			if domain.HasSubstantiveTextAnswer(s.ExecutionOutput) {
				return files, nil, nil, nil, "text_answer", nil
			}
			return files, nil, nil, nil, "artifact", errors.New("只读/咨询任务未返回有效文字结果，无法作为有效交付")
		}
		if isRealRun {
			if noChanges {
				return files, nil, nil, nil, "artifact", errors.New("本轮执行未产生任何文件改动或新提交（工具返回无变更）")
			}
			if strings.TrimSpace(s.VerifyCmd) == "" {
				return files, nil, nil, nil, "artifact", errors.New("本轮执行未产生任何文件改动或新提交，无法作为有效交付")
			}
		} else if noChanges {
			return files, nil, nil, nil, "artifact", errors.New("本轮执行未产生任何文件改动或新提交（工具返回无变更）")
		}
	}
	return files, nil, nil, nil, "artifact", nil
}

type preparedLoopReceipt struct {
	eventID     string
	summary     string
	detail      string
	commitRef   string
	check       string
	hasOutbox   bool
	outboxEvent OutboxEvent
	outcome     TaskOutcome
	lease       string
}

func (l *CollabLoops) receipt(ctx context.Context, s CollabLoopState, files []OutcomeFile, lease, baseHead string, commitChanged bool) {
	prep, err := l.prepareReceipt(ctx, s, files, lease, baseHead, commitChanged, nil)
	if err != nil {
		log.Printf("collab loop %s prepare receipt: %v", s.ID, err)
		return
	}
	l.emitPreparedReceipt(ctx, s, prep, nil)
}

func (l *CollabLoops) prepareReceipt(ctx context.Context, s CollabLoopState, files []OutcomeFile, lease, baseHead string, commitChanged bool, pin *confirmedWorkspacePin) (preparedLoopReceipt, error) {
	summary := fmt.Sprintf("第 %d 轮（第 %d 次尝试）验证通过", max(1, s.Round), max(1, s.Attempt))
	if s.ExecutionOutput != "" || len(files) > 0 {
		summary = outcomeSummary(s.ExecutionOutput, files)
	}
	detail := fmt.Sprintf("\n\n第 %d 轮（第 %d 次尝试）验证通过", max(1, s.Round), max(1, s.Attempt))
	if s.ExecutionOutput != summary {
		detail = s.ExecutionOutput + detail
	}
	if evidence := CleanTerminalText([]byte(s.LastEvidence)); evidence != "" {
		detail += "\n" + evidence
	}
	check := "自动审查"
	if strings.TrimSpace(s.VerifyCmd) != "" {
		check = "验证命令"
	} else if s.DeliveryKind == "text_answer" {
		check = "文字答复"
	} else if s.ReviewConfirmSource == "human_confirmed_ambiguous_review" {
		check = "人工复核确认"
	}
	eventID := "loop:" + lease + ":verified"
	prep := preparedLoopReceipt{
		eventID: eventID,
		summary: summary,
		detail:  strings.TrimSpace(detail),
		check:   check,
		lease:   lease,
		outcome: TaskOutcome{TopicID: s.TopicID, RunID: s.ID, EventID: eventID, Source: "loop", Status: "review", Summary: summary, Files: files, Checks: []OutcomeCheck{{Name: check, Status: "passed"}}, Question: s.HumanQuestion},
	}
	if l.svc != nil && l.svc.Outbox != nil {
		devID, devName := l.svc.DeviceIdentity()
		if s.DeviceID != "" {
			devID = s.DeviceID
		}
		// Never report an unchanged baseline HEAD as a newly produced commit artifact.
		commitRef := ""
		baseShort := baseHead
		if len(baseShort) > 8 {
			baseShort = baseShort[:8]
		}
		if commitChanged {
			if out, err := gitOutput(ctx, s.WorkspacePath, "rev-parse", "--short", "HEAD"); err == nil {
				commitRef = strings.TrimSpace(out)
			}
		} else if baseHead == "" && len(files) > 0 {
			if out, err := gitOutput(ctx, s.WorkspacePath, "rev-parse", "--short", "HEAD"); err == nil {
				commitRef = strings.TrimSpace(out)
			}
		}
		appliedRules := s.RuleRefs
		if appliedRules == nil && s.HasRules {
			appliedRules = []domain.CollabRuleRef{}
		}
		liveBranch := ""
		liveOrigin := ""
		liveHead := ""
		var liveAncestors []string
		hasGitMeta := s.ExpectedGitCommonDir != "" || s.WorktreeID != "" || s.ExpectedBranch != "" || s.ExpectedRepoOrigin != "" || s.RepositoryID != ""
		if !hasGitMeta && s.WorkspacePath != "" {
			if _, statErr := os.Stat(filepath.Join(s.WorkspacePath, ".git")); statErr == nil {
				hasGitMeta = true
			}
		}
		if hasGitMeta {
			if out, bErr := gitOutput(ctx, s.WorkspacePath, "rev-parse", "--abbrev-ref", "HEAD"); bErr == nil {
				liveBranch = strings.TrimSpace(out)
			}
			if out, hErr := gitOutput(ctx, s.WorkspacePath, "rev-parse", "HEAD"); hErr == nil {
				liveHead = strings.TrimSpace(out)
			}
			if pin != nil && strings.TrimSpace(pin.HeadSHA) != "" && liveHead != strings.TrimSpace(pin.HeadSHA) {
				return preparedLoopReceipt{}, errConfirmWorkspaceDrifted
			}
			if out, aErr := gitOutput(ctx, s.WorkspacePath, "rev-list", "--max-count=128", "HEAD"); aErr == nil {
				for _, ln := range strings.Split(out, "\n") {
					if sha := strings.TrimSpace(ln); sha != "" {
						liveAncestors = append(liveAncestors, sha)
					}
				}
			}
			liveOrigin = redactCloneURL(actualRepoOrigin(ctx, s.WorkspacePath))
		}
		artRep, artErr := l.buildUploadedArtifactsReportWithPin(ctx, s, files, lease, baseHead, liveHead, liveBranch, pin)
		if artErr != nil {
			return preparedLoopReceipt{}, artErr
		}
		headPublishedOnRemote := artRep.OmittedPublishedOnRemote
		publishedRef := artRep.PublishedRef
		if hasGitMeta && liveHead != "" && publishedRef == "" && !headPublishedOnRemote && artRep.IncompleteReason != "unpushed_commit" {
			headPublishedOnRemote, publishedRef = verifyCommitPublishedOnRemote(ctx, s.WorkspacePath, s.ExpectedRepoOrigin, liveBranch, liveHead)
		}
		evBody := map[string]any{
			"eventId":                       eventID,
			"kind":                          "outcome",
			"deviceId":                      devID,
			"deviceName":                    devName,
			"runId":                         s.ID,
			"leaseId":                       lease,
			"round":                         s.Round,
			"attempt":                       s.Attempt,
			"tool":                          s.Tool,
			"threadId":                      s.ThreadID,
			"source":                        "loop",
			"status":                        "review",
			"repositoryId":                  s.RepositoryID,
			"repoOrigin":                    liveOrigin,
			"worktreeId":                    s.WorktreeID,
			"branch":                        liveBranch,
			"expectedBranch":                s.ExpectedBranch,
			"headCommit":                    liveHead,
			"headPublishedOnRemote":         headPublishedOnRemote,
			"publishedRef":                  publishedRef,
			"ancestorCommits":               liveAncestors,
			"contextVersion":                s.ContextVersion,
			"decisionRevision":              s.DecisionRevision,
			"hasDecisionRevision":           s.HasDecisionRevision,
			"baselineCommit":                baseShort,
			"commitChanged":                 commitChanged,
			"commitOrRef":                   commitRef,
			"deliveryKind":                  s.DeliveryKind,
			"missingFiles":                  s.MissingFiles,
			"violatingFiles":                s.ViolatingFiles,
			"deliverableIssues":             s.DeliverableIssues,
			"targetEnv":                     domain.DeliveryEnvLocalSample,
			"summary":                       summary,
			"detail":                        strings.TrimSpace(detail),
			"requireHumanAcceptance":        s.RequireHumanAcceptance,
			"question":                      s.HumanQuestion,
			"questionId":                    func() string { if s.HumanQuestion != "" { return fmt.Sprintf("q_%s_accept", lease) }; return "" }(),
			"reason":                        s.WaitReason,
			"stance":                        func() string { if s.HumanQuestion != "" { return "question" }; return "" }(),
			"files":                         artRep.Artifacts,
			"artifactProofChecked":          true,
			"omittedFilesCommittedInHead":   artRep.OmittedCommittedInHead,
			"omittedFilesPublishedOnRemote": artRep.OmittedPublishedOnRemote,
			"artifactCompletenessReason":    artRep.IncompleteReason,
			"unretrievableArtifacts":        artRep.Unretrievable,
			"patchBaseCommit":               artRep.PatchBaseCommit,
			"patchBasePublishedOnRemote":    artRep.PatchBasePublishedOnRemote,
			"patchBasePublishedRef":         artRep.PatchBasePublishedRef,
			"patchSelfContainedPaths":       artRep.PatchSelfContainedPaths,
			"patchDeltaPaths":               artRep.PatchDeltaPaths,
			"checks":                        []domain.DeliveryCheck{{Name: check, Status: "passed"}},
			"appliedRules":                  appliedRules,
		}
		raw, _ := json.Marshal(evBody)
		oMeta, _ := json.Marshal(prep.outcome)
		fb, _ := json.Marshal(domain.CollabEntry{Kind: "fix_receipt", AuthorKind: "ai", AgentName: s.Tool, CommitSHA: commitRef, Summary: summary, BodyMarkdown: strings.TrimSpace(detail), MetaJSON: string(oMeta)})
		prep.commitRef = commitRef
		prep.hasOutbox = true
		prep.outboxEvent = OutboxEvent{
			ID:           eventID,
			TopicID:      s.TopicID,
			Endpoint:     collabAPIPath(s.TopicID) + "/loop-events",
			Payload:      raw,
			FallbackPath: collabAPIPath(s.TopicID) + "/entries",
			FallbackBody: fb,
		}
		return prep, nil
	}
	return prep, nil
}

func (l *CollabLoops) emitPreparedReceipt(ctx context.Context, s CollabLoopState, prep preparedLoopReceipt, pin *confirmedWorkspacePin) {
	if prep.hasOutbox && l.svc != nil && l.svc.Outbox != nil {
		_ = l.svc.Outbox.Enqueue(prep.outboxEvent)
		l.svc.Outbox.Flush(ctx)
		l.svc.autoFreezeDeliveredLoopCandidateWithPin(ctx, s, prep.eventID, prep.summary, prep.commitRef, pin)
		return
	}
	if l.svc != nil {
		l.svc.postOutcome(ctx, s.Tool, prep.outcome, prep.detail)
	}
	if s.HumanQuestion != "" {
		l.report(ctx, s, prep.lease)
	}
}

var artifactSafeCharRe = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

type uploadedArtifactsReport struct {
	Artifacts                  []domain.DeliveryArtifact
	OmittedCommittedInHead     bool
	OmittedPublishedOnRemote   bool
	PublishedRef               string
	IncompleteReason           string
	Unretrievable              []string
	PatchBaseCommit            string
	PatchBasePublishedOnRemote bool
	PatchBasePublishedRef      string
	PatchSelfContainedPaths    []string
	PatchDeltaPaths            []string
}

func (l *CollabLoops) buildUploadedArtifacts(ctx context.Context, s CollabLoopState, files []OutcomeFile, lease string) []domain.DeliveryArtifact {
	baseHead := ""
	if s.baseline != nil {
		baseHead = strings.TrimSpace(s.baseline.Head)
	}
	return l.buildUploadedArtifactsReport(ctx, s, files, lease, baseHead, "", "").Artifacts
}

func (l *CollabLoops) buildUploadedArtifactsWithBase(ctx context.Context, s CollabLoopState, files []OutcomeFile, lease, baseHead string) []domain.DeliveryArtifact {
	return l.buildUploadedArtifactsReport(ctx, s, files, lease, baseHead, "", "").Artifacts
}

func (l *CollabLoops) buildUploadedArtifactsReport(ctx context.Context, s CollabLoopState, files []OutcomeFile, lease, baseHead, liveHead, liveBranch string) uploadedArtifactsReport {
	rep, _ := l.buildUploadedArtifactsReportWithPin(ctx, s, files, lease, baseHead, liveHead, liveBranch, nil)
	return rep
}

func (l *CollabLoops) buildUploadedArtifactsReportWithPin(ctx context.Context, s CollabLoopState, files []OutcomeFile, lease, baseHead, liveHead, liveBranch string, pin *confirmedWorkspacePin) (uploadedArtifactsReport, error) {
	const (
		maxUploadedFiles    = 40
		maxUploadBytes      = 2 << 20
		maxTotalUploadBytes = 24 << 20
		maxPatchBytes       = 4 << 20
		maxPreviewBytes     = 8192
		maxPreviewLines     = 40
	)
	if baseHead == "" && s.baseline != nil {
		baseHead = strings.TrimSpace(s.baseline.Head)
	}
	artifacts := make([]domain.DeliveryArtifact, 0, len(files)+1)
	leaseTag := lease
	if len(leaseTag) > 6 {
		leaseTag = leaseTag[:6]
	}
	if leaseTag == "" {
		leaseTag = "run"
	}
	canUpload := l.svc != nil && l.svc.canContactCollabServer()
	type stagedUpload struct {
		artIndex   int
		normRel    string
		attachName string
		base       string
		data       []byte
		sizeBytes  int64
	}
	staged := make([]stagedUpload, 0, len(files))
	stagedCount := 0
	var stagedBytes int64
	omittedPaths := make([]string, 0)
	usedAttachNames := make(map[string]bool, len(files))

	repoPrefix := ""
	if pin != nil && s.WorkspacePath != "" {
		if pref, pErr := gitOutput(ctx, s.WorkspacePath, "rev-parse", "--show-prefix"); pErr == nil {
			repoPrefix = strings.TrimSuffix(pref, "\n")
		}
	}

	// Stage 1: read all artifacts locally and verify every file's actual bytes directly
	// against the immutable pause-time pin (defeats A->B->A TOCTOU BEFORE any upload).
	for _, f := range files {
		art := domain.DeliveryArtifact{Path: f.Path, Change: f.Change, Evidence: f.Evidence}
		normRel := filepath.ToSlash(filepath.Clean(strings.TrimSpace(f.Path)))
		if f.Change == "deleted" {
			if pin != nil && !pin.verifyDeletedPath(ctx, s.WorkspacePath, normRel) {
				return uploadedArtifactsReport{}, errConfirmWorkspaceDrifted
			}
			artifacts = append(artifacts, art)
			continue
		}
		if s.WorkspacePath == "" || !filepath.IsLocal(filepath.FromSlash(f.Path)) {
			if pin != nil {
				return uploadedArtifactsReport{}, errConfirmWorkspaceDrifted
			}
			artifacts = append(artifacts, art)
			continue
		}
		if pin != nil && l.beforeArtifactRead != nil {
			l.beforeArtifactRead(normRel)
		}
		if pin != nil {
			// Check os.Lstat before os.OpenInRoot so symlinks are never dereferenced as regular files.
			linfo, lErr := os.Lstat(filepath.Join(s.WorkspacePath, filepath.FromSlash(f.Path)))
			if lErr != nil {
				if l.afterArtifactRead != nil {
					l.afterArtifactRead(normRel)
				}
				return uploadedArtifactsReport{}, errConfirmWorkspaceDrifted
			}
			if linfo.Mode()&os.ModeSymlink != 0 {
				target, rlErr := os.Readlink(filepath.Join(s.WorkspacePath, filepath.FromSlash(f.Path)))
				if l.afterArtifactRead != nil {
					l.afterArtifactRead(normRel)
				}
				if rlErr != nil {
					return uploadedArtifactsReport{}, errConfirmWorkspaceDrifted
				}
				if want, ok := pin.FileHashes[normRel]; ok {
					if want != "link:"+target {
						return uploadedArtifactsReport{}, errConfirmWorkspaceDrifted
					}
				} else if !isExcludedFromBusinessTree(normRel) {
					mode, objType, wantOID, found, tErr := gitTreeEntry(ctx, s.WorkspacePath, pin.BusinessTreeSHA, repoPrefix+normRel)
					gotOID, oErr := gitBlobOIDForBytes(ctx, s.WorkspacePath, "", []byte(target))
					if tErr != nil || oErr != nil || !found || mode != "120000" || objType != "blob" || gotOID != wantOID {
						return uploadedArtifactsReport{}, errConfirmWorkspaceDrifted
					}
				} else {
					return uploadedArtifactsReport{}, errConfirmWorkspaceDrifted
				}
				artifacts = append(artifacts, art)
				continue
			}
		}
		file, err := os.OpenInRoot(s.WorkspacePath, filepath.FromSlash(f.Path))
		if err != nil {
			if pin != nil && l.afterArtifactRead != nil {
				l.afterArtifactRead(normRel)
			}
			if pin != nil {
				return uploadedArtifactsReport{}, errConfirmWorkspaceDrifted
			}
			omittedPaths = append(omittedPaths, normRel)
			artifacts = append(artifacts, art)
			continue
		}
		info, statErr := file.Stat()
		if statErr != nil || !info.Mode().IsRegular() {
			_ = file.Close()
			if pin != nil && l.afterArtifactRead != nil {
				l.afterArtifactRead(normRel)
			}
			if pin != nil {
				return uploadedArtifactsReport{}, errConfirmWorkspaceDrifted
			}
			omittedPaths = append(omittedPaths, normRel)
			artifacts = append(artifacts, art)
			continue
		}
		art.SizeBytes = info.Size()
		var data []byte
		var rawSHA256 string
		var streamedGitOID string
		if info.Size() <= maxUploadBytes {
			var readErr error
			data, readErr = io.ReadAll(io.LimitReader(file, maxUploadBytes+1))
			if pin != nil && (readErr != nil || int64(len(data)) != info.Size()) {
				_ = file.Close()
				if l.afterArtifactRead != nil {
					l.afterArtifactRead(normRel)
				}
				return uploadedArtifactsReport{}, errConfirmWorkspaceDrifted
			}
			if int64(len(data)) > maxUploadBytes {
				data = data[:maxUploadBytes]
			}
			if pin != nil {
				rawSHA256 = sha256HexBytes(data)
			}
		} else {
			fh := sha256.New()
			if pin != nil {
				// Single-pass stream for >2MiB files: compute SHA-256 and Git blob OID together
				// without a second disk read (handles both dirty files and clean committed files under filters).
				needGitOID := false
				if _, ok := pin.FileHashes[normRel]; !ok && !isExcludedFromBusinessTree(normRel) {
					needGitOID = true
				}
				var hashCmd *exec.Cmd
				var hashOut bytes.Buffer
				var hashIn io.WriteCloser
				dst := io.Writer(fh)
				if needGitOID {
					hashCmd = exec.CommandContext(ctx, "git", "-C", s.WorkspacePath, "hash-object", "--path="+repoPrefix+normRel, "--stdin")
					hashCmd.Stdout = &hashOut
					var pipeErr error
					hashIn, pipeErr = hashCmd.StdinPipe()
					if pipeErr != nil || hashCmd.Start() != nil {
						_ = file.Close()
						if l.afterArtifactRead != nil {
							l.afterArtifactRead(normRel)
						}
						return uploadedArtifactsReport{}, errConfirmWorkspaceDrifted
					}
					dst = io.MultiWriter(fh, hashIn)
				}
				previewBuf, readErr := io.ReadAll(io.TeeReader(io.LimitReader(file, maxPreviewBytes), dst))
				data = previewBuf
				_, copyErr := io.Copy(dst, file)
				if hashIn != nil {
					_ = hashIn.Close()
				}
				var waitErr error
				if hashCmd != nil {
					waitErr = hashCmd.Wait()
					streamedGitOID = strings.TrimSpace(hashOut.String())
				}
				if readErr != nil || copyErr != nil || waitErr != nil {
					_ = file.Close()
					if l.afterArtifactRead != nil {
						l.afterArtifactRead(normRel)
					}
					return uploadedArtifactsReport{}, errConfirmWorkspaceDrifted
				}
				rawSHA256 = fmt.Sprintf("%x", fh.Sum(nil))
			} else {
				data, _ = io.ReadAll(io.LimitReader(file, maxPreviewBytes))
			}
		}
		_ = file.Close()
		if pin != nil && l.afterArtifactRead != nil {
			l.afterArtifactRead(normRel)
		}

		if pin != nil {
			var fullDataForPin []byte
			if info.Size() <= maxUploadBytes {
				fullDataForPin = data
			}
			if !pin.verifyFileBytes(ctx, s.WorkspacePath, normRel, fullDataForPin, rawSHA256, streamedGitOID) {
				return uploadedArtifactsReport{}, errConfirmWorkspaceDrifted
			}
		}

		// Build a bounded inline diff/text preview (redacted via CleanTerminalText).
		if f.Change == "modified" {
			if pin != nil {
				// Derive diff preview strictly from immutable Git objects (baseRef vs PausedBusinessTreeSHA),
				// never from the mutable working tree.
				diffBase := firstNonEmptyStr(strings.TrimSpace(baseHead), strings.TrimSpace(pin.HeadSHA))
				if diffBase != "" && strings.TrimSpace(pin.BusinessTreeSHA) != "" {
					if diffOut, dErr := gitOutput(ctx, s.WorkspacePath, "diff", "--no-color", diffBase, pin.BusinessTreeSHA, "--", repoPrefix+normRel); dErr == nil && strings.TrimSpace(diffOut) != "" {
						art.Preview = clipArtifactPreview(CleanTerminalText([]byte(diffOut)), maxPreviewLines, 3000)
					}
				}
			} else {
				if diffOut, dErr := gitOutput(ctx, s.WorkspacePath, "diff", "--no-color", "--", f.Path); dErr == nil && strings.TrimSpace(diffOut) != "" {
					art.Preview = clipArtifactPreview(CleanTerminalText([]byte(diffOut)), maxPreviewLines, 3000)
				}
			}
		}
		if art.Preview == "" && len(data) > 0 && utf8.Valid(data[:min(len(data), maxPreviewBytes)]) && !strings.ContainsRune(string(data[:min(len(data), 512)]), '\x00') {
			sample := data
			if len(sample) > maxPreviewBytes {
				sample = sample[:maxPreviewBytes]
			}
			art.Preview = clipArtifactPreview(CleanTerminalText(sample), maxPreviewLines, 3000)
		}

		artIdx := len(artifacts)
		artifacts = append(artifacts, art)
		if canUpload && stagedCount < maxUploadedFiles && info.Size() <= maxUploadBytes && stagedBytes+info.Size() <= maxTotalUploadBytes && len(data) == int(info.Size()) {
			rawBase := filepath.Base(normRel)
			ext := filepath.Ext(rawBase)
			stem := strings.Trim(artifactSafeCharRe.ReplaceAllString(strings.TrimSuffix(rawBase, ext), "_"), "_.")
			if stem == "" {
				stem = "artifact"
			}
			safeExt := artifactSafeCharRe.ReplaceAllString(ext, "")
			if safeExt == "" || safeExt == "." {
				safeExt = ".bin"
			}
			dirPart := filepath.ToSlash(filepath.Dir(normRel))
			dirPrefix := ""
			if dirPart != "" && dirPart != "." && dirPart != "/" {
				dirPrefix = strings.Trim(artifactSafeCharRe.ReplaceAllString(strings.ReplaceAll(dirPart, "/", "_"), "_"), "_.")
				if len(dirPrefix) > 48 {
					dirPrefix = dirPrefix[len(dirPrefix)-48:]
				}
			}
			base := stem + safeExt
			attachName := fmt.Sprintf("r%d-%s-%s", max(1, s.Round), leaseTag, base)
			if dirPrefix != "" {
				attachName = fmt.Sprintf("r%d-%s-%s__%s", max(1, s.Round), leaseTag, dirPrefix, base)
			}
			if usedAttachNames[attachName] || len(attachName) > 180 {
				pathHash := sha256.Sum256([]byte(normRel))
				attachName = fmt.Sprintf("r%d-%s-%x-%s", max(1, s.Round), leaseTag, pathHash[:4], base)
			}
			usedAttachNames[attachName] = true
			staged = append(staged, stagedUpload{
				artIndex:   artIdx,
				normRel:    normRel,
				attachName: attachName,
				base:       base,
				data:       data,
				sizeBytes:  info.Size(),
			})
			stagedCount++
			stagedBytes += info.Size()
		} else if canUpload {
			omittedPaths = append(omittedPaths, normRel)
		}
	}

	var stagedPatchBytes []byte
	if canUpload && len(omittedPaths) > 0 && s.WorkspacePath != "" {
		patchBytes, verified := buildVerifiedUnifiedDeliveryPatchWithPin(ctx, s.WorkspacePath, baseHead, files, maxPatchBytes, pin)
		if pin != nil && !verified {
			return uploadedArtifactsReport{}, errConfirmWorkspaceDrifted
		}
		if len(patchBytes) > 0 && verified {
			stagedPatchBytes = patchBytes
		}
	}

	// Pre-upload TOCTOU gate: verify workspace still matches pin BEFORE any remote /sources upload.
	if pin != nil {
		if l.beforeConfirmUpload != nil {
			l.beforeConfirmUpload()
		}
		liveSnap, snapErr := captureWorkspaceSnapshot(ctx, s.WorkspacePath)
		if snapErr != nil || !pin.matchesSnapshot(liveSnap) {
			return uploadedArtifactsReport{}, errConfirmWorkspaceDrifted
		}
	}

	// Stage 2: upload ONLY the already-verified in-memory bytes (never re-read mutable disk).
	for _, st := range staged {
		upCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
		src, upErr := l.svc.API().UploadCollabSourceJSON(upCtx, s.TopicID, map[string]any{
			"fileName":      st.attachName,
			"contentBase64": base64.StdEncoding.EncodeToString(st.data),
			"caption":       "artifact:" + st.normRel + ":" + leaseTag,
			"uploadedBy":    s.Tool,
		})
		cancel()
		if upErr != nil {
			var httpErr *HTTPStatusError
			if errors.As(upErr, &httpErr) && httpErr.StatusCode == http.StatusConflict {
				pathHash := sha256.Sum256([]byte(st.normRel + "|" + st.attachName))
				retryName := fmt.Sprintf("r%d-%s-%x-%s", max(1, s.Round), leaseTag, pathHash[:4], st.base)
				usedAttachNames[retryName] = true
				upCtx2, cancel2 := context.WithTimeout(ctx, 8*time.Second)
				src, upErr = l.svc.API().UploadCollabSourceJSON(upCtx2, s.TopicID, map[string]any{
					"fileName":      retryName,
					"contentBase64": base64.StdEncoding.EncodeToString(st.data),
					"caption":       "artifact:" + st.normRel + ":" + leaseTag,
					"uploadedBy":    s.Tool,
				})
				cancel2()
			}
		}
		if upErr == nil && strings.TrimSpace(src.DownloadURL) != "" {
			artifacts[st.artIndex].URL = strings.TrimSpace(src.DownloadURL)
		} else {
			omittedPaths = append(omittedPaths, st.normRel)
		}
	}

	omittedUploadCount := len(omittedPaths)
	patchUploaded := false
	// When any changed file exceeded individual upload limits (count or size budget), upload the
	// verified unified patch. If a runtime upload failure caused new omittedPaths after staging,
	// build the verified patch now (still pinned if pin != nil).
	if canUpload && omittedUploadCount > 0 && s.WorkspacePath != "" {
		if len(stagedPatchBytes) == 0 {
			patchBytes, verified := buildVerifiedUnifiedDeliveryPatchWithPin(ctx, s.WorkspacePath, baseHead, files, maxPatchBytes, pin)
			if pin != nil && !verified {
				return uploadedArtifactsReport{}, errConfirmWorkspaceDrifted
			}
			if len(patchBytes) > 0 && verified {
				stagedPatchBytes = patchBytes
			}
		}
		if len(stagedPatchBytes) > 0 {
			patchName := fmt.Sprintf("r%d-%s-changes.patch", max(1, s.Round), leaseTag)
			upCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
			src, upErr := l.svc.API().UploadCollabSourceJSON(upCtx, s.TopicID, map[string]any{
				"fileName":      patchName,
				"contentBase64": base64.StdEncoding.EncodeToString(stagedPatchBytes),
				"caption":       "artifact-bundle:changes.patch:" + leaseTag,
				"uploadedBy":    s.Tool,
			})
			cancel()
			if upErr == nil && strings.TrimSpace(src.DownloadURL) != "" {
				patchUploaded = true
				artifacts = append(artifacts, domain.DeliveryArtifact{
					Path:      "changes.patch",
					Change:    "patch",
					Evidence:  fmt.Sprintf("完整变更补丁（已通过干净基线校验，涵盖全部 %d 项改动，含超限未单独上传的 %d 个文件）", len(files), omittedUploadCount),
					URL:       strings.TrimSpace(src.DownloadURL),
					SizeBytes: int64(len(stagedPatchBytes)),
				})
			}
		}
	}

	// P1-1: When omitted files exist AND a unified patch was uploaded, classify each omitted file
	// into truly self-contained additions (did NOT exist in baseHead, so `git apply` creates it from
	// `/dev/null`) vs incremental deltas (ALREADY existed in baseHead, so recipients MUST be able to
	// fetch `baseHead` or the published current commit from the shared remote!).
	rep := uploadedArtifactsReport{Artifacts: artifacts}
	if canUpload && omittedUploadCount > 0 && patchUploaded && s.WorkspacePath != "" {
		fullBase := strings.TrimSpace(baseHead)
		if fullBase != "" {
			if resolved, rErr := gitOutput(ctx, s.WorkspacePath, "rev-parse", fullBase); rErr == nil && strings.TrimSpace(resolved) != "" {
				fullBase = strings.TrimSpace(resolved)
			}
		} else if resolved, rErr := gitOutput(ctx, s.WorkspacePath, "rev-parse", "HEAD"); rErr == nil && strings.TrimSpace(resolved) != "" {
			fullBase = strings.TrimSpace(resolved)
		}
		if fullBase != "" {
			for _, rel := range omittedPaths {
				rel = filepath.ToSlash(filepath.Clean(strings.TrimSpace(rel)))
				if rel == "" || rel == "." {
					continue
				}
				catCmd := exec.CommandContext(ctx, "git", "-C", s.WorkspacePath, "cat-file", "-e", fullBase+":"+rel)
				if catCmd.Run() == nil {
					rep.PatchDeltaPaths = append(rep.PatchDeltaPaths, rel)
				} else {
					rep.PatchSelfContainedPaths = append(rep.PatchSelfContainedPaths, rel)
				}
			}
			if len(rep.PatchDeltaPaths) > 0 {
				rep.PatchBaseCommit = fullBase
				if strings.TrimSpace(liveBranch) == "" {
					if out, err := gitOutput(ctx, s.WorkspacePath, "rev-parse", "--abbrev-ref", "HEAD"); err == nil {
						liveBranch = strings.TrimSpace(out)
					}
				}
				rep.PatchBasePublishedOnRemote, rep.PatchBasePublishedRef = verifyCommitPublishedOnRemote(ctx, s.WorkspacePath, s.ExpectedRepoOrigin, liveBranch, fullBase)
			}
		} else {
			rep.PatchDeltaPaths = append([]string(nil), omittedPaths...)
		}
	}
	// P1-1: When omitted files exist AND no complete patch could be uploaded (e.g. >4 MiB patch cap),
	// verify BOTH:
	//   1) every omitted working-tree file matches local HEAD byte-for-byte; AND
	//   2) local HEAD is actually published/reachable on the bound shared remote (read-only, NEVER auto-push!).
	if canUpload && omittedUploadCount > 0 && !patchUploaded {
		if strings.TrimSpace(liveHead) == "" && s.WorkspacePath != "" {
			if out, err := gitOutput(ctx, s.WorkspacePath, "rev-parse", "HEAD"); err == nil {
				liveHead = strings.TrimSpace(out)
			}
		}
		if strings.TrimSpace(liveBranch) == "" && s.WorkspacePath != "" {
			if out, err := gitOutput(ctx, s.WorkspacePath, "rev-parse", "--abbrev-ref", "HEAD"); err == nil {
				liveBranch = strings.TrimSpace(out)
			}
		}
		committedInHead, missingInHead := verifyOmittedFilesInHead(ctx, s.WorkspacePath, liveHead, omittedPaths)
		rep.OmittedCommittedInHead = committedInHead
		if !committedInHead {
			rep.IncompleteReason = "uncommitted_files"
			rep.Unretrievable = missingInHead
		} else {
			published, pubRef := verifyCommitPublishedOnRemote(ctx, s.WorkspacePath, s.ExpectedRepoOrigin, liveBranch, liveHead)
			rep.OmittedPublishedOnRemote = published
			rep.PublishedRef = pubRef
			if !published {
				rep.IncompleteReason = "unpushed_commit"
				rep.Unretrievable = append([]string(nil), omittedPaths...)
			}
		}
	}
	return rep, nil
}

// verifyCommitPublishedOnRemote checks read-only whether headCommit is actually reachable
// on the shared Git remote so recipients can fetch the exact commit, and returns the exact
// published ref (e.g. refs/heads/<branch> or refs/tags/<tag>). Never pushes or mutates local refs.
func verifyCommitPublishedOnRemote(ctx context.Context, workspacePath, expectedOrigin, branch, headCommit string) (bool, string) {
	headCommit = strings.TrimSpace(headCommit)
	if workspacePath == "" || headCommit == "" {
		return false, ""
	}
	remoteTarget := ""
	if out, err := gitOutput(ctx, workspacePath, "remote", "get-url", "origin"); err == nil && strings.TrimSpace(out) != "" {
		remoteTarget = "origin"
	} else if strings.TrimSpace(expectedOrigin) != "" {
		remoteTarget = strings.TrimSpace(expectedOrigin)
	}
	if remoteTarget == "" {
		return false, ""
	}
	lsCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	cmd := exec.CommandContext(lsCtx, "git", "-C", workspacePath, "ls-remote", "--heads", "--tags", remoteTarget)
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	outBytes, err := cmd.Output()
	if err != nil {
		return false, ""
	}
	wantBranchRef := ""
	if b := strings.TrimSpace(branch); b != "" && b != "HEAD" {
		wantBranchRef = "refs/heads/" + b
	}
	type remoteRefTip struct {
		sha string
		ref string
	}
	var branchTip string
	var exactHeadRef string
	var exactTagRef string
	var otherHeads []remoteRefTip
	var tagTips []remoteRefTip
	for _, line := range strings.Split(string(outBytes), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		sha := strings.TrimSpace(fields[0])
		rawRef := strings.TrimSpace(fields[1])
		cleanRef := strings.TrimSuffix(rawRef, "^{}")
		if strings.EqualFold(sha, headCommit) {
			if wantBranchRef != "" && cleanRef == wantBranchRef {
				return true, wantBranchRef
			}
			if strings.HasPrefix(cleanRef, "refs/heads/") && exactHeadRef == "" {
				exactHeadRef = cleanRef
			} else if strings.HasPrefix(cleanRef, "refs/tags/") && exactTagRef == "" {
				exactTagRef = cleanRef
			}
		}
		if wantBranchRef != "" && cleanRef == wantBranchRef {
			branchTip = sha
		} else if strings.HasPrefix(cleanRef, "refs/heads/") {
			otherHeads = append(otherHeads, remoteRefTip{sha: sha, ref: cleanRef})
		} else if strings.HasPrefix(cleanRef, "refs/tags/") {
			tagTips = append(tagTips, remoteRefTip{sha: sha, ref: cleanRef})
		}
	}
	if exactHeadRef != "" {
		return true, exactHeadRef
	}
	if exactTagRef != "" {
		return true, exactTagRef
	}
	checkTipAncestor := func(tipSHA, refSpec string) bool {
		if tipSHA == "" {
			return false
		}
		// Fast local check when tipSHA is already known in our object database.
		if _, err := gitOutput(ctx, workspacePath, "cat-file", "-e", tipSHA+"^{commit}"); err == nil {
			_, ancErr := gitOutput(ctx, workspacePath, "merge-base", "--is-ancestor", headCommit, tipSHA)
			return ancErr == nil
		}
		// tipSHA is a newer commit pushed by a colleague that our local clone hasn't fetched yet:
		// perform a read-only fetch into FETCH_HEAD (does NOT touch local branches or working tree).
		if refSpec != "" {
			fCtx, fCancel := context.WithTimeout(ctx, 8*time.Second)
			fCmd := exec.CommandContext(fCtx, "git", "-C", workspacePath, "fetch", "--no-tags", "--quiet", remoteTarget, refSpec)
			fCmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
			fErr := fCmd.Run()
			fCancel()
			if fErr == nil {
				_, ancErr := gitOutput(ctx, workspacePath, "merge-base", "--is-ancestor", headCommit, "FETCH_HEAD")
				return ancErr == nil
			}
		}
		return false
	}
	if branchTip != "" && checkTipAncestor(branchTip, wantBranchRef) {
		return true, wantBranchRef
	}
	for _, oh := range otherHeads {
		if checkTipAncestor(oh.sha, oh.ref) {
			return true, oh.ref
		}
	}
	for _, tt := range tagTips {
		if checkTipAncestor(tt.sha, "") {
			return true, tt.ref
		}
	}
	return false, ""
}

// verifyOmittedFilesInHead checks byte-for-byte whether every omitted working-tree path is already
// committed with identical blob content in headCommit.
func verifyOmittedFilesInHead(ctx context.Context, workspacePath, headCommit string, omittedPaths []string) (bool, []string) {
	if len(omittedPaths) == 0 {
		return true, nil
	}
	headCommit = strings.TrimSpace(headCommit)
	if workspacePath == "" || headCommit == "" {
		out := make([]string, len(omittedPaths))
		copy(out, omittedPaths)
		return false, out
	}
	var unretrievable []string
	for _, rel := range omittedPaths {
		rel = filepath.ToSlash(filepath.Clean(strings.TrimSpace(rel)))
		if rel == "" || rel == "." {
			continue
		}
		commitBlob, err1 := gitOutput(ctx, workspacePath, "rev-parse", "--verify", headCommit+":"+rel)
		if err1 != nil || strings.TrimSpace(commitBlob) == "" {
			unretrievable = append(unretrievable, rel)
			continue
		}
		wtBlob, err2 := gitOutput(ctx, workspacePath, "hash-object", "--", filepath.Join(workspacePath, filepath.FromSlash(rel)))
		if err2 != nil || strings.TrimSpace(wtBlob) != strings.TrimSpace(commitBlob) {
			unretrievable = append(unretrievable, rel)
			continue
		}
	}
	return len(unretrievable) == 0, unretrievable
}

// buildVerifiedUnifiedDeliveryPatch constructs a single unified git diff from baseRef to the
// current working tree strictly scoped to files (covering committed, staged, unstaged, untracked,
// and deleted files) using an isolated temporary GIT_INDEX_FILE, and verifies it applies cleanly
// and restores every file byte-for-byte on a fresh copy of baseRef.
func buildVerifiedUnifiedDeliveryPatch(ctx context.Context, workspacePath, baseHead string, files []OutcomeFile, maxBytes int) ([]byte, bool) {
	return buildVerifiedUnifiedDeliveryPatchWithPin(ctx, workspacePath, baseHead, files, maxBytes, nil)
}

func buildVerifiedUnifiedDeliveryPatchWithPin(ctx context.Context, workspacePath, baseHead string, files []OutcomeFile, maxBytes int, pin *confirmedWorkspacePin) ([]byte, bool) {
	if workspacePath == "" || len(files) == 0 {
		return nil, false
	}
	baseRef := strings.TrimSpace(baseHead)
	if baseRef == "" {
		if head, err := gitOutput(ctx, workspacePath, "rev-parse", "HEAD"); err == nil {
			baseRef = strings.TrimSpace(head)
		}
	}
	if baseRef == "" {
		return nil, false
	}

	tmpDir, err := os.MkdirTemp("", "webuddy-patch-*")
	if err != nil {
		return nil, false
	}
	defer os.RemoveAll(tmpDir)
	tmpIndex := filepath.Join(tmpDir, "index")

	runGitWithIndex := func(args ...string) ([]byte, error) {
		cmd := exec.CommandContext(ctx, "git", append([]string{"-C", workspacePath}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_INDEX_FILE="+tmpIndex)
		return cmd.CombinedOutput()
	}

	if _, err := runGitWithIndex("read-tree", baseRef); err != nil {
		return nil, false
	}

	presentPaths := make([]string, 0, len(files))
	deletedPaths := make([]string, 0)
	allPaths := make([]string, 0, len(files))
	seen := make(map[string]bool, len(files))
	for _, f := range files {
		rel := filepath.ToSlash(filepath.Clean(strings.TrimSpace(f.Path)))
		if rel == "" || rel == "." || !filepath.IsLocal(filepath.FromSlash(rel)) || seen[rel] {
			continue
		}
		seen[rel] = true
		allPaths = append(allPaths, rel)
		full := filepath.Join(workspacePath, filepath.FromSlash(rel))
		if f.Change == "deleted" {
			deletedPaths = append(deletedPaths, rel)
		} else if info, statErr := os.Stat(full); statErr == nil && info.Mode().IsRegular() {
			presentPaths = append(presentPaths, rel)
		} else {
			deletedPaths = append(deletedPaths, rel)
		}
	}
	if len(allPaths) == 0 {
		return nil, false
	}

	const batchSize = 100
	for i := 0; i < len(presentPaths); i += batchSize {
		end := min(i+batchSize, len(presentPaths))
		args := append([]string{"add", "-f", "--"}, presentPaths[i:end]...)
		if _, err := runGitWithIndex(args...); err != nil {
			return nil, false
		}
	}
	for i := 0; i < len(deletedPaths); i += batchSize {
		end := min(i+batchSize, len(deletedPaths))
		args := append([]string{"rm", "--cached", "-f", "--ignore-unmatch", "--"}, deletedPaths[i:end]...)
		if _, err := runGitWithIndex(args...); err != nil {
			return nil, false
		}
	}

	diffArgs := append([]string{"diff", "--cached", "--no-color", "--binary", baseRef, "--"}, allPaths...)
	diffCmd := exec.CommandContext(ctx, "git", append([]string{"-C", workspacePath}, diffArgs...)...)
	diffCmd.Env = append(os.Environ(), "GIT_INDEX_FILE="+tmpIndex)
	patchBytes, err := diffCmd.Output()
	if err != nil || len(patchBytes) == 0 || len(patchBytes) > maxBytes {
		return nil, false
	}

	// Self-verify on an isolated clean tree exported from baseRef (zero mutation to workspace).
	verifyDir := filepath.Join(tmpDir, "verify")
	if err := os.MkdirAll(verifyDir, 0o755); err != nil {
		return nil, false
	}
	patchFile := filepath.Join(tmpDir, "changes.patch")
	if err := os.WriteFile(patchFile, patchBytes, 0o600); err != nil {
		return nil, false
	}
	// Populate verifyDir with baseRef files via `git --work-tree=<verifyDir> checkout <baseRef> -- .`
	// using a clean temporary index so real repo index & working tree are never touched.
	verifyIndex := filepath.Join(tmpDir, "verify-index")
	initCmd := exec.CommandContext(ctx, "git", "-C", workspacePath, "--work-tree="+verifyDir, "checkout", baseRef, "--", ".")
	initCmd.Env = append(os.Environ(), "GIT_INDEX_FILE="+verifyIndex)
	if _, err := initCmd.CombinedOutput(); err != nil {
		return nil, false
	}
	if out, err := exec.CommandContext(ctx, "git", "-C", verifyDir, "init", "-q").CombinedOutput(); err != nil {
		_ = out
		return nil, false
	}
	if _, err := exec.CommandContext(ctx, "git", "-C", verifyDir, "apply", "--check", patchFile).CombinedOutput(); err != nil {
		return nil, false
	}
	if _, err := exec.CommandContext(ctx, "git", "-C", verifyDir, "apply", patchFile).CombinedOutput(); err != nil {
		return nil, false
	}
	for _, rel := range presentPaths {
		restoredRaw, err2 := os.ReadFile(filepath.Join(verifyDir, filepath.FromSlash(rel)))
		if err2 != nil {
			return nil, false
		}
		if pin != nil {
			if !pin.verifyFileBytes(ctx, workspacePath, rel, restoredRaw, sha256HexBytes(restoredRaw), "") {
				return nil, false
			}
			continue
		}
		origRaw, err1 := os.ReadFile(filepath.Join(workspacePath, filepath.FromSlash(rel)))
		if err1 != nil || sha256.Sum256(origRaw) != sha256.Sum256(restoredRaw) {
			return nil, false
		}
	}
	for _, rel := range deletedPaths {
		if pin != nil && !pin.verifyDeletedPath(ctx, workspacePath, rel) {
			return nil, false
		}
		if _, err := os.Stat(filepath.Join(verifyDir, filepath.FromSlash(rel))); err == nil {
			return nil, false
		}
	}
	return patchBytes, true
}

func clipArtifactPreview(text string, maxLines, maxRunes int) string {
	text = strings.TrimRight(text, "\r\n")
	if text == "" {
		return ""
	}
	lines := strings.Split(text, "\n")
	truncated := false
	if len(lines) > maxLines {
		lines = lines[:maxLines]
		truncated = true
	}
	joined := strings.Join(lines, "\n")
	runes := []rune(joined)
	if len(runes) > maxRunes {
		joined = string(runes[:maxRunes])
		truncated = true
	}
	if truncated {
		joined += "\n…"
	}
	return joined
}
