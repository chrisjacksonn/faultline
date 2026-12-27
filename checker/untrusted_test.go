package checker

import (
	"bytes"
	"github.com/chrisjacksonn/faultline/internal/golden"
	"strings"
	"testing"

	"github.com/chrisjacksonn/faultline/internal/core"
)

// TestLogsNobodyCanTrust breaks one sentence of reasons 1 and 2 in DESIGN.md at a
// time, in a log with nothing else wrong. Its last read finds none of the 5 confirmed
// writes. An invalid run normally says how many are missing, but a log that's damaged
// or contradicts itself can't be trusted about that either.
//
// The golden logs break these rules too. But in most of them nothing is missing, and
// the ones with a writer 0 or 4 also have a writer too many, which hides whether
// anybody looks at the number.
func TestLogsNobodyCanTrust(t *testing.T) {
	const beat = `{"t":1500,"e":"beat"}` + "\n"
	log := strings.ReplaceAll(string(smallLog(t)), `"p":3,"v":"`, `"p":3,"v":"not `)
	if res, _ := Check(strings.NewReader(strings.Replace(log, `"s":"done"`, `"s":"failed"`, 1))); res.Missing != 5 {
		t.Fatalf("a tool that gave up says %d writes are missing, want 5: %s", res.Missing, res.Reason)
	}
	for _, c := range []struct {
		name    string
		replace []string
		add     string // a line that goes in the middle
		after   string // what follows the end line
	}{
		// Reason 1.
		{name: "the first line isn't start", replace: []string{`"e":"start"`, `"e":"note"`}},
		{name: "the last line isn't end", replace: []string{`"e":"end"`, `"e":"note"`}},
		{name: "the end is another word", replace: []string{`"s":"done"`, `"s":"over"`}},
		{name: "rubbish after the end line", after: "rubbish\n"},
		// Reason 2.
		{name: "a writer 3 of 2", replace: []string{`"w":2`, `"w":3`}},
		{name: "a writer 0", replace: []string{`"w":1`, `"w":0`}},
		{name: "a key is skipped", replace: []string{`"w":2,"k":2`, `"w":2,"k":3`}},
		{name: "a writer's time goes down at a send", replace: []string{`{"t":200,`, `{"t":109,`}},
		{name: "a writer's time goes down at a result", replace: []string{`{"t":210,`, `{"t":199,`}},
		{name: "the next write comes before a result", replace: []string{`{"t":210,"e":"ok","w":1,"k":1,"n":2}` + "\n", ""}},
		{name: "the last write has no result", replace: []string{`{"t":930,"e":"ok","w":2,"k":2,"n":3}` + "\n", ""}},
		{name: "a write has two results", add: `{"t":930,"e":"ok","w":2,"k":2,"n":3}`},
		{name: "a key is used after an unknown write", replace: []string{`{"t":210,"e":"ok"`, `{"t":301,"e":"unknown"`}},
		{name: "a key is in a read twice", add: `{"t":2000,"e":"read","w":1,"k":1,"p":2}`},
		{name: "a key that nobody wrote is read", add: `{"t":2000,"e":"read","w":1,"k":3,"p":2}`},
		{name: "two starts", add: `{"t":0,"e":"start","run":{"id":"x","settings":{"writers":2,"reread":1000}}}`},
		{name: "two ends", add: `{"t":3200,"e":"end","s":"done"}`},
		{name: "something after the end", add: `{"t":3201,"e":"beat"}`},
		{name: "two crashes", add: `{"t":300,"e":"crash"}`},
		{name: "two proofs", add: `{"t":600,"e":"crashed"}`},
		{name: "the proof comes before the crash", replace: []string{`{"t":600,`, `{"t":299,`}},
	} {
		t.Run(c.name, func(t *testing.T) {
			broken := strings.NewReplacer(c.replace...).Replace(log)
			if c.add != "" {
				broken = strings.Replace(broken, beat, beat+c.add+"\n", 1)
			}
			res, _ := Check(strings.NewReader(broken + c.after))
			if res.Outcome != core.Invalid || res.Missing != 0 {
				t.Errorf("got %s with %d writes missing, want invalid with none (%s)", res.Outcome, res.Missing, res.Reason)
			}
		})
	}
}

// TestHugeReadNumber gives one read the highest number there is. The checker looks for
// numbers that were skipped, and it has to stop at the first one. Counting all the way
// up would take hundreds of years.
func TestHugeReadNumber(t *testing.T) {
	log := bytes.Replace(golden.Cases()[0].Log, []byte(`"p":2,`), []byte(`"p":9223372036854775807,`), 1)
	res, _ := Check(bytes.NewReader(log))
	if want := "there's a read 9223372036854775807 but no read 3"; res.Reason != want {
		t.Errorf("got %q, want %q", res.Reason, want)
	}
}
