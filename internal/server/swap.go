package server

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"time"

	"craftwarden/internal/platform"
	"craftwarden/internal/system"
)

// Putting a whole new files folder in place of a server's old one, in a way
// that a panel that stops partway finishes or undoes when it starts again.

// A restore unpacks into files.restore beside files. restore.json is written
// before the two are swapped, so that a panel that stops partway can tell on
// its next start whether to finish or undo.
const (
	ContentRecord = "content.json" // beside panel.json, and goes with the files

	RestoreDir    = "files.restore"
	RestoreRecord = "restore.json"
)

type restoreState struct {
	Config Config `json:"config"` // what panel.json becomes
	Trash  string `json:"trash"`  // the folder in data/trash for the old files
	// What content.json becomes, if the backup knows; nil there means none.
	SetContent bool   `json:"setContent,omitempty"`
	Content    []byte `json:"content,omitempty"`
}

// UnfinishedError is a restore that could neither finish nor put things back.
// It says where the files are; restore.json makes the next start deal with it.
type UnfinishedError struct {
	advice string
	err    error
}

func (e UnfinishedError) Error() string { return e.advice + " (" + e.err.Error() + ")" }

// FinishEarlierSwap deals with a restore or update that was left unfinished;
// its files.restore says how.
func (s *Server) FinishEarlierSwap() error {
	if _, err := os.Stat(filepath.Join(s.Dir, RestoreRecord)); err == nil {
		if err := s.m.recoverRestore(s.Dir); err != nil {
			return fmt.Errorf("an earlier restore is unfinished: %w", err)
		}
		return s.reload()
	}
	return nil
}

// DropStaging removes what was built in files.restore, unless a swap still
// needs it.
func (s *Server) DropStaging(next string) {
	if _, err := os.Stat(filepath.Join(s.Dir, RestoreRecord)); errors.Is(err, fs.ErrNotExist) {
		os.RemoveAll(next)
	}
}

// SwapFiles puts the folder next in place of the server's files, with cfg as
// its settings. The old files move to data/trash, under a name ending in suffix.
// With setContent, content.json becomes records, or goes if there are none.
func (s *Server) SwapFiles(next string, cfg Config, suffix string, setContent bool, records []byte) error {
	// Unpacking can take long enough for someone to have started it by hand.
	if err := s.CheckUnused(); err != nil {
		return err
	}
	trash := filepath.Join(s.m.DataDir, "trash")
	if err := os.MkdirAll(trash, 0o700); err != nil {
		return err
	}
	state := restoreState{Config: cfg, Trash: time.Now().Format("20060102-150405-") + cfg.ID + suffix,
		SetContent: setContent, Content: records}
	record, err := json.Marshal(state)
	if err != nil {
		return err
	}
	if err := system.WriteFileAtomic(filepath.Join(s.Dir, RestoreRecord), record); err != nil {
		return err
	}
	old := filepath.Join(trash, state.Trash)
	stranded := func(err error) error {
		return UnfinishedError{"the old files are in data/trash/" + state.Trash +
			"; restart CraftWarden to put them back", err}
	}
	undo := func(err error) error {
		return errors.Join(err, os.Remove(filepath.Join(s.Dir, RestoreRecord)))
	}
	system.SyncDirs(next)
	if err := os.Rename(s.FilesDir(), old); err != nil {
		return undo(err)
	}
	system.SyncDir(trash)
	if err := os.Rename(next, s.FilesDir()); err != nil {
		if back := os.Rename(old, s.FilesDir()); back != nil {
			return stranded(errors.Join(err, back))
		}
		return undo(err)
	}
	system.SyncDir(s.Dir)

	err = s.Change(func(c *Config) error {
		*c = cfg
		return nil
	})
	if err != nil {
		if back := os.Rename(s.FilesDir(), next); back != nil {
			return UnfinishedError{"the backup's files are in place but its settings are not saved; " +
				"restart CraftWarden to finish", errors.Join(err, back)}
		}
		if back := os.Rename(old, s.FilesDir()); back != nil {
			return stranded(errors.Join(err, back))
		}
		return undo(err)
	}
	s.mu.Lock()
	s.filesGen++
	err = state.writeContent(s.Dir)
	s.mu.Unlock()
	if err != nil {
		return UnfinishedError{"the backup's files are in place but the record of its mods is not; " +
			"restart CraftWarden to finish", err}
	}
	if err := os.Remove(filepath.Join(s.Dir, RestoreRecord)); err != nil {
		log.Print(err)
	}
	s.RefreshFiles()
	return nil
}

