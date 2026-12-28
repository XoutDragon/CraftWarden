package backup

// The copies backup plans send to destinations: the panel's record of them,
// sending them, and removing old ones.

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"craftwarden/internal/apierr"
	"craftwarden/internal/server"
	"craftwarden/internal/system"
)

const ledgerFile = "copies.json" // in the server's backups folder

// sentCopy is one backup in one destination.
type sentCopy struct {
	Place string   `json:"place"` // the destination's marker
	Meta  Meta     `json:"meta"`
	Plans []string `json:"plans"` // those that count it among the ones they keep
	// Removing is set before an old copy is deleted, so that a deletion that
	// fails halfway is finished later.
	Removing bool `json:"removing,omitempty"`
}

// waitingCopy is a backup still to be sent. There is at most one per plan.
type waitingCopy struct {
	Destination string   `json:"destination"`
	Backup      string   `json:"backup"`
	Plans       []string `json:"plans"`
	tries       int
	next        time.Time
}

type ledger struct {
	Copies  []sentCopy    `json:"copies"`
	Waiting []waitingCopy `json:"waiting"`
	// Replaced are backups that waited until a newer one took their place.
	// Only these and the sent ones may be swept.
	Replaced []string `json:"replaced,omitempty"`
}

func (l ledger) clone() ledger {
	out := ledger{slices.Clone(l.Copies), slices.Clone(l.Waiting), slices.Clone(l.Replaced)}
	for i := range out.Copies {
		out.Copies[i].Plans = slices.Clone(out.Copies[i].Plans)
	}
	for i := range out.Waiting {
		out.Waiting[i].Plans = slices.Clone(out.Waiting[i].Plans)
	}
	return out
}

// sentRecord is the file beside a copy in a destination.
type sentRecord struct {
	Meta
	ServerName string `json:"serverName"`
}

func (s *Server) loadLedgerLocked() {
	b, err := os.ReadFile(s.backupPath(strings.TrimSuffix(ledgerFile, ".json"), ".json"))
	if errors.Is(err, fs.ErrNotExist) {
		return
	}
	if err == nil {
		err = json.Unmarshal(b, &s.ledger)
	}
	if err != nil {
		log.Printf("%s: the record of backup copies can't be read: %v", s.ID(), err)
		s.ledger = ledger{}
		s.plansErr = apierr.New(500, "the record of backup copies is damaged; see "+ledgerFile+" in the server's backups folder")
		s.ledgerBroken = true
	}
}

func (s *Server) saveLedgerLocked(l ledger) error {
	if s.ledgerBroken {
		return errors.New("the record of backup copies is damaged")
	}
	b, err := json.Marshal(l)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(s.backupDir(), 0o700); err != nil {
		return err
	}
	if err := system.WriteFileAtomic(s.backupPath(strings.TrimSuffix(ledgerFile, ".json"), ".json"), b); err != nil {
		return err
	}
	s.ledger = l
	return nil
}

func (s *Server) logSave(l ledger) {
	if err := s.saveLedgerLocked(l); err != nil {
		log.Printf("%s: %v", s.ID(), err)
	}
}

// supersedeLocked leaves each plan only its newest waiting copy, now or after a
// stop that left two, and returns the backups that no longer wait. Newest is the
// last added, not the latest date: a clock that was once wrong must not make
// every later backup look old.
func (s *Server) supersedeLocked() (dropped []string) {
	there := map[string]bool{}
	newest := map[string]string{} // plan → backup
	for _, w := range s.ledger.Waiting {
		if _, err := s.backup(w.Backup); err != nil || w.Backup == s.making {
			continue
		}
		there[w.Backup] = true
		for _, p := range w.Plans {
			newest[p] = w.Backup
		}
	}
	l := s.ledger.clone()
	changed := false
	for i := range l.Waiting {
		w := &l.Waiting[i]
		if !there[w.Backup] {
			continue
		}
		n := len(w.Plans)
		w.Plans = slices.DeleteFunc(w.Plans, func(p string) bool { return newest[p] != w.Backup })
		changed = changed || len(w.Plans) != n
		if len(w.Plans) == 0 {
			dropped = append(dropped, w.Backup)
		}
	}
	if !changed {
		return nil
	}
	l.Waiting = slices.DeleteFunc(l.Waiting, func(w waitingCopy) bool { return len(w.Plans) == 0 })
	for _, id := range dropped {
		if !slices.ContainsFunc(l.Waiting, func(w waitingCopy) bool { return w.Backup == id }) {
			l.Replaced = append(l.Replaced, id)
		}
	}
	s.logSave(l)
	return dropped
}

