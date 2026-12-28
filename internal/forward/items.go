package forward

// What needs a port: the servers and networks, what their mods and plugins
// open beside them, and the panel itself.

import (
	"net/netip"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"craftwarden/internal/auth"
	"craftwarden/internal/platform"
	"craftwarden/internal/server"
)

// Item is one thing that others connect to.
type Item struct {
	ID     string `json:"id"`
	Server string `json:"server"` // whose it is: a server's id, a network's, or "" for the panel
	Name   string `json:"name"`   // of the server or network
	Kind   string `json:"kind"`   // one of those below
	About  string `json:"about"`  // the mod or plugin, for voice, map and votes
	Ports  []Port `json:"ports"`
	// Running says whether what it belongs to is on.
	Running bool `json:"running"`
	// Blocked is why CraftWarden won't open it; Warning what to know before.
	Blocked string `json:"blocked"`
	Warning string `json:"warning"`

	// claimed says that it is blocked only by what the file of another server,
	// which isn't running, says. That is no reason to close a port that is open:
	// whoever may change one server's files could close every other's.
	claimed bool
}

const (
	kindJava    = "java"
	kindBedrock = "bedrock"
	kindNetwork = "network"
	kindVoice   = "voice"
	kindMap     = "map"
	kindVotes   = "votes"
	kindPanel   = "panel"

	maxPorts   = 16      // of one item
	maxSetting = 1 << 20 // bytes of a mod's settings
)

// Panel is how the panel itself is reached.
type Panel struct {
	Port    int
	Local   bool // only from this computer
	HTTPS   bool
	Proxied bool // a proxy on this computer is what others reach
}

// never are ports of programs that should not be reached from the internet.
// Where a server listens can be changed by people who may not open ports, in a
// file, so it could be made to name one of these.
var never = map[int]string{
	1433: "SQL Server", 1900: "device discovery", 2375: "Docker", 2376: "Docker", 3306: "MySQL", 3702: "device discovery", 5353: "device discovery", 3389: "Remote Desktop", 5432: "PostgreSQL", 5900: "screen sharing",
	5985: "Windows remote management", 5986: "Windows remote management", 6379: "Redis", 9200: "Elasticsearch", 11211: "memcached", 27017: "MongoDB",
}

// addon is a mod or plugin that opens a port of its own.
type addon struct {
	jar, name, kind, protocol string
	files                     []string       // its settings, one per kind of server
	port                      *regexp.Regexp // the port, in those
	usual                     int
	off                       *regexp.Regexp // a setting that turns it off
	// own is the number that stands for the server's own port.
	own string
}

var addons = []addon{
	{jar: "voicechat", name: "Simple Voice Chat", kind: kindVoice, protocol: "udp", usual: 24454, own: "-1",
		files: []string{"config/voicechat/voicechat-server.properties", "plugins/voicechat/voicechat-server.properties"},
		port:  regexp.MustCompile(`(?m)^\s*port\s*=\s*(-?\d+)\s*$`)},
	{jar: "plasmovoice", name: "Plasmo Voice", kind: kindVoice, protocol: "udp", usual: 0, own: "0",
		files: []string{"config/plasmovoice/server/config.toml", "plugins/PlasmoVoice/config.toml"},
		port:  regexp.MustCompile(`(?m)^\s*\[host\]\s*(?:[^\[]*\n)??\s*port\s*=\s*(\d+)`)},
	{jar: "bluemap", name: "BlueMap", kind: kindMap, protocol: "tcp", usual: 8100,
		files: []string{"config/bluemap/webserver.conf", "plugins/BlueMap/webserver.conf"},
		port:  regexp.MustCompile(`(?m)^\s*port\s*[:=]\s*(\d+)`), off: regexp.MustCompile(`(?m)^\s*enabled\s*[:=]\s*false`)},
	{jar: "dynmap", name: "Dynmap", kind: kindMap, protocol: "tcp", usual: 8123,
		files: []string{"dynmap/configuration.txt", "plugins/dynmap/configuration.txt"},
		port:  regexp.MustCompile(`(?m)^\s*webserver-port:\s*(\d+)`), off: regexp.MustCompile(`(?m)^\s*disable-webserver:\s*true`)},
	{jar: "squaremap", name: "squaremap", kind: kindMap, protocol: "tcp", usual: 8080,
		files: []string{"config/squaremap/config.yml", "plugins/squaremap/config.yml"},
		port:  regexp.MustCompile(`(?m)^\s+port:\s*(\d+)`), off: regexp.MustCompile(`internal-webserver:\s*\n\s+enabled:\s*false`)},
	{jar: "votifier", name: "Votifier", kind: kindVotes, protocol: "tcp", usual: 8192,
		files: []string{"plugins/Votifier/config.yml", "config/votifier/config.yml"},
		port:  regexp.MustCompile(`(?m)^port:\s*(\d+)`)},
}

