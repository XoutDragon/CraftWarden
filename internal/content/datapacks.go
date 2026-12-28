package content

// Datapacks. They live in the world: the ones Minecraft loads in
// <world>/datapacks, and the ones turned off in <world>/datapacks.disabled,
// where it does not look. A folder can't be turned off by renaming it in place,
// as Minecraft loads any folder with a pack.mcmeta.

import (
	"archive/zip"
	"cmp"
	"context"
	"crypto/sha512"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"craftwarden/internal/apierr"
	"craftwarden/internal/platform"
	"craftwarden/internal/server"
)

const (
	DatapacksOn   = "datapacks"
	DatapacksOff  = "datapacks.disabled"
	packMeta      = "pack.mcmeta"
	maxPackMeta   = 64 << 10
	maxPackLength = 300 // characters of a description
	// A zip's list of files is read whole, so it is limited before that: this
	// is room for tens of thousands of files.
	maxPackDirectory = 4 << 20
	minPackEntry     = 46 // bytes one file takes in that list, at the least
	// MenuPack is the datapack a network puts in its worlds. It is not listed.
	MenuPack = "craftwarden-menu"
)

var errPackDirectory = errors.New("the zip lists too many files")

// openPackZip reads a datapack zip's list of files, within a limit.
func openPackZip(r io.ReaderAt, size int64) (*zip.Reader, error) {
	capped := &CappedReader{R: r, Left: maxPackDirectory}
	z, err := zip.NewReader(capped, size)
	if capped.Left < 0 {
		return nil, errPackDirectory
	}
	// Odd names inside are fine to leave: nothing is unpacked here.
	if err != nil && !errors.Is(err, zip.ErrInsecurePath) {
		return nil, err
	}
	// Room is made for as many files as the zip says it has, which costs memory
	// each time it is opened, however few there are.
	if cap(z.File) > maxPackDirectory/minPackEntry {
		return nil, errPackDirectory
	}
	capped.Open = true
	return z, nil
}

func packMetaIn(z *zip.Reader) *zip.File {
	if i := slices.IndexFunc(z.File, func(f *zip.File) bool { return f.Name == packMeta }); i >= 0 {
		return z.File[i]
	}
	return nil
}

// Datapack is one pack in the world, as the UI sees it.
type Datapack struct {
	Name        string `json:"name"` // the file or folder
	Enabled     bool   `json:"enabled"`
	Folder      bool   `json:"folder"`
	Description string `json:"description"`

	// What Modrinth says of it, if it knows the file.
	ProjectID string `json:"projectId"`
	Title     string `json:"title"`
	Version   string `json:"version"`
	Icon      string `json:"icon,omitempty"`
}

// DatapackWorld is the world's folder inside the server's files, with slashes.
func (s *Server) DatapackWorld() (string, error) {
	at := s.Look()
	kind, state := at.Kind, at.State
	if kind == platform.KindBedrock {
		return "", apierr.Conflict("a Bedrock server takes no datapacks")
	}
	if state == server.StateInstalling || state == server.StateFailed {
		return "", apierr.Conflict("finish setting up the server first")
	}
	container, level, err := server.WorldSetting(s.FilesDir())
	if err != nil {
		return "", err
	}
	return filepath.ToSlash(filepath.Join(container, level)), nil
}

var formatCode = regexp.MustCompile("§.")

// describePack reads the description out of a pack.mcmeta. It can be plain
// text or a text component.
func describePack(r io.Reader) string {
	var meta struct {
		Pack struct {
			Description any `json:"description"`
		} `json:"pack"`
	}
	b, err := io.ReadAll(io.LimitReader(r, maxPackMeta))
	if err != nil || json.Unmarshal(b, &meta) != nil {
		return ""
	}
	var text func(v any) string
	text = func(v any) string {
		switch v := v.(type) {
		case string:
			return v
		case []any:
			var out strings.Builder
			for _, part := range v {
				out.WriteString(text(part))
			}
			return out.String()
		case map[string]any:
			return text(v["text"]) + text(v["extra"])
		}
		return ""
	}
	out := []rune(strings.TrimSpace(formatCode.ReplaceAllString(text(meta.Pack.Description), "")))
	return string(out[:min(len(out), maxPackLength)])
}

