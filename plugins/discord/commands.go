package main

// The calls to Discord, and the slash commands.

import (
	"context"
	"errors"
	"fmt"
	"log"
	"regexp"
	"slices"
	"strings"
	"time"
)

type discordChannel struct {
	ID, Guild, Name, GuildName string
}

func (c discordChannel) label() string { return c.GuildName + " / #" + c.Name }

// noMentions stops anything in a message from pinging anyone.
var noMentions = map[string]any{"parse": []string{}}

// The message flags used: no link previews, and only the person asking sees it.
const (
	flagNoEmbeds = 1 << 2
	flagPrivate  = 1 << 6
)

func (r *rest) send(ctx context.Context, channel, content string) error {
	return r.do(ctx, "POST", "channel "+channel, "/channels/"+channel+"/messages", true,
		map[string]any{"content": content, "allowed_mentions": noMentions, "flags": flagNoEmbeds}, nil)
}

// whoami checks a token and says which bot it is.
func (r *rest) whoami(ctx context.Context) (Bot, error) {
	var user discordUser
	if err := r.do(ctx, "GET", "me", "/users/@me", true, nil, &user); err != nil {
		return Bot{}, err
	}
	app, err := r.application(ctx)
	if err != nil {
		return Bot{}, err
	}
	if !snowflake(user.ID) || !snowflake(app.ID) {
		return Bot{}, errors.New("Discord's answer about the bot could not be read")
	}
	return Bot{ID: user.ID, App: app.ID, Name: displayName(user, "")}, nil
}

type application struct {
	ID     string `json:"id"`
	Public bool   `json:"bot_public"`
}

func (r *rest) application(ctx context.Context) (application, error) {
	var app application
	err := r.do(ctx, "GET", "me", "/oauth2/applications/@me", true, nil, &app)
	return app, err
}

// How much of what a bot is in gets listed. Discord gives 200 servers at once.
const (
	maxGuilds   = 20
	maxChannels = 450
)

// listChannels lists the text channels of the Discord servers the bot is in,
// and says whether some were left out.
func (r *rest) listChannels(ctx context.Context) ([]discordChannel, bool, error) {
	var guilds []struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	}
	if err := r.do(ctx, "GET", "guilds", "/users/@me/guilds", true, nil, &guilds); err != nil {
		return nil, false, err
	}
	out := []discordChannel{}
	for _, g := range guilds[:min(len(guilds), maxGuilds)] {
		if !snowflake(g.ID) {
			continue
		}
		var channels []struct {
			ID    string `json:"id"`
			Name  string `json:"name"`
			Type  int    `json:"type"`
			Flags int    `json:"flags"`
		}
		if err := r.do(ctx, "GET", "channels", "/guilds/"+g.ID+"/channels", true, nil, &channels); err != nil {
			return nil, false, err
		}
		for _, c := range channels {
			// Text and announcement channels, but not ones hidden from the bot.
			if (c.Type == 0 || c.Type == 5) && c.Flags&(1<<17) == 0 && snowflake(c.ID) {
				out = append(out, discordChannel{c.ID, g.ID, oneLine(c.Name), oneLine(g.Name)})
			}
		}
	}
	slices.SortStableFunc(out, func(x, y discordChannel) int { return strings.Compare(x.label(), y.label()) })
	return out[:min(len(out), maxChannels)], len(guilds) > maxGuilds || len(out) > maxChannels, nil
}

var commandList = []struct{ name, help string }{
	{"status", "Show whether the server is running"},
	{"players", "Show who is playing"},
	{"start", "Start the server"},
	{"stop", "Stop the server"},
	{"restart", "Restart the server"},
}

func (r *rest) registerCommands(ctx context.Context, app, guild string) error {
	if !snowflake(app) || !snowflake(guild) {
		return errors.New("an id isn't a Discord id")
	}
	var list []map[string]any
	for _, c := range commandList {
		list = append(list, map[string]any{"name": c.name, "description": c.help, "type": 1})
	}
	return r.do(ctx, "PUT", "commands", "/applications/"+app+"/guilds/"+guild+"/commands", true, list, nil)
}

