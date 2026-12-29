package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"craftwarden/internal/auth"
	"craftwarden/internal/paneltest"
	"craftwarden/internal/server"
	"craftwarden/internal/system"
	"craftwarden/internal/webapi"
)

type panel struct {
	paneltest.Panel
	m *app
}

func testPanel(t *testing.T, m *app, how auth.Access) panel {
	t.Helper()
	return panel{paneltest.Panel{API: newHandler(m, testAuth(t, m.DataDir), how, fstest.MapFS{})}, m}
}

func TestEveryRouteNeedsASession(t *testing.T) {
	m, _ := testServer(t)
	p := testPanel(t, m, auth.Access{})
	p.MustSetup(t)
	open := map[string]bool{"GET /api/session": true, "POST /api/setup": true, "POST /api/login": true, "POST /api/login/code": true,
		"GET /api/sso": true, "POST /api/sso/start/{id}": true, "GET /api/sso/callback": true,
		// The pack link: a 16 byte code takes the place of signing in.
		"GET /api/join/{code}": true, "GET /api/join/{code}/pack.mrpack": true,
		// What the sign-in page looks like.
		"GET /api/branding": true, "GET /api/branding/logo": true, "GET /api/branding/background": true}
	if len(p.Routes) < 20 {
		t.Fatalf("only %d routes", len(p.Routes))
	}
	forged := &http.Cookie{Name: webapi.SessionCookie, Value: "made-up"}
	for pattern, need := range p.Routes {
		method, path, _ := strings.Cut(pattern, " ")
		path = strings.NewReplacer("{id}", "abc", "{name}", "admin", "{backup}", "x", "{file}", "x.jar", "{token}", "x", "{plugin}", "x", "{action}", "x", "{destination}", "x", "{plan}", "x").Replace(path)
		if open[pattern] != (need == auth.PermPublic) {
			t.Errorf("%s needs %q", pattern, need)
		}
		if open[pattern] {
			continue
		}
		for _, cookie := range []*http.Cookie{nil, forged} {
			if w := p.Do(method, path, `{}`, cookie); w.Code != 401 {
				t.Errorf("%s without a session got %d", pattern, w.Code)
			}
		}
	}
}

