package modpack

// Installing a modpack. Everything is put together in a temporary folder beside
// the server's files and moved into place once all of it has arrived.

import (
	"context"
	"crypto/sha512"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"craftwarden/internal/catalog"
	"craftwarden/internal/content"
	"craftwarden/internal/platform"
	"craftwarden/internal/server"
)

// Packs are modpacks: the ones that are offered, and the ones that arrived and
// have no server yet.
type Packs struct {
	*server.Manager
	mods *content.Mods

	// Where a pack's files may come from, and how large they may be.
	packSources *packSources
	packLimits  Limits

	// uploads are the packs that have no server yet. They are forgotten when
	// the panel stops, or after UploadLifetime.
	uploads        uploads
	UploadLifetime time.Duration
}

type uploads struct {
	mu sync.Mutex
	m  map[string]*PackUpload
}

func New(m *server.Manager, mods *content.Mods) *Packs {
	return &Packs{Manager: m, mods: mods, packSources: newPackSources(), packLimits: defaultPackLimits,
		uploads: uploads{m: map[string]*PackUpload{}}, UploadLifetime: server.UploadLifetime}
}

// OpenMrpack opens a Modrinth pack within what is allowed here.
func (m *Packs) OpenMrpack(file string) (*Pack, error) {
	return openPack(file, m.packLimits, m.packSources)
}

// MaxUnpacked is how much one pack may put on the disk.
func (m *Packs) MaxUnpacked() int64 { return m.packLimits.unpacked }

// Of is a server together with the modpack it is set up from.
func (m *Packs) Of(s *server.Server) *serverPacks { return &serverPacks{s, m} }

type serverPacks struct {
	*server.Server
	all *Packs
}

const (
	// sourcePack is a file a modpack brought that Modrinth does not know.
	sourcePack = "modpack"
	// packName is where a server keeps its pack until it is set up.
	packName = "pack.mrpack"
)

// packSources is where a pack may have files downloaded from.
type packSources struct {
	scheme    string
	hosts     []string // the four the format allows; the first is Modrinth's
	redirects []string // where those may send us on to
	client    *http.Client
}

func newPackSources() *packSources {
	p := &packSources{
		scheme: "https",
		hosts:  []string{"cdn.modrinth.com", "github.com", "raw.githubusercontent.com", "gitlab.com"},
		// Where GitHub keeps release files and source archives.
		redirects: []string{"objects.githubusercontent.com", "release-assets.githubusercontent.com", "codeload.github.com"},
	}
	p.client = &http.Client{CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) >= 5 {
			return errors.New("too many redirects")
		}
		// Nor may Modrinth's address hand on to somewhere else: its files
		// are trusted as Modrinth's.
		if !p.allowed(req.URL, true) || p.isModrinth(via[0].URL) && !p.isModrinth(req.URL) {
			return fmt.Errorf("the download was redirected to %s, which is not allowed", req.URL.Host)
		}
		return nil
	}}
	return p
}

func (p *packSources) allowed(u *url.URL, redirected bool) bool {
	is := func(host string) bool { return strings.EqualFold(u.Host, host) }
	return u.Scheme == p.scheme && u.User == nil &&
		(slices.ContainsFunc(p.hosts, is) || redirected && slices.ContainsFunc(p.redirects, is))
}

func (p *packSources) isModrinth(u *url.URL) bool { return strings.EqualFold(u.Host, p.hosts[0]) }

// download saves one listed file at its path in root, and only if its size and
// SHA-512 are as the pack says.
func (p *packSources) download(ctx context.Context, root *os.Root, file File) error {
	var err error
	for _, address := range file.Downloads {
		if err = p.downloadFrom(ctx, root, address, file); err == nil {
			return nil
		}
	}
	return err
}

func (p *packSources) downloadFrom(ctx context.Context, root *os.Root, address string, file File) (err error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", catalog.UserAgent)
	res, err := p.client.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return &catalog.StatusError{Host: req.URL.Host, Status: res.Status, Code: res.StatusCode}
	}
	out, err := root.OpenFile(file.Path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	defer func() {
		err = errors.Join(err, out.Close())
		if err != nil {
			_ = root.Remove(file.Path)
		}
	}()
	h := sha512.New()
	n, err := io.Copy(io.MultiWriter(out, h), io.LimitReader(res.Body, file.FileSize+1))
	switch {
	case err != nil:
		return err
	case n != file.FileSize:
		return errors.New("the file is not the size the pack says")
	case !strings.EqualFold(hex.EncodeToString(h.Sum(nil)), file.Hashes["sha512"]):
		return errors.New("the file was damaged (checksum mismatch)")
	}
	return nil
}

