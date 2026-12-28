package platform

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// The test binary doubles as a fake Java.
func TestMain(m *testing.M) {
	if v := os.Getenv("FAKE_JAVA"); v != "" && len(os.Args) == 2 && os.Args[1] == "-version" {
		fmt.Printf("openjdk version %q\n", v+".0.1")
		return
	}
	os.Exit(m.Run())
}

func makeZip(t *testing.T, names ...string) []byte {
	t.Helper()
	var b bytes.Buffer
	w := zip.NewWriter(&b)
	for _, name := range names {
		f, err := w.Create(name)
		must(t, err)
		if !strings.HasSuffix(name, "/") {
			_, err = f.Write([]byte("content of " + name))
			must(t, err)
		}
	}
	must(t, w.Close())
	return b.Bytes()
}

func unzipNames(t *testing.T, dest string, names ...string) error {
	t.Helper()
	archive := filepath.Join(t.TempDir(), "a.zip")
	must(t, os.WriteFile(archive, makeZip(t, names...), 0o600))
	return unzip(archive, dest)
}

func TestUnzip(t *testing.T) {
	dest := filepath.Join(t.TempDir(), "java")
	must(t, unzipNames(t, dest, "jdk-21/", "jdk-21/bin/", "jdk-21/bin/java.exe", "jdk-21/lib/deep/modules"))
	b, err := os.ReadFile(filepath.Join(dest, "bin", "java.exe"))
	must(t, err)
	if string(b) != "content of jdk-21/bin/java.exe" {
		t.Fatalf("got %q", b)
	}
	_, err = os.Stat(filepath.Join(dest, "lib", "deep", "modules"))
	must(t, err)
}

func TestUnzipRefusesUnsafePaths(t *testing.T) {
	outside := filepath.Join(t.TempDir(), "evil")
	for _, name := range []string{
		"jdk/../../evil", "../evil", "jdk/bin/../../../evil",
		"/evil", "/etc/passwd", filepath.ToSlash(outside),
	} {
		parent := t.TempDir()
		if unzipNames(t, filepath.Join(parent, "java"), name) == nil {
			t.Errorf("%q was accepted", name)
		}
		if entries, _ := filepath.Glob(filepath.Join(parent, "evil")); len(entries) != 0 {
			t.Errorf("%q wrote outside the folder", name)
		}
	}
	if _, err := os.Stat(outside); err == nil {
		t.Error("an absolute path was written")
	}
}

// fakeJava stands in for a Temurin download: the archive holds this test
// binary as java, which answers -version with the number beside it.
func fakeJavaArchive(t *testing.T) []byte {
	t.Helper()
	self, err := os.Executable()
	must(t, err)
	program, err := os.ReadFile(self)
	must(t, err)
	name := "jdk-99-jre/bin/java"
	switch runtime.GOOS {
	case "windows":
		name += ".exe"
	case "darwin":
		name = "jdk-99-jre/Contents/Home/bin/java"
	}
	var b bytes.Buffer
	if runtime.GOOS == "windows" {
		w := zip.NewWriter(&b)
		f, err := w.Create(name)
		must(t, err)
		_, err = f.Write(program)
		must(t, err)
		must(t, w.Close())
	} else {
		gz := gzip.NewWriter(&b)
		w := tar.NewWriter(gz)
		must(t, w.WriteHeader(&tar.Header{Name: name, Mode: 0o755, Size: int64(len(program)), Typeflag: tar.TypeReg}))
		_, err := w.Write(program)
		must(t, err)
		must(t, w.Close())
		must(t, gz.Close())
	}
	return b.Bytes()
}

func TestJavaDownload(t *testing.T) {
	archive := fakeJavaArchive(t)
	sum := sha256.Sum256(archive)
	var asked []string
	var site *httptest.Server
	site = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/java" {
			w.Write(archive)
			return
		}
		asked = append(asked, r.URL.Query().Get("os")+" "+r.URL.Query().Get("architecture"))
		if r.URL.Query().Get("architecture") == "aarch64" && r.URL.Query().Get("os") != "linux" {
			fmt.Fprint(w, "[]") // as for Java 8
			return
		}
		fmt.Fprintf(w, `[{"binary":{"package":{"link":%q,"checksum":%q}}}]`, site.URL+"/java", hex.EncodeToString(sum[:]))
	}))
	defer site.Close()

	t.Setenv("FAKE_JAVA", "99")
	in := New(t.TempDir())
	in.adoptium = site.URL
	home := filepath.Join(in.dataDir, "java", "99")
	bin, err := in.downloadJava(context.Background(), 99, home, func(string, int) {})
	must(t, err)
	if bin != javaBinary(home) {
		t.Fatalf("got %s", bin)
	}
	wantOS := map[string]string{"linux": "linux", "darwin": "mac", "windows": "windows"}[runtime.GOOS]
	if len(asked) == 0 || !strings.HasPrefix(asked[0], wantOS+" ") {
		t.Fatalf("asked for %q", asked)
	}
}

func TestJavaPatterns(t *testing.T) {
	env := func(k string) string { return map[string]string{"ProgramFiles": "PF", "LOCALAPPDATA": "LA"}[k] }
	for goos, path := range map[string]string{
		"windows": filepath.Join("PF", "Eclipse Adoptium", "*", "bin", "java.exe"),
		"darwin":  filepath.Join("/", "Library", "Java", "JavaVirtualMachines", "*", "Contents", "Home", "bin", "java"),
		"linux":   "/usr/lib/jvm/*/bin/java",
	} {
		if got := javaPatterns(goos, "/home/me", env); !slices.Contains(got, path) {
			t.Errorf("%s is missing %s in %q", goos, path, got)
		}
	}
}

