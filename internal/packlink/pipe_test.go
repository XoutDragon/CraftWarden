//go:build unix

package packlink

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"craftwarden/internal/platform"
)

// Opening a named pipe would wait for a writer that never comes.
func TestPackLinkNamedPipe(t *testing.T) {
	_, s, f, p := packSetup(t, platform.KindFabric)
	_, code := p.enable(t)
	dir := filepath.Join(s.FilesDir(), platform.ContentMods)
	must(t, os.MkdirAll(dir, 0o755))
	must(t, syscall.Mkfifo(filepath.Join(dir, "pipe"), 0o600))
	must(t, os.Symlink("pipe", filepath.Join(dir, "x.jar")))
	start := time.Now()
	if info := p.public(t, code); !info.Updating || time.Since(start) > 3*time.Second {
		t.Fatalf("%+v after %v", info, time.Since(start))
	}
	must(t, os.Remove(filepath.Join(dir, "x.jar")))
	publishMod(t, f, s, "good", nil)
	if info := p.public(t, code); !info.Pack {
		t.Fatalf("%+v", info)
	}
}
