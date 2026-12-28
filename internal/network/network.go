package network

// Networks of several worlds. Every server is a network of one world until
// another joins it. panel.json says which network each world is in, and nothing
// else does. data/networks/<id>/ holds what belongs to the network: its
// settings, its forwarding secret, the proxy's folder and its plugins'
// settings.

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"

	"craftwarden/internal/apierr"
	"craftwarden/internal/backup"
	"craftwarden/internal/content"
	"craftwarden/internal/extension"
	"craftwarden/internal/modpack"
	"craftwarden/internal/platform"
	"craftwarden/internal/server"
	"craftwarden/internal/system"
	"craftwarden/internal/update"
	"craftwarden/internal/world"
)

// Networks are the networks of several worlds, and what runs them.
type Networks struct {
	*server.Manager
	backups *backup.Backups
	mods    *content.Mods
	packs   *modpack.Packs
	updates *update.Updates
	plugins *extension.Host
	dev     *extension.Dev
	link    linker // how the worlds of a network are joined up

	// change is held while worlds join or leave, and while a server is
	// deleted.
	change sync.Mutex

	mu       sync.Mutex        // never held while taking another lock
	networks map[string]string // by server, where panel.json names one
	files    map[string]*netFile
	proxyOf  map[string]*server.Server
	jobs     map[string]*netJob
	messages map[string]string // why a network's last job failed

	moves moveTracker

	uploads *world.Uploads
}

// New also teaches the installer to run the proxy.
func New(m *server.Manager, backups *backup.Backups, mods *content.Mods, packs *modpack.Packs, updates *update.Updates, plugins *extension.Host, dev *extension.Dev, uploads *world.Uploads) *Networks {
	link := newVelocity(m.Installer, mods)
	m.Installer.Programs[server.KindProxy] = link.program()
	n := &Networks{Manager: m, link: link, backups: backups, mods: mods, packs: packs, updates: updates, plugins: plugins, dev: dev,
		networks: map[string]string{}, files: map[string]*netFile{}, proxyOf: map[string]*server.Server{},
		jobs: map[string]*netJob{}, messages: map[string]string{}, uploads: uploads}
	n.moves.init()
	return n
}

const (
	changeRecord = "change.json" // in data/networks while a world is moving

	proxyMemoryMB  = 512
	firstInnerPort = 30200 // where linked worlds listen, on this computer only
)

// netFile is network.json, which a network has while it has two worlds or more.
type netFile struct {
	Name   string                `json:"name"`
	Port   int                   `json:"port"`         // where players connect
	IP     string                `json:"ip,omitempty"` // the first world's server-ip; "" is every address
	Order  []string              `json:"order"`        // servers; players arrive in the first
	Worlds map[string]*worldMeta `json:"worlds"`
	Menu   menuSettings          `json:"menu"`
	MOTD   string                `json:"motd,omitempty"`  // in the server list, with § codes; "" is the name
	Proxy  *proxyRelease         `json:"proxy,omitempty"` // the one downloaded
	Made   bool                  `json:"made,omitempty"`  // made as a network, so it stays one with a single world
}

type worldMeta struct {
	Short string `json:"short"` // used in commands
	Title string `json:"title"`
	Icon  string `json:"icon"`
}

func (f *netFile) clone() *netFile {
	b, _ := json.Marshal(f)
	out := &netFile{}
	_ = json.Unmarshal(b, out)
	return out
}

// netJob is a start, stop or update of a whole network.
type netJob struct {
	kind, step string
	cancel     chan struct{}
	done       chan struct{}
}

// Ports are the public ports of networks.
func (n *Networks) Ports() (out []int) {
	n.mu.Lock()
	defer n.mu.Unlock()
	for _, f := range n.files {
		out = append(out, f.Port)
	}
	return out
}

