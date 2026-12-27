package checker

import (
	"strings"
	"testing"

	"github.com/chrisjacksonn/faultline/internal/core"
)

// TestImpossibleWriters has start lines with a number of writers that can't be. The
// README next to this file says the checker never panics, whatever the file holds.
func TestImpossibleWriters(t *testing.T) {
	for _, writers := range []string{"-1", "9000000000000000000"} {
		t.Run(writers, func(t *testing.T) {
			defer func() {
				if p := recover(); p != nil {
					t.Errorf("the checker panicked: %v", p)
				}
			}()
			res, _ := Check(strings.NewReader(`{"t":0,"e":"start","run":{"id":"x","settings":{"writers":` + writers + `}}}` + "\n"))
			if res.Outcome != core.Invalid {
				t.Errorf("got %s, want invalid", res.Outcome)
			}
		})
	}
}