func TestRoles(t *testing.T) {
	m, _ := testServer(t)
	p := testPanel(t, m, auth.Access{})
	admin, operator, viewer := signedIn(t, p.Panel)

	// Exactly what each route asks for, so a change is noticed.
	needs := map[string]auth.Permission{
		"GET /api/session": auth.PermPublic, "POST /api/setup": auth.PermPublic, "POST /api/login": auth.PermPublic,
		"GET /api/join/{code}": auth.PermPublic, "GET /api/join/{code}/pack.mrpack": auth.PermPublic,
		"GET /api/branding": auth.PermPublic, "PATCH /api/branding": auth.PermManage,
		"GET /api/branding/logo": auth.PermPublic, "PUT /api/branding/logo": auth.PermManage, "DELETE /api/branding/logo": auth.PermManage,
		"GET /api/branding/background": auth.PermPublic, "PUT /api/branding/background": auth.PermManage, "DELETE /api/branding/background": auth.PermManage,
		"GET /api/servers/{id}/pack-link": auth.PermManage, "PUT /api/servers/{id}/pack-link": auth.PermManage,
		"POST /api/servers/{id}/pack-link/reset": auth.PermManage,
		"GET /api/launchers":                     auth.PermManage, "PUT /api/launchers": auth.PermManage, "DELETE /api/launchers": auth.PermManage,
		"POST /api/logout": auth.PermView, "POST /api/password": auth.PermView, "POST /api/login/code": auth.PermPublic,
		"POST /api/two-step": auth.PermView, "POST /api/two-step/confirm": auth.PermView, "DELETE /api/two-step": auth.PermView, "GET /api/audit": auth.PermAudit,
		"GET /api/users": auth.PermManage, "POST /api/users": auth.PermManage,
		"PATCH /api/users/{name}": auth.PermManage, "DELETE /api/users/{name}": auth.PermManage,
		"GET /api/events": auth.PermView, "GET /api/system": auth.PermView, "GET /api/versions": auth.PermView, "GET /api/geyser/versions": auth.PermManage,
		"GET /api/servers/{id}/players": auth.PermPlayers, "GET /api/servers/{id}/logs": auth.PermLogs,
		"GET /api/servers/{id}/logs/text": auth.PermLogs, "GET /api/servers/{id}/completions": auth.PermCommand,
		"GET /api/servers/{id}/optimize": auth.PermView,
		"GET /api/kinds":                 auth.PermView,
		"GET /api/servers":               auth.PermView, "POST /api/servers": auth.PermManage,
		"PATCH /api/servers/{id}": auth.PermConfig, "DELETE /api/servers/{id}": auth.PermManage,
		"GET /api/servers/{id}/icon": auth.PermView, "PUT /api/servers/{id}/icon": auth.PermConfig, "DELETE /api/servers/{id}/icon": auth.PermConfig,
		"GET /api/networks/{id}/icon": auth.PermView, "PUT /api/networks/{id}/icon": auth.PermManage, "DELETE /api/networks/{id}/icon": auth.PermManage,
		"GET /api/servers/{id}/properties": auth.PermConfig, "PATCH /api/servers/{id}/properties": auth.PermConfig,
		"GET /api/servers/{id}/jvm-args": auth.PermManage, "PUT /api/servers/{id}/jvm-args": auth.PermManage,
		"POST /api/servers/{id}/command": auth.PermCommand,
		"POST /api/servers/{id}/install": auth.PermManage, "POST /api/servers/{id}/eula": auth.PermManage,
		"POST /api/servers/{id}/start": auth.PermControl, "POST /api/servers/{id}/stop": auth.PermControl,
		"POST /api/servers/{id}/restart": auth.PermControl, "POST /api/servers/{id}/kill": auth.PermManage,
		"GET /api/servers/{id}/backups": auth.PermView, "POST /api/servers/{id}/backups": auth.PermBackup,
		"POST /api/servers/{id}/backups/{backup}/restore": auth.PermRestore,
		"DELETE /api/servers/{id}/backups/{backup}":       auth.PermRestore,
		"GET /api/servers/{id}/backups/{backup}/file":     auth.PermRestore,
		"GET /api/servers/{id}/backup-schedule":           auth.PermRestore, "PUT /api/servers/{id}/backup-schedule": auth.PermRestore,
		"PUT /api/servers/{id}/crash-restart": auth.PermSchedule,
		"GET /api/servers/{id}/schedules":     auth.PermSchedule, "POST /api/servers/{id}/schedules": auth.PermSchedule,
		"PUT /api/servers/{id}/schedules/{schedule}": auth.PermSchedule, "DELETE /api/servers/{id}/schedules/{schedule}": auth.PermSchedule,
		"DELETE /api/servers/{id}/restore":   auth.PermRestore,
		"GET /api/servers/{id}/backup-plans": auth.PermView, "POST /api/servers/{id}/backup-plans": auth.PermRestore,
		"PUT /api/servers/{id}/backup-plans/{plan}": auth.PermRestore, "DELETE /api/servers/{id}/backup-plans/{plan}": auth.PermRestore,
		"POST /api/servers/{id}/backup-plans/{plan}/run": auth.PermBackup,
		"GET /api/backup-ssh/key":                        auth.PermManage, "POST /api/backup-ssh/host-key": auth.PermManage,
		"GET /api/backup-destinations": auth.PermManage, "POST /api/backup-destinations": auth.PermManage,
		"PUT /api/backup-destinations/{destination}": auth.PermManage, "DELETE /api/backup-destinations/{destination}": auth.PermManage,
		"POST /api/backup-destinations/{destination}/test":   auth.PermManage,
		"GET /api/backup-destinations/{destination}/backups": auth.PermManage,
		"GET /api/servers/{id}/bedrock-update":               auth.PermManage, "POST /api/servers/{id}/bedrock-update": auth.PermManage,
		"GET /api/servers/{id}/content": auth.PermView, "GET /api/servers/{id}/content/search": auth.PermContent,
		"GET /api/servers/{id}/content/updates": auth.PermContent, "POST /api/servers/{id}/content/plan": auth.PermContent,
		"POST /api/servers/{id}/content": auth.PermContent, "POST /api/servers/{id}/content/upload": auth.PermManage,
		"GET /api/servers/{id}/datapacks": auth.PermView, "PATCH /api/servers/{id}/datapacks/{name}": auth.PermContent,
		"DELETE /api/servers/{id}/datapacks/{name}": auth.PermContent, "POST /api/servers/{id}/datapacks/upload": auth.PermManage,
		"GET /api/servers/{id}/datapacks/search": auth.PermContent, "POST /api/servers/{id}/datapacks/plan": auth.PermContent,
		"POST /api/servers/{id}/datapacks": auth.PermContent,
		"GET /api/modpacks/search":         auth.PermManage, "GET /api/modpacks/{project}/versions": auth.PermManage,
		"POST /api/modpacks/fetch": auth.PermManage, "POST /api/modpacks/upload": auth.PermManage,
		"POST /api/modpacks/{uploadId}/files": auth.PermManage, "GET /api/curseforge": auth.PermManage,
		"PUT /api/curseforge": auth.PermManage, "DELETE /api/curseforge": auth.PermManage,
		"PATCH /api/servers/{id}/content/{file}": auth.PermContent, "DELETE /api/servers/{id}/content/{file}": auth.PermContent,
		"GET /api/servers/{id}/updates": auth.PermContent, "POST /api/servers/{id}/updates/check": auth.PermContent,
		"POST /api/servers/{id}/updates": auth.PermContent, "POST /api/servers/{id}/updates/files": auth.PermContent,
		"GET /api/servers/{id}/geyser": auth.PermContent, "PUT /api/servers/{id}/geyser": auth.PermContent,
		"GET /api/tokens": auth.PermManage, "POST /api/tokens": auth.PermManage, "DELETE /api/tokens/{token}": auth.PermManage,
		"GET /api/plugins": auth.PermManage, "GET /api/plugins/official": auth.PermManage, "POST /api/plugins": auth.PermManage,
		"POST /api/plugins/fetch": auth.PermManage, "POST /api/plugins/upload": auth.PermManage,
		"GET /api/plugins/{plugin}/log": auth.PermManage, "GET /api/servers/{id}/plugins": auth.PermView,
		"POST /api/servers/{id}/plugins": auth.PermManage, "PATCH /api/servers/{id}/plugins/{plugin}": auth.PermManage,
		"DELETE /api/servers/{id}/plugins/{plugin}": auth.PermManage, "GET /api/servers/{id}/plugins/{plugin}/page": auth.PermView,
		"GET /api/servers/{id}/plugins/{plugin}/site": auth.PermView, "PUT /api/servers/{id}/plugins/{plugin}/site": auth.PermManage,
		"GET /api/plugins/development": auth.PermManage, "PUT /api/plugins/development": auth.PermManage,
		"DELETE /api/plugins/development": auth.PermManage, "POST /api/plugins/development/approvals/{plugin}": auth.PermManage,
		// The action's own permission, from plugin.json, is checked inside.
		"POST /api/servers/{id}/plugins/{plugin}/actions/{action}": auth.PermView,
		"GET /api/networks": auth.PermView, "POST /api/networks": auth.PermManage, "PATCH /api/networks/{id}": auth.PermManage,
		"POST /api/networks/{id}/start": auth.PermControl, "POST /api/networks/{id}/stop": auth.PermControl,
		"POST /api/networks/{id}/restart": auth.PermControl, "DELETE /api/networks/{id}": auth.PermManage, "GET /api/storage": auth.PermView,
		"POST /api/networks/{id}/velocity": auth.PermManage, "POST /api/networks/{id}/secret": auth.PermManage,
		"GET /api/networks/{id}/console": auth.PermView, "GET /api/networks/{id}/join": auth.PermManage,
		"POST /api/networks/{id}/worlds": auth.PermManage, "PATCH /api/networks/{id}/worlds/{server}": auth.PermManage,
		"DELETE /api/networks/{id}/worlds/{server}": auth.PermManage, "PUT /api/networks/{id}/menu": auth.PermManage, "PUT /api/networks/{id}/motd": auth.PermManage,
		"POST /api/networks/{id}/updates/check": auth.PermContent, "POST /api/networks/{id}/updates": auth.PermContent,
		"GET /api/worlds/search": auth.PermManage, "POST /api/servers/{id}/world/fetch": auth.PermManage,
		"POST /api/server-imports": auth.PermManage, "POST /api/server-imports/folder": auth.PermManage,
		"POST /api/server-imports/copy": auth.PermManage, "POST /api/server-imports/look": auth.PermManage,
		"POST /api/server-imports/all": auth.PermManage, "GET /api/server-imports": auth.PermManage, "DELETE /api/server-imports": auth.PermManage, "POST /api/server-imports/{upload}/done": auth.PermManage,
		"POST /api/world-uploads": auth.PermManage, "POST /api/world-uploads/folder": auth.PermManage,
		"POST /api/world-uploads/{upload}/files": auth.PermManage, "POST /api/world-uploads/{upload}/done": auth.PermManage,
		"GET /api/menu-icons":         auth.PermView,
		"GET /api/servers/{id}/world": auth.PermView, "POST /api/servers/{id}/world": auth.PermManage,
		"GET /api/servers/{id}/files": auth.PermFiles, "GET /api/servers/{id}/files/text": auth.PermFiles,
		"PUT /api/servers/{id}/files/text": auth.PermFiles, "GET /api/servers/{id}/files/download": auth.PermFiles,
		"POST /api/servers/{id}/files/upload": auth.PermFiles, "POST /api/servers/{id}/files/folder": auth.PermFiles,
		"PATCH /api/servers/{id}/files": auth.PermFiles, "DELETE /api/servers/{id}/files": auth.PermFiles,
		"GET /api/sso": auth.PermPublic, "POST /api/sso/start/{id}": auth.PermPublic, "GET /api/sso/callback": auth.PermPublic,
		"POST /api/sso/link/{id}": auth.PermView, "DELETE /api/sso/link/{id}": auth.PermView,
		"GET /api/sso/settings": auth.PermManage, "PUT /api/sso/providers/{id}": auth.PermManage,
		"DELETE /api/sso/providers/{id}":          auth.PermManage,
		"GET /api/roles":                          auth.PermView,
		"POST /api/roles":                         auth.PermManage,
		"DELETE /api/roles/{role}":                auth.PermManage,
		"PUT /api/roles/{role}":                   auth.PermManage,
		"DELETE /api/roles/{role}/members/{name}": auth.PermView,
		"PUT /api/roles/{role}/members/{name}":    auth.PermView,
		"POST /api/servers/{id}/players":          auth.PermPlayers,
		"GET /api/port-forwarding":                auth.PermManage, "POST /api/port-forwarding/look": auth.PermManage,
		"POST /api/port-forwarding/outside": auth.PermManage, "POST /api/port-forwarding/open": auth.PermManage,
		"POST /api/port-forwarding/close": auth.PermManage,
	}
	if len(needs) != len(p.Routes) {
		t.Errorf("%d routes, %d listed", len(p.Routes), len(needs))
	}
	for pattern, need := range p.Routes {
		if needs[pattern] != need {
			t.Errorf("%s needs %q, listed as %q", pattern, need, needs[pattern])
		}
	}

	// Refused before anything happens, for every route above the role.
	for pattern, need := range p.Routes {
		method, path, _ := strings.Cut(pattern, " ")
		path = strings.NewReplacer("{id}", "abc", "{name}", "admin", "{backup}", "x", "{file}", "x.jar", "{token}", "x", "{plugin}", "x", "{action}", "x", "{role}", "x").Replace(path)
		switch need {
		case auth.PermManage, auth.PermAudit, auth.PermContent, auth.PermRestore, auth.PermSchedule, auth.PermFiles, auth.PermConfig:
			want(t, p.Do(method, path, `{}`, operator), 403)
			want(t, p.Do(method, path, `{}`, viewer), 403)
		case auth.PermControl, auth.PermCommand, auth.PermLogs, auth.PermPlayers, auth.PermBackup:
			want(t, p.Do(method, path, `{}`, viewer), 403)
		}
	}
	want(t, p.Do("GET", "/api/servers", "", viewer), 200)
	want(t, p.Do("POST", "/api/servers/abc/command", `{"command":"say hi"}`, operator), 409) // allowed, not running
	want(t, p.Do("POST", "/api/servers/abc/start", "", operator), 409)                       // allowed, no EULA
	want(t, p.Do("GET", "/api/servers/abc/properties", "", admin), 200)
	if len(m.Views()) != 1 || m.Get("abc") == nil {
		t.Fatal("a refused request changed something")
	}
}

