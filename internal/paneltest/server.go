// Package paneltest is what the tests of the features share: servers that run
// the pretend Minecraft of package fakes, and a panel to send requests to.
package paneltest

import (
	"context"
	"errors"
	"io/fs"
	"maps"
	"math/rand/v2"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"craftwarden/internal/fakes"
	"craftwarden/internal/platform"
	"craftwarden/internal/server"
)

// Open readies a panel's servers for tests, and adds one that is installed and
// stopped, "abc".
func Open(t *testing.T, m *server.Manager) *server.Server {
	t.Helper()
	ready(t, m)
	s := Placed(t, m, server.Config{ID: "abc", Name: "Test", Version: "1.21"})
	fakes.Must(t, s.SetProperties([]platform.Property{{Key: "server-port", Value: "45871"}}))
	Change(t, s, func(*server.Config) {})
	return s
}

// Bedrock has the Bedrock program and its downloads faked.
func Bedrock(t *testing.T, m *server.Manager) *fakes.Bedrock {
	t.Helper()
	t.Setenv("FAKE_BEDROCK", "1")
	m.BedrockBinary = func(string) (string, error) { return os.Executable() }
	return fakes.Mojang(t, m.Installer)
}

// WaitState waits for a server to be in a state.
func WaitState(t *testing.T, s *server.Server, state string) {
	t.Helper()
	fakes.WaitFor(t, state, func() bool { return s.View().State == state })
}

// JobDone waits for the job of a server to end.
func JobDone(t *testing.T, s *server.Server) {
	t.Helper()
	fakes.WaitFor(t, "the job", func() bool { return s.View().Job == nil })
}

// Finished waits for it too, and is what it left as a message.
func Finished(t *testing.T, s *server.Server) string {
	t.Helper()
	fakes.WaitFor(t, "the job", func() bool { return s.View().Job == nil })
	return s.View().Message
}

// StartRunning starts a server and waits until it runs.
func StartRunning(t *testing.T, s *server.Server) {
	t.Helper()
	fakes.Must(t, s.Start())
	WaitState(t, s, server.StateRunning)
}

// Running does so after accepting the EULA.
func Running(t *testing.T, s *server.Server) {
	t.Helper()
	fakes.Must(t, s.AcceptEULA())
	fakes.Must(t, s.Start())
	WaitState(t, s, server.StateRunning)
}

// Create makes a server and waits for its setup to finish.
func Create(t *testing.T, m *server.Manager, kind, version string) (*server.Server, server.View) {
	t.Helper()
	v, err := m.Create(context.Background(), "New", kind, version, 1024)
	fakes.Must(t, err)
	s := m.Get(v.ID)
	fakes.WaitFor(t, "setup", func() bool { return s.View().Job == nil })
	return s, s.View()
}

// Placed adds a stopped server that was never set up.
func Placed(t *testing.T, m *server.Manager, cfg server.Config) *server.Server {
	t.Helper()
	cfg.MemoryMB, cfg.Installed = 1024, true
	s := m.Place(cfg)
	fakes.Must(t, os.MkdirAll(s.FilesDir(), 0o755))
	return s
}

// Change saves settings as they are given, whether they fit together or not.
func Change(t *testing.T, s *server.Server, fn func(c *server.Config)) {
	t.Helper()
	fakes.Must(t, s.Change(func(c *server.Config) error { fn(c); return nil }))
}

// Write writes one of a server's files.
func Write(t *testing.T, s *server.Server, name, content string) {
	t.Helper()
	p := filepath.Join(s.FilesDir(), name)
	fakes.Must(t, os.MkdirAll(filepath.Dir(p), 0o700))
	fakes.Must(t, os.WriteFile(p, []byte(content), 0o600))
}

// Read is one of a server's files.
func Read(t *testing.T, s *server.Server, path string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(s.FilesDir(), path))
	if err != nil {
		return ""
	}
	return string(b)
}

// Touch makes the server look changed, so that a stopped one is backed up.
func Touch(t *testing.T, s *server.Server, content string) {
	t.Helper()
	Write(t, s, "world/level.dat", content)
	later := time.Now().Add(30 * time.Second)
	fakes.Must(t, os.Chtimes(filepath.Join(s.FilesDir(), "world/level.dat"), later, later))
}

