// CraftWarden: a small web panel for running Minecraft servers.
package main

import (
	"context"
	"crypto/tls"
	"embed"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"craftwarden/internal/auth"
	"craftwarden/internal/backup"
	"craftwarden/internal/branding"
	"craftwarden/internal/catalog"
	"craftwarden/internal/commands"
	"craftwarden/internal/content"
	"craftwarden/internal/extension"
	"craftwarden/internal/files"
	"craftwarden/internal/forward"
	"craftwarden/internal/logs"
	"craftwarden/internal/mcp"
	"craftwarden/internal/modpack"
	"craftwarden/internal/network"
	"craftwarden/internal/optimize"
	"craftwarden/internal/packlink"
	"craftwarden/internal/platform"
	"craftwarden/internal/player"
	"craftwarden/internal/schedule"
	"craftwarden/internal/server"
	"craftwarden/internal/sso"
	"craftwarden/internal/system"
	"craftwarden/internal/update"
	"craftwarden/internal/webapi"
	"craftwarden/internal/world"
)

//go:embed web
var webFiles embed.FS

// pluginFiles are for people who write a plugin.
//
//go:embed PLUGINS.md pluginkit/LICENSE pluginkit/pluginkit.go pluginkit/types.go starter plugins/*/plugin.json
var pluginFiles embed.FS

// bundledFiles holds the official plugins, which release.sh puts there.
//
//go:embed all:bundled
var bundledFiles embed.FS

// version is set to the release tag when a release is built.
var version = "dev"

// officialList names the official plugins of this release, as base64 JSON.
// release.sh sets it.
var officialList = ""

func thisRelease() extension.Release {
	bundled, err := fs.Sub(bundledFiles, "bundled")
	if err != nil {
		panic(err)
	}
	return extension.Release{Version: version, Official: officialList, Files: pluginFiles, Bundled: bundled}
}

func init() { catalog.UserAgent = "craftwarden/" + version }

// options are the settings that decide who can reach the panel.
type options struct {
	addr         string
	tlsCert      string
	tlsKey       string
	behindProxy  bool
	insecureHTTP bool
}

// check refuses to open the panel to other machines unless that was clearly
// asked for and there is an account to sign in with.
func (o options) check(hasAccount bool) error {
	if (o.tlsCert == "") != (o.tlsKey == "") {
		return errors.New("-tls-cert and -tls-key have to be given together")
	}
	host, _, err := net.SplitHostPort(o.addr)
	if err != nil {
		return fmt.Errorf("invalid -addr: %w", err)
	}
	if auth.IsLoopback(host) {
		return nil
	}
	if o.tlsCert == "" && !o.behindProxy && !o.insecureHTTP {
		return fmt.Errorf("to listen on %q, which other machines can reach, add one of:\n"+
			"  -tls-cert FILE -tls-key FILE  to use HTTPS\n"+
			"  -behind-proxy                 if a proxy on this computer provides HTTPS\n"+
			"  -insecure-http                on a home network you trust", o.addr)
	}
	if !hasAccount {
		return errors.New("create the first account before opening CraftWarden to other machines: run it without -addr, then open the setup link")
	}
	return nil
}

// names collects a flag that can be given more than once.
type names []string

func (n *names) String() string     { return strings.Join(*n, ",") }
func (n *names) Set(v string) error { *n = append(*n, v); return nil }

// app is the whole panel: the servers, and the features built on them.
type app struct {
	*server.Manager
	backups  *backup.Backups
	mods     *content.Mods
	packs    *modpack.Packs
	updates  *update.Updates
	plugins  *extension.Host // CraftWarden's own, not Minecraft's
	dev      *extension.Dev  // plugins an AI agent is developing
	networks *network.Networks
	worlds   *world.Uploads
	times    *schedule.Schedules
	forwards *forward.Forwards
	how      options      // how the panel is reached
	port     atomic.Int64 // the panel's own, once it listens
}

