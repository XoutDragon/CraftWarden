// Package player is the Players page: who plays on a server, and what its own
// lists say about each of them. It only reads those. Changes are console
// commands, which Minecraft answers itself, so that it never disagrees with its
// files.
package player

import (
	"cmp"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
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
	maxFile = 8 << 20 // of one of Minecraft's lists
	maxSeen = 1000    // players who are on no list
	maxText = 300     // of a reason for a ban
)

// Player is someone who plays or played on the server, or is on a list of it.
type Player struct {
	Name     string     `json:"name"`
	Online   bool       `json:"online"`
	Operator bool       `json:"operator"`
	Allowed  bool       `json:"allowed"` // on the whitelist
	Banned   bool       `json:"banned"`
	Reason   string     `json:"reason"`   // for the ban
	LastSeen *time.Time `json:"lastSeen"` // null if it isn't known
	Former   bool       `json:"former"`   // the name is another account's now, so commands can't reach this one

	id      string
	current bool // Minecraft knows the name as this account's
}

// List is everyone the server knows, those online first.
type List struct {
	OnlyAllowed bool     `json:"onlyAllowed"` // the whitelist is on
	Bans        bool     `json:"bans"`        // Bedrock's server has none
	Players     []Player `json:"players"`
	More        bool     `json:"more"`   // there are more than are listed
	Unread      []string `json:"unread"` // lists that couldn't be read whole, so nothing is known of who is on them
}

// A player's name as a command may carry it: Java's, Floodgate's with a dot in
// front, and Bedrock's with spaces. Anything else could mean more to Minecraft
// than a name, such as @a for everyone.
var plainName = regexp.MustCompile(`^[.*]?\w[\w ]{0,30}$`)

// commandFor is the console command for a change to one player. Making someone
// an operator hands them the commands, so it needs that permission too.
func commandFor(action, name, kind string, user auth.Principal) (string, error) {
	if !plainName.MatchString(name) {
		return "", apierr.Invalid("that is not a player's name")
	}
	bedrock := kind == string(platform.KindBedrock)
	allowlist := "whitelist"
	if bedrock {
		allowlist = "allowlist"
	}
	words := map[string]string{
		"allow": allowlist + " add", "disallow": allowlist + " remove", "kick": "kick",
		"op": "op", "deop": "deop",
	}
	if !bedrock {
		words["ban"], words["unban"] = "ban", "pardon"
	}
	word, ok := words[action]
	if !ok {
		return "", apierr.Invalid("this server can't do that to a player")
	}
	if (action == "op" || action == "deop") && !user.Can(auth.PermCommand) {
		return "", apierr.New(403, "your account can't choose operators; ask an admin")
	}
	if strings.Contains(name, " ") {
		name = `"` + name + `"`
	}
	return word + " " + name, nil
}

// Routes are open to whoever may look after a server's players.
func Routes(a *webapi.API, m *server.Manager) {
	m.ForServer(a, "GET /api/servers/{id}/players", auth.PermPlayers, func(s *server.Server, _ *webapi.Call) (any, error) {
		return Of(s)
	})
	m.ForServer(a, "POST /api/servers/{id}/players", auth.PermPlayers, func(s *server.Server, c *webapi.Call) (any, error) {
		var in struct {
			Action string `json:"action"`
			Name   string `json:"name"`
		}
		if err := webapi.ReadJSON(c.R, &in); err != nil {
			return nil, err
		}
		command, err := commandFor(in.Action, in.Name, s.Look().Kind, c.User)
		if err != nil {
			return nil, err
		}
		c.Detail = command
		return nil, s.Command(command)
	})
}

// entry is a line of any of Minecraft's lists.
type entry struct {
	Name       string `json:"name"`
	UUID       string `json:"uuid"`
	XUID       string `json:"xuid"`
	Reason     string `json:"reason"`
	Expires    string `json:"expires"`
	Permission string `json:"permission"`
}

// readList reads one of the lists, and says whether it could be read whole.
// One that isn't there is empty.
func readList(root *os.Root, name string) ([]entry, bool) {
	// Never through a link, as the rest of the page isn't for admins only.
	f, info, err := system.OpenRegular(root, name)
	if err != nil {
		return nil, errors.Is(err, fs.ErrNotExist)
	}
	defer f.Close()
	if info.Size() == 0 {
		return nil, true
	}
	var out []entry
	if err := json.NewDecoder(io.LimitReader(f, maxFile)).Decode(&out); err != nil {
		// An entry of a wrong type leaves the others as they are.
		var wrong *json.UnmarshalTypeError
		if !errors.As(err, &wrong) {
			out = nil
		}
		return out, false
	}
	return out, true
}

