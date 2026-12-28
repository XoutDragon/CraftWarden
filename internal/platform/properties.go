package platform

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"unicode/utf16"

	"craftwarden/internal/system"
)

// Property is one key in server.properties. Order is kept so the file stays
// familiar to anyone editing it by hand.
type Property struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

func ReadProperties(path string) ([]Property, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return []Property{}, nil
	}
	if err != nil {
		return nil, err
	}
	props := []Property{}
	held := "" // a line that ended in a backslash carries on in the next
	for line := range strings.Lines(string(b)) {
		line = strings.TrimLeft(strings.TrimRight(line, "\r\n"), " \t\f")
		if held == "" && (line == "" || line[0] == '#' || line[0] == '!') {
			continue
		}
		if (len(line)-len(strings.TrimRight(line, `\`)))%2 == 1 {
			held += line[:len(line)-1]
			continue
		}
		line, held = held+line, ""
		k, v := splitProperty(line)
		props = append(props, Property{unescapeProp(k), unescapeProp(v)})
	}
	if held != "" {
		k, v := splitProperty(held)
		props = append(props, Property{unescapeProp(k), unescapeProp(v)})
	}
	return props, nil
}

// splitProperty splits as Java does: the name ends at "=", ":" or a space.
func splitProperty(line string) (string, string) {
	const space = " \t\f"
	for i := 0; i < len(line); i++ {
		switch line[i] {
		case '\\':
			i++
		case '=', ':', ' ', '\t', '\f':
			rest := strings.TrimLeft(line[i:], space)
			if rest != "" && (rest[0] == '=' || rest[0] == ':') {
				rest = strings.TrimLeft(rest[1:], space)
			}
			return line[:i], rest
		}
	}
	return line, ""
}

func unescapeProp(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	var units []uint16
	r := []rune(s)
	for i := 0; i < len(r); i++ {
		if r[i] != '\\' || i+1 == len(r) {
			units = utf16.AppendRune(units, r[i])
			continue
		}
		i++
		switch r[i] {
		case 'n':
			units = append(units, '\n')
		case 't':
			units = append(units, '\t')
		case 'r':
			units = append(units, '\r')
		case 'u':
			if i+4 < len(r) {
				if n, err := strconv.ParseUint(string(r[i+1:i+5]), 16, 16); err == nil {
					units = append(units, uint16(n))
					i += 4
					continue
				}
			}
			units = append(units, 'u')
		default:
			units = utf16.AppendRune(units, r[i])
		}
	}
	return string(utf16.Decode(units))
}

func escapeProp(s string, key bool) string {
	var b strings.Builder
	for i, r := range s {
		switch {
		case r == '\\':
			b.WriteString(`\\`)
		case r == '\n':
			b.WriteString(`\n`)
		case r == '\r':
			b.WriteString(`\r`)
		case r == '\t':
			b.WriteString(`\t`)
		case r == ' ' && (key || i == 0), key && strings.ContainsRune("=:#!", r):
			b.WriteByte('\\')
			b.WriteRune(r)
		case r < 0x20 || r > 0x7e:
			for _, u := range utf16.Encode([]rune{r}) {
				fmt.Fprintf(&b, `\u%04X`, u)
			}
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

func WriteProperties(path string, props []Property) error {
	var b strings.Builder
	b.WriteString("#Minecraft server properties\n")
	for _, p := range props {
		b.WriteString(escapeProp(p.Key, true) + "=" + escapeProp(p.Value, false) + "\n")
	}
	return system.WriteFileAtomic(path, []byte(b.String()))
}

// GetProp reads the last line with a name, as Java does.
func GetProp(props []Property, key, fallback string) string {
	for _, p := range slices.Backward(props) {
		if p.Key == key {
			return p.Value
		}
	}
	return fallback
}

// SetProp leaves one line with the name. A second one further down would be the
// one Java reads.
func SetProp(props []Property, key, value string) []Property {
	i := slices.IndexFunc(props, func(p Property) bool { return p.Key == key })
	if i < 0 {
		return append(props, Property{key, value})
	}
	props[i].Value = value
	rest := slices.DeleteFunc(props[i+1:], func(p Property) bool { return p.Key == key })
	return props[:i+1+len(rest)]
}

func ParsePort(s string) (int, error) {
	n, err := strconv.Atoi(s)
	if err != nil || n < 1024 || n > 65535 {
		return 0, errors.New("the port must be a number from 1024 to 65535")
	}
	return n, nil
}
