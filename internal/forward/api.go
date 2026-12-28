package forward

// The routes. All of them are for admins: a port opens this computer, and not
// just one server, to the internet.

import (
	"strings"

	"craftwarden/internal/auth"
	"craftwarden/internal/webapi"
)

func Routes(a *webapi.API, f *Forwards) {
	a.Handle("GET /api/port-forwarding", auth.PermManage, func(*webapi.Call) (any, error) { return f.Status(), nil })
	a.Handle("POST /api/port-forwarding/look", auth.PermManage, func(c *webapi.Call) (any, error) {
		c.Unchanged = true
		return f.Look(c.R.Context()), nil
	})
	a.Handle("POST /api/port-forwarding/outside", auth.PermManage, func(c *webapi.Call) (any, error) {
		c.Unchanged = true
		return f.Outside(c.R.Context())
	})
	a.Handle("POST /api/port-forwarding/open", auth.PermManage, func(c *webapi.Call) (any, error) {
		var in struct {
			ID    string `json:"id"`
			Ports []Port `json:"ports"` // as they were shown
		}
		if err := webapi.ReadJSON(c.R, &in); err != nil {
			return nil, err
		}
		c.LongAnswer()
		it, out, err := f.Open(c.R.Context(), in.ID, in.Ports)
		c.Detail = label(it) + ": " + list(it.Ports)
		return out, err
	})
	a.Handle("POST /api/port-forwarding/close", auth.PermManage, func(c *webapi.Call) (any, error) {
		var in struct {
			ID string `json:"id"`
		}
		if err := webapi.ReadJSON(c.R, &in); err != nil {
			return nil, err
		}
		c.LongAnswer()
		it, out, err := f.Close(c.R.Context(), in.ID)
		c.Detail = label(it) + ": " + list(it.Ports)
		return out, err
	})
}

// label names an item in the audit log.
func label(it Item) string {
	if it.About == "" {
		return it.Name
	}
	return it.Name + " (" + it.About + ")"
}

func list(ports []Port) string {
	var out []string
	for _, p := range ports {
		out = append(out, p.String())
	}
	return strings.Join(out, ", ")
}
