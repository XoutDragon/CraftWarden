package forward

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"craftwarden/internal/backup"
	"craftwarden/internal/content"
	"craftwarden/internal/extension"
	"craftwarden/internal/fakes"
	"craftwarden/internal/modpack"
	"craftwarden/internal/network"
	"craftwarden/internal/paneltest"
	"craftwarden/internal/platform"
	"craftwarden/internal/server"
	"craftwarden/internal/update"
	"craftwarden/internal/world"
)

func TestMain(m *testing.M) { fakes.Main(m) }

var must = fakes.Must

// home is a pretend router at 127.0.0.1, which speaks UPnP.
type home struct {
	mu       sync.Mutex
	external string
	forGood  bool   // knows no lease
	location string // in place of its own
	entries  map[string]entry
	calls    []string
	refuse   int
	down     bool
	silent   bool // about where ports go
	ssdp     int
}

type entry struct{ client, port, about, lease string }

func newHome(t *testing.T) *home {
	h := &home{external: "203.0.113.5", entries: map[string]entry{}}
	web := httptest.NewServer(h)
	t.Cleanup(web.Close)
	conn, err := net.ListenPacket("udp4", "127.0.0.1:0")
	must(t, err)
	t.Cleanup(func() { conn.Close() })
	h.ssdp = conn.LocalAddr().(*net.UDPAddr).Port
	go func() {
		buf := make([]byte, 2048)
		for {
			n, from, err := conn.ReadFrom(buf)
			if err != nil {
				return
			}
			h.mu.Lock()
			where := h.location
			h.mu.Unlock()
			if where == "" {
				where = web.URL + "/root.xml"
			}
			if strings.HasPrefix(string(buf[:n]), "M-SEARCH * HTTP/1.1\r\n") {
				fmt.Fprintf(writerTo{conn, from}, "HTTP/1.1 200 OK\r\nST: upnp:rootdevice\r\nLOCATION: %s\r\n\r\n", where)
			}
		}
	}()
	return h
}

type writerTo struct {
	net.PacketConn
	to net.Addr
}

func (w writerTo) Write(b []byte) (int, error) { return w.WriteTo(b, w.to) }

const aboutHome = `<?xml version="1.0" encoding="ISO-8859-1"?><root xmlns="urn:schemas-upnp-org:device-1-0"><device><friendlyName>Test &amp; Router</friendlyName>
<deviceList><device><deviceList><device><serviceList>
<service><serviceType>urn:schemas-upnp-org:service:WANPPPConnection:1</serviceType><controlURL>/none</controlURL></service>
<service><serviceType>urn:schemas-upnp-org:service:WANIPConnection:1</serviceType><controlURL>/control</controlURL></service>
</serviceList></device></deviceList></device></deviceList></device></root>`

func (h *home) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.down {
		w.WriteHeader(503)
		return
	}
	if r.URL.Path == "/root.xml" {
		io.WriteString(w, aboutHome)
		return
	}
	fail := func(code int) {
		w.WriteHeader(500)
		fmt.Fprintf(w, `<s:Envelope><s:Body><s:Fault><detail><UPnPError><errorCode>%d</errorCode></UPnPError></detail></s:Fault></s:Body></s:Envelope>`, code)
	}
	if r.URL.Path != "/control" {
		fail(401)
		return
	}
	in := leaves(r.Body)
	_, action, _ := strings.Cut(strings.Trim(r.Header.Get("SOAPAction"), `"`), "#")
	key := in["NewProtocol"] + " " + in["NewExternalPort"]
	have, ok := h.entries[key]
	if strings.HasPrefix(action, "Add") || strings.HasPrefix(action, "Delete") {
		h.calls = append(h.calls, action+" "+key)
	}
	out := ""
	switch action {
	case "GetExternalIPAddress":
		out = "<NewExternalIPAddress>" + h.external + "</NewExternalIPAddress>"
	case "GetSpecificPortMappingEntry":
		if h.silent {
			w.WriteHeader(503)
			return
		}
		if !ok {
			fail(714)
			return
		}
		out = fmt.Sprintf("<NewInternalPort>%s</NewInternalPort><NewInternalClient>%s</NewInternalClient><NewPortMappingDescription>%s</NewPortMappingDescription>", have.port, have.client, have.about)
	case "AddPortMapping":
		switch {
		case h.refuse != 0 && len(h.entries) > 0:
			fail(h.refuse)
			return
		case h.forGood && in["NewLeaseDuration"] != "0":
			fail(725)
			return
		case ok && have.client != in["NewInternalClient"]:
			fail(718)
			return
		}
		h.entries[key] = entry{in["NewInternalClient"], in["NewInternalPort"], in["NewPortMappingDescription"], in["NewLeaseDuration"]}
	case "DeletePortMapping":
		if !ok {
			fail(714)
			return
		}
		delete(h.entries, key)
	}
	fmt.Fprintf(w, `<s:Envelope xmlns:s="x"><s:Body><u:%sResponse xmlns:u="y">%s</u:%sResponse></s:Body></s:Envelope>`, action, out, action)
}

