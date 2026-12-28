package webapi

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"mime"
	"net/http"
	"path"
	"strings"
	"time"
)

type staticFile struct {
	kind         string
	plain, small []byte // small is packed with gzip, or nil when that saves nothing
	tag          string
}

// static serves the files of the UI. A browser keeps each and asks whether it
// has changed, which the tag, made from what is in it, answers.
func static(web fs.FS) http.Handler {
	files := map[string]staticFile{}
	err := fs.WalkDir(web, ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		plain, err := fs.ReadFile(web, name)
		if err != nil {
			return err
		}
		f := staticFile{kind: mime.TypeByExtension(path.Ext(name)), plain: plain}
		// What the computer's own list of types says can be missing or wrong.
		if kind := kinds[path.Ext(name)]; kind != "" {
			f.kind = kind
		} else if f.kind == "" {
			f.kind = "application/octet-stream"
		}
		sum := sha256.Sum256(plain)
		f.tag = hex.EncodeToString(sum[:8])
		var out bytes.Buffer
		z, _ := gzip.NewWriterLevel(&out, gzip.BestCompression)
		z.Write(plain)
		z.Close()
		if out.Len() < len(plain)*9/10 {
			f.small = out.Bytes()
		}
		files["/"+name] = f
		return nil
	})
	if err != nil {
		panic("the UI's files can't be read: " + err.Error()) // they are in the program
	}
	files["/"] = files["/index.html"]

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f, ok := files[r.URL.Path]
		if !ok || f.plain == nil {
			http.NotFound(w, r)
			return
		}
		h := w.Header()
		h.Set("Content-Type", f.kind)
		h.Set("Vary", "Accept-Encoding")
		body, tag := f.plain, f.tag
		if f.small != nil && TakesGzip(r.Header.Get("Accept-Encoding")) {
			body, tag = f.small, f.tag+"-gz"
			h.Set("Content-Encoding", "gzip")
		}
		h.Set("ETag", `"`+tag+`"`)
		http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(body))
	})
}

var kinds = map[string]string{
	".html": "text/html; charset=utf-8", ".css": "text/css; charset=utf-8", ".js": "text/javascript; charset=utf-8",
	".svg": "image/svg+xml", ".png": "image/png", ".woff2": "font/woff2", ".txt": "text/plain; charset=utf-8",
}

// TakesGzip reads an Accept-Encoding header, where "gzip;q=0" is a refusal.
func TakesGzip(accepts string) bool {
	for part := range strings.SplitSeq(accepts, ",") {
		name, q, _ := strings.Cut(part, ";")
		if strings.EqualFold(strings.TrimSpace(name), "gzip") {
			q = strings.ReplaceAll(q, " ", "")
			return strings.Trim(strings.TrimPrefix(strings.ToLower(q), "q="), "0.") != "" || q == ""
		}
	}
	return false
}
