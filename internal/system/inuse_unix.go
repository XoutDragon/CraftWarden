//go:build unix

package system

import (
	"io"
	"os"
	"syscall"
)

// FileLocked reports whether another process holds a lock on the file, of the
// kind Java takes. It only asks, so it never gets in that process's way. It
// fails where that can't be told, and doesn't follow a link or wait at a pipe.
func FileLocked(path string) (bool, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|NonBlocking, 0)
	if err != nil {
		return false, err
	}
	defer f.Close()
	lock := syscall.Flock_t{Type: syscall.F_WRLCK, Whence: io.SeekStart}
	err = syscall.FcntlFlock(f.Fd(), syscall.F_GETLK, &lock)
	return err == nil && lock.Type != syscall.F_UNLCK, err
}
