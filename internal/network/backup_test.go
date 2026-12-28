package network

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"craftwarden/internal/backup"
	"craftwarden/internal/platform"
	"craftwarden/internal/server"
)

func forwarding(t *testing.T, s *server.Server) string {
	b, _ := os.ReadFile(filepath.Join(s.FilesDir(), "config/paper-global.yml"))
	return string(b)
}

// A backup holds the settings of the network its world was in. A restore keeps
// them for a world still linked, and opens the server otherwise.
func TestRestoringABackupOfALinkedWorld(t *testing.T) {
	m, a, b := twoWorlds(t)
	link(t, m, a, b)
	startRunning(t, a) // closed to direct joins, as a real one is
	must(t, a.Stop(false))
	waitState(t, a, server.StateStopped)
	d := folderDest(t, m.backups, "disk")
	runPlan(t, backupsOf(a), addPlan(t, backupsOf(a), d.ID, 6, 3))
	id := made(t, a).ID

	// Still linked: stays closed.
	touch(t, a, "ruined")
	must(t, backupsOf(a).RestoreFrom(id, backup.RestoreSource{Destination: d.ID}))
	jobDone(t, a)
	if a.Config().Link == nil || read(t, a, "world/level.dat") != "the world of Survival" {
		t.Fatal(a.View().Message)
	}
	startRunning(t, a)
	closed(t, a)
	must(t, a.Stop(false))
	waitState(t, a, server.StateStopped)

	// On its own again: opened.
	must(t, m.networks.leave(m.Hooks.NetworkOf(a.ID()), b.ID(), nil))
	touch(t, a, "ruined")
	must(t, backupsOf(a).RestoreFrom(id, backup.RestoreSource{Destination: d.ID}))
	jobDone(t, a)
	opened(t, a)
	if f := forwarding(t, a); strings.Contains(f, "enabled: true") {
		t.Errorf("forwarding is still on: %s", f)
	}
	if ps, _ := backupsOf(a).Plans(); len(ps) != 1 {
		t.Error("the plans changed")
	}

	// A new computer, into a server of the same and of another type.
	_, panel, _ := m.backups.Destinations()
	for _, kind := range []string{platform.KindPaper, platform.KindVanilla} {
		m2, _, _ := twoWorlds(t)
		c := linkable(t, m2.Manager, "ccc", "New", kind, "1.21.8")
		d2, err := m2.backups.SaveDestination(backup.Destination{Name: "x", Type: "folder", Path: d.Path})
		must(t, err)
		err = backupsOf(c).RestoreFrom(id, backup.RestoreSource{Destination: d2.ID, Panel: panel, Server: "aaa", Confirm: true})
		must(t, err)
		jobDone(t, c)
		opened(t, c)
		if f := forwarding(t, c); strings.Contains(f, "enabled: true") {
			t.Errorf("into a %s server: forwarding is still on, so nobody can join: %s", kind, f)
		}
	}
}
