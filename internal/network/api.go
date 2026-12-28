package network

// Networks as the page sees them, and their routes.

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"craftwarden/internal/apierr"
	"craftwarden/internal/auth"
	"craftwarden/internal/content"
	"craftwarden/internal/extension"
	"craftwarden/internal/platform"
	"craftwarden/internal/server"
	"craftwarden/internal/webapi"
)

// NetworkWorld is one world of a network.
type NetworkWorld struct {
	Server   string   `json:"server"`
	Name     string   `json:"name"`
	Short    string   `json:"short"`
	Title    string   `json:"title"`
	Icon     string   `json:"icon"`
	Kind     string   `json:"kind"`
	State    string   `json:"state"`
	Players  []string `json:"players"`
	MemoryMB int      `json:"memoryMB"`
	Warnings []string `json:"warnings"`
}

// NetworkView is a network, of one world or several.
type NetworkView struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Version string `json:"version"`
	Port    int    `json:"port"` // where players connect
	// State is stopped, starting, running, partial, stopping or updating.
	State    string         `json:"state"`
	Step     string         `json:"step"`
	Message  string         `json:"message"`
	Worlds   []NetworkWorld `json:"worlds"`
	Players  []string       `json:"players"`
	MemoryMB int            `json:"memoryMB"` // every world and the proxy
	// CantLink says why a network of one world can't have another.
	CantLink      string       `json:"cantLink"`
	Menu          menuSettings `json:"menu"`
	MOTD          string       `json:"motd"` // with § codes; "" is the name
	MenuAvailable bool         `json:"menuAvailable"`
	Proxy         string       `json:"proxy"` // its version; "" before the first start
	// Group says to show it as a network: it has several worlds, or was made
	// as one.
	Group bool `json:"group"`
}

// playersNeed lists mods a player has to install to enter a world.
func (m *Networks) playersNeed(s *server.Server) []string {
	if s.Config().Kind != platform.KindFabric {
		return nil
	}
	records, err := m.mods.Of(s).ReadRecords()
	if err != nil {
		return nil
	}
	var names []string
	for _, r := range records {
		if r.ClientSide == "required" && r.ServerSide != "unsupported" &&
			r.ProjectID != content.FabricAPIProject && r.ProjectID != fabricProxyProject {
			names = append(names, r.Name)
		}
	}
	slices.Sort(names)
	return names
}

// Networks lists the networks a person may see, with the worlds they may see.
func (m *Networks) Networks(user auth.Principal) []NetworkView {
	out := []NetworkView{}
	seen := map[string]bool{}
	for _, s := range m.All() {
		id := m.Hooks.NetworkOf(s.ID())
		if seen[id] {
			continue
		}
		seen[id] = true
		if v, ok := m.network(id, user); ok {
			out = append(out, v)
		}
	}
	return out
}

