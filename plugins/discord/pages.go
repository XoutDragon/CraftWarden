package main

// The plugin's tab: what it shows, and what its forms and buttons do. The panel
// has checked that the person may manage the network's servers.

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"craftwarden/pluginkit"
)

const (
	maxPeople = 200
	maxCustom = 40
)

// uiState is what a person is in the middle of. The panel asks for a page by
// network and view only, so this is kept here.
type uiState struct {
	editing string // the event being edited
	adding  *draft
}

// draft is an event being added.
type draft struct {
	id        string // goes into the form's field names, so an old form can't be taken for this one
	server    string
	line      string // picked from the console; "" while picking
	custom    Custom
	previewed bool
}

var views = []pluginkit.View{{ID: "setup", Name: "Setup"}, {ID: "events", Name: "Events"}, {ID: "people", Name: "People"}}

func text(s string) pluginkit.Block { return pluginkit.Block{Type: "text", Text: s} }

func notice(level, s string) pluginkit.Block {
	return pluginkit.Block{Type: "notice", Level: level, Text: s}
}

// buttons is a table of one row, the only way a page can have a lone button.
func buttons(label string, list ...pluginkit.Button) pluginkit.Block {
	return pluginkit.Block{Type: "table", Columns: []string{""}, Rows: []pluginkit.Row{{Cells: []string{label}, Buttons: list}}}
}

func button(label, action string, values map[string]any) pluginkit.Button {
	return pluginkit.Button{Label: label, Action: action, Values: values}
}

// here is the ids of the network's worlds.
func (s snapshot) here() map[string]bool {
	out := map[string]bool{}
	for _, w := range s.worlds {
		out[w.ID] = true
	}
	return out
}

// snapshot is a network as the pages draw it.
type snapshot struct {
	id     string
	cfg    Config
	token  string
	ui     uiState
	worlds []world
}

func (b *Bridge) snapshot(id string) (snapshot, error) {
	s := snapshot{id: id}
	if err := b.load(id); err != nil {
		return s, err
	}
	b.mu.Lock()
	n := b.nets[id]
	if n == nil {
		b.mu.Unlock()
		return s, errNotHere
	}
	s.cfg, s.token, s.ui = n.cfg.clone(), n.token, n.ui
	if n.ui.adding != nil {
		d := *n.ui.adding
		s.ui.adding = &d
	}
	var servers []string
	for server := range n.servers {
		servers = append(servers, server)
	}
	b.mu.Unlock()
	slices.Sort(servers)
	for _, server := range servers {
		w, _ := b.world(server, 5*time.Second)
		s.worlds = append(s.worlds, w)
	}
	return s, nil
}

func (b *Bridge) page(network, view string) (pluginkit.Page, error) {
	s, err := b.snapshot(network)
	if err != nil {
		return pluginkit.Page{}, err
	}
	page := pluginkit.Page{Views: views}
	switch view {
	case "events":
		page.Blocks = b.eventsPage(s)
	case "people":
		page.Blocks = peoplePage(s)
	default:
		page.Blocks = b.setupPage(s)
	}
	return page, nil
}

// --- Setup ---

// private says how to stop strangers adding the bot.
const private = "In the Developer Portal, set Install Link to None on the Installation page, then turn off Public Bot on the Bot page."

const steps = "To make a bot: open Discord's Developer Portal below and press New Application. " +
	"On its Installation page, set Install Link to None and save. " +
	"On its Bot page, turn off Public Bot, so that strangers can't add it, and turn on Message Content Intent. " +
	"Then press Reset Token, copy the token and paste it here. " +
	"Only ever paste it here: anyone with it controls the bot."

func (b *Bridge) otherBots(except string) map[string]Bot {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := map[string]Bot{}
	for _, n := range b.ordered() {
		if n.id != except && n.cfg.Bot.ID != "" && n.token != "" {
			out[n.cfg.Bot.ID] = n.cfg.Bot
		}
	}
	return out
}

func (b *Bridge) tokenForm(heading, submit string, saved bool) pluginkit.Block {
	return pluginkit.Block{Type: "form", Text: heading, Action: "connect", Submit: submit, Fields: []pluginkit.Field{
		{Name: "token", Label: "Bot token", Type: "secret", Set: saved, Help: "From the Bot page of your application."},
	}}
}

