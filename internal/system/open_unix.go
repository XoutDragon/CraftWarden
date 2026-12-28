//go:build unix

package system

import "syscall"

// NonBlocking opens a pipe without waiting for its other end.
const NonBlocking = syscall.O_NONBLOCK
