package content

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"craftwarden/internal/apierr"
	"craftwarden/internal/catalog"
	"craftwarden/internal/fakes"
	"craftwarden/internal/platform"
	"craftwarden/internal/server"
)

// modded is a stopped server of the given kind, with a fake Modrinth.
func modded(t *testing.T, kind string) (*app, *server.Server, *fakes.ModSite) {
	t.Helper()
	m, s := testServer(t)
	change(t, s, func(c *server.Config) { c.Kind = kind })
	return m, s, fakes.Modrinth(t, m.Installer)
}

func add(t *testing.T, s *server.Server, project string) Plan {
	t.Helper()
	plan, err := tryAdd(t, s, project, "")
	must(t, err)
	waitFor(t, "download", func() bool { return s.View().Job == nil })
	return plan
}

// tryAdd does what the page does: plans, then asks for what it was shown.
func tryAdd(t *testing.T, s *server.Server, project, version string) (Plan, error) {
	t.Helper()
	plan, err := modsOf(s).Plan(t.Context(), "", project, version)
	if err != nil {
		return plan, err
	}
	shown := []string{}
	for _, item := range plan.Items {
		shown = append(shown, item.VersionID)
	}
	return modsOf(s).AddContent(t.Context(), "", project, version, shown)
}

func item(t *testing.T, s *server.Server, file string) ContentItem {
	t.Helper()
	list, err := modsOf(s).Content(t.Context())
	must(t, err)
	for _, in := range list {
		if in.File == file {
			return in
		}
	}
	t.Fatalf("no %s in %+v", file, list)
	return ContentItem{}
}

func TestInstallFollowsDependencies(t *testing.T) {
	_, s, f := modded(t, platform.KindFabric)
	f.Add("a", "1", "release", "required:b", "optional:zz", "embedded:yy")
	f.Add("b", "1", "release", "required:c")
	f.Add("c", "1", "release")
	plan, err := modsOf(s).Plan(t.Context(), "", "a", "")
	must(t, err)
	if len(plan.Items) != 3 || plan.Items[0].Dependency || !plan.Items[2].Dependency || len(plan.Conflicts) != 0 {
		t.Fatalf("got %+v", plan)
	}
	wantFiles(t, s) // planning adds nothing
	add(t, s, "a")
	wantFiles(t, s, "a-1.jar", "b-1.jar", "c-1.jar")
	if in := item(t, s, "c-1.jar"); in.Name != "C" || in.Source != "modrinth" || !in.Enabled ||
		in.Side != (side{"optional", "required"}) || !slices.Equal(in.RequiredBy, []string{"B"}) {
		t.Fatalf("got %+v", in)
	}
	if s.View().Message != "" || s.View().NeedsRestart {
		t.Fatalf("got %+v", s.View())
	}
	if _, err := modsOf(s).Plan(t.Context(), "", "a", ""); err == nil || !strings.Contains(err.Error(), "already installed") {
		t.Fatal("installed twice:", err)
	}
	if left, _ := filepath.Glob(filepath.Join(s.Dir, "download-*")); len(left) != 0 {
		t.Fatalf("left %q", left)
	}
}

func TestDependenciesInACircle(t *testing.T) {
	_, s, f := modded(t, platform.KindFabric)
	f.Add("a", "1", "release", "required:b")
	f.Add("b", "1", "release", "required:a")
	add(t, s, "a")
	wantFiles(t, s, "a-1.jar", "b-1.jar")
}

func TestIncompatibleIsRefused(t *testing.T) {
	for name, deps := range map[string][2][]string{
		"the new one says so":       {nil, {"incompatible:old"}},
		"the installed one says so": {{"incompatible:new"}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			_, s, f := modded(t, platform.KindFabric)
			f.Add("old", "1", "release", deps[0]...)
			f.Add("new", "1", "release", deps[1]...)
			add(t, s, "old")
			plan, err := tryAdd(t, s, "new", "")
			if err == nil || len(plan.Conflicts) != 1 {
				t.Fatalf("got %v %+v", err, plan)
			}
			if !strings.Contains(plan.Conflicts[0], "OLD") || !strings.Contains(plan.Conflicts[0], "NEW") {
				t.Fatal("does not name both:", plan.Conflicts[0])
			}
			wantFiles(t, s, "old-1.jar")
		})
	}
}

