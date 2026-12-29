package main

// What must stay the same while the code moves into folders: the routes and
// their permissions, the tools for AI agents, the shape of the JSON answers and
// what a data folder holds. Each is compared with a file in testdata/recorded/.
// To accept a change that is meant: CRAFTWARDEN_RECORD=1 go test -run Recorded .

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"craftwarden/internal/auth"
	"craftwarden/internal/catalog"
	"craftwarden/internal/fakes"
	"craftwarden/internal/paneltest"
	"craftwarden/internal/platform"
	"craftwarden/internal/server"
)

func recording() bool { return os.Getenv("CRAFTWARDEN_RECORD") == "1" }

// recorded compares text with what was recorded under this name.
func recorded(t *testing.T, name, text string) {
	t.Helper()
	path := filepath.Join("testdata", "recorded", name)
	text = strings.TrimRight(text, "\n") + "\n"
	if recording() {
		must(t, os.MkdirAll(filepath.Dir(path), 0o755))
		must(t, os.WriteFile(path, []byte(text), 0o644))
		return
	}
	b, err := os.ReadFile(path)
	must(t, err)
	was, is := strings.Split(string(b), "\n"), strings.Split(text, "\n")
	for _, line := range was {
		if !slices.Contains(is, line) {
			t.Errorf("%s: gone:  %s", name, line)
		}
	}
	for _, line := range is {
		if !slices.Contains(was, line) {
			t.Errorf("%s: added: %s", name, line)
		}
	}
	if !t.Failed() && string(b) != text {
		t.Errorf("%s: the lines are the same, but not their order or number", name)
	}
}

// Ids and times differ on every run.
var (
	randomID = regexp.MustCompile(`\b[0-9a-f]{8,64}\b`)
	stamp    = regexp.MustCompile(`\b\d{8}-\d{6}(-[0-9a-f]+)?\b`)
)

func steady(s string) string {
	return randomID.ReplaceAllString(stamp.ReplaceAllString(s, "<time>"), "<id>")
}

// shape describes a JSON value: a line for every place in it, and what is there.
func shape(b []byte) (string, error) {
	var v any
	if err := json.Unmarshal(b, &v); err != nil {
		return "", err
	}
	found := map[string]map[string]bool{}
	var walk func(at string, v any)
	walk = func(at string, v any) {
		kind := "null"
		switch v := v.(type) {
		case string:
			kind = "string"
		case float64:
			kind = "number"
		case bool:
			kind = "boolean"
		case []any:
			kind = "list"
			for _, item := range v {
				walk(at+"[]", item)
			}
		case map[string]any:
			kind = "object"
			for k, item := range v {
				walk(at+"."+steady(k), item)
			}
		}
		if found[at] == nil {
			found[at] = map[string]bool{}
		}
		found[at][kind] = true
	}
	walk("", v)
	var out strings.Builder
	for _, at := range slices.Sorted(maps.Keys(found)) {
		fmt.Fprintf(&out, "  %s %s\n", at, strings.Join(slices.Sorted(maps.Keys(found[at])), " or "))
	}
	return out.String(), nil
}

func TestRecordedRoutes(t *testing.T) {
	m, _ := testServer(t)
	p := testPanel(t, m, auth.Access{})
	var out []string
	for pattern, need := range p.Routes {
		method, path, _ := strings.Cut(pattern, " ")
		out = append(out, fmt.Sprintf("%s %s %s", path, method, need))
	}
	slices.Sort(out)
	recorded(t, "routes.txt", strings.Join(out, "\n"))
}

