package content

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"craftwarden/internal/catalog"
	"craftwarden/internal/fakes"
	"craftwarden/internal/platform"
	"craftwarden/internal/server"
)

// bedrock is a server of the given kind and Minecraft version, with Geyser
// speaking only 1.21.
func bedrock(t *testing.T, kind, game string) (*app, *server.Server, *fakes.ModSite) {
	t.Helper()
	m, s, f := modded(t, kind)
	change(t, s, func(c *server.Config) { c.Version = game })
	fakes.Geyser(t, m.Installer, nil)
	f.Publish(geyserProject, "1.21", "fabric", "neoforge")
	return m, s, f
}

func turnOn(t *testing.T, s *server.Server) {
	t.Helper()
	must(t, modsOf(s).SetGeyser(context.Background(), true))
	if msg := finished(t, s); msg != "" {
		t.Fatal(msg)
	}
}

func refused(t *testing.T, s *server.Server, reason string) {
	t.Helper()
	st, err := modsOf(s).Geyser(context.Background())
	must(t, err)
	if st.Available || st.Enabled || !strings.Contains(st.Reason, reason) {
		t.Errorf("status %+v, want a refusal saying %q", st, reason)
	}
	if err := modsOf(s).SetGeyser(context.Background(), true); err == nil || !strings.Contains(err.Error(), reason) {
		t.Errorf("turning on gave %v, want %q", err, reason)
	}
	if s.Config().Geyser || s.View().Job != nil {
		t.Error("a refused server changed")
	}
}

func TestGeyserRefusals(t *testing.T) {
	for _, c := range []struct{ name, kind, game, reason string }{
		{"vanilla", platform.KindVanilla, "1.21", "not this type"},
		{"forge", platform.KindForge, "1.21", "not this type"},
		{"old Paper", platform.KindPaper, "1.20.4", "needs Paper 1.20.5"},
		{"Paper ahead of Geyser", platform.KindPaper, "1.22", "doesn't support Minecraft 1.22 yet"},
		{"old Fabric", platform.KindFabric, "1.20.6", "only with the latest Java version, Minecraft 1.21"},
		{"old NeoForge", platform.KindNeoForge, "1.20.6", "only with the latest Java version"},
		{"no Floodgate", platform.KindNeoForge, "1.21", "Floodgate has no version for NeoForge"},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, s, _ := bedrock(t, c.kind, c.game)
			refused(t, s, c.reason)
		})
	}
}

func TestGeyserRefusesWhatWouldClash(t *testing.T) {
	_, s, f := bedrock(t, platform.KindPaper, "1.20.6")
	f.Publish(ViaProject, "1.20.6", "paper")
	plugins := filepath.Join(s.FilesDir(), "plugins")
	must(t, os.MkdirAll(plugins, 0o755))
	must(t, os.WriteFile(filepath.Join(plugins, "Geyser-Spigot.jar"), fakes.Jar(t), 0o644))
	if err := modsOf(s).SetGeyser(context.Background(), true); err == nil || !strings.Contains(err.Error(), "already on this server") {
		t.Errorf("with a Geyser added by hand: %v", err)
	}
	must(t, os.Remove(filepath.Join(plugins, "Geyser-Spigot.jar")))

	add(t, s, ViaProject)
	must(t, modsOf(s).SetEnabled(context.Background(), ViaProject+"-1.0-1.20.6.jar", false, false))
	if err := modsOf(s).SetGeyser(context.Background(), true); err == nil || !strings.Contains(err.Error(), "turned off") {
		t.Errorf("with ViaVersion turned off: %v", err)
	}
	must(t, modsOf(s).SetEnabled(context.Background(), ViaProject+"-1.0-1.20.6.jar", true, false))

	s.Inside(func(in server.Inside) { *in.State = server.StateRunning })
	if err := modsOf(s).SetGeyser(context.Background(), true); err == nil || !strings.Contains(err.Error(), "stop the server") {
		t.Errorf("while running: %v", err)
	}
	s.Inside(func(in server.Inside) { *in.State = server.StateStopped })
}

