package update

// Carrying out an update, and undoing one.
//
// The server's own folder is never changed. The new version gets a copy of it,
// and the two are swapped by renaming:
//
//	files                 what the server runs
//	files.update          the copy being made ready
//	files.before-update   the old folder, until the new one has started well
//	files.failed-update   a copy that did not start, on its way out
//
// update.json names the step under way, and holds panel.json and content.json as
// they were, so that a panel that stops partway can put everything back. A
// backup is made as well, which stays after the update.

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"craftwarden/internal/apierr"
	"craftwarden/internal/auth"
	"craftwarden/internal/backup"
	"craftwarden/internal/catalog"
	"craftwarden/internal/content"
	"craftwarden/internal/modpack"
	"craftwarden/internal/platform"
	"craftwarden/internal/server"
	"craftwarden/internal/system"
)

const (
	updateRecord = "update.json"
	updateDir    = "files.update"
	beforeDir    = "files.before-update"
	failedDir    = "files.failed-update"
	failedLog    = "update-failed.log"

	// The steps update.json can name. Up to stepPreparing nothing of the
	// server's has been touched; stepDone means the new version is kept.
	stepPreparing = "preparing"
	stepSwapping  = "swapping"
	stepTrial     = "trial"
	stepRollback  = "rollback"
	stepDone      = "done"

	trialTimeout = 10 * time.Minute
	trialSettle  = 30 * time.Second
)

type updateState struct {
	Step string `json:"step"`
	// panel.json and content.json as they were, byte for byte.
	Panel      []byte `json:"panel"`
	Content    []byte `json:"content"`
	HasContent bool   `json:"hasContent"`
}

var errCancelled = errors.New("the update was cancelled")

// at lets tests look at the disk as a panel stopping here would leave it.
func (m *Updates) at(point string) {
	if m.updateHook != nil {
		m.updateHook(point)
	}
}

func (s *Server) writeUpdateState(st updateState) error {
	b, err := json.Marshal(st)
	if err != nil {
		return err
	}
	return system.WriteFileAtomic(filepath.Join(s.Dir, updateRecord), b)
}

