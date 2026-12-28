package packlink

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha1"
	"crypto/sha512"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"craftwarden/internal/catalog"
	"craftwarden/internal/content"
	"craftwarden/internal/fakes"
	"craftwarden/internal/modpack"
	"craftwarden/internal/paneltest"
	"craftwarden/internal/platform"
	"craftwarden/internal/server"
)

// jarWith builds a jar holding these files.
func jarWith(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	for _, name := range slices.Sorted(maps.Keys(files)) {
		w, err := z.Create(name)
		must(t, err)
		_, err = io.WriteString(w, files[name])
		must(t, err)
	}
	must(t, z.Close())
	return b.Bytes()
}

func sha512Hex(b []byte) string {
	sum := sha512.Sum512(b)
	return hex.EncodeToString(sum[:])
}

// putMod drops a file in the mods folder as if added by hand.
func putMod(t *testing.T, s *server.Server, name string, body []byte) {
	t.Helper()
	dir := filepath.Join(s.FilesDir(), platform.ContentMods)
	must(t, os.MkdirAll(dir, 0o755))
	must(t, os.WriteFile(filepath.Join(dir, name), body, 0o644))
}

// publishMod makes Modrinth know this jar as a version of the project.
func publishMod(t *testing.T, f *fakes.ModSite, s *server.Server, project string, body []byte, deps ...string) *catalog.Version {
	t.Helper()
	v := f.Add(project, "1", "release", deps...)
	if body != nil {
		sum := sha512Hex(body)
		f.Files["/"+v.Files[0].Filename] = body
		v.Files[0].Hashes.SHA512, v.Files[0].Size = sum, int64(len(body))
	}
	putMod(t, s, v.Files[0].Filename, f.Files["/"+v.Files[0].Filename])
	return v
}

type packPanel struct {
	panel
	admin, operator, viewer *http.Cookie
}

func packSetup(t *testing.T, kind string) (*app, *server.Server, *fakes.ModSite, packPanel) {
	t.Helper()
	m, s, f := modded(t, kind)
	change(t, s, func(c *server.Config) { c.Build = "0.16.5" })
	p := testPanel(t, m)
	admin, operator, viewer := signedIn(t, p)
	return m, s, f, packPanel{p, admin, operator, viewer}
}

func (p packPanel) save(t *testing.T, body string) packLinkView {
	t.Helper()
	w := p.Do("PUT", "/api/servers/abc/pack-link", body, p.admin)
	want(t, w, 200)
	var out packLinkView
	must(t, json.Unmarshal(w.Body.Bytes(), &out))
	return out
}

func (p packPanel) enable(t *testing.T) (packLinkView, string) {
	t.Helper()
	v := p.save(t, `{"enabled":true,"address":"mc.example.com","notes":"Be kind"}`)
	return v, strings.TrimPrefix(v.URL, "/join/")
}

func (p packPanel) public(t *testing.T, code string) joinInfo {
	t.Helper()
	w := p.Do("GET", "/api/join/"+code, "", nil)
	want(t, w, 200)
	var out joinInfo
	must(t, json.Unmarshal(w.Body.Bytes(), &out))
	return out
}

func (p packPanel) pack(t *testing.T, code string) modpack.Index {
	t.Helper()
	w := p.Do("GET", "/api/join/"+code+"/pack.mrpack", "", nil)
	want(t, w, 200)
	z, err := zip.NewReader(bytes.NewReader(w.Body.Bytes()), int64(w.Body.Len()))
	must(t, err)
	if len(z.File) != 1 || z.File[0].Name != "modrinth.index.json" {
		t.Fatal("the pack holds more than its index")
	}
	r, err := z.File[0].Open()
	must(t, err)
	var index modpack.Index
	must(t, json.NewDecoder(r).Decode(&index))
	return index
}

func paths(index modpack.Index) []string {
	out := []string{}
	for _, f := range index.Files {
		out = append(out, f.Path)
	}
	slices.Sort(out)
	return out
}

