package main

// The bridge itself: which networks use which bot, events out to Discord and
// Discord messages into the game.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"craftwarden/pluginkit"
)

// panel is CraftWarden, as the plugin calls it.
type panel interface {
	Call(method string, params, result any) error
}

// world is a server as servers.get describes it.
type world struct {
	ID         string   `json:"id"`
	Network    string   `json:"network"`
	Name       string   `json:"name"`
	Version    string   `json:"version"`
	State      string   `json:"state"`
	Players    []string `json:"players"`
	MaxPlayers string   `json:"maxPlayers"`
	Events     []string `json:"events"`
}

// network is one network the plugin knows of. Guarded by Bridge.mu.
type network struct {
	id      string
	order   int // when it was first seen; the first keeps a channel two claim
	servers map[string]bool
	loaded  bool
	cfg     Config
	token   string
	seen    map[string]bool // players seen, to tell what players typed
	ui      uiState
}

type Bridge struct {
	panel panel
	ctx   context.Context
	stop  context.CancelFunc
	work  sync.WaitGroup

	// edit lets one change to saved settings happen at a time.
	edit sync.Mutex

	mu       sync.Mutex
	nets     map[string]*network
	bots     map[string]*bot
	count    int
	worlds   map[string]cachedWorld
	console  *bool // whether every console line was asked for
	throttle map[string]*throttle
	moved    map[string]time.Time // when a world's player list last changed
	joins    map[string]bool      // worlds a join was seen on, so their player lists can be trusted
	patterns map[string]pattern

	// Messages for the game wait by world, and the worlds take turns, so that
	// a busy channel only delays itself.
	toGame  map[string][]gameLine // guarded by mu
	turns   []string              // worlds with a line waiting
	waiting chan struct{}

	// When each bot last began a session or was asked to reconnect. It outlives
	// the connection: Discord counts sessions by the day.
	sessions    map[string]*clock
	reconnected map[string]time.Time

	// How long to leave between messages, shortened by tests.
	sendGap, gameGap, customGap time.Duration
	newGateway                  func(token string) *gateway
}

type cachedWorld struct {
	world
	at time.Time
}

type gameLine struct {
	server string
	parts  []map[string]string
}

// bot is one Discord bot, connected once however many networks use it.
type bot struct {
	id, token string
	app       string
	rest      *rest
	gw        *gateway
	ctx       context.Context
	stop      context.CancelFunc
	answering chan struct{} // bounds the commands being handled

	// guarded by Bridge.mu
	channels   []discordChannel
	cut        bool // there were too many to list them all
	public     bool // anyone may add the bot to their own Discord server
	listed     time.Time
	senders    map[string]*sender
	registered map[string]bool   // guilds that have the commands
	problems   map[string]string // channel → why the last message failed
}

func newBridge(p panel) *Bridge {
	b := &Bridge{
		panel: p, nets: map[string]*network{}, bots: map[string]*bot{}, worlds: map[string]cachedWorld{},
		throttle: map[string]*throttle{}, joins: map[string]bool{}, moved: map[string]time.Time{}, patterns: map[string]pattern{}, toGame: map[string][]gameLine{}, waiting: make(chan struct{}, 1),
		sessions: map[string]*clock{}, reconnected: map[string]time.Time{},
		sendGap: time.Second, gameGap: 500 * time.Millisecond, customGap: time.Second, newGateway: newGateway,
	}
	b.ctx, b.stop = context.WithCancel(context.Background())
	return b
}

func (b *Bridge) start() {
	b.subscribe()
	b.work.Go(b.intoGame)
}

func (b *Bridge) close() {
	b.stop()
	b.work.Wait()
}

func (b *Bridge) added(server, id string) {
	b.mu.Lock()
	n := b.netLocked(id)
	n.servers[server] = true
	delete(b.worlds, server)
	b.mu.Unlock()
	if err := b.load(id); err != nil {
		log.Print("reading settings: ", err)
	}
	b.reconcile()
	b.subscribe()
}

func (b *Bridge) removed(server, id string) {
	b.mu.Lock()
	delete(b.worlds, server)
	if n := b.nets[id]; n != nil {
		delete(n.servers, server)
		// Forgotten with its last world: what it saved is read again if it
		// comes back.
		if len(n.servers) == 0 {
			delete(b.nets, id)
		}
	}
	b.mu.Unlock()
	b.reconcile()
	b.subscribe()
}

// errNotHere is for a network the panel hasn't said the plugin is on: a page or
// an action must not bring back one that was removed.
var errNotHere = errors.New("the plugin isn't on these servers; try again")

