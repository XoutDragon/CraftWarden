package schedule

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"craftwarden/internal/fakes"
	"craftwarden/internal/paneltest"
	"craftwarden/internal/server"
)

func TestMain(m *testing.M) { fakes.Main(m) }

var must, waitFor = fakes.Must, fakes.WaitFor

func at(t *testing.T, s string) time.Time {
	t.Helper()
	v, err := time.ParseInLocation("2006-01-02 15:04:05", s, berlin(t))
	must(t, err)
	return v
}

func berlin(t *testing.T) *time.Location {
	t.Helper()
	l, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Skip(err)
	}
	return l
}

func TestNext(t *testing.T) {
	// 2026-12-28 is a Monday.
	for _, c := range []struct {
		when        When
		after, want string
	}{
		{When{Time: "04:00"}, "2026-12-28 03:59:59", "2026-12-28 04:00:00"},
		{When{Time: "04:00"}, "2026-12-28 04:00:00", "2026-12-29 04:00:00"},
		{When{Time: "04:00", Days: []int{0}}, "2026-12-28 03:00:00", "2027-01-03 04:00:00"},
		{When{Time: "04:00", Days: []int{1}}, "2026-12-28 04:00:00", "2027-01-04 04:00:00"},
		{When{EveryMinutes: 360}, "2026-12-28 06:00:00", "2026-12-28 12:00:00"},
		{When{EveryMinutes: 360}, "2026-12-28 23:00:00", "2026-12-29 00:00:00"},
		{When{EveryMinutes: 60, Days: []int{2}}, "2026-12-28 10:10:00", "2026-12-29 00:00:00"},
		// The clocks go forward at 2:00 on 28 March and back at 3:00 on 31 October.
		{When{Time: "04:00"}, "2027-03-27 04:00:00", "2027-03-28 04:00:00"},
		{When{Time: "04:00"}, "2027-10-30 04:00:00", "2027-10-31 04:00:00"},
	} {
		if got := c.when.next(at(t, c.after)); !got.Equal(at(t, c.want)) {
			t.Errorf("%+v after %s: %s, want %s", c.when, c.after, got, c.want)
		}
	}
}

// Each time comes once, also on the nights the clocks change.
func TestClockChanges(t *testing.T) {
	for _, night := range []string{"2027-03-28 00:00:00", "2027-10-31 00:00:00"} {
		n := 0
		for now := at(t, night); now.Before(at(t, night).Add(6 * time.Hour)); now = now.Add(tick) {
			if (When{Time: "02:30"}).due(now, now.Add(tick), 0) {
				n++
			}
		}
		if n != 1 {
			t.Errorf("%s: %d times", night, n)
		}
	}
}

func TestChecks(t *testing.T) {
	for _, c := range []Schedule{
		{Action: "start", When: When{Time: "04:00"}},
		{Action: actionRestart},
		{Action: actionRestart, When: When{Time: "25:00"}},
		{Action: actionRestart, When: When{EveryMinutes: 30}},
		{Action: actionRestart, When: When{EveryMinutes: 420}},
		{Action: actionRestart, When: When{EveryMinutes: -60}},
		{Action: actionRestart, When: When{Time: "04:00", Days: []int{7}}},
		{Action: actionCommand, When: When{Time: "04:00"}},
		{Action: actionCommand, Command: "say a\nstop", When: When{Time: "04:00"}},
		{Action: actionCommand, Command: strings.Repeat("x", maxLength+1), When: When{Time: "04:00"}},
	} {
		if c.check() == nil {
			t.Errorf("accepted: %+v", c)
		}
	}
}

// night is a running server, and a time on its clock.
func night(t *testing.T) (*Schedules, *server.Server, time.Time) {
	t.Helper()
	m, err := server.NewManager(t.TempDir())
	must(t, err)
	s := paneltest.Open(t, m)
	paneltest.Running(t, s)
	p := New(m)
	now := at(t, "2026-12-28 03:59:58")
	p.seen = now
	return p, s, now
}

func add(t *testing.T, p *Schedules, s *server.Server, c Schedule) string {
	t.Helper()
	c.Enabled = true
	id, err := p.Add(s, c)
	must(t, err)
	return id
}

func console(s *server.Server) string {
	lines, _ := s.LinesFrom(0)
	return strings.Join(lines, "\n")
}

func problem(t *testing.T, p *Schedules, s *server.Server) string {
	t.Helper()
	l, err := p.List(s, time.Now())
	must(t, err)
	return l.Schedules[0].Problem
}

var nightly = Schedule{Action: actionRestart, When: When{Time: "04:00"}}

func TestRestartsOnTime(t *testing.T) {
	p, s, now := night(t)
	add(t, p, s, nightly)
	run := s.Look().Run
	p.runDue(now.Add(time.Second))
	if s.Look().Run != run {
		t.Fatal("too early")
	}
	p.runDue(now.Add(5 * time.Second))
	waitFor(t, "the restart", func() bool { l := s.Look(); return l.Run > run && l.State == server.StateRunning })
	run = s.Look().Run
	p.runDue(now.Add(10 * time.Second))
	time.Sleep(100 * time.Millisecond)
	if l := s.Look(); l.Run != run || l.State != server.StateRunning {
		t.Fatal("restarted twice")
	}
}

