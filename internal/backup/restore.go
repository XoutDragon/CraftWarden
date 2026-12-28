package backup

import (
	"archive/zip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"

	"craftwarden/internal/apierr"
	"craftwarden/internal/catalog"
	"craftwarden/internal/platform"
	"craftwarden/internal/server"
)

// Restore replaces the server's files with a backup, in the background.
func (s *Server) Restore(id string) error {
	meta, err := s.backup(id)
	if err != nil {
		return err
	}
	s.loadBackups()
	defer s.all.Hub.Notify()
	return s.Hold(func(h server.Held) error {
		if !server.Stopped(h.Look().State) {
			return apierr.Conflict("stop the server before restoring a backup")
		}
		return h.Start(server.Work{Kind: server.JobRestore, Step: "Preparing to restore", Settles: true, Do: func(report func(string, int)) error {
			defer s.hold(meta.ID)()
			return s.restoreJob(meta, s.backupPath(meta.ID, ".zip"), report)
		}})
	})
}

// restoreJob restores from a zip and words what went wrong.
func (s *Server) restoreJob(meta Meta, archive string, report func(string, int)) error {
	if err := s.restoreBackup(meta, archive, report); err != nil {
		if _, moved := errors.AsType[server.UnfinishedError](err); moved {
			return s.JobError("the restore stopped partway", err)
		}
		return s.JobError("the restore failed and the files were left as they were", err)
	}
	return nil
}

// restoreBackup is run from inside a job on a server that is not running.
func (s *Server) restoreBackup(meta Meta, archive string, report func(string, int)) error {
	if err := s.FinishEarlierSwap(); err != nil {
		return err
	}
	if err := s.CheckUnused(); err != nil {
		return err
	}
	// With files elsewhere, swapping folders would move them back onto this disk.
	if info, err := os.Lstat(s.FilesDir()); err != nil {
		return err
	} else if !info.IsDir() {
		return errors.New("the server's files folder is a link; restore the backup by hand")
	}
	next := filepath.Join(s.Dir, server.RestoreDir)
	if err := os.RemoveAll(next); err != nil {
		return err
	}
	defer s.DropStaging(next)
	if err := s.all.NeedSpace(s.Dir, meta.Bytes, false); err != nil {
		return err
	}
	saved, records, err := unpackBackup(archive, next, meta, func(pct int) { report("Restoring", pct) })
	if err != nil {
		return err
	}

	// A backup of a running server holds that run's management settings, and
	// not yet what was saved for the next start.
	if left := saved.Unwritten(); len(left) > 0 {
		run := s.all.Installer.Program(saved.Kind)
		if err := run.ChangeSettings(filepath.Join(next, "server.properties"), left); err != nil {
			return err
		}
	}

	cfg := s.Config()
	cfg.Pending, cfg.ManagementBefore = nil, nil // they were about the old files
	// The files and everything about their version come from the backup. The
	// name, memory limit and schedule stay as they are now.
	cfg.Kind, cfg.Version, cfg.Build = saved.Kind, saved.Version, saved.Build
	cfg.JavaMajor, cfg.JVMArgs, cfg.Launch = saved.JavaMajor, saved.JVMArgs, saved.Launch
	cfg.SHA256, cfg.Installed = saved.SHA256, saved.Installed
	// A server of the other kind may have no memory limit, which Java needs.
	switch {
	case !s.all.Installer.Program(saved.Kind).Java():
		cfg.MemoryMB = 0
	case cfg.MemoryMB == 0:
		cfg.MemoryMB = max(saved.MemoryMB, 1024)
	}
	// Whether Geyser is there goes with the files; its port stays.
	cfg.Geyser = saved.Geyser
	if cfg.Geyser && cfg.BedrockPort == 0 {
		cfg.BedrockPort = saved.BedrockPort // a backup from another server
	}

	// A backup made while the server was a world of a network holds that
	// network's login settings, which must not come back to a server alone.
	if cfg.Link == nil && saved.Link != nil {
		if err := s.all.OpenRestored(s.Server, next, saved.Kind, saved.Link); err != nil {
			return err
		}
	}

	report("Swapping in the restored files", 100)
	return s.SwapFiles(next, cfg, "-files-"+meta.ID, meta.Content, records)
}

