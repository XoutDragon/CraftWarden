package update

import (
	"bytes"
	"crypto/sha512"
	"encoding/hex"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"craftwarden/internal/backup"
	"craftwarden/internal/catalog"
	"craftwarden/internal/content"
	"craftwarden/internal/fakes"
	"craftwarden/internal/platform"
	"craftwarden/internal/server"
	"craftwarden/internal/system"
)

func check(t *testing.T, s *server.Server, version string) UpdateCheck {
	t.Helper()
	got, err := updatesOf(s).CheckUpdate(t.Context(), version, "")
	must(t, err)
	return got
}

func statuses(c UpdateCheck) string {
	var out []string
	for _, it := range c.Items {
		out = append(out, it.File+"="+it.Status)
	}
	slices.Sort(out)
	return strings.Join(out, " ")
}

func TestUpdateSucceeds(t *testing.T) {
	_, s, mr := updatable(t)
	release(mr, "a", false, "required:d")
	release(mr, "d", false)
	release(mr, "old", true)
	mr.Add("both", "1", "release").GameVersions = []string{"1.21", "26.4"}
	for _, project := range []string{"a", "old", "both"} {
		add(t, modsOf(s), project)
	}
	write(t, s, "mods/hand.jar", "by hand")
	startRunning(t, s)

	options, err := updatesOf(s).UpdateOptions(t.Context())
	must(t, err)
	if !slices.Equal(options.Minecraft, []string{"26.4"}) || options.Current != "1.21" {
		t.Fatalf("%+v", options)
	}
	got := check(t, s, "26.4")
	want := "a-1.jar=ready both-1.jar=unchanged d-2.jar=added hand.jar=missing old-1.jar=missing"
	if statuses(got) != want {
		t.Fatalf("%s, want %s", statuses(got), want)
	}
	// Nothing is turned off without being told to.
	for _, disable := range [][]string{nil, {"hand.jar"}, {"old-1.jar"}} {
		if err := updatesOf(s).StartUpdate(got.CheckID, disable, nil); err == nil {
			t.Fatalf("started with only %v", disable)
		}
	}
	if err := updatesOf(s).StartUpdate(got.CheckID, nil, []string{"old-1.jar", "hand.jar"}); err == nil {
		t.Fatal("kept a mod known not to fit")
	}
	must(t, updatesOf(s).StartUpdate(got.CheckID, []string{"old-1.jar"}, []string{"hand.jar"}))
	for name, err := range map[string]error{
		"start": s.Start(), "restart": s.Stop(true), "settings": s.Update("x", 1024),
		"properties": s.SetProperties([]platform.Property{{Key: "motd", Value: "x"}}), "backup": backupsOf(s).StartBackup(backup.ReasonManual),
	} {
		if err == nil {
			t.Errorf("%s was allowed during an update", name)
		}
	}
	updateDone(t, s)
	if msg := s.View().Message; msg != "" {
		t.Fatalf("%s\n%s", msg, console(s))
	}
	v := s.View()
	if v.Version != "26.4" || v.State != server.StateRunning {
		t.Fatalf("%+v\n%s", v, console(s))
	}
	wantFiles(t, s, "a-2.jar", "both-1.jar", "d-2.jar", "hand.jar", "old-1.jar.disabled")
	if got := read(t, s, "server.jar"); got != "minecraft" {
		t.Errorf("server.jar is %q", got)
	}
	if read(t, s, "libraries/old.jar") != "" || read(t, s, "config/mine.toml") != "mine" || read(t, s, "world/level.dat") != "converted" {
		t.Error("the folder is not as expected", tree(t, s.FilesDir()))
	}
	if in := item(t, modsOf(s), "a-2.jar"); in.VersionID != "a-2" || !in.Enabled {
		t.Errorf("%+v", in)
	}
	noLeftovers(t, s)

	// The backup from before has the old world, version and record of mods.
	backups, err := backupsOf(s).Backups()
	must(t, err)
	if len(backups) != 1 || backups[0].Reason != backup.ReasonUpdate || backups[0].Version != "1.21" {
		t.Fatalf("%+v", backups)
	}
	must(t, s.Stop(false))
	waitState(t, s, server.StateStopped)
	restore(t, backupsOf(s), backups[0].ID)
	if s.View().Version != "1.21" || read(t, s, "world/level.dat") != "the world" {
		t.Fatalf("%+v", s.View())
	}
	wantFiles(t, s, "a-1.jar", "both-1.jar", "hand.jar", "old-1.jar")
	if in := item(t, modsOf(s), "a-1.jar"); in.VersionID != "a-1" {
		t.Errorf("after restoring: %+v", in)
	}
	records, err := modsOf(s).ReadRecords()
	must(t, err)
	if _, stale := records["a-2.jar"]; stale || records["a-1.jar"].VersionID != "a-1" {
		t.Errorf("content.json after restoring: %v", records)
	}
}