func TestPackLink(t *testing.T) {
	_, s, f, p := packSetup(t, platform.KindFabric)
	publishMod(t, f, s, "a", nil, "required:lib")
	publishMod(t, f, s, "lib", nil)
	putMod(t, s, "secret.jar", fakes.Jar(t))
	putMod(t, s, "server-only.jar", jarWith(t, map[string]string{"fabric.mod.json": `{"id":"so","environment":"server"}`}))
	putMod(t, s, "off.jar.disabled", fakes.Jar(t))

	v, code := p.enable(t)
	if len(v.Problems) != 0 || len(v.Warnings) != 1 || !strings.Contains(v.Warnings[0], "secret.jar") || len(code) != 22 {
		t.Fatalf("%+v", v)
	}
	info := p.public(t, code)
	if !info.Pack || info.Updating || info.Loader != "Fabric" || info.LoaderVersion != "0.16.5" ||
		info.Minecraft != "1.21" || info.Address != "mc.example.com" ||
		!slices.Equal(info.Manual, []joinMod{{Name: "secret"}}) {
		t.Fatalf("%+v", info)
	}
	index := p.pack(t, code)
	if !slices.Equal(paths(index), []string{"mods/a-1.jar", "mods/lib-1.jar"}) {
		t.Fatal(paths(index))
	}
	if !maps.Equal(index.Dependencies, map[string]string{"minecraft": "1.21", "fabric-loader": "0.16.5"}) ||
		index.FormatVersion != 1 || index.Game != "minecraft" || index.Name != "Test" || index.VersionID == "" {
		t.Fatalf("%+v", index)
	}
	for _, file := range index.Files {
		body := f.Files["/"+filepath.Base(file.Path)]
		sum := sha1.Sum(body)
		if file.Hashes["sha1"] != hex.EncodeToString(sum[:]) || file.Hashes["sha512"] != sha512Hex(body) ||
			file.FileSize != int64(len(body)) || file.Downloads[0] != f.CDN+"/"+filepath.Base(file.Path) ||
			*file.Env != (modpack.Env{Client: "optional", Server: "required"}) {
			t.Fatalf("%+v", file)
		}
	}
}

// A field added to the public answer must be added here on purpose.
func TestPackLinkPublicFields(t *testing.T) {
	for _, kind := range []string{platform.KindFabric, platform.KindVanilla} {
		_, _, _, p := packSetup(t, kind)
		_, code := p.enable(t)
		w := p.Do("GET", "/api/join/"+code, "", nil)
		want(t, w, 200)
		var got map[string]any
		must(t, json.Unmarshal(w.Body.Bytes(), &got))
		fields := []string{"address", "launchers", "loader", "loaderVersion", "manual", "minecraft", "name", "notes", "pack", "updating"}
		if !slices.Equal(slices.Sorted(maps.Keys(got)), fields) {
			t.Fatal(kind, w.Body)
		}
		h := w.Header()
		if h.Get("Cache-Control") != "no-store" || h.Get("Referrer-Policy") != "no-referrer" {
			t.Fatal(h)
		}
	}
}

func TestPackLinkPlainServers(t *testing.T) {
	for _, kind := range []string{platform.KindVanilla, platform.KindPaper} {
		_, _, _, p := packSetup(t, kind)
		_, code := p.enable(t)
		info := p.public(t, code)
		if info.Pack || info.Updating || info.Loader != "" || info.LoaderVersion != "" || info.Minecraft != "1.21" {
			t.Fatalf("%s: %+v", kind, info)
		}
		want(t, p.Do("GET", "/api/join/"+code+"/pack.mrpack", "", nil), 404)
	}
}