// find reports whether the server has the addon turned on.
func (a addon) in(jars []string) bool {
	return slices.ContainsFunc(jars, func(name string) bool {
		return strings.Contains(strings.NewReplacer("-", "", "_", "", " ", "").Replace(name), a.jar)
	})
}

// on is the port the addon listens on, or 0 if it doesn't or can't be told.
func (a addon) on(root *os.Root, own int) int {
	number := strconv.Itoa(a.usual)
	for _, name := range a.files {
		// Not a pipe, which would never end.
		if at, err := root.Stat(name); err != nil || !at.Mode().IsRegular() || at.Size() > maxSetting {
			continue
		}
		b, err := root.ReadFile(name)
		if err != nil {
			return 0
		}
		text := strings.ReplaceAll(string(b), "\r\n", "\n")
		if a.off != nil && a.off.MatchString(text) {
			return 0
		}
		m := a.port.FindStringSubmatch(text)
		if m == nil {
			return 0
		}
		number = m[1]
		break
	}
	if number == a.own {
		return own
	}
	n, err := strconv.Atoi(number)
	if err != nil || n < 1 || n > 65535 {
		return 0
	}
	return n
}

// jars are the names of the mods or plugins that are turned on.
func jars(root *os.Root, folder string) (out []string) {
	if folder == platform.ContentNone {
		return nil
	}
	dir, err := root.Open(folder)
	if err != nil {
		return nil
	}
	defer dir.Close()
	names, _ := dir.Readdirnames(-1)
	for _, n := range names {
		if n = strings.ToLower(n); strings.HasSuffix(n, ".jar") {
			out = append(out, n)
		}
	}
	return out
}

// list is everything that has a port now.
func (f *Forwards) list() []Item {
	out := []Item{}
	private := map[int]bool{usualConsole: true} // the remote consoles in use
	named := map[int][]string{}                 // those only in a file, by whose
	takes := map[string]string{}
	for _, k := range f.m.Installer.Kinds() {
		takes[k.ID] = k.Content
	}
	for _, s := range f.m.All() {
		if !s.Config().Installed {
			continue
		}
		if link := s.Config().Link; link != nil {
			private[link.Port] = true // only its network's proxy may come in there
		}
		out = append(out, f.ofServer(s, takes[s.Config().Kind], private, named)...)
	}
	for _, n := range f.networks.Networks(auth.Principal{Permissions: auth.RolePermissions[auth.RoleAdmin]}) {
		// One with a single world is that world, which is in the list.
		if len(n.Worlds) > 1 {
			out = append(out, Item{ID: "net-" + n.ID, Server: n.ID, Name: n.Name, Kind: kindNetwork,
				Ports: []Port{{n.Port, "tcp"}}, Running: n.State == server.StateRunning || n.State == "partial"})
		}
	}
	panel := f.Panel()
	for i := range out {
		if out[i].Blocked == "" {
			out[i].Blocked = refuse(out[i].Ports, private, panel.Port)
		}
		if out[i].Blocked == "" {
			for _, p := range out[i].Ports {
				if by := named[p.Number]; len(by) > 0 && p.Protocol == "tcp" {
					out[i].claimed = !slices.Contains(by, out[i].Server) && (out[i].Blocked == "" || out[i].claimed)
					out[i].Blocked = consoleBlock(p.Number)
				}
			}
		}
		// A file that names another server's port would open that one instead.
		if other, running := sharing(out[i], out); other != "" && (out[i].Blocked == "" || out[i].claimed) {
			if out[i].About != "" {
				out[i].claimed = !running
				out[i].Blocked = "Its port is that of " + other + ". Give one of them another port."
			} else {
				out[i].Warning = strings.TrimSpace(other + " has the same port, so this opens it for both. " + out[i].Warning)
			}
		}
	}
	if panel.Port != 0 {
		out = append(out, ofPanel(panel))
	}
	return out
}

// usualConsole is the remote console's port when none is set.
const usualConsole = 25575

// sharing names another server or network that players join on one of these
// ports, or is "", and says whether one of those runs.
func sharing(it Item, all []Item) (name string, running bool) {
	for _, other := range all {
		if other.Server == it.Server || other.Kind != kindJava && other.Kind != kindBedrock && other.Kind != kindNetwork {
			continue
		}
		if slices.ContainsFunc(other.Ports, func(p Port) bool { return slices.Contains(it.Ports, p) }) {
			name = other.Name
			running = running || other.Running
		}
	}
	return name, running
}

func consoleBlock(port int) string {
	return "Port " + strconv.Itoa(port) + " is for a server's remote console or a network's inside, which should never be public."
}

// consoles are the ports of a server's remote consoles, as its file has them.
func consoles(props []platform.Property) (out []int) {
	for _, key := range []string{"rcon.port", "management-server-port"} {
		if n, err := strconv.Atoi(strings.TrimSpace(platform.GetProp(props, key, ""))); err == nil && n > 0 {
			out = append(out, n)
		}
	}
	return out
}

