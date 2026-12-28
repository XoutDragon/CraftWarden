package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"craftwarden/internal/auth"
	"craftwarden/internal/paneltest"
)

type auditPage struct {
	Entries []auth.AuditEntry
	More    bool
}

func TestAuditLogPage(t *testing.T) {
	m, _ := testServer(t)
	p := testPanel(t, m, auth.Access{})
	admin, operator, _ := signedIn(t, p.Panel)
	read := func(query string) auditPage {
		t.Helper()
		w := p.Do("GET", "/api/audit"+query, "", admin)
		want(t, w, 200)
		var out auditPage
		must(t, json.Unmarshal(w.Body.Bytes(), &out))
		return out
	}

	// Only admins, and whom they allow. A custom role never gives it.
	want(t, p.Do("GET", "/api/audit", "", operator), 403)
	helper := account(t, p, admin, "helper", "none")
	roleFor(t, p, admin, "All", "helper", "", map[string][]string{"abc": {"power", "console", "logs", "files", "settings"}})
	want(t, p.Do("GET", "/api/audit", "", helper), 403)
	want(t, p.Do("PATCH", "/api/users/helper", `{"audit":true}`, operator), 403)
	want(t, p.Do("PATCH", "/api/users/helper", `{"audit":true}`, admin), 204)
	want(t, p.Do("GET", "/api/audit", "", helper), 200) // still signed in
	// Changing their own password doesn't take it away.
	w := p.Do("POST", "/api/password", `{"current":"`+testPassword+`","new":"another long password"}`, helper)
	want(t, w, 204)
	helper = w.Result().Cookies()[0]
	want(t, p.Do("GET", "/api/audit", "", helper), 200)
	want(t, p.Do("PATCH", "/api/users/helper", `{"audit":false}`, admin), 204)
	want(t, p.Do("GET", "/api/audit", "", helper), 403)

	// Newest first, and found by account, server and words.
	m.Note("abc", "scheduled command", "say backup soon")
	got := read("?user=craftwarden&server=abc&q=BACKUP")
	if len(got.Entries) != 1 || got.Entries[0].Kind != "automatic" {
		t.Fatalf("%+v", got.Entries)
	}
	if all := read(""); all.Entries[0].Action != "scheduled command" {
		t.Errorf("newest: %+v", all.Entries[0])
	}

	// No passwords, neither new nor written before they were hidden.
	m.Note("abc", "POST /api/servers/{id}/command", "authme register steve hunter2 hunter2")
	m.Note("abc", "PUT /api/servers/{id}/jvm-args", "-Dapi.token=hunter2 -Xmx1G")
	f, err := os.OpenFile(p.Audit.Path, os.O_APPEND|os.O_WRONLY, 0)
	must(t, err)
	_, err = f.WriteString(`{"time":"2026-01-01T00:00:00Z","user":"a","action":"POST /api/servers/{id}/command","detail":"login hunter2"}` + "\n" + `{"cut`)
	must(t, err)
	must(t, f.Close())
	body := p.Do("GET", "/api/audit", "", admin).Body.String()
	file, err := os.ReadFile(p.Audit.Path)
	must(t, err)
	if strings.Contains(body, "hunter2") || strings.Count(string(file), "hunter2") != 1 {
		t.Error("a password got through:", body)
	}
	if !strings.Contains(body, "-Xmx1G") {
		t.Error("too much hidden:", body)
	}

	// It stays a limited size: a full file moves along, and the last is dropped.
	full := make([]byte, 5<<20)
	for range 7 {
		must(t, os.WriteFile(p.Audit.Path, full, 0o600))
		m.Note("", "filler", "")
	}
	for _, n := range []string{".1", ".2", ".3", ".4"} {
		if _, err := os.Stat(p.Audit.Path + n); err != nil {
			t.Error(err)
		}
	}
	if _, err := os.Stat(p.Audit.Path + ".5"); err == nil {
		t.Error("too many files are kept")
	}

	long := strings.Repeat("x", 9500)
	for range 250 {
		m.Note("", "filler", long)
	}
	page := read("?q=xxx")
	if len(page.Entries) != 100 || !page.More || len(page.Entries[0].Detail) > 9100 {
		t.Fatal(len(page.Entries), page.More)
	}
	older := read("?q=xxx&before=" + page.Entries[99].Time.Format("2006-01-02T15:04:05.999999999Z"))
	if len(older.Entries) != 100 || !older.Entries[0].Time.Before(page.Entries[99].Time) {
		t.Error("the next page does not follow")
	}
}

