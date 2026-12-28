package main

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"craftwarden/pluginkit"
)

func message(channel, user, name, content string) map[string]any {
	return map[string]any{"type": 0, "channel_id": channel, "content": content,
		"author": map[string]any{"id": user, "username": name}}
}

var interactions int

func command(channel, user, name string) map[string]any {
	interactions++
	return map[string]any{"id": fmt.Sprintf("5000000000000%05d", interactions), "token": fmt.Sprintf("tok-%d", interactions),
		"type": 2, "channel_id": channel, "data": map[string]any{"name": name},
		"member": map[string]any{"user": map[string]any{"id": user, "username": "x"}}}
}

func click(channel, user, custom string) map[string]any {
	i := command(channel, user, "")
	i["type"], i["data"] = 3, map[string]any{"custom_id": custom}
	return i
}

// answerTo waits for what a person was told.
func answerTo(t *testing.T, f *fakeDiscord, i map[string]any) (first, last string, private bool) {
	t.Helper()
	id, token := i["id"].(string), i["token"].(string)
	var content string
	until(t, "an answer", func() bool {
		calls := f.find("POST", "/interactions/"+id+"/")
		if len(calls) == 0 {
			return false
		}
		data, _ := calls[0].body["data"].(map[string]any)
		first, _ = data["content"].(string)
		flags, _ := data["flags"].(float64)
		private = int(flags)&flagPrivate != 0
		kind, _ := calls[0].body["type"].(float64)
		if kind == answerNow {
			content = first
			return true
		}
		edits := f.find("PATCH", "/webhooks/"+appID+"/"+token+"/")
		if len(edits) == 0 {
			return false
		}
		content, _ = edits[0].body["content"].(string)
		return true
	})
	return first, content, private
}

