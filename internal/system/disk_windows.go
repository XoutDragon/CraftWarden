package system

import (
	"syscall"
	"unsafe"
)

var getDiskFreeSpaceEx = syscall.NewLazyDLL("kernel32.dll").NewProc("GetDiskFreeSpaceExW")

// DiskSpace is how many bytes can still be written under dir, and the size of
// its disk.
func DiskSpace(dir string) (free, total int64, ok bool) {
	p, err := syscall.UTF16PtrFromString(dir)
	if err != nil {
		return 0, 0, false
	}
	var available, size uint64
	done, _, _ := getDiskFreeSpaceEx.Call(uintptr(unsafe.Pointer(p)), uintptr(unsafe.Pointer(&available)),
		uintptr(unsafe.Pointer(&size)), 0)
	return int64(available), int64(size), done != 0
}
