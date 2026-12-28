package extension

// "craftwarden plugin check" reads a plugin with the panel's own code, then
// runs it as the panel would, with a pretend panel that has one made-up server.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"craftwarden/internal/apierr"
	"craftwarden/internal/auth"
	"craftwarden/internal/backup"
	"craftwarden/internal/content"
	"craftwarden/internal/platform"
	"craftwarden/internal/server"
	"craftwarden/internal/update"
	"craftwarden/pluginkit"
)

// pluginReport is what a check found.
type pluginReport struct {
	Problems []string // the panel would refuse or cut these
	Warnings []string // probably mistakes
	Calls    []string // what it did to the pretend server
	Log      []string // the plugin's, when there are problems
}

func (r *pluginReport) problem(format string, args ...any) {
	if s := fmt.Sprintf(format, args...); !slices.Contains(r.Problems, s) && len(r.Problems) < 50 {
		r.Problems = append(r.Problems, s)
	}
}

func (r *pluginReport) warn(format string, args ...any) {
	if s := fmt.Sprintf(format, args...); !slices.Contains(r.Warnings, s) && len(r.Warnings) < 50 {
		r.Warnings = append(r.Warnings, s)
	}
}

func (r *pluginReport) print(w io.Writer) {
	for _, p := range r.Problems {
		fmt.Fprintln(w, "problem:", p)
	}
	for _, p := range r.Warnings {
		fmt.Fprintln(w, "warning:", p)
	}
	if len(r.Calls) > 0 {
		fmt.Fprintln(w, "On the pretend server it called:")
		for _, call := range r.Calls {
			fmt.Fprintln(w, "  "+call)
		}
	}
	if len(r.Problems) == 0 {
		fmt.Fprintln(w, "No problems found.")
		return
	}
	if len(r.Log) > 0 {
		fmt.Fprintln(w, "The plugin's log:")
		for _, line := range r.Log[max(0, len(r.Log)-20):] {
			fmt.Fprintln(w, "  "+line)
		}
	}
}

// checkPlugin checks a plugin's folder or its .cwplugin file.
func checkPlugin(target string, say io.Writer) *pluginReport {
	r := &pluginReport{}
	temp, err := os.MkdirTemp("", "cwcheck")
	if err != nil {
		r.problem("%v", err)
		return r
	}
	defer os.RemoveAll(temp)
	info, err := os.Stat(target)
	if err != nil {
		r.problem("there is nothing at %s; give the plugin's folder or its .cwplugin file", target)
		return r
	}
	fmt.Fprintln(say, "check runs the plugin's program on this computer, as you.")
	archive := target
	if info.IsDir() {
		f, warnings, err := readPluginFolder(target)
		if err != nil {
			r.problem("%v", err)
			return r
		}
		r.Warnings = warnings
		m := f.manifest
		m.Programs = f.programsFor([]string{thisSystem()})
		if problems := manifestProblems(m); len(problems) > 0 {
			for _, p := range problems {
				r.problem("plugin.json: %s", p)
			}
			return r
		}
		b, err := f.build([]string{thisSystem()}, say)
		if err != nil {
			r.problem("%v", err)
			return r
		}
		archive = filepath.Join(temp, "package.cwplugin")
		if err := os.WriteFile(archive, b, 0o600); err != nil {
			r.problem("%v", err)
			return r
		}
	} else if info.Size() > maxPluginPackage {
		r.problem("the package is larger than 200 MB")
		return r
	}
	// The same reading and unpacking an upload gets.
	unpacked := filepath.Join(temp, "program")
	manifest, err := unpackPlugin(archive, unpacked, maxPluginPackage)
	if err != nil {
		r.problem("%v", err)
		return r
	}
	runPluginCheck(r, temp, unpacked, manifest)
	return r
}

// The made-up server. Its id and its network's are different on purpose, so a
// plugin that takes one for the other is found out.
const (
	checkServer  = "check-server"
	checkNetwork = "check-network"
)

// pretendPanel answers a plugin's calls.
type pretendPanel struct {
	m       PluginManifest
	temp    string
	mu      sync.Mutex
	last    time.Time // of the latest call
	refused []string
	did     []string
	storage map[string]json.RawMessage
}

func pretendServer() pluginServer {
	return pluginServer{server.View{
		ID: checkServer, Network: checkNetwork, Name: "Test server", Kind: platform.KindPaper, Version: "26.4", Port: 25565,
		Protocol: "tcp", State: "running", EULA: true, MemoryMB: 2048, Players: []string{"Steve"}, MaxPlayers: "20",
	}, server.EventsOf(platform.KindPaper)}
}

