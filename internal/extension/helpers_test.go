package extension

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
	"craftwarden/internal/fakes"
	"craftwarden/internal/featuretest"
	"craftwarden/internal/modpack"
	"craftwarden/internal/paneltest"
	"craftwarden/internal/platform"
	"craftwarden/internal/server"
	"craftwarden/internal/update"
	"craftwarden/internal/webapi"
	"craftwarden/pluginkit"
)

var (
	must, waitFor = fakes.Must, fakes.WaitFor

	change    = paneltest.Change
	waitState = paneltest.WaitState
	console   = paneltest.Console
	files     = paneltest.Files

	want = paneltest.Want
)

// zipEntry is a file of a zip.
type zipEntry = fakes.Entry

func TestMain(m *testing.M) { fakes.Main(m) }

// app is a panel that only has servers and what extensions use.
type app struct {
	*server.Manager
	mods    *content.Mods
	packs   *modpack.Packs
	backups *backup.Backups
	updates *update.Updates
	plugins *Host
	dev     *Dev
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
	p.plugins = NewHost(m, p.backups, mods, p.updates, testRelease)
	p.dev = NewDev(p.plugins)
	m.Hooks.Recover = func(s *server.Server) error { return p.updates.Of(s).RecoverUpdate(false) }
	m.Hooks.Events = func(server string, events ...pluginkit.Event) {
		p.plugins.Emit(server, events...)
		p.dev.Host.Emit(server, events...)
	}
	m.Hooks.Delete = func(id string, remove func() error) error {
		network := m.Hooks.NetworkOf(id)
		if err := remove(); err != nil {
			return err
		}
		p.plugins.ServerDeleted(network)
		p.dev.ServerDeleted(id)
		return nil
	}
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
	p.plugins.Load(ids)
	if err := p.plugins.Trash(p.dev.Host.Base, "plugin-development"); err != nil {
		return nil, err
	}
	p.backups.Start()
	apps.Add(m, p)
	return p, nil
}

func (p *app) Close(timeout time.Duration) {
	deadline := time.Now().Add(timeout)
	p.StopAll(deadline)
	p.backups.Finish(deadline)
	p.plugins.Close()
	p.dev.Close()
}

func panelOf(s *server.Server) *app { return apps.Of(s) }

func modsOf(s *server.Server) *content.Server   { return panelOf(s).mods.Of(s) }
func backupsOf(s *server.Server) *backup.Server { return panelOf(s).backups.Of(s) }
func updatesOf(s *server.Server) *update.Server { return panelOf(s).updates.Of(s) }

func testServer(t *testing.T) (*app, *server.Server) {
	t.Helper()
	m, err := openApp(t.TempDir())
	must(t, err)
	s := paneltest.Open(t, m.Manager)
	t.Cleanup(func() { m.Close(5 * time.Second) })
	return m, s
}

// updatable is a Fabric server on 1.21 with the given mods.
func updatable(t *testing.T, mods ...string) (*app, *server.Server, *fakes.ModSite) {
	t.Helper()
	m, s := testServer(t)
	m.updates.Hurry()
	return m, s, featuretest.Updatable(t, modsOf(s), m.Manager, mods...)
}

var testRelease = Release{Version: "dev", Files: os.DirFS("../..")}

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
	Routes(a, m.plugins)
	DevRoutes(a, m.dev)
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

// devPanel is a panel on which plugins are developed.
type devPanel struct {
	paneltest.Development
	m *app
}

func newDevPanel(t *testing.T) devPanel {
	t.Helper()
	m, p, admin := pluginPanel(t)
	m.dev.Host.RunAs(fakes.PluginCommand)
	return devPanel{paneltest.Development{Panel: p.Panel, Admin: admin, Folder: t.TempDir()}, m}
}
