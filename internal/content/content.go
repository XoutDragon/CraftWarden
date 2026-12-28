package content

// Mods and plugins. The files in a server's plugins or mods folder are the
// truth; content.json beside panel.json remembers where each came from.

import (
	"archive/zip"
	"bytes"
	"cmp"
	"context"
	"crypto/sha512"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"craftwarden/internal/apierr"
	"craftwarden/internal/auth"
	"craftwarden/internal/catalog"
	"craftwarden/internal/platform"
	"craftwarden/internal/server"
	"craftwarden/internal/system"
)

// Mods are what is added to servers: mods, Minecraft plugins, datapacks and
// Geyser.
type Mods struct{ *server.Manager }

// Of is a server together with what is added to it.
func (m *Mods) Of(s *server.Server) *Server { return &Server{s, m} }

type Server struct {
	*server.Server
	all *Mods
}

const (
	DisabledExt  = ".disabled"
	MaxUpload    = 200 << 20
	MaxPlanned   = 60  // projects one install may bring in
	MaxLookups   = 120 // dependency entries one plan will ask Modrinth about
	sourceUpload = "upload"
	sourceByHand = "hand"
)

// DepRef names another project, or one version of it.
type DepRef struct {
	Project string `json:"project,omitempty"`
	Version string `json:"version,omitempty"`
}

// Record is what is remembered about one file.
type Record struct {
	File         string    `json:"file"` // without .disabled
	Name         string    `json:"name"`
	ProjectID    string    `json:"projectId,omitempty"`
	VersionID    string    `json:"versionId,omitempty"`
	Version      string    `json:"version,omitempty"`
	Published    time.Time `json:"published,omitzero"`
	SHA512       string    `json:"sha512"`
	ClientSide   string    `json:"clientSide,omitempty"`
	ServerSide   string    `json:"serverSide,omitempty"`
	Source       string    `json:"source"`
	Pack         bool      `json:"pack,omitempty"`     // added by a modpack
	Optional     bool      `json:"optional,omitempty"` // the pack can do without it
	Requires     []DepRef  `json:"requires,omitempty"`
	Incompatible []DepRef  `json:"incompatible,omitempty"`
}

func (r *Record) SetVersion(v catalog.Version, p catalog.Project) {
	r.Name, r.ProjectID, r.VersionID, r.Version, r.Published = p.Title, v.ProjectID, v.ID, v.Number, v.Published
	r.ClientSide, r.ServerSide = p.ClientSide, p.ServerSide
	r.Requires, r.Incompatible = nil, nil
	for _, d := range v.Dependencies {
		ref := DepRef{d.ProjectID, d.VersionID}
		if ref == (DepRef{}) {
			continue
		}
		switch d.Type {
		case "required":
			r.Requires = append(r.Requires, ref)
		case "incompatible":
			r.Incompatible = append(r.Incompatible, ref)
		}
	}
}

// names reports whether the reference means this file.
func (d DepRef) names(r Record) bool {
	if d.Project != "" {
		// A version is only given when just that one is meant.
		return d.Project == r.ProjectID && (d.Version == "" || d.Version == r.VersionID)
	}
	return d.Version != "" && d.Version == r.VersionID
}

type Installed struct {
	Record
	Enabled bool
	Icon    string // the address of its picture, if there is one
}

type side struct {
	Client string `json:"client"`
	Server string `json:"server"`
}

// ContentItem is one mod or plugin as the UI sees it.
type ContentItem struct {
	File       string   `json:"file"`
	Name       string   `json:"name"`
	ProjectID  string   `json:"projectId"`
	VersionID  string   `json:"versionId"`
	Version    string   `json:"version"`
	Enabled    bool     `json:"enabled"`
	Source     string   `json:"source"`
	Pack       bool     `json:"pack"`     // came with a modpack
	Optional   bool     `json:"optional"` // the modpack can do without it
	Side       side     `json:"side"`
	RequiredBy []string `json:"requiredBy"` // files that are turned on and need this one
	Icon       string   `json:"icon,omitempty"`
}

var WindowsDevice = regexp.MustCompile(`(?i)^(con|prn|aux|nul|com[0-9¹²³]|lpt[0-9¹²³])(\..*)?$`)

// CleanJarName accepts only a plain file name ending in .jar, on every system.
func CleanJarName(name string) error {
	bad := len(name) > 200 || len(name) <= len(".jar") || !strings.HasSuffix(name, ".jar") ||
		strings.HasPrefix(name, ".") || strings.ContainsAny(name, `/\:<>"|?*`) ||
		strings.ContainsFunc(name, unicode.IsControl) || WindowsDevice.MatchString(name) || !filepath.IsLocal(name)
	if bad {
		return apierr.Invalid(fmt.Sprintf("%q is not a file name CraftWarden accepts; it has to be a plain name ending in .jar", name))
	}
	return nil
}

// Place is what a server takes: its folder, the loaders whose projects fit,
// and the Minecraft version.
type Place struct {
	Folder  string
	Loaders []string
	Game    string
}

func (s *Server) Place() (Place, error) {
	at := s.Look()
	kind, game, state := at.Kind, at.Version, at.State
	var folder string
	for _, k := range s.all.Installer.Kinds() {
		if k.ID == kind {
			folder = k.Content
		}
	}
	if folder == platform.ContentNone {
		return Place{}, apierr.Conflict("this type of server takes no mods or plugins")
	}
	if state == server.StateInstalling || state == server.StateFailed {
		return Place{}, apierr.Conflict("finish setting up the server first")
	}
	c := Place{Folder: folder, Loaders: []string{kind}, Game: game}
	if kind == platform.KindPaper {
		c.Loaders = []string{platform.KindPaper, "spigot", "bukkit"}
	}
	return c, nil
}

