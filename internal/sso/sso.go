// Package sso is signing in with Microsoft, Google, Infomaniak or another
// OpenID Connect provider. It is off until an admin sets a provider up, and it
// only signs in accounts that linked themselves. Passwords keep working.
package sso

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"log"
	"maps"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"craftwarden/internal/apierr"
	"craftwarden/internal/auth"
	"craftwarden/internal/system"
	"craftwarden/internal/webapi"
)

const (
	callbackPath = "/api/sso/callback"
	flowCookie   = "craftwarden_sso"
	flowLife     = 10 * time.Minute
)

// kinds are the providers that can be set up, each once.
var kinds = []struct{ id, name, issuer string }{
	{"microsoft", "Microsoft", ""}, // by directory
	{"google", "Google", "https://accounts.google.com"},
	{"infomaniak", "Infomaniak", "https://login.infomaniak.com"},
	{"other", "Single sign-on", ""},
}

// Provider is one entry in signin.json.
type Provider struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	Issuer       string `json:"issuer"`
	ClientID     string `json:"clientId"`
	ClientSecret string `json:"clientSecret"`
}

// flow is one sign-in on its way through a provider. The browser keeps it,
// sealed, so that starting one takes no memory here.
type flow struct {
	Provider, State, Nonce, Verifier, Redirect string
	Link                                       string `json:",omitempty"` // the account linking itself
	Salt                                       []byte `json:",omitempty"`
	Expires                                    time.Time
}

// SSO holds the providers.
type SSO struct {
	path   string // data/panel/signin.json
	client *http.Client
	now    func() time.Time
	seal   cipher.AEAD
	busy   chan struct{} // bounds how many providers are asked at once

	mu        sync.Mutex
	providers []Provider
	known     map[string]discovery
	reading   map[string]*lookup
	noted     []time.Time            // of refused sign-ins written to the audit log
	failed    map[string]time.Time   // issuers that could not be read, and when
	tries     map[string][]time.Time // returns from a provider, by address
	asking    map[string]int         // those under way, by address
	used      map[string]time.Time   // states that have come back, until they expire
}

// New reads the providers from the panel's folder.
func New(dir string) *SSO {
	key := make([]byte, 32)
	rand.Read(key)
	block, err := aes.NewCipher(key)
	if err != nil {
		panic(err)
	}
	seal, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		panic(err)
	}
	s := &SSO{
		path: filepath.Join(dir, "signin.json"), now: time.Now, seal: seal,
		busy: make(chan struct{}, 16), known: map[string]discovery{}, reading: map[string]*lookup{}, failed: map[string]time.Time{},
		tries: map[string][]time.Time{}, asking: map[string]int{}, used: map[string]time.Time{},
		client: &http.Client{Timeout: 15 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
	}
	b, err := os.ReadFile(s.path)
	if err == nil {
		err = json.Unmarshal(b, &s.providers)
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		s.providers = nil
		log.Printf("single sign-on is off: %s can't be read: %v", s.path, err)
	}
	return s
}

func (s *SSO) provider(id string) (Provider, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	i := slices.IndexFunc(s.providers, func(p Provider) bool { return p.ID == id })
	if i < 0 {
		return Provider{}, false
	}
	return s.providers[i], true
}

// put saves a provider in place of the one with its id, or removes that one
// when p is nil.
func (s *SSO) put(id string, p *Provider) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := slices.DeleteFunc(slices.Clone(s.providers), func(p Provider) bool { return p.ID == id })
	if p != nil {
		next = append(next, *p)
	}
	// In the order shown, not the order set up.
	order := func(p Provider) int {
		for i, k := range kinds {
			if k.id == p.ID {
				return i
			}
		}
		return len(kinds)
	}
	slices.SortFunc(next, func(a, b Provider) int { return order(a) - order(b) })
	b, err := json.MarshalIndent(next, "", "  ")
	if err != nil {
		return err
	}
	if err := system.WriteFileAtomic(s.path, b); err != nil {
		return err
	}
	s.providers = next
	clear(s.known)
	clear(s.failed)
	return nil
}

