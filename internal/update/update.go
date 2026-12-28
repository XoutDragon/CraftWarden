package update

// Working out what an update would do. Nothing here changes a server; the job
// that carries an update out is in run.go.

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"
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
	"sync"
	"time"

	"craftwarden/internal/apierr"
	"craftwarden/internal/backup"
	"craftwarden/internal/catalog"
	"craftwarden/internal/content"
	"craftwarden/internal/modpack"
	"craftwarden/internal/platform"
	"craftwarden/internal/server"
)

// Updates move servers to another version, and back if it doesn't work.
type Updates struct {
	*server.Manager
	backups *backup.Backups
	mods    *content.Mods
	packs   *modpack.Packs
	servers server.Kept[Server]

	// Tests replace these.
	TrialTimeout, trialSettle time.Duration
	updateHook                func(point string)
}

func New(m *server.Manager, backups *backup.Backups, mods *content.Mods, packs *modpack.Packs) *Updates {
	return &Updates{Manager: m, backups: backups, mods: mods, packs: packs, TrialTimeout: trialTimeout, trialSettle: trialSettle}
}

// Of is a server together with its updates.
func (m *Updates) Of(s *server.Server) *Server {
	return m.servers.Of(s, func() *Server { return &Server{Server: s, all: m} })
}

// Server is one server and what its updates keep, apart from the
// server's own state.
type Server struct {
	*server.Server
	all *Updates

	recovering sync.Mutex // one attempt at undoing an update at a time

	mu    sync.Mutex  // the server is held before it is taken, never after
	check *updatePlan // the last look at what an update would do
}

const checkLifetime = time.Hour

// What an update does with one mod or plugin.
const (
	statusReady     = "ready"     // a new version will take its place
	statusUnchanged = "unchanged" // the file it has will do
	statusMissing   = "missing"   // nothing is known to fit: it has to be turned off
	statusAdded     = "added"     // needed by the new versions, or new in the modpack
	statusRemoved   = "removed"   // the new modpack no longer has it
)

// UpdateOptions is what a server could be updated to.
type UpdateOptions struct {
	Current   string       `json:"current"`
	Minecraft []string     `json:"minecraft"` // newer than the current one, newest first
	Loader    string       `json:"loader"`    // a newer build of the loader for the current one
	Content   int          `json:"content"`   // mods, plugins or datapacks with a newer version
	Pack      *PackUpdates `json:"pack"`      // only for a server that follows a modpack
}

// PackUpdates lists the newer versions of a server's modpack.
type PackUpdates struct {
	Name     string                `json:"name"`
	Version  string                `json:"version"`
	Versions []modpack.PackVersion `json:"versions"`
}

// UpdateItem is one mod, plugin or datapack in a check. A datapack's file starts
// with "datapacks/", so it can't be taken for a mod's.
type UpdateItem struct {
	File       string   `json:"file"`
	Name       string   `json:"name"`
	Status     string   `json:"status"`
	NewVersion string   `json:"newVersion"`
	Unknown    bool     `json:"unknown"`            // not from Modrinth, so nothing is known of it
	MayKeep    bool     `json:"mayKeep"`            // it may be kept as it is, though missing or ready
	TakenOut   bool     `json:"takenOut,omitempty"` // the modpack brings it, but it was removed from this server
	Note       string   `json:"note"`
	NeededBy   []string `json:"neededBy"` // files that bring in an added one
}

// UpdateCheck is the answer to a check.
type UpdateCheck struct {
	CheckID  string       `json:"checkId"`
	Version  string       `json:"version"` // of Minecraft
	Items    []UpdateItem `json:"items"`
	Warnings []string     `json:"warnings"`

	// Blocked are files of the modpack that someone has to download from
	// CurseForge and add before the update starts.
	Blocked []modpack.BlockedFile `json:"blocked,omitempty"`

	// Set when the version was not chosen but found.
	PackVersionID string   `json:"packVersionId,omitempty"`
	Holding       []string `json:"holding,omitempty"` // why it is not a newer one
}

// updatePlan is a check as it is remembered until the update starts.
type updatePlan struct {
	id          string
	fingerprint string
	cfg         server.Config // as it was
	version     string
	build       string // the loader's; empty for the newest
	folder      string // "mods", "plugins" or ""
	items       []*updateItem
	warnings    []string

	packFile string // the new pack
	packRef  server.PackRef

	mu      sync.Mutex
	made    time.Time
	blocked []modpack.BlockedFile // see UpdateCheck; replaced, not changed
}

func (p *updatePlan) old() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return time.Since(p.made) > checkLifetime
}

