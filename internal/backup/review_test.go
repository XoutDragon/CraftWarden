package backup

// What the data-loss review of backup plans found.

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"craftwarden/internal/platform"
	"craftwarden/internal/server"
)

// failID fails puts of one backup's zip.
type failID struct {
	place
	bad *string
}

func (p failID) put(ctx context.Context, dir, name string, src io.Reader, size int64, sum string) error {
	if *p.bad != "" && strings.HasPrefix(name, *p.bad) {
		return errors.New("a short network fault")
	}
	return p.place.put(ctx, dir, name, src, size, sum)
}

// An older waiting copy that arrives after a newer one deletes the newer one.
// The state is what a kill between a new backup's record and supersedeLocked
// leaves (or a failed save there): both backups wait for the plan.
func TestOlderCopyArrivesLast(t *testing.T) {
	m, s := testServer(t)
	write(t, s, "a.txt", "one")
	d := folderDest(t, m, "disk")
	p := addPlan(t, s, d.ID, 6, 1)
	bad := "2" // everything
	m.backups.openPlace = func(d Destination) place { return failID{folderPlace{m.backups, d}, &bad} }
	runPlan(t, s, p)
	x1 := localIDs(t, s)[0]
	keep := map[string][]byte{}
	for _, ext := range []string{".zip", ".json"} {
		b, err := os.ReadFile(backupsOf(s).backupPath(x1, ext))
		must(t, err)
		keep[ext] = b
	}
	w1 := backupsOf(s).ledger.clone().Waiting
	time.Sleep(20 * time.Millisecond)
	runPlan(t, s, p)
	x2 := localIDs(t, s)[0]
	for ext, b := range keep {
		must(t, os.WriteFile(backupsOf(s).backupPath(x1, ext), b, 0o600))
	}
	backupsOf(s).mu.Lock()
	l := backupsOf(s).ledger.clone()
	l.Waiting = append(w1, l.Waiting...)
	must(t, backupsOf(s).saveLedgerLocked(l))
	backupsOf(s).mu.Unlock()

	bad = x1
	m.backups.kickUploads(time.Now().Add(6 * time.Minute))
	sent(t, s)
	if got := inDest(t, s, d); !slices.Equal(got, []string{x2}) {
		t.Fatal("setup", got, x2)
	}
	bad = ""
	m.backups.kickUploads(time.Now().Add(16 * time.Minute))
	sent(t, s)
	if got := inDest(t, s, d); !slices.Contains(got, x2) {
		t.Fatalf("the newest backup %s was deleted, the older one kept: %v (local %v)", x2, got, localIDs(t, s))
	}
}

// When the record of copies can't be saved, the copy is sent again at once, without end.
func TestUnsavedRecordWaitsBeforeRetrying(t *testing.T) {
	m, s := testServer(t)
	f := withFaults(m)
	write(t, s, "a.txt", "one")
	d := folderDest(t, m, "disk")
	p := addPlan(t, s, d.ID, 6, 3)
	block := backupsOf(s).backupPath("copies", ".json.tmp")
	m.backups.uploadHook = func(at string) error {
		if at == "record-sent" {
			os.Mkdir(block, 0o700)
		}
		return nil
	}
	must(t, backupsOf(s).RunPlan(p))
	jobDone(t, s)
	time.Sleep(1500 * time.Millisecond)
	f.mu.Lock()
	puts := f.puts
	f.mu.Unlock()
	f.set(func(f *faults) { f.putErr = errors.New("stop") })
	os.Remove(block)
	if puts > 4 {
		t.Fatalf("%d files sent in 1.5 seconds; retries should wait 5 minutes", puts)
	}
}

// The record of copies is lost (the message about a damaged one points at the
// file). Restoring a backup that was never sent then deletes it.
func TestRestoreKeepsAnUnsentBackup(t *testing.T) {
	m, s := testServer(t)
	f := withFaults(m)
	write(t, s, "a.txt", "one")
	d := folderDest(t, m, "disk")
	p := addPlan(t, s, d.ID, 6, 3)
	f.set(func(f *faults) { f.putErr = errors.New("no") })
	runPlan(t, s, p)
	id := localIDs(t, s)[0]
	m.Close(time.Second)
	must(t, os.Remove(backupsOf(s).backupPath("copies", ".json")))
	again, err := openApp(m.DataDir)
	must(t, err)
	t.Cleanup(func() { again.Close(5 * time.Second) })
	s2 := again.Get("abc")
	if !slices.Contains(localIDs(t, s2), id) {
		t.Fatal("gone at startup")
	}
	again.DiskSpace = func(string) (int64, int64, bool) { return 100, 1 << 40, true } // so the restore even fails
	must(t, backupsOf(s2).Restore(id))
	jobDone(t, s2)
	if !slices.Contains(localIDs(t, s2), id) {
		t.Fatalf("restore said %q and the only copy of the backup is deleted", s2.View().Message)
	}
}