func TestLeavesAStoppedServerAlone(t *testing.T) {
	p, s, now := night(t)
	add(t, p, s, nightly)
	must(t, s.Stop(false))
	waitFor(t, "the stop", func() bool { return s.View().State == server.StateStopped })
	p.runDue(now.Add(5 * time.Second))
	if up, _ := s.Running(); up || problem(t, p, s) == "" {
		t.Fatal("it was started, or nothing says why not")
	}
}

func TestMissedTimesAreNotMadeUpFor(t *testing.T) {
	p, s, now := night(t)
	add(t, p, s, nightly)
	run := s.Look().Run
	p.runDue(now.Add(3 * time.Hour))
	p.runDue(now.Add(3*time.Hour + tick))
	if l := s.Look(); l.Run != run || l.State != server.StateRunning {
		t.Fatal("restarted hours late")
	}
}

func TestClockSetBack(t *testing.T) {
	p, s, now := night(t)
	add(t, p, s, Schedule{Action: actionCommand, Command: "say hi", When: When{Time: "04:00"}})
	for _, d := range []time.Duration{5, -20, 0, 5, 10} {
		p.runDue(now.Add(d * time.Second))
	}
	if n := strings.Count(console(s), "> say hi"); n != 1 {
		t.Fatalf("done %d times", n)
	}
}

func TestRestartWaitsForABackup(t *testing.T) {
	p, s, now := night(t)
	id := add(t, p, s, nightly)
	done := make(chan struct{})
	busy := func() {
		must(t, s.Hold(func(h server.Held) error {
			return h.Start(server.Work{Kind: server.JobBackup, Do: func(func(string, int)) error { <-done; return nil }})
		}))
	}
	busy()
	run := s.Look().Run
	p.runDue(now.Add(5 * time.Second))
	l, err := p.List(s, now)
	must(t, err)
	if s.Look().State != server.StateRunning || !l.Schedules[0].Waiting {
		t.Fatal("it did not wait")
	}
	// Deleting the schedule calls the restart off.
	must(t, p.Delete(s, id))
	close(done)
	waitFor(t, "the job", func() bool { return s.Look().Job == nil })
	p.runDue(now.Add(10 * time.Second))
	if at := s.Look(); at.Run != run || at.State != server.StateRunning {
		t.Fatal("restarted for a deleted schedule")
	}

	add(t, p, s, Schedule{Action: actionRestart, When: When{Time: "04:01"}})
	done = make(chan struct{})
	busy()
	p.runDue(now.Add(65 * time.Second))
	close(done)
	waitFor(t, "the job", func() bool { return s.Look().Job == nil })
	p.runDue(now.Add(70 * time.Second))
	waitFor(t, "the restart", func() bool { return s.Look().Run > run })
}

func TestCommandsAndWarnings(t *testing.T) {
	p, s, now := night(t)
	add(t, p, s, Schedule{Action: actionCommand, Command: "/say hello", When: When{EveryMinutes: 30}})
	warned := nightly
	warned.Time, warned.Warn = "04:05", true
	add(t, p, s, warned)
	p.runDue(now.Add(5 * time.Second)) // 04:00:03
	if c := console(s); !strings.Contains(c, "> say hello") || strings.Contains(c, "restarts in") {
		t.Fatalf("nobody is online to warn:\n%s", c)
	}
	must(t, s.Command("Steve joined the game"))
	waitFor(t, "a player", func() bool { return len(s.Look().Players) == 1 })
	for d := 10 * time.Second; d < 5*time.Minute; d += tick {
		p.runDue(now.Add(d))
	}
	c := console(s)
	for _, want := range []string{"in 1 minute.", "in 10 seconds."} {
		if strings.Count(c, "> say The server restarts "+want) != 1 {
			t.Errorf("%s: not said once:\n%s", want, c)
		}
	}
	if s.Look().State != server.StateRunning {
		t.Fatal("restarted before the time")
	}
}

func TestSchedulesAreKept(t *testing.T) {
	p, s, _ := night(t)
	id := add(t, p, s, nightly)
	off := nightly
	off.EveryMinutes = 120
	must(t, p.Change(s, id, off))
	l, err := New(p.Manager).List(s, time.Now())
	must(t, err)
	if len(l.Schedules) != 1 || l.Schedules[0].EveryMinutes != 120 || l.Schedules[0].Time != "" || l.Schedules[0].Next != nil {
		t.Fatalf("%+v", l)
	}
	path := filepath.Join(s.Dir, file)
	must(t, os.WriteFile(path, []byte("{"), 0o600))
	broken := New(p.Manager)
	if _, err := broken.Add(s, nightly); err == nil {
		t.Fatal("a damaged file was written over")
	}
	if b, _ := os.ReadFile(path); string(b) != "{" {
		t.Fatal("the damaged file changed")
	}
}