var snowflakeRE = regexp.MustCompile(`^\d{15,21}$`)

func snowflake(id string) bool { return snowflakeRE.MatchString(id) }

type interaction struct {
	ID        string        `json:"id"`
	Token     string        `json:"token"`
	Type      int           `json:"type"` // 2 a command, 3 a button
	ChannelID string        `json:"channel_id"`
	Member    discordMember `json:"member"` // set in a Discord server only
	Data      struct {
		Name     string `json:"name"`
		CustomID string `json:"custom_id"`
	} `json:"data"`
}

var tokenRE = regexp.MustCompile(`^[\w.\-]{1,400}$`)

// The kinds of answer to an interaction.
const (
	answerNow    = 4
	answerLater  = 5
	answerUpdate = 7
)

func (r *rest) answer(ctx context.Context, i interaction, kind int, data map[string]any) {
	if data != nil {
		data["allowed_mentions"] = noMentions
	}
	err := r.do(ctx, "POST", "interaction", "/interactions/"+i.ID+"/"+i.Token+"/callback", false,
		map[string]any{"type": kind, "data": data}, nil)
	if err != nil {
		log.Print("answering a command: ", err)
	}
}

func (r *rest) edit(ctx context.Context, app string, i interaction, content string) {
	err := r.do(ctx, "PATCH", "interaction", "/webhooks/"+app+"/"+i.Token+"/messages/@original", false,
		map[string]any{"content": cutRunes(content, maxDiscordText), "allowed_mentions": noMentions, "components": []any{}}, nil)
	if err != nil {
		log.Print("answering a command: ", err)
	}
}

// command answers one slash command or button. Who may do what is decided here
// each time, from the person's Discord id and the channel it happened in.
func (b *Bridge) command(bt *bot, i interaction) {
	if !snowflake(i.ID) || !tokenRE.MatchString(i.Token) || !snowflake(bt.app) {
		return
	}
	name, target := i.Data.Name, ""
	switch i.Type {
	case 2:
	case 3:
		parts := strings.SplitN(i.Data.CustomID, ":", 3)
		if len(parts) != 3 || parts[0] != "cw" {
			return
		}
		name, target = parts[1], parts[2]
	default:
		return
	}
	control := name == "start" || name == "stop" || name == "restart"
	if !control && (name != "status" && name != "players" || i.Type != 2) {
		return
	}
	user := ""
	if i.Member.User != nil {
		user = i.Member.User.ID
	}

	b.mu.Lock()
	n, worlds := b.linkedLocked(bt.id, i.ChannelID)
	level := ""
	if n != nil {
		for _, p := range n.cfg.People {
			if p.ID == user && user != "" {
				level = p.Level
			}
		}
	}
	b.mu.Unlock()

	private := func(text string) {
		bt.rest.answer(bt.ctx, i, answerNow, map[string]any{"content": text, "flags": flagPrivate})
	}
	switch {
	case n == nil || len(worlds) == 0:
		private("This channel isn't linked to a Minecraft server.")
		return
	case level != levelControl && level != levelStatus:
		private("You aren't on the list for this server. A CraftWarden admin can add your Discord ID: `" + user + "`")
		return
	case control && level != levelControl:
		private("You can see this server's status, but not start or stop it.")
		return
	}

	if !control {
		bt.rest.answer(bt.ctx, i, answerLater, nil)
		bt.rest.edit(bt.ctx, bt.app, i, b.report(name, worlds))
		return
	}
	if i.Type == 2 && len(worlds) > 1 {
		b.ask(bt, i, name, worlds)
		return
	}
	chosen := worlds
	if i.Type == 3 {
		if target != "all" {
			if !slices.Contains(worlds, target) {
				private("That server isn't linked to this channel any more.")
				return
			}
			chosen = []string{target}
		}
		bt.rest.answer(bt.ctx, i, answerUpdate, map[string]any{"content": "Working…", "components": []any{}})
	} else {
		bt.rest.answer(bt.ctx, i, answerLater, nil)
	}
	bt.rest.edit(bt.ctx, bt.app, i, b.control(bt, i.ChannelID, name, user, chosen))
}

