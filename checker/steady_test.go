package checker

import (
	"bytes"
	"strings"
	"testing"

	"github.com/chrisjacksonn/faultline/internal/golden"
)

// TestSameReasonEveryTime checks a few logs with the same thing wrong in many
// places. The reason goes in the published results, so checking a log again has to
// give the same words.
func TestSameReasonEveryTime(t *testing.T) {
	unread := ""
	for _, c := range golden.Cases() {
		if c.Name == "clean" {
			for line := range strings.Lines(string(c.Log)) {
				if !strings.Contains(line, `"p":2`) || !strings.Contains(unread, `"p":2`) {
					unread += line // only the first key is read twice
				}
			}
		}
	}
	unsent := `{"t":0,"e":"start","run":{"id":"x","settings":{"writers":9,"reread":1}}}` + "\n"
	for w := range 9 {
		unsent += `{"t":1,"e":"send","w":` + string(rune('1'+w)) + `,"k":1,"n":1}` + "\n"
	}
	unsent += `{"t":2,"e":"end","s":"done"}` + "\n"
	for log, want := range map[string]string{unread: " of the 2 reads", unsent: "write 1 of writer 1 has no result"} {
		first, _ := Check(strings.NewReader(log))
		if !strings.Contains(first.Reason, want) {
			t.Fatalf("got %q, want something with %q", first.Reason, want)
		}
		for range 50 {
			if again, _ := Check(bytes.NewReader([]byte(log))); again.Reason != first.Reason {
				t.Fatalf("first it was %q, and then %q", first.Reason, again.Reason)
			}
		}
	}
}
