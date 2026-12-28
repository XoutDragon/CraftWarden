package platform

// Mojang's Bedrock Dedicated Server: a program of its own, without Java, for
// phones, consoles and Windows players.

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"craftwarden/internal/apierr"
	"craftwarden/internal/system"
)

const KindBedrock = "bedrock"

const (
	bedrockDefaultPort = 19132
	maxBedrockZip      = 1 << 30 // the download is about 100 MB
	maxBedrockUnpacked = 4 << 30 // and about 500 MB unpacked
	maxPortRange       = 64      // UDP ports of a range that are checked
)

// The files an update keeps as they are, besides the folders below.
var BedrockKeptFiles = []string{"server.properties", "allowlist.json", "permissions.json", "eula.txt"}

// The folders that hold what the server's owner put there.
var BedrockKeptFolders = []string{"worlds", "world_templates",
	"development_behavior_packs", "development_resource_packs", "development_skin_packs"}

// BedrockServer is Mojang's Bedrock server.
type BedrockServer struct {
	in *Installer

	mu      sync.Mutex
	version string
	address string
	fetched time.Time
}

func (b *BedrockServer) Info() Kind {
	k := Kind{ID: KindBedrock, Name: "Bedrock", Content: ContentNone}
	if !b.supported() {
		k.Unavailable = "Mojang has no Bedrock server for Mac or ARM computers, only for Windows and Linux on Intel or AMD."
	}
	return k
}

func (b *BedrockServer) supported() bool {
	return (b.in.GOOS == "linux" || b.in.GOOS == "windows") && b.in.GOARCH == "amd64"
}

var bedrockVersionRE = regexp.MustCompile(`^bedrock-server-(\d+(?:\.\d+){1,4})\.zip$`)

// mojangHost reports whether a Bedrock download may come from here. Mojang
// publishes no checksum for it, so where it comes from is all there is to check.
func mojangHost(u *url.URL) bool {
	host := u.Hostname()
	return u.Scheme == "https" && (host == "minecraft.net" || strings.HasSuffix(host, ".minecraft.net"))
}

