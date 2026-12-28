package server

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"craftwarden/internal/apierr"
	"craftwarden/internal/platform"
	"craftwarden/internal/system"
)

// StopTimeout is how long a server gets to stop when a job asks it to.
const stopTimeout = 5 * time.Minute

// hub wakes listeners when anything changes. Listeners then read the current
// state themselves, so a slow browser can never hold up a server.
type hub struct {
	mu   sync.Mutex
	subs map[chan struct{}]struct{}
}

func (h *hub) Subscribe() (<-chan struct{}, func()) {
	ch := make(chan struct{}, 1)
	h.mu.Lock()
	h.subs[ch] = struct{}{}
	h.mu.Unlock()
	return ch, func() {
		h.mu.Lock()
		delete(h.subs, ch)
		h.mu.Unlock()
	}
}

func (h *hub) Notify() {
	h.mu.Lock()
	defer h.mu.Unlock()
	for ch := range h.subs {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

// Manager owns every server.
type Manager struct {
	DataDir   string
	Installer *platform.Installer
	Hub       hub
	FindJava  func(major int) (string, error) // replaced in tests
	// BedrockBinary finds the Bedrock program in a server's folder. Tests
	// replace it, and what the disk says.
	BedrockBinary func(dir string) (string, error)
	DiskSpace     func(dir string) (free, total int64, ok bool)

	// ctx ends when the panel shuts down, which cancels any setup under way.
	Ctx    context.Context
	cancel context.CancelFunc

	StopTimeout time.Duration // for a server that a job asked to stop

	comebackDelays []time.Duration // replaced in tests

	Hooks Hooks // set before Load
	// Record notes what was done without anyone asking. Set before Load.
	Record func(server, action, detail string)

	mu      sync.Mutex
	servers map[string]*Server

	sizes sizes
}

// Note records something the panel did by itself.
func (m *Manager) Note(server, action, detail string) {
	if m.Record != nil {
		m.Record(server, action, detail)
	}
}

// NewManager prepares the list of servers. Nothing is read from DataDir before
// Load, so that the features can be connected first.
func NewManager(dataDir string) (*Manager, error) {
	dataDir, err := filepath.Abs(dataDir)
	if err != nil {
		return nil, err
	}
	m := &Manager{
		DataDir:     dataDir,
		Installer:   platform.New(dataDir),
		Hub:         hub{subs: map[chan struct{}]struct{}{}},
		servers:     map[string]*Server{},
		DiskSpace:   system.DiskSpace,
		StopTimeout: stopTimeout,

		comebackDelays: comebackDelays,
		Hooks:          NoHooks(),
	}
	m.Ctx, m.cancel = context.WithCancel(context.Background())
	m.BedrockBinary = func(dir string) (string, error) {
		program := filepath.Join(dir, m.Installer.BinaryName())
		if _, err := os.Stat(program); err != nil {
			return "", apierr.Conflict("this computer's Bedrock program is missing from the server's files")
		}
		return program, nil
	}
	m.FindJava = func(major int) (string, error) {
		return m.Installer.Java(context.Background(), major, func(string, int) {})
	}
	return m, nil
}

// Load reads the servers in the data folder. What an earlier panel left halfway
// is finished or undone first.
func (m *Manager) Load() error {
	if err := os.MkdirAll(m.ServersDir(), 0o700); err != nil {
		return err
	}
	// Uploads are only kept while the panel runs.
	if err := os.RemoveAll(m.UploadsDir()); err != nil {
		log.Print(err)
	}
	entries, err := os.ReadDir(m.ServersDir())
	if err != nil {
		return err
	}
	for _, e := range entries {
		dir := filepath.Join(m.ServersDir(), e.Name())
		var cfg Config
		if e.IsDir() && removeHalfMade(dir) {
			continue
		}
		if e.IsDir() {
			if err := m.recoverRestore(dir); err != nil {
				log.Printf("%s: a restore was interrupted and could not be finished: %v", dir, err)
			}
		}
		// An update that was under way is undone before panel.json is read.
		s := &Server{m: m, Dir: dir, state: StateStopped}
		if e.IsDir() {
			if err := m.Hooks.Recover(s); err != nil {
				log.Printf("%s: %v", dir, s.stuck)
			}
		}
		b, err := os.ReadFile(filepath.Join(dir, "panel.json"))
		if err == nil {
			err = json.Unmarshal(b, &cfg)
		}
		if err != nil || cfg.ID != e.Name() {
			log.Printf("skipping %s: not a readable server folder (%v)", dir, err)
			continue
		}
		cfg.Kind = cmp.Or(cfg.Kind, platform.KindVanilla)
		s.cfg, s.created = cfg, cfg.Created
		m.Hooks.Loading(s)
		m.Hooks.Saved(cfg.ID, cfg)
		if !cfg.Installed {
			s.state, s.message = StateFailed, "Setup was interrupted."
		} else if cfg.WantsGeyser {
			s.cfg.WantsGeyser = false
			s.message = "Adding Geyser and Floodgate was interrupted. To try again, turn on Bedrock players under General."
			if err := s.saveLocked(); err != nil {
				log.Printf("%s: %v", dir, err)
			}
		}
		// A Minecraft left running would write over this; start does it later.
		if s.stuck == "" && s.CheckUnused() == nil {
			if err := s.settleSettingsLocked(); err != nil {
				log.Printf("%s: %v", dir, err)
			}
		}
		s.RefreshFiles()
		m.servers[cfg.ID] = s
	}
	go m.sampleLoop()
	return nil
}

// makingFile is in a server's folder until panel.json is, which is written last.
const makingFile = "making"

// unmake deletes the folder of a server that isn't whole. The mark goes last, so
// that the next start can finish this.
func (s *Server) unmake() error {
	if err := os.RemoveAll(s.FilesDir()); err != nil {
		return err
	}
	return os.RemoveAll(s.Dir)
}

// removeHalfMade deletes the folder of a server that the panel was making when
// it stopped. Nobody has seen that server. One with a panel.json is whole.
func removeHalfMade(dir string) bool {
	if os.Remove(dir) == nil {
		return true // it was empty: not even the mark was there yet
	}
	making := filepath.Join(dir, makingFile)
	if _, err := os.Lstat(making); err != nil {
		return false
	}
	_, err := os.Lstat(filepath.Join(dir, "panel.json"))
	half := errors.Is(err, fs.ErrNotExist)
	if half {
		err = (&Server{Dir: dir}).unmake()
	} else if err == nil {
		err = os.Remove(making)
	}
	if err != nil {
		log.Print(err)
	}
	return half
}

func (m *Manager) ServersDir() string { return filepath.Join(m.DataDir, "servers") }

// UploadLifetime is how long an upload is kept that nothing is done with.
const UploadLifetime = time.Hour

// UploadsDir is for what arrives before it has a place. Load empties it.
func (m *Manager) UploadsDir() string { return filepath.Join(m.DataDir, "uploads") }

func (m *Manager) sampleLoop() {
	for range time.Tick(2 * time.Second) {
		changed := false
		for _, s := range append(m.All(), m.Hooks.Others()...) {
			changed = s.sample() || changed
		}
		if changed {
			m.Hub.Notify()
		}
	}
}

// All is every server, oldest first. It waits for none of them: it is asked
// with other locks held.
func (m *Manager) All() []*Server {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.SortedFunc(maps.Values(m.servers), func(a, b *Server) int {
		return cmp.Or(a.created.Compare(b.created), strings.Compare(a.ID(), b.ID()))
	})
}

func (m *Manager) Views() []View {
	views := []View{}
	for _, s := range m.All() {
		views = append(views, s.View())
	}
	return views
}

func (m *Manager) Get(id string) *Server {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.servers[id]
}

func CleanName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" || utf8.RuneCountInString(name) > 40 {
		return "", apierr.Invalid("the name must be 1 to 40 characters")
	}
	return name, nil
}

