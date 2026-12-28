// Package featuretest does with the features what a person would, for the tests
// of what is built on them. What needs only servers is in package paneltest.
package featuretest

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"craftwarden/internal/backup"
	"craftwarden/internal/catalog"
	"craftwarden/internal/content"
	"craftwarden/internal/fakes"
	"craftwarden/internal/paneltest"
	"craftwarden/internal/platform"
	"craftwarden/internal/server"
)

// Add installs a project from Modrinth, and is what that added.
func Add(t *testing.T, s *content.Server, project string) content.Plan {
	t.Helper()
	plan, err := TryAdd(t, s, project, "")
	fakes.Must(t, err)
	fakes.WaitFor(t, "download", func() bool { return s.View().Job == nil })
	return plan
}

// TryAdd does what the page does: plans, then asks for what it was shown.
func TryAdd(t *testing.T, s *content.Server, project, version string) (content.Plan, error) {
	t.Helper()
	plan, err := s.Plan(t.Context(), "", project, version)
	if err != nil {
		return plan, err
	}
	shown := []string{}
	for _, item := range plan.Items {
		shown = append(shown, item.VersionID)
	}
	return s.AddContent(t.Context(), "", project, version, shown)
}

// AddCurse installs a project from CurseForge.
func AddCurse(t *testing.T, s *content.Server, project string) content.Plan {
	t.Helper()
	plan, err := s.Plan(t.Context(), catalog.SourceCurseForge, project, "")
	fakes.Must(t, err)
	shown := []string{}
	for _, item := range plan.Items {
		shown = append(shown, item.VersionID)
	}
	plan, err = s.AddContent(t.Context(), catalog.SourceCurseForge, project, "", shown)
	fakes.Must(t, err)
	fakes.WaitFor(t, "download", func() bool { return s.View().Job == nil })
	if msg := s.View().Message; msg != "" {
		t.Fatal(msg)
	}
	return plan
}

// Item is a mod or plugin the server has.
func Item(t *testing.T, s *content.Server, file string) content.ContentItem {
	t.Helper()
	list, err := s.Content(t.Context())
	fakes.Must(t, err)
	for _, in := range list {
		if in.File == file {
			return in
		}
	}
	t.Fatalf("no %s in %+v", file, list)
	return content.ContentItem{}
}

// TurnOn lets Bedrock players join.
func TurnOn(t *testing.T, s *content.Server) {
	t.Helper()
	fakes.Must(t, s.SetGeyser(context.Background(), true))
	if msg := paneltest.Finished(t, s.Server); msg != "" {
		t.Fatal(msg)
	}
}

// WantPacks compares the datapacks of a server, each with "on" or "off".
func WantPacks(t *testing.T, s *content.Server, want ...string) []content.Datapack {
	t.Helper()
	list, err := s.Datapacks(context.Background())
	fakes.Must(t, err)
	got := []string{}
	for _, p := range list {
		state := "off"
		if p.Enabled {
			state = "on"
		}
		got = append(got, p.Name+" "+state)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("packs are %v, want %v", got, want)
	}
	return list
}

// Release adds versions of a mod: 1.0 style "1" for Minecraft 1.21 and, unless
// only is set, "2" for 26.4.
func Release(mr *fakes.ModSite, project string, only bool, deps ...string) {
	mr.Add(project, "1", "release")
	if !only {
		mr.Add(project, "2", "release", deps...).GameVersions = []string{"26.4"}
	}
}

// Updatable makes a stopped server a Fabric one on 1.21 with a world, a config
// file and the given mods installed.
func Updatable(t *testing.T, s *content.Server, m *server.Manager, mods ...string) *fakes.ModSite {
	t.Helper()
	fakes.Services(t, m.Installer)
	mr := fakes.Modrinth(t, m.Installer)
	paneltest.Change(t, s.Server, func(c *server.Config) {
		c.Kind, c.Build = platform.KindFabric, "0.20.1"
		c.Launch = []string{"-jar", "fabric-server.jar", "nogui"}
	})
	paneltest.Write(t, s.Server, "server.jar", "old minecraft")
	paneltest.Write(t, s.Server, "fabric-server.jar", "old fabric")
	paneltest.Write(t, s.Server, "libraries/old.jar", "old library")
	paneltest.Write(t, s.Server, "world/level.dat", "the world")
	paneltest.Write(t, s.Server, "world/region/r.0.0.mca", "chunks")
	paneltest.Write(t, s.Server, "config/mine.toml", "mine")
	fakes.Must(t, os.MkdirAll(filepath.Join(m.DataDir, "backups", s.ID()), 0o700))
	for _, project := range mods {
		Release(mr, project, strings.HasPrefix(project, "old"))
		Add(t, s, project)
	}
	fakes.Must(t, s.AcceptEULA())
	return mr
}

// UpdateDone waits for an update, which takes longer than other jobs.
func UpdateDone(t *testing.T, s *server.Server) {
	t.Helper()
	for end := time.Now().Add(20 * time.Second); s.View().Job != nil; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("still updating: %+v\n%s", s.View(), paneltest.Console(s))
		}
	}
}

// BackUp makes a backup, and is that.
func BackUp(t *testing.T, s *backup.Server, reason string) backup.Backup {
	t.Helper()
	before, err := s.Backups()
	fakes.Must(t, err)
	fakes.Must(t, s.StartBackup(reason))
	paneltest.JobDone(t, s.Server)
	after, err := s.Backups()
	fakes.Must(t, err)
	if len(after) != len(before)+1 {
		t.Fatalf("no backup was made: %s", s.View().Message)
	}
	return after[0]
}

// Restore puts a backup back.
func Restore(t *testing.T, s *backup.Server, id string) {
	t.Helper()
	fakes.Must(t, s.Restore(id))
	paneltest.JobDone(t, s.Server)
}

// FolderDest is a new place for backups, in a folder.
func FolderDest(t *testing.T, m *backup.Backups, name string) backup.Destination {
	t.Helper()
	d, err := m.SaveDestination(backup.Destination{Name: name, Type: "folder", Path: t.TempDir()})
	fakes.Must(t, err)
	return d
}

// AddPlan adds a backup plan, and is its id.
func AddPlan(t *testing.T, s *backup.Server, to string, hours, keep int) string {
	t.Helper()
	id, err := s.AddPlan(backup.PlanInput{Name: "plan to " + to, Destination: to, EveryHours: hours, Keep: keep})
	fakes.Must(t, err)
	return id
}

// RunPlan makes a plan's backup and waits until it is sent.
func RunPlan(t *testing.T, s *backup.Server, id string) {
	t.Helper()
	fakes.Must(t, s.RunPlan(id))
	paneltest.JobDone(t, s.Server)
	fakes.WaitFor(t, "the uploads", func() bool {
		plans, err := s.Plans()
		fakes.Must(t, err)
		return !slices.ContainsFunc(plans, func(p backup.PlanView) bool { return p.Waiting })
	})
}
