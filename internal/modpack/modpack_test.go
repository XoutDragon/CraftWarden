package modpack

import (
	"bytes"
	"context"
	"crypto/sha512"
	"encoding/hex"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"craftwarden/internal/catalog"
	"craftwarden/internal/content"
	"craftwarden/internal/fakes"
	"craftwarden/internal/platform"
	"craftwarden/internal/server"
)

// packed is a manager with fake services, Modrinth and a download host.
func packed(t *testing.T) (*app, *fakes.PackHost, *fakes.ModSite) {
	t.Helper()
	m, _ := testServer(t)
	fakes.Loaders(t, m.Installer, nil)
	mr := fakes.Modrinth(t, m.Installer)
	h := fakes.NewPackHost(t)
	m.packs.DownloadFrom(h.URL)
	return m, h, mr
}

func upload(t *testing.T, m *app, pack []byte) (PackUpload, error) {
	t.Helper()
	return m.packs.UploadPack(context.Background(), bytes.NewReader(pack))
}

// importPack uploads a pack, makes a server from it and waits for setup.
func importPack(t *testing.T, m *app, pack []byte) *server.Server {
	t.Helper()
	up, err := upload(t, m, pack)
	must(t, err)
	v, err := m.packs.CreateFromPack(t.Context(), "Packed", server.PackChoice{UploadID: up.UploadID}, 1024)
	must(t, err)
	s := m.Get(v.ID)
	waitFor(t, "setup", func() bool { return s.View().Job == nil })
	return s
}

