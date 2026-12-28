package player

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"craftwarden/internal/fakes"
	"craftwarden/internal/paneltest"
	"craftwarden/internal/platform"
	"craftwarden/internal/server"
)

var (
	must  = fakes.Must
	write = paneltest.Write
)

func TestMain(m *testing.M) { fakes.Main(m) }

func testServer(t *testing.T, kind string) *server.Server {
	t.Helper()
	m, err := server.NewManager(t.TempDir())
	must(t, err)
	must(t, m.Load())
	s := paneltest.Open(t, m)
	paneltest.Change(t, s, func(c *server.Config) { c.Kind = kind })
	t.Cleanup(func() { m.StopAll(time.Now().Add(5 * time.Second)) })
	return s
}

func players(t *testing.T, s *server.Server) (List, map[string]Player) {
	t.Helper()
	list, err := Of(s)
	must(t, err)
	by := map[string]Player{}
	for _, p := range list.Players {
		by[p.Name] = p
	}
	return list, by
}

func names(list List) string {
	var out []string
	for _, p := range list.Players {
		out = append(out, p.Name)
	}
	return strings.Join(out, " ")
}

const (
	alex  = "11111111-1111-4111-8111-111111111111"
	steve = "22222222-2222-4222-8222-222222222222"
	zoe   = "33333333-3333-4333-8333-333333333333"
)

func TestPlayers(t *testing.T) {
	s := testServer(t, platform.KindPaper)
	write(t, s, "server.properties", "white-list=true\nlevel-name=my world\n")
	write(t, s, "usercache.json", `[{"name":"Alex","uuid":"`+alex+`"},{"name":"Steve","uuid":"`+steve+`"},{"name":"Bad","uuid":"../../../ops"}]`)
	write(t, s, "ops.json", `[{"name":"Steve","uuid":"`+steve+`","level":4}]`)
	write(t, s, "whitelist.json", `[{"name":"Zoe","uuid":"`+zoe+`"}]`)
	write(t, s, "banned-players.json", `[
		{"name":"Mean","uuid":"","reason":"griefing","expires":"forever"},
		{"name":"Sorry","uuid":"","reason":"spam","expires":"2020-01-01 00:00:00 +0000"}]`)
	// Where Minecraft 26.1 keeps them, and where older ones did.
	write(t, s, "my world/players/data/"+alex+".dat", "x")
	write(t, s, "my world/playerdata/"+zoe+".dat", "x")
	day := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	must(t, os.Chtimes(filepath.Join(s.FilesDir(), "my world/players/data", alex+".dat"), day, day))
	must(t, os.Chtimes(filepath.Join(s.FilesDir(), "my world/playerdata", zoe+".dat"), day.AddDate(0, 1, 0), day.AddDate(0, 1, 0)))
	s.Inside(func(in server.Inside) { *in.Players = []string{"steve"} })

	list, by := players(t, s)
	if !list.OnlyAllowed || !list.Bans || list.More {
		t.Errorf("%+v", list)
	}
	if got := names(list); got != "steve Zoe Alex Bad Mean Sorry" {
		t.Errorf("order %q", got)
	}
	if p := by["steve"]; !p.Online || !p.Operator || p.Allowed {
		t.Errorf("%+v", p)
	}
	if p := by["Alex"]; p.LastSeen == nil || !p.LastSeen.Equal(day) || p.Online {
		t.Errorf("%+v", p)
	}
	if p := by["Zoe"]; p.LastSeen == nil || !p.Allowed {
		t.Errorf("%+v", p)
	}
	if p := by["Mean"]; !p.Banned || p.Reason != "griefing" || p.LastSeen != nil {
		t.Errorf("%+v", p)
	}
	if by["Sorry"].Banned {
		t.Error("a ban that ran out still counts")
	}
}

