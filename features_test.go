package main

import (
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"craftwarden/internal/auth"
	"craftwarden/internal/backup"
	"craftwarden/internal/content"
	"craftwarden/internal/fakes"
	"craftwarden/internal/featuretest"
	"craftwarden/internal/paneltest"
	"craftwarden/internal/server"
	"craftwarden/internal/update"
)

var (
	must, waitFor = fakes.Must, fakes.WaitFor

	change, linkable             = paneltest.Change, paneltest.Linkable
	write, read                  = paneltest.Write, paneltest.Read
	waitState, jobDone, finished = paneltest.WaitState, paneltest.JobDone, paneltest.Finished
	startRunning                 = paneltest.StartRunning
	console                      = paneltest.Console
	wantFiles, wantPlugins       = paneltest.WantFiles, paneltest.WantPlugins

	testAuth, want, signedIn, cookieOf, setupBody = paneltest.Accounts, paneltest.Want, paneltest.SignedIn, paneltest.CookieOf, paneltest.SetupBody
)

var (
	add                 = featuretest.Add
	turnOn              = featuretest.TurnOn
	release, updateDone = featuretest.Release, featuretest.UpdateDone
	restore             = featuretest.Restore
	folderDest, addPlan = featuretest.FolderDest, featuretest.AddPlan
	runPlan             = featuretest.RunPlan
)

const (
	testPassword  = paneltest.Password
	geyserProject = "wKkoqHrH" // on Modrinth
)

var apps paneltest.Panels[*app]

func openApp(dataDir string) (*app, error) {
	p, err := newApp(dataDir)
	if err == nil {
		apps.Add(p.Manager, p)
	}
	return p, err
}

func panelOf(s *server.Server) *app { return apps.Of(s) }

func backupsOf(s *server.Server) *backup.Server { return panelOf(s).backups.Of(s) }
func modsOf(s *server.Server) *content.Server   { return panelOf(s).mods.Of(s) }
func updatesOf(s *server.Server) *update.Server { return panelOf(s).updates.Of(s) }

// backupDir is the folder with a server's backups.
func backupDir(s *server.Server) string { return filepath.Join(panelOf(s).DataDir, "backups", s.ID()) }

// modded is a stopped server of the given kind, with a fake Modrinth.
func modded(t *testing.T, kind string) (*app, *server.Server, *fakes.ModSite) {
	t.Helper()
	m, s := testServer(t)
	change(t, s, func(c *server.Config) { c.Kind = kind })
	return m, s, fakes.Modrinth(t, m.Installer)
}

func check(t *testing.T, s *server.Server, version string) update.UpdateCheck {
	t.Helper()
	got, err := updatesOf(s).CheckUpdate(t.Context(), version, "")
	must(t, err)
	return got
}

// pluginPanel is a panel with one server, "abc", and an admin signed in.
func pluginPanel(t *testing.T) (*app, panel, *http.Cookie) {
	t.Helper()
	m, _ := testServer(t)
	m.plugins.RunAs(fakes.PluginCommand)
	p := testPanel(t, m, auth.Access{})
	return m, p, p.MustSetup(t)
}

// twoWorlds is a panel with two Paper servers, not yet linked.
func twoWorlds(t *testing.T) (*app, *server.Server, *server.Server) {
	t.Helper()
	m, err := openApp(t.TempDir())
	must(t, err)
	m.updates.Hurry()
	t.Cleanup(func() { m.Close(5 * time.Second) })
	a, b := paneltest.TwoWorlds(t, m.Manager)
	return m, a, b
}
