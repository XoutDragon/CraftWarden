package platform

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
)

// forge is the Minecraft Forge mod loader's server.
type forge struct{ in *Installer }

func (forge) Info() Kind { return Kind{ID: KindForge, Name: "Forge", Content: ContentMods} }

// A Forge version is the Minecraft version and then Forge's own.
var forgeRE = regexp.MustCompile(`^(\d+(?:\.\d+)+)-(\d+(?:\.\d+)+)$`)

// builds maps each Minecraft version to the newest Forge for it.
func (p forge) builds(ctx context.Context) (map[string]loaderBuild, error) {
	all, err := p.in.mavenVersions(ctx, p.in.ForgeURL)
	if err != nil {
		return nil, err
	}
	out := map[string]loaderBuild{}
	for _, id := range all {
		m := forgeRE.FindStringSubmatch(id)
		if m == nil {
			continue
		}
		b := loaderBuild{id: m[2], number: Numbers(m[2])}
		if best, found := out[m[1]]; !found || b.newerThan(best) {
			out[m[1]] = b
		}
	}
	return out, nil
}

func (p forge) Versions(ctx context.Context) ([]string, error) {
	builds, err := p.builds(ctx)
	if err != nil {
		return nil, fmt.Errorf("could not load Forge's version list: %w", err)
	}
	has := map[string]bool{}
	for game := range builds {
		has[game] = true
	}
	// From 1.18.2 on: older Forge starts differently.
	return p.in.moddedVersions(ctx, has)
}

// build is the Forge version asked for, or the newest for this Minecraft.
func (p forge) build(ctx context.Context, v Version) (loaderBuild, error) {
	var none loaderBuild
	if v.Build != "" {
		all, err := p.in.mavenVersions(ctx, p.in.ForgeURL)
		if err != nil {
			return none, fmt.Errorf("could not look up Forge: %w", err)
		}
		if Numbers(v.Build) == nil || !slices.Contains(all, v.ID+"-"+v.Build) {
			return none, errors.New("Forge has no version " + v.Build + " for Minecraft " + v.ID)
		}
		return loaderBuild{id: v.Build}, nil
	}
	builds, err := p.builds(ctx)
	if err != nil {
		return none, fmt.Errorf("could not look up Forge: %w", err)
	}
	b, ok := builds[v.ID]
	if !ok {
		return none, errors.New("Forge has no build for Minecraft " + v.ID)
	}
	return b, nil
}

// Install fetches the installer; Setup runs it once Java is there.
func (p forge) Install(ctx context.Context, v Version, _ mojangVersion, dir string, progress func(string, int)) (Installed, error) {
	var none Installed
	b, err := p.build(ctx, v)
	if err != nil {
		return none, err
	}
	full := url.PathEscape(v.ID + "-" + b.id)
	step := "Downloading Forge " + b.id
	err = p.in.installerDownload(ctx, p.in.ForgeURL+"/"+full+"/forge-"+full+"-installer.jar", dir,
		func(pct int) { progress(step, pct) })
	if err != nil {
		return none, fmt.Errorf("Forge download failed: %w", err)
	}
	// The folder the installer uses is named for both versions.
	return Installed{Build: b.id, game: v.ID}, nil
}

func (p forge) Setup(ctx context.Context, java, dir string, got Installed, progress func(string, int), console func(string)) ([]string, error) {
	return p.in.runInstaller(ctx, "Forge", "net/minecraftforge/forge/"+got.game+"-"+got.Build, java, dir, progress, console)
}
