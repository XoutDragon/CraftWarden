package packlink

// The player pack link: one page, open without signing in, that says how to
// join a server and offers a matching .mrpack. The pack is built from the
// server's mods, checked, and served from memory.

import (
	"archive/zip"
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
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
	"unicode/utf8"

	"craftwarden/internal/apierr"
	"craftwarden/internal/catalog"
	"craftwarden/internal/content"
	"craftwarden/internal/modpack"
	"craftwarden/internal/platform"
	"craftwarden/internal/server"
	"craftwarden/internal/system"
)

const (
	packLinkFile  = "packlink.json"
	packRetry     = 30 * time.Second // after a check that could not be finished
	maxPackRetry  = 30 * time.Minute // as it keeps failing
	packBuildTime = 2 * time.Minute
	publicWait    = 5 * time.Second // how long a player's request waits for a check
	adminWait     = time.Minute
)

// packConfig is saved as packlink.json beside panel.json.
type packConfig struct {
	Enabled bool   `json:"enabled"`
	Code    string `json:"code"`
	Address string `json:"address"`
	Notes   string `json:"notes"`
}

type joinMod struct {
	Name    string `json:"name"`
	Version string `json:"version"`
	URL     string `json:"url,omitempty"` // where to get a CurseForge one
}

// packBuild is the outcome of one check of a server's mods. It is not changed
// once it is shared.
type packBuild struct {
	key      string // what it was made from
	data     []byte // the .mrpack; nil when there is none to hand out
	needed   bool   // this type of server has a pack at all
	problems []string
	warnings []string
	manual   []joinMod // players have to get these themselves
	retryAt  time.Time // set when trying again might finish a check that could not be
	failures int       // how many tries in a row ended that way
	failed   bool      // the check could not be finished
}

// ready reports whether players can be shown this build.
func (b *packBuild) ready() bool { return b != nil && len(b.problems) == 0 }

type packState struct {
	cfg      packConfig
	built    *packBuild
	building chan struct{} // closed when the check under way is done
}

// Links are the pages with which players get a server's mods, one per server that
// has it turned on.
type Links struct {
	m    *server.Manager
	mods *content.Mods
	mu   sync.Mutex
	by   map[string]*packState // by server id

	readMu   sync.Mutex
	jars     map[string]readJar // by path, until the file changes
	projects map[string]string  // version id to project id, which never changes
}

type readJar struct {
	size int64
	mod  time.Time
	sha1 string
	meta jarMeta
}

func New(mods *content.Mods) *Links {
	m := mods.Manager
	p := &Links{m: m, mods: mods, by: map[string]*packState{}, jars: map[string]readJar{}, projects: map[string]string{}}
	for _, s := range m.All() {
		b, err := os.ReadFile(filepath.Join(s.Dir, packLinkFile))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		var cfg packConfig
		if err == nil {
			err = json.Unmarshal(b, &cfg)
		}
		if err != nil {
			log.Printf("the pack link of %s could not be read, so it is off: %v", s.Dir, err)
			continue
		}
		p.by[s.ID()] = &packState{cfg: cfg}
	}
	return p
}

// stateLocked returns a server's state, making it if need be. p.mu is held.
func (p *Links) stateLocked(id string) *packState {
	st := p.by[id]
	if st == nil {
		st = &packState{}
		p.by[id] = st
	}
	return st
}

func (p *Links) config(id string) packConfig {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.stateLocked(id).cfg
}

// update changes a server's settings and saves them, or changes nothing.
func (p *Links) update(s *server.Server, change func(*packConfig)) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	st := p.stateLocked(s.ID())
	cfg := st.cfg
	change(&cfg)
	if cfg.Code == "" {
		cfg.Code = newPackCode()
	}
	b, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	if err := system.WriteFileAtomic(filepath.Join(s.Dir, packLinkFile), b); err != nil {
		return err
	}
	st.cfg = cfg
	return nil
}

func newPackCode() string {
	raw := make([]byte, 16)
	rand.Read(raw)
	return base64.RawURLEncoding.EncodeToString(raw)
}

// find returns the server whose link is on and has this code.
func (p *Links) find(code string) (*server.Server, packConfig, bool) {
	p.mu.Lock()
	var id string
	var cfg packConfig
	for serverID, st := range p.by {
		if st.cfg.Enabled && subtle.ConstantTimeCompare([]byte(st.cfg.Code), []byte(code)) == 1 {
			id, cfg = serverID, st.cfg
		}
	}
	p.mu.Unlock()
	if id == "" {
		return nil, packConfig{}, false
	}
	s := p.m.Get(id)
	return s, cfg, s != nil
}