func (m *Networks) networksDir() string     { return filepath.Join(m.DataDir, "networks") }
func (m *Networks) netDir(id string) string { return filepath.Join(m.networksDir(), id) }
func (m *Networks) NetPath(id string) string {
	return filepath.Join(m.netDir(id), backup.NetworkRecord)
}
func (m *Networks) secretPath(id string) string {
	return filepath.Join(m.netDir(id), "secret")
}

// NetworkID names the network a server is in. It takes none of the server's or
// the manager's locks, since it is asked while they are held.
func (m *Networks) NetworkID(server string) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return cmp.Or(m.networks[server], server)
}

// NoteNetwork keeps what NetworkID answers in step with panel.json.
func (m *Networks) NoteNetwork(server, network string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.networks[server] = network
}

func (m *Networks) netFile(id string) *netFile {
	m.mu.Lock()
	defer m.mu.Unlock()
	if f := m.files[id]; f != nil {
		return f.clone()
	}
	return nil
}

func (m *Networks) saveNetFile(id string, f *netFile) error {
	b, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(m.netDir(id), 0o700); err != nil {
		return err
	}
	if err := system.WriteFileAtomic(m.NetPath(id), b); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.files[id] = f.clone()
	return nil
}

// members are the worlds of a network, in its order.
func (m *Networks) members(id string) []*server.Server {
	var out []*server.Server
	for _, s := range m.All() {
		if m.Hooks.NetworkOf(s.ID()) == id {
			out = append(out, s)
		}
	}
	if f := m.netFile(id); f != nil {
		at := func(s *server.Server) int {
			if i := slices.Index(f.Order, s.ID()); i >= 0 {
				return i
			}
			return len(f.Order)
		}
		slices.SortStableFunc(out, func(a, b *server.Server) int { return at(a) - at(b) })
	}
	return out
}

func (m *Networks) secret(id string) (string, error) {
	b, err := os.ReadFile(m.secretPath(id))
	if err != nil {
		return "", errors.New("the network's secret can't be read")
	}
	secret := strings.TrimSpace(string(b))
	if len(secret) < 32 || strings.ContainsFunc(secret, func(r rune) bool { return !strings.ContainsRune("0123456789abcdef", r) }) {
		return "", errors.New("the network's secret is damaged; make a new one on the Networks page")
	}
	return secret, nil
}

func (m *Networks) newSecret(id string) error {
	if err := os.MkdirAll(m.netDir(id), 0o700); err != nil {
		return err
	}
	return system.WriteFileAtomic(m.secretPath(id), []byte(system.RandomHex(24)))
}

// --- Keeping a world closed to direct joins ---

// setLogin writes keys into server.properties, dropping every earlier line for
// them: Java takes the last of a repeated setting.
func setLogin(path string, set []platform.Property) error {
	props, err := platform.ReadProperties(path)
	if err != nil {
		return err
	}
	props = slices.DeleteFunc(props, func(p platform.Property) bool {
		return slices.ContainsFunc(set, func(s platform.Property) bool { return s.Key == p.Key })
	})
	want := append(props, set...)
	if err := platform.WriteProperties(path, want); err != nil {
		return err
	}
	// Read back: a world must never start open.
	got, err := platform.ReadProperties(path)
	if err != nil {
		return err
	}
	for _, s := range set {
		n := 0
		for _, p := range got {
			if p.Key == s.Key {
				if n++; p.Value != s.Value {
					n = -1000
				}
			}
		}
		if n != 1 {
			return errors.New("server.properties did not keep " + s.Key)
		}
	}
	return nil
}

func closedLogin(port int) []platform.Property {
	return []platform.Property{{Key: "online-mode", Value: "false"}, {Key: "server-ip", Value: "127.0.0.1"}, {Key: "server-port", Value: strconv.Itoa(port)}}
}

