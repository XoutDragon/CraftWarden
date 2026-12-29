package world

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"craftwarden/internal/auth"
	"craftwarden/internal/fakes"
	"craftwarden/internal/paneltest"
	"craftwarden/internal/platform"
	"craftwarden/internal/server"
	"craftwarden/internal/webapi"
)

// oldServer is a Paper server as another panel keeps it.
func oldServer(prefix string, more ...zipEntry) []zipEntry {
	level := string(fakes.LevelDat("1.21"))
	out := []zipEntry{
		{Name: "server.properties", Content: "motd=§aFriday §lsurvival\nserver-port=25570\nmax-players=7\nlevel-name=earth\n" +
			"online-mode=false\nenable-rcon=true\nrcon.password=hunter2\nview-distance=9\n"},
		{Name: "earth/level.dat", Content: level}, {Name: "earth/region/r.0.0.mca", Content: "chunks"},
		{Name: "earth_nether/level.dat", Content: level}, {Name: "earth_nether/DIM-1/region/r.0.0.mca", Content: "nether"},
		{Name: "plugins/Essentials.jar", Content: "plugin"}, {Name: "plugins/Essentials/config.yml", Content: "a: 1"},
		{Name: "bukkit.yml", Content: "settings:\n  allow-end: true\n"}, {Name: "config/paper-global.yml", Content: "proxies:\n  velocity:\n    enabled: false\n"},
		{Name: "ops.json", Content: `[{"uuid":"1","name":"Alex","level":4}]`}, {Name: "whitelist.json", Content: "[]"},
		{Name: "eula.txt", Content: "eula=true"}, {Name: "paper-1.21.jar", Content: "old"}, {Name: "start.sh", Content: "java"},
		{Name: "libraries/a/b.jar", Content: "old"}, {Name: "versions/1.21/paper-1.21.jar", Content: "old"},
	}
	out = append(out, more...)
	for i := range out {
		out[i].Name = prefix + out[i].Name
	}
	return out
}

func tarOf(t *testing.T, headers []tar.Header, bodies []string) []byte {
	t.Helper()
	var b bytes.Buffer
	z := gzip.NewWriter(&b)
	w := tar.NewWriter(z)
	for i, h := range headers {
		h.Size, h.Mode = int64(len(bodies[i])), 0o644
		if h.Typeflag == 0 {
			h.Typeflag = tar.TypeReg
		}
		must(t, w.WriteHeader(&h))
		_, err := io.WriteString(w, bodies[i])
		must(t, err)
	}
	must(t, errors.Join(w.Close(), z.Close()))
	return b.Bytes()
}

func tarred(t *testing.T, entries []zipEntry) []byte {
	var headers []tar.Header
	var bodies []string
	for _, e := range entries {
		headers, bodies = append(headers, tar.Header{Name: e.Name}), append(bodies, e.Content)
	}
	return tarOf(t, headers, bodies)
}

func placed(t *testing.T, dir string, entries []zipEntry) string {
	t.Helper()
	for _, e := range entries {
		file := filepath.Join(dir, filepath.FromSlash(e.Name))
		must(t, os.MkdirAll(filepath.Dir(file), 0o755))
		must(t, os.WriteFile(file, []byte(e.Content), 0o644))
	}
	return dir
}

func noted(v ServerView, part string) bool {
	return slices.ContainsFunc(v.Notes, func(n string) bool { return strings.Contains(n, part) })
}

func nothingWaits(t *testing.T, m *app) {
	t.Helper()
	if left, _ := filepath.Glob(filepath.Join(m.UploadsDir(), "*")); len(left) != 0 {
		t.Errorf("left %v", left)
	}
}

