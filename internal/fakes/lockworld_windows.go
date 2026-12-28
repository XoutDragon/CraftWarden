package fakes

import (
	"os"
	"syscall"
	"unsafe"
)

// lockWorld holds world/session.lock as Minecraft does.
func lockWorld() func() {
	f, err := os.OpenFile("world/session.lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		panic(err)
	}
	var at syscall.Overlapped
	if ok, _, err := syscall.NewLazyDLL("kernel32.dll").NewProc("LockFileEx").Call(f.Fd(), 3, 0, 1, 0, uintptr(unsafe.Pointer(&at))); ok == 0 {
		panic(err)
	}
	return func() { f.Close() }
}
