package network

import (
	"encoding/json"
	"errors"
	"net"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"craftwarden/internal/auth"
	"craftwarden/internal/backup"
	"craftwarden/internal/logs"
	"craftwarden/internal/paneltest"
	"craftwarden/internal/platform"
	"craftwarden/internal/server"
)

// meanwhile does something while the panel is part way through moving a world.
type meanwhile struct {
	linker
	atCanLink int // which call to canLink, or 0 for the first release
	calls     int
	run       func()
}

func (l *meanwhile) canLink(kind, version string) error {
	if l.calls++; l.calls == l.atCanLink {
		l.run()
	}
	return l.linker.canLink(kind, version)
}

func (l *meanwhile) release(dir, kind string) error {
	if l.atCanLink == 0 && l.run != nil {
		l.run()
		l.run = nil
	}
	return l.linker.release(dir, kind)
}

// Nothing starts, restores or changes a world while it is being removed, so it
// can't be left with account checks off.
func TestAWorldBeingRemovedIsHeld(t *testing.T) {
	m, a, b := twoWorlds(t)
	link(t, m, a, b)
	saved := backUp(t, backupsOf(b), backup.ReasonManual)
	real := m.networks.link
	ran := false
	m.networks.link = &meanwhile{linker: real, run: func() {
		ran = true
		for name, err := range map[string]error{
			"start":    b.Start(),
			"restore":  backupsOf(b).Restore(saved.ID),
			"backup":   backupsOf(b).StartBackup(backup.ReasonManual),
			"settings": b.SetProperties([]platform.Property{{Key: "motd", Value: "hello"}}),
			"options":  b.SetJVMArgs("-Dx=1"),
		} {
			if !errors.Is(err, server.ErrMoving) {
				t.Errorf("%s was not refused: %v", name, err)
			}
		}
	}}
	must(t, m.networks.leave(a.ID(), b.ID(), nil))
	if !ran {
		t.Fatal("nothing was tried")
	}
	opened(t, b)
	opened(t, a)
	must(t, b.SetProperties([]platform.Property{{Key: "motd", Value: "hello"}}))
}

func TestAWorldBeingAddedIsHeld(t *testing.T) {
	m, a, b := twoWorlds(t)
	var started error
	m.networks.link = &meanwhile{linker: m.networks.link, atCanLink: 2, run: func() { started = a.Start() }}
	link(t, m, a, b)
	if !errors.Is(started, server.ErrMoving) {
		t.Errorf("the first world could be started while it was linked: %v", started)
	}
	closed(t, a)
	closed(t, b)
}

func TestTheNetworkKeepsTheFirstWorldsAddress(t *testing.T) {
	m, a, b := twoWorlds(t)
	must(t, a.SetProperties([]platform.Property{{Key: "server-ip", Value: "127.0.0.1"}}))
	link(t, m, a, b)
	plan, err := m.networks.plan(a.ID())
	must(t, err)
	dir := t.TempDir()
	must(t, m.networks.link.configure(dir, plan))
	text, err := os.ReadFile(dir + "/velocity.toml")
	must(t, err)
	if want := `bind = "` + net.JoinHostPort("127.0.0.1", strconv.Itoa(plan.port)) + `"`; !strings.Contains(string(text), want) {
		t.Errorf("velocity.toml lacks %q", want)
	}
	// The world that is left takes the network's address, not every address.
	must(t, m.networks.leave(a.ID(), a.ID(), nil))
	if got := prop(t, b, "server-ip"); got != "127.0.0.1" {
		t.Errorf("the world left behind listens on %q", got)
	}
}

func TestALimitedTokenHearsOnlyItsWorld(t *testing.T) {
	m, a, b := twoWorlds(t)
	link(t, m, a, b)
	b.Inside(func(in server.Inside) { *in.Players = []string{"Elsewhere"} })
	m.networks.mu.Lock()
	m.networks.messages[a.ID()] = "Creative did not start"
	m.networks.mu.Unlock()
	limited := auth.Principal{Permissions: []auth.Permission{auth.PermView}, Servers: []string{a.ID()}}
	got, err := json.Marshal(m.networks.Summary(limited))
	must(t, err)
	if strings.Contains(string(got), "Elsewhere") || strings.Contains(string(got), "Creative") {
		t.Errorf("told of the other world: %s", got)
	}
}

func TestNoWayAroundTheCheckFromOutside(t *testing.T) {
	t.Setenv("PAPER_VELOCITY_SECRET", "not-ours")
	m, a, b := twoWorlds(t)
	link(t, m, a, b)
	env, err := m.networks.link.guard(t.Context(), a, strings.Repeat("a", 48))
	must(t, err)
	if len(env) == 0 || slices.ContainsFunc(env, func(e string) bool { return strings.HasPrefix(e, "PAPER_VELOCITY_SECRET=") }) {
		t.Error("Paper would use a secret from outside")
	}
	for _, arg := range []string{"-Dfabric.debug.disableModIds=fabricproxy-lite", "-Dfabric.modsFolder=elsewhere"} {
		must(t, a.SetJVMArgs(arg))
		if err := a.Start(); err == nil || !strings.Contains(err.Error(), "-Dfabric.") {
			t.Errorf("started with %s: %v", arg, err)
		}
	}
}

// A Fabric server's own launch line has a -Dfabric. option, which is no reason
// to refuse it.
func TestALinkedFabricWorldStillStarts(t *testing.T) {
	m, a, b := twoWorlds(t)
	change(t, a, func(c *server.Config) {
		c.Kind = platform.KindFabric
		c.Launch = []string{"-Dfabric.installer.server.gameJar=server.jar", "-jar", "fabric-server.jar", "nogui"}
	})
	link(t, m, a, b)
	_, err := m.networks.link.guard(t.Context(), a, strings.Repeat("a", 48))
	if err != nil && strings.Contains(err.Error(), "-Dfabric.") {
		t.Errorf("refused its own launch line: %v", err)
	}
}

// A plugin may have written the secret into a log before the panel restarted.
func TestLogsHideTheSecretAfterARestart(t *testing.T) {
	m, a, b := twoWorlds(t)
	link(t, m, a, b)
	secret, err := m.networks.secret(a.ID())
	must(t, err)
	paneltest.Write(t, b, "logs/latest.log", "secret="+secret+"\n")
	m.Close(5 * time.Second)
	again, err := openApp(m.DataDir)
	must(t, err)
	defer again.Close(5 * time.Second)
	got, err := logs.Read(again.Get(b.ID()), "logs/latest.log")
	must(t, err)
	if got.Text != "secret=(secret)\n" {
		t.Errorf("shown: %q", got.Text)
	}
}
