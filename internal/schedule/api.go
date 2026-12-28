package schedule

import (
	"fmt"
	"time"

	"craftwarden/internal/apierr"
	"craftwarden/internal/auth"
	"craftwarden/internal/server"
	"craftwarden/internal/webapi"
)

// View is a schedule as the API shows it.
type View struct {
	Schedule
	Next    *time.Time `json:"next"`
	Last    *time.Time `json:"last"`    // since CraftWarden started
	Problem string     `json:"problem"` // why the last time came to nothing
	Waiting bool       `json:"waiting"` // for the server to be free
}

// List is a server's schedules, and the clock they go by.
type List struct {
	Now       string `json:"now"`
	Schedules []View `json:"schedules"`
}

// List shows a server's schedules.
func (m *Schedules) List(s *server.Server, now time.Time) (List, error) {
	out := List{Now: now.Format("15:04"), Schedules: []View{}}
	st := m.of(s)
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.broken != nil {
		return out, st.broken
	}
	for _, c := range st.list {
		v := View{Schedule: c, Waiting: st.waiting != nil && st.waiting.schedule == c.ID}
		if next := c.next(now); c.Enabled && !next.IsZero() {
			v.Next = &next
		}
		if last, ok := st.last[c.ID]; ok {
			v.Last, v.Problem = &last.at, last.problem
		}
		out.Schedules = append(out.Schedules, v)
	}
	return out, nil
}

func detail(id string, c Schedule) string {
	when := fmt.Sprintf("at %s, days %v", c.Time, c.Days)
	if c.EveryMinutes > 0 {
		when = fmt.Sprintf("every %d minutes, days %v", c.EveryMinutes, c.Days)
	}
	return fmt.Sprintf("%s: %s %s %s, on %t", id, c.Action, server.SentCommand(c.Command), when, c.Enabled)
}

func maySend(c *webapi.Call, in Schedule) error {
	if in.Action != actionRestart && !c.User.Can(auth.PermCommand) {
		return apierr.New(403, "your account can't schedule commands, only restarts")
	}
	return nil
}

// Not for everyone, as a command can hold what not all should see. Sending one
// at a set time also takes the permission to send it now.
func Routes(a *webapi.API, m *Schedules) {
	m.ForServer(a, "GET /api/servers/{id}/schedules", auth.PermSchedule, func(s *server.Server, c *webapi.Call) (any, error) {
		out, err := m.List(s, time.Now())
		// A command can hold a password, so only those who may send one read it.
		if !c.User.Can(auth.PermCommand) {
			for i := range out.Schedules {
				if out.Schedules[i].Action != actionRestart {
					out.Schedules[i].Command = ""
				}
			}
		}
		return out, err
	})
	m.ForServer(a, "POST /api/servers/{id}/schedules", auth.PermSchedule, func(s *server.Server, c *webapi.Call) (any, error) {
		var in Schedule
		if err := webapi.ReadJSON(c.R, &in); err != nil {
			return nil, err
		}
		if err := maySend(c, in); err != nil {
			return nil, err
		}
		id, err := m.Add(s, in)
		if err != nil {
			return nil, err
		}
		c.Detail = detail(id, in)
		return map[string]string{"id": id}, nil
	})
	m.ForServer(a, "PUT /api/servers/{id}/schedules/{schedule}", auth.PermSchedule, func(s *server.Server, c *webapi.Call) (any, error) {
		var in Schedule
		if err := webapi.ReadJSON(c.R, &in); err != nil {
			return nil, err
		}
		if err := maySend(c, in); err != nil {
			return nil, err
		}
		id := c.R.PathValue("schedule")
		c.Detail = detail(id, in)
		return nil, m.Change(s, id, in)
	})
	m.ForServer(a, "DELETE /api/servers/{id}/schedules/{schedule}", auth.PermSchedule, func(s *server.Server, c *webapi.Call) (any, error) {
		c.Detail = c.R.PathValue("schedule")
		return nil, m.Delete(s, c.Detail)
	})
}
