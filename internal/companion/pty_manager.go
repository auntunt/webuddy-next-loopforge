package companion

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/creack/pty"
)

const ptyRingCap = 256 * 1024

// PTYSessionSummary is a JSON-serializable view of a supervised PTY session.
type PTYSessionSummary struct {
	ID           string `json:"id"`
	TopicID      string `json:"topicId,omitempty"`
	WorktreeID   string `json:"worktreeId,omitempty"`
	WorktreePath string `json:"worktreePath"`
	ToolID       string `json:"toolId"`
	Command      string `json:"command"`
	State        string `json:"state"` // working | needs_input | exited
	StartedAt    string `json:"startedAt"`
	LastOutputAt string `json:"lastOutputAt,omitempty"`
	ExitCode     *int   `json:"exitCode,omitempty"`
}

// PTYSession supervises a single interactive local TUI CLI over a PTY.
type PTYSession struct {
	mu             sync.Mutex
	id             string
	topicID        string
	worktreeID     string
	worktreePath   string
	toolID         string
	commandStr     string
	cmd            *exec.Cmd
	ptmx           *os.File
	done           chan struct{}
	startedAt      time.Time
	lastOutputAt   time.Time
	exited         bool
	exitCode       *int
	ring           []byte
	baseline       *RunBaseline
	exitOnce       sync.Once
	exitFiles      []OutcomeFile
	stoppedByUser  bool
	subs           map[chan []byte]struct{}
	transcriptPath string
	inputBuf       strings.Builder
}

// PTYManager owns active interactive TUI PTY sessions for the Control Deck UI.
type PTYManager struct {
	// Set before starting sessions.
	OnSessionExit func(sessionID, worktreeID string, exitCode int)
	mu            sync.Mutex
	seq           atomic.Uint64
	sessions      map[string]*PTYSession
}

// NewPTYManager creates an empty PTYManager.
func NewPTYManager() *PTYManager {
	return &PTYManager{sessions: map[string]*PTYSession{}}
}

// Start spawns toolID inside worktreePath under a real PTY.
func (m *PTYManager) Start(worktreeID, worktreePath, toolID, prompt string, cols, rows uint16) (PTYSessionSummary, error) {
	return m.StartWithOptions(worktreeID, worktreePath, toolID, prompt, cols, rows, TUICommandOptions{})
}

func (m *PTYManager) StartWithOptions(worktreeID, worktreePath, toolID, prompt string, cols, rows uint16, opts TUICommandOptions) (PTYSessionSummary, error) {
	return m.StartForTopic("", worktreeID, worktreePath, toolID, prompt, cols, rows, opts)
}

func (m *PTYManager) StartForTopic(topicID, worktreeID, worktreePath, toolID, prompt string, cols, rows uint16, opts TUICommandOptions) (PTYSessionSummary, error) {
	bin, args, err := BuildTUICommandWithOptions(toolID, worktreePath, prompt, opts)
	if err != nil {
		return PTYSessionSummary{}, err
	}
	if cols == 0 {
		cols = 110
	}
	if rows == 0 {
		rows = 32
	}

	cmd := exec.Command(bin, args...)
	cmd.Dir = worktreePath
	// Preserve standard local CLI environment (never inject third-party originator overrides)
	// while ensuring launchd minimal PATH includes the resolved binary's directory (e.g. nvm node).
	cmd.Env = append(astraCommandEnv(bin), "TERM=xterm-256color", "COLORTERM=truecolor")

	baseline := CaptureWorkspaceBaseline(worktreePath)
	ptmx, err := pty.StartWithSize(cmd, &pty.Winsize{Cols: cols, Rows: rows})
	if err != nil {
		return PTYSessionSummary{}, fmt.Errorf("start pty: %w", err)
	}

	id := fmt.Sprintf("pty-%d-%d", time.Now().Unix(), m.seq.Add(1))
	now := time.Now().UTC()
	transcriptPath := filepath.Join(HomeDir(), "sessions", id+".jsonl")
	sess := &PTYSession{
		id:             id,
		baseline:       baseline,
		topicID:        strings.TrimSpace(topicID),
		worktreeID:     worktreeID,
		worktreePath:   worktreePath,
		toolID:         toolID,
		commandStr:     strings.TrimSpace(bin + " " + strings.Join(args, " ")),
		cmd:            cmd,
		ptmx:           ptmx,
		done:           make(chan struct{}),
		startedAt:      now,
		lastOutputAt:   now,
		subs:           map[chan []byte]struct{}{},
		transcriptPath: transcriptPath,
	}
	sess.appendTranscript(map[string]any{
		"type":         "meta",
		"id":           id,
		"tool":         toolID,
		"worktreeId":   worktreeID,
		"worktreePath": worktreePath,
		"startedAt":    now.Format(time.RFC3339),
	})
	if strings.TrimSpace(prompt) != "" {
		sess.appendTranscript(map[string]any{
			"type": "user",
			"text": redactSecrets(strings.TrimSpace(prompt)),
			"ts":   now.Format(time.RFC3339),
		})
	}

	m.mu.Lock()
	m.sessions[id] = sess
	m.mu.Unlock()

	go m.pump(sess, ptmx)
	return sess.Summary(), nil
}

