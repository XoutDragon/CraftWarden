package optimize

import (
	"strings"
	"testing"
	"time"

	"craftwarden/internal/fakes"
	"craftwarden/internal/paneltest"
	"craftwarden/internal/platform"
	"craftwarden/internal/server"
)

var must = fakes.Must

func TestMain(m *testing.M) { fakes.Main(m) }

const gig = 1024

func titles(a Advice) string {
	out := []string{}
	for _, s := range a.Suggestions {
		out = append(out, s.Title)
	}
	return strings.Join(out, "; ")
}

func TestMemoryAdvice(t *testing.T) {
	for _, x := range []struct {
		about string
		facts facts
		want  string
	}{
		{"enough", facts{limitMB: 4 * gig, players: 10, computerMB: 16 * gig}, ""},
		{"unknown computer", facts{limitMB: 2 * gig, players: 10}, "Raise the memory limit to 4 GB"},
		{"a big pack", facts{limitMB: 4 * gig, players: 10, takes: "mods", addons: 150, computerMB: 16 * gig}, "Raise the memory limit to 8 GB"},
		{"a few mods", facts{limitMB: 4 * gig, players: 10, takes: "mods", addons: 20, computerMB: 16 * gig}, ""},
		{"partly fits", facts{limitMB: 4 * gig, players: 10, takes: "mods", addons: 150, computerMB: 8 * gig}, "Raise the memory limit to 6 GB"},
		{"no room", facts{limitMB: 6 * gig, players: 10, takes: "mods", addons: 150, computerMB: 8 * gig}, "Use fewer mods, or a computer with more memory"},
		{"no room for others", facts{limitMB: 2 * gig, players: 10, computerMB: 8 * gig, othersMB: 6 * gig}, "Stop another server to make room"},
		{"too much", facts{limitMB: 8 * gig, players: 10, computerMB: 8 * gig}, "Lower the memory limit to 6 GB"},
		{"too many servers", facts{limitMB: 4 * gig, players: 10, computerMB: 8 * gig, othersMB: 4 * gig}, "Don't run all these servers at once"},
		{"ran out", facts{limitMB: 4 * gig, players: 2, computerMB: 16 * gig, load: server.Load{OutOfMemoryMB: 4 * gig}}, "Raise the memory limit to 6 GB"},
		{"raised since it ran out", facts{limitMB: 6 * gig, players: 2, computerMB: 16 * gig, load: server.Load{OutOfMemoryMB: 4 * gig}}, ""},
		{"an odd limit", facts{limitMB: 2560, players: 10, computerMB: 16 * gig}, "Raise the memory limit to 4 GB"},
	} {
		if got := titles(advise(x.facts)); got != x.want {
			t.Errorf("%s: %q, want %q", x.about, got, x.want)
		}
	}
}

func TestSpeedAdvice(t *testing.T) {
	base := func(change func(f *facts)) facts {
		f := facts{kind: platform.KindPaper, version: "1.21", limitMB: 8 * gig, players: 5, view: 10, simulation: 10, running: true,
			load: server.Load{Played: time.Hour, FellBehind: 5}}
		change(&f)
		return f
	}
	for _, x := range []struct {
		about       string
		facts       facts
		speed, want string
	}{
		{"lag", base(func(*facts) {}), "can't keep up", "Lower the simulation distance to 6; Lower the view distance to 8"},
		{"lag again", base(func(f *facts) { f.view, f.simulation = 8, 6 }), "can't keep up", "Lower the simulation distance to 4; Lower the view distance to 6"},
		{"an old version without the setting", base(func(f *facts) { f.simulation = 0 }), "can't keep up", "Lower the view distance to 8"},
		{"fabric", base(func(f *facts) { f.kind = platform.KindFabric; f.view, f.simulation = 6, 4 }), "can't keep up", "Add the mod Lithium"},
		{"nothing easy left", base(func(f *facts) { f.kind, f.lithium = platform.KindFabric, true; f.view, f.simulation = 6, 4 }), "can't keep up", "Give it less to do, or a faster processor"},
		{"vanilla", base(func(f *facts) { f.kind = platform.KindVanilla; f.view, f.simulation = 5, 4 }), "can't keep up", "Move the world to a Paper server; Give it less to do, or a faster processor"},
		{"a hiccup or two", base(func(f *facts) { f.load.FellBehind = 2 }), "keeps up", ""},
		{"rare over a long time", base(func(f *facts) { f.load.Played = 50 * time.Hour }), "keeps up", ""},
		{"too early", base(func(f *facts) { f.load.Played = 3 * time.Minute }), "Too early", ""},
		{"never played", base(func(f *facts) { f.load = server.Load{} }), "Too early", ""},
		{"slow right now", base(func(f *facts) { f.load = server.Load{Played: 3 * time.Minute}; f.tickMS = 62 }), "62 ms", "Lower the simulation distance to 6; Lower the view distance to 8"},
		{"slow just after the first join", base(func(f *facts) { f.load = server.Load{Played: time.Minute}; f.tickMS = 62 }), "Too early", ""},
		{"waiting for a restart", base(func(f *facts) { f.needsRestart = true }), "Restart the server", ""},
	} {
		got := advise(x.facts)
		if titles(got) != x.want || !strings.Contains(got.Speed, x.speed) {
			t.Errorf("%s: %q, want %q\n%s", x.about, titles(got), x.want, got.Speed)
		}
	}
}

