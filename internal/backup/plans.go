package backup

// Backup plans: how often each server is backed up, to where, and how many
// backups are kept.

import (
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

const (
	plansFile = "backup-plans.json" // beside panel.json
	// legacyPlan is the one a schedule from before there were plans became, and
	// the one backup-schedule still changes.
	legacyPlan     = "scheduled"
	legacyPlanName = "Scheduled backups"
	maxPlans       = 10
	reasonPlan     = "plan" // a plan's backup that an older version must not delete
)

// BackupPlan is one backup plan.
type BackupPlan struct {
	ID          string    `json:"id"`
	Name        string    `json:"name"`
	Destination string    `json:"destination"` // localPlace or a destination's id
	EveryHours  int       `json:"everyHours"`
	Keep        int       `json:"keep"`
	Enabled     bool      `json:"enabled"`
	Created     time.Time `json:"created"`
	// How it is going.
	LastGood time.Time `json:"lastGood,omitzero"`
	Problem  string    `json:"problem,omitempty"`
	Since    time.Time `json:"since,omitzero"`
}

type planFile struct {
	// What was last written to panel.json. Something else there means an older
	// version of CraftWarden changed the schedule.
	Mirrored Schedule     `json:"mirrored"`
	Plans    []BackupPlan `json:"plans"`
}

func (s *Server) plansPath() string { return filepath.Join(s.Dir, plansFile) }

// loadBackups reads the server's plans and record of copies, once. It must be
// called with the server not held and backups.mu free.
func (s *Server) loadBackups() {
	s.mu.Lock()
	loaded := s.loaded
	s.mu.Unlock()
	if loaded {
		return
	}
	_ = s.Hold(func(h server.Held) error {
		s.loadBackupsHeld(h)
		return nil
	})
}

// loadBackupsHeld is loadBackups with the server held.
func (s *Server) loadBackupsHeld(h server.Held) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.loaded {
		return
	}
	s.loaded = true
	s.lastTry, s.inUse, s.sendingPlans = map[string]time.Time{}, map[string]int{}, map[string]int{}
	s.loadLedgerLocked()

	cfg := h.Look().Config
	mirror := Schedule{cfg.BackupEveryHours, cfg.BackupKeep}
	var file planFile
	b, err := os.ReadFile(s.plansPath())
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err == nil:
		if err = json.Unmarshal(b, &file); err == nil {
			break
		}
		fallthrough
	default:
		// Nothing runs or is deleted for plans that can't be read.
		log.Printf("%s: the backup plans can't be read: %v", s.ID(), err)
		s.plansErr = apierr.New(500, "the backup plans are damaged; see "+plansFile+" in the server's folder")
		return
	}
	s.plans = file
	if errors.Is(err, fs.ErrNotExist) && mirror.EveryHours <= 0 {
		s.plans.Mirrored = mirror
		return // a server without a schedule gets no plan
	}
	if err == nil && mirror == file.Mirrored {
		return
	}
	s.plans.follow(mirror)
	if err := s.savePlansLocked(s.plans); err != nil {
		log.Printf("%s: %v", s.ID(), err)
	}
}

// follow makes the legacy plan match a schedule set the old way.
func (f *planFile) follow(sc Schedule) {
	f.Mirrored = sc
	i := slices.IndexFunc(f.Plans, func(p BackupPlan) bool { return p.ID == legacyPlan })
	if i < 0 {
		if sc.EveryHours <= 0 {
			return
		}
		f.Plans = append(f.Plans, BackupPlan{ID: legacyPlan, Name: legacyPlanName, Destination: localPlace,
			Created: time.Now().UTC()})
		i = len(f.Plans) - 1
	}
	p := &f.Plans[i]
	p.Enabled = sc.EveryHours > 0
	if sc.EveryHours > 0 {
		p.EveryHours = sc.EveryHours
	}
	if sc.Keep > 0 {
		p.Keep = sc.Keep
	}
}