func TestGeyserOnAndOff(t *testing.T) {
	_, s, f := bedrock(t, platform.KindPaper, "1.20.6")
	f.Publish(ViaProject, "1.20.6", "paper")
	st, err := modsOf(s).Geyser(context.Background())
	must(t, err)
	if !st.Available || st.Port != nil || !slices.Equal(st.AlsoInstalls, []string{"ViaVersion"}) {
		t.Fatalf("status %+v", st)
	}
	turnOn(t, s)
	via := ViaProject + "-1.0-1.20.6.jar"
	wantPlugins(t, s, "Geyser-Spigot.jar", via, "floodgate-spigot.jar")
	for _, file := range []string{"Geyser-Spigot.jar", "floodgate-spigot.jar"} {
		if it := item(t, s, file); it.Source != SourceGeyser || it.Side.Client != "unsupported" {
			t.Errorf("%s: %+v", file, it)
		}
	}
	if it := item(t, s, via); it.Source != catalog.SourceModrinth {
		t.Errorf("ViaVersion: %+v", it)
	}
	st, err = modsOf(s).Geyser(context.Background())
	must(t, err)
	port := s.View().BedrockPort
	if !st.Enabled || port == nil || st.Port == nil || *st.Port != *port || *port < firstBedrockPort {
		t.Fatalf("status %+v, view %v", st, port)
	}
	config := filepath.Join(s.FilesDir(), "plugins", "Geyser-Spigot", "config.yml")
	b, err := os.ReadFile(config)
	must(t, err)
	want := fmt.Sprintf("bedrock:\n  port: %d\njava:\n  auth-type: floodgate\nconfig-version: 12\n", *port)
	if string(b) != want {
		t.Errorf("config %q", b)
	}

	// Its own files are not to be changed one by one, or updated from Modrinth.
	ctx := context.Background()
	if err := modsOf(s).Remove(ctx, "Geyser-Spigot.jar", true); err == nil {
		t.Error("Geyser was removed while Bedrock players are on")
	}
	if err := modsOf(s).SetEnabled(ctx, "floodgate-spigot.jar", false, true); err == nil {
		t.Error("Floodgate was turned off while Bedrock players are on")
	}
	f.Publish(geyserProject, "1.20.6", "paper")
	if _, err := modsOf(s).Plan(ctx, "", geyserProject, ""); err == nil || !strings.Contains(err.Error(), "Bedrock players switch") {
		t.Errorf("adding Geyser from Modrinth: %v", err)
	}
	updates, err := modsOf(s).Updates(ctx)
	must(t, err)
	if len(updates) != 0 {
		t.Errorf("updates %+v", updates)
	}
	// Turning it on again changes nothing.
	turnOn(t, s)

	key := filepath.Join(s.FilesDir(), "plugins", "floodgate", "key.pem")
	must(t, os.MkdirAll(filepath.Dir(key), 0o755))
	must(t, os.WriteFile(key, []byte("secret"), 0o600))
	must(t, modsOf(s).SetGeyser(ctx, false))
	wantPlugins(t, s, via)
	if s.View().BedrockPort != nil {
		t.Error("still has a Bedrock port")
	}
	for _, kept := range []string{config, key} {
		if _, err := os.Stat(kept); err != nil {
			t.Error(err)
		}
	}
	trash, _ := filepath.Glob(filepath.Join(panelOf(s).DataDir, "trash", "*.jar"))
	if len(trash) != 2 {
		t.Errorf("trash %v", trash)
	}
}

func TestGeyserOnFabric(t *testing.T) {
	_, s, f := bedrock(t, platform.KindFabric, "1.21")
	f.Publish(floodgateProject, "1.21", "fabric")
	f.Publish(FabricAPIProject, "1.21", "fabric")
	turnOn(t, s)
	wantFiles(t, s, "Geyser-Fabric.jar", FabricAPIProject+"-1.0-1.21.jar", floodgateProject+"-1.0-1.21.jar")
	if it := item(t, s, floodgateProject+"-1.0-1.21.jar"); it.Source != SourceGeyser {
		t.Errorf("Floodgate: %+v", it)
	}
	if _, err := os.Stat(filepath.Join(s.FilesDir(), "config", "Geyser-Fabric", "config.yml")); err != nil {
		t.Error(err)
	}
	must(t, modsOf(s).SetGeyser(context.Background(), false))
	wantFiles(t, s, FabricAPIProject+"-1.0-1.21.jar")
}

