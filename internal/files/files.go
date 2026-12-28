// Package files is the Files tab: looking at, changing and moving the files of
// a server. It is for admins, who can already add programs to a server and
// download it whole. What it has to keep to is the server's own folder, so a
// link is never followed, and what a running Minecraft has open is left alone.
package files

import (
	"cmp"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"craftwarden/internal/apierr"
	"craftwarden/internal/content"
	"craftwarden/internal/platform"
	"craftwarden/internal/server"
	"craftwarden/internal/system"
)

const (
	maxEntries = 5000
	maxText    = 1 << 20 // a file opened in the browser
	maxUpload  = 4 << 30
	maxName    = 200
)

// What an entry of a folder is.
const (
	kindFolder = "folder"
	kindFile   = "file"
	kindLink   = "link" // never followed
	kindOther  = "other"
)

// Entry is a file or folder in a list.
type Entry struct {
	Name     string    `json:"name"`
	Kind     string    `json:"kind"`
	Size     int64     `json:"size"` // of a file
	Modified time.Time `json:"modified"`
}

// Listing is what is in a folder: its folders first, by name.
type Listing struct {
	Path    string  `json:"path"`
	Entries []Entry `json:"entries"`
	More    bool    `json:"more"` // there are more than are listed
}

// Text is a file opened to be read or changed.
type Text struct {
	Text string `json:"text"`
	// Version goes back with a change, which is refused if the file is another
	// by then.
	Version string `json:"version"`
}

func notThere() error { return apierr.New(404, "there is no file or folder by that name any more") }

// find looks a path up. Each part has to be the name just as the disk has it,
// and every folder on the way a real one. So neither a link, a short Windows
// name (SERVER~1.PRO), other capitals nor a stream (a.txt:b) passes for
// something else.
func find(root *os.Root, p string) (fs.FileInfo, error) {
	if p == "" {
		return root.Lstat(".")
	}
	if !fs.ValidPath(p) || p == "." {
		return nil, notThere()
	}
	at := "."
	parts := strings.Split(p, "/")
	for i, part := range parts {
		names, err := namesIn(root, at)
		if err != nil {
			return nil, err
		}
		if !slices.Contains(names, part) {
			return nil, notThere()
		}
		at = path.Join(at, part)
		info, err := root.Lstat(at)
		if errors.Is(err, fs.ErrNotExist) {
			return nil, notThere()
		}
		if err != nil {
			return nil, err
		}
		if i == len(parts)-1 {
			return info, nil
		}
		if err := isFolder(info, at); err != nil {
			return nil, err
		}
	}
	return nil, notThere()
}

func namesIn(root *os.Root, folder string) ([]string, error) {
	dir, err := root.Open(folder)
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	return dir.Readdirnames(-1)
}

func isFolder(info fs.FileInfo, p string) error {
	if kindOf(info.Mode()) == kindLink {
		return apierr.Conflict(p + " is a link, which CraftWarden doesn't follow")
	}
	if !info.IsDir() {
		return apierr.Conflict(p + " is not a folder")
	}
	return nil
}

func isFile(info fs.FileInfo, p string) error {
	if kindOf(info.Mode()) == kindLink {
		return apierr.Conflict(p + " is a link, which CraftWarden doesn't follow")
	}
	if !info.Mode().IsRegular() {
		return apierr.Conflict(p + " is not a file")
	}
	return nil
}

func kindOf(mode fs.FileMode) string {
	switch {
	case mode.IsDir():
		return kindFolder
	case mode.IsRegular():
		return kindFile
	// Windows has more kinds of link than one, which Go calls irregular.
	case mode&(fs.ModeSymlink|fs.ModeIrregular) != 0:
		return kindLink
	}
	return kindOther
}

// newName accepts a name for a new file that means the same on every system.
func newName(name string) error {
	if name == "" || len(name) > maxName || !utf8.ValidString(name) || strings.ContainsAny(name, `/\:<>"|?*`) ||
		strings.ContainsFunc(name, unicode.IsControl) || strings.HasSuffix(name, ".") || strings.HasSuffix(name, " ") ||
		strings.HasPrefix(name, " ") || content.WindowsDevice.MatchString(name) || !filepath.IsLocal(name) {
		return apierr.Invalid(fmt.Sprintf("%q can't be used as a name; leave out \\ / : * ? \" < > | and a dot or space at the end", apierr.Shorten(name, 60)))
	}
	return nil
}

