package auth

// Two-step sign-in: after the password, a code from an authenticator app
// (TOTP, RFC 6238) or one of the recovery codes. Each account turns it on for
// itself. The second step is a step of its own, so that another way of passing
// the first one can lead to it too.

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1"
	"crypto/subtle"
	"encoding/base32"
	"encoding/binary"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strings"
	"time"

	"craftwarden/internal/apierr"
)

const (
	codeStep        = 30 * time.Second
	codeDigits      = 6
	recoveryCodes   = 10
	challengeLife   = 15 * time.Minute // longer than the longest wait between guesses
	perAccount      = 5                // sign-ins of one account waiting for a code
	enrollmentLife  = 15 * time.Minute
	maxChallenges   = 1000
	twoStepSecret   = 20 // bytes, as long as SHA-1's output
	twoStepIssuedBy = "CraftWarden"
)

// ErrWrongCode is a second step that did not pass.
var ErrWrongCode = apierr.New(401, "that code is not right")

var base32Text = base32.StdEncoding.WithPadding(base32.NoPadding)

// twoStep is kept with the account that turned it on.
type twoStep struct {
	Secret   []byte   `json:"secret"`
	Last     int64    `json:"last"`     // the time step of the last code taken, so none works twice
	Recovery []string `json:"recovery"` // the SHA-256 of each unused one
}

// waiting is a sign-in that has passed the password, or an account that is
// turning two-step sign-in on.
type waiting struct {
	name    string
	salt    []byte // of the password then, so that a new one ends it
	secret  []byte // only while turning it on
	expires time.Time
}

// totp is the code for one time step.
func totp(secret []byte, step int64) string {
	var counter [8]byte
	binary.BigEndian.PutUint64(counter[:], uint64(step))
	mac := hmac.New(sha1.New, secret)
	mac.Write(counter[:])
	sum := mac.Sum(nil)
	at := sum[len(sum)-1] & 0x0f
	return fmt.Sprintf("%0*d", codeDigits, (binary.BigEndian.Uint32(sum[at:])&0x7fffffff)%1_000_000)
}

// matchTOTP is the time step a code is for, if it is for now or a neighbour of
// now, as clocks differ, and newer than the last one taken.
func matchTOTP(secret []byte, code string, now time.Time, last int64) (int64, bool) {
	current := now.Unix() / int64(codeStep/time.Second)
	for step := current - 1; step <= current+1; step++ {
		if step > last && subtle.ConstantTimeCompare([]byte(totp(secret, step)), []byte(code)) == 1 {
			return step, true
		}
	}
	return 0, false
}

// plainCode takes out what people type between the characters of a code.
func plainCode(code string) string {
	return strings.ToLower(strings.NewReplacer(" ", "", "-", "").Replace(code))
}

// useCodeLocked takes a code of an account with two-step sign-in, so that it
// can't be taken again.
func (a *Auth) useCodeLocked(i int, code string) (bool, error) {
	u := a.users[i]
	if u.TwoStep == nil {
		return false, nil
	}
	next := *u.TwoStep
	code = plainCode(code)
	if step, ok := matchTOTP(next.Secret, code, a.Now(), next.Last); ok {
		next.Last = step
	} else if at := slices.Index(next.Recovery, TokenKey(code)); at >= 0 {
		next.Recovery = slices.Delete(slices.Clone(next.Recovery), at, at+1)
	} else {
		return false, nil
	}
	u.TwoStep = &next
	users := slices.Clone(a.users)
	users[i] = u
	return true, a.saveUsersLocked(users)
}

// checkCode is useCodeLocked behind the guessing limit. Codes have a count of
// their own: a right password must not clear it.
func (a *Auth) checkCode(name, addr string, check func() (bool, error)) error {
	ok, err := a.guardKeys(codeKeys(name, addr), check)
	if err == nil && !ok {
		return ErrWrongCode
	}
	return err
}

