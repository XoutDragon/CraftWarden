package backup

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

	change                  = paneltest.Change
	write, tree, touch      = paneltest.Write, paneltest.Tree, paneltest.Touch
	waitState, jobDone      = paneltest.WaitState, paneltest.JobDone
	running                 = paneltest.Running
	console, propOf, forget = paneltest.Console, paneltest.PropOf, paneltest.Forget
	newBedrock, world       = paneltest.NewBedrock, paneltest.World
	want, signedIn          = paneltest.Want, paneltest.SignedIn
)

func TestMain(m *testing.M) { fakes.Main(m) }

// app is a panel that only has servers and their backups.
type app struct {
	*server.Manager
	backups *Backups
}

var apps paneltest.Panels[*app]

func openApp(dataDir string) (*app, error) {
	m, err := server.NewManager(dataDir)
	if err != nil {
		return nil, err
	}
	p := &app{m, New(m)}
	m.Hooks.Loading = func(s *server.Server) { p.backups.Of(s).RemoveParts() }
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

func panelOf(s *server.Server) *app      { return apps.Of(s) }
func backupsOf(s *server.Server) *Server { return panelOf(s).backups.Of(s) }

func testServer(t *testing.T) (*app, *server.Server) {
	t.Helper()
	m, err := openApp(t.TempDir())
	must(t, err)
	s := paneltest.Open(t, m.Manager)
	t.Cleanup(func() { m.Close(5 * time.Second) })
	return m, s
}

func bedrockPanel(t *testing.T) (*app, *fakes.Bedrock) {
	t.Helper()
	m, _ := testServer(t)
	m.backups.queryEvery = 5 * time.Millisecond
	return m, paneltest.Bedrock(t, m.Manager)
}

func testPanel(t *testing.T, m *app) paneltest.Panel {
	t.Helper()
	a := webapi.New(paneltest.Accounts(t, m.DataDir), auth.Access{}, fstest.MapFS{})
	server.Routes(a, m.Manager)
	Routes(a, m.backups)
	return paneltest.Panel{API: a}
}
