package main

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"craftwarden/internal/auth"
	"craftwarden/internal/paneltest"
	"craftwarden/internal/platform"
)

// column is what each permission a route asks for is ticked as in a role.
var column = map[auth.Permission]string{
	auth.PermView: "access", auth.PermControl: "power", auth.PermCommand: "console", auth.PermLogs: "logs",
	auth.PermPlayers: "players", auth.PermBackup: "backups", auth.PermRestore: "backups",
	auth.PermSchedule: "schedule", auth.PermContent: "mods", auth.PermFiles: "files", auth.PermConfig: "settings",
}

// roleFor makes a role over the servers, and puts an account in it.
func roleFor(t *testing.T, p panel, admin *http.Cookie, name, member, manager string, servers map[string][]string) string {
	t.Helper()
	body, err := json.Marshal(auth.RoleChange{Name: name, Manager: manager, Servers: servers})
	must(t, err)
	w := p.Do("POST", "/api/roles", string(body), admin)
	want(t, w, 200)
	var r auth.Role
	must(t, json.Unmarshal(w.Body.Bytes(), &r))
	if member != "" {
		want(t, p.Do("PUT", "/api/roles/"+r.ID+"/members/"+member, "", admin), 204)
	}
	return r.ID
}

func account(t *testing.T, p panel, admin *http.Cookie, name, role string) *http.Cookie {
	t.Helper()
	want(t, p.Do("POST", "/api/users", `{"name":"`+name+`","password":"`+testPassword+`","role":"`+role+`"}`, admin), 200)
	return p.Login(t, name, testPassword)
}

func allowed(p panel, method, path string, who *http.Cookie) bool {
	body := p.Do(method, path, `{}`, who).Body.String()
	return !strings.Contains(body, "your account can't do that")
}

// Every tick opens the routes of its own permission on its own server, and no
// others anywhere.
func TestCustomRoleColumns(t *testing.T) {
	for _, ticked := range []string{"access", "power", "console", "logs", "players", "backups", "schedule", "mods", "files", "settings"} {
		t.Run(ticked, func(t *testing.T) {
			m, _ := testServer(t)
			paneltest.Named(t, m.Manager, "def", platform.KindPaper)
			p := testPanel(t, m, auth.Access{})
			admin, _, _ := signedIn(t, p.Panel)
			helper := account(t, p, admin, "helper", "none")
			roleFor(t, p, admin, "Helpers", "helper", "", map[string][]string{"abc": {ticked}})
			for pattern, need := range p.Routes {
				method, path, _ := strings.Cut(pattern, " ")
				// Reading the live events never ends, and signing out ends the test.
				if need == auth.PermPublic || path == "/api/events" || path == "/api/logout" || path == "/api/two-step" {
					continue
				}
				// Who may be in a role is for its manager, checked inside.
				if strings.HasPrefix(path, "/api/roles/{role}/members") {
					continue
				}
				fill := func(server string) string {
					return strings.NewReplacer("{id}", server, "{name}", "admin", "{backup}", "x", "{file}", "x.jar", "{token}", "x",
						"{plugin}", "x", "{action}", "x", "{role}", "x", "{schedule}", "x", "{plan}", "x", "{destination}", "x",
						"{upload}", "x", "{uploadId}", "x", "{project}", "x", "{server}", "x", "{code}", "x").Replace(path)
				}
				if strings.HasPrefix(path, "/api/servers/{id}") {
					want := need == auth.PermView || column[need] == ticked
					if got := allowed(p, method, fill("abc"), helper); got != want {
						t.Errorf("%s on the role's server: allowed %v", pattern, got)
					}
					w := p.Do(method, fill("def"), `{}`, helper)
					if w.Code != 404 || !strings.Contains(w.Body.String(), "server not found") {
						t.Errorf("%s on another server: %d %s", pattern, w.Code, w.Body)
					}
				} else if need != auth.PermView && !strings.HasPrefix(path, "/api/networks/") { // also the audit log
					if allowed(p, method, fill("abc"), helper) {
						t.Errorf("%s is open to a custom role", pattern)
					}
				}
			}
			// Some of those were real work, which has to end before the folder goes.
			jobDone(t, m.Get("abc"))
			list := p.Do("GET", "/api/servers", "", helper).Body.String()
			if !strings.Contains(list, `"abc"`) || strings.Contains(list, `"def"`) {
				t.Error("the list of servers:", list)
			}
		})
	}
}

