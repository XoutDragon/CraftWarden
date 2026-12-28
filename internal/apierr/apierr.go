// Package apierr is a problem the user can act on, with its HTTP status. The
// API answers with that status and message; any other error is logged and
// answered without its details.
package apierr

import (
	"strings"
	"unicode"
)

// Error is such a problem.
type Error struct {
	Status  int
	Message string
}

func (e Error) Error() string { return e.Message }

// New is a problem with any status.
func New(status int, message string) error { return Error{status, message} }

// Conflict is a request that what is there now doesn't allow (409).
func Conflict(message string) error { return Error{409, message} }

// Invalid is a request that is wrong in itself (400).
func Invalid(message string) error { return Error{400, message} }

// Shorten cuts text from elsewhere to n characters, on one line, for a message.
func Shorten(s string, n int) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)
	if r := []rune(s); len(r) > n {
		return string(r[:n])
	}
	return s
}
