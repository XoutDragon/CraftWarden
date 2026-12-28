package webapi

import (
	"sync"
	"time"

	"craftwarden/internal/apierr"
	"craftwarden/internal/auth"
)

// The audit log is a limited size, so how fast an account may add to it is too.
// Both are far more than a person does.
const (
	changesPerMinute = 300 // enough to upload a folder of files
	logPerMinute     = 300 << 10
	// An entry's size is only known once it is written, so this bounds how much
	// can be on its way past the count at once.
	changesAtOnce = 10
)

var errTooManyChanges = apierr.New(429, "too many changes at once; wait a minute")

// changeLimit counts what each account has done, a minute at a time.
type changeLimit struct {
	mu    sync.Mutex
	since time.Time
	made  map[string]int // by account
	bytes map[string]int // of the audit log, by account
	busy  map[string]int // changes under way, by account
}

// begin takes one of an account's places for changes under way; end gives it back.
func (l *changeLimit) begin(name string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.busy == nil {
		l.busy = map[string]int{}
	}
	if l.busy[name] >= changesAtOnce {
		return false
	}
	l.busy[name]++
	return true
}

func (l *changeLimit) end(name string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.busy[name]--; l.busy[name] <= 0 {
		delete(l.busy, name)
	}
}

func (l *changeLimit) take(name string, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.made == nil || now.Sub(l.since) >= time.Minute {
		// What was written over the limit counts against the minutes after.
		passed := int(min(now.Sub(l.since)/time.Minute, 1000))
		owed := map[string]int{}
		for account, bytes := range l.bytes {
			if over := bytes - passed*logPerMinute; over > 0 {
				owed[account] = over
			}
		}
		l.since, l.made, l.bytes = now, map[string]int{}, owed
	}
	l.made[name]++
	return l.made[name] <= changesPerMinute && l.bytes[name] < logPerMinute
}

func (l *changeLimit) logged(name string, bytes int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.bytes != nil {
		l.bytes[name] += bytes
	}
}

// record writes what a call did to the audit log, and counts its size.
func (a *API) record(c *Call, action, server, detail string) {
	n := a.Audit.Write(auth.AuditEntry{User: c.User.Name, Kind: c.User.Kind, Address: a.Access.ClientAddr(c.R),
		Action: action, Server: server, Detail: detail})
	a.changes.logged(c.User.Name, n)
}

// NoteRead records that someone is about to be shown something, such as a file,
// which counts like a change. On an error they are not shown it.
func (a *API) NoteRead(c *Call, action, server, detail string) error {
	if !c.User.Can(auth.PermManage) && !a.changes.take(c.User.Name, a.Auth.Now()) {
		return errTooManyChanges
	}
	a.record(c, action, server, detail)
	return nil
}
