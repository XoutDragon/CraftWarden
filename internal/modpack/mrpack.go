package modpack

import (
	"archive/zip"
	"crypto/sha512"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"craftwarden/internal/apierr"
	"craftwarden/internal/content"
	"craftwarden/internal/platform"
)

// The .mrpack format: a zip holding modrinth.index.json and folders of files to
// copy over the server.
// https://support.modrinth.com/en/articles/8802351-modrinth-modpack-format-mrpack

const (
	mrpackIndexName = "modrinth.index.json"
	mrpackFormat    = 1
)

type Index struct {
	FormatVersion int               `json:"formatVersion"`
	Game          string            `json:"game"`
	VersionID     string            `json:"versionId"`
	Name          string            `json:"name"`
	Summary       string            `json:"summary,omitempty"`
	Files         []File            `json:"files"`
	Dependencies  map[string]string `json:"dependencies"`
}

type File struct {
	Path      string            `json:"path"`
	Hashes    map[string]string `json:"hashes"` // sha1 and sha512
	Env       *Env              `json:"env,omitempty"`
	Downloads []string          `json:"downloads"`
	FileSize  int64             `json:"fileSize"`
}

// Env says where a file belongs: required, optional or unsupported.
type Env struct {
	Client string `json:"client"`
	Server string `json:"server"`
}

// Limits keep a pack from filling the disk or the memory.
type Limits struct {
	Files    int   // files the pack lists plus entries in its zip
	Packed   int64 // the .mrpack itself
	unpacked int64 // everything it puts on disk, counted as it is written
	index    int64 // modrinth.index.json
	Contents int64 // the zip's table of contents
	settings int64 // a server.properties from the pack, which is read whole
}

var defaultPackLimits = Limits{
	Files: 10_000, Packed: 500 << 20, unpacked: 4 << 30, index: 8 << 20, Contents: 16 << 20,
	settings: 64 << 10,
}

const (
	maxPackDepth     = 20 // folders within folders, which cost space of their own
	maxPackAddresses = 10 // places one file can be downloaded from
)

// The folders copied over the server, in this order. client-overrides never is.
var overrideFolders = []string{"overrides", "server-overrides"}

// The loaders a pack can ask for, and the type of server each one means.
var packLoaders = map[string]string{"fabric-loader": platform.KindFabric, "forge": platform.KindForge, "neoforge": platform.KindNeoForge}

var (
	MinecraftVersionRE = regexp.MustCompile(`^[0-9]+(\.[0-9]+){1,3}$`)
	loaderVersionRE    = regexp.MustCompile(`^[0-9A-Za-z][0-9A-Za-z.+_-]{0,63}$`)
	shortNameRE        = regexp.MustCompile(`~[0-9]`) // Windows' LIBRAR~1 for libraries
)

func badPath(p string) error {
	return apierr.Invalid(fmt.Sprintf("the pack names a file CraftWarden won't write: %q", p))
}

// SafePath accepts a relative path, written with forward slashes, that means
// the same file on every system and can't leave the folder it is written in.
func SafePath(p string) error {
	bad := func() error { return badPath(p) }
	if p == "" || len(p) > 400 || !utf8.ValidString(p) || strings.ContainsAny(p, `\:<>"|?*`) ||
		strings.ContainsFunc(p, unicode.IsControl) || strings.HasPrefix(p, "/") {
		return bad()
	}
	parts := strings.Split(p, "/")
	if len(parts) > maxPackDepth {
		return bad()
	}
	for _, part := range parts {
		// Windows drops a trailing dot or space, so "eula.txt." is eula.txt.
		if part == "" || part == "." || part == ".." || len(part) > 200 ||
			strings.HasSuffix(part, ".") || strings.HasSuffix(part, " ") || content.WindowsDevice.MatchString(part) {
			return bad()
		}
	}
	if !filepath.IsLocal(filepath.FromSlash(p)) {
		return bad()
	}
	return nil
}