func TestImportAServerFromEachPanel(t *testing.T) {
	const id = "3f0c1f5e-7f3c-4a53-9d0e-1c2b3a4d5e6f"
	for name, bring := range map[string]func(m *app, dir string) (ServerView, error){
		"Crafty's folder": func(m *app, dir string) (ServerView, error) {
			return m.copied(t, filepath.Join(placed(t, dir, oldServer("servers/"+id+"/")), "servers", id))
		},
		"Crafty's backup": func(m *app, _ string) (ServerView, error) {
			return m.worlds.ReceiveServer(bytes.NewReader(fakes.ZipOf(t, oldServer("")...)))
		},
		"Pterodactyl's backup": func(m *app, _ string) (ServerView, error) {
			return m.worlds.ReceiveServer(bytes.NewReader(tarred(t, oldServer("./"))))
		},
		"a backup on this computer": func(m *app, dir string) (ServerView, error) {
			file := filepath.Join(dir, "b.tar.gz")
			must(t, os.WriteFile(file, tarred(t, oldServer("")), 0o600))
			return m.copied(t, file)
		},
		"AMP's instance": func(m *app, dir string) (ServerView, error) {
			return m.copied(t, placed(t, dir, append(oldServer("Minecraft/"), zipEntry{Name: "AMPConfig.conf", Content: "x"})))
		},
		"MCSManager's daemon": func(m *app, dir string) (ServerView, error) {
			return m.copied(t, placed(t, dir, oldServer("data/InstanceData/"+id+"/")))
		},
	} {
		t.Run(name, func(t *testing.T) {
			m, _ := testServer(t)
			dir := t.TempDir()
			v, err := bring(m, dir)
			must(t, err)
			before := tree(t, dir)
			if v.Name != "Friday survival" || v.Kind != platform.KindPaper || v.Version != "1.21" || !v.Whole ||
				!noted(v, "Alex") || !noted(v, "online-mode") || !noted(v, "enable-rcon") {
				t.Fatalf("%+v", v)
			}
			cfg := server.Config{Name: "Mine", Kind: "fabric", Version: "1.21", MemoryMB: 1024}
			if _, err := m.worlds.CreateServer(t.Context(), cfg, v.UploadID); err == nil {
				t.Error("set up as another type")
			}
			cfg.Kind = ""
			made, err := m.worlds.CreateServer(t.Context(), cfg, v.UploadID)
			must(t, err)
			s := m.Get(made.ID)
			paneltest.WaitState(t, s, server.StateStopped)
			for file, want := range map[string]string{
				"earth/region/r.0.0.mca": "chunks", "earth_nether/DIM-1/region/r.0.0.mca": "nether",
				"plugins/Essentials.jar": "plugin", "plugins/Essentials/config.yml": "a: 1",
				"eula.txt": "", "paper-1.21.jar": "", "start.sh": "", "libraries/a/b.jar": "", "versions/1.21/paper-1.21.jar": "",
			} {
				if got := read(t, s, file); got != want {
					t.Errorf("%s: %q", file, got)
				}
			}
			if ops := read(t, s, "ops.json"); !strings.Contains(ops, `"name": "Alex"`) || !strings.Contains(ops, `"level": 4`) {
				t.Errorf("ops.json: %s", ops)
			}
			for key, want := range map[string]string{"server-port": "25570", "max-players": "7", "view-distance": "9",
				"level-name": "earth", "online-mode": "", "enable-rcon": "", "rcon.password": ""} {
				if got := paneltest.PropOf(t, s, key); got != want {
					t.Errorf("%s is %q", key, got)
				}
			}
			if s.View().EULA || s.Config().Kind != platform.KindPaper {
				t.Errorf("%+v", s.View())
			}
			nothingWaits(t, m)
			after := tree(t, dir)
			if len(before) != len(after) {
				t.Error("the original changed")
			}
			for file, was := range before {
				if after[file] != was {
					t.Errorf("the original %s changed", file)
				}
			}
			// Another with the same port gets one of its own.
			again, err := bring(m, t.TempDir())
			must(t, err)
			second, err := m.worlds.CreateServer(t.Context(), cfg, again.UploadID)
			must(t, err)
			if second.Port == 25570 {
				t.Error("two servers have one port")
			}
			paneltest.WaitState(t, m.Get(second.ID), server.StateStopped)
		})
	}
}

