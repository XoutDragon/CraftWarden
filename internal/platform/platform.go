// Package platform is the types of server: which versions there are of each,
// how one is installed and started, and how it keeps its settings.
package platform

import (
	"context"
	"strconv"
	"strings"
	"time"

	"craftwarden/internal/apierr"
)

// Server kinds, as saved in panel.json and sent over the API.
const (
	KindVanilla  = "vanilla"
	KindPaper    = "paper"
	KindFabric   = "fabric"
	KindNeoForge = "neoforge"
	KindForge    = "forge"
)

// What a kind of server can have added to it.
const (
	ContentNone    = ""
	contentPlugins = "plugins"
	ContentMods    = "mods"
)

// Kind describes a type of server.
type Kind struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Content string `json:"content"`
	// Unavailable says why this computer can't run the type, if it can't.
	Unavailable string `json:"unavailable,omitempty"`
}

// Installed is what a platform put in the server's folder.
type Installed struct {
	Version string   // if it installed another version than the one asked for
	Build   string   // the platform's own version, if it has one
	Launch  []string // arguments after the memory setting
	SHA256  string   // only for a file that came without a checksum
	game    string   // the Minecraft version, for a setupRunner that needs it
}

// Platform is one type of server: where its files come from and how it starts.
// Each has its own file.
type Platform interface {
	Info() Kind
	// Versions lists the Minecraft versions on offer, newest first.
	Versions(ctx context.Context) ([]string, error)
	// Install puts the server for one Minecraft version in dir.
	Install(ctx context.Context, v Version, meta mojangVersion, dir string, progress func(string, int)) (Installed, error)
}

func (in *Installer) Platform(kind string) (Platform, error) {
	for _, p := range in.platforms {
		if p.Info().ID == kind {
			return p, nil
		}
	}
	return nil, apierr.Invalid("choose a server type from the list")
}

// Kinds lists the types of server that can be created.
func (in *Installer) Kinds() []Kind {
	kinds := []Kind{}
	for _, p := range in.platforms {
		kinds = append(kinds, p.Info())
	}
	return kinds
}

// The day Minecraft 1.18.2 came out. Older versions need the Log4Shell
// workaround, which only the vanilla platform applies.
var oldestModded = time.Date(2022, 2, 28, 0, 0, 0, 0, time.UTC)

// moddedVersions lists Mojang's releases from 1.18.2 on that the platform has,
// in Mojang's order: newest first.
func (in *Installer) moddedVersions(ctx context.Context, has map[string]bool) ([]string, error) {
	versions, err := in.Versions(ctx)
	if err != nil {
		return nil, err
	}
	out := []string{}
	for _, v := range versions {
		if has[v.ID] && !v.ReleaseTime.Before(oldestModded) {
			out = append(out, v.ID)
		}
	}
	return out, nil
}

// CompareVersions orders Minecraft release numbers such as 1.20.5 and 26.3.
func CompareVersions(a, b string) int {
	x, y := strings.Split(a, "."), strings.Split(b, ".")
	for i := range max(len(x), len(y)) {
		var n, m int
		if i < len(x) {
			n, _ = strconv.Atoi(x[i])
		}
		if i < len(y) {
			m, _ = strconv.Atoi(y[i])
		}
		if n != m {
			return n - m
		}
	}
	return 0
}

// NewestBuild is the loader version a fresh server of this kind would get.
func (in *Installer) NewestBuild(ctx context.Context, kind, version string) (string, error) {
	found, err := in.Platform(kind)
	if err != nil {
		return "", err
	}
	switch p := found.(type) {
	case *paper:
		b, err := p.newest(ctx, version)
		if err != nil || b == nil {
			return "", err
		}
		return strconv.Itoa(b.ID), nil
	case fabric:
		return p.loader(ctx, "")
	case forge:
		b, err := p.build(ctx, Version{ID: version})
		return b.id, err
	case neoforge:
		b, err := p.build(ctx, Version{ID: version})
		return b.id, err
	}
	return "", nil
}
