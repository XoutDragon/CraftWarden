package network

// Velocity, the proxy in front of a network's worlds, and what Paper and
// Fabric servers need so that they trust it and nobody else.

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"craftwarden/internal/apierr"
	"craftwarden/internal/catalog"
	"craftwarden/internal/content"
	"craftwarden/internal/platform"
	"craftwarden/internal/server"
	"craftwarden/internal/system"
)

const (
	// The Modrinth projects a Fabric world needs.
	fabricProxyProject = "8dI2tmqs" // FabricProxy-Lite

	paperGlobal  = "config/paper-global.yml"
	fabricConfig = "config/FabricProxy-Lite.toml"
)

type velocity struct {
	in   *platform.Installer
	mods *content.Mods
}

func newVelocity(in *platform.Installer, mods *content.Mods) linker { return velocity{in, mods} }

func (velocity) label() string             { return "Velocity" }
func (velocity) program() platform.Program { return velocityProgram{} }
func (velocity) javaMajor() int            { return 25 }
func (velocity) launch() []string          { return []string{"-jar", "velocity.jar"} }

// velocityProgram runs Velocity with the code that runs Java servers.
type velocityProgram struct{ platform.JavaEdition }

var velocityConsole = platform.ConsoleWords{
	Ready:    regexp.MustCompile(`INFO\]: Done \([\d.,]+ ?m?s\)!`),
	Joined:   regexp.MustCompile(`^\[[\d:]+ INFO\]: \[connected player\] (\.?\w{1,16}) \(.*\) has connected$`),
	Left:     regexp.MustCompile(`^\[[\d:]+ INFO\]: \[connected player\] (\.?\w{1,16}) \(.*\) has disconnected`),
	Stopping: regexp.MustCompile(`INFO\]: Shutting down the proxy`),
}

func (velocityProgram) Console() platform.ConsoleWords { return velocityConsole }
func (velocityProgram) StopCommand() string            { return "end" }

func (velocity) canLink(kind, version string) error {
	switch kind {
	case platform.KindPaper, platform.KindFabric:
	case platform.KindVanilla:
		return apierr.Conflict("a vanilla server can't safely be told who a player is, so it can't be linked; a Fabric server plays the same and can")
	case platform.KindBedrock:
		return apierr.Conflict("Velocity is for Java Edition, so Bedrock servers can't be linked")
	default:
		return apierr.Conflict("only Paper and Fabric servers can be linked so far")
	}
	if platform.CompareVersions(version, "1.19") < 0 {
		return apierr.Conflict("linking needs Minecraft 1.19 or newer")
	}
	return nil
}

// latest is the newest release of Velocity with a stable build.
func (v velocity) latest(ctx context.Context) (proxyRelease, error) {
	var none proxyRelease
	var project struct {
		Versions map[string][]string `json:"versions"`
	}
	if err := v.in.GetJSON(ctx, v.in.VelocityURL, &project); err != nil {
		return none, fmt.Errorf("could not look up Velocity: %w", err)
	}
	var all []string
	for _, group := range project.Versions {
		for _, name := range group {
			if !strings.Contains(name, "-") {
				all = append(all, name)
			}
		}
	}
	slices.SortFunc(all, func(a, b string) int { return platform.CompareVersions(b, a) })
	for _, name := range all[:min(len(all), 5)] {
		var builds []platform.PaperBuild
		if err := v.in.GetJSON(ctx, v.in.VelocityURL+"/versions/"+name+"/builds", &builds); err != nil {
			return none, fmt.Errorf("could not look up Velocity %s: %w", name, err)
		}
		var best *platform.PaperBuild
		for i, b := range builds {
			if b.Channel == "STABLE" && (best == nil || b.ID > best.ID) {
				best = &builds[i]
			}
		}
		if best == nil {
			continue
		}
		file, ok := best.Downloads["server:default"]
		if !ok {
			continue
		}
		return proxyRelease{Version: name, Build: best.ID, URL: file.URL, SHA256: file.Checksums.SHA256}, nil
	}
	return none, errors.New("Velocity has no stable build to download")
}

func (v velocity) download(ctx context.Context, r proxyRelease, dest string, progress func(int)) error {
	if err := v.in.Download(ctx, r.URL, dest, sha256.New(), r.SHA256, progress); err != nil {
		return fmt.Errorf("Velocity download failed: %w", err)
	}
	return nil
}

