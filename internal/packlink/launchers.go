package packlink

// The launchers the page names, with how each opens a pack. One list for the
// whole panel, which an admin can change.

import (
	"encoding/json"
	"errors"
	"io/fs"
	"log"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"craftwarden/internal/apierr"
	"craftwarden/internal/system"
)

const (
	maxLaunchers     = 30
	maxLauncherName  = 60
	maxLauncherURL   = 300
	maxLauncherSteps = 300
)

// Launcher is one program players can open the pack with.
type Launcher struct {
	Name  string `json:"name"`
	URL   string `json:"url"`   // where to get it, or ""
	Steps string `json:"steps"` // how it opens a pack, or ""
}

// defaultLaunchers are those whose own documentation, or Modrinth's, says they
// import a .mrpack.
var defaultLaunchers = []Launcher{
	{"Modrinth App", "https://modrinth.com/app", "Create a new instance, choose From File, and pick the downloaded file."},
	{"Prism Launcher", "https://prismlauncher.org", "Choose Add Instance, then Import, and browse to the file."},
	{"ATLauncher", "https://atlauncher.com", "On the Instances tab, choose Import, pick the file, then Install."},
	{"GDLauncher", "https://gdlauncher.com", "Add an instance, choose to import a pack file, and pick it."},
	{"OneClient", "https://polyfrost.org", "Choose New Instance, then Modpack, then Import a file."},
}

// launcherList is kept in data/panel/launchers.json once it has been changed.
type launcherList struct {
	path string
	mu   sync.Mutex
	own  []Launcher // nil while the defaults are used
}

func openLaunchers(dataDir string) *launcherList {
	l := &launcherList{path: filepath.Join(dataDir, "panel", "launchers.json")}
	b, err := os.ReadFile(l.path)
	if errors.Is(err, fs.ErrNotExist) {
		return l
	}
	var saved []Launcher
	if err == nil {
		err = json.Unmarshal(b, &saved)
	}
	if err == nil {
		// Edited by hand or not, only what could have been saved is shown.
		saved, err = cleanLaunchers(saved)
	}
	if err != nil {
		log.Printf("%s could not be read, so the usual launchers are listed: %v", l.path, err)
		return l
	}
	l.own = saved
	return l
}

// get returns the list and whether it is the admin's own.
func (l *launcherList) get() ([]Launcher, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.own == nil {
		return slices.Clone(defaultLaunchers), false
	}
	return slices.Clone(l.own), true
}

func (l *launcherList) set(list []Launcher) error {
	list, err := cleanLaunchers(list)
	if err != nil {
		return err
	}
	b, err := json.MarshalIndent(list, "", "  ")
	if err != nil {
		return err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if err := os.MkdirAll(filepath.Dir(l.path), 0o700); err != nil {
		return err
	}
	if err := system.WriteFileAtomic(l.path, b); err != nil {
		return err
	}
	l.own = list
	return nil
}

// reset goes back to the usual launchers, which later versions can add to.
func (l *launcherList) reset() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if err := os.Remove(l.path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	l.own = nil
	return nil
}

// cleanLaunchers checks a list, which everyone with a link will be shown.
func cleanLaunchers(list []Launcher) ([]Launcher, error) {
	if len(list) > maxLaunchers {
		return nil, apierr.Invalid("list at most 30 launchers")
	}
	out := []Launcher{} // not nil: an empty list is a choice
	seen := map[string]bool{}
	for _, x := range list {
		x = Launcher{strings.TrimSpace(x.Name), strings.TrimSpace(x.URL), strings.TrimSpace(x.Steps)}
		for _, text := range []string{x.Name, x.URL, x.Steps} {
			// Invisible and direction-changing characters can make a name
			// read as something else. The joiner is part of many emoji.
			if strings.ContainsFunc(text, func(r rune) bool { return !unicode.IsPrint(r) && r != '\u200d' }) {
				return nil, apierr.Invalid("a launcher holds characters that can't be shown")
			}
		}
		if n := utf8.RuneCountInString(x.Name); n == 0 || n > maxLauncherName {
			return nil, apierr.Invalid("give every launcher a name of up to 60 characters")
		}
		if seen[strings.ToLower(x.Name)] {
			return nil, apierr.Invalid(x.Name + " is listed twice")
		}
		seen[strings.ToLower(x.Name)] = true
		if x.URL != "" {
			u, err := url.Parse(x.URL)
			if err != nil || u.Scheme != "https" || strings.Trim(u.Hostname(), ".") == "" || u.User != nil || len(u.String()) > maxLauncherURL {
				return nil, apierr.Invalid("the link for " + x.Name + " has to start with https://")
			}
			x.URL = u.String() // lowercases the scheme, which the page looks for
		}
		if utf8.RuneCountInString(x.Steps) > maxLauncherSteps {
			return nil, apierr.Invalid("keep the steps for " + x.Name + " under 300 characters")
		}
		out = append(out, x)
	}
	return out, nil
}
