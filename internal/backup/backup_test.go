package backup

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"craftwarden/internal/fakes"
	"craftwarden/internal/platform"
	"craftwarden/internal/server"
	"craftwarden/internal/system"
)

func backUp(t *testing.T, s *server.Server, reason string) Backup {
	t.Helper()
	before, err := backupsOf(s).Backups()
	must(t, err)
	must(t, backupsOf(s).StartBackup(reason))
	jobDone(t, s)
	after, err := backupsOf(s).Backups()
	must(t, err)
	if len(after) != len(before)+1 {
		t.Fatalf("no backup was made: %s", s.View().Message)
	}
	return after[0]
}

func restore(t *testing.T, s *server.Server, id string) {
	t.Helper()
	must(t, backupsOf(s).Restore(id))
	jobDone(t, s)
}

func TestBackupAndRestore(t *testing.T) {
	m, s := testServer(t)
	write(t, s, "world/level.dat", "the world")
	write(t, s, "world/region/r.0.0.mca", "chunks")
	write(t, s, "world/session.lock", "locked")
	write(t, s, "logs/latest.log", "noise")
	write(t, s, "crash-reports/a.txt", "noise")
	write(t, s, "plugins/logs/kept.txt", "a plugin's own logs folder stays")
	must(t, os.MkdirAll(filepath.Join(s.FilesDir(), "empty"), 0o700))
	want := tree(t, s.FilesDir())
	for _, gone := range []string{"world/session.lock", "logs/", "logs/latest.log", "crash-reports/", "crash-reports/a.txt"} {
		delete(want, gone)
	}
	b := backUp(t, s, ReasonManual)
	if b.Version != "1.21" || b.Reason != ReasonManual || b.SizeMB != 1 || !backupIDRE.MatchString(b.ID) {
		t.Fatalf("%+v", b)
	}

	// Everything changes, the version included.
	write(t, s, "world/level.dat", "ruined")
	write(t, s, "added-later.txt", "new")
	must(t, os.Remove(filepath.Join(s.FilesDir(), "world/region/r.0.0.mca")))
	change(t, s, func(c *server.Config) { c.Version, c.Name, c.MemoryMB = "26.4", "Renamed", 2048 })
	s.Inside(func(in server.Inside) { *in.State = server.StateCrashed })
	damaged := tree(t, s.FilesDir())

	restore(t, s, b.ID)
	if got := tree(t, s.FilesDir()); !maps.Equal(got, want) {
		t.Fatalf("restored %v, want %v (%s)", got, want, s.View().Message)
	}
	v := s.View()
	if v.Version != "1.21" || v.Name != "Renamed" || v.MemoryMB != 2048 || v.State != server.StateStopped || v.Port != 45871 {
		t.Fatalf("%+v", v)
	}
	// What was there is kept, and a restart of the panel agrees with all this.
	old, _ := filepath.Glob(filepath.Join(m.DataDir, "trash", "*-abc-files-*"))
	if len(old) != 1 || !maps.Equal(tree(t, old[0]), damaged) {
		t.Fatalf("trash: %v", old)
	}
	again, err := openApp(m.DataDir)
	must(t, err)
	if v := again.Get("abc").View(); v.Version != "1.21" || v.Name != "Renamed" {
		t.Fatalf("after a restart: %+v", v)
	}
}

func TestBackupWhileRunning(t *testing.T) {
	_, s := testServer(t)
	write(t, s, "world/level.dat", "the world")
	must(t, s.AcceptEULA())
	must(t, s.Start())
	waitState(t, s, server.StateRunning)
	backUp(t, s, ReasonManual)
	text := console(s)
	off, flush, on := strings.Index(text, "now disabled"), strings.Index(text, "Saved the game"), strings.Index(text, "now enabled")
	if off < 0 || off > flush || flush > on {
		t.Fatalf("wrong order:\n%s", text)
	}
	if s.View().State != server.StateRunning {
		t.Fatal("the server did not stay up")
	}
	if backupsOf(s).Restore("20260101-000000-abcdef") == nil {
		t.Fatal("restored a running server")
	}
}