func TestPackLinkBlockingProblems(t *testing.T) {
	fabric := func(id, more string) map[string]string {
		return map[string]string{"fabric.mod.json": `{"id":"` + id + `","version":"1.5.0"` + more + `}`}
	}
	for _, test := range []struct {
		name, kind, problem string
		mods                func(t *testing.T, s *server.Server, f *fakes.ModSite)
	}{
		{"wrong Minecraft version", platform.KindFabric, "not made for Minecraft", func(t *testing.T, s *server.Server, f *fakes.ModSite) {
			publishMod(t, f, s, "a", nil).GameVersions = []string{"1.20"}
		}},
		{"wrong loader", platform.KindFabric, "not made for Minecraft", func(t *testing.T, s *server.Server, f *fakes.ModSite) {
			publishMod(t, f, s, "a", nil).Loaders = []string{"forge"}
		}},
		{"missing dependency", platform.KindFabric, "A needs LIB", func(t *testing.T, s *server.Server, f *fakes.ModSite) {
			publishMod(t, f, s, "a", nil, "required:lib")
		}},
		{"dependency turned off", platform.KindFabric, "needs LIB, which is missing or turned off", func(t *testing.T, s *server.Server, f *fakes.ModSite) {
			publishMod(t, f, s, "a", nil, "required:lib")
			v := f.Add("lib", "1", "release")
			putMod(t, s, "lib-1.jar.disabled", f.Files["/"+v.Files[0].Filename])
		}},
		{"incompatible on Modrinth", platform.KindFabric, "are incompatible", func(t *testing.T, s *server.Server, f *fakes.ModSite) {
			publishMod(t, f, s, "a", nil, "incompatible:b")
			publishMod(t, f, s, "b", nil)
		}},
		{"same project twice", platform.KindFabric, "is there twice", func(t *testing.T, s *server.Server, f *fakes.ModSite) {
			publishMod(t, f, s, "a", nil)
			v := f.Add("a", "2", "release")
			putMod(t, s, v.Files[0].Filename, f.Files["/"+v.Files[0].Filename])
		}},
		{"same mod id twice", platform.KindFabric, "the same mod twice", func(t *testing.T, s *server.Server, _ *fakes.ModSite) {
			putMod(t, s, "one.jar", jarWith(t, fabric("dup", "")))
			putMod(t, s, "two.jar", jarWith(t, fabric("dup", `,"name":"two"`)))
		}},
		{"breaks in fabric.mod.json", platform.KindFabric, "does not work with", func(t *testing.T, s *server.Server, _ *fakes.ModSite) {
			// Fabric accepts a raw line break inside a string.
			putMod(t, s, "one.jar", jarWith(t, fabric("one", ",\"description\":\"a\nb\",\"breaks\":{\"two\":\"<2\"}")))
			putMod(t, s, "two.jar", jarWith(t, fabric("two", "")))
		}},
		{"incompatible in neoforge.mods.toml", platform.KindNeoForge, "does not work with", func(t *testing.T, s *server.Server, _ *fakes.ModSite) {
			toml := func(id, more string) map[string]string {
				return map[string]string{
					"META-INF/neoforge.mods.toml": "modLoader=\"javafml\"\n[[mods]]\nmodId=\"" + id + "\" # it\nversion=\"${file.jarVersion}\"\ndescription='''\n[[mods]]\n'''\n" + more,
					"META-INF/MANIFEST.MF":        "Manifest-Version: 1.0\r\nImplementation-Version: 1.5.0\r\n",
				}
			}
			putMod(t, s, "one.jar", jarWith(t, toml("one", "[[dependencies.one]]\nmodId = 'two'\ntype = \"incompatible\"\nversionRange = \"[1.0,2.0)\"\n")))
			putMod(t, s, "two.jar", jarWith(t, toml("two", "")))
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, s, f, p := packSetup(t, test.kind)
			test.mods(t, s, f)
			v, code := p.enable(t)
			if !strings.Contains(strings.Join(v.Problems, "\n"), test.problem) {
				t.Fatalf("problems %q, want %q", v.Problems, test.problem)
			}
			info := p.public(t, code)
			if info.Pack || !info.Updating || len(info.Manual) != 0 {
				t.Fatalf("%+v", info)
			}
			want(t, p.Do("GET", "/api/join/"+code+"/pack.mrpack", "", nil), 503)
		})
	}
}

func TestPackLinkFollowsTheMods(t *testing.T) {
	_, s, f, p := packSetup(t, platform.KindFabric)
	publishMod(t, f, s, "a", nil)
	_, code := p.enable(t)
	first := p.pack(t, code)

	publishMod(t, f, s, "b", nil, "required:lib") // lib is missing
	if info := p.public(t, code); !info.Updating || info.Pack {
		t.Fatalf("%+v", info)
	}
	publishMod(t, f, s, "lib", nil)
	if info := p.public(t, code); info.Updating || !info.Pack {
		t.Fatalf("%+v", info)
	}
	now := p.pack(t, code)
	if len(now.Files) != 3 || now.VersionID == first.VersionID {
		t.Fatalf("%+v", now)
	}
}

