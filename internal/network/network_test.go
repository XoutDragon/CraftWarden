package network

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"craftwarden/internal/auth"
	"craftwarden/internal/backup"
	"craftwarden/internal/content"
	"craftwarden/internal/fakes"
	"craftwarden/internal/platform"
	"craftwarden/internal/server"
	"craftwarden/pluginkit"
)

func link(t *testing.T, m *app, a, b *server.Server) {
	t.Helper()
	must(t, m.networks.join(a.ID(), b.ID(), joinChoice{}, false))
}

func prop(t *testing.T, s *server.Server, key string) string {
	t.Helper()
	props, err := platform.ReadProperties(s.PropsPath())
	must(t, err)
	return platform.GetProp(props, key, "<unset>")
}

func closed(t *testing.T, s *server.Server) {
	t.Helper()
	if prop(t, s, "online-mode") != "false" || prop(t, s, "server-ip") != "127.0.0.1" ||
		prop(t, s, "server-port") != strconv.Itoa(s.Config().Link.Port) {
		t.Fatalf("%s is not closed: %v", s.Config().Name, read(t, s, "server.properties"))
	}
}

func opened(t *testing.T, s *server.Server) {
	t.Helper()
	if s.Config().Link != nil || prop(t, s, "online-mode") != "true" || prop(t, s, "server-ip") != "" {
		t.Fatalf("%s is not open again: %v", s.Config().Name, read(t, s, "server.properties"))
	}
}

func TestOneWorldHasNoProxy(t *testing.T) {
	m, a, _ := twoWorlds(t)
	before := tree(t, a.FilesDir())
	startRunning(t, a)
	must(t, a.Stop(false))
	waitState(t, a, server.StateStopped)
	after := tree(t, a.FilesDir())
	for _, name := range []string{"server.properties", "config/paper-global.yml"} {
		if before[name] != after[name] {
			t.Errorf("%s changed: %q", name, after[name])
		}
	}
	if a.Config().Link != nil || a.Config().NetworkID != "" || len(m.networks.Proxies()) != 0 {
		t.Errorf("%+v", a.Config())
	}
	if err := m.networks.StartNetwork(a.ID()); err == nil {
		t.Error("started a network of one world")
	}
}