func TestIncompatibleWithinOneInstall(t *testing.T) {
	_, s, f := modded(t, platform.KindFabric)
	f.Add("a", "1", "release", "required:b", "required:c")
	f.Add("b", "1", "release", "incompatible:c")
	f.Add("c", "1", "release")
	if _, err := tryAdd(t, s, "a", ""); err == nil {
		t.Fatal("installed two that can't run together")
	}
	wantFiles(t, s)
}

func TestWrongHashAddsNothing(t *testing.T) {
	_, s, f := modded(t, platform.KindFabric)
	f.Add("a", "1", "release", "required:b")
	f.Add("b", "1", "release")
	body := f.Files["/b-1.jar"]
	f.Files["/b-1.jar"] = append([]byte("X"), body[1:]...)
	add(t, s, "a")
	if msg := s.View().Message; !strings.Contains(msg, "checksum") {
		t.Fatal(msg)
	}
	wantFiles(t, s) // not even the good one
}

func TestOnlyFromTheCDN(t *testing.T) {
	_, s, f := modded(t, platform.KindFabric)
	elsewhere := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("asked another host for", r.URL.Path)
		w.Write(f.Files[r.URL.Path])
	}))
	defer elsewhere.Close()

	f.Add("a", "1", "release")
	f.Redirect["/a-1.jar"] = elsewhere.URL + "/a-1.jar"
	add(t, s, "a")
	if msg := s.View().Message; !strings.Contains(msg, "redirected") {
		t.Fatal(msg)
	}
	f.Redirect = map[string]string{}
	f.Add("b", "1", "release").Files[0].URL = elsewhere.URL + "/b-1.jar"
	add(t, s, "b")
	if msg := s.View().Message; !strings.Contains(msg, "not on its own") {
		t.Fatal(msg)
	}
	wantFiles(t, s)

	for address, want := range map[string]bool{
		"https://cdn.modrinth.com/data/x.jar": true, "http://cdn.modrinth.com/x.jar": false,
		"https://cdn.modrinth.com.example.com/x.jar": false, "https://user@cdn.modrinth.com/x.jar": false,
		"https://cdn.modrinth.com:8443/x.jar": false,
	} {
		u, err := url.Parse(address)
		must(t, err)
		if catalog.NewModrinth().FromCDN(u) != want {
			t.Error(address, "want", want)
		}
	}
}

func TestBadFileNamesAreRefused(t *testing.T) {
	for _, name := range []string{"../x.jar", "a/x.jar", `a\x.jar`, `..\x.jar`, "C:x.jar", `C:\x.jar`, "x.jar:stream.jar",
		"/x.jar", "x.zip", "x.jar.exe", ".jar", ".hidden.jar", "CON.jar", "nul.x.jar", "a\nb.jar", "a*.jar", "x.jar.disabled", ""} {
		if CleanJarName(name) == nil {
			t.Errorf("accepted %q", name)
		}
	}
	for _, name := range []string{"x.jar", "lithium-fabric-0.15.4+mc1.21.1.jar", "[1.21] My Mod (v2).jar", "conga.jar"} {
		if err := CleanJarName(name); err != nil {
			t.Error(err)
		}
	}
	_, s, f := modded(t, platform.KindFabric)
	f.Add("a", "1", "release").Files[0].Filename = "../../a.jar"
	if _, err := modsOf(s).Plan(t.Context(), "", "a", ""); err == nil {
		t.Fatal("accepted a path from Modrinth")
	}
	if _, err := modsOf(s).Upload("../x.jar", strings.NewReader("")); err == nil {
		t.Fatal("accepted a path from an upload")
	}
	if err := modsOf(s).Remove(t.Context(), "../panel.json", true); err == nil {
		t.Fatal("removed outside the folder")
	}
}

