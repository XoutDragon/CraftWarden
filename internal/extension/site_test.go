package extension

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"craftwarden/internal/auth"
	"craftwarden/internal/fakes"
	"craftwarden/internal/paneltest"
	"craftwarden/internal/platform"
	"craftwarden/pluginkit"
)

// siteOn publishes a small site of a plugin for a server.
func siteOn(t *testing.T, m *app, plugin, server string) {
	t.Helper()
	dir := filepath.Join(m.plugins.dir(plugin), "work", "sites", server)
	var packed bytes.Buffer
	z := gzip.NewWriter(&packed)
	z.Write([]byte("tile"))
	z.Close()
	for name, text := range map[string]string{"index.html": "<p>" + server, "a/data.json": "{}", "a/t.prbm.gz": packed.String(), "a/state.dat": "hidden"} {
		path := filepath.Join(dir, filepath.FromSlash(name))
		must(t, os.MkdirAll(filepath.Dir(path), 0o700))
		must(t, os.WriteFile(path, []byte(text), 0o600))
	}
	params, _ := json.Marshal(map[string]string{"server": server, "folder": "sites/" + server})
	_, err := m.plugins.call(m.plugins.running(plugin), "site.publish", params)
	must(t, err)
}

func siteOf(t *testing.T, p panel, server, plugin string, who *http.Cookie) siteView {
	t.Helper()
	w := p.Do("GET", "/api/servers/"+server+"/plugins/"+plugin+"/site", "", who)
	want(t, w, 200)
	var out siteView
	must(t, json.Unmarshal(w.Body.Bytes(), &out))
	return out
}

func TestSite(t *testing.T) {
	m, p, admin := pluginPanel(t)
	want(t, p.Do("POST", "/api/users", `{"name":"vic","password":"`+paneltest.Password+`","role":"viewer"}`, admin), 200)
	viewer := p.Login(t, "vic", paneltest.Password)
	p.AddPlugin(t, admin, fakes.PluginPackage(t, fakes.PluginManifest("map", auth.PermView, auth.PermSite), "ok"), "abc")
	waitPlugin(t, p, admin, "abc", "map", "running")
	want(t, p.Do("GET", "/api/servers/abc/plugins/map/site", "", admin), 404) // nothing yet
	// A link that was refused must not work later.
	want(t, p.Do("PUT", "/api/servers/abc/plugins/map/site", `{"shared":true}`, admin), 404)
	siteOn(t, m, "map", "abc")

	at := siteOf(t, p, "abc", "map", viewer).URL
	w := p.Do("GET", at, "", viewer)
	want(t, w, 200)
	// The browser must take it for a website of its own.
	policy := w.Header().Get("Content-Security-Policy")
	if !strings.HasPrefix(policy, "sandbox allow-scripts;") || strings.Contains(policy, "allow-same-origin") || len(w.Header().Values("Content-Security-Policy")) != 1 {
		t.Errorf("policy %q", policy)
	}
	// Its files are asked for without a cookie.
	want(t, p.Do("GET", at+"a/data.json", "", nil), 200)
	w = p.Do("GET", at+"a/t.prbm", "", nil, func(r *http.Request) { r.Header.Set("Accept-Encoding", "gzip") })
	if w.Header().Get("Content-Encoding") != "gzip" || w.Header().Get("Access-Control-Allow-Origin") != "*" {
		t.Errorf("headers %v", w.Header())
	}
	if w = p.Do("GET", at+"a/t.prbm", "", nil); w.Body.String() != "tile" {
		t.Errorf("unpacked %q", w.Body)
	}
	// The page itself is for the person it was made for, and the policy is on
	// refusals too.
	for _, who := range []*http.Cookie{nil, admin} {
		w := p.Do("GET", at, "", who)
		want(t, w, 404)
		if !strings.HasPrefix(w.Header().Get("Content-Security-Policy"), "sandbox") {
			t.Error("no policy")
		}
	}
	must(t, os.WriteFile(filepath.Join(m.DataDir, "secret.json"), []byte("{}"), 0o600))
	inside := filepath.Join(m.plugins.dir("map"), "work", "sites", "abc", "link.json")
	if os.Symlink(filepath.Join(m.DataDir, "secret.json"), inside) == nil {
		want(t, p.Do("GET", at+"link.json", "", viewer), 404)
	}
	for _, path := range []string{"a/state.dat", "a", "a/", "none.json", "..%2f..%2f..%2fplugin.json", "%2e%2e/abc/a/data.json", "a%5cdata.json"} {
		if w := p.Do("GET", at+path, "", viewer); w.Code == 200 {
			t.Errorf("%s: %d %s", path, w.Code, w.Body)
		}
	}
	want(t, p.Do("GET", at+"none.png", "", viewer), 204)
	want(t, p.Do("GET", "/site/nonsense/", "", admin), 404)

	// Sharing is for admins, and off at first.
	want(t, p.Do("PUT", "/api/servers/abc/plugins/map/site", `{"shared":true}`, viewer), 403)
	if link := siteOf(t, p, "abc", "map", admin).Link; link != "" {
		t.Fatalf("shared from the start: %s", link)
	}
	want(t, p.Do("PUT", "/api/servers/abc/plugins/map/site", `{"shared":true}`, admin), 204)
	link := siteOf(t, p, "abc", "map", admin).Link
	want(t, p.Do("GET", link, "", nil), 200)
	if siteOf(t, p, "abc", "map", viewer).Link != "" {
		t.Error("a viewer was told the link")
	}
	want(t, p.Do("PUT", "/api/servers/abc/plugins/map/site", `{"shared":false}`, admin), 204)
	want(t, p.Do("GET", link, "", nil), 404)
	want(t, p.Do("PUT", "/api/servers/abc/plugins/map/site", `{"shared":true}`, admin), 204)
	again := siteOf(t, p, "abc", "map", admin).Link
	if again == link {
		t.Error("the old link came back")
	}

	// Turned off, nobody sees it; and the plugin publishes anew when it is on.
	want(t, p.Do("PATCH", "/api/servers/abc/plugins/map", `{"enabled":false}`, admin), 204)
	want(t, p.Do("GET", again, "", nil), 404)
	want(t, p.Do("GET", at+"a/data.json", "", nil), 404)
	want(t, p.Do("PATCH", "/api/servers/abc/plugins/map", `{"enabled":true}`, admin), 204)
	waitPlugin(t, p, admin, "abc", "map", "running")
	want(t, p.Do("GET", again, "", nil), 404)
	siteOn(t, m, "map", "abc")
	want(t, p.Do("GET", again, "", nil), 200)
	want(t, p.Do("GET", at+"a/data.json", "", nil), 200)

	// The visit ends with the session, and with the wait.
	want(t, p.Do("POST", "/api/logout", "", viewer), 204)
	want(t, p.Do("GET", at+"a/data.json", "", nil), 404)
	mine := siteOf(t, p, "abc", "map", admin).URL
	m.plugins.sites.mu.Lock()
	for _, v := range m.plugins.sites.visits {
		v.used = time.Now().Add(-2 * siteIdle)
	}
	m.plugins.sites.mu.Unlock()
	want(t, p.Do("GET", mine, "", admin), 404)

	want(t, p.Do("DELETE", "/api/servers/abc/plugins/map", "", admin), 204)
	want(t, p.Do("GET", again, "", nil), 404)
}