func (h *home) set(fn func()) { h.mu.Lock(); defer h.mu.Unlock(); fn() }

func (h *home) open() (out []string) {
	h.set(func() {
		for k := range h.entries {
			out = append(out, k)
		}
	})
	slices.Sort(out)
	return out
}

func loopback(context.Context) (netip.Addr, error) { return netip.MustParseAddr("127.0.0.1"), nil }

// deadPort is one that nothing answers on.
func deadPort(t *testing.T) int {
	c, err := net.ListenPacket("udp4", "127.0.0.1:0")
	must(t, err)
	t.Cleanup(func() { c.Close() })
	return c.LocalAddr().(*net.UDPAddr).Port
}

func manager(t *testing.T, dir string) (*server.Manager, *network.Networks) {
	t.Helper()
	m, err := server.NewManager(dir)
	must(t, err)
	mods := &content.Mods{Manager: m}
	b := backup.New(m)
	packs := modpack.New(m, mods)
	up := update.New(m, b, mods, packs)
	ext := extension.NewHost(m, b, mods, up, extension.Release{Version: "dev"})
	n := network.New(m, b, mods, packs, up, ext, extension.NewDev(ext), world.New(m))
	m.Hooks = server.NoHooks()
	m.Hooks.NetworkOf = n.NetworkID
	return m, n
}

func start(t *testing.T) (*Forwards, *server.Server, *home) {
	t.Helper()
	m, n := manager(t, t.TempDir())
	s := paneltest.Open(t, m)
	h := newHome(t)
	f := New(m, n)
	f.finder = finder{gateway: loopback, ssdpPort: h.ssdp, pmpPort: deadPort(t), patience: 200 * time.Millisecond}
	return f, s, h
}

func one(t *testing.T, st Status, id string) ItemState {
	t.Helper()
	for _, it := range st.Items {
		if it.ID == id {
			return it
		}
	}
	t.Fatalf("no %s in %+v", id, st.Items)
	return ItemState{}
}

func same(t *testing.T, got, want any) {
	t.Helper()
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func refused(t *testing.T, err error, words string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), words) {
		t.Errorf("got %v, want an error with %q", err, words)
	}
}

func TestOpenAndClose(t *testing.T) {
	f, _, h := start(t)
	st := f.Look(t.Context())
	same(t, []any{st.Found, st.How, st.Router, st.External, st.Way}, []any{true, "UPnP", "Test & Router", "203.0.113.5", WayGood})
	game := one(t, st, "abc-java")
	same(t, []any{game.State, game.Ours, game.Ports}, []any{stateClosed, false, []Port{{45871, "tcp"}}})

	_, st, err := f.Open(t.Context(), "abc-java", game.Ports)
	must(t, err)
	game = one(t, st, "abc-java")
	same(t, []any{game.State, game.Ours}, []any{stateOpen, true})
	same(t, h.entries["TCP 45871"], entry{"127.0.0.1", "45871", mark, "3600"})
	if b, _ := os.ReadFile(f.path); !strings.Contains(string(b), "45871") {
		t.Errorf("not saved: %s", b)
	}
	// Another start of the panel knows it too.
	same(t, len(New(f.m, f.networks).saved()), 1)

	_, st, err = f.Close(t.Context(), "abc-java")
	must(t, err)
	same(t, one(t, st, "abc-java").State, stateClosed)
	same(t, h.open(), []string{})
	same(t, len(f.saved()), 0)
	_, _, err = f.Close(t.Context(), "abc-java")
	refused(t, err, "didn't open that")
}

