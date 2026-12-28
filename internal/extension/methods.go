package extension

// What a plugin can call. Each method calls what the HTTP routes and the MCP
// tools call; none of it is done a second way here.

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"craftwarden/internal/apierr"
	"craftwarden/internal/auth"
	"craftwarden/internal/backup"
	"craftwarden/internal/platform"
	"craftwarden/internal/server"
	"craftwarden/internal/update"
	"craftwarden/pluginkit"
)

const (
	maxMessageText     = 256
	maxRecentLines     = 500
	maxRecentBytes     = 700 << 10 // leaves room for escaping in a 1 MB answer
	bedrockCheckPrefix = "bedrock-"
)

type pluginParams struct {
	Server        string          `json:"server"`
	Network       string          `json:"network"`
	By            string          `json:"by"`
	Lines         int             `json:"lines"`
	Types         []string        `json:"types"`
	Console       bool            `json:"console"`
	Parts         []messagePart   `json:"parts"`
	Command       string          `json:"command"`
	Version       string          `json:"version"`
	PackVersionID string          `json:"packVersionId"`
	CheckID       string          `json:"checkId"`
	Disable       []string        `json:"disable"`
	Keep          []string        `json:"keep"`
	Worlds        []WorldChoice   `json:"worlds"`
	Folder        string          `json:"folder"`
	Major         int             `json:"major"`
	Key           string          `json:"key"`
	Value         json.RawMessage `json:"value"`
}

type messagePart struct {
	Text  string `json:"text"`
	Color string `json:"color,omitempty"`
}

// pluginCall is one call, past the permission check.
type pluginCall struct {
	h    *Host
	conn *pluginConn
	s    *server.Server // nil for a method without one
	in   pluginParams
	ctx  context.Context
	need auth.Permission
}

// may is asked again by slow work just before it changes something.
func (c *pluginCall) may() error {
	servers := []string{c.in.Server}
	if c.in.Server == "" {
		servers = c.h.worlds(c.in.Network)
	}
	for _, server := range servers {
		p, ok := c.h.principal(c.conn.id, server)
		if !ok || !p.Can(c.need) || c.h.m.Ctx.Err() != nil {
			return apierr.Conflict("the plugin may no longer do that")
		}
	}
	if len(servers) == 0 {
		return apierr.Conflict("the plugin may no longer do that")
	}
	return nil
}

// record puts a change in the audit log, under the plugin's name.
func (c *pluginCall) record(method, detail string) {
	if by := Shown(strings.ReplaceAll(c.in.By, "\n", " "), 100); by != "" {
		detail = strings.TrimSpace("by " + by + ": " + detail)
	}
	if c.h.audit != nil {
		c.h.audit.Write(auth.AuditEntry{User: c.h.auditAs + c.conn.id, Kind: "plugin", Action: method, Server: c.in.Server, Detail: detail})
	}
}

type pluginMethod struct {
	// need is what the plugin needs on the server; "" for none.
	need auth.Permission
	// server is whether the call is about one server.
	server bool
	// network is whether it may name a network.
	network bool
	run     func(c *pluginCall) (any, error)
}

// pluginServer is a server as a plugin sees it.
type pluginServer struct {
	server.View
	Events []string `json:"events"` // what this type of server can report
}

func forPlugin(s *server.Server) pluginServer {
	v := s.View()
	return pluginServer{v, server.EventsOf(v.Kind)}
}

// visible lists the servers a plugin may read.
func (c *pluginCall) visible() []pluginServer {
	out := []pluginServer{}
	for _, s := range c.h.m.All() {
		if p, ok := c.h.principal(c.conn.id, s.Config().ID); ok && p.Can(auth.PermView) {
			out = append(out, forPlugin(s))
		}
	}
	return out
}

var errNoView = apierr.New(403, "the plugin was not given the view permission")

