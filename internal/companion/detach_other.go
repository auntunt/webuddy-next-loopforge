//go:build !unix && !windows

package companion

import "os/exec"

func detachProcess(*exec.Cmd)      {}
func cancelCommandGroup(*exec.Cmd) {}