// quoted writes a string as TOML reads it, which is as JSON writes it.
func quoted(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

// configure writes all of Velocity's settings, so nothing edited by hand can
// turn account checks or forwarding off. There is no setting for either.
func (velocity) configure(dir string, p proxyPlan) error {
	var b strings.Builder
	fmt.Fprintf(&b, `# Written by CraftWarden before every start; changes here are lost.
config-version = "2.9"
bind = %s
motd = %s
show-max-players = 100
online-mode = true
force-key-authentication = true
player-info-forwarding-mode = "modern"
forwarding-secret-file = "forwarding.secret"
enable-player-address-logging = false

[servers]
`, quoted(net.JoinHostPort(cmp.Or(p.ip, "0.0.0.0"), strconv.Itoa(p.port))), quoted(miniMessage(p.motd)))
	for _, w := range p.worlds {
		fmt.Fprintf(&b, "%s = %s\n", quoted(w.short), quoted("127.0.0.1:"+strconv.Itoa(w.port)))
	}
	try := []string{}
	if len(p.worlds) > 0 {
		try = append(try, quoted(p.worlds[0].short))
	}
	fmt.Fprintf(&b, "try = [%s]\n\n[forced-hosts]\n\n[query]\nenabled = false\n", strings.Join(try, ", "))
	for name, content := range map[string]string{
		"velocity.toml":     b.String(),
		"forwarding.secret": p.secret,
		// Its usage reports are not something a person chose.
		"plugins/bStats/config.txt": "enabled=false\n",
	} {
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return err
		}
		if err := system.WriteFileAtomic(path, []byte(content)); err != nil {
			return err
		}
	}
	return writeListPicture(dir, p.icon)
}

func (velocity) reload() string { return "velocity reload" }

// A Geyser added by hand lets players in by its own way, past the proxy.
func otherWayIn(dir string) error {
	for _, folder := range []string{"plugins", "mods"} {
		entries, err := os.ReadDir(filepath.Join(dir, folder))
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		for _, e := range entries {
			name := strings.ToLower(e.Name())
			if strings.HasSuffix(name, ".jar") && strings.Contains(name, "geyser") {
				return apierr.Conflict("turn off or remove " + e.Name() + ": Geyser lets players in without the network's proxy")
			}
		}
	}
	return nil
}

