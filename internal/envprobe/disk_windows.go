//go:build windows

package envprobe

import (
	"math"
	"syscall"
	"unsafe"
)

var kernel32GetDiskFreeSpaceExW = syscall.NewLazyDLL("kernel32.dll").NewProc("GetDiskFreeSpaceExW")

func readDiskGB(path string) (totalGB, availGB float64) {
	if path == "" || path == "/" {
		path = `C:\`
	}
	ptr, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return 0, 0
	}
	var freeAvail, totalBytes, totalFree uint64
	r1, _, _ := kernel32GetDiskFreeSpaceExW.Call(
		uintptr(unsafe.Pointer(ptr)),
		uintptr(unsafe.Pointer(&freeAvail)),
		uintptr(unsafe.Pointer(&totalBytes)),
		uintptr(unsafe.Pointer(&totalFree)),
	)
	if r1 == 0 {
		return 0, 0
	}
	total := float64(totalBytes) / (1024 * 1024 * 1024)
	avail := float64(freeAvail) / (1024 * 1024 * 1024)
	return math.Round(total*10) / 10, math.Round(avail*10) / 10
}
