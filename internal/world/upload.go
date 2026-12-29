// Package world takes worlds from the user's computer: a map someone made, or a
// save of their own. An upload is a stranger's files, so it is unpacked into a
// folder of its own with limits on everything, looked at, and only then moved
// into a server.
package world

import (
	"archive/zip"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"math"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"

	"craftwarden/internal/apierr"
	"craftwarden/internal/content"
	"craftwarden/internal/modpack"
	"craftwarden/internal/server"
	"craftwarden/internal/system"
)

const (
	maxWaiting = 3
	maxDepth   = 8 // how far down an upload a world can be
)

// Limits keep an upload from filling the disk or the memory.
type Limits struct {
	Files    int
	Packed   int64 // a .zip itself
	Unpacked int64
	Contents int64 // a .zip's table of contents
	Servers  int   // Files for a whole server, where each player has several
}

var defaultLimits = Limits{Servers: 300_000, Files: 100_000, Packed: 8 << 30, Unpacked: 32 << 30, Contents: 32 << 20}

// Found is one world found in an upload.
type Found struct {
	Path      string   `json:"path"` // inside the upload; "" is the upload itself
	Name      string   `json:"name"`
	Version   string   `json:"version"` // the Minecraft that last saved it; "" if too old to say
	DataPacks []string `json:"dataPacks"`
	// Owner says whether the person who played it alone keeps their items.
	Owner string `json:"owner"`
}

// Uploads are the worlds that have arrived and not yet been used. The panel
// has one, whatever the worlds are for.
type Uploads struct {
	*server.Manager
	Limits Limits

	mu      sync.Mutex
	waiting map[string]*upload
	reading sync.Mutex // held while a level.dat is read for the World tab

	copiers int // how many files of a folder are copied at once
	bring   bringing
}

// New is an empty list of uploads.
func New(m *server.Manager) *Uploads {
	return &Uploads{Manager: m, Limits: defaultLimits, waiting: map[string]*upload{}, copiers: 4}
}

type upload struct {
	dir    string
	since  time.Time
	busy   bool // being written or used
	ready  bool
	bytes  atomic.Int64
	worlds []Found
	// anySize is for a folder on this computer, which was measured first: only
	// the disk limits it.
	anySize bool

	mu    sync.Mutex // held while what is below is changed, as files are written side by side
	count count

	// A whole server is taken in even if some of it can't be: what is left out
	// is counted, and the first few names kept to say so.
	lenient bool
	skipped int
	names   []string
	server  *foundServer

	ctx   context.Context // ends the writing of its files
	track *tracker        // nil if nobody follows it
}

// filesIn is how many files and folders an upload may have.
func (m *Uploads) filesIn(u *upload) int {
	if u.lenient {
		return m.Limits.Servers
	}
	return m.Limits.Files
}

