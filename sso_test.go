package main

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"craftwarden/internal/auth"
)

// provider is an OpenID Connect provider with one person signed in to it.
type provider struct {
	*httptest.Server
	t       *testing.T
	person  string // who is signed in there
	nonce   string
	proof   string         // the PKCE challenge
	claims  map[string]any // changes to the ID token
	refused bool
	asked   int // for a token
}

func newProvider(t *testing.T) *provider {
	p := &provider{t: t, person: "sam-1"}
	p.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/.well-known/openid-configuration" {
			_ = json.NewEncoder(w).Encode(map[string]string{"issuer": p.URL,
				"authorization_endpoint": p.URL + "/authorize", "token_endpoint": p.URL + "/token"})
			return
		}
		p.asked++
		sum := sha256.Sum256([]byte(r.PostFormValue("code_verifier")))
		if r.URL.Path != "/token" || r.PostFormValue("client_secret") != "very-secret-value" || r.PostFormValue("code") != "the-code" ||
			base64.RawURLEncoding.EncodeToString(sum[:]) != p.proof {
			p.refused = true
			w.WriteHeader(400)
			_, _ = w.Write([]byte(`{"error":"invalid_grant"}`))
			return
		}
		claims := map[string]any{"iss": p.URL, "aud": "panel", "sub": p.person, "nonce": p.nonce,
			"exp": time.Now().Add(time.Hour).Unix(), "email": p.person + "@example.com"}
		for k, v := range p.claims {
			claims[k] = v
		}
		b, _ := json.Marshal(claims)
		_ = json.NewEncoder(w).Encode(map[string]string{"id_token": "e30." + base64.RawURLEncoding.EncodeToString(b) + ".c2ln"})
	}))
	t.Cleanup(p.Close)
	return p
}

// visit is the browser going to the provider and coming back: it returns where
// the panel then sends it, and the session if it got one.
func (p *provider) visit(ui panel, start *httptest.ResponseRecorder) (string, *http.Cookie) {
	p.t.Helper()
	to, err := url.Parse(answer[struct{ URL string }](p.t, start).URL)
	must(p.t, err)
	q := to.Query()
	p.nonce, p.proof = q.Get("nonce"), q.Get("code_challenge")
	flow := start.Result().Cookies()[0]
	if flow.SameSite != http.SameSiteLaxMode || !flow.HttpOnly || !strings.HasSuffix(q.Get("redirect_uri"), "/api/sso/callback") {
		p.t.Fatal(flow, q)
	}
	w := ui.Do("GET", "/api/sso/callback?code=the-code&state="+url.QueryEscape(q.Get("state")), "", flow)
	want(p.t, w, 303)
	var session *http.Cookie
	for _, c := range w.Result().Cookies() {
		if c.Name == "craftwarden_session" {
			session = c
		}
	}
	return w.Header().Get("Location"), session
}

