package extension

// A .cwplugin file: a zip with plugin.json and one program per system. It comes
// from a stranger until an admin says otherwise.

import (
	"archive/zip"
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
	"runtime"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"craftwarden/internal/apierr"
	"craftwarden/internal/auth"
	"craftwarden/internal/backup"
	"craftwarden/internal/content"
)

const (
	pluginAPIVersion = 1
	maxPluginPackage = 200 << 20 // uploaded, and unpacked
	maxPluginFiles   = 200
	maxManifest      = 64 << 10
)

// PluginManifest is plugin.json.
type PluginManifest struct {
	ID          string                     `json:"id"`
	Name        string                     `json:"name"`
	Version     string                     `json:"version"`
	API         int                        `json:"api"`
	Description string                     `json:"description"`
	Author      string                     `json:"author"`
	Permissions []auth.Permission          `json:"permissions"`
	Page        *PluginPage                `json:"page,omitempty"`
	Actions     map[string]auth.Permission `json:"actions,omitempty"`
	Programs    map[string]string          `json:"programs"`
}

// PluginPage is the tab a plugin adds, and who may see it.
type PluginPage struct {
	Name  string          `json:"name"`
	Needs auth.Permission `json:"needs"`
}

// What a plugin can be given. manage is never one of them.
var pluginPermissions = []auth.Permission{auth.PermView, auth.PermMessage, auth.PermControl, auth.PermCommand, auth.PermContent, auth.PermFiles, auth.PermSite}

// What a person can need for a plugin's page or action.
var personPermissions = []auth.Permission{auth.PermView, auth.PermControl, auth.PermCommand, auth.PermContent, auth.PermManage}

var (
	PluginIDRE      = regexp.MustCompile(`^[a-z0-9-]{1,32}$`)
	pluginVersionRE = regexp.MustCompile(`^[A-Za-z0-9.+_-]{1,32}$`)
	actionNameRE    = regexp.MustCompile(`^[A-Za-z0-9._-]{1,40}$`)
)

func notAPlugin(why string) error {
	return apierr.Invalid("that is not a plugin CraftWarden can use: " + why)
}

// plainText reports whether a name or description is short and has nothing a
// person can't see.
func plainText(s string, limit int) bool {
	return utf8.ValidString(s) && utf8.RuneCountInString(s) <= limit &&
		!strings.ContainsFunc(s, func(r rune) bool { return hidden(r) || unicode.IsControl(r) })
}

// thisSystem is the name of this computer's program in a package.
func thisSystem() string { return runtime.GOOS + "-" + runtime.GOARCH }

func parseManifest(b []byte) (PluginManifest, error) {
	var m PluginManifest
	if err := json.Unmarshal(b, &m); err != nil {
		return m, notAPlugin("plugin.json can't be read")
	}
	if problems := manifestProblems(m); len(problems) > 0 {
		return m, notAPlugin(problems[0])
	}
	if m.Permissions == nil {
		m.Permissions = []auth.Permission{}
	}
	return m, nil
}

// manifestProblems is everything that makes the panel refuse a plugin.json.
// The panel reports the first; plugin check lists them all.
func manifestProblems(m PluginManifest) []string {
	var out []string
	bad := func(format string, args ...any) { out = append(out, fmt.Sprintf(format, args...)) }
	// The id names a folder, which Windows won't allow for a device's name.
	if !PluginIDRE.MatchString(m.ID) || content.WindowsDevice.MatchString(m.ID) {
		bad("its id must be 1 to 32 lowercase letters, digits and dashes")
	}
	if m.API != pluginAPIVersion {
		bad("it is made for plugin API %d, and this CraftWarden has %d", m.API, pluginAPIVersion)
	}
	if strings.TrimSpace(m.Name) == "" || !plainText(m.Name, 40) {
		bad("its name must be 1 to 40 plain characters")
	}
	if !pluginVersionRE.MatchString(m.Version) {
		bad("it has no usable version")
	}
	if !plainText(m.Description, 300) || !plainText(m.Author, 60) {
		bad("its description or author is too long or not plain text")
	}
	for i, p := range m.Permissions {
		if !slices.Contains(pluginPermissions, p) || slices.Contains(m.Permissions[:i], p) {
			bad("it asks for a permission that doesn't exist or twice: %q", p)
		}
	}
	if m.Page != nil {
		if strings.TrimSpace(m.Page.Name) == "" || !plainText(m.Page.Name, 24) || !slices.Contains(personPermissions, m.Page.Needs) {
			bad("its page needs a name of up to 24 characters and a permission")
		}
	}
	if len(m.Actions) > 100 {
		bad("it has too many actions")
	}
	for _, name := range slices.Sorted(maps.Keys(m.Actions)) {
		if !actionNameRE.MatchString(name) || !slices.Contains(personPermissions, m.Actions[name]) {
			bad("its action %q needs a plain name and a permission", name)
		}
	}
	if _, ok := m.Programs[thisSystem()]; !ok {
		bad("it has no program for this computer (%s)", thisSystem())
	}
	for _, system := range slices.Sorted(maps.Keys(m.Programs)) {
		if p := m.Programs[system]; !safePluginPath(p) || p == "plugin.json" {
			bad("it has an unsafe path: %q", p)
		}
	}
	return out
}

