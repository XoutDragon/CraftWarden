package backup

import (
	"archive/zip"
	"compress/flate"
	"crypto/rand"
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
	"slices"
	"strings"
	"sync"
	"time"

	"craftwarden/internal/apierr"
	"craftwarden/internal/catalog"
	"craftwarden/internal/platform"
	"craftwarden/internal/server"
	"craftwarden/internal/system"
)

// NetworkRecord is the file with a network's settings, in its folder and in the
// backups of its worlds.
const NetworkRecord = "network.json"

// Backups are the backups of every server, their plans, and the places copies
// go to.
type Backups struct {
	*server.Manager
	servers server.Kept[Server]

	// How a backup is made; tests replace these.
	saveTimeout time.Duration // how long Minecraft gets to save the world
	queryEvery  time.Duration // between asks whether Bedrock's files are ready
	CopyFile    func(io.Writer, io.Reader) (int64, error)

	// A world of a network belongs to more than its own files. LinkedRecord is
	// where its network's settings are, which go along in a backup, and
	// OpenRestored fits files from such a backup to a server that is on its own
	// now.
	LinkedRecord func(server string) string
	OpenRestored func(s *server.Server, next, kind string, was *server.WorldLink) error

	dests     destStore
	key       sshKey                  // CraftWarden's own, for SSH destinations
	planEdit  sync.Mutex              // one change to plans or destinations in use at a time
	openPlace func(Destination) place // replaced in tests
	sendMu    sync.Mutex
	sending   map[string]bool // destinations being sent to
	senders   sync.WaitGroup
	// uploadHook lets a test stop an upload between steps.
	uploadHook func(point string) error
}

// New is the backups of these servers. Start has their plans run.
func New(m *server.Manager) *Backups {
	b := &Backups{Manager: m, saveTimeout: time.Minute, queryEvery: time.Second, CopyFile: io.Copy, sending: map[string]bool{},
		LinkedRecord: func(string) string { return "" },
		OpenRestored: func(*server.Server, string, string, *server.WorldLink) error { return nil }}
	b.openPlace = func(d Destination) place {
		if d.Type == destSSH {
			return sshPlace{b, d}
		}
		return folderPlace{b, d}
	}
	return b
}

// Of is a server together with its backups.
func (m *Backups) Of(s *server.Server) *Server {
	return m.servers.Of(s, func() *Server { return &Server{Server: s, all: m} })
}

// Server is one server and what its backups keep, apart from the server's
// own state.
type Server struct {
	*server.Server
	all *Backups

	// mu guards the plans, the record of copies and the records of local
	// backups. A server is held before it is taken, never after.
	mu           sync.Mutex
	loaded       bool
	plans        planFile
	plansErr     error // why plans can't be used; nil normally
	ledger       ledger
	ledgerBroken bool
	lastTry      map[string]time.Time // by plan
	inUse        map[string]int       // local backups being read
	making       string               // the backup being made for a destination
	sendingPlans map[string]int       // plans whose backup is being sent
	cancelFetch  func()               // gives up a restore's download
	// finishing is held while a plan's backup gets its record, so that no plan
	// changes between deciding who keeps it and saying so. Take it before
	// holding the server.
	finishing sync.Mutex
}

// Why a backup was made. Only scheduled ones are ever deleted automatically.
const (
	ReasonManual   = "manual"
	reasonSchedule = "schedule"
	ReasonUpdate   = "update" // made before an update
)

const (
	maxEveryHour = 24 * 30
	maxKeep      = 1000
)

// A backup id is the time it was made and a random part, and nothing else, so
// it is always safe to use as a file name.
var backupIDRE = regexp.MustCompile(`^\d{8}-\d{6}-[0-9a-f]{6}$`)

// Meta is saved beside each zip as <id>.json. A backup exists once this file
// does.
type Meta struct {
	ID      string    `json:"id"`
	Created time.Time `json:"created"`
	Reason  string    `json:"reason"`
	Version string    `json:"version"`
	Kind    string    `json:"kind"`
	Bytes   int64     `json:"bytes"` // unpacked; a restore accepts no more
	Files   int       `json:"files"` // entries in the zip; likewise
	// Content says that the backup knows about content.json: it holds it, or
	// there was none. Backups made before this leave the server's as it is.
	Content bool   `json:"content,omitempty"`
	Extra   int    `json:"extra,omitempty"` // entries that are not the server's files; 0 is 1
	ZipSize int64  `json:"zipSize"`
	SHA256  string `json:"sha256,omitempty"` // of the zip
	// Plans are those that keep this backup on this computer. Staged says that
	// none does: it is only here until it has been sent.
	Plans  []string `json:"plans,omitempty"`
	Staged bool     `json:"staged,omitempty"`
}

