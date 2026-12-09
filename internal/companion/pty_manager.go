package companion

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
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
	mu           sync.Mutex
	id           string
	worktreeID   string
	worktreePath string
	toolID       string
	commandStr   string
	cmd          *exec.Cmd
	ptmx         *os.File
	startedAt    time.Time
	lastOutputAt time.Time
	exited       bool
	exitCode     *int
	ring         []byte
	subs         map[chan []byte]struct{}
}

// PTYManager owns active interactive TUI PTY sessions for the Control Deck UI.
type PTYManager struct {
	mu       sync.Mutex
	seq      atomic.Uint64
	sessions map[string]*PTYSession
}

// NewPTYManager creates an empty PTYManager.
func NewPTYManager() *PTYManager {
	return &PTYManager{sessions: map[string]*PTYSession{}}
}

// Start spawns toolID inside worktreePath under a real PTY.
func (m *PTYManager) Start(worktreeID, worktreePath, toolID, prompt string, cols, rows uint16) (PTYSessionSummary, error) {
	bin, args, err := BuildTUICommand(toolID, worktreePath, prompt)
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
	cmd.Env = append(os.Environ(), "TERM=xterm-256color", "COLORTERM=truecolor")

	ptmx, err := pty.StartWithSize(cmd, &pty.Winsize{Cols: cols, Rows: rows})
	if err != nil {
		return PTYSessionSummary{}, fmt.Errorf("start pty: %w", err)
	}

	id := fmt.Sprintf("pty-%d-%d", time.Now().Unix(), m.seq.Add(1))
	now := time.Now().UTC()
	sess := &PTYSession{
		id:           id,
		worktreeID:   worktreeID,
		worktreePath: worktreePath,
		toolID:       toolID,
		commandStr:   strings.TrimSpace(bin + " " + strings.Join(args, " ")),
		cmd:          cmd,
		ptmx:         ptmx,
		startedAt:    now,
		lastOutputAt: now,
		subs:         map[chan []byte]struct{}{},
	}

	m.mu.Lock()
	m.sessions[id] = sess
	m.mu.Unlock()

	go m.pump(sess)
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

func (m *PTYManager) pump(s *PTYSession) {
	buf := make([]byte, 8192)
	for {
		n, err := s.ptmx.Read(buf)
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
}

// Summary computes current session summary including idle/needs_input heuristics.
func (s *PTYSession) Summary() PTYSessionSummary {
	s.mu.Lock()
	defer s.mu.Unlock()
	state := "working"
	if s.exited {
		state = "exited"
	} else if time.Since(s.lastOutputAt) > 4*time.Second {
		state = "needs_input"
	}
	return PTYSessionSummary{
		ID:           s.id,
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

// Write forwards user input bytes to the PTY.
func (s *PTYSession) Write(data []byte) error {
	s.mu.Lock()
	ptmx := s.ptmx
	exited := s.exited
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

// Close kills the child process and closes the PTY master fd.
func (s *PTYSession) Close() {
	s.mu.Lock()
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
	for ch := range s.subs {
		close(ch)
		delete(s.subs, ch)
	}
	if s.ptmx != nil {
		_ = s.ptmx.Close()
		s.ptmx = nil
	}
	s.mu.Unlock()
}