// placeFor checks where something new would go: a good name in a real folder,
// with nothing there yet. A file system that ignores capitals is asked, so that
// "Eula.txt" counts as taken by eula.txt. there is what has that name, or nil.
func placeFor(root *os.Root, p string) (there fs.FileInfo, err error) {
	if !fs.ValidPath(p) || p == "." {
		return nil, apierr.Invalid("say where it should go")
	}
	folder, name := path.Split(p)
	if err := newName(name); err != nil {
		return nil, err
	}
	folder = strings.TrimSuffix(folder, "/")
	info, err := find(root, folder)
	if err != nil {
		return nil, err
	}
	if err := isFolder(info, folder); err != nil {
		return nil, err
	}
	there, err = root.Lstat(p)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	return there, err
}

func taken(p string) error { return apierr.Conflict(path.Base(p) + " is already there") }

// List is what a folder of the server holds. "" is the server's folder itself.
func List(s *server.Server, p string) (Listing, error) {
	out := Listing{Path: p, Entries: []Entry{}}
	root, err := s.Root()
	if err != nil {
		return out, err
	}
	defer root.Close()
	info, err := find(root, p)
	if err != nil {
		return out, err
	}
	if err := isFolder(info, p); err != nil {
		return out, err
	}
	names, err := namesIn(root, cmp.Or(p, "."))
	if err != nil {
		return out, err
	}
	// By name first, so that what is left out is always the same.
	slices.SortFunc(names, func(a, b string) int {
		return cmp.Or(strings.Compare(strings.ToLower(a), strings.ToLower(b)), strings.Compare(a, b))
	})
	if len(names) > maxEntries {
		names, out.More = names[:maxEntries], true
	}
	for _, name := range names {
		info, err := root.Lstat(path.Join(p, name))
		if err != nil {
			continue // it went meanwhile
		}
		e := Entry{Name: name, Kind: kindOf(info.Mode()), Modified: info.ModTime().UTC()}
		if e.Kind == kindFile {
			e.Size = info.Size()
		}
		out.Entries = append(out.Entries, e)
	}
	slices.SortStableFunc(out.Entries, func(a, b Entry) int {
		rank := func(e Entry) int {
			if e.Kind == kindFolder {
				return 0
			}
			return 1
		}
		return cmp.Compare(rank(a), rank(b))
	})
	return out, nil
}

const settingsFile = "server.properties"

// readable refuses the settings of a running server: the file then holds the
// secret CraftWarden manages that server with.
func readable(s *server.Server, p string) error {
	now := s.Look()
	if p == settingsFile && (!server.Stopped(now.State) && now.State != server.StateFailed || len(now.Unwritten()) > 0) {
		return apierr.Conflict("stop the server to open " + settingsFile + "; its settings are also on the General and Advanced tabs")
	}
	return nil
}

// Open opens a file for reading.
func Open(s *server.Server, p string) (*os.File, fs.FileInfo, error) {
	if err := readable(s, p); err != nil {
		return nil, nil, err
	}
	root, err := s.Root()
	if err != nil {
		return nil, nil, err
	}
	defer root.Close()
	return open(root, p)
}

func open(root *os.Root, p string) (*os.File, fs.FileInfo, error) {
	info, err := find(root, p)
	if err != nil {
		return nil, nil, err
	}
	// Asked before it is opened: opening a pipe would wait for its writer.
	if err := isFile(info, p); err != nil {
		return nil, nil, err
	}
	f, err := root.OpenFile(p, os.O_RDONLY|system.NonBlocking, 0)
	if err != nil {
		return nil, nil, err
	}
	now, err := f.Stat()
	if err == nil && !os.SameFile(info, now) {
		err = apierr.Conflict("the file was replaced meanwhile; try again")
	}
	if err != nil {
		f.Close()
		return nil, nil, err
	}
	return f, now, nil
}

func versionOf(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func checkText(b []byte) error {
	if len(b) > maxText {
		return apierr.New(413, "the file is larger than 1 MB; download it to open it")
	}
	if !utf8.Valid(b) || slices.Contains(b, 0) {
		return apierr.Conflict("that file is not text; download it to open it")
	}
	return nil
}

// Read is a text file's content.
func Read(s *server.Server, p string) (Text, error) {
	f, _, err := Open(s, p)
	if err != nil {
		return Text{}, err
	}
	b, err := readText(f)
	return Text{Text: string(b), Version: versionOf(b)}, err
}

// readText reads and closes a file.
func readText(f *os.File) ([]byte, error) {
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxText+1))
	if err != nil {
		return nil, err
	}
	if err := checkText(b); err != nil {
		return nil, err
	}
	return b, nil
}

// Files at the top of a server that Minecraft writes by itself while it runs,
// from memory: a change would be lost.
var minecraftWrites = []string{settingsFile, "ops.json", "whitelist.json", "banned-players.json", "banned-ips.json",
	"usercache.json", "allowlist.json", "permissions.json"}

// keptOpen is how the names end of programs and databases, which a running
// server keeps open.
var keptOpen = []string{".jar", ".db", ".sqlite", ".sqlite3", ".db3", ".db-wal", ".db-shm", ".db-journal"}