func TestOpenRefuses(t *testing.T) {
	f, s, h := start(t)
	ports := []Port{{45871, "tcp"}}
	_, _, err := f.Open(t.Context(), "xyz-java", ports)
	refused(t, err, "look again")
	_, _, err = f.Open(t.Context(), "abc-java", []Port{{22, "tcp"}})
	refused(t, err, "have changed")

	// Another device's port, also when that has CraftWarden too.
	for _, about := range []string{"games", mark} {
		h.set(func() { h.entries["TCP 45871"] = entry{"192.168.1.30", "45871", about, "0"} })
		same(t, one(t, f.Look(t.Context()), "abc-java").State, stateTaken)
		_, _, err = f.Open(t.Context(), "abc-java", ports)
		refused(t, err, "to 192.168.1.30")
	}
	// One forwarded by hand stays its owner's.
	h.set(func() { h.entries["TCP 45871"] = entry{"127.0.0.1", "45871", "mine", "0"} })
	_, st, err := f.Open(t.Context(), "abc-java", ports)
	must(t, err)
	it := one(t, st, "abc-java")
	same(t, []any{it.State, it.Ours, len(f.saved())}, []any{stateOpen, false, 0})
	_, _, err = f.Close(t.Context(), "abc-java")
	refused(t, err, "didn't open that")
	same(t, h.open(), []string{"TCP 45871"})

	// A server's file can name any port, but not have it opened.
	for port, why := range map[string]string{"22": "below 1024", "3389": "Remote Desktop", "25575": "remote console", "8080": "CraftWarden's own"} {
		f.Panel = func() Panel { return Panel{Port: 8080, HTTPS: true} }
		paneltest.Write(t, s, "server.properties", "server-port="+port+"\nrcon.port=25575\n")
		s.RefreshFiles()
		it, _ := f.item("abc-java")
		_, _, err = f.Open(t.Context(), it.ID, it.Ports)
		refused(t, err, why)
	}
}

func TestRouterGone(t *testing.T) {
	f, _, h := start(t)
	ports := []Port{{45871, "tcp"}}
	_, _, err := f.Open(t.Context(), "abc-java", ports)
	must(t, err)
	gone := func(down bool) { h.set(func() { h.down = down }) }
	gone(true)
	_, st, err := f.Close(t.Context(), "abc-java")
	must(t, err)
	if !strings.Contains(st.Notice, "within an hour") {
		t.Errorf("notice %q", st.Notice)
	}
	same(t, len(f.saved()), 0)
	_, _, err = f.Open(t.Context(), "abc-java", ports)
	refused(t, err, "didn't answer")

	// Kept for good, it has to stay on the list, or nobody would close it.
	gone(false)
	h.set(func() { h.forGood = true })
	_, _, err = f.Open(t.Context(), "abc-java", ports)
	must(t, err)
	same(t, h.entries["TCP 45871"].lease, "0")
	gone(true)
	_, _, err = f.Close(t.Context(), "abc-java")
	refused(t, err, "still open")
	same(t, len(f.saved()), 1)
}

// What the router didn't say could be another device's by now.
func TestLookupBreaksOff(t *testing.T) {
	f, _, h := start(t)
	ports := []Port{{45871, "tcp"}}
	_, _, err := f.Open(t.Context(), "abc-java", ports)
	must(t, err)
	theirs := entry{"192.168.1.30", "45871", "games", "0"}
	h.set(func() { h.entries["TCP 45871"], h.silent, h.calls = theirs, true, nil })
	f.renewed = time.Time{}
	f.keep(t.Context())
	_, _, err = f.Open(t.Context(), "abc-java", ports)
	refused(t, err, "didn't answer")
	same(t, one(t, f.Status(), "abc-java").State, stateUnknown)
	_, st, err := f.Close(t.Context(), "abc-java")
	must(t, err)
	if !strings.Contains(st.Notice, "within an hour") {
		t.Errorf("notice %q", st.Notice)
	}
	same(t, []any{h.entries["TCP 45871"], len(h.calls)}, []any{theirs, 0})
}

