package content

// Bedrock players on Java servers, through Geyser and Floodgate. Geyser comes
// from its own download service; what it needs beside it comes from Modrinth.

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"net"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"craftwarden/internal/apierr"
	"craftwarden/internal/catalog"
	"craftwarden/internal/platform"
	"craftwarden/internal/server"
)

const (
	SourceGeyser = "geyser"

	// Modrinth's ids.
	geyserProject    = "wKkoqHrH"
	floodgateProject = "bWrNNfkb"
	ViaProject       = "P1OZGk5p"
	FabricAPIProject = "P7dR8mSH"

	firstBedrockPort = 19132
	// geyserConfigVersion is the layout of the config.yml we start a server
	// with. A newer Geyser upgrades it by itself.
	geyserConfigVersion = 12
	oldestGeyserPaper   = "1.20.5"
)

// GeyserStatus is the state of a server's Bedrock switch.
type GeyserStatus struct {
	Available    bool     `json:"available"` // it can be turned on, or is on
	Reason       string   `json:"reason"`    // why it can't
	Enabled      bool     `json:"enabled"`
	Port         *int     `json:"port"`         // null while off
	AlsoInstalls []string `json:"alsoInstalls"` // other projects turning it on adds
}

type geyserBuild struct {
	Version   string    `json:"version"`
	Build     int       `json:"build"`
	Time      time.Time `json:"time"`
	Downloads map[string]struct {
		Name   string `json:"name"`
		SHA256 string `json:"sha256"`
	} `json:"downloads"`
}

// latestGeyser asks for the newest build of "geyser" or "floodgate".
func latestGeyser(ctx context.Context, in *platform.Installer, project string) (geyserBuild, error) {
	var b geyserBuild
	err := in.GetJSON(ctx, in.GeyserURL+"/"+project+"/versions/latest/builds/latest", &b)
	if err == nil && (b.Version == "" || b.Build <= 0) {
		err = errors.New("the answer names no build")
	}
	if err != nil {
		return b, apierr.New(502, "could not reach GeyserMC's downloads; try again shortly ("+err.Error()+")")
	}
	return b, nil
}

// geyserSpeaks remembers which Minecraft versions the newest Geyser speaks, so
// that opening Settings doesn't ask Modrinth every time.
var geyserSpeaks = struct {
	sync.Mutex
	m map[string]speaks
}{m: map[string]speaks{}}

type speaks struct {
	versions []string
	asked    time.Time
}

// nativeVersions lists the Java versions the newest Geyser for a mod loader
// speaks. Geyser connects as a player of the newest version, so this is also
// what a Paper server needs ViaVersion to accept.
func nativeVersions(ctx context.Context, in *platform.Installer, loader string) ([]string, error) {
	mr := in.Modrinth
	key := mr.API + " " + loader
	geyserSpeaks.Lock()
	known, ok := geyserSpeaks.m[key]
	geyserSpeaks.Unlock()
	if ok && time.Since(known.asked) < 10*time.Minute {
		return known.versions, nil
	}
	list, err := mr.Versions(ctx, geyserProject, []string{loader}, "")
	if err != nil {
		return nil, err
	}
	var newest catalog.Version
	for _, v := range list {
		if v.ProjectID == geyserProject && slices.Contains(v.Loaders, loader) && v.Published.After(newest.Published) {
			newest = v
		}
	}
	if len(newest.GameVersions) == 0 {
		return nil, apierr.New(502, "Modrinth doesn't say which Minecraft version Geyser speaks; try again later")
	}
	geyserSpeaks.Lock()
	geyserSpeaks.m[key] = speaks{newest.GameVersions, time.Now()}
	geyserSpeaks.Unlock()
	return newest.GameVersions, nil
}

// GeyserNeeds is what turning the switch on would take.
type GeyserNeeds struct {
	Via bool // the server is older than what Geyser speaks
}

