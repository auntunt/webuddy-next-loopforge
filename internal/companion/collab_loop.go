package companion

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"agentflow/internal/domain"
)

// Keep the dirty file inventory on disk for crash recovery, out of API responses.
type loopDiskState struct {
	CollabLoopState
	Baseline *RunBaseline `json:"baseline,omitempty"`
}

type CollabLoopState struct {
	baseline *RunBaseline

	ID                     string    `json:"id"`
	TopicID                string    `json:"topicId"`
	RequestID              string    `json:"requestId"`
	LeaseID                string    `json:"leaseId"`
	WorkspacePath          string    `json:"workspacePath"`
	WorktreeID             string    `json:"worktreeId"`
	Tool                   string    `json:"tool"`
	ThreadID               string    `json:"threadId"`
	GoalPrompt             string    `json:"goalPrompt"`
	VerifyCmd              string    `json:"verifyCmd"`
	RequireHumanAcceptance bool      `json:"requireHumanAcceptance"`
	Status                 string    `json:"status"`
	Attempt                int       `json:"attempt"`
	MaxAttempts            int       `json:"maxAttempts"`
	MaxDurationSec         int       `json:"maxDurationSec"`
	ExecutionOutput        string    `json:"executionOutput,omitempty"`
	LastEvidence           string    `json:"lastEvidence"`
	LastError              string    `json:"lastError"`
	HumanQuestion          string    `json:"humanQuestion"`
	PendingFeedback        []string  `json:"pendingFeedback"`
	StartedAt              time.Time `json:"startedAt"`
	UpdatedAt              time.Time `json:"updatedAt"`
	Requests               []string  `json:"requests,omitempty"`
}

func (s CollabLoopState) active() bool {
	return s.Status == "queued" || s.Status == "running" || s.Status == "verifying"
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
	run, verify loopAction
}

func newCollabLoops(s *Service) *CollabLoops {
	return &CollabLoops{svc: s, path: filepath.Join(HomeDir(), "collab-loops.json"), ctx: context.Background(), workers: make(map[string]context.CancelFunc), run: runLoop, verify: verifyLoop}
}

// Published states are immutable. Only the scheduler may claim a lease.
func (l *CollabLoops) find(topic, request string) CollabLoopState {
	for i := len(l.states) - 1; i >= 0; i-- {
		s := l.states[i]
		if s.TopicID == topic && (request == "" || s.RequestID == request || slices.Contains(s.Requests, request)) {
			s.PendingFeedback = slices.Clone(s.PendingFeedback)
			s.Requests = slices.Clone(s.Requests)
			return s
		}
	}
	return CollabLoopState{}
}

func (l *CollabLoops) Get(topic string) *CollabLoopState {
	l.mu.Lock()
	defer l.mu.Unlock()
	s := l.find(topic, "")
	if s.ID == "" {
		return nil
	}
	return &s
}

func (l *CollabLoops) save(s *CollabLoopState) error {
	s.UpdatedAt = time.Now().UTC()
	if !s.active() {
		s.LeaseID = ""
		s.baseline = nil
	}
	// Do not share writable slices with API callers or injected executors.
	stored := *s
	stored.Requests = slices.Clone(s.Requests)
	stored.PendingFeedback = slices.Clone(s.PendingFeedback)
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
	}
	l.states = states
	for _, s := range states {
		if !s.active() || l.find(s.TopicID, "").ID != s.ID {
			continue
		}
		s.defaults()
		s.LeaseID = rand.Text()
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
			go l.report(ctx, s)
		}
	}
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
	if old := l.find(s.TopicID, ""); old.active() {
		if s.RequestID != "" {
			old.Requests = append(old.Requests, s.RequestID)
			err := l.save(&old)
			return old, err
		}
		return old, nil
	}
	s.defaults()
	if s.Tool != "codex" && s.Tool != "claude" {
		return s, errors.New("tool 必须为 codex 或 claude")
	}
	if strings.TrimSpace(s.GoalPrompt) == "" {
		return s, errors.New("缺少任务目标 goalPrompt")
	}
	dir, err := collabWorkspace(s.WorkspacePath)
	if err != nil {
		return s, err
	}
	s.WorkspacePath = dir
	s.ID = "loop_" + rand.Text()
	return l.enqueue(s)
}

func (l *CollabLoops) enqueue(s CollabLoopState) (CollabLoopState, error) {
	s.Status, s.LeaseID, s.StartedAt = "queued", rand.Text(), time.Now().UTC()
	s.Attempt, s.LastError, s.HumanQuestion = 0, "", ""
	s.baseline, s.ExecutionOutput, s.LastEvidence = nil, "", ""
	if err := l.save(&s); err != nil {
		return s, err
	}
	l.schedule(s)
	return s, nil
}

