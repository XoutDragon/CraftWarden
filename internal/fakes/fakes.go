// Package fakes stands in for what a server needs, in tests: a test binary
// that calls Main is also a fake Minecraft, Bedrock server and mod loader
// installer, so process handling is tested for real without downloading the
// game. The rest answers as Mojang's and the others' websites do.
package fakes

import (
	"os"
	"testing"
	"time"
)

// Main runs the tests, or the fake program that this was started as. others
// each run a fake of their own if they were meant, and say so.
func Main(m *testing.M) {
	if len(os.Args) == 4 && os.Args[1] == "-jar" && os.Args[3] == "--installServer" {
		os.Exit(installer(os.Args[2]))
	}
	// The Bedrock program is started without arguments.
	if os.Getenv("FAKE_BEDROCK") == "1" && len(os.Args) == 1 {
		bedrock()
		return
	}
	if mode := os.Getenv("FAKE_PLUGIN"); mode != "" {
		plugin(mode)
		return
	}
	if os.Getenv("FAKE_MINECRAFT") == "1" {
		minecraft()
		return
	}
	os.Exit(m.Run())
}

// Must ends the test on an error.
func Must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// WaitFor waits a few seconds for something to become true.
func WaitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatalf("timed out waiting for %s", what)
}
