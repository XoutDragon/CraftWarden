package world

// Bringing a server here that another panel, or nothing, ran until now. Each
// panel has a format of its own for what it knows about a server, but all of
// them keep Minecraft's own files in an ordinary folder, and their backups are
// a .zip or .tar.gz of it. So that folder is all that is read, whoever made it.
// What is pointed at is only ever copied from.

import (
	"archive/tar"
	"bufio"
	"bytes"
	"cmp"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"craftwarden/internal/apierr"
	"craftwarden/internal/content"
	"craftwarden/internal/modpack"
	"craftwarden/internal/platform"
	"craftwarden/internal/server"
	"craftwarden/internal/system"
)

const (
	settingsFile = "server.properties" // every server has one, of either edition
	levelFile    = "level.dat"

	maxSettings   = 1 << 20 // of a file that is read whole
	maxLookedAt   = 20_000  // folders searched for a server
	maxNamedInOne = 5       // of a list in a message
)

// ServerView is a server that was brought here and has not been created yet.
type ServerView struct {
	UploadID string `json:"uploadId"`
	Size     int64  `json:"size"`
	Name     string `json:"name"`
	Kind     string `json:"kind"`    // "" if its files don't say
	Version  string `json:"version"` // the Minecraft its world was last saved by; "" if unknown
	// Whole is false for a world alone, without a server's files.
	Whole bool     `json:"whole"`
	Notes []string `json:"notes"` // what will be different, or is worth knowing
}

type foundServer struct {
	ServerView
	path  string // inside the upload
	saved string // the world's version, which the new server's can't be older than
}

// --- What does not come along ---

// notTaken are names at the top of a server's folder that belong to what ran
// it: the server program, which is downloaded afresh, and files that change how
// Java starts. The EULA is for whoever creates the server to accept.
var notTaken = []string{
	"eula.txt", "libraries", "versions", "cache", "bundler", ".fabric", ".quilt",
	"user_jvm_args.txt", "fabric-server-launcher.properties", ".hotspotrc", ".hotspot_compiler",
}

// programs are the kinds of file at the top that are a program or start one.
var programs = []string{
	".jar", ".exe", ".com", ".scr", ".msi", ".dll", ".so", ".dylib", ".jnilib", ".sh", ".command", ".desktop",
	".bat", ".cmd", ".ps1", ".vbs", ".js", ".jse", ".wsf", ".lnk", ".pif", ".reg",
}

// bedrockTaken is all that is the owner's in a Bedrock server's folder. The rest
// is Mojang's.
var bedrockTaken = slices.Concat(platform.BedrockKeptFiles, platform.BedrockKeptFolders, []string{"behavior_packs", "resource_packs"})

// taken says whether something at the top of a server's folder comes along.
func taken(kind, name string, dir bool) bool {
	// Not ToLower: some systems take letters such as ſ for the plain one.
	is := func(other string) bool { return strings.EqualFold(name, other) }
	if slices.ContainsFunc(notTaken, is) {
		return false
	}
	if kind == platform.KindBedrock {
		return slices.ContainsFunc(bedrockTaken, is)
	}
	return dir || !slices.ContainsFunc(programs, func(ext string) bool { return strings.EqualFold(path.Ext(name), ext) })
}

// quiet are settings that don't come along, with the value that makes that not
// worth mentioning. modpack.MaySet has the reasons.
var quiet = map[string]string{
	"online-mode": "true", "enable-rcon": "false", "enable-query": "false", "server-ip": "",
	"op-permission-level": "4", "function-permission-level": "2", "text-filtering-config": "",
	"default-player-permission-level": "member",
	"management-server-enabled":       "false", "enable-jmx-monitoring": "false",
}

// --- Finding it ---

// shallowest finds the folders with a file of this name that are nearest to the
// top. leave names folders not to look in.
func shallowest(fsys fs.FS, file string, leave func(dir string) bool) ([]string, error) {
	level, looked := []string{"."}, 0
	for depth := 0; depth <= maxDepth && len(level) > 0; depth++ {
		var found, next []string
		for _, dir := range level {
			if looked++; looked > maxLookedAt {
				return nil, nil
			}
			entries, err := fs.ReadDir(fsys, dir)
			if err != nil {
				if dir == "." {
					return nil, err
				}
				continue
			}
			for _, e := range entries {
				p := path.Join(dir, e.Name())
				if e.IsDir() && !leave(p) {
					next = append(next, p)
				} else if e.Name() == file && e.Type().IsRegular() {
					found = append(found, dir)
				}
			}
		}
		if len(found) > 0 {
			return found, nil
		}
		level = next
	}
	return nil, nil
}

// locate finds the one server in a folder, or else the one world.
func locate(fsys fs.FS, leave func(dir string) bool) (at string, whole bool, err error) {
	at, err = onlyOne(fsys, settingsFile, "servers", leave)
	if at != "" || err != nil {
		return at, true, err
	}
	at, err = onlyOne(fsys, levelFile, "worlds", leave)
	if at == "" && err == nil {
		err = notAWorld("there is no Minecraft server or world in it. A server's folder has a server.properties file, and a world's has a level.dat")
	}
	return at, false, err
}

func onlyOne(fsys fs.FS, file, what string, leave func(string) bool) (string, error) {
	found, err := shallowest(fsys, file, leave)
	if err != nil || len(found) == 0 {
		return "", err
	}
	// Paper's separate Nether and End folders belong to the world beside them.
	all := slices.Clone(found)
	found = slices.DeleteFunc(found, func(p string) bool {
		return slices.ContainsFunc(besides, func(suffix string) bool {
			main, ok := strings.CutSuffix(p, suffix)
			return ok && slices.Contains(all, main)
		})
	})
	if len(found) > 1 {
		names := []string{}
		for _, p := range found[:min(len(found), maxNamedInOne)] {
			names = append(names, shown(p))
		}
		if len(found) > maxNamedInOne {
			names = append(names, "…")
		}
		return "", notAWorld(fmt.Sprintf("it holds %d %s (%s). Import them one at a time", len(found), what, strings.Join(names, ", ")))
	}
	return found[0], nil
}