// Records is ReadRecords for when the server is not held yet.
func (s *Server) Records() (out map[string]Record, err error) {
	err = s.Hold(func(server.Held) error {
		out, err = s.ReadRecords()
		return err
	})
	return out, err
}

func (s *Server) ReadRecords() (map[string]Record, error) {
	out := map[string]Record{}
	b, err := os.ReadFile(s.RecordPath())
	if errors.Is(err, fs.ErrNotExist) {
		return out, nil
	}
	if err != nil {
		return nil, err
	}
	saved, err := ParseRecords(b)
	if err != nil {
		return nil, err
	}
	for _, r := range saved.Items {
		out[r.File] = r
	}
	return out, nil
}

// recordFile is content.json. Without a modpack it is only the list of items,
// which is all it was before modpacks.
type recordFile struct {
	Pack  *PackInfo `json:"pack"`
	Items []Record  `json:"items"`
}

// PackInfo is the modpack a server was made from, and what it put there.
type PackInfo struct {
	ProjectID string       `json:"projectId,omitempty"`
	VersionID string       `json:"versionId,omitempty"`
	Source    string       `json:"source,omitempty"` // empty means Modrinth
	Name      string       `json:"name"`
	Version   string       `json:"version"`
	Files     []PackedFile `json:"files"`
}

type PackedFile struct {
	Path     string `json:"path"` // in the server's folder
	SHA512   string `json:"sha512"`
	Optional bool   `json:"optional,omitempty"`
	Override bool   `json:"override,omitempty"` // from inside the pack
}

func ParseRecords(b []byte) (recordFile, error) {
	var saved recordFile
	var err error
	if bytes.HasPrefix(bytes.TrimSpace(b), []byte("[")) {
		err = json.Unmarshal(b, &saved.Items)
	} else {
		err = json.Unmarshal(b, &saved)
	}
	if err != nil {
		return saved, fmt.Errorf("content.json is damaged: %w", err)
	}
	return saved, nil
}

// writeRecords replaces the items and keeps what is known about a modpack.
func (s *Server) writeRecords(records map[string]Record) error {
	var pack *PackInfo
	b, err := os.ReadFile(s.RecordPath())
	switch {
	case err == nil:
		saved, err := ParseRecords(b)
		if err != nil {
			return err
		}
		pack = saved.Pack
	case !errors.Is(err, fs.ErrNotExist):
		return err
	}
	return s.WritePackRecords(pack, records)
}

func (s *Server) WritePackRecords(pack *PackInfo, records map[string]Record) error {
	list := []Record{}
	for _, r := range records {
		list = append(list, r)
	}
	slices.SortFunc(list, func(a, b Record) int { return strings.Compare(a.File, b.File) })
	var out any = list
	if pack != nil {
		out = recordFile{pack, list}
	}
	b, err := json.MarshalIndent(out, "", "  ")
	if err != nil {
		return err
	}
	return system.WriteFileAtomic(s.RecordPath(), b)
}

// OnDisk reports which of the two forms of a file exist.
func OnDisk(root *os.Root, folder, file string) (on, off bool, err error) {
	for _, f := range []struct {
		name string
		has  *bool
	}{{file, &on}, {file + DisabledExt, &off}} {
		_, err := root.Lstat(folder + "/" + f.name)
		switch {
		case err == nil:
			*f.has = true
		case !errors.Is(err, fs.ErrNotExist):
			return false, false, err
		}
	}
	return on, off, nil
}

// hashes remembers each file's SHA-512 until the file changes.
var hashes = struct {
	sync.Mutex
	m map[string]hashed
}{m: map[string]hashed{}}

type hashed struct {
	size int64
	mod  time.Time
	sum  string
}

func HashFile(root *os.Root, key, name string) (string, error) {
	info, err := root.Stat(name)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", errors.New(name + " is not a file")
	}
	hashes.Lock()
	known, ok := hashes.m[key]
	hashes.Unlock()
	if ok && known.size == info.Size() && known.mod.Equal(info.ModTime()) {
		return known.sum, nil
	}
	f, err := root.Open(name)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha512.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	sum := hex.EncodeToString(h.Sum(nil))
	hashes.Lock()
	hashes.m[key] = hashed{info.Size(), info.ModTime(), sum}
	hashes.Unlock()
	return sum, nil
}

// Scan lists what is in the folder. A file that content.json doesn't describe,
// or that has changed since, was added by hand; Modrinth is asked whether it
// knows the file.
func (s *Server) Scan(ctx context.Context, c Place) ([]Installed, error) {
	root, err := s.Root()
	if err != nil {
		return nil, err
	}
	defer root.Close()
	dir, err := root.Open(c.Folder)
	if errors.Is(err, fs.ErrNotExist) {
		return []Installed{}, nil
	}
	if err != nil {
		return nil, err
	}
	entries, err := dir.ReadDir(-1)
	dir.Close()
	if err != nil {
		return nil, err
	}
	records, err := s.Records()
	if err != nil {
		return nil, err
	}

	found := map[string]Installed{}
	for _, e := range entries {
		file, off := strings.CutSuffix(e.Name(), DisabledExt)
		if e.IsDir() || !strings.HasSuffix(file, ".jar") || strings.HasPrefix(file, ".") {
			continue
		}
		if prev, ok := found[file]; ok && prev.Enabled {
			continue // both forms exist; the one Minecraft loads counts
		}
		name := c.Folder + "/" + e.Name()
		sum, err := HashFile(root, filepath.Join(s.FilesDir(), name), name)
		if err != nil && e.Type()&fs.ModeSymlink == 0 {
			continue // vanished meanwhile
		}
		r, known := records[file]
		if !known || r.SHA512 != sum {
			r = Record{File: file, Name: strings.TrimSuffix(file, ".jar"), SHA512: sum, Source: sourceByHand}
		}
		found[file] = Installed{Record: r, Enabled: !off}
	}
	s.identify(ctx, found)
	s.describeCurse(ctx, found)
	s.picture(ctx, found)

	out := []Installed{}
	for _, in := range found {
		out = append(out, in)
	}
	slices.SortFunc(out, func(a, b Installed) int {
		return cmp.Or(strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)), strings.Compare(a.File, b.File))
	})
	return out, nil
}