func testServer(t *testing.T) (*server.Manager, *server.Server) {
	t.Helper()
	m, err := server.NewManager(t.TempDir())
	must(t, err)
	must(t, m.Load())
	s := paneltest.Open(t, m)
	t.Cleanup(func() { m.StopAll(time.Now().Add(5 * time.Second)) })
	return m, s
}

func TestCheckARunningServer(t *testing.T) {
	t.Setenv("FAKE_TICK", "61,5")
	m, s := testServer(t)
	paneltest.Change(t, s, func(c *server.Config) { c.Kind = platform.KindFabric; c.Launch = []string{"-jar", "x.jar"} })
	for _, name := range []string{"mods/a.jar", "mods/lithium-fabric-0.1.jar", "mods/off.jar.disabled", "mods/config/b.jar"} {
		paneltest.Write(t, s, name, "x")
	}
	must(t, s.SetProperties([]platform.Property{{Key: "view-distance", Value: "12"}, {Key: "simulation-distance", Value: "10"}}))
	paneltest.Running(t, s)
	check := func(players int) Advice {
		t.Helper()
		a, err := Check(t.Context(), m, s, players)
		must(t, err)
		return a
	}
	if a := check(0); a.Numbers.TickMS != 0 || a.Numbers.Addons != 2 || a.Players != 10 {
		t.Fatalf("with nobody online: %+v", a)
	}
	behind := "[12:00:00] [Server thread/WARN]: Can't keep up! Is the server overloaded? Running 2500ms or 50 ticks behind"
	s.Hear(behind) // nobody is there to notice
	must(t, s.Command("Steve joined the game"))
	fakes.WaitFor(t, "Steve", func() bool { return len(s.Look().Players) == 1 })
	s.Hear(behind)
	s.Hear("[12:00:00 WARN]: Can't keep up! Is the server overloaded? Running 2500ms or 50 ticks behind")
	s.Hear("[12:00:00] [Server thread/INFO]: <Steve> Can't keep up! Is the server overloaded?")
	s.Hear("[12:00:00] [Server thread/INFO]: [Steve] Can't keep up! Is the server overloaded?")
	s.Hear("[12:00:00] [Server thread/INFO]: <Steve> java.lang.OutOfMemoryError: Java heap space")
	if got := s.Load(); got.FellBehind != 2 || got.MostPlayers != 1 || got.OutOfMemoryMB != 0 {
		t.Fatalf("%+v", got)
	}
	s.Inside(func(in server.Inside) { in.Load.Played = 5 * time.Minute })
	a := check(3)
	if a.Numbers.TickMS != 61.5 || a.Players != 3 || !strings.Contains(titles(a), "simulation distance to 6") || strings.Contains(titles(a), "Lithium") {
		t.Fatalf("%+v", a)
	}
	if text := paneltest.Console(s); strings.Contains(text, "tick query") || strings.Contains(text, "Percentiles") || strings.Contains(text, "The game is running") {
		t.Errorf("the console shows the question:\n%s", text)
	}
	// What was measured before a change says nothing of after it.
	must(t, s.SetProperties([]platform.Property{{Key: "simulation-distance", Value: "6"}}))
	if a := check(3); strings.Contains(titles(a), "distance") {
		t.Fatalf("the change was not given a chance: %+v", a)
	}
	// Java ran out of memory, and the start after the crash does not hide it.
	s.Hear("java.lang.OutOfMemoryError: Java heap space")
	must(t, s.Stop(false))
	paneltest.WaitState(t, s, server.StateStopped)
	paneltest.StartRunning(t, s)
	if a := check(1); !strings.Contains(a.Memory, "was not enough") {
		t.Fatalf("%+v", a)
	}
}

// A server that doesn't answer holds the check up for a moment only.
func TestSilentServer(t *testing.T) {
	t.Setenv("FAKE_TICK", "silent")
	m, s := testServer(t)
	paneltest.Change(t, s, func(c *server.Config) { c.Kind = platform.KindVanilla })
	paneltest.Running(t, s)
	must(t, s.Command("Steve joined the game"))
	fakes.WaitFor(t, "Steve", func() bool { return len(s.Look().Players) == 1 })
	start := time.Now()
	a, err := Check(t.Context(), m, s, 0)
	must(t, err)
	if a.Numbers.TickMS != 0 || time.Since(start) > 2*patience {
		t.Fatalf("%v: %+v", time.Since(start), a)
	}
	if _, err := Check(t.Context(), m, s, 1001); err == nil {
		t.Error("took 1001 players")
	}
}

func TestBedrock(t *testing.T) {
	m, s := testServer(t)
	paneltest.Change(t, s, func(c *server.Config) { c.Kind = platform.KindBedrock })
	if _, err := Check(t.Context(), m, s, 0); err == nil {
		t.Error("checked a Bedrock server")
	}
}
