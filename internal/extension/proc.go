package extension

// A plugin's process: starting it, the messages to and from it, restarting it
// after a crash and stopping it. PLUGINS.md describes the messages.

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"time"

	"craftwarden/internal/apierr"
	"craftwarden/internal/server"
	"craftwarden/internal/system"
	"craftwarden/internal/webapi"
	"craftwarden/pluginkit"
)

const (
	maxPluginMessage = pluginkit.MaxMessage
	pluginQueue      = 1000 // events waiting for a plugin
	pluginOutbox     = 256  // answers and requests waiting for it
	pluginAtOnce     = 16   // calls running
	pluginCalls      = 300  // calls a minute
	pluginFlood      = 3000 // messages a minute at which it is stopped

	// What people can make the panel ask a plugin for. They are refused, so
	// that nobody can get a plugin stopped, or use up its calls, by asking.
	pluginWaiting   = 8   // requests it has not answered
	pluginUserAsks  = 60  // a minute for one person
	pluginTotalAsks = 200 // a minute for everyone

	pluginCrashes     = 5 // this many in the window turn the plugin off
	pluginCrashWindow = 10 * time.Minute
)

// pluginProc keeps one plugin running for as long as quit is open.
type pluginProc struct {
	h    *Host
	id   string
	quit chan struct{}
	done chan struct{}
	prev chan struct{} // done of the one before, which may still be stopping

	// guarded by h.mu
	conn    *pluginConn // nil while the process is down
	problem string
}

// pluginConn is one run of a plugin's process.
type pluginConn struct {
	h      *Host
	id     string
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	out    chan []byte
	wake   chan struct{} // an event is waiting
	gone   chan struct{} // closed once the process has ended
	ctx    context.Context
	cancel context.CancelFunc
	slots  chan struct{}

	known map[string]string // servers it was told of, and their networks; guarded by h.mu

	mu      sync.Mutex
	why     error // why the panel stopped it
	events  [][]byte
	dropped int
	types   map[string]bool // events it subscribed to
	console bool            // and every console line
	nextID  int64
	pending map[int64]chan rpcMessage
	calls   minute
	lines   minute // messages, but not answers to the panel's requests
	asks    minute
	byUser  map[string]*minute
}

// minute counts what happened in the current minute.
type minute struct {
	start time.Time
	n     int
}

func (m *minute) add(now time.Time) int {
	if now.Sub(m.start) >= time.Minute {
		m.start, m.n = now, 0
	}
	m.n++
	return m.n
}

type rpcMessage struct {
	JSONRPC string           `json:"jsonrpc"`
	ID      json.RawMessage  `json:"id,omitempty"`
	Method  string           `json:"method,omitempty"`
	Params  json.RawMessage  `json:"params,omitempty"`
	Result  json.RawMessage  `json:"result,omitempty"`
	Error   *pluginkit.Error `json:"error,omitempty"`
}

// run starts the process and starts it again whenever it ends on its own,
// waiting longer each time.
func (p *pluginProc) run() {
	defer close(p.done)
	if p.prev != nil {
		<-p.prev // two copies would both answer
	}
	h := p.h
	delay := h.backoff
	var crashes []time.Time
	for {
		select {
		case <-p.quit:
			return
		default:
		}
		started := time.Now()
		c, err := h.start(p.id)
		if err == nil {
			h.mu.Lock()
			p.conn, p.problem = c, ""
			// Stopped while starting: reconcile has nothing to tell it.
			if h.procs[p.id] == p {
				p.syncLocked(h.activeLocked(p.id))
			}
			h.mu.Unlock()
			h.m.Hub.Notify()

			select {
			case <-c.gone:
			case <-p.quit:
				c.shutdown(h.stopWait)
				h.mu.Lock()
				p.conn = nil
				h.mu.Unlock()
				return
			}
			h.mu.Lock()
			p.conn = nil
			h.mu.Unlock()
			err = c.stopReason()
		}
		select {
		case <-p.quit:
			return
		default:
		}
		h.note(p.id, "CraftWarden: the plugin stopped: "+err.Error())
		now := time.Now()
		if now.Sub(started) >= pluginCrashWindow {
			delay = h.backoff
		}
		crashes = append(slices.DeleteFunc(crashes, func(t time.Time) bool { return now.Sub(t) >= pluginCrashWindow }), now)
		if len(crashes) >= pluginCrashes {
			h.giveUp(p, fmt.Sprintf("Turned off after stopping %d times in %d minutes. Its log says why; turn it on again to retry.",
				pluginCrashes, int(pluginCrashWindow/time.Minute)))
			return
		}
		h.mu.Lock()
		p.problem = "The plugin stopped and is being started again."
		h.mu.Unlock()
		h.m.Hub.Notify()
		select {
		case <-p.quit:
			return
		case <-time.After(delay):
		}
		delay = min(delay*2, h.backoffMax)
	}
}