// What an agent is told of the tools, for each permission a token can have.
func TestRecordedTools(t *testing.T) {
	m, p, admin := pluginPanel(t)
	paneltest.Named(t, m.Manager, "def", platform.KindPaper)
	d := paneltest.Development{Panel: p.Panel, Admin: admin, Folder: t.TempDir()}
	web := httptest.NewServer(p)
	t.Cleanup(web.Close)
	var out strings.Builder
	for _, perm := range []auth.Permission{auth.PermView, auth.PermControl, auth.PermCommand, auth.PermContent, auth.PermDevelop} {
		id, token := d.Token(t, string(perm), []auth.Permission{perm})
		if perm == auth.PermDevelop {
			want(t, d.Enable(t, id, "abc"), 204)
		}
		s := paneltest.Agent(t, web.URL, token)
		fmt.Fprintf(&out, "== %s\n%s\n", perm, strings.ReplaceAll(s.InitializeResult().Instructions, d.Folder, "<folder>"))
		list, err := s.ListTools(t.Context(), nil)
		must(t, err)
		for _, tool := range list.Tools {
			b, err := json.Marshal(tool)
			must(t, err)
			fmt.Fprintf(&out, "%s %s\n", perm, strings.ReplaceAll(string(b), d.Folder, "<folder>"))
		}
	}
	recorded(t, "tools.txt", steady(out.String()))
}

// everything is a panel that has used every feature that leaves files behind:
// two linked worlds, aaa and bbb, a Fabric server, ccc, and a deleted one.
func everything(t *testing.T) (*app, panel, *http.Cookie) {
	t.Helper()
	m, a, b := twoWorlds(t)
	c := linkable(t, m.Manager, "ccc", "Mods", platform.KindFabric, "1.21")
	linkable(t, m.Manager, "ddd", "Old", platform.KindVanilla, "1.21")
	fakes.Services(t, m.Installer)
	mr := fakes.Modrinth(t, m.Installer)
	fakes.KeyedCurseForge(t, m.Installer).Mod(17, catalog.CurseWorlds, "Island")
	m.plugins.RunAs(fakes.PluginCommand)
	m.Installer.GOOS, m.Installer.GOARCH = "linux", "amd64" // where every type of server runs
	p := testPanel(t, m, auth.Access{})
	admin, _, _ := signedIn(t, p.Panel)
	do := func(method, path, body string, code int) []byte {
		t.Helper()
		w := p.Do(method, path, body, admin)
		want(t, w, code)
		return w.Body.Bytes()
	}
	idle := func(s *server.Server) {
		t.Helper()
		jobDone(t, s)
		if v := s.View(); v.Message != "" {
			t.Fatalf("%s: %s", v.Name, v.Message)
		}
	}

	// Mods, a datapack, an update and the players' link.
	change(t, c, func(c *server.Config) { c.Build, c.Launch = "0.20.1", []string{"-jar", "fabric-server.jar", "nogui"} })
	m.updates.Hurry()
	write(t, c, "fabric-server.jar", "old fabric")
	release(mr, "lib", false)
	release(mr, "a", false, "required:lib")
	mr.Add("b", "1", "release", "required:lib")
	add(t, modsOf(c), "a")
	add(t, modsOf(c), "b")
	write(t, c, "mods/hand.jar", "by hand")
	do("DELETE", "/api/servers/ccc/content/b-1.jar", "", 204)
	leaves, err := io.ReadAll(fakes.Datapack(t, "pack.mcmeta", "leaves"))
	must(t, err)
	mr.AddDatapack("leaves", "1", "leaves.zip", leaves)
	_, err = modsOf(c).UploadDatapack("trees.zip", fakes.Datapack(t, "pack.mcmeta"))
	must(t, err)
	do("PUT", "/api/servers/ccc/pack-link", `{"enabled":true,"address":"mc.example.com","notes":"Be kind"}`, 200)
	do("PUT", "/api/servers/ccc/jvm-args", `{"args":"-Dx=y"}`, 204)
	do("PUT", "/api/servers/ccc/crash-restart", `{"enabled":false}`, 204)
	do("POST", "/api/servers/ccc/schedules", `{"action":"restart","time":"04:00","days":[1],"warn":true,"enabled":true}`, 200)
	do("POST", "/api/servers/ccc/schedules", `{"action":"command","command":"say hi","everyMinutes":60,"enabled":true}`, 200)

	// Backups, here and in a folder.
	d := folderDest(t, m.backups, "disk")
	runPlan(t, backupsOf(c), addPlan(t, backupsOf(c), d.ID, 24, 2))
	runPlan(t, backupsOf(c), addPlan(t, backupsOf(c), "local", 48, 2))
	do("POST", "/api/servers/ccc/backups", "", 204)
	idle(c)

	// Extensions, tokens, networks.
	do("POST", "/api/networks/"+a.ID()+"/worlds", `{"server":"`+b.ID()+`"}`, 204)
	pkg := fakes.PluginPackage(t, fakes.PluginManifest("fake", auth.PermView, auth.PermControl, auth.PermSite), "good")
	p.AddPlugin(t, admin, pkg, "aaa", "ccc")
	must(t, m.plugins.Store("fake", "aaa", "settings", json.RawMessage(`{"on":true}`)))
	do("POST", "/api/tokens", `{"name":"agent","permissions":["view"],"servers":["ccc"],"expiresDays":3}`, 200)
	do("PUT", "/api/networks/aaa/menu", `{"enabled":true,"title":"Worlds","text":"Pick one"}`, 204)
	do("POST", "/api/roles", `{"name":"Helpers","manager":"admin","servers":{"ccc":["power","logs"]}}`, 200)
	do("DELETE", "/api/servers/ddd", "", 204)
	return m, p, admin
}

