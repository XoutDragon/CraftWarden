package extension

// The commands for making a CraftWarden plugin: "craftwarden plugin new",
// "check" and "pack". What a new plugin starts with is built into the program,
// so that it matches this version of the panel.

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"craftwarden/internal/content"
)

// guide is PLUGINS.md for a reader who has only it: links to the repository's
// other files become plain text.
func (r Release) guide() ([]byte, error) {
	b, err := fs.ReadFile(r.Files, "PLUGINS.md")
	return repositoryLink.ReplaceAll(b, []byte("$1")), err
}

var repositoryLink = regexp.MustCompile(`\[([^\]]+)\]\((?:README\.md|LICENSING\.md|plugins/)[^)]*\)`)

const pluginUsage = `usage:
  craftwarden plugin new NAME              start a plugin in a new folder
  craftwarden plugin check [FOLDER|FILE]   run it against a pretend panel and list problems
  craftwarden plugin pack [FOLDER]         check it, then build its .cwplugin file
      --quick      build for this computer only
      --for SYSTEM build for one system only, such as linux-arm64
      --out DIR    where to write it (default: dist in the plugin's folder)
      --no-check   build without running the plugin
check and pack run the plugin's program on this computer, as you.`

// ErrProblems ends a command that has already listed what is wrong.
var ErrProblems = errors.New("the plugin has problems")

// Command runs "craftwarden plugin …". Results for programs go to out,
// everything for a person to say.
func (r Release) Command(args []string, out, say io.Writer) error {
	if len(args) == 0 {
		return errors.New(pluginUsage)
	}
	flags := flag.NewFlagSet("plugin "+args[0], flag.ContinueOnError)
	flags.SetOutput(say)
	flags.Usage = func() { fmt.Fprintln(say, pluginUsage) }
	var quick, noCheck, asJSON bool
	var dir, only string
	if args[0] == "pack" {
		flags.BoolVar(&quick, "quick", false, "")
		flags.StringVar(&only, "for", "", "")
		flags.BoolVar(&noCheck, "no-check", false, "")
		flags.BoolVar(&asJSON, "json", false, "") // for release.sh
		flags.StringVar(&dir, "out", "", "")
	}
	// Options may come before or after the folder.
	var rest []string
	for left := args[1:]; ; {
		if err := flags.Parse(left); err != nil {
			return err
		}
		if flags.NArg() == 0 {
			break
		}
		rest = append(rest, flags.Arg(0))
		left = flags.Args()[1:]
	}
	if len(rest) > 1 {
		return errors.New(pluginUsage)
	}
	target := "."
	if len(rest) == 1 {
		target = rest[0]
	}
	switch args[0] {
	case "new":
		if len(rest) != 1 {
			return errors.New("give the plugin a name: craftwarden plugin new NAME")
		}
		return r.newPlugin(target, say)
	case "check":
		report := checkPlugin(target, say)
		report.print(say)
		if len(report.Problems) > 0 {
			return ErrProblems
		}
		return nil
	case "pack":
		if quick && only == "" {
			only = thisSystem()
		}
		if only != "" && !slices.Contains(allSystems, only) {
			return errors.New("--for takes one of " + strings.Join(allSystems, ", "))
		}
		return packCommand(target, dir, only, noCheck, asJSON, out, say)
	}
	return errors.New(pluginUsage)
}

var notInID = regexp.MustCompile(`[^a-z0-9]+`)

