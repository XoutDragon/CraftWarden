package server

// The picture of a server. It is the server-icon.png players see in
// Minecraft's list of servers, so one a person put there shows up here too.

import (
	"bytes"
	"errors"
	"fmt"
	"image/png"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strconv"

	"craftwarden/internal/apierr"
	"craftwarden/internal/auth"
	"craftwarden/internal/system"
	"craftwarden/internal/webapi"
)

const (
	maxIconBytes = 1 << 20
	MaxIconSide  = 512 // pixels, for a picture of a network
	IconSide     = 64  // of a server's: Minecraft shows no other size
)

func (s *Server) iconPath() string { return filepath.Join(s.FilesDir(), "server-icon.png") }

// IconStamp changes whenever the picture does. It is "" where there is none.
func IconStamp(path string) string {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() == 0 || info.Size() > maxIconBytes {
		return ""
	}
	return strconv.FormatInt(info.ModTime().UnixNano(), 36) + "-" + strconv.FormatInt(info.Size(), 36)
}

// Icons are the servers with a picture this person may see, and its stamp.
func (m *Manager) Icons(user auth.Principal) map[string]string {
	out := map[string]string{}
	for _, s := range m.All() {
		if stamp := IconStamp(s.iconPath()); stamp != "" && user.Allows(s.ID()) {
			out[s.ID()] = stamp
		}
	}
	return out
}

var errNoIcon = apierr.New(404, "there is no picture")

// ReadIcon reads a picture that a mod or plugin may have written. Only a real
// PNG is passed on, never another file through a link.
func ReadIcon(path string) ([]byte, error) {
	if IconStamp(path) == "" {
		return nil, errNoIcon
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, errNoIcon
	}
	if c, err := png.DecodeConfig(bytes.NewReader(b)); err != nil || c.Width > MaxIconSide || c.Height > MaxIconSide {
		return nil, errNoIcon
	}
	return b, nil
}

// SendIcon answers with the picture at path, if it is one.
func SendIcon(c *webapi.Call, path string) {
	b, err := ReadIcon(path)
	if err != nil {
		webapi.WriteResult(c.W, nil, err)
		return
	}
	c.W.Header().Set("Content-Type", "image/png")
	// The page asks under a new address when the picture changes.
	c.W.Header().Set("Cache-Control", "private, max-age=86400")
	_, _ = c.W.Write(b)
}

// UploadedIcon reads a square PNG and writes it anew, without whatever else
// was in the file.
func UploadedIcon(r *http.Request, least, most int) ([]byte, error) {
	b, err := io.ReadAll(r.Body)
	if err != nil {
		if _, large := errors.AsType[*http.MaxBytesError](err); large {
			return nil, apierr.Invalid("the picture is too large; it can be up to 1 MB")
		}
		return nil, apierr.Invalid("the picture could not be read")
	}
	c, err := png.DecodeConfig(bytes.NewReader(b))
	if err != nil {
		return nil, apierr.Invalid("the picture has to be a PNG")
	}
	if c.Width != c.Height || c.Width < least || c.Width > most {
		if least == most {
			return nil, apierr.Invalid(fmt.Sprintf("the picture has to be %d by %d pixels", least, least))
		}
		return nil, apierr.Invalid(fmt.Sprintf("the picture has to be square, from %d to %d pixels", least, most))
	}
	img, err := png.Decode(bytes.NewReader(b))
	if err != nil {
		return nil, apierr.Invalid("the picture is damaged")
	}
	var out bytes.Buffer
	if err := png.Encode(&out, img); err != nil {
		return nil, err
	}
	if out.Len() > maxIconBytes {
		return nil, apierr.Invalid("the picture is too large; it can be up to 1 MB")
	}
	return out.Bytes(), nil
}

// setIcon keeps a picture, or removes it if b is nil. The server is held, so
// that a restore can't swap the files in between.
func (s *Server) setIcon(b []byte) error {
	return s.Hold(func(h Held) error {
		if err := h.Look().Keeps(); err != nil {
			return err
		}
		if b != nil {
			return system.WriteFileAtomic(s.iconPath(), b)
		}
		if err := os.Remove(s.iconPath()); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		return nil
	})
}

func iconRoutes(a *webapi.API, m *Manager) {
	a.Route("GET /api/servers/{id}/icon", auth.PermView, func(c *webapi.Call) {
		s := m.Get(c.R.PathValue("id"))
		if s == nil || !c.User.Allows(s.ID()) {
			webapi.WriteResult(c.W, nil, apierr.New(404, "server not found"))
			return
		}
		SendIcon(c, s.iconPath())
	})
	m.ForServer(a, "PUT /api/servers/{id}/icon", auth.PermConfig, func(s *Server, c *webapi.Call) (any, error) {
		b, err := UploadedIcon(c.R, IconSide, IconSide)
		if err != nil {
			return nil, err
		}
		return nil, s.setIcon(b)
	})
	m.ForServer(a, "DELETE /api/servers/{id}/icon", auth.PermConfig, func(s *Server, _ *webapi.Call) (any, error) {
		return nil, s.setIcon(nil)
	})
}
