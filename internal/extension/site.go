package extension

// A plugin's own web pages, such as a map: a folder of files it makes for one
// server, which the panel shows in a frame. The plugin says which folder and
// the panel decides who sees it: people who may open the plugin's tab, and
// anyone with the link once an admin turns that on.
//
// The files hold scripts CraftWarden didn't write, on the panel's own address.
// So every answer has a sandbox policy: the browser treats the pages as another
// website without a name, which gets no cookie and can't use the panel. That is
// also why the address carries a code, as no cookie would come with a request.

import (
	"compress/gzip"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"sync"
	"time"

	"craftwarden/internal/apierr"
	"craftwarden/internal/auth"
	"craftwarden/internal/server"
	"craftwarden/internal/webapi"
)

const (
	siteIdle   = 12 * time.Hour // a visit ends when nothing was asked for this long
	maxVisits  = 10_000
	sitePolicy = "sandbox allow-scripts; default-src 'self' data: blob:; script-src 'self'; " +
		"style-src 'self' 'unsafe-inline'; object-src 'none'; frame-src 'none'; frame-ancestors 'self'; base-uri 'none'; form-action 'none'"
)

// siteKinds are the files a site may have. Others are answered as missing.
var siteKinds = map[string]string{
	".html": "text/html; charset=utf-8", ".css": "text/css; charset=utf-8", ".js": "text/javascript; charset=utf-8",
	".json": "application/json", ".webmanifest": "application/manifest+json", ".txt": "text/plain; charset=utf-8",
	".conf": "text/plain; charset=utf-8", ".svg": "image/svg+xml", ".png": "image/png", ".jpg": "image/jpeg",
	".webp": "image/webp", ".woff2": "font/woff2", ".ttf": "font/ttf", ".wasm": "application/wasm",
	".bin": "application/octet-stream", ".prbm": "application/octet-stream",
}

var errNoSite = apierr.New(404, "there is nothing to show yet")

// visit is one signed-in person looking at one site.
type visit struct {
	session        string // the cookie; the visit ends with it
	server, plugin string
	used           time.Time
}

// sites is what a Host keeps about them.
type sites struct {
	mu      sync.Mutex
	folders map[[2]string]siteFolder // by server and plugin
	visits  map[string]*visit        // by code
}

// siteFolder is what one run of a plugin publishes. It ends with that run.
type siteFolder struct {
	conn *pluginConn
	path string
}

// publish shows a folder of the plugin's working folder as a server's site, or
// with "" none.
func (h *Host) publish(c *pluginConn, server, folder string) error {
	key := [2]string{server, c.id}
	if folder == "" {
		h.sites.mu.Lock()
		delete(h.sites.folders, key)
		h.sites.mu.Unlock()
		return nil
	}
	if !fs.ValidPath(folder) || folder == "." || !filepath.IsLocal(filepath.FromSlash(folder)) {
		return apierr.Invalid("the folder has to be inside the plugin's working folder")
	}
	h.sites.mu.Lock()
	defer h.sites.mu.Unlock()
	if h.sites.folders == nil {
		h.sites.folders = map[[2]string]siteFolder{}
	}
	h.sites.folders[key] = siteFolder{c, folder}
	return nil
}

// siteFolder is where the files are of the site a plugin shows for a server
// now. It is false while the plugin is off, down, or has lost the permission.
func (h *Host) siteFolder(server, plugin string) (string, bool) {
	may, ok := h.principal(plugin, server)
	if !ok || !may.Can(auth.PermSite) {
		return "", false
	}
	h.sites.mu.Lock()
	defer h.sites.mu.Unlock()
	f, ok := h.sites.folders[[2]string{server, plugin}]
	if !ok || h.running(plugin) != f.conn {
		return "", false
	}
	return f.path, true
}

func newCode() string {
	raw := make([]byte, 20)
	rand.Read(raw)
	return base64.RawURLEncoding.EncodeToString(raw)
}

// visitCode gives a signed-in person a code for a site, the same one while
// they are looking at it.
func (h *Host) visitCode(session, server, plugin string) string {
	h.sites.mu.Lock()
	defer h.sites.mu.Unlock()
	now := time.Now()
	for code, v := range h.sites.visits {
		if now.Sub(v.used) > siteIdle {
			delete(h.sites.visits, code)
		} else if v.session == session && v.server == server && v.plugin == plugin {
			v.used = now
			return code
		}
	}
	// Forgetting everyone keeps the memory bounded; their pages load again.
	if h.sites.visits == nil || len(h.sites.visits) >= maxVisits {
		h.sites.visits = map[string]*visit{}
	}
	code := newCode()
	h.sites.visits[code] = &visit{session, server, plugin, now}
	return code
}

