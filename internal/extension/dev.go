package extension

// Plugin development: an AI agent loads a plugin it wrote onto one test server,
// sends it made-up events, uses its page and reads its log.
//
// That is running a program the agent wrote on this computer, so it is off
// until an admin turns it on for one token, one server and one folder, for a
// limited time, and each plugin's first load waits for a person. The plugins
// run in a host of their own, under data/development/, apart from installed
// ones.
//
// Turning it off takes effect at once, by clearing Dev.session; what the
// plugins left is cleared up after, under Dev.op. Locks are taken in this
// order: Dev.op, Host.admin, Host.disk, Host.mu,
// Dev.mu, auth.Mu.

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"craftwarden/internal/apierr"
	"craftwarden/internal/auth"
	"craftwarden/internal/server"
	"craftwarden/internal/system"
	"craftwarden/internal/webapi"
)

const (
	devLifetime = 8 * time.Hour
	devLoads    = 30 // an hour
	DevRefused  = 100
)

// builtInPlugins are the official plugins: each is listed in the Extensions tab,
// and no plugin in development may take its id. A new one is its id here and its
// folder in plugins/, which release.sh packs into the panel.
var builtInPlugins = []string{"discord", "bluemap"}

var ErrDevOff = apierr.New(403, "plugin development is off for this token; an admin turns it on under AI agents in the panel")

type Dev struct {
	m         *server.Manager
	Host      *Host      // for the plugins being developed
	installed *Host      // everyone's
	auth      *auth.Auth // nil until the panel serves
	audit     *auth.AuditLog

	op sync.Mutex // one change at a time: a load, an answer, the end

	mu      sync.Mutex
	session *devSession
	loads   []time.Time // in the last hour, whatever the session
}

// devSession is development turned on: who, where and until when.
type devSession struct {
	token, Agent string // the token's id and name
	Server       string
	folder       string
	askEvery     bool
	expires      time.Time
	ended        chan struct{}

	approved map[string][]auth.Permission // plugin → what a person allowed
	loaded   map[string]devBuild
	pending  map[string]*devPending
	refused  map[string]bool     // by SHA-256
	calls    map[string][]string // plugin → calls the panel refused
}

// devBuild is the package of a plugin that is loaded.
type devBuild struct {
	File    string `json:"file"`
	SHA256  string `json:"sha256"`
	Version string `json:"version"`
}

// devPending is a build waiting for a person.
type devPending struct {
	devBuild
	upload   string
	manifest PluginManifest
}

func NewDev(installed *Host) *Dev {
	m := installed.m
	d := &Dev{m: m, installed: installed}
	h := NewHost(m, installed.backups, installed.mods, installed.updates, installed.release)
	h.Base = filepath.Join(m.DataDir, "development")
	h.auditAs, h.dropOld = "development:", true
	h.scope = d.scope
	h.onCall = d.noteCall
	d.Host = h
	return d
}

// Guide is what an agent needs to know to write a plugin.
func (d *Dev) Guide() ([]byte, error) { return d.Host.release.guide() }

// Serve starts the host, once the panel has its accounts and audit log.
func (d *Dev) Serve(accounts *auth.Auth, audit *auth.AuditLog) {
	d.mu.Lock()
	d.auth, d.audit = accounts, audit
	d.mu.Unlock()
	d.Host.Serve(audit)
}

// liveLocked returns the session if it may still be used, and its token's
// permissions now.
func (d *Dev) liveLocked() (*devSession, auth.Principal) {
	s := d.session
	if s == nil || d.auth == nil || !d.auth.Now().Before(s.expires) {
		return nil, auth.Principal{}
	}
	p, ok := d.auth.TokenByID(s.token)
	if !ok || !p.Can(auth.PermDevelop) || !p.Allows(s.Server) {
		return nil, auth.Principal{}
	}
	return s, p
}

// live is liveLocked for callers that hold nothing. A session that has run out
// is ended.
func (d *Dev) live() (*devSession, auth.Principal) {
	d.mu.Lock()
	had := d.session
	s, p := d.liveLocked()
	d.mu.Unlock()
	if s == nil && had != nil {
		go d.end(had, "it ran out, or its token no longer allows it")
	}
	return s, p
}

