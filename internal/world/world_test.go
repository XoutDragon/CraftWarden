package world

import (
	"archive/zip"
	"bytes"
	"compress/gzip"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"craftwarden/internal/auth"
	"craftwarden/internal/catalog"
	"craftwarden/internal/fakes"
	"craftwarden/internal/paneltest"
	"craftwarden/internal/platform"
	"craftwarden/internal/server"
	"craftwarden/internal/webapi"
)

var (
	must              = fakes.Must
	write, read, tree = paneltest.Write, paneltest.Read, paneltest.Tree
	change            = paneltest.Change
)

type zipEntry = fakes.Entry

func TestMain(m *testing.M) { fakes.Main(m) }

type app struct {
	*server.Manager
	worlds *Uploads
}

func testServer(t *testing.T) (*app, *server.Server) {
	t.Helper()
	m, err := server.NewManager(t.TempDir())
	must(t, err)
	must(t, m.Load())
	s := paneltest.Open(t, m)
	t.Cleanup(func() { m.StopAll(time.Now().Add(5 * time.Second)) })
	return &app{m, New(m)}, s
}

func TestUploadedWorldsAreNotTrusted(t *testing.T) {
	m, _ := testServer(t)
	level := string(fakes.LevelDat("1.21.8"))
	nothingLeft := func(name string) {
		t.Helper()
		if left, _ := filepath.Glob(filepath.Join(m.UploadsDir(), "*")); len(left) != 0 {
			t.Errorf("%s left %v", name, left)
		}
	}
	for name, entries := range map[string][]zipEntry{
		"a path outside":   {{Name: "level.dat", Content: level}, {Name: "../escaped", Content: "x"}},
		"an absolute path": {{Name: "level.dat", Content: level}, {Name: "/etc/escaped", Content: "x"}},
		"a drive":          {{Name: "level.dat", Content: level}, {Name: `C:\escaped`, Content: "x"}},
		"a link":           {{Name: "level.dat", Content: level}, {Name: "region", Content: "/etc", Mode: fs.ModeSymlink | 0o777}},
		"a file twice":     {{Name: "level.dat", Content: level}, {Name: "level.dat", Content: level}},
		"no world":         {{Name: "readme.txt", Content: "x"}},
		"a damaged world":  {{Name: "level.dat", Content: "not nbt"}},
	} {
		if _, err := m.worlds.ReceiveZip(bytes.NewReader(fakes.ZipOf(t, entries...))); err == nil {
			t.Errorf("accepted %s", name)
		}
		nothingLeft(name)
	}
	was := m.worlds.Limits
	m.worlds.Limits.Unpacked = 1000
	bomb := fakes.ZipOf(t, zipEntry{Name: "level.dat", Content: level}, zipEntry{Name: "region/r.0.0.mca", Content: strings.Repeat("0", 1<<20)})
	if _, err := m.worlds.ReceiveZip(bytes.NewReader(bomb)); err == nil {
		t.Error("accepted more than the limit")
	}
	nothingLeft("a large world")
	m.worlds.Limits = was
	m.worlds.Limits.Files = 2
	many := fakes.ZipOf(t, zipEntry{Name: "level.dat", Content: level}, zipEntry{Name: "a", Content: "x"}, zipEntry{Name: "b", Content: "x"})
	if _, err := m.worlds.ReceiveZip(bytes.NewReader(many)); err == nil {
		t.Error("accepted too many files")
	}
	nothingLeft("many files")
	folders := fakes.ZipOf(t, zipEntry{Name: "level.dat", Content: level}, zipEntry{Name: "a/b/c", Content: "x"})
	if _, err := m.worlds.ReceiveZip(bytes.NewReader(folders)); err == nil {
		t.Error("accepted too many folders")
	}
	nothingLeft("many folders")
	m.worlds.Limits = was

	got, err := m.worlds.ReceiveZip(bytes.NewReader(fakes.ZipOf(t,
		zipEntry{Name: "save/level.dat", Content: level}, zipEntry{Name: "save/datapacks/extra/pack.mcmeta", Content: "{}"})))
	must(t, err)
	if len(got.Worlds) != 1 || got.Worlds[0].Path != "save" || got.Worlds[0].Name != "My Island" ||
		got.Worlds[0].Version != "1.21.8" || !slices.Equal(got.Worlds[0].DataPacks, []string{"extra"}) {
		t.Fatalf("%+v", got.Worlds)
	}
	// Colours and other alphabets in the name of its folder, which are common.
	for _, name := range []string{"§aOne §rBlock", "世界", "ſerver", "WORLD~1"} {
		got, err := m.worlds.ReceiveZip(bytes.NewReader(fakes.ZipOf(t, zipEntry{Name: name + "/level.dat", Content: level})))
		must(t, err)
		if len(got.Worlds) != 1 || got.Worlds[0].Path != name {
			t.Errorf("%q: %+v", name, got.Worlds)
		}
		m.worlds.Drop(got.UploadID)
	}
	if got := shown("§9One§r Block§"); got != "One Block" {
		t.Errorf("%q", got)
	}
	// As Windows wrote a § before names were in UTF-8.
	var old bytes.Buffer
	zw := zip.NewWriter(&old)
	// The folder's own letters happen to be UTF-8, and those of the packs in it
	// are not, and are as many.
	folder := "\x15aOne \xc3\xa9/"
	for _, name := range []string{"level.dat", "datapacks/\x82\xa0.zip", "datapacks/\x82\xa2.zip"} {
		w, err := zw.CreateHeader(&zip.FileHeader{Name: folder + name, NonUTF8: true})
		must(t, err)
		_, err = w.Write([]byte(level))
		must(t, err)
	}
	must(t, zw.Close())
	got, err = m.worlds.ReceiveZip(&old)
	must(t, err)
	if len(got.Worlds) != 1 || got.Worlds[0].Path != "_15aOne _c3_a9" || !slices.Equal(got.Worlds[0].DataPacks, []string{"_82_a0.zip", "_82_a2.zip"}) {
		t.Errorf("%+v", got)
	}
	if err := fits("26.4", "1.21.8", "the server"); err == nil {
		t.Error("accepted a newer world")
	}
	if err := fits("1.20.1", "1.21.8", "the server"); err != nil {
		t.Error(err)
	}

	// Reading a level.dat takes little memory, whatever is in it.
	large := fakes.LevelWith("1.20.1", 500_000)
	var a, b runtime.MemStats
	runtime.ReadMemStats(&a)
	l, err := readLevel(bytes.NewReader(large))
	must(t, err)
	runtime.ReadMemStats(&b)
	if l.name != "My Island" || l.version != "1.20.1" || l.alone {
		t.Errorf("%+v", l)
	}
	if used := (b.TotalAlloc - a.TotalAlloc) >> 20; used > 40 {
		t.Errorf("used %d MB", used)
	}
	if _, err := readLevel(bytes.NewReader(large[:len(large)-10])); err == nil {
		t.Error("read a level.dat that is cut off")
	}

	// NBT nested without end is refused, not followed.
	deep := []byte{10, 0, 0}
	for range 100000 {
		deep = append(deep, 10, 0, 0)
	}
	var packed bytes.Buffer
	z := gzip.NewWriter(&packed)
	_, _ = z.Write(deep)
	must(t, z.Close())
	if _, err := readLevel(&packed); err == nil {
		t.Error("read endless nesting")
	}
}

