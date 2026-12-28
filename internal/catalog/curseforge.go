package catalog

// CurseForge's API and downloads, with the user's own key.
// https://docs.curseforge.com/rest-api/
//
// The key goes in the x-api-key header, to CurseForge's hosts and nowhere
// else, and is never part of an address, an answer, a log line or an error.
// CurseForge's terms forbid caching what its API says, so nothing here is kept.

import (
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"craftwarden/internal/apierr"
	"craftwarden/internal/system"
)

const (
	curseGame     = 432 // Minecraft
	CurseBukkit   = 5   // classes of project
	CurseMods     = 6
	CurseWorlds   = 17
	CurseModpacks = 4471

	curseRelease  = 1
	curseBeta     = 2
	curseSHA1     = 1
	curseRequired = 3 // kinds of dependency
	curseBreaks   = 5

	curseBatch      = 50 // ids asked about in one request
	curseResults    = 10_000
	curseHeader     = "x-api-key"
	curseKeyFile    = "curseforge.json"
	maxCurseKeySize = 200
)

var curseLoaders = map[string]int{"forge": 1, "fabric": 4, "neoforge": 6}

var CurseIDRE = regexp.MustCompile(`^[1-9][0-9]{0,9}$`)

var (
	errNoCurseKey      = apierr.New(409, "add your CurseForge API key first")
	errBadCurseKey     = apierr.New(409, "CurseForge refused the API key; check it, or enter it again")
	errNotOnCurseForge = apierr.New(404, "CurseForge has nothing by that id")
)

type CurseForge struct {
	API     string // where the API is
	KeyPath string

	// Where the key may go: https addresses of the API and the download hosts.
	Scheme string
	Hosts  []string // exact
	Suffix string   // and any host ending in this

	calls *http.Client
	files Downloads

	mu  sync.Mutex
	key string
}

func NewCurseForge(dataDir string) *CurseForge {
	c := &CurseForge{
		API:     "https://api.curseforge.com",
		KeyPath: filepath.Join(dataDir, "panel", curseKeyFile),
		Scheme:  "https",
		Hosts:   []string{"api.curseforge.com"},
		Suffix:  ".forgecdn.net",
	}
	var saved struct {
		Key string `json:"key"`
	}
	if b, err := os.ReadFile(c.KeyPath); err == nil && json.Unmarshal(b, &saved) == nil && usableKey(saved.Key) {
		c.key = saved.Key
	}
	send := keyedTransport{c}
	// The API has no reason to send us elsewhere.
	c.calls = &http.Client{Transport: send, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	// A download may be passed on; the transport leaves the key behind if it
	// leaves CurseForge, and the checksum says whether the file is right.
	c.files = Downloads{Client: &http.Client{Transport: send, CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) >= 5 {
			return errTooManyRedirects
		}
		if req.URL.Scheme != c.Scheme {
			return errInsecureRedirect
		}
		return nil
	}}}
	return c
}

var (
	errTooManyRedirects = errors.New("too many redirects")
	errInsecureRedirect = errors.New("the download was redirected to an address that is not secure")
)

// hostOnly drops the address from a failed request's error, leaving the host.
// An address a download was passed on to can carry a signature or token.
func hostOnly(err error) error {
	var ue *url.Error
	if !errors.As(err, &ue) {
		return err
	}
	host := "the server"
	if u, perr := url.Parse(ue.URL); perr == nil && u.Host != "" {
		host = u.Host
	}
	// Go's own messages can quote an address too, so only known ones are kept.
	reason := "the request failed"
	var op *net.OpError
	switch {
	case errors.Is(err, errTooManyRedirects):
		reason = errTooManyRedirects.Error()
	case errors.Is(err, errInsecureRedirect):
		reason = errInsecureRedirect.Error()
	case ue.Timeout():
		reason = "it took too long"
	case errors.As(err, &op):
		reason = op.Op + " failed"
	}
	return fmt.Errorf("%s: %s", host, reason)
}

// ours reports whether an address is CurseForge's.
func (c *CurseForge) ours(u *url.URL) bool {
	if u.Scheme != c.Scheme || u.User != nil {
		return false
	}
	host := strings.ToLower(u.Host)
	return slices.Contains(c.Hosts, host) || c.Suffix != "" && strings.HasSuffix(host, c.Suffix)
}

