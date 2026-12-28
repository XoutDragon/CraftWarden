package sso

// The part of OpenID Connect the panel needs: the authorization code flow with
// PKCE. The ID token comes straight from the provider over HTTPS, so its
// signature need not be checked: see OpenID Connect Core 1.0, 3.1.3.7, item 6.

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
)

// discovery is what a provider says about itself.
type discovery struct {
	Issuer   string `json:"issuer"`
	Auth     string `json:"authorization_endpoint"`
	Token    string `json:"token_endpoint"`
	fetched  time.Time
	provider string
}

// claims is what the ID token says about who signed in.
type claims struct {
	Issuer   string          `json:"iss"`
	Subject  string          `json:"sub"`
	Audience json.RawMessage `json:"aud"`
	Party    string          `json:"azp"`
	Expires  float64         `json:"exp"`
	Nonce    string          `json:"nonce"`
	Email    string          `json:"email"`
	Username string          `json:"preferred_username"`
	Name     string          `json:"name"`
}

// secureURL accepts HTTPS, and plain HTTP to this computer only.
func secureURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil || u.Fragment != "" {
		return false
	}
	ip := net.ParseIP(u.Hostname())
	return u.Scheme == "https" || u.Scheme == "http" && (u.Hostname() == "localhost" || ip != nil && ip.IsLoopback())
}

func (s *SSO) fetch(req *http.Request, out any) (int, error) {
	res, err := s.client.Do(req)
	if err != nil {
		return 0, err
	}
	defer res.Body.Close()
	body, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if err != nil {
		return res.StatusCode, err
	}
	if err := json.Unmarshal(body, out); err != nil {
		return res.StatusCode, fmt.Errorf("%s answered %s, not with JSON", req.URL.Host, res.Status)
	}
	return res.StatusCode, nil
}

// lookup is one reading of a provider's addresses that is under way.
type lookup struct {
	done chan struct{}
	d    discovery
	err  error
}

// discover reads a provider's addresses, and keeps them for an hour. Those who
// ask at the same time share one reading, which goes on when one of them leaves:
// a visitor who drops the connection must not look like the provider being down.
// A failure is remembered for half a minute.
func (s *SSO) discover(ctx context.Context, issuer string) (discovery, error) {
	s.mu.Lock()
	if d, ok := s.known[issuer]; ok && s.now().Sub(d.fetched) < time.Hour {
		s.mu.Unlock()
		return d, nil
	}
	if since, ok := s.failed[issuer]; ok && s.now().Sub(since) < 30*time.Second {
		s.mu.Unlock()
		return discovery{}, errors.New("it could not be reached a moment ago; try again shortly")
	}
	l := s.reading[issuer]
	if l == nil {
		l = &lookup{done: make(chan struct{})}
		s.reading[issuer] = l
		// The client's own timeout ends it.
		go func(ctx context.Context) {
			l.d, l.err = s.settingsOf(ctx, issuer)
			s.mu.Lock()
			defer s.mu.Unlock()
			delete(s.reading, issuer)
			if l.err != nil {
				s.failed[issuer] = s.now()
			} else {
				s.known[issuer] = l.d
			}
			close(l.done)
		}(context.WithoutCancel(ctx))
	}
	s.mu.Unlock()
	select {
	case <-l.done:
		return l.d, l.err
	case <-ctx.Done():
		return discovery{}, ctx.Err()
	}
}

func (s *SSO) settingsOf(ctx context.Context, issuer string) (discovery, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimSuffix(issuer, "/")+"/.well-known/openid-configuration", nil)
	if err != nil {
		return discovery{}, err
	}
	var d discovery
	status, err := s.fetch(req, &d)
	switch {
	case err != nil:
		return d, err
	case status != http.StatusOK:
		return d, fmt.Errorf("%s has no OpenID Connect settings there", req.URL.Host)
	case d.Issuer != issuer:
		return d, fmt.Errorf("%s calls itself %q", req.URL.Host, d.Issuer)
	case !secureURL(d.Auth) || !secureURL(d.Token):
		return d, errors.New("the provider's addresses are not HTTPS")
	}
	d.fetched = s.now()
	return d, nil
}

// exchange turns the code the browser brought back into who signed in.
func (s *SSO) exchange(ctx context.Context, p Provider, code string, f flow) (claims, error) {
	var who claims
	d, err := s.discover(ctx, p.Issuer)
	if err != nil {
		return who, err
	}
	form := url.Values{
		"grant_type": {"authorization_code"}, "code": {code}, "redirect_uri": {f.Redirect},
		"client_id": {p.ClientID}, "client_secret": {p.ClientSecret}, "code_verifier": {f.Verifier},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, d.Token, strings.NewReader(form.Encode()))
	if err != nil {
		return who, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	var answer struct {
		IDToken string `json:"id_token"`
		Error   string `json:"error"`
		Why     string `json:"error_description"`
	}
	status, err := s.fetch(req, &answer)
	if err != nil {
		return who, err
	}
	if status != http.StatusOK || answer.IDToken == "" {
		return who, fmt.Errorf("%s refused the sign-in: %.100q %.300q", p.Name, answer.Error, answer.Why)
	}
	parts := strings.Split(answer.IDToken, ".")
	if len(parts) != 3 {
		return who, errors.New("the ID token is not one")
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return who, err
	}
	if err := json.Unmarshal(payload, &who); err != nil {
		return who, err
	}
	var audience []string
	if json.Unmarshal(who.Audience, &audience) != nil {
		var one string
		_ = json.Unmarshal(who.Audience, &one)
		audience = []string{one}
	}
	switch {
	case who.Issuer != p.Issuer:
		return who, errors.New("the ID token is from someone else")
	case !slices.Contains(audience, p.ClientID) || len(audience) > 1 && who.Party == "" || who.Party != "" && who.Party != p.ClientID:
		return who, errors.New("the ID token is for another application")
	case int64(who.Expires) <= s.now().Unix():
		return who, errors.New("the ID token has run out; check this computer's clock")
	case who.Nonce != f.Nonce:
		return who, errors.New("the ID token is for another sign-in")
	case who.Subject == "" || len(who.Subject) > 255:
		return who, errors.New("the ID token names nobody")
	}
	return who, nil
}