// unpackBackup unpacks a backup's files into dest and returns its panel.json,
// and its content.json if it has one.
// Nothing outside dest can be written whatever the zip contains, links are
// refused, and no more comes out than was recorded when the backup was made.
func unpackBackup(archive, dest string, meta Meta, progress func(int)) (cfg server.Config, records []byte, err error) {
	z, err := zip.OpenReader(archive)
	// Go reports unsafe names this way when asked to; we check them ourselves.
	if err != nil && !errors.Is(err, zip.ErrInsecurePath) {
		return cfg, nil, fmt.Errorf("the backup is damaged: %w", err)
	}
	defer z.Close()
	if len(z.File) > meta.Files {
		return cfg, nil, errors.New("the backup holds more files than it did when it was made")
	}

	// Everything is checked before anything is written.
	var declared uint64
	for _, f := range z.File {
		name := strings.TrimSuffix(f.Name, "/")
		if !filepath.IsLocal(name) || path.Clean(name) != name ||
			(name != "panel.json" && name != server.ContentRecord && name != NetworkRecord && name != "files" && !strings.HasPrefix(name, "files/")) {
			return cfg, nil, fmt.Errorf("the backup has an unsafe path: %q", f.Name)
		}
		if t := f.Mode().Type(); t != 0 && t != fs.ModeDir {
			return cfg, nil, fmt.Errorf("the backup holds a link or special file: %q", f.Name)
		}
		declared += f.UncompressedSize64
		if f.UncompressedSize64 > uint64(meta.Bytes) || declared > uint64(meta.Bytes) {
			return cfg, nil, errors.New("the backup is larger than it was when it was made")
		}
	}

	if err := os.Mkdir(dest, 0o700); err != nil {
		return cfg, nil, err
	}
	root, err := os.OpenRoot(dest)
	if err != nil {
		return cfg, nil, err
	}
	defer root.Close()

	left := meta.Bytes
	out := &catalog.ProgressWriter{Total: meta.Bytes, Fn: progress}
	var panel []byte
	for _, f := range z.File {
		name := strings.TrimSuffix(f.Name, "/")
		if name == "files" || name == NetworkRecord {
			continue
		}
		if f.Mode().IsDir() {
			if rel, ok := strings.CutPrefix(name, "files/"); ok {
				if err := root.MkdirAll(filepath.FromSlash(rel), 0o755); err != nil {
					return cfg, nil, err
				}
			}
			continue
		}
		in, err := f.Open()
		if err != nil {
			return cfg, nil, fmt.Errorf("the backup is damaged: %w", err)
		}
		var n int64
		if name == "panel.json" {
			panel, err = io.ReadAll(io.LimitReader(in, min(left, 1<<20)+1))
			n = int64(len(panel))
		} else if name == server.ContentRecord {
			records, err = io.ReadAll(io.LimitReader(in, min(left, 8<<20)+1))
			n = int64(len(records))
		} else {
			n, err = UnpackFile(root, filepath.FromSlash(strings.TrimPrefix(name, "files/")), f.Mode(), in, left, out)
		}
		in.Close()
		if err != nil {
			return cfg, nil, fmt.Errorf("could not unpack %s: %w", name, err)
		}
		if left -= n; left < 0 {
			return cfg, nil, errors.New("the backup is larger than it was when it was made")
		}
	}
	if err := json.Unmarshal(panel, &cfg); err != nil || cfg.Version == "" || !cfg.Installed {
		return cfg, nil, errors.New("the backup has no readable panel.json")
	}
	if cfg.Kind == "" {
		cfg.Kind = platform.KindVanilla
	}
	return cfg, records, nil
}

// UnpackFile writes one new file, copying at most one byte past limit.
func UnpackFile(root *os.Root, name string, mode fs.FileMode, in io.Reader, limit int64, progress io.Writer) (int64, error) {
	if err := root.MkdirAll(filepath.Dir(name), 0o755); err != nil {
		return 0, err
	}
	out, err := root.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode.Perm()&0o755|0o600)
	if err != nil {
		return 0, err
	}
	n, err := io.Copy(io.MultiWriter(out, progress), io.LimitReader(in, limit+1))
	if err == nil {
		err = out.Sync()
	}
	return n, errors.Join(err, out.Close())
}
