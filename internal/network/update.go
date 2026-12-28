package network

// Updating the Minecraft version of a whole network. All its worlds move
// together or not at all, and players are let in only when every one works.
// Each world is updated by the same code as a server on its own.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"slices"
	"time"

	"craftwarden/internal/apierr"
	"craftwarden/internal/auth"
	"craftwarden/internal/backup"
	"craftwarden/internal/extension"
	"craftwarden/internal/server"
	"craftwarden/internal/system"
	"craftwarden/internal/update"
)

const networkUpdateRecord = "update.json" // in the network's folder

func (m *Networks) checkWorlds(ctx context.Context, worlds []*server.Server, version string) []extension.WorldCheck {
	out := []extension.WorldCheck{}
	for _, s := range worlds {
		w := extension.WorldCheck{Server: s.ID(), Name: s.Config().Name, Items: []update.UpdateItem{}, Warnings: []string{}}
		check, err := m.updates.Of(s).CheckWithNetwork(ctx, version)
		if err != nil {
			w.Error = err.Error()
		} else {
			w.CheckID, w.Items, w.Warnings = check.CheckID, check.Items, check.Warnings
		}
		out = append(out, w)
	}
	return out
}

// CheckNetworkUpdate looks at one version, or, without one, for the newest that
// every world's mods are ready for.
func (m *Networks) CheckNetworkUpdate(ctx context.Context, network, version string) (extension.NetworkCheck, error) {
	worlds := m.members(network)
	if len(worlds) < 2 {
		return extension.NetworkCheck{}, apierr.Conflict("this network has one world; update the server itself")
	}
	if err := sameVersion(worlds); err != nil {
		return extension.NetworkCheck{}, err
	}
	out := extension.NetworkCheck{Version: version, Current: worlds[0].Config().Version, Holding: []string{}}
	if version != "" {
		if version == out.Current {
			return out, apierr.Conflict("the worlds already have Minecraft " + version + "; update their mods one world at a time")
		}
		out.Worlds = m.checkWorlds(ctx, worlds, version)
		return out, nil
	}
	options, err := m.updates.Of(worlds[0]).OptionsWithNetwork(ctx)
	if err != nil {
		return out, err
	}
	if len(options.Minecraft) == 0 {
		return out, apierr.Conflict("there is no newer Minecraft version")
	}
	var newest []extension.WorldCheck
	for i, candidate := range options.Minecraft[:min(len(options.Minecraft), 5)] {
		checks := m.checkWorlds(ctx, worlds, candidate)
		waiting := slices.DeleteFunc(slices.Clone(checks), extension.WorldCheck.Ready)
		if len(waiting) == 0 {
			out.Version, out.Worlds = candidate, checks
			return out, nil
		}
		if i == 0 {
			newest = checks
			for _, w := range waiting {
				why := w.Error
				for _, item := range w.Items {
					if item.Status == "missing" && !item.Unknown {
						why = item.Name + " has no version for it yet"
						break
					}
				}
				out.Holding = append(out.Holding, fmt.Sprintf("Minecraft %s is waiting for %s: %s", candidate, w.Name, why))
			}
		}
	}
	// Nothing fits, so show what the newest would take.
	out.Version, out.Worlds = options.Minecraft[0], newest
	return out, nil
}

type networkUpdateState struct {
	Target  string            `json:"target"`
	From    map[string]string `json:"from"`    // each world's version before
	Backups map[string]string `json:"backups"` // and its backup from then
}

func (m *Networks) updateRecordPath(network string) string {
	return filepath.Join(m.netDir(network), networkUpdateRecord)
}

// waitJob waits for a server's job to end.
func (m *Networks) waitJob(s *server.Server) error {
	for {
		if s.Look().Job == nil {
			return nil
		}
		select {
		case <-m.Ctx.Done():
			return errJobStopped
		case <-time.After(100 * time.Millisecond):
		}
	}
}

func (m *Networks) updatingNetwork(network string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	j := m.jobs[network]
	return j != nil && j.kind == "update"
}

