package modpack

// Finding, uploading and fetching modpacks, ahead of creating a server from one.

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"craftwarden/internal/apierr"
	"craftwarden/internal/auth"
	"craftwarden/internal/catalog"
	"craftwarden/internal/content"
	"craftwarden/internal/platform"
	"craftwarden/internal/server"
	"craftwarden/internal/webapi"
)

const (
	packUploadRoute = "POST /api/modpacks/upload"
	maxUploads      = 5 // packs waiting to be used; the oldest makes room
)

// PackUpload is a pack that has been looked at and waits to be used.
type PackUpload struct {
	UploadID string   `json:"uploadId"`
	Name     string   `json:"name"`
	Kind     string   `json:"kind"`
	Version  string   `json:"version"`
	Warnings []string `json:"warnings"`
	// Blocked are files the user has to download from CurseForge and upload.
	Blocked []BlockedFile `json:"blocked"`

	ref       server.PackRef
	unchecked bool
	path      string
	added     time.Time
	timer     *time.Timer
}

// NewUploadFile is where a pack arrives before it has been looked at.
func (m *Packs) NewUploadFile() (id, file string, err error) {
	raw := make([]byte, 12)
	rand.Read(raw)
	id = hex.EncodeToString(raw)
	if err := os.MkdirAll(m.UploadsDir(), 0o700); err != nil {
		return "", "", err
	}
	return id, filepath.Join(m.UploadsDir(), id+".mrpack"), nil
}

// keepUpload checks a pack that has arrived and remembers it for an hour.
func (m *Packs) keepUpload(ctx context.Context, id, file string, ref server.PackRef) (PackUpload, error) {
	pack, err := m.openAnyPack(ctx, file)
	if err != nil {
		RemoveUpload(file)
		return PackUpload{}, err
	}
	defer pack.Close()
	up := &PackUpload{UploadID: id, Name: pack.Name, Kind: pack.Kind, Version: pack.Minecraft,
		Warnings: []string{}, Blocked: blockedIn(pack), ref: ref, unchecked: len(pack.Unchecked) > 0, path: file, added: time.Now()}
	up.Warnings = append(up.Warnings, pack.UncheckedWarnings(ref.Source)...)
	m.offer(up)
	return *up, nil
}

// UncheckedWarnings says which programs the pack brings that nobody has checked.
func (p *Pack) UncheckedWarnings(source string) []string {
	if p.serverZip != nil && len(p.Unchecked) > 0 {
		return []string{fmt.Sprintf("This is the author's ready-made server pack. Its %d programs are not checked one by one", len(p.Unchecked))}
	}
	checker := "Modrinth"
	if p.curse != nil || source == catalog.SourceCurseForge {
		checker = "CurseForge"
	}
	var out []string
	for i, name := range p.Unchecked {
		if i == 50 {
			return append(out, fmt.Sprintf("…and %d more files included in the pack, not checked by %s", len(p.Unchecked)-i, checker))
		}
		out = append(out, name+" is included in the pack, not checked by "+checker)
	}
	return out
}

func (m *Packs) offer(up *PackUpload) {
	u := &m.uploads
	u.mu.Lock()
	defer u.mu.Unlock()
	for len(u.m) >= maxUploads {
		var oldest *PackUpload
		for _, o := range u.m {
			if oldest == nil || o.added.Before(oldest.added) {
				oldest = o
			}
		}
		u.drop(oldest)
	}
	u.m[up.UploadID] = up
	up.timer = time.AfterFunc(time.Until(up.added.Add(m.UploadLifetime)), func() {
		u.mu.Lock()
		defer u.mu.Unlock()
		if u.m[up.UploadID] == up {
			u.drop(up)
		}
	})
}

// drop forgets an upload and deletes its file. u.mu is held.
func (u *uploads) drop(up *PackUpload) {
	up.timer.Stop()
	delete(u.m, up.UploadID)
	RemoveUpload(up.path)
}

// claim takes an upload out, so that only one server can be made from it.
func (m *Packs) claim(id string) (*PackUpload, error) {
	u := &m.uploads
	u.mu.Lock()
	defer u.mu.Unlock()
	up := u.m[id]
	if up == nil {
		return nil, apierr.New(404, "that uploaded pack is gone; upload it again")
	}
	up.timer.Stop()
	delete(u.m, id)
	return up, nil
}

