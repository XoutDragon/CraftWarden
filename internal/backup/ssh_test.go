package backup

// These use a real SSH server, started for the test on this computer, and are
// skipped where there is none.

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

type testSSH struct {
	dir  string // the server's files
	port int
	user string
	cmd  *exec.Cmd
}

func startSSH(t *testing.T) *testSSH {
	t.Helper()
	sshd, err := exec.LookPath("sshd")
	if err != nil {
		if _, err := os.Stat("/usr/sbin/sshd"); err != nil {
			t.Skip("no SSH server on this computer")
		}
		sshd = "/usr/sbin/sshd"
	}
	me, err := user.Current()
	must(t, err)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	must(t, err)
	s := &testSSH{dir: t.TempDir(), port: l.Addr().(*net.TCPAddr).Port, user: me.Username}
	l.Close()
	must(t, exec.Command("ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-f", filepath.Join(s.dir, "host")).Run())
	config := "Port " + strconv.Itoa(s.port) + "\nListenAddress 127.0.0.1\nHostKey " + filepath.Join(s.dir, "host") +
		"\nAuthorizedKeysFile " + filepath.Join(s.dir, "authorized") + "\nPidFile " + filepath.Join(s.dir, "pid") +
		"\nStrictModes no\nPasswordAuthentication no\nSubsystem sftp internal-sftp\n"
	must(t, os.WriteFile(filepath.Join(s.dir, "sshd_config"), []byte(config), 0o600))
	_ = os.MkdirAll("/run/sshd", 0o755) // sshd wants it when run as root
	s.start(t, sshd)
	return s
}