// A file can't have a console or another server opened under another name.
func TestNamesAnothersPort(t *testing.T) {
	f, s, _ := start(t)
	other := paneltest.Placed(t, f.m, server.Config{ID: "def", Name: "Other", Kind: platform.KindPaper, Version: "1.21"})
	paneltest.Change(t, s, func(c *server.Config) { c.Kind = platform.KindPaper })
	paneltest.Write(t, s, "plugins/bluemap.jar", "x")
	blocked := func(file, port string) string {
		paneltest.Write(t, other, "server.properties", file)
		other.RefreshFiles()
		paneltest.Write(t, s, "plugins/BlueMap/webserver.conf", "port: "+port+"\n")
		it, _ := f.item("abc-bluemap")
		return it.Blocked
	}
	for _, c := range [][3]string{
		{"enable-rcon=true\n", "25575", "remote console"},
		{"enable-rcon=true\nrcon.port=25580 \n", "25580", "remote console"},
		{"server-port=25570\n", "25570", "that of Other"},
		{"server-port=25570\n", "5986", "Windows"},
	} {
		if got := blocked(c[0], c[1]); !strings.Contains(got, c[2]) {
			t.Errorf("%q with %s: %q", c[0], c[1], got)
		}
	}
	// The console it was started with stays, whatever the file says later.
	paneltest.Write(t, other, "server.properties", "rcon.port=25590\n")
	f.Starting(other)
	same(t, blocked("rcon.port=25591\n", "25590"), "")
	_, _, err := f.Open(t.Context(), "abc-java", []Port{{45871, "tcp"}})
	must(t, err)
	paneltest.Write(t, s, "server.properties", "server-port=45871\nrcon.port=45900\n")
	must(t, os.RemoveAll(filepath.Join(s.FilesDir(), "plugins")))
	f.m.Hooks.BeforeStart = func(s *server.Server, _ server.Config) error { f.Starting(s); return nil }
	paneltest.Running(t, s)
	defer s.StopAndWait(time.Now().Add(5 * time.Second))
	paneltest.Write(t, s, "server.properties", "server-port=45871\nrcon.port=45901\n")
	paneltest.Write(t, other, "plugins/bluemap.jar", "x")
	paneltest.Write(t, other, "plugins/BlueMap/webserver.conf", "port: 45900\n")
	it, _ := f.item("def-bluemap")
	if !strings.Contains(it.Blocked, "remote console") {
		t.Errorf("the console in use is offered: %+v", it)
	}
}

func TestWarnings(t *testing.T) {
	f, s, _ := start(t)
	for value, warned := range map[string]bool{"online-mode=true": false, "online-mode=TRUE": false, "x=y": false,
		"online-mode=false": true, "online-mode=no": true, "online-mode=FALSE": true, "online-mode=": true} {
		paneltest.Write(t, s, "server.properties", value+"\nwhite-list=true\n")
		it, _ := f.item("abc-java")
		if strings.Contains(it.Warning, "Account checks are off") != warned {
			t.Errorf("%s: %q", value, it.Warning)
		}
	}
}

// The panel, started again without HTTPS, is closed at the first look.
func TestBlockedClosesAtOnce(t *testing.T) {
	f, _, h := start(t)
	p := Panel{Port: 8443, HTTPS: true}
	f.Panel = func() Panel { return p }
	_, _, err := f.Open(t.Context(), "panel", []Port{{8443, "tcp"}})
	must(t, err)
	p.HTTPS = false
	f.keep(t.Context())
	same(t, h.open(), []string{})
	same(t, len(f.saved()), 0)
}

