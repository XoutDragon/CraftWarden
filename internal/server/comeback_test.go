package server

import (
	"errors"
	"strings"
	"testing"
	"time"
)

// crashing is a running server that comes back after the delays given.
func crashing(t *testing.T, delays ...time.Duration) (*Manager, *Server) {
	t.Helper()
	m, s := testServer(t)
	m.comebackDelays = delays
	must(t, s.AcceptEULA())
	must(t, s.Start())
	waitState(t, s, StateRunning)
	return m, s
}

func crash(t *testing.T, s *Server) {
	t.Helper()
	run := s.Look().Run
	must(t, s.Command("crash"))
	waitFor(t, "the crash", func() bool { return s.Look().Run != run })
}

func waitBack(t *testing.T, s *Server, after int64) {
	t.Helper()
	waitFor(t, "the server to come back", func() bool { at := s.Look(); return at.Run > after && at.State == StateRunning })
}

const soon, never = 50 * time.Millisecond, time.Hour

func TestComesBackAfterACrash(t *testing.T) {
	_, s := crashing(t, soon, soon)
	for range 2 {
		run := s.Look().Run
		crash(t, s)
		waitBack(t, s, run)
		if m := s.View().Message; !strings.Contains(m, "crashed on") {
			t.Fatalf("it says nothing of the crash: %q", m)
		}
	}
	// The third in a short time is one too many.
	crash(t, s)
	waitState(t, s, StateCrashed)
	if v := s.View(); v.RestartAt != nil || !strings.Contains(v.Message, "stopped trying") {
		t.Fatalf("it did not give up: %+v", v)
	}
	// A person who starts it begins the count again.
	must(t, s.Start())
	waitState(t, s, StateRunning)
	run := s.Look().Run
	crash(t, s)
	waitBack(t, s, run)
}

func TestLongRunForgetsCrashes(t *testing.T) {
	_, s := crashing(t, soon)
	for range 3 {
		s.mu.Lock()
		s.readyAt = time.Now().Add(-steadyAfter)
		s.mu.Unlock()
		run := s.Look().Run
		crash(t, s)
		waitBack(t, s, run)
	}
}

// Minecraft exits with 0 after an error in its main loop.
func TestCrashWithoutExitCode(t *testing.T) {
	_, s := crashing(t, never)
	s.Hear("[12:00:00] [Server thread/ERROR]: Encountered an unexpected exception")
	s.mu.Lock()
	s.sendLocked("stop\n", 0) // it ends by itself, not because it was asked to
	s.mu.Unlock()
	waitState(t, s, StateCrashed)
	if s.View().RestartAt == nil {
		t.Fatal("it is not started again")
	}
}

func TestStopTypedInTheGameIsNoCrash(t *testing.T) {
	_, s := crashing(t, soon)
	s.Hear("[12:00:00] [Server thread/INFO]: <Steve> [12:00:00] [Server thread/ERROR]: Encountered an unexpected exception")
	s.mu.Lock()
	s.sendLocked("stop\n", 0)
	s.mu.Unlock()
	waitState(t, s, StateStopped)
	time.Sleep(3 * soon)
	if s.View().State != StateStopped {
		t.Fatal("it was started again")
	}
}

// Whatever a person does with a server that is waiting ends the wait.
func TestWhoTakesOver(t *testing.T) {
	for name, act := range map[string]func(t *testing.T, m *Manager, s *Server){
		"stop":    func(t *testing.T, _ *Manager, s *Server) { must(t, s.Stop(false)) },
		"typed":   func(t *testing.T, _ *Manager, s *Server) { must(t, s.Command("stop")) },
		"turning": func(t *testing.T, _ *Manager, s *Server) { must(t, s.SetCrashRestart(false)) },
		"claim": func(t *testing.T, _ *Manager, s *Server) {
			release, err := Claim([]*Server{s}, "")
			must(t, err)
			release()
		},
		"restore": func(t *testing.T, _ *Manager, s *Server) {
			must(t, s.Hold(func(h Held) error {
				return h.Start(Work{Kind: JobRestore, Do: func(func(string, int)) error { return nil }})
			}))
		},
		"shutdown": func(t *testing.T, m *Manager, _ *Server) { m.StopAll(time.Now().Add(time.Second)) },
		"delete":   func(t *testing.T, m *Manager, s *Server) { must(t, m.Delete(s.ID())) },
	} {
		t.Run(name, func(t *testing.T) {
			m, s := crashing(t, 300*time.Millisecond)
			crash(t, s)
			if !s.ComingBack() {
				t.Fatal("it is not waiting")
			}
			act(t, m, s)
			time.Sleep(400 * time.Millisecond)
			if up, state := s.Running(); up || state == StateStarting {
				t.Fatal("it was started all the same")
			}
		})
	}
}

func TestOffLeavesItDown(t *testing.T) {
	m, s := crashing(t, soon)
	must(t, s.SetCrashRestart(false))
	crash(t, s)
	waitState(t, s, StateCrashed)
	if s.ComingBack() {
		t.Fatal("it is about to start")
	}
	again, err := openApp(m.DataDir)
	must(t, err)
	if again.Get("abc").View().CrashRestart {
		t.Fatal("the choice was not saved")
	}
}

// It would only fail the same way again.
func TestCrashWhileStarting(t *testing.T) {
	_, s := crashing(t, soon)
	s.mu.Lock()
	s.readyAt = time.Time{}
	s.mu.Unlock()
	crash(t, s)
	waitState(t, s, StateCrashed)
	if s.ComingBack() {
		t.Fatal("it is about to start")
	}
}

func TestComebackWaitsForAJob(t *testing.T) {
	_, s := crashing(t, soon)
	done := make(chan struct{})
	must(t, s.Hold(func(h Held) error {
		return h.Start(Work{Kind: JobBackup, Do: func(func(string, int)) error { <-done; return nil }})
	}))
	run := s.Look().Run
	crash(t, s)
	time.Sleep(4 * soon)
	if up, _ := s.Running(); up || !s.ComingBack() {
		t.Fatal("it did not wait")
	}
	close(done)
	waitBack(t, s, run)
}

// An update that was downloading when the server crashed starts it afterwards.
func TestUpdateTakesOverAComeback(t *testing.T) {
	_, s := crashing(t, never)
	crash(t, s)
	was, err := s.StopRunning(func(string, int) {})
	if !was || err != nil || s.ComingBack() {
		t.Fatalf("was running %v, %v", was, err)
	}
}

// A backup can begin in the moment a restart leaves the server down.
func TestRestartIsTriedAgain(t *testing.T) {
	m, s := crashing(t, soon)
	refusals := 1
	m.Hooks.BeforeStart = func(*Server, Config) error {
		if refusals--; refusals >= 0 {
			return errors.New("not now")
		}
		return nil
	}
	run := s.Look().Run
	must(t, s.Stop(true))
	waitBack(t, s, run)
	if refusals >= 0 {
		t.Fatal("nothing was in the way")
	}
}