func TestLinkAndRemoveAWorld(t *testing.T) {
	m, a, b := twoWorlds(t)
	public, own := a.View().Port, b.View().Port
	link(t, m, a, b)

	closed(t, a)
	closed(t, b)
	secret, err := m.networks.secret(a.ID())
	must(t, err)
	for _, s := range []*server.Server{a, b} {
		if s.Config().Link.Port == public || s.Config().Link.Port == own {
			t.Errorf("%s still listens where players connect", s.Config().Name)
		}
	}
	f := m.networks.netFile(a.ID())
	if f.Port != public || !slices.Equal(f.Order, []string{a.ID(), b.ID()}) || f.Worlds[b.ID()].Short != "creative" {
		t.Fatalf("%+v", f)
	}
	// The secret is written only as a world starts.
	startRunning(t, a)
	if got := read(t, a, paperGlobal); !strings.Contains(got, "enabled: true") || !strings.Contains(got, secret) {
		t.Fatal(got)
	}
	if strings.Contains(console(a), secret) {
		t.Fatal("the console shows the secret")
	}
	// Nor if the server itself prints it.
	must(t, a.Command("say "+secret))
	waitFor(t, "the echo", func() bool { return strings.Contains(console(a), "say ") })
	if strings.Contains(console(a), secret) {
		t.Fatal("the console shows the secret")
	}
	view, err := json.Marshal([]any{m.networks.Networks(auth.Principal{Permissions: []auth.Permission{auth.PermManage}}), a.View()})
	must(t, err)
	if strings.Contains(string(view), secret) {
		t.Fatal(string(view))
	}
	must(t, a.Stop(false))
	waitState(t, a, server.StateStopped)

	// The settings that keep it closed can't be changed.
	for _, key := range []string{"online-mode", "server-ip", "server-port"} {
		if err := a.SetProperties([]platform.Property{{Key: key, Value: "true"}}); err == nil {
			t.Errorf("changed %s", key)
		}
	}
	if err := m.Delete(b.ID()); err == nil {
		t.Fatal("deleted a world that is in a network")
	}

	// Edited by hand, they are put back before it starts.
	write(t, b, "server.properties", "online-mode=true\nserver-ip=\nserver-port=1\nonline-mode=true\n")
	write(t, b, paperGlobal, "proxies:\n  velocity:\n    enabled: false\n")
	startRunning(t, b)
	closed(t, b)
	if !strings.Contains(read(t, b, paperGlobal), secret) {
		t.Fatal(read(t, b, paperGlobal))
	}
	must(t, b.Stop(false))
	waitState(t, b, server.StateStopped)

	// A layout that can't be edited safely stops the start.
	write(t, b, paperGlobal, "{proxies: {}}\n")
	if err := b.Start(); err == nil {
		waitFor(t, "a refusal", func() bool { up, _ := b.Running(); return !up })
		if strings.Contains(console(b), "Done (") && strings.Count(console(b), "Done (") > 1 {
			t.Fatal("started open")
		}
	}
	write(t, b, paperGlobal, "")

	// Removing the second world gives both their settings back.
	must(t, m.networks.leave(a.ID(), b.ID(), nil))
	opened(t, a)
	opened(t, b)
	if a.View().Port != public || prop(t, a, "server-port") != strconv.Itoa(public) {
		t.Errorf("%s did not get the network's port back: %d", a.Config().Name, a.View().Port)
	}
	if b.View().Port != own {
		t.Errorf("%s has port %d, had %d", b.Config().Name, b.View().Port, own)
	}
	if read(t, b, "world/level.dat") != "the world of Creative" {
		t.Error("the world changed")
	}
	if m.networks.netFile(a.ID()) != nil || m.Hooks.NetworkOf(b.ID()) == a.ID() || strings.Contains(read(t, a, paperGlobal), secret) {
		t.Error("the network is still there")
	}
	if _, err := os.Stat(m.networks.secretPath(a.ID())); err == nil {
		t.Error("the secret is still there")
	}
}

func TestWhatCannotBeLinked(t *testing.T) {
	m, a, b := twoWorlds(t)
	for name, change := range map[string]func(s *server.Server){
		"vanilla":         func(s *server.Server) { change(t, s, func(c *server.Config) { c.Kind = platform.KindVanilla }) },
		"an old version":  func(s *server.Server) { change(t, s, func(c *server.Config) { c.Version = "1.18.2" }) },
		"another version": func(s *server.Server) { change(t, s, func(c *server.Config) { c.Version = "1.21.4" }) },
		"account checks off": func(s *server.Server) {
			must(t, s.SetProperties([]platform.Property{{Key: "online-mode", Value: "false"}}))
		},
		"Geyser added by hand": func(s *server.Server) { write(t, s, "plugins/Geyser-Spigot.jar", "x") },
		"running":              func(s *server.Server) { s.Inside(func(in server.Inside) { *in.State = server.StateRunning }) },
	} {
		s := linkable(t, m.Manager, "ccc", "Other", platform.KindPaper, "1.21.8")
		change(s)
		if err := m.networks.join(a.ID(), s.ID(), joinChoice{}, false); err == nil {
			t.Errorf("linked a server with %s", name)
		}
		if a.Config().Link != nil || m.networks.netFile(a.ID()) != nil || s.Config().Link != nil {
			t.Fatalf("%s left something behind", name)
		}
		must(t, os.RemoveAll(s.Dir))
		m.Drop("ccc")
	}
	link(t, m, a, b)
	if err := m.networks.join(a.ID(), b.ID(), joinChoice{}, false); err == nil {
		t.Error("linked a world twice")
	}
}