// PrepareLogin is run before every start of a server. For a linked world it
// writes and checks everything that keeps it closed, and fails the start if it
// can't. It returns the port the server will listen on, and its environment if
// it needs its own.
func (m *Networks) PrepareLogin(s *server.Server, cfg server.Config, port int) (int, []string, error) {
	if cfg.Kind == server.KindProxy {
		return port, nil, nil
	}
	network := m.Hooks.NetworkOf(s.ID())
	if cfg.Link == nil {
		s.Redact("")
		if err := removeMenu(s.FilesDir()); err != nil {
			return 0, nil, err
		}
		return port, nil, nil
	}
	refuse := func(err error) (int, []string, error) {
		return 0, nil, apierr.New(409, "the server was not started, because it could not be closed to direct joins: "+
			strings.ReplaceAll(err.Error(), m.DataDir, "data"))
	}
	f := m.netFile(network)
	if f == nil {
		return refuse(errors.New("its network's settings are missing"))
	}
	secret, err := m.secret(network)
	if err != nil {
		return refuse(err)
	}
	s.Redact(secret)
	// Closed first: if anything below fails, nothing has been opened.
	if err := setLogin(s.PropsPath(), closedLogin(cfg.Link.Port)); err != nil {
		return refuse(err)
	}
	env, err := m.link.guard(m.Ctx, s, secret)
	if err != nil {
		return refuse(err)
	}
	if err := writeMenu(s.FilesDir(), cfg.Version, f); err != nil {
		return refuse(err)
	}
	_ = s.Hold(func(h server.Held) error {
		h.SetPort(cfg.Link.Port)
		return nil
	})
	return cfg.Link.Port, env, nil
}

// OpenRestored fits files from a backup made while the server was linked to a
// server that is not: they get the login settings the server has now.
func (m *Networks) OpenRestored(s *server.Server, next, kind string, was *server.WorldLink) error {
	now, err := platform.ReadProperties(s.PropsPath())
	if err != nil {
		return err
	}
	set := []platform.Property{
		{Key: "online-mode", Value: "true"}, {Key: "server-ip", Value: platform.GetProp(now, "server-ip", was.Before.IP)},
		{Key: "server-port", Value: strconv.Itoa(s.Look().Port)},
	}
	// Forwarding off and accounts checked before the address is opened.
	if err := m.link.release(next, kind); err != nil {
		return err
	}
	if err := removeMenu(next); err != nil {
		return err
	}
	return setLogin(filepath.Join(next, "server.properties"), set)
}

// --- Joining and leaving ---

var shortName = regexp.MustCompile(`^[a-z0-9_-]{1,16}$`)

func shortFor(name string, taken map[string]*worldMeta) string {
	clean := strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '-', r == '_':
			return r
		case r == ' ':
			return '-'
		}
		return -1
	}, strings.ToLower(name))
	clean = strings.Trim(clean[:min(len(clean), 14)], "-_")
	clean = cmp.Or(clean, "world")
	used := func(s string) bool {
		for _, w := range taken {
			if w.Short == s {
				return true
			}
		}
		return false
	}
	out := clean
	for i := 2; used(out); i++ {
		out = clean + strconv.Itoa(i)
	}
	return out
}