func TestPackLinkWhenModrinthIsDown(t *testing.T) {
	m, s, f, p := packSetup(t, platform.KindFabric)
	publishMod(t, f, s, "a", nil)
	_, code := p.enable(t)
	p.pack(t, code)
	m.Installer.Modrinth.API = "http://127.0.0.1:1"
	// Nothing changed, so the pack that passed is still served.
	p.pack(t, code)
	publishMod(t, f, s, "b", nil)
	if info := p.public(t, code); !info.Updating || info.Pack {
		t.Fatalf("%+v", info)
	}
}

func TestPackLinkCodes(t *testing.T) {
	m, s, _, p := packSetup(t, platform.KindVanilla)
	want(t, p.Do("PUT", "/api/servers/abc/pack-link", `{"enabled":true,"address":"x.org"}`, p.operator), 403)
	want(t, p.Do("GET", "/api/servers/abc/pack-link", "", p.viewer), 403)
	for _, bad := range []string{`{"enabled":true}`, `{"address":"http://x.org"}`, `{"address":"x.org/y"}`, `{"address":"a b"}`,
		`{"address":"x.org","notes":"` + strings.Repeat("a", 2001) + `"}`} {
		want(t, p.Do("PUT", "/api/servers/abc/pack-link", bad, p.admin), 400)
	}
	_, code := p.enable(t)
	p.public(t, code)

	// Wrong, off, replaced and deleted all look the same.
	gone := func(code string) string {
		t.Helper()
		w := p.Do("GET", "/api/join/"+code, "", nil)
		want(t, w, 404)
		x := p.Do("GET", "/api/join/"+code+"/pack.mrpack", "", nil)
		want(t, x, 404)
		return w.Body.String() + x.Body.String()
	}
	wrong := gone("nope")
	p.save(t, `{"enabled":false,"address":"mc.example.com"}`)
	if gone(code) != wrong {
		t.Fatal("a turned off link answers differently")
	}
	p.save(t, `{"enabled":true,"address":"[2001:db8::1]:25566"}`)
	p.public(t, code)

	want(t, p.Do("POST", "/api/servers/abc/pack-link/reset", "", p.admin), 200)
	next := New(m.mods).config("abc").Code // as after a restart
	if next == code || gone(code) != wrong {
		t.Fatal("the old code still works")
	}
	again := testPanel(t, m)
	want(t, again.Do("GET", "/api/join/"+next, "", nil), 200)

	log, err := os.ReadFile(filepath.Join(m.DataDir, "panel", "audit.log"))
	must(t, err)
	if strings.Contains(string(log), code) || strings.Contains(string(log), next) {
		t.Fatal("a code was logged")
	}
	must(t, m.Delete(s.ID()))
	if gone(next) != wrong {
		t.Fatal("a deleted server's link answers differently")
	}
}

func TestPackLinkLimit(t *testing.T) {
	_, _, _, p := packSetup(t, platform.KindVanilla)
	_, code := p.enable(t)
	for range joinPerMinute {
		p.public(t, code)
	}
	for _, c := range []string{code, "nope"} {
		want(t, p.Do("GET", "/api/join/"+c, "", nil), 429)
		want(t, p.Do("GET", "/api/join/"+c+"/pack.mrpack", "", nil), 429)
	}
	// Another address is not held back.
	want(t, p.Do("GET", "/api/join/"+code, "", nil, func(r *http.Request) { r.RemoteAddr = "203.0.113.9:1" }), 200)

	l := &joinLimit{}
	for range joinPerMinute {
		l.allow("2001:db8::1")
	}
	if l.allow("2001:db8::2") || !l.allow("2001:db8:0:1::1") {
		t.Fatal("IPv6 is counted by /64")
	}
}

