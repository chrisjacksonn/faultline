package checker

import (
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/chrisjacksonn/faultline/internal/core"
	"github.com/chrisjacksonn/faultline/internal/golden"
)

// TestReasonsInPlainWords reads why each golden log is invalid. The README says that
// a person has to understand it, and it goes in the published results, so it can't be
// an error that only makes sense to somebody who writes Go. Each time a program
// starts, Go even picks some of those words by chance, so checking broken-line again
// can give another reason.
//
// It also has to be true. In no-id and no-reread the run is there, and only that one
// field of it is missing.
func TestReasonsInPlainWords(t *testing.T) {
	missing := map[string]string{"no-id": "id", "no-reread": "reread"}
	for _, c := range golden.Cases() {
		res, _ := Check(bytes.NewReader(c.Log))
		for _, word := range []string{"json", "unmarshal", "Go "} {
			if strings.Contains(res.Reason, word) {
				t.Errorf("%s: %q isn't in plain words", c.Name, res.Reason)
				break
			}
		}
		if field := missing[c.Name]; !strings.Contains(res.Reason, field) {
			t.Errorf("%s: %q doesn't say that the run has no %s", c.Name, res.Reason, field)
		}
	}
}

// TestReasonForABadLine pins the words for each way a line can be unreadable, so that
// Go's own words can't come back unnoticed.
func TestReasonForABadLine(t *testing.T) {
	const start = `{"t":0,"e":"start","run":{"id":"x","settings":{"writers":1,"reread":1}}}` + "\n"
	for _, c := range []struct{ log, want string }{
		{start + "{\n", "line 2: it isn't a JSON object in UTF-8 that has each name once"},
		{start + `{"e":"beat"}` + "\n", "line 2: t is missing"},
		{start + `{"t":-1,"e":"beat"}` + "\n", "line 2: t is below 0"},
		{start + `{"t":"1","e":"beat"}` + "\n", "line 2: t has a value it can't have"},
		{`{"t":1,"e":"start","run":{"id":"x","settings":{"writers":1,"reread":1}}}` + "\n", "line 1: a run starts at t 0"},
		{`{"t":0,"e":"start"}` + "\n", "line 1: run is missing, or isn't an object"},
		{`{"t":0,"e":"start","run":{"id":"x"}}` + "\n", "line 1: the run has no settings"},
		{`{"t":0,"e":"start","run":{"settings":{"writers":1,"reread":1}}}` + "\n", "line 1: in the run, id is missing"},
		{`{"t":0,"e":"start","run":{"id":"x","settings":{"writers":1.5,"reread":1}}}` + "\n", "line 1: in the run, writers has a value it can't have"},
		{start + `{"t":1,"e":"beat"}`, "line 2 has no end"},
		{"\x1f\x8b", "its compression is broken"},
	} {
		res, _ := Check(strings.NewReader(c.log))
		if want := "the log is cut off or damaged: " + c.want; res.Reason != want {
			t.Errorf("%q: got %q, want %q", c.log, res.Reason, want)
		}
	}
}

// TestReasonWhenEveryLineIsWhole has files where something other than a line is
// wrong. Saying that a line has no end would send a person looking for a line that
// isn't there.
func TestReasonWhenEveryLineIsWhole(t *testing.T) {
	log := golden.Cases()[0].Log
	var zipped bytes.Buffer
	zw := gzip.NewWriter(&zipped)
	if _, err := zw.Write(log); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	wrongSum := bytes.Clone(zipped.Bytes())
	wrongSum[len(wrongSum)-8] ^= 1
	folder, err := os.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer folder.Close()

	// Every line came out of these two, so the reason says how far it got.
	broken := fmt.Sprintf("the log is cut off or damaged: its compression is broken after line %d", bytes.Count(log, []byte("\n")))
	const unread = "the file couldn't be read to its end"
	for name, c := range map[string]struct {
		file io.Reader
		want string
	}{
		"a wrong checksum in a gzip file": {bytes.NewReader(wrongSum), broken},
		"an empty line after a gzip file": {io.MultiReader(&zipped, strings.NewReader("\n")), broken},
		"a disk that fails":               {io.MultiReader(bytes.NewReader(log), iotest.ErrReader(errors.New("input/output error"))), unread},
		"a folder instead of a log":       {folder, unread},
	} {
		if res, _ := Check(c.file); res.Outcome != core.Invalid || res.Reason != c.want {
			t.Errorf("%s: got %s, %q, want %q", name, res.Outcome, res.Reason, c.want)
		}
	}
}