// On reports whether this token is developing now.
func (d *Dev) On(token string) bool {
	s, _ := d.live()
	return s != nil && s.token == token
}

// scope lets a plugin loaded in this session act on the test server alone, with
// no more than the agent's token has. message is the one exception, as no token
// has it.
func (d *Dev) scope(plugin, server string, asked []auth.Permission) ([]auth.Permission, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	s, p := d.liveLocked()
	if s == nil || server != s.Server {
		return nil, false
	}
	if _, ok := s.loaded[plugin]; !ok {
		return nil, false
	}
	return granted(asked, p), true
}

func granted(asked []auth.Permission, token auth.Principal) []auth.Permission {
	out := []auth.Permission{}
	for _, perm := range asked {
		if perm == auth.PermMessage || token.Can(perm) {
			out = append(out, perm)
		}
	}
	return out
}

// noteCall puts what the plugin did in its log, and keeps what was refused.
func (d *Dev) noteCall(plugin, method string, params json.RawMessage, err error) {
	if err == nil {
		if doesSomething(method) {
			d.Host.note(plugin, "CraftWarden: done: "+calledWith(method, params))
		}
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if s := d.session; s != nil {
		list := append(s.calls[plugin], calledWith(method, params)+": refused, "+Shown(err.Error(), 300))
		s.calls[plugin] = list[max(0, len(list)-DevRefused):]
	}
}

func (d *Dev) record(user, kind, action, server, detail string) {
	d.audit.Write(auth.AuditEntry{User: user, Kind: kind, Action: action, Server: server, Detail: detail})
	d.m.Hub.Notify()
}

// devAdmin is who installs and removes on the development host.
var devAdmin = auth.Principal{Name: "development", Kind: "user", Permissions: auth.RolePermissions[auth.RoleAdmin]}

// DevSetup is what an admin chooses.
type DevSetup struct {
	Token        string `json:"token"` // its id
	Server       string `json:"server"`
	Folder       string `json:"folder"`
	AskEveryTime bool   `json:"askEveryTime"`
}

// enable turns development on, ending what was on before.
func (d *Dev) enable(in DevSetup) error {
	p, ok := d.auth.TokenByID(in.Token)
	if !ok || !p.Can(auth.PermDevelop) {
		return apierr.Invalid("choose a token that has the develop permission; make one with New token")
	}
	if d.m.Get(in.Server) == nil {
		return apierr.Invalid("choose a test server")
	}
	if !p.Allows(in.Server) {
		return apierr.Invalid("that token may not use that server")
	}
	folder := strings.TrimSpace(in.Folder)
	if !filepath.IsAbs(folder) {
		return apierr.Invalid("give the folder's full path")
	}
	info, err := os.Stat(folder)
	if err != nil || !info.IsDir() {
		return apierr.Invalid("there is no folder there on the computer CraftWarden runs on; create it first")
	}
	if othersCanWrite(info) {
		return apierr.Invalid(errSharedFolder)
	}
	// Held from ending the old session to starting the new one, so that two of
	// these at once can't lose a session.
	d.op.Lock()
	defer d.op.Unlock()
	d.mu.Lock()
	old := d.session
	d.mu.Unlock()
	if old != nil && d.drop(old) {
		d.record(old.Agent, "token", "plugin development ended", old.Server, "it was set up again")
	}
	d.sweep()
	s := &devSession{
		token: in.Token, Agent: p.Name, Server: in.Server, folder: filepath.Clean(folder), askEvery: in.AskEveryTime,
		expires: d.auth.Now().Add(devLifetime), ended: make(chan struct{}),
		approved: map[string][]auth.Permission{}, loaded: map[string]devBuild{}, pending: map[string]*devPending{},
		refused: map[string]bool{}, calls: map[string][]string{},
	}
	d.mu.Lock()
	d.session = s
	d.mu.Unlock()
	go d.watch(s)
	return nil
}

// watch ends a session that runs out while nobody is asking.
func (d *Dev) watch(s *devSession) {
	tick := time.NewTicker(5 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-s.ended:
			return
		case <-tick.C:
			d.live()
		}
	}
}