// island is a map as its author zips it, with a Nether beside it.
func island(t *testing.T, m *app, more ...zipEntry) Choice {
	t.Helper()
	got, err := m.worlds.ReceiveZip(bytes.NewReader(fakes.ZipOf(t, append([]zipEntry{
		{Name: "The Map/readme.txt", Content: "hello"},
		{Name: "The Map/save/level.dat", Content: string(fakes.LevelDat("1.20.1"))},
		{Name: "The Map/save/region/r.0.0.mca", Content: "chunks"},
		{Name: "The Map/save/session.lock", Content: "x"},
		{Name: "The Map/save/datapacks/quest/pack.mcmeta", Content: "{}"},
		{Name: "The Map/save/datapacks/skipped/pack.mcmeta", Content: "{}"},
		{Name: "The Map/save/datapacks/bukkit/pack.mcmeta", Content: "{}"},
		{Name: "The Map/save_nether/level.dat", Content: string(fakes.LevelDat("1.20.1"))},
		{Name: "The Map/save_nether/DIM-1/region/r.0.0.mca", Content: "nether"},
	}, more...)...)))
	must(t, err)
	if len(got.Worlds) != 1 || !slices.Contains(got.Worlds[0].DataPacks, "quest") || slices.Contains(got.Worlds[0].DataPacks, "bukkit") {
		t.Fatalf("%+v", got.Worlds)
	}
	return Choice{UploadID: got.UploadID, World: got.Worlds[0].Path, SkipPacks: []string{"skipped"}}
}

