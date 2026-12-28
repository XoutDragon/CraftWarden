package server

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"craftwarden/internal/apierr"
	"craftwarden/internal/platform"
)

// Paper and Spigot can be told to keep worlds somewhere else.
var worldContainerRE = regexp.MustCompile(`(?m)^[^#\n]*\bworld-container["']?\s*:\s*([^,}#\r\n]*)`)

// BedrockWorldFolders is WorldFolders for Bedrock, which keeps every world in
// worlds/, named by level-name.
func BedrockWorldFolders(dir string) ([]string, error) {
	props, err := platform.ReadBedrockProperties(filepath.Join(dir, "server.properties"))
	if err != nil {
		return nil, err
	}
	if level := platform.GetProp(props, "level-name", ""); level == ".." || strings.ContainsAny(level, `/\`) {
		return nil, apierr.Conflict("the world is kept outside the worlds folder, where a backup can't reach it; change level-name on the Advanced tab")
	}
	return []string{"worlds"}, nil
}

// WorldFolders returns the top-level folders of the server that worlds are in,
// as far as its settings say. It fails if they are outside the server's files,
// where no backup would reach them.
func WorldFolders(dir string) ([]string, error) {
	container, level, err := WorldSetting(dir)
	if err != nil {
		return nil, err
	}
	// Both the world's own path and level-name alone, whichever the server uses.
	var out []string
	for _, p := range []string{filepath.Join(container, level), filepath.Clean(level)} {
		first, _, _ := strings.Cut(filepath.ToSlash(p), "/")
		out = append(out, first)
	}
	return out, nil
}

// WorldSetting is the world container and level-name of a Java server, both
// inside the server's files.
func WorldSetting(dir string) (container, level string, err error) {
	props, err := platform.ReadProperties(filepath.Join(dir, "server.properties"))
	if err != nil {
		return "", "", err
	}
	// Java takes the last of a repeated setting, as does the reading of
	// bukkit.yml below.
	level = "world"
	for _, p := range props {
		if p.Key == "level-name" {
			level = p.Value
		}
	}
	container = "."
	b, err := os.ReadFile(filepath.Join(dir, "bukkit.yml"))
	if err == nil {
		if all := worldContainerRE.FindAllSubmatch(b, -1); all != nil {
			m := all[len(all)-1]
			if v := strings.Trim(strings.TrimSpace(string(m[1])), `"'`); v != "" {
				container = v
			}
		}
	} else if !os.IsNotExist(err) {
		return "", "", err
	}
	for _, p := range []struct{ setting, path string }{
		{"world-container in bukkit.yml", container},
		{"level-name on the Advanced tab", filepath.Join(container, level)},
	} {
		// Join drops the leading slash of an absolute name, so look for it first.
		if filepath.IsAbs(level) || strings.HasPrefix(level, "/") || !filepath.IsLocal(filepath.Clean(p.path)) {
			return "", "", apierr.Conflict("the world is kept outside the server's folder, where a backup can't reach it; change " + p.setting)
		}
	}
	return container, level, nil
}
