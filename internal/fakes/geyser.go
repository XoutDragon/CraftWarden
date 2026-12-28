package fakes

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"craftwarden/internal/platform"
)

// Geyser stands in for GeyserMC's download service. With damaged set, the
// files don't match their checksums.
func Geyser(t *testing.T, in *platform.Installer, damaged *bool) {
	t.Helper()
	names := map[string]map[string]string{
		"geyser":    {"spigot": "Geyser-Spigot.jar", "fabric": "Geyser-Fabric.jar", "neoforge": "Geyser-NeoForge.jar"},
		"floodgate": {"spigot": "floodgate-spigot.jar"},
	}
	body := func(project, platform string) []byte { return append(Jar(t), []byte(project+platform)...) }
	mux := http.NewServeMux()
	mux.HandleFunc("/{project}/versions/latest/builds/latest", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/"+r.PathValue("project")+"/versions/2.13.0/builds/7", http.StatusFound)
	})
	mux.HandleFunc("/{project}/versions/2.13.0/builds/7", func(w http.ResponseWriter, r *http.Request) {
		downloads := map[string]any{}
		for platform, name := range names[r.PathValue("project")] {
			sum := sha256.Sum256(body(r.PathValue("project"), platform))
			downloads[platform] = map[string]string{"name": name, "sha256": hex.EncodeToString(sum[:])}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"version": "2.13.0", "build": 7, "downloads": downloads})
	})
	mux.HandleFunc("/{project}/versions/2.13.0/builds/7/downloads/{platform}", func(w http.ResponseWriter, r *http.Request) {
		b := body(r.PathValue("project"), r.PathValue("platform"))
		if damaged != nil && *damaged {
			b = append(b, 0)
		}
		w.Write(b)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	in.GeyserURL = srv.URL
}

// Datapack is a zip of these files, each of which would do as pack.mcmeta.
func Datapack(t *testing.T, files ...string) *bytes.Reader {
	t.Helper()
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	for _, name := range files {
		f, err := z.Create(name)
		Must(t, err)
		_, err = f.Write([]byte(`{"pack":{"description":[{"text":"§aMore "},{"text":"trees"}]}}`))
		Must(t, err)
	}
	Must(t, z.Close())
	return bytes.NewReader(b.Bytes())
}
