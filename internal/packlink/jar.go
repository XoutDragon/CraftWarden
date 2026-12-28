package packlink

// What a mod's jar says about itself: its mod ids and what it does not work
// with. A jar is a stranger's file, so everything read from it is bounded, and
// a jar that can't be understood is treated as saying nothing.

import (
	"archive/zip"
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"slices"
	"strconv"
	"strings"

	"craftwarden/internal/platform"
)

const (
	maxModMeta   = 1 << 20 // bytes of one metadata file
	maxModBreaks = 200
	maxModIDs    = 200
	// Comparing versions costs their length times the number of terms.
	maxModText   = 128 // characters of a mod id or version
	maxRangeText = 256
	maxRanges    = 20 // of one break
)

// unreadRange stands for a range too long to look at. No version matches it,
// and matches says it could not tell.
var unreadRange = []string{"?"}

type jarMeta struct {
	ids         map[string]string // mod id, or one it provides, to its version
	own         []string          // the ids of the mods themselves
	breaks      []modBreak
	environment string // "server" when the mod is of no use to a player
	unread      bool   // some or all of what it says could not be read
}

// add records an id the jar answers to, and its version.
func (m *jarMeta) add(id, version string) bool {
	if id == "" || len(id) > maxModText || len(m.ids) >= maxModIDs {
		m.unread = true
		return false
	}
	if len(version) > maxModText {
		version, m.unread = "", true
	}
	m.ids[id] = version
	return true
}

func (m *jarMeta) addBreak(br modBreak) {
	if len(m.breaks) >= maxModBreaks || len(br.target) > maxModText {
		m.unread = true
		return
	}
	long := func(r string) bool { return len(r) > maxRangeText }
	if len(br.ranges) > maxRanges || slices.ContainsFunc(br.ranges, long) {
		br.ranges, m.unread = unreadRange, true
	}
	m.breaks = append(m.breaks, br)
}

// modBreak says the jar does not work with some versions of another mod.
type modBreak struct {
	target string
	ranges []string // any of them
	maven  bool     // NeoForge's "[1,2)" rather than Fabric's ">=1 <2"
}

// matches reports whether the version is one of those named, and whether that
// could be told at all.
func (b modBreak) matches(version string) (match, known bool) {
	known = true
	for _, r := range b.ranges {
		var m, k bool
		if b.maven {
			m, k = inMavenRange(r, version)
		} else {
			m, k = inFabricRange(r, version)
		}
		if m && k {
			return true, true
		}
		known = known && k
	}
	return false, known
}

// readJarMeta reads the metadata file the loader would.
func readJarMeta(f io.ReaderAt, size int64, loader string) jarMeta {
	meta := jarMeta{ids: map[string]string{}}
	z, err := zip.NewReader(f, size)
	// Nothing is unpacked, so odd names inside don't matter.
	if err != nil && !errors.Is(err, zip.ErrInsecurePath) {
		meta.unread = true
		return meta
	}
	read := func(name string) []byte {
		for _, zf := range z.File {
			if zf.Name != name {
				continue
			}
			r, err := zf.Open()
			if err != nil {
				meta.unread = true
				return nil
			}
			defer r.Close()
			b, err := io.ReadAll(io.LimitReader(r, maxModMeta+1))
			if err != nil || len(b) > maxModMeta {
				meta.unread = true
				return nil
			}
			return b
		}
		return nil
	}
	switch loader {
	case platform.KindFabric:
		if b := read("fabric.mod.json"); b != nil {
			meta.readFabric(b)
		}
	case platform.KindNeoForge:
		if b := read("META-INF/neoforge.mods.toml"); b != nil {
			meta.readNeoForge(b, manifestVersion(read("META-INF/MANIFEST.MF")))
		}
	}
	return meta
}

