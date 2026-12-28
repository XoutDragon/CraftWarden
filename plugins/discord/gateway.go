package main

// The connection Discord sends messages and commands over. It is made outward,
// so no port has to be open.

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"math/rand/v2"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
)

const (
	intentGuildMessages  = 1 << 9
	intentMessageContent = 1 << 15

	opDispatch       = 0
	opHeartbeat      = 1
	opIdentify       = 2
	opResume         = 6
	opReconnect      = 7
	opInvalidSession = 9
	opHello          = 10
	opAck            = 11

	closeBadToken       = 4004
	closeBadSeq         = 4007
	closeTimedOut       = 4009
	closeBadShard       = 4010
	closeSharding       = 4011
	closeBadVersion     = 4012
	closeBadIntents     = 4013
	closeIntentDisabled = 4014
)

// The states a connection is in.
const (
	connecting = "connecting"
	connected  = "connected"
	rejected   = "rejected" // the token: a person has to act
	refused    = "refused"  // anything else that trying again won't change
)

type gateway struct {
	token string
	// message and interaction are called in the order things arrive.
	message     func(discordMessage)
	interaction func(interaction)
	// changed is told when state or contentOff did.
	changed func()

	// backoff is the first wait before connecting again; identifyGap the
	// shortest time between two new sessions.
	backoff, identifyGap time.Duration
	sessions             *clock

	mu         sync.Mutex
	state      string
	contentOff bool // Message Content is off in Discord's developer page

	session, resumeURL string
	seq                atomic.Int64
}

func newGateway(token string) *gateway {
	return &gateway{token: token, state: connecting, sessions: &clock{}, backoff: time.Second, identifyGap: 5 * time.Second}
}

func (g *gateway) status() (state string, contentOff bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.state, g.contentOff
}

func (g *gateway) set(state string) {
	g.mu.Lock()
	different := g.state != state
	g.state = state
	g.mu.Unlock()
	if different && g.changed != nil {
		g.changed()
	}
}

// clock spaces out a bot's new sessions, across its connections.
type clock struct {
	mu   sync.Mutex
	next time.Time
}

// wait takes the next free moment and waits for it.
func (c *clock) wait(ctx context.Context, gap time.Duration) error {
	c.mu.Lock()
	at := time.Now()
	if c.next.After(at) {
		at = c.next
	}
	c.next = at.Add(gap)
	c.mu.Unlock()
	return wait(ctx, time.Until(at))
}

type payload struct {
	Op int             `json:"op"`
	D  json.RawMessage `json:"d"`
	S  *int64          `json:"s,omitempty"`
	T  string          `json:"t,omitempty"`
}

// run keeps connected until ctx ends or trying again is pointless.
func (g *gateway) run(ctx context.Context) {
	delay := g.backoff
	for ctx.Err() == nil {
		if g.session == "" && g.sessions.wait(ctx, g.identifyGap) != nil {
			return
		}
		ready, err := g.connect(ctx)
		if ctx.Err() != nil {
			return
		}
		if ready {
			delay = g.backoff
		}
		switch code := websocket.CloseStatus(err); code {
		case closeBadToken:
			g.set(rejected)
			return
		case closeBadShard, closeSharding, closeBadVersion, closeBadIntents:
			log.Printf("Discord closed the connection for good, code %d", code)
			g.set(refused)
			return
		case closeIntentDisabled:
			g.mu.Lock()
			had := g.contentOff
			g.contentOff = true
			g.mu.Unlock()
			if had {
				g.set(refused)
				return
			}
			g.forget()
			log.Print("Message Content is off for this bot; connecting without it")
			if g.changed != nil {
				g.changed()
			}
			continue
		case closeBadSeq, closeTimedOut:
			g.forget()
		}
		g.set(connecting)
		log.Print("Discord connection lost: ", g.redact(err))
		// A little more than the delay, so many bots don't return at once.
		if wait(ctx, delay+time.Duration(rand.Int64N(int64(delay)/2+1))) != nil {
			return
		}
		delay = min(delay*2, time.Minute)
	}
}

func (g *gateway) redact(err error) string {
	if err == nil {
		return "closed"
	}
	return strings.ReplaceAll(err.Error(), g.token, "(token)")
}

func (g *gateway) forget() {
	g.session, g.resumeURL = "", ""
	g.seq.Store(0)
}

// usable says whether an address Discord gave is one of its own: the token is
// sent there.
func usable(address string) bool {
	u, err := url.Parse(address)
	if err != nil {
		return false
	}
	if gatewayBase != "wss://gateway.discord.gg" { // a test build
		return true
	}
	return u.Scheme == "wss" && u.User == nil && u.Port() == "" && strings.HasSuffix(u.Hostname(), ".discord.gg")
}