func (m *Networks) network(id string, user auth.Principal) (NetworkView, bool) {
	worlds := m.members(id)
	if len(worlds) == 0 {
		return NetworkView{}, false
	}
	f := m.netFile(id)
	first := worlds[0].View()
	out := NetworkView{ID: id, Name: first.Name, Version: first.Version, Port: first.Port, State: "stopped",
		Worlds: []NetworkWorld{}, Players: []string{}, Menu: defaultMenu(), MenuAvailable: menuAvailable(first.Version)}
	if len(worlds) == 1 {
		f = nil
		if err := m.link.canLink(first.Kind, first.Version); err != nil {
			out.CantLink = err.Error()
		}
	}
	if name := worlds[0].Config().GroupName; len(worlds) == 1 && name != "" {
		out.Name, out.Group = name, true
	}
	if f != nil {
		out.Group = true
		out.Name, out.Port, out.Menu, out.MOTD = f.Name, f.Port, f.Menu, f.MOTD
		out.MemoryMB = proxyMemoryMB
		if f.Proxy != nil {
			out.Proxy = f.Proxy.Version
		}
	}
	up := 0
	for _, s := range worlds {
		v := s.View()
		out.MemoryMB += v.MemoryMB
		if v.State != server.StateStopped && v.State != server.StateCrashed && v.State != server.StateFailed {
			up++
		}
		if !user.Allows(v.ID) {
			continue
		}
		w := NetworkWorld{Server: v.ID, Name: v.Name, Title: v.Name, Kind: v.Kind, State: v.State,
			Players: v.Players, MemoryMB: v.MemoryMB, Warnings: []string{}}
		if f != nil && f.Worlds[v.ID] != nil {
			meta := f.Worlds[v.ID]
			w.Short, w.Title, w.Icon = meta.Short, meta.Title, meta.Icon
		}
		if f != nil {
			if need := m.playersNeed(s); len(need) > 0 {
				w.Warnings = append(w.Warnings, "Players without these mods can't enter: "+strings.Join(need, ", "))
			}
			if v.Version != first.Version {
				w.Warnings = append(w.Warnings, "Has Minecraft "+v.Version+", not "+first.Version+". The network won't start until they match.")
			}
		}
		out.Players = append(out.Players, v.Players...)
		out.Worlds = append(out.Worlds, w)
		if len(worlds) == 1 {
			out.State = v.State
		}
	}
	if len(out.Worlds) == 0 {
		return out, false
	}
	// A step or a failure can name any world.
	all := len(out.Worlds) == len(worlds)
	slices.Sort(out.Players)
	out.Players = slices.Compact(out.Players)
	if f == nil {
		return out, true
	}
	if up > 0 {
		out.State = "partial"
	}
	m.mu.Lock()
	job, proxy := m.jobs[id], m.proxyOf[id]
	out.Message = m.messages[id]
	if job != nil {
		out.Step = job.step
		out.State = map[string]string{"start": "starting", "stop": "stopping", "restart": "stopping", "update": "updating", "proxy": "updating"}[job.kind]
	}
	m.mu.Unlock()
	if proxy != nil && job == nil {
		switch _, state := proxy.Running(); state {
		case server.StateRunning:
			out.State = "running"
		case server.StateStarting:
			out.State = "starting"
		case server.StateCrashed:
			why := m.link.label() + " stopped unexpectedly; its console says why"
			if proxy.ComingBack() {
				why += ". It starts again in a moment"
			}
			out.Message = cmp.Or(out.Message, why)
		}
	}
	if !all {
		out.Step, out.Message = "", ""
	}
	return out, true
}

// networkFor finds a network and checks that the person may do what takes need
// to every one of its worlds.
func (m *Networks) networkFor(id string, user auth.Principal, need auth.Permission) ([]*server.Server, error) {
	worlds := m.members(id)
	if len(worlds) == 0 || !slices.ContainsFunc(worlds, func(s *server.Server) bool { return user.Allows(s.ID()) }) {
		return nil, apierr.New(404, "network not found")
	}
	if need == auth.PermView {
		return worlds, nil
	}
	if slices.ContainsFunc(worlds, func(s *server.Server) bool { return !user.CanOn(s.ID(), need) }) {
		return nil, apierr.New(403, "your account can't do that; ask an admin")
	}
	return worlds, nil
}

// NetworkChange renames a network, moves where players connect and reorders it.
type NetworkChange struct {
	Name  *string  `json:"name"`
	Port  *int     `json:"port"`
	Order []string `json:"order"` // the first is where players arrive
}

func (m *Networks) changeNetwork(id string, in NetworkChange) error {
	m.change.Lock()
	defer m.change.Unlock()
	f := m.netFile(id)
	if f == nil {
		return apierr.Conflict("this network has one world")
	}
	if m.busy(id) {
		return apierr.Conflict("the network is busy; try again in a moment")
	}
	if in.Name != nil {
		name, err := server.CleanName(*in.Name)
		if err != nil {
			return err
		}
		f.Name = name
	}
	if in.Port != nil && *in.Port != f.Port {
		if *in.Port < 1024 || *in.Port > 65535 {
			return apierr.Invalid("the port must be a number from 1024 to 65535")
		}
		if m.proxyUp(id) {
			return apierr.Conflict("stop the network to change its port")
		}
		if m.PortsInUse()[*in.Port] {
			return apierr.Conflict(fmt.Sprintf("port %d is used by another server", *in.Port))
		}
		f.Port = *in.Port
	}
	if in.Order != nil {
		have := slices.Sorted(slices.Values(f.Order))
		if !slices.Equal(have, slices.Sorted(slices.Values(in.Order))) {
			return apierr.Invalid("the order has to name each world once")
		}
		if in.Order[0] != f.Order[0] && m.proxyUp(id) {
			return apierr.Conflict("stop the network to change where players arrive")
		}
		f.Order = in.Order
	}
	if err := m.saveNetFile(id, f); err != nil {
		return err
	}
	if in.Name != nil && f.MOTD == "" {
		m.tellProxy(id)
	}
	m.Hub.Notify()
	return nil
}

