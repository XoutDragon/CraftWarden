package main

// A stand-in for CraftWarden, and one for BlueMap: this test program, run as
// Java would be.

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"craftwarden/pluginkit"
)

func TestMain(m *testing.M) {
	if len(os.Args) > 3 && strings.HasPrefix(os.Args[1], "-Xmx") {
		os.Exit(fakeBlueMap(os.Args))
	}
	os.Exit(m.Run())
}

// fakeBlueMap makes the files BlueMap would, from the settings it is given.
func fakeBlueMap(args []string) int {
	config := args[slices.Index(args, "-c")+1]
	read := func(name string) string {
		b, _ := os.ReadFile(filepath.Join(config, name))
		return string(b)
	}
	if !strings.Contains(read("core.conf"), "accept-download: true") {
		return 2
	}
	found := regexp.MustCompile(`webroot: (".*")`).FindStringSubmatch(read("webapp.conf"))
	var web string
	_ = json.Unmarshal([]byte(found[1]), &web)
	put := func(name, text string) {
		path := filepath.Join(web, name)
		_ = os.MkdirAll(filepath.Dir(path), 0o700)
		_ = os.WriteFile(path, []byte(text), 0o600)
	}
	if slices.Contains(args, "-g") {
		put("index.html", "<html><head><title>BlueMap</title></head></html>")
	}
	maps, _ := os.ReadDir(filepath.Join(config, "maps"))
	for _, m := range maps {
		id := strings.TrimSuffix(m.Name(), ".conf")
		put("maps/"+id+"/settings.json", "{}")
		fmt.Printf("[12:00:00 INFO] updating map '%s': 47.232%% (ETA: 12 seconds)\n", id)
	}
	mode, _ := os.ReadFile(filepath.Join(filepath.Dir(config), "..", "..", "mode"))
	switch string(mode) {
	case "fail":
		fmt.Println("[12:00:00 ERROR] The world is broken")
		return 1
	case "short":
		time.Sleep(500 * time.Millisecond)
	case "slow":
		time.Sleep(time.Minute)
	}
	return 0
}

type fakePanel struct {
	t       *testing.T
	m       *mapper
	send    func(v any)
	mu      sync.Mutex
	servers map[string]map[string]any
	folders map[string]string
	storage map[string]json.RawMessage
	sites   map[string]string
	next    int
	answers map[int]chan json.RawMessage
}

// newPanel runs the plugin with one server, "one", which has a world.
func newPanel(t *testing.T, kinds ...string) *fakePanel {
	t.Chdir(t.TempDir())
	jar := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, "a jar") }))
	t.Cleanup(jar.Close)
	toPlugin, in := io.Pipe()
	out, fromPlugin := io.Pipe()
	p := pluginkit.NewOn(toPlugin, fromPlugin)
	m := newMapper(p)
	m.jarURL, m.jarSum = jar.URL, sumOf([]byte("a jar"))
	m.java, _ = os.Executable()
	m.look = 20 * time.Millisecond
	f := &fakePanel{t: t, m: m, servers: map[string]map[string]any{}, folders: map[string]string{}, storage: map[string]json.RawMessage{},
		sites: map[string]string{}, answers: map[int]chan json.RawMessage{}}
	var writing sync.Mutex
	f.send = func(v any) {
		b, _ := json.Marshal(v)
		writing.Lock()
		defer writing.Unlock()
		_, _ = in.Write(append(b, '\n'))
	}
	p.Start, p.Added, p.Removed, p.PageFor, p.Action = m.start, m.added, m.removed, m.page, m.action
	go f.serve(out)
	ended := make(chan struct{})
	go func() { _ = p.Run(); m.close(); close(ended) }()
	t.Cleanup(func() {
		in.Close()
		select {
		case <-ended:
		case <-time.After(10 * time.Second):
			t.Error("it did not end")
		}
	})
	for _, id := range append([]string{"one"}, kinds...) {
		f.folders[id] = t.TempDir()
		f.servers[id] = map[string]any{"id": id, "name": "Server " + id, "kind": "vanilla", "version": "1.21.8", "state": "stopped", "job": nil}
		region(t, f.folders[id], "world", ".")
		f.send(map[string]any{"jsonrpc": "2.0", "method": "server.added", "params": map[string]string{"server": id, "network": "net"}})
	}
	f.wait("the servers", func() bool { m.mu.Lock(); defer m.mu.Unlock(); return len(m.worlds) == len(f.folders) })
	return f
}

