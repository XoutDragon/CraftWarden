package commands

import (
	"archive/zip"
	"encoding/json"
	"io"
	"io/fs"
	"os"
	"regexp"
	"slices"
	"strings"

	"craftwarden/internal/server"
	"craftwarden/internal/system"
)

// The names of items, blocks, creatures and so on, from the files that name
// them: Minecraft's own program, which a server unpacks on its first start, and
// the mods'. So they fit the version, and nothing has to be kept up to date.

const maxNames = 16 << 20 // of one file of translations

var (
	programs = []string{"versions/*/*.jar", "libraries/net/minecraft/server/*/server-*.jar", "server.jar"}

	langFile = regexp.MustCompile(`^assets/([a-z0-9_.-]+)/lang/en_us\.json$`)
	langKey  = regexp.MustCompile(`^(item|block|entity|effect|enchantment|biome)\.([a-z0-9_-]+)\.([a-z0-9_/-]+)$`)
	// Before 1.21 some of the folders had an "s" at the end.
	dataFile = regexp.MustCompile(`^data/([a-z0-9_.-]+)/(?:worldgen/)?(biome|structure|damage_type|enchantment|advancement|recipe|loot_table)s?/([a-z0-9_./-]+)\.json$`)
)

// readIDs is each kind of id, sorted. What can't be read is left out.
func readIDs(s *server.Server) map[string][]string {
	ids := map[string][]string{}
	root, err := s.Root()
	if err != nil {
		return ids
	}
	defer root.Close()
	for _, pattern := range programs {
		found, _ := fs.Glob(root.FS(), pattern)
		// An update leaves the earlier version's program behind.
		if own := slices.DeleteFunc(slices.Clone(found), func(name string) bool {
			return !strings.Contains(name, "/"+s.Config().Version+"/")
		}); len(own) > 0 {
			found = own
		}
		for _, name := range found {
			addIDs(root, name, ids)
		}
		if len(ids["item"]) > 0 {
			break
		}
	}
	mods, _ := fs.Glob(root.FS(), "mods/*.jar")
	for _, name := range mods {
		addIDs(root, name, ids)
	}
	ids["item"] = append(ids["item"], ids["block"]...) // a block's item has the block's name
	for kind := range ids {
		slices.Sort(ids[kind])
		ids[kind] = slices.Compact(ids[kind])
	}
	return ids
}

func addIDs(root *os.Root, name string, ids map[string][]string) {
	f, info, err := system.OpenRegular(root, name)
	if err != nil {
		return
	}
	defer f.Close()
	z, err := zip.NewReader(f, info.Size())
	if err != nil {
		return
	}
	add := func(kind, space, id string) {
		if space != "minecraft" {
			id = space + ":" + id
		}
		ids[kind] = append(ids[kind], id)
	}
	for _, file := range z.File {
		if m := dataFile.FindStringSubmatch(file.Name); m != nil {
			// Each recipe has an advancement that only unlocks it.
			if m[2] != "advancement" || !strings.HasPrefix(m[3], "recipes/") {
				add(m[2], m[1], m[3])
			}
			continue
		}
		lang := langFile.FindStringSubmatch(file.Name)
		if lang == nil || file.UncompressedSize64 > maxNames {
			continue
		}
		r, err := file.Open()
		if err != nil {
			continue
		}
		var names map[string]json.RawMessage
		err = json.NewDecoder(io.LimitReader(r, maxNames)).Decode(&names)
		r.Close()
		if err != nil {
			continue
		}
		for key := range names {
			if m := langKey.FindStringSubmatch(key); m != nil && m[2] == lang[1] {
				add(m[1], m[2], m[3])
			}
		}
	}
}