func TestImportAWorld(t *testing.T) {
	for _, kind := range []string{platform.KindVanilla, platform.KindPaper} {
		m, s := testServer(t)
		change(t, s, func(c *server.Config) { c.Kind = kind })
		// A datapack uploaded before the first start stays.
		write(t, s, "world/datapacks/mine.zip", "mine")
		v, err := m.worlds.Of(s)
		must(t, err)
		if v.Exists || v.Blocked != "" || v.Folder != "world" {
			t.Fatalf("%+v", v)
		}
		in := island(t, m)
		in.CommandBlocks = true
		must(t, m.worlds.Import(s, in))
		nether := "world/DIM-1/region/r.0.0.mca"
		if kind == platform.KindPaper {
			nether = "world_nether/DIM-1/region/r.0.0.mca"
		}
		if read(t, s, "world/region/r.0.0.mca") != "chunks" || read(t, s, nether) != "nether" ||
			read(t, s, "world/datapacks/mine.zip") != "mine" || read(t, s, "world/datapacks/quest/pack.mcmeta") != "{}" ||
			read(t, s, "world/datapacks/skipped/pack.mcmeta") != "" || read(t, s, "world/datapacks/bukkit/pack.mcmeta") != "" ||
			read(t, s, "world/session.lock") != "" {
			t.Fatalf("%s: %v", kind, tree(t, s.FilesDir()))
		}
		if paneltest.PropOf(t, s, "enable-command-block") != "true" {
			t.Error("command blocks are off")
		}
		if left, _ := filepath.Glob(filepath.Join(m.UploadsDir(), "*")); len(left) != 0 {
			t.Errorf("left %v", left)
		}
		v, err = m.worlds.Of(s)
		must(t, err)
		if !v.Exists || v.Name != "My Island" || v.Version != "1.20.1" || v.Blocked == "" {
			t.Fatalf("%+v", v)
		}
		// Never over a world that is there.
		before := tree(t, s.FilesDir())
		if err := m.worlds.Import(s, island(t, m)); err == nil {
			t.Fatal("replaced a world")
		}
		if after := tree(t, s.FilesDir()); len(after) != len(before) {
			t.Fatalf("changed something: %v", after)
		}
	}
}

func TestImportRefused(t *testing.T) {
	m, s := testServer(t)
	// refused asks, checks that nothing changed, and that the same upload still
	// works for the next.
	in := island(t, m)
	refused := func(why string, in Choice) {
		t.Helper()
		before := tree(t, s.FilesDir())
		if err := m.worlds.Import(s, in); err == nil {
			t.Fatalf("imported: %s", why)
		}
		after := tree(t, s.FilesDir())
		if len(before) != len(after) {
			t.Fatalf("%s: %v became %v", why, before, after)
		}
		for name, was := range before {
			if after[name] != was {
				t.Errorf("%s: changed %s", why, name)
			}
		}
	}
	set := func(state string) { s.Inside(func(i server.Inside) { *i.State = state }) }
	for _, state := range []string{server.StateRunning, server.StateStarting, server.StateFailed, server.StateInstalling} {
		set(state)
		refused(state, in)
	}
	set(server.StateStopped)
	change(t, s, func(c *server.Config) { c.Version = "1.19" })
	refused("a newer world", in)
	change(t, s, func(c *server.Config) { c.Kind = platform.KindBedrock })
	refused("Bedrock", in)
	change(t, s, func(c *server.Config) { c.Kind, c.Version = platform.KindVanilla, "1.21" })
	for _, w := range []string{"", "The Map", "../..", "The Map/save/region"} {
		refused("another folder", Choice{UploadID: in.UploadID, World: w})
	}
	for _, p := range []string{"..", ".", "", "a/b", "../../save"} {
		refused("a datapack elsewhere", Choice{UploadID: in.UploadID, World: in.World, SkipPacks: []string{p}})
	}

	// A Minecraft that can't keep them off, unless they are allowed.
	change(t, s, func(c *server.Config) { c.Version = "1.21.9" })
	refused("command blocks that nothing stops", in)
	change(t, s, func(c *server.Config) { c.Version = "1.21" })

	// The same datapack on both sides, found after others were moved.
	write(t, s, "world/datapacks/a.zip", "a")
	write(t, s, "world/datapacks/quest", "other")
	refused("a datapack twice", in)
	must(t, os.RemoveAll(filepath.Join(s.FilesDir(), "world")))

	for _, name := range []string{"world/playerdata/x.dat", "world_nether/level.dat", "world_the_end/x", "world/datapacks.txt"} {
		write(t, s, name, "x")
		refused(name, in)
		must(t, os.RemoveAll(filepath.Join(s.FilesDir(), strings.Split(name, "/")[0])))
	}

	// A world kept elsewhere, or behind a link.
	write(t, s, "server.properties", "level-name=../../elsewhere\n")
	refused("outside", in)
	write(t, s, "server.properties", "level-name=\n")
	refused("no folder", in)
	outside := t.TempDir()
	if os.Symlink(outside, filepath.Join(s.FilesDir(), "linked")) == nil {
		write(t, s, "server.properties", "level-name=linked/world\n")
		refused("a link", in)
		must(t, os.Symlink(outside, filepath.Join(s.FilesDir(), "direct")))
		write(t, s, "server.properties", "level-name=direct\n")
		refused("a link itself", in)
		if left, _ := os.ReadDir(outside); len(left) != 0 {
			t.Errorf("wrote %v", left)
		}
	}

	// Through all of that the upload stayed whole.
	write(t, s, "server.properties", "level-name=maps/one\n")
	must(t, m.worlds.Import(s, in))
	if read(t, s, "maps/one/region/r.0.0.mca") != "chunks" {
		t.Error(tree(t, s.FilesDir()))
	}
}