func TestStoppedServerStaysStopped(t *testing.T) {
	_, s, _ := updatable(t, "a")
	got := check(t, s, "26.4")
	must(t, updatesOf(s).StartUpdate(got.CheckID, nil, nil))
	updateDone(t, s)
	waitState(t, s, server.StateStopped)
	if v := s.View(); v.Version != "26.4" || v.Message != "" {
		t.Fatalf("%+v", v)
	}
	noLeftovers(t, s)
}

// failures are the ways an update can go wrong, with what the message says.
var failures = []struct {
	name, mod, says string
	spoil           func(m *app, mr *fakes.ModSite)
}{
	{"crash", "crash", "the new version stopped", nil},
	{"never ready", "hang", "was not running after", func(m *app, _ *fakes.ModSite) { m.updates.TrialTimeout = 300 * time.Millisecond }},
	{"backup", "a", "the backup before it could not be made", func(m *app, _ *fakes.ModSite) {
		m.DiskSpace = func(dir string) (int64, int64, bool) {
			return 0, 1 << 40, filepath.Base(filepath.Dir(dir)) == "backups"
		}
	}},
	{"download", "a", "could not download", func(_ *app, mr *fakes.ModSite) {
		mr.Mu.Lock()
		defer mr.Mu.Unlock()
		mr.Files["/a-2.jar"] = []byte("not what was promised")
	}},
}

func TestFailedUpdateChangesNothing(t *testing.T) {
	for _, c := range failures {
		t.Run(c.name, func(t *testing.T) {
			m, s, mr := updatable(t, c.mod)
			startRunning(t, s)
			before := stateOf(t, s)
			first := *s.View().StartedAt
			got := check(t, s, "26.4")
			if c.spoil != nil {
				c.spoil(m, mr)
			}
			must(t, updatesOf(s).StartUpdate(got.CheckID, nil, nil))
			updateDone(t, s)
			waitState(t, s, server.StateRunning)
			if msg := s.View().Message; !strings.Contains(msg, c.says) || strings.Contains(msg, m.DataDir) {
				t.Errorf("message %q, want %q", msg, c.says)
			}
			if after := stateOf(t, s); !after.Same(before) {
				t.Errorf("not as before:\n%v\n%v", after, before)
			}
			noLeftovers(t, s)
			if c.name == "download" && !s.View().StartedAt.Equal(first) {
				t.Error("the old server was stopped for a download that failed")
			}
			if c.name == "crash" {
				log, err := os.ReadFile(filepath.Join(s.Dir, failedLog))
				must(t, err)
				if !strings.Contains(string(log), "Failed to load crash-2.jar") {
					t.Errorf("log: %s", log)
				}
			}
		})
	}
}

// snapshot copies the data folder as a power cut would leave it: no process
// survives one, so run.pid is left out. It is called from the job, so it reports
// with Error, which lets the job carry on.
func snapshot(t *testing.T, m *app) string {
	t.Helper()
	to := filepath.Join(t.TempDir(), "data")
	err := filepath.WalkDir(m.DataDir, func(p string, d fs.DirEntry, err error) error {
		// run.pid goes as soon as the process does, so it may vanish mid-walk.
		if d != nil && strings.HasPrefix(d.Name(), "run.pid") {
			return nil
		}
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(m.DataDir, p)
		if err != nil {
			return err
		}
		if d.IsDir() {
			return os.MkdirAll(filepath.Join(to, rel), 0o700)
		}
		b, err := os.ReadFile(p)
		// Windows won't let a lock another process holds be read.
		if err != nil && (d.Name() == "session.lock" || d.Name() == "lock") {
			return nil
		}
		if err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(to, rel), b, 0o600)
	})
	if err != nil {
		t.Error(err)
	}
	return to
}

func reopen(t *testing.T, dataDir string) *server.Server {
	t.Helper()
	m, err := openApp(dataDir)
	must(t, err)
	s := m.Get("abc")
	if s == nil {
		t.Fatal("the server is gone")
	}
	return s
}