func TestStartAndStopANetwork(t *testing.T) {
	m, a, b := twoWorlds(t)
	public := a.View().Port
	link(t, m, a, b)
	secret, err := m.networks.secret(a.ID())
	must(t, err)
	up := func() {
		t.Helper()
		must(t, m.networks.StartNetwork(a.ID()))
		waitFor(t, "the proxy", func() bool {
			_, state := m.networks.proxy(a.ID()).Running()
			return state == server.StateRunning
		})
	}
	up()
	p := m.networks.proxy(a.ID())
	config := read(t, p, "velocity.toml")
	for _, want := range []string{`bind = "0.0.0.0:` + strconv.Itoa(public) + `"`, "online-mode = true", `player-info-forwarding-mode = "modern"`,
		`"survival" = "127.0.0.1:` + strconv.Itoa(a.Config().Link.Port), `try = ["survival"]`} {
		if !strings.Contains(config, want) {
			t.Errorf("velocity.toml lacks %q:\n%s", want, config)
		}
	}
	if strings.Contains(config, secret) || read(t, p, "forwarding.secret") != secret {
		t.Error("the secret is not where it belongs")
	}
	if strings.Contains(console(p), secret) {
		t.Error("the proxy's console shows the secret")
	}
	if strings.Contains(read(t, p, "server.properties"), "management-server-") {
		t.Error("the proxy was given Minecraft's management settings")
	}
	if err := m.networks.join(a.ID(), linkable(t, m.Manager, "ccc", "Third", platform.KindPaper, "1.21.8").ID(), joinChoice{}, false); err == nil {
		t.Error("linked a world while the proxy was running")
	}

	before := *a.View().StartedAt
	must(t, m.networks.RestartNetwork(a.ID()))
	waitFor(t, "the restart", func() bool { return !m.networks.busy(a.ID()) })
	waitState(t, p, server.StateRunning)
	if again := a.View().StartedAt; again == nil || !again.After(before) {
		t.Error("the first world did not start anew")
	}

	must(t, m.networks.StopNetwork(a.ID()))
	waitFor(t, "the stop", func() bool { return !m.networks.busy(a.ID()) })
	for _, s := range []*server.Server{p, a, b} {
		if running, _ := s.Running(); running {
			t.Errorf("%s is still running", s.Config().Name)
		}
	}

	// A proxy that crashes is about to come back, so the network counts as
	// running, and stopping it is what keeps the proxy off.
	up()
	must(t, p.Command("crash"))
	waitState(t, p, server.StateCrashed)
	if !p.ComingBack() || m.networks.StartNetwork(a.ID()) == nil {
		t.Error("the crashed proxy is not waited for")
	}
	must(t, m.networks.StopNetwork(a.ID()))
	waitFor(t, "the stop", func() bool { return !m.networks.busy(a.ID()) })
	if p.ComingBack() {
		t.Error("the proxy starts again in a stopped network")
	}

	// Stopping the panel leaves no proxy behind.
	up()
	m.Close(5 * time.Second)
	if running, _ := p.Running(); running {
		t.Error("the proxy outlived the panel")
	}
}

func TestRestoreNeverOpensALinkedWorld(t *testing.T) {
	m, a, b := twoWorlds(t)
	open := backUp(t, backupsOf(a), backup.ReasonManual)
	link(t, m, a, b)
	linked := backUp(t, backupsOf(a), backup.ReasonManual)
	secret, err := m.networks.secret(a.ID())
	must(t, err)
	z, err := zip.OpenReader(filepath.Join(backupDir(a), linked.ID+".zip"))
	must(t, err)
	for _, f := range z.File {
		in, err := f.Open()
		must(t, err)
		body, err := io.ReadAll(in)
		must(t, err)
		in.Close()
		if f.Name == "network.json" && strings.Contains(string(body), secret) {
			t.Error("the backup's network record holds the secret")
		}
	}
	z.Close()

	// A backup from before it was linked brings open settings.
	restore(t, backupsOf(a), open.ID)
	if a.Config().Link == nil {
		t.Fatal("restoring took it out of the network")
	}
	startRunning(t, a)
	closed(t, a)
	must(t, a.Stop(false))
	waitState(t, a, server.StateStopped)

	// One from while it was linked opens properly once it has left.
	must(t, m.networks.leave(a.ID(), a.ID(), nil))
	opened(t, a)
	restore(t, backupsOf(a), linked.ID)
	opened(t, a)
	if strings.Contains(read(t, a, paperGlobal), secret) || strings.Contains(read(t, a, paperGlobal), "enabled: true") {
		t.Error(read(t, a, paperGlobal))
	}
}