// visitOf finds a visit that hasn't ended.
func (h *Host) visitOf(code string) (visit, bool) {
	h.sites.mu.Lock()
	defer h.sites.mu.Unlock()
	v := h.sites.visits[code]
	if v == nil || time.Since(v.used) > siteIdle {
		return visit{}, false
	}
	v.used = time.Now()
	return *v, true
}

// siteLink is the code of the link anyone can open, or "" while there is none.
func (h *Host) siteLink(server, plugin string) string {
	network := h.m.Hooks.NetworkOf(server)
	h.mu.Lock()
	defer h.mu.Unlock()
	if in := h.installs[network][plugin]; in != nil {
		return in.Links[server]
	}
	return ""
}

// linked finds the server and plugin a public link is for.
func (h *Host) linked(code string) (server, plugin string, ok bool) {
	sum := sha256.Sum256([]byte(code))
	for _, s := range h.m.All() {
		id := s.ID()
		network := h.m.Hooks.NetworkOf(id)
		h.mu.Lock()
		for name, in := range h.installs[network] {
			if link := in.Links[id]; link != "" {
				have := sha256.Sum256([]byte(link))
				if subtle.ConstantTimeCompare(sum[:], have[:]) == 1 {
					server, plugin, ok = id, name, true
				}
			}
		}
		h.mu.Unlock()
		if ok {
			return server, plugin, true
		}
	}
	return "", "", false
}

// share turns a site's public link on or off. Off ends the link for good: on
// again makes another.
func (h *Host) share(server, plugin string, on bool, user auth.Principal) error {
	h.Admin.Lock()
	defer h.Admin.Unlock()
	network := h.m.Hooks.NetworkOf(server)
	if !h.mayAll(user, network, auth.PermManage) {
		return errNotEveryServer
	}
	// Nobody should turn on a link for pages they haven't been able to see.
	if _, ok := h.siteFolder(server, plugin); on && !ok {
		return errNoSite
	}
	h.disk.Lock()
	defer h.disk.Unlock()
	h.mu.Lock()
	in := h.installs[network][plugin]
	if in == nil {
		h.mu.Unlock()
		return errNotInstalled
	}
	was, had := in.Links[server]
	if on == had {
		h.mu.Unlock()
		return nil
	}
	if on {
		if in.Links == nil {
			in.Links = map[string]string{}
		}
		in.Links[server] = newCode()
	} else {
		delete(in.Links, server)
	}
	h.mu.Unlock()
	err := h.save(network, plugin)
	if err != nil {
		h.mu.Lock()
		if had {
			in.Links[server] = was
		} else {
			delete(in.Links, server)
		}
		h.mu.Unlock()
	}
	return err
}

// siteView is what the panel's page needs to show a site.
type siteView struct {
	URL  string `json:"url"`  // for this person only
	Link string `json:"link"` // for anyone, or "" ; only admins are told
}

// session is the cookie of whoever sent a request.
func session(r *http.Request) string {
	if c, err := r.Cookie(webapi.SessionCookie); err == nil {
		return c.Value
	}
	return ""
}