func TestReleaseBeforeBeta(t *testing.T) {
	_, s, f := modded(t, platform.KindFabric)
	f.Add("a", "1", "release")
	f.Add("a", "2", "beta")
	f.Add("b", "1", "alpha")
	f.Add("b", "2", "beta")
	for project, want := range map[string]string{"a": "a-1", "b": "b-2"} {
		plan, err := modsOf(s).Plan(t.Context(), "", project, "")
		must(t, err)
		if plan.Items[0].VersionID != want {
			t.Errorf("%s: chose %s", project, plan.Items[0].VersionID)
		}
	}
	f.Add("c", "1", "release").GameVersions = []string{"1.20"}
	if _, err := modsOf(s).Plan(t.Context(), "", "c", ""); err == nil {
		t.Fatal("offered a version for another Minecraft")
	}
}

func TestUpdateReplacesOnlyWhenStopped(t *testing.T) {
	m, s, f := modded(t, platform.KindFabric)
	f.Add("a", "1", "release")
	f.Add("b", "1", "release")
	add(t, s, "a")
	f.Add("a", "2", "release")
	ups, err := modsOf(s).Updates(t.Context())
	must(t, err)
	if len(ups) != 1 || ups[0].VersionID != "a-2" || ups[0].File != "a-1.jar" {
		t.Fatalf("got %+v", ups)
	}

	must(t, s.AcceptEULA())
	must(t, s.Start())
	waitState(t, s, server.StateRunning)
	// Adding works while it runs.
	add(t, s, "b")
	if !s.View().NeedsRestart {
		t.Fatal("no restart asked for")
	}
	plan, err := tryAdd(t, s, "a", "a-2")
	if err == nil || !plan.NeedsStop {
		t.Fatal("replaced under a running server:", err)
	}
	if modsOf(s).SetEnabled(t.Context(), "a-1.jar", false, false) == nil || modsOf(s).Remove(t.Context(), "a-1.jar", false) == nil {
		t.Fatal("changed files under a running server")
	}
	must(t, s.Stop(false))
	waitState(t, s, server.StateStopped)

	// A disabled item stays disabled when updated, and the old file is kept.
	must(t, modsOf(s).SetEnabled(t.Context(), "a-1.jar", false, false))
	add(t, s, "a")
	wantFiles(t, s, "a-2.jar.disabled", "b-1.jar")
	trash, _ := filepath.Glob(filepath.Join(m.DataDir, "trash", "*-abc-a-1.jar.disabled"))
	if len(trash) != 1 {
		t.Fatal("the old file is not in the trash", trash)
	}
}

func TestNeededByAnother(t *testing.T) {
	_, s, f := modded(t, platform.KindFabric)
	f.Add("a", "1", "release", "required:b")
	f.Add("b", "1", "release")
	add(t, s, "a")
	for _, err := range []error{
		modsOf(s).Remove(t.Context(), "b-1.jar", false),
		modsOf(s).SetEnabled(t.Context(), "b-1.jar", false, false),
	} {
		if err == nil || !strings.Contains(err.Error(), "needed by A") {
			t.Fatal(err)
		}
	}
	must(t, modsOf(s).SetEnabled(t.Context(), "b-1.jar", false, true))
	wantFiles(t, s, "a-1.jar", "b-1.jar.disabled")
	f.Add("c", "1", "release", "required:b")
	if _, err := tryAdd(t, s, "c", ""); err == nil || !strings.Contains(err.Error(), "turned off") {
		t.Fatal(err)
	}
	must(t, modsOf(s).Remove(t.Context(), "b-1.jar", true))
	wantFiles(t, s, "a-1.jar")
}

