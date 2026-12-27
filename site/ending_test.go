package site

import (
	"context"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/chrisjacksonn/faultline/internal/core"
	"github.com/chrisjacksonn/faultline/internal/fake"
)

// slowToRead is the pretend database, but reading everything back takes a moment,
// as it does on a real one. The writers have all been stopped by then.
type slowToRead struct{ core.Target }

func (s slowToRead) ReadBack(ctx context.Context, keys []string) (map[string]string, error) {
	time.Sleep(300 * time.Millisecond)
	return s.Target.ReadBack(ctx, keys)
}

// The page opens at the end of the run. All 20 writers had their writes confirmed
// until the tool stopped them, and that isn't the database turning them away.
func TestReplayDoesNotBlameTheDatabaseWhenTheToolStopsWriting(t *testing.T) {
	_, log := crash(t, func(ctx context.Context, cfg core.Config) (core.Target, map[core.CrashType]core.Injector, error) {
		db, crashes, err := fake.New(ctx, cfg)
		return slowToRead{db}, crashes, err
	})
	dir, page := build(t, "--log", log)
	has(t, page, "Valid run: ")
	if got := firstWords(t, dir); !strings.Contains(got, ": 20 of 20 writers are getting writes confirmed") {
		t.Errorf("every writer was fine until the tool stopped it, and the first thing the replay says is:\n%s", got)
	}
}

// A plan can ask for fewer writes a second. A writer that sends one every 0.2 seconds
// is doing just as well, both before the crash and once the database is back.
func TestReplayDoesNotBlameTheDatabaseForALowRate(t *testing.T) {
	plan := filepath.Join(t.TempDir(), "plan.json")
	write(t, plan, `{"batches": [{"target": "fake", "settings": {"rate": 100}}]}`)
	_, log := crash(t, fake.New, "--plan", plan)
	dir, page := build(t, "--log", log)
	has(t, page, "Valid run: ")
	got := inBrowser(t, dir, throughTheRun+`
collect();
return steps.map(function (words) { return words.match(/(\d+) of 20 writers/)[1]; }).join(" ");`)
	fine, run := strings.Fields(got), drawn(t, dir)
	for when, steps := range map[string][]string{"before the crash": fine[:run.Crash/100+1], "after it": fine[run.Crashed/100+1:]} {
		all := slices.Index(steps, "20") // from then on every writer has started
		if all < 0 || slices.ContainsFunc(steps[all:], func(n string) bool { return n != "20" }) {
			t.Errorf("%s every writer was on time, and at each step this many are fine:\n%s", when, strings.Join(steps, " "))
		}
	}
}

// When the tool gives up on a database that stays down, that is the database's doing.
func TestReplayBlamesADatabaseThatStaysDown(t *testing.T) {
	_, log := crashPretend(t, "dead")
	dir, page := build(t, "--log", log)
	has(t, page, "Stuck: ")
	got := firstWords(t, dir)
	if !regexp.MustCompile(`^At [34]\d\.\d s, .*: 0 of 20 writers are getting writes confirmed`).MatchString(got) {
		t.Errorf("no write was confirmed for half a minute, and the first thing the replay says is:\n%s", got)
	}
	if strings.Contains(got, "lost") {
		t.Errorf("nobody knows if this run lost anything, and the replay says:\n%s", got)
	}
}

// firstWords is what the replay says before anybody touches it.
func firstWords(t *testing.T, dir string) string {
	t.Helper()
	return inBrowser(t, dir, `
if (document.getElementById("player").hidden) throw "the replay didn't start";
return document.getElementById("now").textContent;`)
}
