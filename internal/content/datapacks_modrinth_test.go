package content

import (
	"bytes"
	"encoding/binary"
	"hash/crc32"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"craftwarden/internal/catalog"
	"craftwarden/internal/fakes"
	"craftwarden/internal/platform"
	"craftwarden/internal/server"
)

func packBytes(t *testing.T, files ...string) []byte {
	t.Helper()
	b, err := io.ReadAll(fakes.Datapack(t, files...))
	must(t, err)
	return b
}

// refusedPack adds a datapack whose download has to be refused with part in the
// message, and leave nothing behind.
func refusedPack(t *testing.T, s *server.Server, project, part string) {
	t.Helper()
	plan, err := modsOf(s).PlanDatapack(t.Context(), project, "")
	must(t, err)
	_, err = modsOf(s).AddDatapack(t.Context(), project, plan.VersionID)
	must(t, err)
	waitFor(t, "the job to end", func() bool { return s.View().Job == nil })
	if got := s.View().Message; !strings.Contains(got, part) || strings.Contains(got, panelOf(s).DataDir) {
		t.Fatalf("%s: the message is %q, want %q", project, got, part)
	}
	if left, _ := filepath.Glob(filepath.Join(s.Dir, "download-*")); len(left) > 0 {
		t.Fatalf("left %v", left)
	}
	wantPacks(t, s)
}

func TestDatapackFromModrinth(t *testing.T) {
	m, s := testServer(t)
	mr := fakes.Modrinth(t, m.Installer)
	pack := packBytes(t, packMeta, "data/x")
	old := mr.AddDatapack("trees", "1", "trees 1+a.zip", packBytes(t, packMeta))
	v := mr.AddDatapack("trees", "2", "trees 2+a.zip", pack)
	v.Dependencies = []catalog.Dependency{{Type: "required", ProjectID: "lib"}, {Type: "optional", ProjectID: "extra"}}
	// The same project's mod, and the datapack for another Minecraft, are newer.
	mr.Add("trees", "3", "release")
	mr.AddDatapack("trees", "4", "trees 4.zip", packBytes(t, packMeta, "data/y")).GameVersions = []string{"1.20"}
	mr.Mu.Lock()
	mr.Projects["trees"] = catalog.Project{ID: "trees", Title: "Trees", Categories: []string{"worldgen"}, Icon: mr.CDN + "/icon.png"}
	mr.Mu.Unlock()

	found, err := modsOf(s).SearchDatapacks(t.Context(), "tree", 0)
	must(t, err)
	if want := `[["categories:datapack"],["versions:1.21"]]`; found.Hits[0].Description != want {
		t.Fatalf("searched with %s", found.Hits[0].Description)
	}

	running(t, s)
	plan, err := modsOf(s).PlanDatapack(t.Context(), "trees", "")
	must(t, err)
	if plan.VersionID != v.ID || plan.File != "trees 2+a.zip" || len(plan.Warnings) != 2 ||
		!strings.Contains(plan.Warnings[0], "may not load without it") || !strings.Contains(plan.Warnings[1], "needs LIB") {
		t.Fatalf("%+v", plan)
	}
	_, err = modsOf(s).AddDatapack(t.Context(), "trees", plan.VersionID)
	must(t, err)
	waitFor(t, "the job to end", func() bool { return s.View().Job == nil })
	p := wantPacks(t, s, "trees 2+a.zip on")[0]
	if p.ProjectID != "trees" || p.Title != "Trees" || p.Version != "2" || p.Icon != mr.CDN+"/icon.png" {
		t.Fatalf("%+v", p)
	}
	b, err := os.ReadFile(filepath.Join(s.FilesDir(), "world", "datapacks", "trees 2+a.zip"))
	must(t, err)
	if !bytes.Equal(b, pack) || !s.View().NeedsRestart {
		t.Fatal("not the file, or no restart asked for")
	}
	// Two versions of one pack would fight, also under different names.
	_, err = modsOf(s).AddDatapack(t.Context(), "trees", old.ID)
	status(t, err, 409, "already in this world")
}