// failedBackup starts a backup that should fail, and checks that saving was
// turned back on and nothing was left behind.
func failedBackup(t *testing.T, s *server.Server, reason string) {
	t.Helper()
	must(t, backupsOf(s).StartBackup(ReasonManual))
	jobDone(t, s)
	if msg := s.View().Message; !strings.Contains(msg, reason) || strings.Contains(msg, panelOf(s).DataDir) {
		t.Fatalf("message %q, want %q", msg, reason)
	}
	if list, err := backupsOf(s).Backups(); err != nil || len(list) != 0 {
		t.Fatalf("listed %v %v", list, err)
	}
	if left, _ := os.ReadDir(backupsOf(s).backupDir()); len(left) != 0 {
		t.Fatalf("left %v", left)
	}
}

func TestCopyThatFailsHalfway(t *testing.T) {
	m, s := testServer(t)
	write(t, s, "a.txt", "one")
	write(t, s, "b.txt", "two")
	must(t, s.AcceptEULA())
	must(t, s.Start())
	waitState(t, s, server.StateRunning)
	copies := 0
	m.backups.CopyFile = func(w io.Writer, r io.Reader) (int64, error) {
		if copies++; copies > 1 {
			return 0, errors.New("the disk broke")
		}
		return io.Copy(w, r)
	}
	failedBackup(t, s, "the disk broke")
	waitFor(t, "save-on", func() bool { return strings.Contains(console(s), "now enabled") })
}

func TestSaveThatNeverFinishes(t *testing.T) {
	for _, mode := range []string{"silent", "stale", "chat", "stops"} {
		t.Run(mode, func(t *testing.T) {
			t.Setenv("FAKE_SAVE", mode)
			m, s := testServer(t)
			write(t, s, "a.txt", "one")
			m.backups.saveTimeout = 200 * time.Millisecond
			must(t, s.AcceptEULA())
			must(t, s.Start())
			waitState(t, s, server.StateRunning)
			want := "did not answer save-all flush"
			if mode == "stops" {
				want = "the server stopped"
			}
			failedBackup(t, s, want)
			waitFor(t, "save-on", func() bool { return strings.Contains(console(s), "now enabled") })
		})
	}
}

func TestStoppingDuringABackup(t *testing.T) {
	m, s := testServer(t)
	write(t, s, "a.txt", "one")
	must(t, s.AcceptEULA())
	must(t, s.Start())
	waitState(t, s, server.StateRunning)
	copying, release := make(chan struct{}), make(chan struct{})
	m.backups.CopyFile = func(w io.Writer, r io.Reader) (int64, error) {
		close(copying)
		<-release
		return io.Copy(w, r)
	}
	must(t, backupsOf(s).StartBackup(ReasonManual))
	<-copying
	if s.Stop(true) == nil {
		t.Fatal("restarted during a backup")
	}
	if backupsOf(s).StartBackup(ReasonManual) == nil {
		t.Fatal("two jobs at once")
	}
	must(t, s.Stop(false))
	waitState(t, s, server.StateStopped)
	if s.Start() == nil {
		t.Fatal("started while the files were being copied")
	}
	if m.Delete("abc") == nil {
		t.Fatal("deleted while the files were being copied")
	}
	close(release)
	jobDone(t, s)
	if list, _ := backupsOf(s).Backups(); len(list) != 0 || !strings.Contains(s.View().Message, "stopped during the backup") {
		t.Fatalf("%v %q", list, s.View().Message)
	}
}

func TestBackupRefusesLinksAndAFullDisk(t *testing.T) {
	m, s := testServer(t)
	link := filepath.Join(s.FilesDir(), "outside")
	if err := os.Symlink(t.TempDir(), link); err == nil {
		failedBackup(t, s, "outside is a link")
		must(t, os.Remove(link))
	}
	// A twentieth of a large disk has to stay free.
	m.DiskSpace = func(string) (int64, int64, bool) { return 40 << 30, 1 << 40, true }
	failedBackup(t, s, "not enough free disk space")
}

