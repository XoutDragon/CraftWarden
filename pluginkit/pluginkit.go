// Package pluginkit handles the messages between a CraftWarden plugin and the
// panel, so that a plugin holds only its own work. PLUGINS.md describes the
// messages themselves.
package pluginkit

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
	"log"
	"os"
	"slices"
	"sync"
)

// MaxMessage is the largest message either side sends, newline included.
const MaxMessage = 1 << 20

// Plugin talks to the panel. Set the handlers, then call Run.
type Plugin struct {
	// Added and Removed are told which servers have the plugin turned on, and
	// the network each is in. It is installed on networks, which have one or
	// more servers.
	Added, Removed func(server, network string)
	// Event is called for one event at a time, in order.
	Event func(Event)
	// Dropped is told how many events were lost because Event was too slow.
	Dropped func(count int)
	Page    func(network, view string) (Page, error)
	// PageFor is Page, told also who asks and from which server. Set one of them.
	PageFor func(PageRequest) (Page, error)
	Action  func(Action) (ActionResult, error)
	// Start runs once messages are being read, so it can call the panel.
	Start func()

	in  io.Reader
	out io.Writer

	writing sync.Mutex // one message at a time goes out

	mu      sync.Mutex
	nextID  int64
	pending map[int64]chan message
	closed  bool

	// Notifications waiting for their handlers: every server.added and
	// server.removed, and at most maxEvents events, in the order they came.
	queue  []message
	events int // how many of them are events
	lost   int // events dropped since Dropped was told
	ready  *sync.Cond
}

// maxEvents is how many events wait for a slow Event handler before the oldest
// are dropped.
const maxEvents = 1000