var hostAndPort = regexp.MustCompile(`^(\[[0-9A-Fa-f:.]+\]|[\p{L}\p{N}_.-]+|[0-9A-Fa-f:]+)(:[0-9]{1,5})?$`)

// cleanPackSettings checks what an admin typed.
func cleanPackSettings(enabled bool, address, notes string) (string, string, error) {
	address = strings.TrimSpace(address)
	notes = strings.TrimSpace(strings.ReplaceAll(notes, "\r\n", "\n"))
	if address == "" && enabled {
		return "", "", apierr.Invalid("type the address players connect to")
	}
	if address != "" && (len(address) > 260 || !hostAndPort.MatchString(address)) {
		return "", "", apierr.Invalid("the address has to be a name or IP address, with :port if it isn't 25565")
	}
	if utf8.RuneCountInString(notes) > 2000 {
		return "", "", apierr.Invalid("keep the notes under 2,000 characters")
	}
	if strings.ContainsFunc(notes, func(r rune) bool { return r != '\n' && r != '\t' && unicode.IsControl(r) }) {
		return "", "", apierr.Invalid("the notes contain characters that can't be shown")
	}
	return address, notes, nil
}

// packServer is what of a server goes into its page and pack.
type packServer struct {
	name, kind, version, build string
	installed                  bool
}

func packServerOf(s *server.Server) packServer {
	at := s.Look()
	return packServer{at.Name, at.Kind, at.Version, at.Build,
		at.State != server.StateInstalling && at.State != server.StateFailed}
}

func (p *Links) kind(id string) platform.Kind {
	for _, k := range p.m.Installer.Kinds() {
		if k.ID == id {
			return k
		}
	}
	return platform.Kind{}
}

// key changes whenever the pack might: the server's type or version, or any
// file in its mods folder.
func (p *Links) key(s *server.Server) string {
	h := sha256.New()
	info := packServerOf(s)
	fmt.Fprintf(h, "%q %q %q %q %v\n", info.name, info.kind, info.version, info.build, info.installed)
	if p.kind(info.kind).Content != platform.ContentMods {
		return hex.EncodeToString(h.Sum(nil))
	}
	// A file that can't be looked at still counts: removing it is a change.
	stat := func(name string, i fs.FileInfo, err error) {
		if err == nil {
			fmt.Fprintf(h, "%q %d %d\n", name, i.Size(), i.ModTime().UnixNano())
		} else {
			fmt.Fprintf(h, "%q ?\n", name)
		}
	}
	record, err := os.Stat(s.RecordPath())
	stat(server.ContentRecord, record, err)
	root, err := s.Root()
	if err != nil {
		return hex.EncodeToString(h.Sum(nil))
	}
	defer root.Close()
	dir, err := root.Open(platform.ContentMods)
	if err != nil {
		return hex.EncodeToString(h.Sum(nil))
	}
	defer dir.Close()
	entries, _ := dir.ReadDir(-1)
	slices.SortFunc(entries, func(a, b fs.DirEntry) int { return strings.Compare(a.Name(), b.Name()) })
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".jar") {
			i, err := root.Stat(platform.ContentMods + "/" + e.Name())
			stat(e.Name(), i, err)
		}
	}
	return hex.EncodeToString(h.Sum(nil))
}

// current returns the check of the server's mods as they are now, running one
// if they have changed. It returns nil if that takes longer than wait.
func (p *Links) current(ctx context.Context, s *server.Server, wait time.Duration) *packBuild {
	key := p.key(s)
	timeout := time.After(wait)
	for {
		p.mu.Lock()
		st := p.stateLocked(s.ID())
		if b := st.built; b != nil && b.key == key && (b.retryAt.IsZero() || time.Now().Before(b.retryAt)) {
			p.mu.Unlock()
			return b
		}
		done := st.building
		if done == nil {
			done = make(chan struct{})
			st.building = done
			failures := 0
			if st.built != nil && st.built.key == key {
				failures = st.built.failures
			}
			// Apart from the request, which may give up first.
			go func() {
				ctx, cancel := context.WithTimeout(p.m.Ctx, packBuildTime)
				defer cancel()
				b := p.check(ctx, s, p.key(s), failures)
				p.mu.Lock()
				st.built, st.building = b, nil
				p.mu.Unlock()
				close(done)
			}()
		}
		p.mu.Unlock()
		select {
		case <-done:
			key = p.key(s)
		case <-timeout:
			return nil
		case <-ctx.Done():
			return nil
		}
	}
}

