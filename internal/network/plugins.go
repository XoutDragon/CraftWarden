package network

// What happens to CraftWarden plugins, and their events, when worlds are
// linked: they are installed on the network, so they follow it.

import (
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"craftwarden/internal/server"
	"craftwarden/pluginkit"
)

func sha256Of(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// --- A player changing worlds ---

// moveWait is how long a leave waits for a join elsewhere.
const moveWait = 5 * time.Second

type movingPlayer struct{ network, player string }

type pendingLeave struct {
	server string
	timer  *time.Timer
}

// moveTracker turns leaving one world and joining another into one move.
type moveTracker struct {
	mu      sync.Mutex
	leaving map[movingPlayer]*pendingLeave
	dropped map[[2]string]time.Time // server and player whose leave is told already
	wait    time.Duration           // tests shorten it
}

func (t *moveTracker) init() {
	t.leaving, t.dropped, t.wait = map[movingPlayer]*pendingLeave{}, map[[2]string]time.Time{}, moveWait
}

// Emit gives a server's events to the installed plugins and to one in
// development.
func (m *Networks) Emit(serverID string, events ...pluginkit.Event) {
	if strings.HasPrefix(serverID, "proxy-") {
		return
	}
	var others []*server.Server
	network := m.Hooks.NetworkOf(serverID)
	if slices.ContainsFunc(events, func(e pluginkit.Event) bool { return e.Type == server.EventJoin || e.Type == server.EventLeave }) {
		for _, s := range m.members(network) {
			if s.ID() != serverID {
				others = append(others, s)
			}
		}
	}
	out := events[:0:0]
	for _, e := range events {
		switch {
		case len(others) == 0:
		case e.Type == server.EventJoin:
			if from := m.arrived(network, serverID, e.Player, others); from != "" {
				e.Type, e.From = server.EventMove, from
			}
		case e.Type == server.EventLeave:
			if m.departing(network, serverID, e) {
				continue
			}
		}
		out = append(out, e)
	}
	m.deliver(serverID, out...)
}

func (m *Networks) deliver(server string, events ...pluginkit.Event) {
	m.plugins.Emit(server, events...)
	m.dev.Host.Emit(server, events...)
}

// arrived returns the world a joining player came from, if they are moving.
// Either line can be printed first.
func (m *Networks) arrived(network, serverID, player string, others []*server.Server) (from string) {
	still := ""
	for _, s := range others {
		if slices.Contains(s.Look().Players, player) {
			still = s.ID()
		}
	}
	t := &m.moves
	t.mu.Lock()
	defer t.mu.Unlock()
	key := movingPlayer{network, player}
	if p := t.leaving[key]; p != nil && p.timer.Stop() {
		delete(t.leaving, key)
		if p.server != serverID {
			return p.server
		}
		go m.deliver(serverID, pluginkit.Event{Type: server.EventLeave, Player: player})
		return ""
	}
	if still != "" {
		t.dropped[[2]string{still, player}] = time.Now().Add(t.wait)
	}
	return still
}

// departing holds a leave back for a moment, or drops one already told as a
// move.
func (m *Networks) departing(network, server string, e pluginkit.Event) bool {
	t := &m.moves
	t.mu.Lock()
	defer t.mu.Unlock()
	told := [2]string{server, e.Player}
	if until, ok := t.dropped[told]; ok {
		delete(t.dropped, told)
		if time.Now().Before(until) {
			return true
		}
	}
	key := movingPlayer{network, e.Player}
	p := &pendingLeave{server: server}
	p.timer = time.AfterFunc(t.wait, func() {
		t.mu.Lock()
		if t.leaving[key] == p {
			delete(t.leaving, key)
		}
		t.mu.Unlock()
		m.deliver(server, e)
	})
	t.leaving[key] = p
	return true
}
