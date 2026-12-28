//go:build unix

package paneltest

import (
	"io"
	"os"
	"syscall"
	"testing"
	"time"

	"craftwarden/internal/fakes"
)

// FailsThen makes the next write of path+".tmp" fail, and runs then just before
// it does: a FIFO holds the writer until someone reads.
func FailsThen(t *testing.T, path string, then func()) (done chan struct{}) {
	t.Helper()
	fifo := path + ".tmp"
	fakes.Must(t, syscall.Mkfifo(fifo, 0o600))
	done = make(chan struct{})
	go func() {
		defer close(done)
		then()
		r, err := os.OpenFile(fifo, os.O_RDONLY, 0) // waits for the writer
		if err != nil {
			t.Error(err)
			return
		}
		io.Copy(io.Discard, r)
		r.Close()
	}()
	return done
}

// Saved gives a function that waits until panel.json is written once more.
func Saved(path string) func() {
	was, _ := os.ReadFile(path)
	return func() {
		for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(time.Millisecond) {
			if now, err := os.ReadFile(path); err == nil && string(now) != string(was) {
				return
			}
		}
	}
}