// Latest is the current version and where to get it. Mojang offers no others.
func (b *BedrockServer) Latest(ctx context.Context) (version, address string, err error) {
	if !b.supported() {
		return "", "", apierr.Invalid(b.Info().Unavailable)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.version != "" && time.Since(b.fetched) < b.in.BedrockKept {
		return b.version, b.address, nil
	}
	var list struct {
		Result struct {
			Links []struct {
				Type string `json:"downloadType"`
				URL  string `json:"downloadUrl"`
			} `json:"links"`
		} `json:"result"`
	}
	// Mojang documents neither the address nor what it answers.
	failed := func(why string) error {
		return fmt.Errorf("could not look up the Bedrock server on Mojang's download list: %s. "+
			"Try again later; if it keeps happening, Mojang may have changed the list", why)
	}
	if err := b.in.GetJSON(ctx, b.in.BedrockURL, &list); err != nil {
		return "", "", failed(err.Error())
	}
	want := map[string]string{"linux": "serverBedrockLinux", "windows": "serverBedrockWindows"}[b.in.GOOS]
	for _, l := range list.Result.Links {
		if l.Type != want {
			continue
		}
		u, err := url.Parse(l.URL)
		if err != nil || !b.in.BedrockAllowed(u) {
			return "", "", failed("the download is not on a Mojang address")
		}
		m := bedrockVersionRE.FindStringSubmatch(path.Base(u.Path))
		if m == nil {
			return "", "", failed("the download's name has no version")
		}
		b.version, b.address, b.fetched = m[1], l.URL, time.Now()
		return b.version, b.address, nil
	}
	return "", "", failed("it has no server for this computer")
}

func (b *BedrockServer) Versions(ctx context.Context) ([]string, error) {
	v, _, err := b.Latest(ctx)
	if err != nil {
		return nil, err
	}
	return []string{v}, nil
}

// Install puts the current server in dir, which may be a new server's folder or
// one whose setup failed. Mojang may have moved on since the version was
// chosen, and only the current one can be had.
func (b *BedrockServer) Install(ctx context.Context, _ Version, _ mojangVersion, dir string, progress func(string, int)) (Installed, error) {
	var none Installed
	version, address, err := b.Latest(ctx)
	if err != nil {
		return none, err
	}
	sum, err := b.Fetch(ctx, version, address, dir, progress)
	if err != nil {
		return none, err
	}
	return Installed{Version: version, SHA256: sum}, nil
}

// Fetch downloads one version and unpacks it into dir.
func (b *BedrockServer) Fetch(ctx context.Context, version, address, dir string, progress func(string, int)) (sum string, err error) {
	archive := filepath.Join(dir, "bedrock-server.zip")
	defer os.Remove(archive)
	step := "Downloading Bedrock " + version
	// A redirect must not lead away from Mojang either.
	client := *b.in.Client
	client.CheckRedirect = func(r *http.Request, via []*http.Request) error {
		if len(via) >= 10 || !b.in.BedrockAllowed(r.URL) {
			return errors.New("Mojang's download redirected somewhere else")
		}
		return nil
	}
	err = b.in.FetchWith(ctx, &client, address, archive, sha256.New(), maxBedrockZip,
		func(pct int) { progress(step, pct) }, func(_, got string) error {
			sum = got
			return nil
		})
	if err != nil {
		return "", fmt.Errorf("Bedrock download failed: %w", err)
	}
	progress("Unpacking Bedrock "+version, 100)
	if err := unpackBedrock(archive, dir, b.in.BinaryName()); err != nil {
		return "", fmt.Errorf("could not unpack the Bedrock server: %w", err)
	}
	return sum, nil
}

func (in *Installer) BinaryName() string {
	if in.GOOS == "windows" {
		return "bedrock_server.exe"
	}
	return "bedrock_server"
}

// unpackBedrock unpacks Mojang's zip, which has no top folder, into dir. The
// owner's files already there are not overwritten; server.properties gets any
// new lines of Mojang's, with the values it had.
func unpackBedrock(archive, dir, program string) error {
	z, err := zip.OpenReader(archive)
	// Go reports unsafe names this way when asked to; we check them ourselves.
	if err != nil && !errors.Is(err, zip.ErrInsecurePath) {
		return errors.New("the download is not a zip file")
	}
	defer z.Close()
	var total uint64
	found := false
	for _, f := range z.File {
		name := strings.TrimSuffix(f.Name, "/")
		if !filepath.IsLocal(name) || strings.Contains(name, `\`) {
			return fmt.Errorf("the archive has an unsafe path: %q", f.Name)
		}
		if f.UncompressedSize64 > maxBedrockUnpacked || total+f.UncompressedSize64 > maxBedrockUnpacked {
			return errors.New("the archive is far larger than expected")
		}
		total += f.UncompressedSize64
		found = found || name == program
	}
	if !found {
		return errors.New("the download holds no " + program)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	var template []byte
	for _, f := range z.File {
		name := strings.TrimSuffix(f.Name, "/")
		if slices.Contains(BedrockKeptFiles, name) {
			if name == "server.properties" {
				if template, err = readZipped(f, 1<<20); err != nil {
					return err
				}
			}
			if _, err := root.Lstat(name); err == nil {
				continue
			}
		}
		switch mode := f.Mode(); {
		case mode.IsDir():
			err = root.MkdirAll(name, 0o755)
		case mode.IsRegular():
			if err = root.MkdirAll(filepath.Dir(name), 0o755); err == nil {
				err = unzipFile(root, f, name)
			}
		}
		if err != nil {
			return err
		}
	}
	if err := root.Chmod(program, 0o755); err != nil {
		return err
	}
	if template == nil {
		return nil
	}
	props := filepath.Join(dir, "server.properties")
	current, err := ReadBedrockProperties(props)
	if err != nil {
		return err
	}
	return system.WriteFileAtomic(props, []byte(setBedrockLines(string(template), current)))
}

func readZipped(f *zip.File, limit int64) ([]byte, error) {
	r, err := f.Open()
	if err != nil {
		return nil, err
	}
	defer r.Close()
	b, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err == nil && int64(len(b)) > limit {
		err = errors.New(f.Name + " is far larger than expected")
	}
	return b, err
}

// Bedrock reads server.properties as plain "name=value" lines: none of Java's
// escapes, and a "#" starts a comment.
func bedrockLine(line string) (key, value string, ok bool) {
	line = strings.TrimSpace(line)
	if line == "" || line[0] == '#' {
		return "", "", false
	}
	key, value, ok = strings.Cut(line, "=")
	return strings.TrimSpace(key), strings.TrimSpace(value), ok
}

func ReadBedrockProperties(path string) ([]Property, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return []Property{}, nil
	}
	if err != nil {
		return nil, err
	}
	props := []Property{}
	for line := range strings.Lines(string(b)) {
		if k, v, ok := bedrockLine(line); ok {
			// The last of a repeated name is the one that shows.
			props = SetProp(props, k, v)
		}
	}
	return props, nil
}

// setBedrockLines changes values where they stand, keeping Mojang's comments,
// and adds the names the file does not have.
func setBedrockLines(file string, changes []Property) string {
	done := map[string]bool{}
	var out strings.Builder
	for line := range strings.Lines(file) {
		if k, _, ok := bedrockLine(line); ok {
			if i := slices.IndexFunc(changes, func(p Property) bool { return p.Key == k }); i >= 0 {
				end := line[len(strings.TrimRight(line, "\r\n")):]
				line, done[k] = k+"="+changes[i].Value+end, true
			}
		}
		out.WriteString(line)
	}
	text := out.String()
	for _, c := range changes {
		if !done[c.Key] {
			if text != "" && !strings.HasSuffix(text, "\n") {
				text += "\n"
			}
			text, done[c.Key] = text+c.Key+"="+c.Value+"\n", true
		}
	}
	return text
}

// --- How it runs ---

func (*BedrockServer) Java() bool       { return false }
func (*BedrockServer) Protocol() string { return "udp" }
func (*BedrockServer) DefaultPort() int { return bedrockDefaultPort }

// Every line starts with the time, as in "[2026-12-25 20:48:38:458 INFO] ".
const bedrockPrefix = `^(?:NO LOG FILE! - )?\[\d{4}-\d\d-\d\d \d\d:\d\d:\d\d:\d{3} INFO\] `

var bedrockConsole = ConsoleWords{
	Ready: regexp.MustCompile(bedrockPrefix + `Server started\.$`),
	// Gamertags can hold spaces.
	Joined:   regexp.MustCompile(bedrockPrefix + `Player connected: ([^,]{1,40}), xuid: \d*(?:, pfid: \w*)?$`),
	Left:     regexp.MustCompile(bedrockPrefix + `Player disconnected: ([^,]{1,40}), xuid: \d*(?:, pfid: \w*)?$`),
	Stopping: regexp.MustCompile(bedrockPrefix + `(?:Server stop requested\.|Stopping server\.\.\.)$`),
}

func (*BedrockServer) StopCommand() string   { return "stop" }
func (*BedrockServer) Console() ConsoleWords { return bedrockConsole }

func (b *BedrockServer) Command(start Start) (*exec.Cmd, error) {
	program, err := start.Bedrock(start.Dir)
	if err != nil {
		return nil, err
	}
	cmd := exec.Command(program)
	// It loads what it ships with from its own folder.
	cmd.Env = append(os.Environ(), "LD_LIBRARY_PATH=.")
	return cmd, nil
}

var udpPortsRE = regexp.MustCompile(`^(?:\d+(?:-\d+)?:)?(\d+)(?:-(\d+))?$`)

// UDPPorts is the first and last UDP port the server binds: its own port,
// unless server-udp-ports says otherwise.
func UDPPorts(props []Property, port int) (first, last int) {
	m := udpPortsRE.FindStringSubmatch(GetProp(props, "server-udp-ports", ""))
	if m == nil {
		return port, port
	}
	first, _ = strconv.Atoi(m[1])
	last = first
	if m[2] != "" {
		last, _ = strconv.Atoi(m[2])
	}
	return first, last
}

// PortFree matters more here than for Java: with its port taken, Bedrock still
// says it has started, and nobody can join.
func (*BedrockServer) PortFree(props []Property, port int) error {
	// Players first reach the server over TCP, then play over UDP.
	ln, err := net.Listen("tcp", ":"+strconv.Itoa(port))
	if err != nil {
		return portTaken(port)
	}
	ln.Close()
	first, last := UDPPorts(props, port)
	for p := first; p <= last && p < first+maxPortRange && p <= 65535; p++ {
		c, err := net.ListenPacket("udp", ":"+strconv.Itoa(p))
		if err != nil {
			return portTaken(p)
		}
		c.Close()
	}
	return nil
}

func (*BedrockServer) ReadSettings(path string) ([]Property, error) {
	return ReadBedrockProperties(path)
}

func (*BedrockServer) ChangeSettings(path string, changes []Property) error {
	for _, c := range changes {
		bad := func(s string) bool { return strings.ContainsFunc(s, unicode.IsControl) }
		if bad(c.Key) || bad(c.Value) || strings.ContainsAny(c.Key, "=#") || strings.TrimSpace(c.Key) != c.Key {
			return apierr.Invalid("a setting's name or value can't be written to server.properties")
		}
	}
	b, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return system.WriteFileAtomic(path, []byte(setBedrockLines(string(b), changes)))
}