// identified remembers what Modrinth said about files added by hand, including
// that it did not know them.
var identified = struct {
	sync.Mutex
	m map[string]identity
}{m: map[string]identity{}}

type identity struct {
	known   bool
	version catalog.Version
	project catalog.Project
	asked   time.Time
}

// know remembers what a file just fetched from Modrinth is.
func know(mr *catalog.Modrinth, sum string, v catalog.Version, p catalog.Project) {
	identified.Lock()
	defer identified.Unlock()
	identified.m[mr.API+strings.ToLower(sum)] = identity{true, v, p, time.Now()}
}

// identify fills in what Modrinth knows about files without a project. It does
// its best: without Modrinth they are still listed.
func (s *Server) identify(ctx context.Context, found map[string]Installed) {
	mr := s.all.Installer.Modrinth
	var ask []string
	identified.Lock()
	for _, in := range found {
		if in.ProjectID != "" || in.SHA512 == "" {
			continue
		}
		if id, ok := identified.m[mr.API+in.SHA512]; !ok || !id.known && time.Since(id.asked) > time.Hour {
			ask = append(ask, in.SHA512)
		}
	}
	identified.Unlock()
	if len(ask) > 0 && mr.Answers() {
		ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		versions, err := mr.ByHash(ctx, ask)
		if err == nil {
			ids := []string{}
			for _, v := range versions {
				ids = append(ids, v.ProjectID)
			}
			projects := map[string]catalog.Project{}
			if len(ids) > 0 {
				var list []catalog.Project
				if list, err = mr.Projects(ctx, ids); err == nil {
					for _, p := range list {
						projects[p.ID] = p
					}
				}
			}
			if err == nil {
				identified.Lock()
				for _, sum := range ask {
					v, ok := versions[sum]
					p, has := projects[v.ProjectID]
					identified.m[mr.API+sum] = identity{ok && has, v, p, time.Now()}
				}
				identified.Unlock()
			}
		}
	}
	identified.Lock()
	defer identified.Unlock()
	for file, in := range found {
		if id := identified.m[mr.API+in.SHA512]; in.ProjectID == "" && id.known {
			in.SetVersion(id.version, id.project)
			found[file] = in
		}
	}
}

// pictures remembers the address of each project's picture.
var pictures = struct {
	sync.Mutex
	m map[string]string
}{m: map[string]string{}}

// picture fills in the pictures of what is from Modrinth, if it answers soon.
func (s *Server) picture(ctx context.Context, found map[string]Installed) {
	mr := s.all.Installer.Modrinth
	ofModrinth := func(in Installed) bool {
		return in.Source != catalog.SourceCurseForge && catalog.ModrinthID.MatchString(in.ProjectID)
	}
	var ask []string
	pictures.Lock()
	if mr.Answers() {
		for _, in := range found {
			if _, ok := pictures.m[mr.API+in.ProjectID]; !ok && ofModrinth(in) && !slices.Contains(ask, in.ProjectID) {
				ask = append(ask, in.ProjectID)
			}
		}
	}
	pictures.Unlock()
	if len(ask) > 0 {
		ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		list, err := mr.Projects(ctx, ask)
		pictures.Lock()
		if err == nil {
			for _, id := range ask {
				pictures.m[mr.API+id] = "" // what Modrinth leaves out has none
			}
			for _, p := range list {
				pictures.m[mr.API+p.ID] = mr.Picture(p.Icon)
			}
		}
		pictures.Unlock()
	}
	pictures.Lock()
	defer pictures.Unlock()
	for file, in := range found {
		if ofModrinth(in) {
			in.Icon = pictures.m[mr.API+in.ProjectID]
			found[file] = in
		}
	}
}

// requiredBy lists the files that are turned on and need this one.
func requiredBy(list []Installed, target Installed) []string {
	out := []string{}
	for _, in := range list {
		if in.File == target.File || !in.Enabled {
			continue
		}
		if slices.ContainsFunc(in.Requires, func(d DepRef) bool {
			// Any version of the project will do to satisfy a need.
			return d.Project != "" && d.Project == target.ProjectID || d.Version != "" && d.Version == target.VersionID
		}) {
			out = append(out, in.Name)
		}
	}
	return out
}

// Content lists the server's mods or plugins.
func (s *Server) Content(ctx context.Context) ([]ContentItem, error) {
	c, err := s.Place()
	if err != nil {
		return nil, err
	}
	list, err := s.Scan(ctx, c)
	if err != nil {
		return nil, err
	}
	out := []ContentItem{}
	for _, in := range list {
		out = append(out, ContentItem{
			File: in.File, Name: in.Name, ProjectID: in.ProjectID, VersionID: in.VersionID, Version: in.Version,
			Enabled: in.Enabled, Source: in.Source, Pack: in.Pack, Optional: in.Optional, Side: side{in.ClientSide, in.ServerSide},
			RequiredBy: requiredBy(list, in), Icon: in.Icon,
		})
	}
	return out, nil
}