var directoryRE = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// input is what an admin fills in. An empty secret keeps the one saved.
type input struct {
	Name      string `json:"name"`
	Issuer    string `json:"issuer"`    // for "other"
	Directory string `json:"directory"` // for "microsoft"
	ClientID  string `json:"clientId"`
	Secret    string `json:"clientSecret"`
}

// read makes a provider from what was filled in.
func (s *SSO) read(id string, in input) (Provider, error) {
	p := Provider{ID: id, ClientID: strings.TrimSpace(in.ClientID), ClientSecret: strings.TrimSpace(in.Secret)}
	for _, k := range kinds {
		if k.id == id {
			p.Name, p.Issuer = k.name, k.issuer
		}
	}
	switch id {
	case "google", "infomaniak":
	case "microsoft":
		directory := strings.ToLower(strings.TrimSpace(in.Directory))
		if !directoryRE.MatchString(directory) {
			return p, apierr.Invalid("enter the Directory (tenant) ID, such as 01234567-89ab-cdef-0123-456789abcdef")
		}
		p.Issuer = "https://login.microsoftonline.com/" + directory + "/v2.0"
	case "other":
		if name := strings.TrimSpace(in.Name); name != "" {
			p.Name = name
		}
		p.Issuer = strings.TrimSpace(in.Issuer)
		if !secureURL(p.Issuer) || strings.Contains(p.Issuer, "?") {
			return p, apierr.Invalid("the issuer address has to start with https://")
		}
	default:
		return p, apierr.New(404, "no such provider")
	}
	if p.ClientID == "" || len(p.ClientID) > 300 || len(p.ClientSecret) > 1000 || len(p.Name) > 40 || len(p.Issuer) > 300 {
		return p, apierr.Invalid("enter the client ID and secret")
	}
	if old, ok := s.provider(id); p.ClientSecret == "" && ok {
		// A saved secret is only ever sent where it was meant for.
		if old.Issuer != p.Issuer || old.ClientID != p.ClientID {
			return p, apierr.Invalid("enter the client secret again when you change these")
		}
		p.ClientSecret = old.ClientSecret
	}
	if p.ClientSecret == "" {
		return p, apierr.Invalid("enter the client ID and secret")
	}
	return p, nil
}

// trouble says why a provider won't work with the address the panel is open
// under, or nothing.
func trouble(id string, address *url.URL) string {
	host := address.Hostname()
	ip := net.ParseIP(host)
	local := host == "localhost" || ip != nil && ip.IsLoopback()
	switch id {
	case "google":
		switch {
		case local:
		case address.Scheme != "https":
			return "Google won't work with this address: it needs https."
		case ip != nil:
			return "Google won't work with this address: it needs a domain name, not an IP address."
		case !strings.Contains(host, ".") || slices.ContainsFunc([]string{".local", ".lan", ".home", ".internal", ".home.arpa", ".localdomain"},
			func(end string) bool { return strings.HasSuffix(host, end) }):
			return "Google won't work with this address: it needs a real domain name, such as panel.example.com."
		}
	case "microsoft":
		if address.Scheme != "https" && host != "localhost" {
			return "Microsoft won't work with this address: it needs https (plain http only works as http://localhost)."
		}
	default:
		if address.Scheme != "https" && !local {
			return "Use https: without it the provider may refuse this address, and others on the network can read the sign-in."
		}
	}
	return ""
}

func (s *SSO) sealFlow(f flow) string {
	b, _ := json.Marshal(f)
	return base64.RawURLEncoding.EncodeToString(s.seal.Seal(nil, nil, b, nil))
}

