package backup

// Restoring a backup that is in a destination: it is downloaded and checked,
// then restored like any other.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"slices"

	"craftwarden/internal/apierr"
	"craftwarden/internal/catalog"
	"craftwarden/internal/server"
)

// RestoreSource says where to take a backup from.
type RestoreSource struct {
	Destination string // "" or localPlace is this computer
	// For a backup this panel has no record of, such as one made by a computer
	// that was lost: whose it is, and that the person accepts what that means.
	Panel, Server string
	Confirm       bool
}

const unknownBackupWarning = "this panel has no record of that backup, so it can't tell whether it was changed; " +
	"anyone able to change that folder could run programs on this computer. Confirm to restore it anyway"

// RestoreFrom replaces the server's files with a backup from a destination.
func (s *Server) RestoreFrom(id string, from RestoreSource) error {
	if from.Destination == "" || from.Destination == localPlace {
		return s.Restore(id)
	}
	if !backupIDRE.MatchString(id) {
		return apierr.New(404, "backup not found")
	}
	d, panel, err := s.all.destination(from.Destination)
	if err != nil {
		return err
	}
	p := s.all.openPlace(d)
	s.loadBackups()

	var meta Meta
	dir := destDir(panel, s.ID())
	if from.Panel == "" && from.Server == "" {
		s.mu.Lock()
		i := slices.IndexFunc(s.ledger.Copies, func(c sentCopy) bool {
			return c.Place == d.Marker && c.Meta.ID == id && !c.Removing
		})
		if i >= 0 {
			meta = s.ledger.Copies[i].Meta
		}
		s.mu.Unlock()
		if i < 0 {
			return apierr.New(404, "backup not found")
		}
	} else {
		if !panelIDRE.MatchString(from.Panel) || !serverIDRE.MatchString(from.Server) {
			return apierr.New(404, "backup not found")
		}
		if !from.Confirm {
			return apierr.Conflict(unknownBackupWarning)
		}
		dir = destDir(from.Panel, from.Server)
		entries, err := p.list(dir)
		if err != nil {
			return apierr.Conflict(plainError(err))
		}
		size, ok := completeCopies(entries)[id]
		if !ok {
			return apierr.New(404, "backup not found")
		}
		rec, err := copyRecord(s.all.Ctx, p, dir, id, size)
		if err != nil {
			return apierr.Conflict("that backup's record can't be read: " + plainError(err))
		}
		meta = rec.Meta
	}

	defer s.all.Hub.Notify()
	ctx, cancel := context.WithCancel(s.all.Ctx)
	work := func(report func(string, int)) error {
		defer cancel()
		defer s.hold(meta.ID)() // not deleted from under the download
		file, err := s.download(ctx, p, dir, meta, func(pct int) { report("Downloading the backup", pct) })
		s.mu.Lock()
		s.cancelFetch = nil
		cancelled := ctx.Err() != nil
		s.mu.Unlock()
		if file != "" {
			defer os.Remove(file)
		}
		if cancelled {
			return errors.New("the restore was cancelled and the files were left as they were")
		}
		if err != nil {
			return s.JobError("the backup could not be downloaded and the files were left as they were",
				errors.New(plainError(err)))
		}
		return s.restoreJob(meta, file, report)
	}
	err = s.Hold(func(h server.Held) error {
		if !server.Stopped(h.Look().State) {
			return apierr.Conflict("stop the server before restoring a backup")
		}
		// Held until it is noted, so the work can't have finished with it before.
		s.mu.Lock()
		defer s.mu.Unlock()
		if err := h.Start(server.Work{Kind: server.JobRestore, Step: "Downloading the backup", Settles: true, Do: work}); err != nil {
			return err
		}
		s.cancelFetch = cancel
		return nil
	})
	if err != nil {
		cancel()
	}
	return err
}

// CancelRestore gives up on a restore that is still downloading.
func (s *Server) CancelRestore() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cancelFetch == nil {
		return apierr.Conflict("there is no download to cancel")
	}
	s.cancelFetch()
	return nil
}

// download fetches a copy to this computer, reading no further than the size
// recorded for it, and refuses one that doesn't match.
func (s *Server) download(ctx context.Context, p place, dir string, meta Meta, progress func(int)) (file string, err error) {
	if err := os.MkdirAll(s.backupDir(), 0o700); err != nil {
		return "", err
	}
	// Room for the download and for unpacking it.
	if err := s.all.NeedSpace(s.backupDir(), meta.ZipSize+meta.Bytes, false); err != nil {
		return "", err
	}
	in, err := p.open(ctx, dir, meta.ID+".zip")
	if err != nil {
		return "", err
	}
	defer in.Close()
	// A .part file, which a restart of the panel clears away.
	out, err := os.CreateTemp(s.backupDir(), "download-*.part")
	if err != nil {
		return "", err
	}
	file = out.Name()
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(out, h, &catalog.ProgressWriter{Total: meta.ZipSize, Fn: progress}),
		ctxReader{ctx, io.LimitReader(in, meta.ZipSize+1)})
	if err = errors.Join(err, out.Close()); err != nil {
		return file, err
	}
	if n != meta.ZipSize || hex.EncodeToString(h.Sum(nil)) != meta.SHA256 {
		return file, errors.New("it does not match the backup that was made")
	}
	return file, nil
}