// CleanPath is SafePath for what goes into a server's own folder, where names
// matter.
func CleanPath(p string) error {
	if err := SafePath(p); err != nil {
		return err
	}
	top, _, _ := strings.Cut(p, "/")
	// Names at the top are compared with ones that must not be written. Other
	// alphabets have letters that some systems treat as these, such as ſ for s.
	for _, r := range top {
		if r > unicode.MaxASCII {
			return badPath(p)
		}
	}
	if shortNameRE.MatchString(top) {
		return badPath(p)
	}
	return nil
}

// Files in a server's folder that decide what runs or who is in charge. A pack
// doesn't get to write them.
var packMayNotWrite = []string{
	"eula.txt", "user_jvm_args.txt", "fabric-server-launcher.properties",
	"ops.json", "whitelist.json", "banned-players.json", "banned-ips.json", "usercache.json",
	".hotspotrc", ".hotspot_compiler", // Java reads these where it starts
	// Minecraft turns these old lists into the ones above when it starts.
	"ops.txt", "white-list.txt", "banned-players.txt", "banned-ips.txt",
}

// Kinds of file at the top of a server's folder that are a program, a library
// Java might load from there, or a way to start one.
var packMayNotAdd = []string{
	".jar", ".exe", ".com", ".scr", ".msi", ".dll", ".so", ".dylib", ".jnilib",
	".sh", ".command", ".desktop", ".bat", ".cmd", ".ps1", ".vbs", ".js", ".jse", ".wsf", ".lnk", ".pif", ".reg",
}

// packIgnores reports whether a path from a pack is left out.
func packIgnores(p string) bool {
	first, _, below := strings.Cut(p, "/")
	first = strings.ToLower(first)
	switch first {
	case "libraries", "versions", ".fabric": // the server program itself
		return true
	}
	if slices.Contains(packMayNotWrite, first) {
		return true
	}
	if below {
		return false
	}
	return slices.Contains(packMayNotAdd, filepath.Ext(first))
}

// Pack is an opened .mrpack that has passed every check that needs no
// download.
type Pack struct {
	Name, VersionID string
	Kind, Minecraft string
	Build           string // the loader's version; empty for vanilla

	Downloads []File      // what a server needs from the file list
	Overrides []packEntry // in the order to copy them
	Unchecked []string    // jars that Modrinth does not vouch for
	curse     []curseFile // CurseForge's files, in place of downloads
	supplied  string      // where files the user uploaded for it are, by SHA-1
	serverZip *os.File    // the author's server pack, when it is used
	listed    int64       // bytes the file list says it will download

	// Installed are files already on this computer, by CurseForge's file id.
	Installed map[string]string

	zip  *zip.Reader
	file *os.File
}

type packEntry struct {
	Path string // where it goes in the server's folder
	File *zip.File
}

func (p *Pack) Close() error {
	if p.serverZip != nil {
		p.serverZip.Close()
	}
	return p.file.Close()
}

func notAPack(why string) error {
	return apierr.Invalid("that is not a modpack CraftWarden can use: " + why)
}

// OpenZip opens a pack of either format within the limits on the zip itself.
func OpenZip(path string, limits Limits) (_ *os.File, _ *zip.Reader, err error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, nil, err
	}
	defer func() {
		if err != nil {
			f.Close()
		}
	}()
	info, err := f.Stat()
	if err != nil {
		return nil, nil, err
	}
	if info.Size() > limits.Packed {
		return nil, nil, apierr.Invalid("the pack is larger than 500 MB")
	}
	capped := &content.CappedReader{R: f, Left: limits.Contents}
	z, err := zip.NewReader(capped, info.Size())
	// Go reports unsafe names this way when asked to; we check them ourselves.
	if err != nil && !errors.Is(err, zip.ErrInsecurePath) {
		return nil, nil, notAPack("it is not a readable zip file")
	}
	capped.Open = true
	if len(z.File) > limits.Files {
		return nil, nil, apierr.Invalid("the pack has too many files")
	}
	return f, z, nil
}

