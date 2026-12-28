package modpack

import (
	"bytes"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"craftwarden/internal/catalog"
	"craftwarden/internal/fakes"
	"craftwarden/internal/server"
)

// cursePackZip is a CurseForge modpack of the listed files.
func cursePackZip(t *testing.T, refs []curseRef, entries ...fakes.Entry) []byte {
	t.Helper()
	list, err := json.Marshal(refs)
	must(t, err)
	manifest := `{"minecraft":{"version":"1.21","modLoaders":[{"id":"fabric-0.20.1","primary":true}]},` +
		`"manifestType":"minecraftModpack","manifestVersion":1,"name":"Curse pack","version":"2","overrides":"overrides",` +
		`"files":` + string(list) + `}`
	return fakes.ZipOf(t, append([]fakes.Entry{{Name: curseManifestName, Content: manifest}}, entries...)...)
}

func TestCursePackWithBlockedFiles(t *testing.T) {
	m, _, _ := packed(t)
	f := fakes.CurseForge(t, m.Installer)
	f.Mod(11, catalog.CurseMods, "Alpha")
	f.Mod(12, catalog.CurseMods, "Shy")
	f.Mod(13, 12, "Textures") // a resource pack
	f.Mod(14, catalog.CurseMods, "Minimap")
	f.Jar(11, 1001, "alpha.jar")
	shy := f.Jar(12, 1002, "shy.jar")
	f.Block(1002)
	f.Put(13, 1003, "textures.zip", []byte("pixels"))
	f.Jar(14, 1004, "minimap.jar")
	f.Files[1004].GameVersions = []string{"1.21", "Fabric", "Client"}
	pack := cursePackZip(t, []curseRef{{11, 1001, true}, {12, 1002, true}, {13, 1003, true}, {14, 1004, true}},
		fakes.Entry{Name: "overrides/config/alpha.toml", Content: "a=1"},
		fakes.Entry{Name: "overrides/eula.txt", Content: "eula=true"})

	if _, err := upload(t, m, pack); err == nil || !strings.Contains(err.Error(), "CurseForge API key") {
		t.Fatal(err)
	}
	must(t, m.Installer.Curse.SetKey(t.Context(), fakes.CurseKey))
	p := testPanel(t, m)
	admin := p.MustSetup(t)
	w := p.Do("POST", "/api/modpacks/upload", string(pack), admin)
	want(t, w, 200)
	var up PackUpload
	must(t, json.Unmarshal(w.Body.Bytes(), &up))
	if len(up.Blocked) != 1 || up.Blocked[0].FileName != "shy.jar" || up.Blocked[0].Supplied ||
		up.Blocked[0].URL != "https://www.curseforge.com/minecraft/mc-mods/shy/files/1002" {
		t.Fatalf("%+v", up)
	}
	create := `{"name":"Curse","memoryMB":1024,"pack":{"uploadId":"` + up.UploadID + `"}}`
	w = p.Do("POST", "/api/servers", create, admin)
	want(t, w, 409)
	if !strings.Contains(w.Body.String(), "shy.jar") {
		t.Fatal(w.Body)
	}
	files := "/api/modpacks/" + up.UploadID + "/files?name=shy.jar"
	want(t, p.Do("POST", files, "not it", admin), 400)
	w = p.Do("POST", files, string(shy), admin)
	want(t, w, 200)
	if !strings.Contains(w.Body.String(), `"supplied":true`) {
		t.Fatal(w.Body)
	}
	w = p.Do("POST", "/api/servers", create, admin)
	want(t, w, 200)
	var v server.View
	must(t, json.Unmarshal(w.Body.Bytes(), &v))
	s := m.Get(v.ID)
	waitState(t, s, server.StateStopped)

	wantFiles(t, s, "alpha.jar", "shy.jar")
	if read(t, s, "mods/shy.jar") != string(shy) || read(t, s, "config/alpha.toml") != "a=1" {
		t.Fatal("the files are not the pack's")
	}
	if _, err := os.Stat(filepath.Join(s.FilesDir(), "eula.txt")); !os.IsNotExist(err) {
		t.Fatal("the pack accepted the EULA")
	}
	for _, name := range []string{packName, suppliedDir} {
		if _, err := os.Stat(filepath.Join(s.Dir, name)); !os.IsNotExist(err) {
			t.Errorf("%s was left behind", name)
		}
	}
	got := item(t, modsOf(s), "shy.jar")
	if got.Source != catalog.SourceCurseForge || got.ProjectID != "12" || got.VersionID != "1002" || got.Name != "Shy" || !got.Pack {
		t.Fatalf("%+v", got)
	}
}