// MayStart refuses a world of a network that is being updated, which starts and
// stops its worlds itself.
func (m *Networks) MayStart(s *server.Server) error {
	if m.updatingNetwork(m.Hooks.NetworkOf(s.ID())) {
		return apierr.Conflict("the network is being updated; the world can be started when that is done")
	}
	return nil
}

// UpdateNetwork moves every world to a version.
func (m *Networks) UpdateNetwork(network, version string, choices []extension.WorldChoice, may ...func() error) error {
	worlds := m.members(network)
	if len(worlds) < 2 {
		return apierr.Conflict("this network has one world; update the server itself")
	}
	if err := sameVersion(worlds); err != nil {
		return err
	}
	if version == worlds[0].Config().Version {
		return apierr.Conflict("the worlds already have Minecraft " + version)
	}
	for _, s := range worlds {
		at := s.Look()
		eula, job, state, name := at.EULA, at.Job, at.State, at.Name
		switch {
		case !eula:
			return apierr.Conflict("accept the Minecraft EULA for " + name + " first; an update starts each world to see that it works")
		case job != nil:
			return apierr.Conflict(name + " is busy (" + job.Step + ")")
		case state != server.StateRunning && state != server.StateStopped && state != server.StateCrashed:
			return apierr.Conflict(name + " can't be updated while it is " + state)
		}
	}
	if err := auth.StillMay(may); err != nil {
		return err
	}
	return m.startNetJob(network, "update", func(j *netJob, step func(string)) error {
		return m.updateWorlds(network, version, choices, j, step)
	})
}

func (m *Networks) updateWorlds(network, version string, choices []extension.WorldChoice, j *netJob, step func(string)) error {
	wasUp := m.proxyUp(network)
	m.takeDown(network, step)
	worlds := m.members(network)
	// Nothing changes until every world has been checked and backed up.
	checks, rec, err := m.prepareUpdate(network, version, choices, worlds, step)
	if err != nil {
		if wasUp && !errors.Is(err, errJobStopped) {
			err = errors.Join(err, m.restart(network, j, step))
		}
		return err
	}

	var failed error
	for _, s := range worlds {
		select {
		case <-j.cancel:
			return errJobStopped // the next start puts the worlds back
		default:
		}
		name := s.Config().Name
		step("Updating " + name)
		choice := choiceFor(choices, s.ID())
		if err := m.updates.Of(s).StartUpdate(checks[s.ID()], choice.Disable, choice.Keep); err != nil {
			failed = fmt.Errorf("%s: %w", name, err)
			break
		}
		if err := m.waitJob(s); err != nil {
			return err
		}
		if s.Config().Version != version {
			failed = fmt.Errorf("%s: %s", name, s.Look().Message)
			break
		}
	}
	if m.Ctx.Err() != nil {
		return errJobStopped
	}
	if failed != nil {
		step("Putting every world back")
		if err := m.restoreWorlds(network, rec); err != nil {
			return fmt.Errorf("the update failed (%w) and not every world could be put back: %v. Restart CraftWarden to try again", failed, err)
		}
		failed = fmt.Errorf("the update failed, so every world is back on Minecraft %s. %w", rec.From[worlds[0].ID()], failed)
	}
	if err := os.Remove(m.updateRecordPath(network)); err != nil {
		return err
	}
	if failed == nil {
		// A new Minecraft may need a new proxy; it goes back if that fails.
		if err := m.updateProxy(network, j, step); err != nil {
			log.Printf("network %s: %v", network, err)
		}
	}
	if wasUp {
		if err := m.restart(network, j, step); err != nil {
			return errors.Join(failed, err)
		}
	}
	return failed
}

func choiceFor(choices []extension.WorldChoice, server string) extension.WorldChoice {
	if i := slices.IndexFunc(choices, func(c extension.WorldChoice) bool { return c.Server == server }); i >= 0 {
		return choices[i]
	}
	return extension.WorldChoice{Server: server}
}

