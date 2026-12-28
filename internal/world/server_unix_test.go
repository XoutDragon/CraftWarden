//go:build unix

package world

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"craftwarden/internal/fakes"
)

// A link beside a world is not its Nether, least of all one into CraftWarden's
// own folder.
func TestCopyLinkBesideAWorld(t *testing.T) {
	m, s := testServer(t)
	level := string(fakes.LevelDat("1.21"))
	write(t, s, "world/level.dat", level)
	write(t, s, "world/secret.txt", "another server's")
	base := t.TempDir()
	must(t, os.Rename(m.DataDir, filepath.Join(base, "data")))
	must(t, os.Symlink(filepath.Join(base, "data"), m.DataDir))
	placed(t, base, []zipEntry{{Name: "w/level.dat", Content: level}, {Name: "w_the_end/level.dat", Content: level}})
	rel, err := filepath.Rel(m.DataDir, s.FilesDir())
	must(t, err)
	must(t, os.Symlink(filepath.Join("data", rel, "world"), filepath.Join(base, "w_nether")))
	v, err := m.worlds.CopyServer(t.Context(), filepath.Join(base, "w"))
	must(t, err)
	if !noted(v, "Left out w_nether, which is a link") {
		t.Errorf("%q", v.Notes)
	}
	ended := false
	for f := range tree(t, m.UploadsDir()) {
		ended = ended || strings.Contains(f, "world_the_end")
		if strings.Contains(f, "secret.txt") {
			t.Errorf("copied %s", f)
		}
	}
	if !ended {
		t.Error("the End stayed behind")
	}
}

// What is swapped once the folder has been listed is not read.
func TestCopySwapped(t *testing.T) {
	for name, swap := range map[string]func(file, folder, elsewhere string) error{
		"a file for a pipe": func(file, _, _ string) error { return syscall.Mkfifo(file, 0o644) },
		"a file for a link": func(file, _, elsewhere string) error {
			return os.Symlink(filepath.Join(elsewhere, "secret.txt"), file)
		},
		"a folder for a link": func(_, folder, elsewhere string) error { return os.Symlink(elsewhere, folder) },
	} {
		m, _ := testServer(t)
		base := placed(t, t.TempDir(), []zipEntry{{Name: "g/a.txt", Content: "a"}, {Name: "g/server.properties", Content: "motd=x\n"},
			{Name: "g/x/b.txt", Content: "b"}, {Name: "g/z.txt", Content: "z"}, {Name: "else/secret.txt", Content: "x"}})
		meanwhile(m, func() {
			file, folder := filepath.Join(base, "g/z.txt"), filepath.Join(base, "g/x")
			if strings.HasPrefix(name, "a file") {
				must(t, os.Remove(file))
			} else {
				must(t, os.RemoveAll(folder))
			}
			must(t, swap(file, folder, "../else"))
		})
		// The folder around it is given, so the link leads nowhere outside.
		if _, err := m.worlds.CopyServer(t.Context(), base); err == nil || !strings.Contains(err.Error(), "may have changed") {
			t.Errorf("%s: %v", name, err)
		}
		nothingWaits(t, m)
	}
	// These are there from the start.
	m, _ := testServer(t)
	dir := placed(t, t.TempDir(), []zipEntry{{Name: "server.properties", Content: "motd=x\n"}})
	must(t, syscall.Mkfifo(filepath.Join(dir, "plugins"), 0o644))
	must(t, syscall.Mkfifo(filepath.Join(dir, "session.lock"), 0o644))
	v, err := m.worlds.CopyServer(t.Context(), dir)
	must(t, err)
	if !noted(v, "Left out 2") {
		t.Errorf("%q", v.Notes)
	}
}