// hold pins a local backup so that sweep leaves it while it is being read.
func (s *Server) hold(id string) (release func()) {
	s.mu.Lock()
	s.inUse[id]++
	s.mu.Unlock()
	return func() {
		s.mu.Lock()
		if s.inUse[id]--; s.inUse[id] == 0 {
			delete(s.inUse, id)
		}
		s.mu.Unlock()
		s.sweep(id)
	}
}

// sweptIDs is the backups that sweep may delete: those that reached a
// destination, and those a newer one replaced. With the record lost, nothing
// shows that the others were ever sent.
func (s *Server) sweptIDs() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := slices.Clone(s.ledger.Replaced)
	for _, c := range s.ledger.Copies {
		out = append(out, c.Meta.ID)
	}
	return out
}

// sweep deletes local backups that were only here to be sent, once they have
// been or a newer one replaced them, no plan on this computer keeps them and
// nothing is waiting for them.
func (s *Server) sweep(ids ...string) {
	allowed := s.sweptIDs()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ledgerBroken {
		return
	}
	for _, id := range ids {
		if !slices.Contains(allowed, id) {
			continue
		}
		meta, err := s.backup(id)
		if err != nil || !meta.Staged || len(meta.Plans) > 0 || s.inUse[id] > 0 || s.making == id ||
			slices.ContainsFunc(s.ledger.Waiting, func(w waitingCopy) bool { return w.Backup == id }) {
			continue
		}
		if err := s.removeBackup(id); err != nil {
			log.Print(err)
			continue
		}
		if slices.Contains(s.ledger.Replaced, id) {
			l := s.ledger.clone()
			l.Replaced = slices.DeleteFunc(l.Replaced, func(o string) bool { return o == id })
			s.logSave(l)
		}
	}
}

// writeRecord replaces the record of a local backup.
func (s *Server) writeRecord(meta Meta) error {
	b, err := json.Marshal(meta)
	if err != nil {
		return err
	}
	return system.WriteFileAtomic(s.backupPath(meta.ID, ".json"), b)
}

// pruneLocal lets go of the oldest backups a plan on this computer keeps beyond
// its number. newest is the one just made, which stays whatever the clock says.
func (s *Server) pruneLocal(plan, newest string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	// Read under the lock: a plan may just have been moved to this computer.
	metas, err := s.BackupMetas()
	if err != nil {
		log.Print(err)
		return
	}
	p, found := s.planLocked(plan)
	if !found || p.Destination != localPlace || p.Keep < 1 || s.ledgerBroken {
		return
	}
	// Without the new one in place there is nothing to make room for.
	if !slices.ContainsFunc(metas, func(m Meta) bool { return m.ID == newest }) {
		return
	}
	kept := 1
	for _, m := range metas {
		// One dated in the future would otherwise count as newest for years and
		// push real ones out. It is left alone.
		if !slices.Contains(m.holders(), plan) || m.ID == newest || m.Created.After(time.Now().Add(clockSlack)) {
			continue
		}
		if kept < p.Keep {
			kept++
			continue
		}
		rest := slices.DeleteFunc(slices.Clone(m.holders()), func(id string) bool { return id == plan })
		waiting := slices.ContainsFunc(s.ledger.Waiting, func(w waitingCopy) bool { return w.Backup == m.ID })
		if len(rest) == 0 && !waiting && s.inUse[m.ID] == 0 {
			err = s.removeBackup(m.ID)
		} else {
			m.Plans, m.Staged = rest, len(rest) == 0
			m.setReason()
			err = s.writeRecord(m)
		}
		if err != nil {
			log.Print(err)
		}
	}
}

// placeOf is the destination with that marker, and this server's folder in it.
func (s *Server) placeOf(marker string) (place, string, error) {
	dests, panel, err := s.all.Destinations()
	if err != nil {
		return nil, "", err
	}
	i := slices.IndexFunc(dests, func(d Destination) bool { return d.Marker == marker })
	if i < 0 {
		return nil, "", errors.New("the destination is no longer set up")
	}
	return s.all.openPlace(dests[i]), destDir(panel, s.ID()), nil
}

