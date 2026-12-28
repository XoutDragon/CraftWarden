// Package forward is the Port forwarding page: which ports others need to reach,
// whether the home router lets them through, and asking the router to.
package forward

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"craftwarden/internal/apierr"
	"craftwarden/internal/network"
	"craftwarden/internal/server"
	"craftwarden/internal/system"
)

const (
	// tick is how often opened ports are compared with what still needs them.
	tick = time.Minute
	// renewal has two more tries before a lease runs out.
	renewal = lease / 3
	// gone is how many looks in a row a port has to be missing before it is
	// closed: a server's files are away for a moment while it is updated.
	gone = 2

	// outsideURL answers with nothing but the address it was asked from.
	outsideURL = "https://checkip.amazonaws.com"
)

// opened is a port that an admin had opened, kept in data/panel/ports.json.
type opened struct {
	Item   string     `json:"item"`
	Server string     `json:"server"`
	Name   string     `json:"name"` // for the audit log, once the item is gone
	Port              // where others connect, and where it goes
	Client netip.Addr `json:"client"`            // this computer's address then
	Stays  bool       `json:"forGood,omitempty"` // the router keeps it until told otherwise

	missing int
}

// Forwards is the feature.
type Forwards struct {
	m        *server.Manager
	networks *network.Networks
	// Panel is how the panel is reached. Set before Start.
	Panel func() Panel

	finder  finder
	outside string // the address of outsideURL
	path    string

	// work is held for as long as the router is asked something, one at a time.
	work    sync.Mutex
	renewed time.Time

	mu    sync.Mutex // for what follows
	ports []opened
	seen  sight
	// consoles are the remote consoles of running servers; see Starting.
	consoles map[string][]int
}

// sight is what the last look at the router found.
type sight struct {
	asked    bool
	at       place
	router   router
	external netip.Addr
	seenBy   netip.Addr // the address the internet sees, if that was asked
	goes     map[Port]mapping
	failed   bool // it stopped answering, so what is missing in goes isn't closed
	problem  string
}

func New(m *server.Manager, networks *network.Networks) *Forwards {
	f := &Forwards{m: m, networks: networks, consoles: map[string][]int{}, finder: newFinder(), outside: outsideURL,
		path: filepath.Join(m.DataDir, "panel", "ports.json"), Panel: func() Panel { return Panel{} }}
	b, err := os.ReadFile(f.path)
	if err == nil {
		err = json.Unmarshal(b, &f.ports)
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		log.Printf("%s could not be read, so ports opened earlier are not kept open: %v", f.path, err)
		f.ports = nil
	}
	return f
}

// Start keeps opened ports open. Without any, the router is left alone.
func (f *Forwards) Start() {
	go func() {
		for wait := 10 * time.Second; ; wait = tick {
			select {
			case <-f.m.Ctx.Done():
				return
			case <-time.After(wait):
			}
			f.keep(f.m.Ctx)
		}
	}()
}

func (f *Forwards) saved() []opened {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.ports)
}

// save replaces the opened ports. Called with f.work held.
func (f *Forwards) save(list []opened) error {
	b, err := json.MarshalIndent(list, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(f.path), 0o700); err != nil {
		return err
	}
	if err := system.WriteFileAtomic(f.path, b); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ports = list
	return nil
}

func (f *Forwards) sight() sight {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.seen
}

// look asks the router how things are, after looking for it anew or if the one
// found before doesn't answer. Called with f.work held.
func (f *Forwards) look(ctx context.Context, anew bool) sight {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	last := f.sight()
	s := sight{asked: true, seenBy: last.seenBy}
	var err error
	if s.at, err = f.finder.place(ctx); err != nil {
		s.problem = errNoGateway.Error()
	} else if !public(s.at.local) { // with an address of its own there is no router to ask
		if !anew && last.router != nil && last.at == s.at {
			if _, err := last.router.External(ctx); err == nil {
				s.router = last.router
			}
		}
		if s.router == nil {
			s.router = f.finder.find(ctx, s.at)
		}
		if s.router != nil {
			if s.external, _ = s.router.External(ctx); last.external.IsValid() && s.external != last.external {
				s.seenBy = netip.Addr{} // the provider gave out another one since
			}
			f.lookAtPorts(ctx, &s)
		}
	}
	f.mu.Lock()
	f.seen = s
	f.mu.Unlock()
	return s
}

