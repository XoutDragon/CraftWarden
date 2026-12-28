package server

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"craftwarden/internal/fakes"
)

// A mod can write anything where the picture belongs.
func TestPictureFromAMod(t *testing.T) {
	_, s := testServer(t)
	secret := filepath.Join(t.TempDir(), "secret.png")
	must(t, os.WriteFile(secret, []byte(fakes.PNG(t, 64, 64)), 0o600))
	path := s.iconPath()
	for name, make := range map[string]func() error{
		"a link":        func() error { return os.Symlink(secret, path) },
		"a folder":      func() error { return os.Mkdir(path, 0o700) },
		"another file":  func() error { return os.WriteFile(path, []byte("password"), 0o600) },
		"a huge one":    func() error { return os.WriteFile(path, []byte(fakes.PNG(t, 2000, 2000)), 0o600) },
		"far too large": func() error { return os.WriteFile(path, bytes.Repeat([]byte("x"), maxIconBytes+1), 0o600) },
	} {
		if err := make(); err != nil {
			t.Logf("%s: %v", name, err) // Windows may not allow links
			continue
		}
		if _, err := ReadIcon(path); err == nil {
			t.Errorf("%s was sent", name)
		}
		must(t, os.RemoveAll(path))
	}
	must(t, os.WriteFile(path, []byte(fakes.PNG(t, 64, 64)), 0o600))
	if _, err := ReadIcon(path); err != nil {
		t.Error(err)
	}
}
