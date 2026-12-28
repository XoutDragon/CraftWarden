package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"craftwarden/internal/auth"
	"craftwarden/internal/fakes"
	"craftwarden/internal/paneltest"
	"craftwarden/internal/platform"
	"craftwarden/internal/server"
)

func TestMain(m *testing.M) {
	fakes.Main(m)
}

func testServer(t *testing.T) (*app, *server.Server) {
	t.Helper()
	m, err := openApp(t.TempDir())
	must(t, err)
	s := paneltest.Open(t, m.Manager)
	t.Cleanup(func() { m.Close(5 * time.Second) })
	return m, s
}

func TestOtherSitesAreRefused(t *testing.T) {
	m, _ := testServer(t)
	p := testPanel(t, m, auth.Access{Hosts: []string{"Panel.Example.com"}})
	p.MustSetup(t)
	admin := p.Login(t, "admin", testPassword)
	request := func(host, origin string) int {
		r := httptest.NewRequest("POST", "http://"+host+"/api/servers/abc/command", strings.NewReader(`{"command":"x"}`))
		if origin != "" {
			r.Header.Set("Origin", origin)
		}
		r.AddCookie(admin)
		w := httptest.NewRecorder()
		p.ServeHTTP(w, r)
		return w.Code
	}
	own, err := os.Hostname()
	must(t, err)
	// 409: allowed through, and the server is not running.
	for _, host := range []string{"localhost:8080", "127.0.0.1:8080", "[::1]:8080", "[::1]",
		"192.168.1.20:8080", "10.0.0.5", "[fd00::5]:8080", "panel.example.com", "panel.example.com.:8443",
		own + ":8080", own + ".local"} {
		if c := request(host, "http://"+host); c != http.StatusConflict {
			t.Errorf("own page on %q got %d", host, c)
		}
	}
	if c := request("localhost:8080", "https://evil.example"); c != http.StatusForbidden {
		t.Errorf("other site got %d", c)
	}
	if c := request("192.168.1.20:8080", "http://192.168.1.21:8080"); c != http.StatusForbidden {
		t.Errorf("other address got %d", c)
	}
	for _, host := range []string{"evil.example", "localhost.evil.example", "127.0.0.1.evil.example",
		"other.example.com", "example.com", ""} {
		r := httptest.NewRequest("GET", "http://localhost/api/session", nil)
		r.Host = host
		w := httptest.NewRecorder()
		p.ServeHTTP(w, r)
		if w.Code != http.StatusForbidden {
			t.Errorf("rebound host %q got %d", host, w.Code)
		}
	}
}

func TestKindsAPI(t *testing.T) {
	m, _ := testServer(t)
	fakes.Services(t, m.Installer)
	m.Installer.GOOS, m.Installer.GOARCH = "linux", "amd64" // where Bedrock runs
	p := testPanel(t, m, auth.Access{})
	admin := p.MustSetup(t)
	w := p.Do("GET", "/api/kinds", "", admin)
	want(t, w, 200)
	if got := strings.TrimSpace(w.Body.String()); got != `[{"id":"vanilla","name":"Vanilla","content":""},{"id":"paper","name":"Paper","content":"plugins"},{"id":"fabric","name":"Fabric","content":"mods"},{"id":"neoforge","name":"NeoForge","content":"mods"},{"id":"forge","name":"Forge","content":"mods"},{"id":"bedrock","name":"Bedrock","content":""}]` {
		t.Fatal(got)
	}
	w = p.Do("GET", "/api/versions?kind=paper", "", admin)
	want(t, w, 200)
	if got := strings.TrimSpace(w.Body.String()); got != `["26.3","1.21","1.18.2"]` {
		t.Fatal(got)
	}
	want(t, p.Do("GET", "/api/versions?kind=nope", "", admin), 400)
	w = p.Do("POST", "/api/servers", `{"name":"P","kind":"paper","version":"1.21","memoryMB":1024}`, admin)
	want(t, w, 200)
	var v server.View
	must(t, json.Unmarshal(w.Body.Bytes(), &v))
	waitFor(t, "setup", func() bool { return m.Get(v.ID).View().Job == nil })
}

// A backup cut off by a stop is cleared away while the servers are read, before
// anything runs that could be writing a new one.
func TestCutOffBackupsGoFirst(t *testing.T) {
	made, s := testServer(t)
	part := filepath.Join(backupDir(s), "20260101-000000.zip.part")
	must(t, os.MkdirAll(filepath.Dir(part), 0o700))
	must(t, os.WriteFile(part, []byte("half"), 0o600))
	_, err := openApp(made.DataDir)
	must(t, err)
	if _, err := os.Stat(part); err == nil {
		t.Fatal("half a backup was left")
	}
	// From here on it may be one that is being written.
	must(t, os.WriteFile(part, []byte("half"), 0o600))
	made.backups.Start()
	if _, err := os.Stat(part); err != nil {
		t.Fatal("a backup being written was removed")
	}
}

// What a feature keeps about a server is the same for whoever still holds the
// server once it is deleted.
func TestKeptAfterDeletion(t *testing.T) {
	m, s := testServer(t)
	b, u := m.backups.Of(s), m.updates.Of(s)
	if m.backups.Of(s) != b || m.updates.Of(s) != u {
		t.Fatal("made twice")
	}
	must(t, m.Delete("abc"))
	if m.backups.Of(s) != b || m.updates.Of(s) != u {
		t.Fatal("made anew after the server was deleted")
	}
}

// A backup from before the switch has no Geyser, and one from after it can
// bring back an older jar. The switch has to follow the files.
func TestGeyserFollowsARestore(t *testing.T) {
	m, s, f := modded(t, platform.KindPaper)
	fakes.Geyser(t, m.Installer, nil)
	f.Publish(geyserProject, "1.21", "fabric", "neoforge")
	ctx := context.Background()
	backUp := func() string {
		t.Helper()
		must(t, backupsOf(s).StartBackup("manual"))
		finished(t, s)
		list, err := backupsOf(s).Backups()
		must(t, err)
		return list[0].ID
	}
	without := backUp()
	turnOn(t, modsOf(s))
	time.Sleep(10 * time.Millisecond)
	with := backUp()

	restore(t, backupsOf(s), without)
	if s.View().BedrockPort != nil {
		t.Fatal("still on after restoring a backup without Geyser")
	}
	wantPlugins(t, s)
	turnOn(t, modsOf(s))

	// An older jar than the one on record.
	restore(t, backupsOf(s), with)
	jar := filepath.Join(s.FilesDir(), "plugins", "Geyser-Spigot.jar")
	must(t, os.WriteFile(jar, append(fakes.Jar(t), "older"...), 0o644))
	if s.View().BedrockPort == nil {
		t.Fatal("off after restoring a backup with Geyser")
	}
	must(t, modsOf(s).SetGeyser(ctx, false))
	wantPlugins(t, s)

	// Restored while off: the switch comes back on and can still be turned off.
	restore(t, backupsOf(s), with)
	must(t, modsOf(s).SetGeyser(ctx, false))
	wantPlugins(t, s)
}