func TestFreeSpace(t *testing.T) {
	if free, total, ok := system.DiskSpace(t.TempDir()); ok && (free < 0 || total < free) {
		t.Fatal(free, total)
	}
}

type zipEntry = fakes.Entry

// tamper rewrites a backup's zip with extra entries, keeping its record.
func tamper(t *testing.T, s *server.Server, id string, extra ...zipEntry) {
	t.Helper()
	old, err := zip.OpenReader(backupsOf(s).backupPath(id, ".zip"))
	must(t, err)
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, f := range old.File {
		must(t, zw.Copy(f))
	}
	must(t, old.Close())
	for _, e := range extra {
		h := &zip.FileHeader{Name: e.Name}
		h.SetMode(e.Mode)
		w, err := zw.CreateHeader(h)
		must(t, err)
		_, err = w.Write([]byte(e.Content))
		must(t, err)
	}
	must(t, zw.Close())
	must(t, os.WriteFile(backupsOf(s).backupPath(id, ".zip"), buf.Bytes(), 0o600))
}

func TestRestoreRefusesABadZip(t *testing.T) {
	outside := t.TempDir()
	for name, bad := range map[string]struct {
		reason  string
		entries []zipEntry
	}{
		"climbing":  {"unsafe path", []zipEntry{{Name: "files/../../escaped", Content: "x", Mode: 0o600}}},
		"parent":    {"unsafe path", []zipEntry{{Name: "../escaped", Content: "x", Mode: 0o600}}},
		"absolute":  {"unsafe path", []zipEntry{{Name: "/escaped", Content: "x", Mode: 0o600}}},
		"elsewhere": {"unsafe path", []zipEntry{{Name: "other/escaped", Content: "x", Mode: 0o600}}},
		"link":      {"link or special file", []zipEntry{{Name: "files/link", Content: outside, Mode: fs.ModeSymlink | 0o777}}},
		"oversized": {"larger than it was", []zipEntry{{Name: "files/big", Content: strings.Repeat("x", 1000), Mode: 0o600}}},
		"twice":     {"file exists", []zipEntry{{Name: "files/a.txt", Content: "", Mode: 0o600}}},
		"crowded":   {"more files", []zipEntry{{Name: "files/1", Content: "", Mode: 0o600}, {Name: "files/2", Content: "", Mode: 0o600}, {Name: "files/3", Content: "", Mode: 0o600}}},
	} {
		t.Run(name, func(t *testing.T) {
			m, s := testServer(t)
			write(t, s, "a.txt", "one")
			b := backUp(t, s, ReasonManual)
			// Room for two more entries, so the count isn't what refuses them.
			meta, err := backupsOf(s).backup(b.ID)
			must(t, err)
			meta.Files += 2
			record, _ := json.Marshal(meta)
			must(t, os.WriteFile(backupsOf(s).backupPath(b.ID, ".json"), record, 0o600))
			tamper(t, s, b.ID, bad.entries...)
			write(t, s, "a.txt", "current")
			want := tree(t, s.FilesDir())

			restore(t, s, b.ID)
			if msg := s.View().Message; !strings.Contains(msg, bad.reason) {
				t.Fatalf("message %q, want %q", msg, bad.reason)
			}
			if !maps.Equal(tree(t, s.FilesDir()), want) || s.View().Version != "1.21" {
				t.Fatal("the current files did not survive")
			}
			left, err := os.ReadDir(s.Dir)
			must(t, err)
			if len(left) != 2 { // files and panel.json
				t.Fatalf("left %v", left)
			}
			if _, err := os.Stat(filepath.Join(m.ServersDir(), "escaped")); err == nil {
				t.Fatal("something escaped")
			}
		})
	}
}