func TestImportOnlyAWorld(t *testing.T) {
	m, _ := testServer(t)
	level := string(fakes.LevelDat("1.20.1"))
	entries := []zipEntry{{Name: "save/level.dat", Content: level}, {Name: "save/region/a.mca", Content: "chunks"}, {Name: "save/session.lock", Content: "x"},
		{Name: "save/datapacks/quest/pack.mcmeta", Content: "{}"},
		{Name: "save_nether/level.dat", Content: level}, {Name: "save_nether/DIM-1/region/a.mca", Content: "nether"}}
	dir := placed(t, t.TempDir(), entries)
	for name, bring := range map[string]func() (ServerView, error){
		"the world":     func() (ServerView, error) { return m.copied(t, filepath.Join(dir, "save")) },
		"folder around": func() (ServerView, error) { return m.copied(t, dir) },
		"zip":           func() (ServerView, error) { return m.worlds.ReceiveServer(bytes.NewReader(fakes.ZipOf(t, entries...))) },
	} {
		v, err := bring()
		must(t, err)
		if v.Whole || v.Kind != "" || v.Version != "1.20.1" || v.Name != "My Island" || !noted(v, "quest") {
			t.Fatalf("%s: %+v", name, v)
		}
		cfg := server.Config{Name: "W", Version: "1.21", MemoryMB: 1024}
		if _, err := m.worlds.CreateServer(t.Context(), cfg, v.UploadID); err == nil {
			t.Error("made without a type")
		}
		cfg.Kind = platform.KindVanilla
		made, err := m.worlds.CreateServer(t.Context(), cfg, v.UploadID)
		must(t, err)
		s := m.Get(made.ID)
		paneltest.WaitState(t, s, server.StateStopped)
		if read(t, s, "world/region/a.mca") != "chunks" || read(t, s, "world/DIM-1/region/a.mca") != "nether" || read(t, s, "world/session.lock") != "" {
			t.Errorf("%s: %v", name, tree(t, s.FilesDir()))
		}
		nothingWaits(t, m)
	}
}

func TestImportedServersAreNotTrusted(t *testing.T) {
	m, _ := testServer(t)
	settings := zipEntry{Name: "server.properties", Content: "motd=x\n"}
	zip := func(entries ...zipEntry) []byte { return fakes.ZipOf(t, entries...) }
	whole := tarred(t, oldServer(""))
	for name, c := range map[string]struct {
		body []byte
		want string
	}{
		"nothing":            {nil, "not a .zip"},
		"not an archive":     {[]byte(strings.Repeat("x", 2000)), "not a .zip"},
		"no server":          {zip(zipEntry{Name: "a.txt", Content: "x"}), "no Minecraft server"},
		"an empty tar":       {tarOf(t, nil, nil), "no Minecraft server"},
		"a cut tar":          {whole[:len(whole)/2], "damaged"},
		"two servers":        {zip(append(oldServer("a/"), oldServer("b/")...)...), "2 servers (a, b)"},
		"a world outside":    {zip(zipEntry{Name: "server.properties", Content: "level-name=../../x\n"}), "outside"},
		"a container out":    {zip(settings, zipEntry{Name: "bukkit.yml", Content: "settings:\n  world-container: /etc\n"}), "outside"},
		"huge settings":      {zip(zipEntry{Name: "server.properties", Content: strings.Repeat("#", 2<<20)}), "far larger"},
		"Quilt":              {zip(settings, zipEntry{Name: "quilt-server-launch.jar", Content: "x"}), "Quilt"},
		"a file twice (tar)": {tarred(t, []zipEntry{settings, settings}), "twice"},
	} {
		if _, err := m.worlds.ReceiveServer(bytes.NewReader(c.body)); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v", name, err)
		}
		nothingWaits(t, m)
	}

	// What can't come along is left out and named, and nothing gets outside.
	link := tar.Header{Name: "earth", Typeflag: tar.TypeSymlink, Linkname: "/etc"}
	for name, body := range map[string][]byte{
		"tar": tarOf(t, []tar.Header{{Name: "server.properties"}, link, {Name: "hard", Typeflag: tar.TypeLink, Linkname: "../../panel/users.json"},
			{Name: "../escaped"}, {Name: "/etc/escaped"}, {Name: "plugins/a:b.txt"}}, []string{"motd=x\n", "", "", "x", "x", "x"}),
		"zip": zip(settings, zipEntry{Name: "earth", Content: "/etc", Mode: os.ModeSymlink | 0o777}, zipEntry{Name: "hard", Content: "x", Mode: os.ModeNamedPipe},
			zipEntry{Name: "../escaped", Content: "x"}, zipEntry{Name: "/etc/escaped", Content: "x"}, zipEntry{Name: `plugins\a`, Content: "x"}),
	} {
		v, err := m.worlds.ReceiveServer(bytes.NewReader(body))
		must(t, err)
		if !noted(v, "Left out 5") || !noted(v, "no world") {
			t.Errorf("%s: %q", name, v.Notes)
		}
		if left := tree(t, m.UploadsDir()); len(left) != 2 { // its folder and the settings
			t.Errorf("%s: %v", name, left)
		}
		m.worlds.Drop(v.UploadID)
	}

	was := m.worlds.Limits
	m.worlds.Limits.Unpacked = 1000
	big := []zipEntry{settings, {Name: "a.mca", Content: strings.Repeat("0", 1<<20)}}
	for name, body := range map[string][]byte{"tar": tarred(t, big), "zip": zip(big...)} {
		if _, err := m.worlds.ReceiveServer(bytes.NewReader(body)); err == nil || !strings.Contains(err.Error(), "too large") {
			t.Errorf("%s bomb: %v", name, err)
		}
	}
	m.worlds.Limits = was
	m.worlds.Limits.Servers = 3
	many := []zipEntry{settings, {Name: "a", Content: ""}, {Name: "b", Content: ""}, {Name: "c", Content: ""}}
	for name, body := range map[string][]byte{"tar": tarred(t, many), "zip": zip(many...)} {
		if _, err := m.worlds.ReceiveServer(bytes.NewReader(body)); err == nil || !strings.Contains(err.Error(), "more than 3") && !strings.Contains(err.Error(), "too large") {
			t.Errorf("%s: many files: %v", name, err)
		}
	}
	nothingWaits(t, m)
}

