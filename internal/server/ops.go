package server

// What the features ask of a server. They never take its lock themselves:
// they look, hold it still for a moment to check and change something, or have
// it run a job.

import (
	"cmp"
	"encoding/json"
	"errors"
	"log"
	"path/filepath"
	"slices"
	"strings"

	"craftwarden/internal/apierr"
	"craftwarden/internal/platform"
	"craftwarden/internal/system"
)

// Kinds of job. While one of the last four runs, the server's files have to
// stay put.
const (
	jobInstall = "install"
	JobContent = "content" // adds files, which a running server does not mind
	JobReplace = "replace" // moves files the server may hold open
	JobBackup  = "backup"
	JobRestore = "restore"
	JobUpdate  = "update"
)

// ErrMoving refuses what can't be done while a server joins or leaves a
// network.
var ErrMoving = apierr.New(409, "the server is being added to or removed from a network; try again in a moment")

// Stopped reports a state in which nothing of ours runs.
func Stopped(state string) bool { return state == StateStopped || state == StateCrashed }

// Look is a copy of what a server is and does at one moment. What its settings
// point to is shared, and is only ever replaced, never changed.
type Look struct {
	Config
	State   string
	Message string
	Port    int
	EULA    bool // accepted
	Players []string
	Job     *Job   // nil when there is none
	Stuck   string // why nothing may touch the files; empty normally

	// Files goes up each time the files folder is swapped for another.
	Files int
	// Run tells one run of the process from another; 0 while there is none.
	Run int64
	// Exited is closed once that process is gone and the server says so.
	Exited       <-chan struct{}
	ShuttingDown bool  // Minecraft said it is stopping
	NextLine     int64 // the number the next console line gets
	Moving       bool
}

// Look says how the server is now.
func (s *Server) Look() Look {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lookLocked()
}

func (s *Server) lookLocked() Look {
	l := Look{Config: s.cfg, State: s.state, Message: s.message, Port: s.port, EULA: s.eula,
		Players: slices.Clone(s.players), Stuck: s.stuck, Files: s.filesGen,
		Exited: s.exited, ShuttingDown: s.shuttingDown, NextLine: s.nextSeq, Moving: s.moving}
	if s.cmd != nil {
		l.Run = s.run
	}
	if s.job != nil {
		j := *s.job
		l.Job = &j
	}
	return l
}

// Config is just the settings.
func (s *Server) Config() Config {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cfg
}

// Usable refuses while nothing may touch the files.
func (l Look) Usable() error {
	if l.Stuck != "" {
		return apierr.Conflict(l.Stuck)
	}
	if l.Moving {
		return ErrMoving
	}
	return nil
}

// Free refuses while nothing may touch the files, and while there is a job.
func (l Look) Free() error {
	if err := l.Usable(); err != nil {
		return err
	}
	if l.Job != nil {
		return apierr.Conflict("the server is busy (" + l.Job.Step + "); try again when that is done")
	}
	return nil
}

// Keeps refuses changes that a restore or an update would overwrite.
func (l Look) Keeps() error {
	if err := l.Usable(); err != nil {
		return err
	}
	if l.Job != nil && l.Job.Kind == JobRestore {
		return apierr.Conflict("a backup is being restored; try again when that is done")
	}
	if l.Job != nil && l.Job.Kind == JobUpdate {
		return apierr.Conflict("the server is being updated; try again when that is done")
	}
	return nil
}

// Held is a server that nothing else can change, start or stop.
type Held struct{ s *Server }

// Hold keeps the server as it is while fn runs, so that what fn checks still
// holds when it acts on it. fn has to be quick, and may ask of the server only
// what Held offers: anything else on it that waits its turn would wait for ever.
func (s *Server) Hold(fn func(h Held) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return fn(Held{s})
}

// Look is the server as it is while held.
func (h Held) Look() Look { return h.s.lookLocked() }

// Change changes the server's settings and saves them. If fn or saving fails,
// they stay as they were.
func (h Held) Change(fn func(c *Config) error) error {
	old := h.s.cfg
	cfg := old
	if err := fn(&cfg); err != nil {
		return err
	}
	h.s.cfg = cfg
	if err := h.s.saveLocked(); err != nil {
		h.s.cfg = old
		return err
	}
	return nil
}