// newApp creates the features and tells the server code when to call on them.
// Each only knows the ones it is given here.
func newApp(dataDir string) (*app, error) {
	m, err := server.NewManager(dataDir)
	if err != nil {
		return nil, err
	}
	// What CraftWarden does by itself goes into the audit log too.
	audit := auth.NewAuditLog(filepath.Join(dataDir, "panel"))
	m.Record = func(server, action, detail string) {
		audit.Write(auth.AuditEntry{User: "CraftWarden", Kind: "automatic", Action: action, Server: server, Detail: detail})
	}
	p := &app{Manager: m, backups: backup.New(m), mods: &content.Mods{Manager: m}}
	p.packs = modpack.New(m, p.mods)
	p.updates = update.New(m, p.backups, p.mods, p.packs)
	p.plugins = extension.NewHost(m, p.backups, p.mods, p.updates, thisRelease())
	p.dev = extension.NewDev(p.plugins)
	p.worlds = world.New(m)
	p.times = schedule.New(m)
	p.networks = network.New(m, p.backups, p.mods, p.packs, p.updates, p.plugins, p.dev, p.worlds)
	p.forwards = forward.New(m, p.networks)
	p.forwards.Panel = p.reached

	p.backups.LinkedRecord = func(server string) string { return p.networks.NetPath(p.networks.NetworkID(server)) }
	p.backups.OpenRestored = p.networks.OpenRestored
	calls := extension.NetworkUpdates{Check: p.networks.CheckNetworkUpdate, Start: p.networks.UpdateNetwork}
	p.plugins.Networks, p.dev.Host.Networks = calls, calls

	m.Hooks = server.Hooks{
		NetworkOf: p.networks.NetworkID,
		Recover: func(s *server.Server) error {
			if err := p.updates.Of(s).RecoverUpdate(false); err != nil {
				return err
			}
			return p.worlds.Recover(s)
		},
		Loading: func(s *server.Server) {
			content.RemoveStaging(s.Dir)
			p.backups.Of(s).RemoveParts()
		},
		Saved:    func(id string, cfg server.Config) { p.networks.NoteNetwork(id, cfg.NetworkID) },
		MayStart: p.networks.MayStart,
		Login:    p.networks.PrepareLogin,
		BeforeStart: func(s *server.Server, cfg server.Config) error {
			p.forwards.Starting(s)
			return p.mods.Of(s).PrepareGeyser(cfg)
		},
		Events:         p.networks.Emit, // which passes them on to the plugins
		Describe:       func(s *server.Server, v *server.View) { v.BackupWarning = p.backups.Of(s).BackupWarning(time.Now()) },
		CreateFromPack: p.packs.CreateFromPack,
		CreateImported: p.worlds.CreateServer,
		InstallPack: func(ctx context.Context, s *server.Server, ref server.PackRef, report func(string, int)) (platform.Result, error) {
			return p.packs.Of(s).InstallPack(ctx, ref, report)
		},
		PackInstalled: func(s *server.Server) { modpack.RemovePackFiles(s.Dir) },
		Installed:     func(s *server.Server) { p.mods.Of(s).AddWanted(m.Ctx) },
		Delete:        p.networks.DeleteServer,
		Ports:         func() []int { return append(p.networks.Ports(), int(p.port.Load())) },
		Others:        p.networks.Proxies,
	}
	if err := m.Load(); err != nil {
		return nil, err
	}

	ids := []string{}
	for _, s := range m.All() {
		ids = append(ids, s.ID())
	}
	// Before plugins load: a world that was on the move is in one network or
	// the other, and its settings follow.
	p.networks.RecoverNetworks()
	p.plugins.Load(ids)
	// Plugin development ends with the panel; what it left goes to the trash.
	if err := p.plugins.Trash(p.dev.Host.Base, "plugin-development"); err != nil {
		log.Print(err)
	}
	go p.networks.RecoverNetworkUpdates()
	p.backups.Start()
	p.times.Start()
	return p, nil
}

// reached is how others reach the panel.
func (p *app) reached() forward.Panel {
	host, _, _ := net.SplitHostPort(p.how.addr)
	return forward.Panel{Port: int(p.port.Load()), Local: auth.IsLoopback(host), HTTPS: p.how.tlsCert != "", Proxied: p.how.behindProxy}
}

// Close saves and stops everything, killing only what outlasts the timeout.
func (p *app) Close(timeout time.Duration) {
	deadline := time.Now().Add(timeout)
	// The proxies go first, so no player is moved to a world that is closing.
	p.networks.StopProxies(deadline)
	p.StopAll(deadline)
	p.backups.Finish(deadline)
	// Last, so they hear the servers stop.
	p.plugins.Close()
	p.dev.Close()
}

