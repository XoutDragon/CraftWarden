package extension

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"craftwarden/internal/apierr"
	"craftwarden/internal/auth"
	"craftwarden/internal/backup"
	"craftwarden/internal/fakes"
	"craftwarden/internal/paneltest"
	"craftwarden/internal/platform"
	"craftwarden/internal/server"
	"craftwarden/internal/update"
	"craftwarden/pluginkit"
)

// --- Helpers ---

func pluginLines(m *app, id string) string {
	return strings.Join(m.plugins.LogFor(id).All(), "\n")
}

func waitLog(t *testing.T, m *app, id, text string) {
	t.Helper()
	for end := time.Now().Add(20 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		if strings.Contains(pluginLines(m, id), text) {
			return
		}
	}
	t.Fatalf("the log never said %q:\n%s", text, pluginLines(m, id))
}

func pluginState(t *testing.T, p panel, admin *http.Cookie, server, id string) ServerPluginView {
	t.Helper()
	w := p.Do("GET", "/api/servers/"+server+"/plugins", "", admin)
	want(t, w, 200)
	var list []ServerPluginView
	must(t, json.Unmarshal(w.Body.Bytes(), &list))
	i := slices.IndexFunc(list, func(v ServerPluginView) bool { return v.Plugin == id })
	if i < 0 {
		return ServerPluginView{}
	}
	return list[i]
}

func waitPlugin(t *testing.T, p panel, admin *http.Cookie, server, id, state string) {
	t.Helper()
	var got ServerPluginView
	for end := time.Now().Add(30 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		if got = pluginState(t, p, admin, server, id); got.State == state {
			return
		}
	}
	t.Fatalf("%s is %q (%s), not %q; log:\n%s", id, got.State, got.Problem, state, pluginLines(p.m, id))
}

// panelWorks checks that the panel and its server still do their work.
func panelWorks(t *testing.T, m *app, p panel, admin *http.Cookie) {
	t.Helper()
	want(t, p.Do("GET", "/api/servers", "", admin), 200)
	s := m.Get("abc")
	if !s.View().EULA {
		must(t, s.AcceptEULA())
	}
	must(t, s.Start())
	waitState(t, s, server.StateRunning)
	must(t, s.Command("hello"))
	must(t, s.Stop(false))
	waitState(t, s, server.StateStopped)
}

// --- Tests ---

func TestPluginPageAndActions(t *testing.T) {
	m, p, admin := pluginPanel(t)
	want(t, p.Do("POST", "/api/users", `{"name":"vic","password":"`+paneltest.Password+`","role":"viewer"}`, admin), 200)
	viewer := p.Login(t, "vic", paneltest.Password)
	p.AddPlugin(t, admin, fakes.PluginPackage(t, fakes.PluginManifest("fake"), "ok"), "abc")
	waitPlugin(t, p, admin, "abc", "fake", "running")

	w := p.Do("GET", "/api/servers/abc/plugins/fake/page", "", admin)
	want(t, w, 200)
	var page pluginkit.Page
	must(t, json.Unmarshal(w.Body.Bytes(), &page))
	// Markup stays text: it is in the JSON as it was written, for textContent.
	script := "<script>alert(1)</script>"
	form, table, list := page.Blocks[2], page.Blocks[3], page.Blocks[4]
	for _, text := range []string{page.Views[0].Name, page.Blocks[0].Text, page.Blocks[1].Text, form.Submit,
		form.Fields[0].Label, form.Fields[0].Help, form.Fields[0].Value.(string), table.Columns[0], table.Rows[0].Cells[0],
		table.Rows[0].Buttons[0].Label, list.Items[0].Text, list.Items[0].Detail} {
		if text != script {
			t.Errorf("got %q", text)
		}
	}
	if len(page.Blocks) != 5 || len(form.Fields) != 2 || page.Blocks[1].Level != "info" {
		t.Errorf("kept something unknown: %s", w.Body)
	}
	if strings.Contains(w.Body.String(), "hunter2") || !form.Fields[1].Set {
		t.Error("a secret was sent")
	}
	for i, url := range []string{"", "", "https://example.com/x", ""} {
		if list.Items[i].URL != url {
			t.Errorf("link %d is %q", i, list.Items[i].URL)
		}
	}
	if v := table.Rows[0].Buttons[0].Values; len(v) != 1 || v["b"] != "c" {
		t.Errorf("button values %v", v)
	}

	act := func(cookie *http.Cookie, action string) *httptest.ResponseRecorder {
		return p.Do("POST", "/api/servers/abc/plugins/fake/actions/"+action, `{"values":{"n":"x","s":"shh-secret"}}`, cookie)
	}
	want(t, act(viewer, "refresh"), 200)
	want(t, act(viewer, "save"), 403)
	want(t, act(viewer, "danger"), 403)
	for _, c := range []*http.Cookie{viewer, admin} {
		want(t, act(c, "undeclared"), 404)
	}
	if w := act(admin, "danger"); w.Code != 200 || !strings.Contains(w.Body.String(), `"field":"n"`) {
		t.Errorf("%d %s", w.Code, w.Body)
	}
	waitLog(t, m, "fake", "action danger on abc by admin")
	if log := pluginLines(m, "fake"); strings.Contains(log, "action save ") || strings.Contains(log, "undeclared") {
		t.Error("a refused action reached the plugin")
	}
	audit, err := os.ReadFile(filepath.Join(m.DataDir, "panel", "audit.log"))
	must(t, err)
	if !strings.Contains(string(audit), "fake danger") || strings.Contains(string(audit), "shh-secret") {
		t.Errorf("the audit log: %s", audit)
	}

	// The tab is for those with the permission page.needs gives.
	if pluginState(t, p, viewer, "abc", "fake").Page == nil {
		t.Error("the viewer lost a tab they may open")
	}
	manage := testManifest(t, "secretive")
	manage.Page.Needs = auth.PermManage
	p.AddPlugin(t, admin, fakes.PluginPackage(t, manage, "ok"), "abc")
	waitPlugin(t, p, admin, "abc", "secretive", "running")
	if pluginState(t, p, viewer, "abc", "secretive").Plugin != "" {
		t.Error("a viewer was told of a tab they can't open")
	}
	want(t, p.Do("GET", "/api/servers/abc/plugins/secretive/page", "", viewer), 403)
	want(t, p.Do("GET", "/api/servers/abc/plugins/nothing/page", "", admin), 404)
}

