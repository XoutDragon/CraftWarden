package fakes

import (
	"crypto/sha512"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

// PackHost stands in for a place a modpack's files are downloaded from.
type PackHost struct {
	URL   string
	Files map[string][]byte
}

// NewPackHost has nothing on it. It sends a request with ?to= on to there.
func NewPackHost(t *testing.T) *PackHost {
	t.Helper()
	h := &PackHost{Files: map[string][]byte{}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if to := r.URL.Query().Get("to"); to != "" {
			http.Redirect(w, r, to, http.StatusFound)
			return
		}
		b, ok := h.Files[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Write(b)
	}))
	t.Cleanup(srv.Close)
	h.URL = srv.URL
	return h
}

// PackFile is a file a .mrpack lists.
type PackFile struct {
	Path      string            `json:"path"`
	Hashes    map[string]string `json:"hashes"`
	Env       *PackEnv          `json:"env,omitempty"`
	Downloads []string          `json:"downloads"`
	FileSize  int64             `json:"fileSize"`
}

// PackEnv says who needs a file.
type PackEnv struct {
	Client string `json:"client"`
	Server string `json:"server"`
}

// File describes a download the host serves.
func (h *PackHost) File(path, body string) PackFile {
	h.Files["/"+path] = []byte(body)
	sum := sha512.Sum512([]byte(body))
	return PackFile{Path: path, Hashes: map[string]string{"sha512": hex.EncodeToString(sum[:])},
		Downloads: []string{h.URL + "/" + path}, FileSize: int64(len(body))}
}

// FabricDeps is what a pack for Fabric needs.
var FabricDeps = map[string]string{"minecraft": "1.21", "fabric-loader": "0.20.1"}

// Mrpack is a Modrinth modpack that lists these files and holds these entries.
func Mrpack(t *testing.T, deps map[string]string, files []PackFile, entries ...Entry) []byte {
	t.Helper()
	index, err := json.Marshal(map[string]any{"formatVersion": 1, "game": "minecraft", "versionId": "1.0", "name": "Test pack",
		"files": files, "dependencies": deps})
	Must(t, err)
	return ZipOf(t, append([]Entry{{Name: "modrinth.index.json", Content: string(index)}}, entries...)...)
}
