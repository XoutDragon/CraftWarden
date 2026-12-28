// Package branding is what an admin made of the panel's looks: its name, its
// logo and the picture behind the sign-in page.
//
// All three are shown to anyone who can reach the panel, before they sign in.
// So a picture is never kept as it was sent: it is decoded, checked and written
// anew, which leaves nothing in the file but its pixels.
package branding

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"image/jpeg"
	"image/png"
	"io"
	"io/fs"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"craftwarden/internal/apierr"
	"craftwarden/internal/auth"
	"craftwarden/internal/system"
	"craftwarden/internal/webapi"
)

// DefaultName is the panel's until it is given another.
const DefaultName = "CraftWarden"

const maxName = 32 // characters

// picture is one of the two a panel can be given.
type picture struct {
	file, kind string
	side       int   // the longest either side may be, in pixels
	bytes      int64 // the most it may take, both as sent and as kept
}

var (
	logo       = picture{"logo.png", "image/png", 512, 2 << 20}
	background = picture{"background.jpg", "image/jpeg", 2560, 8 << 20}
)

// Branding keeps it in a folder of its own.
type Branding struct {
	dir string

	mu   sync.Mutex // held for every change, and while a picture is decoded
	name string     // "" for the default
}

// New reads what was set. If that is damaged the panel has its own looks
// again, which is no reason not to start.
func New(dir string) *Branding {
	b := &Branding{dir: dir}
	var saved struct {
		Name string `json:"name"`
	}
	raw, err := os.ReadFile(b.path("branding.json"))
	if err == nil {
		err = json.Unmarshal(raw, &saved)
	}
	if err == nil {
		b.name, err = cleanName(saved.Name)
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		log.Printf("the panel's name could not be read: %v", err)
	}
	return b
}

func (b *Branding) path(name string) string { return filepath.Join(b.dir, name) }

// view is what everyone is told. The stamps change whenever the picture does,
// and are "" where there is none.
type view struct {
	Name       string `json:"name"`
	Logo       string `json:"logo"`
	Background string `json:"background"`
}

func (b *Branding) view() view {
	b.mu.Lock()
	defer b.mu.Unlock()
	v := view{Name: b.name, Logo: b.stamp(logo), Background: b.stamp(background)}
	if v.Name == "" {
		v.Name = DefaultName
	}
	return v
}

func (b *Branding) stamp(p picture) string {
	info, err := os.Lstat(b.path(p.file))
	if err != nil || !info.Mode().IsRegular() {
		return ""
	}
	return strconv.FormatInt(info.ModTime().UnixNano(), 36) + "-" + strconv.FormatInt(info.Size(), 36)
}

// cleanName is the name as it is kept: "" for the default.
func cleanName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == DefaultName {
		return "", nil
	}
	if !utf8.ValidString(name) || utf8.RuneCountInString(name) > maxName {
		return "", apierr.Invalid(fmt.Sprintf("the name can be up to %d characters", maxName))
	}
	for _, r := range name {
		// The joiner is part of many emoji.
		if !unicode.IsPrint(r) && r != '\u200d' {
			return "", apierr.Invalid("the name has a character that can't be shown")
		}
	}
	return name, nil
}