func TestPluginCrashes(t *testing.T) {
	m, p, admin := pluginPanel(t)
	p.AddPlugin(t, admin, fakes.PluginPackage(t, fakes.PluginManifest("once"), "crashonce"), "abc")
	waitPlugin(t, p, admin, "abc", "once", "running")
	waitLog(t, m, "once", "the plugin stopped")

	p.AddPlugin(t, admin, fakes.PluginPackage(t, fakes.PluginManifest("always"), "crash"), "abc")
	waitPlugin(t, p, admin, "abc", "always", "failed")
	if n := strings.Count(pluginLines(m, "always"), "crashing on purpose"); n != pluginCrashes {
		t.Errorf("ran %d times", n)
	}
	want(t, p.Do("GET", "/api/servers/abc/plugins/always/page", "", admin), 503)
	// Kept off across a restart of the panel, until an admin says.
	// It shows as failed just before that is written down.
	waitFor(t, "the failure to be saved", func() bool {
		var state struct{ Failed string }
		return ReadJSONFile(filepath.Join(m.plugins.dir("always"), "state.json"), &state) == nil && state.Failed != ""
	})
	want(t, p.Do("PATCH", "/api/servers/abc/plugins/always", `{"enabled":true}`, admin), 204)
	waitFor(t, "another round", func() bool { return strings.Count(pluginLines(m, "always"), "crashing on purpose") > pluginCrashes })
	panelWorks(t, m, p, admin)
}

func TestPluginThatNeverAnswers(t *testing.T) {
	m, p, admin := pluginPanel(t)
	m.plugins.callTimeout = 200 * time.Millisecond
	p.AddPlugin(t, admin, fakes.PluginPackage(t, fakes.PluginManifest("mute"), "mute"), "abc")
	waitPlugin(t, p, admin, "abc", "mute", "running")
	want(t, p.Do("GET", "/api/servers/abc/plugins/mute/page", "", admin), 504)
	want(t, p.Do("POST", "/api/servers/abc/plugins/mute/actions/save", `{}`, admin), 504)
	panelWorks(t, m, p, admin)
}

func TestPluginThatFloods(t *testing.T) {
	m, p, admin := pluginPanel(t)
	p.AddPlugin(t, admin, fakes.PluginPackage(t, fakes.PluginManifest("flood"), "flood"), "abc")
	waitLog(t, m, "flood", "the plugin stopped")
	waitPlugin(t, p, admin, "abc", "flood", "failed")
	panelWorks(t, m, p, admin)
}

func TestPluginThatSendsRubbish(t *testing.T) {
	m, p, admin := pluginPanel(t)
	p.AddPlugin(t, admin, fakes.PluginPackage(t, fakes.PluginManifest("junk"), "garbage"), "abc")
	waitLog(t, m, "junk", "isn't JSON-RPC")
	waitLog(t, m, "junk", "larger than 1 MB")
	waitLog(t, m, "junk", "subscribed <nil>")
	want(t, p.Do("GET", "/api/servers/abc/plugins/junk/page", "", admin), 200)
	panelWorks(t, m, p, admin)
}

func TestPluginThatWillNotStop(t *testing.T) {
	m, p, admin := pluginPanel(t)
	p.AddPlugin(t, admin, fakes.PluginPackage(t, fakes.PluginManifest("stubborn"), "stubborn"), "abc")
	waitPlugin(t, p, admin, "abc", "stubborn", "running")
	conn := m.plugins.running("stubborn")
	want(t, p.Do("PATCH", "/api/servers/abc/plugins/stubborn", `{"enabled":false}`, admin), 204)
	select {
	case <-conn.gone:
	case <-time.After(10 * time.Second):
		t.Fatal("it was not killed")
	}
	want(t, p.Do("PATCH", "/api/servers/abc/plugins/stubborn", `{"enabled":true}`, admin), 204)
	waitPlugin(t, p, admin, "abc", "stubborn", "running")
	conn = m.plugins.running("stubborn")
	panelWorks(t, m, p, admin)
	// Stopping the panel leaves no plugin behind.
	m.Close(5 * time.Second)
	select {
	case <-conn.gone:
	default:
		t.Fatal("still running after the panel stopped")
	}
}