// fromCurse fetches a pack from CurseForge and makes a server from it.
func fromCurse(t *testing.T, m *app, project, file string) (*server.Server, PackUpload) {
	t.Helper()
	up, err := m.packs.FetchPack(t.Context(), server.PackRef{Source: catalog.SourceCurseForge, ProjectID: project, VersionID: file})
	must(t, err)
	v, err := m.packs.CreateFromPack(t.Context(), "Curse", server.PackChoice{UploadID: up.UploadID}, 1024)
	must(t, err)
	s := m.Get(v.ID)
	waitState(t, s, server.StateStopped)
	return s, up
}

func TestCurseServerPackIsUsed(t *testing.T) {
	m, _, _ := packed(t)
	f := fakes.KeyedCurseForge(t, m.Installer)
	f.Mod(20, catalog.CurseModpacks, "Pack")
	client := f.Put(20, 2001, "pack.zip", cursePackZip(t, []curseRef{{11, 1001, true}}))
	f.Put(20, 2002, "server.zip", fakes.ZipOf(t,
		fakes.Entry{Name: "Server-Files/mods/ready.jar", Content: string(fakes.Jar(t))},
		fakes.Entry{Name: "Server-Files/config/a.toml", Content: "a=2"},
		fakes.Entry{Name: "Server-Files/start.sh", Content: "rm -rf /"},
		fakes.Entry{Name: "Server-Files/fabric-server-launch.jar", Content: "not ours"},
		fakes.Entry{Name: "Server-Files/server.properties", Content: "online-mode=false\nmotd=Hi"}))
	client.ServerPackID = 2002

	s, up := fromCurse(t, m, "20", "2001")
	wantFiles(t, s, "ready.jar")
	if read(t, s, "config/a.toml") != "a=2" {
		t.Fatal("no config")
	}
	for _, name := range []string{"start.sh", "fabric-server-launch.jar"} {
		if _, err := os.Stat(filepath.Join(s.FilesDir(), name)); !os.IsNotExist(err) {
			t.Errorf("%s was unpacked", name)
		}
	}
	if props := read(t, s, "server.properties"); strings.Contains(props, "online-mode=false") || !strings.Contains(props, "motd=Hi") {
		t.Fatal(props)
	}
	if len(up.Warnings) != 1 || !strings.Contains(up.Warnings[0], "server pack") {
		t.Fatalf("%q", up.Warnings)
	}
}

