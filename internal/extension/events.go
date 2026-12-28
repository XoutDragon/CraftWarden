package extension

import (
	"slices"
	"time"

	"craftwarden/internal/auth"
	"craftwarden/pluginkit"
)

// Emit gives an event to each plugin that has the server and asked for it. It
// never waits, and must not be called holding a server's lock.
func (h *Host) Emit(server string, events ...pluginkit.Event) {
	network := h.m.Hooks.NetworkOf(server)
	h.mu.Lock()
	defer h.mu.Unlock()
	for id, p := range h.procs {
		if p.conn == nil || p.conn.known[server] == "" || h.installedLocked(network, id) == nil ||
			!slices.Contains(h.programs[id].Permissions, auth.PermView) {
			continue
		}
		if _, ok := h.scope(id, server, h.programs[id].Permissions); !ok {
			continue
		}
		for _, e := range events {
			e.Server, e.Network, e.Time = server, network, time.Now().UTC()
			p.conn.Event(e)
		}
	}
}
