package main

import (
	"cmp"
	"log"
	"math"
	"slices"
	"time"

	"craftwarden/pluginkit"
)

const (
	eulaURL    = "https://www.minecraft.net/eula"
	blueMapWeb = "https://bluemap.bluecolored.de"
	furthest   = 30_000_000 // where a Minecraft world ends
)

var (
	areas = []pluginkit.Option{{Value: "500", Label: "500 blocks each way"}, {Value: "1000", Label: "1,000 blocks each way"},
		{Value: "2500", Label: "2,500 blocks each way"}, {Value: "5000", Label: "5,000 blocks each way"},
		{Value: "10000", Label: "10,000 blocks each way"}, {Value: "0", Label: "Everything that has been explored"}}
	radii  = map[string]int{"500": 500, "1000": 1000, "2500": 2500, "5000": 5000, "10000": 10000, "0": 0}
	oftens = []pluginkit.Option{{Value: "15", Label: "Every 15 minutes"}, {Value: "60", Label: "Every hour"},
		{Value: "360", Label: "Every 6 hours"}, {Value: "1440", Label: "Once a day"}, {Value: "0", Label: "Only when I press Draw now"}}
	minutes = map[string]int{"15": 15, "60": 60, "360": 360, "1440": 1440, "0": 0}
	speeds  = []pluginkit.Option{{Value: "gentle", Label: "Gentle: 1 processor core"}, {Value: "faster", Label: "Faster: 2 cores"},
		{Value: "fastest", Label: "Fastest: 4 cores and more memory"}}
)

func text(s string) pluginkit.Block { return pluginkit.Block{Type: "text", Text: s} }
func notice(level, s string) pluginkit.Block {
	return pluginkit.Block{Type: "notice", Level: level, Text: s}
}

// chosen is the value of an option for a number.
func chosen(options map[string]int, n int) string {
	for value, have := range options {
		if have == n {
			return value
		}
	}
	return ""
}

// page shows one world's map: every world of a network is a view of its own.
func (m *mapper) page(q pluginkit.PageRequest) (pluginkit.Page, error) {
	var all []serverInfo
	if err := m.p.Call("servers.list", nil, &all); err != nil {
		return pluginkit.Page{}, err
	}
	m.mu.Lock()
	all = slices.DeleteFunc(all, func(s serverInfo) bool { return m.worlds[s.ID] == nil || m.worlds[s.ID].network != q.Network })
	m.mu.Unlock()
	if len(all) == 0 {
		return pluginkit.Page{Blocks: []pluginkit.Block{text("There is no server here yet.")}}, nil
	}
	out := pluginkit.Page{}
	at := 0
	for i, s := range all {
		if len(all) > 1 {
			out.Views = append(out.Views, pluginkit.View{ID: s.ID, Name: s.Name})
		}
		if s.ID == cmp.Or(q.View, q.Server) {
			at = i
		}
	}
	if len(all) > 1 {
		out.View = all[at].ID
	}
	out.Blocks = m.blocks(all[at], slices.Contains(q.Can, "manage"))
	return out, nil
}

