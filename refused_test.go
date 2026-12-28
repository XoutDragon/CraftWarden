//go:build unix

package main

// Two saves in a row that both fail, which takes a pipe that a write waits for.

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"craftwarden/internal/content"
	"craftwarden/internal/paneltest"
	"craftwarden/internal/platform"
	"craftwarden/internal/server"
)

func TestGeyserOffRefusedTwice(t *testing.T) {
	m, s := testServer(t)
	change(t, s, func(c *server.Config) { c.Kind, c.Geyser, c.BedrockPort = platform.KindPaper, true, 19140 })
	must(t, os.MkdirAll(filepath.Join(s.FilesDir(), "plugins"), 0o755))
	write(t, s, "plugins/Geyser-Spigot.jar", "g")
	must(t, modsOf(s).WritePackRecords(nil, map[string]content.Record{"Geyser-Spigot.jar": {File: "Geyser-Spigot.jar", Source: content.SourceGeyser, ProjectID: "geyser"}}))
	panel := filepath.Join(s.Dir, "panel.json")
	wait := paneltest.Saved(panel)
	done := paneltest.FailsThen(t, s.RecordPath(), func() { wait(); must(t, os.Mkdir(panel+".tmp", 0o700)) })
	if err := modsOf(s).SetGeyser(t.Context(), false); err == nil {
		t.Fatal("saved to a pipe")
	}
	<-done
	os.Remove(s.RecordPath() + ".tmp")
	os.Remove(panel + ".tmp")
	if read(t, s, "plugins/Geyser-Spigot.jar") != "g" {
		t.Error("Geyser is gone")
	}
	must(t, s.Update("Renamed", 1024))
	if !s.Config().Geyser || !loadedAgain(t, m).Config().Geyser {
		t.Error("the switch says off, with Geyser still in place")
	}
}

// loadedAgain is the server as another panel finds it on its next start.
func loadedAgain(t *testing.T, m *app) *server.Server {
	t.Helper()
	again, err := openApp(m.DataDir)
	must(t, err)
	t.Cleanup(func() { again.Close(time.Second) })
	return again.Get("abc")
}
