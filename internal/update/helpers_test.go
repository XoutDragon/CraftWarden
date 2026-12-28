package update

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"craftwarden/internal/backup"
	"craftwarden/internal/content"
	"craftwarden/internal/fakes"
	"craftwarden/internal/featuretest"
	"craftwarden/internal/modpack"
	"craftwarden/internal/paneltest"
	"craftwarden/internal/platform"
	"craftwarden/internal/server"
)

var (
	must, waitFor = fakes.Must, fakes.WaitFor

	change                        = paneltest.Change
	write, read, tree             = paneltest.Write, paneltest.Read, paneltest.Tree
	waitState, jobDone            = paneltest.WaitState, paneltest.JobDone
	running, startRunning         = paneltest.Running, paneltest.StartRunning
	console                       = paneltest.Console
	files, wantFiles, wantPlugins = paneltest.Files, paneltest.WantFiles, paneltest.WantPlugins
	newBedrock, world             = paneltest.NewBedrock, paneltest.World
)

var (
	add, tryAdd, item    = featuretest.Add, featuretest.TryAdd, featuretest.Item
	addCurse, turnOn     = featuretest.AddCurse, featuretest.TurnOn
	release, updateDone  = featuretest.Release, featuretest.UpdateDone
	stateOf, noLeftovers = paneltest.StateOf, paneltest.NoLeftovers
	backUp, restore      = featuretest.BackUp, featuretest.Restore
	wantPacks            = featuretest.WantPacks
)

const geyserProject = "wKkoqHrH" // on Modrinth

func TestMain(m *testing.M) { fakes.Main(m) }

// app is a panel that only has servers and what updating them needs.
type app struct {
	*server.Manager
	mods    *content.Mods
	packs   *modpack.Packs
	backups *backup.Backups
	updates *Updates
}

var apps paneltest.Panels[*app]

func openApp(dataDir string) (*app, error) {
	m, err := server.NewManager(dataDir)
	if err != nil {
		return nil, err
	}
	mods := &content.Mods{Manager: m}
	p := &app{Manager: m, mods: mods, packs: modpack.New(m, mods), backups: backup.New(m)}
	p.updates = New(m, p.backups, mods, p.packs)
	m.Hooks.Recover = func(s *server.Server) error { return p.updates.Of(s).RecoverUpdate(false) }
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
	p.backups.Start()
	apps.Add(m, p)
	return p, nil
}

func (p *app) Close(timeout time.Duration) {
	deadline := time.Now().Add(timeout)
	p.StopAll(deadline)
	p.backups.Finish(deadline)
}

func panelOf(s *server.Server) *app { return apps.Of(s) }

func modsOf(s *server.Server) *content.Server   { return panelOf(s).mods.Of(s) }
func backupsOf(s *server.Server) *backup.Server { return panelOf(s).backups.Of(s) }
func updatesOf(s *server.Server) *Server        { return panelOf(s).updates.Of(s) }

// backupDir is the folder with a server's backups.
func backupDir(s *server.Server) string { return filepath.Join(panelOf(s).DataDir, "backups", s.ID()) }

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

// packed is a panel with pretend services, Modrinth and a download host.
func packed(t *testing.T) (*app, *fakes.PackHost, *fakes.ModSite) {
	t.Helper()
	m, _ := testServer(t)
	fakes.Loaders(t, m.Installer, nil)
	mr := fakes.Modrinth(t, m.Installer)
	h := fakes.NewPackHost(t)
	m.packs.DownloadFrom(h.URL)
	return m, h, mr
}