func TestCopyRefused(t *testing.T) {
	m, s := testServer(t)
	write(t, s, "server.properties", "motd=mine\n")
	refused := func(name, path, want string) {
		t.Helper()
		if _, err := m.copied(t, path); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", name, err)
		}
		nothingWaits(t, m)
	}
	refused("around ours", filepath.Dir(m.DataDir), "no Minecraft server")
	dir := placed(t, t.TempDir(), oldServer(""))
	refused("a relative path", "servers/a", "whole path")
	refused("nothing there", filepath.Join(dir, "nope"), "can't open")
	refused("our own server", s.FilesDir(), "own folder")
	refused("our folder", m.DataDir, "own folder")
	refused("our accounts", filepath.Join(m.DataDir, "panel"), "can't open")
	if runtime.GOOS != "windows" {
		link := filepath.Join(t.TempDir(), "link")
		must(t, os.Symlink(s.FilesDir(), link))
		refused("a link to ours", link, "own folder")
		refused("a device", "/dev/zero", "can't open")

		// A link in the server is left out, wherever it leads.
		must(t, os.Symlink(m.DataDir, filepath.Join(dir, "plugins", "ours")))
		must(t, os.Symlink("/etc/passwd", filepath.Join(dir, "whitelist.txt")))
		v, err := m.copied(t, dir)
		must(t, err)
		if !noted(v, "Left out 2") {
			t.Errorf("%q", v.Notes)
		}
		m.worlds.Drop(v.UploadID)
	}
	if os.Getuid() > 0 {
		must(t, os.Chmod(filepath.Join(dir, "earth", "region"), 0))
		t.Cleanup(func() { os.Chmod(filepath.Join(dir, "earth", "region"), 0o755) })
		refused("a folder it may not read", dir, "may not read earth/region")
	}
}

func TestWhatRanAServer(t *testing.T) {
	for name, c := range map[string]struct {
		files string
		want  string
	}{
		"vanilla":          {"server.jar versions/1.21/server-1.21.jar", platform.KindVanilla},
		"Forge":            {"libraries/net/minecraftforge/forge/1.21-51.0.33/unix_args.txt mods/a.jar", platform.KindForge},
		"NeoForge":         {"libraries/net/neoforged/neoforge/21.1.1/unix_args.txt libraries/net/minecraftforge/x.jar", platform.KindNeoForge},
		"Fabric":           {".fabric/server/1.21-server.jar mods/a.jar", platform.KindFabric},
		"Fabric, launcher": {"fabric-server-launch.jar", platform.KindFabric},
		"Paper": {"server.jar bukkit.yml spigot.yml config/paper-global.yml libraries/net/neoforged/srgutils/x.jar " +
			"libraries/net/neoforged/AutoRenamingTool/x.jar libraries/net/fabricmc/mapping-io/x.jar", platform.KindPaper},
		"Purpur":     {"purpur.yml paper.yml", platform.KindPaper},
		"Spigot":     {"spigot.yml", platform.KindPaper},
		"Mohist":     {"libraries/net/minecraftforge/forge/x.jar bukkit.yml plugins/a.jar", platform.KindForge},
		"only mods":  {"mods/a.jar", ""},
		"it changed": {".fabric/x.jar libraries/net/minecraftforge/forge/x.jar", ""},
		"Bedrock":    {"bedrock_server worlds/a/db/x", platform.KindBedrock},
	} {
		var entries []zipEntry
		for _, f := range strings.Fields(c.files) {
			entries = append(entries, zipEntry{Name: f, Content: "x"})
		}
		if got, _, err := kindOf(os.DirFS(placed(t, t.TempDir(), entries))); err != nil || got != c.want {
			t.Errorf("%s: %q, %v", name, got, err)
		}
	}
}