// mirror is what panel.json should say about the legacy plan.
func (f planFile) mirror(before Schedule) Schedule {
	i := slices.IndexFunc(f.Plans, func(p BackupPlan) bool { return p.ID == legacyPlan })
	switch {
	case i < 0:
		return Schedule{0, before.Keep}
	case !f.Plans[i].Enabled:
		return Schedule{0, f.Plans[i].Keep}
	}
	return Schedule{f.Plans[i].EveryHours, f.Plans[i].Keep}
}

func (s *Server) savePlansLocked(file planFile) error {
	b, err := json.MarshalIndent(file, "", "  ")
	if err != nil {
		return err
	}
	if err := system.WriteFileAtomic(s.plansPath(), b); err != nil {
		return err
	}
	s.plans = file
	return nil
}

func (s *Server) planLocked(id string) (BackupPlan, bool) {
	i := slices.IndexFunc(s.plans.Plans, func(p BackupPlan) bool { return p.ID == id })
	if i < 0 {
		return BackupPlan{}, false
	}
	return s.plans.Plans[i], true
}

// noteLocked records how a plan's last attempt went; an empty problem is a
// success, with the backup that was made.
func (s *Server) noteLocked(ids []string, problem string, made time.Time) {
	if s.plansErr != nil {
		return
	}
	file := s.plans
	file.Plans = slices.Clone(file.Plans)
	changed := false
	for i := range file.Plans {
		p := &file.Plans[i]
		if !slices.Contains(ids, p.ID) {
			continue
		}
		changed = true
		if problem != "" {
			if p.Problem == "" {
				p.Since = time.Now().UTC()
			}
			p.Problem = problem
		} else {
			p.Problem, p.Since = "", time.Time{}
			if made.After(p.LastGood) {
				p.LastGood = made
			}
		}
	}
	if changed {
		if err := s.savePlansLocked(file); err != nil {
			log.Printf("%s: %v", s.ID(), err)
		}
	}
}

// planUsing names a plan that sends to the destination, or "".
func (s *Server) planUsing(destination string) string {
	s.loadBackups()
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, p := range s.plans.Plans {
		if p.Destination == destination {
			return p.Name
		}
	}
	return ""
}

// BackupWarning is what the server list says about backups that keep failing:
// after a day without a good one, or two missed runs if that is longer.
func (s *Server) BackupWarning(now time.Time) string {
	s.loadBackups()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.plansErr != nil {
		return s.plansErr.Error()
	}
	for _, p := range s.plans.Plans {
		waiting := slices.ContainsFunc(s.ledger.Waiting, func(w waitingCopy) bool { return slices.Contains(w.Plans, p.ID) })
		if !p.Enabled || (p.Problem == "" && !waiting) {
			continue
		}
		since := p.LastGood
		if since.IsZero() {
			since = p.Created
		}
		if now.Sub(since) > max(24*time.Hour, 2*time.Duration(p.EveryHours)*time.Hour) {
			why := p.Problem
			if why == "" {
				why = "the copy has not arrived"
			}
			return fmt.Sprintf("No good backup from the plan %s since %s: %s", p.Name, since.UTC().Format("2 Jan 15:04 UTC"), why)
		}
	}
	return ""
}

// PlanView is a plan as the API shows it.
type PlanView struct {
	ID              string     `json:"id"`
	Name            string     `json:"name"`
	Destination     string     `json:"destination"`
	DestinationName string     `json:"destinationName"`
	EveryHours      int        `json:"everyHours"`
	Keep            int        `json:"keep"`
	Enabled         bool       `json:"enabled"`
	LastGood        *time.Time `json:"lastGood"`
	Next            *time.Time `json:"next"`
	Problem         string     `json:"problem"`
	Since           *time.Time `json:"since"`
	Waiting         bool       `json:"waiting"` // a copy is still to be sent
	Backups         int        `json:"backups"` // how many go if they are deleted with the plan
}

func optionalTime(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}

