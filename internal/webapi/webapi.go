// Package webapi is what every route of the panel's HTTP API goes through:
// sign-in, permissions, size limits, the audit log and protection against
// other websites. The features add their own routes to it.
package webapi

import (
	"encoding/json"
	"errors"
	"io/fs"
	"log"
	"net/http"
	"os"
	"strings"
	"time"

	"craftwarden/internal/apierr"
	"craftwarden/internal/auth"
)

// SessionCookie holds the session of someone signed in.
const SessionCookie = "craftwarden_session"

// API serves the UI and the JSON API described in the README. The UI uses
// nothing but that API, so the backend can be replaced on its own.
type API struct {
	Auth   *auth.Auth
	Audit  *auth.AuditLog
	Access auth.Access
	Routes map[string]auth.Permission // every API route, checked by the tests
	// Worlds names the servers of a network, so that what custom roles give on
	// each of them counts for the whole.
	Worlds func(network string) []string
	// Changed is called after every change made through a route. It lets event
	// streams drop sessions that just ended.
	Changed func()

	mux    *http.ServeMux
	large  map[string]bool // routes that limit the size of what they are sent themselves
	served http.Handler

	Recheck     time.Duration // how often an open event stream re-checks its session
	BodyTimeout time.Duration // how long a request may take to send its body
	// WriteTimeout is how long a client may take to read what it is sent.
	WriteTimeout time.Duration

	// ServerName is what a server is called, for the audit log.
	ServerName func(id string) string

	changes changeLimit
}

// Call is one API request: what a route handler reads and writes besides its
// result.
type Call struct {
	W      http.ResponseWriter
	R      *http.Request
	User   auth.Principal
	Detail string // for the audit log; never a password
	// Unchanged says the request did nothing, so it is not logged.
	Unchanged bool
}

func (c *Call) token() string {
	cookie, err := c.R.Cookie(SessionCookie)
	if err != nil {
		return ""
	}
	return cookie.Value
}

// LongAnswer allows for a plan that is slowed near Modrinth's rate limit. It is
// called once the body has been read.
func (c *Call) LongAnswer() {
	_ = http.NewResponseController(c.W).SetWriteDeadline(time.Now().Add(10 * time.Minute))
}

// UploadTime is how long an upload may take.
const UploadTime = 30 * time.Minute

// LongUpload gives an upload its time. Only a signed-in admin gets this long to
// send a body.
func (c *Call) LongUpload() {
	rc := http.NewResponseController(c.W)
	_ = rc.SetReadDeadline(time.Now().Add(UploadTime))
	_ = rc.SetWriteDeadline(time.Now().Add(UploadTime))
}

// SetCookie gives the browser a session, or takes it away for an empty token.
func (a *API) SetCookie(c *Call, token string) {
	maxAge := int(auth.SessionLifetime / time.Second)
	if token == "" {
		maxAge = -1
	}
	http.SetCookie(c.W, &http.Cookie{
		Name: SessionCookie, Value: token, Path: "/", MaxAge: maxAge,
		HttpOnly: true, SameSite: http.SameSiteStrictMode, Secure: a.Access.Secure(c.R),
	})
}

func (a *API) ServeHTTP(w http.ResponseWriter, r *http.Request) { a.served.ServeHTTP(w, r) }

// WriteBy gives the client until the write timeout to take what is written
// from now on. Without it, one that stops reading keeps its connection for good.
func (a *API) WriteBy(w http.ResponseWriter) {
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(a.WriteTimeout))
}

// noWriteDeadline is for while nothing is being written. Over HTTP/2 a deadline
// that passes ends the request even then.
func noWriteDeadline(w http.ResponseWriter) {
	_ = http.NewResponseController(w).SetWriteDeadline(time.Time{})
}

// New serves the UI from web, and the routes for accounts.
func New(accounts *auth.Auth, how auth.Access, web fs.FS) *API {
	a := &API{
		Auth: accounts, Audit: auth.NewAuditLog(accounts.Dir), Access: how,
		mux: http.NewServeMux(), Routes: map[string]auth.Permission{}, large: map[string]bool{},
		Changed: func() {},
		Recheck: 30 * time.Second, BodyTimeout: 30 * time.Second, WriteTimeout: time.Minute,
	}
	a.mux.Handle("GET /", static(web))
	a.accountRoutes()
	a.roleRoutes()
	a.auditRoutes()
	a.served = a.protect(a.mux)
	return a
}

// Route is the only way to add an API route. It checks the permission before
// the handler sees the request.
func (a *API) Route(pattern string, need auth.Permission, serve func(c *Call)) {
	switch need {
	case auth.PermPublic, auth.PermView, auth.PermControl, auth.PermCommand, auth.PermContent, auth.PermManage,
		auth.PermLogs, auth.PermPlayers, auth.PermBackup, auth.PermRestore, auth.PermSchedule, auth.PermFiles, auth.PermConfig, auth.PermAudit:
	default:
		panic("route " + pattern + " names no permission")
	}
	a.Routes[pattern] = need
	a.mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
		c := &Call{W: w, R: r}
		if need != auth.PermPublic {
			user, ok := a.Auth.Lookup(c.token())
			if !ok {
				WriteResult(w, nil, apierr.New(401, "sign in to continue"))
				return
			}
			// Custom roles count only for the server or network in the address.
			if server, ok := pathID(pattern, "/api/servers/{id}", r); ok {
				if !user.Allows(server) {
					WriteResult(w, nil, apierr.New(404, "server not found"))
					return
				}
				user = user.On(server)
			} else if network, ok := pathID(pattern, "/api/networks/{id}", r); ok && a.Worlds != nil {
				user = user.On(a.Worlds(network)...)
			}
			if !user.Can(need) {
				WriteResult(w, nil, apierr.New(403, "your account can't do that; ask an admin"))
				return
			}
			// Every change is logged, and the log is a limited size: nobody but
			// an admin may fill it fast enough to push out what others did.
			if r.Method != http.MethodGet && r.Method != http.MethodHead && !user.Can(auth.PermManage) {
				if !a.changes.begin(user.Name) {
					WriteResult(w, nil, errTooManyChanges)
					return
				}
				defer a.changes.end(user.Name)
				if !a.changes.take(user.Name, a.Auth.Now()) {
					WriteResult(w, nil, errTooManyChanges)
					return
				}
			}
			c.User = user
			c.R = r.WithContext(auth.WithPrincipal(r.Context(), user))
		}
		serve(c)
	})
}

