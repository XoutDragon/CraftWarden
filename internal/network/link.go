package network

import (
	"context"

	"craftwarden/internal/platform"
	"craftwarden/internal/server"
)

// linker is what joins the worlds of a network into one server for players.
// The rest of the panel knows nothing of how: another way of linking would be
// another linker, and velocity.go is the one there is.
type linker interface {
	// label names the proxy where a person sees it.
	label() string
	// program is how the proxy's process runs, and javaMajor what it needs.
	program() platform.Program
	javaMajor() int

	// canLink says why a server of this kind and version can't be a world, or
	// nil.
	canLink(kind, version string) error
	// latest is the newest proxy there is, and download fetches it.
	latest(ctx context.Context) (proxyRelease, error)
	download(ctx context.Context, r proxyRelease, dest string, progress func(int)) error
	// launch is what Java is started with, after the memory setting.
	launch() []string
	// configure writes the proxy's settings into its folder.
	configure(dir string, p proxyPlan) error
	// reload is the command that makes a running proxy read them again.
	reload() string

	// guard prepares a world so that only players who come through the proxy
	// can join it, and checks that it was written. It returns the environment
	// to start the server with, or nil for the panel's own.
	guard(ctx context.Context, s *server.Server, secret string) ([]string, error)
	// release undoes what guard wrote into a server's files.
	release(dir, kind string) error
}

// proxyRelease is one version of the proxy that can be downloaded.
type proxyRelease struct {
	Version string `json:"version"`
	Build   int    `json:"build"`
	URL     string `json:"url,omitempty"`
	SHA256  string `json:"sha256"`
}

// proxyPlan is what the proxy is told about its network.
type proxyPlan struct {
	motd   string // with § codes
	icon   []byte // the picture in the server list, or nil
	ip     string // the address to listen on; "" is every one
	port   int    // where players connect
	secret string
	worlds []proxyWorld // the first is where players arrive
}

type proxyWorld struct {
	short string
	port  int // on this computer only
}