// What is downloaded is trusted no more than what is uploaded.
func TestDatapackDownloadsAreChecked(t *testing.T) {
	m, s := testServer(t)
	mr := fakes.Modrinth(t, m.Installer)
	plan := func(project string) error {
		_, err := modsOf(s).PlanDatapack(t.Context(), project, "")
		return err
	}
	mr.AddDatapack("many", "1", "many.zip", tooManyFiles())
	refusedPack(t, s, "many", "too many files")
	mr.AddDatapack("nometa", "1", "nometa.zip", packBytes(t, "readme"))
	refusedPack(t, s, "nometa", "no pack.mcmeta")
	mr.AddDatapack("nozip", "1", "nozip.zip", []byte("nonsense"))
	refusedPack(t, s, "nozip", "not a zip")
	mr.AddDatapack("changed", "1", "changed.zip", packBytes(t, packMeta, "a"))
	mr.Files["/changed.zip"] = packBytes(t, packMeta, "b") // of the same size
	refusedPack(t, s, "changed", "checksum mismatch")
	mr.AddDatapack("grown", "1", "grown.zip", packBytes(t, packMeta)).Files[0].Size = 10
	refusedPack(t, s, "grown", "far larger")
	mr.AddDatapack("elsewhere", "1", "elsewhere.zip", packBytes(t, packMeta)).Files[0].URL = "https://example.com/elsewhere.zip"
	refusedPack(t, s, "elsewhere", "not on its own download server")

	mr.AddDatapack("huge", "1", "huge.zip", nil).Files[0].Size = MaxUpload + 1
	status(t, plan("huge"), 400, "larger than 200 MB")
	mr.AddDatapack("climbs", "1", "../climbs.zip", nil)
	status(t, plan("climbs"), 400, "file name")
	mr.AddDatapack("resources", "1", "resources.zip", nil).Files[0].Kind = "required-resource-pack"
	status(t, plan("resources"), 400, "no release or beta")
	mr.Add("mod", "1", "release")
	status(t, plan("mod"), 400, "no release or beta")
	status(t, plan("../x"), 400, "Modrinth id")
	_, err := modsOf(s).AddDatapack(t.Context(), "nometa", "many-1")
	status(t, err, 400, "no release or beta")

	addPack(t, s, "Same.zip", fakes.Datapack(t, packMeta, "by hand"))
	mr.AddDatapack("same", "1", "same.zip", packBytes(t, packMeta))
	status(t, plan("same"), 409, "already there")

	change(t, s, func(c *server.Config) { c.Kind = platform.KindBedrock })
	status(t, plan("same"), 409, "Bedrock")
	_, err = modsOf(s).SearchDatapacks(t.Context(), "", 0)
	status(t, err, 409, "Bedrock")
}

func TestPicturesOnlyFromModrinth(t *testing.T) {
	mr := catalog.NewModrinth()
	for address, want := range map[string]bool{
		"https://cdn.modrinth.com/data/x/icon.png": true, "https://example.com/x.png": false,
		"http://cdn.modrinth.com/x.png": false, "https://cdn.modrinth.com.example.com/x.png": false,
		"javascript:alert(1)": false, "": false,
	} {
		if got := mr.Picture(address) != ""; got != want {
			t.Errorf("%q: %v", address, got)
		}
	}
}