func TestSetupOnlyOnce(t *testing.T) {
	m, _ := testServer(t)
	p := testPanel(t, m, auth.Access{})
	code := p.Auth.SetupCode()
	if len(code) < 20 {
		t.Fatalf("weak setup code %q", code)
	}
	session := func() string { return p.Do("GET", "/api/session", "", nil).Body.String() }
	if !strings.Contains(session(), `"setupNeeded":true`) {
		t.Fatal(session())
	}
	want(t, p.Do("POST", "/api/setup", setupBody("wrong", "admin"), nil), 403)
	want(t, p.Do("POST", "/api/setup", setupBody("", "admin"), nil), 403)
	want(t, p.Do("POST", "/api/setup", `{"code":"`+code+`","name":"admin","password":"short"}`, nil), 400)

	// Many at once still make only one account.
	var wg sync.WaitGroup
	codes := make(chan int, 4)
	for i := range 4 {
		wg.Go(func() { codes <- p.Do("POST", "/api/setup", setupBody(code, fmt.Sprint("admin", i)), nil).Code })
	}
	wg.Wait()
	close(codes)
	made := 0
	for c := range codes {
		if c == 204 {
			made++
		}
	}
	if made != 1 || len(p.Auth.Users()) != 1 {
		t.Fatalf("%d setups worked, %d accounts", made, len(p.Auth.Users()))
	}
	// The tries above may have used up this address's free ones; look past the wait.
	p.Auth.Now = func() time.Time { return time.Now().Add(time.Hour) }
	want(t, p.Do("POST", "/api/setup", setupBody(code, "again"), nil), 403)
	if !strings.Contains(session(), `"setupNeeded":false`) {
		t.Fatal(session())
	}
	if testAuth(t, m.DataDir).SetupCode() != "" {
		t.Fatal("setup opened again after a restart")
	}
}