// holders is Plans, counting a scheduled backup from before there were plans as
// the legacy plan's.
func (m Meta) holders() []string {
	if len(m.Plans) == 0 && m.Reason == reasonSchedule {
		return []string{legacyPlan}
	}
	return m.Plans
}

// setReason names a plan's backup. An older version of CraftWarden deletes old
// "schedule" ones by the schedule in panel.json, so only those that the legacy
// plan alone keeps are called that.
func (m *Meta) setReason() {
	if m.Reason != reasonSchedule && m.Reason != reasonPlan {
		return
	}
	m.Reason = reasonPlan
	if !m.Staged && len(m.Plans) == 1 && m.Plans[0] == legacyPlan {
		m.Reason = reasonSchedule
	}
}

func publicReason(reason string) string {
	if reason == reasonPlan {
		return reasonSchedule
	}
	return reason
}

// Backup is a backup as the UI sees it.
type Backup struct {
	ID      string    `json:"id"`
	Created time.Time `json:"created"`
	SizeMB  int64     `json:"sizeMB"`
	Reason  string    `json:"reason"`
	Version string    `json:"version"`
	Kind    string    `json:"kind"`
	// Plans that keep it, where it is, and where it is still to go.
	Plans   []PlanRef  `json:"plans"`
	Places  []PlaceRef `json:"places"`
	Waiting []string   `json:"waiting"`
}

// PlanRef names a plan.
type PlanRef struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// PlaceRef names a place a backup is in: localPlace or a destination's id.
type PlaceRef struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

func megabytes(n int64) int64 { return (n + 1<<20 - 1) >> 20 }

// Schedule is how often a server is backed up. 0 hours is off.
type Schedule struct {
	EveryHours int `json:"everyHours"`
	Keep       int `json:"keep"`
}

func (s *Server) backupDir() string {
	return filepath.Join(s.all.DataDir, "backups", filepath.Base(s.Dir))
}

func (s *Server) backupPath(id, ext string) string {
	return filepath.Join(s.backupDir(), id+ext)
}

// backup returns the record of one backup.
func (s *Server) backup(id string) (Meta, error) {
	var meta Meta
	missing := apierr.New(404, "backup not found")
	if !backupIDRE.MatchString(id) {
		return meta, missing
	}
	b, err := os.ReadFile(s.backupPath(id, ".json"))
	if errors.Is(err, fs.ErrNotExist) {
		return meta, missing
	}
	if err != nil {
		return meta, err
	}
	if err := json.Unmarshal(b, &meta); err != nil || meta.ID != id {
		return meta, apierr.New(500, "this backup's record is damaged")
	}
	if _, err := os.Stat(s.backupPath(id, ".zip")); err != nil {
		return meta, missing
	}
	return meta, nil
}

// BackupMetas lists the complete backups, newest first.
func (s *Server) BackupMetas() ([]Meta, error) {
	entries, err := os.ReadDir(s.backupDir())
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	var out []Meta
	for _, e := range entries {
		id, ok := strings.CutSuffix(e.Name(), ".json")
		if !ok {
			continue
		}
		if meta, err := s.backup(id); err == nil {
			out = append(out, meta)
		}
	}
	slices.SortFunc(out, func(a, b Meta) int {
		if c := b.Created.Compare(a.Created); c != 0 {
			return c
		}
		return strings.Compare(b.ID, a.ID)
	})
	return out, nil
}

