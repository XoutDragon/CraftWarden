package content

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"craftwarden/internal/catalog"
	"craftwarden/internal/fakes"
	"craftwarden/internal/platform"
	"craftwarden/internal/server"
)

func keyedCF(t *testing.T, m *app) *fakes.CurseSite {
	t.Helper()
	f := fakes.CurseForge(t, m.Installer)
	must(t, m.Installer.Curse.SetKey(t.Context(), fakes.CurseKey))
	return f
}

func addCurse(t *testing.T, s *server.Server, project string) Plan {
	t.Helper()
	plan, err := modsOf(s).Plan(t.Context(), catalog.SourceCurseForge, project, "")
	must(t, err)
	shown := []string{}
	for _, item := range plan.Items {
		shown = append(shown, item.VersionID)
	}
	plan, err = modsOf(s).AddContent(t.Context(), catalog.SourceCurseForge, project, "", shown)
	must(t, err)
	waitFor(t, "download", func() bool { return s.View().Job == nil })
	if msg := s.View().Message; msg != "" {
		t.Fatal(msg)
	}
	return plan
}

func TestInstallFromCurseForge(t *testing.T) {
	m, s, _ := modded(t, platform.KindFabric)
	f := keyedCF(t, m)
	f.Mod(11, catalog.CurseMods, "Alpha")
	f.Mod(12, catalog.CurseMods, "Library")
	f.Jar(11, 1001, "alpha.jar", 12)
	f.Jar(12, 1002, "library.jar")

	addCurse(t, s, "11")
	wantFiles(t, s, "alpha.jar", "library.jar")
	lib := item(t, s, "library.jar")
	if lib.Source != catalog.SourceCurseForge || lib.ProjectID != "12" || lib.VersionID != "1002" || !slices.Equal(lib.RequiredBy, []string{"Alpha"}) {
		t.Fatalf("%+v", lib)
	}
	// Only what identifies the files is kept.
	b, err := os.ReadFile(filepath.Join(s.Dir, server.ContentRecord))
	must(t, err)
	for _, cached := range []string{"published", `"version"`, "requires", "incompatible", "Side", "downloadUrl"} {
		if strings.Contains(string(b), cached) {
			t.Errorf("content.json keeps %s: %s", cached, b)
		}
	}
	f.Jar(11, 1003, "alpha-2.jar", 12)
	updates, err := modsOf(s).Updates(t.Context())
	must(t, err)
	if len(updates) != 1 || updates[0].VersionID != "1003" || updates[0].Source != catalog.SourceCurseForge {
		t.Fatalf("%+v", updates)
	}
	// Without the key the files are still listed.
	must(t, m.Installer.Curse.RemoveKey())
	if got := item(t, s, "alpha.jar"); got.Source != catalog.SourceCurseForge || got.Name != "Alpha" {
		t.Fatalf("%+v", got)
	}
	updates, err = modsOf(s).Updates(t.Context())
	must(t, err)
	if len(updates) != 0 {
		t.Fatalf("%+v", updates)
	}
}

func TestCurseBlockedMod(t *testing.T) {
	m, s, _ := modded(t, platform.KindFabric)
	f := keyedCF(t, m)
	f.Mod(11, catalog.CurseMods, "Alpha")
	f.Mod(12, catalog.CurseMods, "Library")
	f.Jar(11, 1001, "alpha.jar", 12)
	library := f.Jar(12, 1002, "library.jar")
	f.Block(1002)

	plan := addCurse(t, s, "11")
	i := slices.IndexFunc(plan.Items, func(p PlanItem) bool { return p.Blocked })
	if i < 0 || plan.Items[i].URL != "https://www.curseforge.com/minecraft/mc-mods/library/files/1002" {
		t.Fatalf("%+v", plan.Items)
	}
	wantFiles(t, s, "alpha.jar")

	if _, err := modsOf(s).UploadBlocked(t.Context(), "12", "1002", bytes.NewReader(fakes.Jar(t))); err == nil {
		t.Fatal("another file was accepted")
	}
	if _, err := modsOf(s).UploadBlocked(t.Context(), "11", "1002", bytes.NewReader(library)); err == nil {
		t.Fatal("a file was accepted as another project's")
	}
	_, err := modsOf(s).UploadBlocked(t.Context(), "12", "1002", bytes.NewReader(library))
	must(t, err)
	wantFiles(t, s, "alpha.jar", "library.jar")
	if got := item(t, s, "library.jar"); got.Source != catalog.SourceCurseForge || got.VersionID != "1002" {
		t.Fatalf("%+v", got)
	}

	f.Mod(13, catalog.CurseMods, "Alone")
	f.Jar(13, 1004, "alone.jar")
	f.Block(1004)
	if _, err := modsOf(s).AddContent(t.Context(), catalog.SourceCurseForge, "13", "", []string{"1004"}); err == nil || !strings.Contains(err.Error(), "yourself") {
		t.Fatal(err)
	}
}

func TestCurseFileWithoutSHA1(t *testing.T) {
	m, s, _ := modded(t, platform.KindFabric)
	f := keyedCF(t, m)
	f.Mod(11, catalog.CurseMods, "Alpha")
	f.Jar(11, 1001, "alpha.jar")
	f.Files[1001].Hashes[0].Algo = 2 // only an MD5
	if _, err := modsOf(s).Plan(t.Context(), catalog.SourceCurseForge, "11", ""); err == nil || !strings.Contains(err.Error(), "SHA-1") {
		t.Fatal(err)
	}
}

func TestCurseDamagedDownload(t *testing.T) {
	m, s, _ := modded(t, platform.KindFabric)
	f := keyedCF(t, m)
	f.Mod(11, catalog.CurseMods, "Alpha")
	f.Jar(11, 1001, "alpha.jar")
	f.Bodies["/1001"][0] ^= 1
	_, err := modsOf(s).AddContent(t.Context(), catalog.SourceCurseForge, "11", "", []string{"1001"})
	must(t, err)
	waitFor(t, "download", func() bool { return s.View().Job == nil })
	wantFiles(t, s)
	if msg := s.View().Message; !strings.Contains(msg, "checksum") {
		t.Fatal(msg)
	}
}

func TestCurseFailedRedirectNamesOnlyTheHost(t *testing.T) {
	m, s, _ := modded(t, platform.KindFabric)
	f := keyedCF(t, m)
	f.Mod(11, catalog.CurseMods, "Alpha")
	f.Jar(11, 1001, "alpha.jar")
	for _, to := range []string{f.CDN + "/1001?token=SIGNED", "ftp://example.com/x?token=SIGNED", "http://127.0.0.1:1/x?token=SIGNED", "://bad?token=SIGNED"} {
		f.Mu.Lock()
		f.Redirect["/1001"] = to
		f.Mu.Unlock()
		s.Inside(func(in server.Inside) { *in.Message = "" })
		_, err := modsOf(s).AddContent(t.Context(), catalog.SourceCurseForge, "11", "", []string{"1001"})
		must(t, err)
		waitFor(t, "download", func() bool { return s.View().Job == nil })
		if msg := s.View().Message; msg == "" || strings.Contains(msg, "SIGNED") {
			t.Errorf("%s: %q", to, msg)
		}
	}
}