// netLocked makes the network if need be. Only added may call it.
func (b *Bridge) netLocked(id string) *network {
	n := b.nets[id]
	if n == nil {
		b.count++
		n = &network{id: id, order: b.count, servers: map[string]bool{}, seen: map[string]bool{}}
		b.nets[id] = n
	}
	return n
}

func (b *Bridge) stored(network, key string, into any) error {
	var saved struct {
		Value json.RawMessage `json:"value"`
	}
	if err := b.panel.Call("storage.get", map[string]any{"network": network, "key": key}, &saved); err != nil {
		return err
	}
	if len(saved.Value) == 0 || string(saved.Value) == "null" {
		return nil
	}
	return json.Unmarshal(saved.Value, into)
}

func (b *Bridge) store(network, key string, value any) error {
	return b.panel.Call("storage.set", map[string]any{"network": network, "key": key, "value": value}, nil)
}

// load reads a network's settings, once.
func (b *Bridge) load(id string) error {
	b.edit.Lock()
	defer b.edit.Unlock()
	b.mu.Lock()
	n := b.nets[id]
	loaded := n != nil && n.loaded
	b.mu.Unlock()
	if n == nil {
		return errNotHere
	}
	if loaded {
		return nil
	}
	var cfg Config
	var token string
	if err := b.stored(id, "config", &cfg); err != nil {
		return err
	}
	if err := b.stored(id, "token", &token); err != nil {
		return err
	}
	b.mu.Lock()
	n.cfg, n.token, n.loaded = cfg, token, true
	b.mu.Unlock()
	return nil
}

// change edits a network's settings and saves them.
func (b *Bridge) change(id string, edit func(*Config) error) error {
	if err := b.load(id); err != nil {
		return err
	}
	b.edit.Lock()
	defer b.edit.Unlock()
	b.mu.Lock()
	n := b.nets[id]
	if n == nil {
		b.mu.Unlock()
		return errNotHere
	}
	cfg := n.cfg.clone()
	b.mu.Unlock()
	if err := edit(&cfg); err != nil {
		return err
	}
	if err := b.store(id, "config", cfg); err != nil {
		return err
	}
	b.mu.Lock()
	n.cfg = cfg
	b.mu.Unlock()
	return nil
}

// subscribe asks for events. Every console line is asked for only while an
// added event needs them.
func (b *Bridge) subscribe() {
	b.mu.Lock()
	console := false
	for _, n := range b.nets {
		console = console || slices.ContainsFunc(n.cfg.Custom, func(c Custom) bool { return c.On })
	}
	if b.console != nil && *b.console == console {
		b.mu.Unlock()
		return
	}
	b.console = &console
	b.mu.Unlock()
	types := make([]string, len(eventKinds))
	for i, k := range eventKinds {
		types[i] = k.ID
	}
	if err := b.panel.Call("events.subscribe", map[string]any{"types": types, "console": console}, nil); err != nil {
		// Refused until there is a server: ask again then.
		b.mu.Lock()
		b.console = nil
		b.mu.Unlock()
	}
}

// reconcile connects the bots that are used and disconnects the others.
func (b *Bridge) reconcile() {
	b.mu.Lock()
	defer b.mu.Unlock()
	wanted := map[string]*network{}
	for _, n := range b.ordered() {
		if n.cfg.Bot.ID != "" && n.token != "" && wanted[n.cfg.Bot.ID] == nil {
			wanted[n.cfg.Bot.ID] = n
		}
	}
	for id, bt := range b.bots {
		if n := wanted[id]; n == nil || n.token != bt.token {
			bt.stop()
			delete(b.bots, id)
		}
	}
	for id, n := range wanted {
		if b.bots[id] == nil && b.ctx.Err() == nil {
			b.bots[id] = b.connectLocked(n.cfg.Bot, n.token)
		} else if bt := b.bots[id]; bt != nil {
			b.work.Go(func() { b.register(bt) })
		}
	}
}

// ordered lists the networks that have a world, oldest first.
func (b *Bridge) ordered() []*network {
	out := slices.DeleteFunc(slices.Collect(maps.Values(b.nets)), func(n *network) bool { return len(n.servers) == 0 })
	slices.SortFunc(out, func(x, y *network) int { return x.order - y.order })
	return out
}