func TestCommandBlocks(t *testing.T) {
	for _, c := range []struct {
		version, was string
		allow        bool
		want         string
	}{
		{"1.21.8", "true", false, "false"},
		{"1.21.8", "", false, "false"},
		{"1.21.8", "false", true, "true"},
		{"1.21.9", "", true, ""}, // where the setting means nothing
	} {
		m, s := testServer(t)
		change(t, s, func(cfg *server.Config) { cfg.Version = c.version })
		if c.was != "" {
			must(t, s.SetProperties([]platform.Property{{Key: commandBlocks, Value: c.was}}))
		}
		v, err := m.worlds.Of(s)
		must(t, err)
		if v.CanStopCommandBlocks != (c.version == "1.21.8") {
			t.Errorf("%+v: %v", c, v.CanStopCommandBlocks)
		}
		in := island(t, m)
		in.CommandBlocks = c.allow
		must(t, m.worlds.Import(s, in))
		if got := paneltest.PropOf(t, s, commandBlocks); got != c.want {
			t.Errorf("%+v: %q", c, got)
		}
	}
}

// A datapack left out of a try that fails is there for the next.
func TestLeftOutPacksComeBack(t *testing.T) {
	m, s := testServer(t)
	in := island(t, m)
	// In the way of the import's last move, which is found only then.
	write(t, s, "../"+staging+"/x", "x")
	if m.worlds.Import(s, in) == nil {
		t.Fatal("imported")
	}
	must(t, os.RemoveAll(filepath.Join(s.Dir, staging)))
	in.SkipPacks = nil
	must(t, m.worlds.Import(s, in))
	if read(t, s, "world/datapacks/skipped/pack.mcmeta") != "{}" || read(t, s, "world/datapacks/bukkit/pack.mcmeta") != "" {
		t.Error(tree(t, s.FilesDir()))
	}
}

