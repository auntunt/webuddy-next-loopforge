//go:build !windows

package companion

import "os"

// replaceExecutable swaps staged into target via atomic rename so Unix/macOS
// kernels allocate a fresh inode (required for Apple Silicon code-signature cache).
func replaceExecutable(staged, target string) error {
	prev := target + ".prev"
	_ = os.Remove(prev)
	_ = os.Link(target, prev)
	return os.Rename(staged, target)
}
