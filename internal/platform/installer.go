package platform

// NeoForge and Forge ship an installer that has to run, and their servers start
// from an argument file instead of a single jar. Both are handled here.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"craftwarden/internal/system"
)

// setupRunner is a platform that has more to do once the files are downloaded
// and Java is there. It returns the arguments the server starts with.
type setupRunner interface {
	Setup(ctx context.Context, java, dir string, p Installed, progress func(string, int), console func(string)) ([]string, error)
}

const (
	installerTimeout = 15 * time.Minute
	installerJar     = "installer.jar"
	installerTail    = 8 // lines of output shown with a failure
)

// loaderBuild is one published build of a mod loader.
type loaderBuild struct {
	id     string // as in the publisher's repository
	number []int  // for finding the newest
	beta   bool
}

// newerThan prefers a finished build over a beta, then the higher number.
func (b loaderBuild) newerThan(o loaderBuild) bool {
	if b.beta != o.beta {
		return o.beta
	}
	return slices.Compare(b.number, o.number) > 0
}

// Numbers reads "47.4.32" as {47, 4, 32}.
func Numbers(s string) []int {
	var out []int
	for _, part := range strings.Split(s, ".") {
		n, err := strconv.Atoi(part)
		if err != nil {
			return nil
		}
		out = append(out, n)
	}
	return out
}

// mavenVersions reads the list of versions in a Maven repository's metadata.
func (in *Installer) mavenVersions(ctx context.Context, base string) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	res, err := in.Get(ctx, base+"/maven-metadata.xml")
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	var meta struct {
		Versions []string `xml:"versioning>versions>version"`
	}
	err = xml.NewDecoder(res.Body).Decode(&meta)
	return meta.Versions, err
}

var sha256RE = regexp.MustCompile(`^[0-9a-fA-F]{64}$`)

// installerDownload saves an installer only if it matches the SHA-256 its
// publisher puts beside it.
func (in *Installer) installerDownload(ctx context.Context, address, dir string, progress func(int)) error {
	sum, err := in.publishedSHA256(ctx, address+".sha256")
	if err != nil {
		return fmt.Errorf("its checksum is missing, so it was not downloaded: %w", err)
	}
	return in.Download(ctx, address, filepath.Join(dir, installerJar), sha256.New(), sum, progress)
}

func (in *Installer) publishedSHA256(ctx context.Context, address string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	res, err := in.Get(ctx, address)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	b, err := io.ReadAll(io.LimitReader(res.Body, 1024))
	if err != nil {
		return "", err
	}
	// Some repositories put the file name after the checksum.
	fields := strings.Fields(string(b))
	if len(fields) == 0 || !sha256RE.MatchString(fields[0]) {
		return "", errors.New("the published checksum is not a SHA-256")
	}
	return fields[0], nil
}

// lineWriter passes on whole lines and remembers the last few.
type lineWriter struct {
	line []byte
	tail []string
	out  func(string)
}

func (w *lineWriter) Write(b []byte) (int, error) {
	n := len(b)
	for {
		i := bytes.IndexByte(b, '\n')
		if i < 0 {
			break
		}
		w.line = append(w.line, b[:i]...)
		w.flush()
		b = b[i+1:]
	}
	w.line = append(w.line, b...)
	if len(w.line) > 4000 {
		w.flush()
	}
	return n, nil
}

func (w *lineWriter) flush() {
	text := strings.TrimRight(string(w.line), "\r")
	w.line = w.line[:0]
	if strings.TrimSpace(text) == "" {
		return
	}
	w.out(text)
	if len(text) > 300 {
		text = strings.ToValidUTF8(text[:300], "") + "…"
	}
	w.tail = append(w.tail, text)
	if len(w.tail) > installerTail {
		w.tail = w.tail[1:]
	}
}

// runInstaller runs the downloaded installer in the server's folder, then
// returns the arguments that start what it installed. libDir is where under
// libraries/ the installer puts its argument file.
func (in *Installer) runInstaller(ctx context.Context, name, libDir, java, dir string,
	progress func(string, int), console func(string)) ([]string, error) {
	defer os.Remove(filepath.Join(dir, installerJar))
	defer os.Remove(filepath.Join(dir, installerJar+".log"))

	progress("Running the "+name+" installer, which takes a few minutes", 0)
	ctx, cancel := context.WithTimeout(ctx, in.InstallerTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, java, "-jar", installerJar, "--installServer")
	cmd.Dir = dir
	out := &lineWriter{out: console}
	cmd.Stdout, cmd.Stderr = out, out
	system.Detach(cmd)
	cmd.Cancel = func() error { return system.KillTree(cmd.Process) }
	cmd.WaitDelay = 5 * time.Second // in case something keeps the output open
	err := cmd.Run()
	out.flush()
	if err != nil {
		reason := fmt.Sprintf("the %s installer failed (%v)", name, err)
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			reason = fmt.Sprintf("the %s installer was stopped after %v", name, in.InstallerTimeout)
		}
		if len(out.tail) > 0 {
			reason += ". Its last lines:\n" + strings.Join(out.tail, "\n")
		}
		return nil, errors.New(reason)
	}

	// run.sh and run.bat are not used: force stopping the script would leave
	// Java running. Memory comes from the panel, so user_jvm_args.txt is not
	// read either.
	file := "unix_args.txt"
	if runtime.GOOS == "windows" {
		file = "win_args.txt"
	}
	args := path.Join("libraries", libDir, file)
	if _, err := os.Stat(filepath.Join(dir, filepath.FromSlash(args))); err != nil {
		return nil, fmt.Errorf("the %s installer finished but did not create %s", name, args)
	}
	return []string{"@" + args, "nogui"}, nil
}
