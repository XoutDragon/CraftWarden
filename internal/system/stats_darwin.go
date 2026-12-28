package system

import (
	"context"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"
)

// ProcessUsage asks ps, since macOS has no /proc and we build without cgo.
func ProcessUsage(pid int) (cpu time.Duration, rss int64, ok bool) {
	out, err := output("/bin/ps", "-o", "time=,rss=", "-p", strconv.Itoa(pid))
	if err != nil {
		return 0, 0, false
	}
	return parsePS(out)
}

var memSize = sync.OnceValue(func() int {
	out, err := output("/usr/sbin/sysctl", "-n", "hw.memsize")
	if err != nil {
		return 0
	}
	n, _ := strconv.ParseInt(strings.TrimSpace(out), 10, 64)
	return int(n >> 20)
})

// TotalMemoryMB returns installed RAM, or 0 if unknown.
func TotalMemoryMB() int { return memSize() }

func output(name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = append(os.Environ(), "LC_ALL=C")
	out, err := cmd.Output()
	return string(out), err
}