// has says whether there is a file or folder of one of these names.
func has(fsys fs.FS, names ...string) bool {
	return slices.ContainsFunc(names, func(name string) bool {
		_, err := fs.Stat(fsys, name)
		return err == nil
	})
}

// hasJar says whether a folder holds a .jar whose name begins this way.
func hasJar(fsys fs.FS, dir, prefix string) bool {
	entries, _ := fs.ReadDir(fsys, dir)
	return slices.ContainsFunc(entries, func(e fs.DirEntry) bool {
		name := strings.ToLower(e.Name())
		return !e.IsDir() && strings.HasPrefix(name, prefix) && strings.HasSuffix(name, ".jar")
	})
}

// kindOf reads from a server's files what ran it. It is "" where they don't
// say. notes are about what CraftWarden runs in its place.
func kindOf(fsys fs.FS) (kind string, notes []string, err error) {
	if has(fsys, "bedrock_server", "bedrock_server.exe") {
		return platform.KindBedrock, nil, nil
	}
	if has(fsys, ".quilt", "quilt-server-launch.jar", "libraries/org/quiltmc/quilt-loader") {
		return "", nil, notAWorld("it is a Quilt server, which CraftWarden can't run")
	}
	// The whole path to a loader itself: Paper has other libraries that the
	// makers of NeoForge and Fabric publish.
	var loaders []string
	if has(fsys, "libraries/net/neoforged/neoforge", "libraries/net/neoforged/forge") || hasJar(fsys, ".", "neoforge") {
		loaders = append(loaders, platform.KindNeoForge)
	} else if has(fsys, "libraries/net/minecraftforge/forge") || hasJar(fsys, ".", "forge") {
		loaders = append(loaders, platform.KindForge)
	}
	if has(fsys, ".fabric", "fabric-server-launcher.properties", "libraries/net/fabricmc/fabric-loader") || hasJar(fsys, ".", "fabric") {
		loaders = append(loaders, platform.KindFabric)
	}
	bukkit := has(fsys, "bukkit.yml", "spigot.yml")
	plugins := hasJar(fsys, "plugins", "")
	switch {
	case len(loaders) == 1:
		if bukkit && plugins {
			notes = append(notes, "It ran plugins and mods together. CraftWarden sets it up for its mods, so the plugins will not run.")
		}
		return loaders[0], notes, nil
	case len(loaders) > 1:
		return "", nil, nil
	case has(fsys, "purpur.yml", "pufferfish.yml", "leaf.yml", "folia.yml", "config/leaf-global.yml"):
		notes = append(notes, "It ran on a server made from Paper. CraftWarden sets it up as Paper itself, where settings and plugins made only for the other one do nothing.")
		return platform.KindPaper, notes, nil
	case has(fsys, "paper.yml", "config/paper-global.yml") || hasJar(fsys, ".", "paper"):
		return platform.KindPaper, nil, nil
	case bukkit || plugins:
		notes = append(notes, "It is set up as Paper, which runs the plugins made for Spigot and CraftBukkit.")
		return platform.KindPaper, notes, nil
	case hasJar(fsys, "mods", ""):
		return "", nil, nil
	}
	return platform.KindVanilla, nil, nil
}

// --- Taking it in ---

func isTooLong(dir, name string) bool {
	info, err := os.Stat(filepath.Join(dir, name))
	return err == nil && (!info.Mode().IsRegular() || info.Size() > maxSettings)
}

var (
	bungeeRE   = regexp.MustCompile(`(?m)^\s*bungeecord:\s*true\b`)
	velocityRE = regexp.MustCompile(`(?m)^\s*velocity:\s*\r?\n(?:\s+(?:online-mode|secret):.*\r?\n)*\s+enabled:\s*true\b`)
)

