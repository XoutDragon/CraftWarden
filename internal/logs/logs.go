// Package logs is the Logs page: what a server wrote on earlier runs, and its
// crash reports. Who may use the console may read them, as they hold the same.
// So nothing else can be read this way, such as a file a link leads to.
package logs

import (
	"compress/gzip"
	"errors"
	"io"
	"io/fs"
	"os"
	"path"
	"slices"
	"strings"
	"time"

	"craftwarden/internal/apierr"
	"craftwarden/internal/auth"
	"craftwarden/internal/server"
	"craftwarden/internal/system"
	"craftwarden/internal/webapi"
)

const (
	maxLogs     = 500
	maxText     = 1 << 20   // the end of a log, which is what is shown
	maxSecret   = 4 << 10   // more than a secret takes up, even with colours in it
	maxUnpacked = 256 << 20 // read of a packed log at most
)

// File is a log or a crash report.
type File struct {
	Name     string    `json:"name"` // with its folder
	Crash    bool      `json:"crash"`
	Size     int64     `json:"size"` // as it is kept, which can be packed
	Modified time.Time `json:"modified"`
}

// Text is what a log says.
type Text struct {
	Text string `json:"text"`
	Cut  bool   `json:"cut"` // the start is left out
}

func Routes(a *webapi.API, m *server.Manager) {
	m.ForServer(a, "GET /api/servers/{id}/logs", auth.PermLogs, func(s *server.Server, _ *webapi.Call) (any, error) {
		return List(s)
	})
	m.ForServer(a, "GET /api/servers/{id}/logs/text", auth.PermLogs, func(s *server.Server, c *webapi.Call) (any, error) {
		return Read(s, c.R.URL.Query().Get("name"))
	})
}

var folders = []struct {
	name  string
	crash bool
	ends  []string
}{
	{"logs", false, []string{".log", ".log.gz"}},
	{"crash-reports", true, []string{".txt"}},
}

// List is the logs and crash reports of a server, newest first.
func List(s *server.Server) ([]File, error) {
	root, err := s.Root()
	if err != nil {
		return nil, err
	}
	defer root.Close()
	return list(root)
}

func list(root *os.Root) ([]File, error) {
	out := []File{}
	for _, folder := range folders {
		// Lstat, so that a folder elsewhere is not taken for this one.
		if info, err := root.Lstat(folder.name); err != nil || !info.IsDir() {
			continue
		}
		entries, err := fs.ReadDir(root.FS(), folder.name)
		if err != nil {
			return nil, err
		}
		for _, e := range entries {
			if !slices.ContainsFunc(folder.ends, func(end string) bool { return strings.HasSuffix(e.Name(), end) }) {
				continue
			}
			info, err := e.Info() // not of what a link leads to
			if err != nil || !info.Mode().IsRegular() {
				continue
			}
			out = append(out, File{path.Join(folder.name, e.Name()), folder.crash, info.Size(), info.ModTime().UTC()})
		}
	}
	slices.SortFunc(out, func(a, b File) int {
		if c := b.Modified.Compare(a.Modified); c != 0 {
			return c
		}
		return strings.Compare(a.Name, b.Name)
	})
	return out[:min(len(out), maxLogs)], nil
}

// Read gives the end of a log. Only a name from the list is taken.
func Read(s *server.Server, name string) (Text, error) {
	gone := apierr.New(404, "there is no such log any more")
	root, err := s.Root()
	if err != nil {
		return Text{}, err
	}
	defer root.Close()
	all, err := list(root)
	if err != nil {
		return Text{}, err
	}
	if !slices.ContainsFunc(all, func(f File) bool { return f.Name == name }) {
		return Text{}, gone
	}
	f, info, err := system.OpenRegular(root, name)
	if err != nil {
		return Text{}, gone
	}
	defer f.Close()

	var b []byte
	var cut bool
	if strings.HasSuffix(name, ".gz") {
		b, cut, err = unpackEnd(f)
	} else {
		b, cut, err = end(f, info.Size())
	}
	if err != nil {
		return Text{}, err
	}
	if cut { // begin with a whole line
		if _, rest, ok := strings.Cut(string(b), "\n"); ok {
			b = []byte(rest)
		} else { // which may begin inside the network's secret
			b = b[min(len(b), maxSecret):]
		}
	}
	text := server.ColourRE.ReplaceAllString(strings.ToValidUTF8(string(b), "\uFFFD"), "")
	return Text{s.WithoutSecret(text), cut}, nil
}

func end(f *os.File, size int64) ([]byte, bool, error) {
	from := max(0, size-maxText)
	b := make([]byte, size-from)
	n, err := f.ReadAt(b, from)
	if errors.Is(err, io.EOF) { // it was started anew since
		err = nil
	}
	return b[:n], from > 0, err
}

// unpackEnd keeps only the last part while it unpacks, however large the log.
func unpackEnd(f *os.File) ([]byte, bool, error) {
	damaged := apierr.Conflict("this log is damaged and can't be unpacked")
	z, err := gzip.NewReader(f)
	if err != nil {
		return nil, false, damaged
	}
	defer z.Close()
	in := io.LimitReader(z, maxUnpacked+1)
	var last, now []byte
	total := 0
	for {
		now = make([]byte, maxText)
		n, err := io.ReadFull(in, now)
		now = now[:n]
		total += n
		if total > maxUnpacked {
			return nil, false, apierr.Conflict("this log is too large to show; open it from the Files page")
		}
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			break
		}
		if err != nil {
			return nil, false, damaged
		}
		last = now
	}
	b := append(last[:len(last):len(last)], now...)
	return b[max(0, len(b)-maxText):], total > maxText, nil
}