func TestPanelStoppingAtAnyStep(t *testing.T) {
	for _, mod := range []string{"a", "crash"} {
		t.Run(mod, func(t *testing.T) {
			m, s, _ := updatable(t, mod)
			before := stateOf(t, s)
			snapshots := map[string]string{}
			var points []string
			m.updates.updateHook = func(point string) {
				points = append(points, point)
				snapshots[point] = snapshot(t, m)
			}
			got := check(t, s, "26.4")
			must(t, updatesOf(s).StartUpdate(got.CheckID, nil, nil))
			updateDone(t, s)
			after := stateOf(t, s)
			wantPoints := []string{"recorded", "downloaded", "stopped", "backed-up", "copied", "applied",
				"swap-recorded", "old-moved", "new-moved", "settings-written", "trial-started"}
			if mod == "a" {
				wantPoints = append(wantPoints, "trial-passed", "done-recorded", "old-removed")
				if after.Same(before) || s.View().Version != "26.4" {
					t.Fatalf("not updated: %s", s.View().Message)
				}
			} else {
				wantPoints = append(wantPoints, "rollback-recorded", "failed-moved", "old-back", "records-back")
				if !after.Same(before) {
					t.Fatalf("not rolled back: %s", s.View().Message)
				}
			}
			if !slices.Equal(points, wantPoints) {
				t.Fatalf("passed %v, want %v", points, wantPoints)
			}
			for _, point := range points {
				old := reopen(t, snapshots[point])
				want := before
				if point == "done-recorded" || point == "old-removed" {
					want = after
				}
				got := stateOf(t, old)
				// The folder of the server differs from one copy to the next.
				if !got.Same(want) || old.Look().Stuck != "" {
					t.Errorf("stopped at %s: stuck %q\n%v\nwant %v", point, old.Look().Stuck, got, want)
				}
				noLeftovers(t, old)
			}
		})
	}
}

// A killed panel leaves the version on trial running. Nothing is undone, and
// nothing else touches the files, until that process has gone.
func TestMinecraftLeftRunningDuringATrial(t *testing.T) {
	if _, err := exec.LookPath("sleep"); err != nil {
		t.Skip("needs a program to stand in for the process left behind")
	}
	m, s, _ := updatable(t, "a")
	before := stateOf(t, s)
	var at string
	m.updates.updateHook = func(point string) {
		if point == "trial-started" {
			at = snapshot(t, m)
		}
	}
	got := check(t, s, "26.4")
	must(t, updatesOf(s).StartUpdate(got.CheckID, nil, nil))
	updateDone(t, s)

	left := exec.Command("sleep", "60")
	must(t, left.Start())
	t.Cleanup(func() { _ = left.Process.Kill() })
	id, ok := system.ProcessIdentity(left.Process.Pid)
	if !ok {
		t.Fatal("no identity")
	}
	dir := filepath.Join(at, "servers", "abc")
	must(t, os.WriteFile(filepath.Join(dir, "run.pid"), []byte(strconv.Itoa(left.Process.Pid)+" "+id), 0o600))

	old := reopen(t, at)
	panelOf(old).FindJava = func(int) (string, error) { return os.Executable() }
	t.Cleanup(func() { panelOf(old).Close(5 * time.Second) })
	if !strings.Contains(old.View().Message, "still running") {
		t.Fatalf("%+v", old.View())
	}
	for name, err := range map[string]error{
		"start": old.Start(), "backup": backupsOf(old).StartBackup(backup.ReasonManual), "settings": old.Update("x", 1024),
		"eula": old.AcceptEULA(), "upload": func() error {
			_, err := modsOf(old).Upload("new.jar", bytes.NewReader(fakes.Jar(t)))
			return err
		}(),
	} {
		if err == nil {
			t.Errorf("%s was allowed", name)
		}
	}

	must(t, os.WriteFile(filepath.Join(dir, "files", "world", "region", "r.9.9.mca"), []byte("hours of play"), 0o600))
	must(t, left.Process.Kill())
	_ = left.Wait()
	startRunning(t, old)
	// Start undid it, and still says so once the server is up.
	msg := old.View().Message
	if !strings.Contains(msg, "data/trash/") || !strings.Contains(console(old), msg) {
		t.Errorf("message %q, console %q", msg, console(old))
	}
	if found := everywhere(t, filepath.Join(at, "trash"), "hours of play"); len(found) != 1 {
		t.Errorf("the played world is in %v", found)
	}
	if after := stateOf(t, old); !after.Same(before) {
		t.Errorf("not as before:\n%v\n%v", after, before)
	}
}

func TestStoppingDuringTheTrialGivesUp(t *testing.T) {
	for _, how := range []string{"stop", "kill", "command", "shutdown"} {
		t.Run(how, func(t *testing.T) {
			m, s, _ := updatable(t, "a")
			m.updates.trialSettle = time.Minute
			before := stateOf(t, s)
			got := check(t, s, "26.4")
			must(t, updatesOf(s).StartUpdate(got.CheckID, nil, nil))
			waitFor(t, "the trial", func() bool {
				v := s.View()
				return v.State == server.StateRunning && v.Version == "26.4"
			})
			switch how {
			case "stop":
				must(t, s.Stop(false))
			case "kill":
				must(t, s.Kill())
			case "command":
				must(t, s.Command("stop"))
			case "shutdown":
				m.Close(10 * time.Second)
			}
			updateDone(t, s)
			if after := stateOf(t, s); !after.Same(before) || s.View().State != server.StateStopped {
				t.Errorf("%+v\n%v\nwant %v", s.View(), after, before)
			}
			noLeftovers(t, s)
		})
	}
}

