package main

import (
	"bytes"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"craftwarden/internal/auth"
	"craftwarden/internal/catalog"
	"craftwarden/internal/fakes"
	"craftwarden/internal/platform"
	"craftwarden/internal/server"
)

func TestCurseKeyStaysPrivate(t *testing.T) {
	var logged bytes.Buffer
	log.SetOutput(&logged)
	defer log.SetOutput(os.Stderr)

	m, s, _ := modded(t, platform.KindFabric)
	f := fakes.CurseForge(t, m.Installer)
	p := testPanel(t, m, auth.Access{})
	admin := p.MustSetup(t)
	answers := ""
	do := func(method, path, body string, code int) string {
		t.Helper()
		w := p.Do(method, path, body, admin)
		if w.Code != code {
			t.Fatalf("%s %s: %d %s, want %d", method, path, w.Code, w.Body, code)
		}
		answers += w.Body.String()
		for k, v := range w.Header() {
			answers += k + strings.Join(v, "")
		}
		return w.Body.String()
	}
	content := "/api/servers/" + s.ID() + "/content"

	do("GET", content+"/search?source=curseforge", "", 409)
	do("GET", "/api/modpacks/search?source=curseforge", "", 409)
	do("PUT", "/api/curseforge", `{"key":"wrong"}`, 409)
	for key, says := range map[string]string{
		"01234567-89ab-cdef-0123-456789abcdef": "upload token",
		fakes.CurseKey[:40]:                    "this one is 40 long",
		"$2a$10$" + strings.Repeat("x", 53):    "approved",
	} {
		code := 409
		if says == "upload token" {
			code = 400
		}
		if got := do("PUT", "/api/curseforge", `{"key":"`+key+`"}`, code); !strings.Contains(got, says) {
			t.Errorf("%s: %s", says, got)
		}
	}
	do("PUT", "/api/curseforge", `{"key":"with a\nnewline"}`, 400)
	if got := do("GET", "/api/curseforge", "", 200); !strings.Contains(got, "false") {
		t.Fatal("a refused key was kept: " + got)
	}
	do("PUT", "/api/curseforge", `{"key":" '`+fakes.CurseKey+`\u200b' "}`, 200)
	if got := do("GET", "/api/curseforge", "", 200); !strings.Contains(got, "true") {
		t.Fatal(got)
	}
	saved := m.Installer.Curse.KeyPath
	if info, err := os.Stat(saved); err != nil || info.Mode().Perm()&0o077 != 0 && os.PathSeparator == '/' {
		t.Fatal("the key's file is open to others: ", info.Mode(), err)
	}

	f.Mod(11, catalog.CurseMods, "Alpha")
	f.Jar(11, 1001, "alpha.jar")
	// The download host passes the request on to a host that isn't CurseForge's.
	f.Redirect["/1001"] = f.Elsewhere + "/1001"
	do("GET", content+"/search?source=curseforge&q=alpha", "", 200)
	do("POST", content+"/plan", `{"source":"curseforge","projectId":"11"}`, 200)
	do("POST", content, `{"source":"curseforge","projectId":"11","shown":["1001"]}`, 204)
	waitFor(t, "download", func() bool { return s.View().Job == nil })
	wantFiles(t, s, "alpha.jar")
	do("GET", content, "", 200)

	// Failures, whatever CurseForge puts in them.
	for _, status := range []int{302, 401, 403, 404, 429, 500} {
		f.Broken = status
		w := p.Do("GET", content+"/search?source=curseforge", "", admin)
		if w.Code == 401 || w.Code == 403 || w.Code < 400 {
			t.Errorf("CurseForge %d came out as %d", status, w.Code)
		}
		answers += w.Body.String()
	}
	f.Broken = 0
	m.Installer.Curse.API = "http://127.0.0.1:1" // nobody there
	do("GET", content+"/search?source=curseforge", "", 502)

	audit, err := os.ReadFile(filepath.Join(p.Auth.Dir, "audit.log"))
	must(t, err)
	kept, err := os.ReadFile(filepath.Join(s.Dir, server.ContentRecord))
	must(t, err)
	for name, text := range map[string]string{"an answer": answers, "the log": logged.String(), "the audit log": string(audit),
		"content.json": string(kept), "the console": console(s)} {
		if strings.Contains(text, "TestKey") {
			t.Errorf("the key is in %s", name)
		}
	}
	do("DELETE", "/api/curseforge", "", 200)
	if _, err := os.Stat(saved); !os.IsNotExist(err) {
		t.Error("the key's file is still there")
	}
}