func (b *Bridge) setupPage(s snapshot) []pluginkit.Block {
	if s.cfg.Bot.ID == "" || s.token == "" {
		blocks := []pluginkit.Block{text(steps), {Type: "list", Items: []pluginkit.Item{
			{Text: "Discord Developer Portal", URL: "https://discord.com/developers/applications"},
		}}}
		others := b.otherBots(s.id)
		if len(others) > 0 {
			table := pluginkit.Block{Type: "table", Text: "Bots your other servers use", Columns: []string{"Bot"}}
			for _, id := range sortedKeys(others) {
				table.Rows = append(table.Rows, pluginkit.Row{Cells: []string{others[id].Name},
					Buttons: []pluginkit.Button{button("Use this bot", "use", map[string]any{"bot": id})}})
			}
			blocks = append(blocks, table)
		}
		return append(blocks, b.tokenForm("Connect a bot", "Connect", false))
	}

	channels, listErr := b.channels(s.cfg.Bot.ID, false)
	var blocks []pluginkit.Block

	b.mu.Lock()
	bt := b.bots[s.cfg.Bot.ID]
	var problems []string
	public, cut := false, false
	if bt != nil {
		public, cut = bt.public, bt.cut
		for channel, why := range bt.problems {
			if slices.Contains(s.cfg.claims(s.here()), channel) {
				problems = append(problems, "The last message could not be sent: "+why)
			}
		}
	}
	for _, channel := range s.cfg.claims(s.here()) {
		if owner := b.ownerLocked(s.cfg.Bot.ID, channel); owner != nil && owner.id != s.id {
			problems = append(problems, "Another network already uses one of these channels with this bot, so nothing goes through it here. Pick another channel.")
			break
		}
	}
	b.mu.Unlock()

	state, contentOff := connecting, false
	if bt != nil {
		state, contentOff = bt.gw.status()
	}
	switch state {
	case connected:
		blocks = append(blocks, text("Connected to Discord as "+s.cfg.Bot.Name+"."))
	case rejected:
		blocks = append(blocks, notice("error", "Discord rejected the bot token. It may have been reset. Paste the new one below."))
	case refused:
		blocks = append(blocks, notice("error", "Discord refused the connection. The plugin's log says why."))
	default:
		blocks = append(blocks, notice("warn", "Connecting to Discord as "+s.cfg.Bot.Name+"…"))
	}
	if contentOff {
		blocks = append(blocks, notice("warn", "Messages typed in Discord aren't reaching the game, because Message Content is off. "+
			"In the Developer Portal, open your application, go to Bot, turn on Message Content Intent, then press Reconnect below."))
	}
	if public {
		blocks = append(blocks, notice("warn", "This bot is public: anyone can add it to a Discord server of their own, and its channels then show in the list below under any name they like. "+private))
	}
	if cut {
		blocks = append(blocks, notice("warn", "The bot is in more Discord servers or channels than can be listed, so some are missing below. Remove it from the ones you don't know."))
	}
	for _, p := range problems {
		blocks = append(blocks, notice("warn", p))
	}
	blocks = append(blocks, pluginkit.Block{Type: "list", Items: []pluginkit.Item{{
		Text:   "Invite the bot to your Discord server",
		Detail: "It asks only to see channels, send messages and add its commands.",
		URL:    "https://discord.com/oauth2/authorize?client_id=" + s.cfg.Bot.App + "&scope=bot+applications.commands&permissions=3072",
	}}})

	switch {
	case listErr != nil:
		blocks = append(blocks, notice("error", "The channels could not be listed: "+describe(listErr)))
	case len(channels) == 0:
		blocks = append(blocks, notice("warn", "The bot isn't in a Discord server with a text channel yet. Invite it, then press Refresh."))
	default:
		blocks = append(blocks, channelForm(s, channels))
	}
	remove := button("Remove bot", "remove-bot", nil)
	remove.Danger, remove.Confirm = true, "The channels and the token are forgotten for these servers. Events and people are kept."
	blocks = append(blocks, buttons("Bot: "+s.cfg.Bot.Name,
		button("Refresh channels", "refresh", nil), button("Reconnect", "reconnect", nil), remove))
	return append(blocks, b.tokenForm("Replace the token", "Replace token", true))
}

func channelOptions(first string, channels []discordChannel, saved Channel) []pluginkit.Option {
	options := []pluginkit.Option{{Value: "", Label: first}}
	found := saved.ID == ""
	for _, c := range channels {
		options = append(options, pluginkit.Option{Value: c.ID, Label: c.label()})
		found = found || c.ID == saved.ID
	}
	// Kept, so that saving the form doesn't lose it.
	if !found {
		options = append(options, pluginkit.Option{Value: saved.ID, Label: saved.Name + " (not found)"})
	}
	return options
}