// List returns summaries for all tracked PTY sessions.
func (m *PTYManager) List() []PTYSessionSummary {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]PTYSessionSummary, 0, len(m.sessions))
	for _, s := range m.sessions {
		out = append(out, s.Summary())
	}
	return out
}

// ListByTopic returns summaries for tracked PTY sessions matching topicID (or all if empty), newest first.
func (m *PTYManager) ListByTopic(topicID string) []PTYSessionSummary {
	topicID = strings.TrimSpace(topicID)
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]PTYSessionSummary, 0, len(m.sessions))
	for _, s := range m.sessions {
		if topicID != "" && s.topicID != topicID {
			continue
		}
		out = append(out, s.Summary())
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].StartedAt != out[j].StartedAt {
			return out[i].StartedAt > out[j].StartedAt
		}
		return out[i].ID > out[j].ID
	})
	return out
}

// Get returns a session by ID.
func (m *PTYManager) Get(id string) (*PTYSession, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, ok := m.sessions[id]
	return s, ok
}

// Kill terminates a PTY session.
func (m *PTYManager) Kill(id string) error {
	s, ok := m.Get(id)
	if !ok {
		return errors.New("pty session not found")
	}
	s.Close()
	return nil
}

// CloseAll terminates all running PTY sessions.
func (m *PTYManager) CloseAll() {
	m.mu.Lock()
	list := make([]*PTYSession, 0, len(m.sessions))
	for _, s := range m.sessions {
		list = append(list, s)
	}
	m.mu.Unlock()
	for _, s := range list {
		s.Close()
	}
}

func (m *PTYManager) pump(s *PTYSession, ptmx *os.File) {
	defer close(s.done)
	buf := make([]byte, 8192)
	for {
		n, err := ptmx.Read(buf)
		if n > 0 {
			chunk := make([]byte, n)
			copy(chunk, buf[:n])
			s.appendOutput(chunk)
		}
		if err != nil {
			if !errors.Is(err, io.EOF) {
				// Ignore normal pty close errors on macOS/Linux.
			}
			break
		}
	}
	waitErr := s.cmd.Wait()
	code := 0
	if waitErr != nil {
		var exitErr *exec.ExitError
		if errors.As(waitErr, &exitErr) {
			code = exitErr.ExitCode()
		} else {
			code = 1
		}
	}
	s.markExited(code)
	if m.OnSessionExit != nil {
		m.OnSessionExit(s.id, s.worktreeID, code)
	}
}

// Summary computes current session summary including idle/needs_input heuristics.
func (s *PTYSession) Summary() PTYSessionSummary {
	s.mu.Lock()
	defer s.mu.Unlock()
	state := "working"
	if s.exited {
		state = "exited"
	} else if time.Since(s.lastOutputAt) > 3*time.Second && terminalPrompt(CleanTerminalText(s.ring[max(0, len(s.ring)-4096):])) {
		state = "needs_input"
	}
	return PTYSessionSummary{
		ID:           s.id,
		TopicID:      s.topicID,
		WorktreeID:   s.worktreeID,
		WorktreePath: s.worktreePath,
		ToolID:       s.toolID,
		Command:      s.commandStr,
		State:        state,
		StartedAt:    s.startedAt.Format(time.RFC3339),
		LastOutputAt: s.lastOutputAt.Format(time.RFC3339),
		ExitCode:     s.exitCode,
	}
}

// Write forwards user input bytes to the PTY and logs line-buffered prompts cleanly.
func (s *PTYSession) Write(data []byte) error {
	s.mu.Lock()
	ptmx := s.ptmx
	exited := s.exited
	if !exited && ptmx != nil {
		s.captureUserInputLocked(data)
	}
	s.mu.Unlock()
	if exited || ptmx == nil {
		return errors.New("session exited")
	}
	_, err := ptmx.Write(data)
	return err
}