// geyserFits says whether this server can have Geyser. A refusal is a
// apierr.Error with status 409 whose message is the reason.
func (s *Server) geyserFits(ctx context.Context) (Place, GeyserNeeds, error) {
	var needs GeyserNeeds
	kind := s.Config().Kind
	if !server.TakesGeyser(kind) {
		return Place{}, needs, apierr.Conflict("Bedrock players can join Paper, Fabric and NeoForge servers, not this type.")
	}
	c, err := s.Place()
	if err != nil {
		return c, needs, err
	}
	needs, err = s.GeyserFitsAt(ctx, kind, c)
	return c, needs, err
}

// GeyserFitsAt says whether Geyser can run on c's Minecraft version, which for
// an update is not yet the server's.
func (s *Server) GeyserFitsAt(ctx context.Context, kind string, c Place) (GeyserNeeds, error) {
	var needs GeyserNeeds
	name := map[string]string{platform.KindPaper: "Paper", platform.KindFabric: "Fabric", platform.KindNeoForge: "NeoForge"}[kind]
	if kind == platform.KindPaper {
		if platform.CompareVersions(c.Game, oldestGeyserPaper) < 0 {
			return needs, apierr.Conflict("Geyser needs Paper " + oldestGeyserPaper + " or later.")
		}
		native, err := nativeVersions(ctx, s.all.Installer, platform.KindFabric)
		if err != nil {
			return needs, err
		}
		if !slices.Contains(native, c.Game) {
			newest := slices.MaxFunc(native, platform.CompareVersions)
			if platform.CompareVersions(c.Game, newest) > 0 {
				return needs, apierr.Conflict("Geyser doesn't support Minecraft " + c.Game + " yet; try again after it updates.")
			}
			needs.Via = true
		}
		return needs, nil
	}
	native, err := nativeVersions(ctx, s.all.Installer, kind)
	if err != nil {
		return needs, err
	}
	if !slices.Contains(native, c.Game) {
		return needs, apierr.Conflict(fmt.Sprintf("Geyser on %s works only with the latest Java version, Minecraft %s, and this server runs %s.",
			name, slices.MaxFunc(native, platform.CompareVersions), c.Game))
	}
	list, err := s.all.Installer.Modrinth.Versions(ctx, floodgateProject, c.Loaders, c.Game)
	if err != nil {
		return needs, err
	}
	if _, ok := NewestOf(slices.DeleteFunc(list, func(v catalog.Version) bool { return !c.Fits(v) })); !ok {
		return needs, apierr.Conflict(fmt.Sprintf("Floodgate has no version for %s on Minecraft %s yet, so Bedrock players couldn't join.", name, c.Game))
	}
	return needs, nil
}

// GeyserVersions lists the Minecraft versions that a new Paper server can have
// Geyser on, newest first.
func (m *Mods) GeyserVersions(ctx context.Context) ([]string, error) {
	paper, err := m.Installer.Platform(platform.KindPaper)
	if err != nil {
		return nil, err
	}
	versions, err := paper.Versions(ctx)
	if err != nil {
		return nil, err
	}
	native, err := nativeVersions(ctx, m.Installer, platform.KindFabric)
	if err != nil {
		return nil, err
	}
	newest := slices.MaxFunc(native, platform.CompareVersions)
	out := []string{}
	for _, v := range versions {
		if platform.CompareVersions(v, oldestGeyserPaper) >= 0 && platform.CompareVersions(v, newest) <= 0 {
			out = append(out, v)
		}
	}
	return out, nil
}

// AddWanted turns Geyser on for a server that was created to have it, once it
// is set up. The server works without it too, so a failure is only told.
func (s *Server) AddWanted(ctx context.Context) {
	if !s.Config().WantsGeyser {
		return
	}
	err := s.SetGeyser(ctx, true)
	// Not tried again by itself: the switch in the settings is there for that.
	if e := s.Change(func(cfg *server.Config) error { cfg.WantsGeyser = false; return nil }); e != nil {
		log.Printf("%s: %v", s.Dir, e)
	}
	if err != nil {
		s.Say("Geyser and Floodgate were not added: " + strings.TrimSuffix(err.Error(), ".") +
			". The server works without them. To try again, turn on Bedrock players under General.")
	}
}