func (f *Forwards) lookAtPorts(ctx context.Context, s *sight) {
	s.goes = map[Port]mapping{}
	ports := []Port{}
	for _, it := range f.list() {
		ports = append(ports, it.Ports...)
	}
	for _, o := range f.saved() {
		ports = append(ports, o.Port)
	}
	slices.SortFunc(ports, func(a, b Port) int {
		return cmp.Or(cmp.Compare(a.Number, b.Number), strings.Compare(a.Protocol, b.Protocol))
	})
	for _, p := range slices.Compact(ports) {
		m, known, err := s.router.Mapping(ctx, p)
		if err != nil {
			s.failed = true
			return // it stopped answering; asking for the rest would take long
		}
		if known {
			s.goes[p] = m
		}
	}
}

// What the router does with an item's ports.
const (
	stateUnknown = ""
	stateClosed  = "closed"
	stateOpen    = "open"
	stateTaken   = "taken" // they go to another computer
)

// Status is the whole page.
type Status struct {
	Asked    bool        `json:"asked"`   // whether the router was looked for
	Found    bool        `json:"found"`   // and can open ports
	How      string      `json:"how"`     // "UPnP" or "NAT-PMP"
	Router   string      `json:"router"`  // its name, if it says
	Gateway  string      `json:"gateway"` // its address at home
	Computer string      `json:"computer"`
	External string      `json:"external"` // its address on the far side
	Outside  string      `json:"outside"`  // the address the internet sees, if asked
	Way      string      `json:"way"`      // one of the Way constants
	Problem  string      `json:"problem"`
	Notice   string      `json:"notice"` // what to know about the change just made
	Items    []ItemState `json:"items"`
}

// ItemState is an item with how it is now.
type ItemState struct {
	Item
	State string `json:"state"`
	// Ours says that CraftWarden opened it, and can close it.
	Ours bool `json:"ours"`
	// Listening is false for something that is running, but takes no
	// connections from other computers.
	Listening bool `json:"listening"`
}

// mine reports whether an entry in the router is ours: it has our mark and goes
// to this computer, now or under the address it had when the port was opened.
// The same mark with any other address is CraftWarden on another computer.
func mine(m mapping, p Port, local netip.Addr, ports []opened) bool {
	return m.ours && (m.to == local || slices.ContainsFunc(ports, func(o opened) bool { return o.Port == p && o.Client == m.to }))
}

func text(a netip.Addr) string {
	if !a.IsValid() || a.IsUnspecified() {
		return ""
	}
	return a.String()
}

// Status says how things were when the router was last asked.
func (f *Forwards) Status() Status {
	s, ports := f.sight(), f.saved()
	out := Status{Asked: s.asked, Found: s.router != nil, Gateway: text(s.at.gateway), Computer: text(s.at.local),
		External: text(s.external), Outside: text(s.seenBy), Problem: s.problem, Items: []ItemState{}}
	if s.router != nil {
		out.How, out.Router = s.router.How(), s.router.Name()
	}
	out.Way = way(s.router != nil, s.at.local, s.external, s.seenBy)
	var wait sync.WaitGroup
	for _, it := range f.list() {
		out.Items = append(out.Items, ItemState{Item: it, Listening: true})
	}
	for i := range out.Items {
		it := &out.Items[i]
		it.State, it.Ours = stateOf(it.Item, s, ports)
		if it.Running && s.at.local.IsValid() {
			wait.Go(func() { it.Listening = listening(it.Ports, s.at.local) })
		}
	}
	wait.Wait()
	return out
}

func stateOf(it Item, s sight, ports []opened) (state string, ours bool) {
	if s.router == nil || s.failed {
		return stateUnknown, slices.ContainsFunc(ports, func(o opened) bool { return o.Item == it.ID })
	}
	open := 0
	for _, p := range it.Ports {
		kept := slices.ContainsFunc(ports, func(o opened) bool { return o.Item == it.ID && o.Port == p })
		m, known := s.goes[p]
		switch {
		case known && m.to.IsValid() && m.to != s.at.local && !mine(m, p, s.at.local, ports):
			return stateTaken, ours || kept
		case known && m.to == s.at.local && m.port == p.Number:
			open++
			ours = ours || kept || m.ours
		case !known && kept:
			open++
			ours = true
		case kept:
			ours = true
		}
	}
	if open == len(it.Ports) {
		return stateOpen, ours
	}
	return stateClosed, ours
}

// listening reports whether anything takes connections from other computers on
// one of these ports: a bedrock server may use only some of them.
func listening(ports []Port, local netip.Addr) bool {
	for _, p := range ports {
		at := net.JoinHostPort(local.String(), strconv.Itoa(p.Number))
		if p.Protocol == "tcp" {
			if c, err := net.DialTimeout("tcp", at, time.Second); err == nil {
				c.Close()
				return true
			}
			continue
		}
		// Nothing answers over UDP, but a port that is in use can't be had.
		if runtime.GOOS == "windows" {
			at = ":" + strconv.Itoa(p.Number) // which allows an address beside all of them
		}
		c, err := net.ListenPacket("udp4", at)
		if err != nil {
			return true
		}
		c.Close()
	}
	return false
}