// Whatever stops the panel, a world is linked exactly when its network has
// others, when it starts again.
func TestNetworkAfterACutShortChange(t *testing.T) {
	m, a, b := twoWorlds(t)
	public := a.View().Port
	link(t, m, a, b)
	m.Close(time.Second)

	reopen := func() (*app, *server.Server, *server.Server) {
		t.Helper()
		n, err := openApp(m.DataDir)
		must(t, err)
		n.FindJava = m.FindJava
		return n, n.Get("aaa"), n.Get("bbb")
	}
	save := func(s *server.Server, fn func(*server.Config)) { t.Helper(); change(t, s, fn) }

	// The second world never made it into panel.json.
	save(b, func(c *server.Config) { c.NetworkID, c.Link = "", nil })
	n, a2, b2 := reopen()
	opened(t, a2)
	if n.networks.netFile("aaa") != nil || a2.View().Port != public || b2.Config().Link != nil {
		t.Fatalf("%+v %+v", a2.Config(), n.networks.netFile("aaa"))
	}
}

func TestMovingIsOneEvent(t *testing.T) {
	m, a, b := twoWorlds(t)
	link(t, m, a, b)
	m.networks.moves.wait = 200 * time.Millisecond
	leave := pluginkit.Event{Type: server.EventLeave, Player: "Steve"}
	// Leaving, then joining.
	if !m.networks.departing(a.ID(), a.ID(), leave) {
		t.Fatal("the leave was not held back")
	}
	if from := m.networks.arrived(a.ID(), b.ID(), "Steve", []*server.Server{a}); from != a.ID() {
		t.Fatalf("from %q", from)
	}
	// Joining, then leaving.
	a.Inside(func(in server.Inside) { *in.Players = []string{"Alex"} })
	if from := m.networks.arrived(a.ID(), b.ID(), "Alex", []*server.Server{a}); from != a.ID() {
		t.Fatalf("from %q", from)
	}
	if !m.networks.departing(a.ID(), a.ID(), pluginkit.Event{Type: server.EventLeave, Player: "Alex"}) {
		t.Fatal("a leave already told as a move was told again")
	}
	// Just joining.
	if from := m.networks.arrived(a.ID(), a.ID(), "Nina", []*server.Server{b}); from != "" {
		t.Fatalf("from %q", from)
	}
}