// Tree is every file and folder under dir, with contents.
func Tree(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	fakes.Must(t, filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || p == dir {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		if d.IsDir() {
			out[filepath.ToSlash(rel)+"/"] = ""
			return nil
		}
		if d.Type()&fs.ModeSymlink != 0 {
			to, err := os.Readlink(p)
			out[filepath.ToSlash(rel)] = "-> " + to
			return err
		}
		b, err := os.ReadFile(p)
		// Windows won't let a lock another process holds be read through.
		if err != nil && d.Name() == "session.lock" {
			b, err = []byte("(locked)"), nil
		}
		out[filepath.ToSlash(rel)] = string(b)
		return err
	}))
	return out
}

// Console is what a server printed.
func Console(s *server.Server) string {
	lines, _ := s.LinesFrom(0)
	return strings.Join(lines, "\n")
}

// PropOf is a setting as server.properties has it.
func PropOf(t *testing.T, s *server.Server, key string) string {
	t.Helper()
	props, err := platform.ReadProperties(s.PropsPath())
	fakes.Must(t, err)
	return platform.GetProp(props, key, "")
}

// NewBedrock is a stopped Bedrock server.
func NewBedrock(t *testing.T, m *server.Manager) *server.Server {
	t.Helper()
	s, v := Create(t, m, platform.KindBedrock, "1.26.71.1")
	if v.State != server.StateStopped {
		t.Fatalf("%+v", v)
	}
	// A port nothing else on this computer is likely to hold.
	fakes.Must(t, s.SetProperties([]platform.Property{{Key: "server-port", Value: "45891"}}))
	return s
}

// World writes a Bedrock world as it is while held: some files are longer than
// listed, and one in the database is not listed at all.
func World(t *testing.T, s *server.Server) {
	t.Helper()
	Write(t, s, "worlds/Bedrock level/db/000001.ldb", "12345 written after the hold")
	Write(t, s, "worlds/Bedrock level/db/CURRENT", "abcd")
	Write(t, s, "worlds/Bedrock level/db/000002.log", "not listed")
	Write(t, s, "worlds/Bedrock level/level.dat", "xyz and more")
	Write(t, s, "worlds/Bedrock level/world_behavior_packs.json", "[]")
}

// Forget writes the file as Minecraft would from memory, without that setting.
func Forget(t *testing.T, s *server.Server) []byte {
	t.Helper()
	props, err := platform.ReadProperties(s.PropsPath())
	fakes.Must(t, err)
	fakes.Must(t, platform.WriteProperties(s.PropsPath(), platform.SetProp(props, "online-mode", "false")))
	b, err := os.ReadFile(s.PropsPath())
	fakes.Must(t, err)
	return b
}

// Panels are those a test opened, for finding the one a server is in.
type Panels[P any] struct {
	mu   sync.Mutex
	open []opened[P]
	of   map[*server.Server]P
}

type opened[P any] struct {
	m     *server.Manager
	panel P
}

func (a *Panels[P]) Add(m *server.Manager, panel P) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.open = append(a.open, opened[P]{m, panel})
}

// Of is the panel with this server. It is remembered, for after the server is
// deleted.
func (a *Panels[P]) Of(s *server.Server) P {
	a.mu.Lock()
	defer a.mu.Unlock()
	if p, ok := a.of[s]; ok {
		return p
	}
	for _, o := range a.open {
		if o.m.Get(s.ID()) == s {
			if a.of == nil {
				a.of = map[*server.Server]P{}
			}
			a.of[s] = o.panel
			return o.panel
		}
	}
	panic("no panel has " + s.ID())
}

// Files are the names in a server's mods folder.
func Files(t *testing.T, s *server.Server) []string {
	t.Helper()
	out := []string{}
	entries, _ := os.ReadDir(filepath.Join(s.FilesDir(), "mods"))
	for _, e := range entries {
		out = append(out, e.Name())
	}
	return out
}

// WantFiles compares them.
func WantFiles(t *testing.T, s *server.Server, want ...string) {
	t.Helper()
	if got := Files(t, s); !slices.Equal(got, append([]string{}, want...)) {
		t.Fatalf("the folder has %q, want %q", got, want)
	}
}