// --- Planning and installing ---

// PlanItem is one file an install would add.
type PlanItem struct {
	ProjectID   string `json:"projectId"`
	VersionID   string `json:"versionId"`
	Name        string `json:"name"`
	Version     string `json:"version"`
	VersionType string `json:"versionType"`
	File        string `json:"file"`
	Size        int64  `json:"size"`
	Replaces    string `json:"replaces"`   // the file it takes the place of
	Dependency  bool   `json:"dependency"` // needed by another, not asked for
	Source      string `json:"source"`
	Blocked     bool   `json:"blocked"`       // the user has to download it and upload it here
	URL         string `json:"url,omitempty"` // where, for a blocked one
}

// Plan is what an install would do. With conflicts it can't go ahead.
type Plan struct {
	Items     []PlanItem `json:"items"`
	Conflicts []string   `json:"conflicts"`
	Warnings  []string   `json:"warnings"`
	NeedsStop bool       `json:"needsStop"` // it replaces files, and the server is not stopped

	Downloads []planned `json:"-"`
}

type planned struct {
	File    catalog.File
	Record  Record
	enabled bool
	old     string // file being replaced
	blocked bool
}

// NewestOf picks the newest release, or the newest beta when there is none.
func NewestOf(list []catalog.Version) (catalog.Version, bool) {
	for _, kind := range []string{"release", "beta"} {
		var best catalog.Version
		for _, v := range list {
			if v.Type == kind && v.Published.After(best.Published) {
				best = v
			}
		}
		if best.ID != "" {
			return best, true
		}
	}
	return catalog.Version{}, false
}

func (c Place) Fits(v catalog.Version) bool {
	return slices.Contains(v.GameVersions, c.Game) &&
		slices.ContainsFunc(v.Loaders, func(l string) bool { return slices.Contains(c.Loaders, l) })
}

func JarOf(v catalog.Version) (catalog.File, error) {
	i := slices.IndexFunc(v.Files, func(f catalog.File) bool { return f.Primary })
	if i < 0 {
		i = slices.IndexFunc(v.Files, func(f catalog.File) bool { return strings.HasSuffix(f.Filename, ".jar") })
	}
	if i < 0 {
		return catalog.File{}, apierr.Invalid("this version has no .jar file")
	}
	return v.Files[i], CleanJarName(v.Files[i].Filename)
}

