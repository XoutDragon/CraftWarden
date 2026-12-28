package server

import (
	"bufio"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"craftwarden/internal/apierr"
	"craftwarden/internal/auth"
	"craftwarden/internal/platform"
	"craftwarden/internal/system"
	"craftwarden/pluginkit"
)

// Server states, as sent to the UI.
const (
	StateInstalling = "installing"
	StateFailed     = "failed" // install did not finish
	StateStopped    = "stopped"
	StateStarting   = "starting"
	StateRunning    = "running"
	StateStopping   = "stopping"
	StateCrashed    = "crashed"
)

const (
	maxLines   = 2000
	maxCommand = 8192
	inputQueue = 64 // commands waiting for Minecraft to read them
)

// Paper colours some console lines even when they go to a pipe.
var ColourRE = regexp.MustCompile(`\x1b\[[0-9;]*[A-Za-z]`)

// Config is what is saved to disk for each server.
type Config struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	Kind      string    `json:"kind"` // missing means vanilla
	Version   string    `json:"version"`
	Build     string    `json:"build,omitempty"` // the platform's own version, if any
	MemoryMB  int       `json:"memoryMB"`
	JavaMajor int       `json:"javaMajor"`
	JVMArgs   []string  `json:"jvmArgs,omitempty"`   // only on servers set up before Launch
	Launch    []string  `json:"launch,omitempty"`    // arguments after the memory setting
	SHA256    string    `json:"sha256,omitempty"`    // of a server file that came without a checksum
	ExtraArgs []string  `json:"extraArgs,omitempty"` // an admin's own options for Java
	Installed bool      `json:"installed"`
	Created   time.Time `json:"created"`
	// Bedrock players, through Geyser. The port is kept while it is off.
	Geyser      bool `json:"geyser,omitempty"`
	BedrockPort int  `json:"bedrockPort,omitempty"`
	// WantsGeyser is set from creating the server until Geyser is being added.
	WantsGeyser bool `json:"wantsGeyser,omitempty"`

	// Which network the server is a world of; empty means its own id. Link is
	// there while that network has other worlds, behind the proxy. These two
	// are the only record of which world is where.
	NetworkID string     `json:"networkId,omitempty"`
	Link      *WorldLink `json:"link,omitempty"`
	// GroupName is set on the only world of a network that was made as one. A
	// network of two or more keeps its name in network.json instead.
	GroupName string `json:"groupName,omitempty"`

	Pack             *PackRef `json:"pack,omitempty"`             // the modpack still to be installed
	BackupEveryHours int      `json:"backupEveryHours,omitempty"` // 0 is off
	BackupKeep       int      `json:"backupKeep,omitempty"`       // scheduled backups kept

	// NoCrashRestart leaves the server down after a crash; see comeback.go.
	NoCrashRestart bool `json:"noCrashRestart,omitempty"`

	// Both are empty unless the server is running; see settings_live.go.
	Pending          []platform.Property `json:"pending,omitempty"`
	ManagementBefore []platform.Property `json:"managementBefore,omitempty"`
}

// LaunchArgs is everything Java is started with.
func (c Config) LaunchArgs() []string {
	args := append([]string{fmt.Sprintf("-Xmx%dM", c.MemoryMB)}, c.ExtraArgs...)
	if len(c.Launch) > 0 {
		return append(args, c.Launch...)
	}
	return append(append(args, c.JVMArgs...), "-jar", "server.jar", "nogui")
}

// Job is slow work on a server, one at a time.
type Job struct {
	Kind     string `json:"kind"`
	Step     string `json:"step"`
	Progress int    `json:"progress"` // percent of this step
}

type logLine struct {
	seq  int64
	text string
}

