//go:build unix && !linux

package system

import (
	"os/exec"
	"strconv"
	"strings"
)

// ProcessIdentity tells one process from a later one that gets the same number,
// by when it started.
func ProcessIdentity(pid int) (string, bool) {
	out, err := exec.Command("ps", "-o", "stat=,lstart=", "-p", strconv.Itoa(pid)).Output()
	fields := strings.Fields(string(out))
	if err != nil || len(fields) < 2 || strings.HasPrefix(fields[0], "Z") {
		return "", false
	}
	return strings.Join(fields[1:], " "), true
}
