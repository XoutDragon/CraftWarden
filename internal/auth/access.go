package auth

import (
	"context"
	"net"
	"net/http"
	"os"
	"slices"
	"strings"
)

// Permission is what a route needs and what a caller has. The zero value is
// not a permission, so a route cannot be left open by accident.
type Permission string

const (
	PermPublic  Permission = "public"  // no sign-in needed
	PermView    Permission = "view"    // servers, console, players
	PermControl Permission = "control" // start, stop, restart, make a backup
	PermCommand Permission = "command" // console commands
	PermContent Permission = "content" // add, update and remove mods and plugins
	PermManage  Permission = "manage"  // everything else
	// PermMessage is showing text to players. Only plugins have it.
	PermMessage Permission = "message"
	// PermSite is showing web pages of its own. Only plugins have it.
	PermSite Permission = "site"
	// PermDevelop is trying out plugins an AI agent writes. Only tokens have
	// it, and it does nothing until an admin turns development on.
	PermDevelop Permission = "develop"

	// Parts of looking after one server, which a custom role can give apart.
	PermLogs     Permission = "logs"     // earlier logs and crash reports
	PermPlayers  Permission = "players"  // who plays
	PermBackup   Permission = "backup"   // make a backup, run a backup plan
	PermRestore  Permission = "restore"  // restore, download and delete backups, set plans
	PermSchedule Permission = "schedule" // restarts and commands at set times
	PermFiles    Permission = "files"    // the server's files
	PermConfig   Permission = "config"   // name, picture and the common settings

	// PermAudit is reading the audit log. Admins have it, and the accounts they
	// choose; no custom role or token does.
	PermAudit Permission = "audit"
)

// Account roles and what each may do.
const (
	RoleViewer   = "viewer"
	RoleOperator = "operator"
	RoleAdmin    = "admin"
	RoleNone     = "none" // nothing but what custom roles give
)

var RolePermissions = map[string][]Permission{
	// view lets it sign in and see its own empty lists; Limited keeps the rest.
	RoleNone:     {PermView},
	RoleViewer:   {PermView},
	RoleOperator: {PermView, PermControl, PermCommand, PermLogs, PermPlayers, PermBackup},
	RoleAdmin: {PermView, PermControl, PermCommand, PermContent, PermManage, PermLogs, PermPlayers,
		PermBackup, PermRestore, PermSchedule, PermFiles, PermConfig, PermAudit},
}

// Principal is whoever is making a request.
type Principal struct {
	Name        string
	Kind        string // "user", "token" or "plugin"
	Permissions []Permission
	Servers     []string // ids this caller may touch; empty means all
	// Limited means Permissions hold only on the servers in Grants.
	Limited bool
	Grants  map[string][]Permission // more, server by server, from custom roles
	scope   []string                // see On
}

// Can reports a permission held where the caller is now: everywhere, or, for a
// principal narrowed with On, through custom roles on each of those servers.
func (p Principal) Can(perm Permission) bool {
	if slices.Contains(p.Permissions, perm) {
		return true
	}
	return len(p.scope) > 0 && !slices.ContainsFunc(p.scope, func(server string) bool {
		return !slices.Contains(p.Grants[server], perm)
	})
}

// Allows reports whether the caller may see a server at all.
func (p Principal) Allows(server string) bool {
	if p.Limited {
		return slices.Contains(p.Grants[server], PermView)
	}
	return len(p.Servers) == 0 || slices.Contains(p.Servers, server)
}

// CanOn reports a permission held on one server, whatever the caller was
// narrowed to.
func (p Principal) CanOn(server string, perm Permission) bool {
	return p.Allows(server) && (slices.Contains(p.Permissions, perm) || slices.Contains(p.Grants[server], perm))
}

// On narrows the caller to what a request is about, so that Can answers for
// those servers. With none, only what is held everywhere counts.
func (p Principal) On(servers ...string) Principal {
	p.scope = slices.Clone(servers)
	return p
}

// StillMay asks again whether the caller of slow work may still have it done.
// Most callers have nothing to ask.
func StillMay(may []func() error) error {
	for _, ask := range may {
		if err := ask(); err != nil {
			return err
		}
	}
	return nil
}

type principalKey struct{}

func WithPrincipal(ctx context.Context, p Principal) context.Context {
	return context.WithValue(ctx, principalKey{}, p)
}

// PrincipalFrom returns the signed-in caller. On a route that needs no sign-in it
// is the zero Principal, which can do nothing.
func PrincipalFrom(r *http.Request) Principal {
	p, _ := r.Context().Value(principalKey{}).(Principal)
	return p
}

// Access says how the panel is reached, which decides what it trusts.
type Access struct {
	BehindProxy bool
	Hosts       []string // extra names from -host
}

func hostName(hostport string) string {
	host, _, err := net.SplitHostPort(hostport)
	if err != nil {
		host = strings.TrimSuffix(strings.TrimPrefix(hostport, "["), "]")
	}
	return strings.ToLower(strings.TrimSuffix(host, "."))
}

// HostAllowed stops DNS rebinding, where another website points its own name
// at this computer. Addresses and this computer's own names are safe.
func (a Access) HostAllowed(hostport string) bool {
	host := hostName(hostport)
	if host == "" {
		return false
	}
	if host == "localhost" || net.ParseIP(host) != nil {
		return true
	}
	if own, err := os.Hostname(); err == nil {
		own = strings.ToLower(strings.TrimSuffix(own, "."))
		if host == own || host == own+".local" {
			return true
		}
	}
	return slices.ContainsFunc(a.Hosts, func(h string) bool { return hostName(h) == host })
}

// fromProxy reports whether X-Forwarded-* headers can be believed.
func (a Access) fromProxy(r *http.Request) bool {
	return a.BehindProxy && IsLoopback(hostName(r.RemoteAddr))
}

// ClientAddr is the address the request really came from.
func (a Access) ClientAddr(r *http.Request) string {
	if a.fromProxy(r) {
		// The proxy appends what it saw; anything earlier came from the client.
		if values := r.Header.Values("X-Forwarded-For"); len(values) > 0 {
			parts := strings.Split(values[len(values)-1], ",")
			if ip := net.ParseIP(strings.TrimSpace(parts[len(parts)-1])); ip != nil {
				return ip.String()
			}
		}
	}
	return hostName(r.RemoteAddr)
}

func (a Access) Secure(r *http.Request) bool {
	if r.TLS != nil {
		return true
	}
	if !a.fromProxy(r) {
		return false
	}
	values := r.Header.Values("X-Forwarded-Proto")
	if len(values) == 0 {
		return false
	}
	parts := strings.Split(values[len(values)-1], ",")
	return strings.EqualFold(strings.TrimSpace(parts[len(parts)-1]), "https")
}

func IsLoopback(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}
