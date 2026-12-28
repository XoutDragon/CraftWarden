package backup

import (
	"context"
	"crypto/sha512"
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"craftwarden/internal/platform"
	"craftwarden/internal/server"
)

// Installs real NeoForge and Forge servers, runs each with one mod, backs it up
// and force stops it. It downloads a lot and accepts the Minecraft EULA
// (https://aka.ms/MinecraftEULA), so it only runs when asked for.
func TestRealModLoaders(t *testing.T) {
	if os.Getenv("CRAFTWARDEN_REAL_SERVERS") != "1" {
		t.Skip("set CRAFTWARDEN_REAL_SERVERS=1 to accept the Minecraft EULA and run real servers")
	}
	m, err := openApp(t.TempDir())
	must(t, err)
	t.Cleanup(func() { m.Close(time.Minute) })
	newest := func(kind string) string {
		p, err := m.Installer.Platform(kind)
		must(t, err)
		list, err := p.Versions(context.Background())
		must(t, err)
		t.Logf("%s offers %q", kind, list)
		return list[0]
	}
	port := 45900
	for _, c := range []struct {
		kind, version string
		mod           bool // FerriteCore has a build for it
	}{
		{platform.KindNeoForge, "1.21.1", true},
		{platform.KindNeoForge, newest(platform.KindNeoForge), true},
		{platform.KindForge, "1.18.2", true},
		{platform.KindForge, "1.20.1", true},
		{platform.KindForge, newest(platform.KindForge), false},
	} {
		port++
		t.Run(c.kind+"-"+c.version, func(t *testing.T) {
			v, err := m.Create(context.Background(), "Real", c.kind, c.version, 2048)
			must(t, err)
			s := m.Get(v.ID)
			console := func() string {
				lines, _ := s.LinesFrom(0)
				return strings.Join(lines[max(0, len(lines)-80):], "\n")
			}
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
				t.Fatalf("waiting for %s: %+v\n%s", what, s.View(), console())
			}
			wait("setup", 20*time.Minute, func(v server.View) bool { return v.Job == nil && v.State == server.StateStopped })
			t.Logf("%s %s, build %s, starts %q", c.kind, c.version, s.View().Build, s.Config().LaunchArgs())
			if c.mod {
				realMod(t, m.Installer, "ferrite-core", c.kind, c.version, filepath.Join(s.FilesDir(), "mods"))
			}
			must(t, s.SetProperties([]platform.Property{{Key: "server-port", Value: strconv.Itoa(port)}}))
			must(t, s.AcceptEULA())
			must(t, s.Start())
			wait("running", 10*time.Minute, func(v server.View) bool { return v.State == server.StateRunning })
			if c.mod {
				log, err := os.ReadFile(filepath.Join(s.FilesDir(), "logs", "debug.log"))
				must(t, err)
				if !strings.Contains(string(log), "ferritecore") {
					t.Fatalf("the mod was not loaded\n%s", console())
				}
			}

			// The backup has to understand this loader's console lines.
			must(t, backupsOf(s).StartBackup(ReasonManual))
			wait("the backup", 3*time.Minute, func(v server.View) bool { return v.Job == nil })
			if list, err := backupsOf(s).Backups(); err != nil || len(list) != 1 || s.View().Message != "" {
				t.Fatalf("no backup of a running server: %q %v\n%s", s.View().Message, err, console())
			}

			must(t, s.Kill())
			wait("the force stop", time.Minute, func(v server.View) bool { return v.State == server.StateStopped })
			// A Java left behind would still hold the port.
			ln, err := net.Listen("tcp", ":"+strconv.Itoa(port))
			must(t, err)
			ln.Close()
			if runtime.GOOS == "linux" {
				procs, _ := filepath.Glob("/proc/[0-9]*/cwd")
				for _, p := range procs {
					if dir, _ := os.Readlink(p); dir == s.FilesDir() {
						t.Fatalf("still running: %s", p)
					}
				}
			}
		})
	}
}

// realMod downloads a mod from Modrinth into dir.
func realMod(t *testing.T, in *platform.Installer, project, loader, version, dir string) {
	t.Helper()
	list := func(s string) string {
		b, _ := json.Marshal([]string{s})
		return url.QueryEscape(string(b))
	}
	var found []struct {
		Files []struct {
			URL      string            `json:"url"`
			Filename string            `json:"filename"`
			Hashes   map[string]string `json:"hashes"`
		} `json:"files"`
	}
	must(t, in.GetJSON(context.Background(), fmt.Sprintf("https://api.modrinth.com/v2/project/%s/version?loaders=%s&game_versions=%s",
		project, list(loader), list(version)), &found))
	if len(found) == 0 {
		t.Fatalf("Modrinth has no %s for %s %s", project, loader, version)
	}
	f := found[0].Files[0]
	must(t, os.MkdirAll(dir, 0o755))
	must(t, in.Download(context.Background(), f.URL, filepath.Join(dir, filepath.Base(f.Filename)),
		sha512.New(), f.Hashes["sha512"], func(int) {}))
}
