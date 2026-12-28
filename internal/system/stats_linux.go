package system

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

// ProcessUsage reads CPU time and resident bytes from /proc.
func ProcessUsage(pid int) (cpu time.Duration, rss int64, ok bool) {
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return 0, 0, false
	}
	// The process name is in parentheses and may contain spaces.
	s := string(b)
	f := strings.Fields(s[strings.LastIndexByte(s, ')')+1:])
	if len(f) < 22 {
		return 0, 0, false
	}
	user, _ := strconv.ParseInt(f[11], 10, 64)
	sys, _ := strconv.ParseInt(f[12], 10, 64)
	pages, _ := strconv.ParseInt(f[21], 10, 64)
	// Linux counts CPU time here in 1/100 s.
	return time.Duration(user+sys) * 10 * time.Millisecond, pages * int64(os.Getpagesize()), true
}

// TotalMemoryMB returns installed RAM, or 0 if unknown.
func TotalMemoryMB() int {
	b, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return 0
	}
	f := strings.Fields(string(b))
	if len(f) < 2 {
		return 0
	}
	kb, _ := strconv.Atoi(f[1])
	return kb / 1024
}