// Plans lists the server's backup plans.
func (s *Server) Plans() ([]PlanView, error) {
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
	if s.plansErr != nil {
		return nil, s.plansErr
	}
	out := []PlanView{}
	for _, p := range s.plans.Plans {
		v := PlanView{ID: p.ID, Name: p.Name, Destination: p.Destination, DestinationName: "This computer",
			EveryHours: p.EveryHours, Keep: p.Keep, Enabled: p.Enabled, Problem: p.Problem, Since: optionalTime(p.Since)}
		marker := localPlace
		if p.Destination != localPlace {
			v.DestinationName = "A missing destination"
			if i := slices.IndexFunc(dests, func(d Destination) bool { return d.ID == p.Destination }); i >= 0 {
				v.DestinationName, marker = dests[i].Name, dests[i].Marker
			}
		}
		last := p.LastGood
		ref, found := s.referenceLocked(p, marker, metas, time.Now())
		if last.IsZero() && p.Destination == localPlace && found {
			last = ref.Created
		}
		v.LastGood = optionalTime(last)
		if p.Enabled {
			next := time.Now().UTC()
			if found {
				next = ref.Created.Add(time.Duration(p.EveryHours) * time.Hour)
			}
			v.Next = &next
		}
		v.Waiting = slices.ContainsFunc(s.ledger.Waiting, func(w waitingCopy) bool { return slices.Contains(w.Plans, p.ID) })
		v.Backups = len(s.soleLocked(p.ID, metas))
		out = append(out, v)
	}
	return out, nil
}

// referenceLocked is the newest backup the plan has: the one that says when the
// next is due, and whether anything has changed since. marker names the plan's
// destination.
func (s *Server) referenceLocked(p BackupPlan, marker string, metas []Meta, now time.Time) (Meta, bool) {
	var best Meta
	found := false
	consider := func(m Meta) {
		// One dated in the future was made while the clock was wrong. It says
		// nothing about when the last one was.
		if !m.Created.After(now.Add(clockSlack)) && (!found || m.Created.After(best.Created)) {
			best, found = m, true
		}
	}
	for _, m := range metas {
		if p.Destination == localPlace && slices.Contains(m.holders(), p.ID) {
			consider(m)
		}
		if slices.ContainsFunc(s.ledger.Waiting, func(w waitingCopy) bool {
			return w.Backup == m.ID && slices.Contains(w.Plans, p.ID)
		}) {
			consider(m)
		}
	}
	for _, c := range s.ledger.Copies {
		if c.Place == marker && !c.Removing && slices.Contains(c.Plans, p.ID) {
			consider(c.Meta)
		}
	}
	return best, found
}

// soleLocked is the backups that only this plan keeps.
func (s *Server) soleLocked(plan string, metas []Meta) map[string]bool {
	out := map[string]bool{}
	only := []string{plan}
	for _, m := range metas {
		// Not one that another plan has still to send from here.
		others := slices.ContainsFunc(s.ledger.Waiting, func(w waitingCopy) bool {
			return w.Backup == m.ID && !slices.Equal(w.Plans, only)
		})
		if slices.Equal(m.holders(), only) && !others {
			out[m.ID] = true
		}
	}
	for _, c := range s.ledger.Copies {
		if slices.Equal(c.Plans, only) {
			out[c.Meta.ID] = true
		}
	}
	for _, w := range s.ledger.Waiting {
		if slices.Equal(w.Plans, only) {
			if i := slices.IndexFunc(metas, func(m Meta) bool { return m.ID == w.Backup }); i >= 0 && len(metas[i].holders()) == 0 {
				out[w.Backup] = true
			}
		}
	}
	return out
}

// PlanInput is what a plan is made or changed with.
type PlanInput struct {
	Name        string `json:"name"`
	Destination string `json:"destination"`
	EveryHours  int    `json:"everyHours"`
	Keep        int    `json:"keep"`
	Enabled     *bool  `json:"enabled"` // on unless said otherwise
}

func (s *Server) checkPlan(in *PlanInput) error {
	name, err := server.CleanName(in.Name)
	if err != nil {
		return err
	}
	in.Name = name
	if in.EveryHours < 1 || in.EveryHours > maxEveryHour {
		return apierr.Invalid(fmt.Sprintf("back up every 1 to %d hours", maxEveryHour))
	}
	if in.Keep < 1 || in.Keep > maxKeep {
		return apierr.Invalid(fmt.Sprintf("keep 1 to %d backups", maxKeep))
	}
	if in.Destination != localPlace {
		if _, _, err := s.all.destination(in.Destination); err != nil {
			return err
		}
	}
	return nil
}