// canBeWorld says why a server can't be linked as it is, or nil.
func (m *Networks) canBeWorld(s *server.Server, installing bool) error {
	cfg := s.Config()
	if err := m.link.canLink(cfg.Kind, cfg.Version); err != nil {
		return err
	}
	at := s.Look()
	state, job, stuck := at.State, at.Job, at.Stuck
	switch {
	case stuck != "":
		return apierr.Conflict(stuck)
	case installing && (state == server.StateInstalling || state == server.StateStopped):
		return nil
	case state != server.StateStopped && state != server.StateCrashed:
		return apierr.Conflict("stop " + cfg.Name + " first")
	case job != nil:
		return apierr.Conflict(cfg.Name + " is busy (" + job.Step + ")")
	}
	if cfg.Geyser {
		return apierr.Conflict("turn Bedrock players off in " + cfg.Name + "'s General tab; a network can't have Geyser yet")
	}
	if err := otherWayIn(s.FilesDir()); err != nil {
		return err
	}
	if err := s.CheckUnused(); err != nil {
		return err
	}
	// What was saved while the world ran goes into the file first, so it can't
	// land on top of what linking writes.
	if err := s.Hold(server.Held.Settle); err != nil {
		return err
	}
	if cfg.Link == nil {
		props, err := platform.ReadProperties(s.PropsPath())
		if err != nil {
			return err
		}
		online := "true"
		for _, p := range props {
			if p.Key == "online-mode" {
				online = p.Value
			}
		}
		if !strings.EqualFold(strings.TrimSpace(online), "true") {
			return apierr.Conflict(cfg.Name + " has account checking off (online-mode=false). Its players have different ids than a network gives them, so they would lose their items")
		}
	}
	return nil
}

// freeInnerPort chooses a port for a linked world.
func (m *Networks) freeInnerPort(taken map[int]bool) (int, error) {
	used := m.PortsInUse()
	for port := firstInnerPort; port < firstInnerPort+500; port++ {
		if used[port] || taken[port] {
			continue
		}
		if ln, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(port)); err == nil {
			ln.Close()
			taken[port] = true
			return port, nil
		}
	}
	return 0, apierr.Conflict("there is no free port left for another world")
}

// link puts a world behind the proxy, saving that in one write of panel.json.
func linkTo(s *server.Server, network string, inner int) error {
	return s.Hold(func(h server.Held) error {
		err := h.Change(func(cfg *server.Config) error {
			if cfg.Link == nil {
				props, err := platform.ReadProperties(s.PropsPath())
				if err != nil {
					return err
				}
				cfg.Link = &server.WorldLink{Port: inner, Before: server.LoginSettings{Port: h.Look().Port, IP: platform.GetProp(props, "server-ip", "")}}
			}
			cfg.NetworkID, cfg.GroupName = network, ""
			if network == s.ID() {
				cfg.NetworkID = ""
			}
			return nil
		})
		if err != nil {
			return err
		}
		h.SetPort(h.Look().Link.Port)
		return nil
	})
}

// unlinkTo opens a world again, on port, and moves it to network. Accounts are
// checked again before its address is opened, and a failure partway leaves
// panel.json saying it is linked, so its next start closes it again.
func (m *Networks) unlinkTo(s *server.Server, network string, port int, ip string) error {
	cfg := s.Config()
	if cfg.Link != nil {
		if err := setLogin(s.PropsPath(), []platform.Property{{Key: "online-mode", Value: "true"}}); err != nil {
			return err
		}
		if err := m.link.release(s.FilesDir(), cfg.Kind); err != nil {
			return err
		}
		if err := removeMenu(s.FilesDir()); err != nil {
			return err
		}
		// All three together, and read back, before the link is forgotten.
		if err := setLogin(s.PropsPath(), []platform.Property{{Key: "online-mode", Value: "true"},
			{Key: "server-ip", Value: cmp.Or(ip, cfg.Link.Before.IP)}, {Key: "server-port", Value: strconv.Itoa(port)}}); err != nil {
			return err
		}
	}
	err := s.Change(func(cfg *server.Config) error {
		cfg.Link, cfg.NetworkID, cfg.GroupName = nil, network, ""
		if network == s.ID() {
			cfg.NetworkID = ""
		}
		return nil
	})
	s.Redact("")
	s.RefreshFiles()
	return err
}

// freePortFor is the port a world gets back as it leaves: the one it had, or
// the next that no other server or network has.
func (m *Networks) freePortFor(s *server.Server, wanted int, network string) int {
	used := map[int]bool{}
	for _, other := range m.All() {
		if other == s {
			continue
		}
		at := other.Look()
		used[at.Port], used[at.BedrockPort] = true, true
		if at.Link != nil {
			used[at.Link.Before.Port] = true
		}
	}
	for _, p := range m.Ports() {
		used[p] = true
	}
	// Its own network's public port stays with the network.
	if f := m.netFile(network); f != nil {
		used[f.Port] = true
	}
	port := cmp.Or(wanted, 25565)
	for used[port] {
		port++
	}
	return port
}

