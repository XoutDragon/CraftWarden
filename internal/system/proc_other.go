//go:build !unix && !windows

package system

import (
	"os"
	"os/exec"
)

func Detach(*exec.Cmd) {}

func KillTree(p *os.Process) error { return p.Kill() }

func KillRest(*os.Process) {}