func TestChecksThatNoLongerHold(t *testing.T) {
	_, s, mr := updatable(t, "a")
	_, err := updatesOf(s).CheckUpdate(t.Context(), "1.18.2", "")
	if err == nil {
		t.Fatal("offered an older Minecraft")
	}
	got := check(t, s, "26.4")
	updatesOf(s).check.made = time.Now().Add(-2 * time.Hour)
	if err := updatesOf(s).StartUpdate(got.CheckID, nil, nil); err == nil {
		t.Fatal("used an old check")
	}
	got = check(t, s, "26.4")
	release(mr, "b", false)
	add(t, modsOf(s), "b")
	if err := updatesOf(s).StartUpdate(got.CheckID, nil, nil); err == nil || !strings.Contains(err.Error(), "changed") {
		t.Fatalf("used a check made before a mod was added: %v", err)
	}
}

func TestUpdateRefusesBrokenChoices(t *testing.T) {
	_, s, mr := updatable(t)
	release(mr, "lib", true)
	mr.Add("app", "1", "release", "required:lib")
	mr.Versions["app-1"].GameVersions = []string{"1.21", "26.4"}
	add(t, modsOf(s), "app")
	got := check(t, s, "26.4")
	err := updatesOf(s).StartUpdate(got.CheckID, []string{"lib-1.jar"}, nil)
	if err == nil || !strings.Contains(err.Error(), "needs") {
		t.Fatalf("turned off what another needs: %v", err)
	}
	must(t, updatesOf(s).StartUpdate(got.CheckID, []string{"lib-1.jar", "app-1.jar"}, nil))
	updateDone(t, s)
	wantFiles(t, s, "app-1.jar.disabled", "lib-1.jar.disabled")
}

func TestUpdateAModpack(t *testing.T) {
	for _, level := range []string{"world", "worlds/main"} {
		t.Run(path.Base(level), func(t *testing.T) { updateAModpack(t, level) })
	}
}

func updateAModpack(t *testing.T, level string) {
	m, h, mr := packed(t)
	m.updates.Hurry()
	// A version whose file is a pack on the fake Modrinth's download server.
	release := func(number string, day int, pack []byte) {
		v := mr.Add("thepack", number, "release")
		sum := sha512.Sum512(pack)
		v.Files[0].Filename = number + ".mrpack"
		v.Files[0].Hashes.SHA512 = hex.EncodeToString(sum[:])
		v.Files[0].Size = int64(len(pack))
		v.Published = time.Date(2026, 3, day, 0, 0, 0, 0, time.UTC)
		mr.Files[strings.TrimPrefix(v.Files[0].URL, m.Installer.Modrinth.CDN)] = pack
	}
	release("1", 1, fakes.Mrpack(t, fakes.FabricDeps, []fakes.PackFile{h.File("mods/core.jar", "core 1"), h.File("mods/gone.jar", "gone")},
		fakes.Entry{Name: "overrides/config/same.toml", Content: "same 1"},
		fakes.Entry{Name: "overrides/config/edited.toml", Content: "edited 1"},
		fakes.Entry{Name: "overrides/config/dropped.toml", Content: "dropped"}))
	release("2", 2, fakes.Mrpack(t, fakes.FabricDeps, []fakes.PackFile{h.File("mods/core2.jar", "core 2"), h.File("mods/fresh.jar", "fresh")},
		fakes.Entry{Name: "overrides/config/same.toml", Content: "same 2"},
		fakes.Entry{Name: "overrides/config/edited.toml", Content: "edited 2"},
		fakes.Entry{Name: "overrides/" + level + "/level.dat", Content: "the pack's world"},
		fakes.Entry{Name: "overrides/" + level + "/region/r.5.5.mca", Content: "the pack's chunks"}))

	v, err := m.packs.CreateFromPack(t.Context(), "P", server.PackChoice{ProjectID: "thepack", VersionID: "thepack-1"}, 1024)
	must(t, err)
	s := m.Get(v.ID)
	waitFor(t, "setup", func() bool { return s.View().Job == nil })
	write(t, s, "config/edited.toml", "mine")
	write(t, s, "config/added.toml", "added")
	write(t, s, "mods/own.jar", "my own mod")
	write(t, s, level+"/level.dat", "the world")
	must(t, s.SetProperties([]platform.Property{{Key: "server-port", Value: "45872"}, {Key: "level-name", Value: level}}))
	must(t, s.AcceptEULA())

	options, err := updatesOf(s).UpdateOptions(t.Context())
	must(t, err)
	if options.Pack == nil || len(options.Pack.Versions) != 1 || options.Pack.Versions[0].VersionID != "thepack-2" {
		t.Fatalf("%+v", options.Pack)
	}
	if _, err := updatesOf(s).CheckUpdate(t.Context(), "26.4", ""); err == nil {
		t.Fatal("updated a pack's server without its pack")
	}
	got, err := updatesOf(s).CheckUpdate(t.Context(), "", "thepack-2")
	must(t, err)
	want := "core.jar=removed core2.jar=added fresh.jar=added gone.jar=removed own.jar=missing"
	if statuses(got) != want {
		t.Fatalf("%s, want %s", statuses(got), want)
	}
	must(t, updatesOf(s).StartUpdate(got.CheckID, nil, []string{"own.jar"}))
	updateDone(t, s)
	if msg := s.View().Message; msg != "" {
		t.Fatalf("%s\n%s", msg, console(s))
	}
	wantFiles(t, s, "core2.jar", "fresh.jar", "own.jar")
	for path, want := range map[string]string{
		"config/same.toml": "same 2", "config/edited.toml": "mine", "config/edited.toml.new": "edited 2",
		"config/added.toml": "added", "config/dropped.toml": "", level + "/level.dat": "the world", level + "/region/r.5.5.mca": "",
	} {
		if got := read(t, s, path); got != want {
			t.Errorf("%s is %q, want %q", path, got, want)
		}
	}
	info, err := updatesOf(s).modpack()
	must(t, err)
	if info.VersionID != "thepack-2" {
		t.Errorf("%+v", info)
	}
}