// Every method, with each permission alone, on a server with and without the
// plugin.
func TestPluginMethodPermissions(t *testing.T) {
	needs := map[string]auth.Permission{
		"servers.list": auth.PermView, "servers.get": auth.PermView, "console.recent": auth.PermView, "content.list": auth.PermView,
		"backups.list": auth.PermView, "events.subscribe": auth.PermView, "message.send": auth.PermMessage,
		"servers.start": auth.PermControl, "servers.stop": auth.PermControl, "servers.restart": auth.PermControl,
		"backups.create": auth.PermControl, "servers.command": auth.PermCommand, "updates.options": auth.PermContent,
		"updates.check": auth.PermContent, "updates.start": auth.PermContent,
		"networks.updates.check": auth.PermContent, "networks.updates.start": auth.PermContent,
		"servers.files": auth.PermFiles, "java.get": auth.PermFiles, "site.publish": auth.PermSite,
		"storage.get": "", "storage.set": "", "page.changed": "",
	}
	if len(needs) != len(pluginMethods) {
		t.Errorf("%d methods, %d listed", len(pluginMethods), len(needs))
	}
	m, p, admin := pluginPanel(t)
	paneltest.Named(t, m.Manager, "other", platform.KindVanilla)
	// Versions would be asked of Mojang.
	offline := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(offline.Close)
	m.Installer.ManifestURL = offline.URL

	all := []auth.Permission{auth.PermView, auth.PermMessage, auth.PermControl, auth.PermCommand, auth.PermContent, auth.PermFiles, auth.PermSite}
	for _, has := range all {
		id := "has-" + string(has)
		p.AddPlugin(t, admin, fakes.PluginPackage(t, fakes.PluginManifest(id, has), "mute"), "abc")
		waitPlugin(t, p, admin, "abc", id, "running")
		conn := m.plugins.running(id)
		for method, need := range needs {
			call := func(server, network string) error {
				params, _ := json.Marshal(map[string]any{"server": server, "network": network, "command": "say hi",
					"key": "k", "parts": []messagePart{{Text: "hi"}}})
				_, err := m.plugins.call(conn, method, params)
				return err
			}
			status := func(err error) int {
				ue, _ := errors.AsType[apierr.Error](err)
				return ue.Status
			}
			byNetwork := pluginMethods[method].network
			server := "abc"
			if byNetwork {
				server = ""
			}
			err := call(server, "")
			allowed := need == "" || need == has
			if refused := status(err) == 403; allowed == refused {
				t.Errorf("%s with %s: %v", method, has, err)
			}
			if method == "servers.list" || method == "events.subscribe" || method == "java.get" {
				continue
			}
			// What it isn't installed on is answered like what isn't there.
			for _, id := range []string{"other", "nothing", "../abc"} {
				var err error
				want := "server not found"
				if byNetwork {
					err, want = call("", id), "network not found"
				} else {
					err = call(id, "")
				}
				if err == nil || err.Error() != want {
					t.Errorf("%s with %s on %q: %v", method, has, id, err)
				}
			}
			// Naming a server where a network goes must not reach shared data.
			if byNetwork && status(call("abc", "")) != 400 {
				t.Errorf("%s took a server", method)
			}
		}
		if has == auth.PermView {
			out, err := m.plugins.call(conn, "servers.list", nil)
			must(t, err)
			if list := out.([]pluginServer); len(list) != 1 || list[0].ID != "abc" || !slices.Contains(list[0].Events, "chat") {
				t.Errorf("listed %+v", list)
			}
		}
		want(t, p.Do("DELETE", "/api/servers/abc/plugins/"+id, "", admin), 204)
		if err := func() error {
			_, err := m.plugins.call(conn, "servers.get", []byte(`{"server":"abc"}`))
			return err
		}(); err == nil {
			t.Error("a removed plugin can still call")
		}
	}
	if m.Get("abc").View().State != server.StateStopped {
		t.Error("a call without an EULA started the server")
	}
}

