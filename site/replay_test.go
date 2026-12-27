package site

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/chrisjacksonn/faultline/internal/core"
	"github.com/chrisjacksonn/faultline/internal/golden"
)

// logFile saves one of the golden logs.
func logFile(t *testing.T, name string) string {
	t.Helper()
	for _, c := range golden.Cases() {
		if c.Name == name {
			path := filepath.Join(t.TempDir(), name+".jsonl")
			write(t, path, string(c.Log))
			return path
		}
	}
	t.Fatalf("there's no golden log called %s", name)
	return ""
}

// drawn reads data.js back from a built page.
func drawn(t *testing.T, dir string) timeline {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, "data.js"))
	if err != nil {
		t.Fatal(err)
	}
	text := strings.TrimSuffix(strings.TrimPrefix(string(b), "window.replay = "), ";\n")
	var got timeline
	if err := json.Unmarshal([]byte(text), &got); err != nil {
		t.Fatal(err)
	}
	return got
}

func TestReplaySaysWhichRunAndHowItWasJudged(t *testing.T) {
	dir, html := build(t, "--log", logFile(t, "clean"))
	has(t, html,
		"fake-default-failover-0001: a failover of fake default, handmade, none.",
		"Valid run: 12 writes confirmed, 3 unknown, 0 lost, checked on 6 keys. The middle writer was down for 5.5 s and the worst for 7.5 s. Outages added up: 5.5 s.",
		"pretend database in memory", "judged it by the rules in DESIGN.md",
		"Proof of the crash: the pretend database went down and came back.",
		`<script src="data.js"></script>`, `<td class="num">7.5 s</td>`,
		"No results yet.",
	)
	if _, err := os.Stat(filepath.Join(dir, "replay.js")); err != nil {
		t.Error(err)
	}
}

func TestReplayOfARunThatCannotBeJudged(t *testing.T) {
	for name, want := range map[string]string{
		"stuck":    "Stuck: the database didn&#39;t settle in time.",
		"no-proof": "Invalid run: nothing proves that the crash happened.",
		"cut-off":  "Invalid run: the log is cut off or damaged",
	} {
		_, html := build(t, "--log", logFile(t, name))
		has(t, html, want, "not judged")
		if strings.Contains(html, "0 lost") {
			t.Errorf("%s: says nothing was lost, but nobody knows", name)
		}
	}
}

func TestSomethingThatIsNotALog(t *testing.T) {
	path := filepath.Join(t.TempDir(), "log")
	write(t, path, "not a log\n")
	for _, p := range []string{path, path + "-missing"} {
		if err := Command(context.Background(), []string{"--log", p, "--out", t.TempDir()}, io.Discard); err == nil {
			t.Errorf("%s: no error", p)
		}
	}
}

func TestNoLogNoReplay(t *testing.T) {
	dir, html := build(t)
	if strings.Contains(html, "<script") || strings.Contains(html, "Replay") {
		t.Error("there's a replay with no log")
	}
	if _, err := os.Stat(filepath.Join(dir, "data.js")); err == nil {
		t.Error("data.js was written")
	}
}

func TestReplayShowsMissingWritesInARunThatCannotBeJudged(t *testing.T) {
	got := verdict(core.Result{Outcome: core.Invalid, Reason: "x", Missing: 4})
	has(t, got, "Confirmed writes missing when it was read back: 4. A person has to look at the log.")
}

// Logs are only files, and one can be damaged in any way. The checker calls this
// one invalid. An error is fine too, but the command shouldn't break.
func TestAWriterNumberThatCannotBeTrue(t *testing.T) {
	defer func() {
		if r := recover(); r != nil {
			t.Errorf("the command broke: %v", r)
		}
	}()
	path := filepath.Join(t.TempDir(), "odd.jsonl")
	write(t, path, fmt.Sprintf(`{"t":0,"e":"start","run":{"id":"x","settings":{"writers":%[1]d,"reread":1}}}
{"t":1,"e":"send","w":%[1]d,"k":1,"n":1}
{"t":2,"e":"end","s":"done"}
`, 1<<62))
	_ = Command(context.Background(), []string{"--log", path, "--out", t.TempDir()}, io.Discard)
}

// Of the four crash types, this is the one that begins with a vowel.
func TestAnInstanceCrashReadsLikeEnglish(t *testing.T) {
	log, err := os.ReadFile(logFile(t, "clean"))
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "instance.jsonl")
	write(t, path, strings.Replace(string(log), `"crash":"failover"`, `"crash":"instance-crash"`, 1))
	_, html := build(t, "--log", path)
	has(t, html, "of fake default, handmade, none.")
	if strings.Contains(html, "a instance") {
		t.Error(`the replay begins with "a instance-crash of"`)
	}
}
