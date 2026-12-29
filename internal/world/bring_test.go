package world

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"craftwarden/internal/fakes"
	"craftwarden/internal/paneltest"
	"craftwarden/internal/platform"
	"craftwarden/internal/server"
)

// broughtAll waits until what is on its way has arrived.
func broughtAll(t *testing.T, m *app) BringView {
	t.Helper()
	for range 1000 {
		if v := m.worlds.Bringing(); v != nil && !v.Running {
			return *v
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("it never ended")
	return BringView{}
}

func brought1(t *testing.T, m *app) BroughtView {
	t.Helper()
	return broughtAll(t, m).Servers[0]
}

const (
	craftyA = "3f0c1f5e-7f3c-4a53-9d0e-1c2b3a4d5e6f"
	craftyB = "9a0c1f5e-7f3c-4a53-9d0e-1c2b3a4d5e6f"
)

// crafty is a folder of servers as Crafty has it, and what else can be there.
func crafty(t *testing.T) string {
	plain := func(at, motd string) []zipEntry {
		return []zipEntry{{Name: at + "/server.properties", Content: "motd=" + motd + "\n"}, {Name: at + "/world/level.dat", Content: string(fakes.LevelDat("1.20.1"))}}
	}
	entries := slices.Concat(oldServer(craftyA+"/"), plain(craftyB, "A Minecraft Server"), plain("creative", "A Minecraft Server"),
		plain("deeper/still/one", "Friday survival"),
		plain(craftyA+"/backup", "not a server of its own"),
		[]zipEntry{{Name: "quilt/server.properties", Content: ""}, {Name: "quilt/quilt-server-launch.jar", Content: "x"},
			{Name: "gone/server.properties", Content: "level-name=../../x\n"}, {Name: "notes/readme.txt", Content: "x"}})
	return placed(t, t.TempDir(), entries)
}

func TestServersInAFolder(t *testing.T) {
	m, s := testServer(t)
	dir := crafty(t)
	list, err := m.worlds.ServersIn(t.Context(), dir)
	must(t, err)
	got := map[string]InFolder{}
	for _, s := range list {
		rel, err := filepath.Rel(dir, s.Path)
		must(t, err)
		got[filepath.ToSlash(rel)] = s
	}
	if len(got) != 6 {
		t.Fatalf("%+v", list)
	}
	for at, want := range map[string]InFolder{
		craftyA:            {Name: "Friday survival", Kind: platform.KindPaper, Version: "1.21"},
		craftyB:            {Name: "Imported server", Kind: platform.KindVanilla, Version: "1.20.1"},
		"creative":         {Name: "creative", Kind: platform.KindVanilla, Version: "1.20.1"},
		"deeper/still/one": {Name: "Friday survival 2", Kind: platform.KindVanilla, Version: "1.20.1"},
	} {
		want.Path = filepath.Join(dir, filepath.FromSlash(at))
		if got[at] != want {
			t.Errorf("%s: %+v", at, got[at])
		}
	}
	if !strings.Contains(got["quilt"].Problem, "Quilt") || !strings.Contains(got["gone"].Problem, "outside") {
		t.Errorf("%+v", list)
	}
	nothingWaits(t, m)

	// One server, or a world or an archive, is no list to choose from.
	for path, want := range map[string]int{craftyA: 1, craftyB + "/world": 0, "notes/readme.txt": 0, "notes": 0} {
		if list, err := m.worlds.ServersIn(t.Context(), filepath.Join(dir, filepath.FromSlash(path))); err != nil || len(list) != want {
			t.Errorf("%s: %+v %v", path, list, err)
		}
	}
	write(t, s, "server.properties", "motd=mine\n")
	list, err = m.worlds.ServersIn(t.Context(), filepath.Dir(m.DataDir))
	must(t, err)
	for _, s := range list {
		if strings.HasPrefix(s.Path, m.DataDir) {
			t.Errorf("found our own: %+v", s)
		}
	}
	if _, err := m.worlds.ServersIn(t.Context(), m.DataDir); err == nil {
		t.Error("looked in our folder")
	}
}

func TestBringAFolderOfServers(t *testing.T) {
	m, _ := testServer(t)
	dir := crafty(t)
	before := tree(t, dir)
	at := func(name string) string { return filepath.Join(dir, name) }
	for name, want := range map[string][]Wanted{
		"none":            {},
		"no name":         {{Path: at(craftyA), Kind: "paper", Version: "1.21"}},
		"no type":         {{Path: at(craftyA), Name: "A", Version: "1.21"}},
		"no such version": {{Path: at(craftyA), Name: "A", Kind: "paper", Version: "9"}},
		"ours":            {{Path: m.ServersDir(), Name: "A", Kind: "paper", Version: "1.21"}},
	} {
		if _, err := m.worlds.BringAll(t.Context(), want, 1024); err == nil {
			t.Errorf("%s was taken", name)
		}
	}
	_, err := m.worlds.BringAll(t.Context(), []Wanted{
		{Path: at(craftyA), Name: "Survival", Kind: "paper", Version: "1.21"},
		{Path: at("quilt"), Name: "Quilt", Kind: "vanilla", Version: "1.21"},
		{Path: at(craftyB), Name: "Second", Kind: "vanilla", Version: "1.21"},
	}, 1024)
	must(t, err)
	v := broughtAll(t, m)
	if !v.Create || len(v.Servers) != 3 {
		t.Fatalf("%+v", v)
	}
	a, quilt, b := v.Servers[0], v.Servers[1], v.Servers[2]
	if a.State != "done" || a.Error != "" || !noted(*a.Found, "Alex") || !noted(*a.Found, "online-mode") {
		t.Errorf("%+v", a)
	}
	if quilt.State != "failed" || !strings.Contains(quilt.Error, "Quilt") || quilt.Server != "" {
		t.Errorf("%+v", quilt)
	}
	if b.State != "done" {
		t.Fatalf("the one after a failure: %+v", b)
	}
	for id, want := range map[string]string{a.Server: "Survival", b.Server: "Second"} {
		s := m.Get(id)
		paneltest.WaitState(t, s, server.StateStopped)
		if s.Config().Name != want || s.View().EULA {
			t.Errorf("%+v", s.View())
		}
	}
	if read(t, m.Get(a.Server), "earth/region/r.0.0.mca") != "chunks" || read(t, m.Get(b.Server), "world/level.dat") == "" {
		t.Error("not everything came along")
	}
	nothingWaits(t, m)
	after := tree(t, dir)
	for file, was := range before {
		if after[file] != was {
			t.Errorf("the original %s changed", file)
		}
	}
	m.worlds.StopBringing()
	if m.worlds.Bringing() != nil {
		t.Error("the result stays")
	}
}

func TestStopBringing(t *testing.T) {
	for _, create := range []bool{false, true} {
		m, _ := testServer(t)
		dir := crafty(t)
		inside, goOn := make(chan struct{}), make(chan struct{})
		meanwhile(m, func() {
			close(inside)
			<-goOn
		})
		want := []Wanted{{Path: filepath.Join(dir, craftyA), Name: "A", Kind: "paper", Version: "1.21"}}
		if create {
			want = append(want, Wanted{Path: filepath.Join(dir, craftyB), Name: "B", Kind: "vanilla", Version: "1.21"})
		}
		_, err := m.worlds.bringAll(want, create, 1024)
		must(t, err)
		<-inside
		if v := m.worlds.Bringing(); v == nil || !v.Running || v.Servers[0].State != "copying" || v.Servers[0].Total == 0 {
			t.Errorf("%+v", v)
		}
		if _, err := m.worlds.BringOne(dir); err == nil || !strings.Contains(err.Error(), "already") {
			t.Errorf("a second one: %v", err)
		}
		m.worlds.StopBringing()
		close(goOn)
		for _, s := range broughtAll(t, m).Servers {
			if s.State != "stopped" || s.Server != "" {
				t.Errorf("%+v", s)
			}
		}
		nothingWaits(t, m)
		if len(m.All()) != 1 {
			t.Errorf("made %d", len(m.All()))
		}
	}
}

// Another copy takes the place of one that nobody created.
func TestBringAnotherInstead(t *testing.T) {
	m, _ := testServer(t)
	dir := crafty(t)
	for _, name := range []string{craftyA, craftyB} {
		_, err := m.worlds.BringOne(filepath.Join(dir, name))
		must(t, err)
		if v := brought1(t, m); v.State != "done" || v.Done != 0 {
			t.Errorf("%+v", v)
		}
	}
	if left, _ := os.ReadDir(m.UploadsDir()); len(left) != 1 {
		t.Errorf("%v", left)
	}
	v := brought1(t, m)
	_, err := m.worlds.CreateServer(t.Context(), server.Config{Name: "A", Version: "1.21", MemoryMB: 1024}, v.Found.UploadID)
	must(t, err)
	if m.worlds.Bringing() != nil {
		t.Error("it waits still")
	}
}

func TestCopyNeedsRoom(t *testing.T) {
	m, _ := testServer(t)
	dir := crafty(t)
	m.DiskSpace = func(string) (int64, int64, bool) { return 1<<30 + 100, 10 << 30, true }
	if _, err := m.copied(t, filepath.Join(dir, craftyA)); err == nil || !strings.Contains(err.Error(), "not enough room") {
		t.Error(err)
	}
	nothingWaits(t, m)
	// A folder here was measured, so the limit for uploads is not for it.
	m.DiskSpace = func(string) (int64, int64, bool) { return 100 << 30, 200 << 30, true }
	m.worlds.Limits.Unpacked = 10
	if _, err := m.copied(t, filepath.Join(dir, craftyA)); err != nil {
		t.Error(err)
	}
}
