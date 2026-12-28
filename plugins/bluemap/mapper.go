package main

// Which servers have a map, and when each is drawn. One is drawn at a time.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"craftwarden/internal/system"
	"craftwarden/pluginkit"
)

// settings are one server's, as they are stored.
type settings struct {
	On      bool     `json:"on"`
	Maps    []string `json:"maps"`   // ids of the dimensions to draw
	Radius  int      `json:"radius"` // in blocks; 0 for everything
	X       int      `json:"x"`      // the middle of the area
	Z       int      `json:"z"`
	Minutes int      `json:"minutes"` // between drawings; 0 for only when asked
	Speed   string   `json:"speed"`
}

func firstSettings() settings {
	return settings{Maps: []string{"overworld"}, Radius: 1000, Minutes: 60, Speed: "gentle"}
}

func (s settings) threads() int {
	switch s.Speed {
	case "faster":
		return 2
	case "fastest":
		return 4
	}
	return 1
}

// area is the square that is drawn, around the middle.
type area struct {
	Radius int `json:"radius"` // 0 for everything
	X      int `json:"x"`
	Z      int `json:"z"`
}

func (s settings) area() area { return area{s.Radius, s.X, s.Z} }

// holds reports whether nothing of other is outside a.
func (a area) holds(other area) bool {
	if a.Radius == 0 || other.Radius == 0 {
		return a.Radius == 0
	}
	apart := max(a.X-other.X, other.X-a.X, a.Z-other.Z, other.Z-a.Z)
	return apart+other.Radius <= a.Radius
}

// middle is the point of a dimension that the area is around.
func (s settings) middle(d dimension) (x, z int) {
	if d.Key == nether {
		return s.X / 8, s.Z / 8
	}
	return s.X, s.Z
}

// memoryMB is the most Java may use for its own data.
func (s settings) memoryMB() int {
	if s.Speed == "fastest" {
		return 4096
	}
	return 2048
}

// serverInfo is what the panel says of a server that matters here.
type serverInfo struct {
	ID      string          `json:"id"`
	Name    string          `json:"name"`
	Kind    string          `json:"kind"`
	Version string          `json:"version"`
	State   string          `json:"state"`
	Job     json.RawMessage `json:"job"`
}

func (s serverInfo) busy() bool {
	return s.State == "installing" || s.State == "failed" || len(s.Job) > 0 && string(s.Job) != "null"
}

// record is kept beside a map, in state.json.
type record struct {
	Drawn   time.Time `json:"drawn"`   // when the last drawing that worked began
	Config  string    `json:"config"`  // checksum of what it was drawn with
	BlueMap string    `json:"bluemap"` // the version that made the pages
	Gone    time.Time `json:"gone"`    // since when the server isn't ours
	Size    string    `json:"size"`    // of the files, after that drawing
	Areas   []area    `json:"areas"`   // what the files may show: more than one after a drawing that was stopped
}

// tooMuch reports whether the files may show what these settings leave out.
func (r record) tooMuch(set settings) bool {
	return slices.ContainsFunc(r.Areas, func(a area) bool { return !set.area().holds(a) })
}

// world is a server with this plugin.
type world struct {
	id, network string
	set         settings
	change      int // goes up when the settings change
	record      record
	next        time.Time          // when to look again whether it has to be drawn
	asked       bool               // someone pressed Draw now, or changed the settings
	wipe        bool               // delete the map
	stop        context.CancelFunc // of the drawing going on
	progress    string             // of it; empty when there is none
	problem     string             // why the last one failed
	shown       bool               // its pages are published
}

// agreement is who accepted the download from Mojang, for the whole panel.
type agreement struct {
	By   string    `json:"by"`
	Time time.Time `json:"time"`
}

type mapper struct {
	p   *pluginkit.Plugin
	ctx context.Context
	end context.CancelFunc

	publishing sync.Mutex // held while the panel is told; taken before mu

	mu     sync.Mutex
	worlds map[string]*world
	agreed *agreement
	wake   chan struct{}
	done   chan struct{} // closed when run has returned

	// Tests change these.
	jarURL, jarSum string
	java           string // instead of asking the panel
	look, stopWait time.Duration
}

