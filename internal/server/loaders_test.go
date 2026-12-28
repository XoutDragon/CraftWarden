package server

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"craftwarden/internal/fakes"
	"craftwarden/internal/platform"
)

func TestLoaderVersions(t *testing.T) {
	m, _ := testServer(t)
	fakes.Loaders(t, m.Installer, nil)
	// Only versions on the fake Mojang's list are offered.
	for kind, want := range map[string][]string{
		platform.KindNeoForge: {"26.4", "26.3", "1.21"},
		platform.KindForge:    {"26.4", "1.21", "1.18.2"}, // 1.18.1 is too old
	} {
		p, err := m.Installer.Platform(kind)
		must(t, err)
		got, err := p.Versions(context.Background())
		must(t, err)
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s offers %q, want %q", kind, got, want)
		}
	}
}

func TestLoaderInstallAndStart(t *testing.T) {
	m, _ := testServer(t)
	fakes.Loaders(t, m.Installer, nil)
	file := "unix_args.txt"
	if runtime.GOOS == "windows" {
		file = "win_args.txt"
	}
	for _, c := range []struct{ kind, version, build, args string }{
		{platform.KindNeoForge, "26.3", "26.3.0.11", "@libraries/net/neoforged/neoforge/26.3.0.11/"},
		{platform.KindNeoForge, "1.21", "21.0.10-beta", "@libraries/net/neoforged/neoforge/21.0.10-beta/"},
		{platform.KindForge, "1.21", "51.0.33", "@libraries/net/minecraftforge/forge/1.21-51.0.33/"},
	} {
		s, v := create(t, m, c.kind, c.version)
		if v.State != StateStopped || v.Build != c.build || v.Message != "" {
			t.Fatalf("got %+v", v)
		}
		s.mu.Lock()
		args := s.cfg.LaunchArgs()
		s.mu.Unlock()
		if want := []string{"-Xmx1024M", c.args + file, "nogui"}; !reflect.DeepEqual(args, want) {
			t.Fatalf("starts with %q, want %q", args, want)
		}
		if left, _ := filepath.Glob(filepath.Join(s.FilesDir(), "installer.jar*")); len(left) != 0 {
			t.Fatalf("kept %q", left)
		}
		lines, _ := s.LinesFrom(0)
		if !strings.Contains(strings.Join(lines, "\n"), "installed successfully") {
			t.Fatalf("console shows %q", lines)
		}
		must(t, s.AcceptEULA())
		must(t, s.Start())
		waitState(t, s, StateRunning)
		must(t, s.Kill())
		waitState(t, s, StateStopped)
	}
}

func TestInstallerFails(t *testing.T) {
	m, _ := testServer(t)
	fakes.Loaders(t, m.Installer, nil)
	t.Setenv("FAKE_INSTALLER", "fail")
	s, v := create(t, m, platform.KindForge, "1.21")
	// The message ends with the last lines the installer printed.
	if v.State != StateFailed || !strings.Contains(v.Message, "step 19\nThere was an error during installation") ||
		strings.Contains(v.Message, "step 2\n") {
		t.Fatalf("got %+v", v)
	}
	if left, _ := filepath.Glob(filepath.Join(s.FilesDir(), "installer.jar*")); len(left) != 0 {
		t.Fatalf("kept %q", left)
	}

	t.Setenv("FAKE_INSTALLER", "nothing")
	must(t, s.Install())
	waitFor(t, "setup", func() bool { return s.View().Job == nil })
	if v := s.View(); v.State != StateFailed || !strings.Contains(v.Message, "did not create") {
		t.Fatalf("got %+v", v)
	}

	// Trying again works.
	t.Setenv("FAKE_INSTALLER", "")
	must(t, s.Install())
	waitState(t, s, StateStopped)
}

func TestInstallerTimesOut(t *testing.T) {
	m, _ := testServer(t)
	fakes.Loaders(t, m.Installer, nil)
	m.Installer.InstallerTimeout = time.Second
	t.Setenv("FAKE_INSTALLER", "hang")
	_, v := create(t, m, platform.KindNeoForge, "26.3")
	if v.State != StateFailed || !strings.Contains(v.Message, "was stopped after 1s") ||
		!strings.Contains(v.Message, "Downloading libraries") {
		t.Fatalf("got %+v", v)
	}
}

func TestShutdownEndsInstaller(t *testing.T) {
	m, _ := testServer(t)
	fakes.Loaders(t, m.Installer, nil)
	t.Setenv("FAKE_INSTALLER", "hang")
	v, err := m.Create(context.Background(), "New", platform.KindNeoForge, "26.3", 1024)
	must(t, err)
	s := m.Get(v.ID)
	waitFor(t, "the installer", func() bool {
		lines, _ := s.LinesFrom(0)
		return len(lines) > 0
	})
	began := time.Now()
	m.StopAll(time.Now().Add(30 * time.Second))
	if s.installing() || time.Since(began) > 10*time.Second {
		t.Fatal("the installer outlived the panel")
	}
}

func TestInstallerChecksum(t *testing.T) {
	m, _ := testServer(t)
	fakes.Loaders(t, m.Installer, map[string]string{
		"forge-1.21-51.0.33-installer.jar":  "wrong",
		"forge-1.18.2-40.3.0-installer.jar": "missing",
	})
	for version, reason := range map[string]string{"1.21": "checksum mismatch", "1.18.2": "checksum is missing"} {
		s, v := create(t, m, platform.KindForge, version)
		if v.State != StateFailed || !strings.Contains(v.Message, reason) {
			t.Fatalf("got %+v", v)
		}
		if left, _ := os.ReadDir(s.FilesDir()); len(left) > 1 { // server.properties
			t.Fatalf("kept %v", left)
		}
	}
}

// Both kinds of console line: Minecraft's own, and NeoForge's and Forge's,
// which name the logger.
func TestConsoleLines(t *testing.T) {
	_, s := testServer(t)
	s.state = StateStarting
	s.handleLine(`[12:00:00] [Server thread/INFO] [minecraft/DedicatedServer]: Done (3.201s)! For help, type "help"`)
	if s.state != StateRunning {
		t.Fatal("not seen as running")
	}
	s.handleLine("[12:00:00] [Server thread/INFO] [minecraft/MinecraftServer]: Steve joined the game")
	s.handleLine("[12:00:00] [Server thread/INFO] [minecraft/MinecraftServer]: <Steve> Alex joined the game")
	s.handleLine("[12:00:00] [Server thread/INFO] [minecraft/MinecraftServer]: [Not Secure] <Steve> Bob joined the game")
	if !reflect.DeepEqual(s.players, []string{"Steve"}) {
		t.Fatalf("players %q", s.players)
	}
	s.handleLine("[12:00:00] [Server thread/INFO] [net.minecraft.server.MinecraftServer/]: Steve left the game")
	if len(s.players) != 0 {
		t.Fatalf("players %q", s.players)
	}
}