// Server is one Minecraft server and, while it runs, its process.
type Server struct {
	m   *Manager
	Dir string // holds panel.json and files/

	created time.Time // never changes, so it can be read without mu, like dir

	mu           sync.Mutex
	cfg          Config
	port         int
	maxPlayers   string
	eula         bool
	state        string
	message      string
	job          *Job // nil when there is none
	needsRestart bool
	restart      bool // start again once the process exits

	giveUp   func() // gives up the job under way, if it can be; called once
	trial    bool   // an update is seeing whether the new version starts
	stuck    string // why nothing may touch the files; empty normally
	filesGen int    // goes up when the files folder is swapped

	listener     func(line string)                    // hears each console line, under mu
	answers      func(line string) (taken, done bool) // see Ask
	mgmtPort     int                                  // 0 unless the running server can be managed
	mgmtSecret   string                               // for this run only
	shuttingDown bool                                 // Minecraft said it is stopping
	moving       bool                                 // a network is rewriting its files; see Claim

	cmd       *exec.Cmd
	run       int64       // goes up with each start
	input     chan string // lines for the process's standard input
	exited    chan struct{}
	startedAt time.Time
	readyAt   time.Time // when this run was first running; zero before
	failed    bool      // Minecraft said that it is ending because of an error
	forUpdate bool      // an update started this run
	cameBack  bool      // CraftWarden started this run by itself
	players   []string

	comeback *comeback // nil unless the server is about to be started again
	crashes  int       // tries to start it again since it last ran for long

	redact  string // a secret kept out of the console
	lines   []logLine
	nextSeq int64

	lastCPU  time.Duration
	lastTime time.Time
	cpu      float64
	rssMB    int64

	load    Load // see load.go
	limitMB int  // the memory limit this run was started with

	keptMu sync.Mutex  // the last to be taken
	kept   map[any]any // what the features keep about it, by *Kept
}

// View is the server as the UI sees it.
type View struct {
	ID           string     `json:"id"`
	Network      string     `json:"network"` // what CraftWarden plugins are installed on
	Name         string     `json:"name"`
	Kind         string     `json:"kind"`
	Version      string     `json:"version"`
	Build        string     `json:"build"`
	MemoryMB     int        `json:"memoryMB"`
	Port         int        `json:"port"`
	Protocol     string     `json:"protocol"`    // "tcp" or "udp"
	BedrockPort  *int       `json:"bedrockPort"` // null unless Bedrock players can join
	State        string     `json:"state"`
	Message      string     `json:"message"`
	Job          *Job       `json:"job"`
	EULA         bool       `json:"eula"`
	NeedsRestart bool       `json:"needsRestart"`
	Players      []string   `json:"players"`
	MaxPlayers   string     `json:"maxPlayers"`
	StartedAt    *time.Time `json:"startedAt"`
	CPU          float64    `json:"cpu"`
	UsedMB       int64      `json:"usedMB"`
	// BackupWarning is set when a backup plan has had no good backup for long.
	BackupWarning string `json:"backupWarning"`
	// CrashRestart says whether it is started again after a crash, and
	// RestartAt when that is about to happen.
	CrashRestart bool       `json:"crashRestart"`
	RestartAt    *time.Time `json:"restartAt"`
}

func (s *Server) FilesDir() string  { return filepath.Join(s.Dir, "files") }
func (s *Server) PropsPath() string { return filepath.Join(s.FilesDir(), "server.properties") }

// ID is the server's id, which is its folder's name. Unlike cfg, which is
// replaced as a whole when something in it changes, it can be read without
// s.mu.
func (s *Server) ID() string { return filepath.Base(s.Dir) }

func (s *Server) View() View {
	v := s.describe()
	s.m.Hooks.Describe(s, &v)
	return v
}

func (s *Server) describe() View {
	network := s.m.Hooks.NetworkOf(s.ID())
	s.mu.Lock()
	defer s.mu.Unlock()
	v := View{
		ID: s.cfg.ID, Network: network, Name: s.cfg.Name, Kind: s.cfg.Kind, Version: s.cfg.Version, Build: s.cfg.Build,
		MemoryMB: s.cfg.MemoryMB, Port: s.port, Protocol: s.programLocked().Protocol(), State: s.state, Message: s.message, EULA: s.eula,
		NeedsRestart: s.needsRestart, Players: append([]string{}, s.players...), MaxPlayers: s.maxPlayers,
		CPU: s.cpu, UsedMB: s.rssMB, CrashRestart: !s.cfg.NoCrashRestart,
	}
	if s.comeback != nil {
		t := s.comeback.at
		v.RestartAt = &t
	}
	if s.cfg.Geyser {
		p := s.cfg.BedrockPort
		v.BedrockPort = &p
	}
	if s.cmd != nil {
		t := s.startedAt
		v.StartedAt = &t
	}
	if s.job != nil {
		j := *s.job
		v.Job = &j
	}
	return v
}