// retry drops a check that could not be finished, for when an admin asks: what
// stopped it may have changed in a way key does not see.
func (p *Links) retry(id string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if st := p.by[id]; st != nil && st.built != nil && st.built.failed {
		st.built = nil
	}
}

// packMod is one enabled mod while it is checked.
type packMod struct {
	in      content.Installed
	version *catalog.Version // nil when Modrinth doesn't have the file
	project catalog.Project
	file    catalog.File
	meta    jarMeta
	sha1    string
}

func (m *packMod) name() string {
	if m.version != nil && m.project.Title != "" {
		return m.project.Title
	}
	return m.in.Name
}

// check looks the server's mods over and, if nothing is wrong, builds the pack.
func (p *Links) check(ctx context.Context, s *server.Server, key string, failures int) *packBuild {
	b := &packBuild{key: key, problems: []string{}, warnings: []string{}, manual: []joinMod{}}
	info := packServerOf(s)
	if p.kind(info.kind).Content != platform.ContentMods {
		return b
	}
	b.needed = true
	// later asks for another try, waiting longer each time.
	later := func() {
		b.failures = failures + 1
		b.retryAt = time.Now().Add(min(packRetry<<min(failures, 10), maxPackRetry))
	}
	failed := func(err error) *packBuild {
		var ue apierr.Error
		isOurs := errors.As(err, &ue)
		// Only changing the mods helps with what is wrong with them.
		if !isOurs || ue.Status >= 500 || ue.Status == 429 {
			later()
		}
		if !isOurs {
			log.Print(err)
			err = errors.New("CraftWarden's log says why")
		}
		b.problems, b.failed = []string{"the mods could not be checked: " + err.Error()}, true
		return b
	}
	mods, deps, err := p.gather(ctx, s)
	if err != nil {
		return failed(err)
	}
	if b.problems, b.warnings, err = checkMods(ctx, info, mods, deps, b.warnings); err != nil {
		return failed(apierr.Invalid("they take too long to check; remove the mods added last"))
	}

	links := cursePages(ctx, p.m.Installer.Curse, mods)
	// What players need or may want, and whatever that in turn needs.
	include := map[*packMod]bool{} // true: players can't leave it out
	var queue []*packMod
	for _, m := range mods {
		if m.meta.unread {
			b.warnings = append(b.warnings, "what "+m.in.File+" says about other mods could not all be read, so a conflict may be missed")
		}
		if m.version == nil {
			// What is recorded as of no use to players, such as Geyser from its
			// own download service, is not asked of them.
			if m.meta.environment != "server" && m.in.ClientSide != "unsupported" {
				add := joinMod{Name: m.name(), Version: m.in.Version}
				if m.in.Source == catalog.SourceCurseForge {
					add.URL = links[m.in.File]
				}
				b.manual = append(b.manual, add)
				b.warnings = append(b.warnings, m.in.File+" is not on Modrinth, so the pack can't include it; the page tells players to get it themselves")
			}
			continue
		}
		if m.project.ClientSide != "unsupported" {
			include[m] = m.project.ClientSide != "optional"
			queue = append(queue, m)
		}
	}
	for len(queue) > 0 {
		m := queue[0]
		queue = queue[1:]
		for _, d := range m.version.Dependencies {
			if d.Type != "required" {
				continue
			}
			for _, o := range mods {
				if o.version != nil && dependsOn(d, o, deps) {
					required, had := include[o]
					if !had || include[m] && !required {
						include[o] = include[m]
						queue = append(queue, o)
					}
				}
			}
		}
	}
	if len(b.problems) > 0 {
		return b
	}
	b.data, err = writePack(info, mods, include)
	if err != nil {
		log.Print(err)
		b.problems, b.failed = append(b.problems, "the pack could not be written; CraftWarden's log says why"), true
		later()
	}
	return b
}

