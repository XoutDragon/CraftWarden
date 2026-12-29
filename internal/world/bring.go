package world

// Bringing servers from this computer, one or a whole folder of them. A large
// server takes longer than a browser waits for an answer, so the copying goes on
// by itself and the page asks how far it is.

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	"craftwarden/internal/apierr"
	"craftwarden/internal/platform"
	"craftwarden/internal/server"
	"craftwarden/internal/system"
	"craftwarden/internal/webapi"
)

// maxAtOnce is how many servers can be listed, and brought, in one go.
const maxAtOnce = 100

func sizeText(bytes int64) string {
	if bytes < 1<<30 {
		return fmt.Sprintf("%d MB", (bytes+1<<20-1)>>20)
	}
	return fmt.Sprintf("%.1f GB", float64(bytes)/(1<<30))
}

// --- How far it is ---

// tracker knows how far one server is. A nil one is for nobody.
type tracker struct {
	mu    sync.Mutex
	stage string
	done  *atomic.Int64
	total int64
}

// at says what is being done now, and which number shows how far it is of total.
// Without one it can't be told.
func (t *tracker) at(stage string, done *atomic.Int64, total int64) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.stage, t.done, t.total = stage, done, total
}

func (t *tracker) now() (stage string, done, total int64) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.done != nil {
		// What is copied can grow meanwhile.
		done = min(t.done.Load(), t.total)
	}
	return t.stage, done, t.total
}

// --- What is in a folder ---

// InFolder is a server in a folder on this computer, which was only looked at.
type InFolder struct {
	Path    string `json:"path"`
	Name    string `json:"name"`
	Kind    string `json:"kind"`    // "" if its files don't say
	Version string `json:"version"` // the Minecraft its world was last saved by; "" if unknown
	Running bool   `json:"running"` // as far as can be told
	Problem string `json:"problem"` // why it can't be brought; "" if it can
}

// ServersIn lists the servers in a folder, wherever in it they are. It is empty
// for an archive, or a world without a server.
func (m *Uploads) ServersIn(ctx context.Context, from string) ([]InFolder, error) {
	out := []InFolder{}
	from, info, ours, err := m.reach(from)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() || isWorld(from) {
		return out, nil
	}
	root, err := openAt(from, ours)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	found, err := everyServer(source{root}, func(dir string) bool {
		info, err := root.Stat(filepath.FromSlash(dir))
		return err != nil || ours.has(info) || ctx.Err() != nil
	})
	if err != nil {
		return nil, errCantOpen
	}
	if len(found) > maxAtOnce {
		return nil, apierr.Invalid(fmt.Sprintf("there are more than %d servers in that folder. Choose a folder further in", maxAtOnce))
	}
	c := &copying{m: m, ctx: ctx, from: from, ours: ours}
	names := map[string]bool{}
	for _, at := range found {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		s := c.glance(root, at)
		if s.Problem != "" {
			out = append(out, s)
			continue
		}
		// Two with one name could not be told apart afterwards.
		for name, n := s.Name, 2; names[s.Name]; n++ {
			more := fmt.Sprintf(" %d", n)
			s.Name = apierr.Shorten(name, 40-len(more)) + more
		}
		names[s.Name] = true
		out = append(out, s)
	}
	return out, nil
}

// everyServer finds the folders with a server's settings, except inside another
// server.
func everyServer(fsys fs.FS, leave func(dir string) bool) (found []string, err error) {
	level, looked := []string{"."}, 0
	for depth := 0; depth <= maxDepth && len(level) > 0; depth++ {
		var next []string
		for _, dir := range level {
			if looked++; looked > maxLookedAt || len(found) > maxAtOnce {
				return found, nil
			}
			entries, err := fs.ReadDir(fsys, dir)
			if err != nil {
				if dir == "." {
					return nil, err
				}
				continue
			}
			if slices.ContainsFunc(entries, func(e fs.DirEntry) bool { return e.Name() == settingsFile && e.Type().IsRegular() }) {
				found = append(found, dir)
				continue
			}
			for _, e := range entries {
				if p := path.Join(dir, e.Name()); e.IsDir() && !leave(p) {
					next = append(next, p)
				}
			}
		}
		level = next
	}
	return found, nil
}

// idRE is the long id that panels such as Crafty name a server's folder by.
var idRE = regexp.MustCompile(`^[0-9a-fA-F-]{32,36}$`)

