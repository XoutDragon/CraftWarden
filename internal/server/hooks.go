package server

import (
	"context"
	"errors"

	"craftwarden/internal/platform"
	"craftwarden/pluginkit"
)

// Hooks are what the features do at set moments in a server's life. The server
// code knows nothing of the features: main.go fills these in before any server
// is loaded, and one it leaves out does nothing.
//
// "Held" below means that the server's lock is taken while the hook runs, so
// it may not ask anything of that server.
//
// The order in which locks are taken is always the same: the networks' change
// lock, the extensions' lock on what is installed, a feature's lock on
// everything of its kind, the list of servers (Manager.mu), one server
// (Server.mu), and last what a feature keeps about that server.
type Hooks struct {
	// NetworkOf names the network a server is in, which extensions are
	// installed on. It is asked with any lock held, so it takes none of these.
	NetworkOf func(server string) string

	// Recover finishes or undoes what was left halfway in a server's files, and
	// says with SetStuck if it can't. It runs before the settings are read as
	// the panel starts, and before a start of a server that is stuck. Not held.
	Recover func(s *Server) error
	// Loading runs as the panel starts, once a server's settings are read and
	// before its files are looked at. Nothing else uses the server yet.
	Loading func(s *Server)
	// Saved is told the settings each time they are read or saved. Held.
	Saved func(id string, cfg Config)

	// MayStart can refuse a start before anything is done for it. Not held.
	MayStart func(s *Server) error
	// Login prepares who can join. It returns the port the server will listen
	// on, and its environment if it needs its own, or refuses the start. Not
	// held; the server counts as starting.
	Login func(s *Server, cfg Config, port int) (int, []string, error)
	// BeforeStart is the last to prepare a start or refuse it, after the port
	// was found free. Not held; the server counts as starting.
	BeforeStart func(s *Server, cfg Config) error

	// Events hears what happens on a server, console lines included, in order.
	// Not held.
	Events func(server string, events ...pluginkit.Event)
	// Describe adds to a server's description. Not held.
	Describe func(s *Server, v *View)

	// CreateFromPack makes a server from the modpack chosen.
	CreateFromPack func(ctx context.Context, name string, choice PackChoice, memoryMB int) (View, error)
	// CreateImported makes a server from one that was brought from elsewhere and
	// waits as an upload.
	CreateImported func(ctx context.Context, cfg Config, uploadID string) (View, error)
	// InstallPack sets a server up from its modpack, inside the install job. Not
	// held.
	InstallPack func(ctx context.Context, s *Server, ref PackRef, report func(string, int)) (platform.Result, error)
	// PackInstalled runs once that is done and saved. Held.
	PackInstalled func(s *Server)

	// Installed runs once a new server is set up, from its type or a pack. Not
	// held.
	Installed func(s *Server)

	// Delete checks that a server may go, calls remove, and clears up after it.
	// Not held.
	Delete func(id string, remove func() error) error

	// Ports are the ports in use that belong to no server. The list of servers
	// is locked.
	Ports func() []int
	// Others are the processes that run like a server but aren't in the list.
	Others func() []*Server
}

// NoHooks do nothing.
func NoHooks() Hooks {
	return Hooks{
		NetworkOf:   func(server string) string { return server },
		Recover:     func(*Server) error { return nil },
		Loading:     func(*Server) {},
		Saved:       func(string, Config) {},
		MayStart:    func(*Server) error { return nil },
		Login:       func(_ *Server, _ Config, port int) (int, []string, error) { return port, nil, nil },
		BeforeStart: func(*Server, Config) error { return nil },
		Events:      func(string, ...pluginkit.Event) {},
		Describe:    func(*Server, *View) {},
		CreateFromPack: func(context.Context, string, PackChoice, int) (View, error) {
			return View{}, errors.ErrUnsupported
		},
		CreateImported: func(context.Context, Config, string) (View, error) { return View{}, errors.ErrUnsupported },
		InstallPack: func(context.Context, *Server, PackRef, func(string, int)) (platform.Result, error) {
			return platform.Result{}, errors.ErrUnsupported
		},
		PackInstalled: func(*Server) {},
		Installed:     func(*Server) {},
		Delete:        func(_ string, remove func() error) error { return remove() },
		Ports:         func() []int { return nil },
		Others:        func() []*Server { return nil },
	}
}

// Kept is what a feature keeps about each server, made when first asked for. It
// lasts as long as the server does: whoever still holds one that was deleted
// finds what was there before.
type Kept[T any] struct{ _ byte } // not empty, so that each has its own address

// Of is what is kept about s. fresh makes it, and must not wait for anything.
func (k *Kept[T]) Of(s *Server, fresh func() *T) *T {
	s.keptMu.Lock()
	defer s.keptMu.Unlock()
	if v, ok := s.kept[k]; ok {
		return v.(*T)
	}
	if s.kept == nil {
		s.kept = map[any]any{}
	}
	v := fresh()
	s.kept[k] = v
	return v
}