func CheckMemory(mb int) error {
	if mb < 512 {
		return apierr.Invalid("give the server at least 512 MB of memory")
	}
	if total := system.TotalMemoryMB(); total > 0 && mb > total {
		return apierr.Invalid(fmt.Sprintf("this computer only has %d MB of memory", total))
	}
	return nil
}

// Create makes a server of the given kind, vanilla if none is named, and begins
// installing it.
func (m *Manager) Create(ctx context.Context, name, kind, version string, memoryMB int) (View, error) {
	return m.CreateFor(ctx, Config{Name: name, Kind: kind, Version: version, MemoryMB: memoryMB}, nil)
}

// TakesGeyser reports whether Geyser can run on a type of server.
func TakesGeyser(kind string) bool {
	return kind == platform.KindPaper || kind == platform.KindFabric || kind == platform.KindNeoForge
}

// CreateFor checks what was asked for and adds the server.
func (m *Manager) CreateFor(ctx context.Context, cfg Config, prepare func(*Server) error) (View, error) {
	name, kind, version, memoryMB := cfg.Name, cfg.Kind, cfg.Version, cfg.MemoryMB
	name, err := CleanName(name)
	if err != nil {
		return View{}, err
	}
	kind = cmp.Or(kind, platform.KindVanilla)
	from, err := m.Installer.Platform(kind)
	if err != nil {
		return View{}, err
	}
	run := m.Installer.Program(kind)
	if !run.Java() {
		memoryMB = 0
	} else if err := CheckMemory(memoryMB); err != nil {
		return View{}, err
	}
	versions, err := from.Versions(ctx)
	if err != nil {
		return View{}, err
	}
	if !slices.Contains(versions, version) {
		return View{}, apierr.Invalid("choose a Minecraft version from the list for " + from.Info().Name)
	}

	cfg.Name, cfg.Kind, cfg.MemoryMB = name, kind, memoryMB
	return m.Add(cfg, prepare)
}

