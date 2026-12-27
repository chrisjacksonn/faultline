package site

import (
	"bytes"
	"html"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/chrisjacksonn/faultline/campaign"
	"github.com/chrisjacksonn/faultline/internal/core"
)

// command runs one of the other faultline commands, to compare the page with.
func command(t *testing.T, args ...string) string {
	t.Helper()
	var out, errs bytes.Buffer
	if campaign.Main(t.Context(), campaign.Parts{}, args, &out, &errs) != 0 {
		t.Fatal(errs.String())
	}
	return out.String()
}

// bothSay checks that the page says something that the other command does too.
func bothSay(t *testing.T, said, page, words string) {
	t.Helper()
	if !strings.Contains(said, words) {
		t.Fatalf("the other command doesn't say %q any more:\n%s", words, said)
	}
	if !strings.Contains(html.UnescapeString(page), words) {
		t.Errorf("the page doesn't say %q", words)
	}
}

// Untouched writers may mean that the crash never reached the database. Without
// them such a run looks like a very short downtime, so DESIGN.md reports them next
// to it.
func TestWritersThatNeverNoticedTheCrashAreShown(t *testing.T) {
	t.Run("results", func(t *testing.T) {
		r := made("a-1", "aurora", core.Failover, core.Valid, 0, 0.1)
		r.Judged.Untouched = 3
		dir := saved(t, r)
		_, page := build(t, "--results", dir)
		bothSay(t, command(t, "report", dir), page, "3 writers never noticed the crash")
	})
	t.Run("replay", func(t *testing.T) {
		log := logFile(t, "untouched")
		_, page := build(t, "--log", log)
		bothSay(t, command(t, "check", log), page, "1 writer never noticed the crash")
	})
}

// Two databases can only be compared if the client behaved the same, and the page
// puts them right under each other.
func TestDifferentSettingsAreNotComparedWithoutAWord(t *testing.T) {
	a, m := made("a-1", "aurora", core.Failover, core.Valid, 0, 4), made("m-1", "mysql", core.Failover, core.Valid, 0, 40)
	a.Run.Settings, m.Run.Settings = core.Defaults(), core.Defaults()
	m.Run.Settings.RetryPause *= 100 // its writers wait 10 seconds before they try again
	dir := saved(t, a, m)
	_, page := build(t, "--results", dir)
	bothSay(t, command(t, "report", dir), page, "these runs didn't all use the same settings, so their downtimes can't be compared")
}

// DESIGN.md has the number of missing writes reported so that somebody looks into
// it. The page has to say how many there were, and in which run.
func TestMissingWritesAreCountedAndTheirRunIsNamed(t *testing.T) {
	fine, bad := made("a-1", "aurora", core.Failover, core.Invalid, 0, 0), made("a-2", "aurora", core.Failover, core.Stuck, 0, 0)
	fine.Reason, bad.Reason = "the tool froze", "the database didn't settle in time"
	bad.Missing, bad.Log = 4123, "a-2.jsonl.gz"
	dir := saved(t, fine, bad)
	_, page := build(t, "--results", dir)
	bothSay(t, command(t, "report", dir), page, "a-2: 4123 confirmed writes missing")
}

// The tool was killed during such a run. The crash happened, nobody has judged it
// yet, and the count on the page is one too low until somebody does.
func TestALogWithoutAResultIsNamed(t *testing.T) {
	out := t.TempDir()
	if err := os.Rename(saved(t, made("a-1", "aurora", core.Failover, core.Valid, 0, 4)), filepath.Join(out, "results")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(out, "logs"), 0o755); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(out, "logs", "a-2.jsonl"), "")
	_, page := build(t, "--results", out)
	bothSay(t, command(t, "report", out), page, "a-2: no result")
}

// The guide copies every result into one folder. A run that's in the table is
// counted, wherever its log is.
func TestALogWhoseRunIsInTheTableIsNotCalledUncounted(t *testing.T) {
	const id = "aurora-default-failover-0001-k7q2m"
	out := t.TempDir()
	if err := os.Rename(saved(t, made(id, "aurora", core.Failover, core.Valid, 0, 4)), filepath.Join(out, "results")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(out, "logs"), 0o755); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(out, "logs", id+".jsonl.gz"), "")
	_, page := build(t, "--results", out)
	has(t, page, "0 lost in 1 crash")
	if strings.Contains(page, id+": no result") {
		t.Error("the run is in the table, and below it the page says that it has no result and isn't counted")
	}
}

// A run that was cut off has a log and no result, and DESIGN.md says that no invalid
// run is ever hidden. This lays the folders out as the guide does, and builds the page
// with the guide's own command.
func TestThePageFromTheGuideNamesARunThatWasCutOff(t *testing.T) {
	guide, err := os.ReadFile(filepath.Join("..", "docs", "running-on-aws.md"))
	if err != nil {
		t.Fatal(err)
	}
	site := regexp.MustCompile(`(?m)^bin/faultline site (--results .+) --log `).FindSubmatch(guide)
	if site == nil {
		t.Fatal("the guide doesn't say how to build the page")
	}
	const whole, cutOff = "aurora-default-failover-0001-k7q2m", "aurora-default-failover-0002-p3x9z"
	run := made(whole, "aurora", core.Failover, core.Valid, 0, 4)
	fromAWS, copied := saved(t, run), saved(t, run)
	t.Chdir(t.TempDir())
	batch := filepath.Join("runs-from-aws", "aurora", "bucket", "main")
	for _, dir := range []string{"logs", "results"} {
		if err := os.MkdirAll(filepath.Join(batch, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for from, to := range map[string]string{fromAWS: filepath.Join(batch, "results", "aurora-default-failover"), copied: "results"} {
		if err := os.Rename(from, to); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []string{whole, cutOff} {
		write(t, filepath.Join(batch, "logs", id+".jsonl.gz"), "")
	}
	_, page := build(t, strings.Fields(string(site[1]))...)
	has(t, page, "0 lost in 1 crash")
	if !strings.Contains(page, cutOff) {
		t.Errorf("the page built with %s says nothing about %s, which was cut off", site[1], cutOff)
	}
}