// InstallPack sets the server up from its pack and returns what the platform
// installed.
func (s *serverPacks) InstallPack(ctx context.Context, ref server.PackRef, report func(string, int)) (platform.Result, error) {
	var none platform.Result
	m := s.all.Manager
	file := filepath.Join(s.Dir, packName)
	if _, err := os.Stat(file); errors.Is(err, fs.ErrNotExist) {
		if ref.VersionID == "" {
			return none, errors.New("the uploaded pack is gone; delete this server and import the pack again")
		}
		report("Downloading the modpack", 0)
		if err := s.all.DownloadPack(ctx, ref, file, func(pct int) { report("Downloading the modpack", pct) }); err != nil {
			return none, fmt.Errorf("could not download the modpack: %w", err)
		}
	}
	pack, err := s.all.openAnyPack(ctx, file)
	if err != nil {
		return none, err
	}
	defer pack.Close()
	pack.supplied = filepath.Join(s.Dir, suppliedDir)

	stage, err := os.MkdirTemp(s.Dir, "download-*")
	if err != nil {
		return none, err
	}
	defer os.RemoveAll(stage)
	res, err := m.Installer.Install(ctx, pack.Kind, pack.Minecraft, pack.Build, stage, report, s.AddLine)
	if err != nil {
		return none, err
	}
	root, err := os.OpenRoot(stage)
	if err != nil {
		return none, err
	}
	defer root.Close()
	// What the server type installed is not the pack's to replace.
	ours, err := FilesIn(stage)
	if err != nil {
		return none, err
	}

	packed, props, fetched, err := s.FetchPackFiles(ctx, pack, root, stage, ours, report)
	if err != nil {
		return none, err
	}
	info := &content.PackInfo{ProjectID: ref.ProjectID, VersionID: ref.VersionID, Source: ref.Source, Name: pack.Name, Version: pack.VersionID, Files: packed}
	records := s.all.PackRecords(ctx, info.Files)
	curseRecords(records, pack.curse, fetched)

	// Windows won't rename a folder that is open.
	if err := root.Close(); err != nil {
		return none, err
	}
	if err := s.moveIntoPlace(stage, props, info, records); err != nil {
		return none, fmt.Errorf("could not move the pack into place: %w", err)
	}
	return res, nil
}

// MaySet refuses settings that a stranger's files may not choose: the panel's
// port, and ones that open the server to strangers, move the world outside its
// folder or turn off the check of who a player is.
func MaySet(p platform.Property) bool {
	key := strings.ToLower(p.Key)
	switch {
	case key == "server-port" || key == "server-ip" || key == "online-mode" || key == "enable-jmx-monitoring":
		return false
	case key == "op-permission-level" || key == "function-permission-level":
		return false
	case strings.HasPrefix(key, "text-filtering"): // names a service chat is sent to
		return false
	case strings.Contains(key, "rcon") || strings.Contains(key, "query") || strings.HasPrefix(key, "management-server"):
		return false
	case key == "level-name":
		return CleanPath(p.Value) == nil && !strings.Contains(p.Value, "/") && !packIgnores(p.Value+"/x")
	}
	return true
}

// unpackEntry writes one of the zip's files, counting the bytes that really
// come out of it rather than believing the size it claims.
func unpackEntry(root *os.Root, e packEntry, target string, room int64) (n int64, err error) {
	in, err := e.File.Open()
	if err != nil {
		return 0, err
	}
	defer in.Close()
	out, err := root.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return 0, err
	}
	defer func() { err = errors.Join(err, out.Close()) }()
	n, err = io.Copy(out, io.LimitReader(in, room+1))
	if err == nil && n > room {
		err = ErrUnpackedTooLarge
	}
	return n, err
}

func SumFile(root *os.Root, name string) (string, error) {
	f, err := root.Open(name)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha512.New()
	_, err = io.Copy(h, f)
	return hex.EncodeToString(h.Sum(nil)), err
}