var pluginMethods = map[string]pluginMethod{
	"servers.list": {run: func(c *pluginCall) (any, error) {
		list := c.visible()
		if len(list) == 0 {
			return nil, errNoView
		}
		return list, nil
	}},
	"servers.get": {need: auth.PermView, server: true, run: func(c *pluginCall) (any, error) { return forPlugin(c.s), nil }},
	"console.recent": {need: auth.PermView, server: true, run: func(c *pluginCall) (any, error) {
		lines, _ := c.s.LinesFrom(0)
		n := c.in.Lines
		if n <= 0 || n > maxRecentLines {
			n = maxRecentLines
		}
		lines = lines[max(0, len(lines)-n):]
		size := 0
		for i := len(lines) - 1; i >= 0; i-- {
			if size += len(lines[i]); size > maxRecentBytes {
				lines = lines[i+1:]
				break
			}
		}
		return append([]string{}, lines...), nil
	}},
	"content.list": {need: auth.PermView, server: true, run: func(c *pluginCall) (any, error) { return c.h.mods.Of(c.s).Content(c.ctx) }},
	"backups.list": {need: auth.PermView, server: true, run: func(c *pluginCall) (any, error) { return c.h.backups.Of(c.s).Backups() }},
	"events.subscribe": {run: func(c *pluginCall) (any, error) {
		if len(c.visible()) == 0 {
			return nil, errNoView
		}
		return struct{}{}, c.conn.subscribe(c.in.Types, c.in.Console)
	}},
	"message.send": {need: auth.PermMessage, server: true, run: func(c *pluginCall) (any, error) {
		command, err := tellraw(c.s.Config().Kind, c.in.Parts)
		if err != nil {
			return nil, err
		}
		return struct{}{}, c.s.Command(command)
	}},
	"servers.start": {need: auth.PermControl, server: true, run: func(c *pluginCall) (any, error) {
		if err := c.s.Start(c.may); err != nil {
			return nil, err
		}
		c.record("servers.start", "")
		return struct{}{}, nil
	}},
	"servers.stop":    {need: auth.PermControl, server: true, run: stopMethod("servers.stop", false)},
	"servers.restart": {need: auth.PermControl, server: true, run: stopMethod("servers.restart", true)},
	"backups.create": {need: auth.PermControl, server: true, run: func(c *pluginCall) (any, error) {
		if err := c.h.backups.Of(c.s).StartBackup(backup.ReasonManual); err != nil {
			return nil, err
		}
		c.record("backups.create", "")
		return struct{}{}, nil
	}},
	"servers.command": {need: auth.PermCommand, server: true, run: func(c *pluginCall) (any, error) {
		if err := c.s.Command(c.in.Command); err != nil {
			return nil, err
		}
		c.record("servers.command", server.SentCommand(c.in.Command))
		return struct{}{}, nil
	}},
	"updates.options": {need: auth.PermContent, server: true, run: func(c *pluginCall) (any, error) {
		if c.s.Config().Kind != platform.KindBedrock {
			return c.h.updates.Of(c.s).UpdateOptions(c.ctx)
		}
		u, err := c.h.updates.Of(c.s).BedrockUpdate(c.ctx)
		if err != nil {
			return nil, err
		}
		out := update.UpdateOptions{Current: u.Current, Minecraft: []string{}}
		if u.Newer {
			out.Minecraft = append(out.Minecraft, u.Latest)
		}
		return out, nil
	}},
	"updates.check": {need: auth.PermContent, server: true, run: func(c *pluginCall) (any, error) {
		if c.s.Config().Kind != platform.KindBedrock {
			if c.in.Version == "" && c.in.PackVersionID == "" {
				return c.h.updates.Of(c.s).FindUpdate(c.ctx)
			}
			return c.h.updates.Of(c.s).CheckUpdate(c.ctx, c.in.Version, c.in.PackVersionID)
		}
		u, err := c.h.updates.Of(c.s).BedrockUpdate(c.ctx)
		if err != nil {
			return nil, err
		}
		// Mojang offers only the newest.
		if !u.Newer || c.in.Version != u.Latest {
			return nil, apierr.Conflict("the only version a Bedrock server can move to is the newest one")
		}
		return update.UpdateCheck{CheckID: bedrockCheckPrefix + u.Latest, Version: u.Latest, Items: []update.UpdateItem{},
			Warnings: []string{"A Bedrock server has to be stopped before it can be updated."}}, nil
	}},
	"updates.start": {need: auth.PermContent, server: true, run: func(c *pluginCall) (any, error) {
		if c.s.Config().Kind != platform.KindBedrock {
			if err := c.h.updates.Of(c.s).StartUpdate(c.in.CheckID, c.in.Disable, c.in.Keep, c.may); err != nil {
				return nil, err
			}
		} else {
			version, ok := strings.CutPrefix(c.in.CheckID, bedrockCheckPrefix)
			if !ok {
				return nil, apierr.Conflict("that check is too old; check again")
			}
			u, err := c.h.updates.Of(c.s).BedrockUpdate(c.ctx)
			if err != nil {
				return nil, err
			}
			if u.Latest != version {
				return nil, apierr.Conflict("there is a newer version since that check; check again")
			}
			if err := c.may(); err != nil {
				return nil, err
			}
			if err := c.h.updates.Of(c.s).StartBedrockUpdate(); err != nil {
				return nil, err
			}
		}
		c.record("updates.start", fmt.Sprintf("turn off %q, keep %q", c.in.Disable, c.in.Keep))
		return struct{}{}, nil
	}},
	"networks.updates.check": {need: auth.PermContent, network: true, run: func(c *pluginCall) (any, error) {
		return c.h.Networks.Check(c.ctx, c.in.Network, c.in.Version)
	}},
	"networks.updates.start": {need: auth.PermContent, network: true, run: func(c *pluginCall) (any, error) {
		if err := c.h.Networks.Start(c.in.Network, c.in.Version, c.in.Worlds, c.may); err != nil {
			return nil, err
		}
		c.record("networks.updates.start", fmt.Sprintf("network %s to %s", c.in.Network, c.in.Version))
		return struct{}{}, nil
	}},
	"storage.get": {network: true, run: func(c *pluginCall) (any, error) {
		v, err := c.h.stored(c.conn.id, c.in.Network, c.in.Key)
		return struct {
			Value json.RawMessage `json:"value"`
		}{v}, err
	}},
	"storage.set": {network: true, run: func(c *pluginCall) (any, error) {
		return struct{}{}, c.h.setStored(c.conn.id, c.in.Network, c.in.Key, c.in.Value)
	}},
	"servers.files": {need: auth.PermFiles, server: true, run: func(c *pluginCall) (any, error) {
		return ServerFiles{c.s.FilesDir()}, nil
	}},
	"java.get": {need: auth.PermFiles, run: func(c *pluginCall) (any, error) {
		// Those that Eclipse Temurin has, so that no other is asked for.
		if !slices.Contains([]int{8, 11, 17, 21, 25}, c.in.Major) {
			return nil, apierr.Invalid("major is a version of Java: 8, 11, 17, 21 or 25")
		}
		program, err := c.h.m.FindJava(c.in.Major)
		return JavaProgram{program}, err
	}},
	"site.publish": {need: auth.PermSite, server: true, run: func(c *pluginCall) (any, error) {
		return struct{}{}, c.h.publish(c.conn, c.in.Server, c.in.Folder)
	}},
	"page.changed": {network: true, run: func(c *pluginCall) (any, error) {
		c.h.pageChanged(c.conn.id, c.in.Network)
		return struct{}{}, nil
	}},
}