// region gives a world a piece of a dimension.
func region(t *testing.T, server, world, dimension string) {
	t.Helper()
	dir := filepath.Join(server, world, filepath.FromSlash(dimension), "region")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{filepath.Join(server, world, "level.dat"), filepath.Join(dir, "r.0.0.mca")} {
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func (f *fakePanel) serve(out io.Reader) {
	in := json.NewDecoder(out)
	for {
		var m struct {
			ID     int
			Method string
			Params struct {
				Server, Network, Key, Folder string
				Value                        json.RawMessage
			}
			Result json.RawMessage
			Error  *pluginkit.Error
		}
		if in.Decode(&m) != nil {
			return
		}
		f.mu.Lock()
		if m.Method == "" {
			if m.Error != nil {
				f.t.Error(m.Error)
			}
			f.answers[m.ID] <- m.Result
			f.mu.Unlock()
			continue
		}
		var result any = struct{}{}
		switch m.Method {
		case "servers.get":
			result = f.servers[m.Params.Server]
		case "servers.list":
			list := []any{}
			for _, id := range []string{"one", "two"} {
				if s := f.servers[id]; s != nil {
					list = append(list, s)
				}
			}
			result = list
		case "servers.files":
			result = map[string]string{"folder": f.folders[m.Params.Server]}
		case "site.publish":
			f.sites[m.Params.Server] = m.Params.Folder
		case "storage.get":
			result = map[string]json.RawMessage{"value": f.storage[m.Params.Network+"/"+m.Params.Key]}
		case "storage.set":
			f.storage[m.Params.Network+"/"+m.Params.Key] = m.Params.Value
		}
		f.mu.Unlock()
		go f.send(map[string]any{"jsonrpc": "2.0", "id": m.ID, "result": result})
	}
}

func ask[T any](f *fakePanel, method string, params any) T {
	f.t.Helper()
	answer := make(chan json.RawMessage, 1)
	f.mu.Lock()
	f.next++
	id := f.next
	f.answers[id] = answer
	f.mu.Unlock()
	f.send(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params})
	var out T
	select {
	case b := <-answer:
		if err := json.Unmarshal(b, &out); err != nil {
			f.t.Error(err)
		}
	case <-time.After(5 * time.Second):
		f.t.Fatal(method + " was not answered")
	}
	return out
}

func (f *fakePanel) act(action, server string, values map[string]any) pluginkit.ActionResult {
	f.t.Helper()
	return ask[pluginkit.ActionResult](f, "page.action", pluginkit.Action{Network: "net", Server: "one", View: server, Action: action, Values: values, User: "Steve"})
}

func (f *fakePanel) page(server string, can ...string) string {
	f.t.Helper()
	b, _ := json.Marshal(ask[pluginkit.Page](f, "page.get", pluginkit.PageRequest{Network: "net", Server: server, Can: can}))
	return string(b)
}

func (f *fakePanel) site(server string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.sites[server]
}

func (f *fakePanel) wait(what string, ok func() bool) {
	f.t.Helper()
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		if ok() {
			return
		}
	}
	f.t.Fatalf("waited too long for %s", what)
}

func form(change ...any) map[string]any {
	out := map[string]any{"on": true, "map-overworld": true, "area": "500", "often": "60", "speed": "gentle", "x": 0, "z": 0}
	for i := 0; i < len(change); i += 2 {
		out[change[i].(string)] = change[i+1]
	}
	return out
}