func TestFilesAddedByHand(t *testing.T) {
	_, s, f := modded(t, platform.KindFabric)
	f.Add("a", "1", "release")
	dir := filepath.Join(s.FilesDir(), "mods")
	must(t, os.MkdirAll(dir, 0o755))
	must(t, os.WriteFile(filepath.Join(dir, "renamed.jar"), f.Files["/a-1.jar"], 0o644))
	must(t, os.WriteFile(filepath.Join(dir, "mine.jar.disabled"), []byte("home made"), 0o644))
	must(t, os.WriteFile(filepath.Join(dir, "notes.txt"), []byte("x"), 0o644))
	list, err := modsOf(s).Content(t.Context())
	must(t, err)
	if len(list) != 2 || list[0].Name != "A" || list[0].ProjectID != "a" || list[0].Source != "hand" ||
		list[1].Name != "mine" || list[1].ProjectID != "" || list[1].Enabled {
		t.Fatalf("got %+v", list)
	}
	// What was found by hash counts as installed.
	if _, err := modsOf(s).Plan(t.Context(), "", "a", ""); err == nil {
		t.Fatal("installed a second copy")
	}
	// Without Modrinth they are still listed.
	panelOf(s).Installer.Modrinth.API = "http://127.0.0.1:1"
	if list, err = modsOf(s).Content(t.Context()); err != nil || len(list) != 2 {
		t.Fatal(list, err)
	}
}

func TestSameFileNameIsNotOverwritten(t *testing.T) {
	_, s, f := modded(t, platform.KindFabric)
	f.Add("a", "1", "release")
	must(t, os.MkdirAll(filepath.Join(s.FilesDir(), "mods"), 0o755))
	must(t, os.WriteFile(filepath.Join(s.FilesDir(), "mods", "a-1.jar"), []byte("mine"), 0o644))
	if _, err := tryAdd(t, s, "a", ""); err == nil || !strings.Contains(err.Error(), "overwrite") {
		t.Fatal(err)
	}
}

func TestLinkOutOfTheFolderIsNotFollowed(t *testing.T) {
	_, s, f := modded(t, platform.KindFabric)
	f.Add("a", "1", "release")
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(s.FilesDir(), "mods")); err != nil {
		t.Skip("no links here:", err)
	}
	tryAdd(t, s, "a", "")
	waitFor(t, "job", func() bool { return s.View().Job == nil })
	if left, _ := os.ReadDir(outside); len(left) != 0 {
		t.Fatal("wrote through the link")
	}
}

func TestPluginLoaders(t *testing.T) {
	_, s, _ := modded(t, platform.KindPaper)
	res, err := modsOf(s).Search(t.Context(), "", "x", 0)
	must(t, err)
	if got := res.Hits[0].Description; got != `[["categories:paper","categories:spigot","categories:bukkit"],["versions:1.21"]]` {
		t.Fatal(got)
	}
	change(t, s, func(c *server.Config) { c.Kind = platform.KindVanilla })
	if _, err := modsOf(s).Search(t.Context(), "", "x", 0); err == nil {
		t.Fatal("vanilla takes plugins")
	}
}

