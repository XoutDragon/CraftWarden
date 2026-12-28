package platform

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// neoforge is the NeoForge mod loader's server.
type neoforge struct{ in *Installer }

func (neoforge) Info() Kind { return Kind{ID: KindNeoForge, Name: "NeoForge", Content: ContentMods} }

var neoforgeRE = regexp.MustCompile(`^(\d+(?:\.\d+){2,3})(-beta)?$`)

// neoforgeMinecraft reads which Minecraft a NeoForge version is for. Up to
// Minecraft 1.21 it is 21.1.x for Minecraft 1.21.1; from the year-based
// versions on it is 26.1.2.x for Minecraft 26.1.2 and 26.1.0.x for 26.1.
// Snapshot and alpha builds are not offered.
func neoforgeMinecraft(id string) (string, loaderBuild, bool) {
	m := neoforgeRE.FindStringSubmatch(id)
	if m == nil {
		return "", loaderBuild{}, false
	}
	n := Numbers(m[1])
	if n == nil || n[0] < 20 { // 0.x are April Fools' builds
		return "", loaderBuild{}, false
	}
	var game []int
	switch {
	case len(n) == 3 && n[0] < 25:
		game = []int{1, n[0], n[1]}
	case len(n) == 4 && n[0] >= 25:
		game = n[:3]
	default:
		return "", loaderBuild{}, false
	}
	if game[2] == 0 {
		game = game[:2]
	}
	parts := make([]string, len(game))
	for i, v := range game {
		parts[i] = strconv.Itoa(v)
	}
	return strings.Join(parts, "."), loaderBuild{id: id, number: n, beta: m[2] != ""}, true
}

// builds maps each Minecraft version to the newest NeoForge for it.
func (p neoforge) builds(ctx context.Context) (map[string]loaderBuild, error) {
	all, err := p.in.mavenVersions(ctx, p.in.NeoForgeURL)
	if err != nil {
		return nil, err
	}
	out := map[string]loaderBuild{}
	for _, id := range all {
		game, b, ok := neoforgeMinecraft(id)
		if !ok {
			continue
		}
		if best, found := out[game]; !found || b.newerThan(best) {
			out[game] = b
		}
	}
	return out, nil
}

func (p neoforge) Versions(ctx context.Context) ([]string, error) {
	builds, err := p.builds(ctx)
	if err != nil {
		return nil, fmt.Errorf("could not load NeoForge's version list: %w", err)
	}
	has := map[string]bool{}
	for game := range builds {
		has[game] = true
	}
	return p.in.moddedVersions(ctx, has)
}

// build is the NeoForge version asked for, or the newest for this Minecraft.
func (p neoforge) build(ctx context.Context, v Version) (loaderBuild, error) {
	var none loaderBuild
	if v.Build != "" {
		all, err := p.in.mavenVersions(ctx, p.in.NeoForgeURL)
		if err != nil {
			return none, fmt.Errorf("could not look up NeoForge: %w", err)
		}
		game, b, ok := neoforgeMinecraft(v.Build)
		if !ok || game != v.ID || !slices.Contains(all, v.Build) {
			return none, errors.New("NeoForge has no version " + v.Build + " for Minecraft " + v.ID)
		}
		return b, nil
	}
	builds, err := p.builds(ctx)
	if err != nil {
		return none, fmt.Errorf("could not look up NeoForge: %w", err)
	}
	b, ok := builds[v.ID]
	if !ok {
		return none, errors.New("NeoForge has no build for Minecraft " + v.ID)
	}
	return b, nil
}

// Install fetches the installer; Setup runs it once Java is there.
func (p neoforge) Install(ctx context.Context, v Version, _ mojangVersion, dir string, progress func(string, int)) (Installed, error) {
	var none Installed
	b, err := p.build(ctx, v)
	if err != nil {
		return none, err
	}
	e := url.PathEscape(b.id)
	step := "Downloading NeoForge " + b.id
	err = p.in.installerDownload(ctx, p.in.NeoForgeURL+"/"+e+"/neoforge-"+e+"-installer.jar", dir,
		func(pct int) { progress(step, pct) })
	if err != nil {
		return none, fmt.Errorf("NeoForge download failed: %w", err)
	}
	return Installed{Build: b.id}, nil
}

func (p neoforge) Setup(ctx context.Context, java, dir string, got Installed, progress func(string, int), console func(string)) ([]string, error) {
	return p.in.runInstaller(ctx, "NeoForge", "net/neoforged/neoforge/"+got.Build, java, dir, progress, console)
}
