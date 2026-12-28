//go:build unix

package fakes

import (
	"io"
	"os"
	"syscall"
)

// lockWorld holds world/session.lock as Minecraft does.
func lockWorld() func() {
	f, err := os.OpenFile("world/session.lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		panic(err)
	}
	lock := syscall.Flock_t{Type: syscall.F_WRLCK, Whence: io.SeekStart}
	if err := syscall.FcntlFlock(f.Fd(), syscall.F_SETLK, &lock); err != nil {
		panic(err)
	}
	return func() { f.Close() }
}
