//go:build windows

package companion

import "os"

// replaceExecutable moves the running Windows binary aside before renaming the
// staged executable into place. The .old file is cleaned up on the next boot.
func replaceExecutable(staged, target string) error {
	old := target + ".old"
	_ = os.Remove(old)
	if err := os.Rename(target, old); err != nil {
		return err
	}
	if err := os.Rename(staged, target); err != nil {
		_ = os.Rename(old, target)
		return err
	}
	return nil
}
