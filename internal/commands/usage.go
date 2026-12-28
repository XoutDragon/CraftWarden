package commands

import (
	"slices"
	"strings"
)

// Minecraft describes a command as "/give <targets> <item> [<count>]". This
// reads such a line and follows what a person has typed along it.

// choice is one thing that can stand at a place: a word, or an argument.
type choice struct {
	text string // the word, or the argument's name
	arg  bool
	kind string // the argument's type, which only Bedrock tells
}

// part is one place of a usage.
type part struct {
	raw     string // as Minecraft wrote it
	choices []choice
	jump    bool   // the command goes on as another one
	to      string // which one; "" is any command
}

type usage []part

func (u usage) String() string {
	var raw []string
	for _, p := range u {
		if p.raw != "" {
			raw = append(raw, p.raw)
		}
	}
	return strings.Join(raw, " ")
}

var closing = map[byte]byte{'(': ')', '[': ']', '<': '>'}

// parseUsage reads a usage without its slash. Bedrock and Java Edition before
// 1.13, which list their commands in pages, write [name] and <one|two> where
// others write [<name>] and (one|two).
func parseUsage(s string, paged bool) usage {
	var u usage
	for s = strings.TrimSpace(s); s != ""; s = strings.TrimSpace(s) {
		if to, ok := strings.CutPrefix(s, "-> "); ok {
			return append(u, part{jump: true, to: to})
		}
		if s == "..." {
			return append(u, part{jump: true})
		}
		end := closing[s[0]]
		if end == 0 {
			word, rest, _ := strings.Cut(s, " ")
			u, s = append(u, part{raw: word, choices: []choice{{text: word}}}), rest
			continue
		}
		n := endOf(s, end)
		raw, open := s[:n], s[0]
		s = s[n:]
		p := part{raw: raw}
		inside := strings.TrimSuffix(raw[1:], string(end))
		options := strings.Split(inside, "|")
		for _, o := range options {
			o = strings.TrimSpace(o)
			c := choice{text: o}
			switch name := strings.TrimSuffix(strings.TrimPrefix(o, "<"), ">"); {
			case name != o:
				c = choice{text: name, arg: true}
			case open == '<' && !paged, paged && len(options) == 1:
				c.arg = true
			}
			if name, kind, ok := strings.Cut(c.text, ": "); ok && c.arg {
				c.text, c.kind = name, kind
			}
			p.choices = append(p.choices, c)
		}
		u = append(u, p)
	}
	return u
}

// endOf is where the bracket that s begins with has closed.
func endOf(s string, end byte) int {
	depth := 0
	for i := range len(s) {
		switch s[i] {
		case s[0]:
			depth++
		case end:
			if depth--; depth == 0 {
				return i + 1
			}
		}
	}
	return len(s)
}

// words splits what was typed at its spaces, except those in quotes or
// brackets. whole is false if one of these is still open.
func words(s string) (out []string, whole bool) {
	var quote byte
	depth, from := 0, 0
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case quote != 0:
			if c == '\\' {
				i++
			} else if c == quote {
				quote = 0
			}
		case c == '"', c == '\'' && depth > 0: // elsewhere it is an apostrophe
			quote = c
		case c == '[', c == '{':
			depth++
		case c == ']', c == '}':
			depth--
		case c == ' ' && depth <= 0:
			if i > from {
				out = append(out, s[from:i])
			}
			from = i + 1
		}
	}
	if from < len(s) {
		out = append(out, s[from:])
	}
	return out, quote == 0 && depth <= 0
}

// unsaid reports a usage that ends in a choice. Minecraft leaves out what
// follows one, and tells it when asked about the command up to there.
func (u usage) unsaid() bool { return len(u) == 1 && len(u[0].choices) > 1 }

// step follows one typed word. sent is what stands for it when Minecraft is
// asked what comes next: never what a person typed for an argument, as that may
// be private and would end up in the server's log.
func step(command string, at []usage, word string) (next []usage, sent string) {
	for _, arg := range []bool{false, true} { // a word itself goes before an argument
		for _, u := range at {
			if len(u) == 0 {
				continue
			}
			i := slices.IndexFunc(u[0].choices, func(c choice) bool { return c.arg == arg && (arg || c.text == word) })
			if i < 0 {
				continue
			}
			c := u[0].choices[i]
			rest := slices.Clone(u[1:])
			if arg {
				if sent == "" {
					sent = sample(c.text)
				}
				rest = append(remaining(command, u[0], c), rest...)
			} else {
				sent = word
			}
			next = append(next, rest)
		}
		if len(next) > 0 {
			break
		}
	}
	return next, sent
}

// remaining is the rest of an argument that takes more than one word.
func remaining(command string, p part, c choice) usage {
	name := strings.ToLower(c.text)
	if slices.Contains(toTheEnd, name) || strings.HasSuffix(name, "...") {
		return usage{{raw: p.raw, choices: []choice{c}}}
	}
	axes := ""
	switch {
	case strings.HasPrefix(c.text, "~"):
	case strings.HasSuffix(name, "pos"), strings.HasSuffix(name, "position"),
		slices.Contains([]string{"from", "to", "begin", "end", "location", "facinglocation"}, name),
		name == "destination" && strings.HasSuffix(command, "clone"):
		axes = "yz"
	case name == "center":
		axes = "z"
	case name == "rotation", name == "rot":
		axes = "~"
	}
	var u usage
	for _, axis := range axes {
		raw := "<" + string(axis) + ">"
		if axis == '~' {
			raw = "<pitch>"
		}
		// The mark keeps it from being taken for the start of another.
		u = append(u, part{raw: raw, choices: []choice{{text: "~" + string(axis), arg: true}}})
	}
	return u
}

// toTheEnd are arguments that take all that is left.
var toTheEnd = []string{"message", "reason", "action", "args"}