// syncLocked tells the plugin which servers it gained and lost.
func (p *pluginProc) syncLocked(servers []string) {
	c := p.conn
	if c == nil {
		return
	}
	now := map[string]string{}
	for _, server := range servers {
		now[server] = p.h.m.Hooks.NetworkOf(server)
	}
	say := func(method, server, network string) {
		c.notify(method, map[string]string{"server": server, "network": network})
	}
	// A server that changed networks is removed from the old one first.
	for server, network := range c.known {
		if now[server] != network {
			delete(c.known, server)
			say("server.removed", server, network)
		}
	}
	for _, server := range servers {
		if c.known[server] == "" {
			c.known[server] = now[server]
			say("server.added", server, now[server])
		}
	}
}

// pluginEnv is all a plugin gets of the panel's environment, which can hold
// secrets meant for other programs.
func pluginEnv() []string {
	env := []string{"CRAFTWARDEN_PLUGIN=1"}
	for _, name := range []string{"PATH", "HOME", "USERPROFILE", "SystemRoot", "SystemDrive", "TEMP", "TMP", "TMPDIR",
		"LANG", "TZ", "SSL_CERT_FILE", "SSL_CERT_DIR"} {
		if v, ok := os.LookupEnv(name); ok {
			env = append(env, name+"="+v)
		}
	}
	return env
}

// start runs the plugin's program.
func (h *Host) start(id string) (*pluginConn, error) {
	h.mu.Lock()
	prog := h.programs[id]
	h.mu.Unlock()
	if prog == nil {
		return nil, errors.New("its program is gone")
	}
	dir := h.dir(id)
	work := filepath.Join(dir, "work")
	if err := os.MkdirAll(work, 0o700); err != nil {
		return nil, err
	}
	cmd := h.command(filepath.Join(dir, "program", filepath.FromSlash(prog.Programs[thisSystem()])))
	cmd.Dir = work
	if cmd.Env == nil {
		cmd.Env = pluginEnv()
	}
	system.Detach(cmd)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, into := io.Pipe()
	cmd.Stdout = into
	cmd.Stderr = h.LogFor(id)
	// Something it started may hold the pipes open after it ends.
	cmd.WaitDelay = 2 * time.Second
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("it could not be started: %w", err)
	}
	c := &pluginConn{
		h: h, id: id, cmd: cmd, stdin: stdin,
		out: make(chan []byte, pluginOutbox), wake: make(chan struct{}, 1), gone: make(chan struct{}),
		slots: make(chan struct{}, pluginAtOnce), known: map[string]string{},
		types: map[string]bool{}, pending: map[int64]chan rpcMessage{}, byUser: map[string]*minute{},
	}
	c.ctx, c.cancel = context.WithCancel(h.m.Ctx)
	// Not the panel's context: it is cancelled before plugins are stopped.
	ended, end := context.WithCancel(context.Background())
	read := make(chan struct{})
	go func() {
		defer close(read)
		c.read(stdout)
	}()
	go c.write(ended)
	go func() {
		err := cmd.Wait()
		system.KillRest(cmd.Process)
		into.Close()
		<-read
		if err == nil {
			err = errors.New("it exited on its own")
		}
		c.mu.Lock()
		if c.why == nil {
			c.why = err
		}
		c.mu.Unlock()
		c.cancel()
		end()
		close(c.gone)
	}()
	return c, nil
}

func (c *pluginConn) stopReason() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.why
}

// kill ends the process at once.
func (c *pluginConn) kill(why string) {
	c.mu.Lock()
	first := c.why == nil
	if first {
		c.why = errors.New(why)
	}
	c.mu.Unlock()
	if first {
		_ = system.KillTree(c.cmd.Process)
	}
}

// shutdown asks the plugin to exit, and makes it if it doesn't.
func (c *pluginConn) shutdown(wait time.Duration) {
	c.notify("shutdown", nil)
	select {
	case <-c.gone:
		return
	case <-time.After(wait):
	}
	c.kill("it did not stop when asked")
	<-c.gone
}

// post queues a message without ever waiting. A plugin that leaves hundreds of
// answers unread is not reading.
func (c *pluginConn) post(m rpcMessage) bool {
	m.JSONRPC = "2.0"
	b, err := json.Marshal(m)
	if err != nil || len(b) >= maxPluginMessage {
		return false
	}
	select {
	case c.out <- append(b, '\n'):
		return true
	default:
		go c.kill("it stopped reading what CraftWarden sends")
		return false
	}
}

func (c *pluginConn) notify(method string, params any) {
	raw, err := json.Marshal(params)
	if err != nil {
		log.Print(err)
		return
	}
	c.post(rpcMessage{Method: method, Params: raw})
}