func (f *fakePanel) accept() { f.act("accept", "one", map[string]any{"agree": true}) }

func TestNothingBeforeTheAgreement(t *testing.T) {
	f := newPanel(t)
	if out := f.act("save", "one", form()); out.Error == nil {
		t.Error("turned on without the agreement")
	}
	if out := f.act("accept", "one", map[string]any{}); out.Error == nil {
		t.Error("agreed without the switch")
	}
	if p := f.page("one", "view", "manage"); !strings.Contains(p, "minecraft.net/eula") || strings.Contains(p, `"save"`) {
		t.Errorf("page %s", p)
	}
	if p := f.page("one", "view"); strings.Contains(p, "accept") {
		t.Errorf("a viewer was asked to agree: %s", p)
	}
	// Even with settings from before, nothing is fetched or written.
	time.Sleep(100 * time.Millisecond)
	if _, err := os.Stat("servers"); err == nil {
		t.Error("something was drawn")
	}
	f.accept()
	var got agreement
	f.mu.Lock()
	_ = json.Unmarshal(f.storage["/agreed"], &got)
	f.mu.Unlock()
	if got.By != "Steve" || got.Time.IsZero() {
		t.Errorf("stored %+v", got)
	}
}

func TestDrawing(t *testing.T) {
	f := newPanel(t, "two")
	region(t, f.folders["two"], "world", "DIM-1")
	f.accept()
	if out := f.act("save", "two", form("map-nether", true, "x", 800)); out.Error != nil {
		t.Fatal(out.Error)
	}
	f.wait("the map", func() bool { return f.site("two") == "servers/two/web" })
	f.wait("its record", func() bool { _, err := os.Stat("servers/two/state.json"); return err == nil })
	if f.site("one") != "" {
		t.Error("the other server has a map too")
	}
	index, _ := os.ReadFile("servers/two/web/index.html")
	if strings.Count(string(index), pageScriptTag) != 1 {
		t.Errorf("index.html: %s", index)
	}
	conf, _ := os.ReadFile("servers/two/config/maps/nether.conf")
	for _, part := range []string{"min-x: -28, max-x: 228", "subtract: true", `"minecraft:the_nether"`} {
		if !strings.Contains(string(conf), part) {
			t.Errorf("no %s in %s", part, conf)
		}
	}
	core, _ := os.ReadFile("servers/two/config/core.conf")
	if !strings.Contains(string(core), "metrics: false") {
		t.Error("BlueMap would report to its author")
	}
	viewer := f.page("two", "view")
	if !strings.Contains(viewer, `"type":"site","server":"two"`) || strings.Contains(viewer, "form") {
		t.Errorf("a viewer's page: %s", viewer)
	}
	if !strings.Contains(viewer, `"view":"two"`) {
		t.Error("the page is not of the server whose tab was opened")
	}

	// A map no longer chosen is deleted.
	f.act("save", "two", form())
	f.wait("the Nether to go", func() bool { _, err := os.Stat("servers/two/web/maps/nether"); return os.IsNotExist(err) })
	f.wait("the drawing", func() bool { return strings.Contains(f.page("two", "manage"), "Draw now") })
	f.act("save", "two", form("on", false))
	f.wait("the map to be hidden", func() bool { return f.site("two") == "" })
	f.act("delete", "two", nil)
	f.wait("the files to go", func() bool { _, err := os.Stat("servers/two"); return os.IsNotExist(err) })
}

func TestDrawingThatFails(t *testing.T) {
	f := newPanel(t)
	_ = os.WriteFile("mode", []byte("fail"), 0o600)
	f.accept()
	f.act("save", "one", form())
	f.wait("the problem", func() bool { return strings.Contains(f.page("one", "manage"), "The world is broken") })
}