// An update takes the Bedrock players switch along: GeyserMC's files stay with
// it, ViaVersion is added when the new version needs it, and where Geyser can't
// go yet the switch is turned off, which has to be asked for.
func TestUpdateWithBedrockPlayers(t *testing.T) {
	for _, c := range []struct {
		name, speaks, items string
		off                 bool
	}{
		{"still fits", "26.3", "Geyser-Spigot.jar=unchanged floodgate-spigot.jar=unchanged", false},
		{"needs ViaVersion", "26.4", "Geyser-Spigot.jar=unchanged " + content.ViaProject + "-2.jar=added " +
			"floodgate-spigot.jar=unchanged", false},
		{"not supported yet", "1.21", "Geyser-Spigot.jar=missing floodgate-spigot.jar=missing", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			m, s := testServer(t)
			fakes.Services(t, m.Installer)
			fakes.Geyser(t, m.Installer, nil)
			mr := fakes.Modrinth(t, m.Installer)
			m.updates.Hurry()
			mr.Publish(geyserProject, "1.21", "fabric")
			change(t, s, func(c *server.Config) { c.Kind, c.Launch = platform.KindPaper, []string{"-jar", "paper.jar", "nogui"} })
			must(t, os.MkdirAll(backupDir(s), 0o700))
			write(t, s, "paper.jar", "old paper")
			turnOn(t, modsOf(s))
			must(t, s.AcceptEULA())
			// Geyser moves on, or doesn't, before the update.
			if c.speaks != "1.21" {
				mr.Publish(geyserProject, c.speaks, "fabric")
			}
			// One address is only asked every ten minutes, so use another.
			m.Installer.Modrinth.API = strings.Replace(m.Installer.Modrinth.API, "127.0.0.1", "localhost", 1)
			mr.Add(content.ViaProject, "2", "release").GameVersions = []string{"26.3"}
			before := stateOf(t, s)

			got := check(t, s, "26.3")
			if statuses(got) != c.items {
				t.Fatalf("%s, want %s", statuses(got), c.items)
			}
			var disable []string
			if c.off {
				if err := updatesOf(s).StartUpdate(got.CheckID, nil, nil); err == nil {
					t.Fatal("turned Bedrock players off without being told to")
				}
				if !stateOf(t, s).Same(before) {
					t.Fatal("a refused update changed something")
				}
				disable = []string{"Geyser-Spigot.jar", "floodgate-spigot.jar"}
			}
			must(t, updatesOf(s).StartUpdate(got.CheckID, disable, nil))
			updateDone(t, s)
			if msg := s.View().Message; msg != "" || s.View().Version != "26.3" {
				t.Fatalf("%q\n%s", msg, console(s))
			}
			if s.Config().Geyser == c.off {
				t.Errorf("switch is %v", s.Config().Geyser)
			}
			switch {
			case c.off:
				wantPlugins(t, s)
			case c.speaks == "26.4":
				wantPlugins(t, s, "Geyser-Spigot.jar", content.ViaProject+"-2.jar", "floodgate-spigot.jar")
			default:
				wantPlugins(t, s, "Geyser-Spigot.jar", "floodgate-spigot.jar")
			}
			noLeftovers(t, s)
		})
	}
}

// everywhere lists the files under dir that hold text.
func everywhere(t *testing.T, dir, text string) (found []string) {
	t.Helper()
	must(t, filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			if b, _ := os.ReadFile(p); strings.Contains(string(b), text) {
				found = append(found, p)
			}
		}
		return nil
	}))
	return found
}