// Whoever may change one server's files can't close another's open ports.
func TestAnothersFileClosesNothing(t *testing.T) {
	f, s, h := start(t)
	f.m.Hooks.BeforeStart = func(s *server.Server, _ server.Config) error { f.Starting(s); return nil }
	other := paneltest.Placed(t, f.m, server.Config{ID: "def", Name: "Other", Kind: platform.KindPaper, Version: "1.21"})
	paneltest.Change(t, s, func(c *server.Config) { c.Kind = platform.KindPaper })
	paneltest.Write(t, s, "plugins/bluemap.jar", "x")
	both := []string{"TCP 45871", "TCP 8100"}
	openBoth := func() {
		t.Helper()
		for id, port := range map[string]int{"abc-java": 45871, "abc-bluemap": 8100} {
			_, _, err := f.Open(t.Context(), id, []Port{{port, "tcp"}})
			must(t, err)
		}
	}
	openBoth()
	for _, file := range []string{"server-port=45873\nrcon.port=45871\n", "server-port=45873\nmanagement-server-port=8100\n",
		"server-port=8100\n", "server-port=45871\n", "server-port=8100\nrcon.port=8100\n"} {
		paneltest.Write(t, other, "server.properties", file)
		other.RefreshFiles()
		f.keep(t.Context())
		f.keep(t.Context())
		if got := h.open(); !slices.Equal(got, both) {
			t.Errorf("%q left %v open", file, got)
		}
	}
	// It still can't be opened anew.
	it, _ := f.item("abc-bluemap")
	_, _, err := f.Open(t.Context(), it.ID, it.Ports)
	refused(t, err, "that of Other")

	// A console that runs there is another matter, and so is the server's own.
	paneltest.Write(t, other, "server.properties", "server-port=45873\nrcon.port=8100\n")
	other.RefreshFiles()
	paneltest.Running(t, other)
	f.keep(t.Context())
	same(t, h.open(), []string{"TCP 45871"})
	other.StopAndWait(time.Now().Add(5 * time.Second))
	paneltest.Write(t, s, "server.properties", "server-port=45871\nrcon.port=45871\n")
	f.keep(t.Context())
	same(t, h.open(), []string{})
}

func TestHalfOpened(t *testing.T) {
	f, s, h := start(t)
	paneltest.Change(t, s, func(c *server.Config) { c.Kind, c.Geyser, c.BedrockPort = platform.KindPaper, true, 19132 })
	h.set(func() { h.refuse = 606 })
	it, _ := f.item("abc-geyser")
	same(t, it.Ports, []Port{{19132, "tcp"}, {19132, "udp"}})
	_, _, err := f.Open(t.Context(), it.ID, it.Ports)
	refused(t, err, "doesn't let this computer")
	same(t, h.open(), []string{})
	same(t, len(f.saved()), 0)
}

func TestKeep(t *testing.T) {
	f, s, h := start(t)
	f.keep(t.Context())
	same(t, f.sight().asked, false) // nothing is open, so the router is left alone
	var notes []string
	f.m.Record = func(_, action, detail string) { notes = append(notes, action+": "+detail) }
	_, _, err := f.Open(t.Context(), "abc-java", []Port{{45871, "tcp"}})
	must(t, err)

	// The router forgot, as after a power cut.
	h.set(func() { clear(h.entries) })
	f.keep(t.Context())
	same(t, h.open(), []string{}) // not yet time
	f.renewed = time.Time{}
	f.keep(t.Context())
	same(t, h.open(), []string{"TCP 45871"})

	// This computer had another address then.
	h.set(func() { h.entries["TCP 45871"] = entry{"192.168.1.9", "45871", mark, "3600"} })
	list := f.saved()
	list[0].Client = netip.MustParseAddr("192.168.1.9")
	must(t, f.save(list))
	f.renewed = time.Time{}
	f.keep(t.Context())
	same(t, h.entries["TCP 45871"].client, "127.0.0.1")

	// Another port: the old one is closed, and the new one waits to be asked for.
	must(t, s.SetProperties([]platform.Property{{Key: "server-port", Value: "45872"}}))
	s.RefreshFiles()
	f.keep(t.Context())
	same(t, h.open(), []string{"TCP 45871"}) // it may be back in a moment
	f.keep(t.Context())
	same(t, h.open(), []string{})
	same(t, len(f.saved()), 0)
	same(t, notes, []string{"closed a port: Test, TCP 45871: nothing needs it any more"})
}