// look works out what arrived, and takes out of its settings what must not come
// along. kind is what ran it, if that was read before it was copied.
func (m *Uploads) look(u *upload, at string, whole bool, kind string, notes []string) error {
	dir := filepath.Join(u.dir, filepath.FromSlash(at))
	s := &foundServer{ServerView: ServerView{Size: u.bytes.Load(), Kind: kind, Whole: whole, Notes: notes}, path: at}
	if u.skipped > 0 {
		s.Notes = append(s.Notes, fmt.Sprintf("Left out %d links or files with names that don't work on every computer, such as %s.", u.skipped, strings.Join(u.names, ", ")))
	}
	world := dir
	switch {
	case !whole:
	case kind == platform.KindBedrock:
		if err := s.bedrock(dir); err != nil {
			return err
		}
		u.server = s
		return nil
	default:
		var err error
		if world, err = s.java(dir); err != nil {
			return err
		}
	}
	// The menu pack is hidden on the Datapacks tab, and Paper writes its own again.
	for _, pack := range notOurs {
		if err := os.RemoveAll(filepath.Join(world, content.DatapacksOn, pack)); err != nil {
			return err
		}
	}
	if packs := dataPacks(world); len(packs) > 0 {
		s.Notes = append(s.Notes, "Its data packs come along, and can run commands: "+few(packs)+".")
	}
	if l, err := levelData(filepath.Join(world, levelFile)); err == nil {
		s.saved = l.version
		s.Version = shown(l.version)
		if s.Name == "" && l.name != "world" {
			s.Name = shown(l.name)
		}
		if whole {
			// Nobody's single-player items are at stake on a server.
		} else if owner := ownerItems(dir, l); owner != "" {
			s.Notes = append(s.Notes, owner)
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		if !whole {
			return notAWorld("its level.dat is damaged")
		}
		s.Notes = append(s.Notes, "Its world's level.dat can't be read, so choose the Minecraft version it had yourself.")
	}
	s.Name = cmp.Or(strings.TrimSpace(s.Name), "Imported server")
	u.server = s
	return nil
}

// few lists names that come from a stranger's files.
func few(names []string) string {
	out := []string{}
	for _, name := range names[:min(len(names), maxNamedInOne)] {
		out = append(out, shown(name))
	}
	if more := len(names) - len(out); more > 0 {
		out = append(out, fmt.Sprintf("and %d more", more))
	}
	return strings.Join(out, ", ")
}

// java looks at the files of a Java Edition server, and returns its world.
func (s *foundServer) java(dir string) (world string, err error) {
	for _, name := range []string{settingsFile, "bukkit.yml", "spigot.yml"} {
		if isTooLong(dir, name) {
			return "", notAWorld("its " + name + " is far larger than it should be")
		}
	}
	container, level, err := server.WorldSetting(dir)
	if err != nil {
		return "", notAWorld("its world is kept outside the server's folder. Move it inside, and set level-name in server.properties or world-container in bukkit.yml to match")
	}
	world = filepath.Join(dir, container, level)
	if first, _, _ := strings.Cut(filepath.ToSlash(filepath.Join(container, level)), "/"); !taken(s.Kind, first, true) {
		// The same as when it is copied from a folder, where it stays behind.
		if err := os.RemoveAll(filepath.Join(dir, first)); err != nil {
			return "", err
		}
	}
	if _, err := os.Stat(filepath.Join(world, levelFile)); errors.Is(err, fs.ErrNotExist) {
		s.Notes = append(s.Notes, "There is no world in it: the folder "+shown(filepath.ToSlash(filepath.Join(container, level)))+" is missing or empty. Minecraft will make a new one.")
	}
	file := filepath.Join(dir, settingsFile)
	props, err := platform.ReadProperties(file)
	if err != nil {
		return "", err
	}
	// Of a repeated setting Java uses the last, and only that one is kept.
	props = lastOnly(props)
	s.Name = motdName(platform.GetProp(props, "motd", ""))
	props = s.settings(props, func(p platform.Property) bool {
		// The port is only kept if it is free, which Manager.Add sees to.
		return p.Key == "server-port" || p.Key == "level-name" || modpack.MaySet(p)
	})
	if err := platform.WriteProperties(file, props); err != nil {
		return "", err
	}
	if err := s.operators(dir); err != nil {
		return "", err
	}
	if err := s.restarts(dir); err != nil {
		return "", err
	}
	if matches(dir, "spigot.yml", bungeeRE) || matches(dir, "config/paper-global.yml", velocityRE) {
		s.Notes = append(s.Notes, "It was behind a proxy (BungeeCord or Velocity), and players can't join it directly until that is turned off in spigot.yml or config/paper-global.yml, on the Files page.")
	}
	return world, nil
}

func lastOnly(props []platform.Property) []platform.Property {
	out := []platform.Property{}
	for i, p := range props {
		if !slices.ContainsFunc(props[i+1:], func(q platform.Property) bool { return q.Key == p.Key }) {
			out = append(out, p)
		}
	}
	return out
}

// settings leaves out what may not come along, and says so where it matters.
func (s *foundServer) settings(props []platform.Property, may func(platform.Property) bool) []platform.Property {
	var off []string
	props = slices.DeleteFunc(props, func(p platform.Property) bool {
		if may(p) {
			return false
		}
		was, tell := quiet[p.Key]
		if tell && !strings.EqualFold(strings.TrimSpace(p.Value), was) {
			if p.Key == "online-mode" {
				s.Notes = append(s.Notes, "It let players in without checking their Minecraft accounts (online-mode=false). That check is on again. If the server was meant to run that way, turn it off in Settings before anyone joins, or its players start with nothing.")
			} else {
				off = append(off, p.Key)
			}
		}
		return true
	})
	if len(off) > 0 {
		s.Notes = append(s.Notes, "These settings are back to normal for safety: "+strings.Join(off, ", ")+". You can change them in Settings.")
	}
	return props
}

var motdColour = regexp.MustCompile(`§.`)

// motdName is the server's message as a name, unless it is Minecraft's own.
func motdName(motd string) string {
	motd, _, _ = strings.Cut(motdColour.ReplaceAllString(motd, ""), "\n")
	motd = strings.TrimSpace(shown(motd))
	if strings.EqualFold(motd, "A Minecraft Server") {
		return ""
	}
	return motd
}

// rewriteList reads one of Minecraft's lists, and writes back only what keep
// made of each entry, or nil. Minecraft reads such a file less strictly than Go,
// and must not find someone in it who was not seen here. So a list that can't be
// read stays behind.
func (s *foundServer) rewriteList(dir, name string, keep func(entry map[string]any) any) error {
	file := filepath.Join(dir, name)
	b, err := readShort(dir, name)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	var list []map[string]any
	if err == nil {
		err = json.Unmarshal(b, &list)
	}
	if err != nil {
		s.Notes = append(s.Notes, "Its "+name+", which says who is an operator, can't be read and stays behind. Make its operators again yourself.")
		return os.RemoveAll(file)
	}
	kept := []any{}
	for _, entry := range list {
		if e := keep(entry); e != nil {
			kept = append(kept, e)
		}
	}
	if left := len(list) - len(kept); left > 0 {
		s.Notes = append(s.Notes, fmt.Sprintf("Left out entries of its %s that make no sense: %d.", name, left))
	}
	if b, err = json.MarshalIndent(kept, "", "  "); err != nil {
		return err
	}
	return system.WriteFileAtomic(file, b)
}

// operators says who is one, and keeps nobody it doesn't name.
func (s *foundServer) operators(dir string) error {
	var names []string
	err := s.rewriteList(dir, "ops.json", func(e map[string]any) any {
		id, _ := e["uuid"].(string)
		name, _ := e["name"].(string)
		if id == "" || name == "" {
			return nil
		}
		level, _ := e["level"].(float64)
		bypass, _ := e["bypassesPlayerLimit"].(bool)
		names = append(names, name)
		return map[string]any{"uuid": id, "name": name, "level": int(min(max(level, 0), 4)), "bypassesPlayerLimit": bypass}
	})
	if err != nil {
		return err
	}
	if len(names) > 0 {
		s.Notes = append(s.Notes, "Operators named in its files stay operators: "+few(names)+". The name beside an account in a file can be wrong, so look at the Players page too.")
	}
	// Minecraft takes everyone in this old list in at its first start.
	const old = "ops.txt"
	if there, err := exists(filepath.Join(dir, old)); err != nil || !there {
		return err
	}
	names = nil
	if b, err := readShort(dir, old); err == nil {
		for line := range strings.Lines(string(b)) {
			if line = strings.TrimSpace(line); line != "" && line[0] != '#' {
				names = append(names, line)
			}
		}
	}
	note := "Its ops.txt, an old list of operators, stays behind."
	if len(names) > 0 {
		note += " It names " + few(names) + "."
	}
	s.Notes = append(s.Notes, note)
	return os.RemoveAll(filepath.Join(dir, old))
}

var restartRE = regexp.MustCompile(`(restart-script['"]?[ \t]*:)(?:[ \t]*([^\s,}#](?:[^\r\n,}#]*[^\s,}#])?))?`)

// restarts puts back the script Spigot starts after a crash. CraftWarden starts
// the server again itself, and start scripts stay behind.
func (s *foundServer) restarts(dir string) error {
	const usual = "./start.sh"
	file := filepath.Join(dir, "spigot.yml")
	b, err := os.ReadFile(file)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	changed := false
	for _, m := range restartRE.FindAllSubmatch(b, -1) {
		changed = changed || strings.Trim(strings.TrimSpace(string(m[2])), `"'`) != usual
	}
	if !changed {
		return nil
	}
	s.Notes = append(s.Notes, "restart-script in spigot.yml is back to "+usual+", as CraftWarden restarts the server itself.")
	return system.WriteFileAtomic(file, restartRE.ReplaceAll(b, []byte("${1} "+usual)))
}

func readShort(dir, name string) ([]byte, error) {
	if isTooLong(dir, name) {
		return nil, errors.New(name + " is too large")
	}
	return os.ReadFile(filepath.Join(dir, filepath.FromSlash(name)))
}

func matches(dir, name string, re *regexp.Regexp) bool {
	b, err := readShort(dir, name)
	return err == nil && re.Match(b)
}

// bedrock looks at the files of a Bedrock server.
func (s *foundServer) bedrock(dir string) error {
	if isTooLong(dir, settingsFile) {
		return notAWorld("its " + settingsFile + " is far larger than it should be")
	}
	file := filepath.Join(dir, settingsFile)
	// With a byte order mark, the first name is not read as what it is.
	if b, err := os.ReadFile(file); err != nil {
		return err
	} else if rest, marked := bytes.CutPrefix(b, []byte("\ufeff")); marked {
		if err := system.WriteFileAtomic(file, rest); err != nil {
			return err
		}
	}
	if _, err := server.BedrockWorldFolders(dir); err != nil {
		return notAWorld("its world is kept outside the worlds folder. Change level-name in server.properties")
	}
	props, err := platform.ReadBedrockProperties(file)
	if err != nil {
		return err
	}
	s.Name = cmp.Or(motdName(platform.GetProp(props, "server-name", "")), "Imported server")
	props = s.settings(props, func(p platform.Property) bool {
		switch p.Key {
		case "online-mode", "server-udp-ports":
			return false
		case "default-player-permission-level":
			return slices.Contains([]string{"visitor", "member"}, strings.ToLower(strings.TrimSpace(p.Value)))
		}
		return !strings.Contains(p.Key, "script-debug")
	})
	if !slices.Contains([]string{"", "false"}, strings.ToLower(strings.TrimSpace(platform.GetProp(props, "allow-cheats", "")))) {
		s.Notes = append(s.Notes, "Cheats are on (allow-cheats), so its operators can use commands in the game.")
	}
	var ops []string
	if err := s.rewriteList(dir, "permissions.json", func(e map[string]any) any {
		id, _ := e["xuid"].(string)
		level, _ := e["permission"].(string)
		if id == "" || level == "" {
			return nil
		}
		if strings.EqualFold(level, "operator") {
			ops = append(ops, id)
		}
		return map[string]any{"xuid": id, "permission": level}
	}); err != nil {
		return err
	}
	if len(ops) > 0 {
		s.Notes = append(s.Notes, fmt.Sprintf("Operators in its files stay operators: %d, with the Xbox account numbers %s.", len(ops), few(ops)))
	}
	level := "worlds/" + platform.GetProp(props, "level-name", "Bedrock level")
	if packs, used := behaviorPacks(dir, level); len(packs) > 0 {
		s.Notes = append(s.Notes, "Its behavior packs come along, and can run scripts: "+few(packs)+".")
	} else if used {
		s.Notes = append(s.Notes, "Its world uses behavior packs, which can run scripts.")
	}
	var out strings.Builder
	for _, p := range props {
		out.WriteString(p.Key + "=" + p.Value + "\n")
	}
	if !has(os.DirFS(dir), level+"/"+levelFile) {
		s.Notes = append(s.Notes, "There is no world in it, so Minecraft will make a new one.")
	}
	return system.WriteFileAtomic(file, []byte(out.String()))
}

// mojangPack is what Mojang's own behavior packs are called.
var mojangPack = regexp.MustCompile(`^(vanilla|chemistry|experimental|editor)([_.].*)?$`)

// behaviorPacks are the behavior packs that aren't named as Mojang's, and
// whether the world uses any at all.
func behaviorPacks(dir, level string) (names []string, used bool) {
	for _, in := range []string{"behavior_packs", level + "/behavior_packs"} {
		entries, _ := os.ReadDir(filepath.Join(dir, filepath.FromSlash(in)))
		for _, e := range entries {
			if !mojangPack.MatchString(e.Name()) {
				names = append(names, e.Name())
			}
		}
	}
	b, err := readShort(dir, level+"/world_behavior_packs.json")
	if errors.Is(err, fs.ErrNotExist) {
		return names, false
	}
	return names, err != nil || strings.ContainsRune(string(b), '{')
}

// done looks at an upload that has arrived whole.
func (m *Uploads) done(id string, u *upload) (ServerView, error) {
	err := func() error {
		files := os.DirFS(u.dir)
		at, whole, err := locate(files, func(string) bool { return false })
		if err != nil {
			return err
		}
		kind, notes := "", []string{}
		if whole {
			inside, err := fs.Sub(files, at)
			if err != nil {
				return err
			}
			var more []string
			if kind, more, err = kindOf(inside); err != nil {
				return err
			}
			notes = append(notes, more...)
		}
		return m.look(u, at, whole, kind, notes)
	}()
	return m.keep(id, u, err)
}

// keep lets an upload wait to be created, or drops it if it can't be.
func (m *Uploads) keep(id string, u *upload, err error) (ServerView, error) {
	if err != nil {
		m.Drop(id)
		return ServerView{}, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	u.server.UploadID = id
	u.ready, u.busy = true, false
	u.since = time.Now() // a large one can take longer to arrive than it may wait
	return u.server.ServerView, nil
}

// --- From an archive ---

// ReceiveServer takes a .zip or .tar.gz of a server as it arrives.
func (m *Uploads) ReceiveServer(body io.Reader) (ServerView, error) {
	return m.receiveServer(context.Background(), body, nil)
}

func (m *Uploads) receiveServer(ctx context.Context, body io.Reader, track *tracker) (ServerView, error) {
	id, u, err := m.arrive(true, saveFrom(body), func(u *upload, archive string) error {
		u.ctx, u.track = ctx, track
		return m.unpack(u, archive)
	})
	if err != nil {
		return ServerView{}, err
	}
	return m.done(id, u)
}

// unpack unpacks a .zip or a .tar, which can be gzipped, going by what is in it
// rather than its name.
func (m *Uploads) unpack(u *upload, archive string) error {
	f, err := os.Open(archive)
	if err != nil {
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	read := &counted{r: f}
	u.track.at("unpacking", &read.n, info.Size())
	in := bufio.NewReaderSize(read, 64<<10)
	start, _ := in.Peek(512)
	switch {
	case bytes.HasPrefix(start, []byte{0x1f, 0x8b}):
		z, err := gzip.NewReader(in)
		if err != nil {
			return notAWorld("the archive is damaged")
		}
		return m.untar(u, z)
	case len(start) == 512 && string(start[257:262]) == "ustar":
		return m.untar(u, in)
	case bytes.HasPrefix(start, []byte("PK")):
		return m.unzip(u, archive)
	}
	return notAWorld("it is not a .zip or .tar.gz")
}

func (m *Uploads) untar(u *upload, in io.Reader) error {
	root, err := os.OpenRoot(u.dir)
	if err != nil {
		return err
	}
	defer root.Close()
	// What is skipped has to be unpacked too, so the whole stream has a limit.
	limited := &io.LimitedReader{R: in, N: m.Limits.Unpacked + int64(m.filesIn(u))*2048}
	r := &readErrors{r: limited}
	t := tar.NewReader(r)
	damaged := func(err error) error {
		switch {
		case limited.N <= 0:
			return tooLarge()
		case r.err != nil || errors.Is(err, tar.ErrHeader), errors.Is(err, io.ErrUnexpectedEOF):
			return notAWorld("the archive is damaged or cut short")
		}
		return err
	}
	for n := 0; ; n++ {
		h, err := t.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil && !errors.Is(err, tar.ErrInsecurePath) {
			return damaged(err)
		}
		if n > 2*m.filesIn(u) {
			return notAWorld(fmt.Sprintf("it has more than %d files and folders", m.filesIn(u)))
		}
		name := strings.TrimPrefix(h.Name, "./")
		switch h.Typeflag {
		case tar.TypeReg:
			err = m.addFile(root, u, name, t)
		case tar.TypeDir, tar.TypeXGlobalHeader:
			continue
		default:
			_, err = u.skip(name, m.filesIn(u))
		}
		if err != nil {
			return damaged(err)
		}
	}
}

// readErrors remembers that reading failed, which tells a damaged archive from
// a full disk.
type readErrors struct {
	r   io.Reader
	err error
}

func (r *readErrors) Read(p []byte) (int, error) {
	n, err := r.r.Read(p)
	if err != nil && err != io.EOF {
		r.err = err
	}
	return n, err
}

// --- From this computer ---

// CopyServer takes a server from a folder or archive on the computer
// CraftWarden runs on. Others may be able to change what is there meanwhile, so
// what matters is asked of what was opened, and not of its name.
func (m *Uploads) CopyServer(ctx context.Context, from string, track *tracker) (ServerView, error) {
	var none ServerView
	from, info, ours, err := m.reach(from)
	if err != nil {
		return none, err
	}
	at := "."
	switch {
	case info.IsDir():
		// A world's Nether and End can be beside it.
		if isWorld(from) && filepath.Dir(from) != from {
			from, at = filepath.Dir(from), filepath.Base(from)
		}
	case info.Mode().IsRegular():
		from, at = filepath.Dir(from), filepath.Base(from)
	default:
		return none, errCantOpen
	}
	root, err := openAt(from, ours)
	if err != nil {
		return none, err
	}
	defer root.Close()
	if info.Mode().IsRegular() {
		f, now, err := system.OpenRegular(root, at)
		if err != nil {
			return none, errCantOpen
		}
		defer f.Close()
		read := &counted{r: &stoppable{ctx, f}}
		track.at("copying", &read.n, now.Size())
		return m.receiveServer(ctx, read, track)
	}
	return m.copyFolder(ctx, from, root, at, ours, track)
}

var errCantOpen = apierr.Invalid("CraftWarden can't open that. Check the path, and that the account CraftWarden runs as may read it")

// reach finds what a person named, without links in its path. It is nothing in
// CraftWarden's own folder, which ours are.
func (m *Uploads) reach(from string) (_ string, info os.FileInfo, ours folders, err error) {
	from = strings.Trim(strings.TrimSpace(from), `"`)
	if !filepath.IsAbs(from) || strings.ContainsRune(from, 0) {
		return "", nil, nil, apierr.Invalid("give the whole path of the folder, such as " + examplePath())
	}
	if from, err = filepath.EvalSymlinks(from); err != nil {
		return "", nil, nil, errCantOpen
	}
	// The panel's own folder holds accounts, and servers this person may not be
	// allowed to see.
	if ours, err = m.ours(); err != nil {
		return "", nil, nil, err
	}
	if ours.within(from) {
		return "", nil, nil, inOurs()
	}
	if info, err = os.Lstat(from); err != nil {
		return "", nil, nil, errCantOpen
	}
	return from, info, ours, nil
}

// openAt opens a folder that reach found, and makes sure that nothing became a
// link since.
func openAt(from string, ours folders) (*os.Root, error) {
	root, err := os.OpenRoot(from)
	if err != nil {
		return nil, errCantOpen
	}
	now, err := root.Stat(".")
	if err == nil {
		var real string
		if real, err = filepath.EvalSymlinks(from); err == nil && (real != from || !isDir(now, from)) {
			err = errCantOpen
		}
	}
	if err != nil {
		root.Close()
		return nil, errCantOpen
	}
	if ours.within(from) {
		root.Close()
		return nil, inOurs()
	}
	return root, nil
}

func inOurs() error {
	return apierr.Invalid("that is inside CraftWarden's own folder; its servers are here already")
}

func examplePath() string {
	if filepath.Separator == '\\' {
		return `C:\Servers\survival`
	}
	return "/home/you/servers/survival"
}

// folders are known by what they are, as one can have several names.
type folders []os.FileInfo

// ours are CraftWarden's own folder and the main ones in it: a drive letter, a
// share or a mount can begin at one of those, and then never leads through the
// one around it.
func (m *Uploads) ours() (folders, error) {
	data, err := os.Stat(m.DataDir)
	if err != nil {
		return nil, err
	}
	out := folders{data}
	for _, dir := range []string{m.DataDir, m.ServersDir()} {
		// The servers can be on another disk, behind a link.
		if info, err := os.Stat(dir); err == nil {
			out = append(out, info)
		}
		entries, err := os.ReadDir(dir)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
		for _, e := range entries {
			if info, err := os.Lstat(filepath.Join(dir, e.Name())); err == nil && info.IsDir() {
				out = append(out, info)
			}
		}
	}
	return out, nil
}

func (o folders) has(dir os.FileInfo) bool {
	return slices.ContainsFunc(o, func(our os.FileInfo) bool { return os.SameFile(our, dir) })
}

// within says whether p, without links in it, is one of the folders or
// something in one.
func (o folders) within(p string) bool {
	for {
		if info, err := os.Stat(p); err == nil && o.has(info) {
			return true
		}
		up := filepath.Dir(p)
		if up == p {
			return false
		}
		p = up
	}
}

func isDir(dir os.FileInfo, p string) bool {
	info, err := os.Stat(p)
	return err == nil && os.SameFile(dir, info)
}

// stoppable stops reading when whoever asked has gone.
type stoppable struct {
	ctx context.Context
	r   io.Reader
}

func (s *stoppable) Read(p []byte) (int, error) {
	if err := s.ctx.Err(); err != nil {
		return 0, err
	}
	return s.r.Read(p)
}

// counted counts what is read.
type counted struct {
	r io.Reader
	n atomic.Int64
}

func (c *counted) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n.Add(int64(n))
	return n, err
}

// source is a folder that is read without waiting at a pipe.
type source struct{ *os.Root }

func (s source) Open(name string) (fs.File, error) {
	return s.OpenFile(filepath.FromSlash(name), os.O_RDONLY|system.NonBlocking, 0)
}

func (s source) Stat(name string) (fs.FileInfo, error) { return s.Root.Stat(filepath.FromSlash(name)) }

// part is a folder that is copied, and where.
type part struct {
	root   *os.Root
	at, as string // inside what was given, and inside the upload
}

// copyFolder copies the server or world in root, which is the folder from. at is
// where it is, or "." if that has to be found.
func (m *Uploads) copyFolder(ctx context.Context, from string, root *os.Root, at string, ours folders, track *tracker) (ServerView, error) {
	var none ServerView
	whole := false
	if at == "." {
		var err error
		at, whole, err = locate(source{root}, func(dir string) bool {
			info, err := root.Stat(filepath.FromSlash(dir))
			return err != nil || ours.has(info) || ctx.Err() != nil
		})
		if errors.Is(err, fs.ErrPermission) {
			return none, errCantOpen
		}
		if err != nil {
			return none, err
		}
	}
	c := &copying{m: m, ctx: ctx, from: from, ours: ours}
	kind, notes := "", []string{}
	parts := []part{}
	defer func() {
		for _, p := range parts {
			p.root.Close()
		}
	}()
	open := func(at, as string) error {
		in, err := c.enter(root, at)
		if err == nil {
			parts = append(parts, part{in, at, as})
		}
		return err
	}
	if whole {
		if err := open(at, ""); err != nil {
			return none, c.unread(at, err)
		}
		var more []string
		var err error
		if kind, more, err = kindOf(source{parts[0].root}); err != nil {
			return none, err
		}
		notes = append(notes, more...)
		c.take = func(e fs.DirEntry) bool { return taken(kind, e.Name(), e.IsDir()) }
	} else {
		if err := open(at, "world"); err != nil {
			return none, c.unread(at, err)
		}
		for _, suffix := range besides {
			if at == "." {
				break
			}
			err := open(at+suffix, "world"+suffix)
			if errors.Is(err, fs.ErrNotExist) || errors.Is(err, errOurs) {
				continue
			}
			if errors.Is(err, errNoFolder) {
				notes = append(notes, "Left out "+shown(at+suffix)+", which is a link and not a folder.")
				continue
			}
			if err != nil {
				return none, c.unread(at+suffix, err)
			}
			if last := len(parts) - 1; !has(source{parts[last].root}, levelFile) {
				parts[last].root.Close()
				parts = parts[:last]
			}
		}
	}

	// It must not have run at any time while it was copied.
	locks, err := c.locks(parts)
	if err != nil {
		return none, err
	}
	id, u, err := m.begin()
	if err != nil {
		return none, err
	}
	u.lenient, u.anySize, u.track = true, true, track
	c.u = u
	err = func() error {
		// Rather now than when the disk is full.
		if room := m.room(u); c.size > room {
			return apierr.Conflict(fmt.Sprintf("there is not enough room on CraftWarden's disk: that server is %s, and %s can be used", sizeText(c.size), sizeText(room)))
		}
		track.at("copying", &u.bytes, c.size)
		to, err := os.OpenRoot(u.dir)
		if err != nil {
			return err
		}
		defer to.Close()
		c.to = to
		if err := c.all(parts); err != nil {
			return err
		}
		track.at("checking", nil, 0)
		after, err := c.locks(parts)
		if err != nil {
			return err
		}
		if !maps.EqualFunc(locks, after, time.Time.Equal) {
			return apierr.Conflict("that server was started while it was copied. Stop it in its own panel, and try again")
		}
		if c.unsure {
			notes = append(notes, "CraftWarden couldn't check whether that server was running. If it was, stop it and copy it again, or its world may be damaged.")
		}
		return m.look(u, parts[0].as, whole, kind, notes)
	}()
	return m.keep(id, u, err)
}

func isWorld(dir string) bool {
	return has(os.DirFS(dir), levelFile) && !has(os.DirFS(dir), settingsFile)
}

type copying struct {
	m    *Uploads
	ctx  context.Context
	u    *upload
	from string
	ours folders // which are left out
	to   *os.Root
	// take, if given, chooses what comes along of what is at the top.
	take   func(fs.DirEntry) bool
	unsure bool  // whether it was running
	size   int64 // of what will be copied, as far as can be told before

	files   chan oneFile   // for whoever is free to copy it
	closing sync.WaitGroup // folders whose files are still being copied
	large   sync.Mutex     // held while a large file is copied
}

// largeFile is from what size on files are copied one at a time. A hard disk
// slows down when it has to go back and forth between several.
const largeFile = 1 << 20

// oneFile is a file to copy.
type oneFile struct {
	root   *os.Root // the folder it is in
	name   string   // in there
	at, as string   // as for a part
	done   func()
}

var (
	errOurs     = errors.New("that is CraftWarden's own folder")
	errNoFolder = errors.New("that is not a folder")
)

// enter opens a folder inside another, one step at a time, never through a link
// and never one of ours. Whatever is put in its place meanwhile, what is read
// from it then is in that same folder.
func (c *copying) enter(root *os.Root, at string) (*os.Root, error) {
	in, err := root.OpenRoot(".")
	if err != nil || at == "." {
		return in, err
	}
	for name := range strings.SplitSeq(at, "/") {
		next, err := c.step(in, name)
		in.Close()
		if err != nil {
			return nil, err
		}
		in = next
	}
	return in, nil
}

func (c *copying) step(root *os.Root, name string) (*os.Root, error) {
	before, err := root.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !before.IsDir() {
		return nil, errNoFolder
	}
	in, err := root.OpenRoot(name)
	if err != nil {
		return nil, err
	}
	now, err := in.Stat(".")
	switch {
	case err != nil:
	case !os.SameFile(before, now):
		err = errNoFolder
	case c.ours.has(now):
		err = errOurs
	default:
		return in, nil
	}
	in.Close()
	return nil, err
}

// unread says why something can't be copied. p is where it is.
func (c *copying) unread(p string, err error) error {
	if errors.Is(err, fs.ErrPermission) {
		return apierr.Invalid("CraftWarden may not read " + shown(p) + ". Let the account it runs as read the whole folder, or upload the server instead")
	}
	return apierr.Conflict("CraftWarden could not open " + shown(p) + ", which may have changed while it was copied. Stop whatever uses that folder, and try again")
}

// isLock says whether a file is one Java holds while it runs, or Bedrock.
func isLock(p string) bool {
	name := path.Base(p)
	return name == "session.lock" || name == "LOCK" && path.Base(path.Dir(p)) == "db"
}

// locks refuses a server that runs, and says when each file that shows it was
// last written, which Java does as it starts. Before the copy it also adds up
// how much there is.
func (c *copying) locks(parts []part) (map[string]time.Time, error) {
	out := map[string]time.Time{}
	for _, in := range parts {
		err := fs.WalkDir(source{in.root}, ".", func(p string, d fs.DirEntry, err error) error {
			if stop := c.ctx.Err(); stop != nil {
				return stop
			}
			if err != nil {
				return nil // copying says what can't be read
			}
			if d.IsDir() {
				info, err := in.root.Stat(filepath.FromSlash(p))
				if p != "." && (err != nil || c.ours.has(info) || path.Dir(p) == "." && c.take != nil && !c.take(d)) {
					return fs.SkipDir
				}
				return nil
			}
			if !d.Type().IsRegular() {
				return nil
			}
			if !isLock(p) {
				if c.u == nil && (path.Dir(p) != "." || c.take == nil || c.take(d)) {
					if info, err := d.Info(); err == nil {
						c.size += info.Size()
					}
				}
				return nil
			}
			file := filepath.Join(c.from, filepath.FromSlash(in.at), filepath.FromSlash(p))
			locked, err := system.FileLocked(file)
			if locked {
				return apierr.Conflict("that server is running. Stop it in its own panel first, so that its world is copied whole")
			}
			c.unsure = c.unsure || err != nil
			if info, err := d.Info(); err == nil {
				out[path.Join(in.as, p)] = info.ModTime()
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}

// maxDeep keeps the number of folders that are open at once small.
const maxDeep = 100

// all copies every part. Several files are copied at once: with many small ones
// most of the time goes to opening them, and disks and networks do that better
// side by side.
func (c *copying) all(parts []part) error {
	asked := c.ctx
	ctx, fail := context.WithCancelCause(asked)
	defer func() {
		fail(nil)
		c.ctx = asked
	}()
	c.ctx, c.u.ctx = ctx, ctx
	c.files = make(chan oneFile)
	var copiers sync.WaitGroup
	for range c.m.copiers {
		copiers.Go(func() {
			for f := range c.files {
				// After a failure the rest are only let go of.
				if ctx.Err() == nil {
					if err := c.file(f); err != nil {
						fail(err)
					}
				}
				f.done()
			}
		})
	}
	for _, p := range parts {
		if err := c.folder(p.root, p.at, p.as, 0); err != nil {
			fail(err)
			break
		}
	}
	close(c.files)
	copiers.Wait()
	c.closing.Wait()
	return context.Cause(ctx)
}

// folder copies what is in a folder to the folder as in the upload. at is where
// it is inside what was given. A folder inside another is closed once its files
// are copied.
func (c *copying) folder(root *os.Root, at, as string, deep int) error {
	var using sync.WaitGroup
	if deep > 0 {
		defer c.closing.Go(func() {
			using.Wait()
			root.Close()
		})
	}
	if deep > maxDeep {
		return notAWorld(fmt.Sprintf("it has more than %d folders inside each other", maxDeep))
	}
	entries, err := fs.ReadDir(source{root}, ".")
	if err != nil {
		return c.unread(at, err)
	}
	for _, e := range entries {
		if err := c.ctx.Err(); err != nil {
			return err
		}
		if deep == 0 && c.take != nil && !c.take(e) {
			continue
		}
		p, name := path.Join(at, e.Name()), path.Join(as, e.Name())
		if e.IsDir() {
			in, err := c.step(root, e.Name())
			if errors.Is(err, errOurs) {
				continue
			}
			if err != nil {
				return c.unread(p, err)
			}
			if err := c.folder(in, p, name, deep+1); err != nil {
				return err
			}
			continue
		}
		if !e.Type().IsRegular() {
			if _, err := c.u.skip(name, c.m.filesIn(c.u)); err != nil {
				return err
			}
			continue
		}
		if isLock(p) {
			continue
		}
		using.Add(1)
		c.files <- oneFile{root, e.Name(), p, name, using.Done}
	}
	return nil
}

func (c *copying) file(from oneFile) error {
	f, info, err := system.OpenRegular(from.root, from.name)
	if err != nil {
		return c.unread(from.at, err)
	}
	defer f.Close()
	if info.Size() > largeFile {
		c.large.Lock()
		defer c.large.Unlock()
	}
	return c.m.addFile(c.to, c.u, from.as, f)
}

// --- Creating it ---

// CreateServer makes a server from one that waits. cfg.Kind is only needed where
// its files don't say what ran it.
func (m *Uploads) CreateServer(ctx context.Context, cfg server.Config, id string) (server.View, error) {
	var none server.View
	u, err := m.take(id, true)
	if err != nil {
		return none, err
	}
	defer m.release(u)
	s := u.server
	if s == nil {
		return none, apierr.Invalid("that upload is for adding a world to a server")
	}
	if s.Kind != "" {
		if cfg.Kind != "" && cfg.Kind != s.Kind {
			return none, apierr.Invalid("that server can only be set up as the type it was")
		}
		cfg.Kind = s.Kind
	} else if cfg.Kind == "" || cfg.Kind == platform.KindBedrock {
		return none, apierr.Invalid("choose the type of server it was")
	}
	if s.saved != "" {
		if !modpack.MinecraftVersionRE.MatchString(s.saved) {
			return none, fits(s.saved, cfg.Version, "")
		}
		if platform.CompareVersions(s.saved, cfg.Version) > 0 {
			return none, apierr.Invalid("its world was saved by Minecraft " + s.saved + ", so choose that version or a newer one")
		}
	}
	gone := false // from the upload
	v, err := m.CreateFor(ctx, cfg, func(to *server.Server) (err error) {
		defer func() { gone = err == nil }()
		if !s.Whole {
			c := &Chosen{Found: Found{Path: s.path}, m: m, id: id, u: u, dir: filepath.Join(u.dir, filepath.FromSlash(s.path))}
			if s.path == "." {
				c.Path = ""
			}
			return c.PlaceNew(to.FilesDir(), cfg.Kind, nil)
		}
		return moveServer(filepath.Join(u.dir, filepath.FromSlash(s.path)), to.FilesDir(), s.Kind)
	})
	if err != nil {
		if gone {
			m.Drop(id) // another try would make a server without its files
		}
		return none, err
	}
	m.Drop(id)
	return v, nil
}

// moveServer moves what comes along of a server into the folder of a new one.
func moveServer(from, to, kind string) (err error) {
	entries, err := os.ReadDir(from)
	if err != nil {
		return err
	}
	var done content.Moves
	defer func() {
		if err != nil {
			_ = done.Undo()
		}
	}()
	for _, e := range entries {
		if !taken(kind, e.Name(), e.IsDir()) {
			continue
		}
		if err := done.Rename(filepath.Join(from, e.Name()), filepath.Join(to, e.Name())); err != nil {
			return err
		}
	}
	return nil
}