// drop turns a session off: from here its plugins may do nothing. It reports
// whether the session was still on.
func (d *Dev) drop(s *devSession) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.session != s {
		return false
	}
	d.session = nil
	close(s.ended)
	return true
}

// end turns a session off at once, then clears up what its plugins left. It
// does not wait for a load under way before the first.
func (d *Dev) end(s *devSession, why string) {
	if !d.drop(s) {
		return
	}
	d.record(s.Agent, "token", "plugin development ended", s.Server, why)
	d.op.Lock()
	defer d.op.Unlock()
	d.mu.Lock()
	on := d.session != nil
	d.mu.Unlock()
	if !on { // a newer session cleared up before it started
		d.sweep()
	}
}

// sweep stops every plugin of the development host, then moves their programs,
// settings and data to the trash. Stopping does not depend on the files. The
// caller holds d.op.
func (d *Dev) sweep() {
	h := d.Host
	h.Admin.Lock()
	defer h.Admin.Unlock()
	h.mu.Lock()
	uploads := h.uploads
	h.uploads = map[string]*pluginUpload{}
	h.programs = map[string]*storedPlugin{}
	h.installs = map[string]map[string]*netPlugin{}
	h.pages = map[[2]string]int{}
	h.logs = map[string]*pluginLog{}
	h.reconcileLocked()
	stopping := make([]chan struct{}, 0, len(h.stopping))
	for _, done := range h.stopping {
		stopping = append(stopping, done)
	}
	h.mu.Unlock()
	for _, done := range stopping {
		<-done
	}
	for _, up := range uploads {
		os.RemoveAll(up.dir)
	}
	h.disk.Lock()
	defer h.disk.Unlock()
	if err := h.Trash(h.Base, "plugin-development"); err != nil {
		log.Print("plugin development: what it left could not be moved to the trash, so it is deleted: ", err)
		if err := os.RemoveAll(h.Base); err != nil {
			log.Print(err)
		}
	}
}

// turnOff is the admin's button.
func (d *Dev) turnOff(why string) {
	d.mu.Lock()
	s := d.session
	d.mu.Unlock()
	if s != nil {
		d.end(s, why)
	}
}

func (d *Dev) ServerDeleted(server string) {
	d.mu.Lock()
	s := d.session
	d.mu.Unlock()
	if s != nil && s.Server == server {
		d.end(s, "the test server was deleted")
	}
}

// Close ends development as the panel shuts down.
func (d *Dev) Close() {
	d.turnOff("CraftWarden is shutting down")
	d.Host.Close()
}

func (d *Dev) discard(upload string) {
	if up := d.Host.takeUpload(upload); up != nil {
		os.RemoveAll(up.dir)
	}
}

const errSharedFolder = "every account on this computer can write to that folder, so any of them could supply " +
	"the plugin's next build; choose a folder of your own"

// othersCanWrite is whether any account may put files in a folder. Windows
// doesn't say so in these bits.
func othersCanWrite(folder fs.FileInfo) bool {
	return runtime.GOOS != "windows" && folder.Mode().Perm()&0o002 != 0
}

// openPackage opens a file of the chosen folder, by name alone.
func openPackage(folder, name string) (*os.File, error) {
	// The name is shown to the person who is asked to allow it.
	if !plainText(name, 100) || !safePluginPath(name) || strings.Contains(name, "/") || !strings.HasSuffix(name, ".cwplugin") {
		return nil, apierr.Invalid("give the name of a .cwplugin file in the development folder, not a path")
	}
	// With "/." a pipe put where the folder was fails, rather than being waited on.
	root, err := os.OpenRoot(folder + string(os.PathSeparator) + ".")
	if err != nil {
		return nil, apierr.Conflict("the development folder can't be opened")
	}
	defer root.Close()
	if info, err := root.Stat("."); err != nil || othersCanWrite(info) {
		return nil, apierr.Conflict(errSharedFolder)
	}
	missing := apierr.New(404, "there is no "+name+" in the development folder; write it with plugin pack --out")
	// Opened without waiting, as a pipe would be waited on for ever, and only
	// then looked at: what is at a name can change in between.
	f, err := root.OpenFile(name, os.O_RDONLY|system.NonBlocking, 0)
	if err != nil {
		return nil, missing
	}
	if info, err := f.Stat(); err != nil || !info.Mode().IsRegular() {
		f.Close()
		return nil, missing
	}
	return f, nil
}