func TestDamagedGeyserAddsNothing(t *testing.T) {
	m, s, _ := bedrock(t, platform.KindPaper, "1.21")
	damaged := true
	fakes.Geyser(t, m.Installer, &damaged)
	must(t, modsOf(s).SetGeyser(context.Background(), true))
	if msg := finished(t, s); !strings.Contains(msg, "checksum") {
		t.Errorf("message %q", msg)
	}
	wantPlugins(t, s)
	if s.View().BedrockPort != nil || s.Config().Geyser {
		t.Error("the switch turned on")
	}
}

func TestTwoServersGetDifferentBedrockPorts(t *testing.T) {
	m, s, _ := bedrock(t, platform.KindPaper, "1.21")
	other := placed(t, m.Manager, server.Config{ID: "def", Name: "Other", Kind: platform.KindPaper, Version: "1.21"})
	turnOn(t, s)
	first := *s.View().BedrockPort
	// Stopped, so nothing holds the first port, but it is still taken.
	turnOn(t, other)
	second := *other.View().BedrockPort
	if first == second {
		t.Fatalf("both got %d", first)
	}
	// A port another program holds is passed over, and the old one is left.
	ln, err := net.ListenPacket("udp", ":"+strconv.Itoa(first))
	must(t, err)
	defer ln.Close()
	must(t, modsOf(s).SetGeyser(context.Background(), false))
	turnOn(t, s)
	if got := *s.View().BedrockPort; got == first || got == second {
		t.Errorf("got %d, with %d held and %d taken", got, first, second)
	}
}

func TestStartChecksTheBedrockPort(t *testing.T) {
	_, s, _ := bedrock(t, platform.KindPaper, "1.21")
	turnOn(t, s)
	must(t, s.AcceptEULA())
	port := *s.View().BedrockPort
	config := filepath.Join(s.FilesDir(), geyserConfigPath(platform.KindPaper))
	must(t, os.WriteFile(config, []byte("bedrock:\n  port: 5\njava:\n  auth-type: online\n"), 0o644))

	for _, network := range []string{"udp", "tcp"} {
		var held interface{ Close() error }
		var err error
		if network == "udp" {
			held, err = net.ListenPacket(network, ":"+strconv.Itoa(port))
		} else {
			held, err = net.Listen(network, ":"+strconv.Itoa(port))
		}
		must(t, err)
		if err := s.Start(); err == nil || !strings.Contains(err.Error(), "used for Bedrock players") {
			t.Errorf("with %s held: %v", network, err)
		}
		held.Close()
	}
	must(t, s.Start())
	waitFor(t, "running", func() bool { return s.View().State == server.StateRunning })
	b, err := os.ReadFile(config)
	must(t, err)
	// The port is put right; the rest stays as its owner left it.
	if want := fmt.Sprintf("bedrock:\n  port: %d\njava:\n  auth-type: online\n", port); string(b) != want {
		t.Errorf("config %q", b)
	}
	must(t, s.Stop(false))
	waitFor(t, "stopped", func() bool { return s.View().State == server.StateStopped })
}

func TestSetYAMLKeepsOtherLines(t *testing.T) {
	for _, c := range []struct{ name, in, want string }{
		{"comments and order", "# top\nbedrock:\n  # the port\n  address: 0.0.0.0\n  port: 19132\n  signaling:\n    port: 1\njava:\n  port: 2\n",
			"# top\nbedrock:\n  # the port\n  address: 0.0.0.0\n  port: 19140\n  signaling:\n    port: 1\njava:\n  port: 2\n"},
		{"Windows line ends", "bedrock:\r\n  port: 19132\r\n", "bedrock:\r\n  port: 19140\r\n"},
		{"no key", "bedrock:\n  address: 0.0.0.0\n", "bedrock:\n  port: 19140\n  address: 0.0.0.0\n"},
		{"only a deeper key", "bedrock:\n  signaling:\n    port: 1\n", "bedrock:\n  port: 19140\n  signaling:\n    port: 1\n"},
		{"no section", "java:\n  x: 1", "java:\n  x: 1\nbedrock:\n  port: 19140\n"},
		{"a section with a comment", "bedrock: # here\n    port: 1\n", "bedrock: # here\n    port: 19140\n"},
	} {
		if got, ok := setYAML(c.in, "bedrock", "port", "19140"); !ok || got != c.want {
			t.Errorf("%s: %q, %v", c.name, got, ok)
		}
	}
	if _, ok := setYAML("bedrock: {port: 1}\n", "bedrock", "port", "19140"); ok {
		t.Error("a flow mapping was accepted")
	}
}