// changePlans applies a change to the plans and writes the legacy schedule to
// panel.json. Plan changes are refused while a restore or update is under way,
// as both write panel.json.
func (s *Server) changePlans(change func(file *planFile, cfg *server.Config) error) error {
	s.finishing.Lock()
	defer s.finishing.Unlock()
	return s.Hold(func(h server.Held) error {
		if err := h.Look().Keeps(); err != nil {
			return err
		}
		s.loadBackupsHeld(h)
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.plansErr != nil {
			return s.plansErr
		}
		file := s.plans
		file.Plans = slices.Clone(file.Plans)
		old := h.Look().Config
		err := h.Change(func(cfg *server.Config) error {
			if err := change(&file, cfg); err != nil {
				return err
			}
			file.Mirrored = file.mirror(Schedule{cfg.BackupEveryHours, cfg.BackupKeep})
			cfg.BackupEveryHours, cfg.BackupKeep = file.Mirrored.EveryHours, file.Mirrored.Keep
			return nil
		})
		if err != nil {
			return err
		}
		if err := s.savePlansLocked(file); err != nil {
			return errors.Join(err, h.PutBack(old))
		}
		return nil
	})
}

// AddPlan makes a new plan.
func (s *Server) AddPlan(in PlanInput) (string, error) {
	s.all.planEdit.Lock()
	defer s.all.planEdit.Unlock()
	if err := s.checkPlan(&in); err != nil {
		return "", err
	}
	id := system.RandomHex(6)
	return id, s.changePlans(func(file *planFile, _ *server.Config) error {
		if len(file.Plans) >= maxPlans {
			return apierr.Conflict(fmt.Sprintf("a server can have up to %d backup plans", maxPlans))
		}
		file.Plans = append(file.Plans, BackupPlan{ID: id, Name: in.Name, Destination: in.Destination,
			EveryHours: in.EveryHours, Keep: in.Keep, Enabled: in.Enabled == nil || *in.Enabled, Created: time.Now().UTC()})
		return nil
	})
}

// ChangePlan replaces a plan's settings. It deletes nothing itself.
func (s *Server) ChangePlan(id string, in PlanInput) error {
	s.all.planEdit.Lock()
	defer s.all.planEdit.Unlock()
	if err := s.checkPlan(&in); err != nil {
		return err
	}
	s.loadBackups()
	return s.changePlans(func(file *planFile, _ *server.Config) error {
		i := slices.IndexFunc(file.Plans, func(p BackupPlan) bool { return p.ID == id })
		if i < 0 {
			return apierr.New(404, "backup plan not found")
		}
		p := &file.Plans[i]
		if p.Destination != in.Destination {
			if err := s.retargetLocked(id, in.Destination); err != nil {
				return err
			}
			p.Problem, p.Since, p.LastGood = "", time.Time{}, time.Time{}
		}
		p.Name, p.Destination, p.EveryHours, p.Keep = in.Name, in.Destination, in.EveryHours, in.Keep
		p.Enabled = in.Enabled == nil || *in.Enabled
		delete(s.lastTry, id)
		return nil
	})
}

// DeletePlan removes a plan. Its backups stay unless withBackups, and then only
// those that no other plan keeps go.
func (s *Server) DeletePlan(id string, withBackups bool) error {
	s.loadBackups()
	// Destinations are spoken to without planEdit: one that is slow to answer
	// must not stop every server's plans from changing.
	if withBackups {
		if err := s.reachable(id); err != nil {
			return err
		}
	}
	if err := s.dropPlan(id, withBackups); err != nil {
		return err
	}
	if withBackups {
		s.removeMarked("")
	}
	return nil
}