func (s *testSSH) start(t *testing.T, sshd string) {
	t.Helper()
	log := &stderrTail{}
	s.cmd = exec.Command(sshd, "-D", "-e", "-f", filepath.Join(s.dir, "sshd_config"))
	s.cmd.Stderr = log
	must(t, s.cmd.Start())
	t.Cleanup(func() { s.cmd.Process.Kill(); s.cmd.Wait() })
	for range 100 {
		c, err := net.Dial("tcp", "127.0.0.1:"+strconv.Itoa(s.port))
		if err == nil {
			c.Close()
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Skip("the SSH server did not start: " + log.String())
}

func (s *testSSH) allow(t *testing.T, m *Backups) {
	t.Helper()
	key, err := m.PublicKey()
	must(t, err)
	must(t, os.WriteFile(filepath.Join(s.dir, "authorized"), []byte(key+"\n"), 0o600))
}

// dest is a folder reached through the server.
func (s *testSSH) dest(t *testing.T, m *Backups, folder string) Destination {
	t.Helper()
	key, err := m.ScanHostKey("127.0.0.1", s.port)
	must(t, err)
	d, err := m.SaveDestination(Destination{Name: "other computer", Type: destSSH, Host: "127.0.0.1",
		Port: s.port, User: s.user, HostKey: key.Key, Path: folder})
	must(t, err)
	return d
}

func TestSSHDestination(t *testing.T) {
	server := startSSH(t)
	app, _ := testServer(t)
	m := app.backups

	key, err := m.ScanHostKey("127.0.0.1", server.port)
	must(t, err)
	out, err := exec.Command("ssh-keygen", "-lf", filepath.Join(server.dir, "host.pub")).Output()
	must(t, err)
	if !strings.Contains(string(out), key.Fingerprint) {
		t.Fatalf("fingerprint %s is not the server's: %s", key.Fingerprint, out)
	}

	folder := filepath.Join(t.TempDir(), "my backups")
	in := Destination{Name: "other", Type: destSSH, Host: "127.0.0.1", Port: server.port, User: server.user,
		HostKey: key.Key, Path: folder}
	if _, err := m.SaveDestination(in); err == nil || !strings.Contains(err.Error(), "did not accept") {
		t.Fatalf("without the key: %v", err)
	}
	server.allow(t, m)
	if _, err := m.SaveDestination(in); err == nil || !strings.Contains(err.Error(), "no such folder") {
		t.Fatalf("without the folder: %v", err)
	}
	must(t, os.Mkdir(folder, 0o700))
	d := server.dest(t, m, folder)
	must(t, m.TestDestination(d.ID))

	p := m.openPlace(d)
	big := make([]byte, 5<<20+12345)
	rand.Read(big)
	sum := sha256.Sum256(big)
	hash := hex.EncodeToString(sum[:])
	dir := destDir("0123456789abcdef", "abc")
	if got, err := p.list(dir); err != nil || len(got) != 0 {
		t.Fatal(got, err)
	}
	// Leftovers of a lost connection go with the next send.
	must(t, os.MkdirAll(filepath.Join(folder, dir), 0o700))
	must(t, os.WriteFile(filepath.Join(folder, dir, "old.zip.part"), []byte("half"), 0o600))
	must(t, p.put(context.Background(), dir, "one.zip", bytes.NewReader(big), int64(len(big)), hash))
	// Again, over what is there.
	must(t, p.put(context.Background(), dir, "one.zip", bytes.NewReader(big), int64(len(big)), hash))
	got, err := p.list(dir)
	must(t, err)
	if len(got) != 1 || got[0] != (placeEntry{"one.zip", false, int64(len(big))}) {
		t.Fatalf("%+v", got)
	}
	in2, err := p.open(context.Background(), dir, "one.zip")
	must(t, err)
	back, err := io.ReadAll(in2)
	must(t, err)
	must(t, in2.Close())
	if !bytes.Equal(back, big) {
		t.Fatalf("read %d bytes, not what was sent", len(back))
	}
	if err := p.put(context.Background(), dir, "two.zip", bytes.NewReader(big), int64(len(big)), strings.Repeat("0", 64)); err == nil {
		t.Fatal("a copy that does not match was kept")
	}
	if err := p.put(context.Background(), dir, "two.zip", bytes.NewReader(big[:100]), int64(len(big)), hash); err == nil {
		t.Fatal("a short copy was kept")
	}
	if got, err = p.list(dir); err != nil || len(got) != 1 {
		t.Fatalf("%+v %v", got, err)
	}
	if free, ok := p.free(); !ok || free <= 0 {
		t.Error("free:", free, ok)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := p.put(ctx, dir, "two.zip", bytes.NewReader(big), int64(len(big)), hash); err == nil {
		t.Fatal("sent after being told to stop")
	}
	must(t, p.remove(dir, "one.zip"))
	must(t, p.remove(dir, "one.zip"))
	if _, err := p.open(context.Background(), dir, "one.zip"); err == nil {
		t.Fatal("opened a file that is gone")
	}

	// Another disk, or an empty folder where one was, gets nothing.
	must(t, os.Rename(folder, folder+".away"))
	must(t, os.Mkdir(folder, 0o700))
	err = p.put(context.Background(), dir, "one.zip", bytes.NewReader(big), int64(len(big)), hash)
	if err == nil || !strings.Contains(err.Error(), "not the one that was set up") {
		t.Fatal(err)
	}
	if entries, _ := os.ReadDir(folder); len(entries) != 0 {
		t.Fatal("wrote into the wrong folder")
	}

	// A computer that shows another key is not trusted.
	wrong := d
	must(t, exec.Command("ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-f", filepath.Join(server.dir, "other")).Run())
	b, err := os.ReadFile(filepath.Join(server.dir, "other.pub"))
	must(t, err)
	wrong.HostKey = strings.Join(strings.Fields(string(b))[:2], " ")
	if err := m.openPlace(wrong).test(); err == nil || !strings.Contains(err.Error(), "not the one you accepted") {
		t.Fatal(err)
	}
}

func TestSSHAddressesAreChecked(t *testing.T) {
	app, _ := testServer(t)
	m := app.backups
	good := Destination{Name: "x", Type: destSSH, Host: "nas.local", User: "me",
		HostKey: "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIA==", Path: "backups"}
	for _, change := range []func(*Destination){
		func(d *Destination) { d.Host = "-oProxyCommand=id" },
		func(d *Destination) { d.Host = "a b" },
		func(d *Destination) { d.User = "-l" },
		func(d *Destination) { d.User = "a b" },
		func(d *Destination) { d.Port = 70000 },
		func(d *Destination) { d.HostKey = "" },
		func(d *Destination) { d.HostKey = good.HostKey + "\nx ssh-ed25519 AAAA" },
		func(d *Destination) { d.Path = "" },
		func(d *Destination) { d.Path = "~/backups" },
	} {
		d := good
		change(&d)
		if err := checkSSH(&d); err == nil {
			t.Errorf("accepted %+v", d)
		}
	}
	must(t, checkSSH(&good))
	if _, err := m.ScanHostKey("-oProxyCommand=id", 22); err == nil {
		t.Error("scanned an option")
	}
}

// A plan sends to another computer, keeps only what it should there, and a copy
// restores from it.
func TestPlanOverSSH(t *testing.T) {
	remote := startSSH(t)
	m, s := testServer(t)
	remote.allow(t, m.backups)
	folder := t.TempDir()
	d := remote.dest(t, m.backups, folder)
	touch(t, s, "as it was")
	plan := addPlan(t, s, d.ID, 6, 2)
	for range 3 {
		runPlan(t, s, plan)
		time.Sleep(1100 * time.Millisecond) // ids and order go by the time
	}
	ids := inDest(t, s, d)
	if len(ids) != 2 {
		t.Fatal("kept", ids)
	}
	touch(t, s, "ruined")
	must(t, backupsOf(s).RestoreFrom(ids[0], RestoreSource{Destination: d.ID}))
	jobDone(t, s)
	if msg := s.View().Message; msg != "" {
		t.Fatal(msg)
	}
	others, err := m.backups.OtherBackups(d.ID)
	if err != nil || len(others) != 0 {
		t.Fatal(others, err)
	}
	must(t, backupsOf(s).DeleteBackup(ids[0], d.ID))
	if left := inDest(t, s, d); len(left) != 1 {
		t.Fatal("kept", left)
	}
}