// GeyserDownload is one of GeyserMC's own builds.
type GeyserDownload struct{ URL, SHA256 string }

// GeyserRecord looks up the newest "geyser" or "floodgate" from GeyserMC for a
// kind of server.
func GeyserRecord(ctx context.Context, in *platform.Installer, project, kind string) (Record, GeyserDownload, error) {
	var none Record
	system, name, id, client := kind, "Geyser", geyserProject, "unsupported"
	if kind == platform.KindPaper {
		system = "spigot"
	}
	if project == "floodgate" {
		name, id = "Floodgate", floodgateProject
	}
	build, err := latestGeyser(ctx, in, project)
	if err != nil {
		return none, GeyserDownload{}, err
	}
	file, ok := build.Downloads[system]
	if !ok {
		return none, GeyserDownload{}, fmt.Errorf("%s has no download for this type of server", name)
	}
	if err := CleanJarName(file.Name); err != nil {
		return none, GeyserDownload{}, err
	}
	url := fmt.Sprintf("%s/%s/versions/%s/builds/%d/downloads/%s", in.GeyserURL, project, build.Version, build.Build, system)
	return Record{
		File: file.Name, Name: name, ProjectID: id, Version: fmt.Sprintf("%s-b%d", build.Version, build.Build),
		Published: build.Time, ServerSide: "required", ClientSide: client, Source: SourceGeyser,
	}, GeyserDownload{url, file.SHA256}, nil
}

// FromGeyserMC names the project a Geyser file is downloaded as, or "" for one
// that comes from Modrinth: Floodgate does on mod loaders.
func FromGeyserMC(kind string, r Record) string {
	switch {
	case r.ProjectID == geyserProject || jarNamed(strings.ToLower(r.File), "geyser"):
		return "geyser"
	case kind == platform.KindPaper && (r.ProjectID == floodgateProject || jarNamed(strings.ToLower(r.File), "floodgate")):
		return "floodgate"
	}
	return ""
}

// Geyser reports the switch.
func (s *Server) Geyser(ctx context.Context) (GeyserStatus, error) {
	st := GeyserStatus{AlsoInstalls: []string{}}
	cfg := s.Config()
	on, port := cfg.Geyser, cfg.BedrockPort
	if on {
		st.Available, st.Enabled, st.Port = true, true, &port
		return st, nil
	}
	_, needs, err := s.geyserFits(ctx)
	if e, ok := errors.AsType[apierr.Error](err); ok {
		st.Reason = e.Message
		return st, nil
	}
	if err != nil {
		return st, err
	}
	st.Available = true
	if needs.Via {
		st.AlsoInstalls = append(st.AlsoInstalls, "ViaVersion")
	}
	return st, nil
}

