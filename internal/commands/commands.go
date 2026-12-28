// Package commands completes what is typed at a server's console. What commands
// there are it asks the running server itself, with Minecraft's "help", so that
// those of plugins and mods are among them. It asks when someone first types,
// and remembers the answers until the server stops.
package commands

import (
	"context"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"craftwarden/internal/auth"
	"craftwarden/internal/platform"
	"craftwarden/internal/server"
	"craftwarden/internal/webapi"
)

const (
	patience  = 3 * time.Second // for one request; the answer is kept if it comes later
	giveUp    = time.Minute     // after which lines are no longer taken for an answer
	maxAnswer = 20000           // lines
	maxPages  = 200
	pagesOnce = 20 // asked for at a time
	maxJumps  = 100
	maxUsage  = 200
)

// Completions are what can come next.
type Completions struct {
	Ready bool     `json:"ready"` // false while Minecraft has not answered yet
	Items []string `json:"items"`
	Usage string   `json:"usage"` // how the command goes on; empty if Items says it all
}

// Commands knows the commands of each server.
type Commands struct{ servers server.Kept[known] }

// known is what one run of a server has answered.
type known struct {
	mu      sync.Mutex
	run     int64
	answers map[string]*answer // by what was asked about; "" is all commands
	asking  *answer            // the one that is waited for
	ids     func() map[string][]string
}

type answer struct {
	done  chan struct{} // closed once the rest is there
	lines []string      // each without its slash
	paged bool
}

func Routes(a *webapi.API, m *server.Manager) {
	c := &Commands{}
	m.ForServer(a, "GET /api/servers/{id}/completions", auth.PermCommand, func(s *server.Server, call *webapi.Call) (any, error) {
		return c.Complete(call.R.Context(), s, call.R.URL.Query().Get("text")), nil
	})
}

// Complete is what can come after text, which is what was typed up to a space.
func (c *Commands) Complete(ctx context.Context, s *server.Server, text string) Completions {
	ctx, cancel := context.WithTimeout(ctx, patience)
	defer cancel()
	typed, whole := words(strings.TrimPrefix(strings.TrimLeft(text, " "), "/"))
	look := s.Look()
	if look.State != server.StateRunning || look.Run == 0 {
		return Completions{Items: []string{}}
	}
	out := Completions{Ready: true, Items: []string{}}
	if !whole {
		return out
	}
	k := c.servers.Of(s, func() *known { return &known{} })
	ids := k.begin(s, look.Run)
	all := k.ask(ctx, s, look, "")
	if all == nil {
		return Completions{Items: []string{}}
	}
	at, command, ok := follow(typed, all, func(path string) *answer { return k.ask(ctx, s, look, path) })
	if !ok {
		return Completions{Items: []string{}}
	}
	w := world{players: look.Players, commands: names(all), paged: all.paged,
		ids: func(kind string) []string { return ids()[kind] }}
	if at == nil { // at the start of a command
		out.Items = w.commands
		return out
	}
	var usages []string
	for _, u := range at {
		if len(u) == 0 {
			continue
		}
		explain := false
		for _, one := range u[0].choices {
			if one.arg {
				explain = true
				out.Items = append(out.Items, w.values(command, typed, one)...)
			} else {
				out.Items = append(out.Items, one.text)
			}
		}
		if text := u.String(); explain && !slices.Contains(usages, text) {
			usages = append(usages, text)
		}
	}
	out.Items = tidy(out.Items)
	out.Usage = strings.Join(usages, "  or  ")
	if len(out.Usage) > maxUsage {
		out.Usage = strings.ToValidUTF8(out.Usage[:maxUsage], "") + "…"
	}
	return out
}

// follow goes along what was typed. It returns how the command can go on from
// there, or nil at the start of one. ok is false if an answer is missing.
func follow(typed []string, all *answer, ask func(path string) *answer) (at []usage, command string, ok bool) {
	path := ""
	// Where a plugin has a command of the same name, "minecraft:tp" still means
	// Minecraft's own "minecraft:teleport".
	target := func(from, to string) string {
		if space, _, ok := strings.Cut(from, ":"); ok && slices.ContainsFunc(all.lines, func(line string) bool {
			return strings.HasPrefix(line+" ", space+":"+to+" ")
		}) {
			return space + ":" + to
		}
		return to
	}
	begin := func(word string) {
		command, path, at = word, word, []usage{}
		for range maxJumps {
			for _, line := range all.lines {
				// Some old usages hold a second one.
				for one := range strings.SplitSeq(line, " OR /") {
					name, rest, _ := strings.Cut(one, " ")
					if name == command {
						at = append(at, parseUsage(rest, all.paged))
					}
				}
			}
			// Another name for a command only points to it.
			if len(at) == 0 || len(at[0]) != 1 || !at[0][0].jump || at[0][0].to == "" || at[0][0].to == command {
				return
			}
			command = target(command, at[0][0].to)
			path, at = command, []usage{}
		}
	}
	for _, word := range typed {
		if at == nil {
			begin(word)
		} else {
			if i := slices.IndexFunc(at, usage.unsaid); i >= 0 && !all.paged {
				a := ask(path)
				if a == nil {
					return nil, "", false
				}
				if said := detail(a, path, at[i][0].choices); len(said) > 0 {
					at = said
				}
			}
			var sent string
			if at, sent = step(command, at, word); len(at) == 0 {
				return []usage{}, command, true // it is nothing Minecraft told of
			}
			path += " " + sent
		}
		for _, u := range at {
			if len(u) > 0 && u[0].jump {
				if u[0].to == "" {
					at = nil
				} else {
					begin(target(command, u[0].to))
				}
				break
			}
		}
	}
	return at, command, true
}