// An update moves the server's folder, so BlueMap has to let go of it.
func TestBusyServer(t *testing.T) {
	f := newPanel(t)
	_ = os.WriteFile("mode", []byte("slow"), 0o600)
	f.accept()
	f.act("save", "one", form())
	drawing := func() bool { f.m.mu.Lock(); defer f.m.mu.Unlock(); return f.m.worlds["one"].stop != nil }
	f.wait("the map", func() bool { return f.site("one") != "" })
	f.mu.Lock()
	f.servers["one"]["job"] = map[string]any{"kind": "update"}
	f.mu.Unlock()
	f.wait("the drawing to stop", func() bool { return !drawing() })
	if strings.Contains(f.page("one", "manage"), "failed") {
		t.Error("that was shown as a failure")
	}
}

func TestSettingsAreChecked(t *testing.T) {
	f := newPanel(t)
	f.accept()
	for field, value := range map[string]any{"area": "7", "often": "1", "speed": "ludicrous", "x": 1.5, "z": 1e12, "map-overworld": false} {
		if out := f.act("save", "one", form(field, value)); out.Error == nil || out.Error.Field != field {
			t.Errorf("%s %v: %+v", field, value, out)
		}
	}
	if out := f.act("save", "elsewhere", form()); out.Error == nil {
		t.Error("changed a server that isn't there")
	}
}