// RefreshFiles re-reads the settings we display from the server's own files.
func (s *Server) RefreshFiles() {
	run := s.program()
	props, _ := run.ReadSettings(s.PropsPath())
	port, err := strconv.Atoi(platform.GetProp(props, "server-port", ""))
	if err != nil {
		port = run.DefaultPort()
	}
	eula, _ := platform.ReadProperties(filepath.Join(s.FilesDir(), "eula.txt"))
	s.mu.Lock()
	s.port = port
	s.maxPlayers = platform.GetProp(props, "max-players", "20")
	s.eula = platform.GetProp(eula, "eula", "") == "true"
	s.mu.Unlock()
}

func (s *Server) saveLocked() error {
	b, err := json.MarshalIndent(s.cfg, "", "  ")
	if err != nil {
		return err
	}
	if err := system.WriteFileAtomic(filepath.Join(s.Dir, "panel.json"), b); err != nil {
		return err
	}
	s.m.Hooks.Saved(s.ID(), s.cfg)
	return nil
}

// CutLine shortens a console line that is too long to keep.
func CutLine(text string) string {
	if len(text) > 4000 {
		text = strings.ToValidUTF8(text[:4000], "") + "…"
	}
	return text
}

func (s *Server) AddLine(text string) {
	text = CutLine(text)
	s.mu.Lock()
	if s.redact != "" {
		text = strings.ReplaceAll(text, s.redact, "(secret)")
	}
	s.lines = append(s.lines, logLine{s.nextSeq, text})
	s.nextSeq++
	if len(s.lines) > maxLines {
		s.lines = slices.Delete(s.lines, 0, len(s.lines)-maxLines)
	}
	s.mu.Unlock()
	s.m.Hub.Notify()
}

// LinesFrom returns log lines numbered seq and later, and the next number.
func (s *Server) LinesFrom(seq int64) ([]string, int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	for i := max(0, len(s.lines)-int(s.nextSeq-seq)); i < len(s.lines); i++ {
		out = append(out, s.lines[i].text)
	}
	return out, s.nextSeq
}

// Work is a job for a server.
type Work struct {
	Kind string // see jobInstall
	Step string // what it says it is doing at first
	// Do is the work. Its error's text becomes the server's message.
	Do func(report func(step string, pct int)) error
	// Settles is for work that leaves the files whole: a server that had crashed
	// then counts as stopped.
	Settles bool
	// GiveUp, if set, is called when someone stops a version on trial.
	GiveUp func()

	done  func(error) // gets the result under the lock, once the job is over
	after func()      // runs after a job that worked, without the lock
}

// startJobLocked runs work in the background as the server's one job.
func (s *Server) startJobLocked(w Work) error {
	if err := s.lookLocked().Free(); err != nil {
		return err
	}
	if w.Kind == JobRestore || w.Kind == JobReplace {
		s.dropComebackLocked() // someone is at work on it
	}
	job := &Job{Kind: w.Kind, Step: w.Step}
	s.job, s.message, s.giveUp = job, "", w.GiveUp
	go func() {
		err := w.Do(func(step string, pct int) {
			s.mu.Lock()
			job.Step, job.Progress = step, pct
			s.mu.Unlock()
			s.m.Hub.Notify()
		})
		s.mu.Lock()
		s.job, s.giveUp, s.trial = nil, nil, false
		if err != nil {
			s.message = err.Error()
		} else if w.Settles {
			s.state = StateStopped
		}
		if w.done != nil {
			w.done(err)
		}
		id, ended := s.cfg.ID, pluginkit.Event{Type: w.Kind, Version: s.cfg.Version, Message: s.message}
		s.mu.Unlock()
		if w.Kind == JobBackup || w.Kind == JobUpdate {
			ok := err == nil
			ended.OK = &ok
			s.m.Hooks.Events(id, ended)
		}
		s.m.Hub.Notify()
		if err == nil && w.after != nil {
			w.after()
		}
	}()
	return nil
}

// Install runs in the background; progress shows up in the view.
func (s *Server) Install() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state != StateFailed {
		return apierr.Conflict("this server is already installed")
	}
	return s.startInstallLocked()
}

