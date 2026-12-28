package network

// The in-game menu: a data pack with one dialog, which has a button for each
// world. Players install nothing; each button runs the proxy's /server.

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"craftwarden/internal/apierr"
	"craftwarden/internal/content"
	"craftwarden/internal/platform"
	"craftwarden/internal/server"
)

const (
	// dialogsFrom is the first Minecraft with dialogs.
	dialogsFrom = "1.21.6"
)

type menuSettings struct {
	Enabled bool   `json:"enabled"`
	Title   string `json:"title"`
	Text    string `json:"text"`
}

func defaultMenu() menuSettings {
	return menuSettings{Enabled: true, Title: "Worlds", Text: "Choose where to go."}
}

// menuIcons are the symbols a world can have, all in Minecraft's own font.
var menuIcons = []string{"", "★", "❤", "⚔", "⛏", "☠", "☀", "☂", "✿", "✦", "⚑", "♫", "⚡", "❄", "✈", "⌂"}

func menuAvailable(version string) bool { return platform.CompareVersions(version, dialogsFrom) >= 0 }

// levelFolder is the world's folder inside the server's files.
func levelFolder(dir string) (string, error) {
	container, level, err := server.WorldSetting(dir)
	if err != nil {
		return "", err
	}
	level = filepath.Join(container, level)
	if level == "." {
		return "", apierr.Conflict("change level-name on the Advanced tab: the world has to be inside the server's folder")
	}
	return level, nil
}

func removeMenu(dir string) error {
	level, err := levelFolder(dir)
	if err != nil {
		return nil // there is nowhere we could have put it
	}
	root, err := os.OpenRoot(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer root.Close()
	return root.RemoveAll(filepath.Join(level, "datapacks", content.MenuPack))
}

// dialog is the menu as Minecraft reads it.
func dialog(f *netFile) any {
	actions := []any{}
	for _, id := range f.Order {
		w := f.Worlds[id]
		if w == nil {
			continue
		}
		actions = append(actions, map[string]any{
			"label":   map[string]string{"text": strings.TrimSpace(w.Icon + " " + w.Title)},
			"tooltip": map[string]string{"text": "/server " + w.Short},
			"action":  map[string]string{"type": "minecraft:run_command", "command": "/server " + w.Short},
		})
	}
	return map[string]any{
		"type":           "minecraft:multi_action",
		"title":          map[string]string{"text": f.Menu.Title},
		"external_title": map[string]string{"text": f.Menu.Title},
		"body":           []any{map[string]any{"type": "minecraft:plain_message", "contents": map[string]string{"text": f.Menu.Text}}},
		"actions":        actions,
		"columns":        1,
		"exit_action":    map[string]any{"label": map[string]string{"translate": "gui.cancel"}},
	}
}

// writeMenu puts the menu in a world, or takes it out if it is off or this
// Minecraft has no dialogs.
func writeMenu(dir, version string, f *netFile) error {
	if err := removeMenu(dir); err != nil {
		return err
	}
	if !f.Menu.Enabled || !menuAvailable(version) {
		return nil
	}
	level, err := levelFolder(dir)
	if err != nil {
		return err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	tag := map[string]any{"values": []string{"craftwarden:worlds"}}
	for name, saved := range map[string]any{
		"pack.mcmeta": map[string]any{"pack": map[string]any{
			"description": "CraftWarden's menu of worlds", "pack_format": 80,
			"supported_formats": []int{80, 9999}, "min_format": 80, "max_format": 9999,
		}},
		"data/craftwarden/dialog/worlds.json":                    dialog(f),
		"data/minecraft/tags/dialog/quick_actions.json":          tag,
		"data/minecraft/tags/dialog/pause_screen_additions.json": tag,
	} {
		b, err := json.MarshalIndent(saved, "", "  ")
		if err != nil {
			return err
		}
		path := filepath.Join(level, "datapacks", content.MenuPack, filepath.FromSlash(name))
		if err := root.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return err
		}
		if err := root.WriteFile(path, b, 0o644); err != nil {
			return err
		}
	}
	return nil
}
