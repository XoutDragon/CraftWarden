package files

import (
	"encoding/json"
	"net/http"
	"net/url"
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

var (
	must        = fakes.Must
	write, read = paneltest.Write, paneltest.Read
	tree        = paneltest.Tree
)

func TestMain(m *testing.M) { fakes.Main(m) }

func testServer(t *testing.T) (*server.Manager, *server.Server) {
	t.Helper()
	m, err := server.NewManager(t.TempDir())
	must(t, err)
	must(t, m.Load())
	s := paneltest.Open(t, m)
	t.Cleanup(func() { m.StopAll(time.Now().Add(5 * time.Second)) })
	return m, s
}

func names(t *testing.T, s *server.Server, p string) []string {
	t.Helper()
	got, err := List(s, p)
	must(t, err)
	out := []string{}
	for _, e := range got.Entries {
		out = append(out, e.Kind+" "+e.Name)
	}
	return out
}

func trash(t *testing.T, m *server.Manager) (out []string) {
	t.Helper()
	entries, _ := os.ReadDir(filepath.Join(m.DataDir, "trash"))
	for _, e := range entries {
		out = append(out, e.Name())
	}
	return out
}

func upload(m *server.Manager, s *server.Server, p, body string, replace bool) error {
	_, err := Upload(m, s, p, replace, strings.NewReader(body))
	return err
}

func TestFiles(t *testing.T) {
	m, s := testServer(t)
	write(t, s, "config/b.yml", "b: 1\r\n")
	write(t, s, "Another.txt", "x")
	if got := names(t, s, ""); !slices.Equal(got, []string{"folder config", "file Another.txt", "file server.properties"}) {
		t.Fatal(got)
	}

	// Read, change, and refuse a change to what was not read.
	got, err := Read(s, "config/b.yml")
	must(t, err)
	if got.Text != "b: 1\r\n" {
		t.Fatalf("%q", got.Text)
	}
	saved, err := Save(m, s, "config/b.yml", "b: 2\n", got.Version)
	must(t, err)
	if _, err := Save(m, s, "config/b.yml", "b: 3\n", got.Version); err == nil {
		t.Error("wrote over a change")
	}
	if _, err := Save(m, s, "config/b.yml", "b: 3\n", ""); err == nil {
		t.Error("a new file replaced one")
	}
	_, err = Save(m, s, "config/b.yml", "b: 4\n", saved.Version)
	must(t, err)
	_, err = Save(m, s, "config/new.yml", "new", "")
	must(t, err)
	if read(t, s, "config/b.yml") != "b: 4\n" || read(t, s, "config/new.yml") != "new" {
		t.Error(tree(t, s.FilesDir()))
	}
	if info, err := os.Stat(filepath.Join(s.FilesDir(), "config/b.yml")); runtime.GOOS != "windows" && (err != nil || info.Mode().Perm() != 0o600) {
		t.Errorf("who may read it changed: %v %v", info.Mode(), err)
	}

	must(t, MakeFolder(m, s, "maps"))
	if MakeFolder(m, s, "maps") == nil {
		t.Error("made a folder twice")
	}
	must(t, upload(m, s, "maps/ünï code.bin", "\x00\x01", false))
	if upload(m, s, "maps/ünï code.bin", "2", false) == nil {
		t.Error("replaced without being told to")
	}
	must(t, upload(m, s, "maps/ünï code.bin", "2\x00", true))
	if _, err := Read(s, "maps/ünï code.bin"); err == nil {
		t.Error("opened a file that is not text")
	}
	must(t, Move(m, s, "maps/ünï code.bin", "config/moved.bin"))
	if Move(m, s, "config/moved.bin", "config/b.yml") == nil || Move(m, s, "config", "config/inside") == nil ||
		Move(m, s, "config", "config") == nil || Move(m, s, "", "x") == nil {
		t.Error("moved onto something")
	}
	must(t, Move(m, s, "Another.txt", "another.txt"))
	must(t, Delete(m, s, "config"))
	if got := names(t, s, ""); !slices.Equal(got, []string{"folder maps", "file another.txt", "file server.properties"}) {
		t.Fatal(got)
	}
	if got := trash(t, m); len(got) != 2 || !strings.HasSuffix(got[0], "abc-ünï code.bin") || !strings.HasSuffix(got[1], "abc-config") {
		t.Errorf("trash: %v", got)
	}
	must(t, os.MkdirAll(filepath.Join(s.FilesDir(), "many"), 0o755))
	for range maxEntries + 1 {
		f, err := os.CreateTemp(filepath.Join(s.FilesDir(), "many"), "f")
		must(t, err)
		f.Close()
	}
	if got, err := List(s, "many"); err != nil || len(got.Entries) != maxEntries || !got.More {
		t.Errorf("%d listed, %v", len(got.Entries), err)
	}
	paneltest.NoLeftovers(t, s)
}

// Everything that takes a path, tried with paths that lead elsewhere.
func TestNothingLeavesTheFolder(t *testing.T) {
	m, s := testServer(t)
	write(t, s, "a/file.txt", "inside")
	write(t, s, "b.txt", "b")
	secret := filepath.Join(m.DataDir, "secret.txt")
	must(t, os.WriteFile(secret, []byte("secret"), 0o600))
	outside := filepath.Join(m.DataDir, "outside")
	must(t, os.Mkdir(outside, 0o755))
	must(t, os.WriteFile(filepath.Join(outside, "file.txt"), []byte("secret"), 0o600))
	bad := []string{"..", "../panel.json", "a/../../panel.json", "/etc/passwd", secret, `..\panel.json`, `a\..\..\panel.json`,
		"a//file.txt", "a/", "./b.txt", ".", "a/./file.txt", "b.txt/x", "b.txt:stream", "b.txt.", "b.txt ", "\x00", "a/file.txt\x00", "C:/x", "C:x", "//host/share/x"}
	linked := os.Symlink(outside, filepath.Join(s.FilesDir(), "folderlink")) == nil
	if linked {
		must(t, os.Symlink(secret, filepath.Join(s.FilesDir(), "filelink")))
		must(t, os.Symlink("a", filepath.Join(s.FilesDir(), "insidelink")))
		must(t, os.Symlink(filepath.Join(m.DataDir, "none"), filepath.Join(s.FilesDir(), "deadlink")))
		bad = append(bad, "folderlink/file.txt", "folderlink/new.txt", "filelink", "filelink/x", "insidelink/file.txt", "deadlink")
	}
	before := tree(t, m.DataDir)
	for _, p := range bad {
		if _, err := Read(s, p); err == nil {
			t.Errorf("read %q", p)
		}
		if _, err := List(s, p); err == nil {
			t.Errorf("listed %q", p)
		}
		for _, version := range []string{"", versionOf([]byte("secret")), versionOf([]byte("b"))} {
			if _, err := Save(m, s, p, "changed", version); err == nil {
				t.Errorf("saved %q", p)
			}
		}
		if upload(m, s, p, "changed", false) == nil || upload(m, s, p, "changed", true) == nil {
			t.Errorf("uploaded to %q", p)
		}
		if MakeFolder(m, s, p) == nil {
			t.Errorf("made %q", p)
		}
		if Move(m, s, "b.txt", p) == nil {
			t.Errorf("moved to %q", p)
		}
		if !strings.HasSuffix(p, "link") {
			if Move(m, s, p, "taken.txt") == nil {
				t.Errorf("moved from %q", p)
			}
			if Delete(m, s, p) == nil {
				t.Errorf("deleted %q", p)
			}
		}
	}
	if Delete(m, s, "") == nil {
		t.Error("deleted the server's folder")
	}
	after := tree(t, m.DataDir)
	if len(before) != len(after) {
		t.Errorf("%v became %v", before, after)
	}
	for name, was := range before {
		if after[name] != was {
			t.Errorf("changed %s", name)
		}
	}
	for _, name := range []string{"con", "NUL.txt", "a:b", "a?", "x.", "x ", " x", strings.Repeat("n", 300), "tab\t"} {
		if upload(m, s, name, "x", false) == nil || Move(m, s, "b.txt", name) == nil {
			t.Errorf("accepted the name %q", name)
		}
	}
	if !linked {
		return
	}
	if got := names(t, s, ""); !slices.Contains(got, "link folderlink") || !slices.Contains(got, "link filelink") {
		t.Error(got)
	}
	// Even a link made after the place was checked.
	if putIn(s, filepath.Join(s.FilesDir(), "b.txt"), "folderlink/b.txt") == nil {
		t.Error("moved a file out through a link")
	}
	// A link can be deleted: it goes, and what it leads to stays.
	must(t, Delete(m, s, "folderlink"))
	must(t, Delete(m, s, "filelink"))
	if b, err := os.ReadFile(filepath.Join(outside, "file.txt")); err != nil || string(b) != "secret" {
		t.Error("deleting a link reached through it")
	}
	if b, err := os.ReadFile(secret); err != nil || string(b) != "secret" {
		t.Error("deleting a link reached through it")
	}
}

func TestARunningServersFiles(t *testing.T) {
	m, s := testServer(t)
	write(t, s, "plugins/a.jar", "jar")
	write(t, s, "plugins/a/config.yml", "a: 1")
	write(t, s, "world/level.dat", "level")
	write(t, s, "ops.json", "[]")
	write(t, s, "plugins/a/players.mv.db", "db")
	write(t, s, "plugins/a/worlds/lobby/region/r.mca", "chunks")
	write(t, s, "plugins/a/worlds/lobby/session.lock", "")
	s.Inside(func(i server.Inside) { *i.State = server.StateRunning })
	version := func(text string) string { return versionOf([]byte(text)) }
	for p, was := range map[string]string{"ops.json": "[]", "plugins/a.jar": "jar", "world/level.dat": "level",
		"plugins/a/players.mv.db": "db", "plugins/a/worlds/lobby/region/r.mca": "chunks"} {
		if _, err := Save(m, s, p, "x", version(was)); err == nil {
			t.Errorf("changed %s", p)
		}
		if upload(m, s, p, "x", true) == nil {
			t.Errorf("replaced %s", p)
		}
	}
	// Minecraft keeps to the world it started with.
	must(t, s.SetProperties([]platform.Property{{Key: "level-name", Value: "other"}}))
	if upload(m, s, "world/region/r.mca", "x", false) == nil || upload(m, s, "world/level.dat", "x", true) == nil {
		t.Error("changed the world it started with")
	}
	must(t, s.SetProperties([]platform.Property{{Key: "level-name", Value: "world"}}))
	for _, p := range []string{"world/new", "WORLD_nether", "world_the_end", "Whitelist.json"} {
		if upload(m, s, p, "x", false) == nil || MakeFolder(m, s, p) == nil {
			t.Errorf("added %s", p)
		}
	}
	if Delete(m, s, "plugins/a/config.yml") == nil || Move(m, s, "plugins/a", "plugins/b") == nil {
		t.Error("moved a running server's files")
	}
	if _, err := Read(s, "server.properties"); err == nil {
		t.Error("showed the settings, with the secret in them")
	}
	_, err := Save(m, s, "plugins/a/config.yml", "a: 2", version("a: 1"))
	must(t, err)
	must(t, upload(m, s, "plugins/b.jar", "new", false))
	s.Inside(func(i server.Inside) { *i.State = server.StateStopped })

	// After a panel that was killed, the secret can still be there.
	paneltest.Change(t, s, func(c *server.Config) {
		c.ManagementBefore = []platform.Property{{Key: "management-server-secret", Value: ""}}
	})
	if _, err := Read(s, "server.properties"); err == nil {
		t.Error("showed the settings that were left behind")
	}
	paneltest.Change(t, s, func(c *server.Config) { c.ManagementBefore = nil })
	got, err := Read(s, "server.properties")
	must(t, err)
	_, err = Save(m, s, "server.properties", strings.Replace(got.Text, "45871", "45872", 1), got.Version)
	must(t, err)
	if s.View().Port != 45872 {
		t.Error("the port shown is the old one")
	}
	paneltest.NoLeftovers(t, s)
}

func TestFileRoutes(t *testing.T) {
	m, s := testServer(t)
	a := webapi.New(paneltest.Accounts(t, m.DataDir), auth.Access{}, fstest.MapFS{})
	Routes(a, m)
	p := paneltest.Panel{API: a}
	admin, operator, viewer := paneltest.SignedIn(t, p)
	write(t, s, "page é; x.html", "<script>alert(1)</script>")
	at := "/api/servers/abc/files"
	q := "?path=" + url.QueryEscape("page é; x.html")
	for _, c := range []*http.Cookie{operator, viewer} {
		for _, path := range []string{at, at + "/text" + q, at + "/download" + q} {
			paneltest.Want(t, p.Do("GET", path, "", c), 403)
		}
	}
	w := p.Do("GET", at+"/download"+q, "", admin)
	paneltest.Want(t, w, 200)
	h := w.Header()
	if h.Get("Content-Type") != "application/octet-stream" || !strings.HasPrefix(h.Get("Content-Disposition"), "attachment") ||
		h.Get("X-Content-Type-Options") != "nosniff" || strings.ContainsAny(h.Get("Content-Disposition"), "\r\n") {
		t.Errorf("%v", h)
	}
	paneltest.Want(t, p.Do("GET", at+"/text"+q, "", admin), 200)
	paneltest.Want(t, p.Do("GET", at+"/text?path=nope", "", admin), 404)
	paneltest.Want(t, p.Do("GET", at+"/download?path=../panel.json", "", admin), 404)
	paneltest.Want(t, p.Do("GET", "/api/servers/nope/files/download?path=x", "", admin), 404)
	// Text that JSON makes longer still fits.
	body, err := json.Marshal(map[string]string{"path": "big.txt", "text": strings.Repeat("\x01", maxText)})
	must(t, err)
	paneltest.Want(t, p.Do("PUT", at+"/text", string(body), admin), 200)
	body, err = json.Marshal(map[string]string{"path": "bigger.txt", "text": strings.Repeat("x", maxText+1)})
	must(t, err)
	paneltest.Want(t, p.Do("PUT", at+"/text", string(body), admin), 413)
	paneltest.Want(t, p.Do("POST", at+"/upload?path=up.txt", "hello", admin), 204)
	paneltest.Want(t, p.Do("POST", at+"/folder", `{"path":"dir"}`, admin), 204)
	paneltest.Want(t, p.Do("PATCH", at, `{"from":"up.txt","to":"dir/up.txt"}`, admin), 204)
	paneltest.Want(t, p.Do("DELETE", at+"?path=dir/up.txt", "", admin), 204)
	if got := names(t, s, "dir"); len(got) != 0 {
		t.Error(got)
	}
	log, err := os.ReadFile(filepath.Join(m.DataDir, "panel", "audit.log"))
	must(t, err)
	for _, route := range []string{downloadRoute, readRoute} {
		if n := strings.Count(string(log), `"`+route+`"`); n != 1 {
			t.Errorf("%s recorded %d times", route, n)
		}
	}
}