// Copies in this panel's own folder that no server's record has are never shown.
func TestUnrecordedOwnCopiesAreListed(t *testing.T) {
	m, s := testServer(t)
	write(t, s, "a.txt", "one")
	d := folderDest(t, m, "disk")
	runPlan(t, s, addPlan(t, s, d.ID, 6, 3))
	if len(inDest(t, s, d)) != 1 {
		t.Fatal("setup")
	}
	must(t, m.Delete("abc"))
	other, err := m.backups.OtherBackups(d.ID)
	must(t, err)
	if len(other) == 0 {
		t.Fatal("the deleted server's backups are in the destination, but the panel lists them nowhere")
	}
}

// pruneLocal reads the records before taking the lock.
func TestPruneReadsUnderTheLock(t *testing.T) {
	m, s := testServer(t)
	f := withFaults(m)
	write(t, s, "a.txt", "one")
	d := folderDest(t, m, "disk")
	a, c := addPlan(t, s, localPlace, 6, 1), addPlan(t, s, d.ID, 6, 5)
	f.set(func(f *faults) { f.putErr = errors.New("no") })
	must(t, backupsOf(s).startPlanBackup([]string{a, c}))
	sent(t, s)
	x := localIDs(t, s)[0]
	must(t, backupsOf(s).StartBackup(ReasonManual))
	jobDone(t, s)
	newest := ""
	for _, id := range localIDs(t, s) {
		if id != x {
			newest = id
		}
	}
	backupsOf(s).mu.Lock()
	done := make(chan struct{})
	go func() { backupsOf(s).pruneLocal(a, newest); close(done) }()
	time.Sleep(300 * time.Millisecond)
	must(t, backupsOf(s).retargetLocked(c, localPlace)) // what ChangePlan does
	backupsOf(s).mu.Unlock()
	<-done
	if !slices.Contains(localIDs(t, s), x) {
		t.Fatal("the plan just moved to this computer lost its only backup")
	}
}

// A Java server's backup restored into a Bedrock server, which has no memory limit.
func TestRestoreAnotherKind(t *testing.T) {
	m, s := testServer(t)
	write(t, s, "a.txt", "one")
	d := folderDest(t, m, "disk")
	runPlan(t, s, addPlan(t, s, d.ID, 6, 3))
	id := inDest(t, s, d)[0]
	_, panel, _ := m.backups.Destinations()
	m2, s2 := testServer(t)
	change(t, s2, func(c *server.Config) { c.Kind, c.MemoryMB = platform.KindBedrock, 0 })
	d2, err := m2.backups.SaveDestination(Destination{Name: "x", Type: destFolder, Path: d.Path})
	must(t, err)
	err = backupsOf(s2).RestoreFrom(id, RestoreSource{Destination: d2.ID, Panel: panel, Server: "abc", Confirm: true})
	if err != nil {
		return // refused is fine
	}
	jobDone(t, s2)
	if s2.Config().Kind != platform.KindBedrock && s2.Config().MemoryMB == 0 {
		t.Fatalf("now a Java server started with %v", s2.Config())
	}
}

// The plan is deleted, keeping its backups, just as a new one is finished.
func TestDeletingAPlanAsItsBackupFinishes(t *testing.T) {
	m, s := testServer(t)
	f := withFaults(m)
	f.set(func(f *faults) { f.putErr = errors.New("no") })
	write(t, s, "a.txt", "one")
	d := folderDest(t, m, "disk")
	for range 60 {
		p := addPlan(t, s, d.ID, 6, 3)
		must(t, backupsOf(s).RunPlan(p))
		for end := time.Now().Add(3 * time.Second); time.Now().Before(end); {
			backupsOf(s).mu.Lock()
			making := backupsOf(s).making
			backupsOf(s).mu.Unlock()
			if making != "" {
				break
			}
		}
		must(t, backupsOf(s).DeletePlan(p, false))
		sent(t, s)
	}
	metas, err := backupsOf(s).BackupMetas()
	must(t, err)
	n := 0
	for _, b := range metas {
		if b.Staged {
			n++
		}
	}
	if n > 0 {
		t.Fatalf("%d of %d kept backups are still marked as only here to be sent; restoring one deletes it", n, len(metas))
	}
}

// A backup made while the clock was a year ahead still waits for a destination
// that can't be reached. The clock is right again, and new backups are made.
func TestAWrongClockDoesNotThrowAwayNewBackups(t *testing.T) {
	m, s := testServer(t)
	f := withFaults(m)
	write(t, s, "a.txt", "one")
	d := folderDest(t, m, "disk")
	p := addPlan(t, s, d.ID, 6, 3)
	f.set(func(f *faults) { f.putErr = errors.New("unreachable") })
	runPlan(t, s, p)
	old := localIDs(t, s)[0]
	meta, err := backupsOf(s).backup(old)
	must(t, err)
	meta.Created = meta.Created.Add(365 * 24 * time.Hour)
	b, _ := json.Marshal(meta)
	must(t, os.WriteFile(backupsOf(s).backupPath(old, ".json"), b, 0o600))

	touch(t, s, "a month of building")
	runPlan(t, s, p)
	ids := localIDs(t, s)
	if len(ids) == 1 && ids[0] == old {
		t.Fatal("the backup just made was deleted; the one from before the building was kept")
	}
	if slices.Contains(ids, old) {
		t.Log("both kept")
	}
}
