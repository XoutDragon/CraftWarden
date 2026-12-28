package paneltest

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"craftwarden/internal/auth"
	"craftwarden/internal/fakes"
)

// Development is a panel on which plugins are developed, in a folder for
// packages.
type Development struct {
	Panel
	Admin  *http.Cookie
	Folder string
}

// Token makes an AI agent's token, for these servers or for all.
func (d Development) Token(t *testing.T, name string, perms []auth.Permission, servers ...string) (id, token string) {
	t.Helper()
	token, view, err := d.Auth.CreateToken(auth.TokenRequest{Name: name, Permissions: perms, AllServers: len(servers) == 0, Servers: servers},
		func(string) bool { return true })
	fakes.Must(t, err)
	return view.ID, token
}

// Enable turns development on for a token and a server.
func (d Development) Enable(t *testing.T, tokenID, server string) *httptest.ResponseRecorder {
	t.Helper()
	b, err := json.Marshal(map[string]string{"token": tokenID, "server": server, "folder": d.Folder})
	fakes.Must(t, err)
	return d.Do("PUT", "/api/plugins/development", string(b), d.Admin)
}

// Pack puts a package in the folder.
func (d Development) Pack(t *testing.T, file string, manifest any, mode string) {
	t.Helper()
	fakes.Must(t, os.WriteFile(filepath.Join(d.Folder, file), fakes.PluginPackage(t, manifest, mode), 0o600))
}

// Waiting is a build that waits for a person to allow it.
type Waiting struct {
	Plugin, State, SHA256 string
	Granted               []auth.Permission
}

// Pending is the build of this plugin that waits, if one does.
func (d Development) Pending(t *testing.T, id string) Waiting {
	t.Helper()
	w := d.Do("GET", "/api/plugins/development", "", d.Admin)
	Want(t, w, 200)
	var v struct{ Plugins []Waiting }
	fakes.Must(t, json.Unmarshal(w.Body.Bytes(), &v))
	for _, p := range v.Plugins {
		if p.Plugin == id && p.State == "waiting for approval" {
			return p
		}
	}
	return Waiting{}
}

// Answer allows or refuses a build.
func (d Development) Answer(t *testing.T, id, sum string, allow bool) *httptest.ResponseRecorder {
	t.Helper()
	b, _ := json.Marshal(map[string]any{"allow": allow, "sha256": sum})
	return d.Do("POST", "/api/plugins/development/approvals/"+id, string(b), d.Admin)
}