func TestSetupAndEvents(t *testing.T) {
	f, p := newFakeDiscord(t), newFakePanel()
	b := start(t, p)
	setUp(t, b, p, "s1", "n1", "Survival", chanA)
	until(t, "commands", func() bool { return len(f.find("PUT", "/applications/"+appID+"/guilds/"+guildID)) > 0 })
	if names := f.find("PUT", "/applications/")[0].list; len(names) != 5 {
		t.Fatal(names)
	}

	// The token is stored, and never shown again.
	if string(p.storage["n1/token"]) != `"`+goodToken+`"` || strings.Contains(string(p.storage["n1/config"]), goodToken) {
		t.Fatal(string(p.storage["n1/config"]))
	}
	for _, view := range []string{"setup", "events", "people"} {
		page, err := b.page("n1", view)
		if err != nil {
			t.Fatal(err)
		}
		shown, _ := json.Marshal(page)
		if strings.Contains(string(shown), goodToken) {
			t.Fatal("the token is on the " + view + " page")
		}
	}

	yes, no := true, false
	for _, e := range []pluginkit.Event{
		{Type: "chat", Player: "Steve", Message: "@everyone **hi** \"} [x](http://a) <@400000000000000001> \n# big"},
		{Type: "join", Player: "Under_Score"},
		{Type: "leave", Player: "Steve"},
		{Type: "death", Player: "Steve", Message: "Steve was slain by Zombie"},
		{Type: "advancement", Player: "Steve", Title: "Stone Age"},
		{Type: "start"}, {Type: "stop", Message: "The server stopped."}, {Type: "crash", Message: "C:\\secret"},
		{Type: "backup", OK: &yes}, {Type: "update", OK: &no, Version: "26.4"},
	} {
		e.Server, e.Network = "s1", "n1"
		b.event(e)
	}
	until(t, "the crash", func() bool { return strings.Contains(f.sentText(chanA), "crashed") })
	got := f.sentText(chanA)
	for _, want := range []string{
		`**Steve**: @` + "\u200b" + `everyone \*\*hi\*\* "} \[x\]\(http://a\) \<@` + "\u200b" + `400000000000000001\>  # big`,
		`**Under\_Score** joined the game`, "**Steve** left the game", "💀 Steve was slain by Zombie",
		"**Steve** earned **Stone Age**", "The server is up", "The server stopped", "The server crashed",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
	// Off until turned on, and a crash's reason isn't sent unless asked for.
	if strings.Contains(got, "Backup") || strings.Contains(got, "Update") || strings.Contains(got, "secret") || strings.Contains(got, "[Survival") {
		t.Error(got)
	}

	ok(t, b, "n1", "event-toggle", map[string]any{"key": "backup"})
	ok(t, b, "n1", "event-save", map[string]any{"on:update": true, "text:update": "{server}: {result} {version}", "channel:update": chanC})
	ok(t, b, "n1", "event-toggle", map[string]any{"key": "chat"})
	if out := act(t, b, "n1", "event-save", map[string]any{"on:join": true, "text:join": "{player} {title}", "channel:join": ""}); out.Error == nil || out.Error.Field != "text:join" {
		t.Fatal("an unknown placeholder was taken", out.Error)
	}
	b.event(pluginkit.Event{Type: "chat", Server: "s1", Network: "n1", Player: "Steve", Message: "unheard"})
	b.event(pluginkit.Event{Type: "backup", Server: "s1", Network: "n1", OK: &yes})
	b.event(pluginkit.Event{Type: "update", Server: "s1", Network: "n1", OK: &no, Version: "26.4"})
	until(t, "the update", func() bool { return len(f.sent(chanC)) > 0 })
	until(t, "the backup", func() bool { return strings.Contains(f.sentText(chanA), "Backup finished") })
	if f.sent(chanC)[0] != "Survival: failed 26.4" || strings.Contains(f.sentText(chanA), "unheard") {
		t.Fatal(f.sent(chanC), f.sentText(chanA))
	}

	// A burst is joined into few messages, and a rate limit is waited out.
	before := len(f.sent(chanA))
	f.mu.Lock()
	f.limit = 1
	f.mu.Unlock()
	for i := range 60 {
		b.event(pluginkit.Event{Type: "join", Server: "s1", Network: "n1", Player: fmt.Sprintf("p%02d", i)})
	}
	until(t, "the burst", func() bool { return strings.Contains(f.sentText(chanA), "p59") })
	if n := len(f.sent(chanA)) - before; n > 3 || !strings.Contains(f.sentText(chanA), "p00") {
		t.Fatal(n, "messages")
	}
}

func TestDiscordIntoGame(t *testing.T) {
	f, p := newFakeDiscord(t), newFakePanel()
	b := start(t, p)
	setUp(t, b, p, "s1", "n1", "Survival", chanA)

	f.dispatch("MESSAGE_CREATE", message(chanB, alice, "Alice", "not this channel"))
	bot := message(chanA, alice, "Robot", "from a bot")
	bot["author"] = map[string]any{"id": alice, "username": "Robot", "bot": true}
	f.dispatch("MESSAGE_CREATE", bot)
	hook := message(chanA, alice, "Hook", "from a webhook")
	hook["webhook_id"] = "9"
	f.dispatch("MESSAGE_CREATE", hook)
	m := message(chanA, alice, "Alice", "@everyone \"} \n/op me §4 <@400000000000000002> <#"+chanB+"> <:creeper:1234567890>")
	m["mentions"] = []any{map[string]any{"id": viewer, "username": "bob", "member": map[string]any{"nick": "Bobby"}}}
	m["attachments"] = []any{map[string]any{}}
	f.dispatch("MESSAGE_CREATE", m)
	f.dispatch("MESSAGE_CREATE", message(chanA, alice, "Alice", strings.Repeat("long ", 200)))
	until(t, "both messages", func() bool { return len(p.made("message.send")) >= 2 })
	sent := p.made("message.send")
	if len(sent) != 2 {
		t.Fatal(sent)
	}
	text := func(i int) (out string) {
		for _, part := range sent[i].params["parts"].([]any) {
			out += part.(map[string]any)["text"].(string)
		}
		return out
	}
	if want := "[Discord] Alice: @everyone \"}  /op me 4 @Bobby #creative :creeper: [attachment]"; text(0) != want {
		t.Fatalf("%q", text(0))
	}
	if n := len([]rune(text(1))); n != maxGameText {
		t.Fatal(n)
	}
	// Once everyone has left, the game isn't told what no one would see.
	b.event(pluginkit.Event{Type: "join", Server: "s1", Network: "n1", Player: "Steve"})
	b.event(pluginkit.Event{Type: "leave", Server: "s1", Network: "n1", Player: "Steve"})
	f.dispatch("MESSAGE_CREATE", message(chanA, alice, "Alice", "anyone?"))
	time.Sleep(100 * time.Millisecond)
	if n := len(p.made("message.send")); n != 2 {
		t.Fatal("sent to an empty server", n)
	}
	// Only message.send: nothing typed in Discord reaches the console.
	if len(p.made("servers.command")) != 0 {
		t.Fatal("a command was run")
	}
}

func TestCommandsAndWhoMayUseThem(t *testing.T) {
	f, p := newFakeDiscord(t), newFakePanel()
	b := start(t, p)
	setUp(t, b, p, "s1", "n1", "Survival", chanA)
	// A second network on the same bot, with its own list.
	p.add("s2", "n2", "Creative")
	b.added("s2", "n2")
	page, _ := b.page("n2", "setup")
	if shown, _ := json.Marshal(page); !strings.Contains(string(shown), "Warden") || strings.Contains(string(shown), goodToken) {
		t.Fatal("the other bot isn't offered by name only")
	}
	ok(t, b, "n2", "use", map[string]any{"bot": botID})
	if out := act(t, b, "n2", "channels", map[string]any{"channel": chanA}); out.Error == nil {
		t.Fatal("two networks share a channel")
	}
	ok(t, b, "n2", "channels", map[string]any{"channel": chanB})
	ok(t, b, "n1", "person-add", map[string]any{"id": alice, "level": "control"})
	ok(t, b, "n1", "person-add", map[string]any{"id": viewer, "level": "status"})
	if out := act(t, b, "n1", "person-add", map[string]any{"id": "Alice", "level": "control"}); out.Error == nil {
		t.Fatal("a name was taken for an id")
	}
	p.worlds["s1"].Players = []string{"Steve", "A_b"}
	b.mu.Lock()
	clear(b.worlds) // as a join would
	b.mu.Unlock()

	ask := func(i map[string]any) (string, bool) {
		f.dispatch("INTERACTION_CREATE", i)
		_, last, private := answerTo(t, f, i)
		return last, private
	}
	if got, _ := ask(command(chanA, viewer, "players")); got != `**Survival** (2/20 players): Steve, A\_b` {
		t.Fatal(got)
	}
	if got, _ := ask(command(chanA, viewer, "status")); !strings.Contains(got, "running, 2/20 players") {
		t.Fatal(got)
	}
	for _, name := range []string{"status", "players", "start", "stop", "restart"} {
		for _, i := range []map[string]any{command(chanA, stranger, name), command(chanB, alice, name), command(chanC, alice, name)} {
			if got, private := ask(i); !private || !strings.Contains(got, "list") && !strings.Contains(got, "linked") {
				t.Fatal(name, got, private)
			}
		}
	}
	for _, name := range []string{"start", "stop", "restart"} {
		if got, private := ask(command(chanA, viewer, name)); !private || !strings.Contains(got, "not start or stop") {
			t.Fatal(got)
		}
		if got, private := ask(click(chanA, viewer, "cw:"+name+":s1")); !private || !strings.Contains(got, "not start or stop") {
			t.Fatal(got)
		}
	}
	// A button can't name a world the channel doesn't have.
	if got, _ := ask(click(chanA, alice, "cw:stop:s2")); !strings.Contains(got, "isn't linked") {
		t.Fatal(got)
	}
	if n := len(p.made("servers.st")) + len(p.made("servers.restart")); n != 0 {
		t.Fatal("something was controlled", p.made("servers."))
	}
	if got, _ := ask(command(chanA, alice, "stop")); got != "**Survival**: stopping" {
		t.Fatal(got)
	}
	if c := p.made("servers.stop"); len(c) != 1 || c[0].params["server"] != "s1" || c[0].params["by"] != "Discord "+alice {
		t.Fatal(c)
	}
	if got, _ := ask(command(chanA, alice, "start")); got != "**Survival**: not done, the server is already running" {
		t.Fatal(got)
	}
}

func TestTwoWorldsOneJoiningAndLeaving(t *testing.T) {
	f, p := newFakeDiscord(t), newFakePanel()
	b := start(t, p)
	setUp(t, b, p, "s1", "n1", "Survival", chanA)
	ok(t, b, "n1", "person-add", map[string]any{"id": alice, "level": "control"})

	p.add("s2", "n1", "Sky [block]")
	p.worlds["s2"].Players = []string{"Steve"}
	b.added("s2", "n1")
	b.event(pluginkit.Event{Type: "join", Server: "s2", Network: "n1", Player: "Steve"})
	until(t, "a named message", func() bool { return strings.Contains(f.sentText(chanA), `\[Sky \[block\]\] ➕ **Steve**`) })
	f.dispatch("MESSAGE_CREATE", message(chanA, alice, "Alice", "hello both"))
	until(t, "both worlds", func() bool { return len(p.made("message.send")) == 2 })

	i := command(chanA, alice, "restart")
	f.dispatch("INTERACTION_CREATE", i)
	if first, _, private := answerTo(t, f, i); first != "Which server?" || !private || len(p.made("servers.restart")) != 0 {
		t.Fatal(first, private)
	}
	i = click(chanA, alice, "cw:restart:all")
	f.dispatch("INTERACTION_CREATE", i)
	if _, last, _ := answerTo(t, f, i); strings.Count(last, "restarting") != 2 {
		t.Fatal(last)
	}

	// Changing worlds is one message, which names where the player went.
	sofar := len(f.sent(chanA))
	b.event(pluginkit.Event{Type: "move", Server: "s2", From: "s1", Network: "n1", Player: "Mover"})
	until(t, "one message", func() bool { return strings.Contains(f.sentText(chanA), "Mover") })
	if got := f.sent(chanA)[sofar:]; len(got) != 1 || got[0] != `➡️ **Mover** went to Sky \[block\]` {
		t.Fatalf("%q", got)
	}

	// With a channel of its own, a world has no name in front.
	ok(t, b, "n1", "channels", map[string]any{"channel": chanA, "world:s1": "", "world:s2": chanB})
	b.event(pluginkit.Event{Type: "join", Server: "s2", Network: "n1", Player: "Alex"})
	until(t, "its own channel", func() bool { return strings.Contains(f.sentText(chanB), "Alex") })
	if f.sent(chanB)[0] != "➕ **Alex** joined the game" {
		t.Fatal(f.sent(chanB))
	}
	i = command(chanB, alice, "stop")
	f.dispatch("INTERACTION_CREATE", i)
	answerTo(t, f, i)
	if c := p.made("servers.stop"); len(c) != 1 || c[0].params["server"] != "s2" {
		t.Fatal(c)
	}

	b.removed("s2", "n1")
	before := len(p.made("message.send"))
	f.dispatch("MESSAGE_CREATE", message(chanB, alice, "Alice", "anyone?"))
	f.dispatch("MESSAGE_CREATE", message(chanA, alice, "Alice", "one world"))
	until(t, "one world", func() bool { return len(p.made("message.send")) > before })
	time.Sleep(50 * time.Millisecond)
	if c := p.made("message.send"); len(c) != before+1 || c[before].params["server"] != "s1" {
		t.Fatal(c[before:])
	}
	b.event(pluginkit.Event{Type: "join", Server: "s1", Network: "n1", Player: "Notch"})
	until(t, "no name", func() bool {
		return strings.HasSuffix(f.sentText(chanA), "➕ **Notch** joined the game") && !strings.Contains(f.sent(chanA)[len(f.sent(chanA))-1], "Survival")
	})

	// The last world gone, the bot is disconnected.
	b.removed("s1", "n1")
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.bots) != 0 {
		t.Fatal("the bot is still connected")
	}
}

