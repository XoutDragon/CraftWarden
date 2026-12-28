package platform

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"craftwarden/internal/catalog"
)

// Version is a Minecraft release from Mojang's manifest.
type Version struct {
	ID          string    `json:"id"`
	Type        string    `json:"type"`
	URL         string    `json:"url"`
	ReleaseTime time.Time `json:"releaseTime"`

	Build string `json:"-"` // the loader version wanted; empty for the newest
}

// Installer downloads server files and Java runtimes.
type Installer struct {
	catalog.Downloads
	*catalog.Sources
	dataDir string

	// Where things come from. Tests replace these with fakes.
	ManifestURL, objectsURL, adoptium, PaperURL, FabricURL string
	NeoForgeURL, ForgeURL, GeyserURL, VelocityURL          string
	InstallerTimeout                                       time.Duration
	BedrockURL                                             string
	BedrockAllowed                                         func(*url.URL) bool // where Bedrock may come from
	BedrockKept                                            time.Duration       // how long its newest version is remembered
	GOOS, GOARCH                                           string
	EnsureJava                                             func(ctx context.Context, major int, progress func(string, int)) (string, error)

	platforms []Platform
	Programs  map[string]Program // how what is no server type runs

	mu       sync.Mutex
	versions []Version
	fetched  time.Time

	javaMu sync.Mutex // one Java download at a time
}

func New(dataDir string) *Installer {
	in := &Installer{
		Downloads:   catalog.Downloads{Client: &http.Client{}},
		Sources:     catalog.NewSources(dataDir),
		dataDir:     dataDir,
		Programs:    map[string]Program{},
		ManifestURL: "https://piston-meta.mojang.com/mc/game/version_manifest_v2.json",
		objectsURL:  "https://launcher.mojang.com/v1/objects",
		adoptium:    "https://api.adoptium.net",
		PaperURL:    "https://fill.papermc.io/v3/projects/paper",
		FabricURL:   "https://meta.fabricmc.net/v2/versions",
		NeoForgeURL: "https://maven.neoforged.net/releases/net/neoforged/neoforge",
		ForgeURL:    "https://maven.minecraftforge.net/net/minecraftforge/forge",

		GeyserURL:   "https://download.geysermc.org/v2/projects",
		VelocityURL: "https://fill.papermc.io/v3/projects/velocity",

		InstallerTimeout: installerTimeout,

		BedrockURL:     "https://net-secondary.web.minecraft-services.net/api/v1.0/download/links",
		BedrockAllowed: mojangHost,
		BedrockKept:    10 * time.Minute,
		GOOS:           runtime.GOOS,
		GOARCH:         runtime.GOARCH,
	}
	in.EnsureJava = in.Java
	in.platforms = []Platform{vanilla{in}, &paper{in: in}, fabric{in}, neoforge{in}, forge{in}, &BedrockServer{in: in}}
	return in
}

// Versions lists full releases, newest first.
func (in *Installer) Versions(ctx context.Context) ([]Version, error) {
	in.mu.Lock()
	defer in.mu.Unlock()
	if in.versions != nil && time.Since(in.fetched) < time.Hour {
		return in.versions, nil
	}
	var manifest struct {
		Versions []Version `json:"versions"`
	}
	if err := in.GetJSON(ctx, in.ManifestURL, &manifest); err != nil {
		if in.versions != nil {
			return in.versions, nil
		}
		return nil, fmt.Errorf("could not load the Minecraft version list: %w", err)
	}
	// Mojang publishes server downloads from 1.2.5 onwards.
	oldest := time.Date(2012, 3, 29, 0, 0, 0, 0, time.UTC)
	var out []Version
	for _, v := range manifest.Versions {
		if v.Type == "release" && !v.ReleaseTime.Before(oldest) {
			out = append(out, v)
		}
	}
	in.versions, in.fetched = out, time.Now()
	return out, nil
}

type Result struct {
	JavaMajor int
	Installed
}

// mojangVersion is what Mojang publishes about one Minecraft version.
type mojangVersion struct {
	Downloads struct {
		Server *struct {
			SHA1 string `json:"sha1"`
			URL  string `json:"url"`
		} `json:"server"`
	} `json:"downloads"`
	JavaVersion struct {
		Major int `json:"majorVersion"`
	} `json:"javaVersion"`
}

