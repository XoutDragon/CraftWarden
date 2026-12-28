package auth

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"craftwarden/internal/apierr"
	"craftwarden/internal/system"
)

// API tokens let an AI agent use the panel through /mcp, and nothing else.

const (
	TokenPrefix    = "cw_"
	maxTokens      = 100
	maxTokenName   = 64
	maxTokenDays   = 3650
	saveUsedEvery  = time.Minute
	kindToken      = "token"
	tokensFileName = "tokens.json"
)

// TokenPermissions is what a token may be given. manage is never among them.
var TokenPermissions = []Permission{PermView, PermControl, PermCommand, PermContent, PermDevelop}

// APIToken is one entry in tokens.json. The token itself is never stored.
type APIToken struct {
	ID          string       `json:"id"`
	Name        string       `json:"name"`
	Hash        string       `json:"hash"` // SHA-256 of the token, in hex
	Permissions []Permission `json:"permissions"`
	AllServers  bool         `json:"allServers,omitempty"`
	Servers     []string     `json:"servers"`
	Created     time.Time    `json:"created"`
	Expires     *time.Time   `json:"expires,omitempty"`
	LastUsed    *time.Time   `json:"lastUsed,omitempty"`
}

// TokenView is a token as the API shows it: never the hash.
type TokenView struct {
	ID          string       `json:"id"`
	Name        string       `json:"name"`
	Permissions []Permission `json:"permissions"`
	AllServers  bool         `json:"allServers"`
	Servers     []string     `json:"servers"`
	Created     time.Time    `json:"created"`
	Expires     *time.Time   `json:"expires"`
	LastUsed    *time.Time   `json:"lastUsed"`
}

func (t APIToken) view() TokenView {
	return TokenView{
		ID: t.ID, Name: t.Name, Permissions: slices.Clone(t.Permissions), AllServers: t.AllServers,
		Servers: append([]string{}, t.Servers...), Created: t.Created, Expires: t.Expires, LastUsed: t.LastUsed,
	}
}

// PrincipalFrom is what the token may do. An empty list of servers in a Principal
// means all of them, so a token without AllServers never gets an empty one.
func (t APIToken) PrincipalFrom() (Principal, bool) {
	p := Principal{Name: t.Name, Kind: kindToken}
	// A hand-edited file can't give a token more than the panel would.
	for _, perm := range t.Permissions {
		if slices.Contains(TokenPermissions, perm) {
			p.Permissions = append(p.Permissions, perm)
		}
	}
	if !t.AllServers {
		if len(t.Servers) == 0 {
			return Principal{}, false
		}
		p.Servers = slices.Clone(t.Servers)
	}
	return p, true
}

func (a *Auth) TokensPath() string { return filepath.Join(a.Dir, tokensFileName) }

func (a *Auth) loadTokens() error {
	b, err := os.ReadFile(a.TokensPath())
	switch {
	case errors.Is(err, os.ErrNotExist):
		return nil
	case err != nil:
		return err
	}
	if err := json.Unmarshal(b, &a.tokens); err != nil {
		return fmt.Errorf("%s is damaged; delete it to revoke every token: %w", a.TokensPath(), err)
	}
	return nil
}

// saveTokensLocked writes the tokens and only then starts using them.
func (a *Auth) saveTokensLocked(tokens []APIToken) error {
	b, err := json.MarshalIndent(tokens, "", "  ")
	if err != nil {
		return err
	}
	if err := system.WriteFileAtomic(a.TokensPath(), b); err != nil {
		return err
	}
	a.tokens = tokens
	return nil
}

// TokenRequest is what an admin asks for.
type TokenRequest struct {
	Name        string       `json:"name"`
	Permissions []Permission `json:"permissions"`
	AllServers  bool         `json:"allServers"`
	Servers     []string     `json:"servers"`
	ExpiresDays int          `json:"expiresDays"` // 0 means it does not expire
}