// Backups lists the server's backups, newest first, wherever they are.
func (s *Server) Backups() ([]Backup, error) {
	dests, _, err := s.all.Destinations()
	if err != nil {
		return nil, err
	}
	s.loadBackups()
	metas, err := s.BackupMetas()
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	byID := map[string]*Backup{}
	held := map[string][]string{}
	get := func(m Meta) *Backup {
		b := byID[m.ID]
		if b == nil {
			b = &Backup{ID: m.ID, Created: m.Created, SizeMB: megabytes(m.ZipSize), Reason: publicReason(m.Reason),
				Version: m.Version, Kind: m.Kind, Plans: []PlanRef{}, Places: []PlaceRef{}, Waiting: []string{}}
			byID[m.ID] = b
		}
		return b
	}
	for _, m := range metas {
		b := get(m)
		b.Places = append(b.Places, PlaceRef{localPlace, "This computer"})
		held[m.ID] = append(held[m.ID], m.holders()...)
	}
	for _, c := range s.ledger.Copies {
		i := slices.IndexFunc(dests, func(d Destination) bool { return d.Marker == c.Place })
		if i < 0 || c.Removing {
			continue
		}
		b := get(c.Meta)
		b.Places = append(b.Places, PlaceRef{dests[i].ID, dests[i].Name})
		held[c.Meta.ID] = append(held[c.Meta.ID], c.Plans...)
	}
	for _, w := range s.ledger.Waiting {
		b := byID[w.Backup]
		if i := slices.IndexFunc(dests, func(d Destination) bool { return d.ID == w.Destination }); i >= 0 && b != nil {
			b.Waiting = append(b.Waiting, dests[i].Name)
			held[w.Backup] = append(held[w.Backup], w.Plans...)
		}
	}
	out := []Backup{}
	for id, b := range byID {
		for _, p := range s.plans.Plans {
			if slices.Contains(held[id], p.ID) {
				b.Plans = append(b.Plans, PlanRef{p.ID, p.Name})
			}
		}
		out = append(out, *b)
	}
	slices.SortFunc(out, func(a, b Backup) int {
		if c := b.Created.Compare(a.Created); c != 0 {
			return c
		}
		return strings.Compare(b.ID, a.ID)
	})
	return out, nil
}

// StartBackup makes a backup in the background.
func (s *Server) StartBackup(reason string) error {
	return s.startBackupJob(func(report func(string, int)) error {
		if _, err := s.MakeBackup(reason, report); err != nil {
			return s.JobError("the backup failed", err)
		}
		return nil
	})
}

func (s *Server) startBackupJob(work func(report func(string, int)) error) error {
	defer s.all.Hub.Notify()
	return s.Hold(func(h server.Held) error {
		switch state := h.Look().State; state {
		case server.StateRunning, server.StateStopped, server.StateCrashed:
		default:
			return apierr.Conflict("the server can't be backed up while it is " + state)
		}
		return h.Start(server.Work{Kind: server.JobBackup, Step: "Preparing the backup", Do: work})
	})
}