func (m *mapper) blocks(s serverInfo, admin bool) []pluginkit.Block {
	if s.Kind == "bedrock" {
		return []pluginkit.Block{text("BlueMap can't draw the worlds of a Bedrock server, which are stored in another way.")}
	}
	m.mu.Lock()
	w := m.worlds[s.ID]
	if w == nil {
		m.mu.Unlock()
		return []pluginkit.Block{text("There is no map here.")}
	}
	now, agreed := *w, m.agreed != nil
	m.mu.Unlock()

	if !admin {
		switch {
		case now.shown && now.set.On:
			return []pluginkit.Block{{Type: "site", Server: s.ID}}
		case now.set.On:
			return []pluginkit.Block{text("The map is being drawn. Come back in a while.")}
		}
		return []pluginkit.Block{text("There is no map of this world. An admin can turn it on here.")}
	}
	if !agreed {
		return []pluginkit.Block{
			text("BlueMap draws a 3D map of your worlds. To do that it needs the textures of Minecraft, which it takes from Minecraft's own program: about 40 MB, downloaded from Mojang for each Minecraft version you have."),
			{Type: "list", Items: []pluginkit.Item{
				{Text: "Minecraft's license agreement (EULA)", URL: eulaURL},
				{Text: "About BlueMap", URL: blueMapWeb},
			}},
			{Type: "form", Text: "Before the first map", Action: "accept", Submit: "Agree and continue", Fields: []pluginkit.Field{
				{Name: "agree", Label: "I accept Mojang's EULA and own Minecraft: Java Edition", Type: "switch",
					Help: "And BlueMap may download and use Minecraft's program from Mojang."},
			}},
		}
	}
	dims, _, err := m.dimensions(s.ID)
	if err != nil {
		return []pluginkit.Block{notice("error", err.Error())}
	}
	var out []pluginkit.Block
	switch {
	case now.progress != "":
		out = append(out, notice("info", now.progress+"."))
	case now.problem != "":
		out = append(out, notice("error", "The last drawing failed: "+now.problem))
	case now.set.On && len(dims) == 0:
		out = append(out, text("There is no world to draw yet. Start the server once to make one."))
	case now.set.On && !now.shown && !now.record.Drawn.IsZero():
		out = append(out, text("The map is hidden until it is up to date with the settings."))
	case now.set.On && !now.shown:
		out = append(out, text("The map will be drawn soon."))
	}
	if now.shown && now.set.On {
		out = append(out, pluginkit.Block{Type: "site", Server: s.ID})
	}
	return append(out, settingsForm(now.set, dims), m.files(now))
}

func settingsForm(set settings, dims []dimension) pluginkit.Block {
	f := pluginkit.Block{Type: "form", Text: "Map settings", Action: "save", Submit: "Save", Fields: []pluginkit.Field{
		{Name: "on", Label: "Draw a map", Type: "switch", Value: set.On, Help: "At first only people with an account who may see this server can open it."},
	}}
	for _, d := range dims {
		f.Fields = append(f.Fields, pluginkit.Field{Name: "map-" + d.ID, Label: "Show " + d.Name, Type: "switch", Value: slices.Contains(set.Maps, d.ID)})
	}
	f.Fields = append(f.Fields,
		pluginkit.Field{Name: "area", Label: "Area", Type: "choice", Value: chosen(radii, set.Radius), Options: areas,
			Help: "How far from the middle to draw. A large area takes hours the first time and can take gigabytes. The Nether gets an eighth, as the game does. A smaller area, or another middle, hides the map until it is drawn anew."},
		pluginkit.Field{Name: "x", Label: "Middle, X", Type: "number", Value: float64(set.X), Help: "In the Overworld. New worlds start near 0, 0."},
		pluginkit.Field{Name: "z", Label: "Middle, Z", Type: "number", Value: float64(set.Z)},
		pluginkit.Field{Name: "often", Label: "Draw again", Type: "choice", Value: chosen(minutes, set.Minutes), Options: oftens, Help: "Only what changed is drawn again."},
		pluginkit.Field{Name: "speed", Label: "Speed", Type: "choice", Value: set.Speed, Options: speeds, Help: "Faster can slow the server down while it draws."},
	)
	return f
}

func (m *mapper) files(w world) pluginkit.Block {
	when, buttons := "Never", []pluginkit.Button{}
	values := map[string]any{"server": w.id}
	if !w.record.Drawn.IsZero() {
		when = w.record.Drawn.Format("2 Jan 2006, 15:04")
	}
	if w.set.On && w.progress == "" {
		buttons = append(buttons, pluginkit.Button{Label: "Draw now", Action: "draw", Values: values})
	}
	if w.shown || !w.record.Drawn.IsZero() {
		buttons = append(buttons, pluginkit.Button{Label: "Delete the map", Action: "delete", Values: values, Danger: true,
			Confirm: "This turns the map off and deletes its files. The world itself is not touched. The map can be drawn again."})
	}
	return pluginkit.Block{Type: "table", Text: "Drawing", Columns: []string{"Last drawn", "Space used"},
		Rows: []pluginkit.Row{{Cells: []string{when, cmp.Or(w.record.Size, "Nothing yet")}, Buttons: buttons}}}
}

func refuse(field, message string) (pluginkit.ActionResult, error) {
	return pluginkit.ActionResult{Error: &pluginkit.FieldError{Field: field, Message: message}}, nil
}

