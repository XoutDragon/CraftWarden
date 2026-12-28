package modpack

// CurseForge modpacks: a zip holding manifest.json, which names files by their
// CurseForge ids, and a folder of files to copy over the server. An author may
// also publish a server pack, a zip of the server's files ready to use.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"craftwarden/internal/apierr"
	"craftwarden/internal/catalog"
	"craftwarden/internal/content"
	"craftwarden/internal/platform"
	"craftwarden/internal/server"
)

const (
	curseManifestName = "manifest.json"
	serverPackExt     = ".server" // the server pack, beside the pack
	suppliedExt       = ".files"  // what the user uploaded, beside an upload
	suppliedDir       = "pack-files"
	packFileRoute     = "POST /api/modpacks/{uploadId}/files"
)

type curseManifest struct {
	Minecraft struct {
		Version string `json:"version"`
		Loaders []struct {
			ID      string `json:"id"`
			Primary bool   `json:"primary"`
		} `json:"modLoaders"`
	} `json:"minecraft"`
	Type      string     `json:"manifestType"`
	Format    int        `json:"manifestVersion"`
	Name      string     `json:"name"`
	Version   string     `json:"version"`
	Files     []curseRef `json:"files"`
	Overrides string     `json:"overrides"`
}

type curseRef struct {
	Project  int64 `json:"projectID"`
	File     int64 `json:"fileID"`
	Required bool  `json:"required"`
}

// curseFile is one of a pack's files, as CurseForge describes it now.
type curseFile struct {
	path     string
	name     string // of the project
	page     string // where the user can download it
	info     catalog.CurseFile
	required bool
	blocked  bool
}

// BlockedFile is a file the user has to download and upload.
type BlockedFile struct {
	ProjectID string `json:"projectId"`
	FileID    string `json:"fileId"`
	Name      string `json:"name"`
	FileName  string `json:"fileName"`
	URL       string `json:"url"`
	Required  bool   `json:"required"`
	Supplied  bool   `json:"supplied"`
	sha1      string
}

func blockedIn(p *Pack) []BlockedFile {
	out := []BlockedFile{}
	for _, f := range p.curse {
		if f.blocked {
			out = append(out, f.waiting())
		}
	}
	return out
}

func (up *PackUpload) missing() []string {
	var out []string
	for _, b := range up.Blocked {
		if b.Required && !b.Supplied {
			out = append(out, b.FileName)
		}
	}
	return out
}

// RemoveUpload deletes a pack that arrived, with what came beside it.
func RemoveUpload(file string) {
	os.Remove(file)
	os.Remove(file + serverPackExt)
	os.RemoveAll(file + suppliedExt)
}

// RemovePackFiles clears what a server was set up from, once it is.
func RemovePackFiles(dir string) {
	os.Remove(filepath.Join(dir, packName))
	os.Remove(filepath.Join(dir, packName+serverPackExt))
	os.RemoveAll(filepath.Join(dir, suppliedDir))
}

// OpenFrom opens a pack that was downloaded from a source.
func (m *Packs) OpenFrom(ctx context.Context, source, file string) (*Pack, error) {
	if source == catalog.SourceCurseForge {
		return m.openCursePack(ctx, file)
	}
	return m.OpenMrpack(file)
}

// CurseMod is a mod a CurseForge pack lists.
type CurseMod struct {
	content.Record // without a SHA-512, which CurseForge doesn't give
	Path           string
	Blocked        *BlockedFile // nil when CurseForge sends it
}

// CurseMods are the mods the pack has from CurseForge. One the pack also brings
// itself is not among them, as the pack's own copy is what is used.
func (p *Pack) CurseMods() []CurseMod {
	var out []CurseMod
	for _, f := range p.curse {
		name, ok := strings.CutPrefix(f.path, platform.ContentMods+"/")
		if !ok || slices.ContainsFunc(p.Overrides, func(e packEntry) bool { return e.Path == f.path }) {
			continue
		}
		mod := CurseMod{Record: f.record(name), Path: f.path}
		if f.blocked {
			b := f.waiting()
			mod.Blocked = &b
		}
		out = append(out, mod)
	}
	return out
}

// record is all that may be kept of a file from CurseForge.
func (f curseFile) record(name string) content.Record {
	return content.Record{File: name, Name: f.name, ProjectID: catalog.CurseID(f.info.ModID), VersionID: catalog.CurseID(f.info.ID),
		Source: catalog.SourceCurseForge, Pack: true, Optional: !f.required}
}

