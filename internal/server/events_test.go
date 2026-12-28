package server

import (
	"slices"
	"testing"

	"craftwarden/internal/platform"
	"craftwarden/pluginkit"
)

// What the servers print is followed by the panel itself, and by plugins'
// events.
var (
	javaConsole    = platform.JavaEdition{}.Console()
	bedrockConsole = (&platform.BedrockServer{}).Console()
)

// Lines from real vanilla, Paper and Fabric 1.21.8 servers, the NeoForge form
// of the same, and Bedrock's.
func TestPluginEventsFromConsoleLines(t *testing.T) {
	prefixes := []string{
		"[14:44:11] [Server thread/INFO]: ",                                         // vanilla and Fabric
		"[14:43:00 INFO]: ",                                                         // Paper
		"[14:44:11] [Server thread/INFO] [minecraft/MinecraftServer]: ",             // NeoForge
		"[14:44:11] [Server thread/INFO] [net.minecraft.server.MinecraftServer/]: ", // Forge
	}
	online := []string{"Steve", ".Alex"}
	for _, prefix := range prefixes {
		for rest, event := range map[string]pluginkit.Event{
			"<Steve> hello":                                       {Type: "chat", Player: "Steve", Message: "hello"},
			"[Not Secure] <Steve> hello":                          {Type: "chat", Player: "Steve", Message: "hello"},
			"<.Alex> hi":                                          {Type: "chat", Player: ".Alex", Message: "hi"},
			"Steve drowned":                                       {Type: "death", Player: "Steve", Message: "Steve drowned"},
			".Alex was slain by Zombie":                           {Type: "death", Player: ".Alex", Message: ".Alex was slain by Zombie"},
			"Steve has made the advancement [Stone Age]":          {Type: "advancement", Player: "Steve", Title: "Stone Age"},
			"Steve has completed the challenge [A Balanced Diet]": {Type: "advancement", Player: "Steve", Title: "A Balanced Diet"},
			"Steve has reached the goal [Cover Me]":               {Type: "advancement", Player: "Steve", Title: "Cover Me"},
			// Chat that imitates other events is only chat.
			"[Not Secure] <Steve> Alex joined the game": {Type: "chat", Player: "Steve", Message: "Alex joined the game"},
			"[Not Secure] <Steve> Steve drowned":        {Type: "chat", Player: "Steve", Message: "Steve drowned"},
			"[Not Secure] <Steve> " + prefix + "Steve was slain by Notch": {Type: "chat", Player: "Steve",
				Message: prefix + "Steve was slain by Notch"},
			"[Not Secure] <Steve> Alex has made the advancement [Stone Age]": {Type: "chat", Player: "Steve",
				Message: "Alex has made the advancement [Stone Age]"},
		} {
			got, ok := lineEvent(prefix+rest, online)
			if !ok || got != event {
				t.Errorf("%q: %+v %v", prefix+rest, got, ok)
			}
		}
		for _, rest := range []string{
			"Herobrine drowned",           // not online
			"* Steve was slain by Zombie", // /me
			"Steve issued server command: /me was slain by Zombie",
			"Steve lost connection: Disconnected",
			"Steve joined the game",
			"Steve diedx",
			"[Server] Steve drowned",
		} {
			if got, ok := lineEvent(prefix+rest, online); ok {
				t.Errorf("%q: %+v", prefix+rest, got)
			}
		}
		if m := javaConsole.Joined.FindStringSubmatch(prefix + "Steve joined the game"); m == nil || m[1] != "Steve" {
			t.Errorf("%q: no join", prefix)
		}
		for _, chat := range []string{"<Steve> Alex joined the game", "<Steve> " + prefix + "Alex joined the game"} {
			if javaConsole.Joined.MatchString(prefix+chat) || javaConsole.Left.MatchString(prefix+chat) {
				t.Errorf("%q passed for a join", prefix+chat)
			}
		}
	}
	bedrock := "[2026-12-25 20:48:38:458 INFO] Player connected: Big Steve, xuid: 2535400000000000"
	if m := bedrockConsole.Joined.FindStringSubmatch(bedrock); m == nil || m[1] != "Big Steve" {
		t.Error("no Bedrock join")
	}
	if events := EventsOf(platform.KindBedrock); slices.Contains(events, "chat") || !slices.Contains(events, "join") {
		t.Errorf("Bedrock reports %v", events)
	}
}

// Lines from a real 26.4.1 server, which puts "System chat:" before what it
// tells the players. It printed the chat lines for a player who typed them.
func TestMinecraft264Lines(t *testing.T) {
	const pre = "[16:22:22] [Server thread/INFO]: "
	if m := javaConsole.Joined.FindStringSubmatch(pre + "System chat: Steve joined the game"); m == nil || m[1] != "Steve" {
		t.Error("no join")
	}
	if m := javaConsole.Left.FindStringSubmatch(pre + "System chat: Steve left the game"); m == nil || m[1] != "Steve" {
		t.Error("no leave")
	}
	if !javaConsole.Stopping.MatchString(pre + "Stopping server") {
		t.Error("no stop")
	}
	for line, want := range map[string]pluginkit.Event{
		"[Not Secure] <Steve> hello from the client":                       {Type: EventChat, Player: "Steve", Message: "hello from the client"},
		"System chat: Steve has made the advancement [Stone Age]":          {Type: EventAdvancement, Player: "Steve", Title: "Stone Age"},
		"System chat: Steve has completed the challenge [A Balanced Diet]": {Type: EventAdvancement, Player: "Steve", Title: "A Balanced Diet"},
		"System chat: Steve drowned":                                       {Type: EventDeath, Player: "Steve", Message: "Steve drowned"},
	} {
		if got, ok := lineEvent(pre+line, []string{"Steve"}); !ok || got != want {
			t.Errorf("%q: %+v %v", line, got, ok)
		}
	}
	for _, typed := range []string{
		"[Not Secure] <Steve> System chat: Alex joined the game",
		"<Steve> System chat: Alex joined the game",
		"[Not Secure] * Steve joined the game",
		"[Not Secure] [Server] System chat: Alex joined the game",
		"<Steve> " + pre + "System chat: Alex joined the game",
	} {
		line := pre + typed
		if javaConsole.Joined.MatchString(line) || javaConsole.Left.MatchString(line) {
			t.Errorf("%q passed for a join or leave", typed)
		}
		if e, ok := lineEvent(line, []string{"Steve", "Alex"}); ok && e.Type != EventChat {
			t.Errorf("%q passed for %s", typed, e.Type)
		}
	}
}