func siteRoutes(a *webapi.API, h *Host) {
	h.m.ForServer(a, "GET /api/servers/{id}/plugins/{plugin}/site", auth.PermView, func(_ *server.Server, c *webapi.Call) (any, error) {
		server, id := c.R.PathValue("id"), c.R.PathValue("plugin")
		if _, _, err := h.openPage(server, id, c.User); err != nil {
			return nil, err
		}
		if _, ok := h.siteFolder(server, id); !ok {
			return nil, errNoSite
		}
		out := siteView{URL: "/site/" + h.visitCode(session(c.R), server, id) + "/"}
		if link := h.siteLink(server, id); link != "" && h.mayAll(c.User, h.m.Hooks.NetworkOf(server), auth.PermManage) {
			out.Link = "/site/" + link + "/"
		}
		return out, nil
	})
	h.m.ForServer(a, "PUT /api/servers/{id}/plugins/{plugin}/site", auth.PermManage, func(_ *server.Server, c *webapi.Call) (any, error) {
		var in struct {
			Shared *bool `json:"shared"`
		}
		if err := webapi.ReadJSON(c.R, &in); err != nil {
			return nil, err
		}
		if in.Shared == nil {
			return nil, apierr.Invalid("say whether anyone with the link may see it")
		}
		server, id := c.R.PathValue("id"), c.R.PathValue("plugin")
		c.Detail = Shown(id, 40) + ", only people with an account"
		if *in.Shared {
			c.Detail = Shown(id, 40) + ", anyone with the link"
		}
		// Nothing after this may fail: the change would be made and not recorded.
		return nil, h.share(server, id, *in.Shared, c.User)
	})
	a.Page("GET /site/{code}/{path...}", func(w http.ResponseWriter, r *http.Request) {
		head := w.Header()
		head.Set("Content-Security-Policy", sitePolicy)
		head.Set("Referrer-Policy", "no-referrer")
		head.Set("X-Robots-Tag", "noindex")
		// The pages have no name, so to the browser even their own files are
		// another website's. The code is what guards them.
		head.Set("Access-Control-Allow-Origin", "*")
		folder, ok := h.siteFor(a, r)
		if !ok {
			http.Error(w, "This link does not work. Open the page from CraftWarden again, or ask whoever sent it for a new one.", http.StatusNotFound)
			return
		}
		serveSite(a, w, r, folder)
	})
}

// siteFor says which folder an address is for, asking again on every request
// whether the visitor may still see it.
func (h *Host) siteFor(a *webapi.API, r *http.Request) (string, bool) {
	code := r.PathValue("code")
	server, plugin, public := h.linked(code)
	if !public {
		v, ok := h.visitOf(code)
		if !ok {
			return "", false
		}
		user, ok := a.Auth.Lookup(v.session)
		if !ok || !user.Can(auth.PermView) || !user.Allows(v.server) {
			return "", false
		}
		// The files a page asks for come without a cookie, but the page itself
		// has one: its address is no use to anyone else.
		if kind := path.Ext(r.PathValue("path")); (kind == "" || kind == ".html") && session(r) != v.session {
			return "", false
		}
		if _, _, err := h.openPage(v.server, v.plugin, user); err != nil {
			return "", false
		}
		server, plugin = v.server, v.plugin
	}
	folder, ok := h.siteFolder(server, plugin)
	if !ok {
		return "", false
	}
	return filepath.Join(h.dir(plugin), "work", filepath.FromSlash(folder)), true
}

// serveSite answers with one file. A file may be stored packed, as name.gz.
func serveSite(a *webapi.API, w http.ResponseWriter, r *http.Request, folder string) {
	missing := func() { http.Error(w, "not found", http.StatusNotFound) }
	name := r.PathValue("path")
	if name == "" {
		name = "index.html"
	}
	kind := siteKinds[path.Ext(name)]
	if kind == "image/png" || kind == "application/octet-stream" {
		// A map asks for every piece around what it shows, also where nothing
		// was drawn, and a browser reports each 404 as an error.
		missing = func() { w.WriteHeader(http.StatusNoContent) }
	}
	if kind == "" || !fs.ValidPath(name) || !filepath.IsLocal(filepath.FromSlash(name)) {
		missing()
		return
	}
	// A root can't be left, not even through a link inside it.
	root, err := os.OpenRoot(folder)
	if err != nil {
		missing()
		return
	}
	defer root.Close()
	f, err := root.Open(filepath.FromSlash(name))
	packed := errors.Is(err, fs.ErrNotExist)
	if packed {
		f, err = root.Open(filepath.FromSlash(name) + ".gz")
	}
	if err != nil {
		missing()
		return
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		missing()
		return
	}
	h := w.Header()
	h.Set("Content-Type", kind)
	if packed {
		h.Set("Vary", "Accept-Encoding")
		if !webapi.TakesGzip(r.Header.Get("Accept-Encoding")) {
			z, err := gzip.NewReader(f)
			if err != nil {
				missing()
				return
			}
			_, _ = io.Copy(a.Steady(w), z)
			return
		}
		h.Set("Content-Encoding", "gzip")
	}
	http.ServeContent(a.Steady(w), r, "", info.ModTime(), f)
}