// packFile is the .mrpack of one version.
func packFile(v catalog.Version) (catalog.File, bool) {
	i := slices.IndexFunc(v.Files, func(f catalog.File) bool { return f.Primary && strings.HasSuffix(f.Filename, ".mrpack") })
	if i < 0 {
		i = slices.IndexFunc(v.Files, func(f catalog.File) bool { return strings.HasSuffix(f.Filename, ".mrpack") })
	}
	if i < 0 {
		return catalog.File{}, false
	}
	return v.Files[i], true
}

// DownloadPack saves a modpack version.
func (m *Packs) DownloadPack(ctx context.Context, ref server.PackRef, dest string, progress func(int)) error {
	if ref.Source == catalog.SourceCurseForge {
		return m.downloadCursePack(ctx, ref, dest, progress)
	}
	mr := m.Installer.Modrinth
	v, err := mr.Version(ctx, ref.VersionID)
	if err != nil {
		return err
	}
	if v.ProjectID != ref.ProjectID {
		return apierr.Invalid("that version belongs to another project")
	}
	f, ok := packFile(v)
	if !ok {
		return apierr.Invalid("that version has no .mrpack file")
	}
	if f.Size > m.packLimits.Packed {
		return apierr.Invalid("the pack is larger than 500 MB")
	}
	return mr.Download(ctx, f, dest, progress)
}

// FetchPack downloads a pack so it can be looked at before a server is made
// from it.
func (m *Packs) FetchPack(ctx context.Context, ref server.PackRef) (PackUpload, error) {
	src, err := m.Installer.Source(ref.Source)
	if err != nil {
		return PackUpload{}, err
	}
	if !src.ValidID(ref.ProjectID) || !src.ValidID(ref.VersionID) {
		return PackUpload{}, apierr.Invalid("that is not a " + src.Label() + " id")
	}
	id, file, err := m.NewUploadFile()
	if err != nil {
		return PackUpload{}, err
	}
	if err := m.DownloadPack(ctx, ref, file, func(int) {}); err != nil {
		RemoveUpload(file)
		if _, ours := errors.AsType[apierr.Error](err); !ours {
			err = apierr.New(502, "could not download the pack: "+err.Error())
		}
		return PackUpload{}, err
	}
	return m.keepUpload(ctx, id, file, ref)
}

// UploadPack saves a .mrpack sent from the user's computer.
func (m *Packs) UploadPack(ctx context.Context, body io.Reader) (PackUpload, error) {
	id, file, err := m.NewUploadFile()
	if err != nil {
		return PackUpload{}, err
	}
	f, err := os.OpenFile(file, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return PackUpload{}, err
	}
	n, err := io.Copy(f, io.LimitReader(body, m.packLimits.Packed+1))
	if closeErr := f.Close(); err == nil && closeErr != nil {
		os.Remove(file)
		return PackUpload{}, closeErr
	}
	_, over := errors.AsType[*http.MaxBytesError](err)
	switch {
	case over || n > m.packLimits.Packed:
		os.Remove(file)
		return PackUpload{}, apierr.New(413, "the pack is larger than 500 MB")
	case err != nil:
		os.Remove(file)
		return PackUpload{}, apierr.Invalid("the upload did not arrive whole; try again")
	}
	return m.keepUpload(ctx, id, file, server.PackRef{})
}

