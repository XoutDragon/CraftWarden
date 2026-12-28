package auth

import (
	"cmp"
	"maps"
	"net"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	FreeAttempts = 5
	maxDelay     = 5 * time.Minute
	forgetAfter  = time.Hour
	maxTracked   = 10_000
)

type attempts struct {
	n     int
	last  time.Time
	prior time.Time // what last was before the newest attempt
}

func (a attempts) delay() time.Duration {
	if a.n < FreeAttempts {
		return 0
	}
	// 1s, 2s, 4s, … and no shifting far enough to overflow.
	return min(time.Second<<min(a.n-FreeAttempts, 20), maxDelay)
}

// limiter slows down password guessing, per account and per address.
type limiter struct {
	now func() time.Time

	mu   sync.Mutex
	seen map[string]attempts
}

func newLimiter(now func() time.Time) *limiter {
	return &limiter{now: now, seen: map[string]attempts{}}
}

// limitKeys returns what an attempt counts against. An IPv6 user usually holds
// a whole /64, so that is treated as one address.
//
// Attempts from this computer are not held to the account's count, so that
// others guessing cannot keep the owner out. All loopback addresses are then
// one address, or the many in 127.0.0.0/8 would each get fresh guesses.
func limitKeys(name, addr string) []string {
	ip := net.ParseIP(addr)
	local := ip != nil && ip.IsLoopback()
	switch {
	case local:
		addr = "local"
	case ip != nil && ip.To4() == nil:
		addr = ip.Mask(net.CIDRMask(64, 128)).String()
	}
	keys := []string{"addr:" + addr}
	if name != "" && !local {
		keys = append(keys, "name:"+strings.ToLower(name[:min(len(name), 64)]))
	}
	return keys
}

// codeKeys is limitKeys for a code. Its count for the account is apart from the
// password's, under a key no typed name can make.
func codeKeys(name, addr string) []string {
	keys := limitKeys(name, addr)
	for i := 1; i < len(keys); i++ {
		keys[i] = "code:" + strings.TrimPrefix(keys[i], "name:")
	}
	return keys
}

// begin returns how long the caller still has to wait. When it returns zero the
// attempt is already counted as a failure, so that many attempts sent at once
// cannot all slip through before the first one is found to be wrong.
func (l *limiter) begin(keys []string) time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	var wait time.Duration
	for _, k := range keys {
		a := l.seen[k]
		if now.Sub(a.last) > forgetAfter {
			delete(l.seen, k)
			continue
		}
		wait = max(wait, a.last.Add(a.delay()).Sub(now))
	}
	if wait > 0 {
		return wait
	}
	if len(l.seen) >= maxTracked {
		l.evictLocked()
	}
	for _, k := range keys {
		l.seen[k] = attempts{l.seen[k].n + 1, now, l.seen[k].last}
	}
	return 0
}

// evictLocked makes room by dropping the tenth with the fewest failures, the
// oldest first, so a flood of new names cannot wipe the counts that matter.
func (l *limiter) evictLocked() {
	keys := slices.SortedFunc(maps.Keys(l.seen), func(x, y string) int {
		a, b := l.seen[x], l.seen[y]
		return cmp.Or(cmp.Compare(a.n, b.n), a.last.Compare(b.last))
	})
	for _, k := range keys[:len(keys)-maxTracked*9/10] {
		delete(l.seen, k)
	}
}

// refund takes back an attempt that was never checked.
func (l *limiter) refund(keys []string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, k := range keys {
		if a, ok := l.seen[k]; ok {
			a.n--
			l.seen[k] = a
		}
	}
}

// succeed clears the account's count. The address only gets this one attempt
// back, so signing in to one account does not allow more guesses at others. Its
// wait goes back to where it was too: the code that follows a right password
// must not have to wait because of the password.
func (l *limiter) succeed(keys []string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, k := range keys {
		if strings.HasPrefix(k, "name:") || strings.HasPrefix(k, "code:") {
			delete(l.seen, k)
		} else if a, ok := l.seen[k]; ok {
			a.n--
			a.last = a.prior
			l.seen[k] = a
		}
	}
}