func (s *Server) startInstallLocked() error {
	kind, version, pack := s.cfg.Kind, s.cfg.Version, s.cfg.Pack
	var res platform.Result
	err := s.startJobLocked(Work{Kind: jobInstall, Step: "Preparing", Do: func(report func(string, int)) error {
		var err error
		if pack != nil {
			res, err = s.m.Hooks.InstallPack(s.m.Ctx, s, *pack, report)
		} else {
			res, err = s.m.Installer.Install(s.m.Ctx, kind, version, "", s.FilesDir(), report, s.AddLine)
		}
		if err != nil {
			return err
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		s.cfg.JavaMajor, s.cfg.Build, s.cfg.Launch, s.cfg.SHA256 = res.JavaMajor, res.Build, res.Launch, res.SHA256
		s.cfg.Version = cmp.Or(res.Version, s.cfg.Version)
		s.cfg.JVMArgs, s.cfg.Installed, s.cfg.Pack = nil, true, nil
		if err := s.saveLocked(); err != nil {
			s.cfg.Pack = pack // still needed to try again
			return err
		}
		if pack != nil {
			s.m.Hooks.PackInstalled(s)
		}
		return nil
	}, done: func(err error) {
		if err != nil {
			s.state = StateFailed
		} else {
			s.state = StateStopped
		}
	}, after: func() { s.m.Hooks.Installed(s) }})
	if err == nil {
		s.state = StateInstalling
	}
	return err
}

func (s *Server) AcceptEULA() error {
	s.mu.Lock()
	err := s.lookLocked().Keeps()
	if err == nil {
		err = s.WriteEULA()
	}
	s.mu.Unlock()
	if err != nil {
		return err
	}
	s.RefreshFiles()
	s.m.Hub.Notify()
	return nil
}

func (s *Server) WriteEULA() error {
	path := filepath.Join(s.FilesDir(), "eula.txt")
	return system.WriteFileAtomic(path, []byte("#Accepted by the user in CraftWarden\neula=true\n"))
}

// may, if given, is asked just before the server is started, which can be
// minutes later when Java has to be downloaded.
func (s *Server) Start(may ...func() error) error {
	s.mu.Lock()
	stuck := s.stuck != "" && s.job == nil
	s.mu.Unlock()
	if err := s.m.Hooks.MayStart(s); err != nil {
		return err
	}
	undone := ""
	if stuck {
		// What was in the way may be gone by now.
		if err := s.m.Hooks.Recover(s); err != nil {
			return apierr.Conflict("the server can't be started: " + err.Error())
		}
		s.mu.Lock()
		undone = s.message
		s.mu.Unlock()
	}
	if err := s.start(startOptions{}, may...); err != nil {
		return err
	}
	// Starting clears the message, and this one says where played files went.
	if undone != "" {
		s.mu.Lock()
		s.message = undone
		s.mu.Unlock()
		s.m.Hub.Notify()
	}
	return nil
}

// StartNow is how an update starts the server it holds.
func (s *Server) StartNow() error { return s.start(startOptions{forUpdate: true}) }

type startOptions struct {
	forUpdate bool
	comeback  *comeback // what this start was planned as, if it was
}

func (s *Server) start(o startOptions, may ...func() error) error {
	defer s.m.Hub.Notify()
	s.RefreshFiles()

	s.mu.Lock()
	if o.comeback != nil && s.comeback != o.comeback {
		defer s.mu.Unlock()
		return errTakenOver
	}
	if s.stuck != "" {
		defer s.mu.Unlock()
		return apierr.Conflict(s.stuck)
	}
	if s.moving {
		defer s.mu.Unlock()
		return ErrMoving
	}
	if !o.forUpdate && s.job != nil && s.job.Kind == JobUpdate && Stopped(s.state) {
		defer s.mu.Unlock()
		return apierr.Conflict("the server is being updated; it can be started when that is done")
	}
	if s.state != StateStopped && s.state != StateCrashed {
		defer s.mu.Unlock()
		return apierr.Conflict("the server can't be started while it is " + s.state)
	}
	// Starting would change the files under a copy of them, or under a swap.
	if s.job != nil && (s.job.Kind == JobBackup || s.job.Kind == JobRestore) {
		defer s.mu.Unlock()
		return apierr.Conflict("the server is busy (" + s.job.Step + "); start it when that is done")
	}
	if s.job != nil && s.job.Kind == JobReplace {
		defer s.mu.Unlock()
		return apierr.Conflict("wait until the update is done")
	}
	if !s.eula {
		defer s.mu.Unlock()
		return apierr.Conflict("accept the Minecraft EULA first")
	}
	prev, prevMsg := s.state, s.message
	s.state, s.message, s.restart = StateStarting, "", false
	s.dropComebackLocked()
	s.forUpdate, s.cameBack = o.forUpdate, o.comeback != nil
	if !s.cameBack {
		s.crashes = 0
	}
	cfg := s.cfg
	s.mu.Unlock()

	err := s.launch(cfg, may...)
	if err != nil {
		// Nothing of ours is running, but something else may be.
		unused := s.CheckUnused() == nil
		s.mu.Lock()
		if s.cmd == nil && unused {
			err = errors.Join(err, s.settleSettingsLocked())
		}
		s.state, s.message = prev, prevMsg
		s.mu.Unlock()
	}
	return err
}

func (s *Server) launch(cfg Config, may ...func() error) error {
	if err := s.CheckUnused(); err != nil {
		return err
	}
	// Left over if CraftWarden was killed. The port may be among them.
	s.mu.Lock()
	err := s.settleSettingsLocked()
	s.mu.Unlock()
	if err != nil {
		return err
	}
	s.RefreshFiles()
	s.mu.Lock()
	port := s.port
	s.mu.Unlock()
	run := s.m.Installer.Program(cfg.Kind)
	// Closed to anyone who may not join before anything runs.
	port, env, err := s.m.Hooks.Login(s, cfg, port)
	if err != nil {
		return err
	}
	// Minecraft's own message for a taken port is buried in a stack trace.
	props, err := run.ReadSettings(s.PropsPath())
	if err != nil {
		return err
	}
	if err := run.PortFree(props, port); err != nil {
		return err
	}
	if err := s.m.Hooks.BeforeStart(s, cfg); err != nil {
		return err
	}
	cmd, err := run.Command(platform.Start{
		Dir:     s.FilesDir(),
		Java:    func() (string, error) { return s.m.FindJava(cfg.JavaMajor) },
		Args:    cfg.LaunchArgs(),
		Bedrock: s.m.BedrockBinary,
	})
	if err != nil {
		return err
	}
	s.mu.Lock()
	err = s.prepareManagementLocked()
	s.mu.Unlock()
	if err != nil {
		return err
	}
	cmd.Dir = s.FilesDir()
	if env != nil {
		cmd.Env = env
	}
	system.Detach(cmd)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	cmd.Stderr = cmd.Stdout
	if err := auth.StillMay(may); err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		what := "Java"
		if !run.Java() {
			what = "the server"
		}
		return fmt.Errorf("could not start %s: %w", what, err)
	}

	s.mu.Lock()
	s.cmd, s.input, s.exited = cmd, make(chan string, inputQueue), make(chan struct{})
	s.run++
	go feed(stdin, s.input, s.exited)
	s.startedAt, s.players, s.needsRestart, s.shuttingDown = time.Now(), nil, false, false
	s.readyAt, s.failed = time.Time{}, false
	s.lastTime, s.lastCPU, s.cpu, s.rssMB = time.Time{}, 0, 0, 0
	s.limitMB = cfg.MemoryMB
	s.restartLoadLocked()
	s.mu.Unlock()
	s.noteProcess(cmd.Process.Pid)
	go s.watch(cmd, stdout)
	return nil
}

