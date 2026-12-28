package backup

// Backup destinations: the places besides this computer that backup plans send
// copies to. They are set up once for the whole panel.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"

	"craftwarden/internal/apierr"
	"craftwarden/internal/server"
	"craftwarden/internal/system"
)

const (
	localPlace    = "local" // this computer, which needs no setting up
	destFolder    = "folder"
	markerFile    = "craftwarden-destination.json"
	destRoot      = "craftwarden"
	maxRecordSize = 64 << 10
	// maxCopyBytes is more than any backup, and small enough that sizes from a
	// destination can be added up.
	maxCopyBytes = 1 << 50
)

// Destination is one place backups can be sent.
type Destination struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Type string `json:"type"`
	Path string `json:"path"` // on the computer the destination is on
	// How to reach another computer; see ssh.go.
	Host    string `json:"host,omitempty"`
	Port    int    `json:"port,omitempty"`
	User    string `json:"user,omitempty"`
	HostKey string `json:"hostKey,omitempty"` // the only one trusted
	// Marker is the id in the folder's marker file. It tells that the right
	// disk is there, and which copies are on it.
	Marker string `json:"marker"`
}

type destFile struct {
	Panel        string        `json:"panel"` // this panel's folder in every destination
	Destinations []Destination `json:"destinations"`
}

type destStore struct {
	mu     sync.Mutex
	loaded bool
	file   destFile
}

var (
	panelIDRE  = regexp.MustCompile(`^[0-9a-f]{16}$`)
	serverIDRE = regexp.MustCompile(`^[0-9a-zA-Z_-]{1,64}$`)
)

// place is what a type of destination can do.
type place interface {
	// test says whether backups can be written there.
	test() error
	// list is what a folder holds; one that isn't there holds nothing.
	list(dir string) ([]placeEntry, error)
	// put writes a file under a temporary name, checks it against sum, and only
	// then gives it its name.
	put(ctx context.Context, dir, name string, src io.Reader, size int64, sum string) error
	// open reads a file until ctx ends.
	open(ctx context.Context, dir, name string) (io.ReadCloser, error)
	// remove deletes a file; one that isn't there is fine.
	remove(dir, name string) error
	// free is the room left, if the place can tell.
	free() (int64, bool)
}

type placeEntry struct {
	name string
	dir  bool
	size int64
}

func (m *Backups) destPath() string {
	return filepath.Join(m.DataDir, "panel", "backup-destinations.json")
}

// destsLocked reads the destinations. A damaged file is an error rather than an
// empty list, which would give the panel a new id.
func (m *Backups) destsLocked() (*destFile, error) {
	d := &m.dests
	if d.loaded {
		return &d.file, nil
	}
	var file destFile
	b, err := os.ReadFile(m.destPath())
	switch {
	case errors.Is(err, fs.ErrNotExist):
		file.Panel = system.RandomHex(8)
	case err != nil:
		return nil, err
	default:
		if err := json.Unmarshal(b, &file); err != nil || !panelIDRE.MatchString(file.Panel) {
			return nil, apierr.New(500, "data/panel/backup-destinations.json is damaged")
		}
	}
	d.file, d.loaded = file, true
	return &d.file, nil
}

func (m *Backups) saveDestsLocked(file destFile) error {
	b, err := json.MarshalIndent(file, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(m.destPath()), 0o700); err != nil {
		return err
	}
	if err := system.WriteFileAtomic(m.destPath(), b); err != nil {
		return err
	}
	m.dests.file = file
	return nil
}

// Destinations lists what has been set up, and this panel's id.
func (m *Backups) Destinations() ([]Destination, string, error) {
	m.dests.mu.Lock()
	defer m.dests.mu.Unlock()
	file, err := m.destsLocked()
	if err != nil {
		return nil, "", err
	}
	return append([]Destination{}, file.Destinations...), file.Panel, nil
}

func (m *Backups) destination(id string) (Destination, string, error) {
	list, panel, err := m.Destinations()
	if err != nil {
		return Destination{}, "", err
	}
	i := slices.IndexFunc(list, func(d Destination) bool { return d.ID == id })
	if i < 0 {
		return Destination{}, "", apierr.New(404, "backup destination not found")
	}
	return list[i], panel, nil
}

// sameFolder tells whether two destinations lead to one place in the same way.
func (d Destination) sameFolder(o Destination) bool {
	d.ID, d.Name, d.Marker = o.ID, o.Name, o.Marker
	return d == o
}