// Plan works out what installing a project would add, following what it needs.
// versionID chooses the version of the project itself.
func (s *Server) Plan(ctx context.Context, from, projectID, versionID string) (Plan, error) {
	none := Plan{}
	src, err := s.all.Installer.Source(from)
	if err != nil {
		return none, err
	}
	if !src.ValidID(projectID) || versionID != "" && !src.ValidID(versionID) {
		return none, apierr.Invalid("that is not a " + src.Label() + " id")
	}
	c, err := s.Place()
	if err != nil {
		return none, err
	}
	have, err := s.Scan(ctx, c)
	if err != nil {
		return none, err
	}
	plan := Plan{Items: []PlanItem{}, Conflicts: []string{}, Warnings: []string{}}

	type want struct {
		project, version, neededBy string
	}
	queue := []want{{projectID, versionID, ""}}
	seen := map[string]bool{}
	looked := map[string]bool{} // version ids already asked about
	lookups := 0
	installedAs := func(project string) (Installed, bool) {
		i := slices.IndexFunc(have, func(in Installed) bool {
			return in.ProjectID == project && in.Enabled && catalog.SameSource(in.Source, src)
		})
		if i < 0 {
			i = slices.IndexFunc(have, func(in Installed) bool { return in.ProjectID == project && catalog.SameSource(in.Source, src) })
		}
		if i < 0 {
			return Installed{}, false
		}
		return have[i], true
	}
	for len(queue) > 0 {
		w := queue[0]
		queue = queue[1:]
		root := w.neededBy == ""

		// Nothing is asked twice, and a project's list of
		// dependencies can't make us ask without end.
		if !root {
			if w.project != "" && seen[w.project] || w.version != "" && looked[w.version] {
				continue
			}
			if lookups++; lookups > MaxLookups {
				return none, apierr.Invalid("this has too long a list of dependencies")
			}
		}
		var pinned *catalog.Version
		if w.version != "" {
			looked[w.version] = true
			v, err := src.Version(ctx, w.version)
			switch {
			case err == nil:
				if !root {
					if w.project != "" && v.ProjectID != w.project {
						return none, apierr.Invalid(w.neededBy + " names a dependency that doesn't add up on " + src.Label())
					}
					w.project = v.ProjectID
				}
				pinned = &v
			case catalog.NotThere(err) && !root && w.project != "":
				// The version was withdrawn; the newest that fits will do.
			case catalog.NotThere(err) && !root:
				plan.Conflicts = append(plan.Conflicts, w.neededBy+" needs a file that "+src.Label()+" no longer has")
				continue
			default:
				return none, err
			}
		}
		if w.project == "" || seen[w.project] {
			continue
		}
		p, err := src.Project(ctx, w.project)
		if err != nil {
			return none, err
		}
		// The version must belong to the project that was asked for, which may
		// have been named by its slug.
		if pinned != nil && pinned.ProjectID != p.ID {
			return none, apierr.Invalid("that version belongs to another project")
		}
		if seen[p.ID] {
			continue
		}
		seen[p.ID] = true
		if len(seen) > MaxPlanned {
			return none, apierr.Invalid("this needs too many other projects")
		}

		current, already := installedAs(p.ID)
		if already && root && current.Source == SourceGeyser {
			return none, apierr.Conflict(p.Title + " is looked after by the Bedrock players switch on the General tab")
		}
		if already && !root {
			if !current.Enabled {
				plan.Conflicts = append(plan.Conflicts, fmt.Sprintf("%s needs %s, which is turned off; turn it on first", w.neededBy, p.Title))
			}
			continue
		}

		// Ids differ between sources, so the same mod from the other one can
		// only be told by its name. Two copies would stop the server.
		if i := slices.IndexFunc(have, func(in Installed) bool {
			return !already && !catalog.SameSource(in.Source, src) && strings.EqualFold(in.Name, p.Title)
		}); i >= 0 {
			msg := fmt.Sprintf("%s is already here as %s", p.Title, have[i].File)
			if root {
				return none, apierr.Conflict(msg + "; remove it first")
			}
			plan.Warnings = append(plan.Warnings, fmt.Sprintf("%s needs %s. %s, so it is left as it is", w.neededBy, p.Title, msg))
			continue
		}

		var v catalog.Version
		switch {
		case pinned != nil && c.Fits(*pinned):
			v = *pinned
		case pinned != nil && root:
			return none, apierr.Invalid(fmt.Sprintf("that version of %s is not for Minecraft %s on this type of server", p.Title, c.Game))
		default:
			list, err := src.Versions(ctx, p.ID, c.Loaders, c.Game)
			if err != nil {
				return none, err
			}
			list = slices.DeleteFunc(list, func(v catalog.Version) bool { return !c.Fits(v) || v.ProjectID != p.ID })
			best, ok := NewestOf(list)
			if !ok {
				msg := fmt.Sprintf("%s has no release or beta for Minecraft %s on this type of server", p.Title, c.Game)
				if root {
					return none, apierr.Invalid(msg)
				}
				plan.Conflicts = append(plan.Conflicts, w.neededBy+" needs "+p.Title+", but "+msg)
				continue
			}
			v = best
		}
		if already && current.VersionID == v.ID {
			return none, apierr.Conflict(p.Title + " " + v.Number + " is already installed")
		}
		f, err := JarOf(v)
		if err != nil {
			return none, fmt.Errorf("%s: %w", p.Title, err)
		}
		r := Record{File: f.Filename, SHA512: strings.ToLower(f.Hashes.SHA512), Source: src.Name()}
		r.SetVersion(v, p)
		item := PlanItem{ProjectID: p.ID, VersionID: v.ID, Name: p.Title, Version: v.Number,
			VersionType: v.Type, File: f.Filename, Size: f.Size, Dependency: !root, Source: src.Name()}
		d := planned{File: f, Record: r, enabled: true}
		if src.Name() == catalog.SourceCurseForge {
			// Only what identifies the file is kept; see describeCurse.
			d.Record = Record{File: f.Filename, Name: p.Title, ProjectID: p.ID, VersionID: v.ID, Source: catalog.SourceCurseForge,
				Incompatible: r.Incompatible}
			if p.ByHand || f.URL == "" {
				d.blocked, item.Blocked, item.URL = true, true, p.Page+"/files/"+v.ID
				if strings.Contains(p.Page, "/projects/") {
					item.URL = p.Page
				}
			} else if f.Hashes.SHA1 == "" {
				return none, apierr.Invalid("CurseForge gives no SHA-1 for " + p.Title + ", so it can't be checked")
			}
		}
		if already {
			item.Replaces, d.old, d.enabled = current.File, current.File, current.Enabled
			d.Record.Pack = current.Pack
		}
		plan.Items = append(plan.Items, item)
		plan.Downloads = append(plan.Downloads, d)

		for _, dep := range v.Dependencies {
			if dep.Type != "required" {
				continue
			}
			if dep.ProjectID == "" && dep.VersionID == "" {
				plan.Warnings = append(plan.Warnings, fmt.Sprintf("%s also needs %q, which is not on %s", p.Title, dep.FileName, src.Label()))
				continue
			}
			if dep.ProjectID != "" && !src.ValidID(dep.ProjectID) ||
				dep.VersionID != "" && !src.ValidID(dep.VersionID) {
				return none, apierr.Invalid(p.Title + " names a dependency that doesn't add up on " + src.Label())
			}
			queue = append(queue, want{dep.ProjectID, dep.VersionID, p.Title})
		}
	}

	// What can't run together, whichever of the two says so.
	replaced := map[string]bool{}
	taken := map[string]string{}
	for _, d := range plan.Downloads {
		replaced[d.old] = d.old != ""
	}
	var others []Record
	for _, in := range have {
		if in.Enabled && !replaced[in.File] {
			others = append(others, in.Record)
		}
		if !replaced[in.File] {
			taken[strings.ToLower(in.File)] = in.Name
		}
	}
	for i, d := range plan.Downloads {
		lower := strings.ToLower(d.Record.File)
		if other, ok := taken[lower]; ok {
			plan.Conflicts = append(plan.Conflicts, fmt.Sprintf("%s would overwrite %s, which has the same file name %s", d.Record.Name, other, d.Record.File))
		}
		taken[lower] = d.Record.Name
		check := others
		for _, later := range plan.Downloads[i+1:] {
			check = append(slices.Clip(check), later.Record)
		}
		for _, o := range check {
			if Clash(d.Record, o) {
				plan.Conflicts = append(plan.Conflicts, fmt.Sprintf("%s and %s are incompatible", d.Record.Name, o.Name))
			}
		}
		plan.NeedsStop = plan.NeedsStop || d.old != ""
	}
	plan.NeedsStop = plan.NeedsStop && !server.Stopped(s.Look().State)
	return plan, nil
}