func TestSharedPort(t *testing.T) {
	f, s, h := start(t)
	other := paneltest.Placed(t, f.m, server.Config{ID: "def", Name: "Other", Kind: platform.KindFabric, Version: "1.21"})
	paneltest.Change(t, s, func(c *server.Config) { c.Kind = platform.KindFabric })
	for _, x := range []*server.Server{s, other} {
		paneltest.Write(t, x, "mods/voicechat-fabric-1.21-2.5.jar", "x")
	}
	voice := []Port{{24454, "udp"}}
	for _, id := range []string{"abc-simple-voice-chat", "def-simple-voice-chat"} {
		_, _, err := f.Open(t.Context(), id, voice)
		must(t, err)
	}
	_, st, err := f.Close(t.Context(), "abc-simple-voice-chat")
	must(t, err)
	if !strings.Contains(st.Notice, "stays open") {
		t.Errorf("notice %q", st.Notice)
	}
	same(t, h.open(), []string{"UDP 24454"})
	_, _, err = f.Close(t.Context(), "def-simple-voice-chat")
	must(t, err)
	same(t, h.open(), []string{})
}

func TestAddons(t *testing.T) {
	f, s, _ := start(t)
	paneltest.Change(t, s, func(c *server.Config) { c.Kind = platform.KindPaper })
	for _, c := range []struct{ jar, file, text, want string }{
		{"voicechat-bukkit-2.5.jar", "", "", "[UDP 24454]"},
		{"voicechat-bukkit-2.5.jar", "plugins/voicechat/voicechat-server.properties", "# port\nport=24500\r\nbind_address=\n", "[UDP 24500]"},
		{"voicechat-bukkit-2.5.jar", "plugins/voicechat/voicechat-server.properties", "port=-1\n", "[UDP 45871]"},
		{"voicechat-bukkit-2.5.jar.disabled", "", "", ""},
		{"PlasmoVoice-Paper-2.1.jar", "", "", "[UDP 45871]"},
		{"PlasmoVoice-Paper-2.1.jar", "plugins/PlasmoVoice/config.toml", "server_id = \"x\"\n\n[host]\n# Server IP\nip = \"0.0.0.0\"\nport = 30001\n[host.public]\nport = 9\n", "[UDP 30001]"},
		{"bluemap-5.4-paper.jar", "plugins/BlueMap/webserver.conf", "enabled: true\nwebroot: \"x\"\nport: 8200\n", "[TCP 8200]"},
		{"bluemap-5.4-paper.jar", "plugins/BlueMap/webserver.conf", "enabled: false\nport: 8200\n", ""},
		{"Dynmap-3.7-spigot.jar", "plugins/dynmap/configuration.txt", "#webserver-port: 1\nwebserver-port: 8124\n", "[TCP 8124]"},
		{"squaremap-paper-1.3.jar", "plugins/squaremap/config.yml", "settings:\n  internal-webserver:\n    enabled: true\n    bind: 0.0.0.0\n    port: 8081\n", "[TCP 8081]"},
		{"nuvotifier.jar", "plugins/Votifier/config.yml", "host: 0.0.0.0\nport: 8193\n", "[TCP 8193]"},
		{"bluemap.jar", "plugins/BlueMap/webserver.conf", "port: 99999\n", ""},
		{"bluemap.jar", "plugins/BlueMap/webserver.conf", "port: 22\n", "refused"},
	} {
		must(t, os.RemoveAll(filepath.Join(s.FilesDir(), "plugins")))
		paneltest.Write(t, s, "plugins/"+c.jar, "x")
		if c.file != "" {
			paneltest.Write(t, s, c.file, c.text)
		}
		got := ""
		for _, it := range f.list() {
			if it.About != "" {
				got = fmt.Sprint(it.Ports)
				if it.Blocked != "" {
					got = "refused"
				}
			}
		}
		if got != c.want {
			t.Errorf("%s with %q: got %q, want %q", c.jar, c.text, got, c.want)
		}
	}
}

