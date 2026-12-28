package network

import (
	"bytes"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"craftwarden/internal/auth"
	"craftwarden/internal/fakes"
	"craftwarden/internal/paneltest"
	"craftwarden/internal/platform"
)

func TestMiniMessage(t *testing.T) {
	for in, want := range map[string]string{
		"Friday":                       "Friday",
		"§cRed §lbold§r plain":         "<red>Red </red><red><b>bold</b></red> plain",
		"§x§F§f§8§8§0§0Any§aGreen":     "<#ff8800>Any</#ff8800><green>Green</green>",
		"§l§nboth§6gold":               "<b><u>both</u></b><gold>gold</gold>",
		"  §7a\n§7b":                   "  <gray>a\n</gray><gray>b</gray>",
		"§zunknown §":                  "unknown §",
		"§x§fshort":                    "<white>short</white>",
		`<click:run_command:/op me>\<`: `\<click:run_command:/op me>\\\<`,
		"":                             "",
	} {
		if got := miniMessage(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}

func TestNetworkMessage(t *testing.T) {
	m, a, b := twoWorlds(t)
	must(t, a.SetProperties([]platform.Property{{Key: "motd", Value: "§6Come in"}}))
	link(t, m, a, b)
	p := testPanel(t, m)
	admin, operator, _ := paneltest.SignedIn(t, p.Panel)
	if got := m.networks.netFile(a.ID()).MOTD; got != "§6Come in" {
		t.Errorf("the first world's message became %q", got)
	}
	path := "/api/networks/" + a.ID() + "/motd"
	want(t, p.Do("PUT", path, `{"motd":"x"}`, operator), 403)
	for _, bad := range []string{`a\nb\nc`, `a\tb`, strings.Repeat("x", 4001)} {
		want(t, p.Do("PUT", path, `{"motd":"`+bad+`"}`, admin), 400)
	}
	w := p.Do("PUT", path, `{"motd":"§lHi\n\" [servers]"}`, admin)
	want(t, w, 200)
	if !strings.Contains(w.Body.String(), `"shown":false`) {
		t.Errorf("a stopped network shows it: %s", w.Body)
	}
	if v, _ := m.networks.network(a.ID(), auth.Principal{}); v.MOTD != "§lHi\n\" [servers]" {
		t.Errorf("the page is told %q", v.MOTD)
	}

	// Velocity gets it in its own words, with the network's picture at the size
	// Minecraft shows, or else that of the first world.
	dir := t.TempDir()
	configure := func() string {
		t.Helper()
		plan, err := m.networks.plan(a.ID())
		must(t, err)
		must(t, m.networks.link.configure(dir, plan))
		text, err := os.ReadFile(filepath.Join(dir, "velocity.toml"))
		must(t, err)
		return string(text)
	}
	side := func() int {
		b, err := os.ReadFile(filepath.Join(dir, listIcon))
		if err != nil {
			return 0
		}
		c, err := png.DecodeConfig(bytes.NewReader(b))
		must(t, err)
		return c.Width
	}
	if got, line := configure(), `motd = "\u003cb\u003eHi\n\" [servers]\u003c/b\u003e"`+"\n"; !strings.Contains(got, line) {
		t.Errorf("velocity.toml lacks %q:\n%s", line, got)
	}
	if side() != 0 {
		t.Error("a picture from nowhere")
	}
	paneltest.Write(t, a, listIcon, fakes.PNG(t, 64, 64))
	if configure(); side() != 64 {
		t.Error("the first world's picture is not shown")
	}
	want(t, p.Do("PUT", "/api/networks/"+a.ID()+"/icon", fakes.PNG(t, 256, 256), admin), 204)
	if configure(); side() != 64 {
		t.Errorf("the network's picture is %d pixels", side())
	}
	want(t, p.Do("DELETE", "/api/networks/"+a.ID()+"/icon", "", admin), 204)
	must(t, os.Remove(filepath.Join(a.FilesDir(), listIcon)))
	if configure(); side() != 0 {
		t.Error("the picture stayed")
	}

	// Without a message, it is the network's name, whatever is in that.
	want(t, p.Do("PUT", path, `{"motd":""}`, admin), 200)
	want(t, p.Do("PATCH", "/api/networks/"+a.ID(), `{"name":"<red>Us"}`, admin), 204)
	if got := configure(); !strings.Contains(got, `motd = "\\\u003cred\u003eUs"`) {
		t.Errorf("the name is not the message:\n%s", got)
	}
}
