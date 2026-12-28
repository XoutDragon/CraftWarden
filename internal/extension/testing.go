package extension

import (
	"encoding/json"
	"os/exec"
	"time"

	"craftwarden/internal/auth"
)

// This file is for tests only, which TestOnlyTestsReachInside checks.

// RunAs has plugins run by this command, in the environment it is given, and
// shortens every wait.
func (h *Host) RunAs(command func(program string, env []string) *exec.Cmd) {
	h.command = func(program string) *exec.Cmd { return command(program, pluginEnv()) }
	h.backoff, h.backoffMax, h.stopWait = 10*time.Millisecond, 40*time.Millisecond, 500*time.Millisecond
}

// Runs reports whether a plugin's program is running.
func (h *Host) Runs(plugin string) bool { return h.running(plugin) != nil }

// MayAct is what a plugin may do on a server now, if anything.
func (h *Host) MayAct(plugin, server string) ([]auth.Permission, bool) {
	p, ok := h.principal(plugin, server)
	return p.Permissions, ok
}

// Store saves a value as the plugin would.
func (h *Host) Store(plugin, network, key string, value json.RawMessage) error {
	return h.setStored(plugin, network, key, value)
}

// Expire has the time of plugin development run out.
func (d *Dev) Expire() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.session.expires = time.Now().Add(-time.Second)
}

// UseUpLoads counts as many loads as an hour allows.
func (d *Dev) UseUpLoads() {
	d.mu.Lock()
	defer d.mu.Unlock()
	for range devLoads {
		d.loads = append(d.loads, time.Now())
	}
}

// TurnOff ends plugin development.
func (d *Dev) TurnOff() { d.turnOff("test") }
