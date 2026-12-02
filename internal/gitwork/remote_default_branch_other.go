//go:build !unix

package gitwork

import "os/exec"

func setProbeProcessGroup(cmd *exec.Cmd) {}

func killProbeProcessGroup(cmd *exec.Cmd) {
	if cmd != nil && cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
}