// Fetches a real Java from Eclipse Temurin and runs it. Set
// CRAFTWARDEN_REAL_DOWNLOADS=1 to include it; CI does.
func TestRealJavaDownload(t *testing.T) {
	if os.Getenv("CRAFTWARDEN_REAL_DOWNLOADS") != "1" {
		t.Skip("set CRAFTWARDEN_REAL_DOWNLOADS=1 to download Java")
	}
	in := New(t.TempDir())
	bin, err := in.downloadJava(context.Background(), 21, filepath.Join(in.dataDir, "java", "21"), func(string, int) {})
	must(t, err)
	if got := javaMajor(bin); got != 21 {
		t.Fatalf("%s reports Java %d", bin, got)
	}
}

func TestProperties(t *testing.T) {
	path := filepath.Join(t.TempDir(), "server.properties")
	must(t, os.WriteFile(path, []byte("#comment\r\nmotd=\\u00A7aHi\\: there\r\nempty=\nserver-port=25565\n"), 0o600))
	got, err := ReadProperties(path)
	must(t, err)
	want := []Property{{"motd", "§aHi: there"}, {"empty", ""}, {"server-port", "25565"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %q", got)
	}
	want = append(want, Property{"odd key", " a\\b\n🎄=#"})
	must(t, WriteProperties(path, want))
	if got, _ = ReadProperties(path); !reflect.DeepEqual(got, want) {
		t.Fatalf("round trip gave %q", got)
	}
}

func TestNeoForgeMinecraft(t *testing.T) {
	for id, want := range map[string]string{
		"20.2.88": "1.20.2", "20.4.237": "1.20.4", "21.0.167": "1.21", "21.1.228": "1.21.1", "21.11.3-beta": "1.21.11",
		"26.1.0.5-beta": "26.1", "26.1.2.40": "26.1.2", "26.4.1.5-beta": "26.4.1",
		"26.1.0.0-alpha.1+snapshot-1": "", "0.25w14craftmine.3-beta": "", "26.1.2": "", "21.1": "",
	} {
		if got, _, ok := neoforgeMinecraft(id); got != want || ok != (want != "") {
			t.Errorf("NeoForge %s is for %q, want %q", id, got, want)
		}
	}
}

func TestBedrockDownloadsOnlyFromMojang(t *testing.T) {
	for address, ok := range map[string]bool{
		"https://www.minecraft.net/a.zip": true, "http://www.minecraft.net/a.zip": false,
		"https://minecraft.net.example.com/a.zip": false, "https://evilminecraft.net/a.zip": false,
		"https://user@example.com/www.minecraft.net": false,
	} {
		u, err := url.Parse(address)
		must(t, err)
		if mojangHost(u) != ok {
			t.Errorf("%s: %v", address, !ok)
		}
	}
	// Neither a listed address elsewhere nor a redirect to one is followed.
	elsewhere := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("the other host was asked")
	}))
	defer elsewhere.Close()
	mojang := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, elsewhere.URL+"/bedrock-server-1.0.0.0.zip", http.StatusFound)
	}))
	defer mojang.Close()
	links := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"result":{"links":[{"downloadType":"serverBedrockLinux","downloadUrl":%q}]}}`, elsewhere.URL+"/bedrock-server-1.0.0.0.zip")
	}))
	defer links.Close()
	in := New(t.TempDir())
	in.GOOS, in.GOARCH = "linux", "amd64"
	in.BedrockURL = links.URL
	in.BedrockAllowed = func(u *url.URL) bool { return "http://"+u.Host == mojang.URL }
	b := &BedrockServer{in: in}
	if _, err := b.Fetch(context.Background(), "1.0.0.0", mojang.URL+"/bedrock-server-1.0.0.0.zip", t.TempDir(), func(string, int) {}); err == nil {
		t.Fatal("followed a redirect away")
	}
	if _, err := b.Versions(context.Background()); err == nil {
		t.Fatal("offered a download from another host")
	}
}

func TestBedrockArchiveStaysInside(t *testing.T) {
	for _, name := range []string{"../out", "/abs", `..\out`, "a/../../out"} {
		dir := t.TempDir()
		archive := filepath.Join(dir, "a.zip")
		must(t, os.WriteFile(archive, makeZip(t, "bedrock_server", name), 0o600))
		if unpackBedrock(archive, filepath.Join(dir, "in"), "bedrock_server") == nil {
			t.Errorf("unpacked %q", name)
		}
		if _, err := os.Stat(filepath.Join(dir, "in")); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%q wrote something", name)
		}
	}
}

func TestBedrockUDPPorts(t *testing.T) {
	for in, want := range map[string][2]int{"": {7, 7}, "19489": {19489, 19489}, "29489:19489": {19489, 19489},
		"19400-19500": {19400, 19500}, "21200-21300:19400-19500": {19400, 19500}, "nonsense": {7, 7}} {
		if first, last := UDPPorts([]Property{{"server-udp-ports", in}}, 7); first != want[0] || last != want[1] {
			t.Errorf("%q: %d-%d", in, first, last)
		}
	}
}