// newHandler connects the features to the routes they answer.
func newHandler(p *app, accounts *auth.Auth, how auth.Access, web fs.FS) *webapi.API {
	a := webapi.New(accounts, how, web)
	a.Changed = p.Hub.Notify
	a.ServerName = func(id string) string {
		if s := p.Get(id); s != nil {
			return s.Config().Name
		}
		return "a server"
	}
	branding.Routes(a, branding.New(filepath.Join(accounts.Dir, "branding")))
	sso.Routes(a, sso.New(accounts.Dir))
	server.Routes(a, p.Manager)
	backup.Routes(a, p.backups)
	schedule.Routes(a, p.times)
	network.Routes(a, p.networks)
	world.Routes(a, p.worlds)
	files.Routes(a, p.Manager)
	player.Routes(a, p.Manager)
	logs.Routes(a, p.Manager)
	commands.Routes(a, p.Manager)
	optimize.Routes(a, p.Manager)
	content.Routes(a, p.mods)
	modpack.Routes(a, p.packs)
	update.Routes(a, p.updates)
	catalog.Routes(a, p.Installer.Curse)
	extension.Routes(a, p.plugins)
	extension.DevRoutes(a, p.dev)
	mcp.Routes(a, mcp.New(p.Manager, p.backups, p.mods, p.updates, p.networks, p.dev, version))
	forward.Routes(a, p.forwards)
	packlink.Routes(a, packlink.New(p.mods), web)
	a.Events(p.Hub.Subscribe, feeds(p)...)
	p.plugins.Serve(a.Audit)
	p.dev.Serve(accounts, a.Audit)
	return a
}

// feeds is what an open page is told of as it changes: "servers", "networks",
// "icons", which says who has a picture and when that changed, and for the server in ?server=<id> its "plugins" and new console lines, "log".
func feeds(p *app) []webapi.Feed {
	selected := func(c *webapi.Call) *server.Server {
		if id := c.R.URL.Query().Get("server"); c.User.Allows(id) {
			return p.Get(id)
		}
		return nil
	}
	return []webapi.Feed{
		{Event: "servers", Open: func(*webapi.Call) func(auth.Principal) any {
			return func(user auth.Principal) any { return p.ViewsFor(user) }
		}},
		{Event: "networks", Open: func(*webapi.Call) func(auth.Principal) any {
			return func(user auth.Principal) any { return p.networks.Networks(user) }
		}},
		{Event: "icons", Open: func(*webapi.Call) func(auth.Principal) any {
			return func(user auth.Principal) any {
				return map[string]any{"servers": p.Icons(user), "networks": p.networks.Icons(user)}
			}
		}},
		{Event: "plugins", Open: func(c *webapi.Call) func(auth.Principal) any {
			s := selected(c)
			if s == nil {
				return nil
			}
			return func(user auth.Principal) any { return p.plugins.OnServer(s.Config().ID, user) }
		}},
		{Event: "log", News: true, Open: func(c *webapi.Call) func(auth.Principal) any {
			s := selected(c)
			if s == nil {
				return nil
			}
			var seq int64
			return func(user auth.Principal) any {
				// A role can be taken away while the page is open.
				if !user.Allows(s.Config().ID) {
					return nil
				}
				var lines []string
				if lines, seq = s.LinesFrom(seq); len(lines) == 0 {
					return nil
				}
				return lines
			}
		}},
		// What custom roles give, so that an open page follows a change.
		{Event: "access", Open: func(*webapi.Call) func(auth.Principal) any {
			return func(user auth.Principal) any { return user.Grants }
		}},
	}
}