// A zip can claim one size in its index and hold another.
func TestUnpackStopsAtTheRecordedSize(t *testing.T) {
	_, s := testServer(t)
	b := backUp(t, s, ReasonManual)
	meta, err := backupsOf(s).backup(b.ID)
	must(t, err)
	meta.Bytes -= 10
	_, _, err = unpackBackup(backupsOf(s).backupPath(b.ID, ".zip"), filepath.Join(t.TempDir(), "out"), meta, func(int) {})
	if err == nil || !strings.Contains(err.Error(), "larger than it was") {
		t.Fatal(err)
	}
}

func TestInterruptedRestore(t *testing.T) {
	setup := func(t *testing.T) (*app, *server.Server, string) {
		m, s := testServer(t)
		write(t, s, "a.txt", "old")
		next := filepath.Join(s.Dir, server.RestoreDir)
		must(t, os.MkdirAll(next, 0o700))
		must(t, os.WriteFile(filepath.Join(next, "a.txt"), []byte("restored"), 0o600))
		return m, s, next
	}
	record := func(t *testing.T, s *server.Server) {
		cfg := s.Config()
		cfg.Version = "1.20"
		b, _ := json.Marshal(map[string]any{"config": cfg, "trash": "old-files"})
		must(t, os.WriteFile(filepath.Join(s.Dir, server.RestoreRecord), b, 0o600))
	}
	check := func(t *testing.T, m *app, content, version string) {
		t.Helper()
		again, err := openApp(m.DataDir)
		must(t, err)
		s := again.Get("abc")
		b, err := os.ReadFile(filepath.Join(s.FilesDir(), "a.txt"))
		must(t, err)
		left, err := os.ReadDir(s.Dir)
		must(t, err)
		if string(b) != content || s.View().Version != version || len(left) != 2 {
			t.Fatalf("got %q %s %v", b, s.View().Version, left)
		}
	}
	trash := func(t *testing.T, m *app, s *server.Server) {
		must(t, os.MkdirAll(filepath.Join(m.DataDir, "trash"), 0o700))
		must(t, os.Rename(s.FilesDir(), filepath.Join(m.DataDir, "trash", "old-files")))
	}
	t.Run("while unpacking", func(t *testing.T) {
		m, _, _ := setup(t)
		check(t, m, "old", "1.21")
	})
	t.Run("before moving anything", func(t *testing.T) {
		m, s, _ := setup(t)
		record(t, s)
		check(t, m, "old", "1.21")
	})
	t.Run("between the two moves", func(t *testing.T) {
		m, s, _ := setup(t)
		record(t, s)
		trash(t, m, s)
		check(t, m, "old", "1.21")
	})
	// A second stop, partway through putting things back.
	t.Run("recovery stopped after moving the old files back", func(t *testing.T) {
		m, s, _ := setup(t) // files are back, the record and files.restore remain
		record(t, s)
		must(t, os.MkdirAll(filepath.Join(m.DataDir, "trash"), 0o700))
		check(t, m, "old", "1.21")
	})
	t.Run("recovery stopped after removing the record", func(t *testing.T) {
		m, _, _ := setup(t)
		check(t, m, "old", "1.21")
	})
	t.Run("undo stopped after putting files.restore back", func(t *testing.T) {
		m, s, _ := setup(t)
		record(t, s)
		trash(t, m, s)
		check(t, m, "old", "1.21")
		check(t, m, "old", "1.21")
	})
	t.Run("stopped after panel.json, before the record went", func(t *testing.T) {
		m, s, next := setup(t)
		record(t, s)
		trash(t, m, s)
		must(t, os.Rename(next, s.FilesDir()))
		change(t, s, func(c *server.Config) { c.Version = "1.20" })
		check(t, m, "restored", "1.20")
	})
	t.Run("before panel.json", func(t *testing.T) {
		m, s, next := setup(t)
		record(t, s)
		trash(t, m, s)
		must(t, os.Rename(next, s.FilesDir()))
		check(t, m, "restored", "1.20")
	})
}