func (p *pretendPanel) call(c *pluginConn, method string, params json.RawMessage) (any, error) {
	out, err := p.answer(c, method, params)
	p.mu.Lock()
	defer p.mu.Unlock()
	p.last = time.Now()
	if err == nil && doesSomething(method) && len(p.did) < 20 {
		p.did = append(p.did, calledWith(method, params))
	}
	if err != nil && len(p.refused) < 50 {
		p.refused = append(p.refused, Shown(method, 40)+": "+err.Error())
	}
	return out, err
}

// answer checks a call as the panel does and makes up a result.
func (p *pretendPanel) answer(c *pluginConn, method string, params json.RawMessage) (any, error) {
	m, ok := pluginMethods[method]
	if !ok {
		return nil, &pluginkit.Error{Code: -32601, Message: "there is no method " + Shown(method, 40)}
	}
	var in pluginParams
	if len(params) > 0 && string(params) != "null" {
		if err := json.Unmarshal(params, &in); err != nil {
			return nil, &pluginkit.Error{Code: -32602, Message: "the parameters could not be read"}
		}
	}
	if m.network && in.Server != "" {
		return nil, apierr.Invalid(method + " takes a network, not a server")
	}
	if in.Network != "" && (!m.network || in.Network != checkNetwork) {
		return nil, errors.New("network not found (use the network the panel gave)")
	}
	if (m.server || in.Server != "") && in.Server != checkServer {
		return nil, errors.New("server not found (use a server the panel gave)")
	}
	has := func(need auth.Permission) bool { return slices.Contains(p.m.Permissions, need) }
	if m.need != "" && !has(m.need) {
		return nil, fmt.Errorf("the plugin was not given the %s permission; add it to permissions in plugin.json", m.need)
	}
	if (method == "servers.list" || method == "events.subscribe") && !has(auth.PermView) {
		return nil, errors.New("the plugin was not given the view permission; add it to permissions in plugin.json")
	}
	done := struct{}{}
	switch method {
	case "servers.list":
		return []pluginServer{pretendServer()}, nil
	case "servers.get":
		return pretendServer(), nil
	case "console.recent":
		return []string{"[12:00:00] [Server thread/INFO]: <Steve> hello"}, nil
	case "content.list":
		return []content.ContentItem{}, nil
	case "backups.list":
		return []backup.Backup{}, nil
	case "events.subscribe":
		return done, c.subscribe(in.Types, in.Console)
	case "message.send":
		_, err := tellraw(platform.KindPaper, in.Parts)
		return done, err
	case "servers.command":
		if strings.TrimSpace(in.Command) == "" {
			return nil, apierr.Invalid("the command is empty")
		}
	case "updates.options":
		return update.UpdateOptions{Current: "26.4", Minecraft: []string{}}, nil
	case "updates.check":
		return update.UpdateCheck{CheckID: "check", Version: "26.4", Items: []update.UpdateItem{}, Warnings: []string{}}, nil
	case "networks.updates.check":
		return NetworkCheck{Version: "26.4", Current: "26.3", Worlds: []WorldCheck{}, Holding: []string{}}, nil
	case "servers.files":
		return ServerFiles{filepath.Join(p.temp, "server")}, nil
	case "java.get":
		return nil, errors.New("the pretend panel has no Java")
	case "storage.get", "storage.set":
		if in.Key == "" || len(in.Key) > 100 {
			return nil, apierr.Invalid("a key is 1 to 100 characters")
		}
		p.mu.Lock()
		defer p.mu.Unlock()
		key := in.Network + "\x00" + in.Key
		if method == "storage.get" {
			return map[string]json.RawMessage{"value": p.storage[key]}, nil
		}
		if len(in.Value) > maxPluginStorage || len(p.storage) >= maxStorageKeys {
			return nil, apierr.Conflict("that is more than a plugin can store")
		}
		p.storage[key] = in.Value
	}
	return done, nil
}

// settle waits until the plugin has been quiet for a moment.
func (p *pretendPanel) settle(c *pluginConn) {
	start := time.Now()
	for time.Since(start) < 5*time.Second {
		select {
		case <-c.gone:
			return
		case <-time.After(50 * time.Millisecond):
		}
		p.mu.Lock()
		last := p.last
		p.mu.Unlock()
		if time.Since(start) > 700*time.Millisecond && time.Since(last) > 500*time.Millisecond {
			return
		}
	}
}

// sampleEvents is one of each event a server can report.
func sampleEvents() []pluginkit.Event {
	yes := true
	out := []pluginkit.Event{
		{Type: server.EventStart}, {Type: server.EventJoin, Player: "Steve"}, {Type: server.EventChat, Player: "Steve", Message: "hello"},
		{Type: server.EventDeath, Player: "Steve", Message: "Steve fell from a high place"},
		{Type: server.EventAdvancement, Player: "Steve", Title: "Stone Age"}, {Type: server.EventLeave, Player: "Steve"},
		{Type: server.EventBackup, OK: &yes, Version: "26.4"}, {Type: server.EventUpdate, OK: &yes, Version: "26.4"},
		{Type: server.EventConsole, Line: "[12:00:00] [Server thread/INFO]: Done (3.2s)!"},
		{Type: server.EventStop}, {Type: server.EventCrash, Message: "the server stopped unexpectedly"},
	}
	for i := range out {
		out[i].Server, out[i].Network, out[i].Time = checkServer, checkNetwork, time.Now().UTC()
	}
	return out
}

