package update

// What a person brings to a modpack's update: files they download by hand, and
// the mods they took out before.

import (
	"io"
	"path"
	"regexp"
	"strings"
	"time"

	"craftwarden/internal/apierr"
	"craftwarden/internal/content"
	"craftwarden/internal/modpack"
	"craftwarden/internal/platform"
)

// SupplyFile takes a file of the new modpack that its author only lets people
// download, for the check it was listed in. It is the list with that noted.
func (s *Server) SupplyFile(checkID string, body io.Reader) ([]modpack.BlockedFile, error) {
	gone := apierr.Conflict("that check is too old; check again")
	if p := s.last(); p == nil || p.id != checkID || p.packFile == "" {
		return nil, gone
	}
	got, err := s.all.packs.Receive(body)
	if err != nil {
		return nil, err
	}
	defer got.Drop()
	// Held so that the check, and the pack with it, is not replaced meanwhile.
	s.mu.Lock()
	defer s.mu.Unlock()
	p := s.check
	if p == nil || p.id != checkID {
		return nil, gone
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	blocked, err := got.PutBeside(p.packFile, p.blocked)
	if err != nil {
		return nil, err
	}
	// Fetching files by hand takes a while; start the hour over.
	p.blocked, p.made = blocked, time.Now()
	return blocked, nil
}

var versionPart = regexp.MustCompile(`[-_+. \[(]+(v|mc)?[0-9].*$`)

// projectPart is a jar's name without its version: jei for jei-1.20.1-15.2.jar.
func projectPart(file string) string {
	return versionPart.ReplaceAllString(strings.ToLower(strings.TrimSuffix(file, ".jar")), "")
}

// takenOut names the mods, by projectPart, that the old modpack brought and
// that are gone from the server. Someone removed those, often because they only
// work on a player's computer and stopped the server from starting. The names
// are all there is to go by, so one that something still here shares says
// nothing.
func takenOut(was *content.PackInfo, have []content.Installed) map[string]bool {
	out := map[string]bool{}
	if was == nil {
		return out
	}
	here := map[string]bool{}
	for _, in := range have {
		here[projectPart(in.File)] = true
	}
	for _, f := range was.Files {
		if name := path.Base(f.Path); path.Dir(f.Path) == platform.ContentMods && strings.HasSuffix(name, ".jar") && !here[projectPart(name)] {
			out[projectPart(name)] = true
		}
	}
	return out
}
