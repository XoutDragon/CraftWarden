package update

import (
	"context"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"craftwarden/internal/backup"
	"craftwarden/internal/paneltest"
	"craftwarden/internal/platform"
	"craftwarden/internal/server"
)

func forgetLatest(t *testing.T, m *app) {
	t.Helper()
	m.Installer.BedrockKept = 0
}

func TestBedrockUpdate(t *testing.T) {
	m, _ := testServer(t)
	f := paneltest.Bedrock(t, m.Manager)
	s := newBedrock(t, m.Manager)
	world(t, s)
	write(t, s, "allowlist.json", `[{"name":"Steve"}]`)
	write(t, s, "development_behavior_packs/mine/pack.json", "mine")
	must(t, s.SetProperties([]platform.Property{{Key: "server-name", Value: "Mine"}}))

	u, err := updatesOf(s).BedrockUpdate(context.Background())
	must(t, err)
	if u.Newer || u.Latest != "1.26.71.1" {
		t.Fatalf("%+v", u)
	}
	before := tree(t, s.FilesDir())

	f.Version.Store("1.26.80.2")
	forgetLatest(t, m)
	if u, err = updatesOf(s).BedrockUpdate(context.Background()); err != nil || !u.Newer {
		t.Fatalf("%+v %v", u, err)
	}
	// A download that fails changes nothing.
	f.Fail.Store(true)
	must(t, updatesOf(s).StartBedrockUpdate())
	jobDone(t, s)
	if msg := s.View().Message; !strings.Contains(msg, "left as they were") || !maps.Equal(tree(t, s.FilesDir()), before) {
		t.Fatalf("%q", msg)
	}
	f.Fail.Store(false)
	// Nor does a backup that fails.
	m.DiskSpace = func(dir string) (int64, int64, bool) {
		if dir == backupDir(s) {
			return 0, 0, true
		}
		return 1 << 40, 1 << 40, true
	}
	must(t, updatesOf(s).StartBedrockUpdate())
	jobDone(t, s)
	if !strings.Contains(s.View().Message, "backup before updating failed") || s.View().Version != "1.26.71.1" || !maps.Equal(tree(t, s.FilesDir()), before) {
		t.Fatalf("%+v", s.View())
	}
	m.DiskSpace = func(string) (int64, int64, bool) { return 1 << 40, 1 << 40, true }

	running(t, s)
	if updatesOf(s).StartBedrockUpdate() == nil {
		t.Fatal("updated a running server")
	}
	must(t, s.Stop(false))
	waitState(t, s, server.StateStopped)
	must(t, updatesOf(s).StartBedrockUpdate())
	jobDone(t, s)
	if v := s.View(); v.Version != "1.26.80.2" || v.Message != "" || v.State != server.StateStopped || v.Port != 45891 {
		t.Fatalf("%+v", v)
	}
	after := tree(t, s.FilesDir())
	for name, content := range before {
		if slices.Contains([]string{"server.properties", "allowlist.json"}, name) ||
			strings.HasPrefix(name, "worlds/") || strings.HasPrefix(name, "development_") {
			if after[name] != content {
				t.Errorf("%s became %q", name, after[name])
			}
		}
	}
	if after["bedrock_server"] != "program 1.26.80.2" || after["behavior_packs/a/pack.json"] != "1.26.80.2" {
		t.Fatalf("not updated: %v", after)
	}
	// The way back: a backup made just before.
	list, err := backupsOf(s).Backups()
	must(t, err)
	if len(list) != 1 || list[0].Reason != backup.ReasonUpdate || list[0].Version != "1.26.71.1" {
		t.Fatalf("%+v", list)
	}
	restore(t, backupsOf(s), list[0].ID)
	if s.View().Version != "1.26.71.1" || read(t, s, "bedrock_server") != "program 1.26.71.1" {
		t.Fatalf("%+v", s.View())
	}
	if left, _ := filepath.Glob(filepath.Join(s.Dir, server.RestoreDir)); left != nil {
		t.Fatal(left)
	}
}