// runPluginCheck starts the unpacked program and talks to it.
func runPluginCheck(r *pluginReport, temp, unpacked string, m PluginManifest) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	panel := &pretendPanel{m: m, temp: temp, storage: map[string]json.RawMessage{}, last: time.Now()}
	// A host of its own, so the plugin is started just as the panel starts one.
	h := NewHost(&server.Manager{DataDir: temp, Ctx: ctx, Hooks: server.NoHooks()}, nil, nil, nil, Release{})
	h.answerCall = panel.call
	h.programs[m.ID] = &storedPlugin{PluginManifest: m}
	err := os.MkdirAll(h.dir(m.ID), 0o700)
	if err == nil {
		err = os.Rename(unpacked, filepath.Join(h.dir(m.ID), "program"))
	}
	if err != nil {
		r.problem("%v", err)
		return
	}
	c, err := h.start(m.ID)
	if err != nil {
		r.problem("%v; is the program built for this computer, and can it be run?", err)
		return
	}
	defer func() {
		c.kill("the check is over")
		<-c.gone
	}()
	stopped := func() bool {
		select {
		case <-c.gone:
			return true
		default:
			return false
		}
	}

	c.notify("server.added", map[string]string{"server": checkServer, "network": checkNetwork})
	panel.settle(c)
	for _, e := range sampleEvents() {
		c.Event(e) // only those it asked for are sent
	}
	panel.settle(c)
	if m.Page != nil && !stopped() {
		checkPluginPage(r, ctx, h, c, m)
	}
	if m.Page == nil && len(m.Actions) > 0 {
		r.warn("plugin.json lists actions but no page, so nothing can use them")
	}

	switch {
	case stopped():
		r.problem("the plugin stopped on its own (%v); it has to run until its input closes", c.stopReason())
	default:
		_ = c.stdin.Close()
		select {
		case <-c.gone:
			if why := c.stopReason(); why != nil && why.Error() != "it exited on its own" {
				r.warn("when its input closed the plugin ended with an error: %v", why)
			}
		case <-time.After(h.stopWait):
			r.problem("the plugin does not exit when its input closes; stop reading and end the program at end of file")
		}
	}

	panel.mu.Lock()
	r.Calls = slices.Clone(panel.did)
	for _, call := range panel.refused {
		r.problem("the panel would refuse a call, %s", call)
	}
	panel.mu.Unlock()
	r.Log = h.LogFor(m.ID).All()
	for _, line := range r.Log {
		if what, ours := strings.CutPrefix(line, "CraftWarden: "); ours {
			r.problem("%s (standard output is only for messages to the panel; log to standard error)", what)
		}
	}
}

// checkPluginPage asks for the page and each of its views, and reports what
// the panel would cut or refuse.
func checkPluginPage(r *pluginReport, ctx context.Context, h *Host, c *pluginConn, m PluginManifest) {
	views := []string{""}
	for i := 0; i < len(views) && i <= 20; i++ {
		var raw json.RawMessage
		if err := c.Ask(ctx, "page.get", pluginkit.PageRequest{Network: checkNetwork, Server: checkServer, View: views[i], Can: []string{"view", "control", "command", "content", "manage"}}, &raw); err != nil {
			r.problem("its page can't be opened: %v", err)
			return
		}
		var page pluginkit.Page
		if err := json.Unmarshal(raw, &page); err != nil {
			r.problem("its page can't be read: %v", err)
			return
		}
		strict := json.NewDecoder(bytes.NewReader(raw))
		strict.DisallowUnknownFields()
		if err := strict.Decode(new(pluginkit.Page)); err != nil {
			r.problem("its page: %s, which the panel ignores; check the spelling against PLUGINS.md", strings.TrimPrefix(err.Error(), "json: "))
		}
		cleaned := CleanPageNoting(page, func(what string, minor bool) {
			if minor {
				r.warn("its page, %s", what)
			} else {
				r.problem("its page, %s", what)
			}
		})
		used := func(action string) {
			if m.Actions[action] == "" {
				r.problem("its page uses the action %q, which plugin.json doesn't list, so the panel refuses it; add it to actions", action)
			}
		}
		for _, b := range cleaned.Blocks {
			if b.Type == "form" {
				used(b.Action)
			}
			for _, row := range b.Rows {
				for _, button := range row.Buttons {
					used(button.Action)
				}
			}
		}
		if i == 0 {
			for _, v := range cleaned.Views {
				views = append(views, v.ID)
			}
		}
	}
}
