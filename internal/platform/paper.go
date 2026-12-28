package platform

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"craftwarden/internal/catalog"
)

// paper is PaperMC's server, which takes plugins.
type paper struct {
	in *Installer

	mu sync.Mutex // guards the list below, and one refresh of it at a time
	// stable remembers which versions have a stable build. Once one has, it
	// keeps it, so only the others are asked about again.
	stable  map[string]bool
	list    []string
	fetched time.Time
}

type PaperBuild struct {
	ID        int    `json:"id"`
	Channel   string `json:"channel"`
	Downloads map[string]struct {
		URL       string `json:"url"`
		Checksums struct {
			SHA256 string `json:"sha256"`
		} `json:"checksums"`
	} `json:"downloads"`
}

func (*paper) Info() Kind { return Kind{ID: KindPaper, Name: "Paper", Content: contentPlugins} }

// newest returns the newest stable build of a Minecraft version, or nil if
// Paper has none.
func (p *paper) newest(ctx context.Context, version string) (*PaperBuild, error) {
	var builds []PaperBuild
	err := p.in.GetJSON(ctx, p.in.PaperURL+"/versions/"+url.PathEscape(version)+"/builds?channel=STABLE", &builds)
	if e, ok := errors.AsType[*catalog.StatusError](err); ok && e.Code == http.StatusNotFound {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var best *PaperBuild
	for i, b := range builds {
		if b.Channel == "STABLE" && (best == nil || b.ID > best.ID) {
			best = &builds[i]
		}
	}
	return best, nil
}

// Versions lists only those with a stable build: new Minecraft versions have
// only test builds of Paper for a while.
func (p *paper) Versions(ctx context.Context) ([]string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.list != nil && time.Since(p.fetched) < time.Hour {
		return p.list, nil
	}
	list, err := p.load(ctx)
	if err != nil {
		if p.list != nil {
			return p.list, nil
		}
		return nil, fmt.Errorf("could not load Paper's version list: %w", err)
	}
	p.list, p.fetched = list, time.Now()
	return list, nil
}

func (p *paper) load(ctx context.Context) ([]string, error) {
	var project struct {
		Versions map[string][]string `json:"versions"` // grouped by release line
	}
	if err := p.in.GetJSON(ctx, p.in.PaperURL, &project); err != nil {
		return nil, err
	}
	has := map[string]bool{}
	for _, group := range project.Versions {
		for _, v := range group {
			has[v] = true
		}
	}
	candidates, err := p.in.moddedVersions(ctx, has)
	if err != nil {
		return nil, err
	}
	if p.stable == nil {
		p.stable = map[string]bool{}
	}

	// One request per version, a few at a time.
	var wg sync.WaitGroup
	var mu sync.Mutex
	var failed error
	slots := make(chan struct{}, 6)
	found := map[string]bool{}
	for _, v := range candidates {
		if p.stable[v] {
			found[v] = true
			continue
		}
		slots <- struct{}{}
		wg.Go(func() {
			defer func() { <-slots }()
			build, err := p.newest(ctx, v)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				failed = err
			} else if build != nil {
				found[v] = true
			}
		})
	}
	wg.Wait()
	for v := range found {
		p.stable[v] = true
	}
	if failed != nil {
		return nil, failed
	}
	out := []string{}
	for _, v := range candidates {
		if found[v] {
			out = append(out, v)
		}
	}
	return out, nil
}

func (p *paper) Install(ctx context.Context, v Version, _ mojangVersion, dir string, progress func(string, int)) (Installed, error) {
	var none Installed
	build, err := p.newest(ctx, v.ID)
	if err != nil {
		return none, fmt.Errorf("could not look up Paper %s: %w", v.ID, err)
	}
	if build == nil {
		return none, fmt.Errorf("Paper has no stable build for Minecraft %s yet", v.ID)
	}
	file, ok := build.Downloads["server:default"]
	if !ok {
		return none, fmt.Errorf("Paper build %d has no server download", build.ID)
	}
	step := fmt.Sprintf("Downloading Paper %s, build %d", v.ID, build.ID)
	err = p.in.Download(ctx, file.URL, filepath.Join(dir, "paper.jar"), sha256.New(), file.Checksums.SHA256,
		func(pct int) { progress(step, pct) })
	if err != nil {
		return none, fmt.Errorf("Paper download failed: %w", err)
	}
	return Installed{Build: strconv.Itoa(build.ID), Launch: []string{"-jar", "paper.jar", "nogui"}}, nil
}