// gather reads the enabled mods and what Modrinth says about them. deps maps a
// version id that another mod names to its project.
func (p *Links) gather(ctx context.Context, s *server.Server) ([]*packMod, depNames, error) {
	deps := depNames{project: map[string]string{}, title: map[string]string{}}
	c, err := p.mods.Of(s).Place()
	if err != nil {
		return nil, deps, err
	}
	list, err := p.mods.Of(s).Scan(ctx, c)
	if err != nil {
		return nil, deps, err
	}
	root, err := s.Root()
	if err != nil {
		return nil, deps, err
	}
	defer root.Close()

	var mods []*packMod
	var sums []string
	for _, in := range list {
		if !in.Enabled {
			continue
		}
		if err := ctx.Err(); err != nil {
			return nil, deps, err
		}
		m := &packMod{in: in}
		name := c.Folder + "/" + in.File
		m.sha1, m.meta, err = p.readMod(root, filepath.Join(s.FilesDir(), name), name, c.Loaders[0])
		if err != nil {
			return nil, deps, unreadable(in.File)
		}
		mods = append(mods, m)
		if in.SHA512 != "" {
			sums = append(sums, in.SHA512)
		}
	}
	// The list leaves out a file it could not open. A pack must not.
	dir, err := root.Open(c.Folder)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, deps, err
	}
	if err == nil {
		entries, err := dir.ReadDir(-1)
		dir.Close()
		if err != nil {
			return nil, deps, err
		}
		for _, e := range entries {
			name := e.Name()
			if !e.IsDir() && strings.HasSuffix(name, ".jar") && !strings.HasPrefix(name, ".") &&
				!slices.ContainsFunc(list, func(in content.Installed) bool { return in.File == name }) {
				return nil, deps, unreadable(name)
			}
		}
	}
	mr := p.m.Installer.Modrinth
	found := map[string]catalog.Version{}
	for part := range slices.Chunk(sums, 100) {
		got, err := mr.ByHash(ctx, part)
		if err != nil {
			return nil, deps, err
		}
		for sum, v := range got {
			found[sum] = v
		}
	}
	var ids []string
	for _, m := range mods {
		v, ok := found[m.in.SHA512]
		if !ok {
			continue
		}
		i := slices.IndexFunc(v.Files, func(f catalog.File) bool { return strings.EqualFold(f.Hashes.SHA512, m.in.SHA512) })
		if i < 0 {
			continue
		}
		if u, err := url.Parse(v.Files[i].URL); err != nil || !mr.FromCDN(u) {
			return nil, deps, apierr.Invalid("Modrinth points " + m.in.File + " at a download that is not its own")
		}
		m.version, m.file = &v, v.Files[i]
		deps.project[v.ID] = v.ProjectID
		ids = append(ids, v.ProjectID)
		for _, d := range v.Dependencies {
			if d.ProjectID != "" {
				ids = append(ids, d.ProjectID)
			}
		}
	}
	// A dependency can name only a version.
	lookups := 0
	for _, m := range mods {
		if m.version == nil {
			continue
		}
		for _, d := range m.version.Dependencies {
			if d.ProjectID != "" || d.VersionID == "" || deps.project[d.VersionID] != "" || !catalog.ModrinthID.MatchString(d.VersionID) {
				continue
			}
			if lookups++; lookups > content.MaxLookups {
				return nil, deps, apierr.Invalid("the mods have too long a list of dependencies")
			}
			p.readMu.Lock()
			project := p.projects[d.VersionID]
			p.readMu.Unlock()
			if project != "" {
				deps.project[d.VersionID] = project
				ids = append(ids, project)
				continue
			}
			v, err := mr.Version(ctx, d.VersionID)
			if errors.Is(err, catalog.ErrNotOnModrinth) {
				continue
			} else if err != nil {
				return nil, deps, err
			}
			p.readMu.Lock()
			p.projects[d.VersionID] = v.ProjectID
			p.readMu.Unlock()
			deps.project[d.VersionID] = v.ProjectID
			ids = append(ids, v.ProjectID)
		}
	}
	slices.Sort(ids)
	projects := map[string]catalog.Project{}
	for part := range slices.Chunk(slices.Compact(ids), 100) {
		got, err := mr.Projects(ctx, part)
		if err != nil {
			return nil, deps, err
		}
		for _, pr := range got {
			projects[pr.ID] = pr
			deps.title[pr.ID] = pr.Title
		}
	}
	for _, m := range mods {
		if m.version != nil {
			pr, ok := projects[m.version.ProjectID]
			if !ok {
				return nil, deps, apierr.Invalid("Modrinth did not describe " + m.in.File)
			}
			m.project = pr
		}
	}
	return mods, deps, nil
}

// unreadable is worth another try: the file may still be arriving.
func unreadable(file string) error {
	return apierr.New(503, file+" could not be read")
}

type depNames struct {
	project map[string]string // version id to project id
	title   map[string]string // project id to name
}

