package server

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"craftwarden/internal/apierr"
	"craftwarden/internal/fakes"
	"craftwarden/internal/platform"
)

// create makes a server and waits for its setup to finish.
func create(t *testing.T, m *Manager, kind, version string) (*Server, View) {
	t.Helper()
	v, err := m.Create(context.Background(), "New", kind, version, 1024)
	must(t, err)
	s := m.Get(v.ID)
	waitFor(t, "setup", func() bool { return s.View().Job == nil })
	return s, s.View()
}

func TestVersionsPerKind(t *testing.T) {
	m, _ := testServer(t)
	fakes.Services(t, m.Installer)
	for kind, want := range map[string][]string{
		platform.KindVanilla: {"26.4", "26.3", "1.21", "1.18.2", "1.18.1"},
		platform.KindPaper:   {"26.3", "1.21", "1.18.2"}, // 26.4 has no stable build, 1.18.1 is too old
		platform.KindFabric:  {"26.4", "1.21"},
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

func TestPaperInstall(t *testing.T) {
	m, _ := testServer(t)
	f := fakes.Services(t, m.Installer)
	s, v := create(t, m, platform.KindPaper, "26.3")
	if v.State != StateStopped || v.Kind != platform.KindPaper || v.Build != "9" || v.Message != "" {
		t.Fatalf("got %+v", v)
	}
	if b, err := os.ReadFile(filepath.Join(s.FilesDir(), "paper.jar")); err != nil || !bytes.Equal(b, f.PaperJar) {
		t.Fatal("paper.jar", err)
	}
	s.mu.Lock()
	args := s.cfg.LaunchArgs()
	s.mu.Unlock()
	if want := []string{"-Xmx1024M", "-jar", "paper.jar", "nogui"}; !reflect.DeepEqual(args, want) {
		t.Fatalf("starts with %q", args)
	}
}

func TestWrongChecksumFailsSetup(t *testing.T) {
	m, _ := testServer(t)
	f := fakes.Services(t, m.Installer)
	f.PaperJar = []byte("not what was published")
	s, v := create(t, m, platform.KindPaper, "26.3")
	if v.State != StateFailed || !strings.Contains(v.Message, "checksum") {
		t.Fatalf("got %+v", v)
	}
	if left, _ := filepath.Glob(filepath.Join(s.FilesDir(), "paper.jar*")); len(left) != 0 {
		t.Fatalf("kept %q", left)
	}
	// Trying again works once the file is right.
	f.PaperJar = []byte("paper")
	must(t, s.Install())
	waitState(t, s, StateStopped)
}

func TestVersionPaperLacks(t *testing.T) {
	m, _ := testServer(t)
	fakes.Services(t, m.Installer)
	for _, version := range []string{"26.4", "1.18.1", "9.9"} {
		_, err := m.Create(context.Background(), "New", platform.KindPaper, version, 1024)
		if ue, ok := err.(apierr.Error); !ok || ue.Status != 400 {
			t.Errorf("Paper %s gave %v", version, err)
		}
	}
	// A build can be withdrawn after the list was shown.
	_, err := m.Installer.Install(context.Background(), platform.KindPaper, "26.4", "", t.TempDir(), func(string, int) {}, func(string) {})
	if err == nil || !strings.Contains(err.Error(), "no stable build") {
		t.Fatalf("got %v", err)
	}
	if _, err := m.Create(context.Background(), "New", "spigot", "1.21", 1024); err == nil {
		t.Fatal("made a server of an unknown kind")
	}
	if len(m.Views()) != 1 {
		t.Fatal("a refused server was left behind")
	}
}

func TestFabricInstall(t *testing.T) {
	m, _ := testServer(t)
	f := fakes.Services(t, m.Installer)
	s, v := create(t, m, platform.KindFabric, "1.21")
	if v.State != StateStopped || v.Build != "0.20.1" {
		t.Fatalf("got %+v", v)
	}
	sum := sha256.Sum256(f.FabricJar)
	s.mu.Lock()
	recorded, launch := s.cfg.SHA256, s.cfg.Launch
	s.mu.Unlock()
	if recorded != hex.EncodeToString(sum[:]) || !slices.Contains(launch, "fabric-server.jar") {
		t.Fatalf("recorded %q, starts %q", recorded, launch)
	}
	// Minecraft itself is fetched here, and the launcher told where it is.
	if b, err := os.ReadFile(filepath.Join(s.FilesDir(), "server.jar")); err != nil || string(b) != "minecraft" {
		t.Fatal("server.jar", err)
	}
	if !slices.Contains(launch, "-Dfabric.installer.server.gameJar=server.jar") {
		t.Fatalf("starts %q", launch)
	}

	// Without a checksum, at least a jar has to arrive.
	f.FabricJar = []byte("<html>try again later</html>")
	if _, v := create(t, m, platform.KindFabric, "1.21"); v.State != StateFailed || !strings.Contains(v.Message, "not a jar") {
		t.Fatalf("got %+v", v)
	}
}

func TestOneJobAtATime(t *testing.T) {
	m, s := testServer(t)
	release, done := make(chan struct{}), make(chan error, 1)
	s.mu.Lock()
	must(t, s.startJobLocked(Work{Kind: "test", Step: "Working", Do: func(report func(string, int)) error {
		report("Halfway", 50)
		<-release
		return apierr.Conflict("it did not work")
	}, done: func(err error) { done <- err }}))
	second := s.startJobLocked(Work{Kind: "test", Step: "Again"})
	s.mu.Unlock()
	if ue, ok := second.(apierr.Error); !ok || ue.Status != 409 {
		t.Fatalf("a second job gave %v", second)
	}
	waitFor(t, "progress", func() bool { j := s.View().Job; return j != nil && *j == Job{"test", "Halfway", 50} })
	if m.Delete("abc") == nil {
		t.Fatal("deleted while busy")
	}
	close(release)
	<-done
	if v := s.View(); v.Job != nil || v.Message != "it did not work" {
		t.Fatalf("got %+v", v)
	}
}

// A panel.json written before there were kinds still loads and starts.
func TestOldServerIsVanilla(t *testing.T) {
	m, _ := testServer(t)
	old := `{"id":"abc","name":"Test","version":"1.17.1","memoryMB":1024,"javaMajor":17,
		"jvmArgs":["-Dlog4j2.formatMsgNoLookups=true"],"installed":true,"created":"2026-01-01T00:00:00Z"}`
	must(t, os.WriteFile(filepath.Join(m.ServersDir(), "abc", "panel.json"), []byte(old), 0o600))
	again, err := openApp(m.DataDir)
	must(t, err)
	t.Cleanup(func() { again.StopAll(time.Now().Add(5 * time.Second)) })
	again.FindJava = m.FindJava
	s := again.Get("abc")
	want := []string{"-Xmx1024M", "-Dlog4j2.formatMsgNoLookups=true", "-jar", "server.jar", "nogui"}
	if got := s.cfg.LaunchArgs(); s.View().Kind != platform.KindVanilla || !reflect.DeepEqual(got, want) {
		t.Fatalf("%s starts with %q", s.View().Kind, got)
	}
	must(t, s.AcceptEULA())
	must(t, s.Start())
	waitState(t, s, StateRunning)
}
