package webapi

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"craftwarden/internal/auth"
)

// Feed is one kind of event on the page's live connection.
type Feed struct {
	Event string
	// Open is called as a stream begins, and may return nil to leave the feed
	// out of it. What it returns is asked, whenever something may have changed,
	// for what this person may see now.
	Open func(c *Call) func(user auth.Principal) any
	// News is for a feed whose every answer is new, with nil for none. Any
	// other is sent only when its answer differs from the last one.
	News bool
}

// Events adds the page's single live connection. It wakes whenever subscribe's
// channel says so, and ends as soon as the session does.
func (a *API) Events(subscribe func() (<-chan struct{}, func()), feeds ...Feed) {
	a.Route("GET /api/events", auth.PermView, func(c *Call) { a.serveEvents(c, subscribe, feeds) })
}

func (a *API) serveEvents(c *Call, subscribe func() (<-chan struct{}, func()), feeds []Feed) {
	w, r, token := c.W, c.R, c.token()
	rc := http.NewResponseController(w)
	w.Header().Set("Content-Type", "text/event-stream")
	wake, unsubscribe := subscribe()
	defer unsubscribe()

	send := func(event string, b []byte) error {
		_, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, b)
		return err
	}
	ask := make([]func(auth.Principal) any, len(feeds))
	last := make([][]byte, len(feeds))
	for i, f := range feeds {
		ask[i] = f.Open(c)
	}
	check := time.NewTicker(a.Recheck)
	defer check.Stop()
	// The end of the response is written after we return.
	defer a.WriteBy(w)
	for {
		user, ok := a.Auth.Lookup(token)
		if !ok || !user.Can(auth.PermView) {
			return
		}
		for i, f := range feeds {
			if ask[i] == nil {
				continue
			}
			v := ask[i](user)
			if i == 0 {
				a.WriteBy(w)
			}
			if f.News && v == nil {
				continue
			}
			b, _ := json.Marshal(v)
			if !f.News && bytes.Equal(b, last[i]) {
				continue
			}
			last[i] = b
			if send(f.Event, b) != nil {
				return
			}
		}
		if rc.Flush() != nil {
			return
		}
		noWriteDeadline(w) // a quiet stream is fine
		select {
		case <-r.Context().Done():
			return
		case <-wake:
		case <-check.C:
		}
		time.Sleep(50 * time.Millisecond) // group bursts of console output
	}
}