// pruneAway removes a plan's oldest copies in its destination beyond the number
// to keep. It only ever deletes copies this panel recorded sending for the
// plan, and nothing at all unless it can see that the newest one is there.
func (s *Server) pruneAway(plan string, d Destination, panel, newest string) {
	p, dir := s.all.openPlace(d), destDir(panel, s.ID())
	entries, err := p.list(dir)
	if err != nil {
		log.Printf("%s: old backups were kept: %v", s.ID(), err)
		return
	}
	there := completeCopies(entries)

	s.mu.Lock()
	pl, found := s.planLocked(plan)
	if found && pl.Destination == d.ID && pl.Keep >= 1 {
		l := s.ledger.clone()
		var mine []*sentCopy
		ok := false
		var sent time.Time
		for i := range l.Copies {
			if l.Copies[i].Meta.ID == newest {
				sent = l.Copies[i].Meta.Created
			}
		}
		for i := range l.Copies {
			c := &l.Copies[i]
			if c.Place != d.Marker || c.Removing || !slices.Contains(c.Plans, plan) {
				continue
			}
			// One that is missing or cut short doesn't count as a backup kept,
			// so it can't push a good one out.
			if size, has := there[c.Meta.ID]; !has || size != c.Meta.ZipSize || c.Meta.Created.After(time.Now().Add(clockSlack)) && c.Meta.ID != newest {
				continue
			}
			if c.Meta.ID == newest {
				ok = true
				continue
			}
			mine = append(mine, c)
		}
		if ok {
			slices.SortFunc(mine, func(a, b *sentCopy) int {
				return cmp.Or(b.Meta.Created.Compare(a.Meta.Created), strings.Compare(b.Meta.ID, a.Meta.ID))
			})
			for i := pl.Keep - 1; i < len(mine); i++ {
				// A late older copy must not push out what was made since.
				if mine[i].Meta.Created.After(sent) {
					continue
				}
				mine[i].Plans = slices.DeleteFunc(mine[i].Plans, func(id string) bool { return id == plan })
				mine[i].Removing = len(mine[i].Plans) == 0
			}
			s.logSave(l)
		}
	}
	s.mu.Unlock()
	s.removeMarked(d.Marker)

	// What an interrupted upload left in this server's own folder.
	for _, e := range entries {
		id, ok := strings.CutSuffix(strings.TrimSuffix(e.name, ".part"), ".zip")
		if ok && strings.HasSuffix(e.name, ".part") && backupIDRE.MatchString(id) && !e.dir {
			if err := p.remove(dir, e.name); err != nil {
				log.Print(err)
			}
		}
	}
}

// removeMarked deletes the copies that are marked for it, in one place or, with
// "", in all of them.
func (s *Server) removeMarked(marker string) {
	s.mu.Lock()
	var gone []sentCopy
	for _, c := range s.ledger.Copies {
		if c.Removing && (marker == "" || c.Place == marker) && s.inUse[c.Meta.ID] == 0 {
			gone = append(gone, c)
		}
	}
	s.mu.Unlock()
	// A computer that doesn't answer is asked once, not once a copy.
	down := map[string]bool{}
	for _, c := range gone {
		if down[c.Place] {
			continue
		}
		p, dir, err := s.placeOf(c.Place)
		if err == nil {
			err = removeCopy(p, dir, c.Meta.ID)
		}
		if err != nil {
			log.Printf("%s: an old backup could not be deleted yet: %v", s.ID(), err)
			down[c.Place] = true
			continue
		}
		s.mu.Lock()
		l := s.ledger.clone()
		l.Copies = slices.DeleteFunc(l.Copies, func(o sentCopy) bool {
			return o.Removing && o.Place == c.Place && o.Meta.ID == c.Meta.ID
		})
		s.logSave(l)
		s.mu.Unlock()
	}
}

// removeCopy takes the record first, so a half-deleted copy is never listed.
func removeCopy(p place, dir, id string) error {
	if err := p.remove(dir, id+".json"); err != nil {
		return err
	}
	return p.remove(dir, id+".zip")
}

