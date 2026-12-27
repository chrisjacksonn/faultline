package campaign

import (
	"testing"
	"time"

	"github.com/chrisjacksonn/faultline/internal/core"
)

// TestDecideWarns runs whole crashes whose downtimes can't be compared just like
// that. The go or stop test has to say so next to its answer.
func TestDecideWarns(t *testing.T) {
	t.Parallel()
	crash := func(db *server, change func(*core.Settings)) []core.Result {
		res, _ := crashOnce(t, db, db, change)
		return []core.Result{res}
	}
	limit := func(d time.Duration) func(*core.Settings) {
		return func(s *core.Settings) { s.WriteTimeout, s.Settle = d, 2*d }
	}
	takes := func(d time.Duration) *server { return &server{slow: func(time.Duration) time.Duration { return d }} }
	silence := func() *server { return &server{outages: []outage{{0, time.Second, goesSilent}}} }
	for name, sides := range map[string][2][]core.Result{
		"the same outage with two write timeouts": {crash(silence(), limit(time.Second)), crash(silence(), limit(3*time.Second))},
		"two servers that never go away":          {crash(takes(2*time.Millisecond), giveUp(10*time.Second)), crash(takes(45*time.Millisecond), giveUp(10*time.Second))},
	} {
		got := core.Decide(sides[0], sides[1])
		t.Logf("%s: %s and %s, go is %v, %q", name, time.Duration(got.Medians[0]), time.Duration(got.Medians[1]), got.Go, got.Warnings)
		if len(got.Warnings) == 0 {
			t.Errorf("%s: no warning", name)
		}
	}
}
