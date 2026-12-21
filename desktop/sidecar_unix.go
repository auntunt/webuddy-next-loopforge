//go:build !windows

package main

import "os/exec"

func prepareSidecarCmd(*exec.Cmd) {}

func killSidecarTree(cmd *exec.Cmd) {
	if cmd != nil && cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
}