// TestReasonNamesTheRightRule checks that a run that can't be judged says why. Tests
// that only look at the outcome can't tell when two reasons trade places, and then the
// published results blame the wrong thing. There's a log here for every reason that
// comes from the rules in DESIGN.md. The ones for unreadable files are above.
func TestReasonNamesTheRightRule(t *testing.T) {
	logs := map[string][]byte{}
	for _, c := range golden.Cases() {
		logs[c.Name] = c.Log
	}
	change := func(name, from, old, new string) {
		if n := bytes.Count(logs[from], []byte(old)); n != 1 {
			t.Fatalf("%s has %q %d times", from, old, n)
		}
		logs[name] = bytes.Replace(logs[from], []byte(old), []byte(new), 1)
	}
	// With two reasons, the one that explains the other counts. A tool that froze often
	// gives up afterwards, and one that gave up while warming up never sent a crash.
	change("frozen, then gave up", "frozen", `"s":"done"`, `"s":"failed","err":"too many connections"`)
	change("gave up warming up", "no-crash", `"s":"done"`, `"s":"failed","err":"a write failed before the crash"`)
	change("stuck, with an err", "stuck", `"s":"stuck"`, `"s":"stuck","err":"no server took a write"`)
	change("clock-back at a send", "clean", `{"t":14500000000,"e":"send","w":1,`, `{"t":14000000000,"e":"send","w":1,`)

	for name, want := range map[string]string{
		// Reason 1.
		"no-newline":  "line 127 has no end",
		"broken-line": "line 15: it isn't a JSON object",
		"no-e":        "line 34: e is missing",
		"no-start":    "doesn't begin with a start line",
		"no-end":      "doesn't stop at an end line",
		"other-end":   `the end line says "stopped"`,
		// Reason 2.
		"extra-writer":         "there's a writer 4, but the run has 3 writers",
		"no-result-between":    "writer 1 sent write 7 before write 6 had a result",
		"gap-in-n":             "writer 1 went from write 5 to write 7",
		"skipped-key":          "writer 2 went from key 2 to key 4",
		"clock-back":           "writer 1's clock went backwards at write 5",
		"clock-back at a send": "writer 1's clock went backwards at write 5",
		"reused-key":           "writer 1 wrote to key 2 again after an unknown write",
		"ok-unsent":            "write 6 of writer 1 has a result, but it wasn't sent",
		"no-result":            "write 6 of writer 1 has no result",
		"read-unsent":          "key 7 of writer 1 was read back, but nobody wrote it",
		"read-0":               "key 1 of writer 1 has a read number 0",
		"skipped-read":         "there's a read 3 but no read 2",
		"late-result":          "something was written after reading back had begun",
		"read-twice":           "read 1 has key 1 of writer 1 twice",
		"never-sent":           "key 1 of writer 2 holds write 9, but the log never sent that",
		"two-starts":           "two start lines",
		"two-ends":             "two end lines",
		"late-line":            "a beat line at 1m21.000000001s",
		"two-crashes":          "two crash lines",
		"two-proofs":           "two crashed lines",
		"proof-first":          "proven before the crash command was sent",
		// Reasons 3 to 6.
		"frozen":               "2s without a beat",
		"frozen, then gave up": "2s without a beat",
		"gave-up":              "the tool gave up: reading back: too many connections",
		"gave up warming up":   "the tool gave up: a write failed before the crash",
		"no-crash":             "no crash command was sent",
		"early-unknown":        "a write was unknown before the crash command was sent",
		"no-proof":             "nothing proves that the crash happened",
		// Reason 7.
		"one-read":        "read back twice, but there were 1",
		"half-read":       "key 1 of writer 1 is in 1 of the 2 reads",
		"reread-too-soon": "read 2 began 59s after the one before it ended, not 1m0s",
		// Reason 8.
		"never-started": "3 writers wrote something, but the run has 4",
		"late-starter":  "writer 3 has no confirmed write before the crash command",
		"early-quitter": "writer 2 has no confirmed write after the crash command",
		"one-last-ok":   "the last write of writer 2 is unknown",
		// Stuck.
		"stuck":              "didn't settle in time",
		"stuck, with an err": "no server took a write",
	} {
		if logs[name] == nil {
			t.Fatalf("there's no log called %s", name)
		}
		if res, _ := Check(bytes.NewReader(logs[name])); !strings.Contains(res.Reason, want) {
			t.Errorf("%s: got %q, want %q", name, res.Reason, want)
		}
	}
}

// Each of these logs has two things wrong, and the reason is for the one that
// comes first in DESIGN.md's list, even where the other is higher up in the file.
func TestReasonFollowsTheList(t *testing.T) {
	clean := string(golden.Cases()[0].Log)
	const (
		beat    = `{"t":12000000000,"e":"beat"}` + "\n"
		oneRead = `{"t":20000000000,"e":"read","w":1,"k":1,"p":1,`
		again   = `{"t":20000000000,"e":"read","w":1,"k":1,"p":1}` + "\n"
	)
	for name, c := range map[string]struct{ log, want string }{
		"the tool froze, then a key was read twice": {
			strings.NewReplacer(beat, "", oneRead, again+oneRead).Replace(clean),
			"read 1 has key 1 of writer 1 twice"},
		"the tool froze, and then gave up": {
			strings.NewReplacer(beat, "", `"s":"done"`, `"s":"failed"`).Replace(clean),
			"without a beat"},
	} {
		if res, _ := Check(strings.NewReader(c.log)); !strings.Contains(res.Reason, c.want) {
			t.Errorf("%s: got %q, want %q", name, res.Reason, c.want)
		}
	}
}

// A reason that isn't true sends a person looking in the wrong place. The first
// two logs have an end line, and in the third the write was sent, to another key.
func TestReasonIsTrue(t *testing.T) {
	want := map[string]string{
		"after-end":      "there's a line after the end line",
		"note-after-end": "there's a line after the end line",
		"ok-other-key":   "write 6 of writer 1 was sent to key 3, but its result is for key 2",
	}
	seen := 0
	for _, c := range golden.Cases() {
		if want[c.Name] == "" {
			continue
		}
		seen++
		if res, _ := Check(bytes.NewReader(c.Log)); res.Reason != want[c.Name] {
			t.Errorf("%s: got %q, want %q", c.Name, res.Reason, want[c.Name])
		}
	}
	if seen != len(want) {
		t.Fatalf("found %d of the %d logs", seen, len(want))
	}
}
