package extension

import (
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"

	"craftwarden/internal/auth"
	"craftwarden/internal/fakes"
)

// loadAllowed loads a plugin, allows it and waits for it to run.
func loadAllowed(t *testing.T, d devPanel, token, id, mode string, perms ...auth.Permission) {
	t.Helper()
	d.Pack(t, id+".cwplugin", fakes.PluginManifest(id, perms...), mode)
	_, _, err := d.m.dev.Load(token, id+".cwplugin")
	must(t, err)
	want(t, d.Answer(t, id, d.Pending(t, id).SHA256, true), 204)
	for end := time.Now().Add(20 * time.Second); d.m.dev.Host.running(id) == nil; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("not running")
		}
	}
}

// Turning development off takes permissions away at once, though a load is
// waiting for the old build to stop, and that load then keeps nothing.
func TestPluginDevelopmentOffDuringLoad(t *testing.T) {
	d := newDevPanel(t)
	d.m.dev.Host.stopWait = 3 * time.Second
	id, _ := d.Token(t, "a", []auth.Permission{auth.PermDevelop, auth.PermCommand})
	want(t, d.Enable(t, id, "abc"), 204)
	loadAllowed(t, d, id, "s", "stubborn", auth.PermView, auth.PermCommand)

	var wg sync.WaitGroup
	wg.Go(func() { _, _, _ = d.m.dev.Load(id, "s.cwplugin") })
	time.Sleep(500 * time.Millisecond)
	start := time.Now()
	wg.Go(func() { d.m.dev.turnOff("admin") })
	for {
		if _, may := d.m.dev.Host.principal("s", "abc"); !may {
			break
		}
		if time.Since(start) > time.Second {
			t.Fatal("the plugin kept its permissions while the load ran")
		}
		time.Sleep(10 * time.Millisecond)
	}
	wg.Wait()
	if d.m.dev.Host.running("s") != nil {
		t.Fatal("still running")
	}
	if _, err := os.Stat(d.m.dev.Host.Base); err == nil {
		t.Fatal("something was kept")
	}
}

// Plugins stop even when their files can't be moved, and a later session does
// not take one over.
func TestPluginDevelopmentOffWhenTrashFails(t *testing.T) {
	d := newDevPanel(t)
	weak, _ := d.Token(t, "weak", []auth.Permission{auth.PermDevelop})
	strong, _ := d.Token(t, "strong", []auth.Permission{auth.PermDevelop, auth.PermCommand})
	want(t, d.Enable(t, weak, "abc"), 204)
	loadAllowed(t, d, weak, "one", "ok", auth.PermView, auth.PermCommand)
	trash := filepath.Join(d.m.DataDir, "trash")
	must(t, os.RemoveAll(trash))
	must(t, os.WriteFile(trash, nil, 0o600))

	want(t, d.Do("DELETE", "/api/plugins/development", "", d.Admin), 204)
	if d.m.dev.Host.running("one") != nil {
		t.Fatal("still running after turning off")
	}
	if _, err := os.Stat(d.m.dev.Host.Base); err == nil {
		t.Fatal("its files are still there")
	}
	want(t, d.Enable(t, strong, "abc"), 204)
	if p, may := d.m.dev.Host.principal("one", "abc"); may {
		t.Fatal("the new session gives the old plugin", p.Permissions)
	}
}

func TestPluginDevelopmentEnabledTwiceAtOnce(t *testing.T) {
	d := newDevPanel(t)
	id, _ := d.Token(t, "a", []auth.Permission{auth.PermDevelop})
	var mu sync.Mutex
	seen := map[*devSession]bool{}
	for range 50 {
		var wg sync.WaitGroup
		for range 4 {
			wg.Go(func() {
				_ = d.m.dev.enable(DevSetup{Token: id, Server: "abc", Folder: d.Folder})
				d.m.dev.mu.Lock()
				defer d.m.dev.mu.Unlock()
				mu.Lock()
				defer mu.Unlock()
				if s := d.m.dev.session; s != nil {
					seen[s] = true
				}
			})
		}
		wg.Wait()
		d.m.dev.turnOff("x")
	}
	for s := range seen {
		select {
		case <-s.ended:
		default:
			t.Fatal("a session was replaced without being ended")
		}
	}
}

func TestPluginDevelopmentFolder(t *testing.T) {
	d := newDevPanel(t)
	id, _ := d.Token(t, "a", []auth.Permission{auth.PermDevelop})
	want(t, d.Enable(t, id, "abc"), 204)
	name := "a\u202e\u200bb.cwplugin"
	d.Pack(t, name, fakes.PluginManifest("bidi"), "ok")
	if _, _, err := d.m.dev.Load(id, name); err == nil {
		t.Fatal("a name with hidden characters would be shown for approval")
	}
	if runtime.GOOS == "windows" {
		return
	}
	d.Pack(t, "one.cwplugin", fakes.PluginManifest("one"), "ok")
	must(t, os.Chmod(d.Folder, 0o777))
	if _, _, err := d.m.dev.Load(id, "one.cwplugin"); err == nil {
		t.Fatal("loaded from a folder anyone can write to")
	}
	want(t, d.Enable(t, id, "abc"), 400)
}
