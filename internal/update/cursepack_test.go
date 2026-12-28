package update

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"craftwarden/internal/catalog"
	"craftwarden/internal/fakes"
	"craftwarden/internal/platform"
	"craftwarden/internal/server"
)

// curseZip is a CurseForge modpack for Fabric on 1.21 that lists these files,
// each a project and a file id. A project below zero is optional.
func curseZip(t *testing.T, refs [][2]int64, entries ...fakes.Entry) []byte {
	t.Helper()
	files := []map[string]any{}
	for _, r := range refs {
		files = append(files, map[string]any{"projectID": max(r[0], -r[0]), "fileID": r[1], "required": r[0] > 0})
	}
	b, err := json.Marshal(map[string]any{"manifestType": "minecraftModpack", "manifestVersion": 1, "name": "Pack", "version": "x",
		"minecraft": map[string]any{"version": "1.21", "modLoaders": []any{map[string]any{"id": "fabric-0.20.1", "primary": true}}},
		"files":     files, "overrides": "overrides"})
	must(t, err)
	return fakes.ZipOf(t, append([]fakes.Entry{{Name: "manifest.json", Content: string(b)}}, entries...)...)
}

// cursePacked is a stopped server made from version 2001 of the pack 20, whose
// mods are Alpha, Shy, Gone, Steady and Unwanted.
func cursePacked(t *testing.T) (*app, *server.Server, *fakes.CurseSite) {
	t.Helper()
	m, _, _ := packed(t)
	m.updates.Hurry()
	f := fakes.KeyedCurseForge(t, m.Installer)
	f.Mod(20, catalog.CurseModpacks, "Pack")
	for id, name := range map[int64]string{11: "Alpha", 12: "Shy", 13: "Gone", 14: "Steady", 15: "Unwanted", 16: "Fresh"} {
		f.Mod(id, catalog.CurseMods, name)
	}
	f.Jar(11, 1101, "alpha-1.21-1.jar")
	f.Jar(12, 1201, "shy-1.jar")
	f.Jar(13, 1301, "gone.jar")
	f.Jar(14, 1401, "steady.jar")
	f.Jar(15, 1501, "unwanted-1.21-1.jar")
	f.Put(20, 2001, "Pack 1", curseZip(t, [][2]int64{{11, 1101}, {12, 1201}, {13, 1301}, {14, 1401}, {15, 1501}},
		fakes.Entry{Name: "overrides/config/same.toml", Content: "same 1"},
		fakes.Entry{Name: "overrides/config/edited.toml", Content: "edited 1"}))
	up, err := m.packs.FetchPack(t.Context(), server.PackRef{Source: catalog.SourceCurseForge, ProjectID: "20", VersionID: "2001"})
	must(t, err)
	v, err := m.packs.CreateFromPack(t.Context(), "P", server.PackChoice{UploadID: up.UploadID}, 1024)
	must(t, err)
	s := m.Get(v.ID)
	waitFor(t, "setup", func() bool { return s.View().Job == nil })
	waitState(t, s, server.StateStopped)
	must(t, s.SetProperties([]platform.Property{{Key: "server-port", Value: "45872"}}))
	must(t, s.AcceptEULA())
	return m, s, f
}

func checkPack(t *testing.T, s *server.Server, version string) UpdateCheck {
	t.Helper()
	got, err := updatesOf(s).CheckUpdate(t.Context(), "", version)
	must(t, err)
	return got
}