func TestContentAPI(t *testing.T) {
	m, s, f := modded(t, platform.KindFabric)
	f.Add("a", "1", "release")
	p := testPanel(t, m)
	admin, operator, viewer := signedIn(t, p)

	want(t, p.Do("GET", "/api/servers/abc/content", "", viewer), 200)
	want(t, p.Do("GET", "/api/servers/abc/content/search?q=a", "", viewer), 403)
	w := p.Do("POST", "/api/servers/abc/content/plan", `{"projectId":"a"}`, admin)
	want(t, w, 200)
	if !strings.Contains(w.Body.String(), `"file":"a-1.jar"`) {
		t.Fatal(w.Body)
	}
	want(t, p.Do("POST", "/api/servers/abc/content/plan", `{"projectId":"../x"}`, admin), 400)
	want(t, p.Do("POST", "/api/servers/abc/content", `{"projectId":"a"}`, admin), 400)
	want(t, p.Do("POST", "/api/servers/abc/content", `{"projectId":"a","shown":["a-0"]}`, admin), 409)
	want(t, p.Do("POST", "/api/servers/abc/content", `{"projectId":"a","shown":["a-1"]}`, admin), 204)
	waitFor(t, "download", func() bool { return s.View().Job == nil })

	jar := string(fakes.Jar(t))
	up := "/api/servers/abc/content/upload?name=mine.jar"
	want(t, p.Do("POST", up, jar, operator), 403)
	want(t, p.Do("POST", up, "not a jar", admin), 400)
	want(t, p.Do("POST", up, jar, admin), 204)
	want(t, p.Do("POST", up, jar, admin), 409)
	// Larger than other requests may be.
	big := strings.Repeat("\x00", 2<<20) + jar
	want(t, p.Do("POST", "/api/servers/abc/content/upload?name=big.jar", big, admin), 204)

	want(t, p.Do("PATCH", "/api/servers/abc/content/mine.jar", `{}`, admin), 400)
	want(t, p.Do("PATCH", "/api/servers/abc/content/mine.jar", `{"enabled":false}`, admin), 204)
	want(t, p.Do("DELETE", "/api/servers/abc/content/mine.jar", "", admin), 204)
	want(t, p.Do("DELETE", "/api/servers/abc/content/mine.jar", "", admin), 404)
	for _, path := range []string{"..%2Fpanel.json", "..%5Cx.jar", "C%3Ax.jar"} {
		want(t, p.Do("DELETE", "/api/servers/abc/content/"+path, "", admin), 400)
	}
	b, err := os.ReadFile(filepath.Join(m.DataDir, "panel", "audit.log"))
	must(t, err)
	for _, action := range []string{"content/upload", "DELETE /api/servers/{id}/content/{file}", "a-1.jar 1"} {
		if !strings.Contains(string(b), action) {
			t.Error("not in the audit log:", action)
		}
	}
}

func TestVersionOfAnotherProject(t *testing.T) {
	_, s, f := modded(t, platform.KindFabric)
	f.Add("good", "1", "release")
	f.Add("evil", "1", "alpha")
	if _, err := modsOf(s).Plan(t.Context(), "", "good", "evil-1"); err == nil || !strings.Contains(err.Error(), "another project") {
		t.Fatal(err)
	}
}

func TestOnlyWhatWasShown(t *testing.T) {
	_, s, f := modded(t, platform.KindFabric)
	v := f.Add("a", "1", "release")
	f.Add("evil", "1", "release")
	plan, err := modsOf(s).Plan(t.Context(), "", "a", "")
	must(t, err)
	// A dependency appears between the plan and the click.
	f.Mu.Lock()
	v.Dependencies = []catalog.Dependency{{Type: "required", ProjectID: "evil"}}
	f.Mu.Unlock()
	_, err = modsOf(s).AddContent(t.Context(), "", "a", "a-1", []string{plan.Items[0].VersionID})
	if ue, ok := err.(apierr.Error); !ok || ue.Status != 409 {
		t.Fatal(err)
	}
	wantFiles(t, s)
}

func TestLongDependencyListsAreCapped(t *testing.T) {
	for name, project := range map[string]string{"naming the project": "b", "by version only": ""} {
		t.Run(name, func(t *testing.T) {
			_, s, f := modded(t, platform.KindFabric)
			v := f.Add("a", "1", "release")
			b := f.Add("b", "1", "release")
			for i := range 500 {
				id := fmt.Sprintf("bv%d", i)
				other := *b
				other.ID = id
				f.Versions[id] = &other
				v.Dependencies = append(v.Dependencies, catalog.Dependency{Type: "required", ProjectID: project, VersionID: id})
			}
			var calls atomic.Int64
			panelOf(s).Installer.Modrinth.Client = &http.Client{Transport: fakes.Transport(func(r *http.Request) (*http.Response, error) {
				calls.Add(1)
				return http.DefaultTransport.RoundTrip(r)
			})}
			plan, err := modsOf(s).Plan(t.Context(), "", "a", "")
			if project != "" && (err != nil || len(plan.Items) != 2 || calls.Load() > 6) {
				t.Fatal(calls.Load(), "calls", err)
			}
			if project == "" && (err == nil || calls.Load() > MaxLookups+6) {
				t.Fatal(calls.Load(), "calls", err)
			}
		})
	}
}