func TestBedrockAndPanel(t *testing.T) {
	f, s, _ := start(t)
	paneltest.Change(t, s, func(c *server.Config) { c.Kind = platform.KindBedrock })
	must(t, s.SetProperties([]platform.Property{{Key: "server-udp-ports", Value: "19140-19142"}}))
	it, _ := f.item("abc-bedrock")
	same(t, it.Ports, []Port{{45871, "tcp"}, {19140, "udp"}, {19141, "udp"}, {19142, "udp"}})
	must(t, s.SetProperties([]platform.Property{{Key: "server-udp-ports", Value: "20000-50000"}}))
	if it, _ = f.item("abc-bedrock"); it.Blocked == "" || len(it.Ports) > maxPorts+1 {
		t.Errorf("a huge range is offered: %d ports, %q", len(it.Ports), it.Blocked)
	}

	for want, p := range map[string]Panel{
		"without HTTPS": {Port: 8080}, "only this computer": {Port: 8080, Local: true},
		"the proxy's port": {Port: 8080, Local: true, Proxied: true}, "": {Port: 443, HTTPS: true},
	} {
		f.Panel = func() Panel { return p }
		it, _ := f.item("panel")
		if !strings.Contains(it.Blocked, want) || want == "" && it.Blocked != "" {
			t.Errorf("%+v: %q", p, it.Blocked)
		}
	}
}

// Whatever answers for the router can't send CraftWarden anywhere else.
func TestOnlyTheRouterIsAsked(t *testing.T) {
	f, _, h := start(t)
	asked := false
	other := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { asked = true; io.WriteString(w, aboutHome) }))
	ln, err := net.Listen("tcp", "127.0.0.2:0")
	if err != nil {
		t.Skip(err)
	}
	other.Listener = ln
	other.Start()
	defer other.Close()
	for _, where := range []string{other.URL + "/root.xml", "file:///etc/passwd", "http://localhost/", "http://127.0.0.1@127.0.0.2/"} {
		h.set(func() { h.location = where })
		if f.Look(t.Context()).Found || asked {
			t.Errorf("%s was believed", where)
		}
	}
}

func TestOutside(t *testing.T) {
	f, _, h := start(t)
	answer := "203.0.113.5\n"
	web := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, answer) }))
	defer web.Close()
	f.outside = web.URL
	st, err := f.Outside(t.Context())
	must(t, err)
	same(t, st.Way, WayGood)
	answer = "198.51.100.7"
	st, err = f.Outside(t.Context())
	must(t, err)
	same(t, []any{st.Way, st.Outside}, []any{WayDiffers, "198.51.100.7"})
	// With a new address, the old comparison says nothing.
	h.set(func() { h.external = "203.0.113.99" })
	same(t, f.Look(t.Context()).Way, WayGood)
	for _, answer = range []string{"<html>", "10.0.0.1", ""} {
		_, err = f.Outside(t.Context())
		refused(t, err, "could not ask")
	}
}

func TestWay(t *testing.T) {
	same(t, way(false, netip.MustParseAddr("192.168.1.2"), netip.Addr{}, netip.MustParseAddr("203.0.113.5")), WayUnknown)
	for _, c := range []struct{ local, external, outside, want string }{
		{"192.168.1.2", "203.0.113.5", "", WayGood}, {"192.168.1.2", "100.64.0.1", "", WayCGNAT},
		{"192.168.1.2", "100.127.255.254", "203.0.113.5", WayCGNAT}, {"192.168.1.2", "100.128.0.1", "", WayGood},
		{"192.168.1.2", "192.0.0.2", "", WayCGNAT}, {"192.168.1.2", "192.168.0.10", "", WayDouble},
		{"192.168.1.2", "172.16.4.4", "", WayDouble}, {"192.168.1.2", "0.0.0.0", "", WayUnknown},
		{"192.168.1.2", "", "203.0.113.5", WayHidden}, {"203.0.113.9", "", "", WayDirect}, {"", "", "", WayUnknown},
	} {
		a := func(s string) netip.Addr { x, _ := netip.ParseAddr(s); return x }
		if got := way(true, a(c.local), a(c.external), a(c.outside)); got != c.want {
			t.Errorf("%+v: %q", c, got)
		}
	}
}

