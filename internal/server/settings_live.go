package server

// Saving settings while a server runs: what can be is changed on the spot,
// through Minecraft's Server Management Protocol (1.21.9 and later) or a
// console command, and the rest waits for a restart.

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"craftwarden/internal/platform"

	"github.com/coder/websocket"
)

// SettingsResult says what happened to settings saved on a running server.
// Both lists are empty when it isn't running.
type SettingsResult struct {
	Applied []string `json:"applied"` // already in effect
	Restart []string `json:"restart"` // in effect after a restart
}

const (
	managementSince  = "1.21.9" // the first release with the protocol
	managementPrefix = "management-server-"
	managementSecret = managementPrefix + "secret"
)

// Minecraft prints this early in its start. It is matched from the start of the
// line, so nothing a player types can pass for it.
var managementRE = regexp.MustCompile(`^\[[^\]]*\](?: \[[^\]]*\])*:? Json-RPC Management connection listening on [^ ]*:(\d{1,5})$`)

// protocolSetting is one setting the protocol can change.
type protocolSetting struct {
	method, param string
	value         func(string) (any, bool)
}

func boolValue(v string) (any, bool) { return v == "true", v == "true" || v == "false" }

func intValue(lowest, highest int) func(string) (any, bool) {
	return func(v string) (any, bool) {
		n, err := strconv.Atoi(v)
		return n, err == nil && n >= lowest && n <= highest
	}
}

// nameValue accepts one of a list of names, or its number, which old files hold.
func nameValue(names ...string) func(string) (any, bool) {
	return func(v string) (any, bool) {
		if n, err := strconv.Atoi(v); err == nil && n >= 0 && n < len(names) {
			return names[n], true
		}
		v = strings.ToLower(v)
		return v, slices.Contains(names, v)
	}
}

var (
	difficultyValue = nameValue("peaceful", "easy", "normal", "hard")
	gameModeValue   = nameValue("survival", "creative", "adventure", "spectator")
)

// The player idle timeout is left out: the protocol calls its number seconds
// and Minecraft treats it as minutes, so the command is used instead.
var protocolSettings = map[string]protocolSetting{
	"motd":                              {"motd", "message", func(v string) (any, bool) { return v, true }},
	"max-players":                       {"max_players", "max", intValue(0, 1<<31-1)},
	"difficulty":                        {"difficulty", "difficulty", difficultyValue},
	"gamemode":                          {"game_mode", "mode", gameModeValue},
	"force-gamemode":                    {"force_game_mode", "force", boolValue},
	"view-distance":                     {"view_distance", "distance", intValue(3, 32)},
	"simulation-distance":               {"simulation_distance", "distance", intValue(3, 32)},
	"white-list":                        {"use_allowlist", "use", boolValue},
	"enforce-whitelist":                 {"enforce_allowlist", "enforce", boolValue},
	"spawn-protection":                  {"spawn_protection_radius", "radius", intValue(0, 1<<31-1)},
	"allow-flight":                      {"allow_flight", "allow", boolValue},
	"pause-when-empty-seconds":          {"pause_when_empty_seconds", "seconds", intValue(-1<<31, 1<<31-1)},
	"accepts-transfers":                 {"accept_transfers", "accept", boolValue},
	"hide-online-players":               {"hide_online_players", "hide", boolValue},
	"enable-status":                     {"status_replies", "enable", boolValue},
	"entity-broadcast-range-percentage": {"entity_broadcast_range", "percentage_points", intValue(10, 1000)},
	"op-permission-level":               {"operator_user_permission_level", "level", intValue(1, 4)},
	"status-heartbeat-interval":         {"status_heartbeat_interval", "seconds", intValue(0, 1<<31-1)},
}