func TestAddAnUploadedWorld(t *testing.T) {
	for _, path := range []string{"", "save"} {
		m, a, _ := twoWorlds(t)
		fakes.Services(t, m.Installer)
		change(t, a, func(c *server.Config) { c.Version = "1.21" })
		prefix := path
		if prefix != "" {
			prefix += "/"
		}
		got, err := m.networks.uploads.ReceiveZip(bytes.NewReader(fakes.ZipOf(t,
			zipEntry{Name: prefix + "level.dat", Content: string(fakes.LevelDat("1.21"))},
			zipEntry{Name: prefix + "region/r.0.0.mca", Content: "chunks"},
			zipEntry{Name: prefix + "datapacks/skipped/pack.mcmeta", Content: "{}"},
			zipEntry{Name: prefix + "session.lock", Content: "x"})))
		must(t, err)
		in := UploadChoice{UploadID: got.UploadID, World: path, Name: "Island", Kind: platform.KindPaper, MemoryMB: 1024,
			SkipPacks: []string{"skipped"}}
		if _, err := m.networks.addUploadedWorld(a.ID(), in, joinChoice{}); err == nil {
			t.Fatal("made a server without the EULA")
		}
		in.EULA = true
		view, err := m.networks.addUploadedWorld(a.ID(), in, joinChoice{})
		must(t, err)
		s := m.Get(view.ID)
		waitFor(t, "setup", func() bool { return s.View().Job == nil })
		if m.Hooks.NetworkOf(view.ID) != a.ID() {
			t.Fatalf("not linked: %+v", s.View())
		}
		closed(t, s)
		if read(t, s, "world/region/r.0.0.mca") != "chunks" || read(t, s, "world/session.lock") != "" ||
			read(t, s, "world/datapacks/skipped/pack.mcmeta") != "" {
			t.Fatal(tree(t, s.FilesDir()))
		}
	}
}

// A network update that fails on its last world leaves every world as it was.
func TestNetworkUpdateIsAllOrNothing(t *testing.T) {
	m, _, _ := twoWorlds(t)
	fakes.Services(t, m.Installer)
	fakes.Velocity(t, m.Installer)
	mr := fakes.Modrinth(t, m.Installer)
	release(mr, content.FabricAPIProject, false)
	release(mr, fabricProxyProject, false)
	release(mr, "good", false)
	release(mr, "crash", false)
	a := linkable(t, m.Manager, "fff", "First", platform.KindFabric, "1.21")
	b := linkable(t, m.Manager, "ggg", "Second", platform.KindFabric, "1.21")
	for s, mod := range map[*server.Server]string{a: "good", b: "crash"} {
		change(t, s, func(c *server.Config) { c.Build, c.Launch = "0.20.1", []string{"-jar", "fabric-server.jar", "nogui"} })
		write(t, s, "fabric-server.jar", "old fabric")
		must(t, os.MkdirAll(backupDir(s), 0o700))
		add(t, modsOf(s), mod)
	}
	link(t, m, a, b)
	must(t, m.networks.StartNetwork(a.ID()))
	waitFor(t, "the network", func() bool { return !m.networks.busy(a.ID()) && m.networks.proxyUp(a.ID()) })
	waitState(t, a, server.StateRunning)
	waitState(t, b, server.StateRunning)
	wantFiles(t, a, fabricProxyProject+"-1.jar", content.FabricAPIProject+"-1.jar", "good-1.jar")

	// Alone, a linked world keeps its Minecraft.
	if _, err := updatesOf(a).CheckUpdate(t.Context(), "26.4", ""); err == nil {
		t.Fatal("one world could move by itself")
	}
	got, err := m.networks.CheckNetworkUpdate(t.Context(), a.ID(), "26.4")
	must(t, err)
	if len(got.Worlds) != 2 || got.Worlds[0].Error != "" || got.Worlds[1].Error != "" {
		t.Fatalf("%+v", got.Worlds)
	}
	must(t, m.networks.UpdateNetwork(a.ID(), "26.4", nil))
	waitFor(t, "the update", func() bool { return !m.networks.busy(a.ID()) })
	m.networks.mu.Lock()
	message := m.networks.messages[a.ID()]
	m.networks.mu.Unlock()
	if !strings.Contains(message, "Second") || !strings.Contains(message, "back on Minecraft 1.21") {
		t.Fatalf("%q\n%s\n%s", message, console(a), console(b))
	}
	for _, s := range []*server.Server{a, b} {
		if v := s.View(); v.Version != "1.21" || read(t, s, "world/level.dat") != "the world of "+v.Name {
			t.Fatalf("%+v %q\n%s", v, read(t, s, "world/level.dat"), console(s))
		}
		closed(t, s)
	}
	wantFiles(t, a, fabricProxyProject+"-1.jar", content.FabricAPIProject+"-1.jar", "good-1.jar")
	waitFor(t, "the network job", func() bool { return !m.networks.busy(a.ID()) })
	if !m.networks.proxyUp(a.ID()) {
		_, state := m.networks.proxy(a.ID()).Running()
		t.Fatal(state, m.networks.messages[a.ID()], console(m.networks.proxy(a.ID())), console(a), console(b))
	}
}