func (b *Branding) rename(name string) error {
	name, err := cleanName(name)
	if err != nil {
		return err
	}
	raw, err := json.Marshal(map[string]string{"name": name})
	if err != nil {
		return err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := b.write("branding.json", raw); err != nil {
		return err
	}
	b.name = name
	return nil
}

// write needs b.mu held.
func (b *Branding) write(name string, data []byte) error {
	if err := os.MkdirAll(b.dir, 0o700); err != nil {
		return err
	}
	return system.WriteFileAtomic(b.path(name), data)
}

func (b *Branding) setPicture(p picture, sent io.Reader) error {
	raw, err := io.ReadAll(sent)
	if err != nil {
		if _, large := errors.AsType[*http.MaxBytesError](err); large {
			return tooLarge(p)
		}
		return apierr.Invalid("the picture could not be read")
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	clean, err := p.redraw(raw)
	if err != nil {
		return err
	}
	return b.write(p.file, clean)
}

func tooLarge(p picture) error {
	return apierr.Invalid(fmt.Sprintf("the picture is too large; it can be up to %d MB", p.bytes>>20))
}

// redraw decodes a picture and writes it anew. Its size is read first, so a
// small file can't unfold into a huge picture.
func (p picture) redraw(raw []byte) ([]byte, error) {
	config, decode, name := png.DecodeConfig, png.Decode, "PNG"
	if p.kind == "image/jpeg" {
		config, decode, name = jpeg.DecodeConfig, jpeg.Decode, "JPEG"
	}
	c, err := config(bytes.NewReader(raw))
	if err != nil {
		return nil, apierr.Invalid("the picture has to be a " + name)
	}
	if c.Width < 1 || c.Height < 1 || c.Width > p.side || c.Height > p.side {
		return nil, apierr.Invalid(fmt.Sprintf("the picture can be up to %d pixels wide and high", p.side))
	}
	img, err := decode(bytes.NewReader(raw))
	if err != nil {
		return nil, apierr.Invalid("the picture is damaged")
	}
	var out bytes.Buffer
	if p.kind == "image/jpeg" {
		err = jpeg.Encode(&out, img, &jpeg.Options{Quality: 85})
	} else {
		err = png.Encode(&out, img)
	}
	if err != nil {
		return nil, err
	}
	if int64(out.Len()) > p.bytes {
		return nil, tooLarge(p)
	}
	return out.Bytes(), nil
}

func (b *Branding) removePicture(p picture) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := os.Remove(b.path(p.file)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

func (b *Branding) open(p picture) (*os.File, error) {
	root, err := os.OpenRoot(b.dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	f, _, err := system.OpenRegular(root, p.file)
	return f, err
}

// Routes adds them. The three that only read are open to everyone, because the
// sign-in page needs them.
func Routes(a *webapi.API, b *Branding) {
	a.Handle("GET /api/branding", auth.PermPublic, func(*webapi.Call) (any, error) { return b.view(), nil })
	a.Handle("PATCH /api/branding", auth.PermManage, func(c *webapi.Call) (any, error) {
		var in struct {
			Name string `json:"name"`
		}
		if err := webapi.ReadJSON(c.R, &in); err != nil {
			return nil, err
		}
		if err := b.rename(in.Name); err != nil {
			return nil, err
		}
		v := b.view()
		c.Detail = v.Name
		return v, nil
	})
	b.pictureRoutes(a, "/api/branding/logo", logo)
	b.pictureRoutes(a, "/api/branding/background", background)
}

func (b *Branding) pictureRoutes(a *webapi.API, path string, p picture) {
	a.Route("GET "+path, auth.PermPublic, func(c *webapi.Call) {
		f, err := b.open(p)
		if err != nil {
			webapi.WriteResult(c.W, nil, apierr.New(404, "there is no picture"))
			return
		}
		defer f.Close()
		h := c.W.Header()
		h.Set("Content-Type", p.kind)
		// The page asks under a new address when the picture changes.
		h.Set("Cache-Control", "private, max-age=86400")
		http.ServeContent(a.Steady(c.W), c.R, "", time.Time{}, f)
	})
	a.Handle(a.Large("PUT "+path), auth.PermManage, func(c *webapi.Call) (any, error) {
		if err := b.setPicture(p, http.MaxBytesReader(c.W, c.R.Body, p.bytes)); err != nil {
			return nil, err
		}
		return b.view(), nil
	})
	a.Handle("DELETE "+path, auth.PermManage, func(*webapi.Call) (any, error) {
		if err := b.removePicture(p); err != nil {
			return nil, err
		}
		return b.view(), nil
	})
}
