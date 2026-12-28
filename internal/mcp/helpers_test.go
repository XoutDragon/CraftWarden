package mcp

import (
	"context"
	"net/http"
	"os"
	"testing"
	"testing/fstest"
	"time"

	"craftwarden/internal/auth"
	"craftwarden/internal/backup"
	"craftwarden/internal/content"
	"craftwarden/internal/extension"
	"craftwarden/internal/fakes"
	"craftwarden/internal/featuretest"
	"craftwarden/internal/modpack"
	"craftwarden/internal/network"
	"craftwarden/internal/paneltest"
	"craftwarden/internal/platform"
	"craftwarden/internal/server"
	"craftwarden/internal/update"
	"craftwarden/internal/webapi"
	"craftwarden/internal/world"
)

var (
	must, waitFor = fakes.Must, fakes.WaitFor

	placed, change = paneltest.Placed, paneltest.Change
	waitState      = paneltest.WaitState

	testAuth, want = paneltest.Accounts, paneltest.Want
)

var updateDone = featuretest.UpdateDone

func TestMain(m *testing.M) { fakes.Main(m) }

// app is a panel that has everything but pack links.
type app struct {
	*server.Manager
	mods     *content.Mods
	packs    *modpack.Packs
	backups  *backup.Backups
	updates  *update.Updates
	plugins  *extension.Host
	dev      *extension.Dev
	networks *network.Networks
}

var apps paneltest.Panels[*app]

func openApp(dataDir string) (*app, error) {
	m, err := server.NewManager(dataDir)
	if err != nil {
		return nil, err
	}
	mods := &content.Mods{Manager: m}
	p := &app{Manager: m, mods: mods, packs: modpack.New(m, mods), backups: backup.New(m)}
	p.updates = update.New(m, p.backups, mods, p.packs)
	p.plugins = extension.NewHost(m, p.backups, mods, p.updates, extension.Release{Version: "dev", Files: os.DirFS("../..")})
	p.dev = extension.NewDev(p.plugins)
	n := network.New(m, p.backups, mods, p.packs, p.updates, p.plugins, p.dev, world.New(m))
	p.networks = n
	p.backups.LinkedRecord = func(server string) string { return n.NetPath(n.NetworkID(server)) }
	p.backups.OpenRestored = n.OpenRestored
	calls := extension.NetworkUpdates{Check: n.CheckNetworkUpdate, Start: n.UpdateNetwork}
	p.plugins.Networks, p.dev.Host.Networks = calls, calls
	m.Hooks.Recover = func(s *server.Server) error { return p.updates.Of(s).RecoverUpdate(false) }
	m.Hooks.NetworkOf = n.NetworkID
	m.Hooks.Saved = func(id string, cfg server.Config) { n.NoteNetwork(id, cfg.NetworkID) }
	m.Hooks.MayStart = n.MayStart
	m.Hooks.Login = n.PrepareLogin
	m.Hooks.Events = n.Emit
	m.Hooks.Delete = n.DeleteServer
	m.Hooks.Ports = n.Ports
	m.Hooks.Others = n.Proxies
	m.Hooks.Loading = func(s *server.Server) {
		content.RemoveStaging(s.Dir)
		p.backups.Of(s).RemoveParts()
	}
	m.Hooks.BeforeStart = func(s *server.Server, cfg server.Config) error { return mods.Of(s).PrepareGeyser(cfg) }
	m.Hooks.CreateFromPack = p.packs.CreateFromPack
	m.Hooks.InstallPack = func(ctx context.Context, s *server.Server, ref server.PackRef, report func(string, int)) (platform.Result, error) {
		return p.packs.Of(s).InstallPack(ctx, ref, report)
	}
	m.Hooks.PackInstalled = func(s *server.Server) { modpack.RemovePackFiles(s.Dir) }
	if err := m.Load(); err != nil {
		return nil, err
	}
	ids := []string{}
	for _, s := range m.All() {
		ids = append(ids, s.ID())
	}
	n.RecoverNetworks()
	p.plugins.Load(ids)
	if err := p.plugins.Trash(p.dev.Host.Base, "plugin-development"); err != nil {
		return nil, err
	}
	go n.RecoverNetworkUpdates()
	p.backups.Start()
	apps.Add(m, p)
	return p, nil
}

func (p *app) Close(timeout time.Duration) {
	deadline := time.Now().Add(timeout)
	p.networks.StopProxies(deadline)
	p.StopAll(deadline)
	p.backups.Finish(deadline)
	p.plugins.Close()
	p.dev.Close()
}

func panelOf(s *server.Server) *app { return apps.Of(s) }

func modsOf(s *server.Server) *content.Server   { return panelOf(s).mods.Of(s) }
func updatesOf(s *server.Server) *update.Server { return panelOf(s).updates.Of(s) }

func testServer(t *testing.T) (*app, *server.Server) {
	t.Helper()
	m, err := openApp(t.TempDir())
	must(t, err)
	s := paneltest.Open(t, m.Manager)
	t.Cleanup(func() { m.Close(5 * time.Second) })
	return m, s
}

// panel is one to send requests to, as the page and as agents do.
type panel struct {
	paneltest.Panel
	m *app
}

func testPanel(t *testing.T, m *app) panel {
	t.Helper()
	accounts := paneltest.Accounts(t, m.DataDir)
	a := webapi.New(accounts, auth.Access{}, fstest.MapFS{})
	server.Routes(a, m.Manager)
	extension.Routes(a, m.plugins)
	extension.DevRoutes(a, m.dev)
	network.Routes(a, m.networks)
	Routes(a, New(m.Manager, m.backups, m.mods, m.updates, m.networks, m.dev, "dev"))
	m.plugins.Serve(a.Audit)
	m.dev.Serve(accounts, a.Audit)
	return panel{paneltest.Panel{API: a}, m}
}

// pluginPanel is a panel with one server, "abc", and an admin signed in.
func pluginPanel(t *testing.T) (*app, panel, *http.Cookie) {
	t.Helper()
	m, _ := testServer(t)
	m.plugins.RunAs(fakes.PluginCommand)
	p := testPanel(t, m)
	return m, p, p.MustSetup(t)
}

// modded is a stopped server of the given kind, with a fake Modrinth.
func modded(t *testing.T, kind string) (*app, *server.Server, *fakes.ModSite) {
	t.Helper()
	m, s := testServer(t)
	change(t, s, func(c *server.Config) { c.Kind = kind })
	return m, s, fakes.Modrinth(t, m.Installer)
}

// updatable is a Fabric server on 1.21 with the given mods.
func updatable(t *testing.T, mods ...string) (*app, *server.Server, *fakes.ModSite) {
	t.Helper()
	m, s := testServer(t)
	m.updates.Hurry()
	return m, s, featuretest.Updatable(t, modsOf(s), m.Manager, mods...)
}

func check(t *testing.T, s *server.Server, version string) update.UpdateCheck {
	t.Helper()
	got, err := updatesOf(s).CheckUpdate(t.Context(), version, "")
	must(t, err)
	return got
}

var agent, callTool, toolNames = paneltest.Agent, paneltest.CallTool, paneltest.ToolNames