func (l *CollabLoops) CancelLoop(topic string) (CollabLoopState, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	s := l.find(topic, "")
	if s.ID == "" {
		return s, errors.New("议题没有 Loop")
	}
	if !s.active() && s.Status != "waiting_human" {
		return s, nil
	}
	s.Status = "cancelled"
	s.HumanQuestion = ""
	if err := l.save(&s); err != nil {
		return s, err
	}
	if cancel := l.workers[topic]; cancel != nil {
		cancel()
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
	l.workers[s.TopicID] = cancel
	go func() {
		defer cancel()
		err := l.advance(ctx, s)
		l.mu.Lock()
		defer l.mu.Unlock()
		delete(l.workers, s.TopicID)
		next := l.find(s.TopicID, "")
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

func (s *CollabLoopState) wait(reason string) {
	s.Status = "waiting_human"
	s.HumanQuestion = reason + "。请议题负责人确认是否调整目标或验证条件后继续修改。"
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
	var output string
	var err error
	if s.Status != "verifying" {
		s, err = transition(func(s *CollabLoopState) {
			s.Status = "running"
			s.Attempt++
			if len(s.PendingFeedback) > 0 {
				s.GoalPrompt += "\n继续修改：\n" + strings.Join(s.PendingFeedback, "\n")
				s.PendingFeedback = nil
			}
		})
		if err != nil || s.ID == "" {
			return err
		}
		if _, statErr := collabWorkspace(s.WorkspacePath); statErr != nil {
			s, err = transition(func(s *CollabLoopState) { s.Status = "failed"; s.LastError = statErr.Error() })
			if err == nil && s.ID != "" {
				l.report(parent, s)
			}
			return err
		}
		if s.Attempt == 1 {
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
				s.ExecutionOutput = cleanOutput
				s.LastEvidence = ""
			})
			if err != nil || s.ID == "" {
				return err
			}
		}
	}
	if err == nil && ctx.Err() == nil {
		output, err = l.verify(ctx, s)
	}
	if ctx.Err() != nil {
		err = ctx.Err()
	}
	failure := err
	verified := false
	var files []OutcomeFile
	if failure == nil {
		files = DiffWorkspaceSinceBaseline(s.WorkspacePath, s.baseline)
	}
	s, err = transition(func(s *CollabLoopState) {
		previous := s.LastError
		s.LastEvidence, s.LastError = output, ""
		if failure != nil {
			s.LastError = strings.TrimSpace(failure.Error() + "\n" + output)
		}
		switch {
		case ctx.Err() != nil:
			s.wait("已达到执行时间上限")
		case errors.Is(failure, errLoopDecision) || requiresDecision.MatchString(s.LastError):
			s.wait("工具需要人工确认，请查看本机执行记录")
		case errors.Is(failure, exec.ErrNotFound) || strings.Contains(s.LastError, "CLI not found on PATH"):
			s.wait("本机缺少所需命令，请确认执行工具和 PATH")
		case failure == nil && len(s.PendingFeedback) == 0:
			verified = true
			s.Status = "done"
			if s.RequireHumanAcceptance {
				s.Status = "waiting_human"
				s.HumanQuestion = "验证通过，请议题负责人核对本轮交付与目标，确认验收或提出修改意见。"
			}
		case s.Attempt >= s.MaxAttempts:
			s.wait(fmt.Sprintf("已用完 %d 轮执行预算", s.MaxAttempts))
		case failure != nil && previous == s.LastError:
			s.wait("连续两轮出现相同错误，请检查本机验证记录")
		default:
			s.Status = "queued"
		}
	})
	if err == nil && s.ID != "" {
		if verified {
			l.receipt(parent, s, files, initial.LeaseID)
		} else {
			l.report(parent, s)
		}
	}
	return err
}

var errLoopDecision = errors.New("需要人工确认")
var requiresDecision = regexp.MustCompile(`(?im)^(waiting_human|approval required|human (approval|decision) required|需要人工(确认|决策)|请确认是否授权)`)

func runLoop(ctx context.Context, s CollabLoopState) (string, error) {
	timeout := time.Until(s.deadline())
	if s.Tool == "claude" {
		return loopCommand(ctx, s.WorkspacePath, "claude", "-p", "--", s.GoalPrompt)
	}
	if s.ThreadID != "" {
		return runAstra(ctx, timeout, s.WorkspacePath, "queue", "--thread", s.ThreadID, "--message", s.GoalPrompt, "--resume", "-C", s.WorkspacePath)
	}
	return runAstra(ctx, timeout, s.WorkspacePath, "exec", "-C", s.WorkspacePath, "--", s.GoalPrompt)
}

func loopCommand(ctx context.Context, dir, bin string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, bin, args...)
	cancelCommandGroup(cmd)
	cmd.Dir = dir
	cmd.Env = astraCommandEnv(bin)
	cmd.WaitDelay = 3 * time.Second
	out, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		err = ctx.Err()
	}
	return strings.TrimSpace(string(out)), err
}