func (m *Networks) changeWorld(id, serverID string, short, title, icon *string) error {
	m.change.Lock()
	defer m.change.Unlock()
	f := m.netFile(id)
	if f == nil || f.Worlds[serverID] == nil {
		return apierr.New(404, "that world is not in this network")
	}
	w := f.Worlds[serverID]
	if short != nil && *short != w.Short {
		if !shortName.MatchString(*short) {
			return apierr.Invalid("a short name is 1 to 16 of the letters a to z, digits, - and _")
		}
		for _, other := range f.Worlds {
			if other.Short == *short {
				return apierr.Conflict("another world already has that short name")
			}
		}
		if m.proxyUp(id) {
			return apierr.Conflict("stop the network to change a short name")
		}
		w.Short = *short
	}
	if title != nil {
		name, err := server.CleanName(*title)
		if err != nil {
			return err
		}
		w.Title = name
	}
	if icon != nil {
		if !slices.Contains(menuIcons, *icon) {
			return apierr.Invalid("choose an icon from the list")
		}
		w.Icon = *icon
	}
	if err := m.saveNetFile(id, f); err != nil {
		return err
	}
	m.Hub.Notify()
	return nil
}

func (m *Networks) setMenu(id string, menu menuSettings) error {
	m.change.Lock()
	defer m.change.Unlock()
	f := m.netFile(id)
	if f == nil {
		return apierr.Conflict("this network has one world")
	}
	menu.Title, menu.Text = strings.TrimSpace(menu.Title), strings.TrimSpace(menu.Text)
	if menu.Title == "" || utf8.RuneCountInString(menu.Title) > 60 || utf8.RuneCountInString(menu.Text) > 500 {
		return apierr.Invalid("the menu needs a title of up to 60 characters, and text of up to 500")
	}
	f.Menu = menu
	if err := m.saveNetFile(id, f); err != nil {
		return err
	}
	m.Hub.Notify()
	return nil
}

// JoinPreview says what adding a server would change, before it is done.
type JoinPreview struct {
	Problem string   `json:"problem"` // why it can't be added
	Changes []string `json:"changes"`
	Shared  []string `json:"shared"`  // plugins of the network, which will cover the world
	Both    []string `json:"both"`    // the world has them too; the network's settings win
	Joining []string `json:"joining"` // only the world has them
}

func (m *Networks) joinPreview(network, serverID string) (JoinPreview, error) {
	out := JoinPreview{Changes: []string{}, Shared: []string{}, Both: []string{}, Joining: []string{}}
	worlds := m.members(network)
	if len(worlds) == 0 {
		return out, apierr.New(404, "network not found")
	}
	first := worlds[0].View()
	if len(worlds) == 1 {
		out.Changes = append(out.Changes, fmt.Sprintf("Velocity starts in front of the worlds, on port %d. %s's players keep their address.", first.Port, first.Name))
		if first.State != server.StateStopped && first.State != server.StateCrashed {
			out.Changes = append(out.Changes, first.Name+" has to stop first.")
		}
	}
	own := []string{}
	if serverID != "" {
		s := m.Get(serverID)
		if s == nil {
			return out, apierr.New(404, "server not found")
		}
		v := s.View()
		out.Changes = append(out.Changes, fmt.Sprintf("%s's own address, port %d, stops working. Players reach it through the network.", v.Name, v.Port))
		if err := m.link.canLink(v.Kind, v.Version); err != nil {
			out.Problem = err.Error()
		} else if v.Version != first.Version {
			out.Problem = fmt.Sprintf("%s has Minecraft %s and the network %s; all worlds need the same version", v.Name, v.Version, first.Version)
		} else if len(m.members(v.Network)) > 1 {
			out.Problem = v.Name + " is already in a network"
		}
		own = m.plugins.InstalledOn(v.Network)
	}
	for _, id := range m.plugins.InstalledOn(network) {
		out.Shared = append(out.Shared, id)
	}
	for _, id := range own {
		if slices.Contains(out.Shared, id) {
			out.Both = append(out.Both, id)
		} else {
			out.Joining = append(out.Joining, id)
		}
	}
	return out, nil
}

