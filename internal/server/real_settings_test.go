package server

import (
	"bufio"
	"context"
	"encoding/binary"
	"encoding/json"
	"io"
	"net"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"craftwarden/internal/platform"
)

// Saves settings on real running servers and checks what took effect. It
// accepts the Minecraft EULA (https://aka.ms/MinecraftEULA), so it only runs
// when asked for.
func TestRealLiveSettings(t *testing.T) {
	if os.Getenv("CRAFTWARDEN_REAL_SERVERS") != "1" {
		t.Skip("set CRAFTWARDEN_REAL_SERVERS=1 to accept the Minecraft EULA and run real servers")
	}
	m, err := openApp(t.TempDir())
	must(t, err)
	t.Cleanup(func() { m.StopAll(time.Now().Add(time.Minute)) })
	port := 45700
	for _, c := range []struct{ kind, version string }{
		{platform.KindVanilla, "26.4"}, {platform.KindPaper, ""}, {platform.KindVanilla, "1.21.9"}, {platform.KindVanilla, "1.21.8"},
	} {
		port++
		t.Run(c.kind+"-"+c.version, func(t *testing.T) {
			if c.version == "" {
				p, err := m.Installer.Platform(c.kind)
				must(t, err)
				list, err := p.Versions(context.Background())
				must(t, err)
				c.version = list[0]
			}
			v, err := m.Create(context.Background(), "Real", c.kind, c.version, 2048)
			must(t, err)
			s := m.Get(v.ID)
			console := func() string {
				lines, _ := s.LinesFrom(0)
				return strings.Join(lines[max(0, len(lines)-60):], "\n")
			}
			wait := func(what string, ok func(View) bool) {
				for end := time.Now().Add(15 * time.Minute); time.Now().Before(end); time.Sleep(200 * time.Millisecond) {
					now := s.View()
					if ok(now) {
						return
					}
					if now.State == StateFailed || now.State == StateCrashed {
						break
					}
				}
				t.Fatalf("waiting for %s: %+v\n%s", what, s.View(), console())
			}
			wait("setup", func(v View) bool { return v.Job == nil && v.State == StateStopped })
			must(t, s.SetProperties([]platform.Property{{Key: "server-port", Value: strconv.Itoa(port)}}))
			must(t, s.SetJVMArgs("-XX:+UseG1GC -Dcraftwarden.test=1"))
			must(t, s.AcceptEULA())
			for run := range 2 {
				must(t, s.Start())
				wait("running", func(v View) bool { return v.State == StateRunning })
				if run == 1 {
					motd, maximum := ping(t, port)
					if motd != "Changed live" || maximum != 7 {
						t.Errorf("after a restart the list shows %q, %d players", motd, maximum)
					}
					break
				}
				res, err := s.SaveProperties([]platform.Property{
					{Key: "motd", Value: "Changed live"}, {Key: "max-players", Value: "7"}, {Key: "difficulty", Value: "hard"}, {Key: "gamemode", Value: "creative"},
					{Key: "white-list", Value: "true"}, {Key: "enforce-whitelist", Value: "true"}, {Key: "view-distance", Value: "7"}, {Key: "simulation-distance", Value: "6"},
					{Key: "player-idle-timeout", Value: "9"}, {Key: "spawn-protection", Value: "3"}, {Key: "allow-flight", Value: "true"},
					{Key: "pause-when-empty-seconds", Value: "90"}, {Key: "level-seed", Value: "42"},
				})
				must(t, err)
				t.Logf("%s %s, management port %d: applied %v, restart %v", c.kind, c.version, s.mgmtPort, res.Applied, res.Restart)
				if (s.mgmtPort != 0) != (platform.CompareVersions(c.version, managementSince) >= 0) {
					t.Errorf("management port is %d\n%s", s.mgmtPort, console())
				}
				// Minecraft's list reply is made again every five seconds.
				time.Sleep(7 * time.Second)
				motd, maximum := ping(t, port)
				t.Logf("server list: %q, %d players at most", motd, maximum)
				if slices.Contains(res.Applied, "motd") && (motd != "Changed live" || maximum != 7) {
					t.Error("the server list did not change")
				}
				props, err := s.Properties()
				must(t, err)
				for _, key := range []string{"motd", "difficulty", "gamemode", "white-list", "player-idle-timeout", "level-seed"} {
					t.Logf("running: %s=%s", key, platform.GetProp(props, key, "(none)"))
				}
				must(t, s.Stop(false))
				wait("stopped", func(v View) bool { return v.State == StateStopped })
				for key, value := range map[string]string{
					"motd": "Changed live", "max-players": "7", "difficulty": "hard", "gamemode": "creative",
					"white-list": "true", "view-distance": "7", "simulation-distance": "6", "player-idle-timeout": "9",
					"level-seed": "42", "server-port": strconv.Itoa(port),
				} {
					if got := propOf(t, s, key); got != value {
						t.Errorf("after stopping, %s is %q", key, got)
					}
				}
			}
			t.Log(console())
		})
	}
}