// isPack reports whether Minecraft would take an entry for a datapack: a zip
// file, or a folder with a pack.mcmeta. It opens nothing.
func isPack(root *os.Root, name string) (info fs.FileInfo, ok bool) {
	info, err := root.Stat(name)
	if err != nil {
		return nil, false
	}
	if info.IsDir() {
		meta, err := root.Stat(name + "/" + packMeta)
		return info, err == nil && meta.Mode().IsRegular()
	}
	return info, info.Mode().IsRegular() && strings.HasSuffix(name, ".zip")
}

// seenPacks remembers what was read from each zip until the file changes, so
// that a list costs little however large the packs are and however many ask.
var seenPacks = struct {
	sync.Mutex
	m map[string]seenPack
}{m: map[string]seenPack{}}

type seenPack struct {
	size             int64
	mod              time.Time
	description, sum string
}

// packReader is held by the one request that reads zips not seen before.
var packReader = make(chan struct{}, 1)

// seePack is readPack with the zip's SHA-512, which is empty for a folder and
// for a file that can't be read.
func seePack(ctx context.Context, root *os.Root, key, name string) (pack Datapack, sum string, ok bool, err error) {
	info, ok := isPack(root, name)
	if !ok || info.IsDir() {
		pack, ok = readPack(root, name)
		return pack, "", ok, nil
	}
	pack.Name = path.Base(name)
	remembered := func() bool {
		seenPacks.Lock()
		defer seenPacks.Unlock()
		seen, known := seenPacks.m[key]
		if !known || seen.size != info.Size() || !seen.mod.Equal(info.ModTime()) {
			return false
		}
		pack.Description, sum = seen.description, seen.sum
		return true
	}
	if remembered() {
		return pack, sum, true, nil
	}
	select {
	case packReader <- struct{}{}:
		defer func() { <-packReader }()
	case <-ctx.Done():
		return pack, "", true, ctx.Err()
	}
	if remembered() { // read by another request meanwhile
		return pack, sum, true, nil
	}
	if pack, ok = readPack(root, name); !ok {
		return pack, "", false, nil
	}
	sum, err = HashFile(root, key, name)
	if err != nil {
		return pack, "", true, nil // it is still listed
	}
	seenPacks.Lock()
	defer seenPacks.Unlock()
	seenPacks.m[key] = seenPack{info.Size(), info.ModTime(), pack.Description, sum}
	return pack, sum, true, nil
}

// readPack is isPack with the pack's description. One that is damaged or too
// large to read is still a pack, without one, so that it can be removed.
func readPack(root *os.Root, name string) (pack Datapack, ok bool) {
	info, ok := isPack(root, name)
	if !ok {
		return pack, false
	}
	pack = Datapack{Name: path.Base(name), Folder: info.IsDir()}
	if info.IsDir() {
		if f, err := root.Open(name + "/" + packMeta); err == nil {
			pack.Description = describePack(f)
			f.Close()
		}
		return pack, true
	}
	f, err := root.Open(name)
	if err != nil {
		return pack, true
	}
	defer f.Close()
	z, err := openPackZip(f, info.Size())
	if err != nil {
		return pack, true
	}
	if meta := packMetaIn(z); meta != nil {
		if r, err := meta.Open(); err == nil {
			pack.Description = describePack(r)
			r.Close()
		}
	}
	return pack, true
}

// Datapacks lists the packs in the server's world. Modrinth is asked which
// zips it knows, wherever they came from.
func (s *Server) Datapacks(ctx context.Context) ([]Datapack, error) {
	list, _, err := s.datapacks(ctx)
	return list, err
}

