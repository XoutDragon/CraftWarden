//go:build unix

package system

import (
	"os"
	"os/exec"
	"syscall"
)

// Detach stops Ctrl+C in the panel's terminal from reaching the Minecraft
// server directly, so the panel can shut it down cleanly.
func Detach(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

// KillTree ends a detached process and everything it started.
func KillTree(p *os.Process) error {
	return syscall.Kill(-p.Pid, syscall.SIGKILL)
}

// KillRest ends what a detached process started and left behind.
func KillRest(p *os.Process) { _ = syscall.Kill(-p.Pid, syscall.SIGKILL) }