// CraftWarden stops at each step of an import in turn, and starts again.
func TestInterruptedImport(t *testing.T) {
	mine := []string{"world/datapacks/a.zip", "world/datapacks/b.zip"}
	move := func(t *testing.T, s *server.Server, from, to string) {
		t.Helper()
		to = filepath.Join(s.Dir, to)
		must(t, os.MkdirAll(filepath.Dir(to), 0o755))
		must(t, os.Rename(filepath.Join(s.Dir, from), to))
	}
	steps := []func(t *testing.T, s *server.Server){
		func(t *testing.T, s *server.Server) {},
		func(t *testing.T, s *server.Server) {
			move(t, s, "files/world/datapacks/a.zip", "importing/world/datapacks/a.zip")
		},
		func(t *testing.T, s *server.Server) {
			move(t, s, "files/world/datapacks/b.zip", "importing/world/datapacks/b.zip")
		},
		func(t *testing.T, s *server.Server) { move(t, s, "files/world", "importing/before-1") },
		func(t *testing.T, s *server.Server) { move(t, s, "importing/world", "files/world") },
		func(t *testing.T, s *server.Server) { move(t, s, "importing/world_nether", "files/world_nether") },
	}
	begin := func(t *testing.T, done int) (*app, *server.Server) {
		m, s := testServer(t)
		for _, p := range mine {
			write(t, s, p, "mine")
		}
		write(t, s, "../importing/world/level.dat", string(fakes.LevelDat("1.20.1")))
		write(t, s, "../importing/world/datapacks/quest", "quest")
		write(t, s, "../importing/world_nether/level.dat", "nether")
		write(t, s, "../importing/left-out/0", "x")
		for _, step := range steps[:done+1] {
			step(t, s)
		}
		return m, s
	}
	for done := range steps {
		m, s := begin(t, done)
		must(t, m.worlds.Recover(s))
		for _, p := range append(slices.Clone(mine), "world/level.dat", "world/datapacks/quest", "world_nether/level.dat") {
			if read(t, s, p) == "" {
				t.Errorf("after step %d %s is missing", done, p)
			}
		}
		if there, _ := exists(filepath.Join(s.Dir, staging)); there {
			t.Errorf("after step %d something is left", done)
		}
		must(t, m.worlds.Recover(s)) // nothing to do
	}

	// Another world was made meanwhile: it stays, and nothing is thrown away.
	m, s := begin(t, 1)
	write(t, s, "world/level.dat", "played on")
	must(t, m.worlds.Recover(s))
	kept, _ := filepath.Glob(filepath.Join(m.DataDir, "trash", "*-abc-import", "world", "datapacks", "a.zip"))
	if read(t, s, "world/level.dat") != "played on" || read(t, s, mine[1]) != "mine" || len(kept) != 1 {
		t.Error(tree(t, m.DataDir))
	}
	if !strings.Contains(s.View().Message, "data/trash/") {
		t.Error(s.View().Message)
	}

	// What can't be finished stops the server from starting until it can.
	m, s = begin(t, 0)
	files := s.FilesDir()
	must(t, os.Rename(files, files+"-gone"))
	if m.worlds.Recover(s) == nil || !strings.Contains(s.Look().Stuck, "importing a map") {
		t.Errorf("%q", s.Look().Stuck)
	}
	must(t, os.Rename(files+"-gone", files))
	must(t, m.worlds.Recover(s))
	if s.Look().Stuck != "" || read(t, s, "world/datapacks/quest") != "quest" {
		t.Error(s.Look().Stuck)
	}
}

