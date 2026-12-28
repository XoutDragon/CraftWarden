package fakes

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"craftwarden/internal/platform"
)

// Bedrock is what Mojang offers for download.
type Bedrock struct {
	Version atomic.Value // string
	Fail    atomic.Bool
}

// Mojang points an installer at a stand-in for Mojang's Bedrock downloads.
func Mojang(t *testing.T, in *platform.Installer) *Bedrock {
	t.Helper()
	f := &Bedrock{}
	f.Version.Store("1.26.71.1")
	var address string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		version := f.Version.Load().(string)
		switch {
		case r.URL.Path == "/links":
			json.NewEncoder(w).Encode(map[string]any{"result": map[string]any{"links": []map[string]string{
				{"downloadType": "serverBedrockWindows", "downloadUrl": address + "/win/bedrock-server-" + version + ".zip"},
				{"downloadType": "serverBedrockLinux", "downloadUrl": address + "/linux/bedrock-server-" + version + ".zip"},
			}}})
		case f.Fail.Load():
			http.Error(w, "gone", http.StatusNotFound)
		case strings.HasPrefix(r.URL.Path, "/linux/"):
			w.Write(Zip(t, map[string]string{
				"bedrock_server":              "program " + version,
				"server.properties":           "# Mojang's notes\r\nserver-name=Dedicated Server\r\nserver-port=19132\r\nallow-list=true\r\nlevel-name=Bedrock level\r\nsetting-of-" + version + "=1\r\n",
				"allowlist.json":              "[]",
				"permissions.json":            "[]",
				"behavior_packs/a/pack.json":  version,
				"bedrock_server_how_to.html":  "how",
				"config/default/settings.txt": "x",
			}))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	address = srv.URL
	in.GOOS, in.GOARCH = "linux", "amd64"
	in.BedrockURL = srv.URL + "/links"
	in.BedrockAllowed = func(u *url.URL) bool { return "http://"+u.Host == srv.URL }
	return f
}

// Entry is a file of a zip that is not made the usual way.
type Entry struct {
	Name, Content string
	Mode          fs.FileMode
}

// Zip holds these files, by name. Mojang's download has no top folder.
func Zip(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	for _, name := range slices.Sorted(maps.Keys(files)) {
		f, err := z.Create(name)
		Must(t, err)
		_, err = f.Write([]byte(files[name]))
		Must(t, err)
	}
	Must(t, z.Close())
	return b.Bytes()
}

// ZipOf is a zip of these entries, which need not be good ones.
func ZipOf(t *testing.T, entries ...Entry) []byte {
	t.Helper()
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	for _, e := range entries {
		h := &zip.FileHeader{Name: e.Name, Method: zip.Deflate}
		if e.Mode != 0 {
			h.SetMode(e.Mode)
		}
		w, err := z.CreateHeader(h)
		Must(t, err)
		_, err = io.WriteString(w, e.Content)
		Must(t, err)
	}
	Must(t, z.Close())
	return b.Bytes()
}
