//go:build unix

package companion

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"sync"

	"github.com/creack/pty"
)

type ptyHandle interface {
	Read(p []byte) (int, error)
	Write(p []byte) (int, error)
	Resize(cols, rows uint16) error
	Wait() (int, error)
	Kill() error
	Close() error
}

type unixPTYHandle struct {
	mu   sync.Mutex
	cmd  *exec.Cmd
	ptmx *os.File
}

func startPTYCommand(bin string, args []string, dir string, env []string, cols, rows uint16) (ptyHandle, error) {
	cmd := exec.Command(bin, args...)
	cmd.Dir = dir
	cmd.Env = env
	ptmx, err := pty.StartWithSize(cmd, &pty.Winsize{Cols: cols, Rows: rows})
	if err != nil {
		return nil, fmt.Errorf("start pty: %w", err)
	}
	return &unixPTYHandle{cmd: cmd, ptmx: ptmx}, nil
}

func (h *unixPTYHandle) Read(p []byte) (int, error) {
	return h.ptmx.Read(p)
}

func (h *unixPTYHandle) Write(p []byte) (int, error) {
	h.mu.Lock()
	f := h.ptmx
	h.mu.Unlock()
	if f == nil {
		return 0, errors.New("pty closed")
	}
	return f.Write(p)
}

func (h *unixPTYHandle) Resize(cols, rows uint16) error {
	h.mu.Lock()
	f := h.ptmx
	h.mu.Unlock()
	if f == nil || cols == 0 || rows == 0 {
		return nil
	}
	return pty.Setsize(f, &pty.Winsize{Cols: cols, Rows: rows})
}

func (h *unixPTYHandle) Wait() (int, error) {
	err := h.cmd.Wait()
	if err == nil {
		return 0, nil
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return exitErr.ExitCode(), nil
	}
	return 1, err
}

func (h *unixPTYHandle) Kill() error {
	h.mu.Lock()
	cmd := h.cmd
	h.mu.Unlock()
	if cmd != nil && cmd.Process != nil {
		return cmd.Process.Kill()
	}
	return nil
}

func (h *unixPTYHandle) Close() error {
	h.mu.Lock()
	f := h.ptmx
	h.ptmx = nil
	h.mu.Unlock()
	if f != nil {
		return f.Close()
	}
	return nil
}