func (a *Auth) holdLocked(held map[string]waiting, key string, w waiting) {
	now := a.Now()
	maps.DeleteFunc(held, func(_ string, w waiting) bool { return !now.Before(w.expires) })
	if len(held) >= maxChallenges {
		clear(held)
	}
	held[key] = w
}

// challengeLocked starts the second step for an account.
func (a *Auth) challengeLocked(u Account) string {
	ticket := randomText(32)
	if a.challenges == nil {
		a.challenges = map[string]waiting{}
	}
	// The oldest of this account's go first, so that one account cannot push
	// out everyone else's.
	for {
		oldest, count := "", 0
		for key, w := range a.challenges {
			if w.name == u.Name {
				count++
				if oldest == "" || w.expires.Before(a.challenges[oldest].expires) {
					oldest = key
				}
			}
		}
		if count < perAccount {
			break
		}
		delete(a.challenges, oldest)
	}
	a.holdLocked(a.challenges, TokenKey(ticket), waiting{name: u.Name, salt: u.Salt, expires: a.Now().Add(challengeLife)})
	return ticket
}

// noteLocked says whether to log that an account's password was right and a
// code is awaited. A few an hour show a stolen password; more would only push
// other entries out of the log.
func (a *Auth) noteLocked(name string) bool {
	now := a.Now()
	times := slices.DeleteFunc(a.noted[name], func(t time.Time) bool { return now.Sub(t) >= time.Hour })
	if len(times) >= perAccount {
		return false
	}
	if a.noted == nil {
		a.noted = map[string][]time.Time{}
	}
	a.noted[name] = append(times, now)
	return true
}

var errSignInAgain = apierr.New(401, "that took too long; sign in again")

// waitingLocked is the account a challenge is for.
func (a *Auth) waitingLocked(w waiting, ok bool) (int, error) {
	if !ok || !a.Now().Before(w.expires) {
		return -1, errSignInAgain
	}
	i := a.findLocked(w.name)
	if i < 0 || !slices.Equal(a.users[i].Salt, w.salt) {
		return -1, errSignInAgain
	}
	return i, nil
}

// Challenged is who a second step is for, or empty.
func (a *Auth) Challenged(ticket string) string {
	a.Mu.Lock()
	defer a.Mu.Unlock()
	w, ok := a.challenges[TokenKey(ticket)]
	if i, err := a.waitingLocked(w, ok); err == nil {
		return a.users[i].Name
	}
	return ""
}

// LoginCode is the second step: it signs in whoever passed the first.
func (a *Auth) LoginCode(ticket, code, addr string) (Signin, error) {
	key := TokenKey(ticket)
	name := a.Challenged(ticket)
	if name == "" {
		return Signin{}, errSignInAgain
	}
	var out Signin
	err := a.checkCode(name, addr, func() (bool, error) {
		a.Mu.Lock()
		defer a.Mu.Unlock()
		w, held := a.challenges[key]
		i, err := a.waitingLocked(w, held)
		if err != nil {
			return false, err
		}
		if ok, err := a.useCodeLocked(i, code); !ok || err != nil {
			return false, err
		}
		delete(a.challenges, key)
		out.User = view(a.users[i])
		out.Token, err = a.startSessionLocked(a.users[i])
		return true, err
	})
	return out, err
}

// password checks the password of someone signed in, who is about to change how
// they sign in.
func (a *Auth) password(name, password, addr string) (Account, error) {
	var u Account
	ok, err := a.guard(name, addr, func() (ok bool, err error) {
		u, ok, err = a.verify(name, password)
		return ok, err
	})
	if err == nil && !ok {
		// Not 401: the session is fine, and the page must not sign out.
		err = apierr.Invalid("the current password is wrong")
	}
	return u, err
}

// Enrollment is what an authenticator app needs to make codes.
type Enrollment struct {
	Secret string // in base32, for typing
	URI    string // for a QR code
}

