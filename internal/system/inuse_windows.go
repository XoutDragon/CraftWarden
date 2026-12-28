package system

import (
	"errors"
	"os"
	"strconv"
	"syscall"
	"unsafe"
)

var (
	lockFileEx   = kernel32.NewProc("LockFileEx")
	unlockFileEx = kernel32.NewProc("UnlockFileEx")
)

// FileLocked reports whether another process holds a lock on the file, by
// taking the lock for an instant. Reading is all that needs. It fails where
// that can't be told.
func FileLocked(path string) (bool, error) {
	const (
		failImmediately, exclusive = 1, 2
		sharingViolation           = syscall.Errno(32) // opened for itself alone, as LevelDB does
		lockViolation              = syscall.Errno(33)
	)
	f, err := os.Open(path)
	if errors.Is(err, sharingViolation) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	defer f.Close()
	var at syscall.Overlapped
	ok, _, err := lockFileEx.Call(f.Fd(), exclusive|failImmediately, 0, 1, 0, uintptr(unsafe.Pointer(&at)))
	if ok == 0 {
		if errors.Is(err, lockViolation) {
			return true, nil
		}
		return false, err
	}
	unlockFileEx.Call(f.Fd(), 0, 1, 0, uintptr(unsafe.Pointer(&at)))
	return false, nil
}

// ProcessIdentity tells one process from a later one that gets the same number.
func ProcessIdentity(pid int) (string, bool) {
	const queryLimited, stillActive = 0x1000, 259
	h, err := syscall.OpenProcess(queryLimited, false, uint32(pid))
	if err != nil {
		return "", false
	}
	defer syscall.CloseHandle(h)
	var code uint32
	var created, exited, kernel, user syscall.Filetime
	if syscall.GetExitCodeProcess(h, &code) != nil || code != stillActive ||
		syscall.GetProcessTimes(h, &created, &exited, &kernel, &user) != nil {
		return "", false
	}
	return strconv.FormatInt(created.Nanoseconds(), 10), true
}
