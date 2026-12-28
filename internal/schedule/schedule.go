// Package schedule restarts servers and sends them commands at set times.
package schedule

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"craftwarden/internal/apierr"
	"craftwarden/internal/server"
	"craftwarden/internal/system"
)

const (
	file      = "schedules.json" // beside panel.json
	maxEach   = 20               // per server
	maxLength = 1000             // of a command

	actionRestart = "restart"
	actionCommand = "command"

	// tick is how often it looks at the clock.
	tick = 5 * time.Second
	// late is how long after its time something is still done. A computer that
	// was asleep at 4:00 must not restart its servers when it wakes at 18:00.
	late = 5 * time.Minute
	// patience is how long a restart waits for a backup or other job to end.
	patience = time.Hour
)

// warnings are how long before a restart the players are told.
var warnings = []struct {
	before time.Duration
	text   string
}{{5 * time.Minute, "5 minutes"}, {time.Minute, "1 minute"}, {10 * time.Second, "10 seconds"}}

// When says at which times something happens, by this computer's clock: at one
// time of day on some days of the week, or every so many minutes from midnight.
type When struct {
	Time         string `json:"time,omitempty"` // "04:00"
	Days         []int  `json:"days,omitempty"` // 0 is Sunday; none means every day
	EveryMinutes int    `json:"everyMinutes,omitempty"`
}

// Schedule is one thing a server does by the clock.
type Schedule struct {
	ID      string `json:"id"`
	Action  string `json:"action"`
	Command string `json:"command,omitempty"`
	When
	Warn    bool `json:"warn,omitempty"` // tell the players before a restart
	Enabled bool `json:"enabled"`
}

// next is the first time after the one given.
func (w When) next(after time.Time) time.Time {
	first, every := 0, w.EveryMinutes
	if every <= 0 {
		at, err := time.Parse("15:04", w.Time)
		if err != nil {
			return time.Time{}
		}
		first, every = at.Hour()*60+at.Minute(), 24*60
	}
	y, m, d := after.Date()
	for day := d; day <= d+8; day++ {
		// Noon is on the same date whatever the clocks do that day.
		weekday := int(time.Date(y, m, day, 12, 0, 0, 0, after.Location()).Weekday())
		if len(w.Days) > 0 && !slices.Contains(w.Days, weekday) {
			continue
		}
		for minute := first; minute < 24*60; minute += every {
			if t := time.Date(y, m, day, 0, minute, 0, 0, after.Location()); t.After(after) {
				return t
			}
		}
	}
	return time.Time{}
}

// due reports whether a time that is `before` ahead of the schedule's falls
// after `from` and not after `to`.
func (w When) due(from, to time.Time, before time.Duration) bool {
	t := w.next(from.Add(before))
	return !t.IsZero() && !t.After(to.Add(before))
}

func (c *Schedule) check() error {
	switch c.Action {
	case actionRestart:
		c.Command = ""
	case actionCommand:
		c.Warn = false
		c.Command = strings.TrimPrefix(strings.TrimSpace(c.Command), "/")
		if c.Command == "" || strings.ContainsAny(c.Command, "\r\n") {
			return apierr.Invalid("enter a single command")
		}
		if len(c.Command) > maxLength {
			return apierr.Invalid(fmt.Sprintf("the command is too long; the limit is %d characters", maxLength))
		}
	default:
		return apierr.Invalid("choose a restart or a command")
	}
	if c.EveryMinutes != 0 {
		least := 5
		if c.Action == actionRestart {
			least = 60
		}
		// Only what divides a day comes at the same times each day.
		if c.EveryMinutes < least || c.EveryMinutes > 12*60 || 24*60%c.EveryMinutes != 0 {
			return apierr.Invalid(fmt.Sprintf("choose a number of minutes from %d to 720 that divides a day evenly", least))
		}
		c.Time = ""
	} else {
		at, err := time.Parse("15:04", c.Time)
		if err != nil {
			return apierr.Invalid("enter a time of day, such as 04:00")
		}
		c.Time = at.Format("15:04")
	}
	days := slices.Clone(c.Days)
	slices.Sort(days)
	c.Days = slices.Compact(days)
	if len(c.Days) > 0 && (c.Days[0] < 0 || c.Days[len(c.Days)-1] > 6) {
		return apierr.Invalid("choose days of the week from 0, Sunday, to 6")
	}
	if len(c.Days) == 7 {
		c.Days = nil
	}
	return nil
}