// Plugins are installed on networks, so joining and leaving has to say what
// becomes of them.
func TestPluginsFollowTheirWorlds(t *testing.T) {
	m, p, admin := pluginPanel(t)
	a := linkable(t, m.Manager, "aaa", "Survival", platform.KindPaper, "1.21.8")
	b := linkable(t, m.Manager, "bbb", "Creative", platform.KindPaper, "1.21.8")
	for plugin, servers := range map[string][]string{"shared": {"aaa", "bbb"}, "kept": {"bbb"}, "dropped": {"bbb"}} {
		p.AddPlugin(t, admin, fakes.PluginPackage(t, fakes.PluginManifest(plugin, auth.PermView), "mute"), servers...)
	}
	// Only the network's own need agreeing to; give it one first.
	want(t, p.Do("POST", "/api/servers/aaa/plugins", `{"plugin":"kept","permissions":["view"]}`, admin), 204)
	want(t, p.Do("DELETE", "/api/servers/aaa/plugins/kept", "", admin), 204)
	network := a.ID()
	preview, err := m.networks.joinPreview(network, b.ID())
	must(t, err)
	if !slices.Equal(preview.Shared, []string{"shared"}) || !slices.Equal(preview.Both, []string{"shared"}) ||
		!slices.Equal(preview.Joining, []string{"dropped", "kept"}) {
		t.Fatalf("%+v", preview)
	}
	if err := m.networks.join(network, b.ID(), joinChoice{}, false); err == nil {
		t.Fatal("joined without agreeing to the network's plugins")
	}
	must(t, m.networks.join(network, b.ID(), joinChoice{Agreed: []string{"shared"}, Plugins: map[string]string{"kept": "add"}}, false))
	if got := m.plugins.InstalledOn(network); !slices.Equal(got, []string{"kept", "shared"}) {
		t.Fatal(got)
	}
	for _, server := range []string{a.ID(), b.ID()} {
		if _, ok := m.plugins.MayAct("kept", server); !ok {
			t.Errorf("kept does not have %s", server)
		}
		if _, ok := m.plugins.MayAct("dropped", server); ok {
			t.Errorf("dropped has %s", server)
		}
	}

	// Leaving starts with none, unless ticked.
	must(t, m.networks.leave(network, b.ID(), []string{"shared"}))
	if got := m.plugins.InstalledOn(m.Hooks.NetworkOf(b.ID())); !slices.Equal(got, []string{"shared"}) {
		t.Fatal(got)
	}
	if got := m.plugins.InstalledOn(network); !slices.Equal(got, []string{"kept", "shared"}) {
		t.Fatal(got)
	}
	if _, ok := m.plugins.MayAct("kept", b.ID()); ok {
		t.Error("the world that left is still the network's plugin's")
	}
}