func Routes(a *webapi.API, networks *Networks) {
	a.Worlds = func(id string) []string {
		var ids []string
		for _, s := range networks.members(id) {
			ids = append(ids, s.ID())
		}
		return ids
	}
	// onNetwork checks the permission on every world before fn.
	onNetwork := func(pattern string, need auth.Permission, fn func(id string, c *webapi.Call) (any, error)) {
		a.Handle(pattern, need, func(c *webapi.Call) (any, error) {
			id := c.R.PathValue("id")
			if _, err := networks.networkFor(id, c.User, need); err != nil {
				return nil, err
			}
			return fn(id, c)
		})
	}
	may := func(c *webapi.Call, id string, need auth.Permission) func() error {
		return func() error { _, err := networks.networkFor(id, c.User, need); return err }
	}

	a.Handle("GET /api/networks", auth.PermView, func(c *webapi.Call) (any, error) { return networks.Networks(c.User), nil })
	onNetwork("PATCH /api/networks/{id}", auth.PermManage, func(id string, c *webapi.Call) (any, error) {
		var in NetworkChange
		if err := webapi.ReadJSON(c.R, &in); err != nil {
			return nil, err
		}
		return nil, networks.changeNetwork(id, in)
	})
	onNetwork("POST /api/networks/{id}/start", auth.PermControl, func(id string, c *webapi.Call) (any, error) {
		return nil, networks.StartNetwork(id, may(c, id, auth.PermControl))
	})
	onNetwork("POST /api/networks/{id}/stop", auth.PermControl, func(id string, c *webapi.Call) (any, error) {
		return nil, networks.StopNetwork(id)
	})
	onNetwork("POST /api/networks/{id}/restart", auth.PermControl, func(id string, c *webapi.Call) (any, error) {
		return nil, networks.RestartNetwork(id, may(c, id, auth.PermControl))
	})
	onNetwork("DELETE /api/networks/{id}", auth.PermManage, func(id string, _ *webapi.Call) (any, error) {
		return nil, networks.DeleteNetwork(id)
	})
	onNetwork("POST /api/networks/{id}/velocity", auth.PermManage, func(id string, c *webapi.Call) (any, error) {
		return nil, networks.UpdateProxy(id)
	})
	onNetwork("POST /api/networks/{id}/secret", auth.PermManage, func(id string, c *webapi.Call) (any, error) {
		networks.change.Lock()
		defer networks.change.Unlock()
		if networks.netFile(id) == nil {
			return nil, apierr.Conflict("this network has one world")
		}
		worlds := networks.members(id)
		if networks.busy(id) || networks.proxyUp(id) || slices.ContainsFunc(worlds, func(s *server.Server) bool { up, _ := s.Running(); return up }) {
			return nil, apierr.Conflict("stop the network first")
		}
		return nil, networks.newSecret(id)
	})
	a.Handle("GET /api/networks/{id}/console", auth.PermView, func(c *webapi.Call) (any, error) {
		id := c.R.PathValue("id")
		// The proxy's console names every player of every world.
		worlds, err := networks.networkFor(id, c.User, auth.PermView)
		if err != nil {
			return nil, err
		}
		if slices.ContainsFunc(worlds, func(s *server.Server) bool { return !c.User.Allows(s.ID()) }) {
			return nil, apierr.New(403, "your account can't do that; ask an admin")
		}
		lines := []string{}
		if len(worlds) > 1 {
			if got, _ := networks.proxy(id).LinesFrom(0); got != nil {
				lines = got
			}
		}
		return lines, nil
	})
	a.Handle("POST /api/networks", auth.PermManage, func(c *webapi.Call) (any, error) {
		var in struct {
			Name  string   `json:"name"`
			World NewWorld `json:"world"`
		}
		if err := webapi.ReadJSON(c.R, &in); err != nil {
			return nil, err
		}
		v, err := networks.CreateNetwork(c.R.Context(), in.Name, in.World)
		c.Detail = v.ID + ": " + extension.Shown(in.Name, 40)
		return v, err
	})
	onNetwork("GET /api/networks/{id}/join", auth.PermManage, func(id string, c *webapi.Call) (any, error) {
		server := c.R.URL.Query().Get("server")
		if server != "" && !c.User.Allows(server) {
			return nil, apierr.New(404, "server not found")
		}
		return networks.joinPreview(id, server)
	})
	onNetwork("POST /api/networks/{id}/worlds", auth.PermManage, func(id string, c *webapi.Call) (any, error) {
		var in struct {
			Server string        `json:"server"`
			Create *NewWorld     `json:"create"`
			Upload *UploadChoice `json:"upload"`
			joinChoice
		}
		if err := webapi.ReadJSON(c.R, &in); err != nil {
			return nil, err
		}
		c.LongAnswer()
		if in.Create != nil {
			v, err := networks.addNewWorld(id, *in.Create, in.joinChoice)
			c.Detail = "new world " + extension.Shown(in.Create.Name, 40) + " " + v.ID
			return v, err
		}
		if in.Upload != nil {
			v, err := networks.addUploadedWorld(id, *in.Upload, in.joinChoice)
			c.Detail = "uploaded world " + extension.Shown(in.Upload.Name, 40) + " " + v.ID
			return v, err
		}
		if !c.User.Allows(in.Server) {
			return nil, apierr.New(404, "server not found")
		}
		c.Detail = extension.Shown(in.Server, 40)
		return nil, networks.join(id, in.Server, in.joinChoice, false)
	})
	onNetwork("PATCH /api/networks/{id}/worlds/{server}", auth.PermManage, func(id string, c *webapi.Call) (any, error) {
		var in struct {
			Short *string `json:"short"`
			Title *string `json:"title"`
			Icon  *string `json:"icon"`
		}
		if err := webapi.ReadJSON(c.R, &in); err != nil {
			return nil, err
		}
		c.Detail = c.R.PathValue("server")
		return nil, networks.changeWorld(id, c.R.PathValue("server"), in.Short, in.Title, in.Icon)
	})
	onNetwork("DELETE /api/networks/{id}/worlds/{server}", auth.PermManage, func(id string, c *webapi.Call) (any, error) {
		var copied []string
		if list := c.R.URL.Query().Get("copy"); list != "" {
			copied = strings.Split(list, ",")
		}
		server := c.R.PathValue("server")
		c.Detail = server
		if err := networks.leave(id, server, copied); err != nil || c.R.URL.Query().Get("files") != "delete" {
			return nil, err
		}
		c.Detail += ", and deleted it"
		return nil, networks.Delete(server)
	})
	onNetwork("PUT /api/networks/{id}/menu", auth.PermManage, func(id string, c *webapi.Call) (any, error) {
		var in menuSettings
		if err := webapi.ReadJSON(c.R, &in); err != nil {
			return nil, err
		}
		return nil, networks.setMenu(id, in)
	})
	onNetwork("PUT /api/networks/{id}/motd", auth.PermManage, func(id string, c *webapi.Call) (any, error) {
		var in struct {
			MOTD string `json:"motd"`
		}
		if err := webapi.ReadJSON(c.R, &in); err != nil {
			return nil, err
		}
		shown, err := networks.setMOTD(id, in.MOTD)
		return struct {
			Shown bool `json:"shown"` // players see it already
		}{shown}, err
	})
	onNetwork("POST /api/networks/{id}/updates/check", auth.PermContent, func(id string, c *webapi.Call) (any, error) {
		var in struct {
			Version string `json:"version"`
		}
		if err := webapi.ReadJSON(c.R, &in); err != nil {
			return nil, err
		}
		c.LongAnswer()
		return networks.CheckNetworkUpdate(c.R.Context(), id, in.Version)
	})
	onNetwork("POST /api/networks/{id}/updates", auth.PermContent, func(id string, c *webapi.Call) (any, error) {
		var in struct {
			Version string                  `json:"version"`
			Worlds  []extension.WorldChoice `json:"worlds"`
		}
		if err := webapi.ReadJSON(c.R, &in); err != nil {
			return nil, err
		}
		c.Detail = extension.Shown(in.Version, 40)
		return nil, networks.UpdateNetwork(id, in.Version, in.Worlds, may(c, id, auth.PermContent))
	})

	a.Handle("GET /api/menu-icons", auth.PermView, func(*webapi.Call) (any, error) { return menuIcons, nil })
	iconRoutes(a, networks)
}

// Summary is what AI agents read.
func (m *Networks) Summary(who auth.Principal) []NetworkView {
	return m.Networks(who)
}
