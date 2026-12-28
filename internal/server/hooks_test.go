package server

import (
	"errors"
	"os"
	"testing"
	"time"
)

// The servers work without any feature connected to them.
func TestServersWithoutFeatures(t *testing.T) {
	made, _ := testServer(t)
	m, err := NewManager(made.DataDir)
	must(t, err)
	must(t, m.Load())
	t.Cleanup(func() { m.StopAll(time.Now().Add(5 * time.Second)) })
	m.FindJava = func(int) (string, error) { return os.Executable() }
	s := m.Get("abc")
	if s == nil || s.View().Network != "abc" {
		t.Fatal("the server was not read")
	}
	must(t, s.AcceptEULA())
	must(t, s.Start())
	waitState(t, s, StateRunning)
	must(t, s.Stop(false))
	waitState(t, s, StateStopped)
	if _, err := m.Hooks.CreateFromPack(t.Context(), "Pack", PackChoice{}, 1024); err == nil {
		t.Fatal("a modpack was accepted with nothing to install it")
	}
	must(t, m.Delete("abc"))
}

// Every hook that can refuse a start or a deletion does, and changes nothing.
func TestHooksRefuse(t *testing.T) {
	made, _ := testServer(t)
	m, err := NewManager(made.DataDir)
	must(t, err)
	no := errors.New("no")
	refusing := ""
	refuse := func(hook string) error {
		if hook == refusing {
			return no
		}
		return nil
	}
	m.Hooks.MayStart = func(*Server) error { return refuse("MayStart") }
	m.Hooks.Login = func(_ *Server, _ Config, port int) (int, []string, error) { return port, nil, refuse("Login") }
	m.Hooks.BeforeStart = func(*Server, Config) error { return refuse("BeforeStart") }
	m.Hooks.Delete = func(_ string, remove func() error) error {
		if err := refuse("Delete"); err != nil {
			return err
		}
		return remove()
	}
	must(t, m.Load())
	t.Cleanup(func() { m.StopAll(time.Now().Add(5 * time.Second)) })
	m.FindJava = func(int) (string, error) { return os.Executable() }
	s := m.Get("abc")
	must(t, s.AcceptEULA())
	for _, refusing = range []string{"MayStart", "Login", "BeforeStart"} {
		err := s.Start()
		if up, state := s.Running(); !errors.Is(err, no) || up || state == StateStarting || state == StateRunning {
			t.Fatalf("%s: %v, running %v, %s", refusing, err, up, state)
		}
	}
	refusing = "Delete"
	if err := m.Delete("abc"); !errors.Is(err, no) || m.Get("abc") == nil {
		t.Fatalf("deleted all the same: %v", err)
	}
	refusing = ""
	must(t, s.Start())
	waitState(t, s, StateRunning)
}
