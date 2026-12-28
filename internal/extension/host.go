package extension

// CraftWarden plugins: programs that add features to the panel. They are not
// the mods and plugins inside a Minecraft server, which content.go handles.
//
// A program is stored once, in data/plugins/{id}/, and installed on each network
// that wants it, with its own settings in data/networks/{network}/plugins/. It
// runs while at least one network has it turned on. A network is one or more
// servers; Hooks.NetworkOf says which.

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"craftwarden/internal/apierr"
	"craftwarden/internal/auth"
	"craftwarden/internal/backup"
	"craftwarden/internal/content"
	"craftwarden/internal/server"
	"craftwarden/internal/system"
	"craftwarden/internal/update"
)

const (
	maxPluginStorage = 1 << 20 // of one network's settings, or of the shared data
	maxStorageKeys   = 1000
	maxPluginUploads = 4
)

// Release is what is built into this release of the panel.
type Release struct {
	Version  string
	Official string // the official plugins, as base64 JSON
	Files    fs.FS  // PLUGINS.md, what a new plugin starts with, and the official plugins' plugin.json
	Bundled  fs.FS  // {id}.cwplugin of each official plugin this build carries; may be nil
}

// OfficialPlugin is one that comes with CraftWarden.
type OfficialPlugin struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Version     string `json:"version"`
	Description string `json:"description"`
	SHA256      string `json:"sha256"`            // of the download; empty if the release has none
	Problem     string `json:"problem,omitempty"` // why this build can't add it
}

const officialBase = "https://github.com/XoutDragon/CraftWarden/releases/download/"

func (r Release) officialPlugins() []OfficialPlugin {
	out := []OfficialPlugin{}
	b, err := base64.StdEncoding.DecodeString(r.Official)
	if err == nil && len(b) > 0 {
		err = json.Unmarshal(b, &out)
	}
	if err != nil {
		log.Print("the list of official plugins can't be read: ", err)
	}
	return out
}

// official lists every plugin that comes with CraftWarden, including those this
// build can't add, so that the panel can say why.
func (r Release) official() []OfficialPlugin {
	out := r.officialPlugins()
	for _, id := range builtInPlugins {
		if slices.ContainsFunc(out, func(o OfficialPlugin) bool { return o.ID == id }) || r.Files == nil {
			continue
		}
		b, err := fs.ReadFile(r.Files, "plugins/"+id+"/plugin.json")
		var m PluginManifest
		if err == nil {
			err = json.Unmarshal(b, &m)
		}
		if err != nil {
			log.Printf("the official plugin %s can't be listed: %v", id, err)
			continue
		}
		out = append(out, OfficialPlugin{ID: id, Name: m.Name, Version: m.Version, Description: m.Description})
	}
	for i, o := range out {
		if o.SHA256 == "" && !r.bundles(o.ID) {
			out[i].Problem = "This build of CraftWarden was made without it. Builds made with release.sh carry it, or upload its .cwplugin file."
		}
	}
	return out
}

func (r Release) bundles(id string) bool {
	if r.Bundled == nil {
		return false
	}
	_, err := fs.Stat(r.Bundled, id+".cwplugin")
	return err == nil
}

// storedPlugin is a program the panel has.
type storedPlugin struct {
	PluginManifest
	Failed string // why it was turned off; empty normally
}

// netPlugin is a plugin installed on one network, as it is saved.
type netPlugin struct {
	Enabled     bool                       `json:"enabled"`
	Permissions []auth.Permission          `json:"permissions"` // what the admin agreed to
	Settings    map[string]json.RawMessage `json:"settings"`
	Links       map[string]string          `json:"links,omitempty"` // by server: the code of its site's public link
}

// approved reports whether an admin has agreed to all the program asks for.
func (s *netPlugin) approved(p *storedPlugin) bool {
	return !slices.ContainsFunc(p.Permissions, func(perm auth.Permission) bool { return !slices.Contains(s.Permissions, perm) })
}

