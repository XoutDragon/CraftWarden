package world

// Moving an uploaded world into a server.

import (
	"errors"
	"io/fs"
	"log"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"craftwarden/internal/apierr"
	"craftwarden/internal/content"
	"craftwarden/internal/modpack"
	"craftwarden/internal/platform"
	"craftwarden/internal/server"
	"craftwarden/internal/system"
)

// besides are the folders Paper keeps the Nether and the End in, next to the
// world's own.
var besides = []string{"_nether", "_the_end"}

// Chosen is one world of an upload, which nothing else can use until Release.
type Chosen struct {
	Found
	m   *Uploads
	id  string
	u   *upload
	dir string
	// gone says that the world has been moved out of the upload.
	gone bool
}

// Choose claims a world of an upload. path is the world's, as Found has it.
func (m *Uploads) Choose(id, path string) (*Chosen, error) {
	u, err := m.take(id, true)
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(u.worlds, func(w Found) bool { return w.Path == path })
	if i < 0 {
		m.release(u)
		return nil, apierr.Invalid("choose one of the worlds in the upload")
	}
	return &Chosen{Found: u.worlds[i], m: m, id: id, u: u, dir: filepath.Join(u.dir, filepath.FromSlash(path))}, nil
}

// Release lets others use the upload again. If its world went into a server that
// could not be made after all, there is nothing left to use.
func (c *Chosen) Release() {
	if c.gone {
		c.m.Drop(c.id)
		return
	}
	c.m.release(c.u)
}

// Used deletes what is left of the upload.
func (c *Chosen) Used() { c.m.Drop(c.id) }

// Fits refuses a world that a server of this version can't open. of is what has
// that version, in words.
func (c *Chosen) Fits(version, of string) error { return fits(c.Version, version, of) }

func fits(world, version, of string) error {
	switch {
	case world == "":
		return nil // too old to say; it is converted
	case !modpack.MinecraftVersionRE.MatchString(world):
		return notAWorld("it was last saved by " + shown(world) + ", which is not a full release of Minecraft")
	case platform.CompareVersions(world, version) > 0:
		return notAWorld("it was saved by Minecraft " + world + ", which is newer than " + of + "'s " + version + ". Update " + of + " first")
	}
	return nil
}

// PlaceNew moves the world into the files of a server that is being made.
func (c *Chosen) PlaceNew(files, kind string, skip []string) (err error) {
	left := filepath.Join(c.m.UploadsDir(), "left-"+system.RandomHex(12))
	defer os.RemoveAll(left)
	var done content.Moves
	defer func() {
		if err != nil {
			_ = done.Undo()
		}
	}()
	if err := os.Mkdir(left, 0o700); err != nil {
		return err
	}
	if err := c.leaveOut(skip, left, done.Rename); err != nil {
		return err
	}
	err = c.place(filepath.Join(files, "world"), kind, done.Rename)
	c.gone = err == nil
	return err
}

// checkSkip refuses names that are not of something in the datapacks folder.
func checkSkip(skip []string) error {
	for _, pack := range skip {
		if pack == "" || pack != filepath.Base(pack) || pack == "." || pack == ".." {
			return apierr.Invalid("that is not one of the world's data packs")
		}
	}
	return nil
}

// notOurs are the data packs that belong to the server a world was on.
var notOurs = []string{content.MenuPack, "bukkit"}

// leaveOut takes out what must not come along: the data packs in skip, and what
// belongs to the server the world was on. It goes to the folder to rather than
// away, so that another try finds the upload whole.
func (c *Chosen) leaveOut(skip []string, to string, rename func(from, to string) error) error {
	if err := checkSkip(skip); err != nil {
		return err
	}
	out := []string{"session.lock"}
	for _, pack := range slices.Concat(skip, notOurs) {
		out = append(out, filepath.Join(content.DatapacksOn, pack))
	}
	for i, name := range out {
		from := filepath.Join(c.dir, name)
		if there, err := exists(from); err != nil {
			return err
		} else if !there {
			continue
		}
		if err := rename(from, filepath.Join(to, strconv.Itoa(i))); err != nil {
			return err
		}
	}
	return nil
}