// CreateToken makes a token and returns it. This is the only time it exists
// outside the program that uses it.
func (a *Auth) CreateToken(in TokenRequest, serverExists func(id string) bool) (string, TokenView, error) {
	var none TokenView
	name := strings.TrimSpace(in.Name)
	if name == "" || utf8.RuneCountInString(name) > maxTokenName ||
		strings.ContainsFunc(name, func(r rune) bool { return !unicode.IsPrint(r) }) {
		return "", none, apierr.Invalid(fmt.Sprintf("give the token a name of up to %d characters", maxTokenName))
	}
	for _, p := range in.Permissions {
		if !slices.Contains(TokenPermissions, p) {
			return "", none, apierr.Invalid("a token can have view, control, command, content and develop, and nothing else")
		}
	}
	t := APIToken{Name: name, AllServers: in.AllServers, Servers: []string{}}
	// Every token can view: the other permissions are no use blind.
	for _, p := range TokenPermissions {
		if p == PermView || slices.Contains(in.Permissions, p) {
			t.Permissions = append(t.Permissions, p)
		}
	}
	if !in.AllServers {
		for _, id := range in.Servers {
			if !serverExists(id) {
				return "", none, apierr.Invalid("one of those servers no longer exists; choose again")
			}
			if !slices.Contains(t.Servers, id) {
				t.Servers = append(t.Servers, id)
			}
		}
		if len(t.Servers) == 0 {
			return "", none, apierr.Invalid("choose at least one server, or all servers")
		}
	}
	if in.ExpiresDays < 0 || in.ExpiresDays > maxTokenDays {
		return "", none, apierr.Invalid(fmt.Sprintf("the token can last 1 to %d days, or 0 for no end", maxTokenDays))
	}

	token := TokenPrefix + randomText(32)
	a.Mu.Lock()
	defer a.Mu.Unlock()
	if len(a.tokens) >= maxTokens {
		return "", none, apierr.Conflict(fmt.Sprintf("there are already %d tokens; revoke one first", maxTokens))
	}
	// The audit log tells tokens apart by name.
	if slices.ContainsFunc(a.tokens, func(o APIToken) bool { return strings.EqualFold(o.Name, t.Name) }) {
		return "", none, apierr.Conflict("there is already a token with that name")
	}
	t.ID, t.Hash, t.Created = randomText(9), TokenKey(token), a.Now().UTC()
	if in.ExpiresDays > 0 {
		end := t.Created.Add(time.Duration(in.ExpiresDays) * 24 * time.Hour)
		t.Expires = &end
	}
	if err := a.saveTokensLocked(append(slices.Clone(a.tokens), t)); err != nil {
		return "", none, err
	}
	return token, t.view(), nil
}

func (a *Auth) Tokens() []TokenView {
	a.Mu.Lock()
	defer a.Mu.Unlock()
	out := []TokenView{}
	for _, t := range a.tokens {
		out = append(out, t.view())
	}
	return out
}

// RevokeToken deletes a token; it stops working with the next request or call.
func (a *Auth) RevokeToken(id string) (string, error) {
	a.Mu.Lock()
	defer a.Mu.Unlock()
	i := slices.IndexFunc(a.tokens, func(t APIToken) bool { return t.ID == id })
	if i < 0 {
		return "", apierr.New(404, "token not found")
	}
	name := a.tokens[i].Name
	return name, a.saveTokensLocked(slices.Delete(slices.Clone(a.tokens), i, i+1))
}

// TokenByID returns a token's name and what it may do now, without counting as
// a use of it. Revoked and expired tokens are nobody.
func (a *Auth) TokenByID(id string) (Principal, bool) {
	a.Mu.Lock()
	defer a.Mu.Unlock()
	i := slices.IndexFunc(a.tokens, func(t APIToken) bool { return t.ID == id })
	if i < 0 || a.tokens[i].Expires != nil && !a.Now().Before(*a.tokens[i].Expires) {
		return Principal{}, false
	}
	return a.tokens[i].PrincipalFrom()
}

// UseToken returns who the token with this hash is, and records that it was
// used. Revoked and expired tokens are nobody.
func (a *Auth) UseToken(hash string) (id string, p Principal, ok bool) {
	a.Mu.Lock()
	defer a.Mu.Unlock()
	i := slices.IndexFunc(a.tokens, func(t APIToken) bool { return t.Hash == hash })
	if i < 0 {
		return "", Principal{}, false
	}
	t := a.tokens[i]
	now := a.Now().UTC()
	if t.Expires != nil && !now.Before(*t.Expires) {
		return "", Principal{}, false
	}
	if p, ok = t.PrincipalFrom(); !ok {
		return "", Principal{}, false
	}
	a.tokens[i].LastUsed = &now
	// The file is only written now and then.
	if now.Sub(a.saved) >= saveUsedEvery {
		a.saved = now
		if err := a.saveTokensLocked(a.tokens); err != nil {
			log.Print(err)
		}
	}
	return t.ID, p, true
}