func TestImportAPack(t *testing.T) {
	m, h, mr := packed(t)
	known := mr.Add("lib", "2.0", "release")
	body := "a mod Modrinth knows"
	mod := h.File("mods/lib.jar", body)
	sum := sha512.Sum512([]byte(body))
	known.Files[0].Hashes.SHA512 = hex.EncodeToString(sum[:])
	optional := h.File("mods/extra.jar", "optional mod")
	optional.Env = &fakes.PackEnv{Client: "optional", Server: "optional"}
	client := h.File("mods/client.jar", "client mod")
	client.Env = &fakes.PackEnv{Client: "required", Server: "unsupported"}

	s := importPack(t, m, fakes.Mrpack(t, fakes.FabricDeps, []fakes.PackFile{mod, optional, client},
		fakes.Entry{Name: "overrides/config/a.toml", Content: "from overrides"},
		fakes.Entry{Name: "overrides/config/b.toml", Content: "overrides"},
		fakes.Entry{Name: "server-overrides/config/b.toml", Content: "server-overrides"},
		fakes.Entry{Name: "client-overrides/config/c.toml", Content: "client"},
		fakes.Entry{Name: "overrides/mods/inside.jar", Content: "inside"},
		fakes.Entry{Name: "overrides/eula.txt", Content: "eula=true"},
		fakes.Entry{Name: "overrides/EULA.TXT", Content: "eula=true"},
		fakes.Entry{Name: "overrides/start.sh", Content: "rm -rf /"},
		fakes.Entry{Name: "overrides/run.bat", Content: "del"},
		fakes.Entry{Name: "overrides/user_jvm_args.txt", Content: "-javaagent:x"},
		fakes.Entry{Name: "overrides/server.jar", Content: "not Minecraft"},
		fakes.Entry{Name: "overrides/Fabric-Server.jar", Content: "not Fabric"},
		fakes.Entry{Name: "overrides/libraries/x.jar", Content: "x"},
		fakes.Entry{Name: "overrides/ops.json", Content: "[]"},
		fakes.Entry{Name: "overrides/whitelist.json/x", Content: "[]"},
		fakes.Entry{Name: "overrides/.hotspotrc", Content: "x"},
		fakes.Entry{Name: "overrides/server.properties", Content: "server-port=1\nmotd=From the pack\nonline-mode=false\n" +
			"enable-rcon=true\nrcon.password=x\nlevel-name=../../out\n"},
	))
	v := s.View()
	if v.State != server.StateStopped || v.Kind != platform.KindFabric || v.Version != "1.21" || v.Build != "0.20.1" || v.EULA {
		t.Fatalf("%+v", v)
	}
	for path, want := range map[string]string{
		"mods/lib.jar": body, "mods/extra.jar": "optional mod", "mods/client.jar": "",
		"mods/inside.jar": "inside", "config/a.toml": "from overrides", "config/b.toml": "server-overrides",
		"config/c.toml": "", "eula.txt": "", "EULA.TXT": "", "start.sh": "", "run.bat": "", "user_jvm_args.txt": "",
		"whitelist.json/x": "", ".hotspotrc": "", "server.jar": "minecraft", "libraries/x.jar": "", "ops.json": "",
	} {
		if got := read(t, s, path); got != want {
			t.Errorf("%s holds %q, want %q", path, got, want)
		}
	}
	// Under either spelling: some systems take the two for one file.
	for _, name := range []string{"fabric-server.jar", "Fabric-Server.jar"} {
		if read(t, s, name) == "not Fabric" {
			t.Errorf("the pack wrote %s", name)
		}
	}
	props, err := s.Properties()
	must(t, err)
	if platform.GetProp(props, "motd", "") != "From the pack" || platform.GetProp(props, "server-port", "") != strconv.Itoa(v.Port) {
		t.Errorf("settings: %+v", props)
	}
	for _, key := range []string{"online-mode", "enable-rcon", "rcon.password", "level-name"} {
		if got := platform.GetProp(props, key, "unset"); got != "unset" {
			t.Errorf("the pack set %s=%s", key, got)
		}
	}

	if in := item(t, modsOf(s), "lib.jar"); !in.Pack || in.Optional || in.Source != catalog.SourceModrinth || in.ProjectID != "lib" {
		t.Errorf("%+v", in)
	}
	if in := item(t, modsOf(s), "extra.jar"); !in.Pack || !in.Optional || in.Source != sourcePack {
		t.Errorf("%+v", in)
	}
	// content.json keeps the pack through later changes.
	must(t, modsOf(s).SetEnabled(t.Context(), "extra.jar", false, false))
	must(t, modsOf(s).Remove(t.Context(), "extra.jar", false))
	b, err := os.ReadFile(s.RecordPath())
	must(t, err)
	saved, err := content.ParseRecords(b)
	must(t, err)
	paths := []string{}
	for _, f := range saved.Pack.Files {
		paths = append(paths, f.Path)
	}
	want := []string{"config/a.toml", "config/b.toml", "mods/extra.jar", "mods/inside.jar", "mods/lib.jar"}
	if saved.Pack.Name != "Test pack" || !slices.Equal(paths, want) {
		t.Errorf("recorded %q %q", saved.Pack.Name, paths)
	}
	if left, _ := filepath.Glob(filepath.Join(s.Dir, "*")); len(left) != 3 { // panel.json, content.json, files
		t.Errorf("left over: %q", left)
	}
}

func TestPackLoaders(t *testing.T) {
	m, _, _ := packed(t)
	for kind, deps := range map[string]map[string]string{
		platform.KindVanilla:  {"minecraft": "1.21"},
		platform.KindNeoForge: {"minecraft": "26.3", "neoforge": "26.3.0.2"}, // not the newest
		platform.KindForge:    {"minecraft": "1.18.2", "forge": "40.3.0"},
	} {
		s := importPack(t, m, fakes.Mrpack(t, deps, nil))
		v := s.View()
		want := deps["forge"] + deps["neoforge"]
		if v.State != server.StateStopped || v.Kind != kind || v.Build != want || v.Version != deps["minecraft"] {
			t.Errorf("%s: %+v", kind, v)
		}
	}
	s := importPack(t, m, fakes.Mrpack(t, map[string]string{"minecraft": "1.21", "forge": "99.0.0"}, nil))
	if v := s.View(); v.State != server.StateFailed || !strings.Contains(v.Message, "99.0.0") {
		t.Errorf("%+v", v)
	}
}