// CreateFromPack makes a server from a modpack and begins installing it.
func (m *Packs) CreateFromPack(ctx context.Context, name string, choice server.PackChoice, memoryMB int) (server.View, error) {
	name, err := server.CleanName(name)
	if err != nil {
		return server.View{}, err
	}
	if err := server.CheckMemory(memoryMB); err != nil {
		return server.View{}, err
	}
	id := choice.UploadID
	if id == "" {
		got, err := m.FetchPack(ctx, server.PackRef{ProjectID: choice.ProjectID, VersionID: choice.VersionID, Source: choice.Source})
		if err != nil {
			return server.View{}, err
		}
		id = got.UploadID
		// Whoever asks this way has not been shown what Modrinth can't vouch
		// for, so they have to look first.
		if len(got.Blocked) > 0 {
			return server.View{}, apierr.Conflict("some of this pack's files have to be uploaded by hand; fetch it with POST /api/modpacks/fetch first")
		}
		if got.unchecked {
			return server.View{}, apierr.Conflict("this pack includes programs that Modrinth has not checked; fetch it with POST /api/modpacks/fetch, look at the warnings, then create the server from its uploadId")
		}
	}
	up, err := m.claim(id)
	if err != nil {
		return server.View{}, err
	}
	used := false
	defer func() {
		if !used {
			m.offer(up)
		}
	}()
	if missing := up.missing(); len(missing) > 0 {
		return server.View{}, apierr.Conflict("upload these files first: " + strings.Join(missing, ", "))
	}
	from, err := m.Installer.Platform(up.Kind)
	if err != nil {
		return server.View{}, err
	}
	versions, err := from.Versions(ctx)
	if err != nil {
		return server.View{}, err
	}
	if !slices.Contains(versions, up.Version) {
		return server.View{}, apierr.Invalid(fmt.Sprintf("this pack is for %s on Minecraft %s, which CraftWarden can't set up", from.Info().Name, up.Version))
	}
	cfg := server.Config{Name: name, Kind: up.Kind, Version: up.Version, MemoryMB: memoryMB, Pack: &up.ref}
	return m.Add(cfg, func(s *server.Server) error {
		if err := os.Rename(up.path, filepath.Join(s.Dir, packName)); err != nil {
			return err
		}
		used = true
		for from, to := range map[string]string{
			up.path + serverPackExt: packName + serverPackExt,
			up.path + suppliedExt:   suppliedDir,
		} {
			if err := os.Rename(from, filepath.Join(s.Dir, to)); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return err
			}
		}
		return nil
	})
}