func (b *Bridge) connectLocked(info Bot, token string) *bot {
	bt := &bot{id: info.ID, app: info.App, token: token, rest: newRest(token), gw: b.newGateway(token),
		senders: map[string]*sender{}, registered: map[string]bool{}, problems: map[string]string{},
		answering: make(chan struct{}, 8)}
	bt.ctx, bt.stop = context.WithCancel(b.ctx)
	if b.sessions[info.ID] == nil {
		b.sessions[info.ID] = &clock{}
	}
	bt.gw.sessions = b.sessions[info.ID]
	bt.gw.message = func(m discordMessage) { b.fromDiscord(bt, m) }
	bt.gw.interaction = func(i interaction) {
		select {
		case bt.answering <- struct{}{}:
			b.work.Go(func() {
				defer func() { <-bt.answering }()
				b.command(bt, i)
			})
		default: // Discord tells the person it wasn't answered
		}
	}
	bt.gw.changed = func() {
		b.work.Go(func() {
			if state, _ := bt.gw.status(); state == connected {
				b.register(bt)
			}
			_ = b.panel.Call("page.changed", map[string]any{}, nil)
		})
	}
	b.work.Go(func() { bt.gw.run(bt.ctx) })
	return bt
}

// register gives the commands to each Discord server a linked channel is in.
func (b *Bridge) register(bt *bot) {
	b.mu.Lock()
	var guilds []string
	for _, n := range b.ordered() {
		if n.cfg.Bot.ID != bt.id {
			continue
		}
		channels := []Channel{n.cfg.Channel}
		for server := range n.servers {
			channels = append(channels, n.cfg.Worlds[server])
		}
		for _, ch := range channels {
			if ch.Guild != "" && !bt.registered[ch.Guild] {
				bt.registered[ch.Guild] = true
				guilds = append(guilds, ch.Guild)
			}
		}
	}
	b.mu.Unlock()
	for _, guild := range guilds {
		if err := bt.rest.registerCommands(bt.ctx, bt.app, guild); err != nil {
			log.Print("adding the commands to a Discord server: ", err)
			b.mu.Lock()
			delete(bt.registered, guild)
			b.mu.Unlock()
		}
	}
}

// ownerLocked is the network a channel belongs to, for one bot.
func (b *Bridge) ownerLocked(botID, channel string) *network {
	for _, n := range b.ordered() {
		if n.cfg.Bot.ID == botID && slices.Contains(n.cfg.claims(n.servers), channel) {
			return n
		}
	}
	return nil
}

// linkedLocked returns the network a channel's messages and commands are for,
// and the worlds that use the channel.
func (b *Bridge) linkedLocked(botID, channel string) (*network, []string) {
	n := b.ownerLocked(botID, channel)
	if n == nil {
		return nil, nil
	}
	var worlds []string
	for server := range n.servers {
		if n.cfg.channelFor(server).ID == channel {
			worlds = append(worlds, server)
		}
	}
	slices.Sort(worlds)
	return n, worlds
}

// world describes a server, asking the panel when what is known is old.
func (b *Bridge) world(server string, maxAge time.Duration) (world, error) {
	b.mu.Lock()
	c, ok := b.worlds[server]
	b.mu.Unlock()
	if ok && time.Since(c.at) < maxAge {
		return c.world, nil
	}
	var w world
	if err := b.panel.Call("servers.get", map[string]any{"server": server}, &w); err != nil {
		if ok {
			return c.world, nil
		}
		return world{ID: server, Name: server}, err
	}
	b.mu.Lock()
	b.worlds[server] = cachedWorld{w, time.Now()}
	if n := b.nets[w.Network]; n != nil {
		for _, p := range w.Players {
			n.remember(p)
		}
	}
	b.mu.Unlock()
	return w, nil
}

func (n *network) remember(player string) {
	if player != "" && len(n.seen) < 2000 {
		n.seen[player] = true
	}
}

// --- To Discord ---

func (b *Bridge) event(e pluginkit.Event) {
	b.mu.Lock()
	n := b.nets[e.Network]
	if n == nil || !n.servers[e.Server] || n.cfg.Bot.ID == "" {
		b.mu.Unlock()
		return
	}
	if e.Type == eventJoin || e.Type == eventLeave || e.Type == eventMove {
		b.moved[e.Server] = time.Now()
		if e.From != "" {
			b.moved[e.From] = time.Now()
		}
	}
	if e.Type == eventJoin || e.Type == eventMove {
		n.remember(e.Player)
		b.joins[e.Server] = true
	}
	cfg := n.cfg
	players := n.seen
	b.mu.Unlock()

	if e.Type == "console" {
		for _, c := range cfg.Custom {
			if !c.On {
				continue
			}
			b.mu.Lock()
			values, ok := b.matchLocked(c, e.Line, players)
			b.mu.Unlock()
			if ok {
				b.custom(n, c, e.Server, values)
			}
		}
		return
	}
	k, ok := kindOf(e.Type)
	if !ok {
		return
	}
	s := cfg.setting(k)
	if !s.On {
		return
	}
	result := "finished"
	if e.OK != nil && !*e.OK {
		result = "failed"
	}
	values := map[string]string{
		"player": e.Player, "message": e.Message, "title": e.Title, "version": e.Version, "result": result,
	}
	if e.Type == eventMove {
		w, _ := b.world(e.From, 30*time.Second)
		values["from"] = w.Name
	}
	b.publish(n, e.Server, s.Channel, s.Text, values)
}