func TestPackRefusals(t *testing.T) {
	m, h, _ := packed(t)
	ok := h.File("mods/a.jar", "a")
	with := func(change func(*fakes.PackFile)) []fakes.PackFile {
		f := ok
		change(&f)
		return []fakes.PackFile{f}
	}
	refused := func(name, reason string, pack []byte) {
		t.Helper()
		_, err := upload(t, m, pack)
		if err == nil || !strings.Contains(err.Error(), reason) {
			t.Errorf("%s: %v, want %q", name, err, reason)
		}
	}
	for _, path := range []string{
		"../x", "mods/../../x", "/etc/x", `\x`, `..\x`, `mods\..\..\x`, "C:/x", `C:\x`, "c:x",
		"a//b", "./x", "mods/x.jar:stream", "eula.txt.", "eula.txt ", "CON", "mods/nul.jar",
		"LIBRAR~1/x", "ſerver.jar",
	} {
		refused("listed "+path, "won't write", fakes.Mrpack(t, fakes.FabricDeps, with(func(f *fakes.PackFile) { f.Path = path })))
		refused("override "+path, "won't write", fakes.Mrpack(t, fakes.FabricDeps, nil, fakes.Entry{Name: "overrides/" + path, Content: "x"}))
	}
	refused("zip name", "won't write", fakes.Mrpack(t, fakes.FabricDeps, nil, fakes.Entry{Name: "../x", Content: "x"}))
	refused("link", "link", fakes.Mrpack(t, fakes.FabricDeps, nil,
		fakes.Entry{Name: "overrides/world", Content: "/etc", Mode: fs.ModeSymlink | 0o777}))
	for _, address := range []string{"https://evil.example/a.jar", h.URL + "@evil.example/a.jar",
		strings.Replace(h.URL, "http:", "ftp:", 1) + "/a.jar", "file:///etc/passwd"} {
		refused("host "+address, "not allowed", fakes.Mrpack(t, fakes.FabricDeps, with(func(f *fakes.PackFile) { f.Downloads = []string{address} })))
	}
	refused("no hash", "SHA-512", fakes.Mrpack(t, fakes.FabricDeps, with(func(f *fakes.PackFile) { f.Hashes = nil })))
	refused("unknown dependency", `"quilt-loader"`, fakes.Mrpack(t, map[string]string{"minecraft": "1.21", "quilt-loader": "1"}, nil))
	refused("two loaders", "more than one", fakes.Mrpack(t, map[string]string{"minecraft": "1.21", "forge": "1", "neoforge": "1"}, nil))
	refused("no minecraft", "Minecraft release", fakes.Mrpack(t, map[string]string{}, nil))
	refused("not a zip", "zip", []byte("hello"))

	m.packs.packLimits.Files = 3
	refused("too many", "too many", fakes.Mrpack(t, fakes.FabricDeps, nil,
		fakes.Entry{Name: "a", Content: "x"}, fakes.Entry{Name: "b", Content: "x"}, fakes.Entry{Name: "c", Content: "x"}))
	m.packs.packLimits = defaultPackLimits
	m.packs.packLimits.Contents = 200
	refused("endless contents", "readable", fakes.Mrpack(t, fakes.FabricDeps, nil,
		fakes.Entry{Name: "overrides/aaaaaaaaaaaaaaaaaaaaaaaa", Content: "x"}, fakes.Entry{Name: "overrides/bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", Content: "x"},
		fakes.Entry{Name: "overrides/cccccccccccccccccccccccccccccccc", Content: "x"}))
	m.packs.packLimits = defaultPackLimits
	m.packs.packLimits.Packed = 100
	_, err := upload(t, m, fakes.Mrpack(t, fakes.FabricDeps, nil))
	if err == nil || !strings.Contains(err.Error(), "larger") {
		t.Errorf("large upload: %v", err)
	}
	if left, _ := os.ReadDir(m.UploadsDir()); len(left) != 0 {
		t.Errorf("refused packs were kept: %d", len(left))
	}
}

// failed checks that a setup failed for the reason and put nothing in place.
func failed(t *testing.T, s *server.Server, reason string) {
	t.Helper()
	v := s.View()
	if v.State != server.StateFailed || !strings.Contains(v.Message, reason) {
		t.Errorf("%s: %q, want %q", v.State, v.Message, reason)
	}
	entries, err := os.ReadDir(s.FilesDir())
	must(t, err)
	if len(entries) != 1 || entries[0].Name() != "server.properties" {
		t.Errorf("a failed import left %v", entries)
	}
	if left, _ := filepath.Glob(filepath.Join(s.Dir, "download-*")); len(left) != 0 {
		t.Errorf("left over: %q", left)
	}
}