func Clash(a, b Record) bool {
	return slices.ContainsFunc(a.Incompatible, func(d DepRef) bool { return d.names(b) }) ||
		slices.ContainsFunc(b.Incompatible, func(d DepRef) bool { return d.names(a) })
}

// AddContent starts a job that installs a project and what it needs. shown is
// the version ids of the plan the user saw; anything else is not installed.
func (s *Server) AddContent(ctx context.Context, from, projectID, versionID string, shown []string, may ...func() error) (Plan, error) {
	gen := s.Look().Files
	plan, err := s.Plan(ctx, from, projectID, versionID)
	if err != nil {
		return plan, err
	}
	if len(plan.Conflicts) > 0 {
		return plan, apierr.Conflict(strings.Join(plan.Conflicts, "; "))
	}
	now := []string{}
	for _, item := range plan.Items {
		now = append(now, item.VersionID)
	}
	shown = slices.Clone(shown)
	slices.Sort(now)
	slices.Sort(shown)
	if !slices.Equal(now, shown) {
		return plan, apierr.Conflict("what this would add has changed; look again before adding it")
	}
	c, err := s.Place()
	if err != nil {
		return plan, err
	}
	src, err := s.all.Installer.Source(from)
	if err != nil {
		return plan, err
	}
	// Blocked files are the user's to fetch; the rest are added now.
	plan.Downloads = slices.DeleteFunc(plan.Downloads, func(d planned) bool { return d.blocked })
	if len(plan.Downloads) == 0 {
		return plan, apierr.Conflict("this has to be downloaded from " + src.Label() + " yourself and uploaded here")
	}
	replaces := slices.ContainsFunc(plan.Downloads, func(d planned) bool { return d.old != "" })
	kind := server.JobContent
	if replaces {
		kind = server.JobReplace
	}

	work := func(report func(string, int)) error {
		// Everything is fetched and checked before the folder is touched.
		stage, err := os.MkdirTemp(s.Dir, "download-*")
		if err != nil {
			return err
		}
		defer os.RemoveAll(stage)
		for i, d := range plan.Downloads {
			step := fmt.Sprintf("Downloading %s (%d of %d)", d.Record.Name, i+1, len(plan.Downloads))
			report(step, 0)
			dest := filepath.Join(stage, d.Record.File)
			err := src.Download(context.Background(), d.File, dest, func(pct int) { report(step, pct) })
			if err == nil && d.Record.SHA512 == "" {
				plan.Downloads[i].Record.SHA512, err = Sha512Of(dest)
			}
			if err != nil {
				return fmt.Errorf("could not add %s: %w", d.Record.Name, err)
			}
		}
		for i := range plan.Downloads {
			if plan.Downloads[i].Record.Source == catalog.SourceCurseForge {
				plan.Downloads[i].Record.Incompatible = nil // asked for again when needed
			}
		}
		return s.Commit(c, stage, plan.Downloads, true)
	}
	// Planning can take minutes. Asked before the server is held, as the answer
	// can wait for something that waits for the server.
	if err := auth.StillMay(may); err != nil {
		return plan, err
	}
	err = s.Hold(func(h server.Held) error {
		now := h.Look()
		if replaces && !server.Stopped(now.State) {
			return apierr.Conflict("stop the server first; this replaces files it may be using")
		}
		if now.Files != gen {
			return apierr.Conflict("the server's files were replaced meanwhile; try again")
		}
		return h.Start(server.Work{Kind: kind, Step: "Downloading from " + src.Label(), Do: work})
	})
	return plan, err
}

// trashPath is where a removed file goes.
func (s *Server) trashPath(file string) (string, error) {
	trash := filepath.Join(s.all.DataDir, "trash")
	if err := os.MkdirAll(trash, 0o700); err != nil {
		return "", err
	}
	return filepath.Join(trash, time.Now().Format("20060102-150405.000000000-")+s.ID()+"-"+file), nil
}

// Moves are renames that can be taken back.
type Moves [][2]string

func (m *Moves) Rename(from, to string) error {
	if err := os.Rename(from, to); err != nil {
		return err
	}
	*m = append(*m, [2]string{from, to})
	return nil
}

// Undo puts everything back that it can, and says what it couldn't.
func (m Moves) Undo() (failed error) {
	for _, r := range slices.Backward(m) {
		if err := os.Rename(r[1], r[0]); err != nil {
			log.Printf("could not put %s back: %v", r[0], err)
			failed = errors.Join(failed, err)
		}
	}
	return failed
}

// moveToTrash moves whichever forms of a file exist. s.mu is held.
func (s *Server) moveToTrash(root *os.Root, c Place, file string, done *Moves) error {
	on, off, err := OnDisk(root, c.Folder, file)
	if err != nil {
		return err
	}
	for name, has := range map[string]bool{file: on, file + DisabledExt: off} {
		if !has {
			continue
		}
		to, err := s.trashPath(name)
		if err != nil {
			return err
		}
		if err := done.Rename(filepath.Join(s.FilesDir(), c.Folder, name), to); err != nil {
			return err
		}
	}
	return nil
}

// Commit moves downloaded files into the folder and records them: all of them,
// or, if anything fails, none. Outside a job of its own, it keeps out of the
// way of any other.
func (s *Server) Commit(c Place, stage string, files []planned, ownJob bool) error {
	// A Minecraft left running by a panel that was killed may hold the old files.
	if slices.ContainsFunc(files, func(d planned) bool { return d.old != "" }) && server.Stopped(s.Look().State) {
		if err := s.CheckUnused(); err != nil {
			return err
		}
	}
	return s.Hold(func(h server.Held) error { return s.commitHeld(h, c, stage, files, ownJob) })
}

