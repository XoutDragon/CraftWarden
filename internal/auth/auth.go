// Package auth is who may use the panel: accounts, sessions, tokens,
// permissions, the audit log and the limit on failed sign-ins.
package auth

import (
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"craftwarden/internal/apierr"
	"craftwarden/internal/system"
)

const (
	passwordRounds  = 600_000
	minPassword     = 10
	maxPassword     = 128
	SessionLifetime = 30 * 24 * time.Hour
)

const chooseRole = "choose viewer, operator, admin or none"

var nameRE = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,32}$`)

var (
	ErrWrongLogin = apierr.New(401, "wrong name or password")
	errBusy       = apierr.New(503, "CraftWarden is busy checking other passwords; try again in a moment")
)

// Account is one entry in users.json.
type Account struct {
	Name   string `json:"name"`
	Role   string `json:"role"`
	Salt   []byte `json:"salt"`
	Rounds int    `json:"rounds"`
	Hash   []byte `json:"hash"`
	Audit  bool   `json:"audit,omitempty"` // may read the audit log
	// TwoStep is set for an account that signs in with a code too.
	TwoStep *twoStep `json:"twoStep,omitempty"`
	Links   []Link   `json:"links,omitempty"` // other ways to sign in
}

// session is one entry in sessions.json. The cookie itself is never stored.
type session struct {
	Name string `json:"name"`
	// Salt ties the session to one password: a new password has a new salt, so
	// old sessions stop working even if sessions.json could not be rewritten.
	Salt    []byte    `json:"salt"`
	Expires time.Time `json:"expires"`
}

// UserView is an account as the API shows it: never the hash.
type UserView struct {
	Name string `json:"name"`
	Role string `json:"role"`
	// Audit says the account was allowed to read the audit log. Admins may anyway.
	Audit   bool `json:"audit,omitempty"`
	TwoStep bool `json:"twoStep,omitempty"`
	// Links are the providers the account can sign in with.
	Links []string `json:"links,omitempty"`
}

func view(u Account) UserView {
	var links []string
	for _, l := range u.Links {
		links = append(links, l.Provider)
	}
	return UserView{u.Name, u.Role, u.Audit, u.TwoStep != nil, links}
}

// Signin is what the first or the second step of signing in comes to.
type Signin struct {
	Token     string // of a session, once signed in
	Challenge string // else what the second step is for
	// Note says that this wait for a code belongs in the audit log.
	Note bool
	User UserView
}

// Auth holds the accounts and who is signed in.
type Auth struct {
	Dir     string // data/panel
	Rounds  int    // lowered in tests
	Now     func() time.Time
	limiter *limiter
	hashing chan struct{} // bounds how many passwords are hashed at once
	Queue   chan struct{} // bounds how many are hashing or waiting to

	Mu       sync.Mutex
	users    []Account
	sessions map[string]session // by SHA-256 of the cookie, in hex
	tokens   []APIToken         // for AI agents
	roles    []Role
	// Sign-ins waiting for their second step, and accounts turning it on.
	challenges map[string]waiting
	// When each account's waits for a code were last written to the audit log.
	noted     map[string][]time.Time
	enrolling map[string]waiting
	saved     time.Time // when last-used times were last written
	setupCode string    // empty once an account exists
}

func New(dataDir string) (*Auth, error) {
	a := &Auth{
		Dir:      filepath.Join(dataDir, "panel"),
		Rounds:   passwordRounds,
		Now:      time.Now,
		sessions: map[string]session{},
	}
	slots := max(1, runtime.NumCPU()-1)
	a.hashing, a.Queue = make(chan struct{}, slots), make(chan struct{}, max(8, 5*slots))
	a.limiter = newLimiter(func() time.Time { return a.Now() })
	if err := os.MkdirAll(a.Dir, 0o700); err != nil {
		return nil, err
	}
	if err := os.Chmod(a.Dir, 0o700); err != nil {
		return nil, err
	}
	// An unreadable accounts file must stop the panel: treating it as empty
	// would let whoever has the setup code replace every account.
	b, err := os.ReadFile(a.UsersPath())
	switch {
	case errors.Is(err, os.ErrNotExist):
	case err != nil:
		return nil, err
	default:
		if err := json.Unmarshal(b, &a.users); err != nil {
			return nil, fmt.Errorf("%s is damaged: %w", a.UsersPath(), err)
		}
	}
	// A lost sessions file only signs people out.
	if b, err := os.ReadFile(a.SessionsPath()); err == nil {
		if err := json.Unmarshal(b, &a.sessions); err != nil || a.sessions == nil {
			log.Printf("ignoring damaged %s; everyone has to sign in again", a.SessionsPath())
			a.sessions = map[string]session{}
		}
	}
	if err := a.loadTokens(); err != nil {
		return nil, err
	}
	if err := a.loadRoles(); err != nil {
		return nil, err
	}
	if len(a.users) == 0 {
		a.tokens, a.roles = nil, nil
		a.setupCode = randomText(16)
		a.sessions = map[string]session{}
	}
	return a, nil
}

func (a *Auth) UsersPath() string    { return filepath.Join(a.Dir, "users.json") }
func (a *Auth) SessionsPath() string { return filepath.Join(a.Dir, "sessions.json") }

func randomText(n int) string {
	b := make([]byte, n)
	rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

// SetupCode is the one-time code for creating the first account, or empty.
func (a *Auth) SetupCode() string {
	a.Mu.Lock()
	defer a.Mu.Unlock()
	return a.setupCode
}

func (a *Auth) HasAccounts() bool {
	a.Mu.Lock()
	defer a.Mu.Unlock()
	return len(a.users) > 0
}

func checkPassword(password string) error {
	if n := utf8.RuneCountInString(password); n < minPassword || n > maxPassword {
		return apierr.Invalid(fmt.Sprintf("the password must be %d to %d characters", minPassword, maxPassword))
	}
	return nil
}

func checkAccount(name, role string) error {
	if !nameRE.MatchString(name) || name == "." || name == ".." {
		return apierr.Invalid("the name must be 1 to 32 letters, numbers, dots, dashes or underscores")
	}
	if RolePermissions[role] == nil {
		return apierr.Invalid(chooseRole)
	}
	return nil
}

func (a *Auth) derive(password string, salt []byte, rounds int) ([]byte, error) {
	select {
	case a.Queue <- struct{}{}:
		defer func() { <-a.Queue }()
	default:
		return nil, errBusy
	}
	a.hashing <- struct{}{}
	defer func() { <-a.hashing }()
	key, err := pbkdf2.Key(sha256.New, password, salt, rounds, sha256.Size)
	if err != nil {
		panic(err) // only possible with impossible parameters
	}
	return key, nil
}

// newAccount hashes a password. It is slow, so never call it holding a.mu.
func (a *Auth) newAccount(name, role, password string) (Account, error) {
	salt := make([]byte, 16)
	rand.Read(salt)
	hash, err := a.derive(password, salt, a.Rounds)
	return Account{Name: name, Role: role, Salt: salt, Rounds: a.Rounds, Hash: hash}, err
}

// findLocked returns the position of an account, ignoring case, or -1.
func (a *Auth) findLocked(name string) int {
	// EqualFold also matches look-alikes such as ſ for s, which the guessing
	// limit would count separately. Only real names can match.
	if !nameRE.MatchString(name) {
		return -1
	}
	return slices.IndexFunc(a.users, func(u Account) bool { return strings.EqualFold(u.Name, name) })
}

// verify checks a password, taking as long for an unknown name as for a wrong
// password. It returns the account that matched.
func (a *Auth) verify(name, password string) (Account, bool, error) {
	a.Mu.Lock()
	var u Account
	known := false
	if i := a.findLocked(name); i >= 0 {
		u, known = a.users[i], true
	}
	a.Mu.Unlock()
	if !known {
		u = Account{Salt: make([]byte, 16), Rounds: a.Rounds}
	}
	// No account can have a password this long, whatever the name.
	if len(password) > 4*maxPassword {
		password = ""
	}
	got, err := a.derive(password, u.Salt, u.Rounds)
	return u, err == nil && subtle.ConstantTimeCompare(got, u.Hash) == 1 && known, err
}

// AccountName returns the stored name of an account, or empty.
func (a *Auth) AccountName(name string) string {
	a.Mu.Lock()
	defer a.Mu.Unlock()
	if i := a.findLocked(name); i >= 0 {
		return a.users[i].Name
	}
	return ""
}

// guard runs a password or code check under the guessing limit.
func (a *Auth) guard(name, addr string, check func() (bool, error)) (bool, error) {
	return a.guardKeys(limitKeys(name, addr), check)
}

func (a *Auth) guardKeys(keys []string, check func() (bool, error)) (bool, error) {
	if wait := a.limiter.begin(keys); wait > 0 {
		return false, apierr.New(429, fmt.Sprintf("too many attempts; try again in %d seconds", int(wait/time.Second)+1))
	}
	ok, err := check()
	switch {
	case err != nil:
		a.limiter.refund(keys) // nothing was checked, so it was not a guess
	case ok:
		a.limiter.succeed(keys)
	}
	return ok, err
}

// Setup creates the first account, an admin, and signs it in.
func (a *Auth) Setup(code, name, password, addr string) (token string, err error) {
	ok, err := a.guard("", addr, func() (bool, error) {
		want := a.SetupCode()
		return want != "" && subtle.ConstantTimeCompare([]byte(code), []byte(want)) == 1, nil
	})
	if err != nil {
		return "", err
	}
	if !ok {
		return "", apierr.New(403, "that setup link is not valid; use the newest one shown where CraftWarden is running")
	}
	if err := checkAccount(name, RoleAdmin); err != nil {
		return "", err
	}
	if err := checkPassword(password); err != nil {
		return "", err
	}
	u, err := a.newAccount(name, RoleAdmin, password)
	if err != nil {
		return "", err
	}

	a.Mu.Lock()
	defer a.Mu.Unlock()
	if a.setupCode == "" || len(a.users) > 0 {
		return "", apierr.Conflict("the first account already exists; sign in")
	}
	// Tokens from before the accounts were reset must not come back with them.
	if err := a.saveTokensLocked([]APIToken{}); err != nil {
		return "", err
	}
	if err := a.saveRolesLocked([]Role{}); err != nil {
		return "", err
	}
	if err := a.saveUsersLocked([]Account{u}); err != nil {
		return "", err
	}
	a.setupCode = ""
	return a.startSessionLocked(u)
}

func (a *Auth) Login(name, password, addr string) (Signin, error) {
	var u Account
	ok, err := a.guard(name, addr, func() (ok bool, err error) {
		u, ok, err = a.verify(name, password)
		return ok, err
	})
	if err != nil {
		return Signin{}, err
	}
	if !ok {
		return Signin{}, ErrWrongLogin
	}
	a.Mu.Lock()
	defer a.Mu.Unlock()
	// The password may have changed while we were checking it.
	i := a.findLocked(u.Name)
	if i < 0 || !slices.Equal(a.users[i].Salt, u.Salt) {
		return Signin{}, ErrWrongLogin
	}
	out := Signin{User: view(a.users[i])}
	if a.users[i].TwoStep != nil {
		out.Challenge, out.Note = a.challengeLocked(a.users[i]), a.noteLocked(a.users[i].Name)
		return out, nil
	}
	out.Token, err = a.startSessionLocked(a.users[i])
	return out, err
}

func TokenKey(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func (a *Auth) startSessionLocked(u Account) (string, error) {
	token := randomText(32)
	next := maps.Clone(a.sessions)
	maps.DeleteFunc(next, func(_ string, s session) bool { return !a.Now().Before(s.Expires) })
	next[TokenKey(token)] = session{Name: u.Name, Salt: u.Salt, Expires: a.Now().Add(SessionLifetime).UTC()}
	if err := a.writeSessions(next); err != nil {
		return "", err
	}
	a.sessions = next
	return token, nil
}

// Lookup returns who a session cookie belongs to.
func (a *Auth) Lookup(token string) (Principal, bool) {
	if token == "" {
		return Principal{}, false
	}
	a.Mu.Lock()
	defer a.Mu.Unlock()
	s, ok := a.sessions[TokenKey(token)]
	if !ok || !a.Now().Before(s.Expires) {
		return Principal{}, false
	}
	i := a.findLocked(s.Name)
	if i < 0 || !slices.Equal(a.users[i].Salt, s.Salt) {
		return Principal{}, false
	}
	u := a.users[i]
	perms := slices.Clone(RolePermissions[u.Role])
	if u.Audit && u.Role != RoleAdmin {
		perms = append(perms, PermAudit)
	}
	return Principal{Name: u.Name, Kind: "user", Permissions: perms,
		Limited: u.Role == RoleNone, Grants: a.grantsLocked(u.Name)}, true
}

func (a *Auth) Logout(token string) {
	a.Mu.Lock()
	defer a.Mu.Unlock()
	delete(a.sessions, TokenKey(token))
	if err := a.writeSessions(a.sessions); err != nil {
		log.Print(err)
	}
}

// endSessionsLocked signs one account out everywhere.
func (a *Auth) endSessionsLocked(name string) {
	maps.DeleteFunc(a.sessions, func(_ string, s session) bool { return strings.EqualFold(s.Name, name) })
	if err := a.writeSessions(a.sessions); err != nil {
		log.Print(err)
	}
}

func (a *Auth) writeSessions(sessions map[string]session) error {
	b, err := json.MarshalIndent(sessions, "", "  ")
	if err != nil {
		return err
	}
	return system.WriteFileAtomic(a.SessionsPath(), b)
}

// saveUsersLocked writes the accounts and only then starts using them.
func (a *Auth) saveUsersLocked(users []Account) error {
	b, err := json.MarshalIndent(users, "", "  ")
	if err != nil {
		return err
	}
	if err := system.WriteFileAtomic(a.UsersPath(), b); err != nil {
		return err
	}
	a.users = users
	return nil
}

// ChangePassword is for the signed-in user. It ends every session of the
// account and returns a new one for the browser that asked.
func (a *Auth) ChangePassword(name, current, next, addr string) (string, error) {
	if err := checkPassword(next); err != nil {
		return "", err
	}
	var old Account
	ok, err := a.guard(name, addr, func() (ok bool, err error) {
		old, ok, err = a.verify(name, current)
		return ok, err
	})
	if err != nil {
		return "", err
	}
	if !ok {
		// Not 401: the session is fine, and the page must not sign out.
		return "", apierr.Invalid("the current password is wrong")
	}
	fresh, err := a.newAccount(old.Name, old.Role, next)
	if err != nil {
		return "", err
	}

	a.Mu.Lock()
	defer a.Mu.Unlock()
	i := a.findLocked(name)
	if i < 0 || !slices.Equal(a.users[i].Salt, old.Salt) {
		return "", apierr.Conflict("this account was changed meanwhile; sign in again")
	}
	// Everything else about the account stays as it is.
	u := a.users[i]
	u.Salt, u.Rounds, u.Hash = fresh.Salt, fresh.Rounds, fresh.Hash
	u.Links = nil // whoever knew the old one may have linked a sign-in
	fresh = u
	users := slices.Clone(a.users)
	users[i] = fresh
	if err := a.saveUsersLocked(users); err != nil {
		return "", err
	}
	a.endSessionsLocked(fresh.Name)
	return a.startSessionLocked(fresh)
}

func (a *Auth) Users() []UserView {
	a.Mu.Lock()
	defer a.Mu.Unlock()
	out := []UserView{}
	for _, u := range a.users {
		out = append(out, view(u))
	}
	return out
}

func (a *Auth) AddUser(name, password, role string) (UserView, error) {
	if err := checkAccount(name, role); err != nil {
		return UserView{}, err
	}
	if err := checkPassword(password); err != nil {
		return UserView{}, err
	}
	u, err := a.newAccount(name, role, password)
	if err != nil {
		return UserView{}, err
	}
	a.Mu.Lock()
	defer a.Mu.Unlock()
	if len(a.users) == 0 {
		return UserView{}, apierr.Conflict("create the first account with the setup link")
	}
	if a.findLocked(name) >= 0 {
		return UserView{}, apierr.Conflict("there is already an account with that name")
	}
	if err := a.saveUsersLocked(append(slices.Clone(a.users), u)); err != nil {
		return UserView{}, err
	}
	return UserView{Name: name, Role: role}, nil
}

func (a *Auth) lastAdminLocked(i int) bool {
	if a.users[i].Role != RoleAdmin {
		return false
	}
	admins := 0
	for _, u := range a.users {
		if u.Role == RoleAdmin {
			admins++
		}
	}
	return admins == 1
}

// UpdateUser changes a role, a password or both; an empty value is left alone.
func (a *Auth) UpdateUser(name, role, password string) error {
	var fresh Account
	if password != "" {
		if err := checkPassword(password); err != nil {
			return err
		}
		var err error
		if fresh, err = a.newAccount("", "", password); err != nil {
			return err
		}
	}
	if role != "" && RolePermissions[role] == nil {
		return apierr.Invalid(chooseRole)
	}
	a.Mu.Lock()
	defer a.Mu.Unlock()
	i := a.findLocked(name)
	if i < 0 {
		return apierr.New(404, "account not found")
	}
	u := a.users[i]
	changed := false
	if role != "" && role != u.Role {
		if a.lastAdminLocked(i) {
			return apierr.Conflict("this is the only admin; make someone else an admin first")
		}
		u.Role, changed = role, true
	}
	if password != "" {
		u.Salt, u.Rounds, u.Hash, changed = fresh.Salt, fresh.Rounds, fresh.Hash, true
		u.Links = nil // whoever knew the old one may have linked a sign-in
	}
	if !changed {
		return nil
	}
	users := slices.Clone(a.users)
	users[i] = u
	if err := a.saveUsersLocked(users); err != nil {
		return err
	}
	a.endSessionsLocked(u.Name)
	return nil
}

// AllowAudit says whether an account may read the audit log. It takes effect at
// once, so the account stays signed in.
func (a *Auth) AllowAudit(name string, allow bool) error {
	a.Mu.Lock()
	defer a.Mu.Unlock()
	i := a.findLocked(name)
	if i < 0 {
		return apierr.New(404, "account not found")
	}
	users := slices.Clone(a.users)
	users[i].Audit = allow
	return a.saveUsersLocked(users)
}

func (a *Auth) DeleteUser(name string) error {
	a.Mu.Lock()
	defer a.Mu.Unlock()
	i := a.findLocked(name)
	if i < 0 {
		return apierr.New(404, "account not found")
	}
	if a.lastAdminLocked(i) {
		return apierr.Conflict("this is the only admin; make someone else an admin first")
	}
	gone := a.users[i].Name
	// First, so that a failure leaves the account rather than its grants.
	if err := a.forgetInRolesLocked(gone); err != nil {
		return err
	}
	if err := a.saveUsersLocked(slices.Delete(slices.Clone(a.users), i, i+1)); err != nil {
		return err
	}
	a.endSessionsLocked(gone)
	return nil
}

// ResetPassword gives an account a new random password, for an owner who is
// locked out. It works on the files, so the panel must not be running.
func ResetPassword(dataDir, name string) (string, string, error) {
	if _, err := os.Stat(filepath.Join(dataDir, "panel", "users.json")); err != nil {
		return "", "", fmt.Errorf("no accounts found in %s; use -data to name CraftWarden's data folder", dataDir)
	}
	unlock, err := system.LockData(dataDir)
	if err != nil {
		return "", "", err
	}
	defer unlock()
	a, err := New(dataDir)
	if err != nil {
		return "", "", err
	}
	a.Mu.Lock()
	i := a.findLocked(name)
	var names []string
	for _, u := range a.users {
		names = append(names, u.Name)
	}
	if i >= 0 {
		name = a.users[i].Name
	}
	a.Mu.Unlock()
	if i < 0 {
		return "", "", fmt.Errorf("no account is called %q; the accounts are: %s", name, strings.Join(names, ", "))
	}
	password := randomText(15)
	// Whoever runs this can read the files anyway, and may have lost the phone.
	if err := a.RemoveTwoStep(name); err != nil {
		return "", "", err
	}
	if err := a.UpdateUser(name, "", password); err != nil {
		return "", "", err
	}
	NewAuditLog(a.Dir).Write(AuditEntry{User: "command line", Kind: "local", Action: "reset-password", Detail: name})
	return name, password, nil
}