func (f curseFile) waiting() BlockedFile {
	return BlockedFile{ProjectID: catalog.CurseID(f.info.ModID), FileID: catalog.CurseID(f.info.ID), Name: f.name,
		FileName: f.info.FileName, URL: f.page, Required: f.required, sha1: f.info.SHA1()}
}

// openAnyPack opens a pack of either format. A CurseForge one is looked up, so
// it needs the key.
func (m *Packs) openAnyPack(ctx context.Context, file string) (*Pack, error) {
	f, z, err := OpenZip(file, m.packLimits)
	if err != nil {
		return nil, err
	}
	has := func(name string) bool {
		for _, e := range z.File {
			if e.Name == name {
				return true
			}
		}
		return false
	}
	curse := !has(mrpackIndexName) && has(curseManifestName)
	f.Close()
	if curse {
		return m.openCursePack(ctx, file)
	}
	return m.OpenMrpack(file)
}

// dependencies reads which server a CurseForge pack needs.
func (p *Pack) curseDependencies(man curseManifest) error {
	p.Kind, p.Minecraft = platform.KindVanilla, man.Minecraft.Version
	if !MinecraftVersionRE.MatchString(p.Minecraft) {
		return notAPack("it doesn't name a Minecraft release")
	}
	loaders := man.Minecraft.Loaders
	if len(loaders) == 0 {
		return nil
	}
	i := max(slices.IndexFunc(loaders, func(l struct {
		ID      string `json:"id"`
		Primary bool   `json:"primary"`
	}) bool {
		return l.Primary
	}), 0)
	name, build, _ := strings.Cut(loaders[i].ID, "-")
	switch name {
	case "forge":
		p.Kind = platform.KindForge
	case "neoforge":
		p.Kind = platform.KindNeoForge
	case "fabric":
		p.Kind = platform.KindFabric
	default:
		return apierr.Invalid(fmt.Sprintf("the pack needs %q, which CraftWarden can't set up", apierr.Shorten(loaders[i].ID, 60)))
	}
	if !loaderVersionRE.MatchString(build) {
		return notAPack("its " + name + " version is not one")
	}
	p.Build = build
	return nil
}