func TestFindDimensions(t *testing.T) {
	names := func(dir string) string {
		out := []string{}
		for _, d := range findDimensions(dir) {
			out = append(out, d.ID+"="+d.Key)
		}
		return strings.Join(out, " ")
	}
	old := t.TempDir()
	region(t, old, "world", ".")
	region(t, old, "world", "DIM-1")
	region(t, old, "world", "DIM1")
	region(t, old, "world", "dimensions/twilightforest/twilight_forest")
	if got := names(old); got != "overworld=minecraft:overworld nether=minecraft:the_nether the_end=minecraft:the_end twilightforest_twilight_forest=twilightforest:twilight_forest" {
		t.Errorf("vanilla: %s", got)
	}
	paper := t.TempDir()
	must(t, os.WriteFile(filepath.Join(paper, "server.properties"), []byte("level-name=my [old] world\n"), 0o600))
	region(t, paper, "my [old] world_nether", "DIM-1")
	region(t, paper, "my [old] world", ".")
	region(t, paper, "creative", ".")
	region(t, paper, "my [old] world", "dimensions/a/b")
	if got := names(paper); got != "overworld=minecraft:overworld a_b=a:b nether=minecraft:the_nether creative=minecraft:overworld" {
		t.Errorf("Paper: %s", got)
	}
	// From Minecraft 26 every dimension has a folder.
	now := t.TempDir()
	region(t, now, "world", "dimensions/minecraft/overworld")
	region(t, now, "world", "dimensions/minecraft/the_nether")
	if got := names(now); got != "overworld=minecraft:overworld nether=minecraft:the_nether" {
		t.Errorf("26: %s", got)
	}
	if got := names(t.TempDir()); got != "" {
		t.Errorf("nothing: %s", got)
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestDamagedDownload(t *testing.T) {
	f := newPanel(t)
	f.m.jarSum = "00"
	f.accept()
	f.act("save", "one", form())
	f.wait("the problem", func() bool { return strings.Contains(f.page("one", "manage"), "not the expected file") })
	if _, err := os.Stat("bluemap-" + blueMapVersion + ".jar"); err == nil {
		t.Error("the file was kept")
	}
}

// What is left out has to go at once, also while the server or this plugin is
// busy with something else and no drawing can start.
func TestLeavingOutHidesAtOnce(t *testing.T) {
	f := newPanel(t)
	region(t, f.folders["one"], "world", "DIM-1")
	f.accept()
	have := func(id string) bool { _, err := os.Stat("servers/one/web/maps/" + id); return err == nil }
	busy := func(job any) { f.mu.Lock(); f.servers["one"]["job"] = job; f.mu.Unlock() }
	drawn := func() bool {
		f.m.mu.Lock()
		w := f.m.worlds["one"]
		done := w.stop == nil && w.shown && slices.Equal(w.record.Areas, []area{w.set.area()})
		f.m.mu.Unlock()
		return done && have("overworld")
	}
	f.act("save", "one", form("map-nether", true, "area", "1000"))
	f.wait("the map", func() bool { return drawn() && have("nether") })

	busy(map[string]any{"kind": "update"})
	f.act("save", "one", form("area", "1000"))
	if have("nether") && f.site("one") != "" {
		t.Error("the Nether can still be seen")
	}
	f.wait("the rest to be back", func() bool { return f.site("one") != "" })
	if have("nether") {
		t.Error("the Nether is back too")
	}

	f.act("save", "one", form("area", "2500"))
	if f.site("one") == "" {
		t.Error("a larger area hid the map")
	}
	for _, change := range [][]any{{"area", "500"}, {"area", "1000", "x", 300}} {
		busy(nil)
		f.act("save", "one", form("area", "1000"))
		f.wait("the map", drawn)
		busy(map[string]any{"kind": "update"})
		f.act("save", "one", form(change...))
		if f.site("one") != "" {
			t.Errorf("%v: the old area can still be seen", change)
		}
		f.wait("the old area to go", func() bool { return !have("overworld") })
	}
	busy(nil)
	f.act("draw", "one", nil)
	f.wait("the new map", drawn)
}

// A drawing that was stopped may have left more than the last whole one had.
func TestAreas(t *testing.T) {
	all, small := area{}, area{500, 0, 0}
	for _, c := range []struct {
		a, b area
		want bool
	}{{all, all, true}, {all, small, true}, {small, all, false}, {small, small, true}, {area{1000, 500, -500}, small, true},
		{area{1000, 501, 0}, small, false}, {small, area{500, 0, 1}, false}} {
		if c.a.holds(c.b) != c.want {
			t.Errorf("%v holds %v: not %v", c.a, c.b, c.want)
		}
	}
	if r := (record{Areas: []area{small, {1000, 0, 0}}}); !r.tooMuch(settings{Radius: 500}) || r.tooMuch(settings{Radius: 1000}) {
		t.Error("tooMuch")
	}
}

// Whoever saves or presses Draw now just as a drawing ends waits for nothing.
func TestNewsDuringATurn(t *testing.T) {
	m := newMapper(pluginkit.New())
	for name, during := range map[string]func(*world){"saved": func(w *world) { w.change++ }, "pressed": func(w *world) { w.asked = true }} {
		for _, err := range []error{errStopped, errBusy, errors.New("broken")} {
			w := &world{}
			during(w)
			m.fail(w, err, 0, false)
			if !w.next.IsZero() || w.problem != "" {
				t.Errorf("%s, %v: %+v", name, err, w)
			}
		}
	}
	w := &world{}
	m.fail(w, errors.New("broken"), 0, false)
	if w.next.IsZero() || w.problem == "" {
		t.Error("a failure is not kept")
	}
}

// Pressing Draw now while it draws draws once more after that.
func TestDrawNowWhileDrawing(t *testing.T) {
	f := newPanel(t)
	_ = os.WriteFile("mode", []byte("short"), 0o600)
	f.accept()
	f.act("save", "one", form("often", "0"))
	began := func() time.Time { f.m.mu.Lock(); defer f.m.mu.Unlock(); return f.m.worlds["one"].record.Drawn }
	f.wait("the drawing", func() bool { return f.site("one") != "" })
	if !began().IsZero() {
		t.Fatal("the drawing has ended already")
	}
	f.act("draw", "one", nil)
	f.wait("the first to end", func() bool { return !began().IsZero() })
	first := began()
	f.wait("another", func() bool { return began().After(first) })
}
