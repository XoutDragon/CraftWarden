package update

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"craftwarden/internal/catalog"
	"craftwarden/internal/fakes"
	"craftwarden/internal/platform"
	"craftwarden/internal/server"
)

func packBytes(t *testing.T, files ...string) string {
	t.Helper()
	b, err := io.ReadAll(fakes.Datapack(t, append([]string{"pack.mcmeta"}, files...)...))
	must(t, err)
	return string(b)
}

// publishPack adds a datapack's version for one Minecraft version, and is its file.
func publishPack(t *testing.T, mr *fakes.ModSite, project, number, game string) string {
	t.Helper()
	body := packBytes(t, "data/"+project+number)
	mr.AddDatapack(project, number, project+"-"+number+".zip", []byte(body)).GameVersions = []string{game}
	return body
}

func TestUpdateDatapacks(t *testing.T) {
	_, s, mr := updatable(t, "a")
	write(t, s, "world/datapacks/trees-1.zip", publishPack(t, mr, "trees", "1", "1.21"))
	trees := publishPack(t, mr, "trees", "2", "26.4")
	old := publishPack(t, mr, "old", "1", "1.21")
	write(t, s, "world/datapacks/old-1.zip", old)
	write(t, s, "world/datapacks/hand.zip", packBytes(t, "data/hand"))
	write(t, s, "world/datapacks/folder/pack.mcmeta", "{}")
	off := publishPack(t, mr, "off", "1", "1.21")
	write(t, s, "world/datapacks.disabled/off-1.zip", off)
	publishPack(t, mr, "off", "2", "26.4")

	got := check(t, s, "26.4")
	want := "a-1.jar=ready datapacks/folder=missing datapacks/hand.zip=missing datapacks/old-1.zip=missing datapacks/trees-1.zip=ready"
	if statuses(got) != want {
		t.Fatalf("%s, want %s", statuses(got), want)
	}
	for _, it := range got.Items {
		if it.MayKeep != strings.HasPrefix(it.File, "datapacks/") || it.File == "datapacks/old-1.zip" && it.Unknown {
			t.Errorf("%+v", it)
		}
	}
	if err := updatesOf(s).StartUpdate(got.CheckID, []string{"datapacks/hand.zip"}, []string{"datapacks/folder"}); err == nil {
		t.Fatal("started without a choice for old-1.zip")
	}
	must(t, updatesOf(s).StartUpdate(got.CheckID, []string{"datapacks/hand.zip"}, []string{"datapacks/folder", "datapacks/old-1.zip"}))
	updateDone(t, s)
	if v := s.View(); v.Version != "26.4" || v.Message != "" {
		t.Fatalf("%+v\n%s", v, console(s))
	}
	// The new version keeps the old name: the world lists its datapacks by
	// file, in their order, with those an operator turned off.
	wantPacks(t, modsOf(s), "folder on", "hand.zip off", "off-1.zip off", "old-1.zip on", "trees-1.zip on")
	if read(t, s, "world/datapacks/trees-1.zip") != trees || read(t, s, "world/datapacks/old-1.zip") != old ||
		read(t, s, "world/datapacks.disabled/off-1.zip") != off {
		t.Error("the wrong datapacks were replaced")
	}
	noLeftovers(t, s)
}

func TestDatapacksOnTheSameMinecraft(t *testing.T) {
	_, s, mr := updatable(t)
	newest, err := panelOf(s).Installer.NewestBuild(t.Context(), platform.KindFabric, "1.21")
	must(t, err)
	change(t, s, func(c *server.Config) { c.Build = newest })
	first := publishPack(t, mr, "trees", "1", "1.21")
	write(t, s, "world/datapacks/trees.zip", first)
	write(t, s, "world/datapacks/hand.zip", packBytes(t, "data/hand"))
	write(t, s, "world/datapacks/older.zip", publishPack(t, mr, "older", "1", "1.18.2"))
	options, err := updatesOf(s).UpdateOptions(t.Context())
	must(t, err)
	if options.Content != 0 {
		t.Fatalf("%+v", options)
	}
	second := publishPack(t, mr, "trees", "2", "1.21")
	options, err = updatesOf(s).UpdateOptions(t.Context())
	must(t, err)
	if options.Content != 1 {
		t.Fatalf("%+v", options)
	}
	// What the server runs already is no reason to ask anything.
	got := check(t, s, "1.21")
	if want := "datapacks/hand.zip=unchanged datapacks/older.zip=unchanged datapacks/trees.zip=ready"; statuses(got) != want {
		t.Fatalf("%s, want %s", statuses(got), want)
	}
	// A new version can be left for later.
	must(t, updatesOf(s).StartUpdate(got.CheckID, nil, []string{"datapacks/trees.zip"}))
	updateDone(t, s)
	if read(t, s, "world/datapacks/trees.zip") != first {
		t.Fatal("updated a datapack that was to be kept")
	}
	must(t, updatesOf(s).StartUpdate(check(t, s, "1.21").CheckID, nil, nil))
	updateDone(t, s)
	if read(t, s, "world/datapacks/trees.zip") != second {
		t.Fatalf("not updated: %s", s.View().Message)
	}
}