const (
	goneFor    = 30 * 24 * time.Hour // a map outlives its server's this long
	retryAfter = 10 * time.Minute    // at the soonest, after a failure
	settingKey = "map:"
	agreedKey  = "agreed"
)

func newMapper(p *pluginkit.Plugin) *mapper {
	m := &mapper{p: p, worlds: map[string]*world{}, wake: make(chan struct{}, 1), done: make(chan struct{}),
		jarURL: blueMapURL, jarSum: blueMapSHA256, look: 2 * time.Second, stopWait: 7 * time.Second}
	m.ctx, m.end = context.WithCancel(context.Background())
	return m
}

func (m *mapper) start() {
	var stored struct {
		Value *agreement `json:"value"`
	}
	if err := m.p.Call("storage.get", map[string]any{"key": agreedKey}, &stored); err != nil {
		log.Print(err)
	}
	m.mu.Lock()
	m.agreed = stored.Value
	m.mu.Unlock()
	go m.run()
}

// close stops a drawing and waits for it: the panel ends us soon after.
func (m *mapper) close() {
	m.end()
	<-m.done
}

func (m *mapper) folder(server string) string {
	dir, err := filepath.Abs(filepath.Join("servers", server))
	if err != nil {
		log.Print(err)
	}
	return dir
}

func (m *mapper) added(server, network string) {
	w := &world{id: server, network: network, set: firstSettings()}
	var stored struct {
		Value *settings `json:"value"`
	}
	if err := m.p.Call("storage.get", map[string]any{"network": network, "key": settingKey + server}, &stored); err != nil {
		log.Print(err)
		w.problem = "The settings could not be read: " + err.Error()
	} else if stored.Value != nil {
		w.set = *stored.Value
	}
	if b, err := os.ReadFile(filepath.Join(m.folder(server), "state.json")); err == nil {
		_ = json.Unmarshal(b, &w.record)
	}
	if !w.record.Gone.IsZero() {
		w.record.Gone = time.Time{}
		m.save(w.id, w.record)
	}
	m.mu.Lock()
	m.worlds[server] = w
	m.mu.Unlock()
	m.poke()
}

func (m *mapper) removed(server, _ string) {
	m.mu.Lock()
	w := m.worlds[server]
	delete(m.worlds, server)
	if w != nil && w.stop != nil {
		w.stop()
	}
	m.mu.Unlock()
}

func (m *mapper) save(server string, r record) {
	dir := m.folder(server)
	b, err := json.Marshal(r)
	if err == nil {
		err = errors.Join(os.MkdirAll(dir, 0o700), system.WriteFileAtomic(filepath.Join(dir, "state.json"), b))
	}
	if err != nil {
		log.Print(err)
	}
}

func (m *mapper) poke() {
	select {
	case m.wake <- struct{}{}:
	default:
	}
}

func (m *mapper) changed(network string) {
	_ = m.p.Call("page.changed", map[string]any{"network": network}, nil)
}

// run draws what is due, one server after the other, until the panel goes.
func (m *mapper) run() {
	defer close(m.done)
	tidy := time.Now().Add(time.Minute)
	for m.ctx.Err() == nil {
		if w := m.due(); w != nil {
			m.turn(w)
			continue
		}
		if time.Now().After(tidy) {
			m.tidy()
			tidy = time.Now().Add(time.Hour)
		}
		select {
		case <-m.ctx.Done():
		case <-m.wake:
		case <-time.After(5 * time.Second):
		}
	}
}

// due picks the next server to do something for: one somebody waits for first.
func (m *mapper) due() *world {
	m.mu.Lock()
	defer m.mu.Unlock()
	var first *world
	for _, w := range m.worlds {
		if w.wipe {
			return w
		}
		if m.agreed == nil && w.set.On {
			continue
		}
		switch {
		case !w.set.On && !w.shown, time.Now().Before(w.next):
		case first == nil, w.asked && !first.asked, w.asked == first.asked && w.next.Before(first.next):
			first = w
		}
	}
	return first
}