// zipFiles checks every name and kind of entry, and returns the files.
func zipFiles(z *zip.Reader) ([]packEntry, error) {
	var out []packEntry
	for _, z := range z.File {
		name, isDir := strings.CutSuffix(z.Name, "/")
		if err := CleanPath(name); err != nil {
			return nil, err
		}
		mode := z.Mode()
		if !mode.IsRegular() && !mode.IsDir() {
			return nil, apierr.Invalid(fmt.Sprintf("the pack holds a link or a special file: %q", z.Name))
		}
		if !isDir && !mode.IsDir() {
			out = append(out, packEntry{name, z})
		}
	}
	return out, nil
}

// overridesFrom picks what is to be copied over the server out of these
// folders, in their order. A folder of "" is the whole zip.
func overridesFrom(files []packEntry, folderNames ...string) ([]packEntry, error) {
	folders := map[string][]packEntry{}
	settings := map[string]bool{}
	for _, e := range files {
		folder, rest := "", e.Path
		if !slices.Contains(folderNames, "") {
			var ok bool
			if folder, rest, ok = strings.Cut(e.Path, "/"); !ok || !slices.Contains(folderNames, folder) {
				continue
			}
		}
		if err := CleanPath(rest); err != nil {
			return nil, err
		}
		// The settings file is merged line by line, so a pack gets one in
		// each folder, however it is spelt.
		if strings.EqualFold(rest, "server.properties") {
			if settings[folder] {
				return nil, notAPack("it has more than one server.properties in one folder")
			}
			settings[folder] = true
		}
		if !packIgnores(rest) {
			folders[folder] = append(folders[folder], packEntry{rest, e.File})
		}
	}
	var out []packEntry
	for _, folder := range folderNames {
		out = append(out, folders[folder]...)
	}
	return out, nil
}

// onlyOne finds the file that describes a pack.
func onlyOne(files []packEntry, name string) (*zip.File, error) {
	var found *zip.File
	for _, e := range files {
		if e.Path == name {
			if found != nil {
				return nil, notAPack("it has two " + name + " files")
			}
			found = e.File
		}
	}
	return found, nil
}