// Add saves a new server, whose settings have been checked, and begins
// installing it. prepare, if given, puts what the install needs in its folder.
func (m *Manager) Add(cfg Config, prepare func(*Server) error) (View, error) {
	raw := make([]byte, 6)
	rand.Read(raw)
	id := hex.EncodeToString(raw)
	cfg.ID, cfg.Created = id, time.Now().UTC()
	s := &Server{m: m, Dir: filepath.Join(m.ServersDir(), id), created: cfg.Created, cfg: cfg}
	made := false
	defer func() {
		if made {
			return
		}
		if err := s.unmake(); err != nil {
			log.Print(err)
		}
	}()
	if err := os.MkdirAll(s.Dir, 0o700); err != nil {
		return View{}, err
	}
	making := filepath.Join(s.Dir, makingFile)
	if err := os.WriteFile(making, nil, 0o600); err != nil {
		return View{}, err
	}
	if err := os.Mkdir(s.FilesDir(), 0o700); err != nil {
		return View{}, err
	}
	if prepare != nil {
		if err := prepare(s); err != nil {
			return View{}, err
		}
	}

	run := m.Installer.Program(cfg.Kind)
	// Only a server brought from elsewhere has settings already. They stay, and
	// so does its port if no other server has it.
	have, err := run.ReadSettings(s.PropsPath())
	if err != nil {
		return View{}, err
	}
	m.mu.Lock()
	port := run.DefaultPort()
	if own, err := platform.ParsePort(platform.GetProp(have, "server-port", "")); err == nil {
		port = own
	}
	for used := m.portsLocked(); used[port]; port++ {
		if port >= 65535 {
			port = 1024
		}
	}
	// Minecraft adds the rest of its settings the first time it starts.
	first := []platform.Property{
		{Key: "motd", Value: cfg.Name}, {Key: "server-port", Value: strconv.Itoa(port)}, {Key: "max-players", Value: "20"},
		{Key: "gamemode", Value: "survival"}, {Key: "difficulty", Value: "normal"}, {Key: "level-seed", Value: ""},
	}
	if !run.Java() {
		// The rest comes from the file Mojang ships. A semicolon breaks its
		// list of servers on the local network.
		shown := strings.Map(func(r rune) rune {
			if r == ';' || unicode.IsControl(r) {
				return ' '
			}
			return r
		}, cfg.Name)
		first = []platform.Property{{Key: "server-name", Value: shown}, {Key: "server-port", Value: strconv.Itoa(port)}}
	}
	first = slices.DeleteFunc(first, func(p platform.Property) bool {
		return p.Key != "server-port" && slices.ContainsFunc(have, func(h platform.Property) bool { return h.Key == p.Key })
	})
	err = run.ChangeSettings(s.PropsPath(), first)
	if err == nil {
		err = s.saveLocked()
	}
	if err != nil {
		m.mu.Unlock()
		return View{}, err
	}
	made = true
	if err := os.Remove(making); err != nil {
		log.Print(err) // panel.json says it is whole; the next start deletes this
	}
	s.RefreshFiles()
	m.servers[id] = s
	m.mu.Unlock()

	s.mu.Lock()
	err = s.startInstallLocked()
	s.mu.Unlock()
	if err != nil {
		return View{}, err
	}
	m.Hub.Notify()
	return s.View(), nil
}