const (
	eventJoin  = "join"
	eventLeave = "leave"
	eventMove  = "move" // to another world of the network
)

// matchLocked matches an added event, compiling its pattern once: a busy console
// is many lines a second.
func (b *Bridge) matchLocked(c Custom, line string, players map[string]bool) (map[string]string, bool) {
	key := fmt.Sprint(c.Typed, "\x00", c.Pattern)
	p, known := b.patterns[key]
	if !known {
		var err error
		if p, err = compile(c.Pattern, c.Typed); err != nil {
			return nil, false
		}
		if len(b.patterns) >= 500 {
			clear(b.patterns)
		}
		b.patterns[key] = p
	}
	return p.match(line, players, c.Typed)
}

// publish sends one event's message. override is the event's own channel.
func (b *Bridge) publish(n *network, server string, override Channel, text string, values map[string]string) {
	w, _ := b.world(server, 30*time.Second)
	values["server"] = w.Name

	b.mu.Lock()
	defer b.mu.Unlock()
	bt := b.bots[n.cfg.Bot.ID]
	if bt == nil {
		return
	}
	channel := n.cfg.channelFor(server)
	if override.ID != "" {
		channel = override
	}
	if channel.ID == "" || b.ownerLocked(bt.id, channel.ID) != n {
		return
	}
	line := render(text, values)
	// A channel several worlds share says which one.
	if len(n.servers) > 1 {
		sharing := 0
		for other := range n.servers {
			if n.cfg.channelFor(other).ID == channel.ID {
				sharing++
			}
		}
		// A move already names where the player went.
		if (sharing != 1 || override.ID != "") && values["from"] == "" {
			line = `\[` + escape(w.Name) + `\] ` + line
		}
	}
	b.sendLocked(bt, channel.ID, line)
}

// throttle holds an added event to one message a gap.
type throttle struct {
	until time.Time
	left  int
}

func (b *Bridge) custom(n *network, c Custom, server string, values map[string]string) {
	key := n.id + "\x00" + c.ID
	b.mu.Lock()
	t := b.throttle[key]
	if t == nil {
		t = &throttle{}
		b.throttle[key] = t
	}
	if time.Now().Before(t.until) {
		t.left++
		if t.left == 1 {
			after := time.Until(t.until)
			b.work.Go(func() {
				if wait(b.ctx, after) != nil {
					return
				}
				b.mu.Lock()
				left := t.left
				t.left, t.until = 0, time.Now().Add(b.customGap)
				b.mu.Unlock()
				b.publish(n, server, c.Channel, "({number} more “{name}” messages were left out)",
					map[string]string{"number": fmt.Sprint(left), "name": c.Name})
			})
		}
		b.mu.Unlock()
		return
	}
	t.until = time.Now().Add(b.customGap)
	b.mu.Unlock()
	b.publish(n, server, c.Channel, c.Text, values)
}

// sender sends one channel's messages in order, joining those that wait.
type sender struct {
	lines []string
	lost  int
	busy  bool
}

const maxWaiting = 100

func (b *Bridge) sendLocked(bt *bot, channel, line string) {
	s := bt.senders[channel]
	if s == nil {
		s = &sender{}
		bt.senders[channel] = s
	}
	if len(s.lines) >= maxWaiting {
		s.lines = s.lines[1:]
		s.lost++
	}
	s.lines = append(s.lines, cutRunes(line, maxDiscordText))
	if !s.busy {
		s.busy = true
		b.work.Go(func() { b.drain(bt, channel, s) })
	}
}