func exists(p string) (bool, error) {
	_, err := os.Lstat(p)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

// place moves the world to the folder to, using rename for what ends up in the
// server.
func (c *Chosen) place(to, kind string, rename func(from, to string) error) error {
	for _, suffix := range besides {
		beside := c.dir + suffix
		if _, err := os.Stat(beside); err != nil || c.Path == "" {
			continue
		}
		if kind == platform.KindPaper {
			// Paper keeps them this way, and newer ones move them in itself.
			if err := rename(beside, to+suffix); err != nil {
				return err
			}
			continue
		}
		for _, dim := range []string{"DIM-1", "DIM1"} {
			have := filepath.Join(beside, dim)
			if _, err := os.Stat(have); err != nil {
				continue
			}
			want := filepath.Join(c.dir, dim)
			if _, err := os.Stat(want); errors.Is(err, fs.ErrNotExist) {
				if err := os.Rename(have, want); err != nil {
					return err
				}
			}
		}
	}
	return rename(c.dir, to)
}

// View is the world a server has, or would make at its next start.
type View struct {
	Folder  string `json:"folder"` // inside the server's files
	Exists  bool   `json:"exists"`
	Name    string `json:"name"`
	Version string `json:"version"` // the Minecraft that last saved it, if known
	// Blocked says why no world can be imported, whatever the server's state.
	Blocked string `json:"blocked"`
	// CanStopCommandBlocks says whether this Minecraft has a setting that keeps a
	// map's command blocks from running.
	CanStopCommandBlocks bool `json:"canStopCommandBlocks"`
}

// commandBlocks is the setting for them. Minecraft 1.21.9 made it a game rule
// of the world, which is on until someone in the game turns it off.
const commandBlocks = "enable-command-block"

func canStopCommandBlocks(version string) bool {
	return platform.CompareVersions(version, "1.21.9") < 0
}

// worldPath is the world's folder inside the server's files, with slashes.
func worldPath(s *server.Server) (string, error) {
	container, level, err := server.WorldSetting(s.FilesDir())
	if err != nil {
		return "", err
	}
	at := filepath.ToSlash(filepath.Join(container, level))
	if at == "." {
		return "", apierr.Conflict("the world has no folder of its own; set level-name on the Advanced tab")
	}
	return at, nil
}

func takesWorlds(s *server.Server) error {
	if s.Config().Kind == platform.KindBedrock {
		return apierr.Conflict("a Bedrock server can't open Java Edition worlds")
	}
	return nil
}

// Of is the world of a server.
func (m *Uploads) Of(s *server.Server) (View, error) {
	var v View
	if err := takesWorlds(s); err != nil {
		return v, err
	}
	at, err := worldPath(s)
	if err != nil {
		return v, err
	}
	v.Folder, v.CanStopCommandBlocks = at, canStopCommandBlocks(s.Config().Version)
	root, err := os.OpenRoot(s.FilesDir())
	if err != nil {
		return v, err
	}
	defer root.Close()
	_, err = freeFor(root, at)
	if err != nil {
		if _, ours := errors.AsType[apierr.Error](err); !ours {
			return v, err
		}
		v.Blocked = err.Error()
	}
	file := path.Join(at, "level.dat")
	info, err := root.Lstat(file)
	if err != nil || !info.Mode().IsRegular() {
		return v, nil
	}
	v.Exists = true
	f, err := root.Open(file)
	if err != nil {
		return v, nil
	}
	defer f.Close()
	// One at a time: anyone who may look can ask, and the file can be a stranger's.
	m.reading.Lock()
	defer m.reading.Unlock()
	// One Minecraft is writing, or that is damaged, is still there.
	if l, err := readLevel(f); err == nil {
		v.Name, v.Version = shown(l.name), shown(l.version)
	}
	return v, nil
}

// freeFor refuses a place that holds a world, or anything else that an import
// would mix with. Datapacks added before the first start may be there, and are
// returned.
func freeFor(root *os.Root, at string) (packs []string, err error) {
	for _, suffix := range append([]string{""}, besides...) {
		name := at + suffix
		info, err := root.Lstat(name)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		taken := apierr.Conflict("the server already has a world, in the folder " + name + "; to import another, first delete that folder on the Files tab, which moves it to the trash")
		if suffix != "" || !info.IsDir() {
			return nil, taken
		}
		dir, err := root.Open(name)
		if err != nil {
			return nil, err
		}
		inside, err := dir.ReadDir(-1)
		dir.Close()
		if err != nil {
			return nil, err
		}
		for _, e := range inside {
			if !e.IsDir() || e.Name() != content.DatapacksOn && e.Name() != content.DatapacksOff {
				return nil, taken
			}
			dir, err := root.Open(path.Join(name, e.Name()))
			if err != nil {
				return nil, err
			}
			list, err := dir.Readdirnames(-1)
			dir.Close()
			if err != nil {
				return nil, err
			}
			for _, pack := range list {
				packs = append(packs, e.Name()+"/"+pack)
			}
		}
	}
	return packs, nil
}

// Choice says which uploaded world to import, and how.
type Choice struct {
	UploadID  string   `json:"uploadId"`
	World     string   `json:"world"` // its path in the upload
	SkipPacks []string `json:"skipPacks"`
	// CommandBlocks lets the map's command blocks run. Without it an import is
	// refused where nothing would stop them.
	CommandBlocks bool `json:"commandBlocks"`
}

// Import gives a stopped server that has no world yet an uploaded one.
func (m *Uploads) Import(s *server.Server, in Choice) (err error) {
	if err := takesWorlds(s); err != nil {
		return err
	}
	c, err := m.Choose(in.UploadID, in.World)
	if err != nil {
		return err
	}
	defer c.Release()
	// Everything is asked before anything is touched, and once more when nothing
	// else can change the server.
	if err := s.Hold(func(h server.Held) error {
		_, err := c.ready(s, h, in)
		return err
	}); err != nil {
		return err
	}
	if err := s.CheckUnused(); err != nil {
		return err
	}
	set := func(value string) error {
		if !canStopCommandBlocks(s.Config().Version) {
			return nil
		}
		return s.SetProperties([]platform.Property{{Key: commandBlocks, Value: value}})
	}
	// Turned off before the map is there, and on only once it is.
	if !in.CommandBlocks {
		if err := set("false"); err != nil {
			return err
		}
	}
	err = s.Hold(func(h server.Held) error {
		at, err := c.ready(s, h, in)
		if err != nil {
			return err
		}
		return c.moveIn(s, at, h.Look().Kind, in.SkipPacks)
	})
	if halfway, ok := errors.AsType[halfwayError](err); ok {
		// Nothing can start or change the server until this is settled.
		if err := m.Recover(s); err != nil {
			return errors.Join(halfway, err)
		}
	} else if err != nil {
		return err
	}
	c.Used()
	if in.CommandBlocks {
		if err := set("true"); err != nil {
			return apierr.Conflict("the world is in place, but command blocks could not be turned on: " + err.Error())
		}
	}
	return nil
}

// ready says whether the world can go into the server now, and where. It
// changes nothing.
func (c *Chosen) ready(s *server.Server, h server.Held, in Choice) (at string, err error) {
	now := h.Look()
	if err := now.Free(); err != nil {
		return "", err
	}
	if now.State == server.StateFailed || now.State == server.StateInstalling {
		return "", apierr.Conflict("finish setting up the server first")
	}
	if !server.Stopped(now.State) {
		return "", apierr.Conflict("stop the server first")
	}
	if err := c.Fits(now.Version, "the server"); err != nil {
		return "", err
	}
	if !in.CommandBlocks && !canStopCommandBlocks(now.Version) {
		return "", apierr.Conflict("Minecraft " + now.Version + " has no setting that stops a map's command blocks; import it only if they may run")
	}
	if err := checkSkip(in.SkipPacks); err != nil {
		return "", err
	}
	root, at, err := placeIn(s)
	if err != nil {
		return "", err
	}
	defer root.Close()
	packs, err := freeFor(root, at)
	if err != nil {
		return "", err
	}
	left := slices.Concat(in.SkipPacks, notOurs)
	for _, pack := range packs {
		_, name, _ := strings.Cut(pack, "/")
		for _, folder := range []string{content.DatapacksOn, content.DatapacksOff} {
			if folder == content.DatapacksOn && slices.Contains(left, name) {
				continue
			}
			if there, err := exists(filepath.Join(c.dir, folder, name)); err != nil {
				return "", err
			} else if there {
				return "", apierr.Conflict("the server and the map both have a datapack called " + name + "; remove the server's on the Datapacks tab, or leave out the map's")
			}
		}
	}
	return at, nil
}

// placeIn opens the server's files and says where in them the world goes, which
// is not reached through any link.
func placeIn(s *server.Server) (*os.Root, string, error) {
	at, err := worldPath(s)
	if err != nil {
		return nil, "", err
	}
	root, err := os.OpenRoot(s.FilesDir())
	if err != nil {
		return nil, "", err
	}
	for p := path.Dir(at); p != "."; p = path.Dir(p) {
		info, err := root.Lstat(p)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil || !info.IsDir() {
			root.Close()
			return nil, "", apierr.Conflict("the folder " + p + " is a link, which CraftWarden doesn't follow")
		}
	}
	return root, at, nil
}

// staging is the folder a map waits in beside the server's files while it is
// being put in place. Once it is there under this name the import is finished,
// whatever happens: by Recover, if CraftWarden or the computer stops. So the
// server's own datapacks are never anywhere that is emptied.
const staging = "importing"

// halfwayError says that a map is partly in place and could not be taken back.
type halfwayError struct{ error }

// moveIn puts the world in its place, or leaves everything as it was, unless it
// says that it is halfway. The server is held.
func (c *Chosen) moveIn(s *server.Server, at, kind string, skip []string) (err error) {
	if err := os.MkdirAll(filepath.Join(s.FilesDir(), filepath.FromSlash(path.Dir(at))), 0o755); err != nil {
		return err
	}
	var done content.Moves
	next := filepath.Join(c.m.UploadsDir(), "import-"+system.RandomHex(12))
	left := filepath.Join(next, "left-out")
	defer func() {
		if _, halfway := errors.AsType[halfwayError](err); err == nil || halfway {
			return
		}
		if done.Undo() == nil {
			os.RemoveAll(next)
		}
	}()
	if err := os.MkdirAll(left, 0o700); err != nil {
		return err
	}
	if err := c.leaveOut(skip, left, done.Rename); err != nil {
		return err
	}
	if err := c.place(filepath.Join(next, "world"), kind, done.Rename); err != nil {
		return err
	}
	system.SyncDirs(next)
	if err := done.Rename(next, filepath.Join(s.Dir, staging)); err != nil {
		return err
	}
	system.SyncDir(s.Dir)
	return finish(s)
}

// finish moves what is in staging to its place. It can be stopped anywhere and
// run again. If it fails it undoes its own moves. The server is held.
func finish(s *server.Server) (err error) {
	staged := filepath.Join(s.Dir, staging)
	root, at, err := placeIn(s)
	if err != nil {
		return err
	}
	defer root.Close()
	var done content.Moves
	defer func() {
		if err != nil {
			if stuck := done.Undo(); stuck != nil {
				err = halfwayError{errors.Join(err, stuck)}
			}
		}
	}()
	to := filepath.Join(s.FilesDir(), filepath.FromSlash(at))
	world := filepath.Join(staged, "world")
	if there, err := exists(world); err != nil {
		return err
	} else if there {
		packs, err := freeFor(root, at)
		if err != nil {
			return err
		}
		for _, pack := range packs {
			pack = filepath.FromSlash(pack)
			if err := os.MkdirAll(filepath.Dir(filepath.Join(world, pack)), 0o755); err != nil {
				return err
			}
			if err := done.Rename(filepath.Join(to, pack), filepath.Join(world, pack)); err != nil {
				return err
			}
		}
		// What is left there is one or two empty folders. They are set aside, as a
		// rename can't replace a folder everywhere.
		if there, err := exists(to); err != nil {
			return err
		} else if there {
			if err := done.Rename(to, filepath.Join(staged, "before-"+system.RandomHex(12))); err != nil {
				return err
			}
		}
		if err := done.Rename(world, to); err != nil {
			return err
		}
	}
	for _, suffix := range besides {
		if there, err := exists(world + suffix); err != nil {
			return err
		} else if !there {
			continue
		}
		if there, err := exists(to + suffix); err != nil {
			return err
		} else if there {
			return apierr.Conflict("the server already has a folder " + at + suffix)
		}
		if err := done.Rename(world+suffix, to+suffix); err != nil {
			return err
		}
	}
	system.SyncDirs(filepath.Join(to, content.DatapacksOn))
	system.SyncDir(to)
	system.SyncDir(filepath.Dir(to))
	// The map is in place; a rest that can't be deleted now goes at the next start.
	if err := os.RemoveAll(staged); err != nil {
		log.Print(err)
	}
	return nil
}

// Recover finishes an import that was interrupted. Until it can, the server is
// marked stuck. A server that got another world meanwhile keeps that one, and
// the map goes to the trash.
func (m *Uploads) Recover(s *server.Server) error {
	staged := filepath.Join(s.Dir, staging)
	if there, err := exists(staged); err == nil && !there {
		return nil
	}
	err := s.CheckUnused()
	if err == nil {
		if err = s.Hold(func(server.Held) error { return finish(s) }); err == nil {
			s.Say("Importing a map was interrupted. It is finished now, and the map is in place.")
		}
		if refused, ok := errors.AsType[apierr.Error](err); ok {
			trash := filepath.Join(m.DataDir, "trash")
			name := time.Now().Format("20060102-150405-") + s.ID() + "-import"
			if err = os.MkdirAll(trash, 0o700); err == nil {
				err = os.Rename(staged, filepath.Join(trash, name))
			}
			if err == nil {
				s.Say("Importing a map was interrupted and could not be finished: " + refused.Error() + ". The map is in data/trash/" + name + ".")
			}
		}
	}
	if err == nil {
		s.SetStuck("")
		return nil
	}
	why := errors.New(strings.ReplaceAll(err.Error(), m.DataDir, "data"))
	s.SetStuck("importing a map was interrupted and has not been finished: " + why.Error() + ". Fix that, then start the server or restart CraftWarden")
	return why
}