func TestScheduledBackups(t *testing.T) {
	m, s := testServer(t)
	write(t, s, "a.txt", "one")
	manual := backUp(t, s, ReasonManual)
	update := backUp(t, s, ReasonUpdate)

	for _, bad := range []Schedule{{-1, 3}, {1, 0}, {maxEveryHour + 1, 3}, {1, maxKeep + 1}} {
		if backupsOf(s).SetSchedule(bad) == nil {
			t.Fatalf("accepted %+v", bad)
		}
	}
	scheduled := func() (ids []string) {
		t.Helper()
		list, err := backupsOf(s).Backups()
		must(t, err)
		for _, b := range list {
			if b.Reason == reasonSchedule {
				ids = append(ids, b.ID)
			}
		}
		return ids
	}
	run := func(now time.Time) {
		m.backups.runSchedules(now)
		jobDone(t, s)
	}
	run(time.Now())
	if len(scheduled()) != 0 {
		t.Fatal("ran while off")
	}
	must(t, backupsOf(s).SetSchedule(Schedule{EveryHours: 6, Keep: 2}))
	now := time.Now()
	run(now)
	first := scheduled()
	if len(first) != 1 {
		t.Fatal("did not run")
	}
	run(now.Add(5 * time.Hour))
	if len(scheduled()) != 1 {
		t.Fatal("ran early")
	}
	// Stopped and untouched: another copy would only push older ones out.
	run(now.Add(7 * time.Hour))
	if len(scheduled()) != 1 {
		t.Fatal("copied an unchanged server")
	}
	for i := 2; i <= 3; i++ {
		later := time.Now().Add(time.Minute)
		must(t, os.Chtimes(filepath.Join(s.FilesDir(), "a.txt"), later, later))
		run(now.Add(time.Duration(i) * 7 * time.Hour))
	}
	got := scheduled()
	if len(got) != 2 || slices.Contains(got, first[0]) {
		t.Fatalf("kept %v, first was %v", got, first)
	}
	for _, id := range []string{manual.ID, update.ID} {
		if _, err := backupsOf(s).backup(id); err != nil {
			t.Fatalf("a backup made by hand or by an update was deleted: %v", err)
		}
	}
	// The schedule survives a restart, and a restore doesn't undo it.
	restore(t, s, manual.ID)
	again, err := openApp(m.DataDir)
	must(t, err)
	if sc := backupsOf(again.Get("abc")).Schedule(); sc != (Schedule{6, 2}) {
		t.Fatal(sc)
	}
}

