package checker

import (
	"bytes"
	"testing"

	"github.com/chrisjacksonn/faultline/internal/core"
	"github.com/chrisjacksonn/faultline/internal/golden"
)

// TestImpossibleWriters has logs with a number of writers that can't be. The README
// next to this file says the checker never panics, whatever the file holds. The rest
// of each log is fine, because a start line with anything missing is refused before
// its numbers are used.
func TestImpossibleWriters(t *testing.T) {
	fine := golden.Cases()[0].Log
	for _, writers := range []string{"-1", "0", "9000000000000000000"} {
		t.Run(writers, func(t *testing.T) {
			defer func() {
				if p := recover(); p != nil {
					t.Errorf("the checker panicked: %v", p)
				}
			}()
			log := bytes.Replace(fine, []byte(`"writers":3,`), []byte(`"writers":`+writers+`,`), 1)
			res, _ := Check(bytes.NewReader(log))
			if res.Outcome != core.Invalid {
				t.Errorf("got %s, want invalid", res.Outcome)
			}
		})
	}
}