// reload reads panel.json again after it was written around the server.
func (s *Server) reload() error {
	b, err := os.ReadFile(filepath.Join(s.Dir, "panel.json"))
	if err != nil {
		return err
	}
	var cfg Config
	if err := json.Unmarshal(b, &cfg); err != nil {
		return err
	}
	cfg.Kind = cmp.Or(cfg.Kind, platform.KindVanilla)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cfg = cfg
	return nil
}

// writeContent puts content.json back as the backup had it.
func (st restoreState) writeContent(dir string) error {
	path := filepath.Join(dir, ContentRecord)
	switch {
	case !st.SetContent:
		return nil
	case st.Content != nil:
		return system.WriteFileAtomic(path, st.Content)
	}
	if err := os.Remove(path); !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// recoverRestore finishes or undoes a restore that the panel stopped during.
func (m *Manager) recoverRestore(dir string) error {
	next, record := filepath.Join(dir, RestoreDir), filepath.Join(dir, RestoreRecord)
	b, err := os.ReadFile(record)
	if errors.Is(err, fs.ErrNotExist) {
		return os.RemoveAll(next) // never got as far as swapping
	}
	if err != nil {
		return err
	}
	var state restoreState
	if err := json.Unmarshal(b, &state); err != nil || state.Config.ID != filepath.Base(dir) ||
		!filepath.IsLocal(state.Trash) || filepath.Base(state.Trash) != state.Trash {
		return errors.New("restore.json is damaged")
	}
	files := filepath.Join(dir, "files")
	if _, err := os.Stat(next); err == nil {
		// The new files never moved into place. Put the old ones back.
		if _, err := os.Stat(files); errors.Is(err, fs.ErrNotExist) {
			if err := os.Rename(filepath.Join(m.DataDir, "trash", state.Trash), files); err != nil {
				return err
			}
		}
		// The record goes before the new files: with a record and no
		// files.restore, the next start would take the swap for done.
		if err := os.Remove(record); err != nil {
			return err
		}
		return os.RemoveAll(next)
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	} else {
		cfg, err := json.MarshalIndent(state.Config, "", "  ")
		if err != nil {
			return err
		}
		if err := system.WriteFileAtomic(filepath.Join(dir, "panel.json"), cfg); err != nil {
			return err
		}
		if err := state.writeContent(dir); err != nil {
			return err
		}
	}
	return os.Remove(record)
}

const (
	// Left free after a backup, so that backups can't stop running servers from
	// saving: this or a twentieth of the disk, whichever is more.
	backupMargin = 1 << 30
	// A restore is how an admin gets out of trouble, so it asks for less.
	RestoreMargin = 64 << 20
)

// NeedSpace fails unless writing this much under dir leaves enough free.
func (m *Manager) NeedSpace(dir string, bytes int64, backup bool) error {
	free, total, ok := m.DiskSpace(dir)
	margin := int64(RestoreMargin)
	if backup {
		margin = max(backupMargin, total/20)
	}
	if ok && free-margin < bytes {
		return fmt.Errorf("there is not enough free disk space: %d MB are needed and %d MB are free",
			(bytes+margin)>>20, free>>20)
	}
	return nil
}

func (s *Server) RecordPath() string { return filepath.Join(s.Dir, ContentRecord) }