// worldChange is kept while a world moves between networks, so that its
// plugins' settings follow it whatever stops the panel.
type worldChange struct {
	Server string   `json:"server"`
	From   string   `json:"from"`
	To     string   `json:"to"`
	Copy   []string `json:"copy"` // plugins whose settings go with it, or are copied to it
}

func (m *Networks) changePath() string { return filepath.Join(m.networksDir(), changeRecord) }

func (m *Networks) noteChange(c worldChange) error {
	b, err := json.Marshal(c)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(m.networksDir(), 0o700); err != nil {
		return err
	}
	return system.WriteFileAtomic(m.changePath(), b)
}

// finishChange copies the settings that go with a world, once it has moved.
func (m *Networks) finishChange(c worldChange) error {
	for _, id := range c.Copy {
		if !extension.PluginIDRE.MatchString(id) {
			continue
		}
		to := m.plugins.SettingsPath(c.To, id)
		if _, err := os.Stat(to); err == nil {
			continue // the network's own settings win
		}
		b, err := os.ReadFile(m.plugins.SettingsPath(c.From, id))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(to), 0o700); err != nil {
			return err
		}
		if err := system.WriteFileAtomic(to, b); err != nil {
			return err
		}
	}
	return nil
}

// RecoverNetworks settles what a stopped panel left half done. It runs before
// plugins load.
func (m *Networks) RecoverNetworks() {
	entries, err := os.ReadDir(m.networksDir())
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		log.Print(err)
	}
	for _, e := range entries {
		var f netFile
		if !e.IsDir() {
			continue
		}
		if err := extension.ReadJSONFile(m.NetPath(e.Name()), &f); err == nil {
			m.files[e.Name()] = &f
		} else if !errors.Is(err, fs.ErrNotExist) {
			log.Printf("%s: %v", m.NetPath(e.Name()), err)
		}
	}

	var c worldChange
	if err := extension.ReadJSONFile(m.changePath(), &c); err == nil {
		if m.Get(c.Server) != nil && m.Hooks.NetworkOf(c.Server) == c.To {
			if err := m.finishChange(c); err != nil {
				log.Printf("could not move plugin settings: %v", err)
			}
			m.trashEmptyNetwork(c.From)
		}
		os.Remove(m.changePath())
	}

	// A world is linked exactly when its network has others.
	for id, f := range m.files {
		worlds := m.members(id)
		if len(worlds) >= 2 {
			taken := map[int]bool{}
			for _, s := range worlds {
				if s.Config().Link != nil {
					continue
				}
				port, err := m.freeInnerPort(taken)
				if err == nil {
					err = linkTo(s, id, port)
				}
				if err != nil {
					log.Printf("%s: %v", s.ID(), err)
				}
			}
			continue
		}
		m.dissolve(id, f.Port, f.IP, f.keptName())
	}
	for _, s := range m.All() {
		if cfg := s.Config(); cfg.Link != nil && m.netFile(m.Hooks.NetworkOf(s.ID())) == nil {
			// Its network's settings are gone. It stays closed, and can't start.
			log.Printf("%s is linked to a network whose settings are missing", cfg.Name)
		} else if cfg.Link != nil {
			// Its logs may hold the secret from before the panel restarted.
			if secret, err := m.secret(m.Hooks.NetworkOf(s.ID())); err != nil {
				log.Printf("%s: %v", cfg.Name, err)
			} else {
				s.Redact(secret)
			}
		}
	}
}

// keptName is what the network's last world keeps, if it was made as one.
func (f *netFile) keptName() string {
	if f.Made {
		return f.Name
	}
	return ""
}

