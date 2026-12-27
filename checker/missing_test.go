package checker

import (
	"regexp"
	"strings"
	"testing"

	"github.com/chrisjacksonn/faultline/internal/core"
)

// A run that nobody can judge still has to say that a confirmed write is gone,
// because that's what puts it on the report's list of runs to look at. Each case
// breaks one rule in a log whose last read misses one write. The golden logs only
// have such a write in runs that got stuck, froze or gave up.
func TestMissingIsCountedForEveryReason(t *testing.T) {
	log := string(smallLog(t))
	change := func(pairs ...string) string {
		for i := 0; i < len(pairs); i += 2 {
			if n := strings.Count(log, pairs[i]); n != 1 {
				t.Fatalf("the small log has %q %d times", pairs[i], n)
			}
		}
		return strings.NewReplacer(pairs...).Replace(log)
	}
	const crash, proof = `{"t":300,"e":"crash"}` + "\n", `{"t":600,"e":"crashed"}` + "\n"
	for reason, broken := range map[string]string{
		"without a beat":                               change(`{"t":3200,"e":"end"`, `{"t":1000001501,"e":"end"`),
		"the tool gave up":                             change(`"s":"done"`, `"s":"failed"`),
		"no crash command was sent":                    change(crash, ""),
		"unknown before the crash command":             change(crash, `{"t":510,"e":"crash"}`+"\n"),
		"nothing proves that the crash happened":       change(proof, ""),
		"but there were 1 reads":                       regexp.MustCompile(`.*"p":[23].*\n`).ReplaceAllString(log, ""),
		"is in 2 of the 3 reads":                       change(`{"t":1000,"e":"read","w":2,"k":2,"p":1}`+"\n", ""),
		"after the one before it ended":                change(`"reread":1000`, `"reread":1101`),
		"2 writers wrote something, but the run has 3": change(`"writers":2`, `"writers":3`),
		"no confirmed write before the crash command":  change(`{"t":130,`, `{"t":300,`),
		"no confirmed write after the crash command": change(
			`{"t":320,`, `{"t":140,`, `{"t":520,"e":"unknown"`, `{"t":150,"e":"ok"`,
			`{"t":920,`, `{"t":160,`, `{"t":930,`, `{"t":300,`),
		"the last write of writer 2 is unknown": change(
			`{"t":520,"e":"unknown"`, `{"t":520,"e":"ok"`, `{"t":930,"e":"ok"`, `{"t":930,"e":"unknown"`),
	} {
		t.Run(reason, func(t *testing.T) {
			res, _ := Check(strings.NewReader(broken))
			if res.Outcome != core.Invalid || !strings.Contains(res.Reason, reason) {
				t.Fatalf("got %s (%s), want invalid because %q", res.Outcome, res.Reason, reason)
			}
			if res.Missing != 1 {
				t.Errorf("got %d writes missing, want 1", res.Missing)
			}
		})
	}
}
