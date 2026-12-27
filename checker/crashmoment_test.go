package checker

import (
	"strings"
	"testing"

	"github.com/chrisjacksonn/faultline/internal/core"
)

// TestNoWriteOnOneSideOfTheCrash has a writer with nothing confirmed before the crash
// command, or nothing after it. Nobody knows how long it was down, so the run is
// invalid. The golden logs late-starter and early-quitter are the plain cases. Here
// the only write on that side was confirmed at the very moment of the crash command,
// which is neither before nor after it, or the writer never had one confirmed at all.
func TestNoWriteOnOneSideOfTheCrash(t *testing.T) {
	// The crash command in the small log was sent at 300. The other times are each
	// the time of one line of writer 2.
	change := func(pairs ...string) string { return strings.NewReplacer(pairs...).Replace(string(smallLog(t))) }
	for _, c := range []struct{ name, log, want string }{
		{"the first at the same moment", change(`{"t":130,`, `{"t":300,`), "writer 2 has no confirmed write before"},
		{"the last at the same moment", change(
			`{"t":320,`, `{"t":140,`, `{"t":520,"e":"unknown"`, `{"t":150,"e":"ok"`,
			`{"t":920,`, `{"t":160,`, `{"t":930,`, `{"t":300,`), "writer 2 has no confirmed write after"},
		{"none at all", `{"t":0,"e":"start","run":{"id":"x","settings":{"writers":1,"reread":1}}}
{"t":1,"e":"send","w":1,"k":1,"n":1}
{"t":2,"e":"crash"}
{"t":3,"e":"crashed"}
{"t":4,"e":"unknown","w":1,"k":1,"n":1}
{"t":5,"e":"read","w":1,"k":1,"p":1}
{"t":6,"e":"read","w":1,"k":1,"p":2}
{"t":7,"e":"end","s":"done"}
`, "writer 1 has no confirmed write"},
	} {
		t.Run(c.name, func(t *testing.T) {
			res, _ := Check(strings.NewReader(c.log))
			if res.Outcome != core.Invalid || !strings.Contains(res.Reason, c.want) {
				t.Errorf("got %s (%s) and %+v, want invalid because %q", res.Outcome, res.Reason, res.Judged, c.want)
			}
		})
	}
}