func TestBackupAPI(t *testing.T) {
	m, s := testServer(t)
	write(t, s, "a.txt", "one")
	p := testPanel(t, m)
	admin, operator, viewer := signedIn(t, p)

	want(t, p.Do("POST", "/api/servers/abc/backups", "", operator), 204)
	jobDone(t, s)
	w := p.Do("GET", "/api/servers/abc/backups", "", viewer)
	want(t, w, 200)
	var list []Backup
	must(t, json.Unmarshal(w.Body.Bytes(), &list))
	if len(list) != 1 {
		t.Fatal(w.Body)
	}
	one := "/api/servers/abc/backups/" + list[0].ID
	want(t, p.Do("GET", one+"/file", "", operator), 403)
	w = p.Do("GET", one+"/file", "", admin)
	want(t, w, 200)
	z, err := zip.NewReader(bytes.NewReader(w.Body.Bytes()), int64(w.Body.Len()))
	must(t, err)
	if len(z.File) == 0 || w.Header().Get("Content-Type") != "application/zip" ||
		!strings.HasPrefix(w.Header().Get("Content-Disposition"), "attachment") {
		t.Fatal(w.Header())
	}

	want(t, p.Do("PUT", "/api/servers/abc/backup-schedule", `{"everyHours":12,"keep":3}`, admin), 204)
	w = p.Do("GET", "/api/servers/abc/backup-schedule", "", admin)
	if want(t, w, 200); strings.TrimSpace(w.Body.String()) != `{"everyHours":12,"keep":3}` {
		t.Fatal(w.Body)
	}

	// Nothing that isn't exactly an id reaches a file.
	secret := filepath.Join(m.DataDir, "backups", "secret")
	must(t, os.WriteFile(secret+".json", []byte(`{"id":"../secret"}`), 0o600))
	must(t, os.WriteFile(secret+".zip", []byte("secret"), 0o600))
	for _, id := range []string{"..%2Fsecret", "..%5Csecret", "%2E%2E%2Fsecret", "a%2Fb", "x..", list[0].ID + "%2F..", "secret"} {
		bad := "/api/servers/abc/backups/" + id
		for _, r := range [][2]string{{"DELETE", bad}, {"POST", bad + "/restore"}, {"GET", bad + "/file"}} {
			if w := p.Do(r[0], r[1], "", admin); w.Code != http.StatusNotFound || strings.Contains(w.Body.String(), "secret\n") {
				t.Errorf("%s %s got %d %s", r[0], r[1], w.Code, w.Body)
			}
		}
	}
	for _, id := range []string{"..", "../secret", `..\secret`, list[0].ID + "/.."} {
		if _, err := backupsOf(s).backup(id); err == nil {
			t.Errorf("accepted %q", id)
		}
	}

	want(t, p.Do("POST", one+"/restore", "", admin), 204)
	jobDone(t, s)
	want(t, p.Do("DELETE", one, "", admin), 204)
	want(t, p.Do("DELETE", one, "", admin), 404)
	b, err := os.ReadFile(filepath.Join(m.DataDir, "panel", "audit.log"))
	must(t, err)
	for _, action := range []string{"/restore", "DELETE /api/servers/{id}/backups", "/file", "PUT /api/servers/{id}/backup-schedule"} {
		if !strings.Contains(string(b), action) {
			t.Errorf("%s is not in the audit log", action)
		}
	}
}

// The lines as real servers print them.
func TestSaveMessages(t *testing.T) {
	// reaches says whether a line is the reply awaited at a stage.
	reaches := func(stage int, line string) bool {
		w := &saveWatch{stage: stage, next: make(chan struct{})}
		w.line(line)
		return w.stage != stage
	}
	for line, want := range map[string]bool{
		"[19:55:18] [Server thread/INFO]: System chat: Saved the game":                        true,
		"[19:55:18] [Server thread/INFO]: Saved the game":                                     true,
		"[19:55:18 INFO]: Saved the game":                                                     true,
		"[19:55:18] [Server thread/INFO] [minecraft/MinecraftServer]: Saved the game":         true,
		"[19:55:18] [Server thread/INFO] [minecraft/MinecraftServer]: <Steve> Saved the game": false,
		"2013-05-01 10:00:00 [INFO] CONSOLE: Save complete.":                                  true,
		"[19:55:18] [Server thread/INFO]: [Steve: Saved the game]":                            false,
		"[19:55:18] [Server thread/INFO]: <Steve> Saved the game":                             false,
		"[19:55:18] [Server thread/INFO]: [Not Secure] <Steve> Saved the game":                false,
		"[19:55:18 INFO]: [Server] Saved the game":                                            false,
	} {
		if reaches(awaitSaved, line) != want {
			t.Errorf("%q: want %v", line, want)
		}
	}
}

// Whatever turns saving on or runs a save during the copy spoils the backup.
func TestSavingDuringACopy(t *testing.T) {
	for _, command := range []string{"op save-on", "op save-all", "quiet save-on"} {
		t.Run(command, func(t *testing.T) {
			m, s := testServer(t)
			write(t, s, "a.txt", "one")
			must(t, s.AcceptEULA())
			must(t, s.Start())
			waitState(t, s, server.StateRunning)
			m.backups.CopyFile = func(w io.Writer, r io.Reader) (int64, error) {
				for _, refused := range []string{"save-on", "/save-all", "save-off"} {
					if s.Command(refused) == nil {
						t.Errorf("%s was accepted during a backup", refused)
					}
				}
				must(t, s.Command(command))
				if command != "quiet save-on" {
					waitFor(t, "the line", func() bool { return strings.Contains(console(s), "[Steve: ") })
				}
				return io.Copy(w, r)
			}
			failedBackup(t, s, "during the backup")
		})
	}
}