func TestDamagedAccountsStopThePanel(t *testing.T) {
	dir := t.TempDir()
	testAuth(t, dir)
	must(t, os.WriteFile(filepath.Join(dir, "panel", "users.json"), []byte("{"), 0o600))
	if _, err := auth.New(dir); err == nil {
		t.Fatal("a damaged users.json reopened setup")
	}
}

func TestSessions(t *testing.T) {
	m, _ := testServer(t)
	p := testPanel(t, m, auth.Access{})
	admin, operator, viewer := signedIn(t, p.Panel)
	ok := func(c *http.Cookie) int { return p.Do("GET", "/api/servers", "", c).Code }

	if !admin.HttpOnly || admin.SameSite != http.SameSiteStrictMode || admin.Secure || admin.MaxAge != 30*24*3600 {
		t.Errorf("cookie flags: %+v", admin)
	}

	// Kept across a restart, without storing the cookie.
	saved, err := os.ReadFile(p.Auth.SessionsPath())
	must(t, err)
	if strings.Contains(string(saved), admin.Value) {
		t.Fatal("the cookie itself was saved")
	}
	again := panel{paneltest.Panel{API: newHandler(m, testAuth(t, m.DataDir), auth.Access{}, fstest.MapFS{})}, m}
	want(t, again.Do("GET", "/api/servers", "", admin), 200)

	// Expiry.
	p.Auth.Now = func() time.Time { return time.Now().Add(auth.SessionLifetime + time.Minute) }
	if c := ok(admin); c != 401 {
		t.Fatalf("expired session got %d", c)
	}
	p.Auth.Now = time.Now

	// Own password change: the old session ends, this browser gets a new one.
	second := p.Login(t, "vic", testPassword)
	want(t, p.Do("POST", "/api/password", `{"current":"wrong password","new":"another password"}`, viewer), 400)
	w := p.Do("POST", "/api/password", `{"current":"`+testPassword+`","new":"another password"}`, viewer)
	want(t, w, 204)
	if ok(viewer) != 401 || ok(second) != 401 || ok(cookieOf(t, w)) != 200 {
		t.Fatal("password change did not replace the sessions")
	}
	want(t, p.Do("POST", "/api/login", `{"name":"vic","password":"`+testPassword+`"}`, nil), 401)
	viewer = p.Login(t, "VIC", "another password")

	// Role change, password reset by an admin, and deletion.
	want(t, p.Do("PATCH", "/api/users/olive", `{"role":"viewer"}`, admin), 204)
	if ok(operator) != 401 {
		t.Fatal("session survived a role change")
	}
	operator = p.Login(t, "olive", testPassword)
	want(t, p.Do("PATCH", "/api/users/olive", `{"password":"reset by an admin"}`, admin), 204)
	if ok(operator) != 401 {
		t.Fatal("session survived a password reset")
	}
	want(t, p.Do("DELETE", "/api/users/vic", "", admin), 204)
	if ok(viewer) != 401 {
		t.Fatal("session survived deleting the account")
	}
	want(t, p.Do("POST", "/api/users", `{"name":"vic","password":"`+testPassword+`","role":"admin"}`, admin), 200)
	if ok(viewer) != 401 {
		t.Fatal("an old session got into a new account with the same name")
	}

	// Sign out.
	w = p.Do("POST", "/api/logout", "", admin)
	want(t, w, 204)
	if ok(admin) != 401 || w.Result().Cookies()[0].MaxAge >= 0 {
		t.Fatal("still signed in after signing out")
	}
}

