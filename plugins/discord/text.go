package main

// Keeping text plain in both directions.

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	maxDiscordText = 2000
	maxGameText    = 256
	maxTemplate    = 500
)

// oneLine drops what would break a line or hide text, keeping spaces.
func oneLine(s string) string {
	s = strings.Map(func(r rune) rune {
		switch {
		case r == '\n' || r == '\r' || r == '\t' || r == '\u2028' || r == '\u2029':
			return ' '
		case unicode.IsControl(r) || r == '§' || r >= 0x202a && r <= 0x202e || r >= 0x2066 && r <= 0x2069:
			return -1
		}
		return r
	}, strings.ToValidUTF8(s, ""))
	return strings.TrimSpace(s)
}

func cutRunes(s string, limit int) string {
	if utf8.RuneCountInString(s) <= limit {
		return s
	}
	return string([]rune(s)[:max(limit-1, 0)]) + "…"
}

// escape makes Discord show text as it is: no formatting, links with other
// words, or mentions. Sending also turns every mention off.
func escape(s string) string {
	var b strings.Builder
	for i, r := range oneLine(s) {
		switch {
		case strings.ContainsRune("\\*_~`|<>[]()", r):
			b.WriteByte('\\')
		// Headings and lists only count at the start of a line.
		case i == 0 && strings.ContainsRune("#-+", r):
			b.WriteByte('\\')
		}
		b.WriteRune(r)
		if r == '@' {
			b.WriteRune('\u200b') // so @everyone isn't even highlighted
		}
	}
	return b.String()
}

var placeholderRE = regexp.MustCompile(`\{([a-z][a-z0-9_]{0,19})\}`)

// checkText checks a message an admin wrote.
func checkText(text string, allowed []string) error {
	if strings.TrimSpace(text) == "" {
		return fmt.Errorf("Write the message to send.")
	}
	if utf8.RuneCountInString(text) > maxTemplate {
		return fmt.Errorf("Use at most %d characters.", maxTemplate)
	}
	for _, m := range placeholderRE.FindAllStringSubmatch(text, -1) {
		if !slices.Contains(allowed, m[1]) {
			names := make([]string, len(allowed))
			for i, a := range allowed {
				names[i] = "{" + a + "}"
			}
			return fmt.Errorf("%s can't be used here. You can use %s.", m[0], strings.Join(names, ", "))
		}
	}
	return nil
}

// render fills a message. The admin's own formatting stays; what comes from the
// game is escaped. It goes through the text once, so a value can't name
// another placeholder.
func render(text string, values map[string]string) string {
	return placeholderRE.ReplaceAllStringFunc(text, func(p string) string {
		if v, ok := values[p[1:len(p)-1]]; ok {
			return escape(v)
		}
		return p
	})
}

var (
	userMention    = regexp.MustCompile(`<@!?(\d+)>`)
	channelMention = regexp.MustCompile(`<#(\d+)>`)
	roleMention    = regexp.MustCompile(`<@&\d+>`)
	customEmoji    = regexp.MustCompile(`<a?:(\w+):\d+>`)
)

type discordUser struct {
	ID         string `json:"id"`
	Username   string `json:"username"`
	GlobalName string `json:"global_name"`
	Bot        bool   `json:"bot"`
}

type discordMember struct {
	Nick string       `json:"nick"`
	User *discordUser `json:"user"`
}

type discordMessage struct {
	Type      int           `json:"type"`
	ChannelID string        `json:"channel_id"`
	Content   string        `json:"content"`
	WebhookID string        `json:"webhook_id"`
	Author    discordUser   `json:"author"`
	Member    discordMember `json:"member"`
	Mentions  []struct {
		discordUser
		Member discordMember `json:"member"`
	} `json:"mentions"`
	Attachments []struct{} `json:"attachments"`
	Stickers    []struct{} `json:"sticker_items"`
}

func displayName(u discordUser, nick string) string {
	for _, name := range []string{nick, u.GlobalName, u.Username} {
		if name = oneLine(name); name != "" {
			return cutRunes(name, 32)
		}
	}
	return "someone"
}

// gameText turns a Discord message into a name and a line for the game. ok is
// false for one that isn't a person talking.
func gameText(m discordMessage, channels map[string]string) (name, text string, ok bool) {
	// 0 is a message and 19 a reply; others are Discord's own notices.
	if m.Author.Bot || m.WebhookID != "" || m.Type != 0 && m.Type != 19 {
		return "", "", false
	}
	text = userMention.ReplaceAllStringFunc(m.Content, func(s string) string {
		id := userMention.FindStringSubmatch(s)[1]
		for _, u := range m.Mentions {
			if u.ID == id {
				return "@" + displayName(u.discordUser, u.Member.Nick)
			}
		}
		return "@someone"
	})
	text = channelMention.ReplaceAllStringFunc(text, func(s string) string {
		if name := channels[channelMention.FindStringSubmatch(s)[1]]; name != "" {
			return "#" + name
		}
		return "#channel"
	})
	text = roleMention.ReplaceAllString(text, "@role")
	text = customEmoji.ReplaceAllString(text, ":$1:")
	text = oneLine(text)
	if len(m.Attachments)+len(m.Stickers) > 0 {
		text = strings.TrimSpace(text + " [attachment]")
	}
	if text == "" {
		return "", "", false
	}
	return displayName(m.Author, m.Member.Nick), text, true
}
