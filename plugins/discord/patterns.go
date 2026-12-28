package main

// The events admins add: plain text with {placeholders}, matched against a
// whole console line after its log prefix.

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode"
)

const maxPattern = 300

// The prefixes of vanilla, Paper, NeoForge, Forge and Bedrock, with 26.4's
// "System chat: ". The first two groups are the thread, where one is named.
var prefixRE = regexp.MustCompile(`^(?:NO LOG FILE! - )?(?:` +
	`\[\d\d:\d\d:\d\d\] \[([^\]]*)/[A-Z]+\](?: \[[^\]]*\])?:|` +
	`\[\d\d[A-Za-z]{3}\d{4} [\d:.]+\] \[([^\]]*)/[A-Z]+\](?: \[[^\]]*\])?:|` +
	`\[\d\d:\d\d:\d\d [A-Z]+\]:|` +
	`\[\d{4}-\d\d-\d\d \d\d:\d\d:\d\d(?::\d{3})? [A-Z]+\]|` +
	`\d{4}-\d\d-\d\d \d\d:\d\d:\d\d \[[A-Z]+\]) (?:System chat: )?(.*)$`)

// afterPrefix splits a console line. ok is false for a line without a log
// prefix, such as part of a stack trace.
func afterPrefix(line string) (rest, thread string, ok bool) {
	m := prefixRE.FindStringSubmatch(line)
	if m == nil {
		return "", "", false
	}
	return m[3], m[1] + m[2], true
}

var (
	angleRE = regexp.MustCompile(`^(?:\[Not Secure\] )?(?:<|\* )`)
	saidRE  = regexp.MustCompile(`^(?:\[Not Secure\] )?\[(\.?\w{1,16})\] `)
	// How chat plugins often write chat: "[Rank] Steve: hi" or "Steve » hi".
	formattedRE = regexp.MustCompile(`^(?:\[[^\]]{1,32}\] ?)*(\.?\w{1,16}) ?(?::|»|>|≫) `)
)

// typed says whether a line carries what a player typed, going by the players
// seen on the server. Chat plugins can write chat in ways it doesn't know, which
// is why a pattern also has to begin with words or a player's name.
func typed(rest, thread string, players map[string]bool) bool {
	if strings.Contains(thread, "Chat Thread") || angleRE.MatchString(rest) ||
		strings.Contains(rest, " issued server command: ") {
		return true
	}
	if m := saidRE.FindStringSubmatch(rest); m != nil && (players[m[1]] || m[1] == "Server" || m[1] == "Rcon") {
		return true
	}
	m := formattedRE.FindStringSubmatch(rest)
	return m != nil && players[m[1]]
}

type pattern struct {
	re    *regexp.Regexp
	names []string
}

// compile checks a pattern. typedToo says whether it may match what players
// type.
func compile(text string, typedToo bool) (pattern, error) {
	var p pattern
	text = strings.TrimSpace(text)
	if text == "" || len(text) > maxPattern {
		return p, fmt.Errorf("Write a pattern of at most %d characters.", maxPattern)
	}
	var expr strings.Builder
	expr.WriteString("^")
	found := placeholderRE.FindAllStringSubmatchIndex(text, -1)
	at, letters := 0, 0
	for i, m := range found {
		literal, name := text[at:m[0]], text[m[2]:m[3]]
		if i > 0 && literal == "" {
			return p, fmt.Errorf("Put something between two placeholders.")
		}
		for _, r := range literal {
			if !unicode.IsSpace(r) {
				letters++
			}
		}
		expr.WriteString(regexp.QuoteMeta(literal))
		at = m[1]
		isPlayer := strings.HasPrefix(name, "player")
		switch {
		case isPlayer:
			expr.WriteString(`(\.?\w{1,16})`)
		case strings.HasPrefix(name, "number"):
			expr.WriteString(`(-?\d+(?:\.\d+)?)`)
		case at == len(text):
			expr.WriteString(`(.+)`)
		default:
			expr.WriteString(`(.+?)`)
		}
		// Anyone can begin a chat line with their own words.
		if i == 0 && !typedToo && !(isPlayer && m[0] == 0) && !strings.ContainsFunc(literal, wordRune) {
			return p, fmt.Errorf("Begin the pattern with words from the line or with {player}, or turn on “Match what players type”.")
		}
		p.names = append(p.names, name)
	}
	for _, r := range text[at:] {
		if !unicode.IsSpace(r) {
			letters++
		}
	}
	if letters < 3 {
		return p, fmt.Errorf("Keep at least 3 characters of the line, so the pattern doesn't match everything.")
	}
	expr.WriteString(regexp.QuoteMeta(text[at:]) + "$")
	re, err := regexp.Compile(expr.String())
	if err != nil {
		return p, fmt.Errorf("That pattern can't be used.")
	}
	p.re = re
	return p, nil
}

