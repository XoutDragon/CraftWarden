package webapi

import (
	"compress/gzip"
	"io"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
)

func TestStatic(t *testing.T) {
	page := strings.Repeat("<p>hello</p>", 100)
	h := static(fstest.MapFS{
		"index.html": {Data: []byte(page)}, "a/tiny.svg": {Data: []byte("<svg/>")},
	})
	get := func(path string, headers ...string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", path, nil)
		for i := 0; i < len(headers); i += 2 {
			r.Header.Set(headers[i], headers[i+1])
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}

	plain := get("/")
	if plain.Code != 200 || plain.Body.String() != page || plain.Header().Get("Content-Encoding") != "" {
		t.Errorf("plain page: %d %q", plain.Code, plain.Header())
	}
	small := get("/", "Accept-Encoding", "br, gzip")
	z, err := gzip.NewReader(small.Body)
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := io.ReadAll(z); string(got) != page {
		t.Error("the packed page is not the page")
	}
	if small.Header().Get("Content-Type") != "text/html; charset=utf-8" {
		t.Errorf("type is %q", small.Header().Get("Content-Type"))
	}
	if get("/", "Accept-Encoding", "gzip;q=0").Header().Get("Content-Encoding") != "" {
		t.Error("packed although refused")
	}

	tag := small.Header().Get("ETag")
	if tag == "" || tag == plain.Header().Get("ETag") {
		t.Errorf("tags are %q and %q", tag, plain.Header().Get("ETag"))
	}
	again := get("/", "Accept-Encoding", "gzip", "If-None-Match", tag)
	if again.Code != 304 || again.Body.Len() != 0 {
		t.Errorf("unchanged page: %d with %d bytes", again.Code, again.Body.Len())
	}

	if w := get("/a/tiny.svg", "Accept-Encoding", "gzip"); w.Body.String() != "<svg/>" || w.Header().Get("Content-Type") != "image/svg+xml" {
		t.Errorf("picture: %q as %q", w.Body.String(), w.Header().Get("Content-Type"))
	}
	for _, path := range []string{"/a", "/a/", "/none", "/../index.html"} {
		if w := get(path); w.Code != 404 {
			t.Errorf("%s: %d", path, w.Code)
		}
	}
}