// liveCommand is the console command that changes a setting on a running
// server, and whether Minecraft then writes the new value to
// server.properties itself.
func liveCommand(java bool, key, value string) (command string, saved, ok bool) {
	on := map[string]string{"true": "on", "false": "off"}[value]
	switch {
	case key == "difficulty":
		if v, ok := difficultyValue(value); ok {
			return "difficulty " + v.(string), false, true
		}
	case java && key == "white-list" && on != "":
		return "whitelist " + on, true, true
	case java && key == "gamemode":
		if v, ok := gameModeValue(value); ok {
			return "defaultgamemode " + v.(string), false, true
		}
	case java && key == "player-idle-timeout":
		if n, ok := intValue(0, 1<<31-1)(value); ok {
			return fmt.Sprintf("setidletimeout %d", n), true, true
		}
	// Bedrock's commands change the running server and never the file.
	case !java && key == "allow-list" && on != "":
		return "allowlist " + on, false, true
	case !java && key == "max-players":
		if n, ok := intValue(1, 1<<31-1)(value); ok {
			return fmt.Sprintf("setmaxplayers %d", n), false, true
		}
	case !java && key == "allow-cheats" && on != "":
		return "changesetting allow-cheats " + value, false, true
	}
	return "", false, false
}

// management is a connection to a running server's management protocol.
type management struct {
	ws *websocket.Conn
	id int
}

func dialManagement(ctx context.Context, port int, secret string) (*management, error) {
	ws, _, err := websocket.Dial(ctx, "ws://"+net.JoinHostPort("127.0.0.1", strconv.Itoa(port)), &websocket.DialOptions{
		HTTPHeader: http.Header{"Authorization": {"Bearer " + secret}},
		HTTPClient: &http.Client{Transport: &http.Transport{}}, // never through a proxy
	})
	if err != nil {
		return nil, err
	}
	ws.SetReadLimit(1 << 20)
	return &management{ws: ws}, nil
}

func (c *management) call(ctx context.Context, s protocolSetting, value any) error {
	c.id++
	req, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": c.id, "method": "minecraft:serversettings/" + s.method + "/set",
		"params": map[string]any{s.param: value},
	})
	if err != nil {
		return err
	}
	if err := c.ws.Write(ctx, websocket.MessageText, req); err != nil {
		return err
	}
	for {
		_, b, err := c.ws.Read(ctx)
		if err != nil {
			return err
		}
		var res struct {
			ID    int             `json:"id"`
			Error json.RawMessage `json:"error"`
		}
		if json.Unmarshal(b, &res) != nil || res.ID != c.id {
			continue // a notification
		}
		if res.Error != nil {
			return errors.New(string(res.Error))
		}
		return nil
	}
}