// StartTwoStep makes a secret. It counts once a code made from it comes back.
func (a *Auth) StartTwoStep(name, password, addr string) (Enrollment, error) {
	u, err := a.password(name, password, addr)
	if err != nil {
		return Enrollment{}, err
	}
	if u.TwoStep != nil {
		return Enrollment{}, apierr.Conflict("two-step sign-in is on already")
	}
	secret := make([]byte, twoStepSecret)
	rand.Read(secret)
	a.Mu.Lock()
	defer a.Mu.Unlock()
	if a.enrolling == nil {
		a.enrolling = map[string]waiting{}
	}
	a.holdLocked(a.enrolling, u.Name, waiting{name: u.Name, salt: u.Salt, secret: secret, expires: a.Now().Add(enrollmentLife)})
	text := base32Text.EncodeToString(secret)
	uri := url.URL{Scheme: "otpauth", Host: "totp", Path: "/" + twoStepIssuedBy + ":" + u.Name,
		RawQuery: url.Values{"secret": {text}, "issuer": {twoStepIssuedBy}}.Encode()}
	return Enrollment{text, uri.String()}, nil
}

// ConfirmTwoStep turns two-step sign-in on. It signs the account out everywhere
// else, and answers with a new session and the recovery codes, shown once.
func (a *Auth) ConfirmTwoStep(name, code, addr string) (recovery []string, token string, err error) {
	err = a.checkCode(name, addr, func() (bool, error) {
		a.Mu.Lock()
		defer a.Mu.Unlock()
		w, held := a.enrolling[name]
		i, err := a.waitingLocked(w, held)
		if err != nil {
			return false, apierr.Invalid("start setting up two-step sign-in again")
		}
		step, ok := matchTOTP(w.secret, plainCode(code), a.Now(), 0)
		if !ok {
			return false, nil
		}
		set := &twoStep{Secret: w.secret, Last: step}
		for range recoveryCodes {
			raw := make([]byte, 7)
			rand.Read(raw)
			text := strings.ToLower(base32Text.EncodeToString(raw))[:10]
			recovery = append(recovery, text[:5]+"-"+text[5:])
			set.Recovery = append(set.Recovery, TokenKey(text))
		}
		users := slices.Clone(a.users)
		users[i].TwoStep = set
		if err := a.saveUsersLocked(users); err != nil {
			return false, err
		}
		delete(a.enrolling, name)
		a.endSessionsLocked(name)
		token, err = a.startSessionLocked(users[i])
		return true, err
	})
	if err == ErrWrongCode {
		// Signed in already, so again not 401.
		err = apierr.Invalid("that code is not right; check the clock of this computer and of your phone")
	}
	return recovery, token, err
}

// StopTwoStep turns it off for someone who has the password and a code.
func (a *Auth) StopTwoStep(name, password, code, addr string) error {
	u, err := a.password(name, password, addr)
	if err != nil {
		return err
	}
	err = a.checkCode(u.Name, addr, func() (bool, error) {
		a.Mu.Lock()
		defer a.Mu.Unlock()
		i := a.findLocked(u.Name)
		if i < 0 {
			return false, nil
		}
		return a.useCodeLocked(i, code)
	})
	if err == ErrWrongCode {
		return apierr.Invalid("that code is not right")
	}
	if err != nil {
		return err
	}
	return a.RemoveTwoStep(u.Name)
}

// RemoveTwoStep turns it off without a code: an admin's way to let someone back
// in who lost their phone and their recovery codes.
func (a *Auth) RemoveTwoStep(name string) error {
	a.Mu.Lock()
	defer a.Mu.Unlock()
	i := a.findLocked(name)
	if i < 0 {
		return apierr.New(404, "account not found")
	}
	users := slices.Clone(a.users)
	users[i].TwoStep = nil
	return a.saveUsersLocked(users)
}

// NeedsTwoStep names the roles that give an account nothing until it turns
// two-step sign-in on.
func (a *Auth) NeedsTwoStep(name string) []string {
	a.Mu.Lock()
	defer a.Mu.Unlock()
	out := []string{}
	if i := a.findLocked(name); i >= 0 && a.users[i].TwoStep == nil {
		for _, r := range a.roles {
			if r.TwoStep && r.has(name) {
				out = append(out, r.Name)
			}
		}
	}
	return out
}
