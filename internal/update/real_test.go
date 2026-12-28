package update

import (
	"archive/zip"
	"bytes"
	"context"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"craftwarden/internal/platform"
	"craftwarden/internal/server"
)

// brokenOn is a mod that Fabric loads on one Minecraft version and refuses to
// start on any other.
func brokenOn(t *testing.T, version string) []byte {
	t.Helper()
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	f, err := z.Create("fabric.mod.json")
	must(t, err)
	_, err = f.Write([]byte(`{"schemaVersion":1,"id":"onlyone","version":"1.0","depends":{"minecraft":"` + version + `"}}`))
	must(t, err)
	must(t, z.Close())
	return b.Bytes()
}

// Updates a real Fabric server with mods across a Minecraft version, then
// breaks a second update and watches it roll back. It downloads a lot and
// accepts the Minecraft EULA (https://aka.ms/MinecraftEULA), so it only runs
// when asked for.
func TestRealUpdate(t *testing.T) {
	if os.Getenv("CRAFTWARDEN_REAL_SERVERS") != "1" {
		t.Skip("set CRAFTWARDEN_REAL_SERVERS=1 to accept the Minecraft EULA and run real servers")
	}
	const from, to, broken, port = "1.21.1", "1.21.4", "1.21.5", 45950
	ctx := context.Background()
	m, err := openApp(t.TempDir())
	must(t, err)
	t.Cleanup(func() { m.Close(time.Minute) })
	v, err := m.Create(ctx, "Real", platform.KindFabric, from, 2048)
	must(t, err)
	s := m.Get(v.ID)
	tail := func() string {
		lines, _ := s.LinesFrom(0)
		return strings.Join(lines[max(0, len(lines)-60):], "\n")
	}
	wait := func(what string, limit time.Duration, ok func(server.View) bool) {
		for end := time.Now().Add(limit); time.Now().Before(end); time.Sleep(time.Second) {
			if ok(s.View()) {
				return
			}
		}
		t.Fatalf("waiting for %s: %+v\n%s", what, s.View(), tail())
	}
	idle := func(v server.View) bool { return v.Job == nil }
	wait("setup", 15*time.Minute, idle)
	for _, project := range []string{"fabric-api", "lithium", "ferrite-core"} {
		plan, err := tryAdd(t, modsOf(s), project, "")
		must(t, err)
		t.Logf("added %s %s", plan.Items[0].Name, plan.Items[0].Version)
		wait("the download", 5*time.Minute, idle)
	}
	must(t, s.SetProperties([]platform.Property{{Key: "server-port", Value: strconv.Itoa(port)}}))
	must(t, s.AcceptEULA())
	must(t, s.Start())
	running := func(v server.View) bool { return v.State == server.StateRunning }
	wait("running", 10*time.Minute, running)
	// Something in the world to recognise afterwards.
	must(t, s.Command("setworldspawn 123 70 -321"))

	update := func(version string, keep ...string) {
		options, err := updatesOf(s).UpdateOptions(ctx)
		must(t, err)
		t.Logf("on %s: %d newer Minecraft versions, loader %q, %d newer mods",
			options.Current, len(options.Minecraft), options.Loader, options.Content)
		got, err := updatesOf(s).CheckUpdate(ctx, version, "")
		must(t, err)
		t.Logf("to %s: %s", version, statuses(got))
		must(t, updatesOf(s).StartUpdate(got.CheckID, nil, keep))
		wait("the update", 15*time.Minute, idle)
	}
	update(to)
	if now := s.View(); now.Version != to || now.State != server.StateRunning || now.Message != "" {
		t.Fatalf("not updated: %+v\n%s", now, tail())
	}
	wait("the port", time.Minute, func(server.View) bool {
		c, err := net.Dial("tcp", "127.0.0.1:"+strconv.Itoa(port))
		if err == nil {
			c.Close()
		}
		return err == nil
	})
	t.Logf("running Minecraft %s with %q", s.View().Version, files(t, s))

	// A mod that only works where the server is now.
	must(t, os.WriteFile(filepath.Join(s.FilesDir(), "mods", "only-one.jar"), brokenOn(t, to), 0o600))
	before, err := os.ReadFile(filepath.Join(s.Dir, "panel.json"))
	must(t, err)
	mods := files(t, s)
	update(broken, "only-one.jar")
	now := s.View()
	t.Logf("message: %s", now.Message)
	after, err := os.ReadFile(filepath.Join(s.Dir, "panel.json"))
	must(t, err)
	if now.Version != to || !strings.Contains(now.Message, "Everything is as it was before") ||
		!bytes.Equal(before, after) || strings.Join(mods, " ") != strings.Join(files(t, s), " ") {
		t.Fatalf("not rolled back: %+v\n%s", now, tail())
	}
	wait("the old server", 10*time.Minute, running)
	log, err := os.ReadFile(filepath.Join(s.Dir, failedLog))
	must(t, err)
	if !strings.Contains(string(log), "onlyone") {
		t.Errorf("the failed log does not name the mod:\n%s", log)
	}
	noLeftovers(t, s)
}