func TestAccountRules(t *testing.T) {
	m, _ := testServer(t)
	p := testPanel(t, m, auth.Access{})
	admin := p.MustSetup(t)
	add := func(name, password, role string) int {
		return p.Do("POST", "/api/users", fmt.Sprintf(`{"name":%q,"password":%q,"role":%q}`, name, password, role), admin).Code
	}
	for _, c := range []struct {
		name, password, role string
		code                 int
	}{
		{"a b", testPassword, auth.RoleViewer, 400},
		{"..", testPassword, auth.RoleViewer, 400},
		{"bo", "123456789", auth.RoleViewer, 400},
		{"bo", strings.Repeat("x", 129), auth.RoleViewer, 400},
		{"bo", testPassword, "root", 400},
		{"ADMIN", testPassword, auth.RoleViewer, 409},
		{"bo", strings.Repeat("é", 128), auth.RoleViewer, 200},
	} {
		if got := add(c.name, c.password, c.role); got != c.code {
			t.Errorf("adding %q as %q got %d, want %d", c.name, c.role, got, c.code)
		}
	}
	p.Login(t, "bo", strings.Repeat("é", 128))
	want(t, p.Do("DELETE", "/api/users/admin", "", admin), 409)
	want(t, p.Do("PATCH", "/api/users/admin", `{"role":"viewer"}`, admin), 409)

	w := p.Do("GET", "/api/users", "", admin)
	if got := strings.TrimSpace(w.Body.String()); got != `[{"name":"admin","role":"admin"},{"name":"bo","role":"viewer"}]` {
		t.Fatalf("accounts: %s", got)
	}
}

func TestStoredPasswords(t *testing.T) {
	a, err := auth.New(t.TempDir())
	must(t, err)
	if a.Rounds != 600_000 {
		t.Fatalf("%d rounds", a.Rounds)
	}
	_, err = a.Setup(a.SetupCode(), "admin", testPassword, "127.0.0.1")
	must(t, err)
	b, err := os.ReadFile(a.UsersPath())
	must(t, err)
	var users []auth.Account
	must(t, json.Unmarshal(b, &users))
	if u := users[0]; u.Rounds != 600_000 || len(u.Salt) != 16 || len(u.Hash) != 32 || strings.Contains(string(b), testPassword) {
		t.Fatalf("stored %s", b)
	}
	// Windows has no such mode bits: Go reports every file as 0666, and who may
	// read it follows from the folder it is in.
	if runtime.GOOS == "windows" {
		return
	}
	for _, path := range []string{a.UsersPath(), a.SessionsPath()} {
		info, err := os.Stat(path)
		must(t, err)
		if info.Mode().Perm() != 0o600 {
			t.Errorf("%s has mode %v", path, info.Mode())
		}
	}
	info, err := os.Stat(a.Dir)
	must(t, err)
	if info.Mode().Perm() != 0o700 {
		t.Errorf("folder has mode %v", info.Mode())
	}
}

func TestGuessingIsSlowed(t *testing.T) {
	m, _ := testServer(t)
	p := testPanel(t, m, auth.Access{})
	p.MustSetup(t)
	now := time.Now()
	p.Auth.Now = func() time.Time { return now }
	try := func(name, password, addr string) int {
		return p.Do("POST", "/api/login", fmt.Sprintf(`{"name":%q,"password":%q}`, name, password), nil,
			func(r *http.Request) { r.RemoteAddr = addr + ":5000" }).Code
	}
	// The same for a name that exists and one that does not.
	for i, name := range []string{"admin", "nobody"} {
		addr := fmt.Sprintf("10.0.%d.1", i)
		for range 5 {
			if c := try(name, "wrong password", addr); c != 401 {
				t.Fatalf("%s got %d", name, c)
			}
		}
		if c := try(name, testPassword, addr); c != 429 {
			t.Fatalf("%s: sixth attempt got %d", name, c)
		}
		if c := try(name, testPassword, "10.9.9.9"); c != 429 {
			t.Fatalf("%s: the account was not held from another address: %d", name, c)
		}
		if c := try("someone-else", testPassword, addr); c != 429 {
			t.Fatalf("%s: the address was not held for another account: %d", name, c)
		}
	}
	now = now.Add(time.Second)
	if c := try("admin", "wrong password", "10.0.0.1"); c != 401 {
		t.Fatalf("after a second got %d", c)
	}
	now = now.Add(time.Second)
	if c := try("admin", testPassword, "10.0.0.1"); c != 429 {
		t.Fatalf("the wait did not double: %d", c)
	}
	now = now.Add(time.Second)
	if c := try("admin", testPassword, "10.0.0.1"); c != 204 {
		t.Fatalf("after two seconds got %d", c)
	}
}

func TestProxyHeaders(t *testing.T) {
	m, _ := testServer(t)
	request := func(behind bool, remote string) (string, bool) {
		r := httptest.NewRequest("GET", "http://localhost/", nil)
		r.RemoteAddr = remote
		r.Header.Set("X-Forwarded-For", "6.6.6.6, 203.0.113.7")
		r.Header.Set("X-Forwarded-Proto", "https")
		a := auth.Access{BehindProxy: behind}
		return a.ClientAddr(r), a.Secure(r)
	}
	for _, c := range []struct {
		behind       bool
		remote, addr string
		secure       bool
	}{
		{true, "127.0.0.1:9", "203.0.113.7", true},
		{true, "[::1]:9", "203.0.113.7", true},
		{true, "192.168.1.9:9", "192.168.1.9", false},
		{false, "127.0.0.1:9", "127.0.0.1", false},
	} {
		if addr, secure := request(c.behind, c.remote); addr != c.addr || secure != c.secure {
			t.Errorf("%+v gave %s %v", c, addr, secure)
		}
	}

	p := testPanel(t, m, auth.Access{BehindProxy: true})
	p.MustSetup(t)
	w := p.Do("POST", "/api/login", `{"name":"admin","password":"`+testPassword+`"}`, nil, func(r *http.Request) {
		r.RemoteAddr = "127.0.0.1:9"
		r.Header.Set("X-Forwarded-Proto", "https")
	})
	if !cookieOf(t, w).Secure {
		t.Error("cookie behind an HTTPS proxy is not Secure")
	}
}

