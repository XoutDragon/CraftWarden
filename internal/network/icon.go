package network

// The picture of a network, if it was given one. Without, the page shows those
// of its servers together.

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"

	"craftwarden/internal/apierr"
	"craftwarden/internal/auth"
	"craftwarden/internal/server"
	"craftwarden/internal/system"
	"craftwarden/internal/webapi"
)

func (m *Networks) iconPath(id string) string { return filepath.Join(m.netDir(id), "icon.png") }

// Icons are the networks with a picture this person may see, and its stamp.
func (m *Networks) Icons(user auth.Principal) map[string]string {
	out := map[string]string{}
	for _, n := range m.Networks(user) {
		if stamp := server.IconStamp(m.iconPath(n.ID)); stamp != "" && n.Group {
			out[n.ID] = stamp
		}
	}
	return out
}

func removeFile(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

func iconRoutes(a *webapi.API, m *Networks) {
	a.Route("GET /api/networks/{id}/icon", auth.PermView, func(c *webapi.Call) {
		id := c.R.PathValue("id")
		if _, err := m.networkFor(id, c.User, auth.PermView); err != nil {
			webapi.WriteResult(c.W, nil, err)
			return
		}
		server.SendIcon(c, m.iconPath(id))
	})
	// change runs fn while the network can't come to an end.
	change := func(c *webapi.Call, fn func(path string) error) error {
		m.change.Lock()
		defer m.change.Unlock()
		id := c.R.PathValue("id")
		if _, err := m.networkFor(id, c.User, auth.PermManage); err != nil {
			return err
		}
		if n, _ := m.network(id, c.User); !n.Group {
			return apierr.Conflict("this server is not in a network")
		}
		if err := fn(m.iconPath(id)); err != nil {
			return err
		}
		m.tellProxy(id)
		return nil
	}
	a.Handle("PUT /api/networks/{id}/icon", auth.PermManage, func(c *webapi.Call) (any, error) {
		b, err := server.UploadedIcon(c.R, server.IconSide, server.MaxIconSide)
		if err != nil {
			return nil, err
		}
		return nil, change(c, func(path string) error {
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				return err
			}
			return system.WriteFileAtomic(path, b)
		})
	})
	a.Handle("DELETE /api/networks/{id}/icon", auth.PermManage, func(c *webapi.Call) (any, error) {
		return nil, change(c, func(path string) error {
			return removeFile(path)
		})
	})
}
