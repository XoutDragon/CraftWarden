package world

// Finding a world on CurseForge and fetching it. What arrives is as little
// trusted as an upload, and becomes one.

import (
	"context"
	"path"
	"strings"

	"craftwarden/internal/apierr"
	"craftwarden/internal/catalog"
	"craftwarden/internal/modpack"
	"craftwarden/internal/platform"
	"craftwarden/internal/server"
)

// Hit is a world that a search found.
type Hit struct {
	ProjectID   string `json:"projectId"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Author      string `json:"author"`
	Downloads   int64  `json:"downloads"`
	Page        string `json:"page"` // on CurseForge's website
	// ByHand says that its author only allows downloads there.
	ByHand bool `json:"byHand"`
}

// Hits is a page of a search.
type Hits struct {
	Hits   []Hit `json:"hits"`
	Offset int   `json:"offset"`
	Total  int   `json:"total"`
}

func (m *Uploads) curse() (*catalog.CurseForge, error) {
	// Refuses without a key.
	if _, err := m.Installer.Source(catalog.SourceCurseForge); err != nil {
		return nil, err
	}
	return m.Installer.Curse, nil
}

// Search looks for worlds. version is a Minecraft version to keep to, or "".
func (m *Uploads) Search(ctx context.Context, query, version string, offset int) (Hits, error) {
	out := Hits{Hits: []Hit{}, Offset: offset}
	if len(query) > 100 {
		return out, apierr.Invalid("search for something shorter")
	}
	if version != "" && !modpack.MinecraftVersionRE.MatchString(version) {
		return out, apierr.Invalid("that is not a Minecraft version")
	}
	c, err := m.curse()
	if err != nil {
		return out, err
	}
	list, total, err := c.SearchClass(ctx, catalog.CurseWorlds, query, version, 0, offset)
	out.Total = total
	for _, w := range list {
		out.Hits = append(out.Hits, Hit{catalog.CurseID(w.ID), shorten(w.Name, 100), shorten(w.Summary, 300),
			shorten(catalog.Author(w), 100), w.Downloads, w.Page(), w.ByHand()})
	}
	return out, err
}

func shorten(s string, n int) string { return apierr.Shorten(s, n) }

// newestFor is the newest version of Minecraft a file names that is not newer
// than the server's, or "". any says that it names a version at all.
func newestFor(f catalog.CurseFile, version string) (best string, any bool) {
	for _, v := range f.GameVersions {
		if !modpack.MinecraftVersionRE.MatchString(v) {
			continue
		}
		any = true
		if platform.CompareVersions(v, version) <= 0 && (best == "" || platform.CompareVersions(v, best) > 0) {
			best = v
		}
	}
	return best, any
}

// pick chooses the file of a world for a server: the one for the closest
// Minecraft version that isn't newer, and of those the latest. One that names
// no version comes last.
func pick(files []catalog.CurseFile, version string) (catalog.CurseFile, error) {
	var best catalog.CurseFile
	bestFor, zips := "", false
	for _, f := range files {
		if !strings.EqualFold(path.Ext(f.FileName), ".zip") || f.ServerPack {
			continue
		}
		zips = true
		is, any := newestFor(f, version)
		if any && is == "" {
			continue
		}
		order := 0
		switch {
		case best.ID == 0:
			order = 1
		case is == "" || bestFor == "":
			order = strings.Compare(is, bestFor)
		default:
			order = platform.CompareVersions(is, bestFor)
		}
		if order > 0 || order == 0 && f.FileDate.After(best.FileDate) {
			best, bestFor = f, is
		}
	}
	switch {
	case !zips:
		return best, apierr.Conflict("CurseForge has no .zip of that world")
	case best.ID == 0:
		return best, apierr.Conflict("that world is only for versions of Minecraft newer than " + version)
	}
	return best, nil
}

// Fetch downloads a world from CurseForge, as an upload for a server.
func (m *Uploads) Fetch(ctx context.Context, project string, s *server.Server) (UploadView, error) {
	var none UploadView
	if err := takesWorlds(s); err != nil {
		return none, err
	}
	c, err := m.curse()
	if err != nil {
		return none, err
	}
	about, err := c.Mod(ctx, project)
	if err != nil {
		return none, err
	}
	if about.ClassID != catalog.CurseWorlds {
		return none, apierr.Conflict("that is not a world")
	}
	files, err := c.ProjectFiles(ctx, project, "", 0)
	if err != nil {
		return none, err
	}
	f, err := pick(files, s.Config().Version)
	if err != nil {
		return none, err
	}
	if f.ModID != about.ID {
		return none, apierr.Conflict("CurseForge answered with another project's file")
	}
	if about.ByHand() || f.URL == "" {
		return none, apierr.Conflict("its author does not allow downloads outside CurseForge; download it from " + about.FilePage(f.ID) + " and add the .zip here")
	}
	return m.receive(func(archive string, room int64) error {
		if f.FileLength > room {
			return tooLarge()
		}
		return c.DownloadUpTo(ctx, f.File(), archive, room, func(int) {})
	})
}