// pluginUpload is a package that was checked and unpacked, and not stored yet.
type pluginUpload struct {
	manifest PluginManifest
	dir      string
}

type Host struct {
	m        *server.Manager
	backups  *backup.Backups
	mods     *content.Mods
	updates  *update.Updates
	Networks NetworkUpdates
	release  Release

	audit *auth.AuditLog // set before start

	// The panel has two hosts: the installed plugins', and one for plugins
	// being developed (dev.go). What differs is set here.
	Base string // the folder that holds plugins/ and networks/
	// scope says what a plugin that asks for these permissions may do on a
	// server, or that it is none of this host's business.
	scope   func(plugin, server string, asked []auth.Permission) ([]auth.Permission, bool)
	onCall  func(plugin, method string, params json.RawMessage, err error) // may be nil
	auditAs string                                                         // before a plugin's name in the audit log
	dropOld bool                                                           // delete a replaced program, rather than trash it

	Admin sync.Mutex // one change to what is installed at a time
	disk  sync.Mutex // one write of a plugin's files at a time

	// mu is never held while waiting for anything.
	mu        sync.Mutex
	programs  map[string]*storedPlugin
	installs  map[string]map[string]*netPlugin // by network, then plugin
	procs     map[string]*pluginProc
	stopping  map[string]chan struct{} // the last process of a plugin to be told to stop
	held      map[string]bool          // being replaced, so not to be started
	moving    map[string]bool          // servers changing network, which no plugin acts on meanwhile
	logs      map[string]*pluginLog
	uploads   map[string]*pluginUpload
	fetched   map[string]string // official plugin id → its upload that still waits
	receiving int               // packages still arriving, which have a place reserved
	pages     map[[2]string]int // by network and plugin: goes up when a page changed
	started   bool
	closing   bool

	sites sites // its lock may be held while taking mu, never the other way

	// answerCall answers what a plugin calls: call, except in plugin check,
	// whose panel is a pretend one.
	answerCall func(c *pluginConn, method string, params json.RawMessage) (any, error)

	// Tests replace these.
	command                                    func(program string) *exec.Cmd
	backoff, backoffMax, stopWait, callTimeout time.Duration
	officialBase                               string
}

func NewHost(m *server.Manager, backups *backup.Backups, mods *content.Mods, updates *update.Updates, release Release) *Host {
	h := &Host{
		m: m, backups: backups, mods: mods, updates: updates, release: release, programs: map[string]*storedPlugin{}, installs: map[string]map[string]*netPlugin{},
		procs: map[string]*pluginProc{}, stopping: map[string]chan struct{}{}, held: map[string]bool{}, moving: map[string]bool{},
		logs: map[string]*pluginLog{}, uploads: map[string]*pluginUpload{}, fetched: map[string]string{}, pages: map[[2]string]int{},
		command: func(program string) *exec.Cmd { return exec.Command(program) },
		backoff: time.Second, backoffMax: 5 * time.Minute, stopWait: 10 * time.Second, callTimeout: 30 * time.Second,
		officialBase: officialBase,
		Base:         m.DataDir,
		scope:        func(_, _ string, asked []auth.Permission) ([]auth.Permission, bool) { return asked, true },
	}
	h.answerCall = h.call
	return h
}

func (h *Host) root() string         { return filepath.Join(h.Base, "plugins") }
func (h *Host) dir(id string) string { return filepath.Join(h.root(), id) }

func (h *Host) networkDir(network string) string {
	return filepath.Join(h.Base, "networks", network)
}

func (h *Host) SettingsPath(network, id string) string {
	return filepath.Join(h.networkDir(network), "plugins", id+".json")
}

// worlds lists the servers of a network. It takes the manager's lock, so
// nothing holding that may take h.mu.
func (h *Host) worlds(network string) []string {
	var out []string
	for _, s := range h.m.All() {
		if id := s.ID(); h.m.Hooks.NetworkOf(id) == network {
			out = append(out, id)
		}
	}
	return out
}

