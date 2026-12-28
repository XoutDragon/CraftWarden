package auth

// Custom roles give chosen accounts more on chosen servers. They only ever add
// to what an account's own role allows, so an account that may use nothing but
// what its roles give has the role "none".

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"craftwarden/internal/apierr"
	"craftwarden/internal/system"
)

const (
	maxRoles     = 100
	maxRoleName  = 40
	rolesFile    = "roles.json"
	columnAccess = "access"
)

// columns are what a role can allow on one server, in the order shown.
var columns = []struct {
	name  string
	gives []Permission
}{
	{columnAccess, []Permission{PermView}},
	{"power", []Permission{PermControl}},
	{"console", []Permission{PermCommand}},
	{"logs", []Permission{PermLogs}},
	{"players", []Permission{PermPlayers}},
	{"backups", []Permission{PermBackup, PermRestore}},
	{"schedule", []Permission{PermSchedule}},
	{"mods", []Permission{PermContent}},
	{"files", []Permission{PermFiles}},
	{"settings", []Permission{PermConfig}},
}

// Role is one entry in roles.json.
type Role struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Manager string `json:"manager"` // an account that may choose its members
	// Servers lists, for each server's id, the columns the role allows there.
	Servers map[string][]string `json:"servers"`
	Members []string            `json:"members"`
	// TwoStep gives members nothing until they sign in with a code too.
	TwoStep bool `json:"twoStep,omitempty"`
}

// RoleChange is what an admin sets about a role. Its members are set apart.
type RoleChange struct {
	Name    string              `json:"name"`
	Manager string              `json:"manager"`
	Servers map[string][]string `json:"servers"`
	TwoStep bool                `json:"twoStep"`
}

func (r Role) clone() Role {
	servers := map[string][]string{}
	for id, cols := range r.Servers {
		servers[id] = slices.Clone(cols)
	}
	r.Servers, r.Members = servers, append([]string{}, r.Members...)
	return r
}

func (r Role) has(name string) bool {
	return slices.ContainsFunc(r.Members, func(m string) bool { return strings.EqualFold(m, name) })
}

func (a *Auth) RolesPath() string { return filepath.Join(a.Dir, rolesFile) }

func (a *Auth) loadRoles() error {
	b, err := os.ReadFile(a.RolesPath())
	switch {
	case errors.Is(err, os.ErrNotExist):
		return nil
	case err != nil:
		return err
	}
	if err := json.Unmarshal(b, &a.roles); err != nil {
		return fmt.Errorf("%s is damaged; delete it to remove every custom role: %w", a.RolesPath(), err)
	}
	return nil
}

// saveRolesLocked writes the roles and only then starts using them.
func (a *Auth) saveRolesLocked(roles []Role) error {
	b, err := json.MarshalIndent(roles, "", "  ")
	if err != nil {
		return err
	}
	if err := system.WriteFileAtomic(a.RolesPath(), b); err != nil {
		return err
	}
	a.roles = roles
	return nil
}

// grantsLocked is what an account's roles give it, server by server.
func (a *Auth) grantsLocked(name string) map[string][]Permission {
	var out map[string][]Permission
	i := a.findLocked(name)
	codes := i >= 0 && a.users[i].TwoStep != nil
	for _, r := range a.roles {
		if !r.has(name) || r.TwoStep && !codes {
			continue
		}
		for id, cols := range r.Servers {
			if len(cols) == 0 {
				continue
			}
			if out == nil {
				out = map[string][]Permission{}
			}
			for _, c := range columns {
				// Anything allowed on a server includes seeing it.
				if c.name == columnAccess || slices.Contains(cols, c.name) {
					out[id] = append(out[id], c.gives...)
				}
			}
		}
	}
	for id, perms := range out {
		slices.Sort(perms)
		out[id] = slices.Compact(perms)
	}
	return out
}

func (a *Auth) findRoleLocked(id string) int {
	return slices.IndexFunc(a.roles, func(r Role) bool { return r.ID == id })
}

// checkRoleLocked tidies what an admin sent. skip is the role being changed.
func (a *Auth) checkRoleLocked(in RoleChange, skip int) (RoleChange, error) {
	in.Name = strings.TrimSpace(in.Name)
	if in.Name == "" || utf8.RuneCountInString(in.Name) > maxRoleName || strings.ContainsFunc(in.Name, unicode.IsControl) {
		return in, apierr.Invalid(fmt.Sprintf("give the role a name of up to %d characters", maxRoleName))
	}
	for i, r := range a.roles {
		if i != skip && strings.EqualFold(r.Name, in.Name) {
			return in, apierr.Conflict("there is already a role with that name")
		}
	}
	if in.Manager != "" {
		i := a.findLocked(in.Manager)
		if i < 0 {
			return in, apierr.Invalid("choose a manager from the accounts")
		}
		in.Manager = a.users[i].Name
	}
	servers := map[string][]string{}
	for id, cols := range in.Servers {
		var kept []string
		for _, col := range cols {
			known := false
			for _, c := range columns {
				known = known || c.name == col
			}
			if !known {
				return in, apierr.Invalid("the role names a permission this panel does not have")
			}
		}
		for _, c := range columns {
			if len(cols) > 0 && (c.name == columnAccess || slices.Contains(cols, c.name)) {
				kept = append(kept, c.name)
			}
		}
		if kept != nil {
			servers[id] = kept
		}
	}
	in.Servers = servers
	return in, nil
}