func channelForm(s snapshot, channels []discordChannel) pluginkit.Block {
	form := pluginkit.Block{Type: "form", Text: "Channel", Action: "channels", Submit: "Save", Fields: []pluginkit.Field{{
		Name: "channel", Label: "Channel for chat, events and commands", Type: "choice", Value: s.cfg.Channel.ID,
		Options: channelOptions("None", channels, s.cfg.Channel),
	}}}
	if len(s.worlds) > 1 {
		for _, w := range s.worlds {
			own := s.cfg.Worlds[w.ID]
			form.Fields = append(form.Fields, pluginkit.Field{Name: "world:" + w.ID, Label: "Channel for " + w.Name,
				Type: "choice", Value: own.ID, Options: channelOptions("Same as above", channels, own)})
		}
	}
	return form
}

// channels lists a bot's channels, kept for a minute.
func (b *Bridge) channels(botID string, again bool) ([]discordChannel, error) {
	b.mu.Lock()
	bt := b.bots[botID]
	if bt == nil {
		b.mu.Unlock()
		return nil, errors.New("the bot isn't connected yet")
	}
	list, listed := bt.channels, bt.listed
	b.mu.Unlock()
	if !again && time.Since(listed) < time.Minute {
		return list, nil
	}
	ctx, cancel := context.WithTimeout(bt.ctx, 20*time.Second)
	defer cancel()
	list, cut, err := bt.rest.listChannels(ctx)
	if err != nil {
		return nil, err
	}
	app, err := bt.rest.application(ctx)
	if err != nil {
		return nil, err
	}
	b.mu.Lock()
	bt.channels, bt.cut, bt.public, bt.listed = list, cut, app.Public, time.Now()
	b.mu.Unlock()
	return list, nil
}

// --- People ---

func peoplePage(s snapshot) []pluginkit.Block {
	table := pluginkit.Block{Type: "table", Text: "Who may use the commands", Columns: []string{"Discord ID", "Name", "May"},
		Empty: "No one yet, so every command is refused."}
	for _, p := range s.cfg.People {
		may := "see status and players"
		if p.Level == levelControl {
			may = "also start, stop and restart"
		}
		table.Rows = append(table.Rows, pluginkit.Row{Cells: []string{p.ID, p.Note, may},
			Buttons: []pluginkit.Button{button("Remove", "person-remove", map[string]any{"id": p.ID})}})
	}
	return []pluginkit.Block{
		text("People are matched by their Discord ID only, never by name. To copy an ID, turn on Developer Mode in Discord's Advanced settings, then right-click the person and choose Copy User ID."),
		table,
		{Type: "form", Text: "Add or change someone", Action: "person-add", Submit: "Save", Fields: []pluginkit.Field{
			{Name: "id", Label: "Discord user ID", Type: "text"},
			{Name: "note", Label: "Name, for your own reference", Type: "text"},
			{Name: "level", Label: "May", Type: "choice", Value: levelStatus, Options: []pluginkit.Option{
				{Value: levelStatus, Label: "See status and players"},
				{Value: levelControl, Label: "Also start, stop and restart"},
			}},
		}},
	}
}

// --- Events ---

// reported says whether any world can report an event.
func reported(s snapshot, id string) bool {
	return len(s.worlds) == 0 || slices.ContainsFunc(s.worlds, func(w world) bool {
		return len(w.Events) == 0 || slices.Contains(w.Events, id)
	})
}

const ownChannel = "The server's channel"

func (b *Bridge) eventsPage(s snapshot) []pluginkit.Block {
	var blocks []pluginkit.Block
	if s.cfg.Bot.ID == "" {
		blocks = append(blocks, notice("warn", "Nothing is sent until a bot is connected on the Setup page."))
	}
	if d := s.ui.adding; d != nil {
		return append(blocks, b.addPage(s, d)...)
	}
	if s.ui.editing != "" {
		if form, ok := b.editForm(s, s.ui.editing); ok {
			return append(blocks, form, buttons("", button("Back to the list", "back", nil)))
		}
	}
	// Few columns, so that the table fits a phone.
	table := pluginkit.Block{Type: "table", Columns: []string{"Event", "Message"}}
	row := func(key, name string, on bool, message string, channel Channel, more ...pluginkit.Button) {
		flip := "Turn off"
		if !on {
			name, flip = name+" (off)", "Turn on"
		}
		if channel.ID != "" {
			message += " → " + channel.Name
		}
		values := map[string]any{"key": key}
		table.Rows = append(table.Rows, pluginkit.Row{Cells: []string{name, message},
			Buttons: append([]pluginkit.Button{button(flip, "event-toggle", values), button("Edit", "event-edit", values)}, more...)})
	}
	for _, k := range eventKinds {
		if !reported(s, k.ID) {
			continue
		}
		set := s.cfg.setting(k)
		var more []pluginkit.Button
		if _, changed := s.cfg.Events[k.ID]; changed {
			more = append(more, button("Reset", "event-reset", map[string]any{"key": k.ID}))
		}
		row(k.ID, k.Name, set.On, set.Text, set.Channel, more...)
	}
	for _, c := range s.cfg.Custom {
		del := button("Delete", "custom-delete", map[string]any{"key": c.ID})
		del.Danger, del.Confirm = true, "Delete the event “"+c.Name+"”?"
		row(c.ID, c.Name, c.On, c.Text, c.Channel, del)
	}
	return append(blocks, table,
		buttons("Make an event from any line of the console", button("Add an event", "add-start", nil)))
}