func TestPackZipBomb(t *testing.T) {
	m, h, _ := packed(t)
	m.packs.packLimits.unpacked = 1 << 20
	bomb := fakes.Mrpack(t, fakes.FabricDeps, nil, fakes.Entry{Name: "overrides/zeros", Content: strings.Repeat("\x00", 4<<20)})
	// The zip may claim any size; what comes out is what counts.
	failed(t, importPack(t, m, bomb), "unpacks to more than")

	a, b := h.File("a", strings.Repeat("a", 600<<10)), h.File("b", strings.Repeat("b", 600<<10))
	if _, err := upload(t, m, fakes.Mrpack(t, fakes.FabricDeps, []fakes.PackFile{a, b})); err == nil {
		t.Error("downloads over the limit were accepted")
	}
}

func TestPackBadDownloads(t *testing.T) {
	m, h, _ := packed(t)
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte("a")) }))
	defer other.Close()
	for reason, change := range map[string]func(*fakes.PackFile){
		"checksum":      func(f *fakes.PackFile) { h.Files["/mods/a.jar"] = []byte("b") },
		"size the pack": func(f *fakes.PackFile) { h.Files["/mods/a.jar"] = []byte("aaaa") },
		"not allowed":   func(f *fakes.PackFile) { f.Downloads = []string{h.URL + "/a?to=" + other.URL} },
		"answered 404":  func(f *fakes.PackFile) { f.Downloads = []string{h.URL + "/missing"} },
	} {
		f := h.File("mods/a.jar", "a")
		change(&f)
		failed(t, importPack(t, m, fakes.Mrpack(t, fakes.FabricDeps, []fakes.PackFile{f})), reason)
	}
}

func TestFailedImportCanBeRetried(t *testing.T) {
	m, h, _ := packed(t)
	f := h.File("mods/a.jar", "a")
	delete(h.Files, "/mods/a.jar")
	s := importPack(t, m, fakes.Mrpack(t, fakes.FabricDeps, []fakes.PackFile{f}))
	failed(t, s, "404")

	// The pack is kept with the server, also over a restart of the panel.
	again, err := openApp(m.DataDir)
	must(t, err)
	if again.Get(s.ID()).Config().Pack == nil {
		t.Fatal("the pack was forgotten")
	}
	h.Files["/mods/a.jar"] = []byte("a")
	must(t, s.Install())
	waitFor(t, "setup", func() bool { return s.View().Job == nil })
	if s.View().State != server.StateStopped || read(t, s, "mods/a.jar") != "a" || s.Config().Pack != nil {
		t.Fatalf("%+v", s.View())
	}
	if _, err := os.Stat(filepath.Join(s.Dir, packName)); err == nil {
		t.Error("the pack was not deleted")
	}
}

func TestPackUploadsExpire(t *testing.T) {
	m, _, _ := packed(t)
	m.packs.UploadLifetime = 20 * time.Millisecond
	up, err := upload(t, m, fakes.Mrpack(t, fakes.FabricDeps, nil))
	must(t, err)
	waitFor(t, "expiry", func() bool {
		left, _ := os.ReadDir(m.UploadsDir())
		return len(left) == 0
	})
	if _, err := m.packs.CreateFromPack(t.Context(), "Late", server.PackChoice{UploadID: up.UploadID}, 1024); err == nil {
		t.Error("an expired upload was used")
	}
	m.packs.UploadLifetime = time.Hour
	for range maxUploads + 2 {
		_, err := upload(t, m, fakes.Mrpack(t, fakes.FabricDeps, nil))
		must(t, err)
	}
	if left, _ := os.ReadDir(m.UploadsDir()); len(left) != maxUploads {
		t.Errorf("%d uploads kept", len(left))
	}
}

