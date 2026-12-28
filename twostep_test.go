package main

import (
	"crypto/hmac"
	"crypto/sha1"
	"encoding/base32"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"craftwarden/internal/auth"
)

// authenticator is what a phone would show at a time.
func authenticator(t *testing.T, secret string, at time.Time) string {
	t.Helper()
	key, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(secret)
	must(t, err)
	mac := hmac.New(sha1.New, key)
	mac.Write(binary.BigEndian.AppendUint64(nil, uint64(at.Unix()/30)))
	sum := mac.Sum(nil)
	return fmt.Sprintf("%06d", (binary.BigEndian.Uint32(sum[sum[19]&15:])&0x7fffffff)%1_000_000)
}

func answer[T any](t *testing.T, w *httptest.ResponseRecorder) (out T) {
	t.Helper()
	want(t, w, 200)
	must(t, json.Unmarshal(w.Body.Bytes(), &out))
	return out
}

func TestTwoStepSignIn(t *testing.T) {
	m, _ := testServer(t)
	p := testPanel(t, m, auth.Access{})
	admin, _, _ := signedIn(t, p.Panel)
	helper := account(t, p, admin, "helper", "none")
	other := p.Login(t, "helper", testPassword)
	body, err := json.Marshal(auth.RoleChange{Name: "Trusted", TwoStep: true, Servers: map[string][]string{"abc": {"power"}}})
	must(t, err)
	role := answer[auth.Role](t, p.Do("POST", "/api/roles", string(body), admin))
	want(t, p.Do("PUT", "/api/roles/"+role.ID+"/members/helper", "", admin), 204)

	// The role gives nothing until the account has two steps.
	want(t, p.Do("POST", "/api/servers/abc/start", "", helper), 404)
	if got := p.Do("GET", "/api/session", "", helper).Body.String(); !strings.Contains(got, `"needsTwoStep":["Trusted"]`) {
		t.Error(got)
	}

	now := time.Unix(2_000_000_000, 0)
	p.Auth.Now = func() time.Time { return now }
	helper, other = p.Login(t, "helper", testPassword), p.Login(t, "helper", testPassword)
	admin = p.Login(t, "admin", testPassword)
	want(t, p.Do("POST", "/api/two-step", `{"password":"wrong password here"}`, helper), 400)
	setup := answer[struct {
		Secret, URI string
		QR          []string
	}](t, p.Do("POST", "/api/two-step", `{"password":"`+testPassword+`"}`, helper))
	if len(setup.QR) < 21 || !strings.HasPrefix(setup.URI, "otpauth://totp/CraftWarden:helper?") {
		t.Fatal(setup.URI, len(setup.QR))
	}
	want(t, p.Do("POST", "/api/two-step/confirm", `{"code":"000000x"}`, helper), 400)
	code := authenticator(t, setup.Secret, now)
	w := p.Do("POST", "/api/two-step/confirm", `{"code":"`+code+`"}`, helper)
	recovery := answer[struct{ Recovery []string }](t, w).Recovery
	if len(recovery) != 10 {
		t.Fatal(recovery)
	}
	helper = w.Result().Cookies()[0]
	want(t, p.Do("GET", "/api/servers", "", other), 401) // signed out elsewhere
	want(t, p.Do("POST", "/api/servers/abc/start", "", helper), 409)

	// The password alone signs in no more.
	first := func() string {
		t.Helper()
		w := p.Do("POST", "/api/login", `{"name":"helper","password":"`+testPassword+`"}`, nil)
		if len(w.Result().Cookies()) != 0 {
			t.Fatal("a session for the password alone")
		}
		return answer[struct{ Challenge string }](t, w).Challenge
	}
	second := func(challenge, code string) *httptest.ResponseRecorder {
		return p.Do("POST", "/api/login/code", `{"challenge":"`+challenge+`","code":"`+code+`"}`, nil)
	}
	challenge := first()
	want(t, second("made up", code), 401)
	want(t, second(challenge, code), 401) // used already
	now = now.Add(30 * time.Second)
	w = second(challenge, authenticator(t, setup.Secret, now))
	want(t, w, 204)
	want(t, p.Do("GET", "/api/servers", "", w.Result().Cookies()[0]), 200)
	want(t, second(challenge, recovery[0]), 401) // the challenge is used up

	// A recovery code works once.
	want(t, second(first(), strings.ToUpper(recovery[1])), 204)
	want(t, second(first(), recovery[1]), 401)

	// Guessing is slowed, and a right password doesn't start the count anew.
	now = now.Add(2 * time.Hour)
	limited, last := false, ""
	for range auth.FreeAttempts + 2 {
		w := p.Do("POST", "/api/login", `{"name":"helper","password":"`+testPassword+`"}`, nil)
		if w.Code == 200 {
			last = answer[struct{ Challenge string }](t, w).Challenge
		}
		limited = limited || second(last, "123").Code == http.StatusTooManyRequests
	}
	if !limited {
		t.Error("codes can be guessed without end")
	}
	now = now.Add(2 * time.Hour)

	// A new password keeps the second step, and so does the file.
	admin = p.Login(t, "admin", testPassword)
	want(t, p.Do("PATCH", "/api/users/helper", `{"twoStep":true}`, admin), 400)
	// A change that is refused changes nothing, and nobody drops their own.
	want(t, p.Do("PATCH", "/api/users/helper", `{"twoStep":false,"role":"bogus"}`, admin), 400)
	want(t, p.Do("PATCH", "/api/users/helper", `{"twoStep":false,"password":"short"}`, admin), 400)
	want(t, p.Do("PATCH", "/api/users/admin", `{"twoStep":false}`, admin), 400)
	if !p.Auth.Users()[3].TwoStep {
		t.Fatalf("two-step sign-in went anyway: %+v", p.Auth.Users())
	}
	want(t, p.Do("PATCH", "/api/users/helper", `{"password":"another long password"}`, admin), 204)
	w = p.Do("POST", "/api/login", `{"name":"helper","password":"another long password"}`, nil)
	challenge = answer[struct{ Challenge string }](t, w).Challenge
	helper = second(challenge, recovery[2]).Result().Cookies()[0]
	file, err := os.ReadFile(p.Audit.Path)
	must(t, err)
	if !strings.Contains(string(file), "password accepted, code asked for") || strings.Count(string(file), "password accepted") > 20 {
		t.Error("a right password without a code:", strings.Count(string(file), "password accepted"))
	}
	for _, secret := range []string{setup.Secret, recovery[1], code} {
		if strings.Contains(string(file), secret) {
			t.Error("in the audit log:", secret)
		}
	}

	// Turning it off takes the password and a code; an admin needs neither.
	want(t, p.Do("DELETE", "/api/two-step", `{"password":"another long password","code":"123"}`, helper), 400)
	want(t, p.Do("DELETE", "/api/two-step", `{"password":"another long password","code":"`+recovery[3]+`"}`, helper), 204)
	want(t, p.Do("POST", "/api/servers/abc/start", "", helper), 404) // the role waits again
	want(t, p.Do("PATCH", "/api/users/helper", `{"twoStep":false}`, admin), 204)
}

// The owner of the computer gets back in without the phone.
func TestResetPasswordEndsTwoStep(t *testing.T) {
	m, _ := testServer(t)
	p := testPanel(t, m, auth.Access{})
	admin, _, _ := signedIn(t, p.Panel)
	setup := answer[struct{ Secret string }](t, p.Do("POST", "/api/two-step", `{"password":"`+testPassword+`"}`, admin))
	want(t, p.Do("POST", "/api/two-step/confirm", `{"code":"`+authenticator(t, setup.Secret, time.Now())+`"}`, admin), 200)
	m.Close(5 * time.Second)
	name, password, err := auth.ResetPassword(m.DataDir, "admin")
	must(t, err)
	again := testPanel(t, m, auth.Access{})
	again.Login(t, name, password)
}