// feed writes queued lines to the process. A write blocks for as long as
// Minecraft is not reading, so it must happen away from the server's lock.
func feed(stdin io.Writer, input <-chan string, exited <-chan struct{}) {
	for {
		select {
		case line := <-input:
			if _, err := io.WriteString(stdin, line); err != nil {
				return
			}
		case <-exited:
			return
		}
	}
}

// sendLocked queues a line without ever waiting. keep is how many places to
// leave free.
func (s *Server) sendLocked(line string, keep int) bool {
	if len(s.input) >= cap(s.input)-keep {
		return false
	}
	select {
	case s.input <- line:
		return true
	default:
		return false
	}
}

// watch follows the process output until it exits.
func (s *Server) watch(cmd *exec.Cmd, out io.Reader) {
	r := bufio.NewReader(out)
	for {
		line, err := r.ReadString('\n')
		if line = strings.TrimRight(line, "\r\n"); line != "" {
			s.handleLine(line)
		}
		if err != nil {
			break
		}
	}
	err := cmd.Wait()
	s.forgetProcess()

	s.mu.Lock()
	asked := s.state == StateStopping
	again := s.restart
	s.cmd, s.input, s.answers, s.players, s.restart = nil, nil, nil, nil, false
	s.cpu, s.rssMB, s.needsRestart = 0, 0, false
	// Minecraft ends without an exit code after most of its own errors.
	if !asked && (err != nil || s.failed) {
		how := ""
		if err != nil {
			how = fmt.Sprintf(" (%v)", err)
		}
		s.state = StateCrashed
		s.message = "The server stopped unexpectedly" + how + ". The last console lines usually say why."
		s.afterCrashLocked()
	} else {
		s.state, s.message = StateStopped, ""
	}
	exited := s.exited
	s.mgmtPort, s.mgmtSecret = 0, ""
	unsettled := s.settleSettingsLocked()
	ended, id := pluginkit.Event{Type: EventStop, Message: "The server stopped."}, s.cfg.ID
	if s.state == StateCrashed {
		ended = pluginkit.Event{Type: EventCrash, Message: s.message}
	}
	s.mu.Unlock()
	if unsettled != nil {
		s.AddLine("[CraftWarden] Could not finish server.properties: " + unsettled.Error())
	}
	s.m.Hooks.Events(id, ended)
	s.RefreshFiles()
	close(exited)
	s.m.Hub.Notify()

	if again {
		s.startAfterStop()
	}
}