func exists(path string) (bool, error) {
	_, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

// renameFolder tries a few times: on Windows a virus scanner can hold a file
// open for a moment.
func renameFolder(from, to string) (err error) {
	for range 20 {
		if err = os.Rename(from, to); err == nil {
			system.SyncDir(filepath.Dir(to))
			return nil
		}
		time.Sleep(100 * time.Millisecond)
	}
	return err
}

// StartUpdate carries out a check in the background.
func (s *Server) StartUpdate(checkID string, disable, keep []string, may ...func() error) error {
	if _, err := s.canUpdate(); err != nil {
		return err
	}
	p := s.last()
	if p == nil || p.id != checkID || p.old() {
		return apierr.Conflict("that check is too old; check again")
	}
	choices, bedrockOff, err := p.choose(disable, keep)
	if err != nil {
		return err
	}
	now, err := s.fingerprint(p.folder)
	if err != nil {
		return err
	}
	if now != p.fingerprint {
		return apierr.Conflict("the server's files have changed since that check; check again")
	}
	s.RefreshFiles()

	defer s.all.Hub.Notify()
	cancel := make(chan struct{})
	work := func(report func(string, int)) error {
		defer func() {
			if p.packFile != "" {
				modpack.RemoveUpload(p.packFile)
			}
		}()
		if err := s.update(p, choices, bedrockOff, cancel, report); err != nil {
			return s.JobError("the update failed", err)
		}
		return nil
	}
	// Reading the files takes a while on a large server. Asked before the server
	// is held, as the answer can wait for something that waits for the server.
	if err := auth.StillMay(may); err != nil {
		return err
	}
	return s.Hold(func(h server.Held) error {
		now := h.Look()
		switch now.State {
		case server.StateRunning, server.StateStopped, server.StateCrashed:
		default:
			return apierr.Conflict("the server can't be updated while it is " + now.State)
		}
		if !now.EULA {
			return apierr.Conflict("accept the Minecraft EULA first; an update starts the server to see that it works")
		}
		// Until the check is taken, another could replace it and delete the
		// modpack it came with.
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.check != p || (now.Link == nil) != (p.cfg.Link == nil) {
			return apierr.Conflict("that check is too old; check again")
		}
		err := h.Start(server.Work{Kind: server.JobUpdate, Step: "Preparing the update", Do: work, GiveUp: func() { close(cancel) }})
		if err == nil {
			s.check = nil
		}
		return err
	})
}

// update is the job. Whatever it returns, the server is either as it was or
// fully updated, or else it is marked stuck and nothing may touch it until the
// old files are back.
func (s *Server) update(p *updatePlan, choices []updateChoice, bedrockOff bool, cancel chan struct{},
	report func(string, int)) (err error) {
	ctx, stop := context.WithCancel(s.all.Ctx)
	defer stop()

	info, err := os.Lstat(s.FilesDir())
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return errors.New("the server's files folder is a link, which can't be updated safely")
	}
	// A finished update may still have an old folder to tidy away.
	if err := s.RecoverUpdate(true); err != nil {
		return err
	}
	for _, name := range []string{updateDir, beforeDir, failedDir} {
		// Without update.json these hold nothing that matters, but the old
		// folder is never thrown away on a guess.
		if there, err := exists(filepath.Join(s.Dir, name)); err != nil {
			return err
		} else if there && name == beforeDir {
			return errors.New(beforeDir + " is left in the server's folder; move it away by hand first")
		} else if there {
			if err := os.RemoveAll(filepath.Join(s.Dir, name)); err != nil {
				return err
			}
		}
	}

	st := updateState{Step: stepPreparing}
	if st.Panel, err = os.ReadFile(filepath.Join(s.Dir, "panel.json")); err != nil {
		return err
	}
	st.Content, err = os.ReadFile(s.RecordPath())
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	st.HasContent = err == nil
	if err := s.writeUpdateState(st); err != nil {
		return err
	}
	wasRunning := false
	swapped, moving := false, false
	// Every way out but success ends here, with the old files in place.
	defer func() {
		if err == nil {
			return
		}
		// Nothing may be playing on files that are about to be thrown away.
		if moving {
			s.EndProcess()
		}
		if rerr := s.RecoverUpdate(true); rerr != nil {
			err = fmt.Errorf("%w. The old files could not be put back yet: %w", err, rerr)
			return
		}
		if swapped {
			err = fmt.Errorf("%w. Everything is as it was before; the console of the failed start is in %s", err, failedLog)
		}
		if wasRunning && s.all.Ctx.Err() == nil {
			if serr := s.StartNow(); serr != nil {
				err = fmt.Errorf("%w. The server could not be started again: %w", err, serr)
			}
		}
	}()
	s.all.at("recorded")

	stage, err := os.MkdirTemp(s.Dir, "download-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stage)

	// 1. Everything is downloaded while the old server keeps running.
	res, pack, err := s.stageUpdate(ctx, p, choices, stage, report)
	if err != nil {
		return err
	}
	s.all.at("downloaded")

	// Not worth stopping the server if the copies can't fit.
	root, err := os.OpenRoot(s.FilesDir())
	if err != nil {
		return err
	}
	_, total, err := backup.ScanFiles(root, nil)
	root.Close()
	if err != nil {
		return err
	}
	if err := s.all.NeedSpace(s.Dir, 2*total, true); err != nil {
		return err
	}

	// 2. Stop, and keep a backup.
	if wasRunning, err = s.StopRunning(report); err != nil {
		// wasRunning is set if it has gone after all, so it is started below.
		return err
	}
	if err := ctx.Err(); err != nil {
		return errCancelled
	}
	if err := s.CheckUnused(); err != nil {
		return err
	}
	if now, err := s.fingerprint(p.folder); err != nil {
		return err
	} else if now != p.fingerprint {
		return errors.New("the server's mods or plugins changed meanwhile; check again")
	}
	s.all.at("stopped")
	if _, err := s.all.backups.Of(s.Server).MakeBackup(backup.ReasonUpdate, report); err != nil {
		return fmt.Errorf("the backup before it could not be made: %w", err)
	}
	s.all.at("backed-up")

	// 3. Make the new folder as a copy of the old one.
	report("Copying the server's files", 0)
	next := filepath.Join(s.Dir, updateDir)
	if err := copyTree(ctx, s.FilesDir(), next, func(pct int) { report("Copying the server's files", pct) }); err != nil {
		return fmt.Errorf("the server's files could not be copied: %w", err)
	}
	s.all.at("copied")
	report("Putting in the new files", 100)
	records, newPack, err := s.applyUpdate(p, choices, pack, stage, next)
	if err != nil {
		return err
	}
	system.SyncDirs(next)
	s.all.at("applied")

	// 4. Swap the folders.
	if err := ctx.Err(); err != nil {
		return errCancelled
	}
	// Copying can take long enough for someone to have started it by hand.
	if err := s.CheckUnused(); err != nil {
		return err
	}
	st.Step = stepSwapping
	if err := s.writeUpdateState(st); err != nil {
		return err
	}
	s.all.at("swap-recorded")
	before := filepath.Join(s.Dir, beforeDir)
	moving = true
	if err := renameFolder(s.FilesDir(), before); err != nil {
		return err
	}
	s.all.at("old-moved")
	if err := renameFolder(next, s.FilesDir()); err != nil {
		return err
	}
	s.all.at("new-moved")

	err = s.Swapped(func(cfg *server.Config) {
		cfg.Version, cfg.Build, cfg.JavaMajor, cfg.Launch, cfg.SHA256, cfg.JVMArgs =
			p.version, res.Build, res.JavaMajor, res.Launch, res.SHA256, nil
		cfg.Geyser = cfg.Geyser && !bedrockOff
	})
	if err != nil {
		return err
	}
	if p.folder != "" {
		if err := s.all.mods.Of(s.Server).WritePackRecords(newPack, records); err != nil {
			return err
		}
	}
	st.Step = stepTrial
	if err := s.writeUpdateState(st); err != nil {
		return err
	}
	swapped = true
	s.all.at("settings-written")

	// 5. See that it starts.
	if err := s.trialStart(ctx, cancel, report); err != nil {
		return err
	}

	// 6. Keep it.
	s.all.at("trial-passed")
	st.Step = stepDone
	if err := s.writeUpdateState(st); err != nil {
		return err
	}
	s.all.at("done-recorded")
	// From here the update stands, whatever fails.
	if rerr := s.RecoverUpdate(true); rerr != nil {
		log.Print(rerr)
	}
	s.AddLine("[CraftWarden] Updated to Minecraft " + p.version + ". The backup made before it is in Backups.")
	if !wasRunning {
		if _, serr := s.StopRunning(report); serr != nil {
			log.Print(serr)
		}
	}
	return nil
}

// trialStart starts the new version and waits for it to run for a while. The
// process is gone again when it returns an error.
func (s *Server) trialStart(ctx context.Context, cancel chan struct{}, report func(string, int)) (err error) {
	report("Starting the new version to see that it works", 0)
	seq := s.Look().NextLine
	s.OnTrial(true)
	defer func() {
		s.OnTrial(false)
		if err == nil {
			return
		}
		s.EndProcess()
		lines, _ := s.LinesFrom(seq)
		text := err.Error() + "\n\n" + strings.Join(lines, "\n") + "\n"
		if werr := os.WriteFile(filepath.Join(s.Dir, failedLog), []byte(text), 0o600); werr != nil {
			log.Print(werr)
		}
	}()
	if err := s.StartNow(); err != nil {
		return fmt.Errorf("the new version could not be started: %w", err)
	}
	s.all.at("trial-started")
	exited := s.Look().Exited

	deadline := time.After(s.all.TrialTimeout)
	var settled <-chan time.Time
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	for {
		now := s.Look()
		if settled == nil && now.State == server.StateRunning {
			report("Running; watching it for a little longer", 0)
			settled = time.After(s.all.trialSettle)
		}
		if now.ShuttingDown {
			return errors.New("the new version shut down by itself")
		}
		select {
		case <-exited:
			return errors.New("the new version stopped")
		case <-cancel:
			return errCancelled
		case <-ctx.Done():
			return errCancelled
		case <-deadline:
			if settled == nil {
				return fmt.Errorf("the new version was not running after %s", s.all.TrialTimeout)
			}
			deadline = nil // it got there; finish watching
		case <-settled:
			select {
			case <-exited:
				return errors.New("the new version stopped")
			default:
				return nil
			}
		case <-tick.C:
		}
	}
}

// RecoverUpdate deals with whatever update.json says is unfinished: a new
// version that was kept is tidied up after, and anything else is undone. It is
// used by the job itself, and when the panel starts after stopping partway.
// Until it succeeds the server is marked stuck.
//
// fromJob says that the update under way is the one asking, so it knows nobody
// has played on the new version. Otherwise the panel that ran it has gone, or
// gave up, and a new version that reached its trial is kept in data/trash: a
// Minecraft that outlived the panel may have been played on for days.
func (s *Server) RecoverUpdate(fromJob bool) (err error) {
	s.recovering.Lock()
	defer s.recovering.Unlock()
	defer func() {
		if err == nil {
			s.SetStuck("")
			return
		}
		s.SetStuck("an update was interrupted and has not been undone: " +
			strings.ReplaceAll(err.Error(), s.all.DataDir, "data") + ". Fix that, then start the server or restart CraftWarden")
	}()

	record := filepath.Join(s.Dir, updateRecord)
	b, err := os.ReadFile(record)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var st updateState
	if err := json.Unmarshal(b, &st); err != nil {
		return errors.New("update.json is damaged")
	}
	var cfg server.Config
	if err := json.Unmarshal(st.Panel, &cfg); err != nil || cfg.ID != filepath.Base(s.Dir) {
		return errors.New("update.json is damaged")
	}
	next, before, failed := filepath.Join(s.Dir, updateDir), filepath.Join(s.Dir, beforeDir), filepath.Join(s.Dir, failedDir)
	keep := !fromJob && (st.Step == stepTrial || st.Step == stepRollback)
	kept := ""
	// discard gets rid of the new version's folder, if there is one.
	discard := func() error {
		if there, err := exists(failed); err != nil || !there {
			return err
		}
		if !keep {
			return os.RemoveAll(failed)
		}
		to, err := s.moveFolderToTrash(failed, "failed-update")
		kept = to
		return err
	}
	tidy := func(dirs ...string) error {
		for _, d := range dirs {
			if d == failed {
				if err := discard(); err != nil {
					return err
				}
			} else if err := os.RemoveAll(d); err != nil {
				return err
			}
		}
		if err := os.Remove(record); err != nil {
			return err
		}
		system.SyncDir(s.Dir)
		return nil
	}

	switch st.Step {
	case stepPreparing:
		return tidy(next)
	case stepDone:
		// The new version is good, so an old folder that will not go is no
		// reason to lock the server. It goes to the trash, or is tried again
		// at the next start.
		if err := os.RemoveAll(before); err != nil {
			log.Print(err)
			if _, err := s.moveFolderToTrash(before, "before-update"); err != nil {
				log.Print(err)
				return nil
			}
		}
		s.all.at("old-removed")
		return tidy(next, failed)
	case stepSwapping, stepTrial, stepRollback:
	default:
		return errors.New("update.json is damaged")
	}

	if s.Look().Run != 0 {
		return errors.New("the new version is still running; stop it first")
	}
	// A panel that was killed leaves Minecraft running in the new folder.
	if err := s.CheckUnused(); err != nil {
		return err
	}
	old, err := exists(before)
	if err != nil {
		return err
	}
	// The old folder is only ever missing before the first rename, or after it
	// has been put back.
	if !old && st.Step == stepTrial {
		return errors.New(beforeDir + " is missing; restore the backup made before the update, then delete update.json")
	}
	if st.Step != stepRollback && old {
		st.Step = stepRollback
		if err := s.writeUpdateState(st); err != nil {
			return err
		}
		s.all.at("rollback-recorded")
	}
	if old {
		there, err := exists(s.FilesDir())
		if err != nil {
			return err
		}
		if there {
			if err := discard(); err != nil {
				return err
			}
			if err := renameFolder(s.FilesDir(), failed); err != nil {
				return err
			}
		}
		s.all.at("failed-moved")
		if err := renameFolder(before, s.FilesDir()); err != nil {
			return err
		}
		s.all.at("old-back")
	} else if there, err := exists(s.FilesDir()); err != nil || !there {
		return errors.Join(errors.New("the server's files are missing; restore the backup made before the update"), err)
	}

	if err := s.PutBack(st.Panel); err != nil {
		return err
	}
	if st.HasContent {
		err = system.WriteFileAtomic(s.RecordPath(), st.Content)
	} else if err = os.Remove(s.RecordPath()); errors.Is(err, fs.ErrNotExist) {
		err = nil
	}
	if err != nil {
		return err
	}
	s.all.at("records-back")
	if err := tidy(next, failed); err != nil {
		return err
	}
	if keep {
		msg := "An update was interrupted and has been undone."
		if kept != "" {
			msg += " The files of the new version, with anything played on them, are in data/trash/" + kept + "."
		}
		s.Say(msg)
		s.AddLine("[CraftWarden] " + msg)
	}
	s.RefreshFiles()
	return nil
}

// moveFolderToTrash moves a folder of this server's to data/trash and returns
// its name there.
func (s *Server) moveFolderToTrash(dir, what string) (string, error) {
	trash := filepath.Join(s.all.DataDir, "trash")
	if err := os.MkdirAll(trash, 0o700); err != nil {
		return "", err
	}
	name := time.Now().Format("20060102-150405.000000000-") + filepath.Base(s.Dir) + "-" + what
	return name, renameFolder(dir, filepath.Join(trash, name))
}

// copyTree copies a server's folder, keeping times and permissions. Links are
// refused, as a backup refuses them.
func copyTree(ctx context.Context, from, to string, progress func(int)) error {
	src, err := os.OpenRoot(from)
	if err != nil {
		return err
	}
	defer src.Close()
	var total int64
	type entry struct {
		name string
		info fs.FileInfo
	}
	var entries []entry
	err = fs.WalkDir(src.FS(), ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil || name == "." {
			return err
		}
		if d.Type()&(fs.ModeSymlink|fs.ModeIrregular) != 0 {
			return fmt.Errorf("%s is a link; put the real file or folder in its place", name)
		}
		if !d.IsDir() && (!d.Type().IsRegular() || d.Name() == "session.lock") {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if !d.IsDir() {
			total += info.Size()
		}
		entries = append(entries, entry{name, info})
		return nil
	})
	if err != nil {
		return err
	}
	if err := os.Mkdir(to, 0o700); err != nil {
		return err
	}
	dst, err := os.OpenRoot(to)
	if err != nil {
		return err
	}
	defer dst.Close()
	written := &catalog.ProgressWriter{Total: total, Fn: progress}
	for _, e := range entries {
		if err := ctx.Err(); err != nil {
			return errCancelled
		}
		name := filepath.FromSlash(e.name)
		if e.info.IsDir() {
			// Writable by us whatever the original allows, so it can be filled.
			if err := dst.MkdirAll(name, e.info.Mode().Perm()|0o700); err != nil {
				return err
			}
			continue
		}
		if err := copyFile(src, dst, name, name, written); err != nil {
			return err
		}
		if err := dst.Chmod(name, e.info.Mode().Perm()|0o600); err != nil {
			return err
		}
		if err := dst.Chtimes(name, e.info.ModTime(), e.info.ModTime()); err != nil {
			return err
		}
	}
	return nil
}

// copyFile writes one file from one root into another, replacing what is there.
func copyFile(src, dst *os.Root, from, to string, progress io.Writer) (err error) {
	in, err := src.Open(from)
	if err != nil {
		return err
	}
	defer in.Close()
	if err := dst.MkdirAll(filepath.Dir(to), 0o755); err != nil {
		return err
	}
	out, err := dst.OpenFile(to, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, out.Close()) }()
	var w io.Writer = out
	if progress != nil {
		w = io.MultiWriter(out, progress)
	}
	if _, err := io.Copy(w, in); err != nil {
		return err
	}
	return out.Sync()
}