func TestNetworkRoutes(t *testing.T) {
	m, p, admin := pluginPanel(t)
	a := linkable(t, m.Manager, "aaa", "Survival", platform.KindPaper, "1.21.8")
	linkable(t, m.Manager, "bbb", "Creative", platform.KindPaper, "1.21.8")
	want(t, p.Do("POST", "/api/networks/aaa/worlds", `{"server":"bbb"}`, admin), 204)
	secret, err := m.networks.secret(a.ID())
	must(t, err)
	want(t, p.Do("PATCH", "/api/networks/aaa", `{"name":"Our worlds"}`, admin), 204)
	want(t, p.Do("PATCH", "/api/networks/aaa/worlds/bbb", `{"short":"build","title":"Building","icon":""}`, admin), 204)
	want(t, p.Do("PATCH", "/api/networks/aaa/worlds/bbb", `{"short":"survival"}`, admin), 409)
	want(t, p.Do("PUT", "/api/networks/aaa/menu", `{"enabled":true,"title":"Go","text":"Where?"}`, admin), 204)
	want(t, p.Do("POST", "/api/networks/aaa/secret", "", admin), 204)
	next, err := m.networks.secret(a.ID())
	must(t, err)
	if next == secret {
		t.Error("the secret did not change")
	}
	for _, path := range []string{"/api/networks", "/api/servers", "/api/networks/aaa/console", "/api/networks/aaa/join"} {
		w := p.Do("GET", path, "", admin)
		want(t, w, 200)
		if strings.Contains(w.Body.String(), secret) || strings.Contains(w.Body.String(), next) {
			t.Errorf("%s shows the secret", path)
		}
	}
	if got := p.Do("GET", "/api/networks", "", admin).Body.String(); !strings.Contains(got, "Our worlds") || !strings.Contains(got, "Building") {
		t.Error(got)
	}
	want(t, p.Do("DELETE", "/api/servers/bbb", "", admin), 409)
	want(t, p.Do("DELETE", "/api/networks/aaa/worlds/bbb", "", admin), 204)
	want(t, p.Do("DELETE", "/api/servers/bbb", "", admin), 204)
}

// Saving while a world runs, and Minecraft rewriting the file afterwards, leave
// it closed to direct joins.
func TestLiveSettingsKeepALinkedWorldClosed(t *testing.T) {
	m, a, b := twoWorlds(t)
	for _, s := range []*server.Server{a, b} {
		change(t, s, func(c *server.Config) { c.Version = "26.4" })
	}
	link(t, m, a, b)
	startRunning(t, a)
	if propOf(t, a, "management-server-secret") == "" {
		t.Fatal("the world can't be managed while it runs")
	}
	for _, key := range []string{"online-mode", "server-ip", "server-port"} {
		if _, err := a.SaveProperties([]platform.Property{{Key: key, Value: "true"}}); err == nil {
			t.Errorf("changed %s of a running world", key)
		}
	}
	_, err := a.SaveProperties([]platform.Property{{Key: "motd", Value: "hello"}})
	must(t, err)
	closed(t, a)
	must(t, a.Stop(false))
	waitState(t, a, server.StateStopped)
	closed(t, a)
	if got := prop(t, a, "management-server-enabled"); got == "true" {
		t.Error("the management port stayed on")
	}
}

// Settings still waiting to be written go into the file before it is linked, so
// they can't undo the link later, and count when deciding whether it can be.
func TestLinkingWritesWaitingSettingsFirst(t *testing.T) {
	m, a, b := twoWorlds(t)
	change(t, a, func(c *server.Config) { c.Pending = []platform.Property{{Key: "online-mode", Value: "false"}} })
	if err := m.networks.join(a.ID(), b.ID(), joinChoice{}, false); err == nil {
		t.Fatal("linked a world whose account checking is about to be turned off")
	}
	change(t, a, func(c *server.Config) {
		c.Pending = []platform.Property{{Key: "online-mode", Value: "true"}, {Key: "server-ip", Value: "0.0.0.0"}}
	})
	link(t, m, a, b)
	if len(a.Config().Pending) != 0 {
		t.Error("settings are still waiting")
	}
	closed(t, a)
}

