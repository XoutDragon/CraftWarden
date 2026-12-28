package fakes

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"testing"
	"time"

	"craftwarden/internal/auth"
	"craftwarden/pluginkit"
)

// plugin is what the test binary does when it is run as a plugin. The mode
// is what the package's "program" holds.
func plugin(mode string) {
	switch mode {
	case "crash":
		fmt.Fprintln(os.Stderr, "crashing on purpose")
		os.Exit(3)
	case "crashonce":
		if _, err := os.Stat("crashed"); err != nil {
			_ = os.WriteFile("crashed", nil, 0o600)
			os.Exit(3)
		}
	case "mute":
		// Reads everything and answers nothing.
		in := bufio.NewScanner(os.Stdin)
		for in.Scan() {
			if strings.Contains(in.Text(), `"shutdown"`) {
				return
			}
		}
		return
	case "flood":
		out := bufio.NewWriter(os.Stdout)
		for i := 0; ; i++ {
			fmt.Fprintf(out, `{"jsonrpc":"2.0","id":%d,"method":"servers.list"}`+"\n", i)
			if out.Flush() != nil {
				return
			}
		}
	case "stubborn":
		// Ignores shutdown and the closed input.
		for {
			time.Sleep(time.Hour)
		}
	case "garbage":
		fmt.Println("this is not JSON")
		fmt.Println(strings.Repeat("x", 3<<20))
		fmt.Println(`{"jsonrpc":"2.0","id":{},"result":1}`)
		fmt.Println(`{"jsonrpc":"2.0","id":1001,"method":"no.such.method"}`)
		fmt.Println(`{"jsonrpc":"2.0","id":1002,"method":"servers.get","params":[1,2]}`)
	}

	p := pluginkit.New()
	say := func(format string, args ...any) { fmt.Fprintf(os.Stderr, format+"\n", args...) }
	p.Added = func(s, n string) {
		say("added %s in %s", s, n)
		if mode == "good" {
			say("published %v", p.Call("site.publish", map[string]any{"server": s, "folder": "site"}, nil))
		}
	}
	p.Removed = func(s, n string) { say("removed %s from %s", s, n) }
	p.Start = func() {
		err := p.Call("events.subscribe", map[string]any{"types": []string{"move", "chat", "join", "leave", "death", "advancement", "start", "stop", "crash", "backup", "update"}}, nil)
		say("subscribed %v", err)
	}
	p.Event = func(e pluginkit.Event) {
		b, _ := json.Marshal(e)
		say("event %s", b)
	}
	script := "<script>alert(1)</script>"
	p.Page = func(network, view string) (pluginkit.Page, error) {
		return pluginkit.Page{Views: []pluginkit.View{{ID: "main", Name: script}}, Blocks: []pluginkit.Block{
			{Type: "text", Text: script},
			{Type: "notice", Text: script, Level: "shout"},
			{Type: "form", Action: "save", Submit: script, Fields: []pluginkit.Field{
				{Name: "n", Label: script, Help: script, Type: "text", Value: script},
				{Name: "token", Label: "Token", Type: "secret", Value: "hunter2", Set: true},
				{Name: "odd", Label: "Odd", Type: "file"},
			}},
			{Type: "table", Columns: []string{script}, Rows: []pluginkit.Row{{Cells: []string{script},
				Buttons: []pluginkit.Button{{Label: script, Action: "save", Values: map[string]any{"a": []int{1}, "b": "c"}}}}}},
			{Type: "list", Items: []pluginkit.Item{
				{Text: script, Detail: script, URL: "javascript:alert(1)"},
				{Text: "plain", URL: "http://example.com/"},
				{Text: "safe", URL: "https://example.com/x"},
				{Text: "who", URL: "https://admin@example.com/"},
			}},
			{Type: "html", Text: script},
		}}, nil
	}
	p.Action = func(a pluginkit.Action) (pluginkit.ActionResult, error) {
		say("action %s on %s by %s %v", a.Action, a.Network, a.User, a.Values)
		if a.Action == "danger" {
			return pluginkit.ActionResult{Error: &pluginkit.FieldError{Field: "n", Message: "no"}}, nil
		}
		return pluginkit.ActionResult{Notice: "done"}, nil
	}
	if err := p.Run(); err != nil {
		say("run: %v", err)
	}
}

// PluginCommand runs a program that PluginPackage made: this test binary, as
// the plugin of that mode.
func PluginCommand(program string, env []string) *exec.Cmd {
	mode, _ := os.ReadFile(program)
	exe, _ := os.Executable()
	cmd := exec.Command(exe)
	cmd.Env = append(env, "FAKE_PLUGIN="+string(mode))
	return cmd
}

// PluginManifest is a plugin.json for the pretend plugin. Without permissions
// it asks to view.
func PluginManifest(id string, perms ...auth.Permission) json.RawMessage {
	if perms == nil {
		perms = []auth.Permission{auth.PermView}
	}
	b, err := json.Marshal(map[string]any{
		"id": id, "name": "Fake " + id, "version": "1.0.0", "api": 1, "description": "", "author": "", "permissions": perms,
		"page":     map[string]any{"name": "Fake", "needs": auth.PermView},
		"actions":  map[string]auth.Permission{"refresh": auth.PermView, "save": auth.PermControl, "danger": auth.PermManage},
		"programs": map[string]string{runtime.GOOS + "-" + runtime.GOARCH: "bin/plugin"},
	})
	if err != nil {
		panic(err)
	}
	return b
}

// PluginPackage is a .cwplugin file with this manifest.
func PluginPackage(t *testing.T, manifest any, mode string) []byte {
	t.Helper()
	b, err := json.Marshal(manifest)
	Must(t, err)
	return ZipOf(t, Entry{Name: "plugin.json", Content: string(b)}, Entry{Name: "bin/plugin", Content: mode})
}
