package backup

// Copying a running Bedrock server: "save hold" stops the world's files from
// changing under the copy, "save query" says when they are ready and how much
// of each to copy, and "save resume" lets go.

import (
	"errors"
	"fmt"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var bedrockSaysRE = regexp.MustCompile(`^(?:NO LOG FILE! - )?\[\d{4}-\d\d-\d\d \d\d:\d\d:\d\d:\d{3} (?:INFO|ERROR)\] (.*)$`)

// One entry of the list after "save query": a file, under worlds/, and how many
// bytes of it belong to the copy.
var bedrockFileRE = regexp.MustCompile(`(.+?):(\d+)(?:, |$)`)

// bedrockList reads that list, or returns nil if the line is not one.
func bedrockList(line string) map[string]int64 {
	found := bedrockFileRE.FindAllStringSubmatch(line, -1)
	out, read := map[string]int64{}, 0
	for _, m := range found {
		n, err := strconv.ParseInt(m[2], 10, 64)
		name := m[1]
		if err != nil || !filepath.IsLocal(name) || path.Clean(name) != name || !strings.Contains(name, "/") {
			return nil
		}
		read += len(m[0])
		out["worlds/"+name] = n
	}
	if read != len(line) || len(out) == 0 {
		return nil
	}
	return out
}

func (w *saveWatch) bedrockLine(text string) {
	reply := func() {
		close(w.next)
		w.stage++
	}
	m := bedrockSaysRE.FindStringSubmatch(text)
	if m == nil {
		// The list has no time in front of it.
		if w.stage == awaitSaved && w.listNext {
			if files := bedrockList(text); files != nil {
				w.files, w.listNext = files, false
				reply()
			}
		}
		return
	}
	switch says := m[1]; {
	// A hold that is still on from before serves as well.
	case w.stage == awaitOff && (says == "Saving..." || says == "The command is already running"):
		reply()
	case w.stage == awaitSaved && says == "Data saved. Files are now ready to be copied.":
		w.listNext = true
	case w.stage == awaitOn && (says == "Changes to the world are resumed." || says == "Changes to the level are resumed."):
		reply()
	case w.stage == awaitOn && says == "A previous save has not been completed.":
		// There was no hold to end: someone ended it while we copied.
		w.disturbed = true
		reply()
	}
}

// holdBedrock holds the world's files still and returns how much of each to
// copy.
func (s *Server) holdBedrock(w *saveWatch, run int64, exited <-chan struct{},
	await func(stage int, command, step string) error) (map[string]int64, error) {
	if err := await(awaitOff, "save hold", "Pausing saving"); err != nil {
		return nil, err
	}
	// The answer to "save query" is only "not yet" until the files are ready,
	// so it is asked again and again.
	ready := w.expect(awaitSaved)
	deadline := time.After(s.all.saveTimeout)
	for {
		if !s.Send(run, "save query") {
			return nil, errors.New("the server is not reading commands")
		}
		select {
		case <-ready:
			w.mu.Lock()
			defer w.mu.Unlock()
			return w.files, nil
		case <-exited:
			return nil, errors.New("the server stopped during the backup; make it again")
		case <-deadline:
			return nil, fmt.Errorf("Minecraft did not have the world ready within %s", s.all.saveTimeout)
		case <-time.After(s.all.queryEvery):
		}
	}
}

// onlyListed cuts a scan down to what "save query" listed. Inside each world's
// db folder nothing else is copied; other files are copied whole.
func onlyListed(entries []fileEntry, listed map[string]int64) (out []fileEntry, total int64, err error) {
	databases := map[string]bool{}
	for name := range listed {
		parts := strings.Split(name, "/")
		if len(parts) > 3 && parts[2] == "db" {
			databases[strings.Join(parts[:3], "/")+"/"] = true
		}
	}
	found := 0
	for _, e := range entries {
		n, ok := listed[e.Name]
		switch {
		case ok && !e.Dir:
			if e.size < n {
				return nil, 0, fmt.Errorf("%s is shorter than Minecraft said", e.Name)
			}
			e.size, e.listed = n, true
			found++
		case !e.Dir:
			inDB := false
			for db := range databases {
				inDB = inDB || strings.HasPrefix(e.Name, db)
			}
			if inDB {
				continue
			}
		}
		total += e.size
		out = append(out, e)
	}
	if found != len(listed) {
		return nil, 0, errors.New("a file Minecraft listed for the backup is missing")
	}
	return out, total, nil
}