func TestPluginPerServer(t *testing.T) {
	m, p, admin := pluginPanel(t)
	paneltest.Named(t, m.Manager, "two", platform.KindVanilla)
	p.AddPlugin(t, admin, fakes.PluginPackage(t, fakes.PluginManifest("fake"), "ok"), "abc", "two")
	waitLog(t, m, "fake", "added abc in abc")
	waitLog(t, m, "fake", "added two in two")
	conn := m.plugins.running("fake")
	call := func(method, params string) (string, error) {
		out, err := m.plugins.call(conn, method, []byte(params))
		b, _ := json.Marshal(out)
		return string(b), err
	}
	for _, params := range []string{
		`{"network":"abc","key":"channel","value":"one"}`, `{"network":"two","key":"channel","value":"second"}`,
		`{"key":"bot","value":"shared"}`,
	} {
		_, err := call("storage.set", params)
		must(t, err)
	}
	for params, value := range map[string]string{
		`{"network":"abc","key":"channel"}`: `"one"`, `{"network":"two","key":"channel"}`: `"second"`,
		`{"key":"bot"}`: `"shared"`, `{"network":"abc","key":"bot"}`: `null`,
	} {
		if got, err := call("storage.get", params); err != nil || got != `{"value":`+value+`}` {
			t.Errorf("%s: %s %v", params, got, err)
		}
	}
	if _, err := call("storage.set", `{"key":"big","value":"`+strings.Repeat("a", maxPluginStorage)+`"}`); err == nil {
		t.Error("stored more than the limit")
	}
	for _, path := range []string{m.plugins.SettingsPath("abc", "fake"), m.plugins.sharedPath("fake")} {
		info, err := os.Stat(path)
		must(t, err)
		if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
			t.Errorf("%s is %v", path, info.Mode())
		}
	}

	want(t, p.Do("DELETE", "/api/servers/abc/plugins/fake", "", admin), 204)
	waitLog(t, m, "fake", "removed abc from abc")
	if got, err := call("storage.get", `{"network":"two","key":"channel"}`); err != nil || got != `{"value":"second"}` {
		t.Errorf("the other server: %s %v", got, err)
	}
	if m.plugins.running("fake") != conn {
		t.Error("the process was restarted")
	}
	// Deleting the last server with it takes the program and its data away.
	must(t, m.Delete("two"))
	if _, err := os.Lstat(m.plugins.dir("fake")); err == nil {
		t.Error("the program stayed")
	}
	trash, err := filepath.Glob(filepath.Join(m.DataDir, "trash", "*-plugin-fake", "storage.json"))
	must(t, err)
	if len(trash) != 1 {
		t.Error("the shared data is not in the trash")
	}
	select {
	case <-conn.gone:
	default:
		t.Error("still running")
	}
	w := p.Do("GET", "/api/plugins", "", admin)
	want(t, w, 200)
	if strings.TrimSpace(w.Body.String()) != "[]" {
		t.Errorf("still listed: %s", w.Body)
	}
}

func TestPluginUpdateAsksForMore(t *testing.T) {
	m, p, admin := pluginPanel(t)
	paneltest.Named(t, m.Manager, "two", platform.KindVanilla)
	p.AddPlugin(t, admin, fakes.PluginPackage(t, fakes.PluginManifest("fake"), "ok"), "abc", "two")
	waitPlugin(t, p, admin, "abc", "fake", "running")
	_, err := m.plugins.call(m.plugins.running("fake"), "storage.set", []byte(`{"network":"abc","key":"k","value":1}`))
	must(t, err)

	next := testManifest(t, "fake", auth.PermView, auth.PermCommand)
	next.Version = "2.0.0"
	w := p.Do("POST", "/api/plugins/upload", string(fakes.PluginPackage(t, next, "ok")), admin)
	want(t, w, 200)
	var up PluginUploadView
	must(t, json.Unmarshal(w.Body.Bytes(), &up))
	if len(up.Affects) != 2 {
		t.Errorf("affects %v", up.Affects)
	}
	want(t, p.Do("POST", "/api/plugins", `{"uploadId":"`+up.UploadID+`"}`, admin), 204)
	// Neither server gives it anything until an admin agrees.
	for _, server := range []string{"abc", "two"} {
		if got := pluginState(t, p, admin, server, "fake"); got.State != "approval" || got.Page != nil {
			t.Errorf("%s: %+v", server, got)
		}
		if _, ok := m.plugins.principal("fake", server); ok {
			t.Error("it kept its permissions")
		}
	}
	if m.plugins.running("fake") != nil {
		t.Error("the new program runs before anyone agreed")
	}
	want(t, p.Do("POST", "/api/servers/abc/plugins", `{"plugin":"fake","permissions":["view"]}`, admin), 409)
	want(t, p.Do("POST", "/api/servers/abc/plugins", `{"plugin":"fake","permissions":["view","command"]}`, admin), 204)
	waitPlugin(t, p, admin, "abc", "fake", "running")
	if got := pluginState(t, p, admin, "two", "fake"); got.State != "approval" {
		t.Errorf("two: %s", got.State)
	}
	got, err := m.plugins.stored("fake", "abc", "k")
	must(t, err)
	if string(got) != "1" {
		t.Errorf("settings lost: %s", got)
	}
}

// What is installed comes back when the panel is started again.
func TestPluginsAfterRestart(t *testing.T) {
	m, p, admin := pluginPanel(t)
	p.AddPlugin(t, admin, fakes.PluginPackage(t, fakes.PluginManifest("fake"), "ok"), "abc")
	waitPlugin(t, p, admin, "abc", "fake", "running")
	m.Close(5 * time.Second)

	again, err := openApp(m.DataDir)
	must(t, err)
	again.plugins.RunAs(fakes.PluginCommand)
	p2 := testPanel(t, again)
	t.Cleanup(func() { again.Close(5 * time.Second) })
	waitLog(t, again, "fake", "added abc in abc")
	if _, ok := p2.m.plugins.principal("fake", "abc"); !ok {
		t.Error("not installed")
	}
}

