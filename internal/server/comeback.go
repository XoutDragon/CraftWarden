package server

// Starting a server again that stopped without being asked to.

import (
	"errors"
	"time"

	"craftwarden/internal/apierr"
)

// comebackDelays is how long to wait before each try. After the last the server
// stays down: it needs a person.
var comebackDelays = []time.Duration{10 * time.Second, time.Minute, 5 * time.Minute}

const (
	// steadyAfter is how long a server has to have run for its next crash to
	// count as the first.
	steadyAfter = 10 * time.Minute
	// comebackRetry is how soon to look again while something is in the way.
	comebackRetry = 2 * time.Second
)

// comeback is a start that is due. Whoever starts or stops the server, or puts
// other files in it, before then takes over, and it is dropped.
type comeback struct {
	at    time.Time
	timer *time.Timer
	note  string // what the server says once it is back
}

func (s *Server) dropComebackLocked() {
	if s.comeback != nil {
		s.comeback.timer.Stop()
		s.comeback = nil
	}
}

// ComingBack says whether the server is about to be started again.
func (s *Server) ComingBack() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.comeback != nil
}

// afterCrashLocked decides what follows a crash. A server that never got as far
// as running is left alone, as it would most likely fail the same way again.
func (s *Server) afterCrashLocked() {
	wasUp := !s.readyAt.IsZero()
	if wasUp && time.Since(s.readyAt) >= steadyAfter {
		s.crashes = 0
	}
	// An update deals with the version it is trying.
	trying := s.forUpdate && s.job != nil && s.job.Kind == JobUpdate
	if s.cfg.NoCrashRestart || trying || !wasUp && !s.cameBack {
		return
	}
	s.comeBackLocked("The server crashed on " + time.Now().Format("2 January at 15:04") +
		" and was started again. Its earlier logs usually say why.")
}

// comeBackLocked plans the next try, or gives up.
func (s *Server) comeBackLocked(note string) {
	if s.m.Ctx.Err() != nil {
		return
	}
	if s.crashes >= len(s.m.comebackDelays) {
		s.crashes = 0
		s.message += " It keeps happening, so CraftWarden has stopped trying to start it again."
		return
	}
	delay := s.m.comebackDelays[s.crashes]
	s.crashes++
	c := &comeback{at: time.Now().Add(delay), note: note}
	c.timer = time.AfterFunc(delay, func() { s.comeBack(c) })
	s.comeback = c
}

func (s *Server) comeBack(c *comeback) {
	defer s.m.Hub.Notify()
	// Not held, as it asks about the server's network.
	refused := s.m.Hooks.MayStart(s) != nil
	s.mu.Lock()
	if s.comeback != c {
		s.mu.Unlock()
		return
	}
	if refused || s.job != nil || s.moving {
		c.timer = time.AfterFunc(comebackRetry, func() { s.comeBack(c) })
		s.mu.Unlock()
		return
	}
	s.mu.Unlock()
	s.AddLine("[CraftWarden] Starting the server again.")
	s.m.Note(s.ID(), "restart after a crash", "")
	err := s.start(startOptions{comeback: c}, func() error {
		if s.m.Ctx.Err() != nil {
			return apierr.Conflict("CraftWarden is stopping")
		}
		return nil
	})
	if errors.Is(err, errTakenOver) {
		return
	}
	if err == nil {
		s.mu.Lock()
		if s.cmd != nil && s.message == "" {
			s.message = c.note
		}
		s.mu.Unlock()
		return
	}
	s.AddLine("[CraftWarden] " + s.JobError("the server could not be started again", err).Error())
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.comeback == c {
		s.comeback = nil // refused before anything was done
	}
	if s.cmd == nil && s.comeback == nil && Stopped(s.state) {
		s.comeBackLocked(c.note)
	}
}

// errTakenOver ends a start that someone else has got in before.
var errTakenOver = apierr.New(409, "the server is no longer waiting to be started again")

// startAfterStop is the second half of a restart. The server was meant to be
// off only for a moment, so what is in the way now is waited for.
func (s *Server) startAfterStop() {
	err := s.Start()
	if err == nil {
		return
	}
	err = s.JobError("the server could not be restarted", err)
	s.AddLine("[CraftWarden] " + err.Error())
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cmd == nil && s.comeback == nil && Stopped(s.state) {
		s.message, s.crashes = capital(err.Error())+".", 0
		s.comeBackLocked("")
	}
	s.m.Hub.Notify()
}

func capital(s string) string { return string(s[0]-'a'+'A') + s[1:] }

// SetCrashRestart says whether the server is started again after a crash.
func (s *Server) SetCrashRestart(on bool) error {
	defer s.m.Hub.Notify()
	return s.Hold(func(h Held) error {
		if err := h.Look().Keeps(); err != nil {
			return err
		}
		if !on {
			s.dropComebackLocked()
		}
		return h.Change(func(c *Config) error {
			c.NoCrashRestart = !on
			return nil
		})
	})
}