// Roles is every role for an admin, and for anyone else those they manage.
func (a *Auth) Roles(p Principal) []Role {
	a.Mu.Lock()
	defer a.Mu.Unlock()
	out := []Role{}
	for _, r := range a.roles {
		if p.Can(PermManage) || strings.EqualFold(r.Manager, p.Name) {
			out = append(out, r.clone())
		}
	}
	return out
}

// Manages reports whether an account chooses the members of any role.
func (a *Auth) Manages(name string) bool {
	a.Mu.Lock()
	defer a.Mu.Unlock()
	return slices.ContainsFunc(a.roles, func(r Role) bool { return r.Manager != "" && strings.EqualFold(r.Manager, name) })
}

func (a *Auth) AddRole(in RoleChange) (Role, error) {
	a.Mu.Lock()
	defer a.Mu.Unlock()
	if len(a.roles) >= maxRoles {
		return Role{}, apierr.Conflict("there are too many roles; delete one first")
	}
	in, err := a.checkRoleLocked(in, -1)
	if err != nil {
		return Role{}, err
	}
	r := Role{ID: randomText(9), Name: in.Name, Manager: in.Manager, Servers: in.Servers, Members: []string{}, TwoStep: in.TwoStep}
	if err := a.saveRolesLocked(append(slices.Clone(a.roles), r)); err != nil {
		return Role{}, err
	}
	return r.clone(), nil
}

func (a *Auth) ChangeRole(id string, in RoleChange) error {
	a.Mu.Lock()
	defer a.Mu.Unlock()
	i := a.findRoleLocked(id)
	if i < 0 {
		return apierr.New(404, "role not found")
	}
	in, err := a.checkRoleLocked(in, i)
	if err != nil {
		return err
	}
	roles := slices.Clone(a.roles)
	roles[i].Name, roles[i].Manager, roles[i].Servers, roles[i].TwoStep = in.Name, in.Manager, in.Servers, in.TwoStep
	return a.saveRolesLocked(roles)
}

func (a *Auth) DeleteRole(id string) error {
	a.Mu.Lock()
	defer a.Mu.Unlock()
	i := a.findRoleLocked(id)
	if i < 0 {
		return apierr.New(404, "role not found")
	}
	return a.saveRolesLocked(slices.Delete(slices.Clone(a.roles), i, i+1))
}

// SetMember puts an account in a role or takes it out. An admin may do it for
// any role, a manager for theirs; to anyone else there is no such role.
func (a *Auth) SetMember(by Principal, id, name string, member bool) (changed bool, err error) {
	a.Mu.Lock()
	defer a.Mu.Unlock()
	i := a.findRoleLocked(id)
	if i < 0 || !(by.Can(PermManage) || strings.EqualFold(a.roles[i].Manager, by.Name)) {
		return false, apierr.New(404, "role not found")
	}
	u := a.findLocked(name)
	if u < 0 {
		return false, apierr.New(404, "account not found")
	}
	name = a.users[u].Name
	if a.roles[i].has(name) == member {
		return false, nil
	}
	roles := slices.Clone(a.roles)
	r := roles[i].clone()
	if member {
		r.Members = append(r.Members, name)
		slices.Sort(r.Members)
	} else {
		r.Members = slices.DeleteFunc(r.Members, func(m string) bool { return strings.EqualFold(m, name) })
	}
	roles[i] = r
	err = a.saveRolesLocked(roles)
	return err == nil, err
}

// forgetInRolesLocked takes a deleted account out of every role, so that a new
// account with its name does not get what it had.
func (a *Auth) forgetInRolesLocked(name string) error {
	roles := slices.Clone(a.roles)
	changed := false
	for i, r := range roles {
		if !r.has(name) && !strings.EqualFold(r.Manager, name) {
			continue
		}
		r = r.clone()
		r.Members = slices.DeleteFunc(r.Members, func(m string) bool { return strings.EqualFold(m, name) })
		if strings.EqualFold(r.Manager, name) {
			r.Manager = ""
		}
		roles[i], changed = r, true
	}
	if !changed {
		return nil
	}
	return a.saveRolesLocked(roles)
}
