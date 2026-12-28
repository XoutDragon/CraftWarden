package network

// The message of a network in Minecraft's server list. It is kept as
// server.properties has it, with § codes, and Velocity is told it in its own
// way of writing colours.

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"path/filepath"
	"regexp"
	"strings"
	"unicode"

	"craftwarden/internal/apierr"
	"craftwarden/internal/platform"
	"craftwarden/internal/server"
	"craftwarden/internal/system"
)

const (
	maxMOTD   = 4000 // bytes: two full lines, with a colour for each letter
	motdLines = 2    // as many as Minecraft shows

	listIcon = "server-icon.png" // the picture in the list, which Velocity reads too
)

// setMOTD keeps the message, and says whether players see it already. "" is the
// network's name.
func (m *Networks) setMOTD(id, motd string) (shown bool, err error) {
	if len(motd) > maxMOTD || strings.Count(motd, "\n") >= motdLines {
		return false, apierr.Invalid("the message can be two lines, of up to 4000 bytes with its colors")
	}
	if strings.ContainsFunc(motd, func(r rune) bool { return unicode.IsControl(r) && r != '\n' }) {
		return false, apierr.Invalid("the message has a character that Minecraft can't show")
	}
	m.change.Lock()
	defer m.change.Unlock()
	f := m.netFile(id)
	if f == nil {
		return false, apierr.Conflict("this network has one world")
	}
	f.MOTD = motd
	if err := m.saveNetFile(id, f); err != nil {
		return false, err
	}
	m.Hub.Notify()
	return m.tellProxy(id), nil
}

// tellProxy has a running proxy read its settings again, and says whether it
// was told. One that is off or just starting reads them when it starts. The
// caller holds m.change.
func (m *Networks) tellProxy(id string) bool {
	p := m.proxy(id)
	if _, state := p.Running(); state != server.StateRunning || m.busy(id) {
		return false
	}
	plan, err := m.plan(id)
	if err != nil || m.link.configure(p.FilesDir(), plan) != nil {
		return false
	}
	return p.Command(m.link.reload()) == nil
}

// firstMOTD is the message a new network starts with: that of its first world,
// if someone wrote one.
func firstMOTD(props []platform.Property, name string) string {
	motd := platform.GetProp(props, "motd", "")
	if motd == name || motd == "A Minecraft Server" || len(motd) > maxMOTD || strings.Count(motd, "\n") >= motdLines {
		return ""
	}
	return motd
}

// listPicture is the picture players see in the list: the network's, or that
// of the world they arrive in. It is nil without either.
func (m *Networks) listPicture(id string, worlds []*server.Server) []byte {
	b, err := server.ReadIcon(m.iconPath(id))
	if err != nil && len(worlds) > 0 {
		b, err = server.ReadIcon(filepath.Join(worlds[0].FilesDir(), listIcon))
	}
	if err != nil {
		return nil
	}
	img, err := png.Decode(bytes.NewReader(b))
	if err != nil {
		return nil
	}
	var out bytes.Buffer
	if png.Encode(&out, shrunk(img, server.IconSide)) != nil {
		return nil
	}
	return out.Bytes()
}

// shrunk is a picture at the one size Minecraft shows, each pixel the average
// of those it stands for.
func shrunk(img image.Image, side int) image.Image {
	from := img.Bounds()
	if from.Dx() == side && from.Dy() == side {
		return img
	}
	out := image.NewRGBA(image.Rect(0, 0, side, side))
	for y := range side {
		for x := range side {
			x0, x1 := from.Min.X+x*from.Dx()/side, from.Min.X+(x+1)*from.Dx()/side
			y0, y1 := from.Min.Y+y*from.Dy()/side, from.Min.Y+(y+1)*from.Dy()/side
			var sum [4]uint32
			var n uint32
			for v := y0; v < max(y1, y0+1); v++ {
				for u := x0; u < max(x1, x0+1); u++ {
					r, g, b, a := img.At(u, v).RGBA()
					sum[0], sum[1], sum[2], sum[3] = sum[0]+r>>8, sum[1]+g>>8, sum[2]+b>>8, sum[3]+a>>8
					n++
				}
			}
			out.SetRGBA(x, y, color.RGBA{uint8(sum[0] / n), uint8(sum[1] / n), uint8(sum[2] / n), uint8(sum[3] / n)})
		}
	}
	return out
}

// writeListPicture puts the picture where the proxy looks for it.
func writeListPicture(dir string, b []byte) error {
	path := filepath.Join(dir, listIcon)
	if b == nil {
		return removeFile(path)
	}
	return system.WriteFileAtomic(path, b)
}

var (
	motdCode = regexp.MustCompile(`(?i)§x(?:§[0-9a-f]){6}|§.`)

	motdColours = map[string]string{
		"0": "black", "1": "dark_blue", "2": "dark_green", "3": "dark_aqua", "4": "dark_red", "5": "dark_purple",
		"6": "gold", "7": "gray", "8": "dark_gray", "9": "blue", "a": "green", "b": "aqua", "c": "red",
		"d": "light_purple", "e": "yellow", "f": "white",
	}
	motdStyles = map[string]string{"k": "obf", "l": "b", "m": "st", "n": "u", "o": "i"}
)

// miniMessage writes a message with § codes in Velocity's format. Only colours
// and styles get through: anything that looks like one of its tags is text.
func miniMessage(motd string) string {
	var b strings.Builder
	var tags []string // those that count now, outermost first
	add := func(text string) {
		if text == "" {
			return
		}
		for _, tag := range tags {
			fmt.Fprintf(&b, "<%s>", tag)
		}
		b.WriteString(strings.NewReplacer(`\`, `\\`, "<", `\<`).Replace(text))
		for i := len(tags) - 1; i >= 0; i-- {
			fmt.Fprintf(&b, "</%s>", tags[i])
		}
	}
	at := 0
	for _, found := range motdCode.FindAllStringIndex(motd, -1) {
		add(motd[at:found[0]])
		at = found[1]
		code := strings.ToLower(strings.ReplaceAll(motd[found[0]:at], "§", ""))
		switch {
		case len(code) == 7:
			tags = []string{"#" + code[1:]}
		case motdColours[code] != "":
			tags = []string{motdColours[code]}
		case code == "r":
			tags = nil
		case motdStyles[code] != "":
			tags = append(tags[:len(tags):len(tags)], motdStyles[code])
		}
	}
	add(motd[at:])
	return b.String()
}