func (m *jarMeta) readFabric(b []byte) {
	var in struct {
		ID          string                     `json:"id"`
		Version     string                     `json:"version"`
		Provides    json.RawMessage            `json:"provides"`
		Environment string                     `json:"environment"`
		Breaks      map[string]json.RawMessage `json:"breaks"`
	}
	b = bytes.TrimPrefix(b, []byte("\ufeff"))
	if json.Unmarshal(escapeControls(b), &in) != nil || !m.add(in.ID, in.Version) {
		m.unread = true
		return
	}
	m.own = []string{in.ID}
	m.environment = in.Environment
	var provides []string
	if len(in.Provides) > 0 && json.Unmarshal(in.Provides, &provides) != nil {
		m.unread = true
	}
	for _, id := range provides {
		m.add(id, in.Version)
	}
	// Sorted, so the same jar always reads the same when there are too many.
	for _, target := range slices.Sorted(maps.Keys(in.Breaks)) {
		raw := in.Breaks[target]
		br := modBreak{target: target}
		var one string
		if json.Unmarshal(raw, &one) == nil {
			br.ranges = []string{one}
		} else if json.Unmarshal(raw, &br.ranges) != nil {
			m.unread = true
			continue
		}
		m.addBreak(br)
	}
}

// escapeControls allows the raw line breaks inside strings that Fabric accepts
// and encoding/json does not.
func escapeControls(b []byte) []byte {
	out := make([]byte, 0, len(b))
	inString, escaped := false, false
	for _, c := range b {
		switch {
		case escaped:
			escaped = false
		case inString && c == '\\':
			escaped = true
		case c == '"':
			inString = !inString
		case inString && c < 0x20:
			out = append(out, ' ')
			continue
		}
		out = append(out, c)
	}
	return out
}

