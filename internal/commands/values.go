package commands

import (
	"regexp"
	"slices"
	"strings"
)

// Minecraft's usages name an argument but don't say what may stand there. For
// the names below, CraftWarden knows.

// sample stands for an argument when Minecraft is asked what comes after it.
// "1" is read as a number, a name and a coordinate.
func sample(name string) string {
	switch name = strings.ToLower(name); namedIDs[name] {
	case "block", "item":
		return "stone"
	case "entity":
		return "pig"
	}
	if fixed := fixedValues[name]; len(fixed) > 0 {
		return fixed[0]
	}
	return "1"
}

var modes = []string{"survival", "creative", "adventure", "spectator"}

var fixedValues = map[string][]string{
	"gamemode":     modes,
	"mode":         modes,
	"dimension":    {"overworld", "the_nether", "the_end"},
	"anchor":       {"eyes", "feet"},
	"respectteams": {"true", "false"},
}

// namedIDs are the arguments that take an id, and which kind of it.
var namedIDs = map[string]string{
	"item": "item", "block": "block", "filter": "block", "entity": "entity", "effect": "effect",
	"enchantment": "enchantment", "biome": "biome", "structure": "structure", "damagetype": "damage_type",
	"advancement": "advancement", "recipe": "recipe", "loot_table": "loot_table",
}

var (
	playerArguments = []string{"target", "targets", "player", "players", "member", "members"}
	// These take players by name; everyone at once is hardly meant.
	byName = []string{"ban", "ban-ip", "deop", "kick", "op", "whitelist", "allowlist"}
	// numberRules are the game rules that are not on or off.
	numberRules = regexp.MustCompile(`(?i)max|radius|speed|delay|percentage|height|limit`)
)

// world is what is known of a server besides its commands.
type world struct {
	players  []string
	commands []string
	ids      func(kind string) []string
	paged    bool
}

// values are what can stand for an argument, as far as CraftWarden knows. typed
// is what comes before it.
func (w world) values(command string, typed []string, c choice) []string {
	name := strings.ToLower(c.text)
	if _, plain, ok := strings.Cut(command, ":"); ok { // as in minecraft:give
		command = plain
	}
	player := slices.Contains(playerArguments, name) || c.kind == "target" ||
		name == "destination" && (command == "teleport" || command == "tp")
	switch {
	case command == "pardon" || command == "pardon-ip":
		return nil // these are not online
	case command == "help" && name == "command":
		return w.commands
	case c.kind == "Boolean",
		command == "gamerule" && name == "value" && c.kind == "" && !numberRules.MatchString(typed[len(typed)-1]):
		return []string{"true", "false"}
	case name == "args":
		// What a plugin takes is not known, but most take players somewhere, and
		// Paper itself offers them when a plugin has no answer of its own.
		return w.names()
	case player && slices.Contains(byName, command):
		return w.names()
	case player:
		return append(w.names(), "@a", "@e", "@p", "@r")
	case fixedValues[name] != nil:
		return fixedValues[name]
	case namedIDs[name] != "" && !w.paged:
		return w.ids(namedIDs[name])
	}
	return nil
}

func (w world) names() []string {
	var out []string
	for _, p := range w.players {
		if strings.Contains(p, " ") {
			p = `"` + p + `"`
		}
		out = append(out, p)
	}
	return out
}