// Of reads the lists of a server.
func Of(s *server.Server) (List, error) {
	look := s.Look()
	java := look.Kind != platform.KindBedrock
	out := List{Bans: java, Players: []Player{}, Unread: []string{}}
	root, err := s.Root()
	if err != nil {
		return out, err
	}
	defer root.Close()

	// An account is known by its id. A list can still have an old name of it,
	// which may be another account's now.
	var all []*Player
	byID, byName := map[string]*Player{}, map[string]*Player{}
	find := func(name, id string) *Player {
		key, id := strings.ToLower(name), strings.ToLower(id)
		if p := byID[id]; p != nil {
			return p
		}
		p := byName[key]
		if p == nil || p.id != "" && id != "" {
			p = &Player{Name: name}
			all = append(all, p)
			if byName[key] == nil {
				byName[key] = p
			}
		}
		if id != "" {
			p.id, byID[id] = id, p
		}
		return p
	}
	read := func(file string) []entry {
		list, ok := readList(root, file)
		if !ok {
			out.Unread = append(out.Unread, file)
		}
		return list
	}
	each := func(file string, fn func(p *Player, e entry)) {
		for _, e := range read(file) {
			if e.Name != "" {
				fn(find(e.Name, cmp.Or(e.UUID, e.XUID)), e)
			}
		}
	}

	for _, name := range look.Players {
		p := find(name, "")
		p.Online, p.current = true, true
	}
	if java {
		props, err := platform.ReadProperties(filepath.Join(s.FilesDir(), "server.properties"))
		if err != nil {
			return out, err
		}
		out.OnlyAllowed = platform.GetProp(props, "white-list", "false") == "true"
		each("usercache.json", func(p *Player, e entry) {
			p.current = p.current || byName[strings.ToLower(e.Name)] == p
		})
		each("ops.json", func(p *Player, _ entry) { p.Operator = true })
		each("whitelist.json", func(p *Player, _ entry) { p.Allowed = true })
		now := time.Now()
		each("banned-players.json", func(p *Player, e entry) {
			if until, err := time.Parse("2006-01-02 15:04:05 -0700", e.Expires); err == nil && until.Before(now) {
				return
			}
			p.Banned, p.Reason = true, shorten(e.Reason)
		})
		lastSeen(s, root, all)
	} else {
		props, err := platform.ReadBedrockProperties(filepath.Join(s.FilesDir(), "server.properties"))
		if err != nil {
			return out, err
		}
		out.OnlyAllowed = platform.GetProp(props, "allow-list", "false") == "true"
		each("allowlist.json", func(p *Player, _ entry) { p.Allowed = true })
		// This list has no names, so only those on the other can be told.
		for _, e := range read("permissions.json") {
			if p := byID[strings.ToLower(e.XUID)]; p != nil && e.Permission == "operator" {
				p.Operator = true
			}
		}
	}
	accounts := map[string]int{}
	for _, p := range all {
		accounts[strings.ToLower(p.Name)]++
	}
	for _, p := range all {
		p.Former = accounts[strings.ToLower(p.Name)] > 1 && !p.current
	}

	var seen []Player
	for _, p := range all {
		if p.Online || p.Operator || p.Allowed || p.Banned {
			out.Players = append(out.Players, *p)
		} else {
			seen = append(seen, *p)
		}
	}
	order(seen)
	if len(seen) > maxSeen {
		seen, out.More = seen[:maxSeen], true
	}
	out.Players = append(out.Players, seen...)
	order(out.Players)
	return out, nil
}

// order puts those online first, then who was there last.
func order(list []Player) {
	at := func(p Player) time.Time {
		if p.LastSeen == nil {
			return time.Time{}
		}
		return *p.LastSeen
	}
	slices.SortFunc(list, func(a, b Player) int {
		if a.Online != b.Online {
			if a.Online {
				return -1
			}
			return 1
		}
		if !a.Online {
			if c := at(b).Compare(at(a)); c != 0 {
				return c
			}
		}
		return strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name))
	})
}

func shorten(text string) string {
	if r := []rune(text); len(r) > maxText {
		return string(r[:maxText]) + "…"
	}
	return text
}

var uuidRE = regexp.MustCompile(`^[0-9a-fA-F]{8}(-[0-9a-fA-F]{4}){3}-[0-9a-fA-F]{12}$`)

// lastSeen fills in when each player's own file was last saved, which is when
// they left.
func lastSeen(s *server.Server, root *os.Root, players []*Player) {
	container, level, err := server.WorldSetting(s.FilesDir())
	if err != nil {
		return // the world is kept elsewhere
	}
	world := path.Join(filepath.ToSlash(container), filepath.ToSlash(level))
	for _, p := range players {
		if !uuidRE.MatchString(p.id) {
			continue
		}
		// Minecraft 26.1 moved these files.
		for _, folder := range []string{"players/data", "playerdata"} {
			info, err := root.Lstat(path.Join(world, folder, strings.ToLower(p.id)+".dat"))
			if err != nil {
				continue
			}
			if at := info.ModTime().UTC(); p.LastSeen == nil || at.After(*p.LastSeen) {
				p.LastSeen = &at
			}
		}
	}
}