// If the update can't be recorded as done, the new version is ended rather than
// left for players to carry on with, so nothing played on it is lost by a later restart.
func TestNotBeingAbleToRecordSuccessUndoesAtOnce(t *testing.T) {
	m, s, _ := updatable(t, "a")
	startRunning(t, s)
	before := stateOf(t, s)
	m.updates.updateHook = func(p string) {
		if p == "trial-passed" { // where the record would be written
			_ = os.Mkdir(filepath.Join(s.Dir, updateRecord+".tmp"), 0o700)
		}
	}
	must(t, updatesOf(s).StartUpdate(check(t, s, "26.4").CheckID, nil, nil))
	updateDone(t, s)
	// The same fault stops the old files being put back for now.
	if v := s.View(); v.State == server.StateRunning || v.State == server.StateStarting || s.Look().Stuck == "" {
		t.Fatalf("stuck %q, %+v", s.Look().Stuck, v)
	}
	must(t, os.Remove(filepath.Join(s.Dir, updateRecord+".tmp")))
	m.updates.updateHook = nil
	must(t, s.Start())
	waitState(t, s, server.StateRunning)
	if after := stateOf(t, s); !after.Same(before) || s.Look().Stuck != "" || s.View().Version != "1.21" {
		t.Fatalf("stuck %q, %+v\n%v", s.Look().Stuck, s.View(), after)
	}
	noLeftovers(t, s)
}

// A Minecraft that outlives the panel can be played on for as long as it runs.
// Undoing the update must not delete that.
func TestPlayAfterThePanelDiedIsKept(t *testing.T) {
	m, s, _ := updatable(t, "a")
	before := stateOf(t, s)
	var at string
	m.updates.updateHook = func(p string) {
		if p == "trial-started" {
			at = snapshot(t, m)
		}
	}
	must(t, updatesOf(s).StartUpdate(check(t, s, "26.4").CheckID, nil, nil))
	updateDone(t, s)
	played := filepath.Join(at, "servers", "abc", "files", "world", "region", "r.9.9.mca")
	must(t, os.WriteFile(played, []byte("hours of play"), 0o600))
	old := reopen(t, at)
	if got := stateOf(t, old); !got.Same(before) {
		t.Fatalf("not undone: %v", got)
	}
	if found := everywhere(t, filepath.Join(at, "trash"), "hours of play"); len(found) != 1 {
		t.Errorf("the played world is in %v", found)
	}
	if msg := old.View().Message; !strings.Contains(msg, "undone") || !strings.Contains(msg, "data/trash/") {
		t.Errorf("message %q", msg)
	}
	noLeftovers(t, old)
}

// A restore that was never finished would be finished by the next start, over
// whatever an update had made since.
func TestAnUnfinishedRestoreStopsAnUpdate(t *testing.T) {
	_, s, _ := updatable(t, "a")
	got := check(t, s, "26.4")
	must(t, os.WriteFile(filepath.Join(s.Dir, server.RestoreRecord), []byte("{}"), 0o600))
	if _, err := updatesOf(s).CheckUpdate(t.Context(), "26.4", ""); err == nil || !strings.Contains(err.Error(), "restore") {
		t.Errorf("check: %v", err)
	}
	if err := updatesOf(s).StartUpdate(got.CheckID, nil, nil); err == nil || !strings.Contains(err.Error(), "restore") {
		t.Errorf("start: %v", err)
	}
}

func TestAnOldFolderThatWillNotGoDoesNotLockTheServer(t *testing.T) {
	m, s, _ := updatable(t, "a")
	var stubborn string
	m.updates.updateHook = func(p string) {
		if p == "done-recorded" {
			stubborn = filepath.Join(s.Dir, beforeDir, "config")
			_ = os.Chmod(stubborn, 0o500) // what is in it can't be removed
		}
	}
	must(t, updatesOf(s).StartUpdate(check(t, s, "26.4").CheckID, nil, nil))
	updateDone(t, s)
	trashed, _ := filepath.Glob(filepath.Join(m.DataDir, "trash", "*-before-update", "config"))
	for _, dir := range append(trashed, stubborn) {
		_ = os.Chmod(dir, 0o700)
	}
	if s.Look().Stuck != "" || s.View().Version != "26.4" {
		t.Fatalf("stuck %q, %+v", s.Look().Stuck, s.View())
	}
	backUp(t, backupsOf(s), backup.ReasonManual)
}

func TestAServerThatDoesNotStopIsStartedAgain(t *testing.T) {
	m, s, _ := updatable(t, "a")
	startRunning(t, s)
	before := stateOf(t, s)
	m.StopTimeout = 100 * time.Millisecond
	must(t, s.Command("slowstop"))
	first := *s.View().StartedAt
	must(t, updatesOf(s).StartUpdate(check(t, s, "26.4").CheckID, nil, nil))
	updateDone(t, s)
	if !strings.Contains(s.View().Message, "did not stop") {
		t.Errorf("message %q", s.View().Message)
	}
	waitFor(t, "it to start again", func() bool {
		v := s.View()
		return v.State == server.StateRunning && v.StartedAt.After(first)
	})
	if after := stateOf(t, s); !after.Same(before) {
		t.Errorf("changed: %v", after)
	}
	noLeftovers(t, s)
}