// A network made as one is a network from its first world, gets more created
// inside it, and keeps its name when it is down to one world again.
func TestCreateANetworkAndWorldsInsideIt(t *testing.T) {
	m, _, _ := twoWorlds(t)
	fakes.Services(t, m.Installer)
	want := NewWorld{Name: "Lobby", Kind: platform.KindPaper, Version: "1.21", MemoryMB: 1024}
	if _, err := m.networks.CreateNetwork(t.Context(), "Friends", want); err == nil {
		t.Fatal("made a world without the EULA")
	}
	want.EULA = true
	first, err := m.networks.CreateNetwork(t.Context(), "Friends", want)
	must(t, err)
	installed := func(id string) *server.Server {
		s := m.Get(id)
		waitFor(t, "setup", func() bool { return s.View().Job == nil })
		return s
	}
	lobby := installed(first.ID)
	group := func(worlds int) {
		t.Helper()
		v, ok := m.networks.network(first.ID, auth.Principal{Permissions: []auth.Permission{auth.PermView}})
		if !ok || !v.Group || v.Name != "Friends" || len(v.Worlds) != worlds {
			t.Fatalf("not the network with %d worlds: %+v", worlds, v)
		}
	}
	group(1)
	if lobby.Config().Link != nil || m.networks.netFile(first.ID) != nil {
		t.Fatal("one world was put behind a proxy")
	}
	second, err := m.networks.addNewWorld(first.ID, NewWorld{Name: "Creative", Kind: platform.KindPaper, MemoryMB: 1024, EULA: true}, joinChoice{})
	must(t, err)
	creative := installed(second.ID)
	group(2)
	closed(t, lobby)
	closed(t, creative)
	if creative.Config().Version != "1.21" {
		t.Error("the new world has another version")
	}
	must(t, m.networks.leave(first.ID, second.ID, nil))
	group(1)
	opened(t, lobby)
	if v, _ := m.networks.network(m.Hooks.NetworkOf(second.ID), auth.Principal{Permissions: []auth.Permission{auth.PermView}}); v.Group {
		t.Error("the removed world is shown as a network")
	}
}

func TestDeleteNetwork(t *testing.T) {
	m, a, b := twoWorlds(t)
	must(t, m.networks.join(a.ID(), b.ID(), joinChoice{}, false))
	startRunning(t, b)
	if err := m.networks.DeleteNetwork(a.ID()); err == nil {
		t.Fatal("deleted a network with a running server")
	}
	if len(m.networks.members(a.ID())) != 2 {
		t.Fatal("a refused deletion took a server out")
	}
	must(t, b.Stop(false))
	waitState(t, b, server.StateStopped)

	must(t, m.networks.DeleteNetwork(a.ID()))
	if m.Get(a.ID()) != nil || m.Get(b.ID()) != nil || m.networks.netFile(a.ID()) != nil {
		t.Error("something of the network is left")
	}
	// Both are whole in the trash, and open again as servers of their own.
	for _, id := range []string{a.ID(), b.ID()} {
		found, err := filepath.Glob(filepath.Join(m.DataDir, "trash", "*-"+id, "files", "server.properties"))
		must(t, err)
		if len(found) != 1 {
			t.Fatalf("%s is not in the trash: %v", id, found)
		}
		text, err := os.ReadFile(found[0])
		must(t, err)
		if strings.Contains(string(text), "online-mode=false") {
			t.Errorf("%s would let anyone in under any name:\n%s", id, text)
		}
	}
}

func TestRestartNetwork(t *testing.T) {
	m, a, b := twoWorlds(t)
	must(t, m.networks.join(a.ID(), b.ID(), joinChoice{}, false))
	if err := m.networks.RestartNetwork(a.ID()); err == nil {
		t.Error("restarted a stopped network")
	}
}

func TestDeleteAServerOfANetwork(t *testing.T) {
	m, a, b := twoWorlds(t)
	p := testPanel(t, m)
	admin := p.MustSetup(t)
	link(t, m, a, b)
	want(t, p.Do("DELETE", "/api/networks/"+a.ID()+"/worlds/"+b.ID()+"?files=delete", "", admin), 204)
	if m.Get(b.ID()) != nil {
		t.Error("the server is still there")
	}
	if m.Get(a.ID()) == nil {
		t.Fatal("the other server went too")
	}
	opened(t, a)
	want(t, p.Do("DELETE", "/api/networks/"+a.ID(), "", admin), 204)
	if len(m.All()) != 0 {
		t.Error("a network of one server was not deleted")
	}
}