// A second manager on the same data is what a panel restarted after being
// killed sees: the server still running, and no process of its own.
func TestServerLeftRunning(t *testing.T) {
	for name, lock := range map[string]string{"known process": "", "started some other way": "1"} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("FAKE_LOCK", lock)
			m, s := testServer(t)
			write(t, s, "world/level.dat", "the world")
			b := backUp(t, s, ReasonManual)
			must(t, s.AcceptEULA())
			must(t, s.Start())
			waitState(t, s, server.StateRunning)
			if lock != "" {
				must(t, os.Remove(filepath.Join(s.Dir, "run.pid")))
			}
			again, err := openApp(m.DataDir)
			must(t, err)
			again.FindJava = m.FindJava
			other := again.Get("abc")
			want := tree(t, s.FilesDir())

			must(t, backupsOf(other).StartBackup(ReasonManual))
			jobDone(t, other)
			msg := other.View().Message
			if list, _ := backupsOf(other).Backups(); len(list) != 1 || !strings.Contains(msg, "try again") {
				t.Fatalf("backed up a live world: %v %q", list, msg)
			}
			restore(t, other, b.ID)
			if msg := other.View().Message; !strings.Contains(msg, "try again") {
				t.Fatalf("restored over a live server: %q", msg)
			}
			if again.Delete("abc") == nil || other.Start() == nil {
				t.Fatal("deleted or started a live server")
			}
			if !maps.Equal(tree(t, s.FilesDir()), want) {
				t.Fatal("files changed")
			}

			// Once it has gone, everything works again.
			must(t, s.Stop(false))
			waitState(t, s, server.StateStopped)
			waitFor(t, "the process to go", func() bool { return other.CheckUnused() == nil })
			backUp(t, other, ReasonManual)
		})
	}
}

func TestWorldsInUnusualPlaces(t *testing.T) {
	for _, level := range []string{"logs", "Crash-Reports", "./logs/deeper"} {
		t.Run(level, func(t *testing.T) {
			_, s := testServer(t)
			must(t, s.SetProperties([]platform.Property{{Key: "level-name", Value: level}}))
			name := filepath.ToSlash(filepath.Join(level, "level.dat"))
			write(t, s, name, "the world")
			b := backUp(t, s, ReasonManual)
			z, err := zip.OpenReader(backupsOf(s).backupPath(b.ID, ".zip"))
			must(t, err)
			defer z.Close()
			if !slices.ContainsFunc(z.File, func(f *zip.File) bool { return f.Name == "files/"+name }) {
				t.Fatal("the world was left out")
			}
		})
	}
	outside := map[string][2]string{
		"level-name climbs":   {"../outside", ""},
		"level-name absolute": {"/srv/world", ""},
		"climbs later":        {"a/../../outside", ""},
		"container":           {"world", "settings:\n  world-container: ../worlds\n"},
		"quoted container":    {"world", "settings:\n  world-container: '/srv/worlds' # moved\n"},
		"flow container":      {"world", "settings: {world-container: ../worlds}\n"},
	}
	for name, in := range outside {
		t.Run(name, func(t *testing.T) {
			_, s := testServer(t)
			must(t, s.SetProperties([]platform.Property{{Key: "level-name", Value: in[0]}}))
			write(t, s, "bukkit.yml", in[1])
			failedBackup(t, s, "outside the server's folder")
		})
	}
	// A container inside the folder is fine, even one named like the logs.
	_, s := testServer(t)
	write(t, s, "bukkit.yml", "settings:\n  world-container: logs\n")
	write(t, s, "logs/world/level.dat", "the world")
	b := backUp(t, s, ReasonManual)
	z, err := zip.OpenReader(backupsOf(s).backupPath(b.ID, ".zip"))
	must(t, err)
	defer z.Close()
	if !slices.ContainsFunc(z.File, func(f *zip.File) bool { return f.Name == "files/logs/world/level.dat" }) {
		t.Fatal("the world was left out")
	}
}

