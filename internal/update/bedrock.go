package update

// Updating a Bedrock server: the program is replaced, and the worlds and the
// owner's settings stay. Players' games update by themselves and can't join an
// old server, so this can't wait for safe updates of the other kinds.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"time"

	"craftwarden/internal/apierr"
	"craftwarden/internal/backup"
	"craftwarden/internal/platform"
	"craftwarden/internal/server"
)

// BedrockUpdate is what GET /api/servers/{id}/bedrock-update answers.
type BedrockUpdate struct {
	Current string `json:"current"`
	Latest  string `json:"latest"`
	Newer   bool   `json:"newer"`
}

func (s *Server) bedrockPlatform() (*platform.BedrockServer, string, error) {
	cfg := s.Config()
	b, ok := s.all.Installer.Program(cfg.Kind).(*platform.BedrockServer)
	if !ok {
		return nil, "", apierr.Conflict("only Bedrock servers are updated this way")
	}
	return b, cfg.Version, nil
}

func newerVersion(a, b string) bool {
	return slices.Compare(platform.Numbers(a), platform.Numbers(b)) > 0
}

func (s *Server) BedrockUpdate(ctx context.Context) (BedrockUpdate, error) {
	b, current, err := s.bedrockPlatform()
	if err != nil {
		return BedrockUpdate{}, err
	}
	latest, _, err := b.Latest(ctx)
	if err != nil {
		return BedrockUpdate{}, apierr.New(502, err.Error())
	}
	return BedrockUpdate{Current: current, Latest: latest, Newer: newerVersion(latest, current)}, nil
}

// StartBedrockUpdate updates a stopped server in the background.
func (s *Server) StartBedrockUpdate() error {
	b, _, err := s.bedrockPlatform()
	if err != nil {
		return err
	}
	defer s.all.Hub.Notify()
	work := func(report func(string, int)) error {
		if err := s.updateBedrock(b, report); err != nil {
			if _, moved := errors.AsType[server.UnfinishedError](err); moved {
				return s.JobError("the update stopped partway", err)
			}
			return s.JobError("the update failed and the files were left as they were", err)
		}
		return nil
	}
	return s.Hold(func(h server.Held) error {
		if !server.Stopped(h.Look().State) {
			return apierr.Conflict("stop the server before updating it")
		}
		return h.Start(server.Work{Kind: server.JobUpdate, Step: "Looking for a newer version", Settles: true, Do: work})
	})
}

// updateBedrock builds the new server beside the old one, and swaps them as a
// restore does, so a panel that stops partway finishes or undoes it.
func (s *Server) updateBedrock(b *platform.BedrockServer, report func(string, int)) error {
	if err := s.FinishEarlierSwap(); err != nil {
		return err
	}
	cfg := s.Config()
	latest, address, err := b.Latest(s.all.Ctx)
	if err != nil {
		return err
	}
	if !newerVersion(latest, cfg.Version) {
		return errors.New("this is already the newest version")
	}
	next := filepath.Join(s.Dir, server.RestoreDir)
	if err := os.RemoveAll(next); err != nil {
		return err
	}
	defer s.DropStaging(next)
	// The download and the unpacked program, before the worlds.
	if err := s.all.NeedSpace(s.Dir, 1<<30, false); err != nil {
		return err
	}
	if err := os.Mkdir(next, 0o700); err != nil {
		return err
	}
	sum, err := b.Fetch(s.all.Ctx, latest, address, next, report)
	if err != nil {
		return err
	}
	meta, err := s.all.backups.Of(s.Server).MakeBackup(backup.ReasonUpdate, report)
	if err != nil {
		return fmt.Errorf("the backup before updating failed: %w", err)
	}
	report("Copying the worlds and settings", 0)
	if err := s.copyKept(next); err != nil {
		return err
	}
	cfg.Version, cfg.SHA256 = latest, sum
	return s.SwapFiles(next, cfg, "-files-before-"+meta.ID, false, nil)
}

// copyKept copies the owner's files from the server into dest. The old ones
// stay where they are until the swap.
func (s *Server) copyKept(dest string) error {
	from, err := os.OpenRoot(s.FilesDir())
	if err != nil {
		return err
	}
	defer from.Close()
	entries, total, err := backup.ScanFiles(from, []string{"worlds"})
	if err != nil {
		return err
	}
	kept := func(name string) bool {
		if slices.Contains(platform.BedrockKeptFiles, name) {
			return true
		}
		return slices.ContainsFunc(platform.BedrockKeptFolders, func(f string) bool {
			return name == f || len(name) > len(f) && name[:len(f)+1] == f+"/"
		})
	}
	if err := s.all.NeedSpace(s.Dir, total, false); err != nil {
		return err
	}
	to, err := os.OpenRoot(dest)
	if err != nil {
		return err
	}
	defer to.Close()
	for _, e := range entries {
		if !kept(e.Name) {
			continue
		}
		name := filepath.FromSlash(e.Name)
		if e.Dir {
			if err := to.MkdirAll(name, 0o755); err != nil {
				return err
			}
			continue
		}
		if err := s.copyOne(from, to, name, e.Mod); err != nil {
			return fmt.Errorf("could not copy %s: %w", e.Name, err)
		}
	}
	return nil
}

func (s *Server) copyOne(from, to *os.Root, name string, mod time.Time) error {
	in, err := from.Open(name)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer in.Close()
	if err := to.MkdirAll(filepath.Dir(name), 0o755); err != nil {
		return err
	}
	out, err := to.OpenFile(name, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	_, err = s.all.backups.CopyFile(out, io.Reader(in))
	if err == nil {
		err = out.Sync()
	}
	if err = errors.Join(err, out.Close()); err != nil {
		return err
	}
	return to.Chtimes(name, mod, mod)
}