// Starting notes the remote consoles of a server about to start: it keeps them
// for as long as it runs, whatever becomes of the file.
func (f *Forwards) Starting(s *server.Server) {
	props, err := s.Properties()
	if err != nil {
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.consoles[s.ID()] = consoles(props)
}

func (f *Forwards) ofServer(s *server.Server, folder string, private map[int]bool, named map[int][]string) (out []Item) {
	look := s.Look()
	running := look.State == server.StateRunning
	item := func(kind, about string, ports ...Port) Item {
		id := s.ID() + "-" + kind
		if about != "" {
			id = s.ID() + "-" + strings.ToLower(strings.ReplaceAll(about, " ", "-"))
		}
		return Item{ID: id, Server: s.ID(), Name: look.Name, Kind: kind, About: about, Ports: ports, Running: running}
	}
	props, err := s.Properties()
	if err != nil {
		return nil
	}
	get := func(key string) string { return platform.GetProp(props, key, "") }
	for _, n := range consoles(props) {
		named[n] = append(named[n], s.ID())
	}
	if !server.Stopped(look.State) {
		f.mu.Lock()
		for _, n := range f.consoles[s.ID()] {
			private[n] = true
		}
		f.mu.Unlock()
	}

	program := f.m.Installer.Program(look.Kind)
	// Players reach a world of a network through its proxy, and nothing else
	// of theirs should come past that.
	if look.Link == nil {
		var game Item
		if program.Java() {
			game = item(kindJava, "", Port{look.Port, "tcp"})
			switch {
			// As Java reads it: anything but "true" is false.
			case !strings.EqualFold(platform.GetProp(props, "online-mode", "true"), "true"):
				game.Warning = "Account checks are off, so anyone can join under any name, also an operator's."
			case !strings.EqualFold(get("white-list"), "true"):
				game.Warning = "Anyone who finds the address can join. To choose who may, let in only allowed players on the Players page."
			}
		} else {
			// Bedrock players find a server over TCP, then play over UDP.
			game = item(kindBedrock, "", Port{look.Port, "tcp"})
			first, last := platform.UDPPorts(props, look.Port)
			for n := first; n <= last && len(game.Ports) <= maxPorts; n++ {
				game.Ports = append(game.Ports, Port{n, "udp"})
			}
			if len(game.Ports) > maxPorts || strings.Contains(get("server-udp-ports"), ":") {
				game.Blocked = "server-udp-ports is set, so forward these by hand."
			}
			if get("allow-list") != "true" {
				game.Warning = "Anyone who finds the address can join. To choose who may, let in only allowed players on the Players page."
			}
		}
		if a, err := netip.ParseAddr(strings.TrimSpace(get("server-ip"))); err == nil && a.IsLoopback() {
			game.Blocked = "server-ip lets only this computer connect. Clear it under Settings, Advanced."
		}
		out = append(out, game)
		if look.Geyser {
			out = append(out, item(kindBedrock, "Geyser", Port{look.BedrockPort, "tcp"}, Port{look.BedrockPort, "udp"}))
		}
	}

	root, err := s.Root()
	if err != nil {
		return out
	}
	defer root.Close()
	have := jars(root, folder)
	for _, a := range addons {
		if !a.in(have) || look.Link != nil && a.kind != kindMap {
			continue
		}
		n := a.on(root, look.Port)
		if n == 0 {
			continue
		}
		it := item(a.kind, a.name, Port{n, a.protocol})
		if a.kind == kindMap {
			it.Warning = "Anyone with the address can look at the map and see where players are, unless " + a.name + " hides them."
		}
		out = append(out, it)
	}
	return out
}

func ofPanel(p Panel) Item {
	it := Item{ID: kindPanel, Name: "CraftWarden", Kind: kindPanel, Ports: []Port{{p.Port, "tcp"}}, Running: true,
		Warning: "Anyone on the internet can then reach the sign-in page. Give every account a strong password and two-step sign-in first."}
	switch {
	case p.Proxied:
		it.Blocked = "Others reach CraftWarden through the proxy on this computer. Forward the proxy's port, usually 443, by hand."
	case p.Local:
		it.Blocked = "CraftWarden accepts only this computer. The README says how to open it to others."
	case !p.HTTPS:
		it.Blocked = "CraftWarden runs without HTTPS, so passwords would cross the internet unprotected. Set up HTTPS first, or use Cloudflare Tunnel."
	}
	return it
}

// refuse says why ports that a server names should stay closed, or "".
func refuse(ports []Port, private map[int]bool, panel int) string {
	for _, p := range ports {
		number := strconv.Itoa(p.Number)
		switch {
		case p.Number < 1024 || p.Number > 65535:
			return "Ports below 1024 belong to other programs, so CraftWarden doesn't open " + number + "."
		case p.Number == panel && p.Protocol == "tcp":
			return "Port " + number + " is CraftWarden's own. Give this another port."
		case private[p.Number] && p.Protocol == "tcp":
			return consoleBlock(p.Number)
		case never[p.Number] != "":
			return "Port " + number + " is usually " + never[p.Number] + ", which should never be public."
		}
	}
	return ""
}