func TestGateway(t *testing.T) {
	linux := "Iface\tDestination\tGateway \tFlags\tRefCnt\tUse\tMetric\tMask\t\tMTU\tWindow\tIRTT\n" +
		"wlan0\t00000000\t0102A8C0\t0003\t0\t0\t600\t00000000\t0\t0\t0\neth0\t00000000\t0101A8C0\t0003\t0\t0\t100\t00000000\t0\t0\t0\neth0\t0001A8C0\t00000000\t0001\t0\t0\t100\t00FFFFFF\t0\t0\t0\n"
	same(t, gatewayLinux(linux), "192.168.1.1")
	windows := "Aktive Routen:\r\n     Netzwerkziel    Netzwerkmaske          Gateway    Schnittstelle Metrik\r\n          0.0.0.0          0.0.0.0      192.168.2.1    192.168.2.30     35\r\n          0.0.0.0          0.0.0.0      192.168.1.1    192.168.1.20     25\r\n"
	same(t, gatewayWindows(windows), "192.168.1.1")
	same(t, gatewayMac("   route to: default\ndestination: default\n       mask: default\n    gateway: 192.168.1.1\n  interface: en0\n"), "192.168.1.1")
	for _, none := range []netip.Addr{gatewayLinux(""), gatewayWindows("x"), gatewayMac("gateway: link#5")} {
		same(t, none.IsValid(), false)
	}
}

// A router that only speaks NAT-PMP.
func TestNATPMP(t *testing.T) {
	f, _, _ := start(t)
	conn, err := net.ListenPacket("udp4", "127.0.0.1:0")
	must(t, err)
	defer conn.Close()
	var mu sync.Mutex
	leases, gives := map[string]uint32{}, 0
	lasts := func(key string) uint32 { mu.Lock(); defer mu.Unlock(); return leases[key] }
	go func() {
		b := make([]byte, 64)
		for {
			n, from, err := conn.ReadFrom(b)
			if err != nil {
				return
			}
			if n == 2 {
				conn.WriteTo([]byte{0, 128, 0, 0, 0, 0, 0, 1, 100, 64, 0, 7}, from)
				continue
			}
			mu.Lock()
			out := make([]byte, 16)
			out[1] = b[1] | 128
			copy(out[8:], b[4:12])
			if gives != 0 {
				binary.BigEndian.PutUint16(out[10:], uint16(gives))
			}
			leases[fmt.Sprint(b[1], binary.BigEndian.Uint16(b[4:]))] = binary.BigEndian.Uint32(b[8:])
			mu.Unlock()
			conn.WriteTo(out, from)
		}
	}()
	f.finder.ssdpPort, f.finder.pmpPort = deadPort(t), conn.LocalAddr().(*net.UDPAddr).Port
	st := f.Look(t.Context())
	same(t, []any{st.How, st.External, st.Way}, []any{"NAT-PMP", "100.64.0.7", WayCGNAT})
	ports := []Port{{45871, "tcp"}}
	_, st, err = f.Open(t.Context(), "abc-java", ports)
	must(t, err)
	it := one(t, st, "abc-java")
	same(t, []any{it.State, it.Ours, lasts("2 45871")}, []any{stateOpen, true, 3600})
	_, st, err = f.Close(t.Context(), "abc-java")
	must(t, err)
	same(t, []any{one(t, st, "abc-java").State, lasts("2 45871")}, []any{stateClosed, 0})
	// Another device has the port, so the router offers a different one.
	mu.Lock()
	gives = 50000
	mu.Unlock()
	_, _, err = f.Open(t.Context(), "abc-java", ports)
	refused(t, err, "already uses this port")
	same(t, lasts("2 45871"), 0)
}

func TestNoNetwork(t *testing.T) {
	f, _, _ := start(t)
	f.finder.gateway = func(context.Context) (netip.Addr, error) { return netip.Addr{}, errors.New("no route") }
	st := f.Look(t.Context())
	same(t, []any{st.Asked, st.Found, st.Problem}, []any{true, false, errNoGateway.Error()})
}