// MakeBackup writes one backup. It is run from inside a job, which keeps the
// server from being started, restored or deleted meanwhile. Each of complete
// can add to the record just before it is written.
func (s *Server) MakeBackup(reason string, report func(string, int), complete ...func(*Meta) error) (meta Meta, err error) {
	at := s.Look()
	cfg, run, exited := at.Config, at.Run, at.Exited
	var watch *saveWatch // while it runs

	// unchanged tells whether the process is still in the state we copy it in.
	unchanged := func() error {
		now := s.Look()
		if now.Run != run || (run != 0 && (now.State != server.StateRunning || now.ShuttingDown)) {
			return errors.New("the server stopped during the backup; make it again")
		}
		if watch != nil && watch.wasDisturbed() {
			return errDisturbed
		}
		return nil
	}

	// Saving is turned back on however this ends, and only once.
	savingOn := func() error { return nil }
	var listed map[string]int64 // Bedrock says how much of each world file to copy
	if run != 0 {
		if at.State != server.StateRunning {
			return meta, errors.New("the server is not ready yet")
		}
		bedrock := !s.all.Installer.Program(cfg.Kind).Java()
		resume := "save-on"
		if bedrock {
			resume = "save resume"
		}
		watch = &saveWatch{bedrock: bedrock}
		s.Listen(watch.line)
		defer s.Listen(nil)
		await := func(stage int, command, step string) error {
			next := watch.expect(stage)
			if !s.Send(run, command) {
				return errors.New("the server is not reading commands")
			}
			report(step, 0)
			select {
			case <-next:
				return nil
			case <-exited:
				return errors.New("the server stopped during the backup; make it again")
			case <-time.After(s.all.saveTimeout):
				return fmt.Errorf("Minecraft did not answer %s within %s", command, s.all.saveTimeout)
			}
		}
		done := false
		defer func() {
			if !done {
				s.saveOn(run, resume)
			}
		}()
		savingOn = func() error {
			done = true
			if err := await(awaitOn, resume, "Turning saving back on"); err != nil {
				s.saveOn(run, resume)
				return err
			}
			return unchanged()
		}
		if bedrock {
			if listed, err = s.holdBedrock(watch, run, exited, await); err != nil {
				return meta, err
			}
		} else {
			if err := await(awaitOff, "save-off", "Pausing saving"); err != nil {
				return meta, err
			}
			if err := await(awaitSaved, "save-all flush", "Saving the world"); err != nil {
				return meta, err
			}
		}
	}

	if run == 0 {
		if err := s.CheckUnused(); err != nil {
			return meta, err
		}
	}
	worlds, err := s.worldFolders(cfg.Kind)
	if err != nil {
		return meta, err
	}
	root, err := os.OpenRoot(s.FilesDir())
	if err != nil {
		return meta, err
	}
	defer root.Close()
	entries, total, err := ScanFiles(root, worlds)
	if err != nil {
		return meta, err
	}
	if listed != nil {
		if entries, total, err = onlyListed(entries, listed); err != nil {
			return meta, err
		}
	}
	if err := os.MkdirAll(s.backupDir(), 0o700); err != nil {
		return meta, err
	}
	// The zip is no larger than what goes in, give or take its index.
	if err := s.all.NeedSpace(s.backupDir(), total, true); err != nil {
		return meta, err
	}

	raw := make([]byte, 3)
	rand.Read(raw)
	now := time.Now().UTC()
	meta = Meta{ID: now.Format("20060102-150405-") + hex.EncodeToString(raw), Created: now,
		Reason: reason, Version: cfg.Version, Kind: cfg.Kind}

	part := s.backupPath(meta.ID, ".zip.part")
	f, err := os.OpenFile(part, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return meta, err
	}
	defer os.Remove(part) // gone already once renamed
	defer f.Close()

	sum := sha256.New()
	zw := zip.NewWriter(io.MultiWriter(f, sum))
	zw.RegisterCompressor(zip.Deflate, func(w io.Writer) (io.WriteCloser, error) {
		return flate.NewWriter(w, flate.BestSpeed)
	})
	panel, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return meta, err
	}
	w, err := zw.CreateHeader(&zip.FileHeader{Name: "panel.json", Method: zip.Deflate, Modified: now})
	if err != nil {
		return meta, err
	}
	if _, err := w.Write(panel); err != nil {
		return meta, err
	}
	meta.Bytes, meta.Files, meta.Extra, meta.Content = int64(len(panel)), 1, 1, true
	// Where each mod came from, which has to go back with the files.
	var records []byte
	err = s.Hold(func(server.Held) (err error) {
		records, err = os.ReadFile(s.RecordPath())
		return err
	})
	switch {
	case err == nil:
		w, err := zw.CreateHeader(&zip.FileHeader{Name: server.ContentRecord, Method: zip.Deflate, Modified: now})
		if err != nil {
			return meta, err
		}
		if _, err := w.Write(records); err != nil {
			return meta, err
		}
		meta.Bytes += int64(len(records))
		meta.Files++
		meta.Extra++
	case !errors.Is(err, fs.ErrNotExist):
		return meta, err
	}

	// The network a world is in, for whoever rebuilds a panel by hand. A
	// restore leaves it alone.
	if cfg.Link != nil {
		if b, err := os.ReadFile(s.all.LinkedRecord(s.ID())); err == nil {
			w, err := zw.CreateHeader(&zip.FileHeader{Name: NetworkRecord, Method: zip.Deflate, Modified: now})
			if err != nil {
				return meta, err
			}
			if _, err := w.Write(b); err != nil {
				return meta, err
			}
			meta.Bytes += int64(len(b))
			meta.Files++
			meta.Extra++
		}
	}

	progress := &catalog.ProgressWriter{Total: total, Fn: func(pct int) { report("Backing up", min(pct, 100)) }}
	for _, e := range entries {
		if err := unchanged(); err != nil {
			return meta, err
		}
		n, added, err := s.addToZip(zw, root, e, progress, unchanged)
		if err != nil {
			return meta, err
		}
		if added {
			meta.Bytes += n
			meta.Files++
		}
	}
	if err := unchanged(); err != nil {
		return meta, err
	}
	// The answer to save-on also tells whether saving stayed off all along, so
	// it comes before the backup is kept.
	if err := savingOn(); err != nil {
		return meta, err
	}
	if err := zw.Close(); err != nil {
		return meta, err
	}
	if err := f.Sync(); err != nil {
		return meta, err
	}
	info, err := f.Stat()
	if err != nil {
		return meta, err
	}
	meta.ZipSize, meta.SHA256 = info.Size(), hex.EncodeToString(sum.Sum(nil))
	if err := f.Close(); err != nil {
		return meta, err
	}
	for _, fn := range complete {
		if err := fn(&meta); err != nil {
			return meta, err
		}
	}
	record, err := json.Marshal(meta)
	if err != nil {
		return meta, err
	}
	if err := os.Rename(part, s.backupPath(meta.ID, ".zip")); err != nil {
		return meta, err
	}
	// The zip's name is on disk before anything says the backup exists.
	system.SyncDir(s.backupDir())
	system.SyncDir(filepath.Dir(s.backupDir()))
	system.SyncDir(s.all.DataDir)
	if err := system.WriteFileAtomic(s.backupPath(meta.ID, ".json"), record); err != nil {
		os.Remove(s.backupPath(meta.ID, ".zip"))
		return meta, err
	}
	return meta, nil
}

