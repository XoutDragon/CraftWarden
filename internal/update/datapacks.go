package update

// Datapacks in an update. A new version takes the name of the file it replaces:
// a world lists its datapacks by file name, with their order and the ones an
// operator turned off in the game, and another name would lose both.

import (
	"context"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"craftwarden/internal/content"
)

// itemPrefix tells a datapack's item from a mod's.
const itemPrefix = content.DatapacksOn + "/"

// checkDatapacks fills in what happens to every datapack that is on. Those of a
// modpack that is followed are updated with it.
func (s *Server) checkDatapacks(ctx context.Context, p *updatePlan, followed *content.PackInfo) error {
	mods := s.all.mods.Of(s.Server)
	world, err := mods.DatapackWorld()
	if err != nil {
		return err
	}
	all, err := mods.DatapackUpdates(ctx, p.version)
	if err != nil {
		return err
	}
	var makeWorld []string
	for _, d := range all {
		at := path.Join(world, content.DatapacksOn, d.Name)
		if followed != nil && followed.ProjectID != "" && slices.ContainsFunc(followed.Files, func(f content.PackedFile) bool {
			return f.Path == at || strings.HasPrefix(f.Path, at+"/")
		}) {
			continue
		}
		it := &updateItem{pack: &d, UpdateItem: UpdateItem{File: itemPrefix + d.Name, Name: d.Title,
			Unknown: d.ProjectID == "", MayKeep: true, NeededBy: []string{}}}
		if it.Name == "" {
			it.Name = d.Name
		}
		switch {
		case d.Newer():
			it.Status, it.NewVersion = statusReady, d.NewVersion()
			warnings, makesWorld, err := mods.UpdateWarnings(ctx, d, all)
			if err != nil {
				return err
			}
			p.warnings = append(p.warnings, warnings...)
			if makesWorld {
				makeWorld = append(makeWorld, d.Title)
			}
		case d.Fits, p.version == p.cfg.Version: // which it runs with now
			it.Status = statusUnchanged
		case it.Unknown:
			it.Status, it.Note = statusMissing, "a datapack not from Modrinth, so CraftWarden can't tell whether it works"
		default:
			it.Status, it.Note = statusMissing, "no release or beta of this datapack for Minecraft "+p.version
		}
		p.items = append(p.items, it)
	}
	if len(makeWorld) > 0 {
		p.warnings = append(p.warnings, "What makes this world will change: "+strings.Join(makeWorld, ", ")+". New versions can change or lose things "+
			"in places already explored, and only the backup brings those back. You can keep the versions you have.")
	}
	return nil
}

// applyDatapacks puts the new datapacks into the copy of the server's folder.
func (s *Server) applyDatapacks(choices []updateChoice, stage string, root *os.Root) error {
	if !slices.ContainsFunc(choices, func(c updateChoice) bool { return c.pack != nil }) {
		return nil
	}
	world, err := s.all.mods.Of(s.Server).DatapackWorld()
	if err != nil {
		return err
	}
	from, err := os.OpenRoot(filepath.Join(stage, content.DatapacksOn))
	if err != nil {
		return err
	}
	defer from.Close()
	for _, c := range choices {
		switch {
		case c.pack == nil:
		case !c.on:
			err = content.TurnOffDatapack(root, world, c.pack.Name)
		case c.Status == statusReady:
			err = copyFile(from, root, c.pack.Name, path.Join(world, content.DatapacksOn, c.pack.Name), nil)
		}
		if err != nil {
			return err
		}
	}
	return nil
}
