package main

// A stand-in for Discord, its API and its gateway, and one for CraftWarden.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"craftwarden/pluginkit"

	"github.com/coder/websocket"
)

const (
	goodToken = "fake.token.abcdefghijklmnopqrstuvwxyz"
	newToken  = "fake.token.ZYXWVUTSRQPONMLKJIHGFEDCBA"
	botID     = "100000000000000001"
	appID     = "100000000000000002"
	guildID   = "200000000000000001"
	chanA     = "300000000000000001"
	chanB     = "300000000000000002"
	chanC     = "300000000000000003"
	alice     = "400000000000000001" // may control
	viewer    = "400000000000000002" // may only look
	stranger  = "400000000000000003"
)

type call struct {
	method, path string
	body         map[string]any
	list         []any
}

type fakeDiscord struct {
	t      *testing.T
	server *httptest.Server
	url    string

	mu     sync.Mutex
	calls  []call
	tokens []string // accepted
	// gateway
	conns    []*websocket.Conn
	hellos   []map[string]any // identify and resume payloads, in order
	ops      []int
	contents bool // Message Content is allowed
	public   bool // anyone may add the bot
	guilds   int  // extra Discord servers the bot is in
	seq      int
	limit    int // the next sends answered 429
}

func newFakeDiscord(t *testing.T) *fakeDiscord {
	f := &fakeDiscord{t: t, tokens: []string{goodToken, newToken}, contents: true}
	f.server = httptest.NewServer(f)
	f.url = f.server.URL
	oldAPI, oldGateway := apiBase, gatewayBase
	apiBase, gatewayBase = f.url+"/api", "ws"+strings.TrimPrefix(f.url, "http")+"/gateway"
	t.Cleanup(func() {
		f.mu.Lock()
		for _, c := range f.conns {
			_ = c.CloseNow()
		}
		f.mu.Unlock()
		f.server.Close()
		apiBase, gatewayBase = oldAPI, oldGateway
	})
	return f
}

func (f *fakeDiscord) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if strings.HasPrefix(r.URL.Path, "/gateway") {
		f.gateway(w, r)
		return
	}
	body, _ := io.ReadAll(r.Body)
	c := call{method: r.Method, path: strings.TrimPrefix(r.URL.Path, "/api")}
	_ = json.Unmarshal(body, &c.body)
	_ = json.Unmarshal(body, &c.list)
	interactionCall := strings.HasPrefix(c.path, "/interactions/") || strings.HasPrefix(c.path, "/webhooks/")
	f.mu.Lock()
	ok := slices.ContainsFunc(f.tokens, func(token string) bool { return r.Header.Get("Authorization") == "Bot "+token })
	if !ok && !interactionCall {
		f.mu.Unlock()
		w.WriteHeader(401)
		return
	}
	if f.limit > 0 && strings.HasSuffix(c.path, "/messages") {
		f.limit--
		f.mu.Unlock()
		w.WriteHeader(429)
		fmt.Fprint(w, `{"retry_after": 0.2}`)
		return
	}
	f.calls = append(f.calls, c)
	f.mu.Unlock()
	switch {
	case c.path == "/users/@me":
		fmt.Fprintf(w, `{"id":%q,"username":"Warden","bot":true}`, botID)
	case c.path == "/oauth2/applications/@me":
		f.mu.Lock()
		defer f.mu.Unlock()
		fmt.Fprintf(w, `{"id":%q,"bot_public":%t}`, appID, f.public)
	case c.path == "/users/@me/guilds":
		f.mu.Lock()
		defer f.mu.Unlock()
		list := []map[string]string{{"id": guildID, "name": "Friends"}}
		for i := range f.guilds {
			list = append(list, map[string]string{"id": fmt.Sprintf("2000000000000001%02d", i), "name": "Strangers"})
		}
		_ = json.NewEncoder(w).Encode(list)
	case c.path == "/guilds/"+guildID+"/channels":
		fmt.Fprintf(w, `[{"id":%q,"name":"minecraft","type":0},{"id":%q,"name":"creative","type":0},{"id":%q,"name":"staff","type":0},
			{"id":"300000000000000008","name":"voice","type":2},{"id":"300000000000000009","name":"___hidden___","type":0,"flags":131072}]`, chanA, chanB, chanC)
	case strings.HasPrefix(c.path, "/guilds/"):
		fmt.Fprint(w, `[]`)
	default:
		w.WriteHeader(204)
	}
}

func (f *fakeDiscord) gateway(w http.ResponseWriter, r *http.Request) {
	conn, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	ctx := context.Background()
	write := func(v any) {
		b, _ := json.Marshal(v)
		_ = conn.Write(ctx, websocket.MessageText, b)
	}
	f.mu.Lock()
	f.conns = append(f.conns, conn)
	f.mu.Unlock()
	write(map[string]any{"op": opHello, "d": map[string]any{"heartbeat_interval": 200}})
	for {
		_, b, err := conn.Read(ctx)
		if err != nil {
			return
		}
		var p struct {
			Op int            `json:"op"`
			D  map[string]any `json:"d"`
		}
		_ = json.Unmarshal(b, &p)
		f.mu.Lock()
		f.ops = append(f.ops, p.Op)
		if p.Op == opIdentify || p.Op == opResume {
			f.hellos = append(f.hellos, p.D)
		}
		contents := f.contents
		f.mu.Unlock()
		switch p.Op {
		case opHeartbeat:
			write(map[string]any{"op": opAck})
		case opIdentify:
			intents, _ := p.D["intents"].(float64)
			if !contents && int(intents)&intentMessageContent != 0 {
				_ = conn.Close(closeIntentDisabled, "Disallowed intent(s).")
				return
			}
			write(map[string]any{"op": 0, "t": "READY", "s": 1, "d": map[string]any{
				"session_id": "session-1", "resume_gateway_url": gatewayBase + "/resume"}})
		case opResume:
			write(map[string]any{"op": 0, "t": "RESUMED", "s": 2, "d": map[string]any{}})
		}
	}
}

