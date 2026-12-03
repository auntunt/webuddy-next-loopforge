//go:build windows

package runtime

import (
	"context"
	"os"
	"os/exec"
	"strconv"
	"syscall"
)

func setProcessGroup(_ *exec.Cmd) {}

func killManagedProcessGroup(cmd *exec.Cmd) {
	if cmd != nil && cmd.Process != nil {
		forceKillProcessGroup(cmd.Process.Pid)
		_ = cmd.Process.Kill()
	}
}

func terminateProcessGroup(pid int) {
	if pid > 0 {
		_ = exec.Command("taskkill", "/T", "/PID", strconv.Itoa(pid)).Run()
	}
}

func forceKillProcessGroup(pid int) {
	if pid > 0 {
		_ = exec.Command("taskkill", "/T", "/F", "/PID", strconv.Itoa(pid)).Run()
	}
}

func processAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	const processQueryLimitedInformation = 0x1000
	h, err := syscall.OpenProcess(processQueryLimitedInformation, false, uint32(pid))
	if err != nil {
		return false
	}
	_ = syscall.CloseHandle(h)
	return true
}

func fileOwnerUID(_ os.FileInfo) (uint32, bool) {
	return 0, false
}

func flockExclusive(_ context.Context, _ *os.File) error {
	return nil
}

func flockUnlock(_ *os.File) {}

func flockTryExclusive(_ *os.File) bool {
	return true
}

func fileDeviceInode(_ os.FileInfo) (uint64, uint64, bool) {
	return 0, 0, true
}

func stopPTYProcess(file *os.File, cmd *exec.Cmd) {
	if file != nil {
		_ = file.Close()
	}
	if cmd != nil && cmd.Process != nil {
		forceKillProcessGroup(cmd.Process.Pid)
		_ = cmd.Process.Kill()
	}
}
