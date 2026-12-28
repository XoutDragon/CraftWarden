package update

// Finding what to update to, for someone who doesn't want to try each version.

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"craftwarden/internal/apierr"
	"craftwarden/internal/catalog"
	"craftwarden/internal/content"
	"craftwarden/internal/modpack"
)

const (
	maxFullChecks = 5 // versions looked at in full before giving up
	maxNamed      = 5 // files named as holding a version back
)

// candidate is a version a server could go to.
type candidate struct {
	name            string
	version, packID string
}

// FindUpdate checks the newest version that every mod, plugin and datapack is
// ready for. Files added by hand hold nothing back, as nothing is known of them
// for any version; what to do with them is still asked. When nothing is ready,
// it is a check of the newest version, showing what that would take.
func (s *Server) FindUpdate(ctx context.Context) (UpdateCheck, error) {
	var none UpdateCheck
	options, err := s.UpdateOptions(ctx)
	if err != nil {
		return none, err
	}
	if pack, err := s.modpack(); err != nil {
		return none, err
	} else if pack != nil && pack.ProjectID != "" {
		if _, err := s.packSource(pack); err != nil {
			return none, err
		}
	}
	var tries []candidate
	if options.Pack != nil {
		tries = packCandidates(options.Pack)
	}
	for _, v := range options.Minecraft {
		tries = append(tries, candidate{name: "Minecraft " + v, version: v})
	}
	newer := len(tries)
	if options.Loader != "" || options.Content > 0 {
		tries = append(tries, candidate{name: "Minecraft " + options.Current, version: options.Current})
	}
	if len(tries) == 0 {
		return none, apierr.Conflict("there is nothing newer for this server")
	}

	var newest UpdateCheck
	var newestErr error
	var holding []string
	lacks := map[string]bool{} // versions something is known to have nothing for
	checked := 0
	for i, c := range tries {
		if i < newer && (lacks[c.version] || checked == maxFullChecks) {
			continue
		}
		got, err := s.CheckUpdate(ctx, c.version, c.packID)
		checked++
		var waiting []UpdateItem
		if err != nil {
			// A version that is refused is passed over. Anything else, such as
			// Modrinth not answering, must not quietly pick an older one.
			if e, ok := errors.AsType[apierr.Error](err); !ok || e.Status >= 500 || e.Status == 429 {
				return none, err
			}
		} else {
			waiting = slices.DeleteFunc(slices.Clone(got.Items), func(it UpdateItem) bool { return it.Status != statusMissing || it.Unknown })
		}
		if i == 0 {
			newest, newestErr = got, err
		}
		// The server runs on its own version already, whatever has none listed.
		if err == nil && (len(waiting) == 0 || i >= newer) {
			got.PackVersionID, got.Holding = c.packID, holding
			return got, nil
		}
		if i > 0 {
			continue
		}
		if err != nil {
			holding = append(holding, c.name+" can't be used: "+err.Error()+".")
		} else {
			holding = append(holding, waitingFor(c.name, waiting))
		}
		if c.packID == "" && newer > 1 {
			if lacks, err = s.lacking(ctx, options.Minecraft); err != nil {
				return none, err
			}
		}
	}
	if newestErr != nil {
		return none, newestErr
	}
	// Only the last check made can be carried out.
	if checked > 1 {
		if newest, err = s.CheckUpdate(ctx, tries[0].version, tries[0].packID); err != nil {
			return none, err
		}
	}
	newest.PackVersionID, newest.Holding = tries[0].packID, holding
	return newest, nil
}

// packCandidates are a modpack's versions, newest first. As a world can't be
// taken back, an alpha or beta only counts when there is no newer release.
func packCandidates(p *PackUpdates) []candidate {
	versions := slices.Clone(p.Versions)
	isRelease := func(v modpack.PackVersion) bool { return v.VersionType == "release" }
	if slices.ContainsFunc(versions, isRelease) {
		versions = slices.DeleteFunc(versions, func(v modpack.PackVersion) bool { return !isRelease(v) })
	}
	slices.SortStableFunc(versions, func(a, b modpack.PackVersion) int { return b.Published.Compare(a.Published) })
	var out []candidate
	for _, v := range versions {
		out = append(out, candidate{name: p.Name + " " + v.Version, packID: v.VersionID})
	}
	return out
}

func waitingFor(version string, items []UpdateItem) string {
	if len(items) == 1 {
		return fmt.Sprintf("%s is waiting for %s: %s.", version, items[0].Name, items[0].Note)
	}
	var names []string
	for _, it := range items[:min(len(items), maxNamed)] {
		names = append(names, it.Name)
	}
	last := names[len(names)-1]
	if more := len(items) - len(names); more > 0 {
		return fmt.Sprintf("%s is waiting for %s and %d more.", version, strings.Join(names, ", "), more)
	}
	return fmt.Sprintf("%s is waiting for %s and %s.", version, strings.Join(names[:len(names)-1], ", "), last)
}

// lacking picks the versions that some mod, plugin or datapack has nothing for.
// It asks once for each project instead of once for each version, so a server
// far behind can be looked at too. It only rules versions out: the rest still
// need a check, for what the new files need, and for CurseForge, whose lists of
// files are cut short.
func (s *Server) lacking(ctx context.Context, versions []string) (map[string]bool, error) {
	mr, mods := s.all.Installer.Modrinth, s.all.mods.Of(s.Server)
	out := map[string]bool{}
	rule := func(project string, loaders []string) error {
		list, err := mr.Versions(ctx, project, loaders, "")
		if catalog.NotThere(err) {
			list, err = nil, nil
		}
		if err != nil {
			return err
		}
		for _, v := range versions {
			if !slices.ContainsFunc(list, func(o catalog.Version) bool {
				return (content.Place{Loaders: loaders, Game: v}).Fits(o) && (o.Type == "release" || o.Type == "beta")
			}) {
				out[v] = true
			}
		}
		return nil
	}
	if c, err := mods.Place(); err == nil {
		have, err := mods.Scan(ctx, c)
		if err != nil {
			return nil, err
		}
		records, err := mods.Records()
		if err != nil {
			return nil, err
		}
		for _, in := range have {
			// Geyser has versions of its own; see checkContent.
			if !in.Enabled || in.Source == catalog.SourceCurseForge || !mr.ValidID(in.ProjectID) || content.OwnedByGeyser(records, in.File) {
				continue
			}
			if err := rule(in.ProjectID, c.Loaders); err != nil {
				return nil, err
			}
		}
	}
	packs, err := mods.Datapacks(ctx)
	if err != nil {
		return nil, err
	}
	for _, d := range packs {
		if d.Enabled && mr.ValidID(d.ProjectID) {
			if err := rule(d.ProjectID, []string{content.DatapackLoader}); err != nil {
				return nil, err
			}
		}
	}
	return out, nil
}