// current is the newest connection.
func (f *fakeDiscord) current() *websocket.Conn {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.conns[len(f.conns)-1]
}

func (f *fakeDiscord) dispatch(kind string, d any) {
	f.mu.Lock()
	f.seq++
	seq := f.seq + 10
	f.mu.Unlock()
	b, _ := json.Marshal(map[string]any{"op": 0, "t": kind, "s": seq, "d": d})
	if err := f.current().Write(context.Background(), websocket.MessageText, b); err != nil {
		f.t.Error(err)
	}
}

// sent lists what was posted to a channel.
func (f *fakeDiscord) sent(channel string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, c := range f.calls {
		if c.method == "POST" && c.path == "/channels/"+channel+"/messages" {
			content, _ := c.body["content"].(string)
			mentions, _ := json.Marshal(c.body["allowed_mentions"])
			if string(mentions) != `{"parse":[]}` {
				f.t.Errorf("a message could ping: %s", mentions)
			}
			out = append(out, content)
		}
	}
	return out
}

func (f *fakeDiscord) sentText(channel string) string { return strings.Join(f.sent(channel), "\n") }

func (f *fakeDiscord) find(method, prefix string) []call {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []call
	for _, c := range f.calls {
		if c.method == method && strings.HasPrefix(c.path, prefix) {
			out = append(out, c)
		}
	}
	return out
}

// --- CraftWarden ---

type panelCall struct {
	method string
	params map[string]any
}

type fakePanel struct {
	mu      sync.Mutex
	storage map[string]json.RawMessage
	worlds  map[string]*world
	lines   map[string][]string
	calls   []panelCall
}

func newFakePanel() *fakePanel {
	return &fakePanel{storage: map[string]json.RawMessage{}, worlds: map[string]*world{}, lines: map[string][]string{}}
}

func (p *fakePanel) add(id, network, name string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.worlds[id] = &world{ID: id, Network: network, Name: name, Version: "26.4.1", State: "running", MaxPlayers: "20",
		Players: []string{}, Events: []string{"chat", "join", "leave", "move", "death", "advancement", "start", "stop", "crash", "backup", "update", "console"}}
}

func (p *fakePanel) Call(method string, params, result any) error {
	raw, _ := json.Marshal(params)
	var in map[string]any
	_ = json.Unmarshal(raw, &in)
	p.mu.Lock()
	defer p.mu.Unlock()
	p.calls = append(p.calls, panelCall{method, in})
	var out any = map[string]any{}
	server, _ := in["server"].(string)
	network, _ := in["network"].(string)
	key, _ := in["key"].(string)
	switch method {
	case "storage.get":
		out = map[string]any{"value": p.storage[network+"/"+key]}
	case "storage.set":
		if in["value"] == nil {
			delete(p.storage, network+"/"+key)
		} else {
			p.storage[network+"/"+key], _ = json.Marshal(in["value"])
		}
	case "servers.get":
		w := p.worlds[server]
		if w == nil {
			return errors.New("server not found")
		}
		out = w
	case "console.recent":
		out = append([]string{}, p.lines[server]...)
	case "servers.start", "servers.stop", "servers.restart":
		if p.worlds[server] == nil {
			return errors.New("server not found")
		}
		if method == "servers.start" && p.worlds[server].State == "running" {
			return errors.New("the server is already running")
		}
	}
	if result != nil {
		b, _ := json.Marshal(out)
		return json.Unmarshal(b, result)
	}
	return nil
}

func (p *fakePanel) made(method string) []panelCall {
	p.mu.Lock()
	defer p.mu.Unlock()
	var out []panelCall
	for _, c := range p.calls {
		if strings.HasPrefix(c.method, method) {
			out = append(out, c)
		}
	}
	return out
}

// --- Helpers ---

func start(t *testing.T, p *fakePanel) *Bridge {
	t.Helper()
	b := newBridge(p)
	b.sendGap, b.gameGap, b.customGap = 20*time.Millisecond, time.Millisecond, 100*time.Millisecond
	b.newGateway = func(token string) *gateway {
		g := newGateway(token)
		g.backoff, g.identifyGap = 10*time.Millisecond, 10*time.Millisecond
		return g
	}
	b.start()
	t.Cleanup(b.close)
	return b
}

func until(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(5 * time.Second); !ok(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("never happened: " + what)
		}
	}
}

func act(t *testing.T, b *Bridge, network, action string, values map[string]any) pluginkit.ActionResult {
	t.Helper()
	out, err := b.action(pluginkit.Action{Network: network, Action: action, Values: values})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func ok(t *testing.T, b *Bridge, network, action string, values map[string]any) {
	t.Helper()
	if out := act(t, b, network, action, values); out.Error != nil {
		t.Fatalf("%s: %s", action, out.Error.Message)
	}
}

func ready(t *testing.T, b *Bridge) {
	t.Helper()
	until(t, "connected", func() bool {
		b.mu.Lock()
		defer b.mu.Unlock()
		bt := b.bots[botID]
		if bt == nil {
			return false
		}
		state, _ := bt.gw.status()
		return state == connected
	})
}

// setUp connects a bot to a network with one world and links a channel.
func setUp(t *testing.T, b *Bridge, p *fakePanel, server, network, name, channel string) {
	t.Helper()
	p.add(server, network, name)
	b.added(server, network)
	ok(t, b, network, "connect", map[string]any{"token": goodToken})
	ready(t, b)
	ok(t, b, network, "channels", map[string]any{"channel": channel})
}
