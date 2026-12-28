package platform

import (
	"archive/zip"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// unzip unpacks a .zip, dropping its single top-level folder. An archive with
// a path that is absolute or leads outside is refused, and os.Root keeps every
// write inside dest.
func unzip(archive, dest string) error {
	z, err := zip.OpenReader(archive)
	// Go reports unsafe names this way when asked to; we check them ourselves.
	if err != nil && !errors.Is(err, zip.ErrInsecurePath) {
		return err
	}
	defer z.Close()
	if err := os.MkdirAll(dest, 0o755); err != nil {
		return err
	}
	root, err := os.OpenRoot(dest)
	if err != nil {
		return err
	}
	defer root.Close()
	for _, f := range z.File {
		if !filepath.IsLocal(strings.TrimSuffix(f.Name, "/")) {
			return fmt.Errorf("the archive has an unsafe path: %q", f.Name)
		}
		_, name, _ := strings.Cut(strings.TrimPrefix(f.Name, "./"), "/")
		if name = strings.TrimSuffix(name, "/"); name == "" {
			continue
		}
		switch mode := f.Mode(); {
		case mode.IsDir():
			err = root.MkdirAll(name, 0o755)
		case mode.IsRegular():
			if err = root.MkdirAll(filepath.Dir(name), 0o755); err == nil {
				err = unzipFile(root, f, name)
			}
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func unzipFile(root *os.Root, f *zip.File, name string) error {
	in, err := f.Open()
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := root.OpenFile(name, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, f.Mode()&0o755|0o600)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	return errors.Join(err, out.Close())
}
