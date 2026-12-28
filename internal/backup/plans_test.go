package backup

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"craftwarden/internal/server"
)

// faults makes a folder destination misbehave.
type faults struct {
	mu                  sync.Mutex
	putErr, listErr     error
	removeErr           error
	cut, garble, noRoom bool
	gate                chan struct{} // when set, a put waits for it
	puts                int
}

type faultyPlace struct {
	place
	f *faults
}

func (p faultyPlace) put(ctx context.Context, dir, name string, src io.Reader, size int64, sum string) error {
	p.f.mu.Lock()
	err, cut, garble, gate := p.f.putErr, p.f.cut, p.f.garble, p.f.gate
	p.f.puts++
	p.f.mu.Unlock()
	if gate != nil {
		select {
		case <-gate:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if err != nil {
		return err
	}
	if cut {
		src = io.LimitReader(src, size/2)
	}
	if garble {
		b, _ := io.ReadAll(src)
		b[len(b)/2] ^= 0xff
		src = strings.NewReader(string(b))
	}
	return p.place.put(ctx, dir, name, src, size, sum)
}

func (p faultyPlace) list(dir string) ([]placeEntry, error) {
	p.f.mu.Lock()
	err := p.f.listErr
	p.f.mu.Unlock()
	if err != nil {
		return nil, err
	}
	return p.place.list(dir)
}

func (p faultyPlace) remove(dir, name string) error {
	p.f.mu.Lock()
	err := p.f.removeErr
	p.f.mu.Unlock()
	if err != nil {
		return err
	}
	return p.place.remove(dir, name)
}

func (p faultyPlace) free() (int64, bool) {
	p.f.mu.Lock()
	defer p.f.mu.Unlock()
	if p.f.noRoom {
		return 100, true
	}
	return 1 << 40, true
}

func (f *faults) set(change func(f *faults)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	change(f)
}

func withFaults(m *app) *faults {
	f := &faults{}
	m.backups.openPlace = func(d Destination) place { return faultyPlace{folderPlace{m.backups, d}, f} }
	return f
}

func folderDest(t *testing.T, m *app, name string) Destination {
	t.Helper()
	d, err := m.backups.SaveDestination(Destination{Name: name, Type: destFolder, Path: t.TempDir()})
	must(t, err)
	return d
}

func addPlan(t *testing.T, s *server.Server, to string, hours, keep int) string {
	t.Helper()
	id, err := backupsOf(s).AddPlan(PlanInput{Name: "plan to " + to, Destination: to, EveryHours: hours, Keep: keep})
	must(t, err)
	return id
}

func sent(t *testing.T, s *server.Server) {
	t.Helper()
	jobDone(t, s)
	waitFor(t, "the uploads", func() bool {
		panelOf(s).backups.sendMu.Lock()
		defer panelOf(s).backups.sendMu.Unlock()
		return len(panelOf(s).backups.sending) == 0
	})
}

func runPlan(t *testing.T, s *server.Server, id string) {
	t.Helper()
	must(t, backupsOf(s).RunPlan(id))
	sent(t, s)
}

// inDest is the ids of the complete backups in a destination.
func inDest(t *testing.T, s *server.Server, d Destination) []string {
	t.Helper()
	_, panel, err := panelOf(s).backups.Destinations()
	must(t, err)
	var p place = folderPlace{panelOf(s).backups, d}
	if d.Type == destSSH {
		p = panelOf(s).backups.openPlace(d)
	}
	entries, err := p.list(destDir(panel, s.ID()))
	must(t, err)
	return slices.Sorted(maps.Keys(completeCopies(entries)))
}

func localIDs(t *testing.T, s *server.Server) []string {
	t.Helper()
	metas, err := backupsOf(s).BackupMetas()
	must(t, err)
	var out []string
	for _, m := range metas {
		out = append(out, m.ID)
	}
	slices.Sort(out)
	return out
}

func planView(t *testing.T, s *server.Server, id string) PlanView {
	t.Helper()
	plans, err := backupsOf(s).Plans()
	must(t, err)
	for _, p := range plans {
		if p.ID == id {
			return p
		}
	}
	t.Fatalf("no plan %s", id)
	return PlanView{}
}

func TestPlansKeepTheirOwn(t *testing.T) {
	m, s := testServer(t)
	write(t, s, "a.txt", "one")
	d := folderDest(t, m, "disk")
	manual := backUp(t, s, ReasonManual)
	update := backUp(t, s, ReasonUpdate)
	here, there := addPlan(t, s, localPlace, 6, 2), addPlan(t, s, d.ID, 24, 3)

	for range 4 {
		runPlan(t, s, here)
		runPlan(t, s, there)
	}
	local, away := localIDs(t, s), inDest(t, s, d)
	if len(local) != 4 || len(away) != 3 { // 2 kept here, and the two nobody removes
		t.Fatalf("here %v, there %v", local, away)
	}
	if !slices.Contains(local, manual.ID) || !slices.Contains(local, update.ID) {
		t.Fatal("a manual or update backup was removed")
	}
	list, err := backupsOf(s).Backups()
	must(t, err)
	if len(list) != 7 {
		t.Fatalf("%d listed", len(list))
	}
	for _, b := range list {
		if len(b.Places) != 1 || (b.Reason == reasonPlan) {
			t.Fatalf("%+v", b)
		}
	}
	// The older version must never delete these.
	for _, id := range local {
		if meta, err := backupsOf(s).backup(id); err != nil || meta.Reason == reasonSchedule || meta.Staged {
			t.Fatalf("%+v %v", meta, err)
		}
	}
}

func TestPlansDueTogetherShareABackup(t *testing.T) {
	m, s := testServer(t)
	write(t, s, "a.txt", "one")
	d := folderDest(t, m, "disk")
	here, there := addPlan(t, s, localPlace, 6, 2), addPlan(t, s, d.ID, 24, 3)
	now := time.Now()
	m.backups.runSchedules(now)
	sent(t, s)
	local, away := localIDs(t, s), inDest(t, s, d)
	if len(local) != 1 || !slices.Equal(local, away) {
		t.Fatalf("here %v, there %v", local, away)
	}
	// Only the six hour one is due, and nothing changed for it.
	m.backups.runSchedules(now.Add(7 * time.Hour))
	sent(t, s)
	if len(localIDs(t, s)) != 1 {
		t.Fatal("copied an unchanged server")
	}
	touch(t, s, "two")
	m.backups.runSchedules(now.Add(9 * time.Hour))
	sent(t, s)
	if len(localIDs(t, s)) != 2 || len(inDest(t, s, d)) != 1 {
		t.Fatal(localIDs(t, s), inDest(t, s, d))
	}
	// Each compares with its own last one: changed for the daily plan too.
	m.backups.runSchedules(now.Add(25 * time.Hour))
	sent(t, s)
	if len(inDest(t, s, d)) != 2 {
		t.Fatal(inDest(t, s, d), planView(t, s, there).Problem, planView(t, s, here).Problem)
	}
}

func TestUploadFailuresLoseNothing(t *testing.T) {
	gone := errors.New("the network is gone")
	for name, break_ := range map[string]func(f *faults){
		"unreachable": func(f *faults) { f.putErr = gone },
		"full":        func(f *faults) { f.noRoom = true },
		"cut off":     func(f *faults) { f.cut = true },
		"garbled":     func(f *faults) { f.garble = true },
		"no listing":  func(f *faults) { f.listErr = gone },
		"no delete":   func(f *faults) { f.removeErr = gone },
	} {
		t.Run(name, func(t *testing.T) {
			m, s := testServer(t)
			f := withFaults(m)
			write(t, s, "a.txt", "one")
			d := folderDest(t, m, "disk")
			p := addPlan(t, s, d.ID, 6, 1)
			runPlan(t, s, p)
			first := inDest(t, s, d)
			if len(first) != 1 || len(localIDs(t, s)) != 0 {
				t.Fatal(first, localIDs(t, s), planView(t, s, p).Problem)
			}
			f.set(break_)
			runPlan(t, s, p)
			after := inDest(t, s, d)
			if !slices.Contains(after, first[0]) {
				t.Fatalf("the good backup went: %v", after)
			}
			view := planView(t, s, p)
			switch name {
			case "no listing", "no delete": // the new one arrived, the old one stays
				if len(after) != 2 {
					t.Fatal(after)
				}
			default:
				if len(after) != 1 || view.Problem == "" || view.Since == nil || !view.Waiting || len(localIDs(t, s)) != 1 {
					t.Fatalf("%v %+v %v", after, view, localIDs(t, s))
				}
				if strings.Contains(view.Problem, d.Path) {
					t.Fatal("the problem names the folder: " + view.Problem)
				}
				if s.View().BackupWarning != "" || backupsOf(s).BackupWarning(time.Now().Add(25*time.Hour)) == "" {
					t.Fatal("warning at the wrong time")
				}
			}
			// Once it works again, the retry sends it and then removes the old one.
			f.set(func(f *faults) {
				f.putErr, f.listErr, f.removeErr, f.cut, f.garble, f.noRoom = nil, nil, nil, false, false, false
			})
			m.backups.kickUploads(time.Now().Add(2 * time.Hour))
			sent(t, s)
			runPlan(t, s, p)
			if got := inDest(t, s, d); len(got) != 1 || got[0] == first[0] {
				t.Fatal(got)
			}
			if v := planView(t, s, p); v.Problem != "" || v.Waiting || v.LastGood == nil || len(localIDs(t, s)) != 0 {
				t.Fatalf("%+v %v", v, localIDs(t, s))
			}
		})
	}
}

func TestOnlyTheNewestCopyWaits(t *testing.T) {
	m, s := testServer(t)
	f := withFaults(m)
	write(t, s, "a.txt", "one")
	d := folderDest(t, m, "disk")
	p := addPlan(t, s, d.ID, 6, 5)
	f.set(func(f *faults) { f.putErr = errors.New("no") })
	runPlan(t, s, p)
	old := localIDs(t, s)
	runPlan(t, s, p)
	now := localIDs(t, s)
	if len(old) != 1 || len(now) != 1 || old[0] == now[0] || len(backupsOf(s).ledger.Waiting) != 1 {
		t.Fatal(old, now, backupsOf(s).ledger.Waiting)
	}
}

func TestMissingMarker(t *testing.T) {
	m, s := testServer(t)
	write(t, s, "a.txt", "one")
	d := folderDest(t, m, "disk")
	p := addPlan(t, s, d.ID, 6, 1)
	runPlan(t, s, p)
	first := inDest(t, s, d)
	// The disk is unplugged, and an empty folder is left.
	away := d.Path + ".away"
	must(t, os.Rename(d.Path, away))
	must(t, os.Mkdir(d.Path, 0o700))
	runPlan(t, s, p)
	if entries, _ := os.ReadDir(d.Path); len(entries) != 0 {
		t.Fatalf("wrote into the empty folder: %v", entries)
	}
	if v := planView(t, s, p); !strings.Contains(v.Problem, "right disk") || !v.Waiting {
		t.Fatalf("%+v", v)
	}
	if m.backups.TestDestination(d.ID) == nil || backupsOf(s).DeleteBackup(first[0], d.ID) == nil || backupsOf(s).DeletePlan(p, true) == nil {
		t.Fatal("worked without the disk")
	}
	if planView(t, s, p).Backups != 2 {
		t.Fatal("something was forgotten")
	}
	must(t, os.Remove(d.Path))
	must(t, os.Rename(away, d.Path))
	m.backups.kickUploads(time.Now().Add(2 * time.Hour))
	sent(t, s)
	if got := inDest(t, s, d); len(got) != 1 || got[0] == first[0] {
		t.Fatal(got, planView(t, s, p).Problem)
	}
}

func TestStoppedAtEveryUploadStep(t *testing.T) {
	for _, point := range []string{"before-zip", "zip-sent", "record-sent", "recorded"} {
		t.Run(point, func(t *testing.T) {
			m, s := testServer(t)
			write(t, s, "a.txt", "one")
			d := folderDest(t, m, "disk")
			p := addPlan(t, s, d.ID, 6, 1)
			runPlan(t, s, p)
			first := inDest(t, s, d)
			m.backups.uploadHook = func(at string) error {
				if at == point {
					return errStopped
				}
				return nil
			}
			runPlan(t, s, p)
			if got := inDest(t, s, d); !slices.Contains(got, first[0]) {
				t.Fatalf("lost the good one: %v", got)
			}
			m.Close(time.Second)

			again, err := openApp(m.DataDir)
			must(t, err)
			t.Cleanup(func() { again.Close(5 * time.Second) })
			s2 := again.Get("abc")
			sent(t, s2)
			got := inDest(t, s2, d)
			if point == "recorded" { // sent already; the old one goes at the next run
				if len(got) != 2 {
					t.Fatal(got)
				}
			} else if len(got) != 1 || got[0] == first[0] {
				t.Fatal(got, planView(t, s2, p).Problem)
			}
			if left := localIDs(t, s2); len(left) != 0 || len(backupsOf(s2).ledger.Waiting) != 0 {
				t.Fatal(left, backupsOf(s2).ledger.Waiting)
			}
		})
	}
}

func TestSlowUploadDoesNotBlockTheServer(t *testing.T) {
	m, s := testServer(t)
	f := withFaults(m)
	write(t, s, "world/level.dat", "one")
	must(t, s.AcceptEULA())
	d := folderDest(t, m, "disk")
	p := addPlan(t, s, d.ID, 6, 3)
	gate := make(chan struct{})
	f.set(func(f *faults) { f.gate = gate })
	must(t, backupsOf(s).RunPlan(p))
	jobDone(t, s)
	must(t, s.Start())
	waitState(t, s, server.StateRunning)
	must(t, s.Stop(false))
	waitState(t, s, server.StateStopped)
	backUp(t, s, ReasonUpdate) // what an update does first
	if len(inDest(t, s, d)) != 0 {
		t.Fatal("not slow")
	}
	close(gate)
	sent(t, s)
	if len(inDest(t, s, d)) != 1 {
		t.Fatal(planView(t, s, p).Problem)
	}
}

func TestOldScheduleBecomesAPlan(t *testing.T) {
	m, s := testServer(t)
	write(t, s, "a.txt", "one")
	// As the version before plans left it.
	var old []string
	for range 3 {
		old = append(old, backUp(t, s, reasonSchedule).ID)
	}
	manual := backUp(t, s, ReasonManual)
	change(t, s, func(c *server.Config) { c.BackupEveryHours, c.BackupKeep = 12, 3 })
	before := tree(t, backupsOf(s).backupDir())
	m.Close(time.Second)

	reload := func() (*app, *server.Server) {
		t.Helper()
		again, err := openApp(m.DataDir)
		must(t, err)
		again.FindJava, again.DiskSpace = m.FindJava, m.DiskSpace
		t.Cleanup(func() { again.Close(5 * time.Second) })
		return again, again.Get("abc")
	}
	m2, s2 := reload()
	plans, err := backupsOf(s2).Plans()
	must(t, err)
	if len(plans) != 1 || plans[0].ID != legacyPlan || plans[0].EveryHours != 12 || plans[0].Keep != 3 || !plans[0].Enabled ||
		plans[0].Destination != localPlace || plans[0].Backups != 3 {
		t.Fatalf("%+v", plans)
	}
	m2.backups.runSchedules(time.Now().Add(time.Hour))
	jobDone(t, s2)
	if !maps.Equal(tree(t, backupsOf(s2).backupDir()), before) {
		t.Fatal("upgrading changed the backups or made one")
	}

	// A second plan must leave the old fields alone and the old backups too.
	other := addPlan(t, s2, localPlace, 1, 1)
	runPlan(t, s2, other)
	runPlan(t, s2, other)
	for _, id := range append(old, manual.ID) {
		if _, err := backupsOf(s2).backup(id); err != nil {
			t.Fatal("lost ", id)
		}
	}
	if s2.Config().BackupEveryHours != 12 || s2.Config().BackupKeep != 3 {
		t.Fatalf("%+v", s2.Config())
	}
	must(t, backupsOf(s2).SetSchedule(Schedule{6, 2}))
	b, err := os.ReadFile(filepath.Join(s2.Dir, "panel.json"))
	must(t, err)
	var cfg server.Config
	must(t, json.Unmarshal(b, &cfg))
	if cfg.BackupEveryHours != 6 || cfg.BackupKeep != 2 || planView(t, s2, legacyPlan).Keep != 2 {
		t.Fatal(string(b))
	}

	// The older version changes the schedule; this one follows.
	m2.Close(time.Second)
	cfg.BackupEveryHours, cfg.BackupKeep = 24, 9
	b, _ = json.Marshal(cfg)
	must(t, os.WriteFile(filepath.Join(s2.Dir, "panel.json"), b, 0o600))
	m3, s3 := reload()
	if v := planView(t, s3, legacyPlan); v.EveryHours != 24 || v.Keep != 9 {
		t.Fatalf("%+v", v)
	}
	// And turns it off.
	m3.Close(time.Second)
	cfg.BackupEveryHours = 0
	b, _ = json.Marshal(cfg)
	must(t, os.WriteFile(filepath.Join(s3.Dir, "panel.json"), b, 0o600))
	_, s4 := reload()
	if v := planView(t, s4, legacyPlan); v.Enabled || v.Keep != 9 {
		t.Fatalf("%+v", v)
	}
}

func TestNoScheduleNoPlan(t *testing.T) {
	_, s := testServer(t)
	plans, err := backupsOf(s).Plans()
	must(t, err)
	if len(plans) != 0 {
		t.Fatal(plans)
	}
	must(t, backupsOf(s).SetSchedule(Schedule{0, 5}))
	if backupsOf(s).Schedule() != (Schedule{0, 5}) {
		t.Fatal(backupsOf(s).Schedule())
	}
}

func TestDeletingPlans(t *testing.T) {
	m, s := testServer(t)
	write(t, s, "a.txt", "one")
	d := folderDest(t, m, "disk")
	must(t, backupsOf(s).SetSchedule(Schedule{6, 5}))
	runPlan(t, s, legacyPlan)
	kept := localIDs(t, s)
	must(t, backupsOf(s).DeletePlan(legacyPlan, false))
	if backupsOf(s).Schedule().EveryHours != 0 {
		t.Fatal(backupsOf(s).Schedule())
	}
	// A new legacy plan must not take up, and prune, what was kept.
	must(t, backupsOf(s).SetSchedule(Schedule{6, 1}))
	runPlan(t, s, legacyPlan)
	runPlan(t, s, legacyPlan)
	if !slices.Contains(localIDs(t, s), kept[0]) || len(localIDs(t, s)) != 2 {
		t.Fatal(kept, localIDs(t, s))
	}

	a, b := addPlan(t, s, d.ID, 6, 5), addPlan(t, s, d.ID, 6, 5)
	runPlan(t, s, a)
	must(t, backupsOf(s).startPlanBackup([]string{a, b}))
	sent(t, s)
	if len(inDest(t, s, d)) != 2 || planView(t, s, a).Backups != 1 {
		t.Fatal(inDest(t, s, d), planView(t, s, a).Backups)
	}
	if m.backups.DeleteDestination(d.ID) == nil {
		t.Fatal("deleted a destination in use")
	}
	must(t, backupsOf(s).DeletePlan(a, true))
	if len(inDest(t, s, d)) != 1 {
		t.Fatal("removed the shared one, or nothing", inDest(t, s, d))
	}
	must(t, backupsOf(s).DeletePlan(b, false))
	if len(inDest(t, s, d)) != 1 {
		t.Fatal("removed a kept backup")
	}
	must(t, m.backups.DeleteDestination(d.ID))
	// Set up again, the panel knows its copies again.
	_, err := m.backups.SaveDestination(Destination{Name: "again", Type: destFolder, Path: d.Path})
	must(t, err)
	list, err := backupsOf(s).Backups()
	must(t, err)
	if !slices.ContainsFunc(list, func(b Backup) bool { return b.Places[0].Name == "again" }) {
		t.Fatalf("%+v", list)
	}
}

// Two plans share a backup, and one has not sent it yet: deleting the other
// with its backups must not take it.
func TestDeletingAPlanKeepsWhatAnotherHasToSend(t *testing.T) {
	m, s := testServer(t)
	f := withFaults(m)
	write(t, s, "a.txt", "one")
	d := folderDest(t, m, "disk")
	here, there := addPlan(t, s, localPlace, 6, 5), addPlan(t, s, d.ID, 6, 5)
	f.set(func(f *faults) { f.putErr = errors.New("no") })
	must(t, backupsOf(s).startPlanBackup([]string{here, there}))
	sent(t, s)
	if planView(t, s, here).Backups != 0 {
		t.Fatal("counted one that another plan needs")
	}
	must(t, backupsOf(s).DeletePlan(here, true))
	if len(localIDs(t, s)) != 1 {
		t.Fatal("the unsent backup was deleted")
	}
	f.set(func(f *faults) { f.putErr = nil })
	m.backups.kickUploads(time.Now().Add(2 * time.Hour))
	sent(t, s)
	if len(inDest(t, s, d)) != 1 || len(localIDs(t, s)) != 0 {
		t.Fatal(inDest(t, s, d), localIDs(t, s))
	}
}

func TestRestoreFromDestination(t *testing.T) {
	m, s := testServer(t)
	write(t, s, "world/level.dat", "the world")
	d := folderDest(t, m, "disk")
	p := addPlan(t, s, d.ID, 6, 3)
	runPlan(t, s, p)
	want := tree(t, s.FilesDir())
	id := inDest(t, s, d)[0]
	touch(t, s, "ruined")

	must(t, backupsOf(s).RestoreFrom(id, RestoreSource{Destination: d.ID}))
	jobDone(t, s)
	if !maps.Equal(tree(t, s.FilesDir()), want) || len(localIDs(t, s)) != 0 {
		t.Fatal(s.View().Message, localIDs(t, s))
	}
	if left, _ := filepath.Glob(filepath.Join(backupsOf(s).backupDir(), "*.part")); len(left) != 0 {
		t.Fatal(left)
	}

	// Changed in the destination: refused.
	touch(t, s, "ruined")
	damaged := tree(t, s.FilesDir())
	_, panel, err := m.backups.Destinations()
	must(t, err)
	zip := filepath.Join(d.Path, destDir(panel, "abc"), id+".zip")
	b, err := os.ReadFile(zip)
	must(t, err)
	for _, changed := range [][]byte{append(slices.Clone(b), 0), append([]byte{b[0] ^ 1}, b[1:]...)} {
		must(t, os.WriteFile(zip, changed, 0o600))
		must(t, backupsOf(s).RestoreFrom(id, RestoreSource{Destination: d.ID}))
		jobDone(t, s)
		if !maps.Equal(tree(t, s.FilesDir()), damaged) || !strings.Contains(s.View().Message, "does not match") {
			t.Fatal(s.View().Message)
		}
	}
	must(t, os.WriteFile(zip, b, 0o600))

	// A computer that never saw it: a fresh panel with the same folder.
	m2, s2 := testServer(t)
	write(t, s2, "new.txt", "new")
	d2, err := m2.backups.SaveDestination(Destination{Name: "old disk", Type: destFolder, Path: d.Path})
	must(t, err)
	if d2.Marker != d.Marker {
		t.Fatal("the marker changed")
	}
	other, err := m2.backups.OtherBackups(d2.ID)
	must(t, err)
	if len(other) != 1 || other[0].Panel != panel || other[0].Server != "abc" || other[0].Name != "Test" {
		t.Fatalf("%+v", other)
	}
	from := RestoreSource{Destination: d2.ID, Panel: panel, Server: "abc"}
	if err := backupsOf(s2).RestoreFrom(id, from); err == nil || !strings.Contains(err.Error(), "could run programs") {
		t.Fatal(err)
	}
	for _, bad := range []RestoreSource{{Destination: d2.ID, Panel: "..", Server: "abc", Confirm: true},
		{Destination: d2.ID, Panel: panel, Server: "..", Confirm: true}} {
		if backupsOf(s2).RestoreFrom(id, bad) == nil {
			t.Fatal("accepted", bad)
		}
	}
	from.Confirm = true
	must(t, backupsOf(s2).RestoreFrom(id, from))
	jobDone(t, s2)
	if !maps.Equal(tree(t, s2.FilesDir()), want) {
		t.Fatal(s2.View().Message)
	}
	if plans, _ := backupsOf(s2).Plans(); len(plans) != 0 {
		t.Fatal("a restore changed the plans")
	}
}

func TestCancelDownload(t *testing.T) {
	m, s := testServer(t)
	write(t, s, "a.txt", "one")
	d := folderDest(t, m, "disk")
	runPlan(t, s, addPlan(t, s, d.ID, 6, 3))
	id := inDest(t, s, d)[0]
	touch(t, s, "new")
	before := tree(t, s.FilesDir())
	block := make(chan struct{})
	m.backups.openPlace = func(d Destination) place { return slowOpen{folderPlace{m.backups, d}, block} }
	must(t, backupsOf(s).RestoreFrom(id, RestoreSource{Destination: d.ID}))
	must(t, backupsOf(s).CancelRestore())
	close(block)
	jobDone(t, s)
	if !maps.Equal(tree(t, s.FilesDir()), before) || !strings.Contains(s.View().Message, "cancelled") {
		t.Fatal(s.View().Message)
	}
	if backupsOf(s).CancelRestore() == nil {
		t.Fatal("cancelled nothing")
	}
}

type slowOpen struct {
	place
	block chan struct{}
}

func (p slowOpen) open(ctx context.Context, dir, name string) (io.ReadCloser, error) {
	<-p.block
	return p.place.open(ctx, dir, name)
}

func TestFolderPaths(t *testing.T) {
	m, s := testServer(t)
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(m.DataDir, link); err != nil {
		link = m.DataDir
	}
	for _, bad := range []string{"", "relative", m.DataDir, s.FilesDir(), link, filepath.Join(link, "servers"),
		filepath.Join(t.TempDir(), "missing")} {
		if _, err := m.backups.SaveDestination(Destination{Name: "x", Type: destFolder, Path: bad}); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
	d := folderDest(t, m, "one")
	if _, err := m.backups.SaveDestination(Destination{Name: "two", Type: destFolder, Path: d.Path}); err == nil {
		t.Error("the same folder twice")
	}
}

func TestPlanAPI(t *testing.T) {
	m, s := testServer(t)
	write(t, s, "a.txt", "one")
	p := testPanel(t, m)
	admin, operator, viewer := signedIn(t, p)
	folder, _ := json.Marshal(t.TempDir())
	w := p.Do("POST", "/api/backup-destinations", `{"name":"disk","type":"folder","path":`+string(folder)+`}`, admin)
	want(t, w, 200)
	var d Destination
	must(t, json.Unmarshal(w.Body.Bytes(), &d))
	want(t, p.Do("POST", "/api/backup-destinations/"+d.ID+"/test", "", admin), 204)
	want(t, p.Do("POST", "/api/servers/abc/backup-plans", `{"name":"n","destination":"nope","everyHours":1,"keep":1}`, admin), 404)
	want(t, p.Do("POST", "/api/servers/abc/backup-plans", `{"name":"n","destination":"local","everyHours":721,"keep":1}`, admin), 400)
	w = p.Do("POST", "/api/servers/abc/backup-plans", `{"name":"nightly","destination":"`+d.ID+`","everyHours":24,"keep":2}`, admin)
	want(t, w, 200)
	var made struct{ ID string }
	must(t, json.Unmarshal(w.Body.Bytes(), &made))
	plan := "/api/servers/abc/backup-plans/" + made.ID
	want(t, p.Do("POST", plan+"/run", "", viewer), 403)
	want(t, p.Do("POST", plan+"/run", "", operator), 204)
	sent(t, s)
	w = p.Do("GET", "/api/servers/abc/backup-plans", "", viewer)
	want(t, w, 200)
	if strings.Contains(w.Body.String(), "path") || !strings.Contains(w.Body.String(), `"destinationName":"disk"`) {
		t.Fatal(w.Body)
	}
	id := inDest(t, s, d)[0]
	want(t, p.Do("POST", "/api/servers/abc/backups/"+id+"/restore?destination="+d.ID, "", admin), 204)
	jobDone(t, s)
	want(t, p.Do("DELETE", "/api/servers/abc/backups/"+id, "", admin), 404) // not on this computer
	want(t, p.Do("DELETE", "/api/servers/abc/backups/"+id+"?destination="+d.ID, "", admin), 204)
	want(t, p.Do("DELETE", "/api/backup-destinations/"+d.ID, "", admin), 409)
	want(t, p.Do("PUT", plan, `{"name":"nightly","destination":"local","everyHours":24,"keep":2,"enabled":false}`, admin), 204)
	want(t, p.Do("DELETE", plan+"?backups=delete", "", admin), 204)
	want(t, p.Do("DELETE", "/api/backup-destinations/"+d.ID, "", admin), 204)
}

// A server deleted while a copy of its backup is on its way to a destination.
// Deleting is allowed then: sending is not one of the server's jobs.
func TestDeleteWhileSending(t *testing.T) {
	m, s := testServer(t)
	f := withFaults(m)
	d := folderDest(t, m, "disk")
	plan := addPlan(t, s, d.ID, 1, 3)
	gate := make(chan struct{})
	f.set(func(f *faults) { f.gate = gate })
	must(t, backupsOf(s).RunPlan(plan))
	jobDone(t, s)
	waitFor(t, "the upload", func() bool { f.mu.Lock(); defer f.mu.Unlock(); return f.puts > 0 })
	must(t, m.Delete("abc"))
	close(gate)
	waitFor(t, "the uploads", func() bool {
		m.backups.sendMu.Lock()
		defer m.backups.sendMu.Unlock()
		return len(m.backups.sending) == 0
	})
}