func (s *Server) handleLine(line string) {
	line = ColourRE.ReplaceAllString(line, "")
	s.mu.Lock()
	if s.redact != "" {
		line = strings.ReplaceAll(line, s.redact, "(secret)")
	}
	if s.answers != nil {
		taken, done := s.answers(line)
		if done {
			s.answers = nil
		}
		if taken {
			s.mu.Unlock()
			return
		}
	}
	if s.listener != nil {
		s.listener(line)
	}
	words := s.programLocked().Console()
	if s.state == StateStarting && s.mgmtSecret != "" && s.mgmtPort == 0 {
		if m := managementRE.FindStringSubmatch(line); m != nil {
			s.mgmtPort, _ = strconv.Atoi(m[1])
		}
	}
	s.noteLineLocked(line)
	events := []pluginkit.Event{{Type: EventConsole, Line: line}}
	if s.programLocked().Java() {
		if e, ok := lineEvent(line, s.players); ok {
			events = append(events, e)
		}
	}
	if words.Stopping.MatchString(line) {
		s.shuttingDown = true
	}
	if words.Failed != nil && words.Failed.MatchString(line) {
		s.failed = true
	}
	if s.state == StateStarting && words.Ready.MatchString(line) {
		s.state, s.readyAt = StateRunning, time.Now()
		events = append(events, pluginkit.Event{Type: EventStart, Message: "The server is running."})
	} else if m := words.Joined.FindStringSubmatch(line); m != nil {
		events = append(events, pluginkit.Event{Type: EventJoin, Player: m[1]})
		if !slices.Contains(s.players, m[1]) {
			s.players = append(s.players, m[1])
			s.load.MostPlayers = max(s.load.MostPlayers, len(s.players))
		}
	} else if m := words.Left.FindStringSubmatch(line); m != nil {
		events = append(events, pluginkit.Event{Type: EventLeave, Player: m[1]})
		s.players = slices.DeleteFunc(s.players, func(p string) bool { return p == m[1] })
	}
	id := s.cfg.ID
	s.mu.Unlock()
	s.AddLine(line)
	s.m.Hooks.Events(id, events...)
}