// SaveDestination adds a destination, or changes the one with in.ID.
func (m *Backups) SaveDestination(in Destination) (Destination, error) {
	name, err := server.CleanName(in.Name)
	if err != nil {
		return in, err
	}
	in.Name = name
	switch in.Type {
	case destFolder:
		if err := m.checkFolderPath(in.Path); err != nil {
			return in, err
		}
		in.Path = filepath.Clean(in.Path)
		in.Host, in.Port, in.User, in.HostKey = "", 0, "", ""
	case destSSH:
		if err := checkSSH(&in); err != nil {
			return in, err
		}
	default:
		return in, apierr.Invalid("a destination's type must be folder or ssh")
	}

	// The folder is read before the lock is taken: a share that hangs must not
	// stop every plan.
	list, _, err := m.Destinations()
	if err != nil {
		return in, err
	}
	old := slices.IndexFunc(list, func(d Destination) bool { return d.ID == in.ID })
	if in.ID != "" && old < 0 {
		return in, apierr.New(404, "backup destination not found")
	}
	switch {
	case old >= 0 && list[old].sameFolder(in):
		in.Marker = list[old].Marker
	case in.Type == destSSH:
		in.Marker, err = m.markRemote(in)
	default:
		in.Marker, err = markFolder(in.Path)
	}
	if err != nil {
		return in, apierr.Conflict("the folder could not be set up: " + plainError(err))
	}

	m.dests.mu.Lock()
	defer m.dests.mu.Unlock()
	file, err := m.destsLocked()
	if err != nil {
		return in, err
	}
	next := *file
	next.Destinations = slices.Clone(file.Destinations)
	at := slices.IndexFunc(next.Destinations, func(d Destination) bool { return d.ID == in.ID })
	if in.ID != "" && at < 0 {
		return in, apierr.New(404, "backup destination not found")
	}
	// Two entries for one folder would each delete old copies there.
	for i, d := range next.Destinations {
		if i != at && d.Marker == in.Marker {
			return in, apierr.Conflict("that folder is already the destination " + d.Name)
		}
	}
	if at < 0 {
		in.ID = system.RandomHex(6)
		next.Destinations = append(next.Destinations, in)
	} else {
		next.Destinations[at] = in
	}
	if err := m.saveDestsLocked(next); err != nil {
		return in, err
	}
	return in, nil
}

// DeleteDestination forgets a destination. What it holds stays there.
func (m *Backups) DeleteDestination(id string) error {
	// Held so that no plan can start using it meanwhile.
	m.planEdit.Lock()
	defer m.planEdit.Unlock()
	for _, s := range m.All() {
		if name := m.Of(s).planUsing(id); name != "" {
			return apierr.Conflict("the plan " + name + " on " + s.View().Name + " uses this destination; change or delete it first")
		}
	}
	m.dests.mu.Lock()
	defer m.dests.mu.Unlock()
	file, err := m.destsLocked()
	if err != nil {
		return err
	}
	next := *file
	next.Destinations = slices.DeleteFunc(slices.Clone(file.Destinations), func(d Destination) bool { return d.ID == id })
	if len(next.Destinations) == len(file.Destinations) {
		return apierr.New(404, "backup destination not found")
	}
	return m.saveDestsLocked(next)
}

// TestDestination checks that the right folder is there and can be written to.
func (m *Backups) TestDestination(id string) error {
	d, _, err := m.destination(id)
	if err != nil {
		return err
	}
	if err := m.openPlace(d).test(); err != nil {
		return apierr.Conflict(plainError(err))
	}
	return nil
}

// plainError words an error for people who must not see the folder it is about.
func plainError(err error) string {
	if e, ok := errors.AsType[*os.LinkError](err); ok {
		return e.Err.Error()
	}
	if e, ok := errors.AsType[*fs.PathError](err); ok {
		return e.Err.Error()
	}
	return err.Error()
}

// checkFolderPath refuses what can't be a destination: a relative path, a
// folder that isn't there, or anything in CraftWarden's own data.
func (m *Backups) checkFolderPath(p string) error {
	hint := ""
	if runtime.GOOS == "windows" {
		hint = `. For a network drive use \\computer\share, because a service often can't see drive letters`
	}
	if !filepath.IsAbs(p) {
		return apierr.Invalid("give the folder's full path" + hint)
	}
	info, err := os.Stat(p)
	if err != nil || !info.IsDir() {
		return apierr.Conflict("there is no such folder; create it, or plug in the disk" + hint)
	}
	data, err := os.Stat(m.DataDir)
	if err != nil {
		return err
	}
	real, err := filepath.EvalSymlinks(p)
	if err != nil {
		real = filepath.Clean(p) // some network shares can't be resolved
	}
	// By identity, not by name: links and letter case can't get around it.
	for _, start := range []string{real, filepath.Clean(p)} {
		for dir := start; ; dir = filepath.Dir(dir) {
			if info, err := os.Stat(dir); err == nil && os.SameFile(info, data) {
				return apierr.Invalid("choose a folder outside CraftWarden's own data folder")
			}
			if dir == filepath.Dir(dir) {
				break
			}
		}
	}
	return nil
}