// PackRecords describes the pack's mods for content.json, asking Modrinth what
// each one is. Without an answer they are still listed by file name.
func (m *Packs) PackRecords(ctx context.Context, files []content.PackedFile) map[string]content.Record {
	records := map[string]content.Record{}
	var sums []string
	for _, f := range files {
		file, ok := strings.CutPrefix(f.Path, platform.ContentMods+"/")
		if !ok || strings.Contains(file, "/") || content.CleanJarName(file) != nil {
			continue
		}
		records[file] = content.Record{File: file, Name: strings.TrimSuffix(file, ".jar"), SHA512: f.SHA512,
			Source: sourcePack, Pack: true, Optional: f.Optional}
		sums = append(sums, f.SHA512)
	}
	if len(sums) == 0 {
		return records
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	mr := m.Installer.Modrinth
	versions, err := mr.ByHash(ctx, sums)
	if err != nil {
		log.Print("could not ask Modrinth about the pack's mods: ", err)
		return records
	}
	var ids []string
	for _, v := range versions {
		ids = append(ids, v.ProjectID)
	}
	slices.Sort(ids)
	projects := map[string]catalog.Project{}
	// The ids go in the address, which can only be so long.
	for some := range slices.Chunk(slices.Compact(ids), 100) {
		list, err := mr.Projects(ctx, some)
		if err != nil {
			log.Print("could not ask Modrinth about the pack's mods: ", err)
			return records
		}
		for _, p := range list {
			projects[p.ID] = p
		}
	}
	for file, r := range records {
		v, ok := versions[r.SHA512]
		if p, has := projects[v.ProjectID]; ok && has {
			r.SetVersion(v, p)
			r.Source = catalog.SourceModrinth
			records[file] = r
		}
	}
	return records
}

// moveIntoPlace makes the prepared folder the server's files.
func (s *serverPacks) moveIntoPlace(stage string, fromPack []platform.Property, info *content.PackInfo, records map[string]content.Record) error {
	return s.Hold(func(server.Held) error { return s.moveIntoPlaceHeld(stage, fromPack, info, records) })
}

func (s *serverPacks) moveIntoPlaceHeld(stage string, fromPack []platform.Property, info *content.PackInfo, records map[string]content.Record) error {
	// The panel's settings, with any changes made while this was being set up,
	// and on top what the pack asks for.
	props, err := platform.ReadProperties(s.PropsPath())
	if err != nil {
		return err
	}
	for _, p := range fromPack {
		props = platform.SetProp(props, p.Key, p.Value)
	}
	if err := platform.WriteProperties(filepath.Join(stage, "server.properties"), props); err != nil {
		return err
	}
	old, err := os.MkdirTemp(s.Dir, "download-old-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(old)
	// Keep what is already there and the pack does not bring, such as the
	// accepted EULA.
	// Missing only if the panel stopped halfway through this last time.
	if err := os.MkdirAll(s.FilesDir(), 0o700); err != nil {
		return err
	}
	entries, err := os.ReadDir(s.FilesDir())
	if err != nil {
		return err
	}
	var done content.Moves
	for _, e := range entries {
		if _, err := os.Lstat(filepath.Join(stage, e.Name())); errors.Is(err, fs.ErrNotExist) {
			err = done.Rename(filepath.Join(s.FilesDir(), e.Name()), filepath.Join(stage, e.Name()))
			if err != nil {
				done.Undo()
				return err
			}
		}
	}
	err = done.Rename(s.FilesDir(), filepath.Join(old, "files"))
	if err == nil {
		err = done.Rename(stage, s.FilesDir())
	}
	if err == nil {
		err = s.all.mods.Of(s.Server).WritePackRecords(info, records)
	}
	if err != nil {
		done.Undo()
	}
	return err
}

// FilesIn lists the files under dir, in lower case.
func FilesIn(dir string) (map[string]bool, error) {
	out := map[string]bool{}
	err := fs.WalkDir(os.DirFS(dir), ".", func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			out[strings.ToLower(p)] = true
		}
		return err
	})
	return out, err
}

