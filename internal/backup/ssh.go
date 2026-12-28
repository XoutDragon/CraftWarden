package backup

// A destination on another computer, reached over SSH. The ssh program that
// comes with Windows, macOS and Linux makes the connection; CraftWarden has its
// own key for it and uses none of the user's SSH settings.

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"craftwarden/internal/apierr"
	"craftwarden/internal/system"
)

const (
	destSSH = "ssh"
	// hostAlias is the name a host's key is filed under, whatever its address.
	hostAlias = "craftwarden-destination"
	sshIdle   = 5 * time.Minute
	// sshBrief is all the time anything but sending and downloading gets, so
	// that a computer that answers ever so slowly is given up on.
	sshBrief = 2 * time.Minute
)

var (
	sshHostRE = regexp.MustCompile(`^[0-9A-Za-z_.:][0-9A-Za-z_.:-]{0,252}$`)
	sshUserRE = regexp.MustCompile(`^[0-9A-Za-z_][0-9A-Za-z_.@\\$-]{0,63}$`)
	hostKeyRE = regexp.MustCompile(`^(ssh-ed25519|ssh-rsa|ecdsa-sha2-nistp(256|384|521)) [A-Za-z0-9+/]+={0,3}$`)
)

var errNoSSH = errors.New("this computer has no SSH program; install the OpenSSH client " +
	"(on Windows: Settings, then Optional features) and restart CraftWarden")

type sshKey struct{ mu sync.Mutex }

func (m *Backups) sshDir() string { return filepath.Join(m.DataDir, "panel", "ssh") }

// PublicKey is the line to add to authorized_keys on the other computer. The
// key is made the first time it is wanted.
func (m *Backups) PublicKey() (string, error) {
	m.key.mu.Lock()
	defer m.key.mu.Unlock()
	dir := m.sshDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	pub, err := os.ReadFile(filepath.Join(dir, "id.pub"))
	if errors.Is(err, fs.ErrNotExist) {
		// Made beside and then named, the public half last: a stop part way
		// leaves no key that looks finished.
		for _, name := range []string{"new", "new.pub"} {
			if err := os.Remove(filepath.Join(dir, name)); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return "", err
			}
		}
		cmd := exec.CommandContext(m.Ctx, "ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-C", "craftwarden", "-f", "new")
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			if errors.Is(err, exec.ErrNotFound) {
				return "", apierr.Conflict(errNoSSH.Error())
			}
			return "", fmt.Errorf("making the SSH key: %w: %s", err, printable(string(out), 200))
		}
		if err := os.Rename(filepath.Join(dir, "new"), filepath.Join(dir, "id")); err != nil {
			return "", err
		}
		if err := os.Rename(filepath.Join(dir, "new.pub"), filepath.Join(dir, "id.pub")); err != nil {
			return "", err
		}
		pub, err = os.ReadFile(filepath.Join(dir, "id.pub"))
	}
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(pub)), nil
}

// stderrTail keeps the end of what ssh had to say.
type stderrTail struct {
	mu sync.Mutex
	b  []byte
}

func (t *stderrTail) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.b = append(t.b, p...)
	if len(t.b) > 4096 {
		t.b = t.b[len(t.b)-4096:]
	}
	return len(p), nil
}

func (t *stderrTail) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return string(t.b)
}

// sshArgs are the options every connection uses. They are run in sshDir, so
// that the files need no path, which may hold spaces.
func sshArgs(port int, more ...string) []string {
	args := []string{"-F", "none", "-T", "-p", strconv.Itoa(port)}
	for _, o := range append([]string{"BatchMode=yes", "ConnectTimeout=20", "ServerAliveInterval=15",
		"ServerAliveCountMax=8", "ForwardAgent=no", "ForwardX11=no", "ClearAllForwardings=yes",
		"PermitLocalCommand=no", "HostKeyAlias=" + hostAlias, "GlobalKnownHostsFile=none",
		"UpdateHostKeys=no", "CheckHostIP=no"}, more...) {
		args = append(args, "-o", o)
	}
	return args
}