// PutBack returns to earlier settings, after a change that they were saved for
// has failed. They are in force again even if saving fails, so that the next
// save repairs the file.
func (h Held) PutBack(earlier Config) error {
	h.s.cfg = earlier
	return h.s.saveLocked()
}

// SetPort is for when the port is known before the server's files are read
// again.
func (h Held) SetPort(port int) { h.s.port = port }

// NeedRestart marks a running server's files as newer than what it has loaded.
func (h Held) NeedRestart() { h.s.needsRestart = h.s.needsRestart || h.s.cmd != nil }

// Settle finishes the settings file of a server that nothing is running.
func (h Held) Settle() error { return h.s.settleSettingsLocked() }

// Start begins a job, unless there is one or the files may not be touched.
func (h Held) Start(w Work) error { return h.s.startJobLocked(w) }

// Change is Held.Change without anything to check first.
func (s *Server) Change(fn func(c *Config) error) error {
	return s.Hold(func(h Held) error { return h.Change(fn) })
}

// Swapped is Change for settings that belong to a files folder just put in
// place of the old one.
func (s *Server) Swapped(fn func(c *Config)) error {
	return s.Hold(func(h Held) error {
		s.filesGen++
		return h.Change(func(c *Config) error {
			fn(c)
			return nil
		})
	})
}

// PutBack is for when an earlier files folder is back in place: panel.json
// becomes, byte for byte, what it was with it.
func (s *Server) PutBack(panel []byte) error {
	var cfg Config
	if err := json.Unmarshal(panel, &cfg); err != nil {
		return err
	}
	cfg.Kind = cmp.Or(cfg.Kind, platform.KindVanilla)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.filesGen++
	if err := system.WriteFileAtomic(filepath.Join(s.Dir, "panel.json"), panel); err != nil {
		return err
	}
	s.cfg = cfg
	return nil
}

// Say puts a message on the server, until its next job or start.
func (s *Server) Say(message string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.message = message
}

// SetStuck says why nothing may touch the server's files, or with "" that it
// is over.
func (s *Server) SetStuck(why string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stuck = why; why != "" {
		s.message = why
	}
}

// Redact keeps a secret out of the console from now on, or with "" none.
func (s *Server) Redact(secret string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.redact = secret
}

// WithoutSecret leaves out of a text what Redact keeps out of the console.
func (s *Server) WithoutSecret(text string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.redact == "" {
		return text
	}
	return strings.ReplaceAll(text, s.redact, "(secret)")
}

// Claim holds servers that join or leave a network: until release, they can't
// be started and their files are left alone. None may be running, but the one
// just made for the network may still be installing.
func Claim(servers []*Server, installing string) (release func(), err error) {
	var held []*Server
	release = func() {
		for _, s := range held {
			s.mu.Lock()
			s.moving = false
			s.mu.Unlock()
		}
	}
	for _, s := range servers {
		s.mu.Lock()
		switch {
		case s.stuck != "":
			err = apierr.Conflict(s.stuck)
		case s.moving:
			err = ErrMoving
		case s.cfg.ID == installing && (s.state == StateInstalling || s.state == StateStopped):
		case s.state == StateInstalling:
			err = apierr.Conflict(s.cfg.Name + " is still being set up; try again when that is done")
		case s.state != StateStopped && s.state != StateCrashed && s.state != StateFailed:
			err = apierr.Conflict("stop " + s.cfg.Name + " first")
		case s.job != nil:
			err = apierr.Conflict(s.cfg.Name + " is busy (" + s.job.Step + ")")
		}
		if err == nil {
			s.moving = true
			s.dropComebackLocked()
			held = append(held, s)
		}
		s.mu.Unlock()
		if err != nil {
			release()
			return nil, err
		}
	}
	return release, nil
}

// JobError words a failure for the server's message, which anyone signed in can
// read, so it leaves out where CraftWarden's folder is.
func (s *Server) JobError(what string, err error) error {
	log.Printf("%s: %s: %v", s.ID(), what, err)
	return errors.New(what + ": " + strings.ReplaceAll(err.Error(), s.m.DataDir, "data"))
}
