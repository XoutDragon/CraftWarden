package mcp

import (
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"craftwarden/internal/auth"
	"craftwarden/internal/fakes"
	"craftwarden/internal/paneltest"
	"craftwarden/internal/platform"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// devPanel is a panel with two servers, abc and def, on which plugins are
// developed.
type devPanel struct {
	paneltest.Development
	m *app
}

func newDevPanel(t *testing.T) devPanel {
	t.Helper()
	m, p, admin := pluginPanel(t)
	m.dev.Host.RunAs(fakes.PluginCommand)
	paneltest.Named(t, m.Manager, "def", platform.KindPaper)
	return devPanel{paneltest.Development{Panel: p.Panel, Admin: admin, Folder: t.TempDir()}, m}
}

// agent connects to /mcp as an AI agent does.
func (d devPanel) agent(t *testing.T, token string) *mcp.ClientSession {
	t.Helper()
	server := httptest.NewServer(d.API)
	t.Cleanup(server.Close)
	return agent(t, server.URL, token)
}

// use calls a tool and returns its result as JSON, or what it refused with.
func use(t *testing.T, s *mcp.ClientSession, tool string, args map[string]any) (out string, failed bool) {
	t.Helper()
	return callTool(s, tool, args)
}

func devToolNames(t *testing.T, s *mcp.ClientSession) []string {
	t.Helper()
	return slices.DeleteFunc(toolNames(t, s), func(name string) bool { return !strings.HasPrefix(name, "plugin_") })
}

func waitDevLog(t *testing.T, s *mcp.ClientSession, id, text string) string {
	t.Helper()
	var out string
	for end := time.Now().Add(20 * time.Second); time.Now().Before(end); time.Sleep(time.Second) {
		if out, _ = use(t, s, "plugin_log", map[string]any{"plugin": id}); strings.Contains(out, text) {
			return out
		}
	}
	t.Fatalf("the log never said %q: %s", text, out)
	return ""
}

var everyDevTool = []string{"plugin_guide", "plugin_load", "plugin_log", "plugin_open_page", "plugin_run_action",
	"plugin_send_event", "plugin_status", "plugin_unload"}

func TestPluginDevelopment(t *testing.T) {
	d := newDevPanel(t)
	id, token := d.Token(t, "claude", []auth.Permission{auth.PermDevelop})
	s := d.agent(t, token)
	d.Pack(t, "one.cwplugin", fakes.PluginManifest("one", auth.PermView, auth.PermMessage, auth.PermCommand), "ok")

	// Off: nothing is listed and nothing can be called.
	if names := devToolNames(t, s); len(names) != 0 {
		t.Fatal("listed while off:", names)
	}
	for _, tool := range everyDevTool {
		if out, failed := use(t, s, tool, map[string]any{}); !failed {
			t.Error(tool, "ran while off:", out)
		}
	}
	want(t, d.Enable(t, id, "abc"), 204)
	names := devToolNames(t, s)
	slices.Sort(names)
	if !slices.Equal(names, everyDevTool) {
		t.Fatal(names)
	}
	if out, failed := use(t, s, "plugin_guide", nil); failed || !strings.Contains(out, "Letting an AI agent") || strings.Contains(out, "Untrusted data.") {
		t.Fatal(out)
	}

	// The first load waits for a person, and nothing runs until then.
	out, failed := use(t, s, "plugin_load", map[string]any{"file": "one.cwplugin"})
	if failed || !strings.Contains(out, `"waitingForApproval":true`) {
		t.Fatal(out)
	}
	if d.m.dev.Host.Runs("one") {
		t.Fatal("it ran without approval")
	}
	waiting := d.Pending(t, "one")
	// No token can answer: the panel's routes take a signed-in cookie only.
	r := httptest.NewRequest("POST", "http://localhost:8080/api/plugins/development/approvals/one",
		strings.NewReader(`{"allow":true,"sha256":"`+waiting.SHA256+`"}`))
	r.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	d.ServeHTTP(w, r)
	want(t, w, 401)
	want(t, d.Answer(t, "one", "another build", true), 409)
	want(t, d.Answer(t, "one", waiting.SHA256, true), 204)
	// command is asked for, and the token lacks it; message is the exception.
	if !slices.Equal(waiting.Granted, []auth.Permission{auth.PermView, auth.PermMessage}) {
		t.Fatal(waiting.Granted)
	}
	p, ok := d.m.dev.Host.MayAct("one", "abc")
	if !ok || !slices.Equal(p, waiting.Granted) {
		t.Fatal(p, ok)
	}
	if _, ok := d.m.dev.Host.MayAct("one", "def"); ok {
		t.Fatal("it may act on another server")
	}
	waitDevLog(t, s, "one", "subscribed ")
	if log := waitDevLog(t, s, "one", "added abc"); strings.Contains(log, "added def") {
		t.Fatal(log)
	}

	if out, failed = use(t, s, "plugin_send_event", map[string]any{"plugin": "one", "type": "join", "player": "Alex"}); failed {
		t.Fatal(out)
	}
	waitDevLog(t, s, "one", `Alex`)
	if out, failed = use(t, s, "plugin_open_page", map[string]any{"plugin": "one"}); failed ||
		strings.Contains(out, "hunter2") || !strings.Contains(out, "doesn't know this type") {
		t.Fatal(out)
	}
	if out, failed = use(t, s, "plugin_run_action", map[string]any{"plugin": "one", "action": "save", "values": map[string]any{"n": "x"}}); failed ||
		!strings.Contains(out, "done") {
		t.Fatal(out)
	}
	if _, failed = use(t, s, "plugin_run_action", map[string]any{"plugin": "one", "action": "undeclared"}); !failed {
		t.Fatal("an action plugin.json doesn't list ran")
	}

	// A new build loads without asking; one that asks for more waits again.
	d.Pack(t, "one.cwplugin", fakes.PluginManifest("one", auth.PermView), "ok")
	if out, failed = use(t, s, "plugin_load", map[string]any{"file": "one.cwplugin"}); failed || !strings.Contains(out, `"running"`) {
		t.Fatal(out)
	}
	d.Pack(t, "one.cwplugin", fakes.PluginManifest("one", auth.PermView, auth.PermContent), "ok")
	if out, _ = use(t, s, "plugin_load", map[string]any{"file": "one.cwplugin"}); !strings.Contains(out, `"waitingForApproval":true`) {
		t.Fatal(out)
	}
	sum := d.Pending(t, "one").SHA256
	want(t, d.Answer(t, "one", sum, false), 204)
	if out, failed = use(t, s, "plugin_load", map[string]any{"file": "one.cwplugin"}); !failed || !strings.Contains(out, "refused") {
		t.Fatal(out)
	}
	// The one that was allowed is still running.
	if !d.m.dev.Host.Runs("one") {
		t.Fatal("refusing a new build stopped the old one")
	}

	// It is apart from installed plugins.
	if w := d.Do("GET", "/api/plugins", "", d.Admin); strings.Contains(w.Body.String(), `"one"`) {
		t.Fatal("it is listed as installed")
	}
	if _, err := os.Stat(filepath.Join(d.m.DataDir, "plugins", "one")); err == nil {
		t.Fatal("it is stored with installed plugins")
	}

	// Turning it off stops it and moves it to the trash.
	want(t, d.Do("DELETE", "/api/plugins/development", "", d.Admin), 204)
	if d.m.dev.Host.Runs("one") || len(devToolNames(t, s)) != 0 {
		t.Fatal("still on")
	}
	if _, err := os.Stat(filepath.Join(d.m.DataDir, "development", "plugins", "one")); err == nil {
		t.Fatal("its program is still there")
	}
	trash, _ := filepath.Glob(filepath.Join(d.m.DataDir, "trash", "*-plugin-development", "plugins", "one"))
	if len(trash) != 1 {
		t.Fatal(trash)
	}
	audit, err := os.ReadFile(filepath.Join(d.m.DataDir, "panel", "audit.log"))
	must(t, err)
	for _, text := range []string{"plugin development load", sum, "plugin_run_action", "plugin_send_event", "approvals"} {
		if !strings.Contains(string(audit), text) {
			t.Error("the audit log lacks", text)
		}
	}
}

func TestPluginDevelopmentRefuses(t *testing.T) {
	d := newDevPanel(t)
	id, token := d.Token(t, "claude", []auth.Permission{auth.PermDevelop}, "abc")
	plain, plainToken := d.Token(t, "other", []auth.Permission{auth.PermControl})
	_, secondToken := d.Token(t, "second", []auth.Permission{auth.PermDevelop})

	// Who and where.
	want(t, d.Enable(t, plain, "abc"), 400)
	want(t, d.Enable(t, id, "def"), 400)
	want(t, d.Enable(t, id, "nothing"), 400)
	want(t, d.Enable(t, id, "abc"), 204)
	for _, tok := range []string{plainToken, secondToken} {
		s := d.agent(t, tok)
		if len(devToolNames(t, s)) != 0 {
			t.Fatal("listed for another token")
		}
		if _, failed := use(t, s, "plugin_status", nil); !failed {
			t.Fatal("another token could call it")
		}
	}

	s := d.agent(t, token)
	for _, name := range []string{"../x.cwplugin", "/etc/passwd", "sub/x.cwplugin", "x.zip", "missing.cwplugin"} {
		if _, failed := use(t, s, "plugin_load", map[string]any{"file": name}); !failed {
			t.Error("loaded", name)
		}
	}
	d.Pack(t, "d.cwplugin", fakes.PluginManifest("discord"), "ok")
	if out, failed := use(t, s, "plugin_load", map[string]any{"file": "d.cwplugin"}); !failed || !strings.Contains(out, "comes with CraftWarden") {
		t.Fatal(out)
	}
	d.AddPlugin(t, d.Admin, fakes.PluginPackage(t, fakes.PluginManifest("real"), "ok"), "abc")
	d.Pack(t, "r.cwplugin", fakes.PluginManifest("real"), "ok")
	if out, failed := use(t, s, "plugin_load", map[string]any{"file": "r.cwplugin"}); !failed || !strings.Contains(out, "already installed") {
		t.Fatal(out)
	}
	d.m.dev.UseUpLoads()
	if out, failed := use(t, s, "plugin_load", map[string]any{"file": "d.cwplugin"}); !failed || !strings.Contains(out, "in an hour") {
		t.Fatal(out)
	}
}

// Development ends when its time or its token runs out, and with the panel.
func TestPluginDevelopmentEnds(t *testing.T) {
	d := newDevPanel(t)
	id, token := d.Token(t, "claude", []auth.Permission{auth.PermDevelop})
	s := d.agent(t, token)
	start := func() {
		t.Helper()
		want(t, d.Enable(t, id, "abc"), 204)
		d.Pack(t, "one.cwplugin", fakes.PluginManifest("one"), "ok")
		if out, failed := use(t, s, "plugin_load", map[string]any{"file": "one.cwplugin"}); failed {
			t.Fatal(out)
		}
		want(t, d.Answer(t, "one", d.Pending(t, "one").SHA256, true), 204)
		waitDevLog(t, s, "one", "added abc")
	}
	gone := func() {
		t.Helper()
		if _, ok := d.m.dev.Host.MayAct("one", "abc"); ok {
			t.Fatal("the plugin may still act")
		}
		if len(devToolNames(t, s)) != 0 {
			t.Fatal("tools still listed")
		}
		for end := time.Now().Add(20 * time.Second); d.m.dev.Host.Runs("one"); time.Sleep(20 * time.Millisecond) {
			if time.Now().After(end) {
				t.Fatal("the plugin is still running")
			}
		}
	}

	start()
	d.m.dev.Expire()
	gone()

	start() // approval is asked for again
	d.m.dev.TurnOff()
	gone()

	// A restart: a new panel on the same data has development off, and what was
	// left is in the trash.
	start()
	left := filepath.Join(d.m.DataDir, "development", "plugins", "one")
	if _, err := os.Stat(left); err != nil {
		t.Fatal(err)
	}
	again, err := openApp(d.m.DataDir)
	must(t, err)
	t.Cleanup(func() { again.Close(5 * time.Second) })
	if again.dev.View().On {
		t.Fatal("still on after a restart")
	}
	if _, err := os.Stat(left); err == nil {
		t.Fatal("left behind")
	}

	// Deleting the test server ends it, as does revoking the token.
	d.m.dev.TurnOff()
	start()
	want(t, d.Do("DELETE", "/api/tokens/"+id, "", d.Admin), 204)
	if d.m.dev.View().On {
		t.Fatal("still on with a revoked token")
	}
	if _, ok := d.m.dev.Host.MayAct("one", "abc"); ok {
		t.Fatal("the plugin may still act")
	}
}
