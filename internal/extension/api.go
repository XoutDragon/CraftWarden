package extension

// The routes for CraftWarden plugins. {plugin} rather than {id}, which the
// audit log takes to be a server's.

import (
	"cmp"
	"context"
	"crypto/sha256"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"craftwarden/internal/apierr"
	"craftwarden/internal/auth"
	"craftwarden/internal/server"
	"craftwarden/internal/webapi"
	"craftwarden/pluginkit"
)

const pluginUploadRoute = "POST /api/plugins/upload"

// PluginView is a stored program.
type PluginView struct {
	ID          string            `json:"id"`
	Name        string            `json:"name"`
	Version     string            `json:"version"`
	Description string            `json:"description"`
	Author      string            `json:"author"`
	Permissions []auth.Permission `json:"permissions"`
	State       string            `json:"state"`
	Problem     string            `json:"problem"`
	Servers     []NamedID         `json:"servers"`
}

// ServerPluginView is a plugin on one server.
type ServerPluginView struct {
	Plugin      string            `json:"plugin"`
	Name        string            `json:"name"`
	Version     string            `json:"version"`
	Enabled     bool              `json:"enabled"`
	State       string            `json:"state"` // running, starting, off, approval or failed
	Problem     string            `json:"problem"`
	Permissions []auth.Permission `json:"permissions"` // what it asks for now
	Page        *PluginPage       `json:"page"`        // null without a tab the person may open
	Changed     int               `json:"changed"`     // goes up when the page changed
}

// stateLocked says how a plugin is doing, and why not well.
func (h *Host) stateLocked(id string) (state, problem string) {
	prog, p := h.programs[id], h.procs[id]
	switch {
	case prog.Failed != "":
		return "failed", prog.Failed
	case p == nil:
		return "off", ""
	case p.conn == nil:
		return "starting", p.problem
	}
	return "running", ""
}

func (h *Host) list() []PluginView {
	h.mu.Lock()
	out := []PluginView{}
	for id, p := range h.programs {
		state, problem := h.stateLocked(id)
		out = append(out, PluginView{ID: id, Name: p.Name, Version: p.Version, Description: p.Description,
			Author: p.Author, Permissions: p.Permissions, State: state, Problem: problem})
	}
	h.mu.Unlock()
	for i := range out {
		out[i].Servers = h.serversWith(out[i].ID)
	}
	slices.SortFunc(out, func(a, b PluginView) int { return cmp.Compare(a.ID, b.ID) })
	return out
}

