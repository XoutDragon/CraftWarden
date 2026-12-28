package commands

import (
	"archive/zip"
	"bytes"
	"context"
	"slices"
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

func manager(t *testing.T) *server.Manager {
	t.Helper()
	m, err := server.NewManager(t.TempDir())
	must(t, err)
	must(t, m.Load())
	t.Cleanup(func() { m.StopAll(time.Now().Add(5 * time.Second)) })
	return m
}

func jar(t *testing.T, files map[string]string) string {
	t.Helper()
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	for name, text := range files {
		w, err := z.Create(name)
		must(t, err)
		_, err = w.Write([]byte(text))
		must(t, err)
	}
	must(t, z.Close())
	return b.String()
}

func TestComplete(t *testing.T) {
	s := paneltest.Open(t, manager(t))
	c := &Commands{}
	if got := c.Complete(t.Context(), s, ""); got.Ready || len(got.Items) > 0 {
		t.Fatalf("a stopped server completes: %+v", got)
	}
	version := s.Config().Version
	paneltest.Write(t, s, "versions/0.1/server-0.1.jar", jar(t, map[string]string{"assets/minecraft/lang/en_us.json": `{"item.minecraft.old":"Old"}`}))
	paneltest.Write(t, s, "versions/"+version+"/server-"+version+".jar", jar(t, map[string]string{
		"assets/minecraft/lang/en_us.json":                   `{"item.minecraft.apple":"Apple","item.minecraft.apple.desc":"?","block.minecraft.stone":"Stone","effect.duration.infinite":"∞"}`,
		"data/minecraft/advancement/story/root.json":         "{}",
		"data/minecraft/advancement/recipes/misc/stick.json": "{}",
	}))
	paneltest.Write(t, s, "mods/more.jar", jar(t, map[string]string{"assets/more/lang/en_us.json": `{"item.more.ruby":"Ruby"}`}))
	paneltest.Write(t, s, "mods/broken.jar", "no zip")
	paneltest.Running(t, s)
	must(t, s.Command("Steve joined the game"))
	fakes.WaitFor(t, "Steve", func() bool { return len(s.Look().Players) == 1 })

	players := "@a @e @p @r Steve"
	for _, x := range []struct{ text, items, usage string }{
		{"", "advancement eco execute gamemode gamerule give kick say setblock stop teleport tp", ""},
		{"give ", players, "<targets> <item> [<count>]"},
		{"/give ", players, "<targets> <item> [<count>]"},
		{"minecraft:give ", players, "<targets> <item> [<count>]"},
		{"give @a[name=\"a b\"] ", "apple more:ruby stone", "<item> [<count>]"},
		{"give @a[name=\"a ", "", ""},
		{"give Steve apple ", "", "[<count>]"},
		{"give Steve apple 1 ", "", ""},
		{"kick ", "Steve", "<targets> [<reason>]"},
		{"kick Steve for a ", "", "[<reason>]"},
		{"say it's ", "", "<message>"},
		{"eco give ", "Steve", "[<args>]"},
		{"nothing ", "", ""},
		{"gamemode ", "adventure creative spectator survival", "<gamemode> [<target>]"},
		{"gamerule ", "pvp random_tick_speed", ""},
		{"gamerule pvp ", "false true", "[<value>]"},
		{"gamerule random_tick_speed ", "", "[<value>]"},
		{"advancement grant ", players, "<targets> (only|everything)"},
		{"advancement grant Steve ", "everything only", ""},
		{"advancement grant Steve only ", "story/root", "<advancement> [<criterion>]"},
		{"advancement grant Steve everything ", "", ""},
		{"tp ", players, "(<location>|<destination>|<targets>)"},
		{"setblock 1 ", "", "<y> <z> <block> [destroy|keep]"},
		{"setblock 1 2 3 ", "stone", "<block> [destroy|keep]"},
		{"setblock 1 2 3 stone ", "destroy keep", ""},
		{"execute ", "as positioned run", ""},
		{"execute as @a ", "as positioned run", ""},
		{"execute positioned 1 2 3 as @a run give ", players, "<targets> <item> [<count>]"},
		{"execute run ", "advancement eco execute gamemode gamerule give kick say setblock stop teleport tp", ""},
	} {
		got := c.Complete(t.Context(), s, x.text)
		if !got.Ready || strings.Join(got.Items, " ") != x.items || got.Usage != x.usage {
			t.Errorf("%q gives %+v\nwant %q, %q", x.text, got, x.items, x.usage)
		}
	}
	console := paneltest.Console(s)
	for _, hidden := range []string{"System chat", "craftwarden", "/give"} {
		if strings.Contains(console, hidden) {
			t.Errorf("the console shows %q:\n%s", hidden, console)
		}
	}
}

// What a person asks for with "help" is shown to them.
func TestOwnHelpIsShown(t *testing.T) {
	s := paneltest.Open(t, manager(t))
	paneltest.Running(t, s)
	c := &Commands{}
	must(t, s.Command("help gamerule"))
	if got := c.Complete(t.Context(), s, "advancement grant Steve "); len(got.Items) != 2 {
		t.Fatalf("%+v", got)
	}
	must(t, s.Command("help"))
	fakes.WaitFor(t, "the person's answers", func() bool {
		console := paneltest.Console(s)
		return strings.Count(console, "/gamerule random_tick_speed") == 1 && strings.Count(console, "/say <message>") == 1
	})
}

// A server that does not answer holds nobody up for long, is not asked again
// and again, and its answer is still kept out of the console.
func TestSlowServer(t *testing.T) {
	s := paneltest.Open(t, manager(t))
	paneltest.Running(t, s)
	c := &Commands{}
	must(t, s.Command("hang")) // for a minute
	for range 3 {
		ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
		got := c.Complete(ctx, s, "")
		cancel()
		if got.Ready {
			t.Fatalf("%+v", got)
		}
	}
	if s.Ask(s.Look().Run, []string{"help"}, nil) {
		t.Fatal("asked twice at once")
	}
	// A new run is asked anew.
	must(t, s.Kill())
	paneltest.WaitState(t, s, server.StateStopped)
	paneltest.StartRunning(t, s)
	if got := c.Complete(t.Context(), s, ""); !got.Ready || !slices.Contains(got.Items, "give") {
		t.Fatalf("%+v", got)
	}
}

func TestPaperAndBedrock(t *testing.T) {
	m := manager(t)
	c := &Commands{}
	paneltest.Open(t, m)
	paper := paneltest.Named(t, m, "paper", platform.KindPaper)
	paneltest.Running(t, paper)
	if got := c.Complete(t.Context(), paper, "eco"); !got.Ready {
		t.Fatalf("%+v", got)
	}

	paneltest.Bedrock(t, m)
	bedrock := paneltest.NewBedrock(t, m)
	paneltest.Running(t, bedrock)
	for _, x := range []struct{ text, items, usage string }{
		{"", "deop gamerule tell", ""},
		{"gamerule ", "locatorbar", ""},
		{"gamerule locatorbar ", "false true", "[value: Boolean]"},
		{"tell ", "@a @e @p @r", "<target: target> <message: message>"},
	} {
		got := c.Complete(t.Context(), bedrock, x.text)
		if !got.Ready || strings.Join(got.Items, " ") != x.items || got.Usage != x.usage {
			t.Errorf("%q gives %+v\nwant %q, %q", x.text, got, x.items, x.usage)
		}
	}
	if console := paneltest.Console(bedrock); strings.Contains(console, "help") || strings.Contains(console, "/deop") {
		t.Errorf("the console shows\n%s", console)
	}
}

// As Minecraft 1.12.2 writes them.
func TestOldUsages(t *testing.T) {
	all := &answer{paged: true, lines: []string{
		"advancement <grant|revoke|test> <player>",
		"effect <player> <effect> [seconds] OR /effect <player> clear",
		"banlist [ips|players]", "ban <name> [reason ...]",
	}}
	for _, x := range []struct{ text, want string }{
		{"advancement", "<grant|revoke|test> <player>"},
		{"advancement grant", "<player>"},
		{"effect Bob", "<effect> [seconds] / clear"},
		{"banlist", "[ips|players]"},
		{"ban Bob for a", "[reason ...]"},
	} {
		typed, _ := words(x.text)
		at, _, ok := follow(typed, all, func(string) *answer { t.Error("asked for more"); return nil })
		var got []string
		for _, u := range at {
			got = append(got, u.String())
		}
		if !ok || strings.Join(got, " / ") != x.want {
			t.Errorf("%q goes on as %q, want %q", x.text, got, x.want)
		}
	}
}

// What is typed for an argument never reaches the server's log.
func TestAsksWithoutWhatWasTyped(t *testing.T) {
	all := &answer{lines: []string{"login <name> <password> (now|later)"}}
	var asked []string
	follow([]string{"login", "Bob", "hunter2", "now"}, all, func(path string) *answer {
		asked = append(asked, path)
		return &answer{lines: []string{}}
	})
	if !slices.Equal(asked, []string{"login 1 1"}) {
		t.Fatalf("asked %q", asked)
	}
}

func FuzzUsage(f *testing.F) {
	f.Add("<a> (b|<c d>) [<e>] -> x", "x \"y [z", true)
	f.Add("(((", "]]] {", false)
	f.Fuzz(func(t *testing.T, line, typed string, paged bool) {
		split, _ := words(typed)
		at := []usage{parseUsage(line, paged)}
		for _, w := range split {
			at, _ = step("c", at, w)
		}
	})
}