func TestGateway(t *testing.T) {
	f, p := newFakeDiscord(t), newFakePanel()
	b := start(t, p)
	setUp(t, b, p, "s1", "n1", "Survival", chanA)
	count := func() int {
		f.mu.Lock()
		defer f.mu.Unlock()
		return len(f.hellos)
	}
	hello := func(i int) map[string]any {
		f.mu.Lock()
		defer f.mu.Unlock()
		return f.hellos[i]
	}
	if hello(0)["token"] != goodToken || int(hello(0)["intents"].(float64)) != intentGuildMessages|intentMessageContent {
		t.Fatal(hello(0))
	}
	until(t, "heartbeats", func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		beats := 0
		for _, op := range f.ops {
			if op == opHeartbeat {
				beats++
			}
		}
		return beats >= 2
	})
	// A dropped connection is resumed, from the last number seen.
	f.dispatch("MESSAGE_CREATE", message(chanA, alice, "Alice", "before"))
	until(t, "the message", func() bool { return len(p.made("message.send")) == 1 })
	_ = f.current().CloseNow()
	until(t, "a resume", func() bool { return count() == 2 })
	if hello(1)["session_id"] != "session-1" || hello(1)["seq"].(float64) != 11 {
		t.Fatal(hello(1))
	}
	ready(t, b)
	// Asked to start over.
	raw, _ := json.Marshal(map[string]any{"op": opInvalidSession, "d": false})
	_ = f.current().Write(t.Context(), 1, raw)
	until(t, "identifying again", func() bool { return count() == 3 })
	if hello(2)["intents"] == nil {
		t.Fatal(hello(2))
	}
	ready(t, b)

	// Message Content off: connected without it, and the page says so.
	f.mu.Lock()
	f.contents = false
	f.mu.Unlock()
	ok(t, b, "n1", "reconnect", nil)
	until(t, "without content", func() bool {
		n := count()
		return int(hello(n - 1)["intents"].(float64)) == intentGuildMessages
	})
	ready(t, b)
	page, _ := b.page("n1", "setup")
	if shown, _ := json.Marshal(page); !strings.Contains(string(shown), "Message Content is off") {
		t.Fatal(string(shown))
	}
	b.event(pluginkit.Event{Type: "start", Server: "s1", Network: "n1"})
	until(t, "events still sent", func() bool { return len(f.sent(chanA)) > 0 })

	// A rejected token is not tried again and again.
	before := count()
	_ = f.current().Close(closeBadToken, "Authentication failed.")
	time.Sleep(200 * time.Millisecond)
	if count() != before {
		t.Fatal("tried again")
	}
	page, _ = b.page("n1", "setup")
	if shown, _ := json.Marshal(page); !strings.Contains(string(shown), "rejected the bot token") {
		t.Fatal(string(shown))
	}
	if out := act(t, b, "n1", "connect", map[string]any{"token": "wrong.token.aaaaaaaaaaaaaaaaaaaaaaaa"}); out.Error == nil {
		t.Fatal("a wrong token was taken")
	}
	ok(t, b, "n1", "connect", map[string]any{"token": newToken})
	ready(t, b)
}