func TestSingleSignOn(t *testing.T) {
	m, _ := testServer(t)
	p := testPanel(t, m, auth.Access{})
	admin, _, viewer := signedIn(t, p.Panel)
	sam := account(t, p, admin, "sam", "none")
	// Each visit is a minute after the last, within the limit on returns.
	now := time.Now()
	p.Auth.Now = func() time.Time { return now }
	sam = p.Login(t, "sam", testPassword)
	later := func() { now = now.Add(time.Minute) }
	idp := newProvider(t)
	settings := `{"name":"Work","issuer":"` + idp.URL + `","clientId":"panel","clientSecret":"very-secret-value"}`

	if got := p.Do("GET", "/api/sso", "", nil).Body.String(); strings.TrimSpace(got) != "[]" {
		t.Fatal("on without being set up:", got)
	}
	want(t, p.Do("POST", "/api/sso/start/other", "", nil), 404)
	want(t, p.Do("PUT", "/api/sso/providers/other", settings, viewer), 403)
	want(t, p.Do("PUT", "/api/sso/providers/other", `{"issuer":"http://example.com","clientId":"a","clientSecret":"b"}`, admin), 400)
	want(t, p.Do("PUT", "/api/sso/providers/microsoft", `{"directory":"common","clientId":"a","clientSecret":"b"}`, admin), 400)
	want(t, p.Do("PUT", "/api/sso/providers/other", settings, admin), 204)

	// The secret is saved and never sent back, and is not sent anywhere new.
	got := p.Do("GET", "/api/sso/settings", "", admin).Body.String()
	if strings.Contains(got, "very-secret") || !strings.Contains(got, `"on":true`) {
		t.Error(got)
	}
	want(t, p.Do("PUT", "/api/sso/providers/other", `{"name":"Work","issuer":"`+idp.URL+`","clientId":"panel"}`, admin), 204)
	want(t, p.Do("PUT", "/api/sso/providers/other", `{"issuer":"https://elsewhere.example","clientId":"panel"}`, admin), 400)
	want(t, p.Do("PUT", "/api/sso/providers/other", `{"issuer":"`+idp.URL+`","clientId":"another"}`, admin), 400)

	start := func() *httptest.ResponseRecorder {
		later()
		return p.Do("POST", "/api/sso/start/other", "", nil)
	}
	went := func(where string, session *http.Cookie, expected string) {
		t.Helper()
		if where != expected || session != nil {
			t.Error(where, session)
		}
	}
	// Nobody gets in by being known to the provider, or by an email address.
	where, session := idp.visit(p, start())
	went(where, session, "/#/sso/unlinked")

	// Linking takes the password.
	want(t, p.Do("POST", "/api/sso/link/other", `{"password":"wrong password here"}`, sam), 400)
	link := func(who *http.Cookie) string {
		t.Helper()
		where, _ := idp.visit(p, p.Do("POST", "/api/sso/link/other", `{"password":"`+testPassword+`"}`, who))
		return where
	}
	if where := link(sam); where != "/#/sso/linked" {
		t.Fatal(where)
	}
	if got := p.Do("GET", "/api/session", "", sam).Body.String(); !strings.Contains(got, `"links":{"other":"sam-1@example.com"}`) {
		t.Error(got)
	}
	if where := link(viewer); where != "/#/sso/taken" {
		t.Error("one sign-in for two accounts:", where)
	}
	where, session = idp.visit(p, start())
	if where != "/" || session == nil {
		t.Fatal(where)
	}
	if got := p.Do("GET", "/api/session", "", session).Body.String(); !strings.Contains(got, `"name":"sam"`) {
		t.Error(got)
	}

	// An ID token that is not for this sign-in is refused.
	for claim, value := range map[string]any{"aud": "someone-else", "iss": "https://elsewhere.example",
		"nonce": "old", "azp": "someone-else", "exp": time.Now().Add(-time.Hour).Unix(), "sub": ""} {
		idp.claims = map[string]any{claim: value}
		where, session = idp.visit(p, start())
		went(where, session, "/#/sso/failed")
	}
	idp.claims = nil

	// Nothing to unlink changes nothing.
	w0 := p.Do("DELETE", "/api/sso/link/nonsense", "", sam)
	want(t, w0, 204)
	if len(w0.Result().Cookies()) != 0 {
		t.Error("a session renewed for nothing")
	}

	// A state comes back once, and one address only so often.
	once := start()
	to, err := url.Parse(answer[struct{ URL string }](t, once).URL)
	must(t, err)
	made := "/api/sso/callback?code=made-up&state=" + url.QueryEscape(to.Query().Get("state"))
	flow := once.Result().Cookies()[0]
	went(p.Do("GET", made, "", flow).Header().Get("Location"), nil, "/#/sso/failed")
	idp.asked = 0
	p.Do("GET", made, "", flow)
	for range 30 {
		w := p.Do("POST", "/api/sso/start/other", "", nil)
		to, err := url.Parse(answer[struct{ URL string }](t, w).URL)
		must(t, err)
		p.Do("GET", "/api/sso/callback?code=made-up&state="+url.QueryEscape(to.Query().Get("state")), "", w.Result().Cookies()[0])
	}
	if idp.asked > 12 {
		t.Error("the provider was asked", idp.asked, "times")
	}
	later()

	// The way back only works in the browser that set out.
	first, second := start(), start()
	state, err := url.Parse(answer[struct{ URL string }](t, first).URL)
	must(t, err)
	back := "/api/sso/callback?code=the-code&state=" + url.QueryEscape(state.Query().Get("state"))
	for _, cookie := range []*http.Cookie{nil, second.Result().Cookies()[0], {Name: "craftwarden_sso", Value: "made-up"}} {
		w := p.Do("GET", back, "", cookie)
		went(w.Header().Get("Location"), nil, "/#/sso/expired")
	}

	// A new password, from the account or an admin, removes the links, and
	// unlinking signs out what came from them.
	unlinked := func() {
		t.Helper()
		where, session := idp.visit(p, start())
		went(where, session, "/#/sso/unlinked")
	}
	w := p.Do("POST", "/api/password", `{"current":"`+testPassword+`","new":"`+testPassword+`, changed"}`, sam)
	want(t, w, 204)
	sam = w.Result().Cookies()[0]
	unlinked()
	want(t, p.Do("PATCH", "/api/users/sam", `{"password":"`+testPassword+`"}`, admin), 204)
	sam = p.Login(t, "sam", testPassword)
	if where := link(sam); where != "/#/sso/linked" {
		t.Fatal(where)
	}
	want(t, p.Do("PATCH", "/api/users/sam", `{"password":"`+testPassword+`"}`, admin), 204)
	unlinked()
	sam = p.Login(t, "sam", testPassword)
	link(sam)
	_, session = idp.visit(p, start())
	want(t, p.Do("PATCH", "/api/users/sam", `{"unlink":true,"role":"bogus"}`, admin), 400)
	want(t, p.Do("GET", "/api/servers", "", session), 200)
	want(t, p.Do("PATCH", "/api/users/sam", `{"unlink":true}`, admin), 204)
	want(t, p.Do("GET", "/api/servers", "", session), 401)
	sam = p.Login(t, "sam", testPassword)
	link(sam)
	_, session = idp.visit(p, start())
	w = p.Do("DELETE", "/api/sso/link/other", "", sam)
	want(t, w, 204)
	want(t, p.Do("GET", "/api/servers", "", session), 401)
	sam = w.Result().Cookies()[0]
	want(t, p.Do("GET", "/api/servers", "", sam), 200)
	link(sam)

	// A second step is still asked for.
	setup := answer[struct{ Secret string }](t, p.Do("POST", "/api/two-step", `{"password":"`+testPassword+`"}`, sam))
	want(t, p.Do("POST", "/api/two-step/confirm", `{"code":"`+authenticator(t, setup.Secret, now)+`"}`, sam), 200)
	where, session = idp.visit(p, start())
	challenge, asked := strings.CutPrefix(where, "/#/sso/code/")
	if !asked || session != nil {
		t.Fatal(where)
	}
	code := authenticator(t, setup.Secret, now.Add(30*time.Second))
	want(t, p.Do("POST", "/api/login/code", `{"challenge":"`+challenge+`","code":"`+code+`"}`, nil), 204)

	// An admin can unlink, and turning the provider off ends it.
	want(t, p.Do("PATCH", "/api/users/sam", `{"unlink":true}`, admin), 204)
	where, session = idp.visit(p, start())
	went(where, session, "/#/sso/unlinked")
	want(t, p.Do("DELETE", "/api/sso/providers/other", "", admin), 204)
	want(t, start(), 404)

	log, err := os.ReadFile(p.Audit.Path)
	must(t, err)
	for _, secret := range []string{"very-secret-value", challenge, "the-code"} {
		if strings.Contains(string(log), secret) {
			t.Error("in the audit log:", secret)
		}
	}
	for _, line := range []string{"linked single sign-on", "signed in with single sign-on", "sam-1@example.com"} {
		if !strings.Contains(string(log), line) {
			t.Error("not in the audit log:", line)
		}
	}
	info, err := os.Stat(filepath.Join(m.DataDir, "panel", "signin.json"))
	must(t, err)
	if info.Mode().Perm() != 0o600 {
		t.Error(info.Mode())
	}
}