// dissolve ends a network that is down to one world: no proxy, and that world
// gets the public port, the network's address and account checking back. Its
// worlds are claimed by the caller, or nothing else is running yet.
func (m *Networks) dissolve(id string, port int, ip, name string) {
	for _, s := range m.members(id) {
		if err := m.unlinkTo(s, id, port, ip); err != nil {
			log.Printf("%s: could not give the world its own address back: %v", s.ID(), err)
			return // tried again at the next start
		}
		err := s.Change(func(cfg *server.Config) error {
			cfg.GroupName = name
			return nil
		})
		if err != nil {
			log.Printf("%s: %v", s.ID(), err)
		}
	}
	m.mu.Lock()
	delete(m.files, id)
	delete(m.proxyOf, id)
	delete(m.messages, id)
	m.mu.Unlock()
	for _, path := range []string{m.NetPath(id), m.secretPath(id)} {
		if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			log.Print(err)
		}
	}
	if err := m.plugins.Trash(filepath.Join(m.netDir(id), "proxy"), "proxy-"+id); err != nil {
		log.Print(err)
	}
	_ = os.Remove(m.netDir(id)) // stays if plugin settings are in it
}

// trashEmptyNetwork bins the folder of a network no server is in.
func (m *Networks) trashEmptyNetwork(id string) {
	if len(m.members(id)) > 0 {
		return
	}
	m.mu.Lock()
	delete(m.files, id)
	m.mu.Unlock()
	if err := m.plugins.Trash(m.netDir(id), "network-"+id); err != nil {
		log.Print(err)
	}
}

// joinChoice is what the person adding a world chose about plugins.
type joinChoice struct {
	// Agreed says the person saw that the network's plugins will cover the new
	// world.
	Agreed []string `json:"agreed"`
	// Plugins says what to do with one only the joining world has: "add" it to
	// the network with its settings, or set it aside.
	Plugins map[string]string `json:"plugins"`
}

// checkTarget says why a network can't take another world now.
func (m *Networks) checkTarget(network string) ([]*server.Server, error) {
	worlds := m.members(network)
	if len(worlds) == 0 {
		return nil, apierr.New(404, "no such network")
	}
	if m.busy(network) {
		return nil, apierr.Conflict("the network is busy; try again in a moment")
	}
	if m.proxyUp(network) {
		return nil, apierr.Conflict("stop the network first; Velocity reads its list of worlds when it starts")
	}
	if len(worlds) >= 20 {
		return nil, apierr.Conflict("a network can have up to 20 worlds")
	}
	if len(worlds) == 1 {
		if err := m.canBeWorld(worlds[0], false); err != nil {
			return nil, err
		}
	}
	return worlds, nil
}