// Look asks the router again.
func (f *Forwards) Look(ctx context.Context) Status {
	f.work.Lock()
	defer f.work.Unlock()
	f.look(ctx, true)
	return f.Status()
}

func (f *Forwards) item(id string) (Item, bool) {
	list := f.list()
	i := slices.IndexFunc(list, func(it Item) bool { return it.ID == id })
	if i < 0 {
		return Item{}, false
	}
	return list[i], true
}

var errNoRouter = apierr.Conflict("the router didn't answer; look again, or forward the ports by hand")

// Open has the router open an item's ports. shown is what the admin was shown,
// since where a server listens may have changed after that.
func (f *Forwards) Open(ctx context.Context, id string, shown []Port) (Item, Status, error) {
	f.work.Lock()
	defer f.work.Unlock()
	it, ok := f.item(id)
	switch {
	case !ok:
		return it, Status{}, apierr.New(404, "nothing here needs that port any more; look again")
	case !slices.Equal(it.Ports, shown):
		return it, Status{}, apierr.Conflict("its ports have changed; look again")
	case it.Blocked != "":
		return it, Status{}, apierr.Conflict(it.Blocked)
	}
	// Halfway through is the worst time to stop.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
	defer cancel()
	s := f.look(ctx, false)
	if s.router == nil || s.failed {
		return it, Status{}, errNoRouter
	}
	before := f.saved()
	list := slices.Clone(before)
	var added []opened
	undo := func() {
		for _, o := range added {
			if !holds(before, o.Port) {
				_ = s.router.Close(ctx, o.Port)
			}
		}
	}
	for _, p := range it.Ports {
		o := opened{Item: id, Server: it.Server, Name: label(it), Port: p, Client: s.at.local}
		m := s.goes[p]
		switch {
		case m.to.IsValid() && m.to != s.at.local && !mine(m, p, s.at.local, before):
			undo()
			return it, Status{}, apierr.Conflict("the router already sends " + p.String() + " to " + m.to.String() +
				"; change that in the router, or give this another port")
		case m.to == s.at.local && !m.ours:
			if m.port == p.Number {
				continue // someone forwarded it by hand, and it stays theirs
			}
			undo()
			return it, Status{}, apierr.Conflict("the router already sends " + p.String() + " to another port of this computer")
		}
		var err error
		if o.Stays, err = f.open(ctx, s, p, m); err != nil {
			undo()
			return it, Status{}, apierr.New(502, p.String()+": "+err.Error())
		}
		added = append(added, o)
		// One that is here already was lost by the router.
		list = slices.DeleteFunc(list, func(was opened) bool { return was.Item == id && was.Port == p })
		list = append(list, o)
	}
	if err := f.save(list); err != nil {
		undo()
		return it, Status{}, err
	}
	if len(before) == 0 {
		f.renewed = time.Now()
	}
	f.look(ctx, false)
	return it, f.Status(), nil
}

// open replaces an entry of ours that names this computer by the address it had
// before.
func (f *Forwards) open(ctx context.Context, s sight, p Port, now mapping) (stays bool, err error) {
	if now.to.IsValid() && now.to != s.at.local {
		if err := s.router.Close(ctx, p); err != nil {
			return false, err
		}
	}
	return s.router.Open(ctx, p, s.at.local)
}

func holds(list []opened, p Port) bool {
	return slices.ContainsFunc(list, func(o opened) bool { return o.Port == p })
}

// Close has the router close an item's ports, but for those another item uses.
func (f *Forwards) Close(ctx context.Context, id string) (Item, Status, error) {
	f.work.Lock()
	defer f.work.Unlock()
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
	defer cancel()
	it, _ := f.item(id)
	s := f.look(ctx, false)
	var going []opened
	list := []opened{}
	for _, o := range f.saved() {
		if o.Item == id {
			going = append(going, o)
			if it.ID == "" {
				it = Item{ID: id, Server: o.Server, Name: o.Name}
			}
		} else {
			list = append(list, o)
		}
	}
	// And those with our mark that were left behind.
	for _, p := range it.Ports {
		if m := s.goes[p]; m.ours && m.to == s.at.local && !holds(going, p) {
			going = append(going, opened{Item: id, Port: p, Client: m.to, Stays: true})
		}
	}
	if len(going) == 0 {
		return it, Status{}, apierr.Conflict("CraftWarden didn't open that; close it in the router")
	}
	notice := ""
	for _, o := range going {
		if holds(list, o.Port) {
			notice = o.Port.String() + " stays open, because something else in the list uses it too."
			continue
		}
		err := f.shut(ctx, s, o)
		if err == nil {
			continue
		}
		if o.Stays {
			return it, Status{}, apierr.New(502, "the port is still open: "+err.Error())
		}
		notice = "The router didn't confirm it. It closes the port by itself within an hour."
	}
	if err := f.save(list); err != nil {
		return it, Status{}, err
	}
	f.look(ctx, false)
	out := f.Status()
	out.Notice = notice
	return it, out, nil
}

