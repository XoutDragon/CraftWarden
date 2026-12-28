// Package optimize is the Optimize button: it looks at a server and at how it
// has been running, and suggests settings that suit it. It changes nothing.
package optimize

import (
	"cmp"
	"context"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"craftwarden/internal/apierr"
	"craftwarden/internal/auth"
	"craftwarden/internal/platform"
	"craftwarden/internal/server"
	"craftwarden/internal/system"
	"craftwarden/internal/webapi"
)

const (
	maxPlayers = 1000
	// Without a number given, advice is for this many or fewer.
	usualPlayers = 10
	// How long a server may take to say how fast it runs.
	patience = 3 * time.Second
	// The first version with "tick query".
	tickSince = "1.20.3"
)

func Routes(a *webapi.API, m *server.Manager) {
	m.ForServer(a, "GET /api/servers/{id}/optimize", auth.PermView, func(s *server.Server, c *webapi.Call) (any, error) {
		players := 0
		if text := c.R.URL.Query().Get("players"); text != "" {
			n, err := strconv.Atoi(text)
			if err != nil || n < 1 {
				return nil, apierr.Invalid("give the number of players as a whole number, 1 or more")
			}
			players = n
		}
		return Check(c.R.Context(), m, s, players)
	})
}

// Check looks at a server. players is how many are expected at once, or 0.
func Check(ctx context.Context, m *server.Manager, s *server.Server, players int) (Advice, error) {
	if !m.Installer.Program(s.Config().Kind).Java() {
		return Advice{}, apierr.Conflict("a Bedrock server has no memory limit and doesn't say how fast it runs, so there is nothing to check")
	}
	if players < 0 || players > maxPlayers {
		return Advice{}, apierr.Invalid("the number of players can be 1 to " + strconv.Itoa(maxPlayers))
	}
	look, view, load := s.Look(), s.View(), s.Load()
	props, err := s.Properties()
	if err != nil {
		return Advice{}, err
	}
	number := func(key string) int {
		n, _ := strconv.Atoi(platform.GetProp(props, key, ""))
		return n
	}
	f := facts{
		kind: look.Kind, version: look.Version,
		limitMB: look.MemoryMB, computerMB: system.TotalMemoryMB(),
		view: number("view-distance"), simulation: number("simulation-distance"),
		load: load, running: look.State == server.StateRunning, needsRestart: view.NeedsRestart,
	}
	f.players = cmp.Or(players, max(load.MostPlayers, min(cmp.Or(number("max-players"), usualPlayers), usualPlayers)))
	for _, k := range m.Installer.Kinds() {
		if k.ID == look.Kind {
			f.takes = k.Content
		}
	}
	if f.addons, f.lithium, err = addons(s, f.takes); err != nil {
		return Advice{}, err
	}
	for _, other := range append(m.All(), m.Hooks.Others()...) {
		if o := other.View(); other != s && o.StartedAt != nil {
			f.othersMB += max(o.MemoryMB, int(o.UsedMB))
		}
	}
	// Minecraft pauses while nobody is online, so it would say nothing useful.
	if f.running && len(look.Players) > 0 && platform.CompareVersions(look.Version, tickSince) >= 0 {
		f.tickMS = tickTime(ctx, s, look)
	}
	return advise(f), nil
}

// addons counts the mods or plugins that are turned on.
func addons(s *server.Server, folder string) (n int, lithium bool, err error) {
	if folder == platform.ContentNone {
		return 0, false, nil
	}
	list, err := os.ReadDir(filepath.Join(s.FilesDir(), folder))
	if err != nil && !os.IsNotExist(err) {
		return 0, false, err
	}
	for _, e := range list {
		name := strings.ToLower(e.Name())
		if e.IsDir() || !strings.HasSuffix(name, ".jar") {
			continue
		}
		n++
		lithium = lithium || strings.HasPrefix(name, "lithium")
	}
	return n, lithium, nil
}

var (
	lineStart = regexp.MustCompile(`^(?:(?:\[[^\]]*\] ?)+:? ?)?(?:System chat: )?`)
	// Some systems print a decimal comma.
	average = regexp.MustCompile(`^Average time per tick: (\d+(?:[.,]\d+)?)ms`)
)

// tickTime asks the server how many milliseconds one step of the game took on
// average over the last 100. It is 0 if the server doesn't say.
func tickTime(ctx context.Context, s *server.Server, look server.Look) float64 {
	until := time.Now().Add(patience)
	answer := make(chan float64, 1)
	ms, begun := 0.0, false
	sent := s.Ask(look.Run, []string{"tick query"}, func(line string) (taken, done bool) {
		if time.Now().After(until) {
			return false, true
		}
		text := line[len(lineStart.FindString(line)):]
		switch {
		case strings.HasPrefix(text, "The game is "):
			begun = true
			return true, false
		case !begun:
			return false, false
		case strings.HasPrefix(text, "Percentiles: "):
			answer <- ms
			return true, true
		}
		if m := average.FindStringSubmatch(text); m != nil {
			ms, _ = strconv.ParseFloat(strings.Replace(m[1], ",", ".", 1), 64)
			return true, false
		}
		return strings.HasPrefix(text, "Target tick rate: "), false
	})
	if !sent {
		return 0
	}
	select {
	case ms := <-answer:
		return ms
	case <-look.Exited:
	case <-ctx.Done():
	case <-time.After(patience):
	}
	return 0
}