// Install puts a server of the given kind in dir and makes sure a suitable Java
// exists. Whatever the kind, Mojang says which Java a Minecraft version needs.
// build asks for one version of the loader, as a modpack does.
func (in *Installer) Install(ctx context.Context, kind, version, build, dir string, progress func(step string, pct int),
	console func(string)) (Result, error) {
	var none Result
	platform, err := in.Platform(kind)
	if err != nil {
		return none, err
	}
	// Without Java, the version is the platform's own, not Mojang's manifest's.
	if !in.Program(kind).Java() {
		installed, err := platform.Install(ctx, Version{ID: version}, mojangVersion{}, dir, progress)
		return Result{Installed: installed}, err
	}
	versions, err := in.Versions(ctx)
	if err != nil {
		return none, err
	}
	i := slices.IndexFunc(versions, func(v Version) bool { return v.ID == version })
	if i < 0 {
		return none, fmt.Errorf("Minecraft %s was not found", version)
	}
	var meta mojangVersion
	if err := in.GetJSON(ctx, versions[i].URL, &meta); err != nil {
		return none, err
	}
	wanted := versions[i]
	wanted.Build = build
	installed, err := platform.Install(ctx, wanted, meta, dir, progress)
	if err != nil {
		return none, err
	}
	res := Result{JavaMajor: max(meta.JavaVersion.Major, 8), Installed: installed}
	if res.JavaMajor == 16 {
		res.JavaMajor = 17 // Java 16 is retired; 1.17 runs on 17
	}
	java, err := in.EnsureJava(ctx, res.JavaMajor, progress)
	if err != nil {
		return res, err
	}
	if setup, ok := platform.(setupRunner); ok {
		res.Launch, err = setup.Setup(ctx, java, dir, res.Installed, progress, console)
	}
	return res, err
}

// mojangServer puts Mojang's server.jar for one version in dir.
func (in *Installer) mojangServer(ctx context.Context, v Version, meta mojangVersion, dir string, progress func(string, int)) error {
	server := meta.Downloads.Server
	if server == nil {
		return fmt.Errorf("Mojang has no server download for Minecraft %s", v.ID)
	}
	step := "Downloading Minecraft " + v.ID
	err := in.Download(ctx, server.URL, filepath.Join(dir, "server.jar"), sha1.New(), server.SHA1,
		func(pct int) { progress(step, pct) })
	if err != nil {
		return fmt.Errorf("Minecraft download failed: %w", err)
	}
	return nil
}

// log4jFix applies Mojang's published mitigation for Log4Shell
// (CVE-2021-44228), which lets players run code on unpatched 1.7–1.18 servers.
func (in *Installer) log4jFix(ctx context.Context, released time.Time, dir string) ([]string, error) {
	day := func(y int, m time.Month, d int) time.Time { return time.Date(y, m, d, 0, 0, 0, 0, time.UTC) }
	var sum, name string
	switch {
	case released.Before(day(2013, 10, 1)), !released.Before(day(2021, 12, 10)):
		return nil, nil
	case !released.Before(day(2021, 6, 8)):
		return []string{"-Dlog4j2.formatMsgNoLookups=true"}, nil
	case released.Before(day(2017, 6, 2)):
		sum, name = "dd2b723346a8dcd48e7f4d245f6bf09e98db9696", "log4j2_17-111.xml"
	default:
		sum, name = "02937d122c86ce73319ef9975b58896fc1b491d1", "log4j2_112-116.xml"
	}
	url := in.objectsURL + "/" + sum + "/" + name
	if err := in.Download(ctx, url, filepath.Join(dir, name), sha1.New(), sum, func(int) {}); err != nil {
		return nil, err
	}
	return []string{"-Dlog4j.configurationFile=" + name}, nil
}

// Java returns a Java binary of exactly the given major version. It prefers
// one already on the system and otherwise downloads Eclipse Temurin.
func (in *Installer) Java(ctx context.Context, major int, progress func(string, int)) (string, error) {
	in.javaMu.Lock()
	defer in.javaMu.Unlock()

	home := filepath.Join(in.dataDir, "java", strconv.Itoa(major))
	candidates := []string{javaBinary(home)}
	if p, err := exec.LookPath("java"); err == nil {
		candidates = append(candidates, p)
	}
	for _, c := range append(candidates, installedJava()...) {
		if javaMajor(c) == major {
			return filepath.Abs(c)
		}
	}
	return in.downloadJava(ctx, major, home, progress)
}