// stagedPack is the new modpack's files, downloaded and waiting.
type stagedPack struct {
	info  *content.PackInfo
	props []platform.Property // settings the pack asks for
}

// stageUpdate downloads everything the update needs into stage: the server in
// stage/server, new mods in stage/mods, and a modpack's files in stage/pack.
func (s *Server) stageUpdate(ctx context.Context, p *updatePlan, choices []updateChoice, stage string,
	report func(string, int)) (platform.Result, *stagedPack, error) {
	var none platform.Result
	server := filepath.Join(stage, "server")
	if err := os.Mkdir(server, 0o700); err != nil {
		return none, nil, err
	}
	res, err := s.all.Installer.Install(ctx, p.cfg.Kind, p.version, p.build, server, report, s.AddLine)
	if err != nil {
		return none, nil, err
	}

	mods := filepath.Join(stage, "mods")
	if err := os.Mkdir(mods, 0o700); err != nil {
		return none, nil, err
	}
	packs := filepath.Join(stage, content.DatapacksOn)
	if err := os.Mkdir(packs, 0o700); err != nil {
		return none, nil, err
	}
	for _, c := range choices {
		if c.pack != nil {
			if c.on && c.Status == statusReady {
				step := "Downloading " + c.Name
				report(step, 0)
				err := s.all.mods.Of(s.Server).FetchDatapackUpdate(ctx, *c.pack, filepath.Join(packs, c.pack.Name), func(pct int) { report(step, pct) })
				if err != nil {
					return none, nil, fmt.Errorf("could not download %s: %w", c.Name, err)
				}
			}
			continue
		}
		if c.geyser != nil {
			step := "Downloading " + c.Name
			report(step, 0)
			dest := filepath.Join(mods, c.next.File)
			err := s.all.Installer.Download(ctx, c.geyser.URL, dest, sha256.New(), c.geyser.SHA256,
				func(pct int) { report(step, pct) })
			if err != nil {
				return none, nil, fmt.Errorf("could not download %s: %w", c.Name, err)
			}
			root, err := os.OpenRoot(mods)
			if err != nil {
				return none, nil, err
			}
			c.next.SHA512, err = content.HashFile(root, dest, c.next.File)
			root.Close()
			if err != nil {
				return none, nil, err
			}
		}
		if c.remote == nil {
			continue
		}
		step := "Downloading " + c.Name
		report(step, 0)
		dest := filepath.Join(mods, c.next.File)
		err := c.src.Download(ctx, *c.remote, dest, func(pct int) { report(step, pct) })
		if err == nil && c.next.SHA512 == "" {
			c.next.SHA512, err = content.Sha512Of(dest)
		}
		if c.next.Source == catalog.SourceCurseForge {
			// Only what identifies the file may be kept; see describeCurse.
			*c.next = content.Record{File: c.next.File, Name: c.next.Name, ProjectID: c.next.ProjectID, VersionID: c.next.VersionID,
				SHA512: c.next.SHA512, Source: catalog.SourceCurseForge, Pack: c.next.Pack, Optional: c.next.Optional}
		}
		if err != nil {
			return none, nil, fmt.Errorf("could not download %s: %w", c.Name, err)
		}
	}
	if p.packFile == "" {
		return res, nil, nil
	}

	pack, err := s.all.packs.OpenFrom(ctx, p.packRef.Source, p.packFile)
	if err != nil {
		return none, nil, err
	}
	defer pack.Close()
	// What stays as it is needs no download, and may not be one we can make.
	pack.Installed = map[string]string{}
	for _, c := range choices {
		if in := c.current; in != nil && in.Source == catalog.SourceCurseForge && c.inPack != "" && c.next == nil {
			name := in.File
			if !in.Enabled {
				name += content.DisabledExt
			}
			pack.Installed[in.VersionID] = filepath.Join(s.FilesDir(), p.folder, name)
		}
	}
	dir := filepath.Join(stage, "pack")
	if err := os.Mkdir(dir, 0o700); err != nil {
		return none, nil, err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return none, nil, err
	}
	defer root.Close()
	ours, err := modpack.FilesIn(server)
	if err != nil {
		return none, nil, err
	}
	files, props, _, err := s.all.packs.Of(s.Server).FetchPackFiles(ctx, pack, root, dir, ours, report)
	if err != nil {
		return none, nil, err
	}
	sums := map[string]string{}
	for _, f := range files {
		sums[f.Path] = f.SHA512
	}
	for _, c := range choices {
		if c.inPack != "" && c.next != nil && c.next.SHA512 == "" {
			c.next.SHA512 = sums[c.inPack]
		}
	}
	info := &content.PackInfo{Source: p.packRef.Source, ProjectID: p.packRef.ProjectID, VersionID: p.packRef.VersionID,
		Name: pack.Name, Version: pack.VersionID, Files: files}
	return res, &stagedPack{info, props}, nil
}

