package main

// Tests for what the security review of the bridge found.

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"craftwarden/pluginkit"
)

func (f *fakeDiscord) sessions() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.hellos)
}

func pageText(t *testing.T, b *Bridge, network, view string) string {
	t.Helper()
	page, err := b.page(network, view)
	if err != nil {
		t.Fatal(err)
	}
	shown, _ := json.Marshal(page)
	return string(shown)
}

func TestBusyChannelDoesNotSilenceOthers(t *testing.T) {
	f, p := newFakeDiscord(t), newFakePanel()
	b := start(t, p)
	b.gameGap = 50 * time.Millisecond
	setUp(t, b, p, "s1", "n1", "A", chanA)
	p.add("s2", "n2", "B")
	b.added("s2", "n2")
	ok(t, b, "n2", "use", map[string]any{"bot": botID})
	ok(t, b, "n2", "channels", map[string]any{"channel": chanB})
	for i := range 45 {
		f.dispatch("MESSAGE_CREATE", message(chanA, stranger, "Spam", fmt.Sprint("x", i)))
	}
	f.dispatch("MESSAGE_CREATE", message(chanB, alice, "Alice", "hello B"))
	heard := func() (before int, ok bool) {
		for i, c := range p.made("message.send") {
			if c.params["server"] == "s2" {
				return i, true
			}
		}
		return 0, false
	}
	until(t, "B's message", func() bool { _, ok := heard(); return ok })
	// The worlds take turns: not behind all of A's.
	if before, _ := heard(); before > 3 {
		t.Fatal(before, "of A's messages went first")
	}
}

func TestRightIsCheckedAgainBeforeActing(t *testing.T) {
	for _, how := range []string{"person", "lowered", "world", "channel"} {
		t.Run(how, func(t *testing.T) {
			f, p := newFakeDiscord(t), newFakePanel()
			b := start(t, p)
			setUp(t, b, p, "s1", "n1", "A", chanA)
			ok(t, b, "n1", "person-add", map[string]any{"id": alice, "level": "control"})
			b.mu.Lock()
			bt := b.bots[botID]
			b.mu.Unlock()
			// Discord is slow to take the first answer.
			bt.rest.hold("interaction", 0.5, false)
			i := command(chanA, alice, "stop")
			f.dispatch("INTERACTION_CREATE", i)
			time.Sleep(100 * time.Millisecond)
			switch how {
			case "person":
				ok(t, b, "n1", "person-remove", map[string]any{"id": alice})
			case "lowered":
				ok(t, b, "n1", "person-add", map[string]any{"id": alice, "level": "status"})
			case "world":
				p.add("s3", "n1", "C")
				b.added("s3", "n1")
				b.removed("s1", "n1")
				b.added("s1", "n9")
			case "channel":
				ok(t, b, "n1", "channels", map[string]any{"channel": chanC})
			}
			if _, last, _ := answerTo(t, f, i); !strings.Contains(last, "not done") {
				t.Fatal(last)
			}
			if n := len(p.made("servers.stop")); n != 0 {
				t.Fatal("stopped without the right")
			}
		})
	}
}

func TestPublicBotAndCutListAreSaid(t *testing.T) {
	f, p := newFakeDiscord(t), newFakePanel()
	b := start(t, p)
	setUp(t, b, p, "s1", "n1", "A", chanA)
	if got := pageText(t, b, "n1", "setup"); strings.Contains(got, "This bot is public") || strings.Contains(got, "can be listed") {
		t.Fatal(got)
	}
	f.mu.Lock()
	f.public, f.guilds = true, maxGuilds
	f.mu.Unlock()
	ok(t, b, "n1", "refresh", nil)
	got := pageText(t, b, "n1", "setup")
	if !strings.Contains(got, "This bot is public") || !strings.Contains(got, "can be listed") {
		t.Fatal(got)
	}
	ok(t, b, "n1", "remove-bot", nil)
	if got := pageText(t, b, "n1", "setup"); !strings.Contains(got, "turn off Public Bot") {
		t.Fatal(got)
	}
}

func TestReconnectIsLimited(t *testing.T) {
	f, p := newFakeDiscord(t), newFakePanel()
	b := start(t, p)
	setUp(t, b, p, "s1", "n1", "A", chanA)
	ok(t, b, "n1", "reconnect", nil)
	ready(t, b)
	before := f.sessions()
	for range 20 {
		if out := act(t, b, "n1", "reconnect", nil); out.Error == nil {
			t.Fatal("reconnected again at once")
		}
	}
	if f.sessions() != before {
		t.Fatal("new sessions were made")
	}
}

