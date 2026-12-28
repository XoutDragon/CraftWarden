package main

// What is saved for a network, and the events the bridge knows. The bot token
// is kept apart from the rest, under its own key.

import (
	"maps"
	"slices"
)

// Channel is a Discord channel a network posts to.
type Channel struct {
	ID    string `json:"id,omitempty"`
	Guild string `json:"guild,omitempty"`
	Name  string `json:"name,omitempty"` // "Server / #channel", to show
}

type Bot struct {
	ID   string `json:"id"`
	App  string `json:"app"`
	Name string `json:"name"`
}

const (
	levelStatus  = "status"
	levelControl = "control"
)

// Person is someone who may use the commands, known by their Discord id only.
type Person struct {
	ID    string `json:"id"`
	Level string `json:"level"`
	Note  string `json:"note,omitempty"`
}

// Setting is what an admin changed about a built-in event.
type Setting struct {
	On      bool    `json:"on"`
	Channel Channel `json:"channel"` // zero for the world's own
	Text    string  `json:"text"`
}

// Custom is an event an admin added: a pattern over console lines.
type Custom struct {
	ID      string  `json:"id"`
	Name    string  `json:"name"`
	Pattern string  `json:"pattern"`
	Text    string  `json:"text"`
	On      bool    `json:"on"`
	Channel Channel `json:"channel"`
	// Typed lets it match lines that are what a player typed, such as chat.
	Typed bool `json:"typed,omitempty"`
}

type Config struct {
	Bot     Bot                `json:"bot"`
	Channel Channel            `json:"channel"`
	Worlds  map[string]Channel `json:"worlds,omitempty"` // server id → its own channel
	People  []Person           `json:"people,omitempty"`
	Events  map[string]Setting `json:"events,omitempty"`
	Custom  []Custom           `json:"custom,omitempty"`
}

func (c Config) clone() Config {
	c.Worlds = maps.Clone(c.Worlds)
	c.People = slices.Clone(c.People)
	c.Events = maps.Clone(c.Events)
	c.Custom = slices.Clone(c.Custom)
	return c
}

type eventKind struct {
	ID, Name, Text string
	On             bool
	Placeholders   []string
}

var eventKinds = []eventKind{
	{"chat", "Chat", "**{player}**: {message}", true, []string{"player", "message", "server"}},
	{"join", "Player joined", "➕ **{player}** joined the game", true, []string{"player", "server"}},
	{"leave", "Player left", "➖ **{player}** left the game", true, []string{"player", "server"}},
	{"move", "Player changed worlds", "➡️ **{player}** went to {server}", true, []string{"player", "server", "from"}},
	{"death", "Player died", "💀 {message}", true, []string{"player", "message", "server"}},
	{"advancement", "Advancement", "🏆 **{player}** earned **{title}**", true, []string{"player", "title", "server"}},
	{"start", "Server started", "🟢 The server is up", true, []string{"server"}},
	{"stop", "Server stopped", "🔴 The server stopped", true, []string{"server", "message"}},
	{"crash", "Server crashed", "💥 The server crashed", true, []string{"server", "message"}},
	{"backup", "Backup finished", "💾 Backup {result}", false, []string{"server", "result", "message"}},
	{"update", "Update finished", "⬆️ Update {result}, now on {version}", false, []string{"server", "result", "version", "message"}},
}

func kindOf(id string) (eventKind, bool) {
	i := slices.IndexFunc(eventKinds, func(k eventKind) bool { return k.ID == id })
	if i < 0 {
		return eventKind{}, false
	}
	return eventKinds[i], true
}

func (c Config) setting(k eventKind) Setting {
	if s, ok := c.Events[k.ID]; ok {
		return s
	}
	return Setting{On: k.On, Text: k.Text}
}

// channelFor is where a world's chat and events go unless an event says
// otherwise, and where its commands are typed.
func (c Config) channelFor(server string) Channel {
	if ch, ok := c.Worlds[server]; ok && ch.ID != "" {
		return ch
	}
	return c.Channel
}

// claims lists every channel the network uses with the worlds it has now. The
// channel of a world that left is kept, but is free for others.
func (c Config) claims(worlds map[string]bool) []string {
	ids := []string{c.Channel.ID}
	for server, ch := range c.Worlds {
		if worlds[server] {
			ids = append(ids, ch.ID)
		}
	}
	for _, s := range c.Events {
		ids = append(ids, s.Channel.ID)
	}
	for _, e := range c.Custom {
		ids = append(ids, e.Channel.ID)
	}
	return slices.DeleteFunc(ids, func(id string) bool { return id == "" })
}

func sortedKeys[V any](m map[string]V) []string { return slices.Sorted(maps.Keys(m)) }