func TestRecordedAnswers(t *testing.T) {
	m, p, admin := everything(t)
	c := m.Get("ccc")
	startRunning(t, c)
	must(t, c.Command("Steve joined the game"))
	waitFor(t, "player", func() bool { return len(c.View().Players) == 1 })
	waitFor(t, "the extension", func() bool {
		log := strings.Join(m.plugins.LogFor("fake").All(), "\n")
		return strings.Contains(log, "subscribed") && strings.Count(log, "published") >= 3
	})

	var link struct{ URL string }
	must(t, json.Unmarshal(p.Do("GET", "/api/servers/ccc/pack-link", "", admin).Body.Bytes(), &link))
	backups, err := backupsOf(c).Backups()
	must(t, err)
	dests, _, err := m.backups.Destinations()
	must(t, err)

	var out strings.Builder
	asked := map[string]bool{}
	say := func(pattern, address, body string) {
		t.Helper()
		asked[pattern] = true
		method, path, _ := strings.Cut(pattern, " ")
		w := p.Do(method, address, body, admin)
		s, err := shape(w.Body.Bytes())
		if err != nil {
			s = fmt.Sprintf("  %d bytes of %s\n", min(1, w.Body.Len()), w.Header().Get("Content-Type"))
		}
		fmt.Fprintf(&out, "%s %s %d %s\n%s", method, path, w.Code, w.Header().Get("Content-Type"), s)
	}
	for _, pattern := range []string{
		"GET /api/session", "GET /api/users", "GET /api/system", "GET /api/storage", "GET /api/kinds", "GET /api/versions", "GET /api/servers",
		"GET /api/tokens", "GET /api/curseforge", "GET /api/launchers", "GET /api/backup-destinations", "GET /api/networks", "GET /api/menu-icons",
		"GET /api/plugins", "GET /api/plugins/official", "GET /api/plugins/development", "GET /api/roles", "GET /api/audit",
		"GET /api/sso", "GET /api/sso/settings", "GET /api/sso/callback",
		"GET /api/servers/{id}/properties", "GET /api/servers/{id}/jvm-args", "GET /api/servers/{id}/backups",
		"GET /api/servers/{id}/backup-plans", "GET /api/servers/{id}/schedules", "GET /api/servers/{id}/backup-schedule", "GET /api/servers/{id}/content",
		"GET /api/servers/{id}/content/updates", "GET /api/servers/{id}/datapacks", "GET /api/servers/{id}/geyser",
		"GET /api/servers/{id}/updates", "GET /api/servers/{id}/pack-link", "GET /api/servers/{id}/plugins",
		"GET /api/servers/{id}/bedrock-update", "GET /api/geyser/versions",
	} {
		_, path, _ := strings.Cut(pattern, " ")
		say(pattern, strings.Replace(path, "{id}", "ccc", 1), "")
	}
	say("GET /api/servers/{id}/content/search", "/api/servers/ccc/content/search?q=a", "")
	say("GET /api/servers/{id}/optimize", "/api/servers/ccc/optimize?players=40", "")
	say("GET /api/servers/{id}/completions", "/api/servers/ccc/completions?text=give+", "")
	write(t, c, "logs/latest.log", "Done")
	write(t, c, "whitelist.json", `[{"name":"Alex","uuid":"1"}]`)
	say("GET /api/servers/{id}/players", "/api/servers/ccc/players", "")
	say("GET /api/servers/{id}/logs", "/api/servers/ccc/logs", "")
	say("GET /api/servers/{id}/logs/text", "/api/servers/ccc/logs/text?name=logs/latest.log", "")
	say("GET /api/servers/{id}/world", "/api/servers/ccc/world", "")
	say("GET /api/servers/{id}/files", "/api/servers/ccc/files", "")
	say("GET /api/servers/{id}/files/text", "/api/servers/ccc/files/text?path=mods/hand.jar", "")
	say("GET /api/servers/{id}/files/download", "/api/servers/ccc/files/download?path=mods/hand.jar", "")
	say("GET /api/servers/{id}/datapacks/search", "/api/servers/ccc/datapacks/search?q=a", "")
	say("GET /api/worlds/search", "/api/worlds/search?q=a", "")
	say("GET /api/server-imports", "/api/server-imports", "")
	say("GET /api/modpacks/search", "/api/modpacks/search?q=a", "")
	say("GET /api/modpacks/{project}/versions", "/api/modpacks/a/versions", "")
	say("GET /api/plugins/{plugin}/log", "/api/plugins/fake/log", "")
	say("GET /api/servers/{id}/plugins/{plugin}/page", "/api/servers/ccc/plugins/fake/page", "")
	say("GET /api/servers/{id}/plugins/{plugin}/site", "/api/servers/ccc/plugins/fake/site", "")
	say("GET /api/networks/{id}/console", "/api/networks/aaa/console", "")
	say("GET /api/networks/{id}/join", "/api/networks/aaa/join?server=ccc", "")
	say("GET /api/backup-destinations/{destination}/backups", "/api/backup-destinations/"+dests[0].ID+"/backups", "")
	say("GET /api/backup-ssh/key", "/api/backup-ssh/key", "")
	say("GET /api/port-forwarding", "/api/port-forwarding", "")
	say("GET /api/servers/{id}/backups/{backup}/file", "/api/servers/ccc/backups/"+backups[0].ID+"/file", "")
	say("GET /api/join/{code}", "/api"+link.URL, "")
	say("GET /api/join/{code}/pack.mrpack", "/api"+link.URL+"/pack.mrpack", "")

	for _, path := range []string{"/api/servers/ccc/icon", "/api/networks/aaa/icon"} {
		want(t, p.Do("PUT", path, fakes.PNG(t, 64, 64), admin), 204)
	}
	say("GET /api/servers/{id}/icon", "/api/servers/ccc/icon", "")
	say("GET /api/networks/{id}/icon", "/api/networks/aaa/icon", "")

	want(t, p.Do("PUT", "/api/branding/logo", fakes.PNG(t, 64, 64), admin), 200)
	want(t, p.Do("PUT", "/api/branding/background", fakes.JPEG(t, 64, 36), admin), 200)
	say("GET /api/branding", "/api/branding", "")
	say("GET /api/branding/logo", "/api/branding/logo", "")
	say("GET /api/branding/background", "/api/branding/background", "")

	asked["GET /api/events"] = true
	out.WriteString(events(t, p, admin))

	// Changes that answer with something.
	say("POST /api/servers/{id}/content/plan", "/api/servers/ccc/content/plan", `{"projectId":"b"}`)
	say("POST /api/servers/{id}/datapacks/plan", "/api/servers/ccc/datapacks/plan", `{"projectId":"leaves"}`)
	say("POST /api/servers/{id}/updates/check", "/api/servers/ccc/updates/check", `{"version":"26.4"}`)
	say("POST /api/networks/{id}/updates/check", "/api/networks/aaa/updates/check", `{"version":"26.3"}`)
	say("PATCH /api/servers/{id}/properties", "/api/servers/ccc/properties", `[{"key":"motd","value":"Hi"},{"key":"level-seed","value":"1"}]`)
	say("POST /api/servers/{id}/plugins/{plugin}/actions/{action}", "/api/servers/ccc/plugins/fake/actions/save", `{"values":{"n":"1"}}`)
	say("POST /api/world-uploads/folder", "/api/world-uploads/folder", "")
	say("POST /api/tokens", "/api/tokens", `{"name":"two","permissions":["view"],"allServers":true,"expiresDays":0}`)
	say("POST /api/users", "/api/users", `{"name":"new","password":"`+testPassword+`","role":"viewer"}`)
	// Its install waits, so that the answer always shows it under way.
	answered, install := make(chan struct{}), m.Installer.EnsureJava
	m.Installer.EnsureJava = func(ctx context.Context, major int, progress func(string, int)) (string, error) {
		<-answered
		return install(ctx, major, progress)
	}
	say("POST /api/roles", "/api/roles", `{"name":"Builders","servers":{"ccc":["files"]}}`)
	say("POST /api/servers", "/api/servers", `{"name":"Another","kind":"vanilla","version":"1.21","memoryMB":1024}`)
	close(answered)
	// And how a refusal looks.
	say("GET /api/servers/{id}/properties", "/api/servers/nope/properties", "")

	for pattern := range p.Routes {
		if strings.HasPrefix(pattern, "GET ") && !asked[pattern] {
			t.Errorf("%s is not recorded", pattern)
		}
	}
	recorded(t, "answers.txt", out.String())
}