// The gap between new sessions holds across connections of one bot.
func TestSessionsAreSpacedAcrossConnections(t *testing.T) {
	c := &clock{}
	begin := time.Now()
	for range 3 {
		if err := c.wait(t.Context(), 100*time.Millisecond); err != nil {
			t.Fatal(err)
		}
	}
	if took := time.Since(begin); took < 200*time.Millisecond {
		t.Fatal(took)
	}
	_, p := newFakeDiscord(t), newFakePanel()
	b := start(t, p)
	setUp(t, b, p, "s1", "n1", "A", chanA)
	b.mu.Lock()
	first, kept := b.bots[botID].gw.sessions, b.sessions[botID]
	b.mu.Unlock()
	ok(t, b, "n1", "connect", map[string]any{"token": newToken})
	b.mu.Lock()
	defer b.mu.Unlock()
	if first != kept || b.bots[botID].gw.sessions != kept {
		t.Fatal("a new connection began its own count")
	}
}

func TestPatternNeedsWordsFirst(t *testing.T) {
	for _, bad := range []string{"[{tag}] {what} started", "({a}) {what} started", "~{what} started", "[{player}] {what} started"} {
		if _, err := compile(bad, false); err == nil {
			t.Errorf("%q was taken", bad)
		}
		if _, err := compile(bad, true); err != nil {
			t.Errorf("%q with the switch: %v", bad, err)
		}
	}
	for _, good := range []string{"{player} {what} started", "[Raids] {what} started", "Raid {x} of {player}"} {
		if _, err := compile(good, false); err != nil {
			t.Errorf("%q: %v", good, err)
		}
	}
}

func TestRemovedNetworkStaysRemoved(t *testing.T) {
	_, p := newFakeDiscord(t), newFakePanel()
	b := start(t, p)
	setUp(t, b, p, "s1", "n1", "A", chanA)
	b.removed("s1", "n1")
	if _, err := b.page("n1", "setup"); err == nil {
		t.Fatal("a removed network has a page")
	}
	if out := act(t, b, "n1", "person-add", map[string]any{"id": alice, "level": "control"}); out.Error == nil {
		t.Fatal("a removed network took an action")
	}
	p.mu.Lock()
	clear(p.storage) // removed, to the trash
	p.mu.Unlock()
	b.added("s1", "n1")
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.nets["n1"].token != "" || b.nets["n1"].cfg.Bot.ID != "" {
		t.Fatal("the old settings are still used")
	}
}

func TestStatusReusesAnAnswer(t *testing.T) {
	f, p := newFakeDiscord(t), newFakePanel()
	b := start(t, p)
	setUp(t, b, p, "s1", "n1", "A", chanA)
	ok(t, b, "n1", "person-add", map[string]any{"id": viewer, "level": "status"})
	before := len(p.made("servers.get"))
	for range 5 {
		i := command(chanA, viewer, "status")
		f.dispatch("INTERACTION_CREATE", i)
		answerTo(t, f, i)
	}
	if n := len(p.made("servers.get")) - before; n > 1 {
		t.Fatal(n, "calls")
	}
}

// Joins and leaves must not each ask the panel, which allows 300 calls a minute.
func TestJoinsAndLeavesAskLittle(t *testing.T) {
	_, p := newFakeDiscord(t), newFakePanel()
	b := start(t, p)
	setUp(t, b, p, "s1", "n1", "A", chanA)
	before := len(p.made("servers.get"))
	for i := range 100 {
		for _, kind := range []string{"join", "leave"} {
			b.event(pluginkit.Event{Type: kind, Server: "s1", Network: "n1", Player: fmt.Sprint("p", i)})
		}
	}
	if n := len(p.made("servers.get")) - before; n > 1 {
		t.Fatal(n, "calls")
	}
}

func TestWorldThatLeftFreesItsChannel(t *testing.T) {
	f, p := newFakeDiscord(t), newFakePanel()
	b := start(t, p)
	setUp(t, b, p, "s1", "n1", "A", chanA)
	p.add("s2", "n1", "B")
	b.added("s2", "n1")
	ok(t, b, "n1", "channels", map[string]any{"channel": chanA, "world:s1": "", "world:s2": chanB})
	b.removed("s2", "n1")
	b.added("s2", "n2")
	ok(t, b, "n2", "use", map[string]any{"bot": botID})
	ok(t, b, "n2", "channels", map[string]any{"channel": chanB})
	b.event(pluginkit.Event{Type: "join", Server: "s2", Network: "n2", Player: "Alex"})
	until(t, "the new network's message", func() bool { return strings.Contains(f.sentText(chanB), "Alex") })
	if strings.Contains(pageText(t, b, "n2", "setup"), "Another network already uses") {
		t.Fatal("still claimed")
	}
}