// SetGeyser turns Bedrock players on or off. Turning it on downloads in a job.
func (s *Server) SetGeyser(ctx context.Context, enabled bool) error {
	if !enabled {
		return s.disableGeyser()
	}
	if s.Config().Link != nil {
		return apierr.Conflict("a world of a network can't have Bedrock players yet; remove it from the network first")
	}
	c, needs, err := s.geyserFits(ctx)
	if err != nil {
		return err
	}
	have, err := s.Scan(ctx, c)
	if err != nil {
		return err
	}
	records, err := s.Records()
	if err != nil {
		return err
	}
	// The projects and whether Geyser's own files are already there.
	present := map[string]bool{}
	for _, in := range have {
		name := strings.ToLower(in.File)
		isGeyser := in.ProjectID == geyserProject || jarNamed(name, "geyser")
		isFloodgate := in.ProjectID == floodgateProject || jarNamed(name, "floodgate")
		switch {
		case records[in.File].Source == SourceGeyser && in.Enabled:
			present[records[in.File].ProjectID] = true
		case isGeyser || isFloodgate:
			return apierr.Conflict(in.Name + " is already on this server; remove it first, then turn this on.")
		case in.ProjectID == ViaProject || in.ProjectID == FabricAPIProject:
			if !in.Enabled && (in.ProjectID == FabricAPIProject || needs.Via) {
				return apierr.Conflict(in.Name + " is turned off; turn it on first.")
			}
			present[in.ProjectID] = true
		}
	}

	// What Modrinth provides, worked out before anything changes.
	kind := c.Loaders[0]
	var wanted []string
	if needs.Via {
		wanted = append(wanted, ViaProject)
	}
	if kind == platform.KindFabric {
		wanted = append(wanted, FabricAPIProject)
	}
	if kind != platform.KindPaper {
		wanted = append(wanted, floodgateProject)
	}
	var downloads []planned
	for _, project := range wanted {
		if present[project] {
			continue
		}
		plan, err := s.Plan(ctx, "", project, "")
		if err != nil {
			return err
		}
		if len(plan.Conflicts) > 0 {
			return apierr.Conflict(strings.Join(plan.Conflicts, "; "))
		}
		for _, d := range plan.Downloads {
			if !slices.ContainsFunc(downloads, func(x planned) bool { return x.Record.ProjectID == d.Record.ProjectID }) {
				if d.Record.ProjectID == floodgateProject {
					d.Record.Source = SourceGeyser
				}
				downloads = append(downloads, d)
			}
		}
	}

	if _, err := s.all.reserveBedrockPort(s.Server); err != nil {
		return err
	}

	defer s.all.Hub.Notify()
	return s.Hold(func(h server.Held) error {
		if !server.Stopped(h.Look().State) {
			return apierr.Conflict("stop the server first")
		}
		// JobReplace also keeps the server from starting halfway through.
		return h.Start(server.Work{Kind: server.JobReplace, Step: "Setting up Geyser", Do: func(report func(string, int)) error {
			if err := s.installGeyser(context.Background(), c, present, downloads, report); err != nil {
				return fmt.Errorf("could not turn on Bedrock players: %w", err)
			}
			return nil
		}})
	})
}

// OwnedByGeyser reports whether a file came with the switch. A restored backup
// can bring back an older jar than content.json remembers, so the name counts
// too; turning the switch on is refused while any other such file is there.
func OwnedByGeyser(records map[string]Record, file string) bool {
	name := strings.ToLower(file)
	return strings.HasSuffix(name, ".jar") &&
		(records[file].Source == SourceGeyser || jarNamed(name, "geyser") || jarNamed(name, "floodgate"))
}

// jarNamed reports whether a file looks like the project's own download, as
// opposed to an add-on for it.
func jarNamed(file, project string) bool {
	return file == project+".jar" || slices.ContainsFunc([]string{"-spigot", "-fabric", "-neoforge"}, func(p string) bool {
		return strings.HasPrefix(file, project+p)
	})
}