// Stop asks Minecraft to save and exit. One that is down and about to be
// started again stays down.
func (s *Server) Stop(restart bool) error {
	defer s.m.Hub.Notify()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.comeback != nil && !restart {
		s.dropComebackLocked()
		return nil
	}
	if s.cmd == nil || s.state == StateStopping {
		return apierr.Conflict("the server is not running")
	}
	if restart && s.job != nil && s.job.Kind == JobUpdate {
		return apierr.Conflict("the server is being updated; restart it when that is done")
	}
	// Stopping a version that is still on trial gives the update up.
	if s.trial {
		s.cancelLocked()
		return nil
	}
	if restart && s.job != nil && s.job.Kind == JobBackup {
		return apierr.Conflict("the server is being backed up; restart it when that is done")
	}
	// Commands leave one place free, so there is room to ask for a stop.
	if !s.sendLocked(s.programLocked().StopCommand()+"\n", 0) {
		return apierr.Conflict("the server is not accepting commands; force stop it")
	}
	s.state, s.restart = StateStopping, restart
	return nil
}

// Kill ends the process at once. Anything unsaved is lost.
func (s *Server) Kill() error {
	defer s.m.Hub.Notify()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cmd == nil {
		return apierr.Conflict("the server is not running")
	}
	if s.trial {
		s.cancelLocked()
		return nil
	}
	s.state, s.restart = StateStopping, false
	return s.cmd.Process.Kill()
}

func (s *Server) cancelLocked() {
	if s.giveUp != nil {
		s.giveUp()
		s.giveUp = nil
	}
}

// SentCommand is a command as the server is given it, and as it is logged.
func SentCommand(text string) string { return strings.TrimPrefix(strings.TrimSpace(text), "/") }

func (s *Server) Command(text string) error {
	text = SentCommand(text)
	if text == "" || strings.ContainsAny(text, "\r\n") {
		return apierr.Invalid("enter a single command")
	}
	if text == "stop" {
		return s.Stop(false)
	}
	if len(text) > maxCommand {
		return apierr.Invalid(fmt.Sprintf("the command is too long; the limit is %d characters", maxCommand))
	}
	s.mu.Lock()
	if s.cmd == nil {
		s.mu.Unlock()
		return apierr.Conflict("the server is not running")
	}
	saving := changesSaving(text) || !s.programLocked().Java() && bedrockSaveRE.MatchString(text)
	if s.job != nil && s.job.Kind == JobBackup && saving {
		s.mu.Unlock()
		return apierr.Conflict("saving can't be changed during a backup; try again when it is done")
	}
	sent := s.sendLocked(text+"\n", 1)
	s.mu.Unlock()
	if !sent {
		return apierr.Conflict("the server is not reading commands; stop it, or wait")
	}
	s.AddLine("> " + text)
	return nil
}

// Update changes the panel's own settings for this server.
func (s *Server) Update(name string, memoryMB int) error {
	name, err := CleanName(name)
	if err != nil {
		return err
	}
	// A server without Java has no memory limit to set.
	if !s.program().Java() {
		memoryMB = 0
	} else if err := CheckMemory(memoryMB); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.lookLocked().Keeps(); err != nil {
		return err
	}
	old := s.cfg
	s.cfg.Name, s.cfg.MemoryMB = name, memoryMB
	if err := s.saveLocked(); err != nil {
		s.cfg = old
		return err
	}
	if s.cmd != nil && old.MemoryMB != memoryMB {
		s.needsRestart = true
	}
	s.m.Hub.Notify()
	return nil
}

// Properties is server.properties, with what was saved while the server ran and
// is not in the file yet.
func (s *Server) Properties() ([]platform.Property, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	props, err := s.programLocked().ReadSettings(s.PropsPath())
	if err != nil {
		return nil, err
	}
	// While it runs, the file holds CraftWarden's management settings; show the
	// owner's own.
	for _, p := range s.cfg.Unwritten() {
		props = platform.SetProp(props, p.Key, p.Value)
	}
	// Secrets are never sent back.
	return slices.DeleteFunc(props, func(p platform.Property) bool { return p.Key == managementSecret }), nil
}

// SetProperties updates the given keys and leaves the others alone.
func (s *Server) SetProperties(changes []platform.Property) error {
	_, err := s.SaveProperties(changes)
	return err
}