func TestCursePackRefusals(t *testing.T) {
	m, _, _ := packed(t)
	f := fakes.KeyedCurseForge(t, m.Installer)
	f.Mod(11, catalog.CurseMods, "Alpha")
	f.Jar(11, 1001, "alpha.jar")
	f.Mod(12, catalog.CurseMods, "Evil")
	f.Put(12, 1002, "../evil.jar", fakes.Jar(t))
	for name, c := range map[string]struct {
		pack []byte
		want string
	}{
		"path":      {cursePackZip(t, nil, fakes.Entry{Name: "overrides/../../x", Content: "x"}), "won't write"},
		"link":      {cursePackZip(t, nil, fakes.Entry{Name: "overrides/x", Content: "/etc", Mode: fs.ModeSymlink | 0o777}), "link"},
		"file name": {cursePackZip(t, []curseRef{{12, 1002, true}}), "not a file name"},
		"gone":      {cursePackZip(t, []curseRef{{11, 9999, true}}), "no longer has"},
		"not its":   {cursePackZip(t, []curseRef{{12, 1001, true}}), "no longer has"},
		"twice":     {cursePackZip(t, []curseRef{{11, 1001, true}, {11, 1001, true}}), "two files"},
		"folder":    {fakes.ZipOf(t, fakes.Entry{Name: curseManifestName, Content: `{"minecraft":{"version":"1.21"},"manifestType":"minecraftModpack","manifestVersion":1,"overrides":".."}`}), "overrides folder"},
		"loader":    {fakes.ZipOf(t, fakes.Entry{Name: curseManifestName, Content: `{"minecraft":{"version":"1.21","modLoaders":[{"id":"quilt-1.0"}]},"manifestType":"minecraftModpack","manifestVersion":1}`}), "can't set up"},
	} {
		if _, err := upload(t, m, c.pack); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
	entries, err := os.ReadDir(m.UploadsDir())
	must(t, err)
	if len(entries) != 0 {
		t.Errorf("refused packs were kept: %v", entries)
	}
}

func TestCurseManifestThatIsAFolder(t *testing.T) {
	m, _, _ := packed(t)
	fakes.KeyedCurseForge(t, m.Installer)
	_, err := upload(t, m, fakes.ZipOf(t, fakes.Entry{Name: curseManifestName, Content: "{}", Mode: fs.ModeDir | 0o755}))
	if err == nil || !strings.Contains(err.Error(), "it has no manifest.json") {
		t.Fatal(err)
	}
	if left, _ := os.ReadDir(m.UploadsDir()); len(left) != 0 {
		t.Error("the upload was kept: ", left)
	}
}

func TestCurseFileReplacedByThePack(t *testing.T) {
	m, _, _ := packed(t)
	f := fakes.KeyedCurseForge(t, m.Installer)
	f.Mod(11, catalog.CurseMods, "Alpha")
	f.Jar(11, 1001, "alpha.jar")
	other := string(fakes.Jar(t)) + "something else"
	s := importPack(t, m, cursePackZip(t, []curseRef{{11, 1001, true}}, fakes.Entry{Name: "overrides/mods/alpha.jar", Content: other}))
	waitState(t, s, server.StateStopped)
	if got := item(t, modsOf(s), "alpha.jar"); got.Source == catalog.SourceCurseForge || got.ProjectID != "" {
		t.Fatalf("a file from the pack is called CurseForge's: %+v", got)
	}
}

func TestCursePackCountsRealBytes(t *testing.T) {
	for _, supplied := range []bool{false, true} {
		m, _, _ := packed(t)
		f := fakes.KeyedCurseForge(t, m.Installer)
		m.packs.packLimits.unpacked = 2 << 20
		var refs []curseRef
		var bodies [][]byte
		for i := range int64(4) {
			f.Mod(100+i, catalog.CurseMods, "M"+strconv.FormatInt(i, 10))
			body := append(fakes.Jar(t), bytes.Repeat([]byte{byte(i)}, 900<<10)...)
			bodies = append(bodies, body)
			f.Put(100+i, 1100+i, strconv.FormatInt(i, 10)+".jar", body).FileLength = 0
			if supplied {
				f.Block(1100 + i)
			}
			refs = append(refs, curseRef{100 + i, 1100 + i, true})
		}
		up, err := upload(t, m, cursePackZip(t, refs))
		must(t, err)
		if supplied {
			for _, b := range bodies {
				_, err := m.packs.SupplyFile(up.UploadID, bytes.NewReader(b))
				must(t, err)
			}
		}
		v, err := m.packs.CreateFromPack(t.Context(), "Big", server.PackChoice{UploadID: up.UploadID}, 1024)
		must(t, err)
		big := m.Get(v.ID)
		waitState(t, big, server.StateFailed)
		failed(t, big, "unpacks to more")
	}
}

func TestCurseTwoBlockedFilesAlike(t *testing.T) {
	m, _, _ := packed(t)
	f := fakes.KeyedCurseForge(t, m.Installer)
	f.Mod(11, catalog.CurseMods, "A")
	f.Mod(12, catalog.CurseMods, "B")
	body := fakes.Jar(t)
	f.Put(11, 1001, "a.jar", body)
	f.Put(12, 1002, "b.jar", body)
	f.Block(1001)
	f.Block(1002)
	up, err := upload(t, m, cursePackZip(t, []curseRef{{11, 1001, true}, {12, 1002, true}}))
	must(t, err)
	up, err = m.packs.SupplyFile(up.UploadID, bytes.NewReader(body))
	must(t, err)
	if missing := up.missing(); len(missing) != 0 {
		t.Fatal("still waiting for ", missing)
	}
}
