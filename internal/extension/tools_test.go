package extension

import (
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// newTestPlugin makes the starter plugin, then changes its main.go.
func newTestPlugin(t *testing.T, change ...string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "My Plugin")
	must(t, testRelease.newPlugin(dir, io.Discard))
	if len(change) > 0 {
		file := filepath.Join(dir, "main.go")
		b, err := os.ReadFile(file)
		must(t, err)
		for i := 0; i < len(change); i += 2 {
			if !strings.Contains(string(b), change[i]) {
				t.Fatalf("the starter no longer has %q", change[i])
			}
			b = []byte(strings.Replace(string(b), change[i], change[i+1], 1))
		}
		must(t, os.WriteFile(file, b, 0o600))
	}
	return dir
}

func hasProblem(t *testing.T, r *pluginReport, text string) {
	t.Helper()
	for _, p := range r.Problems {
		if strings.Contains(p, text) {
			return
		}
	}
	t.Errorf("no problem saying %q in %q", text, r.Problems)
}

// A new plugin passes its own test and the check, and its package installs.
func TestNewPluginWorks(t *testing.T) {
	dir := newTestPlugin(t)
	if _, err := os.Stat(filepath.Join(dir, "pluginkit", "LICENSE")); err != nil {
		t.Error(err)
	}
	guide, err := os.ReadFile(filepath.Join(dir, "PLUGINS.md"))
	must(t, err)
	if strings.Contains(string(guide), "](LICENSING.md") {
		t.Error("the copied guide links to a file that is not beside it")
	}
	test := exec.Command("go", "test", "./...")
	test.Dir = dir
	if out, err := test.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if r := checkPlugin(dir, io.Discard); len(r.Problems)+len(r.Warnings) > 0 {
		t.Fatal(r.Problems, r.Warnings, r.Log)
	}
	var out strings.Builder
	must(t, testRelease.Command([]string{"pack", dir, "--quick", "--no-check", "--json"}, &out, io.Discard))
	if !strings.Contains(out.String(), `"id":"my-plugin"`) {
		t.Fatal(out.String())
	}
	file := filepath.Join(dir, "dist", "my-plugin.cwplugin")
	if r := checkPlugin(file, io.Discard); len(r.Problems) > 0 {
		t.Fatal(r.Problems, r.Log)
	}

	m, _ := testServer(t)
	p := testPanel(t, m)
	admin := p.MustSetup(t)
	b, err := os.ReadFile(file)
	must(t, err)
	p.AddPlugin(t, admin, b, "abc")
	waitPlugin(t, p, admin, "abc", "my-plugin", "running")
	want(t, p.Do("GET", "/api/servers/abc/plugins/my-plugin/page", "", admin), 200)

	if err := testRelease.newPlugin(dir, io.Discard); err == nil || !strings.Contains(err.Error(), "isn't empty") {
		t.Fatal("wrote into a folder that was not empty:", err)
	}
}

func TestPluginCheckFindsMistakes(t *testing.T) {
	t.Run("manifest", func(t *testing.T) {
		dir := newTestPlugin(t)
		must(t, os.WriteFile(filepath.Join(dir, "plugin.json"),
			[]byte(`{"id":"Bad Id","name":"","version":"1","api":2,"permission":["view"]}`), 0o600))
		r := checkPlugin(dir, io.Discard)
		for _, want := range []string{"its id", "plugin API 2", "its name"} {
			hasProblem(t, r, want)
		}
		if len(r.Warnings) != 1 || !strings.Contains(r.Warnings[0], `"permission"`) {
			t.Error(r.Warnings)
		}
	})
	t.Run("missing program", func(t *testing.T) {
		dir := t.TempDir()
		must(t, os.WriteFile(filepath.Join(dir, "plugin.json"), []byte(
			`{"id":"x","name":"X","version":"1","api":1,"programs":{"`+thisSystem()+`":"bin/x"}}`), 0o600))
		hasProblem(t, checkPlugin(dir, io.Discard), "is missing: put it at bin/x")
	})
	t.Run("page, calls and output", func(t *testing.T) {
		dir := newTestPlugin(t,
			`{Type: "text", Text: "Players on this server are greeted when they join."},`,
			`{Type: "table", Columns: make([]string, 13)}, {Type: "chart"}, {Type: "list", Items: []pluginkit.Item{{Text: "a", URL: "http://example.com"}}},
			{Type: "form", Action: "undeclared"},`,
			`p.Start = func() {`, `p.Start = func() {
		os.Stdout.WriteString("hello\n")
		p.Call("servers.command", map[string]any{"server": "check-server", "command": "say hi"}, nil)
		p.Call("storage.get", map[string]any{"network": "check-server", "key": "a"}, nil)`,
			`"log"`, "\"log\"\n\t\"os\"")
		r := checkPlugin(dir, io.Discard)
		for _, want := range []string{"of its 13 columns", "doesn't know this type", "only https links", `"undeclared"`,
			"the command permission", "network not found", "isn't JSON-RPC"} {
			hasProblem(t, r, want)
		}
	})
	t.Run("does not exit", func(t *testing.T) {
		dir := newTestPlugin(t, "log.Fatal(err)\n\t}\n", "log.Fatal(err)\n\t}\n\tfor {\n\t\ttime.Sleep(time.Hour)\n\t}\n",
			`"strings"`, "\"strings\"\n\t\"time\"")
		hasProblem(t, checkPlugin(dir, io.Discard), "does not exit")
	})
	t.Run("stops on its own", func(t *testing.T) {
		dir := newTestPlugin(t, "p := pluginkit.New()", "log.Fatal(\"broken\")\n\tp := pluginkit.New()")
		hasProblem(t, checkPlugin(dir, io.Discard), "stopped")
	})
}
