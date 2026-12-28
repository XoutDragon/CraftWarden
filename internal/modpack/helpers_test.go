package modpack

import (
	"context"
	"testing"
	"testing/fstest"
	"time"

	"craftwarden/internal/auth"
	"craftwarden/internal/content"
	"craftwarden/internal/fakes"
	"craftwarden/internal/featuretest"
	"craftwarden/internal/paneltest"
	"craftwarden/internal/platform"
	"craftwarden/internal/server"
	"craftwarden/internal/webapi"
)

var (
	must, waitFor = fakes.Must, fakes.WaitFor

	read      = paneltest.Read
	waitState = paneltest.WaitState
	wantFiles = paneltest.WantFiles
	want      = paneltest.Want
	item      = featuretest.Item
)

func TestMain(m *testing.M) { fakes.Main(m) }

// app is a panel that only has servers, mods and modpacks.
type app struct {
	*server.Manager
	mods  *content.Mods
	packs *Packs
}

var apps paneltest.Panels[*app]

func openApp(dataDir string) (*app, error) {
	m, err := server.NewManager(dataDir)
	if err != nil {
		return nil, err
	}
	mods := &content.Mods{Manager: m}
	p := &app{m, mods, New(m, mods)}
	m.Hooks.Loading = func(s *server.Server) { content.RemoveStaging(s.Dir) }
	m.Hooks.CreateFromPack = p.packs.CreateFromPack
	m.Hooks.InstallPack = func(ctx context.Context, s *server.Server, ref server.PackRef, report func(string, int)) (platform.Result, error) {
		return p.packs.Of(s).InstallPack(ctx, ref, report)
	}
	m.Hooks.PackInstalled = func(s *server.Server) { RemovePackFiles(s.Dir) }
	if err := m.Load(); err != nil {
		return nil, err
	}
	apps.Add(m, p)
	return p, nil
}

func (p *app) Close(timeout time.Duration) { p.StopAll(time.Now().Add(timeout)) }

func modsOf(s *server.Server) *content.Server { return apps.Of(s).mods.Of(s) }

func testServer(t *testing.T) (*app, *server.Server) {
	t.Helper()
	m, err := openApp(t.TempDir())
	must(t, err)
	s := paneltest.Open(t, m.Manager)
	t.Cleanup(func() { m.Close(5 * time.Second) })
	return m, s
}

func testPanel(t *testing.T, m *app) paneltest.Panel {
	t.Helper()
	a := webapi.New(paneltest.Accounts(t, m.DataDir), auth.Access{}, fstest.MapFS{})
	server.Routes(a, m.Manager)
	content.Routes(a, m.mods)
	Routes(a, m.packs)
	return paneltest.Panel{API: a}
}