// Schedules follows the clock for every server.
type Schedules struct {
	*server.Manager
	kept server.Kept[state]
	seen time.Time // up to when everything has been done
}

func New(m *server.Manager) *Schedules { return &Schedules{Manager: m} }

// state is what is kept about one server.
type state struct {
	mu      sync.Mutex
	loaded  bool
	broken  error // why the file can't be read
	list    []Schedule
	last    map[string]outcome
	waiting *waiting
}

type outcome struct {
	at      time.Time
	problem string
}

// waiting is a restart that has to wait for a job to end.
type waiting struct {
	schedule string
	run      int64 // of the process; another one needs no restart
	until    time.Time
}

func (m *Schedules) of(s *server.Server) *state {
	st := m.kept.Of(s, func() *state { return &state{last: map[string]outcome{}} })
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.loaded {
		return st
	}
	st.loaded = true
	b, err := os.ReadFile(filepath.Join(s.Dir, file))
	if errors.Is(err, fs.ErrNotExist) {
		return st
	}
	if err == nil {
		err = json.Unmarshal(b, &st.list)
	}
	if err != nil {
		// Nothing runs, and nothing is written over what may still be mended.
		log.Printf("%s: the schedules can't be read: %v", s.ID(), err)
		st.list, st.broken = nil, apierr.New(500, "the schedules are damaged; see "+file+" in the server's folder")
	}
	return st
}

// change replaces a server's schedules.
func (m *Schedules) change(s *server.Server, fn func(list []Schedule) ([]Schedule, error)) error {
	st := m.of(s)
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.broken != nil {
		return st.broken
	}
	list, err := fn(slices.Clone(st.list))
	if err != nil {
		return err
	}
	b, err := json.MarshalIndent(list, "", "  ")
	if err != nil {
		return err
	}
	if err := system.WriteFileAtomic(filepath.Join(s.Dir, file), b); err != nil {
		return err
	}
	st.list = list
	return nil
}

// Add makes a new schedule.
func (m *Schedules) Add(s *server.Server, c Schedule) (string, error) {
	if err := c.check(); err != nil {
		return "", err
	}
	c.ID = system.RandomHex(6)
	return c.ID, m.change(s, func(list []Schedule) ([]Schedule, error) {
		if len(list) >= maxEach {
			return nil, apierr.Conflict(fmt.Sprintf("a server can have up to %d schedules", maxEach))
		}
		return append(list, c), nil
	})
}

var errNone = apierr.New(404, "schedule not found")

// Change replaces a schedule.
func (m *Schedules) Change(s *server.Server, id string, c Schedule) error {
	if err := c.check(); err != nil {
		return err
	}
	c.ID = id
	return m.change(s, func(list []Schedule) ([]Schedule, error) {
		i := slices.IndexFunc(list, func(c Schedule) bool { return c.ID == id })
		if i < 0 {
			return nil, errNone
		}
		list[i] = c
		m.forget(s, id)
		return list, nil
	})
}

// Delete removes a schedule.
func (m *Schedules) Delete(s *server.Server, id string) error {
	return m.change(s, func(list []Schedule) ([]Schedule, error) {
		left := slices.DeleteFunc(slices.Clone(list), func(c Schedule) bool { return c.ID == id })
		if len(left) == len(list) {
			return nil, errNone
		}
		m.forget(s, id)
		return left, nil
	})
}

