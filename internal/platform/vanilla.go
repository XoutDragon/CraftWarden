package platform

import (
	"context"
	"fmt"
)

// vanilla is Mojang's own server.
type vanilla struct{ in *Installer }

func (vanilla) Info() Kind { return Kind{ID: KindVanilla, Name: "Vanilla", Content: ContentNone} }

func (p vanilla) Versions(ctx context.Context) ([]string, error) {
	versions, err := p.in.Versions(ctx)
	ids := []string{}
	for _, v := range versions {
		ids = append(ids, v.ID)
	}
	return ids, err
}

func (p vanilla) Install(ctx context.Context, v Version, meta mojangVersion, dir string, progress func(string, int)) (Installed, error) {
	var none Installed
	if err := p.in.mojangServer(ctx, v, meta, dir, progress); err != nil {
		return none, err
	}
	args, err := p.in.log4jFix(ctx, v.ReleaseTime, dir)
	if err != nil {
		return none, fmt.Errorf("security fix download failed: %w", err)
	}
	return Installed{Launch: append(args, "-jar", "server.jar", "nogui")}, nil
}
