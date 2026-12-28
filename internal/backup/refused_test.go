//go:build unix

package backup

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"craftwarden/internal/paneltest"
	"craftwarden/internal/server"
)

// Two saves in a row that both fail, which takes a pipe that a write waits for.

// reopened is the server as another panel finds it on its next start.
func reopened(t *testing.T, m *app) *server.Server {
	t.Helper()
	again, err := openApp(m.DataDir)
	must(t, err)
	t.Cleanup(func() { again.Close(time.Second) })
	return again.Get("abc")
}

// A refused change of schedule must not come back with the next save.
func TestScheduleRefusedTwice(t *testing.T) {
	for _, both := range []bool{false, true} {
		m, s := testServer(t)
		must(t, os.MkdirAll(backupsOf(s).backupDir(), 0o700))
		was := Schedule{6, 10}
		must(t, backupsOf(s).SetSchedule(was))
		panel := filepath.Join(s.Dir, "panel.json")
		wait := paneltest.Saved(panel)
		done := paneltest.FailsThen(t, backupsOf(s).plansPath(), func() {
			wait()
			if both {
				must(t, os.Mkdir(panel+".tmp", 0o700))
			}
		})
		if err := backupsOf(s).SetSchedule(Schedule{0, 1}); err == nil {
			t.Fatal("saved to a pipe")
		}
		<-done
		os.Remove(backupsOf(s).plansPath() + ".tmp")
		os.Remove(panel + ".tmp")
		must(t, s.Update("Renamed", 1024))
		if now, later := backupsOf(s).Schedule(), backupsOf(reopened(t, m)).Schedule(); now != was || later != was {
			t.Errorf("both failing %v: %+v, and after a restart %+v", both, now, later)
		}
	}
}

// A server deleted while the uploads are looked through, which is each minute
// and after every planned backup.
func TestDeleteWhileLooking(t *testing.T) {
	m, s := testServer(t)
	f := withFaults(m)
	d := folderDest(t, m, "disk")
	plan := addPlan(t, s, d.ID, 1, 3)
	f.set(func(f *faults) { f.putErr = os.ErrPermission })
	runPlan(t, s, plan) // now waits for its next try
	record := backupsOf(s).backupPath(localIDs(t, s)[0], ".json")
	b, err := os.ReadFile(record)
	must(t, err)
	must(t, os.Remove(record))
	must(t, syscall.Mkfifo(record, 0o600))
	done := make(chan struct{})
	go func() { m.backups.kickUploads(time.Now()); close(done) }()
	w, err := os.OpenFile(record, os.O_WRONLY, 0) // returns once it is being read
	must(t, err)
	must(t, m.Delete("abc"))
	must(t, os.Remove(record))
	must(t, os.WriteFile(record, b, 0o600))
	_, err = w.Write(b)
	must(t, err)
	w.Close()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("stuck")
	}
}
