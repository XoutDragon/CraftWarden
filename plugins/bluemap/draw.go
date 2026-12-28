package main

// Running BlueMap: getting it, writing its settings, and one drawing.

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"craftwarden/internal/system"
)

const (
	blueMapVersion = "5.31"
	blueMapSHA256  = "e9aae0fbd58ab739e1e4e1f3f80fd26034d49ea5e807eddf5626cbe14651fa67"
	blueMapURL     = "https://github.com/BlueMap-Minecraft/BlueMap/releases/download/v" + blueMapVersion + "/bluemap-" + blueMapVersion + "-cli.jar"
	blueMapJava    = 25
	maxBlueMap     = 64 << 20

	leastDisk = 2 << 30 // a drawing stops when the disk has less left
)

// blueMapJar downloads BlueMap once and checks it.
func (m *mapper) blueMapJar(ctx context.Context) (string, error) {
	jar, err := filepath.Abs("bluemap-" + blueMapVersion + ".jar")
	if err != nil {
		return "", err
	}
	if b, err := os.ReadFile(jar); err == nil && sumOf(b) == m.jarSum {
		return jar, nil
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, m.jarURL, nil)
	if err != nil {
		return "", err
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("BlueMap could not be downloaded: %w", err)
	}
	defer res.Body.Close()
	b, err := io.ReadAll(io.LimitReader(res.Body, maxBlueMap))
	if err != nil || res.StatusCode != http.StatusOK {
		return "", fmt.Errorf("BlueMap could not be downloaded: %s %v", res.Status, err)
	}
	if sumOf(b) != m.jarSum {
		return "", errors.New("the download of BlueMap was damaged or is not the expected file")
	}
	return jar, system.WriteFileAtomic(jar, b)
}

