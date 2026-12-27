package campaign

import (
	"testing"
	"time"

	"github.com/chrisjacksonn/faultline/internal/core"
)

// TestProgressNumbers has four runs that all differ, so that no number on the line
// can stand in for another: "how it went, how many are done, writes lost so far, the
// middle and longest downtime so far, and dollars so far", says the README.
func TestProgressNumbers(t *testing.T) {
	t.Parallel()
	batchOf := core.Batch{Target: "fake", Setup: "default", Crash: core.Failover, Count: 9}
	valid := func(n, lost int, down, worst time.Duration) core.Result {
		return core.Result{Run: batchOf.Run(n, "test"), Outcome: core.Valid, Judged: &core.Judged{Lost: lost, Downtime: int64(down), Worst: int64(worst)}}
	}
	broken := core.Result{Run: batchOf.Run(4, "test"), Outcome: core.Invalid, Reason: "it broke", Missing: 7}
	b := &batch{Batch: batchOf, done: []core.Result{valid(1, 3, time.Second, 2*time.Second), valid(2, 0, 4*time.Second, 5*time.Second), valid(3, 1, 9*time.Second, 12*time.Second), broken}}
	got := (&campaign{spent: 1.5}).progress(b, broken)
	want := broken.Run.ID + "  invalid: it broke (7 confirmed writes missing, look at its log) | 3 of 9 done, 4 lost in 2 of 3 crashes, downtime middle 4.0 s, longest 12.0 s, $1.50 so far"
	if got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
}