// Bedrock takes a few settings as commands.
func TestRealLiveBedrockSettings(t *testing.T) {
	if os.Getenv("CRAFTWARDEN_REAL_SERVERS") != "1" {
		t.Skip("set CRAFTWARDEN_REAL_SERVERS=1 to accept the Minecraft EULA and run real servers")
	}
	m, err := openApp(t.TempDir())
	must(t, err)
	t.Cleanup(func() { m.StopAll(time.Now().Add(time.Minute)) })
	p, err := m.Installer.Platform(platform.KindBedrock)
	must(t, err)
	list, err := p.Versions(context.Background())
	must(t, err)
	v, err := m.Create(context.Background(), "Real", platform.KindBedrock, list[0], 0)
	must(t, err)
	s := m.Get(v.ID)
	wait := func(what string, ok func(View) bool) {
		for end := time.Now().Add(8 * time.Minute); !ok(s.View()); time.Sleep(200 * time.Millisecond) {
			if now := s.View(); time.Now().After(end) || now.State == StateFailed || now.State == StateCrashed {
				lines, _ := s.LinesFrom(0)
				t.Fatalf("waiting for %s: %+v\n%s", what, now, strings.Join(lines, "\n"))
			}
		}
	}
	wait("setup", func(v View) bool { return v.Job == nil && v.State == StateStopped })
	// No account checks, so it needs nothing from Mojang while it runs.
	must(t, s.SetProperties([]platform.Property{{Key: "server-port", Value: "45720"}, {Key: "server-portv6", Value: "45721"}, {Key: "online-mode", Value: "false"}, {Key: "allow-list", Value: "false"}}))
	must(t, s.AcceptEULA())
	must(t, s.Start())
	wait("running", func(v View) bool { return v.State == StateRunning })
	res, err := s.SaveProperties([]platform.Property{
		{Key: "difficulty", Value: "hard"}, {Key: "max-players", Value: "7"}, {Key: "allow-cheats", Value: "true"}, {Key: "allow-list", Value: "false"}, {Key: "gamemode", Value: "creative"},
	})
	must(t, err)
	t.Logf("applied %v, restart %v", res.Applied, res.Restart)
	time.Sleep(3 * time.Second)
	must(t, s.Stop(false))
	wait("stopped", func(v View) bool { return v.State == StateStopped })
	lines, _ := s.LinesFrom(0)
	text := strings.Join(lines, "\n")
	t.Log(text)
	for _, said := range []string{"Set game difficulty to HARD", "Set max players to 7", "allow-cheats has been changed"} {
		if !strings.Contains(text, said) {
			t.Error("Bedrock did not say:", said)
		}
	}
	for key, value := range map[string]string{"difficulty": "hard", "max-players": "7", "gamemode": "creative"} {
		if got := propOf(t, s, key); got != value {
			t.Errorf("after stopping, %s is %q", key, got)
		}
	}
}

// ping asks as the game's server list does.
func ping(t *testing.T, port int) (motd string, maximum int) {
	t.Helper()
	c, err := net.DialTimeout("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)), 5*time.Second)
	must(t, err)
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(10 * time.Second))
	packet := func(body []byte) {
		_, err := c.Write(append(binary.AppendUvarint(nil, uint64(len(body))), body...))
		must(t, err)
	}
	hello := binary.AppendUvarint([]byte{0}, 800)
	hello = append(binary.AppendUvarint(hello, 9), "localhost"...)
	packet(append(binary.BigEndian.AppendUint16(hello, uint16(port)), 1))
	packet([]byte{0})
	r := bufio.NewReader(c)
	number := func() uint64 {
		n, err := binary.ReadUvarint(r)
		must(t, err)
		return n
	}
	number()
	number()
	b := make([]byte, number())
	_, err = io.ReadFull(r, b)
	must(t, err)
	var status struct {
		Description json.RawMessage
		Players     struct{ Max int }
	}
	must(t, json.Unmarshal(b, &status))
	var text struct{ Text string }
	if json.Unmarshal(status.Description, &motd) != nil {
		must(t, json.Unmarshal(status.Description, &text))
		motd = text.Text
	}
	return motd, status.Players.Max
}
