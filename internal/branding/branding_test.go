package branding

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"hash/crc32"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"craftwarden/internal/auth"
	"craftwarden/internal/fakes"
	"craftwarden/internal/paneltest"
	"craftwarden/internal/webapi"
)

// testPanel is a panel with nothing but accounts and its looks.
func testPanel(t *testing.T, data string) paneltest.Panel {
	t.Helper()
	accounts := paneltest.Accounts(t, data)
	a := webapi.New(accounts, auth.Access{}, fstest.MapFS{})
	Routes(a, New(filepath.Join(accounts.Dir, "branding")))
	return paneltest.Panel{API: a}
}

func look(t *testing.T, p paneltest.Panel) (v view) {
	t.Helper()
	w := p.Do("GET", "/api/branding", "", nil)
	paneltest.Want(t, w, 200)
	fakes.Must(t, json.Unmarshal(w.Body.Bytes(), &v))
	return v
}

func TestName(t *testing.T) {
	data := t.TempDir()
	p := testPanel(t, data)
	admin, operator, _ := paneltest.SignedIn(t, p)
	if v := look(t, p); v != (view{Name: "CraftWarden"}) {
		t.Fatalf("a new panel is %+v", v)
	}
	paneltest.Want(t, p.Do("PATCH", "/api/branding", `{"name":"Mine"}`, operator), 403)
	paneltest.Want(t, p.Do("PATCH", "/api/branding", `{"name":"Mine"}`, nil), 401)
	for _, bad := range []string{strings.Repeat("a", 33), `a\nb`, `a\u202eb`, `a\u0000`} {
		paneltest.Want(t, p.Do("PATCH", "/api/branding", `{"name":"`+bad+`"}`, admin), 400)
	}
	paneltest.Want(t, p.Do("PATCH", "/api/branding", `{"name":"  Блоки 👩‍🌾 <b>  "}`, admin), 200)
	const name = "Блоки 👩‍🌾 <b>"
	if v := look(t, p); v.Name != name {
		t.Errorf("the name is %q", v.Name)
	}
	if v := look(t, testPanel(t, data)); v.Name != name {
		t.Errorf("after a restart the name is %q", v.Name)
	}
	paneltest.Want(t, p.Do("PATCH", "/api/branding", `{"name":""}`, admin), 200)
	if v := look(t, p); v.Name != DefaultName {
		t.Errorf("without a name it is %q", v.Name)
	}

	fakes.Must(t, os.WriteFile(filepath.Join(data, "panel", "branding", "branding.json"), []byte("{"), 0o600))
	if v := look(t, testPanel(t, data)); v.Name != DefaultName {
		t.Errorf("with a damaged file it is %q", v.Name)
	}
}

// hugePNG says it is far larger than it is.
func hugePNG(t *testing.T) string {
	b := []byte(fakes.PNG(t, 8, 8))
	binary.BigEndian.PutUint32(b[16:], 60000)
	binary.BigEndian.PutUint32(b[20:], 60000)
	binary.BigEndian.PutUint32(b[29:], crc32.ChecksumIEEE(b[12:29]))
	return string(b)
}

func TestPictures(t *testing.T) {
	data := t.TempDir()
	p := testPanel(t, data)
	admin, operator, viewer := paneltest.SignedIn(t, p)
	pngs, jpegs := fakes.PNG(t, 300, 80), fakes.JPEG(t, 192, 108)
	// A comment and a location are the first things in many a photo.
	const secret = "<script>taken at home</script>"
	tagged := jpegs[:2] + "\xff\xe1\x00" + string(rune(len(secret)+2)) + secret + jpegs[2:]

	for _, c := range []struct {
		path, good, kind string
		stamp            func(view) string
		bad              []string
	}{
		{"/api/branding/logo", pngs + secret, "image/png", func(v view) string { return v.Logo },
			[]string{jpegs, pngs[:len(pngs)-30], fakes.PNG(t, 513, 10), hugePNG(t), strings.Repeat("x", 3<<20)}},
		{"/api/branding/background", tagged + secret, "image/jpeg", func(v view) string { return v.Background },
			[]string{pngs, jpegs[:len(jpegs)/2], fakes.JPEG(t, 10, 2561), strings.Repeat("x", 9<<20)}},
	} {
		paneltest.Want(t, p.Do("GET", c.path, "", nil), 404)
		for _, cookie := range []*http.Cookie{operator, viewer} {
			paneltest.Want(t, p.Do("PUT", c.path, c.good, cookie), 403)
			paneltest.Want(t, p.Do("DELETE", c.path, "", cookie), 403)
		}
		paneltest.Want(t, p.Do("PUT", c.path, c.good, nil), 401)
		for _, bad := range append(c.bad, "", "GIF89a", `<svg xmlns="http://www.w3.org/2000/svg" onload="alert(1)"/>`, "<html>") {
			paneltest.Want(t, p.Do("PUT", c.path, bad, admin), 400)
		}
		if s := c.stamp(look(t, p)); s != "" {
			t.Errorf("%s: a refused picture was kept as %q", c.path, s)
		}

		paneltest.Want(t, p.Do("PUT", c.path, c.good, admin), 200)
		first := c.stamp(look(t, p))
		if first == "" {
			t.Errorf("%s: no stamp", c.path)
		}
		// Shown before anyone signs in, as nothing but a picture.
		w := p.Do("GET", c.path, "", nil)
		paneltest.Want(t, w, 200)
		h := w.Header()
		if h.Get("Content-Type") != c.kind || h.Get("X-Content-Type-Options") != "nosniff" {
			t.Errorf("%s: %v", c.path, h)
		}
		if bytes.Contains(w.Body.Bytes(), []byte("script")) {
			t.Errorf("%s: kept what was hidden in the file", c.path)
		}
		// One that is refused later leaves it alone.
		paneltest.Want(t, p.Do("PUT", c.path, "GIF89a", admin), 400)
		if c.stamp(look(t, p)) != first || c.stamp(look(t, testPanel(t, data))) != first {
			t.Errorf("%s: the stamp changed", c.path)
		}
		for range 2 {
			paneltest.Want(t, p.Do("DELETE", c.path, "", admin), 200)
		}
		paneltest.Want(t, p.Do("GET", c.path, "", nil), 404)
	}
}

// A link put in the picture's place shows nothing of the file it leads to.
func TestPictureIsNoLink(t *testing.T) {
	data := t.TempDir()
	p := testPanel(t, data)
	dir := filepath.Join(data, "panel", "branding")
	fakes.Must(t, os.MkdirAll(dir, 0o700))
	if err := os.Symlink(p.Auth.UsersPath(), filepath.Join(dir, "logo.png")); err != nil {
		t.Skip("no links here:", err)
	}
	paneltest.Want(t, p.Do("GET", "/api/branding/logo", "", nil), 404)
	if v := look(t, p); v.Logo != "" {
		t.Error("the link is listed as a picture")
	}
}
