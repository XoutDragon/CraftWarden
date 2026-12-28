package webapi

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"craftwarden/internal/auth"
)

// roleRoutes adds custom roles: what they allow is for admins, who is in them
// also for the manager of each.
func (a *API) roleRoutes() {
	type rolesView struct {
		Roles    []auth.Role `json:"roles"`
		Accounts []string    `json:"accounts"` // names, for choosing members
	}
	a.Handle("GET /api/roles", auth.PermView, func(c *Call) (any, error) {
		out := rolesView{Roles: a.Auth.Roles(c.User), Accounts: []string{}}
		if c.User.Can(auth.PermManage) || len(out.Roles) > 0 {
			for _, u := range a.Auth.Users() {
				out.Accounts = append(out.Accounts, u.Name)
			}
		}
		return out, nil
	})

	a.Handle("POST /api/roles", auth.PermManage, func(c *Call) (any, error) {
		var in auth.RoleChange
		if err := ReadJSON(c.R, &in); err != nil {
			return nil, err
		}
		r, err := a.Auth.AddRole(in)
		c.Detail = a.roleDetail(r.Name, r.Manager, r.Servers)
		return r, err
	})

	a.Handle("PUT /api/roles/{role}", auth.PermManage, func(c *Call) (any, error) {
		var in auth.RoleChange
		if err := ReadJSON(c.R, &in); err != nil {
			return nil, err
		}
		id := c.R.PathValue("role")
		c.Detail = a.roleDetail(in.Name, in.Manager, in.Servers)
		return nil, a.Auth.ChangeRole(id, in)
	})

	a.Handle("DELETE /api/roles/{role}", auth.PermManage, func(c *Call) (any, error) {
		id := c.R.PathValue("role")
		c.Detail = a.roleName(c.User, id)
		return nil, a.Auth.DeleteRole(id)
	})

	member := func(c *Call, in bool) (any, error) {
		id, name := c.R.PathValue("role"), c.R.PathValue("name")
		c.Detail = name + ", role " + a.roleName(c.User, id)
		changed, err := a.Auth.SetMember(c.User, id, name, in)
		c.Unchanged = err == nil && !changed
		return nil, err
	}
	a.Handle("PUT /api/roles/{role}/members/{name}", auth.PermView, func(c *Call) (any, error) { return member(c, true) })
	a.Handle("DELETE /api/roles/{role}/members/{name}", auth.PermView, func(c *Call) (any, error) { return member(c, false) })
}

// roleName is what a role is called, for the audit log.
func (a *API) roleName(by auth.Principal, id string) string {
	for _, r := range a.Auth.Roles(by) {
		if r.ID == id {
			return r.Name
		}
	}
	return id
}

// roleDetail is a role in words, for the audit log.
func (a *API) roleDetail(name, manager string, servers map[string][]string) string {
	out := fmt.Sprintf("%.60q", name)
	if manager != "" {
		out += fmt.Sprintf(", managed by %.40s", manager)
	}
	on := map[string]string{}
	for id, gives := range servers {
		called := id
		if a.ServerName != nil {
			called = a.ServerName(id)
		}
		on[id] = fmt.Sprintf("%.80q: %.120s", called, strings.Join(gives, ", "))
	}
	for _, server := range slices.Sorted(maps.Keys(on)) {
		out += "; " + server + " " + on[server]
	}
	return out
}