// SaveProperties is SetProperties, saying too what happened on a running
// server: what is in effect already and what needs a restart.
func (s *Server) SaveProperties(changes []platform.Property) (SettingsResult, error) {
	res := SettingsResult{Applied: []string{}, Restart: []string{}}
	for _, c := range changes {
		if c.Key == "" {
			return res, apierr.Invalid("a setting has no name")
		}
		if c.Key == "server-port" {
			if _, err := platform.ParsePort(c.Value); err != nil {
				return res, apierr.Invalid(err.Error())
			}
		}
	}
	if err := s.writeChanges(changes); err != nil {
		return res, err
	}
	// Remembered before anything makes Minecraft rewrite the file, in case
	// CraftWarden dies in between.
	s.mu.Lock()
	err := s.keepPendingLocked(changes, nil)
	s.mu.Unlock()
	if err != nil {
		return res, err
	}
	applied, saved := s.applyLive(changes)
	s.mu.Lock()
	err = s.keepPendingLocked(changes, saved)
	if distances(changes) {
		s.restartLoadLocked()
	}
	if s.cmd != nil {
		for _, c := range changes {
			if applied[c.Key] {
				res.Applied = append(res.Applied, c.Key)
			} else {
				res.Restart = append(res.Restart, c.Key)
			}
		}
		s.needsRestart = s.needsRestart || len(res.Restart) > 0
	}
	s.mu.Unlock()
	s.RefreshFiles()
	s.m.Hub.Notify()
	return res, err
}

// writeChanges holds the lock so a restore can't swap the files in between.
func (s *Server) writeChanges(changes []platform.Property) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cfg.Link != nil && slices.ContainsFunc(changes, func(c platform.Property) bool { return slices.Contains(lockedProperties, c.Key) }) {
		return apierr.Conflict("the port, address and account checking are set by the server's network; change them on its Networks page")
	}
	if err := s.lookLocked().Keeps(); err != nil {
		return err
	}
	return s.programLocked().ChangeSettings(s.PropsPath(), changes)
}

// sample updates CPU and memory figures; it reports whether it did.
func (s *Server) sample() bool {
	s.mu.Lock()
	cmd := s.cmd
	s.mu.Unlock()
	if cmd == nil {
		return false
	}
	// Without the lock: on macOS this runs another program.
	used, rss, ok := system.ProcessUsage(cmd.Process.Pid)
	if !ok {
		return false
	}
	now := time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cmd != cmd {
		return false // it stopped or restarted meanwhile
	}
	if !s.lastTime.IsZero() {
		s.notePlayLocked(now.Sub(s.lastTime))
		// 100% means one full core.
		s.cpu = 100 * float64(used-s.lastCPU) / float64(now.Sub(s.lastTime))
	}
	s.lastCPU, s.lastTime, s.rssMB = used, now, rss>>20
	return true
}

func (s *Server) programLocked() platform.Program { return s.m.Installer.Program(s.cfg.Kind) }

func (s *Server) program() platform.Program {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.programLocked()
}

// Root opens the server's files. Through it, a link that leads outside is
// refused.
func (s *Server) Root() (*os.Root, error) { return os.OpenRoot(s.FilesDir()) }

// lockedProperties are the settings in server.properties that a linked world's
// network decides.
var lockedProperties = []string{"online-mode", "server-ip", "server-port"}

// WorldLink is kept in a linked world's panel.json.
type WorldLink struct {
	Port   int           `json:"port"`   // where the proxy reaches it
	Before LoginSettings `json:"before"` // to put back when it leaves
}

// KindProxy is the kind of a network's proxy, which runs like a server but is
// no server type a person can choose.
const KindProxy = "velocity"

type LoginSettings struct {
	Port int    `json:"port"`
	IP   string `json:"ip"`
}

// PackChoice says which pack a new server is made from.
type PackChoice struct {
	ProjectID string `json:"projectId"`
	VersionID string `json:"versionId"`
	UploadID  string `json:"uploadId"`
	Source    string `json:"source"`
}

// PackRef is what a server is being set up from.
type PackRef struct {
	ProjectID string `json:"projectId,omitempty"` // both empty for an uploaded pack
	VersionID string `json:"versionId,omitempty"`
	Source    string `json:"source,omitempty"` // empty means Modrinth
}