// installGeyser fetches what is missing, writes Geyser's settings and only
// then moves the files in and records that the switch is on.
func (s *Server) installGeyser(ctx context.Context, c Place, present map[string]bool, downloads []planned,
	report func(string, int)) error {
	in := s.all.Installer
	stage, err := os.MkdirTemp(s.Dir, "download-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stage)

	kind := c.Loaders[0]
	own := []struct{ project, id string }{{"geyser", geyserProject}}
	if kind == platform.KindPaper {
		own = append(own, struct{ project, id string }{"floodgate", floodgateProject})
	}
	var files []planned
	for _, o := range own {
		if present[o.id] {
			continue
		}
		rec, from, err := GeyserRecord(ctx, in, o.project, kind)
		if err != nil {
			return err
		}
		step := "Downloading " + rec.Name
		report(step, 0)
		dest := filepath.Join(stage, rec.File)
		if err := in.Download(ctx, from.URL, dest, sha256.New(), from.SHA256, func(pct int) { report(step, pct) }); err != nil {
			return fmt.Errorf("%s: %w", rec.Name, err)
		}
		root, err := os.OpenRoot(stage)
		if err != nil {
			return err
		}
		rec.SHA512, err = HashFile(root, dest, rec.File)
		root.Close()
		if err != nil {
			return err
		}
		files = append(files, planned{enabled: true, Record: rec})
	}
	for i, d := range downloads {
		step := fmt.Sprintf("Downloading %s (%d of %d)", d.Record.Name, i+1, len(downloads))
		report(step, 0)
		if err := in.Modrinth.Download(ctx, d.File, filepath.Join(stage, d.Record.File), func(pct int) { report(step, pct) }); err != nil {
			return fmt.Errorf("%s: %w", d.Record.Name, err)
		}
		files = append(files, d)
	}

	if err := s.writeGeyserConfig(kind, s.Config().BedrockPort, true); err != nil {
		return err
	}
	if err := s.Commit(c, stage, files, true); err != nil {
		return err
	}
	return s.Change(func(cfg *server.Config) error {
		cfg.Geyser = true
		return nil
	})
}

// disableGeyser moves Geyser and Floodgate to the trash. Their settings and
// Floodgate's key stay, so turning it on again changes nothing for players.
// ViaVersion and Fabric API stay too: other things may use them.
func (s *Server) disableGeyser() error {
	if !s.Config().Geyser {
		return nil
	}
	c, err := s.Place()
	if err != nil {
		return err
	}
	return s.holdStopped(func(h server.Held) error {
		// Opened under the lock, so a restore or update can't have swapped the
		// folder in between.
		root, err := s.Root()
		if err != nil {
			return err
		}
		defer root.Close()
		records, err := s.ReadRecords()
		if err != nil {
			return err
		}
		entries, err := fs.ReadDir(root.FS(), c.Folder)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		var done Moves
		for _, e := range entries {
			file := strings.TrimSuffix(e.Name(), DisabledExt)
			if e.IsDir() || !OwnedByGeyser(records, file) {
				continue
			}
			// Both forms of a name go together, so a second entry finds nothing.
			if err := s.moveToTrash(root, c, file, &done); err != nil {
				done.Undo()
				return err
			}
			delete(records, file)
		}
		old := h.Look().Config
		err = h.Change(func(cfg *server.Config) error {
			cfg.Geyser = false
			return nil
		})
		if err == nil {
			if err = s.writeRecords(records); err != nil {
				_ = h.PutBack(old)
			}
		}
		if err != nil {
			done.Undo()
		}
		return err
	})
}

// --- Ports ---

// bedrockPortFree reports whether nothing holds the port. Geyser uses it over
// UDP, and over TCP for players to find the server.
func bedrockPortFree(port int) bool {
	udp, err := net.ListenPacket("udp", ":"+strconv.Itoa(port))
	if err != nil {
		return false
	}
	udp.Close()
	tcp, err := net.Listen("tcp", ":"+strconv.Itoa(port))
	if err != nil {
		return false
	}
	tcp.Close()
	return true
}

// reserveBedrockPort gives the server a port no other server has, keeping the
// one it had if that is still free.
func (m *Mods) reserveBedrockPort(s *server.Server) (port int, err error) {
	err = m.HoldPorts(s, func(taken map[int]bool) error {
		return s.Change(func(cfg *server.Config) error {
			port = cfg.BedrockPort
			if port == 0 || taken[port] || !bedrockPortFree(port) {
				for port = firstBedrockPort; taken[port] || !bedrockPortFree(port); port++ {
					if port >= firstBedrockPort+200 {
						return apierr.Conflict("no free port was found for Bedrock players, starting at 19132")
					}
				}
			}
			cfg.BedrockPort = port
			return nil
		})
	})
	if err != nil {
		return 0, err
	}
	return port, nil
}

// PrepareGeyser runs before a start: the port has to be free and in Geyser's
// config.
func (s *Server) PrepareGeyser(cfg server.Config) error {
	if !cfg.Geyser {
		return nil
	}
	if !bedrockPortFree(cfg.BedrockPort) {
		return apierr.Conflict(fmt.Sprintf("port %d, used for Bedrock players, is already in use; stop the other program, or turn Bedrock players off and on again on the General tab", cfg.BedrockPort))
	}
	return s.writeGeyserConfig(cfg.Kind, cfg.BedrockPort, false)
}

// --- Geyser's config.yml ---

func geyserConfigPath(kind string) string {
	switch kind {
	case platform.KindFabric:
		return "config/Geyser-Fabric/config.yml"
	case platform.KindNeoForge:
		return "config/Geyser-NeoForge/config.yml"
	}
	return "plugins/Geyser-Spigot/config.yml"
}

// writeGeyserConfig sets the port, and with setAuth the sign-in type, leaving
// every other line as it was. Geyser adds the other settings when it starts.
func (s *Server) writeGeyserConfig(kind string, port int, setAuth bool) error {
	root, err := s.Root()
	if err != nil {
		return err
	}
	defer root.Close()
	name := geyserConfigPath(kind)
	b, err := root.ReadFile(name)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		b = fmt.Appendf(nil, "bedrock:\n  port: %d\njava:\n  auth-type: floodgate\nconfig-version: %d\n", port, geyserConfigVersion)
		if err := root.MkdirAll(path.Dir(name), 0o755); err != nil {
			return err
		}
	case err != nil:
		return err
	default:
		text, ok := setYAML(string(b), "bedrock", "port", strconv.Itoa(port))
		if ok && setAuth {
			// Before 2.x's "java" the section was called "remote".
			section := "java"
			if !hasSection(text, section) && hasSection(text, "remote") {
				section = "remote"
			}
			text, ok = setYAML(text, section, "auth-type", "floodgate")
		}
		if !ok {
			return apierr.Conflict("CraftWarden can't read " + name + "; fix it or delete it, and Geyser makes a new one")
		}
		if text == string(b) {
			return nil
		}
		b = []byte(text)
	}
	tmp := name + ".tmp"
	if err := root.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return root.Rename(tmp, name)
}