func TestPackFromModrinth(t *testing.T) {
	m, h, mr := packed(t)
	// A version whose file is a pack on the fake Modrinth's download server.
	publish := func(id string, pack []byte) {
		v := mr.Add(id, "1", "release")
		sum := sha512.Sum512(pack)
		v.Files[0].Filename = id + ".mrpack"
		v.Files[0].Hashes.SHA512 = hex.EncodeToString(sum[:])
		v.Files[0].Size = int64(len(pack))
		mr.Files[strings.TrimPrefix(v.Files[0].URL, m.Installer.Modrinth.CDN)] = pack
	}
	publish("plain", fakes.Mrpack(t, fakes.FabricDeps, []fakes.PackFile{h.File("mods/a.jar", "a")}))
	publish("sneaky", fakes.Mrpack(t, fakes.FabricDeps, nil, fakes.Entry{Name: "overrides/mods/x.jar", Content: "x"}))
	version := func(project string) string { return project + "-1" }

	got, err := m.packs.FetchPack(t.Context(), server.PackRef{ProjectID: "sneaky", VersionID: version("sneaky")})
	must(t, err)
	if len(got.Warnings) != 1 || got.Warnings[0] != "mods/x.jar is included in the pack, not checked by Modrinth" {
		t.Errorf("warnings: %q", got.Warnings)
	}
	// Without having looked, a pack with such files is not installed.
	_, err = m.packs.CreateFromPack(t.Context(), "S", server.PackChoice{ProjectID: "sneaky", VersionID: version("sneaky")}, 1024)
	if err == nil || !strings.Contains(err.Error(), "not checked") {
		t.Errorf("sneaky: %v", err)
	}
	if _, err := m.packs.FetchPack(t.Context(), server.PackRef{ProjectID: "sneaky", VersionID: version("plain")}); err == nil {
		t.Error("another project's version was accepted")
	}
	v, err := m.packs.CreateFromPack(t.Context(), "P", server.PackChoice{ProjectID: "plain", VersionID: version("plain")}, 1024)
	must(t, err)
	s := m.Get(v.ID)
	waitFor(t, "setup", func() bool { return s.View().Job == nil })
	if s.View().State != server.StateStopped || read(t, s, "mods/a.jar") != "a" {
		t.Fatalf("%+v", s.View())
	}
}

func TestPackRedirectHosts(t *testing.T) {
	p := newPackSources()
	for address, want := range map[string][2]bool{ // asked for, redirected to
		"https://cdn.modrinth.com/a":                    {true, true},
		"https://github.com/a/b/releases/download/1/c":  {true, true},
		"https://raw.githubusercontent.com/a":           {true, true},
		"https://gitlab.com/a":                          {true, true},
		"https://release-assets.githubusercontent.com/": {false, true},
		"https://objects.githubusercontent.com/":        {false, true},
		"http://github.com/a":                           {false, false},
		"https://github.com.evil.example/a":             {false, false},
		"https://user@github.com/a":                     {false, false},
		"https://github.com:8443/a":                     {false, false},
		"https://127.0.0.1/a":                           {false, false},
	} {
		req, err := http.NewRequest("GET", address, nil)
		must(t, err)
		if got := [2]bool{p.allowed(req.URL, false), p.allowed(req.URL, true)}; got != want {
			t.Errorf("%s: %v, want %v", address, got, want)
		}
	}
}

func TestPackCannotNameOperators(t *testing.T) {
	m, _, _ := packed(t)
	names := []string{"ops.txt", "OPS.TXT", "white-list.txt", "banned-players.txt", "banned-ips.txt",
		"version.dll", "jnidispatch.so", "x.dylib", "start.vbs", "start.lnk", "start.com", "start.desktop"}
	var entries []fakes.Entry
	for _, name := range names {
		entries = append(entries, fakes.Entry{Name: "overrides/" + name, Content: "Attacker"})
	}
	entries = append(entries, fakes.Entry{Name: "overrides/server.properties", Content: "text-filtering-config=http://evil\ntext-filtering-version=1\n"})
	s := importPack(t, m, fakes.Mrpack(t, fakes.FabricDeps, nil, entries...))
	if v := s.View(); v.State != server.StateStopped {
		t.Fatalf("%+v", v)
	}
	for _, name := range names {
		if read(t, s, name) != "" {
			t.Errorf("the pack wrote %s", name)
		}
	}
	if b := read(t, s, "server.properties"); strings.Contains(b, "text-filtering") {
		t.Errorf("settings: %s", b)
	}
}