// detail is what an answer about path says of each choice there. If Minecraft
// did not take a sample in path, the answer is about an earlier place.
func detail(a *answer, path string, choices []choice) (out []usage) {
	for _, line := range a.lines {
		rest, ok := strings.CutPrefix(line, path+" ")
		if !ok {
			continue
		}
		u := parseUsage(rest, false)
		if len(u) == 0 || len(u[0].choices) != 1 || !slices.Contains(choices, u[0].choices[0]) {
			return nil
		}
		out = append(out, u)
	}
	return out
}

// names are the commands there are.
func names(all *answer) []string {
	var out []string
	for _, line := range all.lines {
		name, _, _ := strings.Cut(line, " ")
		out = append(out, name)
	}
	return tidy(out)
}

// tidy sorts, and leaves out "minecraft:give" where there is a "give".
func tidy(items []string) []string {
	slices.Sort(items)
	items = slices.Compact(items)
	plain := map[string]bool{}
	for _, i := range items {
		plain[i] = true
	}
	out := []string{}
	for _, i := range items {
		if _, after, ok := strings.Cut(i, ":"); !ok || !plain[after] {
			out = append(out, i)
		}
	}
	return out
}

// begin forgets what an earlier run answered. It returns what finds the ids.
func (k *known) begin(s *server.Server, run int64) func() map[string][]string {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.run != run {
		k.run, k.answers, k.asking = run, map[string]*answer{}, nil
		k.ids = sync.OnceValue(func() map[string][]string { return readIDs(s) })
	}
	return k.ids
}

// ask is what Minecraft says about a command, or nil if it has not said so in
// time.
func (k *known) ask(ctx context.Context, s *server.Server, look server.Look, path string) *answer {
	for {
		k.mu.Lock()
		if k.run != look.Run {
			k.mu.Unlock()
			return nil
		}
		a, asked := k.answers[path]
		wait := a
		switch {
		case asked:
		case k.asking != nil:
			wait = k.asking // one at a time
		default:
			a = &answer{done: make(chan struct{})}
			k.answers[path], k.asking = a, a
			wait = a
			go k.fetch(s, look, path, a)
		}
		k.mu.Unlock()
		select {
		case <-wait.done:
		case <-ctx.Done():
			return nil
		}
		if wait == a {
			if a.lines == nil { // it could not be asked
				return nil
			}
			return a
		}
	}
}

// fetch gets an answer, however long that takes.
func (k *known) fetch(s *server.Server, look server.Look, path string, a *answer) {
	help := "help"
	if look.Kind == platform.KindPaper {
		help = "minecraft:help" // Paper's own is shorter, and in another form
	}
	lines, pages, ok := exchange(s, look, help, []string{strings.TrimSpace(help + " " + path)})
	for from := 2; ok && path == "" && from <= min(pages, maxPages); from += pagesOnce {
		var ask []string
		for page := from; page < from+pagesOnce && page <= pages; page++ {
			ask = append(ask, help+" "+strconv.Itoa(page))
		}
		var more []string
		more, _, ok = exchange(s, look, help, ask)
		lines = append(lines, more...)
	}
	if path == "" && len(lines) == 0 {
		ok = false // the mark was the answer to a person's own "help"
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	if ok {
		a.lines, a.paged = append([]string{}, lines...), pages > 0
	} else if k.run == look.Run {
		delete(k.answers, path)
	}
	if k.asking == a {
		k.asking = nil
	}
	close(a.done)
}

// nothing is no command, so that asking about it marks a place in the console.
const nothing = "craftwarden"

var (
	lineStart = regexp.MustCompile(`^(?:\[[^\]]*\d\d:\d\d:\d\d[^\]]*\](?: \[[^\]]*\]){0,2}:? |\d{4}-\d\d-\d\d \d\d:\d\d:\d\d \[\w+\] )?(?:System chat: )?(?:§.)*`)
	unknown   = regexp.MustCompile(`^(?:Unknown command|Syntax error: .*>>` + nothing + `<<)`)
	pageOf    = regexp.MustCompile(`^--- Showing help page \d+ of (\d+) `)
)

// exchange sends questions and returns the usages in the answers. It puts a mark
// before and after them, so that what people ask for themselves stays theirs.
func exchange(s *server.Server, look server.Look, help string, questions []string) (lines []string, pages int, ok bool) {
	mark := help + " " + nothing
	done := make(chan struct{})
	marks, until := 0, time.Now().Add(giveUp)
	sent := s.Ask(look.Run, slices.Concat([]string{mark}, questions, []string{mark}), func(line string) (bool, bool) {
		if time.Now().After(until) || len(lines) > maxAnswer {
			close(done)
			return false, true
		}
		text := line[len(lineStart.FindString(line)):]
		if unknown.MatchString(text) {
			if marks++; marks == 2 {
				ok = true
				close(done)
			}
			return true, marks == 2
		}
		if marks == 0 {
			return false, false
		}
		if m := pageOf.FindStringSubmatch(text); m != nil {
			pages, _ = strconv.Atoi(m[1])
			return true, false
		}
		if usage, found := strings.CutPrefix(text, "/"); found {
			lines = append(lines, usage)
			return true, false
		}
		return strings.HasPrefix(text, "Tip: "), false
	})
	if !sent {
		return nil, 0, false
	}
	select {
	case <-done:
		return lines, pages, ok
	case <-look.Exited:
		return nil, 0, false
	}
}
