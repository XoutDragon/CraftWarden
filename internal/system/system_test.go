package system

import (
	"crypto/sha256"
	"os"
	"testing"
	"time"
)

// Real figures from whichever system the tests run on.
func TestUsage(t *testing.T) {
	if total := TotalMemoryMB(); total < 256 {
		t.Fatalf("total memory is %d MB", total)
	}
	before, rss, ok := ProcessUsage(os.Getpid())
	if !ok || rss < 1<<20 {
		t.Fatalf("usage: %v %d %v", before, rss, ok)
	}
	for start, n := time.Now(), 0; time.Since(start) < 300*time.Millisecond; n++ {
		_ = sha256.Sum256([]byte{byte(n)})
	}
	after, _, ok := ProcessUsage(os.Getpid())
	// Other tests don't run alongside, but a busy machine may give us less.
	if used := after - before; !ok || used < 50*time.Millisecond || used > time.Minute {
		t.Fatalf("300 ms of work counted as %v", used)
	}
}

func TestOnlyOnePanelPerFolder(t *testing.T) {
	dir := t.TempDir()
	unlock, err := LockData(dir)
	if err != nil {
		t.Fatal(err)
	}
	if again, err := LockData(dir); err == nil {
		again()
		t.Fatal("locked twice")
	}
	unlock()
	unlock, err = LockData(dir)
	if err != nil {
		t.Fatal(err)
	}
	unlock()
}