func (m *Packs) openCursePack(ctx context.Context, file string) (_ *Pack, err error) {
	cf := m.Installer.Curse
	if !cf.KeySet() {
		return nil, apierr.Conflict("this is a CurseForge pack; add your CurseForge API key first")
	}
	f, z, err := OpenZip(file, m.packLimits)
	if err != nil {
		return nil, err
	}
	p := &Pack{file: f, zip: z, supplied: file + suppliedExt}
	defer func() {
		if err != nil {
			p.Close()
		}
	}()
	entries, err := zipFiles(z)
	if err != nil {
		return nil, err
	}
	index, err := onlyOne(entries, curseManifestName)
	if err != nil {
		return nil, err
	}
	if index == nil { // such as a folder by that name
		return nil, notAPack("it has no " + curseManifestName)
	}
	var man curseManifest
	r, err := index.Open()
	if err != nil {
		return nil, notAPack(curseManifestName + " can't be read")
	}
	b, err := io.ReadAll(io.LimitReader(r, m.packLimits.index+1))
	r.Close()
	if err != nil || int64(len(b)) > m.packLimits.index || json.Unmarshal(b, &man) != nil {
		return nil, notAPack(curseManifestName + " is damaged or too large")
	}
	if man.Type != "minecraftModpack" || man.Format != 1 {
		return nil, notAPack("it is in a format CraftWarden doesn't know")
	}
	p.Name, p.VersionID = apierr.Shorten(man.Name, 100), apierr.Shorten(man.Version, 100)
	if err := p.curseDependencies(man); err != nil {
		return nil, err
	}

	server := file + serverPackExt
	if _, err := os.Stat(server); err == nil {
		// The author's server pack already holds what a server needs.
		if err := p.useServerPack(server, m.packLimits); err != nil {
			return nil, err
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	} else {
		folder := man.Overrides
		if folder == "" {
			folder = "overrides"
		}
		if CleanPath(folder) != nil || strings.Contains(folder, "/") {
			return nil, notAPack("it names an overrides folder CraftWarden won't use")
		}
		if p.Overrides, err = overridesFrom(entries, folder); err != nil {
			return nil, err
		}
		if len(z.File)+len(man.Files) > m.packLimits.Files {
			return nil, apierr.Invalid("the pack has too many files")
		}
		if p.curse, err = curseResolve(ctx, cf, man.Files, m.packLimits); err != nil {
			return nil, err
		}
	}
	for _, e := range p.Overrides {
		if isJar(e.Path) {
			p.Unchecked = append(p.Unchecked, e.Path)
		}
	}
	slices.Sort(p.Unchecked)
	return p, nil
}

// useServerPack takes the files to copy from a server pack, which may have
// them all in one folder of its own.
func (p *Pack) useServerPack(file string, limits Limits) error {
	f, z, err := OpenZip(file, limits)
	if err != nil {
		return err
	}
	p.serverZip = f
	if len(z.File) > limits.Files {
		return apierr.Invalid("the pack has too many files")
	}
	entries, err := zipFiles(z)
	if err != nil {
		return err
	}
	if len(entries) > 0 {
		top, _, below := strings.Cut(entries[0].Path, "/")
		// Folders a server has itself are never a wrapper.
		wrapper := below && !slices.Contains([]string{"mods", "config", "defaultconfigs", "kubejs", "libraries"}, strings.ToLower(top)) &&
			!slices.ContainsFunc(entries, func(e packEntry) bool { return !strings.HasPrefix(e.Path, top+"/") })
		if wrapper {
			for i := range entries {
				entries[i].Path = strings.TrimPrefix(entries[i].Path, top+"/")
			}
		}
	}
	p.Overrides, err = overridesFrom(entries, "")
	return err
}

// curseResolve asks CurseForge about a pack's files and leaves out what a server
// has no use for, such as resource packs.
func curseResolve(ctx context.Context, c *catalog.CurseForge, refs []curseRef, limits Limits) ([]curseFile, error) {
	var fileIDs, modIDs []int64
	for _, r := range refs {
		if r.Project <= 0 || r.File <= 0 {
			return nil, notAPack("it lists a file without a project or file id")
		}
		fileIDs, modIDs = append(fileIDs, r.File), append(modIDs, r.Project)
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	files, err := c.FileInfo(ctx, fileIDs)
	if err != nil {
		return nil, err
	}
	slices.Sort(modIDs)
	mods, err := c.Mods(ctx, slices.Compact(modIDs))
	if err != nil {
		return nil, err
	}
	var out []curseFile
	seen := map[string]bool{}
	var listed int64
	for _, r := range refs {
		f, haveFile := files[r.File]
		mod, haveMod := mods[r.Project]
		if !haveFile || !haveMod || f.ModID != r.Project {
			if !r.Required {
				continue
			}
			return nil, apierr.Invalid(fmt.Sprintf("the pack needs a file CurseForge no longer has (project %d, file %d)", r.Project, r.File))
		}
		// Only mods and plugins run on a server.
		var folder string
		switch mod.ClassID {
		case catalog.CurseMods:
			folder = platform.ContentMods
		case catalog.CurseBukkit:
			folder = "plugins"
		}
		if folder == "" || f.ClientOnly() {
			continue
		}
		if err := content.CleanJarName(f.FileName); err != nil {
			return nil, err
		}
		cf := curseFile{path: path.Join(folder, f.FileName), name: apierr.Shorten(mod.Name, 100), page: mod.FilePage(f.ID),
			info: f, required: r.Required, blocked: mod.ByHand() || f.URL == ""}
		if seen[strings.ToLower(cf.path)] {
			return nil, notAPack("it has two files called " + f.FileName)
		}
		seen[strings.ToLower(cf.path)] = true
		if f.SHA1() == "" {
			return nil, apierr.Invalid("CurseForge gives no SHA-1 for " + f.FileName + ", so it can't be checked")
		}
		if f.FileLength < 0 || f.FileLength > limits.unpacked {
			return nil, notAPack("it has an impossible size for " + f.FileName)
		}
		if listed += f.FileLength; listed > limits.unpacked {
			return nil, ErrUnpackedTooLarge
		}
		out = append(out, cf)
	}
	return out, nil
}

func (p *Pack) suppliedFile(f curseFile) string { return filepath.Join(p.supplied, f.info.SHA1()) }

func (p *Pack) hasSupplied(f curseFile) bool {
	_, err := os.Stat(p.suppliedFile(f))
	return err == nil
}

// copyChecked copies a file of the pack's that is on this computer already, if
// it is still that file.
func copyChecked(from, dest string, f curseFile) error {
	in, err := os.Open(from)
	if err != nil {
		return err
	}
	defer in.Close()
	sum, err := catalog.Receive(dest, in, content.MaxUpload)
	if err == nil && sum != f.info.SHA1() {
		err = errors.New("the uploaded file was damaged")
	}
	if err != nil {
		os.Remove(dest)
	}
	return err
}

// fetchCurseFile puts one of the pack's files in stage: the user's upload of
// it if there is one, and otherwise CurseForge's download. room is what the
// pack may still write, for a file CurseForge gives no size for.
func (s *serverPacks) fetchCurseFile(ctx context.Context, pack *Pack, stage string, f curseFile, room int64) error {
	root, err := os.OpenRoot(stage)
	if err != nil {
		return err
	}
	defer root.Close()
	// The path is from CurseForge, so it is checked against the folder before
	// the download writes to it.
	if _, err := root.Lstat(f.path); !errors.Is(err, fs.ErrNotExist) {
		return errors.New("something is already in its place")
	}
	dest := filepath.Join(stage, filepath.FromSlash(f.path))
	if pack.hasSupplied(f) {
		return copyChecked(pack.suppliedFile(f), dest, f)
	}
	if at := pack.Installed[catalog.CurseID(f.info.ID)]; at != "" && copyChecked(at, dest, f) == nil {
		return nil
	}
	if f.blocked {
		return errors.New("its author does not allow downloads outside CurseForge; delete this server and import the pack again, uploading the file")
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Minute)
	defer cancel()
	file := f.info.File()
	unknown := file.Size <= 0
	if unknown {
		file.Size = max(room, 1)
	}
	err = s.all.Installer.Curse.Download(ctx, file, dest, func(int) {})
	if unknown && room < catalog.MaxContentFile && errors.Is(err, catalog.ErrFarLarger) {
		return ErrUnpackedTooLarge
	}
	return err
}

// curseRecords notes in content.json which of the pack's mods are
// CurseForge's, keeping only what identifies each file. fetched is the SHA-512
// of what CurseForge's file held, by path: a file the pack has since put
// something else over is not CurseForge's.
func curseRecords(records map[string]content.Record, files []curseFile, fetched map[string]string) {
	for _, f := range files {
		name, ok := strings.CutPrefix(f.path, platform.ContentMods+"/")
		r, listed := records[name]
		if !ok || !listed || r.SHA512 != fetched[f.path] {
			continue
		}
		sum := r.SHA512
		r = f.record(name)
		r.SHA512 = sum
		records[name] = r
	}
}

// Supplied is a file a user downloaded by hand, before it is known to be wanted.
type Supplied struct{ file, sha1 string }

// Receive saves such a file.
func (m *Packs) Receive(body io.Reader) (*Supplied, error) {
	tmp, err := os.CreateTemp(m.UploadsDir(), "supply-*")
	if err != nil {
		return nil, err
	}
	name := tmp.Name()
	tmp.Close()
	os.Remove(name)
	sum, err := catalog.Receive(name, body, content.MaxUpload)
	if err != nil {
		os.Remove(name)
		return nil, err
	}
	return &Supplied{name, sum}, nil
}

// Drop deletes the file, unless it was put beside a pack.
func (s *Supplied) Drop() { os.Remove(s.file) }

// PutBeside keeps the file for a pack if it is one of those it waits for, by
// SHA-1, and is the list with that noted.
func (s *Supplied) PutBeside(pack string, waiting []BlockedFile) ([]BlockedFile, error) {
	matches := func(b BlockedFile) bool { return b.sha1 == s.sha1 }
	if !slices.ContainsFunc(waiting, matches) {
		return nil, apierr.Invalid("that is not one of the files the pack is waiting for")
	}
	dir := pack + suppliedExt
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	if err := os.Rename(s.file, filepath.Join(dir, s.sha1)); err != nil {
		return nil, err
	}
	// Answers already given out share the list, so it is replaced, not changed.
	waiting = slices.Clone(waiting)
	// Two of the pack's files can be the same, and one upload is both.
	for i, b := range waiting {
		if matches(b) {
			waiting[i].Supplied = true
		}
	}
	return waiting, nil
}

// SupplyFile takes a file the user downloaded from CurseForge for a pack that
// is waiting. It is matched by its SHA-1.
func (m *Packs) SupplyFile(uploadID string, body io.Reader) (PackUpload, error) {
	var none PackUpload
	u := &m.uploads
	u.mu.Lock()
	up := u.m[uploadID]
	u.mu.Unlock()
	gone := apierr.New(404, "that uploaded pack is gone; upload it again")
	if up == nil {
		return none, gone
	}
	got, err := m.Receive(body)
	if err != nil {
		return none, err
	}
	defer got.Drop()

	u.mu.Lock()
	defer u.mu.Unlock()
	if u.m[uploadID] != up {
		return none, gone
	}
	blocked, err := got.PutBeside(up.path, up.Blocked)
	if err != nil {
		return none, err
	}
	up.Blocked = blocked
	// Fetching files by hand takes a while; start the hour over.
	up.added = time.Now()
	up.timer.Reset(m.UploadLifetime)
	return *up, nil
}

// --- Finding packs ---

// downloadCursePack saves a pack from CurseForge, and its server pack beside
// it when the author offers one.
func (m *Packs) downloadCursePack(ctx context.Context, ref server.PackRef, dest string, progress func(int)) error {
	cf := m.Installer.Curse
	f, err := cf.OneFile(ctx, ref.VersionID)
	if err != nil {
		return err
	}
	if catalog.CurseID(f.ModID) != ref.ProjectID {
		return apierr.Invalid("that version belongs to another project")
	}
	mod, err := cf.Mod(ctx, ref.ProjectID)
	if err != nil {
		return err
	}
	if mod.ClassID != catalog.CurseModpacks {
		return apierr.Invalid("that project is not a modpack")
	}
	if mod.ByHand() || f.URL == "" {
		return apierr.Conflict("its author does not allow downloads outside CurseForge; download it from " +
			mod.FilePage(f.ID) + " and upload it here")
	}
	if f.FileLength > m.packLimits.Packed {
		return apierr.Invalid("the pack is larger than 500 MB")
	}
	if f.ServerPackID > 0 {
		server, err := cf.OneFile(ctx, catalog.CurseID(f.ServerPackID))
		switch {
		case catalog.NotThere(err):
		case err != nil:
			return err
		// One that may not be fetched, or is too large, is done without: the
		// pack's own list of files still works.
		case server.ModID == f.ModID && server.URL != "" && server.FileLength <= m.packLimits.Packed:
			if err := cf.Download(ctx, server.File(), dest+serverPackExt, func(int) {}); err != nil {
				return err
			}
		}
	}
	return cf.Download(ctx, f.File(), dest, progress)
}

func cursePacks(ctx context.Context, c *catalog.CurseForge, query string, offset int) (PackSearch, error) {
	out := PackSearch{Hits: []PackHit{}, Offset: offset, Limit: 20}
	if len(query) > 100 {
		return out, apierr.Invalid("search for something shorter")
	}
	list, total, err := c.SearchClass(ctx, catalog.CurseModpacks, query, "", 0, offset)
	out.Total = total
	for _, m := range list {
		out.Hits = append(out.Hits, PackHit{catalog.CurseID(m.ID), m.Slug, m.Name, m.Summary, catalog.Author(m), m.Downloads})
	}
	return out, err
}

func cursePackVersions(ctx context.Context, c *catalog.CurseForge, project string) ([]PackVersion, error) {
	files, err := c.ProjectFiles(ctx, project, "", 0)
	if err != nil {
		return nil, err
	}
	slices.SortStableFunc(files, func(a, b catalog.CurseFile) int { return b.FileDate.Compare(a.FileDate) })
	out := []PackVersion{}
	for _, f := range files {
		if f.ServerPack {
			continue
		}
		v := f.Version()
		var game, loaders []string
		for _, g := range f.GameVersions {
			if MinecraftVersionRE.MatchString(g) {
				game = append(game, g)
			}
		}
		for _, l := range v.Loaders {
			if l != "bukkit" {
				loaders = append(loaders, l)
			}
		}
		slices.SortFunc(game, platform.CompareVersions)
		out = append(out, PackVersion{strconv.FormatInt(f.ID, 10), v.Number, v.Type, game, loaders, f.FileDate})
	}
	return out, nil
}