// sshProblem words why a connection did not work.
func sshProblem(said string, err error) error {
	if errors.Is(err, exec.ErrNotFound) {
		return errNoSSH
	}
	has := func(s string) bool { return strings.Contains(said, s) }
	switch {
	case has("REMOTE HOST IDENTIFICATION HAS CHANGED"), has("Host key verification failed"):
		return errors.New("the other computer's key is not the one you accepted. If you reinstalled it, " +
			"edit the destination and accept the new key; if not, something else is answering at that address")
	case has("Permission denied ("):
		return errors.New("the other computer did not accept CraftWarden's key; add the public key " +
			"to that user's authorized_keys file")
	case has("Could not resolve hostname"):
		return errors.New("there is no computer by that name; check the address")
	case has("Connection refused"):
		return errors.New("the computer is there but refuses SSH on that port; check that its SSH server is on")
	case has("timed out"), has("No route to host"), has("Network is unreachable"):
		return errors.New("the other computer does not answer; check that it is on and reachable")
	case has("subsystem request failed"):
		return errors.New("the other computer's SSH server has SFTP turned off")
	}
	lines := strings.Split(strings.TrimSpace(said), "\n")
	if last := strings.TrimSpace(lines[len(lines)-1]); last != "" {
		// Its words can name the computer and the user, which not everyone who
		// reads a plan's problem may see.
		log.Printf("ssh: %s", printable(last, 300))
		return errors.New("SSH could not connect; CraftWarden's log says why")
	}
	if errors.Is(err, errBadAnswer) {
		return err
	}
	return errors.New("the connection to the other computer was lost")
}

type sshSession struct {
	*sftpConn
	cmd    *exec.Cmd
	stdin  io.Closer
	said   *stderrTail
	ctx    context.Context
	cancel context.CancelFunc
}

// end closes the connection. One that does not close itself is killed.
func (s *sshSession) end() {
	s.stdin.Close()
	t := time.AfterFunc(10*time.Second, s.cancel)
	defer t.Stop()
	s.cmd.Wait()
	s.cancel()
}

// why turns an error from a request into words. A refusal of one request
// already has them; anything else is down to the connection.
func (s *sshSession) why(err error) error {
	if _, ok := errors.AsType[sftpError](err); ok || err == nil || errors.Is(err, context.Canceled) {
		return err
	}
	if e, ok := errors.AsType[localError](err); ok {
		return e.error
	}
	late := errors.Is(s.ctx.Err(), context.DeadlineExceeded)
	s.end() // so that all it said has arrived
	if late {
		return errors.New("the other computer took too long to answer")
	}
	return sshProblem(s.said.String(), err)
}

// dial signs in to a destination's computer. It trusts only the host key the
// destination has.
func (m *Backups) dial(ctx context.Context, d Destination) (*sshSession, error) {
	if _, err := m.PublicKey(); err != nil {
		return nil, err
	}
	dir := m.sshDir()
	sum := sha256.Sum256([]byte(d.HostKey))
	known := "known-" + hex.EncodeToString(sum[:8])
	line := []byte(hostAlias + " " + d.HostKey + "\n")
	if err := system.WriteFileAtomic(filepath.Join(dir, known), line); err != nil {
		return nil, err
	}
	args := sshArgs(d.Port, "StrictHostKeyChecking=yes", "UserKnownHostsFile="+known,
		"IdentitiesOnly=yes", "IdentityAgent=none", "PreferredAuthentications=publickey")
	args = append(args, "-i", "id", "-l", d.User, "-s", "--", d.Host, "sftp")

	ctx, cancel := context.WithCancel(ctx)
	s := &sshSession{cmd: exec.CommandContext(ctx, "ssh", args...), said: &stderrTail{}, ctx: ctx, cancel: cancel}
	s.cmd.Dir, s.cmd.Stderr, s.cmd.WaitDelay = dir, s.said, 5*time.Second
	stdin, err := s.cmd.StdinPipe()
	if err != nil {
		cancel()
		return nil, err
	}
	stdout, err := s.cmd.StdoutPipe()
	if err == nil {
		err = s.cmd.Start()
	}
	if err != nil {
		cancel()
		return nil, sshProblem("", err)
	}
	s.stdin = stdin
	if s.sftpConn, err = newSFTP(stdin, stdout, sshIdle, cancel); err != nil {
		return nil, s.why(err)
	}
	return s, nil
}