func TestVersionRanges(t *testing.T) {
	for _, c := range []struct {
		r, v         string
		maven        bool
		match, known bool
	}{
		{"*", "weird", false, true, true},
		{"<2", "1.9.9+mc1.21", false, true, true},
		{"<2", "2.0.0", false, false, true},
		{">=1.2 <2", "1.5", false, true, true},
		{">=1.2 <2", "1.1", false, false, true},
		{"1.2.x", "1.2.7", false, true, true},
		{"1.2.x", "1.3", false, false, true},
		{"~1.2.3", "1.2.9", false, true, true},
		{"~1.2.3", "1.3.0", false, false, true},
		{"^1.2", "1.9", false, true, true},
		{"^1.2", "2.0", false, false, true},
		{"1.0.0", "1.0", false, true, true},
		{"<1.0.0", "1.0.0-beta.2", false, true, true},
		{"<2", "mc1.21-3", false, false, false},
		{"[1.0,2.0)", "1.5", true, true, true},
		{"[1.0,2.0)", "2.0", true, false, true},
		{"(,1.5]", "1.5", true, true, true},
		{"[1.5]", "1.5.0", true, true, true},
		{"(,1.0],[2.0,)", "3", true, true, true},
		{"(,1.0],[2.0,)", "1.5", true, false, true},
		{"", "1", true, true, true},
		{"1.0", "1", true, false, false},
		{"[1.0", "1", true, false, false},
		{"[", "1", true, false, false},
	} {
		match, known := modBreak{ranges: []string{c.r}, maven: c.maven}.matches(c.v)
		if match != c.match || known != c.known {
			t.Errorf("%q %q: %v %v", c.r, c.v, match, known)
		}
	}
}

// A jar is a stranger's file: nothing in it may crash the check.
func FuzzJarMetadata(f *testing.F) {
	f.Add(`{"id":"a","breaks":{"b":["1.x"]}}`, "[[mods]]\nmodId=\"a\"\nx='''")
	f.Add("\"\\", "[[dependencies.\nversion=\"")
	f.Fuzz(func(t *testing.T, fabric, toml string) {
		var m jarMeta
		m.ids = map[string]string{}
		m.readFabric([]byte(fabric))
		m.readNeoForge([]byte(toml), "1")
		for _, b := range m.breaks {
			b.matches(fabric)
			b.matches("1.0")
		}
	})
}

func TestPackLinkHugeJarMetadata(t *testing.T) {
	_, s, _, p := packSetup(t, platform.KindFabric)
	ids := strings.Repeat(`"x",`, 10_000) + `"y"`
	putMod(t, s, "a.jar", jarWith(t, map[string]string{"fabric.mod.json": `{"id":"a","version":"1","breaks":{"b":"` +
		strings.Repeat(">0 ", 300_000) + `"},"provides":[` + ids + `]}`}))
	putMod(t, s, "b.jar", jarWith(t, map[string]string{"fabric.mod.json": `{"id":"b","version":"` + strings.Repeat("0.", 500_000) + `1"}`}))
	start := time.Now()
	v, _ := p.enable(t)
	if took := time.Since(start); took > 10*time.Second {
		t.Fatal("the check took", took)
	}
	all := strings.Join(v.Warnings, "\n")
	for _, want := range []string{"a.jar says about other mods", "b.jar says about other mods", "may not work with b"} {
		if !strings.Contains(all, want) {
			t.Errorf("no warning %q in %q", want, v.Warnings)
		}
	}

	var m jarMeta
	m.ids = map[string]string{}
	for i := range 1000 {
		m.add(fmt.Sprint(i), "1")
	}
	if len(m.ids) != maxModIDs || !m.unread {
		t.Fatal(len(m.ids), "ids kept")
	}
}

func TestPackLinkCheckStopsOnTime(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	mods := []*packMod{{}, {}}
	if _, _, err := checkMods(ctx, packServer{kind: platform.KindFabric}, mods, depNames{}, nil); err == nil {
		t.Fatal("the check ran on past its time")
	}
}

func TestPackLinkUnreadMetadataWarns(t *testing.T) {
	for name, test := range map[string]struct{ kind, file, text string }{
		"not json": {platform.KindFabric, "fabric.mod.json", `{`},
		"provides": {platform.KindFabric, "fabric.mod.json", `{"id":"a","provides":"x"}`},
		"inline":   {platform.KindNeoForge, "META-INF/neoforge.mods.toml", "[[mods]]\nmodId=\"a\"\n[dependencies]\na=[{modId=\"b\",type=\"incompatible\"}]\n"},
	} {
		if m := readOne(t, test.kind, test.file, test.text); !m.unread {
			t.Error(name, "was not noticed")
		}
	}
	// A byte order mark is no reason to miss a conflict.
	m := readOne(t, platform.KindFabric, "fabric.mod.json", "\ufeff"+`{"id":"a","breaks":{"b":"*"}}`)
	if m.unread || len(m.breaks) != 1 {
		t.Fatalf("%+v", m)
	}
}