func TestPluginPackages(t *testing.T) {
	manifest := func(edit func(*PluginManifest)) string {
		m := testManifest(t, "fake")
		edit(&m)
		b, _ := json.Marshal(m)
		return string(b)
	}
	good := manifest(func(*PluginManifest) {})
	program := zipEntry{Name: "bin/plugin", Content: "ok"}
	with := func(entries ...zipEntry) []zipEntry {
		return append([]zipEntry{{Name: "plugin.json", Content: good}, program}, entries...)
	}
	only := func(json string) []zipEntry {
		return []zipEntry{{Name: "plugin.json", Content: json}, program}
	}
	cases := map[string][]zipEntry{
		"escaping":         with(zipEntry{Name: "../escape", Content: "x"}),
		"absolute":         with(zipEntry{Name: "/etc/escape", Content: "x"}),
		"backslash":        with(zipEntry{Name: `..\escape`, Content: "x"}),
		"drive":            with(zipEntry{Name: "C:/escape", Content: "x"}),
		"device":           with(zipEntry{Name: "bin/CON.txt", Content: "x"}),
		"link":             with(zipEntry{Name: "link", Content: "/etc/passwd", Mode: fs.ModeSymlink | 0o777}),
		"twice":            with(zipEntry{Name: "bin/PLUGIN", Content: "x"}),
		"oversized":        with(zipEntry{Name: "big", Content: strings.Repeat("a", 2000)}),
		"no manifest":      {program},
		"no program":       {{Name: "plugin.json", Content: good}},
		"other system":     only(manifest(func(m *PluginManifest) { m.Programs = map[string]string{"plan9-386": "bin/plugin"} })),
		"escaping program": only(manifest(func(m *PluginManifest) { m.Programs[thisSystem()] = "../bin/plugin" })),
		"unknown api":      only(manifest(func(m *PluginManifest) { m.API = 2 })),
		"manage":           only(manifest(func(m *PluginManifest) { m.Permissions = []auth.Permission{auth.PermManage} })),
		"unknown perm":     only(manifest(func(m *PluginManifest) { m.Permissions = []auth.Permission{"root"} })),
		"bad id":           only(manifest(func(m *PluginManifest) { m.ID = "../fake" })),
		"device id":        only(manifest(func(m *PluginManifest) { m.ID = "nul" })),
		"long id":          only(manifest(func(m *PluginManifest) { m.ID = strings.Repeat("a", 33) })),
		"hidden name":      only(manifest(func(m *PluginManifest) { m.Name = "a\u202eb" })),
		"public action":    only(manifest(func(m *PluginManifest) { m.Actions = map[string]auth.Permission{"x": auth.PermPublic} })),
		"action path":      only(manifest(func(m *PluginManifest) { m.Actions = map[string]auth.Permission{"a/b": auth.PermView} })),
		"page for nobody":  only(manifest(func(m *PluginManifest) { m.Page.Needs = "" })),
	}
	for name, entries := range cases {
		dir := t.TempDir()
		archive := filepath.Join(dir, "p.zip")
		must(t, os.WriteFile(archive, fakes.ZipOf(t, entries...), 0o600))
		if _, err := unpackPlugin(archive, filepath.Join(dir, "out"), 1500); err == nil {
			t.Errorf("%s was accepted", name)
		}
		if _, err := os.Lstat(filepath.Join(dir, "escape")); err == nil {
			t.Errorf("%s wrote outside", name)
		}
	}
	dir := t.TempDir()
	archive := filepath.Join(dir, "p.zip")
	must(t, os.WriteFile(archive, fakes.ZipOf(t, with()...), 0o600))
	_, err := unpackPlugin(archive, filepath.Join(dir, "out"), 1500)
	must(t, err)
}

func TestOfficialPlugin(t *testing.T) {
	m, p, admin := pluginPanel(t)
	pkg := fakes.PluginPackage(t, fakes.PluginManifest("fake"), "ok")
	served := pkg
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/"+testRelease.Version+"/fake.cwplugin" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(served)
	}))
	t.Cleanup(fake.Close)
	m.plugins.officialBase = fake.URL + "/"
	sum := sha256.Sum256(pkg)
	list, _ := json.Marshal([]OfficialPlugin{{ID: "fake", Name: "Fake", Version: "1.0.0", SHA256: hex.EncodeToString(sum[:])}})
	m.plugins.release.Official = base64.StdEncoding.EncodeToString(list)

	served = fakes.PluginPackage(t, fakes.PluginManifest("fake"), "other")
	if w := p.Do("POST", "/api/plugins/fetch", `{"id":"fake"}`, admin); w.Code != 502 || !strings.Contains(w.Body.String(), "checksum") {
		t.Errorf("a changed download: %d %s", w.Code, w.Body)
	}
	served = pkg
	want(t, p.Do("POST", "/api/plugins/fetch", `{"id":"nothing"}`, admin), 404)
	want(t, p.Do("POST", "/api/plugins/fetch", `{"id":"fake"}`, admin), 200)
}