func (s *Server) commitHeld(h server.Held, c Place, stage string, files []planned, ownJob bool) (err error) {
	now := h.Look()
	if ownJob {
		err = now.Usable()
	} else {
		err = now.Free()
	}
	if err != nil {
		return err
	}
	// Opened under the lock, so a restore or update can't have swapped the
	// folder in between.
	root, err := s.Root()
	if err != nil {
		return err
	}
	defer root.Close()
	if err := root.MkdirAll(c.Folder, 0o755); err != nil {
		return err
	}
	records, err := s.ReadRecords()
	if err != nil {
		return err
	}
	for _, d := range files {
		if d.old != "" && !server.Stopped(now.State) {
			return apierr.Conflict("stop the server first; this replaces files it may be using")
		}
		if d.Record.File == d.old {
			continue
		}
		on, off, err := OnDisk(root, c.Folder, d.Record.File)
		if err != nil {
			return err
		}
		if on || off {
			return apierr.Conflict(d.Record.File + " appeared in the folder meanwhile")
		}
	}
	var done Moves
	defer func() {
		if err != nil {
			done.Undo()
		}
	}()
	for _, d := range files {
		if d.old != "" {
			if err := s.moveToTrash(root, c, d.old, &done); err != nil {
				return err
			}
			delete(records, d.old)
		}
		name := d.Record.File
		if !d.enabled {
			name += DisabledExt
		}
		if err := done.Rename(filepath.Join(stage, d.Record.File), filepath.Join(s.FilesDir(), c.Folder, name)); err != nil {
			return err
		}
		records[d.Record.File] = d.Record
	}
	if err := s.writeRecords(records); err != nil {
		return err
	}
	h.NeedRestart()
	return nil
}

// RemoveStaging clears what a download left behind if CraftWarden died during
// it. Only at startup, when none can be running.
func RemoveStaging(serverDir string) {
	// A modpack was being moved into place: put the old files back first, as
	// they hold the port and the accepted EULA.
	files := filepath.Join(serverDir, "files")
	if _, err := os.Stat(files); errors.Is(err, fs.ErrNotExist) {
		old, _ := filepath.Glob(filepath.Join(serverDir, "download-old-*", "files"))
		if len(old) > 0 {
			if err := os.Rename(old[0], files); err != nil {
				log.Print(err)
				return // keep them
			}
		}
	}
	left, _ := filepath.Glob(filepath.Join(serverDir, "download-*"))
	for _, dir := range left {
		if err := os.RemoveAll(dir); err != nil {
			log.Print(err)
		}
	}
}

// --- Turning off, removing and uploading ---

// change runs fn on a file while the server is stopped and has no job.
func (s *Server) change(ctx context.Context, file string, fn func(c Place, root *os.Root, list []Installed, target Installed) error) error {
	if err := CleanJarName(file); err != nil {
		return err
	}
	c, err := s.Place()
	if err != nil {
		return err
	}
	gen := s.Look().Files
	list, err := s.Scan(ctx, c)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(list, func(in Installed) bool { return in.File == file })
	if i < 0 {
		return apierr.New(404, "there is no file by that name")
	}
	return s.holdStopped(func(h server.Held) error {
		now := h.Look()
		if now.Files != gen {
			return apierr.Conflict("the server's files were replaced meanwhile; try again")
		}
		// Opened under the lock, so it is the folder that is there now.
		root, err := s.Root()
		if err != nil {
			return err
		}
		defer root.Close()
		if list[i].Source == SourceGeyser && now.Geyser {
			return apierr.Conflict(list[i].Name + " belongs to Bedrock players; turn that off on the General tab instead")
		}
		return fn(c, root, list, list[i])
	})
}

// holdStopped holds a server for a change to files that a running one may have
// open.
func (s *Server) holdStopped(fn func(h server.Held) error) error {
	// A Minecraft left running by a panel that was killed may hold them.
	if server.Stopped(s.Look().State) {
		if err := s.CheckUnused(); err != nil {
			return err
		}
	}
	defer s.all.Hub.Notify()
	return s.Hold(func(h server.Held) error {
		now := h.Look()
		if !server.Stopped(now.State) {
			return apierr.Conflict("stop the server first")
		}
		if err := now.Free(); err != nil {
			return err
		}
		return fn(h)
	})
}

func needed(by []string, name, what string) error {
	return apierr.Conflict(fmt.Sprintf("%s is needed by %s; %s it anyway?", name, strings.Join(by, ", "), what))
}

// SetEnabled turns a file on or off by renaming it. force turns off one that
// others need.
func (s *Server) SetEnabled(ctx context.Context, file string, enabled, force bool) error {
	return s.change(ctx, file, func(c Place, root *os.Root, list []Installed, target Installed) error {
		if target.Enabled == enabled {
			return nil
		}
		from, to := file, file+DisabledExt
		if enabled {
			from, to = to, from
			for _, in := range list {
				if in.Enabled && in.File != file && Clash(in.Record, target.Record) {
					return apierr.Conflict(fmt.Sprintf("%s and %s are incompatible; turn %s off first", target.Name, in.Name, in.Name))
				}
			}
		} else if by := requiredBy(list, target); len(by) > 0 && !force {
			return needed(by, target.Name, "turn off")
		}
		on, off, err := OnDisk(root, c.Folder, file)
		if err != nil {
			return err
		}
		if on && off {
			return apierr.Conflict("both " + file + " and " + file + DisabledExt + " exist; remove one by hand")
		}
		return root.Rename(c.Folder+"/"+from, c.Folder+"/"+to)
	})
}