func TestPlayersOnBedrock(t *testing.T) {
	s := testServer(t, platform.KindBedrock)
	write(t, s, "server.properties", "allow-list=true\n")
	write(t, s, "allowlist.json", `[{"name":"Some One","xuid":"12"},{"name":"Other","xuid":"13"}]`)
	write(t, s, "permissions.json", `[{"permission":"operator","xuid":"12"},{"permission":"member","xuid":"13"}]`)
	list, by := players(t, s)
	if !list.OnlyAllowed || list.Bans || !by["Some One"].Operator || !by["Some One"].Allowed || by["Other"].Operator {
		t.Errorf("%+v", list)
	}
}

func TestPlayersWithoutReadableLists(t *testing.T) {
	s := testServer(t, platform.KindVanilla)
	write(t, s, "server.properties", "motd=x\n")
	write(t, s, "ops.json", `{"not":"a list"}`)
	write(t, s, "secret.json", `[{"name":"Hidden"}]`)
	if err := os.Symlink("secret.json", filepath.Join(s.FilesDir(), "whitelist.json")); err != nil {
		t.Log(err) // Windows may not allow it
	}
	if list, _ := players(t, s); len(list.Players) != 0 {
		t.Errorf("%+v", list)
	}
}

func TestDamagedListsAreTold(t *testing.T) {
	s := testServer(t, platform.KindPaper)
	write(t, s, "ops.json", "")
	write(t, s, "banned-players.json", `[{"name":"Mean"},{"name":"X","expires":5}]`)
	write(t, s, "whitelist.json", `[{"name":"Zoe","uuid":"`+strings.Repeat("a", maxFile)+`"}]`)
	list, by := players(t, s)
	if got := strings.Join(list.Unread, " "); got != "whitelist.json banned-players.json" {
		t.Errorf("unread %q", got)
	}
	if !by["Mean"].Banned {
		t.Error("a damaged entry hides the other bans")
	}
}

func TestTwoAccountsWithOneName(t *testing.T) {
	s := testServer(t, platform.KindPaper)
	// Bob gave up his name, which Steve's account has now. Alex was Al.
	write(t, s, "usercache.json", `[{"name":"Bob","uuid":"`+steve+`"},{"name":"Alex","uuid":"`+alex+`"}]`)
	write(t, s, "ops.json", `[{"name":"Bob","uuid":"`+zoe+`"},{"name":"Al","uuid":"`+strings.ToUpper(alex)+`"}]`)
	s.Inside(func(in server.Inside) { *in.Players = []string{"Bob"} })
	list, by := players(t, s)
	if len(list.Players) != 3 || !by["Alex"].Operator || by["Alex"].Former {
		t.Fatalf("%+v", list.Players)
	}
	for _, p := range list.Players[:1] {
		if p.Name != "Bob" || !p.Online || p.Operator || p.Former {
			t.Errorf("the one who plays: %+v", p)
		}
	}
	for _, p := range list.Players[1:] {
		if p.Name == "Bob" && (p.Online || !p.Operator || !p.Former) {
			t.Errorf("the one before: %+v", p)
		}
	}
}

func TestLongBedrockLists(t *testing.T) {
	s := testServer(t, platform.KindBedrock)
	const n = 40000
	var allowed, may []string
	for i := range n {
		allowed = append(allowed, fmt.Sprintf(`{"name":"p%d","xuid":"%d"}`, i, i+1))
		may = append(may, fmt.Sprintf(`{"xuid":"%d","permission":"operator"}`, i+1))
	}
	write(t, s, "allowlist.json", "["+strings.Join(allowed, ",")+"]")
	write(t, s, "permissions.json", "["+strings.Join(may, ",")+"]")
	start := time.Now()
	list, by := players(t, s)
	if len(list.Players) != n || !by["p39999"].Operator {
		t.Error("not everyone is listed")
	}
	// Going through everyone for each entry took more than a minute.
	if took := time.Since(start); took > 15*time.Second {
		t.Errorf("took %v", took)
	}
}