func TestImportVersions(t *testing.T) {
	m, _ := testServer(t)
	for _, version := range []string{"26.4", "25w14craftmine"} {
		v, err := m.worlds.ReceiveServer(bytes.NewReader(fakes.ZipOf(t,
			zipEntry{Name: "server.properties", Content: ""}, zipEntry{Name: "world/level.dat", Content: string(fakes.LevelDat(version))})))
		must(t, err)
		if _, err := m.worlds.CreateServer(t.Context(), server.Config{Name: "A", Version: "1.21", MemoryMB: 1024}, v.UploadID); err == nil {
			t.Errorf("a world of %s went to 1.21", version)
		}
		m.worlds.Drop(v.UploadID)
	}
}

func TestImportABedrockServer(t *testing.T) {
	m, _ := testServer(t)
	mojang := paneltest.Bedrock(t, m.Manager)
	_ = mojang
	m.Installer.GOOS, m.Installer.GOARCH = "linux", "amd64"
	versions, err := m.Installer.Platform(platform.KindBedrock)
	must(t, err)
	list, err := versions.Versions(t.Context())
	must(t, err)
	v, err := m.worlds.ReceiveServer(bytes.NewReader(fakes.ZipOf(t,
		zipEntry{Name: "server.properties", Content: "server-name=Kids\nserver-port=19140\nlevel-name=Fun\nonline-mode=false\nmax-players=3\n"},
		zipEntry{Name: "worlds/Fun/level.dat", Content: "x"}, zipEntry{Name: "worlds/Fun/db/1.ldb", Content: "chunks"},
		zipEntry{Name: "bedrock_server", Content: "old"}, zipEntry{Name: "evil.so", Content: "old"}, zipEntry{Name: "allowlist.json", Content: "[1]"})))
	must(t, err)
	if v.Kind != platform.KindBedrock || v.Name != "Kids" || noted(v, "no world") || !noted(v, "online-mode") {
		t.Fatalf("%+v", v)
	}
	made, err := m.worlds.CreateServer(t.Context(), server.Config{Name: "Kids", Version: list[0]}, v.UploadID)
	must(t, err)
	s := m.Get(made.ID)
	paneltest.JobDone(t, s)
	if s.View().State != server.StateStopped {
		t.Fatal(s.View().Message)
	}
	if read(t, s, "worlds/Fun/db/1.ldb") != "chunks" || read(t, s, "allowlist.json") != "[1]" || read(t, s, "evil.so") != "" ||
		read(t, s, "bedrock_server") == "old" || paneltest.PropOf(t, s, "server-port") != "19140" || paneltest.PropOf(t, s, "max-players") != "3" ||
		paneltest.PropOf(t, s, "online-mode") == "false" {
		t.Errorf("%v", tree(t, s.FilesDir()))
	}
}

