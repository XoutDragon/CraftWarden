package platform

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"slices"
)

// fabric is the Fabric mod loader's server.
type fabric struct{ in *Installer }

type fabricVersion struct {
	Version string `json:"version"`
	Stable  bool   `json:"stable"`
}

func (fabric) Info() Kind { return Kind{ID: KindFabric, Name: "Fabric", Content: ContentMods} }

func (p fabric) list(ctx context.Context, what string) ([]fabricVersion, error) {
	var out []fabricVersion
	err := p.in.GetJSON(ctx, p.in.FabricURL+"/"+what, &out)
	return out, err
}

// newest returns the first stable entry: Fabric lists the newest first.
func (p fabric) newest(ctx context.Context, what string) (string, error) {
	list, err := p.list(ctx, what)
	if err != nil {
		return "", err
	}
	for _, v := range list {
		if v.Stable {
			return v.Version, nil
		}
	}
	return "", errors.New("Fabric lists no stable " + what)
}

func (p fabric) Versions(ctx context.Context) ([]string, error) {
	games, err := p.list(ctx, "game")
	if err != nil {
		return nil, fmt.Errorf("could not load Fabric's version list: %w", err)
	}
	has := map[string]bool{}
	for _, g := range games {
		has[g.Version] = g.Stable
	}
	return p.in.moddedVersions(ctx, has)
}

// loader is the version asked for, or the newest stable one.
func (p fabric) loader(ctx context.Context, wanted string) (string, error) {
	if wanted == "" {
		return p.newest(ctx, "loader")
	}
	list, err := p.list(ctx, "loader")
	if err != nil {
		return "", err
	}
	if !slices.ContainsFunc(list, func(v fabricVersion) bool { return v.Version == wanted }) {
		return "", errors.New("Fabric has no loader " + wanted)
	}
	return wanted, nil
}

// Install fetches Minecraft and Fabric's launcher. Left to itself, the launcher
// would download Minecraft on its first start; getting it here means it is
// checked, and setup shows the progress. The loader still comes on first start.
func (p fabric) Install(ctx context.Context, v Version, meta mojangVersion, dir string, progress func(string, int)) (Installed, error) {
	var none Installed
	loader, err := p.loader(ctx, v.Build)
	if err != nil {
		return none, fmt.Errorf("could not look up the Fabric loader: %w", err)
	}
	installer, err := p.newest(ctx, "installer")
	if err != nil {
		return none, fmt.Errorf("could not look up the Fabric installer: %w", err)
	}
	if err := p.in.mojangServer(ctx, v, meta, dir, progress); err != nil {
		return none, err
	}
	address := p.in.FabricURL + "/loader/" + url.PathEscape(v.ID) + "/" + url.PathEscape(loader) + "/" +
		url.PathEscape(installer) + "/server/jar"
	step := "Downloading Fabric for Minecraft " + v.ID
	// Fabric publishes no checksum for this file.
	sum, err := p.in.DownloadUnverified(ctx, address, filepath.Join(dir, "fabric-server.jar"),
		func(pct int) { progress(step, pct) })
	if err != nil {
		return none, fmt.Errorf("Fabric download failed: %w", err)
	}
	// Tells the launcher where Minecraft already is.
	launch := []string{"-Dfabric.installer.server.gameJar=server.jar", "-jar", "fabric-server.jar", "nogui"}
	return Installed{Build: loader, Launch: launch, SHA256: sum}, nil
}
