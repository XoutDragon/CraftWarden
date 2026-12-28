package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"craftwarden/internal/platform"

	"github.com/coder/websocket"
)

func propOf(t *testing.T, s *Server, key string) string {
	t.Helper()
	props, err := platform.ReadProperties(s.PropsPath())
	must(t, err)
	return platform.GetProp(props, key, "")
}

func consoleHas(s *Server, line string) bool {
	lines, _ := s.LinesFrom(0)
	return slices.Contains(lines, line)
}

// Older servers take what they can as console commands.
func TestSettingsByCommand(t *testing.T) {
	_, s := testServer(t)
	must(t, s.AcceptEULA())
	must(t, s.Start())
	waitState(t, s, StateRunning)

	res, err := s.SaveProperties([]platform.Property{
		{Key: "difficulty", Value: "hard"}, {Key: "white-list", Value: "true"}, {Key: "gamemode", Value: "1"}, {Key: "motd", Value: "Hi"}, {Key: "server-port", Value: "45872"},
	})
	must(t, err)
	want := SettingsResult{[]string{"difficulty", "white-list", "gamemode"}, []string{"motd", "server-port"}}
	if !reflect.DeepEqual(res, want) {
		t.Fatalf("got %+v", res)
	}
	for _, line := range []string{"> difficulty hard", "> whitelist on", "> defaultgamemode creative"} {
		if !consoleHas(s, line) {
			t.Error("not sent:", line)
		}
	}
	if !s.View().NeedsRestart {
		t.Error("a port change needs a restart")
	}

	// Minecraft rewrites the file from memory, dropping what it had not read.
	must(t, platform.WriteProperties(s.PropsPath(), []platform.Property{{Key: "motd", Value: "old"}, {Key: "white-list", Value: "true"}}))
	props, err := s.Properties()
	must(t, err)
	if platform.GetProp(props, "motd", "") != "Hi" || platform.GetProp(props, "server-port", "") != "45872" {
		t.Fatal("saved settings are no longer shown:", props)
	}
	// Stopping writes it all again.
	must(t, s.Stop(false))
	waitState(t, s, StateStopped)
	for key, value := range map[string]string{"motd": "Hi", "server-port": "45872", "difficulty": "hard", "gamemode": "1"} {
		if got := propOf(t, s, key); got != value {
			t.Errorf("%s is %q after stopping", key, got)
		}
	}
	if s.cfg.Pending != nil {
		t.Error("still pending:", s.cfg.Pending)
	}
	res, err = s.SaveProperties([]platform.Property{{Key: "motd", Value: "Stopped"}})
	must(t, err)
	if len(res.Applied)+len(res.Restart) != 0 {
		t.Error("a stopped server has nothing to report:", res)
	}
}

// fakeManagement answers as Minecraft's management protocol does.
type fakeManagement struct {
	mu     sync.Mutex
	secret string // as the settings file had it
	got    []string
}

func (f *fakeManagement) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	secret := f.secret
	f.mu.Unlock()
	if r.Header.Get("Authorization") != "Bearer "+secret {
		http.Error(w, "no", 401)
		return
	}
	ws, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer ws.CloseNow()
	for {
		_, b, err := ws.Read(r.Context())
		if err != nil {
			return
		}
		var req struct {
			ID     int
			Method string
			Params json.RawMessage
		}
		_ = json.Unmarshal(b, &req)
		method := strings.TrimPrefix(req.Method, "minecraft:serversettings/")
		f.mu.Lock()
		f.got = append(f.got, method+" "+string(req.Params))
		f.mu.Unlock()
		answer := map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": true}
		if method == "max_players/set" {
			answer = map[string]any{"jsonrpc": "2.0", "id": req.ID, "error": map[string]any{"code": -32602}}
		}
		out, _ := json.Marshal(answer)
		_ = ws.Write(r.Context(), websocket.MessageText, []byte(`{"jsonrpc":"2.0","method":"minecraft:notification/server/status"}`))
		_ = ws.Write(r.Context(), websocket.MessageText, out)
	}
}

