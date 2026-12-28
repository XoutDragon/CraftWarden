//go:build !linux && !darwin && !windows

package system

// DiskSpace is unknown here, so it is not checked.
func DiskSpace(string) (free, total int64, ok bool) { return 0, 0, false }