// applyUpdate puts the new files into the copy of the server's folder, and
// returns what content.json should then say.
func (s *Server) applyUpdate(p *updatePlan, choices []updateChoice, pack *stagedPack, stage, next string) (map[string]content.Record, *content.PackInfo, error) {
	root, err := os.OpenRoot(next)
	if err != nil {
		return nil, nil, err
	}
	defer root.Close()
	worlds, err := server.WorldFolders(s.FilesDir())
	if err != nil {
		return nil, nil, err
	}

	// What the old server program unpacked; the new one brings its own.
	for _, name := range []string{"libraries", "versions", ".fabric"} {
		if !slices.ContainsFunc(worlds, func(w string) bool { return strings.EqualFold(w, name) }) {
			if err := root.RemoveAll(name); err != nil {
				return nil, nil, err
			}
		}
	}
	server, err := os.OpenRoot(filepath.Join(stage, "server"))
	if err != nil {
		return nil, nil, err
	}
	defer server.Close()
	err = fs.WalkDir(server.FS(), ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		// The admin's own, if there is one; the panel does not read it.
		if name == "user_jvm_args.txt" {
			if _, err := root.Lstat(name); err == nil {
				return nil
			}
		}
		return copyFile(server, root, filepath.FromSlash(name), filepath.FromSlash(name), nil)
	})
	if err != nil {
		return nil, nil, err
	}

	records, err := s.all.mods.Of(s.Server).Records()
	if err != nil {
		return nil, nil, err
	}
	var newPack *content.PackInfo
	if pack != nil {
		newPack = pack.info
		if err := s.applyPack(pack, stage, root, worlds); err != nil {
			return nil, nil, fmt.Errorf("could not put in the modpack's files: %w", err)
		}
	} else if newPack, err = s.modpack(); err != nil {
		return nil, nil, err
	}
	if err := s.applyDatapacks(choices, stage, root); err != nil {
		return nil, nil, err
	}
	if p.folder == "" {
		return records, newPack, nil
	}
	if err := root.MkdirAll(p.folder, 0o755); err != nil {
		return nil, nil, err
	}
	stageRoot, err := os.OpenRoot(stage)
	if err != nil {
		return nil, nil, err
	}
	defer stageRoot.Close()

	at := func(file string) string { return p.folder + "/" + file }
	remove := func(file string) error {
		for _, name := range []string{file, file + content.DisabledExt} {
			if err := root.Remove(at(name)); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return err
			}
		}
		delete(records, file)
		return nil
	}
	// Old files go first, so that one new file can't be deleted as another's old.
	for _, c := range choices {
		if c.current != nil && (c.next != nil || c.Status == statusRemoved) {
			if err := remove(c.current.File); err != nil {
				return nil, nil, err
			}
		}
	}
	for _, c := range choices {
		switch {
		case c.Status == statusRemoved, c.pack != nil:
		case c.next != nil:
			name := c.next.File
			if !c.on {
				name += content.DisabledExt
			}
			from := "mods/" + c.next.File
			if c.inPack != "" {
				from = "pack/" + c.inPack
			}
			if _, err := root.Lstat(at(name)); err == nil {
				return nil, nil, fmt.Errorf("%s is in the folder already", name)
			}
			if err := copyFile(stageRoot, root, from, at(name), nil); err != nil {
				return nil, nil, err
			}
			records[c.next.File] = *c.next
		case !c.on && c.current.Enabled:
			if err := root.Rename(at(c.current.File), at(c.current.File+content.DisabledExt)); err != nil {
				return nil, nil, err
			}
		}
	}
	return records, newPack, nil
}