// safePluginPath accepts a path that means the same file on every system and
// stays inside the folder it is unpacked into.
func safePluginPath(p string) bool {
	if p == "" || len(p) > 200 || !utf8.ValidString(p) || path.Clean(p) != p || !filepath.IsLocal(p) {
		return false
	}
	for part := range strings.SplitSeq(p, "/") {
		if part == "." || part == ".." || strings.ContainsAny(part, `\<>:"|?*`) || strings.ContainsFunc(part, unicode.IsControl) ||
			strings.HasSuffix(part, ".") || strings.HasSuffix(part, " ") || content.WindowsDevice.MatchString(part) {
			return false
		}
	}
	return true
}

// unpackPlugin checks a package and unpacks it into dest, which must not exist.
func unpackPlugin(archive, dest string, limit int64) (m PluginManifest, err error) {
	z, err := zip.OpenReader(archive)
	// Go reports unsafe names this way when asked to; we check them ourselves.
	if err != nil && !errors.Is(err, zip.ErrInsecurePath) {
		return m, notAPlugin("it is not a zip file")
	}
	defer z.Close()
	if len(z.File) > maxPluginFiles {
		return m, notAPlugin("it holds too many files")
	}

	// Everything is checked before anything is written.
	seen := map[string]bool{}
	var declared uint64
	var manifest *zip.File
	for _, f := range z.File {
		name := strings.TrimSuffix(f.Name, "/")
		if !safePluginPath(name) {
			return m, notAPlugin(fmt.Sprintf("it has an unsafe path: %q", f.Name))
		}
		if t := f.Mode().Type(); t != 0 && t != fs.ModeDir {
			return m, notAPlugin(fmt.Sprintf("it holds a link or special file: %q", f.Name))
		}
		// Windows and macOS don't tell these apart.
		if key := strings.ToLower(name); seen[key] {
			return m, notAPlugin(fmt.Sprintf("it holds %q twice", f.Name))
		} else {
			seen[key] = true
		}
		declared += f.UncompressedSize64
		if f.UncompressedSize64 > uint64(limit) || declared > uint64(limit) {
			return m, notAPlugin("it is too large")
		}
		if f.Name == "plugin.json" {
			manifest = f
		}
	}
	if manifest == nil {
		return m, notAPlugin("it has no plugin.json")
	}
	in, err := manifest.Open()
	if err != nil {
		return m, notAPlugin("it is damaged")
	}
	b, err := io.ReadAll(io.LimitReader(in, maxManifest+1))
	in.Close()
	if err != nil || len(b) > maxManifest {
		return m, notAPlugin("plugin.json is damaged or too large")
	}
	if m, err = parseManifest(b); err != nil {
		return m, err
	}
	for system, p := range m.Programs {
		if !slices.ContainsFunc(z.File, func(f *zip.File) bool { return f.Name == p && f.Mode().IsRegular() }) {
			return m, notAPlugin("the program for " + system + " is missing")
		}
	}

	if err := os.Mkdir(dest, 0o700); err != nil {
		return m, err
	}
	root, err := os.OpenRoot(dest)
	if err != nil {
		return m, err
	}
	defer root.Close()
	left := limit
	for _, f := range z.File {
		name := filepath.FromSlash(strings.TrimSuffix(f.Name, "/"))
		if f.Mode().IsDir() {
			if err := root.MkdirAll(name, 0o700); err != nil {
				return m, notAPlugin("it could not be unpacked")
			}
			continue
		}
		mode := fs.FileMode(0o600)
		for _, p := range m.Programs {
			if p == f.Name {
				mode = 0o700
			}
		}
		in, err := f.Open()
		if err != nil {
			return m, notAPlugin("it is damaged")
		}
		// The real bytes count, not the size the zip claims.
		n, err := backup.UnpackFile(root, name, mode, in, left, io.Discard)
		in.Close()
		if err != nil {
			return m, notAPlugin("it could not be unpacked; it may be damaged")
		}
		if left -= n; left < 0 {
			return m, notAPlugin("it is too large")
		}
	}
	return m, nil
}