// dependsOn reports whether the dependency is met by this mod. Any version of
// the project will do.
func dependsOn(d catalog.Dependency, m *packMod, deps depNames) bool {
	project := d.ProjectID
	if project == "" {
		project = deps.project[d.VersionID]
	}
	return project != "" && project == m.version.ProjectID
}

// checkMods finds what stops the pack from being published.
func checkMods(ctx context.Context, info packServer, mods []*packMod, deps depNames, warnings []string) (problems, warned []string, err error) {
	problems = []string{}
	add := func(list *[]string, format string, args ...any) {
		if msg := fmt.Sprintf(format, args...); !slices.Contains(*list, msg) && len(*list) < 100 {
			*list = append(*list, msg)
		}
	}
	c := content.Place{Loaders: []string{info.kind}, Game: info.version}
	records := make([]content.Record, len(mods))
	for i, m := range mods {
		if m.version == nil {
			records[i] = content.Record{File: m.in.File}
			continue
		}
		records[i].File = m.in.File
		records[i].SetVersion(*m.version, m.project)
		// A name that is a path elsewhere must not get into the pack.
		if content.CleanJarName(m.in.File) != nil {
			add(&problems, "rename %q: it is not a plain file name ending in .jar", m.in.File)
		}
		if !c.Fits(*m.version) {
			add(&problems, "%s %s is not made for Minecraft %s on this type of server", m.name(), m.version.Number, info.version)
		}
		for _, d := range m.version.Dependencies {
			if d.Type != "required" {
				continue
			}
			if d.ProjectID == "" && deps.project[d.VersionID] == "" {
				add(&warnings, "%s also needs %q, which could not be checked", m.name(), d.FileName+d.VersionID)
				continue
			}
			// A file can be known to be a project without Modrinth having it,
			// as with Geyser.
			project := cmp.Or(d.ProjectID, deps.project[d.VersionID])
			if !slices.ContainsFunc(mods, func(o *packMod) bool {
				return o.version != nil && dependsOn(d, o, deps) || project != "" && o.in.ProjectID == project
			}) {
				name := deps.title[d.ProjectID]
				if name == "" {
					name = deps.title[deps.project[d.VersionID]]
				}
				if name == "" {
					name = "another mod"
				}
				add(&problems, "%s needs %s, which is missing or turned off", m.name(), name)
			}
		}
	}

	// The game and the loader can be named like mods.
	builtIn := map[string]string{"minecraft": info.version}
	if info.kind == platform.KindFabric {
		builtIn["fabricloader"] = info.build
	} else {
		builtIn[info.kind] = info.build
	}
	// Looked up by name, so that jars with many ids cost no more.
	owner := map[string]int{} // mod id to the first jar that is that mod
	has := map[string][]int{} // mod id to every jar that answers to it
	for i, m := range mods {
		for _, id := range m.meta.own {
			if j, ok := owner[id]; !ok {
				owner[id] = i
			} else if o := mods[j]; j != i && (m.version == nil || o.version == nil || m.version.ProjectID != o.version.ProjectID) {
				add(&problems, "%s and %s are the same mod twice", o.in.File, m.in.File)
			}
		}
		for id := range m.meta.ids {
			has[id] = append(has[id], i)
		}
	}
	for i, m := range mods {
		for j := i + 1; j < len(mods); j++ {
			if err := ctx.Err(); err != nil {
				return nil, nil, err
			}
			o := mods[j]
			if m.version != nil && o.version != nil && m.version.ProjectID == o.version.ProjectID {
				add(&problems, "%s is there twice: %s and %s", m.name(), m.in.File, o.in.File)
			}
			if content.Clash(records[i], records[j]) {
				add(&problems, "%s and %s are incompatible", m.name(), o.name())
			}
		}
		for _, br := range m.meta.breaks {
			check := func(name, version string) {
				match, known := br.matches(version)
				switch {
				case !known:
					add(&warnings, "%s may not work with %s: check the versions it accepts", m.name(), name)
				case match:
					add(&problems, "%s does not work with %s %s", m.name(), name, version)
				}
			}
			if v, ok := builtIn[br.target]; ok {
				check(br.target, v)
				continue
			}
			for _, j := range has[br.target] {
				if err := ctx.Err(); err != nil {
					return nil, nil, err
				}
				if i != j {
					check(mods[j].name(), mods[j].meta.ids[br.target])
				}
			}
		}
	}
	return problems, warnings, nil
}