// mayWrite refuses changes to files a running Minecraft has open or writes over.
// replaces says that there is a file there now.
func mayWrite(s *server.Server, now server.Look, root *os.Root, p string, replaces bool) error {
	if server.Stopped(now.State) || now.State == server.StateFailed {
		return nil
	}
	top, _, inside := strings.Cut(p, "/")
	if !inside && slices.ContainsFunc(minecraftWrites, func(name string) bool { return strings.EqualFold(name, p) }) {
		return apierr.Conflict("stop the server first; Minecraft writes over " + p + " while it runs")
	}
	if replaces && slices.Contains(keptOpen, strings.ToLower(path.Ext(p))) {
		return apierr.Conflict("stop the server first; it may be using " + p)
	}
	inUse := func(world string) error {
		return apierr.Conflict("stop the server first; it is using the world in " + world)
	}
	// Any world, whatever the settings say: they can have changed since the
	// start, and plugins open worlds of their own.
	for dir := path.Dir(p); dir != "." && dir != "/"; dir = path.Dir(dir) {
		for _, name := range []string{"level.dat", "session.lock"} {
			if _, err := root.Lstat(path.Join(dir, name)); err == nil {
				return inUse(dir)
			}
		}
	}
	// And the server's own, which may not have those yet.
	worlds, err := server.WorldFolders(s.FilesDir())
	if now.Kind == platform.KindBedrock {
		worlds, err = server.BedrockWorldFolders(s.FilesDir())
	}
	if err != nil {
		return err
	}
	for _, world := range worlds {
		for _, suffix := range []string{"", "_nether", "_the_end"} {
			if strings.EqualFold(top, world+suffix) {
				return inUse(top)
			}
		}
	}
	return nil
}

// change runs fn while nothing else can touch the server's files. Only with
// running does it do so on a server that runs.
func change(m *server.Manager, s *server.Server, running bool, fn func(h server.Held, root *os.Root) error) error {
	// A Minecraft left running by a panel that was killed may have them open.
	if server.Stopped(s.Look().State) {
		if err := s.CheckUnused(); err != nil {
			return err
		}
	}
	defer m.Hub.Notify()
	err := s.Hold(func(h server.Held) error {
		now := h.Look()
		if err := now.Free(); err != nil {
			return err
		}
		if !running && !server.Stopped(now.State) && now.State != server.StateFailed {
			return apierr.Conflict("stop the server first")
		}
		// Opened under the lock, so it is the folder that is there now.
		root, err := s.Root()
		if err != nil {
			return err
		}
		defer root.Close()
		return fn(h, root)
	})
	// The port, the most players and the EULA are read from these files.
	s.RefreshFiles()
	return err
}

func full(s *server.Server, p string) string {
	return filepath.Join(s.FilesDir(), filepath.FromSlash(p))
}

// stage is a folder for a file on its way in, beside the server's files. One
// that is left behind goes when the panel starts.
func stage(s *server.Server) (string, func(), error) {
	dir, err := os.MkdirTemp(s.Dir, "download-*")
	return dir, func() { os.RemoveAll(dir) }, err
}

// putIn moves a file from its stage to its place. Both are named from the
// server's folder, so that no link made since the place was checked leads out
// of there.
func putIn(s *server.Server, tmp, p string) error {
	from, err := filepath.Rel(s.Dir, tmp)
	if err != nil {
		return err
	}
	to, err := filepath.Rel(s.Dir, full(s, p))
	if err != nil {
		return err
	}
	root, err := os.OpenRoot(s.Dir)
	if err != nil {
		return err
	}
	defer root.Close()
	return root.Rename(from, to)
}

// Save writes a text file. version is that of the text that was opened, or ""
// for a new file.
func Save(m *server.Manager, s *server.Server, p, text, version string) (Text, error) {
	b := []byte(text)
	if err := checkText(b); err != nil {
		return Text{}, err
	}
	dir, done, err := stage(s)
	if err != nil {
		return Text{}, err
	}
	defer done()
	tmp := filepath.Join(dir, "text")
	if err := system.WriteFileAtomic(tmp, b); err != nil {
		return Text{}, err
	}
	err = change(m, s, true, func(h server.Held, root *os.Root) error {
		if err := mayWrite(s, h.Look(), root, p, version != ""); err != nil {
			return err
		}
		mode := fs.FileMode(0o644)
		if version == "" {
			if there, err := placeFor(root, p); err != nil {
				return err
			} else if there != nil {
				return taken(p)
			}
		} else {
			f, info, err := open(root, p)
			if err != nil {
				return err
			}
			mode = info.Mode().Perm()
			old, err := readText(f)
			if err != nil {
				return err
			}
			if versionOf(old) != version {
				return apierr.Conflict("the file was changed by something else since you opened it; open it again to see that")
			}
		}
		if err := os.Chmod(tmp, mode); err != nil {
			return err
		}
		if err := putIn(s, tmp, p); err != nil {
			return err
		}
		h.NeedRestart()
		return nil
	})
	return Text{Text: text, Version: versionOf(b)}, err
}

