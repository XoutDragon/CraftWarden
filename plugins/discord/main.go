// The Discord bridge, a CraftWarden plugin: chat both ways, server events and
// commands for chosen people.
package main

import (
	"log"

	"craftwarden/pluginkit"
)

func main() {
	p := pluginkit.New()
	b := newBridge(p)
	p.Start = b.start
	p.Added = b.added
	p.Removed = b.removed
	p.Event = b.event
	p.Page = b.page
	p.Action = b.action
	p.Dropped = func(n int) { log.Printf("%d events were lost: too many at once", n) }
	err := p.Run()
	b.close()
	if err != nil {
		log.Fatal(err)
	}
}