func TestSettingsByProtocol(t *testing.T) {
	fake := &fakeManagement{}
	srv := httptest.NewServer(fake)
	defer srv.Close()
	u, err := url.Parse(srv.URL)
	must(t, err)
	t.Setenv("FAKE_MANAGEMENT_PORT", u.Port())

	m, s := testServer(t)
	s.cfg.Version = "26.4"
	must(t, s.AcceptEULA())
	must(t, s.Start())
	waitState(t, s, StateRunning)

	secret := propOf(t, s, managementSecret)
	if len(secret) != 40 || propOf(t, s, "management-server-enabled") != "true" || propOf(t, s, "management-server-host") != "127.0.0.1" {
		t.Fatal("the protocol was not turned on for this computer only")
	}
	fake.mu.Lock()
	fake.secret = secret
	fake.mu.Unlock()
	props, err := s.Properties()
	must(t, err)
	if platform.GetProp(props, managementSecret, "absent") != "absent" {
		t.Fatal("the secret was sent back")
	}

	res, err := s.SaveProperties([]platform.Property{
		{Key: "motd", Value: "Hi"}, {Key: "view-distance", Value: "12"}, {Key: "max-players", Value: "5"}, {Key: "level-seed", Value: "1"}, {Key: "simulation-distance", Value: "900"},
	})
	must(t, err)
	want := SettingsResult{[]string{"motd", "view-distance"}, []string{"max-players", "level-seed", "simulation-distance"}}
	if !reflect.DeepEqual(res, want) {
		t.Fatalf("got %+v", res)
	}
	fake.mu.Lock()
	got := slices.Clone(fake.got)
	fake.mu.Unlock()
	if want := []string{`motd/set {"message":"Hi"}`, `view_distance/set {"distance":12}`, `max_players/set {"max":5}`}; !reflect.DeepEqual(got, want) {
		t.Fatalf("sent %q", got)
	}

	// Losing CraftWarden here leaves the file to be finished by the next one.
	b, err := os.ReadFile(filepath.Join(s.Dir, "panel.json"))
	must(t, err)
	files, err := os.ReadFile(s.PropsPath())
	must(t, err)
	must(t, s.Stop(false))
	waitState(t, s, StateStopped)
	check := func(s *Server) {
		t.Helper()
		for key, value := range map[string]string{
			"management-server-enabled": "false", managementSecret: "", "management-server-tls-enabled": "true",
			"level-seed": "1", "max-players": "5",
		} {
			if got := propOf(t, s, key); got != value {
				t.Errorf("%s is %q", key, got)
			}
		}
	}
	check(s)
	must(t, os.WriteFile(filepath.Join(s.Dir, "panel.json"), b, 0o600))
	must(t, os.WriteFile(s.PropsPath(), files, 0o600))
	again, err := openApp(m.DataDir)
	must(t, err)
	check(again.Get("abc"))
}

// An owner who turned the protocol on for their own tool keeps it as it was.
func TestManagementLeftAlone(t *testing.T) {
	_, s := testServer(t)
	s.cfg.Version = "26.4"
	must(t, s.SetProperties([]platform.Property{{Key: "management-server-enabled", Value: "true"}, {Key: managementSecret, Value: "mine"}}))
	must(t, s.AcceptEULA())
	must(t, s.Start())
	waitState(t, s, StateRunning)
	if propOf(t, s, managementSecret) != "mine" || s.mgmtPort != 0 || s.cfg.ManagementBefore != nil {
		t.Fatal("the owner's management settings were changed")
	}
}

func TestManagementLine(t *testing.T) {
	for _, line := range []string{
		"[19:04:23] [ServerMain/INFO]: Json-RPC Management connection listening on localhost:34459",
		"[19:04:23 INFO]: Json-RPC Management connection listening on 127.0.0.1:34459",
	} {
		if m := managementRE.FindStringSubmatch(line); m == nil || m[1] != "34459" {
			t.Error("missed:", line)
		}
	}
	chat := "[19:04:23] [Server thread/INFO]: <Steve> Json-RPC Management connection listening on localhost:1"
	if managementRE.MatchString(chat) {
		t.Error("chat passed for Minecraft")
	}
}

