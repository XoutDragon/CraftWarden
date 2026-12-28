package pluginkit

import "time"

// Event is something that happened on a server. Which fields are set depends
// on Type; PLUGINS.md lists them.
type Event struct {
	Type    string    `json:"type"`
	Server  string    `json:"server"`
	Network string    `json:"network"`        // the server's
	From    string    `json:"from,omitempty"` // the world a player moved from
	Time    time.Time `json:"time"`
	Player  string    `json:"player,omitempty"`
	Message string    `json:"message,omitempty"`
	Title   string    `json:"title,omitempty"`   // of an advancement
	Line    string    `json:"line,omitempty"`    // of the console
	Version string    `json:"version,omitempty"` // after a backup or update
	OK      *bool     `json:"ok,omitempty"`      // whether a backup or update worked
}

// Page is what a plugin's tab shows. The panel draws it with its own
// components; all of it is shown as plain text.
type Page struct {
	Views  []View  `json:"views,omitempty"`
	View   string  `json:"view,omitempty"` // which of them this is; the first if left out
	Blocks []Block `json:"blocks"`
}

// View is one of a page's views, such as Settings or Events.
type View struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// Block is one part of a page. Type is text, notice, form, table, list or site.
type Block struct {
	Type  string `json:"type"`
	Text  string `json:"text,omitempty"`  // text, notice; a heading for the others
	Level string `json:"level,omitempty"` // notice: info, warn or error

	// form
	Action  string  `json:"action,omitempty"`
	Fields  []Field `json:"fields,omitempty"`
	Submit  string  `json:"submit,omitempty"`
	Confirm string  `json:"confirm,omitempty"`

	// table
	Columns []string `json:"columns,omitempty"`
	Rows    []Row    `json:"rows,omitempty"`

	// list
	Items []Item `json:"items,omitempty"`

	// site: the server whose published files are shown
	Server string `json:"server,omitempty"`

	Empty string `json:"empty,omitempty"` // table, list: shown when there is nothing
}

// Field is one input of a form. Type is text, multiline, number, switch,
// choice or secret.
type Field struct {
	Name    string   `json:"name"`
	Label   string   `json:"label"`
	Type    string   `json:"type"`
	Help    string   `json:"help,omitempty"`
	Value   any      `json:"value,omitempty"` // never of a secret
	Set     bool     `json:"set,omitempty"`   // secret: whether one is saved
	Options []Option `json:"options,omitempty"`
}

// Option is one answer of a choice.
type Option struct {
	Value string `json:"value"`
	Label string `json:"label"`
}

// Row is one row of a table.
type Row struct {
	Cells   []string `json:"cells"`
	Buttons []Button `json:"buttons,omitempty"`
}

// Button runs an action from a table row.
type Button struct {
	Label   string         `json:"label"`
	Action  string         `json:"action"`
	Values  map[string]any `json:"values,omitempty"`
	Confirm string         `json:"confirm,omitempty"`
	Danger  bool           `json:"danger,omitempty"`
}

// Item is one entry of a list. A URL has to be https.
type Item struct {
	Text   string `json:"text"`
	Detail string `json:"detail,omitempty"`
	URL    string `json:"url,omitempty"`
}

// Action is a form or button a person used. The panel has already checked that
// they may.
type Action struct {
	Network string         `json:"network"`
	Server  string         `json:"server"` // the one whose tab it was
	View    string         `json:"view"`   // the view it was on
	Action  string         `json:"action"`
	Values  map[string]any `json:"values"`
	User    string         `json:"user"`
}

// PageRequest asks for a page.
type PageRequest struct {
	Network string   `json:"network"`
	Server  string   `json:"server"` // the one whose tab was opened
	View    string   `json:"view"`
	Can     []string `json:"can"` // the account permissions the person has on every world of the network
}

// ActionResult answers an Action. Without a Page the panel asks for the page
// again.
type ActionResult struct {
	Page   *Page       `json:"page,omitempty"`
	Notice string      `json:"notice,omitempty"`
	Error  *FieldError `json:"error,omitempty"`
}

// FieldError is shown beside a field, or above the page without one.
type FieldError struct {
	Field   string `json:"field,omitempty"`
	Message string `json:"message"`
}