// downloadJava unpacks Eclipse Temurin into home and returns its binary.
func (in *Installer) downloadJava(ctx context.Context, major int, home string, progress func(string, int)) (string, error) {
	osName := map[string]string{"linux": "linux", "darwin": "mac", "windows": "windows"}[runtime.GOOS]
	arch := map[string]string{"amd64": "x64", "arm64": "aarch64"}[runtime.GOARCH]
	none := fmt.Errorf("no Java %d download exists for this computer; please install it yourself", major)
	if osName == "" || arch == "" {
		return "", none
	}
	arches := []string{arch}
	// Old Java has no ARM build for Windows or Mac, and both can run x64.
	if arch == "aarch64" && osName != "linux" {
		arches = append(arches, "x64")
	}
	var builds []struct {
		Binary struct {
			Package struct {
				Link     string `json:"link"`
				Checksum string `json:"checksum"`
			} `json:"package"`
		} `json:"binary"`
	}
	for _, arch := range arches {
		url := fmt.Sprintf("%s/v3/assets/latest/%d/hotspot?architecture=%s&image_type=jre&os=%s&vendor=eclipse", in.adoptium, major, arch, osName)
		if err := in.GetJSON(ctx, url, &builds); err != nil {
			return "", fmt.Errorf("could not look up Java %d: %w", major, err)
		}
		if len(builds) > 0 {
			break
		}
	}
	if len(builds) == 0 {
		return "", none
	}
	if err := os.MkdirAll(filepath.Dir(home), 0o755); err != nil {
		return "", err
	}
	// Temurin ships a .zip for Windows and a .tar.gz elsewhere.
	ext, unpack := ".tar.gz", untar
	if runtime.GOOS == "windows" {
		ext, unpack = ".zip", unzip
	}
	archive := home + ext
	defer os.Remove(archive)
	pkg := builds[0].Binary.Package
	step := fmt.Sprintf("Downloading Java %d", major)
	if err := in.Download(ctx, pkg.Link, archive, sha256.New(), pkg.Checksum, func(p int) { progress(step, p) }); err != nil {
		return "", fmt.Errorf("Java download failed: %w", err)
	}
	progress(fmt.Sprintf("Unpacking Java %d", major), 100)
	tmp := home + ".tmp"
	defer os.RemoveAll(tmp)
	if err := errors.Join(os.RemoveAll(tmp), os.RemoveAll(home)); err != nil {
		return "", err
	}
	if err := unpack(archive, tmp); err != nil {
		return "", fmt.Errorf("could not unpack Java: %w", err)
	}
	if err := os.Rename(tmp, home); err != nil {
		return "", err
	}
	bin := javaBinary(home)
	if javaMajor(bin) != major {
		return "", fmt.Errorf("the downloaded Java %d does not run on this computer", major)
	}
	return filepath.Abs(bin)
}

func javaBinary(home string) string {
	switch runtime.GOOS {
	case "darwin":
		return filepath.Join(home, "Contents", "Home", "bin", "java")
	case "windows":
		return filepath.Join(home, "bin", "java.exe")
	}
	return filepath.Join(home, "bin", "java")
}

var javaVersionRE = regexp.MustCompile(`version "(?:1\.)?(\d+)`)

func javaMajor(bin string) int {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, bin, "-version").CombinedOutput()
	if err != nil {
		return 0
	}
	m := javaVersionRE.FindSubmatch(out)
	if m == nil {
		return 0
	}
	n, _ := strconv.Atoi(string(m[1]))
	return n
}

// untar unpacks a .tar.gz, dropping its single top-level folder. os.Root
// keeps every path inside dest whatever the archive contains.
func untar(archive, dest string) error {
	f, err := os.Open(archive)
	if err != nil {
		return err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dest, 0o755); err != nil {
		return err
	}
	root, err := os.OpenRoot(dest)
	if err != nil {
		return err
	}
	defer root.Close()
	tr := tar.NewReader(gz)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		_, name, _ := strings.Cut(strings.TrimPrefix(h.Name, "./"), "/")
		if name = strings.TrimSuffix(name, "/"); name == "" {
			continue
		}
		if h.Typeflag != tar.TypeDir {
			if err := root.MkdirAll(filepath.Dir(name), 0o755); err != nil {
				return err
			}
		}
		switch h.Typeflag {
		case tar.TypeDir:
			err = root.MkdirAll(name, 0o755)
		case tar.TypeSymlink:
			err = root.Symlink(h.Linkname, name)
		case tar.TypeReg:
			var out *os.File
			out, err = root.OpenFile(name, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, os.FileMode(h.Mode)&0o755)
			if err == nil {
				_, err = io.Copy(out, tr)
				err = errors.Join(err, out.Close())
			}
		}
		if err != nil {
			return err
		}
	}
}
