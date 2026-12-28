package files

import (
	"mime"
	"net/http"
	"path"
	"strconv"

	"craftwarden/internal/apierr"
	"craftwarden/internal/auth"
	"craftwarden/internal/server"
	"craftwarden/internal/webapi"
)

const (
	readRoute     = "GET /api/servers/{id}/files/text"
	textRoute     = "PUT /api/servers/{id}/files/text"
	uploadRoute   = "POST /api/servers/{id}/files/upload"
	downloadRoute = "GET /api/servers/{id}/files/download"
	// JSON writes a character in up to six.
	maxTextBody = 6*maxText + 64<<10
)

// Routes are all for managing only: the files hold passwords, and changing them
// decides what runs. No token for an AI agent can have that.
func Routes(a *webapi.API, m *server.Manager) {
	m.ForServer(a, "GET /api/servers/{id}/files", auth.PermFiles, func(s *server.Server, c *webapi.Call) (any, error) {
		return List(s, c.R.URL.Query().Get("path"))
	})
	m.ForServer(a, readRoute, auth.PermFiles, func(s *server.Server, c *webapi.Call) (any, error) {
		p := c.R.URL.Query().Get("path")
		text, err := Read(s, p)
		if err == nil {
			err = noteRead(a, c, readRoute, p)
			if err != nil {
				return nil, err
			}
		}
		return text, err
	})
	m.ForServer(a, a.Large(textRoute), auth.PermFiles, func(s *server.Server, c *webapi.Call) (any, error) {
		c.R.Body = http.MaxBytesReader(c.W, c.R.Body, maxTextBody)
		var in struct {
			Path    string `json:"path"`
			Text    string `json:"text"`
			Version string `json:"version"`
		}
		if err := webapi.ReadJSON(c.R, &in); err != nil {
			return nil, err
		}
		c.Detail = apierr.Shorten(in.Path, 300)
		saved, err := Save(m, s, in.Path, in.Text, in.Version)
		return map[string]string{"version": saved.Version}, err
	})
	a.Route(downloadRoute, auth.PermFiles, func(c *webapi.Call) { download(a, m, c) })
	m.ForServer(a, a.Large(uploadRoute), auth.PermFiles, func(s *server.Server, c *webapi.Call) (any, error) {
		c.LongUpload()
		q := c.R.URL.Query()
		replace, _ := strconv.ParseBool(q.Get("replace"))
		sum, err := Upload(m, s, q.Get("path"), replace, http.MaxBytesReader(c.W, c.R.Body, maxUpload+1))
		c.Detail = apierr.Shorten(q.Get("path"), 300) + " sha512 " + sum
		return nil, err
	})
	m.ForServer(a, "POST /api/servers/{id}/files/folder", auth.PermFiles, func(s *server.Server, c *webapi.Call) (any, error) {
		var in struct {
			Path string `json:"path"`
		}
		if err := webapi.ReadJSON(c.R, &in); err != nil {
			return nil, err
		}
		c.Detail = apierr.Shorten(in.Path, 300)
		return nil, MakeFolder(m, s, in.Path)
	})
	m.ForServer(a, "PATCH /api/servers/{id}/files", auth.PermFiles, func(s *server.Server, c *webapi.Call) (any, error) {
		var in struct {
			From string `json:"from"`
			To   string `json:"to"`
		}
		if err := webapi.ReadJSON(c.R, &in); err != nil {
			return nil, err
		}
		c.Detail = apierr.Shorten(in.From, 300) + " to " + apierr.Shorten(in.To, 300)
		return nil, Move(m, s, in.From, in.To)
	})
	m.ForServer(a, "DELETE /api/servers/{id}/files", auth.PermFiles, func(s *server.Server, c *webapi.Call) (any, error) {
		p := c.R.URL.Query().Get("path")
		c.Detail = apierr.Shorten(p, 300)
		return nil, Delete(m, s, p)
	})
}

// noteRead records who saw a file, as files can hold passwords.
func noteRead(a *webapi.API, c *webapi.Call, route, p string) error {
	return a.NoteRead(c, route, c.R.PathValue("id"), apierr.Shorten(p, 300))
}

// download sends a file as it is. It is never shown by the browser, whatever it
// holds: a web page among the files would otherwise run as part of the panel.
func download(a *webapi.API, m *server.Manager, c *webapi.Call) {
	id, p := c.R.PathValue("id"), c.R.URL.Query().Get("path")
	s := m.Get(id)
	if s == nil || !c.User.Allows(id) {
		webapi.WriteResult(c.W, nil, apierr.New(404, "server not found"))
		return
	}
	f, info, err := Open(s, p)
	if err != nil {
		if webapi.IsFileError(err) {
			err = apierr.New(500, "the file could not be read")
		}
		webapi.WriteResult(c.W, nil, err)
		return
	}
	defer f.Close()
	if c.R.Method == http.MethodGet {
		if err := noteRead(a, c, downloadRoute, p); err != nil {
			webapi.WriteResult(c.W, nil, err)
			return
		}
	}
	name := mime.FormatMediaType("attachment", map[string]string{"filename": path.Base(p)})
	if name == "" {
		name = "attachment"
	}
	c.W.Header().Set("Content-Type", "application/octet-stream")
	c.W.Header().Set("Content-Disposition", name)
	http.ServeContent(a.Steady(c.W), c.R, "", info.ModTime(), f)
}