// WantPlugins compares the jars in a Paper server's plugins folder.
func WantPlugins(t *testing.T, s *server.Server, want ...string) {
	t.Helper()
	got := []string{}
	found, _ := filepath.Glob(filepath.Join(s.FilesDir(), "plugins", "*.jar"))
	for _, f := range found {
		got = append(got, filepath.Base(f))
	}
	if !slices.Equal(got, append([]string{}, want...)) {
		t.Fatalf("the folder has %q, want %q", got, want)
	}
}

// State is everything an update must either change completely or not at all.
type State struct {
	files          map[string]string
	panel, content string
}

// StateOf is how a server is now.
func StateOf(t *testing.T, s *server.Server) State {
	t.Helper()
	files := Tree(t, s.FilesDir())
	delete(files, "world/session.lock")
	panel, err := os.ReadFile(filepath.Join(s.Dir, "panel.json"))
	fakes.Must(t, err)
	content, err := os.ReadFile(s.RecordPath())
	if !errors.Is(err, os.ErrNotExist) {
		fakes.Must(t, err)
	}
	return State{files, string(panel), string(content)}
}

// Same reports whether nothing differs.
func (a State) Same(b State) bool {
	return maps.Equal(a.files, b.files) && a.panel == b.panel && a.content == b.content
}

// NoLeftovers fails the test if an update left files of its own.
func NoLeftovers(t *testing.T, s *server.Server) {
	t.Helper()
	entries, err := os.ReadDir(s.Dir)
	fakes.Must(t, err)
	for _, e := range entries {
		if n := e.Name(); n == "update.json" || strings.HasPrefix(n, "files.") || strings.HasPrefix(n, "download-") {
			t.Errorf("left behind: %s", n)
		}
	}
}

// Named adds a stopped server of this type.
func Named(t *testing.T, m *server.Manager, id, kind string) *server.Server {
	t.Helper()
	s := Placed(t, m, server.Config{ID: id, Name: "Server " + id, Kind: kind, Version: "1.21", Created: time.Now()})
	Change(t, s, func(*server.Config) {})
	return s
}

// freePort is below the ports systems hand out themselves, so that nothing
// else takes it before the server does.
func freePort(t *testing.T) int {
	t.Helper()
	for range 100 {
		port := 20000 + rand.IntN(12000)
		if ln, err := net.Listen("tcp", ":"+strconv.Itoa(port)); err == nil {
			ln.Close()
			return port
		}
	}
	t.Fatal("no port is free")
	return 0
}

// Linkable adds a stopped, installed server that can be linked.
func Linkable(t *testing.T, m *server.Manager, id, name, kind, version string) *server.Server {
	t.Helper()
	s := Placed(t, m, server.Config{ID: id, Name: name, Kind: kind, Version: version, Launch: []string{"-jar", "server.jar", "nogui"}})
	fakes.Must(t, s.SetProperties([]platform.Property{{Key: "server-port", Value: strconv.Itoa(freePort(t))}, {Key: "server-ip", Value: ""}, {Key: "motd", Value: name}}))
	Change(t, s, func(*server.Config) {})
	fakes.Must(t, s.AcceptEULA())
	Write(t, s, "server.jar", "minecraft")
	Write(t, s, "world/level.dat", "the world of "+name)
	return s
}

// TwoWorlds readies a panel's servers for tests, and adds two Paper servers, not
// yet linked, "aaa" and "bbb".
func TwoWorlds(t *testing.T, m *server.Manager) (a, b *server.Server) {
	t.Helper()
	ready(t, m)
	fakes.Velocity(t, m.Installer)
	return Linkable(t, m, "aaa", "Survival", platform.KindPaper, "1.21.8"), Linkable(t, m, "bbb", "Creative", platform.KindPaper, "1.21.8")
}

func ready(t *testing.T, m *server.Manager) {
	t.Helper()
	t.Setenv("FAKE_MINECRAFT", "1")
	m.FindJava = func(int) (string, error) { return os.Executable() }
	// Not the real disk, which may be fuller than a backup accepts.
	m.DiskSpace = func(string) (int64, int64, bool) { return 1 << 40, 1 << 40, true }
}