// retargetLocked moves what a plan is waiting to send to its new destination.
// On this computer, the waiting backup is simply kept.
func (s *Server) retargetLocked(plan, destination string) error {
	l := s.ledger.clone()
	var move []string
	for i := range l.Waiting {
		w := &l.Waiting[i]
		if j := slices.Index(w.Plans, plan); j >= 0 {
			w.Plans = slices.Delete(w.Plans, j, j+1)
			move = append(move, w.Backup)
		}
	}
	for _, id := range move {
		if destination != localPlace {
			l.Waiting = append(l.Waiting, waitingCopy{Destination: destination, Backup: id, Plans: []string{plan}})
			continue
		}
		meta, err := s.backup(id)
		if err != nil {
			continue
		}
		meta.Plans, meta.Staged = append(slices.Clone(meta.holders()), plan), false
		meta.setReason()
		if err := s.writeRecord(meta); err != nil {
			return err
		}
	}
	l.Waiting = slices.DeleteFunc(l.Waiting, func(w waitingCopy) bool { return len(w.Plans) == 0 })
	return s.saveLedgerLocked(l)
}

// releaseLocked ends a plan's hold on its backups. With remove, those in sole
// are deleted; otherwise they all stay, and nothing deletes them automatically.
func (s *Server) releaseLocked(plan string, remove bool, sole map[string]bool) error {
	if s.ledgerBroken {
		return errors.New("the record of backup copies is damaged")
	}
	metas, err := s.BackupMetas()
	if err != nil {
		return err
	}
	l := s.ledger.clone()
	waited := map[string]bool{}
	for i := range l.Waiting {
		w := &l.Waiting[i]
		if j := slices.Index(w.Plans, plan); j >= 0 {
			w.Plans = slices.Delete(w.Plans, j, j+1)
			waited[w.Backup] = len(w.Plans) == 0
		}
	}
	l.Waiting = slices.DeleteFunc(l.Waiting, func(w waitingCopy) bool { return len(w.Plans) == 0 })
	for i := range l.Copies {
		c := &l.Copies[i]
		if j := slices.Index(c.Plans, plan); j >= 0 {
			c.Plans = slices.Delete(c.Plans, j, j+1)
			c.Removing = c.Removing || (remove && len(c.Plans) == 0 && sole[c.Meta.ID])
		}
	}
	for _, m := range metas {
		held := slices.Index(m.holders(), plan)
		if held < 0 && !waited[m.ID] {
			continue
		}
		rest := slices.DeleteFunc(slices.Clone(m.holders()), func(id string) bool { return id == plan })
		if remove && sole[m.ID] && len(rest) == 0 && s.inUse[m.ID] == 0 {
			if err := s.removeBackup(m.ID); err != nil {
				return err
			}
			continue
		}
		m.Plans = rest
		toSend := slices.ContainsFunc(l.Waiting, func(w waitingCopy) bool { return w.Backup == m.ID })
		switch {
		case !remove || waited[m.ID]:
			// Kept, or never sent and now never will be: it stays here.
			m.Staged = false
		case len(rest) == 0 && toSend:
			m.Staged = true // only until another plan has sent it
		}
		m.setReason()
		if err := s.writeRecord(m); err != nil {
			return err
		}
	}
	return s.saveLedgerLocked(l)
}

// retryAfter is how long to wait after a copy failed this many times.
func retryAfter(tries int) time.Duration {
	switch tries {
	case 1:
		return 5 * time.Minute
	case 2:
		return 15 * time.Minute
	}
	return time.Hour
}

// runSchedules starts whatever backups and uploads are due.
func (m *Backups) runSchedules(now time.Time) {
	for _, s := range m.All() {
		m.Of(s).runSchedule(now)
	}
	m.kickUploads(now)
}

// RemoveParts removes what is left of backups that were being written when the
// panel stopped. It must be done before anything can begin a new one.
func (s *Server) RemoveParts() {
	parts, _ := filepath.Glob(filepath.Join(s.backupDir(), "*.part"))
	for _, p := range parts {
		os.Remove(p)
	}
}