func TestPluginReceivesEvents(t *testing.T) {
	m, p, admin := pluginPanel(t)
	other := paneltest.Named(t, m.Manager, "other", platform.KindVanilla)
	p.AddPlugin(t, admin, fakes.PluginPackage(t, fakes.PluginManifest("fake"), "ok"), "abc")
	waitLog(t, m, "fake", "subscribed <nil>")
	s := m.Get("abc")
	other.Hear("[12:00:00] [Server thread/INFO]: Mallory joined the game") // not this plugin's
	must(t, s.AcceptEULA())
	must(t, s.Start())
	waitState(t, s, server.StateRunning)
	waitLog(t, m, "fake", `"type":"start","server":"abc","network":"abc"`)
	must(t, s.Command("Steve joined the game"))
	waitLog(t, m, "fake", `"type":"join"`)
	must(t, s.Command("<Steve> hi"))
	waitLog(t, m, "fake", `"type":"chat"`)
	must(t, s.Command("Steve drowned"))
	waitLog(t, m, "fake", `"type":"death"`)
	must(t, backupsOf(s).StartBackup(backup.ReasonManual))
	waitLog(t, m, "fake", `"type":"backup"`)
	waitFor(t, "the backup", func() bool { return s.View().Job == nil })
	must(t, s.Command("crash"))
	waitLog(t, m, "fake", `"type":"crash"`)
	must(t, s.Start())
	waitState(t, s, server.StateRunning)
	must(t, s.Stop(false))
	waitLog(t, m, "fake", `"type":"stop"`)
	log := pluginLines(m, "fake")
	if strings.Contains(log, "Mallory") || strings.Contains(log, `"type":"console"`) || !strings.Contains(log, `"ok":true`) {
		t.Errorf("events:\n%s", log)
	}
}

// A plugin that does not keep up loses the oldest events and is told how many.
func TestPluginEventQueue(t *testing.T) {
	c := &pluginConn{wake: make(chan struct{}, 1), types: map[string]bool{"chat": true}}
	start := time.Now()
	for i := range pluginQueue + 25 {
		c.Event(pluginkit.Event{Type: "chat", Message: fmt.Sprint(i)})
	}
	c.Event(pluginkit.Event{Type: "join"})
	if len(c.events) != pluginQueue || c.dropped != 25 || !strings.Contains(string(c.events[0]), `"message":"25"`) {
		t.Errorf("%d queued, %d dropped", len(c.events), c.dropped)
	}
	if time.Since(start) > 5*time.Second {
		t.Error("queueing waited")
	}
}

func TestPluginMessages(t *testing.T) {
	nasty := "a\"b\\c\n\r\x00§k @e\u2028{\"text\":\"x\"}"
	got, err := tellraw(platform.KindVanilla, []messagePart{{Text: nasty, Color: "red"}, {Text: "!"}})
	must(t, err)
	var parts []any
	must(t, json.Unmarshal([]byte(strings.TrimPrefix(got, "tellraw @a ")), &parts))
	if strings.ContainsAny(got, "\r\n\x00§") || len(parts) != 3 ||
		parts[1].(map[string]any)["text"] != "a\"b\\ck @e{\"text\":\"x\"}" {
		t.Errorf("%q", got)
	}
	got, err = tellraw(platform.KindBedrock, []messagePart{{Text: "§4hi", Color: "green"}, {Text: "you"}})
	must(t, err)
	if got != `tellraw @a {"rawtext":[{"text":"§a4hi§ryou"}]}` {
		t.Errorf("%q", got)
	}
	for _, parts := range [][]messagePart{
		nil, {{Text: "\n"}}, {{Text: strings.Repeat("é", 257)}}, {{Text: strings.Repeat("a", 200)}, {Text: strings.Repeat("a", 57)}},
		{{Text: "x", Color: "red\"}"}},
	} {
		if _, err := tellraw(platform.KindVanilla, parts); err == nil {
			t.Errorf("%v was sent", parts)
		}
	}
	_, err = tellraw(platform.KindVanilla, []messagePart{{Text: strings.Repeat("é", 256)}})
	must(t, err)
}

// The example plugin, built and run as it would be, greets a player.
func TestExamplePlugin(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a program")
	}
	program := filepath.Join(t.TempDir(), "example")
	if runtime.GOOS == "windows" {
		program += ".exe"
	}
	build := exec.Command("go", "build", "-o", program, "craftwarden/plugins/example")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	binary, err := os.ReadFile(program)
	must(t, err)
	var manifest map[string]any
	b, err := os.ReadFile("../../plugins/example/plugin.json")
	must(t, err)
	must(t, json.Unmarshal(b, &manifest))
	manifest["programs"] = map[string]string{thisSystem(): "bin/example.exe"}
	b, err = json.Marshal(manifest)
	must(t, err)

	m, s := testServer(t)
	p := testPanel(t, m)
	admin := p.MustSetup(t)
	p.AddPlugin(t, admin, fakes.ZipOf(t, zipEntry{Name: "plugin.json", Content: string(b)},
		zipEntry{Name: "bin/example.exe", Content: string(binary)}), "abc")
	waitPlugin(t, p, admin, "abc", "example", "running")
	var w *httptest.ResponseRecorder
	want(t, p.Do("POST", "/api/servers/abc/plugins/example/actions/save", `{"values":{"greeting":"Ahoy {player}"}}`, admin), 200)
	w = p.Do("GET", "/api/servers/abc/plugins/example/page", "", admin)
	want(t, w, 200)
	if !strings.Contains(w.Body.String(), "Ahoy {player}") {
		t.Errorf("page: %s", w.Body)
	}
	must(t, s.AcceptEULA())
	must(t, s.Start())
	waitState(t, s, server.StateRunning)
	// The plugin subscribes as it starts; give it that moment.
	conn := m.plugins.running("example")
	waitFor(t, "the subscription", func() bool { conn.mu.Lock(); defer conn.mu.Unlock(); return conn.types["join"] })
	must(t, s.Command("Steve joined the game"))
	waitFor(t, "the greeting", func() bool {
		lines, _ := s.LinesFrom(0)
		return slices.ContainsFunc(lines, func(l string) bool { return strings.HasPrefix(l, "> tellraw @a") && strings.Contains(l, "Ahoy Steve") })
	})
	m.Close(5 * time.Second)
	select {
	case <-conn.gone:
	default:
		t.Fatal("the plugin is still running")
	}
}