func (b *Bridge) eventChannels(s snapshot) []discordChannel {
	if s.cfg.Bot.ID == "" {
		return nil
	}
	list, _ := b.channels(s.cfg.Bot.ID, false)
	return list
}

func braces(names []string) string {
	out := make([]string, len(names))
	for i, n := range names {
		out[i] = "{" + n + "}"
	}
	return strings.Join(out, ", ")
}

// editForm is the form for one event. The field names carry which, so that a
// form drawn for one can't change another.
func (b *Bridge) editForm(s snapshot, key string) (pluginkit.Block, bool) {
	channels := b.eventChannels(s)
	field := func(name string) string { return name + ":" + key }
	channelField := func(c Channel) pluginkit.Field {
		return pluginkit.Field{Name: field("channel"), Label: "Channel", Type: "choice", Value: c.ID,
			Options: channelOptions(ownChannel, channels, c)}
	}
	if k, ok := kindOf(key); ok {
		set := s.cfg.setting(k)
		return pluginkit.Block{Type: "form", Text: k.Name, Action: "event-save", Submit: "Save", Fields: []pluginkit.Field{
			{Name: field("on"), Label: "On", Type: "switch", Value: set.On},
			{Name: field("text"), Label: "Message", Type: "text", Value: set.Text,
				Help: "You can use " + braces(k.Placeholders) + " and Discord formatting."},
			channelField(set.Channel),
		}}, true
	}
	i := slices.IndexFunc(s.cfg.Custom, func(c Custom) bool { return c.ID == key })
	if i < 0 {
		return pluginkit.Block{}, false
	}
	c := s.cfg.Custom[i]
	return pluginkit.Block{Type: "form", Text: c.Name, Action: "event-save", Submit: "Save", Fields: []pluginkit.Field{
		{Name: field("on"), Label: "On", Type: "switch", Value: c.On},
		{Name: field("name"), Label: "Name", Type: "text", Value: c.Name},
		{Name: field("pattern"), Label: "Pattern", Type: "text", Value: c.Pattern},
		{Name: field("text"), Label: "Message", Type: "text", Value: c.Text},
		{Name: field("typed"), Label: "Match what players type", Type: "switch", Value: c.Typed,
			Help: "Lets players set this event off by typing. Leave it off unless that is what you want."},
		channelField(c.Channel),
	}}, true
}

// consoleLines lists a world's recent lines that have a log prefix, newest last.
func (b *Bridge) consoleLines(server string) ([]string, error) {
	var lines []string
	if err := b.panel.Call("console.recent", map[string]any{"server": server, "lines": 500}, &lines); err != nil {
		return nil, err
	}
	return slices.DeleteFunc(lines, func(l string) bool {
		rest, _, ok := afterPrefix(l)
		return !ok || strings.TrimSpace(rest) == ""
	}), nil
}

func (b *Bridge) players(network string) map[string]bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := map[string]bool{}
	if n := b.nets[network]; n != nil {
		for p := range n.seen {
			out[p] = true
		}
	}
	return out
}