func (v velocity) guard(ctx context.Context, s *server.Server, secret string) ([]string, error) {
	cfg := s.Config()
	dir := s.FilesDir()
	if cfg.Geyser {
		return nil, apierr.Conflict("turn Bedrock players off on the General tab; a world of a network can't have Geyser yet")
	}
	if err := otherWayIn(dir); err != nil {
		return nil, err
	}
	// Fabric's options can switch off the mod that checks who joins, or load
	// mods from a folder that doesn't have it.
	if slices.ContainsFunc(slices.Concat(cfg.ExtraArgs, cfg.JVMArgs), func(a string) bool {
		return strings.HasPrefix(a, "-Dfabric.")
	}) {
		return nil, apierr.Conflict("remove the -Dfabric. options from its JVM arguments on the Advanced tab")
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	switch cfg.Kind {
	case platform.KindPaper:
		// Paper takes this over the file CraftWarden writes.
		env := slices.DeleteFunc(os.Environ(), func(e string) bool {
			return strings.HasPrefix(strings.ToUpper(e), "PAPER_VELOCITY_SECRET=")
		})
		return env, guardPaper(root, secret)
	case platform.KindFabric:
		return v.guardFabric(ctx, s, root, secret)
	}
	return nil, v.canLink(cfg.Kind, cfg.Version)
}

func readIn(root *os.Root, name string) (string, error) {
	b, err := root.ReadFile(filepath.FromSlash(name))
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	return string(b), err
}

// writeIn replaces a file in a server's folder in one step.
func writeIn(root *os.Root, name, text string) error {
	path := filepath.FromSlash(name)
	if err := root.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp := path + ".craftwarden"
	if err := root.Remove(tmp); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := root.WriteFile(tmp, []byte(text), 0o600); err != nil {
		return err
	}
	return root.Rename(tmp, path)
}

var proxiesKey = regexp.MustCompile(`^["']?proxies["']?\s*:`)

// setProxies replaces the whole "proxies" part of paper-global.yml. Writing it
// out in full leaves no second copy or other spelling for Paper to prefer.
func setProxies(text string, enabled bool, secret string) (string, error) {
	var out []string
	inside := false
	for i, line := range strings.Split(strings.ReplaceAll(strings.TrimRight(text, "\r\n"), "\r\n", "\n"), "\n") {
		trimmed := strings.TrimSpace(line)
		// After a document marker Paper would not read what we add.
		if i > 0 && (strings.HasPrefix(line, "---") || strings.HasPrefix(line, "...")) || strings.HasPrefix(line, "{") {
			return "", apierr.Conflict(paperGlobal + " is laid out in a way CraftWarden can't edit safely; move it away and Paper writes a new one")
		}
		if inside && (trimmed == "" || line[0] == ' ' || line[0] == '\t' || line[0] == '#') {
			continue
		}
		inside = proxiesKey.MatchString(line)
		if !inside && (line != "" || len(out) > 0) {
			out = append(out, line)
		}
	}
	out = append(out,
		"proxies:",
		"  bungee-cord:",
		"    online-mode: true",
		"  proxy-protocol: false",
		"  velocity:",
		"    enabled: "+strconv.FormatBool(enabled),
		"    online-mode: true",
		"    secret: '"+secret+"'")
	return strings.Join(out, "\n") + "\n", nil
}

var bungeeLine = regexp.MustCompile(`(?m)^([ \t]+)["']?bungeecord["']?[ \t]*:.*$`)

func guardPaper(root *os.Root, secret string) error {
	text, err := readIn(root, paperGlobal)
	if err != nil {
		return err
	}
	next, err := setProxies(text, true, secret)
	if err != nil {
		return err
	}
	if err := writeIn(root, paperGlobal, next); err != nil {
		return err
	}
	// The older way of forwarding takes anyone's word for who they are.
	spigot, err := readIn(root, "spigot.yml")
	if err != nil {
		return err
	}
	if spigot != "" {
		if err := writeIn(root, "spigot.yml", bungeeLine.ReplaceAllString(spigot, "${1}bungeecord: false")); err != nil {
			return err
		}
	}
	written, err := readIn(root, paperGlobal)
	if err != nil {
		return err
	}
	if written != next {
		return errors.New(paperGlobal + " did not keep the network's settings")
	}
	return nil
}

func fabricToml(secret string) string {
	return "# Written by CraftWarden before every start.\n" +
		"hackOnlineMode = true\nhackEarlySend = false\nhackMessageChain = true\n" +
		"disconnectMessage = \"Join through the network's address.\"\nsecret = " + quoted(secret) + "\n"
}

// ensureMod adds a mod the network needs, or checks that the one there is
// turned on and is the file that was downloaded.
func (v velocity) ensureMod(ctx context.Context, s *server.Server, project string) (added bool, err error) {
	c, err := v.mods.Of(s).Place()
	if err != nil {
		// While starting, content() still answers; setup has to be done.
		return false, err
	}
	records, err := v.mods.Of(s).ReadRecords()
	if err != nil {
		return false, err
	}
	root, err := s.Root()
	if err != nil {
		return false, err
	}
	defer root.Close()
	for file, r := range records {
		if r.ProjectID != project {
			continue
		}
		on, off, err := content.OnDisk(root, c.Folder, file)
		if err != nil {
			return false, err
		}
		if off && !on {
			return false, apierr.Conflict("turn " + r.Name + " back on in the Mods tab; the network needs it")
		}
		if !on {
			continue
		}
		sum, err := content.HashFile(root, "sha512", filepath.Join(c.Folder, file))
		if err != nil {
			return false, err
		}
		if r.SHA512 != "" && !strings.EqualFold(sum, r.SHA512) {
			return false, apierr.Conflict(file + " is not the file CraftWarden downloaded; remove it in the Mods tab")
		}
		return false, nil
	}
	plan, err := v.mods.Of(s).Plan(ctx, catalog.SourceModrinth, project, "")
	if err != nil {
		return false, fmt.Errorf("could not add what the network needs: %w", err)
	}
	if len(plan.Conflicts) > 0 {
		return false, apierr.Conflict(strings.Join(plan.Conflicts, "; "))
	}
	stage, err := os.MkdirTemp(s.Dir, "download-*")
	if err != nil {
		return false, err
	}
	defer os.RemoveAll(stage)
	src, err := v.in.Source(catalog.SourceModrinth)
	if err != nil {
		return false, err
	}
	for _, d := range plan.Downloads {
		if err := src.Download(ctx, d.File, filepath.Join(stage, d.Record.File), func(int) {}); err != nil {
			return false, fmt.Errorf("could not add %s: %w", d.Record.Name, err)
		}
	}
	// An update's trial start runs inside the server's job.
	return true, v.mods.Of(s).Commit(c, stage, plan.Downloads, true)
}

func (v velocity) guardFabric(ctx context.Context, s *server.Server, root *os.Root, secret string) ([]string, error) {
	for _, project := range []string{content.FabricAPIProject, fabricProxyProject} {
		if _, err := v.ensureMod(ctx, s, project); err != nil {
			return nil, err
		}
	}
	if err := writeIn(root, fabricConfig, fabricToml(secret)); err != nil {
		return nil, err
	}
	written, err := readIn(root, fabricConfig)
	if err != nil {
		return nil, err
	}
	if written != fabricToml(secret) {
		return nil, errors.New(fabricConfig + " did not keep the network's settings")
	}
	// Its environment variables win over the file.
	env := slices.DeleteFunc(os.Environ(), func(e string) bool {
		return strings.HasPrefix(strings.ToUpper(e), "FABRIC_PROXY_")
	})
	return append(env, "FABRIC_PROXY_SECRET="+secret, "FABRIC_PROXY_HACK_ONLINE_MODE=true"), nil
}

// release turns forwarding off again. FabricProxy-Lite lets nobody in without
// a proxy, so it is taken out.
func (v velocity) release(dir, kind string) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	switch kind {
	case platform.KindPaper:
		text, err := readIn(root, paperGlobal)
		if err != nil || text == "" {
			return err
		}
		next, err := setProxies(text, false, "")
		if err != nil {
			return err
		}
		return writeIn(root, paperGlobal, next)
	case platform.KindFabric:
		jars, err := filepath.Glob(filepath.Join(dir, "mods", "FabricProxy-Lite*.jar*"))
		if err != nil {
			return err
		}
		for _, jar := range jars {
			if err := root.Remove(filepath.Join("mods", filepath.Base(jar))); err != nil {
				return err
			}
		}
		if err := root.Remove(filepath.FromSlash(fabricConfig)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	return nil
}