func TestBedrockPlayersAreListed(t *testing.T) {
	_, s := testServer(t)
	s.Hear("[12:00:00] [Server thread/INFO]: .Steve_Phone joined the game")
	if got := s.View().Players; !slices.Equal(got, []string{".Steve_Phone"}) {
		t.Fatalf("players %q", got)
	}
	s.Hear("[12:00:01] [Server thread/INFO]: .Steve_Phone left the game")
	if got := s.View().Players; len(got) != 0 {
		t.Fatalf("players %q", got)
	}
}

func TestGeyserAPI(t *testing.T) {
	m, s, _ := bedrock(t, platform.KindPaper, "1.21")
	p := testPanel(t, m)
	admin, operator, _ := signedIn(t, p)
	url := "/api/servers/abc/geyser"

	want(t, p.Do("GET", url, "", operator), 403)
	want(t, p.Do("PUT", url, `{"enabled":true}`, operator), 403)
	want(t, p.Do("PUT", url, `{}`, admin), 400)
	w := p.Do("GET", url, "", admin)
	want(t, w, 200)
	if got := strings.TrimSpace(w.Body.String()); got != `{"available":true,"reason":"","enabled":false,"port":null,"alsoInstalls":[]}` {
		t.Error(got)
	}
	want(t, p.Do("PUT", url, `{"enabled":true}`, admin), 200)
	finished(t, s)
	if w = p.Do("GET", url, "", admin); !strings.Contains(w.Body.String(), `"enabled":true,"port":19`) {
		t.Error(w.Body)
	}
	want(t, p.Do("PUT", url, `{"enabled":false}`, admin), 200)
	if w = p.Do("GET", "/api/servers", "", admin); !strings.Contains(w.Body.String(), `"bedrockPort":null`) {
		t.Error(w.Body)
	}
}

// A server created with Geyser has it, and Floodgate, once it is set up.
func TestCreateWithGeyser(t *testing.T) {
	m, _ := testServer(t)
	fakes.Services(t, m.Installer)
	fakes.Geyser(t, m.Installer, nil)
	f := fakes.Modrinth(t, m.Installer)
	f.Publish(geyserProject, "1.21", "fabric", "neoforge")
	p := testPanel(t, m)
	admin := p.MustSetup(t)

	w := p.Do("GET", "/api/geyser/versions", "", admin)
	want(t, w, 200)
	// Not 1.18.2, which is too old, nor 26.3, which Geyser doesn't speak yet.
	if got := strings.TrimSpace(w.Body.String()); got != `["1.21"]` {
		t.Errorf("versions %s", got)
	}

	want(t, p.Do("POST", "/api/servers", `{"name":"P","kind":"vanilla","version":"1.21","memoryMB":1024,"geyser":true}`, admin), 400)
	create := func(version string) *server.Server {
		w := p.Do("POST", "/api/servers", `{"name":"P","kind":"paper","version":"`+version+`","memoryMB":1024,"geyser":true}`, admin)
		want(t, w, 200)
		var v server.View
		must(t, json.Unmarshal(w.Body.Bytes(), &v))
		s := m.Get(v.ID)
		waitFor(t, "setup", func() bool { return s.Config().Installed && !s.Config().WantsGeyser && s.View().Job == nil })
		return s
	}
	s := create("1.21")
	if !s.Config().Geyser || s.View().BedrockPort == nil || s.View().Message != "" {
		t.Errorf("%+v, message %q", s.Config(), s.View().Message)
	}
	wantPlugins(t, s, "Geyser-Spigot.jar", "floodgate-spigot.jar")

	// The server is there without it too, and says why.
	s = create("26.3")
	waitFor(t, "the reason", func() bool {
		return strings.Contains(s.View().Message, "doesn't support Minecraft 26.3 yet")
	})
	if s.Config().Geyser || s.View().State != server.StateStopped {
		t.Errorf("%+v is %s", s.Config(), s.View().State)
	}
}

func TestGeyserInterrupted(t *testing.T) {
	m, s := testServer(t)
	change(t, s, func(c *server.Config) { c.WantsGeyser = true })
	again, err := openApp(m.DataDir)
	must(t, err)
	t.Cleanup(func() { again.Close(0) })
	s = again.Get(s.ID())
	if s.Config().WantsGeyser || !strings.Contains(s.View().Message, "interrupted") {
		t.Errorf("%+v, message %q", s.Config(), s.View().Message)
	}
}
