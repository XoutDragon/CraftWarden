package backup

// Following what Minecraft says about saving while a running server is copied.

import (
	"regexp"
	"slices"
	"sync"

	"craftwarden/internal/platform"
)

// The start of a line from the server itself, then what it says. Chat begins
// with the player's name, so it can't pass for any of the messages below. 26.4
// puts "System chat:" first.
var serverSaysRE = regexp.MustCompile(platform.LineStart + `(?:CONSOLE: )?(?:System chat: )?(.*)$`)

// What operators in the game, and remote consoles, do is reported in brackets.
var byOtherRE = regexp.MustCompile(`^\[[^\]<>]{1,40}: (.*)\]$`)

// The wordings old and new versions use.
var (
	savingOffSays = []string{"Automatic saving is now disabled", "Saving is already turned off",
		"Turned off world auto-saving", "Disabled level saving.."}
	savedSays    = []string{"Saved the game", "Saved the world", "Save complete."}
	savingOnSays = []string{"Automatic saving is now enabled", "Turned on world auto-saving", "Enabled level saving.."}
	wasOnSays    = []string{"Saving is already turned on"}
	saveRunsSays = []string{"Saving the game (this may take a moment!)", "Saving...", "Forcing save.."}
)

// The stages of a copy of a running server.
const (
	watchIdle  = iota // nothing is sent yet
	awaitOff          // save-off is sent
	awaitSaved        // save-all flush is sent
	copying           // the world must stay as it is
	awaitOn           // save-on is sent
	watchDone
)

// saveWatch follows the console of a server while it is copied.
type saveWatch struct {
	mu        sync.Mutex // taken while the server is held, never the other way round
	stage     int
	next      chan struct{} // closed when the awaited reply arrives
	disturbed bool          // the world may have been written during the copy

	bedrock  bool             // Bedrock words this differently
	listNext bool             // its list of files is the next line
	files    map[string]int64 // the list
}

// expect moves the watch on to a stage and returns what closes at its reply.
func (w *saveWatch) expect(stage int) <-chan struct{} {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.stage, w.next = stage, make(chan struct{})
	return w.next
}

func (w *saveWatch) wasDisturbed() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.disturbed
}

func (w *saveWatch) line(text string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.bedrock {
		w.bedrockLine(text)
		return
	}
	m := serverSaysRE.FindStringSubmatch(text)
	if m == nil {
		return
	}
	says, own := m[1], true
	if b := byOtherRE.FindStringSubmatch(says); b != nil {
		says, own = b[1], false
	}
	reply := func() {
		close(w.next)
		w.stage++
	}
	switch {
	// Only replies to the panel's own commands move things on. A "Saved the
	// game" from an earlier save-all comes before the reply to save-off.
	case own && w.stage == awaitOff && slices.Contains(savingOffSays, says):
		reply()
	case own && w.stage == awaitSaved && slices.Contains(savedSays, says):
		reply()
	case own && w.stage == awaitOn && slices.Contains(savingOnSays, says):
		reply()
	case own && w.stage == awaitOn && slices.Contains(wasOnSays, says):
		// Someone turned saving on while we copied.
		w.disturbed = true
		reply()
	case w.stage == watchIdle || w.stage == awaitOff || w.stage == watchDone:
	case slices.Contains(savingOnSays, says):
		w.disturbed = true
	case w.stage != awaitSaved && (slices.Contains(saveRunsSays, says) || slices.Contains(savedSays, says)):
		w.disturbed = true
	}
}
