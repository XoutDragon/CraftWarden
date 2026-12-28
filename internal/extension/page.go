package extension

// A plugin's page is data, which the panel draws with its own components. What
// a plugin sends is cut down here to what may be shown.

import (
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"craftwarden/internal/server"
	"craftwarden/pluginkit"
)

const (
	maxBlocks = 100
	maxFields = 100
	maxRows   = 500
)

// Shown removes what a person couldn't see and keeps text to a size.
func Shown(s string, limit int) string {
	s = strings.ToValidUTF8(Clean(s), "")
	if utf8.RuneCountInString(s) > limit {
		s = string([]rune(s)[:limit]) + "…"
	}
	return s
}

// scalar accepts the values a form can hold.
func scalar(v any) (any, bool) {
	switch v := v.(type) {
	case string:
		return strings.ToValidUTF8(v, ""), len(v) <= 100_000
	case float64, bool:
		return v, true
	}
	return nil, false
}

func cut[T any](list []T, limit int) []T { return list[:min(len(list), limit)] }

func httpsOnly(link string) string {
	u, err := url.Parse(link)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || len(link) > 2000 ||
		strings.ContainsFunc(link, func(r rune) bool { return hidden(r) || unicode.IsSpace(r) }) {
		return ""
	}
	return u.String()
}

func ButtonValues(values map[string]any) map[string]any {
	out := map[string]any{}
	for k, v := range values {
		if s, ok := scalar(v); ok && len(out) < maxFields {
			out[k] = s
		}
	}
	return out
}

var serverID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// CleanPage keeps only what the panel knows how to draw. A secret never goes to
// the browser, only whether there is one.
func CleanPage(in pluginkit.Page) pluginkit.Page { return CleanPageNoting(in, func(string, bool) {}) }

// CleanPageNoting is CleanPage, telling tell each thing it changes or leaves
// out, which plugin check reports. minor is true for the removal of characters
// nobody would see.
func CleanPageNoting(in pluginkit.Page, tell func(what string, minor bool)) pluginkit.Page {
	note := func(what string) { tell(what, false) }
	out := pluginkit.Page{Blocks: []pluginkit.Block{}}
	where := "the page"
	text := func(what, s string, limit int) string {
		t := Shown(s, limit)
		switch {
		case t == s:
		case utf8.RuneCountInString(Clean(s)) > limit:
			note(fmt.Sprintf("%s: the %s is cut to %d characters", where, what, limit))
		default:
			tell(fmt.Sprintf("%s: invisible or colour characters are removed from the %s, which can change how an emoji looks", where, what), true)
		}
		return t
	}
	most := func(what string, have, limit int) {
		if have > limit {
			note(fmt.Sprintf("%s: only %d of its %d %s are shown", where, limit, have, what))
		}
	}
	most("views", len(in.Views), 20)
	for _, v := range cut(in.Views, 20) {
		out.Views = append(out.Views, pluginkit.View{ID: text("view id", v.ID, 40), Name: text("view name", v.Name, 40)})
	}
	out.View = text("view", in.View, 40)
	most("blocks", len(in.Blocks), maxBlocks)
	for i, b := range cut(in.Blocks, maxBlocks) {
		where = fmt.Sprintf("block %d (%s)", i+1, Shown(b.Type, 20))
		block := pluginkit.Block{Type: b.Type, Text: text("text", b.Text, 4000), Empty: text("empty text", b.Empty, 200)}
		switch b.Type {
		case "text":
		case "notice":
			block.Level = "info"
			if b.Level == "warn" || b.Level == "error" {
				block.Level = b.Level
			} else if b.Level != "" && b.Level != "info" {
				note(where + ": the level is info, warn or error")
			}
		case "form":
			block.Action, block.Submit, block.Confirm = text("action", b.Action, 40), text("button text", b.Submit, 40), text("confirmation", b.Confirm, 500)
			most("fields", len(b.Fields), maxFields)
			for _, f := range cut(b.Fields, maxFields) {
				field := pluginkit.Field{Name: text("field name", f.Name, 100), Label: text("label", f.Label, 100), Type: f.Type, Help: text("help", f.Help, 500)}
				switch f.Type {
				case "secret":
					field.Set = f.Set
					if f.Value != nil && f.Value != "" {
						note(where + ": a secret field's value is never shown; send only set")
					}
				case "text", "multiline", "number", "switch", "choice":
					if v, ok := scalar(f.Value); ok {
						field.Value = v
					} else if f.Value != nil {
						note(where + ": a field's value is text, a number or true or false, so this one is left out")
					}
				default:
					note(fmt.Sprintf("%s: a field of type %q is left out; use text, multiline, number, switch, choice or secret", where, Shown(f.Type, 20)))
					continue
				}
				most("options", len(f.Options), 500)
				for _, o := range cut(f.Options, 500) {
					field.Options = append(field.Options, pluginkit.Option{Value: text("option value", o.Value, 200), Label: text("option label", o.Label, 100)})
				}
				block.Fields = append(block.Fields, field)
			}
		case "table":
			most("columns", len(b.Columns), 12)
			for _, c := range cut(b.Columns, 12) {
				block.Columns = append(block.Columns, text("column name", c, 100))
			}
			most("rows", len(b.Rows), maxRows)
			for _, r := range cut(b.Rows, maxRows) {
				row := pluginkit.Row{Cells: []string{}}
				most("cells in a row", len(r.Cells), 12)
				for _, c := range cut(r.Cells, 12) {
					row.Cells = append(row.Cells, text("cell", c, 1000))
				}
				most("buttons in a row", len(r.Buttons), 6)
				for _, button := range cut(r.Buttons, 6) {
					values := ButtonValues(button.Values)
					if len(values) != len(button.Values) {
						note(where + ": a button's values are text, numbers or true or false; others are left out")
					}
					row.Buttons = append(row.Buttons, pluginkit.Button{
						Label: text("button text", button.Label, 40), Action: text("action", button.Action, 40), Values: values,
						Confirm: text("confirmation", button.Confirm, 500), Danger: button.Danger,
					})
				}
				block.Rows = append(block.Rows, row)
			}
		case "site":
			// The browser puts it in an address. Whether there is a site, and
			// whether this person may see it, is asked then.
			if b.Server != "" && !serverID.MatchString(b.Server) {
				note(where + ": it is left out, as its server is not a server's id")
				continue
			}
			block.Server = b.Server
		case "list":
			most("items", len(b.Items), maxRows)
			for _, item := range cut(b.Items, maxRows) {
				link := httpsOnly(item.URL)
				if item.URL != "" && link == "" {
					note(where + ": a link is left out; only https links are shown")
				}
				block.Items = append(block.Items, pluginkit.Item{
					Text: text("text", item.Text, 1000), Detail: text("detail", item.Detail, 2000), URL: link,
				})
			}
		default:
			note(fmt.Sprintf("%s: the panel doesn't know this type, so it is left out; use text, notice, form, table, list or site", where))
			continue
		}
		out.Blocks = append(out.Blocks, block)
	}
	return out
}

// hidden reports characters a person can't see, or that reorder what they see,
// which can carry instructions to an agent.
func hidden(r rune) bool {
	if r == '\t' || r == '\n' {
		return false
	}
	return unicode.In(r, unicode.Cc, unicode.Cf, unicode.Zl, unicode.Zp,
		unicode.Variation_Selector, unicode.Other_Default_Ignorable_Code_Point)
}

// Clean removes colour codes and hidden characters.
func Clean(text string) string {
	return strings.Map(func(r rune) rune {
		if hidden(r) {
			return -1
		}
		return r
	}, server.ColourRE.ReplaceAllString(text, ""))
}