// next takes as many waiting lines as fit one message.
func (s *sender) next() string {
	if s.lost > 0 {
		s.lines = append([]string{fmt.Sprintf("(%d messages were left out)", s.lost)}, s.lines...)
		s.lost = 0
	}
	var out strings.Builder
	size := 0
	for len(s.lines) > 0 {
		n := utf8.RuneCountInString(s.lines[0])
		if size > 0 && size+n+1 > maxDiscordText {
			break
		}
		if size > 0 {
			out.WriteByte('\n')
			size++
		}
		out.WriteString(s.lines[0])
		size += n
		s.lines = s.lines[1:]
	}
	return out.String()
}

func (b *Bridge) drain(bt *bot, channel string, s *sender) {
	for {
		// A moment for a burst to gather.
		if wait(bt.ctx, b.sendGap/4) != nil {
			return
		}
		b.mu.Lock()
		content := s.next()
		if content == "" {
			s.busy = false
			b.mu.Unlock()
			return
		}
		b.mu.Unlock()
		err := bt.rest.send(bt.ctx, channel, content)
		if bt.ctx.Err() != nil {
			return
		}
		b.mu.Lock()
		before := bt.problems[channel]
		problem := ""
		if err != nil {
			problem = describe(err)
			log.Print("sending a message: ", err)
			bt.problems[channel] = problem
		} else {
			delete(bt.problems, channel)
		}
		b.mu.Unlock()
		if before != problem {
			_ = b.panel.Call("page.changed", map[string]any{}, nil)
		}
		if wait(bt.ctx, b.sendGap*3/4) != nil {
			return
		}
	}
}

// --- Into the game ---

// fromDiscord queues a message for the worlds that use its channel. It runs on
// the connection, so it never waits.
func (b *Bridge) fromDiscord(bt *bot, m discordMessage) {
	b.mu.Lock()
	_, worlds := b.linkedLocked(bt.id, m.ChannelID)
	names := map[string]string{}
	for _, c := range bt.channels {
		names[c.ID] = c.Name
	}
	b.mu.Unlock()
	if len(worlds) == 0 {
		return
	}
	name, text, ok := gameText(m, names)
	if !ok {
		return
	}
	prefix, name := "[Discord] ", name+": "
	text = cutRunes(text, maxGameText-utf8.RuneCountInString(prefix+name))
	parts := []map[string]string{{"text": prefix, "color": "blue"}, {"text": name, "color": "aqua"}, {"text": text}}
	b.mu.Lock()
	for _, server := range worlds {
		b.queueLocked(gameLine{server, parts})
	}
	b.mu.Unlock()
}

// maxGameWaiting is how many messages wait for one world.
const maxGameWaiting = 10

func (b *Bridge) queueLocked(line gameLine) {
	waiting := b.toGame[line.server]
	if len(waiting) >= maxGameWaiting {
		return // more than the game can be told
	}
	if len(waiting) == 0 {
		b.turns = append(b.turns, line.server)
	}
	b.toGame[line.server] = append(waiting, line)
	select {
	case b.waiting <- struct{}{}:
	default:
	}
}

// nextLine takes the oldest line of the world whose turn it is.
func (b *Bridge) nextLine() (gameLine, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.turns) == 0 {
		return gameLine{}, false
	}
	server := b.turns[0]
	b.turns = b.turns[1:]
	line := b.toGame[server][0]
	if rest := b.toGame[server][1:]; len(rest) > 0 {
		b.toGame[server] = rest
		b.turns = append(b.turns, server)
	} else {
		delete(b.toGame, server)
	}
	return line, true
}

// intoGame sends the queues at a pace that leaves calls for everything else: a
// plugin gets 300 a minute.
func (b *Bridge) intoGame() {
	for b.ctx.Err() == nil {
		line, ok := b.nextLine()
		if !ok {
			select {
			case <-b.ctx.Done():
				return
			case <-b.waiting:
			}
			continue
		}
		if b.nobodyOn(line.server) {
			continue
		}
		// A server that isn't running refuses, which is nothing to report.
		_ = b.panel.Call("message.send", map[string]any{"server": line.server, "parts": line.parts}, nil)
		if wait(b.ctx, b.gameGap) != nil {
			return
		}
	}
}

// nobodyOn says whether there is no one to hear a message. The game would only
// note that on its console. A world where no join was ever seen is sent to all
// the same: a plugin there may word joins so that the panel misses them.
func (b *Bridge) nobodyOn(server string) bool {
	b.mu.Lock()
	seen, age := b.joins[server], 10*time.Second
	if b.moved[server].After(b.worlds[server].at) {
		age = time.Second
	}
	b.mu.Unlock()
	if !seen {
		return false
	}
	w, err := b.world(server, age)
	return err == nil && len(w.Players) == 0
}