func (d *Dev) countLoad(now time.Time) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.loads = slices.DeleteFunc(d.loads, func(t time.Time) bool { return now.Sub(t) >= time.Hour })
	if len(d.loads) >= devLoads {
		return false
	}
	d.loads = append(d.loads, now)
	return true
}

// current is the token's session, for a change made while holding d.op.
func (d *Dev) current(token string) (*devSession, auth.Principal, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	s, p := d.liveLocked()
	if s == nil || s.token != token {
		return nil, auth.Principal{}, ErrDevOff
	}
	return s, p, nil
}

// Load takes a package from the folder. It runs at once if a person has already
// allowed the plugin, and otherwise waits for one.
func (d *Dev) Load(token, file string) (waiting bool, id string, err error) {
	d.op.Lock()
	defer d.op.Unlock()
	s, _, err := d.current(token)
	if err != nil {
		return false, "", err
	}
	if !d.countLoad(d.auth.Now()) {
		return false, "", apierr.New(429, fmt.Sprintf("that is %d loads in an hour; wait before the next one", devLoads))
	}
	f, err := openPackage(s.folder, file)
	if err != nil {
		return false, "", err
	}
	defer f.Close()
	// Only the newest build of a plugin waits, so make room by its file.
	for other, p := range s.pending {
		if p.File == file {
			d.discard(p.upload)
			d.mu.Lock()
			delete(s.pending, other)
			d.mu.Unlock()
		}
	}
	hash := sha256.New()
	view, err := d.Host.receive(io.TeeReader(f, hash), "")
	if err != nil {
		return false, "", err
	}
	sum := hex.EncodeToString(hash.Sum(nil))
	d.Host.mu.Lock()
	up := d.Host.uploads[view.UploadID]
	d.Host.mu.Unlock()
	if up == nil {
		return false, "", apierr.Conflict("the package was dropped; load it again")
	}
	id = view.ID
	refuse := func(why string) (bool, string, error) {
		d.discard(view.UploadID)
		d.record(s.Agent, "token", "plugin development load refused", s.Server, id+" sha256 "+sum+": "+why)
		return false, id, apierr.Conflict(why)
	}
	d.installed.mu.Lock()
	installed := d.installed.programs[id] != nil
	d.installed.mu.Unlock()
	official := slices.Contains(builtInPlugins, id) ||
		slices.ContainsFunc(d.Host.release.officialPlugins(), func(o OfficialPlugin) bool { return o.ID == id })
	switch {
	case official:
		return refuse("the id " + id + " belongs to a plugin that comes with CraftWarden; choose another")
	case installed:
		return refuse("a plugin with the id " + id + " is already installed here; choose another id")
	case s.refused[sum]:
		return refuse("a person refused this build; change it, or ask them")
	}

	if !d.still(s) { // turned off while the package was read
		d.discard(view.UploadID)
		return false, id, ErrDevOff
	}
	d.record(s.Agent, "token", "plugin development load", s.Server, id+" "+view.Version+" sha256 "+sum)
	build := &devPending{devBuild{file, sum, view.Version}, view.UploadID, up.manifest}
	allowed, before := s.approved[id]
	more := slices.ContainsFunc(view.Permissions, func(p auth.Permission) bool { return !slices.Contains(allowed, p) })
	if old := s.pending[id]; old != nil {
		d.discard(old.upload)
	}
	if s.askEvery || !before || more {
		d.mu.Lock()
		s.pending[id] = build
		d.mu.Unlock()
		return true, id, nil
	}
	return false, id, d.run(s, id, build)
}

// still is whether a session is the one that is on.
func (d *Dev) still(s *devSession) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	live, _ := d.liveLocked()
	return live == s
}

// run makes a build the one that runs on the test server. The caller holds
// d.op.
func (d *Dev) run(s *devSession, id string, build *devPending) error {
	d.mu.Lock()
	if d.session != s {
		d.mu.Unlock()
		return ErrDevOff
	}
	delete(s.pending, id)
	delete(s.calls, id)
	// Before it starts, as scope lets only these run.
	s.loaded[id] = build.devBuild
	d.mu.Unlock()
	if err := d.Host.store(build.upload); err != nil {
		return err
	}
	d.Host.note(id, "CraftWarden: loaded "+build.File+", sha256 "+build.SHA256)
	return d.Host.install(s.Server, id, build.manifest.Permissions, devAdmin)
}