// sharedNetwork puts "abc" and "two" in one network, whose id is neither.
func sharedNetwork(t *testing.T) (*app, panel, *http.Cookie) {
	t.Helper()
	m, _ := testServer(t)
	m.Hooks.NetworkOf = func(server string) string {
		if server == "abc" || server == "two" {
			return "hub"
		}
		return server
	}
	m.plugins.RunAs(fakes.PluginCommand)
	p := testPanel(t, m)
	paneltest.Named(t, m.Manager, "two", platform.KindVanilla)
	return m, p, p.MustSetup(t)
}

func TestPluginOnANetwork(t *testing.T) {
	m, p, admin := sharedNetwork(t)
	other := paneltest.Named(t, m.Manager, "other", platform.KindVanilla)
	p.AddPlugin(t, admin, fakes.PluginPackage(t, fakes.PluginManifest("fake", auth.PermView, auth.PermCommand), "ok"), "abc")
	// Added through one server, it is on both.
	waitLog(t, m, "fake", "added abc in hub")
	waitLog(t, m, "fake", "added two in hub")
	waitLog(t, m, "fake", "subscribed <nil>")
	if got := pluginState(t, p, admin, "two", "fake"); got.State != "running" || got.Page == nil {
		t.Errorf("two: %+v", got)
	}
	if other.View().Network != "other" || m.Get("two").View().Network != "hub" {
		t.Error("the Server's network is wrong")
	}
	m.Get("two").Hear("[12:00:00] [Server thread/INFO]: Steve joined the game")
	waitLog(t, m, "fake", `"server":"two","network":"hub"`)

	conn := m.plugins.running("fake")
	call := func(method, params string) error {
		_, err := m.plugins.call(conn, method, []byte(params))
		return err
	}
	must(t, call("servers.get", `{"server":"two"}`))
	must(t, call("storage.set", `{"network":"hub","key":"channel:two","value":"x"}`))
	for params, want := range map[string]string{
		`{"network":"abc","key":"k"}`: "network not found", `{"network":"two","key":"k"}`: "network not found",
	} {
		if err := call("storage.get", params); err == nil || err.Error() != want {
			t.Errorf("%s: %v", params, err)
		}
	}
	if err := call("servers.get", `{"server":"hub"}`); err == nil || err.Error() != "server not found" {
		t.Errorf("a network's id passed for a server's: %v", err)
	}
	if err := call("servers.get", `{"server":"other"}`); err == nil {
		t.Error("reached a server outside the network")
	}
	want(t, p.Do("GET", "/api/servers/two/plugins/fake/page", "", admin), 200)
	want(t, p.Do("POST", "/api/servers/two/plugins/fake/actions/refresh", `{}`, admin), 200)
	waitLog(t, m, "fake", "action refresh on hub")

	// Someone limited to one server of the network gets none of it.
	limited := auth.Principal{Name: "lee", Permissions: auth.RolePermissions[auth.RoleAdmin], Servers: []string{"abc"}}
	both := limited
	both.Servers = []string{"abc", "two"}
	h := m.plugins
	refused := func(what string, err error) {
		t.Helper()
		if ue, _ := errors.AsType[apierr.Error](err); ue.Status != 403 {
			t.Errorf("%s: %v", what, err)
		}
	}
	if list := h.OnServer("abc", limited); len(list) != 0 {
		t.Errorf("shown %+v", list)
	}
	_, _, err := h.openPage("abc", "fake", limited)
	refused("the page", err)
	_, _, _, err = h.mayAct("abc", "fake", "refresh", limited)
	refused("an action", err)
	refused("adding", h.install("abc", "fake", []auth.Permission{auth.PermView, auth.PermCommand}, limited))
	refused("turning off", h.setEnabled("abc", "fake", false, limited))
	refused("removing", h.remove("abc", "fake", limited))
	if list := h.OnServer("abc", both); len(list) != 1 || list[0].Page == nil {
		t.Errorf("both: %+v", list)
	}
	_, _, _, err = h.mayAct("abc", "fake", "refresh", both)
	must(t, err)

	// The plugins stay while the network has a server, and go with the last.
	must(t, m.Delete("two"))
	waitLog(t, m, "fake", "removed two from hub")
	if _, ok := h.principal("fake", "abc"); !ok {
		t.Fatal("removed with another server of the network left")
	}
	got, err := h.stored("fake", "hub", "channel:two")
	must(t, err)
	if string(got) != `"x"` {
		t.Errorf("settings: %s", got)
	}
	must(t, m.Delete("abc"))
	for _, path := range []string{h.networkDir("hub"), h.dir("fake")} {
		if _, err := os.Lstat(path); err == nil {
			t.Errorf("%s stayed", path)
		}
	}
	trash, err := filepath.Glob(filepath.Join(m.DataDir, "trash", "*-network-hub", "plugins", "fake.json"))
	must(t, err)
	if len(trash) != 1 {
		t.Error("the network's settings are not in the trash")
	}
}

