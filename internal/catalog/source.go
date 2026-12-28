package catalog

// Where mods, plugins and their versions come from. Modrinth's shapes are the
// common ones; CurseForge's answers are turned into them.

import (
	"context"
	"errors"
	"regexp"

	"craftwarden/internal/apierr"
)

// The sources' names, as recorded in content.json and sent over the API.
const (
	SourceModrinth   = "modrinth"
	SourceCurseForge = "curseforge"
)

var ModrinthID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// Source is a place mods and plugins can be searched for and fetched from.
type Source interface {
	Name() string  // as recorded in content.json
	Label() string // as people know it
	ValidID(id string) bool
	Search(ctx context.Context, query string, loaders []string, game string, mods bool, offset int) (Results, error)
	Project(ctx context.Context, id string) (Project, error)
	Version(ctx context.Context, id string) (Version, error)
	Versions(ctx context.Context, project string, loaders []string, game string) ([]Version, error)
	Download(ctx context.Context, f File, dest string, progress func(int)) error
}

func (m *Modrinth) Name() string           { return SourceModrinth }
func (m *Modrinth) Label() string          { return "Modrinth" }
func (m *Modrinth) ValidID(id string) bool { return ModrinthID.MatchString(id) }

// Sources are the ones there are.
type Sources struct {
	Modrinth *Modrinth
	Curse    *CurseForge
}

func NewSources(dataDir string) *Sources {
	return &Sources{Modrinth: NewModrinth(), Curse: NewCurseForge(dataDir)}
}

// Source picks by name. Without one it is Modrinth.
func (all *Sources) Source(name string) (Source, error) {
	switch name {
	case "", SourceModrinth:
		return all.Modrinth, nil
	case SourceCurseForge:
		if !all.Curse.KeySet() {
			return nil, errNoCurseKey
		}
		return all.Curse, nil
	}
	return nil, apierr.Invalid("the source has to be modrinth or curseforge")
}

// NotThere reports whether a source has nothing by the id asked for.
func NotThere(err error) bool {
	return errors.Is(err, ErrNotOnModrinth) || errors.Is(err, errNotOnCurseForge)
}

// SameSource reports whether a file's project ids are those of src. Anything
// not from CurseForge was identified, if at all, by Modrinth.
func SameSource(recorded string, src Source) bool {
	return (recorded == SourceCurseForge) == (src.Name() == SourceCurseForge)
}
