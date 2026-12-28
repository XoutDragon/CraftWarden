package backup

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"craftwarden/internal/platform"
	"craftwarden/internal/server"
)

// Installs Mojang's real Bedrock server, backs it up while it runs and restores
// that. It downloads about 100 MB and accepts the Minecraft EULA
// (https://aka.ms/MinecraftEULA), so it only runs when asked for.
func TestRealBedrock(t *testing.T) {
	if os.Getenv("CRAFTWARDEN_REAL_SERVERS") != "1" {
		t.Skip("set CRAFTWARDEN_REAL_SERVERS=1 to accept the Minecraft EULA and run real servers")
	}
	m, err := openApp(t.TempDir())
	must(t, err)
	t.Cleanup(func() { m.Close(time.Minute) })
	p, err := m.Installer.Platform(platform.KindBedrock)
	must(t, err)
	if p.Info().Unavailable != "" {
		t.Skip(p.Info().Unavailable)
	}
	versions, err := p.Versions(context.Background())
	must(t, err)
	v, err := m.Create(context.Background(), "Real", platform.KindBedrock, versions[0], 0)
	must(t, err)
	s := m.Get(v.ID)
	console := func() string {
		lines, _ := s.LinesFrom(0)
		return strings.Join(lines[max(0, len(lines)-60):], "\n")
	}
	wait := func(what string, limit time.Duration, ok func(server.View) bool) {
		for end := time.Now().Add(limit); time.Now().Before(end); time.Sleep(500 * time.Millisecond) {
			now := s.View()
			if ok(now) {
				return
			}
			if now.State == server.StateFailed || now.State == server.StateCrashed {
				break
			}
		}
		t.Fatalf("waiting for %s: %+v\n%s", what, s.View(), console())
	}
	wait("setup", 10*time.Minute, func(v server.View) bool { return v.Job == nil && v.State == server.StateStopped })
	t.Logf("Bedrock %s on port %d", s.View().Version, s.View().Port)
	if os.Getenv("CRAFTWARDEN_BEDROCK_OFFLINE") == "1" { // without Mojang's account services
		must(t, s.SetProperties([]platform.Property{{Key: "online-mode", Value: "false"}, {Key: "allow-list", Value: "false"}}))
	}
	must(t, s.AcceptEULA())
	must(t, s.Start())
	wait("running", 3*time.Minute, func(v server.View) bool { return v.State == server.StateRunning })
	// The panel would lose a running server's lock if this did not see it.
	if err := s.CheckUnused(); err == nil {
		t.Error("the running server's world is not seen as in use")
	}

	must(t, backupsOf(s).StartBackup(ReasonManual))
	wait("the backup", 3*time.Minute, func(v server.View) bool { return v.Job == nil })
	list, err := backupsOf(s).Backups()
	if err != nil || len(list) != 1 || s.View().Message != "" {
		t.Fatalf("no backup of a running server: %q %v\n%s", s.View().Message, err, console())
	}
	// Twice, as the second finds nothing left held.
	must(t, backupsOf(s).StartBackup(ReasonManual))
	wait("the second backup", 3*time.Minute, func(v server.View) bool { return v.Job == nil })
	if s.View().Message != "" {
		t.Fatalf("second backup: %q\n%s", s.View().Message, console())
	}
	t.Log(console())

	level := filepath.Join(s.FilesDir(), "worlds", "Bedrock level", "level.dat")
	want, err := os.Stat(level)
	must(t, err)
	must(t, s.Stop(false))
	wait("stopped", time.Minute, func(v server.View) bool { return v.State == server.StateStopped })
	must(t, os.WriteFile(level, []byte("ruined"), 0o600))
	must(t, backupsOf(s).Restore(list[0].ID))
	wait("the restore", 5*time.Minute, func(v server.View) bool { return v.Job == nil })
	if got, err := os.Stat(level); err != nil || got.Size() < want.Size()/2 || s.View().Message != "" {
		t.Fatalf("not restored: %v %q", err, s.View().Message)
	}
	must(t, s.Start())
	wait("running again", 3*time.Minute, func(v server.View) bool { return v.State == server.StateRunning })
	must(t, s.Stop(false))
	wait("stopped again", time.Minute, func(v server.View) bool { return v.State == server.StateStopped })
	t.Log(console())
}
