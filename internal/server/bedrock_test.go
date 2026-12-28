package server

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"craftwarden/internal/platform"
)

func TestBedrockLifecycle(t *testing.T) {
	m, _ := bedrockPanel(t)
	s, v := create(t, m, platform.KindBedrock, "1.26.71.1")
	if v.State != StateStopped || v.Protocol != "udp" || v.MemoryMB != 0 || v.Port < 19132 || v.Port > 19200 ||
		v.MaxPlayers != "20" && v.MaxPlayers != "10" || s.cfg.JavaMajor != 0 {
		t.Fatalf("%+v", v)
	}
	// Mojang's file, comments and all, with the name and port chosen here.
	want := "# Mojang's notes\r\nserver-name=New\r\nserver-port=" + strconv.Itoa(v.Port) +
		"\r\nallow-list=true\r\nlevel-name=Bedrock level\r\nsetting-of-1.26.71.1=1\r\n"
	if got := read(t, s, "server.properties"); got != want {
		t.Fatalf("%q, want %q", got, want)
	}
	if info, err := os.Stat(filepath.Join(s.FilesDir(), "bedrock_server")); err != nil || info.Mode()&0o100 == 0 && filepath.Separator == '/' {
		t.Fatalf("the program can't be run: %v", err)
	}
	second, v2 := create(t, m, platform.KindBedrock, "1.26.71.1")
	if v2.Port == v.Port {
		t.Fatal("two servers share a port")
	}
	must(t, m.Delete(second.cfg.ID))

	must(t, s.SetProperties([]platform.Property{{Key: "server-port", Value: "45891"}, {Key: "server-name", Value: "Café"}}))
	if got := read(t, s, "server.properties"); !strings.Contains(got, "server-name=Café\r\n") {
		t.Fatalf("Bedrock does not read Java's escapes: %q", got)
	}
	if s.SetProperties([]platform.Property{{Key: "motd", Value: "a\nserver-port=1"}}) == nil {
		t.Fatal("a value started a new line")
	}
	must(t, s.Update("Renamed", 0))

	must(t, s.AcceptEULA())
	must(t, s.Start())
	waitState(t, s, StateRunning)
	must(t, s.Command("Player connected: Some Name, xuid: 2535412345, pfid: 6f2a"))
	waitFor(t, "player", func() bool { return reflect.DeepEqual(s.View().Players, []string{"Some Name"}) })
	must(t, s.Command("Player disconnected: Some Name, xuid: 2535412345, pfid: 6f2a"))
	waitFor(t, "empty", func() bool { return len(s.View().Players) == 0 })

	first := s.View().StartedAt
	must(t, s.Stop(true))
	waitFor(t, "restart", func() bool { v := s.View(); return v.State == StateRunning && v.StartedAt.After(*first) })
	must(t, s.Command("crash"))
	waitState(t, s, StateCrashed)
	must(t, s.Start())
	waitState(t, s, StateRunning)
	must(t, s.Stop(false))
	waitState(t, s, StateStopped)
	must(t, m.Delete(s.cfg.ID))
}

func TestBedrockPorts(t *testing.T) {
	m, _ := bedrockPanel(t)
	s := newBedrock(t, m)
	must(t, s.AcceptEULA())
	refused := func(what string) {
		t.Helper()
		if err := s.Start(); err == nil || !strings.Contains(err.Error(), "already in use") {
			t.Fatalf("%s: %v", what, err)
		}
	}
	udp, err := net.ListenPacket("udp", ":45891")
	must(t, err)
	refused("UDP port taken")
	must(t, udp.Close())
	tcp, err := net.Listen("tcp", ":45891")
	must(t, err)
	refused("TCP port taken")
	must(t, tcp.Close())
	other, err := net.ListenPacket("udp", ":45893")
	must(t, err)
	defer other.Close()
	must(t, s.SetProperties([]platform.Property{{Key: "server-udp-ports", Value: "29000-29001:45892-45893"}}))
	refused("a port of the UDP range taken")
	must(t, s.SetProperties([]platform.Property{{Key: "server-udp-ports", Value: ""}}))
	must(t, s.Start())
	waitState(t, s, StateRunning)
}

func TestBedrockWhereItCannotRun(t *testing.T) {
	m, _ := bedrockPanel(t)
	for _, c := range [][2]string{{"darwin", "amd64"}, {"darwin", "arm64"}, {"linux", "arm64"}, {"windows", "arm64"}} {
		m.Installer.GOOS, m.Installer.GOARCH = c[0], c[1]
		k := m.Installer.Kinds()
		if k[len(k)-1].Unavailable == "" {
			t.Errorf("%v offers Bedrock", c)
		}
		if _, err := m.Create(context.Background(), "No", platform.KindBedrock, "1.26.71.1", 0); err == nil {
			t.Errorf("%v made a Bedrock server", c)
		}
	}
}