// OnServer lists a server's plugins as a person may see them: an admin all of
// them, others those whose tab they may open.
func (h *Host) OnServer(server string, user auth.Principal) []ServerPluginView {
	network := h.m.Hooks.NetworkOf(server)
	out := []ServerPluginView{}
	// Someone who may not use every server of the network is shown none.
	if !h.mayAll(user, network, auth.PermView) {
		return out
	}
	worlds := h.worlds(network)
	mayOpen := func(need auth.Permission) bool {
		return !slices.ContainsFunc(worlds, func(w string) bool { return !user.CanOn(w, need) })
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	for id, in := range h.installs[network] {
		prog := h.programs[id]
		if prog == nil {
			continue
		}
		v := ServerPluginView{Plugin: id, Name: prog.Name, Version: prog.Version, Enabled: in.Enabled,
			Permissions: prog.Permissions, Changed: h.pages[[2]string{network, id}]}
		switch {
		case !in.approved(prog):
			v.State, v.Problem = "approval", "The new version asks for more permissions. It does nothing here until an admin agrees."
		case !in.Enabled:
			v.State = "off"
		default:
			v.State, v.Problem = h.stateLocked(id)
		}
		if prog.Page != nil && mayOpen(prog.Page.Needs) && h.installedLocked(network, id) != nil {
			page := *prog.Page
			v.Page = &page
		}
		if v.Page != nil || user.Can(auth.PermManage) {
			out = append(out, v)
		}
	}
	slices.SortFunc(out, func(a, b ServerPluginView) int { return cmp.Compare(a.Plugin, b.Plugin) })
	return out
}

// openPage finds the running plugin whose page a person asks for.
// The network it returns is the one whose permission was checked, and the one
// to use for the rest of the request: a world can change network meanwhile.
func (h *Host) openPage(server, id string, user auth.Principal) (*pluginConn, string, error) {
	network := h.m.Hooks.NetworkOf(server)
	every := h.mayAll(user, network, auth.PermView)
	worlds := h.worlds(network) // takes the manager's lock, so before h.mu
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.installedLocked(network, id) == nil || h.programs[id].Page == nil {
		return nil, "", errNotInstalled
	}
	prog := h.programs[id]
	if !every || slices.ContainsFunc(worlds, func(w string) bool { return !user.CanOn(w, prog.Page.Needs) }) {
		return nil, "", apierr.New(403, "your account can't open this tab; ask an admin")
	}
	if p := h.procs[id]; p != nil && p.conn != nil {
		return p.conn, network, nil
	}
	_, problem := h.stateLocked(id)
	return nil, "", apierr.New(503, cmp.Or(problem, "the plugin isn't running yet; try again"))
}

// mayAct checks that a person may run an action: it is declared, and they have
// its permission on every server of the network. The plugin's process is taken
// at the same moment, so it is the one whose manifest was checked.
func (h *Host) mayAct(server, id, action string, user auth.Principal) (*pluginConn, *storedPlugin, string, error) {
	network := h.m.Hooks.NetworkOf(server)
	worlds := h.worlds(network) // takes the manager's lock, so before h.mu
	h.mu.Lock()
	defer h.mu.Unlock()
	prog := h.programs[id]
	var need auth.Permission
	if h.installedLocked(network, id) != nil {
		need = prog.Actions[action]
	}
	if need == "" {
		return nil, nil, "", apierr.New(404, "that plugin has no such action here")
	}
	if !slices.Contains(worlds, server) || slices.ContainsFunc(worlds, func(w string) bool { return !user.CanOn(w, need) }) {
		return nil, nil, "", apierr.New(403, "your account can't do that; ask an admin")
	}
	if p := h.procs[id]; p != nil && p.conn != nil {
		return p.conn, prog, network, nil
	}
	return nil, nil, "", apierr.New(503, "the plugin isn't running; try again")
}

// page asks for a page. The plugin is told what the person may do on every
// server of the network, so that it can leave out what they can't use.
func (h *Host) page(ctx context.Context, conn *pluginConn, user auth.Principal, network, server, view string) (pluginkit.Page, error) {
	var page pluginkit.Page
	err := conn.Ask(ctx, "page.get", pluginkit.PageRequest{Network: network, Server: server, View: view, Can: h.canAll(user, network)}, &page)
	return h.clean(page, network), err
}

// clean is CleanPage, without the sites of servers outside the network.
func (h *Host) clean(in pluginkit.Page, network string) pluginkit.Page {
	page, worlds := CleanPage(in), h.worlds(network)
	page.Blocks = slices.DeleteFunc(page.Blocks, func(b pluginkit.Block) bool {
		return b.Type == "site" && b.Server != "" && !slices.Contains(worlds, b.Server)
	})
	return page
}

func (h *Host) canAll(user auth.Principal, network string) []string {
	out := []string{}
	for _, perm := range personPermissions {
		if h.mayAll(user, network, perm) {
			out = append(out, string(perm))
		}
	}
	return out
}

func Routes(a *webapi.API, h *Host) {
	siteRoutes(a, h)
	a.Handle("GET /api/plugins", auth.PermManage, func(*webapi.Call) (any, error) { return h.list(), nil })
	a.Handle("GET /api/plugins/official", auth.PermManage, func(*webapi.Call) (any, error) { return h.release.official(), nil })
	a.Handle("POST /api/plugins/fetch", auth.PermManage, func(c *webapi.Call) (any, error) {
		var in struct {
			ID string `json:"id"`
		}
		if err := webapi.ReadJSON(c.R, &in); err != nil {
			return nil, err
		}
		all := h.release.official()
		i := slices.IndexFunc(all, func(p OfficialPlugin) bool { return p.ID == in.ID })
		if i < 0 {
			return nil, apierr.New(404, "no such official plugin")
		}
		c.Detail = in.ID
		c.LongAnswer()
		return h.fetch(c.R.Context(), all[i])
	})
	a.Handle(a.Large(pluginUploadRoute), auth.PermManage, func(c *webapi.Call) (any, error) {
		c.LongUpload()
		view, err := h.receive(http.MaxBytesReader(c.W, c.R.Body, maxPluginPackage+1), "")
		c.Detail = view.ID + " " + view.Version
		return view, err
	})
	a.Handle("POST /api/plugins", auth.PermManage, func(c *webapi.Call) (any, error) {
		var in struct {
			UploadID string `json:"uploadId"`
		}
		if err := webapi.ReadJSON(c.R, &in); err != nil {
			return nil, err
		}
		h.mu.Lock()
		if up := h.uploads[in.UploadID]; up != nil {
			c.Detail = up.manifest.ID + " " + up.manifest.Version
		}
		h.mu.Unlock()
		return nil, h.store(in.UploadID)
	})
	a.Handle("GET /api/plugins/{plugin}/log", auth.PermManage, func(c *webapi.Call) (any, error) {
		id := c.R.PathValue("plugin")
		h.mu.Lock()
		known, l := h.programs[id] != nil, h.logs[id]
		h.mu.Unlock()
		if !known {
			return nil, apierr.New(404, "no such plugin is stored")
		}
		if l == nil {
			return []string{}, nil
		}
		return l.All(), nil
	})

	h.m.ForServer(a, "GET /api/servers/{id}/plugins", auth.PermView, func(s *server.Server, c *webapi.Call) (any, error) {
		return h.OnServer(c.R.PathValue("id"), c.User), nil
	})
	h.m.ForServer(a, "POST /api/servers/{id}/plugins", auth.PermManage, func(s *server.Server, c *webapi.Call) (any, error) {
		var in struct {
			Plugin      string            `json:"plugin"`
			Permissions []auth.Permission `json:"permissions"`
		}
		if err := webapi.ReadJSON(c.R, &in); err != nil {
			return nil, err
		}
		c.Detail = Shown(in.Plugin, 40) + " with " + Shown(joinPermissions(in.Permissions), 100)
		return nil, h.install(c.R.PathValue("id"), in.Plugin, in.Permissions, c.User)
	})
	h.m.ForServer(a, "PATCH /api/servers/{id}/plugins/{plugin}", auth.PermManage, func(s *server.Server, c *webapi.Call) (any, error) {
		var in struct {
			Enabled *bool `json:"enabled"`
		}
		if err := webapi.ReadJSON(c.R, &in); err != nil {
			return nil, err
		}
		if in.Enabled == nil {
			return nil, apierr.Invalid("say whether it should be on or off")
		}
		id := c.R.PathValue("plugin")
		c.Detail = id + " off"
		if *in.Enabled {
			c.Detail = id + " on"
		}
		return nil, h.setEnabled(c.R.PathValue("id"), id, *in.Enabled, c.User)
	})
	h.m.ForServer(a, "DELETE /api/servers/{id}/plugins/{plugin}", auth.PermManage, func(s *server.Server, c *webapi.Call) (any, error) {
		c.Detail = c.R.PathValue("plugin")
		return nil, h.remove(c.R.PathValue("id"), c.Detail, c.User)
	})
	h.m.ForServer(a, "GET /api/servers/{id}/plugins/{plugin}/page", auth.PermView, func(s *server.Server, c *webapi.Call) (any, error) {
		server := c.R.PathValue("id")
		conn, network, err := h.openPage(server, c.R.PathValue("plugin"), c.User)
		if err != nil {
			return nil, err
		}
		c.LongAnswer()
		if err := conn.allow(c.User.Name); err != nil {
			return nil, err
		}
		return h.page(c.R.Context(), conn, c.User, network, server, Shown(c.R.URL.Query().Get("view"), 40))
	})
	// The route lets anyone signed in this far; the action's own permission,
	// from plugin.json, is checked before the plugin hears of it.
	h.m.ForServer(a, "POST /api/servers/{id}/plugins/{plugin}/actions/{action}", auth.PermView, func(s *server.Server, c *webapi.Call) (any, error) {
		server, id, action := c.R.PathValue("id"), c.R.PathValue("plugin"), c.R.PathValue("action")
		var in struct {
			Values map[string]any `json:"values"`
			View   string         `json:"view"` // the one it was on
		}
		// Read first: a body can take long to arrive, and what is checked after
		// it must still hold when the action is sent.
		if err := webapi.ReadJSON(c.R, &in); err != nil {
			return nil, err
		}
		conn, prog, network, err := h.mayAct(server, id, action, c.User)
		if err != nil {
			return nil, err
		}
		if err := conn.allow(c.User.Name); err != nil {
			return nil, err
		}
		// Not the values: one can be a token or a password.
		c.Detail = id + " " + action
		c.LongAnswer()
		var out pluginkit.ActionResult
		// Once sent, an action isn't taken back by closing the page.
		err = conn.Ask(context.WithoutCancel(c.R.Context()), "page.action", pluginkit.Action{
			Network: network, Server: server, View: Shown(in.View, 40), Action: action, Values: ButtonValues(in.Values), User: c.User.Name,
		}, &out)
		if err != nil {
			return nil, err
		}
		if out.Page != nil {
			// What an action answers with is a page, which has its own rule.
			page := h.clean(*out.Page, network)
			out.Page = &page
			if prog.Page == nil || !h.mayAll(c.User, network, prog.Page.Needs) {
				out.Page = nil
			}
		}
		out.Notice = Shown(out.Notice, 500)
		if out.Error != nil {
			out.Error = &pluginkit.FieldError{Field: Shown(out.Error.Field, 100), Message: Shown(out.Error.Message, 500)}
		}
		return out, nil
	})
}

func joinPermissions(list []auth.Permission) string {
	names := make([]string, len(list))
	for i, p := range list {
		names[i] = string(p)
	}
	return strings.Join(names, " ")
}

// fetch makes an official plugin wait to be added, like an upload. One this
// build carries is part of the panel itself. Otherwise it is downloaded from this
// release and checked against the list built into the panel.
func (h *Host) fetch(ctx context.Context, p OfficialPlugin) (PluginUploadView, error) {
	var none PluginUploadView
	if p.Problem != "" {
		return none, apierr.Conflict(p.Problem)
	}
	// Asked for again, the last one gives up its place, or closing the dialog a
	// few times would leave no room.
	h.mu.Lock()
	last := h.fetched[p.ID]
	h.mu.Unlock()
	if up := h.takeUpload(last); up != nil {
		os.RemoveAll(up.dir)
	}
	if h.release.bundles(p.ID) {
		f, err := h.release.Bundled.Open(p.ID + ".cwplugin")
		if err != nil {
			return none, err
		}
		defer f.Close()
		return h.received(f, "", p)
	}
	if err := os.MkdirAll(h.m.UploadsDir(), 0o700); err != nil {
		return none, err
	}
	dir, err := os.MkdirTemp(h.m.UploadsDir(), "fetch-")
	if err != nil {
		return none, err
	}
	defer os.RemoveAll(dir)
	dest := filepath.Join(dir, "package.cwplugin")
	url := h.officialBase + h.release.Version + "/" + p.ID + ".cwplugin"
	if err := h.m.Installer.DownloadLimited(ctx, url, dest, sha256.New(), p.SHA256, maxPluginPackage, func(int) {}); err != nil {
		return none, apierr.New(502, "the plugin could not be downloaded: "+err.Error())
	}
	f, err := os.Open(dest)
	if err != nil {
		return none, err
	}
	defer f.Close()
	return h.received(f, p.SHA256, p)
}

// received checks a package, and that it is the plugin that was asked for.
func (h *Host) received(body io.Reader, checksum string, p OfficialPlugin) (PluginUploadView, error) {
	var none PluginUploadView
	view, err := h.receive(body, checksum)
	if err != nil {
		return none, err
	}
	if view.ID != p.ID || view.Version != p.Version {
		if up := h.takeUpload(view.UploadID); up != nil {
			os.RemoveAll(up.dir)
		}
		return none, apierr.New(502, "that package is not the plugin that was asked for")
	}
	h.mu.Lock()
	h.fetched[p.ID] = view.UploadID
	h.mu.Unlock()
	return view, nil
}
