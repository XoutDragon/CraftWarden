package content

// Datapacks from Modrinth. A downloaded pack passes the same checks as an
// uploaded one before it is put in the world.

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"craftwarden/internal/apierr"
	"craftwarden/internal/catalog"
	"craftwarden/internal/server"
)

const (
	DatapackLoader = "datapack"
	worldgen       = "worldgen" // the category of those that change how the world is made
)

// packPlace is what a server's world takes. A project can also be a mod or a
// plugin; Modrinth lists its datapack as a loader of that name.
func (s *Server) packPlace() (Place, error) {
	if _, err := s.DatapackWorld(); err != nil {
		return Place{}, err
	}
	return Place{Loaders: []string{DatapackLoader}, Game: s.Look().Version}, nil
}

// SearchDatapacks lists projects with a datapack for the server's Minecraft
// version.
func (s *Server) SearchDatapacks(ctx context.Context, query string, offset int) (SearchResult, error) {
	c, err := s.packPlace()
	if err != nil {
		return SearchResult{}, err
	}
	return s.search(ctx, s.all.Installer.Modrinth, c, query, offset)
}

// DatapackPlan is the file that adding a project would bring.
type DatapackPlan struct {
	ProjectID   string   `json:"projectId"`
	VersionID   string   `json:"versionId"`
	Name        string   `json:"name"`
	Version     string   `json:"version"`
	VersionType string   `json:"versionType"`
	File        string   `json:"file"`
	Size        int64    `json:"size"`
	Warnings    []string `json:"warnings"`

	download catalog.File
	version  catalog.Version
	project  catalog.Project
}

// packFile picks a version's datapack. A version can hold a mod's .jar and
// resource packs too.
func packFile(v catalog.Version) (catalog.File, bool) {
	isPack := func(f catalog.File) bool { return f.Kind == "" && strings.HasSuffix(f.Filename, ".zip") }
	i := slices.IndexFunc(v.Files, func(f catalog.File) bool { return f.Primary && isPack(f) })
	if i < 0 {
		i = slices.IndexFunc(v.Files, isPack)
	}
	if i < 0 {
		return catalog.File{}, false
	}
	return v.Files[i], true
}

// notAmong refuses a project that is already in the world: two versions of one
// pack would fight, also under different names.
func notAmong(have []Datapack, p catalog.Project) error {
	if i := slices.IndexFunc(have, func(d Datapack) bool { return d.ProjectID == p.ID }); i >= 0 {
		return apierr.Conflict(p.Title + " is already in this world as " + have[i].Name + "; remove it first")
	}
	return nil
}

// PlanDatapack works out what adding a project would bring: the version asked
// for, or the newest that fits. It changes nothing.
func (s *Server) PlanDatapack(ctx context.Context, projectID, versionID string) (DatapackPlan, error) {
	none := DatapackPlan{}
	mr := s.all.Installer.Modrinth
	if !mr.ValidID(projectID) || versionID != "" && !mr.ValidID(versionID) {
		return none, apierr.Invalid("that is not a Modrinth id")
	}
	c, err := s.packPlace()
	if err != nil {
		return none, err
	}
	p, err := mr.Project(ctx, projectID)
	if err != nil {
		return none, err
	}
	have, err := s.Datapacks(ctx)
	if err != nil {
		return none, err
	}
	if err := notAmong(have, p); err != nil {
		return none, err
	}

	var list []catalog.Version
	if versionID != "" {
		v, err := mr.Version(ctx, versionID)
		if err != nil {
			return none, err
		}
		list = []catalog.Version{v}
	} else if list, err = mr.Versions(ctx, p.ID, c.Loaders, c.Game); err != nil {
		return none, err
	}
	list = slices.DeleteFunc(list, func(v catalog.Version) bool {
		_, ok := packFile(v)
		return !ok || !c.Fits(v) || v.ProjectID != p.ID
	})
	v, ok := NewestOf(list)
	if !ok {
		return none, apierr.Invalid(p.Title + " has no release or beta of its datapack for Minecraft " + c.Game)
	}
	f, _ := packFile(v)
	if err := cleanPackName(f.Filename); err != nil {
		return none, err
	}
	if slices.ContainsFunc(have, func(d Datapack) bool { return strings.EqualFold(d.Name, f.Filename) }) {
		return none, apierr.Conflict(f.Filename + " is already there; remove it first")
	}
	if f.Size > MaxUpload {
		return none, apierr.Invalid(p.Title + " is larger than 200 MB")
	}
	if f.Size <= 0 {
		f.Size = MaxUpload // where the download stops
	}
	plan := DatapackPlan{ProjectID: p.ID, VersionID: v.ID, Name: p.Title, Version: v.Number, VersionType: v.Type,
		File: f.Filename, Size: f.Size, Warnings: []string{}, download: f, version: v, project: p}

	if slices.Contains(p.Categories, worldgen) {
		plan.Warnings = append(plan.Warnings, "It changes how the world is made. Only places nobody has been to yet will change, "+
			"and the world may not load without it later. Make a backup first.")
	}
	mods := s.modProjects(ctx)
	if slices.Contains(mods, p.ID) {
		plan.Warnings = append(plan.Warnings, p.Title+" is already on this server as a mod or plugin, which may do the same.")
	}
	plan.Warnings = append(plan.Warnings, s.packNeeds(ctx, v, have, mods)...)
	if slices.ContainsFunc(v.Files, func(f catalog.File) bool { return f.Kind == "required-resource-pack" }) {
		plan.Warnings = append(plan.Warnings, "Players also need its resource pack, which is on its Modrinth page.")
	}
	return plan, nil
}