// Start sends what was waiting when the panel stopped, clears away what
// has been sent since, and follows the plans from now on.
func (m *Backups) Start() {
	for _, s := range m.All() {
		m.Of(s).loadBackups()
		m.Of(s).sweep(m.Of(s).sweptIDs()...)
	}
	m.kickUploads(time.Now())
	go func() {
		for range time.Tick(time.Minute) {
			m.runSchedules(time.Now())
		}
	}()
}

// Finish waits for copies being sent, which end with the panel. One
// stuck on a dead disk is left behind.
func (m *Backups) Finish(deadline time.Time) {
	sent := make(chan struct{})
	go func() {
		m.sendMu.Lock() // none starts after this
		m.sendMu.Unlock()
		m.senders.Wait()
		close(sent)
	}()
	select {
	case <-sent:
	case <-time.After(time.Until(deadline)):
	}
}

// kickUploads starts sending what is due, one at a time per destination and
// apart from the servers' jobs, so a slow destination never holds one up.
func (m *Backups) kickUploads(now time.Time) {
	m.sendMu.Lock()
	defer m.sendMu.Unlock()
	if m.Ctx.Err() != nil {
		return
	}
	for _, s := range m.All() {
		m.Of(s).loadBackups()
		m.Of(s).mu.Lock()
		dropped := m.Of(s).supersedeLocked()
		m.Of(s).mu.Unlock()
		m.Of(s).sweep(dropped...)
		m.Of(s).mu.Lock()
		var wanted []string
		for _, w := range m.Of(s).ledger.Waiting {
			if !w.next.After(now) && w.Backup != m.Of(s).making {
				wanted = append(wanted, w.Destination)
			}
		}
		m.Of(s).mu.Unlock()
		for _, dest := range wanted {
			if m.sending[dest] {
				continue
			}
			m.sending[dest] = true
			m.senders.Add(1)
			go m.send(dest, now)
		}
	}
}

// send sends everything that is due for one destination.
func (m *Backups) send(dest string, now time.Time) {
	defer m.senders.Done()
	for {
		// Under sendMu, so that one queued meanwhile is not left behind.
		m.sendMu.Lock()
		var server *server.Server
		var next waitingCopy
		for _, s := range m.All() {
			m.Of(s).mu.Lock()
			i := slices.IndexFunc(m.Of(s).ledger.Waiting, func(w waitingCopy) bool {
				return w.Destination == dest && !w.next.After(now) && w.Backup != m.Of(s).making
			})
			if i >= 0 {
				server, next = s, m.Of(s).ledger.Waiting[i]
				next.Plans = slices.Clone(next.Plans)
				for _, id := range next.Plans {
					m.Of(s).sendingPlans[id]++
				}
			}
			m.Of(s).mu.Unlock()
			if server != nil {
				break
			}
		}
		if server == nil || m.Ctx.Err() != nil {
			delete(m.sending, dest)
			m.sendMu.Unlock()
			return
		}
		m.sendMu.Unlock()
		m.Of(server).sendOne(next)
		m.Of(server).mu.Lock()
		for _, id := range next.Plans {
			m.Of(server).sendingPlans[id]--
		}
		m.Of(server).mu.Unlock()
		m.Hub.Notify()
	}
}

// errStopped is a test standing in for the panel being stopped.
var errStopped = errors.New("stopped here")

func (m *Backups) step(point string) error {
	if m.uploadHook != nil {
		return m.uploadHook(point)
	}
	return nil
}

// postponeLocked counts a failed try of a waiting copy.
func (s *Server) postponeLocked(w waitingCopy) {
	for i := range s.ledger.Waiting {
		if o := &s.ledger.Waiting[i]; o.Backup == w.Backup && o.Destination == w.Destination {
			o.tries++
			o.next = time.Now().Add(retryAfter(o.tries))
		}
	}
}