// HostKey is what a computer identifies itself with, for a person to accept.
type HostKey struct {
	Key         string `json:"hostKey"`
	Fingerprint string `json:"fingerprint"`
}

func checkSSHAddress(host string, port int) error {
	if !sshHostRE.MatchString(host) {
		return apierr.Invalid("give the other computer's name or IP address")
	}
	if port < 1 || port > 65535 {
		return apierr.Invalid("the port is a number from 1 to 65535, usually 22")
	}
	return nil
}

// ScanHostKey connects only far enough to see the key a computer shows.
func (m *Backups) ScanHostKey(host string, port int) (HostKey, error) {
	var out HostKey
	if err := checkSSHAddress(host, port); err != nil {
		return out, err
	}
	dir := m.sshDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return out, err
	}
	name := "scan-" + system.RandomHex(8)
	file := filepath.Join(dir, name)
	defer os.Remove(file)
	args := sshArgs(port, "StrictHostKeyChecking=accept-new", "UserKnownHostsFile="+name,
		"PubkeyAuthentication=no", "PasswordAuthentication=no", "KbdInteractiveAuthentication=no",
		"GSSAPIAuthentication=no", "IdentityAgent=none")
	args = append(args, "-l", "craftwarden", "--", host, "exit")
	ctx, cancel := context.WithTimeout(m.Ctx, time.Minute)
	defer cancel()
	said := &stderrTail{}
	cmd := exec.CommandContext(ctx, "ssh", args...)
	cmd.Dir, cmd.Stderr, cmd.WaitDelay = dir, said, 5*time.Second
	err := cmd.Run() // signing in fails, which is fine
	b, readErr := os.ReadFile(file)
	if fields := strings.Fields(string(b)); readErr == nil && len(fields) >= 3 {
		out.Key = fields[1] + " " + fields[2]
	}
	if !hostKeyRE.MatchString(out.Key) {
		return HostKey{}, apierr.Conflict(sshProblem(said.String(), err).Error())
	}
	out.Fingerprint = fingerprint(out.Key)
	return out, nil
}

// fingerprint is how ssh and ssh-keygen show a key.
func fingerprint(key string) string {
	_, encoded, _ := strings.Cut(key, " ")
	b, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(b)
	return "SHA256:" + base64.RawStdEncoding.EncodeToString(sum[:])
}

// checkSSH tidies what a person typed for an SSH destination.
func checkSSH(d *Destination) error {
	d.Host, d.User = strings.TrimSpace(d.Host), strings.TrimSpace(d.User)
	d.Host = strings.TrimSuffix(strings.TrimPrefix(d.Host, "["), "]")
	if d.Port == 0 {
		d.Port = 22
	}
	if err := checkSSHAddress(d.Host, d.Port); err != nil {
		return err
	}
	if !sshUserRE.MatchString(d.User) {
		return apierr.Invalid("give the user name to sign in with on the other computer")
	}
	if len(d.HostKey) > 2048 || !hostKeyRE.MatchString(d.HostKey) {
		return apierr.Invalid("check the other computer's key and accept it first")
	}
	if d.Path == "" || len(d.Path) > 1024 || strings.ContainsAny(d.Path, "\x00\r\n") || strings.HasPrefix(d.Path, "~") {
		return apierr.Invalid("give the folder on the other computer: a full path, or one inside that user's home folder such as backups")
	}
	d.Path = path.Clean(d.Path)
	return nil
}