// glance reads what a server says of itself, without copying it. All of it is
// looked at again in the copy.
func (c *copying) glance(root *os.Root, at string) InFolder {
	dir := filepath.Join(c.from, filepath.FromSlash(at))
	s := InFolder{Path: dir}
	if name := filepath.Base(dir); !idRE.MatchString(name) {
		s.Name = strings.TrimSpace(shown(name))
	}
	unnamed := func(err error) InFolder {
		if s.Name == "" {
			s.Name = "Imported server"
		}
		if err != nil {
			s.Problem = says(err)
		}
		return s
	}
	in, err := c.enter(root, at)
	if err != nil {
		return unnamed(c.unread(at, err))
	}
	defer in.Close()
	files := source{in}
	if s.Kind, _, err = kindOf(files); err != nil {
		return unnamed(err)
	}
	for _, name := range []string{settingsFile, "bukkit.yml"} {
		if isTooLong(dir, name) {
			return unnamed(notAWorld("its " + name + " is far larger than it should be"))
		}
	}
	named := func(name string) {
		if name = motdName(name); name != "" {
			s.Name = name
		}
	}
	file, locks := filepath.Join(dir, settingsFile), []string{}
	if s.Kind == platform.KindBedrock {
		props, err := platform.ReadBedrockProperties(file)
		if err != nil {
			return unnamed(c.unread(at, err))
		}
		named(platform.GetProp(props, "server-name", ""))
		locks = append(locks, path.Join("worlds", platform.GetProp(props, "level-name", "Bedrock level"), "db", "LOCK"))
	} else {
		props, err := platform.ReadProperties(file)
		if err != nil {
			return unnamed(c.unread(at, err))
		}
		named(platform.GetProp(lastOnly(props), "motd", ""))
		container, level, err := server.WorldSetting(dir)
		if err != nil {
			return unnamed(notAWorld("its world is kept outside the server's folder"))
		}
		world := filepath.ToSlash(filepath.Join(container, level))
		if f, err := files.Open(path.Join(world, levelFile)); err == nil {
			if l, err := readLevel(f); err == nil {
				s.Version = shown(l.version)
			}
			f.Close()
		}
		locks = append(locks, path.Join(world, "session.lock"))
	}
	for _, name := range locks {
		if info, err := in.Lstat(filepath.FromSlash(name)); err == nil && info.Mode().IsRegular() {
			locked, _ := system.FileLocked(filepath.Join(dir, filepath.FromSlash(name)))
			s.Running = s.Running || locked
		}
	}
	return unnamed(nil)
}

// --- Bringing them ---

// Wanted is a server to bring, and what to make of it.
type Wanted struct {
	Path    string `json:"path"`
	Name    string `json:"name"`
	Kind    string `json:"kind"` // only needed where its files don't say
	Version string `json:"version"`
}

// BroughtView is how far one server is.
type BroughtView struct {
	Path string `json:"path"`
	Name string `json:"name"`
	// State is "waiting", "looking", "copying", "unpacking", "checking" or
	// "creating", and in the end "done", "failed" or "stopped".
	State  string `json:"state"`
	Done   int64  `json:"done"`
	Total  int64  `json:"total"` // bytes; 0 if unknown
	Error  string `json:"error"`
	Server string `json:"server"` // the id of the one that was made
	// Found is what was copied, which waits to be created, or was.
	Found *ServerView `json:"found"`
}

// BringView is the servers that are being brought, or were last.
type BringView struct {
	ID      string        `json:"id"`
	Running bool          `json:"running"`
	Create  bool          `json:"create"` // they are created too, and not only copied
	Servers []BroughtView `json:"servers"`
}

// bringing is at most one bringJob: two would only slow each other down.
type bringing struct {
	mu  sync.Mutex
	job *bringJob
}

type bringJob struct {
	id     string
	create bool
	stop   context.CancelFunc

	mu      sync.Mutex
	running bool
	servers []*brought
}

type brought struct {
	want  Wanted
	track tracker
	view  BroughtView // but for how far it is
}

func (j *bringJob) snapshot() BringView {
	j.mu.Lock()
	defer j.mu.Unlock()
	v := BringView{ID: j.id, Running: j.running, Create: j.create}
	for _, b := range j.servers {
		one := b.view
		if one.State == "" {
			one.State, one.Done, one.Total = b.track.now()
		}
		v.Servers = append(v.Servers, one)
	}
	return v
}

// says is an error as a person may see it. One that CraftWarden did not write
// can name files, and stays in the log.
func says(err error) string {
	if _, ours := errors.AsType[apierr.Error](err); !ours && webapi.IsFileError(err) {
		log.Print(err)
		return "something went wrong; CraftWarden's log says what"
	}
	return err.Error()
}

// BringOne copies one server, which then waits to be created as an upload does.
func (m *Uploads) BringOne(from string) (BringView, error) {
	if _, _, _, err := m.reach(from); err != nil {
		return BringView{}, err
	}
	return m.bringAll([]Wanted{{Path: from}}, false, 0)
}