// Whoever may send commands can't keep any part of one out of the log.
func TestAuditLogKeepsWholeCommands(t *testing.T) {
	m, s := testServer(t)
	p := testPanel(t, m, auth.Access{})
	admin, operator, _ := signedIn(t, p.Panel)
	paneltest.Running(t, s)
	long := strings.Repeat("a", 1100)
	for _, command := range []string{
		strings.Repeat(" ", 20000) + "op Evil1",
		"execute unless entity @a[name=" + long + "] run op Evil2",
		"execute unless entity login run op Evil3",
		`say password=" run op Evil4 "`,
		"say token: run op Evil5",
		"/authme:login hunter2",
	} {
		body, err := json.Marshal(map[string]string{"command": command})
		must(t, err)
		want(t, p.Do("POST", "/api/servers/abc/command", string(body), operator), 204)
	}
	log := p.Do("GET", "/api/audit", "", admin).Body.String()
	for _, kept := range []string{"op Evil1", "op Evil2", "op Evil3", "op Evil4", "op Evil5", "authme:login ***"} {
		if !strings.Contains(log, kept) {
			t.Error("not in the log:", kept)
		}
	}
	if strings.Contains(log, "hunter2") {
		t.Error("a password got through")
	}
}

// Nobody but an admin can push old entries out by making many changes.
func TestAuditLogCantBeFlooded(t *testing.T) {
	m, _ := testServer(t)
	p := testPanel(t, m, auth.Access{})
	admin, _, _ := signedIn(t, p.Panel)
	lead := account(t, p, admin, "lead", "none")
	account(t, p, admin, "helper", "none")
	role := roleFor(t, p, admin, "Mine", "helper", "lead", map[string][]string{"abc": {"power"}})
	now := time.Now()
	p.Auth.Now = func() time.Time { return now }
	size := func() int64 {
		info, err := os.Stat(p.Audit.Path)
		must(t, err)
		return info.Size()
	}

	// What changes nothing isn't logged, and too many at once are refused.
	// Signing in was the first of the minute's.
	path, before := "/api/roles/"+role+"/members/helper", size()
	for range 299 {
		want(t, p.Do("PUT", path, "", lead), 204)
	}
	if size() != before {
		t.Error("changes that did nothing were logged")
	}
	want(t, p.Do("PUT", path, "", lead), 429)
	want(t, p.Do("DELETE", path, "", lead), 429)
	want(t, p.Do("PUT", path, "", admin), 204)
	now = now.Add(time.Minute)
	want(t, p.Do("DELETE", path, "", lead), 204)

	// Entries are still found two files back.
	m.Note("", "the first entry", "")
	full := make([]byte, 5<<20)
	for range 2 {
		f, err := os.OpenFile(p.Audit.Path, os.O_APPEND|os.O_WRONLY, 0)
		must(t, err)
		_, err = f.Write(append([]byte("\n"), full...))
		must(t, err)
		must(t, f.Close())
		m.Note("", "filler", "")
	}
	if got := p.Do("GET", "/api/audit?q=the+first", "", admin).Body.String(); !strings.Contains(got, "the first entry") {
		t.Error("lost after two files:", got)
	}
}