// waiting is the blocked file an item needs that is not here yet.
func (p *updatePlan) waiting(it *updateItem) *modpack.BlockedFile {
	if it.blockedID == "" {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, b := range p.blocked {
		if b.FileID == it.blockedID && !b.Supplied {
			return &b
		}
	}
	return nil
}

type updateItem struct {
	UpdateItem
	current *content.Installed      // nil for an added one
	next    *content.Record         // what takes its place or is added; nil when nothing does
	remote  *catalog.File           // downloaded from src
	src     catalog.Source          // Modrinth or CurseForge
	geyser  *content.GeyserDownload // downloaded from GeyserMC
	inPack  string                  // its path among the new pack's files
	bedrock bool                    // belongs to the Bedrock players switch
	pack    *content.PackUpdate     // for a datapack, which has none of the above

	blockedID string // the id of its file, when CurseForge doesn't send that
}

// versionOrder numbers Mojang's releases, newest first.
func (s *Server) versionOrder(ctx context.Context) (map[string]int, error) {
	list, err := s.all.Installer.Versions(ctx)
	if err != nil {
		return nil, err
	}
	order := map[string]int{}
	for i, v := range list {
		order[v.ID] = i
	}
	return order, nil
}

// notOlder refuses to take a world back to an earlier Minecraft, which would
// ruin it.
func notOlder(order map[string]int, current, wanted string) error {
	have, ok := order[current]
	want, also := order[wanted]
	switch {
	case wanted == current:
		return nil
	case !ok || !also:
		return apierr.Invalid("CraftWarden can't tell whether Minecraft " + wanted + " is newer than " + current)
	case want > have:
		return apierr.Invalid("Minecraft " + wanted + " is older than " + current + ", and a world can't be taken back")
	}
	return nil
}

// buildNumbers reads the numbers in a loader version, so that two can be compared.
func buildNumbers(s string) (nums []int, beta bool) {
	s, _, beta = strings.Cut(s, "-")
	for _, part := range strings.Split(s, ".") {
		n, err := strconv.Atoi(part)
		if err != nil {
			return nil, beta
		}
		nums = append(nums, n)
	}
	return nums, beta
}

func newerBuild(a, b string) bool {
	an, abeta := buildNumbers(a)
	bn, bbeta := buildNumbers(b)
	if an == nil || bn == nil {
		return false
	}
	if c := slices.Compare(an, bn); c != 0 {
		return c > 0
	}
	return bbeta && !abeta
}

func (u *Server) last() *updatePlan {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.check
}

func (u *Server) replace(p *updatePlan) (old *updatePlan) {
	u.mu.Lock()
	defer u.mu.Unlock()
	old, u.check = u.check, p
	return old
}

// canUpdate refuses servers that have nothing to start from.
func (s *Server) canUpdate() (server.Config, error) {
	at := s.Look()
	if at.Kind == platform.KindBedrock {
		return at.Config, apierr.Conflict("Bedrock servers are updated with their own Update button")
	}
	if at.Stuck != "" {
		return at.Config, apierr.Conflict(at.Stuck)
	}
	if !at.Installed || at.State == server.StateInstalling || at.State == server.StateFailed {
		return at.Config, apierr.Conflict("finish setting up the server first")
	}
	// The next start would finish it over the top of the updated world.
	if at.Job == nil || at.Job.Kind != server.JobRestore {
		if _, err := os.Stat(filepath.Join(s.Dir, server.RestoreRecord)); !errors.Is(err, fs.ErrNotExist) {
			return at.Config, apierr.Conflict("an earlier restore is unfinished; restart CraftWarden to finish it, then update")
		}
	}
	return at.Config, nil
}

// packSource is where the modpack a server follows comes from. CurseForge can't
// be asked without a key.
func (s *Server) packSource(p *content.PackInfo) (catalog.Source, error) {
	return s.all.Installer.Source(p.Source)
}

func (s *Server) modpack() (*content.PackInfo, error) {
	b, err := os.ReadFile(s.RecordPath())
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	saved, err := content.ParseRecords(b)
	return saved.Pack, err
}

// UpdateOptions says what is newer than what the server has.
func (s *Server) UpdateOptions(ctx context.Context) (UpdateOptions, error) {
	return s.updateOptions(ctx, false)
}

// OptionsWithNetwork is UpdateOptions for a whole network, asked of one world.
func (s *Server) OptionsWithNetwork(ctx context.Context) (UpdateOptions, error) {
	return s.updateOptions(ctx, true)
}

// updateOptions leaves newer Minecraft out for a world of a network, which
// moves only with the other worlds.
func (s *Server) updateOptions(ctx context.Context, networkWide bool) (UpdateOptions, error) {
	out := UpdateOptions{Minecraft: []string{}}
	cfg, err := s.canUpdate()
	if err != nil {
		return out, err
	}
	out.Current = cfg.Version

	pack, err := s.modpack()
	if err != nil {
		return out, err
	}
	if pack != nil && pack.ProjectID != "" {
		if _, err := s.packSource(pack); err != nil {
			return out, nil // a check says that the key is missing
		}
		// A modpack moves as a whole: its own versions choose everything else.
		order, err := s.versionOrder(ctx)
		if err != nil {
			return out, err
		}
		newer, err := s.all.packs.VersionsAfter(ctx, pack.Source, pack.ProjectID, pack.VersionID)
		if err != nil {
			return out, err
		}
		updates := &PackUpdates{Name: pack.Name, Version: pack.Version, Versions: []modpack.PackVersion{}}
		for _, v := range newer {
			// Authors on CurseForge often leave out the loader. A check reads it
			// from the pack itself.
			if (slices.Contains(v.Loaders, cfg.Kind) || len(v.Loaders) == 0 && pack.Source == catalog.SourceCurseForge) &&
				slices.ContainsFunc(v.Minecraft, func(g string) bool { return notOlder(order, cfg.Version, g) == nil }) {
				updates.Versions = append(updates.Versions, v)
			}
		}
		out.Pack = updates
		return out, nil
	}

	from, err := s.all.Installer.Platform(cfg.Kind)
	if err != nil {
		return out, err
	}
	versions, err := from.Versions(ctx)
	if err != nil {
		return out, err
	}
	order, err := s.versionOrder(ctx)
	if err != nil {
		return out, err
	}
	for _, v := range versions {
		if v != cfg.Version && notOlder(order, cfg.Version, v) == nil {
			out.Minecraft = append(out.Minecraft, v)
		}
	}
	newest, err := s.all.Installer.NewestBuild(ctx, cfg.Kind, cfg.Version)
	if err != nil {
		return out, err
	}
	if newerBuild(newest, cfg.Build) {
		out.Loader = newest
	}
	if _, err := s.all.mods.Of(s.Server).Place(); err == nil {
		list, err := s.all.mods.Of(s.Server).Updates(ctx)
		if err != nil {
			return out, err
		}
		out.Content = len(list)
	}
	if cfg.Geyser {
		out.Content += s.newerGeyser(ctx, cfg.Kind)
	}
	// What is wrong with these is said by a check; the rest can be offered.
	if packs, err := s.all.mods.Of(s.Server).DatapackUpdates(ctx, cfg.Version); err == nil {
		for _, d := range packs {
			if d.Newer() {
				out.Content++
			}
		}
	}
	if !networkWide && s.Config().Link != nil {
		out.Minecraft = []string{}
	}
	return out, nil
}

// newerGeyser counts the Geyser files GeyserMC has newer builds of. Without an
// answer from it there is nothing to offer.
func (s *Server) newerGeyser(ctx context.Context, kind string) (n int) {
	records, err := s.all.mods.Of(s.Server).Records()
	if err != nil {
		return 0
	}
	for _, r := range records {
		project := content.FromGeyserMC(kind, r)
		if r.Source != content.SourceGeyser || project == "" {
			continue
		}
		if next, _, err := content.GeyserRecord(ctx, s.all.Installer, project, kind); err == nil && next.Version != r.Version {
			n++
		}
	}
	return n
}

// fingerprint changes when anything a check was based on does.
func (s *Server) fingerprint(folder string) (string, error) {
	cfg := s.Config()
	h := sha256.New()
	fmt.Fprintf(h, "%s %s %s\n", cfg.Kind, cfg.Version, cfg.Build)
	b, err := os.ReadFile(s.RecordPath())
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	h.Write(b)
	root, err := s.Root()
	if err != nil {
		return "", err
	}
	defer root.Close()
	// Without a world the panel can reach there are no datapacks to update.
	if world, err := s.all.mods.Of(s.Server).DatapackWorld(); err == nil {
		for _, in := range []string{content.DatapacksOn, content.DatapacksOff} {
			entries, err := fs.ReadDir(root.FS(), path.Join(world, in))
			if err != nil && !errors.Is(err, fs.ErrNotExist) {
				return "", err
			}
			for _, e := range entries {
				if content.OursOrPapers(e.Name()) {
					continue
				}
				info, err := e.Info()
				if err != nil {
					return "", err
				}
				fmt.Fprintf(h, "%q", path.Join(world, in, e.Name()))
				if !e.IsDir() {
					fmt.Fprintf(h, " %d %d", info.Size(), info.ModTime().UnixNano())
				}
				fmt.Fprintln(h)
			}
		}
	}
	if folder != "" {
		entries, err := fs.ReadDir(root.FS(), folder)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return "", err
		}
		for _, e := range entries {
			name, _ := strings.CutSuffix(e.Name(), content.DisabledExt)
			if e.IsDir() || !strings.HasSuffix(name, ".jar") {
				continue
			}
			info, err := e.Info()
			if err != nil {
				return "", err
			}
			fmt.Fprintf(h, "%q %d %d\n", e.Name(), info.Size(), info.ModTime().UnixNano())
		}
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// CheckUpdate works out what updating to a Minecraft version, or to a version
// of the server's modpack, would do.
func (s *Server) CheckUpdate(ctx context.Context, version, packVersionID string) (UpdateCheck, error) {
	return s.checkUpdate(ctx, version, packVersionID, false)
}

// CheckWithNetwork is CheckUpdate for a world whose whole network is updated.
func (s *Server) CheckWithNetwork(ctx context.Context, version string) (UpdateCheck, error) {
	return s.checkUpdate(ctx, version, "", true)
}

// MayChoose says whether these choices would be accepted for the last check.
func (s *Server) MayChoose(disable, keep []string) error {
	p := s.last()
	if p == nil {
		return nil
	}
	_, _, err := p.choose(disable, keep)
	return err
}

func (s *Server) checkUpdate(ctx context.Context, version, packVersionID string, networkWide bool) (UpdateCheck, error) {
	var none UpdateCheck
	cfg, err := s.canUpdate()
	if err != nil {
		return none, err
	}
	order, err := s.versionOrder(ctx)
	if err != nil {
		return none, err
	}
	raw := make([]byte, 12)
	rand.Read(raw)
	p := &updatePlan{id: hex.EncodeToString(raw), made: time.Now(), cfg: cfg, version: version, warnings: []string{}}
	c, err := s.all.mods.Of(s.Server).Place()
	if err == nil {
		p.folder = c.Folder
	} else if cfg.Kind != platform.KindVanilla {
		return none, err
	}
	if p.fingerprint, err = s.fingerprint(p.folder); err != nil {
		return none, err
	}
	info, err := s.modpack()
	if err != nil {
		return none, err
	}
	if info != nil && info.ProjectID != "" {
		if _, err := s.packSource(info); err != nil {
			return none, err
		}
	}
	kept := false
	defer func() {
		if !kept && p.packFile != "" {
			modpack.RemoveUpload(p.packFile)
		}
	}()

	var pack *modpack.Pack
	switch {
	case packVersionID != "":
		if info == nil || info.ProjectID == "" {
			return none, apierr.Invalid("this server does not follow a modpack")
		}
		src, err := s.packSource(info)
		if err != nil {
			return none, err
		}
		if !src.ValidID(packVersionID) {
			return none, apierr.Invalid("that is not a " + src.Label() + " id")
		}
		p.packRef = server.PackRef{Source: info.Source, ProjectID: info.ProjectID, VersionID: packVersionID}
		_, file, err := s.all.packs.NewUploadFile()
		if err != nil {
			return none, err
		}
		p.packFile = file
		if err := s.all.packs.DownloadPack(ctx, p.packRef, file, func(int) {}); err != nil {
			return none, fmt.Errorf("could not download the modpack: %w", err)
		}
		if pack, err = s.all.packs.OpenFrom(ctx, info.Source, file); err != nil {
			return none, err
		}
		defer pack.Close()
		if pack.Kind != cfg.Kind {
			return none, apierr.Invalid("that version of the pack uses another type of server, which an update can't change to")
		}
		p.version, p.build = pack.Minecraft, pack.Build
		p.warnings = append(p.warnings, pack.UncheckedWarnings(info.Source)...)
	case info != nil && info.ProjectID != "":
		return none, apierr.Invalid("this server follows a modpack; choose one of the pack's versions")
	}
	if !networkWide && cfg.Link != nil && p.version != cfg.Version {
		return none, apierr.Conflict("this world is in a network, whose worlds all change Minecraft version together; use Update on the network's page")
	}
	if err := notOlder(order, cfg.Version, p.version); err != nil {
		return none, err
	}
	from, err := s.all.Installer.Platform(cfg.Kind)
	if err != nil {
		return none, err
	}
	versions, err := from.Versions(ctx)
	if err != nil {
		return none, err
	}
	if !slices.Contains(versions, p.version) {
		return none, apierr.Invalid(from.Info().Name + " has no server for Minecraft " + p.version)
	}
	// An update never takes the loader back either.
	if pack == nil && p.version == cfg.Version {
		newest, err := s.all.Installer.NewestBuild(ctx, cfg.Kind, p.version)
		if err != nil {
			return none, err
		}
		if newerBuild(cfg.Build, newest) {
			p.build = cfg.Build
		}
	}

	if p.folder != "" {
		c.Game = p.version
		if err := s.checkContent(ctx, c, p, pack, info); err != nil {
			return none, err
		}
	}
	if err := s.checkDatapacks(ctx, p, info); err != nil {
		return none, err
	}

	old := s.replace(p)
	kept = true
	if old != nil && old.packFile != "" {
		modpack.RemoveUpload(old.packFile)
	}

	out := UpdateCheck{CheckID: p.id, Version: p.version, Items: []UpdateItem{}, Warnings: p.warnings, Blocked: p.blocked}
	for _, it := range p.items {
		out.Items = append(out.Items, it.UpdateItem)
	}
	return out, nil
}

// newMod is a jar the new pack puts in the mods folder.
type newMod struct {
	content.Record
	path    string
	used    bool
	blocked *modpack.BlockedFile
}

// same reports whether it is the file a server has. What a CurseForge pack lists
// is told by its id there, as the SHA-512 is only known once it is here.
func (pm *newMod) same(in content.Installed) bool {
	if pm.SHA512 == "" {
		return pm.File == in.File && in.Source == catalog.SourceCurseForge && pm.VersionID == in.VersionID
	}
	return pm.File == in.File && pm.SHA512 == in.SHA512
}

func (pm *newMod) fromCurse() bool { return pm.Source == catalog.SourceCurseForge }

// newMods lists the mods of a pack that has not been unpacked yet.
func (m *Updates) packMods(ctx context.Context, pack *modpack.Pack) ([]*newMod, error) {
	files := map[string]content.PackedFile{}
	for _, f := range pack.Downloads {
		files[f.Path] = content.PackedFile{Path: f.Path, SHA512: strings.ToLower(f.Hashes["sha512"]),
			Optional: f.Env != nil && f.Env.Server == "optional"}
	}
	room := m.packs.MaxUnpacked()
	for _, e := range pack.Overrides {
		if path.Dir(e.Path) != platform.ContentMods || content.CleanJarName(path.Base(e.Path)) != nil {
			continue
		}
		in, err := e.File.Open()
		if err != nil {
			return nil, fmt.Errorf("could not read %s: %w", e.Path, err)
		}
		h := sha512.New()
		n, err := io.Copy(h, io.LimitReader(in, room+1))
		in.Close()
		if err != nil {
			return nil, fmt.Errorf("could not read %s: %w", e.Path, err)
		}
		if room -= n; room < 0 {
			return nil, modpack.ErrUnpackedTooLarge
		}
		files[e.Path] = content.PackedFile{Path: e.Path, SHA512: hex.EncodeToString(h.Sum(nil)), Override: true}
	}
	list := []content.PackedFile{}
	for _, f := range files {
		list = append(list, f)
	}
	out := []*newMod{}
	for file, r := range m.packs.PackRecords(ctx, list) {
		out = append(out, &newMod{Record: r, path: platform.ContentMods + "/" + file})
	}
	for _, mod := range pack.CurseMods() {
		out = append(out, &newMod{Record: mod.Record, path: mod.Path, blocked: mod.Blocked})
	}
	slices.SortFunc(out, func(a, b *newMod) int { return strings.Compare(a.File, b.File) })
	return out, nil
}

// checkContent fills in what happens to every mod or plugin. c.game is the
// version being updated to.
func (s *Server) checkContent(ctx context.Context, c content.Place, p *updatePlan, pack *modpack.Pack, was *content.PackInfo) error {
	have, err := s.all.mods.Of(s.Server).Scan(ctx, c)
	if err != nil {
		return err
	}
	var fromPack []*newMod
	if pack != nil {
		if fromPack, err = s.all.packMods(ctx, pack); err != nil {
			return err
		}
	}
	var mr catalog.Source = s.all.Installer.Modrinth
	// from is where a file came from. Anything not from CurseForge was
	// identified, if at all, by Modrinth.
	from := func(recorded string) (catalog.Source, error) {
		if recorded != catalog.SourceCurseForge {
			return mr, nil
		}
		return s.all.Installer.Source(catalog.SourceCurseForge)
	}
	find := func(match func(*newMod) bool) *newMod {
		for _, pm := range fromPack {
			if !pm.used && match(pm) {
				return pm
			}
		}
		return nil
	}

	// What each project's new version needs, to follow afterwards.
	type need struct {
		dep content.DepRef
		by  string
		src catalog.Source
	}
	var needs []need
	newest := func(src catalog.Source, project string) (catalog.Version, bool, error) {
		list, err := src.Versions(ctx, project, c.Loaders, c.Game)
		if catalog.NotThere(err) {
			return catalog.Version{}, false, nil
		}
		if err != nil {
			return catalog.Version{}, false, err
		}
		list = slices.DeleteFunc(list, func(v catalog.Version) bool { return !c.Fits(v) || v.ProjectID != project })
		v, ok := content.NewestOf(list)
		return v, ok, nil
	}
	// replacement sets an item to get a version from src. It reports false for
	// one the author only allows people to download themselves.
	replacement := func(it *updateItem, src catalog.Source, v catalog.Version, title string) (bool, error) {
		f, err := content.JarOf(v)
		if err != nil {
			return false, fmt.Errorf("%s: %w", title, err)
		}
		pr, err := src.Project(ctx, v.ProjectID)
		if err != nil {
			return false, err
		}
		if src.Name() == catalog.SourceCurseForge {
			if pr.ByHand || f.URL == "" {
				return false, nil
			}
			if f.Hashes.SHA1 == "" {
				return false, apierr.Invalid("CurseForge gives no SHA-1 for " + pr.Title + ", so it can't be checked")
			}
		}
		r := content.Record{File: f.Filename, SHA512: strings.ToLower(f.Hashes.SHA512), Source: src.Name()}
		if it.current != nil {
			r.Pack, r.Optional = it.current.Pack, it.current.Optional
		}
		r.SetVersion(v, pr)
		it.next, it.remote, it.src, it.NewVersion = &r, &f, src, v.Number
		if it.Name == "" {
			it.Name, it.File = pr.Title, f.Filename
		}
		return true, nil
	}
	const byHand = "has to be downloaded from CurseForge yourself"

	// Geyser and Floodgate are the Bedrock players switch's, and come from
	// where it gets them.
	var bedrockNeeds content.GeyserNeeds
	bedrockRefused := ""
	if p.cfg.Geyser {
		bedrockNeeds, err = s.all.mods.Of(s.Server).GeyserFitsAt(ctx, p.cfg.Kind, c)
		if e, ok := errors.AsType[apierr.Error](err); ok && e.Status == 409 {
			bedrockRefused = e.Message
		} else if err != nil {
			return err
		}
	}
	bedrockFile := ""

	for _, in := range have {
		in := in
		it := &updateItem{UpdateItem: UpdateItem{File: in.File, Name: in.Name, NeededBy: []string{}}, current: &in}
		var fits bool
		var version catalog.Version
		src, serr := from(in.Source)
		known := serr == nil && src.ValidID(in.ProjectID)
		if known && in.VersionID != "" {
			v, err := src.Version(ctx, in.VersionID)
			if err != nil && !catalog.NotThere(err) {
				return err
			}
			fits, version = err == nil && c.Fits(v), v
		}

		if p.cfg.Geyser && in.Enabled && content.OwnedByGeyser(map[string]content.Record{in.File: in.Record}, in.File) {
			it.bedrock, bedrockFile = true, in.File
			project := content.FromGeyserMC(p.cfg.Kind, in.Record)
			switch {
			case bedrockRefused != "":
				it.Status, it.Note = statusMissing, bedrockRefused
			case project != "":
				next, from, err := content.GeyserRecord(ctx, s.all.Installer, project, p.cfg.Kind)
				if err != nil {
					return err
				}
				if next.Version == in.Version {
					it.Status = statusUnchanged
				} else {
					it.Status, it.next, it.geyser, it.NewVersion = statusReady, &next, &from, next.Version
				}
			default:
				v, ok, err := newest(mr, in.ProjectID)
				if err != nil {
					return err
				}
				switch {
				case ok && v.ID != in.VersionID && (!fits || v.Published.After(version.Published)):
					it.Status = statusReady
					if _, err := replacement(it, mr, v, in.Name); err != nil {
						return err
					}
					it.next.Source = content.SourceGeyser
				case fits:
					it.Status = statusUnchanged
				default:
					it.Status, it.Note = statusMissing, "no release or beta for Minecraft "+c.Game
				}
			}
			p.items = append(p.items, it)
			continue
		}

		if pack != nil {
			pm := find(func(pm *newMod) bool { return pm.File == in.File })
			if pm == nil && in.ProjectID != "" {
				pm = find(func(pm *newMod) bool {
					return (in.Source == catalog.SourceCurseForge) == pm.fromCurse() && pm.ProjectID == in.ProjectID
				})
			}
			if pm != nil {
				pm.used = true
				it.inPack = pm.path
				if pm.same(in) {
					it.Status = statusUnchanged
				} else {
					next := pm.Record
					it.Status, it.next, it.NewVersion = statusReady, &next, next.Version
					if it.NewVersion == "" {
						it.NewVersion = next.File
					}
					if pm.blocked != nil {
						// Without it the old one would have to stay, or go.
						b := *pm.blocked
						b.Required = true
						it.blockedID, p.blocked = b.FileID, append(p.blocked, b)
					}
					if !in.Pack {
						it.Note = "replaced by the modpack's own copy"
					}
				}
				p.items = append(p.items, it)
				continue
			}
			if in.Pack {
				it.Status = statusRemoved
				p.items = append(p.items, it)
				continue
			}
		}

		// Turned off files stay as they are; nothing loads them.
		if !in.Enabled {
			continue
		}
		switch {
		case serr != nil:
			it.Status, it.Unknown, it.MayKeep = statusMissing, true, true
			it.Note = "from CurseForge; add your API key to have it checked"
		case !known:
			it.Status, it.Unknown, it.MayKeep = statusMissing, true, true
			it.Note = "not from Modrinth, so CraftWarden can't tell whether it works"
			if c.Game == p.cfg.Version {
				it.Note = "not from Modrinth, so it can't be updated"
			}
		default:
			v, ok, err := newest(src, in.ProjectID)
			if err != nil {
				return err
			}
			switch {
			case ok && v.ID != in.VersionID && (!fits || v.Published.After(version.Published)):
				allowed, err := replacement(it, src, v, in.Name)
				switch {
				case err != nil:
					return err
				case allowed:
					it.Status = statusReady
					for _, d := range v.Dependencies {
						if d.Type == "required" {
							needs = append(needs, need{content.DepRef{Project: d.ProjectID, Version: d.VersionID}, it.File, src})
						}
					}
				case fits:
					it.Status, it.Note = statusUnchanged, "a newer version "+byHand
				default:
					it.Status, it.Note = statusMissing, "the version for Minecraft "+c.Game+" "+byHand
				}
			case fits || (ok && v.ID == in.VersionID):
				it.Status = statusUnchanged
			default:
				it.Status = statusMissing
				it.Note = "no release or beta for Minecraft " + c.Game
			}
		}
		p.items = append(p.items, it)
	}

	gone := takenOut(was, have)
	for _, pm := range fromPack {
		if pm.used {
			continue
		}
		next := pm.Record
		it := &updateItem{
			UpdateItem: UpdateItem{File: next.File, Name: next.Name, Status: statusAdded, NewVersion: next.Version, NeededBy: []string{}},
			next:       &next, inPack: pm.path,
		}
		if gone[projectPart(next.File)] {
			it.TakenOut, it.Note = true, "it was removed from this server before"
		}
		if pm.blocked != nil {
			it.blockedID, p.blocked = pm.blocked.FileID, append(p.blocked, *pm.blocked)
		}
		p.items = append(p.items, it)
	}

	// What the new versions need and the server does not have. Ids are only
	// comparable within one source.
	byProject := func(src catalog.Source, id string) *updateItem {
		for _, it := range p.items {
			if it.next != nil && it.next.ProjectID == id && catalog.SameSource(it.next.Source, src) ||
				it.current != nil && it.current.ProjectID == id && catalog.SameSource(it.current.Source, src) {
				return it
			}
		}
		return nil
	}
	off := func(src catalog.Source, id string) bool {
		return slices.ContainsFunc(have, func(in content.Installed) bool {
			return in.ProjectID == id && catalog.SameSource(in.Source, src) && !in.Enabled
		})
	}
	blame := func(file, why string) {
		for _, it := range p.items {
			if it.File == file && it.Status != statusAdded {
				it.Status, it.next, it.remote, it.NewVersion, it.Note = statusMissing, nil, nil, "", why
			}
		}
	}
	// A server older than what Geyser now speaks needs ViaVersion.
	if bedrockNeeds.Via && bedrockFile != "" {
		needs = append(needs, need{content.DepRef{Project: content.ViaProject}, bedrockFile, mr})
	}
	for i := 0; i < len(needs); i++ {
		if len(p.items) > len(have)+len(fromPack)+content.MaxPlanned || i > content.MaxLookups {
			return apierr.Invalid("the new versions need too many other projects")
		}
		n := needs[i]
		project, pinned := n.dep.Project, (*catalog.Version)(nil)
		if n.dep.Version != "" && n.src.ValidID(n.dep.Version) {
			v, err := n.src.Version(ctx, n.dep.Version)
			switch {
			case err == nil:
				project = v.ProjectID
				if c.Fits(v) {
					pinned = &v
				}
			case !catalog.NotThere(err):
				return err
			}
		}
		if project == "" || !n.src.ValidID(project) {
			p.warnings = append(p.warnings, n.by+" needs something that is not on "+n.src.Label())
			continue
		}
		if it := byProject(n.src, project); it != nil {
			if it.Status == statusAdded && !slices.Contains(it.NeededBy, n.by) {
				it.NeededBy = append(it.NeededBy, n.by)
			}
			continue
		}
		if off(n.src, project) {
			p.warnings = append(p.warnings, n.by+" needs a file that is turned off")
			continue
		}
		var v catalog.Version
		ok := pinned != nil
		if ok {
			v = *pinned
		} else {
			var err error
			if v, ok, err = newest(n.src, project); err != nil {
				return err
			}
		}
		if !ok {
			blame(n.by, "it needs something that has no version for Minecraft "+c.Game)
			continue
		}
		// The same mod from the other source can only be told by its name, and
		// two copies would stop the server.
		pr, err := n.src.Project(ctx, v.ProjectID)
		if err != nil {
			return err
		}
		if i := slices.IndexFunc(have, func(in content.Installed) bool {
			return !catalog.SameSource(in.Source, n.src) && strings.EqualFold(in.Name, pr.Title)
		}); i >= 0 {
			p.warnings = append(p.warnings, fmt.Sprintf("%s needs %s, which is already here as %s", n.by, pr.Title, have[i].File))
			continue
		}
		it := &updateItem{UpdateItem: UpdateItem{Status: statusAdded, NeededBy: []string{n.by}}}
		allowed, err := replacement(it, n.src, v, project)
		if err != nil {
			return err
		}
		if !allowed {
			blame(n.by, "it needs "+pr.Title+", which "+byHand)
			continue
		}
		p.items = append(p.items, it)
		for _, d := range v.Dependencies {
			if d.Type == "required" {
				needs = append(needs, need{content.DepRef{Project: d.ProjectID, Version: d.VersionID}, it.File, n.src})
			}
		}
	}
	return nil
}

// updateChoice is one item of a plan with what the user chose for it.
type updateChoice struct {
	*updateItem
	on bool // Minecraft will load it
}

func (c updateChoice) record() content.Record {
	if c.next != nil {
		return *c.next
	}
	return c.current.Record
}

// choose applies the user's choices to a plan and refuses ones that leave a
// server that can't work. Added files nothing needs any more are left out.
func (p *updatePlan) choose(disable, keep []string) (out []updateChoice, bedrockOff bool, err error) {
	known := map[string]bool{}
	for _, it := range p.items {
		known[it.File] = true
	}
	for _, f := range slices.Concat(disable, keep) {
		if !known[f] {
			return nil, false, apierr.Invalid("the check has no file called " + f)
		}
	}
	// Turning off any part of Bedrock players turns the switch off.
	for _, it := range p.items {
		bedrockOff = bedrockOff || it.bedrock && slices.Contains(disable, it.File)
	}
	var missing []string
	for _, it := range p.items {
		if b := p.waiting(it); b != nil && b.Required {
			missing = append(missing, b.FileName)
		}
	}
	if len(missing) > 0 {
		return nil, false, apierr.Conflict("add these files first, from CurseForge: " + strings.Join(missing, ", "))
	}
	onFiles := map[string]bool{}
	var added []*updateItem
	for _, it := range p.items {
		if p.waiting(it) != nil {
			continue // the pack can do without it
		}
		turnOff := slices.Contains(disable, it.File)
		if it.Status == statusMissing && !turnOff && !(it.MayKeep && slices.Contains(keep, it.File)) {
			return nil, false, apierr.Invalid("choose what to do with " + it.Name + ": turn it off, or cancel the update")
		}
		if it.pack != nil {
			if turnOff && it.pack.Both {
				return nil, false, apierr.Conflict(it.pack.Name + " is both on and off; remove one of the two first")
			}
			if it.Status == statusReady && !turnOff && slices.Contains(keep, it.File) {
				same := *it
				same.Status = statusUnchanged
				it = &same
			}
			out = append(out, updateChoice{it, !turnOff})
			continue
		}
		if it.Status == statusAdded && len(it.NeededBy) > 0 {
			added = append(added, it)
			continue
		}
		if it.bedrock && bedrockOff {
			gone := *it
			gone.Status, gone.next, gone.remote, gone.geyser = statusRemoved, nil, nil, nil
			it, turnOff = &gone, true
		}
		on := !turnOff && it.Status != statusRemoved && (it.current == nil || it.current.Enabled)
		out = append(out, updateChoice{it, on})
		onFiles[it.File] = on
	}
	// One added file can bring in another.
	for again := true; again; {
		again = false
		for i, it := range added {
			if it != nil && slices.ContainsFunc(it.NeededBy, func(f string) bool { return onFiles[f] }) {
				on := !slices.Contains(disable, it.File)
				out = append(out, updateChoice{it, on})
				onFiles[it.File], added[i], again = on, nil, true
			}
		}
	}

	var on []content.Record
	names := map[string]string{}
	for _, c := range out {
		if c.Status == statusRemoved || c.pack != nil {
			continue
		}
		r := c.record()
		lower := strings.ToLower(r.File)
		if other, taken := names[lower]; taken {
			return nil, false, apierr.Conflict(fmt.Sprintf("%s and %s would both be called %s; remove one of them first", other, r.Name, r.File))
		}
		names[lower] = r.Name
		if c.on {
			on = append(on, r)
		}
	}
	for i, r := range on {
		for _, o := range on[i+1:] {
			if content.Clash(r, o) {
				return nil, false, apierr.Conflict(fmt.Sprintf("%s and %s are incompatible; turn one of them off", r.Name, o.Name))
			}
			if r.ProjectID != "" && r.ProjectID == o.ProjectID {
				return nil, false, apierr.Conflict(fmt.Sprintf("%s is there twice; turn one copy off", r.Name))
			}
		}
		for _, d := range r.Requires {
			satisfies := func(o content.Record) bool {
				return d.Project != "" && d.Project == o.ProjectID || d.Version != "" && d.Version == o.VersionID
			}
			if slices.ContainsFunc(on, satisfies) {
				continue
			}
			// Only what this update turns off or takes away is refused; a need
			// that was unmet before is the server's own business.
			for _, c := range out {
				was := c.current
				if !c.on && !c.bedrock && was != nil && was.Enabled && (satisfies(was.Record) || satisfies(c.record())) {
					return nil, false, apierr.Conflict(fmt.Sprintf("%s needs %s; turn %s off too, or cancel", r.Name, was.Name, r.Name))
				}
			}
		}
	}
	return out, bedrockOff, nil
}

// PendingUpdate says what the check with this id would update to, and the
// files it lists.
func (s *Server) PendingUpdate(checkID string) (to string, files []string) {
	p := s.last()
	if p == nil || p.id != checkID {
		return "", nil
	}
	to = strings.TrimSpace("Minecraft " + p.version + " " + p.build)
	if p.packRef.VersionID != "" {
		to += ", pack version " + p.packRef.VersionID
	}
	for _, item := range p.items {
		files = append(files, item.File)
	}
	return to, files
}
