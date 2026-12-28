package logs

import (
	"bytes"
	"compress/gzip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"craftwarden/internal/fakes"
	"craftwarden/internal/paneltest"
	"craftwarden/internal/server"
)

var (
	must  = fakes.Must
	write = paneltest.Write
)

func TestMain(m *testing.M) { fakes.Main(m) }

func testServer(t *testing.T) *server.Server {
	t.Helper()
	m, err := server.NewManager(t.TempDir())
	must(t, err)
	must(t, m.Load())
	s := paneltest.Open(t, m)
	t.Cleanup(func() { m.StopAll(time.Now().Add(5 * time.Second)) })
	return s
}

func packed(t *testing.T, text string) string {
	t.Helper()
	var b bytes.Buffer
	z := gzip.NewWriter(&b)
	_, err := z.Write([]byte(text))
	must(t, err)
	must(t, z.Close())
	return b.String()
}

func says(t *testing.T, s *server.Server, name string) Text {
	t.Helper()
	text, err := Read(s, name)
	must(t, err)
	return text
}

func TestLogs(t *testing.T) {
	s := testServer(t)
	if list, err := List(s); err != nil || len(list) != 0 {
		t.Fatalf("%v, %v", list, err)
	}
	write(t, s, "logs/latest.log", "one\n\x1b[31mtwo\x1b[0m swordfish\n")
	write(t, s, "logs/2026-05-01-1.log.gz", packed(t, "earlier\n"))
	write(t, s, "logs/broken.log.gz", "not packed")
	write(t, s, "logs/notes.txt", "no log")
	write(t, s, "crash-reports/crash-1.txt", "it broke")
	old := time.Now().Add(-time.Hour)
	must(t, os.Chtimes(filepath.Join(s.FilesDir(), "logs/2026-05-01-1.log.gz"), old, old))

	list, err := List(s)
	must(t, err)
	if len(list) != 4 || list[3].Name != "logs/2026-05-01-1.log.gz" || list[3].Crash {
		t.Errorf("%+v", list)
	}
	s.Redact("swordfish")
	if got := says(t, s, "logs/latest.log"); got.Text != "one\ntwo (secret)\n" || got.Cut {
		t.Errorf("%+v", got)
	}
	if got := says(t, s, "logs/2026-05-01-1.log.gz"); got.Text != "earlier\n" {
		t.Errorf("%+v", got)
	}
	if got := says(t, s, "crash-reports/crash-1.txt"); got.Text != "it broke" {
		t.Errorf("%+v", got)
	}
	if _, err := Read(s, "logs/broken.log.gz"); err == nil || !strings.Contains(err.Error(), "damaged") {
		t.Error(err)
	}
}

// Someone who may not see the files must not get at them through a log.
func TestLogsAreOnlyLogs(t *testing.T) {
	s := testServer(t)
	write(t, s, "server.properties", "rcon.password=swordfish\n")
	write(t, s, "logs/latest.log", "x")
	links := map[string]string{"logs/link.log": "../server.properties", "crash-reports": "logs"}
	for name, to := range links {
		if err := os.Symlink(to, filepath.Join(s.FilesDir(), name)); err != nil {
			t.Skip(err) // Windows may not allow it
		}
	}
	list, err := List(s)
	must(t, err)
	if len(list) != 1 {
		t.Errorf("%+v", list)
	}
	for _, name := range []string{"logs/link.log", "server.properties", "logs/../server.properties", "../panel.json", "logs", "", "crash-reports/latest.log"} {
		if got, err := Read(s, name); err == nil {
			t.Errorf("%q gave %q", name, got.Text)
		}
	}
}

func TestLongLogs(t *testing.T) {
	s := testServer(t)
	line := strings.Repeat("x", 99) + "\n"
	long := "first\n" + strings.Repeat(line, 3*maxText/len(line)) + "last\n"
	write(t, s, "logs/latest.log", long)
	write(t, s, "logs/old.log.gz", packed(t, long))
	for _, name := range []string{"logs/latest.log", "logs/old.log.gz"} {
		got := says(t, s, name)
		if !got.Cut || len(got.Text) > maxText || len(got.Text) < maxText-200 || !strings.HasPrefix(got.Text, "xxx") ||
			strings.Index(got.Text, "\n") != 99 || !strings.HasSuffix(got.Text, "x\nlast\n") {
			t.Errorf("%s: %d bytes, cut %v", name, len(got.Text), got.Cut)
		}
	}
}

func TestASecretCutInHalf(t *testing.T) {
	s := testServer(t)
	secret := strings.Repeat("0123456789abcdef", 3)
	s.Redact(secret)
	// One line without an end, so that what is shown begins inside the secret.
	long := "x" + secret + strings.Repeat("a", maxText-40)
	write(t, s, "logs/latest.log", long)
	write(t, s, "logs/old.log.gz", packed(t, long))
	for _, name := range []string{"logs/latest.log", "logs/old.log.gz"} {
		if got := says(t, s, name); !got.Cut || strings.Trim(got.Text, "a") != "" || len(got.Text) < maxText/2 {
			t.Errorf("%s: %d bytes, starting %q", name, len(got.Text), got.Text[:min(50, len(got.Text))])
		}
	}
}