// BringAll copies servers one after another, and creates each. One that fails
// doesn't keep the others from coming.
func (m *Uploads) BringAll(ctx context.Context, want []Wanted, memoryMB int) (BringView, error) {
	var none BringView
	if len(want) == 0 || len(want) > maxAtOnce {
		return none, apierr.Invalid(fmt.Sprintf("choose 1 to %d servers", maxAtOnce))
	}
	// Whatever is wrong with these is better known before the hours of copying.
	versions := map[string][]string{}
	for i, w := range want {
		name, err := server.CleanName(w.Name)
		if err != nil {
			return none, err
		}
		want[i].Name = name
		about := func(err error) error { return apierr.Invalid(name + ": " + says(err)) }
		if _, _, _, err := m.reach(w.Path); err != nil {
			return none, about(err)
		}
		if w.Kind == "" {
			return none, about(apierr.Invalid("choose the type of server it was"))
		}
		if _, known := versions[w.Kind]; !known {
			from, err := m.Installer.Platform(w.Kind)
			if err != nil {
				return none, about(err)
			}
			if m.Installer.Program(w.Kind).Java() {
				if err := server.CheckMemory(memoryMB); err != nil {
					return none, err
				}
			}
			if versions[w.Kind], err = from.Versions(ctx); err != nil {
				return none, err
			}
		}
		if !slices.Contains(versions[w.Kind], w.Version) {
			return none, about(apierr.Invalid("choose a Minecraft version from the list"))
		}
	}
	return m.bringAll(want, true, memoryMB)
}

func (m *Uploads) bringAll(want []Wanted, create bool, memoryMB int) (BringView, error) {
	m.bring.mu.Lock()
	defer m.bring.mu.Unlock()
	if j := m.bring.job; j != nil {
		if j.snapshot().Running {
			return BringView{}, apierr.Conflict("servers are being imported already; wait for that to finish, or stop it")
		}
		m.forget(j)
	}
	ctx, stop := context.WithCancel(m.Ctx)
	j := &bringJob{id: system.RandomHex(8), create: create, stop: stop, running: true}
	for _, w := range want {
		b := &brought{want: w, view: BroughtView{Path: w.Path, Name: w.Name}}
		b.track.at("waiting", nil, 0)
		j.servers = append(j.servers, b)
	}
	m.bring.job = j
	go func() {
		defer stop()
		for _, b := range j.servers {
			found, made, err := m.bringOne(ctx, b, create, memoryMB)
			j.mu.Lock()
			b.view.Found, b.view.Server = found, made
			switch {
			case err == nil:
				b.view.State = "done"
			case ctx.Err() != nil:
				b.view.State = "stopped"
			default:
				b.view.State, b.view.Error = "failed", says(err)
			}
			j.mu.Unlock()
		}
		j.mu.Lock()
		j.running = false
		j.mu.Unlock()
		if !create && ctx.Err() != nil {
			m.forget(j) // stopped just as it was done
		}
	}()
	return j.snapshot(), nil
}

func (m *Uploads) bringOne(ctx context.Context, b *brought, create bool, memoryMB int) (*ServerView, string, error) {
	if err := ctx.Err(); err != nil {
		return nil, "", err
	}
	b.track.at("looking", nil, 0)
	v, err := m.CopyServer(ctx, b.want.Path, &b.track)
	if err != nil {
		return nil, "", err
	}
	if !create {
		return &v, "", nil
	}
	b.track.at("creating", nil, 0)
	made, err := m.CreateServer(ctx, server.Config{Name: b.want.Name, Kind: b.want.Kind, Version: b.want.Version, MemoryMB: memoryMB}, v.UploadID)
	if err != nil {
		m.Drop(v.UploadID)
		return nil, "", err
	}
	m.Note(made.ID, "imported a server", fmt.Sprintf("%s, %s %s", made.Name, made.Kind, made.Version))
	return &v, made.ID, nil
}

// forget deletes what a job copied and nobody created. What is being created
// stays, and is deleted after.
func (m *Uploads) forget(j *bringJob) {
	for _, b := range j.snapshot().Servers {
		if b.Found == nil {
			continue
		}
		m.mu.Lock()
		if u := m.waiting[b.Found.UploadID]; u != nil && !u.busy {
			os.RemoveAll(u.dir)
			delete(m.waiting, b.Found.UploadID)
		}
		m.mu.Unlock()
	}
}

// Bringing is the servers that are being brought, or were last, or nil.
func (m *Uploads) Bringing() *BringView {
	m.bring.mu.Lock()
	defer m.bring.mu.Unlock()
	if m.bring.job == nil {
		return nil
	}
	v := m.bring.job.snapshot()
	if !v.Create && !v.Running && v.Servers[0].Found != nil {
		m.mu.Lock()
		defer m.mu.Unlock()
		if m.waiting[v.Servers[0].Found.UploadID] == nil {
			m.bring.job = nil // it was created, or waited too long
			return nil
		}
	}
	return &v
}

// StopBringing ends what is under way: servers that were made stay, and the one
// being copied is dropped. If nothing is, the last result is forgotten.
func (m *Uploads) StopBringing() {
	m.bring.mu.Lock()
	defer m.bring.mu.Unlock()
	j := m.bring.job
	if j == nil {
		return
	}
	j.stop()
	if v := j.snapshot(); !v.Running {
		m.forget(j)
		m.bring.job = nil
	}
}
