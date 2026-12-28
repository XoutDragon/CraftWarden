package server

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"craftwarden/internal/platform"
)

func TestLifecycle(t *testing.T) {
	m, s := testServer(t)
	if s.Start() == nil {
		t.Fatal("started without the EULA")
	}
	must(t, s.AcceptEULA())
	must(t, s.Start())
	waitState(t, s, StateRunning)
	if s.Start() == nil {
		t.Fatal("started twice")
	}
	if m.Delete("abc") == nil {
		t.Fatal("deleted while running")
	}

	must(t, s.Command("Steve joined the game"))
	waitFor(t, "player", func() bool { return reflect.DeepEqual(s.View().Players, []string{"Steve"}) })
	must(t, s.Command("<Steve> Alex joined the game")) // chat, not a real join
	must(t, s.Command("Steve left the game"))
	waitFor(t, "empty player list", func() bool { return len(s.View().Players) == 0 })
	must(t, s.Command("\x1b[93mAlex joined the game\x1b[0m")) // as Paper prints it
	waitFor(t, "coloured join", func() bool { return reflect.DeepEqual(s.View().Players, []string{"Alex"}) })
	must(t, s.Command("\x1b[93mAlex left the game\x1b[0m"))
	waitFor(t, "coloured leave", func() bool { return len(s.View().Players) == 0 })

	first := s.View().StartedAt
	must(t, s.Stop(true))
	waitFor(t, "restart", func() bool { v := s.View(); return v.State == StateRunning && v.StartedAt.After(*first) })

	must(t, s.Command("crash"))
	waitState(t, s, StateCrashed)
	must(t, s.Start())
	waitState(t, s, StateRunning)
	must(t, s.Command("hang"))
	must(t, s.Stop(false))
	must(t, s.Kill())
	waitState(t, s, StateStopped)

	must(t, m.Delete("abc"))
	if trash, _ := filepath.Glob(filepath.Join(m.DataDir, "trash", "*-abc", "files")); len(trash) != 1 {
		t.Fatal("deleted server is not in the trash")
	}
}

func TestReload(t *testing.T) {
	m, _ := testServer(t)
	again, err := openApp(m.DataDir)
	must(t, err)
	if v := again.Views(); len(v) != 1 || v[0].Name != "Test" || v[0].Port != 45871 || v[0].State != StateStopped {
		t.Fatalf("unexpected servers after reload: %+v", v)
	}
}

func TestLogBuffer(t *testing.T) {
	_, s := testServer(t)
	for i := range maxLines + 10 {
		s.AddLine(fmt.Sprint(i))
	}
	lines, next := s.LinesFrom(0)
	if len(lines) != maxLines || lines[0] != "10" {
		t.Fatalf("got %d lines from %s", len(lines), lines[0])
	}
	s.AddLine("new")
	if lines, _ = s.LinesFrom(next); !reflect.DeepEqual(lines, []string{"new"}) {
		t.Fatalf("got %q", lines)
	}
}

func TestUnreadCommandsDoNotBlock(t *testing.T) {
	_, s := testServer(t)
	must(t, s.AcceptEULA())
	must(t, s.Start())
	waitState(t, s, StateRunning)
	if s.Command(strings.Repeat("x", maxCommand+1)) == nil {
		t.Fatal("an oversized command was accepted")
	}
	must(t, s.Command("hang")) // stops reading its input

	done := make(chan error, 1)
	go func() {
		var err error
		for i := 0; i < 1000 && err == nil; i++ {
			err = s.Command(strings.Repeat("x", maxCommand))
		}
		if err == nil {
			err = fmt.Errorf("commands piled up without limit")
		} else {
			err = nil
		}
		s.View()
		if err == nil {
			err = s.Stop(false) // still room to ask, which offers force stop
		}
		done <- err
	}()
	select {
	case err := <-done:
		must(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("a command blocked")
	}
	must(t, s.Kill())
	waitState(t, s, StateStopped)
}

// A server that is held for a slow change keeps nobody from the others, nor
// from the list.
func TestOneSlowServer(t *testing.T) {
	m, s := testServer(t)
	m.Place(Config{ID: "other", Name: "Other", Kind: platform.KindPaper, Version: "1.21"})
	s.mu.Lock()
	defer s.mu.Unlock()
	got := make(chan int)
	go func() {
		n := len(m.All())
		m.Get("other")
		got <- n
	}()
	select {
	case n := <-got:
		if n != 2 {
			t.Errorf("%d servers", n)
		}
	case <-time.After(5 * time.Second):
		t.Error("looking up another server waits for the held one")
	}
}

// An abandoned record must never be read as a finished swap: it has to go
// before files.restore does.
func TestUndoRemovesTheRecordFirst(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root can remove anything")
	}
	m, s := testServer(t)
	next := filepath.Join(s.Dir, RestoreDir)
	must(t, os.MkdirAll(filepath.Join(next, "stuck"), 0o700))
	must(t, os.WriteFile(filepath.Join(next, "stuck", "file"), nil, 0o600))
	must(t, os.Chmod(filepath.Join(next, "stuck"), 0o500))
	t.Cleanup(func() { os.Chmod(filepath.Join(next, "stuck"), 0o700) })
	b, _ := json.Marshal(restoreState{Config: s.cfg, Trash: "old-files"})
	must(t, os.WriteFile(filepath.Join(s.Dir, RestoreRecord), b, 0o600))
	if m.recoverRestore(s.Dir) == nil {
		t.Skip("could not make the removal fail")
	}
	if _, err := os.Stat(filepath.Join(s.Dir, RestoreRecord)); err == nil {
		t.Fatal("the record outlived a part of files.restore")
	}
}

func TestCommandsThatChangeSaving(t *testing.T) {
	for command, want := range map[string]bool{
		"save-on": true, "save-all flush": true, "minecraft:save-off": true, "execute as @a run save-on": true,
		"say save-on soon": false, "list": false,
	} {
		if changesSaving(command) != want {
			t.Errorf("%q: want %v", command, want)
		}
	}
}