// newPlugin writes a small working plugin into a folder that is new or empty.
func (r Release) newPlugin(folder string, say io.Writer) error {
	abs, err := filepath.Abs(folder)
	if err != nil {
		return err
	}
	id := strings.Trim(notInID.ReplaceAllString(strings.ToLower(filepath.Base(abs)), "-"), "-")
	if !PluginIDRE.MatchString(id) || content.WindowsDevice.MatchString(id) {
		return errors.New("use a name of up to 32 letters, digits and dashes")
	}
	if entries, err := os.ReadDir(abs); err == nil && len(entries) > 0 {
		return fmt.Errorf("%s isn't empty; choose another name or an empty folder", abs)
	} else if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}

	name := strings.Join(strings.Fields(strings.ReplaceAll(id, "-", " ")), " ")
	name = strings.ToUpper(name[:1]) + name[1:]
	if len(name) > 24 { // the tab's limit
		name = strings.TrimSpace(name[:24])
	}
	program, err := os.Executable()
	if err != nil {
		program = "craftwarden"
	}
	if strings.Contains(program, " ") {
		program = `"` + program + `"`
	}
	fill := strings.NewReplacer("{{ID}}", id, "{{NAME}}", name, "{{PROGRAM}}", program)

	files := map[string][]byte{"go.mod": []byte("module cwplugin\n\ngo 1.26\n")}
	for _, source := range []string{"PLUGINS.md", "pluginkit/LICENSE", "pluginkit/pluginkit.go", "pluginkit/types.go"} {
		read := func() ([]byte, error) { return fs.ReadFile(r.Files, source) }
		if source == "PLUGINS.md" {
			read = r.guide
		}
		if files[source], err = read(); err != nil {
			return err
		}
	}
	templates, err := fs.ReadDir(r.Files, "starter")
	if err != nil {
		return err
	}
	for _, t := range templates {
		b, err := fs.ReadFile(r.Files, "starter/"+t.Name())
		if err != nil {
			return err
		}
		target := strings.TrimSuffix(t.Name(), ".tmpl")
		if target == "gitignore" {
			target = ".gitignore"
		}
		files[target] = []byte(fill.Replace(string(b)))
	}
	for _, target := range slices.Sorted(maps.Keys(files)) {
		to := filepath.Join(abs, filepath.FromSlash(target))
		if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
			return err
		}
		f, err := os.OpenFile(to, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
		if err != nil {
			return err
		}
		_, err = f.Write(files[target])
		if err = errors.Join(err, f.Close()); err != nil {
			return err
		}
	}
	fmt.Fprintf(say, "Made the plugin %q in %s\n\nNext, in that folder:\n  %s plugin check .\n  %s plugin pack .\n"+
		"AGENTS.md tells an AI agent how to work on it; PLUGINS.md says what a plugin can do.\n", id, abs, program, program)
	return nil
}

// --- Building a package ---

// A pluginFolder is a plugin's source: plugin.json, with Go code to build or
// with the programs it lists.
type pluginFolder struct {
	dir      string
	raw      map[string]any // plugin.json, to be written back with its programs
	manifest PluginManifest
	isGo     bool
}

var allSystems = []string{"linux-amd64", "linux-arm64", "windows-amd64", "windows-arm64", "darwin-amd64", "darwin-arm64"}

// readPluginFolder reads plugin.json. It also returns what is probably a
// mistake in it, though the panel would take it.
func readPluginFolder(dir string) (f pluginFolder, warnings []string, err error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return f, nil, err
	}
	f.dir = abs
	b, err := os.ReadFile(filepath.Join(abs, "plugin.json"))
	if err != nil {
		return f, nil, fmt.Errorf("there is no plugin.json in %s; make one with: craftwarden plugin new NAME", abs)
	}
	if len(b) > maxManifest {
		return f, nil, errors.New("plugin.json is larger than 64 KB")
	}
	err = json.Unmarshal(b, &f.manifest)
	if err == nil {
		err = json.Unmarshal(b, &f.raw)
	}
	if err != nil {
		var syntax *json.SyntaxError
		if errors.As(err, &syntax) {
			return f, nil, fmt.Errorf("plugin.json line %d is not valid JSON: %v", 1+bytes.Count(b[:syntax.Offset], []byte("\n")), err)
		}
		return f, nil, fmt.Errorf("plugin.json can't be read: %v", err)
	}
	strict := json.NewDecoder(bytes.NewReader(b))
	strict.DisallowUnknownFields()
	if err := strict.Decode(new(PluginManifest)); err != nil {
		warnings = append(warnings, "plugin.json: "+strings.TrimPrefix(err.Error(), "json: ")+", which the panel ignores; check the spelling against PLUGINS.md")
	}
	sources, err := filepath.Glob(filepath.Join(globLiteral(abs), "*.go"))
	if err != nil {
		return f, nil, err
	}
	f.isGo = len(sources) > 0
	return f, warnings, nil
}