// A role only adds: a viewer in one still watches every server.
func TestCustomRolesOnlyAdd(t *testing.T) {
	m, _ := testServer(t)
	paneltest.Named(t, m.Manager, "def", platform.KindPaper)
	p := testPanel(t, m, auth.Access{})
	admin, _, viewer := signedIn(t, p.Panel)
	name := p.Do("GET", "/api/session", "", viewer).Body.String()
	var session struct {
		User struct{ Name string }
	}
	must(t, json.Unmarshal([]byte(name), &session))
	id := roleFor(t, p, admin, "Night shift", session.User.Name, "", map[string][]string{"abc": {"power"}})
	want(t, p.Do("POST", "/api/servers/abc/start", "", viewer), 409) // allowed, no EULA
	want(t, p.Do("POST", "/api/servers/def/start", "", viewer), 403)
	want(t, p.Do("GET", "/api/servers/def", "", viewer), 404) // no such route
	want(t, p.Do("GET", "/api/servers/def/content", "", viewer), 200)

	// Taken away again while signed in.
	want(t, p.Do("DELETE", "/api/roles/"+id, "", admin), 204)
	want(t, p.Do("POST", "/api/servers/abc/start", "", viewer), 403)
}

func TestRoleManagers(t *testing.T) {
	m, _ := testServer(t)
	p := testPanel(t, m, auth.Access{})
	admin, _, _ := signedIn(t, p.Panel)
	lead := account(t, p, admin, "lead", "none")
	helper := account(t, p, admin, "helper", "none")
	mine := roleFor(t, p, admin, "Mine", "", "lead", map[string][]string{"abc": {"power"}})
	other := roleFor(t, p, admin, "Other", "", "", map[string][]string{"abc": {"files"}})

	want(t, p.Do("PUT", "/api/roles/"+mine+"/members/helper", "", lead), 204)
	want(t, p.Do("POST", "/api/servers/abc/start", "", helper), 409)
	want(t, p.Do("PUT", "/api/roles/"+other+"/members/lead", "", lead), 404)
	want(t, p.Do("PUT", "/api/roles/"+mine+"/members/lead", "", helper), 404)
	want(t, p.Do("PUT", "/api/roles/"+mine, `{"name":"Mine","manager":"lead","servers":{"abc":["files"]}}`, lead), 403)
	want(t, p.Do("DELETE", "/api/roles/"+mine, "", lead), 403)
	want(t, p.Do("POST", "/api/roles", `{"name":"New"}`, lead), 403)
	want(t, p.Do("GET", "/api/users", "", lead), 403)

	seen := p.Do("GET", "/api/roles", "", lead).Body.String()
	if !strings.Contains(seen, "Mine") || strings.Contains(seen, "Other") {
		t.Error("a manager is told of:", seen)
	}
	if seen := p.Do("GET", "/api/roles", "", helper).Body.String(); seen != `{"roles":[],"accounts":[]}`+"\n" {
		t.Errorf("a member is told of: %q", seen)
	}

	// A new account with a deleted one's name gets nothing of it.
	for _, name := range []string{"helper", "lead"} {
		want(t, p.Do("DELETE", "/api/users/"+name, "", admin), 204)
	}
	helper = account(t, p, admin, "helper", "none")
	lead = account(t, p, admin, "lead", "none")
	want(t, p.Do("POST", "/api/servers/abc/start", "", helper), 404)
	want(t, p.Do("PUT", "/api/roles/"+mine+"/members/helper", "", lead), 404)
}