func main() {
	if len(os.Args) > 1 && os.Args[1] == "reset-password" {
		resetCommand("data", os.Args[2:])
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "plugin" {
		if err := thisRelease().Command(os.Args[2:], os.Stdout, os.Stderr); err != nil {
			if !errors.Is(err, flag.ErrHelp) && !errors.Is(err, extension.ErrProblems) {
				fmt.Fprintln(os.Stderr, err)
			}
			os.Exit(1)
		}
		return
	}

	var o options
	var hosts names
	flag.StringVar(&o.addr, "addr", "127.0.0.1:8080", "address to listen on")
	flag.StringVar(&o.tlsCert, "tls-cert", "", "certificate file, to serve HTTPS")
	flag.StringVar(&o.tlsKey, "tls-key", "", "key file for -tls-cert")
	flag.BoolVar(&o.behindProxy, "behind-proxy", false, "a proxy on this computer provides HTTPS; trust its X-Forwarded headers")
	flag.BoolVar(&o.insecureHTTP, "insecure-http", false, "allow plain HTTP from other machines, for a trusted home network")
	flag.Var(&hosts, "host", "extra name the panel is opened under (can be repeated)")
	dataDir := flag.String("data", "data", "folder for servers and downloads")
	showVersion := flag.Bool("version", false, "print the version and exit")
	flag.Parse()
	if *showVersion {
		fmt.Println("CraftWarden", version)
		return
	}
	if flag.Arg(0) == "reset-password" {
		resetCommand(*dataDir, flag.Args()[1:])
		return
	}
	if flag.NArg() > 0 {
		log.Fatalf("unknown command %q", flag.Arg(0))
	}

	dir, err := filepath.Abs(*dataDir)
	if err != nil {
		log.Fatal(err)
	}
	unlock, err := system.LockData(dir)
	if err != nil {
		log.Fatal(err)
	}
	defer unlock()
	accounts, err := auth.New(dir)
	if err != nil {
		log.Fatal(err)
	}
	if err := o.check(accounts.HasAccounts()); err != nil {
		log.Fatal(err)
	}
	if host, _, _ := net.SplitHostPort(o.addr); o.behindProxy && !auth.IsLoopback(host) {
		log.Printf("warning: -behind-proxy with -addr %s lets other machines reach CraftWarden over plain HTTP, around the proxy", o.addr)
	}
	var tlsConfig *tls.Config
	scheme := "http"
	if o.tlsCert != "" {
		cert, err := tls.LoadX509KeyPair(o.tlsCert, o.tlsKey)
		if err != nil {
			log.Fatal(err)
		}
		tlsConfig, scheme = &tls.Config{Certificates: []tls.Certificate{cert}}, "https"
	}

	panel, err := newApp(dir)
	if err != nil {
		log.Fatal(err)
	}
	panel.how = o
	ln, err := net.Listen("tcp", o.addr)
	if err != nil {
		log.Fatal(err)
	}
	if at, ok := ln.Addr().(*net.TCPAddr); ok {
		panel.port.Store(int64(at.Port))
	}
	panel.forwards.Start()
	web, err := fs.Sub(webFiles, "web")
	if err != nil {
		log.Fatal(err)
	}

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	srv := &http.Server{
		Handler:           newHandler(panel, accounts, auth.Access{BehindProxy: o.behindProxy, Hosts: hosts}, web),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       2 * time.Minute,
		// Otherwise "OPTIONS *" is answered without our timeouts.
		DisableGeneralOptionsHandler: true,
		// For HTTPS, where one connection carries many requests.
		HTTP2:     &http.HTTP2Config{WriteByteTimeout: time.Minute},
		TLSConfig: tlsConfig,
		// Ends the long-lived event streams when we shut down.
		BaseContext: func(net.Listener) context.Context { return ctx },
	}
	go func() {
		var err error
		if tlsConfig != nil {
			err = srv.ServeTLS(ln, "", "")
		} else {
			err = srv.Serve(ln)
		}
		if !errors.Is(err, http.ErrServerClosed) {
			log.Fatal(err)
		}
	}()

	url := scheme + "://" + localURLHost(ln.Addr())
	log.Printf("CraftWarden is running at %s (listening on %s)", url, ln.Addr())
	if code := accounts.SetupCode(); code != "" {
		log.Printf("Create the first account here: %s/#setup=%s", url, code)
	}

	<-ctx.Done()
	cancel() // a second Ctrl+C now exits immediately
	log.Print("Stopping servers and saving worlds…")
	sctx, done := context.WithTimeout(context.Background(), 5*time.Second)
	defer done()
	_ = srv.Shutdown(sctx)
	panel.Close(90 * time.Second)
}

// localURLHost is how to reach the listener from this computer.
func localURLHost(addr net.Addr) string {
	host, port, err := net.SplitHostPort(addr.String())
	if err != nil {
		return addr.String()
	}
	if ip := net.ParseIP(host); ip == nil || ip.IsUnspecified() || ip.IsLoopback() {
		host = "localhost"
	}
	return net.JoinHostPort(host, port)
}

func resetCommand(dataDir string, args []string) {
	f := flag.NewFlagSet("reset-password", flag.ExitOnError)
	dir := f.String("data", dataDir, "folder for servers and downloads")
	f.Parse(args)
	if f.NArg() != 1 {
		log.Fatal("usage: craftwarden reset-password [-data DIR] NAME")
	}
	name, password, err := auth.ResetPassword(*dir, f.Arg(0))
	if err != nil {
		log.Fatal(err)
	}
	fmt.Printf("New password for %s: %s\nTwo-step sign-in is off for this account.\nStart CraftWarden, sign in, and change it.\n", name, password)
}
