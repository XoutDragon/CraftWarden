package system

import (
	"os"
	"strconv"
	"strings"
)

// ProcessIdentity tells one process from a later one that gets the same number:
// which boot it is, and when in it the process started.
func ProcessIdentity(pid int) (string, bool) {
	stat, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return "", false
	}
	// The program's name, in brackets, may hold spaces. Fields follow it.
	fields := strings.Fields(string(stat[strings.LastIndexByte(string(stat), ')')+1:]))
	if len(fields) < 20 || fields[0] == "Z" || fields[0] == "X" {
		return "", false
	}
	boot, _ := os.ReadFile("/proc/sys/kernel/random/boot_id")
	return strings.TrimSpace(string(boot)) + ":" + fields[19], true
}