// pathID is the id in a route under prefix.
func pathID(pattern, prefix string, r *http.Request) (string, bool) {
	_, path, _ := strings.Cut(pattern, " ")
	if path != prefix && !strings.HasPrefix(path, prefix+"/") {
		return "", false
	}
	return r.PathValue("id"), true
}

// Page adds what is not part of the API and checks for itself who may see it:
// a page open to everyone, and /mcp with its tokens.
func (a *API) Page(pattern string, serve http.HandlerFunc) {
	if strings.Contains(pattern, "/api/") {
		panic("route " + pattern + " names no permission")
	}
	a.mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
		// A pattern with a wildcard can match the API without naming it.
		if strings.HasPrefix(r.URL.Path, "/api/") {
			http.NotFound(w, r)
			return
		}
		serve(w, r)
	})
}

// Large says that a route, not yet added, limits the size of its body itself:
// an upload is far larger than any other request.
func (a *API) Large(pattern string) string {
	a.large[pattern] = true
	return pattern
}

// Handle adds a route that answers with JSON, and records changes.
func (a *API) Handle(pattern string, need auth.Permission, fn func(c *Call) (any, error)) {
	large := a.large[pattern]
	a.Route(pattern, need, func(c *Call) {
		if !large {
			c.R.Body = http.MaxBytesReader(c.W, c.R.Body, 1<<20)
		}
		// Some actions take minutes, such as a start that downloads Java. With
		// a body the deadline stays, as reading it can itself write a reply.
		if c.R.ContentLength == 0 {
			noWriteDeadline(c.W)
		}
		out, err := fn(c)
		a.WriteBy(c.W)
		// By the pattern, not the method: GET routes also answer HEAD.
		if err == nil && !c.Unchanged && !strings.HasPrefix(pattern, "GET ") {
			a.record(c, pattern, c.R.PathValue("id"), c.Detail)
			a.Changed()
		}
		// Errors we did not write can name files. Keep those in the log.
		if err != nil && (need == auth.PermPublic || IsFileError(err)) {
			if _, ours := errors.AsType[apierr.Error](err); !ours {
				log.Print(err)
				err = apierr.New(500, "something went wrong; CraftWarden's log says what")
			}
		}
		WriteResult(c.W, out, err)
	})
}

// Pictures is the one other site a page may load from, and only pictures: those
// of projects on Modrinth. See Picture in internal/catalog.
const Pictures = "https://cdn.modrinth.com"

// protect keeps other websites open in the same browser from using the panel.
func (a *API) protect(next http.Handler) http.Handler {
	next = http.NewCrossOriginProtection().Handler(next)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a.WriteBy(w)
		// A body that never arrives would hold its connection for good, even
		// on a request we refuse. Only requests with a body get a deadline:
		// on others it would end the request itself, such as an event stream.
		if r.ContentLength != 0 {
			_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(a.BodyTimeout))
		}
		if !a.Access.HostAllowed(r.Host) {
			http.Error(w, "CraftWarden was opened under a name it does not know. Use its IP address, or restart it with -host NAME.", http.StatusForbidden)
			return
		}
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'self'; img-src 'self' "+Pictures+"; frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "same-origin")
		h.Set("Cache-Control", "no-cache")
		if strings.HasPrefix(r.URL.Path, "/api/") || r.URL.Path == "/mcp" {
			h.Set("Cache-Control", "no-store")
		}
		next.ServeHTTP(w, r)
	})
}

// IsFileError reports an error that can name a file on this computer.
func IsFileError(err error) bool {
	_, path := errors.AsType[*fs.PathError](err)
	_, link := errors.AsType[*os.LinkError](err)
	return path || link
}

// ReadJSON reads a request's body.
func ReadJSON(r *http.Request, out any) error {
	if err := json.NewDecoder(r.Body).Decode(out); err != nil {
		return apierr.Invalid("the request could not be read")
	}
	return nil
}

// WriteResult answers with JSON: the result, or the error.
func WriteResult(w http.ResponseWriter, out any, err error) {
	status := http.StatusOK
	if err != nil {
		status = http.StatusInternalServerError
		if ue, ok := errors.AsType[apierr.Error](err); ok {
			status = ue.Status
		} else {
			log.Print(err)
		}
		out = map[string]string{"error": err.Error()}
	} else if out == nil {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(out)
}

// Steady gives each piece of a large download its own write deadline: a slow
// client can take as long as it likes, a stalled one is still dropped.
func (a *API) Steady(w http.ResponseWriter) http.ResponseWriter { return &steadyWriter{w, a} }

type steadyWriter struct {
	http.ResponseWriter
	a *API
}

func (w *steadyWriter) Write(p []byte) (int, error) {
	w.a.WriteBy(w.ResponseWriter)
	return w.ResponseWriter.Write(p)
}