// keyedTransport is the only thing that sends the key. It decides for every
// request, including each one a redirect leads to.
type keyedTransport struct{ c *CurseForge }

func (t keyedTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Del(curseHeader)
	if key := t.c.currentKey(); key != "" && t.c.ours(r.URL) {
		r.Header.Set(curseHeader, key)
	}
	return http.DefaultTransport.RoundTrip(r)
}

func (c *CurseForge) currentKey() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.key
}

func (c *CurseForge) KeySet() bool { return c.currentKey() != "" }

// usableKey accepts what can be sent in a header.
func usableKey(key string) bool {
	return key != "" && len(key) <= maxCurseKeySize &&
		!strings.ContainsFunc(key, func(r rune) bool { return r <= ' ' || r > '~' })
}

// cleanKey drops what copying can add around a key: spaces, quotes, and
// characters that can't be seen.
func cleanKey(key string) string {
	return strings.TrimFunc(key, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.Is(unicode.Cf, r) || strings.ContainsRune("\"'`", r)
	})
}

// uploadToken is what curseforge.com's own settings give authors, which is
// easily taken for an API key.
var uploadToken = regexp.MustCompile(`^(?i)[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)

// How the keys of CurseForge's console look. It is only a hint for a key that
// was refused, as they could change.
const (
	curseKeyStart = "$2a$10$"
	curseKeySize  = 60
)

// refusedKey says what may be wrong with a key, and nothing of what is in it.
func refusedKey(key string) error {
	if !strings.HasPrefix(key, curseKeyStart) || len(key) != curseKeySize {
		return apierr.New(409, fmt.Sprintf("CurseForge refused that key. Its API keys have been %d characters long and start with %s, and this one is %d long or starts another way; copy it again from the CurseForge console", curseKeySize, curseKeyStart, len(key)))
	}
	return apierr.New(409, "CurseForge refused that key, though it looks like a whole API key. It may not be approved for use yet, or no longer be valid; check it in the CurseForge console, or make a new one there")
}

// SetKey keeps the key once CurseForge has accepted it.
func (c *CurseForge) SetKey(ctx context.Context, key string) error {
	key = cleanKey(key)
	if uploadToken.MatchString(key) {
		return apierr.Invalid("that is an upload token from curseforge.com, which can't search; CraftWarden needs an API key from the CurseForge console")
	}
	if !usableKey(key) {
		return apierr.Invalid("that does not look like a CurseForge API key")
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.API+"/v1/mods/search?pageSize=1&gameId="+strconv.Itoa(curseGame), nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", UserAgent)
	// A search is what the key is for, and says when it is the key that is wrong.
	// Tried with a client of its own, as the key is not ours to use yet.
	if !c.ours(req.URL) {
		return errors.New("the CurseForge address is wrong")
	}
	req.Header.Set(curseHeader, key)
	res, err := (&http.Client{CheckRedirect: c.calls.CheckRedirect}).Do(req)
	if err != nil {
		return curseDown(err)
	}
	said, _ := io.ReadAll(io.LimitReader(res.Body, 4<<10))
	res.Body.Close()
	switch res.StatusCode {
	case http.StatusOK:
	case http.StatusUnauthorized, http.StatusForbidden:
		if len(said) > 0 && !strings.Contains(strings.ToLower(string(said)), "key") {
			return apierr.New(409, "CurseForge refused the request without saying that it is the key; it may be blocking this computer's connection, such as a VPN")
		}
		return refusedKey(key)
	default:
		return curseDown(errors.New("it answered " + res.Status))
	}
	b, err := json.Marshal(map[string]string{"key": key})
	if err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := os.MkdirAll(filepath.Dir(c.KeyPath), 0o700); err != nil {
		return err
	}
	if err := system.WriteFileAtomic(c.KeyPath, b); err != nil {
		return err
	}
	c.key = key
	return nil
}

func (c *CurseForge) RemoveKey() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := os.Remove(c.KeyPath); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	c.key = ""
	return nil
}

func curseDown(err error) error {
	return apierr.New(502, "could not reach CurseForge; try again shortly ("+hostOnly(err).Error()+")")
}

// call makes one API request and decodes the answer into out.
func (c *CurseForge) call(ctx context.Context, method, path string, body, out any) error {
	if !c.KeySet() {
		return errNoCurseKey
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
	req, err := http.NewRequestWithContext(ctx, method, c.API+path, send)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", UserAgent)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := c.calls.Do(req)
	if err != nil {
		return curseDown(err)
	}
	defer res.Body.Close()
	switch res.StatusCode {
	case http.StatusOK:
	case http.StatusNotFound:
		return errNotOnCurseForge
	case http.StatusUnauthorized, http.StatusForbidden:
		return errBadCurseKey
	case http.StatusTooManyRequests:
		return apierr.New(429, "CurseForge is limiting requests; try again in a minute")
	default:
		return curseDown(errors.New("it answered " + res.Status))
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, maxModrinthReply)).Decode(out); err != nil {
		return curseDown(err)
	}
	return nil
}

// --- What CurseForge says ---

type CurseMod struct {
	ID        int64  `json:"id"`
	GameID    int    `json:"gameId"`
	Name      string `json:"name"`
	Slug      string `json:"slug"`
	Summary   string `json:"summary"`
	ClassID   int    `json:"classId"`
	Downloads int64  `json:"downloadCount"`
	Authors   []struct {
		Name string `json:"name"`
	} `json:"authors"`
	Links struct {
		Website string `json:"websiteUrl"`
	} `json:"links"`
	// Distribution is false when the author only allows CurseForge's own app.
	Distribution *bool `json:"allowModDistribution"`
}

type CurseFile struct {
	ID          int64     `json:"id"`
	ModID       int64     `json:"modId"`
	DisplayName string    `json:"displayName"`
	FileName    string    `json:"fileName"`
	ReleaseType int       `json:"releaseType"`
	FileDate    time.Time `json:"fileDate"`
	FileLength  int64     `json:"fileLength"`
	URL         string    `json:"downloadUrl"` // empty when it may not be fetched
	Hashes      []struct {
		Value string `json:"value"`
		Algo  int    `json:"algo"`
	} `json:"hashes"`
	// Minecraft versions, loader names, and Client or Server.
	GameVersions []string `json:"gameVersions"`
	Dependencies []struct {
		ModID    int64 `json:"modId"`
		Relation int   `json:"relationType"`
	} `json:"dependencies"`
	ServerPack   bool  `json:"isServerPack"`
	ServerPackID int64 `json:"serverPackFileId"`
}

func CurseID(n int64) string { return strconv.FormatInt(n, 10) }

func (f CurseFile) SHA1() string {
	for _, h := range f.Hashes {
		if h.Algo == curseSHA1 && len(h.Value) == 2*sha1.Size {
			return strings.ToLower(h.Value)
		}
	}
	return ""
}

func (f CurseFile) tagged(tag string) bool {
	return slices.ContainsFunc(f.GameVersions, func(v string) bool { return strings.EqualFold(v, tag) })
}

// ClientOnly reports a file marked for players' computers and not for servers.
func (f CurseFile) ClientOnly() bool { return f.tagged("Client") && !f.tagged("Server") }

// loaders are the mod loaders the file is for. A file that names none is a
// Bukkit plugin, or a mod too old for any server offered here.
func (f CurseFile) loaders() []string {
	var out []string
	for _, v := range f.GameVersions {
		switch l := strings.ToLower(v); l {
		case "forge", "fabric", "neoforge", "quilt":
			out = append(out, l)
		}
	}
	if out == nil {
		out = []string{"bukkit"}
	}
	return out
}

func (f CurseFile) File() File {
	out := File{URL: f.URL, Filename: f.FileName, Primary: true, Size: f.FileLength}
	out.Hashes.SHA1 = f.SHA1()
	return out
}

func (f CurseFile) Version() Version {
	v := Version{
		ID: CurseID(f.ID), ProjectID: CurseID(f.ModID), Number: strings.TrimSuffix(f.DisplayName, ".jar"),
		Type: "alpha", Published: f.FileDate, GameVersions: f.GameVersions, Loaders: f.loaders(),
		Files: []File{f.File()},
	}
	switch f.ReleaseType {
	case curseRelease:
		v.Type = "release"
	case curseBeta:
		v.Type = "beta"
	}
	for _, d := range f.Dependencies {
		switch d.Relation {
		case curseRequired:
			v.Dependencies = append(v.Dependencies, Dependency{ProjectID: CurseID(d.ModID), Type: "required"})
		case curseBreaks:
			v.Dependencies = append(v.Dependencies, Dependency{ProjectID: CurseID(d.ModID), Type: "incompatible"})
		}
	}
	return v
}

// Page is the project's page for people. An address CurseForge gives is only
// used if it is on CurseForge's website.
func (m CurseMod) Page() string {
	u, err := url.Parse(m.Links.Website)
	if err == nil && u.Scheme == "https" && u.User == nil && u.Host == "www.curseforge.com" {
		return strings.TrimSuffix(u.String(), "/")
	}
	return "https://www.curseforge.com/projects/" + CurseID(m.ID)
}

func (m CurseMod) FilePage(file int64) string {
	if strings.Contains(m.Page(), "/projects/") {
		return m.Page()
	}
	return m.Page() + "/files/" + CurseID(file)
}

func (m CurseMod) ByHand() bool { return m.Distribution != nil && !*m.Distribution }

func (m CurseMod) project() Project {
	return Project{ID: CurseID(m.ID), Slug: m.Slug, Title: m.Name, Page: m.Page(), ByHand: m.ByHand()}
}

// --- Asking ---

func (c *CurseForge) Name() string           { return SourceCurseForge }
func (c *CurseForge) Label() string          { return "CurseForge" }
func (c *CurseForge) ValidID(id string) bool { return CurseIDRE.MatchString(id) }

type CursePage struct {
	Total int `json:"totalCount"`
}

func (c *CurseForge) SearchClass(ctx context.Context, class int, query, game string, loader, offset int) ([]CurseMod, int, error) {
	offset = min(offset, curseResults-20)
	q := url.Values{
		"gameId": {strconv.Itoa(curseGame)}, "classId": {strconv.Itoa(class)}, "searchFilter": {query},
		"sortField": {"2"}, "sortOrder": {"desc"}, "index": {strconv.Itoa(offset)}, "pageSize": {"20"},
	}
	if game != "" {
		q.Set("gameVersion", game)
	}
	if loader != 0 {
		q.Set("modLoaderType", strconv.Itoa(loader))
	}
	var out struct {
		Data       []CurseMod `json:"data"`
		Pagination CursePage  `json:"pagination"`
	}
	err := c.call(ctx, "GET", "/v1/mods/search?"+q.Encode(), nil, &out)
	return out.Data, min(out.Pagination.Total, curseResults), err
}

func Author(m CurseMod) string {
	if len(m.Authors) == 0 {
		return ""
	}
	return m.Authors[0].Name
}

func (c *CurseForge) Search(ctx context.Context, query string, loaders []string, game string, mods bool, offset int) (Results, error) {
	class, loader := CurseBukkit, 0
	if mods {
		class, loader = CurseMods, curseLoaders[loaders[0]]
	}
	list, total, err := c.SearchClass(ctx, class, query, game, loader, offset)
	out := Results{Offset: offset, Limit: 20, Total: total}
	for _, m := range list {
		out.Hits = append(out.Hits, Hit{ProjectID: CurseID(m.ID), Slug: m.Slug, Title: m.Name,
			Description: m.Summary, Author: Author(m), Downloads: m.Downloads})
	}
	return out, err
}

func (c *CurseForge) Mod(ctx context.Context, id string) (CurseMod, error) {
	var out struct {
		Data CurseMod `json:"data"`
	}
	if !CurseIDRE.MatchString(id) {
		return out.Data, apierr.Invalid("that is not a CurseForge id")
	}
	if err := c.call(ctx, "GET", "/v1/mods/"+id, nil, &out); err != nil {
		return out.Data, err
	}
	if out.Data.GameID != curseGame || CurseID(out.Data.ID) != id {
		return out.Data, errNotOnCurseForge
	}
	return out.Data, nil
}

func (c *CurseForge) Project(ctx context.Context, id string) (Project, error) {
	m, err := c.Mod(ctx, id)
	return m.project(), err
}

// Mods asks about many projects. Ones CurseForge doesn't have are left out.
func (c *CurseForge) Mods(ctx context.Context, ids []int64) (map[int64]CurseMod, error) {
	found := map[int64]CurseMod{}
	for some := range slices.Chunk(ids, curseBatch) {
		var out struct {
			Data []CurseMod `json:"data"`
		}
		if err := c.call(ctx, "POST", "/v1/mods", map[string]any{"modIds": some}, &out); err != nil {
			return nil, err
		}
		for _, m := range out.Data {
			found[m.ID] = m
		}
	}
	return found, nil
}

// FileInfo asks about many files. Ones CurseForge doesn't have are left out.
func (c *CurseForge) FileInfo(ctx context.Context, ids []int64) (map[int64]CurseFile, error) {
	found := map[int64]CurseFile{}
	for some := range slices.Chunk(ids, curseBatch) {
		var out struct {
			Data []CurseFile `json:"data"`
		}
		if err := c.call(ctx, "POST", "/v1/mods/files", map[string]any{"fileIds": some}, &out); err != nil {
			return nil, err
		}
		for _, f := range out.Data {
			found[f.ID] = f
		}
	}
	return found, nil
}

func (c *CurseForge) OneFile(ctx context.Context, id string) (CurseFile, error) {
	if !CurseIDRE.MatchString(id) {
		return CurseFile{}, apierr.Invalid("that is not a CurseForge id")
	}
	n, _ := strconv.ParseInt(id, 10, 64)
	found, err := c.FileInfo(ctx, []int64{n})
	if err != nil {
		return CurseFile{}, err
	}
	f, ok := found[n]
	if !ok {
		return f, errNotOnCurseForge
	}
	return f, nil
}

func (c *CurseForge) Version(ctx context.Context, id string) (Version, error) {
	f, err := c.OneFile(ctx, id)
	if err != nil {
		return Version{}, err
	}
	return f.Version(), nil
}

func (c *CurseForge) ProjectFiles(ctx context.Context, project, game string, loader int) ([]CurseFile, error) {
	q := url.Values{"pageSize": {"50"}}
	if game != "" {
		q.Set("gameVersion", game)
	}
	if loader != 0 {
		q.Set("modLoaderType", strconv.Itoa(loader))
	}
	var out struct {
		Data []CurseFile `json:"data"`
	}
	if !CurseIDRE.MatchString(project) {
		return nil, apierr.Invalid("that is not a CurseForge id")
	}
	err := c.call(ctx, "GET", "/v1/mods/"+project+"/files?"+q.Encode(), nil, &out)
	return out.Data, err
}

func (c *CurseForge) Versions(ctx context.Context, project string, loaders []string, game string) ([]Version, error) {
	files, err := c.ProjectFiles(ctx, project, game, curseLoaders[loaders[0]])
	var out []Version
	for _, f := range files {
		if !f.ServerPack && !f.ClientOnly() {
			out = append(out, f.Version())
		}
	}
	return out, err
}

// Download saves a file once its SHA-1 matches.
func (c *CurseForge) Download(ctx context.Context, f File, dest string, progress func(int)) error {
	return c.DownloadUpTo(ctx, f, dest, MaxContentFile, progress)
}

// DownloadUpTo is Download for a file of up to limit bytes.
func (c *CurseForge) DownloadUpTo(ctx context.Context, f File, dest string, limit int64, progress func(int)) error {
	if f.URL == "" {
		return errors.New("the author does not allow downloads outside CurseForge")
	}
	u, err := url.Parse(f.URL)
	if err != nil || !c.ours(u) {
		return errors.New("CurseForge points at a file that is not on its own download server")
	}
	if len(f.Hashes.SHA1) != 2*sha1.Size {
		return errors.New("CurseForge gave no SHA-1 for the file")
	}
	if f.Size > 0 && f.Size < limit {
		limit = f.Size
	}
	err = c.files.fetch(ctx, f.URL, dest, sha1.New(), limit, progress, func(_, got string) error {
		if !strings.EqualFold(got, f.Hashes.SHA1) {
			return errors.New("the file was damaged (checksum mismatch)")
		}
		return nil
	})
	// An error naming the address could be long, and says nothing more.
	if se := (*StatusError)(nil); errors.As(err, &se) && (se.Code == 401 || se.Code == 403) {
		return errBadCurseKey
	}
	return hostOnly(err)
}

// Receive saves an upload to dest and returns its SHA-1.
func Receive(dest string, body io.Reader, limit int64) (string, error) {
	f, err := os.OpenFile(dest, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha1.New()
	n, err := io.Copy(io.MultiWriter(f, h), io.LimitReader(body, limit+1))
	if err != nil {
		return "", apierr.Invalid("the upload did not arrive whole; try again")
	}
	if n > limit {
		return "", apierr.New(413, fmt.Sprintf("the file is larger than %d MB", limit>>20))
	}
	return hex.EncodeToString(h.Sum(nil)), f.Close()
}
