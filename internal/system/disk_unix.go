//go:build linux || darwin

package system

import "syscall"

// DiskSpace is how many bytes can still be written under dir, and the size of
// its disk.
func DiskSpace(dir string) (free, total int64, ok bool) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		return 0, 0, false
	}
	size := uint64(st.Bsize)
	return int64(uint64(st.Bavail) * size), int64(uint64(st.Blocks) * size), true
}