// Wants says whether the plugin asked for a type of event.
func (c *pluginConn) Wants(event string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.wantsLocked(event)
}

func (c *pluginConn) wantsLocked(event string) bool {
	return c.types[event] || c.console && event == server.EventConsole
}

// Event queues one for a plugin that asked for its type, dropping the oldest
// when the queue is full. It never waits, as a server's console calls it.
func (c *pluginConn) Event(e pluginkit.Event) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.wantsLocked(e.Type) {
		return
	}
	e.Line, e.Message, e.Player, e.Title = server.CutLine(e.Line), server.CutLine(e.Message), server.CutLine(e.Player), server.CutLine(e.Title)
	raw, err := json.Marshal(e)
	if err != nil {
		return
	}
	b, err := json.Marshal(rpcMessage{JSONRPC: "2.0", Method: "event", Params: raw})
	if err != nil || len(b) >= maxPluginMessage {
		return
	}
	if len(c.events) >= pluginQueue {
		c.events = c.events[1:]
		c.dropped++
	}
	c.events = append(c.events, append(b, '\n'))
	select {
	case c.wake <- struct{}{}:
	default:
	}
}

// write sends what is queued: answers and requests first, then events.
func (c *pluginConn) write(ended context.Context) {
	send := func(b []byte) bool {
		_, err := c.stdin.Write(b)
		return err == nil
	}
	for {
		select {
		case b := <-c.out:
			if !send(b) {
				return
			}
			continue
		default:
		}
		c.mu.Lock()
		var next []byte
		dropped := c.dropped
		c.dropped = 0
		if len(c.events) > 0 {
			next, c.events = c.events[0], c.events[1:]
		}
		c.mu.Unlock()
		if dropped > 0 {
			note := fmt.Sprintf(`{"jsonrpc":"2.0","method":"events.dropped","params":{"count":%d}}`+"\n", dropped)
			if !send([]byte(note)) {
				return
			}
		}
		if next != nil {
			if !send(next) {
				return
			}
			continue
		}
		select {
		case b := <-c.out:
			if !send(b) {
				return
			}
		case <-c.wake:
		case <-ended.Done():
			return
		}
	}
}

// read handles what the plugin writes, a line at a time.
func (c *pluginConn) read(from *io.PipeReader) {
	// Whatever happens, keep taking its output so the process can end.
	defer func() { _, _ = io.Copy(io.Discard, from) }()
	r := bufio.NewReaderSize(from, maxPluginMessage)
	tooLong := false
	for {
		line, err := r.ReadSlice('\n')
		answered := err == nil && !tooLong && c.answered(line)
		if len(line) > 0 && !answered {
			c.mu.Lock()
			n := c.lines.add(time.Now())
			c.mu.Unlock()
			if n > pluginFlood {
				c.kill("it sent too many messages")
				return
			}
		}
		if answered {
			continue
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			if !tooLong {
				c.h.note(c.id, "CraftWarden: a message larger than 1 MB was thrown away")
			}
			tooLong = true
			continue
		}
		if err != nil {
			return
		}
		if tooLong {
			tooLong = false // the end of the long line
			continue
		}
		c.receive(line)
	}
}