// openPack reads a .mrpack and checks all of it that can be checked before
// anything is downloaded or written.
func openPack(path string, limits Limits, sources *packSources) (_ *Pack, err error) {
	f, z, err := OpenZip(path, limits)
	if err != nil {
		return nil, err
	}
	p := &Pack{file: f, zip: z}
	defer func() {
		if err != nil {
			f.Close()
		}
	}()
	files, err := zipFiles(z)
	if err != nil {
		return nil, err
	}
	index, err := onlyOne(files, mrpackIndexName)
	if err != nil {
		return nil, err
	}
	overrides, err := overridesFrom(files, overrideFolders...)
	if err != nil {
		return nil, err
	}
	if index == nil {
		return nil, notAPack("it has no " + mrpackIndexName)
	}
	idx, err := readIndex(index, limits.index)
	if err != nil {
		return nil, err
	}
	p.Name, p.VersionID = apierr.Shorten(idx.Name, 100), apierr.Shorten(idx.VersionID, 100)
	if err := p.dependencies(idx.Dependencies); err != nil {
		return nil, err
	}

	if len(p.zip.File)+len(idx.Files) > limits.Files {
		return nil, apierr.Invalid("the pack has too many files")
	}
	seen := map[string]bool{}
	for _, file := range idx.Files {
		if err := CleanPath(file.Path); err != nil {
			return nil, err
		}
		// The settings file is only taken from inside the pack, where it is
		// merged with the panel's.
		if file.Env != nil && file.Env.Server == "unsupported" || packIgnores(file.Path) ||
			strings.EqualFold(file.Path, "server.properties") {
			continue
		}
		if seen[strings.ToLower(file.Path)] {
			return nil, notAPack("it lists " + file.Path + " twice")
		}
		seen[strings.ToLower(file.Path)] = true
		if len(file.Hashes["sha512"]) != 2*sha512.Size {
			return nil, notAPack("it gives no SHA-512 for " + file.Path)
		}
		if file.FileSize < 0 || file.FileSize > limits.unpacked {
			return nil, notAPack("it gives an impossible size for " + file.Path)
		}
		if p.listed += file.FileSize; p.listed > limits.unpacked {
			return nil, ErrUnpackedTooLarge
		}
		if len(file.Downloads) > maxPackAddresses {
			return nil, notAPack("it gives too many addresses for " + file.Path)
		}
		var allowed, modrinth []string
		for _, address := range file.Downloads {
			if u, err := url.Parse(address); err == nil && sources.allowed(u, false) {
				allowed = append(allowed, address)
				if sources.isModrinth(u) {
					modrinth = append(modrinth, address)
				}
			}
		}
		// A file counts as Modrinth's only if it can't come from anywhere
		// else, so with an address there the others are dropped.
		fromModrinth := len(modrinth) > 0
		if fromModrinth {
			allowed = modrinth
		}
		if len(allowed) == 0 {
			return nil, apierr.Invalid(fmt.Sprintf("the pack wants %s from a place that is not allowed; only Modrinth, GitHub and GitLab are", file.Path))
		}
		file.Downloads = allowed
		p.Downloads = append(p.Downloads, file)
		if !fromModrinth && isJar(file.Path) {
			p.Unchecked = append(p.Unchecked, file.Path)
		}
	}
	p.Overrides = overrides
	for _, e := range overrides {
		if isJar(e.Path) && !slices.Contains(p.Unchecked, e.Path) {
			p.Unchecked = append(p.Unchecked, e.Path)
		}
	}
	slices.Sort(p.Unchecked)
	return p, nil
}

func isJar(p string) bool {
	p = strings.TrimSuffix(strings.ToLower(p), content.DisabledExt)
	return strings.HasSuffix(p, ".jar")
}

var ErrUnpackedTooLarge = apierr.Invalid("the pack unpacks to more than 4 GB")

func readIndex(z *zip.File, limit int64) (Index, error) {
	var idx Index
	r, err := z.Open()
	if err != nil {
		return idx, notAPack(mrpackIndexName + " can't be read")
	}
	defer r.Close()
	b, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil || int64(len(b)) > limit {
		return idx, notAPack(mrpackIndexName + " can't be read, or is too large")
	}
	if err := json.Unmarshal(b, &idx); err != nil {
		return idx, notAPack(mrpackIndexName + " is damaged")
	}
	if idx.FormatVersion != mrpackFormat || idx.Game != "minecraft" {
		return idx, notAPack("it is in a format CraftWarden doesn't know")
	}
	return idx, nil
}

// dependencies reads which server the pack needs.
func (p *Pack) dependencies(deps map[string]string) error {
	p.Kind = platform.KindVanilla
	for _, name := range slices.Sorted(maps.Keys(deps)) {
		version := deps[name]
		if name == "minecraft" {
			p.Minecraft = version
			continue
		}
		kind, ok := packLoaders[name]
		if !ok {
			return apierr.Invalid(fmt.Sprintf("the pack needs %q, which CraftWarden can't set up", apierr.Shorten(name, 60)))
		}
		if p.Kind != platform.KindVanilla {
			return notAPack("it asks for more than one mod loader")
		}
		if !loaderVersionRE.MatchString(version) {
			return notAPack("its " + name + " version is not one")
		}
		p.Kind, p.Build = kind, version
	}
	if !MinecraftVersionRE.MatchString(p.Minecraft) {
		return notAPack("it doesn't name a Minecraft release")
	}
	return nil
}