// applyPack replaces the old pack's other files with the new one's. A file the
// user changed is kept, with the pack's copy beside it as .new. The mods
// themselves are dealt with by the caller.
func (s *Server) applyPack(pack *stagedPack, stage string, root *os.Root, worlds []string) error {
	old, err := s.modpack()
	if err != nil {
		return err
	}
	if old == nil {
		return errors.New("content.json no longer names the old pack")
	}
	src, err := os.OpenRoot(filepath.Join(stage, "pack"))
	if err != nil {
		return err
	}
	defer src.Close()

	isMod := func(path string) bool {
		file, ok := strings.CutPrefix(path, platform.ContentMods+"/")
		return ok && !strings.Contains(file, "/") && content.CleanJarName(strings.TrimSuffix(file, content.DisabledExt)) == nil
	}
	// A world already made is the players'. Only the settings and data packs
	// inside it are the pack's to change. A world is any folder that holds a
	// level.dat, however deep: level-name can be a path, and plugins add more.
	inWorld := func(path string) bool {
		parts := strings.Split(path, "/")
		for i := range parts {
			dir := strings.Join(parts[:i], "/")
			if _, err := root.Lstat(filepath.Join(filepath.FromSlash(dir), "level.dat")); err != nil {
				continue
			}
			// The server's own folder is a world only if level-name says so.
			if i == 0 && !slices.Contains(worlds, ".") {
				continue
			}
			sub := ""
			if i < len(parts)-1 {
				sub = parts[i]
			}
			return sub != "datapacks" && sub != "serverconfig"
		}
		return false
	}
	sum := func(path string) (string, bool, error) {
		got, err := modpack.SumFile(root, path)
		if errors.Is(err, fs.ErrNotExist) {
			return "", false, nil
		}
		return got, err == nil, err
	}
	// at is where a file of the pack's is now: a datapack that was turned off
	// is updated where it waits, not put back where Minecraft loads it.
	at := func(path string) string {
		parts := strings.Split(path, "/")
		for i := 0; i < len(parts)-1; i++ {
			if parts[i] != content.DatapacksOn {
				continue
			}
			off := slices.Clone(parts)
			off[i] = content.DatapacksOff
			if _, err := root.Lstat(filepath.FromSlash(strings.Join(off[:i+2], "/"))); err != nil {
				continue
			}
			if _, err := root.Lstat(filepath.FromSlash(strings.Join(parts[:i+2], "/"))); errors.Is(err, fs.ErrNotExist) {
				return strings.Join(off, "/")
			}
		}
		return path
	}
	was := map[string]string{}
	for _, f := range old.Files {
		was[f.Path] = f.SHA512
	}
	now := map[string]bool{}
	for _, f := range pack.info.Files {
		now[f.Path] = true
		if isMod(f.Path) || inWorld(f.Path) {
			continue
		}
		to := at(f.Path)
		have, there, err := sum(to)
		if err != nil {
			return err
		}
		switch {
		case !there || have == was[f.Path] || have == f.SHA512:
		case f.SHA512 == was[f.Path]:
			continue // the pack's copy is the one they changed
		default:
			to += ".new"
		}
		if err := copyFile(src, root, f.Path, to, nil); err != nil {
			return err
		}
	}
	for _, f := range old.Files {
		if now[f.Path] || isMod(f.Path) || inWorld(f.Path) || !filepath.IsLocal(f.Path) {
			continue
		}
		path := at(f.Path)
		have, there, err := sum(path)
		if err != nil {
			return err
		}
		if there && have == f.SHA512 {
			if err := root.Remove(path); err != nil {
				return err
			}
		}
	}
	// The settings stay as they are; what the pack would set is put beside them.
	if len(pack.props) > 0 {
		props, err := platform.ReadProperties(filepath.Join(s.FilesDir(), "server.properties"))
		if err != nil {
			return err
		}
		differs := false
		for _, p := range pack.props {
			differs = differs || platform.GetProp(props, p.Key, "\x00") != p.Value
			props = platform.SetProp(props, p.Key, p.Value)
		}
		if differs {
			if err := platform.WriteProperties(filepath.Join(stage, "server.properties"), props); err != nil {
				return err
			}
			stageRoot, err := os.OpenRoot(stage)
			if err != nil {
				return err
			}
			defer stageRoot.Close()
			return copyFile(stageRoot, root, "server.properties", "server.properties.new", nil)
		}
	}
	return nil
}