// reachable sees that every place a plan's own copies are in is there, as they
// all have to be before anything goes from any of them.
func (s *Server) reachable(id string) error {
	s.mu.Lock()
	var places []string
	for _, c := range s.ledger.Copies {
		if slices.Equal(c.Plans, []string{id}) && !slices.Contains(places, c.Place) {
			places = append(places, c.Place)
		}
	}
	busy := s.sendingPlans[id] > 0
	s.mu.Unlock()
	if busy {
		return nil // dropPlan refuses
	}
	for _, place := range places {
		p, dir, err := s.placeOf(place)
		if err == nil {
			_, err = p.list(dir)
		}
		if err != nil {
			return apierr.Conflict("nothing was deleted, because a destination can't be reached: " + plainError(err))
		}
	}
	return nil
}

// dropPlan forgets a plan and marks what goes with it.
func (s *Server) dropPlan(id string, withBackups bool) error {
	s.all.planEdit.Lock()
	defer s.all.planEdit.Unlock()
	// One dated in the future or otherwise odd still belongs to the plan.
	metas, err := s.BackupMetas()
	if err != nil {
		return err
	}
	s.mu.Lock()
	_, found := s.planLocked(id)
	sole := s.soleLocked(id, metas)
	busy := s.sendingPlans[id] > 0
	s.mu.Unlock()
	if !found {
		return apierr.New(404, "backup plan not found")
	}
	if withBackups && busy {
		return apierr.Conflict("a backup of this plan is being sent; try again when that is done")
	}
	// The plan's hold on its backups goes first: a plan with fewer backups is
	// harmless, backups of a plan that is gone could be taken up by a new one.
	err = s.changePlans(func(file *planFile, _ *server.Config) error {
		if err := s.releaseLocked(id, withBackups, sole); err != nil {
			return err
		}
		file.Plans = slices.DeleteFunc(file.Plans, func(p BackupPlan) bool { return p.ID == id })
		delete(s.lastTry, id)
		return nil
	})
	if err != nil {
		return err
	}
	return nil
}

// Schedule is the old form of the legacy plan.
func (s *Server) Schedule() Schedule {
	s.loadBackups()
	cfg := s.Config()
	return Schedule{cfg.BackupEveryHours, cfg.BackupKeep}
}

// SetSchedule changes the legacy plan, making it if need be.
func (s *Server) SetSchedule(sc Schedule) error {
	if sc.EveryHours < 0 || sc.EveryHours > maxEveryHour {
		return apierr.Invalid(fmt.Sprintf("back up every 1 to %d hours, or 0 for never", maxEveryHour))
	}
	if sc.Keep < 0 || sc.Keep > maxKeep || (sc.EveryHours > 0 && sc.Keep == 0) {
		return apierr.Invalid(fmt.Sprintf("keep 1 to %d scheduled backups", maxKeep))
	}
	s.all.planEdit.Lock()
	defer s.all.planEdit.Unlock()
	return s.changePlans(func(file *planFile, cfg *server.Config) error {
		if !slices.ContainsFunc(file.Plans, func(p BackupPlan) bool { return p.ID == legacyPlan }) &&
			sc.EveryHours > 0 && len(file.Plans) >= maxPlans {
			return apierr.Conflict(fmt.Sprintf("a server can have up to %d backup plans", maxPlans))
		}
		file.follow(sc)
		// follow keeps the number when it is 0; the old API stored it.
		if i := slices.IndexFunc(file.Plans, func(p BackupPlan) bool { return p.ID == legacyPlan }); i < 0 {
			cfg.BackupKeep = sc.Keep
		}
		delete(s.lastTry, legacyPlan)
		return nil
	})
}

// clockSlack is how far ahead a backup's time can be and still be believed.
const clockSlack = time.Minute

// scheduleRetry is how long a scheduled backup that did not happen waits.
const scheduleRetry = time.Hour