// Resize updates the PTY terminal dimensions.
func (s *PTYSession) Resize(cols, rows uint16) error {
	s.mu.Lock()
	ptmx := s.ptmx
	exited := s.exited
	s.mu.Unlock()
	if exited || ptmx == nil || cols == 0 || rows == 0 {
		return nil
	}
	return pty.Setsize(ptmx, &pty.Winsize{Cols: cols, Rows: rows})
}

// Subscribe returns the buffered backlog and a live channel plus an unsubscribe func.
func (s *PTYSession) Subscribe() ([]byte, <-chan []byte, func()) {
	ch := make(chan []byte, 64)
	s.mu.Lock()
	backlog := make([]byte, len(s.ring))
	copy(backlog, s.ring)
	if !s.exited {
		s.subs[ch] = struct{}{}
	} else {
		close(ch)
	}
	s.mu.Unlock()

	unsub := func() {
		s.mu.Lock()
		if _, exists := s.subs[ch]; exists {
			delete(s.subs, ch)
			close(ch)
		}
		s.mu.Unlock()
	}
	return backlog, ch, unsub
}

// SnapshotOutput returns an independent copy of the recent terminal output.
func (s *PTYSession) SnapshotOutput() []byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]byte(nil), s.ring...)
}

// Close kills the child process and closes the PTY master fd.
func (s *PTYSession) Close() {
	s.mu.Lock()
	if !s.exited {
		s.stoppedByUser = true
	}
	if s.cmd != nil && s.cmd.Process != nil && !s.exited {
		_ = s.cmd.Process.Kill()
	}
	if s.ptmx != nil {
		_ = s.ptmx.Close()
		s.ptmx = nil
	}
	s.mu.Unlock()
}

func (s *PTYSession) appendOutput(chunk []byte) {
	s.mu.Lock()
	s.lastOutputAt = time.Now().UTC()
	s.ring = append(s.ring, chunk...)
	if len(s.ring) > ptyRingCap {
		s.ring = append([]byte(nil), s.ring[len(s.ring)-ptyRingCap:]...)
	}
	for ch := range s.subs {
		select {
		case ch <- chunk:
		default:
			// Drop chunk for stalled consumer without blocking PTY reader.
		}
	}
	s.mu.Unlock()
}

func (s *PTYSession) markExited(code int) {
	s.mu.Lock()
	s.exited = true
	s.exitCode = &code
	leftover := strings.TrimSpace(s.inputBuf.String())
	s.inputBuf.Reset()
	for ch := range s.subs {
		close(ch)
		delete(s.subs, ch)
	}
	if s.ptmx != nil {
		_ = s.ptmx.Close()
		s.ptmx = nil
	}
	s.mu.Unlock()

	if len(leftover) >= 4 {
		s.appendTranscript(map[string]any{
			"type": "user",
			"text": redactSecrets(leftover),
			"ts":   time.Now().UTC().Format(time.RFC3339),
		})
	}
	s.appendTranscript(map[string]any{
		"type": "exit",
		"code": code,
		"ts":   time.Now().UTC().Format(time.RFC3339),
	})
}

func (s *PTYSession) captureUserInputLocked(data []byte) {
	inEscape := false
	for _, b := range data {
		if inEscape {
			if (b >= '@' && b <= '~') || b == 0x07 {
				inEscape = false
			}
			continue
		}
		if b == 0x1b {
			inEscape = true
			continue
		}
		switch b {
		case '\r', '\n':
			line := strings.TrimSpace(s.inputBuf.String())
			s.inputBuf.Reset()
			if len([]rune(line)) >= 4 {
				go s.appendTranscript(map[string]any{
					"type": "user",
					"text": redactSecrets(line),
					"ts":   time.Now().UTC().Format(time.RFC3339),
				})
			}
		case 0x7f, 0x08:
			cur := []rune(s.inputBuf.String())
			if len(cur) > 0 {
				s.inputBuf.Reset()
				s.inputBuf.WriteString(string(cur[:len(cur)-1]))
			}
		case 0x03:
			s.inputBuf.Reset()
		default:
			if b >= 0x20 || b == '\t' {
				s.inputBuf.WriteByte(b)
			}
		}
	}
}

func (s *PTYSession) appendTranscript(rec map[string]any) {
	if s.transcriptPath == "" {
		return
	}
	if err := os.MkdirAll(filepath.Dir(s.transcriptPath), 0o700); err != nil {
		return
	}
	line, err := json.Marshal(rec)
	if err != nil {
		return
	}
	f, err := os.OpenFile(s.transcriptPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	_, _ = f.Write(append(line, '\n'))
}