func TestAddedEvent(t *testing.T) {
	f, p := newFakeDiscord(t), newFakePanel()
	b := start(t, p)
	setUp(t, b, p, "s1", "n1", "Survival", chanA)
	line := "[12:00:00] [Server thread/INFO]: Steve lost connection: Timed out"
	p.lines["s1"] = []string{
		"[12:00:00] [Server thread/INFO]: <Alex> Steve lost connection: lol",
		"\tat java.base/java.lang.Thread.run",
		line,
		"[12:00:05 INFO]: Alex lost connection: Disconnected",
	}
	ok(t, b, "n1", "add-start", nil)
	ok(t, b, "n1", "add-line", map[string]any{"line": line})
	draft := b.nets["n1"].ui.adding
	if draft.custom.Pattern != "{player} lost connection: {reason}" {
		t.Fatal(draft.custom.Pattern)
	}
	form := map[string]any{"name:" + draft.id: "Lost", "pattern:" + draft.id: draft.custom.Pattern,
		"text:" + draft.id: "{player} dropped: {reason} {nope}", "typed:" + draft.id: false, "channel:" + draft.id: ""}
	if out := act(t, b, "n1", "add-save", form); out.Error == nil || out.Error.Field != "text:"+draft.id {
		t.Fatal("an unknown placeholder was taken")
	}
	form["text:"+draft.id] = "{player} dropped: {reason}"
	form["pattern:"+draft.id] = "{player}"
	if out := act(t, b, "n1", "add-save", form); out.Error == nil || out.Error.Field != "pattern:"+draft.id {
		t.Fatal("a pattern of only a placeholder was taken")
	}
	form["pattern:"+draft.id], form["text:"+draft.id] = draft.custom.Pattern, "{player} dropped: {reason}"
	ok(t, b, "n1", "add-save", form) // the preview
	page, _ := b.page("n1", "events")
	shown, _ := json.Marshal(page)
	for _, want := range []string{"Sends: Steve dropped: Timed out", "Sends: Alex dropped: Disconnected", "Save event"} {
		if !strings.Contains(string(shown), want) {
			t.Fatal(want, string(shown))
		}
	}
	if strings.Contains(string(shown), "dropped: lol") {
		t.Fatal("chat matched")
	}
	ok(t, b, "n1", "add-save", form) // the save
	if len(b.nets["n1"].cfg.Custom) != 1 || b.nets["n1"].ui.adding != nil {
		t.Fatal("not saved")
	}
	subscribed := p.made("events.subscribe")
	if subscribed[len(subscribed)-1].params["console"] != true {
		t.Fatal("console lines weren't asked for")
	}
	// At most one a gap, and the rest counted.
	for range 5 {
		b.event(pluginkit.Event{Type: "console", Server: "s1", Network: "n1", Line: line})
	}
	b.event(pluginkit.Event{Type: "console", Server: "s1", Network: "n1", Line: "[12:00:00] [Server thread/INFO]: <Alex> Steve lost connection: fake"})
	until(t, "the count", func() bool { return strings.Contains(f.sentText(chanA), "4 more “Lost” messages") })
	got := f.sentText(chanA)
	if strings.Count(got, "Steve dropped: Timed out") != 1 || strings.Contains(got, "fake") {
		t.Fatal(got)
	}
	id := b.nets["n1"].cfg.Custom[0].ID
	ok(t, b, "n1", "custom-delete", map[string]any{"key": id})
	if subscribed = p.made("events.subscribe"); subscribed[len(subscribed)-1].params["console"] != false {
		t.Fatal("console lines are still asked for")
	}
}