func (m *mapper) action(a pluginkit.Action) (pluginkit.ActionResult, error) {
	var none pluginkit.ActionResult
	if a.Action == "accept" {
		if a.Values["agree"] != true {
			return refuse("agree", "Turn this on to go on.")
		}
		yes := &agreement{By: a.User, Time: time.Now().UTC()}
		if err := m.p.Call("storage.set", map[string]any{"key": agreedKey, "value": yes}, nil); err != nil {
			return none, err
		}
		log.Printf("%s accepted the download from Mojang", a.User)
		m.mu.Lock()
		m.agreed = yes
		m.mu.Unlock()
		m.poke()
		_ = m.p.Call("page.changed", map[string]any{}, nil)
		return none, nil
	}

	id, _ := a.Values["server"].(string)
	id = cmp.Or(id, a.View, a.Server)
	m.mu.Lock()
	w := m.worlds[id]
	if w == nil || w.network != a.Network {
		m.mu.Unlock()
		return refuse("", "That server isn't here any more.")
	}
	set, agreed := w.set, m.agreed != nil
	m.mu.Unlock()
	if !agreed {
		return refuse("", "Accept the download first.")
	}
	notice := ""
	switch a.Action {
	case "save":
		var err *pluginkit.FieldError
		if set, err = m.read(id, set, a.Values); err != nil {
			return pluginkit.ActionResult{Error: err}, nil
		}
		notice = "Saved"
	case "delete":
		set.On = false
		notice = "The map is being deleted"
	case "draw":
		if !set.On {
			return refuse("", "Turn the map on first.")
		}
		notice = "Drawing what changed"
	default:
		return refuse("", "There is no such button.")
	}
	if a.Action != "draw" {
		if err := m.p.Call("storage.set", map[string]any{"network": a.Network, "key": settingKey + id, "value": set}, nil); err != nil {
			return none, err
		}
	}
	m.mu.Lock()
	// What is left out now is hidden at once, not when its turn comes.
	hide := !set.On || w.record.tooMuch(set) ||
		slices.ContainsFunc(w.set.Maps, func(id string) bool { return !slices.Contains(set.Maps, id) })
	if a.Action != "draw" {
		w.change++
		w.set = set
	}
	change := w.change
	w.next, w.problem = time.Time{}, ""
	w.asked = w.asked || a.Action == "draw"
	w.wipe = w.wipe || a.Action == "delete"
	// What is being drawn has the old settings.
	if w.stop != nil && a.Action != "draw" {
		w.stop()
	}
	m.mu.Unlock()
	if hide && a.Action != "draw" {
		m.publish(w, false, change)
	}
	m.poke()
	return pluginkit.ActionResult{Notice: notice}, nil
}

// read checks the settings a form sent.
func (m *mapper) read(id string, old settings, values map[string]any) (settings, *pluginkit.FieldError) {
	wrong := func(field, message string) (settings, *pluginkit.FieldError) {
		return old, &pluginkit.FieldError{Field: field, Message: message}
	}
	word := func(name string) string { s, _ := values[name].(string); return s }
	set := settings{On: values["on"] == true, Speed: word("speed")}
	dims, _, err := m.dimensions(id)
	if err != nil {
		return wrong("", err.Error())
	}
	for _, d := range dims {
		if values["map-"+d.ID] == true {
			set.Maps = append(set.Maps, d.ID)
		}
	}
	if len(dims) == 0 {
		set.Maps = old.Maps // nothing to choose from yet
	} else if set.On && len(set.Maps) == 0 {
		return wrong("map-"+dims[0].ID, "Choose at least one world to show.")
	}
	var ok bool
	if set.Radius, ok = radii[word("area")]; !ok {
		return wrong("area", "Choose an area.")
	}
	if set.Minutes, ok = minutes[word("often")]; !ok {
		return wrong("often", "Choose how often.")
	}
	if !slices.ContainsFunc(speeds, func(o pluginkit.Option) bool { return o.Value == set.Speed }) {
		return wrong("speed", "Choose a speed.")
	}
	for _, at := range []struct {
		name string
		to   *int
	}{{"x", &set.X}, {"z", &set.Z}} {
		n, ok := values[at.name].(float64)
		if !ok || n != math.Trunc(n) || math.Abs(n) > furthest {
			return wrong(at.name, "Enter a whole number, as the game shows with F3.")
		}
		*at.to = int(n)
	}
	return set, nil
}