type marker struct {
	ID string `json:"id"`
}

func readMarker(root *os.Root) (string, error) {
	f, err := root.Open(markerFile)
	if err != nil {
		return "", err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, 1024))
	if err != nil {
		return "", err
	}
	return parseMarker(b)
}

func parseMarker(b []byte) (string, error) {
	var m marker
	if err := json.Unmarshal(b, &m); err != nil || len(m.ID) != 32 {
		return "", errors.New("the file " + markerFile + " in the folder is damaged")
	}
	return m.ID, nil
}

// markFolder returns the folder's marker, writing one if it has none. One that
// is there is kept: it may hold the backups of a computer that was lost.
func markFolder(dir string) (string, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return "", err
	}
	defer root.Close()
	id, err := readMarker(root)
	if !errors.Is(err, fs.ErrNotExist) {
		return id, err
	}
	id = system.RandomHex(16)
	b, err := json.Marshal(marker{id})
	if err != nil {
		return "", err
	}
	f, err := root.OpenFile(markerFile, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return "", err
	}
	_, err = f.Write(b)
	if err == nil {
		err = f.Sync()
	}
	return id, errors.Join(err, f.Close())
}

type folderPlace struct {
	m    *Backups
	dest Destination
}

// root opens the folder for one operation, after making sure the right disk is
// there: an unplugged one can leave an empty folder, which would fill the main
// disk.
func (p folderPlace) root() (*os.Root, error) {
	if err := p.m.checkFolderPath(p.dest.Path); err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(p.dest.Path)
	if err != nil {
		return nil, err
	}
	id, err := readMarker(root)
	if errors.Is(err, fs.ErrNotExist) || (err == nil && id != p.dest.Marker) {
		err = errors.New("the folder is there but it is not the one that was set up; check that the right disk is connected")
	}
	if err != nil {
		root.Close()
		return nil, err
	}
	return root, nil
}

func (p folderPlace) test() error {
	root, err := p.root()
	if err != nil {
		return err
	}
	defer root.Close()
	probe := "craftwarden-test-" + system.RandomHex(8)
	if err := root.WriteFile(probe, []byte("test"), 0o600); err != nil {
		return err
	}
	return root.Remove(probe)
}

func (p folderPlace) list(dir string) ([]placeEntry, error) {
	root, err := p.root()
	if err != nil {
		return nil, err
	}
	defer root.Close()
	entries, err := fs.ReadDir(root.FS(), dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []placeEntry
	for _, e := range entries {
		info, err := e.Info()
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if e.IsDir() || info.Mode().IsRegular() {
			out = append(out, placeEntry{e.Name(), e.IsDir(), info.Size()})
		}
	}
	return out, nil
}

type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (c ctxReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}

func (p folderPlace) put(ctx context.Context, dir, name string, src io.Reader, size int64, sum string) (err error) {
	root, err := p.root()
	if err != nil {
		return err
	}
	defer root.Close()
	if err := root.MkdirAll(filepath.FromSlash(dir), 0o700); err != nil {
		return err
	}
	final := filepath.FromSlash(path.Join(dir, name))
	part := final + ".part"
	out, err := root.OpenFile(part, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			root.Remove(part)
		}
	}()
	n, err := p.m.CopyFile(out, ctxReader{ctx, src})
	if err == nil {
		err = out.Sync()
	}
	if err = errors.Join(err, out.Close()); err != nil {
		return err
	}
	if n != size {
		return fmt.Errorf("the copy was cut off: %d of %d bytes were written", n, size)
	}
	// Read back, in case what arrived is not what was sent.
	in, err := root.Open(part)
	if err != nil {
		return err
	}
	h := sha256.New()
	_, err = io.Copy(h, ctxReader{ctx, in})
	in.Close()
	if err != nil {
		return err
	}
	if hex.EncodeToString(h.Sum(nil)) != sum {
		return errors.New("the copy does not match the backup")
	}
	if err := root.Rename(part, final); err != nil {
		return err
	}
	system.SyncDir(filepath.Join(p.dest.Path, filepath.FromSlash(dir)))
	return nil
}

func (p folderPlace) open(_ context.Context, dir, name string) (io.ReadCloser, error) {
	root, err := p.root()
	if err != nil {
		return nil, err
	}
	defer root.Close() // the file stays open
	return root.Open(filepath.FromSlash(path.Join(dir, name)))
}