func TestVanillaServersHaveDatapacksToo(t *testing.T) {
	_, s, mr := updatable(t)
	change(t, s, func(c *server.Config) { c.Kind, c.Build = platform.KindVanilla, "" })
	write(t, s, "world/datapacks/trees.zip", publishPack(t, mr, "trees", "1", "1.21"))
	second := publishPack(t, mr, "trees", "2", "26.4")
	must(t, updatesOf(s).StartUpdate(check(t, s, "26.4").CheckID, nil, nil))
	updateDone(t, s)
	if s.View().Version != "26.4" || read(t, s, "world/datapacks/trees.zip") != second {
		t.Fatalf("%+v", s.View())
	}
}

func TestFailedUpdatePutsDatapacksBack(t *testing.T) {
	for name, c := range map[string]struct{ mod, says string }{
		"the start": {"crash", "the new version stopped"}, "the file": {"a", "no pack.mcmeta"},
	} {
		t.Run(name, func(t *testing.T) {
			_, s, mr := updatable(t, c.mod)
			write(t, s, "world/datapacks/trees.zip", publishPack(t, mr, "trees", "1", "1.21"))
			write(t, s, "world/datapacks/hand.zip", packBytes(t))
			publishPack(t, mr, "trees", "2", "26.4")
			if name == "the file" {
				body, err := io.ReadAll(fakes.Datapack(t, "readme"))
				must(t, err)
				mr.AddDatapack("trees", "3", "trees-3.zip", body).GameVersions = []string{"26.4"}
			}
			before := stateOf(t, s)
			must(t, updatesOf(s).StartUpdate(check(t, s, "26.4").CheckID, []string{"datapacks/hand.zip"}, nil))
			updateDone(t, s)
			if msg := s.View().Message; !strings.Contains(msg, c.says) {
				t.Errorf("message %q, want %q", msg, c.says)
			}
			if after := stateOf(t, s); !after.Same(before) {
				t.Errorf("not as before:\n%v\n%v", after, before)
			}
			noLeftovers(t, s)
		})
	}
}

func TestDatapackWarnings(t *testing.T) {
	_, s, mr := updatable(t)
	write(t, s, "world/datapacks/trees.zip", publishPack(t, mr, "trees", "1", "1.21"))
	publishPack(t, mr, "trees", "2", "26.4")
	mr.Versions["trees-2"].Dependencies = []catalog.Dependency{{Type: "required", ProjectID: "lib"}}
	mr.Projects["trees"] = catalog.Project{ID: "trees", Title: "Trees", Categories: []string{"worldgen"}}
	got := check(t, s, "26.4")
	if len(got.Warnings) != 2 || !strings.Contains(got.Warnings[1], "makes this world will change: Trees.") ||
		!strings.Contains(got.Warnings[0], "Trees") || !strings.Contains(got.Warnings[0], "LIB") {
		t.Fatalf("%q", got.Warnings)
	}
}