func TestImportRoutes(t *testing.T) {
	m, _ := testServer(t)
	m.Hooks.CreateImported = m.worlds.CreateServer
	a := webapi.New(paneltest.Accounts(t, m.DataDir), auth.Access{}, fstest.MapFS{})
	server.Routes(a, m.Manager)
	Routes(a, m.worlds)
	p := paneltest.Panel{API: a}
	admin, operator, viewer := paneltest.SignedIn(t, p)
	dir := placed(t, t.TempDir(), oldServer(""))
	where, err := json.Marshal(map[string]string{"path": dir})
	must(t, err)
	for _, c := range []*http.Cookie{operator, viewer} {
		for _, path := range []string{"", "/copy", "/look", "/all", "/folder", "/x/done"} {
			paneltest.Want(t, p.Do("POST", "/api/server-imports"+path, string(where), c), 403)
		}
		paneltest.Want(t, p.Do("GET", "/api/server-imports", "", c), 403)
		paneltest.Want(t, p.Do("DELETE", "/api/server-imports", "", c), 403)
	}
	paneltest.Want(t, p.Do("GET", "/api/server-imports", "", admin), 204)
	paneltest.Want(t, p.Do("POST", "/api/server-imports/copy", string(where), admin), 200)
	if v := brought1(t, m); v.State != "done" || v.Found == nil || v.Found.Name != "Friday survival" {
		t.Fatalf("%+v", v)
	}
	paneltest.Want(t, p.Do("GET", "/api/server-imports", "", admin), 200)
	paneltest.Want(t, p.Do("DELETE", "/api/server-imports", "", admin), 204)
	paneltest.Want(t, p.Do("GET", "/api/server-imports", "", admin), 204)
	nothingWaits(t, m)

	// A folder from the browser, one file at a time.
	w := p.Do("POST", "/api/server-imports/folder", "", admin)
	paneltest.Want(t, w, 200)
	var up ServerView
	must(t, json.Unmarshal(w.Body.Bytes(), &up))
	for _, e := range append(oldServer("old/"), zipEntry{Name: "old/plugins/a|b", Content: "x"}) {
		r := p.Do("POST", "/api/world-uploads/"+up.UploadID+"/files?path="+strings.ReplaceAll(e.Name, "|", "%7C"), e.Content, admin)
		paneltest.Want(t, r, 204)
	}
	w = p.Do("POST", "/api/server-imports/"+up.UploadID+"/done", "", admin)
	paneltest.Want(t, w, 200)
	must(t, json.Unmarshal(w.Body.Bytes(), &up))
	if up.Kind != platform.KindPaper || !noted(up, "Left out 1") {
		t.Fatalf("%+v", up)
	}
	w = p.Do("POST", "/api/servers", `{"name":"A","version":"1.21","memoryMB":1024,"import":{"uploadId":"`+up.UploadID+`"}}`, admin)
	paneltest.Want(t, w, 200)
	paneltest.Want(t, p.Do("POST", "/api/servers", `{"name":"A","version":"1.21","memoryMB":1024,"import":{"uploadId":"`+up.UploadID+`"}}`, admin), 404)
	var made server.View
	must(t, json.Unmarshal(w.Body.Bytes(), &made))
	paneltest.WaitState(t, m.Get(made.ID), server.StateStopped)
}

func TestWhatComesAlong(t *testing.T) {
	for name, want := range map[string]bool{
		"EULA.txt": false, "librarie\u017f": false, "paper.JAR": false, "run.\u017fh": false, "eula.txt": false,
		"Überwelt": true, "ops.json": true, "server.properties": true,
	} {
		if taken(platform.KindPaper, name, false) != want {
			t.Errorf("%s: %v", name, !want)
		}
	}
	// A world can be called anything.
	m, _ := testServer(t)
	v, err := m.copied(t, placed(t, t.TempDir(), []zipEntry{
		{Name: "server.properties", Content: "level-name=\\u00dcberwelt\n"}, {Name: "Überwelt/level.dat", Content: string(fakes.LevelDat("1.21"))}}))
	must(t, err)
	if v.Version != "1.21" || len(v.Notes) != 0 {
		t.Errorf("%+v", v)
	}
}

// create makes the server that waits, and waits until it is set up.
func create(t *testing.T, m *app, v ServerView) *server.Server {
	t.Helper()
	made, err := m.worlds.CreateServer(t.Context(), server.Config{Name: "A", Version: "1.21", MemoryMB: 1024}, v.UploadID)
	must(t, err)
	s := m.Get(made.ID)
	paneltest.WaitState(t, s, server.StateStopped)
	return s
}

func received(t *testing.T, m *app, entries ...zipEntry) ServerView {
	t.Helper()
	v, err := m.worlds.ReceiveServer(bytes.NewReader(fakes.ZipOf(t, entries...)))
	must(t, err)
	return v
}