func wordRune(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }

// match reads the placeholders' values from a line.
func (p pattern) match(line string, players map[string]bool, typedToo bool) (map[string]string, bool) {
	rest, thread, ok := afterPrefix(line)
	if !ok || !typedToo && typed(rest, thread, players) {
		return nil, false
	}
	m := p.re.FindStringSubmatch(rest)
	if m == nil {
		return nil, false
	}
	values := map[string]string{}
	for i, name := range p.names {
		if _, seen := values[name]; !seen {
			values[name] = m[i+1]
		}
	}
	return values, true
}

var (
	uuidRE    = regexp.MustCompile(`\b[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}\b`)
	addressRE = regexp.MustCompile(`/?\[?\b\d{1,3}(?:\.\d{1,3}){3}\]?(?::\d+)?`)
	numberRE  = regexp.MustCompile(`-?\b\d+(?:\.\d+)?\b`)
	// A line that starts with one of these after a word starts with a name.
	namedRE = regexp.MustCompile(`^(\.?\w{1,16}) (?:lost connection|logged in|has |was |joined|left|moved|issued|whispers|is )`)
)

// suggest turns a console line into a pattern, the changing parts made into
// placeholders.
func suggest(line string, players map[string]bool) (string, bool) {
	rest, _, ok := afterPrefix(line)
	if !ok {
		return "", false
	}
	known := []string{}
	for name := range players {
		known = append(known, name)
	}
	if m := namedRE.FindStringSubmatch(rest); m != nil && !players[m[1]] {
		known = append(known, m[1])
	}
	slices.SortFunc(known, func(a, b string) int { return len(b) - len(a) })

	used := map[string]int{}
	next := func(kind string) string {
		used[kind]++
		if used[kind] == 1 {
			return "{" + kind + "}"
		}
		return fmt.Sprintf("{%s%d}", kind, used[kind])
	}
	// Braces in the line itself would read as placeholders.
	rest = placeholderRE.ReplaceAllStringFunc(rest, func(string) string { return next("text") })

	reason := ""
	if before, after, found := strings.Cut(rest, ": "); found && after != "" {
		for _, name := range known {
			if strings.HasPrefix(before, name+" ") {
				rest, reason = before+": ", next("reason")
				break
			}
		}
	}
	for _, re := range []struct {
		re   *regexp.Regexp
		kind string
	}{{uuidRE, "id"}, {addressRE, "address"}} {
		rest = re.re.ReplaceAllStringFunc(rest, func(string) string { return next(re.kind) })
	}
	for _, name := range known {
		word := regexp.MustCompile(`(^|[^\w.{])` + regexp.QuoteMeta(name) + `($|[^\w}])`)
		for range 4 {
			m := word.FindStringSubmatchIndex(rest)
			if m == nil {
				break
			}
			rest = rest[:m[3]] + next("player") + rest[m[4]:]
		}
	}
	// Not the numbers inside the placeholders just made.
	var out strings.Builder
	at := 0
	for _, m := range placeholderRE.FindAllStringIndex(rest, -1) {
		out.WriteString(numberRE.ReplaceAllStringFunc(rest[at:m[0]], func(string) string { return next("number") }))
		out.WriteString(rest[m[0]:m[1]])
		at = m[1]
	}
	out.WriteString(numberRE.ReplaceAllStringFunc(rest[at:], func(string) string { return next("number") }))
	return out.String() + reason, true
}
