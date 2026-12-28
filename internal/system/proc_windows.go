package system

import (
	"os"
	"os/exec"
	"strconv"
	"syscall"
)

// Detach puts the server in its own process group, so Ctrl+C in the panel's
// window doesn't reach it and the panel can shut it down cleanly.
func Detach(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: syscall.CREATE_NEW_PROCESS_GROUP}
}

// KillTree ends a process and everything it started.
func KillTree(p *os.Process) error {
	if err := exec.Command("taskkill", "/T", "/F", "/PID", strconv.Itoa(p.Pid)).Run(); err != nil {
		return p.Kill()
	}
	return nil
}

// KillRest does nothing: once a process has been waited for, its number may
// belong to another one.
func KillRest(*os.Process) {}
