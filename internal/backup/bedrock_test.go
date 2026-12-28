package backup

import (
	"errors"
	"io"
	"maps"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"craftwarden/internal/server"
)

func TestBedrockBackupWhileRunning(t *testing.T) {
	m, _ := bedrockPanel(t)
	s := newBedrock(t, m.Manager)
	world(t, s)
	running(t, s)
	b := backUp(t, s, ReasonManual)
	text := console(s)
	hold, query, resume := strings.Index(text, "> save hold"), strings.Index(text, "> save query"), strings.Index(text, "> save resume")
	if hold < 0 || query < hold || resume < query || strings.Count(text, "> save query") < 2 ||
		!strings.Contains(text, "are resumed") || s.View().State != server.StateRunning {
		t.Fatalf("wrong order:\n%s", text)
	}
	must(t, s.Stop(false))
	waitState(t, s, server.StateStopped)
	restore(t, s, b.ID)
	got := tree(t, filepath.Join(s.FilesDir(), "worlds", "Bedrock level"))
	want := map[string]string{"db/": "", "db/000001.ldb": "12345", "db/CURRENT": "abcd", "level.dat": "xyz",
		"world_behavior_packs.json": "[]"}
	if !maps.Equal(got, want) {
		t.Fatalf("restored %v, want %v (%s)", got, want, s.View().Message)
	}
}

func TestBedrockBackupThatFails(t *testing.T) {
	for name, c := range map[string]struct{ save, list, broke, want string }{
		"copy fails":         {broke: "yes", want: "the disk broke"},
		"never ready":        {save: "never", want: "did not have the world ready"},
		"hold ended early":   {save: "resumed", want: "the world was saved, or saving was turned on"},
		"listed file gone":   {list: "Bedrock level/db/000009.ldb:5", want: "is missing"},
		"listed file short":  {list: "Bedrock level/level.dat:500", want: "shorter than Minecraft said"},
		"list leads outside": {list: "../../x:5", want: "did not have the world ready"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("FAKE_SAVE", c.save)
			t.Setenv("FAKE_LIST", c.list)
			m, _ := bedrockPanel(t)
			m.backups.saveTimeout = 300 * time.Millisecond
			s := newBedrock(t, m.Manager)
			world(t, s)
			running(t, s)
			if c.broke != "" {
				m.backups.CopyFile = func(io.Writer, io.Reader) (int64, error) { return 0, errors.New("the disk broke") }
			}
			failedBackup(t, s, c.want)
			// Whatever happened, saving is let go of.
			waitFor(t, "save resume", func() bool { return strings.Contains(console(s), "> save resume") })
			if c.save != "resumed" {
				waitFor(t, "resumed", func() bool { return strings.Contains(console(s), "are resumed") })
			}
		})
	}
}

func TestBedrockSaveCommandsDuringABackup(t *testing.T) {
	m, _ := bedrockPanel(t)
	s := newBedrock(t, m.Manager)
	world(t, s)
	running(t, s)
	copying, release := make(chan struct{}), make(chan struct{})
	var once atomic.Bool
	m.backups.CopyFile = func(w io.Writer, r io.Reader) (int64, error) {
		if once.CompareAndSwap(false, true) {
			close(copying)
			<-release
		}
		return io.Copy(w, r)
	}
	must(t, backupsOf(s).StartBackup(ReasonManual))
	<-copying
	if s.Command("save resume") == nil || s.Command("/save hold") == nil {
		t.Fatal("saving was changed during a backup")
	}
	must(t, s.Command("say save"))
	close(release)
	jobDone(t, s)
}
