package auth

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	// maxAuditFile is how large audit.log gets before it becomes audit.log.1,
	// and that one .2, and so on. So at most about auditFiles times this is kept.
	maxAuditFile = 5 << 20
	auditFiles   = 5
	// maxDetail is bytes of one entry's detail: more than the longest command a
	// server takes, so that no part of one is left out.
	maxDetail = 9000
)

// AuditEntry is one line of audit.log: who did what.
type AuditEntry struct {
	Time    time.Time `json:"time"`
	User    string    `json:"user"`
	Kind    string    `json:"kind"`
	Address string    `json:"address,omitempty"`
	Action  string    `json:"action"`
	Server  string    `json:"server,omitempty"`
	Detail  string    `json:"detail,omitempty"` // never a password
}

type AuditLog struct{ Path string }

// auditMu is shared, as more than one AuditLog can name the same file.
var auditMu sync.Mutex

func NewAuditLog(panelDir string) *AuditLog {
	return &AuditLog{Path: filepath.Join(panelDir, "audit.log")}
}

var (
	// password=x, api_key: x and the like.
	secretValue = regexp.MustCompile(`(?i)((?:password|passwd|secret|token|api[-_.]?key)[\w.-]*"?\s*[=:]\s*)("[^"]*"|[^\s,;]+)`)
	// In a command only what is written against the = or : is hidden. Anything
	// further could be another command's words, hidden on purpose.
	secretWord = regexp.MustCompile(`(?i)((?:password|passwd|secret|token|api[-_.]?key)[\w.-]*"?[=:])[^\s,;]+`)
	// The commands of sign-in plugins carry a password after their name. Only
	// where the command begins: alone, in a schedule or from an extension.
	signInCommand = regexp.MustCompile(`(?is)^((?:[\w-]+: command |by [^:]*: )?\s*/?(?:authme:)?(?:login|register|changepassword|changepass|unregister|authme\s+\S+))(\s+)\S.*`)
)

// withoutSecrets hides what looks like a password, and keeps a detail short.
func withoutSecrets(action, detail string) string {
	if strings.Contains(action, "command") || strings.Contains(action, "schedule") {
		detail = signInCommand.ReplaceAllString(detail, "${1}${2}***")
		detail = secretWord.ReplaceAllString(detail, "${1}***")
	} else {
		detail = secretValue.ReplaceAllString(detail, "${1}***")
	}
	if len(detail) > maxDetail {
		cut := maxDetail
		for !utf8.RuneStart(detail[cut]) {
			cut--
		}
		detail = detail[:cut] + "…"
	}
	return detail
}

// Write adds an entry, and answers with how many bytes it took.
func (l *AuditLog) Write(e AuditEntry) int {
	e.Time = time.Now().UTC()
	e.Detail = withoutSecrets(e.Action, e.Detail)
	// An encoder escapes newlines, so one entry is one line, and ends it. Without
	// HTML's escapes, which would make a "<" six bytes.
	var line bytes.Buffer
	enc := json.NewEncoder(&line)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(e); err != nil {
		log.Print(err)
		return 0
	}
	auditMu.Lock()
	defer auditMu.Unlock()
	if info, err := os.Stat(l.Path); err == nil && info.Size() >= maxAuditFile {
		l.rotateLocked()
	}
	f, err := os.OpenFile(l.Path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		log.Print(err)
		return 0
	}
	defer f.Close()
	n, err := f.Write(line.Bytes())
	if err != nil {
		log.Print(err)
	}
	return n
}

// file is audit.log for 0, and the older ones after it.
func (l *AuditLog) file(n int) string {
	if n == 0 {
		return l.Path
	}
	return l.Path + "." + strconv.Itoa(n)
}

func (l *AuditLog) rotateLocked() {
	for n := auditFiles - 1; n > 0; n-- {
		if err := os.Rename(l.file(n-1), l.file(n)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			log.Print(err)
		}
	}
}

// AuditQuery picks entries. An empty field matches every one.
type AuditQuery struct {
	User   string
	Server string
	Text   string    // in the action or the detail
	Before time.Time // only older ones
	Limit  int
}

// mentions reports text, in small letters, in the action or the detail.
func (e AuditEntry) mentions(text string) bool {
	return text == "" || strings.Contains(strings.ToLower(e.Action+" "+e.Detail), text)
}

// tail is the end of a file, as much as one log file holds: a log from before
// they had a limit can be far larger.
func tail(path string) ([]byte, error) {
	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if info.Size() > maxAuditFile+1<<16 {
		if _, err := f.Seek(-(maxAuditFile + 1<<16), io.SeekEnd); err != nil {
			return nil, err
		}
	}
	return io.ReadAll(f)
}

// Read is the entries that match, newest first, and whether there are older.
func (l *AuditLog) Read(q AuditQuery) ([]AuditEntry, bool, error) {
	auditMu.Lock()
	defer auditMu.Unlock()
	text := strings.ToLower(q.Text)
	out := []AuditEntry{}
	// Newest file first, reading no more of them than the page needs.
	for n := range auditFiles {
		file, err := tail(l.file(n))
		if err != nil {
			return nil, false, err
		}
		lines := bytes.Split(file, []byte("\n"))
		for _, line := range slices.Backward(lines) {
			var e AuditEntry
			// A line cut in two, by the tail or by a full disk, is left out.
			if json.Unmarshal(line, &e) != nil || e.Action == "" {
				continue
			}
			if q.User != "" && !strings.EqualFold(e.User, q.User) || q.Server != "" && e.Server != q.Server ||
				!q.Before.IsZero() && !e.Time.Before(q.Before) || !e.mentions(text) {
				continue
			}
			// Also what was written before secrets were hidden. Only then, as
			// that is slow, and again, so that no search finds a hidden one.
			e.Detail = withoutSecrets(e.Action, e.Detail)
			if !e.mentions(text) {
				continue
			}
			if len(out) == q.Limit {
				return out, true, nil
			}
			out = append(out, e)
		}
	}
	return out, false, nil
}