// events is the first of each kind the page is sent for ccc.
func events(t *testing.T, p panel, admin *http.Cookie) string {
	t.Helper()
	srv := httptest.NewServer(p)
	defer srv.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	r, err := http.NewRequestWithContext(ctx, "GET", srv.URL+"/api/events?server=ccc", nil)
	must(t, err)
	r.AddCookie(admin)
	res, err := http.DefaultClient.Do(r)
	must(t, err)
	defer res.Body.Close()
	var out strings.Builder
	in := bufio.NewScanner(res.Body)
	in.Buffer(nil, 4<<20)
	for seen := 0; seen < 5 && in.Scan(); {
		if name, ok := strings.CutPrefix(in.Text(), "event: "); ok {
			in.Scan()
			s, err := shape([]byte(strings.TrimPrefix(in.Text(), "data: ")))
			must(t, err)
			fmt.Fprintf(&out, "GET /api/events %s\n%s", name, s)
			seen++
		}
	}
	must(t, in.Err())
	return out.String()
}

// TestRecordedData records the name and the shape of every file the panel
// keeps for itself.
func TestRecordedData(t *testing.T) {
	m, _, _ := everything(t)
	c := m.Get("ccc")
	got := check(t, c, "26.4")
	must(t, updatesOf(c).StartUpdate(got.CheckID, nil, []string{"hand.jar", "datapacks/trees.zip"}))
	updateDone(t, c)
	if v := c.View(); v.Version != "26.4" {
		t.Fatalf("not updated: %s", v.Message)
	}
	m.Close(5 * time.Second)

	files := map[string]string{}
	must(t, filepath.WalkDir(m.DataDir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(m.DataDir, p)
		if err != nil {
			return err
		}
		name := steady(filepath.ToSlash(rel))
		if d.IsDir() {
			if entries, err := os.ReadDir(p); err == nil && len(entries) == 0 {
				files[name+"/"] = ""
			}
			return nil
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		// Not the server's own files, which Minecraft and its mods define.
		files[name] += ""
		if strings.Contains(name, "/files/") {
			return nil
		}
		if name == "panel/audit.log" { // JSON too, a line for each entry
			b = []byte("[" + strings.ReplaceAll(strings.TrimSpace(string(b)), "\n", ",") + "]")
		}
		if s, err := shape(b); err == nil {
			files[name] += strings.ReplaceAll(s, runtime.GOOS+"-"+runtime.GOARCH, "<system>")
		}
		return nil
	}))
	var out strings.Builder
	for _, name := range slices.Sorted(maps.Keys(files)) {
		lines := slices.Sorted(strings.Lines(files[name]))
		fmt.Fprintf(&out, "%s\n%s", name, strings.Join(slices.Compact(lines), ""))
	}
	recorded(t, "data.txt", out.String())
}
