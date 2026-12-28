package fakes

import (
	"crypto/sha512"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"craftwarden/internal/catalog"
	"craftwarden/internal/platform"
)

// ModSite stands in for Modrinth's API and, on its own address, its CDN.
type ModSite struct {
	t        *testing.T
	CDN      string
	Mu       sync.Mutex
	Versions map[string]*catalog.Version // by version id
	Files    map[string][]byte           // by path on the CDN
	Redirect map[string]string           // CDN path to where it sends the caller
	Projects map[string]catalog.Project  // by id, for those that need more than a name
}

// Add publishes a version of a project. deps are "kind:project".
func (f *ModSite) Add(project, number, kind string, deps ...string) *catalog.Version {
	f.Mu.Lock()
	defer f.Mu.Unlock()
	body := append(Jar(f.t), []byte(project+number)...)
	name := project + "-" + number + ".jar"
	sum := sha512.Sum512(body)
	file := catalog.File{URL: f.CDN + "/" + name, Filename: name, Primary: true, Size: int64(len(body))}
	file.Hashes.SHA512 = hex.EncodeToString(sum[:])
	v := &catalog.Version{ID: project + "-" + number, ProjectID: project, Number: number, Type: kind,
		Published:    time.Date(2026, 1, len(f.Versions)+1, 0, 0, 0, 0, time.UTC),
		GameVersions: []string{"1.21"}, Loaders: []string{"fabric", "paper"}, Files: []catalog.File{file}}
	for _, d := range deps {
		kind, on, _ := strings.Cut(d, ":")
		v.Dependencies = append(v.Dependencies, catalog.Dependency{Type: kind, ProjectID: on})
	}
	f.Versions[v.ID] = v
	f.Files["/"+name] = body
	return v
}

// Publish adds a project for these loaders and game version.
func (f *ModSite) Publish(project, game string, loaders ...string) {
	v := f.Add(project, "1.0-"+game, "release")
	v.GameVersions, v.Loaders = []string{game}, loaders
}

// AddDatapack publishes a version of a project's datapack that is this file.
func (f *ModSite) AddDatapack(project, number, file string, body []byte) *catalog.Version {
	v := f.Add(project, number, "release")
	f.Mu.Lock()
	defer f.Mu.Unlock()
	sum := sha512.Sum512(body)
	is := &v.Files[0]
	is.URL, is.Filename, is.Size, is.Hashes.SHA512 = f.CDN+"/"+url.PathEscape(file), file, int64(len(body)), hex.EncodeToString(sum[:])
	v.Loaders = []string{"datapack"}
	f.Files["/"+file] = body
	return v
}

// Modrinth has the installer use a pretend Modrinth with nothing on it.
func Modrinth(t *testing.T, in *platform.Installer) *ModSite {
	t.Helper()
	f := &ModSite{t: t, Versions: map[string]*catalog.Version{}, Files: map[string][]byte{}, Redirect: map[string]string{}, Projects: map[string]catalog.Project{}}
	cdn := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.Mu.Lock()
		defer f.Mu.Unlock()
		if to := f.Redirect[r.URL.Path]; to != "" {
			http.Redirect(w, r, to, http.StatusFound)
			return
		}
		w.Write(f.Files[r.URL.Path])
	}))
	t.Cleanup(cdn.Close)
	f.CDN = cdn.URL

	reply := func(w http.ResponseWriter, v any) { _ = json.NewEncoder(w).Encode(v) }
	project := func(id string) catalog.Project {
		if p, ok := f.Projects[id]; ok {
			return p
		}
		return catalog.Project{ID: id, Slug: id, Title: strings.ToUpper(id), ClientSide: "optional", ServerSide: "required"}
	}
	has := func(id string) bool {
		for _, v := range f.Versions {
			if v.ProjectID == id {
				return true
			}
		}
		return false
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/project/{id}", func(w http.ResponseWriter, r *http.Request) {
		f.Mu.Lock()
		defer f.Mu.Unlock()
		if !has(r.PathValue("id")) {
			http.NotFound(w, r)
			return
		}
		reply(w, project(r.PathValue("id")))
	})
	mux.HandleFunc("/projects", func(w http.ResponseWriter, r *http.Request) {
		var ids []string
		_ = json.Unmarshal([]byte(r.URL.Query().Get("ids")), &ids)
		out := []catalog.Project{}
		f.Mu.Lock()
		defer f.Mu.Unlock()
		for _, id := range ids {
			out = append(out, project(id))
		}
		reply(w, out)
	})
	mux.HandleFunc("/project/{id}/version", func(w http.ResponseWriter, r *http.Request) {
		f.Mu.Lock()
		defer f.Mu.Unlock()
		out := []*catalog.Version{}
		for _, v := range f.Versions {
			if v.ProjectID == r.PathValue("id") {
				out = append(out, v)
			}
		}
		reply(w, out)
	})
	mux.HandleFunc("/version/{id}", func(w http.ResponseWriter, r *http.Request) {
		f.Mu.Lock()
		defer f.Mu.Unlock()
		if v := f.Versions[r.PathValue("id")]; v != nil {
			reply(w, v)
			return
		}
		http.NotFound(w, r)
	})
	mux.HandleFunc("POST /version_files", func(w http.ResponseWriter, r *http.Request) {
		f.Mu.Lock()
		defer f.Mu.Unlock()
		var in struct {
			Hashes []string `json:"hashes"`
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		out := map[string]*catalog.Version{}
		for _, v := range f.Versions {
			if slices.Contains(in.Hashes, v.Files[0].Hashes.SHA512) {
				out[v.Files[0].Hashes.SHA512] = v
			}
		}
		reply(w, out)
	})
	mux.HandleFunc("/search", func(w http.ResponseWriter, r *http.Request) {
		reply(w, catalog.Results{Total: 1, Limit: 20, Hits: []catalog.Hit{{ProjectID: "a", Title: "A", Description: r.URL.Query().Get("facets")}}})
	})
	api := httptest.NewServer(mux)
	t.Cleanup(api.Close)
	in.Modrinth.API, in.Modrinth.CDN = api.URL, cdn.URL
	return f
}