// ServerFiles is where a server's files are.
type ServerFiles struct {
	Folder string `json:"folder"`
}

// JavaProgram is a Java the plugin can run.
type JavaProgram struct {
	Program string `json:"program"`
}

func stopMethod(method string, restart bool) func(c *pluginCall) (any, error) {
	return func(c *pluginCall) (any, error) {
		if err := c.s.Stop(restart); err != nil {
			return nil, err
		}
		c.record(method, "")
		return struct{}{}, nil
	}
}

// pageChanged makes open browsers load the page again: of one network, or of
// every network the plugin is on.
func (h *Host) pageChanged(id, network string) {
	h.mu.Lock()
	for n := range h.installs {
		if (network == "" || n == network) && h.installedLocked(n, id) != nil {
			h.pages[[2]string{n, id}]++
		}
	}
	h.mu.Unlock()
	h.m.Hub.Notify()
}

// doesSomething is whether a call changes or shows something on a server,
// which someone developing a plugin wants to see.
func doesSomething(method string) bool {
	switch method {
	case "message.send", "servers.start", "servers.stop", "servers.restart", "servers.command", "backups.create", "updates.start",
		"networks.updates.start":
		return true
	}
	return false
}

// calledWith is a call as it is shown to the plugin's author.
func calledWith(method string, params json.RawMessage) string {
	return Shown(method, 40) + " " + Shown(string(params), 300)
}