// claimingPack is a datapack whose list has one file but claims this many, with
// the room after it that such a claim takes to be believed.
func claimingPack(claims int) []byte {
	meta := []byte(`{"pack":{"description":"x"}}`)
	le := binary.LittleEndian
	var b []byte
	both := func(b []byte, v int) []byte { return le.AppendUint32(le.AppendUint32(b, uint32(v)), uint32(v)) }
	b = append(le.AppendUint32(b, 0x04034b50), make([]byte, 10)...)
	b = both(le.AppendUint32(b, crc32.ChecksumIEEE(meta)), len(meta))
	b = append(le.AppendUint32(b, uint32(len(packMeta))), packMeta...)
	b = append(append(b, meta...), make([]byte, claims*31)...)
	list := len(b)
	b = append(le.AppendUint32(b, 0x02014b50), make([]byte, 12)...)
	b = both(le.AppendUint32(b, crc32.ChecksumIEEE(meta)), len(meta))
	b = append(le.AppendUint32(b, uint32(len(packMeta))), make([]byte, 14)...)
	b = append(b, packMeta...)
	end := len(b)
	b = le.AppendUint64(le.AppendUint32(b, 0x06064b50), 44)
	b = append(b, make([]byte, 12)...)
	for _, v := range []int{claims, claims, end - list, list} {
		b = le.AppendUint64(b, uint64(v))
	}
	b = le.AppendUint32(le.AppendUint32(b, 0x07064b50), 0)
	b = le.AppendUint32(le.AppendUint64(b, uint64(end)), 1)
	b = le.AppendUint32(le.AppendUint32(b, 0x06054b50), 0)
	b = le.AppendUint32(b, 0xffffffff)
	return le.AppendUint16(le.AppendUint64(b, 0xffffffffffffffff), 0)
}

// A zip can claim millions of files and hold one. Room is made for all of them
// each time it is opened.
func TestDatapackThatClaimsManyFiles(t *testing.T) {
	m, s := testServer(t)
	mr := fakes.Modrinth(t, m.Installer)
	// Only the last 16 bits of the claim are checked by the zip package.
	fine, claims := claimingPack(1), claimingPack(1+2*65536)
	must(t, checkPack(bytes.NewReader(fine), int64(len(fine))))
	mr.AddDatapack("claims", "1", "claims.zip", claims)
	refusedPack(t, s, "claims", "too many files")
	status(t, uploadErr(s, "claims.zip", bytes.NewReader(claims)), 400, "too many files")

	// One put there by hand is opened once, not for each list.
	write(t, s, "world/datapacks/claims.zip", string(claims))
	wantPacks(t, s, "claims.zip on")
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	for range 20 {
		wantPacks(t, s, "claims.zip on")
	}
	runtime.ReadMemStats(&after)
	if used := after.TotalAlloc - before.TotalAlloc; used > 8<<20 {
		t.Fatalf("20 lists took %d MB", used>>20)
	}
	// A changed file is read again.
	write(t, s, "world/datapacks/claims.zip", string(packBytes(t, packMeta)))
	if p := wantPacks(t, s, "claims.zip on")[0]; p.Description != "More trees" {
		t.Fatalf("%+v", p)
	}
}

func TestDatapacksWithoutAnAnswerFromModrinth(t *testing.T) {
	m, s := testServer(t)
	asked, over := make(chan struct{}, 10), make(chan struct{})
	silent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked <- struct{}{}
		<-over
	}))
	t.Cleanup(silent.Close)
	t.Cleanup(func() { close(over) })
	m.Installer.Modrinth.API = silent.URL
	addPack(t, s, "a.zip", fakes.Datapack(t, packMeta))
	for range 3 {
		wantPacks(t, s, "a.zip on")
	}
	if len(asked) != 1 {
		t.Fatalf("asked %d times", len(asked))
	}
	if m.Installer.Modrinth.Answers() {
		t.Fatal("still counted on")
	}
}

// Two versions planned before either was added.
func TestDatapackPlannedTwice(t *testing.T) {
	m, s := testServer(t)
	mr := fakes.Modrinth(t, m.Installer)
	var plans []DatapackPlan
	for _, n := range []string{"1", "2"} {
		v := mr.AddDatapack("trees", n, "trees"+n+".zip", packBytes(t, packMeta, n))
		plan, err := modsOf(s).PlanDatapack(t.Context(), "trees", v.ID)
		must(t, err)
		plans = append(plans, plan)
	}
	must(t, modsOf(s).fetchPack(plans[0], func(int) {}))
	mr.Mu.Lock()
	clear(mr.Versions) // Modrinth is not needed to know it
	mr.Mu.Unlock()
	status(t, modsOf(s).fetchPack(plans[1], func(int) {}), 409, "already in this world")
	wantPacks(t, s, "trees1.zip on")
}
