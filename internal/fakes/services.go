package fakes

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"craftwarden/internal/platform"
)

// Files are what Mojang, Paper and Fabric offer.
type Files struct {
	url       string
	PaperJar  []byte
	paperSum  string
	FabricJar []byte
}

// Services points an installer at stand-ins for Mojang, Paper and Fabric.
func Services(t *testing.T, in *platform.Installer) *Files {
	t.Helper()
	sum := func(b []byte) string { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }
	mojangJar := []byte("minecraft")
	mojangSum := sha1.Sum(mojangJar)
	f := &Files{PaperJar: []byte("paper"), FabricJar: Jar(t)}
	f.paperSum = sum(f.PaperJar)

	mux := http.NewServeMux()
	reply := func(w http.ResponseWriter, v any) { _ = json.NewEncoder(w).Encode(v) }
	mux.HandleFunc("/manifest", func(w http.ResponseWriter, r *http.Request) {
		var versions []map[string]any
		for _, v := range [][2]string{
			{"26.4", "2026-09-01"}, {"26.3", "2026-06-01"}, {"1.21", "2024-06-13"},
			{"1.18.2", "2022-02-28"}, {"1.18.1", "2021-12-10"},
		} {
			versions = append(versions, map[string]any{"id": v[0], "type": "release",
				"releaseTime": v[1] + "T12:00:00+00:00", "url": f.url + "/meta"})
		}
		reply(w, map[string]any{"versions": versions})
	})
	mux.HandleFunc("/meta", func(w http.ResponseWriter, r *http.Request) {
		reply(w, map[string]any{
			"javaVersion": map[string]int{"majorVersion": 25},
			"downloads": map[string]any{"server": map[string]string{
				"url": f.url + "/mojang.jar", "sha1": hex.EncodeToString(mojangSum[:])}},
		})
	})
	mux.HandleFunc("/mojang.jar", func(w http.ResponseWriter, r *http.Request) { w.Write(mojangJar) })

	mux.HandleFunc("/paper", func(w http.ResponseWriter, r *http.Request) {
		reply(w, map[string]any{"versions": map[string][]string{
			"26.4": {"26.4"}, "26.3": {"26.3", "26.3-rc-1"}, "1.21": {"1.21"}, "1.18": {"1.18.2", "1.18.1"},
		}})
	})
	mux.HandleFunc("/paper/versions/{v}/builds", func(w http.ResponseWriter, r *http.Request) {
		build := func(id int, channel string) map[string]any {
			return map[string]any{"id": id, "channel": channel, "downloads": map[string]any{
				"server:default": map[string]any{"url": f.url + "/paper.jar",
					"checksums": map[string]string{"sha256": f.paperSum}}}}
		}
		switch r.PathValue("v") {
		case "26.4": // only test builds so far
			reply(w, []any{build(3, "BETA"), build(2, "ALPHA")})
		case "26.3": // out of order, with a newer test build
			reply(w, []any{build(7, "STABLE"), build(12, "BETA"), build(9, "STABLE")})
		case "1.21", "1.18.2":
			reply(w, []any{build(1, "STABLE")})
		default:
			http.NotFound(w, r)
		}
	})
	mux.HandleFunc("/paper.jar", func(w http.ResponseWriter, r *http.Request) { w.Write(f.PaperJar) })

	mux.HandleFunc("/fabric/game", func(w http.ResponseWriter, r *http.Request) {
		reply(w, []fabricRelease{{"26.4", true}, {"26.4-rc-1", false}, {"1.21", true}, {"1.18.1", true}})
	})
	mux.HandleFunc("/fabric/loader", func(w http.ResponseWriter, r *http.Request) {
		reply(w, []fabricRelease{{"0.21.0", false}, {"0.20.1", true}, {"0.20.0", true}})
	})
	mux.HandleFunc("/fabric/installer", func(w http.ResponseWriter, r *http.Request) {
		reply(w, []fabricRelease{{"2.0.1", true}})
	})
	mux.HandleFunc("/fabric/loader/{game}/0.20.1/2.0.1/server/jar", func(w http.ResponseWriter, r *http.Request) {
		w.Write(f.FabricJar)
	})

	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	f.url = srv.URL
	in.ManifestURL, in.PaperURL, in.FabricURL = srv.URL+"/manifest", srv.URL+"/paper", srv.URL+"/fabric"
	in.EnsureJava = func(context.Context, int, func(string, int)) (string, error) { return "java", nil }
	return f
}

type fabricRelease struct {
	Version string `json:"version"`
	Stable  bool   `json:"stable"`
}

// Loaders points an installer at local NeoForge and Forge repositories.
// bad names installers whose checksum is wrong or absent.
func Loaders(t *testing.T, in *platform.Installer, bad map[string]string) {
	t.Helper()
	Services(t, in)
	mux := http.NewServeMux()
	metadata := func(versions ...string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprint(w, "<metadata><versioning><versions>")
			for _, v := range versions {
				fmt.Fprintf(w, "<version>%s</version>", v)
			}
			fmt.Fprint(w, "</versions></versioning></metadata>")
		}
	}
	mux.HandleFunc("/neoforge/maven-metadata.xml", metadata(
		"0.25w14craftmine.3-beta", "21.0.9-beta", "21.0.10-beta", "26.3.0.2", "26.3.0.11", "26.3.0.12-beta",
		"26.4.0.0-alpha.1+snapshot-1", "26.4.0.5-beta"))
	mux.HandleFunc("/forge/maven-metadata.xml", metadata(
		"1.21-51.0.9", "1.21-51.0.33", "1.18.2-40.3.0", "1.18.1-39.1.0", "26.4-67.0.8", "1.7.10-10.13.4.1614-1.7.10"))
	installer := func(lib string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			name, isSum := strings.CutSuffix(r.URL.Path, ".sha256")
			if !isSum {
				w.Write([]byte(lib))
				return
			}
			sum := sha256.Sum256([]byte(lib))
			switch bad[filepath.Base(name)] {
			case "missing":
				http.NotFound(w, r)
			case "wrong":
				sum[0]++
				fallthrough
			default:
				fmt.Fprint(w, hex.EncodeToString(sum[:]))
			}
		}
	}
	mux.HandleFunc("/neoforge/21.0.10-beta/", installer("net/neoforged/neoforge/21.0.10-beta"))
	mux.HandleFunc("/neoforge/26.3.0.2/", installer("net/neoforged/neoforge/26.3.0.2"))
	mux.HandleFunc("/neoforge/26.3.0.11/", installer("net/neoforged/neoforge/26.3.0.11"))
	mux.HandleFunc("/forge/1.21-51.0.33/", installer("net/minecraftforge/forge/1.21-51.0.33"))
	mux.HandleFunc("/forge/1.18.2-40.3.0/", installer("net/minecraftforge/forge/1.18.2-40.3.0"))
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	in.NeoForgeURL, in.ForgeURL = srv.URL+"/neoforge", srv.URL+"/forge"
	in.EnsureJava = func(context.Context, int, func(string, int)) (string, error) { return os.Executable() }
}

// Jar is a jar with nothing in it.
func Jar(t *testing.T) []byte {
	t.Helper()
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	f, err := z.Create("META-INF/MANIFEST.MF")
	Must(t, err)
	_, err = f.Write([]byte("Manifest-Version: 1.0\n"))
	Must(t, err)
	Must(t, z.Close())
	return b.Bytes()
}

// Transport answers requests in place of the network.
type Transport func(*http.Request) (*http.Response, error)

func (f Transport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