func TestCustomRoleLimits(t *testing.T) {
	m, s := testServer(t)
	p := testPanel(t, m, auth.Access{})
	admin, _, _ := signedIn(t, p.Panel)
	helper := account(t, p, admin, "helper", "none")
	id := roleFor(t, p, admin, "Settings", "helper", "", map[string][]string{"abc": {"settings", "schedule", "backups", "players"}})
	write(t, s, "server.properties", "motd=Hi\nrcon.password=secret\n")

	// Settings: the everyday ones only.
	shown := p.Do("GET", "/api/servers/abc/properties", "", helper).Body.String()
	if !strings.Contains(shown, "motd") || strings.Contains(shown, "secret") {
		t.Error("shown:", shown)
	}
	want(t, p.Do("PATCH", "/api/servers/abc/properties", `[{"key":"motd","value":"Yo"}]`, helper), 204)
	want(t, p.Do("PATCH", "/api/servers/abc/properties", `[{"key":"rcon.password","value":"x"}]`, helper), 403)
	want(t, p.Do("GET", "/api/servers/abc/jvm-args", "", helper), 403)
	want(t, p.Do("PATCH", "/api/servers/abc", `{"name":"abc","memoryMB":65536}`, helper), 403)

	// A schedule may restart, but sends no command without the console.
	want(t, p.Do("POST", "/api/servers/abc/schedules", `{"action":"command","command":"op helper","time":"04:00","days":[1],"enabled":true}`, helper), 403)
	want(t, p.Do("POST", "/api/servers/abc/schedules", `{"action":"restart","time":"04:00","days":[1],"enabled":true}`, helper), 200)
	want(t, p.Do("POST", "/api/servers/abc/schedules", `{"action":"command","command":"login hunter2","time":"05:00","days":[1],"enabled":true}`, admin), 200)
	if got := p.Do("GET", "/api/servers/abc/schedules", "", helper).Body.String(); strings.Contains(got, "hunter2") {
		t.Error("an admin's command is shown:", got)
	}

	// Backups of this server, not of others.
	want(t, p.Do("POST", "/api/servers/abc/backups/x/restore?server=other", "", helper), 403)
	want(t, p.Do("POST", "/api/servers/abc/backups/x/restore?panel=other", "", helper), 403)

	// Players: kicked without the console, but not made an operator.
	want(t, p.Do("POST", "/api/servers/abc/players", `{"action":"op","name":"Steve"}`, helper), 403)
	want(t, p.Do("POST", "/api/servers/abc/players", `{"action":"kick","name":"@a"}`, helper), 400)
	want(t, p.Do("POST", "/api/servers/abc/players", `{"action":"kick","name":"Steve\nop helper"}`, helper), 400)
	want(t, p.Do("POST", "/api/servers/abc/players", `{"action":"kick","name":"Steve"}`, helper), 409) // allowed, not running
	want(t, p.Do("POST", "/api/servers/abc/command", `{"command":"say"}`, helper), 403)

	// What a role names is checked.
	want(t, p.Do("PUT", "/api/roles/"+id, `{"name":"Settings","servers":{"abc":["everything"]}}`, admin), 400)
	want(t, p.Do("PUT", "/api/roles/"+id, `{"name":"Settings","manager":"nobody"}`, admin), 400)
}

// A network is all of its servers: a role has to allow each of them.
func TestCustomRolesOnNetworks(t *testing.T) {
	m, a, b := twoWorlds(t)
	p := testPanel(t, m, auth.Access{})
	admin, _, _ := signedIn(t, p.Panel)
	want(t, p.Do("POST", "/api/networks/"+a.ID()+"/worlds", `{"server":"`+b.ID()+`"}`, admin), 204)
	helper := account(t, p, admin, "helper", "none")
	id := roleFor(t, p, admin, "Power", "helper", "", map[string][]string{a.ID(): {"power"}})
	path := "/api/networks/" + a.ID()
	for _, act := range []string{"/start", "/stop", "/restart"} {
		if w := p.Do("POST", path+act, "", helper); !slices.Contains([]int{403, 404}, w.Code) {
			t.Error(act, "with one of two servers:", w.Code, w.Body)
		}
	}
	body := `{"name":"Power","servers":{"` + a.ID() + `":["power"],"` + b.ID() + `":["power"]}}`
	want(t, p.Do("PUT", "/api/roles/"+id, body, admin), 204)
	want(t, p.Do("POST", path+"/stop", "", helper), 204)
	want(t, p.Do("DELETE", path, "", helper), 403)
	want(t, p.Do("DELETE", path+"/worlds/"+b.ID()+"?files=delete", "", helper), 403)
}
