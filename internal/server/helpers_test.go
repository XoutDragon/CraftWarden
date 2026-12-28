package server

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"craftwarden/internal/fakes"
	"craftwarden/internal/platform"
)

func TestMain(m *testing.M) { fakes.Main(m) }

var must, waitFor = fakes.Must, fakes.WaitFor

// openApp is the servers in a data folder, with no feature connected.
func openApp(dataDir string) (*Manager, error) {
	m, err := NewManager(dataDir)
	if err != nil {
		return nil, err
	}
	return m, m.Load()
}

// testServer has one server that is installed, and stopped.
func testServer(t *testing.T) (*Manager, *Server) {
	t.Helper()
	t.Setenv("FAKE_MINECRAFT", "1")
	m, err := openApp(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	m.FindJava = func(int) (string, error) { return os.Executable() }
	// Not the real disk, which may be fuller than a backup accepts.
	m.DiskSpace = func(string) (int64, int64, bool) { return 1 << 40, 1 << 40, true }
	s := &Server{m: m, Dir: filepath.Join(m.ServersDir(), "abc"), state: StateStopped,
		cfg: Config{ID: "abc", Name: "Test", Version: "1.21", MemoryMB: 1024, Installed: true}}
	if err := os.MkdirAll(s.FilesDir(), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := s.SetProperties([]platform.Property{{Key: "server-port", Value: "45871"}}); err != nil {
		t.Fatal(err)
	}
	if err := s.saveLocked(); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock() // the sampler reads the map
	m.servers["abc"] = s
	m.mu.Unlock()
	t.Cleanup(func() { m.StopAll(time.Now().Add(5 * time.Second)) })
	return m, s
}

func waitState(t *testing.T, s *Server, state string) {
	t.Helper()
	waitFor(t, state, func() bool { return s.View().State == state })
}

// bedrockPanel is a manager whose Bedrock downloads are faked.
func bedrockPanel(t *testing.T) (*Manager, *fakes.Bedrock) {
	t.Helper()
	m, _ := testServer(t)
	t.Setenv("FAKE_BEDROCK", "1")
	m.BedrockBinary = func(string) (string, error) { return os.Executable() }
	return m, fakes.Mojang(t, m.Installer)
}

func newBedrock(t *testing.T, m *Manager) *Server {
	t.Helper()
	s, v := create(t, m, platform.KindBedrock, "1.26.71.1")
	if v.State != StateStopped {
		t.Fatalf("%+v", v)
	}
	// A port nothing else on this computer is likely to hold.
	must(t, s.SetProperties([]platform.Property{{Key: "server-port", Value: "45891"}}))
	return s
}

func read(t *testing.T, s *Server, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(s.FilesDir(), name))
	must(t, err)
	return string(b)
}