// portsLocked is every port a server has: its own and, with Geyser, the one
// for Bedrock players.
func (m *Manager) portsLocked() map[int]bool { return m.portsBesides(nil) }

// portsBesides leaves out the given server's Geyser port, so that choosing one
// for it can keep the one it has.
func (m *Manager) portsBesides(choosing *Server) map[int]bool {
	used := map[int]bool{}
	for _, s := range m.servers {
		s.mu.Lock()
		used[s.port] = true
		if s.cfg.Link != nil {
			used[s.cfg.Link.Before.Port] = true
		}
		if s != choosing {
			used[s.cfg.BedrockPort] = true
		}
		s.mu.Unlock()
	}
	for _, port := range m.Hooks.Ports() {
		used[port] = true
	}
	return used
}

// Beside is something that runs like a server in a folder of its own, but isn't
// in the list, such as a network's proxy.
func (m *Manager) Beside(dir string, cfg Config) *Server {
	return &Server{m: m, Dir: dir, state: StateStopped, cfg: cfg}
}

// PortsInUse is every port the servers and networks have.
func (m *Manager) PortsInUse() map[int]bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.portsLocked()
}

// HoldPorts calls fn with every port in use but the given server's own for
// Bedrock players. No server is added until it is done, so fn can take a port.
// fn may hold the server; it must not ask the manager for one.
func (m *Manager) HoldPorts(choosing *Server, fn func(taken map[int]bool) error) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return fn(m.portsBesides(choosing))
}

func (s *Server) installing() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.job != nil && s.job.Kind == jobInstall
}

// Delete moves the server to data/trash, so a mistake can be undone by hand.
func (m *Manager) Delete(id string) error {
	return m.Hooks.Delete(id, func() error { return m.delete(id) })
}

func (m *Manager) delete(id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := m.servers[id]
	if s == nil {
		return apierr.New(404, "server not found")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	switch s.state {
	case StateStopped, StateCrashed, StateFailed:
	default:
		return apierr.Conflict("stop the server before deleting it")
	}
	if s.job != nil {
		return apierr.Conflict("wait until " + s.job.Step + " is done before deleting the server")
	}
	if err := s.CheckUnused(); err != nil {
		return err
	}
	trash := filepath.Join(m.DataDir, "trash")
	if err := os.MkdirAll(trash, 0o700); err != nil {
		return err
	}
	if err := os.Rename(s.Dir, filepath.Join(trash, time.Now().Format("20060102-150405-")+id)); err != nil {
		return err
	}
	s.state = "deleted" // refuses any request that already held this server
	delete(m.servers, id)
	m.Hub.Notify()
	return nil
}

func (s *Server) updating() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.job != nil && s.job.Kind == JobUpdate
}

// StopAll saves and stops everything, killing only what outlasts the deadline.
func (m *Manager) StopAll(deadline time.Time) {
	// An installer runs apart from the panel, so it has to be ended here.
	m.cancel()
	for _, s := range m.All() {
		// An update gives up and puts the old files back.
		for (s.installing() || s.updating()) && time.Now().Before(deadline) {
			time.Sleep(20 * time.Millisecond)
		}
	}
	for _, s := range m.All() {
		_ = s.Stop(false)
	}
	for _, s := range m.All() {
		s.mu.Lock()
		running, exited := s.cmd != nil, s.exited
		s.restart = false
		s.mu.Unlock()
		if !running {
			continue
		}
		select {
		case <-exited:
		case <-time.After(time.Until(deadline)):
			log.Printf("%s did not stop in time; forcing it", s.cfg.Name)
			_ = s.Kill()
			<-exited
		}
	}
}