func (b *Bridge) addPage(s snapshot, d *draft) []pluginkit.Block {
	cancel := buttons("", button("Cancel", "back", nil))
	if d.server == "" {
		table := pluginkit.Block{Type: "table", Text: "Which server's console?", Columns: []string{"Server"}}
		for _, w := range s.worlds {
			table.Rows = append(table.Rows, pluginkit.Row{Cells: []string{w.Name},
				Buttons: []pluginkit.Button{button("Show its lines", "add-world", map[string]any{"server": w.ID})}})
		}
		return []pluginkit.Block{table, cancel}
	}
	lines, err := b.consoleLines(d.server)
	if err != nil {
		return []pluginkit.Block{notice("error", err.Error()), cancel}
	}
	players := b.players(s.id)
	if d.line == "" {
		table := pluginkit.Block{Type: "table", Text: "Pick a line like the ones you want to hear about", Columns: []string{"Console line, newest first"},
			Empty: "The console has no lines yet. Start the server, make the thing happen, then come back."}
		for i := len(lines) - 1; i >= 0 && len(table.Rows) < 40; i-- {
			table.Rows = append(table.Rows, pluginkit.Row{Cells: []string{lines[i]},
				Buttons: []pluginkit.Button{button("Use", "add-line", map[string]any{"line": lines[i]})}})
		}
		return []pluginkit.Block{table, buttons("", button("Load the lines again", "add-world", map[string]any{"server": d.server})), cancel}
	}

	field := func(name string) string { return name + ":" + d.id }
	c := d.custom
	submit := "Show matching lines"
	if d.previewed {
		submit = "Save event"
	}
	blocks := []pluginkit.Block{text("Picked line: " + d.line)}
	if rest, thread, _ := afterPrefix(d.line); typed(rest, thread, players) {
		blocks = append(blocks, notice("warn", "A player typed this line, or it looks like it. The event only sees such lines with “Match what players type” on, and then players can set it off."))
	}
	blocks = append(blocks,
		pluginkit.Block{Type: "form", Text: "New event", Action: "add-save", Submit: submit, Fields: []pluginkit.Field{
			{Name: field("name"), Label: "Name", Type: "text", Value: c.Name},
			{Name: field("pattern"), Label: "Pattern", Type: "text", Value: c.Pattern,
				Help: "The whole line after the time and log level. A word in {braces} stands for the part that changes; {player} is a player's name and {number} a number."},
			{Name: field("text"), Label: "Message", Type: "text", Value: c.Text,
				Help: "You can use the pattern's placeholders and {server}."},
			{Name: field("typed"), Label: "Match what players type", Type: "switch", Value: c.Typed,
				Help: "Lets players set this event off by typing. Leave it off unless that is what you want."},
			{Name: field("channel"), Label: "Channel", Type: "choice", Value: c.Channel.ID,
				Options: channelOptions(ownChannel, b.eventChannels(s), c.Channel)},
		}})
	if d.previewed {
		p, err := compile(c.Pattern, c.Typed)
		if err == nil {
			list := pluginkit.Block{Type: "list", Text: "Recent lines that match",
				Empty: "None of the recent lines match. You can still save it."}
			for i := len(lines) - 1; i >= 0 && len(list.Items) < 10; i-- {
				if values, ok := p.match(lines[i], players, c.Typed); ok {
					w, _ := b.world(d.server, time.Minute)
					values["server"] = w.Name
					list.Items = append(list.Items, pluginkit.Item{Text: lines[i], Detail: "Sends: " + render(c.Text, values)})
				}
			}
			blocks = append(blocks, list)
		}
	}
	return append(blocks, cancel)
}

// --- Actions ---

// wrong answers a form with what to put right.
type wrong struct{ field, message string }

func (w wrong) Error() string { return w.message }

func str(values map[string]any, key string) string {
	s, _ := values[key].(string)
	return strings.TrimSpace(s)
}

func (b *Bridge) action(a pluginkit.Action) (pluginkit.ActionResult, error) {
	said, err := b.act(a)
	if w, ok := errors.AsType[wrong](err); ok {
		return pluginkit.ActionResult{Error: &pluginkit.FieldError{Field: w.field, Message: w.message}}, nil
	}
	if err != nil {
		return pluginkit.ActionResult{Error: &pluginkit.FieldError{Message: err.Error()}}, nil
	}
	b.reconcile()
	b.subscribe()
	return pluginkit.ActionResult{Notice: said}, nil
}

// reconnectEvery keeps Reconnect from using up the sessions Discord allows a
// bot each day, after which it resets the token.
const reconnectEvery = 2 * time.Minute

func (b *Bridge) reconnect(network string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	n := b.nets[network]
	if n == nil {
		return errNotHere
	}
	bt := b.bots[n.cfg.Bot.ID]
	if bt == nil {
		return nil
	}
	if time.Since(b.reconnected[bt.id]) < reconnectEvery {
		return errors.New("The bot was reconnected a moment ago. Wait two minutes before trying again.")
	}
	b.reconnected[bt.id] = time.Now()
	bt.stop()
	delete(b.bots, bt.id)
	return nil
}

// ui changes what a person is in the middle of.
func (b *Bridge) ui(network string, change func(*uiState)) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if n := b.nets[network]; n != nil {
		change(&n.ui)
	}
}

