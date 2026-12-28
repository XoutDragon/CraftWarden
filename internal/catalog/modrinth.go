package catalog

import (
	"bytes"
	"context"
	"crypto/sha512"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"craftwarden/internal/apierr"
)

// Modrinth talks to Modrinth's API and fetches files from its CDN.
type Modrinth struct {
	API string // where the API is
	CDN string // the only place files may come from

	Client *http.Client
	files  Downloads // downloads that can't be redirected off the CDN

	mu        sync.Mutex
	remaining int       // requests left in this window, as Modrinth last said
	resetAt   time.Time // when the window starts over
	failedAt  time.Time // when it last gave no answer; zero once it has again
}

const (
	maxModrinthReply = 16 << 20
	MaxContentFile   = 512 << 20
	rateReserve      = 30 // requests left at which we start to slow down
)

func NewModrinth() *Modrinth {
	m := &Modrinth{
		API:       "https://api.modrinth.com/v2",
		CDN:       "https://cdn.modrinth.com",
		Client:    &http.Client{},
		remaining: 300,
	}
	m.files = Downloads{Client: &http.Client{CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) >= 5 {
			return errors.New("too many redirects")
		}
		if !m.FromCDN(req.URL) {
			return fmt.Errorf("the download was redirected to %s, which is not Modrinth", req.URL.Host)
		}
		return nil
	}}}
	return m
}

type Dependency struct {
	VersionID string `json:"version_id"`
	ProjectID string `json:"project_id"`
	FileName  string `json:"file_name"`
	Type      string `json:"dependency_type"` // required, optional, incompatible, embedded
}

type File struct {
	Hashes struct {
		SHA512 string `json:"sha512"`
		SHA1   string `json:"sha1"`
	} `json:"hashes"`
	URL      string `json:"url"`
	Filename string `json:"filename"`
	Primary  bool   `json:"primary"`
	Size     int64  `json:"size"`
	Kind     string `json:"file_type"` // empty for the thing itself, or such as required-resource-pack
}

type Version struct {
	ID           string       `json:"id"`
	ProjectID    string       `json:"project_id"`
	Number       string       `json:"version_number"`
	Type         string       `json:"version_type"` // release, beta, alpha
	Published    time.Time    `json:"date_published"`
	GameVersions []string     `json:"game_versions"`
	Loaders      []string     `json:"loaders"`
	Files        []File       `json:"files"`
	Dependencies []Dependency `json:"dependencies"`
}

type Project struct {
	ID         string   `json:"id"`
	Slug       string   `json:"slug"`
	Title      string   `json:"title"`
	ClientSide string   `json:"client_side"`
	ServerSide string   `json:"server_side"`
	Icon       string   `json:"icon_url"` // see Picture
	Categories []string `json:"categories"`

	Page   string `json:"-"` // for people; only set by CurseForge
	ByHand bool   `json:"-"` // the author allows no download for us
}

type Hit struct {
	ProjectID   string `json:"project_id"`
	Slug        string `json:"slug"`
	Title       string `json:"title"`
	Description string `json:"description"`
	Author      string `json:"author"`
	Downloads   int64  `json:"downloads"`
	ClientSide  string `json:"client_side"`
	ServerSide  string `json:"server_side"`
	Icon        string `json:"icon_url"` // see Picture
}

type Results struct {
	Hits   []Hit `json:"hits"`
	Offset int   `json:"offset"`
	Limit  int   `json:"limit"`
	Total  int   `json:"total_hits"`
}

