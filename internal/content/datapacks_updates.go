package content

// What moving to another Minecraft version, or staying, means for the datapacks
// in a world. Carrying it out is part of a server's update, in package update.

import (
	"context"
	"os"
	"path"
	"slices"
	"strings"

	"craftwarden/internal/apierr"
	"craftwarden/internal/catalog"
)

// PaperPack is a datapack Paper writes itself.
const PaperPack = "bukkit"

// PackUpdate is a datapack that is turned on, and what there is for it.
type PackUpdate struct {
	Datapack
	Fits bool // the file it has is for that Minecraft
	Both bool // it is among those turned off as well
	next *DatapackPlan
}

// NewVersion is the version that would take its place, or empty.
func (u PackUpdate) NewVersion() string {
	if u.next == nil {
		return ""
	}
	return u.next.Version
}

// Newer reports whether there is a version to take its place.
func (u PackUpdate) Newer() bool { return u.next != nil }

// DatapackUpdates looks up each datapack that is on for a Minecraft version.
// Ones Modrinth doesn't know are listed without a project.
func (s *Server) DatapackUpdates(ctx context.Context, game string) ([]PackUpdate, error) {
	mr := s.all.Installer.Modrinth
	have, records, err := s.datapacks(ctx)
	if err != nil {
		return nil, err
	}
	c := Place{Loaders: []string{DatapackLoader}, Game: game}
	out := []PackUpdate{}
	for i, d := range have {
		if !d.Enabled || d.Folder && d.Name == PaperPack {
			continue
		}
		u := PackUpdate{Datapack: d, Both: slices.ContainsFunc(have, func(o Datapack) bool { return !o.Enabled && o.Name == d.Name })}
		if d.ProjectID == "" {
			// Not being known and not being asked about are different things.
			if !d.Folder && !mr.Answers() {
				return nil, apierr.New(502, "could not reach Modrinth to look up the datapacks; try again shortly")
			}
			out = append(out, u)
			continue
		}
		list, err := mr.Versions(ctx, d.ProjectID, c.Loaders, game)
		if err != nil && !catalog.NotThere(err) {
			return nil, err
		}
		list = slices.DeleteFunc(list, func(v catalog.Version) bool {
			f, ok := packFile(v)
			return !ok || f.Size > MaxUpload || !c.Fits(v) || v.ProjectID != d.ProjectID
		})
		is := records[i]
		u.Fits = slices.ContainsFunc(list, func(v catalog.Version) bool { return v.ID == is.VersionID })
		if v, ok := NewestOf(list); ok && v.ID != is.VersionID && (!u.Fits || v.Published.After(is.Published)) {
			f, _ := packFile(v)
			if f.Size <= 0 {
				f.Size = MaxUpload // where the download stops
			}
			u.next = &DatapackPlan{ProjectID: d.ProjectID, VersionID: v.ID, Name: d.Title, Version: v.Number, download: f, version: v}
		}
		out = append(out, u)
	}
	return out, nil
}

// UpdateWarnings says what to know before a datapack's new version is put in,
// and whether it changes how the world is made.
func (s *Server) UpdateWarnings(ctx context.Context, u PackUpdate, all []PackUpdate) (out []string, makesWorld bool, err error) {
	if u.next == nil {
		return nil, false, nil
	}
	p, err := s.all.Installer.Modrinth.Project(ctx, u.ProjectID)
	if err != nil {
		return nil, false, err
	}
	var have []Datapack
	for _, o := range all {
		have = append(have, o.Datapack)
	}
	for _, need := range s.packNeeds(ctx, u.next.version, have, s.modProjects(ctx)) {
		out = append(out, u.Title+": "+need)
	}
	if slices.ContainsFunc(u.next.version.Files, func(f catalog.File) bool { return f.Kind == "required-resource-pack" }) {
		out = append(out, u.Title+": players also need its new resource pack, which is on its Modrinth page.")
	}
	return out, slices.Contains(p.Categories, worldgen), nil
}

// FetchDatapackUpdate downloads a datapack's new version to a file and checks it.
func (s *Server) FetchDatapackUpdate(ctx context.Context, u PackUpdate, to string, progress func(int)) error {
	return s.downloadPack(ctx, u.next.download, to, progress)
}

// TurnOffDatapack moves a datapack where Minecraft doesn't look, in any copy of
// the server's files.
func TurnOffDatapack(root *os.Root, world, name string) error {
	if err := root.MkdirAll(path.Join(world, DatapacksOff), 0o755); err != nil {
		return err
	}
	if _, err := root.Lstat(path.Join(world, DatapacksOff, name)); err == nil {
		return bothOnAndOff(name)
	}
	return root.Rename(path.Join(world, DatapacksOn, name), path.Join(world, DatapacksOff, name))
}

func bothOnAndOff(name string) error {
	return apierr.Conflict(name + " is both on and off; remove one of the two")
}

// OursOrPapers reports whether a name among the datapacks is one that is
// written anew by the panel or the server, and says nothing of a change.
func OursOrPapers(name string) bool {
	return name == MenuPack || name == PaperPack || strings.HasPrefix(name, ".")
}