// datapacks is Datapacks with what Modrinth said of each.
func (s *Server) datapacks(ctx context.Context) ([]Datapack, []Record, error) {
	world, err := s.DatapackWorld()
	if err != nil {
		return nil, nil, err
	}
	root, err := s.Root()
	if err != nil {
		return nil, nil, err
	}
	defer root.Close()
	out := []Datapack{}
	found := map[string]Installed{}
	key := func(p Datapack) string { return fmt.Sprintf("%s enabled=%v", p.Name, p.Enabled) }
	for _, folder := range []string{DatapacksOn, DatapacksOff} {
		in := path.Join(world, folder)
		dir, err := root.Open(in)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, nil, err
		}
		entries, err := dir.ReadDir(-1)
		dir.Close()
		if err != nil {
			return nil, nil, err
		}
		for _, e := range entries {
			// The network's menu is CraftWarden's own, not one to manage here.
			if strings.HasPrefix(e.Name(), ".") || e.Name() == MenuPack {
				continue
			}
			pack, sum, ok, err := seePack(ctx, root, filepath.Join(s.FilesDir(), in, e.Name()), in+"/"+e.Name())
			if err != nil {
				return nil, nil, err
			}
			if !ok {
				continue
			}
			pack.Enabled = folder == DatapacksOn
			out = append(out, pack)
			if sum != "" {
				found[key(pack)] = Installed{Record: Record{SHA512: sum}}
			}
		}
	}
	s.identify(ctx, found)
	s.picture(ctx, found)
	for i, p := range out {
		in := found[key(p)]
		out[i].ProjectID, out[i].Title, out[i].Version, out[i].Icon = in.ProjectID, in.Name, in.Version, in.Icon
	}
	slices.SortFunc(out, func(a, b Datapack) int {
		return cmp.Or(strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)), strings.Compare(a.Name, b.Name))
	})
	records := make([]Record, len(out))
	for i, p := range out {
		records[i] = found[key(p)].Record
	}
	return out, records, nil
}

