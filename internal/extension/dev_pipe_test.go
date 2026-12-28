//go:build unix

package extension

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// A pipe where a package or the folder should be is refused, not waited on. It
// is swapped in while loads run, to catch one between looking and opening.
func TestPluginDevelopmentPipes(t *testing.T) {
	dir := t.TempDir()
	folder := filepath.Join(dir, "packages")
	must(t, os.Mkdir(folder, 0o700))
	file := filepath.Join(folder, "x.cwplugin")
	prompt := func(what string) {
		t.Helper()
		done := make(chan struct{})
		go func() {
			defer close(done)
			if f, err := openPackage(folder, "x.cwplugin"); err == nil {
				if info, err := f.Stat(); err != nil || !info.Mode().IsRegular() {
					t.Error("opened something that is not a file")
				}
				f.Close()
			}
		}()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("waited on a pipe:", what)
		}
	}
	regular, pipe := filepath.Join(dir, "regular"), filepath.Join(dir, "pipe")
	must(t, os.WriteFile(regular, []byte("zip"), 0o600))
	must(t, syscall.Mkfifo(pipe, 0o600))
	stop, swapped := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(swapped)
		for {
			select {
			case <-stop:
				return
			default:
			}
			for _, from := range []string{regular, pipe} {
				_ = os.Link(from, file+".t")
				_ = os.Rename(file+".t", file)
			}
		}
	}()
	for range 3000 {
		prompt("the file")
	}
	close(stop)
	<-swapped

	must(t, os.RemoveAll(folder))
	must(t, syscall.Mkfifo(folder, 0o600))
	prompt("the folder")
}