// applyLive changes what it can on the running server. saved holds the names
// Minecraft has written to server.properties itself.
func (s *Server) applyLive(changes []platform.Property) (applied, saved map[string]bool) {
	applied, saved = map[string]bool{}, map[string]bool{}
	s.mu.Lock()
	ready := s.cmd != nil && s.state == StateRunning && !s.trial
	java, port, secret := s.programLocked().Java(), s.mgmtPort, s.mgmtSecret
	// Bedrock refuses its allowlist when it doesn't check accounts.
	offline := false
	if !java {
		props, _ := s.programLocked().ReadSettings(s.PropsPath())
		offline = platform.GetProp(props, "online-mode", "") == "false"
	}
	s.mu.Unlock()
	if !ready {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var protocol *management
	if java && port != 0 {
		var err error
		if protocol, err = dialManagement(ctx, port, secret); err != nil {
			s.AddLine("[CraftWarden] Could not reach the server's management port: " + err.Error())
		} else {
			defer protocol.ws.CloseNow()
		}
	}
	for _, c := range changes {
		if p, ok := protocolSettings[c.Key]; ok && protocol != nil {
			if v, ok := p.value(c.Value); ok {
				err := protocol.call(ctx, p, v)
				if err == nil {
					applied[c.Key], saved[c.Key] = true, true
					continue
				}
				s.AddLine("[CraftWarden] Could not change " + c.Key + " while the server runs: " + err.Error())
			}
		}
		if offline && c.Key == "allow-list" {
			continue
		}
		if command, kept, ok := liveCommand(java, c.Key, c.Value); ok && s.Command(command) == nil {
			applied[c.Key], saved[c.Key] = true, kept
		}
	}
	return
}

// prepareManagementLocked turns the management protocol on for this run, on
// this computer only and with a new secret. A server whose owner has turned it
// on for something of their own is left alone.
func (s *Server) prepareManagementLocked() error {
	s.mgmtPort, s.mgmtSecret = 0, ""
	run := s.programLocked()
	// A network's proxy is Java too, but has no server.properties.
	if !run.Java() || s.cfg.Kind == KindProxy || platform.CompareVersions(s.cfg.Version, managementSince) < 0 {
		return nil
	}
	props, err := run.ReadSettings(s.PropsPath())
	if err != nil {
		return err
	}
	if platform.GetProp(props, managementPrefix+"enabled", "") == "true" {
		return nil
	}
	secret := rand.Text() + rand.Text() // letters and digits; Minecraft wants 40
	secret = secret[:40]
	var ours, before []platform.Property
	for _, p := range [][3]string{ // name, ours, Minecraft's default
		{"enabled", "true", "false"},
		{"host", "127.0.0.1", "localhost"},
		{"port", "0", "0"},               // Minecraft picks one and says which
		{"tls-enabled", "false", "true"}, // the connection never leaves this computer
		{"allowed-origins", "", ""},      // so no web page can connect
		{"secret", secret, ""},
	} {
		key := managementPrefix + p[0]
		was := platform.GetProp(props, key, p[2])
		if p[0] == "secret" {
			was = "" // an old one has no further use
		}
		ours, before = append(ours, platform.Property{Key: key, Value: p[1]}), append(before, platform.Property{Key: key, Value: was})
	}
	// Saved first, so the file is put back even if CraftWarden dies.
	s.cfg.ManagementBefore = before
	if err := s.saveLocked(); err != nil {
		return err
	}
	if err := run.ChangeSettings(s.PropsPath(), ours); err != nil {
		return err
	}
	s.mgmtSecret = secret
	return nil
}

// Unwritten is what server.properties should hold once its server has stopped,
// and may not yet.
func (c Config) Unwritten() []platform.Property {
	return append(slices.Clone(c.ManagementBefore), c.Pending...)
}

// settleSettingsLocked finishes the settings file. Only call it when nothing is
// running the server, which CheckUnused tells after CraftWarden was killed:
// Minecraft would write over it. It puts the management settings back, and writes again what was
// saved while the server ran: Minecraft rewrites the whole file from memory
// when a setting changes, which drops anything it has not read.
func (s *Server) settleSettingsLocked() error {
	changes := s.cfg.Unwritten()
	if len(changes) == 0 {
		return nil
	}
	if err := s.programLocked().ChangeSettings(s.PropsPath(), changes); err != nil {
		return err
	}
	s.cfg.ManagementBefore, s.cfg.Pending = nil, nil
	return s.saveLocked()
}

// keepPendingLocked remembers which saved settings Minecraft won't write
// itself.
func (s *Server) keepPendingLocked(changes []platform.Property, saved map[string]bool) error {
	// A Minecraft left over from before CraftWarden was killed counts as running.
	unwritten := s.cmd != nil || len(s.cfg.Unwritten()) > 0
	pending := slices.Clone(s.cfg.Pending)
	for _, c := range changes {
		pending = slices.DeleteFunc(pending, func(p platform.Property) bool { return p.Key == c.Key })
		if unwritten && !saved[c.Key] {
			pending = append(pending, c)
		}
	}
	if slices.Equal(pending, s.cfg.Pending) {
		return nil
	}
	s.cfg.Pending = pending
	return s.saveLocked()
}
