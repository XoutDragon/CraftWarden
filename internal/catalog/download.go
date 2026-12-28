package catalog

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"hash"
	"io"
	"net/http"
	"os"
	"strings"
	"time"
)

// UserAgent is what CraftWarden calls itself when it asks for something. main
// adds the version.
//
// Paper asks for a contact link here. The repository's address goes in once the
// repository is public.
var UserAgent = "craftwarden/dev"

// Downloads fetches answers and files over HTTP.
type Downloads struct {
	Client *http.Client
}

func (d Downloads) Get(ctx context.Context, url string) (*http.Response, error) {
	return d.getWith(ctx, d.Client, url)
}

func (d Downloads) getWith(ctx context.Context, client *http.Client, url string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", UserAgent)
	res, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	if res.StatusCode != http.StatusOK {
		res.Body.Close()
		return nil, &StatusError{req.URL.Host, res.Status, res.StatusCode}
	}
	return res, nil
}

// StatusError is an answer other than 200 from a download service.
type StatusError struct {
	Host, Status string
	Code         int
}

func (e *StatusError) Error() string { return e.Host + " answered " + e.Status }

func (d Downloads) GetJSON(ctx context.Context, url string, out any) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	res, err := d.Get(ctx, url)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	return json.NewDecoder(res.Body).Decode(out)
}

// Download saves url to dest only if its checksum matches.
func (d Downloads) Download(ctx context.Context, url, dest string, h hash.Hash, sum string, progress func(int)) error {
	return d.DownloadLimited(ctx, url, dest, h, sum, 0, progress)
}

// DownloadLimited is Download for a file that may not be larger than limit.
func (d Downloads) DownloadLimited(ctx context.Context, url, dest string, h hash.Hash, sum string, limit int64, progress func(int)) error {
	return d.fetch(ctx, url, dest, h, limit, progress, func(_, got string) error {
		if !strings.EqualFold(got, sum) {
			return errors.New("the file was damaged (checksum mismatch)")
		}
		return nil
	})
}

// DownloadUnverified is for a publisher that gives no checksum. All that can be
// checked is that a whole jar arrived, so it returns the file's SHA-256 to be
// kept on record.
func (d Downloads) DownloadUnverified(ctx context.Context, url, dest string, progress func(int)) (sum string, err error) {
	err = d.fetch(ctx, url, dest, sha256.New(), maxUnverified, progress, func(path, got string) error {
		jar, err := zip.OpenReader(path)
		if err != nil {
			return errors.New("the file was damaged (it is not a jar)")
		}
		sum = got
		return jar.Close()
	})
	return sum, err
}

const maxUnverified = 100 << 20

var ErrFarLarger = errors.New("the file is far larger than expected")

// fetch saves url to dest once check has accepted what arrived. A limit above 0
// caps the size.
func (d Downloads) fetch(ctx context.Context, url, dest string, h hash.Hash, limit int64, progress func(int),
	check func(path, sum string) error) error {
	return d.FetchWith(ctx, d.Client, url, dest, h, limit, progress, check)
}

func (d Downloads) FetchWith(ctx context.Context, client *http.Client, url, dest string, h hash.Hash, limit int64,
	progress func(int), check func(path, sum string) error) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Minute)
	defer cancel()
	res, err := d.getWith(ctx, client, url)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	tmp := dest + ".part"
	f, err := os.Create(tmp)
	if err != nil {
		return err
	}
	defer os.Remove(tmp)
	defer f.Close()
	pw := &ProgressWriter{Total: res.ContentLength, Fn: progress}
	var body io.Reader = res.Body
	if limit > 0 {
		body = io.LimitReader(body, limit+1)
	}
	n, err := io.Copy(io.MultiWriter(f, h, pw), body)
	if err != nil {
		return err
	}
	if limit > 0 && n > limit {
		return ErrFarLarger
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := check(tmp, hex.EncodeToString(h.Sum(nil))); err != nil {
		return err
	}
	return os.Rename(tmp, dest)
}

type ProgressWriter struct {
	done, Total int64
	last        int
	Fn          func(int)
}

func (p *ProgressWriter) Write(b []byte) (int, error) {
	p.done += int64(len(b))
	if p.Total > 0 {
		if pct := int(p.done * 100 / p.Total); pct != p.last {
			p.last = pct
			p.Fn(pct)
		}
	}
	return len(b), nil
}