func readOne(t *testing.T, kind, file, text string) jarMeta {
	t.Helper()
	b := jarWith(t, map[string]string{file: text})
	return readJarMeta(bytes.NewReader(b), int64(len(b)), kind)
}

// counted makes the manager's Modrinth requests countable.
func counted(m *app) *atomic.Int32 {
	n := new(atomic.Int32)
	m.Installer.Modrinth.Client = &http.Client{Transport: fakes.Transport(func(r *http.Request) (*http.Response, error) {
		n.Add(1)
		return http.DefaultTransport.RoundTrip(r)
	})}
	return n
}

func TestPackLinkRetries(t *testing.T) {
	m, s, f, _ := packSetup(t, platform.KindFabric)
	publishMod(t, f, s, "a", nil)
	api := m.Installer.Modrinth.API
	m.Installer.Modrinth.API = "http://127.0.0.1:1"
	n := counted(m)
	links := New(m.mods)
	check := func() *packBuild { return links.current(t.Context(), s, time.Minute) }

	// An outage is tried again, waiting longer each time.
	var waited []time.Duration
	for range 9 {
		b := check()
		if b.retryAt.IsZero() {
			t.Fatal("an outage is not tried again")
		}
		waited = append(waited, time.Until(b.retryAt).Round(time.Second))
		before := n.Load()
		check()
		if n.Load() != before {
			t.Fatal("asked again before the wait was over")
		}
		b.retryAt = time.Now()
	}
	if waited[0] != packRetry || waited[1] != 2*packRetry || waited[8] != maxPackRetry {
		t.Fatal(waited)
	}
	m.Installer.Modrinth.API = api
	if b := check(); !b.ready() || b.data == nil {
		t.Fatalf("%+v", b.problems)
	}
}

func TestPackLinkDoesNotRetryWhatOnlyTheModsCanFix(t *testing.T) {
	m, s, f, _ := packSetup(t, platform.KindFabric)
	var deps []catalog.Dependency
	for i := range content.MaxLookups + 1 {
		v := f.Add(fmt.Sprint("d", i), "1", "release")
		deps = append(deps, catalog.Dependency{Type: "optional", VersionID: v.ID})
	}
	publishMod(t, f, s, "a", nil).Dependencies = deps
	n := counted(m)
	links := New(m.mods)
	b := links.current(t.Context(), s, time.Minute)
	if b.ready() || !b.retryAt.IsZero() {
		t.Fatalf("%+v", b)
	}
	before := n.Load()
	links.current(t.Context(), s, time.Minute)
	if n.Load() != before {
		t.Fatal("asked Modrinth again")
	}
	// What was looked up is remembered for the next check.
	putMod(t, s, "other.jar", fakes.Jar(t))
	links.current(t.Context(), s, time.Minute)
	if again := n.Load() - before; again > 10 {
		t.Fatal(again, "requests to check again")
	}
}

// A file name that is a path on Windows must not reach a player's launcher.
func TestPackLinkRefusesOddFileNames(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows has no such file names")
	}
	_, s, f, p := packSetup(t, platform.KindFabric)
	v := f.Add("a", "1", "release")
	putMod(t, s, `x\..\..\..\evil.jar`, f.Files["/"+v.Files[0].Filename])
	view, code := p.enable(t)
	if !strings.Contains(strings.Join(view.Problems, "\n"), "not a plain file name") {
		t.Fatal(view.Problems)
	}
	want(t, p.Do("GET", "/api/join/"+code+"/pack.mrpack", "", nil), 503)
}

// Whatever stopped a check, putting it right must get the pack back.
func TestPackLinkRecoversFromUnreadableFiles(t *testing.T) {
	_, s, f, p := packSetup(t, platform.KindFabric)
	publishMod(t, f, s, "a", nil)
	outside := filepath.Join(t.TempDir(), "x")
	must(t, os.WriteFile(outside, []byte("x"), 0o644))
	link := filepath.Join(s.FilesDir(), platform.ContentMods, "z.jar")
	if err := os.Symlink(outside, link); err != nil {
		t.Skip("no symlinks here:", err)
	}
	v, code := p.enable(t)
	if !strings.Contains(strings.Join(v.Problems, "\n"), "z.jar could not be read") {
		t.Fatal(v.Problems)
	}
	must(t, os.Remove(link))
	if info := p.public(t, code); !info.Pack {
		t.Fatalf("%+v", info)
	}
}