func TestUpdateACurseForgeModpack(t *testing.T) {
	m, s, f := cursePacked(t)
	write(t, s, "config/edited.toml", "mine")
	write(t, s, "world/level.dat", "the world")
	write(t, s, "mods/own.jar", "my own mod")
	must(t, modsOf(s).Remove(t.Context(), "unwanted-1.21-1.jar", true))
	must(t, modsOf(s).SetEnabled(t.Context(), "steady.jar", false, true))

	alpha := f.Jar(11, 1102, "alpha-1.21-2.jar")
	shy := f.Jar(12, 1202, "shy-2x.jar")
	f.Block(1202)
	f.Block(1401) // it is here already, so nobody has to fetch it
	f.Jar(15, 1502, "unwanted-1.21-2.jar")
	f.Jar(16, 1601, "fresh.jar")
	f.Block(1601)
	f.Put(20, 2002, "Pack 2", curseZip(t, [][2]int64{{11, 1102}, {12, 1202}, {14, 1401}, {15, 1502}, {-16, 1601}},
		fakes.Entry{Name: "overrides/config/same.toml", Content: "same 2"},
		fakes.Entry{Name: "overrides/config/edited.toml", Content: "edited 2"}))
	f.Put(20, 2000, "Pack 0", nil) // older

	options, err := updatesOf(s).UpdateOptions(t.Context())
	must(t, err)
	if options.Pack == nil || len(options.Pack.Versions) != 1 || options.Pack.Versions[0].VersionID != "2002" {
		t.Fatalf("%+v", options.Pack)
	}
	got, err := updatesOf(s).FindUpdate(t.Context())
	must(t, err)
	want := "alpha-1.21-1.jar=ready fresh.jar=added gone.jar=removed own.jar=missing shy-1.jar=ready steady.jar=unchanged unwanted-1.21-2.jar=added"
	if statuses(got) != want || got.PackVersionID != "2002" {
		t.Fatalf("%s, want %s", statuses(got), want)
	}
	for _, it := range got.Items {
		if it.TakenOut != (it.File == "unwanted-1.21-2.jar") {
			t.Errorf("%+v", it)
		}
	}
	if len(got.Blocked) != 2 || got.Blocked[0].FileID != "1202" || !got.Blocked[0].Required || got.Blocked[1].FileID != "1601" || got.Blocked[1].Required {
		t.Fatalf("%+v", got.Blocked)
	}

	start := func() error {
		return updatesOf(s).StartUpdate(got.CheckID, []string{"unwanted-1.21-2.jar"}, []string{"own.jar"})
	}
	if err := start(); err == nil || !strings.Contains(err.Error(), "shy-2x.jar") {
		t.Fatalf("started without a file: %v", err)
	}
	if _, err := updatesOf(s).SupplyFile(got.CheckID, strings.NewReader("not it")); err == nil {
		t.Fatal("took a file the pack doesn't want")
	}
	if _, err := updatesOf(s).SupplyFile("another check", strings.NewReader(string(shy))); err == nil {
		t.Fatal("took a file for another check")
	}
	left, err := updatesOf(s).SupplyFile(got.CheckID, strings.NewReader(string(shy)))
	must(t, err)
	if !left[0].Supplied || left[1].Supplied {
		t.Fatalf("%+v", left)
	}
	must(t, start())
	updateDone(t, s)
	if msg := s.View().Message; msg != "" {
		t.Fatalf("%s\n%s", msg, console(s))
	}
	wantFiles(t, s, "alpha-1.21-2.jar", "own.jar", "shy-2x.jar", "steady.jar.disabled", "unwanted-1.21-2.jar.disabled")
	if read(t, s, "mods/alpha-1.21-2.jar") != string(alpha) || read(t, s, "mods/shy-2x.jar") != string(shy) {
		t.Error("the wrong mods")
	}
	if read(t, s, "config/same.toml") != "same 2" || read(t, s, "config/edited.toml") != "mine" ||
		read(t, s, "config/edited.toml.new") != "edited 2" || read(t, s, "world/level.dat") != "converted" {
		t.Error("the wrong files", tree(t, s.FilesDir()))
	}
	if in := item(t, modsOf(s), "alpha-1.21-2.jar"); in.VersionID != "1102" || in.Source != catalog.SourceCurseForge || !in.Pack {
		t.Errorf("%+v", in)
	}
	noLeftovers(t, s)
	if left, err := os.ReadDir(m.UploadsDir()); err != nil || len(left) != 0 {
		t.Errorf("left %v, %v", left, err)
	}

	// It is on that version now.
	options, err = updatesOf(s).UpdateOptions(t.Context())
	must(t, err)
	if len(options.Pack.Versions) != 0 {
		t.Fatalf("%+v", options.Pack)
	}
}

func TestCurseForgeServerPackUpdate(t *testing.T) {
	_, s, f := cursePacked(t)
	jar := string(fakes.Jar(t))
	f.Put(20, 2002, "Pack 2", curseZip(t, [][2]int64{{11, 9999}})).ServerPackID = 2003
	f.Put(20, 2003, "server.zip", fakes.ZipOf(t, fakes.Entry{Name: "Server/mods/alpha-1.21-1.jar", Content: jar + "other"},
		fakes.Entry{Name: "Server/mods/ready.jar", Content: jar}, fakes.Entry{Name: "Server/config/same.toml", Content: "server"})).ServerPack = true
	got := checkPack(t, s, "2002")
	if len(got.Warnings) != 1 || !strings.Contains(got.Warnings[0], "server pack") {
		t.Errorf("%q", got.Warnings)
	}
	must(t, updatesOf(s).StartUpdate(got.CheckID, nil, nil))
	updateDone(t, s)
	if msg := s.View().Message; msg != "" {
		t.Fatal(msg)
	}
	wantFiles(t, s, "alpha-1.21-1.jar", "ready.jar")
	if read(t, s, "config/same.toml") != "server" || read(t, s, "mods/alpha-1.21-1.jar") != jar+"other" {
		t.Error("not the server pack's files")
	}
}

func TestFailedCurseForgePackUpdateChangesNothing(t *testing.T) {
	m, s, f := cursePacked(t)
	f.Mod(17, catalog.CurseMods, "Crash")
	f.Jar(17, 1701, "crash-2.jar")
	f.Put(20, 2002, "Pack 2", curseZip(t, [][2]int64{{11, 1101}, {17, 1701}}))
	before := stateOf(t, s)
	must(t, updatesOf(s).StartUpdate(checkPack(t, s, "2002").CheckID, nil, nil))
	updateDone(t, s)
	if msg := s.View().Message; !strings.Contains(msg, "Everything is as it was before") {
		t.Errorf("message %q", msg)
	}
	if after := stateOf(t, s); !after.Same(before) {
		t.Errorf("not as before:\n%v\n%v", after, before)
	}
	noLeftovers(t, s)
	if left, _ := filepath.Glob(filepath.Join(m.UploadsDir(), "*")); len(left) != 0 {
		t.Error("left ", left)
	}
}

func TestCurseForgePackWithoutTheKey(t *testing.T) {
	m, s, f := cursePacked(t)
	f.Put(20, 2002, "Pack 2", curseZip(t, nil))
	must(t, m.Installer.Curse.RemoveKey())
	options, err := updatesOf(s).UpdateOptions(t.Context())
	must(t, err)
	if options.Pack != nil || len(options.Minecraft) != 0 {
		t.Errorf("%+v", options)
	}
	if _, err := updatesOf(s).FindUpdate(t.Context()); err == nil || !strings.Contains(err.Error(), "API key") {
		t.Error(err)
	}
}