// sendOne sends one waiting backup, records it, and only then removes old ones.
func (s *Server) sendOne(w waitingCopy) {
	release := s.hold(w.Backup)
	defer release()
	d, panel, meta, err := s.upload(w)
	same := func(o waitingCopy) bool { return o.Backup == w.Backup && o.Destination == w.Destination }
	switch {
	case errors.Is(err, errStopped) || s.all.Ctx.Err() != nil:
		// Left as it is, to be sent when the panel next runs.
		s.mu.Lock()
		for i := range s.ledger.Waiting {
			if same(s.ledger.Waiting[i]) {
				s.ledger.Waiting[i].next = time.Now().Add(time.Hour)
			}
		}
		s.mu.Unlock()
		return
	case errors.Is(err, errNothingToSend):
		s.mu.Lock()
		s.postponeLocked(w) // in case the record can't be saved
		l := s.ledger.clone()
		l.Waiting = slices.DeleteFunc(l.Waiting, same)
		s.logSave(l)
		s.mu.Unlock()
		return
	case err != nil:
		log.Printf("%s: a backup could not be copied: %v", s.ID(), err)
		s.mu.Lock()
		s.postponeLocked(w)
		s.noteLocked(w.Plans, plainError(err), time.Time{})
		s.mu.Unlock()
		return
	}

	s.mu.Lock()
	var plans []string
	for _, id := range w.Plans {
		if p, found := s.planLocked(id); found && p.Destination == d.ID {
			plans = append(plans, id)
		}
	}
	l := s.ledger.clone()
	i := slices.IndexFunc(l.Copies, func(c sentCopy) bool { return c.Place == d.Marker && c.Meta.ID == meta.ID })
	if i < 0 {
		l.Copies = append(l.Copies, sentCopy{Place: d.Marker, Meta: meta})
		i = len(l.Copies) - 1
	}
	c := &l.Copies[i]
	c.Removing = false
	for _, id := range plans {
		if !slices.Contains(c.Plans, id) {
			c.Plans = append(c.Plans, id)
		}
	}
	for j := range l.Waiting {
		if same(l.Waiting[j]) {
			l.Waiting[j].Plans = slices.DeleteFunc(l.Waiting[j].Plans, func(id string) bool { return slices.Contains(w.Plans, id) })
		}
	}
	l.Waiting = slices.DeleteFunc(l.Waiting, func(o waitingCopy) bool { return len(o.Plans) == 0 })
	err = s.saveLedgerLocked(l)
	if err == nil {
		s.noteLocked(plans, "", meta.Created)
	} else {
		// Sent, but not noted: a failed try, or it would be sent again at once.
		s.postponeLocked(w)
		s.noteLocked(plans, "the copy was sent but can't be recorded: "+plainError(err), time.Time{})
	}
	s.mu.Unlock()
	if err != nil {
		log.Printf("%s: %v", s.ID(), err)
		return
	}
	if s.all.step("recorded") != nil {
		return
	}
	for _, id := range plans {
		s.pruneAway(id, d, panel, meta.ID)
	}
}

var errNothingToSend = errors.New("nothing to send")

// upload writes the backup to its destination: the zip, checked, and then the
// record that says it is complete.
func (s *Server) upload(w waitingCopy) (d Destination, panel string, meta Meta, err error) {
	s.mu.Lock()
	meta, err = s.backup(w.Backup)
	s.mu.Unlock()
	if err != nil {
		if e, ok := errors.AsType[apierr.Error](err); ok && e.Status == 404 {
			err = errNothingToSend
		}
		return
	}
	if d, panel, err = s.all.destination(w.Destination); err != nil {
		return
	}
	p, dir := s.all.openPlace(d), destDir(panel, s.ID())
	if err = p.test(); err != nil {
		return
	}
	if free, ok := p.free(); ok && free-server.RestoreMargin < meta.ZipSize {
		err = fmt.Errorf("the destination is full: one more backup needs %d MB and %d MB are free",
			megabytes(meta.ZipSize+server.RestoreMargin), free>>20)
		return
	}
	in, err := os.Open(s.backupPath(meta.ID, ".zip"))
	if err != nil {
		return
	}
	defer in.Close()
	if err = s.all.step("before-zip"); err != nil {
		return
	}
	if err = p.put(s.all.Ctx, dir, meta.ID+".zip", in, meta.ZipSize, meta.SHA256); err != nil {
		return
	}
	if err = s.all.step("zip-sent"); err != nil {
		return
	}
	record, err := json.Marshal(sentRecord{meta, s.Config().Name})
	if err != nil {
		return
	}
	sum := sha256.Sum256(record)
	if err = p.put(s.all.Ctx, dir, meta.ID+".json", bytes.NewReader(record), int64(len(record)), hex.EncodeToString(sum[:])); err != nil {
		return
	}
	err = s.all.step("record-sent")
	return
}