func TestPackLinkAdminChecksAgain(t *testing.T) {
	if runtime.GOOS == "windows" || os.Getuid() == 0 {
		t.Skip("needs a file that can't be read")
	}
	_, s, f, p := packSetup(t, platform.KindFabric)
	v := publishMod(t, f, s, "a", nil)
	path := filepath.Join(s.FilesDir(), platform.ContentMods, v.Files[0].Filename)
	must(t, os.Chmod(path, 0))
	view, code := p.enable(t)
	if !strings.Contains(strings.Join(view.Problems, "\n"), "could not be read") {
		t.Fatal(view.Problems)
	}
	// Nothing the key sees changes.
	must(t, os.Chmod(path, 0o644))
	if view, _ = p.enable(t); len(view.Problems) != 0 {
		t.Fatal(view.Problems)
	}
	p.pack(t, code)
}

// Geyser's jar doesn't come from Modrinth. Players don't need it, and what
// needs it has it.
func TestPackLinkWithGeyser(t *testing.T) {
	_, s, f, p := packSetup(t, platform.KindFabric)
	publishMod(t, f, s, "floodgate", nil, "required:"+geyserProject)
	jar := jarWith(t, map[string]string{"fabric.mod.json": `{"id":"geyser"}`})
	putMod(t, s, "geyser-fabric.jar", jar)
	must(t, modsOf(s).WritePackRecords(nil, map[string]content.Record{"geyser-fabric.jar": {File: "geyser-fabric.jar", Name: "Geyser",
		ProjectID: geyserProject, SHA512: sha512Hex(jar), ServerSide: "required", ClientSide: "unsupported", Source: content.SourceGeyser}}))
	v, code := p.enable(t)
	if len(v.Problems) != 0 || len(v.Warnings) != 0 {
		t.Fatalf("%+v", v)
	}
	if info := p.public(t, code); !info.Pack || len(info.Manual) != 0 {
		t.Fatalf("%+v", info)
	}
}

func TestPackLinkPointsToCurseForge(t *testing.T) {
	m, s, _, p := packSetup(t, platform.KindFabric)
	c := fakes.KeyedCurseForge(t, m.Installer)
	c.Mod(11, catalog.CurseMods, "Alpha")
	c.Jar(11, 1001, "alpha.jar")
	change(t, s, func(c *server.Config) { c.Version = "1.21" })
	addCurse(t, modsOf(s), "11")

	_, code := p.enable(t)
	want := []joinMod{{Name: "Alpha", Version: "alpha", URL: "https://www.curseforge.com/minecraft/mc-mods/alpha/files/1001"}}
	if got := p.public(t, code).Manual; !slices.Equal(got, want) {
		t.Fatalf("%+v", got)
	}
	// Without the key there is still a link.
	must(t, m.Installer.Curse.RemoveKey())
	mods := []*packMod{{in: content.Installed{Record: content.Record{File: "alpha.jar", ProjectID: "11", Source: catalog.SourceCurseForge}}}}
	if got := cursePages(t.Context(), m.Installer.Curse, mods)["alpha.jar"]; got != "https://www.curseforge.com/projects/11" {
		t.Fatal(got)
	}
}

func TestBedrockJoinPage(t *testing.T) {
	m, _ := testServer(t)
	paneltest.Bedrock(t, m.Manager)
	s := paneltest.NewBedrock(t, m.Manager)
	p := testPanel(t, m)
	admin := p.MustSetup(t)
	path := "/api/servers/" + s.ID() + "/pack-link"
	w := p.Do("PUT", path, `{"enabled":true,"address":"example.com","notes":""}`, admin)
	want(t, w, 200)
	var link packLinkView
	must(t, json.Unmarshal(w.Body.Bytes(), &link))
	w = p.Do("GET", "/api"+link.URL, "", nil)
	want(t, w, 200)
	var info joinInfo
	must(t, json.Unmarshal(w.Body.Bytes(), &info))
	if !info.Bedrock || info.Pack || info.Loader != "" || len(link.Problems) != 0 {
		t.Fatalf("%+v %+v", info, link)
	}
}