type fileEntry struct {
	Name string // with forward slashes, relative to the files folder
	Dir  bool
	size int64
	Mod  time.Time
	// listed is a file to be copied only as far as size.
	listed bool
}

// leftOut reports what a backup does not need: logs, and the lock a running
// server holds on its world. A world folder is kept whatever it is called.
func leftOut(name string, dir bool, worlds []string) bool {
	if dir {
		return (name == "logs" || name == "crash-reports") &&
			!slices.ContainsFunc(worlds, func(w string) bool { return strings.EqualFold(w, name) })
	}
	return path.Base(name) == "session.lock"
}

// ScanFiles lists what goes into a backup and how large it is.
func ScanFiles(root *os.Root, worlds []string) (entries []fileEntry, total int64, err error) {
	err = fs.WalkDir(root.FS(), ".", func(name string, d fs.DirEntry, err error) error {
		if errors.Is(err, fs.ErrNotExist) && name != "." {
			return nil // deleted while we looked
		}
		if err != nil || name == "." {
			return err
		}
		if leftOut(name, d.IsDir(), worlds) {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		// Leaving a link out would make a backup that looks whole and is not.
		if d.Type()&(fs.ModeSymlink|fs.ModeIrregular) != 0 {
			return fmt.Errorf("%s is a link, which can't be backed up; put the real file or folder in its place", name)
		}
		if !d.IsDir() && !d.Type().IsRegular() {
			return nil // a socket or pipe holds nothing to keep
		}
		info, err := d.Info()
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		e := fileEntry{Name: name, Dir: d.IsDir(), Mod: info.ModTime()}
		if !e.Dir {
			e.size = info.Size()
			total += e.size
		}
		entries = append(entries, e)
		return nil
	})
	return entries, total, err
}

// Files that are compressed already are stored as they are.
var stored = map[string]bool{".mca": true, ".mcc": true, ".jar": true, ".zip": true, ".gz": true, ".png": true}

// addToZip copies one file or folder into the backup under files/.
func (s *Server) addToZip(zw *zip.Writer, root *os.Root, e fileEntry, progress io.Writer,
	check func() error) (n int64, added bool, err error) {
	h := &zip.FileHeader{Name: "files/" + e.Name, Method: zip.Deflate, Modified: e.Mod}
	if e.Dir {
		h.Name += "/"
		h.SetMode(fs.ModeDir | 0o755)
		_, err := zw.CreateHeader(h)
		return 0, true, err
	}
	in, err := root.Open(filepath.FromSlash(e.Name))
	if errors.Is(err, fs.ErrNotExist) && !e.listed {
		return 0, false, nil // deleted since the scan
	}
	if err != nil {
		return 0, false, err
	}
	defer in.Close()
	info, err := in.Stat()
	if err != nil {
		return 0, false, err
	}
	if stored[strings.ToLower(path.Ext(e.Name))] {
		h.Method = zip.Store
	}
	h.SetMode(info.Mode().Perm())
	w, err := zw.CreateHeader(h)
	if err != nil {
		return 0, false, err
	}
	var from io.Reader = &checkedReader{in, check}
	if e.listed {
		from = io.LimitReader(from, e.size)
	}
	n, err = s.all.CopyFile(io.MultiWriter(w, progress), from)
	if err == nil && e.listed && n != e.size {
		err = errors.New("it is shorter than Minecraft said")
	}
	if err != nil {
		return n, false, fmt.Errorf("could not copy %s: %w", e.Name, err)
	}
	return n, true, nil
}

// checkedReader stops a long copy as soon as there is no point finishing it.
type checkedReader struct {
	r     io.Reader
	check func() error
}

func (c *checkedReader) Read(p []byte) (int, error) {
	if err := c.check(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}

var errDisturbed = errors.New("the world was saved, or saving was turned on, during the backup; make it again")

// saveOn turns world saving back on, waiting if the server is too busy to take
// the command. A process that is gone or stopping needs nothing: Minecraft
// saves on the way out regardless.
func (s *Server) saveOn(run int64, command string) {
	for end := time.Now().Add(s.all.saveTimeout); ; time.Sleep(100 * time.Millisecond) {
		if s.Send(run, command) {
			return
		}
		if now := s.Look(); now.Run != run || now.State == server.StateStopping {
			return
		}
		if time.Now().After(end) {
			s.AddLine("[CraftWarden] World saving may still be off. Run the command " + command + ", or restart the server.")
			return
		}
	}
}

func (s *Server) removeBackup(id string) error {
	// The record goes first, so a half-deleted backup is never listed.
	if err := os.Remove(s.backupPath(id, ".json")); err != nil {
		return err
	}
	return os.Remove(s.backupPath(id, ".zip"))
}

// DeleteBackup removes one backup from one place for good: this computer, or a
// destination.
func (s *Server) DeleteBackup(id string, from ...string) error {
	at := localPlace
	if len(from) > 0 && from[0] != "" {
		at = from[0]
	}
	s.loadBackups()
	busy := func() error {
		job := s.Look().Job
		if job != nil && job.Kind == server.JobRestore {
			return apierr.Conflict("wait until the restore is done")
		}
		if job != nil && job.Kind == server.JobUpdate {
			return apierr.Conflict("wait until the update is done")
		}
		return nil
	}
	if at == localPlace {
		if _, err := s.backup(id); err != nil {
			return err
		}
		if err := busy(); err != nil {
			return err
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		// A copy not yet sent can't be sent without it.
		if slices.ContainsFunc(s.ledger.Waiting, func(w waitingCopy) bool { return w.Backup == id }) {
			l := s.ledger.clone()
			l.Waiting = slices.DeleteFunc(l.Waiting, func(w waitingCopy) bool { return w.Backup == id })
			if err := s.saveLedgerLocked(l); err != nil {
				return err
			}
		}
		return s.removeBackup(id)
	}
	d, _, err := s.all.destination(at)
	if err != nil {
		return err
	}
	if err := busy(); err != nil {
		return err
	}
	s.mu.Lock()
	l := s.ledger.clone()
	i := slices.IndexFunc(l.Copies, func(c sentCopy) bool { return c.Place == d.Marker && c.Meta.ID == id })
	s.mu.Unlock()
	if i < 0 {
		return apierr.New(404, "backup not found")
	}
	p, dir, err := s.placeOf(d.Marker)
	if err == nil {
		err = removeCopy(p, dir, id)
	}
	if err != nil {
		return apierr.Conflict("the backup could not be deleted there: " + plainError(err))
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	l = s.ledger.clone()
	l.Copies = slices.DeleteFunc(l.Copies, func(c sentCopy) bool { return c.Place == d.Marker && c.Meta.ID == id })
	return s.saveLedgerLocked(l)
}

// changedSince reports whether the files may differ from those in a backup.
func (s *Server) changedSince(last Meta) bool {
	cfg := s.Config()
	root, err := os.OpenRoot(s.FilesDir())
	if err != nil {
		return true
	}
	defer root.Close()
	worlds, err := s.worldFolders(cfg.Kind)
	if err != nil {
		return true // the backup will say what is wrong
	}
	entries, _, err := ScanFiles(root, worlds)
	// The count includes panel.json and content.json; fewer or more means files
	// came or went.
	return err != nil || cfg.Version != last.Version || len(entries)+max(last.Extra, 1) != last.Files ||
		slices.ContainsFunc(entries, func(e fileEntry) bool { return e.Mod.After(last.Created) })
}

func (s *Server) worldFolders(kind string) ([]string, error) {
	if kind == platform.KindBedrock {
		return server.BedrockWorldFolders(s.FilesDir())
	}
	return server.WorldFolders(s.FilesDir())
}