func (b *Bridge) act(a pluginkit.Action) (string, error) {
	id, v := a.Network, a.Values
	if err := b.load(id); err != nil {
		return "", err
	}
	key := str(v, "key")
	switch a.Action {
	case "connect":
		return b.connect(id, str(v, "token"))
	case "use":
		return b.use(id, str(v, "bot"))
	case "remove-bot":
		if err := b.store(id, "token", nil); err != nil {
			return "", err
		}
		b.setToken(id, "")
		return "The bot was removed.", b.change(id, func(c *Config) error { forgetChannels(c); c.Bot = Bot{}; return nil })
	case "refresh":
		s, err := b.snapshot(id)
		if err != nil {
			return "", err
		}
		_, err = b.channels(s.cfg.Bot.ID, true)
		return "", err
	case "reconnect":
		return "Connecting again.", b.reconnect(id)
	case "channels":
		return "Saved.", b.saveChannels(id, v)
	case "person-add":
		p := Person{ID: str(v, "id"), Level: str(v, "level"), Note: cutRunes(oneLine(str(v, "note")), 60)}
		if !snowflake(p.ID) {
			return "", wrong{"id", "A Discord user ID is 17 to 20 digits. A name won't work."}
		}
		if p.Level != levelStatus && p.Level != levelControl {
			return "", wrong{"level", "Pick what they may do."}
		}
		return "Saved.", b.change(id, func(c *Config) error {
			c.People = slices.DeleteFunc(c.People, func(o Person) bool { return o.ID == p.ID })
			if len(c.People) >= maxPeople {
				return fmt.Errorf("The list can hold %d people.", maxPeople)
			}
			c.People = append(c.People, p)
			return nil
		})
	case "person-remove":
		return "Removed.", b.change(id, func(c *Config) error {
			c.People = slices.DeleteFunc(c.People, func(o Person) bool { return o.ID == str(v, "id") })
			return nil
		})
	case "event-toggle":
		return "Saved.", b.change(id, func(c *Config) error {
			if k, ok := kindOf(key); ok {
				s := c.setting(k)
				s.On = !s.On
				c.setEvent(k.ID, s)
				return nil
			}
			if i := slices.IndexFunc(c.Custom, func(e Custom) bool { return e.ID == key }); i >= 0 {
				c.Custom[i].On = !c.Custom[i].On
				return nil
			}
			return errors.New("That event is gone.")
		})
	case "event-edit":
		b.ui(id, func(u *uiState) { u.editing, u.adding = key, nil })
		return "", nil
	case "event-save":
		return "Saved.", b.saveEvent(id, v)
	case "event-reset":
		return "Reset.", b.change(id, func(c *Config) error { delete(c.Events, key); return nil })
	case "custom-delete":
		return "Deleted.", b.change(id, func(c *Config) error {
			c.Custom = slices.DeleteFunc(c.Custom, func(e Custom) bool { return e.ID == key })
			return nil
		})
	case "back":
		b.ui(id, func(u *uiState) { *u = uiState{} })
		return "", nil
	case "add-start":
		s, err := b.snapshot(id)
		if err != nil {
			return "", err
		}
		if len(s.cfg.Custom) >= maxCustom {
			return "", fmt.Errorf("You can add %d events. Delete one first.", maxCustom)
		}
		d := &draft{}
		if len(s.worlds) == 1 {
			d.server = s.worlds[0].ID
		}
		b.ui(id, func(u *uiState) { u.editing, u.adding = "", d })
		return "", nil
	case "add-world":
		server := str(v, "server")
		if !b.has(id, server) {
			return "", errors.New("That server isn't here any more.")
		}
		b.ui(id, func(u *uiState) { u.adding = &draft{server: server} })
		return "", nil
	case "add-line":
		return "", b.pickLine(id, str(v, "line"))
	case "add-save":
		return b.saveDraft(id, v)
	}
	return "", errors.New("The plugin has no such action.")
}

func (c *Config) setEvent(id string, s Setting) {
	if c.Events == nil {
		c.Events = map[string]Setting{}
	}
	c.Events[id] = s
}

func (b *Bridge) has(network, server string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	n := b.nets[network]
	return n != nil && n.servers[server]
}

func (b *Bridge) setToken(network, token string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if n := b.nets[network]; n != nil {
		n.token = token
	}
}

func forgetChannels(c *Config) {
	c.Channel, c.Worlds = Channel{}, nil
	for id, s := range c.Events {
		s.Channel = Channel{}
		c.Events[id] = s
	}
	for i := range c.Custom {
		c.Custom[i].Channel = Channel{}
	}
}