func manifestVersion(b []byte) string {
	for line := range strings.Lines(string(b)) {
		if v, ok := strings.CutPrefix(line, "Implementation-Version:"); ok {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

var tomlName = strings.NewReplacer(`"`, "", "'", "", " ", "")

// readNeoForge reads the parts of neoforge.mods.toml we need: [[mods]] and
// [[dependencies.<id>]] tables with plain string values.
func (m *jarMeta) readNeoForge(b []byte, jarVersion string) {
	tables := tomlTables(strings.TrimPrefix(string(b), "\ufeff"))
	for _, t := range tables {
		if t.name == "mods" && t.values["modId"] != "" {
			id, v := t.values["modId"], t.values["version"]
			if v == "${file.jarVersion}" {
				v = jarVersion
			}
			if m.add(id, v) {
				m.own = append(m.own, id)
			}
		}
	}
	for _, t := range tables {
		if t.inline && (t.name == "dependencies" || t.name == "") {
			m.unread = true // dependencies written as inline arrays
		}
		if !strings.HasPrefix(t.name, "dependencies.") || !strings.EqualFold(t.values["type"], "incompatible") {
			continue
		}
		if id := t.values["modId"]; id != "" {
			m.addBreak(modBreak{target: id, ranges: []string{t.values["versionRange"]}, maven: true})
		}
	}
}

type tomlTable struct {
	name   string
	values map[string]string
	inline bool // has an array or table as a value, which is not read
}

// tomlTables splits a mods.toml into its tables, keeping string values.
// Multi-line strings, which hold descriptions, are skipped over.
func tomlTables(s string) []tomlTable {
	tables := []tomlTable{{values: map[string]string{}}}
	open := "" // the quote of a multi-line string we are inside
	for line := range strings.Lines(s) {
		line = strings.TrimSpace(line)
		if open != "" {
			if strings.Contains(line, open) {
				open = ""
			}
			continue
		}
		if strings.HasPrefix(line, "[") {
			name, _, _ := strings.Cut(strings.TrimLeft(line, "["), "]")
			name = tomlName.Replace(name)
			tables = append(tables, tomlTable{name: name, values: map[string]string{}})
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok || strings.HasPrefix(line, "#") {
			continue
		}
		key, value = strings.Trim(strings.TrimSpace(key), `"'`), strings.TrimSpace(value)
		if q := value[:min(3, len(value))]; q == `"""` || q == "'''" {
			if !strings.Contains(value[3:], q) {
				open = q
			}
			continue
		}
		if value != "" && (value[0] == '[' || value[0] == '{') &&
			(key == "dependencies" || tables[len(tables)-1].name == "dependencies") {
			tables[len(tables)-1].inline = true
		}
		if len(value) < 2 || value[0] != '"' && value[0] != '\'' {
			continue
		}
		if end := strings.IndexByte(value[1:], value[0]); end >= 0 {
			tables[len(tables)-1].values[key] = value[1 : 1+end]
		}
	}
	return tables
}

// --- Versions ---

type semver struct {
	core []int
	pre  []string
}

// parseVersion understands versions like 1.2.3-beta.1+build.
func parseVersion(s string) (semver, bool) {
	s, _, _ = strings.Cut(s, "+")
	core, pre, has := strings.Cut(s, "-")
	var v semver
	for _, part := range strings.Split(core, ".") {
		n, err := strconv.Atoi(part)
		if err != nil || n < 0 {
			return v, false
		}
		v.core = append(v.core, n)
	}
	if has {
		v.pre = []string{}
		if pre != "" {
			v.pre = strings.Split(pre, ".")
		}
	}
	return v, true
}

func compareSemver(a, b semver) int {
	for i := range max(len(a.core), len(b.core)) {
		var x, y int
		if i < len(a.core) {
			x = a.core[i]
		}
		if i < len(b.core) {
			y = b.core[i]
		}
		if c := cmp.Compare(x, y); c != 0 {
			return c
		}
	}
	// A pre-release comes before its release.
	switch {
	case a.pre == nil && b.pre == nil:
		return 0
	case a.pre == nil:
		return 1
	case b.pre == nil:
		return -1
	}
	return slices.CompareFunc(a.pre, b.pre, func(x, y string) int {
		n, e1 := strconv.Atoi(x)
		o, e2 := strconv.Atoi(y)
		switch {
		case e1 == nil && e2 == nil:
			return cmp.Compare(n, o)
		case e1 == nil:
			return -1
		case e2 == nil:
			return 1
		}
		return strings.Compare(x, y)
	})
}

// inFabricRange matches predicates such as ">=1.2 <2", "~1.2", "1.2.x" or "*".
func inFabricRange(r, version string) (match, known bool) {
	match = true
	for _, term := range strings.Fields(r) {
		if term == "*" {
			continue
		}
		op := term[:len(term)-len(strings.TrimLeft(term, "<>=^~"))]
		want := term[len(op):]
		if want == version && (op == "" || op == "=") {
			continue
		}
		v, ok := parseVersion(version)
		if !ok {
			return false, false
		}
		// "1.2.x" is every version that starts with 1.2.
		parts := strings.Split(want, ".")
		if i := slices.IndexFunc(parts, func(p string) bool { return p == "x" || p == "X" || p == "*" }); i >= 0 {
			w, ok := parseVersion(strings.Join(parts[:i], "."))
			if !ok || op != "" && op != "=" {
				return false, false
			}
			match = match && len(v.core) >= len(w.core) && slices.Equal(v.core[:len(w.core)], w.core)
			continue
		}
		w, ok := parseVersion(want)
		if !ok {
			return false, false
		}
		c := compareSemver(v, w)
		same := func(n int) bool {
			at := func(x semver, i int) int {
				if i < len(x.core) {
					return x.core[i]
				}
				return 0
			}
			for i := range n {
				if at(v, i) != at(w, i) {
					return false
				}
			}
			return true
		}
		var m bool
		switch op {
		case "", "=":
			m = c == 0
		case ">":
			m = c > 0
		case ">=":
			m = c >= 0
		case "<":
			m = c < 0
		case "<=":
			m = c <= 0
		case "^":
			m = c >= 0 && same(1)
		case "~":
			m = c >= 0 && same(2)
		default:
			return false, false
		}
		match = match && m
	}
	return match, true
}

// inMavenRange matches ranges such as "[1.0,2.0)", "(,1.5]" or "[1.0]", or
// several of them.
func inMavenRange(r, version string) (match, known bool) {
	r = strings.ReplaceAll(r, " ", "")
	if r == "" || r == "*" {
		return true, true
	}
	v, ok := parseVersion(version)
	if !ok {
		return false, false
	}
	for r != "" {
		end := strings.IndexAny(r, ")]")
		if end < 1 || r[0] != '[' && r[0] != '(' {
			return false, false
		}
		low, high, isRange := strings.Cut(r[1:end], ",")
		if !isRange {
			high = low
			if low == "" {
				return false, false
			}
		}
		in := true
		for i, bound := range []string{low, high} {
			if bound == "" {
				continue
			}
			w, ok := parseVersion(bound)
			if !ok {
				return false, false
			}
			c := compareSemver(v, w)
			inclusive := r[0] == '['
			if i == 1 {
				c, inclusive = -c, r[end] == ']'
			}
			in = in && (c > 0 || c == 0 && inclusive)
		}
		if in {
			return true, true
		}
		r = strings.TrimPrefix(r[end+1:], ",")
	}
	return false, true
}