// sectionLine returns the index of the line that opens a top-level block, or -1.
func sectionLine(lines []string, section string) int {
	return slices.IndexFunc(lines, func(l string) bool {
		rest, ok := strings.CutPrefix(strings.TrimPrefix(l, "\ufeff"), section+":")
		return ok && (strings.TrimSpace(rest) == "" || strings.HasPrefix(strings.TrimSpace(rest), "#"))
	})
}

func hasSection(text, section string) bool {
	return sectionLine(strings.Split(text, "\n"), section) >= 0
}

// setYAML sets section.key in block-style YAML, changing only that line. It
// reports false if the section is written some other way.
func setYAML(text, section, key, value string) (string, bool) {
	end := "\n"
	if strings.Contains(text, "\r\n") {
		end = "\r\n"
	}
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	at := sectionLine(lines, section)
	if at < 0 {
		for _, l := range lines {
			if strings.HasPrefix(l, section+":") {
				return text, false
			}
		}
		if text != "" && !strings.HasSuffix(text, "\n") {
			text += end
		}
		return text + section + ":" + end + "  " + key + ": " + value + end, true
	}
	indent := ""
	for i := at + 1; i < len(lines); i++ {
		trimmed := strings.TrimLeft(lines[i], " ")
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		depth := lines[i][:len(lines[i])-len(trimmed)]
		if depth == "" {
			break // the next top-level key
		}
		if indent == "" {
			indent = depth
		}
		if depth == indent && strings.HasPrefix(trimmed, key+":") {
			lines[i] = indent + key + ": " + value
			return strings.Join(lines, end), true
		}
	}
	if indent == "" {
		indent = "  "
	}
	lines = slices.Insert(lines, at+1, indent+key+": "+value)
	return strings.Join(lines, end), true
}