// FetchPackFiles downloads and unpacks a pack's files into root, which is the
// folder stage, leaving alone the ones named in ours. It returns them, and the
// settings the pack asks for.
func (s *serverPacks) FetchPackFiles(ctx context.Context, pack *Pack, root *os.Root, stage string,
	ours map[string]bool, report func(string, int)) ([]content.PackedFile, []platform.Property, map[string]string, error) {
	var written int64
	files := map[string]content.PackedFile{}
	for i, f := range pack.Downloads {
		if ours[strings.ToLower(f.Path)] {
			continue
		}
		report(fmt.Sprintf("Downloading the pack's files (%d of %d)", i+1, len(pack.Downloads)), 100*i/len(pack.Downloads))
		if written += f.FileSize; written > s.all.packLimits.unpacked {
			return nil, nil, nil, ErrUnpackedTooLarge
		}
		if err := root.MkdirAll(path.Dir(f.Path), 0o755); err != nil {
			return nil, nil, nil, fmt.Errorf("could not add %s: %w", f.Path, err)
		}
		if err := s.all.packSources.download(ctx, root, f); err != nil {
			return nil, nil, nil, fmt.Errorf("could not add %s: %w", f.Path, err)
		}
		files[f.Path] = content.PackedFile{Path: f.Path, Optional: f.Env != nil && f.Env.Server == "optional"}
	}

	fetched := map[string]string{} // CurseForge's files as they arrived
	for i, f := range pack.curse {
		if ours[strings.ToLower(f.path)] || f.blocked && !f.required && !pack.hasSupplied(f) && pack.Installed[catalog.CurseID(f.info.ID)] == "" {
			continue
		}
		report(fmt.Sprintf("Downloading the pack's files (%d of %d)", i+1, len(pack.curse)), 100*i/len(pack.curse))
		if err := root.MkdirAll(path.Dir(f.path), 0o755); err != nil {
			return nil, nil, nil, fmt.Errorf("could not add %s: %w", f.path, err)
		}
		if err := s.fetchCurseFile(ctx, pack, stage, f, s.all.packLimits.unpacked-written); err != nil {
			return nil, nil, nil, fmt.Errorf("could not add %s: %w", f.path, err)
		}
		// The size that counts is what was written, not what was promised.
		got, err := root.Stat(f.path)
		if err != nil {
			return nil, nil, nil, err
		}
		if written += got.Size(); written > s.all.packLimits.unpacked {
			return nil, nil, nil, ErrUnpackedTooLarge
		}
		if fetched[f.path], err = SumFile(root, f.path); err != nil {
			return nil, nil, nil, err
		}
		files[f.path] = content.PackedFile{Path: f.path, Optional: !f.required}
	}

	report("Unpacking the pack's own files", 100)
	var props []platform.Property
	for _, e := range pack.Overrides {
		// Shutting the panel down waits for this to end.
		if err := ctx.Err(); err != nil {
			return nil, nil, nil, err
		}
		if ours[strings.ToLower(e.Path)] {
			continue
		}
		isProps := strings.EqualFold(e.Path, "server.properties")
		target := e.Path
		if isProps {
			target = "server.properties"
		}
		if err := root.MkdirAll(path.Dir(target), 0o755); err != nil {
			return nil, nil, nil, fmt.Errorf("could not unpack %s: %w", e.Path, err)
		}
		room := s.all.packLimits.unpacked - written
		if isProps {
			room = min(room, s.all.packLimits.settings)
		}
		n, err := unpackEntry(root, e, target, room)
		if isProps && errors.Is(err, ErrUnpackedTooLarge) && room == s.all.packLimits.settings {
			err = errors.New("it is far too large for a settings file")
		}
		if err != nil {
			return nil, nil, nil, fmt.Errorf("could not unpack %s: %w", e.Path, err)
		}
		written += n
		if !isProps {
			files[e.Path] = content.PackedFile{Path: e.Path, Override: true}
			continue
		}
		// Set aside; it is merged with the panel's settings below.
		got, err := platform.ReadProperties(filepath.Join(stage, "server.properties"))
		if err != nil {
			return nil, nil, nil, err
		}
		for _, p := range got {
			if MaySet(p) {
				props = platform.SetProp(props, p.Key, p.Value)
			}
		}
		if err := root.Remove("server.properties"); err != nil {
			return nil, nil, nil, err
		}
	}

	list := []content.PackedFile{}
	for _, f := range files {
		if err := ctx.Err(); err != nil {
			return nil, nil, nil, err
		}
		sum, err := SumFile(root, f.Path)
		if err != nil {
			return nil, nil, nil, err
		}
		f.SHA512 = sum
		list = append(list, f)
	}
	slices.SortFunc(list, func(a, b content.PackedFile) int { return strings.Compare(a.Path, b.Path) })
	return list, props, fetched, nil
}
