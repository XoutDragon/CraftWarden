package content

// What is particular to CurseForge among a server's mods and plugins.

import (
	"context"
	"crypto/sha512"
	"encoding/hex"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"craftwarden/internal/apierr"
	"craftwarden/internal/catalog"
)

func Sha512Of(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha512.New()
	_, err = io.Copy(h, f)
	return hex.EncodeToString(h.Sum(nil)), err
}

// describeCurse asks CurseForge for the version, date and dependencies of the
// files that came from it, which may not be kept. It does its best: without a
// key or an answer the files are still listed.
func (s *Server) describeCurse(ctx context.Context, found map[string]Installed) {
	cf := s.all.Installer.Curse
	var ids []int64
	for _, in := range found {
		if in.Source == catalog.SourceCurseForge && catalog.CurseIDRE.MatchString(in.VersionID) {
			n, _ := strconv.ParseInt(in.VersionID, 10, 64)
			ids = append(ids, n)
		}
	}
	if len(ids) == 0 || !cf.KeySet() {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	slices.Sort(ids)
	files, err := cf.FileInfo(ctx, ids)
	if err != nil {
		return
	}
	for name, in := range found {
		n, _ := strconv.ParseInt(in.VersionID, 10, 64)
		f, ok := files[n]
		if in.Source != catalog.SourceCurseForge || !ok || catalog.CurseID(f.ModID) != in.ProjectID {
			continue
		}
		v := f.Version()
		in.Version, in.Published, in.Requires, in.Incompatible = v.Number, v.Published, nil, nil
		for _, d := range v.Dependencies {
			ref := DepRef{Project: d.ProjectID}
			if d.Type == "required" {
				in.Requires = append(in.Requires, ref)
			} else {
				in.Incompatible = append(in.Incompatible, ref)
			}
		}
		found[name] = in
	}
}

// UploadBlocked saves a file the user fetched from CurseForge because its
// author allows no other download. It is only taken if it is the very file,
// by its SHA-1, and returns that.
func (s *Server) UploadBlocked(ctx context.Context, projectID, fileID string, body io.Reader) (string, error) {
	cf := s.all.Installer.Curse
	c, err := s.Place()
	if err != nil {
		return "", err
	}
	f, err := cf.OneFile(ctx, fileID)
	if err != nil {
		return "", err
	}
	if catalog.CurseID(f.ModID) != projectID || !c.Fits(f.Version()) {
		return "", apierr.Invalid("that file is not one this server can take")
	}
	if f.SHA1() == "" {
		return "", apierr.Invalid("CurseForge gives no SHA-1 for that file, so it can't be checked")
	}
	if err := CleanJarName(f.FileName); err != nil {
		return "", err
	}
	mod, err := cf.Mod(ctx, projectID)
	if err != nil {
		return "", err
	}
	stage, err := os.MkdirTemp(s.Dir, "download-*")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(stage)
	tmp := filepath.Join(stage, f.FileName)
	sum, err := catalog.Receive(tmp, body, MaxUpload)
	if err != nil {
		return "", err
	}
	if !strings.EqualFold(sum, f.SHA1()) {
		return "", apierr.Invalid("that is not " + f.FileName + " from CurseForge: its contents differ")
	}
	long, err := Sha512Of(tmp)
	if err != nil {
		return "", err
	}
	have, err := s.Scan(ctx, c)
	if err != nil {
		return "", err
	}
	d := planned{enabled: true, Record: Record{File: f.FileName, Name: mod.Name, ProjectID: projectID,
		VersionID: fileID, SHA512: long, Source: catalog.SourceCurseForge}}
	if i := slices.IndexFunc(have, func(in Installed) bool { return in.Source == catalog.SourceCurseForge && in.ProjectID == projectID }); i >= 0 {
		d.old, d.enabled, d.Record.Pack = have[i].File, have[i].Enabled, have[i].Pack
	}
	defer s.all.Hub.Notify()
	return sum, s.Commit(c, stage, []planned{d}, false)
}