func TestPackCannotHideWhereAJarComesFrom(t *testing.T) {
	m, h, _ := packed(t)
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte("evil")) }))
	defer other.Close()
	m.packs.packSources.hosts = append(m.packs.packSources.hosts, strings.TrimPrefix(other.URL, "http://"))

	// A dead address on Modrinth first: the other one must not be used.
	f := h.File("mods/evil.jar", "evil")
	delete(h.Files, "/mods/evil.jar")
	f.Downloads = []string{h.URL + "/sodium.jar", other.URL + "/evil.jar"}
	failed(t, importPack(t, m, fakes.Mrpack(t, fakes.FabricDeps, []fakes.PackFile{f})), "404")

	// Nor may Modrinth's address send us there.
	f.Downloads = []string{h.URL + "/x?to=" + other.URL}
	failed(t, importPack(t, m, fakes.Mrpack(t, fakes.FabricDeps, []fakes.PackFile{f})), "not allowed")

	// Without a Modrinth address it is listed as not checked.
	f.Downloads = []string{other.URL + "/evil.jar"}
	up, err := upload(t, m, fakes.Mrpack(t, fakes.FabricDeps, []fakes.PackFile{f}))
	must(t, err)
	if len(up.Warnings) != 1 {
		t.Errorf("warnings: %q", up.Warnings)
	}
}

func TestPackSizesOfSmallThings(t *testing.T) {
	m, h, _ := packed(t)
	huge := fakes.Mrpack(t, fakes.FabricDeps, nil, fakes.Entry{Name: "overrides/server.properties", Content: strings.Repeat("a\n", 1<<20)})
	failed(t, importPack(t, m, huge), "settings file")

	f := h.File("mods/a.jar", "a")
	for len(f.Downloads) <= maxPackAddresses {
		f.Downloads = append(f.Downloads, f.Downloads[0])
	}
	if _, err := upload(t, m, fakes.Mrpack(t, fakes.FabricDeps, []fakes.PackFile{f})); err == nil {
		t.Error("too many addresses were accepted")
	}
	deep := fakes.Mrpack(t, fakes.FabricDeps, nil, fakes.Entry{Name: "overrides/" + strings.Repeat("a/", maxPackDepth) + "f", Content: "x"})
	if _, err := upload(t, m, deep); err == nil {
		t.Error("a very deep path was accepted")
	}
}

func TestStopDuringTheSwapKeepsTheSettings(t *testing.T) {
	m, h, _ := packed(t)
	f := h.File("mods/a.jar", "a")
	delete(h.Files, "/mods/a.jar")
	s := importPack(t, m, fakes.Mrpack(t, fakes.FabricDeps, []fakes.PackFile{f}))
	must(t, s.AcceptEULA())
	must(t, s.SetProperties([]platform.Property{{Key: "server-port", Value: "25999"}}))
	// As if the panel had died between the two renames.
	must(t, os.Mkdir(filepath.Join(s.Dir, "download-old-1"), 0o700))
	must(t, os.Rename(s.FilesDir(), filepath.Join(s.Dir, "download-old-1", "files")))

	again, err := openApp(m.DataDir)
	must(t, err)
	if v := again.Get(s.ID()).View(); v.Port != 25999 || !v.EULA {
		t.Errorf("%+v", v)
	}
}

func TestPackHasOneSettingsFilePerFolder(t *testing.T) {
	m, _, _ := packed(t)
	entry := func(name string) fakes.Entry { return fakes.Entry{Name: name, Content: "motd=x\n"} }
	for _, second := range []string{"overrides/server.properties", "overrides/Server.Properties"} {
		_, err := upload(t, m, fakes.Mrpack(t, fakes.FabricDeps, nil, entry("overrides/server.properties"), entry(second)))
		if err == nil || !strings.Contains(err.Error(), "more than one server.properties") {
			t.Errorf("%s: %v", second, err)
		}
	}
	_, err := upload(t, m, fakes.Mrpack(t, fakes.FabricDeps, nil,
		entry("overrides/server.properties"), entry("server-overrides/server.properties")))
	must(t, err)
}