var reviewFinding = regexp.MustCompile(`(?i)\[P[0-3]\]|^FAIL\b`)

var reviewPass = regexp.MustCompile(`(?i)^(pass(ed)?|ok)\b|no (actionable |blocking |significant )?(issues|findings|bugs|problems)|did(n.t| not) (find|identify) any|未发现|没有发现|审查通过`)

func verifyLoop(ctx context.Context, s CollabLoopState) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 180*time.Second)
	defer cancel()
	if strings.TrimSpace(s.VerifyCmd) != "" {
		return loopCommand(ctx, s.WorkspacePath, "sh", "-c", s.VerifyCmd)
	}
	review, err := runAstraReview(ctx, s.WorkspacePath, "review", "--uncommitted")
	if err != nil {
		return "", err
	}
	if requiresDecision.MatchString(review) {
		return review, errLoopDecision
	}
	if reviewFinding.MatchString(review) {
		return review, errors.New("自动审查发现待修复项")
	}
	if !reviewPass.MatchString(review) {
		return review, fmt.Errorf("%w：自动审查结论不明确", errLoopDecision)
	}
	return review, nil
}

func (l *CollabLoops) dispatch(ctx context.Context, s CollabLoopState) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	data := map[string]any{"topicId": s.TopicID, "requestId": fmt.Sprintf("%s-%d", s.LeaseID, s.Attempt), "instanceId": s.ID, "threadId": s.ThreadID, "builderModel": s.Tool, "verdict": "running"}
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

func (l *CollabLoops) report(ctx context.Context, s CollabLoopState) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	e := domain.CollabEntry{Kind: "ai_session", AuthorKind: "ai", AgentName: s.Tool, Summary: fmt.Sprintf("第 %d 轮验证通过", s.Attempt), BodyMarkdown: "验证已通过，详细证据保存在本机 Loop 记录中。"}
	if s.VerifyCmd == "" {
		e.BodyMarkdown = CleanTerminalText([]byte(s.LastEvidence))
	}
	if s.LastError != "" {
		e.Kind = "comment"
		e.Summary = fmt.Sprintf("第 %d 轮未通过验证", s.Attempt)
		e.BodyMarkdown = "请查看本机 Loop 的验证记录。"
	}
	if s.HumanQuestion != "" {
		e.Kind = "comment"
		e.Stance = "question"
		e.Summary = s.HumanQuestion
		e.BodyMarkdown = s.HumanQuestion
	}
	if _, err := l.svc.API().CreateCollabEntry(ctx, s.TopicID, e); err != nil {
		log.Printf("collab loop %s receipt: %v", s.ID, err)
	}
}

func (l *CollabLoops) receipt(ctx context.Context, s CollabLoopState, files []OutcomeFile, lease string) {
	summary := fmt.Sprintf("第 %d 轮验证通过", s.Attempt)
	if s.ExecutionOutput != "" || len(files) > 0 {
		summary = outcomeSummary(s.ExecutionOutput, files)
	}
	detail := fmt.Sprintf("\n\n第 %d 轮验证通过", s.Attempt)
	if s.ExecutionOutput != summary {
		detail = s.ExecutionOutput + detail
	}
	if evidence := CleanTerminalText([]byte(s.LastEvidence)); evidence != "" {
		detail += "\n" + evidence
	}
	check := "自动审查"
	if strings.TrimSpace(s.VerifyCmd) != "" {
		check = "验证命令"
	}
	o := TaskOutcome{TopicID: s.TopicID, RunID: s.ID, EventID: "loop:" + lease + ":verified", Source: "loop", Status: "review", Summary: summary, Files: files, Checks: []OutcomeCheck{{Name: check, Status: "passed"}}, Question: s.HumanQuestion}
	l.svc.postOutcome(ctx, s.Tool, o, strings.TrimSpace(detail))
	if s.HumanQuestion != "" {
		l.report(ctx, s)
	}
}
