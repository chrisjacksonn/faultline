package calibration

import (
	"testing"
	"testing/synctest"

	"github.com/chrisjacksonn/faultline/internal/core"
)

// TestOneOlderAnswerIsReadAgain has a second read that finds an older value on one key. DESIGN.md:
// "If a confirmed write is gone, that answer may just have been stale, so read once
// more 60 seconds later." The run has to notice that by itself, before any checker has
// seen the log. If it doesn't, the stale answer is the last one, and a checker has to
// call those writes lost. In the list of bugs the stale answer has its key missing, so
// a run that only looks for missing keys gets all of those right.
func TestOneOlderAnswerIsReadAgain(t *testing.T) {
	t.Parallel()
	b := bug{
		plant: plant{read: func(d *database, pass int) {
			switch pass {
			case 2:
				d.hold(core.Write{W: 1, K: 3, N: 13})
			case 3:
				d.hold(core.Write{W: 1, K: 3, N: 15})
			}
		}},
		late: writes(1, 3, 14, 15),
	}
	synctest.Test(t, func(t *testing.T) {
		d, log := crashOnce(t, b)
		found(t, d, log, b)
	})
}