// answered hands a line to the request it answers. Such a line is one the panel
// asked for, so it doesn't count towards pluginFlood.
func (c *pluginConn) answered(line []byte) bool {
	var m rpcMessage
	var id int64
	if json.Unmarshal(line, &m) != nil || m.Method != "" || json.Unmarshal(m.ID, &id) != nil {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	answer := c.pending[id]
	if answer == nil {
		return false
	}
	delete(c.pending, id)
	answer <- m
	return true
}

// allow counts a person's request to the plugin, and says whether it is one too
// many.
func (c *pluginConn) allow(user string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now()
	mine := c.byUser[user]
	if mine == nil {
		mine = &minute{}
		c.byUser[user] = mine
	}
	if mine.add(now) > pluginUserAsks || c.asks.add(now) > pluginTotalAsks {
		return apierr.New(429, "too many requests to this plugin; wait a minute")
	}
	return nil
}

func (c *pluginConn) receive(line []byte) {
	var m rpcMessage
	if json.Unmarshal(line, &m) != nil {
		c.h.note(c.id, "CraftWarden: a message that isn't JSON-RPC was ignored: "+strings.ToValidUTF8(string(line[:min(len(line), 200)]), ""))
		return
	}
	if m.Method == "" { // an answer nobody is waiting for
		var id int64
		if json.Unmarshal(m.ID, &id) != nil {
			c.h.note(c.id, "CraftWarden: a message with no method was ignored")
		}
		return
	}
	c.mu.Lock()
	n := c.calls.add(time.Now())
	c.mu.Unlock()
	refuse := func(err error) {
		if c.h.onCall != nil {
			c.h.onCall(c.id, m.Method, m.Params, err)
		}
		c.answer(m.ID, nil, err)
	}
	if n > pluginCalls {
		refuse(&pluginkit.Error{Code: -32000, Message: fmt.Sprintf("too many calls; a plugin gets %d a minute", pluginCalls)})
		return
	}
	select {
	case c.slots <- struct{}{}:
	default:
		refuse(&pluginkit.Error{Code: -32000, Message: fmt.Sprintf("too many calls at once; the limit is %d", pluginAtOnce)})
		return
	}
	go func() {
		defer func() { <-c.slots }()
		var out any
		var err error
		func() {
			// A panic here would end the whole panel.
			defer func() {
				if v := recover(); v != nil {
					log.Printf("plugin %s %s: %v\n%s", c.id, m.Method, v, debug.Stack())
					err = errors.New("something went wrong; CraftWarden's log says what")
				}
			}()
			out, err = c.h.answerCall(c, m.Method, m.Params)
		}()
		if err != nil {
			refuse(err)
			return
		}
		if c.h.onCall != nil {
			c.h.onCall(c.id, m.Method, m.Params, nil)
		}
		c.answer(m.ID, out, nil)
	}()
}

// answer replies to a call. One without an id wanted no reply.
func (c *pluginConn) answer(id json.RawMessage, out any, err error) {
	if len(id) == 0 || string(id) == "null" || len(id) > 200 {
		return
	}
	m := rpcMessage{ID: id}
	if err == nil {
		if m.Result, err = json.Marshal(out); err == nil && len(m.Result) > maxPluginMessage-1000 {
			err = errors.New("the answer is larger than 1 MB; ask for less")
		}
	}
	if err != nil {
		var e *pluginkit.Error
		if !errors.As(err, &e) {
			e = &pluginkit.Error{Code: -32000, Message: err.Error()}
			// Errors we did not write can name files. Keep those in the log.
			if ue, ours := errors.AsType[apierr.Error](err); ours {
				e.Code = -32000 - ue.Status
			} else if webapi.IsFileError(err) {
				log.Print(err)
				e.Message = "something went wrong; CraftWarden's log says what"
			}
		}
		m.Result, m.Error = nil, e
	}
	c.post(m)
}

// Ask sends the plugin a request and waits for its answer.
func (c *pluginConn) Ask(ctx context.Context, method string, params, out any) error {
	raw, err := json.Marshal(params)
	if err != nil {
		return err
	}
	answer := make(chan rpcMessage, 1)
	c.mu.Lock()
	if len(c.pending) >= pluginWaiting {
		c.mu.Unlock()
		return apierr.New(503, "the plugin is busy; try again")
	}
	c.nextID++
	id := c.nextID
	c.pending[id] = answer
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
	}()
	if !c.post(rpcMessage{ID: fmt.Appendf(nil, "%d", id), Method: method, Params: raw}) {
		return apierr.New(502, "the request is too large for the plugin, or it isn't reading")
	}
	select {
	case m := <-answer:
		if m.Error != nil {
			return apierr.New(502, "the plugin answered with an error: "+apierr.Shorten(Clean(m.Error.Message), 300))
		}
		if err := json.Unmarshal(m.Result, out); err != nil {
			return apierr.New(502, "the plugin's answer could not be read")
		}
		return nil
	case <-c.gone:
		return apierr.New(502, "the plugin stopped before it answered")
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(c.h.callTimeout):
		return apierr.New(504, "the plugin didn't answer in time")
	}
}

// pluginLog keeps the newest lines a plugin wrote to standard error, and what
// the panel noted about it.
type pluginLog struct {
	mu      sync.Mutex
	lines   []string
	partial []byte
}

const (
	pluginLogLines = 500
	pluginLogWidth = 1000
)

func (l *pluginLog) add(line string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.addLocked(line)
}

func (l *pluginLog) addLocked(line string) {
	l.lines = append(l.lines, Clean(strings.ToValidUTF8(line[:min(len(line), pluginLogWidth)], "")))
	if len(l.lines) > pluginLogLines {
		l.lines = l.lines[len(l.lines)-pluginLogLines:]
	}
}

func (l *pluginLog) Write(b []byte) (int, error) {
	n := len(b)
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, ch := range b {
		if ch == '\n' {
			l.addLocked(strings.TrimRight(string(l.partial), "\r"))
			l.partial = l.partial[:0]
		} else if len(l.partial) < pluginLogWidth {
			l.partial = append(l.partial, ch)
		}
	}
	return n, nil
}

func (l *pluginLog) All() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string{}, l.lines...)
}