// answer is a person allowing or refusing the build that waits.
func (d *Dev) answer(plugin, sum string, allow bool, user auth.Principal) error {
	d.op.Lock()
	defer d.op.Unlock()
	d.mu.Lock()
	s, _ := d.liveLocked()
	d.mu.Unlock()
	if s == nil {
		return apierr.Conflict("plugin development is off")
	}
	p := s.pending[plugin]
	// What was shown is what is answered.
	if p == nil || p.SHA256 != sum {
		return apierr.Conflict("that build is no longer waiting; look again")
	}
	if !allow {
		d.discard(p.upload)
		d.mu.Lock()
		delete(s.pending, plugin)
		s.refused[sum] = true
		d.mu.Unlock()
		return nil
	}
	d.Host.mu.Lock()
	gone := d.Host.uploads[p.upload] == nil
	d.Host.mu.Unlock()
	if gone {
		d.mu.Lock()
		delete(s.pending, plugin)
		d.mu.Unlock()
		return apierr.Conflict("that build waited too long; ask the agent to load it again")
	}
	s.approved[plugin] = p.manifest.Permissions
	return d.run(s, plugin, p)
}

func (d *Dev) Unload(token, plugin string) error {
	d.op.Lock()
	defer d.op.Unlock()
	s, _, err := d.current(token)
	if err != nil {
		return err
	}
	_, loaded := s.loaded[plugin]
	p := s.pending[plugin]
	if !loaded && p == nil {
		return apierr.New(404, "that plugin isn't loaded")
	}
	if p != nil {
		d.discard(p.upload)
	}
	d.mu.Lock()
	delete(s.pending, plugin)
	delete(s.loaded, plugin)
	d.mu.Unlock()
	if loaded {
		if err := d.Host.remove(s.Server, plugin, devAdmin); err != nil && !errors.Is(err, errNotInstalled) {
			// Its files stayed; its process must not.
			h := d.Host
			h.mu.Lock()
			delete(h.installs[d.m.Hooks.NetworkOf(s.Server)], plugin)
			h.reconcileLocked()
			h.mu.Unlock()
			return err
		}
	}
	d.record(s.Agent, "token", "plugin development unload", s.Server, plugin)
	return nil
}

// DevPlugin is a plugin in development, as the agent and the admin see it.
type DevPlugin struct {
	Plugin      string            `json:"plugin"`
	Name        string            `json:"name"`
	State       string            `json:"state"` // running, starting, crashed, off or waiting for approval
	Problem     string            `json:"problem"`
	Version     string            `json:"version"`
	File        string            `json:"file"`
	SHA256      string            `json:"sha256"`
	Permissions []auth.Permission `json:"permissions"` // what it asks for
	Granted     []auth.Permission `json:"granted"`     // what it gets
}

// DevView is development as it is now.
type DevView struct {
	On           bool        `json:"on"`
	Token        string      `json:"token"`
	Agent        string      `json:"agent"`
	Server       string      `json:"server"`
	Folder       string      `json:"folder"`
	AskEveryTime bool        `json:"askEveryTime"`
	Expires      *time.Time  `json:"expires"`
	Plugins      []DevPlugin `json:"plugins"` // a waiting build is listed beside the one running
}