// saveBot gives a network a bot. Another bot's channels mean nothing to it.
func (b *Bridge) saveBot(network string, bot Bot, token string) error {
	if err := b.store(network, "token", token); err != nil {
		return err
	}
	if err := b.change(network, func(c *Config) error {
		if c.Bot.ID != bot.ID {
			forgetChannels(c)
		}
		c.Bot = bot
		return nil
	}); err != nil {
		return err
	}
	b.setToken(network, token)
	return nil
}

func (b *Bridge) connect(network, token string) (string, error) {
	// A token is letters, digits, dots, dashes and underscores.
	if len(token) < 20 || len(token) > 200 || !tokenRE.MatchString(token) {
		return "", wrong{"token", "That isn't a bot token. Copy it from the Bot page of your application."}
	}
	ctx, cancel := context.WithTimeout(b.ctx, 20*time.Second)
	defer cancel()
	found, err := newRest(token).whoami(ctx)
	if errors.Is(err, errBadToken) {
		return "", wrong{"token", "Discord rejected that token. Press Reset Token on the Bot page and copy the new one."}
	}
	if err != nil {
		return "", wrong{"token", err.Error()}
	}
	if err := b.saveBot(network, found, token); err != nil {
		return "", err
	}
	// A new token for a bot replaces the old one wherever it is used.
	b.mu.Lock()
	var others []string
	for _, n := range b.ordered() {
		if n.id != network && n.cfg.Bot.ID == found.ID && n.token != token {
			others = append(others, n.id)
		}
	}
	b.mu.Unlock()
	for _, other := range others {
		if err := b.store(other, "token", token); err != nil {
			return "", err
		}
		b.setToken(other, token)
	}
	return "Connected " + found.Name + ".", nil
}

func (b *Bridge) use(network, botID string) (string, error) {
	b.mu.Lock()
	var found Bot
	token := ""
	for _, n := range b.ordered() {
		if n.id != network && n.cfg.Bot.ID == botID && botID != "" && n.token != "" {
			found, token = n.cfg.Bot, n.token
			break
		}
	}
	b.mu.Unlock()
	if token == "" {
		return "", errors.New("That bot isn't used any more. Paste its token instead.")
	}
	return "Now using " + found.Name + ".", b.saveBot(network, found, token)
}

// picked finds a channel by id among the bot's, or keeps the saved one.
func picked(id string, saved Channel, channels []discordChannel) (Channel, error) {
	if id == "" {
		return Channel{}, nil
	}
	if id == saved.ID {
		return saved, nil
	}
	for _, c := range channels {
		if c.ID == id {
			return Channel{ID: c.ID, Guild: c.Guild, Name: c.label()}, nil
		}
	}
	return Channel{}, errors.New("That channel isn't one the bot can see. Press Refresh channels.")
}

