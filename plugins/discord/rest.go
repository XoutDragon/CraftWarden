package main

// Discord's HTTP API: only the few calls the bridge makes.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"sync"
	"time"
)

// Where Discord is. Only a test build changes these, with -ldflags -X.
var (
	apiBase     = "https://discord.com/api/v10"
	gatewayBase = "wss://gateway.discord.gg"
)

const userAgent = "DiscordBot (craftwarden, 1.0)"

var errBadToken = errors.New("Discord rejected the bot token")

type apiError struct {
	status, code int
	message      string
}

func (e *apiError) Error() string {
	return fmt.Sprintf("Discord answered %d: %s", e.status, e.message)
}

// rest calls Discord as one bot and keeps to its rate limits.
type rest struct {
	token  string
	client *http.Client

	mu     sync.Mutex
	until  map[string]time.Time // route → not before
	global time.Time
	bad    bool // the token was rejected: ask no more
}

func newRest(token string) *rest {
	return &rest{token: token, until: map[string]time.Time{}, client: &http.Client{
		Timeout: 15 * time.Second,
		// Nothing Discord's API does needs a redirect, and one must not be
		// able to take the token elsewhere.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

func wait(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}

// do makes one call. route groups the calls that share a rate limit. auth is
// false for the calls an interaction's own token allows.
func (r *rest) do(ctx context.Context, method, route, path string, auth bool, body, out any) error {
	var sent []byte
	if body != nil {
		var err error
		if sent, err = json.Marshal(body); err != nil {
			return err
		}
	}
	for try := 0; ; try++ {
		r.mu.Lock()
		bad, at := r.bad, r.until[route]
		if r.global.After(at) {
			at = r.global
		}
		r.mu.Unlock()
		if bad && auth {
			return errBadToken
		}
		// A long wait is for the caller to give up on, not to sit through.
		if time.Until(at) > time.Minute {
			return errors.New("Discord asked CraftWarden to slow down; try again later")
		}
		if err := wait(ctx, time.Until(at)); err != nil {
			return err
		}
		req, err := http.NewRequestWithContext(ctx, method, apiBase+path, bytes.NewReader(sent))
		if err != nil {
			return errors.New("the request could not be made")
		}
		req.Header.Set("User-Agent", userAgent)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		if auth {
			req.Header.Set("Authorization", "Bot "+r.token)
		}
		res, err := r.client.Do(req)
		if err != nil {
			// The address in the error can hold an interaction's token.
			if ue, ok := errors.AsType[*url.Error](err); ok {
				err = ue.Err
			}
			return fmt.Errorf("Discord could not be reached: %w", err)
		}
		data, err := io.ReadAll(io.LimitReader(res.Body, 8<<20))
		res.Body.Close()
		if err != nil {
			return errors.New("Discord's answer was cut off")
		}
		if res.Header.Get("X-RateLimit-Remaining") == "0" {
			if after, err := strconv.ParseFloat(res.Header.Get("X-RateLimit-Reset-After"), 64); err == nil {
				r.hold(route, after, false)
			}
		}
		switch {
		case res.StatusCode == http.StatusTooManyRequests:
			var limit struct {
				RetryAfter float64 `json:"retry_after"`
				Global     bool    `json:"global"`
			}
			if json.Unmarshal(data, &limit) != nil || limit.RetryAfter <= 0 {
				limit.RetryAfter, _ = strconv.ParseFloat(res.Header.Get("Retry-After"), 64)
			}
			r.hold(route, max(limit.RetryAfter, 1), limit.Global)
			if try < 3 {
				continue
			}
		case res.StatusCode == http.StatusUnauthorized && auth:
			r.mu.Lock()
			r.bad = true
			r.mu.Unlock()
			return errBadToken
		case res.StatusCode >= 200 && res.StatusCode < 300:
			if out == nil {
				return nil
			}
			return json.Unmarshal(data, out)
		}
		var e struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		}
		_ = json.Unmarshal(data, &e)
		return &apiError{res.StatusCode, e.Code, e.Message}
	}
}

func (r *rest) hold(route string, seconds float64, global bool) {
	at := time.Now().Add(time.Duration(min(seconds, 3600) * float64(time.Second)))
	r.mu.Lock()
	defer r.mu.Unlock()
	if global {
		r.global = at
	} else {
		r.until[route] = at
	}
}
