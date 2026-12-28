package server

// The routes for the servers themselves.

import (
	"cmp"
	"fmt"
	"runtime"
	"slices"
	"strings"

	"craftwarden/internal/apierr"
	"craftwarden/internal/auth"
	"craftwarden/internal/platform"
	"craftwarden/internal/system"
	"craftwarden/internal/webapi"
)

// commonSettings are the lines of server.properties that a custom role's
// settings reach. None of them names a folder or a port, opens another way in,
// or changes who is let in as whom.
var commonSettings = map[string]bool{
	"allow-cheats": true, "gamemode": true, "difficulty": true, "hardcore": true, "pvp": true,
	"level-seed": true, "motd": true, "server-name": true, "max-players": true, "white-list": true,
	"allow-list": true, "view-distance": true, "simulation-distance": true, "tick-distance": true,
}

// ForServer adds a route for one server, which it looks up before calling fn.
// One the person may not see is not found.
func (m *Manager) ForServer(a *webapi.API, pattern string, need auth.Permission, fn func(s *Server, c *webapi.Call) (any, error)) {
	a.Handle(pattern, need, func(c *webapi.Call) (any, error) {
		id := c.R.PathValue("id")
		s := m.Get(id)
		if s == nil || !c.User.Allows(id) {
			return nil, apierr.New(404, "server not found")
		}
		return fn(s, c)
	})
}

// ViewsFor is the servers this person may see.
func (m *Manager) ViewsFor(user auth.Principal) []View {
	return slices.DeleteFunc(m.Views(), func(v View) bool { return !user.Allows(v.ID) })
}