// changeDatapack runs fn on a pack while the server is stopped and has no job.
// name is the file or folder, and enabled says which of the two it is in.
func (s *Server) changeDatapack(name string, enabled bool, fn func(root *os.Root, world string) error) error {
	if name == "" || name == MenuPack || strings.HasPrefix(name, ".") || strings.ContainsAny(name, `/\`) || !filepath.IsLocal(name) {
		return apierr.New(404, "there is no datapack by that name")
	}
	if _, err := s.DatapackWorld(); err != nil {
		return err
	}
	return s.holdStopped(func(server.Held) error {
		// Read and opened under the lock, so it is the world that is there now.
		container, level, err := server.WorldSetting(s.FilesDir())
		if err != nil {
			return err
		}
		world := filepath.ToSlash(filepath.Join(container, level))
		root, err := s.Root()
		if err != nil {
			return err
		}
		defer root.Close()
		folder := DatapacksOff
		if enabled {
			folder = DatapacksOn
		}
		if _, ok := isPack(root, path.Join(world, folder, name)); !ok {
			return apierr.New(404, "there is no datapack by that name")
		}
		return fn(root, world)
	})
}

// SetDatapack turns a pack on or off by moving it.
func (s *Server) SetDatapack(name string, enabled bool) error {
	// It is in the other folder, unless it is already as asked.
	err := s.changeDatapack(name, !enabled, func(root *os.Root, world string) error {
		from, to := DatapacksOff, DatapacksOn
		if !enabled {
			from, to = to, from
		}
		if err := root.MkdirAll(path.Join(world, to), 0o755); err != nil {
			return err
		}
		_, err := root.Lstat(path.Join(world, to, name))
		if err == nil {
			return bothOnAndOff(name)
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		return root.Rename(path.Join(world, from, name), path.Join(world, to, name))
	})
	if e, ok := errors.AsType[apierr.Error](err); ok && e.Status == 404 {
		return s.changeDatapack(name, enabled, func(*os.Root, string) error { return nil })
	}
	return err
}

// RemoveDatapack moves a pack to data/trash.
func (s *Server) RemoveDatapack(name string, enabled bool) error {
	return s.changeDatapack(name, enabled, func(_ *os.Root, world string) error {
		folder := DatapacksOff
		if enabled {
			folder = DatapacksOn
		}
		to, err := s.trashPath(name)
		if err != nil {
			return err
		}
		return os.Rename(filepath.Join(s.FilesDir(), filepath.FromSlash(world), folder, name), to)
	})
}

// cleanPackName accepts only a plain file name ending in .zip, on every system.
func cleanPackName(name string) error {
	if len(name) > 200 || len(name) <= len(".zip") || !strings.HasSuffix(name, ".zip") ||
		strings.HasPrefix(name, ".") || strings.ContainsAny(name, `/\:<>"|?*`) ||
		strings.ContainsFunc(name, unicode.IsControl) || WindowsDevice.MatchString(name) || !filepath.IsLocal(name) {
		return apierr.Invalid(fmt.Sprintf("%q is not a file name CraftWarden accepts; it has to be a plain name ending in .zip", name))
	}
	return nil
}

// checkPack refuses a file that is no datapack, wherever it came from, or whose
// list of files is too long to be read each time the packs are listed.
func checkPack(f io.ReaderAt, size int64) error {
	z, err := openPackZip(f, size)
	if errors.Is(err, errPackDirectory) {
		return apierr.Invalid("that zip lists too many files to be read; a datapack has far fewer")
	}
	if err != nil {
		return apierr.Invalid("that file is not a zip")
	}
	if packMetaIn(z) == nil {
		return apierr.Invalid("that zip has no pack.mcmeta at its top, so Minecraft would not load it; zip the pack's contents, not the folder around them")
	}
	return nil
}

// placePack moves a checked zip into the world, turned on. ownJob says the
// server's job is the one adding it.
func (s *Server) placePack(from, name string, ownJob bool) error {
	return s.Hold(func(h server.Held) error {
		ready := h.Look().Free
		if ownJob {
			ready = h.Look().Usable
		}
		if err := ready(); err != nil {
			return err
		}
		// Read again: a restore may have brought another world or level-name.
		container, level, err := server.WorldSetting(s.FilesDir())
		if err != nil {
			return err
		}
		world := filepath.ToSlash(filepath.Join(container, level))
		root, err := s.Root()
		if err != nil {
			return err
		}
		defer root.Close()
		if err := root.MkdirAll(path.Join(world, DatapacksOn), 0o755); err != nil {
			return err
		}
		if err := packFree(root, world, name); err != nil {
			return err
		}
		if err := os.Rename(from, filepath.Join(s.FilesDir(), filepath.FromSlash(world), DatapacksOn, name)); err != nil {
			return err
		}
		h.NeedRestart()
		return nil
	})
}

// packFree refuses a name that is already there, on or off.
func packFree(root *os.Root, world, name string) error {
	for _, folder := range []string{DatapacksOn, DatapacksOff} {
		_, err := root.Lstat(path.Join(world, folder, name))
		if err == nil {
			return apierr.Conflict(name + " is already there; remove it first")
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	return nil
}

// UploadDatapack saves a .zip sent from the user's computer into the world and
// returns its SHA-512. A running server takes it in at its next start.
func (s *Server) UploadDatapack(name string, body io.Reader) (string, error) {
	if err := cleanPackName(name); err != nil {
		return "", err
	}
	if _, err := s.DatapackWorld(); err != nil {
		return "", err
	}
	stage, err := os.MkdirTemp(s.Dir, "download-*")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(stage)
	tmp := filepath.Join(stage, name)
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o644)
	if err != nil {
		return "", err
	}
	defer f.Close()
	sum := sha512.New()
	n, err := io.Copy(io.MultiWriter(f, sum), io.LimitReader(body, MaxUpload+1))
	if err != nil {
		return "", apierr.Invalid("the upload did not arrive whole; try again")
	}
	if n > MaxUpload {
		return "", apierr.New(413, "the file is larger than 200 MB")
	}
	if err := checkPack(f, n); err != nil {
		return "", err
	}
	if err := f.Close(); err != nil {
		return "", err
	}

	defer s.all.Hub.Notify()
	if err := s.placePack(tmp, name, false); err != nil {
		return "", err
	}
	return hex.EncodeToString(sum.Sum(nil)), nil
}

// CappedReader stops the zip package reading a table of contents without end.
// The cap is lifted once the zip is open.
type CappedReader struct {
	R    io.ReaderAt
	Left int64
	Open bool
}

func (c *CappedReader) ReadAt(b []byte, off int64) (int, error) {
	if !c.Open {
		if c.Left -= int64(len(b)); c.Left < 0 {
			return 0, errors.New("the zip's table of contents is too large")
		}
	}
	return c.R.ReadAt(b, off)
}
