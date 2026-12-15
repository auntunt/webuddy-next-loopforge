//go:build !windows

package main

import (
	"os"
	"path/filepath"
	"syscall"
)

func reexecSelf(target string) error {
	binary := target
	if binary == "" {
		var err error
		binary, err = os.Executable()
		if err != nil {
			return err
		}
		if resolved, err := filepath.EvalSymlinks(binary); err == nil {
			binary = resolved
		}
	}
	return syscall.Exec(binary, os.Args, os.Environ())
}
