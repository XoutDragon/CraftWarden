package server

import (
	"os"
	"path/filepath"
	"testing"

	"craftwarden/internal/fakes"
)

// Only a folder that was still being made goes when the panel starts.
func TestHalfMadeServers(t *testing.T) {
	for name, c := range map[string]struct {
		files []string
		stays bool
	}{
		"half made":        {[]string{makingFile}, false},
		"made":             {[]string{makingFile, "panel.json"}, true},
		"barely begun":     {nil, false},
		"someone's folder": {[]string{"notes.txt"}, true},
	} {
		dir := filepath.Join(t.TempDir(), "a")
		fakes.Must(t, os.MkdirAll(dir, 0o700))
		for _, file := range c.files {
			fakes.Must(t, os.WriteFile(filepath.Join(dir, file), nil, 0o600))
		}
		if removeHalfMade(dir) == c.stays {
			t.Error(name)
		}
		if _, err := os.Stat(dir); (err == nil) != c.stays {
			t.Errorf("%s: %v", name, err)
		}
		if _, err := os.Stat(filepath.Join(dir, makingFile)); err == nil {
			t.Errorf("%s: still marked", name)
		}
	}
}