func (s *SSO) openFlow(text string) (flow, bool) {
	var f flow
	sealed, err := base64.RawURLEncoding.DecodeString(text)
	if err != nil {
		return f, false
	}
	b, err := s.seal.Open(nil, nil, sealed, nil)
	if err != nil || json.Unmarshal(b, &f) != nil || !s.now().Before(f.Expires) {
		return flow{}, false
	}
	return f, true
}

// noteRefused says whether to write a refused sign-in to the audit log: anyone
// with an account at a provider can cause one, and the log has a limited size.
func (s *SSO) noteRefused() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	s.noted = slices.DeleteFunc(s.noted, func(t time.Time) bool { return now.Sub(t) > time.Minute })
	if len(s.noted) >= 5 {
		return false
	}
	s.noted = append(s.noted, now)
	return true
}

// Returns from a provider cost a request to it and a line in the log, and
// anyone can make them up, so each address gets only so many.
const (
	triesPerMinute = 10
	atOnce         = 2 // of one address
)

// take counts one return against its address, and says whether it may go on.
// done is then called when it has been answered. A state comes back only once.
func (s *SSO) take(addr, state string) (done func(), ok bool) {
	if ip := net.ParseIP(addr); ip != nil && ip.To4() == nil {
		addr = ip.Mask(net.CIDRMask(64, 128)).String() // one user holds them all
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	maps.DeleteFunc(s.used, func(_ string, until time.Time) bool { return !now.Before(until) })
	old := func(t time.Time) bool { return now.Sub(t) >= time.Minute }
	maps.DeleteFunc(s.tries, func(_ string, t []time.Time) bool { return old(t[len(t)-1]) })
	recent := slices.DeleteFunc(s.tries[addr], old)
	if len(recent) > 0 {
		s.tries[addr] = recent // DeleteFunc changed what was stored
	} else {
		delete(s.tries, addr)
	}
	if _, again := s.used[state]; again || len(recent) >= triesPerMinute || s.asking[addr] >= atOnce {
		return nil, false
	}
	select {
	case s.busy <- struct{}{}:
	default:
		return nil, false
	}
	s.tries[addr], s.used[state] = append(recent, now), now.Add(flowLife)
	s.asking[addr]++
	return func() {
		<-s.busy
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.asking[addr]--; s.asking[addr] == 0 {
			delete(s.asking, addr)
		}
	}, true
}

func random() string {
	b := make([]byte, 32)
	rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

// Routes adds setting providers up, linking and signing in.
func Routes(a *webapi.API, s *SSO) {
	s.now = func() time.Time { return a.Auth.Now() }
	address := func(r *http.Request) *url.URL {
		scheme := "http"
		if a.Access.Secure(r) {
			scheme = "https"
		}
		return &url.URL{Scheme: scheme, Host: r.Host}
	}
	cookie := func(c *webapi.Call, value string, age int) {
		http.SetCookie(c.W, &http.Cookie{
			Name: flowCookie, Value: value, Path: callbackPath, MaxAge: age,
			// Lax: the browser comes back from the provider's site.
			HttpOnly: true, SameSite: http.SameSiteLaxMode, Secure: a.Access.Secure(c.R),
		})
	}
	// start sends the browser to a provider, with what it needs to come back.
	start := func(c *webapi.Call, p Provider, f flow) (any, error) {
		d, err := s.discover(c.R.Context(), p.Issuer)
		if err != nil {
			log.Printf("single sign-on: %v", err)
			return nil, apierr.New(502, p.Name+" can't be reached; CraftWarden's log says why")
		}
		to, err := url.Parse(d.Auth)
		if err != nil {
			return nil, err
		}
		f.Provider, f.State, f.Nonce, f.Verifier = p.ID, random(), random(), random()
		f.Redirect, f.Expires = address(c.R).String()+callbackPath, s.now().Add(flowLife)
		sum := sha256.Sum256([]byte(f.Verifier))
		q := to.Query()
		for key, value := range map[string]string{
			"response_type": "code", "client_id": p.ClientID, "redirect_uri": f.Redirect, "scope": "openid email profile",
			"state": f.State, "nonce": f.Nonce, "code_challenge_method": "S256",
			"code_challenge": base64.RawURLEncoding.EncodeToString(sum[:]), "prompt": "select_account",
		} {
			q.Set(key, value)
		}
		to.RawQuery = q.Encode()
		cookie(c, s.sealFlow(f), int(flowLife/time.Second))
		return map[string]string{"url": to.String()}, nil
	}

	// What the sign-in page offers.
	a.Handle("GET /api/sso", auth.PermPublic, func(*webapi.Call) (any, error) {
		type offer struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		out := []offer{}
		for _, p := range s.providers {
			out = append(out, offer{p.ID, p.Name})
		}
		return out, nil
	})

	a.Handle("GET /api/sso/settings", auth.PermManage, func(c *webapi.Call) (any, error) {
		type setting struct {
			ID        string `json:"id"`
			Title     string `json:"title"`
			Name      string `json:"name"`
			Issuer    string `json:"issuer"`
			Directory string `json:"directory"`
			ClientID  string `json:"clientId"`
			On        bool   `json:"on"` // the secret is saved, and never sent back
			Trouble   string `json:"trouble"`
		}
		at := address(c.R)
		out := struct {
			Redirect  string    `json:"redirect"`
			Providers []setting `json:"providers"`
		}{Redirect: at.String() + callbackPath}
		for _, k := range kinds {
			v := setting{ID: k.id, Title: k.name, Trouble: trouble(k.id, at)}
			if k.id == "other" {
				v.Title = "Another OpenID Connect provider"
			}
			if p, ok := s.provider(k.id); ok {
				v.Name, v.Issuer, v.ClientID, v.On = p.Name, p.Issuer, p.ClientID, true
				if k.id == "microsoft" {
					v.Directory = strings.TrimSuffix(strings.TrimPrefix(p.Issuer, "https://login.microsoftonline.com/"), "/v2.0")
				}
			}
			out.Providers = append(out.Providers, v)
		}
		return out, nil
	})

	a.Handle("PUT /api/sso/providers/{id}", auth.PermManage, func(c *webapi.Call) (any, error) {
		var in input
		if err := webapi.ReadJSON(c.R, &in); err != nil {
			return nil, err
		}
		p, err := s.read(c.R.PathValue("id"), in)
		if err != nil {
			return nil, err
		}
		c.Detail = p.Name + ", " + p.Issuer
		s.mu.Lock()
		delete(s.failed, p.Issuer)
		s.mu.Unlock()
		// Better to hear now that the address is wrong than at the next sign-in.
		if _, err := s.discover(c.R.Context(), p.Issuer); err != nil {
			return nil, apierr.Invalid("the provider could not be reached: " + err.Error())
		}
		return nil, s.put(p.ID, &p)
	})

	a.Handle("DELETE /api/sso/providers/{id}", auth.PermManage, func(c *webapi.Call) (any, error) {
		p, ok := s.provider(c.R.PathValue("id"))
		if !ok {
			return nil, apierr.New(404, "that provider is not set up")
		}
		c.Detail = p.Name
		return nil, s.put(p.ID, nil)
	})

	a.Handle("POST /api/sso/start/{id}", auth.PermPublic, func(c *webapi.Call) (any, error) {
		c.Unchanged = true // nobody is signed in yet
		p, ok := s.provider(c.R.PathValue("id"))
		if !ok {
			return nil, apierr.New(404, "that provider is not set up")
		}
		return start(c, p, flow{})
	})

	a.Handle("POST /api/sso/link/{id}", auth.PermView, func(c *webapi.Call) (any, error) {
		var in struct {
			Password string `json:"password"`
		}
		if err := webapi.ReadJSON(c.R, &in); err != nil {
			return nil, err
		}
		p, ok := s.provider(c.R.PathValue("id"))
		if !ok {
			return nil, apierr.New(404, "that provider is not set up")
		}
		salt, err := a.Auth.BeforeLink(c.User.Name, in.Password, a.Access.ClientAddr(c.R))
		if err != nil {
			return nil, err
		}
		c.Unchanged = true // logged once it is linked
		return start(c, p, flow{Link: c.User.Name, Salt: salt})
	})

	a.Handle("DELETE /api/sso/link/{id}", auth.PermView, func(c *webapi.Call) (any, error) {
		c.Detail = c.R.PathValue("id")
		token, err := a.Auth.UnlinkOwn(c.User.Name, c.R.PathValue("id"))
		if err != nil {
			return nil, err
		}
		if token == "" {
			c.Unchanged = true // there was no such link
			return nil, nil
		}
		a.SetCookie(c, token)
		return nil, nil
	})

	// The provider sends the browser here. It answers with a page to go to,
	// never with words from the request.
	a.Route("GET "+callbackPath, auth.PermPublic, func(c *webapi.Call) {
		a.WriteBy(c.W)
		to := func(where string) { http.Redirect(c.W, c.R, "/#/sso/"+where, http.StatusSeeOther) }
		if c.R.Method != http.MethodGet {
			c.W.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		kept, err := c.R.Cookie(flowCookie)
		if err != nil {
			to("expired")
			return
		}
		f, ok := s.openFlow(kept.Value)
		q := c.R.URL.Query()
		if !ok || subtle.ConstantTimeCompare([]byte(q.Get("state")), []byte(f.State)) != 1 {
			to("expired")
			return
		}
		cookie(c, "", -1)
		p, ok := s.provider(f.Provider)
		if !ok || q.Get("code") == "" {
			to("failed")
			return
		}
		done, ok := s.take(a.Access.ClientAddr(c.R), f.State)
		if !ok {
			to("failed")
			return
		}
		defer done()
		who, err := s.exchange(c.R.Context(), p, q.Get("code"), f)
		a.WriteBy(c.W)
		if err != nil {
			log.Printf("single sign-on: %v", err)
			to("failed")
			return
		}
		as := who.Email
		for _, other := range []string{who.Username, who.Name, who.Subject} {
			if as == "" {
				as = other
			}
		}
		as = as[:min(len(as), 200)]
		addr := a.Access.ClientAddr(c.R)
		if f.Link != "" {
			err := a.Auth.AddLink(f.Link, f.Salt, auth.Link{Provider: p.ID, Issuer: p.Issuer, Subject: who.Subject, As: as})
			if err != nil {
				log.Printf("single sign-on: linking %s: %v", f.Link, err)
				to("taken")
				return
			}
			a.Audit.Write(auth.AuditEntry{User: f.Link, Kind: "user", Address: addr, Action: "linked single sign-on", Detail: p.Name + ", " + as})
			to("linked")
			return
		}
		signin, err := a.Auth.LoginLinked(p.ID, p.Issuer, who.Subject)
		if errors.Is(err, auth.ErrNotLinked) {
			if s.noteRefused() {
				a.Audit.Write(auth.AuditEntry{Kind: "user", Address: addr, Action: "failed sign-in", Detail: p.Name + ", " + as})
			}
			to("unlinked")
			return
		}
		if err == nil && signin.Challenge != "" {
			if signin.Note {
				a.Audit.Write(auth.AuditEntry{User: signin.User.Name, Kind: "user", Address: addr, Action: "single sign-on accepted, code asked for", Detail: p.Name})
			}
			to("code/" + signin.Challenge)
			return
		}
		if err == nil {
			err = a.SignedIn(c, signin)
		}
		if err != nil {
			log.Printf("single sign-on: %v", err)
			to("failed")
			return
		}
		a.Audit.Write(auth.AuditEntry{User: signin.User.Name, Kind: "user", Address: addr, Action: "signed in with single sign-on", Detail: p.Name})
		http.Redirect(c.W, c.R, "/", http.StatusSeeOther)
	})
}