type message struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      *int64          `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *Error          `json:"error,omitempty"`
}

// Error is what a call the panel refused returns.
type Error struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (e *Error) Error() string { return e.Message }

// New makes a plugin that talks over standard input and output. Write logs to
// standard error, as the log package does.
func New() *Plugin { return NewOn(os.Stdin, os.Stdout) }

// NewOn is New over other streams, for tests.
func NewOn(in io.Reader, out io.Writer) *Plugin {
	return &Plugin{in: in, out: out, pending: map[int64]chan message{}}
}

var errClosed = errors.New("the panel has gone")

func (p *Plugin) send(m message) error {
	m.JSONRPC = "2.0"
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	if len(b) >= MaxMessage {
		return errors.New("the message is larger than 1 MB")
	}
	// Not p.mu: a write can wait for the panel, and reading must go on.
	p.writing.Lock()
	defer p.writing.Unlock()
	_, err = p.out.Write(append(b, '\n'))
	return err
}

// Call runs one of the panel's methods. result may be nil.
func (p *Plugin) Call(method string, params, result any) error {
	raw, err := json.Marshal(params)
	if err != nil {
		return err
	}
	answer := make(chan message, 1)
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return errClosed
	}
	p.nextID++
	id := p.nextID
	p.pending[id] = answer
	p.mu.Unlock()
	defer func() {
		p.mu.Lock()
		delete(p.pending, id)
		p.mu.Unlock()
	}()
	if err := p.send(message{ID: &id, Method: method, Params: raw}); err != nil {
		return err
	}
	m, ok := <-answer
	switch {
	case !ok:
		return errClosed
	case m.Error != nil:
		return m.Error
	case result == nil:
		return nil
	}
	return json.Unmarshal(m.Result, result)
}

// Run reads messages until the panel says to shut down or closes the input,
// which is when a plugin has to exit.
func (p *Plugin) Run() error {
	// Notifications are handled in order, away from the reader, so that a
	// handler can call the panel. The reader never waits for a handler: the
	// answer such a call needs comes after whatever is already on the way.
	p.ready = sync.NewCond(&p.mu)
	var workers sync.WaitGroup
	workers.Go(p.handle)
	if p.Start != nil {
		workers.Go(p.Start)
	}

	r := bufio.NewReaderSize(p.in, MaxMessage)
	var err error
	for {
		var line []byte
		line, err = r.ReadSlice('\n')
		if err != nil {
			break
		}
		var m message
		if json.Unmarshal(line, &m) != nil {
			log.Print("pluginkit: a message could not be read")
			continue
		}
		if m.Method == "shutdown" {
			break
		}
		switch {
		case m.Method == "" && m.ID != nil:
			p.mu.Lock()
			if ch := p.pending[*m.ID]; ch != nil {
				ch <- m
				delete(p.pending, *m.ID)
			}
			p.mu.Unlock()
		case m.ID != nil:
			go p.asked(m)
		default:
			p.enqueue(m)
		}
	}
	p.mu.Lock()
	p.closed = true
	for id, ch := range p.pending {
		close(ch)
		delete(p.pending, id)
	}
	p.ready.Signal()
	p.mu.Unlock()
	workers.Wait()
	if errors.Is(err, io.EOF) {
		err = nil
	}
	return err
}

// enqueue keeps a notification for its handler without ever waiting.
func (p *Plugin) enqueue(m message) {
	p.mu.Lock()
	defer p.mu.Unlock()
	switch m.Method {
	case "events.dropped":
		var in struct {
			Count int `json:"count"`
		}
		if json.Unmarshal(m.Params, &in) == nil {
			p.lost += in.Count
		}
	case "event":
		if p.events >= maxEvents {
			oldest := slices.IndexFunc(p.queue, func(q message) bool { return q.Method == "event" })
			if oldest == 0 {
				p.queue = p.queue[1:]
			} else {
				p.queue = slices.Delete(p.queue, oldest, oldest+1)
			}
			p.events--
			p.lost++
		}
		p.events++
		p.queue = append(p.queue, m)
	default:
		p.queue = append(p.queue, m)
	}
	p.ready.Signal()
}

// handle gives the waiting notifications to their handlers, until the panel has
// gone and none are left.
func (p *Plugin) handle() {
	for {
		p.mu.Lock()
		for len(p.queue) == 0 && p.lost == 0 && !p.closed {
			p.ready.Wait()
		}
		if p.lost > 0 {
			lost := p.lost
			p.lost = 0
			p.mu.Unlock()
			if p.Dropped != nil {
				p.Dropped(lost)
			}
			continue
		}
		if len(p.queue) == 0 {
			p.mu.Unlock()
			return
		}
		m := p.queue[0]
		p.queue = p.queue[1:]
		if m.Method == "event" {
			p.events--
		}
		p.mu.Unlock()
		p.notified(m)
	}
}

func (p *Plugin) notified(m message) {
	var server struct {
		Server  string `json:"server"`
		Network string `json:"network"`
	}
	switch m.Method {
	case "event":
		var e Event
		if json.Unmarshal(m.Params, &e) == nil && p.Event != nil {
			p.Event(e)
		}
		return
	}
	if json.Unmarshal(m.Params, &server) != nil {
		return
	}
	switch {
	case m.Method == "server.added" && p.Added != nil:
		p.Added(server.Server, server.Network)
	case m.Method == "server.removed" && p.Removed != nil:
		p.Removed(server.Server, server.Network)
	}
}

// asked answers a request from the panel.
func (p *Plugin) asked(m message) {
	var result any
	var err error
	switch {
	case m.Method == "page.get" && (p.PageFor != nil || p.Page != nil):
		var in PageRequest
		if err = json.Unmarshal(m.Params, &in); err == nil && p.PageFor != nil {
			result, err = p.PageFor(in)
		} else if err == nil {
			result, err = p.Page(in.Network, in.View)
		}
	case m.Method == "page.action" && p.Action != nil:
		var in Action
		if err = json.Unmarshal(m.Params, &in); err == nil {
			result, err = p.Action(in)
		}
	default:
		err = &Error{Code: -32601, Message: "the plugin doesn't have " + m.Method}
	}
	answer := message{ID: m.ID}
	if err == nil {
		answer.Result, err = json.Marshal(result)
	}
	if err != nil {
		var e *Error
		if !errors.As(err, &e) {
			e = &Error{Code: -32000, Message: err.Error()}
		}
		answer.Result, answer.Error = nil, e
	}
	if err := p.send(answer); err != nil {
		log.Print("pluginkit: ", err)
	}
}