// free refuses a channel another network uses with the same bot: one channel's
// commands can only be for one network.
func (b *Bridge) free(network, botID string, ch Channel, field string) error {
	if ch.ID == "" {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, n := range b.ordered() {
		if n.id != network && n.cfg.Bot.ID == botID && slices.Contains(n.cfg.claims(n.servers), ch.ID) {
			return wrong{field, "Another network already uses that channel with this bot. Pick another one."}
		}
	}
	return nil
}

// choose reads a channel field of a form.
func (b *Bridge) choose(s snapshot, values map[string]any, field string, saved Channel) (Channel, error) {
	ch, err := picked(str(values, field), saved, b.eventChannels(s))
	if err != nil {
		return ch, wrong{field, err.Error()}
	}
	if ch != saved {
		err = b.free(s.id, s.cfg.Bot.ID, ch, field)
	}
	return ch, err
}

func (b *Bridge) saveChannels(network string, v map[string]any) error {
	s, err := b.snapshot(network)
	if err != nil {
		return err
	}
	if s.cfg.Bot.ID == "" {
		return errors.New("Connect a bot first.")
	}
	def, err := b.choose(s, v, "channel", s.cfg.Channel)
	if err != nil {
		return err
	}
	own := map[string]Channel{}
	for _, w := range s.worlds {
		if _, ok := v["world:"+w.ID]; !ok {
			if ch, ok := s.cfg.Worlds[w.ID]; ok {
				own[w.ID] = ch
			}
			continue
		}
		ch, err := b.choose(s, v, "world:"+w.ID, s.cfg.Worlds[w.ID])
		if err != nil {
			return err
		}
		if ch.ID != "" {
			own[w.ID] = ch
		}
	}
	err = b.change(network, func(c *Config) error { c.Channel, c.Worlds = def, own; return nil })
	if err != nil {
		return err
	}
	b.mu.Lock()
	if bt := b.bots[s.cfg.Bot.ID]; bt != nil {
		clear(bt.problems)
	}
	b.mu.Unlock()
	return nil
}

// formKey finds which event a form was drawn for, from a field's name.
func formKey(values map[string]any, field string) string {
	for name := range values {
		if key, ok := strings.CutPrefix(name, field+":"); ok {
			return key
		}
	}
	return ""
}

// customFrom reads and checks the fields of an added event.
func (b *Bridge) customFrom(s snapshot, v map[string]any, key string, saved Custom) (Custom, error) {
	field := func(name string) string { return name + ":" + key }
	c := saved
	c.Name = cutRunes(oneLine(str(v, field("name"))), 40)
	c.Pattern = str(v, field("pattern"))
	c.Text = str(v, field("text"))
	c.Typed, _ = v[field("typed")].(bool)
	if c.Name == "" {
		return c, wrong{field("name"), "Give the event a name."}
	}
	p, err := compile(c.Pattern, c.Typed)
	if err != nil {
		return c, wrong{field("pattern"), err.Error()}
	}
	if err := checkText(c.Text, append(slices.Clone(p.names), "server")); err != nil {
		return c, wrong{field("text"), err.Error()}
	}
	c.Channel, err = b.choose(s, v, field("channel"), saved.Channel)
	return c, err
}

func (b *Bridge) saveEvent(network string, v map[string]any) error {
	s, err := b.snapshot(network)
	if err != nil {
		return err
	}
	key := formKey(v, "text")
	on, _ := v["on:"+key].(bool)
	if k, ok := kindOf(key); ok {
		set := Setting{On: on, Text: str(v, "text:"+key)}
		if err := checkText(set.Text, k.Placeholders); err != nil {
			return wrong{"text:" + key, err.Error()}
		}
		if set.Channel, err = b.choose(s, v, "channel:"+key, s.cfg.setting(k).Channel); err != nil {
			return err
		}
		if err := b.change(network, func(c *Config) error { c.setEvent(k.ID, set); return nil }); err != nil {
			return err
		}
	} else {
		i := slices.IndexFunc(s.cfg.Custom, func(c Custom) bool { return c.ID == key })
		if i < 0 {
			return errors.New("That event is gone.")
		}
		changed, err := b.customFrom(s, v, key, s.cfg.Custom[i])
		if err != nil {
			return err
		}
		changed.On = on
		if err := b.change(network, func(c *Config) error {
			i := slices.IndexFunc(c.Custom, func(c Custom) bool { return c.ID == key })
			if i < 0 {
				return errors.New("That event is gone.")
			}
			c.Custom[i] = changed
			return nil
		}); err != nil {
			return err
		}
	}
	b.ui(network, func(u *uiState) { *u = uiState{} })
	return nil
}

func newID() string {
	var raw [6]byte
	_, _ = rand.Read(raw[:])
	return "c" + hex.EncodeToString(raw[:])
}

func (b *Bridge) pickLine(network, line string) error {
	s, err := b.snapshot(network)
	if err != nil {
		return err
	}
	d := s.ui.adding
	if d == nil || d.server == "" {
		return errors.New("Press Add an event again.")
	}
	players := b.players(network)
	suggested, ok := suggest(line, players)
	if !ok {
		return errors.New("That line has no log prefix, so it can't be used.")
	}
	next := &draft{id: newID(), server: d.server, line: line,
		custom: Custom{Pattern: suggested, Text: suggested, On: true}}
	b.ui(network, func(u *uiState) { u.adding = next })
	return nil
}

// saveDraft previews an added event, and saves it once what was previewed is
// sent back unchanged.
func (b *Bridge) saveDraft(network string, v map[string]any) (string, error) {
	s, err := b.snapshot(network)
	if err != nil {
		return "", err
	}
	d := s.ui.adding
	if d == nil || formKey(v, "pattern") != d.id {
		return "", errors.New("That form is out of date. Press Add an event again.")
	}
	c, err := b.customFrom(s, v, d.id, d.custom)
	if err != nil {
		return "", err
	}
	if !d.previewed || c != d.custom {
		d.custom, d.previewed = c, true
		b.ui(network, func(u *uiState) { u.adding = d })
		return "", nil
	}
	c.ID = d.id
	err = b.change(network, func(cfg *Config) error {
		if len(cfg.Custom) >= maxCustom {
			return fmt.Errorf("You can add %d events. Delete one first.", maxCustom)
		}
		cfg.Custom = append(cfg.Custom, c)
		return nil
	})
	if err != nil {
		return "", err
	}
	b.ui(network, func(u *uiState) { *u = uiState{} })
	return "Event added.", nil
}