func TestListening(t *testing.T) {
	for _, c := range []struct {
		o        options
		accounts bool
		ok       bool
	}{
		{options{addr: "127.0.0.1:8080"}, false, true},
		{options{addr: "localhost:8080"}, false, true},
		{options{addr: "[::1]:8080"}, false, true},
		{options{addr: "0.0.0.0:8080"}, true, false},
		{options{addr: ":8080"}, true, false},
		{options{addr: "0.0.0.0:8080", insecureHTTP: true}, true, true},
		{options{addr: "0.0.0.0:8080", behindProxy: true}, true, true},
		{options{addr: "0.0.0.0:8080", tlsCert: "c", tlsKey: "k"}, true, true},
		{options{addr: "0.0.0.0:8080", tlsCert: "c"}, true, false},
		{options{addr: "0.0.0.0:8080", insecureHTTP: true}, false, false},
		{options{addr: "192.168.1.5:8080", tlsCert: "c", tlsKey: "k"}, false, false},
	} {
		if err := c.o.check(c.accounts); (err == nil) != c.ok {
			t.Errorf("%+v, accounts %v: %v", c.o, c.accounts, err)
		}
	}
	err := options{addr: "0.0.0.0:8080"}.check(true)
	for _, name := range []string{"-tls-cert", "-tls-key", "-behind-proxy", "-insecure-http"} {
		if !strings.Contains(err.Error(), name) {
			t.Errorf("the refusal does not name %s: %v", name, err)
		}
	}
}

func TestAuditLog(t *testing.T) {
	m, s := testServer(t)
	p := testPanel(t, m, auth.Access{})
	admin := p.MustSetup(t)
	must(t, s.AcceptEULA())
	want(t, p.Do("POST", "/api/servers/abc/start", "", admin), 204)
	waitState(t, s, server.StateRunning)
	want(t, p.Do("POST", "/api/servers/abc/command", `{"command":"say hi\nthere"}`, admin), 400)
	want(t, p.Do("POST", "/api/servers/abc/command", `{"command":"say hello"}`, admin), 204)
	want(t, p.Do("PATCH", "/api/servers/abc/properties", `[{"key":"rcon.password","value":"hunter2hunter2"}]`, admin), 200) // it says what needs a restart
	want(t, p.Do("POST", "/api/users", `{"name":"bo","password":"bo's secret password","role":"viewer"}`, admin), 200)
	want(t, p.Do("PATCH", "/api/users/bo", `{"password":"bo's second password"}`, admin), 204)
	want(t, p.Do("GET", "/api/users", "", admin), 200)
	want(t, p.Do("HEAD", "/api/session", "", nil), 200) // reading is never logged

	f, err := os.Open(p.Audit.Path)
	must(t, err)
	defer f.Close()
	var got []string
	for in := bufio.NewScanner(f); in.Scan(); {
		var e auth.AuditEntry
		must(t, json.Unmarshal(in.Bytes(), &e))
		got = append(got, fmt.Sprintf("%s %s %s %s", e.User, e.Action, e.Server, e.Detail))
		for _, secret := range []string{testPassword, "hunter2", "secret password", "second password"} {
			if strings.Contains(in.Text(), secret) {
				t.Errorf("a password was logged: %s", in.Text())
			}
		}
	}
	wantLines := []string{
		"admin POST /api/setup  ",
		"admin POST /api/servers/{id}/start abc ",
		"admin POST /api/servers/{id}/command abc say hello",
		"admin PATCH /api/servers/{id}/properties abc rcon.password",
		"admin POST /api/users  bo as viewer",
		"admin PATCH /api/users/{name}  bo, new password",
	}
	if strings.Join(got, "\n") != strings.Join(wantLines, "\n") {
		t.Fatalf("audit log:\n%s", strings.Join(got, "\n"))
	}
}

func TestEventStreamEndsWithTheSession(t *testing.T) {
	m, _ := testServer(t)
	p := testPanel(t, m, auth.Access{})
	p.Recheck = 20 * time.Millisecond
	admin, _, viewer := signedIn(t, p.Panel)
	srv := httptest.NewServer(p)
	defer srv.Close()

	open := func(cookie *http.Cookie) <-chan struct{} {
		r, err := http.NewRequest("GET", srv.URL+"/api/events?server=abc", nil)
		must(t, err)
		r.AddCookie(cookie)
		res, err := srv.Client().Do(r)
		must(t, err)
		in := bufio.NewReader(res.Body)
		if line, err := in.ReadString('\n'); err != nil || line != "event: servers\n" {
			t.Fatalf("stream began %q %v", line, err)
		}
		ended := make(chan struct{})
		go func() {
			defer close(ended)
			defer res.Body.Close()
			for {
				if _, err := in.ReadString('\n'); err != nil {
					return
				}
			}
		}()
		return ended
	}
	closes := func(what string, ended <-chan struct{}) {
		t.Helper()
		select {
		case <-ended:
		case <-time.After(5 * time.Second):
			t.Fatalf("the stream stayed open after %s", what)
		}
	}

	stream := open(viewer)
	want(t, p.Do("DELETE", "/api/users/vic", "", admin), 204)
	closes("the account was deleted", stream)

	// Expiry, which nothing announces.
	later := make(chan struct{})
	p.Auth.Mu.Lock()
	p.Auth.Now = func() time.Time {
		select {
		case <-later:
			return time.Now().Add(auth.SessionLifetime + time.Minute)
		default:
			return time.Now()
		}
	}
	p.Auth.Mu.Unlock()
	stream = open(admin)
	close(later)
	closes("the session expired", stream)
}

