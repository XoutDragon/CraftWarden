package packlink

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"craftwarden/internal/platform"
)

func TestLaunchers(t *testing.T) {
	m, _, _, p := packSetup(t, platform.KindFabric)
	_, code := p.enable(t)
	names := func(list []Launcher) []string {
		out := []string{}
		for _, l := range list {
			out = append(out, l.Name)
		}
		return out
	}
	usual := []string{"Modrinth App", "Prism Launcher", "ATLauncher", "GDLauncher", "OneClient"}
	if got := names(p.public(t, code).Launchers); !slices.Equal(got, usual) {
		t.Fatal(got)
	}
	if _, err := cleanLaunchers(defaultLaunchers); err != nil {
		t.Fatal(err)
	}

	want(t, p.Do("GET", "/api/launchers", "", p.operator), 403)
	want(t, p.Do("PUT", "/api/launchers", `{"launchers":[]}`, p.viewer), 403)
	want(t, p.Do("DELETE", "/api/launchers", "", nil), 401)
	for _, bad := range []string{
		`{}`,
		`{"launchers":[{"name":"a\u202eb"}]}`,
		`{"launchers":[{"name":"\u200b"}]}`,
		`{"launchers":[{"name":"a","steps":"x\u202e"}]}`,
		`{"launchers":[{"name":"a","url":"https://:443"}]}`,
		`{"launchers":[{"name":"a","url":"https://."}]}`,
		`{"launchers":[{"name":""}]}`,
		`{"launchers":[{"name":"a","url":"javascript:alert(1)"}]}`,
		`{"launchers":[{"name":"a","url":"http://example.com"}]}`,
		`{"launchers":[{"name":"a","url":"https://user@example.com"}]}`,
		`{"launchers":[{"name":"a"},{"name":"A"}]}`,
		`{"launchers":[{"name":"a","steps":"` + strings.Repeat("s", 301) + `"}]}`,
		`{"launchers":[{"name":"` + strings.Repeat("n", 61) + `"}]}`,
		`{"launchers":[` + strings.Repeat(`{"name":"a"},`, 30) + `{"name":"b"}]}`,
	} {
		want(t, p.Do("PUT", "/api/launchers", bad, p.admin), 400)
	}

	want(t, p.Do("PUT", "/api/launchers", `{"launchers":[{"name":" HMCL ","url":"HTTPS://example.com/get","steps":"Drop the file in."}]}`, p.admin), 200)
	if got := p.public(t, code).Launchers; !slices.Equal(got, []Launcher{{"HMCL", "https://example.com/get", "Drop the file in."}}) {
		t.Fatal(got)
	}
	// Kept across a restart.
	if got, changed := openLaunchers(m.DataDir).get(); !changed || !slices.Equal(names(got), []string{"HMCL"}) {
		t.Fatal(got, changed)
	}
	// None at all is a choice too.
	want(t, p.Do("PUT", "/api/launchers", `{"launchers":[]}`, p.admin), 200)
	if got, changed := openLaunchers(m.DataDir).get(); !changed || len(got) != 0 {
		t.Fatal(got, changed)
	}

	w := p.Do("DELETE", "/api/launchers", "", p.admin)
	want(t, w, 200)
	var view struct {
		Launchers []Launcher
		Changed   bool
	}
	must(t, json.Unmarshal(w.Body.Bytes(), &view))
	if view.Changed || !slices.Equal(names(view.Launchers), usual) {
		t.Fatal(w.Body)
	}

	// A file that can't be used is not shown to anyone.
	must(t, os.WriteFile(filepath.Join(m.DataDir, "panel", "launchers.json"), []byte(`[{"name":"x","url":"javascript:1"}]`), 0o600))
	if got, changed := openLaunchers(m.DataDir).get(); changed || !slices.Equal(names(got), usual) {
		t.Fatal(got, changed)
	}
}