func TestUpdateModsFromCurseForge(t *testing.T) {
	m, s, _ := updatable(t)
	f := fakes.KeyedCurseForge(t, m.Installer)
	f.Mod(11, catalog.CurseMods, "Alpha")
	f.Mod(12, catalog.CurseMods, "Library")
	f.Mod(13, catalog.CurseMods, "Shy")
	f.Jar(11, 1001, "alpha.jar")
	f.Jar(13, 1005, "shy.jar")
	addCurse(t, modsOf(s), "11")
	addCurse(t, modsOf(s), "13")
	newer := func(project, id int64, name string, needs ...int64) {
		f.Jar(project, id, name, needs...)
		f.Mu.Lock()
		defer f.Mu.Unlock()
		f.Files[id].GameVersions = []string{"26.4", "Fabric"}
	}
	newer(11, 1003, "alpha-2.jar", 12)
	newer(12, 1004, "library.jar")
	newer(13, 1006, "shy-2.jar")
	f.Block(1006) // only people may download it

	got := check(t, s, "26.4")
	if want := "alpha.jar=ready library.jar=added shy.jar=missing"; statuses(got) != want {
		t.Fatalf("%s: %+v", statuses(got), got)
	}
	must(t, updatesOf(s).StartUpdate(got.CheckID, []string{"shy.jar"}, nil))
	updateDone(t, s)
	if msg := s.View().Message; msg != "" {
		t.Fatal(msg)
	}
	wantFiles(t, s, "alpha-2.jar", "library.jar", "shy.jar.disabled")
	b, err := os.ReadFile(s.RecordPath())
	must(t, err)
	for _, cached := range []string{"published", `"version"`, "requires", "incompatible", "Side"} {
		if strings.Contains(string(b), cached) {
			t.Errorf("content.json keeps %s: %s", cached, b)
		}
	}

	// Without the key nothing is known about them.
	must(t, m.Installer.Curse.RemoveKey())
	if got := check(t, s, "26.4"); statuses(got) != "alpha-2.jar=missing library.jar=missing" || !got.Items[0].Unknown {
		t.Errorf("%+v", got)
	}
}

func TestSafeUpdatesLeaveOtherUpdatesAlone(t *testing.T) {
	_, s, _ := updatable(t)
	// A server following a CurseForge modpack.
	must(t, modsOf(s).WritePackRecords(&content.PackInfo{ProjectID: "11", VersionID: "1", Source: catalog.SourceCurseForge, Name: "Pack"}, map[string]content.Record{}))
	options, err := updatesOf(s).UpdateOptions(t.Context())
	must(t, err)
	if len(options.Minecraft) != 0 || options.Pack != nil || options.Content != 0 || options.Loader != "" {
		t.Errorf("%+v", options)
	}
	if _, err := updatesOf(s).CheckUpdate(t.Context(), "26.4", ""); err == nil || !strings.Contains(err.Error(), "CurseForge") {
		t.Errorf("%v", err)
	}
	// A Bedrock server has an update of its own.
	change(t, s, func(c *server.Config) { c.Kind = platform.KindBedrock })
	if _, err := updatesOf(s).UpdateOptions(t.Context()); err == nil || !strings.Contains(err.Error(), "Bedrock") {
		t.Errorf("%v", err)
	}
}

