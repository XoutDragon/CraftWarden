package main

// Finding the worlds in a server's folder. Where Minecraft keeps them depends
// on its version, and on Paper, which gives the Nether and the End folders of
// their own.

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// dimension is one map to draw.
type dimension struct {
	ID     string // names the map's folder and settings; the same every time
	Name   string
	Folder string // of the world
	Key    string // such as minecraft:the_nether
}

const (
	overworld = "minecraft:overworld"
	nether    = "minecraft:the_nether"
	end       = "minecraft:the_end"
)

var notID = regexp.MustCompile(`[^a-z0-9]+`)

// levelName is the world server.properties names.
func levelName(folder string) string {
	b, _ := os.ReadFile(filepath.Join(folder, "server.properties"))
	for line := range strings.Lines(string(b)) {
		if v, ok := strings.CutPrefix(strings.TrimSpace(line), "level-name="); ok && v != "" {
			return v
		}
	}
	return "world"
}

// drawn reports whether a folder has a piece of a world in it.
func drawn(folder string) bool {
	entries, _ := os.ReadDir(filepath.Join(folder, "region"))
	return slices.ContainsFunc(entries, func(e os.DirEntry) bool { return strings.HasSuffix(e.Name(), ".mca") })
}

// findDimensions lists what there is to draw: the main world first.
func findDimensions(server string) []dimension {
	main := levelName(server)
	entries, _ := os.ReadDir(server)
	var worlds []string
	for _, e := range entries {
		if !e.IsDir() { // so not a link either
			continue
		}
		if _, err := os.Stat(filepath.Join(server, e.Name(), "level.dat")); err == nil {
			worlds = append(worlds, e.Name())
		}
	}
	slices.SortStableFunc(worlds, func(a, b string) int {
		rank := func(s string) int {
			if s == main {
				return 0
			} else if strings.HasPrefix(s, main+"_") {
				return 1
			}
			return 2
		}
		return rank(a) - rank(b)
	})

	out := []dimension{}
	add := func(world, key string) {
		// Both the old and the new place of a dimension can be there.
		folder := filepath.Join(server, world)
		if slices.ContainsFunc(out, func(d dimension) bool { return d.Folder == folder && d.Key == key }) {
			return
		}
		name := map[string]string{overworld: "Overworld", nether: "Nether", end: "The End"}[key]
		if name == "" {
			name = strings.TrimPrefix(key, "minecraft:")
		}
		// Paper's world_nether is the Nether of world.
		if world != main && !(key == nether && world == main+"_nether") && !(key == end && world == main+"_the_end") {
			if key == overworld {
				name = world
			} else {
				name = world + ": " + name
			}
		}
		id := strings.Trim(notID.ReplaceAllString(strings.ToLower(name), "_"), "_")
		if id == "" {
			id = "map"
		}
		for i, first := 2, id; slices.ContainsFunc(out, func(d dimension) bool { return d.ID == id }); i++ {
			id = fmt.Sprintf("%s_%d", first, i)
		}
		out = append(out, dimension{id, name, folder, key})
	}
	for _, world := range worlds {
		folder := filepath.Join(server, world)
		for _, d := range []struct{ folder, key string }{{".", overworld}, {"DIM-1", nether}, {"DIM1", end}} {
			own := strings.Replace(d.key, ":", string(filepath.Separator), 1)
			if drawn(filepath.Join(folder, d.folder)) || drawn(filepath.Join(folder, "dimensions", own)) {
				add(world, d.key)
			}
		}
		// Those of mods and datapacks.
		more, _ := filepath.Glob(filepath.Join(escapeGlob(folder), "dimensions", "*", "*"))
		for _, path := range more {
			if drawn(path) {
				add(world, filepath.Base(filepath.Dir(path))+":"+filepath.Base(path))
			}
		}
	}
	return out
}

// escapeGlob keeps a world's name from being taken for a pattern. Windows has
// no escape, nor * and ? in names, so there a [ matches itself in brackets.
func escapeGlob(path string) string { return strings.ReplaceAll(path, "[", "[[]") }