// markRemote is markFolder for a folder on another computer.
func (m *Backups) markRemote(d Destination) (string, error) {
	ctx, cancel := context.WithTimeout(m.Ctx, sshBrief)
	defer cancel()
	s, err := m.dial(ctx, d)
	if err != nil {
		return "", err
	}
	defer s.end()
	a, err := s.stat(d.Path)
	if isNoFile(err) || (err == nil && !a.isDir()) {
		return "", errors.New("there is no such folder on the other computer; create it first")
	}
	if err != nil {
		return "", s.why(err)
	}
	id, err := s.readMarker(d.Path)
	if !isNoFile(err) {
		return id, s.why(err)
	}
	id = system.RandomHex(16)
	if err := s.create(path.Join(d.Path, markerFile), []byte(`{"id":"`+id+`"}`)); err != nil {
		return "", s.why(err)
	}
	return id, nil
}

func (s *sshSession) readMarker(dir string) (string, error) {
	handle, err := s.open(path.Join(dir, markerFile), openRead)
	if err != nil {
		return "", err
	}
	in := s.reader(handle)
	b, err := io.ReadAll(io.LimitReader(in, 1024))
	if err == nil {
		err = in.drain()
	}
	if err == nil {
		err = s.close(handle)
	}
	if err != nil {
		return "", err
	}
	id, err := parseMarker(b)
	if err != nil {
		return "", localError{err}
	}
	return id, nil
}

// create writes a new small file.
func (s *sshSession) create(name string, b []byte) error {
	handle, err := s.open(name, openWrite|openNew|openExcl)
	if err != nil {
		return err
	}
	if _, err := s.upload(handle, strings.NewReader(string(b))); err != nil {
		return err
	}
	if err := s.sync(handle); err != nil {
		return err
	}
	return s.close(handle)
}

type sshPlace struct {
	m    *Backups
	dest Destination
}

// session signs in, after which the right folder is known to be there.
func (p sshPlace) session(ctx context.Context) (*sshSession, error) {
	s, err := p.m.dial(ctx, p.dest)
	if err != nil {
		return nil, err
	}
	id, err := s.readMarker(p.dest.Path)
	if isNoFile(err) || (err == nil && id != p.dest.Marker) {
		err = localError{errors.New("the other computer answers but the folder is not the one that was set up; check that its disk is connected")}
	}
	if err != nil {
		defer s.end()
		return nil, s.why(err)
	}
	return s, nil
}

// brief is a session for something short, and what ends it.
func (p sshPlace) brief() (*sshSession, func(), error) {
	ctx, cancel := context.WithTimeout(p.m.Ctx, sshBrief)
	s, err := p.session(ctx)
	if err != nil {
		cancel()
		return nil, nil, err
	}
	return s, func() { s.end(); cancel() }, nil
}

func (p sshPlace) full(dir string, name ...string) string {
	return path.Join(append([]string{p.dest.Path, dir}, name...)...)
}

func (p sshPlace) test() error {
	s, done, err := p.brief()
	if err != nil {
		return err
	}
	defer done()
	probe := p.full("", "craftwarden-test-"+system.RandomHex(8))
	if err := s.create(probe, []byte("test")); err != nil {
		return s.why(err)
	}
	return s.why(s.remove(probe))
}

func (p sshPlace) list(dir string) ([]placeEntry, error) {
	s, done, err := p.brief()
	if err != nil {
		return nil, err
	}
	defer done()
	entries, err := s.readDir(p.full(dir))
	if isNoFile(err) {
		return nil, nil
	}
	return entries, s.why(err)
}

// mkdirAll makes each folder of dir under the destination.
func (p sshPlace) mkdirAll(s *sshSession, dir string) error {
	at := p.dest.Path
	for _, part := range strings.Split(dir, "/") {
		at = path.Join(at, part)
		made := s.mkdir(at)
		if made == nil {
			continue
		}
		if _, refused := errors.AsType[sftpError](made); !refused {
			return made
		}
		a, err := s.stat(at)
		if _, refused := errors.AsType[sftpError](err); err != nil && !refused {
			return err
		}
		if err != nil || !a.isDir() {
			return made
		}
	}
	return nil
}