// pace waits when few requests are left, so we don't run into the limit.
func (m *Modrinth) pace(ctx context.Context) error {
	m.mu.Lock()
	var wait time.Duration
	if left := time.Until(m.resetAt); left > 0 && m.remaining < rateReserve {
		// Spread what is left over the rest of the window.
		wait = left / time.Duration(max(m.remaining, 0)+1)
		m.remaining--
	}
	m.mu.Unlock()
	if wait <= 0 {
		return nil
	}
	select {
	case <-time.After(wait):
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (m *Modrinth) note(h http.Header) {
	remaining, err1 := strconv.Atoi(h.Get("X-Ratelimit-Remaining"))
	reset, err2 := strconv.Atoi(h.Get("X-Ratelimit-Reset"))
	if err1 != nil || err2 != nil {
		return
	}
	m.mu.Lock()
	m.remaining, m.resetAt = remaining, time.Now().Add(time.Duration(min(max(reset, 0), 60))*time.Second)
	m.mu.Unlock()
}

var ErrNotOnModrinth = apierr.New(404, "Modrinth has nothing by that id")

func modrinthDown(err error) error {
	return apierr.New(502, "could not reach Modrinth; try again shortly ("+err.Error()+")")
}

// Answers reports whether Modrinth is worth asking for what a list can do
// without: not for a minute after it gave no answer, so that a page doesn't wait
// for it each time.
func (m *Modrinth) Answers() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return time.Since(m.failedAt) > time.Minute
}

// Call makes one API request and decodes the answer into out.
func (m *Modrinth) Call(ctx context.Context, method, path string, body, out any) error {
	err := m.call(ctx, method, path, body, out)
	if errors.Is(ctx.Err(), context.Canceled) {
		return err // whoever asked has left, which says nothing of Modrinth
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if err == nil || errors.Is(err, ErrNotOnModrinth) {
		m.failedAt = time.Time{}
	} else {
		m.failedAt = time.Now()
	}
	return err
}

func (m *Modrinth) call(ctx context.Context, method, path string, body, out any) error {
	if err := m.pace(ctx); err != nil {
		return modrinthDown(err)
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	var send io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		send = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, m.API+path, send)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", UserAgent)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := m.Client.Do(req)
	if err != nil {
		return modrinthDown(err)
	}
	defer res.Body.Close()
	m.note(res.Header)
	switch res.StatusCode {
	case http.StatusOK:
	case http.StatusNotFound:
		return ErrNotOnModrinth
	case http.StatusTooManyRequests:
		return apierr.New(429, "Modrinth is limiting requests; try again in a minute")
	default:
		return modrinthDown(errors.New("it answered " + res.Status))
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, maxModrinthReply)).Decode(out); err != nil {
		return modrinthDown(err)
	}
	return nil
}

func jsonList(items ...string) string {
	b, _ := json.Marshal(items)
	return string(b)
}

// Search lists projects with a version for this loader and Minecraft version.
func (m *Modrinth) Search(ctx context.Context, query string, loaders []string, game string, mods bool, offset int) (Results, error) {
	var either []string
	for _, l := range loaders {
		either = append(either, "categories:"+l)
	}
	facets := [][]string{either, {"versions:" + game}}
	if mods {
		// Mods that only do something on a player's computer are left out.
		facets = append(facets, []string{"project_type:mod"},
			[]string{"server_side:required", "server_side:optional", "server_side:unknown"})
	}
	f, _ := json.Marshal(facets)
	q := url.Values{"query": {query}, "facets": {string(f)}, "offset": {strconv.Itoa(offset)}, "limit": {"20"}}
	var out Results
	err := m.Call(ctx, "GET", "/search?"+q.Encode(), nil, &out)
	return out, err
}

func (m *Modrinth) Project(ctx context.Context, id string) (Project, error) {
	var out Project
	err := m.Call(ctx, "GET", "/project/"+url.PathEscape(id), nil, &out)
	return out, err
}

func (m *Modrinth) Projects(ctx context.Context, ids []string) ([]Project, error) {
	var out []Project
	err := m.Call(ctx, "GET", "/projects?"+url.Values{"ids": {jsonList(ids...)}}.Encode(), nil, &out)
	return out, err
}

func (m *Modrinth) Version(ctx context.Context, id string) (Version, error) {
	var out Version
	err := m.Call(ctx, "GET", "/version/"+url.PathEscape(id), nil, &out)
	return out, err
}

// Versions lists a project's versions for these loaders and Minecraft version,
// or for every version when game is empty.
func (m *Modrinth) Versions(ctx context.Context, project string, loaders []string, game string) ([]Version, error) {
	q := url.Values{"loaders": {jsonList(loaders...)}, "include_changelog": {"false"}}
	if game != "" {
		q.Set("game_versions", jsonList(game))
	}
	var out []Version
	err := m.Call(ctx, "GET", "/project/"+url.PathEscape(project)+"/version?"+q.Encode(), nil, &out)
	return out, err
}

// ByHash finds the versions that files with these SHA-512s came from.
func (m *Modrinth) ByHash(ctx context.Context, hashes []string) (map[string]Version, error) {
	out := map[string]Version{}
	err := m.Call(ctx, "POST", "/version_files", map[string]any{"hashes": hashes, "algorithm": "sha512"}, &out)
	return out, err
}

func (m *Modrinth) FromCDN(u *url.URL) bool {
	cdn, err := url.Parse(m.CDN)
	return err == nil && u.Scheme == cdn.Scheme && strings.EqualFold(u.Host, cdn.Host) && u.User == nil
}

// Picture is a project's picture if a page may show it, and otherwise nothing:
// pages only load pictures from Modrinth's own download server.
func (m *Modrinth) Picture(address string) string {
	if u, err := url.Parse(address); err != nil || !m.FromCDN(u) {
		return ""
	}
	return address
}

// Download saves a version's file to dest once its SHA-512 matches.
func (m *Modrinth) Download(ctx context.Context, f File, dest string, progress func(int)) error {
	u, err := url.Parse(f.URL)
	if err != nil || !m.FromCDN(u) {
		return errors.New("Modrinth points at a file that is not on its own download server")
	}
	if len(f.Hashes.SHA512) != 2*sha512.Size {
		return errors.New("Modrinth gave no checksum for the file")
	}
	limit := int64(MaxContentFile)
	if f.Size > 0 && f.Size < limit {
		limit = f.Size
	}
	return m.files.fetch(ctx, f.URL, dest, sha512.New(), limit, progress, func(_, got string) error {
		if !strings.EqualFold(got, f.Hashes.SHA512) {
			return errors.New("the file was damaged (checksum mismatch)")
		}
		return nil
	})
}
