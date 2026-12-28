package server

import (
	"errors"
	"fmt"
	"log"
	"regexp"
	"strings"
	"time"
)

// A server's process, for the features that follow or end one.

// Send queues a command for one particular run of the process, leaving the
// place that is kept for "stop". It never waits, and says whether it could.
func (s *Server) Send(run int64, command string) bool {
	s.mu.Lock()
	sent := s.cmd != nil && s.run == run && s.sendLocked(command+"\n", 1)
	s.mu.Unlock()
	if sent {
		s.AddLine("> " + command)
	}
	return sent
}

// Listen has fn hear each console line, in order and before it is shown. fn is
// called with the server held, so it has to be quick and ask nothing of it.
// There is one listener at a time; nil ends it.
func (s *Server) Listen(fn func(line string)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.listener = fn
}

// Ask sends commands of CraftWarden's own to one particular run of the process.
// They are not shown on the console, and neither is a line that take takes as
// their answer. take hears each line, like Listen's fn, until it is done or the
// process has gone. Ask says whether it could: not while others wait for theirs.
func (s *Server) Ask(run int64, commands []string, take func(line string) (taken, done bool)) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	// Half of the queue is left for the people.
	if s.cmd == nil || s.run != run || s.answers != nil || len(s.input)+len(commands) > inputQueue/2 {
		return false
	}
	for _, c := range commands {
		s.input <- c + "\n" // there is room, and only holders of the lock add to it
	}
	s.answers = take
	return true
}

// OnTrial marks a run whose stop gives up the job that started it.
func (s *Server) OnTrial(on bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.trial = on
}

// StopRunning asks a running server to stop and waits until it has. One that
// was about to be started again after a crash counts as running.
func (s *Server) StopRunning(report func(string, int)) (wasRunning bool, err error) {
	s.mu.Lock()
	if s.cmd == nil {
		wasRunning = s.comeback != nil
		s.dropComebackLocked()
		s.mu.Unlock()
		return wasRunning, nil
	}
	if s.state != StateStopping && !s.sendLocked("stop\n", 0) {
		s.mu.Unlock()
		return false, errors.New("the server is not accepting commands")
	}
	wasRunning = s.state != StateStopping // else someone else wants it stopped
	s.state, s.restart = StateStopping, false
	exited := s.exited
	s.mu.Unlock()
	report("Stopping the server", 0)
	select {
	case <-exited:
		return wasRunning, nil
	case <-time.After(s.m.StopTimeout):
	}
	err = fmt.Errorf("the server did not stop within %s, so nothing was changed", s.m.StopTimeout)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cmd == nil {
		return wasRunning, err // it has just gone
	}
	// It was running, so once it has stopped it is started again.
	s.restart = wasRunning
	return false, err
}

// EndProcess kills the server and waits. Only for a trial: its files are a copy
// that is about to be thrown away.
func (s *Server) EndProcess() {
	s.mu.Lock()
	cmd, exited := s.cmd, s.exited
	if cmd != nil {
		s.state, s.restart = StateStopping, false
		if err := cmd.Process.Kill(); err != nil {
			log.Print(err)
		}
	}
	s.mu.Unlock()
	if cmd != nil {
		<-exited
	}
}

func (s *Server) Running() (bool, string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cmd != nil, s.state
}

// StopAndWait asks a process to stop and waits until it has, forcing it after
// the deadline.
func (s *Server) StopAndWait(deadline time.Time) {
	_ = s.Stop(false)
	s.mu.Lock()
	running, exited := s.cmd != nil, s.exited
	s.restart = false
	s.mu.Unlock()
	if !running {
		return
	}
	select {
	case <-exited:
	case <-time.After(time.Until(deadline)):
		log.Printf("%s did not stop in time; forcing it", s.Config().Name)
		_ = s.Kill()
		<-exited
	}
}

var saveCommandRE = regexp.MustCompile(`(?:^|\srun\s+)/?(?:minecraft:)?save-(?:on|off|all)(?:\s|$)`)

// changesSaving reports whether a console command would turn saving on or off,
// or write the world.
func changesSaving(command string) bool { return saveCommandRE.MatchString(strings.TrimSpace(command)) }

// bedrockSaveRE is the same for Bedrock.
var bedrockSaveRE = regexp.MustCompile(`^save(?:\s|$)`)