// loaderKeys is what .mrpack calls each loader.
var loaderKeys = map[string]string{platform.KindFabric: "fabric-loader", platform.KindNeoForge: "neoforge", platform.KindForge: "forge"}

func writePack(info packServer, mods []*packMod, include map[*packMod]bool) ([]byte, error) {
	loader := loaderKeys[info.kind]
	if loader == "" || info.build == "" {
		return nil, fmt.Errorf("no loader version is recorded for this %s server", info.kind)
	}
	index := modpack.Index{FormatVersion: 1, Game: "minecraft", Name: info.name, Files: []modpack.File{},
		Dependencies: map[string]string{"minecraft": info.version, loader: info.build}}
	for _, m := range mods {
		required, ok := include[m]
		if !ok {
			continue
		}
		env := &modpack.Env{Client: "optional", Server: "required"}
		if required {
			env.Client = "required"
		}
		switch m.project.ServerSide {
		case "optional", "unsupported":
			env.Server = m.project.ServerSide
		}
		index.Files = append(index.Files, modpack.File{
			Path:      "mods/" + m.in.File,
			Hashes:    map[string]string{"sha1": m.sha1, "sha512": strings.ToLower(m.in.SHA512)},
			Env:       env,
			Downloads: []string{m.file.URL},
			FileSize:  m.file.Size,
		})
	}
	all, err := json.Marshal(index)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(all)
	index.VersionID = hex.EncodeToString(sum[:6])
	var out bytes.Buffer
	z := zip.NewWriter(&out)
	w, err := z.Create("modrinth.index.json")
	if err != nil {
		return nil, err
	}
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	if err := enc.Encode(index); err != nil {
		return nil, err
	}
	if err := z.Close(); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

// readMod returns a jar's SHA-1, which .mrpack asks for, and what the jar says
// about itself to this loader. Both are kept until the file changes.
func (p *Links) readMod(root *os.Root, key, name, loader string) (string, jarMeta, error) {
	// Before opening: opening a named pipe would wait for good.
	info, err := root.Stat(name)
	if err != nil {
		return "", jarMeta{}, err
	}
	if !info.Mode().IsRegular() {
		return "", jarMeta{}, errors.New(name + " is not a file")
	}
	key += "\x00" + loader
	p.readMu.Lock()
	known, ok := p.jars[key]
	p.readMu.Unlock()
	if ok && known.size == info.Size() && known.mod.Equal(info.ModTime()) {
		return known.sha1, known.meta, nil
	}
	f, err := root.Open(name)
	if err != nil {
		return "", jarMeta{}, err
	}
	defer f.Close()
	h := sha1.New()
	// The same limit as for downloads, however the file got there.
	n, err := io.Copy(h, io.LimitReader(f, catalog.MaxContentFile+1))
	if err != nil || n > catalog.MaxContentFile {
		return "", jarMeta{}, errors.New(name + " could not be read")
	}
	read := readJar{info.Size(), info.ModTime(), hex.EncodeToString(h.Sum(nil)), readJarMeta(f, n, loader)}
	p.readMu.Lock()
	p.jars[key] = read
	p.readMu.Unlock()
	return read.sha1, read.meta, nil
}

// cursePages says where players can get the mods that came from CurseForge, by file
// name. With a key CurseForge is asked for the exact page; without one, or
// without an answer, the project's number is all there is to go by.
func cursePages(ctx context.Context, c *catalog.CurseForge, mods []*packMod) map[string]string {
	out := map[string]string{}
	var ids []int64
	for _, m := range mods {
		if m.in.Source != catalog.SourceCurseForge || !catalog.CurseIDRE.MatchString(m.in.ProjectID) {
			continue
		}
		n, _ := strconv.ParseInt(m.in.ProjectID, 10, 64)
		ids = append(ids, n)
		out[m.in.File] = catalog.CurseMod{ID: n}.Page()
	}
	if len(ids) == 0 || !c.KeySet() {
		return out
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	slices.Sort(ids)
	found, err := c.Mods(ctx, slices.Compact(ids))
	if err != nil {
		return out
	}
	for _, m := range mods {
		n, _ := strconv.ParseInt(m.in.ProjectID, 10, 64)
		file, _ := strconv.ParseInt(m.in.VersionID, 10, 64)
		if mod, ok := found[n]; ok && m.in.Source == catalog.SourceCurseForge && file > 0 {
			out[m.in.File] = mod.FilePage(file)
		}
	}
	return out
}