// Reads that are logged count like changes, and so does the room entries take.
func TestAuditLogLimitsReadsAndSize(t *testing.T) {
	m, s := testServer(t)
	p := testPanel(t, m, auth.Access{})
	admin, _, _ := signedIn(t, p.Panel)
	paneltest.Running(t, s)
	write(t, s, "notes.txt", "hello")
	helper := account(t, p, admin, "helper", "none")
	roleFor(t, p, admin, "Files", "helper", "", map[string][]string{"abc": {"files", "console"}})
	now := time.Now()
	p.Auth.Now = func() time.Time { return now }

	for _, path := range []string{"/api/servers/abc/files/text?path=notes.txt", "/api/servers/abc/files/download?path=notes.txt"} {
		now = now.Add(time.Minute)
		for range 300 {
			want(t, p.Do("GET", path, "", helper), 200)
		}
		want(t, p.Do("GET", path, "", helper), 429)
		want(t, p.Do("GET", path, "", admin), 200)
	}

	now = now.Add(time.Minute)
	before, err := os.Stat(p.Audit.Path)
	must(t, err)
	command := `{"command":"say ` + strings.Repeat("<", 8000) + `"}`
	refused := 0
	for range 100 {
		if p.Do("POST", "/api/servers/abc/command", command, helper).Code == 429 {
			refused++
		}
	}
	after, err := os.Stat(p.Audit.Path)
	must(t, err)
	if took := after.Size() - before.Size(); refused == 0 || took > 320<<10 {
		t.Errorf("%d refused; %d bytes in a minute", refused, took)
	}
}

// held is a request body whose last byte waits to be let go.
type held struct {
	all     string
	at      int
	release <-chan struct{}
}

func (h *held) Read(b []byte) (int, error) {
	if h.at == len(h.all) {
		return 0, io.EOF
	}
	end := len(h.all) - 1
	if h.at == end {
		<-h.release
		end++
	}
	n := copy(b, h.all[h.at:end])
	h.at += n
	return n, nil
}

// Many changes started together can't all get past the size limit.
func TestAuditLogLimitHoldsForSlowRequests(t *testing.T) {
	m, s := testServer(t)
	p := testPanel(t, m, auth.Access{})
	admin, _, _ := signedIn(t, p.Panel)
	paneltest.Running(t, s)
	helper := account(t, p, admin, "helper", "none")
	roleFor(t, p, admin, "Console", "helper", "", map[string][]string{"abc": {"console"}})
	now := time.Now()
	p.Auth.Now = func() time.Time { return now }
	srv := httptest.NewServer(p)
	defer srv.Close()

	before, err := os.Stat(p.Audit.Path)
	must(t, err)
	body := `{"command":"say ` + strings.Repeat(`\u0001`, 8000) + `"}`
	release, codes := make(chan struct{}), make(chan int)
	const sent = 60
	for range sent {
		r, err := http.NewRequest("POST", srv.URL+"/api/servers/abc/command", &held{all: body, release: release})
		must(t, err)
		r.ContentLength = int64(len(body))
		r.AddCookie(helper)
		go func() {
			res, err := srv.Client().Do(r)
			if err != nil {
				codes <- 0
				return
			}
			res.Body.Close()
			codes <- res.StatusCode
		}()
	}
	time.Sleep(time.Second)
	close(release)
	passed := 0
	for range sent {
		if <-codes == 204 {
			passed++
		}
	}
	after, err := os.Stat(p.Audit.Path)
	must(t, err)
	if took := after.Size() - before.Size(); passed == 0 || passed > 10 || took > 600<<10 {
		t.Errorf("%d got through, writing %d bytes", passed, took)
	}
	// What went over is paid for in the minute after: about 165 KB of it here,
	// which leaves room for three such commands and not the usual seven.
	now = now.Add(time.Minute)
	n := 0
	for range 20 {
		if p.Do("POST", "/api/servers/abc/command", body, helper).Code == 204 {
			n++
		}
	}
	if n == 0 || n > 3 {
		t.Error("in the minute after going over:", n)
	}
}