func (d *Dev) View() DevView {
	out := DevView{Plugins: []DevPlugin{}}
	s, p := d.live()
	if s == nil {
		return out
	}
	d.mu.Lock()
	out = DevView{On: true, Token: s.token, Agent: s.Agent, Server: s.Server, Folder: s.folder, AskEveryTime: s.askEvery,
		Expires: &s.expires, Plugins: []DevPlugin{}}
	for id, w := range s.pending {
		out.Plugins = append(out.Plugins, DevPlugin{Plugin: id, Name: w.manifest.Name, State: "waiting for approval",
			Version: w.Version, File: w.File, SHA256: w.SHA256, Permissions: w.manifest.Permissions, Granted: granted(w.manifest.Permissions, p)})
	}
	loaded := map[string]devBuild{}
	for id, b := range s.loaded {
		loaded[id] = b
	}
	d.mu.Unlock()
	h := d.Host
	h.mu.Lock()
	for id, b := range loaded {
		v := DevPlugin{Plugin: id, State: "starting", Version: b.Version, File: b.File, SHA256: b.SHA256}
		if prog := h.programs[id]; prog != nil {
			v.Name, v.Permissions, v.Granted = prog.Name, prog.Permissions, granted(prog.Permissions, p)
			v.State, v.Problem = h.stateLocked(id)
			if v.State == "failed" {
				v.State = "crashed"
			}
		}
		out.Plugins = append(out.Plugins, v)
	}
	h.mu.Unlock()
	slices.SortFunc(out.Plugins, func(a, b DevPlugin) int {
		return strings.Compare(a.Plugin+a.State, b.Plugin+b.State)
	})
	return out
}

// Running is a loaded plugin's process, and its manifest.
func (d *Dev) Running(token, plugin string) (*devSession, *pluginConn, PluginManifest, error) {
	var none PluginManifest
	d.mu.Lock()
	s, _ := d.liveLocked()
	ok := s != nil && s.token == token
	if ok {
		_, ok = s.loaded[plugin]
	}
	d.mu.Unlock()
	if !ok {
		return nil, nil, none, apierr.New(404, "that plugin isn't loaded; plugin_status lists what is")
	}
	h := d.Host
	h.mu.Lock()
	defer h.mu.Unlock()
	p, prog := h.procs[plugin], h.programs[plugin]
	if p == nil || p.conn == nil || prog == nil {
		return nil, nil, none, apierr.New(503, "the plugin isn't running; plugin_status and plugin_log say why")
	}
	return s, p.conn, prog.PluginManifest, nil
}

func DevRoutes(a *webapi.API, d *Dev) {
	a.Handle("GET /api/plugins/development", auth.PermManage, func(*webapi.Call) (any, error) { return d.View(), nil })
	a.Handle("PUT /api/plugins/development", auth.PermManage, func(c *webapi.Call) (any, error) {
		var in DevSetup
		if err := webapi.ReadJSON(c.R, &in); err != nil {
			return nil, err
		}
		c.Detail = Shown(fmt.Sprintf("token %s on %s, folder %s, ask every time %t", in.Token, in.Server, in.Folder, in.AskEveryTime), 400)
		return nil, d.enable(in)
	})
	a.Handle("DELETE /api/plugins/development", auth.PermManage, func(*webapi.Call) (any, error) {
		d.turnOff("an admin turned it off")
		return nil, nil
	})
	a.Handle("POST /api/plugins/development/approvals/{plugin}", auth.PermManage, func(c *webapi.Call) (any, error) {
		var in struct {
			Allow  bool   `json:"allow"`
			SHA256 string `json:"sha256"`
		}
		if err := webapi.ReadJSON(c.R, &in); err != nil {
			return nil, err
		}
		plugin := c.R.PathValue("plugin")
		verdict := "refused"
		if in.Allow {
			verdict = "allowed"
		}
		c.Detail = Shown(plugin+" "+verdict+" sha256 "+in.SHA256, 200)
		return nil, d.answer(plugin, in.SHA256, in.Allow, c.User)
	})
}

func (d *Dev) Instructions(token string) string {
	if !d.On(token) {
		return ""
	}
	return " Plugin development is on: you can write a CraftWarden plugin and try it on one test server. Call plugin_guide first."
}

// States is what plugin_load and plugin_status say about plugins.
func (d *Dev) States(plugin string) []DevPlugin {
	out := []DevPlugin{}
	for _, p := range d.View().Plugins {
		if plugin == "" || p.Plugin == plugin {
			out = append(out, p)
		}
	}
	return out
}

// Refused lists the calls of a loaded plugin that the panel refused. ok is
// false if this token has none by that name.
func (d *Dev) Refused(token, plugin string) (calls []string, ok bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	s, _ := d.liveLocked()
	if s == nil || s.token != token {
		return nil, false
	}
	_, ok = s.loaded[plugin]
	return append([]string{}, s.calls[plugin]...), ok
}