// publish shows a server's pages, or hides them. They are only shown while
// the settings are still those of change: others may have less to show.
func (m *mapper) publish(w *world, on bool, change int) {
	m.publishing.Lock()
	defer m.publishing.Unlock()
	m.mu.Lock()
	old := w.change != change
	m.mu.Unlock()
	if on && old {
		return
	}
	folder := ""
	if on {
		folder = "servers/" + w.id + "/web"
	}
	if err := m.p.Call("site.publish", map[string]any{"server": w.id, "folder": folder}, nil); err != nil {
		if on {
			log.Print(err)
		}
		return
	}
	m.mu.Lock()
	was := w.shown
	w.shown = on
	m.mu.Unlock()
	if was != on {
		m.changed(w.network)
	}
}

// news reports whether someone saved settings or pressed a button since a turn
// with this change began. The next turn is then due at once.
func (w *world) news(change int) bool { return w.change != change || w.asked }

// turn does what one server needs now.
func (m *mapper) turn(w *world) {
	dir := m.folder(w.id)
	m.mu.Lock()
	set, change, wipe, asked, rec, shown := w.set, w.change, w.wipe, w.asked, w.record, w.shown
	w.wipe, w.asked = false, false
	ctx, stop := context.WithCancel(m.ctx)
	w.stop = stop
	m.mu.Unlock()
	defer func() {
		stop()
		m.mu.Lock()
		w.stop, w.progress = nil, ""
		m.mu.Unlock()
		m.changed(w.network)
	}()
	if shown && (wipe || !set.On) {
		m.publish(w, false, change)
	}
	if wipe {
		m.set(w, "Deleting the map")
		if err := os.RemoveAll(dir); err != nil {
			m.fail(w, err, change, asked)
			return
		}
		rec = record{}
		m.mu.Lock()
		w.record = rec
		m.mu.Unlock()
	}
	if !set.On {
		return
	}
	began := time.Now()
	wait, err := m.draw(ctx, w, set, change, rec, asked, dir)
	if err != nil {
		m.fail(w, err, change, asked)
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if !w.news(change) {
		w.problem = ""
		w.next = began.Add(wait)
	}
}

var errBusy = errors.New("the server is busy")

// fail says why a drawing ended, and when it is tried again.
func (m *mapper) fail(w *world, err error, change int, asked bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	switch {
	case w.news(change):
		w.asked = w.asked || asked
	case errors.Is(err, errStopped):
		// Someone changed the settings, or we are closing.
	case errors.Is(err, errBusy):
		w.next = time.Now().Add(15 * time.Second)
		w.asked = w.asked || asked
	default:
		log.Printf("%s: %v", w.id, err)
		w.problem = err.Error()
		w.next = time.Now().Add(max(retryAfter, time.Duration(w.set.Minutes)*time.Minute))
	}
}

func (m *mapper) set(w *world, progress string) {
	m.mu.Lock()
	same := w.progress == progress
	w.progress = progress
	m.mu.Unlock()
	if !same {
		m.changed(w.network)
	}
}

func (m *mapper) info(server string) (serverInfo, error) {
	var info serverInfo
	err := m.p.Call("servers.get", map[string]any{"server": server}, &info)
	return info, err
}

func (m *mapper) dimensions(server string) ([]dimension, string, error) {
	var files struct {
		Folder string `json:"folder"`
	}
	if err := m.p.Call("servers.files", map[string]any{"server": server}, &files); err != nil {
		return nil, "", err
	}
	return findDimensions(files.Folder), files.Folder, nil
}

// draw brings one server's map up to date and says how long it is good for.
func (m *mapper) draw(ctx context.Context, w *world, set settings, change int, rec record, asked bool, dir string) (time.Duration, error) {
	const never = 365 * 24 * time.Hour
	wait := time.Duration(set.Minutes) * time.Minute
	if wait == 0 {
		wait = never
	}
	remember := func() {
		m.save(w.id, rec)
		m.mu.Lock()
		w.record = rec
		m.mu.Unlock()
	}
	// First of all, what may no longer be seen goes. Until then the map is
	// hidden, also after a restart.
	web := filepath.Join(dir, "web")
	keep := set.Maps
	if rec.tooMuch(set) {
		keep = nil // a tile can lie on both sides of the new edge
	}
	if err := dropMaps(web, keep); err != nil {
		return 0, err
	}
	if keep == nil && len(rec.Areas) > 0 {
		rec.Areas, rec.Config = nil, ""
		remember()
	}
	made := rec.BlueMap == blueMapVersion
	if made && preparePages(web) {
		m.publish(w, true, change)
	}
	info, err := m.info(w.id)
	if err != nil {
		return 0, err
	}
	if info.busy() {
		return 0, errBusy
	}
	all, files, err := m.dimensions(w.id)
	if err != nil {
		return 0, err
	}
	maps := slices.DeleteFunc(all, func(d dimension) bool { return !slices.Contains(set.Maps, d.ID) })
	there := make([]string, len(maps))
	for i, d := range maps {
		there[i] = d.ID
	}
	if err := dropMaps(web, there); err != nil {
		return 0, err
	}
	if len(maps) == 0 {
		m.publish(w, false, change)
		return time.Minute, nil // there may be a world soon
	}
	config, err := writeConfig(dir, set, maps)
	if err != nil {
		return 0, err
	}
	config = sumOf([]byte(config + info.Version))
	if !asked && made && rec.Config == config {
		if left := time.Until(rec.Drawn.Add(wait)); left > 0 {
			return left, nil
		}
		if info.State == "stopped" && !changedSince(maps, rec.Drawn) {
			return max(wait, time.Minute), nil
		}
	}

	args := []string{"-c", filepath.Join(dir, "config"), "-v", info.Version, "-r"}
	if !made {
		args = append(args, "-g")
	}
	// Blocks of mods are drawn with what their files hold.
	if mods := filepath.Join(files, "mods"); isFolder(mods) {
		args = append(args, "-n", mods)
	}
	if !slices.Contains(rec.Areas, set.area()) {
		rec.Areas = append(slices.Clone(rec.Areas), set.area())
		remember()
	}
	began := time.Now()
	told := time.Time{}
	err = m.runBlueMap(ctx, dir, args, set.memoryMB(), func(p string) {
		// Every open tab loads the page again for this.
		if time.Since(told) >= 30*time.Second || strings.HasPrefix(p, "Down") {
			told = time.Now()
			m.set(w, p)
		}
	}, func() error {
		// An update or a restore moves the server's folder, which Windows
		// refuses while a file in it is open.
		if info, err := m.info(w.id); err != nil {
			return err
		} else if info.busy() {
			return errBusy
		}
		if free, _, ok := system.DiskSpace(dir); ok && free < leastDisk {
			return errors.New("the disk is nearly full, so drawing stopped; make room, or choose a smaller area")
		}
		if preparePages(web) {
			m.publish(w, true, change)
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	if !preparePages(web) {
		return 0, errors.New("BlueMap made no map; the extension's log may say why")
	}
	rec = record{Drawn: began, Config: config, BlueMap: blueMapVersion, Size: folderSize(dir), Areas: []area{set.area()}}
	remember()
	m.publish(w, true, change)
	return wait, nil
}

func isFolder(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

// changedSince reports whether a world was written to.
func changedSince(maps []dimension, when time.Time) bool {
	return slices.ContainsFunc(maps, func(d dimension) bool {
		info, err := os.Stat(filepath.Join(d.Folder, "level.dat"))
		return err != nil || info.ModTime().After(when)
	})
}

// tidy deletes the maps of servers that have been without this plugin, or
// deleted, for a while: one can be gigabytes.
func (m *mapper) tidy() {
	entries, _ := os.ReadDir("servers")
	for _, e := range entries {
		m.mu.Lock()
		ours := m.worlds[e.Name()] != nil
		m.mu.Unlock()
		if ours {
			continue
		}
		var r record
		path := filepath.Join("servers", e.Name())
		if b, err := os.ReadFile(filepath.Join(path, "state.json")); err == nil {
			_ = json.Unmarshal(b, &r)
		}
		if r.Gone.IsZero() {
			r.Gone = time.Now()
			m.save(e.Name(), r)
		} else if time.Since(r.Gone) > goneFor {
			if err := os.RemoveAll(path); err != nil {
				log.Print(err)
			}
		}
	}
}

// folderSize is what a map takes, in words.
func folderSize(dir string) string {
	var n int64
	_ = filepath.WalkDir(dir, func(_ string, d os.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			if info, err := d.Info(); err == nil {
				n += info.Size()
			}
		}
		return nil
	})
	if n >= 1<<30 {
		return fmt.Sprintf("%.1f GB", float64(n)/(1<<30))
	}
	return fmt.Sprintf("%d MB", (n+1<<20-1)>>20)
}
