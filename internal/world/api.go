package world

import (
	"fmt"
	"net/http"
	"os"
	"strconv"

	"craftwarden/internal/apierr"
	"craftwarden/internal/auth"
	"craftwarden/internal/server"
	"craftwarden/internal/webapi"
)

const (
	uploadRoute     = "POST /api/world-uploads"
	uploadFileRoute = "POST /api/world-uploads/{upload}/files"
	serverRoute     = "POST /api/server-imports"
)

// Routes are for uploading a world and for the World tab. A network adds an
// uploaded world through a route of its own.
func Routes(a *webapi.API, m *Uploads) {
	m.ForServer(a, "GET /api/servers/{id}/world", auth.PermView, func(s *server.Server, _ *webapi.Call) (any, error) {
		return m.Of(s)
	})
	// Managing only, as for a datapack: a map's functions run commands.
	m.ForServer(a, "POST /api/servers/{id}/world", auth.PermManage, func(s *server.Server, c *webapi.Call) (any, error) {
		var in Choice
		if err := webapi.ReadJSON(c.R, &in); err != nil {
			return nil, err
		}
		c.Detail = shown(in.World)
		return nil, m.Import(s, in)
	})

	a.Handle("GET /api/worlds/search", auth.PermManage, func(c *webapi.Call) (any, error) {
		q := c.R.URL.Query()
		offset := 0
		if v := q.Get("offset"); v != "" {
			var err error
			if offset, err = strconv.Atoi(v); err != nil || offset < 0 {
				return nil, apierr.Invalid("offset has to be a number")
			}
		}
		return m.Search(c.R.Context(), q.Get("q"), q.Get("version"), offset)
	})
	// A world for this server from CurseForge, which then waits as an upload.
	m.ForServer(a, "POST /api/servers/{id}/world/fetch", auth.PermManage, func(s *server.Server, c *webapi.Call) (any, error) {
		var in struct {
			ProjectID string `json:"projectId"`
		}
		if err := webapi.ReadJSON(c.R, &in); err != nil {
			return nil, err
		}
		c.Detail = shorten(in.ProjectID, 20)
		c.LongUpload()
		return m.Fetch(c.R.Context(), in.ProjectID, s)
	})

	a.Handle(a.Large(uploadRoute), auth.PermManage, func(c *webapi.Call) (any, error) {
		c.LongUpload()
		return m.ReceiveZip(http.MaxBytesReader(c.W, c.R.Body, m.Limits.Packed+1))
	})
	// A folder arrives one file at a time.
	for pattern, lenient := range map[string]bool{"POST /api/world-uploads/folder": false, "POST /api/server-imports/folder": true} {
		a.Handle(pattern, auth.PermManage, func(*webapi.Call) (any, error) {
			id, u, err := m.begin()
			if err != nil {
				return nil, err
			}
			u.lenient = lenient
			m.release(u)
			return map[string]string{"uploadId": id}, nil
		})
	}
	a.Handle(a.Large(uploadFileRoute), auth.PermManage, func(c *webapi.Call) (any, error) {
		c.LongUpload()
		id := c.R.PathValue("upload")
		u, err := m.take(id, false)
		if err != nil {
			return nil, err
		}
		root, err := os.OpenRoot(u.dir)
		if err == nil {
			err = m.addFile(root, u, c.R.URL.Query().Get("path"), c.R.Body)
			root.Close()
		}
		if err != nil {
			m.Drop(id)
			return nil, err
		}
		m.release(u)
		return nil, nil
	})
	// A whole server from elsewhere, for POST /api/servers. The files of a
	// folder arrive as a world's do.
	a.Handle(a.Large(serverRoute), auth.PermManage, func(c *webapi.Call) (any, error) {
		c.LongUpload()
		return m.ReceiveServer(http.MaxBytesReader(c.W, c.R.Body, m.Limits.Packed+1))
	})
	a.Handle("POST /api/server-imports/{upload}/done", auth.PermManage, func(c *webapi.Call) (any, error) {
		id := c.R.PathValue("upload")
		u, err := m.take(id, false)
		if err != nil {
			return nil, err
		}
		return m.done(id, u)
	})
	// Those on this computer. A list changes nothing, so it is not logged.
	a.Handle("POST /api/server-imports/look", auth.PermManage, func(c *webapi.Call) (any, error) {
		var in struct {
			Path string `json:"path"`
		}
		if err := webapi.ReadJSON(c.R, &in); err != nil {
			return nil, err
		}
		c.Unchanged = true
		c.LongAnswer()
		return m.ServersIn(c.R.Context(), in.Path)
	})
	a.Handle("POST /api/server-imports/copy", auth.PermManage, func(c *webapi.Call) (any, error) {
		var in struct {
			Path string `json:"path"`
		}
		if err := webapi.ReadJSON(c.R, &in); err != nil {
			return nil, err
		}
		c.Detail = shorten(in.Path, 200)
		return m.BringOne(in.Path)
	})
	a.Handle("POST /api/server-imports/all", auth.PermManage, func(c *webapi.Call) (any, error) {
		var in struct {
			Servers  []Wanted `json:"servers"`
			MemoryMB int      `json:"memoryMB"`
		}
		if err := webapi.ReadJSON(c.R, &in); err != nil {
			return nil, err
		}
		c.Detail = fmt.Sprintf("%d servers", len(in.Servers))
		if len(in.Servers) == 1 {
			c.Detail = shorten(in.Servers[0].Path, 200)
		}
		c.LongAnswer()
		return m.BringAll(c.R.Context(), in.Servers, in.MemoryMB)
	})
	a.Handle("GET /api/server-imports", auth.PermManage, func(*webapi.Call) (any, error) {
		if v := m.Bringing(); v != nil {
			return v, nil
		}
		return nil, nil
	})
	a.Handle("DELETE /api/server-imports", auth.PermManage, func(c *webapi.Call) (any, error) {
		v := m.Bringing()
		c.Unchanged = v == nil || !v.Running
		m.StopBringing()
		return nil, nil
	})
	a.Handle("POST /api/world-uploads/{upload}/done", auth.PermManage, func(c *webapi.Call) (any, error) {
		id := c.R.PathValue("upload")
		u, err := m.take(id, false)
		if err != nil {
			return nil, err
		}
		return m.finish(id, u)
	})
}
