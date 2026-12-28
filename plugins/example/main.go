// The example CraftWarden plugin: it greets players when they join.
package main

import (
	"log"
	"strings"

	"craftwarden/pluginkit"
)

const standard = "Welcome, {player}!"

func main() {
	p := pluginkit.New()

	greeting := func(network string) string {
		var saved struct{ Value string }
		if err := p.Call("storage.get", map[string]any{"network": network, "key": "greeting"}, &saved); err != nil {
			log.Print(err)
		}
		if saved.Value == "" {
			return standard
		}
		return saved.Value
	}

	p.Start = func() {
		if err := p.Call("events.subscribe", map[string]any{"types": []string{"join"}}, nil); err != nil {
			log.Print(err)
		}
	}
	p.Event = func(e pluginkit.Event) {
		text := strings.ReplaceAll(greeting(e.Network), "{player}", e.Player)
		err := p.Call("message.send", map[string]any{
			"server": e.Server, "parts": []map[string]string{{"text": text, "color": "green"}},
		}, nil)
		if err != nil {
			log.Print(err)
		}
	}
	p.Page = func(network, _ string) (pluginkit.Page, error) {
		return pluginkit.Page{Blocks: []pluginkit.Block{
			{Type: "text", Text: "Players on this server are greeted when they join."},
			{Type: "form", Action: "save", Submit: "Save", Fields: []pluginkit.Field{{
				Name: "greeting", Label: "Greeting", Type: "text", Value: greeting(network),
				Help: "{player} is replaced by the player's name.",
			}}},
		}}, nil
	}
	p.Action = func(a pluginkit.Action) (pluginkit.ActionResult, error) {
		text, _ := a.Values["greeting"].(string)
		if len([]rune(text)) > 200 {
			return pluginkit.ActionResult{Error: &pluginkit.FieldError{Field: "greeting", Message: "Use at most 200 characters."}}, nil
		}
		err := p.Call("storage.set", map[string]any{"network": a.Network, "key": "greeting", "value": text}, nil)
		return pluginkit.ActionResult{Notice: "Saved."}, err
	}

	if err := p.Run(); err != nil {
		log.Fatal(err)
	}
}
