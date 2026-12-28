package fakes

import (
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"

	"craftwarden/internal/catalog"
	"craftwarden/internal/platform"
)

// CurseKey is the key the pretend CurseForge accepts.
const CurseKey = "$2a$10$TestKeyThatMustNeverBeSeenAnywhere0123456789abcdefghij"

// CurseSite stands in for CurseForge's API and, on another address, its
// download host. Elsewhere is a host that is not CurseForge's.
type CurseSite struct {
	t              *testing.T
	CDN, Elsewhere string
	Mu             sync.Mutex
	mods           map[int64]*catalog.CurseMod
	Files          map[int64]*catalog.CurseFile
	Bodies         map[string][]byte // by path on the download host
	Redirect       map[string]string
	leaked         []string // keys seen by a host that should not see them
	Broken         int      // answer the API with this status
}

// Mod adds a project.
func (f *CurseSite) Mod(id int64, class int, name string) *catalog.CurseMod {
	f.Mu.Lock()
	defer f.Mu.Unlock()
	m := &catalog.CurseMod{ID: id, GameID: 432, Name: name, Slug: strings.ToLower(name), ClassID: class}
	m.Links.Website = "https://www.curseforge.com/minecraft/mc-mods/" + m.Slug
	f.mods[id] = m
	return m
}

// Put publishes a file of a project. needs are project ids.
func (f *CurseSite) Put(project, id int64, name string, body []byte, needs ...int64) *catalog.CurseFile {
	f.Mu.Lock()
	defer f.Mu.Unlock()
	sum := sha1.Sum(body)
	file := &catalog.CurseFile{ID: id, ModID: project, DisplayName: name, FileName: name, ReleaseType: 1,
		FileLength: int64(len(body)), URL: f.CDN + "/" + strconv.FormatInt(id, 10), GameVersions: []string{"1.21", "Fabric"}}
	file.FileDate = file.FileDate.AddDate(2000, 0, int(id%1000))
	file.Hashes = append(file.Hashes, struct {
		Value string `json:"value"`
		Algo  int    `json:"algo"`
	}{hex.EncodeToString(sum[:]), 1})
	for _, n := range needs {
		file.Dependencies = append(file.Dependencies, struct {
			ModID    int64 `json:"modId"`
			Relation int   `json:"relationType"`
		}{n, 3})
	}
	f.Files[id] = file
	f.Bodies["/"+strconv.FormatInt(id, 10)] = body
	return file
}

// Jar publishes a file that is a jar, and is what is in it.
func (f *CurseSite) Jar(project, id int64, name string, needs ...int64) []byte {
	body := append(Jar(f.t), name...)
	f.Put(project, id, name, body, needs...)
	return body
}

// Block makes a file one CurseForge will not send.
func (f *CurseSite) Block(id int64) {
	f.Mu.Lock()
	defer f.Mu.Unlock()
	f.Files[id].URL = ""
}

