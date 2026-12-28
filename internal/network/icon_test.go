package network

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"craftwarden/internal/auth"
	"craftwarden/internal/fakes"
	"craftwarden/internal/paneltest"
)

func TestPictures(t *testing.T) {
	m, a, b := twoWorlds(t)
	linkable(t, m.Manager, "ccc", "Alone", "paper", "1.21.8")
	link(t, m, a, b)
	p := testPanel(t, m)
	admin, operator, viewer := paneltest.SignedIn(t, p.Panel)
	good := fakes.PNG(t, 64, 64)

	for _, path := range []string{"/api/servers/bbb/icon", "/api/networks/aaa/icon"} {
		want(t, p.Do("GET", path, "", viewer), 404)
		want(t, p.Do("PUT", path, good, operator), 403)
		want(t, p.Do("DELETE", path, "", operator), 403)
		for _, bad := range []string{"", "GIF89a", good[:len(good)-30], fakes.PNG(t, 64, 32), fakes.PNG(t, 1024, 1024), fakes.PNG(t, 16, 16)} {
			want(t, p.Do("PUT", path, bad, admin), 400)
		}
		want(t, p.Do("GET", path, "", viewer), 404)
		// What follows the picture in the file is not kept.
		want(t, p.Do("PUT", path, good+"<script>", admin), 204)
		w := p.Do("GET", path, "", viewer)
		want(t, w, 200)
		if w.Header().Get("Content-Type") != "image/png" || bytes.Contains(w.Body.Bytes(), []byte("<script>")) {
			t.Errorf("%s: %v", path, w.Header())
		}
		want(t, p.Do("GET", path, "", nil), 401)
	}
	want(t, p.Do("PUT", "/api/servers/bbb/icon", strings.Repeat("x", 2<<20), admin), 400)
	want(t, p.Do("PUT", "/api/servers/bbb/icon", fakes.PNG(t, 128, 128), admin), 400) // Minecraft would not show it
	want(t, p.Do("PUT", "/api/networks/aaa/icon", fakes.PNG(t, 256, 256), admin), 204)
	want(t, p.Do("PUT", "/api/networks/ccc/icon", good, admin), 409)
	want(t, p.Do("GET", "/api/networks/nope/icon", "", admin), 404)
	if _, err := os.Stat(filepath.Join(b.FilesDir(), "server-icon.png")); err != nil {
		t.Error(err)
	}

	// Someone who may see only one server learns of no other picture.
	all, one := auth.Principal{}, auth.Principal{Servers: []string{"ccc"}}
	if s, n := m.Icons(all), m.networks.Icons(all); s["bbb"] == "" || len(s) != 1 || n["aaa"] == "" || len(n) != 1 {
		t.Errorf("servers %v, networks %v", s, n)
	}
	if s, n := m.Icons(one), m.networks.Icons(one); len(s)+len(n) > 0 {
		t.Errorf("servers %v, networks %v", s, n)
	}

	for _, path := range []string{"/api/servers/bbb/icon", "/api/networks/aaa/icon"} {
		for range 2 {
			want(t, p.Do("DELETE", path, "", admin), 204)
		}
		want(t, p.Do("GET", path, "", viewer), 404)
	}
}