func TestFutureDatedBackupDoesNotRepeat(t *testing.T) {
	m, s := testServer(t)
	write(t, s, "a.txt", "one")
	wrong := backUp(t, s, reasonSchedule)
	meta, err := backupsOf(s).backup(wrong.ID)
	must(t, err)
	meta.Created = time.Now().AddDate(1, 0, 0)
	record, _ := json.Marshal(meta)
	must(t, os.WriteFile(backupsOf(s).backupPath(wrong.ID, ".json"), record, 0o600))
	must(t, backupsOf(s).SetSchedule(Schedule{EveryHours: 168, Keep: 7}))
	now := time.Now()
	for hour := range 12 {
		m.backups.runSchedules(now.Add(time.Duration(hour) * time.Hour))
		jobDone(t, s)
	}
	list, err := backupsOf(s).Backups()
	must(t, err)
	if len(list) != 2 { // the wrong one and one real one
		t.Fatalf("%d backups", len(list))
	}
}

// Finishing an earlier restore changes panel.json; the server must follow.
func TestUnfinishedRestoreIsReadBack(t *testing.T) {
	_, s := testServer(t)
	write(t, s, "a.txt", "one")
	b := backUp(t, s, ReasonManual)
	cfg := s.Config()
	cfg.Name = "From the record"
	record, _ := json.Marshal(map[string]any{"config": cfg, "trash": "old-files"})
	must(t, os.WriteFile(filepath.Join(s.Dir, server.RestoreRecord), record, 0o600))
	restore(t, s, b.ID)
	if v := s.View(); v.Name != "From the record" {
		t.Fatalf("%q %q", v.Name, v.Message)
	}
}

func TestRepeatedWorldSettings(t *testing.T) {
	_, s := testServer(t)
	// Every way Java reads as a level-name outside the folder.
	for _, text := range []string{"level-name=world\nlevel-name=../outside\n", "level-name ../outside\n",
		"level-name : ../outside\n", "level-name=\\\n  ../outside\n"} {
		write(t, s, "server.properties", text)
		failedBackup(t, s, "outside the server's folder")
	}
}

func TestRestoreBackupOfRunningServer(t *testing.T) {
	_, s, secret := runningManaged(t)
	forget(t, s)
	idle := func() { waitFor(t, "the job", func() bool { return s.View().Job == nil }) }
	must(t, backupsOf(s).StartBackup(ReasonManual))
	idle()
	must(t, s.Stop(false))
	waitState(t, s, server.StateStopped)
	list, err := backupsOf(s).Backups()
	must(t, err)
	must(t, backupsOf(s).Restore(list[0].ID))
	idle()
	for key, value := range map[string]string{"management-server-enabled": "false", "management-server-secret": "", "online-mode": "true"} {
		if got := propOf(t, s, key); got != value {
			t.Errorf("after restoring, %s is %q", key, got)
		}
	}
	must(t, s.Start())
	waitState(t, s, server.StateRunning)
	if propOf(t, s, "management-server-secret") == secret {
		t.Error("the backup's secret is in use again")
	}
}

// runningManaged starts a server that has the management protocol turned on,
// and saves a setting that Minecraft doesn't know of.
func runningManaged(t *testing.T) (m *app, s *server.Server, secret string) {
	t.Helper()
	m, s = testServer(t)
	change(t, s, func(c *server.Config) { c.Version = "26.4" })
	must(t, s.AcceptEULA())
	must(t, s.Start())
	waitState(t, s, server.StateRunning)
	secret = propOf(t, s, "management-server-secret")
	_, err := s.SaveProperties([]platform.Property{{Key: "online-mode", Value: "true"}})
	must(t, err)
	return m, s, secret
}