// A server that changes network is removed from the old one and added to the
// new one.
func TestPluginServerChangesNetwork(t *testing.T) {
	m, p, admin := pluginPanel(t)
	// Set before the plugin runs, as its calls read it.
	var moved atomic.Bool
	m.Hooks.NetworkOf = func(server string) string {
		if moved.Load() {
			return "hub"
		}
		return server
	}
	p.AddPlugin(t, admin, fakes.PluginPackage(t, fakes.PluginManifest("fake"), "ok"), "abc")
	waitLog(t, m, "fake", "added abc in abc")
	h := m.plugins
	h.mu.Lock()
	h.putLocked("hub", "fake", h.installs["abc"]["fake"])
	moved.Store(true)
	h.reconcileLocked()
	h.mu.Unlock()
	waitLog(t, m, "fake", "removed abc from abc")
	waitLog(t, m, "fake", "added abc in hub")
}

// Nobody gets a plugin stopped by asking for its page, and what it stores can't
// grow past the limit on the way to the disk.
func TestPluginAsksAndStorageAreLimited(t *testing.T) {
	m, p, admin := pluginPanel(t)
	p.AddPlugin(t, admin, fakes.PluginPackage(t, fakes.PluginManifest("fake"), "ok"), "abc")
	waitPlugin(t, p, admin, "abc", "fake", "running")
	codes := map[int]int{}
	for range pluginFlood + 100 {
		codes[p.Do("GET", "/api/servers/abc/plugins/fake/page", "", admin).Code]++
	}
	if codes[200] != pluginUserAsks || codes[429] != pluginFlood+100-pluginUserAsks {
		t.Errorf("answers: %v", codes)
	}
	waitPlugin(t, p, admin, "abc", "fake", "running")

	conn := m.plugins.running("fake")
	set := func(value string) error {
		_, err := m.plugins.call(conn, "storage.set", []byte(`{"network":"abc","key":"k","value":`+value+`}`))
		return err
	}
	must(t, set(strings.Repeat("[", 500)+strings.Repeat("1,", 50_000)+"1"+strings.Repeat("]", 500)))
	fi, err := os.Stat(m.plugins.SettingsPath("abc", "fake"))
	must(t, err)
	if fi.Size() > maxPluginStorage {
		t.Errorf("saved as %d bytes", fi.Size())
	}
	// Each of these is written as six bytes.
	if set(`"`+strings.Repeat("<", 200_000)+`"`) == nil {
		t.Error("stored more than the limit")
	}

	// Spaces are not stored, or they would be held without being counted.
	must(t, set("["+strings.Repeat(" ", 900_000)+"]"))
	got, err := m.plugins.stored("fake", "abc", "k")
	must(t, err)
	if string(got) != "[]" {
		t.Errorf("kept %d bytes", len(got))
	}

	// A long line in an event is cut.
	queued := &pluginConn{wake: make(chan struct{}, 1), types: map[string]bool{server.EventAdvancement: true}}
	long := strings.Repeat("x", 500_000)
	queued.Event(pluginkit.Event{Type: server.EventAdvancement, Player: long, Title: long, Message: long, Line: long})
	if len(queued.events) != 1 || len(queued.events[0]) > 20_000 {
		t.Error("an event was queued whole")
	}
}

// testManifest is the pretend plugin's, for changing it.
func testManifest(t *testing.T, id string, perms ...auth.Permission) PluginManifest {
	t.Helper()
	var m PluginManifest
	must(t, json.Unmarshal(fakes.PluginManifest(id, perms...), &m))
	return m
}

// An extension starts an update, which holds the server while it asks what the
// extension may do, just as the extensions are gone through for another reason.
func TestUpdateByAnExtensionMeetsAnother(t *testing.T) {
	m, s, _ := updatable(t, "a")
	c, err := updatesOf(s).CheckUpdate(t.Context(), "26.4", "")
	must(t, err)
	h := m.plugins
	call := &pluginCall{h: h, conn: &pluginConn{id: "updater"}, need: "content"}
	call.in.Server = "abc"
	asked, going := make(chan struct{}), make(chan struct{})
	go func() {
		<-asked
		h.mu.Lock()
		defer h.mu.Unlock()
		close(going)
		h.activeLocked("discord")
	}()
	ended := make(chan error, 1)
	go func() {
		ended <- updatesOf(s).StartUpdate(c.CheckID, nil, nil, func() error {
			close(asked)
			<-going
			return call.may()
		})
	}()
	select {
	case err := <-ended:
		if err == nil {
			t.Error("an extension that isn't installed started an update")
		}
	case <-time.After(10 * time.Second):
		panic("the update and the extensions wait for each other") // so would the clean-up
	}
}

func TestFilesAddedByHandHoldNoVersionBack(t *testing.T) {
	check := func(unknown bool) WorldCheck {
		return WorldCheck{Items: []update.UpdateItem{{Status: "missing", Unknown: unknown}}}
	}
	if !check(true).Ready() || check(false).Ready() || (WorldCheck{Error: "refused"}).Ready() {
		t.Fatal("the wrong worlds are ready")
	}
}
