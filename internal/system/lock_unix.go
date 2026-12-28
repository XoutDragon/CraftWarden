//go:build unix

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
	f, err := os.OpenFile(filepath.Join(dataDir, "panel", "lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, errors.New("CraftWarden is already running with this data folder; stop it first")
		}
		return nil, err
	}
	return func() { f.Close() }, nil
}