// skip leaves a file out, where that is allowed.
func (u *upload) skip(name string, limit int) (bool, error) {
	if !u.lenient {
		return false, nil
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.skipped++; u.skipped > limit {
		return false, notAWorld(fmt.Sprintf("it has more than %d files and folders", limit))
	}
	if len(u.names) < 3 {
		u.names = append(u.names, shown(name))
	}
	return true, nil
}

// UploadView is an upload as the page sees it.
type UploadView struct {
	UploadID string  `json:"uploadId"`
	Size     int64   `json:"size"`
	Worlds   []Found `json:"worlds"`
}

// begin starts an empty upload, making room by dropping old ones.
func (m *Uploads) begin() (string, *upload, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	oldest := ""
	for id, u := range m.waiting {
		if u.busy {
			continue
		}
		if time.Since(u.since) > server.UploadLifetime {
			os.RemoveAll(u.dir)
			delete(m.waiting, id)
		} else if oldest == "" || u.since.Before(m.waiting[oldest].since) {
			oldest = id
		}
	}
	if len(m.waiting) >= maxWaiting {
		if oldest == "" {
			return "", nil, apierr.Conflict("other worlds are being uploaded; wait for one to finish")
		}
		os.RemoveAll(m.waiting[oldest].dir)
		delete(m.waiting, oldest)
	}
	id := system.RandomHex(12)
	u := &upload{dir: filepath.Join(m.UploadsDir(), "world-"+id), since: time.Now(), busy: true, ctx: context.Background()}
	if err := os.MkdirAll(u.dir, 0o700); err != nil {
		return "", nil, err
	}
	m.waiting[id] = u
	return id, u, nil
}

// take claims an upload, so only one request works on it at a time.
func (m *Uploads) take(id string, ready bool) (*upload, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	u := m.waiting[id]
	if u == nil || u.ready != ready {
		return nil, apierr.New(404, "that upload is gone; upload the world again")
	}
	if u.busy {
		return nil, apierr.Conflict("that upload is busy")
	}
	u.busy = true
	return u, nil
}

func (m *Uploads) release(u *upload) {
	m.mu.Lock()
	defer m.mu.Unlock()
	u.busy = false
}

// Drop deletes an upload.
func (m *Uploads) Drop(id string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if u := m.waiting[id]; u != nil {
		os.RemoveAll(u.dir)
		delete(m.waiting, id)
	}
}

func notAWorld(why string) error { return apierr.Invalid("that can't be imported: " + why) }

// count is how many files and folders an upload makes.
type count struct {
	n       int
	folders map[string]bool
}

// add counts a file and the folders it is the first in, and says whether there
// were any.
func (c *count) add(name string, limit int) (fresh bool, err error) {
	if c.folders == nil {
		c.folders = map[string]bool{}
	}
	c.n++
	for dir := path.Dir(name); dir != "." && !c.folders[dir]; dir = path.Dir(dir) {
		c.folders[dir] = true
		c.n++
		fresh = true
	}
	if c.n > limit {
		return fresh, notAWorld(fmt.Sprintf("it has more than %d files and folders", limit))
	}
	return fresh, nil
}

// chunk is how much of a file is written between two looks at the limits.
const chunk = 8 << 20

// room is how much an upload may still write.
func (m *Uploads) room(u *upload) int64 {
	left := int64(math.MaxInt64)
	if !u.anySize {
		left = m.Limits.Unpacked - u.bytes.Load()
	}
	if free, total, ok := m.DiskSpace(u.dir); ok {
		left = min(left, free-max(1<<30, total/20))
	}
	return max(left, 0)
}

// addFile writes one file of an upload, counting what is really written. body
// is handed on as it is: from one file to another, some systems copy without
// reading, or share what is on the disk.
func (m *Uploads) addFile(root *os.Root, u *upload, name string, body io.Reader) error {
	// Any alphabet will do: whatever its folder is called, a world becomes the
	// server's own, and what matters in a server's folder is seen to in taken.
	if err := modpack.SafePath(name); err != nil {
		if skipped, err := u.skip(name, m.filesIn(u)); skipped || err != nil {
			return err
		}
		return notAWorld(fmt.Sprintf("it has a file CraftWarden won't write: %q", name))
	}
	rel := filepath.FromSlash(name)
	if err := func() error {
		u.mu.Lock()
		defer u.mu.Unlock()
		fresh, err := u.count.add(name, m.filesIn(u))
		if err == nil && fresh {
			err = root.MkdirAll(filepath.Dir(rel), 0o755)
		}
		return err
	}(); err != nil {
		return err
	}
	out, err := root.OpenFile(rel, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if errors.Is(err, fs.ErrExist) {
		return notAWorld(fmt.Sprintf("it has %q twice", name))
	}
	if err != nil {
		return err
	}
	for err == nil {
		if err = u.ctx.Err(); err != nil {
			break
		}
		left := m.room(u)
		var n int64
		n, err = io.CopyN(out, body, min(chunk, left+1))
		u.bytes.Add(n)
		if n > left && (err == nil || err == io.EOF) {
			err = tooLarge()
		}
	}
	if err == io.EOF {
		err = nil
	}
	if closed := out.Close(); err == nil {
		err = closed
	}
	return err
}

// readableNames settles the names in a .zip that doesn't say which alphabet
// they are in, as older ways of making one don't. If they can't all be UTF-8,
// only their plain letters are known, and the rest become numbers: a § comes
// out of Windows as a character that can't be in a name.
func readableNames(files []*zip.File) {
	if !slices.ContainsFunc(files, func(e *zip.File) bool {
		return e.NonUTF8 && (!utf8.ValidString(e.Name) || strings.ContainsFunc(e.Name, unicode.IsControl))
	}) {
		return
	}
	for _, e := range files {
		if !e.NonUTF8 {
			continue
		}
		var name strings.Builder
		for _, c := range []byte(e.Name) {
			if c < ' ' || c > '~' {
				fmt.Fprintf(&name, "_%02x", c)
			} else {
				name.WriteByte(c)
			}
		}
		e.Name = name.String()
	}
}

// unzip unpacks a world's .zip into the upload's folder.
func (m *Uploads) unzip(u *upload, archive string) error {
	limits := modpack.Limits{Packed: m.Limits.Packed, Files: m.filesIn(u), Contents: m.Limits.Contents}
	f, z, err := modpack.OpenZip(archive, limits)
	if err != nil {
		return notAWorld("it is not a .zip CraftWarden can read, or it is too large")
	}
	defer f.Close()
	if len(z.File) > m.filesIn(u) {
		return notAWorld(fmt.Sprintf("it has more than %d files and folders", m.filesIn(u)))
	}
	readableNames(z.File)
	// Everything is checked before anything is written.
	var declared uint64
	var all count
	var take []*zip.File
	for _, e := range z.File {
		if t := e.Mode().Type(); t != 0 && t != fs.ModeDir {
			if skipped, err := u.skip(e.Name, m.filesIn(u)); skipped || err != nil {
				if err != nil {
					return err
				}
				continue
			}
			return notAWorld(fmt.Sprintf("it holds a link or special file: %q", e.Name))
		}
		if modpack.SafePath(strings.TrimSuffix(e.Name, "/")) != nil {
			if skipped, err := u.skip(e.Name, m.filesIn(u)); skipped || err != nil {
				if err != nil {
					return err
				}
				continue
			}
			return notAWorld(fmt.Sprintf("it has a file CraftWarden won't write: %q", e.Name))
		}
		if !e.Mode().IsDir() && !strings.HasSuffix(e.Name, "/") {
			if _, err := all.add(e.Name, m.filesIn(u)); err != nil {
				return err
			}
			take = append(take, e)
		}
		declared += e.UncompressedSize64
		if e.UncompressedSize64 > uint64(m.Limits.Unpacked) || declared > uint64(m.Limits.Unpacked) {
			return notAWorld("it is too large")
		}
	}
	root, err := os.OpenRoot(u.dir)
	if err != nil {
		return err
	}
	defer root.Close()
	u.track.at("unpacking", &u.bytes, int64(declared))
	for _, e := range take {
		if err := m.unzipOne(root, u, e); err != nil {
			return err
		}
	}
	return nil
}

func (m *Uploads) unzipOne(root *os.Root, u *upload, e *zip.File) error {
	in, err := e.Open()
	if err != nil {
		return notAWorld("the .zip is damaged")
	}
	defer in.Close()
	err = m.addFile(root, u, e.Name, in)
	if errors.Is(err, zip.ErrChecksum) || errors.Is(err, zip.ErrFormat) || errors.Is(err, io.ErrUnexpectedEOF) {
		return notAWorld("the .zip is damaged")
	}
	return err
}

func levelData(file string) (level, error) {
	f, err := os.Open(file)
	if err != nil {
		return level{}, err
	}
	defer f.Close()
	return readLevel(f)
}

// formatRE is Minecraft's codes for colours in a name.
var formatRE = regexp.MustCompile(`§.?`)

// shown is a name from a stranger's file, without what a person couldn't see.
func shown(s string) string {
	return apierr.Shorten(strings.Map(func(r rune) rune {
		if r == unicode.ReplacementChar || !unicode.IsPrint(r) && !unicode.IsSpace(r) || unicode.In(r, unicode.Variation_Selector, unicode.Other_Default_Ignorable_Code_Point) {
			return -1
		}
		return r
	}, server.ColourRE.ReplaceAllString(formatRE.ReplaceAllString(s, ""), "")), 40)
}

func uuidText(b []byte) string {
	h := hex.EncodeToString(b)
	return h[:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]
}

// ownerItems says whether the items of whoever played a world alone carry over.
// A server reads each player's own file, not the copy in level.dat.
func ownerItems(dir string, l level) string {
	if !l.alone {
		return ""
	}
	if len(l.player) == 16 {
		for _, folder := range []string{"playerdata", "players/data"} {
			if _, err := os.Stat(filepath.Join(dir, filepath.FromSlash(folder), uuidText(l.player)+".dat")); err == nil {
				return "This was a single-player world. Its owner keeps their items when they join with the same Minecraft account."
			}
		}
	}
	return "This was a single-player world, and its owner's items are kept only in a place a server does not read. They will start with an empty inventory."
}

func dataPacks(dir string) []string {
	out := []string{}
	entries, _ := os.ReadDir(filepath.Join(dir, "datapacks"))
	for _, e := range entries {
		// Paper's and ours are not the world's own.
		if name := e.Name(); name != "bukkit" && name != content.MenuPack {
			out = append(out, name)
		}
	}
	return out
}

// find lists the folders in an upload that hold a level.dat.
func find(dir string) ([]Found, error) {
	out := []Found{}
	damaged := false
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if rel != "." && strings.Count(rel, "/") >= maxDepth {
			return filepath.SkipDir
		}
		file := filepath.Join(p, "level.dat")
		if _, err := os.Stat(file); err != nil {
			return nil
		}
		// Paper's separate Nether and End folders belong to the world beside them.
		for _, suffix := range []string{"_nether", "_the_end"} {
			if main, ok := strings.CutSuffix(p, suffix); ok {
				if _, err := os.Stat(filepath.Join(main, "level.dat")); err == nil {
					return filepath.SkipDir
				}
			}
		}
		data, err := levelData(file)
		if err != nil {
			damaged = true
			return filepath.SkipDir
		}
		w := Found{Path: rel, Name: path.Base(rel), DataPacks: dataPacks(p), Owner: ownerItems(p, data)}
		if rel == "." {
			w.Path, w.Name = "", ""
		}
		if data.name != "" && data.name != "world" {
			w.Name = data.name
		}
		w.Name, w.Version = shown(w.Name), data.version
		out = append(out, w)
		if len(out) > 50 {
			return notAWorld("it holds more than 50 worlds")
		}
		return filepath.SkipDir
	})
	if err != nil {
		return nil, err
	}
	if len(out) == 0 {
		if damaged {
			return nil, notAWorld("its level.dat is damaged")
		}
		return nil, notAWorld("it has no level.dat, which every world has")
	}
	return out, nil
}