// subscribe replaces the events a plugin is sent.
func (c *pluginConn) subscribe(types []string, console bool) error {
	set := map[string]bool{}
	for _, t := range types {
		if !slices.Contains(server.EventTypes, t) {
			return apierr.Invalid(fmt.Sprintf("there is no event %q", Shown(t, 40)))
		}
		set[t] = true
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.types, c.console = set, console
	return nil
}

// call runs one method for a plugin.
func (h *Host) call(conn *pluginConn, method string, params json.RawMessage) (any, error) {
	m, ok := pluginMethods[method]
	if !ok {
		return nil, &pluginkit.Error{Code: -32601, Message: "there is no method " + Shown(method, 40)}
	}
	c := &pluginCall{h: h, conn: conn, ctx: conn.ctx, need: m.need}
	if len(params) > 0 && string(params) != "null" {
		if err := json.Unmarshal(params, &c.in); err != nil {
			return nil, &pluginkit.Error{Code: -32602, Message: "the parameters could not be read"}
		}
	}
	// What goes by network must not be taken for the data all of them share
	// because a server was named instead.
	if m.network && c.in.Server != "" {
		return nil, apierr.Invalid(method + " takes a network, not a server")
	}
	if c.in.Network != "" && (!m.network || !h.hasNetwork(conn.id, c.in.Network)) {
		return nil, apierr.New(404, "network not found")
	}
	// A server the plugin doesn't have is answered as one that isn't there.
	if m.server || c.in.Server != "" {
		p, ok := h.principal(conn.id, c.in.Server)
		if ok {
			c.s = h.m.Get(c.in.Server)
		}
		if c.s == nil {
			return nil, apierr.New(404, "server not found")
		}
		if m.need != "" && !p.Can(m.need) {
			return nil, apierr.New(403, "the plugin was not given the "+string(m.need)+" permission")
		}
	}
	if m.need != "" && !m.server && !m.network && !h.granted(conn.id, m.need) {
		return nil, apierr.New(403, "the plugin was not given the "+string(m.need)+" permission")
	}
	// What changes or reads a whole network takes the permission on every one
	// of its worlds.
	if m.network && m.need != "" {
		if !h.granted(conn.id, m.need) {
			return nil, apierr.New(403, "the plugin was not given the "+string(m.need)+" permission")
		}
		worlds := h.worlds(c.in.Network)
		if len(worlds) == 0 {
			return nil, apierr.New(404, "network not found")
		}
		for _, w := range worlds {
			if p, ok := h.principal(conn.id, w); !ok || !p.Can(m.need) {
				return nil, apierr.New(404, "network not found")
			}
		}
	}
	switch m.need {
	case auth.PermControl, auth.PermCommand, auth.PermContent:
		if h.m.Ctx.Err() != nil {
			return nil, apierr.Conflict("CraftWarden is shutting down")
		}
	}
	return m.run(c)
}

// granted reports whether a plugin was given a permission at all.
func (h *Host) granted(id string, need auth.Permission) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	prog := h.programs[id]
	return prog != nil && slices.Contains(prog.Permissions, need)
}