// A person sees only the sites of servers they may see, and a plugin shows
// pages only where it is installed and only from its own folder.
func TestSiteOfAnotherServer(t *testing.T) {
	m, p, admin := pluginPanel(t)
	paneltest.Named(t, m.Manager, "other", platform.KindVanilla)
	p.AddPlugin(t, admin, fakes.PluginPackage(t, fakes.PluginManifest("map", auth.PermView, auth.PermSite), "ok"), "abc", "other")
	p.AddPlugin(t, admin, fakes.PluginPackage(t, fakes.PluginManifest("plain"), "ok"), "abc")
	waitPlugin(t, p, admin, "abc", "map", "running")
	waitPlugin(t, p, admin, "abc", "plain", "running")
	siteOn(t, m, "map", "abc")
	siteOn(t, m, "map", "other")

	want(t, p.Do("POST", "/api/users", `{"name":"guest","password":"`+paneltest.Password+`","role":"none"}`, admin), 200)
	guest := p.Login(t, "guest", paneltest.Password)
	want(t, p.Do("GET", "/api/servers/abc/plugins/map/site", "", guest), 404)
	w := p.Do("POST", "/api/roles", `{"name":"Half","servers":{"abc":["logs"]}}`, admin)
	want(t, w, 200)
	var role struct{ ID string }
	must(t, json.Unmarshal(w.Body.Bytes(), &role))
	want(t, p.Do("PUT", "/api/roles/"+role.ID+"/members/guest", "", admin), 204)
	at := siteOf(t, p, "abc", "map", guest).URL
	if w := p.Do("GET", at, "", guest); w.Body.String() != "<p>abc" {
		t.Errorf("got %q", w.Body)
	}
	want(t, p.Do("GET", "/api/servers/other/plugins/map/site", "", guest), 404)

	call := func(plugin, folder string) error {
		params, _ := json.Marshal(map[string]string{"server": "abc", "folder": folder})
		_, err := m.plugins.call(m.plugins.running(plugin), "site.publish", params)
		return err
	}
	for _, folder := range []string{"..", "../program", "/etc", "a/../..", "."} {
		if call("map", folder) == nil {
			t.Errorf("%s was published", folder)
		}
	}
	if call("plain", "sites") == nil {
		t.Error("published without the permission")
	}
	want(t, p.Do("PUT", "/api/servers/abc/plugins/plain/site", `{"shared":true}`, admin), 404)

	// Losing the role ends what is open.
	want(t, p.Do("DELETE", "/api/roles/"+role.ID, "", admin), 204)
	want(t, p.Do("GET", at+"a/data.json", "", nil), 404)
}

// The browser puts the server of a site in an address of the panel's API.
func TestSiteBlockNamesAServer(t *testing.T) {
	m, _, _ := pluginPanel(t)
	page := pluginkit.Page{}
	for _, id := range []string{"abc", "", "elsewhere", "../sso/settings?x=", "abc/../..", "abc\n", "%2e%2e"} {
		page.Blocks = append(page.Blocks, pluginkit.Block{Type: "site", Server: id})
	}
	var got []string
	for _, b := range CleanPage(page).Blocks {
		got = append(got, b.Server)
	}
	if !slices.Equal(got, []string{"abc", "", "elsewhere"}) {
		t.Errorf("kept %q", got)
	}
	if got := m.plugins.clean(page, m.plugins.m.Hooks.NetworkOf("abc")).Blocks; len(got) != 2 {
		t.Errorf("a server of another network is kept: %+v", got)
	}
}