// finish looks at what arrived.
func (m *Uploads) finish(id string, u *upload) (UploadView, error) {
	worlds, err := find(u.dir)
	if err != nil {
		m.Drop(id)
		return UploadView{}, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	u.worlds, u.ready, u.busy = worlds, true, false
	return UploadView{UploadID: id, Size: u.bytes.Load(), Worlds: worlds}, nil
}

func tooLarge() error {
	return notAWorld("it is too large, or there is not enough room on the disk")
}

// ReceiveZip takes a world's .zip as it arrives.
func (m *Uploads) ReceiveZip(body io.Reader) (UploadView, error) {
	return m.receive(saveFrom(body))
}

func saveFrom(body io.Reader) func(archive string, room int64) error {
	return func(archive string, room int64) error {
		f, err := os.OpenFile(archive, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err != nil {
			return err
		}
		n, err := io.Copy(f, io.LimitReader(body, room+1))
		if closed := f.Close(); err == nil {
			err = closed
		}
		if err == nil && n > room {
			err = tooLarge()
		}
		return err
	}
}

// receive makes an upload of a .zip that save writes, which may take up room.
func (m *Uploads) receive(save func(archive string, room int64) error) (UploadView, error) {
	id, u, err := m.arrive(false, save, m.unzip)
	if err != nil {
		return UploadView{}, err
	}
	return m.finish(id, u)
}

// arrive makes an upload of an archive that save writes and unpack unpacks. It
// is left busy.
func (m *Uploads) arrive(lenient bool, save func(archive string, room int64) error, unpack func(u *upload, archive string) error) (string, *upload, error) {
	id, u, err := m.begin()
	if err != nil {
		return "", nil, err
	}
	u.lenient = lenient
	archive := u.dir + ".zip"
	err = func() error {
		left := m.Limits.Packed
		if free, total, ok := m.DiskSpace(u.dir); ok {
			left = min(left, free-max(1<<30, total/20))
		}
		if left <= 0 {
			return tooLarge()
		}
		if err := save(archive, left); err != nil {
			return err
		}
		return unpack(u, archive)
	}()
	if removed := os.Remove(archive); removed != nil && !errors.Is(removed, fs.ErrNotExist) {
		log.Print(removed)
	}
	if err != nil {
		m.Drop(id)
		return "", nil, err
	}
	return id, u, nil
}