func TestWorldsFromCurseForge(t *testing.T) {
	m, s := testServer(t)
	if _, err := m.worlds.Search(t.Context(), "", "", 0); err == nil {
		t.Error("searched without a key")
	}
	if _, err := m.worlds.Fetch(t.Context(), "1", s); err == nil {
		t.Error("fetched without a key")
	}
	f := fakes.KeyedCurseForge(t, m.Installer)
	zipped := func(version string) []byte {
		return fakes.ZipOf(t, zipEntry{Name: "save/level.dat", Content: string(fakes.LevelDat(version))})
	}
	f.Mod(1, catalog.CurseWorlds, "Island")
	f.Mod(2, catalog.CurseMods, "Amod")
	put := func(id int64, name string, versions ...string) *catalog.CurseFile {
		v := "1.20.1"
		if len(versions) > 0 {
			v = versions[0]
		}
		file := f.Put(1, id, name, zipped(v))
		file.GameVersions = versions
		return file
	}
	got, err := m.worlds.Search(t.Context(), "island", "1.21", 0)
	must(t, err)
	if len(got.Hits) != 1 || got.Hits[0].Name != "Island" || got.Hits[0].ProjectID != "1" || got.Hits[0].ByHand ||
		!strings.HasPrefix(got.Hits[0].Page, "https://www.curseforge.com/") {
		t.Fatalf("%+v", got)
	}
	if _, err := m.worlds.Search(t.Context(), strings.Repeat("a", 101), "", 0); err == nil {
		t.Error("searched for something long")
	}
	if _, err := m.worlds.Search(t.Context(), "", "1.21&classId=6", 0); err == nil {
		t.Error("took anything as a version")
	}

	refused := func(why, id string) {
		t.Helper()
		if _, err := m.worlds.Fetch(t.Context(), id, s); err == nil {
			t.Errorf("fetched %s", why)
		}
		if left, _ := os.ReadDir(m.UploadsDir()); len(left) != 0 {
			t.Errorf("%s left %v", why, left)
		}
	}
	put(10, "World.rar", "1.20.1")
	refused("something that is not a .zip", "1")
	put(11, "World.zip", "1.21.4", "26.1")
	refused("a world for a newer Minecraft", "1")
	refused("a mod", "2")
	refused("nothing", "3")
	refused("a path", "1/files")

	// The closest version that isn't newer, and of those the latest.
	put(12, "World.zip")
	put(13, "World.zip", "1.19.4", "1.20.1")
	put(15, "World.zip", "1.20.1", "26.1")
	put(14, "World.zip", "1.20.1")
	put(16, "World.zip", "1.16.5")
	files, err := m.Installer.Curse.ProjectFiles(t.Context(), "1", "", 0)
	must(t, err)
	best, err := pick(files, "1.21")
	must(t, err)
	if best.ID != 15 {
		t.Errorf("picked %d", best.ID)
	}
	if best, err = pick(files, "1.10"); err != nil || best.ID != 12 {
		t.Errorf("picked %d, %v", best.ID, err)
	}
	up, err := m.worlds.Fetch(t.Context(), "1", s)
	must(t, err)
	must(t, m.worlds.Import(s, Choice{UploadID: up.UploadID, World: up.Worlds[0].Path}))
	if v, err := m.worlds.Of(s); err != nil || v.Name != "My Island" {
		t.Errorf("%+v %v", v, err)
	}

	// What arrives is checked, and is not larger than was said.
	f.Bodies["/15"] = zipped("1.8")
	refused("another file than CurseForge described", "1")
	f.Bodies["/15"] = append(zipped("1.20.1"), 0)
	refused("a larger file", "1")
	was := m.worlds.Limits
	m.worlds.Limits.Packed = 10
	refused("a file over the limit", "1")
	m.worlds.Limits = was
	put(15, "World.zip", "1.20.1").URL = f.Elsewhere + "/15"
	refused("a file from elsewhere", "1")
	f.Block(15)
	refused("a file that can't be had", "1")
	put(15, "World.zip", "1.20.1")
	no := false
	f.Mod(1, catalog.CurseWorlds, "Island").Distribution = &no
	refused("against its author's wish", "1")
	if got, err = m.worlds.Search(t.Context(), "", "", 0); err != nil || !got.Hits[0].ByHand {
		t.Errorf("%+v %v", got, err)
	}
	change(t, s, func(c *server.Config) { c.Kind = platform.KindBedrock })
	refused("a Java world for Bedrock", "1")
}

func TestWorldRoutes(t *testing.T) {
	m, _ := testServer(t)
	a := webapi.New(paneltest.Accounts(t, m.DataDir), auth.Access{}, fstest.MapFS{})
	Routes(a, m.worlds)
	p := paneltest.Panel{API: a}
	admin, operator, viewer := paneltest.SignedIn(t, p)
	paneltest.Want(t, p.Do("GET", "/api/servers/abc/world", "", viewer), 200)
	paneltest.Want(t, p.Do("GET", "/api/worlds/search?q=a", "", operator), 403)
	paneltest.Want(t, p.Do("GET", "/api/worlds/search?offset=-1", "", admin), 400)
	paneltest.Want(t, p.Do("GET", "/api/worlds/search?q=a", "", admin), 409)
	paneltest.Want(t, p.Do("POST", "/api/servers/abc/world/fetch", `{"projectId":"1"}`, operator), 403)
	in := island(t, m)
	body := `{"uploadId":"` + in.UploadID + `","world":"` + in.World + `"}`
	paneltest.Want(t, p.Do("POST", "/api/servers/abc/world", body, operator), 403)
	paneltest.Want(t, p.Do("POST", "/api/servers/nope/world", body, admin), 404)
	paneltest.Want(t, p.Do("POST", "/api/servers/abc/world", body, admin), 204)
	paneltest.Want(t, p.Do("POST", "/api/servers/abc/world", body, admin), 404)
}