func TestJVMArgs(t *testing.T) {
	_, s := testServer(t)
	for _, bad := range []string{
		"nogui", "-jar other.jar", "-cp x", "-Xmx9G", "-XX:MaxHeapSize=9g", "@args.txt",
		"-XX:OnError=calc", "-mx9G", "--add-modules", "--add-opens", "-XX:OnOutOfMemoryError=calc", "-XX:VMOptionsFile=x", "-XX:Flags=x",
	} {
		if s.SetJVMArgs(bad) == nil {
			t.Error("accepted", bad)
		}
	}
	must(t, s.SetJVMArgs("  -XX:+UseG1GC\n-Dfoo=bar  "))
	if got, err := s.JVMArgs(); err != nil || got != "-XX:+UseG1GC -Dfoo=bar" {
		t.Fatal(got, err)
	}
	if got := s.cfg.LaunchArgs(); !reflect.DeepEqual(got, []string{"-Xmx1024M", "-XX:+UseG1GC", "-Dfoo=bar", "-jar", "server.jar", "nogui"}) {
		t.Fatal(got)
	}
	s.cfg.Launch = []string{"@unix_args.txt", "nogui"}
	if got := s.cfg.LaunchArgs(); !reflect.DeepEqual(got, []string{"-Xmx1024M", "-XX:+UseG1GC", "-Dfoo=bar", "@unix_args.txt", "nogui"}) {
		t.Fatal(got)
	}
	s.cfg.Launch = nil
	must(t, s.AcceptEULA())
	must(t, s.SetJVMArgs(""))
}

// runningManaged starts a server that has the management protocol turned on,
// and saves a setting that Minecraft doesn't know of.
func runningManaged(t *testing.T) (m *Manager, s *Server, secret string) {
	t.Helper()
	m, s = testServer(t)
	s.cfg.Version = "26.4"
	must(t, s.AcceptEULA())
	must(t, s.Start())
	waitState(t, s, StateRunning)
	secret = propOf(t, s, managementSecret)
	_, err := s.SaveProperties([]platform.Property{{Key: "online-mode", Value: "true"}})
	must(t, err)
	return m, s, secret
}

// forget writes the file as Minecraft would from memory, without that setting.
func forget(t *testing.T, s *Server) []byte {
	t.Helper()
	props, err := platform.ReadProperties(s.PropsPath())
	must(t, err)
	must(t, platform.WriteProperties(s.PropsPath(), platform.SetProp(props, "online-mode", "false")))
	b, err := os.ReadFile(s.PropsPath())
	must(t, err)
	return b
}

// CraftWarden is killed, Minecraft lives on, CraftWarden starts again.
func TestMinecraftOutlivesCraftWarden(t *testing.T) {
	m, s, secret := runningManaged(t)
	memory := forget(t, s)
	again, err := openApp(m.DataDir)
	must(t, err)
	again.FindJava = m.FindJava
	s2 := again.Get("abc")
	if s2.Start() == nil {
		t.Fatal("started a second Minecraft")
	}
	_, err = s2.SaveProperties([]platform.Property{{Key: "motd", Value: "while it lingers"}})
	must(t, err)
	// Minecraft rewrites the file once more, and only then ends.
	must(t, s.Kill())
	waitState(t, s, StateStopped)
	must(t, os.WriteFile(s.PropsPath(), memory, 0o600)) // the old manager is dead
	must(t, s2.Start())
	waitState(t, s2, StateRunning)
	defer func() {
		_ = s2.Kill()
		waitState(t, s2, StateStopped)
	}()
	if propOf(t, s2, managementSecret) == secret {
		t.Error("the old secret is still in use")
	}
	if propOf(t, s2, "online-mode") != "true" || propOf(t, s2, "motd") != "while it lingers" {
		t.Error("saved settings are lost")
	}
}

func TestRepeatedSettingLines(t *testing.T) {
	_, s := testServer(t)
	s.cfg.Version = "26.4"
	must(t, os.WriteFile(s.PropsPath(), []byte("management-server-host=localhost\nmotd=a\nmanagement-server-host=0.0.0.0\nmotd=b\n"), 0o600))
	props, err := s.Properties()
	must(t, err)
	if platform.GetProp(props, "motd", "") != "b" {
		t.Error("Java reads the last line")
	}
	must(t, s.AcceptEULA())
	must(t, s.Start())
	waitState(t, s, StateRunning)
	b, err := os.ReadFile(s.PropsPath())
	must(t, err)
	if strings.Contains(string(b), "0.0.0.0") || strings.Count(string(b), "management-server-host=") != 1 {
		t.Errorf("Java would listen elsewhere:\n%s", b)
	}
}

func TestAdvancedShowsOwnersManagement(t *testing.T) {
	_, s, _ := runningManaged(t)
	props, err := s.Properties()
	must(t, err)
	if platform.GetProp(props, "management-server-enabled", "") != "false" || platform.GetProp(props, "management-server-host", "") != "localhost" {
		t.Error("CraftWarden's own management settings are shown as the owner's:", props)
	}
}