func TestResetPassword(t *testing.T) {
	m, _ := testServer(t)
	p := testPanel(t, m, auth.Access{})
	admin := p.MustSetup(t)

	if _, _, err := auth.ResetPassword(t.TempDir(), "admin"); err == nil {
		t.Fatal("reset in a folder without accounts")
	}
	unlock, err := system.LockData(m.DataDir)
	must(t, err)
	if _, _, err := auth.ResetPassword(m.DataDir, "admin"); err == nil {
		t.Fatal("reset while the panel was running")
	}
	unlock()
	if _, _, err := auth.ResetPassword(m.DataDir, "nobody"); err == nil {
		t.Fatal("reset an account that does not exist")
	}
	name, password, err := auth.ResetPassword(m.DataDir, "ADMIN")
	must(t, err)

	again := panel{paneltest.Panel{API: newHandler(m, testAuth(t, m.DataDir), auth.Access{}, fstest.MapFS{})}, m}
	want(t, again.Do("GET", "/api/servers", "", admin), 401)
	if name != "admin" {
		t.Fatal(name)
	}
	again.Login(t, "admin", password)
}

func TestLookalikeNamesShareNoAccount(t *testing.T) {
	m, _ := testServer(t)
	p := testPanel(t, m, auth.Access{})
	admin := p.MustSetup(t)
	want(t, p.Do("POST", "/api/users", `{"name":"moss","password":"`+testPassword+`","role":"viewer"}`, admin), 200)
	try := func(name string) int {
		return p.Do("POST", "/api/login", fmt.Sprintf(`{"name":%q,"password":%q}`, name, testPassword), nil).Code
	}
	for _, name := range []string{"moſs", "mosſ", "moſſ"} {
		if c := try(name); c != 401 {
			t.Errorf("%q got %d", name, c)
		}
	}
	if c := try("MOSS"); c != 204 {
		t.Errorf("MOSS got %d", c)
	}
}

func TestStalledBodiesAreDropped(t *testing.T) {
	m, _ := testServer(t)
	p := testPanel(t, m, auth.Access{})
	admin := p.MustSetup(t)
	p.BodyTimeout = 100 * time.Millisecond
	srv := httptest.NewServer(p)
	defer srv.Close()

	// An event stream has no body and outlives the deadline.
	r, err := http.NewRequest("GET", srv.URL+"/api/events", nil)
	must(t, err)
	r.AddCookie(admin)
	stream, err := srv.Client().Do(r)
	must(t, err)
	defer stream.Body.Close()
	events := bufio.NewReader(stream.Body)

	for _, path := range []string{"/api/login", "/api/servers", "/nothing"} {
		conn, err := net.Dial("tcp", srv.Listener.Addr().String())
		must(t, err)
		defer conn.Close()
		fmt.Fprintf(conn, "POST %s HTTP/1.1\r\nHost: localhost\r\nContent-Length: 100\r\n\r\n{", path)
		conn.SetReadDeadline(time.Now().Add(5 * time.Second))
		if _, err := io.ReadAll(conn); errors.Is(err, os.ErrDeadlineExceeded) {
			t.Errorf("%s: the connection was held open", path)
		}
	}

	time.Sleep(3 * p.BodyTimeout)
	change(t, m.Get("abc"), func(c *server.Config) { c.Name = "Renamed" })
	m.Hub.Notify()
	for {
		line, err := events.ReadString('\n')
		must(t, err)
		if strings.Contains(line, "Renamed") {
			return
		}
	}
}

func TestPasswordQueueIsBounded(t *testing.T) {
	m, _ := testServer(t)
	p := testPanel(t, m, auth.Access{})
	p.MustSetup(t)
	login := func() int {
		return p.Do("POST", "/api/login", `{"name":"admin","password":"`+testPassword+`"}`, nil,
			func(r *http.Request) { r.RemoteAddr = "10.0.0.1:1" }).Code
	}
	for range cap(p.Auth.Queue) {
		p.Auth.Queue <- struct{}{}
	}
	// Turned away, and not counted as wrong guesses.
	for range 3 * auth.FreeAttempts {
		if c := login(); c != 503 {
			t.Fatalf("got %d with the queue full", c)
		}
	}
	for range cap(p.Auth.Queue) {
		<-p.Auth.Queue
	}
	if c := login(); c != 204 {
		t.Fatalf("got %d afterwards", c)
	}
}

func TestOwnerCanStillGetInLocally(t *testing.T) {
	m, _ := testServer(t)
	p := testPanel(t, m, auth.Access{})
	p.MustSetup(t)
	try := func(password, addr string) int {
		return p.Do("POST", "/api/login", fmt.Sprintf(`{"name":"admin","password":%q}`, password), nil,
			func(r *http.Request) { r.RemoteAddr = addr }).Code
	}
	for range 5 {
		try("wrong password", "10.0.0.1:1")
	}
	if c := try(testPassword, "10.0.0.2:1"); c != 429 {
		t.Fatalf("another machine got %d", c)
	}
	if c := try(testPassword, "127.0.0.1:1"); c != 204 {
		t.Fatalf("this computer got %d", c)
	}
	// Local guessing is still slowed, whichever loopback address it uses.
	for i := range 5 {
		try("wrong password", fmt.Sprintf("127.0.0.%d:1", i+2))
	}
	for _, addr := range []string{"127.0.0.99:1", "[::1]:1"} {
		if c := try(testPassword, addr); c != 429 {
			t.Errorf("%s got %d", addr, c)
		}
	}
}