// CurseForge has the installer use a pretend CurseForge, which wants CurseKey.
func CurseForge(t *testing.T, in *platform.Installer) *CurseSite {
	t.Helper()
	f := &CurseSite{t: t, mods: map[int64]*catalog.CurseMod{}, Files: map[int64]*catalog.CurseFile{}, Bodies: map[string][]byte{}, Redirect: map[string]string{}}
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.Mu.Lock()
		defer f.Mu.Unlock()
		if got := r.Header.Get("x-api-key"); got != "" || strings.Contains(r.URL.String(), "TestKey") {
			f.leaked = append(f.leaked, r.URL.String())
		}
		w.Write(f.Bodies[r.URL.Path])
	}))
	t.Cleanup(other.Close)
	f.Elsewhere = other.URL

	// CurseForge's hosts want the key in the header and nowhere else.
	keyed := func(w http.ResponseWriter, r *http.Request) bool {
		if strings.Contains(r.URL.String(), "TestKey") {
			f.leaked = append(f.leaked, "in an address: "+r.URL.String())
		}
		if r.Header.Get("x-api-key") != CurseKey {
			w.WriteHeader(http.StatusForbidden)
			io.WriteString(w, "Forbidden: API Key missing or invalid")
			return false
		}
		return true
	}
	cdn := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.Mu.Lock()
		defer f.Mu.Unlock()
		if !keyed(w, r) {
			return
		}
		if to := f.Redirect[r.URL.Path]; to != "" {
			http.Redirect(w, r, to, http.StatusFound)
			return
		}
		w.Write(f.Bodies[r.URL.Path])
	}))
	t.Cleanup(cdn.Close)
	f.CDN = cdn.URL

	reply := func(w http.ResponseWriter, v any) { _ = json.NewEncoder(w).Encode(map[string]any{"data": v}) }
	num := func(s string) int64 { n, _ := strconv.ParseInt(s, 10, 64); return n }
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/mods/search", func(w http.ResponseWriter, r *http.Request) {
		out := []*catalog.CurseMod{}
		for _, m := range f.mods {
			if strconv.Itoa(m.ClassID) == r.URL.Query().Get("classId") {
				out = append(out, m)
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": out, "pagination": catalog.CursePage{Total: len(out)}})
	})
	mux.HandleFunc("GET /v1/mods/{id}", func(w http.ResponseWriter, r *http.Request) {
		if m := f.mods[num(r.PathValue("id"))]; m != nil {
			reply(w, m)
			return
		}
		http.NotFound(w, r)
	})
	mux.HandleFunc("GET /v1/mods/{id}/files", func(w http.ResponseWriter, r *http.Request) {
		out := []*catalog.CurseFile{}
		for _, file := range f.Files {
			if file.ModID == num(r.PathValue("id")) {
				out = append(out, file)
			}
		}
		reply(w, out)
	})
	mux.HandleFunc("POST /v1/mods/files", func(w http.ResponseWriter, r *http.Request) {
		var in struct{ FileIDs []int64 }
		_ = json.NewDecoder(r.Body).Decode(&in)
		out := []*catalog.CurseFile{}
		for _, id := range in.FileIDs {
			if file := f.Files[id]; file != nil {
				out = append(out, file)
			}
		}
		reply(w, out)
	})
	mux.HandleFunc("POST /v1/mods", func(w http.ResponseWriter, r *http.Request) {
		var in struct{ ModIDs []int64 }
		_ = json.NewDecoder(r.Body).Decode(&in)
		out := []*catalog.CurseMod{}
		for _, id := range in.ModIDs {
			if m := f.mods[id]; m != nil {
				out = append(out, m)
			}
		}
		reply(w, out)
	})
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.Mu.Lock()
		defer f.Mu.Unlock()
		if !keyed(w, r) {
			return
		}
		if f.Broken != 0 {
			w.Header().Set("Location", f.Elsewhere+"/x")
			w.WriteHeader(f.Broken)
			io.WriteString(w, "your key is "+CurseKey) // none of this may be passed on
			return
		}
		mux.ServeHTTP(w, r)
	}))
	t.Cleanup(api.Close)

	cf := in.Curse
	cf.API, cf.Scheme, cf.Suffix = api.URL, "http", ""
	cf.Hosts = []string{strings.TrimPrefix(api.URL, "http://"), strings.TrimPrefix(cdn.URL, "http://")}
	t.Cleanup(func() {
		f.Mu.Lock()
		defer f.Mu.Unlock()
		if len(f.leaked) > 0 {
			t.Errorf("the key was sent where it must not go: %q", f.leaked)
		}
	})
	return f
}

// KeyedCurseForge is that with its key already saved in the panel.
func KeyedCurseForge(t *testing.T, in *platform.Installer) *CurseSite {
	t.Helper()
	f := CurseForge(t, in)
	Must(t, in.Curse.SetKey(t.Context(), CurseKey))
	return f
}
