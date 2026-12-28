package auth

// An account can be linked to a sign-in at another service, such as Google.
// Only someone signed in links their own, so an email address another service
// reports never decides who gets in.

import (
	"slices"

	"craftwarden/internal/apierr"
)

// Link is one outside sign-in of an account. Issuer and Subject name it: the
// service, and its lasting id for that person.
type Link struct {
	Provider string `json:"provider"`
	Issuer   string `json:"issuer"`
	Subject  string `json:"subject"`
	As       string `json:"as,omitempty"` // for people to read
}

// ErrNotLinked is a sign-in elsewhere that no account is linked to.
var ErrNotLinked = apierr.New(401, "no account is linked to that sign-in")

// BeforeLink checks the password of someone about to link their account. What
// it returns goes to AddLink, so that a password changed meanwhile ends it.
func (a *Auth) BeforeLink(name, password, addr string) ([]byte, error) {
	u, err := a.password(name, password, addr)
	return u.Salt, err
}

// AddLink links an account, in place of an earlier link with the same provider.
func (a *Auth) AddLink(name string, salt []byte, link Link) error {
	a.Mu.Lock()
	defer a.Mu.Unlock()
	i := a.findLocked(name)
	if i < 0 || !slices.Equal(a.users[i].Salt, salt) {
		return errSignInAgain
	}
	if j := a.linkedLocked(link.Provider, link.Issuer, link.Subject); j >= 0 && j != i {
		return apierr.New(409, "another account is already linked to that sign-in")
	}
	u := a.users[i]
	u.Links = slices.DeleteFunc(slices.Clone(u.Links), func(l Link) bool { return l.Provider == link.Provider })
	u.Links = append(u.Links, link)
	users := slices.Clone(a.users)
	users[i] = u
	return a.saveUsersLocked(users)
}

func (a *Auth) linkedLocked(provider, issuer, subject string) int {
	return slices.IndexFunc(a.users, func(u Account) bool {
		return slices.ContainsFunc(u.Links, func(l Link) bool {
			return l.Provider == provider && l.Issuer == issuer && l.Subject == subject
		})
	})
}

// LoginLinked signs in whoever another service says this is. An account with
// two-step sign-in still has to give its code.
func (a *Auth) LoginLinked(provider, issuer, subject string) (Signin, error) {
	a.Mu.Lock()
	defer a.Mu.Unlock()
	i := a.linkedLocked(provider, issuer, subject)
	if i < 0 {
		return Signin{}, ErrNotLinked
	}
	out := Signin{User: view(a.users[i])}
	if a.users[i].TwoStep != nil {
		out.Challenge, out.Note = a.challengeLocked(a.users[i]), a.noteLocked(a.users[i].Name)
		return out, nil
	}
	var err error
	out.Token, err = a.startSessionLocked(a.users[i])
	return out, err
}

// Unlink removes an account's link with a provider, or with all of them when
// provider is empty, and signs the account out everywhere: a session may have
// come from the link.
func (a *Auth) Unlink(name, provider string) error {
	a.Mu.Lock()
	defer a.Mu.Unlock()
	_, err := a.unlinkLocked(name, provider)
	return err
}

// UnlinkOwn is Unlink by the account itself, which stays signed in here, with a
// new session. Without such a link nothing happens and there is no session: a
// request for nothing must not renew one.
func (a *Auth) UnlinkOwn(name, provider string) (string, error) {
	a.Mu.Lock()
	defer a.Mu.Unlock()
	if i := a.findLocked(name); i < 0 || !slices.ContainsFunc(a.users[i].Links, func(l Link) bool { return l.Provider == provider }) {
		return "", nil
	}
	u, err := a.unlinkLocked(name, provider)
	if err != nil {
		return "", err
	}
	return a.startSessionLocked(u)
}

func (a *Auth) unlinkLocked(name, provider string) (Account, error) {
	i := a.findLocked(name)
	if i < 0 {
		return Account{}, apierr.New(404, "account not found")
	}
	u := a.users[i]
	u.Links = slices.DeleteFunc(slices.Clone(u.Links), func(l Link) bool { return provider == "" || l.Provider == provider })
	users := slices.Clone(a.users)
	users[i] = u
	if err := a.saveUsersLocked(users); err != nil {
		return u, err
	}
	a.endSessionsLocked(u.Name)
	return u, nil
}

// LinkedAs is who each of an account's links is, for its owner to see.
func (a *Auth) LinkedAs(name string) map[string]string {
	a.Mu.Lock()
	defer a.Mu.Unlock()
	out := map[string]string{}
	if i := a.findLocked(name); i >= 0 {
		for _, l := range a.users[i].Links {
			out[l.Provider] = l.As
		}
	}
	return out
}