func sumOf(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// quoted writes a string for BlueMap's settings, whose format takes JSON's.
func quoted(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

// writeConfig writes BlueMap's settings for one server and returns them all as
// one text, which says whether anything changed.
func writeConfig(dir string, set settings, maps []dimension) (string, error) {
	config := filepath.Join(dir, "config")
	// Settings of maps that are no longer drawn must not stay.
	if err := os.RemoveAll(config); err != nil {
		return "", err
	}
	all := ""
	write := func(name, text string) error {
		all += name + "\n" + text
		path := filepath.Join(config, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return err
		}
		return os.WriteFile(path, []byte(text), 0o600)
	}
	shared, err := filepath.Abs("minecraft")
	if err != nil {
		return "", err
	}
	web := filepath.Join(dir, "web")
	first := "" // where the page opens: close enough to see what is built
	if len(maps) > 0 {
		x, z := set.middle(maps[0])
		first = fmt.Sprintf("%s:%d:64:%d:400:0:0.7:0:0:perspective", maps[0].ID, x, z)
	}
	// Only reached once an admin has agreed to the download; see mapper.due.
	err = errors.Join(
		write("core.conf", fmt.Sprintf("accept-download: true\ndata: %s\nrender-thread-count: %d\nmetrics: false\nscan-for-mod-resources: true\n",
			quoted(shared), set.threads())),
		// Its cookies are its own settings, which its pages can't keep here.
		write("webapp.conf", fmt.Sprintf("enabled: true\nwebroot: %s\nupdate-settings-file: true\nuse-cookies: false\nstart-location: %s\n", quoted(web), quoted(first))),
		write("storages/file.conf", fmt.Sprintf("storage-type: file\nroot: %s\ncompression: gzip\n", quoted(filepath.Join(web, "maps")))),
	)
	for i, d := range maps {
		look := "sky-color: \"#7dabff\"\nvoid-color: \"#000000\"\nambient-light: 0.1\nremove-caves-below-y: 55\n"
		switch d.Key {
		case nether:
			look = "sky-color: \"#290000\"\nvoid-color: \"#150000\"\nambient-light: 0.6\nremove-caves-below-y: -10000\n"
		case end:
			look = "sky-color: \"#080010\"\nvoid-color: \"#080010\"\nambient-light: 0.6\nremove-caves-below-y: -10000\n"
		}
		x, z := set.middle(d)
		area := "{ }"
		if set.Radius > 0 {
			r := set.Radius
			if d.Key == nether {
				r = max(r/8, 128)
			}
			area = fmt.Sprintf("{ min-x: %d, max-x: %d, min-z: %d, max-z: %d }", x-r, x+r, z-r, z+r)
		}
		if d.Key == nether {
			// Its ceiling would hide everything.
			area += ", { subtract: true, min-y: 90, max-y: 127 }"
		}
		err = errors.Join(err, write("maps/"+d.ID+".conf", fmt.Sprintf(
			"world: %s\ndimension: %s\nname: %s\nsorting: %d\nstart-pos: { x: %d, z: %d }\n%srender-mask: [ %s ]\nstorage: \"file\"\n",
			quoted(d.Folder), quoted(d.Key), quoted(d.Name), i, x, z, look, area)))
	}
	return all, err
}

// pageScript stands in for what a browser keeps from pages in the panel's
// frame: without it BlueMap's stop with an error.
const pageScript = `(() => {
  const kept = new Map();
  const store = {
    getItem: (k) => kept.get(String(k)) ?? null,
    setItem: (k, v) => { kept.set(String(k), String(v)); },
    removeItem: (k) => { kept.delete(String(k)); },
    clear: () => kept.clear(),
  };
  for (const name of ["localStorage", "sessionStorage"]) {
    try { window[name].length; } catch { Object.defineProperty(window, name, { value: store }); }
  }
})();
`

const pageScriptTag = `<script src="./craftwarden.js"></script>`

// preparePages adds our script to BlueMap's page. It reports whether there is
// something to show yet.
func preparePages(web string) bool {
	index := filepath.Join(web, "index.html")
	b, err := os.ReadFile(index)
	if err != nil {
		return false
	}
	if text := string(b); !strings.Contains(text, pageScriptTag) {
		head, rest, ok := strings.Cut(text, "<head>")
		if !ok {
			return false
		}
		err := errors.Join(system.WriteFileAtomic(filepath.Join(web, "craftwarden.js"), []byte(pageScript)),
			system.WriteFileAtomic(index, []byte(head+"<head>\n        "+pageScriptTag+rest)))
		if err != nil {
			log.Print(err)
			return false
		}
	}
	found, _ := filepath.Glob(filepath.Join(escapeGlob(web), "maps", "*", "settings.json"))
	return len(found) > 0
}

// dropMaps deletes maps that are no longer drawn, so that nobody sees them.
func dropMaps(web string, keep []string) error {
	entries, err := os.ReadDir(filepath.Join(web, "maps"))
	if err != nil {
		return nil // none yet
	}
	for _, e := range entries {
		if !slices.Contains(keep, e.Name()) {
			err = errors.Join(err, os.RemoveAll(filepath.Join(web, "maps", e.Name())))
		}
	}
	return err
}

var (
	progressRE = regexp.MustCompile(`updating map '([^']+)': ([0-9.]+)%(?: \(ETA: ([^)]+)\))?`)
	logLineRE  = regexp.MustCompile(`^\[[0-9:]+ (INFO|WARNING|ERROR|DEBUG)\] (.*)$`)
)

var errStopped = errors.New("stopped")

// runBlueMap draws once. progress is told how far it is; keep is asked every
// two seconds whether to go on, and its error is returned when not.
func (m *mapper) runBlueMap(ctx context.Context, dir string, args []string, memoryMB int, progress func(string), keep func() error) error {
	java := m.java
	if java == "" {
		var out struct {
			Program string `json:"program"`
		}
		progress("Getting Java")
		if err := m.p.Call("java.get", map[string]any{"major": blueMapJava}, &out); err != nil {
			return fmt.Errorf("Java %d, which BlueMap needs: %w", blueMapJava, err)
		}
		java = out.Program
	}
	jar, err := m.blueMapJar(ctx)
	if err != nil {
		return err
	}
	progress("Starting BlueMap")
	args = append([]string{fmt.Sprintf("-Xmx%dM", memoryMB), "-Djava.awt.headless=true", "-jar", jar}, args...)
	program := java
	// A server's own work goes first.
	if nice, err := exec.LookPath("nice"); err == nil && runtime.GOOS != "windows" {
		program, args = nice, append([]string{"-n", "15", java}, args...)
	}
	cmd := exec.Command(program, args...)
	cmd.Dir = dir
	out, into := io.Pipe()
	cmd.Stdout, cmd.Stderr = into, into
	cmd.WaitDelay = 2 * time.Second
	if err := cmd.Start(); err != nil {
		return err
	}
	// The last thing it complained of says why it failed.
	var mu sync.Mutex
	complaint := ""
	read := make(chan struct{})
	go func() {
		defer close(read)
		lines := bufio.NewReaderSize(out, 64<<10)
		for {
			b, _, err := lines.ReadLine()
			if err != nil {
				return
			}
			line := string(b)
			if p := progressRE.FindStringSubmatch(line); p != nil {
				percent, _, _ := strings.Cut(p[2], ".")
				text := percent + "% of " + p[1]
				if p[3] != "" {
					text += ", about " + p[3] + " left"
				}
				progress("Drawing: " + text)
				continue
			}
			found := logLineRE.FindStringSubmatch(line)
			if found != nil && strings.HasPrefix(found[2], "Downloading ") {
				progress("Downloading Minecraft's textures from Mojang")
			}
			if found != nil && (found[1] == "WARNING" || found[1] == "ERROR") {
				log.Print("BlueMap: ", line)
				mu.Lock()
				complaint = found[2]
				mu.Unlock()
			} else if found == nil {
				log.Print("BlueMap: ", line)
			}
		}
	}()
	ended := make(chan error, 1)
	go func() {
		err := cmd.Wait()
		into.Close()
		<-read
		ended <- err
	}()

	stop := func(why error) error {
		// It saves how far it is when asked to end, which Windows can't do.
		if runtime.GOOS == "windows" || cmd.Process.Signal(syscall.SIGTERM) != nil {
			_ = cmd.Process.Kill()
		}
		select {
		case <-ended:
		case <-time.After(m.stopWait):
			_ = cmd.Process.Kill()
			<-ended
		}
		return why
	}
	tick := time.NewTicker(m.look)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return stop(errStopped)
		case err := <-ended:
			if err == nil {
				return nil
			}
			mu.Lock()
			defer mu.Unlock()
			if complaint != "" {
				return fmt.Errorf("BlueMap stopped: %s", complaint)
			}
			return fmt.Errorf("BlueMap stopped: %w; the extension's log says more", err)
		case <-tick.C:
			if err := keep(); err != nil {
				return stop(err)
			}
		}
	}
}