// shut closes one port, unless the router now sends it somewhere that has
// nothing to do with us.
func (f *Forwards) shut(ctx context.Context, s sight, o opened) error {
	if s.router == nil || s.failed {
		return errNoAnswer // and the port could be another's by now
	}
	if m, known := s.goes[o.Port]; known && !mine(m, o.Port, s.at.local, []opened{o}) {
		return nil
	}
	return s.router.Close(ctx, o.Port)
}

// keep closes what is no longer needed and renews the rest in time.
func (f *Forwards) keep(ctx context.Context) {
	f.work.Lock()
	defer f.work.Unlock()
	ports := f.saved()
	if len(ports) == 0 {
		return
	}
	items := f.list()
	late := false
	for i := range ports {
		o := &ports[i]
		at := slices.IndexFunc(items, func(it Item) bool { return it.ID == o.Item && slices.Contains(it.Ports, o.Port) })
		switch {
		case at < 0:
			o.missing++
		case items[at].Blocked != "" && !items[at].claimed:
			o.missing = gone // not to be public for a moment longer
		default:
			o.missing = 0
		}
		late = late || o.missing >= gone
	}
	f.mu.Lock()
	f.ports = ports
	f.mu.Unlock()
	if !late && time.Since(f.renewed) < renewal {
		return
	}
	s := f.look(ctx, false)
	if s.router == nil || s.failed {
		return // tried again at the next tick
	}
	list := []opened{}
	for _, o := range ports {
		if o.missing >= gone {
			var err error
			if !slices.ContainsFunc(ports, func(other opened) bool { return other.Port == o.Port && other.missing == 0 }) {
				err = f.shut(ctx, s, o)
			}
			if err != nil && o.Stays {
				list = append(list, o) // or nobody would close it
				continue
			}
			f.m.Note(o.Server, "closed a port", o.Name+", "+o.Port.String()+": nothing needs it any more")
			continue
		}
		if o.missing == 0 {
			// Someone who took the port over in the router meant it.
			if m := s.goes[o.Port]; !m.to.IsValid() || mine(m, o.Port, s.at.local, ports) {
				if stays, err := f.open(ctx, s, o.Port, m); err == nil {
					o.Client, o.Stays = s.at.local, stays
				}
			}
		}
		list = append(list, o)
	}
	f.renewed = time.Now()
	if err := f.save(list); err != nil {
		log.Print(err)
	}
	f.look(ctx, false)
}

// Outside asks a service on the internet which address it sees.
func (f *Forwards) Outside(ctx context.Context) (Status, error) {
	failed := apierr.New(502, "could not ask "+strings.TrimPrefix(outsideURL, "https://")+"; check this computer's internet connection")
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, f.outside, nil)
	if err != nil {
		return Status{}, err
	}
	dial := &net.Dialer{Timeout: 5 * time.Second}
	// Over IPv4, which is what routers forward, and not through a proxy, whose
	// address it would be.
	client := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{DisableKeepAlives: true,
		DialContext: func(ctx context.Context, _, addr string) (net.Conn, error) {
			return dial.DialContext(ctx, "tcp4", addr)
		}}}
	res, err := client.Do(req)
	if err != nil {
		return Status{}, failed
	}
	defer res.Body.Close()
	b, err := io.ReadAll(io.LimitReader(res.Body, 64))
	if err != nil || res.StatusCode != http.StatusOK {
		return Status{}, failed
	}
	a, err := netip.ParseAddr(strings.TrimSpace(string(b)))
	if err != nil || !public(a) {
		return Status{}, failed
	}
	f.work.Lock()
	defer f.work.Unlock()
	f.mu.Lock()
	f.seen.seenBy = a
	f.mu.Unlock()
	f.look(ctx, false) // the two are compared, so they have to be of the same time
	return f.Status(), nil
}