func TestPatterns(t *testing.T) {
	players := map[string]bool{"Steve": true, "Alex": true}
	for _, bad := range []string{"", "{player}", "{x} has joined", "{player}{y} left", "{player} a", "ab{x}"} {
		if _, err := compile(bad, false); err == nil {
			t.Errorf("%q was taken", bad)
		}
	}
	leave, err := compile("{player} lost connection: {reason}", false)
	if err != nil {
		t.Fatal(err)
	}
	// The same from every type of server.
	for _, prefix := range []string{
		"[12:00:00] [Server thread/INFO]: ", "[12:00:00] [Server thread/INFO]: System chat: ", "[12:00:00 INFO]: ",
		"[12:00:00] [Server thread/INFO] [minecraft/MinecraftServer]: ", "[26Dec2026 12:00:00.000] [Server thread/INFO] [net.minecraft.server.MinecraftServer/]: ",
	} {
		v, matched := leave.match(prefix+"Steve lost connection: Kicked: bye", players, false)
		if !matched || v["player"] != "Steve" || v["reason"] != "Kicked: bye" {
			t.Errorf("%q: %v %v", prefix, matched, v)
		}
	}
	// What a player types never matches, however the pattern is written.
	started, _ := compile("Raid started at {place}", false)
	said, _ := compile("Steve: {x}", false)
	bracket, _ := compile("[Server] {x} now", false)
	for _, line := range []string{
		"[12:00:00] [Server thread/INFO]: <Steve> Raid started at home",
		"[12:00:00] [Server thread/INFO]: [Not Secure] <Steve> Raid started at home",
		"[12:00:00] [Server thread/INFO]: [Steve] Raid started at home",
		"[12:00:00] [Server thread/INFO]: * Steve Raid started at home",
		"[12:00:00 INFO]: Steve issued server command: /x Raid started at home",
		"[12:00:00] [Async Chat Thread - #1/INFO]: Raid started at home",
		"[12:00:00] [Server thread/INFO]: [VIP] Steve: Raid started at home",
		"[12:00:00] [Server thread/INFO]: Steve: Raid started at home",
		"[12:00:00] [Server thread/INFO]: Steve » Raid started at home",
		"[12:00:00] [Server thread/INFO]: [Server] raid now",
	} {
		for _, pat := range []pattern{started, said, bracket} {
			if _, matched := pat.match(line, players, false); matched {
				t.Errorf("%s matched %s", pat.re, line)
			}
		}
	}
	if _, matched := said.match("[12:00:00] [Server thread/INFO]: Steve: hi", players, true); !matched {
		t.Error("the switch doesn't let chat match")
	}
	if _, err := compile("<{player}> !{what}", true); err != nil {
		t.Error(err)
	}
	for line, want := range map[string]string{
		"Steve lost connection: Timed out":                            "{player} lost connection: {reason}",
		"Herobrine lost connection: Timed out":                        "{player} lost connection: {reason}",
		"Steve moved wrongly! 12.5, -3":                               "{player} moved wrongly! {number}, {number2}",
		"UUID of player Alex is 0fa9e3c1-1111-2222-3333-444455556666": "UUID of player {player} is {id}",
		"Can't keep up! Running 2013ms behind":                        "Can't keep up! Running 2013ms behind",
		"Disconnecting /10.0.0.7:51234 for Steve and Alex":            "Disconnecting {address} for {player} and {player2}",
	} {
		got, _ := suggest("[12:00:00 INFO]: "+line, players)
		if got != want {
			t.Errorf("%q → %q, want %q", line, got, want)
		}
		p, err := compile(got, false)
		if err != nil {
			t.Errorf("%q: %v", got, err)
		} else if _, matched := p.match("[12:00:00 INFO]: "+line, map[string]bool{}, true); !matched {
			t.Errorf("%q doesn't match its own line", got)
		}
	}
}