// Upload saves a file from the user's computer and returns its SHA-512. With
// replace, a file that is there goes to the trash.
func Upload(m *server.Manager, s *server.Server, p string, replace bool, body io.Reader) (string, error) {
	// Asked again once it has arrived; this saves sending it for nothing.
	if err := func() error {
		root, err := s.Root()
		if err != nil {
			return err
		}
		defer root.Close()
		if err := mayWrite(s, s.Look(), root, p, replace); err != nil {
			return err
		}
		there, err := placeFor(root, p)
		if err == nil && there != nil && !replace {
			err = taken(p)
		}
		return err
	}(); err != nil {
		return "", err
	}
	dir, done, err := stage(s)
	if err != nil {
		return "", err
	}
	defer done()
	tmp := filepath.Join(dir, "file")
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		return "", err
	}
	left := int64(maxUpload)
	if free, total, ok := m.DiskSpace(dir); ok {
		left = max(0, min(left, free-max(1<<30, total/20)))
	}
	sum := sha512.New()
	n, err := io.Copy(io.MultiWriter(f, sum), io.LimitReader(body, left+1))
	if closed := f.Close(); closed != nil {
		return "", closed
	}
	if n > left {
		return "", apierr.New(413, "the file is larger than 4 GB, or there is not enough room on the disk")
	}
	if err != nil {
		return "", apierr.Invalid("the upload did not arrive whole; try again")
	}
	err = change(m, s, true, func(h server.Held, root *os.Root) error {
		there, err := placeFor(root, p)
		if err != nil {
			return err
		}
		now := h.Look()
		if err := mayWrite(s, now, root, p, there != nil); err != nil {
			return err
		}
		var moved content.Moves
		if there != nil {
			if !replace {
				return taken(p)
			}
			// By the name the disk has, which can differ in its capitals.
			info, err := find(root, p)
			if err != nil {
				return err
			}
			if err := isFile(info, p); err != nil {
				return err
			}
			if err := toTrash(m, s, p, &moved); err != nil {
				return err
			}
		}
		if err := putIn(s, tmp, p); err != nil {
			_ = moved.Undo()
			return err
		}
		h.NeedRestart()
		return nil
	})
	return hex.EncodeToString(sum.Sum(nil)), err
}

// MakeFolder makes an empty folder.
func MakeFolder(m *server.Manager, s *server.Server, p string) error {
	return change(m, s, true, func(h server.Held, root *os.Root) error {
		if err := mayWrite(s, h.Look(), root, p, false); err != nil {
			return err
		}
		there, err := placeFor(root, p)
		if err != nil {
			return err
		}
		if there != nil {
			return taken(p)
		}
		return root.Mkdir(p, 0o755)
	})
}

// Move renames a file or folder, or moves it to another folder of the server.
func Move(m *server.Manager, s *server.Server, from, to string) error {
	return change(m, s, false, func(_ server.Held, root *os.Root) error {
		if from == "" {
			return notThere()
		}
		info, err := find(root, from)
		if err != nil {
			return err
		}
		if strings.HasPrefix(to+"/", from+"/") && to != from {
			return apierr.Invalid("a folder can't go inside itself")
		}
		there, err := placeFor(root, to)
		if err != nil {
			return err
		}
		// Where capitals don't count, a.txt is in the way of A.txt only if it is
		// another file.
		if there != nil && (from == to || !os.SameFile(info, there) || !strings.EqualFold(from, to)) {
			return taken(to)
		}
		return root.Rename(from, to)
	})
}

// Delete moves a file or folder to data/trash. A link goes there itself, and
// what it points to stays.
func Delete(m *server.Manager, s *server.Server, p string) error {
	return change(m, s, false, func(_ server.Held, root *os.Root) error {
		if p == "" {
			return apierr.Invalid("the server's own folder can't be deleted here")
		}
		if _, err := find(root, p); err != nil {
			return err
		}
		return toTrash(m, s, p, &content.Moves{})
	})
}

func toTrash(m *server.Manager, s *server.Server, p string, moved *content.Moves) error {
	trash := filepath.Join(m.DataDir, "trash")
	if err := os.MkdirAll(trash, 0o700); err != nil {
		return err
	}
	name := path.Base(p)
	for len(name) > maxName {
		_, size := utf8.DecodeRuneInString(name)
		name = name[size:]
	}
	return moved.Rename(full(s, p), filepath.Join(trash, time.Now().Format("20060102-150405.000000000-")+s.ID()+"-"+name))
}
