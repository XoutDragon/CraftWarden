package server

// How much of the disk each server takes.

import (
	"io/fs"
	"path/filepath"
	"sync"
	"time"

	"craftwarden/internal/auth"
)

// sizeAge is how old a size may be before it is worked out again.
const sizeAge = 5 * time.Minute

type folderSize struct {
	bytes int64
	until time.Time // when it is out of date
}

type sizes struct {
	mu        sync.Mutex
	known     map[string]folderSize // by server
	measuring bool
}

// Storage is the disk as the page of all servers shows it.
type Storage struct {
	Servers   map[string]int64 `json:"servers"`   // MB by server; none yet for one being measured for the first time
	Measuring bool             `json:"measuring"` // there will be more soon
	FreeMB    int64            `json:"freeMB"`
	TotalMB   int64            `json:"totalMB"` // 0 if unknown
}

// Storage answers with what is known, and measures the rest meanwhile. Nothing
// is read while nobody asks, and one folder at a time when somebody does.
func (m *Manager) Storage(user auth.Principal) Storage {
	out := Storage{Servers: map[string]int64{}}
	if free, total, ok := m.DiskSpace(m.DataDir); ok {
		out.FreeMB, out.TotalMB = free>>20, total>>20
	}
	var old []*Server
	now := time.Now()
	m.sizes.mu.Lock()
	defer m.sizes.mu.Unlock()
	there := map[string]folderSize{}
	for _, s := range m.All() {
		size, ok := m.sizes.known[s.ID()]
		if ok {
			there[s.ID()] = size
		}
		if !ok || now.After(size.until) {
			old = append(old, s)
		}
		if ok && user.Allows(s.ID()) {
			out.Servers[s.ID()] = size.bytes >> 20
		}
	}
	m.sizes.known = there // without those deleted since
	if len(old) > 0 && !m.sizes.measuring {
		m.sizes.measuring = true
		go m.measure(old)
	}
	out.Measuring = m.sizes.measuring
	return out
}

func (m *Manager) measure(servers []*Server) {
	for _, s := range servers {
		began := time.Now()
		var bytes int64
		_ = filepath.WalkDir(s.Dir, func(_ string, d fs.DirEntry, err error) error {
			if m.Ctx.Err() != nil {
				return fs.SkipAll
			}
			// What went away meanwhile, or can't be read, is left out.
			if err != nil || !d.Type().IsRegular() {
				return nil
			}
			if info, err := d.Info(); err == nil {
				bytes += info.Size()
			}
			return nil
		})
		if m.Ctx.Err() != nil {
			break
		}
		// A folder that takes long to read is read less often.
		took := time.Since(began)
		m.sizes.mu.Lock()
		m.sizes.known[s.ID()] = folderSize{bytes, time.Now().Add(max(sizeAge, 50*took))}
		m.sizes.mu.Unlock()
	}
	m.sizes.mu.Lock()
	m.sizes.measuring = false
	m.sizes.mu.Unlock()
}