func (p sshPlace) put(ctx context.Context, dir, name string, src io.Reader, size int64, sum string) (err error) {
	s, err := p.session(ctx)
	if err != nil {
		return err
	}
	defer s.end()
	defer func() {
		if ctx.Err() != nil {
			err = ctx.Err()
		}
	}()
	if err := p.mkdirAll(s, dir); err != nil {
		return s.why(err)
	}
	// What a lost connection left half sent is cleared here, as it can't be
	// when it happens. One send at a time goes to a destination.
	entries, err := s.readDir(p.full(dir))
	if err != nil {
		return s.why(err)
	}
	for _, e := range entries {
		if strings.HasSuffix(e.name, ".part") && !e.dir {
			if err := s.remove(p.full(dir, e.name)); err != nil && !isNoFile(err) {
				return s.why(err)
			}
		}
	}
	final := p.full(dir, name)
	part := final + ".part"
	handle, err := s.open(part, openWrite|openNew|openEmpty)
	if err != nil {
		return s.why(err)
	}
	n, err := s.upload(handle, src)
	// Before anything older is deleted on the strength of this one.
	if err == nil {
		err = s.sync(handle)
	}
	if err == nil {
		err = s.close(handle)
	}
	if err == nil && n != size {
		err = localError{fmt.Errorf("the copy was cut off: %d of %d bytes were written", n, size)}
	}
	if err != nil {
		_, refused := errors.AsType[sftpError](err)
		if _, local := errors.AsType[localError](err); refused || local {
			p.discard(ctx, part) // a new connection: this one may have answers waiting
		}
		return s.why(err)
	}
	// Read back, in case what arrived is not what was sent.
	handle, err = s.open(part, openRead)
	if err != nil {
		return s.why(err)
	}
	h := sha256.New()
	in := s.reader(handle)
	if _, err := io.Copy(h, in); err != nil {
		return s.why(err)
	}
	if err := in.drain(); err != nil {
		return s.why(err)
	}
	if err := s.close(handle); err != nil {
		return s.why(err)
	}
	if hex.EncodeToString(h.Sum(nil)) != sum {
		if err := s.remove(part); err != nil {
			return s.why(err)
		}
		return errors.New("the copy does not match the backup")
	}
	return s.why(s.rename(part, final))
}

// discard deletes a file that did not arrive whole, if it still can.
func (p sshPlace) discard(ctx context.Context, name string) {
	if s, err := p.session(ctx); err == nil {
		defer s.end()
		s.remove(name)
	}
}

// remoteFile is a file being read, with its connection.
type remoteFile struct {
	s *sshSession
	f *sftpFile
}

func (r remoteFile) Read(p []byte) (int, error) {
	n, err := r.f.Read(p)
	if err != nil && err != io.EOF {
		err = r.s.why(err)
	}
	return n, err
}

func (r remoteFile) Close() error {
	r.s.cancel() // there may be answers on the way; don't wait for them
	r.s.cmd.Wait()
	return nil
}

func (p sshPlace) open(ctx context.Context, dir, name string) (io.ReadCloser, error) {
	s, err := p.session(ctx)
	if err != nil {
		return nil, err
	}
	handle, err := s.open(p.full(dir, name), openRead)
	if err != nil {
		defer s.end()
		return nil, s.why(err)
	}
	return remoteFile{s, s.reader(handle)}, nil
}

func (p sshPlace) remove(dir, name string) error {
	s, done, err := p.brief()
	if err != nil {
		return err
	}
	defer done()
	if err := s.remove(p.full(dir, name)); err != nil && !isNoFile(err) {
		return s.why(err)
	}
	return nil
}

func (p sshPlace) free() (int64, bool) {
	s, done, err := p.brief()
	if err != nil {
		return 0, false
	}
	defer done()
	return s.sftpConn.free(p.dest.Path)
}
