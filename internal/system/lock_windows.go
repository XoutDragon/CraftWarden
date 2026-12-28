package system

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
)

// LockData keeps two copies of CraftWarden, or the panel and reset-password,
// from using the same data folder at once. The lock ends with the process.
func LockData(dataDir string) (func(), error) {
	if err := os.MkdirAll(filepath.Join(dataDir, "panel"), 0o700); err != nil {
		return nil, err
	}
	name, err := syscall.UTF16PtrFromString(filepath.Join(dataDir, "panel", "lock"))
	if err != nil {
		return nil, err
	}
	// A share mode of 0 refuses every other open until this handle closes.
	h, err := syscall.CreateFile(name, syscall.GENERIC_READ|syscall.GENERIC_WRITE, 0, nil,
		syscall.OPEN_ALWAYS, syscall.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		const sharingViolation = syscall.Errno(32)
		if errors.Is(err, sharingViolation) {
			return nil, errors.New("CraftWarden is already running with this data folder; stop it first")
		}
		return nil, err
	}
	return func() { syscall.CloseHandle(h) }, nil
}