func TestDatapacksChangedSinceTheCheck(t *testing.T) {
	_, s, mr := updatable(t, "a")
	write(t, s, "world/datapacks/trees.zip", publishPack(t, mr, "trees", "1", "1.21"))
	publishPack(t, mr, "trees", "2", "26.4")
	got := check(t, s, "26.4")
	must(t, os.Remove(filepath.Join(s.FilesDir(), "world", "datapacks", "trees.zip")))
	if err := updatesOf(s).StartUpdate(got.CheckID, nil, nil); err == nil || !strings.Contains(err.Error(), "changed") {
		t.Fatalf("used a check made before a datapack was removed: %v", err)
	}
	// One that is on and off can't be turned off.
	write(t, s, "world/datapacks/hand.zip", packBytes(t))
	write(t, s, "world/datapacks.disabled/hand.zip", packBytes(t))
	got = check(t, s, "26.4")
	if err := updatesOf(s).StartUpdate(got.CheckID, []string{"datapacks/hand.zip"}, nil); err == nil || !strings.Contains(err.Error(), "both on and off") {
		t.Fatal(err)
	}
	must(t, os.RemoveAll(filepath.Join(s.FilesDir(), "world", "datapacks", "hand.zip")))
	// The network's own datapack is written again before each start.
	got = check(t, s, "26.4")
	write(t, s, "world/datapacks/craftwarden-menu/pack.mcmeta", "{}")
	write(t, s, "world/datapacks/bukkit/pack.mcmeta", "{}") // and Paper its own
	must(t, updatesOf(s).StartUpdate(got.CheckID, nil, nil))
	updateDone(t, s)
}

func find(t *testing.T, s *server.Server) UpdateCheck {
	t.Helper()
	got, err := updatesOf(s).FindUpdate(t.Context())
	must(t, err)
	return got
}

func TestFindingTheNewestVersionThatFits(t *testing.T) {
	_, s, mr := updatable(t)
	change(t, s, func(c *server.Config) { c.Kind, c.Build = platform.KindVanilla, "" })
	write(t, s, "world/datapacks/trees.zip", publishPack(t, mr, "trees", "1", "1.21"))
	write(t, s, "world/datapacks/hand.zip", packBytes(t))
	// Nothing is ready, so the newest is shown with what it would take.
	got := find(t, s)
	if got.Version != "26.4" || len(got.Holding) != 1 || !strings.Contains(got.Holding[0], "Minecraft 26.4 is waiting for TREES") ||
		strings.Contains(got.Holding[0], "hand") {
		t.Fatalf("%+v", got)
	}
	publishPack(t, mr, "trees", "2", "26.3")
	got = find(t, s)
	if got.Version != "26.3" || len(got.Holding) != 1 || !strings.Contains(got.Holding[0], "26.4") {
		t.Fatalf("%+v", got)
	}
	if want := "datapacks/hand.zip=missing datapacks/trees.zip=ready"; statuses(got) != want {
		t.Fatalf("%s, want %s", statuses(got), want)
	}
	must(t, updatesOf(s).StartUpdate(got.CheckID, nil, []string{"datapacks/hand.zip"}))
	updateDone(t, s)
	if s.View().Version != "26.3" {
		t.Fatalf("%+v", s.View())
	}
	publishPack(t, mr, "trees", "3", "26.4")
	if got = find(t, s); got.Version != "26.4" || len(got.Holding) != 0 {
		t.Fatalf("%+v", got)
	}
}

// What a new version needs can be what is missing.
func TestFindingLooksAtWhatIsNeeded(t *testing.T) {
	_, s, mr := updatable(t)
	release(mr, "lib", true)
	release(mr, "a", false, "required:lib")
	add(t, modsOf(s), "a")
	mr.Add("a", "1.1", "release")
	got := find(t, s)
	if got.Version != "1.21" || len(got.Holding) != 1 || !strings.Contains(got.Holding[0], "A: it needs something") {
		t.Fatalf("%+v", got)
	}
	if want := "a-1.jar=ready"; statuses(got) != want {
		t.Fatalf("%s, want %s", statuses(got), want)
	}
}

func TestFindingWithNothingNewer(t *testing.T) {
	_, s, _ := updatable(t)
	newest, err := panelOf(s).Installer.NewestBuild(t.Context(), platform.KindFabric, "26.4")
	must(t, err)
	change(t, s, func(c *server.Config) { c.Version, c.Build = "26.4", newest })
	if _, err := updatesOf(s).FindUpdate(t.Context()); err == nil || !strings.Contains(err.Error(), "nothing newer") {
		t.Fatal(err)
	}
}