// mayAll reports whether a person may do what takes this permission to a
// network: it takes it on every one of its servers, or someone limited to one
// could act on the others.
func (h *Host) mayAll(user auth.Principal, network string, need auth.Permission) bool {
	worlds := h.worlds(network)
	if len(worlds) == 0 {
		return user.On().Can(need)
	}
	return !slices.ContainsFunc(worlds, func(server string) bool { return !user.CanOn(server, need) })
}

func ReadJSONFile(path string, out any) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, out)
}

// Load reads what is stored and installed. Nothing is started yet.
func (h *Host) Load(servers []string) {
	entries, err := os.ReadDir(h.root())
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		log.Print(err)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, e := range entries {
		id := e.Name()
		if !e.IsDir() {
			continue
		}
		b, err := os.ReadFile(filepath.Join(h.dir(id), "program", "plugin.json"))
		var m PluginManifest
		if err == nil {
			m, err = parseManifest(b)
		}
		if err != nil || m.ID != id {
			log.Printf("skipping the plugin in %s: %v", h.dir(id), err)
			continue
		}
		var state struct{ Failed string }
		if err := ReadJSONFile(filepath.Join(h.dir(id), "state.json"), &state); err != nil && !errors.Is(err, fs.ErrNotExist) {
			log.Print(err)
		}
		h.programs[id] = &storedPlugin{m, state.Failed}
	}
	// Settings of a network with no server left are not installed.
	for _, server := range servers {
		network := h.m.Hooks.NetworkOf(server)
		for id := range h.programs {
			var in netPlugin
			err := ReadJSONFile(h.SettingsPath(network, id), &in)
			if err == nil {
				h.putLocked(network, id, &in)
			} else if !errors.Is(err, fs.ErrNotExist) {
				log.Printf("%s: %v", h.SettingsPath(network, id), err)
			}
		}
	}
}

func (h *Host) putLocked(network, id string, in *netPlugin) {
	if h.installs[network] == nil {
		h.installs[network] = map[string]*netPlugin{}
	}
	if in.Settings == nil {
		in.Settings = map[string]json.RawMessage{}
	}
	h.installs[network][id] = in
}

// start runs the plugins that are turned on. The panel calls it once it serves.
func (h *Host) Serve(audit *auth.AuditLog) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.audit, h.started = audit, true
	h.reconcileLocked()
}

// activeLocked lists the servers a plugin may act on now: every server of the
// networks that have it.
func (h *Host) activeLocked(id string) []string {
	var out []string
	for _, s := range h.m.All() {
		server := s.ID()
		if h.moving[server] || h.installedLocked(h.m.Hooks.NetworkOf(server), id) == nil {
			continue
		}
		if _, ok := h.scope(id, server, h.programs[id].Permissions); ok {
			out = append(out, server)
		}
	}
	slices.Sort(out)
	return out
}

// installedLocked returns the plugin on a network if it is turned on there,
// with everything it asks for agreed to.
func (h *Host) installedLocked(network, id string) *netPlugin {
	in, prog := h.installs[network][id], h.programs[id]
	if in == nil || prog == nil || !in.Enabled || !in.approved(prog) {
		return nil
	}
	return in
}

// principal is what a plugin may do on a server. ok is false when the server is
// none of the plugin's business, which it is told no differently from a server
// that does not exist.
func (h *Host) principal(id, server string) (p auth.Principal, ok bool) {
	if server == "" {
		return auth.Principal{}, false
	}
	network := h.m.Hooks.NetworkOf(server)
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.moving[server] || h.installedLocked(network, id) == nil {
		return auth.Principal{}, false
	}
	may, ok := h.scope(id, server, h.programs[id].Permissions)
	if !ok {
		return auth.Principal{}, false
	}
	// An empty list of servers would mean all of them; there is always one.
	return auth.Principal{Name: id, Kind: "plugin", Permissions: slices.Clone(may), Servers: []string{server}}, true
}

