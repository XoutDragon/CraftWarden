// The world map, a CraftWarden plugin: it runs BlueMap on the worlds of a
// server now and then, and shows the pages BlueMap makes.
package main

import (
	"log"

	"craftwarden/pluginkit"
)

func main() {
	p := pluginkit.New()
	m := newMapper(p)
	p.Start = m.start
	p.Added = m.added
	p.Removed = m.removed
	p.PageFor = m.page
	p.Action = m.action
	err := p.Run()
	m.close()
	if err != nil {
		log.Fatal(err)
	}
}