// globLiteral keeps a folder's name from being read as a pattern.
func globLiteral(path string) string {
	if os.PathSeparator == '\\' {
		return strings.ReplaceAll(path, "[", "[[]")
	}
	return strings.NewReplacer(`\`, `\\`, "*", `\*`, "?", `\?`, "[", `\[`).Replace(path)
}

// programsFor is where the package keeps each system's program.
func (f pluginFolder) programsFor(systems []string) map[string]string {
	if !f.isGo {
		return f.manifest.Programs
	}
	programs := map[string]string{}
	for _, s := range systems {
		programs[s] = "bin/" + s
		if strings.HasPrefix(s, "windows-") {
			programs[s] += ".exe"
		}
	}
	return programs
}

// build writes the package: the programs for these systems, then plugin.json.
func (f pluginFolder) build(systems []string, say io.Writer) ([]byte, error) {
	programs := f.programsFor(systems)
	temp, err := os.MkdirTemp("", "cwplugin")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(temp)
	root, err := os.OpenRoot(f.dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()

	var packed bytes.Buffer
	z := zip.NewWriter(&packed)
	add := func(name string, data []byte) error {
		// No times, so the same source gives the same file.
		w, err := z.CreateHeader(&zip.FileHeader{Name: name, Method: zip.Deflate})
		if err != nil {
			return err
		}
		_, err = w.Write(data)
		return err
	}
	added := map[string]bool{}
	for _, system := range slices.Sorted(maps.Keys(programs)) {
		file := programs[system]
		if added[file] { // one script can serve several systems
			continue
		}
		added[file] = true
		var data []byte
		if f.isGo {
			built := filepath.Join(temp, path.Base(file))
			goos, arch, _ := strings.Cut(system, "-")
			cmd := exec.Command("go", "build", "-trimpath", "-buildvcs=false", "-ldflags", "-s -w", "-o", built, ".")
			cmd.Dir = f.dir
			cmd.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS="+goos, "GOARCH="+arch, "GOWORK=off")
			cmd.Stdout, cmd.Stderr = say, say
			if err := cmd.Run(); err != nil {
				if errors.Is(err, exec.ErrNotFound) {
					return nil, errors.New("building it needs Go; install it from https://go.dev/dl/ and open a new terminal")
				}
				return nil, fmt.Errorf("go build failed for %s; the errors are above", system)
			}
			if data, err = os.ReadFile(built); err != nil {
				return nil, err
			}
		} else {
			if !safePluginPath(file) || file == "plugin.json" {
				return nil, fmt.Errorf("plugin.json: %q is not a path inside the plugin's folder", file)
			}
			info, err := root.Stat(filepath.FromSlash(file))
			if err != nil || !info.Mode().IsRegular() {
				return nil, fmt.Errorf("the program for %s is missing: put it at %s, or take %s out of programs", system, file, system)
			}
			if info.Size() > maxPluginPackage {
				return nil, fmt.Errorf("%s is larger than 200 MB", file)
			}
			if data, err = root.ReadFile(filepath.FromSlash(file)); err != nil {
				return nil, err
			}
		}
		if err := add(file, data); err != nil {
			return nil, err
		}
	}
	manifest := maps.Clone(f.raw)
	manifest["programs"] = programs
	b, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return nil, err
	}
	if err := add("plugin.json", b); err != nil {
		return nil, err
	}
	if err := z.Close(); err != nil {
		return nil, err
	}
	if packed.Len() > maxPluginPackage {
		return nil, errors.New("the package is larger than 200 MB")
	}
	return packed.Bytes(), nil
}

// packCommand checks a plugin's folder and builds its .cwplugin file.
func packCommand(folder, dir, only string, noCheck, asJSON bool, out, say io.Writer) error {
	f, _, err := readPluginFolder(folder)
	if err != nil {
		return err
	}
	if !noCheck {
		report := checkPlugin(f.dir, say)
		report.print(say)
		if len(report.Problems) > 0 {
			return errors.New("fix these before packing")
		}
	}
	systems := allSystems
	if only != "" {
		systems = []string{only}
	}
	b, err := f.build(systems, say)
	if err != nil {
		return err
	}
	m := f.manifest
	m.Programs = f.programsFor(systems)
	// Without the check nothing else has looked at it, and the id names a file.
	if !PluginIDRE.MatchString(m.ID) || content.WindowsDevice.MatchString(m.ID) {
		return errors.New("plugin.json: the id must be 1 to 32 lowercase letters, digits and dashes")
	}
	if dir == "" {
		dir = filepath.Join(f.dir, "dist")
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	file := filepath.Join(dir, m.ID+".cwplugin")
	if err := os.WriteFile(file, b, 0o644); err != nil {
		return err
	}
	made := fmt.Sprintf("%d systems", len(m.Programs))
	if len(m.Programs) == 1 {
		made = "this computer only"
		if only != "" && only != thisSystem() {
			made = only + " only"
		}
	}
	fmt.Fprintf(say, "Wrote %s (%s). Add it on a server's Extensions tab.\n", file, made)
	if asJSON {
		sum := sha256.Sum256(b)
		return json.NewEncoder(out).Encode(OfficialPlugin{
			ID: m.ID, Name: m.Name, Version: m.Version, Description: m.Description, SHA256: hex.EncodeToString(sum[:]),
		})
	}
	return nil
}
