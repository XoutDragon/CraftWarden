package server

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"craftwarden/internal/auth"
)

func TestStorage(t *testing.T) {
	m, err := NewManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	m.DiskSpace = func(string) (int64, int64, bool) { return 3 << 20, 10 << 20, true }
	for id, mb := range map[string]int{"aaa": 2, "bbb": 1} {
		s := &Server{m: m, Dir: filepath.Join(m.DataDir, "servers", id)}
		if err := os.MkdirAll(filepath.Join(s.FilesDir(), "world"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(s.FilesDir(), "world", "r.mca"), make([]byte, mb<<20), 0o600); err != nil {
			t.Fatal(err)
		}
		m.servers[id] = s
	}
	admin := auth.Principal{}
	measured := func() Storage {
		for range 500 {
			if v := m.Storage(admin); !v.Measuring {
				return v
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatal("still measuring")
		return Storage{}
	}
	v := measured()
	if v.Servers["aaa"] != 2 || v.Servers["bbb"] != 1 || v.FreeMB != 3 || v.TotalMB != 10 {
		t.Errorf("got %+v", v)
	}
	// Someone who may see one server learns nothing of the other.
	if v := m.Storage(auth.Principal{Servers: []string{"bbb"}}); len(v.Servers) != 1 || v.Servers["bbb"] != 1 {
		t.Errorf("got %+v", v)
	}
	// It is not measured again for each request, and a deleted one is forgotten.
	delete(m.servers, "aaa")
	if v := m.Storage(admin); v.Measuring || len(v.Servers) != 1 {
		t.Errorf("got %+v", v)
	}
}
