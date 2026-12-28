package server

// How well a server copes, noted while it runs for the Optimize button.

import (
	"regexp"
	"time"

	"craftwarden/internal/platform"
)

// Load is what was noted since the server last started, or since its view or
// simulation distance was changed. It is not saved.
type Load struct {
	Played      time.Duration // how long someone was online
	MostPlayers int           // at once
	FellBehind  int           // how often Minecraft said so while someone was online
	// OutOfMemoryMB is the highest memory limit Java has run out of. A start
	// does not clear it, as a crash is often followed by one.
	OutOfMemoryMB int
}

var (
	// Both are matched from the start of the line, so nothing a player types can
	// pass for them.
	fellBehindRE  = regexp.MustCompile(`^(?:\[[^\]]*\] ?)+:? ?Can't keep up! `)
	outOfMemoryRE = regexp.MustCompile(`^(?:Caused by: |Terminating due to |Exception in thread "[^"]*" )?java\.lang\.OutOfMemoryError: (?:Java heap space|GC overhead limit exceeded)`)
)

// Load is what was noted so far.
func (s *Server) Load() Load {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.load
}

// restartLoadLocked begins again, because what is measured has changed.
func (s *Server) restartLoadLocked() {
	s.load = Load{OutOfMemoryMB: s.load.OutOfMemoryMB}
}

func (s *Server) noteLineLocked(line string) {
	if s.state == StateRunning && len(s.players) > 0 && fellBehindRE.MatchString(line) {
		s.load.FellBehind++
	}
	if outOfMemoryRE.MatchString(line) {
		s.load.OutOfMemoryMB = max(s.load.OutOfMemoryMB, s.limitMB)
	}
}

// notePlayLocked counts the time since the last look at the process.
func (s *Server) notePlayLocked(since time.Duration) {
	if s.state == StateRunning && len(s.players) > 0 {
		s.load.Played += since
	}
}

// distances are the settings that decide most of a server's work.
func distances(changes []platform.Property) bool {
	for _, c := range changes {
		if c.Key == "view-distance" || c.Key == "simulation-distance" {
			return true
		}
	}
	return false
}
