package pluginkit

import (
	"bufio"
	"fmt"
	"io"
	"slices"
	"testing"
	"time"
)

// A handler waiting for an answer must get it however many notices arrive
// first. Events past the limit are dropped and counted; servers added and
// removed are all kept, in order.
func TestReaderNeverWaitsForHandlers(t *testing.T) {
	in, toPlugin := io.Pipe()
	fromPlugin, out := io.Pipe()
	p := NewOn(in, out)
	var order []string
	var events, dropped int
	answered := make(chan struct{})
	p.Event = func(Event) {
		events++
		if events == 1 {
			if err := p.Call("servers.get", nil, nil); err != nil {
				t.Error(err)
			}
			close(answered)
		}
	}
	p.Added = func(server, _ string) { order = append(order, "+"+server) }
	p.Removed = func(server, _ string) { order = append(order, "-"+server) }
	p.Dropped = func(n int) { dropped += n }
	ran := make(chan error, 1)
	go func() { ran <- p.Run() }()

	say := func(line string) { fmt.Fprintln(toPlugin, line) }
	event := `{"jsonrpc":"2.0","method":"event","params":{"type":"console"}}`
	say(event)
	calls := bufio.NewScanner(fromPlugin)
	calls.Scan() // the handler is now waiting for the answer
	var want []string
	for i := range 3000 {
		say(event)
		if i%1000 == 0 {
			say(fmt.Sprintf(`{"jsonrpc":"2.0","method":"server.added","params":{"server":"%d"}}`, i))
			say(fmt.Sprintf(`{"jsonrpc":"2.0","method":"server.removed","params":{"server":"%d"}}`, i))
			want = append(want, fmt.Sprint("+", i), fmt.Sprint("-", i))
		}
	}
	say(`{"jsonrpc":"2.0","method":"events.dropped","params":{"count":7}}`)
	say(`{"jsonrpc":"2.0","id":1,"result":{}}`)
	select {
	case <-answered:
	case <-time.After(5 * time.Second):
		t.Fatal("the answer was never read")
	}
	say(`{"jsonrpc":"2.0","method":"shutdown"}`)
	select {
	case err := <-ran:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("did not stop")
	}
	if !slices.Equal(order, want) {
		t.Fatal(order)
	}
	// The one being handled, and the newest that fit.
	if events != 1+maxEvents || dropped != 3000-maxEvents+7 {
		t.Fatal(events, dropped)
	}
}