func Routes(a *webapi.API, m *Manager) {
	a.Handle("GET /api/system", auth.PermView, func(*webapi.Call) (any, error) {
		return map[string]int{"memoryMB": system.TotalMemoryMB(), "cores": runtime.NumCPU()}, nil
	})
	a.Handle("GET /api/storage", auth.PermView, func(c *webapi.Call) (any, error) { return m.Storage(c.User), nil })
	a.Handle("GET /api/kinds", auth.PermView, func(*webapi.Call) (any, error) { return m.Installer.Kinds(), nil })
	a.Handle("GET /api/versions", auth.PermView, func(c *webapi.Call) (any, error) {
		from, err := m.Installer.Platform(cmp.Or(c.R.URL.Query().Get("kind"), platform.KindVanilla))
		if err != nil {
			return nil, err
		}
		return from.Versions(c.R.Context())
	})
	a.Handle("GET /api/servers", auth.PermView, func(c *webapi.Call) (any, error) { return m.ViewsFor(c.User), nil })
	a.Handle("POST /api/servers", auth.PermManage, func(c *webapi.Call) (any, error) {
		var in struct {
			Name     string      `json:"name"`
			Kind     string      `json:"kind"`
			Version  string      `json:"version"`
			MemoryMB int         `json:"memoryMB"`
			Geyser   bool        `json:"geyser"` // add Geyser and Floodgate once it is set up
			Pack     *PackChoice `json:"pack"`   // in place of kind and version
			Import   *struct {
				UploadID string `json:"uploadId"`
			} `json:"import"` // an existing server; kind only if it does not say
		}
		if err := webapi.ReadJSON(c.R, &in); err != nil {
			return nil, err
		}
		var v View
		var err error
		switch {
		case in.Import != nil:
			if in.Pack != nil || in.Geyser {
				return nil, apierr.Invalid("an imported server takes no modpack or Geyser; add them once it is set up")
			}
			c.LongAnswer()
			v, err = m.Hooks.CreateImported(c.R.Context(), Config{Name: in.Name, Kind: in.Kind, Version: in.Version, MemoryMB: in.MemoryMB}, in.Import.UploadID)
		case in.Pack == nil:
			if in.Geyser && !TakesGeyser(in.Kind) {
				return nil, apierr.Invalid("Geyser runs on Paper, Fabric and NeoForge servers, not on this type")
			}
			v, err = m.CreateFor(c.R.Context(), Config{Name: in.Name, Kind: in.Kind, Version: in.Version,
				MemoryMB: in.MemoryMB, WantsGeyser: in.Geyser}, nil)
		case in.Kind != "" || in.Version != "":
			return nil, apierr.Invalid("a modpack chooses the type and version; leave them out")
		case in.Geyser:
			return nil, apierr.Invalid("Geyser can't be added along with a modpack; turn on Bedrock players once it is set up")
		default:
			c.LongAnswer()
			v, err = m.Hooks.CreateFromPack(c.R.Context(), in.Name, *in.Pack, in.MemoryMB)
		}
		c.Detail = fmt.Sprintf("%s: %s, %s %s", v.ID, v.Name, v.Kind, v.Version)
		return v, err
	})
	m.ForServer(a, "PATCH /api/servers/{id}", auth.PermConfig, func(s *Server, c *webapi.Call) (any, error) {
		var in struct {
			Name     string `json:"name"`
			MemoryMB int    `json:"memoryMB"`
		}
		if err := webapi.ReadJSON(c.R, &in); err != nil {
			return nil, err
		}
		c.Detail = fmt.Sprintf("name %s, memory %d MB", in.Name, in.MemoryMB)
		// What a server may take of the computer is for admins.
		if in.MemoryMB != s.Config().MemoryMB && !c.User.Can(auth.PermManage) {
			return nil, apierr.New(403, "only an admin can change the memory limit")
		}
		return nil, s.Update(in.Name, in.MemoryMB)
	})
	m.ForServer(a, "PUT /api/servers/{id}/crash-restart", auth.PermSchedule, func(s *Server, c *webapi.Call) (any, error) {
		var in struct {
			Enabled bool `json:"enabled"`
		}
		if err := webapi.ReadJSON(c.R, &in); err != nil {
			return nil, err
		}
		c.Detail = map[bool]string{true: "on", false: "off"}[in.Enabled]
		return nil, s.SetCrashRestart(in.Enabled)
	})
	m.ForServer(a, "DELETE /api/servers/{id}", auth.PermManage, func(_ *Server, c *webapi.Call) (any, error) {
		return nil, m.Delete(c.R.PathValue("id"))
	})
	// The file can hold rcon.password, and names folders. Only an admin sees and
	// changes all of it; see commonSettings.
	m.ForServer(a, "GET /api/servers/{id}/properties", auth.PermConfig, func(s *Server, c *webapi.Call) (any, error) {
		props, err := s.Properties()
		if err == nil && !c.User.Can(auth.PermManage) {
			props = slices.DeleteFunc(props, func(p platform.Property) bool { return !commonSettings[p.Key] })
		}
		return props, err
	})
	m.ForServer(a, "PATCH /api/servers/{id}/properties", auth.PermConfig, func(s *Server, c *webapi.Call) (any, error) {
		var in []platform.Property
		if err := webapi.ReadJSON(c.R, &in); err != nil {
			return nil, err
		}
		// Only the names: a value can be a password.
		keys := []string{}
		for _, p := range in {
			if !commonSettings[p.Key] && !c.User.Can(auth.PermManage) {
				return nil, apierr.New(403, "only an admin can change that setting")
			}
			keys = append(keys, p.Key)
		}
		c.Detail = strings.Join(keys, ", ")
		res, err := s.SaveProperties(in)
		if err != nil || len(res.Applied)+len(res.Restart) == 0 {
			return nil, err // nothing is running, so there is nothing to tell
		}
		return res, nil
	})
	// Managing only: these decide what Java runs.
	m.ForServer(a, "GET /api/servers/{id}/jvm-args", auth.PermManage, func(s *Server, _ *webapi.Call) (any, error) {
		args, err := s.JVMArgs()
		return map[string]string{"args": args}, err
	})
	m.ForServer(a, "PUT /api/servers/{id}/jvm-args", auth.PermManage, func(s *Server, c *webapi.Call) (any, error) {
		var in struct {
			Args string `json:"args"`
		}
		if err := webapi.ReadJSON(c.R, &in); err != nil {
			return nil, err
		}
		// Only the names: a value can be a password.
		names := []string{}
		for _, a := range strings.Fields(in.Args) {
			name, _, _ := strings.Cut(a, "=")
			names = append(names, name)
		}
		c.Detail = CutLine(strings.Join(names, " "))
		return nil, s.SetJVMArgs(in.Args)
	})
	m.ForServer(a, "POST /api/servers/{id}/command", auth.PermCommand, func(s *Server, c *webapi.Call) (any, error) {
		var in struct {
			Command string `json:"command"`
		}
		if err := webapi.ReadJSON(c.R, &in); err != nil {
			return nil, err
		}
		c.Detail = SentCommand(in.Command)
		return nil, s.Command(in.Command)
	})
	for _, act := range []struct {
		name string
		need auth.Permission
		run  func(*Server) error
	}{
		{"install", auth.PermManage, (*Server).Install},
		{"eula", auth.PermManage, (*Server).AcceptEULA},
		{"start", auth.PermControl, func(s *Server) error { return s.Start() }},
		{"stop", auth.PermControl, func(s *Server) error { return s.Stop(false) }},
		{"restart", auth.PermControl, func(s *Server) error { return s.Stop(true) }},
		{"kill", auth.PermManage, (*Server).Kill},
	} {
		m.ForServer(a, "POST /api/servers/{id}/"+act.name, act.need, func(s *Server, _ *webapi.Call) (any, error) {
			return nil, act.run(s)
		})
	}
	iconRoutes(a, m)
}