// Updating a modpack leaves a datapack that was turned off where it is, with
// the pack's new copy of it.
func TestPackUpdateKeepsDatapacksOff(t *testing.T) {
	m, h, mr := packed(t)
	m.updates.Hurry()
	release := func(number string, day int, files ...fakes.Entry) {
		pack := fakes.Mrpack(t, fakes.FabricDeps, []fakes.PackFile{h.File("mods/core.jar", "core")}, files...)
		v := mr.Add("thepack", number, "release")
		sum := sha512.Sum512(pack)
		v.Files[0].Filename = number + ".mrpack"
		v.Files[0].Hashes.SHA512 = hex.EncodeToString(sum[:])
		v.Files[0].Size = int64(len(pack))
		v.Published = time.Date(2026, 3, day, 0, 0, 0, 0, time.UTC)
		mr.Files[strings.TrimPrefix(v.Files[0].URL, m.Installer.Modrinth.CDN)] = pack
	}
	const dir = "overrides/world/datapacks/"
	release("1", 1, fakes.Entry{Name: dir + "gen.zip", Content: "zip 1"}, fakes.Entry{Name: dir + "stays.zip", Content: "x"},
		fakes.Entry{Name: dir + "loose/pack.mcmeta", Content: "{}"}, fakes.Entry{Name: dir + "loose/old", Content: "old"},
		fakes.Entry{Name: dir + "gone.zip", Content: "gone"})
	release("2", 2, fakes.Entry{Name: dir + "gen.zip", Content: "zip 2"}, fakes.Entry{Name: dir + "stays.zip", Content: "x"},
		fakes.Entry{Name: dir + "loose/pack.mcmeta", Content: "{ }"}, fakes.Entry{Name: dir + "loose/new", Content: "new"})

	v, err := m.packs.CreateFromPack(t.Context(), "P", server.PackChoice{ProjectID: "thepack", VersionID: "thepack-1"}, 1024)
	must(t, err)
	s := m.Get(v.ID)
	waitFor(t, "setup", func() bool { return s.View().Job == nil })
	must(t, s.SetProperties([]platform.Property{{Key: "server-port", Value: "45872"}}))
	must(t, s.AcceptEULA())
	for _, name := range []string{"gen.zip", "loose", "gone.zip"} {
		must(t, modsOf(s).SetDatapack(name, false))
	}
	// One of their own is updated along; the pack's own are the pack's to update.
	write(t, s, "world/datapacks/trees.zip", publishPack(t, mr, "trees", "1", "1.21"))
	trees := publishPack(t, mr, "trees", "2", "1.21")
	mr.Add("thepack", "3-beta", "beta") // not while there is a release
	got, err := updatesOf(s).FindUpdate(t.Context())
	must(t, err)
	if want := "core.jar=unchanged datapacks/trees.zip=ready"; statuses(got) != want || got.PackVersionID != "thepack-2" {
		t.Fatalf("%s, want %s: %+v", statuses(got), want, got)
	}
	must(t, updatesOf(s).StartUpdate(got.CheckID, nil, nil))
	updateDone(t, s)
	if msg := s.View().Message; msg != "" {
		t.Fatalf("%s\n%s", msg, console(s))
	}
	wantPacks(t, modsOf(s), "gen.zip off", "loose off", "stays.zip on", "trees.zip on")
	if read(t, s, "world/datapacks/trees.zip") != trees {
		t.Error("their own datapack was not updated")
	}
	const off = "world/datapacks.disabled/"
	for path, want := range map[string]string{off + "gen.zip": "zip 2", off + "loose/pack.mcmeta": "{ }",
		off + "loose/new": "new", off + "loose/old": "", off + "gone.zip": ""} {
		if got := read(t, s, path); got != want {
			t.Errorf("%s is %q, want %q", path, got, want)
		}
	}
}

// A check that ends just as an update starts replaces the one it started from,
// and with it the modpack it needs.
func TestCheckEndsAsAnUpdateStarts(t *testing.T) {
	_, s, _ := updatable(t, "a")
	c := check(t, s, "26.4")
	mine := updatesOf(s).last()
	mine.packFile = filepath.Join(s.Dir, "mine.mrpack")
	must(t, os.WriteFile(mine.packFile, nil, 0o600))
	newer := &updatePlan{id: "newer", made: mine.made, fingerprint: mine.fingerprint, cfg: mine.cfg, version: mine.version}
	replaced := make(chan bool, 1)
	err := updatesOf(s).StartUpdate(c.CheckID, nil, nil, func() error {
		go func() {
			old := updatesOf(s).replace(newer)
			if old != nil {
				os.Remove(old.packFile)
			}
			replaced <- old != nil
		}()
		time.Sleep(100 * time.Millisecond)
		return nil
	})
	if took := <-replaced; took == (err == nil) {
		t.Errorf("replaced %v, started %v", took, err)
	}
	updateDone(t, s)
}

// A new version that crashes once it was running is put back by the update, not
// started again as any other crash is.
func TestCrashInTheTrialIsLeftToTheUpdate(t *testing.T) {
	m, s, _ := updatable(t, "a")
	m.updates.trialSettle = 5 * time.Second
	before := stateOf(t, s)
	got := check(t, s, "26.4")
	must(t, updatesOf(s).StartUpdate(got.CheckID, nil, nil))
	waitState(t, s, server.StateRunning)
	must(t, s.Command("crash"))
	waitFor(t, "the update to end", func() bool {
		if s.ComingBack() {
			t.Error("a start was planned beside the update")
			return true
		}
		return s.View().Job == nil
	})
	updateDone(t, s)
	if msg := s.View().Message; !strings.Contains(msg, "the new version stopped") || s.ComingBack() {
		t.Errorf("%q, coming back %v", msg, s.ComingBack())
	}
	if after := stateOf(t, s); !after.Same(before) {
		t.Errorf("not as before:\n%v\n%v", after, before)
	}
	noLeftovers(t, s)
}