// PackHit is a modpack found on Modrinth.
type PackHit struct {
	ProjectID   string `json:"projectId"`
	Slug        string `json:"slug"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Author      string `json:"author"`
	Downloads   int64  `json:"downloads"`
}

type PackSearch struct {
	Hits   []PackHit `json:"hits"`
	Offset int       `json:"offset"`
	Limit  int       `json:"limit"`
	Total  int       `json:"total"`
}

// modrinthPacks lists modpacks that run on a server.
func modrinthPacks(ctx context.Context, m *catalog.Modrinth, query string, offset int) (PackSearch, error) {
	facets, _ := json.Marshal([][]string{
		{"project_type:modpack"},
		{"server_side:required", "server_side:optional", "server_side:unknown"},
		{"categories:" + platform.KindFabric, "categories:" + platform.KindForge, "categories:" + platform.KindNeoForge},
	})
	q := url.Values{"query": {query}, "facets": {string(facets)}, "offset": {strconv.Itoa(offset)}, "limit": {"20"}}
	var got catalog.Results
	out := PackSearch{Hits: []PackHit{}}
	if err := m.Call(ctx, "GET", "/search?"+q.Encode(), nil, &got); err != nil {
		return out, err
	}
	out.Offset, out.Limit, out.Total = got.Offset, got.Limit, got.Total
	for _, h := range got.Hits {
		out.Hits = append(out.Hits, PackHit{h.ProjectID, h.Slug, h.Title, h.Description, h.Author, h.Downloads})
	}
	return out, nil
}

// PackVersion is one version of a modpack that can be imported.
type PackVersion struct {
	VersionID   string    `json:"versionId"`
	Version     string    `json:"version"`
	VersionType string    `json:"versionType"`
	Minecraft   []string  `json:"minecraft"`
	Loaders     []string  `json:"loaders"`
	Published   time.Time `json:"published"`
}

// VersionsAfter lists a pack's versions that came after the one named, newest
// first.
func (m *Packs) VersionsAfter(ctx context.Context, source, project, version string) ([]PackVersion, error) {
	if source == catalog.SourceCurseForge {
		all, err := cursePackVersions(ctx, m.Installer.Curse, project)
		// Only the latest are listed, which may leave out the one named. The
		// numbers only go up, so they can tell which is newer.
		have, bad := strconv.ParseInt(version, 10, 64)
		return slices.DeleteFunc(all, func(v PackVersion) bool {
			id, err := strconv.ParseInt(v.VersionID, 10, 64)
			return bad != nil || err != nil || id <= have
		}), err
	}
	all, err := ModrinthPackVersions(ctx, m.Installer.Modrinth, project)
	var have time.Time
	for _, v := range all {
		if v.VersionID == version {
			have = v.Published
		}
	}
	return slices.DeleteFunc(all, func(v PackVersion) bool { return !v.Published.After(have) }), err
}

func ModrinthPackVersions(ctx context.Context, m *catalog.Modrinth, project string) ([]PackVersion, error) {
	var list []catalog.Version
	q := url.Values{"include_changelog": {"false"}}
	if err := m.Call(ctx, "GET", "/project/"+url.PathEscape(project)+"/version?"+q.Encode(), nil, &list); err != nil {
		return nil, err
	}
	slices.SortStableFunc(list, func(a, b catalog.Version) int { return b.Published.Compare(a.Published) })
	out := []PackVersion{}
	for _, v := range list {
		_, ok := packFile(v)
		runs := slices.ContainsFunc(v.Loaders, func(l string) bool {
			return l == platform.KindFabric || l == platform.KindForge || l == platform.KindNeoForge || l == "minecraft"
		})
		if ok && runs && v.ProjectID != "" {
			out = append(out, PackVersion{v.ID, v.Number, v.Type, v.GameVersions, v.Loaders, v.Published})
		}
	}
	return out, nil
}

// Managing only, like creating any server.
func Routes(a *webapi.API, packs *Packs) {
	a.Handle("GET /api/modpacks/search", auth.PermManage, func(c *webapi.Call) (any, error) {
		q := c.R.URL.Query()
		offset := 0
		if v := q.Get("offset"); v != "" {
			var err error
			if offset, err = strconv.Atoi(v); err != nil || offset < 0 {
				return nil, apierr.Invalid("offset has to be a number")
			}
		}
		src, err := packs.Installer.Source(q.Get("source"))
		if err != nil {
			return nil, err
		}
		if src.Name() == catalog.SourceCurseForge {
			return cursePacks(c.R.Context(), packs.Installer.Curse, q.Get("q"), offset)
		}
		return modrinthPacks(c.R.Context(), packs.Installer.Modrinth, q.Get("q"), offset)
	})
	a.Handle("GET /api/modpacks/{project}/versions", auth.PermManage, func(c *webapi.Call) (any, error) {
		id := c.R.PathValue("project")
		src, err := packs.Installer.Source(c.R.URL.Query().Get("source"))
		if err != nil {
			return nil, err
		}
		if !src.ValidID(id) {
			return nil, apierr.Invalid("that is not a " + src.Label() + " id")
		}
		if src.Name() == catalog.SourceCurseForge {
			return cursePackVersions(c.R.Context(), packs.Installer.Curse, id)
		}
		return ModrinthPackVersions(c.R.Context(), packs.Installer.Modrinth, id)
	})
	a.Handle("POST /api/modpacks/fetch", auth.PermManage, func(c *webapi.Call) (any, error) {
		var in server.PackRef
		if err := webapi.ReadJSON(c.R, &in); err != nil {
			return nil, err
		}
		c.Detail = in.ProjectID + " " + in.VersionID
		c.LongAnswer()
		return packs.FetchPack(c.R.Context(), in)
	})
	a.Handle(a.Large(packUploadRoute), auth.PermManage, func(c *webapi.Call) (any, error) {
		c.LongUpload()
		up, err := packs.UploadPack(c.R.Context(), http.MaxBytesReader(c.W, c.R.Body, packs.packLimits.Packed+1))
		c.Detail = up.Name
		return up, err
	})
	a.Handle(a.Large(packFileRoute), auth.PermManage, func(c *webapi.Call) (any, error) {
		c.LongUpload()
		up, err := packs.SupplyFile(c.R.PathValue("uploadId"), http.MaxBytesReader(c.W, c.R.Body, content.MaxUpload+1))
		c.Detail = up.Name
		return up, err
	})
}
