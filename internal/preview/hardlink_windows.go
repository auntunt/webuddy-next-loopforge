//go:build windows

package preview

import "os"

func hasHardLinks(_ os.FileInfo) bool {
	return false
}
