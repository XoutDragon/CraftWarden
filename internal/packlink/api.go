package packlink

import (
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"craftwarden/internal/apierr"
	"craftwarden/internal/auth"
	"craftwarden/internal/platform"
	"craftwarden/internal/server"
	"craftwarden/internal/webapi"
)

const (
	joinPerMinute = 60 // requests from one address
	maxJoinCounts = 10_000
)

var errNoPackLink = apierr.New(404, "this link does not work; ask whoever sent it for a new one")

// joinLimit counts each address's requests in the current minute.
type joinLimit struct {
	mu    sync.Mutex
	since time.Time
	count map[string]int
}

func (l *joinLimit) allow(address string) bool {
	// One customer usually has a whole IPv6 /64.
	if ip := net.ParseIP(address); ip != nil && ip.To4() == nil {
		address = ip.Mask(net.CIDRMask(64, 128)).String()
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	// Forgetting everyone at once keeps the memory bounded.
	if time.Since(l.since) >= time.Minute || len(l.count) >= maxJoinCounts {
		l.since, l.count = time.Now(), map[string]int{}
	}
	l.count[address]++
	return l.count[address] <= joinPerMinute
}

// joinInfo is everything the public page is told. A field added here is shown
// to anyone with the link.
type joinInfo struct {
	Name          string    `json:"name"`
	Address       string    `json:"address"`
	Minecraft     string    `json:"minecraft"`
	Loader        string    `json:"loader"` // "" when players need no mods
	LoaderVersion string    `json:"loaderVersion"`
	Notes         string    `json:"notes"`
	Pack          bool      `json:"pack"`     // there is a pack to download
	Updating      bool      `json:"updating"` // there will be one again soon
	Manual        []joinMod `json:"manual"`
	Bedrock       bool      `json:"bedrock,omitempty"` // joined from Bedrock Edition, not Java
	// Launchers that open the pack, for servers that have one.
	Launchers []Launcher `json:"launchers"`
}

// packLinkView is what an admin sees.
type packLinkView struct {
	Enabled  bool     `json:"enabled"`
	Address  string   `json:"address"`
	Notes    string   `json:"notes"`
	URL      string   `json:"url"` // the page's path on this panel; "" before it is first saved
	Problems []string `json:"problems"`
	Warnings []string `json:"warnings"`
}

func Routes(a *webapi.API, links *Links, web fs.FS) {
	m := links.m
	limit := &joinLimit{}
	launchers := openLaunchers(m.DataDir)

	type listView struct {
		Launchers []Launcher `json:"launchers"`
		Changed   bool       `json:"changed"` // from the usual list
	}
	listed := func() listView {
		list, changed := launchers.get()
		return listView{list, changed}
	}
	a.Handle("GET /api/launchers", auth.PermManage, func(*webapi.Call) (any, error) { return listed(), nil })
	a.Handle("PUT /api/launchers", auth.PermManage, func(c *webapi.Call) (any, error) {
		var in struct {
			Launchers []Launcher `json:"launchers"`
		}
		if err := webapi.ReadJSON(c.R, &in); err != nil {
			return nil, err
		}
		if in.Launchers == nil {
			return nil, apierr.Invalid("send the list of launchers")
		}
		if err := launchers.set(in.Launchers); err != nil {
			return nil, err
		}
		c.Detail = fmt.Sprintf("%d launchers", len(in.Launchers))
		return listed(), nil
	})
	a.Handle("DELETE /api/launchers", auth.PermManage, func(*webapi.Call) (any, error) {
		if err := launchers.reset(); err != nil {
			return nil, err
		}
		return listed(), nil
	})

	view := func(s *server.Server, c *webapi.Call) (any, error) {
		c.LongAnswer()
		links.retry(c.R.PathValue("id"))
		b := links.current(c.R.Context(), s, adminWait)
		cfg := links.config(c.R.PathValue("id"))
		out := packLinkView{Enabled: cfg.Enabled, Address: cfg.Address, Notes: cfg.Notes,
			Problems: []string{}, Warnings: []string{}}
		if cfg.Code != "" {
			out.URL = "/join/" + cfg.Code
		}
		if b == nil {
			out.Problems = []string{"the mods are still being checked; look again in a moment"}
		} else {
			out.Problems, out.Warnings = b.problems, b.warnings
		}
		return out, nil
	}
	m.ForServer(a, "GET /api/servers/{id}/pack-link", auth.PermManage, view)
	m.ForServer(a, "PUT /api/servers/{id}/pack-link", auth.PermManage, func(s *server.Server, c *webapi.Call) (any, error) {
		var in struct {
			Enabled bool   `json:"enabled"`
			Address string `json:"address"`
			Notes   string `json:"notes"`
		}
		if err := webapi.ReadJSON(c.R, &in); err != nil {
			return nil, err
		}
		address, notes, err := cleanPackSettings(in.Enabled, in.Address, in.Notes)
		if err != nil {
			return nil, err
		}
		c.Detail = fmt.Sprintf("enabled=%v address %s", in.Enabled, address)
		if err := links.update(s, func(cfg *packConfig) {
			cfg.Enabled, cfg.Address, cfg.Notes = in.Enabled, address, notes
		}); err != nil {
			return nil, err
		}
		return view(s, c)
	})
	m.ForServer(a, "POST /api/servers/{id}/pack-link/reset", auth.PermManage, func(s *server.Server, c *webapi.Call) (any, error) {
		if err := links.update(s, func(cfg *packConfig) { cfg.Code = "" }); err != nil {
			return nil, err
		}
		return view(s, c)
	})

	// The two routes open to everyone. They say nothing until the code is right.
	open := func(c *webapi.Call) (*server.Server, packConfig, error) {
		h := c.W.Header()
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("X-Robots-Tag", "noindex")
		if !limit.allow(a.Access.ClientAddr(c.R)) {
			h.Set("Retry-After", "60")
			return nil, packConfig{}, apierr.New(429, "too many requests; wait a minute and try again")
		}
		s, cfg, ok := links.find(c.R.PathValue("code"))
		if !ok {
			return nil, packConfig{}, errNoPackLink
		}
		return s, cfg, nil
	}
	a.Handle("GET /api/join/{code}", auth.PermPublic, func(c *webapi.Call) (any, error) {
		s, cfg, err := open(c)
		if err != nil {
			return nil, err
		}
		b := links.current(c.R.Context(), s, publicWait)
		info := packServerOf(s)
		kind := links.kind(info.kind)
		out := joinInfo{Name: info.name, Address: cfg.Address, Minecraft: info.version,
			Notes: cfg.Notes, Manual: []joinMod{}, Bedrock: info.kind == platform.KindBedrock, Launchers: []Launcher{}}
		if kind.Content == platform.ContentMods {
			out.Loader, out.LoaderVersion = kind.Name, info.build
			out.Launchers, _ = launchers.get()
			out.Updating = !b.ready() || b.data == nil
			if !out.Updating {
				out.Pack, out.Manual = true, b.manual
			}
		}
		return out, nil
	})
	a.Route("GET /api/join/{code}/pack.mrpack", auth.PermPublic, func(c *webapi.Call) {
		s, _, err := open(c)
		var data []byte
		if err == nil {
			b := links.current(c.R.Context(), s, publicWait)
			switch {
			case b != nil && !b.needed:
				err = apierr.New(404, "this server needs no modpack")
			case !b.ready() || b.data == nil:
				err = apierr.New(503, "the pack is being updated; try again in a few minutes")
			default:
				data = b.data
			}
		}
		a.WriteBy(c.W)
		if err != nil {
			webapi.WriteResult(c.W, nil, err)
			return
		}
		h := c.W.Header()
		h.Set("Content-Type", "application/x-modrinth-modpack+zip")
		h.Set("Content-Disposition", `attachment; filename="`+packFileName(packServerOf(s).name)+`"`)
		h.Set("Content-Length", strconv.Itoa(len(data)))
		_, _ = c.W.Write(data)
	})

	// The page is the same for every code; it asks the routes above.
	a.Page("GET /join/{code}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("X-Robots-Tag", "noindex")
		http.ServeFileFS(w, r, web, "join.html")
	})
}

// packFileName keeps only characters that are safe in a header and a file name.
func packFileName(server string) string {
	name := strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_':
			return r
		case r == ' ':
			return '-'
		}
		return -1
	}, server)
	if strings.Trim(name, "-_") == "" {
		name = "modpack"
	}
	return name + ".mrpack"
}