// modProjects are the projects the server's mods or plugins are from.
func (s *Server) modProjects(ctx context.Context) []string {
	c, err := s.Place()
	if err != nil {
		return nil // a type of server that takes none
	}
	list, _ := s.Scan(ctx, c)
	var out []string
	for _, in := range list {
		if in.Enabled && in.ProjectID != "" && in.Source != catalog.SourceCurseForge {
			out = append(out, in.ProjectID)
		}
	}
	return out
}

// packNeeds says what a version needs that is not there. It is not added along:
// it can be a mod as well as a datapack.
func (s *Server) packNeeds(ctx context.Context, v catalog.Version, have []Datapack, mods []string) []string {
	var ids []string
	unnamed := false
	for _, d := range v.Dependencies {
		switch {
		case d.Type != "required":
		case !catalog.ModrinthID.MatchString(d.ProjectID):
			unnamed = true
		case slices.Contains(mods, d.ProjectID), slices.Contains(ids, d.ProjectID),
			slices.ContainsFunc(have, func(p Datapack) bool { return p.Enabled && p.ProjectID == d.ProjectID }):
		default:
			ids = append(ids, d.ProjectID)
		}
	}
	var out []string
	if len(ids) > 0 {
		projects, err := s.all.Installer.Modrinth.Projects(ctx, ids[:min(len(ids), MaxPlanned)])
		unnamed = unnamed || err != nil || len(projects) < len(ids)
		for _, p := range projects {
			out = append(out, "It also needs "+p.Title+", which is not on this server.")
		}
	}
	if unnamed {
		out = append(out, "It also needs something else; its Modrinth page says what.")
	}
	return out
}

// AddDatapack starts a job that downloads one version of a project and puts it
// in the world. A running server takes it in at its next start.
func (s *Server) AddDatapack(ctx context.Context, projectID, versionID string) (DatapackPlan, error) {
	gen := s.Look().Files
	plan, err := s.PlanDatapack(ctx, projectID, versionID)
	if err != nil {
		return plan, err
	}
	step := "Downloading " + plan.Name
	work := func(report func(string, int)) error {
		if err := s.fetchPack(plan, func(pct int) { report(step, pct) }); err != nil {
			return s.JobError("could not add "+plan.Name, err)
		}
		return nil
	}
	return plan, s.Hold(func(h server.Held) error {
		if h.Look().Files != gen {
			return apierr.Conflict("the server's files were replaced meanwhile; try again")
		}
		return h.Start(server.Work{Kind: server.JobContent, Step: step, Do: work})
	})
}

// fetchPack is the job itself. Nothing else adds a pack while it runs.
func (s *Server) fetchPack(plan DatapackPlan, progress func(int)) error {
	// Another version may have been added since this was planned.
	have, err := s.Datapacks(s.all.Ctx)
	if err != nil {
		return err
	}
	if err := notAmong(have, plan.project); err != nil {
		return err
	}
	stage, err := os.MkdirTemp(s.Dir, "download-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stage)
	tmp := filepath.Join(stage, plan.File)
	if err := s.downloadPack(s.all.Ctx, plan.download, tmp, progress); err != nil {
		return err
	}
	// So the check above finds it, whether or not Modrinth can be asked then.
	know(s.all.Installer.Modrinth, plan.download.Hashes.SHA512, plan.version, plan.project)
	return s.placePack(tmp, plan.File, true)
}

// downloadPack saves a datapack and refuses a file that is none.
func (s *Server) downloadPack(ctx context.Context, from catalog.File, to string, progress func(int)) error {
	if err := s.all.Installer.Modrinth.Download(ctx, from, to, progress); err != nil {
		return err
	}
	f, err := os.Open(to)
	if err != nil {
		return err
	}
	defer f.Close() // before it is moved, as Windows moves no open file
	info, err := f.Stat()
	if err != nil {
		return err
	}
	return checkPack(f, info.Size())
}