// ask offers a button for each world, and one for all.
func (b *Bridge) ask(bt *bot, i interaction, name string, worlds []string) {
	button := func(label, target string, style int) map[string]any {
		return map[string]any{"type": 2, "style": style, "label": cutRunes(label, 80), "custom_id": "cw:" + name + ":" + target}
	}
	var buttons []map[string]any
	for _, server := range worlds[:min(len(worlds), 24)] {
		w, _ := b.world(server, 30*time.Second)
		buttons = append(buttons, button(w.Name, server, 2))
	}
	buttons = append(buttons, button("All", "all", 1))
	var rows []map[string]any
	for row := range slices.Chunk(buttons, 5) {
		rows = append(rows, map[string]any{"type": 1, "components": row})
	}
	bt.rest.answer(bt.ctx, i, answerNow, map[string]any{"content": "Which server?", "flags": flagPrivate, "components": rows})
}

// statusAge is how old an answer /status and /players may give, so that asking
// again and again costs the panel nothing.
const statusAge = 10 * time.Second

var stateWords = map[string]string{
	"stopped": "stopped", "starting": "starting", "running": "running", "stopping": "stopping", "crashed": "crashed",
}

func (b *Bridge) report(name string, worlds []string) string {
	var lines []string
	for _, server := range worlds {
		w, err := b.world(server, statusAge)
		if err != nil {
			lines = append(lines, "**"+escape(w.Name)+"**: "+escape(err.Error()))
			continue
		}
		count := fmt.Sprintf("%d/%s players", len(w.Players), escape(w.MaxPlayers))
		state := stateWords[w.State]
		if state == "" {
			state = escape(w.State)
		}
		switch {
		case name == "status" && w.State == "running":
			lines = append(lines, fmt.Sprintf("**%s**: running, %s, version %s", escape(w.Name), count, escape(w.Version)))
		case name == "status":
			lines = append(lines, fmt.Sprintf("**%s**: %s, version %s", escape(w.Name), state, escape(w.Version)))
		case w.State != "running":
			lines = append(lines, fmt.Sprintf("**%s**: %s", escape(w.Name), state))
		case len(w.Players) == 0:
			lines = append(lines, fmt.Sprintf("**%s**: no one is playing", escape(w.Name)))
		default:
			names := make([]string, len(w.Players))
			for i, p := range w.Players {
				names[i] = escape(p)
			}
			lines = append(lines, fmt.Sprintf("**%s** (%s): %s", escape(w.Name), count, strings.Join(names, ", ")))
		}
	}
	return strings.Join(lines, "\n")
}

// mayControl says whether a person may, now, control a world from a channel.
func (b *Bridge) mayControl(bt *bot, channel, user, server string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	n, worlds := b.linkedLocked(bt.id, channel)
	return n != nil && slices.Contains(worlds, server) && slices.ContainsFunc(n.cfg.People, func(p Person) bool {
		return p.ID == user && p.Level == levelControl
	})
}

// control starts, stops or restarts, saying who asked for the audit log.
func (b *Bridge) control(bt *bot, channel, name, user string, worlds []string) string {
	done := map[string]string{"start": "starting", "stop": "stopping", "restart": "restarting"}[name]
	var lines []string
	for _, server := range worlds {
		w, _ := b.world(server, 30*time.Second)
		// Answering Discord can take a while, so this is asked again right
		// before acting: the person, the world or the channel may have gone.
		result := done
		if !b.mayControl(bt, channel, user, server) {
			result = "not done, this channel or your place on the list has changed"
		} else if err := b.panel.Call("servers."+name, map[string]any{"server": server, "by": "Discord " + user}, nil); err != nil {
			result = "not done, " + escape(err.Error())
		}
		lines = append(lines, "**"+escape(w.Name)+"**: "+result)
	}
	return strings.Join(lines, "\n")
}

// describe says what a failed call means for the person setting the bot up.
func describe(err error) string {
	if api, ok := errors.AsType[*apiError](err); ok {
		switch api.status {
		case 403:
			return "the bot may not do that there. Give it View Channel and Send Messages for the channel."
		case 404:
			return "the channel is gone, or the bot was removed from that Discord server."
		}
	}
	return err.Error()
}