// prepareUpdate checks and backs up every world, and records how to put them
// back. It changes no world.
func (m *Networks) prepareUpdate(network, version string, choices []extension.WorldChoice, worlds []*server.Server, step func(string)) (map[string]string, networkUpdateState, error) {
	checks := map[string]string{}
	rec := networkUpdateState{Target: version, From: map[string]string{}, Backups: map[string]string{}}
	for _, s := range worlds {
		cfg := s.Config()
		step("Checking " + cfg.Name)
		check, err := m.updates.Of(s).CheckWithNetwork(m.Ctx, version)
		if err == nil {
			// A choice that would be refused is refused now, for every world.
			choice := choiceFor(choices, s.ID())
			err = m.updates.Of(s).MayChoose(choice.Disable, choice.Keep)
		}
		if err != nil {
			return nil, rec, fmt.Errorf("%s can't be updated: %w", cfg.Name, err)
		}
		checks[s.ID()], rec.From[s.ID()] = check.CheckID, cfg.Version
	}
	for _, s := range worlds {
		step("Backing up " + s.Config().Name)
		started := time.Now().Add(-time.Second)
		if err := m.backups.Of(s).StartBackup(backup.ReasonUpdate); err != nil {
			return nil, rec, err
		}
		if err := m.waitJob(s); err != nil {
			return nil, rec, err
		}
		// Not simply the newest: the list also holds backups made for plans
		// meanwhile, and copies that are only elsewhere.
		metas, err := m.backups.Of(s).BackupMetas()
		if err != nil {
			return nil, rec, err
		}
		var own backup.Meta
		for _, b := range metas {
			if b.Reason == backup.ReasonUpdate && !b.Created.Before(started) && b.Created.After(own.Created) {
				own = b
			}
		}
		if own.ID == "" {
			return nil, rec, errors.New(s.Look().Message)
		}
		rec.Backups[s.ID()] = own.ID
	}
	b, err := json.Marshal(rec)
	if err != nil {
		return nil, rec, err
	}
	return checks, rec, system.WriteFileAtomic(m.updateRecordPath(network), b)
}

// restart brings a network back after its update, or once it is down. Its worlds may be started
// again from here, and the job can be stopped like any start.
func (m *Networks) restart(network string, j *netJob, step func(string), may ...func() error) error {
	m.mu.Lock()
	j.kind = "start"
	m.mu.Unlock()
	return m.bringUp(network, j, step, may...)
}

// restoreWorlds gives each world that moved on its backup again.
func (m *Networks) restoreWorlds(network string, rec networkUpdateState) error {
	var failed error
	for _, s := range m.members(network) {
		backup, was := rec.Backups[s.ID()], rec.From[s.ID()]
		if err := m.waitJob(s); err != nil {
			return err
		}
		if backup == "" || s.Config().Version == was {
			continue // its own update already put it back, or never began
		}
		if up, _ := s.Running(); up {
			s.StopAndWait(time.Now().Add(m.StopTimeout))
		}
		err := m.backups.Of(s).Restore(backup)
		if err == nil {
			err = m.waitJob(s)
		}
		if err == nil && s.Config().Version != was {
			err = errors.New(s.Look().Message)
		}
		if err != nil {
			failed = errors.Join(failed, fmt.Errorf("%s: %w", s.Config().Name, err))
		}
	}
	return failed
}

// RecoverNetworkUpdates puts back the worlds of an update the panel stopped
// during. Its worlds stay stopped until it is done.
func (m *Networks) RecoverNetworkUpdates() {
	entries, err := os.ReadDir(m.networksDir())
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			log.Print(err)
		}
		return
	}
	for _, e := range entries {
		network := e.Name()
		var rec networkUpdateState
		if err := extension.ReadJSONFile(m.updateRecordPath(network), &rec); err != nil {
			continue
		}
		err := m.startNetJob(network, "update", func(_ *netJob, step func(string)) error {
			step("Putting every world back after an update that was cut short")
			if err := m.restoreWorlds(network, rec); err != nil {
				return err
			}
			return os.Remove(m.updateRecordPath(network))
		})
		if err != nil {
			log.Print(err)
		}
	}
}