// forget drops what a schedule was about to do. Its state is locked.
func (m *Schedules) forget(s *server.Server, id string) {
	st := m.kept.Of(s, nil) // made by now
	if st.waiting != nil && st.waiting.schedule == id {
		st.waiting = nil
	}
}

// Start follows the clock from now on.
func (m *Schedules) Start() {
	m.seen = time.Now()
	go func() {
		for range time.Tick(tick) {
			if m.Ctx.Err() != nil {
				return
			}
			m.runDue(time.Now())
		}
	}()
}

// runDue does what has come due since it was last called.
func (m *Schedules) runDue(now time.Time) {
	// Without the monotonic clock, which some systems stop during sleep.
	now = now.Round(0)
	from := m.seen
	if back := from.Sub(now); back > 0 && back < time.Hour {
		return // the clock was put right; nothing is done twice
	}
	m.seen = now
	if from.After(now) {
		return
	}
	if oldest := now.Add(-late); from.Before(oldest) {
		from = oldest
	}
	for _, s := range m.All() {
		m.runServer(s, from, now)
	}
}

func (m *Schedules) runServer(s *server.Server, from, now time.Time) {
	st := m.of(s)
	st.mu.Lock()
	list, held := slices.Clone(st.list), st.waiting
	st.mu.Unlock()
	// The server is spoken to without the lock, which comes after its own.
	did := map[string]outcome{}
	waits := held
	for _, c := range list {
		if !c.Enabled {
			continue
		}
		if c.Warn {
			m.warn(s, c, from, now)
		}
		if !c.due(from, now, 0) {
			continue
		}
		at := s.Look()
		if at.State != server.StateRunning {
			// One that is down was stopped on purpose, or has crashed, which is
			// dealt with elsewhere.
			did[c.ID] = outcome{now, "the server was not running"}
			continue
		}
		if c.Action == actionRestart {
			waits = &waiting{c.ID, at.Run, now.Add(patience)}
			continue
		}
		problem := ""
		if at.Job != nil && at.Job.Kind == server.JobUpdate {
			problem = "the server was being updated"
		} else if err := s.Command(c.Command); err != nil {
			problem = err.Error()
		} else {
			m.Note(s.ID(), "scheduled command", c.Command)
		}
		did[c.ID] = outcome{now, problem}
	}
	if waits != nil {
		if done, problem := m.restart(s, *waits, now); done {
			did[waits.schedule] = outcome{now, problem}
			waits = nil
		}
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.waiting == held { // else that schedule was changed or deleted
		st.waiting = waits
	}
	for id, o := range did {
		st.last[id] = o
	}
}

// restart restarts the server unless something is in the way. done is false
// while it is worth trying again.
func (m *Schedules) restart(s *server.Server, w waiting, now time.Time) (done bool, problem string) {
	at := s.Look()
	switch {
	case at.Run != w.run || at.State != server.StateRunning:
		return true, "" // restarted or stopped meanwhile
	case at.Job != nil || at.Moving || m.Hooks.MayStart(s) != nil:
		if now.After(w.until) {
			return true, "the server was busy for too long"
		}
		return false, ""
	}
	if err := s.Stop(true); err != nil {
		if now.After(w.until) {
			return true, err.Error()
		}
		return false, ""
	}
	s.AddLine("[CraftWarden] Restarting, as scheduled.")
	m.Note(s.ID(), "scheduled restart", "")
	return true, ""
}

// warn tells the players of a restart that is coming, if there are any.
func (m *Schedules) warn(s *server.Server, c Schedule, from, now time.Time) {
	// After a pause the time given would be wrong.
	if now.Sub(from) > 3*tick {
		return
	}
	for _, w := range warnings {
		if !c.due(from, now, w.before) {
			continue
		}
		at := s.Look()
		if at.State == server.StateRunning && len(at.Players) > 0 {
			_ = s.Command("say The server restarts in " + w.text + ".")
		}
		return
	}
}