// join adds a server to a network. The second world is what brings the proxy.
func (m *Networks) join(network, serverID string, choice joinChoice, uploaded bool) error {
	m.change.Lock()
	defer m.change.Unlock()
	// Nothing is installed or removed while the settings are on the move.
	m.plugins.Admin.Lock()
	defer m.plugins.Admin.Unlock()
	// The joining world, and the one that is not linked yet, are held from
	// before they are checked until the move is over.
	var moving []*server.Server
	if s := m.Get(serverID); s != nil && m.Hooks.NetworkOf(serverID) != network {
		moving = append(moving, s)
		for _, w := range m.members(network) {
			if w.Config().Link == nil {
				moving = append(moving, w)
			}
		}
	}
	installing := ""
	if uploaded {
		installing = serverID
	}
	release, err := server.Claim(moving, installing)
	if err != nil {
		return err
	}
	defer release()
	worlds, err := m.checkTarget(network)
	if err != nil {
		return err
	}
	s := m.Get(serverID)
	if s == nil {
		return apierr.New(404, "server not found")
	}
	from := m.Hooks.NetworkOf(serverID)
	if from == network {
		return apierr.Conflict("that server is already in this network")
	}
	if len(m.members(from)) > 1 {
		return apierr.Conflict("remove that world from its own network first")
	}
	if err := m.canBeWorld(s, uploaded); err != nil {
		return err
	}
	cfg, first := s.Config(), worlds[0].Config()
	if cfg.Version != first.Version {
		return apierr.Conflict(fmt.Sprintf("%s has Minecraft %s and the network %s. All its worlds need the same version; update one first", cfg.Name, cfg.Version, first.Version))
	}
	shared, own := m.plugins.InstalledOn(network), m.plugins.InstalledOn(from)
	for _, id := range shared {
		if !slices.Contains(choice.Agreed, id) {
			return apierr.Conflict("agree that the network's plugins will cover this world too")
		}
	}
	change := worldChange{Server: serverID, From: from, To: network, Copy: []string{}}
	for _, id := range own {
		if !slices.Contains(shared, id) && choice.Plugins[id] == "add" {
			change.Copy = append(change.Copy, id)
		}
	}

	taken := map[int]bool{}
	inner, err := m.freeInnerPort(taken)
	if err != nil {
		return err
	}
	f := m.netFile(network)
	if f == nil {
		props, err := platform.ReadProperties(worlds[0].PropsPath())
		if err != nil {
			return err
		}
		f = &netFile{Name: cmp.Or(first.GroupName, first.Name), Made: first.GroupName != "", Port: worlds[0].View().Port, IP: platform.GetProp(props, "server-ip", ""),
			Worlds: map[string]*worldMeta{}, Menu: defaultMenu(), MOTD: firstMOTD(props, first.Name)}
		if err := m.newSecret(network); err != nil {
			return err
		}
	}
	for _, w := range append(slices.Clone(worlds), s) {
		if f.Worlds[w.ID()] == nil {
			name := w.Config().Name
			f.Worlds[w.ID()] = &worldMeta{Short: shortFor(name, f.Worlds), Title: name}
			f.Order = append(f.Order, w.ID())
		}
	}
	if err := m.saveNetFile(network, f); err != nil {
		return err
	}

	// Plugins stop acting on the world before it moves, and start again only
	// once the move is saved.
	m.plugins.SetMoving(serverID, true)
	defer m.plugins.SetMoving(serverID, false)
	m.dev.ServerDeleted(serverID)

	undo := func(err error) error {
		os.Remove(m.changePath())
		if len(m.members(network)) < 2 {
			m.dissolve(network, f.Port, f.IP, f.keptName())
		} else {
			old := f.clone()
			delete(old.Worlds, serverID)
			old.Order = slices.DeleteFunc(old.Order, func(id string) bool { return id == serverID })
			err = errors.Join(err, m.saveNetFile(network, old))
		}
		return err
	}
	for _, w := range worlds {
		if w.Config().Link == nil {
			port, err := m.freeInnerPort(taken)
			if err == nil {
				err = linkTo(w, network, port)
			}
			if err != nil {
				return undo(err)
			}
		}
	}
	if err := m.noteChange(change); err != nil {
		return undo(err)
	}
	if err := linkTo(s, network, inner); err != nil {
		return undo(err)
	}
	// The world has moved. What follows is finished at the next start if this
	// stops here.
	if err := m.finishChange(change); err != nil {
		log.Printf("could not move plugin settings: %v", err)
	}
	m.plugins.Moved(from, network)
	m.trashEmptyNetwork(from)
	os.Remove(m.changePath())

	// Shown right away; every start writes and checks them again.
	for _, w := range moving {
		if err := setLogin(w.PropsPath(), closedLogin(w.Config().Link.Port)); err != nil {
			log.Print(err)
		}
		w.RefreshFiles()
	}
	m.Hub.Notify()
	return nil
}

