//go:build !windows

package envprobe

import (
	"math"
	"syscall"
)

func readDiskGB(path string) (totalGB, availGB float64) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return 0, 0
	}
	bsize := uint64(st.Bsize)
	total := float64(st.Blocks*bsize) / (1024 * 1024 * 1024)
	avail := float64(st.Bavail*bsize) / (1024 * 1024 * 1024)
	return math.Round(total*10) / 10, math.Round(avail*10) / 10
}
