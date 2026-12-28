package modpack

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"craftwarden/internal/platform"
	"craftwarden/internal/server"
)

// Imports one real Fabric pack and one real NeoForge pack from Modrinth and
// runs them. It downloads a lot and accepts the Minecraft EULA
// (https://aka.ms/MinecraftEULA), so it only runs when asked for.
func TestRealModpacks(t *testing.T) {
	if os.Getenv("CRAFTWARDEN_REAL_SERVERS") != "1" {
		t.Skip("set CRAFTWARDEN_REAL_SERVERS=1 to accept the Minecraft EULA and run real servers")
	}
	m, err := openApp(t.TempDir())
	must(t, err)
	t.Cleanup(func() { m.Close(time.Minute) })
	port := 45800
	for _, c := range []struct{ kind, project string }{
		{platform.KindFabric, "adrenaline"}, {platform.KindNeoForge, "adrenaserver"},
	} {
		port++
		t.Run(c.kind, func(t *testing.T) {
			ctx := context.Background()
			project := os.Getenv("CRAFTWARDEN_PACK_" + strings.ToUpper(c.kind))
			if project == "" {
				project = c.project
			}
			p, err := m.Installer.Modrinth.Project(ctx, project)
			must(t, err)
			versions, err := ModrinthPackVersions(ctx, m.Installer.Modrinth, p.ID)
			must(t, err)
			var version PackVersion
			for _, v := range versions {
				if v.VersionType == "release" && len(v.Loaders) == 1 && v.Loaders[0] == c.kind {
					version = v
					break
				}
			}
			if version.VersionID == "" {
				t.Fatalf("%s has no %s release", project, c.kind)
			}
			up, err := m.packs.FetchPack(ctx, server.PackRef{ProjectID: p.ID, VersionID: version.VersionID})
			must(t, err)
			t.Logf("%s %s: %+v", p.Title, version.Version, up)
			v, err := m.packs.CreateFromPack(ctx, "Real", server.PackChoice{UploadID: up.UploadID}, 4096)
			must(t, err)
			s := m.Get(v.ID)
			wait := func(what string, limit time.Duration, ok func(server.View) bool) {
				for end := time.Now().Add(limit); time.Now().Before(end); time.Sleep(time.Second) {
					now := s.View()
					if ok(now) {
						return
					}
					if now.State == server.StateFailed || now.State == server.StateCrashed {
						break
					}
				}
				lines, _ := s.LinesFrom(0)
				t.Fatalf("waiting for %s: %+v\n%s", what, s.View(), strings.Join(lines[max(0, len(lines)-80):], "\n"))
			}
			wait("setup", 20*time.Minute, func(v server.View) bool { return v.Job == nil && v.State == server.StateStopped })
			list, err := modsOf(s).Content(ctx)
			must(t, err)
			mods, _ := filepath.Glob(filepath.Join(s.FilesDir(), "mods", "*.jar"))
			t.Logf("build %s, %d mods on disk, %d listed", s.View().Build, len(mods), len(list))
			for _, in := range list {
				t.Logf("  %s %s source=%s optional=%v", in.Name, in.Version, in.Source, in.Optional)
			}
			must(t, s.SetProperties([]platform.Property{{Key: "server-port", Value: strconv.Itoa(port)}}))
			must(t, s.AcceptEULA())
			must(t, s.Start())
			wait("running", 10*time.Minute, func(v server.View) bool { return v.State == server.StateRunning })
			t.Log("reached Running")
			must(t, s.Kill())
			wait("the force stop", time.Minute, func(v server.View) bool { return v.State == server.StateStopped })
			ln, err := net.Listen("tcp", ":"+strconv.Itoa(port))
			must(t, err)
			ln.Close()
		})
	}
}
