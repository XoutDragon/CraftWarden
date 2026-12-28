package content

import (
	"testing"
	"testing/fstest"
	"time"

	"craftwarden/internal/auth"
	"craftwarden/internal/fakes"
	"craftwarden/internal/paneltest"
	"craftwarden/internal/server"
	"craftwarden/internal/webapi"
)

var (
	must, waitFor = fakes.Must, fakes.WaitFor

	placed, change         = paneltest.Placed, paneltest.Change
	write                  = paneltest.Write
	waitState, finished    = paneltest.WaitState, paneltest.Finished
	wantFiles, wantPlugins = paneltest.WantFiles, paneltest.WantPlugins
	running                = paneltest.Running
	want, signedIn         = paneltest.Want, paneltest.SignedIn
)

func TestMain(m *testing.M) { fakes.Main(m) }

// app is a panel that only has servers and what is added to them.
type app struct {
	*server.Manager
	mods *Mods
}

var apps paneltest.Panels[*app]

func openApp(dataDir string) (*app, error) {
	m, err := server.NewManager(dataDir)
	if err != nil {
		return nil, err
	}
	p := &app{m, &Mods{Manager: m}}
	m.Hooks.Loading = func(s *server.Server) { RemoveStaging(s.Dir) }
	m.Hooks.BeforeStart = func(s *server.Server, cfg server.Config) error { return p.mods.Of(s).PrepareGeyser(cfg) }
	m.Hooks.Installed = func(s *server.Server) { p.mods.Of(s).AddWanted(m.Ctx) }
	if err := m.Load(); err != nil {
		return nil, err
	}
	apps.Add(m, p)
	return p, nil
}

func (p *app) Close(timeout time.Duration) {
	p.StopAll(time.Now().Add(timeout))
}

func panelOf(s *server.Server) *app   { return apps.Of(s) }
func modsOf(s *server.Server) *Server { return panelOf(s).mods.Of(s) }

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
	Routes(a, m.mods)
	return paneltest.Panel{API: a}
}