func TestImportNamesItsOperators(t *testing.T) {
	m, _ := testServer(t)
	const op = `{"uuid":"069a79f4-44e9-4726-a5be-fca90e38aaf5","name":"Mallory","level":4}`
	for name, c := range map[string]struct {
		file, content string
		note          string
		stays         bool // as an operator
	}{
		"plain":         {"ops.json", "[" + op + "]", "Mallory", true},
		"name twice":    {"ops.json", "[" + strings.Replace(op, `"level"`, `"Name":"Friend","level"`, 1) + "]", "Mallory", true},
		"one bad entry": {"ops.json", `[{"name":5},` + op + "]", "Mallory", true},
		"no name":       {"ops.json", `[{"uuid":"069a79f4-44e9-4726-a5be-fca90e38aaf5","level":4}]`, "make no sense: 1.", false},
		// Minecraft would read these, and Go doesn't.
		"a comment":     {"ops.json", "/**/[" + op + "]", "can't be read", false},
		"single quotes": {"ops.json", strings.ReplaceAll("["+op+"]", `"`, "'"), "can't be read", false},
		"too large":     {"ops.json", "[" + op + strings.Repeat(" ", 1<<20) + "]", "can't be read", false},
		"the old list":  {"ops.txt", "#who\nMallory\n", "It names Mallory", false},
	} {
		v := received(t, m, zipEntry{Name: "server.properties", Content: "motd=x\n"}, zipEntry{Name: c.file, Content: c.content})
		if !noted(v, c.note) {
			t.Errorf("%s: %q", name, v.Notes)
		}
		s := create(t, m, v)
		if got := read(t, s, c.file); strings.Contains(got, "069a79f4") != c.stays || strings.Contains(got, "Friend") || strings.Contains(got, "#who") {
			t.Errorf("%s: came along as %q", name, got)
		}
	}
}

func TestImportSaysWhatRuns(t *testing.T) {
	m, _ := testServer(t)
	level := string(fakes.LevelDat("1.21"))
	const menu = "world/datapacks/craftwarden-menu/data/x/function/load.mcfunction"
	v := received(t, m, zipEntry{Name: "server.properties", Content: "server-port=8080\n"}, zipEntry{Name: "world/level.dat", Content: level},
		zipEntry{Name: "world/datapacks/quest/pack.mcmeta", Content: "{}"}, zipEntry{Name: menu, Content: "op Mallory"},
		zipEntry{Name: "world/datapacks/bukkit/data/x/function/load.mcfunction", Content: "op Mallory"},
		zipEntry{Name: "spigot.yml", Content: "settings:\n  \"restart-script\": plugins/go # mine\n  bungeecord: false\n"})
	if v.Kind != platform.KindPaper || !noted(v, "commands: quest.") || !noted(v, "restart-script") {
		t.Errorf("%+v", v)
	}
	m.Hooks.Ports = func() []int { return []int{8080} } // CraftWarden's own
	s := create(t, m, v)
	if read(t, s, menu) != "" || read(t, s, "world/datapacks/bukkit/data/x/function/load.mcfunction") != "" || read(t, s, "world/datapacks/quest/pack.mcmeta") != "{}" {
		t.Errorf("%v", tree(t, s.FilesDir()))
	}
	if got := read(t, s, "spigot.yml"); got != "settings:\n  \"restart-script\": ./start.sh # mine\n  bungeecord: false\n" {
		t.Errorf("%q", got)
	}
	if port := paneltest.PropOf(t, s, "server-port"); port != "8081" {
		t.Errorf("port %s", port)
	}

	// The world is in a folder that stays behind.
	v = received(t, m, zipEntry{Name: "server.properties", Content: "level-name=cache\n"}, zipEntry{Name: "cache/level.dat", Content: level})
	if v.Version != "" || !noted(v, "no world") {
		t.Errorf("%+v", v)
	}
}

func TestImportSaysWhoRunsABedrockServer(t *testing.T) {
	m, _ := testServer(t)
	v := received(t, m, zipEntry{Name: "server.properties", Content: "\ufeffonline-mode=false\ndefault-player-permission-level=operator\nallow-cheats=true\nlevel-name=Fun\n"},
		zipEntry{Name: "worlds/Fun/level.dat", Content: "x"}, zipEntry{Name: "bedrock_server", Content: "x"},
		zipEntry{Name: "behavior_packs/vanilla_1.21/manifest.json", Content: "{}"}, zipEntry{Name: "behavior_packs/magic/scripts/main.js", Content: "x"},
		zipEntry{Name: "permissions.json", Content: `[{"permission":"operator","xuid":"123"},{"permission":"member","xuid":"456"}]`})
	for _, want := range []string{"1, with the Xbox account numbers 123.", "default-player-permission-level", "allow-cheats", "scripts: magic.", "online-mode"} {
		if !noted(v, want) {
			t.Errorf("nothing about %q: %q", want, v.Notes)
		}
	}
	b, err := os.ReadFile(filepath.Join(m.worlds.waiting[v.UploadID].dir, "server.properties"))
	must(t, err)
	if string(b) != "allow-cheats=true\nlevel-name=Fun\n" {
		t.Errorf("%q", b)
	}
}

