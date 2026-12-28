package packlink

import (
	"testing"
	"testing/fstest"
	"time"

	"craftwarden/internal/auth"
	"craftwarden/internal/content"
	"craftwarden/internal/fakes"
	"craftwarden/internal/featuretest"
	"craftwarden/internal/paneltest"
	"craftwarden/internal/server"
	"craftwarden/internal/webapi"
)

var (
	must = fakes.Must

	change         = paneltest.Change
	want, signedIn = paneltest.Want, paneltest.SignedIn
	addCurse       = featuretest.AddCurse
)

const geyserProject = "wKkoqHrH" // on Modrinth

func TestMain(m *testing.M) { fakes.Main(m) }

// app is a panel that only has servers, mods and pack links.
type app struct {
	*server.Manager
	mods *content.Mods
}

var apps paneltest.Panels[*app]

func openApp(dataDir string) (*app, error) {
	m, err := server.NewManager(dataDir)
	if err != nil {
		return nil, err
	}
	mods := &content.Mods{Manager: m}
	p := &app{m, mods}
	m.Hooks.Loading = func(s *server.Server) { content.RemoveStaging(s.Dir) }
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

type panel = paneltest.Panel

func testPanel(t *testing.T, m *app) paneltest.Panel {
	t.Helper()
	a := webapi.New(paneltest.Accounts(t, m.DataDir), auth.Access{}, fstest.MapFS{})
	server.Routes(a, m.Manager)
	content.Routes(a, m.mods)
	Routes(a, New(m.mods), fstest.MapFS{})
	return paneltest.Panel{API: a}
}

// modded is a stopped server of the given kind, with a fake Modrinth.
func modded(t *testing.T, kind string) (*app, *server.Server, *fakes.ModSite) {
	t.Helper()
	m, s := testServer(t)
	change(t, s, func(c *server.Config) { c.Kind = kind })
	return m, s, fakes.Modrinth(t, m.Installer)
}