// Remove moves a file to data/trash. force removes one that others need.
func (s *Server) Remove(ctx context.Context, file string, force bool) error {
	return s.change(ctx, file, func(c Place, root *os.Root, list []Installed, target Installed) error {
		if by := requiredBy(list, target); len(by) > 0 && !force {
			return needed(by, target.Name, "remove")
		}
		records, err := s.ReadRecords()
		if err != nil {
			return err
		}
		var done Moves
		if err := s.moveToTrash(root, c, file, &done); err != nil {
			done.Undo()
			return err
		}
		delete(records, file)
		return s.writeRecords(records)
	})
}

// Upload saves a .jar sent from the user's computer and returns its SHA-512.
func (s *Server) Upload(name string, body io.Reader) (string, error) {
	if err := CleanJarName(name); err != nil {
		return "", err
	}
	c, err := s.Place()
	if err != nil {
		return "", err
	}
	stage, err := os.MkdirTemp(s.Dir, "download-*")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(stage)
	tmp := filepath.Join(stage, name)
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha512.New()
	n, err := io.Copy(io.MultiWriter(f, h), io.LimitReader(body, MaxUpload+1))
	if err != nil {
		return "", apierr.Invalid("the upload did not arrive whole; try again")
	}
	if n > MaxUpload {
		return "", apierr.New(413, "the file is larger than 200 MB")
	}
	if err := f.Close(); err != nil {
		return "", err
	}
	z, err := zip.OpenReader(tmp)
	// Odd names inside are fine to leave: nothing is unpacked here.
	if err != nil && !errors.Is(err, zip.ErrInsecurePath) {
		return "", apierr.Invalid("that file is not a jar")
	}
	z.Close()
	sum := hex.EncodeToString(h.Sum(nil))
	defer s.all.Hub.Notify()
	return sum, s.Commit(c, stage, []planned{{
		Record:  Record{File: name, Name: strings.TrimSuffix(name, ".jar"), SHA512: sum, Source: sourceUpload},
		enabled: true,
	}}, false)
}

// --- Search and updates ---

// SearchHit is a project that fits the server.
type SearchHit struct {
	ProjectID   string `json:"projectId"`
	Slug        string `json:"slug"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Author      string `json:"author"`
	Downloads   int64  `json:"downloads"`
	Side        side   `json:"side"`
	Icon        string `json:"icon,omitempty"`
}

type SearchResult struct {
	Hits   []SearchHit `json:"hits"`
	Offset int         `json:"offset"`
	Limit  int         `json:"limit"`
	Total  int         `json:"total"`
}

func (s *Server) Search(ctx context.Context, from, query string, offset int) (SearchResult, error) {
	src, err := s.all.Installer.Source(from)
	if err != nil {
		return SearchResult{}, err
	}
	c, err := s.Place()
	if err != nil {
		return SearchResult{}, err
	}
	return s.search(ctx, src, c, query, offset)
}

func (s *Server) search(ctx context.Context, src catalog.Source, c Place, query string, offset int) (SearchResult, error) {
	out := SearchResult{Hits: []SearchHit{}}
	if len(query) > 100 || offset < 0 || offset > 10000 {
		return out, apierr.Invalid("search for something shorter")
	}
	res, err := src.Search(ctx, query, c.Loaders, c.Game, c.Folder == platform.ContentMods, offset)
	if err != nil {
		return out, err
	}
	for _, h := range res.Hits {
		out.Hits = append(out.Hits, SearchHit{h.ProjectID, h.Slug, h.Title, h.Description, h.Author, h.Downloads,
			side{h.ClientSide, h.ServerSide}, s.all.Installer.Modrinth.Picture(h.Icon)})
	}
	out.Offset, out.Limit, out.Total = res.Offset, res.Limit, res.Total
	return out, nil
}

// Update is a newer version of an installed file.
type Update struct {
	File        string `json:"file"`
	Name        string `json:"name"`
	ProjectID   string `json:"projectId"`
	VersionID   string `json:"versionId"`
	Version     string `json:"version"`
	VersionType string `json:"versionType"`
	Source      string `json:"source"`
}

// Updates asks each file's source for newer versions for this Minecraft version.
func (s *Server) Updates(ctx context.Context) ([]Update, error) {
	c, err := s.Place()
	if err != nil {
		return nil, err
	}
	list, err := s.Scan(ctx, c)
	if err != nil {
		return nil, err
	}
	out := []Update{}
	for _, in := range list {
		// Geyser and Floodgate are not updated from Modrinth.
		if in.Source == SourceGeyser {
			continue
		}
		name := catalog.SourceModrinth
		if in.Source == catalog.SourceCurseForge {
			name = catalog.SourceCurseForge
		}
		src, err := s.all.Installer.Source(name)
		if err != nil || !src.ValidID(in.ProjectID) {
			continue // not identified, or there is no key to ask with
		}
		versions, err := src.Versions(ctx, in.ProjectID, c.Loaders, c.Game)
		if catalog.NotThere(err) {
			continue // withdrawn since it was installed
		}
		if err != nil {
			return nil, err
		}
		versions = slices.DeleteFunc(versions, func(v catalog.Version) bool { return !c.Fits(v) || v.ProjectID != in.ProjectID })
		if v, ok := NewestOf(versions); ok && v.ID != in.VersionID && v.Published.After(in.Published) {
			out = append(out, Update{in.File, in.Name, in.ProjectID, v.ID, v.Number, v.Type, name})
		}
	}
	return out, nil
}