// hasNetwork reports whether a plugin may use a network's settings and page.
func (h *Host) hasNetwork(id, network string) bool {
	if len(h.worlds(network)) == 0 {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.installedLocked(network, id) != nil
}

// reconcileLocked starts and stops processes to match what is installed, and
// tells running ones which servers they have.
func (h *Host) reconcileLocked() {
	ids := map[string]bool{}
	for id := range h.programs {
		ids[id] = true
	}
	for id := range h.procs {
		ids[id] = true
	}
	for id := range ids {
		prog, p := h.programs[id], h.procs[id]
		var servers []string
		if h.started && !h.closing && !h.held[id] && prog != nil && prog.Failed == "" {
			servers = h.activeLocked(id)
		}
		if len(servers) == 0 {
			if p != nil {
				p.syncLocked(nil)
				delete(h.procs, id)
				h.stopping[id] = p.done
				close(p.quit)
			}
			continue
		}
		if p != nil {
			p.syncLocked(servers)
			continue
		}
		p = &pluginProc{h: h, id: id, quit: make(chan struct{}), done: make(chan struct{}), prev: h.stopping[id]}
		h.procs[id] = p
		go p.run()
	}
}

// giveUp turns off a plugin that keeps stopping.
func (h *Host) giveUp(p *pluginProc, why string) {
	h.mu.Lock()
	prog := h.programs[p.id]
	current := h.procs[p.id] == p && prog != nil
	if current {
		prog.Failed = why
		delete(h.procs, p.id)
	}
	h.mu.Unlock()
	if current {
		h.note(p.id, "CraftWarden: "+why)
		h.saveState(p.id, why)
		h.m.Hub.Notify()
	}
}

func (h *Host) saveState(id, failed string) {
	h.disk.Lock()
	defer h.disk.Unlock()
	b, err := json.Marshal(map[string]string{"failed": failed})
	if err == nil {
		err = system.WriteFileAtomic(filepath.Join(h.dir(id), "state.json"), b)
	}
	if err != nil {
		log.Print(err)
	}
}

// retry lets a plugin that was turned off run again.
func (h *Host) retry(id string) {
	h.mu.Lock()
	prog := h.programs[id]
	failed := prog != nil && prog.Failed != ""
	if failed {
		prog.Failed = ""
	}
	h.mu.Unlock()
	if failed {
		h.saveState(id, "")
	}
}

func (h *Host) LogFor(id string) *pluginLog {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.logs[id] == nil {
		h.logs[id] = &pluginLog{}
	}
	return h.logs[id]
}

func (h *Host) note(id, line string) { h.LogFor(id).add(line) }

// running returns the plugin's process, or nil while it is down.
func (h *Host) running(id string) *pluginConn {
	h.mu.Lock()
	defer h.mu.Unlock()
	if p := h.procs[id]; p != nil {
		return p.conn
	}
	return nil
}

// Close stops every plugin, which the panel does as it shuts down.
func (h *Host) Close() {
	h.mu.Lock()
	h.closing = true
	h.reconcileLocked()
	waiting := make([]chan struct{}, 0, len(h.stopping))
	for _, done := range h.stopping {
		waiting = append(waiting, done)
	}
	h.mu.Unlock()
	for _, done := range waiting {
		<-done
	}
}

// --- Storing programs ---

// PluginRef names a stored program.
type PluginRef struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

// PluginUploadView is what an admin is shown before a package is stored.
type PluginUploadView struct {
	UploadID    string            `json:"uploadId"`
	ID          string            `json:"id"`
	Name        string            `json:"name"`
	Version     string            `json:"version"`
	Description string            `json:"description"`
	Author      string            `json:"author"`
	Permissions []auth.Permission `json:"permissions"`
	Affects     []NamedID         `json:"affects"`  // servers that already have it
	Replaces    *PluginRef        `json:"replaces"` // the stored program with this id, or null
}

// NamedID is a server and its name.
type NamedID struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

func (h *Host) serversWith(id string) []NamedID {
	h.mu.Lock()
	var networks []string
	for network, plugins := range h.installs {
		if plugins[id] != nil {
			networks = append(networks, network)
		}
	}
	h.mu.Unlock()
	out := []NamedID{}
	for _, s := range h.m.All() {
		if v := s.View(); slices.Contains(networks, v.Network) {
			out = append(out, NamedID{v.ID, v.Name})
		}
	}
	return out
}

// receive saves a package, checks it and unpacks it, to wait for the admin.
func (h *Host) receive(body io.Reader, checksum string) (PluginUploadView, error) {
	var none PluginUploadView
	// The place is taken before the file arrives, or uploads at once would all
	// find room.
	h.mu.Lock()
	if len(h.uploads)+h.receiving >= maxPluginUploads {
		h.mu.Unlock()
		return none, apierr.Conflict("too many packages are waiting; add one of them, or try again in an hour")
	}
	h.receiving++
	h.mu.Unlock()
	reserved := true
	release := func() { // with h.mu held
		if reserved {
			h.receiving--
			reserved = false
		}
	}
	defer func() {
		h.mu.Lock()
		release()
		h.mu.Unlock()
	}()
	if err := os.MkdirAll(h.m.UploadsDir(), 0o700); err != nil {
		return none, err
	}
	dir, err := os.MkdirTemp(h.m.UploadsDir(), "plugin-")
	if err != nil {
		return none, err
	}
	keep := false
	defer func() {
		if !keep {
			os.RemoveAll(dir)
		}
	}()
	archive := filepath.Join(dir, "package.cwplugin")
	f, err := os.OpenFile(archive, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return none, err
	}
	hash := sha256.New()
	n, err := io.Copy(io.MultiWriter(f, hash), io.LimitReader(body, maxPluginPackage+1))
	err = errors.Join(err, f.Close())
	if err != nil {
		return none, apierr.Invalid("the file did not arrive; try again")
	}
	if n > maxPluginPackage {
		return none, notAPlugin("it is larger than 200 MB")
	}
	if checksum != "" && !strings.EqualFold(checksum, hex.EncodeToString(hash.Sum(nil))) {
		return none, errors.New("the file was damaged (checksum mismatch)")
	}
	manifest, err := unpackPlugin(archive, filepath.Join(dir, "program"), maxPluginPackage)
	if err != nil {
		return none, err
	}
	_ = os.Remove(archive)

	raw := make([]byte, 12)
	rand.Read(raw)
	id := hex.EncodeToString(raw)
	h.mu.Lock()
	h.uploads[id] = &pluginUpload{manifest, dir}
	release()
	var replaces *PluginRef
	if old := h.programs[manifest.ID]; old != nil {
		replaces = &PluginRef{old.Name, old.Version}
	}
	h.mu.Unlock()
	keep = true
	time.AfterFunc(server.UploadLifetime, func() {
		if up := h.takeUpload(id); up != nil {
			os.RemoveAll(up.dir)
		}
	})
	return PluginUploadView{
		UploadID: id, ID: manifest.ID, Name: manifest.Name, Version: manifest.Version,
		Description: manifest.Description, Author: manifest.Author, Permissions: manifest.Permissions,
		Affects: h.serversWith(manifest.ID), Replaces: replaces,
	}, nil
}

func (h *Host) takeUpload(id string) *pluginUpload {
	h.mu.Lock()
	defer h.mu.Unlock()
	up := h.uploads[id]
	delete(h.uploads, id)
	return up
}

// Trash moves something a plugin no longer needs to data/trash.
func (h *Host) Trash(path, what string) error {
	trash := filepath.Join(h.m.DataDir, "trash")
	if err := os.MkdirAll(trash, 0o700); err != nil {
		return err
	}
	raw := make([]byte, 3)
	rand.Read(raw)
	err := os.Rename(path, filepath.Join(trash, time.Now().Format("20060102-150405-")+hex.EncodeToString(raw)+"-"+what))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

// stop ends a plugin's process and waits for it, and keeps it down until the
// returned function is called.
func (h *Host) stop(id string) func() {
	h.mu.Lock()
	h.held[id] = true
	h.reconcileLocked()
	done := h.stopping[id]
	h.mu.Unlock()
	if done != nil {
		<-done
	}
	return func() {
		h.mu.Lock()
		delete(h.held, id)
		h.reconcileLocked()
		h.mu.Unlock()
	}
}

// store makes an uploaded package the plugin's program. Data its servers share
// and their settings stay.
func (h *Host) store(uploadID string) error {
	h.Admin.Lock()
	defer h.Admin.Unlock()
	up := h.takeUpload(uploadID)
	if up == nil {
		return apierr.New(404, "that upload is gone; add the file again")
	}
	defer os.RemoveAll(up.dir)
	id := up.manifest.ID
	// Windows won't move a program that is running.
	release := h.stop(id)
	defer release()
	if err := os.MkdirAll(h.dir(id), 0o700); err != nil {
		return err
	}
	program := filepath.Join(h.dir(id), "program")
	if h.dropOld {
		if err := os.RemoveAll(program); err != nil {
			return err
		}
	} else if err := h.Trash(program, "plugin-"+id+"-program"); err != nil {
		return err
	}
	if err := os.Rename(filepath.Join(up.dir, "program"), program); err != nil {
		return err
	}
	h.saveState(id, "")
	h.mu.Lock()
	h.programs[id] = &storedPlugin{PluginManifest: up.manifest}
	h.mu.Unlock()
	return nil
}

// --- Installing on networks ---

// save writes a network's copy of a plugin.
func (h *Host) save(network, id string) error {
	h.mu.Lock()
	in := h.installs[network][id]
	var b []byte
	var err error
	if in != nil {
		// Not indented: a deeply nested setting would grow many times over.
		b, err = json.Marshal(in)
	}
	h.mu.Unlock()
	if in == nil || err != nil {
		return err
	}
	path := h.SettingsPath(network, id)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return system.WriteFileAtomic(path, b)
}

var errNotEveryServer = apierr.New(403, "that changes every server of the network; your account may not use all of them")

// install puts a stored plugin on a server's network, or agrees to what a newer
// version of it asks for. shown is the list of permissions the admin was shown.
func (h *Host) install(server, id string, shown []auth.Permission, user auth.Principal) error {
	h.Admin.Lock()
	defer h.Admin.Unlock()
	network := h.m.Hooks.NetworkOf(server)
	// The server may have been deleted while this waited.
	if h.m.Get(server) == nil {
		return apierr.New(404, "server not found")
	}
	if !h.mayAll(user, network, auth.PermManage) {
		return errNotEveryServer
	}
	h.disk.Lock()
	h.mu.Lock()
	prog := h.programs[id]
	if prog == nil {
		h.mu.Unlock()
		h.disk.Unlock()
		return apierr.New(404, "no such plugin is stored")
	}
	same := len(shown) == len(prog.Permissions)
	for _, p := range prog.Permissions {
		same = same && slices.Contains(shown, p)
	}
	if !same {
		h.mu.Unlock()
		h.disk.Unlock()
		return apierr.Conflict("the plugin asks for different permissions now; look again")
	}
	in := h.installs[network][id]
	var before *netPlugin
	if in == nil {
		in = &netPlugin{Enabled: true}
	} else {
		old := *in
		before = &old
	}
	in.Permissions = slices.Clone(prog.Permissions)
	h.putLocked(network, id, in)
	h.mu.Unlock()
	err := h.save(network, id)
	if err != nil {
		h.mu.Lock()
		if before == nil {
			delete(h.installs[network], id)
		} else {
			*in = *before
		}
		h.mu.Unlock()
	}
	h.disk.Unlock()
	if err != nil {
		return err
	}
	h.retry(id)
	h.mu.Lock()
	h.reconcileLocked()
	h.mu.Unlock()
	return nil
}

var errNotInstalled = apierr.New(404, "that plugin is not installed on this server")

func (h *Host) setEnabled(server, id string, on bool, user auth.Principal) error {
	h.Admin.Lock()
	defer h.Admin.Unlock()
	network := h.m.Hooks.NetworkOf(server)
	if !h.mayAll(user, network, auth.PermManage) {
		return errNotEveryServer
	}
	h.disk.Lock()
	h.mu.Lock()
	in := h.installs[network][id]
	if in == nil {
		h.mu.Unlock()
		h.disk.Unlock()
		return errNotInstalled
	}
	was := in.Enabled
	in.Enabled = on
	h.mu.Unlock()
	err := h.save(network, id)
	if err != nil {
		h.mu.Lock()
		in.Enabled = was
		h.mu.Unlock()
	}
	h.disk.Unlock()
	if err != nil {
		return err
	}
	if on {
		h.retry(id)
	}
	h.mu.Lock()
	h.reconcileLocked()
	h.mu.Unlock()
	return nil
}

// remove takes a plugin off a server's network. Its settings there go to the
// trash.
func (h *Host) remove(server, id string, user auth.Principal) error {
	h.Admin.Lock()
	defer h.Admin.Unlock()
	network := h.m.Hooks.NetworkOf(server)
	if !h.mayAll(user, network, auth.PermManage) {
		return errNotEveryServer
	}
	h.disk.Lock()
	h.mu.Lock()
	in := h.installs[network][id]
	h.mu.Unlock()
	if in == nil {
		h.disk.Unlock()
		return errNotInstalled
	}
	err := h.Trash(h.SettingsPath(network, id), "plugin-"+id+"-settings-"+network+".json")
	if err == nil {
		h.mu.Lock()
		delete(h.installs[network], id)
		delete(h.pages, [2]string{network, id})
		h.reconcileLocked()
		h.mu.Unlock()
	}
	h.disk.Unlock()
	if err != nil {
		return err
	}
	return h.dropUnused(id)
}

// ServerDeleted follows the deletion of a server from a network. The network's
// plugins stay while it has other servers.
func (h *Host) ServerDeleted(network string) {
	h.Admin.Lock()
	defer h.Admin.Unlock()
	if len(h.worlds(network)) > 0 {
		h.mu.Lock()
		h.reconcileLocked()
		h.mu.Unlock()
		return
	}
	h.disk.Lock()
	h.mu.Lock()
	var had []string
	for id := range h.installs[network] {
		had = append(had, id)
		delete(h.pages, [2]string{network, id})
	}
	delete(h.installs, network)
	h.reconcileLocked()
	h.mu.Unlock()
	if err := h.Trash(h.networkDir(network), "network-"+network); err != nil {
		log.Print(err)
	}
	h.disk.Unlock()
	for _, id := range had {
		if err := h.dropUnused(id); err != nil {
			log.Print(err)
		}
	}
}

// dropUnused removes the program and shared data of a plugin that no network
// has any more. The caller holds h.admin.
func (h *Host) dropUnused(id string) error {
	h.mu.Lock()
	for _, plugins := range h.installs {
		if plugins[id] != nil {
			h.mu.Unlock()
			return nil
		}
	}
	h.mu.Unlock()
	release := h.stop(id)
	defer release()
	h.disk.Lock()
	defer h.disk.Unlock()
	if err := h.Trash(h.dir(id), "plugin-"+id); err != nil {
		return err
	}
	h.mu.Lock()
	delete(h.programs, id)
	delete(h.logs, id)
	h.mu.Unlock()
	return nil
}

// --- Storage ---

func (h *Host) sharedPath(id string) string { return filepath.Join(h.dir(id), "storage.json") }

func (h *Host) shared(id string) (map[string]json.RawMessage, error) {
	data := map[string]json.RawMessage{}
	err := ReadJSONFile(h.sharedPath(id), &data)
	if errors.Is(err, fs.ErrNotExist) {
		return data, nil
	}
	return data, err
}

// stored reads one value: of a network's settings, or without a network of the
// data all of them share.
func (h *Host) stored(id, network, key string) (json.RawMessage, error) {
	h.disk.Lock()
	defer h.disk.Unlock()
	if network == "" {
		data, err := h.shared(id)
		return data[key], err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if in := h.installs[network][id]; in != nil {
		return in.Settings[key], nil
	}
	return nil, errNotInstalled
}

// setStored saves one value, or deletes it when it is null.
func (h *Host) setStored(id, network, key string, value json.RawMessage) error {
	if key == "" || len(key) > 100 {
		return apierr.Invalid("a key is 1 to 100 characters")
	}
	change := func(data map[string]json.RawMessage) error {
		if len(value) == 0 || string(value) == "null" {
			delete(data, key)
			return nil
		}
		// Kept without its spaces, so that what is held is what is measured.
		var compact bytes.Buffer
		if err := json.Compact(&compact, value); err != nil {
			return apierr.Invalid("the value is not JSON")
		}
		data[key] = compact.Bytes()
		// Measured as it is saved, which can be longer than what was sent.
		b, err := json.Marshal(data)
		if err != nil {
			return err
		}
		if len(b) > maxPluginStorage || len(data) > maxStorageKeys {
			delete(data, key)
			return apierr.Conflict("that is more than a plugin can store")
		}
		return nil
	}
	h.disk.Lock()
	defer h.disk.Unlock()
	if network == "" {
		data, err := h.shared(id)
		if err != nil {
			return err
		}
		if err := change(data); err != nil {
			return err
		}
		b, err := json.Marshal(data)
		if err != nil {
			return err
		}
		return system.WriteFileAtomic(h.sharedPath(id), b)
	}
	h.mu.Lock()
	in := h.installs[network][id]
	if in == nil {
		h.mu.Unlock()
		return errNotInstalled
	}
	next := map[string]json.RawMessage{}
	for k, v := range in.Settings {
		next[k] = v
	}
	if err := change(next); err != nil {
		h.mu.Unlock()
		return err
	}
	was := in.Settings
	in.Settings = next
	h.mu.Unlock()
	err := h.save(network, id)
	if err != nil {
		h.mu.Lock()
		in.Settings = was
		h.mu.Unlock()
		return fmt.Errorf("could not save: %w", err)
	}
	return nil
}

// InstalledOn lists the plugins a network has.
func (h *Host) InstalledOn(network string) []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := []string{}
	for id := range h.installs[network] {
		out = append(out, id)
	}
	slices.Sort(out)
	return out
}

// SetMoving takes a server from every plugin while it changes network, and
// gives it back afterwards. A plugin hears it was removed, then added.
func (h *Host) SetMoving(server string, on bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if on {
		h.moving[server] = true
	} else {
		delete(h.moving, server)
	}
	h.reconcileLocked()
}

// Moved reads again what two networks have, after a world went from one to the
// other. The caller holds h.admin.
func (h *Host) Moved(from, to string) {
	var gone []string
	empty := len(h.worlds(from)) == 0
	h.disk.Lock()
	h.mu.Lock()
	for _, network := range []string{from, to} {
		for id := range h.installs[network] {
			gone = append(gone, id)
		}
		delete(h.installs, network)
		if network == from && empty {
			continue
		}
		for id := range h.programs {
			var in netPlugin
			err := ReadJSONFile(h.SettingsPath(network, id), &in)
			if err == nil {
				h.putLocked(network, id, &in)
			} else if !errors.Is(err, fs.ErrNotExist) {
				log.Printf("%s: %v", h.SettingsPath(network, id), err)
			}
		}
	}
	h.mu.Unlock()
	h.disk.Unlock()
	for _, id := range gone {
		if err := h.dropUnused(id); err != nil {
			log.Print(err)
		}
	}
}