// Chat colours by name, with the code Bedrock writes for each.
var chatColors = map[string]string{
	"black": "0", "dark_blue": "1", "dark_green": "2", "dark_aqua": "3", "dark_red": "4", "dark_purple": "5",
	"gold": "6", "gray": "7", "dark_gray": "8", "blue": "9", "green": "a", "aqua": "b", "red": "c",
	"light_purple": "d", "yellow": "e", "white": "f",
}

// tellraw builds the command that shows text to all players. The text is put
// in by the JSON encoder, so nothing in it can change the command.
func tellraw(kind string, parts []messagePart) (string, error) {
	total := 0
	kept := []messagePart{}
	for _, p := range parts {
		// § starts a formatting code, which would change what follows.
		p.Text = strings.Map(func(r rune) rune {
			if unicode.IsControl(r) || r == '§' || r == '\u2028' || r == '\u2029' {
				return -1
			}
			return r
		}, strings.ToValidUTF8(p.Text, ""))
		if _, ok := chatColors[p.Color]; p.Color != "" && !ok {
			return "", apierr.Invalid(fmt.Sprintf("there is no colour %q", Shown(p.Color, 40)))
		}
		if total += utf8.RuneCountInString(p.Text); total > maxMessageText {
			return "", apierr.Invalid(fmt.Sprintf("a message can be %d characters", maxMessageText))
		}
		if p.Text != "" {
			kept = append(kept, p)
		}
	}
	if len(kept) == 0 {
		return "", apierr.Invalid("the message is empty")
	}
	var message any
	if kind == platform.KindBedrock {
		var text strings.Builder
		for _, p := range kept {
			code := chatColors[p.Color]
			if code == "" {
				code = "r"
			}
			text.WriteString("§" + code + p.Text)
		}
		message = map[string]any{"rawtext": []map[string]string{{"text": text.String()}}}
	} else {
		// The first, empty part keeps a colour from carrying into the next.
		list := []any{""}
		for _, p := range kept {
			list = append(list, p)
		}
		message = list
	}
	b, err := json.Marshal(message)
	if err != nil {
		return "", err
	}
	return "tellraw @a " + string(b), nil
}

// NetworkUpdates are the two things extensions ask of networks, which know the
// extensions and so can't be used by them. main.go hands them over.
type NetworkUpdates struct {
	Check func(ctx context.Context, network, version string) (NetworkCheck, error)
	Start func(network, version string, choices []WorldChoice, may ...func() error) error
}

// WorldCheck is one world's part of a network update check.
type WorldCheck struct {
	Server   string              `json:"server"`
	Name     string              `json:"name"`
	CheckID  string              `json:"checkId"`
	Items    []update.UpdateItem `json:"items"`
	Warnings []string            `json:"warnings"`
	Error    string              `json:"error"`
}

// NetworkCheck says what updating every world to a version would do.
type NetworkCheck struct {
	Version string       `json:"version"`
	Current string       `json:"current"`
	Worlds  []WorldCheck `json:"worlds"`
	Holding []string     `json:"holding"` // why a newer version isn't offered
}

// Ready reports whether nothing is known to be without a version. What was added
// by hand is not known of for any version, so it holds none back.
func (w WorldCheck) Ready() bool {
	return w.Error == "" && !slices.ContainsFunc(w.Items, func(i update.UpdateItem) bool { return i.Status == "missing" && !i.Unknown })
}

// WorldChoice is what to do with one world's files that have no new version.
type WorldChoice struct {
	Server  string   `json:"server"`
	Disable []string `json:"disable"`
	Keep    []string `json:"keep"`
}