func TestFailedSignInsAreLogged(t *testing.T) {
	m, _ := testServer(t)
	p := testPanel(t, m, auth.Access{})
	p.MustSetup(t)
	for _, name := range []string{"ADMIN", "my secret password"} {
		want(t, p.Do("POST", "/api/login", fmt.Sprintf(`{"name":%q,"password":"wrong password"}`, name), nil), 401)
	}
	b, err := os.ReadFile(p.Audit.Path)
	must(t, err)
	if got := string(b); strings.Count(got, `"action":"failed sign-in"`) != 2 ||
		!strings.Contains(got, `"user":"admin","kind":"user","address":"192.0.2.1","action":"failed sign-in"`) ||
		strings.Contains(got, "secret") || strings.Contains(got, "wrong password") {
		t.Fatalf("audit log:\n%s", got)
	}
}

func TestFileErrorsStayInTheLog(t *testing.T) {
	m, _ := testServer(t)
	p := testPanel(t, m, auth.Access{})
	p.MustSetup(t)
	// A folder where the temporary file goes makes saving the session fail.
	must(t, os.Mkdir(p.Auth.SessionsPath()+".tmp", 0o700))
	w := p.Do("POST", "/api/login", `{"name":"admin","password":"`+testPassword+`"}`, nil)
	want(t, w, 500)
	if strings.Contains(w.Body.String(), m.DataDir) {
		t.Fatalf("a path was sent: %s", w.Body)
	}
}

func TestUnreadResponsesAreDropped(t *testing.T) {
	m, s := testServer(t)
	p := testPanel(t, m, auth.Access{})
	admin := p.MustSetup(t)
	web := fstest.MapFS{"app.js": {Data: bytes.Repeat([]byte("x"), 64<<10)}}
	h := newHandler(m, p.Auth, auth.Access{}, web)
	h.WriteTimeout = 200 * time.Millisecond

	closed := make(chan string, 16)
	srv := httptest.NewUnstartedServer(h)
	srv.Config.DisableGeneralOptionsHandler = true
	srv.Config.ConnState = func(c net.Conn, state http.ConnState) {
		if state == http.StateClosed {
			closed <- c.RemoteAddr().String()
		}
	}
	srv.Start()
	defer srv.Close()

	// stall sends requests and never reads an answer.
	stall := func(what, requests string, meanwhile func()) {
		t.Helper()
		conn, err := net.Dial("tcp", srv.Listener.Addr().String())
		must(t, err)
		defer conn.Close()
		must(t, conn.(*net.TCPConn).SetReadBuffer(64<<10))
		go io.WriteString(conn, requests)
		timeout := time.After(10 * time.Second)
		for {
			select {
			case addr := <-closed:
				if addr == conn.LocalAddr().String() {
					return
				}
			case <-timeout:
				t.Fatalf("%s: the connection was held open", what)
			case <-time.After(10 * time.Millisecond):
				meanwhile()
			}
		}
	}
	idle := func() {}
	stall("files", strings.Repeat("GET /app.js HTTP/1.1\r\nHost: localhost\r\n\r\n", 500), idle)
	stall("refusals", strings.Repeat("GET /api/servers HTTP/1.1\r\nHost: localhost\r\n\r\n", 100_000), idle)
	stall("OPTIONS *", strings.Repeat("OPTIONS * HTTP/1.1\r\nHost: localhost\r\n\r\n", 100_000), idle)
	stall("events", "GET /api/events?server=abc HTTP/1.1\r\nHost: localhost\r\nCookie: "+
		webapi.SessionCookie+"="+admin.Value+"\r\n\r\n", func() {
		for range 200 {
			s.AddLine(strings.Repeat("x", 4000))
		}
	})
}

func TestSlowWorkAndQuietStreamsOutliveTheWriteDeadline(t *testing.T) {
	for _, http2 := range []bool{false, true} {
		m, s := testServer(t)
		p := testPanel(t, m, auth.Access{})
		admin := p.MustSetup(t)
		p.WriteTimeout = 100 * time.Millisecond
		java := m.FindJava
		m.FindJava = func(major int) (string, error) {
			time.Sleep(3 * p.WriteTimeout) // as if downloading
			return java(major)
		}
		must(t, s.AcceptEULA())
		srv := httptest.NewUnstartedServer(p)
		if http2 {
			srv.EnableHTTP2 = true
			srv.StartTLS()
		} else {
			srv.Start()
		}
		defer srv.Close()
		send := func(method, path string) *http.Response {
			t.Helper()
			r, err := http.NewRequest(method, srv.URL+path, nil)
			must(t, err)
			r.AddCookie(admin)
			res, err := srv.Client().Do(r)
			must(t, err)
			if http2 != (res.ProtoMajor == 2) {
				t.Fatalf("spoke %s", res.Proto)
			}
			return res
		}

		stream := send("GET", "/api/events?server=abc")
		defer stream.Body.Close()
		events := bufio.NewReader(stream.Body)
		time.Sleep(3 * p.WriteTimeout)
		res := send("POST", "/api/servers/abc/start")
		res.Body.Close()
		if res.StatusCode != 204 {
			t.Fatalf("a slow start got %d", res.StatusCode)
		}
		time.Sleep(3 * p.WriteTimeout)
		s.AddLine("still here")
		for {
			line, err := events.ReadString('\n')
			must(t, err)
			if strings.Contains(line, "still here") {
				break
			}
		}
		must(t, s.Kill())
		waitState(t, s, server.StateStopped)
	}
}
