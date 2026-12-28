package server

// A panel that is killed leaves Minecraft running, and the next one would take
// that server for stopped. Before its files are copied as they are, or moved,
// two things are checked: the process we noted when we started it, and the lock
// Minecraft 1.17 and newer hold on each world, which also catches a server
// started some other way.

import (
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"craftwarden/internal/apierr"
	"craftwarden/internal/system"
)

const pidFile = "run.pid"

// noteProcess records which process is running this server.
func (s *Server) noteProcess(pid int) {
	id, ok := system.ProcessIdentity(pid)
	if !ok {
		return // it has already gone
	}
	if err := system.WriteFileAtomic(filepath.Join(s.Dir, pidFile), []byte(strconv.Itoa(pid)+" "+id)); err != nil {
		log.Print(err)
	}
}

func (s *Server) forgetProcess() { os.Remove(filepath.Join(s.Dir, pidFile)) }

// lockedNow takes a lock that can't be looked at for none.
func lockedNow(file string) bool {
	locked, err := system.FileLocked(file)
	return err == nil && locked
}

// CheckUnused refuses if something outside this panel is running the server. It
// is only meaningful while the panel itself is not.
func (s *Server) CheckUnused() error {
	if b, err := os.ReadFile(filepath.Join(s.Dir, pidFile)); err == nil {
		number, id, _ := strings.Cut(string(b), " ")
		if pid, err := strconv.Atoi(number); err == nil {
			if now, ok := system.ProcessIdentity(pid); ok && now == id {
				return apierr.Conflict(fmt.Sprintf("Minecraft is still running from before CraftWarden was restarted (process %d); "+
					"end that process or restart the computer, then try again", pid))
			}
		}
	}
	locked := ""
	err := filepath.WalkDir(s.FilesDir(), func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil // a backup or restore reports what can't be read
		}
		// Java's lock is session.lock; Bedrock's database has a LOCK file.
		java := d.Name() == "session.lock"
		bedrock := d.Name() == "LOCK" && filepath.Base(filepath.Dir(p)) == "db"
		if (java || bedrock) && d.Type().IsRegular() && lockedNow(p) {
			locked = filepath.Base(filepath.Dir(p))
			if bedrock {
				locked = filepath.Base(filepath.Dir(filepath.Dir(p)))
			}
			return filepath.SkipAll
		}
		return nil
	})
	if err != nil {
		return err
	}
	if locked != "" {
		return apierr.Conflict("another program, likely Minecraft, is using the world " + locked +
			"; close it or restart the computer, then try again")
	}
	return nil
}