// Nothing is left behind that nobody sees, and another try can't make a server
// without its files.
func TestImportFailsLate(t *testing.T) {
	m, _ := testServer(t)
	for _, entries := range [][]zipEntry{oldServer(""), {{Name: "w/level.dat", Content: string(fakes.LevelDat("1.21"))}}} {
		v := received(t, m, entries...)
		// The world is in place by then, and panel.json can't be written.
		m.Hooks.Ports = func() []int {
			dirs, _ := filepath.Glob(filepath.Join(m.ServersDir(), "*", "making"))
			for _, file := range dirs {
				must(t, os.MkdirAll(filepath.Join(filepath.Dir(file), "panel.json", "x"), 0o700))
			}
			return nil
		}
		cfg := server.Config{Name: "A", Version: "1.21", MemoryMB: 1024}
		if !v.Whole {
			cfg.Kind = platform.KindVanilla
		}
		_, err := m.worlds.CreateServer(t.Context(), cfg, v.UploadID)
		m.Hooks.Ports = func() []int { return nil }
		if err == nil {
			t.Fatal("made without its settings")
		}
		if left, _ := os.ReadDir(m.UploadsDir()); len(left) != 0 {
			t.Errorf("left %v", left)
		}
		if _, err := m.worlds.CreateServer(t.Context(), cfg, v.UploadID); err == nil || !strings.Contains(err.Error(), "gone") {
			t.Errorf("another try: %v", err)
		}
		if dirs, _ := os.ReadDir(m.ServersDir()); len(dirs) != 1 {
			t.Errorf("%v", dirs)
		}
	}
}

func TestImportPutsTheRestartScriptBack(t *testing.T) {
	for was, want := range map[string]string{
		"restart-script:\n":                "restart-script: ./start.sh\n",
		"restart-script: # none\n":         "restart-script: ./start.sh # none\n",
		"restart-script: ./go.sh # mine\n": "restart-script: ./start.sh # mine\n",
		"s: {restart-script: a b, c: d}\n": "s: {restart-script: ./start.sh, c: d}\n",
		"restart-script: './start.sh'\n":   "restart-script: './start.sh'\n",
	} {
		dir := placed(t, t.TempDir(), []zipEntry{{Name: "spigot.yml", Content: was}})
		must(t, (&foundServer{}).restarts(dir))
		if got, err := os.ReadFile(filepath.Join(dir, "spigot.yml")); err != nil || string(got) != want {
			t.Errorf("%q became %q %v", was, got, err)
		}
	}
}

// meanwhile runs do while the first file is being copied, and nothing beside it.
func meanwhile(m *app, do func()) {
	m.worlds.copiers = 1
	real, asked := m.DiskSpace, 0
	m.DiskSpace = func(dir string) (int64, int64, bool) {
		// The first time is before the copy, to see whether it fits.
		if asked++; asked == 2 {
			do()
		}
		return real(dir)
	}
}

func TestCopyWhileItStarts(t *testing.T) {
	m, _ := testServer(t)
	dir := placed(t, t.TempDir(), oldServer("", zipEntry{Name: "earth/session.lock", Content: "x"}))
	meanwhile(m, func() {
		must(t, os.Chtimes(filepath.Join(dir, "earth", "session.lock"), time.Time{}, time.Now().Add(time.Minute)))
	})
	if _, err := m.copied(t, dir); err == nil || !strings.Contains(err.Error(), "was started") {
		t.Error(err)
	}
	nothingWaits(t, m)
	if v, err := m.copied(t, dir); err != nil || noted(v, "couldn't check") {
		t.Error(err, v.Notes)
	}
}

// A drive letter, a share or a mount can begin inside CraftWarden's folder.
func TestOurFolders(t *testing.T) {
	m, s := testServer(t)
	ours, err := m.worlds.ours()
	must(t, err)
	for _, dir := range []string{m.DataDir, m.ServersDir(), s.Dir} {
		info, err := os.Stat(dir)
		must(t, err)
		if !ours.has(info) {
			t.Error(dir)
		}
	}
	if ours.within(t.TempDir()) {
		t.Error("everything is ours")
	}
}

func (m *app) copied(t *testing.T, from string) (ServerView, error) {
	t.Helper()
	return m.worlds.CopyServer(t.Context(), from, nil)
}
