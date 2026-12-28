package content

import (
	"archive/zip"
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"

	"craftwarden/internal/apierr"
	"craftwarden/internal/fakes"
	"craftwarden/internal/platform"
	"craftwarden/internal/server"
)

func addPack(t *testing.T, s *server.Server, name string, body io.Reader) {
	t.Helper()
	must(t, uploadErr(s, name, body))
}

func uploadErr(s *server.Server, name string, body io.Reader) error {
	_, err := modsOf(s).UploadDatapack(name, body)
	return err
}

func wantPacks(t *testing.T, s *server.Server, want ...string) []Datapack {
	t.Helper()
	list, err := modsOf(s).Datapacks(t.Context())
	must(t, err)
	got := []string{}
	for _, p := range list {
		state := "off"
		if p.Enabled {
			state = "on"
		}
		got = append(got, p.Name+" "+state)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("packs are %v, want %v", got, want)
	}
	return list
}

func status(t *testing.T, err error, code int, part string) {
	t.Helper()
	e, ok := err.(apierr.Error)
	if !ok || e.Status != code || !strings.Contains(err.Error(), part) {
		t.Fatalf("got %v, want %d with %q", err, code, part)
	}
}

func TestDatapacks(t *testing.T) {
	_, s := testServer(t)
	wantPacks(t, s)

	addPack(t, s, "trees.zip", fakes.Datapack(t, packMeta))
	write(t, s, "world/datapacks/loose/pack.mcmeta", `{"pack":{"description":"By hand"}}`)
	write(t, s, "world/datapacks/notes.txt", "not a pack")
	write(t, s, "world/datapacks/empty-folder/readme", "not a pack either")
	list := wantPacks(t, s, "loose on", "trees.zip on")
	if list[0].Description != "By hand" || !list[0].Folder || list[1].Description != "More trees" || list[1].Folder {
		t.Fatalf("%+v", list)
	}

	// Off moves it out of the folder Minecraft reads, a folder too.
	for _, name := range []string{"loose", "trees.zip"} {
		must(t, modsOf(s).SetDatapack(name, false))
		must(t, modsOf(s).SetDatapack(name, false)) // as asked already
	}
	wantPacks(t, s, "loose off", "trees.zip off")
	if _, err := os.Stat(filepath.Join(s.FilesDir(), "world", "datapacks.disabled", "loose", packMeta)); err != nil {
		t.Fatal(err)
	}
	status(t, uploadErr(s, "trees.zip", fakes.Datapack(t, packMeta)), 409, "already there")
	must(t, modsOf(s).SetDatapack("loose", true))
	wantPacks(t, s, "loose on", "trees.zip off")

	// Both forms of one name: each can be removed by itself.
	write(t, s, "world/datapacks/trees.zip", "a damaged zip, put there by hand")
	wantPacks(t, s, "loose on", "trees.zip on", "trees.zip off")
	status(t, modsOf(s).SetDatapack("trees.zip", false), 409, "both on and off")
	must(t, modsOf(s).RemoveDatapack("trees.zip", true))
	must(t, modsOf(s).RemoveDatapack("loose", true))
	wantPacks(t, s, "trees.zip off")
	trashed, _ := filepath.Glob(filepath.Join(panelOf(s).DataDir, "trash", "*-abc-*"))
	if len(trashed) != 2 {
		t.Fatalf("trash holds %v", trashed)
	}
}

func TestDatapackRefusals(t *testing.T) {
	_, s := testServer(t)
	status(t, uploadErr(s, "x.jar", fakes.Datapack(t, packMeta)), 400, "ending in .zip")
	status(t, uploadErr(s, "../x.zip", fakes.Datapack(t, packMeta)), 400, "file name")
	status(t, uploadErr(s, "x.zip", strings.NewReader("nonsense")), 400, "not a zip")
	status(t, uploadErr(s, "x.zip", fakes.Datapack(t, "MyPack/pack.mcmeta")), 400, "no pack.mcmeta at its top")
	for _, name := range []string{"", ".", "..", "../datapacks", `a\b`, "a/b", "missing.zip"} {
		status(t, modsOf(s).RemoveDatapack(name, true), 404, "no datapack")
		status(t, modsOf(s).SetDatapack(name, false), 404, "no datapack")
	}

	addPack(t, s, "x.zip", fakes.Datapack(t, packMeta))
	running(t, s)
	status(t, modsOf(s).SetDatapack("x.zip", false), 409, "stop the server")
	status(t, modsOf(s).RemoveDatapack("x.zip", true), 409, "stop the server")
	// Adding is fine, and takes a restart.
	addPack(t, s, "y.zip", fakes.Datapack(t, packMeta))
	if !s.View().NeedsRestart {
		t.Fatal("no restart asked for")
	}
	must(t, s.Stop(false))
	waitState(t, s, server.StateStopped)

	change(t, s, func(c *server.Config) { c.Kind = platform.KindBedrock })
	_, err := modsOf(s).Datapacks(t.Context())
	status(t, err, 409, "Bedrock")
}

func TestDatapacksFollowTheWorld(t *testing.T) {
	_, s := testServer(t)
	must(t, s.SetProperties([]platform.Property{{Key: "level-name", Value: "other"}}))
	addPack(t, s, "x.zip", fakes.Datapack(t, packMeta))
	if _, err := os.Stat(filepath.Join(s.FilesDir(), "other", "datapacks", "x.zip")); err != nil {
		t.Fatal(err)
	}
	must(t, s.SetProperties([]platform.Property{{Key: "level-name", Value: "../outside"}}))
	_, err := modsOf(s).Datapacks(t.Context())
	status(t, err, 409, "outside")
	status(t, uploadErr(s, "x.zip", fakes.Datapack(t, packMeta)), 409, "outside")

	// A world that is a link out of the server is not followed.
	if runtime.GOOS == "windows" {
		return
	}
	away := t.TempDir()
	must(t, os.Symlink(away, filepath.Join(s.FilesDir(), "linked")))
	must(t, s.SetProperties([]platform.Property{{Key: "level-name", Value: "linked"}}))
	if _, err := modsOf(s).Datapacks(t.Context()); err == nil {
		t.Fatal("listed through a link")
	}
	if err := uploadErr(s, "x.zip", fakes.Datapack(t, packMeta)); err == nil {
		t.Fatal("wrote through a link")
	}
	if left, _ := os.ReadDir(away); len(left) > 0 {
		t.Fatalf("wrote outside: %v", left)
	}
}

// tooManyFiles is a datapack with more files than are read. It takes a while to
// make, so it is made once.
var tooManyFiles = sync.OnceValue(func() []byte {
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	for i := range maxPackDirectory/minPackEntry + 1 {
		if _, err := z.Create(fmt.Sprint(i)); err != nil {
			panic(err)
		}
	}
	if err := z.Close(); err != nil {
		panic(err)
	}
	return b.Bytes()
})

// A zip with more files than can be listed cheaply is refused, and one already
// in the world is listed without being read, so that it can be removed.
func TestDatapackWithTooManyFiles(t *testing.T) {
	_, s := testServer(t)
	big := tooManyFiles()
	status(t, uploadErr(s, "big.zip", bytes.NewReader(big)), 400, "too many files")

	write(t, s, "world/datapacks/big.zip", string(big))
	if list := wantPacks(t, s, "big.zip on"); list[0].Description != "" {
		t.Fatalf("it was read: %+v", list)
	}
	must(t, modsOf(s).SetDatapack("big.zip", false))
	must(t, modsOf(s).RemoveDatapack("big.zip", false))
	wantPacks(t, s)
}
