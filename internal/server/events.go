package server

// What happens on a server, as the same events for every type of server, so
// plugins don't have to read consoles.

import (
	"regexp"
	"slices"
	"strings"

	"craftwarden/internal/platform"
	"craftwarden/pluginkit"
)

const (
	EventChat        = "chat"
	EventJoin        = "join"
	EventLeave       = "leave"
	EventDeath       = "death"
	EventAdvancement = "advancement"
	EventStart       = "start"
	EventStop        = "stop"
	EventCrash       = "crash"
	EventBackup      = "backup"
	EventUpdate      = "update"
	EventConsole     = "console"
	EventMove        = "move" // from one world of a network to another
)

var EventTypes = []string{EventMove, EventChat, EventJoin, EventLeave, EventDeath, EventAdvancement,
	EventStart, EventStop, EventCrash, EventBackup, EventUpdate}

// EventsOf lists what a type of server can report. The Bedrock server
// prints no chat, deaths or advancements.
func EventsOf(kind string) []string {
	out := slices.Clone(EventTypes)
	if kind == platform.KindBedrock {
		out = slices.DeleteFunc(out, func(t string) bool { return t == EventChat || t == EventDeath || t == EventAdvancement })
	}
	return append(out, EventConsole)
}

// These start at the start of the line, after the log prefix, so that nothing
// a player types in chat can pass for them.
var (
	chatRE        = regexp.MustCompile(platform.LineStart + `(?:\[Not Secure\] )?<([^<>]{1,48})> (.*)$`)
	advancementRE = regexp.MustCompile(platform.ToPlayers + `(\.?\w{1,16}) has (?:made the advancement|completed the challenge|reached the goal) \[(.+)\]$`)
	saidRE        = regexp.MustCompile(platform.ToPlayers + `((\.?\w{1,16}) (.+))$`)
)

// deathPhrases are how Minecraft's death messages go on after the name, from
// the death.* lines of the English language file of 1.21.4, 1.21.8 and 26.4.1.
var deathPhrases = []string{
	"blew up", "burned to death", "didn't want to live in the same world as", "died",
	"discovered the floor was lava", "drowned", "experienced kinetic energy", "fell from a high place",
	"fell off a ladder", "fell off scaffolding", "fell off some twisting vines", "fell off some vines",
	"fell off some weeping vines", "fell out of the world", "fell too far and was finished by",
	"fell while climbing", "froze to death", "hit the ground too hard", "left the confines of this world",
	"starved to death", "suffocated in a wall", "tried to swim in lava",
	"walked into a cactus while trying to escape", "walked into fire while fighting",
	"walked into the danger zone due to", "was blown up by", "was burned to a crisp while fighting",
	"was doomed to fall", "was fireballed by", "was frozen to death by", "was impaled by",
	"was impaled on a stalagmite", "was killed", "was obliterated by a sonically-charged shriek",
	"was poked to death by a sweet berry bush", "was pricked to death", "was pummeled by",
	"was roasted in dragon's breath", "was shot by", "was skewered by a falling stalactite", "was slain by",
	"was smashed by", "was speared by", "was squashed by", "was squished too much", "was struck by lightning",
	"was stung to death", "went off with a bang", "went up in flames", "withered away",
}

// lineEvent reads chat, a death or an advancement from a Java console line.
// online lists the players, one of whom a death has to start with.
func lineEvent(line string, online []string) (pluginkit.Event, bool) {
	if m := chatRE.FindStringSubmatch(line); m != nil {
		return pluginkit.Event{Type: EventChat, Player: m[1], Message: m[2]}, true
	}
	if m := advancementRE.FindStringSubmatch(line); m != nil {
		return pluginkit.Event{Type: EventAdvancement, Player: m[1], Title: m[2]}, true
	}
	if m := saidRE.FindStringSubmatch(line); m != nil && slices.Contains(online, m[2]) {
		for _, phrase := range deathPhrases {
			rest, found := strings.CutPrefix(m[3], phrase)
			if found && (rest == "" || rest[0] == ' ') {
				return pluginkit.Event{Type: EventDeath, Player: m[2], Message: m[1]}, true
			}
		}
	}
	return pluginkit.Event{}, false
}