// runSchedule starts one backup for all the plans that are due.
func (s *Server) runSchedule(now time.Time) {
	s.loadBackups()
	at := s.Look()
	state := at.State
	if at.Job != nil || at.Moving || (state != server.StateRunning && state != server.StateStopped && state != server.StateCrashed) {
		return
	}
	dests, _, err := s.all.Destinations()
	if err != nil {
		log.Print(err)
		return
	}
	metas, err := s.BackupMetas()
	if err != nil {
		log.Print(err)
		return
	}
	type candidate struct {
		id    string
		last  Meta
		found bool
	}
	var ready []candidate
	s.mu.Lock()
	for _, p := range s.plans.Plans {
		every := time.Duration(p.EveryHours) * time.Hour
		// A time still to come means the clock was wrong once; don't wait for it.
		tried := now.Sub(s.lastTry[p.ID])
		if !p.Enabled || every <= 0 || (tried >= 0 && tried < scheduleRetry) || s.plansErr != nil {
			continue
		}
		marker := localPlace
		if i := slices.IndexFunc(dests, func(d Destination) bool { return d.ID == p.Destination }); i >= 0 {
			marker = dests[i].Marker
		}
		last, found := s.referenceLocked(p, marker, metas, now)
		if found && now.Sub(last.Created) < every {
			continue
		}
		ready = append(ready, candidate{p.ID, last, found})
	}
	s.mu.Unlock()
	var due []string
	for _, c := range ready {
		// A stopped server that nobody touched would fill the list with copies of
		// itself, pushing out the backups from when it was in use.
		if c.found && state != server.StateRunning && !s.changedSince(c.last) {
			s.mu.Lock()
			s.lastTry[c.id] = now
			s.mu.Unlock()
			continue
		}
		due = append(due, c.id)
	}
	if len(due) == 0 {
		return
	}
	s.mu.Lock()
	for _, id := range due {
		s.lastTry[id] = now
	}
	s.mu.Unlock()
	if err := s.startPlanBackup(due); err != nil {
		log.Printf("scheduled backup of %s: %v", filepath.Base(s.Dir), err)
	} else {
		s.all.Note(s.ID(), "scheduled backup", "")
	}
}

// RunPlan backs up for one plan now.
func (s *Server) RunPlan(id string) error {
	s.loadBackups()
	s.mu.Lock()
	_, found := s.planLocked(id)
	err := s.plansErr
	s.mu.Unlock()
	if err != nil {
		return err
	}
	if !found {
		return apierr.New(404, "backup plan not found")
	}
	return s.startPlanBackup([]string{id})
}

// startPlanBackup makes one backup for the plans, as the server's job.
func (s *Server) startPlanBackup(plans []string) error {
	return s.startBackupJob(func(report func(string, int)) error {
		var local []string
		away := map[string][]string{} // destination → its plans
		finished := func() {}
		meta, err := s.MakeBackup(reasonSchedule, report, func(meta *Meta) error {
			s.finishing.Lock()
			finished = s.finishing.Unlock
			s.mu.Lock()
			defer s.mu.Unlock()
			// The plans as they are now: the copy may have taken a while.
			for _, id := range plans {
				switch p, found := s.planLocked(id); {
				case !found:
				case p.Destination == localPlace:
					local = append(local, id)
				default:
					away[p.Destination] = append(away[p.Destination], id)
				}
			}
			meta.Plans, meta.Staged = local, len(local) == 0 && len(away) > 0
			meta.setReason()
			if len(away) == 0 {
				return nil
			}
			// Noted before the backup exists, so that no stop can leave one
			// that is never sent nor cleared away.
			ledger := s.ledger.clone()
			for dest, ids := range away {
				ledger.Waiting = append(ledger.Waiting, waitingCopy{Destination: dest, Backup: meta.ID, Plans: ids})
			}
			s.making = meta.ID
			return s.saveLedgerLocked(ledger)
		})
		s.mu.Lock()
		s.making = ""
		finished()
		if err != nil {
			s.noteLocked(plans, strings.ReplaceAll(plainError(err), s.all.DataDir, "data"), time.Time{})
			s.mu.Unlock()
			return s.JobError("the backup failed", err)
		}
		s.noteLocked(local, "", meta.Created)
		superseded := s.supersedeLocked()
		s.mu.Unlock()
		for _, id := range local {
			s.pruneLocal(id, meta.ID)
		}
		s.sweep(superseded...)
		s.all.kickUploads(time.Now())
		return nil
	})
}