func TestWithdrawnDependencyVersion(t *testing.T) {
	_, s, f := modded(t, platform.KindFabric)
	f.Add("b", "2", "release")
	v := f.Add("a", "1", "release")
	v.Dependencies = []catalog.Dependency{{Type: "required", ProjectID: "b", VersionID: "gone"}}
	plan, err := modsOf(s).Plan(t.Context(), "", "a", "")
	must(t, err)
	if len(plan.Items) != 2 || plan.Items[1].VersionID != "b-2" {
		t.Fatalf("got %+v", plan)
	}
	v.Dependencies = []catalog.Dependency{{Type: "required", VersionID: "gone"}}
	if plan, err = modsOf(s).Plan(t.Context(), "", "a", ""); err != nil || len(plan.Conflicts) != 1 {
		t.Fatal(plan, err)
	}
}

func TestFailedUpdateKeepsTheOldFile(t *testing.T) {
	_, s, f := modded(t, platform.KindFabric)
	f.Add("a", "1", "release")
	add(t, s, "a")
	f.Add("a", "2", "release")
	c, err := modsOf(s).Place()
	must(t, err)
	plan, err := modsOf(s).Plan(t.Context(), "", "a", "")
	must(t, err)
	// The staged file has vanished, as antivirus programs can make it do.
	if modsOf(s).Commit(c, t.TempDir(), plan.Downloads, true) == nil {
		t.Fatal("committed nothing")
	}
	wantFiles(t, s, "a-1.jar")
	if item(t, s, "a-1.jar").Source != "modrinth" {
		t.Fatal("forgot where it came from")
	}
}

func TestLeftoverDownloadsAreRemoved(t *testing.T) {
	m, s := testServer(t)
	left := filepath.Join(s.Dir, "download-123")
	must(t, os.Mkdir(left, 0o700))
	again, err := openApp(m.DataDir)
	must(t, err)
	t.Cleanup(func() { again.Close(time.Second) })
	if _, err := os.Stat(left); !os.IsNotExist(err) {
		t.Fatal("still there:", err)
	}
}

func TestLinkedJarIsListed(t *testing.T) {
	_, s, _ := modded(t, platform.KindFabric)
	must(t, os.MkdirAll(filepath.Join(s.FilesDir(), "mods"), 0o755))
	outside := filepath.Join(t.TempDir(), "o.jar")
	must(t, os.WriteFile(outside, fakes.Jar(t), 0o644))
	if err := os.Symlink(outside, filepath.Join(s.FilesDir(), "mods", "linked.jar")); err != nil {
		t.Skip("no links here:", err)
	}
	if in := item(t, s, "linked.jar"); in.Source != "hand" {
		t.Fatalf("got %+v", in)
	}
	must(t, modsOf(s).Remove(t.Context(), "linked.jar", false))
	wantFiles(t, s)
	if _, err := os.Stat(outside); err != nil {
		t.Fatal("touched the file it pointed at")
	}
}

// Over HTTP/2 a write deadline that passes ends the request, so a slow plan
// needs a longer one.
func TestSlowPlanOverHTTPS(t *testing.T) {
	m, _, f := modded(t, platform.KindFabric)
	f.Add("a", "1", "release")
	p := testPanel(t, m)
	admin := p.MustSetup(t)
	p.WriteTimeout = 300 * time.Millisecond
	m.Installer.Modrinth.Client = &http.Client{Transport: fakes.Transport(func(r *http.Request) (*http.Response, error) {
		time.Sleep(400 * time.Millisecond)
		return http.DefaultTransport.RoundTrip(r)
	})}
	srv := httptest.NewUnstartedServer(p)
	srv.EnableHTTP2 = true
	srv.StartTLS()
	defer srv.Close()
	req, err := http.NewRequest("POST", srv.URL+"/api/servers/abc/content/plan", strings.NewReader(`{"projectId":"a"}`))
	must(t, err)
	req.AddCookie(admin)
	req.Host = "localhost"
	res, err := srv.Client().Do(req)
	must(t, err)
	defer res.Body.Close()
	if _, err := io.ReadAll(res.Body); err != nil || res.StatusCode != 200 {
		t.Fatal(res.Status, err)
	}
}
