//go:build unix

package companion

import (
	"os"
	"os/exec"
	"syscall"
)

func detachProcess(cmd *exec.Cmd) { cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true} }

// Cancel the entire command group so verification cannot leave background
// writers running after the lease is released.
func cancelCommandGroup(cmd *exec.Cmd) {
	detachProcess(cmd)
	cmd.Cancel = func() error {
		if err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); err != syscall.ESRCH {
			return err
		}
		return os.ErrProcessDone
	}
}