// leave makes a world a network of its own again. It deletes no world.
func (m *Networks) leave(network, serverID string, copyPlugins []string) error {
	m.change.Lock()
	defer m.change.Unlock()
	m.plugins.Admin.Lock()
	defer m.plugins.Admin.Unlock()
	worlds := m.members(network)
	i := slices.IndexFunc(worlds, func(s *server.Server) bool { return s.ID() == serverID })
	if i < 0 || len(worlds) < 2 {
		return apierr.New(404, "that world is not in a network with others")
	}
	s := worlds[i]
	if m.busy(network) || m.proxyUp(network) {
		return apierr.Conflict("stop the network first")
	}
	// The last one left is opened again too.
	affected := []*server.Server{s}
	if len(worlds) == 2 {
		affected = worlds
	}
	release, err := server.Claim(affected, "")
	if err != nil {
		return err
	}
	defer release()
	for _, w := range affected {
		if err := w.CheckUnused(); err != nil {
			return err
		}
	}
	f := m.netFile(network)
	if f == nil {
		return apierr.Conflict("the network's settings are missing")
	}
	was := 25565
	if link := s.Config().Link; link != nil {
		was = link.Before.Port
	}
	port := m.freePortFor(s, was, network)
	to := system.RandomHex(6)
	change := worldChange{Server: serverID, From: network, To: to, Copy: []string{}}
	for _, id := range m.plugins.InstalledOn(network) {
		if slices.Contains(copyPlugins, id) {
			change.Copy = append(change.Copy, id)
		}
	}

	m.plugins.SetMoving(serverID, true)
	defer m.plugins.SetMoving(serverID, false)
	m.dev.ServerDeleted(serverID)
	if err := m.noteChange(change); err != nil {
		return err
	}
	if err := m.unlinkTo(s, to, port, ""); err != nil {
		os.Remove(m.changePath())
		return err
	}
	if err := m.finishChange(change); err != nil {
		log.Printf("could not copy plugin settings: %v", err)
	}
	m.plugins.Moved(network, to)
	os.Remove(m.changePath())

	delete(f.Worlds, serverID)
	f.Order = slices.DeleteFunc(f.Order, func(id string) bool { return id == serverID })
	if err := m.saveNetFile(network, f); err != nil {
		return err
	}
	if len(m.members(network)) == 1 {
		m.dissolve(network, f.Port, f.IP, f.keptName())
	}
	m.Hub.Notify()
	return nil
}

// DeleteServer deletes a server that is not linked to others, and what belongs
// to its network.
func (m *Networks) DeleteServer(id string, remove func() error) error {
	m.change.Lock()
	defer m.change.Unlock()
	network := m.Hooks.NetworkOf(id) // asked while the server is still here
	if m.netFile(network) != nil && len(m.members(network)) > 1 && m.Get(id) != nil {
		return apierr.Conflict("remove this world from its network before deleting it")
	}
	if err := remove(); err != nil {
		return err
	}
	m.plugins.ServerDeleted(network)
	m.dev.ServerDeleted(id)
	return nil
}

// DeleteNetwork deletes a network with every server in it. Each is made a server
// on its own first, so one taken back out of the trash works by itself. If this
// stops partway, what is left is still a network, or its last server.
func (m *Networks) DeleteNetwork(network string) error {
	worlds := m.members(network)
	if m.busy(network) || m.proxyUp(network) {
		return apierr.Conflict("stop the network first")
	}
	// Refused before anything is deleted, if one of them would be.
	release, err := server.Claim(worlds, "")
	if err != nil {
		return err
	}
	release()
	for _, w := range worlds {
		if err := w.CheckUnused(); err != nil {
			return err
		}
	}
	for i := len(worlds) - 1; i >= 0; i-- {
		if i > 0 {
			if err := m.leave(network, worlds[i].ID(), nil); err != nil {
				return err
			}
		}
		if err := m.Delete(worlds[i].ID()); err != nil {
			return err
		}
	}
	return nil
}