// connect runs one connection to its end, and says whether it got as far as
// being ready.
func (g *gateway) connect(ctx context.Context) (ready bool, err error) {
	address := gatewayBase
	if g.session != "" && usable(g.resumeURL) {
		address = g.resumeURL
	}
	dialing, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	conn, _, err := websocket.Dial(dialing, strings.TrimSuffix(address, "/")+"/?v=10&encoding=json", nil)
	if err != nil {
		return false, err
	}
	defer conn.CloseNow()
	conn.SetReadLimit(16 << 20)

	alive, end := context.WithCancel(context.Background())
	defer end()
	// Closing this way tells Discord the bot has left. Other ways keep the
	// session to resume.
	stop := context.AfterFunc(ctx, func() { _ = conn.Close(websocket.StatusNormalClosure, "") })
	defer stop()

	send := func(op int, d any) error {
		raw, err := json.Marshal(d)
		if err != nil {
			return err
		}
		b, err := json.Marshal(payload{Op: op, D: raw})
		if err != nil {
			return err
		}
		writing, cancel := context.WithTimeout(alive, 10*time.Second)
		defer cancel()
		return conn.Write(writing, websocket.MessageText, b)
	}
	read := func(limit time.Duration) (payload, error) {
		reading, cancel := context.WithTimeout(alive, limit)
		defer cancel()
		var p payload
		_, b, err := conn.Read(reading)
		if err != nil {
			return p, err
		}
		return p, json.Unmarshal(b, &p)
	}

	hello, err := read(20 * time.Second)
	if err != nil {
		return false, err
	}
	var interval struct {
		Heartbeat int `json:"heartbeat_interval"`
	}
	if hello.Op != opHello || json.Unmarshal(hello.D, &interval) != nil || interval.Heartbeat <= 0 {
		return false, errors.New("Discord did not say hello")
	}
	every := time.Duration(interval.Heartbeat) * time.Millisecond

	var acked atomic.Bool
	acked.Store(true)
	beat := func() error {
		var seq any
		if n := g.seq.Load(); n > 0 {
			seq = n
		}
		return send(opHeartbeat, seq)
	}
	go func() {
		next := time.Duration(rand.Float64() * float64(every))
		for wait(alive, next) == nil {
			next = every
			// No answer to the last one: the connection is dead.
			if !acked.Swap(false) || beat() != nil {
				_ = conn.CloseNow()
				return
			}
		}
	}()

	g.mu.Lock()
	intents := intentGuildMessages
	if !g.contentOff {
		intents |= intentMessageContent
	}
	g.mu.Unlock()
	if g.session != "" {
		err = send(opResume, map[string]any{"token": g.token, "session_id": g.session, "seq": g.seq.Load()})
	} else {
		err = send(opIdentify, map[string]any{"token": g.token, "intents": intents,
			"properties": map[string]string{"os": "linux", "browser": "craftwarden", "device": "craftwarden"}})
	}
	if err != nil {
		return false, err
	}

	for {
		p, err := read(2 * every)
		if err != nil {
			return ready, err
		}
		if p.S != nil {
			g.seq.Store(*p.S)
		}
		switch p.Op {
		case opAck:
			acked.Store(true)
		case opHeartbeat:
			if err := beat(); err != nil {
				return ready, err
			}
		case opReconnect:
			return ready, errors.New("Discord asked to reconnect")
		case opInvalidSession:
			var resumable bool
			_ = json.Unmarshal(p.D, &resumable)
			if !resumable {
				g.forget()
			}
			return ready, errors.New("Discord ended the session")
		case opDispatch:
			switch p.T {
			case "READY":
				var r struct {
					Session string `json:"session_id"`
					Resume  string `json:"resume_gateway_url"`
				}
				if err := json.Unmarshal(p.D, &r); err != nil {
					return ready, err
				}
				g.session, g.resumeURL = r.Session, r.Resume
				ready = true
				g.set(connected)
			case "RESUMED":
				ready = true
				g.set(connected)
			case "MESSAGE_CREATE":
				var m discordMessage
				if json.Unmarshal(p.D, &m) == nil && g.message != nil {
					g.message(m)
				}
			case "INTERACTION_CREATE":
				var i interaction
				if json.Unmarshal(p.D, &i) == nil && g.interaction != nil {
					g.interaction(i)
				}
			}
		}
	}
}