func (p folderPlace) remove(dir, name string) error {
	root, err := p.root()
	if err != nil {
		return err
	}
	defer root.Close()
	err = root.Remove(filepath.FromSlash(path.Join(dir, name)))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

func (p folderPlace) free() (int64, bool) {
	free, _, ok := p.m.DiskSpace(p.dest.Path)
	return free, ok
}

// destDir is where one server's backups go in a destination, so that two panels
// can share one.
func destDir(panel, server string) string { return path.Join(destRoot, panel, server) }

// OtherBackup is a backup in a destination that this panel has no record of:
// another panel's, or one of its own that it lost track of.
type OtherBackup struct {
	Panel   string `json:"panel"`
	Server  string `json:"server"`
	Name    string `json:"name"` // the server's, when it was sent
	Backup  Backup `json:"backup"`
	created int64
}

// copyRecord reads and checks the record beside a copy. Whoever can write to
// the destination can write it, so nothing in it is trusted beyond its limits.
func copyRecord(ctx context.Context, p place, dir, id string, zipSize int64) (sentRecord, error) {
	var rec sentRecord
	ctx, cancel := context.WithTimeout(ctx, sshBrief)
	defer cancel()
	in, err := p.open(ctx, dir, id+".json")
	if err != nil {
		return rec, err
	}
	defer in.Close()
	if err := json.NewDecoder(io.LimitReader(in, maxRecordSize)).Decode(&rec); err != nil {
		return rec, err
	}
	if rec.ID != id || rec.Bytes <= 0 || rec.Files <= 0 || rec.ZipSize != zipSize ||
		rec.Bytes > maxCopyBytes || rec.ZipSize > maxCopyBytes || len(rec.SHA256) != 64 {
		return rec, errors.New("the backup's record does not fit it")
	}
	return rec, nil
}

// completeCopies is the backups in a folder that have both a zip and a record.
func completeCopies(entries []placeEntry) map[string]int64 {
	zips, out := map[string]int64{}, map[string]int64{}
	for _, e := range entries {
		if id, ok := strings.CutSuffix(e.name, ".zip"); ok && !e.dir && backupIDRE.MatchString(id) {
			zips[id] = e.size
		}
	}
	for _, e := range entries {
		if id, ok := strings.CutSuffix(e.name, ".json"); ok && !e.dir {
			if size, ok := zips[id]; ok {
				out[id] = size
			}
		}
	}
	return out
}

// recorded is the copies in a place that a server's record has.
func (m *Backups) recorded(server, marker string) map[string]bool {
	out := map[string]bool{}
	if s := m.Get(server); s != nil {
		m.Of(s).loadBackups()
		m.Of(s).mu.Lock()
		defer m.Of(s).mu.Unlock()
		for _, c := range m.Of(s).ledger.Copies {
			if c.Place == marker {
				out[c.Meta.ID] = true
			}
		}
	}
	return out
}

// OtherBackups lists what a destination holds that this panel has no record of.
func (m *Backups) OtherBackups(id string) ([]OtherBackup, error) {
	d, own, err := m.destination(id)
	if err != nil {
		return nil, err
	}
	p := m.openPlace(d)
	out := []OtherBackup{}
	panels, err := p.list(destRoot)
	if err != nil {
		return nil, apierr.Conflict(plainError(err))
	}
	for _, panel := range panels {
		if !panel.dir || !panelIDRE.MatchString(panel.name) {
			continue
		}
		servers, err := p.list(path.Join(destRoot, panel.name))
		if err != nil {
			return nil, apierr.Conflict(plainError(err))
		}
		for _, server := range servers {
			if !server.dir || !serverIDRE.MatchString(server.name) {
				continue
			}
			dir := destDir(panel.name, server.name)
			entries, err := p.list(dir)
			if err != nil {
				return nil, apierr.Conflict(plainError(err))
			}
			var known map[string]bool
			if panel.name == own {
				known = m.recorded(server.name, d.Marker)
			}
			for backup, size := range completeCopies(entries) {
				if known[backup] {
					continue
				}
				rec, err := copyRecord(m.Ctx, p, dir, backup, size)
				if err != nil || len(out) >= maxKeep {
					continue
				}
				out = append(out, OtherBackup{Panel: panel.name, Server: server.name, Name: rec.ServerName,
					created: rec.Created.Unix(),
					Backup: Backup{ID: rec.ID, Created: rec.Created, SizeMB: megabytes(rec.ZipSize),
						Reason: publicReason(rec.Reason), Version: rec.Version, Kind: rec.Kind,
						Plans: []PlanRef{}, Places: []PlaceRef{{d.ID, d.Name}}, Waiting: []string{}}})
			}
		}
	}
	slices.SortFunc(out, func(a, b OtherBackup) int { return int(b.created - a.created) })
	return out, nil
}
